//! Zero-config YouTube Live stream discovery, concurrent multi-broadcast polling
//! (InnerTube + YouTube Data API v3 fallback), and lifecycle management.
//!
//! Ported from Go `pkg/platform/youtube/connector.go`.

use std::collections::{HashMap, HashSet};
use std::sync::Arc;
use std::time::Duration;

use chrono::{TimeDelta, Utc};
use parking_lot::Mutex;
use tc_chat::{Event, EventKind, ModerationEvent};
use tokio::sync::{mpsc, watch};
use tokio::task::JoinHandle;
use tracing::{debug, info, warn};

use crate::error::YouTubeError;
use crate::moderation::{
    extract_video_id_from_target_url, fetch_active_broadcasts, fetch_live_chat_id_by_video,
    DEFAULT_YOUTUBE_API_BASE_URL,
};
use crate::oauth::OAuthManager;
use crate::parser::{
    extract_active_live_video_ids, extract_bootstrap_tokens, extract_watch_page_metadata,
    normalize_streams_tab_url, normalize_target, parse_live_chat_response, GetLiveChatRequest,
    InnerTubeClient, InnerTubeContext, ParsedChatBatch, StreamInfo, StreamOrientation,
};

/// Default base URL for YouTube web/InnerTube requests.
pub const DEFAULT_YOUTUBE_BASE_URL: &str = "https://www.youtube.com";

const DEFAULT_USER_AGENT: &str = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36";
const INNERTUBE_CLIENT_NAME: &str = "WEB";
const INNERTUBE_CLIENT_VER: &str = "2.20250101.00.00";
const DEFAULT_STREAM_WAIT_POLL: Duration = Duration::from_secs(15);
const DEFAULT_REDISCOVER_POLL: Duration = Duration::from_secs(45);
const DATA_API_STREAM_MARKER: &str = "__YOUTUBE_DATA_API__";

/// Live YouTube connection state.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash)]
pub enum ConnectionStatus {
    #[default]
    Disconnected,
    WaitingForStream,
    Connected,
}

impl ConnectionStatus {
    /// Returns the canonical status string (`"disconnected"`, `"waiting"`, or `"connected"`).
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Disconnected => "disconnected",
            Self::WaitingForStream => "waiting",
            Self::Connected => "connected",
        }
    }
}

/// Callback invoked for each inbound normalized chat event.
pub type EventCallback = Arc<dyn Fn(Event) + Send + Sync>;
/// Callback invoked for each inbound moderation event.
pub type ModerationCallback = Arc<dyn Fn(ModerationEvent) + Send + Sync>;
/// Callback invoked whenever connection status changes.
pub type StatusCallback = Arc<dyn Fn(ConnectionStatus, String) + Send + Sync>;

struct BroadcastWorker {
    info: StreamInfo,
}

#[derive(Clone)]
struct DiscoveredStream {
    info: StreamInfo,
    api_key: String,
    continuation: String,
}

struct ConnectorState {
    http_client: reqwest::Client,
    base_url: String,
    api_base_url: String,
    oauth: Option<OAuthManager>,
    active_video_id: String,
    active_live_chat_id: String,
    active_workers: HashMap<String, BroadcastWorker>,
    msg_video_id: HashMap<String, String>,
    wait_interval: Duration,
    rediscover_interval: Duration,
    target: String,
    status: ConnectionStatus,
    running: bool,
    shutdown_tx: Option<watch::Sender<bool>>,
    loop_task: Option<JoinHandle<()>>,
    seen_ids: HashSet<String>,
}

struct ConnectorInner {
    state: Mutex<ConnectorState>,
    on_event: Option<EventCallback>,
    on_moderation: Option<ModerationCallback>,
    on_status_change: Option<StatusCallback>,
}

impl Drop for ConnectorInner {
    fn drop(&mut self) {
        let mut st = self.state.lock();
        if let Some(tx) = st.shutdown_tx.take() {
            let _ = tx.send(true);
        }
        if let Some(task) = st.loop_task.take() {
            task.abort();
        }
    }
}

/// Manages zero-config YouTube Live stream discovery and InnerTube live chat polling,
/// supporting multiple concurrent broadcasts per channel (e.g. simultaneous horizontal + vertical
/// streams), plus optional OAuth 2.0 moderation and Data API v3 fallback.
#[derive(Clone)]
pub struct Connector {
    inner: Arc<ConnectorInner>,
}

impl Connector {
    /// Creates a new YouTube Live [`Connector`].
    pub fn new(
        on_event: Option<EventCallback>,
        on_moderation: Option<ModerationCallback>,
        on_status_change: Option<StatusCallback>,
    ) -> Self {
        let http_client = reqwest::Client::builder()
            .timeout(Duration::from_secs(15))
            .build()
            .expect("failed to build reqwest client");

        Self {
            inner: Arc::new(ConnectorInner {
                state: Mutex::new(ConnectorState {
                    http_client,
                    base_url: DEFAULT_YOUTUBE_BASE_URL.to_string(),
                    api_base_url: DEFAULT_YOUTUBE_API_BASE_URL.to_string(),
                    oauth: None,
                    active_video_id: String::new(),
                    active_live_chat_id: String::new(),
                    active_workers: HashMap::new(),
                    msg_video_id: HashMap::new(),
                    wait_interval: DEFAULT_STREAM_WAIT_POLL,
                    rediscover_interval: DEFAULT_REDISCOVER_POLL,
                    target: String::new(),
                    status: ConnectionStatus::Disconnected,
                    running: false,
                    shutdown_tx: None,
                    loop_task: None,
                    seen_ids: HashSet::new(),
                }),
                on_event,
                on_moderation,
                on_status_change,
            }),
        }
    }

    /// Binds an [`OAuthManager`] to the connector for YouTube Data API v3 moderation and fallback.
    pub fn set_oauth_manager(&self, oauth: Option<OAuthManager>) {
        self.inner.state.lock().oauth = oauth;
    }

    /// Overrides the YouTube web/InnerTube base URL (used in tests).
    pub fn set_base_url(&self, base_url: impl Into<String>) {
        let raw = base_url.into();
        let trimmed = raw.trim_end_matches('/');
        if !trimmed.is_empty() {
            self.inner.state.lock().base_url = trimmed.to_string();
        }
    }

    /// Overrides the YouTube Data API v3 base URL (used in tests).
    pub fn set_api_base_url(&self, api_base_url: impl Into<String>) {
        let raw = api_base_url.into();
        let trimmed = raw.trim_end_matches('/');
        if !trimmed.is_empty() {
            self.inner.state.lock().api_base_url = trimmed.to_string();
        }
    }

    /// Overrides the HTTP client (used in tests).
    pub fn set_http_client(&self, http_client: reqwest::Client) {
        self.inner.state.lock().http_client = http_client;
    }

    /// Overrides the offline stream wait polling interval (used in tests).
    pub fn set_wait_interval(&self, interval: Duration) {
        self.inner.state.lock().wait_interval = interval;
    }

    /// Overrides the active-stream rediscovery polling interval (used in tests).
    pub fn set_rediscover_interval(&self, interval: Duration) {
        self.inner.state.lock().rediscover_interval = interval;
    }

    /// Overrides the YouTube web/InnerTube base URL, Data API v3 base URL, and HTTP client.
    pub fn set_endpoints(
        &self,
        base_url: &str,
        api_base_url: &str,
        http_client: Option<reqwest::Client>,
    ) {
        let mut st = self.inner.state.lock();
        let base = base_url.trim_end_matches('/');
        if !base.is_empty() {
            st.base_url = base.to_string();
        }
        let api_base = api_base_url.trim_end_matches('/');
        if !api_base.is_empty() {
            st.api_base_url = api_base.to_string();
        }
        if let Some(client) = http_client {
            st.http_client = client;
        }
    }

    /// Begins watching the given YouTube handle (`@channel`), channel ID, or video URL/ID.
    /// If `target` is empty and OAuth is connected, resolves the target from the OAuth profile.
    pub fn start(&self, target: &str) -> Result<(), YouTubeError> {
        let mut st = self.inner.state.lock();
        let mut trimmed = target.trim().to_string();
        if trimmed.is_empty() {
            if let Some(oauth) = &st.oauth {
                if oauth.has_token() {
                    trimmed = oauth
                        .load_token()
                        .ok()
                        .map(|tok| {
                            if !tok.channel_handle.trim().is_empty() {
                                tok.channel_handle.trim().to_string()
                            } else if !tok.channel_id.trim().is_empty() {
                                tok.channel_id.trim().to_string()
                            } else {
                                "oauth".to_string()
                            }
                        })
                        .unwrap_or_else(|| "oauth".to_string());
                }
            }
        }
        if trimmed.is_empty() {
            return Err(YouTubeError::InvalidInput(
                "empty YouTube channel or video target".into(),
            ));
        }

        if st.running && st.target == trimmed {
            return Ok(());
        }

        if let Some(tx) = st.shutdown_tx.take() {
            let _ = tx.send(true);
        }
        if let Some(task) = st.loop_task.take() {
            task.abort();
        }

        st.target = trimmed.clone();
        st.running = true;
        st.seen_ids.clear();
        st.active_workers.clear();
        st.msg_video_id.clear();

        let (shutdown_tx, shutdown_rx) = watch::channel(false);
        st.shutdown_tx = Some(shutdown_tx);

        let runner = self.clone();
        st.loop_task = Some(tokio::spawn(async move {
            runner.run_loop(shutdown_rx, trimmed).await;
        }));
        Ok(())
    }

    /// Halts the YouTube Live connector.
    pub async fn stop(&self) {
        let (task, status_cb) = {
            let mut st = self.inner.state.lock();
            st.running = false;
            if let Some(tx) = st.shutdown_tx.take() {
                let _ = tx.send(true);
            }
            let task = st.loop_task.take();
            st.active_workers.clear();
            st.status = ConnectionStatus::Disconnected;
            (task, self.inner.on_status_change.clone())
        };
        if let Some(task) = task {
            task.abort();
            let _ = task.await;
        }
        if let Some(cb) = status_cb {
            cb(ConnectionStatus::Disconnected, "Stopped".to_string());
        }
    }

    /// Returns the current connection status.
    pub fn status(&self) -> ConnectionStatus {
        self.inner.state.lock().status
    }

    /// Returns the active channel handle or URL.
    pub fn target(&self) -> String {
        self.inner.state.lock().target.clone()
    }

    /// Returns a deterministic snapshot of all currently connected YouTube broadcasts.
    pub fn active_streams(&self) -> Vec<StreamInfo> {
        let mut out: Vec<StreamInfo> = self
            .inner
            .state
            .lock()
            .active_workers
            .values()
            .map(|w| w.info.clone())
            .collect();

        let rank = |o: StreamOrientation| match o {
            StreamOrientation::Horizontal => 0,
            StreamOrientation::Vertical => 1,
            StreamOrientation::Unknown => 2,
        };
        out.sort_by(|a, b| {
            rank(a.orientation)
                .cmp(&rank(b.orientation))
                .then_with(|| a.video_id.cmp(&b.video_id))
        });
        out
    }

    /// Returns the number of currently connected YouTube broadcasts.
    pub fn active_stream_count(&self) -> usize {
        self.inner.state.lock().active_workers.len()
    }

    /// Checks whether the specified YouTube target (or configured target if empty) is live.
    pub async fn check_live_target(&self, target: &str) -> Result<bool, YouTubeError> {
        let resolved_target = if target.is_empty() {
            let st = self.inner.state.lock();
            if !st.target.is_empty() {
                st.target.clone()
            } else if let Some(oauth) = &st.oauth {
                if oauth.has_token() {
                    oauth
                        .load_token()
                        .ok()
                        .map(|tok| {
                            if !tok.channel_handle.trim().is_empty() {
                                tok.channel_handle.trim().to_string()
                            } else if !tok.channel_id.trim().is_empty() {
                                tok.channel_id.trim().to_string()
                            } else {
                                "oauth".to_string()
                            }
                        })
                        .unwrap_or_else(|| "oauth".to_string())
                } else {
                    String::new()
                }
            } else {
                String::new()
            }
        } else {
            target.to_string()
        };

        if resolved_target.is_empty() {
            return Ok(false);
        }

        let current_target = self.target();
        if (self.status() == ConnectionStatus::Connected || self.active_stream_count() > 0)
            && (current_target.is_empty() || current_target.eq_ignore_ascii_case(&resolved_target))
        {
            return Ok(true);
        }

        let base_url = self.inner.state.lock().base_url.clone();
        let (mut live_url, display) = normalize_target(&resolved_target);
        if base_url != DEFAULT_YOUTUBE_BASE_URL && !resolved_target.starts_with("http") {
            live_url = format!(
                "{}/{}/live",
                base_url.trim_end_matches('/'),
                display.trim_start_matches('@')
            );
        }

        let streams = match self.discover_streams(&resolved_target, &live_url).await {
            Ok(s) => s,
            Err(_) => return Ok(false),
        };
        if streams.is_empty() {
            return Ok(false);
        }

        let cur = self.target();
        if cur.is_empty() || cur.eq_ignore_ascii_case(&resolved_target) {
            self.update_status(ConnectionStatus::Connected, &display);
        }
        Ok(true)
    }

    /// Performs an immediate check to determine whether the configured YouTube target is live.
    pub async fn check_live(&self) -> Result<bool, YouTubeError> {
        self.check_live_target("").await
    }

    // Internal helpers shared with moderation.rs & actions.rs

    pub(crate) fn oauth_manager(&self) -> Option<OAuthManager> {
        self.inner.state.lock().oauth.clone()
    }

    pub(crate) fn lookup_message_video_id(&self, msg_id: &str) -> String {
        self.inner
            .state
            .lock()
            .msg_video_id
            .get(msg_id)
            .cloned()
            .unwrap_or_default()
    }

    pub(crate) fn clear_cached_live_chat_id(&self, video_id: &str) {
        let mut st = self.inner.state.lock();
        if !video_id.is_empty() {
            if let Some(w) = st.active_workers.get_mut(video_id) {
                w.info.live_chat_id.clear();
            }
            if st.active_video_id == video_id {
                st.active_live_chat_id.clear();
            }
        } else {
            st.active_live_chat_id.clear();
            for w in st.active_workers.values_mut() {
                w.info.live_chat_id.clear();
            }
        }
    }

    pub(crate) async fn resolve_mod_context(
        &self,
    ) -> Result<(reqwest::Client, String, String), YouTubeError> {
        let (oauth, http_client, api_base) = {
            let st = self.inner.state.lock();
            (
                st.oauth.clone(),
                st.http_client.clone(),
                st.api_base_url.trim_end_matches('/').to_string(),
            )
        };

        let Some(oauth) = oauth else {
            return Err(YouTubeError::NotConnected(
                "youtube OAuth not connected".into(),
            ));
        };
        if !oauth.has_token() {
            return Err(YouTubeError::NotConnected(
                "youtube OAuth not connected".into(),
            ));
        }

        let token = oauth.get_valid_access_token().await?;
        if token.is_empty() {
            return Err(YouTubeError::NotConnected(
                "youtube access token is empty".into(),
            ));
        }

        let api_base = if api_base.is_empty() {
            DEFAULT_YOUTUBE_API_BASE_URL.to_string()
        } else {
            api_base
        };
        Ok((http_client, api_base, token))
    }

    pub(crate) async fn resolve_all_active_live_chat_ids(
        &self,
        http_client: &reqwest::Client,
        api_base: &str,
        token: &str,
    ) -> Result<Vec<String>, YouTubeError> {
        let workers: Vec<StreamInfo> = self
            .inner
            .state
            .lock()
            .active_workers
            .values()
            .map(|w| w.info.clone())
            .collect();

        if workers.is_empty() {
            let chat_id = self
                .resolve_live_chat_id(http_client, api_base, token)
                .await?;
            return Ok(vec![chat_id]);
        }

        let mut seen = HashSet::new();
        let mut out = Vec::new();
        let mut last_err: Option<YouTubeError> = None;

        for info in workers {
            let mut chat_id = info.live_chat_id.trim().to_string();
            if chat_id.is_empty() && !info.video_id.is_empty() {
                match fetch_live_chat_id_by_video(http_client, api_base, token, &info.video_id)
                    .await
                {
                    Ok(resolved) => {
                        chat_id = resolved;
                        let mut st = self.inner.state.lock();
                        if let Some(w) = st.active_workers.get_mut(&info.video_id) {
                            w.info.live_chat_id = chat_id.clone();
                        }
                        if st.active_video_id == info.video_id {
                            st.active_live_chat_id = chat_id.clone();
                        }
                    }
                    Err(e) => {
                        last_err = Some(e);
                        continue;
                    }
                }
            }
            if !chat_id.is_empty() && seen.insert(chat_id.clone()) {
                out.push(chat_id);
            }
        }

        if !out.is_empty() {
            return Ok(out);
        }
        if let Ok(chat_id) = self
            .resolve_live_chat_id(http_client, api_base, token)
            .await
        {
            if !chat_id.is_empty() {
                return Ok(vec![chat_id]);
            }
        }
        if let Some(err) = last_err {
            return Err(err);
        }
        Err(YouTubeError::NotFound(
            "no active YouTube liveChatId found for stream".into(),
        ))
    }

    pub(crate) async fn resolve_live_chat_id_for_video(
        &self,
        http_client: &reqwest::Client,
        api_base: &str,
        token: &str,
        video_id: &str,
    ) -> Result<String, YouTubeError> {
        let vid = video_id.trim();
        if vid.is_empty() {
            return self
                .resolve_live_chat_id(http_client, api_base, token)
                .await;
        }

        if let Some(cached) = self
            .inner
            .state
            .lock()
            .active_workers
            .get(vid)
            .map(|w| w.info.live_chat_id.trim().to_string())
            .filter(|s| !s.is_empty())
        {
            return Ok(cached);
        }

        if let Ok(chat_id) = fetch_live_chat_id_by_video(http_client, api_base, token, vid).await {
            if !chat_id.is_empty() {
                let mut st = self.inner.state.lock();
                if let Some(w) = st.active_workers.get_mut(vid) {
                    w.info.live_chat_id = chat_id.clone();
                }
                if st.active_video_id == vid || st.active_video_id.is_empty() {
                    st.active_video_id = vid.to_string();
                    st.active_live_chat_id = chat_id.clone();
                }
                return Ok(chat_id);
            }
        }

        self.resolve_live_chat_id(http_client, api_base, token)
            .await
    }

    pub(crate) async fn resolve_live_chat_id(
        &self,
        http_client: &reqwest::Client,
        api_base: &str,
        token: &str,
    ) -> Result<String, YouTubeError> {
        let (cached, mut video_id, target) = {
            let st = self.inner.state.lock();
            (
                st.active_live_chat_id.clone(),
                st.active_video_id.clone(),
                st.target.clone(),
            )
        };

        if !cached.is_empty() {
            return Ok(cached);
        }

        if video_id.is_empty() {
            video_id = extract_video_id_from_target_url(&target);
        }

        if !video_id.is_empty() {
            if let Ok(chat_id) =
                fetch_live_chat_id_by_video(http_client, api_base, token, &video_id).await
            {
                if !chat_id.is_empty() {
                    let mut st = self.inner.state.lock();
                    st.active_video_id = video_id;
                    st.active_live_chat_id = chat_id.clone();
                    return Ok(chat_id);
                }
            }
        }

        let streams = fetch_active_broadcasts(http_client, api_base, token).await?;
        let Some(first) = streams.into_iter().next() else {
            return Err(YouTubeError::NotFound(
                "no active YouTube liveChatId found for stream".into(),
            ));
        };
        let mut st = self.inner.state.lock();
        if !first.video_id.is_empty() {
            st.active_video_id = first.video_id;
        }
        st.active_live_chat_id = first.live_chat_id.clone();
        Ok(first.live_chat_id)
    }

    pub(crate) async fn resolve_active_broadcast_ids(
        &self,
        http_client: &reqwest::Client,
        api_base: &str,
        token: &str,
    ) -> Result<(Vec<String>, String), YouTubeError> {
        let mut seen = HashSet::new();
        let mut ids = Vec::new();
        let add_id = |ids: &mut Vec<String>, seen: &mut HashSet<String>, raw: &str| {
            let id = raw.trim();
            if !id.is_empty() && seen.insert(id.to_string()) {
                ids.push(id.to_string());
            }
        };

        {
            let st = self.inner.state.lock();
            for vid in st.active_workers.keys() {
                add_id(&mut ids, &mut seen, vid);
            }
            if ids.is_empty() {
                add_id(&mut ids, &mut seen, &st.active_video_id);
            }
            if ids.is_empty() {
                add_id(
                    &mut ids,
                    &mut seen,
                    &extract_video_id_from_target_url(&st.target),
                );
            }
        }

        if !ids.is_empty() {
            return Ok((ids, token.to_string()));
        }

        let mut cur_token = token.to_string();
        let streams = match fetch_active_broadcasts(http_client, api_base, &cur_token).await {
            Ok(s) => s,
            Err(YouTubeError::ApiHttp { status: 401, .. }) => {
                if let Some(oauth) = self.oauth_manager() {
                    if let Ok(new_tok) = oauth.handle_unauthorized_token(&cur_token).await {
                        if !new_tok.is_empty() {
                            cur_token = new_tok;
                            fetch_active_broadcasts(http_client, api_base, &cur_token).await?
                        } else {
                            return Err(YouTubeError::ApiHttp {
                                status: 401,
                                message: "youtube liveBroadcasts.list HTTP 401".into(),
                            });
                        }
                    } else {
                        return Err(YouTubeError::ApiHttp {
                            status: 401,
                            message: "youtube liveBroadcasts.list HTTP 401".into(),
                        });
                    }
                } else {
                    return Err(YouTubeError::ApiHttp {
                        status: 401,
                        message: "youtube liveBroadcasts.list HTTP 401".into(),
                    });
                }
            }
            Err(e) => return Err(e),
        };

        for s in streams {
            add_id(&mut ids, &mut seen, &s.video_id);
        }
        if ids.is_empty() {
            return Err(YouTubeError::NotFound(
                "no active YouTube broadcast ID found".into(),
            ));
        }
        Ok((ids, cur_token))
    }

    fn update_status(&self, status: ConnectionStatus, detail: &str) {
        let cb = {
            let mut st = self.inner.state.lock();
            if !st.running && status != ConnectionStatus::Disconnected {
                return;
            }
            st.status = status;
            self.inner.on_status_change.clone()
        };
        if let Some(cb) = cb {
            cb(status, detail.to_string());
        }
    }

    fn effective_rediscover_interval(&self) -> Duration {
        let st = self.inner.state.lock();
        if !st.wait_interval.is_zero()
            && st.wait_interval < Duration::from_secs(2)
            && st.rediscover_interval == DEFAULT_REDISCOVER_POLL
        {
            return st.wait_interval;
        }
        if st.rediscover_interval.is_zero() {
            DEFAULT_REDISCOVER_POLL
        } else {
            st.rediscover_interval
        }
    }

    async fn run_loop(&self, mut shutdown_rx: watch::Receiver<bool>, target: String) {
        let (mut live_url, display_name) = normalize_target(&target);
        let base_url = self.inner.state.lock().base_url.clone();
        if base_url != DEFAULT_YOUTUBE_BASE_URL && !target.starts_with("http") {
            live_url = format!(
                "{}/{}/live",
                base_url.trim_end_matches('/'),
                display_name.trim_start_matches('@')
            );
        }

        let (worker_done_tx, mut worker_done_rx) = mpsc::channel::<()>(8);
        let mut last_notified_count: isize = -1;

        loop {
            if *shutdown_rx.borrow() {
                return;
            }

            let streams = self
                .discover_streams(&target, &live_url)
                .await
                .unwrap_or_default();
            if *shutdown_rx.borrow() {
                return;
            }

            let mut to_start: Vec<(String, DiscoveredStream)> = Vec::new();
            for ds in streams {
                let key = if ds.info.video_id.is_empty() {
                    "__default__".to_string()
                } else {
                    ds.info.video_id.clone()
                };

                {
                    let mut st = self.inner.state.lock();
                    if let Some(w) = st.active_workers.get_mut(&key) {
                        if !ds.info.live_chat_id.is_empty() && w.info.live_chat_id.is_empty() {
                            w.info.live_chat_id = ds.info.live_chat_id.clone();
                        }
                        if !ds.info.title.is_empty() && w.info.title.is_empty() {
                            w.info.title = ds.info.title.clone();
                        }
                        if ds.info.orientation != StreamOrientation::Unknown
                            && w.info.orientation == StreamOrientation::Unknown
                        {
                            w.info.orientation = ds.info.orientation;
                        }
                        continue;
                    }

                    // Avoid spawning a second worker if an existing worker already owns this liveChatId
                    if !ds.info.live_chat_id.is_empty()
                        && st.active_workers.values().any(|w| {
                            !w.info.live_chat_id.is_empty()
                                && w.info.live_chat_id == ds.info.live_chat_id
                        })
                    {
                        continue;
                    }

                    st.active_workers.insert(
                        key.clone(),
                        BroadcastWorker {
                            info: ds.info.clone(),
                        },
                    );
                    if !ds.info.video_id.is_empty() && st.active_video_id.is_empty() {
                        st.active_video_id = ds.info.video_id.clone();
                    }
                    if !ds.info.live_chat_id.is_empty() && st.active_live_chat_id.is_empty() {
                        st.active_live_chat_id = ds.info.live_chat_id.clone();
                    }
                }

                info!(
                    "[YouTube] Discovered active live chat for {} (video={}, orientation={})",
                    display_name,
                    ds.info.video_id,
                    ds.info.orientation.as_str()
                );
                to_start.push((key, ds));
            }

            let active_count = self.active_stream_count() as isize;
            if active_count > 0 {
                if last_notified_count != active_count {
                    last_notified_count = active_count;
                    self.update_status(ConnectionStatus::Connected, &display_name);
                }
                for (key, ds) in to_start {
                    let runner = self.clone();
                    let disp = display_name.clone();
                    let done_tx = worker_done_tx.clone();
                    let rx = shutdown_rx.clone();
                    tokio::spawn(async move {
                        runner.run_worker(rx, disp, key, ds, done_tx).await;
                    });
                }
                let rediscover = self.effective_rediscover_interval();
                tokio::select! {
                    _ = shutdown_rx.changed() => return,
                    _ = worker_done_rx.recv() => {}
                    _ = tokio::time::sleep(rediscover) => {}
                }
            } else {
                if last_notified_count != 0 {
                    last_notified_count = 0;
                    self.update_status(ConnectionStatus::WaitingForStream, &display_name);
                }
                let wait = self.inner.state.lock().wait_interval;
                tokio::select! {
                    _ = shutdown_rx.changed() => return,
                    _ = tokio::time::sleep(wait) => {}
                }
            }
        }
    }

    async fn run_worker(
        &self,
        mut shutdown_rx: watch::Receiver<bool>,
        display: String,
        key: String,
        ds: DiscoveredStream,
        done_tx: mpsc::Sender<()>,
    ) {
        if ds.api_key == DATA_API_STREAM_MARKER {
            self.stream_data_api_live_chat(&mut shutdown_rx, &ds.info, &ds.continuation)
                .await;
        } else {
            self.stream_live_chat(&mut shutdown_rx, &ds.info, &ds.api_key, &ds.continuation)
                .await;
        }

        let (remaining, running) = {
            let mut st = self.inner.state.lock();
            st.active_workers.remove(&key);
            if st.active_video_id == ds.info.video_id {
                st.active_video_id.clear();
                st.active_live_chat_id.clear();
                if let Some((next_vid, next_chat)) = st
                    .active_workers
                    .values()
                    .next()
                    .map(|w| (w.info.video_id.clone(), w.info.live_chat_id.clone()))
                {
                    st.active_video_id = next_vid;
                    st.active_live_chat_id = next_chat;
                }
            }
            (st.active_workers.len(), st.running)
        };

        if running && !*shutdown_rx.borrow() {
            if remaining > 0 {
                self.update_status(ConnectionStatus::Connected, &display);
            } else {
                self.update_status(ConnectionStatus::WaitingForStream, &display);
            }
        }
        let _ = done_tx.try_send(());
    }

    async fn discover_streams(
        &self,
        target: &str,
        live_url: &str,
    ) -> Result<Vec<DiscoveredStream>, YouTubeError> {
        let (has_oauth, base_url, active_vids, active_chats) = {
            let st = self.inner.state.lock();
            let has_oauth = st.oauth.as_ref().is_some_and(OAuthManager::has_token);
            let base = st.base_url.trim_end_matches('/').to_string();
            let mut vids = HashSet::new();
            let mut chats = HashSet::new();
            for (k, w) in &st.active_workers {
                vids.insert(k.clone());
                if !w.info.video_id.is_empty() {
                    vids.insert(w.info.video_id.clone());
                }
                if !w.info.live_chat_id.is_empty() {
                    chats.insert(w.info.live_chat_id.clone());
                }
            }
            (has_oauth, base, vids, chats)
        };

        let mut results: Vec<DiscoveredStream> = Vec::new();
        let mut result_idx_by_vid: HashMap<String, usize> = HashMap::new();
        let mut seen_chats: HashSet<String> = HashSet::new();
        let mut last_err: Option<YouTubeError> = None;

        fn push_discovered(
            results: &mut Vec<DiscoveredStream>,
            result_idx_by_vid: &mut HashMap<String, usize>,
            seen_chats: &mut HashSet<String>,
            active_chats: &HashSet<String>,
            ds: DiscoveredStream,
        ) {
            let vid = ds.info.video_id.clone();
            if !vid.is_empty() {
                if let Some(&idx) = result_idx_by_vid.get(&vid) {
                    if !ds.info.live_chat_id.is_empty() && results[idx].info.live_chat_id.is_empty()
                    {
                        results[idx].info.live_chat_id = ds.info.live_chat_id;
                    }
                    if !ds.info.title.is_empty() && results[idx].info.title.is_empty() {
                        results[idx].info.title = ds.info.title;
                    }
                    if ds.info.orientation != StreamOrientation::Unknown
                        && results[idx].info.orientation == StreamOrientation::Unknown
                    {
                        results[idx].info.orientation = ds.info.orientation;
                    }
                    return;
                }
            }
            if !ds.info.live_chat_id.is_empty() {
                if seen_chats.contains(&ds.info.live_chat_id)
                    || active_chats.contains(&ds.info.live_chat_id)
                {
                    return;
                }
                seen_chats.insert(ds.info.live_chat_id.clone());
            }
            if !vid.is_empty() {
                result_idx_by_vid.insert(vid, results.len());
            }
            results.push(ds);
        }

        // Step 1: Channel /streams tab discovery (0 quota; finds horizontal + vertical streams)
        let streams_tab = normalize_streams_tab_url(target);
        let is_channel = streams_tab.is_some();
        if let Some(mut streams_url) = streams_tab {
            if base_url != DEFAULT_YOUTUBE_BASE_URL && !target.starts_with("http") {
                let (_, disp) = normalize_target(target);
                streams_url = format!("{base_url}/{}/streams", disp.trim_start_matches('@'));
            }
            if let Ok(vids) = self.fetch_streams_tab_video_ids(&streams_url).await {
                for vid in vids {
                    if active_vids.contains(&vid) {
                        continue;
                    }
                    let watch_url = format!("{base_url}/watch?v={vid}");
                    if let Ok((k, cont, mut info)) = self.fetch_watch_page_tokens(&watch_url).await
                    {
                        if !k.is_empty() && !cont.is_empty() {
                            if info.video_id.is_empty() {
                                info.video_id = vid;
                            }
                            push_discovered(
                                &mut results,
                                &mut result_idx_by_vid,
                                &mut seen_chats,
                                &active_chats,
                                DiscoveredStream {
                                    info,
                                    api_key: k,
                                    continuation: cont,
                                },
                            );
                        }
                    }
                }
            }
        }

        // Step 2: Direct liveURL fallback
        if !is_channel || (results.is_empty() && active_vids.is_empty()) {
            match self.fetch_watch_page_tokens(live_url).await {
                Ok((k, cont, info)) if !k.is_empty() && !cont.is_empty() => {
                    let key = if info.video_id.is_empty() {
                        "__default__"
                    } else {
                        &info.video_id
                    };
                    if !active_vids.contains(key) {
                        push_discovered(
                            &mut results,
                            &mut result_idx_by_vid,
                            &mut seen_chats,
                            &active_chats,
                            DiscoveredStream {
                                info,
                                api_key: k,
                                continuation: cont,
                            },
                        );
                    }
                }
                Ok(_) => {}
                Err(e) => last_err = Some(e),
            }
        }

        // Step 3: Authenticated OAuth discovery (Private/Unlisted/Testing & concurrent broadcasts)
        if has_oauth {
            if let Ok(broadcasts) = self.discover_authenticated_broadcasts().await {
                for b in broadcasts {
                    if b.video_id.is_empty() {
                        continue;
                    }
                    if let Some(&idx) = result_idx_by_vid.get(&b.video_id) {
                        if !b.live_chat_id.is_empty() && results[idx].info.live_chat_id.is_empty() {
                            results[idx].info.live_chat_id = b.live_chat_id;
                        }
                        if !b.title.is_empty() && results[idx].info.title.is_empty() {
                            results[idx].info.title = b.title;
                        }
                        continue;
                    }
                    if active_vids.contains(&b.video_id) {
                        let mut st = self.inner.state.lock();
                        if let Some(w) = st.active_workers.get_mut(&b.video_id) {
                            if !b.live_chat_id.is_empty() && w.info.live_chat_id.is_empty() {
                                w.info.live_chat_id = b.live_chat_id;
                            }
                            if !b.title.is_empty() && w.info.title.is_empty() {
                                w.info.title = b.title;
                            }
                        }
                        continue;
                    }
                    if !b.live_chat_id.is_empty() && active_chats.contains(&b.live_chat_id) {
                        continue;
                    }

                    let watch_url = format!("{base_url}/watch?v={}", b.video_id);
                    if let Ok((k, cont, mut info)) = self.fetch_watch_page_tokens(&watch_url).await
                    {
                        if !k.is_empty() && !cont.is_empty() {
                            if info.video_id.is_empty() {
                                info.video_id = b.video_id;
                            }
                            if info.live_chat_id.is_empty() {
                                info.live_chat_id = b.live_chat_id;
                            }
                            if info.title.is_empty() {
                                info.title = b.title;
                            }
                            push_discovered(
                                &mut results,
                                &mut result_idx_by_vid,
                                &mut seen_chats,
                                &active_chats,
                                DiscoveredStream {
                                    info,
                                    api_key: k,
                                    continuation: cont,
                                },
                            );
                            continue;
                        }
                    }

                    // Private/Testing fallback: YouTube Data API v3 liveChat polling
                    if !b.live_chat_id.is_empty() {
                        let cont = b.live_chat_id.clone();
                        push_discovered(
                            &mut results,
                            &mut result_idx_by_vid,
                            &mut seen_chats,
                            &active_chats,
                            DiscoveredStream {
                                info: b,
                                api_key: DATA_API_STREAM_MARKER.to_string(),
                                continuation: cont,
                            },
                        );
                    }
                }
            }
        }

        if results.is_empty() {
            if let Some(err) = last_err {
                return Err(err);
            }
        }
        Ok(results)
    }

    async fn fetch_streams_tab_video_ids(
        &self,
        streams_url: &str,
    ) -> Result<Vec<String>, YouTubeError> {
        let http_client = self.inner.state.lock().http_client.clone();
        let resp = http_client
            .get(streams_url)
            .header(reqwest::header::USER_AGENT, DEFAULT_USER_AGENT)
            .header(reqwest::header::ACCEPT_LANGUAGE, "en-US,en;q=0.9")
            .header(reqwest::header::COOKIE, "CONSENT=YES+cb")
            .send()
            .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::OK {
            return Err(YouTubeError::ApiHttp {
                status: status.as_u16(),
                message: format!("unexpected status {}", status.as_u16()),
            });
        }

        let bytes = resp.bytes().await?;
        let capped = &bytes[..bytes.len().min(8 * 1024 * 1024)];
        let html = String::from_utf8_lossy(capped);
        Ok(extract_active_live_video_ids(&html))
    }

    async fn fetch_watch_page_tokens(
        &self,
        live_url: &str,
    ) -> Result<(String, String, StreamInfo), YouTubeError> {
        let http_client = self.inner.state.lock().http_client.clone();
        let resp = http_client
            .get(live_url)
            .header(reqwest::header::USER_AGENT, DEFAULT_USER_AGENT)
            .header(reqwest::header::ACCEPT_LANGUAGE, "en-US,en;q=0.9")
            .header(reqwest::header::COOKIE, "CONSENT=YES+cb")
            .send()
            .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::OK {
            return Err(YouTubeError::ApiHttp {
                status: status.as_u16(),
                message: format!("unexpected status {}", status.as_u16()),
            });
        }

        let bytes = resp.bytes().await?;
        let capped = &bytes[..bytes.len().min(8 * 1024 * 1024)];
        let html = String::from_utf8_lossy(capped);

        let Some((api_key, continuation)) = extract_bootstrap_tokens(&html) else {
            return Err(YouTubeError::NotLive(
                "stream not currently live or chat disabled".into(),
            ));
        };
        let info = extract_watch_page_metadata(&html)
            .map(|(i, _)| i)
            .unwrap_or_default();
        if !info.video_id.is_empty() {
            let mut st = self.inner.state.lock();
            if st.active_video_id.is_empty() {
                st.active_video_id = info.video_id.clone();
            }
        }
        Ok((api_key, continuation, info))
    }

    async fn stream_live_chat(
        &self,
        shutdown_rx: &mut watch::Receiver<bool>,
        stream: &StreamInfo,
        api_key: &str,
        initial_continuation: &str,
    ) {
        let mut continuation = initial_continuation.to_string();
        let mut is_first_poll = true;

        while !continuation.is_empty() {
            if *shutdown_rx.borrow() {
                return;
            }

            let batch = match self.fetch_live_chat_page(api_key, &continuation).await {
                Ok(b) => b,
                Err(e) => {
                    if !*shutdown_rx.borrow() {
                        warn!(
                            "[YouTube] Live chat poll error (video={}): {}",
                            stream.video_id, e
                        );
                    }
                    return;
                }
            };

            self.dispatch_polled_batch(stream, batch.events, batch.mod_events, is_first_poll);
            is_first_poll = false;
            continuation = batch.next_continuation;
            if continuation.is_empty() {
                return;
            }

            tokio::select! {
                _ = shutdown_rx.changed() => return,
                _ = tokio::time::sleep(batch.poll_delay) => {}
            }
        }
    }

    async fn stream_data_api_live_chat(
        &self,
        shutdown_rx: &mut watch::Receiver<bool>,
        stream: &StreamInfo,
        live_chat_id: &str,
    ) {
        let mut page_token = String::new();
        let mut is_first_poll = true;

        loop {
            if *shutdown_rx.borrow() {
                return;
            }

            // Periodically check if the broadcast became Public/Unlisted to switch to 0-quota InnerTube.
            if !is_first_poll && !stream.video_id.is_empty() {
                let base_url = self
                    .inner
                    .state
                    .lock()
                    .base_url
                    .trim_end_matches('/')
                    .to_string();
                let watch_url = format!("{base_url}/watch?v={}", stream.video_id);
                if let Ok((k, cont, mut info)) = self.fetch_watch_page_tokens(&watch_url).await {
                    if !k.is_empty() && !cont.is_empty() {
                        if info.video_id.is_empty() {
                            info.video_id = stream.video_id.clone();
                        }
                        if info.live_chat_id.is_empty() {
                            info.live_chat_id = live_chat_id.to_string();
                        }
                        if info.title.is_empty() {
                            info.title = stream.title.clone();
                        }
                        {
                            let mut st = self.inner.state.lock();
                            if let Some(w) = st.active_workers.get_mut(&stream.video_id) {
                                w.info = info.clone();
                            }
                        }
                        debug!(
                            "[YouTube] Broadcast {} is now accessible via InnerTube; switching from Data API",
                            stream.video_id
                        );
                        self.stream_live_chat(shutdown_rx, &info, &k, &cont).await;
                        return;
                    }
                }
            }

            let batch = match self
                .fetch_data_api_live_chat_page(live_chat_id, &page_token)
                .await
            {
                Ok(b) => b,
                Err(e) => {
                    if !*shutdown_rx.borrow() {
                        warn!(
                            "[YouTube] Data API live chat poll error (video={}): {}",
                            stream.video_id, e
                        );
                    }
                    return;
                }
            };

            self.dispatch_polled_batch(stream, batch.events, batch.mod_events, is_first_poll);
            is_first_poll = false;
            if batch.next_continuation.is_empty() {
                return;
            }
            page_token = batch.next_continuation;

            tokio::select! {
                _ = shutdown_rx.changed() => return,
                _ = tokio::time::sleep(batch.poll_delay) => {}
            }
        }
    }

    fn dispatch_polled_batch(
        &self,
        stream: &StreamInfo,
        events: Vec<Event>,
        mod_events: Vec<ModerationEvent>,
        is_first_poll: bool,
    ) {
        let target_chan = self.target();

        // Dispatch moderation events immediately
        if let Some(on_mod) = &self.inner.on_moderation {
            for mut mod_ev in mod_events {
                if mod_ev.channel.is_empty() {
                    mod_ev.channel = target_chan.clone();
                }
                on_mod(mod_ev);
            }
        }

        let now = Utc::now();
        for mut ev in events {
            if ev.channel.is_empty() {
                ev.channel = target_chan.clone();
            }
            if ev.stream_id.is_empty() {
                ev.stream_id = stream.video_id.clone();
            }
            if ev.stream_title.is_empty() {
                ev.stream_title = stream.title.clone();
            }
            if ev.stream_orientation.is_empty() {
                ev.stream_orientation = stream.orientation.as_str().to_string();
            }

            let already_seen = {
                let mut st = self.inner.state.lock();
                if st.seen_ids.contains(&ev.id) {
                    true
                } else {
                    if !ev.id.is_empty() {
                        if st.seen_ids.len() > 5000 {
                            st.seen_ids.clear();
                        }
                        st.seen_ids.insert(ev.id.clone());
                        if !stream.video_id.is_empty() {
                            if st.msg_video_id.len() > 5000 {
                                st.msg_video_id.clear();
                            }
                            st.msg_video_id
                                .insert(ev.id.clone(), stream.video_id.clone());
                        }
                    }
                    false
                }
            };

            if already_seen {
                continue;
            }

            // Skip historical chat messages older than 15 seconds on the initial bootstrap batch
            if is_first_poll
                && ev.kind == EventKind::Message
                && now.signed_duration_since(ev.timestamp) > TimeDelta::seconds(15)
            {
                continue;
            }

            if let Some(on_event) = &self.inner.on_event {
                on_event(ev);
            }
        }
    }

    async fn fetch_live_chat_page(
        &self,
        api_key: &str,
        continuation: &str,
    ) -> Result<ParsedChatBatch, YouTubeError> {
        let (http_client, base_url) = {
            let st = self.inner.state.lock();
            (
                st.http_client.clone(),
                st.base_url.trim_end_matches('/').to_string(),
            )
        };
        let endpoint = format!(
            "{base_url}/youtubei/v1/live_chat/get_live_chat?key={api_key}&prettyPrint=false"
        );

        let payload = GetLiveChatRequest {
            context: InnerTubeContext {
                client: InnerTubeClient {
                    client_name: INNERTUBE_CLIENT_NAME.to_string(),
                    client_version: INNERTUBE_CLIENT_VER.to_string(),
                    hl: "en".to_string(),
                    gl: "US".to_string(),
                },
            },
            continuation: continuation.to_string(),
        };

        let resp = http_client
            .post(&endpoint)
            .header(reqwest::header::USER_AGENT, DEFAULT_USER_AGENT)
            .json(&payload)
            .send()
            .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::OK {
            return Err(YouTubeError::ApiHttp {
                status: status.as_u16(),
                message: format!("get_live_chat HTTP {}", status.as_u16()),
            });
        }

        let data = resp.bytes().await?;
        let capped = &data[..data.len().min(4 * 1024 * 1024)];
        parse_live_chat_response(capped)
    }

    #[cfg(test)]
    pub(crate) fn set_active_live_chat_id_for_test(&self, chat_id: &str) {
        self.inner.state.lock().active_live_chat_id = chat_id.to_string();
    }

    #[cfg(test)]
    pub(crate) fn set_active_video_id_for_test(&self, video_id: &str) {
        self.inner.state.lock().active_video_id = video_id.to_string();
    }

    #[cfg(test)]
    pub(crate) fn insert_worker_for_test(&self, key: &str, info: StreamInfo) {
        self.inner
            .state
            .lock()
            .active_workers
            .insert(key.to_string(), BroadcastWorker { info });
    }

    #[cfg(test)]
    pub(crate) fn insert_msg_video_id_for_test(&self, msg_id: &str, video_id: &str) {
        self.inner
            .state
            .lock()
            .msg_video_id
            .insert(msg_id.to_string(), video_id.to_string());
    }
}
