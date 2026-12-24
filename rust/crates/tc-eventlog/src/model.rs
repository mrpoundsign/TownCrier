//! Event log domain models, outcome classifications, retention policies,
//! query filtering, and summary aggregation.
//!
//! Ported from Go `internal/eventlog/model.go`.

use std::collections::HashMap;
use std::fmt;
use std::str::FromStr;

use chrono::{DateTime, Duration, Utc};
use serde::{Deserialize, Deserializer, Serialize, Serializer};
use tc_chat::EmoteSpan;
use tc_config::LiveLogPreset;

/// Pipeline or speech queue fate of an inbound stream event.
#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub enum EventOutcome {
    // Passed filters -> Speech Queue lifecycle outcomes
    Queued,
    Spoken,
    DroppedStale,
    DroppedPanic,
    DroppedModeration,
    Skipped,
    ErrorTts,
    TtsDisabled,

    // Rejected by pre-queue filters
    DroppedBot,
    DroppedBotCommand,
    DroppedReadRules,
    DroppedDisabled,
    DroppedThreshold,
    DroppedSanitized,

    // Inbound platform moderation sync action
    ModerationEvent,
    HeldForReview,

    // Local microphone speech-to-text transcript
    Stt,

    // Empty or forward-compatible custom outcome string
    Other(String),
}

impl Default for EventOutcome {
    fn default() -> Self {
        Self::Other(String::new())
    }
}

impl EventOutcome {
    /// Returns the canonical persisted string representation of this outcome.
    pub fn as_str(&self) -> &str {
        match self {
            Self::Queued => "queued",
            Self::Spoken => "spoken",
            Self::DroppedStale => "dropped_stale",
            Self::DroppedPanic => "dropped_panic",
            Self::DroppedModeration => "dropped_moderation",
            Self::Skipped => "skipped",
            Self::ErrorTts => "error_tts",
            Self::TtsDisabled => "tts_disabled",
            Self::DroppedBot => "dropped_bot",
            Self::DroppedBotCommand => "dropped_bot_command",
            Self::DroppedReadRules => "dropped_read_rules",
            Self::DroppedDisabled => "dropped_disabled",
            Self::DroppedThreshold => "dropped_threshold",
            Self::DroppedSanitized => "dropped_sanitized",
            Self::ModerationEvent => "moderation_event",
            Self::HeldForReview => "held_for_review",
            Self::Stt => "stt",
            Self::Other(s) => s.as_str(),
        }
    }

    /// Parses a persisted outcome string, preserving unknown values in `Other`.
    pub fn from_str_lossy(s: &str) -> Self {
        match s {
            "queued" => Self::Queued,
            "spoken" => Self::Spoken,
            "dropped_stale" => Self::DroppedStale,
            "dropped_panic" => Self::DroppedPanic,
            "dropped_moderation" => Self::DroppedModeration,
            "skipped" => Self::Skipped,
            "error_tts" => Self::ErrorTts,
            "tts_disabled" => Self::TtsDisabled,
            "dropped_bot" => Self::DroppedBot,
            "dropped_bot_command" => Self::DroppedBotCommand,
            "dropped_read_rules" => Self::DroppedReadRules,
            "dropped_disabled" => Self::DroppedDisabled,
            "dropped_threshold" => Self::DroppedThreshold,
            "dropped_sanitized" => Self::DroppedSanitized,
            "moderation_event" => Self::ModerationEvent,
            "held_for_review" => Self::HeldForReview,
            "stt" => Self::Stt,
            other => Self::Other(other.to_string()),
        }
    }

    /// Returns a concise human-readable badge label for this outcome.
    pub fn display_label(&self) -> &str {
        match self {
            Self::Spoken => "🗣️ Spoken",
            Self::Queued => "⏳ Queued",
            Self::DroppedStale => "⏱️ Dropped (Stale >TTL)",
            Self::DroppedPanic => "🚨 Dropped (Panic Mute)",
            Self::DroppedModeration => "🛡️ Dropped (Mod Action)",
            Self::Skipped => "⏭️ Skipped / Cleared",
            Self::ErrorTts => "⚠️ TTS / Audio Error",
            Self::TtsDisabled => "🔇 TTS Disabled",
            Self::DroppedBot => "🤖 Ignored (Bot / Muted)",
            Self::DroppedBotCommand => "🤖 Handled (Bot Command / Plugin)",
            Self::DroppedReadRules => "📏 Filtered (Read Rules)",
            Self::DroppedDisabled => "🔕 Filtered (Alert Disabled)",
            Self::DroppedThreshold => "📉 Filtered (Below Threshold)",
            Self::DroppedSanitized => "🧹 Filtered (Empty / Blocked)",
            Self::ModerationEvent => "🛡️ Moderation Action",
            Self::HeldForReview => "🛡️ Held for Review",
            Self::Stt => "🎙️ Voice (STT)",
            Self::Other(s) if s.is_empty() => "Unknown",
            Self::Other(s) => s.as_str(),
        }
    }

    /// Returns true if this outcome is the empty string.
    pub fn is_empty(&self) -> bool {
        self.as_str().is_empty()
    }
}

impl fmt::Display for EventOutcome {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

impl FromStr for EventOutcome {
    type Err = std::convert::Infallible;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        Ok(Self::from_str_lossy(s))
    }
}

impl Serialize for EventOutcome {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.serialize_str(self.as_str())
    }
}

impl<'de> Deserialize<'de> for EventOutcome {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let s = String::deserialize(deserializer)?;
        Ok(Self::from_str_lossy(&s))
    }
}

/// Active or completed livestreaming session across one or more platforms.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StreamSession {
    pub id: i64,
    pub started_at: DateTime<Utc>,
    /// `None` means the session is currently active.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ended_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub platforms: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub channels: Vec<String>,
}

impl Default for StreamSession {
    fn default() -> Self {
        Self {
            id: 0,
            started_at: DateTime::<Utc>::UNIX_EPOCH,
            ended_at: None,
            platforms: Vec::new(),
            channels: Vec::new(),
        }
    }
}

fn is_zero_i64(v: &i64) -> bool {
    *v == 0
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

fn is_zero_f32(v: &f32) -> bool {
    *v == 0.0
}

fn is_zero_f64(v: &f64) -> bool {
    *v == 0.0
}

fn is_false(v: &bool) -> bool {
    !*v
}

/// Single structured chat, alert, or moderation log document.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct Entry {
    pub id: String,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub session_id: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub created_at: Option<DateTime<Utc>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub updated_at: Option<DateTime<Utc>>,
    pub platform: String,
    pub channel: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub stream_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub stream_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub stream_orientation: String,
    pub kind: String,
    pub is_paid_or_event: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub is_action: bool,
    pub user_id: String,
    pub user_name: String,
    pub display_name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub avatar_url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub user_color: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub roles: Vec<String>,
    pub raw_text: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub emotes: Vec<EmoteSpan>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub translated_text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub source_lang: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub spoken_text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub voice_id: String,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub speed: f32,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub amount: f64,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub unit_amount: f64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub currency: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub item_name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub sub_tier: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub recipient: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reward_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reward_title: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub months: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub count: i32,
    pub passed_filters: bool,
    pub spoken: bool,
    pub outcome: EventOutcome,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub outcome_detail: String,
}

/// Post-enqueue status transition (e.g. spoken or dropped in queue).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct OutcomeUpdate {
    pub spoken: bool,
    pub outcome: EventOutcome,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub outcome_detail: String,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub speed: f32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub updated_at: Option<DateTime<Utc>>,
}

/// In-place content/translation update for an existing `Entry`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct ContentUpdate {
    pub raw_text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub translated_text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub source_lang: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub outcome_detail: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub updated_at: Option<DateTime<Utc>>,
}

/// High-level status filters in the search UI.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum OutcomeFilterMode {
    #[default]
    All,
    SpokenOnly,
    PassedFilters,
    DroppedQueue,
    FilteredOut,
    Moderation,
}

/// Dynamic `created_at`-based retention windows for chat vs. paid/stream events.
/// A value of `<= 0` means keep forever (no expiration).
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct RetentionPolicy {
    pub chat_retention_days: i32,
    pub event_retention_days: i32,
    #[serde(skip)]
    pub now: Option<DateTime<Utc>>,
}

impl RetentionPolicy {
    /// Computes the UTC cutoff timestamps for regular chat and paid/stream events.
    /// `None` indicates no expiration cutoff is active for that category.
    pub fn cutoffs(self) -> (Option<DateTime<Utc>>, Option<DateTime<Utc>>) {
        let now = self.now.unwrap_or_else(Utc::now);
        let chat_cutoff = if self.chat_retention_days > 0 {
            Some(now - Duration::days(self.chat_retention_days as i64))
        } else {
            None
        };
        let event_cutoff = if self.event_retention_days > 0 {
            Some(now - Duration::days(self.event_retention_days as i64))
        } else {
            None
        };
        (chat_cutoff, event_cutoff)
    }
}

/// Search, date-range, session, attribute, and pagination parameters.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct QueryFilter {
    pub session_id: i64,
    pub session_ids: Vec<i64>,
    pub from: Option<DateTime<Utc>>,
    pub to: Option<DateTime<Utc>>,
    pub platform: String,
    pub channel: String,
    pub kind_filter: String,
    pub user_query: String,
    pub text_query: String,
    pub outcome_mode: OutcomeFilterMode,
    pub outcome: EventOutcome,
    pub hide_bots: bool,
    pub show_stt: bool,
    pub excluded_users: Vec<String>,
    pub limit: usize,
    pub offset: usize,
    pub skip_summary: bool,
    #[serde(skip)]
    pub retention: RetentionPolicy,
}

/// Aggregated stream event and monetization metrics for a `QueryFilter`.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct QuerySummary {
    pub total_subs: i32,
    pub total_gift_subs: i32,
    pub total_bits: f64,
    pub total_diamonds: f64,
    pub total_jewels: f64,
    pub total_kicks: f64,
    #[serde(skip_serializing_if = "HashMap::is_empty")]
    pub super_chat_by_curr: HashMap<String, f64>,
    pub total_raids: i32,
    pub total_raid_viewers: i32,
    pub total_follows: i32,
    pub total_redemptions: i32,
}

impl QuerySummary {
    /// Accumulates a single `Entry` into this summary if it is an alert or monetization event.
    pub fn add_entry(&mut self, e: &Entry) {
        let kind = e.kind.trim().to_ascii_lowercase();
        if kind.is_empty() || kind == "message" || kind == "moderation" || kind == "stt" {
            return;
        }
        let plat = e.platform.trim().to_ascii_lowercase();
        let curr = e.currency.trim().to_ascii_uppercase();
        let cnt = if e.count <= 0 { 1 } else { e.count };
        self.accumulate_row(&kind, &plat, &curr, 1, e.amount, cnt);
    }

    /// Adds aggregated metrics for a kind/platform/currency group to this summary.
    pub fn accumulate_row(
        &mut self,
        kind: &str,
        platform: &str,
        currency: &str,
        row_count: i32,
        sum_amount: f64,
        sum_count: i32,
    ) {
        let plat = platform.trim().to_ascii_lowercase();
        let curr = currency.trim().to_ascii_uppercase();
        match kind {
            "sub" | "resub" | "sub_upgrade" | "membership" => {
                self.total_subs += row_count;
            }
            "gift_sub" | "gift_membership" => {
                self.total_gift_subs += sum_count;
            }
            "cheer" => {
                self.total_bits += sum_amount;
            }
            "gift" => {
                let val = if sum_amount <= 0.0 {
                    sum_count as f64
                } else {
                    sum_amount
                };
                if plat == "kick" || curr == "KICKS" {
                    self.total_kicks += val;
                } else if plat == "youtube" || curr == "JEWELS" || curr == "JEWEL" {
                    self.total_jewels += val;
                } else if plat == "tiktok" || curr == "DIAMONDS" || curr == "DIAMOND" {
                    self.total_diamonds += val;
                }
            }
            "super_chat" | "super_sticker" | "superchat" | "supersticker" | "charity_donation" => {
                let key = if curr.is_empty() {
                    "USD".to_string()
                } else {
                    curr
                };
                *self.super_chat_by_curr.entry(key).or_insert(0.0) += sum_amount;
            }
            "raid" => {
                self.total_raids += row_count;
                self.total_raid_viewers += sum_count;
            }
            "follow" => {
                self.total_follows += row_count;
            }
            "redemption" => {
                self.total_redemptions += row_count;
            }
            _ => {}
        }
    }
}

/// Page of matching log entries, total matching row count, and aggregated summary totals.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct QueryResult {
    pub entries: Vec<Entry>,
    pub total_count: usize,
    pub summary: QuerySummary,
}

/// Converts a saved `tc_config::LiveLogPreset` into a `QueryFilter`.
pub fn filter_from_preset(
    preset: &LiveLogPreset,
    session_id: i64,
    excluded_users: &[String],
    limit: usize,
) -> QueryFilter {
    let mut plat_clean = preset.platform.trim().to_ascii_lowercase();
    if matches!(plat_clean.as_str(), "" | "all" | "all platforms") {
        plat_clean.clear();
    }

    let kind_filter = match preset.event_type.trim().to_ascii_lowercase().as_str() {
        "chat only" | "chat messages only" | "chat" | "message" => "chat",
        "alerts only" | "stream alerts & paid only" | "alerts" => "alerts",
        "follows" | "follow" => "follow",
        "subscriptions" | "subs & giftsubs" | "sub" => "sub",
        "cheers / gifts" | "cheers / super chats / gifts" | "cheer" => "cheer",
        "raids / hosts" | "raids" | "raid" => "raid",
        "redemptions" | "channel point redemptions" | "redemption" => "redemption",
        "moderation" | "moderation actions" => "moderation",
        "voice (stt)" | "stt" | "voice" => "stt",
        _ => "",
    };

    let outcome_mode = match preset.outcome.trim().to_ascii_lowercase().as_str() {
        "spoken only" | "spoken_only" => OutcomeFilterMode::SpokenOnly,
        "passed filters (spoken + queue-dropped)"
        | "passed filters (spoken + queued)"
        | "passed_filters" => OutcomeFilterMode::PassedFilters,
        "dropped in queue (stale / panic / mod / skip)"
        | "dropped in queue (stale / panic / skipped)"
        | "dropped_queue" => OutcomeFilterMode::DroppedQueue,
        "filtered out (bot / read rules / blocked)"
        | "filtered out (bots / rules / thresholds)"
        | "filtered_out" => OutcomeFilterMode::FilteredOut,
        "moderation actions" | "moderation" => OutcomeFilterMode::Moderation,
        _ => OutcomeFilterMode::All,
    };

    let sid = if preset.session_mode.trim().eq_ignore_ascii_case("all") {
        0
    } else {
        session_id
    };
    let effective_limit = if limit == 0 { 50 } else { limit };
    let excluded = if preset.hide_bots {
        excluded_users.to_vec()
    } else {
        Vec::new()
    };

    QueryFilter {
        session_id: sid,
        platform: plat_clean,
        kind_filter: kind_filter.to_string(),
        user_query: preset.user_query.trim().to_string(),
        text_query: preset.text_query.trim().to_string(),
        outcome_mode,
        hide_bots: preset.hide_bots,
        show_stt: preset.show_stt,
        excluded_users: excluded,
        limit: effective_limit,
        ..Default::default()
    }
}

/// Evaluates whether an in-memory `Entry` satisfies a `QueryFilter`.
pub fn entry_matches_filter(e: &Entry, f: &QueryFilter) -> bool {
    if !f.session_ids.is_empty() {
        if !f.session_ids.contains(&e.session_id) {
            return false;
        }
    } else if f.session_id > 0 && e.session_id != f.session_id {
        return false;
    }

    let created = e.created_at.unwrap_or(DateTime::<Utc>::MIN_UTC);
    if let Some(from) = f.from {
        if created < from {
            return false;
        }
    }
    if let Some(to) = f.to {
        if created > to {
            return false;
        }
    }

    let kind_lower = e.kind.trim().to_ascii_lowercase();
    let kf_lower = f.kind_filter.trim().to_ascii_lowercase();
    let allow_stt = f.show_stt || kf_lower == "stt";
    if !f.platform.is_empty()
        && f.platform != "all"
        && !e.platform.eq_ignore_ascii_case(&f.platform)
        && (kind_lower != "stt" || !allow_stt)
    {
        return false;
    }
    if !f.channel.is_empty()
        && !f.channel.eq_ignore_ascii_case("all")
        && !e.channel.eq_ignore_ascii_case(&f.channel)
    {
        return false;
    }

    match kf_lower.as_str() {
        "" | "all" => {
            if kind_lower == "stt" && !f.show_stt {
                return false;
            }
        }
        "chat" | "message" => {
            if kind_lower != "message" && (!f.show_stt || kind_lower != "stt") {
                return false;
            }
        }
        "alerts" => {
            if matches!(kind_lower.as_str(), "message" | "moderation" | "stt" | "") {
                return false;
            }
        }
        "follow" => {
            if kind_lower != "follow" {
                return false;
            }
        }
        "sub" => {
            if !matches!(
                kind_lower.as_str(),
                "sub"
                    | "resub"
                    | "gift_sub"
                    | "gift_redemption"
                    | "sub_upgrade"
                    | "membership"
                    | "gift_membership"
            ) {
                return false;
            }
        }
        "cheer" => {
            if !matches!(
                kind_lower.as_str(),
                "cheer"
                    | "bits_badge_tier"
                    | "gift"
                    | "superchat"
                    | "supersticker"
                    | "super_chat"
                    | "super_sticker"
                    | "charity_donation"
            ) {
                return false;
            }
        }
        "raid" => {
            if kind_lower != "raid" {
                return false;
            }
        }
        "redemption" => {
            if kind_lower != "redemption" {
                return false;
            }
        }
        "moderation" => {
            if kind_lower != "moderation" {
                return false;
            }
        }
        "stt" => {
            if kind_lower != "stt" {
                return false;
            }
        }
        _ => {
            if !kind_lower.eq_ignore_ascii_case(f.kind_filter.trim()) {
                return false;
            }
        }
    }

    if f.hide_bots && f.outcome != EventOutcome::DroppedBot {
        if e.outcome == EventOutcome::DroppedBot {
            return false;
        }
        if e.roles.iter().any(|r| r.trim().eq_ignore_ascii_case("bot")) {
            return false;
        }
        let e_plat = e.platform.trim().to_ascii_lowercase();
        let u_name = e.user_name.trim().trim_start_matches('@').to_lowercase();
        let u_id = e.user_id.trim().trim_start_matches('@').to_lowercase();
        for ex in &f.excluded_users {
            let ex_raw = ex.trim().to_lowercase();
            if let Some((ex_plat, ex_user)) = ex_raw.split_once(':') {
                let ex_plat = ex_plat.trim();
                let ex_user = ex_user.trim().trim_start_matches('@');
                if ex_user.is_empty() {
                    continue;
                }
                if !ex_plat.is_empty() && ex_plat != "all" && ex_plat != "*" && ex_plat != e_plat {
                    continue;
                }
                if ex_user == u_name || (!u_id.is_empty() && ex_user == u_id) {
                    return false;
                }
                continue;
            }
            let ex_clean = ex_raw.trim_start_matches('@');
            if !ex_clean.is_empty()
                && (ex_clean == u_name || (!u_id.is_empty() && ex_clean == u_id))
            {
                return false;
            }
        }
    }

    if !f.user_query.is_empty() {
        let uq = f.user_query.to_lowercase();
        if !e.user_id.to_lowercase().contains(&uq)
            && !e.user_name.to_lowercase().contains(&uq)
            && !e.display_name.to_lowercase().contains(&uq)
        {
            return false;
        }
    }

    if !f.text_query.is_empty() {
        let tq = f.text_query.to_lowercase();
        if !e.raw_text.to_lowercase().contains(&tq)
            && !e.translated_text.to_lowercase().contains(&tq)
            && !e.spoken_text.to_lowercase().contains(&tq)
            && !e.item_name.to_lowercase().contains(&tq)
            && !e.reward_title.to_lowercase().contains(&tq)
            && !e.recipient.to_lowercase().contains(&tq)
        {
            return false;
        }
    }

    match f.outcome_mode {
        OutcomeFilterMode::SpokenOnly => e.spoken,
        OutcomeFilterMode::PassedFilters => e.passed_filters,
        OutcomeFilterMode::DroppedQueue => {
            e.passed_filters && !e.spoken && e.outcome != EventOutcome::Queued
        }
        OutcomeFilterMode::FilteredOut => {
            !e.passed_filters
                && e.outcome != EventOutcome::ModerationEvent
                && e.outcome != EventOutcome::Stt
        }
        OutcomeFilterMode::Moderation => {
            e.outcome == EventOutcome::ModerationEvent
                || e.outcome == EventOutcome::DroppedModeration
        }
        OutcomeFilterMode::All => true,
    }
}
