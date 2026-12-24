//! Streamer.bot WebSocket compatibility server (v0.2+ / 1.0.x) for `@streamerbot/client`
//! widgets and external Streamer.bot integrations.
//!
//! Ported from Go `internal/compat/streamerbot/ws_server.go`.

use std::collections::{HashMap, HashSet};
use std::net::{IpAddr, SocketAddr};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use axum::extract::ws::{Message, WebSocket, WebSocketUpgrade};
use axum::extract::{FromRequestParts, Request, State};
use axum::http::{header, HeaderMap, HeaderValue, Method, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::routing::any;
use axum::Router;
use base64::engine::general_purpose::STANDARD;
use base64::Engine;
use chrono::{DateTime, SecondsFormat, Utc};
use futures_util::{SinkExt, StreamExt};
use parking_lot::{Mutex, RwLock};
use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};
use tc_chat::{EmoteSpan, Event, EventKind, ModerationAction, ModerationEvent};
use thiserror::Error;
use tokio::net::TcpListener;
use tokio::sync::{mpsc, watch};
use tracing::{debug, info, warn};
use uuid::Uuid;

const ACTIVE_VIEWER_TTL: Duration = Duration::from_secs(15 * 60);
const MAX_ACTIVE_VIEWER: usize = 500;
const MAX_SB_WS_PAYLOAD_BYTES: usize = 4 << 20; // 4 MiB

/// Errors produced by `WSServer` lifecycle methods.
#[derive(Debug, Error)]
pub enum WSServerError {
    #[error("streamer.bot WS server is closed")]
    Closed,
    #[error("listen {addr}: {source}")]
    Listen {
        addr: String,
        #[source]
        source: std::io::Error,
    },
}

/// Executable TownCrier Bot action exposed via Streamer.bot `GetActions`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct WSActionInfo {
    pub id: String,
    pub name: String,
    pub enabled: bool,
    pub group: String,
    pub subaction_count: i32,
    pub trigger_count: i32,
}

/// Persisted or temporary global variable for `GetGlobals`/`GetGlobal` responses.
#[derive(Debug, Clone, Default)]
pub struct WSGlobalVar {
    pub name: String,
    pub value: Value,
    pub last_write: Option<DateTime<Utc>>,
}

/// Per-user global variable entry for `GetUserGlobals` responses.
#[derive(Debug, Clone, Default)]
pub struct WSUserGlobalVar {
    pub platform: String,
    pub user_id: String,
    pub user_login: String,
    pub user_name: String,
    pub name: String,
    pub value: Value,
    pub last_write: Option<DateTime<Utc>>,
}

/// Connected broadcaster and bot identity for one streaming platform.
#[derive(Debug, Clone, Default)]
pub struct WSBroadcasterPlatform {
    pub user_id: String,
    pub user_login: String,
    pub user_name: String,
    pub bot_user_id: String,
    pub bot_user_login: String,
    pub bot_user_name: String,
    pub connected: bool,
}

/// Aggregated broadcaster state across platforms for `GetBroadcaster` responses.
#[derive(Debug, Clone, Default)]
pub struct WSBroadcasterInfo {
    pub platforms: HashMap<String, WSBroadcasterPlatform>,
    pub connected: Vec<String>,
    pub disconnected: Vec<String>,
}

/// Configured bot chat command for `GetCommands` responses.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct WSCommandInfo {
    pub id: String,
    pub name: String,
    pub enabled: bool,
    pub group: String,
    pub commands: Vec<String>,
    pub case_sensitive: bool,
    pub sources: i32,
}

/// Registered custom code/plugin trigger for `GetCodeTriggers` responses.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct WSCodeTriggerInfo {
    pub name: String,
    pub event_name: String,
    pub category: String,
}

/// Recently active chatter returned by `GetActiveViewers`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct WSActiveViewer {
    pub id: String,
    pub login: String,
    pub display: String,
    #[serde(rename = "type")]
    pub platform: String,
    pub role: i32,
    pub subscribed: bool,
    pub previous_active: DateTime<Utc>,
    pub last_active: DateTime<Utc>,
}

/// Optional extended backend interface for globals, broadcaster info, commands, and code triggers.
pub trait WSStateBackend: Send + Sync {
    fn list_globals(&self, persisted: bool) -> Vec<WSGlobalVar>;
    fn get_global(&self, name: &str, persisted: bool) -> Option<WSGlobalVar>;
    fn list_user_globals(&self, platform: &str, variable: &str) -> Vec<WSUserGlobalVar>;
    fn get_broadcaster(&self) -> WSBroadcasterInfo;
    fn list_commands(&self) -> Vec<WSCommandInfo>;
    fn list_code_triggers(&self) -> Vec<WSCodeTriggerInfo>;
    fn execute_code_trigger(
        &self,
        trigger_name: &str,
        args: HashMap<String, String>,
    ) -> Result<(), String>;
}

/// Bridges Streamer.bot WebSocket protocol requests to TownCrier's application session.
pub trait WSBackend: Send + Sync {
    fn app_version(&self) -> String;
    fn instance_id(&self) -> String;
    fn list_actions(&self) -> Vec<WSActionInfo>;
    fn do_action(
        &self,
        action_id: &str,
        action_name: &str,
        args: HashMap<String, String>,
    ) -> Result<(), String>;

    /// Optionally exposes `WSStateBackend` methods (mirrors Go interface assertion).
    fn as_state_backend(&self) -> Option<&dyn WSStateBackend> {
        None
    }
}

pub(crate) fn sb_supported_events() -> Value {
    json!({
        "Twitch": [
            "ChatMessage",
            "Announcement",
            "Follow",
            "Sub",
            "ReSub",
            "GiftSub",
            "GiftBomb",
            "Cheer",
            "Raid",
            "RewardRedemption",
            "ChatMessageDeleted",
            "ChatCleared",
            "UserBanned",
        ],
        "YouTube": [
            "Message",
            "MessageDeleted",
            "SuperChat",
            "SuperSticker",
            "NewSponsor",
            "MemberMileStone",
            "GiftMembershipReceived",
            "UserBanned",
        ],
        "Kick": [
            "ChatMessage",
            "ChatMessageDeleted",
            "ChatCleared",
            "Follow",
            "Subscription",
            "Resubscription",
            "GiftedSubscriptions",
            "RewardRedemption",
            "UserBanned",
        ],
        "General": ["Custom"],
        "Command": ["Triggered"],
        "Misc": ["GlobalVariableUpdated"],
        "Obs": [
            "Connected",
            "Disconnected",
            "SceneChanged",
            "InputMuteStateChanged",
            "StreamStateChanged",
            "RecordStateChanged",
        ],
        "Raw": ["Action", "ActionCompleted"],
    })
}

struct ClientHandle {
    dedicated: bool,
    tx: mpsc::UnboundedSender<Message>,
    shutdown_tx: watch::Sender<bool>,
    authenticated: AtomicBool,
    subs: RwLock<HashMap<String, HashSet<String>>>,
    salt: String,
    challenge: String,
    session_id: String,
}

impl ClientHandle {
    fn send_raw(&self, text: String) {
        let _ = self.tx.send(Message::Text(text.into()));
    }

    fn send_json(&self, v: &Value) {
        if let Ok(raw) = serde_json::to_string(v) {
            self.send_raw(raw);
        }
    }

    fn close(&self) {
        let _ = self.shutdown_tx.send(true);
    }

    fn subscribe(&self, events: HashMap<String, Vec<String>>) {
        let mut subs = self.subs.write();
        for (src, types) in events {
            let ls = src.trim().to_ascii_lowercase();
            if ls.is_empty() {
                continue;
            }
            let entry = subs.entry(ls).or_default();
            if types.is_empty() {
                entry.insert("*".to_string());
                continue;
            }
            for t in types {
                let lt = t.trim().to_ascii_lowercase();
                if !lt.is_empty() {
                    entry.insert(lt);
                }
            }
        }
    }

    fn unsubscribe(&self, events: HashMap<String, Vec<String>>) {
        let mut subs = self.subs.write();
        for (src, types) in events {
            let ls = src.trim().to_ascii_lowercase();
            if ls.is_empty() {
                continue;
            }
            if types.is_empty() {
                subs.remove(&ls);
                continue;
            }
            let remove_src = if let Some(set) = subs.get_mut(&ls) {
                for t in types {
                    set.remove(&t.trim().to_ascii_lowercase());
                }
                set.is_empty()
            } else {
                false
            };
            if remove_src {
                subs.remove(&ls);
            }
        }
    }

    fn is_subscribed(&self, source: &str, ev_type: &str) -> bool {
        let subs = self.subs.read();
        if subs.is_empty() {
            return false;
        }
        let ls = source.to_ascii_lowercase();
        let lt = ev_type.to_ascii_lowercase();
        if let Some(star) = subs.get("*") {
            if star.contains("*") || star.contains(&lt) {
                return true;
            }
        }
        if let Some(set) = subs.get(&ls) {
            if set.contains("*") || set.contains(&lt) {
                return true;
            }
        }
        false
    }

    fn snapshot_subs(&self) -> Value {
        let subs = self.subs.read();
        let mut out = Map::new();
        for (src, types) in subs.iter() {
            let list: Vec<Value> = types.iter().map(|t| Value::String(t.clone())).collect();
            out.insert(src.clone(), Value::Array(list));
        }
        Value::Object(out)
    }
}

struct ServerState {
    shared_enabled: bool,
    password: String,
    clients: HashMap<u64, Arc<ClientHandle>>,
    next_client_id: u64,
    dedicated_shutdown: Option<watch::Sender<bool>>,
    dedicated_task: Option<tokio::task::JoinHandle<()>>,
    dedicated_running: bool,
    dedicated_host: String,
    dedicated_port: u16,
    dedicated_err: String,
    closed: bool,
}

#[derive(Clone)]
struct ViewerEntry {
    viewer: WSActiveViewer,
    last_active_mono: Instant,
}

struct WSServerInner {
    backend: Arc<dyn WSBackend>,
    state: RwLock<ServerState>,
    viewers: Mutex<HashMap<String, ViewerEntry>>,
    debug: AtomicBool,
}

#[derive(Clone)]
struct EndpointCtx {
    server: WSServer,
    dedicated: bool,
}

/// Streamer.bot WebSocket compatibility server. Cheaply cloneable (`Arc`-backed).
#[derive(Clone)]
pub struct WSServer {
    inner: Arc<WSServerInner>,
}

impl WSServer {
    /// Creates a new Streamer.bot-compatible WebSocket server backed by `backend`.
    pub fn new(backend: Arc<dyn WSBackend>) -> Self {
        Self {
            inner: Arc::new(WSServerInner {
                backend,
                state: RwLock::new(ServerState {
                    shared_enabled: false,
                    password: String::new(),
                    clients: HashMap::new(),
                    next_client_id: 1,
                    dedicated_shutdown: None,
                    dedicated_task: None,
                    dedicated_running: false,
                    dedicated_host: String::new(),
                    dedicated_port: 0,
                    dedicated_err: String::new(),
                    closed: false,
                }),
                viewers: Mutex::new(HashMap::new()),
                debug: AtomicBool::new(false),
            }),
        }
    }

    /// Enables or disables accepting connections on the shared `/sb-ws` endpoint.
    pub fn set_shared_enabled(&self, enabled: bool) {
        let mut to_close = Vec::new();
        {
            let mut st = self.inner.state.write();
            st.shared_enabled = enabled;
            if !enabled {
                let ids: Vec<u64> = st
                    .clients
                    .iter()
                    .filter(|(_, c)| !c.dedicated)
                    .map(|(id, _)| *id)
                    .collect();
                for id in ids {
                    if let Some(c) = st.clients.remove(&id) {
                        to_close.push(c);
                    }
                }
            }
        }
        for c in to_close {
            c.close();
        }
    }

    /// Reports whether the shared `/sb-ws` endpoint is enabled.
    pub fn is_shared_enabled(&self) -> bool {
        self.inner.state.read().shared_enabled
    }

    /// Alias for [`WSServer::set_shared_enabled`].
    pub fn set_enabled(&self, enabled: bool) {
        self.set_shared_enabled(enabled);
    }

    /// Alias for [`WSServer::is_shared_enabled`].
    pub fn is_enabled(&self) -> bool {
        self.is_shared_enabled()
    }

    /// Reports whether either the shared `/sb-ws` endpoint or the dedicated listener is active.
    pub fn is_active(&self) -> bool {
        let st = self.inner.state.read();
        !st.closed && (st.shared_enabled || st.dedicated_running)
    }

    /// Configures the optional shared WebSocket authentication password.
    /// Leaving password empty disables Streamer.bot SHA-256 authentication on new connections.
    pub fn set_password(&self, password: impl Into<String>) {
        self.inner.state.write().password = password.into();
    }

    /// Reports whether authentication is currently required.
    pub fn has_password(&self) -> bool {
        !self.inner.state.read().password.is_empty()
    }

    /// Returns the number of currently connected Streamer.bot WS clients.
    pub fn client_count(&self) -> usize {
        self.inner.state.read().clients.len()
    }

    /// Enables or disables verbose `[SB-WS DEBUG]` request and broadcast logging.
    pub fn set_debug(&self, enabled: bool) {
        self.inner.debug.store(enabled, Ordering::Relaxed);
    }

    /// Reports whether verbose `[SB-WS DEBUG]` logging is currently enabled.
    pub fn is_debug(&self) -> bool {
        self.inner.debug.load(Ordering::Relaxed)
    }

    /// Returns an `axum::Router` suitable for mounting at `/sb-ws` (or standalone serving).
    pub fn router(&self) -> Router {
        self.endpoint_router(false)
    }

    fn dedicated_router(&self) -> Router {
        self.endpoint_router(true)
    }

    fn endpoint_router(&self, dedicated: bool) -> Router {
        let ctx = EndpointCtx {
            server: self.clone(),
            dedicated,
        };
        Router::new()
            .route("/", any(endpoint_handler))
            .fallback(any(endpoint_handler))
            .with_state(ctx)
    }

    /// Starts an optional standalone Streamer.bot WebSocket listener on `host:port`.
    pub async fn start_dedicated(&self, host: &str, port: u16) -> Result<(), WSServerError> {
        let clean_host = {
            let trimmed = host.trim();
            if trimmed.is_empty() {
                "127.0.0.1".to_string()
            } else {
                trimmed.to_string()
            }
        };

        {
            let st = self.inner.state.read();
            if st.closed {
                return Err(WSServerError::Closed);
            }
            if st.dedicated_running
                && st.dedicated_host.eq_ignore_ascii_case(&clean_host)
                && (port == 0 || st.dedicated_port == port)
            {
                return Ok(());
            }
        }

        if self.is_dedicated_running() {
            self.stop_dedicated().await;
        }

        let bind_addr = format_host_port(&clean_host, port);
        let listener = match TcpListener::bind(&bind_addr).await {
            Ok(ln) => ln,
            Err(source) => {
                self.inner.state.write().dedicated_err = source.to_string();
                return Err(WSServerError::Listen {
                    addr: bind_addr,
                    source,
                });
            }
        };
        let actual_port = listener.local_addr().map(|a| a.port()).unwrap_or(port);
        let (shutdown_tx, mut shutdown_rx) = watch::channel(false);
        let app = self.dedicated_router();
        let addr_display = format_ws_url(&clean_host, actual_port, "/");

        let task = tokio::spawn(async move {
            let serve = axum::serve(listener, app).with_graceful_shutdown(async move {
                while !*shutdown_rx.borrow() {
                    if shutdown_rx.changed().await.is_err() {
                        break;
                    }
                }
            });
            if let Err(err) = serve.await {
                warn!("[SB-WS] Dedicated listener stopped on {bind_addr}: {err}");
            }
        });

        {
            let mut st = self.inner.state.write();
            if st.closed {
                let _ = shutdown_tx.send(true);
                task.abort();
                return Err(WSServerError::Closed);
            }
            st.dedicated_shutdown = Some(shutdown_tx);
            st.dedicated_task = Some(task);
            st.dedicated_running = true;
            st.dedicated_host = clean_host;
            st.dedicated_port = actual_port;
            st.dedicated_err.clear();
        }
        info!("[SB-WS] Dedicated Streamer.bot compatibility server listening on {addr_display}");
        Ok(())
    }

    /// Stops the optional standalone Streamer.bot WebSocket listener without disabling `/sb-ws`.
    pub async fn stop_dedicated(&self) {
        let (shutdown_tx, task, to_close) = {
            let mut st = self.inner.state.write();
            let shutdown_tx = st.dedicated_shutdown.take();
            let task = st.dedicated_task.take();
            st.dedicated_running = false;
            st.dedicated_port = 0;
            let ids: Vec<u64> = st
                .clients
                .iter()
                .filter(|(_, c)| c.dedicated)
                .map(|(id, _)| *id)
                .collect();
            let mut to_close = Vec::with_capacity(ids.len());
            for id in ids {
                if let Some(c) = st.clients.remove(&id) {
                    to_close.push(c);
                }
            }
            (shutdown_tx, task, to_close)
        };

        for c in to_close {
            c.close();
        }
        if let Some(tx) = shutdown_tx {
            let _ = tx.send(true);
        }
        if let Some(handle) = task {
            let _ = tokio::time::timeout(Duration::from_secs(2), handle).await;
        }
    }

    /// Reports whether the dedicated standalone listener is active.
    pub fn is_dedicated_running(&self) -> bool {
        self.inner.state.read().dedicated_running
    }

    /// Returns the active `ws://host:port/` address of the dedicated listener, or empty if stopped.
    pub fn dedicated_addr(&self) -> String {
        let st = self.inner.state.read();
        if !st.dedicated_running {
            return String::new();
        }
        format_ws_url(&st.dedicated_host, st.dedicated_port, "/")
    }

    /// Returns the configured dedicated host.
    pub fn dedicated_host(&self) -> String {
        self.inner.state.read().dedicated_host.clone()
    }

    /// Returns the active dedicated port (0 if stopped).
    pub fn dedicated_port(&self) -> u16 {
        self.inner.state.read().dedicated_port
    }

    /// Returns the last dedicated listener startup error, if any.
    pub fn dedicated_error(&self) -> String {
        self.inner.state.read().dedicated_err.clone()
    }

    /// Shuts down the dedicated listener and closes all connected clients.
    pub async fn close(&self) {
        let clients: Vec<Arc<ClientHandle>> = {
            let mut st = self.inner.state.write();
            st.closed = true;
            st.shared_enabled = false;
            st.clients.drain().map(|(_, c)| c).collect()
        };
        for c in clients {
            c.close();
        }
        self.stop_dedicated().await;
    }

    fn is_endpoint_open(&self, dedicated: bool) -> bool {
        let st = self.inner.state.read();
        if st.closed {
            return false;
        }
        if dedicated {
            st.dedicated_running
        } else {
            st.shared_enabled
        }
    }

    fn build_info_payload(&self) -> Value {
        let ver_raw = self.inner.backend.app_version();
        let ver = if ver_raw.trim().is_empty() {
            "0.0.0"
        } else {
            ver_raw.trim()
        };
        let id_raw = self.inner.backend.instance_id();
        let inst_id = if id_raw.trim().is_empty() {
            "towncrier"
        } else {
            id_raw.trim()
        };
        json!({
            "instanceId": inst_id,
            "name": "TownCrier",
            "os": std::env::consts::OS,
            "osVersion": std::env::consts::ARCH,
            "version": ver,
            "source": "websocketServer",
            "mode": "normal",
        })
    }

    async fn handle_socket(&self, socket: WebSocket, dedicated: bool) {
        if !self.is_endpoint_open(dedicated) {
            return;
        }

        let has_auth = !self.inner.state.read().password.is_empty();
        let (tx, mut rx) = mpsc::unbounded_channel::<Message>();
        let (shutdown_tx, mut shutdown_rx) = watch::channel(false);

        let client = Arc::new(ClientHandle {
            dedicated,
            tx,
            shutdown_tx,
            authenticated: AtomicBool::new(!has_auth),
            subs: RwLock::new(HashMap::new()),
            salt: if has_auth {
                random_base64_token(24)
            } else {
                String::new()
            },
            challenge: if has_auth {
                random_base64_token(24)
            } else {
                String::new()
            },
            session_id: random_hex_token(12),
        });

        let (client_id, client_total) = {
            let mut st = self.inner.state.write();
            let open = !st.closed
                && ((dedicated && st.dedicated_running) || (!dedicated && st.shared_enabled));
            if !open {
                return;
            }
            let id = st.next_client_id;
            st.next_client_id += 1;
            st.clients.insert(id, client.clone());
            (id, st.clients.len())
        };
        info!(
            "[SB-WS] Client connected (session={}, dedicated={}, authRequired={}, clients={})",
            client.session_id, dedicated, has_auth, client_total
        );

        let mut hello = json!({
            "timestamp": Utc::now().to_rfc3339_opts(SecondsFormat::Nanos, true),
            "session": client.session_id,
            "request": "Hello",
            "info": self.build_info_payload(),
        });
        if has_auth {
            hello["authentication"] = json!({
                "salt": client.salt,
                "challenge": client.challenge,
            });
        }
        client.send_json(&hello);

        let (mut ws_sink, mut ws_stream) = socket.split();
        let writer_task = tokio::spawn(async move {
            while let Some(msg) = rx.recv().await {
                if ws_sink.send(msg).await.is_err() {
                    break;
                }
            }
            let _ = ws_sink.close().await;
        });

        loop {
            tokio::select! {
                _ = shutdown_rx.changed() => {
                    if *shutdown_rx.borrow() {
                        break;
                    }
                }
                next_msg = ws_stream.next() => {
                    let Some(Ok(msg)) = next_msg else {
                        break;
                    };
                    if !self.is_endpoint_open(dedicated) {
                        break;
                    }
                    let raw = match msg {
                        Message::Text(t) => t.to_string(),
                        Message::Binary(b) => match String::from_utf8(b.to_vec()) {
                            Ok(s) => s,
                            Err(_) => {
                                client.send_json(&json!({
                                    "status": "error",
                                    "error": "invalid JSON request",
                                }));
                                continue;
                            }
                        },
                        Message::Close(_) => break,
                        Message::Ping(_) | Message::Pong(_) => continue,
                    };
                    let req: Map<String, Value> = match serde_json::from_str(&raw) {
                        Ok(Value::Object(m)) => m,
                        _ => {
                            client.send_json(&json!({
                                "status": "error",
                                "error": "invalid JSON request",
                            }));
                            continue;
                        }
                    };
                    if self.handle_request(&client, &req) {
                        // Brief yield so the error frame is flushed before writer drops.
                        tokio::time::sleep(Duration::from_millis(20)).await;
                        break;
                    }
                }
            }
        }

        drop(client.tx.clone());
        {
            let mut st = self.inner.state.write();
            st.clients.remove(&client_id);
            info!(
                "[SB-WS] Client disconnected (session={}, dedicated={}, clients={})",
                client.session_id,
                dedicated,
                st.clients.len()
            );
        }
        drop(client);
        let _ = tokio::time::timeout(Duration::from_secs(1), writer_task).await;
    }

    fn handle_request(&self, c: &ClientHandle, req: &Map<String, Value>) -> bool {
        let req_type = req.get("request").and_then(Value::as_str).unwrap_or("");
        let req_id = req.get("id").and_then(Value::as_str).unwrap_or("");

        if self.inner.debug.load(Ordering::Relaxed) {
            log_debug_request(&c.session_id, req_type, req_id, req);
        }

        if req_type.eq_ignore_ascii_case("Authenticate") {
            let provided = req
                .get("authentication")
                .and_then(Value::as_str)
                .unwrap_or("");
            let pw = self.inner.state.read().password.clone();
            if pw.is_empty() || verify_sb_auth(&pw, &c.salt, &c.challenge, provided) {
                c.authenticated.store(true, Ordering::Relaxed);
                c.send_json(&json!({"id": req_id, "status": "ok"}));
                return false;
            }
            c.send_json(&json!({
                "id": req_id,
                "status": "error",
                "error": "authentication failed",
            }));
            return true;
        }

        if !c.authenticated.load(Ordering::Relaxed) {
            c.send_json(&json!({
                "id": req_id,
                "status": "error",
                "error": "authentication required",
            }));
            return false;
        }

        match req_type {
            "GetInfo" => {
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "info": self.build_info_payload(),
                }));
            }
            "GetEvents" => {
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "events": sb_supported_events(),
                }));
            }
            "GetActions" => {
                let actions = self.inner.backend.list_actions();
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "count": actions.len(),
                    "actions": actions,
                }));
            }
            "DoAction" => {
                let (act_id, act_name) = match req.get("action") {
                    Some(Value::Object(m)) => (
                        m.get("id").and_then(Value::as_str).unwrap_or("").trim(),
                        m.get("name").and_then(Value::as_str).unwrap_or("").trim(),
                    ),
                    Some(Value::String(s)) => ("", s.trim()),
                    _ => ("", ""),
                };
                let args = stringify_args_map(req.get("args"));
                match self.inner.backend.do_action(act_id, act_name, args) {
                    Ok(()) => c.send_json(&json!({"id": req_id, "status": "ok"})),
                    Err(e) => c.send_json(&json!({"id": req_id, "status": "error", "error": e})),
                }
            }
            "Subscribe" => {
                c.subscribe(parse_subscription_events(req.get("events")));
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "events": c.snapshot_subs(),
                }));
            }
            "UnSubscribe" => {
                c.unsubscribe(parse_subscription_events(req.get("events")));
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "events": c.snapshot_subs(),
                }));
            }
            "GetGlobals" => {
                let persisted = req
                    .get("persisted")
                    .and_then(Value::as_bool)
                    .unwrap_or(true);
                let vars = self
                    .inner
                    .backend
                    .as_state_backend()
                    .map(|sb| sb.list_globals(persisted))
                    .unwrap_or_default();
                let mut var_map = Map::new();
                for v in vars {
                    let lw = format_opt_time(v.last_write);
                    var_map.insert(
                        v.name.clone(),
                        json!({
                            "name": v.name,
                            "value": v.value,
                            "lastWrite": lw,
                        }),
                    );
                }
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "count": var_map.len(),
                    "variables": var_map,
                }));
            }
            "GetGlobal" => {
                let var_name = req
                    .get("variable")
                    .and_then(Value::as_str)
                    .filter(|s| !s.trim().is_empty())
                    .or_else(|| req.get("name").and_then(Value::as_str))
                    .unwrap_or("")
                    .trim();
                let persisted = req
                    .get("persisted")
                    .and_then(Value::as_bool)
                    .unwrap_or(true);
                let found = if !var_name.is_empty() {
                    self.inner
                        .backend
                        .as_state_backend()
                        .and_then(|sb| sb.get_global(var_name, persisted))
                } else {
                    None
                };
                match found {
                    Some(v) => {
                        let lw = format_opt_time(v.last_write);
                        c.send_json(&json!({
                            "id": req_id,
                            "status": "ok",
                            "variable": v.name,
                            "value": v.value,
                            "variables": {
                                v.name.clone(): {
                                    "name": v.name,
                                    "value": v.value,
                                    "lastWrite": lw,
                                }
                            }
                        }));
                    }
                    None => c.send_json(&json!({
                        "id": req_id,
                        "status": "error",
                        "error": "variable not found",
                    })),
                }
            }
            "GetUserGlobals"
            | "TwitchGetUserGlobals"
            | "YouTubeGetUserGlobals"
            | "KickGetUserGlobals" => {
                let mut plat = match req_type {
                    "TwitchGetUserGlobals" => "twitch".to_string(),
                    "YouTubeGetUserGlobals" => "youtube".to_string(),
                    "KickGetUserGlobals" => "kick".to_string(),
                    _ => String::new(),
                };
                if let Some(ov) = req.get("platform").and_then(Value::as_str) {
                    let clean = ov.trim().to_ascii_lowercase();
                    if !clean.is_empty() {
                        plat = clean;
                    }
                }
                let var_name = req
                    .get("variable")
                    .and_then(Value::as_str)
                    .filter(|s| !s.trim().is_empty())
                    .or_else(|| req.get("name").and_then(Value::as_str))
                    .unwrap_or("")
                    .trim();
                let items = self
                    .inner
                    .backend
                    .as_state_backend()
                    .map(|sb| sb.list_user_globals(&plat, var_name))
                    .unwrap_or_default();
                let out: Vec<Value> = items
                    .into_iter()
                    .map(|u| {
                        json!({
                            "id": u.user_id,
                            "login": u.user_login,
                            "name": u.user_name,
                            "type": u.platform,
                            "variableName": u.name,
                            "value": u.value,
                            "lastWrite": format_opt_time(u.last_write),
                        })
                    })
                    .collect();
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "count": out.len(),
                    "variables": out,
                }));
            }
            "GetBroadcaster" => {
                let info = self
                    .inner
                    .backend
                    .as_state_backend()
                    .map(WSStateBackend::get_broadcaster)
                    .unwrap_or_default();
                let mut platforms_out = Map::new();
                if let Some(tw) = info.platforms.get("twitch") {
                    platforms_out.insert(
                        "twitch".to_string(),
                        json!({
                            "broadcastUser": tw.user_name,
                            "broadcastUserName": tw.user_login,
                            "broadcastUserId": tw.user_id,
                            "botUser": tw.bot_user_name,
                            "botUserName": tw.bot_user_login,
                            "botUserId": tw.bot_user_id,
                        }),
                    );
                }
                if let Some(yt) = info.platforms.get("youtube") {
                    platforms_out.insert(
                        "youtube".to_string(),
                        json!({
                            "broadcastUserName": yt.user_name,
                            "broadcastUserId": yt.user_id,
                        }),
                    );
                }
                if let Some(kk) = info.platforms.get("kick") {
                    platforms_out.insert(
                        "kick".to_string(),
                        json!({
                            "broadcasterLogin": kk.user_login,
                            "broadcasterUserName": kk.user_name,
                            "broadcasterUserId": kk.user_id,
                        }),
                    );
                }
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "platforms": platforms_out,
                    "connected": info.connected,
                    "disconnected": info.disconnected,
                }));
            }
            "GetCommands" => {
                let cmds = self
                    .inner
                    .backend
                    .as_state_backend()
                    .map(WSStateBackend::list_commands)
                    .unwrap_or_default();
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "count": cmds.len(),
                    "commands": cmds,
                }));
            }
            "GetCodeTriggers" => {
                let trigs = self
                    .inner
                    .backend
                    .as_state_backend()
                    .map(WSStateBackend::list_code_triggers)
                    .unwrap_or_default();
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "count": trigs.len(),
                    "triggers": trigs,
                }));
            }
            "ExecuteCodeTrigger" => {
                let trig_name = req
                    .get("triggerName")
                    .and_then(Value::as_str)
                    .filter(|s| !s.trim().is_empty())
                    .or_else(|| {
                        req.get("eventName")
                            .and_then(Value::as_str)
                            .filter(|s| !s.trim().is_empty())
                    })
                    .or_else(|| req.get("trigger").and_then(Value::as_str))
                    .unwrap_or("")
                    .trim();
                let Some(sb) = self.inner.backend.as_state_backend() else {
                    c.send_json(&json!({
                        "id": req_id,
                        "status": "error",
                        "error": "TownCrier code trigger backend unavailable",
                    }));
                    return false;
                };
                match sb.execute_code_trigger(trig_name, stringify_args_map(req.get("args"))) {
                    Ok(()) => c.send_json(&json!({"id": req_id, "status": "ok"})),
                    Err(e) => c.send_json(&json!({"id": req_id, "status": "error", "error": e})),
                }
            }
            "GetActiveViewers" => {
                let viewers = self.snapshot_active_viewers();
                c.send_json(&json!({
                    "id": req_id,
                    "status": "ok",
                    "count": viewers.len(),
                    "viewers": viewers,
                }));
            }
            _ => {
                c.send_json(&json!({
                    "id": req_id,
                    "status": "error",
                    "error": format!("unsupported Streamer.bot request {req_type:?}"),
                }));
            }
        }
        false
    }

    /// Translates a `tc_chat::Event` into Streamer.bot JSON format and broadcasts it to
    /// all authenticated clients subscribed to that source/type.
    pub fn broadcast_chat_event(&self, ev: &Event) {
        self.record_active_viewer(ev);
        if !self.is_active() {
            return;
        }
        let Some((source, ev_type, data)) = map_chat_event_to_sb(ev) else {
            return;
        };
        self.broadcast_event(&source, &ev_type, Value::Object(data));
    }

    fn record_active_viewer(&self, ev: &Event) {
        if ev.user_id.is_empty() && ev.user_name.is_empty() {
            return;
        }
        let plat = {
            let p = ev.platform.trim().to_ascii_lowercase();
            if p.is_empty() {
                "twitch".to_string()
            } else {
                p
            }
        };
        let ident = if !ev.user_id.trim().is_empty() {
            ev.user_id.trim()
        } else {
            ev.user_name.trim()
        };
        let key = format!("{plat}:{}", ident.to_ascii_lowercase());
        let now_mono = Instant::now();
        let now_utc = Utc::now();
        let disp = if !ev.display_name.trim().is_empty() {
            ev.display_name.trim().to_string()
        } else {
            ev.user_name.clone()
        };

        let mut viewers = self.inner.viewers.lock();
        viewers.retain(|_, entry| {
            now_mono.duration_since(entry.last_active_mono) <= ACTIVE_VIEWER_TTL
        });
        let prev = if let Some(existing) = viewers.get(&key) {
            existing.viewer.last_active
        } else {
            if viewers.len() >= MAX_ACTIVE_VIEWER {
                if let Some(oldest_key) = viewers
                    .iter()
                    .min_by_key(|(_, e)| e.last_active_mono)
                    .map(|(k, _)| k.clone())
                {
                    viewers.remove(&oldest_key);
                }
            }
            now_utc
        };
        viewers.insert(
            key,
            ViewerEntry {
                viewer: WSActiveViewer {
                    id: ev.user_id.clone(),
                    login: ev.user_name.clone(),
                    display: disp,
                    platform: plat,
                    role: sb_role_rank(&ev.roles),
                    subscribed: has_any_role(&ev.roles, &["subscriber", "sub"]),
                    previous_active: prev,
                    last_active: now_utc,
                },
                last_active_mono: now_mono,
            },
        );
    }

    fn snapshot_active_viewers(&self) -> Vec<WSActiveViewer> {
        let now_mono = Instant::now();
        let mut viewers = self.inner.viewers.lock();
        viewers.retain(|_, entry| {
            now_mono.duration_since(entry.last_active_mono) <= ACTIVE_VIEWER_TTL
        });
        let mut out: Vec<WSActiveViewer> = viewers.values().map(|e| e.viewer.clone()).collect();
        out.sort_by_key(|a| std::cmp::Reverse(a.last_active));
        out
    }

    /// Emits Twitch/YouTube/Kick moderation events to subscribed Streamer.bot WS clients.
    pub fn broadcast_moderation_event(&self, ev: &ModerationEvent) {
        if !self.is_active() {
            return;
        }
        let plat = ev.platform.trim().to_ascii_lowercase();
        let source = match plat.as_str() {
            "twitch" => "Twitch",
            "youtube" => "YouTube",
            "kick" => "Kick",
            _ => return,
        };
        let ev_type = match ev.action {
            ModerationAction::DeleteMessage => {
                if source == "YouTube" {
                    "MessageDeleted"
                } else {
                    "ChatMessageDeleted"
                }
            }
            ModerationAction::BanUser => "UserBanned",
            ModerationAction::ClearChat => {
                if source == "YouTube" {
                    return;
                }
                "ChatCleared"
            }
        };
        self.broadcast_event(
            source,
            ev_type,
            json!({
                "platform": plat,
                "channel": ev.channel,
                "action": ev.action.as_str(),
                "messageId": ev.target_message_id,
                "userId": ev.target_user_id,
            }),
        );
    }

    /// Emits `Command.Triggered` when a bot chat command fires.
    #[allow(clippy::too_many_arguments)]
    pub fn broadcast_command_triggered(
        &self,
        cmd_id: &str,
        cmd_name: &str,
        trigger: &str,
        platform: &str,
        user_id: &str,
        user_name: &str,
        display_name: &str,
        raw_input: &str,
    ) {
        if !self.is_active() {
            return;
        }
        let disp = if display_name.is_empty() {
            user_name
        } else {
            display_name
        };
        self.broadcast_event(
            "Command",
            "Triggered",
            json!({
                "commandId": cmd_id,
                "commandName": cmd_name,
                "command": trigger,
                "source": platform,
                "userId": user_id,
                "userName": user_name,
                "displayName": disp,
                "rawInput": raw_input,
            }),
        );
    }

    /// Emits `Misc.GlobalVariableUpdated` when a global variable changes.
    pub fn broadcast_global_variable_updated(
        &self,
        name: &str,
        old_val: Value,
        new_val: Value,
        persisted: bool,
    ) {
        if !self.is_active() || name.trim().is_empty() {
            return;
        }
        self.broadcast_event(
            "Misc",
            "GlobalVariableUpdated",
            json!({
                "name": name,
                "oldValue": old_val,
                "newValue": new_val,
                "persisted": persisted,
            }),
        );
    }

    /// Forwards an OBS WebSocket event to subscribed `Obs.*` clients.
    pub fn broadcast_obs_event(&self, event_type: &str, data: Option<&Map<String, Value>>) {
        if !self.is_active() {
            return;
        }
        let sb_type = match event_type {
            "CurrentProgramSceneChanged" => "SceneChanged",
            "InputMuteStateChanged" => "InputMuteStateChanged",
            "StreamStateChanged" => "StreamStateChanged",
            "RecordStateChanged" => "RecordStateChanged",
            _ => return,
        };
        let mut payload = data.cloned().unwrap_or_default();
        if sb_type == "SceneChanged" {
            if let Some(sc) = payload
                .get("sceneName")
                .and_then(Value::as_str)
                .map(str::to_string)
            {
                payload.insert("scene".to_string(), Value::String(sc));
            }
        }
        self.broadcast_event("Obs", sb_type, Value::Object(payload));
    }

    /// Emits `Obs.Connected` or `Obs.Disconnected` on OBS connection transitions.
    pub fn broadcast_obs_connection_state(&self, connected: bool, address: &str) {
        if !self.is_active() {
            return;
        }
        let ev_type = if connected {
            "Connected"
        } else {
            "Disconnected"
        };
        self.broadcast_event(
            "Obs",
            ev_type,
            json!({
                "connected": connected,
                "address": address,
            }),
        );
    }

    /// Emits `Raw.Action` (start) or `Raw.ActionCompleted` (finish) when an action runs.
    pub fn broadcast_action_lifecycle(&self, action_id: &str, action_name: &str, completed: bool) {
        if !self.is_active() {
            return;
        }
        let ev_type = if completed {
            "ActionCompleted"
        } else {
            "Action"
        };
        self.broadcast_event(
            "Raw",
            ev_type,
            json!({
                "id": action_id,
                "name": action_name,
            }),
        );
    }

    /// Emits a Streamer.bot `General.Custom` event to subscribed clients.
    pub fn broadcast_custom_event(&self, event_name: &str, json_payload: &str) {
        if !self.is_active() {
            return;
        }
        let mut payload = Map::new();
        payload.insert(
            "eventName".to_string(),
            Value::String(event_name.trim().to_string()),
        );
        let trimmed = json_payload.trim();
        if !trimmed.is_empty() {
            match serde_json::from_str::<Value>(trimmed) {
                Ok(parsed) => {
                    if let Value::Object(ref m) = parsed {
                        for (k, v) in m {
                            payload.entry(k.clone()).or_insert_with(|| v.clone());
                        }
                    }
                    payload.insert("data".to_string(), parsed);
                }
                Err(_) => {
                    payload.insert("data".to_string(), Value::String(trimmed.to_string()));
                }
            }
        }
        self.broadcast_event("General", "Custom", Value::Object(payload));
    }

    /// Emits sample `Twitch.ChatMessage` and `General.Custom` events to connected clients.
    pub fn broadcast_test_event(&self) -> usize {
        if !self.is_active() {
            return 0;
        }
        let now = Utc::now();
        let sample = Event {
            id: format!("sb-test-{}", now.timestamp_millis()),
            platform: "twitch".to_string(),
            channel: "towncrier".to_string(),
            kind: EventKind::Message,
            timestamp: now,
            user_id: "test-user-1".to_string(),
            user_name: "tester".to_string(),
            display_name: "Tester".to_string(),
            user_color: "#38BDF8".to_string(),
            roles: vec!["subscriber".to_string()],
            text: "Hello from TownCrier Streamer.bot WS compatibility test!".to_string(),
            ..Default::default()
        };
        self.broadcast_chat_event(&sample);
        self.broadcast_custom_event(
            "towncrier_test",
            r#"{"message":"Hello from TownCrier","source":"sb_compat_test"}"#,
        );
        self.client_count()
    }

    fn broadcast_event(&self, source: &str, ev_type: &str, data: Value) {
        let (targets, total_clients) = {
            let st = self.inner.state.read();
            if st.closed || (!st.shared_enabled && !st.dedicated_running) || st.clients.is_empty() {
                return;
            }
            let total = st.clients.len();
            let targets: Vec<Arc<ClientHandle>> = st
                .clients
                .values()
                .filter(|c| {
                    c.authenticated.load(Ordering::Relaxed) && c.is_subscribed(source, ev_type)
                })
                .cloned()
                .collect();
            (targets, total)
        };

        if targets.is_empty() {
            if self.inner.debug.load(Ordering::Relaxed) {
                debug!(
                    "[SB-WS DEBUG] -> {source}.{ev_type} targets=0/{total_clients} (no subscribed authenticated clients)"
                );
            }
            return;
        }

        let envelope = json!({
            "timeStamp": Utc::now().to_rfc3339_opts(SecondsFormat::Nanos, true),
            "event": {
                "source": source,
                "type": ev_type,
            },
            "data": data,
        });
        let Ok(raw) = serde_json::to_string(&envelope) else {
            return;
        };
        if self.inner.debug.load(Ordering::Relaxed) {
            let preview: String = if raw.len() > 600 {
                format!("{}...", raw.chars().take(600).collect::<String>())
            } else {
                raw.clone()
            };
            debug!(
                "[SB-WS DEBUG] -> {source}.{ev_type} targets={}/{} payload={preview}",
                targets.len(),
                total_clients
            );
        }
        for c in targets {
            c.send_raw(raw.clone());
        }
    }
}

async fn endpoint_handler(
    State(ctx): State<EndpointCtx>,
    method: Method,
    headers: HeaderMap,
    req: Request,
) -> Response {
    let (has_pass, host, allowed) = {
        let st = ctx.server.inner.state.read();
        let host = if ctx.dedicated {
            st.dedicated_host.clone()
        } else {
            String::new()
        };
        let allowed = !st.closed
            && if ctx.dedicated {
                st.dedicated_running
            } else {
                st.shared_enabled
            };
        (!st.password.is_empty(), host, allowed)
    };

    let mut cors_headers = HeaderMap::new();
    if has_pass {
        cors_headers.insert(
            header::ACCESS_CONTROL_ALLOW_ORIGIN,
            HeaderValue::from_static("*"),
        );
    } else if let Some(origin) = headers
        .get(header::ORIGIN)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        if !tc_netguard::is_allowed_local_origin(origin, &host) {
            return (
                StatusCode::FORBIDDEN,
                [(header::CONTENT_TYPE, "application/json; charset=utf-8")],
                r#"{"status":"error","error":"cross-origin request blocked: configure a Streamer.bot WS password for cross-origin access"}"#,
            )
                .into_response();
        }
        if let Ok(hv) = HeaderValue::from_str(origin) {
            cors_headers.insert(header::ACCESS_CONTROL_ALLOW_ORIGIN, hv);
            cors_headers.append(header::VARY, HeaderValue::from_static("Origin"));
        }
    }
    cors_headers.insert(
        header::ACCESS_CONTROL_ALLOW_METHODS,
        HeaderValue::from_static("GET, POST, OPTIONS"),
    );
    cors_headers.insert(
        header::ACCESS_CONTROL_ALLOW_HEADERS,
        HeaderValue::from_static("Content-Type, Authorization"),
    );

    if method == Method::OPTIONS {
        return (StatusCode::NO_CONTENT, cors_headers).into_response();
    }

    if !allowed {
        return (
            StatusCode::FORBIDDEN,
            cors_headers,
            [(header::CONTENT_TYPE, "application/json; charset=utf-8")],
            r#"{"status":"error","error":"Streamer.bot WebSocket compatibility endpoint is disabled in TownCrier settings"}"#,
        )
            .into_response();
    }

    let (mut parts, _) = req.into_parts();
    let Ok(ws) = WebSocketUpgrade::from_request_parts(&mut parts, &()).await else {
        return (
            StatusCode::BAD_REQUEST,
            cors_headers,
            "WebSocket upgrade required",
        )
            .into_response();
    };

    let server = ctx.server;
    let dedicated = ctx.dedicated;
    let resp = ws
        .max_frame_size(MAX_SB_WS_PAYLOAD_BYTES)
        .max_message_size(MAX_SB_WS_PAYLOAD_BYTES)
        .on_upgrade(move |socket| async move {
            server.handle_socket(socket, dedicated).await;
        });
    (cors_headers, resp).into_response()
}

fn format_opt_time(t: Option<DateTime<Utc>>) -> String {
    t.map(|dt| dt.to_rfc3339_opts(SecondsFormat::Nanos, true))
        .unwrap_or_default()
}

fn log_debug_request(session_id: &str, req_type: &str, req_id: &str, req: &Map<String, Value>) {
    let detail = match req_type {
        "Subscribe" | "UnSubscribe" => req
            .get("events")
            .and_then(|v| serde_json::to_string(v).ok())
            .map(|s| format!(" events={s}"))
            .unwrap_or_default(),
        "DoAction" => {
            let (act_id, act_name) = match req.get("action") {
                Some(Value::Object(m)) => (
                    m.get("id").and_then(Value::as_str).unwrap_or(""),
                    m.get("name").and_then(Value::as_str).unwrap_or(""),
                ),
                Some(Value::String(s)) => ("", s.as_str()),
                _ => ("", ""),
            };
            format!(" actionId={act_id:?} actionName={act_name:?}")
        }
        "GetGlobal" => {
            let var_name = req
                .get("variable")
                .and_then(Value::as_str)
                .filter(|s| !s.is_empty())
                .or_else(|| req.get("name").and_then(Value::as_str))
                .unwrap_or("");
            format!(" variable={var_name:?}")
        }
        "ExecuteCodeTrigger" => {
            let trig_name = req.get("triggerName").and_then(Value::as_str).unwrap_or("");
            format!(" triggerName={trig_name:?}")
        }
        "Authenticate" => " (credentials redacted)".to_string(),
        _ => String::new(),
    };
    debug!("[SB-WS DEBUG] <- session={session_id} request={req_type:?} id={req_id:?}{detail}");
}

fn parse_subscription_events(raw: Option<&Value>) -> HashMap<String, Vec<String>> {
    let mut out = HashMap::new();
    let Some(Value::Object(m)) = raw else {
        return out;
    };
    for (src, val) in m {
        if let Value::Array(items) = val {
            let list: Vec<String> = items
                .iter()
                .filter_map(Value::as_str)
                .filter(|s| !s.trim().is_empty())
                .map(str::to_string)
                .collect();
            out.insert(src.clone(), list);
        }
    }
    out
}

pub(crate) fn map_chat_event_to_sb(ev: &Event) -> Option<(String, String, Map<String, Value>)> {
    let plat = ev.platform.trim().to_ascii_lowercase();
    let (source, ev_type) = match plat.as_str() {
        "twitch" => {
            let t = match ev.kind {
                EventKind::Message => "ChatMessage",
                EventKind::Announcement => "Announcement",
                EventKind::Follow => "Follow",
                EventKind::Sub => "Sub",
                EventKind::Resub => "ReSub",
                EventKind::GiftSub | EventKind::GiftRedemption => "GiftSub",
                EventKind::Cheer => "Cheer",
                EventKind::Raid => "Raid",
                EventKind::Redemption => "RewardRedemption",
                _ => return None,
            };
            ("Twitch", t)
        }
        "youtube" => {
            let t = match ev.kind {
                EventKind::Message => "Message",
                EventKind::SuperChat => "SuperChat",
                EventKind::SuperSticker => "SuperSticker",
                EventKind::Sub => "NewSponsor",
                EventKind::Resub => {
                    if ev.months > 1 {
                        "MemberMileStone"
                    } else {
                        "NewSponsor"
                    }
                }
                EventKind::GiftSub => "GiftMembershipReceived",
                _ => return None,
            };
            ("YouTube", t)
        }
        "kick" => {
            let t = match ev.kind {
                EventKind::Message => "ChatMessage",
                EventKind::Follow => "Follow",
                EventKind::Sub => "Subscription",
                EventKind::Resub => "Resubscription",
                EventKind::GiftSub => "GiftedSubscriptions",
                EventKind::Redemption => "RewardRedemption",
                _ => return None,
            };
            ("Kick", t)
        }
        _ => return None,
    };

    let is_broadcaster = has_any_role(&ev.roles, &["broadcaster", "streamer"]);
    let is_mod = has_any_role(&ev.roles, &["mod", "moderator"]);
    let is_vip = has_any_role(&ev.roles, &["vip"]);
    let is_sub = has_any_role(&ev.roles, &["subscriber", "sub"]);
    let is_verified = has_any_role(&ev.roles, &["verified"]);
    let display_name = if ev.display_name.trim().is_empty() {
        ev.user_name.clone()
    } else {
        ev.display_name.trim().to_string()
    };
    let login = ev.user_name.trim().to_ascii_lowercase();
    let role_rank = sb_role_rank(&ev.roles);
    let badges = build_sb_badges(&plat, &ev.roles);

    let mut user_map = Map::new();
    user_map.insert("id".to_string(), json!(ev.user_id));
    user_map.insert("login".to_string(), json!(login));
    user_map.insert("name".to_string(), json!(display_name));
    user_map.insert("displayName".to_string(), json!(display_name));
    user_map.insert("color".to_string(), json!(ev.user_color));
    user_map.insert("role".to_string(), json!(role_rank));
    user_map.insert("roles".to_string(), json!(ev.roles));
    user_map.insert("badges".to_string(), Value::Array(badges.clone()));
    user_map.insert("subscribed".to_string(), json!(is_sub));
    user_map.insert("isSubscribed".to_string(), json!(is_sub));
    user_map.insert("isSponsor".to_string(), json!(is_sub));
    user_map.insert("isModerator".to_string(), json!(is_mod));
    user_map.insert("isVip".to_string(), json!(is_vip));
    user_map.insert("isBroadcaster".to_string(), json!(is_broadcaster));
    user_map.insert("isOwner".to_string(), json!(is_broadcaster));
    user_map.insert("isVerified".to_string(), json!(is_verified));
    user_map.insert("subscriptionTier".to_string(), json!(ev.sub_tier));
    user_map.insert("profilePicture".to_string(), json!(ev.avatar_url));
    user_map.insert("profileImageUrl".to_string(), json!(ev.avatar_url));
    user_map.insert("type".to_string(), json!(plat));
    if plat == "youtube" {
        let yt_url = if ev.user_id.trim().is_empty() {
            String::new()
        } else {
            format!("https://www.youtube.com/channel/{}", ev.user_id.trim())
        };
        user_map.insert("url".to_string(), json!(yt_url));
    }
    let user_val = Value::Object(user_map);

    let mut data = Map::new();
    data.insert("user".to_string(), user_val.clone());
    data.insert("userId".to_string(), json!(ev.user_id));
    data.insert("userName".to_string(), json!(display_name));
    data.insert("channel".to_string(), json!(ev.channel));
    data.insert("platform".to_string(), json!(plat));
    data.insert("subscriber".to_string(), json!(is_sub));
    data.insert("isSubscribed".to_string(), json!(is_sub));
    data.insert("isModerator".to_string(), json!(is_mod));
    data.insert("isVip".to_string(), json!(is_vip));
    data.insert("isBroadcaster".to_string(), json!(is_broadcaster));
    data.insert("role".to_string(), json!(role_rank));

    match ev.kind {
        EventKind::Message | EventKind::Announcement => {
            let msg_id = if ev.id.trim().is_empty() {
                format!("tc-{}", Utc::now().timestamp_nanos_opt().unwrap_or(0))
            } else {
                ev.id.trim().to_string()
            };
            let is_action = ev.text.starts_with("/me ");
            let emotes: Vec<Value> = ev
                .emote_spans
                .iter()
                .map(|sp| {
                    json!({
                        "id": sp.id,
                        "name": sp.name,
                        "type": plat,
                        "imageUrl": sp.image_url(&plat),
                        "startIndex": sp.start,
                        "endIndex": sp.end,
                    })
                })
                .collect();
            let parts = build_sb_message_parts(&ev.text, &ev.emote_spans, &plat);

            data.insert("messageId".to_string(), json!(msg_id));
            data.insert("eventId".to_string(), json!(msg_id));
            data.insert("text".to_string(), json!(ev.text));
            data.insert("emotes".to_string(), Value::Array(emotes.clone()));
            data.insert("parts".to_string(), Value::Array(parts.clone()));
            data.insert("isReply".to_string(), json!(ev.is_reply));
            data.insert("isInSharedChat".to_string(), json!(false));
            data.insert("isFromSharedChatGuest".to_string(), json!(false));
            data.insert(
                "meta".to_string(),
                json!({
                    "isMe": is_action,
                    "firstMessage": false,
                    "isHighlighted": false,
                }),
            );
            if ev.is_reply {
                data.insert(
                    "reply".to_string(),
                    json!({
                        "userName": ev.reply_to_user,
                        "msgBody": "",
                        "content": "",
                        "sender": {"name": ev.reply_to_user},
                    }),
                );
            }

            if plat == "youtube" {
                data.insert("message".to_string(), json!(ev.text));
                let tags: Vec<&str> = if ev.stream_orientation.eq_ignore_ascii_case("vertical") {
                    vec!["vertical"]
                } else {
                    vec![]
                };
                data.insert(
                    "broadcast".to_string(),
                    json!({
                        "id": ev.stream_id,
                        "channelId": ev.channel,
                        "title": ev.stream_title,
                        "tags": tags,
                    }),
                );
            } else {
                data.insert(
                    "message".to_string(),
                    json!({
                        "msgId": msg_id,
                        "userId": ev.user_id,
                        "username": ev.user_name,
                        "displayName": display_name,
                        "color": ev.user_color,
                        "message": ev.text,
                        "channel": ev.channel,
                        "subscriber": is_sub,
                        "isSubscribed": is_sub,
                        "isModerator": is_mod,
                        "isVip": is_vip,
                        "isBroadcaster": is_broadcaster,
                        "isAction": is_action,
                        "isReply": ev.is_reply,
                        "replyToUser": ev.reply_to_user,
                        "firstMessage": false,
                        "emotes": emotes,
                        "parts": parts,
                        "badges": badges,
                        "role": role_rank,
                    }),
                );
                if plat == "kick" {
                    data.insert("sender".to_string(), user_val);
                }
            }
        }
        EventKind::Follow => {
            let ts = if ev.timestamp == DateTime::<Utc>::UNIX_EPOCH {
                Utc::now()
            } else {
                ev.timestamp
            };
            data.insert("user_id".to_string(), json!(ev.user_id));
            data.insert("user_login".to_string(), json!(ev.user_name));
            data.insert("user_name".to_string(), json!(ev.display_name));
            data.insert(
                "followed_at".to_string(),
                json!(ts.to_rfc3339_opts(SecondsFormat::Secs, true)),
            );
        }
        EventKind::Cheer => {
            data.insert("bits".to_string(), json!(ev.amount as i64));
            data.insert("message".to_string(), json!(ev.text));
            data.insert("text".to_string(), json!(ev.text));
            data.insert(
                "isAnonymous".to_string(),
                json!(ev.user_id.is_empty() && ev.user_name.is_empty()),
            );
        }
        EventKind::Raid => {
            data.insert("viewers".to_string(), json!(ev.count));
            data.insert("from".to_string(), user_val);
            data.insert("from_broadcaster_user_id".to_string(), json!(ev.user_id));
            data.insert(
                "from_broadcaster_user_login".to_string(),
                json!(ev.user_name),
            );
            data.insert(
                "from_broadcaster_user_name".to_string(),
                json!(ev.display_name),
            );
        }
        EventKind::Sub | EventKind::Resub | EventKind::GiftSub => {
            data.insert("tier".to_string(), json!(ev.sub_tier));
            data.insert("subTier".to_string(), json!(ev.sub_tier));
            data.insert("sub_tier".to_string(), json!(ev.sub_tier));
            data.insert(
                "isPrime".to_string(),
                json!(ev.sub_tier.trim().eq_ignore_ascii_case("prime")),
            );
            data.insert("months".to_string(), json!(ev.months));
            data.insert("cumulativeMonths".to_string(), json!(ev.months));
            data.insert("streakMonths".to_string(), json!(ev.months));
            data.insert("total".to_string(), json!(ev.count));
            data.insert("gifts".to_string(), json!(ev.count));
            data.insert("recipient".to_string(), json!(ev.recipient));
            data.insert("recipientUser".to_string(), json!(ev.recipient));
            data.insert(
                "recipientUserName".to_string(),
                json!(ev.recipient.trim().to_ascii_lowercase()),
            );
            data.insert("message".to_string(), json!(ev.text));
        }
        EventKind::Redemption => {
            let ts = if ev.timestamp == DateTime::<Utc>::UNIX_EPOCH {
                Utc::now()
            } else {
                ev.timestamp
            };
            data.insert("id".to_string(), json!(ev.id));
            data.insert("redemptionId".to_string(), json!(ev.id));
            data.insert("status".to_string(), json!("unfulfilled"));
            data.insert(
                "redeemedAt".to_string(),
                json!(ts.to_rfc3339_opts(SecondsFormat::Secs, true)),
            );
            data.insert(
                "reward".to_string(),
                json!({
                    "id": ev.reward_id,
                    "title": ev.reward_title,
                    "cost": ev.amount as i64,
                    "prompt": ev.text,
                }),
            );
            data.insert("userInput".to_string(), json!(ev.text));
            data.insert("user_input".to_string(), json!(ev.text));
        }
        EventKind::SuperChat | EventKind::SuperSticker => {
            data.insert("amount".to_string(), json!(ev.amount));
            data.insert("currency".to_string(), json!(ev.currency));
            data.insert("message".to_string(), json!(ev.text));
        }
        _ => {}
    }

    Some((source.to_string(), ev_type.to_string(), data))
}

fn build_sb_message_parts(text: &str, spans: &[EmoteSpan], platform: &str) -> Vec<Value> {
    if spans.is_empty() {
        return vec![json!({"type": "text", "text": text})];
    }
    let src_label = match platform {
        "kick" => "Kick",
        "youtube" => "YouTube",
        _ => "Twitch",
    };
    let chars: Vec<char> = text.chars().collect();
    let mut sorted = spans.to_vec();
    sorted.sort_by(|a, b| a.start.cmp(&b.start).then_with(|| a.end.cmp(&b.end)));

    let mut parts = Vec::with_capacity(sorted.len() * 2 + 1);
    let mut cursor = 0usize;
    for sp in &sorted {
        if sp.start < cursor || sp.end > chars.len() || sp.end <= sp.start {
            continue;
        }
        if sp.start > cursor {
            let chunk: String = chars[cursor..sp.start].iter().collect();
            parts.push(json!({"type": "text", "text": chunk}));
        }
        let name = if sp.name.is_empty() {
            chars[sp.start..sp.end].iter().collect::<String>()
        } else {
            sp.name.clone()
        };
        let img_url = sp.image_url(platform);
        parts.push(json!({
            "type": "emote",
            "text": name,
            "id": sp.id,
            "source": src_label,
            "imageUrl": img_url,
            "url": img_url,
        }));
        cursor = sp.end;
    }
    if cursor < chars.len() {
        let chunk: String = chars[cursor..].iter().collect();
        parts.push(json!({"type": "text", "text": chunk}));
    }
    if parts.is_empty() {
        vec![json!({"type": "text", "text": text})]
    } else {
        parts
    }
}

fn build_sb_badges(platform: &str, roles: &[String]) -> Vec<Value> {
    let mut out = Vec::new();
    if roles.is_empty() || platform == "youtube" {
        return out;
    }
    let mut seen = HashSet::new();
    match platform {
        "kick" => {
            for r in roles {
                let (id, count) = match r.trim().to_ascii_lowercase().as_str() {
                    "broadcaster" | "streamer" => ("broadcaster", 0),
                    "mod" | "moderator" => ("moderator", 0),
                    "vip" => ("vip", 0),
                    "sub" | "subscriber" => ("subscriber", 1),
                    "og" => ("og", 0),
                    "founder" => ("founder", 0),
                    "verified" => ("verified", 0),
                    _ => continue,
                };
                if !seen.insert(id) {
                    continue;
                }
                let mut badge = json!({"id": id, "text": id, "type": id});
                if count > 0 {
                    badge["count"] = json!(count);
                }
                out.push(badge);
            }
        }
        "twitch" => {
            for r in roles {
                let (name, img_url) = match r.trim().to_ascii_lowercase().as_str() {
                    "broadcaster" | "streamer" => (
                        "broadcaster",
                        "https://static-cdn.jtvnw.net/badges/v1/5527c58c-fb7d-422d-b71b-f309dcb85cc1/1",
                    ),
                    "mod" | "moderator" => (
                        "moderator",
                        "https://static-cdn.jtvnw.net/badges/v1/3267646d-33f0-4b17-b3df-f923a41db1d0/1",
                    ),
                    "vip" => (
                        "vip",
                        "https://static-cdn.jtvnw.net/badges/v1/b817aba4-fad8-49e2-b88a-7cc744dfa6ec/1",
                    ),
                    _ => continue,
                };
                if !seen.insert(name) {
                    continue;
                }
                out.push(json!({
                    "name": name,
                    "version": "1",
                    "imageUrl": img_url,
                }));
            }
        }
        _ => {}
    }
    out
}

fn has_any_role(roles: &[String], targets: &[&str]) -> bool {
    roles.iter().any(|r| {
        let lr = r.trim().to_ascii_lowercase();
        targets.iter().any(|t| lr == *t)
    })
}

fn sb_role_rank(roles: &[String]) -> i32 {
    if has_any_role(roles, &["broadcaster", "streamer"]) {
        4
    } else if has_any_role(roles, &["mod", "moderator"]) {
        3
    } else if has_any_role(roles, &["vip"]) {
        2
    } else if has_any_role(roles, &["subscriber", "sub"]) {
        1
    } else {
        0
    }
}

fn stringify_args_map(raw: Option<&Value>) -> HashMap<String, String> {
    let mut out = HashMap::new();
    let Some(Value::Object(m)) = raw else {
        return out;
    };
    for (k, v) in m {
        if v.is_null() {
            continue;
        }
        let s = match v {
            Value::String(s) => s.clone(),
            Value::Number(n) => crate::decode::format_json_number(n),
            Value::Bool(b) => b.to_string(),
            other => other.to_string(),
        };
        out.insert(k.clone(), s);
    }
    out
}

pub(crate) fn compute_sb_auth_token(password: &str, salt: &str, challenge: &str) -> String {
    let mut first = Vec::with_capacity(password.len() + salt.len());
    first.extend_from_slice(password.as_bytes());
    first.extend_from_slice(salt.as_bytes());
    let secret = STANDARD.encode(sha256_digest(&first));

    let mut second = Vec::with_capacity(secret.len() + challenge.len());
    second.extend_from_slice(secret.as_bytes());
    second.extend_from_slice(challenge.as_bytes());
    STANDARD.encode(sha256_digest(&second))
}

fn verify_sb_auth(password: &str, salt: &str, challenge: &str, provided: &str) -> bool {
    let expected = compute_sb_auth_token(password, salt, challenge);
    constant_time_eq(expected.as_bytes(), provided.trim().as_bytes())
}

fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (&x, &y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

fn random_base64_token(byte_len: usize) -> String {
    STANDARD.encode(random_bytes(byte_len))
}

fn random_hex_token(byte_len: usize) -> String {
    let bytes = random_bytes(byte_len);
    let mut out = String::with_capacity(bytes.len() * 2);
    for b in bytes {
        out.push_str(&format!("{b:02x}"));
    }
    out
}

fn random_bytes(byte_len: usize) -> Vec<u8> {
    let mut buf = Vec::with_capacity(byte_len + 16);
    while buf.len() < byte_len {
        buf.extend_from_slice(Uuid::new_v4().as_bytes());
    }
    buf.truncate(byte_len);
    buf
}

pub(crate) fn format_host_port(host: &str, port: u16) -> String {
    if let Ok(ip) = host.parse::<IpAddr>() {
        SocketAddr::new(ip, port).to_string()
    } else if host.contains(':') && !host.starts_with('[') {
        format!("[{host}]:{port}")
    } else {
        format!("{host}:{port}")
    }
}

pub(crate) fn format_ws_url(host: &str, port: u16, endpoint: &str) -> String {
    format!("ws://{}{endpoint}", format_host_port(host, port))
}

/// Pure-Rust FIPS 180-4 SHA-256 digest (avoids adding an extra crate dependency / editing Cargo.lock).
pub(crate) fn sha256_digest(data: &[u8]) -> [u8; 32] {
    const K: [u32; 64] = [
        0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4,
        0xab1c5ed5, 0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe,
        0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f,
        0x4a7484aa, 0x5cb0a9dc, 0x76f988da, 0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7,
        0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967, 0x27b70a85, 0x2e1b2138, 0x4d2c6dfc,
        0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85, 0xa2bfe8a1, 0xa81a664b,
        0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070, 0x19a4c116,
        0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
        0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7,
        0xc67178f2,
    ];

    let mut h: [u32; 8] = [
        0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab,
        0x5be0cd19,
    ];

    let bit_len = (data.len() as u64).wrapping_mul(8);
    let mut padded = Vec::with_capacity((data.len() + 9 + 63) & !63);
    padded.extend_from_slice(data);
    padded.push(0x80);
    while padded.len() % 64 != 56 {
        padded.push(0);
    }
    padded.extend_from_slice(&bit_len.to_be_bytes());

    let mut w = [0u32; 64];
    for chunk in padded.as_chunks::<64>().0 {
        for i in 0..16 {
            w[i] = u32::from_be_bytes([
                chunk[i * 4],
                chunk[i * 4 + 1],
                chunk[i * 4 + 2],
                chunk[i * 4 + 3],
            ]);
        }
        for i in 16..64 {
            let s0 = w[i - 15].rotate_right(7) ^ w[i - 15].rotate_right(18) ^ (w[i - 15] >> 3);
            let s1 = w[i - 2].rotate_right(17) ^ w[i - 2].rotate_right(19) ^ (w[i - 2] >> 10);
            w[i] = w[i - 16]
                .wrapping_add(s0)
                .wrapping_add(w[i - 7])
                .wrapping_add(s1);
        }

        let [mut a, mut b, mut c, mut d, mut e, mut f, mut g, mut hh] = h;
        for i in 0..64 {
            let s1 = e.rotate_right(6) ^ e.rotate_right(11) ^ e.rotate_right(25);
            let ch = (e & f) ^ ((!e) & g);
            let temp1 = hh
                .wrapping_add(s1)
                .wrapping_add(ch)
                .wrapping_add(K[i])
                .wrapping_add(w[i]);
            let s0 = a.rotate_right(2) ^ a.rotate_right(13) ^ a.rotate_right(22);
            let maj = (a & b) ^ (a & c) ^ (b & c);
            let temp2 = s0.wrapping_add(maj);

            hh = g;
            g = f;
            f = e;
            e = d.wrapping_add(temp1);
            d = c;
            c = b;
            b = a;
            a = temp1.wrapping_add(temp2);
        }

        h[0] = h[0].wrapping_add(a);
        h[1] = h[1].wrapping_add(b);
        h[2] = h[2].wrapping_add(c);
        h[3] = h[3].wrapping_add(d);
        h[4] = h[4].wrapping_add(e);
        h[5] = h[5].wrapping_add(f);
        h[6] = h[6].wrapping_add(g);
        h[7] = h[7].wrapping_add(hh);
    }

    let mut out = [0u8; 32];
    for (i, word) in h.iter().enumerate() {
        out[i * 4..i * 4 + 4].copy_from_slice(&word.to_be_bytes());
    }
    out
}
