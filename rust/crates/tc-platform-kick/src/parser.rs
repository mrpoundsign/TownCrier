//! Pusher WebSocket frame and Kick emote parser.
//!
//! Ported from Go `pkg/platform/kick/parser.go`.

use std::collections::HashSet;

use chrono::{DateTime, Utc};
use once_cell::sync::Lazy;
use regex::Regex;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use tc_chat::{
    extract_mentions, normalize_hex_color, EmoteSpan, Event, EventKind, ModerationAction,
    ModerationEvent,
};

use crate::error::KickError;

static KICK_EMOTE_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"\[emote:([0-9]+):([^\]]+)\]").expect("valid kick emote regex"));

/// Inbound or outbound Pusher WebSocket protocol message.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct PusherEnvelope {
    #[serde(default)]
    pub event: String,
    #[serde(default)]
    pub data: Value,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub channel: String,
}

/// Protocol-level error frame (`"pusher:error"`) sent by the Pusher server.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("{}", if self.code != 0 { format!("pusher error {}: {}", self.code, self.message) } else { format!("pusher error: {}", self.message) })]
pub struct PusherError {
    pub code: i32,
    pub message: String,
}

impl PusherError {
    /// Reports whether the Pusher error code is in the 4000–4099 range,
    /// which Pusher defines as permanent application/configuration errors
    /// (such as 4001 retired app key).
    pub fn is_fatal(&self) -> bool {
        self.code >= 4000 && self.code < 4100
    }
}

/// Replaces Kick's inline `[emote:<id>:<name>]` tags with `<name>` and returns
/// char/rune-accurate `EmoteSpan`s so the sanitizer can strip or speak emotes cleanly.
pub fn parse_kick_emotes(raw: &str) -> (String, Vec<EmoteSpan>) {
    let mut caps_iter = KICK_EMOTE_REGEX.captures_iter(raw).peekable();
    if caps_iter.peek().is_none() {
        return (raw.to_string(), Vec::new());
    }

    let mut out = String::with_capacity(raw.len());
    let mut spans = Vec::new();
    let mut last_byte_idx = 0usize;
    let mut current_char_count = 0usize;

    for caps in caps_iter {
        let Some(full) = caps.get(0) else { continue };
        let emote_id = caps.get(1).map(|m| m.as_str()).unwrap_or("");
        let emote_name = caps.get(2).map(|m| m.as_str()).unwrap_or("");

        let prefix = &raw[last_byte_idx..full.start()];
        out.push_str(prefix);
        current_char_count += prefix.chars().count();

        let name_chars = emote_name.chars().count();
        let url = if !emote_id.is_empty() {
            format!("https://files.kick.com/emotes/{emote_id}/fullsize")
        } else {
            String::new()
        };

        spans.push(EmoteSpan {
            start: current_char_count,
            end: current_char_count + name_chars,
            id: emote_id.to_string(),
            name: emote_name.to_string(),
            url,
            ..Default::default()
        });

        out.push_str(emote_name);
        current_char_count += name_chars;
        last_byte_idx = full.end();
    }

    out.push_str(&raw[last_byte_idx..]);
    (out, spans)
}

/// Permissively parses a raw Pusher WebSocket JSON frame.
///
/// Returns `(Option<Event>, Option<ModerationEvent>, raw_event_name)`.
pub fn parse_pusher_frame(
    raw: &[u8],
) -> Result<(Option<Event>, Option<ModerationEvent>, String), KickError> {
    let env: PusherEnvelope = serde_json::from_slice(raw)?;

    if env.event == "pusher:error" {
        return match decode_permissive_data(&env.data) {
            Ok(payload) => Err(KickError::Pusher(PusherError {
                code: as_i32(payload.get("code")),
                message: as_string(payload.get("message")),
            })),
            Err(_) => Err(KickError::Pusher(PusherError {
                code: 0,
                message: env.data.to_string().trim().to_string(),
            })),
        };
    }

    if env.event.starts_with("pusher:") || env.event.starts_with("pusher_internal:") {
        return Ok((None, None, env.event));
    }

    let payload = decode_permissive_data(&env.data)?;
    let short_event = env.event.rsplit('\\').next().unwrap_or(&env.event);

    match short_event {
        "ChatMessageSentEvent" | "ChatMessageEvent" => {
            Ok((parse_chat_message(&payload), None, env.event))
        }
        "SubscriptionEvent" | "SubscriptionCreated" => {
            Ok((Some(parse_subscription(&payload)), None, env.event))
        }
        "GiftedSubscriptionsEvent"
        | "GiftedSubscriptions"
        | "LuckyUsersWhoGotGiftSubscriptionsEvent" => {
            Ok((Some(parse_gifted_subscriptions(&payload)), None, env.event))
        }
        "StreamHostEvent" | "StreamHosted" => Ok((parse_stream_host(&payload), None, env.event)),
        "FollowersUpdated" | "ChannelFollowEvent" | "FollowEvent" => {
            Ok((parse_follow(&payload), None, env.event))
        }
        "KicksGifted" | "GiftEvent" | "KicksGiftedEvent" => {
            Ok((Some(parse_kick_gift(&payload)), None, env.event))
        }
        "RewardRedeemedEvent" | "ChannelPointRedemptionEvent" | "RewardRedeemed" => {
            Ok((parse_kick_redemption(&payload), None, env.event))
        }
        "MessageDeletedEvent" => Ok((None, parse_message_deleted(&payload), env.event)),
        "UserBannedEvent" => Ok((None, parse_user_banned(&payload), env.event)),
        "ChatroomClearEvent" => Ok((
            None,
            Some(ModerationEvent {
                platform: "kick".to_string(),
                channel: String::new(),
                action: ModerationAction::ClearChat,
                target_message_id: String::new(),
                target_user_id: String::new(),
                timestamp: Utc::now(),
            }),
            env.event,
        )),
        _ => Ok((None, None, env.event)),
    }
}

/// Returns `Some(true)` if a Pusher event name signals a Kick livestream starting,
/// `Some(false)` if ending, or `None` otherwise.
pub fn parse_stream_state_event(raw_event: &str) -> Option<bool> {
    let short_event = raw_event.rsplit('\\').next().unwrap_or(raw_event);
    match short_event {
        "StreamerIsLive" | "StreamerIsLiveEvent" | "LivestreamCreated" => Some(true),
        "StopStreamBroadcast" | "StopStreamBroadcastEvent" | "LivestreamEnded" => Some(false),
        _ => None,
    }
}

fn decode_permissive_data(data: &Value) -> Result<Map<String, Value>, KickError> {
    match data {
        Value::Null => Ok(Map::new()),
        Value::Object(m) => Ok(m.clone()),
        Value::String(s) => {
            let trimmed = s.trim();
            if trimmed.is_empty() {
                return Ok(Map::new());
            }
            let parsed: Value = serde_json::from_str(trimmed)?;
            match parsed {
                Value::Object(m) => Ok(m),
                Value::Null => Ok(Map::new()),
                other => Err(KickError::Other(format!(
                    "expected JSON object in pusher data string, got {other}"
                ))),
            }
        }
        other => Err(KickError::Other(format!(
            "expected JSON object or string in pusher data, got {other}"
        ))),
    }
}

fn now_nanos() -> i128 {
    Utc::now().timestamp_nanos_opt().unwrap_or(0) as i128
}

fn parse_chat_message(m: &Map<String, Value>) -> Option<Event> {
    let msg_obj = as_map(m.get("message")).unwrap_or(m);
    let content = as_string(msg_obj.get("content")).trim().to_string();
    if content.is_empty() {
        return None;
    }

    let mut msg_id = as_string(msg_obj.get("id"));
    if msg_id.is_empty() {
        msg_id = format!("kick-msg-{}", now_nanos());
    }

    let empty_map = Map::new();
    let sender = as_map(m.get("sender"))
        .filter(|s| !s.is_empty())
        .or_else(|| as_map(msg_obj.get("sender")).filter(|s| !s.is_empty()))
        .or_else(|| as_map(m.get("user")))
        .unwrap_or(&empty_map);

    let mut user_id = as_string(sender.get("id"));
    let mut username = as_string(sender.get("username"))
        .trim()
        .trim_start_matches('@')
        .to_string();
    let slug = as_string(sender.get("slug"))
        .trim()
        .trim_start_matches('@')
        .to_string();
    if username.is_empty() {
        username = slug;
    }
    if user_id.is_empty() {
        user_id = username.to_lowercase();
    }

    let (roles, is_bot_signal) = extract_kick_roles_and_bot(sender);
    let (user_color, avatar_url) = extract_kick_user_color_and_avatar(sender);
    let (clean_text, spans) = parse_kick_emotes(&content);

    let mut msg_type = as_string(msg_obj.get("type")).trim().to_lowercase();
    if msg_type.is_empty() {
        msg_type = as_string(m.get("type")).trim().to_lowercase();
    }
    let meta = as_map(msg_obj.get("metadata"))
        .filter(|s| !s.is_empty())
        .or_else(|| as_map(m.get("metadata")))
        .unwrap_or(&empty_map);
    let orig_sender = as_map(meta.get("original_sender")).unwrap_or(&empty_map);
    let orig_msg = as_map(meta.get("original_message")).unwrap_or(&empty_map);
    let replies_to = as_map(msg_obj.get("replies_to"))
        .filter(|s| !s.is_empty())
        .or_else(|| as_map(m.get("replies_to")))
        .unwrap_or(&empty_map);
    let replies_to_sender = as_map(replies_to.get("sender")).unwrap_or(&empty_map);

    let is_reply = msg_type == "reply"
        || !orig_sender.is_empty()
        || !orig_msg.is_empty()
        || !replies_to.is_empty();
    let mut reply_to_user = String::new();
    if is_reply {
        for candidate in [
            orig_sender.get("username"),
            orig_sender.get("slug"),
            replies_to_sender.get("username"),
            replies_to_sender.get("slug"),
        ] {
            let trimmed = as_string(candidate)
                .trim()
                .trim_start_matches('@')
                .to_string();
            if !trimmed.is_empty() {
                reply_to_user = trimmed;
                break;
            }
        }
    }

    let mut timestamp = Utc::now();
    let created_str = as_string(msg_obj.get("created_at"));
    if !created_str.is_empty() {
        if let Ok(parsed_ts) = DateTime::parse_from_rfc3339(&created_str) {
            timestamp = parsed_ts.with_timezone(&Utc);
        }
    }

    let mentions = extract_mentions(&clean_text);

    Some(Event {
        id: msg_id,
        platform: "kick".to_string(),
        kind: EventKind::Message,
        timestamp,
        user_id,
        user_name: username.to_lowercase(),
        display_name: username,
        avatar_url,
        user_color,
        roles,
        is_bot_signal,
        is_reply,
        reply_to_user,
        mentions,
        text: clean_text,
        emote_spans: spans,
        ..Default::default()
    })
}

fn extract_kick_roles_and_bot(sender: &Map<String, Value>) -> (Vec<String>, bool) {
    let mut roles = Vec::new();
    let mut is_bot_signal = false;
    let mut seen: HashSet<&'static str> = HashSet::new();
    let mut add = |r: &'static str| {
        if seen.insert(r) {
            roles.push(r.to_string());
        }
    };

    let badges_raw = as_map(sender.get("identity"))
        .and_then(|id| id.get("badges"))
        .or_else(|| sender.get("badges"));

    if let Some(Value::Array(badge_slice)) = badges_raw {
        for item in badge_slice {
            if let Some(bm) = item.as_object() {
                let mut b_type = as_string(bm.get("type")).to_lowercase();
                if b_type.is_empty() {
                    b_type = as_string(bm.get("text")).to_lowercase();
                }
                match b_type.as_str() {
                    "broadcaster" | "owner" | "host" => add("broadcaster"),
                    "moderator" | "mod" => add("mod"),
                    "vip" => add("vip"),
                    "og" | "founder" => add("og"),
                    "subscriber" | "sub_gifter" => add("subscriber"),
                    "follower" => add("follower"),
                    "bot" => is_bot_signal = true,
                    _ => {}
                }
            }
        }
    }

    if sender.get("is_following").and_then(Value::as_bool) == Some(true)
        || !as_string(sender.get("following_since")).is_empty()
        || !as_string(sender.get("followed_at")).is_empty()
    {
        add("follower");
    }

    (roles, is_bot_signal)
}

fn extract_kick_user_color_and_avatar(sender: &Map<String, Value>) -> (String, String) {
    if sender.is_empty() {
        return (String::new(), String::new());
    }
    let identity = as_map(sender.get("identity"));
    let mut user_color = normalize_hex_color(&as_string(identity.and_then(|id| id.get("color"))));
    if user_color.is_empty() {
        user_color = normalize_hex_color(&as_string(sender.get("color")));
    }

    let mut candidates = vec![
        as_string(sender.get("profile_pic")),
        as_string(sender.get("profile_picture")),
        as_string(sender.get("avatar")),
    ];
    if let Some(u) = as_map(sender.get("user")) {
        candidates.push(as_string(u.get("profile_pic")));
        candidates.push(as_string(u.get("profile_picture")));
        candidates.push(as_string(u.get("avatar")));
    }

    let mut avatar_url = String::new();
    for c in candidates {
        let trimmed = c.trim();
        if trimmed.starts_with("https://") || trimmed.starts_with("http://") {
            avatar_url = trimmed.to_string();
            break;
        }
    }

    (user_color, avatar_url)
}

fn parse_subscription(m: &Map<String, Value>) -> Event {
    let mut username = as_string(m.get("username"))
        .trim()
        .trim_start_matches('@')
        .to_string();
    if username.is_empty() {
        if let Some(sub) = as_map(m.get("subscriber")) {
            username = as_string(sub.get("username"))
                .trim()
                .trim_start_matches('@')
                .to_string();
        }
    }
    if username.is_empty() {
        if let Some(user) = as_map(m.get("user")) {
            username = as_string(user.get("username"))
                .trim()
                .trim_start_matches('@')
                .to_string();
        }
    }
    if username.is_empty() {
        username = "Someone".to_string();
    }

    let mut months = as_i32(m.get("months"));
    if months <= 0 {
        months = 1;
    }
    let kind = if months > 1 {
        EventKind::Resub
    } else {
        EventKind::Sub
    };

    let msg_text = as_string(m.get("message")).trim().to_string();
    let (clean_text, spans) = parse_kick_emotes(&msg_text);
    let lower = username.to_lowercase();

    Event {
        id: format!("kick-sub-{lower}-{}", now_nanos()),
        platform: "kick".to_string(),
        kind,
        timestamp: Utc::now(),
        user_id: lower.clone(),
        user_name: lower,
        display_name: username,
        months,
        text: clean_text,
        emote_spans: spans,
        ..Default::default()
    }
}

fn parse_gifted_subscriptions(m: &Map<String, Value>) -> Event {
    let mut gifter = as_string(m.get("gifter_username"))
        .trim()
        .trim_start_matches('@')
        .to_string();
    if gifter.is_empty() {
        gifter = as_string(m.get("username"))
            .trim()
            .trim_start_matches('@')
            .to_string();
    }
    if gifter.is_empty() {
        gifter = "An anonymous gifter".to_string();
    }

    let mut recipient = String::new();
    let mut count = as_i32(m.get("count"));
    if let Some(Value::Array(list)) = m.get("gifted_usernames") {
        if count <= 0 {
            count = list.len() as i32;
        }
        let names: Vec<String> = list
            .iter()
            .map(|v| {
                as_string(Some(v))
                    .trim()
                    .trim_start_matches('@')
                    .to_string()
            })
            .filter(|n| !n.is_empty())
            .collect();
        if !names.is_empty() {
            recipient = names.join(", ");
        }
    }
    if count <= 0 {
        count = 1;
    }

    let lower = gifter.to_lowercase();
    Event {
        id: format!("kick-giftsub-{lower}-{}", now_nanos()),
        platform: "kick".to_string(),
        kind: EventKind::GiftSub,
        timestamp: Utc::now(),
        user_id: lower.clone(),
        user_name: lower,
        display_name: gifter,
        count,
        recipient,
        ..Default::default()
    }
}

fn parse_stream_host(m: &Map<String, Value>) -> Option<Event> {
    let mut host = as_string(m.get("host_username"))
        .trim()
        .trim_start_matches('@')
        .to_string();
    if host.is_empty() {
        host = as_string(m.get("username"))
            .trim()
            .trim_start_matches('@')
            .to_string();
    }
    if host.is_empty() {
        return None;
    }
    let mut viewers = as_i32(m.get("number_viewers"));
    if viewers <= 0 {
        viewers = as_i32(m.get("viewers_count"));
    }
    if viewers <= 0 {
        viewers = 1;
    }
    let lower = host.to_lowercase();

    Some(Event {
        id: format!("kick-host-{lower}-{}", now_nanos()),
        platform: "kick".to_string(),
        kind: EventKind::Raid,
        timestamp: Utc::now(),
        user_id: lower.clone(),
        user_name: lower,
        display_name: host,
        count: viewers,
        ..Default::default()
    })
}

fn parse_follow(m: &Map<String, Value>) -> Option<Event> {
    let mut username = as_string(m.get("username"))
        .trim()
        .trim_start_matches('@')
        .to_string();
    if username.is_empty() {
        if let Some(f) = as_map(m.get("follower")) {
            username = as_string(f.get("username"))
                .trim()
                .trim_start_matches('@')
                .to_string();
        }
    }
    if username.is_empty() {
        if let Some(u) = as_map(m.get("user")) {
            username = as_string(u.get("username"))
                .trim()
                .trim_start_matches('@')
                .to_string();
        }
    }
    if username.is_empty() {
        return None;
    }
    let lower = username.to_lowercase();

    Some(Event {
        id: format!("kick-follow-{lower}-{}", now_nanos()),
        platform: "kick".to_string(),
        kind: EventKind::Follow,
        timestamp: Utc::now(),
        user_id: lower.clone(),
        user_name: lower,
        display_name: username,
        ..Default::default()
    })
}

fn parse_kick_gift(m: &Map<String, Value>) -> Event {
    let empty_map = Map::new();
    let sender = as_map(m.get("sender"))
        .filter(|s| !s.is_empty())
        .or_else(|| as_map(m.get("user")))
        .unwrap_or(&empty_map);

    let mut username = as_string(sender.get("username"))
        .trim()
        .trim_start_matches('@')
        .to_string();
    if username.is_empty() {
        username = as_string(m.get("username"))
            .trim()
            .trim_start_matches('@')
            .to_string();
    }
    if username.is_empty() {
        username = as_string(m.get("sender_username"))
            .trim()
            .trim_start_matches('@')
            .to_string();
    }
    if username.is_empty() {
        username = "Someone".to_string();
    }

    let gift_map = as_map(m.get("gift"));
    let mut gift_name = as_string(gift_map.and_then(|g| g.get("name")))
        .trim()
        .to_string();
    if gift_name.is_empty() {
        gift_name = as_string(m.get("gift_name")).trim().to_string();
    }
    if gift_name.is_empty() {
        gift_name = "Kicks".to_string();
    }

    let mut amount = as_i32(gift_map.and_then(|g| g.get("amount")));
    if amount <= 0 {
        amount = as_i32(m.get("amount"));
    }
    if amount <= 0 {
        amount = as_i32(m.get("count"));
    }
    if amount <= 0 {
        amount = 1;
    }

    let msg_text = as_string(m.get("message")).trim().to_string();
    let (clean_text, spans) = parse_kick_emotes(&msg_text);
    let (user_color, avatar_url) = extract_kick_user_color_and_avatar(sender);
    let lower = username.to_lowercase();

    Event {
        id: format!("kick-gift-{lower}-{}", now_nanos()),
        platform: "kick".to_string(),
        kind: EventKind::Gift,
        timestamp: Utc::now(),
        user_id: lower.clone(),
        user_name: lower,
        display_name: username,
        avatar_url,
        user_color,
        count: amount,
        unit_amount: 1.0,
        amount: amount as f64,
        currency: "kicks".to_string(),
        item_name: gift_name.clone(),
        reward_title: gift_name,
        text: clean_text,
        emote_spans: spans,
        ..Default::default()
    }
}

fn parse_kick_redemption(m: &Map<String, Value>) -> Option<Event> {
    let mut username = as_string(as_map(m.get("user")).and_then(|u| u.get("username")))
        .trim()
        .trim_start_matches('@')
        .to_string();
    if username.is_empty() {
        username = as_string(m.get("username"))
            .trim()
            .trim_start_matches('@')
            .to_string();
    }
    if username.is_empty() {
        return None;
    }

    let reward_map = as_map(m.get("reward"));
    let mut reward_title = as_string(reward_map.and_then(|r| r.get("title")))
        .trim()
        .to_string();
    if reward_title.is_empty() {
        reward_title = as_string(m.get("reward_title")).trim().to_string();
    }
    if reward_title.is_empty() {
        reward_title = as_string(m.get("title")).trim().to_string();
    }
    if reward_title.is_empty() {
        reward_title = "Channel Reward".to_string();
    }

    let mut reward_id = as_string(reward_map.and_then(|r| r.get("id")))
        .trim()
        .to_string();
    if reward_id.is_empty() {
        reward_id = as_string(m.get("reward_id")).trim().to_string();
    }

    let mut cost = as_i32(reward_map.and_then(|r| r.get("cost")));
    if cost <= 0 {
        cost = as_i32(m.get("cost"));
    }

    let mut user_input = as_string(m.get("user_input")).trim().to_string();
    if user_input.is_empty() {
        user_input = as_string(m.get("message")).trim().to_string();
    }
    let (clean_text, spans) = parse_kick_emotes(&user_input);

    let lower = username.to_lowercase();
    let mut id = as_string(m.get("id")).trim().to_string();
    if id.is_empty() {
        id = format!("kick-redemption-{lower}-{}", now_nanos());
    }

    Some(Event {
        id,
        platform: "kick".to_string(),
        kind: EventKind::Redemption,
        timestamp: Utc::now(),
        user_id: lower.clone(),
        user_name: lower,
        display_name: username,
        text: clean_text,
        emote_spans: spans,
        amount: cost as f64,
        currency: "points".to_string(),
        reward_id,
        reward_title,
        ..Default::default()
    })
}

fn parse_message_deleted(m: &Map<String, Value>) -> Option<ModerationEvent> {
    let mut target_id = as_string(as_map(m.get("message")).and_then(|msg| msg.get("id")));
    if target_id.is_empty() {
        target_id = as_string(m.get("message_id"));
    }
    if target_id.is_empty() {
        target_id = as_string(m.get("id"));
    }
    if target_id.is_empty() {
        return None;
    }

    Some(ModerationEvent {
        platform: "kick".to_string(),
        channel: String::new(),
        action: ModerationAction::DeleteMessage,
        target_message_id: target_id,
        target_user_id: String::new(),
        timestamp: Utc::now(),
    })
}

fn parse_user_banned(m: &Map<String, Value>) -> Option<ModerationEvent> {
    let user_map = as_map(m.get("user"));
    let mut target_user = as_string(user_map.and_then(|u| u.get("id")));
    if target_user.is_empty() {
        target_user = as_string(user_map.and_then(|u| u.get("username"))).to_lowercase();
    }
    if target_user.is_empty() {
        target_user = as_string(m.get("user_id"));
    }
    if target_user.is_empty() {
        return None;
    }

    Some(ModerationEvent {
        platform: "kick".to_string(),
        channel: String::new(),
        action: ModerationAction::BanUser,
        target_message_id: String::new(),
        target_user_id: target_user,
        timestamp: Utc::now(),
    })
}

pub(crate) fn as_map(v: Option<&Value>) -> Option<&Map<String, Value>> {
    v.and_then(Value::as_object)
}

pub(crate) fn as_string(v: Option<&Value>) -> String {
    match v {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Number(n)) => {
            if let Some(i) = n.as_i64() {
                i.to_string()
            } else if let Some(u) = n.as_u64() {
                u.to_string()
            } else if let Some(f) = n.as_f64() {
                if f == (f as i64) as f64 {
                    (f as i64).to_string()
                } else {
                    f.to_string()
                }
            } else {
                String::new()
            }
        }
        _ => String::new(),
    }
}

pub(crate) fn as_i64(v: Option<&Value>) -> i64 {
    match v {
        Some(Value::Number(n)) => n
            .as_i64()
            .or_else(|| n.as_u64().map(|u| u as i64))
            .or_else(|| n.as_f64().map(|f| f as i64))
            .unwrap_or(0),
        Some(Value::String(s)) => s.trim().parse::<i64>().unwrap_or(0),
        _ => 0,
    }
}

pub(crate) fn as_i32(v: Option<&Value>) -> i32 {
    as_i64(v) as i32
}
