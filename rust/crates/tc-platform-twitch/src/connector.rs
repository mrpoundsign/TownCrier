//! Live Twitch connection manager coordinating anonymous IRC, EventSub WebSocket,
//! live stream polling, deduplication, and caches.
//!
//! Ported from Go `pkg/platform/twitch/connector.go`.

use std::collections::{HashMap, HashSet, VecDeque};
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, Utc};
use parking_lot::Mutex;
use tc_chat::{
    extract_mentions, normalize_hex_color, shift_emote_spans, strip_ctcp_action, EmoteSpan, Event,
    EventKind, ModerationAction, ModerationEvent,
};
use tokio::sync::watch;
use tracing::{debug, info, warn};

use crate::cheermotes::{extract_irc_cheermote_spans, CheermoteCatalog};
use crate::eventsub::{
    DEFAULT_EVENT_SUB_WS_URL, DEFAULT_FOLLOWER_CACHE_TTL, DEFAULT_HELIX_BASE_URL,
    DEFAULT_LIVE_POLL_INTERVAL, DEFAULT_OAUTH_VALIDATE_URL, DEFAULT_TWITCH_GQL_URL,
};
use crate::irc::{
    AnonymousIrcClient, ClearChatMessage, ClearMessage, IrcClient, IrcEmote, PrivateMessage,
    UserNoticeMessage,
};
use crate::moderation::AutoModHoldEvent;
use crate::oauth::OAuthManager;
use crate::TwitchError;

pub const DEFAULT_USER_LOOKUP_FOUND_TTL: Duration = Duration::from_secs(10 * 60);
pub const DEFAULT_USER_LOOKUP_MISSING_TTL: Duration = Duration::from_secs(60);
pub(crate) const MAX_USER_LOOKUP_CACHE_ENTRIES: usize = 512;
pub const DEFAULT_CHANNEL_INFO_CACHE_TTL: Duration = Duration::from_secs(60);
pub const DEFAULT_CHANNEL_INFO_MISSING_TTL: Duration = Duration::from_secs(30);
pub(crate) const MAX_CHANNEL_INFO_CACHE_ENTRIES: usize = 256;
pub(crate) const MAX_SEEN_EVENT_IDS: usize = 256;

/// Live Twitch connection state.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum ConnectionStatus {
    Disconnected,
    Connecting,
    WaitingForStream,
    Connected,
}

impl ConnectionStatus {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Disconnected => "disconnected",
            Self::Connecting => "connecting",
            Self::WaitingForStream => "waiting",
            Self::Connected => "connected",
        }
    }
}

/// Basic Twitch user profile metadata returned by Helix `GET /users`.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct UserInfo {
    pub id: String,
    pub login: String,
    pub display_name: String,
    pub profile_image_url: String,
    pub description: String,
    pub broadcaster_type: String,
    pub created_at: String,
}

/// Broadcaster's current or most recent stream metadata returned by Helix `GET /channels`.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ChannelInfo {
    pub broadcaster_id: String,
    pub broadcaster_login: String,
    pub broadcaster_name: String,
    pub title: String,
    pub category: String,
    pub category_id: String,
    pub language: String,
    pub tags: Vec<String>,
}

#[derive(Clone)]
pub(crate) struct FollowerCacheEntry {
    pub following: bool,
    pub checked_at: DateTime<Utc>,
}

#[derive(Clone)]
pub(crate) struct UserLookupCacheEntry {
    pub info: UserInfo,
    pub exists: bool,
    pub expires_at: DateTime<Utc>,
}

#[derive(Clone)]
pub(crate) struct ChannelInfoCacheEntry {
    pub info: ChannelInfo,
    pub found: bool,
    pub expires_at: DateTime<Utc>,
}

pub type OnEventFn = Arc<dyn Fn(Event) + Send + Sync>;
pub type OnModerationFn = Arc<dyn Fn(ModerationEvent) + Send + Sync>;
pub type OnAutoModHoldFn = Arc<dyn Fn(AutoModHoldEvent) + Send + Sync>;
pub type OnStatusChangeFn = Arc<dyn Fn(ConnectionStatus, String) + Send + Sync>;
pub type OnStreamLiveFn = Arc<dyn Fn(bool) + Send + Sync>;
pub type CheckLiveFuture = Pin<Box<dyn Future<Output = Result<bool, TwitchError>> + Send>>;
pub type CheckLiveFn = Arc<dyn Fn(String) -> CheckLiveFuture + Send + Sync>;
pub type CheckFollowerFuture = Pin<Box<dyn Future<Output = Result<bool, TwitchError>> + Send>>;
pub type CheckFollowerFn = Arc<dyn Fn(String, String, String) -> CheckFollowerFuture + Send + Sync>;
pub type IrcClientFactory = Arc<dyn Fn() -> Arc<dyn IrcClient> + Send + Sync>;

pub(crate) struct ConnectorState {
    pub client: Option<Arc<dyn IrcClient>>,
    pub irc_client_factory: Option<IrcClientFactory>,
    pub channel: String,
    pub broadcaster_id: String,
    pub status: ConnectionStatus,
    pub running: bool,
    pub is_live: bool,
    pub live_poll_cancel: Option<watch::Sender<bool>>,
    pub live_poll_interval: Duration,
    pub follower_cache: HashMap<String, FollowerCacheEntry>,
    pub follower_cache_ttl: Duration,
    pub user_lookup_cache: HashMap<String, UserLookupCacheEntry>,
    pub user_lookup_found_ttl: Duration,
    pub user_lookup_missing_ttl: Duration,
    pub channel_info_cache: HashMap<String, ChannelInfoCacheEntry>,
    pub channel_info_cache_ttl: Duration,
    pub channel_info_missing_ttl: Duration,
    pub check_follower_fn: Option<CheckFollowerFn>,
    pub gql_url: String,
    pub check_live_fn: Option<CheckLiveFn>,
    pub oauth: Option<OAuthManager>,
    pub bot_oauth: Option<OAuthManager>,
    pub event_sub_cancel: Option<watch::Sender<bool>>,
    pub event_sub_active: bool,
    pub event_sub_ws_url: String,
    pub event_sub_keepalive_grace: Duration,
    pub helix_base_url: String,
    pub oauth_validate_url: String,
    pub http_client: reqwest::Client,
    pub cheermotes: Option<Arc<CheermoteCatalog>>,
    pub seen_event_ids: HashSet<String>,
    pub seen_event_order: VecDeque<String>,
    pub on_event: Option<OnEventFn>,
    pub on_moderation: Option<OnModerationFn>,
    pub on_auto_mod_hold: Option<OnAutoModHoldFn>,
    pub on_status_change: Option<OnStatusChangeFn>,
    pub on_stream_live: Option<OnStreamLiveFn>,
}

pub(crate) struct ConnectorInner {
    pub state: Mutex<ConnectorState>,
}

/// Manages Twitch IRC and EventSub WebSocket connections for chat reading, alerts, and moderation.
#[derive(Clone)]
pub struct Connector {
    pub(crate) inner: Arc<ConnectorInner>,
}

impl Connector {
    /// Creates a new Twitch [`Connector`].
    pub fn new(
        on_event: Option<OnEventFn>,
        on_moderation: Option<OnModerationFn>,
        on_status_change: Option<OnStatusChangeFn>,
    ) -> Self {
        let http_client = reqwest::Client::builder()
            .timeout(Duration::from_secs(10))
            .build()
            .unwrap_or_default();
        Self {
            inner: Arc::new(ConnectorInner {
                state: Mutex::new(ConnectorState {
                    client: None,
                    irc_client_factory: None,
                    channel: String::new(),
                    broadcaster_id: String::new(),
                    status: ConnectionStatus::Disconnected,
                    running: false,
                    is_live: false,
                    live_poll_cancel: None,
                    live_poll_interval: DEFAULT_LIVE_POLL_INTERVAL,
                    follower_cache: HashMap::new(),
                    follower_cache_ttl: DEFAULT_FOLLOWER_CACHE_TTL,
                    user_lookup_cache: HashMap::new(),
                    user_lookup_found_ttl: DEFAULT_USER_LOOKUP_FOUND_TTL,
                    user_lookup_missing_ttl: DEFAULT_USER_LOOKUP_MISSING_TTL,
                    channel_info_cache: HashMap::new(),
                    channel_info_cache_ttl: DEFAULT_CHANNEL_INFO_CACHE_TTL,
                    channel_info_missing_ttl: DEFAULT_CHANNEL_INFO_MISSING_TTL,
                    check_follower_fn: None,
                    gql_url: DEFAULT_TWITCH_GQL_URL.to_string(),
                    check_live_fn: None,
                    oauth: None,
                    bot_oauth: None,
                    event_sub_cancel: None,
                    event_sub_active: false,
                    event_sub_ws_url: DEFAULT_EVENT_SUB_WS_URL.to_string(),
                    event_sub_keepalive_grace: Duration::ZERO,
                    helix_base_url: DEFAULT_HELIX_BASE_URL.to_string(),
                    oauth_validate_url: DEFAULT_OAUTH_VALIDATE_URL.to_string(),
                    http_client,
                    cheermotes: None,
                    seen_event_ids: HashSet::new(),
                    seen_event_order: VecDeque::new(),
                    on_event,
                    on_moderation,
                    on_auto_mod_hold: None,
                    on_status_change,
                    on_stream_live: None,
                }),
            }),
        }
    }

    pub(crate) fn emit_event(&self, mut ev: Event) {
        let cb = {
            let mut st = self.inner.state.lock();
            if st.on_event.is_none() {
                return;
            }
            if ev.avatar_url.is_empty() && !ev.user_name.is_empty() {
                let clean = ev
                    .user_name
                    .trim()
                    .trim_start_matches('@')
                    .trim()
                    .to_ascii_lowercase();
                if let Some(entry) = st.user_lookup_cache.get(&clean) {
                    if entry.exists && Utc::now() < entry.expires_at {
                        ev.avatar_url = entry.info.profile_image_url.clone();
                    }
                }
            }
            let id = ev.id.trim().to_string();
            if !id.is_empty() {
                if st.seen_event_ids.contains(&id) {
                    return;
                }
                if st.seen_event_order.len() >= MAX_SEEN_EVENT_IDS {
                    if let Some(evict) = st.seen_event_order.pop_front() {
                        st.seen_event_ids.remove(&evict);
                    }
                }
                st.seen_event_ids.insert(id.clone());
                st.seen_event_order.push_back(id);
            }
            st.on_event.clone()
        };
        if let Some(cb) = cb {
            cb(ev);
        }
    }

    #[cfg(test)]
    pub(crate) fn set_channel_and_broadcaster_for_test(&self, channel: &str, broadcaster_id: &str) {
        let mut st = self.inner.state.lock();
        st.channel = clean_channel_name(channel);
        st.broadcaster_id = broadcaster_id.to_string();
    }

    #[cfg(test)]
    pub(crate) fn set_running_for_test(&self, running: bool) {
        self.inner.state.lock().running = running;
    }

    /// Overrides the follower status check function (used in tests).
    pub fn set_check_follower_fn(&self, fn_opt: Option<CheckFollowerFn>) {
        self.inner.state.lock().check_follower_fn = fn_opt;
    }

    /// Overrides the per-user follower check cache TTL (default 30 minutes).
    pub fn set_follower_cache_ttl(&self, d: Duration) {
        if !d.is_zero() {
            self.inner.state.lock().follower_cache_ttl = d;
        }
    }

    /// Reports whether the Twitch connector can perform on-demand follower checks.
    pub fn can_check_followers(&self) -> bool {
        let st = self.inner.state.lock();
        if st.channel.is_empty() {
            return false;
        }
        if st.check_follower_fn.is_some() {
            return true;
        }
        st.oauth.as_ref().is_some_and(|o| o.has_token())
    }

    /// Records in the in-memory TTL cache that the user is currently following the channel.
    pub fn mark_user_following(&self, user_id: &str, user_login: &str) {
        let mut st = self.inner.state.lock();
        let entry = FollowerCacheEntry {
            following: true,
            checked_at: Utc::now(),
        };
        let id = user_id.trim();
        if !id.is_empty() {
            st.follower_cache.insert(format!("id:{id}"), entry.clone());
        }
        let login = user_login.trim().to_ascii_lowercase();
        if !login.is_empty() {
            st.follower_cache.insert(format!("login:{login}"), entry);
        }
    }

    /// Registers a callback invoked whenever the channel's live broadcast state changes.
    pub fn set_on_stream_state_change(&self, cb: Option<OnStreamLiveFn>) {
        self.inner.state.lock().on_stream_live = cb;
    }

    /// Overrides the live stream check function (used in tests).
    pub fn set_check_live_fn(&self, cb: Option<CheckLiveFn>) {
        self.inner.state.lock().check_live_fn = cb;
    }

    /// Overrides the periodic live stream check interval.
    pub fn set_live_poll_interval(&self, d: Duration) {
        if !d.is_zero() {
            self.inner.state.lock().live_poll_interval = d;
        }
    }

    /// Reports whether the connected Twitch channel is currently broadcasting live.
    pub fn is_live(&self) -> bool {
        self.inner.state.lock().is_live
    }

    /// Checks whether the specified channel (or configured channel if empty) is live.
    pub async fn check_live_channel(&self, channel: &str) -> Result<bool, TwitchError> {
        let (target, configured, already_live) = {
            let st = self.inner.state.lock();
            let t = if channel.is_empty() {
                st.channel.clone()
            } else {
                channel.to_string()
            };
            (t, st.channel.clone(), st.is_live)
        };
        if target.is_empty() {
            return Ok(false);
        }
        let matches_configured = configured.is_empty() || configured.eq_ignore_ascii_case(&target);
        if already_live && matches_configured {
            return Ok(true);
        }
        let live = self.check_channel_live(&target).await?;
        if live && matches_configured {
            self.set_stream_live(true);
        }
        Ok(live)
    }

    /// Performs an immediate live status check for the configured channel and updates stream state.
    pub async fn check_live(&self) -> Result<bool, TwitchError> {
        self.check_live_channel("").await
    }

    /// Attaches the Twitch OAuth manager for EventSub WebSocket subscriptions.
    pub fn set_oauth_manager(&self, oauth: Option<OAuthManager>) {
        self.inner.state.lock().oauth = oauth;
    }

    /// Overrides the anonymous IRC client constructor (primarily for testing).
    pub fn set_irc_client_factory(&self, factory: Option<IrcClientFactory>) {
        self.inner.state.lock().irc_client_factory = factory;
    }

    /// Overrides the Twitch GQL endpoint URL (used in tests).
    pub fn set_gql_url(&self, gql_url: impl Into<String>) {
        let u = gql_url.into();
        if !u.is_empty() {
            self.inner.state.lock().gql_url = u;
        }
    }

    /// Overrides the EventSub WebSocket, Helix API, OAuth validate URLs, and optional HTTP client.
    pub fn set_event_sub_endpoints(
        &self,
        ws_url: &str,
        helix_base_url: &str,
        validate_url: &str,
        http_client: Option<reqwest::Client>,
    ) {
        let mut st = self.inner.state.lock();
        if !ws_url.is_empty() {
            st.event_sub_ws_url = ws_url.to_string();
        }
        if !helix_base_url.is_empty() {
            st.helix_base_url = helix_base_url.to_string();
        }
        if !validate_url.is_empty() {
            st.oauth_validate_url = validate_url.to_string();
        }
        if let Some(c) = http_client {
            st.http_client = c;
        }
    }

    /// Overrides the extra grace period added to Twitch EventSub `keepalive_timeout_seconds`.
    pub fn set_event_sub_keepalive_grace(&self, d: Duration) {
        if !d.is_zero() {
            self.inner.state.lock().event_sub_keepalive_grace = d;
        }
    }

    /// Switches the active connection between Helix/EventSub mode (when OAuth is connected)
    /// and anonymous IRC + GQL mode (when OAuth is disconnected).
    pub fn refresh_oauth(&self) {
        let mut st = self.inner.state.lock();
        if !st.running || st.channel.is_empty() {
            Self::stop_event_sub_locked(&mut st);
            return;
        }
        let callbacks = self.connect_locked(&mut st);
        drop(st);
        fire_status_callbacks(callbacks);
    }

    /// Connects to the given Twitch channel (e.g. `"mrpoundsign"`).
    pub fn start(&self, channel: &str) -> Result<(), TwitchError> {
        let mut st = self.inner.state.lock();
        let mut clean = clean_channel_name(channel);
        if clean.is_empty() {
            if let Some(ref oauth) = st.oauth {
                if oauth.has_token() {
                    let (_, login, _) = oauth.stored_user();
                    clean = clean_channel_name(&login);
                }
            }
        }
        if clean.is_empty() {
            return Err(TwitchError::InvalidInput("empty channel name".into()));
        }

        let has_oauth = st.oauth.as_ref().is_some_and(|o| o.has_token());
        if st.running && st.channel == clean {
            let es_only = has_oauth && st.event_sub_cancel.is_some() && st.client.is_none();
            let irc_only = !has_oauth && st.client.is_some() && st.event_sub_cancel.is_none();
            if es_only || irc_only {
                return Ok(());
            }
        }

        st.channel = clean;
        st.running = true;
        let callbacks = self.connect_locked(&mut st);
        drop(st);
        fire_status_callbacks(callbacks);
        Ok(())
    }

    /// Disconnects from Twitch IRC/EventSub and terminates the connector.
    pub fn stop(&self) {
        let mut st = self.inner.state.lock();
        st.running = false;
        let mut cbs = Self::disconnect_locked(&mut st);
        if let Some(cb) =
            Self::update_status_locked(&mut st, ConnectionStatus::Disconnected, "Stopped")
        {
            cbs.status.push(cb);
        }
        drop(st);
        fire_status_callbacks(cbs);
    }

    /// Dynamically switches the target channel.
    pub fn set_channel(&self, channel: &str) -> Result<(), TwitchError> {
        let mut st = self.inner.state.lock();
        let clean = clean_channel_name(channel);
        if clean == st.channel {
            return Ok(());
        }
        st.channel = clean.clone();
        if !st.running {
            return Ok(());
        }
        let cbs = if clean.is_empty() {
            let mut cbs = Self::disconnect_locked(&mut st);
            if let Some(cb) = Self::update_status_locked(
                &mut st,
                ConnectionStatus::Disconnected,
                "No channel specified",
            ) {
                cbs.status.push(cb);
            }
            cbs
        } else {
            self.connect_locked(&mut st)
        };
        drop(st);
        fire_status_callbacks(cbs);
        Ok(())
    }

    /// Returns the current connection status.
    pub fn status(&self) -> ConnectionStatus {
        self.inner.state.lock().status
    }

    /// Returns the current channel name.
    pub fn channel(&self) -> String {
        self.inner.state.lock().channel.clone()
    }

    pub(crate) fn update_status_locked(
        st: &mut ConnectorState,
        status: ConnectionStatus,
        detail: impl Into<String>,
    ) -> Option<(OnStatusChangeFn, ConnectionStatus, String)> {
        st.status = status;
        st.on_status_change
            .clone()
            .map(|cb| (cb, status, detail.into()))
    }

    pub(crate) fn set_stream_live(&self, live: bool) {
        let cbs = {
            let mut st = self.inner.state.lock();
            if !st.running && live {
                return;
            }
            Self::set_stream_live_locked(&mut st, live)
        };
        fire_status_callbacks(cbs);
    }

    pub(crate) fn set_stream_live_locked(st: &mut ConnectorState, live: bool) -> PendingCallbacks {
        let mut cbs = PendingCallbacks::default();
        if st.is_live == live {
            return cbs;
        }
        st.is_live = live;
        if st.running
            && (st.client.is_some() || st.event_sub_active || st.event_sub_cancel.is_some())
            && st.status != ConnectionStatus::Disconnected
        {
            let ch = st.channel.clone();
            let status = if live {
                ConnectionStatus::Connected
            } else {
                ConnectionStatus::WaitingForStream
            };
            if let Some(scb) = Self::update_status_locked(st, status, format!("#{ch}")) {
                cbs.status.push(scb);
            }
        }
        if let Some(fn_live) = st.on_stream_live.clone() {
            cbs.live.push((fn_live, live));
        }
        cbs
    }

    pub(crate) fn stop_event_sub_locked(st: &mut ConnectorState) {
        if let Some(tx) = st.event_sub_cancel.take() {
            let _ = tx.send(true);
        }
        st.event_sub_active = false;
    }

    pub(crate) fn stop_live_poll_locked(st: &mut ConnectorState) {
        if let Some(tx) = st.live_poll_cancel.take() {
            let _ = tx.send(true);
        }
    }

    fn disconnect_locked(st: &mut ConnectorState) -> PendingCallbacks {
        Self::stop_live_poll_locked(st);
        Self::stop_event_sub_locked(st);
        let cbs = Self::set_stream_live_locked(st, false);
        st.broadcaster_id.clear();
        st.cheermotes = None;
        st.follower_cache.clear();
        if let Some(client) = st.client.take() {
            client.disconnect();
        }
        cbs
    }

    fn connect_locked(&self, st: &mut ConnectorState) -> PendingCallbacks {
        let mut cbs = Self::disconnect_locked(st);
        let ch = st.channel.clone();
        if ch.is_empty() {
            return cbs;
        }
        if let Some(scb) = Self::update_status_locked(
            st,
            ConnectionStatus::Connecting,
            format!("Connecting to #{ch}..."),
        ) {
            cbs.status.push(scb);
        }

        // When OAuth is connected, use official Twitch Helix + EventSub WebSocket.
        if st.oauth.as_ref().is_some_and(|o| o.has_token()) {
            self.start_event_sub_locked(st);
            self.start_live_poll_locked(st, ch);
            return cbs;
        }

        let client: Arc<dyn IrcClient> = match st.irc_client_factory {
            Some(ref factory) => factory(),
            None => Arc::new(AnonymousIrcClient::new()),
        };

        let c_conn = self.clone();
        let ch_conn = ch.clone();
        client.on_connect(Arc::new(move || {
            let pending = {
                let mut st = c_conn.inner.state.lock();
                if st.running && st.channel == ch_conn {
                    let status = if st.is_live {
                        ConnectionStatus::Connected
                    } else {
                        ConnectionStatus::WaitingForStream
                    };
                    info!("[Twitch] Connected to #{ch_conn} (isLive={})", st.is_live);
                    Self::update_status_locked(&mut st, status, format!("#{ch_conn}"))
                } else {
                    None
                }
            };
            if let Some((cb, status, detail)) = pending {
                cb(status, detail);
            }
        }));

        let c_pm = self.clone();
        client.on_private_message(Arc::new(move |msg| c_pm.handle_private_message(msg)));

        let c_cm = self.clone();
        client.on_clear_message(Arc::new(move |msg| c_cm.handle_clear_message(msg)));

        let c_cc = self.clone();
        client.on_clear_chat_message(Arc::new(move |msg| c_cc.handle_clear_chat(msg)));

        let c_un = self.clone();
        client.on_user_notice_message(Arc::new(move |msg| c_un.handle_user_notice(msg)));

        client.join(std::slice::from_ref(&ch));
        st.client = Some(client.clone());

        let c_run = self.clone();
        let target_ch = ch.clone();
        tokio::spawn(async move {
            let err = client.connect().await;
            let pending = {
                let mut st = c_run.inner.state.lock();
                let mut p = PendingCallbacks::default();
                let same = st
                    .client
                    .as_ref()
                    .is_some_and(|cur| Arc::ptr_eq(cur, &client));
                if same {
                    st.client = None;
                    if st.running {
                        p = Self::set_stream_live_locked(&mut st, false);
                        if let Some(scb) = Self::update_status_locked(
                            &mut st,
                            ConnectionStatus::Disconnected,
                            format!("Disconnected from #{target_ch}"),
                        ) {
                            p.status.push(scb);
                        }
                    }
                }
                p
            };
            fire_status_callbacks(pending);
            if let Err(e) = err {
                if !e.is_client_disconnected() {
                    warn!("[Twitch] Connection error for #{target_ch}: {e}");
                }
            }
        });

        self.start_live_poll_locked(st, ch);
        cbs
    }

    /// Processes an inbound IRC `PRIVMSG` and emits a normalized [`tc_chat::Event`].
    pub fn handle_private_message(&self, msg: PrivateMessage) {
        let (has_listener, configured_ch, has_oauth, catalog) = {
            let st = self.inner.state.lock();
            (
                st.on_event.is_some(),
                st.channel.clone(),
                st.oauth.as_ref().is_some_and(|o| o.has_token()),
                st.cheermotes.clone(),
            )
        };
        if !has_listener {
            return;
        }

        let mut roles = extract_roles(&msg.user.badges);
        if !configured_ch.is_empty()
            && clean_channel_name(&msg.user.name) == configured_ch
            && !roles.iter().any(|r| r == "broadcaster")
        {
            roles.push("broadcaster".to_string());
        }
        debug!(
            "[Twitch] PRIVMSG received: author={:?} roles={:?} msg={:?}",
            msg.user.name, roles, msg.message
        );

        let (msg_text_ref, ctcp_action, action_prefix_runes) = strip_ctcp_action(&msg.message);
        let msg_text = msg_text_ref.to_string();
        let is_action = msg.action || ctcp_action;
        let mut emotes = map_emotes(&msg.emotes);
        if action_prefix_runes > 0 {
            emotes = shift_emote_spans(
                &emotes,
                -(action_prefix_runes as isize),
                Some(msg_text.chars().count()),
            );
        }
        if msg.bits > 0 {
            let cheer_spans = extract_irc_cheermote_spans(&msg_text, &emotes, catalog.as_deref());
            if !cheer_spans.is_empty() {
                emotes.extend(cheer_spans);
                emotes.sort_by_key(|sp| sp.start);
            }
        }

        let mut kind = EventKind::Message;
        let mut amount = 0.0;
        let mut unit_amount = 0.0;
        let mut currency = String::new();
        let mut count = 0;
        let mut reward_title = String::new();
        let mut reward_id = msg.custom_reward_id.trim().to_string();
        if reward_id.is_empty() {
            if let Some(v) = msg.tags.get("custom-reward-id") {
                reward_id = v.trim().to_string();
            }
        }
        let msg_id_tag = msg.tags.get("msg-id").map(|s| s.trim()).unwrap_or("");

        if msg.bits > 0 {
            kind = EventKind::Cheer;
            amount = msg.bits as f64;
            unit_amount = 1.0;
            count = msg.bits;
            currency = "bits".to_string();
        } else {
            match msg_id_tag {
                "highlighted-message" => {
                    kind = EventKind::Redemption;
                    reward_title = "Highlight My Message".to_string();
                }
                "gigantified-emote-message" => {
                    kind = EventKind::Redemption;
                    reward_title = "Gigantified Emote".to_string();
                }
                "animated-message" => {
                    kind = EventKind::Redemption;
                    reward_title = "Message Effects".to_string();
                }
                _ => {
                    if !reward_id.is_empty() && !has_oauth {
                        kind = EventKind::Redemption;
                    }
                }
            }
        }

        let display_name = if msg.user.display_name.is_empty() {
            msg.user.name.clone()
        } else {
            msg.user.display_name.clone()
        };

        let ch = {
            let c = clean_channel_name(&msg.channel);
            if c.is_empty() {
                configured_ch
            } else {
                c
            }
        };

        let mut is_reply = false;
        let mut reply_to_user = String::new();
        let mut reply_to_text = String::new();
        if let Some(ref rep) = msg.reply {
            if !rep.parent_msg_id.is_empty()
                || !rep.parent_user_login.is_empty()
                || !rep.parent_display_name.is_empty()
            {
                is_reply = true;
                let u = rep.parent_user_login.trim();
                reply_to_user = if u.is_empty() {
                    rep.parent_display_name.trim().to_string()
                } else {
                    u.to_string()
                };
                reply_to_text = rep.parent_msg_body.trim().to_string();
            }
        }

        let ev = Event {
            id: msg.id.clone(),
            platform: "twitch".into(),
            channel: ch,
            kind,
            timestamp: msg.time,
            user_id: msg.user.id.clone(),
            user_name: msg.user.name.clone(),
            display_name,
            user_color: extract_twitch_irc_color(&msg.user.color, &msg.tags),
            roles,
            is_bot_signal: has_twitch_bot_badge(&msg.user.badges),
            is_action,
            is_reply,
            reply_to_user,
            reply_to_text,
            mentions: extract_mentions(&msg_text),
            text: msg_text,
            emote_spans: emotes,
            amount,
            unit_amount,
            currency,
            count,
            reward_id,
            reward_title,
            raw: serde_json::to_value(&msg).ok(),
            ..Default::default()
        };
        self.emit_event(ev);
    }

    /// Processes an inbound IRC `CLEARMSG`.
    pub fn handle_clear_message(&self, msg: ClearMessage) {
        if msg.target_msg_id.is_empty() {
            return;
        }
        let (cb, configured_ch) = {
            let st = self.inner.state.lock();
            (st.on_moderation.clone(), st.channel.clone())
        };
        let Some(cb) = cb else {
            return;
        };
        let ch = {
            let c = clean_channel_name(&msg.channel);
            if c.is_empty() {
                configured_ch
            } else {
                c
            }
        };
        cb(ModerationEvent {
            platform: "twitch".into(),
            channel: ch,
            action: ModerationAction::DeleteMessage,
            target_message_id: msg.target_msg_id,
            target_user_id: String::new(),
            timestamp: Utc::now(),
        });
    }

    /// Processes an inbound IRC `CLEARCHAT`.
    pub fn handle_clear_chat(&self, msg: ClearChatMessage) {
        let (cb, configured_ch) = {
            let st = self.inner.state.lock();
            (st.on_moderation.clone(), st.channel.clone())
        };
        let Some(cb) = cb else {
            return;
        };
        let ch = {
            let c = clean_channel_name(&msg.channel);
            if c.is_empty() {
                configured_ch
            } else {
                c
            }
        };
        if msg.target_username.is_empty() {
            cb(ModerationEvent {
                platform: "twitch".into(),
                channel: ch,
                action: ModerationAction::ClearChat,
                target_message_id: String::new(),
                target_user_id: String::new(),
                timestamp: Utc::now(),
            });
            return;
        }
        let target = if msg.target_username.is_empty() {
            msg.target_user_id
        } else {
            msg.target_username
        };
        cb(ModerationEvent {
            platform: "twitch".into(),
            channel: ch,
            action: ModerationAction::BanUser,
            target_message_id: String::new(),
            target_user_id: target,
            timestamp: Utc::now(),
        });
    }

    /// Processes an inbound IRC `USERNOTICE`.
    pub fn handle_user_notice(&self, msg: UserNoticeMessage) {
        let (has_listener, configured_ch) = {
            let st = self.inner.state.lock();
            (st.on_event.is_some(), st.channel.clone())
        };
        if !has_listener {
            return;
        }

        let display_name = if msg.user.display_name.is_empty() {
            msg.user.name.clone()
        } else {
            msg.user.display_name.clone()
        };
        let roles = extract_roles(&msg.user.badges);
        let emotes = map_emotes(&msg.emotes);
        let sub_tier = msg
            .msg_params
            .get("msg-param-sub-plan")
            .map(|p| format_twitch_sub_plan(p))
            .unwrap_or_default();

        let param = |k: &str| msg.msg_params.get(k).map(|s| s.as_str()).unwrap_or("");

        let kind: EventKind;
        let text: String;
        let mut months = 0;
        let mut count = 0;
        let mut amount = 0.0;
        let mut currency = String::new();
        let mut item_name = String::new();
        let mut reward_title = String::new();
        let mut recipient = String::new();

        match msg.msg_id.as_str() {
            "sub" => {
                kind = EventKind::Sub;
                text = msg.message.clone();
                months = 1;
                count = 1;
            }
            "resub" => {
                kind = EventKind::Resub;
                text = msg.message.clone();
                let m = param("msg-param-cumulative-months")
                    .parse::<i32>()
                    .unwrap_or(0);
                months = if m > 0 { m } else { 1 };
                count = 1;
            }
            "subgift" | "anonsubgift" => {
                kind = EventKind::GiftSub;
                let r = param("msg-param-recipient-display-name");
                recipient = if r.is_empty() {
                    param("msg-param-recipient-user-name").to_string()
                } else {
                    r.to_string()
                };
                text = format!("gifted a subscription to {recipient}");
                count = 1;
            }
            "submysterygift" => {
                kind = EventKind::GiftSub;
                let c = param("msg-param-mass-gift-count")
                    .parse::<i32>()
                    .unwrap_or(0);
                count = if c > 0 { c } else { 1 };
                text = format!("gifted {count} community subscriptions!");
            }
            "primepaidupgrade" => {
                kind = EventKind::SubUpgrade;
                text = msg.message.clone();
                count = 1;
                item_name = if !sub_tier.is_empty() {
                    format!("Upgraded from a Prime subscription to {sub_tier}")
                } else {
                    "Upgraded from a Prime subscription".to_string()
                };
            }
            "giftpaidupgrade" | "anongiftpaidupgrade" => {
                kind = EventKind::SubUpgrade;
                text = msg.message.clone();
                count = 1;
                let s = {
                    let s1 = param("msg-param-sender-name").trim();
                    if s1.is_empty() {
                        param("msg-param-sender-login").trim()
                    } else {
                        s1
                    }
                };
                if !s.is_empty() && msg.msg_id != "anongiftpaidupgrade" {
                    recipient = s.to_string();
                    item_name = format!("Upgraded a gift subscription from {s}");
                } else {
                    item_name = "Upgraded a gift subscription".to_string();
                }
            }
            "standardpayforward" | "communitypayforward" => {
                kind = EventKind::SubUpgrade;
                text = msg.message.clone();
                count = 1;
                let r = {
                    let r1 = param("msg-param-recipient-display-name").trim();
                    if r1.is_empty() {
                        param("msg-param-recipient-user-name").trim()
                    } else {
                        r1
                    }
                };
                if !r.is_empty() {
                    recipient = r.to_string();
                    item_name = format!("Paid forward a gift subscription to {r}");
                } else {
                    item_name = "Paid forward a gift subscription to the community".to_string();
                }
            }
            "extendsub" => {
                kind = EventKind::SubUpgrade;
                text = msg.message.clone();
                count = 1;
                let m = param("msg-param-cumulative-months")
                    .parse::<i32>()
                    .unwrap_or(0);
                if m > 0 {
                    months = m;
                }
                item_name = "Extended subscription".to_string();
            }
            "viewermilestone" => {
                let category = param("msg-param-category").trim().to_ascii_lowercase();
                if !category.is_empty() && category != "watch-streak" && category != "watch_streak"
                {
                    return;
                }
                kind = EventKind::WatchStreak;
                text = msg.message.clone();
                let v = param("msg-param-value").trim().parse::<i32>().unwrap_or(0);
                count = if v > 0 { v } else { 1 };
                let pts = param("msg-param-copoReward")
                    .trim()
                    .parse::<i32>()
                    .unwrap_or(0);
                if pts > 0 {
                    amount = pts as f64;
                    currency = "points".to_string();
                }
            }
            "bitsbadgetier" => {
                kind = EventKind::BitsBadgeTier;
                text = msg.message.clone();
                if let Ok(t) = param("msg-param-threshold").trim().parse::<i32>() {
                    count = t;
                    amount = t as f64;
                }
                currency = "bits".to_string();
            }
            "announcement" => {
                kind = EventKind::Announcement;
                text = msg.message.clone();
            }
            "charitydonation" | "charity_donation" => {
                kind = EventKind::CharityDonation;
                text = msg.message.clone();
                let (amt, curr) = parse_twitch_charity_amount(
                    param("msg-param-donation-amount"),
                    param("msg-param-donation-currency"),
                    param("msg-param-exponent"),
                );
                amount = amt;
                currency = curr;
                reward_title = param("msg-param-charity-name").trim().to_string();
                item_name = reward_title.clone();
            }
            "raid" => {
                kind = EventKind::Raid;
                count = param("msg-param-viewerCount")
                    .trim()
                    .parse::<i32>()
                    .unwrap_or(0);
                text = format!("raided with {count} viewers!");
            }
            _ => return,
        }

        let ch = {
            let c = clean_channel_name(&msg.channel);
            if c.is_empty() {
                configured_ch
            } else {
                c
            }
        };

        let ev = Event {
            id: msg.id.clone(),
            platform: "twitch".into(),
            channel: ch,
            kind,
            timestamp: msg.time,
            user_id: msg.user.id.clone(),
            user_name: msg.user.name.clone(),
            display_name,
            user_color: extract_twitch_irc_color(&msg.user.color, &msg.tags),
            roles,
            is_bot_signal: has_twitch_bot_badge(&msg.user.badges),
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
            raw: serde_json::to_value(&msg).ok(),
            ..Default::default()
        };
        self.emit_event(ev);
    }
}

#[derive(Default)]
pub(crate) struct PendingCallbacks {
    pub status: Vec<(OnStatusChangeFn, ConnectionStatus, String)>,
    pub live: Vec<(OnStreamLiveFn, bool)>,
}

pub(crate) fn fire_status_callbacks(pending: PendingCallbacks) {
    for (cb, status, detail) in pending.status {
        cb(status, detail);
    }
    for (cb, live) in pending.live {
        cb(live);
    }
}

pub(crate) fn parse_twitch_charity_amount(
    raw_val: &str,
    raw_currency: &str,
    raw_exponent: &str,
) -> (f64, String) {
    let mut val = raw_val.trim().parse::<f64>().unwrap_or(0.0);
    let exp = raw_exponent.trim().parse::<usize>().unwrap_or(0);
    for _ in 0..exp {
        val /= 10.0;
    }
    let curr = {
        let c = raw_currency.trim().to_ascii_uppercase();
        if c.is_empty() {
            "USD".to_string()
        } else {
            c
        }
    };
    (val, curr)
}

pub(crate) fn format_twitch_sub_plan(plan: &str) -> String {
    match plan.trim() {
        "Prime" => "Prime".to_string(),
        "1000" => "Tier 1".to_string(),
        "2000" => "Tier 2".to_string(),
        "3000" => "Tier 3".to_string(),
        _ => String::new(),
    }
}

pub(crate) fn has_twitch_bot_badge(badges: &HashMap<String, i32>) -> bool {
    badges.contains_key("bot-badge")
}

/// Extracts normalized TownCrier roles from Twitch IRC badge map.
pub fn extract_roles(badges: &HashMap<String, i32>) -> Vec<String> {
    let mut roles = Vec::new();
    if badges.contains_key("broadcaster") {
        roles.push("broadcaster".to_string());
    }
    if badges.contains_key("moderator") {
        roles.push("mod".to_string());
    }
    if badges.contains_key("vip") {
        roles.push("vip".to_string());
    }
    if badges.contains_key("subscriber") {
        roles.push("subscriber".to_string());
    }
    roles
}

/// Converts Twitch IRC emote metadata (inclusive end) into [`EmoteSpan`]s (exclusive end).
pub fn map_emotes(twitch_emotes: &[IrcEmote]) -> Vec<EmoteSpan> {
    let mut spans = Vec::new();
    for em in twitch_emotes {
        let img_url = if em.id.is_empty() {
            String::new()
        } else {
            format!(
                "https://static-cdn.jtvnw.net/emoticons/v2/{}/default/dark/1.0",
                em.id
            )
        };
        for pos in &em.positions {
            spans.push(EmoteSpan {
                start: pos.start,
                end: pos.end + 1,
                id: em.id.clone(),
                name: em.name.clone(),
                owner_id: String::new(),
                url: img_url.clone(),
                bits: 0,
                color: String::new(),
            });
        }
    }
    spans
}

fn extract_twitch_irc_color(user_color: &str, tags: &HashMap<String, String>) -> String {
    let c = user_color.trim();
    if !c.is_empty() {
        return normalize_hex_color(c);
    }
    if let Some(tc) = tags.get("color") {
        return normalize_hex_color(tc);
    }
    String::new()
}

/// Normalizes a Twitch channel name by trimming whitespace, stripping leading `#`, and lowercasing.
pub fn clean_channel_name(channel: &str) -> String {
    channel.trim().trim_start_matches('#').to_ascii_lowercase()
}
