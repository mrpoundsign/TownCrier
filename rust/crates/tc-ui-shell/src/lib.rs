//! TownCrier desktop application shell (`tc-ui-shell`).
//!
//! Coordinates the Obsidian Slate header bar, top-level navigation router, dynamic plugin
//! main tabs, detached multi-viewport Live Log windows, prompt modal, toast stack,
//! minimize-to-tray close intercept, window geometry persistence, and startup splash.

#![forbid(unsafe_code)]

pub mod demo;
pub mod header;
pub mod launcher;

use std::collections::{BTreeMap, HashSet, VecDeque};
use std::path::PathBuf;
use std::sync::Arc;
use std::time::{Duration, Instant};

use egui::{CornerRadius, Frame, Key, Margin, RichText, Stroke, Ui, Vec2, ViewportCommand};
use tc_app::Session;
use tc_pluginhost::RunState as PluginRunState;
use tc_proto::plugin::v1 as pb;
use tc_remote::InfoResponse as RemoteInfoResponse;
use tc_ui_bot::BotTabView;
use tc_ui_dashboard::DashboardView;
use tc_ui_kit::{
    apply_obsidian_theme, apply_ui_scale, normalize_window_size, parse_hotkey, wire_session_events,
    HotkeyRegistrar, NullHotkeyRegistrar, NullTrayController, PromptRequest, ToastKind,
    TopNavRequest, TrayController, UiBus, UiContext, UiEvent, COLOR_CARD_BORDER,
    COLOR_CARD_HEADER_SEP, COLOR_FOOTER_SURFACE, COLOR_OBSIDIAN_SLATE, COLOR_SLATE_MUTED,
};
use tc_ui_logs::LogsView;
use tc_ui_plugins::PluginTabHost;
use tc_ui_settings::{SettingsSection, SettingsView};
use tc_ui_viewers::ViewersTabView;

pub use demo::seed_demo_state;
pub use header::{
    format_connected_remote_pill, render_header_bar, render_status_bar, resolve_remote_pill,
};
pub use launcher::{LaunchErrorActions, LaunchStepState, LauncherSplash};

/// Maximum number of dynamic plugin main tabs displayed inline before overflowing into a menu.
pub const MAX_INLINE_PLUGIN_TABS: usize = 3;

/// Number of frame-time samples retained for rolling FPS telemetry.
const FRAME_SAMPLE_CAPACITY: usize = 60;

/// Debounce delay before persisting master volume slider changes.
const VOLUME_SAVE_DEBOUNCE: Duration = Duration::from_millis(200);

/// Startup configuration options passed from `tc-desktop`.
#[derive(Debug, Clone, Default)]
pub struct ShellOptions {
    pub demo_mode: bool,
    pub start_minimized: bool,
    pub twitch_channel: Option<String>,
    pub config_dir: Option<PathBuf>,
    pub log_path: Option<PathBuf>,
}

/// Top-level built-in navigation views in the TownCrier shell.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Default)]
pub enum MainTab {
    #[default]
    Dashboard,
    Viewers,
    Logs,
    Bot,
    Settings,
}

impl MainTab {
    pub fn label(self) -> &'static str {
        match self {
            Self::Dashboard => "Dashboard",
            Self::Viewers => "Viewers",
            Self::Logs => "Logs",
            Self::Bot => "Bot",
            Self::Settings => "Settings",
        }
    }
}

/// Pending release metadata surfaced in the header `"⬆ Update"` pill.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PendingUpdate {
    pub tag: String,
    pub body: String,
    pub url: String,
}

/// Cached per-platform connection indicator state shown in the header bar.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PlatformStatusState {
    pub status: String,
    pub detail: String,
}

/// Mounted dynamic plugin main tab rendered inside the central view router.
pub struct MountedPluginMainTab {
    pub key: String,
    pub plugin_uuid: String,
    pub view_id: String,
    pub title: String,
    pub host: PluginTabHost,
}

/// Active interactive `PromptInput` modal state awaiting user confirmation.
pub struct ActivePromptModal {
    pub request: PromptRequest,
    pub input_text: String,
}

/// Complete desktop application shell implementing `eframe::App`.
pub struct TownCrierApp {
    pub session: Arc<Session>,
    pub rt: tokio::runtime::Handle,
    pub options: ShellOptions,
    pub ui_ctx: UiContext,

    pub active_tab: MainTab,
    pub active_plugin_view_key: Option<String>,
    pub splash: Option<LauncherSplash>,

    pub dashboard: DashboardView,
    pub viewers: ViewersTabView,
    pub logs: LogsView,
    pub bot: BotTabView,
    pub settings: SettingsView,

    pub plugin_tabs: BTreeMap<String, MountedPluginMainTab>,
    pub plugin_tabs_order: Vec<String>,
    plugin_status_sub_id: Option<u64>,

    pub platform_statuses: BTreeMap<String, PlatformStatusState>,
    pub remote_connected: bool,
    pub remote_info: RemoteInfoResponse,
    pub remote_last_err: String,

    pub pending_update: Option<PendingUpdate>,
    pub volume_draft: f32,
    pending_volume_save: Option<(f32, Instant)>,

    pub active_prompt: Option<ActivePromptModal>,
    pub perf_hud_visible: bool,
    frame_times_ms: VecDeque<f32>,
    last_frame_start: Option<Instant>,

    pub tray: Arc<dyn TrayController>,
    pub hotkey_registrar: Arc<dyn HotkeyRegistrar>,
    pub hidden_in_tray: bool,
    pending_show_window: bool,
    pub close_requested_quit: bool,
    last_window_w: i32,
    last_window_h: i32,
    last_window_maximized: bool,
    clamped_initial_window: bool,
    applied_initial_scale: bool,
    shutdown_completed: bool,
}

impl TownCrierApp {
    /// Creates a live `eframe::App` shell bound to `cc.egui_ctx`, `session`, and `rt`.
    pub fn new(
        cc: &eframe::CreationContext<'_>,
        session: Arc<Session>,
        rt: tokio::runtime::Handle,
        options: ShellOptions,
    ) -> Self {
        apply_obsidian_theme(&cc.egui_ctx);
        let cfg = session.config();
        apply_ui_scale(&cc.egui_ctx, &cfg.ui_scale);

        let bus = UiBus::new();
        bus.attach_context(cc.egui_ctx.clone());
        wire_session_events(&session, &bus);

        // Wire PromptInput requests from worker threads through the UiBus modal.
        let prompt_bus = bus.clone();
        session.set_prompt_input_handler(Some(Arc::new(move |title, prompt, default_val| {
            let (tx, rx) = tokio::sync::oneshot::channel();
            prompt_bus.send(UiEvent::PromptInput(PromptRequest {
                title: title.to_string(),
                prompt: prompt.to_string(),
                default_value: default_val.to_string(),
                reply: Arc::new(parking_lot::Mutex::new(Some(tx))),
            }));
            rx.blocking_recv()
                .unwrap_or_else(|_| (default_val.to_string(), false))
        })));

        let mut app = Self::new_headless(session, rt, bus, options);
        app.applied_initial_scale = true;
        app
    }

    /// Creates a headless shell instance without requiring a GL context (ideal for tests & benchmarks).
    pub fn new_headless(
        session: Arc<Session>,
        rt: tokio::runtime::Handle,
        bus: UiBus,
        options: ShellOptions,
    ) -> Self {
        let cfg = session.config();
        let (norm_w, norm_h) = normalize_window_size(cfg.window_width, cfg.window_height);
        let init_vol = if cfg.audio.volume > 0.0 {
            cfg.audio.volume.clamp(0.0, 1.0)
        } else {
            1.0
        };

        let mut ui_ctx = UiContext::new(Arc::clone(&session), rt.clone(), bus.clone());
        ui_ctx.demo_mode = options.demo_mode;

        let dashboard = DashboardView::new(Arc::clone(&session));
        let viewers = ViewersTabView::new(Arc::clone(&session));
        let logs = LogsView::new(Arc::clone(&session));
        let bot = BotTabView::new(Arc::clone(&session));
        let settings = SettingsView::new(Arc::clone(&session));

        let plugin_status_sub_id = session.plugin_manager().map(|mgr| {
            let b = bus.clone();
            mgr.subscribe_status_change(Arc::new(move || {
                b.send(UiEvent::PluginStatusChanged);
            }))
        });

        let (init_remote_conn, init_remote_info, init_remote_err, has_remote_client) =
            match session.remote_client() {
                Some(cli) => {
                    let (conn, info, err) = cli.status();
                    (conn, info, err, true)
                }
                None => (false, RemoteInfoResponse::default(), String::new(), false),
            };

        let mut app = Self {
            session,
            rt,
            options,
            ui_ctx,
            active_tab: MainTab::Dashboard,
            active_plugin_view_key: None,
            splash: None,
            dashboard,
            viewers,
            logs,
            bot,
            settings,
            plugin_tabs: BTreeMap::new(),
            plugin_tabs_order: Vec::new(),
            plugin_status_sub_id,
            platform_statuses: BTreeMap::new(),
            remote_connected: init_remote_conn,
            remote_info: init_remote_info.clone(),
            remote_last_err: init_remote_err.clone(),
            pending_update: None,
            volume_draft: init_vol,
            pending_volume_save: None,
            active_prompt: None,
            perf_hud_visible: false,
            frame_times_ms: VecDeque::with_capacity(FRAME_SAMPLE_CAPACITY),
            last_frame_start: None,
            tray: Arc::new(NullTrayController::new()),
            hotkey_registrar: Arc::new(NullHotkeyRegistrar::new()),
            hidden_in_tray: false,
            pending_show_window: false,
            close_requested_quit: false,
            last_window_w: norm_w as i32,
            last_window_h: norm_h as i32,
            last_window_maximized: cfg.window_maximized,
            clamped_initial_window: false,
            applied_initial_scale: false,
            shutdown_completed: false,
        };

        if has_remote_client {
            let init_ev = UiEvent::RemoteStatus {
                connected: init_remote_conn,
                info: init_remote_info,
                err: init_remote_err,
            };
            app.dashboard.handle_event(&init_ev);
            app.settings.handle_event(&init_ev);
        }

        if let Some(ch) = app.options.twitch_channel.clone() {
            if !ch.trim().is_empty() {
                let _ = app.session.update_config(|c| {
                    let tw = c.platforms.entry("twitch".to_string()).or_default();
                    tw.enabled = true;
                    tw.ever_enabled = true;
                    tw.account_name = ch;
                });
            }
        }

        if app.options.demo_mode {
            seed_demo_state(&mut app);
        }

        app.sync_plugin_main_tabs();
        app
    }

    /// Attaches a custom system tray controller implementation.
    pub fn set_tray_controller(&mut self, tray: Arc<dyn TrayController>) {
        self.tray = tray;
    }

    /// Attaches a system-wide OS global hotkey registrar and immediately registers configured hotkeys.
    pub fn set_hotkey_registrar(&mut self, registrar: Arc<dyn HotkeyRegistrar>) {
        let cfg = self.session.config();
        if let Err(err) =
            registrar.sync_hotkeys(&cfg.safety.panic_hotkey, &cfg.safety.mode_toggle_hotkey)
        {
            self.ui_ctx
                .set_status(format!("Warning: global hotkey registration failed: {err}"));
        }
        self.hotkey_registrar = registrar;
    }

    /// Returns a clone of the shell's reactive [`UiBus`] for OS wakeups and background tasks.
    pub fn ui_bus(&self) -> UiBus {
        self.ui_ctx.bus.clone()
    }

    /// Injects an OS or mock [`tc_audio::DeviceEnumerator`] into Settings views.
    pub fn set_device_enumerator(&mut self, enumerator: Arc<dyn tc_audio::DeviceEnumerator>) {
        self.settings.set_device_enumerator(enumerator);
    }

    /// Attaches an optional startup splash overlay shown until `splash.mark_ready()` or cleared.
    pub fn set_splash(&mut self, splash: Option<LauncherSplash>) {
        self.splash = splash;
    }

    /// Selects a built-in top-level tab and clears any active plugin main tab selection.
    pub fn select_tab(&mut self, tab: MainTab) {
        self.active_plugin_view_key = None;
        self.active_tab = tab;
        self.dashboard.set_tab_active(tab == MainTab::Dashboard);
        match tab {
            MainTab::Viewers => self.viewers.sync_from_config(),
            MainTab::Logs => self.logs.refresh_from_store_if_db(),
            MainTab::Bot => self.bot.sync_from_config(),
            MainTab::Settings => self.settings.sync_from_config(),
            _ => {}
        }
    }

    /// Activates a mounted dynamic plugin main tab by `"<uuid>:<view_id>"`.
    pub fn select_plugin_view(&mut self, key: &str) {
        if self.plugin_tabs.contains_key(key) {
            self.active_plugin_view_key = Some(key.to_string());
            self.dashboard.set_tab_active(false);
        }
    }

    /// Updates a platform badge status cached in the shell and propagates to Dashboard and Settings.
    pub fn set_platform_status(&mut self, platform: &str, status: &str, detail: &str) {
        let key = platform.trim().to_ascii_lowercase();
        let entry = self.platform_statuses.entry(key.clone()).or_default();
        if !status.is_empty() || !detail.is_empty() {
            entry.status = status.to_string();
            entry.detail = detail.to_string();
        }
        let ev = UiEvent::PlatformStatus {
            platform: key,
            status: status.to_string(),
            detail: detail.to_string(),
        };
        self.dashboard.handle_event(&ev);
        self.settings.handle_event(&ev);
    }

    /// Updates remote worker status cached in the shell and propagates to Dashboard and Settings.
    pub fn set_remote_status(
        &mut self,
        connected: bool,
        info: RemoteInfoResponse,
        err: impl Into<String>,
    ) {
        let err = err.into();
        self.remote_connected = connected;
        self.remote_info = info.clone();
        self.remote_last_err = err.clone();
        let ev = UiEvent::RemoteStatus {
            connected,
            info,
            err,
        };
        self.dashboard.handle_event(&ev);
        self.settings.handle_event(&ev);
    }

    /// Resolves `(dot_color_key, tooltip)` for a streaming platform indicator.
    pub fn resolve_platform_status(&self, platform: &str) -> (&'static str, String) {
        let cfg = self.session.config();
        let p_cfg = cfg.platforms.get(platform);
        let name = tc_ui_kit::platform_display_name(platform);

        let enabled = p_cfg.is_some_and(|c| c.enabled);
        if !enabled {
            return ("gray", format!("{name}: Inactive"));
        }
        let account = p_cfg.map(|c| c.account_name.trim()).unwrap_or("");
        if account.is_empty() {
            return ("yellow", format!("{name}: Enabled (No Channel Configured)"));
        }

        let state = self.platform_statuses.get(platform);
        let raw_status = state.map(|s| s.status.as_str()).unwrap_or("");
        let detail = state.map(|s| s.detail.as_str()).unwrap_or("");

        match raw_status {
            "connected" | "live" => {
                let tip = if detail.is_empty() {
                    format!("{name}: Live")
                } else {
                    format!("{name}: Live ({detail})")
                };
                ("green", tip)
            }
            "connecting" => {
                let tip = if detail.is_empty() {
                    format!("{name}: Connecting...")
                } else {
                    format!("{name}: Connecting... ({detail})")
                };
                ("yellow", tip)
            }
            "waiting" => {
                let tip = if detail.is_empty() {
                    format!("{name}: Waiting for stream...")
                } else {
                    format!("{name}: Waiting for stream... ({detail})")
                };
                ("yellow", tip)
            }
            "disconnected" => {
                let tip = if detail.is_empty() {
                    format!("{name}: Disconnected")
                } else {
                    format!("{name}: Disconnected ({detail})")
                };
                ("red", tip)
            }
            _ => {
                if platform == "twitch" {
                    (
                        "yellow",
                        format!("Twitch: Waiting for stream... (#{account})"),
                    )
                } else {
                    (
                        "yellow",
                        format!("{name}: Waiting for stream... ({account})"),
                    )
                }
            }
        }
    }

    /// Returns the configured panic hotkey label (default `"Ctrl+Shift+M"`).
    pub fn current_panic_hotkey(&self) -> String {
        let hk = self.session.config().safety.panic_hotkey;
        if hk.trim().is_empty() {
            "Ctrl+Shift+M".to_string()
        } else {
            hk
        }
    }

    /// Returns the configured TTS mode toggle hotkey label.
    pub fn current_mode_toggle_hotkey(&self) -> String {
        let hk = self.session.config().safety.mode_toggle_hotkey;
        if hk.trim().is_empty() {
            tc_config::DEFAULT_MODE_TOGGLE_HOTKEY.to_string()
        } else {
            hk
        }
    }

    /// Toggles panic mute across the session and updates status text.
    pub fn toggle_panic(&mut self) -> bool {
        if !self.session.config().tts.enabled {
            return self.session.is_panicked();
        }
        let panicked = self.session.toggle_panic();
        let q = self.session.queue();
        self.dashboard.sync_queue_state(q.is_paused(), panicked);
        let hk = self.current_panic_hotkey();
        if panicked {
            self.ui_ctx.set_status(format!(
                "PANIC MUTE ACTIVE — Speech halted and queue cleared. Click Unmute or press Esc / {hk} to resume."
            ));
        } else {
            self.ui_ctx
                .set_status("Panic Mute cleared. Speech queue resumed.");
        }
        panicked
    }

    /// Sets live audio gain immediately and schedules debounced disk persistence.
    pub fn set_volume_debounced(&mut self, gain: f32) {
        let clamped = gain.clamp(0.0, 1.0);
        self.volume_draft = clamped;
        self.session.set_audio_volume(clamped);
        self.pending_volume_save = Some((clamped, Instant::now() + VOLUME_SAVE_DEBOUNCE));
    }

    fn flush_debounced_volume(&mut self, force: bool) {
        let Some((gain, due)) = self.pending_volume_save else {
            return;
        };
        if force || Instant::now() >= due {
            self.pending_volume_save = None;
            let _ = self.session.persist_volume(gain);
            if let Some(ws) = self.session.ws_server() {
                ws.broadcast_state();
            }
        }
    }

    /// Opens the pending update release dialog inside Settings.
    pub fn open_pending_update_dialog(&mut self) {
        if let Some(upd) = self.pending_update.clone() {
            self.settings.open_update_dialog(upd.tag, upd.body, upd.url);
            self.select_tab(MainTab::Settings);
            self.settings.select_section(SettingsSection::About);
        }
    }

    /// Synchronizes all sub-views from `session.config()`.
    pub fn sync_all_from_config(&mut self) {
        self.dashboard.sync_from_config();
        self.viewers.sync_from_config();
        self.logs.sync_from_config();
        self.bot.sync_from_config();
        self.settings.sync_from_config();
    }

    /// Counts plugins currently awaiting native trust approval.
    pub fn untrusted_plugin_count(&self) -> usize {
        self.session
            .plugin_manager()
            .map(|mgr| {
                mgr.plugins()
                    .into_iter()
                    .filter(|p| p.state == PluginRunState::AwaitingTrust)
                    .count()
            })
            .unwrap_or(0)
    }

    /// Reconciles mounted `PluginTabHost` instances against `PluginManager`.
    pub fn sync_plugin_main_tabs(&mut self) {
        let Some(mgr) = self.session.plugin_manager() else {
            return;
        };

        let mut desired: Vec<(String, String, String, String)> = Vec::new();
        let mut desired_set: HashSet<String> = HashSet::new();

        for st in mgr.plugins() {
            if matches!(
                st.state,
                PluginRunState::Disabled | PluginRunState::AwaitingTrust
            ) {
                continue;
            }
            for vd in st.views {
                if vd.placement != pb::ViewPlacement::MainTab as i32 {
                    continue;
                }
                let key = format!("{}:{}", st.uuid, vd.id);
                let title = if vd.title.trim().is_empty() {
                    st.name.clone()
                } else {
                    vd.title.clone()
                };
                desired.push((key.clone(), st.uuid.clone(), vd.id.clone(), title));
                desired_set.insert(key);
            }
        }

        // Unmount removed plugin tabs
        let stale: Vec<String> = self
            .plugin_tabs
            .keys()
            .filter(|k| !desired_set.contains(*k))
            .cloned()
            .collect();
        for key in stale {
            self.plugin_tabs.remove(&key);
            if self.active_plugin_view_key.as_deref() == Some(key.as_str()) {
                self.select_tab(MainTab::Dashboard);
            }
        }

        // Mount new plugin tabs
        let mut order = Vec::with_capacity(desired.len());
        for (key, uuid, view_id, title) in desired {
            self.plugin_tabs.entry(key.clone()).or_insert_with(|| {
                let host =
                    PluginTabHost::new(Arc::clone(&mgr), uuid.clone(), &title, view_id.clone());
                MountedPluginMainTab {
                    key: key.clone(),
                    plugin_uuid: uuid,
                    view_id,
                    title,
                    host,
                }
            });
            order.push(key);
        }
        self.plugin_tabs_order = order;
        self.settings.sync_plugin_tabs();
    }

    /// Drains coalesced `UiEvent`s from the bus and fans them out to the shell and child views.
    pub fn drain_events(&mut self) -> usize {
        let events = self.ui_ctx.bus.drain_coalesced();
        let count = events.len();
        for ev in &events {
            self.handle_event(ev);
        }
        self.process_pending_nav();
        self.ui_ctx.prune_expired_toasts();
        count
    }

    fn handle_event(&mut self, ev: &UiEvent) {
        match ev {
            UiEvent::PlatformStatus {
                platform,
                status,
                detail,
            } => {
                let key = platform.trim().to_ascii_lowercase();
                let slot = self.platform_statuses.entry(key).or_default();
                if !status.is_empty() || !detail.is_empty() {
                    slot.status = status.clone();
                    slot.detail = detail.clone();
                }
            }
            UiEvent::RemoteStatus {
                connected,
                info,
                err,
            } => {
                self.remote_connected = *connected;
                self.remote_info = info.clone();
                self.remote_last_err = err.clone();
                let rc = self.session.remote_config();
                if rc.enabled && !rc.endpoint_url.trim().is_empty() {
                    if !connected && rc.fallback_to_local {
                        self.ui_ctx
                            .set_status("Remote worker offline — using installed local fallback.");
                    } else if !connected {
                        self.ui_ctx.set_status("Remote worker offline.");
                    } else if info.state == tc_remote::STATE_UPDATING {
                        self.ui_ctx
                            .set_status("Remote worker is updating models...");
                    } else if info.state == tc_remote::STATE_READY {
                        self.ui_ctx
                            .set_status(format!("Remote worker ready ({}).", rc.endpoint_url));
                    }
                }
            }
            UiEvent::VolumeChanged(v) => {
                self.volume_draft = v.clamp(0.0, 1.0);
            }
            UiEvent::StatusMessage(msg) => {
                self.ui_ctx.set_status(msg.clone());
            }
            UiEvent::Toast { kind, message } => {
                self.ui_ctx.push_toast(*kind, message.clone());
            }
            UiEvent::Notification { title, body } => {
                self.ui_ctx
                    .push_toast(ToastKind::Info, format!("{title}: {body}"));
            }
            UiEvent::PromptInput(req) => {
                self.active_prompt = Some(ActivePromptModal {
                    input_text: req.default_value.clone(),
                    request: req.clone(),
                });
            }
            UiEvent::PluginStatusChanged => {
                self.sync_plugin_main_tabs();
            }
            UiEvent::UpdateAvailable { tag, body, url } => {
                self.pending_update = Some(PendingUpdate {
                    tag: tag.clone(),
                    body: body.clone(),
                    url: url.clone(),
                });
                self.ui_ctx.set_status(format!(
                    "Update available: TownCrier {tag} — click 'Update' in the top bar."
                ));
                // Never interrupt an active broadcast with a modal update dialog
                let skipped = self.session.config().update.skipped_version;
                if !self.session.is_stream_live() && skipped != *tag {
                    self.settings
                        .open_update_dialog(tag.clone(), body.clone(), url.clone());
                }
            }
            UiEvent::ConfigChanged => {
                let cfg = self.session.config();
                let _ = self
                    .hotkey_registrar
                    .sync_hotkeys(&cfg.safety.panic_hotkey, &cfg.safety.mode_toggle_hotkey);
                self.sync_all_from_config();
            }
            UiEvent::ShowWindow => {
                self.hidden_in_tray = false;
                self.pending_show_window = true;
            }
            UiEvent::GlobalHotkeyPanic => {
                self.toggle_panic();
            }
            UiEvent::GlobalHotkeyModeToggle => {
                if self.session.config().tts.enabled {
                    let mode_hk = self.current_mode_toggle_hotkey();
                    let next = self.session.cycle_tts_output_mode();
                    self.ui_ctx.set_status(format!(
                        "TTS Output Mode switched to {} ({mode_hk})",
                        tc_ui_dashboard::format_tts_output_mode_label(next)
                    ));
                }
            }
            UiEvent::Shutdown => {
                self.close_requested_quit = true;
            }
            _ => {}
        }

        // Fan out to all views
        self.dashboard.handle_event(ev);
        self.viewers.handle_event(ev);
        self.logs.handle_event(ev);
        self.bot.handle_event(ev);
        self.settings.handle_event(ev);
        for tab in self.plugin_tabs.values_mut() {
            tab.host.handle_event(ev);
        }
    }

    /// Processes any queued `TopNavRequest` emitted by child views.
    pub fn process_pending_nav(&mut self) {
        let Some(req) = self.ui_ctx.pending_nav_tab.take() else {
            return;
        };
        match req {
            TopNavRequest::Dashboard => self.select_tab(MainTab::Dashboard),
            TopNavRequest::Viewers => self.select_tab(MainTab::Viewers),
            TopNavRequest::Logs => self.select_tab(MainTab::Logs),
            TopNavRequest::Bot => self.select_tab(MainTab::Bot),
            TopNavRequest::Settings => self.select_tab(MainTab::Settings),
            TopNavRequest::SettingsSection(section) => {
                self.select_tab(MainTab::Settings);
                self.settings
                    .select_section(parse_settings_section(&section));
            }
            TopNavRequest::Plugins => {
                self.select_tab(MainTab::Settings);
                self.settings.select_section(SettingsSection::Plugins);
            }
            TopNavRequest::PluginView(key) => {
                if self.plugin_tabs.contains_key(&key) {
                    self.select_plugin_view(&key);
                } else {
                    self.select_tab(MainTab::Settings);
                    self.settings
                        .select_section(SettingsSection::PluginView(key));
                }
            }
            TopNavRequest::OpenLiveLog(preset_id) => {
                let found = self
                    .logs
                    .presets
                    .iter()
                    .find(|p| p.id == preset_id || p.name == preset_id)
                    .cloned();
                if let Some(preset) = found {
                    self.logs.open_live_window(preset);
                }
            }
        }
    }

    /// Handles global keyboard shortcuts (`Ctrl+1..5`, `Ctrl+K`, `Ctrl+Shift+M`, `Esc`).
    fn handle_shortcuts(&mut self, ctx: &egui::Context) {
        if self.active_prompt.is_some() {
            return;
        }

        // Ctrl+1..5 top-level tabs
        let tab_shortcuts = [
            (Key::Num1, MainTab::Dashboard),
            (Key::Num2, MainTab::Viewers),
            (Key::Num3, MainTab::Logs),
            (Key::Num4, MainTab::Bot),
            (Key::Num5, MainTab::Settings),
        ];
        for (key, tab) in tab_shortcuts {
            if ctx.input_mut(|i| i.consume_key(egui::Modifiers::COMMAND, key)) {
                self.select_tab(tab);
            }
        }

        // Ctrl+K opens Settings search
        if ctx.input_mut(|i| i.consume_key(egui::Modifiers::COMMAND, Key::K)) {
            self.select_tab(MainTab::Settings);
            self.settings.open_search();
        }

        // Configured Panic hotkey (default Ctrl+Shift+M) + Esc
        let panic_hk = self.current_panic_hotkey();
        let panic_hit = parse_hotkey(&panic_hk)
            .ok()
            .and_then(|spec| spec.to_egui_shortcut())
            .is_some_and(|sc| ctx.input_mut(|i| i.consume_shortcut(&sc)));
        let esc_hit = ctx.input_mut(|i| i.consume_key(egui::Modifiers::NONE, Key::Escape));
        if panic_hit || esc_hit {
            self.toggle_panic();
        }

        // Configured Mode Toggle hotkey
        let mode_hk = self.current_mode_toggle_hotkey();
        let mode_hit = parse_hotkey(&mode_hk)
            .ok()
            .and_then(|spec| spec.to_egui_shortcut())
            .is_some_and(|sc| ctx.input_mut(|i| i.consume_shortcut(&sc)));
        if mode_hit && self.session.config().tts.enabled {
            let next = self.session.cycle_tts_output_mode();
            self.ui_ctx.set_status(format!(
                "TTS Output Mode switched to {} ({mode_hk})",
                tc_ui_dashboard::format_tts_output_mode_label(next)
            ));
        }
    }

    /// Renders the complete shell UI into `ui` (shared between `eframe::App::ui` and headless benchmarks).
    pub fn render_ui(&mut self, ui: &mut Ui) {
        let frame_start = Instant::now();
        self.ui_ctx.frame_counter = self.ui_ctx.frame_counter.saturating_add(1);

        if !self.applied_initial_scale {
            self.applied_initial_scale = true;
            let scale = self.session.config().ui_scale;
            apply_ui_scale(ui.ctx(), &scale);
        }

        // Show splash screen if still initializing asynchronously
        if let Some(splash) = &mut self.splash {
            if !splash.finished {
                egui::CentralPanel::default()
                    .frame(Frame::NONE.fill(COLOR_OBSIDIAN_SLATE))
                    .show(ui, |ui| {
                        splash.ui(ui);
                    });
                self.record_frame_time(frame_start);
                return;
            }
            self.splash = None;
        }

        self.drain_events();
        if self.pending_show_window {
            self.pending_show_window = false;
            self.hidden_in_tray = false;
            ui.ctx().send_viewport_cmd(ViewportCommand::Visible(true));
            ui.ctx().send_viewport_cmd(ViewportCommand::Focus);
        }
        self.flush_debounced_volume(false);
        self.handle_shortcuts(ui.ctx());

        // Top Header Bar
        egui::Panel::top("tc_shell_header")
            .frame(
                Frame::NONE
                    .fill(COLOR_FOOTER_SURFACE)
                    .inner_margin(Margin::symmetric(10, 6))
                    .stroke(Stroke::new(1.0, COLOR_CARD_HEADER_SEP)),
            )
            .show(ui, |ui| {
                render_header_bar(self, ui);
            });

        // Bottom Status Bar
        egui::Panel::bottom("tc_shell_status_bar")
            .frame(
                Frame::NONE
                    .fill(COLOR_FOOTER_SURFACE)
                    .inner_margin(Margin::symmetric(10, 5))
                    .stroke(Stroke::new(1.0, COLOR_CARD_HEADER_SEP)),
            )
            .show(ui, |ui| {
                render_status_bar(self, ui);
            });

        // Central View Router
        egui::CentralPanel::default()
            .frame(
                Frame::NONE
                    .fill(COLOR_OBSIDIAN_SLATE)
                    .inner_margin(Margin::symmetric(12, 10)),
            )
            .show(ui, |ui| {
                if let Some(key) = self.active_plugin_view_key.clone() {
                    if let Some(tab) = self.plugin_tabs.get_mut(&key) {
                        tab.host.ui(ui, &mut self.ui_ctx);
                    } else {
                        self.active_plugin_view_key = None;
                        self.dashboard.ui(ui, &mut self.ui_ctx);
                    }
                } else {
                    match self.active_tab {
                        MainTab::Dashboard => self.dashboard.ui(ui, &mut self.ui_ctx),
                        MainTab::Viewers => self.viewers.ui(ui, &mut self.ui_ctx),
                        MainTab::Logs => self.logs.ui(ui, &mut self.ui_ctx),
                        MainTab::Bot => self.bot.ui(ui, &mut self.ui_ctx),
                        MainTab::Settings => self.settings.ui(ui, &mut self.ui_ctx),
                    }
                }
            });

        // Any view may enqueue a TopNavRequest during its render pass
        self.process_pending_nav();

        // Modal prompt dialog
        self.render_prompt_modal(ui.ctx());

        // Transient toast overlay
        header::render_toast_overlay(self, ui);

        // Poll live-tail event log updates even when Logs tab is not active (for pop-out windows).
        self.logs.poll_live_updates(Some(ui.ctx()));

        // Detached Live Log pop-out multi-viewports
        self.render_detached_live_log_viewports(ui.ctx());

        // Sync tray state
        self.tray.update_state(&tc_ui_kit::TrayState {
            tooltip: format!("TownCrier — {}", self.ui_ctx.status_message),
            panicked: self.session.is_panicked(),
            paused: self.session.queue().is_paused(),
            tts_enabled: self.session.config().tts.enabled,
            hidden_in_tray: self.hidden_in_tray,
        });

        self.record_frame_time(frame_start);
    }

    fn render_detached_live_log_viewports(&mut self, ctx: &egui::Context) {
        if self.logs.open_live_windows().is_empty() {
            return;
        }
        let entries = self.logs.entries().to_vec();
        let latest_sid = self.logs.latest_session_id;
        let media = Arc::clone(&self.ui_ctx.media);
        let rt = self.rt.clone();
        let mut submitted = Vec::new();
        let windows = self.logs.open_live_windows();
        for win in windows.iter_mut() {
            if let Some(req) = win.show_viewport(ctx, &entries, latest_sid, &media, Some(&rt)) {
                submitted.push(req);
            }
        }
        windows.retain(|w| w.open);
        for req in submitted {
            let target_label = req.target.label();
            let text = req.text.clone();
            tc_ui_logs::ChatComposerState::dispatch_to_session(
                Arc::clone(&self.session),
                &self.rt,
                req,
                move |res| {
                    if let Err(err) = res {
                        tracing::warn!(
                            "Detached live log send chat failed ({target_label}): {err}"
                        );
                    }
                },
            );
            self.ui_ctx.set_status(format!(
                "Queued outbound chat message ({target_label}): {text}"
            ));
        }
    }

    fn render_prompt_modal(&mut self, ctx: &egui::Context) {
        let Some(mut modal) = self.active_prompt.take() else {
            return;
        };
        let mut keep_open = true;
        let mut reply: Option<(String, bool)> = None;

        egui::Window::new(&modal.request.title)
            .id(egui::Id::unique("tc_shell_prompt_modal"))
            .collapsible(false)
            .resizable(false)
            .default_size(Vec2::new(380.0, 140.0))
            .anchor(egui::Align2::CENTER_CENTER, Vec2::ZERO)
            .frame(
                Frame::NONE
                    .fill(tc_ui_kit::COLOR_CARD_SURFACE)
                    .stroke(Stroke::new(1.0, COLOR_CARD_BORDER))
                    .corner_radius(CornerRadius::same(10))
                    .inner_margin(Margin::symmetric(16, 14)),
            )
            .open(&mut keep_open)
            .show(ctx, |ui| {
                ui.set_min_width(340.0);
                if !modal.request.prompt.trim().is_empty() {
                    ui.label(
                        RichText::new(&modal.request.prompt)
                            .size(13.0)
                            .color(COLOR_SLATE_MUTED),
                    );
                    ui.add_space(8.0);
                }
                ui.add(
                    egui::TextEdit::singleline(&mut modal.input_text)
                        .desired_width(ui.available_width()),
                );
                ui.add_space(10.0);
                ui.horizontal(|ui| {
                    if tc_ui_kit::primary_button(ui, "OK").clicked() {
                        reply = Some((modal.input_text.clone(), true));
                    }
                    if ui.button("Cancel").clicked() {
                        reply = Some((modal.request.default_value.clone(), false));
                    }
                });
            });

        if !keep_open && reply.is_none() {
            reply = Some((modal.request.default_value.clone(), false));
        }

        if let Some(res) = reply {
            if let Some(tx) = modal.request.reply.lock().take() {
                let _ = tx.send(res);
            }
        } else {
            self.active_prompt = Some(modal);
        }
    }

    fn record_frame_time(&mut self, start: Instant) {
        let ms = start.elapsed().as_secs_f32() * 1000.0;
        if self.frame_times_ms.len() >= FRAME_SAMPLE_CAPACITY {
            self.frame_times_ms.pop_front();
        }
        self.frame_times_ms.push_back(ms);
        self.last_frame_start = Some(start);
    }

    /// Rolling mean frame duration in milliseconds over the last 60 frames.
    pub fn avg_frame_ms(&self) -> f32 {
        if self.frame_times_ms.is_empty() {
            return 0.0;
        }
        let sum: f32 = self.frame_times_ms.iter().sum();
        sum / self.frame_times_ms.len() as f32
    }

    /// Rolling FPS derived from the mean frame duration.
    pub fn rolling_fps(&self) -> f32 {
        let avg = self.avg_frame_ms();
        if avg <= 0.0001 {
            0.0
        } else {
            (1000.0 / avg).min(999.0)
        }
    }

    /// Handles window close request, respecting tray minimize-on-close policy.
    pub fn handle_close_request(&mut self, ctx: &egui::Context) -> bool {
        let keep_in_tray = self.session.config().tray.effective_keep_in_tray_on_close();
        if keep_in_tray && self.tray.is_available() && !self.close_requested_quit {
            self.hidden_in_tray = true;
            self.tray.set_visible(true);
            ctx.send_viewport_cmd(ViewportCommand::CancelClose);
            ctx.send_viewport_cmd(ViewportCommand::Visible(false));
            return false;
        }
        self.shutdown();
        true
    }

    /// Persists window geometry and flushes debounced settings during clean shutdown.
    pub fn shutdown(&mut self) {
        if self.shutdown_completed {
            return;
        }
        self.shutdown_completed = true;
        self.flush_debounced_volume(true);
        if !self.hidden_in_tray {
            let _ = self.session.save_window_geometry(
                self.last_window_w,
                self.last_window_h,
                self.last_window_maximized,
            );
        }
        if let Some(id) = self.plugin_status_sub_id.take() {
            if let Some(mgr) = self.session.plugin_manager() {
                mgr.unsubscribe_status_change(id);
            }
        }
        self.hotkey_registrar.close();
        self.plugin_tabs.clear();
        self.plugin_tabs_order.clear();
    }

    /// Polls tray actions and dispatches them into the shell.
    fn poll_tray(&mut self, ctx: &egui::Context) {
        while let Some(action) = self.tray.poll_action() {
            match action {
                tc_ui_kit::TrayAction::ShowWindow => {
                    self.hidden_in_tray = false;
                    ctx.send_viewport_cmd(ViewportCommand::Visible(true));
                    ctx.send_viewport_cmd(ViewportCommand::Focus);
                }
                tc_ui_kit::TrayAction::TogglePanic => {
                    self.toggle_panic();
                }
                tc_ui_kit::TrayAction::CycleTtsMode => {
                    let next = self.session.cycle_tts_output_mode();
                    self.ui_ctx.set_status(format!(
                        "TTS Output Mode switched to {}",
                        tc_ui_dashboard::format_tts_output_mode_label(next)
                    ));
                }
                tc_ui_kit::TrayAction::ToggleTtsEnabled => {
                    let _ = self.session.update_config(|c| {
                        c.tts.enabled = !c.tts.enabled;
                    });
                    self.sync_all_from_config();
                }
                tc_ui_kit::TrayAction::Quit => {
                    self.close_requested_quit = true;
                    ctx.send_viewport_cmd(ViewportCommand::Close);
                }
            }
        }
    }
}

impl eframe::App for TownCrierApp {
    fn ui(&mut self, ui: &mut egui::Ui, _frame: &mut eframe::Frame) {
        let ctx = ui.ctx().clone();
        self.poll_tray(&ctx);

        // Track normal window geometry in OS logical pixels (accounting for egui zoom_factor)
        // and clamp an oversized restored window to fit the active monitor once known.
        let zoom = ctx.zoom_factor();
        let mut resize_target: Option<Vec2> = None;
        ctx.input(|i| {
            let vp = i.viewport();
            self.last_window_maximized = vp.maximized.unwrap_or(self.last_window_maximized);
            if !self.last_window_maximized {
                if let Some(rect) = vp.inner_rect {
                    if !self.clamped_initial_window {
                        if let Some(mon) = vp.monitor_size {
                            self.clamped_initial_window = true;
                            if let Some(target) = clamped_initial_window_inner_size(rect, mon, zoom)
                            {
                                resize_target = Some(target);
                                if let Some((w, h)) = persisted_window_size_from_inner_rect(
                                    egui::Rect::from_min_size(egui::Pos2::ZERO, target),
                                    zoom,
                                ) {
                                    self.last_window_w = w;
                                    self.last_window_h = h;
                                }
                                return;
                            }
                        }
                    }
                    if let Some((w, h)) = persisted_window_size_from_inner_rect(rect, zoom) {
                        self.last_window_w = w;
                        self.last_window_h = h;
                    }
                }
            }
        });
        if let Some(target) = resize_target {
            ctx.send_viewport_cmd(ViewportCommand::InnerSize(target));
        }

        if ctx.input(|i| i.viewport().close_requested()) {
            let _ = self.handle_close_request(&ctx);
        }

        self.render_ui(ui);
    }

    fn on_exit(&mut self, _gl: Option<&eframe::glow::Context>) {
        self.shutdown();
    }
}

/// Converts `egui`'s `ViewportInfo::inner_rect` (in egui points) into OS logical pixels
/// matching `ViewportBuilder::with_inner_size` before `apply_ui_scale` runs on startup.
pub fn persisted_window_size_from_inner_rect(
    rect: egui::Rect,
    zoom_factor: f32,
) -> Option<(i32, i32)> {
    let zoom = if zoom_factor.is_finite() && zoom_factor > 0.1 {
        zoom_factor
    } else {
        1.0
    };
    let w = (rect.width() * zoom).round() as i32;
    let h = (rect.height() * zoom).round() as i32;
    if w >= tc_config::MIN_WINDOW_WIDTH && h >= tc_config::MIN_WINDOW_HEIGHT {
        Some((w, h))
    } else {
        None
    }
}

/// Returns a clamped `ViewportCommand::InnerSize` target (in egui points) when the initial
/// window exceeds the active monitor minus OS chrome headroom.
pub fn clamped_initial_window_inner_size(
    inner_rect: egui::Rect,
    monitor_size: egui::Vec2,
    zoom_factor: f32,
) -> Option<egui::Vec2> {
    let zoom = if zoom_factor.is_finite() && zoom_factor > 0.1 {
        zoom_factor
    } else {
        1.0
    };
    let max_w = (monitor_size.x - 16.0 / zoom)
        .max((tc_ui_kit::MIN_WINDOW_WIDTH / zoom).min(monitor_size.x));
    let max_h = (monitor_size.y - 80.0 / zoom)
        .max((tc_ui_kit::MIN_WINDOW_HEIGHT / zoom).min(monitor_size.y));
    if inner_rect.width() > max_w + 1.0 || inner_rect.height() > max_h + 1.0 {
        Some(egui::vec2(
            inner_rect.width().min(max_w),
            inner_rect.height().min(max_h),
        ))
    } else {
        None
    }
}

impl Drop for TownCrierApp {
    fn drop(&mut self) {
        self.shutdown();
    }
}

fn parse_settings_section(key: &str) -> SettingsSection {
    match key.trim().to_ascii_lowercase().as_str() {
        "general" => SettingsSection::General,
        "tts" | "text_to_speech" | "text-to-speech" | "voices" => SettingsSection::TextToSpeech,
        "audio" | "audio_devices" | "devices" => SettingsSection::AudioDevices,
        "translation" | "translate" => SettingsSection::Translation,
        "stt" | "speech_recognition" | "voice" => SettingsSection::SpeechRecognition,
        "subtitles" => SettingsSection::Subtitles,
        "rules" | "safety" | "rules_safety" => SettingsSection::RulesSafety,
        "obs" | "overlays" | "obs_overlays" => SettingsSection::ObsOverlays,
        "remote" | "remote_processing" => SettingsSection::RemoteProcessing,
        "logs" | "backups" | "logs_backups" => SettingsSection::LogsBackups,
        "plugins" => SettingsSection::Plugins,
        "twitch" => SettingsSection::Twitch,
        "youtube" => SettingsSection::YouTube,
        "tiktok" => SettingsSection::TikTok,
        "kick" => SettingsSection::Kick,
        "about" | "updates" => SettingsSection::About,
        other => {
            if let Some(id) = other.strip_prefix("plugin:") {
                SettingsSection::PluginView(id.to_string())
            } else {
                SettingsSection::General
            }
        }
    }
}

#[cfg(test)]
mod tests;
