//! Inline `prost::Message` definitions matching `gotiktoklive/proto/{webcast,data,enums}.proto`.
//!
//! Avoids a `prost-build` / `protoc` build dependency while preserving exact wire compatibility
//! with TikTok WebCast protobuf frames.

use std::collections::HashMap;

use prost::Message;

use crate::events::{
    BadgeAttributes, ExtraAttributes, ProfilePicture, User, UserBadge, UserIdentity,
};

#[derive(Clone, PartialEq, Message)]
pub struct WebcastPushFrame {
    #[prost(uint64, tag = "1")]
    pub seq_id: u64,
    #[prost(uint64, tag = "2")]
    pub log_id: u64,
    #[prost(uint64, tag = "3")]
    pub service: u64,
    #[prost(uint64, tag = "4")]
    pub method: u64,
    #[prost(map = "string, string", tag = "5")]
    pub headers: HashMap<String, String>,
    #[prost(string, tag = "6")]
    pub payload_encoding: String,
    #[prost(string, tag = "7")]
    pub payload_type: String,
    #[prost(bytes = "vec", tag = "8")]
    pub payload: Vec<u8>,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastResponse {
    #[prost(message, repeated, tag = "1")]
    pub messages: Vec<WebcastResponseMessage>,
    #[prost(string, tag = "2")]
    pub cursor: String,
    #[prost(int64, tag = "3")]
    pub fetch_interval: i64,
    #[prost(int64, tag = "4")]
    pub now: i64,
    #[prost(bytes = "vec", tag = "5")]
    pub internal_ext: Vec<u8>,
    #[prost(int32, tag = "6")]
    pub fetch_type: i32,
    #[prost(map = "string, string", tag = "7")]
    pub route_params_map: HashMap<String, String>,
    #[prost(int64, tag = "8")]
    pub heart_beat_duration: i64,
    #[prost(bool, tag = "9")]
    pub needs_ack: bool,
    #[prost(string, tag = "10")]
    pub push_server: String,
    #[prost(bool, tag = "11")]
    pub is_first: bool,
    #[prost(string, tag = "12")]
    pub history_comment_cursor: String,
    #[prost(bool, tag = "13")]
    pub history_no_more: bool,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastResponseMessage {
    #[prost(string, tag = "1")]
    pub method: String,
    #[prost(bytes = "vec", tag = "2")]
    pub payload: Vec<u8>,
    #[prost(int64, tag = "3")]
    pub msg_id: i64,
    #[prost(int32, tag = "4")]
    pub msg_type: i32,
    #[prost(int64, tag = "5")]
    pub offset: i64,
    #[prost(bool, tag = "6")]
    pub is_history: bool,
}

#[derive(Clone, PartialEq, Message)]
pub struct Common {
    #[prost(string, tag = "1")]
    pub method: String,
    #[prost(int64, tag = "2")]
    pub msg_id: i64,
    #[prost(int64, tag = "3")]
    pub room_id: i64,
    #[prost(int64, tag = "4")]
    pub create_time: i64,
    #[prost(message, optional, tag = "8")]
    pub display_text: Option<Text>,
}

#[derive(Clone, PartialEq, Message)]
pub struct Text {
    #[prost(string, tag = "1")]
    pub key: String,
    #[prost(string, tag = "2")]
    pub default_pattern: String,
    #[prost(message, repeated, tag = "4")]
    pub pieces_list: Vec<TextPiece>,
}

#[derive(Clone, PartialEq, Message)]
pub struct TextPiece {
    #[prost(string, tag = "11")]
    pub string_value: String,
    #[prost(message, optional, tag = "21")]
    pub user_value: Option<TextPieceUser>,
}

#[derive(Clone, PartialEq, Message)]
pub struct TextPieceUser {
    #[prost(message, optional, tag = "1")]
    pub user: Option<ProtoUser>,
    #[prost(bool, tag = "2")]
    pub with_colon: bool,
}

#[derive(Clone, PartialEq, Message)]
pub struct Image {
    #[prost(string, repeated, tag = "1")]
    pub url_list: Vec<String>,
}

#[derive(Clone, PartialEq, Message)]
pub struct BadgeStruct {
    #[prost(int32, tag = "1")]
    pub display_type: i32,
    #[prost(message, optional, tag = "20")]
    pub image: Option<ImageBadge>,
    #[prost(message, optional, tag = "21")]
    pub text: Option<TextBadge>,
    #[prost(message, optional, tag = "22")]
    pub str_badge: Option<StringBadge>,
    #[prost(message, optional, tag = "23")]
    pub combine: Option<CombineBadge>,
}

#[derive(Clone, PartialEq, Message)]
pub struct ImageBadge {
    #[prost(message, optional, tag = "2")]
    pub image: Option<Image>,
}

#[derive(Clone, PartialEq, Message)]
pub struct TextBadge {
    #[prost(string, tag = "3")]
    pub default_pattern: String,
}

#[derive(Clone, PartialEq, Message)]
pub struct StringBadge {
    #[prost(string, tag = "2")]
    pub str_value: String,
}

#[derive(Clone, PartialEq, Message)]
pub struct CombineBadge {
    #[prost(message, optional, tag = "2")]
    pub icon: Option<Image>,
    #[prost(message, optional, tag = "3")]
    pub text: Option<TextBadge>,
    #[prost(string, tag = "4")]
    pub str_value: String,
    #[prost(message, optional, tag = "7")]
    pub profile_card_panel: Option<ProfileCardPanel>,
}

#[derive(Clone, PartialEq, Message)]
pub struct ProfileCardPanel {
    #[prost(message, optional, tag = "4")]
    pub profile_content: Option<ProfileContent>,
}

#[derive(Clone, PartialEq, Message)]
pub struct ProfileContent {
    #[prost(message, optional, tag = "3")]
    pub number_config: Option<NumberConfig>,
}

#[derive(Clone, PartialEq, Message)]
pub struct NumberConfig {
    #[prost(int64, tag = "1")]
    pub number: i64,
}

#[derive(Clone, PartialEq, Message)]
pub struct GiftStruct {
    #[prost(message, optional, tag = "1")]
    pub image: Option<Image>,
    #[prost(string, tag = "2")]
    pub describe: String,
    #[prost(int64, tag = "5")]
    pub id: i64,
    #[prost(int32, tag = "11")]
    pub gift_type: i32,
    #[prost(int32, tag = "12")]
    pub diamond_count: i32,
    #[prost(string, tag = "16")]
    pub name: String,
    #[prost(message, optional, tag = "21")]
    pub icon: Option<Image>,
}

#[derive(Clone, PartialEq, Message)]
pub struct ProtoUser {
    #[prost(int64, tag = "1")]
    pub id: i64,
    #[prost(string, tag = "3")]
    pub nickname: String,
    #[prost(message, optional, tag = "9")]
    pub avatar_thumb: Option<Image>,
    #[prost(message, optional, tag = "10")]
    pub avatar_medium: Option<Image>,
    #[prost(message, optional, tag = "11")]
    pub avatar_large: Option<Image>,
    #[prost(string, tag = "38")]
    pub display_id: String,
    #[prost(int32, tag = "47")]
    pub user_role: i32,
    #[prost(message, repeated, tag = "64")]
    pub badge_list: Vec<BadgeStruct>,
    #[prost(message, optional, tag = "1012")]
    pub avatar_jpg: Option<Image>,
    #[prost(string, tag = "1028")]
    pub id_str: String,
}

#[derive(Clone, PartialEq, Message)]
pub struct ProtoUserIdentity {
    #[prost(bool, tag = "1")]
    pub is_gift_giver_of_anchor: bool,
    #[prost(bool, tag = "2")]
    pub is_subscriber_of_anchor: bool,
    #[prost(bool, tag = "3")]
    pub is_mutual_following_with_anchor: bool,
    #[prost(bool, tag = "4")]
    pub is_follower_of_anchor: bool,
    #[prost(bool, tag = "5")]
    pub is_moderator_of_anchor: bool,
    #[prost(bool, tag = "6")]
    pub is_anchor: bool,
}

#[derive(Clone, PartialEq, Message)]
pub struct ProtoEmote {
    #[prost(string, tag = "1")]
    pub emote_id: String,
    #[prost(message, optional, tag = "2")]
    pub image: Option<Image>,
    #[prost(string, tag = "4")]
    pub uuid: String,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastChatMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(message, optional, tag = "2")]
    pub user: Option<ProtoUser>,
    #[prost(string, tag = "3")]
    pub content: String,
    #[prost(message, optional, tag = "18")]
    pub user_identity: Option<ProtoUserIdentity>,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastGiftMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(int64, tag = "2")]
    pub gift_id: i64,
    #[prost(int32, tag = "5")]
    pub repeat_count: i32,
    #[prost(message, optional, tag = "7")]
    pub user: Option<ProtoUser>,
    #[prost(int32, tag = "9")]
    pub repeat_end: i32,
    #[prost(int64, tag = "11")]
    pub group_id: i64,
    #[prost(message, optional, tag = "15")]
    pub gift: Option<GiftStruct>,
    #[prost(message, optional, tag = "23")]
    pub user_gift_receiver: Option<UserGiftReceiver>,
    #[prost(message, optional, tag = "32")]
    pub user_identity: Option<ProtoUserIdentity>,
}

#[derive(Clone, PartialEq, Message)]
pub struct UserGiftReceiver {
    #[prost(int64, tag = "1")]
    pub user_id: i64,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastLikeMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(int32, tag = "2")]
    pub count: i32,
    #[prost(int32, tag = "3")]
    pub total: i32,
    #[prost(message, optional, tag = "5")]
    pub user: Option<ProtoUser>,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastSocialMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(message, optional, tag = "2")]
    pub user: Option<ProtoUser>,
    #[prost(int64, tag = "3")]
    pub share_type: i64,
    #[prost(int64, tag = "4")]
    pub action: i64,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastMemberMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(message, optional, tag = "2")]
    pub user: Option<ProtoUser>,
    #[prost(int32, tag = "3")]
    pub member_count: i32,
    #[prost(int32, tag = "10")]
    pub action: i32,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastRoomUserSeqMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(int64, tag = "3")]
    pub total: i64,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastControlMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(int32, tag = "2")]
    pub action: i32,
    #[prost(string, tag = "3")]
    pub tips: String,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastRoomMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(string, tag = "2")]
    pub content: String,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastRoomPinMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(bytes = "vec", tag = "2")]
    pub pinned_message: Vec<u8>,
    #[prost(string, tag = "30")]
    pub original_msg_type: String,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastEmoteChatMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(message, optional, tag = "2")]
    pub user: Option<ProtoUser>,
    #[prost(message, repeated, tag = "3")]
    pub emote_list: Vec<ProtoEmote>,
    #[prost(message, optional, tag = "5")]
    pub user_identity: Option<ProtoUserIdentity>,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastSubNotifyMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(message, optional, tag = "2")]
    pub user: Option<ProtoUser>,
    #[prost(int64, tag = "4")]
    pub sub_month: i64,
    #[prost(int32, tag = "5")]
    pub subscribe_type: i32,
    #[prost(int32, tag = "6")]
    pub old_subscribe_status: i32,
    #[prost(int32, tag = "8")]
    pub subscribing_status: i32,
    #[prost(bool, tag = "9")]
    pub is_send: bool,
    #[prost(bool, tag = "10")]
    pub is_custom: bool,
}

#[derive(Clone, PartialEq, Message)]
pub struct WebcastBarrageMessage {
    #[prost(message, optional, tag = "1")]
    pub common: Option<Common>,
    #[prost(message, optional, tag = "2")]
    pub event: Option<BarrageProtoEvent>,
    #[prost(int32, tag = "3")]
    pub msg_type: i32,
    #[prost(message, optional, tag = "4")]
    pub icon: Option<Image>,
    #[prost(message, optional, tag = "5")]
    pub content: Option<Text>,
    #[prost(message, optional, tag = "100")]
    pub user_grade_param: Option<BarrageTypeUserGradeParam>,
    #[prost(message, optional, tag = "101")]
    pub fans_level_param: Option<BarrageTypeFansLevelParam>,
    #[prost(message, optional, tag = "102")]
    pub subscribe_gift_param: Option<BarrageTypeSubscribeGiftParam>,
}

#[derive(Clone, PartialEq, Message)]
pub struct BarrageProtoEvent {
    #[prost(string, tag = "1")]
    pub event_name: String,
}

#[derive(Clone, PartialEq, Message)]
pub struct BarrageTypeUserGradeParam {
    #[prost(int32, tag = "1")]
    pub current_grade: i32,
    #[prost(message, optional, tag = "4")]
    pub user: Option<ProtoUser>,
}

#[derive(Clone, PartialEq, Message)]
pub struct BarrageTypeFansLevelParam {
    #[prost(int32, tag = "1")]
    pub current_grade: i32,
    #[prost(message, optional, tag = "4")]
    pub user: Option<ProtoUser>,
}

#[derive(Clone, PartialEq, Message)]
pub struct BarrageTypeSubscribeGiftParam {
    #[prost(int64, tag = "1")]
    pub gift_sub_count: i64,
    #[prost(bool, tag = "2")]
    pub show_gift_sub_count: bool,
}

pub(crate) fn badge_display_type_str(display_type: i32) -> &'static str {
    match display_type {
        1 => "BADGEDISPLAYTYPE_IMAGE",
        2 => "BADGEDISPLAYTYPE_TEXT",
        3 => "BADGEDISPLAYTYPE_STRING",
        4 => "BADGEDISPLAYTYPE_COMBINE",
        _ => "BADGEDISPLAYTYPE_UNKNOWN",
    }
}

pub(crate) fn control_action_str(action: i32) -> &'static str {
    match action {
        1 => "STREAM_PAUSED",
        2 => "STREAM_UNPAUSED",
        3 => "STREAM_ENDED",
        4 => "STREAM_ENDED_BAN",
        _ => "ControlActionUNKNOWN",
    }
}

pub(crate) fn member_action_str(action: i32) -> &'static str {
    match action {
        1 => "JOINED",
        3 => "SUBSCRIBED",
        _ => "UNKNOWN",
    }
}

pub(crate) fn barrage_type_str(msg_type: i32) -> &'static str {
    match msg_type {
        1 => "ECOMORDERING",
        2 => "ECOMBUYING",
        3 => "NORMAL",
        4 => "SUBSCRIBE",
        5 => "EVENTVIEW",
        6 => "EVENTREGISTERED",
        7 => "SUBSCRIBEGIFT",
        8 => "USERUPGRADE",
        9 => "GRADEUSERENTRANCENOTIFICATION",
        10 => "FANSLEVELUPGRADE",
        11 => "FANSLEVELENTRANCE",
        12 => "GAMEPARTNERSHIP",
        _ => "UNKNOWN",
    }
}

pub(crate) fn subscribe_type_str(v: i32) -> &'static str {
    match v {
        0 => "SUBSCRIBETYPE_ONCE",
        1 => "SUBSCRIBETYPE_AUTO",
        100 => "SUBSCRIBETYPE_DEFAULT",
        _ => "SUBSCRIBETYPE_UNKNOWN",
    }
}

pub(crate) fn old_subscribe_status_str(v: i32) -> &'static str {
    match v {
        0 => "OLDSUBSCRIBESTATUS_FIRST",
        1 => "OLDSUBSCRIBESTATUS_RESUB",
        2 => "OLDSUBSCRIBESTATUS_SUBINGRACEPERIOD",
        3 => "OLDSUBSCRIBESTATUS_SUBNOTINGRACEPERIOD",
        100 => "OLDSUBSCRIBESTATUS_DEFAULT",
        _ => "OLDSUBSCRIBESTATUS_UNKNOWN",
    }
}

pub(crate) fn subscribing_status_str(v: i32) -> &'static str {
    match v {
        1 => "SUBSCRIBINGSTATUS_ONCE",
        2 => "SUBSCRIBINGSTATUS_CIRCLE",
        3 => "SUBSCRIBINGSTATUS_CIRCLECANCEL",
        4 => "SUBSCRIBINGSTATUS_REFUND",
        5 => "SUBSCRIBINGSTATUS_INGRACEPERIOD",
        6 => "SUBSCRIBINGSTATUS_NOTINGRACEPERIOD",
        _ => "SUBSCRIBINGSTATUS_UNKNOWN",
    }
}

/// Formats a decoded `BadgeStruct` into a textproto-style representation matching
/// Go's `proto.String()` output so `extract_roles` handles both live protobuf and
/// synthetic `UserBadge` strings uniformly.
pub(crate) fn format_badge_struct(badge: &BadgeStruct) -> UserBadge {
    let dt = badge_display_type_str(badge.display_type);
    let mut parts = vec![format!("displayType:{dt}")];

    if let Some(img) = &badge.image {
        if let Some(image) = &img.image {
            for u in &image.url_list {
                parts.push(format!(r#"image:{{image:{{urlList:"{u}"}}}}"#));
            }
        }
    }
    if let Some(t) = &badge.text {
        parts.push(format!(
            r#"text:{{defaultPattern:"{}"}}"#,
            t.default_pattern
        ));
    }
    if let Some(s) = &badge.str_badge {
        if !s.str_value.is_empty() {
            parts.push(format!(r#"str:{{str:"{}"}}"#, s.str_value));
        }
    }
    if let Some(c) = &badge.combine {
        let mut inner = Vec::new();
        if let Some(icon) = &c.icon {
            let urls: Vec<String> = icon
                .url_list
                .iter()
                .map(|u| format!(r#"urlList:"{u}""#))
                .collect();
            if !urls.is_empty() {
                inner.push(format!("icon:{{{}}}", urls.join(" ")));
            }
        }
        if let Some(t) = &c.text {
            if !t.default_pattern.is_empty() {
                inner.push(format!(
                    r#"text:{{defaultPattern:"{}"}}"#,
                    t.default_pattern
                ));
            }
        }
        if !c.str_value.is_empty() {
            inner.push(format!(r#"str:"{}""#, c.str_value));
        }
        if let Some(panel) = &c.profile_card_panel {
            if let Some(content) = &panel.profile_content {
                if let Some(num) = &content.number_config {
                    inner.push(format!(
                        "profileCardPanel:{{profileContent:{{numberConfig:{{number:{}}}}}}}",
                        num.number
                    ));
                }
            }
        }
        parts.push(format!("combine:{{{}}}", inner.join(" ")));
    }

    UserBadge {
        badge_type: dt.to_string(),
        name: parts.join(" "),
    }
}

pub(crate) fn proto_user_to_user(u: Option<&ProtoUser>) -> Option<User> {
    let Some(u) = u else {
        return Some(User::default());
    };
    let username = if !u.display_id.is_empty() {
        u.display_id.clone()
    } else if !u.nickname.is_empty() {
        u.nickname.clone()
    } else {
        u.id_str.clone()
    };

    let avatar_urls = u
        .avatar_jpg
        .as_ref()
        .filter(|i| !i.url_list.is_empty())
        .or_else(|| u.avatar_large.as_ref().filter(|i| !i.url_list.is_empty()))
        .or_else(|| u.avatar_medium.as_ref().filter(|i| !i.url_list.is_empty()))
        .or_else(|| u.avatar_thumb.as_ref().filter(|i| !i.url_list.is_empty()))
        .map(|i| i.url_list.clone());

    let badge = if !u.badge_list.is_empty() {
        Some(BadgeAttributes {
            badges: u.badge_list.iter().map(format_badge_struct).collect(),
        })
    } else {
        None
    };

    Some(User {
        id: u.id,
        username,
        nickname: u.nickname.clone(),
        profile_picture: avatar_urls.map(|urls| ProfilePicture { urls }),
        extra_attributes: Some(ExtraAttributes {
            follow_role: u.user_role,
        }),
        badge,
    })
}

pub(crate) fn proto_identity_to_identity(
    ident: Option<&ProtoUserIdentity>,
) -> Option<UserIdentity> {
    ident.map(|uid| UserIdentity {
        is_gift_giver: uid.is_gift_giver_of_anchor,
        is_subscriber: uid.is_subscriber_of_anchor,
        is_mutual_following: uid.is_mutual_following_with_anchor,
        is_follower: uid.is_follower_of_anchor,
        is_moderator: uid.is_moderator_of_anchor,
        is_anchor: uid.is_anchor,
    })
}
