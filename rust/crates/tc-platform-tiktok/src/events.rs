//! Pure-Rust TikTok WebCast event and room metadata types mirroring `gotiktoklive`.

use chrono::Utc;
use serde::{Deserialize, Serialize};

/// ControlAction value indicating the host ended the livestream.
pub const CONTROL_ACTION_STREAM_ENDED: i32 = 3;
/// ControlAction value indicating the livestream ended due to a ban.
pub const CONTROL_ACTION_STREAM_ENDED_BAN: i32 = 4;

/// Unified inbound event emitted by a TikTok Live WebCast stream or `tiktoktest::Server`.
#[derive(Debug, Clone, PartialEq)]
pub enum TikTokEvent {
    Room(RoomEvent),
    Chat(ChatEvent),
    User(UserEvent),
    Viewers(ViewersEvent),
    Gift(GiftEvent),
    Like(LikeEvent),
    Control(ControlEvent),
    EmoteChat(EmoteChatEvent),
    SubNotify(SubNotifyEvent),
    Barrage(BarrageEvent),
    Disconnect(DisconnectEvent),
}

impl TikTokEvent {
    /// Reports whether this event is a replayed history event from WebCast handshake.
    pub fn is_history(&self) -> bool {
        match self {
            Self::Room(e) => e.is_history,
            Self::Chat(e) => e.is_history,
            Self::User(e) => e.is_history,
            Self::Viewers(e) => e.is_history,
            Self::Gift(e) => e.is_history,
            Self::Like(e) => e.is_history,
            Self::Control(e) => e.is_history,
            Self::EmoteChat(e) => e.is_history,
            Self::SubNotify(e) => e.is_history,
            Self::Barrage(e) => e.is_history,
            Self::Disconnect(_) => false,
        }
    }

    /// Returns the event creation timestamp (epoch seconds or milliseconds as supplied by WebCast).
    pub fn created_timestamp(&self) -> i64 {
        match self {
            Self::Room(e) => e.timestamp,
            Self::Chat(e) => e.timestamp,
            Self::User(e) => e.timestamp,
            Self::Viewers(e) => e.timestamp,
            Self::Gift(e) => e.timestamp,
            Self::Like(e) => e.timestamp,
            Self::Control(e) => e.timestamp,
            Self::EmoteChat(e) => e.timestamp,
            Self::SubNotify(e) => e.timestamp,
            Self::Barrage(e) => e.timestamp,
            Self::Disconnect(e) => e.created_timestamp,
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct RoomEvent {
    pub timestamp: i64,
    pub message_id: i64,
    pub event_type: String,
    pub message: String,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ChatEvent {
    pub message_id: i64,
    pub timestamp: i64,
    pub comment: String,
    pub user: Option<User>,
    pub user_identity: Option<UserIdentity>,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub enum UserEventType {
    #[default]
    Join,
    Share,
    Follow,
    Unknown(String),
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct UserEvent {
    pub timestamp: i64,
    pub message_id: i64,
    pub event: UserEventType,
    pub user: Option<User>,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ViewersEvent {
    pub timestamp: i64,
    pub message_id: i64,
    pub viewers: i32,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct GiftEvent {
    pub message_id: i64,
    pub timestamp: i64,
    pub id: i64,
    pub name: String,
    pub describe: String,
    pub diamonds: i32,
    pub repeat_count: i32,
    pub repeat_end: bool,
    pub gift_type: i32,
    pub to_user_id: i64,
    pub user: Option<User>,
    pub user_identity: Option<UserIdentity>,
    pub group_id: i64,
    pub is_combo_gift: bool,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct LikeEvent {
    pub message_id: i64,
    pub timestamp: i64,
    pub likes: i32,
    pub total_likes: i32,
    pub user: Option<User>,
    pub display_type: String,
    pub label: String,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ControlEvent {
    pub message_id: i64,
    pub timestamp: i64,
    pub action: i32,
    pub description: String,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Emote {
    pub id: String,
    pub uuid: String,
    pub image_urls: Vec<String>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct EmoteChatEvent {
    pub message_id: i64,
    pub timestamp: i64,
    pub user: Option<User>,
    pub user_identity: Option<UserIdentity>,
    pub emotes: Vec<Emote>,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SubNotifyEvent {
    pub message_id: i64,
    pub timestamp: i64,
    pub user: Option<User>,
    pub sub_month: i64,
    pub subscribe_type: String,
    pub old_subscribe_status: String,
    pub subscribing_status: String,
    pub is_send: bool,
    pub is_custom: bool,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct BarrageEvent {
    pub message_id: i64,
    pub timestamp: i64,
    pub msg_type: i32,
    pub barrage_type: String,
    pub event_name: String,
    pub user: Option<User>,
    pub icon_urls: Vec<String>,
    pub content: String,
    pub current_grade: i32,
    pub gift_sub_count: i64,
    pub is_history: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DisconnectEvent {
    pub created_timestamp: i64,
}

impl DisconnectEvent {
    pub fn now() -> Self {
        Self {
            created_timestamp: Utc::now().timestamp(),
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct User {
    pub id: i64,
    pub username: String,
    pub nickname: String,
    pub profile_picture: Option<ProfilePicture>,
    pub extra_attributes: Option<ExtraAttributes>,
    pub badge: Option<BadgeAttributes>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct UserIdentity {
    pub is_gift_giver: bool,
    pub is_subscriber: bool,
    pub is_mutual_following: bool,
    pub is_follower: bool,
    pub is_moderator: bool,
    pub is_anchor: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ProfilePicture {
    pub urls: Vec<String>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ExtraAttributes {
    pub follow_role: i32,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct BadgeAttributes {
    pub badges: Vec<UserBadge>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct UserBadge {
    pub badge_type: String,
    pub name: String,
}

/// Gift icon URL container from `/webcast/gift/list/`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct GiftInfoIcon {
    pub url_list: Vec<String>,
}

/// Individual gift definition from `/webcast/gift/list/`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct GiftInfoItem {
    pub id: i64,
    pub name: String,
    pub diamond_count: i32,
    pub icon: GiftInfoIcon,
    pub image: GiftInfoIcon,
}

/// Room gift catalog response payload from `/webcast/gift/list/`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct GiftInfo {
    pub gifts: Vec<GiftInfoItem>,
}

/// Live room user record extracted from `SIGI_STATE` HTML state.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct LiveRoomUser {
    pub id: String,
    pub unique_id: String,
    pub nickname: String,
    pub room_id: String,
    pub status: i32,
}

/// Live room summary extracted from `SIGI_STATE` HTML state.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct LiveRoom {
    pub title: String,
    pub start_time: i64,
    pub status: i32,
    pub stream_id: String,
}

/// Combined live room & user state from `SIGI_STATE`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct LiveRoomUserInfo {
    #[serde(rename = "user")]
    pub live_room_user: Option<LiveRoomUser>,
    #[serde(rename = "liveRoom")]
    pub live_room: Option<LiveRoom>,
}

/// Room info subset returned by `/webcast/room/info/`.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct RoomInfo {
    pub id: i64,
    pub id_str: String,
    pub title: String,
    pub status: f64,
    pub user_count: i32,
    pub like_count: f64,
}
