//! Minimal pure-Rust TikTok Live HTTP/WebSocket client and WebCast frame decoder.
//!
//! Covers HTML `SIGI_STATE` extraction, `/webcast/room/check_alive/`, `/webcast/room/info/`,
//! `/webcast/gift/list/`, optional signer fetch, gzip + protobuf `WebcastPushFrame` decoding,
//! WebSocket ack/heartbeat ping, and message history deduplication.

use std::collections::HashMap;
use std::io::Read;
use std::sync::Arc;
use std::time::{Duration, Instant};

use async_trait::async_trait;
use flate2::read::GzDecoder;
use futures_util::{SinkExt, StreamExt};
use once_cell::sync::Lazy;
use parking_lot::Mutex;
use prost::Message;
use regex::Regex;
use reqwest::header::{HeaderMap, HeaderValue, ACCEPT, COOKIE, ORIGIN, REFERER, USER_AGENT};
use reqwest::Client;
use serde::Deserialize;
use tokio::sync::{mpsc, Notify};
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::Message as WsMessage;
use tracing::{debug, warn};
use url::Url;

use crate::connector::{EventStream, LiveTracker, StreamCloseFn};
use crate::error::TikTokError;
use crate::events::{
    BarrageEvent, ChatEvent, ControlEvent, DisconnectEvent, Emote, EmoteChatEvent, GiftEvent,
    GiftInfo, LikeEvent, LiveRoomUserInfo, RoomEvent, RoomInfo, SubNotifyEvent, TikTokEvent,
    UserEvent, UserEventType, ViewersEvent, CONTROL_ACTION_STREAM_ENDED,
    CONTROL_ACTION_STREAM_ENDED_BAN,
};
use crate::proto::{
    barrage_type_str, control_action_str, member_action_str, old_subscribe_status_str,
    proto_identity_to_identity, proto_user_to_user, subscribe_type_str, subscribing_status_str,
    WebcastBarrageMessage, WebcastChatMessage, WebcastControlMessage, WebcastEmoteChatMessage,
    WebcastGiftMessage, WebcastLikeMessage, WebcastMemberMessage, WebcastPushFrame,
    WebcastResponse, WebcastRoomMessage, WebcastRoomPinMessage, WebcastRoomUserSeqMessage,
    WebcastSocialMessage, WebcastSubNotifyMessage,
};

pub const DEFAULT_TIKTOK_BASE_URL: &str = "https://www.tiktok.com/";
pub const DEFAULT_TIKTOK_API_URL: &str = "https://webcast.tiktok.com/webcast/";
pub const DEFAULT_SIGNER_URL: &str = "https://tiktok.eulerstream.com";

const DEFAULT_USER_AGENT: &str = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36";
const DEFAULT_WS_USER_AGENT: &str = "5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36";
const DEFAULT_REFERER: &str = "https://www.tiktok.com/";
const DEFAULT_ORIGIN: &str = "https://www.tiktok.com";
const DEFAULT_EVENTS_CHAN_SIZE: usize = 100;
const HISTORY_TTL: Duration = Duration::from_secs(15 * 60);
const HISTORY_MAX_ENTRIES: usize = 4096;
/// WebCast heartbeat frame bytes (`3a026862` in `gotiktoklive/wss.go`).
const WS_PING_BYTES: &[u8] = &[0x3a, 0x02, 0x68, 0x62];

static RE_SIGI_STATE: Lazy<Vec<Regex>> = Lazy::new(|| {
    vec![
        Regex::new(r#"(?s)<script id="SIGI_STATE"[^>]+>(.*?)</script>"#).expect("sigi_state_1"),
        Regex::new(r#"(?s)<script id="sigi-persisted-data">window\['SIGI_STATE'\]=(.*);w"#)
            .expect("sigi_state_2"),
    ]
});

/// Result of decoding a binary WebCast WebSocket push frame.
#[derive(Debug, Clone, PartialEq)]
pub enum DecodedPushFrame {
    Message {
        log_id: u64,
        seq_id: u64,
        response: WebcastResponse,
    },
    Other {
        payload_type: String,
        payload: Vec<u8>,
    },
}

/// Decodes a binary `WebcastPushFrame` (handling optional gzip payload decompression).
pub fn decode_push_frame(raw: &[u8]) -> Result<DecodedPushFrame, TikTokError> {
    let frame = WebcastPushFrame::decode(raw)
        .map_err(|e| TikTokError::Decode(format!("WebcastPushFrame: {e}")))?;

    if frame.payload_type == "msg" {
        let decompressed = maybe_gunzip(&frame.payload_encoding, &frame.payload)?;
        let response = WebcastResponse::decode(decompressed.as_slice())
            .map_err(|e| TikTokError::Decode(format!("WebcastResponse: {e}")))?;
        Ok(DecodedPushFrame::Message {
            log_id: frame.log_id,
            seq_id: frame.seq_id,
            response,
        })
    } else {
        Ok(DecodedPushFrame::Other {
            payload_type: frame.payload_type,
            payload: frame.payload,
        })
    }
}

fn maybe_gunzip(encoding: &str, data: &[u8]) -> Result<Vec<u8>, TikTokError> {
    let is_gzip = encoding.eq_ignore_ascii_case("gzip") || data.starts_with(&[0x1f, 0x8b]);
    if !is_gzip {
        return Ok(data.to_vec());
    }
    let mut decoder = GzDecoder::new(data);
    let mut out = Vec::new();
    decoder
        .read_to_end(&mut out)
        .map_err(|e| TikTokError::Decode(format!("gzip decompress push frame: {e}")))?;
    Ok(out)
}

/// Decodes a single `WebcastResponseMessage` payload into a `TikTokEvent`.
pub fn decode_webcast_message(
    method: &str,
    payload: &[u8],
    msg_id_fallback: i64,
    is_history: bool,
) -> Option<TikTokEvent> {
    match method {
        "WebcastChatMessage" => {
            let msg = WebcastChatMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            Some(TikTokEvent::Chat(ChatEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                comment: msg.content,
                user: proto_user_to_user(msg.user.as_ref()),
                user_identity: proto_identity_to_identity(msg.user_identity.as_ref()),
                is_history,
            }))
        }
        "WebcastGiftMessage" => {
            let msg = WebcastGiftMessage::decode(payload).ok()?;
            if msg.gift_id == 0 && msg.user.is_none() {
                return None;
            }
            let cm = msg.common.as_ref();
            let gift = msg.gift.as_ref();
            Some(TikTokEvent::Gift(GiftEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                id: msg.gift_id,
                name: gift.map(|g| g.name.clone()).unwrap_or_default(),
                describe: gift.map(|g| g.describe.clone()).unwrap_or_default(),
                diamonds: gift.map(|g| g.diamond_count).unwrap_or(0),
                repeat_count: msg.repeat_count,
                repeat_end: msg.repeat_end == 1,
                gift_type: gift.map(|g| g.gift_type).unwrap_or(0),
                to_user_id: msg
                    .user_gift_receiver
                    .as_ref()
                    .map(|r| r.user_id)
                    .unwrap_or(0),
                user: proto_user_to_user(msg.user.as_ref()),
                user_identity: proto_identity_to_identity(msg.user_identity.as_ref()),
                group_id: msg.group_id,
                is_combo_gift: msg.group_id != 0,
                is_history,
            }))
        }
        "WebcastLikeMessage" => {
            let msg = WebcastLikeMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            Some(TikTokEvent::Like(LikeEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                likes: msg.count,
                total_likes: msg.total,
                user: proto_user_to_user(msg.user.as_ref()),
                display_type: cm.map(|c| c.method.clone()).unwrap_or_default(),
                label: cm
                    .and_then(|c| c.display_text.as_ref())
                    .map(|t| t.default_pattern.clone())
                    .unwrap_or_default(),
                is_history,
            }))
        }
        "WebcastSocialMessage" => {
            let msg = WebcastSocialMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            let key = cm
                .and_then(|c| c.display_text.as_ref())
                .map(|t| t.key.as_str())
                .unwrap_or("");
            Some(TikTokEvent::User(UserEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                event: to_user_event_type(key),
                user: proto_user_to_user(msg.user.as_ref()),
                is_history,
            }))
        }
        "WebcastMemberMessage" => {
            let msg = WebcastMemberMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            Some(TikTokEvent::User(UserEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                event: to_user_event_type(member_action_str(msg.action)),
                user: proto_user_to_user(msg.user.as_ref()),
                is_history,
            }))
        }
        "WebcastRoomUserSeqMessage" => {
            let msg = WebcastRoomUserSeqMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            Some(TikTokEvent::Viewers(ViewersEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                viewers: msg.total as i32,
                is_history,
            }))
        }
        "WebcastControlMessage" => {
            let msg = WebcastControlMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            Some(TikTokEvent::Control(ControlEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                action: msg.action,
                description: control_action_str(msg.action).to_string(),
                is_history,
            }))
        }
        "WebcastRoomMessage" => {
            let msg = WebcastRoomMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            let text = cm
                .and_then(|c| c.display_text.as_ref())
                .map(|t| t.default_pattern.clone())
                .filter(|s| !s.is_empty())
                .unwrap_or(msg.content);
            Some(TikTokEvent::Room(RoomEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                event_type: cm.map(|c| c.method.clone()).unwrap_or_default(),
                message: text,
                is_history,
            }))
        }
        "RoomMessage" => {
            let msg = WebcastRoomMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            Some(TikTokEvent::Room(RoomEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                event_type: cm.map(|c| c.method.clone()).unwrap_or_default(),
                message: msg.content,
                is_history,
            }))
        }
        "WebcastRoomPinMessage" => {
            let msg = WebcastRoomPinMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            if msg.original_msg_type == "WebcastChatMessage" {
                if let Ok(inner) = WebcastChatMessage::decode(msg.pinned_message.as_slice()) {
                    return Some(TikTokEvent::Chat(ChatEvent {
                        message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                        timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                        comment: format!("<pinned>: {}", inner.content),
                        user: proto_user_to_user(inner.user.as_ref()),
                        user_identity: proto_identity_to_identity(inner.user_identity.as_ref()),
                        is_history,
                    }));
                }
            }
            Some(TikTokEvent::Room(RoomEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                event_type: msg.original_msg_type,
                message: "<unknown>".to_string(),
                is_history,
            }))
        }
        "WebcastEmoteChatMessage" => {
            let msg = WebcastEmoteChatMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            let emotes = msg
                .emote_list
                .into_iter()
                .filter_map(|em| {
                    let urls = em.image.map(|i| i.url_list).unwrap_or_default();
                    if em.emote_id.is_empty() && em.uuid.is_empty() && urls.is_empty() {
                        return None;
                    }
                    Some(Emote {
                        id: em.emote_id,
                        uuid: em.uuid,
                        image_urls: urls,
                    })
                })
                .collect();
            Some(TikTokEvent::EmoteChat(EmoteChatEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                user: proto_user_to_user(msg.user.as_ref()),
                user_identity: proto_identity_to_identity(msg.user_identity.as_ref()),
                emotes,
                is_history,
            }))
        }
        "WebcastSubNotifyMessage" => {
            let msg = WebcastSubNotifyMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            Some(TikTokEvent::SubNotify(SubNotifyEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                user: proto_user_to_user(msg.user.as_ref()),
                sub_month: msg.sub_month,
                subscribe_type: subscribe_type_str(msg.subscribe_type).to_string(),
                old_subscribe_status: old_subscribe_status_str(msg.old_subscribe_status)
                    .to_string(),
                subscribing_status: subscribing_status_str(msg.subscribing_status).to_string(),
                is_send: msg.is_send,
                is_custom: msg.is_custom,
                is_history,
            }))
        }
        "WebcastBarrageMessage" => {
            let msg = WebcastBarrageMessage::decode(payload).ok()?;
            let cm = msg.common.as_ref();
            let mut pb_user = None;
            let mut current_grade = 0;

            if let Some(fl) = &msg.fans_level_param {
                pb_user = fl.user.as_ref();
                current_grade = fl.current_grade;
            }
            if let Some(ug) = &msg.user_grade_param {
                if pb_user.is_none() {
                    pb_user = ug.user.as_ref();
                }
                if current_grade == 0 {
                    current_grade = ug.current_grade;
                }
            }
            if pb_user.is_none() {
                if let Some(content) = &msg.content {
                    for piece in &content.pieces_list {
                        if let Some(uv) = &piece.user_value {
                            if uv.user.is_some() {
                                pb_user = uv.user.as_ref();
                                break;
                            }
                        }
                    }
                }
            }

            Some(TikTokEvent::Barrage(BarrageEvent {
                message_id: cm.map(|c| c.msg_id).unwrap_or(msg_id_fallback),
                timestamp: cm.map(|c| c.create_time).unwrap_or(0),
                msg_type: msg.msg_type,
                barrage_type: barrage_type_str(msg.msg_type).to_string(),
                event_name: msg.event.map(|e| e.event_name).unwrap_or_default(),
                user: proto_user_to_user(pb_user),
                icon_urls: msg.icon.map(|i| i.url_list).unwrap_or_default(),
                content: msg.content.map(|c| c.default_pattern).unwrap_or_default(),
                current_grade,
                gift_sub_count: msg
                    .subscribe_gift_param
                    .map(|p| p.gift_sub_count)
                    .unwrap_or(0),
                is_history,
            }))
        }
        other => {
            debug!(
                method = other,
                "ignoring unimplemented WebCast message type"
            );
            None
        }
    }
}

/// Decodes all recognized messages in a `WebcastResponse` without shared history caching.
pub fn parse_webcast_response(response: &WebcastResponse) -> Vec<TikTokEvent> {
    let mut out = Vec::with_capacity(response.messages.len());
    for raw in &response.messages {
        if let Some(ev) =
            decode_webcast_message(&raw.method, &raw.payload, raw.msg_id, raw.is_history)
        {
            out.push(ev);
        }
    }
    out
}

fn to_user_event_type(display_type: &str) -> UserEventType {
    match display_type {
        "pm_main_follow_message_viewer_2" => UserEventType::Follow,
        "pm_mt_guidance_share" => UserEventType::Share,
        "live_room_enter_toast" | "JOINED" => UserEventType::Join,
        other => UserEventType::Unknown(other.to_string()),
    }
}

/// Extracts `LiveRoomUserInfo` from TikTok's HTML `SIGI_STATE` script block.
pub fn extract_sigi_live_room_user_info(html: &str) -> Result<LiveRoomUserInfo, TikTokError> {
    let mut matched = None;
    for re in RE_SIGI_STATE.iter() {
        if let Some(caps) = re.captures(html) {
            if let Some(m) = caps.get(1) {
                matched = Some(m.as_str());
                break;
            }
        }
    }
    let Some(json_str) = matched else {
        return Err(TikTokError::IpBlockedOrBanned);
    };

    #[derive(Deserialize)]
    struct SigiRoot {
        #[serde(rename = "liveRoom")]
        live_room: Option<SigiLiveRoomContainer>,
    }
    #[derive(Deserialize)]
    struct SigiLiveRoomContainer {
        #[serde(rename = "liveRoomUserInfo")]
        live_room_user_info: Option<LiveRoomUserInfo>,
    }

    let root: SigiRoot = serde_json::from_str(json_str)
        .map_err(|e| TikTokError::Decode(format!("SIGI_STATE JSON: {e}")))?;
    root.live_room
        .and_then(|c| c.live_room_user_info)
        .ok_or(TikTokError::UserNotFound)
}

#[derive(Default)]
struct HistoryCache {
    seen: HashMap<i64, Instant>,
}

impl HistoryCache {
    fn check_and_insert(&mut self, msg_id: i64) -> bool {
        if msg_id == 0 {
            return false;
        }
        let now = Instant::now();
        if self.seen.len() >= HISTORY_MAX_ENTRIES {
            self.seen
                .retain(|_, ts| now.duration_since(*ts) < HISTORY_TTL);
        }
        if let Some(prev) = self.seen.get(&msg_id) {
            if now.duration_since(*prev) < HISTORY_TTL {
                return true;
            }
        }
        self.seen.insert(msg_id, now);
        false
    }
}

/// Pure-Rust TikTok Live HTTP/WebSocket client matching `gotiktoklive`.
#[derive(Clone)]
pub struct LiveClient {
    http: Client,
    base_url: String,
    api_url: String,
    signer_url: String,
    history: Arc<Mutex<HistoryCache>>,
}

impl Default for LiveClient {
    fn default() -> Self {
        Self::new()
    }
}

impl LiveClient {
    pub fn new() -> Self {
        Self::with_urls(DEFAULT_TIKTOK_BASE_URL, DEFAULT_TIKTOK_API_URL)
    }

    pub fn with_urls(base_url: impl Into<String>, api_url: impl Into<String>) -> Self {
        let mut headers = HeaderMap::new();
        headers.insert(USER_AGENT, HeaderValue::from_static(DEFAULT_USER_AGENT));
        headers.insert(
            ACCEPT,
            HeaderValue::from_static("text/html,application/json,application/protobuf"),
        );
        headers.insert(REFERER, HeaderValue::from_static(DEFAULT_REFERER));
        headers.insert(ORIGIN, HeaderValue::from_static(DEFAULT_ORIGIN));

        let http = Client::builder()
            .default_headers(headers)
            .timeout(Duration::from_secs(20))
            .build()
            .unwrap_or_else(|_| Client::new());

        Self {
            http,
            base_url: ensure_trailing_slash(base_url.into()),
            api_url: ensure_trailing_slash(api_url.into()),
            signer_url: DEFAULT_SIGNER_URL.to_string(),
            history: Arc::new(Mutex::new(HistoryCache::default())),
        }
    }

    pub fn with_signer_url(mut self, signer_url: impl Into<String>) -> Self {
        self.signer_url = signer_url.into().trim_end_matches('/').to_string();
        self
    }

    /// Fetches the user's live room metadata from the HTML page `SIGI_STATE` block.
    pub async fn get_live_room_user_info(
        &self,
        username: &str,
    ) -> Result<LiveRoomUserInfo, TikTokError> {
        let clean = username.trim_start_matches('@');
        let url = format!("{}@{clean}/live/", self.base_url);
        let resp = self
            .http
            .get(&url)
            .send()
            .await
            .map_err(|e| TikTokError::Http(e.to_string()))?;
        let status = resp.status().as_u16();
        if status == 429 {
            return Err(TikTokError::RateLimitExceeded);
        }
        if status == 403 {
            return Err(TikTokError::IpBlockedOrBanned);
        }
        if !resp.status().is_success() {
            return Err(TikTokError::HttpUserNotFound(clean.to_string()));
        }
        let body = resp
            .text()
            .await
            .map_err(|e| TikTokError::Http(e.to_string()))?;
        extract_sigi_live_room_user_info(&body)
    }

    /// Checks whether a discovered room ID is currently alive via `/webcast/room/check_alive/`.
    pub async fn is_live(&self, info: &LiveRoomUserInfo) -> Result<bool, TikTokError> {
        let room_id = info
            .live_room_user
            .as_ref()
            .map(|u| u.room_id.trim())
            .filter(|s| !s.is_empty())
            .ok_or(TikTokError::UserOffline)?;

        let url = format!("{}room/check_alive/", self.api_url);
        let resp = self
            .http
            .get(&url)
            .query(&[
                ("aid", "1988"),
                ("app_language", "en-US"),
                ("app_name", "tiktok_web"),
                ("room_ids", room_id),
            ])
            .send()
            .await
            .map_err(|e| TikTokError::Http(e.to_string()))?;
        let status = resp.status().as_u16();
        if status == 429 {
            return Err(TikTokError::RateLimitExceeded);
        }
        if status == 403 {
            return Err(TikTokError::IpBlockedOrBanned);
        }
        if !resp.status().is_success() {
            return Err(TikTokError::Http(format!("status {status}")));
        }

        #[derive(Deserialize)]
        struct CheckAliveResp {
            #[serde(default)]
            data: Vec<CheckAliveItem>,
        }
        #[derive(Deserialize)]
        struct CheckAliveItem {
            alive: bool,
            #[serde(default)]
            room_id_str: String,
        }

        let parsed: CheckAliveResp = resp
            .json()
            .await
            .map_err(|e| TikTokError::Decode(e.to_string()))?;
        for item in parsed.data {
            if item.room_id_str == room_id {
                return Ok(item.alive);
            }
        }
        Err(TikTokError::StreamNotLive)
    }

    /// Fetches `/webcast/room/info/` for the given room ID.
    pub async fn get_room_info(&self, room_id: &str) -> Result<RoomInfo, TikTokError> {
        let url = format!("{}room/info/", self.api_url);
        let resp = self
            .http
            .get(&url)
            .query(&[
                ("aid", "1988"),
                ("app_language", "en-US"),
                ("app_name", "tiktok_web"),
                ("room_id", room_id),
            ])
            .send()
            .await
            .map_err(|e| TikTokError::Http(e.to_string()))?;
        if resp.status().as_u16() == 429 {
            return Err(TikTokError::RateLimitExceeded);
        }
        if resp.status().as_u16() == 403 {
            return Err(TikTokError::IpBlockedOrBanned);
        }
        if !resp.status().is_success() {
            return Err(TikTokError::Http(format!(
                "room/info status {}",
                resp.status()
            )));
        }

        #[derive(Deserialize)]
        struct RoomInfoResp {
            data: Option<RoomInfo>,
        }
        let parsed: RoomInfoResp = resp
            .json()
            .await
            .map_err(|e| TikTokError::Decode(e.to_string()))?;
        let info = parsed.data.ok_or(TikTokError::LiveHasEnded)?;
        if info.status != 2.0 {
            return Err(TikTokError::LiveHasEnded);
        }
        Ok(info)
    }

    /// Fetches `/webcast/gift/list/` for the given room ID.
    pub async fn get_gift_info(&self, room_id: &str) -> Result<GiftInfo, TikTokError> {
        let url = format!("{}gift/list/", self.api_url);
        let resp = self
            .http
            .get(&url)
            .query(&[
                ("aid", "1988"),
                ("app_language", "en-US"),
                ("app_name", "tiktok_web"),
                ("room_id", room_id),
            ])
            .send()
            .await
            .map_err(|e| TikTokError::Http(e.to_string()))?;
        if !resp.status().is_success() {
            return Err(TikTokError::Http(format!(
                "gift/list status {}",
                resp.status()
            )));
        }

        #[derive(Deserialize)]
        struct GiftInfoResp {
            data: Option<GiftInfo>,
        }
        let parsed: GiftInfoResp = resp
            .json()
            .await
            .map_err(|e| TikTokError::Decode(e.to_string()))?;
        Ok(parsed.data.unwrap_or_default())
    }

    /// Fetches the initial signed `WebcastResponse` containing `push_server` and `route_params_map`.
    pub async fn fetch_room_data(
        &self,
        room_id: &str,
        cursor: &str,
    ) -> Result<(WebcastResponse, Option<String>), TikTokError> {
        let mut target = Url::parse(&format!("{}webcast/fetch/", self.api_url))
            .map_err(|e| TikTokError::Http(e.to_string()))?;
        target
            .query_pairs_mut()
            .append_pair("aid", "1988")
            .append_pair("app_language", "en-US")
            .append_pair("app_name", "tiktok_web")
            .append_pair("resp_content_type", "protobuf")
            .append_pair("room_id", room_id)
            .append_pair("cursor", cursor);

        let sign_url = format!("{}/webcast/fetch/", self.signer_url);
        let resp = self
            .http
            .get(&sign_url)
            .query(&[
                ("client", "gotiktok_live"),
                ("uuc", "1"),
                ("room_id", room_id),
                ("url", target.as_str()),
            ])
            .send()
            .await
            .map_err(|e| TikTokError::Http(e.to_string()))?;
        let status = resp.status().as_u16();
        if status == 429 {
            return Err(TikTokError::RateLimitExceeded);
        }
        if status == 403 {
            return Err(TikTokError::IpBlockedOrBanned);
        }
        if !resp.status().is_success() {
            return Err(TikTokError::Http(format!("signer status {status}")));
        }

        let cookie_hdr = resp
            .headers()
            .get("x-set-tt-cookie")
            .and_then(|v| v.to_str().ok())
            .map(|s| s.to_string());
        let bytes = resp
            .bytes()
            .await
            .map_err(|e| TikTokError::Http(e.to_string()))?;
        let decoded = WebcastResponse::decode(bytes)
            .map_err(|e| TikTokError::Decode(format!("WebcastResponse: {e}")))?;
        Ok((decoded, cookie_hdr))
    }

    /// Connects to a WebCast WebSocket push server, spawning frame decode, ack, and heartbeat tasks.
    pub async fn connect_websocket(
        &self,
        ws_url: &str,
        params: &HashMap<String, String>,
        room_id: &str,
        cookie_header: Option<&str>,
    ) -> Result<(EventStream, StreamCloseFn), TikTokError> {
        let mut parsed = Url::parse(ws_url).map_err(|e| TikTokError::WebSocket(e.to_string()))?;
        {
            let mut qp = parsed.query_pairs_mut();
            qp.append_pair("aid", "1988");
            qp.append_pair("app_language", "en-US");
            qp.append_pair("app_name", "tiktok_web");
            qp.append_pair("resp_content_type", "protobuf");
            qp.append_pair("room_id", room_id);
            for (k, v) in params {
                qp.append_pair(k, v);
            }
        }

        let mut req = parsed
            .as_str()
            .into_client_request()
            .map_err(|e| TikTokError::WebSocket(e.to_string()))?;
        let headers = req.headers_mut();
        headers.insert(USER_AGENT, HeaderValue::from_static(DEFAULT_WS_USER_AGENT));
        if let Some(cookie) = cookie_header {
            if let Ok(val) = HeaderValue::from_str(cookie) {
                headers.insert(COOKIE, val);
            }
        }

        let (ws_stream, _) = tokio_tungstenite::connect_async(req)
            .await
            .map_err(|e| TikTokError::WebSocket(e.to_string()))?;
        let (mut write, mut read) = ws_stream.split();

        let (tx, rx) = mpsc::channel(DEFAULT_EVENTS_CHAN_SIZE);
        let cancel = Arc::new(Notify::new());
        let cancel_rx = Arc::clone(&cancel);
        let history = Arc::clone(&self.history);

        tokio::spawn(async move {
            let mut ping_interval = tokio::time::interval(Duration::from_secs(10));
            ping_interval.tick().await;
            loop {
                tokio::select! {
                    _ = cancel_rx.notified() => {
                        let _ = write.send(WsMessage::Close(None)).await;
                        break;
                    }
                    _ = ping_interval.tick() => {
                        if let Err(e) = write.send(WsMessage::Binary(WS_PING_BYTES.to_vec().into())).await {
                            warn!(error = %e, "failed to send TikTok WebCast heartbeat ping");
                            break;
                        }
                    }
                    msg = read.next() => {
                        match msg {
                            Some(Ok(WsMessage::Binary(bytes))) => {
                                match decode_push_frame(&bytes) {
                                    Ok(DecodedPushFrame::Message { log_id, response, .. }) => {
                                        if response.needs_ack {
                                            let ack = WebcastPushFrame {
                                                log_id,
                                                payload_type: "ack".to_string(),
                                                payload: response.internal_ext.clone(),
                                                ..WebcastPushFrame::default()
                                            };
                                            if let Err(e) = write
                                                .send(WsMessage::Binary(ack.encode_to_vec().into()))
                                                .await
                                            {
                                                warn!(error = %e, "failed to send WebCast ack");
                                            }
                                        }
                                        let mut should_stop = false;
                                        for raw in &response.messages {
                                            let seen = if raw.msg_id != 0 {
                                                history.lock().check_and_insert(raw.msg_id)
                                            } else {
                                                false
                                            };
                                            if let Some(ev) = decode_webcast_message(
                                                &raw.method,
                                                &raw.payload,
                                                raw.msg_id,
                                                raw.is_history || seen,
                                            ) {
                                                if matches!(
                                                    &ev,
                                                    TikTokEvent::Control(c)
                                                        if c.action == CONTROL_ACTION_STREAM_ENDED
                                                            || c.action == CONTROL_ACTION_STREAM_ENDED_BAN
                                                ) {
                                                    should_stop = true;
                                                }
                                                let _ = tx.try_send(ev);
                                            }
                                        }
                                        if should_stop {
                                            break;
                                        }
                                    }
                                    Ok(DecodedPushFrame::Other { payload_type, .. }) => {
                                        debug!(payload_type, "received non-msg WebCast push frame");
                                    }
                                    Err(e) => {
                                        warn!(error = %e, "failed to decode WebCast push frame");
                                    }
                                }
                            }
                            Some(Ok(WsMessage::Close(_))) | None => {
                                let _ = tx.try_send(TikTokEvent::Disconnect(DisconnectEvent::now()));
                                break;
                            }
                            Some(Err(e)) => {
                                warn!(error = %e, "TikTok WebCast WebSocket read error");
                                let _ = tx.try_send(TikTokEvent::Disconnect(DisconnectEvent::now()));
                                break;
                            }
                            _ => {}
                        }
                    }
                }
            }
        });

        let close_fn: StreamCloseFn = Box::new(move || {
            cancel.notify_waiters();
        });
        Ok((rx, close_fn))
    }
}

#[async_trait]
impl LiveTracker for LiveClient {
    async fn check_live_user(&self, username: &str) -> Result<bool, TikTokError> {
        let info = match self.get_live_room_user_info(username).await {
            Ok(i) => i,
            Err(
                TikTokError::StreamNotLive
                | TikTokError::UserOffline
                | TikTokError::LiveHasEnded
                | TikTokError::UserNotFound,
            ) => return Ok(false),
            Err(e) => return Err(e),
        };
        let room_id = info
            .live_room_user
            .as_ref()
            .map(|u| u.room_id.trim())
            .unwrap_or("");
        let user_status = info.live_room_user.as_ref().map(|u| u.status).unwrap_or(0);
        let room_status = info.live_room.as_ref().map(|r| r.status).unwrap_or(0);
        if room_id.is_empty() || (user_status != 2 && room_status != 2) {
            return Ok(false);
        }
        match self.is_live(&info).await {
            Ok(alive) => Ok(alive),
            Err(_) => Ok(user_status == 2 || room_status == 2),
        }
    }

    async fn track_user(
        &self,
        username: &str,
    ) -> Result<(EventStream, StreamCloseFn), TikTokError> {
        let info = self.get_live_room_user_info(username).await?;
        let room_id = info
            .live_room_user
            .as_ref()
            .map(|u| u.room_id.trim())
            .unwrap_or("");
        let user_status = info.live_room_user.as_ref().map(|u| u.status).unwrap_or(0);
        let room_status = info.live_room.as_ref().map(|r| r.status).unwrap_or(0);
        if room_id.is_empty() || (user_status != 2 && room_status != 2) {
            return Err(TikTokError::StreamNotLive);
        }
        if let Ok(false) = self.is_live(&info).await {
            return Err(TikTokError::StreamNotLive);
        }
        let room_info = self.get_room_info(room_id).await?;
        if room_info.status != 2.0 {
            return Err(TikTokError::StreamNotLive);
        }
        let (resp, cookie) = self.fetch_room_data(room_id, "").await?;
        if resp.push_server.is_empty() {
            return Err(TikTokError::WebSocket(
                "missing push_server in WebcastResponse".to_string(),
            ));
        }
        self.connect_websocket(
            &resp.push_server,
            &resp.route_params_map,
            room_id,
            cookie.as_deref(),
        )
        .await
    }
}

fn ensure_trailing_slash(mut s: String) -> String {
    if !s.ends_with('/') {
        s.push('/');
    }
    s
}
