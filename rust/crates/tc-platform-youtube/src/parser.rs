//! YouTube HTML bootstrap token extraction, `/streams` tab discovery,
//! watch-page orientation detection, InnerTube `get_live_chat` parser,
//! and YouTube Data API v3 `liveChat/messages` parser.
//!
//! Ported from Go `pkg/platform/youtube/parser.go`.

use std::collections::{HashMap, HashSet};
use std::time::Duration;

use chrono::{DateTime, Utc};
use once_cell::sync::Lazy;
use regex::Regex;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tc_chat::{extract_mentions, EmoteSpan, Event, EventKind, ModerationAction, ModerationEvent};

use crate::error::YouTubeError;

static RE_INNERTUBE_KEY: Lazy<Regex> =
    Lazy::new(|| Regex::new(r#""INNERTUBE_API_KEY"\s*:\s*"([^"]+)""#).unwrap());
static RE_CONTINUATION: Lazy<Regex> = Lazy::new(|| {
    Regex::new(
        r#""liveChatRenderer"\s*:\s*\{.*?"continuations"\s*:\s*\[\s*\{\s*"(?:timedContinuationData|invalidationContinuationData|reloadContinuationData)"\s*:\s*\{[^}]*?"continuation"\s*:\s*"([^"]+)""#,
    )
    .unwrap()
});
static RE_RELOAD_CONT: Lazy<Regex> =
    Lazy::new(|| Regex::new(r#""continuation"\s*:\s*"(0ofMyA[^"]+)""#).unwrap());
static RE_AMOUNT_NUMBERS: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"([0-9]+(?:[.,][0-9]+)?)").unwrap());
static RE_MONTHS_COUNT: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"([0-9]+)\s*(?:month|months|mo\b)").unwrap());
static RE_GIFTS_COUNT: Lazy<Regex> = Lazy::new(|| Regex::new(r"([0-9]+)").unwrap());
static RE_GIFT_SENT_FOR_JEWELS: Lazy<Regex> = Lazy::new(|| {
    Regex::new(r"(?i)^sent\s+(?:a\s+gift:?\s*)?(.+?)\s+for\s+([0-9,]+)\s+jewels?$").unwrap()
});
static RE_GIFT_SENT_SIMPLE: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"(?i)^sent\s+(?:a\s+gift:?\s*|a\s+)?(.+)$").unwrap());
static RE_GIFT_A11Y: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"(?i)^(?:@?([^\s]+)\s+)?sent\s+a\s+gift,\s*(.+)$").unwrap());
static RE_LIVE_VIDEO_ID: Lazy<Regex> =
    Lazy::new(|| Regex::new(r#""videoId"\s*:\s*"([A-Za-z0-9_-]{6,20})""#).unwrap());
static RE_LIVE_STYLE_MARKER: Lazy<Regex> = Lazy::new(|| {
    Regex::new(r#""(?:style|iconType)"\s*:\s*"(?:LIVE|BADGE_STYLE_TYPE_LIVE_NOW)""#).unwrap()
});

/// Fallback Jewel valuations for standard YouTube Gifts when InnerTube's
/// `giftMessageViewModel` omits the explicit `"for N Jewels"` suffix.
static KNOWN_YOUTUBE_GIFT_JEWELS: Lazy<HashMap<&'static str, f64>> = Lazy::new(|| {
    HashMap::from([
        ("100", 2.0),
        ("heart", 2.0),
        ("party popper", 2.0),
        ("thumbs up", 2.0),
        ("smile", 2.0),
        ("clap", 2.0),
        ("fire", 2.0),
        ("star", 5.0),
        ("rose", 5.0),
        ("donut", 10.0),
        ("doughnut", 10.0),
        ("gold coin", 10.0),
        ("coffee", 10.0),
        ("stay hydrated", 10.0),
        ("ramen", 20.0),
        ("boba", 20.0),
        ("pizza", 20.0),
        ("trophy", 50.0),
        ("crown", 100.0),
        ("diamond", 100.0),
        ("rocket", 200.0),
    ])
});

/// Indicates whether a YouTube Live broadcast is horizontal or vertical.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum StreamOrientation {
    #[default]
    #[serde(rename = "")]
    Unknown,
    Horizontal,
    Vertical,
}

impl StreamOrientation {
    /// Returns the canonical string form (`""`, `"horizontal"`, or `"vertical"`).
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Unknown => "",
            Self::Horizontal => "horizontal",
            Self::Vertical => "vertical",
        }
    }
}

/// Describes an active YouTube Live broadcast connected by [`crate::Connector`].
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct StreamInfo {
    pub video_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub live_chat_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub title: String,
    #[serde(default, skip_serializing_if = "is_orientation_unknown")]
    pub orientation: StreamOrientation,
}

fn is_orientation_unknown(o: &StreamOrientation) -> bool {
    *o == StreamOrientation::Unknown
}

/// Parsed batch returned by [`parse_live_chat_response`] and [`parse_data_api_live_chat_response`].
#[derive(Debug, Clone)]
pub struct ParsedChatBatch {
    pub events: Vec<Event>,
    pub mod_events: Vec<ModerationEvent>,
    pub next_continuation: String,
    pub poll_delay: Duration,
}

/// Converts a YouTube channel name/handle, channel ID (`UC...`), or full URL into a canonical
/// live page URL and a clean display label.
pub fn normalize_target(input: &str) -> (String, String) {
    let s = input.trim();
    if s.is_empty() {
        return (String::new(), String::new());
    }

    let lower = s.to_ascii_lowercase();
    if lower.starts_with("http://") || lower.starts_with("https://") {
        if lower.contains("watch?v=")
            || lower.contains("/live/")
            || lower.contains("youtu.be/")
            || lower.contains("/shorts/")
        {
            return (s.to_string(), s.to_string());
        }
        let trimmed = s.trim_end_matches('/');
        if !trimmed.to_ascii_lowercase().ends_with("/live") {
            return (format!("{trimmed}/live"), s.to_string());
        }
        return (trimmed.to_string(), s.to_string());
    }

    if lower.starts_with("youtube.com/")
        || lower.starts_with("www.youtube.com/")
        || lower.starts_with("youtu.be/")
    {
        return normalize_target(&format!("https://{s}"));
    }

    if s.starts_with("UC") && s.len() >= 20 && !s.contains(' ') {
        return (
            format!("https://www.youtube.com/channel/{s}/live"),
            s.to_string(),
        );
    }

    let clean = s.trim_start_matches('@');
    if clean.is_empty() {
        return (String::new(), String::new());
    }
    (
        format!("https://www.youtube.com/@{clean}/live"),
        clean.to_string(),
    )
}

/// Returns the channel's `/streams` tab URL when `input` targets a channel
/// (handle, channel ID, or channel URL), or `None` when `input` targets a specific video URL.
pub fn normalize_streams_tab_url(input: &str) -> Option<String> {
    let (live_url, _) = normalize_target(input);
    if live_url.is_empty() {
        return None;
    }
    let lower = live_url.to_ascii_lowercase();
    if lower.contains("watch?v=")
        || lower.contains("/live/")
        || lower.contains("youtu.be/")
        || lower.contains("/shorts/")
    {
        return None;
    }
    if lower.ends_with("/live") {
        return Some(format!("{}/streams", &live_url[..live_url.len() - 5]));
    }
    Some(format!("{}/streams", live_url.trim_end_matches('/')))
}

/// Locates the first `{` in `s` and returns the brace-balanced JSON object slice
/// along with the remainder of `s` after the closing `}`.
fn extract_balanced_json_object(s: &str) -> Option<(&str, &str)> {
    let brace_idx = s.find('{')?;
    let bytes = s.as_bytes();
    let mut depth = 0usize;
    let mut in_string = false;
    let mut escape = false;

    for (i, &b) in bytes.iter().enumerate().skip(brace_idx) {
        if escape {
            escape = false;
            continue;
        }
        if b == b'\\' {
            escape = true;
            continue;
        }
        if b == b'"' {
            in_string = !in_string;
            continue;
        }
        if in_string {
            continue;
        }
        match b {
            b'{' => depth += 1,
            b'}' => {
                depth = depth.saturating_sub(1);
                if depth == 0 {
                    return Some((&s[brace_idx..=i], &s[i + 1..]));
                }
            }
            _ => {}
        }
    }
    None
}

/// Parses the `videoDetails` JSON object from YouTube HTML if present,
/// returning `Some(is_live)` when found.
pub fn extract_video_details(html: &str) -> Option<bool> {
    extract_watch_page_metadata(html).map(|(_, is_live)| is_live)
}

/// Parses the `videoDetails` JSON object from YouTube HTML if present,
/// returning `Some((video_id, is_live))` when found.
pub fn extract_video_id_and_details(html: &str) -> Option<(String, bool)> {
    extract_watch_page_metadata(html).map(|(info, is_live)| (info.video_id, is_live))
}

#[derive(Deserialize)]
struct VideoDetailsJson {
    #[serde(rename = "videoId", default)]
    video_id: String,
    #[serde(default)]
    title: String,
    #[serde(rename = "isLive", default)]
    is_live: bool,
}

/// Parses `videoDetails`, `streamingData`, and `playerMicroformatRenderer` from YouTube watch
/// page HTML to return `(StreamInfo, is_live)`.
pub fn extract_watch_page_metadata(html: &str) -> Option<(StreamInfo, bool)> {
    let mut search = html;
    let mut found_info = None;
    let mut is_live = false;

    while let Some(idx) = search.find(r#""videoDetails""#) {
        let rest = &search[idx + r#""videoDetails""#.len()..];
        let (obj, after) = extract_balanced_json_object(rest)?;
        if let Ok(details) = serde_json::from_str::<VideoDetailsJson>(obj) {
            found_info = Some(StreamInfo {
                video_id: details.video_id.trim().to_string(),
                live_chat_id: String::new(),
                title: details.title.trim().to_string(),
                orientation: extract_watch_page_orientation(html),
            });
            is_live = details.is_live;
            break;
        }
        search = after;
    }

    found_info.map(|info| (info, is_live))
}

fn orientation_from_dimensions(width: i64, height: i64) -> StreamOrientation {
    if width <= 0 || height <= 0 {
        return StreamOrientation::Unknown;
    }
    if height > width {
        StreamOrientation::Vertical
    } else {
        StreamOrientation::Horizontal
    }
}

#[derive(Deserialize)]
struct FormatDims {
    #[serde(default)]
    width: i64,
    #[serde(default)]
    height: i64,
}

#[derive(Deserialize)]
struct StreamingDataJson {
    #[serde(default)]
    formats: Vec<FormatDims>,
    #[serde(rename = "adaptiveFormats", default)]
    adaptive_formats: Vec<FormatDims>,
}

#[derive(Deserialize)]
struct MicroformatJson {
    embed: Option<FormatDims>,
}

fn extract_watch_page_orientation(html: &str) -> StreamOrientation {
    if let Some((_, after)) = html.split_once(r#""streamingData""#) {
        if let Some((obj, _)) = extract_balanced_json_object(after) {
            if let Ok(sd) = serde_json::from_str::<StreamingDataJson>(obj) {
                for f in &sd.adaptive_formats {
                    let o = orientation_from_dimensions(f.width, f.height);
                    if o != StreamOrientation::Unknown {
                        return o;
                    }
                }
                for f in &sd.formats {
                    let o = orientation_from_dimensions(f.width, f.height);
                    if o != StreamOrientation::Unknown {
                        return o;
                    }
                }
            }
        }
    }

    if let Some((_, after)) = html.split_once(r#""playerMicroformatRenderer""#) {
        if let Some((obj, _)) = extract_balanced_json_object(after) {
            if let Ok(mf) = serde_json::from_str::<MicroformatJson>(obj) {
                if let Some(embed) = mf.embed {
                    let o = orientation_from_dimensions(embed.width, embed.height);
                    if o != StreamOrientation::Unknown {
                        return o;
                    }
                }
            }
        }
    }

    StreamOrientation::Unknown
}

/// Scans a YouTube channel `/streams` tab HTML page (`ytInitialData`) and returns all distinct
/// video IDs currently marked as actively live (both horizontal and vertical).
pub fn extract_active_live_video_ids(html: &str) -> Vec<String> {
    const RENDERER_KEYS: [&str; 4] = [
        r#""videoRenderer""#,
        r#""gridVideoRenderer""#,
        r#""reelItemRenderer""#,
        r#""shortsLockupViewModel""#,
    ];

    let mut seen = HashSet::new();
    let mut ids = Vec::new();

    for key in RENDERER_KEYS {
        let mut search = html;
        while let Some(idx) = search.find(key) {
            let rest = &search[idx + key.len()..];
            let Some((obj, after)) = extract_balanced_json_object(rest) else {
                break;
            };
            search = after;

            if obj.contains(r#""upcomingEventData""#) {
                continue;
            }
            if !RE_LIVE_STYLE_MARKER.is_match(obj) {
                continue;
            }
            if let Some(caps) = RE_LIVE_VIDEO_ID.captures(obj) {
                let vid = caps[1].trim();
                if !vid.is_empty() && seen.insert(vid.to_string()) {
                    ids.push(vid.to_string());
                }
            }
        }
    }

    ids
}

/// Extracts the `INNERTUBE_API_KEY` and initial `liveChat` continuation token from YouTube HTML.
/// Returns `Some((api_key, continuation))` only when `videoDetails.isLive == true`.
pub fn extract_bootstrap_tokens(html: &str) -> Option<(String, String)> {
    let is_live = extract_video_details(html)?;
    if !is_live {
        return None;
    }

    let api_key = RE_INNERTUBE_KEY
        .captures(html)
        .map(|c| c[1].to_string())
        .unwrap_or_default();
    let continuation = RE_CONTINUATION
        .captures(html)
        .or_else(|| RE_RELOAD_CONT.captures(html))
        .map(|c| c[1].to_string())
        .unwrap_or_default();

    if !api_key.is_empty() && !continuation.is_empty() {
        Some((api_key, continuation))
    } else {
        None
    }
}

// InnerTube request & response models

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct GetLiveChatRequest {
    pub context: InnerTubeContext,
    pub continuation: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct InnerTubeContext {
    pub client: InnerTubeClient,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct InnerTubeClient {
    #[serde(rename = "clientName")]
    pub client_name: String,
    #[serde(rename = "clientVersion")]
    pub client_version: String,
    pub hl: String,
    pub gl: String,
}

#[derive(Deserialize)]
struct GetLiveChatResponse {
    #[serde(rename = "continuationContents")]
    continuation_contents: Option<ContinuationContents>,
}

#[derive(Deserialize)]
struct ContinuationContents {
    #[serde(rename = "liveChatContinuation")]
    live_chat_continuation: Option<LiveChatContinuation>,
}

#[derive(Deserialize)]
struct LiveChatContinuation {
    #[serde(default)]
    continuations: Vec<ContinuationEntry>,
    #[serde(default)]
    actions: Vec<Value>,
}

#[derive(Deserialize)]
struct ContinuationEntry {
    #[serde(rename = "timedContinuationData")]
    timed: Option<TimedContData>,
    #[serde(rename = "invalidationContinuationData")]
    invalidation: Option<TimedContData>,
    #[serde(rename = "reloadContinuationData")]
    reload: Option<ReloadContData>,
}

#[derive(Deserialize)]
struct TimedContData {
    #[serde(default)]
    continuation: String,
    #[serde(rename = "timeoutMs", default)]
    timeout_ms: i64,
}

#[derive(Deserialize)]
struct ReloadContData {
    #[serde(default)]
    continuation: String,
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct TextRuns {
    #[serde(rename = "simpleText", default)]
    pub simple_text: String,
    #[serde(default)]
    pub runs: Vec<TextRun>,
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct TextRun {
    #[serde(default)]
    pub text: String,
    pub emoji: Option<TextRunEmoji>,
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct TextRunEmoji {
    #[serde(rename = "emojiId", default)]
    pub emoji_id: String,
    #[serde(default)]
    pub shortcuts: Vec<String>,
    #[serde(rename = "isCustomEmoji", default)]
    #[allow(dead_code)]
    pub is_custom_emoji: bool,
    pub image: Option<TextRunEmojiImage>,
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct TextRunEmojiImage {
    #[serde(default)]
    pub thumbnails: Vec<TextRunThumbnail>,
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct TextRunThumbnail {
    #[serde(default)]
    pub url: String,
}

#[derive(Deserialize)]
struct AuthorBadge {
    #[serde(rename = "liveChatAuthorBadgeRenderer")]
    renderer: Option<AuthorBadgeRenderer>,
}

#[derive(Deserialize)]
struct AuthorBadgeRenderer {
    #[serde(rename = "customThumbnail")]
    custom_thumbnail: Option<Value>,
    icon: Option<AuthorBadgeIcon>,
    #[serde(default)]
    tooltip: String,
}

#[derive(Deserialize)]
struct AuthorBadgeIcon {
    #[serde(rename = "iconType", default)]
    icon_type: String,
}

#[derive(Deserialize)]
struct YtThumbnailList {
    #[serde(default)]
    thumbnails: Vec<TextRunThumbnail>,
}

fn best_thumbnail_url(tl: Option<&YtThumbnailList>) -> String {
    let Some(tl) = tl else {
        return String::new();
    };
    for v in tl.thumbnails.iter().rev() {
        let u = v.url.trim();
        if !u.is_empty() {
            if u.starts_with("//") {
                return format!("https:{u}");
            }
            return u.to_string();
        }
    }
    String::new()
}

#[derive(Deserialize)]
struct ChatAction {
    #[serde(rename = "addChatItemAction")]
    add_chat_item_action: Option<AddChatItemAction>,
    #[serde(rename = "addBannerToLiveChatCommand")]
    add_banner_to_live_chat_command: Option<AddBannerToLiveChatCommand>,
    #[serde(rename = "markChatItemAsDeletedAction")]
    mark_chat_item_as_deleted_action: Option<MarkChatItemAsDeletedAction>,
    #[serde(rename = "markChatItemsByAuthorAsDeletedAction")]
    mark_chat_items_by_author_as_deleted_action: Option<MarkChatItemsByAuthorAsDeletedAction>,
}

#[derive(Deserialize)]
struct AddChatItemAction {
    #[serde(default)]
    item: ChatItem,
}

#[derive(Default, Deserialize)]
struct ChatItem {
    #[serde(rename = "liveChatTextMessageRenderer")]
    text_message: Option<TextMessageRenderer>,
    #[serde(rename = "liveChatPaidMessageRenderer")]
    paid_message: Option<PaidMessageRenderer>,
    #[serde(rename = "liveChatPaidStickerRenderer")]
    paid_sticker: Option<PaidStickerRenderer>,
    #[serde(rename = "liveChatMembershipItemRenderer")]
    membership_item: Option<MembershipItemRenderer>,
    #[serde(rename = "liveChatSponsorshipsGiftPurchaseAnnouncementRenderer")]
    gift_purchase: Option<GiftPurchaseRenderer>,
    #[serde(rename = "liveChatSponsorshipsGiftRedemptionAnnouncementRenderer")]
    gift_redemption: Option<GiftRedemptionRenderer>,
    #[serde(rename = "liveChatDonationAnnouncementRenderer")]
    donation: Option<DonationRenderer>,
    #[serde(rename = "liveChatViewerEngagementMessageRenderer")]
    engagement_message: Option<EngagementMessageRenderer>,
    #[serde(rename = "liveChatBannerRedirectRenderer")]
    banner_redirect: Option<BannerRedirectRenderer>,
    #[serde(rename = "giftMessageViewModel")]
    gift_message_view_model: Option<GiftMessageViewModel>,
}

#[derive(Deserialize)]
struct AddBannerToLiveChatCommand {
    #[serde(rename = "bannerRenderer", default)]
    banner_renderer: BannerRendererOuter,
}

#[derive(Default, Deserialize)]
struct BannerRendererOuter {
    #[serde(rename = "liveChatBannerRenderer")]
    live_chat_banner_renderer: Option<LiveChatBannerRenderer>,
    #[serde(rename = "liveChatBannerRedirectRenderer")]
    live_chat_banner_redirect_renderer: Option<BannerRedirectRenderer>,
}

#[derive(Deserialize)]
struct LiveChatBannerRenderer {
    #[serde(default)]
    contents: LiveChatBannerContents,
}

#[derive(Default, Deserialize)]
struct LiveChatBannerContents {
    #[serde(rename = "liveChatBannerRedirectRenderer")]
    live_chat_banner_redirect_renderer: Option<BannerRedirectRenderer>,
}

#[derive(Deserialize)]
struct MarkChatItemAsDeletedAction {
    #[serde(rename = "targetItemId", default)]
    target_item_id: String,
}

#[derive(Deserialize)]
struct MarkChatItemsByAuthorAsDeletedAction {
    #[serde(rename = "externalChannelId", default)]
    external_channel_id: String,
}

#[derive(Deserialize)]
struct TextMessageRenderer {
    #[serde(default)]
    id: String,
    #[serde(rename = "timestampUsec", default)]
    timestamp_usec: String,
    #[serde(rename = "authorName", default)]
    author_name: TextRuns,
    #[serde(rename = "authorPhoto")]
    author_photo: Option<YtThumbnailList>,
    #[serde(rename = "authorExternalChannelId", default)]
    author_external_channel_id: String,
    #[serde(rename = "authorBadges", default)]
    author_badges: Vec<AuthorBadge>,
    #[serde(default)]
    message: TextRuns,
}

#[derive(Deserialize)]
struct PaidMessageRenderer {
    #[serde(default)]
    id: String,
    #[serde(rename = "timestampUsec", default)]
    timestamp_usec: String,
    #[serde(rename = "authorName", default)]
    author_name: TextRuns,
    #[serde(rename = "authorPhoto")]
    author_photo: Option<YtThumbnailList>,
    #[serde(rename = "authorExternalChannelId", default)]
    author_external_channel_id: String,
    #[serde(rename = "authorBadges", default)]
    author_badges: Vec<AuthorBadge>,
    #[serde(rename = "purchaseAmountText", default)]
    purchase_amount_text: TextRuns,
    #[serde(default)]
    message: TextRuns,
}

#[derive(Deserialize)]
struct PaidStickerRenderer {
    #[serde(default)]
    id: String,
    #[serde(rename = "timestampUsec", default)]
    timestamp_usec: String,
    #[serde(rename = "authorName", default)]
    author_name: TextRuns,
    #[serde(rename = "authorPhoto")]
    author_photo: Option<YtThumbnailList>,
    #[serde(rename = "authorExternalChannelId", default)]
    author_external_channel_id: String,
    #[serde(rename = "authorBadges", default)]
    author_badges: Vec<AuthorBadge>,
    #[serde(rename = "purchaseAmountText", default)]
    purchase_amount_text: TextRuns,
    sticker: Option<StickerObj>,
}

#[derive(Deserialize)]
struct StickerObj {
    #[serde(default)]
    thumbnails: Vec<TextRunThumbnail>,
    accessibility: Option<StickerAccessibility>,
}

#[derive(Deserialize)]
struct StickerAccessibility {
    #[serde(rename = "accessibilityData")]
    accessibility_data: Option<StickerAccessibilityData>,
}

#[derive(Deserialize)]
struct StickerAccessibilityData {
    #[serde(default)]
    label: String,
}

#[derive(Deserialize)]
struct MembershipItemRenderer {
    #[serde(default)]
    id: String,
    #[serde(rename = "timestampUsec", default)]
    timestamp_usec: String,
    #[serde(rename = "authorName", default)]
    author_name: TextRuns,
    #[serde(rename = "authorPhoto")]
    author_photo: Option<YtThumbnailList>,
    #[serde(rename = "authorExternalChannelId", default)]
    author_external_channel_id: String,
    #[serde(rename = "authorBadges", default)]
    author_badges: Vec<AuthorBadge>,
    #[serde(rename = "headerPrimaryText", default)]
    header_primary_text: TextRuns,
    #[serde(rename = "headerSubtext", default)]
    header_subtext: TextRuns,
    #[serde(default)]
    message: TextRuns,
}

#[derive(Deserialize)]
struct GiftPurchaseRenderer {
    #[serde(default)]
    id: String,
    #[serde(rename = "timestampUsec", default)]
    timestamp_usec: String,
    #[serde(rename = "authorExternalChannelId", default)]
    author_external_channel_id: String,
    header: Option<GiftPurchaseHeaderOuter>,
}

#[derive(Deserialize)]
struct GiftPurchaseHeaderOuter {
    #[serde(rename = "liveChatSponsorshipsHeaderRenderer")]
    renderer: Option<GiftPurchaseHeaderRenderer>,
}

#[derive(Deserialize)]
struct GiftPurchaseHeaderRenderer {
    #[serde(rename = "authorName", default)]
    author_name: TextRuns,
    #[serde(rename = "authorPhoto")]
    author_photo: Option<YtThumbnailList>,
    #[serde(rename = "primaryText", default)]
    primary_text: TextRuns,
    #[serde(rename = "authorBadges", default)]
    author_badges: Vec<AuthorBadge>,
}

#[derive(Deserialize)]
struct GiftRedemptionRenderer {
    #[serde(default)]
    id: String,
    #[serde(rename = "timestampUsec", default)]
    timestamp_usec: String,
    #[serde(rename = "authorName", default)]
    author_name: TextRuns,
    #[serde(rename = "authorPhoto")]
    author_photo: Option<YtThumbnailList>,
    #[serde(rename = "authorExternalChannelId", default)]
    author_external_channel_id: String,
    #[serde(rename = "authorBadges", default)]
    author_badges: Vec<AuthorBadge>,
    #[serde(default)]
    message: TextRuns,
}

#[derive(Deserialize)]
struct DonationRenderer {
    #[serde(default)]
    id: String,
    #[serde(rename = "timestampUsec", default)]
    timestamp_usec: String,
    #[serde(rename = "authorName", default)]
    author_name: TextRuns,
    #[serde(rename = "authorPhoto")]
    author_photo: Option<YtThumbnailList>,
    #[serde(rename = "authorExternalChannelId", default)]
    author_external_channel_id: String,
    #[serde(rename = "authorBadges", default)]
    author_badges: Vec<AuthorBadge>,
    #[serde(default)]
    subtext: TextRuns,
    #[serde(default)]
    message: TextRuns,
    #[serde(rename = "purchaseAmountText", default)]
    purchase_amount_text: TextRuns,
}

#[derive(Deserialize)]
struct EngagementMessageRenderer {
    #[serde(default)]
    id: String,
    #[serde(rename = "timestampUsec", default)]
    timestamp_usec: String,
    #[serde(default)]
    message: TextRuns,
}

#[derive(Deserialize)]
struct BannerRedirectRenderer {
    #[serde(default)]
    id: String,
    #[serde(rename = "bannerMessage", default)]
    banner_message: TextRuns,
    #[serde(rename = "authorName", default)]
    author_name: TextRuns,
}

#[derive(Default, Deserialize)]
struct ViewModelText {
    #[serde(default)]
    content: String,
    #[serde(rename = "simpleText", default)]
    simple_text: String,
    #[serde(default)]
    runs: Vec<TextRun>,
}

#[derive(Deserialize)]
struct ViewModelImage {
    #[serde(default)]
    sources: Vec<TextRunThumbnail>,
    #[serde(default)]
    thumbnails: Vec<TextRunThumbnail>,
}

#[derive(Deserialize)]
struct GiftMessageViewModel {
    #[serde(default)]
    id: String,
    #[serde(rename = "timestampUsec", default)]
    timestamp_usec: String,
    #[serde(rename = "authorName", default)]
    author_name: ViewModelText,
    #[serde(rename = "authorPhoto")]
    author_photo: Option<YtThumbnailList>,
    #[serde(rename = "authorAvatar")]
    author_avatar: Option<ViewModelImage>,
    #[serde(rename = "authorExternalChannelId", default)]
    author_external_channel_id: String,
    #[serde(rename = "authorBadges", default)]
    author_badges: Vec<AuthorBadge>,
    #[serde(default)]
    text: ViewModelText,
    #[serde(rename = "giftImage")]
    gift_image: Option<ViewModelImage>,
    #[serde(rename = "giftImageA11yLabel", default)]
    gift_image_a11y_label: String,
}

/// Parses a raw InnerTube `get_live_chat` JSON payload into normalized chat events,
/// moderation events, the next continuation token, and suggested poll delay.
pub fn parse_live_chat_response(data: &[u8]) -> Result<ParsedChatBatch, YouTubeError> {
    let resp: GetLiveChatResponse = serde_json::from_slice(data)?;
    let Some(lc) = resp
        .continuation_contents
        .and_then(|cc| cc.live_chat_continuation)
    else {
        return Ok(ParsedChatBatch {
            events: Vec::new(),
            mod_events: Vec::new(),
            next_continuation: String::new(),
            poll_delay: Duration::ZERO,
        });
    };

    let mut next_continuation = String::new();
    let mut poll_delay = Duration::from_secs(2);
    for c in &lc.continuations {
        if let Some(t) = &c.timed {
            if !t.continuation.is_empty() {
                next_continuation = t.continuation.clone();
                if t.timeout_ms > 0 {
                    poll_delay = Duration::from_millis(t.timeout_ms as u64);
                }
                break;
            }
        }
        if let Some(inv) = &c.invalidation {
            if !inv.continuation.is_empty() {
                next_continuation = inv.continuation.clone();
                if inv.timeout_ms > 0 {
                    poll_delay = Duration::from_millis(inv.timeout_ms as u64);
                }
                break;
            }
        }
        if let Some(rel) = &c.reload {
            if !rel.continuation.is_empty() {
                next_continuation = rel.continuation.clone();
                break;
            }
        }
    }

    // Clamp poll delay to sensible bounds (1s to 10s)
    poll_delay = poll_delay.clamp(Duration::from_secs(1), Duration::from_secs(10));

    let mut events = Vec::new();
    let mut mod_events = Vec::new();

    for raw_action in lc.actions {
        let Ok(act) = serde_json::from_value::<ChatAction>(raw_action) else {
            continue;
        };

        if let Some(del) = act.mark_chat_item_as_deleted_action {
            if !del.target_item_id.is_empty() {
                mod_events.push(ModerationEvent {
                    platform: "youtube".into(),
                    channel: String::new(),
                    action: ModerationAction::DeleteMessage,
                    target_message_id: del.target_item_id,
                    target_user_id: String::new(),
                    timestamp: Utc::now(),
                });
                continue;
            }
        }

        if let Some(ban) = act.mark_chat_items_by_author_as_deleted_action {
            if !ban.external_channel_id.is_empty() {
                mod_events.push(ModerationEvent {
                    platform: "youtube".into(),
                    channel: String::new(),
                    action: ModerationAction::BanUser,
                    target_message_id: String::new(),
                    target_user_id: ban.external_channel_id,
                    timestamp: Utc::now(),
                });
                continue;
            }
        }

        if let Some(banner_cmd) = act.add_banner_to_live_chat_command {
            let br = banner_cmd
                .banner_renderer
                .live_chat_banner_redirect_renderer
                .or_else(|| {
                    banner_cmd
                        .banner_renderer
                        .live_chat_banner_renderer
                        .and_then(|r| r.contents.live_chat_banner_redirect_renderer)
                });
            if let Some(br) = br {
                if let Some(ev) = parse_banner_redirect(&br) {
                    events.push(ev);
                }
            }
            continue;
        }

        let Some(add_item) = act.add_chat_item_action else {
            continue;
        };
        let item = add_item.item;
        let parsed = if let Some(r) = item.text_message {
            parse_text_message(&r)
        } else if let Some(r) = item.paid_message {
            Some(parse_paid_message(&r))
        } else if let Some(r) = item.paid_sticker {
            Some(parse_paid_sticker(&r))
        } else if let Some(r) = item.membership_item {
            Some(parse_membership_item(&r))
        } else if let Some(r) = item.gift_purchase {
            parse_gift_purchase(&r)
        } else if let Some(r) = item.gift_redemption {
            parse_gift_redemption(&r)
        } else if let Some(r) = item.donation {
            Some(parse_donation(&r))
        } else if let Some(r) = item.banner_redirect {
            parse_banner_redirect(&r)
        } else if let Some(r) = item.engagement_message {
            parse_engagement_redirect(&r)
        } else if let Some(r) = item.gift_message_view_model {
            parse_gift_message(&r)
        } else {
            None
        };
        if let Some(ev) = parsed {
            events.push(ev);
        }
    }

    Ok(ParsedChatBatch {
        events,
        mod_events,
        next_continuation,
        poll_delay,
    })
}

fn parse_text_message(r: &TextMessageRenderer) -> Option<Event> {
    let author = flatten_text(&r.author_name)
        .trim_start_matches('@')
        .to_string();
    let (text, emotes) = extract_text_and_emotes(&r.message);
    if text.is_empty() {
        return None;
    }
    Some(Event {
        id: r.id.clone(),
        platform: "youtube".into(),
        kind: EventKind::Message,
        timestamp: parse_usec_timestamp(&r.timestamp_usec),
        user_id: r.author_external_channel_id.clone(),
        user_name: author.clone(),
        display_name: author,
        avatar_url: best_thumbnail_url(r.author_photo.as_ref()),
        roles: extract_author_roles(&r.author_badges),
        mentions: extract_mentions(&text),
        text,
        emote_spans: emotes,
        ..Default::default()
    })
}

fn parse_paid_message(r: &PaidMessageRenderer) -> Event {
    let author = flatten_text(&r.author_name)
        .trim_start_matches('@')
        .to_string();
    let (text, emotes) = extract_text_and_emotes(&r.message);
    let amount_str = flatten_text(&r.purchase_amount_text);
    let (amount, currency) = parse_purchase_amount(&amount_str);

    Event {
        id: r.id.clone(),
        platform: "youtube".into(),
        kind: EventKind::SuperChat,
        timestamp: parse_usec_timestamp(&r.timestamp_usec),
        user_id: r.author_external_channel_id.clone(),
        user_name: author.clone(),
        display_name: author,
        avatar_url: best_thumbnail_url(r.author_photo.as_ref()),
        roles: extract_author_roles(&r.author_badges),
        text,
        emote_spans: emotes,
        count: 1,
        unit_amount: amount,
        amount,
        currency,
        ..Default::default()
    }
}

fn parse_paid_sticker(r: &PaidStickerRenderer) -> Event {
    let author = flatten_text(&r.author_name)
        .trim_start_matches('@')
        .to_string();
    let amount_str = flatten_text(&r.purchase_amount_text);
    let (amount, currency) = parse_purchase_amount(&amount_str);

    let mut sticker_label = "Super Sticker".to_string();
    let mut sticker_url = String::new();
    if let Some(sticker) = &r.sticker {
        for v in sticker.thumbnails.iter().rev() {
            let u = v.url.trim();
            if !u.is_empty() {
                sticker_url = if u.starts_with("//") {
                    format!("https:{u}")
                } else {
                    u.to_string()
                };
                break;
            }
        }
        if let Some(lbl) = sticker
            .accessibility
            .as_ref()
            .and_then(|a| a.accessibility_data.as_ref())
            .map(|d| d.label.trim())
            .filter(|s| !s.is_empty())
        {
            sticker_label = lbl.to_string();
        }
    }

    let emote_spans = if !sticker_url.is_empty() {
        vec![EmoteSpan {
            start: 0,
            end: sticker_label.chars().count(),
            id: "super_sticker".into(),
            name: sticker_label.clone(),
            url: sticker_url,
            ..Default::default()
        }]
    } else {
        Vec::new()
    };

    Event {
        id: r.id.clone(),
        platform: "youtube".into(),
        kind: EventKind::SuperSticker,
        timestamp: parse_usec_timestamp(&r.timestamp_usec),
        user_id: r.author_external_channel_id.clone(),
        user_name: author.clone(),
        display_name: author,
        avatar_url: best_thumbnail_url(r.author_photo.as_ref()),
        roles: extract_author_roles(&r.author_badges),
        item_name: sticker_label.clone(),
        reward_title: sticker_label,
        emote_spans,
        count: 1,
        unit_amount: amount,
        amount,
        currency,
        ..Default::default()
    }
}

fn parse_membership_item(r: &MembershipItemRenderer) -> Event {
    let author = flatten_text(&r.author_name)
        .trim_start_matches('@')
        .to_string();
    let primary_header = flatten_text(&r.header_primary_text);
    let sub_header = flatten_text(&r.header_subtext);
    let (msg_text, emotes) = extract_text_and_emotes(&r.message);

    let mut kind = EventKind::Sub;
    let mut months = 1i32;

    let combined_header = format!("{primary_header} {sub_header}").to_lowercase();
    if let Some(caps) = RE_MONTHS_COUNT.captures(&combined_header) {
        if let Ok(parsed) = caps[1].parse::<i32>() {
            if parsed > 0 {
                months = parsed;
                kind = EventKind::Resub;
            }
        }
    } else if !msg_text.is_empty() && !primary_header.is_empty() {
        kind = EventKind::Resub;
    }

    Event {
        id: r.id.clone(),
        platform: "youtube".into(),
        kind,
        timestamp: parse_usec_timestamp(&r.timestamp_usec),
        user_id: r.author_external_channel_id.clone(),
        user_name: author.clone(),
        display_name: author,
        avatar_url: best_thumbnail_url(r.author_photo.as_ref()),
        roles: extract_author_roles(&r.author_badges),
        text: msg_text,
        emote_spans: emotes,
        months,
        ..Default::default()
    }
}

fn parse_gift_purchase(r: &GiftPurchaseRenderer) -> Option<Event> {
    let hdr = r.header.as_ref()?.renderer.as_ref()?;
    let author = flatten_text(&hdr.author_name)
        .trim_start_matches('@')
        .to_string();
    let primary = flatten_text(&hdr.primary_text);

    let mut count = 1i32;
    if let Some(caps) = RE_GIFTS_COUNT.captures(&primary) {
        if let Ok(parsed) = caps[1].parse::<i32>() {
            if parsed > 0 {
                count = parsed;
            }
        }
    }

    Some(Event {
        id: r.id.clone(),
        platform: "youtube".into(),
        kind: EventKind::GiftSub,
        timestamp: parse_usec_timestamp(&r.timestamp_usec),
        user_id: r.author_external_channel_id.clone(),
        user_name: author.clone(),
        display_name: author,
        avatar_url: best_thumbnail_url(hdr.author_photo.as_ref()),
        roles: extract_author_roles(&hdr.author_badges),
        count,
        ..Default::default()
    })
}

fn parse_gift_redemption(r: &GiftRedemptionRenderer) -> Option<Event> {
    let author = flatten_text(&r.author_name)
        .trim_start_matches('@')
        .to_string();
    if author.is_empty() {
        return None;
    }
    let msg_text = flatten_text(&r.message);
    let lower = msg_text.to_lowercase();
    let gifter = if let Some(idx) = lower.rfind(" by ") {
        msg_text[idx + 4..]
            .trim()
            .trim_end_matches(['.', '!'])
            .trim_start_matches('@')
            .to_string()
    } else if let Some(idx) = lower.rfind(" from ") {
        msg_text[idx + 6..]
            .trim()
            .trim_end_matches(['.', '!'])
            .trim_start_matches('@')
            .to_string()
    } else {
        String::new()
    };

    Some(Event {
        id: r.id.clone(),
        platform: "youtube".into(),
        kind: EventKind::GiftRedemption,
        timestamp: parse_usec_timestamp(&r.timestamp_usec),
        user_id: r.author_external_channel_id.clone(),
        user_name: author.clone(),
        display_name: author,
        avatar_url: best_thumbnail_url(r.author_photo.as_ref()),
        roles: extract_author_roles(&r.author_badges),
        recipient: gifter,
        count: 1,
        ..Default::default()
    })
}

fn parse_donation(r: &DonationRenderer) -> Event {
    let mut author = flatten_text(&r.author_name)
        .trim_start_matches('@')
        .to_string();
    if author.is_empty() {
        author = "Donor".to_string();
    }
    let (text, emotes) = extract_text_and_emotes(&r.message);
    let mut amount_str = flatten_text(&r.purchase_amount_text);
    if amount_str.is_empty() {
        amount_str = flatten_text(&r.subtext);
    }
    let (amount, currency) = parse_purchase_amount(&amount_str);

    Event {
        id: r.id.clone(),
        platform: "youtube".into(),
        kind: EventKind::CharityDonation,
        timestamp: parse_usec_timestamp(&r.timestamp_usec),
        user_id: r.author_external_channel_id.clone(),
        user_name: author.clone(),
        display_name: author,
        avatar_url: best_thumbnail_url(r.author_photo.as_ref()),
        roles: extract_author_roles(&r.author_badges),
        text,
        emote_spans: emotes,
        count: 1,
        unit_amount: amount,
        amount,
        currency,
        ..Default::default()
    }
}

fn parse_banner_redirect(r: &BannerRedirectRenderer) -> Option<Event> {
    let mut author = flatten_text(&r.author_name)
        .trim_start_matches('@')
        .to_string();
    let banner_msg = flatten_text(&r.banner_message);
    if author.is_empty() {
        if let Some(first) = r.banner_message.runs.first() {
            author = first.text.trim().trim_start_matches('@').to_string();
        }
    }
    if author.is_empty() {
        return None;
    }
    let now = Utc::now();
    let id = {
        let trimmed = r.id.trim();
        if trimmed.is_empty() {
            format!(
                "yt-raid-{}-{}",
                author.to_lowercase(),
                now.timestamp_nanos_opt().unwrap_or_default()
            )
        } else {
            trimmed.to_string()
        }
    };
    Some(Event {
        id,
        platform: "youtube".into(),
        kind: EventKind::Raid,
        timestamp: now,
        user_id: author.clone(),
        user_name: author.clone(),
        display_name: author,
        text: banner_msg,
        count: 1,
        ..Default::default()
    })
}

fn parse_engagement_redirect(r: &EngagementMessageRenderer) -> Option<Event> {
    let msg_text = flatten_text(&r.message);
    let lower = msg_text.to_lowercase();
    if !lower.contains("redirect") && !lower.contains("raided") {
        return None;
    }
    let mut author = r
        .message
        .runs
        .first()
        .map(|run| run.text.trim().trim_start_matches('@').to_string())
        .unwrap_or_default();
    if author.is_empty() {
        author = "Channel".to_string();
    }
    Some(Event {
        id: r.id.clone(),
        platform: "youtube".into(),
        kind: EventKind::Raid,
        timestamp: parse_usec_timestamp(&r.timestamp_usec),
        user_id: author.clone(),
        user_name: author.clone(),
        display_name: author,
        text: msg_text,
        count: 1,
        ..Default::default()
    })
}

fn best_view_model_image_url(img: Option<&ViewModelImage>) -> String {
    let Some(img) = img else {
        return String::new();
    };
    let mut url = String::new();
    for v in img.sources.iter().rev() {
        let u = v.url.trim();
        if !u.is_empty() {
            url = u.to_string();
            break;
        }
    }
    if url.is_empty() {
        for v in img.thumbnails.iter().rev() {
            let u = v.url.trim();
            if !u.is_empty() {
                url = u.to_string();
                break;
            }
        }
    }
    if url.starts_with("//") {
        format!("https:{url}")
    } else {
        url
    }
}

fn parse_gift_message(r: &GiftMessageViewModel) -> Option<Event> {
    let mut author = flatten_view_model_text(&r.author_name)
        .trim_start_matches('@')
        .trim()
        .to_string();
    let raw_text = flatten_view_model_text(&r.text);

    let mut gift_name = String::new();
    let mut jewels = 0.0f64;

    if let Some(caps) = RE_GIFT_SENT_FOR_JEWELS.captures(&raw_text) {
        gift_name = caps[1].trim().to_string();
        let num_str = caps[2].replace(',', "");
        if let Ok(parsed) = num_str.parse::<f64>() {
            if parsed > 0.0 {
                jewels = parsed;
            }
        }
    } else if let Some(caps) = RE_GIFT_SENT_SIMPLE.captures(&raw_text) {
        gift_name = caps[1].trim().to_string();
    }

    if author.is_empty() || gift_name.is_empty() {
        if let Some(caps) = RE_GIFT_A11Y.captures(r.gift_image_a11y_label.trim()) {
            if author.is_empty() {
                if let Some(m) = caps.get(1) {
                    author = m.as_str().trim_start_matches('@').trim().to_string();
                }
            }
            if gift_name.is_empty() {
                if let Some(m) = caps.get(2) {
                    gift_name = m.as_str().trim().to_string();
                }
            }
        }
    }

    if author.is_empty() {
        return None;
    }
    if gift_name.is_empty() {
        gift_name = "Gift".to_string();
    }

    if jewels <= 0.0 {
        if let Some(&known) = KNOWN_YOUTUBE_GIFT_JEWELS.get(gift_name.to_lowercase().as_str()) {
            jewels = known;
        }
    }

    let gift_url = best_view_model_image_url(r.gift_image.as_ref());
    let emote_spans = if !gift_url.is_empty() {
        vec![EmoteSpan {
            start: 0,
            end: gift_name.chars().count(),
            id: format!(
                "youtube_gift_{}",
                gift_name.to_lowercase().replace(' ', "_")
            ),
            name: gift_name.clone(),
            url: gift_url,
            ..Default::default()
        }]
    } else {
        Vec::new()
    };

    let user_id = {
        let trimmed = r.author_external_channel_id.trim();
        if trimmed.is_empty() {
            author.clone()
        } else {
            trimmed.to_string()
        }
    };

    let mut avatar_url = best_thumbnail_url(r.author_photo.as_ref());
    if avatar_url.is_empty() {
        avatar_url = best_view_model_image_url(r.author_avatar.as_ref());
    }

    Some(Event {
        id: r.id.clone(),
        platform: "youtube".into(),
        kind: EventKind::Gift,
        timestamp: parse_usec_timestamp(&r.timestamp_usec),
        user_id,
        user_name: author.clone(),
        display_name: author,
        avatar_url,
        roles: extract_author_roles(&r.author_badges),
        item_name: gift_name.clone(),
        reward_title: gift_name,
        emote_spans,
        count: 1,
        unit_amount: jewels,
        amount: jewels,
        currency: "Jewels".into(),
        ..Default::default()
    })
}

fn flatten_view_model_text(vt: &ViewModelText) -> String {
    if !vt.content.is_empty() {
        return vt.content.trim().to_string();
    }
    let tr = TextRuns {
        simple_text: vt.simple_text.clone(),
        runs: Vec::new(),
    };
    if !tr.simple_text.is_empty() {
        return tr.simple_text.trim().to_string();
    }
    let mut sb = String::new();
    for run in &vt.runs {
        if !run.text.is_empty() {
            sb.push_str(&run.text);
        } else if let Some(emoji) = &run.emoji {
            if let Some(first) = emoji.shortcuts.first() {
                sb.push_str(first);
            }
        }
    }
    sb.trim().to_string()
}

fn flatten_text(tr: &TextRuns) -> String {
    if !tr.simple_text.is_empty() {
        return tr.simple_text.trim().to_string();
    }
    let mut sb = String::new();
    for run in &tr.runs {
        if !run.text.is_empty() {
            sb.push_str(&run.text);
        } else if let Some(emoji) = &run.emoji {
            if let Some(first) = emoji.shortcuts.first() {
                sb.push_str(first);
            }
        }
    }
    sb.trim().to_string()
}

fn extract_text_and_emotes(tr: &TextRuns) -> (String, Vec<EmoteSpan>) {
    if !tr.simple_text.is_empty() && tr.runs.is_empty() {
        return (tr.simple_text.clone(), Vec::new());
    }
    let mut sb = String::new();
    let mut spans = Vec::new();
    let mut rune_offset = 0usize;

    for run in &tr.runs {
        if let Some(emoji) = &run.emoji {
            let token = if !run.text.is_empty() {
                run.text.as_str()
            } else if let Some(first) = emoji.shortcuts.first() {
                first.as_str()
            } else if !emoji.emoji_id.trim().is_empty() {
                emoji.emoji_id.trim()
            } else {
                ":emoji:"
            };

            let mut img_url = String::new();
            if let Some(image) = &emoji.image {
                for v in image.thumbnails.iter().rev() {
                    let u = v.url.trim();
                    if !u.is_empty() {
                        img_url = if u.starts_with("//") {
                            format!("https:{u}")
                        } else {
                            u.to_string()
                        };
                        break;
                    }
                }
            }

            let token_runes = token.chars().count();
            sb.push_str(token);
            spans.push(EmoteSpan {
                start: rune_offset,
                end: rune_offset + token_runes,
                id: emoji.emoji_id.clone(),
                name: token.to_string(),
                url: img_url,
                ..Default::default()
            });
            rune_offset += token_runes;
            continue;
        }
        if !run.text.is_empty() {
            sb.push_str(&run.text);
            rune_offset += run.text.chars().count();
        }
    }

    (sb, spans)
}

#[cfg(test)]
pub(crate) fn extract_text_and_emotes_for_test(tr: &TextRuns) -> (String, Vec<EmoteSpan>) {
    extract_text_and_emotes(tr)
}

fn extract_author_roles(badges: &[AuthorBadge]) -> Vec<String> {
    let mut roles = Vec::new();
    let mut seen: HashSet<&'static str> = HashSet::new();
    let mut add_role = |r: &'static str| {
        if seen.insert(r) {
            roles.push(r.to_string());
        }
    };

    for b in badges {
        let Some(r) = &b.renderer else {
            continue;
        };
        let icon_type = r
            .icon
            .as_ref()
            .map(|i| i.icon_type.to_ascii_uppercase())
            .unwrap_or_default();
        let tooltip = r.tooltip.to_lowercase();

        if icon_type == "OWNER" || tooltip.contains("owner") {
            add_role("broadcaster");
        } else if icon_type == "MODERATOR" || tooltip.contains("moderator") {
            add_role("mod");
        } else if icon_type == "VERIFIED" || tooltip.contains("verified") {
            add_role("vip");
        } else if r.custom_thumbnail.is_some() || tooltip.contains("member") {
            add_role("subscriber");
        }
    }
    roles
}

fn parse_purchase_amount(raw: &str) -> (f64, String) {
    let s = raw.trim();
    if s.is_empty() {
        return (1.0, "USD".to_string());
    }
    let Some(caps) = RE_AMOUNT_NUMBERS.captures(s) else {
        return (1.0, s.to_string());
    };
    let num_match = &caps[1];
    let num_str = num_match.replace(',', "");
    let val = match num_str.parse::<f64>() {
        Ok(v) if v > 0.0 => v,
        _ => 1.0,
    };
    let currency = match s.replacen(num_match, "", 1).trim() {
        "$" | "US$" => "dollars".to_string(),
        "€" => "euros".to_string(),
        "£" => "pounds".to_string(),
        "¥" => "yen".to_string(),
        "" => "USD".to_string(),
        other => other.to_string(),
    };
    (val, currency)
}

fn parse_usec_timestamp(usec_str: &str) -> DateTime<Utc> {
    if let Ok(usec) = usec_str.parse::<i64>() {
        if usec > 0 {
            if let Some(dt) = DateTime::from_timestamp_micros(usec) {
                return dt;
            }
        }
    }
    Utc::now()
}

// YouTube Data API v3 liveChatMessages.list models & parser

#[derive(Deserialize)]
struct DataApiLiveChatResponse {
    #[serde(rename = "nextPageToken", default)]
    next_page_token: String,
    #[serde(rename = "pollingIntervalMillis", default)]
    polling_interval_millis: i64,
    #[serde(rename = "offlineAt", default)]
    offline_at: String,
    #[serde(default)]
    items: Vec<DataApiLiveChatItem>,
}

#[derive(Deserialize)]
struct DataApiLiveChatItem {
    #[serde(default)]
    id: String,
    snippet: Option<DataApiSnippet>,
    #[serde(rename = "authorDetails")]
    author_details: Option<DataApiAuthorDetails>,
}

#[derive(Deserialize)]
struct DataApiSnippet {
    #[serde(rename = "type", default)]
    msg_type: String,
    #[serde(rename = "authorChannelId", default)]
    author_channel_id: String,
    #[serde(rename = "publishedAt", default)]
    published_at: String,
    #[serde(rename = "displayMessage", default)]
    display_message: String,
    #[serde(rename = "textMessageDetails")]
    text_message_details: Option<DataApiTextDetails>,
    #[serde(rename = "superChatDetails")]
    super_chat_details: Option<DataApiSuperChatDetails>,
    #[serde(rename = "superStickerDetails")]
    super_sticker_details: Option<DataApiSuperStickerDetails>,
    #[serde(rename = "newSponsorDetails")]
    new_sponsor_details: Option<DataApiNewSponsorDetails>,
    #[serde(rename = "memberMilestoneChatDetails")]
    member_milestone_chat_details: Option<DataApiMilestoneDetails>,
    #[serde(rename = "membershipGiftingDetails")]
    membership_gifting_details: Option<DataApiGiftingDetails>,
    #[serde(rename = "giftMembershipReceivedDetails")]
    gift_membership_received_details: Option<DataApiGiftReceivedDetails>,
    #[serde(rename = "messageDeletedDetails")]
    message_deleted_details: Option<DataApiDeletedDetails>,
    #[serde(rename = "userBannedDetails")]
    user_banned_details: Option<DataApiBannedDetails>,
}

#[derive(Deserialize)]
struct DataApiTextDetails {
    #[serde(rename = "messageText", default)]
    message_text: String,
}

#[derive(Deserialize)]
struct DataApiSuperChatDetails {
    #[serde(rename = "amountDisplayString", default)]
    amount_display_string: String,
    #[serde(rename = "userComment", default)]
    user_comment: String,
}

#[derive(Deserialize)]
struct DataApiSuperStickerDetails {
    #[serde(rename = "amountDisplayString", default)]
    amount_display_string: String,
    #[serde(rename = "superStickerMetadata")]
    super_sticker_metadata: Option<DataApiStickerMetadata>,
}

#[derive(Deserialize)]
struct DataApiStickerMetadata {
    #[serde(rename = "altText", default)]
    alt_text: String,
}

#[derive(Deserialize)]
struct DataApiNewSponsorDetails {
    #[serde(rename = "memberLevelName", default)]
    member_level_name: String,
}

#[derive(Deserialize)]
struct DataApiMilestoneDetails {
    #[serde(rename = "memberLevelName", default)]
    member_level_name: String,
    #[serde(rename = "memberMonth", default)]
    member_month: i32,
    #[serde(rename = "userComment", default)]
    user_comment: String,
}

#[derive(Deserialize)]
struct DataApiGiftingDetails {
    #[serde(rename = "giftMembershipsCount", default)]
    gift_memberships_count: i32,
    #[serde(rename = "giftMembershipsLevelName", default)]
    gift_memberships_level: String,
}

#[derive(Deserialize)]
struct DataApiGiftReceivedDetails {
    #[serde(rename = "memberLevelName", default)]
    member_level_name: String,
    #[serde(rename = "gifterChannelId", default)]
    gifter_channel_id: String,
}

#[derive(Deserialize)]
struct DataApiDeletedDetails {
    #[serde(rename = "deletedMessageId", default)]
    deleted_message_id: String,
}

#[derive(Deserialize)]
struct DataApiBannedDetails {
    #[serde(rename = "bannedUserDetails")]
    banned_user_details: Option<DataApiBannedUser>,
}

#[derive(Deserialize)]
struct DataApiBannedUser {
    #[serde(rename = "channelId", default)]
    channel_id: String,
}

#[derive(Deserialize)]
struct DataApiAuthorDetails {
    #[serde(rename = "channelId", default)]
    channel_id: String,
    #[serde(rename = "displayName", default)]
    display_name: String,
    #[serde(rename = "isVerified", default)]
    is_verified: bool,
    #[serde(rename = "isChatOwner", default)]
    is_chat_owner: bool,
    #[serde(rename = "isChatSponsor", default)]
    is_chat_sponsor: bool,
    #[serde(rename = "isChatModerator", default)]
    is_chat_moderator: bool,
}

/// Parses a YouTube Data API v3 `GET /liveChat/messages` JSON payload into normalized chat events,
/// moderation events, the next page token, and suggested poll delay.
pub fn parse_data_api_live_chat_response(data: &[u8]) -> Result<ParsedChatBatch, YouTubeError> {
    let resp: DataApiLiveChatResponse = serde_json::from_slice(data)?;
    if !resp.offline_at.trim().is_empty() {
        return Ok(ParsedChatBatch {
            events: Vec::new(),
            mod_events: Vec::new(),
            next_continuation: String::new(),
            poll_delay: Duration::ZERO,
        });
    }

    let next_continuation = resp.next_page_token.trim().to_string();
    let mut poll_delay = Duration::from_secs(5);
    if resp.polling_interval_millis > 0 {
        poll_delay = Duration::from_millis(resp.polling_interval_millis as u64);
    }
    poll_delay = poll_delay.clamp(Duration::from_secs(2), Duration::from_secs(15));

    let mut events = Vec::new();
    let mut mod_events = Vec::new();

    for item in resp.items {
        let Some(sn) = item.snippet else {
            continue;
        };
        let msg_type = sn.msg_type.trim();

        match msg_type {
            "messageDeletedEvent" => {
                if let Some(del) = sn.message_deleted_details {
                    let target_msg_id = del.deleted_message_id.trim();
                    if !target_msg_id.is_empty() {
                        mod_events.push(ModerationEvent {
                            platform: "youtube".into(),
                            channel: String::new(),
                            action: ModerationAction::DeleteMessage,
                            target_message_id: target_msg_id.to_string(),
                            target_user_id: String::new(),
                            timestamp: parse_rfc3339_timestamp(&sn.published_at),
                        });
                    }
                }
                continue;
            }
            "userBannedEvent" => {
                if let Some(user) = sn.user_banned_details.and_then(|d| d.banned_user_details) {
                    let target_uid = user.channel_id.trim();
                    if !target_uid.is_empty() {
                        mod_events.push(ModerationEvent {
                            platform: "youtube".into(),
                            channel: String::new(),
                            action: ModerationAction::BanUser,
                            target_message_id: String::new(),
                            target_user_id: target_uid.to_string(),
                            timestamp: parse_rfc3339_timestamp(&sn.published_at),
                        });
                    }
                }
                continue;
            }
            _ => {}
        }

        let mut author = String::new();
        let mut user_id = sn.author_channel_id.trim().to_string();
        let mut roles = Vec::new();
        if let Some(ad) = item.author_details {
            author = ad.display_name.trim().trim_start_matches('@').to_string();
            if user_id.is_empty() {
                user_id = ad.channel_id.trim().to_string();
            }
            if ad.is_chat_owner {
                roles.push("broadcaster".to_string());
            }
            if ad.is_chat_moderator {
                roles.push("mod".to_string());
            }
            if ad.is_verified {
                roles.push("vip".to_string());
            }
            if ad.is_chat_sponsor {
                roles.push("subscriber".to_string());
            }
        }
        if author.is_empty() {
            author = user_id.clone();
        }
        let ts = parse_rfc3339_timestamp(&sn.published_at);

        match msg_type {
            "textMessageEvent" => {
                let mut text = sn.display_message.trim().to_string();
                if let Some(d) = sn.text_message_details {
                    if !d.message_text.trim().is_empty() {
                        text = d.message_text.trim().to_string();
                    }
                }
                if text.is_empty() {
                    continue;
                }
                let mentions = extract_mentions(&text);
                events.push(Event {
                    id: item.id,
                    platform: "youtube".into(),
                    kind: EventKind::Message,
                    timestamp: ts,
                    user_id,
                    user_name: author.clone(),
                    display_name: author,
                    roles,
                    mentions,
                    text,
                    ..Default::default()
                });
            }
            "superChatEvent" => {
                let mut text = String::new();
                let mut amount_display = String::new();
                if let Some(d) = sn.super_chat_details {
                    text = d.user_comment.trim().to_string();
                    amount_display = d.amount_display_string;
                }
                if text.is_empty() {
                    text = sn.display_message.trim().to_string();
                }
                let (amount, currency) = parse_purchase_amount(&amount_display);
                events.push(Event {
                    id: item.id,
                    platform: "youtube".into(),
                    kind: EventKind::SuperChat,
                    timestamp: ts,
                    user_id,
                    user_name: author.clone(),
                    display_name: author,
                    roles,
                    text,
                    count: 1,
                    unit_amount: amount,
                    amount,
                    currency,
                    ..Default::default()
                });
            }
            "superStickerEvent" => {
                let mut amount_display = String::new();
                let mut sticker_label = "Super Sticker".to_string();
                if let Some(d) = sn.super_sticker_details {
                    amount_display = d.amount_display_string;
                    if let Some(meta) = d.super_sticker_metadata {
                        if !meta.alt_text.trim().is_empty() {
                            sticker_label = meta.alt_text.trim().to_string();
                        }
                    }
                }
                let (amount, currency) = parse_purchase_amount(&amount_display);
                events.push(Event {
                    id: item.id,
                    platform: "youtube".into(),
                    kind: EventKind::SuperSticker,
                    timestamp: ts,
                    user_id,
                    user_name: author.clone(),
                    display_name: author,
                    roles,
                    item_name: sticker_label.clone(),
                    reward_title: sticker_label,
                    count: 1,
                    unit_amount: amount,
                    amount,
                    currency,
                    ..Default::default()
                });
            }
            "newSponsorEvent" => {
                let sub_tier = sn
                    .new_sponsor_details
                    .map(|d| d.member_level_name.trim().to_string())
                    .unwrap_or_default();
                events.push(Event {
                    id: item.id,
                    platform: "youtube".into(),
                    kind: EventKind::Sub,
                    timestamp: ts,
                    user_id,
                    user_name: author.clone(),
                    display_name: author,
                    roles,
                    sub_tier,
                    months: 1,
                    ..Default::default()
                });
            }
            "memberMilestoneChatEvent" => {
                let mut months = 1i32;
                let mut text = String::new();
                let mut sub_tier = String::new();
                if let Some(d) = sn.member_milestone_chat_details {
                    if d.member_month > 0 {
                        months = d.member_month;
                    }
                    text = d.user_comment.trim().to_string();
                    sub_tier = d.member_level_name.trim().to_string();
                }
                events.push(Event {
                    id: item.id,
                    platform: "youtube".into(),
                    kind: EventKind::Resub,
                    timestamp: ts,
                    user_id,
                    user_name: author.clone(),
                    display_name: author,
                    roles,
                    sub_tier,
                    text,
                    months,
                    ..Default::default()
                });
            }
            "membershipGiftingEvent" => {
                let mut count = 1i32;
                let mut sub_tier = String::new();
                if let Some(d) = sn.membership_gifting_details {
                    if d.gift_memberships_count > 0 {
                        count = d.gift_memberships_count;
                    }
                    sub_tier = d.gift_memberships_level.trim().to_string();
                }
                events.push(Event {
                    id: item.id,
                    platform: "youtube".into(),
                    kind: EventKind::GiftSub,
                    timestamp: ts,
                    user_id,
                    user_name: author.clone(),
                    display_name: author,
                    roles,
                    sub_tier,
                    count,
                    ..Default::default()
                });
            }
            "giftMembershipReceivedEvent" => {
                let mut gifter = String::new();
                let mut sub_tier = String::new();
                if let Some(d) = sn.gift_membership_received_details {
                    gifter = d.gifter_channel_id.trim().to_string();
                    sub_tier = d.member_level_name.trim().to_string();
                }
                events.push(Event {
                    id: item.id,
                    platform: "youtube".into(),
                    kind: EventKind::GiftRedemption,
                    timestamp: ts,
                    user_id,
                    user_name: author.clone(),
                    display_name: author,
                    roles,
                    sub_tier,
                    recipient: gifter,
                    count: 1,
                    ..Default::default()
                });
            }
            _ => {}
        }
    }

    Ok(ParsedChatBatch {
        events,
        mod_events,
        next_continuation,
        poll_delay,
    })
}

fn parse_rfc3339_timestamp(ts_str: &str) -> DateTime<Utc> {
    if let Ok(dt) = DateTime::parse_from_rfc3339(ts_str.trim()) {
        return dt.with_timezone(&Utc);
    }
    Utc::now()
}
