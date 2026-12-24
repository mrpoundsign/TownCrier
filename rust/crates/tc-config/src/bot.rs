//! Bot automation configuration types and normalizers.
//!
//! Ported from Go `pkg/config/bot.go`.

use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};

pub const DEFAULT_OBS_HOST: &str = "127.0.0.1";
pub const DEFAULT_OBS_PORT: i32 = 4455;
pub const SECRET_OBS_PASSWORD: &str = "bot_obs_password";

pub const DEFAULT_STREAMER_BOT_HOST: &str = "127.0.0.1";
pub const DEFAULT_STREAMER_BOT_PORT: i32 = 8080;
pub const DEFAULT_STREAMER_BOT_ENDPOINT: &str = "/";

pub const SECRET_STREAMER_BOT_SERVER_PASSWORD: &str = "bot_sb_server_password";
pub const SECRET_STREAMER_BOT_BRIDGE_PASSWORD: &str = "bot_sb_bridge_password";

pub const TTS_VOICE_MODE_DEFAULT: &str = "default";
pub const TTS_VOICE_MODE_BOT: &str = "bot";
pub const TTS_VOICE_MODE_CUSTOM: &str = "custom";
pub const BOT_VOICE_AUDIO_OUTPUT_SENTINEL: &str = "@bot";

/// Normalizes a `speak_tts` `voice_mode` string (`"bot"`, `"default"`, `"custom"`, or `""`).
pub fn normalize_tts_voice_mode(mode: &str) -> &'static str {
    match mode.trim().to_ascii_lowercase().as_str() {
        TTS_VOICE_MODE_BOT => TTS_VOICE_MODE_BOT,
        TTS_VOICE_MODE_DEFAULT => TTS_VOICE_MODE_DEFAULT,
        TTS_VOICE_MODE_CUSTOM => TTS_VOICE_MODE_CUSTOM,
        _ => "",
    }
}

pub(crate) fn is_false(b: &bool) -> bool {
    !*b
}

pub(crate) fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

pub(crate) fn is_zero_f32(v: &f32) -> bool {
    *v == 0.0
}

pub(crate) fn is_zero_f64(v: &f64) -> bool {
    *v == 0.0
}

/// Configures TownCrier's Streamer.bot-class automation engine.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotAutomationConfig {
    pub enabled: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub allow_run_program: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub timer_min_gap_seconds: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub deck_export_migrated: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub commands: Vec<BotCommandDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub actions: Vec<BotActionDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub triggers: Vec<BotTriggerDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub timers: Vec<BotTimerDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub voice_commands: Vec<BotVoiceCommandDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub queues: Vec<BotQueueDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub variables: Vec<BotVariableDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub csharp_scripts: Vec<BotCSharpScriptDef>,
    pub obs: BotOBSConfig,
    pub streamerbot: BotStreamerBotConfig,
}

impl Default for BotAutomationConfig {
    fn default() -> Self {
        default_bot_automation_config()
    }
}

/// Persisted imported Streamer.bot C# script referenced by C# sidecar plugin actions.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotCSharpScriptDef {
    pub id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub action_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub action_name: String,
    pub code: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub references: Vec<String>,
}

/// Explicitly declares a Global, Session, or Per-Action bot variable with its type and default value.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotVariableDef {
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub default_value: String,
    #[serde(skip_serializing_if = "is_false")]
    pub sensitive: bool,
}

/// Defines a chat command trigger (e.g. `!so`, `!lurk`) and its permissions/cooldowns.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotCommandDef {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group: String,
    pub enabled: bool,
    pub trigger: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub aliases: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub match_mode: String,
    #[serde(skip_serializing_if = "is_false")]
    pub case_sensitive: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub consume_tts: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub global_cooldown_sec: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub user_cooldown_sec: i32,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub allowed_roles: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub allowed_groups: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub platforms: Vec<String>,
    pub action_id: String,
}

/// Binds a normalized stream, OBS, webhook, or plugin event to a `BotActionDef`.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotTriggerDef {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group: String,
    pub enabled: bool,
    pub source: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub event_kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub platform: String,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub min_amount: f64,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub max_amount: f64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reward_filter: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub item_filter_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_input_filter: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_mute_state: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub cooldown_sec: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub user_cooldown_sec: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub consume_tts: bool,
    pub action_id: String,
}

/// Runs an action periodically when interval/stream/chat-line thresholds are met.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotTimerDef {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group: String,
    pub enabled: bool,
    pub interval_seconds: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub initial_delay_seconds: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub live_only: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub min_chat_lines: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub reset_on_manual_run: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub ignore_min_gap: bool,
    pub action_id: String,
}

/// Binds a local Whisper STT transcript match to a `BotActionDef`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotVoiceCommandDef {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group: String,
    pub enabled: bool,
    pub phrase: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub match_mode: String,
    #[serde(skip_serializing_if = "is_false")]
    pub ignore_wake_word: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub cooldown_sec: i32,
    pub action_id: String,
}

/// Defines a named action execution queue.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotQueueDef {
    pub id: String,
    pub name: String,
    pub blocking: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub max_pending: i32,
}

/// Configures default or dynamically updated external deck tile appearance.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotDeckVisualDef {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub subtitle: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub background_color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub icon: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub state: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub reset: bool,
}

/// Defines a named ordered workflow of sub-actions executed in a queue.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotActionDef {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group: String,
    pub enabled: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub expose_to_deck: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub queue_id: String,
    #[serde(skip_serializing_if = "is_false")]
    pub stop_on_error: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub deck_visual: Option<BotDeckVisualDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub variables: Vec<BotVariableDef>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub test_args: BTreeMap<String, String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub sub_actions: Vec<BotSubActionDef>,
}

/// Configures a single atomic step inside a `BotActionDef`.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotSubActionDef {
    pub id: String,
    pub kind: String,
    pub enabled: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub stop_on_error: bool,

    // Shared / Speech / Chat
    #[serde(skip_serializing_if = "String::is_empty")]
    pub title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub comment_color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub voice_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub voice_id: String,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub speed: f32,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub pitch: f32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub priority: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub sound_path: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub sound_preset: String,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub sound_volume: f32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub audio_output_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub platform: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub platforms: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub channel: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reply_to_message_id: String,
    #[serde(skip_serializing_if = "is_false")]
    pub as_announcement: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub announcement_color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub send_as: String,

    // Moderation & Platform Actions
    #[serde(skip_serializing_if = "String::is_empty")]
    pub operation: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub target: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub duration_seconds: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reason: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub redemption_status: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reward_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub redemption_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub channel_category: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub channel_tags: Vec<String>,

    // Variables
    #[serde(skip_serializing_if = "String::is_empty")]
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub key: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub var_kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub value: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub default_value: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub value_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub regex_pattern: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub regex_output: String,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub delta: f64,
    #[serde(skip_serializing_if = "is_false")]
    pub delete: bool,

    // Flow control & timing
    #[serde(skip_serializing_if = "String::is_empty")]
    pub lhs: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub operator: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub rhs: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub case_insensitive: Option<bool>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub then_sub_actions: Vec<BotSubActionDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub else_sub_actions: Vec<BotSubActionDef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub sub_actions: Vec<BotSubActionDef>,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub weight: f64,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub delay_ms: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub delay_expr: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub target_action_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub list_source: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub item_var: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub repeat_count: String,
    #[serde(skip_serializing_if = "is_false")]
    pub stop_on_break: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub file_path: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub count: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub program_args: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub working_dir: String,
    #[serde(skip_serializing_if = "is_false")]
    pub wait_for_exit: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub approved: bool,

    // HTTP request
    #[serde(skip_serializing_if = "String::is_empty")]
    pub method: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub headers: BTreeMap<String, String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub body: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub save_var: String,
    #[serde(skip_serializing_if = "is_false")]
    pub parse_json: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub prefix: String,

    // Overlay & Plugins & Deck Visuals
    #[serde(skip_serializing_if = "String::is_empty")]
    pub plugin_uuid: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub plugin_action_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub event_name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub payload: String,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub params: BTreeMap<String, String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub deck_visual: Option<BotDeckVisualDef>,

    // OBS Studio WebSocket v5
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_operation: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_mode: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_scene: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_source: String,
    #[serde(skip_serializing_if = "is_false")]
    pub obs_visible: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_filter: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_input: String,
    #[serde(skip_serializing_if = "is_false")]
    pub obs_muted: bool,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub obs_volume_pct: f64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_transition: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub obs_duration_ms: i32,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub obs_zoom_factor: f64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub obs_transform: Option<BotOBSTransform>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_request_type: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub obs_request_data: String,
}

/// Optional OBS scene item transform parameters (`None` fields are left unchanged).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotOBSTransform {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub position_x: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub position_y: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub scale_x: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub scale_y: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub rotation: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub crop_left: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub crop_right: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub crop_top: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub crop_bottom: Option<f64>,
}

/// Non-secret OBS Studio WebSocket v5 connection settings.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotOBSConfig {
    pub enabled: bool,
    pub auto_reconnect: bool,
    pub host: String,
    pub port: i32,
}

impl Default for BotOBSConfig {
    fn default() -> Self {
        Self {
            enabled: false,
            auto_reconnect: true,
            host: DEFAULT_OBS_HOST.to_string(),
            port: DEFAULT_OBS_PORT,
        }
    }
}

/// Configures TownCrier's inbound Streamer.bot WebSocket compatibility server and outbound bridge.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct BotStreamerBotConfig {
    pub server_enabled: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub dedicated_listener: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub server_host: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub server_port: i32,
    pub bridge_enabled: bool,
    pub bridge_auto_reconnect: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub bridge_host: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub bridge_port: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub bridge_endpoint: String,
    #[serde(skip_serializing_if = "is_false")]
    pub bridge_forward_events: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub debug_logging: bool,
}

impl Default for BotStreamerBotConfig {
    fn default() -> Self {
        Self {
            server_enabled: false,
            dedicated_listener: false,
            server_host: DEFAULT_STREAMER_BOT_HOST.to_string(),
            server_port: DEFAULT_STREAMER_BOT_PORT,
            bridge_enabled: false,
            bridge_auto_reconnect: true,
            bridge_host: DEFAULT_STREAMER_BOT_HOST.to_string(),
            bridge_port: DEFAULT_STREAMER_BOT_PORT,
            bridge_endpoint: DEFAULT_STREAMER_BOT_ENDPOINT.to_string(),
            bridge_forward_events: false,
            debug_logging: false,
        }
    }
}

/// Returns sensible default bot automation settings in a disabled state.
pub fn default_bot_automation_config() -> BotAutomationConfig {
    BotAutomationConfig {
        enabled: false,
        allow_run_program: false,
        timer_min_gap_seconds: 0,
        deck_export_migrated: true,
        commands: Vec::new(),
        actions: Vec::new(),
        triggers: Vec::new(),
        timers: Vec::new(),
        voice_commands: Vec::new(),
        queues: vec![
            BotQueueDef {
                id: "default".to_string(),
                name: "Default (Blocking)".to_string(),
                blocking: true,
                max_pending: 64,
            },
            BotQueueDef {
                id: "concurrent".to_string(),
                name: "Concurrent (Instant)".to_string(),
                blocking: false,
                max_pending: 128,
            },
        ],
        variables: Vec::new(),
        csharp_scripts: Vec::new(),
        obs: BotOBSConfig::default(),
        streamerbot: BotStreamerBotConfig::default(),
    }
}

/// Ensures required queues, OBS/Streamer.bot defaults, variables, test args, sub-actions,
/// C# scripts, and one-time deck export migration are populated.
pub fn normalize_bot_automation_config(b: &mut BotAutomationConfig) {
    if b.obs.host.trim().is_empty() {
        b.obs.host = DEFAULT_OBS_HOST.to_string();
    }
    if b.obs.port <= 0 || b.obs.port > 65535 {
        b.obs.port = DEFAULT_OBS_PORT;
    }
    if b.streamerbot.server_host.trim().is_empty() {
        b.streamerbot.server_host = DEFAULT_STREAMER_BOT_HOST.to_string();
    }
    if b.streamerbot.server_port <= 0 || b.streamerbot.server_port > 65535 {
        b.streamerbot.server_port = DEFAULT_STREAMER_BOT_PORT;
    }
    if b.streamerbot.bridge_host.trim().is_empty() {
        b.streamerbot.bridge_host = DEFAULT_STREAMER_BOT_HOST.to_string();
    }
    if b.streamerbot.bridge_port <= 0 || b.streamerbot.bridge_port > 65535 {
        b.streamerbot.bridge_port = DEFAULT_STREAMER_BOT_PORT;
    }
    let ep = b.streamerbot.bridge_endpoint.trim();
    if ep.is_empty() {
        b.streamerbot.bridge_endpoint = DEFAULT_STREAMER_BOT_ENDPOINT.to_string();
    } else if !ep.starts_with('/') {
        b.streamerbot.bridge_endpoint = format!("/{ep}");
    } else {
        b.streamerbot.bridge_endpoint = ep.to_string();
    }

    let has_default = b
        .queues
        .iter()
        .any(|q| q.id.eq_ignore_ascii_case("default"));
    let has_concurrent = b
        .queues
        .iter()
        .any(|q| q.id.eq_ignore_ascii_case("concurrent"));
    if !has_default {
        b.queues.insert(
            0,
            BotQueueDef {
                id: "default".to_string(),
                name: "Default (Blocking)".to_string(),
                blocking: true,
                max_pending: 64,
            },
        );
    }
    if !has_concurrent {
        b.queues.push(BotQueueDef {
            id: "concurrent".to_string(),
            name: "Concurrent (Instant)".to_string(),
            blocking: false,
            max_pending: 128,
        });
    }

    b.timer_min_gap_seconds = b.timer_min_gap_seconds.max(0);
    for t in &mut b.timers {
        t.initial_delay_seconds = t.initial_delay_seconds.max(0);
        t.min_chat_lines = t.min_chat_lines.max(0);
    }

    b.variables = normalize_bot_variables(&b.variables, false);
    for a in &mut b.actions {
        a.group = a.group.trim().to_string();
        a.variables = normalize_bot_variables(&a.variables, true);
        a.test_args = normalize_bot_test_args(&a.test_args);
        normalize_bot_sub_actions(&mut a.sub_actions);
    }

    if !b.csharp_scripts.is_empty() {
        let mut clean = Vec::with_capacity(b.csharp_scripts.len());
        let mut seen = BTreeSet::new();
        for mut sc in std::mem::take(&mut b.csharp_scripts) {
            sc.id = sc.id.trim().to_string();
            if sc.id.is_empty() || !seen.insert(sc.id.clone()) {
                continue;
            }
            clean.push(sc);
        }
        b.csharp_scripts = clean;
    }

    if !b.deck_export_migrated {
        migrate_bot_deck_exports(b);
        b.deck_export_migrated = true;
    }
}

fn has_custom_deck_visual(dv: Option<&BotDeckVisualDef>) -> bool {
    let Some(dv) = dv else { return false };
    !dv.title.trim().is_empty()
        || !dv.subtitle.trim().is_empty()
        || !dv.color.trim().is_empty()
        || !dv.background_color.trim().is_empty()
        || !dv.icon.trim().is_empty()
        || dv.state != 0
}

fn collect_deck_visual_targets(
    subs: &[BotSubActionDef],
    owner_id: &str,
    ids: &mut BTreeSet<String>,
    names: &mut BTreeSet<String>,
) {
    for sa in subs {
        if sa.kind.trim().eq_ignore_ascii_case("deck_visual") {
            let target = sa.target_action_id.trim();
            if target.is_empty() {
                if !owner_id.is_empty() {
                    ids.insert(owner_id.to_string());
                }
            } else {
                ids.insert(target.to_string());
                names.insert(target.to_lowercase());
            }
        }
        if !sa.then_sub_actions.is_empty() {
            collect_deck_visual_targets(&sa.then_sub_actions, owner_id, ids, names);
        }
        if !sa.else_sub_actions.is_empty() {
            collect_deck_visual_targets(&sa.else_sub_actions, owner_id, ids, names);
        }
        if !sa.sub_actions.is_empty() {
            collect_deck_visual_targets(&sa.sub_actions, owner_id, ids, names);
        }
    }
}

fn migrate_bot_deck_exports(b: &mut BotAutomationConfig) {
    if b.actions.is_empty() {
        return;
    }
    let mut target_ids = BTreeSet::new();
    let mut target_names = BTreeSet::new();
    for a in &b.actions {
        collect_deck_visual_targets(
            &a.sub_actions,
            a.id.trim(),
            &mut target_ids,
            &mut target_names,
        );
    }
    for a in &mut b.actions {
        let id = a.id.trim();
        let name_low = a.name.trim().to_lowercase();
        if has_custom_deck_visual(a.deck_visual.as_ref())
            || (!id.is_empty() && target_ids.contains(id))
            || (!name_low.is_empty() && target_names.contains(&name_low))
        {
            a.expose_to_deck = true;
        }
    }
}

const CANONICAL_OUTBOUND_CHAT_PLATFORMS: &[&str] = &["twitch", "youtube", "kick"];

/// Normalizes multi-select outbound chat platform targets (empty vec means auto/triggering).
pub fn normalize_chat_platforms(platforms: &[String], legacy_platform: &str) -> Vec<String> {
    let raw: Vec<&str> = if !platforms.is_empty() {
        platforms.iter().map(String::as_str).collect()
    } else {
        let trimmed = legacy_platform.trim();
        if trimmed.is_empty() {
            return Vec::new();
        }
        trimmed.split(',').collect()
    };
    if raw.is_empty() {
        return Vec::new();
    }
    let mut seen = BTreeSet::new();
    for item in &raw {
        let p = item.trim().to_lowercase();
        if p.is_empty() {
            continue;
        }
        if p == "all" || p == "connected" {
            return vec!["all".to_string()];
        }
        seen.insert(p);
    }
    if seen.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::with_capacity(seen.len());
    for &canon in CANONICAL_OUTBOUND_CHAT_PLATFORMS {
        if seen.remove(canon) {
            out.push(canon.to_string());
        }
    }
    if !seen.is_empty() {
        for item in &raw {
            let p = item.trim().to_lowercase();
            if seen.remove(&p) {
                out.push(p);
            }
        }
    }
    out
}

fn normalize_announcement_color(color: &str) -> String {
    match color.trim().to_lowercase().as_str() {
        "primary" => "primary".to_string(),
        "blue" => "blue".to_string(),
        "green" => "green".to_string(),
        "orange" => "orange".to_string(),
        "purple" => "purple".to_string(),
        _ => String::new(),
    }
}

fn normalize_bot_sub_actions(subs: &mut [BotSubActionDef]) {
    for sa in subs {
        sa.announcement_color = normalize_announcement_color(&sa.announcement_color);
        if sa.kind.trim().eq_ignore_ascii_case("send_chat") {
            sa.platforms = normalize_chat_platforms(&sa.platforms, &sa.platform);
            if sa.platforms.len() == 1 && sa.platforms[0] != "all" {
                sa.platform = sa.platforms[0].clone();
            } else {
                sa.platform.clear();
            }
        }
        if !sa.then_sub_actions.is_empty() {
            normalize_bot_sub_actions(&mut sa.then_sub_actions);
        }
        if !sa.else_sub_actions.is_empty() {
            normalize_bot_sub_actions(&mut sa.else_sub_actions);
        }
        if !sa.sub_actions.is_empty() {
            normalize_bot_sub_actions(&mut sa.sub_actions);
        }
    }
}

fn normalize_bot_test_args(src: &BTreeMap<String, String>) -> BTreeMap<String, String> {
    if src.is_empty() {
        return BTreeMap::new();
    }
    let mut out = BTreeMap::new();
    for (k, v) in src {
        let clean = k.trim().trim_matches('%').trim();
        if clean.is_empty() {
            continue;
        }
        out.insert(clean.to_string(), v.clone());
    }
    out
}

pub(crate) fn normalize_bot_var_kind(kind: &str) -> &'static str {
    match kind.trim().to_lowercase().as_str() {
        "int" | "integer" => "int",
        "float" | "double" | "number" => "float",
        "bool" | "boolean" => "bool",
        "list" | "array" => "list",
        _ => "string",
    }
}

pub(crate) fn normalize_bot_var_scope(scope: &str, action_only: bool) -> &'static str {
    if action_only {
        return "action";
    }
    match scope.trim().to_lowercase().as_str() {
        "session" | "global_ephemeral" | "ephemeral" => "session",
        _ => "global",
    }
}

/// Reports whether `raw` is a JSON-encoded string array (e.g. `"[]"` or `["a","b"]`).
pub fn is_json_string_array(raw: &str) -> bool {
    let trimmed = raw.trim();
    if !trimmed.starts_with('[') || !trimmed.ends_with(']') {
        return false;
    }
    serde_json::from_str::<Vec<String>>(trimmed).is_ok()
}

/// Parses either a JSON string array or comma/newline-separated items into trimmed non-empty strings.
pub fn parse_bot_list(raw: &str) -> Vec<String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Vec::new();
    }
    if trimmed.starts_with('[') {
        if let Ok(parsed) = serde_json::from_str::<Vec<String>>(trimmed) {
            return parsed
                .into_iter()
                .map(|s| s.trim().to_string())
                .filter(|s| !s.is_empty())
                .collect();
        }
    }
    trimmed
        .split([',', '\n', '\r'])
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty())
        .collect()
}

/// Serializes list items as a canonical compact JSON array (`"[]"` when empty).
pub fn format_bot_list(items: &[String]) -> String {
    if items.is_empty() {
        return "[]".to_string();
    }
    serde_json::to_string(items).unwrap_or_else(|_| "[]".to_string())
}

fn normalize_bot_variables(vars: &[BotVariableDef], action_only: bool) -> Vec<BotVariableDef> {
    if vars.is_empty() {
        return Vec::new();
    }
    let mut out: Vec<BotVariableDef> = Vec::with_capacity(vars.len());
    let mut seen: BTreeMap<String, usize> = BTreeMap::new();
    for v in vars {
        let name = v.name.trim();
        if name.is_empty() {
            continue;
        }
        let mut norm_kind = normalize_bot_var_kind(&v.kind);
        if norm_kind == "string" && is_json_string_array(&v.default_value) {
            norm_kind = "list";
        }
        let def_val = if norm_kind == "list" {
            format_bot_list(&parse_bot_list(&v.default_value))
        } else {
            v.default_value.clone()
        };
        let group = if action_only {
            String::new()
        } else {
            v.group.trim().to_string()
        };
        let norm = BotVariableDef {
            name: name.to_string(),
            group,
            scope: normalize_bot_var_scope(&v.scope, action_only).to_string(),
            kind: norm_kind.to_string(),
            default_value: def_val,
            sensitive: v.sensitive,
        };
        let dedupe_key = format!("{}\0{}", norm.scope, norm.name.to_lowercase());
        if let Some(&idx) = seen.get(&dedupe_key) {
            out[idx] = norm;
        } else {
            seen.insert(dedupe_key, out.len());
            out.push(norm);
        }
    }
    out
}

/// Reports whether `name` collides with built-in loop counter arguments.
pub fn is_reserved_bot_loop_arg_name(name: &str) -> bool {
    matches!(
        name.trim().to_lowercase().as_str(),
        "loopindex" | "loopiteration" | "loopcount"
    )
}

/// Returns a deep copy of a slice of sub-actions.
pub fn clone_sub_actions(src: &[BotSubActionDef]) -> Vec<BotSubActionDef> {
    src.to_vec()
}

/// Returns a deep copy of a single sub-action.
pub fn clone_sub_action(src: &BotSubActionDef) -> BotSubActionDef {
    src.clone()
}

/// Returns a copy of a C# script definition.
pub fn clone_csharp_script(src: &BotCSharpScriptDef) -> BotCSharpScriptDef {
    src.clone()
}

/// Canonicalizes `#RGB`, `#RRGGBB`, or `#AARRGGBB` hex strings into lowercase `#rrggbb`.
/// Returns `""` if `raw` is empty or not a valid hex color.
pub fn normalize_comment_color(raw: &str) -> String {
    let trimmed = raw.trim();
    let clean = trimmed.strip_prefix('#').unwrap_or(trimmed);
    if clean.is_empty() || !clean.bytes().all(|b| b.is_ascii_hexdigit()) {
        return String::new();
    }
    match clean.len() {
        3 => {
            let b = clean.as_bytes();
            format!(
                "#{}{}{}{}{}{}",
                (b[0] as char).to_ascii_lowercase(),
                (b[0] as char).to_ascii_lowercase(),
                (b[1] as char).to_ascii_lowercase(),
                (b[1] as char).to_ascii_lowercase(),
                (b[2] as char).to_ascii_lowercase(),
                (b[2] as char).to_ascii_lowercase(),
            )
        }
        6 => format!("#{}", clean.to_ascii_lowercase()),
        8 => format!("#{}", clean[2..].to_ascii_lowercase()),
        _ => String::new(),
    }
}

impl BotSubActionDef {
    /// Resolves configured outbound chat platforms (empty means auto/triggering).
    pub fn target_chat_platforms(&self) -> Vec<String> {
        normalize_chat_platforms(&self.platforms, &self.platform)
    }

    /// Reports whether text comparisons or regex transforms ignore case (defaults to `true`).
    pub fn is_case_insensitive(&self) -> bool {
        self.case_insensitive.unwrap_or(true)
    }

    /// Reports whether a `repeat` or `foreach` sub-action executes its inline `sub_actions` block.
    pub fn is_inline_loop(&self) -> bool {
        let kind = self.kind.trim().to_lowercase();
        if kind != "repeat" && kind != "foreach" {
            return false;
        }
        match self.mode.trim().to_lowercase().as_str() {
            "inline" => true,
            "action" => false,
            _ => self.target_action_id.trim().is_empty(),
        }
    }

    /// Reports whether the sub-action owns an inline child `sub_actions` block.
    pub fn has_body_block(&self) -> bool {
        let kind = self.kind.trim().to_lowercase();
        kind == "while" || kind == "random_group" || self.is_inline_loop()
    }

    /// Returns the normalized break scope (`"action"`, `"loop"`, or `"continue"`).
    pub fn break_mode(&self) -> &'static str {
        match self.mode.trim().to_lowercase().as_str() {
            "loop" => "loop",
            "continue" => "continue",
            _ => "action",
        }
    }
}

impl BotActionDef {
    /// Reports whether a declared per-action variable is marked sensitive.
    pub fn is_action_variable_sensitive(&self, key: &str) -> bool {
        let target = key.trim();
        if target.is_empty() {
            return false;
        }
        self.variables
            .iter()
            .any(|v| v.name.trim().eq_ignore_ascii_case(target) && v.sensitive)
    }
}

impl BotAutomationConfig {
    /// Reports whether a declared Global or Session variable is marked sensitive.
    pub fn is_variable_sensitive(&self, scope: &str, key: &str) -> bool {
        let target_key = key.trim();
        if target_key.is_empty() {
            return false;
        }
        let target_scope = match scope.trim().to_lowercase().as_str() {
            "global_ephemeral" | "session" => "session",
            "" | "global" | "global_persistent" => "global",
            _ => return false,
        };
        self.variables.iter().any(|v| {
            let v_scope = if v.scope.trim().eq_ignore_ascii_case("session") {
                "session"
            } else {
                "global"
            };
            v_scope == target_scope && v.name.trim().eq_ignore_ascii_case(target_key) && v.sensitive
        })
    }

    /// Reports whether Bot Automation and at least one Whisper voice command are enabled.
    pub fn has_enabled_voice_commands(&self) -> bool {
        self.enabled
            && self.voice_commands.iter().any(|vc| {
                vc.enabled && !vc.phrase.trim().is_empty() && !vc.action_id.trim().is_empty()
            })
    }
}
