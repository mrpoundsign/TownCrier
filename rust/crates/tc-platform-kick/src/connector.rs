//! Kick Pusher WebSocket connector, channel resolver, follower & avatar TTL caches.
//!
//! Ported from Go `pkg/platform/kick/connector.go`.

use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::{Duration, Instant};

use chrono::{DateTime, Utc};
use futures_util::{SinkExt, StreamExt};
use parking_lot::Mutex;
use serde_json::{json, Value};
use tc_chat::{Event, EventKind, ModerationEvent};
use tokio::sync::watch;
use tokio::task::JoinHandle;
use tokio_tungstenite::connect_async;
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::http::HeaderValue;
use tokio_tungstenite::tungstenite::Message;
use tracing::{info, warn};
use url::Url;

use crate::error::KickError;
use crate::oauth::{OAuthManager, DEFAULT_KICK_PUBLIC_API_BASE_URL};
use crate::parser::{as_i64, as_map, as_string, parse_pusher_frame, parse_stream_state_event};

/// Live Kick Pusher connection state.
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

impl std::fmt::Display for ConnectionStatus {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(self.as_str())
    }
}

pub const DEFAULT_PUSHER_APP_KEY: &str = "34bf7a0ff419a2a775b9";
pub const DEFAULT_PUSHER_WS_URL: &str = "wss://ws-us2.pusher.com/app/34bf7a0ff419a2a775b9?protocol=7&client=js&version=8.4.0-rc2&flash=false";
pub const DEFAULT_KICK_API_BASE: &str = "https://kick.com";
pub const DEFAULT_FOLLOWER_CACHE_TTL: Duration = Duration::from_secs(30 * 60);

const DEFAULT_RECONNECT_DELAY: Duration = Duration::from_secs(5);
const DEFAULT_PING_PERIOD: Duration = Duration::from_secs(50);
const DEFAULT_LIVE_POLL_PERIOD: Duration = Duration::from_secs(60);
const DEFAULT_USER_AGENT: &str = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36";

const DEFAULT_AVATAR_FOUND_TTL: Duration = Duration::from_secs(30 * 60);
const DEFAULT_AVATAR_MISSING_TTL: Duration = Duration::from_secs(10 * 60);
const MAX_AVATAR_CACHE_ENTRIES: usize = 512;

/// Resolved Kick Pusher identifiers and live status for a channel.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct ChannelInfo {
    pub channel_id: i64,
    pub chatroom_id: i64,
    pub is_live: bool,
}

pub type EventCallback = Arc<dyn Fn(Event) + Send + Sync>;
pub type ModerationCallback = Arc<dyn Fn(ModerationEvent) + Send + Sync>;
pub type StatusCallback = Arc<dyn Fn(ConnectionStatus, String) + Send + Sync>;
pub type StreamStateCallback = Arc<dyn Fn(bool) + Send + Sync>;
pub type CheckLiveFn = Arc<
    dyn Fn(String) -> Pin<Box<dyn Future<Output = Result<bool, KickError>> + Send>> + Send + Sync,
>;
pub type CheckFollowerFn = Arc<
    dyn Fn(
            String,
            String,
        )
            -> Pin<Box<dyn Future<Output = Result<(bool, Option<DateTime<Utc>>), KickError>> + Send>>
        + Send
        + Sync,
>;

/// Parses a Kick channel input (`slug`, `@handle`, `https://kick.com/<slug>`,
/// numeric `chatroom_id`, `slug#chatroom_id`, or `slug#channel_id:chatroom_id`)
/// into a clean lowercase slug and [`ChannelInfo`].
pub fn normalize_channel_info(raw: &str) -> (String, ChannelInfo) {
    let owned;
    let mut trimmed = raw.trim();
    if trimmed.is_empty() {
        return (String::new(), ChannelInfo::default());
    }

    if trimmed.starts_with("http://") || trimmed.starts_with("https://") {
        if let Ok(u) = Url::parse(trimmed) {
            if let Some(first) = u.path().trim_matches('/').split('/').next() {
                if !first.is_empty() {
                    owned = first.to_string();
                    trimmed = owned.as_str();
                }
            }
        }
    }

    trimmed = trimmed.trim_start_matches('@');

    // Support "slug#channel_id:chatroom_id", "slug#chatroom_id", or "slug:chatroom_id"
    for sep in ['#', ':'] {
        if let Some((before, after)) = trimmed.split_once(sep) {
            let mut slug = before.trim().to_lowercase();
            let after = after.trim();
            if let Some((ch_str, cr_str)) = after.split_once(':') {
                if let (Ok(ch_id), Ok(cr_id)) =
                    (ch_str.trim().parse::<i64>(), cr_str.trim().parse::<i64>())
                {
                    if cr_id > 0 {
                        if slug.is_empty() {
                            slug = cr_id.to_string();
                        }
                        return (
                            slug,
                            ChannelInfo {
                                channel_id: ch_id,
                                chatroom_id: cr_id,
                                is_live: false,
                            },
                        );
                    }
                }
            }
            if let Ok(id) = after.parse::<i64>() {
                if id > 0 {
                    if slug.is_empty() {
                        slug = id.to_string();
                    }
                    return (
                        slug,
                        ChannelInfo {
                            channel_id: 0,
                            chatroom_id: id,
                            is_live: false,
                        },
                    );
                }
            }
        }
    }

    // Direct numeric chatroom ID
    if let Ok(id) = trimmed.parse::<i64>() {
        if id > 0 {
            return (
                trimmed.to_string(),
                ChannelInfo {
                    channel_id: 0,
                    chatroom_id: id,
                    is_live: false,
                },
            );
        }
    }

    (trimmed.to_lowercase(), ChannelInfo::default())
}

/// Percent-encodes a single URL path segment per RFC 3986 unreserved characters.
pub(crate) fn encode_path_segment(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'~') {
            out.push(b as char);
        } else {
            out.push_str(&format!("%{b:02X}"));
        }
    }
    out
}

/// Queries Kick's public channel endpoints to resolve a channel slug into its
/// `channel_id`, `chatroom_id`, and `is_live` status.
pub async fn resolve_channel_info(
    client: &reqwest::Client,
    api_base_url: &str,
    slug: &str,
) -> Result<ChannelInfo, KickError> {
    let base = {
        let trimmed = api_base_url.trim_end_matches('/');
        if trimmed.is_empty() {
            DEFAULT_KICK_API_BASE
        } else {
            trimmed
        }
    };
    let esc = encode_path_segment(slug);
    let endpoints = [
        format!("{base}/api/v2/channels/{esc}"),
        format!("{base}/api/v1/channels/{esc}"),
        format!("{base}/api/v2/channels/{esc}/chatroom"),
    ];

    let mut combined = ChannelInfo::default();
    let mut last_err: Option<KickError> = None;

    for ep in endpoints {
        match fetch_channel_info_from_endpoint(client, &ep).await {
            Ok(info) => {
                if combined.channel_id <= 0 && info.channel_id > 0 {
                    combined.channel_id = info.channel_id;
                }
                if combined.chatroom_id <= 0 && info.chatroom_id > 0 {
                    combined.chatroom_id = info.chatroom_id;
                }
                if info.is_live {
                    combined.is_live = true;
                }
                if combined.channel_id > 0 && combined.chatroom_id > 0 {
                    return Ok(combined);
                }
            }
            Err(err) => last_err = Some(err),
        }
    }

    if combined.chatroom_id > 0 {
        return Ok(combined);
    }
    if let Some(err) = last_err {
        return Err(err);
    }
    Err(KickError::Other(format!(
        "could not resolve chatroom_id for Kick channel {slug:?}"
    )))
}

async fn fetch_channel_info_from_endpoint(
    client: &reqwest::Client,
    endpoint: &str,
) -> Result<ChannelInfo, KickError> {
    let resp = client
        .get(endpoint)
        .header("Accept", "application/json, text/plain, */*")
        .header("Accept-Language", "en-US,en;q=0.9")
        .header("User-Agent", DEFAULT_USER_AGENT)
        .header("Referer", "https://kick.com/")
        .send()
        .await?;

    let status = resp.status();
    if !status.is_success() {
        return Err(KickError::ApiStatus {
            status: status.as_u16(),
            body: format!("from {endpoint}"),
        });
    }

    let body: Value = resp.json().await?;
    let Some(m) = body.as_object() else {
        return Err(KickError::Other(
            "channel info response not an object".into(),
        ));
    };

    let is_live = if let Some(ls) = as_map(m.get("livestream")).filter(|l| !l.is_empty()) {
        ls.get("is_live").and_then(Value::as_bool).unwrap_or(true)
    } else {
        m.get("is_live").and_then(Value::as_bool).unwrap_or(false)
    };

    // 1. Nested {"id": <channel_id>, "chatroom": {"id": <chatroom_id>}}
    if let Some(cr) = as_map(m.get("chatroom")).filter(|c| !c.is_empty()) {
        let cr_id = as_i64(cr.get("id"));
        let mut ch_id = as_i64(m.get("id"));
        if ch_id <= 0 {
            ch_id = as_i64(cr.get("channel_id"));
        }
        if cr_id > 0 {
            return Ok(ChannelInfo {
                channel_id: ch_id,
                chatroom_id: cr_id,
                is_live,
            });
        }
    }

    // 2. Direct {"id": 12345} (from /api/v2/channels/<slug>/chatroom)
    let id = as_i64(m.get("id"));
    if id > 0 {
        let ch_id = as_i64(m.get("channel_id"));
        return Ok(ChannelInfo {
            channel_id: ch_id,
            chatroom_id: id,
            is_live,
        });
    }

    Err(KickError::Other("chatroom id not found in response".into()))
}

#[derive(Clone)]
struct FollowerCacheEntry {
    is_following: bool,
    followed_at: Option<DateTime<Utc>>,
    checked_at: Instant,
}

#[derive(Clone)]
struct AvatarCacheEntry {
    url: String,
    expires_at: Instant,
}

struct ConnectorState {
    http_client: reqwest::Client,
    api_base_url: String,
    public_api_url: String,
    ws_url: String,
    oauth: Option<OAuthManager>,
    reconnect_delay: Duration,
    ping_period: Duration,
    live_poll_period: Duration,
    follower_cache_ttl: Duration,
    channel: String,
    status: ConnectionStatus,
    status_detail: String,
    running: bool,
    is_live: bool,
    shutdown_tx: Option<watch::Sender<bool>>,
    task: Option<JoinHandle<()>>,
    on_event: Option<EventCallback>,
    on_moderation: Option<ModerationCallback>,
    on_status_change: Option<StatusCallback>,
    on_stream_state_change: Option<StreamStateCallback>,
    check_live_fn: Option<CheckLiveFn>,
    check_follower_fn: Option<CheckFollowerFn>,
    follower_cache: HashMap<String, FollowerCacheEntry>,
    avatar_cache: HashMap<String, AvatarCacheEntry>,
}

struct ConnectorInner {
    state: Mutex<ConnectorState>,
}

impl Drop for ConnectorInner {
    fn drop(&mut self) {
        let st = self.state.get_mut();
        if let Some(tx) = st.shutdown_tx.take() {
            let _ = tx.send(true);
        }
        if let Some(task) = st.task.take() {
            task.abort();
        }
    }
}

/// Manages Kick live chat and event streaming via Pusher WebSocket.
#[derive(Clone)]
pub struct Connector {
    inner: Arc<ConnectorInner>,
}

impl Connector {
    /// Creates a new Kick Pusher WebSocket connector.
    pub fn new(
        on_event: Option<EventCallback>,
        on_moderation: Option<ModerationCallback>,
        on_status_change: Option<StatusCallback>,
    ) -> Self {
        let http_client = reqwest::Client::builder()
            .timeout(Duration::from_secs(10))
            .build()
            .unwrap_or_default();

        Self {
            inner: Arc::new(ConnectorInner {
                state: Mutex::new(ConnectorState {
                    http_client,
                    api_base_url: DEFAULT_KICK_API_BASE.to_string(),
                    public_api_url: DEFAULT_KICK_PUBLIC_API_BASE_URL.to_string(),
                    ws_url: DEFAULT_PUSHER_WS_URL.to_string(),
                    oauth: None,
                    reconnect_delay: DEFAULT_RECONNECT_DELAY,
                    ping_period: DEFAULT_PING_PERIOD,
                    live_poll_period: DEFAULT_LIVE_POLL_PERIOD,
                    follower_cache_ttl: DEFAULT_FOLLOWER_CACHE_TTL,
                    channel: String::new(),
                    status: ConnectionStatus::Disconnected,
                    status_detail: String::new(),
                    running: false,
                    is_live: false,
                    shutdown_tx: None,
                    task: None,
                    on_event,
                    on_moderation,
                    on_status_change,
                    on_stream_state_change: None,
                    check_live_fn: None,
                    check_follower_fn: None,
                    follower_cache: HashMap::new(),
                    avatar_cache: HashMap::new(),
                }),
            }),
        }
    }

    /// Overrides the Kick channel API, Public API v1, Pusher WebSocket URLs, and HTTP client (used in tests).
    pub fn set_endpoints(
        &self,
        api_base_url: Option<&str>,
        public_api_url: Option<&str>,
        ws_url: Option<&str>,
        http_client: Option<reqwest::Client>,
    ) {
        let mut st = self.inner.state.lock();
        if let Some(u) = api_base_url.filter(|s| !s.is_empty()) {
            st.api_base_url = u.trim_end_matches('/').to_string();
        }
        if let Some(u) = public_api_url.filter(|s| !s.is_empty()) {
            st.public_api_url = u.trim_end_matches('/').to_string();
        }
        if let Some(u) = ws_url.filter(|s| !s.is_empty()) {
            st.ws_url = u.to_string();
        }
        if let Some(c) = http_client {
            st.http_client = c;
        }
    }

    /// Binds a Kick `OAuthManager` for Public API v1 moderation, actions, and channel discovery.
    pub fn set_oauth_manager(&self, oauth: OAuthManager) {
        self.inner.state.lock().oauth = Some(oauth);
    }

    /// Overrides the Kick Public API v1 base URL (used in tests).
    pub fn set_public_api_base_url(&self, public_api_url: &str) {
        let trimmed = public_api_url.trim_end_matches('/');
        if !trimmed.is_empty() {
            self.inner.state.lock().public_api_url = trimmed.to_string();
        }
    }

    /// Overrides the HTTP client used for Kick API calls.
    pub fn set_http_client(&self, client: reqwest::Client) {
        self.inner.state.lock().http_client = client;
    }

    /// Overrides the WebSocket reconnect backoff base delay.
    pub fn set_reconnect_delay(&self, delay: Duration) {
        if !delay.is_zero() {
            self.inner.state.lock().reconnect_delay = delay;
        }
    }

    /// Overrides the Pusher ping interval.
    pub fn set_ping_period(&self, period: Duration) {
        if !period.is_zero() {
            self.inner.state.lock().ping_period = period;
        }
    }

    /// Overrides the periodic live status polling interval.
    pub fn set_live_poll_period(&self, period: Duration) {
        if !period.is_zero() {
            self.inner.state.lock().live_poll_period = period;
        }
    }

    /// Overrides the per-user follower check cache TTL (default 30 minutes).
    pub fn set_follower_cache_ttl(&self, ttl: Duration) {
        if !ttl.is_zero() {
            self.inner.state.lock().follower_cache_ttl = ttl;
        }
    }

    /// Overrides the Kick user-following API lookup (used in tests).
    pub fn set_check_follower_fn(&self, func: Option<CheckFollowerFn>) {
        self.inner.state.lock().check_follower_fn = func;
    }

    /// Overrides the live stream status check function (used in tests).
    pub fn set_check_live_fn(&self, func: Option<CheckLiveFn>) {
        self.inner.state.lock().check_live_fn = func;
    }

    /// Registers a callback invoked when the Kick channel transitions between live and offline.
    pub fn set_on_stream_state_change(&self, func: Option<StreamStateCallback>) {
        self.inner.state.lock().on_stream_state_change = func;
    }

    /// Records in the in-memory TTL cache that `username` is currently following `slug`.
    pub fn mark_user_following(&self, slug: &str, username: &str) {
        let (clean_slug, _) = normalize_channel_info(slug);
        let clean_user = username.trim().trim_start_matches('@').to_lowercase();
        if clean_slug.is_empty() || clean_user.is_empty() {
            return;
        }
        let key = format!("{clean_slug}:{clean_user}");
        let mut st = self.inner.state.lock();
        st.follower_cache.insert(
            key,
            FollowerCacheEntry {
                is_following: true,
                followed_at: Some(Utc::now()),
                checked_at: Instant::now(),
            },
        );
    }

    /// Reports whether the connector is active or configured with a custom follower lookup.
    pub fn can_check_followers(&self) -> bool {
        let st = self.inner.state.lock();
        st.running || st.check_follower_fn.is_some()
    }

    /// Reports whether the Kick channel is currently broadcasting live.
    pub fn is_live(&self) -> bool {
        self.inner.state.lock().is_live
    }

    /// Returns the current connection status.
    pub fn status(&self) -> ConnectionStatus {
        self.inner.state.lock().status
    }

    /// Returns the configured Kick channel target.
    pub fn channel(&self) -> String {
        self.inner.state.lock().channel.clone()
    }

    pub(crate) fn mod_snapshot(&self) -> (Option<OAuthManager>, reqwest::Client, String) {
        let st = self.inner.state.lock();
        let api_base = st.public_api_url.trim_end_matches('/').to_string();
        let api_base = if api_base.is_empty() {
            DEFAULT_KICK_PUBLIC_API_BASE_URL.to_string()
        } else {
            api_base
        };
        (st.oauth.clone(), st.http_client.clone(), api_base)
    }

    /// Checks whether the specified Kick channel (or configured channel if empty) is live.
    pub async fn check_live_channel(&self, slug: &str) -> Result<bool, KickError> {
        let configured = self.channel();
        let target = if slug.is_empty() {
            configured.clone()
        } else {
            slug.to_string()
        };
        if target.is_empty() {
            return Ok(false);
        }
        let matches_configured = configured.is_empty() || configured.eq_ignore_ascii_case(&target);
        if self.is_live() && matches_configured {
            return Ok(true);
        }
        let live = self.check_channel_live(&target).await?;
        if live && matches_configured {
            self.set_stream_live(true);
        }
        Ok(live)
    }

    /// Performs an immediate live status check for the configured Kick channel.
    pub async fn check_live(&self) -> Result<bool, KickError> {
        self.check_live_channel("").await
    }

    fn set_stream_live(&self, live: bool) {
        let (stream_cb, status_cb) = {
            let mut st = self.inner.state.lock();
            if (!st.running && live) || st.is_live == live {
                return;
            }
            st.is_live = live;
            let status_cb = if st.running && st.status != ConnectionStatus::Disconnected {
                let next_status = if live {
                    ConnectionStatus::Connected
                } else {
                    ConnectionStatus::WaitingForStream
                };
                let detail = st.channel.clone();
                Self::update_status_locked(&mut st, next_status, &detail)
            } else {
                None
            };
            (st.on_stream_state_change.clone(), status_cb)
        };

        if let Some((cb, status, detail)) = status_cb {
            cb(status, detail);
        }
        if let Some(cb) = stream_cb {
            cb(live);
        }
    }

    async fn check_channel_live(&self, slug: &str) -> Result<bool, KickError> {
        let (custom_fn, client, base, has_oauth) = {
            let st = self.inner.state.lock();
            let has_oauth = st.oauth.as_ref().is_some_and(OAuthManager::has_token);
            (
                st.check_live_fn.clone(),
                st.http_client.clone(),
                st.api_base_url.clone(),
                has_oauth,
            )
        };

        if let Some(func) = custom_fn {
            return func(slug.to_string()).await;
        }
        if has_oauth {
            if let Ok(live) = self.check_live_public_v1(slug).await {
                return Ok(live);
            }
        }
        let info = resolve_channel_info(&client, &base, slug).await?;
        Ok(info.is_live)
    }

    /// Starts connecting to the given Kick channel slug, URL, or chatroom ID.
    pub async fn start(&self, target: &str) -> Result<(), KickError> {
        let (prev_task, shutdown_rx, clean_slug, direct_info) = {
            let mut st = self.inner.state.lock();
            let mut resolved_target = target.to_string();
            if resolved_target.trim().is_empty() {
                if let Some(ref oauth) = st.oauth {
                    if oauth.has_token() {
                        if let Ok(tok) = oauth.load_token() {
                            if !tok.slug.is_empty() {
                                resolved_target = tok.slug;
                            }
                        }
                    }
                }
            }

            let (clean_slug, direct_info) = normalize_channel_info(&resolved_target);
            if clean_slug.is_empty() && direct_info.chatroom_id == 0 {
                return Err(KickError::Other("empty Kick channel".to_string()));
            }

            let trimmed_target = resolved_target.trim().to_string();
            if st.running && st.channel == trimmed_target {
                return Ok(());
            }

            if let Some(tx) = st.shutdown_tx.take() {
                let _ = tx.send(true);
            }
            let prev_task = st.task.take();

            let (tx, rx) = watch::channel(false);
            st.channel = trimmed_target;
            st.running = true;
            st.shutdown_tx = Some(tx);

            (prev_task, rx, clean_slug, direct_info)
        };

        if let Some(task) = prev_task {
            task.abort();
            let _ = task.await;
        }

        let this = self.clone();
        let handle = tokio::spawn(async move {
            this.run_loop(shutdown_rx, clean_slug, direct_info).await;
        });

        let mut st = self.inner.state.lock();
        if st.running {
            st.task = Some(handle);
        } else {
            handle.abort();
        }
        Ok(())
    }

    /// Disconnects from Kick Pusher WebSocket and halts background loops.
    pub async fn stop(&self) -> Result<(), KickError> {
        let (prev_task, was_live, stream_cb, status_cb) = {
            let mut st = self.inner.state.lock();
            st.running = false;
            if let Some(tx) = st.shutdown_tx.take() {
                let _ = tx.send(true);
            }
            let prev_task = st.task.take();
            let was_live = st.is_live;
            st.is_live = false;
            let status_cb =
                Self::update_status_locked(&mut st, ConnectionStatus::Disconnected, "Stopped");
            (
                prev_task,
                was_live,
                st.on_stream_state_change.clone(),
                status_cb,
            )
        };

        if let Some(task) = prev_task {
            task.abort();
            let _ = task.await;
        }
        if let Some((cb, status, detail)) = status_cb {
            cb(status, detail);
        }
        if was_live {
            if let Some(cb) = stream_cb {
                cb(false);
            }
        }
        Ok(())
    }

    fn update_status(&self, status: ConnectionStatus, detail: &str) {
        let status_cb = {
            let mut st = self.inner.state.lock();
            if !st.running {
                return;
            }
            Self::update_status_locked(&mut st, status, detail)
        };
        if let Some((cb, status, detail)) = status_cb {
            cb(status, detail);
        }
    }

    fn update_status_locked(
        st: &mut ConnectorState,
        status: ConnectionStatus,
        detail: &str,
    ) -> Option<(StatusCallback, ConnectionStatus, String)> {
        if st.status == status && st.status_detail == detail {
            return None;
        }
        st.status = status;
        st.status_detail = detail.to_string();
        st.on_status_change
            .clone()
            .map(|cb| (cb, status, detail.to_string()))
    }

    async fn run_loop(
        &self,
        mut shutdown_rx: watch::Receiver<bool>,
        slug: String,
        direct_info: ChannelInfo,
    ) {
        let mut info = direct_info;
        let base_delay = {
            let d = self.inner.state.lock().reconnect_delay;
            if d.is_zero() {
                DEFAULT_RECONNECT_DELAY
            } else {
                d
            }
        };
        let mut max_backoff = base_delay * 12;
        if base_delay >= Duration::from_secs(1) && max_backoff < Duration::from_secs(60) {
            max_backoff = Duration::from_secs(60);
        }
        let mut backoff = base_delay;
        let mut had_fatal_error = false;

        loop {
            if *shutdown_rx.borrow() {
                return;
            }

            if !had_fatal_error {
                self.update_status(ConnectionStatus::Connecting, &slug);
            }

            if info.chatroom_id <= 0 {
                let (client, api_base) = {
                    let st = self.inner.state.lock();
                    (st.http_client.clone(), st.api_base_url.clone())
                };
                match resolve_channel_info(&client, &api_base, &slug).await {
                    Ok(resolved) => info = resolved,
                    Err(err) => {
                        warn!(slug = %slug, error = %err, "Kick failed to resolve chatroom_id");
                        self.update_status(
                            ConnectionStatus::Disconnected,
                            &format!("Channel lookup failed — enter {slug}#chatroom_id"),
                        );
                        if !sleep_or_shutdown(&mut shutdown_rx, backoff).await {
                            return;
                        }
                        backoff = (backoff * 2).min(max_backoff);
                        continue;
                    }
                }
            }

            let conn_start = Instant::now();
            let err = self.connect_and_stream(&mut shutdown_rx, &slug, info).await;
            if *shutdown_rx.borrow() {
                return;
            }

            if let Err(KickError::Pusher(ref pe)) = err {
                if pe.is_fatal() {
                    had_fatal_error = true;
                    backoff = max_backoff;
                    self.update_status(ConnectionStatus::Disconnected, &pe.to_string());
                    warn!(slug = %slug, error = %pe, backoff = ?backoff, "Kick fatal Pusher error");
                    if !sleep_or_shutdown(&mut shutdown_rx, backoff).await {
                        return;
                    }
                    continue;
                }
            }

            had_fatal_error = false;
            if let Err(err) = err {
                warn!(slug = %slug, error = %err, "Kick WebSocket session ended");
            }

            if conn_start.elapsed() >= base_delay * 3 {
                backoff = base_delay;
            }
            if !sleep_or_shutdown(&mut shutdown_rx, backoff).await {
                return;
            }
            backoff = (backoff * 2).min(max_backoff);
        }
    }

    async fn connect_and_stream(
        &self,
        shutdown_rx: &mut watch::Receiver<bool>,
        slug: &str,
        info: ChannelInfo,
    ) -> Result<(), KickError> {
        let (ws_url, ping_interval, live_poll_interval, has_check_fn) = {
            let st = self.inner.state.lock();
            (
                st.ws_url.clone(),
                st.ping_period,
                st.live_poll_period,
                st.check_live_fn.is_some(),
            )
        };

        let mut req = ws_url
            .into_client_request()
            .map_err(|e| KickError::WebSocket(format!("websocket request: {e}")))?;
        req.headers_mut()
            .insert("Origin", HeaderValue::from_static("https://kick.com"));
        req.headers_mut()
            .insert("User-Agent", HeaderValue::from_static(DEFAULT_USER_AGENT));

        let (ws_stream, _) = connect_async(req)
            .await
            .map_err(|e| KickError::WebSocket(format!("websocket dial: {e}")))?;
        let (mut sink, mut stream) = ws_stream.split();

        // 1. Subscribe to chatrooms.<id>.v2
        let chatroom_topic = format!("chatrooms.{}.v2", info.chatroom_id);
        let sub_payload = json!({
            "event": "pusher:subscribe",
            "data": {
                "auth": "",
                "channel": chatroom_topic,
            }
        });
        sink.send(Message::Text(sub_payload.to_string().into()))
            .await
            .map_err(|e| {
                KickError::WebSocket(format!("send pusher:subscribe ({chatroom_topic}): {e}"))
            })?;

        // 2. Subscribe to channel.<id> when available
        let mut ch_topic = String::new();
        if info.channel_id > 0 {
            let topic = format!("channel.{}", info.channel_id);
            let ch_sub_payload = json!({
                "event": "pusher:subscribe",
                "data": {
                    "auth": "",
                    "channel": topic,
                }
            });
            match sink
                .send(Message::Text(ch_sub_payload.to_string().into()))
                .await
            {
                Ok(()) => ch_topic = topic,
                Err(err) => {
                    warn!(topic = %topic, error = %err, "Kick failed to subscribe to channel topic");
                }
            }
        }

        let mut established = false;
        let mut ping_ticker = tokio::time::interval(ping_interval);
        ping_ticker.tick().await; // consume initial immediate tick
        let mut live_ticker = tokio::time::interval(live_poll_interval);
        live_ticker.tick().await; // consume initial immediate tick

        let mut live_poll_task: Option<JoinHandle<()>> = None;

        let res = loop {
            tokio::select! {
                _ = shutdown_rx.changed() => {
                    if *shutdown_rx.borrow() {
                        let _ = sink.close().await;
                        break Ok(());
                    }
                }
                _ = ping_ticker.tick(), if established => {
                    let _ = sink.send(Message::Text(r#"{"event":"pusher:ping","data":{}}"#.into())).await;
                }
                _ = live_ticker.tick(), if established => {
                    if let Ok(live) = self.check_channel_live(slug).await {
                        self.set_stream_live(live);
                    }
                }
                inbound = stream.next() => {
                    let raw_bytes = match inbound {
                        Some(Ok(Message::Text(text))) => text.as_bytes().to_vec(),
                        Some(Ok(Message::Binary(bin))) => bin.to_vec(),
                        Some(Ok(Message::Ping(p))) => {
                            let _ = sink.send(Message::Pong(p)).await;
                            continue;
                        }
                        Some(Ok(Message::Close(_))) => {
                            break Err(KickError::WebSocket("websocket closed by server".into()));
                        }
                        Some(Ok(_)) => continue,
                        Some(Err(e)) => {
                            break Err(KickError::WebSocket(e.to_string()));
                        }
                        None => {
                            break Err(KickError::WebSocket("websocket stream ended".into()));
                        }
                    };

                    let (ev, mod_ev, ev_name) = match parse_pusher_frame(&raw_bytes) {
                        Ok(parsed) => parsed,
                        Err(KickError::Pusher(pe)) => {
                            break Err(KickError::Pusher(pe));
                        }
                        Err(err) => {
                            warn!(error = %err, "Kick permissive parse warning");
                            continue;
                        }
                    };

                    if !established {
                        established = true;
                        if !ch_topic.is_empty() {
                            info!(topic = %ch_topic, slug = %slug, "Subscribed to Kick Pusher channel events");
                        }
                        info!(topic = %chatroom_topic, slug = %slug, "Connected to Kick Pusher");
                        if info.is_live {
                            self.update_status(ConnectionStatus::Connected, slug);
                            self.set_stream_live(true);
                        } else {
                            self.update_status(ConnectionStatus::WaitingForStream, slug);
                        }
                        if !info.is_live || has_check_fn {
                            let this = self.clone();
                            let slug_owned = slug.to_string();
                            live_poll_task = Some(tokio::spawn(async move {
                                if let Ok(live) = this.check_channel_live(&slug_owned).await {
                                    this.set_stream_live(live);
                                }
                            }));
                        }
                    }

                    if ev_name == "pusher:ping" {
                        let _ = sink.send(Message::Text(r#"{"event":"pusher:pong","data":{}}"#.into())).await;
                        continue;
                    }

                    if let Some(live) = parse_stream_state_event(&ev_name) {
                        self.set_stream_live(live);
                    }

                    if let Some(mut ev) = ev {
                        if ev.channel.is_empty() {
                            ev.channel = slug.to_string();
                        }
                        if ev.kind == EventKind::Follow {
                            self.mark_user_following(&ev.channel, &ev.user_name);
                        }
                        let cb = self.inner.state.lock().on_event.clone();
                        if let Some(cb) = cb {
                            cb(ev);
                        }
                    }

                    if let Some(mut mod_ev) = mod_ev {
                        if mod_ev.channel.is_empty() {
                            mod_ev.channel = slug.to_string();
                        }
                        let cb = self.inner.state.lock().on_moderation.clone();
                        if let Some(cb) = cb {
                            cb(mod_ev);
                        }
                    }
                }
            }
        };

        if let Some(t) = live_poll_task {
            t.abort();
        }
        res
    }

    /// Checks whether `username` follows `slug` on Kick, caching results for `follower_cache_ttl`.
    pub async fn check_user_following(
        &self,
        slug: &str,
        username: &str,
    ) -> Result<(bool, Option<DateTime<Utc>>), KickError> {
        let (clean_slug, _) = normalize_channel_info(slug);
        let clean_user = username.trim().trim_start_matches('@').to_lowercase();
        if clean_slug.is_empty() || clean_user.is_empty() {
            return Ok((false, None));
        }
        if clean_user.eq_ignore_ascii_case(&clean_slug) {
            return Ok((true, None));
        }

        let cache_key = format!("{clean_slug}:{clean_user}");
        let (custom_fn, client, base) = {
            let st = self.inner.state.lock();
            let ttl = if st.follower_cache_ttl.is_zero() {
                DEFAULT_FOLLOWER_CACHE_TTL
            } else {
                st.follower_cache_ttl
            };
            if let Some(entry) = st.follower_cache.get(&cache_key) {
                if entry.checked_at.elapsed() < ttl {
                    return Ok((entry.is_following, entry.followed_at));
                }
            }
            (
                st.check_follower_fn.clone(),
                st.http_client.clone(),
                st.api_base_url.trim_end_matches('/').to_string(),
            )
        };

        let (is_following, followed_at) = if let Some(func) = custom_fn {
            func(clean_slug.clone(), clean_user.clone()).await?
        } else {
            query_kick_channel_user_following(&client, &base, &clean_slug, &clean_user).await?
        };

        self.inner.state.lock().follower_cache.insert(
            cache_key,
            FollowerCacheEntry {
                is_following,
                followed_at,
                checked_at: Instant::now(),
            },
        );
        Ok((is_following, followed_at))
    }

    /// Queries Kick's channel-user endpoint (with TTL caching for hits and misses)
    /// and returns the user's profile picture URL if available, or `""` on miss/error.
    pub async fn lookup_avatar_url(&self, channel_slug: &str, username: &str) -> String {
        let clean_user = username.trim().trim_start_matches('@').to_lowercase();
        if clean_user.is_empty() {
            return String::new();
        }
        let (mut clean_slug, _) = normalize_channel_info(channel_slug);
        if clean_slug.is_empty() {
            clean_slug = self.channel();
        }
        if clean_slug.is_empty() {
            return String::new();
        }

        let key = format!("{clean_slug}:{clean_user}");
        let now = Instant::now();
        let (client, base) = {
            let st = self.inner.state.lock();
            if let Some(entry) = st.avatar_cache.get(&key) {
                if now < entry.expires_at {
                    return entry.url.clone();
                }
            }
            (
                st.http_client.clone(),
                st.api_base_url.trim_end_matches('/').to_string(),
            )
        };
        let base = if base.is_empty() {
            DEFAULT_KICK_API_BASE.to_string()
        } else {
            base
        };

        let ep = format!(
            "{base}/api/v2/channels/{}/users/{}",
            encode_path_segment(&clean_slug),
            encode_path_segment(&clean_user)
        );
        let resp = match client
            .get(&ep)
            .header("Accept", "application/json, text/plain, */*")
            .header("Accept-Language", "en-US,en;q=0.9")
            .header("User-Agent", DEFAULT_USER_AGENT)
            .header("Referer", "https://kick.com/")
            .send()
            .await
        {
            Ok(r) => r,
            Err(_) => {
                self.store_avatar_cache(
                    key,
                    String::new(),
                    Instant::now() + DEFAULT_AVATAR_MISSING_TTL,
                );
                return String::new();
            }
        };

        if !resp.status().is_success() {
            self.store_avatar_cache(
                key,
                String::new(),
                Instant::now() + DEFAULT_AVATAR_MISSING_TTL,
            );
            return String::new();
        }

        let body: Value = match resp.json().await {
            Ok(v) => v,
            Err(_) => {
                self.store_avatar_cache(
                    key,
                    String::new(),
                    Instant::now() + DEFAULT_AVATAR_MISSING_TTL,
                );
                return String::new();
            }
        };

        let mut avatar_url = String::new();
        if let Some(m) = body.as_object() {
            avatar_url = extract_avatar_url_from_map(m);
            if avatar_url.is_empty() {
                if let Some(u) = as_map(m.get("user")) {
                    avatar_url = extract_avatar_url_from_map(u);
                }
            }
        }

        let ttl = if avatar_url.is_empty() {
            DEFAULT_AVATAR_MISSING_TTL
        } else {
            DEFAULT_AVATAR_FOUND_TTL
        };
        self.store_avatar_cache(key, avatar_url.clone(), Instant::now() + ttl);
        avatar_url
    }

    /// Resolves a Kick chatter's profile picture via Kick Public API v1 (`GET /public/v1/users?id=...`)
    /// when OAuth is connected, falling back to `lookup_avatar_url`.
    pub async fn lookup_avatar_by_user_id(
        &self,
        user_id: &str,
        channel_slug: &str,
        username: &str,
    ) -> String {
        let clean_id = user_id.trim();
        let clean_user = username.trim().trim_start_matches('@').to_lowercase();
        let (mut clean_slug, _) = normalize_channel_info(channel_slug);
        if clean_slug.is_empty() {
            clean_slug = self.channel();
        }
        if clean_id.is_empty() {
            return self.lookup_avatar_url(&clean_slug, &clean_user).await;
        }

        let id_key = format!("id:{clean_id}");
        let slug_key = if !clean_slug.is_empty() && !clean_user.is_empty() {
            Some(format!("{clean_slug}:{clean_user}"))
        } else {
            None
        };

        let now = Instant::now();
        let cached_slug_hit = {
            let st = self.inner.state.lock();
            if let Some(entry) = st.avatar_cache.get(&id_key) {
                if now < entry.expires_at {
                    return entry.url.clone();
                }
            }
            slug_key.as_ref().and_then(|sk| {
                st.avatar_cache.get(sk).and_then(|entry| {
                    if now < entry.expires_at && !entry.url.is_empty() {
                        Some((entry.url.clone(), entry.expires_at))
                    } else {
                        None
                    }
                })
            })
        };
        if let Some((url, exp)) = cached_slug_hit {
            self.store_avatar_cache(id_key, url.clone(), exp);
            return url;
        }

        if let Some(avatar_url) = self.fetch_public_api_avatar(clean_id).await {
            let ttl = if avatar_url.is_empty() {
                DEFAULT_AVATAR_MISSING_TTL
            } else {
                DEFAULT_AVATAR_FOUND_TTL
            };
            let exp = Instant::now() + ttl;
            self.store_avatar_cache(id_key.clone(), avatar_url.clone(), exp);
            if !avatar_url.is_empty() {
                if let Some(ref sk) = slug_key {
                    self.store_avatar_cache(sk.clone(), avatar_url.clone(), exp);
                }
                return avatar_url;
            }
        }

        if slug_key.is_some() {
            let av = self.lookup_avatar_url(&clean_slug, &clean_user).await;
            if !av.is_empty() {
                self.store_avatar_cache(
                    id_key,
                    av.clone(),
                    Instant::now() + DEFAULT_AVATAR_FOUND_TTL,
                );
                return av;
            }
        }
        String::new()
    }

    async fn fetch_public_api_avatar(&self, user_id: &str) -> Option<String> {
        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await.ok()?;
        let endpoint = format!("{api_base}/users");
        let resp =
            crate::moderation::do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
                http_client
                    .get(&endpoint)
                    .query(&[("id", user_id)])
                    .bearer_auth(tok)
                    .header("Accept", "application/json")
            })
            .await
            .ok()?;
        if !resp.status().is_success() {
            return None;
        }
        let body: Value = resp.json().await.ok()?;
        let items = body.get("data")?.as_array()?;
        for item in items {
            if let Some(m) = item.as_object() {
                let u = extract_avatar_url_from_map(m);
                if !u.is_empty() {
                    return Some(u);
                }
            }
        }
        Some(String::new())
    }

    fn store_avatar_cache(&self, key: String, avatar_url: String, expires_at: Instant) {
        let mut st = self.inner.state.lock();
        let now = Instant::now();
        if st.avatar_cache.len() >= MAX_AVATAR_CACHE_ENTRIES {
            st.avatar_cache.retain(|_, v| now < v.expires_at);
            if st.avatar_cache.len() >= MAX_AVATAR_CACHE_ENTRIES {
                if let Some(oldest_key) = st
                    .avatar_cache
                    .iter()
                    .min_by_key(|(_, v)| v.expires_at)
                    .map(|(k, _)| k.clone())
                {
                    st.avatar_cache.remove(&oldest_key);
                }
            }
        }
        st.avatar_cache.insert(
            key,
            AvatarCacheEntry {
                url: avatar_url,
                expires_at,
            },
        );
    }

    #[cfg(test)]
    pub(crate) fn set_channel_and_running_for_test(&self, channel: &str, running: bool) {
        let mut st = self.inner.state.lock();
        st.channel = channel.to_string();
        st.running = running;
    }
}

async fn sleep_or_shutdown(shutdown_rx: &mut watch::Receiver<bool>, dur: Duration) -> bool {
    tokio::select! {
        _ = tokio::time::sleep(dur) => !*shutdown_rx.borrow(),
        _ = shutdown_rx.changed() => !*shutdown_rx.borrow(),
    }
}

async fn query_kick_channel_user_following(
    client: &reqwest::Client,
    api_base_url: &str,
    slug: &str,
    username: &str,
) -> Result<(bool, Option<DateTime<Utc>>), KickError> {
    let base = if api_base_url.is_empty() {
        DEFAULT_KICK_API_BASE
    } else {
        api_base_url
    };
    let ep = format!(
        "{base}/api/v2/channels/{}/users/{}",
        encode_path_segment(slug),
        encode_path_segment(username)
    );
    let resp = client
        .get(&ep)
        .header("Accept", "application/json, text/plain, */*")
        .header("Accept-Language", "en-US,en;q=0.9")
        .header("User-Agent", DEFAULT_USER_AGENT)
        .header("Referer", "https://kick.com/")
        .send()
        .await?;

    let status = resp.status();
    if !status.is_success() {
        return Err(KickError::ApiStatus {
            status: status.as_u16(),
            body: format!("from {ep}"),
        });
    }

    let body: Value = resp.json().await?;
    let Some(m) = body.as_object() else {
        return Ok((false, None));
    };

    if m.get("is_following").and_then(Value::as_bool) == Some(true) {
        return Ok((true, Some(parse_kick_follow_time(m))));
    }
    if !as_string(m.get("following_since")).is_empty()
        || !as_string(m.get("followed_at")).is_empty()
    {
        return Ok((true, Some(parse_kick_follow_time(m))));
    }
    Ok((false, None))
}

fn parse_kick_follow_time(m: &serde_json::Map<String, Value>) -> DateTime<Utc> {
    for key in ["following_since", "followed_at"] {
        let raw = as_string(m.get(key));
        let trimmed = raw.trim();
        if !trimmed.is_empty() {
            if let Ok(dt) = DateTime::parse_from_rfc3339(trimmed) {
                return dt.with_timezone(&Utc);
            }
        }
    }
    Utc::now()
}

fn extract_avatar_url_from_map(m: &serde_json::Map<String, Value>) -> String {
    for k in ["profile_picture", "profile_pic", "avatar"] {
        let raw = as_string(m.get(k));
        let trimmed = raw.trim();
        if trimmed.starts_with("https://") || trimmed.starts_with("http://") {
            return trimmed.to_string();
        }
    }
    String::new()
}
