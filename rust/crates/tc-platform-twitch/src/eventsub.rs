//! Twitch EventSub WebSocket client, notification parsers, live stream checks,
//! follower checks with TTL cache, and subscription management.
//!
//! Ported from Go `pkg/platform/twitch/eventsub.go`.

use std::collections::{HashMap, HashSet};
use std::time::Duration;

use chrono::{DateTime, Utc};
use futures_util::StreamExt;
use serde::Deserialize;
use serde_json::{json, Value};
use tc_chat::{
    extract_mentions, normalize_hex_color, shift_emote_spans, strip_ctcp_action, EmoteSpan, Event,
    EventKind, ModerationAction, ModerationEvent,
};
use tokio::sync::watch;
use tokio_tungstenite::connect_async;
use tokio_tungstenite::tungstenite::Message as WsMessage;
use tracing::{info, warn};

use crate::actions::do_helix_request_with_retry;
use crate::cheermotes::{resolve_cheermote, split_cheermote_token, CheermoteCatalog};
use crate::connector::{
    clean_channel_name, format_twitch_sub_plan, ConnectionStatus, Connector, ConnectorState,
    FollowerCacheEntry,
};
use crate::moderation::{parse_automod_event, truncate_512, urlencode};
use crate::TwitchError;

pub const DEFAULT_EVENT_SUB_WS_URL: &str = "wss://eventsub.wss.twitch.tv/ws";
pub const DEFAULT_HELIX_BASE_URL: &str = "https://api.twitch.tv/helix";
pub const DEFAULT_OAUTH_VALIDATE_URL: &str = "https://id.twitch.tv/oauth2/validate";
pub const DEFAULT_TWITCH_GQL_URL: &str = "https://gql.twitch.tv/gql";
pub const DEFAULT_LIVE_POLL_INTERVAL: Duration = Duration::from_secs(30);
pub const DEFAULT_FOLLOWER_CACHE_TTL: Duration = Duration::from_secs(30 * 60);
const DEFAULT_EVENT_SUB_KEEPALIVE_GRACE: Duration = Duration::from_secs(15);

#[derive(Default, Deserialize)]
struct EventSubEnvelope {
    #[serde(default)]
    metadata: EventSubMetadata,
    #[serde(default)]
    payload: Value,
}

#[derive(Default, Deserialize)]
struct EventSubMetadata {
    #[serde(default)]
    message_id: String,
    #[serde(default)]
    message_type: String,
    #[serde(default)]
    subscription_type: String,
}

#[derive(Default, Deserialize)]
struct EventSubWelcomePayload {
    #[serde(default)]
    session: EventSubSession,
}

#[derive(Default, Deserialize)]
struct EventSubSession {
    #[serde(default)]
    id: String,
    #[serde(default)]
    keepalive_timeout_seconds: i64,
    #[serde(default)]
    reconnect_url: String,
}

#[derive(Default, Deserialize)]
struct EventSubNotificationPayload {
    #[serde(default)]
    subscription: EventSubSubscriptionRef,
    #[serde(default)]
    event: Value,
}

#[derive(Default, Deserialize)]
struct EventSubSubscriptionRef {
    #[serde(default, rename = "type")]
    sub_type: String,
}

#[derive(Default, Deserialize)]
struct EventSubBadge {
    #[serde(default)]
    set_id: String,
}

#[derive(Default, Deserialize)]
struct EventSubMessageFragment {
    #[serde(default, rename = "type")]
    frag_type: String,
    #[serde(default)]
    text: String,
    #[serde(default)]
    emote: Option<EventSubEmoteFrag>,
    #[serde(default)]
    cheermote: Option<EventSubCheermoteFrag>,
    #[serde(default)]
    mention: Option<EventSubMentionFrag>,
}

#[derive(Default, Deserialize)]
struct EventSubEmoteFrag {
    #[serde(default)]
    id: String,
    #[serde(default)]
    owner_id: String,
}

#[derive(Default, Deserialize)]
struct EventSubCheermoteFrag {
    #[serde(default)]
    prefix: String,
    #[serde(default)]
    bits: i32,
}

#[derive(Default, Deserialize)]
struct EventSubMentionFrag {
    #[serde(default)]
    user_login: String,
    #[serde(default)]
    user_name: String,
}

#[derive(Default, Deserialize)]
struct EventSubMessageBody {
    #[serde(default)]
    text: String,
    #[serde(default)]
    fragments: Vec<EventSubMessageFragment>,
}

#[derive(Default, Clone, Copy)]
pub(crate) struct EventSubParseOptions {
    pub skip_chat_highlighted: bool,
    pub skip_chat_power_up: bool,
    pub skip_auto_redemption_power_up: bool,
}

/// Parses a Twitch EventSub moderation notification payload into a [`ModerationEvent`].
pub fn parse_event_sub_moderation(
    sub_type: &str,
    event_raw: &Value,
    fallback_channel: &str,
) -> Result<Option<ModerationEvent>, TwitchError> {
    match sub_type {
        "channel.chat.message_delete" => {
            #[derive(Default, Deserialize)]
            struct Payload {
                #[serde(default)]
                broadcaster_user_login: String,
                #[serde(default)]
                message_id: String,
            }
            let de: Payload = serde_json::from_value(event_raw.clone())?;
            let msg_id = de.message_id.trim();
            if msg_id.is_empty() {
                return Ok(None);
            }
            let ch = fallback_or_clean(&de.broadcaster_user_login, fallback_channel);
            Ok(Some(ModerationEvent {
                platform: "twitch".into(),
                channel: ch,
                action: ModerationAction::DeleteMessage,
                target_message_id: msg_id.to_string(),
                target_user_id: String::new(),
                timestamp: Utc::now(),
            }))
        }
        "channel.chat.clear_user_messages" => {
            #[derive(Default, Deserialize)]
            struct Payload {
                #[serde(default)]
                broadcaster_user_login: String,
                #[serde(default)]
                target_user_id: String,
                #[serde(default)]
                target_user_login: String,
            }
            let ce: Payload = serde_json::from_value(event_raw.clone())?;
            let target = {
                let l = ce.target_user_login.trim().to_ascii_lowercase();
                if l.is_empty() {
                    ce.target_user_id.trim().to_string()
                } else {
                    l
                }
            };
            if target.is_empty() {
                return Ok(None);
            }
            let ch = fallback_or_clean(&ce.broadcaster_user_login, fallback_channel);
            Ok(Some(ModerationEvent {
                platform: "twitch".into(),
                channel: ch,
                action: ModerationAction::BanUser,
                target_message_id: String::new(),
                target_user_id: target,
                timestamp: Utc::now(),
            }))
        }
        "channel.chat.clear" => {
            #[derive(Default, Deserialize)]
            struct Payload {
                #[serde(default)]
                broadcaster_user_login: String,
            }
            let cle: Payload = serde_json::from_value(event_raw.clone())?;
            let ch = fallback_or_clean(&cle.broadcaster_user_login, fallback_channel);
            Ok(Some(ModerationEvent {
                platform: "twitch".into(),
                channel: ch,
                action: ModerationAction::ClearChat,
                target_message_id: String::new(),
                target_user_id: String::new(),
                timestamp: Utc::now(),
            }))
        }
        _ => Ok(None),
    }
}

/// Parses a Twitch EventSub notification payload into a normalized [`tc_chat::Event`].
pub fn parse_event_sub_notification(
    sub_type: &str,
    msg_id: &str,
    event_raw: &Value,
    fallback_channel: &str,
) -> Result<Option<Event>, TwitchError> {
    parse_event_sub_notification_with_options(
        sub_type,
        msg_id,
        event_raw,
        fallback_channel,
        None,
        EventSubParseOptions::default(),
    )
}

pub(crate) fn parse_event_sub_notification_with_options(
    sub_type: &str,
    msg_id: &str,
    event_raw: &Value,
    fallback_channel: &str,
    catalog: Option<&CheermoteCatalog>,
    opts: EventSubParseOptions,
) -> Result<Option<Event>, TwitchError> {
    match sub_type {
        "channel.follow" => {
            #[derive(Default, Deserialize)]
            struct FollowEvent {
                #[serde(default)]
                user_id: String,
                #[serde(default)]
                user_login: String,
                #[serde(default)]
                user_name: String,
                #[serde(default)]
                broadcaster_user_login: String,
                #[serde(default)]
                followed_at: String,
            }
            let fe: FollowEvent = serde_json::from_value(event_raw.clone())?;
            let user_login = fe.user_login.trim().to_ascii_lowercase();
            if user_login.is_empty() {
                return Ok(None);
            }
            let display_name = non_empty_or(&fe.user_name, &user_login);
            let ch = fallback_or_clean(&fe.broadcaster_user_login, fallback_channel);
            let ts = parse_rfc3339_or_now(&fe.followed_at);
            let id = if msg_id.is_empty() {
                format!(
                    "twitch-follow-{user_login}-{}",
                    ts.timestamp_nanos_opt().unwrap_or(0)
                )
            } else {
                msg_id.to_string()
            };
            Ok(Some(Event {
                id,
                platform: "twitch".into(),
                channel: ch,
                kind: EventKind::Follow,
                timestamp: ts,
                user_id: fe.user_id,
                user_name: user_login,
                display_name,
                roles: vec!["follower".into()],
                ..Default::default()
            }))
        }
        "channel.channel_points_custom_reward_redemption.add" => {
            #[derive(Default, Deserialize)]
            struct Reward {
                #[serde(default)]
                id: String,
                #[serde(default)]
                title: String,
                #[serde(default)]
                cost: i32,
            }
            #[derive(Default, Deserialize)]
            struct RedemptionEvent {
                #[serde(default)]
                id: String,
                #[serde(default)]
                broadcaster_user_login: String,
                #[serde(default)]
                user_id: String,
                #[serde(default)]
                user_login: String,
                #[serde(default)]
                user_name: String,
                #[serde(default)]
                user_input: String,
                #[serde(default)]
                redeemed_at: String,
                #[serde(default)]
                reward: Reward,
            }
            let re: RedemptionEvent = serde_json::from_value(event_raw.clone())?;
            let user_login = re.user_login.trim().to_ascii_lowercase();
            if user_login.is_empty() {
                return Ok(None);
            }
            let display_name = non_empty_or(&re.user_name, &user_login);
            let ch = fallback_or_clean(&re.broadcaster_user_login, fallback_channel);
            let ts = parse_rfc3339_or_now(&re.redeemed_at);
            let id = if !re.id.is_empty() {
                re.id
            } else if !msg_id.is_empty() {
                msg_id.to_string()
            } else {
                format!(
                    "twitch-redemption-{user_login}-{}",
                    ts.timestamp_nanos_opt().unwrap_or(0)
                )
            };
            Ok(Some(Event {
                id,
                platform: "twitch".into(),
                channel: ch,
                kind: EventKind::Redemption,
                timestamp: ts,
                user_id: re.user_id,
                user_name: user_login,
                display_name,
                text: re.user_input.trim().to_string(),
                amount: re.reward.cost as f64,
                currency: "points".into(),
                reward_id: re.reward.id.trim().to_string(),
                reward_title: re.reward.title.trim().to_string(),
                ..Default::default()
            }))
        }
        "channel.channel_points_automatic_reward_redemption.add" => {
            parse_automatic_redemption_event(msg_id, event_raw, fallback_channel, catalog, opts)
        }
        "channel.bits.use" => parse_bits_use_event(msg_id, event_raw, fallback_channel, catalog),
        "channel.chat.notification" => {
            parse_chat_notification_event(msg_id, event_raw, fallback_channel, catalog)
        }
        "channel.chat.message" => parse_chat_message_event_with_options(
            msg_id,
            event_raw,
            fallback_channel,
            catalog,
            opts,
        ),
        "channel.raid" => {
            #[derive(Default, Deserialize)]
            struct RaidEvent {
                #[serde(default)]
                from_broadcaster_user_login: String,
                #[serde(default)]
                to_broadcaster_user_id: String,
                #[serde(default)]
                to_broadcaster_user_login: String,
                #[serde(default)]
                to_broadcaster_user_name: String,
                #[serde(default)]
                viewers: i32,
            }
            let re: RaidEvent = serde_json::from_value(event_raw.clone())?;
            let to_login = re.to_broadcaster_user_login.trim().to_ascii_lowercase();
            let to_name = non_empty_or(&re.to_broadcaster_user_name, &to_login);
            if to_name.is_empty() {
                return Ok(None);
            }
            let ch = fallback_or_clean(&re.from_broadcaster_user_login, fallback_channel);
            let id = if msg_id.is_empty() {
                format!(
                    "twitch-outgoing-raid-{to_login}-{}",
                    Utc::now().timestamp_nanos_opt().unwrap_or(0)
                )
            } else {
                msg_id.to_string()
            };
            Ok(Some(Event {
                id,
                platform: "twitch".into(),
                channel: ch,
                kind: EventKind::OutgoingRaid,
                timestamp: Utc::now(),
                user_id: re.to_broadcaster_user_id.trim().to_string(),
                user_name: to_login,
                display_name: to_name.clone(),
                count: re.viewers,
                text: format!("raided {to_name} with {} viewers!", re.viewers),
                ..Default::default()
            }))
        }
        _ => Ok(None),
    }
}

fn format_twitch_power_up_or_reward_title(raw_type: &str) -> String {
    match raw_type.trim().to_ascii_lowercase().as_str() {
        "celebration" => "On-Screen Celebration".into(),
        "gigantify_an_emote" => "Gigantified Emote".into(),
        "message_effect" => "Message Effects".into(),
        "combo" => "Bits Combo".into(),
        "send_highlighted_message" => "Highlight My Message".into(),
        "single_message_bypass_sub_mode" => "Send a Message in Sub-Only Mode".into(),
        "random_sub_emote_unlock" => "Unlock a Random Sub Emote".into(),
        "chosen_sub_emote_unlock" => "Choose an Emote to Unlock".into(),
        "chosen_modified_sub_emote_unlock" => "Modify a Single Emote".into(),
        "" => String::new(),
        other => other
            .split('_')
            .filter(|p| !p.is_empty())
            .map(|p| {
                let mut chars = p.chars();
                match chars.next() {
                    Some(first) => {
                        let mut s = first.to_uppercase().to_string();
                        s.push_str(&chars.as_str().to_lowercase());
                        s
                    }
                    None => String::new(),
                }
            })
            .collect::<Vec<_>>()
            .join(" "),
    }
}

fn parse_bits_use_event(
    msg_id: &str,
    event_raw: &Value,
    fallback_channel: &str,
    catalog: Option<&CheermoteCatalog>,
) -> Result<Option<Event>, TwitchError> {
    #[derive(Default, Deserialize)]
    struct PowerUp {
        #[serde(default, rename = "type")]
        pu_type: String,
    }
    #[derive(Default, Deserialize)]
    struct BitsUseEvent {
        #[serde(default)]
        broadcaster_user_login: String,
        #[serde(default)]
        user_id: String,
        #[serde(default)]
        user_login: String,
        #[serde(default)]
        user_name: String,
        #[serde(default)]
        bits: i32,
        #[serde(default, rename = "type")]
        use_type: String,
        #[serde(default)]
        message: Option<EventSubMessageBody>,
        #[serde(default)]
        power_up: Option<PowerUp>,
    }
    let be: BitsUseEvent = serde_json::from_value(event_raw.clone())?;
    let use_type = be.use_type.trim().to_ascii_lowercase();
    if use_type.is_empty() || use_type == "cheer" {
        return Ok(None);
    }

    let user_login = be.user_login.trim().to_ascii_lowercase();
    if user_login.is_empty() {
        return Ok(None);
    }
    let display_name = non_empty_or(&be.user_name, &user_login);
    let ch = fallback_or_clean(&be.broadcaster_user_login, fallback_channel);

    let name = match use_type.as_str() {
        "power_up" => {
            let n = be
                .power_up
                .as_ref()
                .map(|pu| format_twitch_power_up_or_reward_title(&pu.pu_type))
                .unwrap_or_default();
            if n.is_empty() {
                "Bits Power-Up".to_string()
            } else {
                n
            }
        }
        "combo" => "Bits Combo".to_string(),
        other => {
            let n = format_twitch_power_up_or_reward_title(other);
            if n.is_empty() {
                "Bits Power-Up".to_string()
            } else {
                n
            }
        }
    };

    let (text, emote_spans) = match be.message {
        Some(m) => parse_trimmed_event_sub_message(&m.text, &m.fragments, catalog),
        None => (String::new(), Vec::new()),
    };
    let id = {
        let m = msg_id.trim();
        if m.is_empty() {
            format!(
                "twitch-bitsuse-{user_login}-{}",
                Utc::now().timestamp_nanos_opt().unwrap_or(0)
            )
        } else {
            m.to_string()
        }
    };

    Ok(Some(Event {
        id,
        platform: "twitch".into(),
        channel: ch,
        kind: EventKind::Cheer,
        timestamp: Utc::now(),
        user_id: be.user_id.trim().to_string(),
        user_name: user_login,
        display_name,
        text,
        emote_spans,
        amount: be.bits as f64,
        unit_amount: 1.0,
        currency: "bits".into(),
        count: be.bits,
        item_name: name.clone(),
        reward_title: name,
        ..Default::default()
    }))
}

fn parse_automatic_redemption_event(
    msg_id: &str,
    event_raw: &Value,
    fallback_channel: &str,
    catalog: Option<&CheermoteCatalog>,
    opts: EventSubParseOptions,
) -> Result<Option<Event>, TwitchError> {
    #[derive(Default, Deserialize)]
    struct AutoReward {
        #[serde(default, rename = "type")]
        reward_type: String,
        #[serde(default)]
        channel_points: i32,
        #[serde(default)]
        cost: i32,
    }
    #[derive(Default, Deserialize)]
    struct AutoRedemptionEvent {
        #[serde(default)]
        id: String,
        #[serde(default)]
        broadcaster_user_login: String,
        #[serde(default)]
        user_id: String,
        #[serde(default)]
        user_login: String,
        #[serde(default)]
        user_name: String,
        #[serde(default)]
        user_input: String,
        #[serde(default)]
        redeemed_at: String,
        #[serde(default)]
        message: Option<EventSubMessageBody>,
        #[serde(default)]
        reward: AutoReward,
    }
    let ae: AutoRedemptionEvent = serde_json::from_value(event_raw.clone())?;
    let reward_type = ae.reward.reward_type.trim().to_ascii_lowercase();
    let cost = if ae.reward.channel_points > 0 {
        ae.reward.channel_points
    } else {
        ae.reward.cost
    };
    if opts.skip_auto_redemption_power_up
        && cost == 0
        && matches!(
            reward_type.as_str(),
            "celebration" | "gigantify_an_emote" | "message_effect"
        )
    {
        return Ok(None);
    }

    let user_login = ae.user_login.trim().to_ascii_lowercase();
    if user_login.is_empty() {
        return Ok(None);
    }
    let display_name = non_empty_or(&ae.user_name, &user_login);
    let ch = fallback_or_clean(&ae.broadcaster_user_login, fallback_channel);
    let ts = parse_rfc3339_or_now(&ae.redeemed_at);

    let title = {
        let t = format_twitch_power_up_or_reward_title(&reward_type);
        if t.is_empty() {
            "Automatic Reward".to_string()
        } else {
            t
        }
    };
    let mut text = ae.user_input.trim().to_string();
    let mut emotes = Vec::new();
    if let Some(m) = ae.message {
        let (msg_text, msg_emotes) =
            parse_trimmed_event_sub_message(&m.text, &m.fragments, catalog);
        if text.is_empty() {
            text = msg_text;
            emotes = msg_emotes;
        } else if text == msg_text {
            emotes = msg_emotes;
        }
    }

    let id = {
        let a = ae.id.trim();
        let m = msg_id.trim();
        if !a.is_empty() {
            a.to_string()
        } else if !m.is_empty() {
            m.to_string()
        } else {
            format!(
                "twitch-autoredemp-{user_login}-{}",
                ts.timestamp_nanos_opt().unwrap_or(0)
            )
        }
    };

    Ok(Some(Event {
        id,
        platform: "twitch".into(),
        channel: ch,
        kind: EventKind::Redemption,
        timestamp: ts,
        user_id: ae.user_id.trim().to_string(),
        user_name: user_login,
        display_name,
        text,
        emote_spans: emotes,
        amount: cost as f64,
        currency: "points".into(),
        item_name: title.clone(),
        reward_id: reward_type,
        reward_title: title,
        ..Default::default()
    }))
}

fn parse_trimmed_event_sub_message(
    raw_msg_text: &str,
    fragments: &[EventSubMessageFragment],
    catalog: Option<&CheermoteCatalog>,
) -> (String, Vec<EmoteSpan>) {
    let trimmed_text = raw_msg_text.trim().to_string();
    let (mut emotes, _) = parse_event_sub_fragments(fragments, catalog);
    if !emotes.is_empty() {
        let lead_trimmed = raw_msg_text.chars().count() - raw_msg_text.trim_start().chars().count();
        let text_rune_len = trimmed_text.chars().count();
        emotes = emotes
            .into_iter()
            .filter_map(|mut sp| {
                let start = sp.start as isize - lead_trimmed as isize;
                let end = sp.end as isize - lead_trimmed as isize;
                if start >= 0 && (end as usize) <= text_rune_len && start < end {
                    sp.start = start as usize;
                    sp.end = end as usize;
                    Some(sp)
                } else {
                    None
                }
            })
            .collect();
    }
    (trimmed_text, emotes)
}

fn parse_event_sub_fragments(
    fragments: &[EventSubMessageFragment],
    catalog: Option<&CheermoteCatalog>,
) -> (Vec<EmoteSpan>, Vec<String>) {
    let mut emotes = Vec::new();
    let mut mentions = Vec::new();
    let mut rune_offset = 0;

    for frag in fragments {
        let frag_len = frag.text.chars().count();
        match frag.frag_type.as_str() {
            "emote" => {
                if let Some(ref em) = frag.emote {
                    if frag_len > 0 {
                        let em_id = em.id.trim().to_string();
                        let img_url = if em_id.is_empty() {
                            String::new()
                        } else {
                            format!(
                                "https://static-cdn.jtvnw.net/emoticons/v2/{em_id}/default/dark/1.0"
                            )
                        };
                        emotes.push(EmoteSpan {
                            start: rune_offset,
                            end: rune_offset + frag_len,
                            id: em_id,
                            name: frag.text.clone(),
                            owner_id: em.owner_id.trim().to_string(),
                            url: img_url,
                            bits: 0,
                            color: String::new(),
                        });
                    }
                }
            }
            "cheermote" => {
                if let Some(ref cm) = frag.cheermote {
                    if frag_len > 0 {
                        let mut prefix = cm.prefix.trim().to_string();
                        let mut bits = cm.bits;
                        if prefix.is_empty() && !frag.text.is_empty() {
                            if let Some((p, b)) = split_cheermote_token(frag.text.trim()) {
                                prefix = p.to_string();
                                if bits <= 0 {
                                    bits = b;
                                }
                            }
                        }
                        if bits > 0 {
                            let (img_url, col) = resolve_cheermote(catalog, &prefix, bits)
                                .or_else(|| resolve_cheermote(catalog, "cheer", bits))
                                .unwrap_or_default();
                            if prefix.is_empty() {
                                prefix = "cheer".to_string();
                            }
                            emotes.push(EmoteSpan {
                                start: rune_offset,
                                end: rune_offset + frag_len,
                                id: format!("cheermote:{}", prefix.to_ascii_lowercase()),
                                name: frag.text.clone(),
                                owner_id: String::new(),
                                url: img_url,
                                bits,
                                color: col,
                            });
                        }
                    }
                }
            }
            "mention" => {
                if let Some(ref m) = frag.mention {
                    let login = m.user_login.trim();
                    let name = if login.is_empty() {
                        m.user_name.trim()
                    } else {
                        login
                    };
                    if !name.is_empty() {
                        mentions.push(name.to_string());
                    }
                }
            }
            _ => {}
        }
        rune_offset += frag_len;
    }

    (emotes, mentions)
}

fn parse_chat_message_event_with_options(
    msg_id: &str,
    event_raw: &Value,
    fallback_channel: &str,
    catalog: Option<&CheermoteCatalog>,
    opts: EventSubParseOptions,
) -> Result<Option<Event>, TwitchError> {
    #[derive(Default, Deserialize)]
    struct ReplyInfo {
        #[serde(default)]
        parent_message_id: String,
        #[serde(default)]
        parent_message_body: String,
        #[serde(default)]
        parent_user_login: String,
        #[serde(default)]
        parent_user_name: String,
    }
    #[derive(Default, Deserialize)]
    struct CheerInfo {
        #[serde(default)]
        bits: i32,
    }
    #[derive(Default, Deserialize)]
    struct ChatMessageEvent {
        #[serde(default)]
        broadcaster_user_login: String,
        #[serde(default)]
        chatter_user_id: String,
        #[serde(default)]
        chatter_user_login: String,
        #[serde(default)]
        chatter_user_name: String,
        #[serde(default)]
        color: String,
        #[serde(default)]
        message_id: String,
        #[serde(default)]
        message_type: String,
        #[serde(default)]
        channel_points_custom_reward_id: String,
        #[serde(default)]
        message: EventSubMessageBody,
        #[serde(default)]
        reply: Option<ReplyInfo>,
        #[serde(default)]
        badges: Vec<EventSubBadge>,
        #[serde(default)]
        cheer: Option<CheerInfo>,
    }

    let me: ChatMessageEvent = serde_json::from_value(event_raw.clone())?;
    let user_login = me.chatter_user_login.trim().to_ascii_lowercase();
    if user_login.is_empty() {
        return Ok(None);
    }
    let display_name = non_empty_or(&me.chatter_user_name, &user_login);
    let ch = fallback_or_clean(&me.broadcaster_user_login, fallback_channel);

    let (mut roles, is_bot_signal) = extract_eventsub_badges(&me.badges);
    if !ch.is_empty() && user_login == ch && !roles.iter().any(|r| r == "broadcaster") {
        roles.push("broadcaster".to_string());
    }

    let (msg_text_ref, is_action, action_prefix_runes) = strip_ctcp_action(&me.message.text);
    let msg_text = msg_text_ref.to_string();
    let (mut emotes, frag_mentions) = parse_event_sub_fragments(&me.message.fragments, catalog);
    let fragments_framed = me
        .message
        .fragments
        .first()
        .is_some_and(|f| f.text.starts_with("\x01ACTION "));
    if action_prefix_runes > 0 && fragments_framed {
        emotes = shift_emote_spans(
            &emotes,
            -(action_prefix_runes as isize),
            Some(msg_text.chars().count()),
        );
    }

    let mut mentions = Vec::new();
    let mut seen_mentions = HashSet::new();
    let mut add_mention = |u: &str| {
        let clean = u.trim().trim_start_matches('@');
        if clean.is_empty() {
            return;
        }
        if seen_mentions.insert(clean.to_ascii_lowercase()) {
            mentions.push(clean.to_string());
        }
    };
    for m in &frag_mentions {
        add_mention(m);
    }
    for m in extract_mentions(&msg_text) {
        add_mention(&m);
    }

    let mut is_reply = false;
    let mut reply_to_user = String::new();
    let mut reply_to_text = String::new();
    if let Some(ref rep) = me.reply {
        if !rep.parent_message_id.is_empty()
            || !rep.parent_user_login.is_empty()
            || !rep.parent_user_name.is_empty()
        {
            is_reply = true;
            let u = rep.parent_user_login.trim();
            reply_to_user = if u.is_empty() {
                rep.parent_user_name.trim().to_string()
            } else {
                u.to_string()
            };
            reply_to_text = rep.parent_message_body.trim().to_string();
        }
    }

    let mut kind = EventKind::Message;
    let mut amount = 0.0;
    let mut unit_amount = 0.0;
    let mut currency = String::new();
    let mut count = 0;
    let mut reward_title = String::new();
    let reward_id = me.channel_points_custom_reward_id.trim().to_string();

    if let Some(cheer) = me.cheer.filter(|c| c.bits > 0) {
        kind = EventKind::Cheer;
        amount = cheer.bits as f64;
        unit_amount = 1.0;
        count = cheer.bits;
        currency = "bits".into();
    } else {
        match me.message_type.trim().to_ascii_lowercase().as_str() {
            "channel_points_highlighted" => {
                if opts.skip_chat_highlighted {
                    return Ok(None);
                }
                kind = EventKind::Redemption;
                reward_title = "Highlight My Message".into();
            }
            "power_ups_gigantified_emote" => {
                if opts.skip_chat_power_up {
                    return Ok(None);
                }
                kind = EventKind::Redemption;
                reward_title = "Gigantified Emote".into();
            }
            "power_ups_message_effect" => {
                if opts.skip_chat_power_up {
                    return Ok(None);
                }
                kind = EventKind::Redemption;
                reward_title = "Message Effects".into();
            }
            _ => {}
        }
    }

    let id = {
        let m = me.message_id.trim();
        if !m.is_empty() {
            m.to_string()
        } else if !msg_id.is_empty() {
            msg_id.to_string()
        } else {
            format!(
                "twitch-msg-{user_login}-{}",
                Utc::now().timestamp_nanos_opt().unwrap_or(0)
            )
        }
    };

    Ok(Some(Event {
        id,
        platform: "twitch".into(),
        channel: ch,
        kind,
        timestamp: Utc::now(),
        user_id: me.chatter_user_id.trim().to_string(),
        user_name: user_login,
        display_name,
        user_color: normalize_hex_color(&me.color),
        roles,
        is_bot_signal,
        is_action,
        is_reply,
        reply_to_user,
        reply_to_text,
        mentions,
        text: msg_text,
        emote_spans: emotes,
        amount,
        unit_amount,
        currency,
        count,
        reward_id,
        reward_title,
        ..Default::default()
    }))
}

fn parse_chat_notification_event(
    msg_id: &str,
    event_raw: &Value,
    fallback_channel: &str,
    catalog: Option<&CheermoteCatalog>,
) -> Result<Option<Event>, TwitchError> {
    #[derive(Default, Deserialize)]
    struct SubData {
        #[serde(default)]
        sub_tier: String,
        #[serde(default)]
        is_prime: bool,
    }
    #[derive(Default, Deserialize)]
    struct ResubData {
        #[serde(default)]
        cumulative_months: i32,
        #[serde(default)]
        sub_tier: String,
        #[serde(default)]
        is_prime: bool,
    }
    #[derive(Default, Deserialize)]
    struct SubGiftData {
        #[serde(default)]
        recipient_user_name: String,
        #[serde(default)]
        recipient_user_login: String,
        #[serde(default)]
        sub_tier: String,
    }
    #[derive(Default, Deserialize)]
    struct CommunitySubGiftData {
        #[serde(default)]
        total: i32,
        #[serde(default)]
        sub_tier: String,
    }
    #[derive(Default, Deserialize)]
    struct GiftPaidUpgradeData {
        #[serde(default)]
        gifter_is_anonymous: bool,
        #[serde(default)]
        gifter_user_name: String,
        #[serde(default)]
        gifter_user_login: String,
    }
    #[derive(Default, Deserialize)]
    struct PrimePaidUpgradeData {
        #[serde(default)]
        sub_tier: String,
    }
    #[derive(Default, Deserialize)]
    struct PayItForwardData {
        #[serde(default)]
        recipient_user_name: String,
        #[serde(default)]
        recipient_user_login: String,
    }
    #[derive(Default, Deserialize)]
    struct RaidData {
        #[serde(default)]
        user_id: String,
        #[serde(default)]
        user_name: String,
        #[serde(default)]
        user_login: String,
        #[serde(default)]
        viewer_count: i32,
    }
    #[derive(Default, Deserialize)]
    struct BitsBadgeTierData {
        #[serde(default)]
        tier: i32,
    }
    #[derive(Default, Deserialize)]
    struct CharityAmount {
        #[serde(default)]
        value: i64,
        #[serde(default)]
        decimal_places: usize,
        #[serde(default)]
        currency: String,
    }
    #[derive(Default, Deserialize)]
    struct CharityDonationData {
        #[serde(default)]
        charity_name: String,
        #[serde(default)]
        amount: CharityAmount,
    }
    #[derive(Default, Deserialize)]
    struct WatchStreakData {
        #[serde(default)]
        streak_count: i32,
        #[serde(default)]
        channel_points_awarded: i32,
    }
    #[derive(Default, Deserialize)]
    struct ChatNotificationEvent {
        #[serde(default)]
        broadcaster_user_login: String,
        #[serde(default)]
        chatter_user_id: String,
        #[serde(default)]
        chatter_user_login: String,
        #[serde(default)]
        chatter_user_name: String,
        #[serde(default)]
        color: String,
        #[serde(default)]
        chatter_is_anonymous: bool,
        #[serde(default)]
        message_id: String,
        #[serde(default)]
        notice_type: String,
        #[serde(default)]
        message: EventSubMessageBody,
        #[serde(default)]
        badges: Vec<EventSubBadge>,
        #[serde(default)]
        sub: Option<SubData>,
        #[serde(default)]
        resub: Option<ResubData>,
        #[serde(default)]
        sub_gift: Option<SubGiftData>,
        #[serde(default)]
        community_sub_gift: Option<CommunitySubGiftData>,
        #[serde(default)]
        gift_paid_upgrade: Option<GiftPaidUpgradeData>,
        #[serde(default)]
        prime_paid_upgrade: Option<PrimePaidUpgradeData>,
        #[serde(default)]
        pay_it_forward: Option<PayItForwardData>,
        #[serde(default)]
        raid: Option<RaidData>,
        #[serde(default)]
        bits_badge_tier: Option<BitsBadgeTierData>,
        #[serde(default)]
        charity_donation: Option<CharityDonationData>,
        #[serde(default)]
        watch_streak: Option<WatchStreakData>,
    }

    let ce: ChatNotificationEvent = serde_json::from_value(event_raw.clone())?;
    let raw_notice = ce.notice_type.trim().to_ascii_lowercase();
    let notice_type = raw_notice
        .strip_prefix("shared_chat_")
        .unwrap_or(&raw_notice);

    let mut user_login = ce.chatter_user_login.trim().to_ascii_lowercase();
    let mut display_name = ce.chatter_user_name.trim().to_string();
    let mut user_id = ce.chatter_user_id.trim().to_string();
    if ce.chatter_is_anonymous && user_login.is_empty() {
        user_login = "anonymous".to_string();
        display_name = "Anonymous".to_string();
    }
    if display_name.is_empty() {
        display_name = user_login.clone();
    }

    let (roles, is_bot_signal) = extract_eventsub_badges(&ce.badges);
    let (trimmed_text, mut emotes) =
        parse_trimmed_event_sub_message(&ce.message.text, &ce.message.fragments, catalog);

    let kind: EventKind;
    let mut text = trimmed_text;
    let mut months = 0;
    let mut count = 0;
    let mut amount = 0.0;
    let mut currency = String::new();
    let mut sub_tier = String::new();
    let mut recipient = String::new();
    let mut item_name = String::new();
    let mut reward_title = String::new();

    match notice_type {
        "watch_streak" => {
            kind = EventKind::WatchStreak;
            count = 1;
            if let Some(ws) = ce.watch_streak {
                if ws.streak_count > 0 {
                    count = ws.streak_count;
                }
                if ws.channel_points_awarded > 0 {
                    amount = ws.channel_points_awarded as f64;
                    currency = "points".into();
                }
            }
        }
        "sub" => {
            kind = EventKind::Sub;
            months = 1;
            count = 1;
            if let Some(s) = ce.sub {
                sub_tier = if s.is_prime {
                    "Prime".into()
                } else {
                    format_twitch_sub_plan(&s.sub_tier)
                };
            }
        }
        "resub" => {
            kind = EventKind::Resub;
            months = 1;
            count = 1;
            if let Some(r) = ce.resub {
                if r.cumulative_months > 0 {
                    months = r.cumulative_months;
                }
                sub_tier = if r.is_prime {
                    "Prime".into()
                } else {
                    format_twitch_sub_plan(&r.sub_tier)
                };
            }
        }
        "sub_gift" => {
            kind = EventKind::GiftSub;
            count = 1;
            if let Some(sg) = ce.sub_gift {
                recipient = non_empty_or(
                    sg.recipient_user_name.trim(),
                    sg.recipient_user_login.trim(),
                );
                sub_tier = format_twitch_sub_plan(&sg.sub_tier);
            }
            if !recipient.is_empty() {
                text = format!("gifted a subscription to {recipient}");
                emotes.clear();
            }
        }
        "community_sub_gift" => {
            kind = EventKind::GiftSub;
            count = 1;
            if let Some(csg) = ce.community_sub_gift {
                if csg.total > 0 {
                    count = csg.total;
                }
                sub_tier = format_twitch_sub_plan(&csg.sub_tier);
            }
            text = format!("gifted {count} community subscriptions!");
            emotes.clear();
        }
        "prime_paid_upgrade" => {
            kind = EventKind::SubUpgrade;
            count = 1;
            if let Some(ppu) = ce.prime_paid_upgrade {
                sub_tier = format_twitch_sub_plan(&ppu.sub_tier);
            }
            item_name = if !sub_tier.is_empty() {
                format!("Upgraded from a Prime subscription to {sub_tier}")
            } else {
                "Upgraded from a Prime subscription".into()
            };
        }
        "gift_paid_upgrade" => {
            kind = EventKind::SubUpgrade;
            count = 1;
            if let Some(gpu) = ce.gift_paid_upgrade {
                if !gpu.gifter_is_anonymous {
                    recipient =
                        non_empty_or(gpu.gifter_user_name.trim(), gpu.gifter_user_login.trim());
                }
            }
            item_name = if !recipient.is_empty() {
                format!("Upgraded a gift subscription from {recipient}")
            } else {
                "Upgraded a gift subscription".into()
            };
        }
        "pay_it_forward" => {
            kind = EventKind::SubUpgrade;
            count = 1;
            if let Some(pif) = ce.pay_it_forward {
                recipient = non_empty_or(
                    pif.recipient_user_name.trim(),
                    pif.recipient_user_login.trim(),
                );
            }
            item_name = if !recipient.is_empty() {
                format!("Paid forward a gift subscription to {recipient}")
            } else {
                "Paid forward a gift subscription to the community".into()
            };
        }
        "raid" => {
            kind = EventKind::Raid;
            if let Some(r) = ce.raid {
                if !r.user_login.is_empty() {
                    user_login = r.user_login.trim().to_ascii_lowercase();
                }
                if !r.user_name.is_empty() {
                    display_name = r.user_name.trim().to_string();
                }
                if !r.user_id.is_empty() {
                    user_id = r.user_id.trim().to_string();
                }
                count = r.viewer_count;
            }
            text = format!("raided with {count} viewers!");
            emotes.clear();
        }
        "bits_badge_tier" => {
            kind = EventKind::BitsBadgeTier;
            if let Some(bbt) = ce.bits_badge_tier {
                count = bbt.tier;
                amount = bbt.tier as f64;
            }
            currency = "bits".into();
        }
        "announcement" => {
            kind = EventKind::Announcement;
        }
        "charity_donation" => {
            kind = EventKind::CharityDonation;
            if let Some(cd) = ce.charity_donation {
                reward_title = cd.charity_name.trim().to_string();
                item_name = reward_title.clone();
                let mut val = cd.amount.value as f64;
                for _ in 0..cd.amount.decimal_places {
                    val /= 10.0;
                }
                amount = val;
                currency = {
                    let c = cd.amount.currency.trim().to_ascii_uppercase();
                    if c.is_empty() {
                        "USD".into()
                    } else {
                        c
                    }
                };
            }
        }
        _ => return Ok(None),
    }

    if user_login.is_empty() {
        return Ok(None);
    }

    let ch = fallback_or_clean(&ce.broadcaster_user_login, fallback_channel);
    let id = {
        let m = ce.message_id.trim();
        if !m.is_empty() {
            m.to_string()
        } else if !msg_id.is_empty() {
            msg_id.to_string()
        } else {
            format!(
                "twitch-notif-{notice_type}-{user_login}-{}",
                Utc::now().timestamp_nanos_opt().unwrap_or(0)
            )
        }
    };

    Ok(Some(Event {
        id,
        platform: "twitch".into(),
        channel: ch,
        kind,
        timestamp: Utc::now(),
        user_id,
        user_name: user_login,
        display_name,
        user_color: normalize_hex_color(&ce.color),
        roles,
        is_bot_signal,
        text,
        emote_spans: emotes,
        amount,
        currency,
        item_name,
        reward_title,
        sub_tier,
        recipient,
        months,
        count,
        ..Default::default()
    }))
}

fn extract_eventsub_badges(badges: &[EventSubBadge]) -> (Vec<String>, bool) {
    let mut roles = Vec::new();
    let mut is_bot_signal = false;
    for b in badges {
        match b.set_id.as_str() {
            "broadcaster" => {
                if !roles.iter().any(|r| r == "broadcaster") {
                    roles.push("broadcaster".into());
                }
            }
            "moderator" => {
                if !roles.iter().any(|r| r == "mod") {
                    roles.push("mod".into());
                }
            }
            "vip" => {
                if !roles.iter().any(|r| r == "vip") {
                    roles.push("vip".into());
                }
            }
            "subscriber" | "founder" => {
                if !roles.iter().any(|r| r == "subscriber") {
                    roles.push("subscriber".into());
                }
            }
            "bot-badge" => {
                is_bot_signal = true;
            }
            _ => {}
        }
    }
    (roles, is_bot_signal)
}

fn fallback_or_clean(raw: &str, fallback: &str) -> String {
    let c = clean_channel_name(raw);
    if c.is_empty() {
        fallback.to_string()
    } else {
        c
    }
}

fn non_empty_or(primary: &str, fallback: &str) -> String {
    let p = primary.trim();
    if p.is_empty() {
        fallback.to_string()
    } else {
        p.to_string()
    }
}

fn parse_rfc3339_or_now(raw: &str) -> DateTime<Utc> {
    if !raw.is_empty() {
        if let Ok(dt) = DateTime::parse_from_rfc3339(raw) {
            return dt.with_timezone(&Utc);
        }
    }
    Utc::now()
}

impl Connector {
    pub(crate) fn start_event_sub_locked(&self, st: &mut ConnectorState) {
        Self::stop_event_sub_locked(st);
        if !st.running || st.channel.is_empty() {
            return;
        }
        if !st.oauth.as_ref().is_some_and(|o| o.has_token()) {
            return;
        }
        let (tx, rx) = watch::channel(false);
        st.event_sub_cancel = Some(tx);
        let ch = st.channel.clone();
        let conn = self.clone();
        tokio::spawn(async move {
            conn.run_event_sub_loop(ch, rx).await;
        });
    }

    /// Checks whether a Twitch user follows the currently configured channel,
    /// caching the result per user for [`DEFAULT_FOLLOWER_CACHE_TTL`] (30 min default).
    pub async fn check_user_following(
        &self,
        user_id: &str,
        user_login: &str,
    ) -> Result<bool, TwitchError> {
        let mut clean_id = user_id.trim().to_string();
        let clean_login = user_login.trim().to_ascii_lowercase();
        if clean_id.is_empty() && clean_login.is_empty() {
            return Ok(false);
        }

        let (channel, custom_fn, oauth, http_client, helix_base, mut broadcaster_id) = {
            let st = self.inner.state.lock();
            let ttl = if st.follower_cache_ttl.is_zero() {
                DEFAULT_FOLLOWER_CACHE_TTL
            } else {
                st.follower_cache_ttl
            };
            let ttl_delta = chrono::Duration::from_std(ttl).unwrap_or(chrono::Duration::MAX);
            let now = Utc::now();
            if !clean_id.is_empty() {
                if let Some(entry) = st.follower_cache.get(&format!("id:{clean_id}")) {
                    if now - entry.checked_at < ttl_delta {
                        return Ok(entry.following);
                    }
                }
            }
            if !clean_login.is_empty() {
                if let Some(entry) = st.follower_cache.get(&format!("login:{clean_login}")) {
                    if now - entry.checked_at < ttl_delta {
                        return Ok(entry.following);
                    }
                }
            }
            (
                st.channel.clone(),
                st.check_follower_fn.clone(),
                st.oauth.clone(),
                st.http_client.clone(),
                st.helix_base_url.trim_end_matches('/').to_string(),
                st.broadcaster_id.clone(),
            )
        };

        if channel.is_empty() {
            return Ok(false);
        }
        if !clean_login.is_empty() && clean_login.eq_ignore_ascii_case(&channel) {
            return Ok(true);
        }

        let following = if let Some(custom) = custom_fn {
            custom(channel.clone(), clean_id.clone(), clean_login.clone()).await?
        } else {
            let Some(oauth) = oauth else {
                return Ok(false);
            };
            if !oauth.has_token() {
                return Ok(false);
            }
            let mut token = oauth.get_valid_access_token().await?;
            let helix_base = if helix_base.is_empty() {
                DEFAULT_HELIX_BASE_URL.to_string()
            } else {
                helix_base
            };
            let client_id = {
                let cid = oauth.client_id();
                if cid.is_empty() {
                    crate::oauth::DEFAULT_TWITCH_PUBLIC_CLIENT_ID.to_string()
                } else {
                    cid
                }
            };

            if broadcaster_id.is_empty() {
                let (_, resolved_bid, updated_tok) =
                    self.resolve_event_sub_user_ids(&token, &channel).await?;
                token = updated_tok;
                if resolved_bid.is_empty() {
                    return Ok(false);
                }
                broadcaster_id = resolved_bid;
                let mut st = self.inner.state.lock();
                if st.channel == channel {
                    st.broadcaster_id = broadcaster_id.clone();
                }
            }

            if clean_id.is_empty() && !clean_login.is_empty() {
                let u_url = format!("{helix_base}/users?login={}", urlencode(&clean_login));
                if let Ok(resp) = http_client
                    .get(&u_url)
                    .bearer_auth(&token)
                    .header("Client-Id", &client_id)
                    .send()
                    .await
                {
                    if resp.status() == reqwest::StatusCode::OK {
                        #[derive(Deserialize)]
                        struct URow {
                            #[serde(default)]
                            id: String,
                        }
                        #[derive(Deserialize)]
                        struct UResp {
                            #[serde(default)]
                            data: Vec<URow>,
                        }
                        if let Ok(parsed) = resp.json::<UResp>().await {
                            if let Some(first) = parsed.data.first() {
                                clean_id = first.id.trim().to_string();
                            }
                        }
                    }
                }
            }
            if clean_id.is_empty() {
                return Ok(false);
            }

            let req_url = format!(
                "{helix_base}/channels/followers?broadcaster_id={}&user_id={}",
                urlencode(&broadcaster_id),
                urlencode(&clean_id)
            );
            let (resp, _) =
                do_helix_request_with_retry(&http_client, Some(&oauth), &token, |tok| {
                    http_client
                        .get(&req_url)
                        .bearer_auth(tok)
                        .header("Client-Id", &client_id)
                })
                .await?;
            let status = resp.status();
            if status != reqwest::StatusCode::OK {
                return Err(TwitchError::ApiStatus {
                    context: "helix /channels/followers".into(),
                    status: status.as_u16(),
                    body: String::new(),
                });
            }
            #[derive(Deserialize)]
            struct Page {
                #[serde(default)]
                data: Vec<Value>,
            }
            let page: Page = resp.json().await?;
            !page.data.is_empty()
        };

        {
            let mut st = self.inner.state.lock();
            let entry = FollowerCacheEntry {
                following,
                checked_at: Utc::now(),
            };
            if !clean_id.is_empty() {
                st.follower_cache
                    .insert(format!("id:{clean_id}"), entry.clone());
            }
            if !clean_login.is_empty() {
                st.follower_cache
                    .insert(format!("login:{clean_login}"), entry);
            }
        }
        Ok(following)
    }

    async fn run_event_sub_loop(&self, channel: String, mut shutdown_rx: watch::Receiver<bool>) {
        let mut backoff = Duration::from_secs(2);
        const MAX_BACKOFF: Duration = Duration::from_secs(30);

        let mut ws_url = {
            let st = self.inner.state.lock();
            if st.event_sub_ws_url.is_empty() {
                DEFAULT_EVENT_SUB_WS_URL.to_string()
            } else {
                st.event_sub_ws_url.clone()
            }
        };

        loop {
            if *shutdown_rx.borrow() {
                return;
            }
            let res = self
                .connect_and_stream_event_sub(&ws_url, &channel, shutdown_rx.clone())
                .await;
            if *shutdown_rx.borrow() {
                return;
            }

            if let Ok(Some(reconnect_url)) = res {
                ws_url = reconnect_url;
                backoff = Duration::from_secs(2);
                continue;
            }

            let (default_ws, has_oauth) = {
                let st = self.inner.state.lock();
                let u = if st.event_sub_ws_url.is_empty() {
                    DEFAULT_EVENT_SUB_WS_URL.to_string()
                } else {
                    st.event_sub_ws_url.clone()
                };
                (u, st.oauth.as_ref().is_some_and(|o| o.has_token()))
            };
            ws_url = default_ws;

            if let Err(e) = res {
                warn!(
                    "[Twitch EventSub] Disconnected for #{channel}: {e} (retrying in {backoff:?})"
                );
            }
            if !has_oauth {
                info!("[Twitch EventSub] OAuth token no longer available; stopping EventSub loop for #{channel}");
                return;
            }

            tokio::select! {
                _ = shutdown_rx.changed() => return,
                _ = tokio::time::sleep(backoff) => {}
            }
            backoff = (backoff * 2).min(MAX_BACKOFF);
        }
    }

    pub(crate) async fn connect_and_stream_event_sub(
        &self,
        ws_url: &str,
        channel: &str,
        mut shutdown_rx: watch::Receiver<bool>,
    ) -> Result<Option<String>, TwitchError> {
        let oauth = {
            let st = self.inner.state.lock();
            st.oauth.clone()
        }
        .ok_or_else(|| TwitchError::InvalidInput("oauth manager not configured".into()))?;

        let token = oauth.get_valid_access_token().await?;
        let (moderator_id, broadcaster_id, mut token) =
            self.resolve_event_sub_user_ids(&token, channel).await?;

        let c_cm = self.clone();
        let tok_cm = token.clone();
        let bid_cm = broadcaster_id.clone();
        tokio::spawn(async move {
            c_cm.fetch_cheermotes(&tok_cm, &bid_cm).await;
        });

        let (ws_stream, _) = connect_async(ws_url)
            .await
            .map_err(|e| TwitchError::WebSocket(format!("dial eventsub websocket: {e}")))?;

        if *shutdown_rx.borrow() {
            return Err(TwitchError::Cancelled);
        }

        self.inner.state.lock().event_sub_active = true;
        struct ActiveGuard<'a>(&'a Connector);
        impl Drop for ActiveGuard<'_> {
            fn drop(&mut self) {
                self.0.inner.state.lock().event_sub_active = false;
            }
        }
        let _guard = ActiveGuard(self);

        let (_write, mut read) = ws_stream.split();
        let mut subscribed = false;
        let mut bits_use_subscribed = false;
        let mut auto_redemption_subscribed = false;
        let mut read_timeout = Duration::ZERO;

        let keepalive_grace = {
            let g = self.inner.state.lock().event_sub_keepalive_grace;
            if g.is_zero() {
                DEFAULT_EVENT_SUB_KEEPALIVE_GRACE
            } else {
                g
            }
        };

        loop {
            let frame = if !read_timeout.is_zero() {
                tokio::select! {
                    _ = shutdown_rx.changed() => return Err(TwitchError::Cancelled),
                    res = tokio::time::timeout(read_timeout, read.next()) => {
                        match res {
                            Ok(opt) => opt,
                            Err(_) => return Err(TwitchError::KeepaliveTimeout(read_timeout)),
                        }
                    }
                }
            } else {
                tokio::select! {
                    _ = shutdown_rx.changed() => return Err(TwitchError::Cancelled),
                    opt = read.next() => opt,
                }
            };

            let Some(frame) = frame else {
                return Err(TwitchError::WebSocket("eventsub socket closed".into()));
            };
            let msg = frame.map_err(|e| TwitchError::WebSocket(e.to_string()))?;
            let text = match msg {
                WsMessage::Text(t) => t.to_string(),
                WsMessage::Binary(b) => String::from_utf8_lossy(&b).to_string(),
                WsMessage::Close(_) => {
                    return Err(TwitchError::WebSocket("eventsub closed by server".into()))
                }
                _ => continue,
            };

            let Ok(env) = serde_json::from_str::<EventSubEnvelope>(&text) else {
                continue;
            };

            match env.metadata.message_type.as_str() {
                "session_welcome" => {
                    let Ok(welcome) = serde_json::from_value::<EventSubWelcomePayload>(env.payload)
                    else {
                        continue;
                    };
                    if welcome.session.id.is_empty() {
                        continue;
                    }
                    if welcome.session.keepalive_timeout_seconds > 0 {
                        read_timeout =
                            Duration::from_secs(welcome.session.keepalive_timeout_seconds as u64)
                                + keepalive_grace;
                    }
                    if !subscribed {
                        subscribed = true;
                        let session_id = welcome.session.id;

                        let pending_status = {
                            let mut st = self.inner.state.lock();
                            if st.running && st.channel == channel {
                                let status = if st.is_live {
                                    ConnectionStatus::Connected
                                } else {
                                    ConnectionStatus::WaitingForStream
                                };
                                Self::update_status_locked(&mut st, status, format!("#{channel}"))
                            } else {
                                None
                            }
                        };
                        if let Some((cb, status, detail)) = pending_status {
                            cb(status, detail);
                        }

                        macro_rules! sub_retry {
                            ($sub_type:expr, $version:expr, $cond:expr) => {{
                                let mut res = self
                                    .create_event_sub_subscription(
                                        &token,
                                        &session_id,
                                        $sub_type,
                                        $version,
                                        &$cond,
                                    )
                                    .await;
                                if res.as_ref().is_err_and(|e| e.is_eventsub_unauthorized()) {
                                    if let Ok(new_tok) =
                                        oauth.handle_unauthorized_token(&token).await
                                    {
                                        if !new_tok.is_empty() {
                                            token = new_tok;
                                            res = self
                                                .create_event_sub_subscription(
                                                    &token,
                                                    &session_id,
                                                    $sub_type,
                                                    $version,
                                                    &$cond,
                                                )
                                                .await;
                                        }
                                    }
                                }
                                res
                            }};
                        }

                        // 1. channel.chat.message
                        let cond_chat = HashMap::from([
                            ("broadcaster_user_id", broadcaster_id.as_str()),
                            ("user_id", moderator_id.as_str()),
                        ]);
                        if let Err(e) = sub_retry!("channel.chat.message", "1", cond_chat) {
                            warn!("[Twitch EventSub] Failed to subscribe channel.chat.message for #{channel}: {e}");
                            if e.is_eventsub_unauthorized() {
                                return Err(e);
                            }
                        }

                        // 2-4. moderation delete / clear_user_messages / clear
                        for sub_type in [
                            "channel.chat.message_delete",
                            "channel.chat.clear_user_messages",
                            "channel.chat.clear",
                        ] {
                            let cond = HashMap::from([
                                ("broadcaster_user_id", broadcaster_id.as_str()),
                                ("user_id", moderator_id.as_str()),
                            ]);
                            if let Err(e) = sub_retry!(sub_type, "1", cond) {
                                if e.is_eventsub_unauthorized() {
                                    return Err(e);
                                }
                            }
                        }

                        // 5. channel.follow v2
                        let cond_follow = HashMap::from([
                            ("broadcaster_user_id", broadcaster_id.as_str()),
                            ("moderator_user_id", moderator_id.as_str()),
                        ]);
                        if let Err(e) = sub_retry!("channel.follow", "2", cond_follow) {
                            warn!("[Twitch EventSub] Failed to subscribe channel.follow for #{channel}: {e}");
                            if e.is_eventsub_unauthorized() {
                                return Err(e);
                            }
                        }

                        // 6. custom reward redemption
                        let cond_b =
                            HashMap::from([("broadcaster_user_id", broadcaster_id.as_str())]);
                        if let Err(e) = sub_retry!(
                            "channel.channel_points_custom_reward_redemption.add",
                            "1",
                            cond_b
                        ) {
                            warn!("[Twitch EventSub] Failed to subscribe custom redemptions for #{channel}: {e}");
                            if e.is_eventsub_unauthorized() {
                                return Err(e);
                            }
                        }

                        // 7. automatic reward redemption v2
                        match sub_retry!(
                            "channel.channel_points_automatic_reward_redemption.add",
                            "2",
                            cond_b
                        ) {
                            Ok(()) => auto_redemption_subscribed = true,
                            Err(e) => {
                                warn!("[Twitch EventSub] Failed to subscribe automatic redemptions for #{channel}: {e}");
                                if e.is_eventsub_unauthorized() {
                                    return Err(e);
                                }
                            }
                        }

                        // 8. channel.bits.use v1
                        match sub_retry!("channel.bits.use", "1", cond_b) {
                            Ok(()) => bits_use_subscribed = true,
                            Err(e) => {
                                warn!("[Twitch EventSub] Failed to subscribe channel.bits.use for #{channel}: {e}");
                                if e.is_eventsub_unauthorized() {
                                    return Err(e);
                                }
                            }
                        }

                        // 9. channel.chat.notification v1
                        let cond_notif = HashMap::from([
                            ("broadcaster_user_id", broadcaster_id.as_str()),
                            ("user_id", moderator_id.as_str()),
                        ]);
                        if let Err(e) = sub_retry!("channel.chat.notification", "1", cond_notif) {
                            warn!("[Twitch EventSub] Failed to subscribe channel.chat.notification for #{channel}: {e}");
                            if e.is_eventsub_unauthorized() {
                                return Err(e);
                            }
                        }

                        // 10-11. automod.message.hold / automod.message.update v2
                        let cond_am = HashMap::from([
                            ("broadcaster_user_id", broadcaster_id.as_str()),
                            ("moderator_user_id", moderator_id.as_str()),
                        ]);
                        for sub_type in ["automod.message.hold", "automod.message.update"] {
                            if let Err(e) = sub_retry!(sub_type, "2", cond_am) {
                                warn!("[Twitch EventSub] Failed to subscribe {sub_type} for #{channel}: {e}");
                                if e.is_eventsub_unauthorized() {
                                    return Err(e);
                                }
                            }
                        }

                        // 12-13. stream.online / stream.offline
                        for sub_type in ["stream.online", "stream.offline"] {
                            if let Err(e) = sub_retry!(sub_type, "1", cond_b) {
                                if e.is_eventsub_unauthorized() {
                                    return Err(e);
                                }
                            }
                        }

                        // 14. channel.raid (outgoing)
                        let cond_raid =
                            HashMap::from([("from_broadcaster_user_id", broadcaster_id.as_str())]);
                        if let Err(e) = sub_retry!("channel.raid", "1", cond_raid) {
                            warn!("[Twitch EventSub] Failed to subscribe channel.raid for #{channel}: {e}");
                            if e.is_eventsub_unauthorized() {
                                return Err(e);
                            }
                        }
                    }
                }
                "session_reconnect" => {
                    if let Ok(rec) = serde_json::from_value::<EventSubWelcomePayload>(env.payload) {
                        if !rec.session.reconnect_url.is_empty() {
                            return Ok(Some(rec.session.reconnect_url));
                        }
                    }
                }
                "revocation" => {
                    #[derive(Default, Deserialize)]
                    struct RevPayload {
                        #[serde(default)]
                        subscription: RevSub,
                    }
                    #[derive(Default, Deserialize)]
                    struct RevSub {
                        #[serde(default, rename = "type")]
                        sub_type: String,
                        #[serde(default)]
                        status: String,
                    }
                    if let Ok(rev) = serde_json::from_value::<RevPayload>(env.payload) {
                        warn!(
                            "[Twitch EventSub] Subscription revoked: type={} status={}",
                            rev.subscription.sub_type, rev.subscription.status
                        );
                        if rev
                            .subscription
                            .status
                            .trim()
                            .eq_ignore_ascii_case("authorization_revoked")
                        {
                            let _ = oauth.handle_unauthorized_token(&token).await;
                            return Err(TwitchError::AuthorizationRevoked(
                                rev.subscription.sub_type,
                            ));
                        }
                    }
                }
                "notification" => {
                    let Ok(notif) =
                        serde_json::from_value::<EventSubNotificationPayload>(env.payload)
                    else {
                        continue;
                    };
                    let sub_type = if notif.subscription.sub_type.is_empty() {
                        env.metadata.subscription_type.as_str()
                    } else {
                        notif.subscription.sub_type.as_str()
                    };
                    match sub_type {
                        "stream.online" => {
                            self.set_stream_live(true);
                            continue;
                        }
                        "stream.offline" => {
                            self.set_stream_live(false);
                            continue;
                        }
                        "automod.message.hold" | "automod.message.update" => {
                            if let Ok(Some(hold_ev)) =
                                parse_automod_event(sub_type, &notif.event, channel)
                            {
                                self.emit_auto_mod_hold(hold_ev);
                            }
                            continue;
                        }
                        "channel.chat.message_delete"
                        | "channel.chat.clear_user_messages"
                        | "channel.chat.clear" => {
                            if let Ok(Some(mod_ev)) =
                                parse_event_sub_moderation(sub_type, &notif.event, channel)
                            {
                                let cb = self.inner.state.lock().on_moderation.clone();
                                if let Some(cb) = cb {
                                    cb(mod_ev);
                                }
                            }
                            continue;
                        }
                        _ => {}
                    }

                    let catalog = self.cheermote_catalog();
                    match parse_event_sub_notification_with_options(
                        sub_type,
                        &env.metadata.message_id,
                        &notif.event,
                        channel,
                        catalog.as_deref(),
                        EventSubParseOptions {
                            skip_chat_highlighted: auto_redemption_subscribed,
                            skip_chat_power_up: bits_use_subscribed,
                            skip_auto_redemption_power_up: bits_use_subscribed,
                        },
                    ) {
                        Ok(Some(ev)) => {
                            if ev.kind == EventKind::Follow {
                                self.mark_user_following(&ev.user_id, &ev.user_name);
                            }
                            self.emit_event(ev);
                        }
                        Ok(None) => {}
                        Err(e) => {
                            warn!("[Twitch EventSub] Error parsing {sub_type} notification: {e}");
                        }
                    }
                }
                _ => {}
            }
        }
    }

    pub(crate) fn start_live_poll_locked(&self, st: &mut ConnectorState, channel: String) {
        Self::stop_live_poll_locked(st);
        if !st.running || channel.is_empty() {
            return;
        }
        let interval = if st.live_poll_interval.is_zero() {
            DEFAULT_LIVE_POLL_INTERVAL
        } else {
            st.live_poll_interval
        };
        let (tx, mut rx) = watch::channel(false);
        st.live_poll_cancel = Some(tx);
        let conn = self.clone();
        tokio::spawn(async move {
            if let Ok(live) = conn.check_channel_live(&channel).await {
                if !*rx.borrow() {
                    conn.set_stream_live(live);
                }
            }
            let mut ticker = tokio::time::interval(interval);
            ticker.tick().await;
            loop {
                tokio::select! {
                    _ = rx.changed() => return,
                    _ = ticker.tick() => {
                        if let Ok(live) = conn.check_channel_live(&channel).await {
                            if !*rx.borrow() {
                                conn.set_stream_live(live);
                            }
                        }
                    }
                }
            }
        });
    }

    pub(crate) async fn check_channel_live(&self, channel: &str) -> Result<bool, TwitchError> {
        let (custom_fn, http_client, helix_base, gql_url, oauth) = {
            let st = self.inner.state.lock();
            (
                st.check_live_fn.clone(),
                st.http_client.clone(),
                st.helix_base_url.trim_end_matches('/').to_string(),
                st.gql_url.clone(),
                st.oauth.clone(),
            )
        };
        if let Some(custom) = custom_fn {
            return custom(channel.to_string()).await;
        }
        let helix_base = if helix_base.is_empty() {
            DEFAULT_HELIX_BASE_URL.to_string()
        } else {
            helix_base
        };
        let gql_url = if gql_url.is_empty() {
            DEFAULT_TWITCH_GQL_URL.to_string()
        } else {
            gql_url
        };

        if let Some(oauth) = oauth.filter(|o| o.has_token()) {
            let token = oauth.get_valid_access_token().await?;
            let streams_url = format!("{helix_base}/streams?user_login={}", urlencode(channel));
            let client_id = oauth.client_id();
            let (resp, _) =
                do_helix_request_with_retry(&http_client, Some(&oauth), &token, |tok| {
                    http_client
                        .get(&streams_url)
                        .bearer_auth(tok)
                        .header("Client-Id", &client_id)
                })
                .await?;
            let status = resp.status();
            if status != reqwest::StatusCode::OK {
                return Err(TwitchError::ApiStatus {
                    context: "helix /streams".into(),
                    status: status.as_u16(),
                    body: String::new(),
                });
            }
            #[derive(Deserialize)]
            struct SRow {
                #[serde(default)]
                id: String,
                #[serde(default, rename = "type")]
                stream_type: String,
            }
            #[derive(Deserialize)]
            struct SResp {
                #[serde(default)]
                data: Vec<SRow>,
            }
            let parsed: SResp = resp.json().await?;
            return Ok(parsed.data.first().is_some_and(|row| {
                row.stream_type.eq_ignore_ascii_case("live") || !row.id.is_empty()
            }));
        }

        // Anonymous GQL fallback
        let body = json!({
            "query": "query($login:String!){user(login:$login){stream{id}}}",
            "variables": { "login": channel },
        });
        let resp = http_client
            .post(&gql_url)
            .header("Client-ID", crate::oauth::DEFAULT_TWITCH_PUBLIC_CLIENT_ID)
            .json(&body)
            .send()
            .await?;
        let status = resp.status();
        if status != reqwest::StatusCode::OK {
            return Err(TwitchError::ApiStatus {
                context: "twitch gql".into(),
                status: status.as_u16(),
                body: String::new(),
            });
        }
        #[derive(Deserialize)]
        struct GqlStream {
            #[serde(default)]
            id: String,
        }
        #[derive(Deserialize)]
        struct GqlUser {
            #[serde(default)]
            stream: Option<GqlStream>,
        }
        #[derive(Default, Deserialize)]
        struct GqlData {
            #[serde(default)]
            user: Option<GqlUser>,
        }
        #[derive(Deserialize)]
        struct GqlResp {
            #[serde(default)]
            data: GqlData,
        }
        let parsed: GqlResp = resp.json().await?;
        Ok(parsed
            .data
            .user
            .and_then(|u| u.stream)
            .is_some_and(|s| !s.id.trim().is_empty()))
    }

    pub(crate) async fn resolve_event_sub_user_ids(
        &self,
        token: &str,
        channel_login: &str,
    ) -> Result<(String, String, String), TwitchError> {
        let (http_client, helix_base, validate_url, oauth) = {
            let st = self.inner.state.lock();
            (
                st.http_client.clone(),
                st.helix_base_url.trim_end_matches('/').to_string(),
                st.oauth_validate_url.clone(),
                st.oauth.clone(),
            )
        };
        let oauth = oauth
            .ok_or_else(|| TwitchError::InvalidInput("oauth manager not configured".into()))?;
        let helix_base = if helix_base.is_empty() {
            DEFAULT_HELIX_BASE_URL.to_string()
        } else {
            helix_base
        };
        let validate_url = if validate_url.is_empty() {
            DEFAULT_OAUTH_VALIDATE_URL.to_string()
        } else {
            validate_url
        };
        let client_id = oauth.client_id();
        let mut tok = token.to_string();
        let mut moderator_id = String::new();
        let mut broadcaster_id = String::new();

        // 0. Check cached user identity
        let (stored_uid, stored_login, _) = oauth.stored_user();
        if !stored_uid.is_empty() {
            moderator_id = stored_uid.clone();
            if stored_login.eq_ignore_ascii_case(channel_login) {
                broadcaster_id = stored_uid;
            }
        }

        // 1. Validate OAuth token to obtain authenticated user_id
        if moderator_id.is_empty() {
            let first_resp = http_client
                .get(&validate_url)
                .header("Authorization", format!("OAuth {tok}"))
                .send()
                .await;
            let resp_opt = match first_resp {
                Ok(r) if r.status() == reqwest::StatusCode::UNAUTHORIZED => {
                    let new_tok = oauth.handle_unauthorized_token(&tok).await.map_err(|_| {
                        TwitchError::ApiStatus {
                            context: "twitch oauth validate".into(),
                            status: 401,
                            body: "unauthorized".into(),
                        }
                    })?;
                    tok = new_tok;
                    http_client
                        .get(&validate_url)
                        .header("Authorization", format!("OAuth {tok}"))
                        .send()
                        .await
                        .ok()
                }
                Ok(r) => Some(r),
                Err(_) => None,
            };
            if let Some(resp) = resp_opt {
                let status = resp.status();
                if status == reqwest::StatusCode::UNAUTHORIZED {
                    return Err(TwitchError::ApiStatus {
                        context: "twitch oauth validate".into(),
                        status: 401,
                        body: "unauthorized".into(),
                    });
                }
                #[derive(Deserialize)]
                struct ValData {
                    #[serde(default)]
                    user_id: String,
                    #[serde(default)]
                    login: String,
                }
                if status == reqwest::StatusCode::OK {
                    if let Ok(val) = resp.json::<ValData>().await {
                        if !val.user_id.is_empty() {
                            moderator_id = val.user_id.clone();
                            let store = oauth.secret_store();
                            let _ = store.set(&oauth.key("user_id"), &val.user_id);
                            if !val.login.is_empty() {
                                let _ = store
                                    .set(&oauth.key("user_login"), &val.login.to_ascii_lowercase());
                            }
                            if val.login.eq_ignore_ascii_case(channel_login) {
                                broadcaster_id = val.user_id;
                            }
                        }
                    }
                }
            }
        }

        // 2. If broadcaster_id is still unknown, query Helix /users
        if broadcaster_id.is_empty() {
            let u_url = format!("{helix_base}/users?login={}", urlencode(channel_login));
            let (resp, next_tok) =
                do_helix_request_with_retry(&http_client, Some(&oauth), &tok, |t| {
                    http_client
                        .get(&u_url)
                        .bearer_auth(t)
                        .header("Client-Id", &client_id)
                })
                .await?;
            tok = next_tok;
            let status = resp.status();
            if status == reqwest::StatusCode::UNAUTHORIZED {
                return Err(TwitchError::ApiStatus {
                    context: "helix /users".into(),
                    status: 401,
                    body: "unauthorized".into(),
                });
            }
            #[derive(Deserialize)]
            struct URow {
                #[serde(default)]
                id: String,
            }
            #[derive(Deserialize)]
            struct UResp {
                #[serde(default)]
                data: Vec<URow>,
            }
            let parsed: UResp = resp.json().await.unwrap_or(UResp { data: Vec::new() });
            if status != reqwest::StatusCode::OK || parsed.data.is_empty() {
                return Err(TwitchError::ApiStatus {
                    context: format!("helix /users lookup failed for {channel_login:?}"),
                    status: status.as_u16(),
                    body: String::new(),
                });
            }
            broadcaster_id = parsed.data[0].id.clone();
        }

        if moderator_id.is_empty() {
            moderator_id = broadcaster_id.clone();
        }
        Ok((moderator_id, broadcaster_id, tok))
    }

    pub(crate) async fn create_event_sub_subscription(
        &self,
        token: &str,
        session_id: &str,
        sub_type: &str,
        version: &str,
        condition: &HashMap<&str, &str>,
    ) -> Result<(), TwitchError> {
        let (http_client, helix_base, oauth) = {
            let st = self.inner.state.lock();
            (
                st.http_client.clone(),
                st.helix_base_url.trim_end_matches('/').to_string(),
                st.oauth.clone(),
            )
        };
        let oauth = oauth
            .ok_or_else(|| TwitchError::InvalidInput("oauth manager not configured".into()))?;
        let helix_base = if helix_base.is_empty() {
            DEFAULT_HELIX_BASE_URL.to_string()
        } else {
            helix_base
        };
        let client_id = oauth.client_id();

        let body_obj = json!({
            "type": sub_type,
            "version": version,
            "condition": condition,
            "transport": {
                "method": "websocket",
                "session_id": session_id,
            }
        });
        let sub_url = format!("{helix_base}/eventsub/subscriptions");
        let resp = http_client
            .post(&sub_url)
            .bearer_auth(token)
            .header("Client-Id", &client_id)
            .json(&body_obj)
            .send()
            .await?;
        let status = resp.status();
        if status != reqwest::StatusCode::ACCEPTED && status != reqwest::StatusCode::OK {
            let body = truncate_512(&resp.text().await.unwrap_or_default());
            if status == reqwest::StatusCode::UNAUTHORIZED {
                return Err(TwitchError::EventSubUnauthorized(format!(
                    "{sub_type} status 401: {body}"
                )));
            }
            return Err(TwitchError::ApiStatus {
                context: format!("eventsub subscribe {sub_type}"),
                status: status.as_u16(),
                body,
            });
        }
        Ok(())
    }
}
