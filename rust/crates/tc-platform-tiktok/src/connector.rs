//! TikTok Live connector lifecycle, event mappers, role extraction, and outbound chat hook.
//!
//! Ported from Go `pkg/platform/tiktok/connector.go`.

use std::collections::HashSet;
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::{Duration, Instant};

use async_trait::async_trait;
use chrono::{DateTime, Utc};
use once_cell::sync::Lazy;
use parking_lot::Mutex;
use regex::Regex;
use tc_chat::{extract_mentions, has_visible_text, EmoteSpan, Event, EventKind};
use tokio::sync::{mpsc, watch};
use tokio::task::JoinHandle;
use tracing::{info, warn};
use url::Url;

use crate::client::LiveClient;
use crate::error::TikTokError;
use crate::events::{
    BarrageEvent, ChatEvent, EmoteChatEvent, GiftEvent, LikeEvent, SubNotifyEvent, TikTokEvent,
    User, UserEvent, UserEventType, UserIdentity, CONTROL_ACTION_STREAM_ENDED,
};
use crate::gifts::{
    build_gift_chat_event, first_non_empty_url, GiftCatalog, GiftDebouncer, GiftInput,
    DEFAULT_GIFT_DEBOUNCE_WINDOW, DEFAULT_HEART_ME_GIFT_ID, DEFAULT_HEART_ME_ICON_URL,
};

pub const DEFAULT_STREAM_WAIT_POLL: Duration = Duration::from_secs(15);
pub const DEFAULT_STREAM_IDLE_TIMEOUT: Duration = Duration::from_secs(90);
pub const DEFAULT_HEARTBEAT_INTERVAL: Duration = Duration::from_secs(60);
const OFFLINE_POLL_LOG_EVERY_N: u64 = 20;

static RE_BADGE_STR_LEVEL: Lazy<Regex> =
    Lazy::new(|| Regex::new(r#"(?i)\bstr:\s*"(?:lv\.?\s*)?(\d+)""#).expect("re_badge_str_level"));
static RE_BADGE_NUM_LEVEL: Lazy<Regex> =
    Lazy::new(|| Regex::new(r#"(?i)\b(?:number|level):\s*"?(\d+)"?"#).expect("re_badge_num_level"));

/// Live TikTok connection state.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash)]
pub enum ConnectionStatus {
    #[default]
    Disconnected,
    WaitingForStream,
    Connected,
}

impl ConnectionStatus {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Disconnected => "disconnected",
            Self::WaitingForStream => "waiting",
            Self::Connected => "connected",
        }
    }
}

pub type EventStream = mpsc::Receiver<TikTokEvent>;
pub type StreamCloseFn = Box<dyn FnOnce() + Send + Sync>;
pub type EventCallback = Arc<dyn Fn(Event) + Send + Sync>;
pub type StatusCallback = Arc<dyn Fn(ConnectionStatus, String) + Send + Sync>;
pub type RoomLikesCallback = Arc<dyn Fn(String, i32) + Send + Sync>;
pub type SendChatFn = Arc<
    dyn Fn(String) -> Pin<Box<dyn Future<Output = Result<(), TikTokError>> + Send>> + Send + Sync,
>;

/// Minimal TikTok WebCast stream-tracking surface used by `Connector`.
#[async_trait]
pub trait LiveTracker: Send + Sync {
    async fn track_user(&self, username: &str)
        -> Result<(EventStream, StreamCloseFn), TikTokError>;
    async fn check_live_user(&self, username: &str) -> Result<bool, TikTokError>;
}

/// Extracts the clean TikTok uniqueId from a `@handle`, username, or TikTok URL.
pub fn normalize_username(raw: &str) -> String {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    if trimmed.starts_with("http://") || trimmed.starts_with("https://") {
        if let Ok(u) = Url::parse(trimmed) {
            if let Some(first) = u.path().trim_matches('/').split('/').next() {
                if !first.is_empty() {
                    return first.strip_prefix('@').unwrap_or(first).to_string();
                }
            }
        }
    }
    trimmed.strip_prefix('@').unwrap_or(trimmed).to_string()
}

/// Returns `true` when an error represents a normal offline/ended stream state.
pub fn is_offline_error(err: &TikTokError) -> bool {
    matches!(
        err,
        TikTokError::StreamNotLive
            | TikTokError::UserOffline
            | TikTokError::LiveHasEnded
            | TikTokError::UserNotFound
    )
}

/// Produces a concise user-facing summary of a non-offline poll/connection error.
pub fn summarize_poll_error(err: &TikTokError) -> &'static str {
    match err {
        TikTokError::RateLimitExceeded => "Rate limit exceeded, retrying...",
        TikTokError::IpBlockedOrBanned | TikTokError::Captcha => {
            "Blocked or CAPTCHA by TikTok/Signer, retrying..."
        }
        TikTokError::HttpUserNotFound(_) => "TikTok user not found",
        _ => "Connection error, retrying...",
    }
}

#[derive(Default)]
struct StreamSessionStats {
    connected_at: Option<Instant>,
    last_event_at: Option<Instant>,
    total_events: u64,
    chat_events: u64,
    gift_events: u64,
    follow_events: u64,
    share_events: u64,
    viewer_events: u64,
    like_events: u64,
    room_events: u64,
    control_events: u64,
    history_skipped: u64,
    latest_viewers: i32,
}

struct ConnectorInner {
    wait_interval: Duration,
    debounce_window: Duration,
    stream_idle_timeout: Duration,
    heartbeat_interval: Duration,
    username: String,
    status: ConnectionStatus,
    running: bool,
    stop_tx: Option<watch::Sender<bool>>,
    loop_task: Option<JoinHandle<()>>,
    debouncer: Option<GiftDebouncer>,
    tracker: Option<Arc<dyn LiveTracker>>,
    on_room_likes: Option<RoomLikesCallback>,
    send_chat_fn: Option<SendChatFn>,
}

/// Manages zero-config TikTok Live WebCast tracking, gift streak debouncing, and outbound chat.
#[derive(Clone)]
pub struct Connector {
    inner: Arc<Mutex<ConnectorInner>>,
    catalog: GiftCatalog,
    on_event: Option<EventCallback>,
    on_status_change: Option<StatusCallback>,
}

impl Connector {
    /// Creates a new TikTok Live connector.
    pub fn new(on_event: Option<EventCallback>, on_status_change: Option<StatusCallback>) -> Self {
        Self {
            inner: Arc::new(Mutex::new(ConnectorInner {
                wait_interval: DEFAULT_STREAM_WAIT_POLL,
                debounce_window: DEFAULT_GIFT_DEBOUNCE_WINDOW,
                stream_idle_timeout: DEFAULT_STREAM_IDLE_TIMEOUT,
                heartbeat_interval: DEFAULT_HEARTBEAT_INTERVAL,
                username: String::new(),
                status: ConnectionStatus::Disconnected,
                running: false,
                stop_tx: None,
                loop_task: None,
                debouncer: None,
                tracker: None,
                on_room_likes: None,
                send_chat_fn: None,
            })),
            catalog: GiftCatalog::new(),
            on_event,
            on_status_change,
        }
    }

    /// Overrides the WebCast `LiveTracker` used for live checks and event streams (used in tests).
    pub fn set_live_tracker(&self, tracker: Option<Arc<dyn LiveTracker>>) {
        self.inner.lock().tracker = tracker;
    }

    /// Overrides the offline poll retry interval.
    pub fn set_wait_interval(&self, interval: Duration) {
        self.inner.lock().wait_interval = interval;
    }

    /// Overrides the gift combo-streak debounce window.
    pub fn set_debounce_window(&self, window: Duration) {
        self.inner.lock().debounce_window = window;
    }

    /// Overrides the stream idle watchdog timeout.
    pub fn set_stream_idle_timeout(&self, timeout: Duration) {
        self.inner.lock().stream_idle_timeout = timeout;
    }

    /// Overrides the session heartbeat logging interval.
    pub fn set_heartbeat_interval(&self, interval: Duration) {
        self.inner.lock().heartbeat_interval = interval;
    }

    /// Returns the TikTok gift metadata and icon catalog.
    pub fn catalog(&self) -> GiftCatalog {
        self.catalog.clone()
    }

    /// Registers a callback invoked with the initial room like count upon WebCast handshake.
    pub fn set_on_room_likes(&self, cb: Option<RoomLikesCallback>) {
        self.inner.lock().on_room_likes = cb;
    }

    /// Invokes the registered room-likes callback, if any.
    pub fn emit_room_likes(&self, channel: &str, total_likes: i32) {
        let cb = self.inner.lock().on_room_likes.clone();
        if let Some(f) = cb {
            f(channel.to_string(), total_likes.max(0));
        }
    }

    /// Registers the outbound chat bridge (e.g. TikFinity via Streamer.bot WS).
    pub fn set_outbound_chat_sender(&self, fn_opt: Option<SendChatFn>) {
        self.inner.lock().send_chat_fn = fn_opt;
    }

    /// Reports whether an outbound chat sender is currently configured.
    pub fn can_send_chat(&self) -> bool {
        self.inner.lock().send_chat_fn.is_some()
    }

    /// Dispatches an outbound chat message through the configured TikFinity/bridge sender.
    pub async fn send_chat_message(&self, text: &str) -> Result<(), TikTokError> {
        let trimmed = text.trim();
        if trimmed.is_empty() {
            return Err(TikTokError::EmptyMessage);
        }
        let sender = self
            .inner
            .lock()
            .send_chat_fn
            .clone()
            .ok_or(TikTokError::OutboundNotConfigured)?;
        sender(trimmed.to_string()).await
    }

    /// Checks whether the given TikTok username or URL is currently broadcasting live.
    pub async fn check_live_user(&self, username: &str) -> Result<bool, TikTokError> {
        let clean = normalize_username(username);
        if clean.is_empty() {
            return Err(TikTokError::EmptyUsername);
        }
        let tracker = self.get_or_default_tracker();
        tracker.check_live_user(&clean).await
    }

    /// Returns the current connection status.
    pub fn status(&self) -> ConnectionStatus {
        self.inner.lock().status
    }

    /// Returns the active TikTok username.
    pub fn username(&self) -> String {
        self.inner.lock().username.clone()
    }

    #[cfg(test)]
    pub(crate) fn set_username_for_test(&self, username: &str) {
        self.inner.lock().username = username.to_string();
    }

    /// Starts watching the given TikTok `@username` or live URL.
    pub fn start(&self, target: &str) -> Result<(), TikTokError> {
        let clean_user = normalize_username(target);
        if clean_user.is_empty() {
            return Err(TikTokError::EmptyUsername);
        }

        let (stop_tx, stop_rx) = watch::channel(false);
        let old_task;
        {
            let mut inner = self.inner.lock();
            if inner.running && inner.username == clean_user {
                return Ok(());
            }

            info!(
                username = %clean_user,
                raw_input = %target,
                poll_interval = ?inner.wait_interval,
                debounce_window = ?inner.debounce_window,
                idle_timeout = ?inner.stream_idle_timeout,
                "starting TikTok connector"
            );

            if let Some(prev_stop) = inner.stop_tx.take() {
                let _ = prev_stop.send(true);
            }
            if let Some(prev_deb) = inner.debouncer.take() {
                prev_deb.close();
            }
            old_task = inner.loop_task.take();

            inner.username = clean_user.clone();
            inner.running = true;
            inner.stop_tx = Some(stop_tx);

            let on_event = self.on_event.clone();
            let user_for_deb = clean_user.clone();
            let debouncer = GiftDebouncer::new(
                inner.debounce_window,
                Arc::new(move |mut ev| {
                    if ev.channel.is_empty() {
                        ev.channel = user_for_deb.clone();
                    }
                    if let Some(cb) = &on_event {
                        cb(ev);
                    }
                }),
            );
            inner.debouncer = Some(debouncer);
        }

        if let Some(task) = old_task {
            task.abort();
        }

        let this = self.clone();
        let task = tokio::spawn(async move {
            this.run_loop(stop_rx, clean_user).await;
        });
        self.inner.lock().loop_task = Some(task);
        Ok(())
    }

    /// Halts the TikTok Live connector and cancels pending gift timers.
    pub async fn stop(&self) {
        let (task, notify_stopped) = {
            let mut inner = self.inner.lock();
            let was_running = inner.running;
            let prev_status = inner.status;
            inner.running = false;
            if let Some(stop_tx) = inner.stop_tx.take() {
                let _ = stop_tx.send(true);
            }
            if let Some(deb) = inner.debouncer.take() {
                deb.close();
            }
            let task = inner.loop_task.take();
            let notify = was_running || prev_status != ConnectionStatus::Disconnected;
            if notify {
                inner.status = ConnectionStatus::Disconnected;
            }
            (task, notify)
        };

        if let Some(t) = task {
            t.abort();
            let _ = t.await;
        }
        if notify_stopped {
            if let Some(cb) = &self.on_status_change {
                cb(ConnectionStatus::Disconnected, "Stopped".to_string());
            }
        }
    }

    /// Processes a single raw `TikTokEvent`. Returns `true` if the connector should disconnect.
    pub fn handle_raw_event(&self, raw_ev: TikTokEvent) -> bool {
        self.handle_raw_event_with_stats(raw_ev, None)
    }

    fn handle_raw_event_with_stats(
        &self,
        raw_ev: TikTokEvent,
        stats: Option<&mut StreamSessionStats>,
    ) -> bool {
        match raw_ev {
            TikTokEvent::Chat(e) => {
                if e.is_history {
                    if let Some(s) = stats {
                        s.history_skipped += 1;
                    }
                    return false;
                }
                if let Some(s) = stats {
                    s.chat_events += 1;
                }
                if let Some(ev) = map_chat_event(&e) {
                    self.emit_event(ev);
                }
            }
            TikTokEvent::Gift(e) => {
                if e.is_history {
                    if let Some(s) = stats {
                        s.history_skipped += 1;
                    }
                    return false;
                }
                if let Some(s) = stats {
                    s.gift_events += 1;
                }
                let input = self.map_gift_event(&e);
                let deb = self.inner.lock().debouncer.clone();
                if let Some(d) = deb {
                    d.submit(input);
                } else {
                    self.emit_event(build_gift_chat_event(&input));
                }
            }
            TikTokEvent::User(e) => {
                if e.is_history {
                    if let Some(s) = stats {
                        s.history_skipped += 1;
                    }
                    return false;
                }
                if let Some(ev) = map_user_event(&e) {
                    if let Some(s) = stats {
                        match ev.kind {
                            EventKind::Follow => s.follow_events += 1,
                            EventKind::Share => s.share_events += 1,
                            _ => {}
                        }
                    }
                    self.emit_event(ev);
                }
            }
            TikTokEvent::Viewers(e) => {
                if let Some(s) = stats {
                    s.viewer_events += 1;
                    s.latest_viewers = e.viewers;
                }
            }
            TikTokEvent::Like(e) => {
                if e.is_history {
                    if let Some(s) = stats {
                        s.history_skipped += 1;
                    }
                    return false;
                }
                if let Some(s) = stats {
                    s.like_events += 1;
                }
                if let Some(ev) = map_like_event(&e) {
                    self.emit_event(ev);
                }
            }
            TikTokEvent::Room(e) => {
                if let Some(s) = stats {
                    s.room_events += 1;
                }
                if !e.is_history {
                    info!(event_type = %e.event_type, message = %e.message, "TikTok RoomEvent");
                }
            }
            TikTokEvent::Control(e) => {
                if let Some(s) = stats {
                    s.control_events += 1;
                }
                info!(action = e.action, description = %e.description, "TikTok ControlEvent");
                if e.action == CONTROL_ACTION_STREAM_ENDED {
                    return true;
                }
            }
            TikTokEvent::EmoteChat(e) => {
                if e.is_history {
                    if let Some(s) = stats {
                        s.history_skipped += 1;
                    }
                    return false;
                }
                if let Some(s) = stats {
                    s.chat_events += 1;
                }
                if let Some(ev) = map_emote_chat_event(&e) {
                    self.emit_event(ev);
                }
            }
            TikTokEvent::SubNotify(e) => {
                if e.is_history {
                    if let Some(s) = stats {
                        s.history_skipped += 1;
                    }
                    return false;
                }
                if let Some(ev) = map_sub_notify_event(&e) {
                    self.emit_event(ev);
                }
            }
            TikTokEvent::Barrage(e) => {
                if e.is_history {
                    if let Some(s) = stats {
                        s.history_skipped += 1;
                    }
                    return false;
                }
                self.handle_barrage_event(&e);
            }
            TikTokEvent::Disconnect(_) => {
                info!("TikTok WebSocket DisconnectEvent received; reconnecting...");
                return true;
            }
        }
        false
    }

    fn get_or_default_tracker(&self) -> Arc<dyn LiveTracker> {
        let mut inner = self.inner.lock();
        if let Some(t) = &inner.tracker {
            return Arc::clone(t);
        }
        let default_client: Arc<dyn LiveTracker> = Arc::new(LiveClient::new());
        inner.tracker = Some(Arc::clone(&default_client));
        default_client
    }

    fn update_status(&self, status: ConnectionStatus, detail: String) {
        let cb = {
            let mut inner = self.inner.lock();
            if !inner.running && status != ConnectionStatus::Disconnected {
                return;
            }
            inner.status = status;
            self.on_status_change.clone()
        };
        if let Some(f) = cb {
            f(status, detail);
        }
    }

    fn emit_event(&self, mut ev: Event) {
        if ev.channel.is_empty() {
            ev.channel = self.username();
        }
        if let Some(cb) = &self.on_event {
            cb(ev);
        }
    }

    async fn run_loop(&self, mut stop_rx: watch::Receiver<bool>, username: String) {
        let handle = format!("@{username}");
        let mut poll_count: u64 = 0;
        let mut consecutive_errors: u64 = 0;
        let mut last_offline_reason = String::new();

        loop {
            if *stop_rx.borrow() {
                return;
            }

            poll_count += 1;
            self.update_status(ConnectionStatus::WaitingForStream, handle.clone());
            let tracker = self.get_or_default_tracker();
            let wait_interval = self.inner.lock().wait_interval;

            match tracker.track_user(&username).await {
                Ok((events_rx, close_fn)) => {
                    consecutive_errors = 0;
                    last_offline_reason.clear();
                    info!(username = %handle, poll_count, "connected to TikTok live WebCast");
                    self.update_status(ConnectionStatus::Connected, handle.clone());
                    self.consume_stream_events(&mut stop_rx, &username, events_rx, close_fn)
                        .await;
                }
                Err(err) => {
                    if *stop_rx.borrow() {
                        return;
                    }
                    if is_offline_error(&err) {
                        consecutive_errors = 0;
                        let reason = err.to_string();
                        if poll_count == 1
                            || reason != last_offline_reason
                            || poll_count.is_multiple_of(OFFLINE_POLL_LOG_EVERY_N)
                        {
                            info!(username = %handle, poll_count, error = %err, "TikTok stream offline");
                            last_offline_reason = reason;
                        }
                    } else {
                        consecutive_errors += 1;
                        last_offline_reason.clear();
                        warn!(
                            username = %handle,
                            poll_count,
                            consecutive_errors,
                            error = %err,
                            "TikTok poll/connect error"
                        );
                        self.update_status(
                            ConnectionStatus::WaitingForStream,
                            format!("{handle} — {}", summarize_poll_error(&err)),
                        );
                    }

                    tokio::select! {
                        _ = stop_rx.changed() => {
                            if *stop_rx.borrow() {
                                return;
                            }
                        }
                        _ = tokio::time::sleep(wait_interval) => {}
                    }
                }
            }
        }
    }

    async fn consume_stream_events(
        &self,
        stop_rx: &mut watch::Receiver<bool>,
        username: &str,
        mut events_rx: EventStream,
        close_fn: StreamCloseFn,
    ) {
        let now = Instant::now();
        let mut stats = StreamSessionStats {
            connected_at: Some(now),
            last_event_at: Some(now),
            ..StreamSessionStats::default()
        };

        let (idle_timeout, hb_interval) = {
            let inner = self.inner.lock();
            let idle = if inner.stream_idle_timeout.is_zero() {
                DEFAULT_STREAM_IDLE_TIMEOUT
            } else {
                inner.stream_idle_timeout
            };
            let hb = if inner.heartbeat_interval.is_zero() {
                DEFAULT_HEARTBEAT_INTERVAL
            } else {
                inner.heartbeat_interval
            };
            (idle, hb)
        };

        let idle_sleep = tokio::time::sleep(idle_timeout);
        tokio::pin!(idle_sleep);
        let mut hb_ticker = tokio::time::interval(hb_interval);
        hb_ticker.tick().await;

        loop {
            tokio::select! {
                _ = stop_rx.changed() => {
                    if *stop_rx.borrow() {
                        break;
                    }
                }
                _ = &mut idle_sleep => {
                    warn!(
                        username,
                        idle_timeout = ?idle_timeout,
                        total_events = stats.total_events,
                        "TikTok WebCast idle watchdog triggered; forcing reconnect"
                    );
                    break;
                }
                _ = hb_ticker.tick() => {
                    let uptime = stats.connected_at.map(|t| t.elapsed()).unwrap_or_default();
                    let last_ago = stats.last_event_at.map(|t| t.elapsed()).unwrap_or_default();
                    info!(
                        username,
                        ?uptime,
                        viewers = stats.latest_viewers,
                        total_events = stats.total_events,
                        chat_events = stats.chat_events,
                        gift_events = stats.gift_events,
                        follow_events = stats.follow_events,
                        share_events = stats.share_events,
                        history_skipped = stats.history_skipped,
                        ?last_ago,
                        "TikTok WebCast heartbeat"
                    );
                }
                maybe_ev = events_rx.recv() => {
                    let Some(raw_ev) = maybe_ev else {
                        info!(username, "TikTok WebCast events channel closed");
                        break;
                    };
                    stats.last_event_at = Some(Instant::now());
                    stats.total_events += 1;
                    idle_sleep.as_mut().reset(tokio::time::Instant::now() + idle_timeout);

                    if self.handle_raw_event_with_stats(raw_ev, Some(&mut stats)) {
                        break;
                    }
                }
            }
        }

        close_fn();
        let duration = stats.connected_at.map(|t| t.elapsed()).unwrap_or_default();
        info!(
            username,
            ?duration,
            total_events = stats.total_events,
            chat = stats.chat_events,
            gifts = stats.gift_events,
            follows = stats.follow_events,
            shares = stats.share_events,
            viewers = stats.viewer_events,
            likes = stats.like_events,
            room = stats.room_events,
            control = stats.control_events,
            history_skipped = stats.history_skipped,
            "disconnected TikTok WebCast session"
        );
    }

    fn map_gift_event(&self, e: &GiftEvent) -> GiftInput {
        let (user_id, user_name, display_name) = extract_user_fields(e.user.as_ref());
        let (roles, fan_club_level) = extract_roles(e.user.as_ref(), e.user_identity.as_ref());
        let ts = event_timestamp_or_now(e.timestamp);
        let msg_id = if e.message_id != 0 {
            format!("tt-gift-{}", e.message_id)
        } else {
            String::new()
        };

        let mut gift_name = e.name.trim().to_string();
        let mut unit_diamonds = e.diamonds;
        let mut image_url = String::new();
        if let Some(entry) = self.catalog.lookup(e.id, &gift_name) {
            if gift_name.is_empty() && !entry.name.is_empty() {
                gift_name = entry.name;
            }
            if unit_diamonds <= 0 && entry.diamonds > 0 {
                unit_diamonds = entry.diamonds;
            }
            image_url = entry.image_url;
        }

        GiftInput {
            message_id: msg_id,
            user_id,
            user_name,
            display_name,
            avatar_url: extract_avatar_url(e.user.as_ref()),
            roles,
            fan_club_level,
            gift_id: e.id,
            gift_name,
            unit_diamonds,
            repeat_count: e.repeat_count,
            repeat_end: e.repeat_end,
            is_streakable: e.gift_type == 1 || e.is_combo_gift,
            image_url,
            timestamp: Some(ts),
        }
    }

    fn handle_barrage_event(&self, e: &BarrageEvent) {
        let ts = event_timestamp_or_now(e.timestamp);
        let (user_id, user_name, display_name) = extract_user_fields(e.user.as_ref());
        let (roles, mut fan_lvl) = extract_roles(e.user.as_ref(), None);
        let avatar_url = extract_avatar_url(e.user.as_ref());

        match e.barrage_type.as_str() {
            "FANSLEVELUPGRADE" => {
                if e.current_grade > fan_lvl {
                    fan_lvl = e.current_grade;
                }
                let mut icon_url = first_non_empty_url(&e.icon_urls);
                if icon_url.is_empty() {
                    if let Some(entry) = self.catalog.lookup(DEFAULT_HEART_ME_GIFT_ID, "Heart Me") {
                        icon_url = entry.image_url;
                    }
                }
                if icon_url.is_empty() {
                    icon_url = DEFAULT_HEART_ME_ICON_URL.to_string();
                }

                let message_id = if e.message_id != 0 {
                    format!("tt-barrage-gift-{}", e.message_id)
                } else {
                    String::new()
                };
                let input = GiftInput {
                    message_id,
                    user_id,
                    user_name,
                    display_name,
                    avatar_url,
                    roles,
                    fan_club_level: fan_lvl,
                    gift_id: DEFAULT_HEART_ME_GIFT_ID,
                    gift_name: "Heart Me".to_string(),
                    unit_diamonds: 1,
                    repeat_count: 1,
                    repeat_end: true,
                    is_streakable: false,
                    image_url: icon_url,
                    timestamp: Some(ts),
                };
                let deb = self.inner.lock().debouncer.clone();
                if let Some(d) = deb {
                    d.submit(input);
                } else {
                    self.emit_event(build_gift_chat_event(&input));
                }
            }
            "SUBSCRIBE" => {
                let id = if e.message_id != 0 {
                    format!("tt-sub-{}", e.message_id)
                } else {
                    format!("tt-sub-{user_id}-{}", ts.timestamp_nanos_opt().unwrap_or(0))
                };
                self.emit_event(Event {
                    id,
                    platform: "tiktok".to_string(),
                    kind: EventKind::Sub,
                    timestamp: ts,
                    user_id,
                    user_name,
                    display_name,
                    avatar_url,
                    roles,
                    fan_club_level: fan_lvl,
                    months: 1,
                    ..Event::default()
                });
            }
            "SUBSCRIBEGIFT" => {
                let count = if e.gift_sub_count > 0 {
                    e.gift_sub_count as i32
                } else {
                    1
                };
                let id = if e.message_id != 0 {
                    format!("tt-giftsub-{}", e.message_id)
                } else {
                    format!(
                        "tt-giftsub-{user_id}-{}",
                        ts.timestamp_nanos_opt().unwrap_or(0)
                    )
                };
                self.emit_event(Event {
                    id,
                    platform: "tiktok".to_string(),
                    kind: EventKind::GiftSub,
                    timestamp: ts,
                    user_id,
                    user_name,
                    display_name,
                    avatar_url,
                    roles,
                    fan_club_level: fan_lvl,
                    count,
                    ..Event::default()
                });
            }
            _ => {}
        }
    }
}

pub(crate) fn map_chat_event(e: &ChatEvent) -> Option<Event> {
    let text = e.comment.trim();
    if text.is_empty() {
        return None;
    }
    let (user_id, user_name, display_name) = extract_user_fields(e.user.as_ref());
    let (roles, fan_club_level) = extract_roles(e.user.as_ref(), e.user_identity.as_ref());
    let ts = event_timestamp_or_now(e.timestamp);
    let id = if e.message_id != 0 {
        format!("tt-msg-{}", e.message_id)
    } else {
        format!("tt-msg-{}", ts.timestamp_nanos_opt().unwrap_or(0))
    };

    Some(Event {
        id,
        platform: "tiktok".to_string(),
        kind: EventKind::Message,
        timestamp: ts,
        user_id,
        user_name,
        display_name,
        avatar_url: extract_avatar_url(e.user.as_ref()),
        roles,
        fan_club_level,
        mentions: extract_mentions(text),
        text: text.to_string(),
        ..Event::default()
    })
}

pub(crate) fn map_emote_chat_event(e: &EmoteChatEvent) -> Option<Event> {
    if e.emotes.is_empty() {
        return None;
    }
    let (user_id, user_name, display_name) = extract_user_fields(e.user.as_ref());
    let (roles, fan_club_level) = extract_roles(e.user.as_ref(), e.user_identity.as_ref());
    let ts = event_timestamp_or_now(e.timestamp);

    let mut text = String::new();
    let mut spans = Vec::with_capacity(e.emotes.len());
    let mut rune_offset = 0usize;

    for em in &e.emotes {
        let em_id = {
            let t = em.id.trim();
            if t.is_empty() {
                "emote"
            } else {
                t
            }
        };
        let token = format!(":emote_{em_id}:");
        let img_url = first_non_empty_url(&em.image_urls);
        if !text.is_empty() {
            text.push(' ');
            rune_offset += 1;
        }
        let token_runes = token.chars().count();
        text.push_str(&token);
        spans.push(EmoteSpan {
            start: rune_offset,
            end: rune_offset + token_runes,
            id: em_id.to_string(),
            name: token,
            owner_id: String::new(),
            url: img_url,
            bits: 0,
            color: String::new(),
        });
        rune_offset += token_runes;
    }

    if text.is_empty() {
        return None;
    }

    let id = if e.message_id != 0 {
        format!("tt-emote-{}", e.message_id)
    } else {
        format!(
            "tt-emote-{user_id}-{}",
            ts.timestamp_nanos_opt().unwrap_or(0)
        )
    };

    Some(Event {
        id,
        platform: "tiktok".to_string(),
        kind: EventKind::Message,
        timestamp: ts,
        user_id,
        user_name,
        display_name,
        avatar_url: extract_avatar_url(e.user.as_ref()),
        roles,
        fan_club_level,
        text,
        emote_spans: spans,
        ..Event::default()
    })
}

pub(crate) fn map_sub_notify_event(e: &SubNotifyEvent) -> Option<Event> {
    let (user_id, user_name, display_name) = extract_user_fields(e.user.as_ref());
    let (roles, fan_club_level) = extract_roles(e.user.as_ref(), None);
    let ts = event_timestamp_or_now(e.timestamp);

    let months = if e.sub_month > 0 {
        e.sub_month as i32
    } else {
        1
    };
    let kind = if months > 1 {
        EventKind::Resub
    } else {
        EventKind::Sub
    };
    let id = if e.message_id != 0 {
        format!("tt-subnotify-{}", e.message_id)
    } else {
        format!(
            "tt-subnotify-{user_id}-{}",
            ts.timestamp_nanos_opt().unwrap_or(0)
        )
    };

    Some(Event {
        id,
        platform: "tiktok".to_string(),
        kind,
        timestamp: ts,
        user_id,
        user_name,
        display_name,
        avatar_url: extract_avatar_url(e.user.as_ref()),
        roles,
        fan_club_level,
        months,
        ..Event::default()
    })
}

pub(crate) fn map_user_event(e: &UserEvent) -> Option<Event> {
    let (kind, prefix) = match e.event {
        UserEventType::Follow => (EventKind::Follow, "tt-follow-"),
        UserEventType::Share => (EventKind::Share, "tt-share-"),
        UserEventType::Join | UserEventType::Unknown(_) => return None,
    };
    let (user_id, user_name, display_name) = extract_user_fields(e.user.as_ref());
    let (roles, fan_club_level) = extract_roles(e.user.as_ref(), None);
    let ts = event_timestamp_or_now(e.timestamp);
    let id = if e.message_id != 0 {
        format!("{prefix}{}", e.message_id)
    } else {
        format!(
            "{prefix}{user_id}-{}",
            ts.timestamp_nanos_opt().unwrap_or(0)
        )
    };

    Some(Event {
        id,
        platform: "tiktok".to_string(),
        kind,
        timestamp: ts,
        user_id,
        user_name,
        display_name,
        avatar_url: extract_avatar_url(e.user.as_ref()),
        roles,
        fan_club_level,
        ..Event::default()
    })
}

pub(crate) fn map_like_event(e: &LikeEvent) -> Option<Event> {
    if e.likes <= 0 {
        return None;
    }
    let (user_id, user_name, display_name) = extract_user_fields(e.user.as_ref());
    let (roles, fan_club_level) = extract_roles(e.user.as_ref(), None);
    let ts = event_timestamp_or_now(e.timestamp);
    let id = if e.message_id != 0 {
        format!("tt-like-{}", e.message_id)
    } else {
        format!(
            "tt-like-{user_id}-{}",
            ts.timestamp_nanos_opt().unwrap_or(0)
        )
    };

    Some(Event {
        id,
        platform: "tiktok".to_string(),
        kind: EventKind::Like,
        timestamp: ts,
        user_id,
        user_name,
        display_name,
        avatar_url: extract_avatar_url(e.user.as_ref()),
        roles,
        fan_club_level,
        count: e.likes,
        amount: f64::from(e.likes),
        unit_amount: f64::from(e.total_likes),
        currency: "likes".to_string(),
        ..Event::default()
    })
}

pub(crate) fn extract_avatar_url(user: Option<&User>) -> String {
    user.and_then(|u| u.profile_picture.as_ref())
        .map(|pp| first_non_empty_url(&pp.urls))
        .unwrap_or_default()
}

pub(crate) fn extract_user_fields(user: Option<&User>) -> (String, String, String) {
    let Some(u) = user else {
        return (
            "unknown".to_string(),
            "Viewer".to_string(),
            "Viewer".to_string(),
        );
    };
    let mut user_id = if u.id != 0 {
        u.id.to_string()
    } else {
        String::new()
    };
    let mut user_name = u.username.trim().trim_start_matches('@').to_string();
    if !has_visible_text(&user_name) {
        user_name.clear();
    }
    let mut display_name = u.nickname.trim().trim_start_matches('@').to_string();
    if !has_visible_text(&display_name) {
        display_name.clear();
    }
    if display_name.is_empty() {
        display_name = user_name.clone();
    }
    if user_name.is_empty() {
        user_name = display_name.clone();
    }
    if user_id.is_empty() {
        user_id = user_name.clone();
    }
    (user_id, user_name, display_name)
}

pub(crate) fn extract_roles(
    user: Option<&User>,
    ident: Option<&UserIdentity>,
) -> (Vec<String>, i32) {
    let mut roles = Vec::new();
    let mut seen = HashSet::new();
    let mut fan_club_level = 0;

    let mut add = |role: &'static str| {
        if seen.insert(role) {
            roles.push(role.to_string());
        }
    };

    if let Some(id) = ident {
        if id.is_anchor {
            add("broadcaster");
        }
        if id.is_moderator {
            add("mod");
        }
        if id.is_subscriber {
            add("subscriber");
        }
        if id.is_gift_giver {
            add("vip");
        }
    }

    if let Some(badges) = user.and_then(|u| u.badge.as_ref()) {
        for b in &badges.badges {
            let lower = format!("{} {}", b.name, b.badge_type).to_lowercase();
            if lower.contains("moderator") || lower.contains("admin") {
                add("mod");
            }
            if is_subscriber_or_super_fan_badge(&lower) {
                add("subscriber");
            }
            if is_fan_club_badge(&lower) {
                add("fan_club");
                let lvl = parse_badge_level(&b.name);
                if lvl > fan_club_level {
                    fan_club_level = lvl;
                } else if fan_club_level == 0 {
                    fan_club_level = 1;
                }
            }
            if lower.contains("top_gifter") || lower.contains("gifter") {
                add("vip");
            }
        }
    }

    (roles, fan_club_level)
}

fn is_subscriber_or_super_fan_badge(lower: &str) -> bool {
    lower.contains("subscriber")
        || lower.contains("subs_badge")
        || lower.contains("superfan")
        || lower.contains("super_fan")
}

fn is_fan_club_badge(lower: &str) -> bool {
    lower.contains("fans_badge")
        || lower.contains("fansclub")
        || lower.contains("fan_club")
        || lower.contains("fans_club")
        || lower.contains("fans_level")
        || lower.contains("team_member")
}

fn parse_badge_level(raw: &str) -> i32 {
    if let Some(caps) = RE_BADGE_STR_LEVEL.captures(raw) {
        if let Ok(lvl) = caps[1].parse::<i32>() {
            if lvl > 0 {
                return lvl;
            }
        }
    }
    if let Some(caps) = RE_BADGE_NUM_LEVEL.captures(raw) {
        if let Ok(lvl) = caps[1].parse::<i32>() {
            if lvl > 0 {
                return lvl;
            }
        }
    }
    0
}

fn event_timestamp_or_now(ts: i64) -> DateTime<Utc> {
    if ts > 0 {
        parse_tiktok_timestamp(ts)
    } else {
        Utc::now()
    }
}

fn parse_tiktok_timestamp(ts: i64) -> DateTime<Utc> {
    if ts > 1_000_000_000_000 {
        DateTime::from_timestamp_millis(ts).unwrap_or_else(Utc::now)
    } else {
        DateTime::from_timestamp(ts, 0).unwrap_or_else(Utc::now)
    }
}
