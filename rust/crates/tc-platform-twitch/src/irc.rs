//! Minimal Twitch IRC types, IRCv3 line parser, [`IrcClient`] trait, and
//! pure-Rust anonymous WebSocket IRC client (`wss://irc-ws.chat.twitch.tv:443`).

use std::collections::HashMap;
use std::sync::Arc;

use async_trait::async_trait;
use chrono::{DateTime, TimeZone, Utc};
use futures_util::{SinkExt, StreamExt};
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};
use tokio::sync::watch;
use tokio_tungstenite::connect_async;
use tokio_tungstenite::tungstenite::Message as WsMessage;
use tracing::{debug, warn};

use crate::TwitchError;

/// Default Twitch anonymous IRC-over-WebSocket endpoint.
pub const DEFAULT_IRC_WS_URL: &str = "wss://irc-ws.chat.twitch.tv:443";

/// Twitch IRC user metadata parsed from message tags and prefix.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct IrcUser {
    pub id: String,
    pub name: String,
    pub display_name: String,
    pub color: String,
    pub badges: HashMap<String, i32>,
}

/// Inclusive start and inclusive end rune indices for an IRC emote occurrence.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct IrcEmotePosition {
    pub start: usize,
    pub end: usize,
}

/// Twitch IRC emote parsed from the `emotes` tag.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct IrcEmote {
    pub id: String,
    pub name: String,
    pub positions: Vec<IrcEmotePosition>,
}

/// Reply parent metadata parsed from `reply-parent-*` IRC tags.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct IrcReply {
    pub parent_msg_id: String,
    pub parent_user_id: String,
    pub parent_user_login: String,
    pub parent_display_name: String,
    pub parent_msg_body: String,
}

/// Inbound Twitch `PRIVMSG`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PrivateMessage {
    pub id: String,
    pub channel: String,
    pub user: IrcUser,
    pub message: String,
    pub time: DateTime<Utc>,
    pub bits: i32,
    pub action: bool,
    pub custom_reward_id: String,
    pub emotes: Vec<IrcEmote>,
    pub tags: HashMap<String, String>,
    pub reply: Option<IrcReply>,
}

impl Default for PrivateMessage {
    fn default() -> Self {
        Self {
            id: String::new(),
            channel: String::new(),
            user: IrcUser::default(),
            message: String::new(),
            time: Utc::now(),
            bits: 0,
            action: false,
            custom_reward_id: String::new(),
            emotes: Vec::new(),
            tags: HashMap::new(),
            reply: None,
        }
    }
}

/// Inbound Twitch `CLEARMSG` (single message deletion).
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ClearMessage {
    pub channel: String,
    pub target_msg_id: String,
}

/// Inbound Twitch `CLEARCHAT` (user ban/timeout or full chat clear).
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ClearChatMessage {
    pub channel: String,
    pub target_username: String,
    pub target_user_id: String,
}

/// Inbound Twitch `USERNOTICE` (subs, resubs, gift subs, raids, watch streaks, announcements, charity, etc.).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct UserNoticeMessage {
    pub id: String,
    pub channel: String,
    pub msg_id: String,
    pub message: String,
    pub time: DateTime<Utc>,
    pub user: IrcUser,
    pub emotes: Vec<IrcEmote>,
    pub tags: HashMap<String, String>,
    pub msg_params: HashMap<String, String>,
}

impl Default for UserNoticeMessage {
    fn default() -> Self {
        Self {
            id: String::new(),
            channel: String::new(),
            msg_id: String::new(),
            message: String::new(),
            time: Utc::now(),
            user: IrcUser::default(),
            emotes: Vec::new(),
            tags: HashMap::new(),
            msg_params: HashMap::new(),
        }
    }
}

/// Parsed IRC protocol frame produced by [`parse_irc_line`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ParsedIrcMessage {
    PrivateMessage(PrivateMessage),
    ClearMessage(ClearMessage),
    ClearChat(ClearChatMessage),
    UserNotice(UserNoticeMessage),
    Ping(String),
    Connected,
}

pub type OnIrcConnectFn = Arc<dyn Fn() + Send + Sync>;
pub type OnPrivateMessageFn = Arc<dyn Fn(PrivateMessage) + Send + Sync>;
pub type OnClearMessageFn = Arc<dyn Fn(ClearMessage) + Send + Sync>;
pub type OnClearChatFn = Arc<dyn Fn(ClearChatMessage) + Send + Sync>;
pub type OnUserNoticeFn = Arc<dyn Fn(UserNoticeMessage) + Send + Sync>;

/// Minimal anonymous Twitch IRC client surface used by [`crate::Connector`].
#[async_trait]
pub trait IrcClient: Send + Sync {
    fn on_connect(&self, cb: OnIrcConnectFn);
    fn on_private_message(&self, cb: OnPrivateMessageFn);
    fn on_clear_message(&self, cb: OnClearMessageFn);
    fn on_clear_chat_message(&self, cb: OnClearChatFn);
    fn on_user_notice_message(&self, cb: OnUserNoticeFn);
    fn join(&self, channels: &[String]);
    async fn connect(&self) -> Result<(), TwitchError>;
    fn disconnect(&self);
}

/// Unescapes an IRCv3 tag value according to the IRCv3 Message Tags spec.
pub fn unescape_tag_value(raw: &str) -> String {
    let mut out = String::with_capacity(raw.len());
    let mut chars = raw.chars();
    while let Some(ch) = chars.next() {
        if ch == '\\' {
            match chars.next() {
                Some(':') => out.push(';'),
                Some('s') => out.push(' '),
                Some('\\') => out.push('\\'),
                Some('r') => out.push('\r'),
                Some('n') => out.push('\n'),
                Some(other) => out.push(other),
                None => {}
            }
        } else {
            out.push(ch);
        }
    }
    out
}

/// Parses an IRCv3 `@k=v;k2=v2` tag string (without the leading `@`).
pub fn parse_irc_tags(raw: &str) -> HashMap<String, String> {
    let mut tags = HashMap::new();
    for pair in raw.split(';') {
        if pair.is_empty() {
            continue;
        }
        if let Some((k, v)) = pair.split_once('=') {
            tags.insert(k.to_string(), unescape_tag_value(v));
        } else {
            tags.insert(pair.to_string(), String::new());
        }
    }
    tags
}

/// Parses a Twitch `badges` tag (`broadcaster/1,subscriber/12`).
pub fn parse_badges_tag(raw: &str) -> HashMap<String, i32> {
    let mut badges = HashMap::new();
    if raw.trim().is_empty() {
        return badges;
    }
    for part in raw.split(',') {
        if let Some((name, ver)) = part.split_once('/') {
            let n = name.trim();
            if !n.is_empty() {
                let v = ver.trim().parse::<i32>().unwrap_or(0);
                badges.insert(n.to_string(), v);
            }
        }
    }
    badges
}

/// Parses a Twitch `emotes` tag (`25:0-4,6-10/1902:12-16`) and populates each emote's name
/// by slicing `text` on Unicode scalar (rune) indices.
pub fn parse_emotes_tag(raw: &str, text: &str) -> Vec<IrcEmote> {
    if raw.trim().is_empty() {
        return Vec::new();
    }
    let runes: Vec<char> = text.chars().collect();
    let mut out = Vec::new();
    for entry in raw.split('/') {
        let Some((id, pos_list)) = entry.split_once(':') else {
            continue;
        };
        let em_id = id.trim();
        if em_id.is_empty() {
            continue;
        }
        let mut positions = Vec::new();
        let mut name = String::new();
        for range in pos_list.split(',') {
            let Some((start_s, end_s)) = range.split_once('-') else {
                continue;
            };
            let (Ok(start), Ok(end)) = (
                start_s.trim().parse::<usize>(),
                end_s.trim().parse::<usize>(),
            ) else {
                continue;
            };
            if end < start {
                continue;
            }
            if name.is_empty() && end < runes.len() {
                name = runes[start..=end].iter().collect();
            }
            positions.push(IrcEmotePosition { start, end });
        }
        if !positions.is_empty() {
            out.push(IrcEmote {
                id: em_id.to_string(),
                name,
                positions,
            });
        }
    }
    out
}

fn parse_irc_timestamp(tags: &HashMap<String, String>) -> DateTime<Utc> {
    if let Some(ts_str) = tags.get("tmi-sent-ts") {
        if let Ok(ms) = ts_str.trim().parse::<i64>() {
            if let Some(dt) = Utc.timestamp_millis_opt(ms).single() {
                return dt;
            }
        }
    }
    Utc::now()
}

fn parse_prefix_nick(prefix: &str) -> String {
    let p = prefix.trim();
    if let Some((nick, _)) = p.split_once('!') {
        nick.to_ascii_lowercase()
    } else if let Some((nick, _)) = p.split_once('@') {
        nick.to_ascii_lowercase()
    } else {
        String::new()
    }
}

fn parse_reply_tags(tags: &HashMap<String, String>) -> Option<IrcReply> {
    let parent_msg_id = tags.get("reply-parent-msg-id").cloned().unwrap_or_default();
    let parent_user_login = tags
        .get("reply-parent-user-login")
        .cloned()
        .unwrap_or_default();
    let parent_display_name = tags
        .get("reply-parent-display-name")
        .cloned()
        .unwrap_or_default();
    if parent_msg_id.is_empty() && parent_user_login.is_empty() && parent_display_name.is_empty() {
        return None;
    }
    Some(IrcReply {
        parent_msg_id,
        parent_user_id: tags
            .get("reply-parent-user-id")
            .cloned()
            .unwrap_or_default(),
        parent_user_login,
        parent_display_name,
        parent_msg_body: tags
            .get("reply-parent-msg-body")
            .cloned()
            .unwrap_or_default(),
    })
}

fn clean_irc_channel(raw: &str) -> String {
    raw.trim().trim_start_matches('#').to_ascii_lowercase()
}

/// Parses a single IRCv3 line from Twitch IRC (`PRIVMSG`, `USERNOTICE`, `CLEARMSG`,
/// `CLEARCHAT`, `PING`, or `001` welcome).
pub fn parse_irc_line(line: &str) -> Option<ParsedIrcMessage> {
    let mut rest = line.trim_end_matches(['\r', '\n']);
    if rest.is_empty() {
        return None;
    }

    let tags = if let Some(after_at) = rest.strip_prefix('@') {
        let (tag_str, remainder) = after_at.split_once(' ')?;
        rest = remainder.trim_start();
        parse_irc_tags(tag_str)
    } else {
        HashMap::new()
    };

    let prefix = if let Some(after_colon) = rest.strip_prefix(':') {
        let (pfx, remainder) = after_colon.split_once(' ')?;
        rest = remainder.trim_start();
        pfx
    } else {
        ""
    };

    let (cmd, params_str) = match rest.split_once(' ') {
        Some((c, p)) => (c, p),
        None => (rest, ""),
    };

    let (middle, trailing) = if let Some(after_trail) = params_str.strip_prefix(':') {
        ("", Some(after_trail))
    } else if let Some((mid, trail)) = params_str.split_once(" :") {
        (mid, Some(trail))
    } else {
        (params_str, None)
    };
    let params: Vec<&str> = middle.split_whitespace().collect();

    match cmd {
        "001" => Some(ParsedIrcMessage::Connected),
        "PING" => Some(ParsedIrcMessage::Ping(
            trailing
                .or_else(|| params.first().copied())
                .unwrap_or("tmi.twitch.tv")
                .to_string(),
        )),
        "PRIVMSG" => {
            let channel = params
                .first()
                .map(|s| clean_irc_channel(s))
                .unwrap_or_default();
            let raw_msg = trailing.unwrap_or("");
            let emotes_raw = tags.get("emotes").map(String::as_str).unwrap_or("");
            let mut emotes = parse_emotes_tag(emotes_raw, raw_msg);
            let (body, is_action, prefix_runes) = tc_chat::strip_ctcp_action(raw_msg);
            if prefix_runes > 0 {
                let body_len = body.chars().count();
                for em in &mut emotes {
                    em.positions.retain_mut(|pos| {
                        let start = pos.start as isize - prefix_runes as isize;
                        let end = pos.end as isize - prefix_runes as isize;
                        if start < 0 || end < start || end as usize >= body_len {
                            return false;
                        }
                        pos.start = start as usize;
                        pos.end = end as usize;
                        true
                    });
                }
                emotes.retain(|em| !em.positions.is_empty());
            }
            let name = parse_prefix_nick(prefix);
            let display_name = tags
                .get("display-name")
                .filter(|s| !s.is_empty())
                .cloned()
                .unwrap_or_else(|| name.clone());
            let badges = tags
                .get("badges")
                .map(|s| parse_badges_tag(s))
                .unwrap_or_default();
            let bits = tags
                .get("bits")
                .and_then(|s| s.trim().parse::<i32>().ok())
                .unwrap_or(0);
            let id = tags.get("id").cloned().unwrap_or_default();
            let custom_reward_id = tags.get("custom-reward-id").cloned().unwrap_or_default();
            let reply = parse_reply_tags(&tags);
            let time = parse_irc_timestamp(&tags);

            Some(ParsedIrcMessage::PrivateMessage(PrivateMessage {
                id,
                channel,
                user: IrcUser {
                    id: tags.get("user-id").cloned().unwrap_or_default(),
                    name,
                    display_name,
                    color: tags.get("color").cloned().unwrap_or_default(),
                    badges,
                },
                message: body.to_string(),
                time,
                bits,
                action: is_action,
                custom_reward_id,
                emotes,
                tags,
                reply,
            }))
        }
        "USERNOTICE" => {
            let channel = params
                .first()
                .map(|s| clean_irc_channel(s))
                .unwrap_or_default();
            let raw_msg = trailing.unwrap_or("");
            let emotes_raw = tags.get("emotes").map(String::as_str).unwrap_or("");
            let emotes = parse_emotes_tag(emotes_raw, raw_msg);
            let name = tags
                .get("login")
                .filter(|s| !s.is_empty())
                .map(|s| s.to_ascii_lowercase())
                .unwrap_or_else(|| parse_prefix_nick(prefix));
            let display_name = tags
                .get("display-name")
                .filter(|s| !s.is_empty())
                .cloned()
                .unwrap_or_else(|| name.clone());
            let badges = tags
                .get("badges")
                .map(|s| parse_badges_tag(s))
                .unwrap_or_default();
            let msg_params: HashMap<String, String> = tags
                .iter()
                .filter(|(k, _)| k.starts_with("msg-param-"))
                .map(|(k, v)| (k.clone(), v.clone()))
                .collect();
            let time = parse_irc_timestamp(&tags);

            Some(ParsedIrcMessage::UserNotice(UserNoticeMessage {
                id: tags.get("id").cloned().unwrap_or_default(),
                channel,
                msg_id: tags.get("msg-id").cloned().unwrap_or_default(),
                message: raw_msg.to_string(),
                time,
                user: IrcUser {
                    id: tags.get("user-id").cloned().unwrap_or_default(),
                    name,
                    display_name,
                    color: tags.get("color").cloned().unwrap_or_default(),
                    badges,
                },
                emotes,
                tags,
                msg_params,
            }))
        }
        "CLEARMSG" => {
            let channel = params
                .first()
                .map(|s| clean_irc_channel(s))
                .unwrap_or_default();
            let target_msg_id = tags.get("target-msg-id").cloned().unwrap_or_default();
            Some(ParsedIrcMessage::ClearMessage(ClearMessage {
                channel,
                target_msg_id,
            }))
        }
        "CLEARCHAT" => {
            let channel = params
                .first()
                .map(|s| clean_irc_channel(s))
                .unwrap_or_default();
            let target_username = trailing.unwrap_or("").trim().to_string();
            let target_user_id = tags.get("target-user-id").cloned().unwrap_or_default();
            Some(ParsedIrcMessage::ClearChat(ClearChatMessage {
                channel,
                target_username,
                target_user_id,
            }))
        }
        _ => None,
    }
}

#[derive(Default)]
struct AnonIrcState {
    on_connect: Option<OnIrcConnectFn>,
    on_priv_msg: Option<OnPrivateMessageFn>,
    on_clear_msg: Option<OnClearMessageFn>,
    on_clear_chat: Option<OnClearChatFn>,
    on_user_notice: Option<OnUserNoticeFn>,
    channels: Vec<String>,
    shutdown_tx: Option<watch::Sender<bool>>,
}

/// Pure-Rust anonymous Twitch IRC client connecting over WebSocket (`wss://irc-ws.chat.twitch.tv:443`).
pub struct AnonymousIrcClient {
    ws_url: String,
    state: Mutex<AnonIrcState>,
}

impl AnonymousIrcClient {
    /// Creates a new anonymous client targeting [`DEFAULT_IRC_WS_URL`].
    pub fn new() -> Self {
        Self::with_url(DEFAULT_IRC_WS_URL)
    }

    /// Creates a new anonymous client targeting a custom WebSocket URL.
    pub fn with_url(ws_url: impl Into<String>) -> Self {
        Self {
            ws_url: ws_url.into(),
            state: Mutex::new(AnonIrcState::default()),
        }
    }
}

impl Default for AnonymousIrcClient {
    fn default() -> Self {
        Self::new()
    }
}

#[async_trait]
impl IrcClient for AnonymousIrcClient {
    fn on_connect(&self, cb: OnIrcConnectFn) {
        self.state.lock().on_connect = Some(cb);
    }

    fn on_private_message(&self, cb: OnPrivateMessageFn) {
        self.state.lock().on_priv_msg = Some(cb);
    }

    fn on_clear_message(&self, cb: OnClearMessageFn) {
        self.state.lock().on_clear_msg = Some(cb);
    }

    fn on_clear_chat_message(&self, cb: OnClearChatFn) {
        self.state.lock().on_clear_chat = Some(cb);
    }

    fn on_user_notice_message(&self, cb: OnUserNoticeFn) {
        self.state.lock().on_user_notice = Some(cb);
    }

    fn join(&self, channels: &[String]) {
        let mut st = self.state.lock();
        for ch in channels {
            let clean = clean_irc_channel(ch);
            if !clean.is_empty() && !st.channels.contains(&clean) {
                st.channels.push(clean);
            }
        }
    }

    async fn connect(&self) -> Result<(), TwitchError> {
        let (shutdown_tx, mut shutdown_rx) = watch::channel(false);
        let channels = {
            let mut st = self.state.lock();
            st.shutdown_tx = Some(shutdown_tx);
            st.channels.clone()
        };

        let (ws_stream, _) = connect_async(&self.ws_url)
            .await
            .map_err(|e| TwitchError::WebSocket(format!("connect twitch irc ws: {e}")))?;
        let (mut write, mut read) = ws_stream.split();

        let anon_nick = format!(
            "justinfan{}",
            (Utc::now().timestamp_millis() % 89999) + 10000
        );
        for cmd in [
            "CAP REQ :twitch.tv/membership twitch.tv/tags twitch.tv/commands".to_string(),
            "PASS SCHMOOPIIE".to_string(),
            format!("NICK {anon_nick}"),
        ] {
            write
                .send(WsMessage::Text(cmd.into()))
                .await
                .map_err(|e| TwitchError::WebSocket(format!("irc send: {e}")))?;
        }
        for ch in &channels {
            write
                .send(WsMessage::Text(format!("JOIN #{ch}").into()))
                .await
                .map_err(|e| TwitchError::WebSocket(format!("irc join: {e}")))?;
        }

        loop {
            let frame = tokio::select! {
                _ = shutdown_rx.changed() => {
                    let _ = write.close().await;
                    return Err(TwitchError::ClientDisconnected);
                }
                msg = read.next() => msg,
            };

            let Some(msg) = frame else {
                return Err(TwitchError::ClientDisconnected);
            };
            let msg = match msg {
                Ok(m) => m,
                Err(e) => {
                    warn!("[Twitch IRC] WebSocket read error: {e}");
                    return Err(TwitchError::WebSocket(e.to_string()));
                }
            };

            let text = match msg {
                WsMessage::Text(t) => t.to_string(),
                WsMessage::Close(_) => return Err(TwitchError::ClientDisconnected),
                _ => continue,
            };

            for line in text.split("\r\n") {
                if line.is_empty() {
                    continue;
                }
                let Some(parsed) = parse_irc_line(line) else {
                    continue;
                };
                match parsed {
                    ParsedIrcMessage::Ping(payload) => {
                        debug!("[Twitch IRC] PING -> PONG");
                        if let Err(e) = write
                            .send(WsMessage::Text(format!("PONG :{payload}").into()))
                            .await
                        {
                            return Err(TwitchError::WebSocket(e.to_string()));
                        }
                    }
                    ParsedIrcMessage::Connected => {
                        let cb = self.state.lock().on_connect.clone();
                        if let Some(cb) = cb {
                            cb();
                        }
                    }
                    ParsedIrcMessage::PrivateMessage(pm) => {
                        let cb = self.state.lock().on_priv_msg.clone();
                        if let Some(cb) = cb {
                            cb(pm);
                        }
                    }
                    ParsedIrcMessage::ClearMessage(cm) => {
                        let cb = self.state.lock().on_clear_msg.clone();
                        if let Some(cb) = cb {
                            cb(cm);
                        }
                    }
                    ParsedIrcMessage::ClearChat(cc) => {
                        let cb = self.state.lock().on_clear_chat.clone();
                        if let Some(cb) = cb {
                            cb(cc);
                        }
                    }
                    ParsedIrcMessage::UserNotice(un) => {
                        let cb = self.state.lock().on_user_notice.clone();
                        if let Some(cb) = cb {
                            cb(un);
                        }
                    }
                }
            }
        }
    }

    fn disconnect(&self) {
        if let Some(tx) = self.state.lock().shutdown_tx.take() {
            let _ = tx.send(true);
        }
    }
}
