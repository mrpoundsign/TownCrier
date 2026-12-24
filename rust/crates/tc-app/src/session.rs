//! Application `Session` coordinating configuration, secrets, platform connectors,
//! chat filtering/routing, translation, speech queue, audio outputs, STT subtitles,
//! event logging, bot automation, OBS, plugin host, WebSocket server, Streamer.bot
//! compatibility, and remote worker failover.
//!
//! Ported from Go `internal/app/session.go`.

use std::collections::HashMap;
use std::future::Future;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicI64, AtomicU64, AtomicU8, Ordering};
use std::sync::{Arc, Weak};
use std::time::{Duration, Instant};

use chrono::{DateTime, Utc};
use parking_lot::{Mutex, RwLock};
use tc_audio::{AlertSoundCache, CaptureMonitor, SpatialPosition};
use tc_bot::{
    merge_stream_identities, normalize_stream_identity, session_binding_mismatched,
    stream_identity_matches, stream_identity_matches_any, Engine as BotEngine, GlobalVarChange,
    HostBridge, Store as BotStore, VoiceTranscriptEvent,
};
use tc_bots::{should_ignore_broadcaster, Matcher as BotMatcher};
use tc_chat::{
    effective_blocked_words, evaluate_read_rules, normalize_hex_color, shift_emote_spans,
    should_ignore_mention_or_reply, CopypastaFilter, EmoteSpan, Event, EventKind, ModerationAction,
    ModerationEvent, Router, SanitizeOptions, Sanitizer, DEFAULT_MAX_RUNES,
};
use tc_config::{
    next_tts_output_mode, normalize_mic_gate_mode, normalize_tts_output_mode, Config,
    MemoryStore as ConfigMemoryStore, Store as ConfigStore, DEFAULT_ALERT_COOLDOWN_MS,
    DEFAULT_IDLE_TIMEOUT_SECONDS, DEFAULT_MIC_RELEASE_MS, DEFAULT_MIC_THRESHOLD_DB,
    DEFAULT_STREAMER_BOT_HOST, DEFAULT_STREAMER_BOT_PORT, MIC_GATE_MODE_DUCK, MIC_GATE_MODE_OFF,
    MIC_GATE_MODE_PAUSE, SECRET_OBS_PASSWORD, TTS_MODE_ALWAYS_OFF, TTS_MODE_ALWAYS_ON,
    TTS_MODE_AUTO_IDLE,
};
use tc_eventlog::{
    Entry, EventOutcome, Manager as EventLogManager, OutcomeUpdate, RetentionPolicy, StreamSession,
};
use tc_obs::{
    Client as ObsClient, ClientStatus as ObsClientStatus, ConnectionState as ObsConnState,
    Event as ObsEvent,
};
use tc_platform_kick::{
    ConnectionStatus as KickStatus, Connector as KickConnector, OAuthManager as KickOAuth,
};
use tc_platform_tiktok::{
    normalize_username as normalize_tiktok_username, ConnectionStatus as TikTokStatus,
    Connector as TikTokConnector,
};
use tc_platform_twitch::{
    AutoModHoldEvent, ConnectionStatus as TwitchStatus, Connector as TwitchConnector,
    OAuthManager as TwitchOAuth,
};
use tc_platform_youtube::{
    ConnectionStatus as YouTubeStatus, Connector as YouTubeConnector, OAuthManager as YouTubeOAuth,
};
use tc_pluginhost::{
    HostCallbacks, Manager as PluginManager, Options as PluginHostOptions,
    SpeakRequest as PluginSpeakRequest,
};
use tc_proto::control::v1::SpeechEvent;
use tc_proto::plugin::v1::TtsSpeechLifecycleEvent;
use tc_queue::{EngineHandle, Item as QueueItem, PlayerHandle, Queue};
use tc_remote::{Client as RemoteClient, InfoResponse as RemoteInfoResponse};
use tc_secrets::{MemoryStore as SecretsMemoryStore, SecretStore};
use tc_stt::{
    Engine as SttEngine, Segmenter as SttSegmenter, SegmenterConfig as SttSegmenterConfig,
};
use tc_translate::{
    should_translate_with_options, DetectOptions, Service as TranslateService, TranslateOptions,
    TranslationResult, DEFAULT_TIMEOUT as DEFAULT_TRANSLATE_TIMEOUT,
};
use tc_tts::{
    auto_voice_ids_for_models, effective_auto_blends, set_auto_voice_blends,
    set_custom_voice_blends, voice_ids_for_models,
};
use tc_ws::{Server as WsServer, SpeakRequest, SubtitleEvent};
use thiserror::Error;
use tokio::sync::watch;

use crate::apptest::PlatformHost;
use crate::audio_outputs::ManagedAudioOutput;
use crate::idle::system_idle_duration;
use crate::stt_log_coalescer::{SttLogCoalescer, SttRefineJob, SttUtterance};
use crate::tiktok_likes::{
    format_tiktok_like_text, TikTokLikeTracker, DEFAULT_TIKTOK_LIKE_DEBOUNCE,
    DEFAULT_TIKTOK_LIKE_MAX_HOLD,
};

pub(crate) const TRANSLATION_API_KEY_SECRET_KEY: &str = "translation_api_key";
pub(crate) const REMOTE_AUTH_TOKEN_SECRET_KEY: &str = "remote_auth_token";

#[allow(dead_code)]
const STT_RECENT_CHATTER_TTL: Duration = Duration::from_secs(15 * 60);
#[allow(dead_code)]
const STT_RECENT_CHATTER_LIMIT: usize = 32;

/// Session lifecycle errors matching Go `ErrAlreadyStarted` / `ErrNotRunning`.
#[derive(Debug, Error, PartialEq, Eq)]
pub enum SessionError {
    #[error("session already started")]
    AlreadyStarted,
    #[error("session not running")]
    NotRunning,
    #[error("{0}")]
    Other(String),
}

pub type TwitchStatusFn = Arc<dyn Fn(&str, &str) + Send + Sync>;
pub type YouTubeStatusFn = Arc<dyn Fn(&str, &str) + Send + Sync>;
pub type TikTokStatusFn = Arc<dyn Fn(&str, &str) + Send + Sync>;
pub type KickStatusFn = Arc<dyn Fn(&str, &str) + Send + Sync>;
pub type EventDispatchedFn = Arc<dyn Fn(Event, String) + Send + Sync>;
pub type TTSModeStateFn = Arc<dyn Fn(&str, bool, bool) + Send + Sync>;
pub type VolumeChangedFn = Arc<dyn Fn(f32) + Send + Sync>;
pub type OverlayLayoutChangedFn = Arc<dyn Fn() + Send + Sync>;
pub type OBSStatusFn = Arc<dyn Fn(ObsClientStatus) + Send + Sync>;
pub type IdleProviderFn = Arc<dyn Fn() -> Duration + Send + Sync>;
pub type MicLevelFn = Arc<dyn Fn(f32, bool) + Send + Sync>;
pub type HeldListenerFn = Arc<dyn Fn() + Send + Sync>;
pub type EphemeralOverlaySubFn = Arc<dyn Fn(Entry) + Send + Sync>;
pub type VoiceSubtitleFn = Arc<dyn Fn(SubtitleEvent) + Send + Sync>;
pub type STTStatusFn = Arc<dyn Fn(bool, bool, &str) + Send + Sync>;
pub type SubtitlesPauseFn = Arc<dyn Fn() + Send + Sync>;
pub type MicMuteStateFn = Arc<dyn Fn() + Send + Sync>;
pub type VoiceTranscriptFn = Arc<dyn Fn(VoiceTranscriptEvent) + Send + Sync>;
pub type NotificationHandlerFn = Arc<dyn Fn(&str, &str) + Send + Sync>;
pub type PromptInputHandlerFn = Arc<dyn Fn(&str, &str, &str) -> (String, bool) + Send + Sync>;
pub type ExtraPlayerFactoryFn = Arc<dyn Fn(&str) -> Result<PlayerHandle, String> + Send + Sync>;
pub type MicDeviceSwitcherFn = Arc<dyn Fn(&str, &str) -> Result<String, String> + Send + Sync>;
pub type STTEngineFactoryFn =
    Arc<dyn Fn(&str, &str, i32, bool) -> Result<Arc<dyn SttEngine>, String> + Send + Sync>;
pub type STTSegmenterFactoryFn =
    Arc<dyn Fn(SttSegmenterConfig) -> Result<Arc<dyn SttSegmenter>, String> + Send + Sync>;
pub type STTNowFn = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;
pub type RemoteStatusFn = Arc<dyn Fn(bool, RemoteInfoResponse, String) + Send + Sync>;
pub type SBBridgeStatusFn = Arc<dyn Fn(tc_compat_streamerbot::BridgeStatus) + Send + Sync>;

/// Optional override hook applied during [`Session::new`].
pub type SessionOption = Box<dyn FnOnce(&Session)>;

#[derive(Clone)]
pub(crate) struct SttRecentChatter {
    pub name: String,
    pub seen_at: DateTime<Utc>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
#[repr(u8)]
pub(crate) enum PendingBotTransitionKind {
    None = 0,
    StartReset = 1,
    Bind = 2,
    Resume = 3,
}

impl PendingBotTransitionKind {
    fn from_u8(v: u8) -> Self {
        match v {
            1 => Self::StartReset,
            2 => Self::Bind,
            3 => Self::Resume,
            _ => Self::None,
        }
    }
}

pub(crate) struct SessionRuntimeState {
    pub running: bool,
    pub cfg: Arc<Config>,
    pub player: Option<PlayerHandle>,
    pub duckable_player: Option<Arc<dyn tc_audio::DuckablePlayer>>,
    pub engine: Option<EngineHandle>,
    pub failover_tts_engine: Option<Arc<tc_tts::FailoverEngine>>,
    pub event_log: Option<Arc<EventLogManager>>,
    pub translator: Arc<TranslateService>,

    pub on_twitch_status: Option<TwitchStatusFn>,
    pub on_youtube_status: Option<YouTubeStatusFn>,
    pub on_tiktok_status: Option<TikTokStatusFn>,
    pub on_kick_status: Option<KickStatusFn>,
    pub on_event_dispatched: Option<EventDispatchedFn>,
    pub on_tts_mode_state: Option<TTSModeStateFn>,
    pub on_volume_changed: Option<VolumeChangedFn>,
    pub on_overlay_layout_changed: Option<OverlayLayoutChangedFn>,
    pub on_obs_status: Option<OBSStatusFn>,
    pub extra_obs_status: Vec<OBSStatusFn>,
    pub on_mic_level: Option<MicLevelFn>,
    pub mic_device_switcher: Option<MicDeviceSwitcherFn>,
    pub active_mic_device_id: String,

    pub idle_provider: IdleProviderFn,
    pub user_idle: bool,
    pub last_output_mode: String,
    pub last_speak_active: bool,
    pub idle_stop_tx: Option<watch::Sender<bool>>,
    pub idle_task: Option<std::thread::JoinHandle<()>>,
    pub last_alert_at: Option<Instant>,
}

pub(crate) struct StreamState {
    pub live_platforms: HashMap<String, String>,
    pub active_session_id: i64,
    pub live_run_id: i64,
}

pub(crate) struct PendingBotState {
    pub pending_bot_op: PendingBotTransitionKind,
    pub pending_bot_reset_sid: i64,
    pub pending_bot_reset_started_at: Option<DateTime<Utc>>,
    pub pending_bot_reset_ident: String,
    pub pending_ident_tokens: String,
    pub pending_ident_sid: i64,
    pub pending_ident_base_ident: String,
}

pub(crate) struct HeldState {
    pub held_messages: Vec<AutoModHoldEvent>,
    pub held_resolving: std::collections::HashSet<String>,
    pub held_listeners: HashMap<u64, HeldListenerFn>,
}

pub(crate) struct SttState {
    pub model_dir: String,
    pub engine: Option<Arc<dyn SttEngine>>,
    pub engine_key: String,
    pub engine_factory: Option<STTEngineFactoryFn>,
    pub segmenter: Option<Arc<dyn SttSegmenter>>,
    pub seg_key: String,
    pub seg_factory: Option<STTSegmenterFactoryFn>,
    pub utt_tx: Option<std::sync::mpsc::SyncSender<SttUtterance>>,
    pub refine_tx: Option<std::sync::mpsc::SyncSender<SttRefineJob>>,
    pub partial_tx: Option<std::sync::mpsc::SyncSender<Vec<f32>>>,
    pub utt_depth: Arc<AtomicU64>,
    pub stop_tx: Option<watch::Sender<bool>>,
    pub worker_handles: Vec<std::thread::JoinHandle<()>>,
    pub log_coalescer: Option<SttLogCoalescer>,
    pub now_func: Option<STTNowFn>,
    pub latest_subtitle: Option<SubtitleEvent>,
    pub on_voice_subtitle: Option<VoiceSubtitleFn>,
    pub on_stt_status: Option<STTStatusFn>,
    pub extra_stt_status: Vec<STTStatusFn>,
    pub on_subtitles_pause_state: Vec<SubtitlesPauseFn>,
    pub on_mic_mute_state: Vec<MicMuteStateFn>,
    pub recent_voice_transcripts: Vec<VoiceTranscriptEvent>,
    pub on_voice_transcripts: Vec<VoiceTranscriptFn>,
    pub recent_speech_text: String,
    pub recent_speech_at: Option<DateTime<Utc>>,
}

pub(crate) struct RemoteState {
    pub client: Option<Arc<RemoteClient>>,
    pub sub_id: Option<u64>,
    pub last_token: String,
    pub on_status: HashMap<u64, RemoteStatusFn>,
}

pub(crate) struct SBBridgeState {
    pub on_status: Option<SBBridgeStatusFn>,
    pub last_key: String,
}

pub(crate) struct ExtraOutputsState {
    pub players: HashMap<String, ManagedAudioOutput>,
    pub factory: Option<ExtraPlayerFactoryFn>,
}

pub(crate) struct SessionInner {
    pub state: RwLock<SessionRuntimeState>,
    pub config_update_mu: Mutex<()>,
    pub closed: AtomicBool,
    #[allow(dead_code)]
    pub panic_gen: AtomicU64,
    pub event_seq: AtomicU64,
    pub started_at: DateTime<Utc>,

    pub secrets: Arc<dyn SecretStore>,
    pub config_store: Arc<dyn ConfigStore>,
    #[allow(dead_code)]
    pub bot_cache_path: String,
    pub bot_data_dir: String,
    pub alert_cache: Arc<AlertSoundCache>,
    pub sanitizer: Arc<Sanitizer>,
    pub copypasta: Arc<CopypastaFilter>,
    pub router: Arc<Router>,
    pub bots: Option<Arc<BotMatcher>>,
    pub mic_monitor: Arc<CaptureMonitor>,
    pub queue: Arc<Queue>,

    pub twitch_connector: TwitchConnector,
    pub twitch_oauth: TwitchOAuth,
    pub twitch_bot_oauth: TwitchOAuth,
    pub youtube_connector: YouTubeConnector,
    pub youtube_oauth: YouTubeOAuth,
    pub tiktok_connector: TikTokConnector,
    pub tiktok_likes: TikTokLikeTracker,
    pub kick_connector: KickConnector,
    pub kick_oauth: KickOAuth,

    pub ws_server: RwLock<Option<WsServer>>,
    pub plugin_mgr: RwLock<Option<Arc<PluginManager>>>,
    pub plugin_llm_sem: Arc<tokio::sync::Semaphore>,
    pub bot_engine: RwLock<Option<BotEngine>>,
    pub sb_server: RwLock<Option<tc_compat_streamerbot::WSServer>>,
    pub sb_bridge: RwLock<Option<tc_compat_streamerbot::WSBridge>>,
    pub sb_instance_id: String,
    pub sb_bridge_state: Mutex<SBBridgeState>,
    pub obs_connected: AtomicBool,

    pub extra_outputs: Mutex<ExtraOutputsState>,
    pub stream_mu: Mutex<StreamState>,
    pub bot_transition_mu: Mutex<()>,
    pub pending_bot_state: Mutex<PendingBotState>,
    pub last_bot_stream_touch_unix: AtomicI64,
    pub last_bot_stream_attempt_unix: AtomicI64,
    pub live_bot_bound: AtomicBool,
    pub pending_bot_reset: AtomicBool,
    pub pending_bot_op_atomic: AtomicU8,
    pub pending_ident_dirty: AtomicBool,
    pub last_bot_retry_attempt_unix: AtomicI64,

    pub held_mu: Mutex<HeldState>,
    pub held_sub_seq: AtomicU64,
    pub ephemeral_overlay_mu: Mutex<HashMap<u64, EphemeralOverlaySubFn>>,
    pub ephemeral_overlay_seq: AtomicU64,

    pub stt_mu: Mutex<SttState>,
    pub stt_sync_mu: Mutex<()>,
    pub stt_speaking: AtomicBool,
    pub stt_overlay_speaking: AtomicBool,
    pub stt_transcribing: AtomicBool,
    pub stt_last_decode_ms: AtomicI64,
    pub stt_seq: AtomicU64,
    pub stt_utt_gen: AtomicU64,
    pub obs_mute_sync_gen: AtomicU64,
    pub obs_mute_sync_mu: Mutex<String>,
    pub mic_muted: AtomicBool,
    pub obs_mic_muted: AtomicBool,
    pub mic_manual_override: AtomicBool,
    pub bot_subtitles_paused: AtomicBool,
    pub stt_chatters_mu: Mutex<Vec<SttRecentChatter>>,

    pub notify_handler: RwLock<Option<NotificationHandlerFn>>,
    pub prompt_handler: RwLock<Option<PromptInputHandlerFn>>,

    pub remote_mu: RwLock<RemoteState>,
    pub remote_sub_seq: AtomicU64,

    pub rt_handle: Option<tokio::runtime::Handle>,
    pub owned_rt: Mutex<Option<Arc<tokio::runtime::Runtime>>>,
}

impl Drop for SessionInner {
    fn drop(&mut self) {
        if let Some(rt) = self.owned_rt.get_mut().take() {
            if tokio::runtime::Handle::try_current().is_ok() {
                std::thread::spawn(move || drop(rt));
            } else {
                drop(rt);
            }
        }
    }
}

/// Runs an async future from a synchronous context without panicking regardless
/// of whether the caller is inside a multi-thread Tokio runtime, current-thread
/// runtime, or plain OS thread.
pub(crate) fn run_sync<F>(handle: Option<&tokio::runtime::Handle>, fut: F) -> F::Output
where
    F: Future + Send + 'static,
    F::Output: Send + 'static,
{
    if let Some(h) = handle {
        if h.runtime_flavor() == tokio::runtime::RuntimeFlavor::MultiThread {
            if let Ok(curr) = tokio::runtime::Handle::try_current() {
                if curr.runtime_flavor() == tokio::runtime::RuntimeFlavor::MultiThread {
                    return tokio::task::block_in_place(|| h.block_on(fut));
                }
                let h_c = h.clone();
                return std::thread::spawn(move || h_c.block_on(fut))
                    .join()
                    .expect("spawned async helper panicked");
            }
            return h.block_on(fut);
        }
    }
    if let Ok(curr) = tokio::runtime::Handle::try_current() {
        if curr.runtime_flavor() == tokio::runtime::RuntimeFlavor::MultiThread {
            return tokio::task::block_in_place(|| curr.block_on(fut));
        }
        return std::thread::spawn(move || {
            let rt = tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .expect("build temp tokio runtime");
            rt.block_on(fut)
        })
        .join()
        .expect("spawned async helper panicked");
    }
    if let Some(h) = handle {
        return h.block_on(fut);
    }
    let rt = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .expect("build fallback tokio runtime");
    rt.block_on(fut)
}

/// Coordinates application state, configuration, secrets, and all subsystems.
/// Cloning `Session` shares the underlying state via `Arc`.
#[derive(Clone)]
pub struct Session {
    pub(crate) inner: Arc<SessionInner>,
}

impl Session {
    pub(crate) fn from_weak(weak: &Weak<SessionInner>) -> Option<Self> {
        weak.upgrade().map(|inner| Self { inner })
    }

    pub(crate) fn downgrade(&self) -> Weak<SessionInner> {
        Arc::downgrade(&self.inner)
    }

    /// Creates an application session initialized with configuration, secret store, and config store.
    pub fn new(
        cfg: Option<Config>,
        secrets: Option<Arc<dyn SecretStore>>,
        config_store: Option<Arc<dyn ConfigStore>>,
        opts: Vec<SessionOption>,
    ) -> Self {
        let cfg_val = cfg.unwrap_or_default();
        let secrets_store: Arc<dyn SecretStore> =
            secrets.unwrap_or_else(|| Arc::new(SecretsMemoryStore::new()));
        let cfg_store: Arc<dyn ConfigStore> =
            config_store.unwrap_or_else(|| Arc::new(ConfigMemoryStore::new(Some(cfg_val.clone()))));

        let matcher = BotMatcher::new().ok().map(Arc::new);
        let sanitizer = Arc::new(Sanitizer::new(DEFAULT_MAX_RUNES));
        let router = Arc::new(Router::new());

        set_custom_voice_blends(&cfg_val.tts.custom_blends);
        set_auto_voice_blends(&effective_auto_blends(
            &cfg_val.tts.effective_enabled_models(),
            &cfg_val.global_chat_rules.disabled_chatter_voices,
            cfg_val.global_chat_rules.hash_chatter_voices,
            cfg_val.global_chat_rules.auto_blend_count,
        ));

        let init_mode = normalize_tts_output_mode(&cfg_val.tts.output_mode).to_string();
        let tr_svc = Arc::new(TranslateService::new());

        let loc = cfg_store.location();
        let trimmed_loc = loc.trim();
        let mut bot_cache_path = String::new();
        let mut plugin_base_dir = String::new();
        let mut plugin_kv_path = ":memory:".to_string();
        let mut bot_db_path = ":memory:".to_string();
        let mut bot_data_dir = String::new();

        if !trimmed_loc.is_empty() && trimmed_loc != "memory" {
            let base_dir = PathBuf::from(trimmed_loc)
                .parent()
                .map(|p| p.to_path_buf())
                .unwrap_or_else(|| PathBuf::from("."));
            let cache_dir = base_dir.join("cache");
            tr_svc.set_disk_cache_path(&cache_dir.join("translations.json").to_string_lossy());
            router
                .pronoun_cache()
                .set_disk_cache_path(&cache_dir.join("pronouns.json"));
            bot_cache_path = cache_dir
                .join("known_bots.json")
                .to_string_lossy()
                .into_owned();
            if let Some(m) = &matcher {
                let _ = m.load_cache(std::path::Path::new(&bot_cache_path));
            }
            let p_dir = base_dir.join("plugins");
            plugin_base_dir = p_dir.to_string_lossy().into_owned();
            plugin_kv_path = p_dir.join("plugins_kv.db").to_string_lossy().into_owned();
            let b_data = base_dir.join("bot-data");
            bot_data_dir = b_data.to_string_lossy().into_owned();
            bot_db_path = base_dir.join("bot_state.db").to_string_lossy().into_owned();
        }

        let init_thresh = if cfg_val.audio.mic_threshold_db == 0.0 {
            DEFAULT_MIC_THRESHOLD_DB
        } else {
            cfg_val.audio.mic_threshold_db
        };
        let init_rel_ms = if cfg_val.audio.mic_release_ms <= 0 {
            DEFAULT_MIC_RELEASE_MS
        } else {
            cfg_val.audio.mic_release_ms
        };
        let mic_monitor = Arc::new(CaptureMonitor::new(
            init_thresh,
            Duration::from_millis(init_rel_ms as u64),
        ));

        let twitch_oauth = TwitchOAuth::new("", Arc::clone(&secrets_store));
        let twitch_bot_oauth = TwitchOAuth::new_bot("", Arc::clone(&secrets_store));
        let youtube_oauth = YouTubeOAuth::new("", "", Arc::clone(&secrets_store));
        let kick_oauth = KickOAuth::new("", "", Arc::clone(&secrets_store));

        let cfg_arc = Arc::new(cfg_val.clone());
        let (rt_handle, owned_rt) = match tokio::runtime::Handle::try_current() {
            Ok(h) if h.runtime_flavor() == tokio::runtime::RuntimeFlavor::MultiThread => {
                (Some(h), None)
            }
            _ => {
                let rt = tokio::runtime::Builder::new_multi_thread()
                    .worker_threads(2)
                    .enable_all()
                    .build()
                    .ok()
                    .map(Arc::new);
                let h = rt.as_ref().map(|r| r.handle().clone());
                (h, rt)
            }
        };

        let (sb_instance_id, mut init_err_holder) = (
            format!("towncrier-{}", hex::encode(rand::random::<[u8; 8]>())),
            (),
        );
        let _ = &mut init_err_holder;

        let inner = Arc::new_cyclic(|weak: &Weak<SessionInner>| {
            let w_voice = weak.clone();
            router.set_voice_pool_provider(Some(Arc::new(move |c: &Config| {
                let mut voices: Vec<String> = Vec::new();
                let mut models: Vec<String> = Vec::new();
                if let Some(s) = Session::from_weak(&w_voice) {
                    if let Some(eng) = s.engine() {
                        voices = eng.as_engine().voices();
                    }
                }
                if models.is_empty() {
                    models = c.tts.effective_enabled_models();
                }
                if voices.is_empty() && !models.is_empty() {
                    voices = voice_ids_for_models(&models);
                }
                if c.global_chat_rules.auto_blend_count > 0 && !models.is_empty() {
                    voices.extend(auto_voice_ids_for_models(&models));
                }
                voices
            })));

            let w_tw_ev = weak.clone();
            let w_tw_mod = weak.clone();
            let w_tw_st = weak.clone();
            let twitch_connector = TwitchConnector::new(
                Some(Arc::new(move |ev: Event| {
                    if let Some(s) = Session::from_weak(&w_tw_ev) {
                        let _ = s.dispatch_event(&mut ev.clone());
                    }
                })),
                Some(Arc::new(move |ev: ModerationEvent| {
                    if let Some(s) = Session::from_weak(&w_tw_mod) {
                        s.dispatch_moderation(&ev);
                    }
                })),
                Some(Arc::new(move |status: TwitchStatus, detail: String| {
                    if let Some(s) = Session::from_weak(&w_tw_st) {
                        let cb = s.inner.state.read().on_twitch_status.clone();
                        if let Some(f) = cb {
                            f(status.as_str(), &detail);
                        }
                    }
                })),
            );
            twitch_connector.set_oauth_manager(Some(twitch_oauth.clone()));
            twitch_connector.set_bot_oauth_manager(Some(twitch_bot_oauth.clone()));
            let w_tw_auth = weak.clone();
            twitch_oauth
                .token_manager()
                .add_on_auth_change(Arc::new(move || {
                    if let Some(s) = Session::from_weak(&w_tw_auth) {
                        s.refresh_twitch_oauth();
                    }
                }));
            let w_tw_hold = weak.clone();
            twitch_connector.set_on_auto_mod_hold(Some(Arc::new(move |ev: AutoModHoldEvent| {
                if let Some(s) = Session::from_weak(&w_tw_hold) {
                    s.handle_auto_mod_hold(Some(&ev));
                }
            })));
            let w_tw_live = weak.clone();
            twitch_connector.set_on_stream_state_change(Some(Arc::new(move |live: bool| {
                if let Some(s) = Session::from_weak(&w_tw_live) {
                    let ch = s.inner.twitch_connector.channel();
                    s.update_platform_stream_state("twitch", &ch, live);
                }
            })));

            let w_yt_ev = weak.clone();
            let w_yt_mod = weak.clone();
            let w_yt_st = weak.clone();
            let youtube_connector = YouTubeConnector::new(
                Some(Arc::new(move |ev: Event| {
                    if let Some(s) = Session::from_weak(&w_yt_ev) {
                        let _ = s.dispatch_event(&mut ev.clone());
                    }
                })),
                Some(Arc::new(move |ev: ModerationEvent| {
                    if let Some(s) = Session::from_weak(&w_yt_mod) {
                        s.dispatch_moderation(&ev);
                    }
                })),
                Some(Arc::new(move |status: YouTubeStatus, detail: String| {
                    if let Some(s) = Session::from_weak(&w_yt_st) {
                        let t = s.inner.youtube_connector.target();
                        let target = if t.is_empty() { detail.clone() } else { t };
                        s.update_platform_stream_state(
                            "youtube",
                            &target,
                            status == YouTubeStatus::Connected,
                        );
                        let cb = s.inner.state.read().on_youtube_status.clone();
                        if let Some(f) = cb {
                            f(status.as_str(), &detail);
                        }
                    }
                })),
            );
            youtube_connector.set_oauth_manager(Some(youtube_oauth.clone()));

            let w_tt_ev = weak.clone();
            let w_tt_st = weak.clone();
            let tiktok_connector = TikTokConnector::new(
                Some(Arc::new(move |ev: Event| {
                    if let Some(s) = Session::from_weak(&w_tt_ev) {
                        let _ = s.dispatch_event(&mut ev.clone());
                    }
                })),
                Some(Arc::new(move |status: TikTokStatus, detail: String| {
                    if let Some(s) = Session::from_weak(&w_tt_st) {
                        let u = s.inner.tiktok_connector.username();
                        let user = if u.is_empty() { detail.clone() } else { u };
                        s.update_platform_stream_state(
                            "tiktok",
                            &user,
                            status == TikTokStatus::Connected,
                        );
                        if status == TikTokStatus::Disconnected
                            || status == TikTokStatus::WaitingForStream
                        {
                            s.inner.tiktok_likes.reset();
                        }
                        let cb = s.inner.state.read().on_tiktok_status.clone();
                        if let Some(f) = cb {
                            f(status.as_str(), &detail);
                        }
                    }
                })),
            );

            let w_kk_ev = weak.clone();
            let w_kk_mod = weak.clone();
            let w_kk_st = weak.clone();
            let kick_connector = KickConnector::new(
                Some(Arc::new(move |ev: Event| {
                    if let Some(s) = Session::from_weak(&w_kk_ev) {
                        let _ = s.dispatch_event(&mut ev.clone());
                    }
                })),
                Some(Arc::new(move |ev: ModerationEvent| {
                    if let Some(s) = Session::from_weak(&w_kk_mod) {
                        s.dispatch_moderation(&ev);
                    }
                })),
                Some(Arc::new(move |status: KickStatus, detail: String| {
                    if let Some(s) = Session::from_weak(&w_kk_st) {
                        let cb = s.inner.state.read().on_kick_status.clone();
                        if let Some(f) = cb {
                            f(status.as_str(), &detail);
                        }
                    }
                })),
            );
            kick_connector.set_oauth_manager(kick_oauth.clone());
            let w_kk_live = weak.clone();
            kick_connector.set_on_stream_state_change(Some(Arc::new(move |live: bool| {
                if let Some(s) = Session::from_weak(&w_kk_live) {
                    let ch = s.inner.kick_connector.channel();
                    s.update_platform_stream_state("kick", &ch, live);
                }
            })));

            let w_q_cfg = weak.clone();
            let queue = Arc::new(Queue::new(
                None,
                None,
                Some(Arc::new(move || {
                    Session::from_weak(&w_q_cfg)
                        .map(|s| s.config_snapshot())
                        .unwrap_or_else(|| Arc::new(Config::default()))
                })),
            ));

            let w_q_res = weak.clone();
            queue.set_player_resolver(Some(Arc::new(move |out_id: &str| {
                let s = Session::from_weak(&w_q_res).ok_or_else(|| "session closed".to_string())?;
                s.resolve_output_player(out_id)
            })));
            let w_q_panic = weak.clone();
            queue.set_on_panic(Some(Arc::new(move || {
                if let Some(s) = Session::from_weak(&w_q_panic) {
                    s.panic_extra_audio_outputs();
                }
            })));
            let w_q_pclear = weak.clone();
            queue.set_on_panic_cleared(Some(Arc::new(move || {
                if let Some(s) = Session::from_weak(&w_q_pclear) {
                    s.reset_panic_extra_audio_outputs();
                }
            })));
            let w_q_mic = weak.clone();
            queue.set_mic_gate_func(Some(Arc::new(move || {
                Session::from_weak(&w_q_mic).is_some_and(|s| s.is_mic_gate_pausing())
            })));
            let w_q_out = weak.clone();
            queue.set_on_item_outcome(Some(Arc::new(
                move |item: &QueueItem, spoken: bool, outcome: &str, detail: &str| {
                    let Some(s) = Session::from_weak(&w_q_out) else {
                        return;
                    };
                    if spoken {
                        if let Some(ref ev) = item.event {
                            s.inner.router.touch_speaker(Some(ev));
                        }
                    } else {
                        s.inner.router.reset_speaker();
                        if outcome == "error_tts" {
                            tracing::warn!(
                                id = %item.id,
                                voice = %item.voice_id,
                                output = %item.output_id,
                                detail = %detail,
                                "TTS queue synthesis/playback error"
                            );
                        }
                    }
                    if item.id.is_empty() {
                        return;
                    }
                    if let Some(elog) = s.event_logger() {
                        let _ = elog.update_outcome(
                            &item.id,
                            &OutcomeUpdate {
                                spoken,
                                outcome: EventOutcome::from_str_lossy(outcome),
                                outcome_detail: detail.to_string(),
                                speed: item.speed,
                                updated_at: Some(Utc::now()),
                            },
                        );
                    }
                },
            )));

            let w_q_start = weak.clone();
            queue.add_on_item_started(Arc::new(move |item: &QueueItem| {
                let Some(s) = Session::from_weak(&w_q_start) else {
                    return;
                };
                let (user, plat) = item
                    .event
                    .as_ref()
                    .map(|e| (e.user_name.clone(), e.platform.clone()))
                    .unwrap_or_default();
                if let Some(ws) = s.ws_server() {
                    ws.broadcast_speech_event(SpeechEvent {
                        id: item.id.clone(),
                        text: item.text.clone(),
                        voice_id: item.voice_id.clone(),
                        username: user.clone(),
                        platform: plat.clone(),
                        finished: false,
                    });
                    ws.broadcast_state();
                }
                if let Some(pm) = s.plugin_manager() {
                    pm.dispatch_tts_lifecycle(TtsSpeechLifecycleEvent {
                        id: item.id.clone(),
                        text: item.text.clone(),
                        voice_id: item.voice_id.clone(),
                        username: user,
                        platform: plat,
                        finished: false,
                    });
                }
            }));

            let w_q_fin = weak.clone();
            queue.add_on_item_finished(Arc::new(move |item: &QueueItem| {
                let Some(s) = Session::from_weak(&w_q_fin) else {
                    return;
                };
                let (user, plat) = item
                    .event
                    .as_ref()
                    .map(|e| (e.user_name.clone(), e.platform.clone()))
                    .unwrap_or_default();
                if let Some(ws) = s.ws_server() {
                    ws.broadcast_speech_event(SpeechEvent {
                        id: item.id.clone(),
                        text: item.text.clone(),
                        voice_id: item.voice_id.clone(),
                        username: user.clone(),
                        platform: plat.clone(),
                        finished: true,
                    });
                    ws.broadcast_state();
                }
                if let Some(pm) = s.plugin_manager() {
                    pm.dispatch_tts_lifecycle(TtsSpeechLifecycleEvent {
                        id: item.id.clone(),
                        text: item.text.clone(),
                        voice_id: item.voice_id.clone(),
                        username: user,
                        platform: plat,
                        finished: true,
                    });
                }
            }));

            let w_q_depth = weak.clone();
            queue.add_on_queue_depth_changed(Arc::new(move |_d: usize| {
                if let Some(s) = Session::from_weak(&w_q_depth) {
                    if let Some(ws) = s.ws_server() {
                        ws.broadcast_state();
                    }
                }
            }));

            let w_q_state = weak.clone();
            queue.add_on_state_changed(Arc::new(move |_p: bool, _pa: bool| {
                if let Some(s) = Session::from_weak(&w_q_state) {
                    if let Some(ws) = s.ws_server() {
                        ws.broadcast_state();
                    }
                }
            }));

            let w_tt_total = weak.clone();
            let w_tt_feed = weak.clone();
            let tiktok_likes = TikTokLikeTracker::new(
                DEFAULT_TIKTOK_LIKE_DEBOUNCE,
                DEFAULT_TIKTOK_LIKE_MAX_HOLD,
                Some(Arc::new(move |ch: &str, total: i32| {
                    if let Some(s) = Session::from_weak(&w_tt_total) {
                        if let Some(ws) = s.ws_server() {
                            ws.broadcast_overlay_tiktok_likes(ch, total);
                        }
                    }
                })),
                Some(Arc::new(move |entry: Entry| {
                    if let Some(s) = Session::from_weak(&w_tt_feed) {
                        s.broadcast_ephemeral_overlay_entry(&entry);
                    }
                })),
            );

            let w_room_likes = weak.clone();
            tiktok_connector.set_on_room_likes(Some(Arc::new(move |ch: String, total: i32| {
                if let Some(s) = Session::from_weak(&w_room_likes) {
                    s.inner.tiktok_likes.seed_room_likes(&ch, total);
                }
            })));
            let w_tt_out = weak.clone();
            tiktok_connector.set_outbound_chat_sender(Some(Arc::new(move |text: String| {
                let w = w_tt_out.clone();
                Box::pin(async move {
                    let s = Session::from_weak(&w).ok_or_else(|| {
                        tc_platform_tiktok::TikTokError::Other("session closed".into())
                    })?;
                    s.send_tiktok_chat_via_tikfinity(&text)
                        .map_err(tc_platform_tiktok::TikTokError::Other)
                })
            })));

            let w_mic_act = weak.clone();
            mic_monitor.set_on_active_change(move |active: bool| {
                if let Some(s) = Session::from_weak(&w_mic_act) {
                    s.handle_mic_gate_active_change(active);
                }
            });
            let w_mic_lvl = weak.clone();
            mic_monitor.set_on_level_update(move |db: f32, active: bool| {
                if let Some(s) = Session::from_weak(&w_mic_lvl) {
                    s.handle_mic_gate_level_update(db, active);
                }
            });
            let w_mic_pcm = weak.clone();
            mic_monitor.set_on_samples(move |samples: &[f32]| {
                if let Some(s) = Session::from_weak(&w_mic_pcm) {
                    s.handle_captured_mic_samples(samples);
                }
            });

            let speaking_active = cfg_val.tts.enabled && init_mode == TTS_MODE_ALWAYS_ON;

            let _ = (&plugin_base_dir, &plugin_kv_path, &bot_db_path);

            SessionInner {
                state: RwLock::new(SessionRuntimeState {
                    running: false,
                    cfg: Arc::clone(&cfg_arc),
                    player: None,
                    duckable_player: None,
                    engine: None,
                    failover_tts_engine: None,
                    event_log: None,
                    translator: tr_svc,
                    on_twitch_status: None,
                    on_youtube_status: None,
                    on_tiktok_status: None,
                    on_kick_status: None,
                    on_event_dispatched: None,
                    on_tts_mode_state: None,
                    on_volume_changed: None,
                    on_overlay_layout_changed: None,
                    on_obs_status: None,
                    extra_obs_status: Vec::new(),
                    on_mic_level: None,
                    mic_device_switcher: None,
                    active_mic_device_id: cfg_val.audio.mic_device_id.clone(),
                    idle_provider: Arc::new(system_idle_duration),
                    user_idle: false,
                    last_output_mode: init_mode,
                    last_speak_active: speaking_active,
                    idle_stop_tx: None,
                    idle_task: None,
                    last_alert_at: None,
                }),
                config_update_mu: Mutex::new(()),
                closed: AtomicBool::new(false),
                panic_gen: AtomicU64::new(0),
                event_seq: AtomicU64::new(0),
                started_at: Utc::now(),
                secrets: secrets_store,
                config_store: cfg_store,
                bot_cache_path,
                bot_data_dir: bot_data_dir.clone(),
                alert_cache: Arc::new(AlertSoundCache::new()),
                sanitizer,
                copypasta: Arc::new(CopypastaFilter::new()),
                router,
                bots: matcher,
                mic_monitor,
                queue,
                twitch_connector,
                twitch_oauth,
                twitch_bot_oauth,
                youtube_connector,
                youtube_oauth,
                tiktok_connector,
                tiktok_likes,
                kick_connector,
                kick_oauth,
                ws_server: RwLock::new(None),
                plugin_mgr: RwLock::new(None),
                plugin_llm_sem: Arc::new(tokio::sync::Semaphore::new(1)),
                bot_engine: RwLock::new(None),
                sb_server: RwLock::new(None),
                sb_bridge: RwLock::new(None),
                sb_instance_id,
                sb_bridge_state: Mutex::new(SBBridgeState {
                    on_status: None,
                    last_key: String::new(),
                }),
                obs_connected: AtomicBool::new(false),
                extra_outputs: Mutex::new(ExtraOutputsState {
                    players: HashMap::new(),
                    factory: None,
                }),
                stream_mu: Mutex::new(StreamState {
                    live_platforms: HashMap::new(),
                    active_session_id: 0,
                    live_run_id: 0,
                }),
                bot_transition_mu: Mutex::new(()),
                pending_bot_state: Mutex::new(PendingBotState {
                    pending_bot_op: PendingBotTransitionKind::None,
                    pending_bot_reset_sid: 0,
                    pending_bot_reset_started_at: None,
                    pending_bot_reset_ident: String::new(),
                    pending_ident_tokens: String::new(),
                    pending_ident_sid: 0,
                    pending_ident_base_ident: String::new(),
                }),
                last_bot_stream_touch_unix: AtomicI64::new(0),
                last_bot_stream_attempt_unix: AtomicI64::new(0),
                live_bot_bound: AtomicBool::new(false),
                pending_bot_reset: AtomicBool::new(false),
                pending_bot_op_atomic: AtomicU8::new(0),
                pending_ident_dirty: AtomicBool::new(false),
                last_bot_retry_attempt_unix: AtomicI64::new(0),
                held_mu: Mutex::new(HeldState {
                    held_messages: Vec::new(),
                    held_resolving: std::collections::HashSet::new(),
                    held_listeners: HashMap::new(),
                }),
                held_sub_seq: AtomicU64::new(0),
                ephemeral_overlay_mu: Mutex::new(HashMap::new()),
                ephemeral_overlay_seq: AtomicU64::new(0),
                stt_mu: Mutex::new(SttState {
                    model_dir: String::new(),
                    engine: None,
                    engine_key: String::new(),
                    engine_factory: None,
                    segmenter: None,
                    seg_key: String::new(),
                    seg_factory: None,
                    utt_tx: None,
                    refine_tx: None,
                    partial_tx: None,
                    utt_depth: Arc::new(AtomicU64::new(0)),
                    stop_tx: None,
                    worker_handles: Vec::new(),
                    log_coalescer: None,
                    now_func: None,
                    latest_subtitle: None,
                    on_voice_subtitle: None,
                    on_stt_status: None,
                    extra_stt_status: Vec::new(),
                    on_subtitles_pause_state: Vec::new(),
                    on_mic_mute_state: Vec::new(),
                    recent_voice_transcripts: Vec::new(),
                    on_voice_transcripts: Vec::new(),
                    recent_speech_text: String::new(),
                    recent_speech_at: None,
                }),
                stt_sync_mu: Mutex::new(()),
                stt_speaking: AtomicBool::new(false),
                stt_overlay_speaking: AtomicBool::new(false),
                stt_transcribing: AtomicBool::new(false),
                stt_last_decode_ms: AtomicI64::new(0),
                stt_seq: AtomicU64::new(0),
                stt_utt_gen: AtomicU64::new(0),
                obs_mute_sync_gen: AtomicU64::new(0),
                obs_mute_sync_mu: Mutex::new(String::new()),
                mic_muted: AtomicBool::new(false),
                obs_mic_muted: AtomicBool::new(false),
                mic_manual_override: AtomicBool::new(false),
                bot_subtitles_paused: AtomicBool::new(false),
                stt_chatters_mu: Mutex::new(Vec::new()),
                notify_handler: RwLock::new(None),
                prompt_handler: RwLock::new(None),
                remote_mu: RwLock::new(RemoteState {
                    client: None,
                    sub_id: None,
                    last_token: String::new(),
                    on_status: HashMap::new(),
                }),
                remote_sub_seq: AtomicU64::new(0),
                rt_handle,
                owned_rt: Mutex::new(owned_rt),
            }
        });

        let session = Self { inner };

        // Wire WebSocket server, Streamer.bot compat, Bot engine, and Plugin host.
        let ctrl: Arc<dyn tc_ws::Controller> = Arc::new(
            crate::session_ws::SessionWsController::new(session.downgrade()),
        );
        let ws_srv = WsServer::new(ctrl);
        let (init_ctrl_on, init_tts_overlay_on, init_chat_overlay_on, _) =
            cfg_val.effective_websocket_features();
        ws_srv.set_features(init_ctrl_on, init_tts_overlay_on, init_chat_overlay_on);
        ws_srv.set_overlay_mode(&cfg_val.websocket.overlay_mode);
        ws_srv.set_subtitles_overlay_enabled(cfg_val.effective_subtitles_overlay_enabled());
        ws_srv.set_overlay_designer_enabled(cfg_val.websocket.overlay_designer_enabled);
        *session.inner.ws_server.write() = Some(ws_srv.clone());

        session.init_streamerbot_compat();
        if let Some(sb_srv) = session.streamerbot_server() {
            ws_srv.set_streamerbot_handler(Some(sb_srv.router()));
        }

        if let Ok(bot_store) = BotStore::open(&bot_db_path) {
            let w_bot_sb = session.downgrade();
            bot_store.set_on_global_var_change(Arc::new(move |ch: GlobalVarChange| {
                let Some(s) = Session::from_weak(&w_bot_sb) else {
                    return;
                };
                if let Some(sb) = s.streamerbot_server() {
                    if sb.is_active() {
                        let old_val = if ch.has_old {
                            crate::streamerbot_compat::parse_typed_bot_var_value(
                                &ch.old_kind,
                                &ch.old_value,
                            )
                        } else {
                            serde_json::Value::Null
                        };
                        let new_val = if !ch.deleted {
                            crate::streamerbot_compat::parse_typed_bot_var_value(
                                &ch.new_kind,
                                &ch.new_value,
                            )
                        } else {
                            serde_json::Value::Null
                        };
                        sb.broadcast_global_variable_updated(
                            &ch.key,
                            old_val,
                            new_val,
                            !ch.ephemeral,
                        );
                    }
                }
            }));

            let bridge = session.build_bot_host_bridge();
            let _rt_guard = session.inner.rt_handle.as_ref().map(|h| h.enter());
            let eng = BotEngine::new(bot_store, bridge);
            *session.inner.bot_engine.write() = Some(eng);
        }

        let mut plugin_work_dirs = std::collections::BTreeMap::new();
        if !bot_data_dir.is_empty() {
            plugin_work_dirs.insert(
                crate::streamerbot_compat::STREAMERBOT_CSHARP_DEFAULT_UUID.to_string(),
                bot_data_dir.clone(),
            );
        }
        let callbacks = session.build_plugin_host_callbacks();
        let pm = PluginManager::new(PluginHostOptions {
            base_dir: plugin_base_dir,
            kv_db_path: plugin_kv_path,
            plugin_work_dirs,
            secrets: Some(Arc::clone(&session.inner.secrets)),
            callbacks,
        });
        let w_pm_sub = session.downgrade();
        pm.subscribe_status_change(Arc::new(move || {
            if let Some(s) = Session::from_weak(&w_pm_sub) {
                let cfg = s.config();
                s.sync_mic_monitor(&cfg);
                s.sync_ws_server(&cfg);
                if let Some(ws) = s.ws_server() {
                    if ws.is_running() {
                        ws.broadcast_overlay_reload();
                    }
                }
            }
        }));
        *session.inner.plugin_mgr.write() = Some(pm);

        for opt in opts {
            opt(&session);
        }

        session
    }

    fn build_bot_host_bridge(&self) -> HostBridge {
        let w = self.downgrade();
        let w_live = w.clone();
        let w_speak = w.clone();
        let w_speak_out = w.clone();
        let w_speak_opt = w.clone();
        let w_play = w.clone();
        let w_play_opt = w.clone();
        let w_chat = w.clone();
        let w_conn = w.clone();
        let w_mod = w.clone();
        let w_red = w.clone();
        let w_pact = w.clone();
        let w_lci = w.clone();
        let w_lbi = w.clone();
        let w_ovb = w.clone();
        let w_set_ov = w.clone();
        let w_is_ov = w.clone();
        let w_rpa = w.clone();
        let w_rsb = w.clone();
        let w_obs_pw = w.clone();
        let w_obs_st = w.clone();
        let w_obs_ev = w.clone();
        let w_cvs = w.clone();
        let w_ivsp = w.clone();
        let w_cmd = w.clone();
        let w_act = w.clone();
        let w_bctl = w.clone();
        let w_notif = w.clone();
        let w_prompt = w.clone();

        HostBridge {
            get_config: Some(Arc::new(move || {
                Session::from_weak(&w)
                    .map(|s| (*s.config_snapshot()).clone())
                    .unwrap_or_default()
            })),
            is_stream_live: Some(Arc::new(move || {
                Session::from_weak(&w_live).is_some_and(|s| s.is_stream_live())
            })),
            speak_tts: Some(Arc::new(
                move |text, voice_id, speed, priority, username| {
                    let s = Session::from_weak(&w_speak)
                        .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                    s.speak_custom(SpeakRequest {
                        text,
                        voice_id,
                        speed,
                        pitch: 0.0,
                        has_pitch: false,
                        priority,
                        username,
                        output_id: String::new(),
                    })
                    .map_err(tc_bot::BotError::Bridge)
                },
            )),
            speak_tts_on_output: Some(Arc::new(
                move |text, voice_id, speed, priority, username, output_id| {
                    let s = Session::from_weak(&w_speak_out)
                        .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                    s.speak_custom(SpeakRequest {
                        text,
                        voice_id,
                        speed,
                        pitch: 0.0,
                        has_pitch: false,
                        priority,
                        username,
                        output_id,
                    })
                    .map_err(tc_bot::BotError::Bridge)
                },
            )),
            speak_tts_with_options: Some(Arc::new(move |req: tc_bot::SpeakTtsRequest| {
                let s = Session::from_weak(&w_speak_opt)
                    .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                s.speak_custom(SpeakRequest {
                    text: req.text,
                    voice_id: req.voice_id,
                    speed: req.speed,
                    pitch: req.pitch,
                    has_pitch: req.has_pitch,
                    priority: req.priority,
                    username: req.username,
                    output_id: req.output_id,
                })
                .map_err(tc_bot::BotError::Bridge)
            })),
            play_sound: Some(Arc::new(move |path| {
                let s = Session::from_weak(&w_play)
                    .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                s.play_sound_file(&path).map_err(tc_bot::BotError::Bridge)
            })),
            play_sound_with_options: Some(Arc::new(move |out_id, preset_id, path, volume| {
                let w_c = w_play_opt.clone();
                Box::pin(async move {
                    let s = Session::from_weak(&w_c)
                        .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                    s.play_sound_with_options(&out_id, &preset_id, &path, volume, false)
                        .await
                        .map(|_| ())
                        .map_err(tc_bot::BotError::Bridge)
                })
            })),
            send_chat: Some(Arc::new(
                move |plat, chan, text, reply_id, as_ann, send_as| {
                    let w_c = w_chat.clone();
                    Box::pin(async move {
                        let s = Session::from_weak(&w_c)
                            .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                        s.send_platform_chat(&plat, &chan, &text, &reply_id, as_ann, &send_as)
                            .await
                            .map_err(tc_bot::BotError::Bridge)
                    })
                },
            )),
            connected_chat_platforms: Some(Arc::new(move || {
                Session::from_weak(&w_conn)
                    .map(|s| s.connected_outbound_chat_platforms())
                    .unwrap_or_default()
            })),
            moderate: Some(Arc::new(
                move |plat, act, uid, uname, msg_id, dur, reason| {
                    let w_c = w_mod.clone();
                    Box::pin(async move {
                        let s = Session::from_weak(&w_c)
                            .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                        s.moderate_platform_user(&plat, &act, &uid, &uname, &msg_id, dur, &reason)
                            .await
                            .map_err(tc_bot::BotError::Bridge)
                    })
                },
            )),
            update_redemption_status: Some(Arc::new(move |plat, rew_id, red_id, status| {
                let w_c = w_red.clone();
                Box::pin(async move {
                    let s = Session::from_weak(&w_c)
                        .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                    s.update_platform_redemption_status(&plat, &rew_id, &red_id, &status)
                        .await
                        .map_err(tc_bot::BotError::Bridge)
                })
            })),
            platform_action: Some(Arc::new(move |req| {
                let w_c = w_pact.clone();
                Box::pin(async move {
                    let s = Session::from_weak(&w_c)
                        .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                    s.execute_platform_action(req)
                        .await
                        .map_err(tc_bot::BotError::Bridge)
                })
            })),
            lookup_channel_info: Some(Arc::new(move |plat, uid, login| {
                let w_c = w_lci.clone();
                Box::pin(async move {
                    let s = Session::from_weak(&w_c)
                        .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                    s.lookup_bot_channel_info(&plat, &uid, &login)
                        .await
                        .map_err(tc_bot::BotError::Bridge)
                })
            })),
            lookup_broadcaster_info: Some(Arc::new(move |plat| {
                Session::from_weak(&w_lbi)
                    .map(|s| s.lookup_bot_broadcaster_info(&plat))
                    .unwrap_or_default()
            })),
            overlay_broadcast: Some(Arc::new(move |uuid, event_name, payload| {
                if let Some(s) = Session::from_weak(&w_ovb) {
                    if let Some(ws) = s.ws_server() {
                        ws.broadcast_plugin_event(&uuid, &event_name, &payload);
                    }
                    s.broadcast_streamerbot_custom_event(&event_name, &payload);
                }
            })),
            set_overlay_object_visible: Some(Arc::new(move |target, mode| {
                let s = Session::from_weak(&w_set_ov)
                    .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                s.set_overlay_object_visible(target, mode)
                    .map_err(tc_bot::BotError::Bridge)
            })),
            is_overlay_object_visible: Some(Arc::new(move |target| {
                let s = Session::from_weak(&w_is_ov)?;
                let (vis, found) = s.is_overlay_object_visible(target);
                found.then_some(vis)
            })),
            run_plugin_action: Some(Arc::new(move |uuid, action_id, args| {
                let w_c = w_rpa.clone();
                Box::pin(async move {
                    let s = Session::from_weak(&w_c)
                        .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                    let pm = s.plugin_manager().ok_or_else(|| {
                        tc_bot::BotError::Bridge("plugin manager unavailable".into())
                    })?;
                    pm.run_plugin_action(
                        &tc_pluginhost::CancelToken::new().with_timeout(Duration::from_secs(10)),
                        &uuid,
                        &action_id,
                        Some(args),
                    )
                    .map_err(|e| tc_bot::BotError::Bridge(e.to_string()))
                })
            })),
            run_streamerbot_action: Some(Arc::new(move |action_id_or_name, args| {
                let w_c = w_rsb.clone();
                Box::pin(async move {
                    let s = Session::from_weak(&w_c)
                        .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                    let bridge = s.streamerbot_bridge().ok_or_else(|| {
                        tc_bot::BotError::Bridge("streamer.bot bridge unavailable".into())
                    })?;
                    bridge
                        .do_action(&action_id_or_name, Some(&args))
                        .await
                        .map_err(|e| tc_bot::BotError::Bridge(e.to_string()))
                })
            })),
            get_obs_password: Some(Arc::new(move || {
                Session::from_weak(&w_obs_pw)
                    .and_then(|s| s.inner.secrets.get(SECRET_OBS_PASSWORD).ok())
                    .unwrap_or_default()
            })),
            on_obs_status: Some(Arc::new(move |st: ObsClientStatus| {
                let Some(s) = Session::from_weak(&w_obs_st) else {
                    return;
                };
                s.handle_obs_status_for_voice_subtitles(&st);
                let connected = st.state == ObsConnState::Connected;
                let prev = s.inner.obs_connected.swap(connected, Ordering::SeqCst);
                if prev != connected {
                    if let Some(sb) = s.streamerbot_server() {
                        sb.broadcast_obs_connection_state(connected, &st.address);
                    }
                }
                let (primary, extras) = {
                    let guard = s.inner.state.read();
                    (guard.on_obs_status.clone(), guard.extra_obs_status.clone())
                };
                if let Some(f) = primary {
                    f(st.clone());
                }
                for f in extras {
                    f(st.clone());
                }
            })),
            on_obs_event: Some(Arc::new(move |ev: ObsEvent| {
                if let Some(s) = Session::from_weak(&w_obs_ev) {
                    s.handle_obs_event_for_voice_subtitles(&ev);
                    if let Some(sb) = s.streamerbot_server() {
                        sb.broadcast_obs_event(&ev.event_type, Some(&ev.data));
                    }
                }
            })),
            control_voice_subtitles: Some(Arc::new(move |op| {
                let s = Session::from_weak(&w_cvs)
                    .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                s.control_voice_subtitles(op)
                    .map_err(tc_bot::BotError::Bridge)
            })),
            is_voice_subtitles_paused: Some(Arc::new(move || {
                Session::from_weak(&w_ivsp).is_some_and(|s| s.is_voice_subtitles_paused())
            })),
            on_command_triggered: Some(Arc::new(move |cmd, ev, raw_input| {
                if let Some(s) = Session::from_weak(&w_cmd) {
                    if let Some(sb) = s.streamerbot_server() {
                        let cmd_name = if cmd.name.trim().is_empty() {
                            cmd.trigger.clone()
                        } else {
                            cmd.name.trim().to_string()
                        };
                        sb.broadcast_command_triggered(
                            &cmd.id,
                            &cmd_name,
                            &cmd.trigger,
                            &ev.platform,
                            &ev.user_id,
                            &ev.user_name,
                            &ev.display_name,
                            &raw_input,
                        );
                    }
                }
            })),
            on_action_lifecycle: Some(Arc::new(move |action_id, action_name, completed| {
                if let Some(s) = Session::from_weak(&w_act) {
                    if let Some(sb) = s.streamerbot_server() {
                        sb.broadcast_action_lifecycle(&action_id, &action_name, completed);
                    }
                }
            })),
            bot_control: Some(Arc::new(move |req| {
                let s = Session::from_weak(&w_bctl)
                    .ok_or_else(|| tc_bot::BotError::Bridge("session closed".into()))?;
                s.handle_bot_control_sub_action(req)
                    .map_err(tc_bot::BotError::Bridge)
            })),
            send_notification: Some(Arc::new(move |title, body| {
                if let Some(s) = Session::from_weak(&w_notif) {
                    s.send_os_notification(&title, &body);
                }
            })),
            prompt_input: Some(Arc::new(move |title, prompt, default_val| {
                let w_c = w_prompt.clone();
                Box::pin(async move {
                    let s = Session::from_weak(&w_c)?;
                    let (val, ok) = s.prompt_input(&title, &prompt, &default_val);
                    ok.then_some(val)
                })
            })),
            bot_data_dir: self.inner.bot_data_dir.clone(),
            log: Some(Arc::new(|msg: String| {
                tracing::info!("{msg}");
            })),
        }
    }

    fn build_plugin_host_callbacks(&self) -> HostCallbacks {
        let w_speak = self.downgrade();
        let w_ovb = self.downgrade();
        let w_cfg = self.downgrade();
        let w_upd = self.downgrade();
        let w_chat = self.downgrade();
        let w_mod = self.downgrade();
        let w_gv = self.downgrade();
        let w_sv = self.downgrade();
        let w_et = self.downgrade();
        let w_rba = self.downgrade();
        let w_obs = self.downgrade();
        let w_ps = self.downgrade();
        let w_grp = self.downgrade();
        let w_lv = self.downgrade();
        let w_pa = self.downgrade();
        let w_bc = self.downgrade();
        let w_qel = self.downgrade();
        let w_ls = self.downgrade();
        let w_cfc = self.downgrade();
        let w_llm = self.downgrade();
        let w_thm = self.downgrade();

        HostCallbacks {
            app_version: "v0.5.0-beta2".to_string(),
            on_speak: Some(Arc::new(move |req: PluginSpeakRequest| {
                let s = Session::from_weak(&w_speak).ok_or_else(|| "session closed".to_string())?;
                s.speak_custom(SpeakRequest {
                    text: req.text,
                    voice_id: req.voice_id,
                    speed: req.speed,
                    pitch: 0.0,
                    has_pitch: false,
                    priority: req.priority,
                    username: req.username,
                    output_id: String::new(),
                })
            })),
            on_overlay_broadcast: Some(Arc::new(move |uuid, event_name, json_payload| {
                if let Some(s) = Session::from_weak(&w_ovb) {
                    if let Some(ws) = s.ws_server() {
                        ws.broadcast_plugin_event(uuid, event_name, json_payload);
                    }
                }
            })),
            on_status_change: None,
            get_config: Some(Arc::new(move || {
                Session::from_weak(&w_cfg)
                    .map(|s| s.config())
                    .unwrap_or_default()
            })),
            update_config: Some(Arc::new(move |mutator| {
                let s = Session::from_weak(&w_upd).ok_or_else(|| "session closed".to_string())?;
                s.update_config(|c| mutator(c))
            })),
            on_send_chat: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_chat).ok_or_else(|| "session closed".to_string())?;
                let req_c = req.clone();
                let handle = s.inner.rt_handle.clone();
                run_sync(handle.as_ref(), async move {
                    s.send_platform_chat(
                        &req_c.platform,
                        &req_c.channel,
                        &req_c.text,
                        &req_c.reply_to_message_id,
                        req_c.as_announcement,
                        &req_c.send_as,
                    )
                    .await
                })
            })),
            on_moderate: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_mod).ok_or_else(|| "session closed".to_string())?;
                let req_c = req.clone();
                let handle = s.inner.rt_handle.clone();
                run_sync(handle.as_ref(), async move {
                    s.moderate_platform_user(
                        &req_c.platform,
                        &req_c.action,
                        &req_c.user_id,
                        &req_c.user_name,
                        &req_c.message_id,
                        req_c.duration_seconds,
                        &req_c.reason,
                    )
                    .await
                })
            })),
            on_get_var: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_gv).ok_or_else(|| "session closed".to_string())?;
                s.get_bot_var_proto(req)
            })),
            on_set_var: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_sv).ok_or_else(|| "session closed".to_string())?;
                s.set_bot_var_proto(req)
            })),
            on_emit_trigger: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_et).ok_or_else(|| "session closed".to_string())?;
                let bot = s
                    .bot_engine()
                    .ok_or_else(|| "bot engine unavailable".to_string())?;
                let mut args = HashMap::new();
                if let Some(ref a) = req.args {
                    for (k, v) in &a.args {
                        args.insert(
                            k.clone(),
                            crate::session_plugins::bot_action_value_to_string(Some(v)),
                        );
                    }
                }
                bot.on_plugin_trigger(&req.trigger_id, args);
                Ok(())
            })),
            on_run_bot_action: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_rba).ok_or_else(|| "session closed".to_string())?;
                let bot = s
                    .bot_engine()
                    .ok_or_else(|| "bot engine unavailable".to_string())?;
                let mut args = HashMap::new();
                if let Some(ref a) = req.args {
                    for (k, v) in &a.args {
                        args.insert(
                            k.clone(),
                            crate::session_plugins::bot_action_value_to_string(Some(v)),
                        );
                    }
                }
                bot.run_action_async(&req.action_id_or_name, Some(args), req.run_immediately)
                    .map_err(|e| e.to_string())
            })),
            on_obs: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_obs).ok_or_else(|| "session closed".to_string())?;
                let req_c = req.clone();
                let handle = s.inner.rt_handle.clone();
                run_sync(
                    handle.as_ref(),
                    async move { s.handle_plugin_obs(&req_c).await },
                )
            })),
            on_play_sound: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_ps).ok_or_else(|| "session closed".to_string())?;
                let req_c = req.clone();
                let handle = s.inner.rt_handle.clone();
                run_sync(handle.as_ref(), async move {
                    s.handle_plugin_play_sound(&req_c).await
                })
            })),
            on_group: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_grp).ok_or_else(|| "session closed".to_string())?;
                s.handle_plugin_group(req)
            })),
            on_list_vars: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_lv).ok_or_else(|| "session closed".to_string())?;
                s.handle_plugin_list_vars(req)
            })),
            on_platform_action: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_pa).ok_or_else(|| "session closed".to_string())?;
                let req_c = req.clone();
                let handle = s.inner.rt_handle.clone();
                run_sync(handle.as_ref(), async move {
                    s.handle_plugin_platform_action(&req_c).await
                })
            })),
            on_bot_control: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_bc).ok_or_else(|| "session closed".to_string())?;
                s.handle_plugin_bot_control(req)
            })),
            on_query_event_logs: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_qel).ok_or_else(|| "session closed".to_string())?;
                s.handle_plugin_query_event_logs(req)
            })),
            on_list_sessions: Some(Arc::new(move |_tok, _uuid, req| {
                let s = Session::from_weak(&w_ls).ok_or_else(|| "session closed".to_string())?;
                s.handle_plugin_list_sessions(req)
            })),
            on_get_chat_filter_config: Some(Arc::new(move |_tok, _uuid| {
                let s = Session::from_weak(&w_cfc).ok_or_else(|| "session closed".to_string())?;
                s.handle_plugin_get_chat_filter_config()
            })),
            on_llm_chat: Some(Arc::new(move |tok, _uuid, req| {
                let s = Session::from_weak(&w_llm).ok_or_else(|| "session closed".to_string())?;
                let req_c = req.clone();
                let tok_c = tok.clone();
                let handle = s.inner.rt_handle.clone();
                run_sync(handle.as_ref(), async move {
                    if tok_c.is_cancelled() {
                        return Err("cancelled".to_string());
                    }
                    s.handle_plugin_llm_chat(&req_c).await
                })
            })),
            on_get_overlay_theme: Some(Arc::new(move |_tok, _uuid| {
                let style_json = Session::from_weak(&w_thm)
                    .map(|s| s.config_snapshot().websocket.overlay_style_json.clone())
                    .unwrap_or_default();
                Ok(tc_proto::plugin::v1::GetOverlayThemeResponse {
                    css_vars: tc_ws::resolve_host_theme_vars(&style_json)
                        .into_iter()
                        .collect(),
                })
            })),
        }
    }

    /// Transitions the session to running state and initializes active subsystems.
    pub fn start(&self) -> Result<(), SessionError> {
        let cfg = {
            let mut st = self.inner.state.write();
            if st.running {
                return Err(SessionError::AlreadyStarted);
            }
            st.running = true;
            (*st.cfg).clone()
        };

        self.inner.queue.resume();
        self.start_idle_monitor();
        self.evaluate_idle_state();
        self.sync_voice_subtitles(&cfg);
        self.sync_mic_monitor(&cfg);
        self.migrate_legacy_websocket_auth_token();
        self.sync_ws_server(&cfg);
        if let Some(pm) = self.plugin_manager() {
            let _ = pm.start();
        }
        if let Some(bot) = self.bot_engine() {
            self.reconcile_bot_session_vars();
            let _rt_guard = self.inner.rt_handle.as_ref().map(|h| h.enter());
            bot.start();
        }
        self.sync_streamerbot_compat(&cfg);
        self.sync_obs_mute_sync_force(&cfg, true);
        self.start_oauth_background_refresh();
        self.sync_connectors(&cfg);
        Ok(())
    }

    fn start_oauth_background_refresh(&self) {
        let _rt_guard = self.inner.rt_handle.as_ref().map(|h| h.enter());
        self.inner.twitch_oauth.start_background_refresh();
        self.inner.twitch_bot_oauth.start_background_refresh();
        self.inner.kick_oauth.start_background_refresh();
        self.inner.youtube_oauth.start_background_refresh();
    }

    async fn stop_oauth_background_refresh(&self) {
        self.inner.twitch_oauth.stop_background_refresh().await;
        self.inner.twitch_bot_oauth.stop_background_refresh().await;
        self.inner.kick_oauth.stop_background_refresh().await;
        self.inner.youtube_oauth.stop_background_refresh().await;
    }

    /// Halts all active subsystems and transitions the session to stopped state.
    pub fn stop(&self) -> Result<(), SessionError> {
        {
            let mut st = self.inner.state.write();
            if !st.running {
                return Err(SessionError::NotRunning);
            }
            st.running = false;
        }

        self.stop_idle_monitor();
        let s_oauth = self.clone();
        run_sync(self.inner.rt_handle.as_ref(), async move {
            s_oauth.stop_oauth_background_refresh().await;
        });
        self.inner.mic_monitor.stop();
        self.stop_voice_subtitles();
        self.apply_mic_ducking();
        if let Some(ws) = self.ws_server() {
            let ws_c = ws.clone();
            run_sync(self.inner.rt_handle.as_ref(), async move {
                ws_c.stop().await;
            });
        }
        self.stop_streamerbot_compat();

        self.inner.queue.pause();
        self.inner.twitch_connector.stop();
        let s_plat = self.clone();
        run_sync(self.inner.rt_handle.as_ref(), async move {
            s_plat.inner.youtube_connector.stop().await;
            s_plat.inner.tiktok_connector.stop().await;
            let _ = s_plat.inner.kick_connector.stop().await;
        });
        self.inner.tiktok_likes.reset();
        self.end_active_stream_session();
        Ok(())
    }

    /// Permanently shuts down the session, queue dispatcher, and platform connectors.
    pub fn close(&self) {
        if self
            .inner
            .closed
            .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
            .is_err()
        {
            return;
        }
        {
            let mut st = self.inner.state.write();
            st.running = false;
            st.on_twitch_status = None;
            st.on_youtube_status = None;
            st.on_tiktok_status = None;
            st.on_kick_status = None;
            st.on_tts_mode_state = None;
            st.on_volume_changed = None;
            st.on_mic_level = None;
            st.on_obs_status = None;
            st.extra_obs_status.clear();
        }
        {
            let mut stt = self.inner.stt_mu.lock();
            stt.on_voice_subtitle = None;
            stt.on_stt_status = None;
            stt.extra_stt_status.clear();
            stt.on_subtitles_pause_state.clear();
            stt.on_mic_mute_state.clear();
            stt.on_voice_transcripts.clear();
        }

        self.stop_idle_monitor();
        let s_oauth = self.clone();
        run_sync(self.inner.rt_handle.as_ref(), async move {
            s_oauth.stop_oauth_background_refresh().await;
        });
        self.inner.mic_monitor.stop();
        self.stop_voice_subtitles();
        self.apply_mic_ducking();

        if let Some(ws) = self.ws_server() {
            run_sync(self.inner.rt_handle.as_ref(), async move {
                ws.stop().await;
            });
        }

        self.inner.twitch_connector.stop();
        let s_plat = self.clone();
        run_sync(self.inner.rt_handle.as_ref(), async move {
            s_plat.inner.youtube_connector.stop().await;
            s_plat.inner.tiktok_connector.stop().await;
            let _ = s_plat.inner.kick_connector.stop().await;
        });
        self.inner.tiktok_likes.close();
        self.inner.queue.close();
        self.close_extra_audio_outputs();
        self.end_active_stream_session();

        let elog = self.inner.state.write().event_log.take();
        if let Some(e) = elog {
            let _ = e.close();
        }
        if let Some(bot) = self.bot_engine() {
            run_sync(self.inner.rt_handle.as_ref(), async move {
                let _ = bot.close().await;
            });
        }
        self.close_streamerbot_compat();
        if let Some(pm) = self.plugin_manager() {
            let _ = pm.close();
        }
        self.set_remote_client(None);
    }

    pub fn is_closed(&self) -> bool {
        self.inner.closed.load(Ordering::SeqCst)
    }

    pub fn is_running(&self) -> bool {
        self.inner.state.read().running
    }

    pub fn config(&self) -> Config {
        (*self.inner.state.read().cfg).clone()
    }

    pub fn config_snapshot(&self) -> Arc<Config> {
        Arc::clone(&self.inner.state.read().cfg)
    }

    pub fn chat_scale(&self) -> i32 {
        self.inner.state.read().cfg.logging.chat_scale
    }

    pub fn remote_config(&self) -> tc_config::RemoteConfig {
        self.inner.state.read().cfg.remote.clone()
    }

    pub fn secrets(&self) -> Arc<dyn SecretStore> {
        Arc::clone(&self.inner.secrets)
    }

    pub fn config_store(&self) -> Arc<dyn ConfigStore> {
        Arc::clone(&self.inner.config_store)
    }

    pub fn reload_config(&self, new_cfg: &Config) -> Result<(), String> {
        let cfg_arc = Arc::new(new_cfg.clone());
        let (elog, running) = {
            let mut st = self.inner.state.write();
            st.cfg = Arc::clone(&cfg_arc);
            set_custom_voice_blends(&cfg_arc.tts.custom_blends);
            set_auto_voice_blends(&effective_auto_blends(
                &cfg_arc.tts.effective_enabled_models(),
                &cfg_arc.global_chat_rules.disabled_chatter_voices,
                cfg_arc.global_chat_rules.hash_chatter_voices,
                cfg_arc.global_chat_rules.auto_blend_count,
            ));
            (st.event_log.clone(), st.running)
        };

        if running {
            self.sync_ws_server(&cfg_arc);
            self.sync_streamerbot_compat(&cfg_arc);
            self.sync_connectors(&cfg_arc);
        }

        if let Some(e) = elog {
            e.set_enabled(cfg_arc.logging.enabled);
            e.set_retention_policy(RetentionPolicy {
                chat_retention_days: cfg_arc.logging.chat_retention_days,
                event_retention_days: cfg_arc.logging.event_retention_days,
                now: None,
            });
        }
        if !cfg_arc.tts.enabled {
            self.inner.router.reset_speaker();
        }
        if !cfg_arc.logging.enabled || !cfg_arc.logging.effective_log_stt() {
            self.seal_stt_log_coalescer(false);
        }
        self.sync_voice_subtitles(&cfg_arc);
        self.sync_mic_monitor(&cfg_arc);
        self.sync_audio_outputs(&cfg_arc);
        self.evaluate_idle_state();
        if let Some(bot) = self.bot_engine() {
            bot.sync_config();
        }
        self.sync_obs_mute_sync(&cfg_arc);
        self.sync_remote_state(&cfg_arc);
        Ok(())
    }

    pub fn update_config<F>(&self, f: F) -> Result<(), String>
    where
        F: FnOnce(&mut Config),
    {
        let _guard = self.inner.config_update_mu.lock();
        let mut cfg = self.config();
        f(&mut cfg);
        self.reload_config(&cfg)
            .map_err(|e| format!("reload config: {e}"))?;
        self.inner
            .config_store
            .save(&cfg)
            .map_err(|e| format!("save config: {e}"))
    }

    pub fn save_window_geometry(
        &self,
        width: i32,
        height: i32,
        maximized: bool,
    ) -> Result<(), String> {
        let (norm_w, norm_h) = tc_config::normalize_window_size(width, height);
        let _guard = self.inner.config_update_mu.lock();
        let cfg_copy = {
            let mut st = self.inner.state.write();
            if st.cfg.window_width == norm_w
                && st.cfg.window_height == norm_h
                && st.cfg.window_maximized == maximized
            {
                return Ok(());
            }
            let mut c = (*st.cfg).clone();
            c.window_width = norm_w;
            c.window_height = norm_h;
            c.window_maximized = maximized;
            let arc = Arc::new(c);
            st.cfg = Arc::clone(&arc);
            arc
        };
        self.inner
            .config_store
            .save(&cfg_copy)
            .map_err(|e| format!("save window geometry: {e}"))
    }

    pub fn save_tray_config(
        &self,
        keep_in_tray: bool,
        start_minimized: bool,
    ) -> Result<(), String> {
        let _guard = self.inner.config_update_mu.lock();
        let mut cfg_copy = {
            let st = self.inner.state.read();
            if st.cfg.tray.effective_keep_in_tray_on_close() == keep_in_tray
                && st.cfg.tray.start_minimized_to_tray == start_minimized
            {
                return Ok(());
            }
            (*st.cfg).clone()
        };
        cfg_copy.tray.set_keep_in_tray_on_close(keep_in_tray);
        cfg_copy.tray.start_minimized_to_tray = start_minimized;
        self.inner
            .config_store
            .save(&cfg_copy)
            .map_err(|e| format!("save tray config: {e}"))?;
        let mut st = self.inner.state.write();
        let mut updated = (*st.cfg).clone();
        updated.tray.set_keep_in_tray_on_close(keep_in_tray);
        updated.tray.start_minimized_to_tray = start_minimized;
        st.cfg = Arc::new(updated);
        Ok(())
    }

    pub(crate) fn sync_connectors(&self, cfg: &Config) {
        let tw_on = cfg
            .platforms
            .get("twitch")
            .map(|p| (p.enabled, p.account_name.clone()))
            .unwrap_or((false, String::new()));
        if tw_on.0 && !tw_on.1.is_empty() {
            let _ = self.inner.twitch_connector.start(&tw_on.1);
        } else {
            self.inner.twitch_connector.stop();
        }

        let yt_on = cfg
            .platforms
            .get("youtube")
            .map(|p| (p.enabled, p.account_name.clone()))
            .unwrap_or((false, String::new()));
        let tt_on = cfg
            .platforms
            .get("tiktok")
            .map(|p| (p.enabled, p.account_name.clone()))
            .unwrap_or((false, String::new()));
        let kk_on = cfg
            .platforms
            .get("kick")
            .map(|p| (p.enabled, p.account_name.clone()))
            .unwrap_or((false, String::new()));

        let s = self.clone();
        run_sync(self.inner.rt_handle.as_ref(), async move {
            if yt_on.0 {
                if s.inner.youtube_connector.start(&yt_on.1).is_err() {
                    s.inner.youtube_connector.stop().await;
                }
            } else {
                s.inner.youtube_connector.stop().await;
            }
            if tt_on.0 && !tt_on.1.is_empty() {
                let _ = s.inner.tiktok_connector.start(&tt_on.1);
            } else {
                s.inner.tiktok_connector.stop().await;
            }
            if kk_on.0 && !kk_on.1.is_empty() {
                let _ = s.inner.kick_connector.start(&kk_on.1).await;
            } else {
                let _ = s.inner.kick_connector.stop().await;
            }
        });
    }

    // Accessors
    pub fn bot_engine(&self) -> Option<BotEngine> {
        self.inner.bot_engine.read().clone()
    }

    pub fn obs_client(&self) -> Option<ObsClient> {
        self.bot_engine().map(|e| e.obs_client().clone())
    }

    pub fn set_on_obs_status(&self, f: Option<OBSStatusFn>) {
        self.inner.state.write().on_obs_status = f;
    }

    pub fn add_on_obs_status(&self, f: OBSStatusFn) {
        self.inner.state.write().extra_obs_status.push(f);
    }

    pub fn plugin_manager(&self) -> Option<Arc<PluginManager>> {
        self.inner.plugin_mgr.read().clone()
    }

    pub fn set_plugin_manager(&self, mgr: Option<Arc<PluginManager>>) {
        *self.inner.plugin_mgr.write() = mgr;
    }

    pub fn get_plugin_overlay_asset(
        &self,
        plugin_uuid: &str,
        asset_path: &str,
    ) -> Result<(String, Vec<u8>, bool), String> {
        let mgr = self
            .plugin_manager()
            .ok_or_else(|| "plugin manager unavailable".to_string())?;
        mgr.get_overlay_asset(
            &tc_pluginhost::CancelToken::new().with_timeout(Duration::from_secs(5)),
            plugin_uuid,
            asset_path,
        )
        .map_err(|e| e.to_string())
    }

    pub fn twitch_connector(&self) -> TwitchConnector {
        self.inner.twitch_connector.clone()
    }

    pub fn youtube_connector(&self) -> YouTubeConnector {
        self.inner.youtube_connector.clone()
    }

    pub fn tiktok_connector(&self) -> TikTokConnector {
        self.inner.tiktok_connector.clone()
    }

    pub fn kick_connector(&self) -> KickConnector {
        self.inner.kick_connector.clone()
    }

    pub fn twitch_oauth(&self) -> TwitchOAuth {
        self.inner.twitch_oauth.clone()
    }

    pub fn twitch_bot_oauth(&self) -> TwitchOAuth {
        self.inner.twitch_bot_oauth.clone()
    }

    pub fn youtube_oauth(&self) -> YouTubeOAuth {
        self.inner.youtube_oauth.clone()
    }

    pub fn kick_oauth(&self) -> KickOAuth {
        self.inner.kick_oauth.clone()
    }

    pub fn translator(&self) -> Arc<TranslateService> {
        Arc::clone(&self.inner.state.read().translator)
    }

    pub fn set_translator(&self, tr: Arc<TranslateService>) {
        self.inner.state.write().translator = tr;
    }

    pub fn player(&self) -> Option<PlayerHandle> {
        self.inner.state.read().player.clone()
    }

    pub fn set_player(&self, p: Option<PlayerHandle>) {
        {
            let mut st = self.inner.state.write();
            st.player = p.clone();
            if let Some(ref handle) = p {
                handle.as_player().set_volume(st.cfg.audio.volume);
            }
        }
        self.inner.queue.set_player(p);
        self.apply_mic_ducking();
    }

    pub fn set_duckable_player(&self, p: Option<Arc<dyn tc_audio::DuckablePlayer>>) {
        self.inner.state.write().duckable_player = p;
        self.apply_mic_ducking();
    }

    pub fn set_failover_tts_engine(&self, e: Option<Arc<tc_tts::FailoverEngine>>) {
        self.inner.state.write().failover_tts_engine = e;
    }

    pub fn failover_tts_engine(&self) -> Option<Arc<tc_tts::FailoverEngine>> {
        self.inner.state.read().failover_tts_engine.clone()
    }

    pub fn engine(&self) -> Option<EngineHandle> {
        self.inner.state.read().engine.clone()
    }

    pub fn set_engine(&self, e: Option<EngineHandle>) {
        self.inner.state.write().engine = e.clone();
        self.inner.queue.set_engine(e);
    }

    pub fn queue(&self) -> Arc<Queue> {
        Arc::clone(&self.inner.queue)
    }

    pub fn router(&self) -> Arc<Router> {
        Arc::clone(&self.inner.router)
    }

    pub fn sanitizer(&self) -> Arc<Sanitizer> {
        Arc::clone(&self.inner.sanitizer)
    }

    pub fn bots(&self) -> Option<Arc<BotMatcher>> {
        self.inner.bots.clone()
    }

    pub fn mic_monitor(&self) -> Arc<CaptureMonitor> {
        Arc::clone(&self.inner.mic_monitor)
    }

    pub fn set_on_mic_level(&self, f: Option<MicLevelFn>) {
        self.inner.state.write().on_mic_level = f;
    }

    pub fn is_mic_gate_pausing(&self) -> bool {
        let cfg = self.config_snapshot();
        normalize_mic_gate_mode(&cfg.audio.mic_gate_mode) == MIC_GATE_MODE_PAUSE
            && self.inner.mic_monitor.is_active()
    }

    pub fn set_mic_device_switcher(&self, f: Option<MicDeviceSwitcherFn>) {
        self.inner.state.write().mic_device_switcher = f;
    }

    pub fn sync_mic_monitor(&self, cfg: &Config) {
        let thresh = if cfg.audio.mic_threshold_db == 0.0 {
            DEFAULT_MIC_THRESHOLD_DB
        } else {
            cfg.audio.mic_threshold_db
        };
        let rel_ms = if cfg.audio.mic_release_ms <= 0 {
            DEFAULT_MIC_RELEASE_MS
        } else {
            cfg.audio.mic_release_ms
        };
        self.inner
            .mic_monitor
            .set_parameters(thresh, Duration::from_millis(rel_ms as u64));

        // Hot-switch the live OS microphone capture stream when the selected device changes.
        let switch_req = {
            let mut st = self.inner.state.write();
            if st.active_mic_device_id != cfg.audio.mic_device_id {
                st.active_mic_device_id = cfg.audio.mic_device_id.clone();
                st.mic_device_switcher.clone().map(|f| {
                    (
                        f,
                        cfg.audio.mic_device_id.clone(),
                        cfg.audio.mic_device_name.clone(),
                    )
                })
            } else {
                None
            }
        };
        if let Some((switcher, dev_id, dev_name)) = switch_req {
            if let Err(err) = switcher(&dev_id, &dev_name) {
                tracing::warn!(device_id = %dev_id, device_name = %dev_name, err = %err, "failed to switch microphone device live");
            }
        }

        let plugin_wants_mic = self
            .plugin_manager()
            .is_some_and(|pm| pm.has_running_mic_activity_subscribers());
        let gate_on = normalize_mic_gate_mode(&cfg.audio.mic_gate_mode) != MIC_GATE_MODE_OFF;
        let should_run = self.is_running()
            && (gate_on || cfg.effective_voice_detection_enabled() || plugin_wants_mic);
        if should_run {
            let _ = self.inner.mic_monitor.start(&cfg.audio.mic_device_id);
        } else {
            self.inner.mic_monitor.stop();
        }
        self.apply_mic_ducking();
    }

    pub(crate) fn apply_mic_ducking(&self) {
        let cfg = self.config_snapshot();
        let active = self.inner.mic_monitor.is_active();
        let factor =
            if active && normalize_mic_gate_mode(&cfg.audio.mic_gate_mode) == MIC_GATE_MODE_DUCK {
                cfg.audio.mic_duck_level.clamp(0.0, 1.0)
            } else {
                1.0
            };
        let dp = self.inner.state.read().duckable_player.clone();
        if let Some(d) = dp {
            d.set_duck_multiplier(factor);
        }
    }

    pub(crate) fn handle_mic_gate_active_change(&self, active: bool) {
        self.apply_mic_ducking();
        self.inner.queue.notify_mic_gate_changed();
        if let Some(pm) = self.plugin_manager() {
            pm.dispatch_mic_activity(tc_proto::plugin::v1::MicActivityEvent {
                active,
                level_db: self.inner.mic_monitor.current_level_db(),
                timestamp_unix_ms: Utc::now().timestamp_millis(),
            });
        }
    }

    fn handle_mic_gate_level_update(&self, level_db: f32, active: bool) {
        let cb = self.inner.state.read().on_mic_level.clone();
        if let Some(f) = cb {
            f(level_db, active);
        }
    }

    pub fn set_on_twitch_status(&self, f: Option<TwitchStatusFn>) {
        self.inner.state.write().on_twitch_status = f;
    }

    pub fn set_on_youtube_status(&self, f: Option<YouTubeStatusFn>) {
        self.inner.state.write().on_youtube_status = f;
    }

    pub fn set_on_tiktok_status(&self, f: Option<TikTokStatusFn>) {
        self.inner.state.write().on_tiktok_status = f;
    }

    pub fn set_on_kick_status(&self, f: Option<KickStatusFn>) {
        self.inner.state.write().on_kick_status = f;
    }

    pub fn set_on_event_dispatched(&self, f: Option<EventDispatchedFn>) {
        self.inner.state.write().on_event_dispatched = f;
    }

    // Translation helpers
    pub(crate) fn translation_provider_secret_key(provider: &str) -> String {
        format!(
            "translation_api_key_{}",
            tc_config::normalize_translation_provider(provider)
        )
    }

    pub fn translation_provider_api_key(&self, provider: &str) -> String {
        let norm = tc_config::normalize_translation_provider(provider);
        if let Ok(v) = self
            .inner
            .secrets
            .get(&Self::translation_provider_secret_key(norm))
        {
            if !v.trim().is_empty() {
                return v.trim().to_string();
            }
        }
        let cfg = self.config_snapshot();
        if tc_config::normalize_translation_provider(&cfg.translation.provider) == norm {
            if let Ok(v) = self.inner.secrets.get(TRANSLATION_API_KEY_SECRET_KEY) {
                if !v.trim().is_empty() {
                    return v.trim().to_string();
                }
            }
        }
        String::new()
    }

    pub fn set_translation_provider_api_key(
        &self,
        provider: &str,
        key: &str,
    ) -> Result<(), String> {
        let norm = tc_config::normalize_translation_provider(provider);
        let secret_key = Self::translation_provider_secret_key(norm);
        let trimmed = key.trim();
        if trimmed.is_empty() {
            let _ = self.inner.secrets.delete(&secret_key);
            return Ok(());
        }
        self.inner
            .secrets
            .set(&secret_key, trimmed)
            .map_err(|e| e.to_string())
    }

    pub fn translation_api_key(&self) -> String {
        let p = self.config_snapshot().translation.provider.clone();
        self.translation_provider_api_key(&p)
    }

    pub fn set_translation_api_key(&self, key: &str) -> Result<(), String> {
        let p = self.config_snapshot().translation.provider.clone();
        self.set_translation_provider_api_key(&p, key)
    }

    pub(crate) fn build_translation_chain(&self, cfg: &Config) -> Vec<TranslateOptions> {
        let mut chain = Vec::new();
        let rem_cli = self.remote_client();
        if cfg.effective_remote_translate_enabled() {
            let endpoint_url = rem_cli
                .as_ref()
                .map(|c| c.endpoint().to_string())
                .filter(|s| !s.is_empty())
                .unwrap_or_else(|| cfg.remote.endpoint_url.trim().to_string());
            if !endpoint_url.is_empty() {
                chain.push(TranslateOptions {
                    provider: tc_translate::PROVIDER_REMOTE.to_string(),
                    target_lang: cfg.translation.target_lang.clone(),
                    endpoint_url,
                    api_key: self.remote_auth_token(),
                    ignore_phrases: cfg.translation.ignore_phrases.clone(),
                    ..Default::default()
                });
                if !cfg.remote.fallback_to_local {
                    return chain;
                }
            }
        }

        for entry in &cfg.translation.providers {
            if !entry.enabled {
                continue;
            }
            let norm = tc_config::normalize_translation_provider(&entry.provider);
            if norm == tc_config::TRANSLATION_PROVIDER_REMOTE {
                continue;
            }
            chain.push(TranslateOptions {
                provider: norm.to_string(),
                target_lang: cfg.translation.target_lang.clone(),
                contact_email: entry.contact_email.clone(),
                endpoint_url: entry.endpoint_url.clone(),
                model: entry.model.clone(),
                api_key: self.translation_provider_api_key(norm),
                ignore_phrases: cfg.translation.ignore_phrases.clone(),
                ..Default::default()
            });
        }

        if chain.is_empty() && cfg.translation.providers.is_empty() {
            let norm = tc_config::normalize_translation_provider(&cfg.translation.provider);
            chain.push(TranslateOptions {
                provider: norm.to_string(),
                target_lang: cfg.translation.target_lang.clone(),
                contact_email: cfg.translation.contact_email.clone(),
                endpoint_url: cfg.translation.endpoint_url.clone(),
                model: cfg.translation.model.clone(),
                api_key: self.translation_provider_api_key(norm),
                ignore_phrases: cfg.translation.ignore_phrases.clone(),
                ..Default::default()
            });
        }
        chain
    }

    pub async fn test_translation(
        &self,
        sample_text: &str,
    ) -> Result<(TranslationResult, Duration), String> {
        self.test_translation_for_provider("", sample_text).await
    }

    pub async fn test_translation_for_provider(
        &self,
        provider: &str,
        sample_text: &str,
    ) -> Result<(TranslationResult, Duration), String> {
        let cfg = self.config();
        let tr = self.translator();
        let start = Instant::now();
        let res = if provider.trim().is_empty() {
            let chain = self.build_translation_chain(&cfg);
            tr.translate_chain(
                sample_text,
                &cfg.translation.target_lang,
                "auto",
                &cfg.translation.routing_mode,
                &chain,
            )
            .await
        } else {
            let norm = tc_config::normalize_translation_provider(provider);
            let opts = TranslateOptions {
                provider: norm.to_string(),
                target_lang: cfg.translation.target_lang.clone(),
                contact_email: cfg.translation.contact_email.clone(),
                endpoint_url: cfg.translation.endpoint_url.clone(),
                model: cfg.translation.model.clone(),
                api_key: self.translation_provider_api_key(norm),
                bypass_cache: true,
                ..Default::default()
            };
            tr.translate(sample_text, opts).await
        }
        .map_err(|e| e.to_string())?;
        Ok((res, start.elapsed()))
    }

    pub fn translation_cache_stats(&self) -> (usize, usize) {
        self.translator().cache_stats()
    }

    pub fn clear_translation_cache(&self) -> Result<(), String> {
        self.translator().clear_cache();
        Ok(())
    }

    // Event log & stream session lifecycle
    pub fn event_logger(&self) -> Option<Arc<EventLogManager>> {
        self.inner.state.read().event_log.clone()
    }

    pub fn set_event_logger(&self, mgr: Option<Arc<EventLogManager>>) {
        let (prev, cfg, coalescer) = {
            let mut st = self.inner.state.write();
            let prev = std::mem::replace(&mut st.event_log, mgr.clone());
            let c = self.inner.stt_mu.lock().log_coalescer.clone();
            (prev, Arc::clone(&st.cfg), c)
        };

        let changed = match (&prev, &mgr) {
            (Some(a), Some(b)) => !Arc::ptr_eq(a, b),
            (None, None) => false,
            _ => true,
        };
        if let Some(p) = prev {
            if changed {
                p.set_replace_guard(None);
            }
        }
        if let Some(c) = coalescer {
            if changed {
                c.seal(false);
                c.bump_db_epoch();
            }
        }
        if let Some(ref m) = mgr {
            let c = self.ensure_stt_log_coalescer();
            m.set_replace_guard(Some(Arc::new(move |f| c.seal_and_run_err(f))));
            m.set_enabled(cfg.logging.enabled);
            m.set_retention_policy(RetentionPolicy {
                chat_retention_days: cfg.logging.chat_retention_days,
                event_retention_days: cfg.logging.event_retention_days,
                now: None,
            });
        }

        let _tr_guard = self.inner.bot_transition_mu.lock();
        let needs_fresh_reset = self.inner.pending_bot_reset.load(Ordering::SeqCst)
            && self.pending_bot_op() == PendingBotTransitionKind::StartReset;
        let mut started_new = false;
        let mut active_sid = 0i64;
        let mut active_started_at = None;
        let live_ident;

        if let Some(ref m) = mgr {
            if m.is_enabled() {
                let mut sm = self.inner.stream_mu.lock();
                if !sm.live_platforms.is_empty() && sm.active_session_id == 0 {
                    let now = Utc::now();
                    let entries: Vec<(String, String)> = sm
                        .live_platforms
                        .iter()
                        .map(|(k, v)| (k.clone(), v.clone()))
                        .collect();
                    for (p, ch) in entries {
                        if sm.active_session_id == 0 {
                            let (sid, started_at, is_new) = if needs_fresh_reset {
                                match m.start_session(Some(now), &p, &ch) {
                                    Ok(sess) if sess.id > 0 => {
                                        (sess.id, Some(sess.started_at), true)
                                    }
                                    _ => (0, None, false),
                                }
                            } else {
                                self.resume_or_start_event_log_session_locked(m, now, &p, &ch)
                            };
                            if sid > 0 {
                                sm.active_session_id = sid;
                                active_sid = sid;
                                active_started_at = started_at;
                                started_new = is_new;
                            }
                        } else {
                            let _ = m.add_session_platform(sm.active_session_id, &p, &ch);
                        }
                    }
                }
                live_ident = self.current_stream_identity_locked(&sm);
            } else {
                let sm = self.inner.stream_mu.lock();
                live_ident = self.current_stream_identity_locked(&sm);
            }
        } else {
            let sm = self.inner.stream_mu.lock();
            live_ident = self.current_stream_identity_locked(&sm);
        }

        if active_sid > 0 && needs_fresh_reset {
            self.inner.router.reset_chatter_voices();
            if self.apply_stream_start_reset_locked(active_sid, active_started_at, &live_ident) {
                self.broadcast_chat_reload_if_running(active_sid);
            }
        } else if active_sid > 0
            && (self.inner.live_bot_bound.load(Ordering::SeqCst)
                || self.pending_bot_op() == PendingBotTransitionKind::Bind)
        {
            if started_new {
                self.inner.router.reset_chatter_voices();
            }
            if self.apply_bind_stream_session_locked(active_sid, active_started_at, &live_ident) {
                self.broadcast_chat_reload_if_running(active_sid);
            }
        } else if started_new && active_sid > 0 {
            self.inner.router.reset_chatter_voices();
            self.inner.router.reset_chatter_positions();
            if self.apply_stream_start_reset_locked(active_sid, active_started_at, &live_ident) {
                self.broadcast_chat_reload_if_running(active_sid);
            }
        } else if active_sid > 0 {
            if self.apply_stream_resume_locked(active_sid, active_started_at, &live_ident) {
                self.broadcast_chat_reload_if_running(active_sid);
            }
        } else {
            self.reconcile_bot_session_vars_locked();
        }
    }

    fn broadcast_chat_reload_if_running(&self, sid: i64) {
        if let Some(ws) = self.ws_server() {
            if ws.is_running() {
                ws.broadcast_overlay_chat_reload(sid);
            }
        }
    }

    fn pending_bot_op(&self) -> PendingBotTransitionKind {
        PendingBotTransitionKind::from_u8(self.inner.pending_bot_op_atomic.load(Ordering::SeqCst))
    }

    fn session_resume_window(&self) -> Duration {
        let mins = self.config_snapshot().logging.session_resume_window_minutes;
        let effective = if mins > 0 { mins } else { 60 };
        Duration::from_secs((effective as u64) * 60)
    }

    fn current_stream_identity_locked(&self, sm: &StreamState) -> String {
        let parts: Vec<String> = sm
            .live_platforms
            .iter()
            .map(|(p, ch)| normalize_stream_identity(p, ch))
            .filter(|t| !t.is_empty())
            .collect();
        let part_refs: Vec<&str> = parts.iter().map(String::as_str).collect();
        merge_stream_identities("", &part_refs)
    }

    fn clear_pending_bot_reset_locked(&self) {
        self.inner.pending_bot_reset.store(false, Ordering::SeqCst);
        self.inner.pending_bot_op_atomic.store(0, Ordering::SeqCst);
        let mut ps = self.inner.pending_bot_state.lock();
        ps.pending_bot_op = PendingBotTransitionKind::None;
        ps.pending_bot_reset_sid = 0;
        ps.pending_bot_reset_started_at = None;
        ps.pending_bot_reset_ident.clear();
        if !self.inner.pending_ident_dirty.load(Ordering::SeqCst) {
            self.inner
                .last_bot_retry_attempt_unix
                .store(0, Ordering::SeqCst);
        }
    }

    fn clear_pending_ident_locked(&self) {
        self.inner
            .pending_ident_dirty
            .store(false, Ordering::SeqCst);
        let mut ps = self.inner.pending_bot_state.lock();
        ps.pending_ident_tokens.clear();
        ps.pending_ident_sid = 0;
        ps.pending_ident_base_ident.clear();
        if !self.inner.pending_bot_reset.load(Ordering::SeqCst) {
            self.inner
                .last_bot_retry_attempt_unix
                .store(0, Ordering::SeqCst);
        }
    }

    fn buffer_pending_identity_locked(&self, tokens: &str) {
        let mut ps = self.inner.pending_bot_state.lock();
        if !self.inner.pending_ident_dirty.load(Ordering::SeqCst) {
            ps.pending_ident_sid = self.active_session_id();
            ps.pending_ident_base_ident = self
                .bot_engine()
                .map(|b| b.store().stream_identity())
                .unwrap_or_default();
        }
        ps.pending_ident_tokens = merge_stream_identities(&ps.pending_ident_tokens, &[tokens]);
        self.inner.pending_ident_dirty.store(true, Ordering::SeqCst);
    }

    fn record_pending_bot_reset_locked(
        &self,
        op: PendingBotTransitionKind,
        sid: i64,
        started_at: Option<DateTime<Utc>>,
        ident: &str,
    ) {
        let mut ps = self.inner.pending_bot_state.lock();
        let merged = merge_stream_identities(
            &ps.pending_bot_reset_ident,
            &[ident, ps.pending_ident_tokens.as_str()],
        );
        let final_ident = if merged.is_empty() {
            ident.to_string()
        } else {
            merged
        };
        ps.pending_ident_tokens.clear();
        ps.pending_ident_sid = 0;
        ps.pending_ident_base_ident.clear();
        self.inner
            .pending_ident_dirty
            .store(false, Ordering::SeqCst);

        ps.pending_bot_op = op;
        ps.pending_bot_reset_sid = sid;
        ps.pending_bot_reset_started_at = started_at;
        ps.pending_bot_reset_ident = final_ident;
        self.inner
            .pending_bot_op_atomic
            .store(op as u8, Ordering::SeqCst);
        self.inner
            .last_bot_retry_attempt_unix
            .store(Utc::now().timestamp(), Ordering::SeqCst);
        self.inner.pending_bot_reset.store(true, Ordering::SeqCst);
    }

    fn flush_pending_identity_locked(&self, now: DateTime<Utc>, force: bool) -> bool {
        if !self.inner.pending_ident_dirty.load(Ordering::SeqCst) {
            return true;
        }
        let Some(bot) = self.bot_engine() else {
            self.clear_pending_ident_locked();
            return true;
        };
        if !force && !self.is_stream_live() {
            self.clear_pending_ident_locked();
            return true;
        }
        let now_unix = now.timestamp();
        if !force
            && now_unix
                - self
                    .inner
                    .last_bot_retry_attempt_unix
                    .load(Ordering::SeqCst)
                < 5
        {
            return false;
        }
        let pending = self
            .inner
            .pending_bot_state
            .lock()
            .pending_ident_tokens
            .clone();
        let merged = merge_stream_identities(&bot.store().stream_identity(), &[pending.as_str()]);
        if merged.is_empty() {
            self.clear_pending_ident_locked();
            return true;
        }
        if bot.store().set_stream_identity(&merged).is_err() {
            self.inner
                .last_bot_retry_attempt_unix
                .store(now_unix, Ordering::SeqCst);
            return false;
        }
        self.clear_pending_ident_locked();
        true
    }

    fn apply_stream_start_reset_locked(
        &self,
        sid: i64,
        started_at: Option<DateTime<Utc>>,
        ident: &str,
    ) -> bool {
        self.clear_pending_ident_locked();
        self.inner.live_bot_bound.store(false, Ordering::SeqCst);
        let Some(bot) = self.bot_engine() else {
            self.clear_pending_bot_reset_locked();
            return true;
        };
        if bot
            .on_stream_session_started(sid, started_at, ident)
            .is_err()
        {
            self.inner
                .pending_bot_state
                .lock()
                .pending_bot_reset_ident
                .clear();
            self.record_pending_bot_reset_locked(
                PendingBotTransitionKind::StartReset,
                sid,
                started_at,
                ident,
            );
            return false;
        }
        self.clear_pending_bot_reset_locked();
        self.inner.live_bot_bound.store(true, Ordering::SeqCst);
        let now_unix = Utc::now().timestamp();
        self.inner
            .last_bot_stream_touch_unix
            .store(now_unix, Ordering::SeqCst);
        self.inner
            .last_bot_stream_attempt_unix
            .store(now_unix, Ordering::SeqCst);
        true
    }

    fn apply_bind_stream_session_locked(
        &self,
        sid: i64,
        started_at: Option<DateTime<Utc>>,
        ident: &str,
    ) -> bool {
        let Some(bot) = self.bot_engine() else {
            self.clear_pending_bot_reset_locked();
            self.clear_pending_ident_locked();
            return true;
        };
        if bot.bind_stream_session(sid, started_at, ident).is_err() {
            self.record_pending_bot_reset_locked(
                PendingBotTransitionKind::Bind,
                sid,
                started_at,
                ident,
            );
            return false;
        }
        self.clear_pending_bot_reset_locked();
        self.inner.live_bot_bound.store(true, Ordering::SeqCst);
        let base_ident = self
            .inner
            .pending_bot_state
            .lock()
            .pending_ident_base_ident
            .clone();
        if self.inner.pending_ident_dirty.load(Ordering::SeqCst)
            && !base_ident.is_empty()
            && !stream_identity_matches_any(&base_ident, ident)
        {
            self.clear_pending_ident_locked();
        }
        let now = Utc::now();
        self.flush_pending_identity_locked(now, true);
        let now_unix = now.timestamp();
        self.inner
            .last_bot_stream_touch_unix
            .store(now_unix, Ordering::SeqCst);
        self.inner
            .last_bot_stream_attempt_unix
            .store(now_unix, Ordering::SeqCst);
        true
    }

    fn apply_stream_resume_locked(
        &self,
        sid: i64,
        started_at: Option<DateTime<Utc>>,
        ident: &str,
    ) -> bool {
        self.inner.live_bot_bound.store(false, Ordering::SeqCst);
        let Some(bot) = self.bot_engine() else {
            self.clear_pending_bot_reset_locked();
            self.clear_pending_ident_locked();
            return true;
        };
        if bot
            .on_stream_session_resumed(sid, started_at, ident)
            .is_err()
        {
            self.record_pending_bot_reset_locked(
                PendingBotTransitionKind::Resume,
                sid,
                started_at,
                ident,
            );
            return false;
        }
        self.clear_pending_bot_reset_locked();
        self.inner.live_bot_bound.store(true, Ordering::SeqCst);
        let (p_sid, base_ident) = {
            let ps = self.inner.pending_bot_state.lock();
            (ps.pending_ident_sid, ps.pending_ident_base_ident.clone())
        };
        if self.inner.pending_ident_dirty.load(Ordering::SeqCst)
            && (p_sid != sid
                || (!base_ident.is_empty() && !stream_identity_matches_any(&base_ident, ident)))
        {
            self.clear_pending_ident_locked();
        }
        let now = Utc::now();
        self.flush_pending_identity_locked(now, true);
        let now_unix = now.timestamp();
        self.inner
            .last_bot_stream_touch_unix
            .store(now_unix, Ordering::SeqCst);
        self.inner
            .last_bot_stream_attempt_unix
            .store(now_unix, Ordering::SeqCst);
        true
    }

    fn retry_pending_bot_transition_locked(&self, now: DateTime<Utc>) -> bool {
        if !self.inner.pending_bot_reset.load(Ordering::SeqCst) {
            return true;
        }
        let Some(bot) = self.bot_engine() else {
            self.clear_pending_bot_reset_locked();
            return true;
        };
        if !self.is_stream_live() {
            self.clear_pending_bot_reset_locked();
            return true;
        }
        let now_unix = now.timestamp();
        if now_unix
            - self
                .inner
                .last_bot_retry_attempt_unix
                .load(Ordering::SeqCst)
            < 5
        {
            return false;
        }
        self.inner
            .last_bot_retry_attempt_unix
            .store(now_unix, Ordering::SeqCst);
        let live_ident = {
            let sm = self.inner.stream_mu.lock();
            self.current_stream_identity_locked(&sm)
        };
        let (op, sid, started_at, prev_ident) = {
            let ps = self.inner.pending_bot_state.lock();
            (
                ps.pending_bot_op,
                ps.pending_bot_reset_sid,
                ps.pending_bot_reset_started_at,
                ps.pending_bot_reset_ident.clone(),
            )
        };
        let ident = merge_stream_identities(&prev_ident, &[live_ident.as_str()]);
        let res = match op {
            PendingBotTransitionKind::StartReset => {
                bot.on_stream_session_started(sid, started_at, &ident)
            }
            PendingBotTransitionKind::Bind => bot.bind_stream_session(sid, started_at, &ident),
            PendingBotTransitionKind::Resume => {
                bot.on_stream_session_resumed(sid, started_at, &ident)
            }
            PendingBotTransitionKind::None => {
                self.clear_pending_bot_reset_locked();
                return true;
            }
        };
        if res.is_err() {
            self.inner.pending_bot_state.lock().pending_bot_reset_ident = ident;
            return false;
        }
        self.clear_pending_bot_reset_locked();
        self.inner.live_bot_bound.store(true, Ordering::SeqCst);
        let (p_sid, base_ident) = {
            let ps = self.inner.pending_bot_state.lock();
            (ps.pending_ident_sid, ps.pending_ident_base_ident.clone())
        };
        if self.inner.pending_ident_dirty.load(Ordering::SeqCst)
            && (p_sid != sid
                || (!base_ident.is_empty() && !stream_identity_matches_any(&base_ident, &ident)))
        {
            self.clear_pending_ident_locked();
        }
        self.flush_pending_identity_locked(now, true);
        self.inner
            .last_bot_stream_touch_unix
            .store(now_unix, Ordering::SeqCst);
        self.inner
            .last_bot_stream_attempt_unix
            .store(now_unix, Ordering::SeqCst);
        if matches!(
            op,
            PendingBotTransitionKind::StartReset | PendingBotTransitionKind::Resume
        ) || sid > 0
        {
            self.broadcast_chat_reload_if_running(sid);
        }
        true
    }

    pub(crate) fn touch_bot_stream_activity_throttled_locked(&self, now: DateTime<Utc>) {
        if self.inner.pending_bot_reset.load(Ordering::SeqCst)
            && !self.retry_pending_bot_transition_locked(now)
        {
            return;
        }
        if self.inner.pending_ident_dirty.load(Ordering::SeqCst) {
            self.flush_pending_identity_locked(now, false);
        }
        let Some(bot) = self.bot_engine() else {
            return;
        };
        if !self.is_stream_live() || !self.inner.live_bot_bound.load(Ordering::SeqCst) {
            return;
        }
        let now_unix = now.timestamp();
        let last_success = self.inner.last_bot_stream_touch_unix.load(Ordering::SeqCst);
        if now_unix - last_success < 60 {
            return;
        }
        let last_attempt = self
            .inner
            .last_bot_stream_attempt_unix
            .load(Ordering::SeqCst);
        if now_unix - last_attempt < 5 {
            return;
        }
        if self
            .inner
            .last_bot_stream_attempt_unix
            .compare_exchange(last_attempt, now_unix, Ordering::SeqCst, Ordering::SeqCst)
            .is_err()
        {
            return;
        }
        if bot.touch_stream_activity(Some(now)).is_ok() {
            self.inner
                .last_bot_stream_touch_unix
                .store(now_unix, Ordering::SeqCst);
        }
    }

    pub fn touch_bot_stream_activity_throttled(&self) {
        if self.bot_engine().is_none() || !self.is_stream_live() {
            return;
        }
        let now = Utc::now();
        let now_unix = now.timestamp();
        let pending_reset = self.inner.pending_bot_reset.load(Ordering::SeqCst);
        let pending_ident = self.inner.pending_ident_dirty.load(Ordering::SeqCst);
        let retry_due = (pending_reset || pending_ident)
            && now_unix
                - self
                    .inner
                    .last_bot_retry_attempt_unix
                    .load(Ordering::SeqCst)
                >= 5;
        let touch_due = !pending_reset
            && self.inner.live_bot_bound.load(Ordering::SeqCst)
            && now_unix - self.inner.last_bot_stream_touch_unix.load(Ordering::SeqCst) >= 60
            && now_unix
                - self
                    .inner
                    .last_bot_stream_attempt_unix
                    .load(Ordering::SeqCst)
                >= 5;
        if !retry_due && !touch_due {
            return;
        }
        let _guard = self.inner.bot_transition_mu.lock();
        self.touch_bot_stream_activity_throttled_locked(now);
    }

    pub fn reconcile_bot_session_vars(&self) {
        let _guard = self.inner.bot_transition_mu.lock();
        self.reconcile_bot_session_vars_locked();
    }

    fn reconcile_bot_session_vars_locked(&self) {
        let Some(bot) = self.bot_engine() else {
            return;
        };
        if self.is_stream_live() {
            return;
        }
        let resume_window = self.session_resume_window();
        if let Some(elog) = self.event_logger() {
            if elog.is_enabled() {
                match elog.latest_session_last_active() {
                    Ok((latest_sess, last_active)) => {
                        let (id, started_at) = latest_sess
                            .as_ref()
                            .map(|s| (s.id, Some(s.started_at)))
                            .unwrap_or((0, None));
                        bot.reconcile_session_vars(
                            true,
                            id,
                            started_at,
                            last_active,
                            resume_window,
                        );
                        return;
                    }
                    Err(_) => {
                        bot.reconcile_session_vars(false, 0, None, None, resume_window);
                        return;
                    }
                }
            }
        }
        bot.reconcile_session_vars(false, 0, None, None, resume_window);
    }

    fn effective_event_log_last_active(
        &self,
        latest_sess: Option<&StreamSession>,
        last_active: Option<DateTime<Utc>>,
        platform: &str,
        channel: &str,
    ) -> Option<DateTime<Utc>> {
        let sess = latest_sess?;
        let bot = self.bot_engine()?;
        if self.inner.pending_bot_reset.load(Ordering::SeqCst)
            && self.pending_bot_op() == PendingBotTransitionKind::StartReset
        {
            return last_active;
        }
        let st = bot.store();
        if st.session_id() == sess.id
            && !session_binding_mismatched(
                st.session_id(),
                st.session_started_at(),
                sess.id,
                Some(sess.started_at),
            )
            && session_matches_platform_channel(sess, &st.stream_identity(), platform, channel)
        {
            if let Some(hb) = st.stream_last_live() {
                if last_active.is_none_or(|la| hb > la) {
                    return Some(hb);
                }
            }
        }
        last_active
    }

    fn resume_or_start_event_log_session_locked(
        &self,
        elog: &EventLogManager,
        now: DateTime<Utc>,
        platform: &str,
        channel: &str,
    ) -> (i64, Option<DateTime<Utc>>, bool) {
        let resume_window = self.session_resume_window();
        let (latest_sess, last_active) = elog.latest_session_last_active().unwrap_or((None, None));
        let eff_last = self.effective_event_log_last_active(
            latest_sess.as_ref(),
            last_active,
            platform,
            channel,
        );
        if let (Some(sess), Some(eff)) = (latest_sess.as_ref(), eff_last) {
            let elapsed = (now - eff).to_std().unwrap_or(Duration::ZERO);
            if elapsed <= resume_window && elog.resume_session(sess.id, platform, channel).is_ok() {
                return (sess.id, Some(sess.started_at), false);
            }
        }
        if let Some(sess) = latest_sess.as_ref() {
            if sess.ended_at.is_none() {
                let _ = elog.end_session(sess.id, eff_last);
            }
        }
        if let Ok(sess) = elog.start_session(Some(now), platform, channel) {
            if sess.id > 0 {
                return (sess.id, Some(sess.started_at), true);
            }
        }
        (0, None, false)
    }

    pub fn active_session_id(&self) -> i64 {
        self.inner.stream_mu.lock().active_session_id
    }

    pub fn effective_stream_session_id(&self) -> i64 {
        let sm = self.inner.stream_mu.lock();
        if sm.active_session_id > 0 {
            return sm.active_session_id;
        }
        if !sm.live_platforms.is_empty() {
            return sm.live_run_id;
        }
        0
    }

    pub fn is_stream_live(&self) -> bool {
        !self.inner.stream_mu.lock().live_platforms.is_empty()
    }

    pub fn update_platform_stream_state(&self, platform: &str, channel: &str, live: bool) {
        let plat = platform.trim().to_lowercase();
        if plat.is_empty() {
            return;
        }
        let mut ch = channel.trim().to_string();
        if ch.is_empty() {
            if let Some(p_cfg) = self.config_snapshot().platforms.get(&plat) {
                ch = p_cfg.account_name.clone();
            }
        }

        let elog = self.event_logger();
        let elog_active = elog.as_ref().is_some_and(|e| e.is_enabled());

        let _tr_guard = self.inner.bot_transition_mu.lock();

        let prev_session_id;
        let new_session_id;
        let effective_online_id;
        let mut ended_session_id = 0i64;
        let mut session_started_at = None;
        let all_live_ident;
        let mut merge_ident = String::new();
        let mut resumed_stream_session = false;
        let mut bind_existing_run = false;
        let mut went_offline = false;
        let mut touch_quiet_live = false;

        let started_new_stream_session = {
            let mut sm = self.inner.stream_mu.lock();
            prev_session_id = sm.active_session_id;
            let res = if live {
                let was_offline = sm.live_platforms.is_empty();
                let already_live = sm.live_platforms.get(&plat).cloned();
                sm.live_platforms.insert(plat.clone(), ch.clone());
                if sm.live_run_id == 0 {
                    sm.live_run_id = Utc::now().timestamp_nanos_opt().unwrap_or(1);
                }
                if already_live.as_deref() == Some(ch.as_str())
                    && (sm.active_session_id > 0 || !elog_active)
                {
                    touch_quiet_live = true;
                    false
                } else {
                    let now = Utc::now();
                    let ident = normalize_stream_identity(&plat, &ch);
                    if !elog_active {
                        if !was_offline {
                            merge_ident = ident;
                            false
                        } else {
                            let can_resume = self.bot_engine().is_some_and(|b| {
                                let st = b.store();
                                if let Some(last_live) = st.stream_last_live() {
                                    let elapsed =
                                        (now - last_live).to_std().unwrap_or(Duration::MAX);
                                    let stored = st.stream_identity();
                                    elapsed <= self.session_resume_window()
                                        && (stored.is_empty()
                                            || stream_identity_matches(&stored, &plat, &ch))
                                } else {
                                    false
                                }
                            });
                            if can_resume {
                                resumed_stream_session = true;
                                false
                            } else {
                                true
                            }
                        }
                    } else if sm.active_session_id == 0 {
                        let e = elog.as_ref().expect("checked active");
                        let needs_fresh_reset = self.inner.pending_bot_reset.load(Ordering::SeqCst)
                            && self.pending_bot_op() == PendingBotTransitionKind::StartReset;
                        let (sid, started_at, started_new) = if needs_fresh_reset {
                            match e.start_session(Some(now), &plat, &ch) {
                                Ok(sess) if sess.id > 0 => (sess.id, Some(sess.started_at), true),
                                _ => (0, None, false),
                            }
                        } else {
                            self.resume_or_start_event_log_session_locked(e, now, &plat, &ch)
                        };
                        sm.active_session_id = sid;
                        session_started_at = started_at;
                        for (other_p, other_ch) in &sm.live_platforms {
                            if other_p != &plat && sm.active_session_id > 0 {
                                let _ =
                                    e.add_session_platform(sm.active_session_id, other_p, other_ch);
                            }
                        }
                        if sid > 0 {
                            if !was_offline
                                && !needs_fresh_reset
                                && (self.inner.live_bot_bound.load(Ordering::SeqCst)
                                    || self.pending_bot_op() == PendingBotTransitionKind::Bind)
                            {
                                bind_existing_run = true;
                                false
                            } else {
                                if !started_new {
                                    resumed_stream_session = true;
                                }
                                started_new
                            }
                        } else {
                            started_new
                        }
                    } else {
                        if let Some(ref e) = elog {
                            let _ = e.add_session_platform(sm.active_session_id, &plat, &ch);
                        }
                        merge_ident = ident;
                        false
                    }
                }
            } else if sm.live_platforms.remove(&plat).is_some() {
                if sm.live_platforms.is_empty() {
                    sm.live_run_id = 0;
                    went_offline = true;
                    if sm.active_session_id > 0 {
                        let sid = sm.active_session_id;
                        sm.active_session_id = 0;
                        ended_session_id = sid;
                        if let Some(ref e) = elog {
                            let _ = e.end_session(sid, Some(Utc::now()));
                        }
                    }
                }
                false
            } else {
                false
            };
            new_session_id = sm.active_session_id;
            effective_online_id = if sm.active_session_id > 0 {
                sm.active_session_id
            } else {
                sm.live_run_id
            };
            all_live_ident = self.current_stream_identity_locked(&sm);
            res
        };

        if touch_quiet_live {
            self.touch_bot_stream_activity_throttled_locked(Utc::now());
        }

        if !merge_ident.is_empty() {
            if self.inner.pending_bot_reset.load(Ordering::SeqCst) {
                let mut ps = self.inner.pending_bot_state.lock();
                ps.pending_bot_reset_ident =
                    merge_stream_identities(&ps.pending_bot_reset_ident, &[merge_ident.as_str()]);
            } else if self.bot_engine().is_some() {
                self.buffer_pending_identity_locked(&merge_ident);
                self.flush_pending_identity_locked(Utc::now(), true);
            }
        }

        if went_offline {
            let was_bot_bound = self.inner.live_bot_bound.swap(false, Ordering::SeqCst);
            let op = self.pending_bot_op();
            let had_pending_binding = self.inner.pending_bot_reset.load(Ordering::SeqCst)
                && op != PendingBotTransitionKind::Bind;
            if self.inner.pending_bot_reset.load(Ordering::SeqCst)
                && op == PendingBotTransitionKind::Bind
            {
                let ident = self
                    .inner
                    .pending_bot_state
                    .lock()
                    .pending_bot_reset_ident
                    .clone();
                if !ident.is_empty() {
                    self.buffer_pending_identity_locked(&ident);
                }
            }
            self.clear_pending_bot_reset_locked();
            if was_bot_bound && !had_pending_binding {
                let now = Utc::now();
                if self.flush_pending_identity_locked(now, true) {
                    if let Some(bot) = self.bot_engine() {
                        if bot.touch_stream_activity(Some(now)).is_ok() {
                            let now_unix = now.timestamp();
                            self.inner
                                .last_bot_stream_touch_unix
                                .store(now_unix, Ordering::SeqCst);
                            self.inner
                                .last_bot_stream_attempt_unix
                                .store(now_unix, Ordering::SeqCst);
                        }
                    }
                }
            } else {
                self.clear_pending_ident_locked();
            }
        }

        if ended_session_id > 0 {
            if let Some(pm) = self.plugin_manager() {
                // Note: tc-chat::EventKind is a closed enum without stream_offline;
                // dispatch via Announcement carrying text="stream_offline" until
                // tc-pluginhost exposes a dedicated stream_state event helper.
                pm.dispatch_stream_event_with_state(
                    &Event {
                        kind: EventKind::Announcement,
                        platform: plat.clone(),
                        channel: ch.clone(),
                        text: "stream_offline".to_string(),
                        ..Default::default()
                    },
                    ended_session_id,
                    false,
                );
            }
        }

        let reset_committed = if started_new_stream_session {
            self.inner.router.reset_chatter_voices();
            self.inner.router.reset_chatter_positions();
            self.apply_stream_start_reset_locked(
                new_session_id,
                session_started_at,
                &all_live_ident,
            )
        } else if bind_existing_run {
            self.apply_bind_stream_session_locked(
                new_session_id,
                session_started_at,
                &all_live_ident,
            )
        } else if resumed_stream_session {
            self.apply_stream_resume_locked(new_session_id, session_started_at, &all_live_ident)
        } else {
            true
        };

        if (started_new_stream_session || resumed_stream_session) && effective_online_id > 0 {
            if let Some(pm) = self.plugin_manager() {
                // Note: tc-chat::EventKind is a closed enum without stream_online;
                // dispatch via Announcement carrying text="stream_online" until
                // tc-pluginhost exposes a dedicated stream_state event helper.
                pm.dispatch_stream_event_with_state(
                    &Event {
                        kind: EventKind::Announcement,
                        platform: plat,
                        channel: ch,
                        text: "stream_online".to_string(),
                        timestamp: Utc::now(),
                        ..Default::default()
                    },
                    effective_online_id,
                    true,
                );
            }
        }

        if reset_committed
            && (started_new_stream_session
                || bind_existing_run
                || (new_session_id > 0 && new_session_id != prev_session_id))
        {
            self.broadcast_chat_reload_if_running(new_session_id);
        }
    }

    pub(crate) fn end_active_stream_session(&self) {
        self.inner.router.reset_speaker();
        let elog = self.event_logger();
        let _tr_guard = self.inner.bot_transition_mu.lock();

        let (sid, was_live) = {
            let mut sm = self.inner.stream_mu.lock();
            let sid = sm.active_session_id;
            let was_live = !sm.live_platforms.is_empty() || sid > 0;
            sm.active_session_id = 0;
            sm.live_run_id = 0;
            sm.live_platforms.clear();
            (sid, was_live)
        };

        let was_bot_bound = self.inner.live_bot_bound.swap(false, Ordering::SeqCst);
        let op = self.pending_bot_op();
        let had_pending_binding = self.inner.pending_bot_reset.load(Ordering::SeqCst)
            && op != PendingBotTransitionKind::Bind;
        if self.inner.pending_bot_reset.load(Ordering::SeqCst)
            && op == PendingBotTransitionKind::Bind
        {
            let ident = self
                .inner
                .pending_bot_state
                .lock()
                .pending_bot_reset_ident
                .clone();
            if !ident.is_empty() {
                self.buffer_pending_identity_locked(&ident);
            }
        }
        self.clear_pending_bot_reset_locked();
        if was_live && was_bot_bound && !had_pending_binding {
            let now = Utc::now();
            let flushed = self.flush_pending_identity_locked(now, true);
            self.clear_pending_ident_locked();
            if flushed {
                if let Some(bot) = self.bot_engine() {
                    if bot.touch_stream_activity(Some(now)).is_ok() {
                        let now_unix = now.timestamp();
                        self.inner
                            .last_bot_stream_touch_unix
                            .store(now_unix, Ordering::SeqCst);
                        self.inner
                            .last_bot_stream_attempt_unix
                            .store(now_unix, Ordering::SeqCst);
                    }
                }
            }
        } else {
            self.clear_pending_ident_locked();
        }

        if sid > 0 {
            if let Some(e) = elog {
                let _ = e.end_session(sid, Some(Utc::now()));
            }
        }
    }

    pub async fn detect_live_status(&self) {
        let cfg = self.config();
        let mut handles = Vec::new();

        if let Some(p) = cfg.platforms.get("twitch") {
            if p.enabled && !p.account_name.trim().is_empty() {
                let s = self.clone();
                let ch = p.account_name.clone();
                handles.push(tokio::spawn(async move {
                    if let Ok(true) = s.inner.twitch_connector.check_live_channel(&ch).await {
                        s.update_platform_stream_state("twitch", &ch, true);
                    }
                }));
            }
        }
        if let Some(p) = cfg.platforms.get("kick") {
            if p.enabled && !p.account_name.trim().is_empty() {
                let s = self.clone();
                let ch = p.account_name.clone();
                handles.push(tokio::spawn(async move {
                    if let Ok(true) = s.inner.kick_connector.check_live_channel(&ch).await {
                        s.update_platform_stream_state("kick", &ch, true);
                    }
                }));
            }
        }
        if let Some(p) = cfg.platforms.get("youtube") {
            if p.enabled
                && (!p.account_name.trim().is_empty() || self.inner.youtube_oauth.has_token())
            {
                let s = self.clone();
                let ch = p.account_name.clone();
                handles.push(tokio::spawn(async move {
                    if let Ok(true) = s.inner.youtube_connector.check_live_target(&ch).await {
                        let t = if ch.is_empty() {
                            s.inner.youtube_connector.target()
                        } else {
                            ch
                        };
                        s.update_platform_stream_state("youtube", &t, true);
                    }
                }));
            }
        }
        if let Some(p) = cfg.platforms.get("tiktok") {
            if p.enabled && !p.account_name.trim().is_empty() {
                let s = self.clone();
                let ch = p.account_name.clone();
                handles.push(tokio::spawn(async move {
                    if let Ok(true) = s.inner.tiktok_connector.check_live_user(&ch).await {
                        let norm = normalize_tiktok_username(&ch);
                        s.update_platform_stream_state("tiktok", &norm, true);
                    }
                }));
            }
        }

        for h in handles {
            let _ = h.await;
        }
    }

    // Panic & Idle management
    pub fn panic(&self) {
        self.inner.router.reset_speaker();
        self.inner.queue.panic();
        self.clear_voice_subtitles();
    }

    pub fn clear_panic(&self) {
        self.inner.router.reset_speaker();
        self.inner.queue.clear_panic();
    }

    pub fn toggle_panic(&self) -> bool {
        self.inner.router.reset_speaker();
        let panicked = self.inner.queue.toggle_panic();
        if panicked {
            self.clear_voice_subtitles();
            if let Some(bot) = self.bot_engine() {
                bot.clear_queues();
            }
        }
        panicked
    }

    pub(crate) fn panic_epoch(&self) -> u64 {
        self.inner.queue.panic_epoch()
    }

    pub fn is_panicked(&self) -> bool {
        self.inner.queue.is_panicked()
    }

    pub fn set_idle_provider(&self, f: Option<IdleProviderFn>) {
        self.inner.state.write().idle_provider =
            f.unwrap_or_else(|| Arc::new(system_idle_duration));
        self.evaluate_idle_state();
    }

    pub fn current_idle_duration(&self) -> Duration {
        let f = self.inner.state.read().idle_provider.clone();
        f()
    }

    pub fn is_user_idle(&self) -> bool {
        self.inner.state.read().user_idle
    }

    pub fn tts_output_mode(&self) -> &'static str {
        normalize_tts_output_mode(&self.config_snapshot().tts.output_mode)
    }

    pub fn set_tts_output_mode(&self, mode: &str) -> Result<(), String> {
        let norm = normalize_tts_output_mode(mode);
        self.update_config(|c| c.tts.output_mode = norm.to_string())
    }

    pub fn cycle_tts_output_mode(&self) -> &'static str {
        let next = next_tts_output_mode(self.tts_output_mode());
        let _ = self.set_tts_output_mode(next);
        next
    }

    pub fn is_tts_speaking_active(&self) -> bool {
        let st = self.inner.state.read();
        if !st.cfg.tts.enabled {
            return false;
        }
        match normalize_tts_output_mode(&st.cfg.tts.output_mode) {
            TTS_MODE_ALWAYS_OFF => false,
            TTS_MODE_AUTO_IDLE => st.user_idle,
            _ => true,
        }
    }

    pub fn set_on_tts_mode_state_changed(&self, f: Option<TTSModeStateFn>) {
        let (mode, active, idle) = {
            let mut st = self.inner.state.write();
            st.on_tts_mode_state = f.clone();
            let mode = normalize_tts_output_mode(&st.cfg.tts.output_mode).to_string();
            (mode, st.last_speak_active, st.user_idle)
        };
        if let Some(cb) = f {
            cb(&mode, active, idle);
        }
    }

    pub fn evaluate_idle_state(&self) {
        let (provider, cfg) = {
            let st = self.inner.state.read();
            (Arc::clone(&st.idle_provider), Arc::clone(&st.cfg))
        };
        let idle_dur = provider();
        let timeout_sec = if cfg.tts.idle_timeout_seconds > 0 {
            cfg.tts.idle_timeout_seconds
        } else {
            DEFAULT_IDLE_TIMEOUT_SECONDS
        };
        let now_idle = idle_dur >= Duration::from_secs(timeout_sec as u64);
        let mode = normalize_tts_output_mode(&cfg.tts.output_mode);
        let now_speak_active = if cfg.tts.enabled {
            match mode {
                TTS_MODE_ALWAYS_ON => true,
                TTS_MODE_AUTO_IDLE => now_idle,
                TTS_MODE_ALWAYS_OFF => false,
                _ => true,
            }
        } else {
            false
        };

        let (changed, deactivated, cb) = {
            let mut st = self.inner.state.write();
            let changed = mode != st.last_output_mode
                || now_idle != st.user_idle
                || now_speak_active != st.last_speak_active;
            let deactivated = st.last_speak_active && !now_speak_active;
            st.last_output_mode = mode.to_string();
            st.user_idle = now_idle;
            st.last_speak_active = now_speak_active;
            (changed, deactivated, st.on_tts_mode_state.clone())
        };

        if deactivated || (changed && !now_speak_active) {
            self.inner.router.reset_speaker();
        }
        if deactivated {
            let flushed = self.inner.queue.flush_pending_for_activity();
            if flushed > 0 {
                let _ = self.play_alert_sound(false);
            }
        }
        if changed {
            if let Some(f) = cb {
                f(mode, now_speak_active, now_idle);
            }
            if let Some(ws) = self.ws_server() {
                ws.broadcast_state();
            }
        }
    }

    pub fn set_audio_volume(&self, gain: f32) {
        let clamped = gain.clamp(0.0, 1.0);
        let player = {
            let mut st = self.inner.state.write();
            if (st.cfg.audio.volume - clamped).abs() > f32::EPSILON {
                let mut c = (*st.cfg).clone();
                c.audio.volume = clamped;
                st.cfg = Arc::new(c);
            }
            st.player.clone()
        };
        if let Some(p) = player {
            p.as_player().set_volume(clamped);
        }
    }

    pub fn persist_volume(&self, gain: f32) -> Result<(), String> {
        let _guard = self.inner.config_update_mu.lock();
        self.set_audio_volume(gain);
        let cfg = self.config();
        self.inner
            .config_store
            .save(&cfg)
            .map_err(|e| format!("save config: {e}"))
    }

    pub fn adjust_volume(&self, volume: Option<f32>, delta: Option<f32>) -> Result<(), String> {
        if volume.is_none() && delta.is_none() {
            return Err("either volume or delta must be specified".to_string());
        }
        let mut cur_vol = {
            let cfg_v = self.config_snapshot().audio.volume;
            if cfg_v > 0.0 {
                cfg_v
            } else {
                1.0
            }
        };
        if let Some(p) = self.player() {
            cur_vol = p.as_player().volume();
        }
        let mut target = volume.unwrap_or(cur_vol);
        if let Some(d) = delta {
            target += d;
        }
        target = target.clamp(0.0, 1.0);
        let err = self.persist_volume(target);
        let cb = self.inner.state.read().on_volume_changed.clone();
        if let Some(f) = cb {
            f(target);
        }
        err
    }

    pub fn play_alert_sound(&self, force: bool) -> Result<(), String> {
        self.play_alert_sound_internal(force, !force)
    }

    pub fn play_cooldown_alert_sound(&self) -> Result<(), String> {
        self.play_alert_sound_internal(false, false)
    }

    fn play_alert_sound_internal(
        &self,
        force: bool,
        require_disabled_toggle: bool,
    ) -> Result<(), String> {
        if self.is_panicked() {
            return Ok(());
        }
        let (custom_path, player) = {
            let mut st = self.inner.state.write();
            if !force {
                if require_disabled_toggle && !st.cfg.tts.play_alert_when_disabled {
                    return Ok(());
                }
                let cooldown_ms = if st.cfg.tts.alert_cooldown_ms > 0 {
                    st.cfg.tts.alert_cooldown_ms
                } else {
                    DEFAULT_ALERT_COOLDOWN_MS
                };
                let now = Instant::now();
                if let Some(last) = st.last_alert_at {
                    if now.duration_since(last) < Duration::from_millis(cooldown_ms as u64) {
                        return Ok(());
                    }
                }
                st.last_alert_at = Some(now);
            }
            (st.cfg.tts.alert_sound_path.clone(), st.player.clone())
        };

        let (samples, rate) = match self.inner.alert_cache.resolve(&custom_path) {
            Ok(pair) => pair,
            Err(e) => {
                if force {
                    return Err(e.to_string());
                }
                let (s, r) = tc_audio::default_chime_samples();
                (Arc::from(s), r)
            }
        };
        if let Some(p) = player {
            p.as_player()
                .play(&samples, rate)
                .map_err(|e| e.to_string())?;
        }
        Ok(())
    }

    pub fn play_translation_chime(&self) -> Result<(), String> {
        if self.is_panicked() {
            return Ok(());
        }
        let (chime_path, player) = {
            let st = self.inner.state.read();
            (
                st.cfg.translation.chime_sound_path.clone(),
                st.player.clone(),
            )
        };
        let (samples, rate) = self
            .inner
            .alert_cache
            .resolve_translation_chime(&chime_path)
            .map_err(|e| e.to_string())?;
        if let Some(p) = player {
            p.as_player()
                .play(&samples, rate)
                .map_err(|e| e.to_string())?;
        }
        Ok(())
    }

    fn start_idle_monitor(&self) {
        let mut st = self.inner.state.write();
        if st.idle_stop_tx.is_some() {
            return;
        }
        let (tx, rx) = watch::channel(false);
        st.idle_stop_tx = Some(tx);
        let weak = self.downgrade();
        let handle = std::thread::spawn(move || loop {
            if *rx.borrow() {
                return;
            }
            std::thread::sleep(Duration::from_millis(250));
            if *rx.borrow() {
                return;
            }
            let Some(s) = Session::from_weak(&weak) else {
                return;
            };
            s.evaluate_idle_state();
            s.touch_bot_stream_activity_throttled();
        });
        st.idle_task = Some(handle);
    }

    fn stop_idle_monitor(&self) {
        let (tx, task) = {
            let mut st = self.inner.state.write();
            (st.idle_stop_tx.take(), st.idle_task.take())
        };
        if let Some(t) = tx {
            let _ = t.send(true);
        }
        if let Some(h) = task {
            let _ = h.join();
        }
    }

    pub fn refresh_twitch_oauth(&self) {
        self.inner.twitch_connector.refresh_oauth();
    }

    #[allow(clippy::too_many_arguments)]
    pub(crate) fn build_log_entry(
        &self,
        event: &Event,
        raw_text: &str,
        raw_emotes: &[EmoteSpan],
        spoken_text: &str,
        voice_id: &str,
        speed: f32,
        passed_filters: bool,
        outcome: EventOutcome,
        detail: &str,
    ) -> Entry {
        let ts = if event.timestamp.timestamp_nanos_opt().unwrap_or(0) != 0 {
            event.timestamp
        } else {
            Utc::now()
        };
        let display_name = if event.display_name.is_empty() {
            event.user_name.clone()
        } else {
            event.display_name.clone()
        };
        let item_name = {
            let t = event.item_name.trim();
            if t.is_empty() && event.kind == EventKind::Gift {
                event.reward_title.trim().to_string()
            } else {
                t.to_string()
            }
        };
        Entry {
            id: event.id.clone(),
            session_id: self.active_session_id(),
            created_at: Some(ts),
            updated_at: Some(Utc::now()),
            platform: event.platform.clone(),
            channel: event.channel.clone(),
            stream_id: event.stream_id.clone(),
            stream_title: event.stream_title.clone(),
            stream_orientation: event.stream_orientation.clone(),
            kind: event.kind.as_str().to_string(),
            is_paid_or_event: event.is_paid_or_event(),
            is_action: event.is_action,
            user_id: event.user_id.clone(),
            user_name: event.user_name.clone(),
            display_name,
            avatar_url: event.avatar_url.trim().to_string(),
            user_color: normalize_hex_color(&event.user_color),
            roles: event.roles.clone(),
            raw_text: raw_text.to_string(),
            emotes: raw_emotes.to_vec(),
            translated_text: event.translated_text.clone(),
            source_lang: event.source_lang.clone(),
            spoken_text: spoken_text.to_string(),
            voice_id: voice_id.to_string(),
            speed,
            amount: event.amount,
            unit_amount: event.unit_amount,
            currency: event.currency.clone(),
            item_name,
            sub_tier: event.sub_tier.clone(),
            recipient: event.recipient.clone(),
            reward_id: event.reward_id.clone(),
            reward_title: event.reward_title.clone(),
            months: event.months,
            count: event.count,
            passed_filters,
            spoken: false,
            outcome,
            outcome_detail: detail.to_string(),
        }
    }

    pub(crate) fn record_event_log(&self, entry: &Entry) {
        if let Some(elog) = self.event_logger() {
            let _ = elog.append(entry);
        }
    }

    pub(crate) fn is_secondary_twitch_bot(&self, event: &Event) -> bool {
        if !event.platform.eq_ignore_ascii_case("twitch") {
            return false;
        }
        if !self.inner.twitch_bot_oauth.has_token() {
            return false;
        }
        let (bot_uid, bot_login, _) = self.inner.twitch_bot_oauth.stored_user();
        let uid = bot_uid.trim();
        if !uid.is_empty() && event.user_id.trim() == uid {
            return true;
        }
        let login = bot_login.trim().trim_start_matches('@');
        !login.is_empty()
            && event
                .user_name
                .trim()
                .trim_start_matches('@')
                .eq_ignore_ascii_case(login)
    }

    pub fn should_ignore_for_bots_or_viewers(&self, event: &Event, cfg: &Config) -> bool {
        if !cfg.viewers.is_empty() {
            if let Some(v) = tc_config::lookup_viewer(
                &cfg.viewers,
                &event.platform,
                &event.user_id,
                &event.user_name,
            ) {
                if v.allowed {
                    return false;
                }
                if v.ignored {
                    return true;
                }
            }
        }
        if let Some(ref m) = self.inner.bots {
            if m.should_ignore(event, cfg) {
                return true;
            }
        }
        if self.is_secondary_twitch_bot(event) {
            return true;
        }
        if self.inner.bots.is_none() {
            return event.is_bot_signal;
        }
        false
    }

    fn sync_and_enrich_follower_role(&self, event: &mut Event) {
        let plat = event.platform.trim().to_lowercase();
        let ch = event.channel.trim().to_string();
        if plat.is_empty()
            || ch.is_empty()
            || (event.user_id.is_empty() && event.user_name.is_empty())
        {
            return;
        }
        if event.kind == EventKind::Follow {
            match plat.as_str() {
                "twitch" => self
                    .inner
                    .twitch_connector
                    .mark_user_following(&event.user_id, &event.user_name),
                "kick" => self
                    .inner
                    .kick_connector
                    .mark_user_following(&ch, &event.user_name),
                _ => {}
            }
            if !event
                .roles
                .iter()
                .any(|r| r.eq_ignore_ascii_case("follower"))
            {
                event.roles.push("follower".to_string());
            }
            return;
        }
        if plat != "twitch" && plat != "kick" {
            return;
        }
        if event
            .roles
            .iter()
            .any(|r| r.eq_ignore_ascii_case("follower"))
        {
            return;
        }
        if self.should_ignore_for_bots_or_viewers(event, &self.config_snapshot()) {
            return;
        }

        let is_fol = match plat.as_str() {
            "twitch" if self.inner.twitch_connector.can_check_followers() => {
                let tw = self.inner.twitch_connector.clone();
                let uid = event.user_id.clone();
                let uname = event.user_name.clone();
                run_sync(self.inner.rt_handle.as_ref(), async move {
                    tw.check_user_following(&uid, &uname).await.unwrap_or(false)
                })
            }
            "kick" if self.inner.kick_connector.can_check_followers() => {
                let kk = self.inner.kick_connector.clone();
                let ch_c = ch.clone();
                let uname = event.user_name.clone();
                run_sync(self.inner.rt_handle.as_ref(), async move {
                    kk.check_user_following(&ch_c, &uname)
                        .await
                        .map(|(ok, _)| ok)
                        .unwrap_or(false)
                })
            }
            _ => false,
        };
        if is_fol {
            event.roles.push("follower".to_string());
        }
    }

    pub fn dispatch_event(&self, event: &mut Event) -> Result<(), String> {
        let cfg = self.config();
        if event.id.is_empty() {
            let seq = self.inner.event_seq.fetch_add(1, Ordering::Relaxed) + 1;
            event.id = format!("ev-{}-{seq}", Utc::now().timestamp_nanos_opt().unwrap_or(0));
        }
        if event.timestamp.timestamp_nanos_opt().unwrap_or(0) == 0 {
            event.timestamp = Utc::now();
        }
        if event.kind.as_str().is_empty() {
            event.kind = EventKind::Message;
        }
        if event.channel.is_empty() {
            if let Some(p_cfg) = cfg.platforms.get(&event.platform) {
                if !p_cfg.account_name.is_empty() {
                    event.channel = p_cfg.account_name.clone();
                }
            }
        }
        if event.channel.is_empty() && event.platform.eq_ignore_ascii_case("twitch") {
            let (_, login, _) = self.inner.twitch_oauth.stored_user();
            if !login.is_empty() {
                event.channel = login;
            }
        }

        self.sync_and_enrich_follower_role(event);

        let ignored_or_bot = self.should_ignore_for_bots_or_viewers(event, &cfg);
        if !ignored_or_bot && (event.kind == EventKind::Message || event.is_paid_or_event()) {
            let chatter = if event.display_name.trim().is_empty() {
                event.user_name.trim()
            } else {
                event.display_name.trim()
            };
            if !chatter.is_empty() {
                self.record_recent_stt_chatter(chatter);
            }
        }

        let (raw_text, raw_emotes) = format_event_log_raw_text_and_emotes(event);
        let mut consumed_by_bot = false;
        self.touch_bot_stream_activity_throttled();
        if let Some(bot) = self.bot_engine() {
            let mut ev_copy = event.clone();
            ev_copy.is_bot_signal = ignored_or_bot;
            consumed_by_bot = bot.on_event(&ev_copy);
        }
        if let Some(sb) = self.streamerbot_server() {
            if sb.is_active() {
                let mut ev_copy = event.clone();
                ev_copy.is_bot_signal = ignored_or_bot;
                sb.broadcast_chat_event(&ev_copy);
            }
        }
        if let Some(pm) = self.plugin_manager() {
            let mut ev_copy = event.clone();
            ev_copy.is_bot_signal = ignored_or_bot;
            pm.dispatch_stream_event_with_state(
                &ev_copy,
                self.effective_stream_session_id(),
                self.is_stream_live(),
            );
        }

        if event.kind == EventKind::Like {
            let like_enabled = cfg
                .platforms
                .get(&event.platform)
                .and_then(|p| p.notifications.get(EventKind::Like.as_str()))
                .is_some_and(|n| n.enabled);
            if event.platform.eq_ignore_ascii_case("tiktok") {
                let emit_feed = !ignored_or_bot
                    && !like_enabled
                    && cfg.websocket.chat_overlay_show_tiktok_likes_feed;
                self.inner.tiktok_likes.record_like(event, emit_feed);
            }
            if !like_enabled {
                return Ok(());
            }
        }

        if consumed_by_bot {
            let entry = self.build_log_entry(
                event,
                &raw_text,
                &raw_emotes,
                "",
                "",
                0.0,
                false,
                EventOutcome::DroppedBotCommand,
                "Handled and consumed by bot command or trigger",
            );
            self.record_event_log(&entry);
            return Ok(());
        }

        if ignored_or_bot {
            let entry = self.build_log_entry(
                event,
                &raw_text,
                &raw_emotes,
                "",
                "",
                0.0,
                false,
                EventOutcome::DroppedBot,
                "Ignored by bot matcher or viewer blocklist",
            );
            self.record_event_log(&entry);
            return Ok(());
        }

        if should_ignore_broadcaster(event, &cfg) {
            let entry = self.build_log_entry(
                event,
                &raw_text,
                &raw_emotes,
                "",
                "",
                0.0,
                false,
                EventOutcome::DroppedBot,
                "Ignored broadcaster self-chat",
            );
            self.record_event_log(&entry);
            return Ok(());
        }

        if let Some(p_cfg) = cfg.platforms.get(&event.platform) {
            if event.kind != EventKind::Message {
                if let Some(notif) = p_cfg.notifications.get(event.kind.as_str()) {
                    if !notif.enabled {
                        let entry = self.build_log_entry(
                            event,
                            &raw_text,
                            &raw_emotes,
                            "",
                            "",
                            0.0,
                            false,
                            EventOutcome::DroppedDisabled,
                            &format!("Notification kind {:?} disabled", event.kind.as_str()),
                        );
                        self.record_event_log(&entry);
                        return Ok(());
                    }
                    if event.kind == EventKind::Redemption {
                        let target_reward = p_cfg.custom_reward_id.trim();
                        if !target_reward.is_empty()
                            && !event.reward_id.trim().eq_ignore_ascii_case(target_reward)
                            && !event
                                .reward_title
                                .trim()
                                .eq_ignore_ascii_case(target_reward)
                        {
                            let entry = self.build_log_entry(
                                event,
                                &raw_text,
                                &raw_emotes,
                                "",
                                "",
                                0.0,
                                false,
                                EventOutcome::DroppedDisabled,
                                &format!(
                                    "Reward {:?} does not match designated reward filter {:?}",
                                    event.reward_title, target_reward
                                ),
                            );
                            self.record_event_log(&entry);
                            return Ok(());
                        }
                    }
                    if notif.threshold > 0.0 {
                        let val = if matches!(
                            event.kind,
                            EventKind::Raid
                                | EventKind::OutgoingRaid
                                | EventKind::GiftSub
                                | EventKind::WatchStreak
                        ) || (matches!(
                            event.kind,
                            EventKind::Gift | EventKind::BitsBadgeTier
                        ) && event.amount == 0.0)
                        {
                            event.count as f64
                        } else {
                            event.amount
                        };
                        if val < notif.threshold {
                            let entry = self.build_log_entry(
                                event,
                                &raw_text,
                                &raw_emotes,
                                "",
                                "",
                                0.0,
                                false,
                                EventOutcome::DroppedThreshold,
                                &format!("Below threshold ({val:.2} < {:.2})", notif.threshold),
                            );
                            self.record_event_log(&entry);
                            return Ok(());
                        }
                    }
                    if !notif.voice.is_empty() && event.voice_override.is_empty() {
                        event.voice_override = notif.voice.clone();
                    }
                }
            } else {
                let (should_speak, stripped_text) =
                    evaluate_read_rules(Some(event), &p_cfg.read_rules);
                if !should_speak {
                    let entry = self.build_log_entry(
                        event,
                        &raw_text,
                        &raw_emotes,
                        "",
                        "",
                        0.0,
                        false,
                        EventOutcome::DroppedReadRules,
                        "Rejected by platform read rules",
                    );
                    self.record_event_log(&entry);
                    return Ok(());
                }
                if !stripped_text.is_empty() {
                    let orig_trim_right = event.text.trim_end();
                    let prefix_runes = orig_trim_right
                        .chars()
                        .count()
                        .saturating_sub(stripped_text.chars().count())
                        as i32;
                    let max_len = stripped_text.chars().count() as i32;
                    event.text = stripped_text;
                    if prefix_runes > 0 && !event.emote_spans.is_empty() {
                        event.emote_spans = shift_emote_spans(
                            &event.emote_spans,
                            -(prefix_runes as isize),
                            (max_len >= 0).then_some(max_len as usize),
                        );
                    }
                }
            }
        }

        if event.kind == EventKind::Message {
            let (mention_mode, allow_broadcaster, play_alert_on_ignored) =
                cfg.effective_mention_rules(&event.platform);
            let mut broadcaster = event.channel.clone();
            if broadcaster.is_empty() {
                if let Some(p_cfg) = cfg.platforms.get(&event.platform) {
                    broadcaster = p_cfg.account_name.clone();
                }
            }
            if broadcaster.is_empty() && event.platform.eq_ignore_ascii_case("twitch") {
                let (_, login, _) = self.inner.twitch_oauth.stored_user();
                broadcaster = login;
            }
            if should_ignore_mention_or_reply(
                Some(event),
                mention_mode,
                allow_broadcaster,
                &broadcaster,
            ) {
                let entry = self.build_log_entry(
                    event,
                    &raw_text,
                    &raw_emotes,
                    "",
                    "",
                    0.0,
                    false,
                    EventOutcome::DroppedReadRules,
                    "Ignored @mention or reply",
                );
                self.record_event_log(&entry);
                if play_alert_on_ignored {
                    let _ = self.play_cooldown_alert_sound();
                }
                return Ok(());
            }
        }

        if cfg.effective_translation_enabled(&event.platform) && !event.text.trim().is_empty() {
            let (should_trans, detected_lang, probe_text) = should_translate_with_options(
                &event.text,
                &event.emote_spans,
                &DetectOptions {
                    target_lang: cfg.translation.target_lang.clone(),
                    min_confidence: cfg.translation.min_confidence,
                    ignore_phrases: cfg.translation.ignore_phrases.clone(),
                },
            );
            if should_trans {
                let chain = self.build_translation_chain(&cfg);
                let mut chat_timeout = DEFAULT_TRANSLATE_TIMEOUT;
                for opt in &chain {
                    match tc_config::normalize_translation_provider(&opt.provider) {
                        tc_config::TRANSLATION_PROVIDER_REMOTE
                        | tc_config::TRANSLATION_PROVIDER_OLLAMA
                        | tc_config::TRANSLATION_PROVIDER_LIBRETRANSLATE => {
                            chat_timeout = Duration::from_secs(15);
                            break;
                        }
                        _ => {}
                    }
                }
                let tr = self.translator();
                let target_lang = cfg.translation.target_lang.clone();
                let routing_mode = cfg.translation.routing_mode.clone();
                let det_c = detected_lang.clone();
                let probe_c = probe_text.clone();
                let res_opt = run_sync(self.inner.rt_handle.as_ref(), async move {
                    tokio::time::timeout(
                        chat_timeout,
                        tr.translate_chain(&probe_c, &target_lang, &det_c, &routing_mode, &chain),
                    )
                    .await
                });
                if let Ok(Ok(res)) = res_opt {
                    let translated = res.translated_text.trim();
                    if !translated.is_empty() && !translated.eq_ignore_ascii_case(probe_text.trim())
                    {
                        let src_lang = if res.source_lang.is_empty() || res.source_lang == "auto" {
                            detected_lang
                        } else {
                            res.source_lang
                        };
                        event.source_lang = src_lang;
                        event.text = translated.to_string();
                        event.emote_spans.clear();
                        let (trans_log_text, _) = format_event_log_raw_text_and_emotes(event);
                        event.translated_text = trans_log_text;
                    }
                }
            }
        }

        let chat_rules = cfg.effective_chat_rules(&event.platform);
        let speak_emotes = chat_rules.speak_emotes;
        let dedup_emotes = chat_rules.deduplicate_emotes;
        let max_dup_words = chat_rules.max_duplicate_words;
        let strip_emote_prefixes = cfg.effective_strip_emote_prefixes(&event.platform);
        let (strip_zalgo, strip_ascii_art, copypasta_window_sec) =
            cfg.effective_anti_spam_rules(&event.platform);
        let blocked_words = effective_blocked_words(
            cfg.safety.block_default_bad_words,
            &cfg.safety.blocked_words,
        );

        if !event.text.is_empty() {
            let spans_for_sanitize = if event.kind == EventKind::Gift
                && (event
                    .text
                    .trim()
                    .eq_ignore_ascii_case(event.item_name.trim())
                    || event
                        .text
                        .trim()
                        .eq_ignore_ascii_case(event.reward_title.trim()))
            {
                Vec::new()
            } else {
                event.emote_spans.clone()
            };
            event.text = self.inner.sanitizer.sanitize_with_options(
                &event.text,
                &SanitizeOptions {
                    platform: event.platform.clone(),
                    emote_spans: spans_for_sanitize,
                    speak_emotes,
                    deduplicate_emotes: dedup_emotes,
                    strip_emote_prefixes,
                    max_duplicate_words: max_dup_words,
                    blocked_words: blocked_words.clone(),
                    strip_zalgo,
                    strip_ascii_art,
                },
            );
            event.emote_spans.clear();
            if event.text.is_empty() && event.kind == EventKind::Message {
                let entry = self.build_log_entry(
                    event,
                    &raw_text,
                    &raw_emotes,
                    "",
                    "",
                    0.0,
                    false,
                    EventOutcome::DroppedSanitized,
                    "Sanitized to empty text (emotes or blocked words)",
                );
                self.record_event_log(&entry);
                return Ok(());
            }
            if event.kind == EventKind::Message
                && !event.is_paid_or_event()
                && copypasta_window_sec > 0
                && self.inner.copypasta.is_duplicate(
                    &event.platform,
                    &event.text,
                    chrono::Duration::seconds(copypasta_window_sec as i64),
                    event.timestamp,
                )
            {
                let entry = self.build_log_entry(
                    event,
                    &raw_text,
                    &raw_emotes,
                    "",
                    "",
                    0.0,
                    false,
                    EventOutcome::DroppedSanitized,
                    "Duplicate copypasta suppressed",
                );
                self.record_event_log(&entry);
                return Ok(());
            }
        }

        let mut resolved = self
            .inner
            .router
            .resolve_with_options(Some(event), Some(&cfg), false);
        if resolved.text.is_empty() {
            let entry = self.build_log_entry(
                event,
                &raw_text,
                &raw_emotes,
                "",
                "",
                0.0,
                false,
                EventOutcome::DroppedSanitized,
                "Resolved template text is empty",
            );
            self.record_event_log(&entry);
            return Ok(());
        }

        let mut sanitized_text = self.inner.sanitizer.sanitize_with_options(
            &resolved.text,
            &SanitizeOptions {
                speak_emotes: true,
                deduplicate_emotes: false,
                max_duplicate_words: 0,
                blocked_words,
                ..Default::default()
            },
        );
        if sanitized_text.is_empty() {
            let entry = self.build_log_entry(
                event,
                &raw_text,
                &raw_emotes,
                "",
                "",
                0.0,
                false,
                EventOutcome::DroppedSanitized,
                "Formatted speech text sanitized to empty",
            );
            self.record_event_log(&entry);
            return Ok(());
        }

        if let Some(pm) = self.plugin_manager() {
            let res = pm.invoke_before_tts(
                &tc_pluginhost::CancelToken::new().with_timeout(Duration::from_millis(500)),
                event,
                &sanitized_text,
                &resolved.voice_id,
                resolved.speed,
                self.effective_stream_session_id(),
                self.is_stream_live(),
            );
            if res.consume {
                let entry = self.build_log_entry(
                    event,
                    &raw_text,
                    &raw_emotes,
                    &res.final_text,
                    &res.final_voice,
                    res.final_speed,
                    false,
                    EventOutcome::DroppedBotCommand,
                    "Consumed by BeforeTTS plugin middleware",
                );
                self.record_event_log(&entry);
                return Ok(());
            }
            sanitized_text = res.final_text;
            resolved.voice_id = res.final_voice;
            resolved.speed = res.final_speed;
        }

        if !cfg.tts.enabled {
            let entry = self.build_log_entry(
                event,
                &raw_text,
                &raw_emotes,
                &sanitized_text,
                &resolved.voice_id,
                resolved.speed,
                true,
                EventOutcome::TtsDisabled,
                "TTS disabled in settings",
            );
            self.record_event_log(&entry);
            self.notify_event_dispatched(event, &raw_text, &raw_emotes, &resolved.voice_id);
            return Ok(());
        }

        self.evaluate_idle_state();
        if !self.is_tts_speaking_active() {
            let mode = normalize_tts_output_mode(&cfg.tts.output_mode);
            let reason = if mode == TTS_MODE_AUTO_IDLE {
                "TTS paused while user is active at computer (Auto-AFK mode)"
            } else {
                "TTS output mode set to Always Off"
            };
            let entry = self.build_log_entry(
                event,
                &raw_text,
                &raw_emotes,
                &sanitized_text,
                &resolved.voice_id,
                resolved.speed,
                true,
                EventOutcome::TtsDisabled,
                reason,
            );
            self.record_event_log(&entry);
            let _ = self.play_alert_sound(false);
            self.notify_event_dispatched(event, &raw_text, &raw_emotes, &resolved.voice_id);
            return Ok(());
        }

        let priority = if event.is_paid_or_event() { 0 } else { 1 };
        let entry = self.build_log_entry(
            event,
            &raw_text,
            &raw_emotes,
            &sanitized_text,
            &resolved.voice_id,
            resolved.speed,
            true,
            EventOutcome::Queued,
            "",
        );
        self.record_event_log(&entry);

        let spatial_pos = if cfg.audio.spatial_audio.enabled && !self.is_panicked() {
            self.inner
                .router
                .assign_chatter_position(Some(event), Some(&cfg))
                .map(|seat| {
                    let (az, el, dist) = seat.position_at_distance(
                        cfg.audio.spatial_audio.stage_width_deg,
                        cfg.audio.spatial_audio.distance_m,
                    );
                    SpatialPosition {
                        azimuth_deg: az,
                        elevation_deg: el,
                        distance_m: dist,
                    }
                })
        } else {
            None
        };

        let item = QueueItem {
            id: event.id.clone(),
            event: Some(event.clone()),
            text: sanitized_text,
            voice_id: resolved.voice_id.clone(),
            speed: resolved.speed,
            pitch: resolved.pitch,
            enqueued_at: None,
            priority,
            output_id: String::new(),
            spatial: spatial_pos,
            is_alert_template: false,
        };
        self.inner.queue.enqueue(item).map_err(|e| e.to_string())?;
        if !self.is_panicked() {
            self.inner.router.record_spoken(Some(event), Some(&cfg));
            self.inner
                .router
                .record_chatter_voice(Some(event), &resolved.voice_id);
        }
        self.notify_event_dispatched(event, &raw_text, &raw_emotes, &resolved.voice_id);
        Ok(())
    }

    fn notify_event_dispatched(
        &self,
        event: &Event,
        raw_text: &str,
        raw_emotes: &[EmoteSpan],
        voice_id: &str,
    ) {
        let cb = self.inner.state.read().on_event_dispatched.clone();
        if let Some(f) = cb {
            let mut ev_copy = event.clone();
            if !raw_text.is_empty() {
                ev_copy.text = raw_text.to_string();
            }
            ev_copy.emote_spans = raw_emotes.to_vec();
            let v = voice_id.to_string();
            std::thread::spawn(move || f(ev_copy, v));
        }
    }

    pub fn dispatch_moderation(&self, mod_event: &ModerationEvent) {
        if let Some(sb) = self.streamerbot_server() {
            if sb.is_active() {
                sb.broadcast_moderation_event(mod_event);
            }
        }
        if let Some(pm) = self.plugin_manager() {
            pm.dispatch_moderation_event(mod_event);
        }
        let cfg = self.config();
        let ch = if mod_event.channel.is_empty() {
            cfg.platforms
                .get(&mod_event.platform)
                .map(|p| p.account_name.clone())
                .unwrap_or_default()
        } else {
            mod_event.channel.clone()
        };
        let ts = if mod_event.timestamp.timestamp_nanos_opt().unwrap_or(0) != 0 {
            mod_event.timestamp
        } else {
            Utc::now()
        };
        let mut detail = mod_event.action.as_str().to_string();
        if !mod_event.target_message_id.is_empty() {
            detail.push_str(&format!(" (msg={})", mod_event.target_message_id));
        }
        if !mod_event.target_user_id.is_empty() {
            detail.push_str(&format!(" (user={})", mod_event.target_user_id));
        }
        let seq = self.inner.event_seq.fetch_add(1, Ordering::Relaxed) + 1;
        let entry = Entry {
            id: format!("mod-{}-{seq}", ts.timestamp_nanos_opt().unwrap_or(0)),
            created_at: Some(ts),
            updated_at: Some(ts),
            platform: mod_event.platform.clone(),
            channel: ch,
            kind: "moderation".to_string(),
            is_paid_or_event: false,
            user_id: mod_event.target_user_id.clone(),
            user_name: mod_event.target_user_id.clone(),
            display_name: mod_event.target_user_id.clone(),
            raw_text: format!("Moderation action: {}", mod_event.action.as_str()),
            passed_filters: false,
            spoken: false,
            outcome: EventOutcome::ModerationEvent,
            outcome_detail: detail,
            ..Default::default()
        };
        self.record_event_log(&entry);
        self.inner.router.reset_speaker();

        match mod_event.action {
            ModerationAction::DeleteMessage => {
                self.inner
                    .queue
                    .cancel_message(&mod_event.target_message_id);
            }
            ModerationAction::BanUser => {
                self.inner
                    .queue
                    .cancel_user(&mod_event.platform, &mod_event.target_user_id);
            }
            ModerationAction::ClearChat => {
                self.inner
                    .queue
                    .cancel_all_for_platform(&mod_event.platform);
            }
        }
    }

    pub fn play_sound_file(&self, path: &str) -> Result<(), String> {
        run_sync(self.inner.rt_handle.as_ref(), {
            let s = self.clone();
            let p = path.to_string();
            async move {
                s.play_sound_file_with_options(&p, 1.0, false)
                    .await
                    .map(|_| ())
            }
        })
    }

    pub async fn play_sound_file_with_options(
        &self,
        path: &str,
        volume: f32,
        finish_before_continuing: bool,
    ) -> Result<f64, String> {
        self.play_sound_with_options("", "", path, volume, finish_before_continuing)
            .await
    }

    pub fn connected_outbound_chat_platforms(&self) -> Vec<String> {
        let mut out = Vec::new();
        let tw_st = self.inner.twitch_connector.status();
        if matches!(
            tw_st,
            TwitchStatus::Connected | TwitchStatus::WaitingForStream
        ) {
            out.push("twitch".to_string());
        }
        if self.inner.youtube_connector.status() == YouTubeStatus::Connected {
            out.push("youtube".to_string());
        }
        let kk_st = self.inner.kick_connector.status();
        if matches!(kk_st, KickStatus::Connected | KickStatus::WaitingForStream) {
            out.push("kick".to_string());
        }
        if self.is_tiktok_outbound_chat_ready() {
            out.push("tiktok".to_string());
        }
        out
    }

    pub async fn send_platform_chat(
        &self,
        platform: &str,
        _channel: &str,
        text: &str,
        reply_to_msg_id: &str,
        as_announcement: bool,
        send_as: &str,
    ) -> Result<(), String> {
        match platform.trim().to_lowercase().as_str() {
            "twitch" => {
                if as_announcement {
                    self.inner
                        .twitch_connector
                        .send_announcement_as(text, "", send_as)
                        .await
                        .map_err(|e| e.to_string())
                } else {
                    self.inner
                        .twitch_connector
                        .send_chat_message_as(text, reply_to_msg_id, send_as)
                        .await
                        .map_err(|e| e.to_string())
                }
            }
            "youtube" => self
                .inner
                .youtube_connector
                .send_chat_message(text)
                .await
                .map_err(|e| e.to_string()),
            "kick" => self
                .inner
                .kick_connector
                .send_chat_message(text, reply_to_msg_id)
                .await
                .map_err(|e| e.to_string()),
            "tiktok" => self
                .inner
                .tiktok_connector
                .send_chat_message(text)
                .await
                .map_err(|e| e.to_string()),
            other => Err(format!("unsupported outbound chat platform {other:?}")),
        }
    }

    pub(crate) fn is_test_build() -> bool {
        cfg!(test)
    }

    #[allow(dead_code)]
    pub(crate) fn default_ws_addr(&self) -> String {
        format!("{DEFAULT_STREAMER_BOT_HOST}:{DEFAULT_STREAMER_BOT_PORT}")
    }
}

impl PlatformHost for Session {
    fn twitch_connector(&self) -> TwitchConnector {
        self.twitch_connector()
    }
    fn kick_connector(&self) -> KickConnector {
        self.kick_connector()
    }
    fn youtube_connector(&self) -> YouTubeConnector {
        self.youtube_connector()
    }
    fn tiktok_connector(&self) -> TikTokConnector {
        self.tiktok_connector()
    }
    fn twitch_oauth(&self) -> TwitchOAuth {
        self.twitch_oauth()
    }
    fn twitch_bot_oauth(&self) -> TwitchOAuth {
        self.twitch_bot_oauth()
    }
    fn kick_oauth(&self) -> KickOAuth {
        self.kick_oauth()
    }
    fn youtube_oauth(&self) -> YouTubeOAuth {
        self.youtube_oauth()
    }
}

pub(crate) fn session_matches_platform_channel(
    sess: &StreamSession,
    stored_ident: &str,
    platform: &str,
    channel: &str,
) -> bool {
    if !stored_ident.is_empty() {
        return stream_identity_matches(stored_ident, platform, channel);
    }
    if sess.platforms.len() != 1 || sess.channels.len() > 1 {
        return false;
    }
    if !sess.platforms[0]
        .trim()
        .eq_ignore_ascii_case(platform.trim())
    {
        return false;
    }
    if sess.channels.is_empty() {
        return channel.trim().is_empty();
    }
    let sess_chan = sess.channels[0].trim();
    if sess_chan.is_empty() {
        return channel.trim().is_empty();
    }
    normalize_stream_identity(platform, sess_chan) == normalize_stream_identity(platform, channel)
}

fn shift_spans_unchecked(spans: &[EmoteSpan], delta_runes: i32) -> Vec<EmoteSpan> {
    spans
        .iter()
        .cloned()
        .map(|mut sp| {
            sp.start = (sp.start as i32 + delta_runes).max(0) as usize;
            sp.end = (sp.end as i32 + delta_runes).max(0) as usize;
            sp
        })
        .collect()
}

pub(crate) fn format_log_currency_amount(amount: f64, currency: &str) -> String {
    let cur = currency.trim();
    let amt_str = if (amount - (amount as i64 as f64)).abs() < f64::EPSILON {
        format!("{amount:.0}")
    } else {
        format!("{amount:.2}")
    };
    if cur.is_empty() {
        amt_str
    } else {
        format!("{amt_str} {cur}")
    }
}

pub(crate) fn format_event_log_raw_text_and_emotes(event: &Event) -> (String, Vec<EmoteSpan>) {
    let raw_emotes = event.emote_spans.clone();
    let mut msg = event.text.trim().to_string();

    match event.kind {
        EventKind::Follow => {
            if !msg.is_empty() {
                (msg, raw_emotes)
            } else {
                ("Followed the channel".to_string(), Vec::new())
            }
        }
        EventKind::Sub => {
            if !msg.is_empty() {
                let prefix = "Subscribed: ";
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                ("Subscribed".to_string(), Vec::new())
            }
        }
        EventKind::Resub => {
            let months = if event.months > 0 { event.months } else { 1 };
            if !msg.is_empty() {
                let prefix = format!("Resubscribed ({months} months): ");
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                (format!("Resubscribed ({months} months)"), Vec::new())
            }
        }
        EventKind::GiftSub => {
            if !msg.is_empty() {
                return (msg, raw_emotes);
            }
            let count = if event.count > 0 { event.count } else { 1 };
            let recipient = event.recipient.trim();
            if !recipient.is_empty() {
                if count == 1 {
                    (format!("Gifted a subscription to {recipient}"), Vec::new())
                } else {
                    (
                        format!("Gifted {count} subscriptions to {recipient}"),
                        Vec::new(),
                    )
                }
            } else {
                (format!("Gifted {count} subscriptions"), Vec::new())
            }
        }
        EventKind::GiftRedemption => {
            if !msg.is_empty() {
                return (msg, raw_emotes);
            }
            let gifter = event.recipient.trim();
            if !gifter.is_empty() {
                (
                    format!("Received a gift membership from {gifter}"),
                    Vec::new(),
                )
            } else {
                ("Received a gift membership".to_string(), Vec::new())
            }
        }
        EventKind::SubUpgrade => {
            let base = {
                let item = event.item_name.trim();
                if !item.is_empty() {
                    item.to_string()
                } else if !event.recipient.trim().is_empty() {
                    format!(
                        "Paid forward a gift subscription to {}",
                        event.recipient.trim()
                    )
                } else if !event.sub_tier.trim().is_empty() {
                    format!("Upgraded to a {} subscription", event.sub_tier.trim())
                } else {
                    "Upgraded subscription".to_string()
                }
            };
            if !msg.is_empty() && !msg.eq_ignore_ascii_case(&base) {
                let prefix = format!("{base}: ");
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                (base, Vec::new())
            }
        }
        EventKind::WatchStreak => {
            let streak = if event.count > 0 { event.count } else { 1 };
            let base = if event.amount > 0.0 {
                format!(
                    "Shared a {streak}-stream watch streak (+{:.0} pts)",
                    event.amount
                )
            } else {
                format!("Shared a {streak}-stream watch streak")
            };
            if !msg.is_empty() {
                let prefix = format!("{base}: ");
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                (base, Vec::new())
            }
        }
        EventKind::Cheer => {
            if !msg.is_empty() {
                (msg, raw_emotes)
            } else {
                (format!("Cheered {:.0} bits", event.amount), Vec::new())
            }
        }
        EventKind::BitsBadgeTier => {
            let bits = if event.amount > 0.0 {
                event.amount
            } else {
                event.count as f64
            };
            let base = format!("Unlocked the {bits:.0} bits badge");
            if !msg.is_empty() {
                let prefix = format!("{base}: ");
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                (base, Vec::new())
            }
        }
        EventKind::Raid | EventKind::OutgoingRaid => {
            if !msg.is_empty() {
                return (msg, raw_emotes);
            }
            let count = if event.count > 0 { event.count } else { 1 };
            if event.kind == EventKind::OutgoingRaid {
                let target = if !event.display_name.trim().is_empty() {
                    event.display_name.trim()
                } else {
                    event.user_name.trim()
                };
                if !target.is_empty() {
                    (format!("Raided {target} with {count} viewers"), Vec::new())
                } else {
                    (format!("Outgoing raid with {count} viewers"), Vec::new())
                }
            } else {
                (format!("Raided with {count} viewers"), Vec::new())
            }
        }
        EventKind::Redemption => {
            let reward = if !event.reward_title.trim().is_empty() {
                event.reward_title.trim()
            } else if !event.reward_id.trim().is_empty() {
                event.reward_id.trim()
            } else {
                "Channel Point Reward"
            };
            if !msg.is_empty() {
                let prefix = format!("[{reward}] ");
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                (format!("Redeemed {reward}"), Vec::new())
            }
        }
        EventKind::SuperChat => {
            let amt = format_log_currency_amount(event.amount, &event.currency);
            if !msg.is_empty() {
                let prefix = format!("Super Chat ({amt}): ");
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                (format!("Super Chat ({amt})"), Vec::new())
            }
        }
        EventKind::SuperSticker => {
            let amt = format_log_currency_amount(event.amount, &event.currency);
            let base = format!("Super Sticker ({amt})");
            if let Some(first) = raw_emotes.first() {
                if !first.url.trim().is_empty() {
                    let name = if !event.item_name.trim().is_empty() {
                        event.item_name.trim()
                    } else if !first.name.trim().is_empty() {
                        first.name.trim()
                    } else {
                        "Super Sticker"
                    };
                    let token = format!(":{name}:");
                    let start = base.chars().count() + 1;
                    let mut sp = first.clone();
                    sp.start = start;
                    sp.end = start + token.chars().count();
                    sp.name = name.to_string();
                    return (format!("{base} {token}"), vec![sp]);
                }
            }
            (base, Vec::new())
        }
        EventKind::Gift => {
            let gift_name = if !event.item_name.trim().is_empty() {
                event.item_name.trim().to_string()
            } else if !event.reward_title.trim().is_empty() {
                event.reward_title.trim().to_string()
            } else if !msg.is_empty() {
                msg.clone()
            } else {
                "Gift".to_string()
            };
            if msg.eq_ignore_ascii_case(&gift_name) {
                msg.clear();
            }
            if event.platform.eq_ignore_ascii_case("youtube")
                || event.currency.eq_ignore_ascii_case("Jewels")
                || event.currency.eq_ignore_ascii_case("Jewel")
            {
                let base = if event.amount > 0.0 {
                    format!("Sent {gift_name} ({:.0} Jewels)", event.amount)
                } else {
                    format!("Sent {gift_name}")
                };
                if let Some(first) = raw_emotes.first() {
                    if !first.url.trim().is_empty() {
                        let token = format!(":{gift_name}:");
                        let start = base.chars().count() + 1;
                        let mut sp = first.clone();
                        sp.start = start;
                        sp.end = start + token.chars().count();
                        sp.name = gift_name;
                        return (format!("{base} {token}"), vec![sp]);
                    }
                }
                return (base, Vec::new());
            }
            let count = if event.count > 0 {
                event.count
            } else if (event.amount as i32) > 0 {
                event.amount as i32
            } else {
                1
            };
            if !msg.is_empty() {
                let prefix = format!("Sent {count} {gift_name}: ");
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                let base = format!("Sent {count} {gift_name}");
                if let Some(first) = raw_emotes.first() {
                    if !first.url.trim().is_empty() {
                        let token = format!(":{gift_name}:");
                        let start = base.chars().count() + 1;
                        let mut sp = first.clone();
                        sp.start = start;
                        sp.end = start + token.chars().count();
                        sp.name = gift_name;
                        return (format!("{base} {token}"), vec![sp]);
                    }
                }
                (base, Vec::new())
            }
        }
        EventKind::CharityDonation => {
            let amt = format_log_currency_amount(event.amount, &event.currency);
            let charity = if !event.reward_title.trim().is_empty() {
                event.reward_title.trim()
            } else {
                event.item_name.trim()
            };
            let base = if !charity.is_empty() {
                format!("Donated {amt} to {charity}")
            } else {
                format!("Donated {amt}")
            };
            if !msg.is_empty() {
                let prefix = format!("{base}: ");
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                (base, Vec::new())
            }
        }
        EventKind::Announcement => {
            if !msg.is_empty() {
                let prefix = "[Announcement] ";
                (
                    format!("{prefix}{msg}"),
                    shift_spans_unchecked(&raw_emotes, prefix.chars().count() as i32),
                )
            } else {
                ("Announcement".to_string(), Vec::new())
            }
        }
        EventKind::Share => {
            if !msg.is_empty() {
                (msg, raw_emotes)
            } else {
                ("Shared the stream".to_string(), Vec::new())
            }
        }
        EventKind::Like => {
            if !msg.is_empty() {
                (msg, raw_emotes)
            } else {
                (format_tiktok_like_text(event.count), Vec::new())
            }
        }
        _ => (event.text.clone(), raw_emotes),
    }
}
