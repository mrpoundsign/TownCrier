//! Reactive `UiBus` event channel bridging `tc_app::Session` callbacks and async tasks
//! into the `egui` render loop with high-frequency coalescing and zero UI-thread blocking.

use std::future::Future;
use std::path::PathBuf;
use std::sync::Arc;

use egui::Context;
use parking_lot::Mutex;
use tc_app::Session;
use tc_bot::VoiceTranscriptEvent;
use tc_chat::Event as ChatEvent;
use tc_obs::ClientStatus as ObsClientStatus;
use tc_pluginhost::PluginUiUpdate;
use tc_remote::InfoResponse as RemoteInfoResponse;
use tc_ws::SubtitleEvent;
use tokio::sync::mpsc;

use crate::media::MediaCaches;

/// Severity level for transient toast notifications.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ToastKind {
    Info,
    Success,
    Warning,
    Error,
}

/// Transient toast banner displayed inside the application shell.
#[derive(Debug, Clone)]
pub struct Toast {
    pub id: u64,
    pub kind: ToastKind,
    pub message: String,
    pub created_at: std::time::Instant,
    pub duration: std::time::Duration,
}

pub type PromptReply = Arc<Mutex<Option<tokio::sync::oneshot::Sender<(String, bool)>>>>;

/// Interactive prompt dialog request issued by plugins/bot actions.
#[derive(Clone)]
pub struct PromptRequest {
    pub title: String,
    pub prompt: String,
    pub default_value: String,
    pub reply: PromptReply,
}

impl std::fmt::Debug for PromptRequest {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("PromptRequest")
            .field("title", &self.title)
            .field("prompt", &self.prompt)
            .field("default_value", &self.default_value)
            .finish()
    }
}

/// Typed UI events pushed from `Session` callbacks and background Tokio tasks.
#[derive(Debug, Clone)]
#[allow(clippy::large_enum_variant)]
pub enum UiEvent {
    PlatformStatus {
        platform: String,
        status: String,
        detail: String,
    },
    EventDispatched {
        event: Box<ChatEvent>,
        outcome: String,
    },
    HeldChanged,
    TtsModeState {
        mode: String,
        speaking_active: bool,
        user_idle: bool,
    },
    VolumeChanged(f32),
    MicLevel {
        db: f32,
        speaking: bool,
    },
    MicMuteStateChanged,
    VoiceSubtitle(SubtitleEvent),
    SttStatus {
        speaking: bool,
        transcribing: bool,
        err: String,
    },
    VoiceTranscript(VoiceTranscriptEvent),
    ObsStatus(ObsClientStatus),
    RemoteStatus {
        connected: bool,
        info: RemoteInfoResponse,
        err: String,
    },
    PluginStatusChanged,
    PluginUiUpdate(PluginUiUpdate),
    OverlayLayoutChanged,
    StatusMessage(String),
    Notification {
        title: String,
        body: String,
    },
    Toast {
        kind: ToastKind,
        message: String,
    },
    PromptInput(PromptRequest),
    ConfigChanged,
    UpdateAvailable {
        tag: String,
        body: String,
        url: String,
    },
    ShowWindow,
    GlobalHotkeyPanic,
    GlobalHotkeyModeToggle,
    Shutdown,
}

/// Unbounded event bus with repaint notification hook.
#[derive(Clone)]
pub struct UiBus {
    tx: mpsc::UnboundedSender<UiEvent>,
    rx: Arc<Mutex<mpsc::UnboundedReceiver<UiEvent>>>,
    repaint_ctx: Arc<Mutex<Option<Context>>>,
}

impl Default for UiBus {
    fn default() -> Self {
        Self::new()
    }
}

impl UiBus {
    pub fn new() -> Self {
        let (tx, rx) = mpsc::unbounded_channel();
        Self {
            tx,
            rx: Arc::new(Mutex::new(rx)),
            repaint_ctx: Arc::new(Mutex::new(None)),
        }
    }

    /// Attaches the live `egui::Context` so background pushes immediately schedule a repaint.
    pub fn attach_context(&self, ctx: Context) {
        *self.repaint_ctx.lock() = Some(ctx);
    }

    /// Sends an event onto the bus and wakes the UI thread if attached.
    pub fn send(&self, event: UiEvent) {
        let _ = self.tx.send(event);
        if let Some(ctx) = self.repaint_ctx.lock().as_ref() {
            ctx.request_repaint();
        }
    }

    pub fn sender(&self) -> mpsc::UnboundedSender<UiEvent> {
        self.tx.clone()
    }

    /// Drains all currently queued events, coalescing high-frequency `MicLevel` and
    /// `VolumeChanged` updates so bursts never stall the frame loop.
    pub fn drain_coalesced(&self) -> Vec<UiEvent> {
        let mut rx = self.rx.lock();
        let mut out = Vec::new();
        let mut last_mic: Option<(f32, bool)> = None;
        let mut last_vol: Option<f32> = None;
        let mut held_dirty = false;
        let mut plugin_dirty = false;
        let mut overlay_dirty = false;
        let mut config_dirty = false;
        let mut mic_mute_dirty = false;

        while let Ok(ev) = rx.try_recv() {
            match ev {
                UiEvent::MicLevel { db, speaking } => last_mic = Some((db, speaking)),
                UiEvent::VolumeChanged(v) => last_vol = Some(v),
                UiEvent::HeldChanged => held_dirty = true,
                UiEvent::PluginStatusChanged => plugin_dirty = true,
                UiEvent::OverlayLayoutChanged => overlay_dirty = true,
                UiEvent::ConfigChanged => config_dirty = true,
                UiEvent::MicMuteStateChanged => mic_mute_dirty = true,
                other => out.push(other),
            }
        }

        if let Some((db, speaking)) = last_mic {
            out.push(UiEvent::MicLevel { db, speaking });
        }
        if let Some(v) = last_vol {
            out.push(UiEvent::VolumeChanged(v));
        }
        if held_dirty {
            out.push(UiEvent::HeldChanged);
        }
        if plugin_dirty {
            out.push(UiEvent::PluginStatusChanged);
        }
        if overlay_dirty {
            out.push(UiEvent::OverlayLayoutChanged);
        }
        if config_dirty {
            out.push(UiEvent::ConfigChanged);
        }
        if mic_mute_dirty {
            out.push(UiEvent::MicMuteStateChanged);
        }

        out
    }
}

/// Abstract native file/folder dialog provider so headless tests never block on OS dialogs.
pub trait PlatformDialogs: Send + Sync {
    fn pick_file(&self, title: &str, extensions: &[&str]) -> Option<PathBuf>;
    fn save_file(&self, title: &str, default_name: &str, extensions: &[&str]) -> Option<PathBuf>;
    fn pick_folder(&self, title: &str) -> Option<PathBuf>;
}

/// Mock dialog provider for headless unit tests.
#[derive(Default)]
pub struct MockPlatformDialogs {
    pub next_open_file: Mutex<Option<PathBuf>>,
    pub next_save_file: Mutex<Option<PathBuf>>,
    pub next_folder: Mutex<Option<PathBuf>>,
}

impl MockPlatformDialogs {
    pub fn new() -> Self {
        Self::default()
    }
}

impl PlatformDialogs for MockPlatformDialogs {
    fn pick_file(&self, _title: &str, _extensions: &[&str]) -> Option<PathBuf> {
        self.next_open_file.lock().take()
    }

    fn save_file(
        &self,
        _title: &str,
        _default_name: &str,
        _extensions: &[&str],
    ) -> Option<PathBuf> {
        self.next_save_file.lock().take()
    }

    fn pick_folder(&self, _title: &str) -> Option<PathBuf> {
        self.next_folder.lock().take()
    }
}

/// Real OS file picker on Windows using `rfd`.
#[cfg(target_os = "windows")]
#[derive(Default)]
pub struct NativePlatformDialogs;

#[cfg(target_os = "windows")]
impl PlatformDialogs for NativePlatformDialogs {
    fn pick_file(&self, title: &str, extensions: &[&str]) -> Option<PathBuf> {
        let mut d = rfd::FileDialog::new().set_title(title);
        if !extensions.is_empty() {
            d = d.add_filter("Files", extensions);
        }
        d.pick_file()
    }

    fn save_file(&self, title: &str, default_name: &str, extensions: &[&str]) -> Option<PathBuf> {
        let mut d = rfd::FileDialog::new()
            .set_title(title)
            .set_file_name(default_name);
        if !extensions.is_empty() {
            d = d.add_filter("Files", extensions);
        }
        d.save_file()
    }

    fn pick_folder(&self, title: &str) -> Option<PathBuf> {
        rfd::FileDialog::new().set_title(title).pick_folder()
    }
}

/// Returns the platform's default file dialog implementation.
pub fn default_platform_dialogs() -> Arc<dyn PlatformDialogs> {
    #[cfg(target_os = "windows")]
    {
        Arc::new(NativePlatformDialogs)
    }
    #[cfg(not(target_os = "windows"))]
    {
        Arc::new(MockPlatformDialogs::new())
    }
}

/// Shared UI context passed into every tab/view `ui()` method.
pub struct UiContext {
    pub session: Arc<Session>,
    pub rt: tokio::runtime::Handle,
    pub bus: UiBus,
    pub dialogs: Arc<dyn PlatformDialogs>,
    pub media: Arc<MediaCaches>,
    pub status_message: String,
    pub toasts: Vec<Toast>,
    next_toast_id: u64,
    pub pending_nav_tab: Option<TopNavRequest>,
    pub frame_counter: u64,
    pub demo_mode: bool,
}

/// Cross-tab navigation request issued by any child view.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum TopNavRequest {
    Dashboard,
    Bot,
    Viewers,
    Logs,
    Settings,
    SettingsSection(String),
    Plugins,
    PluginView(String),
    OpenLiveLog(String),
}

impl UiContext {
    pub fn new(session: Arc<Session>, rt: tokio::runtime::Handle, bus: UiBus) -> Self {
        Self {
            session,
            rt,
            bus,
            dialogs: default_platform_dialogs(),
            media: Arc::new(MediaCaches::new()),
            status_message: "Ready".into(),
            toasts: Vec::new(),
            next_toast_id: 1,
            pending_nav_tab: None,
            frame_counter: 0,
            demo_mode: false,
        }
    }

    pub fn with_dialogs(mut self, dialogs: Arc<dyn PlatformDialogs>) -> Self {
        self.dialogs = dialogs;
        self
    }

    pub fn with_media(mut self, media: Arc<MediaCaches>) -> Self {
        self.media = media;
        self
    }

    pub fn set_status(&mut self, msg: impl Into<String>) {
        self.status_message = msg.into();
    }

    pub fn push_toast(&mut self, kind: ToastKind, msg: impl Into<String>) {
        let id = self.next_toast_id;
        self.next_toast_id += 1;
        let duration = match kind {
            ToastKind::Error => std::time::Duration::from_secs(6),
            ToastKind::Warning => std::time::Duration::from_secs(5),
            _ => std::time::Duration::from_secs(3),
        };
        self.toasts.push(Toast {
            id,
            kind,
            message: msg.into(),
            created_at: std::time::Instant::now(),
            duration,
        });
        if self.toasts.len() > 6 {
            self.toasts.drain(0..(self.toasts.len() - 6));
        }
    }

    pub fn toast_info(&mut self, msg: impl Into<String>) {
        self.push_toast(ToastKind::Info, msg);
    }

    pub fn toast_success(&mut self, msg: impl Into<String>) {
        self.push_toast(ToastKind::Success, msg);
    }

    pub fn toast_warn(&mut self, msg: impl Into<String>) {
        self.push_toast(ToastKind::Warning, msg);
    }

    pub fn toast_error(&mut self, msg: impl Into<String>) {
        self.push_toast(ToastKind::Error, msg);
    }

    pub fn prune_expired_toasts(&mut self) {
        let now = std::time::Instant::now();
        self.toasts
            .retain(|t| now.saturating_duration_since(t.created_at) < t.duration);
    }

    pub fn navigate(&mut self, req: TopNavRequest) {
        self.pending_nav_tab = Some(req);
    }

    pub fn spawn<F>(&self, fut: F)
    where
        F: Future<Output = ()> + Send + 'static,
    {
        self.rt.spawn(fut);
    }

    pub fn emit(&self, ev: UiEvent) {
        self.bus.send(ev);
    }
}

/// Wires all `tc_app::Session` callbacks onto `bus` so events arrive asynchronously
/// on the UI thread with zero lock inversion.
pub fn wire_session_events(session: &Arc<Session>, bus: &UiBus) {
    let b = bus.clone();
    session.set_on_twitch_status(Some(Arc::new(move |status, detail| {
        b.send(UiEvent::PlatformStatus {
            platform: "twitch".into(),
            status: status.into(),
            detail: detail.into(),
        });
    })));

    let b = bus.clone();
    session.set_on_youtube_status(Some(Arc::new(move |status, detail| {
        b.send(UiEvent::PlatformStatus {
            platform: "youtube".into(),
            status: status.into(),
            detail: detail.into(),
        });
    })));

    let b = bus.clone();
    session.set_on_tiktok_status(Some(Arc::new(move |status, detail| {
        b.send(UiEvent::PlatformStatus {
            platform: "tiktok".into(),
            status: status.into(),
            detail: detail.into(),
        });
    })));

    let b = bus.clone();
    session.set_on_kick_status(Some(Arc::new(move |status, detail| {
        b.send(UiEvent::PlatformStatus {
            platform: "kick".into(),
            status: status.into(),
            detail: detail.into(),
        });
    })));

    let b = bus.clone();
    session.set_on_event_dispatched(Some(Arc::new(move |event, outcome| {
        b.send(UiEvent::EventDispatched {
            event: Box::new(event),
            outcome,
        });
    })));

    let b = bus.clone();
    session.set_on_tts_mode_state_changed(Some(Arc::new(move |mode, speaking, idle| {
        b.send(UiEvent::TtsModeState {
            mode: mode.into(),
            speaking_active: speaking,
            user_idle: idle,
        });
    })));

    let b = bus.clone();
    session.set_on_volume_changed(Some(Arc::new(move |vol| {
        b.send(UiEvent::VolumeChanged(vol));
    })));

    let b = bus.clone();
    session.set_on_mic_level(Some(Arc::new(move |db, speaking| {
        b.send(UiEvent::MicLevel { db, speaking });
    })));

    let b = bus.clone();
    session.add_on_mic_mute_state(Arc::new(move || {
        b.send(UiEvent::MicMuteStateChanged);
    }));

    let b = bus.clone();
    session.set_on_voice_subtitle(Some(Arc::new(move |sub| {
        b.send(UiEvent::VoiceSubtitle(sub));
    })));

    let b = bus.clone();
    session.set_on_stt_status(Some(Arc::new(move |speaking, transcribing, err| {
        b.send(UiEvent::SttStatus {
            speaking,
            transcribing,
            err: err.into(),
        });
    })));

    let b = bus.clone();
    session.add_on_voice_transcript(Arc::new(move |ev| {
        b.send(UiEvent::VoiceTranscript(ev));
    }));

    let b = bus.clone();
    session.set_on_obs_status(Some(Arc::new(move |st| {
        b.send(UiEvent::ObsStatus(st));
    })));

    let b = bus.clone();
    session.add_on_remote_status(Arc::new(move |connected, info, err| {
        b.send(UiEvent::RemoteStatus {
            connected,
            info,
            err,
        });
    }));

    let b = bus.clone();
    session.set_on_overlay_layout_changed(Some(Arc::new(move || {
        b.send(UiEvent::OverlayLayoutChanged);
    })));

    let b = bus.clone();
    session.subscribe_held_messages(Arc::new(move || {
        b.send(UiEvent::HeldChanged);
    }));

    let b = bus.clone();
    session.set_notification_handler(Some(Arc::new(move |title, body| {
        b.send(UiEvent::Notification {
            title: title.into(),
            body: body.into(),
        });
    })));
}
