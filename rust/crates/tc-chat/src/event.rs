//! Unified stream event model, emote spans, CTCP `/me` helpers, and moderation events.
//!
//! Ported from Go `pkg/chat/event.go`.

use std::fmt;
use std::str::FromStr;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

const TWITCH_EMOTE_CDN_PREFIX: &str = "https://static-cdn.jtvnw.net/emoticons/v2/";

/// Normalized classification of an inbound stream event.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum EventKind {
    #[default]
    Message,
    Follow,
    Sub,
    Resub,
    GiftSub,
    GiftRedemption,
    SubUpgrade,
    Cheer,
    BitsBadgeTier,
    Raid,
    OutgoingRaid,
    Redemption,
    WatchStreak,
    SuperChat,
    SuperSticker,
    Gift,
    CharityDonation,
    Announcement,
    Share,
    Like,
}

impl EventKind {
    /// Returns the canonical snake_case string name for this event kind.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Message => "message",
            Self::Follow => "follow",
            Self::Sub => "sub",
            Self::Resub => "resub",
            Self::GiftSub => "gift_sub",
            Self::GiftRedemption => "gift_redemption",
            Self::SubUpgrade => "sub_upgrade",
            Self::Cheer => "cheer",
            Self::BitsBadgeTier => "bits_badge_tier",
            Self::Raid => "raid",
            Self::OutgoingRaid => "outgoing_raid",
            Self::Redemption => "redemption",
            Self::WatchStreak => "watch_streak",
            Self::SuperChat => "super_chat",
            Self::SuperSticker => "super_sticker",
            Self::Gift => "gift",
            Self::CharityDonation => "charity_donation",
            Self::Announcement => "announcement",
            Self::Share => "share",
            Self::Like => "like",
        }
    }
}

impl fmt::Display for EventKind {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

impl FromStr for EventKind {
    type Err = String;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        match s.trim().to_ascii_lowercase().as_str() {
            "message" => Ok(Self::Message),
            "follow" => Ok(Self::Follow),
            "sub" => Ok(Self::Sub),
            "resub" => Ok(Self::Resub),
            "gift_sub" => Ok(Self::GiftSub),
            "gift_redemption" => Ok(Self::GiftRedemption),
            "sub_upgrade" => Ok(Self::SubUpgrade),
            "cheer" => Ok(Self::Cheer),
            "bits_badge_tier" => Ok(Self::BitsBadgeTier),
            "raid" => Ok(Self::Raid),
            "outgoing_raid" => Ok(Self::OutgoingRaid),
            "redemption" => Ok(Self::Redemption),
            "watch_streak" => Ok(Self::WatchStreak),
            "super_chat" => Ok(Self::SuperChat),
            "super_sticker" => Ok(Self::SuperSticker),
            "gift" => Ok(Self::Gift),
            "charity_donation" => Ok(Self::CharityDonation),
            "announcement" => Ok(Self::Announcement),
            "share" => Ok(Self::Share),
            "like" => Ok(Self::Like),
            other => Err(format!("unknown event kind: {other:?}")),
        }
    }
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

fn is_zero_f64(v: &f64) -> bool {
    *v == 0.0
}

fn is_false(v: &bool) -> bool {
    !*v
}

/// Defines the location and metadata of an emote in a message text.
/// `start` and `end` represent Unicode scalar (rune) indices (`start` inclusive, `end` exclusive).
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct EmoteSpan {
    pub start: usize,
    pub end: usize,
    pub id: String,
    pub name: String,
    #[serde(skip)]
    pub owner_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub bits: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub color: String,
}

/// Upgrades legacy Twitch `/static/` emote CDN URLs to `/default/` so animated emotes
/// return GIFs while static emotes continue returning PNGs.
pub fn normalize_twitch_emote_url(raw_url: &str) -> String {
    let trimmed = raw_url.trim();
    let Some(rest) = trimmed.strip_prefix(TWITCH_EMOTE_CDN_PREFIX) else {
        return trimmed.to_string();
    };
    if let Some(idx) = rest.find("/static/") {
        if idx > 0 {
            return format!(
                "{TWITCH_EMOTE_CDN_PREFIX}{}/default/{}",
                &rest[..idx],
                &rest[idx + "/static/".len()..]
            );
        }
    }
    trimmed.to_string()
}

impl EmoteSpan {
    /// Returns the direct image URL for this emote on the given platform, falling back to
    /// deterministic platform CDN URLs when `url` is not explicitly set.
    pub fn image_url(&self, platform: &str) -> String {
        if !self.url.is_empty() {
            return normalize_twitch_emote_url(&self.url);
        }
        if self.id.is_empty() {
            return String::new();
        }
        match platform {
            "twitch" => format!("{TWITCH_EMOTE_CDN_PREFIX}{}/default/dark/1.0", self.id),
            "kick" => format!("https://files.kick.com/emotes/{}/fullsize", self.id),
            _ => String::new(),
        }
    }
}

/// Unified stream chat or notification event across all platforms.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct Event {
    pub id: String,
    pub platform: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub channel: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub stream_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub stream_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub stream_orientation: String,
    pub kind: EventKind,
    pub timestamp: DateTime<Utc>,
    pub user_id: String,
    pub user_name: String,
    pub display_name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub avatar_url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub user_color: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub roles: Vec<String>,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub fan_club_level: i32,
    pub is_bot_signal: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub is_action: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub is_reply: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reply_to_user: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reply_to_text: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub mentions: Vec<String>,
    pub text: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub emote_spans: Vec<EmoteSpan>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub translated_text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub source_lang: String,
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
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub months: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub count: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reward_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reward_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub voice_override: String,
    #[serde(skip_serializing_if = "is_zero_f32")]
    pub pitch_override: f32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub raw: Option<serde_json::Value>,
}

impl Default for Event {
    fn default() -> Self {
        Self {
            id: String::new(),
            platform: String::new(),
            channel: String::new(),
            stream_id: String::new(),
            stream_title: String::new(),
            stream_orientation: String::new(),
            kind: EventKind::Message,
            timestamp: DateTime::<Utc>::UNIX_EPOCH,
            user_id: String::new(),
            user_name: String::new(),
            display_name: String::new(),
            avatar_url: String::new(),
            user_color: String::new(),
            roles: Vec::new(),
            fan_club_level: 0,
            is_bot_signal: false,
            is_action: false,
            is_reply: false,
            reply_to_user: String::new(),
            reply_to_text: String::new(),
            mentions: Vec::new(),
            text: String::new(),
            emote_spans: Vec::new(),
            translated_text: String::new(),
            source_lang: String::new(),
            amount: 0.0,
            unit_amount: 0.0,
            currency: String::new(),
            item_name: String::new(),
            sub_tier: String::new(),
            recipient: String::new(),
            months: 0,
            count: 0,
            reward_id: String::new(),
            reward_title: String::new(),
            voice_override: String::new(),
            pitch_override: 0.0,
            raw: None,
        }
    }
}

impl Event {
    /// Reports whether this event is a high-priority stream event or paid message.
    /// Paid and stream notification events are never dropped for queue staleness (D30).
    pub fn is_paid_or_event(&self) -> bool {
        if self.kind == EventKind::Like {
            return false;
        }
        if self.kind != EventKind::Message {
            return true;
        }
        self.amount > 0.0
    }
}

fn is_zero_f32(v: &f32) -> bool {
    *v == 0.0
}

/// Detects and strips IRC/Twitch CTCP `/me` framing (`"\x01ACTION <text>\x01"`).
/// When detected, returns `(body, true, prefix_rune_count)` so callers can shift
/// rune-indexed `EmoteSpan`s accordingly.
pub fn strip_ctcp_action(text: &str) -> (&str, bool, usize) {
    const PREFIX: &str = "\x01ACTION ";
    let Some(rest) = text.strip_prefix(PREFIX) else {
        return (text, false, 0);
    };
    let body = rest.strip_suffix('\x01').unwrap_or(rest);
    (body, true, PREFIX.chars().count())
}

/// Shifts rune-indexed emote spans by `delta` (e.g. `-prefix_runes` after stripping a
/// leading prefix) and drops any spans that fall outside `[0, max_runes]`.
pub fn shift_emote_spans(
    spans: &[EmoteSpan],
    delta: isize,
    max_runes: Option<usize>,
) -> Vec<EmoteSpan> {
    if spans.is_empty() || delta == 0 {
        return spans.to_vec();
    }
    let mut out = Vec::with_capacity(spans.len());
    for sp in spans {
        let start = sp.start as i64 + delta as i64;
        let end = sp.end as i64 + delta as i64;
        if start < 0 || end <= start {
            continue;
        }
        if let Some(max) = max_runes {
            if end > max as i64 {
                continue;
            }
        }
        let mut shifted = sp.clone();
        shifted.start = start as usize;
        shifted.end = end as usize;
        out.push(shifted);
    }
    out
}

/// Type of moderation event detected.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ModerationAction {
    DeleteMessage,
    BanUser,
    ClearChat,
}

impl ModerationAction {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::DeleteMessage => "delete_message",
            Self::BanUser => "ban_user",
            Self::ClearChat => "clear_chat",
        }
    }
}

impl fmt::Display for ModerationAction {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

/// Moderation sync action from Twitch, YouTube, etc.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ModerationEvent {
    pub platform: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub channel: String,
    pub action: ModerationAction,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub target_message_id: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub target_user_id: String,
    pub timestamp: DateTime<Utc>,
}

/// Validates a 6-digit hex color (with or without leading `#`) and returns canonical
/// lowercase `"#rrggbb"`, or `""` if invalid.
pub fn normalize_hex_color(raw: &str) -> String {
    let s = raw.trim();
    let s = s.strip_prefix('#').unwrap_or(s);
    if s.len() != 6 || !s.bytes().all(|b| b.is_ascii_hexdigit()) {
        return String::new();
    }
    let mut out = String::with_capacity(7);
    out.push('#');
    for b in s.bytes() {
        out.push((b.to_ascii_lowercase()) as char);
    }
    out
}
