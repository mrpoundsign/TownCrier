//! Local `axum`-backed mock servers and fake IRC transports for testing Twitch
//! connectors, OAuth managers, and session orchestration without dialing live Twitch APIs.
//!
//! Ported from Go `pkg/platform/twitch/twitchtest/server.go`.

use std::collections::{HashMap, HashSet};
use std::sync::Arc;

use async_trait::async_trait;
use axum::body::Bytes;
use axum::extract::ws::{Message, WebSocket, WebSocketUpgrade};
use axum::extract::{Query, State};
use axum::http::StatusCode;
use axum::response::IntoResponse;
use axum::routing::{any, get, post};
use axum::{Json, Router};
use parking_lot::Mutex;
use serde_json::{json, Value};
use tokio::net::TcpListener;
use tokio::sync::watch;

use crate::connector::Connector;
use crate::irc::{
    IrcClient, OnClearChatFn, OnClearMessageFn, OnIrcConnectFn, OnPrivateMessageFn, OnUserNoticeFn,
    PrivateMessage,
};
use crate::oauth::OAuthManager;
use crate::TwitchError;

struct ServerState {
    closed: bool,
    live_channels: HashSet<String>,
    joined: Vec<String>,
    irc_clients: Vec<Arc<FakeIrcClient>>,
    close_tx: watch::Sender<bool>,
    base_url: String,
}

/// Local mock Twitch GQL, Helix, OAuth, EventSub, and anonymous IRC test server.
#[derive(Clone)]
pub struct Server {
    pub url: String,
    pub ws_url: String,
    state: Arc<Mutex<ServerState>>,
}

impl Server {
    /// Starts and returns a new local Twitch test server with all channels initially offline.
    pub async fn start() -> Self {
        let listener = TcpListener::bind("127.0.0.1:0")
            .await
            .expect("bind twitchtest server");
        let addr = listener.local_addr().expect("twitchtest local_addr");
        let url = format!("http://{addr}");
        let ws_url = format!("ws://{addr}/eventsub");

        let (close_tx, close_rx) = watch::channel(false);
        let state = Arc::new(Mutex::new(ServerState {
            closed: false,
            live_channels: HashSet::new(),
            joined: Vec::new(),
            irc_clients: Vec::new(),
            close_tx,
            base_url: url.clone(),
        }));

        let app = Router::new()
            .route("/gql", post(handle_gql))
            .route("/oauth2/validate", get(handle_validate))
            .route("/oauth2/token", post(handle_token))
            .route("/oauth2/device", post(handle_device))
            .route("/helix/streams", get(handle_helix_streams))
            .route("/helix/users", get(handle_helix_users))
            .route(
                "/helix/eventsub/subscriptions",
                post(handle_helix_eventsub_subs),
            )
            .route("/helix/{*rest}", any(handle_helix_default))
            .route("/eventsub", get(handle_eventsub_ws))
            .with_state(state.clone());

        let mut shutdown_rx = close_rx;
        tokio::spawn(async move {
            let _ = axum::serve(listener, app)
                .with_graceful_shutdown(async move {
                    let _ = shutdown_rx.changed().await;
                })
                .await;
        });

        Self { url, ws_url, state }
    }

    /// Disconnects all active fake IRC clients and shuts down the mock HTTP/WS server.
    pub fn close(&self) {
        let (clients, close_tx) = {
            let mut st = self.state.lock();
            if st.closed {
                return;
            }
            st.closed = true;
            let cls = std::mem::take(&mut st.irc_clients);
            (cls, st.close_tx.clone())
        };
        let _ = close_tx.send(true);
        for cl in clients {
            cl.disconnect();
        }
    }

    /// Wires a [`Connector`] to use this local test server for IRC, GQL, EventSub, Helix, and validate.
    pub fn bind(&self, conn: &Connector) {
        let this = self.clone();
        conn.set_irc_client_factory(Some(Arc::new(move || this.new_irc_client())));
        conn.set_gql_url(format!("{}/gql", self.url));
        conn.set_event_sub_endpoints(
            &self.ws_url,
            &format!("{}/helix", self.url),
            &format!("{}/oauth2/validate", self.url),
            None,
        );
    }

    /// Wires an [`OAuthManager`] to use this local test server for device/token/validate/Helix endpoints.
    pub fn bind_oauth(&self, mgr: &OAuthManager) {
        mgr.set_endpoints(
            format!("{}/oauth2/device", self.url),
            format!("{}/oauth2/token", self.url),
        );
        mgr.set_helix_base_url(format!("{}/helix", self.url));
        mgr.set_validate_endpoint(format!("{}/oauth2/validate", self.url));
    }

    /// Marks `channel` as live or offline for both GQL and Helix `/streams` responses.
    pub fn set_live(&self, channel: &str, live: bool) {
        let clean = normalize_login(channel);
        if clean.is_empty() {
            return;
        }
        let mut st = self.state.lock();
        if live {
            st.live_channels.insert(clean);
        } else {
            st.live_channels.remove(&clean);
        }
    }

    /// Reports whether `channel` is currently marked live on this test server.
    pub fn is_live(&self, channel: &str) -> bool {
        let clean = normalize_login(channel);
        self.state.lock().live_channels.contains(&clean)
    }

    /// Returns a snapshot of channels joined via fake IRC clients.
    pub fn joined_channels(&self) -> Vec<String> {
        self.state.lock().joined.clone()
    }

    /// Creates a fake [`IrcClient`] bound to this test server.
    pub fn new_irc_client(&self) -> Arc<dyn IrcClient> {
        let (stop_tx, _) = watch::channel(false);
        let cl = Arc::new(FakeIrcClient {
            server: self.clone(),
            state: Mutex::new(FakeIrcState {
                on_connect: None,
                on_priv_msg: None,
                on_clear_msg: None,
                on_clear_chat: None,
                on_user_notice: None,
                stop_tx,
                stopped: false,
            }),
        });
        let closed = {
            let mut st = self.state.lock();
            if st.closed {
                true
            } else {
                st.irc_clients.push(cl.clone());
                false
            }
        };
        if closed {
            cl.disconnect();
        }
        cl
    }

    /// Delivers an inbound IRC `PRIVMSG` to all active fake IRC clients.
    pub fn send_private_message(&self, msg: PrivateMessage) {
        let clients = self.state.lock().irc_clients.clone();
        for cl in clients {
            cl.deliver_private_message(msg.clone());
        }
    }

    fn record_join(&self, channels: &[String]) {
        let mut st = self.state.lock();
        for ch in channels {
            let clean = normalize_login(ch);
            if !clean.is_empty() {
                st.joined.push(clean);
            }
        }
    }
}

impl Drop for Server {
    fn drop(&mut self) {
        // Keep server alive as long as other clones exist (e.g. Router state or IRC factories).
    }
}

async fn handle_gql(State(state): State<Arc<Mutex<ServerState>>>, body: Bytes) -> Json<Value> {
    let v: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
    let query = v["query"].as_str().unwrap_or("");
    let login = normalize_login(v["variables"]["login"].as_str().unwrap_or(""));

    if query.contains("profileImageURL") {
        return Json(json!({
            "data": {
                "user": {
                    "id": "1001",
                    "login": login,
                    "displayName": login,
                    "profileImageURL": ""
                }
            }
        }));
    }

    let is_live = state.lock().live_channels.contains(&login);
    let stream = if is_live {
        json!({ "id": format!("live-{login}") })
    } else {
        Value::Null
    };
    Json(json!({
        "data": {
            "user": {
                "stream": stream
            }
        }
    }))
}

async fn handle_validate() -> Json<Value> {
    Json(json!({
        "client_id": "test-client-id",
        "login": "testuser",
        "user_id": "1001",
        "expires_in": 3600,
        "scopes": ["user:read:chat"]
    }))
}

async fn handle_token() -> Json<Value> {
    Json(json!({
        "access_token": "test-access-token",
        "refresh_token": "test-refresh-token",
        "expires_in": 3600,
        "token_type": "bearer",
        "scope": ["user:read:chat"]
    }))
}

async fn handle_device(State(state): State<Arc<Mutex<ServerState>>>) -> Json<Value> {
    let base = state.lock().base_url.clone();
    Json(json!({
        "device_code": "dev-1",
        "user_code": "ABCD-1234",
        "verification_uri": format!("{base}/activate"),
        "expires_in": 1800,
        "interval": 5
    }))
}

async fn handle_helix_streams(
    State(state): State<Arc<Mutex<ServerState>>>,
    Query(q): Query<HashMap<String, String>>,
) -> Json<Value> {
    let login = normalize_login(q.get("user_login").map(String::as_str).unwrap_or(""));
    let is_live = state.lock().live_channels.contains(&login);
    if is_live {
        Json(json!({
            "data": [{ "id": format!("stream-{login}"), "user_login": login, "type": "live" }]
        }))
    } else {
        Json(json!({ "data": [] }))
    }
}

async fn handle_helix_users(Query(q): Query<HashMap<String, String>>) -> Json<Value> {
    let mut login = normalize_login(q.get("login").map(String::as_str).unwrap_or(""));
    if login.is_empty() {
        login = "testuser".to_string();
    }
    Json(json!({
        "data": [{
            "id": "1001",
            "login": login,
            "display_name": login,
            "profile_image_url": ""
        }]
    }))
}

async fn handle_helix_eventsub_subs() -> impl IntoResponse {
    (
        StatusCode::ACCEPTED,
        Json(json!({"data":[{"id":"sub-1","status":"enabled"}]})),
    )
}

async fn handle_helix_default() -> Json<Value> {
    Json(json!({ "data": [] }))
}

async fn handle_eventsub_ws(
    State(state): State<Arc<Mutex<ServerState>>>,
    ws: WebSocketUpgrade,
) -> impl IntoResponse {
    let (closed, mut close_rx) = {
        let st = state.lock();
        (st.closed, st.close_tx.subscribe())
    };
    ws.on_upgrade(move |mut socket: WebSocket| async move {
        if closed {
            return;
        }
        let welcome = r#"{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"twitchtest-sess","keepalive_timeout_seconds":30}}}"#;
        if socket.send(Message::Text(welcome.into())).await.is_err() {
            return;
        }
        loop {
            tokio::select! {
                _ = close_rx.changed() => return,
                msg = socket.recv() => {
                    match msg {
                        Some(Ok(Message::Close(_))) | Some(Err(_)) | None => return,
                        _ => {}
                    }
                }
            }
        }
    })
}

fn normalize_login(ch: &str) -> String {
    ch.trim().trim_start_matches('#').to_ascii_lowercase()
}

struct FakeIrcState {
    on_connect: Option<OnIrcConnectFn>,
    on_priv_msg: Option<OnPrivateMessageFn>,
    on_clear_msg: Option<OnClearMessageFn>,
    on_clear_chat: Option<OnClearChatFn>,
    on_user_notice: Option<OnUserNoticeFn>,
    stop_tx: watch::Sender<bool>,
    stopped: bool,
}

struct FakeIrcClient {
    server: Server,
    state: Mutex<FakeIrcState>,
}

impl FakeIrcClient {
    fn deliver_private_message(&self, msg: PrivateMessage) {
        let cb = {
            let st = self.state.lock();
            if st.stopped {
                return;
            }
            st.on_priv_msg.clone()
        };
        if let Some(cb) = cb {
            cb(msg);
        }
    }
}

#[async_trait]
impl IrcClient for FakeIrcClient {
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
        self.server.record_join(channels);
    }

    async fn connect(&self) -> Result<(), TwitchError> {
        let (on_conn, mut rx) = {
            let st = self.state.lock();
            if st.stopped {
                return Err(TwitchError::ClientDisconnected);
            }
            (st.on_connect.clone(), st.stop_tx.subscribe())
        };
        if let Some(cb) = on_conn {
            cb();
        }
        let _ = rx.changed().await;
        Err(TwitchError::ClientDisconnected)
    }

    fn disconnect(&self) {
        let tx = {
            let mut st = self.state.lock();
            st.stopped = true;
            st.stop_tx.clone()
        };
        let _ = tx.send(true);
    }
}
