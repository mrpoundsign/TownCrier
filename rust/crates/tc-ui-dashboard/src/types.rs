//! Data models, formatting helpers, and state structs for the Dashboard tab.
//!
//! Mirrors Go `internal/ui/dashboard.go` types and mode-formatting functions.

use chrono::{DateTime, Utc};
use tc_config::{
    clamp_pitch_semitones, normalize_tts_output_mode, DEFAULT_IDLE_TIMEOUT_SECONDS,
    TTS_MODE_ALWAYS_OFF, TTS_MODE_ALWAYS_ON, TTS_MODE_AUTO_IDLE,
};
use tc_queue::Item as QueueItem;
use tc_tts::{voice_display_name, DEFAULT_VOICE_ID};
use tc_ui_kit::BadgeTone;

/// Maximum number of recent messages kept in the in-memory activity ring buffer.
pub const MAX_ACTIVITIES: usize = 50;

/// Selectable operational TTS output mode labels displayed in the Dashboard dropdown.
pub const TTS_OUTPUT_MODE_OPTIONS: &[&str] = &[
    "Always On",
    "Auto-AFK (Enable on Idle)",
    "Always Off (Muted / Standby)",
];

/// Converts a canonical config TTS output mode into its UI display label.
pub fn format_tts_output_mode_label(mode: &str) -> &'static str {
    match normalize_tts_output_mode(mode) {
        TTS_MODE_AUTO_IDLE => "Auto-AFK (Enable on Idle)",
        TTS_MODE_ALWAYS_OFF => "Always Off (Muted / Standby)",
        _ => "Always On",
    }
}

/// Converts a UI display label back into its canonical config TTS output mode.
pub fn parse_tts_output_mode_label(label: &str) -> &'static str {
    match label.trim() {
        "Auto-AFK (Enable on Idle)" => TTS_MODE_AUTO_IDLE,
        "Always Off (Muted / Standby)" => TTS_MODE_ALWAYS_OFF,
        _ => TTS_MODE_ALWAYS_ON,
    }
}

/// Returns a concise human-readable status summary for the given TTS mode and idle state.
pub fn format_tts_mode_status_summary(
    mode: &str,
    speaking_active: bool,
    user_idle: bool,
    timeout_sec: i32,
) -> String {
    let timeout = if timeout_sec > 0 {
        timeout_sec
    } else {
        DEFAULT_IDLE_TIMEOUT_SECONDS
    };
    match normalize_tts_output_mode(mode) {
        TTS_MODE_AUTO_IDLE => {
            if user_idle || speaking_active {
                format!("AFK (Idle ≥{timeout}s) — TTS Speaking Active")
            } else {
                format!("At Computer — TTS Paused (Enables after {timeout}s idle)")
            }
        }
        TTS_MODE_ALWAYS_OFF => "TTS Muted (Standby)".to_string(),
        _ => "TTS Speaking Active".to_string(),
    }
}

/// Returns the semantic badge/indicator tone matching the given TTS mode state.
pub fn tts_mode_status_tone(mode: &str, speaking_active: bool, user_idle: bool) -> BadgeTone {
    match normalize_tts_output_mode(mode) {
        TTS_MODE_AUTO_IDLE => {
            if user_idle || speaking_active {
                BadgeTone::Emerald
            } else {
                BadgeTone::Amber
            }
        }
        TTS_MODE_ALWAYS_OFF => BadgeTone::Slate,
        _ => BadgeTone::Emerald,
    }
}

/// Formats a pitch offset in semitones (`+2.0 st`, `-1.5 st`, `0.0 st`).
pub fn format_pitch_label(pitch_semitones: f32) -> String {
    let clamped = clamp_pitch_semitones(pitch_semitones);
    if clamped.abs() < 0.05 {
        "0.0 st".to_string()
    } else {
        format!("{clamped:+.1} st")
    }
}

/// Formats the currently speaking summary line matching Go `DashboardView.formatSpeakingText`.
pub fn format_speaking_text_for_item(item: &QueueItem, paused: bool, mic_paused: bool) -> String {
    let speaker = item
        .event
        .as_ref()
        .map(|ev| {
            if !ev.display_name.trim().is_empty() {
                ev.display_name.as_str()
            } else if !ev.user_name.trim().is_empty() {
                ev.user_name.as_str()
            } else {
                "Unknown"
            }
        })
        .unwrap_or("Unknown");
    let prefix = if paused {
        "Paused"
    } else if mic_paused {
        "Paused (Mic Active)"
    } else {
        "Speaking"
    };
    let voice_name = voice_display_name(&item.voice_id);
    format!(
        "{prefix} — {speaker}: {:?}  •  Voice: {voice_name}  •  Speed: {:.2}x",
        item.text, item.speed
    )
}

/// Recent chat/event activity row stored in the bounded Dashboard ring buffer.
#[derive(Debug, Clone, Default)]
pub struct ActivityEntry {
    pub id: String,
    pub timestamp: DateTime<Utc>,
    pub platform: String,
    pub user_name: String,
    pub display_name: String,
    pub user_id: String,
    pub avatar_url: String,
    pub user_color: String,
    pub roles: Vec<String>,
    pub is_action: bool,
    pub text: String,
    pub emotes: Vec<tc_chat::EmoteSpan>,
    pub translated_text: String,
    pub source_lang: String,
    pub voice: String,
    pub kind: String,
    pub outcome: String,
}

impl ActivityEntry {
    /// Returns the preferred human-readable sender name.
    pub fn effective_display_name(&self) -> &str {
        if !self.display_name.trim().is_empty() {
            &self.display_name
        } else if !self.user_name.trim().is_empty() {
            &self.user_name
        } else {
            "Unknown"
        }
    }
}

/// Cached connection state for a single streaming platform badge in the Dashboard header strip.
#[derive(Debug, Clone)]
pub struct PlatformHealth {
    pub platform: String,
    pub status: String,
    pub detail: String,
}

impl PlatformHealth {
    pub fn new(platform: impl Into<String>) -> Self {
        Self {
            platform: platform.into(),
            status: "disconnected".to_string(),
            detail: "Not connected".to_string(),
        }
    }

    pub fn tooltip(&self) -> String {
        let label = tc_ui_kit::platform_display_name(&self.platform);
        if self.detail.trim().is_empty() {
            format!("{label}: {} (click to configure)", self.status)
        } else {
            format!(
                "{label}: {} — {} (click to configure)",
                self.status, self.detail
            )
        }
    }
}

/// State for the Quick Speak composer card.
#[derive(Debug, Clone)]
pub struct QuickSpeakState {
    pub text: String,
    pub voice_id: String,
    pub speed: f32,
    pub pitch: f32,
}

impl Default for QuickSpeakState {
    fn default() -> Self {
        Self {
            text: String::new(),
            voice_id: DEFAULT_VOICE_ID.to_string(),
            speed: 1.0,
            pitch: 0.0,
        }
    }
}

/// State for the Quick-Assign Viewer Voice & Pitch card.
#[derive(Debug, Clone)]
pub struct QuickAssignState {
    pub platform: String,
    pub username: String,
    pub link_profile_key: String,
    pub voice_id: String,
    pub speed: f32,
    pub pitch: f32,
    pub ignored: bool,
}

impl Default for QuickAssignState {
    fn default() -> Self {
        Self {
            platform: "twitch".to_string(),
            username: String::new(),
            link_profile_key: String::new(),
            voice_id: DEFAULT_VOICE_ID.to_string(),
            speed: 1.0,
            pitch: 0.0,
            ignored: false,
        }
    }
}

/// Live microphone monitor level state displayed in the VU meter strip.
#[derive(Debug, Clone)]
pub struct MicStatusState {
    pub db: f32,
    pub threshold_db: f32,
    pub speaking: bool,
    pub muted: bool,
    pub gate_mode: String,
}

impl Default for MicStatusState {
    fn default() -> Self {
        Self {
            db: -60.0,
            threshold_db: tc_config::DEFAULT_MIC_THRESHOLD_DB,
            speaking: false,
            muted: false,
            gate_mode: tc_config::MIC_GATE_MODE_OFF.to_string(),
        }
    }
}

/// Live speech-to-text subsystem status badge state.
#[derive(Debug, Clone, Default)]
pub struct SttStatusState {
    pub speaking: bool,
    pub transcribing: bool,
    pub err: String,
}

impl SttStatusState {
    pub fn label_and_tone(&self) -> (String, BadgeTone) {
        if !self.err.trim().is_empty() {
            ("STT: Error".to_string(), BadgeTone::Rose)
        } else if self.transcribing {
            ("STT: Transcribing".to_string(), BadgeTone::Sky)
        } else if self.speaking {
            ("STT: Listening".to_string(), BadgeTone::Emerald)
        } else {
            ("STT: Ready".to_string(), BadgeTone::Slate)
        }
    }
}

/// Live OBS WebSocket status badge state.
#[derive(Debug, Clone)]
pub struct ObsStatusState {
    pub state: String,
    pub address: String,
    pub version: String,
    pub last_error: String,
}

impl Default for ObsStatusState {
    fn default() -> Self {
        Self {
            state: "Disconnected".to_string(),
            address: String::new(),
            version: String::new(),
            last_error: String::new(),
        }
    }
}

impl ObsStatusState {
    pub fn label_and_tone(&self) -> (String, BadgeTone) {
        match self.state.trim().to_ascii_lowercase().as_str() {
            "connected" => ("OBS: Connected".to_string(), BadgeTone::Emerald),
            "connecting" => ("OBS: Connecting".to_string(), BadgeTone::Amber),
            "error" => ("OBS: Error".to_string(), BadgeTone::Rose),
            _ => ("OBS: Offline".to_string(), BadgeTone::Slate),
        }
    }
}

/// Live Remote Processing worker status badge state.
#[derive(Debug, Clone, Default)]
pub struct RemoteStatusState {
    pub connected: bool,
    pub state: String,
    pub provider: String,
    pub version: String,
    pub err: String,
}

impl RemoteStatusState {
    pub fn label_and_tone(&self) -> (String, BadgeTone) {
        if self.connected {
            let label = if self.provider.trim().is_empty() {
                "Remote: Connected".to_string()
            } else {
                format!("Remote: {}", self.provider)
            };
            (label, BadgeTone::Emerald)
        } else if !self.err.trim().is_empty() {
            ("Remote: Error".to_string(), BadgeTone::Rose)
        } else {
            ("Remote: Local".to_string(), BadgeTone::Slate)
        }
    }
}

/// Compact representation of a held AutoMod message for display in the quick-moderation strip.
#[derive(Debug, Clone)]
pub struct HeldMessageView {
    pub message_id: String,
    pub channel: String,
    pub user_display: String,
    pub text: String,
    pub reason: String,
    pub is_demo: bool,
}
