//! Filtering, density, session selection, and summary metric helpers for `tc-ui-logs`.

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};
use tc_eventlog::{Entry, EventOutcome, OutcomeFilterMode, QueryFilter, QuerySummary};

/// Row visual density preset for the virtualized event log table.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum LogDensity {
    Compact,
    #[default]
    Comfortable,
    Expanded,
}

impl LogDensity {
    pub const ALL: &'static [Self] = &[Self::Compact, Self::Comfortable, Self::Expanded];

    pub fn label(self) -> &'static str {
        match self {
            Self::Compact => "Compact",
            Self::Comfortable => "Comfortable",
            Self::Expanded => "Expanded",
        }
    }

    pub fn base_row_height(self) -> f32 {
        match self {
            Self::Compact => 26.0,
            Self::Comfortable => 38.0,
            Self::Expanded => 56.0,
        }
    }

    pub fn next(self) -> Self {
        match self {
            Self::Compact => Self::Comfortable,
            Self::Comfortable => Self::Expanded,
            Self::Expanded => Self::Compact,
        }
    }
}

/// Computes the exact pixel row height for `egui::ScrollArea::show_rows`.
pub fn row_height_for_density(density: LogDensity, font_scale: f32) -> f32 {
    let clamped = font_scale.clamp(0.6, 2.5);
    (density.base_row_height() * clamped).round().max(22.0)
}

/// High-level event kind filter options matching Go `internal/ui/logs_view.go`.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum LogEventKindFilter {
    #[default]
    All,
    ChatOnly,
    AlertsOnly,
    Follows,
    Subscriptions,
    CheersGifts,
    Raids,
    Redemptions,
    Moderation,
    Stt,
}

impl LogEventKindFilter {
    pub const ALL: &'static [Self] = &[
        Self::All,
        Self::ChatOnly,
        Self::AlertsOnly,
        Self::Follows,
        Self::Subscriptions,
        Self::CheersGifts,
        Self::Raids,
        Self::Redemptions,
        Self::Moderation,
        Self::Stt,
    ];

    pub fn label(self) -> &'static str {
        match self {
            Self::All => "All Types",
            Self::ChatOnly => "Chat Only",
            Self::AlertsOnly => "Alerts Only",
            Self::Follows => "Follows",
            Self::Subscriptions => "Subscriptions",
            Self::CheersGifts => "Cheers / Gifts",
            Self::Raids => "Raids / Hosts",
            Self::Redemptions => "Redemptions",
            Self::Moderation => "Moderation",
            Self::Stt => "Voice (STT)",
        }
    }

    pub fn from_preset_str(raw: &str) -> Self {
        match raw.trim().to_ascii_lowercase().as_str() {
            "chat only" | "chat messages only" | "chat" | "message" => Self::ChatOnly,
            "alerts only" | "stream alerts & paid only" | "alerts" => Self::AlertsOnly,
            "follows" | "follow" => Self::Follows,
            "subscriptions" | "subs & giftsubs" | "sub" => Self::Subscriptions,
            "cheers / gifts" | "cheers / super chats / gifts" | "cheer" => Self::CheersGifts,
            "raids / hosts" | "raids" | "raid" => Self::Raids,
            "redemptions" | "channel point redemptions" | "redemption" => Self::Redemptions,
            "moderation" | "moderation actions" => Self::Moderation,
            "voice (stt)" | "stt" | "voice" => Self::Stt,
            _ => Self::All,
        }
    }

    pub fn as_eventlog_kind(self) -> &'static str {
        match self {
            Self::All => "",
            Self::ChatOnly => "chat",
            Self::AlertsOnly => "alerts",
            Self::Follows => "follow",
            Self::Subscriptions => "sub",
            Self::CheersGifts => "cheer",
            Self::Raids => "raid",
            Self::Redemptions => "redemption",
            Self::Moderation => "moderation",
            Self::Stt => "stt",
        }
    }
}

/// Outcome pill filter buckets for the toolbar.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum LogOutcomeFilter {
    #[default]
    All,
    Spoken,
    Queued,
    Skipped,
    Blocked,
    Held,
    Error,
    Moderation,
    Stt,
}

impl LogOutcomeFilter {
    pub const ALL: &'static [Self] = &[
        Self::All,
        Self::Spoken,
        Self::Queued,
        Self::Skipped,
        Self::Blocked,
        Self::Held,
        Self::Error,
        Self::Moderation,
        Self::Stt,
    ];

    pub fn label(self) -> &'static str {
        match self {
            Self::All => "All Statuses",
            Self::Spoken => "Spoken",
            Self::Queued => "Queued",
            Self::Skipped => "Skipped",
            Self::Blocked => "Blocked / Filtered",
            Self::Held => "Held for Review",
            Self::Error => "Error",
            Self::Moderation => "Moderation",
            Self::Stt => "Voice (STT)",
        }
    }

    pub fn from_preset_str(raw: &str) -> Self {
        match raw.trim().to_ascii_lowercase().as_str() {
            "spoken" | "spoken only" | "spoken_only" => Self::Spoken,
            "queued" => Self::Queued,
            "skipped" | "dropped in queue (stale / panic / mod / skip)" | "dropped_queue" => {
                Self::Skipped
            }
            "blocked"
            | "filtered"
            | "filtered out (bot / read rules / blocked)"
            | "filtered_out" => Self::Blocked,
            "held" | "held for review" | "held_for_review" => Self::Held,
            "error" | "error_tts" => Self::Error,
            "moderation" | "moderation actions" => Self::Moderation,
            "stt" | "voice (stt)" => Self::Stt,
            _ => Self::All,
        }
    }

    pub fn matches(self, entry: &Entry) -> bool {
        match self {
            Self::All => true,
            Self::Spoken => entry.spoken || entry.outcome == EventOutcome::Spoken,
            Self::Queued => entry.outcome == EventOutcome::Queued,
            Self::Skipped => matches!(
                entry.outcome,
                EventOutcome::Skipped
                    | EventOutcome::DroppedStale
                    | EventOutcome::DroppedPanic
                    | EventOutcome::TtsDisabled
            ),
            Self::Blocked => matches!(
                entry.outcome,
                EventOutcome::DroppedBot
                    | EventOutcome::DroppedBotCommand
                    | EventOutcome::DroppedReadRules
                    | EventOutcome::DroppedDisabled
                    | EventOutcome::DroppedThreshold
                    | EventOutcome::DroppedSanitized
                    | EventOutcome::DroppedModeration
            ),
            Self::Held => entry.outcome == EventOutcome::HeldForReview,
            Self::Error => entry.outcome == EventOutcome::ErrorTts,
            Self::Moderation => matches!(
                entry.outcome,
                EventOutcome::ModerationEvent | EventOutcome::DroppedModeration
            ),
            Self::Stt => {
                entry.outcome == EventOutcome::Stt || entry.kind.eq_ignore_ascii_case("stt")
            }
        }
    }

    pub fn to_outcome_mode(self) -> OutcomeFilterMode {
        match self {
            Self::All | Self::Queued | Self::Held | Self::Error | Self::Stt => {
                OutcomeFilterMode::All
            }
            Self::Spoken => OutcomeFilterMode::SpokenOnly,
            Self::Skipped => OutcomeFilterMode::DroppedQueue,
            Self::Blocked => OutcomeFilterMode::FilteredOut,
            Self::Moderation => OutcomeFilterMode::Moderation,
        }
    }
}

/// Platform checkbox toggles used in the Logs filter toolbar.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct LogPlatformFilter {
    pub twitch: bool,
    pub youtube: bool,
    pub kick: bool,
    pub tiktok: bool,
    pub stt: bool,
}

impl Default for LogPlatformFilter {
    fn default() -> Self {
        Self {
            twitch: true,
            youtube: true,
            kick: true,
            tiktok: true,
            stt: true,
        }
    }
}

impl LogPlatformFilter {
    pub fn all_enabled(&self) -> bool {
        self.twitch && self.youtube && self.kick && self.tiktok && self.stt
    }

    pub fn set_all(&mut self, value: bool) {
        self.twitch = value;
        self.youtube = value;
        self.kick = value;
        self.tiktok = value;
        self.stt = value;
    }

    pub fn from_single_platform(platform: &str) -> Self {
        match platform.trim().to_ascii_lowercase().as_str() {
            "twitch" => Self {
                twitch: true,
                youtube: false,
                kick: false,
                tiktok: false,
                stt: false,
            },
            "youtube" | "yt" => Self {
                twitch: false,
                youtube: true,
                kick: false,
                tiktok: false,
                stt: false,
            },
            "kick" => Self {
                twitch: false,
                youtube: false,
                kick: true,
                tiktok: false,
                stt: false,
            },
            "tiktok" => Self {
                twitch: false,
                youtube: false,
                kick: false,
                tiktok: true,
                stt: false,
            },
            "stt" | "voice" => Self {
                twitch: false,
                youtube: false,
                kick: false,
                tiktok: false,
                stt: true,
            },
            _ => Self::default(),
        }
    }

    pub fn allows_entry(&self, entry: &Entry) -> bool {
        if entry.kind.eq_ignore_ascii_case("stt") || entry.outcome == EventOutcome::Stt {
            return self.stt;
        }
        match entry.platform.trim().to_ascii_lowercase().as_str() {
            "twitch" => self.twitch,
            "youtube" | "yt" => self.youtube,
            "kick" => self.kick,
            "tiktok" => self.tiktok,
            "" => self.stt,
            _ => true,
        }
    }

    pub fn single_platform_name(&self) -> Option<&'static str> {
        let count = [self.twitch, self.youtube, self.kick, self.tiktok]
            .into_iter()
            .filter(|v| *v)
            .count();
        if count != 1 {
            return None;
        }
        if self.twitch {
            Some("twitch")
        } else if self.youtube {
            Some("youtube")
        } else if self.kick {
            Some("kick")
        } else if self.tiktok {
            Some("tiktok")
        } else {
            None
        }
    }
}

/// Complete toolbar filter state for `LogsView` and detached `LiveLogWindowState`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct LogFilterState {
    pub search_query: String,
    pub user_query: String,
    /// `0` = All Sessions, `-1` = Latest Session, `>0` = specific session ID.
    pub selected_session_id: i64,
    pub platforms: LogPlatformFilter,
    pub kind: LogEventKindFilter,
    pub outcome: LogOutcomeFilter,
    pub hide_bots: bool,
    pub show_stt: bool,
    pub show_summary: bool,
    pub auto_scroll: bool,
    pub newest_at_bottom: bool,
    pub density: LogDensity,
    pub font_scale: f32,
}

impl Default for LogFilterState {
    fn default() -> Self {
        Self {
            search_query: String::new(),
            user_query: String::new(),
            selected_session_id: 0,
            platforms: LogPlatformFilter::default(),
            kind: LogEventKindFilter::All,
            outcome: LogOutcomeFilter::All,
            hide_bots: false,
            show_stt: true,
            show_summary: true,
            auto_scroll: true,
            newest_at_bottom: true,
            density: LogDensity::Comfortable,
            font_scale: 1.0,
        }
    }
}

impl LogFilterState {
    pub fn clear_search(&mut self) {
        self.search_query.clear();
        self.user_query.clear();
    }

    pub fn reset_filters(&mut self) {
        let density = self.density;
        let font_scale = self.font_scale;
        let auto_scroll = self.auto_scroll;
        let newest_at_bottom = self.newest_at_bottom;
        *self = Self {
            density,
            font_scale,
            auto_scroll,
            newest_at_bottom,
            ..Self::default()
        };
    }

    pub fn to_query_filter(&self, latest_session_id: i64, limit: usize) -> QueryFilter {
        let sid = if self.selected_session_id == -1 {
            latest_session_id.max(0)
        } else {
            self.selected_session_id.max(0)
        };
        QueryFilter {
            session_id: sid,
            platform: self
                .platforms
                .single_platform_name()
                .unwrap_or("")
                .to_string(),
            kind_filter: self.kind.as_eventlog_kind().to_string(),
            user_query: self.user_query.trim().to_string(),
            text_query: self.search_query.trim().to_string(),
            outcome_mode: self.outcome.to_outcome_mode(),
            hide_bots: self.hide_bots,
            show_stt: self.show_stt && self.platforms.stt,
            limit,
            ..Default::default()
        }
    }
}

/// Evaluates whether an in-memory `Entry` passes `filter`.
pub fn entry_matches_view_filter(
    entry: &Entry,
    filter: &LogFilterState,
    latest_session_id: i64,
) -> bool {
    // Session check
    if filter.selected_session_id == -1 {
        if latest_session_id > 0 && entry.session_id != latest_session_id {
            return false;
        }
    } else if filter.selected_session_id > 0 && entry.session_id != filter.selected_session_id {
        return false;
    }

    // STT gate
    let is_stt = entry.kind.eq_ignore_ascii_case("stt") || entry.outcome == EventOutcome::Stt;
    if is_stt
        && (!filter.show_stt || !filter.platforms.stt)
        && filter.kind != LogEventKindFilter::Stt
    {
        return false;
    }

    // Platform checkboxes
    if !filter.platforms.allows_entry(entry) {
        return false;
    }

    // Kind filter
    let kind_lower = entry.kind.trim().to_ascii_lowercase();
    let kind_ok = match filter.kind {
        LogEventKindFilter::All => true,
        LogEventKindFilter::ChatOnly => {
            kind_lower.is_empty() || kind_lower == "message" || kind_lower == "chat"
        }
        LogEventKindFilter::AlertsOnly => !matches!(
            kind_lower.as_str(),
            "" | "message" | "chat" | "moderation" | "stt"
        ),
        LogEventKindFilter::Follows => kind_lower == "follow",
        LogEventKindFilter::Subscriptions => matches!(
            kind_lower.as_str(),
            "sub"
                | "resub"
                | "gift_sub"
                | "gift_redemption"
                | "sub_upgrade"
                | "membership"
                | "gift_membership"
        ),
        LogEventKindFilter::CheersGifts => matches!(
            kind_lower.as_str(),
            "cheer"
                | "bits_badge_tier"
                | "gift"
                | "superchat"
                | "supersticker"
                | "super_chat"
                | "super_sticker"
                | "charity_donation"
        ),
        LogEventKindFilter::Raids => kind_lower == "raid" || kind_lower == "outgoing_raid",
        LogEventKindFilter::Redemptions => kind_lower == "redemption",
        LogEventKindFilter::Moderation => kind_lower == "moderation",
        LogEventKindFilter::Stt => is_stt,
    };
    if !kind_ok {
        return false;
    }

    // Hide bots toggle
    if filter.hide_bots
        && (entry.outcome == EventOutcome::DroppedBot
            || entry
                .roles
                .iter()
                .any(|r| r.trim().eq_ignore_ascii_case("bot")))
    {
        return false;
    }

    // Outcome filter
    if !filter.outcome.matches(entry) {
        return false;
    }

    // User filter
    let uq = filter.user_query.trim().to_ascii_lowercase();
    if !uq.is_empty()
        && !entry.user_name.to_ascii_lowercase().contains(&uq)
        && !entry.display_name.to_ascii_lowercase().contains(&uq)
        && !entry.user_id.to_ascii_lowercase().contains(&uq)
    {
        return false;
    }

    // Full-text / FTS5-equivalent search query
    let sq = filter.search_query.trim().to_ascii_lowercase();
    if !sq.is_empty() {
        let hit = entry.raw_text.to_ascii_lowercase().contains(&sq)
            || entry.translated_text.to_ascii_lowercase().contains(&sq)
            || entry.spoken_text.to_ascii_lowercase().contains(&sq)
            || entry.user_name.to_ascii_lowercase().contains(&sq)
            || entry.display_name.to_ascii_lowercase().contains(&sq)
            || entry.item_name.to_ascii_lowercase().contains(&sq)
            || entry.reward_title.to_ascii_lowercase().contains(&sq)
            || entry.outcome_detail.to_ascii_lowercase().contains(&sq)
            || entry.platform.to_ascii_lowercase().contains(&sq);
        if !hit {
            return false;
        }
    }

    true
}

/// Computes aggregated event/monetization summary and per-outcome/platform counts.
#[derive(Debug, Clone, Default)]
pub struct LogStatsSnapshot {
    pub total: usize,
    pub spoken: usize,
    pub skipped: usize,
    pub blocked: usize,
    pub held: usize,
    pub errors: usize,
    pub stt: usize,
    pub by_platform: BTreeMap<String, usize>,
    pub summary: QuerySummary,
}

impl LogStatsSnapshot {
    pub fn from_entries<'a>(entries: impl IntoIterator<Item = &'a Entry>) -> Self {
        let mut snap = Self::default();
        for e in entries {
            snap.total += 1;
            snap.summary.add_entry(e);
            if e.kind.eq_ignore_ascii_case("stt") || e.outcome == EventOutcome::Stt {
                snap.stt += 1;
            }
            let plat = if e.platform.trim().is_empty() {
                "local".to_string()
            } else {
                e.platform.trim().to_ascii_lowercase()
            };
            *snap.by_platform.entry(plat).or_insert(0) += 1;
            match &e.outcome {
                EventOutcome::Spoken => snap.spoken += 1,
                EventOutcome::Skipped
                | EventOutcome::DroppedStale
                | EventOutcome::DroppedPanic
                | EventOutcome::TtsDisabled => snap.skipped += 1,
                EventOutcome::DroppedBot
                | EventOutcome::DroppedBotCommand
                | EventOutcome::DroppedReadRules
                | EventOutcome::DroppedDisabled
                | EventOutcome::DroppedThreshold
                | EventOutcome::DroppedSanitized
                | EventOutcome::DroppedModeration => snap.blocked += 1,
                EventOutcome::HeldForReview => snap.held += 1,
                EventOutcome::ErrorTts => snap.errors += 1,
                _ => {
                    if e.spoken {
                        snap.spoken += 1;
                    }
                }
            }
        }
        snap
    }
}
