//! Core configuration schema, defaults, normalizers, effective rule resolvers,
//! and atomic persistence.
//!
//! Ported from Go `pkg/config/config.go`.

use crate::backup::create_pre_migration_config_backup;
use crate::bot::{
    default_bot_automation_config, is_false, is_zero_f32, is_zero_i32,
    normalize_bot_automation_config, BotAutomationConfig,
};
use crate::error::{ConfigError, Result};
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};
#[cfg(test)]
use std::path::Component;
use std::path::{Path, PathBuf};

pub const CURRENT_VERSION: i32 = 2;
pub(crate) const MAX_CONFIG_BACKUPS: usize = 5;

pub const DEFAULT_WINDOW_WIDTH: i32 = 1200;
pub const DEFAULT_WINDOW_HEIGHT: i32 = 820;
pub const MIN_WINDOW_WIDTH: i32 = 800;
pub const MIN_WINDOW_HEIGHT: i32 = 600;
pub const MAX_WINDOW_WIDTH: i32 = 7680;
pub const MAX_WINDOW_HEIGHT: i32 = 4320;

/// Minimum supported TTS pitch shift in semitones (-1 octave).
pub const MIN_PITCH_SEMITONES: f32 = -12.0;
/// Maximum supported TTS pitch shift in semitones (+1 octave).
pub const MAX_PITCH_SEMITONES: f32 = 12.0;

/// Clamps a TTS pitch shift in semitones to `[-12.0, +12.0]`, sanitizing NaN/Inf to `0.0`
/// and snapping near-zero values (`< 0.05` st) to `0.0`.
pub fn clamp_pitch_semitones(st: f32) -> f32 {
    if !st.is_finite() {
        return 0.0;
    }
    let clamped = st.clamp(MIN_PITCH_SEMITONES, MAX_PITCH_SEMITONES);
    if clamped > -0.05 && clamped < 0.05 {
        0.0
    } else {
        clamped
    }
}

pub const TIKTOK_LIKES_MODE_OFF: &str = "off";
pub const TIKTOK_LIKES_MODE_TICKER: &str = "ticker";
pub const TIKTOK_LIKES_MODE_FEED: &str = "feed";

/// Normalizes the OBS Chat Overlay TikTok likes display mode (`"off"`, `"ticker"`, `"feed"`).
pub fn normalize_chat_overlay_tiktok_likes_mode(raw: &str) -> &'static str {
    match raw.trim().to_ascii_lowercase().as_str() {
        TIKTOK_LIKES_MODE_TICKER | "popup" | "bottom" | "compact" => TIKTOK_LIKES_MODE_TICKER,
        TIKTOK_LIKES_MODE_FEED | "rows" | "chat" => TIKTOK_LIKES_MODE_FEED,
        _ => TIKTOK_LIKES_MODE_OFF,
    }
}

pub const TRANSLATION_PROVIDER_MYMEMORY: &str = "mymemory";
pub const TRANSLATION_PROVIDER_GOOGLE: &str = "google";
pub const TRANSLATION_PROVIDER_DEEPL: &str = "deepl";
pub const TRANSLATION_PROVIDER_LIBRETRANSLATE: &str = "libretranslate";
pub const TRANSLATION_PROVIDER_OLLAMA: &str = "ollama";
pub const TRANSLATION_PROVIDER_REMOTE: &str = "remote";

pub const TRANSLATION_ROUTING_PRIORITY: &str = "priority";
pub const TRANSLATION_ROUTING_ROUND_ROBIN: &str = "round_robin";

pub const DEFAULT_TRANSLATION_TARGET_LANG: &str = "en";
pub const DEFAULT_TRANSLATION_MIN_CONFIDENCE: f64 = 0.65;
pub const DEFAULT_LIBRETRANSLATE_URL: &str = "http://localhost:5000";
pub const DEFAULT_OLLAMA_URL: &str = "http://localhost:11434";
pub const DEFAULT_OLLAMA_MODEL: &str = "qwen2.5:3b";

/// Canonical ordered list of all supported translation provider IDs.
pub const ALL_TRANSLATION_PROVIDERS: &[&str] = &[
    TRANSLATION_PROVIDER_MYMEMORY,
    TRANSLATION_PROVIDER_GOOGLE,
    TRANSLATION_PROVIDER_DEEPL,
    TRANSLATION_PROVIDER_LIBRETRANSLATE,
    TRANSLATION_PROVIDER_OLLAMA,
];

/// TTS model families offloaded to remote workers by default (GPU-accelerated Kokoro).
pub const DEFAULT_REMOTE_TTS_MODELS: &[&str] = &["kokoro"];

/// Ordered list of canonical TTS model families configurable for remote offload.
pub const ALL_REMOTE_TTS_MODELS: &[&str] = &[
    "kokoro",
    "supertonic",
    "kitten_mini",
    "kitten_nano",
    "piper",
];

pub const DEFAULT_WEBSOCKET_HOST: &str = "127.0.0.1";
pub const DEFAULT_WEBSOCKET_PORT: i32 = 8765;
pub const SECRET_WEBSOCKET_AUTH_TOKEN: &str = "websocket_auth_token";

pub const SUMMARY_POSITION_TOP: &str = "top";
pub const SUMMARY_POSITION_BOTTOM: &str = "bottom";
pub const SCROLL_DIRECTION_UP: &str = "up";
pub const SCROLL_DIRECTION_DOWN: &str = "down";
pub const PRESET_TOGGLE_ON: &str = "on";
pub const PRESET_TOGGLE_OFF: &str = "off";

pub const DEFAULT_VOICE_WAKE_WINDOW_SEC: i32 = 6;

pub const DEFAULT_VOICE_SUBTITLE_MODEL: &str = "whisper_turbo";
pub const DEFAULT_VOICE_SUBTITLE_VAD_THRESH: f32 = 0.50;
pub const DEFAULT_VOICE_SUBTITLE_MIN_SILENCE: i32 = 450;
pub const DEFAULT_VOICE_SUBTITLE_MAX_SPEECH: i32 = 12;
pub const DEFAULT_VOICE_SUBTITLE_PARTIAL_MS: i32 = 750;
pub const DEFAULT_VOICE_SUBTITLE_FADE_SECONDS: i32 = 10;
pub const DEFAULT_VOICE_SUBTITLE_SCALE: i32 = 100;
pub const DEFAULT_VOICE_SUBTITLE_MAX_LINES: i32 = 2;

pub const SUBTITLE_PARTIAL_MODE_ITALIC: &str = "italic";
pub const SUBTITLE_PARTIAL_MODE_BLOCKS: &str = "blocks";
pub const SUBTITLE_PARTIAL_MODE_GARBLED: &str = "garbled";
pub const SUBTITLE_PARTIAL_MODE_CONFIRMED: &str = "confirmed";
pub const SUBTITLE_PARTIAL_MODE_OFF: &str = "off";

pub const MIC_GATE_MODE_OFF: &str = "off";
pub const MIC_GATE_MODE_DUCK: &str = "duck";
pub const MIC_GATE_MODE_PAUSE: &str = "pause";

pub const DEFAULT_MIC_THRESHOLD_DB: f32 = -35.0;
pub const DEFAULT_MIC_DUCK_LEVEL: f32 = 0.20;
pub const DEFAULT_MIC_RELEASE_MS: i32 = 600;

pub const DEFAULT_SPATIAL_STAGE_WIDTH_DEG: f32 = 70.0;
pub const MIN_SPATIAL_STAGE_WIDTH_DEG: f32 = 30.0;
pub const MAX_SPATIAL_STAGE_WIDTH_DEG: f32 = 90.0;
pub const DEFAULT_SPATIAL_DISTANCE_M: f32 = 2.5;
pub const MIN_SPATIAL_DISTANCE_M: f32 = 1.0;
pub const MAX_SPATIAL_DISTANCE_M: f32 = 6.0;
pub const DEFAULT_SPATIAL_ROOM_AMBIENCE: f32 = 0.25;

pub const TTS_MODE_ALWAYS_ON: &str = "always_on";
pub const TTS_MODE_AUTO_IDLE: &str = "auto_idle";
pub const TTS_MODE_ALWAYS_OFF: &str = "always_off";

pub const DEFAULT_IDLE_TIMEOUT_SECONDS: i32 = 15;
pub const DEFAULT_MODE_TOGGLE_HOTKEY: &str = "Ctrl+Shift+T";
pub const DEFAULT_ALERT_COOLDOWN_MS: i32 = 1500;

pub const MAX_CUSTOM_VOICE_BLENDS: usize = 100;

pub const IGNORE_MENTIONS_OFF: &str = "off";
pub const IGNORE_MENTIONS_REPLIES_AND_LEADING: &str = "replies_and_leading";
pub const IGNORE_MENTIONS_ALL: &str = "all";

pub const UNKNOWN_GENDER_BALANCED: &str = "balanced";
pub const UNKNOWN_GENDER_PREFER_FEMININE: &str = "prefer_feminine";
pub const UNKNOWN_GENDER_PREFER_MASCULINE: &str = "prefer_masculine";
pub const UNKNOWN_GENDER_PREFER_NEUTRAL: &str = "prefer_neutral";
pub const UNKNOWN_GENDER_DEFAULT_VOICE: &str = "default_voice";

pub const DEFAULT_COALESCE_CONSECUTIVE_SECONDS: i32 = 20;
pub const DEFAULT_COPYPASTA_WINDOW_SECONDS: i32 = 30;

pub const MAX_AUTO_BLEND_COUNT: i32 = 100;
pub const AUTO_BLEND_STEP: i32 = 10;

pub const OVERRIDE_MODE_GLOBAL: &str = "global";
pub const OVERRIDE_MODE_ON: &str = "on";
pub const OVERRIDE_MODE_OFF: &str = "off";
pub const OVERRIDE_MODE_CUSTOM: &str = "custom";

static FILE_LOCK: Mutex<()> = Mutex::new(());

/// Resolved per-platform chat rules returned by [`Config::effective_chat_rules`].
#[derive(Debug, Clone, PartialEq)]
pub struct EffectiveChatRules {
    pub speak_names: bool,
    pub speak_emotes: bool,
    pub deduplicate_emotes: bool,
    pub max_duplicate_words: i32,
    pub speak_platform_name: bool,
    pub voice: String,
    pub speed: f32,
}

/// Top-level TownCrier application configuration hierarchy.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct Config {
    pub version: i32,
    #[serde(skip)]
    pub loaded_schema_version: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub ui_scale: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub window_width: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub window_height: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub window_maximized: bool,
    #[serde(skip_serializing_if = "TrayConfig::is_zero")]
    pub tray: TrayConfig,
    pub update: UpdateConfig,
    pub audio: AudioConfig,
    pub tts: TTSConfig,
    pub safety: SafetyConfig,
    pub queue: QueueConfig,
    pub bots: BotConfig,
    pub logging: LoggingConfig,
    pub websocket: WebSocketConfig,
    pub remote: RemoteConfig,
    pub translation: TranslationConfig,
    #[serde(skip_serializing_if = "VoiceDetectionConfig::is_zero")]
    pub voice_detection: VoiceDetectionConfig,
    pub voice_subtitles: VoiceSubtitlesConfig,
    pub plugins: PluginsConfig,
    pub bot: BotAutomationConfig,
    pub global_chat_rules: GlobalChatRules,
    pub viewers: BTreeMap<String, ViewerConfig>,
    pub platforms: BTreeMap<String, PlatformConfig>,
    /// Preserved unknown top-level JSON fields for forward/backward schema compatibility.
    #[serde(flatten, default)]
    pub extra: BTreeMap<String, serde_json::Value>,
}

impl Default for Config {
    fn default() -> Self {
        default_config()
    }
}

/// Configures optional offloading of TTS, STT, and Translation to a remote TownCrier worker.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct RemoteConfig {
    pub enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub endpoint_url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub auth_token: String,
    pub offload_tts: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub tts_models: Vec<String>,
    pub offload_stt: bool,
    pub offload_translate: bool,
    pub fallback_to_local: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub translate_model: String,
}

impl Default for RemoteConfig {
    fn default() -> Self {
        default_remote_config()
    }
}

/// Single translation provider node in the fallback/load-balancing chain.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct TranslationProviderEntry {
    pub provider: String,
    pub enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub contact_email: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub endpoint_url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub model: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub api_key: String,
}

/// Configures automatic language detection and foreign chat translation.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct TranslationConfig {
    pub enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub routing_mode: String,
    pub play_chime_before_speak: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub chime_sound_path: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub providers: Vec<TranslationProviderEntry>,
    pub provider: String,
    pub target_lang: String,
    pub min_confidence: f64,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub ignore_phrases: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub contact_email: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub endpoint_url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub model: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub api_key: String,
}

impl Default for TranslationConfig {
    fn default() -> Self {
        Self {
            enabled: false,
            routing_mode: TRANSLATION_ROUTING_PRIORITY.to_string(),
            play_chime_before_speak: true,
            chime_sound_path: String::new(),
            providers: default_translation_providers(),
            provider: TRANSLATION_PROVIDER_MYMEMORY.to_string(),
            target_lang: DEFAULT_TRANSLATION_TARGET_LANG.to_string(),
            min_confidence: DEFAULT_TRANSLATION_MIN_CONFIDENCE,
            ignore_phrases: Vec::new(),
            contact_email: String::new(),
            endpoint_url: String::new(),
            model: String::new(),
            api_key: String::new(),
        }
    }
}

/// Desktop system tray and startup visibility behavior.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct TrayConfig {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub keep_in_tray_on_close: Option<bool>,
    #[serde(skip_serializing_if = "is_false")]
    pub start_minimized_to_tray: bool,
}

impl TrayConfig {
    pub fn is_zero(&self) -> bool {
        self.keep_in_tray_on_close.is_none() && !self.start_minimized_to_tray
    }

    pub fn effective_keep_in_tray_on_close(&self) -> bool {
        self.keep_in_tray_on_close.unwrap_or(true)
    }

    pub fn set_keep_in_tray_on_close(&mut self, enabled: bool) {
        self.keep_in_tray_on_close = Some(enabled);
    }
}

/// Application version checking and self-update preferences.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct UpdateConfig {
    pub check_on_startup: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub skipped_version: String,
}

impl Default for UpdateConfig {
    fn default() -> Self {
        Self {
            check_on_startup: true,
            skipped_version: String::new(),
        }
    }
}

/// Persisted OBS Designer styling for one plugin-provided overlay widget.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PluginOverlayStyle {
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub values: BTreeMap<String, serde_json::Value>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub custom_css: String,
    #[serde(skip_serializing_if = "is_false")]
    pub use_host_theme: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub hide_card_borders: bool,
}

/// Local WebSocket, HTTP REST control server, and OBS Browser Source overlay endpoints.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct WebSocketConfig {
    pub enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_mode: String,
    #[serde(skip_serializing_if = "is_false")]
    pub tts_overlay_enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub tts_overlay_position: String,
    #[serde(skip_serializing_if = "is_false")]
    pub chat_overlay_enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub chat_overlay_preset_id: String,
    #[serde(skip_serializing_if = "is_false")]
    pub chat_overlay_show_summary: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub chat_overlay_summary_position: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub chat_overlay_scroll_direction: String,
    #[serde(skip_serializing_if = "is_false")]
    pub chat_overlay_show_tiktok_likes_counter: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub chat_overlay_show_tiktok_likes_feed: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub chat_overlay_tiktok_likes_mode: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub chat_overlay_fade_seconds: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub chat_overlay_group_messages: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub subtitles_overlay_enabled: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub unified_overlay_width: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub unified_overlay_height: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub unified_layout_json: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_custom_css: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_style_json: String,
    #[serde(skip_serializing_if = "is_false")]
    pub overlay_designer_enabled: bool,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub plugin_overlay_styles: BTreeMap<String, PluginOverlayStyle>,
    pub host: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_host: String,
    pub port: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub auth_token: String,
}

impl Default for WebSocketConfig {
    fn default() -> Self {
        Self {
            enabled: true,
            overlay_mode: String::new(),
            tts_overlay_enabled: false,
            tts_overlay_position: String::new(),
            chat_overlay_enabled: false,
            chat_overlay_preset_id: String::new(),
            chat_overlay_show_summary: false,
            chat_overlay_summary_position: String::new(),
            chat_overlay_scroll_direction: String::new(),
            chat_overlay_show_tiktok_likes_counter: false,
            chat_overlay_show_tiktok_likes_feed: false,
            chat_overlay_tiktok_likes_mode: String::new(),
            chat_overlay_fade_seconds: 0,
            chat_overlay_group_messages: false,
            subtitles_overlay_enabled: false,
            unified_overlay_width: 0,
            unified_overlay_height: 0,
            unified_layout_json: String::new(),
            overlay_custom_css: String::new(),
            overlay_style_json: String::new(),
            overlay_designer_enabled: false,
            plugin_overlay_styles: BTreeMap::new(),
            host: DEFAULT_WEBSOCKET_HOST.to_string(),
            overlay_host: String::new(),
            port: DEFAULT_WEBSOCKET_PORT,
            auth_token: String::new(),
        }
    }
}

impl WebSocketConfig {
    pub fn any_enabled(&self) -> bool {
        self.enabled
            || self.tts_overlay_enabled
            || self.chat_overlay_enabled
            || self.subtitles_overlay_enabled
    }
}

/// Master Offline Speech Recognition (Silero VAD + Whisper) subsystem config.
impl WebSocketConfig {
    /// Resolves the active TikTok likes display mode, migrating legacy
    /// `chat_overlay_show_tiktok_likes_feed = true` to `TIKTOK_LIKES_MODE_TICKER`.
    pub fn effective_chat_overlay_tiktok_likes_mode(&self) -> &'static str {
        if !self.chat_overlay_tiktok_likes_mode.trim().is_empty() {
            return normalize_chat_overlay_tiktok_likes_mode(&self.chat_overlay_tiktok_likes_mode);
        }
        if self.chat_overlay_show_tiktok_likes_feed {
            return TIKTOK_LIKES_MODE_TICKER;
        }
        TIKTOK_LIKES_MODE_OFF
    }
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct VoiceDetectionConfig {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub wake_word: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub wake_window_sec: i32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub wake_sound_enabled: Option<bool>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub response_voice_id: String,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub response_speed: f32,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub response_pitch: f32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub response_output_id: String,
}

impl VoiceDetectionConfig {
    pub fn is_zero(&self) -> bool {
        self.enabled.is_none()
            && self.wake_word.is_empty()
            && self.wake_window_sec == 0
            && self.wake_sound_enabled.is_none()
            && self.response_voice_id.is_empty()
            && self.response_speed == 0.0
            && self.response_pitch == 0.0
            && self.response_output_id.is_empty()
    }

    pub fn effective_wake_sound_enabled(&self) -> bool {
        self.wake_sound_enabled.unwrap_or(true)
    }

    pub fn set_wake_sound_enabled(&mut self, enabled: bool) {
        self.wake_sound_enabled = Some(enabled);
    }

    pub fn effective_wake_window_sec(&self) -> i32 {
        if self.wake_window_sec <= 0 {
            DEFAULT_VOICE_WAKE_WINDOW_SEC
        } else {
            self.wake_window_sec.clamp(2, 30)
        }
    }
}

/// Explicit user approval record for an unsandboxed native plugin binary.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct TrustedNativePlugin {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub package_sha256: String,
    pub sha256: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub approved_at: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub binary_path: String,
}

/// Configures WASM and Native Subprocess plugins and persisted plugin settings.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PluginsConfig {
    pub enabled: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub extra_paths: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub disabled_plugins: Vec<String>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub trusted_native: BTreeMap<String, TrustedNativePlugin>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub plugin_settings: BTreeMap<String, BTreeMap<String, serde_json::Value>>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub approved_export_paths: BTreeMap<String, BTreeMap<String, String>>,
}

impl Default for PluginsConfig {
    fn default() -> Self {
        Self {
            enabled: true,
            extra_paths: Vec::new(),
            disabled_plugins: Vec::new(),
            trusted_native: BTreeMap::new(),
            plugin_settings: BTreeMap::new(),
            approved_export_paths: BTreeMap::new(),
        }
    }
}

/// Maps a commonly misheard Whisper phrase to its canonical spelling.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct STTVocabularyAlias {
    pub spoken: String,
    pub canonical: String,
}

/// Configures offline Silero VAD + Whisper speech-to-text subtitles.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct VoiceSubtitlesConfig {
    pub enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub model_family: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub compute_device: String,
    #[serde(skip_serializing_if = "is_false")]
    pub use_gpu: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub num_threads: i32,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub vad_threshold: f32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub min_silence_ms: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub max_speech_seconds: i32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub live_partials: Option<bool>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub partial_mode: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub partial_interval_ms: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub idle_unload_minutes: i32,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub spoken_languages: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub target_languages: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub vocabulary_terms: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub vocabulary_aliases: Vec<STTVocabularyAlias>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub auto_seed_chatters: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub auto_seed_voice_commands: Option<bool>,
    #[serde(skip_serializing_if = "is_false")]
    pub rolling_prompt_context: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_position: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_align: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub overlay_fade_seconds: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub overlay_scale: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub overlay_max_lines: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_custom_css: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_style_json: String,
    #[serde(skip_serializing_if = "is_false")]
    pub obs_mute_sync_enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_mute_sync_input: String,
}

impl Default for VoiceSubtitlesConfig {
    fn default() -> Self {
        Self {
            enabled: false,
            model_family: DEFAULT_VOICE_SUBTITLE_MODEL.to_string(),
            compute_device: "auto".to_string(),
            use_gpu: true,
            num_threads: 0,
            vad_threshold: DEFAULT_VOICE_SUBTITLE_VAD_THRESH,
            min_silence_ms: DEFAULT_VOICE_SUBTITLE_MIN_SILENCE,
            max_speech_seconds: DEFAULT_VOICE_SUBTITLE_MAX_SPEECH,
            live_partials: None,
            partial_mode: String::new(),
            partial_interval_ms: DEFAULT_VOICE_SUBTITLE_PARTIAL_MS,
            idle_unload_minutes: 0,
            spoken_languages: vec!["en".to_string(), "tl".to_string()],
            target_languages: vec!["en".to_string(), "tl".to_string(), "ja".to_string()],
            vocabulary_terms: Vec::new(),
            vocabulary_aliases: Vec::new(),
            auto_seed_chatters: None,
            auto_seed_voice_commands: None,
            rolling_prompt_context: false,
            overlay_position: "bottom".to_string(),
            overlay_align: "center".to_string(),
            overlay_fade_seconds: DEFAULT_VOICE_SUBTITLE_FADE_SECONDS,
            overlay_scale: DEFAULT_VOICE_SUBTITLE_SCALE,
            overlay_max_lines: DEFAULT_VOICE_SUBTITLE_MAX_LINES,
            overlay_custom_css: String::new(),
            overlay_style_json: String::new(),
            obs_mute_sync_enabled: false,
            obs_mute_sync_input: String::new(),
        }
    }
}

impl VoiceSubtitlesConfig {
    pub fn effective_partial_mode(&self) -> &'static str {
        let norm = normalize_voice_subtitle_partial_mode(&self.partial_mode);
        if !norm.is_empty() {
            return norm;
        }
        if self.live_partials == Some(false) {
            return SUBTITLE_PARTIAL_MODE_OFF;
        }
        SUBTITLE_PARTIAL_MODE_ITALIC
    }

    pub fn effective_live_partials(&self) -> bool {
        self.effective_partial_mode() != SUBTITLE_PARTIAL_MODE_OFF
    }

    pub fn set_live_partials(&mut self, enabled: bool) {
        self.live_partials = Some(enabled);
        if !enabled {
            self.partial_mode = SUBTITLE_PARTIAL_MODE_OFF.to_string();
            return;
        }
        if self.partial_mode.is_empty()
            || normalize_voice_subtitle_partial_mode(&self.partial_mode)
                == SUBTITLE_PARTIAL_MODE_OFF
        {
            self.partial_mode = SUBTITLE_PARTIAL_MODE_ITALIC.to_string();
        }
    }

    pub fn set_partial_mode(&mut self, mode: &str) {
        let norm = normalize_voice_subtitle_partial_mode(mode);
        let norm = if norm.is_empty() {
            SUBTITLE_PARTIAL_MODE_ITALIC
        } else {
            norm
        };
        self.partial_mode = norm.to_string();
        self.live_partials = Some(norm != SUBTITLE_PARTIAL_MODE_OFF);
    }

    pub fn effective_auto_seed_chatters(&self) -> bool {
        self.auto_seed_chatters.unwrap_or(true)
    }

    pub fn set_auto_seed_chatters(&mut self, enabled: bool) {
        self.auto_seed_chatters = Some(enabled);
    }

    pub fn effective_auto_seed_voice_commands(&self) -> bool {
        self.auto_seed_voice_commands.unwrap_or(true)
    }

    pub fn set_auto_seed_voice_commands(&mut self, enabled: bool) {
        self.auto_seed_voice_commands = Some(enabled);
    }
}

/// Event and chat logging configuration.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct LoggingConfig {
    pub enabled: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub log_stt: Option<bool>,
    #[serde(skip_serializing_if = "is_false")]
    pub log_stt_when_offline: bool,
    pub backend: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub db_path: String,
    pub chat_retention_days: i32,
    pub event_retention_days: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub chat_scale: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub chat_scroll_direction: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub summary_position: String,
    pub animate_emotes: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub show_chat_input: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub group_consecutive_messages: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub session_resume_window_minutes: i32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub use_chat_overlay_style: Option<bool>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub log_style_json: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub live_logs: Vec<LiveLogPreset>,
}

impl Default for LoggingConfig {
    fn default() -> Self {
        Self {
            enabled: true,
            log_stt: None,
            log_stt_when_offline: false,
            backend: "sqlite".to_string(),
            db_path: String::new(),
            chat_retention_days: 30,
            event_retention_days: 90,
            chat_scale: 100,
            chat_scroll_direction: String::new(),
            summary_position: String::new(),
            animate_emotes: true,
            show_chat_input: false,
            group_consecutive_messages: false,
            session_resume_window_minutes: 60,
            use_chat_overlay_style: None,
            log_style_json: String::new(),
            live_logs: default_live_log_presets(),
        }
    }
}

impl LoggingConfig {
    pub fn effective_log_stt(&self) -> bool {
        self.log_stt.unwrap_or(true)
    }

    pub fn set_log_stt(&mut self, enabled: bool) {
        self.log_stt = Some(enabled);
    }

    pub fn effective_use_chat_overlay_style(&self) -> bool {
        self.use_chat_overlay_style.unwrap_or(true)
    }

    pub fn set_use_chat_overlay_style(&mut self, enabled: bool) {
        self.use_chat_overlay_style = Some(enabled);
    }
}

/// Saved Live Log filter card.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct LiveLogPreset {
    pub id: String,
    pub name: String,
    pub session_mode: String,
    pub hide_bots: bool,
    pub show_summary: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub show_chat_input: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub show_stt: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub platform: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub event_type: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub outcome: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub user_query: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub text_query: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub chat_scale: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub scroll_direction: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub summary_position: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group_messages: String,
}

/// Returns the two default saved Live Log cards.
pub fn default_live_log_presets() -> Vec<LiveLogPreset> {
    vec![
        LiveLogPreset {
            id: "default-latest-session".to_string(),
            name: "Latest Session".to_string(),
            session_mode: "latest".to_string(),
            hide_bots: true,
            show_summary: true,
            platform: "All Platforms".to_string(),
            event_type: "All Types".to_string(),
            outcome: "All Statuses".to_string(),
            ..Default::default()
        },
        LiveLogPreset {
            id: "default-all-events".to_string(),
            name: "All Events".to_string(),
            session_mode: "all".to_string(),
            hide_bots: true,
            show_summary: true,
            platform: "All Platforms".to_string(),
            event_type: "All Types".to_string(),
            outcome: "All Statuses".to_string(),
            ..Default::default()
        },
    ]
}

/// Named secondary audio playback output.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct AudioOutputDef {
    pub id: String,
    pub name: String,
    pub device_id: String,
    pub device_name: String,
    pub volume: f32,
}

/// Binaural 3D front-audience placement settings.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct SpatialAudioConfig {
    #[serde(skip_serializing_if = "is_false")]
    pub enabled: bool,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub stage_width_deg: f32,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub distance_m: f32,
    pub room_ambience: f32,
    #[serde(skip_serializing_if = "is_false")]
    pub spatialize_alerts: bool,
}

impl Default for SpatialAudioConfig {
    fn default() -> Self {
        Self {
            enabled: false,
            stage_width_deg: DEFAULT_SPATIAL_STAGE_WIDTH_DEG,
            distance_m: DEFAULT_SPATIAL_DISTANCE_M,
            room_ambience: DEFAULT_SPATIAL_ROOM_AMBIENCE,
            spatialize_alerts: false,
        }
    }
}

/// Audio device, volume, mic gating, and spatialization settings.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct AudioConfig {
    pub device_id: String,
    pub device_name: String,
    pub volume: f32,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub outputs: Vec<AudioOutputDef>,
    pub spatial_audio: SpatialAudioConfig,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mic_gate_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mic_device_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mic_device_name: String,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub mic_threshold_db: f32,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub mic_duck_level: f32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub mic_release_ms: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub obs_mic_mute_sync_enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_mic_mute_sync_input: String,
}

impl Default for AudioConfig {
    fn default() -> Self {
        Self {
            device_id: String::new(),
            device_name: String::new(),
            volume: 1.0,
            outputs: Vec::new(),
            spatial_audio: SpatialAudioConfig::default(),
            mic_gate_mode: MIC_GATE_MODE_OFF.to_string(),
            mic_device_id: String::new(),
            mic_device_name: String::new(),
            mic_threshold_db: DEFAULT_MIC_THRESHOLD_DB,
            mic_duck_level: DEFAULT_MIC_DUCK_LEVEL,
            mic_release_ms: DEFAULT_MIC_RELEASE_MS,
            obs_mic_mute_sync_enabled: false,
            obs_mic_mute_sync_input: String::new(),
        }
    }
}

impl AudioConfig {
    /// Resolves a named secondary output by ID (case-insensitive) or Name.
    pub fn find_audio_output(&self, id_or_name: &str) -> Option<&AudioOutputDef> {
        let clean = id_or_name.trim();
        if clean.is_empty() {
            return None;
        }
        if let Some(o) = self
            .outputs
            .iter()
            .find(|o| o.id.trim().eq_ignore_ascii_case(clean))
        {
            return Some(o);
        }
        self.outputs
            .iter()
            .find(|o| o.name.trim().eq_ignore_ascii_case(clean))
    }
}

/// User-created linear interpolation between two base voices of the same model family.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct CustomVoiceBlend {
    pub id: String,
    pub name: String,
    pub family: String,
    pub voice_a: String,
    pub voice_b: String,
    pub weight_b: f32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub gender: String,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub pitch: f32,
}

/// TTS engine and model configuration.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct TTSConfig {
    pub enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub output_mode: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub idle_timeout_seconds: i32,
    pub play_alert_when_disabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub alert_sound_path: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub alert_cooldown_ms: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub preset: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub enabled_models: Vec<String>,
    pub model_family: String,
    pub model_path: String,
    pub num_threads: i32,
    pub use_gpu: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub kokoro_compute_mode: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub max_clause_words: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub idle_unload_minutes: i32,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub custom_blends: Vec<CustomVoiceBlend>,
}

impl Default for TTSConfig {
    fn default() -> Self {
        Self {
            enabled: true,
            output_mode: TTS_MODE_ALWAYS_ON.to_string(),
            idle_timeout_seconds: DEFAULT_IDLE_TIMEOUT_SECONDS,
            play_alert_when_disabled: true,
            alert_sound_path: String::new(),
            alert_cooldown_ms: DEFAULT_ALERT_COOLDOWN_MS,
            preset: "fast_lean".to_string(),
            enabled_models: vec!["supertonic".to_string()],
            model_family: "supertonic".to_string(),
            model_path: String::new(),
            num_threads: 4,
            use_gpu: false,
            kokoro_compute_mode: String::new(),
            max_clause_words: 12,
            idle_unload_minutes: 0,
            custom_blends: Vec::new(),
        }
    }
}

impl TTSConfig {
    pub fn effective_enabled_models(&self) -> Vec<String> {
        if !self.enabled_models.is_empty() {
            let mut out = Vec::with_capacity(self.enabled_models.len());
            let mut seen = BTreeSet::new();
            for m in &self.enabled_models {
                let clean = m.trim().to_lowercase();
                if clean.is_empty() {
                    continue;
                }
                if seen.insert(clean.clone()) {
                    out.push(clean);
                }
            }
            if !out.is_empty() {
                return out;
            }
        }
        let fam = self.model_family.trim().to_lowercase();
        vec![if fam.is_empty() {
            "kokoro".to_string()
        } else {
            fam
        }]
    }

    pub fn effective_kokoro_compute_mode(&self) -> &'static str {
        match self.kokoro_compute_mode.trim().to_lowercase().as_str() {
            "gpu" => "gpu",
            "cpu_fast" => "cpu_fast",
            "cpu_low_ram" => "cpu_low_ram",
            _ => {
                if self.use_gpu {
                    "gpu"
                } else {
                    "cpu_low_ram"
                }
            }
        }
    }

    pub fn needs_kokoro_fp32(&self) -> bool {
        matches!(self.effective_kokoro_compute_mode(), "gpu" | "cpu_fast")
    }
}

/// Safety hotkeys and word filtering configuration.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct SafetyConfig {
    pub panic_hotkey: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mode_toggle_hotkey: String,
    pub block_default_bad_words: bool,
    pub blocked_words: Vec<String>,
}

impl Default for SafetyConfig {
    fn default() -> Self {
        Self {
            panic_hotkey: "Ctrl+Shift+M".to_string(),
            mode_toggle_hotkey: DEFAULT_MODE_TOGGLE_HOTKEY.to_string(),
            block_default_bad_words: true,
            blocked_words: Vec::new(),
        }
    }
}

/// Speech queue staleness and catchup configuration.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct QueueConfig {
    pub max_age_seconds: i32,
    pub catchup_threshold: i32,
    pub catchup_speed: f32,
}

impl Default for QueueConfig {
    fn default() -> Self {
        Self {
            max_age_seconds: 30,
            catchup_threshold: 5,
            catchup_speed: 1.3,
        }
    }
}

/// Bot filtering configuration.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotConfig {
    pub ignore_known_bots: bool,
    pub ignore_broadcaster: bool,
    pub auto_update: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub custom_bots: Vec<String>,
}

impl Default for BotConfig {
    fn default() -> Self {
        Self {
            ignore_known_bots: true,
            ignore_broadcaster: false,
            auto_update: false,
            custom_bots: Vec::new(),
        }
    }
}

/// Global chat filtering, naturalization, voice routing, and mention rules.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct GlobalChatRules {
    pub speak_names: bool,
    pub naturalize_names: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub coalesce_consecutive_seconds: i32,
    pub speak_emotes: bool,
    pub deduplicate_emotes: bool,
    pub strip_emote_prefixes: bool,
    pub max_duplicate_words: i32,
    pub strip_zalgo: bool,
    pub strip_ascii_art: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub deduplicate_copypasta_window_seconds: i32,
    pub speak_platform_name: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub ignore_mentions_mode: String,
    #[serde(skip_serializing_if = "is_false")]
    pub allow_broadcaster_mentions: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub play_alert_on_ignored_mention: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub hash_chatter_voices: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub smart_gender_voices: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub unknown_gender_policy: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub disabled_chatter_voices: Vec<String>,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub auto_blend_count: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub avoid_reserved_chatter_voices: bool,
    pub default_voice: String,
    pub default_speed: f32,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub default_pitch: f32,
}

impl Default for GlobalChatRules {
    fn default() -> Self {
        Self {
            speak_names: true,
            naturalize_names: true,
            coalesce_consecutive_seconds: DEFAULT_COALESCE_CONSECUTIVE_SECONDS,
            speak_emotes: false,
            deduplicate_emotes: true,
            strip_emote_prefixes: true,
            max_duplicate_words: 2,
            strip_zalgo: true,
            strip_ascii_art: true,
            deduplicate_copypasta_window_seconds: DEFAULT_COPYPASTA_WINDOW_SECONDS,
            speak_platform_name: false,
            ignore_mentions_mode: String::new(),
            allow_broadcaster_mentions: false,
            play_alert_on_ignored_mention: false,
            hash_chatter_voices: false,
            smart_gender_voices: true,
            unknown_gender_policy: UNKNOWN_GENDER_BALANCED.to_string(),
            disabled_chatter_voices: Vec::new(),
            auto_blend_count: 0,
            avoid_reserved_chatter_voices: false,
            default_voice: "supertonic:f1".to_string(),
            default_speed: 1.0,
            default_pitch: 0.0,
        }
    }
}

/// Per-platform rule overrides (inheriting from `GlobalChatRules` when `"global"` or empty).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PlatformOverrides {
    #[serde(skip_serializing_if = "is_false")]
    pub override_rules: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub speak_names_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub naturalize_names_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub coalesce_consecutive_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub speak_emotes_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub deduplicate_emotes_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub strip_emote_prefixes_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub max_duplicate_words_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub strip_zalgo_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub strip_ascii_art_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub deduplicate_copypasta_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub speak_platform_name_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub ignore_mentions_override: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub allow_broadcaster_mentions_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub play_alert_on_ignored_mention_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub hash_chatter_voices_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub smart_gender_voices_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub translate_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub voice_override_mode: String,
    pub speak_names: bool,
    pub naturalize_names: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub coalesce_consecutive_seconds: i32,
    pub speak_emotes: bool,
    pub deduplicate_emotes: bool,
    pub strip_emote_prefixes: bool,
    pub max_duplicate_words: i32,
    pub speak_platform_name: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub ignore_mentions_mode: String,
    #[serde(skip_serializing_if = "is_false")]
    pub allow_broadcaster_mentions: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub play_alert_on_ignored_mention: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub hash_chatter_voices: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub smart_gender_voices: bool,
    pub default_voice: String,
    pub default_speed: f32,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub default_pitch: f32,
}

/// Platform chat read eligibility rules.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct ReadRules {
    pub all_chat: bool,
    pub prefix: String,
    pub prefix_only: bool,
    pub ignore_prefixes: bool,
    pub ignored_prefixes: Vec<String>,
    pub role_gated: bool,
    pub roles: Vec<String>,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub min_fan_club_level: i32,
    pub paid_only: bool,
}

/// Stream notification event announcement settings.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct NotificationEventConfig {
    pub enabled: bool,
    pub template: String,
    pub voice: String,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub pitch: f32,
    pub sound_file: String,
    pub threshold: f64,
}

/// Per-platform connector, read rules, notifications, and overrides.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PlatformConfig {
    pub enabled: bool,
    pub ever_enabled: bool,
    pub account_name: String,
    #[serde(skip_serializing_if = "is_false")]
    pub tikfinity_outbound_enabled: bool,
    pub read_rules: ReadRules,
    pub custom_reward_id: String,
    pub mod_commands_enabled: bool,
    pub notifications: BTreeMap<String, NotificationEventConfig>,
    pub overrides: PlatformOverrides,
}

/// Linked platform identity for a viewer profile.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct ViewerAccount {
    pub platform: String,
    pub user_id: String,
}

/// Per-viewer voice, speed, nickname, and ignore/allow configuration.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ViewerConfig {
    pub platform: String,
    pub user_id: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub accounts: Vec<ViewerAccount>,
    pub voice: String,
    pub speed: f32,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub pitch: f32,
    pub nickname: String,
    pub ignored: bool,
    pub allowed: bool,
}

impl ViewerConfig {
    /// Returns all unique platform+userID pairs linked to this viewer profile.
    pub fn effective_accounts(&self) -> Vec<ViewerAccount> {
        let mut out = Vec::new();
        let mut seen = BTreeSet::new();

        let mut add = |plat: &str, uid: &str| {
            let p = plat.trim().to_lowercase();
            let u = uid.trim();
            if u.is_empty() {
                return;
            }
            let k = format!("{p}:{}", u.strip_prefix('@').unwrap_or(u).to_lowercase());
            if seen.insert(k) {
                out.push(ViewerAccount {
                    platform: p,
                    user_id: u.to_string(),
                });
            }
        };

        for acc in &self.accounts {
            add(&acc.platform, &acc.user_id);
        }
        if !self.user_id.is_empty() {
            add(&self.platform, &self.user_id);
        }
        out
    }
}

// ---------- Normalizers ----------

pub fn normalize_remote_tts_models(models: &[&str]) -> Vec<String> {
    if models.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::with_capacity(models.len());
    let mut seen = BTreeSet::new();
    for raw in models {
        let mut fam = raw.trim().to_lowercase();
        if fam == "kokoro_intl" {
            fam = "kokoro".to_string();
        }
        if !ALL_REMOTE_TTS_MODELS.contains(&fam.as_str()) {
            continue;
        }
        if seen.insert(fam.clone()) {
            out.push(fam);
        }
    }
    out
}

pub fn normalize_remote_tts_model_strings(models: &[String]) -> Vec<String> {
    let refs: Vec<&str> = models.iter().map(String::as_str).collect();
    normalize_remote_tts_models(&refs)
}

pub fn default_remote_config() -> RemoteConfig {
    RemoteConfig {
        enabled: false,
        endpoint_url: String::new(),
        auth_token: String::new(),
        offload_tts: true,
        tts_models: DEFAULT_REMOTE_TTS_MODELS
            .iter()
            .map(|s| (*s).to_string())
            .collect(),
        offload_stt: true,
        offload_translate: true,
        fallback_to_local: true,
        translate_model: DEFAULT_OLLAMA_MODEL.to_string(),
    }
}

pub fn normalize_remote_config(r: &mut RemoteConfig) {
    r.endpoint_url = r.endpoint_url.trim().to_string();
    r.auth_token = r.auth_token.trim().to_string();
    r.translate_model = r.translate_model.trim().to_string();
    if !r.enabled
        && r.endpoint_url.is_empty()
        && r.auth_token.is_empty()
        && !r.offload_tts
        && r.tts_models.is_empty()
        && !r.offload_stt
        && !r.offload_translate
        && !r.fallback_to_local
        && r.translate_model.is_empty()
    {
        *r = default_remote_config();
        return;
    }
    r.tts_models = normalize_remote_tts_model_strings(&r.tts_models);
    if r.offload_tts && r.tts_models.is_empty() {
        r.tts_models = DEFAULT_REMOTE_TTS_MODELS
            .iter()
            .map(|s| (*s).to_string())
            .collect();
    }
    if r.translate_model.is_empty() {
        r.translate_model = DEFAULT_OLLAMA_MODEL.to_string();
    }
}

impl RemoteConfig {
    pub fn effective_tts_models(&self) -> Vec<String> {
        let norm = normalize_remote_tts_model_strings(&self.tts_models);
        if norm.is_empty() && self.offload_tts {
            return DEFAULT_REMOTE_TTS_MODELS
                .iter()
                .map(|s| (*s).to_string())
                .collect();
        }
        norm
    }
}

pub fn normalize_translation_routing_mode(mode: &str) -> &'static str {
    match mode.trim().to_lowercase().as_str() {
        TRANSLATION_ROUTING_ROUND_ROBIN | "rr" | "round-robin" | "roundrobin" => {
            TRANSLATION_ROUTING_ROUND_ROBIN
        }
        _ => TRANSLATION_ROUTING_PRIORITY,
    }
}

pub fn default_translation_providers() -> Vec<TranslationProviderEntry> {
    vec![
        TranslationProviderEntry {
            provider: TRANSLATION_PROVIDER_MYMEMORY.to_string(),
            enabled: true,
            ..Default::default()
        },
        TranslationProviderEntry {
            provider: TRANSLATION_PROVIDER_GOOGLE.to_string(),
            enabled: false,
            ..Default::default()
        },
        TranslationProviderEntry {
            provider: TRANSLATION_PROVIDER_DEEPL.to_string(),
            enabled: false,
            ..Default::default()
        },
        TranslationProviderEntry {
            provider: TRANSLATION_PROVIDER_LIBRETRANSLATE.to_string(),
            enabled: false,
            endpoint_url: DEFAULT_LIBRETRANSLATE_URL.to_string(),
            ..Default::default()
        },
        TranslationProviderEntry {
            provider: TRANSLATION_PROVIDER_OLLAMA.to_string(),
            enabled: false,
            endpoint_url: DEFAULT_OLLAMA_URL.to_string(),
            model: DEFAULT_OLLAMA_MODEL.to_string(),
            ..Default::default()
        },
    ]
}

fn is_untouched_default_providers(providers: &[TranslationProviderEntry]) -> bool {
    providers == default_translation_providers().as_slice()
}

pub fn normalize_translation_ignore_phrases(phrases: &[String]) -> Vec<String> {
    if phrases.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::with_capacity(phrases.len());
    let mut seen = BTreeSet::new();
    for raw in phrases {
        let trimmed = raw.trim();
        if trimmed.is_empty() {
            continue;
        }
        if seen.insert(trimmed.to_lowercase()) {
            out.push(trimmed.to_string());
        }
    }
    out
}

pub fn normalize_translation_providers(t: &mut TranslationConfig) {
    t.routing_mode = normalize_translation_routing_mode(&t.routing_mode).to_string();
    t.provider = normalize_translation_provider(&t.provider).to_string();
    t.target_lang = normalize_translation_target_lang(&t.target_lang).to_string();
    t.min_confidence = normalize_translation_min_confidence(t.min_confidence);
    t.ignore_phrases = normalize_translation_ignore_phrases(&t.ignore_phrases);

    let legacy_empty = t.providers.is_empty()
        || (is_untouched_default_providers(&t.providers)
            && t.provider != TRANSLATION_PROVIDER_MYMEMORY);
    let mut out: Vec<TranslationProviderEntry> =
        Vec::with_capacity(ALL_TRANSLATION_PROVIDERS.len());
    let mut seen = BTreeSet::new();

    if legacy_empty {
        let legacy_primary = normalize_translation_provider(&t.provider);
        if legacy_primary != TRANSLATION_PROVIDER_MYMEMORY {
            let mut entry = TranslationProviderEntry {
                provider: legacy_primary.to_string(),
                enabled: true,
                api_key: t.api_key.trim().to_string(),
                ..Default::default()
            };
            match legacy_primary {
                TRANSLATION_PROVIDER_LIBRETRANSLATE => {
                    entry.endpoint_url = t.endpoint_url.trim().to_string();
                }
                TRANSLATION_PROVIDER_OLLAMA => {
                    entry.endpoint_url = t.endpoint_url.trim().to_string();
                    entry.model = t.model.trim().to_string();
                }
                _ => {}
            }
            seen.insert(legacy_primary.to_string());
            out.push(entry);
        }
        seen.insert(TRANSLATION_PROVIDER_MYMEMORY.to_string());
        out.push(TranslationProviderEntry {
            provider: TRANSLATION_PROVIDER_MYMEMORY.to_string(),
            enabled: true,
            contact_email: t.contact_email.trim().to_string(),
            ..Default::default()
        });
    } else {
        for mut entry in std::mem::take(&mut t.providers) {
            let p = normalize_translation_provider(&entry.provider).to_string();
            if !seen.insert(p.clone()) {
                continue;
            }
            entry.provider = p;
            out.push(entry);
        }
    }

    for def in default_translation_providers() {
        if seen.insert(def.provider.clone()) {
            out.push(def);
        }
    }

    for entry in &mut out {
        match entry.provider.as_str() {
            TRANSLATION_PROVIDER_MYMEMORY => {
                if entry.contact_email.trim().is_empty() && !t.contact_email.trim().is_empty() {
                    entry.contact_email = t.contact_email.trim().to_string();
                }
            }
            TRANSLATION_PROVIDER_LIBRETRANSLATE => {
                if entry.endpoint_url.trim().is_empty() {
                    entry.endpoint_url = DEFAULT_LIBRETRANSLATE_URL.to_string();
                }
            }
            TRANSLATION_PROVIDER_OLLAMA => {
                if entry.endpoint_url.trim().is_empty() {
                    entry.endpoint_url = DEFAULT_OLLAMA_URL.to_string();
                }
                if entry.model.trim().is_empty() {
                    entry.model = DEFAULT_OLLAMA_MODEL.to_string();
                }
            }
            _ => {}
        }
    }

    t.providers = out;
    if let Some(first_enabled) = t.providers.iter().find(|p| p.enabled) {
        t.provider = first_enabled.provider.clone();
    }
}

pub fn normalize_translation_provider(p: &str) -> &'static str {
    match p.trim().to_lowercase().as_str() {
        TRANSLATION_PROVIDER_GOOGLE | "google_cloud" => TRANSLATION_PROVIDER_GOOGLE,
        TRANSLATION_PROVIDER_DEEPL => TRANSLATION_PROVIDER_DEEPL,
        TRANSLATION_PROVIDER_LIBRETRANSLATE | "libre" => TRANSLATION_PROVIDER_LIBRETRANSLATE,
        TRANSLATION_PROVIDER_OLLAMA | "llm" | "openai" => TRANSLATION_PROVIDER_OLLAMA,
        TRANSLATION_PROVIDER_REMOTE => TRANSLATION_PROVIDER_REMOTE,
        _ => TRANSLATION_PROVIDER_MYMEMORY,
    }
}

pub fn normalize_translation_target_lang(lang: &str) -> &'static str {
    match lang.trim().to_lowercase().as_str() {
        "en" => "en",
        "es" => "es",
        "fr" => "fr",
        "de" => "de",
        "it" => "it",
        "pt" => "pt",
        "ja" => "ja",
        "ko" => "ko",
        "zh" => "zh",
        "ru" => "ru",
        "hi" => "hi",
        "tl" => "tl",
        _ => DEFAULT_TRANSLATION_TARGET_LANG,
    }
}

pub fn normalize_translation_min_confidence(c: f64) -> f64 {
    if c <= 0.0 || c.is_nan() {
        DEFAULT_TRANSLATION_MIN_CONFIDENCE
    } else {
        c.clamp(0.10, 0.99)
    }
}

pub fn normalize_overlay_mode(mode: &str) -> &'static str {
    if mode == "individual" {
        "individual"
    } else {
        "unified"
    }
}

pub fn normalize_unified_overlay_size(w: i32, h: i32) -> (i32, i32) {
    let w = if w <= 0 { 1920 } else { w.clamp(640, 7680) };
    let h = if h <= 0 { 1080 } else { h.clamp(360, 4320) };
    (w, h)
}

pub fn normalize_chat_overlay_fade_seconds(sec: i32) -> i32 {
    if sec <= 0 {
        0
    } else {
        sec.min(3600)
    }
}

pub fn normalize_chat_overlay_summary_position(raw: &str) -> &'static str {
    if raw.trim().eq_ignore_ascii_case(SUMMARY_POSITION_TOP) {
        SUMMARY_POSITION_TOP
    } else {
        SUMMARY_POSITION_BOTTOM
    }
}

pub fn normalize_chat_overlay_scroll_direction(raw: &str) -> &'static str {
    if raw.trim().eq_ignore_ascii_case(SCROLL_DIRECTION_DOWN) {
        SCROLL_DIRECTION_DOWN
    } else {
        SCROLL_DIRECTION_UP
    }
}

pub fn normalize_log_scroll_direction(raw: &str) -> &'static str {
    if raw.trim().eq_ignore_ascii_case(SCROLL_DIRECTION_UP) {
        SCROLL_DIRECTION_UP
    } else {
        SCROLL_DIRECTION_DOWN
    }
}

pub fn normalize_log_summary_position(raw: &str) -> &'static str {
    if raw.trim().eq_ignore_ascii_case(SUMMARY_POSITION_BOTTOM) {
        SUMMARY_POSITION_BOTTOM
    } else {
        SUMMARY_POSITION_TOP
    }
}

pub fn normalize_preset_scroll_direction(raw: &str) -> &'static str {
    match raw.trim().to_lowercase().as_str() {
        SCROLL_DIRECTION_UP => SCROLL_DIRECTION_UP,
        SCROLL_DIRECTION_DOWN => SCROLL_DIRECTION_DOWN,
        _ => "",
    }
}

pub fn normalize_preset_summary_position(raw: &str) -> &'static str {
    match raw.trim().to_lowercase().as_str() {
        SUMMARY_POSITION_TOP => SUMMARY_POSITION_TOP,
        SUMMARY_POSITION_BOTTOM => SUMMARY_POSITION_BOTTOM,
        _ => "",
    }
}

pub fn normalize_preset_group_messages(raw: &str) -> &'static str {
    match raw.trim().to_lowercase().as_str() {
        PRESET_TOGGLE_ON | "true" | "1" | "yes" => PRESET_TOGGLE_ON,
        PRESET_TOGGLE_OFF | "false" | "0" | "no" => PRESET_TOGGLE_OFF,
        _ => "",
    }
}

pub fn normalize_voice_detection_config(vd: &mut VoiceDetectionConfig) {
    vd.wake_word = vd.wake_word.trim().to_string();
    if vd.wake_window_sec != 0 {
        vd.wake_window_sec = vd.effective_wake_window_sec();
    }
    vd.response_voice_id = vd.response_voice_id.trim().to_string();
    if vd.response_speed < 0.0 {
        vd.response_speed = 0.0;
    } else if vd.response_speed > 0.0 && vd.response_speed < 0.5 {
        vd.response_speed = 0.5;
    } else if vd.response_speed > 2.0 {
        vd.response_speed = 2.0;
    }
}

pub fn normalize_voice_subtitle_partial_mode(mode: &str) -> &'static str {
    match mode.trim().to_lowercase().as_str() {
        "off" | "none" | "hidden" | "disabled" => SUBTITLE_PARTIAL_MODE_OFF,
        "blocks" | "block" | "redact" | "redacted" | "bars" => SUBTITLE_PARTIAL_MODE_BLOCKS,
        "garbled" | "garble" | "scramble" | "scrambled" | "cipher" | "decode" => {
            SUBTITLE_PARTIAL_MODE_GARBLED
        }
        "confirmed" | "stable" | "hide_tail" | "progressive" => SUBTITLE_PARTIAL_MODE_CONFIRMED,
        "italic" | "italics" | "text" | "live" => SUBTITLE_PARTIAL_MODE_ITALIC,
        _ => "",
    }
}

fn normalize_subtitle_lang_code(raw: &str) -> String {
    let mut clean = raw
        .trim()
        .to_lowercase()
        .trim_matches(['<', '>', '|'])
        .to_string();
    if let Some(idx) = clean.find(['-', '_']) {
        if idx > 0 {
            clean.truncate(idx);
        }
    }
    match clean.as_str() {
        "iw" => "he".to_string(),
        "fil" | "tgl" | "tagalog" | "filipino" | "philipino" | "philippino" => "tl".to_string(),
        _ => clean,
    }
}

pub fn normalize_voice_subtitle_model(model: &str) -> &'static str {
    match model.trim().to_lowercase().as_str() {
        "whisper_tiny" | "tiny" => "whisper_tiny",
        "whisper_base" | "base" => "whisper_base",
        "whisper_small" | "small" => "whisper_small",
        "whisper_turbo" | "turbo" | "large-v3-turbo" | "whisper-large-v3-turbo" => "whisper_turbo",
        _ => DEFAULT_VOICE_SUBTITLE_MODEL,
    }
}

pub fn normalize_voice_subtitle_compute_device(dev: &str) -> String {
    let trimmed = dev.trim();
    let lower = trimmed.to_lowercase();
    match lower.as_str() {
        "" | "auto" | "default" => return "auto".to_string(),
        "igpu" | "integrated" => return "igpu".to_string(),
        "dgpu" | "discrete" | "gpu" => return "dgpu".to_string(),
        "cpu" | "off" | "none" | "cpu_only" => return "cpu".to_string(),
        _ => {}
    }
    if lower.starts_with("vulkan:") {
        let spec = trimmed["vulkan:".len()..].trim();
        if !spec.is_empty() {
            return format!("vulkan:{spec}");
        }
    }
    "auto".to_string()
}

pub fn normalize_voice_subtitles_config(vs: &mut VoiceSubtitlesConfig) {
    vs.model_family = normalize_voice_subtitle_model(&vs.model_family).to_string();
    let raw_dev = vs.compute_device.trim().to_string();
    if !vs.use_gpu && raw_dev.eq_ignore_ascii_case("auto") {
        vs.compute_device = "cpu".to_string();
        vs.use_gpu = false;
    } else {
        vs.compute_device = normalize_voice_subtitle_compute_device(&raw_dev);
        vs.use_gpu = vs.compute_device != "cpu";
    }
    vs.num_threads = vs.num_threads.clamp(0, 16);
    if vs.vad_threshold <= 0.05 || vs.vad_threshold >= 0.99 || vs.vad_threshold.is_nan() {
        vs.vad_threshold = DEFAULT_VOICE_SUBTITLE_VAD_THRESH;
    }
    vs.min_silence_ms = if vs.min_silence_ms <= 0 {
        DEFAULT_VOICE_SUBTITLE_MIN_SILENCE
    } else {
        vs.min_silence_ms.clamp(150, 3000)
    };
    vs.max_speech_seconds = if vs.max_speech_seconds <= 0 {
        DEFAULT_VOICE_SUBTITLE_MAX_SPEECH
    } else {
        vs.max_speech_seconds.clamp(3, 30)
    };
    vs.partial_interval_ms = if vs.partial_interval_ms <= 0 {
        DEFAULT_VOICE_SUBTITLE_PARTIAL_MS
    } else {
        vs.partial_interval_ms.clamp(350, 3000)
    };
    vs.idle_unload_minutes = vs.idle_unload_minutes.max(0);
    if !vs.partial_mode.trim().is_empty() {
        let norm = normalize_voice_subtitle_partial_mode(&vs.partial_mode);
        vs.partial_mode = if norm.is_empty() {
            SUBTITLE_PARTIAL_MODE_ITALIC.to_string()
        } else {
            norm.to_string()
        };
    }

    let mut spoken = Vec::new();
    let mut seen_spoken = BTreeSet::new();
    for raw in &vs.spoken_languages {
        let c = normalize_subtitle_lang_code(raw);
        if matches!(
            c.as_str(),
            "en" | "tl"
                | "ja"
                | "es"
                | "fr"
                | "de"
                | "it"
                | "pt"
                | "ko"
                | "zh"
                | "ru"
                | "hi"
                | "id"
                | "vi"
                | "th"
                | "ar"
                | "nl"
                | "pl"
                | "tr"
                | "uk"
        ) && seen_spoken.insert(c.clone())
        {
            spoken.push(c);
        }
    }
    if spoken.is_empty() {
        spoken = vec!["en".to_string(), "tl".to_string()];
    }
    vs.spoken_languages = spoken;

    let mut targets = Vec::new();
    let mut seen_target = BTreeSet::new();
    for raw in &vs.target_languages {
        let c = normalize_subtitle_lang_code(raw);
        if matches!(
            c.as_str(),
            "en" | "es" | "fr" | "de" | "it" | "pt" | "ja" | "ko" | "zh" | "ru" | "hi" | "tl"
        ) && seen_target.insert(c.clone())
        {
            targets.push(c);
        }
    }
    if targets.is_empty() {
        targets = vec!["en".to_string(), "tl".to_string(), "ja".to_string()];
    }
    vs.target_languages = targets;

    vs.overlay_position = if vs.overlay_position.trim().eq_ignore_ascii_case("top") {
        "top".to_string()
    } else {
        "bottom".to_string()
    };
    vs.overlay_align = if vs.overlay_align.trim().eq_ignore_ascii_case("left") {
        "left".to_string()
    } else {
        "center".to_string()
    };

    vs.overlay_fade_seconds = match vs.overlay_fade_seconds {
        0 => DEFAULT_VOICE_SUBTITLE_FADE_SECONDS,
        v if v < 0 => -1,
        v if v > 120 => 120,
        v => v,
    };
    vs.overlay_scale = if vs.overlay_scale <= 0 {
        DEFAULT_VOICE_SUBTITLE_SCALE
    } else {
        vs.overlay_scale.clamp(50, 300)
    };
    vs.overlay_max_lines = match vs.overlay_max_lines {
        0 => DEFAULT_VOICE_SUBTITLE_MAX_LINES,
        v if v < 0 => -1,
        v if v > 12 => 12,
        v => v,
    };
    vs.obs_mute_sync_input = vs.obs_mute_sync_input.trim().to_string();

    if !vs.vocabulary_terms.is_empty() {
        let mut terms = Vec::with_capacity(vs.vocabulary_terms.len().min(100));
        let mut seen = BTreeSet::new();
        for raw in &vs.vocabulary_terms {
            let t = raw.split_whitespace().collect::<Vec<_>>().join(" ");
            if t.is_empty() {
                continue;
            }
            if seen.insert(t.to_lowercase()) {
                terms.push(t);
                if terms.len() >= 100 {
                    break;
                }
            }
        }
        vs.vocabulary_terms = terms;
    }

    if !vs.vocabulary_aliases.is_empty() {
        let mut aliases = Vec::with_capacity(vs.vocabulary_aliases.len().min(100));
        let mut seen = BTreeSet::new();
        for raw in &vs.vocabulary_aliases {
            let spoken = raw.spoken.split_whitespace().collect::<Vec<_>>().join(" ");
            let canonical = raw
                .canonical
                .split_whitespace()
                .collect::<Vec<_>>()
                .join(" ");
            if spoken.is_empty() || canonical.is_empty() {
                continue;
            }
            if seen.insert(spoken.to_lowercase()) {
                aliases.push(STTVocabularyAlias { spoken, canonical });
                if aliases.len() >= 100 {
                    break;
                }
            }
        }
        vs.vocabulary_aliases = aliases;
    }
}

pub fn normalize_mic_gate_mode(mode: &str) -> &'static str {
    match mode.trim().to_lowercase().as_str() {
        MIC_GATE_MODE_DUCK | "duck_volume" | "attenuate" => MIC_GATE_MODE_DUCK,
        MIC_GATE_MODE_PAUSE | "pause_speech" | "hold" => MIC_GATE_MODE_PAUSE,
        _ => MIC_GATE_MODE_OFF,
    }
}

pub fn normalize_spatial_audio_config(mut cfg: SpatialAudioConfig) -> SpatialAudioConfig {
    cfg.stage_width_deg = if cfg.stage_width_deg.is_nan() || cfg.stage_width_deg <= 0.0 {
        DEFAULT_SPATIAL_STAGE_WIDTH_DEG
    } else {
        cfg.stage_width_deg
            .clamp(MIN_SPATIAL_STAGE_WIDTH_DEG, MAX_SPATIAL_STAGE_WIDTH_DEG)
    };
    cfg.distance_m = if cfg.distance_m.is_nan() || cfg.distance_m <= 0.0 {
        DEFAULT_SPATIAL_DISTANCE_M
    } else {
        cfg.distance_m
            .clamp(MIN_SPATIAL_DISTANCE_M, MAX_SPATIAL_DISTANCE_M)
    };
    cfg.room_ambience = if cfg.room_ambience.is_nan() {
        DEFAULT_SPATIAL_ROOM_AMBIENCE
    } else {
        cfg.room_ambience.clamp(0.0, 1.0)
    };
    cfg
}

pub fn normalize_audio_outputs(outputs: &[AudioOutputDef]) -> Vec<AudioOutputDef> {
    if outputs.is_empty() {
        return Vec::new();
    }
    let mut seen = BTreeSet::new();
    let mut out = Vec::with_capacity(outputs.len());
    for (i, orig) in outputs.iter().enumerate() {
        let mut o = orig.clone();
        o.id = o.id.trim().to_string();
        o.name = o.name.trim().to_string();
        o.device_id = o.device_id.trim().to_string();
        o.device_name = o.device_name.trim().to_string();
        if o.id.is_empty() && o.name.is_empty() {
            continue;
        }
        if o.id.is_empty() {
            let mut candidate = format!("out-{}", i + 1);
            let mut n = 1;
            while seen.contains(&candidate.to_lowercase()) {
                candidate = format!("out-{}-{n}", i + 1);
                n += 1;
            }
            o.id = candidate;
        }
        if !seen.insert(o.id.to_lowercase()) {
            continue;
        }
        if o.name.is_empty() {
            o.name = if !o.device_name.is_empty() {
                o.device_name.clone()
            } else {
                o.id.clone()
            };
        }
        o.volume = if o.volume.is_nan() {
            1.0
        } else {
            o.volume.clamp(0.0, 1.0)
        };
        out.push(o);
    }
    out
}

pub fn normalize_tts_output_mode(mode: &str) -> &'static str {
    match mode.trim().to_lowercase().as_str() {
        TTS_MODE_AUTO_IDLE | "auto" | "idle" | "afk" => TTS_MODE_AUTO_IDLE,
        TTS_MODE_ALWAYS_OFF | "off" | "disabled" | "muted" => TTS_MODE_ALWAYS_OFF,
        _ => TTS_MODE_ALWAYS_ON,
    }
}

pub fn next_tts_output_mode(current: &str) -> &'static str {
    match normalize_tts_output_mode(current) {
        TTS_MODE_ALWAYS_ON => TTS_MODE_AUTO_IDLE,
        TTS_MODE_AUTO_IDLE => TTS_MODE_ALWAYS_OFF,
        _ => TTS_MODE_ALWAYS_ON,
    }
}

fn sanitize_blend_slug(s: &str) -> String {
    let lower = s.trim().to_lowercase();
    if lower.is_empty() {
        return String::new();
    }
    let mut b = String::new();
    let mut last_underscore = false;
    for ch in lower.chars() {
        if ch.is_ascii_lowercase() || ch.is_ascii_digit() {
            b.push(ch);
            last_underscore = false;
        } else if !last_underscore && !b.is_empty() {
            b.push('_');
            last_underscore = true;
        }
    }
    b.trim_matches('_').to_string()
}

pub fn normalize_custom_voice_blends(blends: &[CustomVoiceBlend]) -> Vec<CustomVoiceBlend> {
    if blends.is_empty() {
        return Vec::new();
    }
    let cap = blends.len().min(MAX_CUSTOM_VOICE_BLENDS);
    let mut out = Vec::with_capacity(cap);
    let mut seen = BTreeSet::new();
    for raw in blends {
        if out.len() >= MAX_CUSTOM_VOICE_BLENDS {
            break;
        }
        let fam = match raw.family.trim().to_lowercase().as_str() {
            "kokoro" | "kokoro_intl" => "kokoro",
            "supertonic" => "supertonic",
            _ => continue,
        };
        let voice_a = raw.voice_a.trim();
        let voice_b = raw.voice_b.trim();
        if voice_a.is_empty() || voice_b.is_empty() {
            continue;
        }
        let name = raw.name.trim();
        let name = if name.is_empty() {
            "Custom Voice"
        } else {
            name
        };
        let prefix = if fam == "supertonic" {
            "supertonic_blend:"
        } else {
            "kokoro_blend:"
        };
        let raw_id = raw.id.trim().to_lowercase();
        let mut slug = if let Some(after) = raw_id.strip_prefix(prefix) {
            sanitize_blend_slug(after)
        } else {
            sanitize_blend_slug(name)
        };
        if slug.is_empty() || slug == "__preview__" {
            slug = "custom_voice".to_string();
        }
        let mut cand_id = format!("{prefix}{slug}");
        if seen.contains(&cand_id) {
            let mut n = 2;
            loop {
                let next = format!("{prefix}{slug}_{n}");
                if !seen.contains(&next) {
                    cand_id = next;
                    break;
                }
                n += 1;
            }
        }
        seen.insert(cand_id.clone());

        let w = if !raw.weight_b.is_finite() {
            0.5
        } else {
            raw.weight_b.clamp(0.0, 1.0)
        };
        let gender = match raw.gender.trim().to_lowercase().as_str() {
            "f" => "f",
            "m" => "m",
            "n" => "n",
            _ => "",
        };

        out.push(CustomVoiceBlend {
            id: cand_id,
            name: name.to_string(),
            family: fam.to_string(),
            voice_a: voice_a.to_string(),
            voice_b: voice_b.to_string(),
            weight_b: w,
            gender: gender.to_string(),
            pitch: clamp_pitch_semitones(raw.pitch),
        });
    }
    out
}

pub fn normalize_auto_blend_count(n: i32) -> i32 {
    n.clamp(0, MAX_AUTO_BLEND_COUNT)
}

pub fn normalize_unknown_gender_policy(policy: &str) -> &'static str {
    match policy.trim().to_lowercase().as_str() {
        UNKNOWN_GENDER_PREFER_FEMININE | "feminine" | "female" | "f" => {
            UNKNOWN_GENDER_PREFER_FEMININE
        }
        UNKNOWN_GENDER_PREFER_MASCULINE | "masculine" | "male" | "m" => {
            UNKNOWN_GENDER_PREFER_MASCULINE
        }
        UNKNOWN_GENDER_PREFER_NEUTRAL | "neutral" | "n" | "blended" => {
            UNKNOWN_GENDER_PREFER_NEUTRAL
        }
        UNKNOWN_GENDER_DEFAULT_VOICE | "default" => UNKNOWN_GENDER_DEFAULT_VOICE,
        _ => UNKNOWN_GENDER_BALANCED,
    }
}

pub fn normalize_ignore_mentions_mode(mode: &str) -> &'static str {
    match mode.trim().to_lowercase().as_str() {
        IGNORE_MENTIONS_REPLIES_AND_LEADING | "replies" | "leading" => {
            IGNORE_MENTIONS_REPLIES_AND_LEADING
        }
        IGNORE_MENTIONS_ALL | "any" => IGNORE_MENTIONS_ALL,
        _ => IGNORE_MENTIONS_OFF,
    }
}

pub fn normalize_bool_override_mode(mode: &str) -> &'static str {
    match mode.trim().to_lowercase().as_str() {
        OVERRIDE_MODE_ON | "true" | "yes" | "1" => OVERRIDE_MODE_ON,
        OVERRIDE_MODE_OFF | "false" | "no" | "0" => OVERRIDE_MODE_OFF,
        _ => OVERRIDE_MODE_GLOBAL,
    }
}

pub fn bool_to_override_mode(b: bool) -> &'static str {
    if b {
        OVERRIDE_MODE_ON
    } else {
        OVERRIDE_MODE_OFF
    }
}

pub fn normalize_duplicate_words_override_mode(mode: &str) -> String {
    let clean = mode.trim().to_lowercase();
    match clean.as_str() {
        OVERRIDE_MODE_OFF | "-1" | "unlimited" => OVERRIDE_MODE_OFF.to_string(),
        "1" | "2" | "3" => clean,
        _ => match clean.parse::<i32>() {
            Ok(n) if n > 0 => n.to_string(),
            _ => OVERRIDE_MODE_GLOBAL.to_string(),
        },
    }
}

pub fn duplicate_words_to_override_mode(val: i32) -> String {
    if val < 0 {
        OVERRIDE_MODE_OFF.to_string()
    } else if val == 0 {
        "2".to_string()
    } else {
        val.to_string()
    }
}

pub fn normalize_coalesce_override_mode(mode: &str) -> String {
    let clean = mode.trim().to_lowercase();
    let clean = clean.strip_suffix('s').unwrap_or(&clean);
    match clean {
        OVERRIDE_MODE_OFF | "-1" | "0" | "false" | "no" | "disabled" => {
            OVERRIDE_MODE_OFF.to_string()
        }
        _ => match clean.parse::<i32>() {
            Ok(n) if n > 0 => n.to_string(),
            _ => OVERRIDE_MODE_GLOBAL.to_string(),
        },
    }
}

pub fn coalesce_seconds_to_override_mode(val: i32) -> String {
    if val < 0 {
        OVERRIDE_MODE_OFF.to_string()
    } else if val == 0 {
        DEFAULT_COALESCE_CONSECUTIVE_SECONDS.to_string()
    } else {
        val.to_string()
    }
}

pub fn normalize_ignore_mentions_override_mode(mode: &str) -> &'static str {
    match mode.trim().to_lowercase().as_str() {
        IGNORE_MENTIONS_OFF => IGNORE_MENTIONS_OFF,
        IGNORE_MENTIONS_REPLIES_AND_LEADING | "replies" | "leading" => {
            IGNORE_MENTIONS_REPLIES_AND_LEADING
        }
        IGNORE_MENTIONS_ALL | "any" => IGNORE_MENTIONS_ALL,
        _ => OVERRIDE_MODE_GLOBAL,
    }
}

pub fn normalize_voice_override_mode(mode: &str) -> &'static str {
    if mode.trim().eq_ignore_ascii_case(OVERRIDE_MODE_CUSTOM) {
        OVERRIDE_MODE_CUSTOM
    } else {
        OVERRIDE_MODE_GLOBAL
    }
}

pub fn normalize_window_size(w: i32, h: i32) -> (i32, i32) {
    let w = if w <= 0 {
        DEFAULT_WINDOW_WIDTH
    } else {
        w.clamp(MIN_WINDOW_WIDTH, MAX_WINDOW_WIDTH)
    };
    let h = if h <= 0 {
        DEFAULT_WINDOW_HEIGHT
    } else {
        h.clamp(MIN_WINDOW_HEIGHT, MAX_WINDOW_HEIGHT)
    };
    (w, h)
}

fn normalize_handle(s: &str) -> String {
    let trimmed = s.trim();
    trimmed.strip_prefix('@').unwrap_or(trimmed).to_lowercase()
}

/// Returns the canonical lowercased lookup key for a platform and user ID or username.
pub fn viewer_key(platform: &str, id_or_name: &str) -> String {
    format!(
        "{}:{}",
        platform.trim().to_lowercase(),
        id_or_name.trim().to_lowercase()
    )
}

/// Finds a viewer profile and its map key using case-insensitive matching across primary
/// and all linked multi-platform accounts.
pub fn lookup_viewer_with_key<'a>(
    viewers: &'a BTreeMap<String, ViewerConfig>,
    platform: &str,
    user_id: &str,
    user_name: &str,
) -> Option<(&'a str, &'a ViewerConfig)> {
    if viewers.is_empty() {
        return None;
    }
    let p = platform.trim().to_lowercase();
    let u_id = user_id.trim();
    let u_name = user_name.trim();
    let u_id_norm = normalize_handle(u_id);
    let u_name_norm = normalize_handle(u_name);

    if !u_id.is_empty() {
        let k = viewer_key(&p, u_id);
        if let Some((rk, rv)) = viewers.get_key_value(&k) {
            return Some((rk.as_str(), rv));
        }
    }
    if !u_name.is_empty() {
        let k = viewer_key(&p, u_name);
        if let Some((rk, rv)) = viewers.get_key_value(&k) {
            return Some((rk.as_str(), rv));
        }
    }

    let target_id_key = (!u_id.is_empty()).then(|| viewer_key(&p, u_id));
    let target_name_key = (!u_name.is_empty()).then(|| viewer_key(&p, u_name));

    for (k, v) in viewers {
        let k_lower = k.to_lowercase();
        if target_id_key.as_deref() == Some(k_lower.as_str()) {
            return Some((k.as_str(), v));
        }
        if target_name_key.as_deref() == Some(k_lower.as_str()) {
            return Some((k.as_str(), v));
        }
        for acc in v.effective_accounts() {
            if !acc.platform.is_empty() && !acc.platform.eq_ignore_ascii_case(&p) {
                continue;
            }
            let acc_norm = normalize_handle(&acc.user_id);
            if acc_norm.is_empty() {
                continue;
            }
            if (!u_id_norm.is_empty() && acc_norm == u_id_norm)
                || (!u_name_norm.is_empty() && acc_norm == u_name_norm)
            {
                return Some((k.as_str(), v));
            }
        }
        if !u_name.is_empty()
            && k.eq_ignore_ascii_case(u_name)
            && (v.platform.eq_ignore_ascii_case(&p) || v.platform.is_empty())
        {
            return Some((k.as_str(), v));
        }
        if !u_id.is_empty()
            && k.eq_ignore_ascii_case(u_id)
            && (v.platform.eq_ignore_ascii_case(&p) || v.platform.is_empty())
        {
            return Some((k.as_str(), v));
        }
    }

    None
}

/// Finds a viewer profile using case-insensitive matching across platform, user ID, and username.
pub fn lookup_viewer<'a>(
    viewers: &'a BTreeMap<String, ViewerConfig>,
    platform: &str,
    user_id: &str,
    user_name: &str,
) -> Option<&'a ViewerConfig> {
    lookup_viewer_with_key(viewers, platform, user_id, user_name).map(|(_, v)| v)
}

fn default_overrides() -> PlatformOverrides {
    PlatformOverrides {
        speak_names: true,
        naturalize_names: true,
        coalesce_consecutive_seconds: DEFAULT_COALESCE_CONSECUTIVE_SECONDS,
        speak_emotes: false,
        deduplicate_emotes: true,
        strip_emote_prefixes: true,
        max_duplicate_words: 2,
        speak_platform_name: false,
        default_voice: String::new(),
        default_speed: 1.0,
        ..Default::default()
    }
}

fn notif(enabled: bool, template: &str, threshold: f64) -> NotificationEventConfig {
    NotificationEventConfig {
        enabled,
        template: template.to_string(),
        voice: String::new(),
        pitch: 0.0,
        sound_file: String::new(),
        threshold,
    }
}

fn default_platforms() -> BTreeMap<String, PlatformConfig> {
    let default_read_roles = || {
        vec![
            "broadcaster".to_string(),
            "mod".to_string(),
            "vip".to_string(),
            "subscriber".to_string(),
        ]
    };
    let mut map = BTreeMap::new();

    map.insert(
        "twitch".to_string(),
        PlatformConfig {
            enabled: false,
            ever_enabled: true,
            account_name: String::new(),
            tikfinity_outbound_enabled: false,
            read_rules: ReadRules {
                all_chat: true,
                prefix: "!tts".to_string(),
                prefix_only: false,
                ignore_prefixes: true,
                ignored_prefixes: vec!["!".to_string()],
                role_gated: false,
                roles: default_read_roles(),
                min_fan_club_level: 0,
                paid_only: false,
            },
            custom_reward_id: String::new(),
            mod_commands_enabled: false,
            notifications: BTreeMap::from([
                (
                    "follow".into(),
                    notif(false, "{user} is now following!", 0.0),
                ),
                ("sub".into(), notif(true, "{user} just subscribed!", 0.0)),
                (
                    "resub".into(),
                    notif(
                        true,
                        "{user} resubscribed for {months} months! {message}",
                        0.0,
                    ),
                ),
                (
                    "gift_sub".into(),
                    notif(true, "{user} gifted {count} subscriptions!", 1.0),
                ),
                (
                    "sub_upgrade".into(),
                    notif(true, "{user} upgraded their subscription! {message}", 0.0),
                ),
                (
                    "watch_streak".into(),
                    notif(
                        true,
                        "{user} is on a {count} stream watch streak! {message}",
                        0.0,
                    ),
                ),
                (
                    "cheer".into(),
                    notif(true, "{user} cheered {bits} bits: {message}", 100.0),
                ),
                (
                    "bits_badge_tier".into(),
                    notif(
                        true,
                        "{user} unlocked the {amount} bits badge! {message}",
                        0.0,
                    ),
                ),
                (
                    "raid".into(),
                    notif(true, "{user} raided with {viewers} viewers!", 5.0),
                ),
                (
                    "outgoing_raid".into(),
                    notif(true, "Raiding {user} with {viewers} viewers!", 0.0),
                ),
                (
                    "redemption".into(),
                    notif(true, "{user} redeemed {reward}: {message}", 0.0),
                ),
                (
                    "charity_donation".into(),
                    notif(
                        true,
                        "{user} donated {amount} {currency} to {reward}! {message}",
                        0.0,
                    ),
                ),
                (
                    "announcement".into(),
                    notif(false, "Announcement from {user}: {message}", 0.0),
                ),
            ]),
            overrides: default_overrides(),
        },
    );

    map.insert(
        "youtube".to_string(),
        PlatformConfig {
            enabled: false,
            ever_enabled: true,
            account_name: String::new(),
            tikfinity_outbound_enabled: false,
            read_rules: ReadRules {
                all_chat: true,
                prefix: "!tts".to_string(),
                prefix_only: false,
                ignore_prefixes: true,
                ignored_prefixes: vec!["!".to_string()],
                role_gated: false,
                roles: default_read_roles(),
                min_fan_club_level: 0,
                paid_only: false,
            },
            custom_reward_id: String::new(),
            mod_commands_enabled: false,
            notifications: BTreeMap::from([
                (
                    "super_chat".into(),
                    notif(true, "{user} sent {amount} {currency}! {message}", 0.0),
                ),
                (
                    "super_sticker".into(),
                    notif(
                        true,
                        "{user} sent a {amount} {currency} super sticker!",
                        0.0,
                    ),
                ),
                ("gift".into(), notif(true, "{user} sent {gift}!", 0.0)),
                (
                    "sub".into(),
                    notif(true, "{user} just became a member!", 0.0),
                ),
                (
                    "resub".into(),
                    notif(
                        true,
                        "{user} has been a member for {months} months! {message}",
                        0.0,
                    ),
                ),
                (
                    "gift_sub".into(),
                    notif(true, "{user} gifted {count} memberships!", 0.0),
                ),
                (
                    "gift_redemption".into(),
                    notif(
                        false,
                        "{user} received a gift membership from {recipient}!",
                        0.0,
                    ),
                ),
                (
                    "raid".into(),
                    notif(true, "{user} raided with a live redirect!", 0.0),
                ),
                (
                    "charity_donation".into(),
                    notif(true, "{user} donated {amount} {currency}! {message}", 0.0),
                ),
            ]),
            overrides: default_overrides(),
        },
    );

    map.insert(
        "tiktok".to_string(),
        PlatformConfig {
            enabled: false,
            ever_enabled: true,
            account_name: String::new(),
            tikfinity_outbound_enabled: false,
            read_rules: ReadRules {
                all_chat: true,
                prefix: "!tts".to_string(),
                prefix_only: false,
                ignore_prefixes: true,
                ignored_prefixes: vec!["!".to_string()],
                role_gated: false,
                roles: default_read_roles(),
                min_fan_club_level: 1,
                paid_only: false,
            },
            custom_reward_id: String::new(),
            mod_commands_enabled: false,
            notifications: BTreeMap::from([
                (
                    "gift".into(),
                    notif(true, "{user} sent {count} {gift}!", 0.0),
                ),
                ("sub".into(), notif(true, "{user} became a Super Fan!", 0.0)),
                (
                    "resub".into(),
                    notif(
                        true,
                        "{user} has been a Super Fan for {months} months!",
                        0.0,
                    ),
                ),
                (
                    "gift_sub".into(),
                    notif(true, "{user} gifted {count} Super Fan memberships!", 1.0),
                ),
                (
                    "follow".into(),
                    notif(false, "{user} followed on TikTok!", 0.0),
                ),
                (
                    "share".into(),
                    notif(false, "{user} shared the stream!", 0.0),
                ),
            ]),
            overrides: default_overrides(),
        },
    );

    map.insert(
        "kick".to_string(),
        PlatformConfig {
            enabled: false,
            ever_enabled: true,
            account_name: String::new(),
            tikfinity_outbound_enabled: false,
            read_rules: ReadRules {
                all_chat: true,
                prefix: "!tts".to_string(),
                prefix_only: false,
                ignore_prefixes: true,
                ignored_prefixes: vec!["!".to_string()],
                role_gated: false,
                roles: vec![
                    "broadcaster".to_string(),
                    "mod".to_string(),
                    "vip".to_string(),
                    "og".to_string(),
                    "subscriber".to_string(),
                ],
                min_fan_club_level: 0,
                paid_only: false,
            },
            custom_reward_id: String::new(),
            mod_commands_enabled: false,
            notifications: BTreeMap::from([
                (
                    "follow".into(),
                    notif(false, "{user} followed on Kick!", 0.0),
                ),
                (
                    "sub".into(),
                    notif(true, "{user} just subscribed on Kick!", 0.0),
                ),
                (
                    "resub".into(),
                    notif(true, "{user} resubscribed for {months} months!", 0.0),
                ),
                (
                    "gift_sub".into(),
                    notif(true, "{user} gifted {count} subscriptions!", 1.0),
                ),
                (
                    "raid".into(),
                    notif(true, "{user} hosted with {viewers} viewers!", 1.0),
                ),
                (
                    "gift".into(),
                    notif(true, "{user} sent {count} {gift}: {message}", 1.0),
                ),
                (
                    "redemption".into(),
                    notif(true, "{user} redeemed {reward}: {message}", 0.0),
                ),
            ]),
            overrides: default_overrides(),
        },
    );

    map
}

/// Returns a new `Config` initialized with production defaults.
pub fn default_config() -> Config {
    Config {
        version: CURRENT_VERSION,
        loaded_schema_version: CURRENT_VERSION,
        ui_scale: "1.0".to_string(),
        window_width: DEFAULT_WINDOW_WIDTH,
        window_height: DEFAULT_WINDOW_HEIGHT,
        window_maximized: false,
        tray: TrayConfig {
            keep_in_tray_on_close: Some(true),
            start_minimized_to_tray: false,
        },
        update: UpdateConfig::default(),
        audio: AudioConfig::default(),
        tts: TTSConfig::default(),
        safety: SafetyConfig::default(),
        queue: QueueConfig::default(),
        bots: BotConfig::default(),
        logging: LoggingConfig::default(),
        websocket: WebSocketConfig::default(),
        remote: default_remote_config(),
        translation: TranslationConfig::default(),
        voice_detection: VoiceDetectionConfig::default(),
        voice_subtitles: VoiceSubtitlesConfig::default(),
        plugins: PluginsConfig::default(),
        bot: default_bot_automation_config(),
        global_chat_rules: GlobalChatRules::default(),
        viewers: BTreeMap::new(),
        platforms: default_platforms(),
        extra: BTreeMap::new(),
    }
}

/// Returns the standard configuration file path on the host system.
pub fn config_path() -> Result<PathBuf> {
    let dir = dirs::config_dir().ok_or(ConfigError::MissingConfigDir)?;
    Ok(dir
        .join("com.github.mrpoundsign.towncrier")
        .join("config.json"))
}

// ---------- Effective methods on Config ----------

impl Config {
    pub fn effective_remote_enabled(&self) -> bool {
        self.remote.enabled && !self.remote.endpoint_url.trim().is_empty()
    }

    pub fn effective_remote_tts_enabled(&self) -> bool {
        self.effective_remote_enabled() && self.remote.offload_tts
    }

    pub fn is_tts_model_offloaded(&self, family: &str) -> bool {
        if !self.effective_remote_tts_enabled() {
            return false;
        }
        let mut fam = family.trim().to_lowercase();
        if fam == "kokoro_intl" {
            fam = "kokoro".to_string();
        }
        self.remote.effective_tts_models().contains(&fam)
    }

    pub fn effective_remote_tts_models(&self, required: &[&str]) -> Vec<String> {
        if !self.effective_remote_tts_enabled() {
            return Vec::new();
        }
        let allowed = self.remote.effective_tts_models();
        if allowed.is_empty() {
            return Vec::new();
        }
        let mut out = Vec::with_capacity(required.len());
        let mut seen = BTreeSet::new();
        for raw in required {
            let mut fam = raw.trim().to_lowercase();
            if fam == "kokoro_intl" {
                fam = "kokoro".to_string();
            }
            if fam.is_empty() || !allowed.contains(&fam) {
                continue;
            }
            if seen.insert(fam.clone()) {
                out.push(fam);
            }
        }
        out
    }

    pub fn effective_local_tts_models(&self, required: &[&str]) -> Vec<String> {
        let remote_set: BTreeSet<String> = self
            .effective_remote_tts_models(required)
            .into_iter()
            .collect();
        let mut out = Vec::with_capacity(required.len());
        let mut seen = BTreeSet::new();
        for raw in required {
            let mut fam = raw.trim().to_lowercase();
            if fam == "kokoro_intl" {
                fam = "kokoro".to_string();
            }
            if fam.is_empty() || remote_set.contains(&fam) {
                continue;
            }
            if seen.insert(fam.clone()) {
                out.push(fam);
            }
        }
        out
    }

    pub fn effective_remote_stt_enabled(&self) -> bool {
        self.effective_remote_enabled() && self.remote.offload_stt
    }

    pub fn effective_remote_translate_enabled(&self) -> bool {
        self.effective_remote_enabled() && self.remote.offload_translate
    }

    pub fn set_voice_detection_enabled(&mut self, enabled: bool) {
        self.voice_detection.enabled = Some(enabled);
    }

    pub fn effective_voice_detection_enabled(&self) -> bool {
        if let Some(enabled) = self.voice_detection.enabled {
            return enabled;
        }
        self.voice_subtitles.enabled || self.bot.has_enabled_voice_commands()
    }

    pub fn effective_voice_subtitles_enabled(&self) -> bool {
        self.effective_voice_detection_enabled() && self.voice_subtitles.enabled
    }

    pub fn effective_voice_commands_enabled(&self) -> bool {
        self.effective_voice_detection_enabled() && self.bot.has_enabled_voice_commands()
    }

    pub fn effective_subtitles_overlay_enabled(&self) -> bool {
        self.websocket.subtitles_overlay_enabled && self.effective_voice_subtitles_enabled()
    }

    /// Returns `(control_enabled, tts_overlay_enabled, chat_overlay_enabled, any_enabled)`.
    pub fn effective_websocket_features(&self) -> (bool, bool, bool, bool) {
        let control = self.websocket.enabled;
        let tts_overlay = self.websocket.tts_overlay_enabled && self.tts.enabled;
        let chat_overlay = self.websocket.chat_overlay_enabled && self.logging.enabled;
        let subtitles_overlay = self.effective_subtitles_overlay_enabled();
        let any = control || tts_overlay || chat_overlay || subtitles_overlay;
        (control, tts_overlay, chat_overlay, any)
    }

    pub fn resolve_live_log_preset(&self, preset_id: &str) -> LiveLogPreset {
        let defaults = default_live_log_presets();
        let presets: &[LiveLogPreset] = if !self.logging.live_logs.is_empty() {
            &self.logging.live_logs
        } else {
            &defaults
        };
        let target = preset_id.trim();
        if !target.is_empty() {
            if let Some(p) = presets.iter().find(|p| {
                p.id.trim().eq_ignore_ascii_case(target)
                    || p.name.trim().eq_ignore_ascii_case(target)
            }) {
                return p.clone();
            }
        }
        presets
            .first()
            .cloned()
            .unwrap_or_else(|| defaults[0].clone())
    }

    pub fn effective_obs_mic_mute_sync_enabled(&self) -> bool {
        self.audio.obs_mic_mute_sync_enabled || self.voice_subtitles.obs_mute_sync_enabled
    }

    pub fn effective_obs_mic_mute_sync_input(&self) -> String {
        let v = self.audio.obs_mic_mute_sync_input.trim();
        if !v.is_empty() {
            v.to_string()
        } else {
            self.voice_subtitles.obs_mute_sync_input.trim().to_string()
        }
    }

    /// Returns the effective base TTS pitch offset in semitones `[-12.0, +12.0]` for a platform.
    pub fn effective_chat_pitch(&self, platform: &str) -> f32 {
        let mut pitch = clamp_pitch_semitones(self.global_chat_rules.default_pitch);
        if let Some(p) = self.platforms.get(platform) {
            let ov = &p.overrides;
            if normalize_voice_override_mode(&ov.voice_override_mode) == OVERRIDE_MODE_CUSTOM
                || ov.override_rules
            {
                pitch = clamp_pitch_semitones(ov.default_pitch);
            }
        }
        pitch
    }

    pub fn effective_chat_rules(&self, platform: &str) -> EffectiveChatRules {
        let mut speak_names = self.global_chat_rules.speak_names;
        let mut speak_emotes = self.global_chat_rules.speak_emotes;
        let mut deduplicate_emotes = self.global_chat_rules.deduplicate_emotes;
        let mut max_duplicate_words = self.global_chat_rules.max_duplicate_words;
        let mut speak_platform_name = self.global_chat_rules.speak_platform_name;
        let mut voice = self.global_chat_rules.default_voice.clone();
        let mut speed = self.global_chat_rules.default_speed;

        if let Some(p) = self.platforms.get(platform) {
            let ov = &p.overrides;
            match normalize_bool_override_mode(&ov.speak_names_mode) {
                OVERRIDE_MODE_ON => speak_names = true,
                OVERRIDE_MODE_OFF => speak_names = false,
                _ if ov.override_rules => speak_names = ov.speak_names,
                _ => {}
            }
            match normalize_bool_override_mode(&ov.speak_emotes_mode) {
                OVERRIDE_MODE_ON => speak_emotes = true,
                OVERRIDE_MODE_OFF => speak_emotes = false,
                _ if ov.override_rules => speak_emotes = ov.speak_emotes,
                _ => {}
            }
            match normalize_bool_override_mode(&ov.deduplicate_emotes_mode) {
                OVERRIDE_MODE_ON => deduplicate_emotes = true,
                OVERRIDE_MODE_OFF => deduplicate_emotes = false,
                _ if ov.override_rules => deduplicate_emotes = ov.deduplicate_emotes,
                _ => {}
            }
            let dup_mode = normalize_duplicate_words_override_mode(&ov.max_duplicate_words_mode);
            match dup_mode.as_str() {
                OVERRIDE_MODE_OFF => max_duplicate_words = -1,
                OVERRIDE_MODE_GLOBAL if ov.override_rules => {
                    max_duplicate_words = ov.max_duplicate_words
                }
                OVERRIDE_MODE_GLOBAL => {}
                other => {
                    if let Ok(n) = other.parse::<i32>() {
                        max_duplicate_words = n;
                    }
                }
            }
            match normalize_bool_override_mode(&ov.speak_platform_name_mode) {
                OVERRIDE_MODE_ON => speak_platform_name = true,
                OVERRIDE_MODE_OFF => speak_platform_name = false,
                _ if ov.override_rules => speak_platform_name = ov.speak_platform_name,
                _ => {}
            }
            if normalize_voice_override_mode(&ov.voice_override_mode) == OVERRIDE_MODE_CUSTOM
                || ov.override_rules
            {
                if !ov.default_voice.is_empty() {
                    voice = ov.default_voice.clone();
                }
                if ov.default_speed > 0.0 {
                    speed = ov.default_speed;
                }
            }
        }

        EffectiveChatRules {
            speak_names,
            speak_emotes,
            deduplicate_emotes,
            max_duplicate_words,
            speak_platform_name,
            voice,
            speed,
        }
    }

    pub fn effective_naturalize_names(&self, platform: &str) -> bool {
        let mut val = self.global_chat_rules.naturalize_names;
        if let Some(p) = self.platforms.get(platform) {
            let ov = &p.overrides;
            match normalize_bool_override_mode(&ov.naturalize_names_mode) {
                OVERRIDE_MODE_ON => val = true,
                OVERRIDE_MODE_OFF => val = false,
                _ if ov.override_rules => val = ov.naturalize_names,
                _ => {}
            }
        }
        val
    }

    pub fn effective_strip_emote_prefixes(&self, platform: &str) -> bool {
        let mut val = self.global_chat_rules.strip_emote_prefixes;
        if let Some(p) = self.platforms.get(platform) {
            match normalize_bool_override_mode(&p.overrides.strip_emote_prefixes_mode) {
                OVERRIDE_MODE_ON => val = true,
                OVERRIDE_MODE_OFF => val = false,
                _ => {}
            }
        }
        val
    }

    pub fn effective_coalesce_seconds(&self, platform: &str) -> i32 {
        if !self.effective_chat_rules(platform).speak_names {
            return 0;
        }
        let mut val = self.global_chat_rules.coalesce_consecutive_seconds;
        if val == 0 {
            val = DEFAULT_COALESCE_CONSECUTIVE_SECONDS;
        }
        if let Some(p) = self.platforms.get(platform) {
            let ov = &p.overrides;
            let mode = normalize_coalesce_override_mode(&ov.coalesce_consecutive_mode);
            match mode.as_str() {
                OVERRIDE_MODE_OFF => val = -1,
                OVERRIDE_MODE_GLOBAL => {
                    if ov.override_rules && ov.coalesce_consecutive_seconds != 0 {
                        val = ov.coalesce_consecutive_seconds;
                    }
                }
                other => {
                    if let Ok(n) = other.parse::<i32>() {
                        val = n;
                    }
                }
            }
        }
        val.max(0)
    }

    pub fn effective_mention_rules(&self, platform: &str) -> (&'static str, bool, bool) {
        let mut mode = normalize_ignore_mentions_mode(&self.global_chat_rules.ignore_mentions_mode);
        let mut allow_broadcaster = self.global_chat_rules.allow_broadcaster_mentions;
        let mut play_alert = self.global_chat_rules.play_alert_on_ignored_mention;

        if let Some(p) = self.platforms.get(platform) {
            let ov = &p.overrides;
            match normalize_ignore_mentions_override_mode(&ov.ignore_mentions_override) {
                m @ (IGNORE_MENTIONS_OFF
                | IGNORE_MENTIONS_REPLIES_AND_LEADING
                | IGNORE_MENTIONS_ALL) => mode = m,
                _ if ov.override_rules => {
                    mode = normalize_ignore_mentions_mode(&ov.ignore_mentions_mode);
                }
                _ => {}
            }
            match normalize_bool_override_mode(&ov.allow_broadcaster_mentions_mode) {
                OVERRIDE_MODE_ON => allow_broadcaster = true,
                OVERRIDE_MODE_OFF => allow_broadcaster = false,
                _ if ov.override_rules => allow_broadcaster = ov.allow_broadcaster_mentions,
                _ => {}
            }
            match normalize_bool_override_mode(&ov.play_alert_on_ignored_mention_mode) {
                OVERRIDE_MODE_ON => play_alert = true,
                OVERRIDE_MODE_OFF => play_alert = false,
                _ if ov.override_rules => play_alert = ov.play_alert_on_ignored_mention,
                _ => {}
            }
        }

        (mode, allow_broadcaster, play_alert)
    }

    pub fn effective_chatter_voice_rules(&self, platform: &str) -> (bool, bool) {
        let mut hash_voices = self.global_chat_rules.hash_chatter_voices;
        let mut smart_gender = self.global_chat_rules.smart_gender_voices;

        if let Some(p) = self.platforms.get(platform) {
            let ov = &p.overrides;
            match normalize_bool_override_mode(&ov.hash_chatter_voices_mode) {
                OVERRIDE_MODE_ON => hash_voices = true,
                OVERRIDE_MODE_OFF => hash_voices = false,
                _ if ov.override_rules => hash_voices = ov.hash_chatter_voices,
                _ => {}
            }
            match normalize_bool_override_mode(&ov.smart_gender_voices_mode) {
                OVERRIDE_MODE_ON => smart_gender = true,
                OVERRIDE_MODE_OFF => smart_gender = false,
                _ if ov.override_rules => smart_gender = ov.smart_gender_voices,
                _ => {}
            }
        }

        (hash_voices, smart_gender)
    }

    pub fn effective_translation_enabled(&self, platform: &str) -> bool {
        if let Some(p) = self.platforms.get(platform) {
            match normalize_bool_override_mode(&p.overrides.translate_mode) {
                OVERRIDE_MODE_ON => return true,
                OVERRIDE_MODE_OFF => return false,
                _ => {}
            }
        }
        self.translation.enabled
    }

    pub fn effective_anti_spam_rules(&self, platform: &str) -> (bool, bool, i32) {
        let mut strip_zalgo = self.global_chat_rules.strip_zalgo;
        let mut strip_ascii = self.global_chat_rules.strip_ascii_art;
        let mut window_sec = self.global_chat_rules.deduplicate_copypasta_window_seconds;
        if window_sec == 0 {
            window_sec = DEFAULT_COPYPASTA_WINDOW_SECONDS;
        }

        if let Some(p) = self.platforms.get(platform) {
            let ov = &p.overrides;
            match normalize_bool_override_mode(&ov.strip_zalgo_mode) {
                OVERRIDE_MODE_ON => strip_zalgo = true,
                OVERRIDE_MODE_OFF => strip_zalgo = false,
                _ => {}
            }
            match normalize_bool_override_mode(&ov.strip_ascii_art_mode) {
                OVERRIDE_MODE_ON => strip_ascii = true,
                OVERRIDE_MODE_OFF => strip_ascii = false,
                _ => {}
            }
            let mode = normalize_coalesce_override_mode(&ov.deduplicate_copypasta_mode);
            match mode.as_str() {
                OVERRIDE_MODE_OFF => window_sec = -1,
                OVERRIDE_MODE_GLOBAL => {}
                other => {
                    if let Ok(n) = other.parse::<i32>() {
                        window_sec = n;
                    }
                }
            }
        }

        (strip_zalgo, strip_ascii, window_sec.max(0))
    }
}

// ---------- Path guard & JSON deep-merge helpers ----------

/// Lexically normalizes a path (resolving `.` and `..` without touching the filesystem).
#[cfg(test)]
fn lexical_clean(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for comp in path.components() {
        match comp {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other.as_os_str()),
        }
    }
    out
}

/// Ensures unit tests never write outside `std::env::temp_dir()`.
pub(crate) fn check_test_path_write_allowed(path: &Path) -> Result<()> {
    #[cfg(test)]
    {
        let temp_dir = lexical_clean(&std::env::temp_dir());
        let abs = if path.is_absolute() {
            path.to_path_buf()
        } else {
            std::env::current_dir()
                .map_err(|e| ConfigError::Io("resolve current dir".to_string(), e))?
                .join(path)
        };
        let clean = lexical_clean(&abs);
        if !clean.starts_with(&temp_dir) {
            return Err(ConfigError::TestIsolation(
                "refusing to write outside of temporary directory during unit tests".to_string(),
            ));
        }
    }
    let _ = path;
    Ok(())
}

/// Merges `overlay` JSON onto `base` JSON recursively for objects, replacing scalars/arrays/nulls.
/// Matches Go's `json.Unmarshal(raw, defaultCfg)` semantics while clearing specific slice/flag sentinels first.
fn merge_json_value(base: &mut serde_json::Value, overlay: serde_json::Value) {
    match (base, overlay) {
        (serde_json::Value::Object(base_map), serde_json::Value::Object(ov_map)) => {
            for (k, v) in ov_map {
                match base_map.get_mut(&k) {
                    Some(existing) if existing.is_object() && v.is_object() => {
                        merge_json_value(existing, v);
                    }
                    _ => {
                        base_map.insert(k, v);
                    }
                }
            }
        }
        (base_slot, ov_val) => {
            *base_slot = ov_val;
        }
    }
}

/// Parses `raw_json` on top of a `DefaultConfig` baseline matching Go `Load` / `ParseBackup` semantics.
pub(crate) fn parse_config_bytes_onto_default(raw_json: &[u8]) -> Result<Config> {
    let overlay: serde_json::Value = serde_json::from_slice(raw_json)
        .map_err(|e| ConfigError::Json("parse config json".to_string(), e))?;

    let mut base_cfg = default_config();
    base_cfg.version = 0;
    base_cfg.tts.preset.clear();
    base_cfg.tts.enabled_models.clear();
    base_cfg.translation.providers.clear();
    base_cfg.voice_subtitles.spoken_languages.clear();
    base_cfg.voice_subtitles.target_languages.clear();
    base_cfg.bot.deck_export_migrated = false;

    let mut base_val = serde_json::to_value(&base_cfg)
        .map_err(|e| ConfigError::Json("serialize default config".to_string(), e))?;

    // Ensure cleared array fields serialize as empty/absent so omitted JSON keys stay empty prior to migrate().
    if let Some(obj) = base_val.as_object_mut() {
        obj.insert("version".to_string(), serde_json::json!(0));
        if let Some(tts) = obj
            .get_mut("tts")
            .and_then(serde_json::Value::as_object_mut)
        {
            tts.remove("preset");
            tts.remove("enabled_models");
        }
        if let Some(tr) = obj
            .get_mut("translation")
            .and_then(serde_json::Value::as_object_mut)
        {
            tr.remove("providers");
        }
        if let Some(vs) = obj
            .get_mut("voice_subtitles")
            .and_then(serde_json::Value::as_object_mut)
        {
            vs.remove("spoken_languages");
            vs.remove("target_languages");
        }
        if let Some(bot) = obj
            .get_mut("bot")
            .and_then(serde_json::Value::as_object_mut)
        {
            bot.insert("deck_export_migrated".to_string(), serde_json::json!(false));
        }
    }

    // Handle null values on structs/maps/arrays gracefully by stripping nulls where serde expects non-null types.
    strip_nulls_for_merge(&mut base_val, overlay);

    serde_json::from_value(base_val)
        .map_err(|e| ConfigError::Json("parse config json".to_string(), e))
}

fn strip_nulls_for_merge(base: &mut serde_json::Value, overlay: serde_json::Value) {
    match (base, overlay) {
        (serde_json::Value::Object(base_map), serde_json::Value::Object(ov_map)) => {
            for (k, v) in ov_map {
                if v.is_null() {
                    // Preserve Option<T> fields as null, ignore null for non-option structs/maps/arrays/strings.
                    if matches!(
                        k.as_str(),
                        "enabled"
                            | "keep_in_tray_on_close"
                            | "wake_sound_enabled"
                            | "live_partials"
                            | "auto_seed_chatters"
                            | "auto_seed_voice_commands"
                            | "log_stt"
                            | "use_chat_overlay_style"
                            | "case_insensitive"
                            | "deck_visual"
                            | "obs_transform"
                            | "position_x"
                            | "position_y"
                            | "scale_x"
                            | "scale_y"
                            | "rotation"
                            | "crop_left"
                            | "crop_right"
                            | "crop_top"
                            | "crop_bottom"
                    ) {
                        base_map.insert(k, serde_json::Value::Null);
                    }
                    continue;
                }
                match base_map.get_mut(&k) {
                    Some(existing) if existing.is_object() && v.is_object() => {
                        strip_nulls_for_merge(existing, v);
                    }
                    _ => {
                        base_map.insert(k, v);
                    }
                }
            }
        }
        (base_slot, ov_val) => {
            merge_json_value(base_slot, ov_val);
        }
    }
}

// ---------- Load / Save ----------

/// Loads configuration from `path`. Returns `Config::default()` if the file does not exist
/// (after checking legacy config directories for one-time migration).
pub fn load(path: &Path) -> Result<Config> {
    if path.as_os_str().is_empty() {
        return Err(ConfigError::InvalidInput(
            "cannot load config: explicit path must be provided".to_string(),
        ));
    }

    let _guard = FILE_LOCK.lock();

    let data = match std::fs::read(path) {
        Ok(d) => d,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            if let Some(config_dir) = dirs::config_dir() {
                let candidates = [
                    config_dir.join("TownCrier").join("config.json"),
                    config_dir
                        .join("com.github.mrpoundsign.octochorpebot")
                        .join("config.json"),
                    config_dir.join("OctochorpeBot").join("config.json"),
                ];
                for legacy_path in candidates {
                    if let Ok(legacy_data) = std::fs::read(&legacy_path) {
                        if let Ok(mut cfg) = parse_config_bytes_onto_default(&legacy_data) {
                            let _ = migrate(&mut cfg);
                            let _ = save_locked(path, &mut cfg);
                            return Ok(cfg);
                        }
                    }
                }
            }
            return Ok(default_config());
        }
        Err(e) => return Err(ConfigError::Io("read config file".to_string(), e)),
    };

    let mut cfg = parse_config_bytes_onto_default(&data)?;
    let needs_deck_export_save = !cfg.bot.deck_export_migrated && !cfg.bot.actions.is_empty();

    let raw_version = if cfg.version <= 0 { 1 } else { cfg.version };
    cfg.loaded_schema_version = raw_version;

    if raw_version < CURRENT_VERSION {
        create_pre_migration_config_backup(path, &data, raw_version)?;
    }

    migrate(&mut cfg)?;

    if raw_version < CURRENT_VERSION || needs_deck_export_save {
        let _ = save_locked(path, &mut cfg);
    }

    Ok(cfg)
}

/// Atomically writes configuration to `path` via a temp file in the same directory and rename.
pub fn save(path: &Path, cfg: &Config) -> Result<()> {
    let _guard = FILE_LOCK.lock();
    let mut cfg_copy = cfg.clone();
    save_locked(path, &mut cfg_copy)
}

fn save_locked(path: &Path, cfg: &mut Config) -> Result<()> {
    if path.as_os_str().is_empty() {
        return Err(ConfigError::InvalidInput(
            "cannot save config: explicit path must be provided".to_string(),
        ));
    }
    check_test_path_write_allowed(path)?;

    let dir = path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    std::fs::create_dir_all(dir)
        .map_err(|e| ConfigError::Io("create config directory".to_string(), e))?;

    let data = serde_json::to_vec_pretty(cfg)
        .map_err(|e| ConfigError::Json("marshal config".to_string(), e))?;

    let tmp_file = dir.join(format!(".config.tmp.{}", std::process::id()));
    std::fs::write(&tmp_file, &data)
        .map_err(|e| ConfigError::Io("write temporary config".to_string(), e))?;

    if let Err(e) = std::fs::rename(&tmp_file, path) {
        let _ = std::fs::remove_file(&tmp_file);
        return Err(ConfigError::Io("atomic rename config".to_string(), e));
    }

    if cfg.version > 0 {
        cfg.loaded_schema_version = cfg.version;
    }

    Ok(())
}

// ---------- Migration ----------

pub(crate) fn voice_family_from_id(voice_id: &str) -> &'static str {
    let id = voice_id.trim().to_lowercase();
    if id.is_empty() {
        return "";
    }
    if let Some((prefix, _)) = id.split_once(':') {
        match prefix {
            "supertonic" => return "supertonic",
            "kokoro" => return "kokoro",
            "kokoro_intl" => return "kokoro_intl",
            "kitten_mini" => return "kitten_mini",
            "kitten_nano" => return "kitten_nano",
            "piper" => return "piper",
            "kokoro_blend" => return "kokoro",
            "supertonic_blend" => return "supertonic",
            _ => {}
        }
    }
    let raw = id.strip_prefix("kokoro:").unwrap_or(&id);
    if raw.len() >= 3 && raw.as_bytes()[2] == b'_' {
        match &raw[..2] {
            "ef" | "em" | "ff" | "hf" | "hm" | "if" | "im" | "jf" | "jm" | "pf" | "pm" | "zf"
            | "zm" => return "kokoro_intl",
            _ => {}
        }
    }
    "kokoro"
}

pub(crate) fn migrate(cfg: &mut Config) -> Result<()> {
    cfg.version = CURRENT_VERSION;

    if cfg.tts.enabled_models.is_empty() {
        cfg.tts.enabled_models = cfg.tts.effective_enabled_models();
    }
    cfg.tts.custom_blends = normalize_custom_voice_blends(&cfg.tts.custom_blends);
    cfg.global_chat_rules.auto_blend_count =
        normalize_auto_blend_count(cfg.global_chat_rules.auto_blend_count);

    let mut enabled_set: BTreeSet<String> = cfg
        .tts
        .enabled_models
        .iter()
        .map(|m| m.trim().to_lowercase())
        .collect();
    let mut ensure_voice_family = |voice_id: &str| {
        let fam = voice_family_from_id(voice_id);
        if !fam.is_empty() && enabled_set.insert(fam.to_string()) {
            cfg.tts.enabled_models.push(fam.to_string());
        }
    };
    ensure_voice_family(&cfg.global_chat_rules.default_voice);
    for v in cfg.viewers.values() {
        if !v.ignored {
            ensure_voice_family(&v.voice);
        }
    }
    for p in cfg.platforms.values() {
        if p.overrides.override_rules
            || normalize_voice_override_mode(&p.overrides.voice_override_mode)
                == OVERRIDE_MODE_CUSTOM
        {
            ensure_voice_family(&p.overrides.default_voice);
        }
        for n in p.notifications.values() {
            if n.enabled {
                ensure_voice_family(&n.voice);
            }
        }
    }

    if cfg.tts.preset.is_empty() {
        cfg.tts.preset = if cfg.tts.use_gpu || cfg.tts.enabled_models.len() > 1 {
            "custom".to_string()
        } else if cfg.tts.enabled_models.len() == 1 && cfg.tts.enabled_models[0] == "supertonic" {
            "fast_lean".to_string()
        } else {
            "balanced".to_string()
        };
    }
    if cfg.tts.max_clause_words <= 0 {
        cfg.tts.max_clause_words = 12;
    }
    cfg.tts.output_mode = normalize_tts_output_mode(&cfg.tts.output_mode).to_string();
    if cfg.tts.idle_timeout_seconds <= 0 {
        cfg.tts.idle_timeout_seconds = DEFAULT_IDLE_TIMEOUT_SECONDS;
    }
    cfg.audio.outputs = normalize_audio_outputs(&cfg.audio.outputs);
    cfg.audio.spatial_audio = normalize_spatial_audio_config(cfg.audio.spatial_audio.clone());
    cfg.audio.mic_gate_mode = normalize_mic_gate_mode(&cfg.audio.mic_gate_mode).to_string();
    if cfg.audio.mic_threshold_db == 0.0
        || cfg.audio.mic_threshold_db < -58.0
        || cfg.audio.mic_threshold_db > -5.0
    {
        cfg.audio.mic_threshold_db = DEFAULT_MIC_THRESHOLD_DB;
    }
    if cfg.audio.mic_duck_level <= 0.0 || cfg.audio.mic_duck_level > 1.0 {
        cfg.audio.mic_duck_level = DEFAULT_MIC_DUCK_LEVEL;
    }
    if cfg.audio.mic_release_ms <= 0 {
        cfg.audio.mic_release_ms = DEFAULT_MIC_RELEASE_MS;
    }
    if !cfg.audio.obs_mic_mute_sync_enabled && cfg.voice_subtitles.obs_mute_sync_enabled {
        cfg.audio.obs_mic_mute_sync_enabled = true;
    }
    if cfg.audio.obs_mic_mute_sync_input.trim().is_empty()
        && !cfg.voice_subtitles.obs_mute_sync_input.trim().is_empty()
    {
        cfg.audio.obs_mic_mute_sync_input =
            cfg.voice_subtitles.obs_mute_sync_input.trim().to_string();
    }
    cfg.audio.obs_mic_mute_sync_input = cfg.audio.obs_mic_mute_sync_input.trim().to_string();
    cfg.voice_subtitles.obs_mute_sync_enabled = false;
    cfg.voice_subtitles.obs_mute_sync_input.clear();

    if cfg.tts.alert_cooldown_ms <= 0 {
        cfg.tts.alert_cooldown_ms = DEFAULT_ALERT_COOLDOWN_MS;
        cfg.tts.play_alert_when_disabled = true;
    }
    if cfg.safety.mode_toggle_hotkey.trim().is_empty() {
        cfg.safety.mode_toggle_hotkey = DEFAULT_MODE_TOGGLE_HOTKEY.to_string();
    }
    let ws_host = cfg.websocket.host.trim();
    cfg.websocket.host = if ws_host.is_empty() {
        DEFAULT_WEBSOCKET_HOST.to_string()
    } else {
        ws_host.to_string()
    };
    cfg.websocket.overlay_host = cfg.websocket.overlay_host.trim().to_string();
    if cfg.websocket.port <= 0 || cfg.websocket.port > 65535 {
        cfg.websocket.port = DEFAULT_WEBSOCKET_PORT;
    }
    cfg.websocket.chat_overlay_fade_seconds =
        normalize_chat_overlay_fade_seconds(cfg.websocket.chat_overlay_fade_seconds);
    if !cfg
        .websocket
        .chat_overlay_summary_position
        .trim()
        .is_empty()
    {
        cfg.websocket.chat_overlay_summary_position =
            normalize_chat_overlay_summary_position(&cfg.websocket.chat_overlay_summary_position)
                .to_string();
    }
    if !cfg
        .websocket
        .chat_overlay_scroll_direction
        .trim()
        .is_empty()
    {
        cfg.websocket.chat_overlay_scroll_direction =
            normalize_chat_overlay_scroll_direction(&cfg.websocket.chat_overlay_scroll_direction)
                .to_string();
    }

    if cfg.ui_scale.trim().is_empty() {
        cfg.ui_scale = "1.0".to_string();
    }
    let (ww, wh) = normalize_window_size(cfg.window_width, cfg.window_height);
    cfg.window_width = ww;
    cfg.window_height = wh;

    if cfg.logging.backend.trim().is_empty() {
        cfg.logging.backend = "sqlite".to_string();
    }
    cfg.logging.chat_retention_days = cfg.logging.chat_retention_days.max(0);
    cfg.logging.event_retention_days = cfg.logging.event_retention_days.max(0);
    cfg.logging.chat_scale = if cfg.logging.chat_scale <= 0 {
        100
    } else {
        cfg.logging.chat_scale.clamp(50, 300)
    };
    if !cfg.logging.chat_scroll_direction.trim().is_empty() {
        cfg.logging.chat_scroll_direction =
            normalize_log_scroll_direction(&cfg.logging.chat_scroll_direction).to_string();
    }
    if !cfg.logging.summary_position.trim().is_empty() {
        cfg.logging.summary_position =
            normalize_log_summary_position(&cfg.logging.summary_position).to_string();
    }
    if cfg.logging.live_logs.is_empty() {
        cfg.logging.live_logs = default_live_log_presets();
    }
    for preset in &mut cfg.logging.live_logs {
        preset.chat_scale = match preset.chat_scale {
            v if v < 0 => 0,
            v if v > 0 && v < 50 => 50,
            v if v > 300 => 300,
            v => v,
        };
        preset.scroll_direction =
            normalize_preset_scroll_direction(&preset.scroll_direction).to_string();
        preset.summary_position =
            normalize_preset_summary_position(&preset.summary_position).to_string();
        preset.group_messages = normalize_preset_group_messages(&preset.group_messages).to_string();
    }

    if !cfg.viewers.is_empty() {
        let mut normalized = BTreeMap::new();
        for (k, mut v) in std::mem::take(&mut cfg.viewers) {
            let accs = v.effective_accounts();
            if !accs.is_empty() && v.user_id.is_empty() {
                v.platform = accs[0].platform.clone();
                v.user_id = accs[0].user_id.clone();
            }
            v.accounts = accs;
            let mut key = viewer_key(&v.platform, &v.user_id);
            if key == ":" || v.user_id.is_empty() {
                key = k.to_lowercase();
            }
            normalized.insert(key, v);
        }
        cfg.viewers = normalized;
    }

    let defaults = default_platforms();
    if cfg.platforms.is_empty() {
        cfg.platforms = defaults;
    } else {
        for (plat_key, def_plat) in defaults {
            let Some(p) = cfg.platforms.get_mut(&plat_key) else {
                cfg.platforms.insert(plat_key, def_plat);
                continue;
            };
            for (ev_key, def_notif) in def_plat.notifications {
                match p.notifications.get_mut(&ev_key) {
                    None => {
                        p.notifications.insert(ev_key, def_notif);
                    }
                    Some(existing) => {
                        if (ev_key == "follow" || ev_key == "gift_sub")
                            && existing.template == "{user}: {message}"
                        {
                            existing.template = def_notif.template;
                            if ev_key == "follow" {
                                existing.enabled = def_notif.enabled;
                            }
                        }
                    }
                }
            }
            if p.overrides.max_duplicate_words == 0 {
                p.overrides.max_duplicate_words = 2;
            }
            if p.overrides.coalesce_consecutive_seconds == 0 {
                p.overrides.coalesce_consecutive_seconds = DEFAULT_COALESCE_CONSECUTIVE_SECONDS;
            }
            p.overrides.ignore_mentions_mode =
                normalize_ignore_mentions_mode(&p.overrides.ignore_mentions_mode).to_string();
            if p.overrides.override_rules {
                if p.overrides.speak_names_mode.is_empty() {
                    p.overrides.speak_names_mode =
                        bool_to_override_mode(p.overrides.speak_names).to_string();
                }
                if p.overrides.naturalize_names_mode.is_empty() {
                    p.overrides.naturalize_names_mode =
                        bool_to_override_mode(p.overrides.naturalize_names).to_string();
                }
                if p.overrides.coalesce_consecutive_mode.is_empty()
                    && p.overrides.coalesce_consecutive_seconds
                        != DEFAULT_COALESCE_CONSECUTIVE_SECONDS
                {
                    p.overrides.coalesce_consecutive_mode =
                        coalesce_seconds_to_override_mode(p.overrides.coalesce_consecutive_seconds);
                }
                if p.overrides.speak_emotes_mode.is_empty() {
                    p.overrides.speak_emotes_mode =
                        bool_to_override_mode(p.overrides.speak_emotes).to_string();
                }
                if p.overrides.deduplicate_emotes_mode.is_empty() {
                    p.overrides.deduplicate_emotes_mode =
                        bool_to_override_mode(p.overrides.deduplicate_emotes).to_string();
                }
                if p.overrides.max_duplicate_words_mode.is_empty() {
                    p.overrides.max_duplicate_words_mode =
                        duplicate_words_to_override_mode(p.overrides.max_duplicate_words);
                }
                if p.overrides.speak_platform_name_mode.is_empty() {
                    p.overrides.speak_platform_name_mode =
                        bool_to_override_mode(p.overrides.speak_platform_name).to_string();
                }
                if p.overrides.ignore_mentions_override.is_empty() {
                    p.overrides.ignore_mentions_override = p.overrides.ignore_mentions_mode.clone();
                }
                if p.overrides.allow_broadcaster_mentions_mode.is_empty() {
                    p.overrides.allow_broadcaster_mentions_mode =
                        bool_to_override_mode(p.overrides.allow_broadcaster_mentions).to_string();
                }
                if p.overrides.play_alert_on_ignored_mention_mode.is_empty() {
                    p.overrides.play_alert_on_ignored_mention_mode =
                        bool_to_override_mode(p.overrides.play_alert_on_ignored_mention)
                            .to_string();
                }
                if p.overrides.voice_override_mode.is_empty()
                    && (!p.overrides.default_voice.trim().is_empty()
                        || (p.overrides.default_speed > 0.0 && p.overrides.default_speed != 1.0))
                {
                    p.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.to_string();
                }
                p.overrides.override_rules = false;
            }
        }
    }

    if cfg.global_chat_rules.max_duplicate_words == 0 {
        cfg.global_chat_rules.max_duplicate_words = 2;
    }
    if cfg.global_chat_rules.coalesce_consecutive_seconds == 0 {
        cfg.global_chat_rules.coalesce_consecutive_seconds = DEFAULT_COALESCE_CONSECUTIVE_SECONDS;
    }
    if cfg.global_chat_rules.deduplicate_copypasta_window_seconds == 0 {
        cfg.global_chat_rules.deduplicate_copypasta_window_seconds =
            DEFAULT_COPYPASTA_WINDOW_SECONDS;
    }
    cfg.global_chat_rules.ignore_mentions_mode =
        normalize_ignore_mentions_mode(&cfg.global_chat_rules.ignore_mentions_mode).to_string();

    normalize_translation_providers(&mut cfg.translation);
    normalize_remote_config(&mut cfg.remote);
    normalize_voice_detection_config(&mut cfg.voice_detection);
    normalize_voice_subtitles_config(&mut cfg.voice_subtitles);
    normalize_bot_automation_config(&mut cfg.bot);

    Ok(())
}
