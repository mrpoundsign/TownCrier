//! TownCrier Bot Automation Engine coordinating triggers, commands, Whisper voice
//! commands, execution queues, timers, OBS v5 auto-connect, Deck visuals, and
//! stream session variable lifecycle.
//!
//! Ported from Go `internal/bot/engine.go`.

use std::collections::{HashMap, HashSet};
use std::future::Future;
use std::pin::Pin;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use chrono::{DateTime, Duration as ChronoDuration, SubsecRound, Utc};
use parking_lot::{Mutex, RwLock};
use reqwest::Client as HttpClient;
use serde::{Deserialize, Serialize};
use tc_chat::{Event, EventKind};
use tc_config::{
    default_bot_automation_config, BotAutomationConfig, BotCommandDef, BotOBSConfig, BotTriggerDef,
    Config, DEFAULT_OBS_HOST, DEFAULT_OBS_PORT, DEFAULT_VOICE_WAKE_WINDOW_SEC,
};
use tc_obs::{
    Client as ObsClient, ClientStatus as ObsClientStatus, ConnectionState, Event as ObsEvent,
};
use tc_proto::plugin::v1::ActionArgs;
use tokio::sync::watch;

use crate::deck_visual::{default_bot_action_visual, ActionVisual};
use crate::error::{BotError, BotResult};
use crate::queues::{QueueManager, QueueStat};
use crate::store::{
    merge_stream_identities, stream_identity_matches_any, SessionMetaUpdate, Store, VarEntry,
};
use crate::subactions::ExecState;
use crate::trace::{mask_sensitive_value, trace_action_label, ActionRunResult, StepStatus};
use crate::triggers::{
    build_event_args, match_command_pattern, match_platform_trigger, match_voice_phrase,
    strip_reply_mention_for_command, user_authorized_for_command, CooldownTracker,
};
use crate::voice_match::{
    normalize_voice_text, strip_wake_word, VoiceCommandMatch, VoiceTranscriptEvent,
};

pub type BoxFuture<T> = Pin<Box<dyn Future<Output = T> + Send + 'static>>;

/// Platform-native bot sub-action request (Twitch shoutout/clip/chat modes,
/// YouTube broadcast/cuepoint, Kick channel/reward, etc.).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PlatformActionRequest {
    pub platform: String,
    pub operation: String,
    pub mode: String,
    pub target: String,
    pub reward_id: String,
    pub text: String,
    pub description: String,
    pub color: String,
    pub send_as: String,
    pub category: String,
    pub tags: Vec<String>,
    pub duration: i32,
    pub choices: Vec<String>,
    pub cost: i32,
    pub count: i32,
    pub prompt: String,
    pub additive: bool,
    pub extra_id: String,
}

/// Metadata returned by a platform-native bot sub-action.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PlatformActionResult {
    pub clip_url: String,
    pub resolved_user: String,
    pub resolved_display: String,
    pub resolved_id: String,
    pub resolved_title: String,
    pub stream_title: String,
    pub category: String,
    pub category_id: String,
    pub tags: Vec<String>,
    pub profile_image_url: String,
    pub description: String,
    pub broadcaster_type: String,
    pub created_at: String,
    pub user_exists: Option<bool>,
    pub is_following: Option<bool>,
    pub followed_at: Option<DateTime<Utc>>,
    pub int_result: i32,
    pub bool_result: Option<bool>,
    pub json_result: String,
}

/// Broadcaster's current or most recent stream metadata for lazy template interpolation.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ChannelInfo {
    pub title: String,
    pub category: String,
}

/// Request to toggle bot actions, commands, timers, or action groups.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct BotControlRequest {
    pub operation: String,
    pub target: String,
    pub mode: String,
}

/// Exported Deck action descriptor combining action metadata with live or default visual.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DeckActionEntry {
    pub id: String,
    pub name: String,
    pub group: String,
    pub enabled: bool,
    pub visual: ActionVisual,
}

/// Request payload for `HostBridge::speak_tts_with_options`.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct SpeakTtsRequest {
    pub text: String,
    pub voice_id: String,
    pub speed: f32,
    pub pitch: f32,
    pub has_pitch: bool,
    pub priority: i32,
    pub username: String,
    pub output_id: String,
}

pub type GetConfigFn = Arc<dyn Fn() -> Config + Send + Sync>;
pub type IsStreamLiveFn = Arc<dyn Fn() -> bool + Send + Sync>;
pub type SpeakTtsFn = Arc<dyn Fn(String, String, f32, i32, String) -> BotResult<()> + Send + Sync>;
pub type SpeakTtsOnOutputFn =
    Arc<dyn Fn(String, String, f32, i32, String, String) -> BotResult<()> + Send + Sync>;
pub type SpeakTtsWithOptionsFn = Arc<dyn Fn(SpeakTtsRequest) -> BotResult<()> + Send + Sync>;
pub type PlaySoundFn = Arc<dyn Fn(String) -> BotResult<()> + Send + Sync>;
pub type PlaySoundWithOptionsFn =
    Arc<dyn Fn(String, String, String, f32) -> BoxFuture<BotResult<()>> + Send + Sync>;
pub type SendChatFn = Arc<
    dyn Fn(String, String, String, String, bool, String) -> BoxFuture<BotResult<()>> + Send + Sync,
>;
pub type ConnectedChatPlatformsFn = Arc<dyn Fn() -> Vec<String> + Send + Sync>;
pub type ModerateFn = Arc<
    dyn Fn(String, String, String, String, String, i32, String) -> BoxFuture<BotResult<()>>
        + Send
        + Sync,
>;
pub type UpdateRedemptionStatusFn =
    Arc<dyn Fn(String, String, String, String) -> BoxFuture<BotResult<()>> + Send + Sync>;
pub type PlatformActionFn =
    Arc<dyn Fn(PlatformActionRequest) -> BoxFuture<BotResult<PlatformActionResult>> + Send + Sync>;
pub type LookupChannelInfoFn =
    Arc<dyn Fn(String, String, String) -> BoxFuture<BotResult<ChannelInfo>> + Send + Sync>;
pub type LookupBroadcasterInfoFn = Arc<dyn Fn(String) -> (String, String, String) + Send + Sync>;
pub type OverlayBroadcastFn = Arc<dyn Fn(String, String, String) + Send + Sync>;
pub type SetOverlayObjectVisibleFn = Arc<dyn Fn(&str, &str) -> BotResult<bool> + Send + Sync>;
pub type IsOverlayObjectVisibleFn = Arc<dyn Fn(&str) -> Option<bool> + Send + Sync>;
pub type RunPluginActionFn = Arc<
    dyn Fn(String, String, ActionArgs) -> BoxFuture<BotResult<(bool, Option<ActionArgs>)>>
        + Send
        + Sync,
>;
pub type RunStreamerBotActionFn =
    Arc<dyn Fn(String, HashMap<String, String>) -> BoxFuture<BotResult<()>> + Send + Sync>;
pub type GetObsPasswordFn = Arc<dyn Fn() -> String + Send + Sync>;
pub type OnObsStatusFn = Arc<dyn Fn(ObsClientStatus) + Send + Sync>;
pub type OnObsEventFn = Arc<dyn Fn(ObsEvent) + Send + Sync>;
pub type ControlVoiceSubtitlesFn = Arc<dyn Fn(&str) -> BotResult<()> + Send + Sync>;
pub type IsVoiceSubtitlesPausedFn = Arc<dyn Fn() -> bool + Send + Sync>;
pub type OnCommandTriggeredFn = Arc<dyn Fn(BotCommandDef, Event, String) + Send + Sync>;
pub type OnActionLifecycleFn = Arc<dyn Fn(String, String, bool) + Send + Sync>;
pub type BotControlFn = Arc<dyn Fn(BotControlRequest) -> BotResult<bool> + Send + Sync>;
pub type SendNotificationFn = Arc<dyn Fn(String, String) + Send + Sync>;
pub type PromptInputFn =
    Arc<dyn Fn(String, String, String) -> BoxFuture<Option<String>> + Send + Sync>;
pub type LogFn = Arc<dyn Fn(String) + Send + Sync>;
pub type NowFn = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;

/// Connects the bot automation engine to TownCrier host subsystems without circular crate deps.
#[derive(Clone, Default)]
pub struct HostBridge {
    pub get_config: Option<GetConfigFn>,
    pub is_stream_live: Option<IsStreamLiveFn>,
    pub speak_tts: Option<SpeakTtsFn>,
    pub speak_tts_on_output: Option<SpeakTtsOnOutputFn>,
    pub speak_tts_with_options: Option<SpeakTtsWithOptionsFn>,
    pub play_sound: Option<PlaySoundFn>,
    pub play_sound_with_options: Option<PlaySoundWithOptionsFn>,
    pub send_chat: Option<SendChatFn>,
    pub connected_chat_platforms: Option<ConnectedChatPlatformsFn>,
    pub moderate: Option<ModerateFn>,
    pub update_redemption_status: Option<UpdateRedemptionStatusFn>,
    pub platform_action: Option<PlatformActionFn>,
    pub lookup_channel_info: Option<LookupChannelInfoFn>,
    pub lookup_broadcaster_info: Option<LookupBroadcasterInfoFn>,
    pub overlay_broadcast: Option<OverlayBroadcastFn>,
    pub set_overlay_object_visible: Option<SetOverlayObjectVisibleFn>,
    pub is_overlay_object_visible: Option<IsOverlayObjectVisibleFn>,
    pub run_plugin_action: Option<RunPluginActionFn>,
    pub run_streamerbot_action: Option<RunStreamerBotActionFn>,
    pub get_obs_password: Option<GetObsPasswordFn>,
    pub on_obs_status: Option<OnObsStatusFn>,
    pub on_obs_event: Option<OnObsEventFn>,
    pub control_voice_subtitles: Option<ControlVoiceSubtitlesFn>,
    pub is_voice_subtitles_paused: Option<IsVoiceSubtitlesPausedFn>,
    pub on_command_triggered: Option<OnCommandTriggeredFn>,
    pub on_action_lifecycle: Option<OnActionLifecycleFn>,
    pub bot_control: Option<BotControlFn>,
    pub send_notification: Option<SendNotificationFn>,
    pub prompt_input: Option<PromptInputFn>,
    /// Base directory for relative `file_io` sub-action paths (optional).
    pub bot_data_dir: String,
    pub log: Option<LogFn>,
}

struct TimerState {
    last_fired: DateTime<Utc>,
    last_lines: u64,
    fired_once: bool,
}

struct EngineState {
    closed: bool,
    timer_states: HashMap<String, TimerState>,
    timer_cursor: usize,
    last_any_timer_fired: Option<DateTime<Utc>>,
    timer_was_live: bool,
    last_obs_cfg: BotOBSConfig,
    wake_armed_until: Option<DateTime<Utc>>,
    now_func: Option<NowFn>,
    first_words_seen: HashSet<String>,
}

struct EngineInner {
    store: Store,
    bridge: HostBridge,
    queues: QueueManager,
    cooldowns: CooldownTracker,
    obs: ObsClient,
    http_client: RwLock<HttpClient>,
    allow_private_http: AtomicBool,
    chat_lines: AtomicU64,
    state: Mutex<EngineState>,
    visuals: RwLock<HashMap<String, ActionVisual>>,
    stop_tx: watch::Sender<bool>,
    timer_started: AtomicBool,
    runtime_handle: Option<tokio::runtime::Handle>,
}

/// Thread-safe Streamer.bot-class automation engine.
/// Cloning `Engine` shares the underlying state, queues, OBS client, and variable store.
#[derive(Clone)]
pub struct Engine {
    inner: Arc<EngineInner>,
}

impl Engine {
    /// Constructs a bot automation engine backed by `store` and `bridge`.
    /// HTTP/webhook sub-actions enforce SSRF protection via `tc-netguard` by default.
    pub fn new(store: Store, bridge: HostBridge) -> Self {
        let q_defs = bridge
            .get_config
            .as_ref()
            .map(|f| f().bot.queues)
            .unwrap_or_default();
        let (stop_tx, _) = watch::channel(false);
        let http_client = HttpClient::builder()
            .timeout(Duration::from_secs(10))
            .build()
            .unwrap_or_default();
        let runtime_handle = tokio::runtime::Handle::try_current().ok();

        let weak_holder: Arc<Mutex<Option<std::sync::Weak<EngineInner>>>> =
            Arc::new(Mutex::new(None));
        let wh_ev = Arc::clone(&weak_holder);
        let on_status_cb = bridge.on_obs_status.clone();

        let obs = ObsClient::new(
            Some(Arc::new(move |ev: ObsEvent| {
                let maybe_inner = wh_ev.lock().as_ref().and_then(std::sync::Weak::upgrade);
                if let Some(inner) = maybe_inner {
                    let eng = Engine { inner };
                    eng.on_obs_event(&ev);
                }
            })),
            on_status_cb
                .map(|cb| Arc::new(move |st: ObsClientStatus| cb(st)) as tc_obs::StatusCallback),
        );

        let inner = Arc::new(EngineInner {
            store,
            bridge,
            queues: QueueManager::new(&q_defs),
            cooldowns: CooldownTracker::new(),
            obs,
            http_client: RwLock::new(http_client),
            allow_private_http: AtomicBool::new(false),
            chat_lines: AtomicU64::new(0),
            state: Mutex::new(EngineState {
                closed: false,
                timer_states: HashMap::new(),
                timer_cursor: 0,
                last_any_timer_fired: None,
                timer_was_live: false,
                last_obs_cfg: BotOBSConfig::default(),
                wake_armed_until: None,
                now_func: None,
                first_words_seen: HashSet::new(),
            }),
            visuals: RwLock::new(HashMap::new()),
            stop_tx,
            timer_started: AtomicBool::new(false),
            runtime_handle,
        });

        *weak_holder.lock() = Some(Arc::downgrade(&inner));
        Self { inner }
    }

    /// Returns a reference to the engine's persistent/ephemeral variable store.
    pub fn store(&self) -> &Store {
        &self.inner.store
    }

    /// Returns a reference to the embedded OBS WebSocket v5 client.
    pub fn obs_client(&self) -> &ObsClient {
        &self.inner.obs
    }

    /// Overrides the outbound HTTP client used by `http_request` sub-actions.
    pub fn set_http_client(&self, client: HttpClient) {
        *self.inner.http_client.write() = client;
    }

    /// Configures whether `http_request` sub-actions may target private/loopback IPs.
    /// Defaults to `false` (SSRF-guarded via `tc_netguard::validate_public_url`).
    pub fn set_allow_private_http(&self, allow: bool) {
        self.inner.allow_private_http.store(allow, Ordering::SeqCst);
    }

    pub(crate) fn allow_private_http(&self) -> bool {
        self.inner.allow_private_http.load(Ordering::SeqCst)
    }

    pub(crate) fn http_client(&self) -> HttpClient {
        self.inner.http_client.read().clone()
    }

    pub(crate) fn bot_data_dir(&self) -> &str {
        &self.inner.bridge.bot_data_dir
    }

    /// Overrides the engine clock (used by deterministic timer/wake-word tests).
    pub fn set_now_func(&self, f: NowFn) {
        self.inner.state.lock().now_func = Some(f);
    }

    pub(crate) fn now(&self) -> DateTime<Utc> {
        let f = self.inner.state.lock().now_func.clone();
        match f {
            Some(cb) => cb(),
            None => Utc::now(),
        }
    }

    /// Updates the live external deck tile visual for `action_id`.
    pub fn set_action_visual(&self, action_id: &str, vis: ActionVisual) {
        let id = action_id.trim();
        if id.is_empty() {
            return;
        }
        self.inner.visuals.write().insert(id.to_string(), vis);
    }

    /// Clears any live deck visual override for `action_id`.
    pub fn clear_action_visual(&self, action_id: &str) {
        let id = action_id.trim();
        if id.is_empty() {
            return;
        }
        self.inner.visuals.write().remove(id);
    }

    /// Returns the live deck visual override for `action_id`, if set.
    pub fn action_visual(&self, action_id: &str) -> Option<ActionVisual> {
        let id = action_id.trim();
        if id.is_empty() {
            return None;
        }
        self.inner.visuals.read().get(id).cloned()
    }

    /// Returns a copy of all currently set live Bot Action deck visuals keyed by action ID.
    pub fn all_action_visuals(&self) -> HashMap<String, ActionVisual> {
        self.inner.visuals.read().clone()
    }

    /// Exports all enabled actions marked `expose_to_deck` with their live or default SVG visuals.
    pub fn deck_actions(&self) -> Vec<DeckActionEntry> {
        let cfg = self.current_bot_config();
        let visuals = self.inner.visuals.read();
        cfg.actions
            .iter()
            .filter(|a| a.enabled && a.expose_to_deck)
            .map(|a| DeckActionEntry {
                id: a.id.clone(),
                name: a.name.clone(),
                group: a.group.clone(),
                enabled: a.enabled,
                visual: visuals
                    .get(&a.id)
                    .cloned()
                    .unwrap_or_else(|| default_bot_action_visual(a)),
            })
            .collect()
    }

    /// Launches the background timer scheduler and syncs initial config, variables, and OBS state.
    pub fn start(&self) {
        self.sync_config();
        if self
            .inner
            .timer_started
            .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
            .is_ok()
        {
            let mut stop_rx = self.inner.stop_tx.subscribe();
            let eng = self.clone();
            let spawn_fn = async move {
                let mut interval = tokio::time::interval(Duration::from_secs(1));
                interval.tick().await;
                loop {
                    tokio::select! {
                        _ = stop_rx.changed() => {
                            if *stop_rx.borrow() {
                                return;
                            }
                        }
                        _ = interval.tick() => {
                            eng.evaluate_timers(Utc::now());
                        }
                    }
                }
            };
            if let Ok(h) = tokio::runtime::Handle::try_current() {
                h.spawn(spawn_fn);
            } else if let Some(h) = self.inner.runtime_handle.as_ref() {
                h.spawn(spawn_fn);
            }
        }
    }

    /// Updates queue workers, declared variables, and OBS auto-connect state from config.
    pub fn sync_config(&self) {
        let cfg = self.current_bot_config();
        self.inner.queues.sync(&cfg.queues);
        self.sync_declared_vars(&cfg);
        self.sync_obs(&cfg);
    }

    fn sync_declared_vars(&self, cfg: &BotAutomationConfig) {
        for v in &cfg.variables {
            let name = v.name.trim();
            if name.is_empty() {
                continue;
            }
            let ephem = v.scope.trim().eq_ignore_ascii_case("session");
            let _ =
                self.inner
                    .store
                    .set_global_var_if_absent(name, &v.kind, &v.default_value, ephem);
        }
    }

    fn declared_session_defaults(&self) -> Vec<VarEntry> {
        let cfg = self.current_bot_config();
        cfg.variables
            .iter()
            .filter(|v| v.scope.trim().eq_ignore_ascii_case("session"))
            .filter_map(|v| {
                let name = v.name.trim();
                if name.is_empty() {
                    None
                } else {
                    Some(VarEntry {
                        key: name.to_string(),
                        kind: v.kind.clone(),
                        value: v.default_value.clone(),
                        updated_at: 0,
                    })
                }
            })
            .collect()
    }

    fn sync_declared_session_vars(&self) -> BotResult<()> {
        for v in self.declared_session_defaults() {
            self.inner
                .store
                .set_global_var_if_absent(&v.key, &v.kind, &v.value, true)?;
        }
        Ok(())
    }

    /// Resets session-scoped variables to their declared defaults when a fresh stream starts.
    pub fn on_stream_session_start(&self) {
        self.reset_session_vars();
    }

    /// Atomically resets session-scoped variables and binds them to `(session_id, started_at, stream_identity)`.
    pub fn on_stream_session_started(
        &self,
        session_id: i64,
        started_at: Option<DateTime<Utc>>,
        stream_identity: &str,
    ) -> BotResult<()> {
        let meta = SessionMetaUpdate {
            update_session_id: true,
            session_id,
            update_session_started_at: true,
            session_started_at: started_at,
            update_session_last_active: true,
            session_last_active: None,
            update_stream_last_live: true,
            stream_last_live: Some(self.now()),
            update_stream_identity: true,
            stream_identity: stream_identity.to_string(),
        };
        if let Err(e) = self
            .inner
            .store
            .reset_session_state(&self.declared_session_defaults(), Some(&meta))
        {
            self.logf(&format!(
                "[Bot] Failed to reset session variables on stream start: {e}"
            ));
            return Err(e);
        }
        Ok(())
    }

    /// Binds an already-live stream's session variables to an event-log session without resetting
    /// modified values unless the store was already bound to a different session.
    pub fn bind_stream_session(
        &self,
        session_id: i64,
        started_at: Option<DateTime<Utc>>,
        stream_identity: &str,
    ) -> BotResult<()> {
        let stored_sid = self.inner.store.session_id();
        let stored_started = self.inner.store.session_started_at();
        if session_binding_mismatched(stored_sid, stored_started, session_id, started_at) {
            return self.on_stream_session_started(session_id, started_at, stream_identity);
        }
        self.sync_declared_session_vars()?;
        if session_id > 0 {
            self.inner.store.set_session_id(session_id)?;
            if started_at.is_some() {
                self.inner.store.set_session_started_at(started_at)?;
            }
        }
        let merged =
            merge_stream_identities(&self.inner.store.stream_identity(), &[stream_identity]);
        if !merged.is_empty() {
            self.inner.store.set_stream_identity(&merged)?;
        }
        self.inner.store.set_stream_last_live(Some(self.now()))
    }

    /// Preserves persisted session variables when resuming `session_id`, resetting atomically if
    /// the stored state belonged to a different session, event log, or channel.
    pub fn on_stream_session_resumed(
        &self,
        session_id: i64,
        started_at: Option<DateTime<Utc>>,
        stream_identity: &str,
    ) -> BotResult<()> {
        let stored_sid = self.inner.store.session_id();
        let stored_started = self.inner.store.session_started_at();
        let stored_ident = self.inner.store.stream_identity();
        let has_unbound_state = stored_sid == 0
            && (self.inner.store.session_last_active().is_some()
                || self.inner.store.stream_last_live().is_some());

        let mut mismatch =
            session_binding_mismatched(stored_sid, stored_started, session_id, started_at)
                || (session_id > 0 && has_unbound_state);
        if !mismatch
            && session_id == 0
            && !stream_identity.is_empty()
            && !stored_ident.is_empty()
            && !stream_identity_matches_any(&stored_ident, stream_identity)
        {
            mismatch = true;
        }
        if mismatch {
            return self.on_stream_session_started(session_id, started_at, stream_identity);
        }

        self.sync_declared_session_vars()?;
        if session_id > 0 {
            self.inner.store.set_session_id(session_id)?;
            if started_at.is_some() {
                self.inner.store.set_session_started_at(started_at)?;
            }
        }
        let merged = merge_stream_identities(&stored_ident, &[stream_identity]);
        if !merged.is_empty() {
            self.inner.store.set_stream_identity(&merged)?;
        }
        self.inner.store.set_stream_last_live(Some(self.now()))
    }

    /// Records live stream activity so session resume windows survive relaunches.
    pub fn touch_stream_activity(&self, at: Option<DateTime<Utc>>) -> BotResult<()> {
        let ts = at.unwrap_or_else(|| self.now());
        self.inner.store.set_stream_last_live(Some(ts))
    }

    fn clear_expired_session_meta(
        &self,
        stream_last_live: Option<DateTime<Utc>>,
        session_id: i64,
        started_at: Option<DateTime<Utc>>,
    ) {
        let meta = SessionMetaUpdate {
            update_session_id: true,
            session_id,
            update_session_started_at: true,
            session_started_at: started_at,
            update_session_last_active: true,
            session_last_active: None,
            update_stream_last_live: true,
            stream_last_live,
            update_stream_identity: true,
            stream_identity: String::new(),
        };
        if let Err(e) = self
            .inner
            .store
            .reset_session_state(&self.declared_session_defaults(), Some(&meta))
        {
            self.logf(&format!(
                "[Bot] Failed to reconcile expired session variables at startup: {e}"
            ));
        }
    }

    /// Aligns persisted session-scoped variables with the current stream session or resume window.
    pub fn reconcile_session_vars(
        &self,
        has_event_log: bool,
        latest_session_id: i64,
        latest_started_at: Option<DateTime<Utc>>,
        latest_last_active: Option<DateTime<Utc>>,
        resume_window: Duration,
    ) {
        let window = if resume_window.is_zero() {
            ChronoDuration::minutes(60)
        } else {
            ChronoDuration::from_std(resume_window).unwrap_or_else(|_| ChronoDuration::minutes(60))
        };
        let now = self.now();
        let stored_sid = self.inner.store.session_id();
        let stored_started = self.inner.store.session_started_at();
        let var_last_active = self.inner.store.session_last_active();
        let stream_last_live = self.inner.store.stream_last_live();

        if has_event_log {
            let mut effective_last_active = latest_last_active;
            if latest_session_id > 0
                && stored_sid == latest_session_id
                && !session_binding_mismatched(
                    stored_sid,
                    stored_started,
                    latest_session_id,
                    latest_started_at,
                )
            {
                if let Some(sll) = stream_last_live {
                    if effective_last_active.is_none_or(|ela| sll > ela) {
                        effective_last_active = Some(sll);
                    }
                }
            }
            if latest_session_id > 0 {
                if let Some(ela) = effective_last_active {
                    if now - ela <= window {
                        let has_unbound = stored_sid == 0
                            && (var_last_active.is_some() || stream_last_live.is_some());
                        if session_binding_mismatched(
                            stored_sid,
                            stored_started,
                            latest_session_id,
                            latest_started_at,
                        ) || has_unbound
                        {
                            self.clear_expired_session_meta(
                                Some(ela),
                                latest_session_id,
                                latest_started_at,
                            );
                        }
                        return;
                    }
                }
            }
            let expired_bound = stored_sid > 0;
            let expired_stream = stream_last_live.is_some_and(|t| now - t > window);
            let expired_vars = var_last_active.is_some_and(|t| now - t > window);
            if expired_bound || expired_stream || expired_vars {
                self.clear_expired_session_meta(None, 0, None);
            }
            return;
        }

        let last_active = match (stream_last_live, var_last_active) {
            (Some(a), Some(b)) => Some(a.max(b)),
            (Some(a), None) => Some(a),
            (None, Some(b)) => Some(b),
            (None, None) => None,
        };
        if let Some(la) = last_active {
            if now - la > window {
                self.clear_expired_session_meta(None, 0, None);
            }
        }
    }

    pub fn reset_session_vars(&self) {
        if let Err(e) = self.reset_session_vars_with_error() {
            self.logf(&format!("[Bot] Failed to reset session variables: {e}"));
        }
    }

    pub fn reset_session_vars_with_error(&self) -> BotResult<()> {
        self.inner
            .store
            .reset_session_state(&self.declared_session_defaults(), None)
    }

    pub fn reset_declared_var(&self, scope: &str, name: &str) -> BotResult<()> {
        let clean = name.trim();
        let want_session = scope.trim().eq_ignore_ascii_case("session")
            || scope.trim().eq_ignore_ascii_case("global_ephemeral");
        let cfg = self.current_bot_config();
        for v in &cfg.variables {
            let is_session = v.scope.trim().eq_ignore_ascii_case("session");
            if is_session == want_session && v.name.trim().eq_ignore_ascii_case(clean) {
                return self.inner.store.set_global_var(
                    &v.name,
                    &v.kind,
                    &v.default_value,
                    is_session,
                );
            }
        }
        Err(BotError::NotFound(format!(
            "declared variable {name:?} not found"
        )))
    }

    fn sync_obs(&self, cfg: &BotAutomationConfig) {
        let host = if cfg.obs.host.trim().is_empty() {
            DEFAULT_OBS_HOST.to_string()
        } else {
            cfg.obs.host.trim().to_string()
        };
        let port = if cfg.obs.port <= 0 {
            DEFAULT_OBS_PORT
        } else {
            cfg.obs.port
        };

        let (should_run, changed) = {
            let mut st = self.inner.state.lock();
            let should_run = cfg.obs.enabled && cfg.obs.auto_reconnect;
            let changed = st.last_obs_cfg.host != host
                || st.last_obs_cfg.port != port
                || st.last_obs_cfg.enabled != cfg.obs.enabled
                || st.last_obs_cfg.auto_reconnect != cfg.obs.auto_reconnect;
            st.last_obs_cfg = BotOBSConfig {
                enabled: cfg.obs.enabled,
                auto_reconnect: cfg.obs.auto_reconnect,
                host: host.clone(),
                port,
            };
            (should_run, changed)
        };

        if !should_run {
            if changed && self.inner.obs.status().state != ConnectionState::Disconnected {
                let obs = self.inner.obs.clone();
                if let Ok(h) = tokio::runtime::Handle::try_current() {
                    h.spawn(async move { obs.disconnect().await });
                } else if let Some(h) = self.inner.runtime_handle.as_ref() {
                    h.spawn(async move { obs.disconnect().await });
                }
            }
            return;
        }
        if changed || self.inner.obs.status().state == ConnectionState::Disconnected {
            let pw = self
                .inner
                .bridge
                .get_obs_password
                .as_ref()
                .map(|f| f())
                .unwrap_or_default();
            self.inner.obs.start_auto_reconnect(&host, port as u16, &pw);
        }
    }

    pub fn clear_queues(&self) {
        self.inner.queues.clear_queues();
    }

    pub fn queue_stats(&self) -> Vec<QueueStat> {
        self.inner.queues.stats()
    }

    pub fn pause_queue(&self, name_or_id: &str) -> bool {
        self.inner.queues.pause_queue(name_or_id)
    }

    pub fn resume_queue(&self, name_or_id: &str, clear: bool) -> bool {
        self.inner.queues.resume_queue(name_or_id, clear)
    }

    pub fn pause_all_queues(&self) {
        self.inner.queues.pause_all_queues();
    }

    pub fn resume_all_queues(&self, clear: bool) {
        self.inner.queues.resume_all_queues(clear);
    }

    pub fn resolve_command_cooldown_key(&self, cmd_id_or_name: &str) -> Option<String> {
        let needle = cmd_id_or_name.trim();
        if needle.is_empty() {
            return None;
        }
        let cfg = self.current_bot_config();
        cfg.commands
            .iter()
            .find(|cmd| {
                cmd.id == needle
                    || cmd.name.eq_ignore_ascii_case(needle)
                    || cmd.trigger.eq_ignore_ascii_case(needle)
            })
            .map(|cmd| format!("cmd:{}:{}", cmd.id, cmd.trigger))
    }

    pub fn reset_command_global_cooldown(&self, cmd_id_or_name: &str) -> bool {
        let Some(key) = self.resolve_command_cooldown_key(cmd_id_or_name) else {
            return false;
        };
        self.inner.cooldowns.reset_global(&key);
        true
    }

    pub fn add_command_global_cooldown(&self, cmd_id_or_name: &str, seconds: i32) -> bool {
        let Some(key) = self.resolve_command_cooldown_key(cmd_id_or_name) else {
            return false;
        };
        self.inner.cooldowns.add_global(&key, seconds, self.now());
        true
    }

    pub fn reset_command_user_cooldown(
        &self,
        cmd_id_or_name: &str,
        platform: &str,
        user_id: &str,
    ) -> bool {
        let Some(key) = self.resolve_command_cooldown_key(cmd_id_or_name) else {
            return false;
        };
        self.inner.cooldowns.reset_user(&key, platform, user_id);
        true
    }

    pub fn add_command_user_cooldown(
        &self,
        cmd_id_or_name: &str,
        platform: &str,
        user_id: &str,
        seconds: i32,
    ) -> bool {
        let Some(key) = self.resolve_command_cooldown_key(cmd_id_or_name) else {
            return false;
        };
        self.inner
            .cooldowns
            .add_user(&key, platform, user_id, seconds, self.now());
        true
    }

    pub fn reset_command_all_user_cooldowns(&self, cmd_id_or_name: &str) -> bool {
        let Some(key) = self.resolve_command_cooldown_key(cmd_id_or_name) else {
            return false;
        };
        self.inner.cooldowns.reset_all_users(&key);
        true
    }

    /// Connects to OBS WebSocket v5 using configured host, port, and password.
    pub async fn connect_obs(&self) -> BotResult<()> {
        let cfg = self.current_bot_config();
        let host = if cfg.obs.host.trim().is_empty() {
            DEFAULT_OBS_HOST
        } else {
            cfg.obs.host.trim()
        };
        let port = if cfg.obs.port <= 0 {
            DEFAULT_OBS_PORT
        } else {
            cfg.obs.port
        } as u16;
        let pw = self
            .inner
            .bridge
            .get_obs_password
            .as_ref()
            .map(|f| f())
            .unwrap_or_default();
        self.inner.obs.connect(host, port, &pw).await?;
        Ok(())
    }

    /// Closes any active OBS WebSocket connection.
    pub async fn disconnect_obs(&self) {
        self.inner.obs.disconnect().await;
    }

    /// Stops timers, execution queues, OBS connection, and the SQLite variable store.
    pub async fn close(&self) -> BotResult<()> {
        {
            let mut st = self.inner.state.lock();
            if st.closed {
                return Ok(());
            }
            st.closed = true;
        }
        let _ = self.inner.stop_tx.send(true);
        self.inner.queues.close();
        self.inner.obs.disconnect().await;
        self.inner.store.close()
    }

    pub(crate) fn current_full_config(&self) -> Option<Config> {
        self.inner.bridge.get_config.as_ref().map(|f| f())
    }

    pub(crate) fn current_bot_config(&self) -> BotAutomationConfig {
        self.inner
            .bridge
            .get_config
            .as_ref()
            .map(|f| f().bot)
            .unwrap_or_else(default_bot_automation_config)
    }

    /// Evaluates normalized stream events against enabled chat commands, First Words,
    /// and platform triggers. Returns `true` if a matched command/trigger consumes TTS.
    pub fn on_event(&self, ev: &Event) -> bool {
        let cfg = self.current_bot_config();
        if !cfg.enabled {
            return false;
        }
        let mut consume_tts = false;

        if ev.kind == EventKind::Message {
            self.inner.chat_lines.fetch_add(1, Ordering::SeqCst);
        }

        if ev.kind == EventKind::Redemption
            && !ev.reward_id.trim().is_empty()
            && !ev.user_id.trim().is_empty()
        {
            let _ = self.inner.store.increment_reward_user_counter(
                &ev.reward_id,
                &ev.user_id,
                &ev.user_name,
                &ev.display_name,
            );
        }

        let now = self.now();
        let user_key = format!("{}:{}:{}", ev.platform, ev.user_id, ev.user_name)
            .trim()
            .to_ascii_lowercase();

        if ev.kind == EventKind::Message {
            let cmd_text = strip_reply_mention_for_command(ev);
            for cmd in &cfg.commands {
                if !cmd.enabled || cmd.action_id.trim().is_empty() {
                    continue;
                }
                let Some(cm) = match_command_pattern(cmd, &cmd_text) else {
                    continue;
                };
                if !user_authorized_for_command(cmd, ev, &self.inner.store) {
                    continue;
                }
                let cd_key = format!("cmd:{}:{}", cmd.id, cmd.trigger);
                if !self.inner.cooldowns.allow_and_stamp(
                    &cd_key,
                    &user_key,
                    cmd.global_cooldown_sec,
                    cmd.user_cooldown_sec,
                    now,
                ) {
                    let mut trig_args = HashMap::new();
                    trig_args.insert("command".into(), cmd.trigger.clone());
                    trig_args.insert("commandId".into(), cmd.id.clone());
                    trig_args.insert("user".into(), ev.user_name.clone());
                    trig_args.insert("userId".into(), ev.user_id.clone());
                    trig_args.insert("platform".into(), ev.platform.clone());
                    trig_args.insert("channel".into(), ev.channel.clone());
                    self.on_plugin_trigger("command_cooldown", trig_args);
                    continue;
                }
                let mut args = build_event_args(ev, &cm.raw_input, &cm.positional);
                args.extend(cm.captures);
                args.insert("triggerName".into(), "Command".into());
                args.insert("command".into(), cmd.trigger.clone());
                args.insert("commandId".into(), cmd.id.clone());
                let cmd_name = if cmd.name.trim().is_empty() {
                    cmd.trigger.clone()
                } else {
                    cmd.name.trim().to_string()
                };
                args.insert("commandName".into(), cmd_name);
                args.insert("eventType".into(), "CommandTriggered".into());
                if !ev.platform.is_empty() {
                    args.insert("commandSource".into(), ev.platform.clone());
                }
                self.inject_user_groups_arg(&mut args, ev);
                self.inject_cached_broadcaster_args(&mut args, &ev.platform);
                if let Some(cb) = self.inner.bridge.on_command_triggered.as_ref() {
                    cb(cmd.clone(), ev.clone(), cm.raw_input);
                }
                self.dispatch_action_queued(
                    &cfg,
                    &cmd.action_id,
                    args,
                    &ev.platform,
                    &ev.user_id,
                    &ev.channel,
                    &ev.id,
                    "",
                    false,
                );
                if cmd.consume_tts {
                    consume_tts = true;
                }
            }

            if !user_key.is_empty() {
                let is_first = self
                    .inner
                    .state
                    .lock()
                    .first_words_seen
                    .insert(user_key.clone());
                if is_first {
                    for tr in &cfg.triggers {
                        if !tr.enabled
                            || !tr.source.trim().eq_ignore_ascii_case("platform_event")
                            || !tr.event_kind.trim().eq_ignore_ascii_case("first_words")
                            || tr.action_id.trim().is_empty()
                        {
                            continue;
                        }
                        if !tr.platform.trim().is_empty()
                            && !tr.platform.trim().eq_ignore_ascii_case(&ev.platform)
                        {
                            continue;
                        }
                        if (tr.cooldown_sec > 0 || tr.user_cooldown_sec > 0)
                            && !self.inner.cooldowns.allow_and_stamp(
                                &format!("trig:{}", tr.id),
                                &user_key,
                                tr.cooldown_sec,
                                tr.user_cooldown_sec,
                                now,
                            )
                        {
                            continue;
                        }
                        let positional: Vec<String> = ev
                            .text
                            .split_whitespace()
                            .map(ToString::to_string)
                            .collect();
                        let mut args = build_event_args(ev, &ev.text, &positional);
                        args.insert("triggerId".into(), tr.id.clone());
                        args.insert("triggerName".into(), "First Words".into());
                        self.inject_user_groups_arg(&mut args, ev);
                        self.inject_cached_broadcaster_args(&mut args, &ev.platform);
                        self.dispatch_action_queued(
                            &cfg,
                            &tr.action_id,
                            args,
                            &ev.platform,
                            &ev.user_id,
                            &ev.channel,
                            &ev.id,
                            "",
                            false,
                        );
                        if tr.consume_tts {
                            consume_tts = true;
                        }
                    }
                }
            }
        }

        for tr in &cfg.triggers {
            if !match_platform_trigger(tr, ev) || tr.action_id.trim().is_empty() {
                continue;
            }
            if (tr.cooldown_sec > 0 || tr.user_cooldown_sec > 0)
                && !self.inner.cooldowns.allow_and_stamp(
                    &format!("trig:{}", tr.id),
                    &user_key,
                    tr.cooldown_sec,
                    tr.user_cooldown_sec,
                    now,
                )
            {
                continue;
            }
            let pos = platform_trigger_positional_args(ev);
            let mut args = build_event_args(ev, &ev.text, &pos);
            args.insert("triggerId".into(), tr.id.clone());
            args.insert("triggerName".into(), ev.kind.as_str().to_string());
            self.inject_user_groups_arg(&mut args, ev);
            self.inject_cached_broadcaster_args(&mut args, &ev.platform);
            self.dispatch_action_queued(
                &cfg,
                &tr.action_id,
                args,
                &ev.platform,
                &ev.user_id,
                &ev.channel,
                &ev.id,
                "",
                false,
            );
            if tr.consume_tts {
                consume_tts = true;
            }
        }

        consume_tts
    }

    fn inject_user_groups_arg(&self, args: &mut HashMap<String, String>, ev: &Event) {
        let uid = if ev.user_id.trim().is_empty() {
            ev.user_name.trim()
        } else {
            ev.user_id.trim()
        };
        if uid.is_empty() {
            return;
        }
        let groups = self.inner.store.user_groups(&ev.platform, uid);
        if !groups.is_empty() {
            args.insert("userGroups".into(), groups.join(","));
        }
    }

    fn inject_cached_broadcaster_args(&self, args: &mut HashMap<String, String>, platform: &str) {
        let Some(lookup) = self.inner.bridge.lookup_broadcaster_info.as_ref() else {
            return;
        };
        let (id, login, disp_raw) = lookup(platform.to_string());
        if id.is_empty() && login.is_empty() && disp_raw.is_empty() {
            return;
        }
        let disp = if disp_raw.is_empty() {
            login.clone()
        } else {
            disp_raw
        };
        if args.get("broadcastUser").is_none_or(String::is_empty) && !disp.is_empty() {
            args.insert("broadcastUser".into(), disp.clone());
        }
        if args.get("broadcastUserName").is_none_or(String::is_empty) && !login.is_empty() {
            args.insert("broadcastUserName".into(), login.clone());
        }
        if args.get("broadcastUserId").is_none_or(String::is_empty) && !id.is_empty() {
            args.insert("broadcastUserId".into(), id.clone());
        }
        let broadcaster = if login.is_empty() { disp } else { login };
        if args.get("broadcaster").is_none_or(String::is_empty) && !broadcaster.is_empty() {
            args.insert("broadcaster".into(), broadcaster);
        }
        if args.get("broadcasterId").is_none_or(String::is_empty) && !id.is_empty() {
            args.insert("broadcasterId".into(), id);
        }
    }

    /// Evaluates finalized Whisper STT transcripts against enabled voice commands.
    pub fn on_voice_transcript(&self, transcript: &str) -> VoiceTranscriptEvent {
        self.evaluate_voice_transcript(transcript, false)
    }

    /// Evaluates `transcript` against enabled voice commands, optionally executing matches.
    pub fn test_voice_transcript(&self, transcript: &str, execute: bool) -> VoiceTranscriptEvent {
        self.evaluate_voice_transcript(transcript, !execute)
    }

    fn evaluate_voice_transcript(&self, transcript: &str, dry_run: bool) -> VoiceTranscriptEvent {
        let now = self.now();
        let trimmed = transcript.trim();
        let full_cfg = self.current_full_config();
        let (cfg, wake_word, wake_window_sec) = match full_cfg.as_ref() {
            Some(fc) => (
                fc.bot.clone(),
                fc.voice_detection.wake_word.trim().to_string(),
                fc.voice_detection.effective_wake_window_sec(),
            ),
            None => (
                self.current_bot_config(),
                String::new(),
                DEFAULT_VOICE_WAKE_WINDOW_SEC,
            ),
        };

        let mut ev = VoiceTranscriptEvent {
            timestamp: now,
            raw_text: trimmed.to_string(),
            normalized: normalize_voice_text(trimmed),
            detected_lang: String::new(),
            decode_ms: 0,
            wake_word: wake_word.clone(),
            wake_state: String::new(),
            effective: String::new(),
            matches: Vec::new(),
            note: String::new(),
        };

        if !dry_run {
            if let Some(fc) = full_cfg.as_ref() {
                if !fc.effective_voice_commands_enabled() {
                    ev.note = "Voice commands paused (Voice Detection or Bot Automation disabled)"
                        .to_string();
                    return ev;
                }
            }
            if !cfg.enabled {
                ev.note = "Bot Automation disabled".to_string();
                return ev;
            }
        }
        if trimmed.is_empty() {
            ev.note = "Empty transcript".to_string();
            return ev;
        }

        let action_names: HashMap<String, String> = cfg
            .actions
            .iter()
            .map(|a| {
                let n = if a.name.trim().is_empty() {
                    a.id.clone()
                } else {
                    a.name.trim().to_string()
                };
                (a.id.clone(), n)
            })
            .collect();

        let has_wake = !wake_word.is_empty();
        let mut wake_matched_same = false;
        let mut after_wake = String::new();
        let mut window_armed = false;
        let mut standalone_wake = false;
        if has_wake {
            if let Some(rem) = strip_wake_word(trimmed, &wake_word) {
                wake_matched_same = true;
                after_wake = rem;
            }
            let mut st = self.inner.state.lock();
            window_armed = st.wake_armed_until.is_some_and(|until| now < until);
            if wake_matched_same && after_wake.trim().is_empty() {
                standalone_wake = true;
                if !dry_run {
                    st.wake_armed_until =
                        Some(now + ChronoDuration::seconds(wake_window_sec as i64));
                }
            }
        }

        if !has_wake {
            ev.wake_state = String::new();
            ev.effective = trimmed.to_string();
        } else if standalone_wake {
            ev.wake_state = "armed".to_string();
            ev.effective = String::new();
        } else if wake_matched_same {
            ev.wake_state = "same_utterance".to_string();
            ev.effective = after_wake.clone();
        } else if window_armed {
            ev.wake_state = "armed_window".to_string();
            ev.effective = trimmed.to_string();
        } else {
            ev.wake_state = "waiting".to_string();
            ev.effective = trimmed.to_string();
        }

        let mut dispatches = Vec::new();
        let mut consumed_armed_window = false;
        let mut fired_names = Vec::new();
        let mut matched_names = Vec::new();

        for vc in &cfg.voice_commands {
            if !vc.enabled || vc.action_id.trim().is_empty() {
                continue;
            }
            if standalone_wake && !vc.ignore_wake_word {
                continue;
            }

            let act_name = action_names.get(&vc.action_id).cloned().unwrap_or_default();

            if !vc.ignore_wake_word && has_wake && ev.wake_state == "waiting" {
                if let Some(text) = match_voice_phrase(vc, trimmed) {
                    ev.matches.push(VoiceCommandMatch {
                        command_id: vc.id.clone(),
                        command_name: vc.name.clone(),
                        phrase: vc.phrase.clone(),
                        match_mode: vc.match_mode.clone(),
                        action_id: vc.action_id.clone(),
                        action_name: act_name,
                        matched_text: text,
                        fired: false,
                        skip_reason: format!("waiting for wake phrase {wake_word:?}"),
                    });
                }
                continue;
            }

            let matched = if vc.ignore_wake_word || !has_wake || ev.wake_state == "armed_window" {
                match_voice_phrase(vc, trimmed)
            } else if ev.wake_state == "same_utterance" {
                match_voice_phrase(vc, &after_wake).or_else(|| match_voice_phrase(vc, trimmed))
            } else {
                None
            };
            let Some(matched_text) = matched else {
                continue;
            };

            let cd_key = format!("voice:{}:{}", vc.id, vc.phrase);
            if !dry_run
                && vc.cooldown_sec > 0
                && !self
                    .inner
                    .cooldowns
                    .allow_and_stamp(&cd_key, "", vc.cooldown_sec, 0, now)
            {
                ev.matches.push(VoiceCommandMatch {
                    command_id: vc.id.clone(),
                    command_name: vc.name.clone(),
                    phrase: vc.phrase.clone(),
                    match_mode: vc.match_mode.clone(),
                    action_id: vc.action_id.clone(),
                    action_name: act_name,
                    matched_text,
                    fired: false,
                    skip_reason: format!("cooldown ({}s)", vc.cooldown_sec),
                });
                continue;
            }

            if !vc.ignore_wake_word && ev.wake_state == "armed_window" {
                consumed_armed_window = true;
            }
            ev.matches.push(VoiceCommandMatch {
                command_id: vc.id.clone(),
                command_name: vc.name.clone(),
                phrase: vc.phrase.clone(),
                match_mode: vc.match_mode.clone(),
                action_id: vc.action_id.clone(),
                action_name: act_name,
                matched_text: matched_text.clone(),
                fired: !dry_run,
                skip_reason: if dry_run {
                    "dry run".to_string()
                } else {
                    String::new()
                },
            });
            matched_names.push(vc.name.clone());
            if !dry_run {
                fired_names.push(vc.name.clone());
                dispatches.push((vc.clone(), matched_text));
            }
        }

        if !dry_run {
            if consumed_armed_window {
                self.inner.state.lock().wake_armed_until = None;
            }
            for (vc, text) in dispatches {
                let mut args = HashMap::new();
                args.insert("user".into(), String::new());
                args.insert("displayName".into(), String::new());
                args.insert("transcript".into(), text.clone());
                args.insert("rawInput".into(), text);
                args.insert("voicePhrase".into(), vc.phrase);
                self.inject_cached_broadcaster_args(&mut args, "twitch");
                self.dispatch_action_queued(&cfg, &vc.action_id, args, "", "", "", "", "", false);
            }
        }

        ev.note = if !fired_names.is_empty() {
            format!("Triggered: {}", fired_names.join(", "))
        } else if dry_run && !matched_names.is_empty() {
            format!("Would trigger: {}", matched_names.join(", "))
        } else if standalone_wake {
            if dry_run {
                format!("Would arm wake phrase {wake_word:?} for {wake_window_sec}s")
            } else {
                format!("Wake phrase {wake_word:?} armed for {wake_window_sec}s")
            }
        } else if let Some(first) = ev.matches.first() {
            format!("Skipped: {}", first.skip_reason)
        } else if ev.wake_state == "waiting" {
            format!("Waiting for wake phrase {wake_word:?}")
        } else {
            "No voice command matched".to_string()
        };
        if dry_run
            && (!cfg.enabled
                || full_cfg
                    .as_ref()
                    .is_some_and(|fc| !fc.effective_voice_commands_enabled()))
        {
            ev.note.push_str(" (live voice commands currently paused)");
        }
        ev
    }

    /// Dispatches a custom plugin trigger emitted by a guest plugin.
    pub fn on_plugin_trigger(&self, trigger_id: &str, args: HashMap<String, String>) {
        let cfg = self.current_bot_config();
        let tid = trigger_id.trim();
        if !cfg.enabled || tid.is_empty() {
            return;
        }
        let now = self.now();
        for tr in &cfg.triggers {
            if !tr.enabled || !tr.source.trim().eq_ignore_ascii_case("plugin_trigger") {
                continue;
            }
            if !tr.event_kind.trim().eq_ignore_ascii_case(tid) {
                continue;
            }
            if tr.cooldown_sec > 0
                && !self.inner.cooldowns.allow_and_stamp(
                    &format!("plugtrig:{}", tr.id),
                    "",
                    tr.cooldown_sec,
                    0,
                    now,
                )
            {
                continue;
            }
            let mut merged = args.clone();
            merged.insert("triggerId".into(), tid.to_string());
            let plat = merged.get("platform").cloned().unwrap_or_default();
            let uid = merged.get("userId").cloned().unwrap_or_default();
            let ch = merged.get("channel").cloned().unwrap_or_default();
            self.dispatch_action_queued(
                &cfg,
                &tr.action_id,
                merged,
                &plat,
                &uid,
                &ch,
                "",
                "",
                false,
            );
        }
    }

    /// Handles an incoming OBS WebSocket v5 event (forwarding to `HostBridge::on_obs_event`
    /// even when bot automation is disabled).
    pub fn on_obs_event(&self, ev: &ObsEvent) {
        if ev.event_type.trim().is_empty() {
            return;
        }
        if let Some(cb) = self.inner.bridge.on_obs_event.as_ref() {
            cb(ev.clone());
        }
        let cfg = self.current_bot_config();
        if !cfg.enabled {
            return;
        }
        let now = self.now();
        for tr in &cfg.triggers {
            if !tr.enabled || !tr.source.trim().eq_ignore_ascii_case("obs_event") {
                continue;
            }
            if !match_obs_event_kind(&tr.event_kind, &ev.event_type) {
                continue;
            }
            let filter = tr.obs_input_filter.trim();
            if !filter.is_empty() {
                let input_name = ev
                    .data
                    .get("inputName")
                    .and_then(serde_json::Value::as_str)
                    .unwrap_or("")
                    .trim();
                let scene_name = ev
                    .data
                    .get("sceneName")
                    .and_then(serde_json::Value::as_str)
                    .unwrap_or("")
                    .trim();
                if !input_name.eq_ignore_ascii_case(filter)
                    && !scene_name.eq_ignore_ascii_case(filter)
                {
                    continue;
                }
            }
            let mut mute_state = String::new();
            if ev.event_type.eq_ignore_ascii_case("InputMuteStateChanged") {
                let muted = ev
                    .data
                    .get("inputMuted")
                    .and_then(serde_json::Value::as_bool)
                    .unwrap_or(false);
                mute_state = if muted {
                    "muted".to_string()
                } else {
                    "unmuted".to_string()
                };
                let want = tr.obs_mute_state.trim().to_ascii_lowercase();
                if (want == "muted" && !muted) || (want == "unmuted" && muted) {
                    continue;
                }
            }
            if tr.cooldown_sec > 0
                && !self.inner.cooldowns.allow_and_stamp(
                    &format!("obstrig:{}", tr.id),
                    "",
                    tr.cooldown_sec,
                    0,
                    now,
                )
            {
                continue;
            }
            let mut args = HashMap::new();
            args.insert("obsEvent".into(), ev.event_type.clone());
            for (k, v) in &ev.data {
                let s = match v {
                    serde_json::Value::String(s) => s.clone(),
                    other => other.to_string(),
                };
                args.insert(k.clone(), s);
            }
            if !mute_state.is_empty() {
                args.insert("muteState".into(), mute_state);
            }
            self.dispatch_action_queued(&cfg, &tr.action_id, args, "", "", "", "", "", false);
        }
    }

    /// Invokes an action by ID or name (optionally running immediately inline).
    pub async fn run_action_by_id(
        &self,
        action_id_or_name: &str,
        args: Option<HashMap<String, String>>,
        run_immediately: bool,
    ) -> BotResult<()> {
        let cfg = self.current_bot_config();
        let target = action_id_or_name.trim();
        if target.is_empty() {
            return Err(BotError::InvalidInput(
                "action ID or name cannot be empty".to_string(),
            ));
        }
        let Some(found) = cfg
            .actions
            .iter()
            .find(|a| a.id == target || a.name.eq_ignore_ascii_case(target))
            .cloned()
        else {
            return Err(BotError::NotFound(format!(
                "bot action {action_id_or_name:?} not found"
            )));
        };
        if !found.enabled {
            return Ok(());
        }
        let map = args.unwrap_or_default();
        let plat = map.get("platform").cloned().unwrap_or_default();
        let uid = map.get("userId").cloned().unwrap_or_default();
        let ch = map.get("channel").cloned().unwrap_or_default();
        let reply = map.get("messageId").cloned().unwrap_or_default();

        if !map.get("timerName").is_some_and(|s| !s.trim().is_empty()) {
            self.reset_timers_for_manual_action(&cfg, &found.id, &found.name, self.now());
        }

        if run_immediately {
            let (_tx, rx) = watch::channel(false);
            let mut st = ExecState {
                cancel_rx: rx,
                args: map,
                action_vars: None,
                action_var_kinds: HashMap::new(),
                action_var_sensitive: HashMap::new(),
                channel_info_cache: HashMap::new(),
                platform: plat,
                user_id: uid,
                channel: ch,
                reply_id: reply,
                depth: 0,
                broken: false,
                loop_break: false,
                loop_continue: false,
                loop_depth: 0,
                is_test: false,
                trace: None,
                trace_depth: 0,
                current_action_name: String::new(),
            };
            self.execute_action(&cfg, &found, &mut st).await;
            return Ok(());
        }
        self.dispatch_action_queued(&cfg, &found.id, map, &plat, &uid, &ch, &reply, "", false);
        Ok(())
    }

    /// Invokes an action asynchronously via the execution queues without blocking.
    /// When `bypass_queue` is `true`, schedules onto `"concurrent"`.
    pub fn run_action_async(
        &self,
        action_id_or_name: &str,
        args: Option<HashMap<String, String>>,
        bypass_queue: bool,
    ) -> BotResult<()> {
        let cfg = self.current_bot_config();
        let target = action_id_or_name.trim();
        if target.is_empty() {
            return Err(BotError::InvalidInput(
                "action ID or name cannot be empty".to_string(),
            ));
        }
        let Some(found) = cfg
            .actions
            .iter()
            .find(|a| a.id == target || a.name.eq_ignore_ascii_case(target))
            .cloned()
        else {
            return Err(BotError::NotFound(format!(
                "bot action {action_id_or_name:?} not found"
            )));
        };
        let map = args.unwrap_or_default();
        let plat = map.get("platform").cloned().unwrap_or_default();
        let uid = map.get("userId").cloned().unwrap_or_default();
        let ch = map.get("channel").cloned().unwrap_or_default();
        let reply = map.get("messageId").cloned().unwrap_or_default();
        let q_override = if bypass_queue { "concurrent" } else { "" };
        self.dispatch_action_queued(
            &cfg, &found.id, map, &plat, &uid, &ch, &reply, q_override, false,
        );
        Ok(())
    }

    /// Synchronously executes an action with `is_test = true` and captures a full trace.
    pub async fn test_action_by_id(
        &self,
        action_id_or_name: &str,
        args: HashMap<String, String>,
    ) -> BotResult<ActionRunResult> {
        let cfg = self.current_bot_config();
        let target = action_id_or_name.trim();
        if target.is_empty() {
            return Err(BotError::InvalidInput(
                "action ID or name cannot be empty".to_string(),
            ));
        }
        let Some(found) = cfg
            .actions
            .iter()
            .find(|a| a.id == target || a.name.eq_ignore_ascii_case(target))
            .cloned()
        else {
            return Err(BotError::NotFound(format!(
                "bot action {action_id_or_name:?} not found"
            )));
        };

        let started_at = Utc::now();
        let started_inst = Instant::now();
        let mut input_copy = args;
        let plat = input_copy
            .get("platform")
            .map(|s| s.trim())
            .filter(|s| !s.is_empty())
            .unwrap_or("twitch")
            .to_string();
        self.inject_cached_broadcaster_args(&mut input_copy, &plat);

        let mut res = ActionRunResult {
            action_id: found.id.clone(),
            action_name: trace_action_label(&found.name, &found.id),
            status: String::new(),
            error: String::new(),
            started_at,
            duration: Duration::ZERO,
            input_args: input_copy.clone(),
            steps: Vec::new(),
            var_changes: Vec::new(),
            final_action_vars: HashMap::new(),
            final_args: HashMap::new(),
        };

        if !found.enabled {
            res.status = "disabled".to_string();
            res.duration = started_inst.elapsed();
            return Ok(res);
        }

        let (_tx, rx) = watch::channel(false);
        let eff_plat = input_copy.get("platform").cloned().unwrap_or_default();
        let eff_uid = input_copy.get("userId").cloned().unwrap_or_default();
        let eff_ch = input_copy.get("channel").cloned().unwrap_or_default();
        let eff_reply = input_copy.get("messageId").cloned().unwrap_or_default();

        let mut st = ExecState {
            cancel_rx: rx,
            args: input_copy,
            action_vars: None,
            action_var_kinds: HashMap::new(),
            action_var_sensitive: HashMap::new(),
            channel_info_cache: HashMap::new(),
            platform: eff_plat,
            user_id: eff_uid,
            channel: eff_ch,
            reply_id: eff_reply,
            depth: 0,
            broken: false,
            loop_break: false,
            loop_continue: false,
            loop_depth: 0,
            is_test: true,
            trace: Some(res),
            trace_depth: 0,
            current_action_name: String::new(),
        };

        self.execute_action(&cfg, &found, &mut st).await;
        let mut out = st.trace.take().expect("trace present");
        out.duration = started_inst.elapsed();

        if let Some(av) = st.action_vars.as_ref() {
            if !av.is_empty() {
                let mut final_av = HashMap::with_capacity(av.len());
                for (k, v) in av {
                    let sens = st.action_var_sensitive.get(k).copied().unwrap_or(false);
                    final_av.insert(k.clone(), mask_sensitive_value(v, sens));
                }
                out.final_action_vars = final_av;
            }
        }
        let canceled = st.is_canceled();
        let broken = st.broken;
        if !st.args.is_empty() {
            out.final_args = st.args;
        }

        let first_err = out
            .steps
            .iter()
            .find(|s| s.status == StepStatus::Error)
            .map(|s| s.detail.clone());

        if canceled {
            out.status = "canceled".to_string();
            out.error = "canceled".to_string();
        } else if let Some(err) = first_err {
            out.status = "error".to_string();
            out.error = err;
        } else if broken {
            out.status = "stopped".to_string();
        } else {
            out.status = "completed".to_string();
        }
        Ok(out)
    }

    /// Synthesizes a realistic event matching `tr` and enqueues its bound action.
    pub fn test_trigger(&self, tr: &BotTriggerDef) -> BotResult<()> {
        let cfg = self.current_bot_config();
        let action_id = tr.action_id.trim();
        if action_id.is_empty() {
            return Err(BotError::InvalidInput(
                "trigger has no bound action".to_string(),
            ));
        }
        let Some(found) = cfg
            .actions
            .iter()
            .find(|a| a.id == action_id || a.name.eq_ignore_ascii_case(action_id))
            .cloned()
        else {
            return Err(BotError::NotFound(format!(
                "bound action {action_id:?} not found"
            )));
        };
        if !found.enabled {
            return Err(BotError::InvalidInput(format!(
                "bound action {:?} is disabled",
                found.name
            )));
        }

        let src = {
            let s = tr.source.trim().to_ascii_lowercase();
            if s.is_empty() {
                "platform_event".to_string()
            } else {
                s
            }
        };

        match src.as_str() {
            "plugin_trigger" => {
                let mut args = HashMap::new();
                let plat = tr.platform.trim().to_string();
                args.insert("triggerId".into(), tr.event_kind.clone());
                args.insert("platform".into(), plat.clone());
                args.insert("user".into(), "tester".into());
                args.insert("displayName".into(), "Tester".into());
                args.insert("userId".into(), "test-user-1".into());
                self.dispatch_action_queued(
                    &cfg,
                    &found.id,
                    args,
                    &plat,
                    "test-user-1",
                    "",
                    "",
                    "",
                    true,
                );
                Ok(())
            }
            "obs_event" => {
                let mut args = HashMap::new();
                args.insert("obsEvent".into(), tr.event_kind.clone());
                args.insert("triggerId".into(), tr.id.clone());
                match tr.event_kind.trim().to_ascii_lowercase().as_str() {
                    "inputmutestatechanged" => {
                        let input_name = if tr.obs_input_filter.trim().is_empty() {
                            "Mic/Aux".to_string()
                        } else {
                            tr.obs_input_filter.trim().to_string()
                        };
                        let muted = !tr.obs_mute_state.trim().eq_ignore_ascii_case("unmuted");
                        args.insert("inputName".into(), input_name);
                        args.insert("inputMuted".into(), muted.to_string());
                        args.insert(
                            "muteState".into(),
                            if muted { "muted" } else { "unmuted" }.to_string(),
                        );
                    }
                    "connected" => {
                        args.insert("address".into(), "127.0.0.1:4455".into());
                    }
                    _ => {
                        let scene_name = if tr.obs_input_filter.trim().is_empty() {
                            "Main Scene".to_string()
                        } else {
                            tr.obs_input_filter.trim().to_string()
                        };
                        args.insert("sceneName".into(), scene_name);
                    }
                }
                self.dispatch_action_queued(&cfg, &found.id, args, "", "", "", "", "", true);
                Ok(())
            }
            _ => {
                let ev = synthesize_test_trigger_event(tr);
                let pos = platform_trigger_positional_args(&ev);
                let mut args = build_event_args(&ev, &ev.text, &pos);
                args.insert("triggerId".into(), tr.id.clone());
                self.dispatch_action_queued(
                    &cfg,
                    &found.id,
                    args,
                    &ev.platform,
                    &ev.user_id,
                    &ev.channel,
                    &ev.id,
                    "",
                    true,
                );
                Ok(())
            }
        }
    }

    #[allow(clippy::too_many_arguments)]
    fn dispatch_action_queued(
        &self,
        cfg: &BotAutomationConfig,
        action_id: &str,
        args: HashMap<String, String>,
        platform: &str,
        user_id: &str,
        channel: &str,
        reply_id: &str,
        queue_override: &str,
        is_test: bool,
    ) {
        let Some(found) = cfg
            .actions
            .iter()
            .find(|a| a.id == action_id || a.name.eq_ignore_ascii_case(action_id))
            .cloned()
        else {
            return;
        };
        if !found.enabled {
            return;
        }
        if !is_test && !args.get("timerName").is_some_and(|s| !s.trim().is_empty()) {
            self.reset_timers_for_manual_action(cfg, &found.id, &found.name, self.now());
        }

        let eng = self.clone();
        let cfg_copy = cfg.clone();
        let queue_id = if queue_override.is_empty() {
            found.queue_id.clone()
        } else {
            queue_override.to_string()
        };
        let plat = platform.to_string();
        let uid = user_id.to_string();
        let ch = channel.to_string();
        let reply = reply_id.to_string();
        self.inner.queues.enqueue(
            &queue_id,
            Box::new(move |cancel_rx| {
                Box::pin(async move {
                    let mut st = ExecState {
                        cancel_rx,
                        args,
                        action_vars: None,
                        action_var_kinds: HashMap::new(),
                        action_var_sensitive: HashMap::new(),
                        channel_info_cache: HashMap::new(),
                        platform: plat,
                        user_id: uid,
                        channel: ch,
                        reply_id: reply,
                        depth: 0,
                        broken: false,
                        loop_break: false,
                        loop_continue: false,
                        loop_depth: 0,
                        is_test,
                        trace: None,
                        trace_depth: 0,
                        current_action_name: String::new(),
                    };
                    eng.execute_action(&cfg_copy, &found, &mut st).await;
                })
            }),
        );
    }

    fn reset_timers_for_manual_action(
        &self,
        cfg: &BotAutomationConfig,
        action_id: &str,
        action_name: &str,
        now: DateTime<Utc>,
    ) {
        if cfg.timers.is_empty() {
            return;
        }
        let lines = self.inner.chat_lines.load(Ordering::SeqCst);
        let mut st = self.inner.state.lock();
        for tm in &cfg.timers {
            if !tm.enabled || !tm.reset_on_manual_run || tm.interval_seconds <= 0 {
                continue;
            }
            let target = tm.action_id.trim();
            if target.is_empty() {
                continue;
            }
            if target == action_id
                || (!action_name.is_empty() && target.eq_ignore_ascii_case(action_name))
            {
                st.timer_states.insert(
                    tm.id.clone(),
                    TimerState {
                        last_fired: now,
                        last_lines: lines,
                        fired_once: true,
                    },
                );
            }
        }
    }

    /// Evaluates enabled timers against `now`, respecting `live_only`, `initial_delay_seconds`,
    /// `min_chat_lines`, `timer_min_gap_seconds` round-robin pacing, and `ignore_min_gap`.
    pub fn evaluate_timers(&self, now: DateTime<Utc>) {
        let cfg = self.current_bot_config();
        let live = self
            .inner
            .bridge
            .is_stream_live
            .as_ref()
            .is_some_and(|f| f());
        let lines = self.inner.chat_lines.load(Ordering::SeqCst);

        let mut to_fire = Vec::new();
        {
            let mut st = self.inner.state.lock();
            let went_live = live && !st.timer_was_live;
            st.timer_was_live = live;

            if !cfg.enabled || cfg.timers.is_empty() {
                return;
            }

            let mut active_ids = HashSet::with_capacity(cfg.timers.len());
            for tm in &cfg.timers {
                if !tm.enabled || tm.interval_seconds <= 0 || tm.action_id.trim().is_empty() {
                    continue;
                }
                active_ids.insert(tm.id.clone());
                if !st.timer_states.contains_key(&tm.id) || (went_live && tm.live_only) {
                    st.timer_states.insert(
                        tm.id.clone(),
                        TimerState {
                            last_fired: now,
                            last_lines: lines,
                            fired_once: false,
                        },
                    );
                }
            }
            st.timer_states.retain(|id, _| active_ids.contains(id));

            let min_gap = ChronoDuration::seconds(cfg.timer_min_gap_seconds.max(0) as i64);
            let in_gap = min_gap > ChronoDuration::zero()
                && st
                    .last_any_timer_fired
                    .is_some_and(|last| now - last < min_gap);
            let mut paced_fired = false;

            let n = cfg.timers.len();
            let start = st.timer_cursor % n;
            for offset in 0..n {
                let idx = (start + offset) % n;
                let tm = &cfg.timers[idx];
                if !tm.enabled || tm.interval_seconds <= 0 || tm.action_id.trim().is_empty() {
                    continue;
                }
                if !tm.ignore_min_gap && (in_gap || paced_fired) {
                    continue;
                }
                if tm.live_only && !live {
                    continue;
                }
                let Some(ts) = st.timer_states.get(&tm.id) else {
                    continue;
                };
                let required_wait = if !ts.fired_once && tm.initial_delay_seconds > 0 {
                    ChronoDuration::seconds(tm.initial_delay_seconds as i64)
                } else {
                    ChronoDuration::seconds(tm.interval_seconds as i64)
                };
                if now - ts.last_fired < required_wait {
                    continue;
                }
                if tm.min_chat_lines > 0
                    && (lines.saturating_sub(ts.last_lines) as i32) < tm.min_chat_lines
                {
                    continue;
                }
                st.timer_states.insert(
                    tm.id.clone(),
                    TimerState {
                        last_fired: now,
                        last_lines: lines,
                        fired_once: true,
                    },
                );
                if !tm.ignore_min_gap {
                    st.last_any_timer_fired = Some(now);
                    st.timer_cursor = (idx + 1) % n;
                    if min_gap > ChronoDuration::zero() {
                        paced_fired = true;
                    }
                }
                to_fire.push(tm.clone());
            }
        }

        for tm in to_fire {
            let mut args = HashMap::new();
            args.insert("user".into(), String::new());
            args.insert("displayName".into(), String::new());
            args.insert("timerId".into(), tm.id);
            args.insert("timerName".into(), tm.name.clone());
            args.insert("triggerName".into(), "Timed Actions".into());
            args.insert("chatLines".into(), lines.to_string());
            self.inject_cached_broadcaster_args(&mut args, "twitch");
            self.logf(&format!(
                "[Bot] Timer {:?} fired -> action {:?}",
                tm.name, tm.action_id
            ));
            self.dispatch_action_queued(&cfg, &tm.action_id, args, "", "", "", "", "", false);
        }
    }

    // Internal bridge helpers used by `subactions.rs`
    pub(crate) fn logf(&self, msg: &str) {
        if let Some(cb) = self.inner.bridge.log.as_ref() {
            cb(msg.to_string());
        } else {
            tracing::debug!("{msg}");
        }
    }

    pub(crate) fn has_speak_tts(&self) -> bool {
        self.inner.bridge.speak_tts_with_options.is_some()
            || self.inner.bridge.speak_tts_on_output.is_some()
            || self.inner.bridge.speak_tts.is_some()
    }

    pub(crate) fn call_speak_tts_with_options(&self, req: SpeakTtsRequest) -> BotResult<()> {
        if let Some(cb) = self.inner.bridge.speak_tts_with_options.as_ref() {
            cb(req)
        } else if let Some(cb) = self.inner.bridge.speak_tts_on_output.as_ref() {
            cb(
                req.text,
                req.voice_id,
                req.speed,
                req.priority,
                req.username,
                req.output_id,
            )
        } else if let Some(cb) = self.inner.bridge.speak_tts.as_ref() {
            cb(
                req.text,
                req.voice_id,
                req.speed,
                req.priority,
                req.username,
            )
        } else {
            Ok(())
        }
    }

    pub(crate) fn can_play_sound(&self, preset: &str, output_id: &str) -> bool {
        if self.inner.bridge.play_sound_with_options.is_some() {
            return true;
        }
        self.inner.bridge.play_sound.is_some() && preset.is_empty() && output_id.is_empty()
    }

    pub(crate) async fn call_play_sound(
        &self,
        output_id: &str,
        preset: &str,
        sound_path: &str,
        vol: f32,
    ) -> BotResult<()> {
        if let Some(cb) = self.inner.bridge.play_sound_with_options.as_ref() {
            cb(
                output_id.to_string(),
                preset.to_string(),
                sound_path.to_string(),
                vol,
            )
            .await
        } else if let Some(cb) = self.inner.bridge.play_sound.as_ref() {
            cb(sound_path.to_string())
        } else {
            Ok(())
        }
    }

    pub(crate) fn has_send_chat(&self) -> bool {
        self.inner.bridge.send_chat.is_some()
    }

    pub(crate) async fn call_send_chat(
        &self,
        platform: &str,
        channel: &str,
        text: &str,
        reply_to: &str,
        as_announcement: bool,
        send_as: &str,
    ) -> BotResult<()> {
        let Some(cb) = self.inner.bridge.send_chat.as_ref() else {
            return Ok(());
        };
        cb(
            platform.to_string(),
            channel.to_string(),
            text.to_string(),
            reply_to.to_string(),
            as_announcement,
            send_as.to_string(),
        )
        .await
    }

    pub(crate) fn connected_chat_platforms(&self) -> Vec<String> {
        self.inner
            .bridge
            .connected_chat_platforms
            .as_ref()
            .map(|f| f())
            .unwrap_or_default()
    }

    pub(crate) fn has_moderate(&self) -> bool {
        self.inner.bridge.moderate.is_some()
    }

    #[allow(clippy::too_many_arguments)]
    pub(crate) async fn call_moderate(
        &self,
        platform: &str,
        action: &str,
        user_id: &str,
        user_name: &str,
        message_id: &str,
        duration_sec: i32,
        reason: &str,
    ) -> BotResult<()> {
        let Some(cb) = self.inner.bridge.moderate.as_ref() else {
            return Ok(());
        };
        cb(
            platform.to_string(),
            action.to_string(),
            user_id.to_string(),
            user_name.to_string(),
            message_id.to_string(),
            duration_sec,
            reason.to_string(),
        )
        .await
    }

    pub(crate) fn has_update_redemption_status(&self) -> bool {
        self.inner.bridge.update_redemption_status.is_some()
    }

    pub(crate) async fn call_update_redemption_status(
        &self,
        platform: &str,
        reward_id: &str,
        redemption_id: &str,
        status: &str,
    ) -> BotResult<()> {
        let Some(cb) = self.inner.bridge.update_redemption_status.as_ref() else {
            return Ok(());
        };
        cb(
            platform.to_string(),
            reward_id.to_string(),
            redemption_id.to_string(),
            status.to_string(),
        )
        .await
    }

    pub(crate) fn has_platform_action(&self) -> bool {
        self.inner.bridge.platform_action.is_some()
    }

    pub(crate) async fn call_platform_action(
        &self,
        req: PlatformActionRequest,
    ) -> BotResult<PlatformActionResult> {
        let Some(cb) = self.inner.bridge.platform_action.as_ref() else {
            return Err(BotError::Bridge(
                "platform action bridge unavailable".into(),
            ));
        };
        cb(req).await
    }

    pub(crate) fn has_lookup_channel_info(&self) -> bool {
        self.inner.bridge.lookup_channel_info.is_some()
    }

    pub(crate) async fn call_lookup_channel_info(
        &self,
        platform: &str,
        user_id: &str,
        user_login: &str,
    ) -> BotResult<ChannelInfo> {
        let Some(cb) = self.inner.bridge.lookup_channel_info.as_ref() else {
            return Ok(ChannelInfo::default());
        };
        cb(
            platform.to_string(),
            user_id.to_string(),
            user_login.to_string(),
        )
        .await
    }

    pub(crate) fn has_overlay_broadcast(&self) -> bool {
        self.inner.bridge.overlay_broadcast.is_some()
    }

    pub(crate) fn call_overlay_broadcast(
        &self,
        plugin_uuid: &str,
        event_name: &str,
        payload: &str,
    ) {
        if let Some(cb) = self.inner.bridge.overlay_broadcast.as_ref() {
            cb(
                plugin_uuid.to_string(),
                event_name.to_string(),
                payload.to_string(),
            );
        }
    }

    pub(crate) fn has_set_overlay_object_visible(&self) -> bool {
        self.inner.bridge.set_overlay_object_visible.is_some()
    }

    pub(crate) fn call_set_overlay_object_visible(
        &self,
        target: &str,
        mode: &str,
    ) -> BotResult<bool> {
        let Some(cb) = self.inner.bridge.set_overlay_object_visible.as_ref() else {
            return Err(BotError::Bridge(
                "overlay visibility bridge unavailable".into(),
            ));
        };
        cb(target, mode)
    }

    pub(crate) fn is_overlay_object_visible(&self, target: &str) -> Option<bool> {
        self.inner
            .bridge
            .is_overlay_object_visible
            .as_ref()
            .and_then(|f| f(target))
    }

    pub(crate) fn has_run_plugin_action(&self) -> bool {
        self.inner.bridge.run_plugin_action.is_some()
    }

    pub(crate) async fn call_run_plugin_action(
        &self,
        plugin_uuid: &str,
        action_id: &str,
        args: ActionArgs,
    ) -> BotResult<(bool, Option<ActionArgs>)> {
        let Some(cb) = self.inner.bridge.run_plugin_action.as_ref() else {
            return Err(BotError::Bridge("plugin bridge unavailable".into()));
        };
        cb(plugin_uuid.to_string(), action_id.to_string(), args).await
    }

    pub(crate) fn has_run_streamerbot_action(&self) -> bool {
        self.inner.bridge.run_streamerbot_action.is_some()
    }

    pub(crate) async fn call_run_streamerbot_action(
        &self,
        target: &str,
        args: HashMap<String, String>,
    ) -> BotResult<()> {
        let Some(cb) = self.inner.bridge.run_streamerbot_action.as_ref() else {
            return Err(BotError::Bridge("Streamer.bot bridge unavailable".into()));
        };
        cb(target.to_string(), args).await
    }

    pub(crate) fn has_control_voice_subtitles(&self) -> bool {
        self.inner.bridge.control_voice_subtitles.is_some()
    }

    pub(crate) fn call_control_voice_subtitles(&self, op: &str) -> BotResult<()> {
        let Some(cb) = self.inner.bridge.control_voice_subtitles.as_ref() else {
            return Ok(());
        };
        cb(op)
    }

    pub(crate) fn is_voice_subtitles_paused(&self) -> bool {
        self.inner
            .bridge
            .is_voice_subtitles_paused
            .as_ref()
            .is_some_and(|f| f())
    }

    pub(crate) fn notify_action_lifecycle(
        &self,
        action_id: &str,
        action_name: &str,
        completed: bool,
    ) {
        if let Some(cb) = self.inner.bridge.on_action_lifecycle.as_ref() {
            cb(action_id.to_string(), action_name.to_string(), completed);
        }
    }

    pub(crate) fn has_bot_control(&self) -> bool {
        self.inner.bridge.bot_control.is_some()
    }

    pub(crate) fn call_bot_control(&self, req: BotControlRequest) -> BotResult<bool> {
        let Some(cb) = self.inner.bridge.bot_control.as_ref() else {
            return Err(BotError::Bridge("bot control bridge unavailable".into()));
        };
        cb(req)
    }

    pub(crate) fn call_send_notification(&self, title: &str, body: &str) {
        if let Some(cb) = self.inner.bridge.send_notification.as_ref() {
            cb(title.to_string(), body.to_string());
        }
    }

    pub(crate) fn has_prompt_input(&self) -> bool {
        self.inner.bridge.prompt_input.is_some()
    }

    pub(crate) async fn call_prompt_input(
        &self,
        title: &str,
        prompt: &str,
        default_val: &str,
    ) -> Option<String> {
        let cb = self.inner.bridge.prompt_input.as_ref()?;
        cb(
            title.to_string(),
            prompt.to_string(),
            default_val.to_string(),
        )
        .await
    }
}

/// Reports whether a stored session binding conflicts with `(target_id, target_started_at)`.
pub fn session_binding_mismatched(
    stored_id: i64,
    stored_started_at: Option<DateTime<Utc>>,
    target_id: i64,
    target_started_at: Option<DateTime<Utc>>,
) -> bool {
    if target_id <= 0 || stored_id <= 0 {
        return false;
    }
    if stored_id != target_id {
        return true;
    }
    if let (Some(t), Some(s)) = (target_started_at, stored_started_at) {
        return s != t.trunc_subsecs(3);
    }
    false
}

fn platform_trigger_positional_args(ev: &Event) -> Vec<String> {
    if matches!(ev.kind, EventKind::Message | EventKind::Redemption) {
        ev.text
            .split_whitespace()
            .map(ToString::to_string)
            .collect()
    } else {
        Vec::new()
    }
}

fn synthesize_test_trigger_event(tr: &BotTriggerDef) -> Event {
    let plat = {
        let p = tr.platform.trim().to_ascii_lowercase();
        if p.is_empty() {
            "twitch".to_string()
        } else {
            p
        }
    };
    let kind_str = tr.event_kind.trim().to_ascii_lowercase();
    let kind = if kind_str.is_empty() || kind_str == "any_paid" {
        match plat.as_str() {
            "youtube" => EventKind::SuperChat,
            "kick" | "tiktok" => EventKind::Gift,
            _ => EventKind::Cheer,
        }
    } else {
        kind_str.parse::<EventKind>().unwrap_or(EventKind::Cheer)
    };

    let mut amt = tr.min_amount;
    if amt <= 0.0 {
        amt = match kind {
            EventKind::Cheer => 100.0,
            EventKind::Redemption => 500.0,
            EventKind::SuperChat | EventKind::SuperSticker | EventKind::CharityDonation => 10.0,
            EventKind::Gift => 100.0,
            EventKind::Raid => 25.0,
            EventKind::Like => 15.0,
            _ => 1.0,
        };
    }
    if tr.max_amount > 0.0 && amt > tr.max_amount {
        amt = tr.max_amount;
    }

    let item = {
        let rf = tr.reward_filter.trim();
        if !rf.is_empty() {
            rf.to_string()
        } else {
            match kind {
                EventKind::Redemption => "Hydrate".to_string(),
                EventKind::Gift => match plat.as_str() {
                    "tiktok" => "Rose".to_string(),
                    "youtube" => "Heart".to_string(),
                    _ => "Kicks".to_string(),
                },
                EventKind::SuperSticker => "Super Sticker".to_string(),
                _ => String::new(),
            }
        }
    };

    let mut ev = Event {
        id: format!(
            "test-trig-{}",
            Utc::now().timestamp_nanos_opt().unwrap_or_default()
        ),
        platform: plat.clone(),
        channel: "testchannel".to_string(),
        kind,
        timestamp: Utc::now(),
        user_id: "test-user-1".to_string(),
        user_name: "tester".to_string(),
        display_name: "Tester".to_string(),
        text: "Test trigger message".to_string(),
        amount: amt,
        count: (amt as i32).max(1),
        reward_title: item.clone(),
        item_name: item,
        ..Default::default()
    };

    match kind {
        EventKind::Cheer => {
            ev.currency = "bits".to_string();
            ev.unit_amount = 1.0;
        }
        EventKind::Redemption => {
            ev.currency = "points".to_string();
            ev.reward_id = "test-reward-id".to_string();
        }
        EventKind::SuperChat | EventKind::SuperSticker | EventKind::CharityDonation => {
            ev.currency = "USD".to_string();
            ev.unit_amount = amt;
            ev.count = 1;
        }
        EventKind::Gift => match plat.as_str() {
            "tiktok" => {
                ev.currency = "Diamonds".to_string();
                ev.count = 1;
                ev.unit_amount = amt;
            }
            "youtube" => {
                ev.currency = "Jewels".to_string();
                ev.count = 1;
                ev.unit_amount = amt;
            }
            _ => {
                ev.currency = "kicks".to_string();
                ev.unit_amount = 1.0;
            }
        },
        EventKind::Resub => {
            ev.months = (amt as i32).max(1);
            ev.amount = 0.0;
            ev.sub_tier = "Tier 1".to_string();
        }
        EventKind::Sub => {
            ev.months = 1;
            ev.amount = 0.0;
            ev.sub_tier = "Tier 1".to_string();
        }
        EventKind::GiftSub => {
            ev.amount = 0.0;
            ev.sub_tier = "Tier 1".to_string();
        }
        EventKind::Like => {
            ev.currency = "likes".to_string();
            ev.unit_amount = amt;
        }
        EventKind::Raid => {
            ev.text = format!("raided with {} viewers!", (amt as i32).max(1));
        }
        EventKind::Follow | EventKind::Share | EventKind::Announcement => {
            ev.amount = 0.0;
            ev.count = 0;
        }
        _ => {}
    }
    ev
}

fn match_obs_event_kind(trigger_kind: &str, event_type: &str) -> bool {
    let tk = trigger_kind.trim().to_ascii_lowercase();
    let et = event_type.trim().to_ascii_lowercase();
    if tk == et {
        return true;
    }
    if matches!(tk.as_str(), "obsconnected" | "connected")
        && matches!(et.as_str(), "obsconnected" | "connected")
    {
        return true;
    }
    if matches!(tk.as_str(), "obsdisconnected" | "disconnected")
        && matches!(et.as_str(), "obsdisconnected" | "disconnected")
    {
        return true;
    }
    false
}
