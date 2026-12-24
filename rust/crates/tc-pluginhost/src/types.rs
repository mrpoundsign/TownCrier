//! Core plugin host types, callbacks, status snapshots, log ring buffer, and cancellation token.
//!
//! Ported from Go `internal/pluginhost/types.go`.

use std::collections::BTreeMap;
use std::sync::atomic::{AtomicU8, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use chrono::Local;
use parking_lot::{Condvar, Mutex};
use tc_config::Config;
use tc_proto::plugin::v1 as pb;
use tc_secrets::SecretStore;

pub(crate) const MAX_LOG_LINES: usize = 200;

/// Lifecycle state of a discovered plugin.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum RunState {
    Running,
    Disabled,
    AwaitingTrust,
    Error,
    Stopped,
}

impl RunState {
    /// Returns the canonical Go-compatible string identifier for this state.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Running => "running",
            Self::Disabled => "disabled",
            Self::AwaitingTrust => "awaiting_trust",
            Self::Error => "error",
            Self::Stopped => "stopped",
        }
    }
}

impl std::fmt::Display for RunState {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(self.as_str())
    }
}

/// TTS synthesis request issued by a plugin.
#[derive(Debug, Clone, PartialEq)]
pub struct SpeakRequest {
    pub plugin_uuid: String,
    pub text: String,
    pub voice_id: String,
    pub speed: f32,
    pub priority: i32,
    pub username: String,
}

/// Result of running `InvokeBeforeTTS` middleware across subscribed plugins.
#[derive(Debug, Clone, PartialEq)]
pub struct BeforeTtsResult {
    pub consume: bool,
    pub final_text: String,
    pub final_voice: String,
    pub final_speed: f32,
}

/// Callback closure aliases matching Go `pluginhost.HostCallbacks`.
pub type SpeakFn = Arc<dyn Fn(SpeakRequest) -> Result<(), String> + Send + Sync>;
pub type OverlayBroadcastFn = Arc<dyn Fn(&str, &str, &str) + Send + Sync>;
pub type StatusChangeFn = Arc<dyn Fn() + Send + Sync>;
pub type GetConfigFn = Arc<dyn Fn() -> Config + Send + Sync>;
pub type UpdateConfigFn =
    Arc<dyn Fn(&mut dyn FnMut(&mut Config)) -> Result<(), String> + Send + Sync>;
pub type SendChatFn =
    Arc<dyn Fn(&CancelToken, &str, &pb::SendChatRequest) -> Result<(), String> + Send + Sync>;
pub type ModerateFn =
    Arc<dyn Fn(&CancelToken, &str, &pb::ModerateRequest) -> Result<(), String> + Send + Sync>;
pub type GetVarFn = Arc<
    dyn Fn(
            &CancelToken,
            &str,
            &pb::GetVarRequest,
        ) -> Result<(Option<pb::ActionValue>, bool), String>
        + Send
        + Sync,
>;
pub type SetVarFn =
    Arc<dyn Fn(&CancelToken, &str, &pb::SetVarRequest) -> Result<(), String> + Send + Sync>;
pub type EmitTriggerFn =
    Arc<dyn Fn(&CancelToken, &str, &pb::EmitTriggerRequest) -> Result<(), String> + Send + Sync>;
pub type RunBotActionFn =
    Arc<dyn Fn(&CancelToken, &str, &pb::RunBotActionRequest) -> Result<(), String> + Send + Sync>;
pub type ObsFn = Arc<
    dyn Fn(&CancelToken, &str, &pb::ObsRequest) -> Result<pb::ObsResponse, String> + Send + Sync,
>;
pub type PlaySoundFn = Arc<
    dyn Fn(&CancelToken, &str, &pb::PlaySoundRequest) -> Result<pb::PlaySoundResponse, String>
        + Send
        + Sync,
>;
pub type GroupFn = Arc<
    dyn Fn(&CancelToken, &str, &pb::GroupRequest) -> Result<pb::GroupResponse, String>
        + Send
        + Sync,
>;
pub type ListVarsFn = Arc<
    dyn Fn(&CancelToken, &str, &pb::ListVarsRequest) -> Result<pb::ListVarsResponse, String>
        + Send
        + Sync,
>;
pub type PlatformActionFn = Arc<
    dyn Fn(
            &CancelToken,
            &str,
            &pb::PlatformActionRequest,
        ) -> Result<pb::PlatformActionResponse, String>
        + Send
        + Sync,
>;
pub type BotControlFn = Arc<
    dyn Fn(&CancelToken, &str, &pb::BotControlRequest) -> Result<pb::BotControlResponse, String>
        + Send
        + Sync,
>;
pub type QueryEventLogsFn = Arc<
    dyn Fn(
            &CancelToken,
            &str,
            &pb::QueryEventLogsRequest,
        ) -> Result<pb::QueryEventLogsResponse, String>
        + Send
        + Sync,
>;
pub type ListSessionsFn = Arc<
    dyn Fn(&CancelToken, &str, &pb::ListSessionsRequest) -> Result<pb::ListSessionsResponse, String>
        + Send
        + Sync,
>;
pub type GetChatFilterConfigFn = Arc<
    dyn Fn(&CancelToken, &str) -> Result<pb::GetChatFilterConfigResponse, String> + Send + Sync,
>;
pub type LlmChatFn = Arc<
    dyn Fn(&CancelToken, &str, &pb::LlmChatRequest) -> Result<pb::LlmChatResponse, String>
        + Send
        + Sync,
>;
pub type GetOverlayThemeFn =
    Arc<dyn Fn(&CancelToken, &str) -> Result<pb::GetOverlayThemeResponse, String> + Send + Sync>;

/// Integrates `tc-pluginhost` with TownCrier's Session, Config, Secrets, Bot Engine, and WebSocket server.
#[derive(Default, Clone)]
pub struct HostCallbacks {
    pub app_version: String,
    pub on_speak: Option<SpeakFn>,
    pub on_overlay_broadcast: Option<OverlayBroadcastFn>,
    pub on_status_change: Option<StatusChangeFn>,
    pub get_config: Option<GetConfigFn>,
    pub update_config: Option<UpdateConfigFn>,
    pub on_send_chat: Option<SendChatFn>,
    pub on_moderate: Option<ModerateFn>,
    pub on_get_var: Option<GetVarFn>,
    pub on_set_var: Option<SetVarFn>,
    pub on_emit_trigger: Option<EmitTriggerFn>,
    pub on_run_bot_action: Option<RunBotActionFn>,
    pub on_obs: Option<ObsFn>,
    pub on_play_sound: Option<PlaySoundFn>,
    pub on_group: Option<GroupFn>,
    pub on_list_vars: Option<ListVarsFn>,
    pub on_platform_action: Option<PlatformActionFn>,
    pub on_bot_control: Option<BotControlFn>,
    pub on_query_event_logs: Option<QueryEventLogsFn>,
    pub on_list_sessions: Option<ListSessionsFn>,
    pub on_get_chat_filter_config: Option<GetChatFilterConfigFn>,
    pub on_llm_chat: Option<LlmChatFn>,
    pub on_get_overlay_theme: Option<GetOverlayThemeFn>,
}

/// Configures a pluginhost [`crate::Manager`].
#[derive(Default)]
pub struct Options {
    /// Directory containing `wasm/` and `native/` plugin subfolders.
    pub base_dir: String,
    /// Path to `plugins_kv.db` (`":memory:"` in tests; empty uses `base_dir/plugins_kv.db` or `":memory:"`).
    pub kv_db_path: String,
    /// Optional working directory overrides keyed by plugin UUID (case-insensitive) for native plugins.
    pub plugin_work_dirs: BTreeMap<String, String>,
    /// Secret store used for plugin `SETTING_FIELD_TYPE_PASSWORD` fields.
    pub secrets: Option<Arc<dyn SecretStore>>,
    /// Host integration callbacks.
    pub callbacks: HostCallbacks,
}

/// Summarizes one discovered plugin for UI rendering and diagnostics.
#[derive(Debug, Clone)]
pub struct PluginStatus {
    pub instance_id: u64,
    pub uuid: String,
    pub name: String,
    pub version: String,
    pub author: String,
    pub description: String,
    pub runtime: pb::RuntimeKind,
    pub path: String,
    pub binary_path: String,
    pub binary_sha256: String,
    pub api_version: String,
    pub required_capabilities: Vec<String>,
    pub permissions: Option<pb::Permissions>,
    pub allowed_hosts: Vec<String>,
    pub has_global_settings: bool,
    pub global_schema: Vec<pb::SettingField>,
    pub action_count: usize,
    pub actions: Vec<pb::ActionDescriptor>,
    pub action_visuals: BTreeMap<String, pb::ActionVisualState>,
    pub triggers: Vec<pb::TriggerDescriptor>,
    pub views: Vec<pb::ViewDescriptor>,
    pub overlay_widgets: Vec<pb::OverlayWidgetDescriptor>,
    pub state: RunState,
    pub error: String,
    pub api_error: Option<pb::ApiError>,
}

/// Delivers a plugin-initiated snapshot or incremental patch for an active view.
#[derive(Debug, Clone)]
pub struct PluginUiUpdate {
    pub plugin_uuid: String,
    pub view_id: String,
    pub snapshot: Option<pb::UiSnapshot>,
    pub patch: Option<pb::UiPatchBatch>,
}

/// Bounded ring buffer capturing the latest 200 log lines for a plugin.
#[derive(Debug, Default)]
pub struct LogBuffer {
    lines: Mutex<Vec<String>>,
}

impl LogBuffer {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn append(&self, line: &str) {
        let ts = Local::now().format("%H:%M:%S");
        let entry = format!("{ts} {line}");
        let mut lines = self.lines.lock();
        lines.push(entry);
        if lines.len() > MAX_LOG_LINES {
            let excess = lines.len() - MAX_LOG_LINES;
            lines.drain(0..excess);
        }
    }

    pub fn snapshot(&self) -> Vec<String> {
        self.lines.lock().clone()
    }
}

/// Reason a [`CancelToken`] transitioned to cancelled.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CancelKind {
    Canceled,
    DeadlineExceeded,
}

const STATE_ACTIVE: u8 = 0;
const STATE_CANCELED: u8 = 1;
const STATE_DEADLINE: u8 = 2;

struct CancelInner {
    state: AtomicU8,
    deadline: Mutex<Option<Instant>>,
    parents: Mutex<Vec<CancelToken>>,
    wait_lock: Mutex<()>,
    cvar: Condvar,
    children: Mutex<Vec<std::sync::Weak<CancelInner>>>,
}

impl CancelInner {
    fn trigger(self: &Arc<Self>, kind: CancelKind) {
        let next = match kind {
            CancelKind::Canceled => STATE_CANCELED,
            CancelKind::DeadlineExceeded => STATE_DEADLINE,
        };
        if self
            .state
            .compare_exchange(STATE_ACTIVE, next, Ordering::SeqCst, Ordering::SeqCst)
            .is_err()
        {
            return;
        }
        {
            let _g = self.wait_lock.lock();
            self.cvar.notify_all();
        }
        let kids = std::mem::take(&mut *self.children.lock());
        for w in kids {
            if let Some(child) = w.upgrade() {
                child.trigger(kind);
            }
        }
    }

    fn check_state(&self) -> Option<CancelKind> {
        match self.state.load(Ordering::SeqCst) {
            STATE_CANCELED => return Some(CancelKind::Canceled),
            STATE_DEADLINE => return Some(CancelKind::DeadlineExceeded),
            _ => {}
        }
        if let Some(dl) = *self.deadline.lock() {
            if Instant::now() >= dl {
                let _ = self.state.compare_exchange(
                    STATE_ACTIVE,
                    STATE_DEADLINE,
                    Ordering::SeqCst,
                    Ordering::SeqCst,
                );
                return Some(CancelKind::DeadlineExceeded);
            }
        }
        let parents = self.parents.lock();
        for p in parents.iter() {
            if let Some(k) = p.cancel_reason() {
                return Some(k);
            }
        }
        None
    }
}

/// Lightweight cooperative cancellation and deadline token (Go `context.Context` analog).
#[derive(Clone)]
pub struct CancelToken {
    inner: Arc<CancelInner>,
}

impl Default for CancelToken {
    fn default() -> Self {
        Self::new()
    }
}

impl CancelToken {
    pub fn new() -> Self {
        Self {
            inner: Arc::new(CancelInner {
                state: AtomicU8::new(STATE_ACTIVE),
                deadline: Mutex::new(None),
                parents: Mutex::new(Vec::new()),
                wait_lock: Mutex::new(()),
                cvar: Condvar::new(),
                children: Mutex::new(Vec::new()),
            }),
        }
    }

    /// Creates a child token cancelled when either `self` is cancelled or `timeout` elapses.
    pub fn with_timeout(&self, timeout: Duration) -> Self {
        let dl = Instant::now() + timeout;
        let child = self.child();
        let effective = match self.deadline() {
            Some(parent_dl) if parent_dl < dl => parent_dl,
            _ => dl,
        };
        *child.inner.deadline.lock() = Some(effective);
        child
    }

    /// Creates a child token linked to `self`.
    pub fn child(&self) -> Self {
        let child = Self::new();
        *child.inner.deadline.lock() = self.deadline();
        if let Some(reason) = self.cancel_reason() {
            child.inner.trigger(reason);
        } else {
            child.inner.parents.lock().push(self.clone());
            self.inner
                .children
                .lock()
                .push(Arc::downgrade(&child.inner));
        }
        child
    }

    /// Also links an additional parent token so cancelling `other` cancels `self`.
    pub fn link_parent(&self, other: &CancelToken) {
        if let Some(reason) = other.cancel_reason() {
            self.inner.trigger(reason);
        } else {
            self.inner.parents.lock().push(other.clone());
            other
                .inner
                .children
                .lock()
                .push(Arc::downgrade(&self.inner));
        }
    }

    pub fn cancel(&self) {
        self.inner.trigger(CancelKind::Canceled);
    }

    pub fn deadline(&self) -> Option<Instant> {
        let mut dl = *self.inner.deadline.lock();
        for p in self.inner.parents.lock().iter() {
            if let Some(pdl) = p.deadline() {
                dl = Some(match dl {
                    Some(cur) if cur <= pdl => cur,
                    _ => pdl,
                });
            }
        }
        dl
    }

    pub fn remaining(&self) -> Option<Duration> {
        self.deadline()
            .map(|d| d.saturating_duration_since(Instant::now()))
    }

    pub fn cancel_reason(&self) -> Option<CancelKind> {
        self.inner.check_state()
    }

    pub fn is_cancelled(&self) -> bool {
        self.cancel_reason().is_some()
    }

    /// Blocks until this token is cancelled or its deadline expires.
    pub fn wait_cancelled(&self) -> CancelKind {
        loop {
            if let Some(reason) = self.cancel_reason() {
                return reason;
            }
            let mut guard = self.inner.wait_lock.lock();
            if let Some(reason) = self.cancel_reason() {
                return reason;
            }
            if let Some(dl) = self.deadline() {
                let now = Instant::now();
                if now >= dl {
                    self.inner.trigger(CancelKind::DeadlineExceeded);
                    return CancelKind::DeadlineExceeded;
                }
                let _ = self.inner.cvar.wait_for(&mut guard, dl - now);
            } else {
                self.inner.cvar.wait(&mut guard);
            }
        }
    }
}

impl std::fmt::Debug for CancelToken {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("CancelToken")
            .field("reason", &self.cancel_reason())
            .finish()
    }
}
