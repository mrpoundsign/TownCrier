//! Local mock Kick channel API, Public API v1, OAuth, and Pusher WebSocket test server.
//!
//! Ported from Go `pkg/platform/kick/kicktest/server.go`.

use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;

use axum::extract::ws::{Message, WebSocket, WebSocketUpgrade};
use axum::extract::{Path, Query, State};
use axum::response::{IntoResponse, Response};
use axum::routing::{any, get, post};
use axum::{Json, Router};
use futures_util::{SinkExt, StreamExt};
use parking_lot::Mutex;
use serde::Deserialize;
use serde_json::{json, Value};
use tokio::net::TcpListener;
use tokio::sync::{broadcast, watch};
use tokio::task::JoinHandle;

use crate::connector::{normalize_channel_info, Connector};
use crate::oauth::OAuthManager;

struct ServerState {
    live_channels: Mutex<HashSet<String>>,
    subscribed: Mutex<Vec<String>>,
    ws_tx: broadcast::Sender<String>,
    shutdown_rx: watch::Receiver<bool>,
}

/// Local `axum`-backed mock server for testing Kick connectors and OAuth managers
/// without dialing live Kick endpoints or Pusher WebSockets.
pub struct Server {
    url: String,
    ws_url: String,
    client: reqwest::Client,
    state: Arc<ServerState>,
    shutdown_tx: watch::Sender<bool>,
    task: Mutex<Option<JoinHandle<()>>>,
}

impl Server {
    /// Starts a new local Kick mock server on `127.0.0.1:0` with all channels initially offline.
    pub async fn start() -> Self {
        Self::start_with_router(None).await
    }

    /// Starts a new local Kick mock server with an optional custom `axum::Router` override.
    pub async fn start_with_router(override_router: Option<Router>) -> Self {
        let (ws_tx, _) = broadcast::channel(64);
        let (shutdown_tx, shutdown_rx) = watch::channel(false);

        let state = Arc::new(ServerState {
            live_channels: Mutex::new(HashSet::new()),
            subscribed: Mutex::new(Vec::new()),
            ws_tx,
            shutdown_rx,
        });

        let app = override_router.unwrap_or_else(|| {
            Router::new()
                .route("/api/v2/channels/{*rest}", get(handle_channel_v2))
                .route("/api/v1/channels/{*rest}", get(handle_channel_v2))
                .route("/public/v1/channels", get(handle_public_channels))
                .route("/public/v1/{*rest}", any(handle_public_default))
                .route("/oauth/token", post(handle_oauth_token))
                .route("/pusher", get(handle_pusher_ws))
                .with_state(Arc::clone(&state))
        });

        let listener = TcpListener::bind("127.0.0.1:0")
            .await
            .expect("bind kicktest server");
        let addr = listener.local_addr().expect("kicktest local_addr");
        let url = format!("http://{addr}");
        let ws_url = format!("ws://{addr}/pusher");

        let mut shutdown_rx_srv = state.shutdown_rx.clone();
        let task = tokio::spawn(async move {
            let _ = axum::serve(listener, app)
                .with_graceful_shutdown(async move {
                    while !*shutdown_rx_srv.borrow() {
                        if shutdown_rx_srv.changed().await.is_err() {
                            break;
                        }
                    }
                })
                .await;
        });

        let client = reqwest::Client::builder()
            .timeout(Duration::from_secs(10))
            .build()
            .expect("build kicktest http client");

        Self {
            url,
            ws_url,
            client,
            state,
            shutdown_tx,
            task: Mutex::new(Some(task)),
        }
    }

    /// Returns the HTTP base URL (e.g. `http://127.0.0.1:12345`).
    pub fn url(&self) -> &str {
        &self.url
    }

    /// Returns the Pusher WebSocket URL (e.g. `ws://127.0.0.1:12345/pusher`).
    pub fn ws_url(&self) -> &str {
        &self.ws_url
    }

    /// Returns the shared HTTP client configured for this mock server.
    pub fn http_client(&self) -> reqwest::Client {
        self.client.clone()
    }

    /// Wires a [`Connector`] to use this local mock server.
    pub fn bind(&self, conn: &Connector) {
        conn.set_endpoints(
            Some(&self.url),
            Some(&format!("{}/public/v1", self.url)),
            Some(&self.ws_url),
            Some(self.client.clone()),
        );
    }

    /// Wires an [`OAuthManager`] to use this local mock server.
    pub fn bind_oauth(&self, mgr: &OAuthManager) {
        mgr.set_endpoints(
            Some(&format!("{}/oauth/authorize", self.url)),
            Some(&format!("{}/oauth/token", self.url)),
            Some(&format!("{}/public/v1", self.url)),
        );
        mgr.set_http_client(self.client.clone());
    }

    /// Sets the live status returned by channel lookup endpoints for `slug`.
    pub fn set_live(&self, slug: &str, live: bool) {
        let (clean, _) = normalize_channel_info(slug);
        if clean.is_empty() {
            return;
        }
        let mut live_channels = self.state.live_channels.lock();
        if live {
            live_channels.insert(clean);
        } else {
            live_channels.remove(&clean);
        }
    }

    /// Reports whether `slug` is currently marked live on this mock server.
    pub fn is_live(&self, slug: &str) -> bool {
        let (clean, _) = normalize_channel_info(slug);
        self.state.live_channels.lock().contains(&clean)
    }

    /// Returns a snapshot of Pusher channels subscribed by clients.
    pub fn subscribed_channels(&self) -> Vec<String> {
        self.state.subscribed.lock().clone()
    }

    /// Sends a raw Pusher JSON frame to all connected WebSocket clients.
    pub fn send_raw_frame(&self, frame: impl Into<String>) {
        let _ = self.state.ws_tx.send(frame.into());
    }

    /// Delivers a Pusher `ChatMessageEvent` to all connected WebSocket clients.
    pub fn send_chat_message(&self, chatroom_id: i64, msg_id: &str, username: &str, content: &str) {
        let inner = json!({
            "id": msg_id,
            "content": content,
            "sender": {
                "id": 77,
                "username": username,
            }
        });
        let frame = json!({
            "event": r"App\Events\ChatMessageEvent",
            "data": inner.to_string(),
            "channel": format!("chatrooms.{chatroom_id}.v2"),
        });
        self.send_raw_frame(frame.to_string());
    }

    /// Closes all active Pusher WebSocket connections and shuts down the HTTP server.
    pub async fn close(&self) {
        let _ = self.shutdown_tx.send(true);
        let task = self.task.lock().take();
        if let Some(handle) = task {
            handle.abort();
            let _ = handle.await;
        }
    }
}

impl Drop for Server {
    fn drop(&mut self) {
        let _ = self.shutdown_tx.send(true);
        if let Some(handle) = self.task.get_mut().take() {
            handle.abort();
        }
    }
}

async fn handle_channel_v2(
    State(st): State<Arc<ServerState>>,
    Path(rest): Path<String>,
) -> Response {
    let trimmed = rest.trim_matches('/');
    let slug = trimmed.split('/').next().unwrap_or("");
    let (clean, _) = normalize_channel_info(slug);

    if trimmed.contains("/users/") {
        return Json(json!({ "following": false })).into_response();
    }

    let is_live = st.live_channels.lock().contains(&clean);
    let livestream = if is_live {
        json!({ "id": 1001, "is_live": true })
    } else {
        Value::Null
    };

    Json(json!({
        "id": 100500,
        "chatroom": { "id": 200500 },
        "livestream": livestream,
    }))
    .into_response()
}

#[derive(Deserialize)]
struct SlugQuery {
    slug: Option<String>,
}

async fn handle_public_channels(
    State(st): State<Arc<ServerState>>,
    Query(query): Query<SlugQuery>,
) -> Response {
    let raw_slug = query.slug.unwrap_or_default();
    let (mut clean, _) = normalize_channel_info(&raw_slug);
    if clean.is_empty() {
        clean = "testkick".to_string();
    }
    let is_live = st.live_channels.lock().contains(&clean);

    Json(json!({
        "data": [{
            "broadcaster_user_id": 100500,
            "slug": clean,
            "stream": { "is_live": is_live },
        }]
    }))
    .into_response()
}

async fn handle_public_default() -> Response {
    Json(json!({ "data": [] })).into_response()
}

async fn handle_oauth_token() -> Response {
    Json(json!({
        "access_token": "kick-test-access",
        "refresh_token": "kick-test-refresh",
        "expires_in": 3600,
        "token_type": "Bearer",
    }))
    .into_response()
}

async fn handle_pusher_ws(State(st): State<Arc<ServerState>>, ws: WebSocketUpgrade) -> Response {
    ws.on_upgrade(move |socket| run_pusher_socket(st, socket))
}

async fn run_pusher_socket(st: Arc<ServerState>, socket: WebSocket) {
    let (mut sink, mut stream) = socket.split();
    let mut rx = st.ws_tx.subscribe();
    let mut shutdown_rx = st.shutdown_rx.clone();

    loop {
        tokio::select! {
            _ = shutdown_rx.changed() => {
                if *shutdown_rx.borrow() {
                    let _ = sink.close().await;
                    break;
                }
            }
            frame = rx.recv() => {
                match frame {
                    Ok(msg) => {
                        if sink.send(Message::Text(msg.into())).await.is_err() {
                            break;
                        }
                    }
                    Err(broadcast::error::RecvError::Lagged(_)) => continue,
                    Err(broadcast::error::RecvError::Closed) => break,
                }
            }
            inbound = stream.next() => {
                match inbound {
                    Some(Ok(Message::Text(text))) => {
                        if let Ok(val) = serde_json::from_str::<Value>(&text) {
                            let event = val.get("event").and_then(Value::as_str).unwrap_or("");
                            if event == "pusher:subscribe" {
                                if let Some(ch) = val
                                    .get("data")
                                    .and_then(|d| d.get("channel"))
                                    .and_then(Value::as_str)
                                    .filter(|s| !s.is_empty())
                                {
                                    st.subscribed.lock().push(ch.to_string());
                                }
                            }
                        }
                    }
                    Some(Ok(Message::Close(_))) | None => break,
                    Some(Ok(_)) => continue,
                    Some(Err(_)) => break,
                }
            }
        }
    }
}
