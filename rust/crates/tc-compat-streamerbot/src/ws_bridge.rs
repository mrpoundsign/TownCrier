//! Persistent outbound WebSocket bridge client to an external Streamer.bot server.
//!
//! Ported from Go `internal/compat/streamerbot/ws_bridge.go`.

use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use std::time::Duration;

use futures_util::{SinkExt, StreamExt};
use parking_lot::RwLock;
use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};
use thiserror::Error;
use tokio::sync::{mpsc, oneshot, watch};
use tokio_tungstenite::connect_async;
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::http::HeaderValue;
use tokio_tungstenite::tungstenite::Message;

use crate::ws_server::{compute_sb_auth_token, format_ws_url, sb_supported_events};

/// Lifecycle state of the outbound Streamer.bot WebSocket bridge.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum BridgeState {
    #[default]
    Disconnected,
    Connecting,
    Connected,
    Error,
}

/// Summarizes the outbound Streamer.bot WebSocket bridge connection state.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BridgeStatus {
    pub state: BridgeState,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub address: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub server_name: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub server_version: String,
    #[serde(skip_serializing_if = "is_zero_usize", default)]
    pub action_count: usize,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub last_error: String,
}

fn is_zero_usize(v: &usize) -> bool {
    *v == 0
}

/// Action retrieved from an external Streamer.bot instance via `GetActions`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct RemoteAction {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub group: String,
    pub enabled: bool,
}

/// Event forwarded from a connected external Streamer.bot instance.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct BridgeEvent {
    pub source: String,
    #[serde(rename = "type")]
    pub event_type: String,
    #[serde(
        rename = "timeStamp",
        skip_serializing_if = "String::is_empty",
        default
    )]
    pub timestamp: String,
    #[serde(skip_serializing_if = "Map::is_empty", default)]
    pub data: Map<String, Value>,
}

/// Errors returned by `WSBridge` operations.
#[derive(Debug, Error)]
pub enum BridgeError {
    #[error("streamer.bot bridge is closed")]
    Closed,
    #[error("streamer.bot bridge is not connected")]
    NotConnected,
    #[error("streamer.bot bridge connection closed")]
    ConnectionClosed,
    #[error("streamer.bot server requires a WebSocket password")]
    PasswordRequired,
    #[error("connect {address}: {message}")]
    Connect { address: String, message: String },
    #[error("read auth response: {0}")]
    AuthRead(String),
    #[error("{0}")]
    Remote(String),
    #[error("request timed out")]
    Timeout,
    #[error("{0}")]
    InvalidInput(String),
}

pub type BridgeEventCallback = Arc<dyn Fn(BridgeEvent) + Send + Sync>;
pub type BridgeStatusCallback = Arc<dyn Fn(BridgeStatus) + Send + Sync>;

struct BridgeInner {
    on_event: Option<BridgeEventCallback>,
    on_status: Option<BridgeStatusCallback>,
    req_seq: AtomicU64,
    state: RwLock<BridgeStateData>,
}

struct BridgeStateData {
    status: BridgeStatus,
    cached_actions: Vec<RemoteAction>,
    tx: Option<mpsc::UnboundedSender<Message>>,
    conn_gen: u64,
    pending: HashMap<String, oneshot::Sender<Map<String, Value>>>,
    stop_tx: Option<watch::Sender<bool>>,
    closed: bool,
    auto_reconnect: bool,
    forward_events: bool,
    host: String,
    port: u16,
    endpoint: String,
    password: String,
}

/// Manages a persistent outbound WebSocket client connection to an external Streamer.bot server.
#[derive(Clone)]
pub struct WSBridge {
    inner: Arc<BridgeInner>,
}

impl WSBridge {
    /// Creates a new outbound Streamer.bot WebSocket bridge client.
    pub fn new(
        on_event: Option<BridgeEventCallback>,
        on_status: Option<BridgeStatusCallback>,
    ) -> Self {
        Self {
            inner: Arc::new(BridgeInner {
                on_event,
                on_status,
                req_seq: AtomicU64::new(0),
                state: RwLock::new(BridgeStateData {
                    status: BridgeStatus {
                        state: BridgeState::Disconnected,
                        ..Default::default()
                    },
                    cached_actions: Vec::new(),
                    tx: None,
                    conn_gen: 0,
                    pending: HashMap::new(),
                    stop_tx: None,
                    closed: false,
                    auto_reconnect: false,
                    forward_events: false,
                    host: String::new(),
                    port: 8080,
                    endpoint: "/".to_string(),
                    password: String::new(),
                }),
            }),
        }
    }

    /// Returns the current outbound bridge connection status.
    pub fn status(&self) -> BridgeStatus {
        self.inner.state.read().status.clone()
    }

    /// Reports whether the bridge currently has an active authenticated connection.
    pub fn is_connected(&self) -> bool {
        self.status().state == BridgeState::Connected
    }

    /// Returns a snapshot of the actions last fetched from the remote Streamer.bot server.
    pub fn cached_actions(&self) -> Vec<RemoteAction> {
        self.inner.state.read().cached_actions.clone()
    }

    /// Connects to an external Streamer.bot WebSocket server, authenticates if challenged,
    /// loads remote actions, and optionally subscribes to live events.
    pub async fn connect(
        &self,
        host: &str,
        port: u16,
        endpoint: &str,
        password: &str,
        auto_reconnect: bool,
        forward_events: bool,
    ) -> Result<(), BridgeError> {
        if self.inner.state.read().closed {
            return Err(BridgeError::Closed);
        }

        self.disconnect().await;

        let clean_host = {
            let h = host.trim();
            if h.is_empty() {
                "127.0.0.1".to_string()
            } else {
                h.to_string()
            }
        };
        let actual_port = if port == 0 { 8080 } else { port };
        let clean_ep = {
            let ep = endpoint.trim();
            if ep.is_empty() {
                "/".to_string()
            } else if !ep.starts_with('/') {
                format!("/{ep}")
            } else {
                ep.to_string()
            }
        };
        let addr = format_ws_url(&clean_host, actual_port, &clean_ep);
        let (stop_tx, stop_rx) = watch::channel(false);

        {
            let mut st = self.inner.state.write();
            if st.closed {
                return Err(BridgeError::Closed);
            }
            st.host = clean_host;
            st.port = actual_port;
            st.endpoint = clean_ep;
            st.password = password.to_string();
            st.auto_reconnect = auto_reconnect;
            st.forward_events = forward_events;
            st.stop_tx = Some(stop_tx);
        }

        self.set_status(BridgeStatus {
            state: BridgeState::Connecting,
            address: addr.clone(),
            ..Default::default()
        });

        if let Err(err) = self
            .dial_and_init(&addr, password, forward_events, stop_rx.clone())
            .await
        {
            self.set_status(BridgeStatus {
                state: BridgeState::Error,
                address: addr,
                last_error: err.to_string(),
                ..Default::default()
            });
            if auto_reconnect {
                let bridge = self.clone();
                tokio::spawn(async move {
                    bridge.reconnect_loop(stop_rx).await;
                });
            }
            return Err(err);
        }
        Ok(())
    }

    fn dial_and_init<'a>(
        &'a self,
        addr: &'a str,
        password: &'a str,
        forward_events: bool,
        stop_rx: watch::Receiver<bool>,
    ) -> std::pin::Pin<Box<dyn std::future::Future<Output = Result<(), BridgeError>> + Send + 'a>>
    {
        Box::pin(async move {
            let mut req = addr
                .into_client_request()
                .map_err(|e| BridgeError::Connect {
                    address: addr.to_string(),
                    message: e.to_string(),
                })?;
            req.headers_mut()
                .insert("Origin", HeaderValue::from_static("http://127.0.0.1"));

            let (ws_stream, _) = tokio::time::timeout(Duration::from_secs(4), connect_async(req))
                .await
                .map_err(|_| BridgeError::Connect {
                    address: addr.to_string(),
                    message: "connection timeout".to_string(),
                })?
                .map_err(|e| BridgeError::Connect {
                    address: addr.to_string(),
                    message: e.to_string(),
                })?;

            let (mut ws_sink, mut ws_stream) = ws_stream.split();
            let mut server_name = String::new();
            let mut server_ver = String::new();

            // Streamer.bot sends an immediate Hello envelope on connect.
            if let Ok(Some(Ok(msg))) =
                tokio::time::timeout(Duration::from_millis(1500), ws_stream.next()).await
            {
                if let Ok(text) = msg.into_text() {
                    if let Ok(Value::Object(hello)) = serde_json::from_str::<Value>(&text) {
                        if let Some(Value::Object(info)) = hello.get("info") {
                            server_name = info
                                .get("name")
                                .and_then(Value::as_str)
                                .unwrap_or("")
                                .to_string();
                            server_ver = info
                                .get("version")
                                .and_then(Value::as_str)
                                .unwrap_or("")
                                .to_string();
                        }
                        if let Some(Value::Object(auth)) = hello.get("authentication") {
                            let salt = auth.get("salt").and_then(Value::as_str).unwrap_or("");
                            let challenge =
                                auth.get("challenge").and_then(Value::as_str).unwrap_or("");
                            if !salt.is_empty() && !challenge.is_empty() {
                                if password.is_empty() {
                                    let _ = ws_sink.close().await;
                                    return Err(BridgeError::PasswordRequired);
                                }
                                let auth_req = json!({
                                    "request": "Authenticate",
                                    "id": self.next_id(),
                                    "authentication": compute_sb_auth_token(password, salt, challenge),
                                });
                                ws_sink
                                    .send(Message::Text(auth_req.to_string().into()))
                                    .await
                                    .map_err(|e| BridgeError::Connect {
                                        address: addr.to_string(),
                                        message: e.to_string(),
                                    })?;
                                let auth_frame =
                                    tokio::time::timeout(Duration::from_secs(3), ws_stream.next())
                                        .await
                                        .map_err(|_| BridgeError::AuthRead("timeout".to_string()))?
                                        .ok_or_else(|| {
                                            BridgeError::AuthRead("connection closed".to_string())
                                        })?
                                        .map_err(|e| BridgeError::AuthRead(e.to_string()))?;
                                let auth_text = auth_frame
                                    .into_text()
                                    .map_err(|e| BridgeError::AuthRead(e.to_string()))?;
                                if let Ok(Value::Object(auth_resp)) =
                                    serde_json::from_str::<Value>(&auth_text)
                                {
                                    let status = auth_resp
                                        .get("status")
                                        .and_then(Value::as_str)
                                        .unwrap_or("");
                                    if !status.eq_ignore_ascii_case("ok") {
                                        let _ = ws_sink.close().await;
                                        let err_msg = auth_resp
                                            .get("error")
                                            .and_then(Value::as_str)
                                            .filter(|s| !s.is_empty())
                                            .unwrap_or("authentication rejected");
                                        return Err(BridgeError::Remote(err_msg.to_string()));
                                    }
                                }
                            }
                        }
                    }
                }
            }

            let (tx, mut rx) = mpsc::unbounded_channel::<Message>();
            let my_gen = {
                let mut st = self.inner.state.write();
                st.conn_gen += 1;
                st.tx = Some(tx);
                st.conn_gen
            };

            let mut writer_stop = stop_rx.clone();
            tokio::spawn(async move {
                loop {
                    tokio::select! {
                        _ = writer_stop.changed() => {
                            if *writer_stop.borrow() {
                                break;
                            }
                        }
                        msg = rx.recv() => {
                            let Some(msg) = msg else { break; };
                            if ws_sink.send(msg).await.is_err() {
                                break;
                            }
                        }
                    }
                }
                let _ = ws_sink.close().await;
            });

            let bridge = self.clone();
            let mut reader_stop = stop_rx;
            tokio::spawn(async move {
                let mut last_err = String::new();
                loop {
                    tokio::select! {
                        _ = reader_stop.changed() => {
                            if *reader_stop.borrow() {
                                break;
                            }
                        }
                        frame = ws_stream.next() => {
                            match frame {
                                Some(Ok(msg)) => {
                                    let text = match msg {
                                        Message::Text(t) => t.to_string(),
                                        Message::Binary(b) => match String::from_utf8(b.to_vec()) {
                                            Ok(s) => s,
                                            Err(_) => continue,
                                        },
                                        Message::Close(_) => break,
                                        Message::Ping(_) | Message::Pong(_) => continue,
                                        _ => continue,
                                    };
                                    bridge.handle_incoming(&text);
                                }
                                Some(Err(e)) => {
                                    last_err = e.to_string();
                                    break;
                                }
                                None => {
                                    last_err = "connection closed".to_string();
                                    break;
                                }
                            }
                        }
                    }
                }

                let (was_current, should_reconnect, addr) = {
                    let mut st = bridge.inner.state.write();
                    let was_current = st.conn_gen == my_gen && st.tx.is_some();
                    if was_current {
                        st.tx = None;
                    }
                    st.pending.clear();
                    let should_reconnect = was_current && st.auto_reconnect && !st.closed;
                    (was_current, should_reconnect, st.status.address.clone())
                };
                if was_current {
                    if should_reconnect {
                        bridge.set_status(BridgeStatus {
                            state: BridgeState::Error,
                            address: addr,
                            last_error: last_err,
                            ..Default::default()
                        });
                        let b2 = bridge.clone();
                        tokio::spawn(async move {
                            b2.reconnect_loop(reader_stop).await;
                        });
                    } else {
                        bridge.set_status(BridgeStatus {
                            state: BridgeState::Disconnected,
                            address: addr,
                            ..Default::default()
                        });
                    }
                }
            });

            if server_name.is_empty() {
                if let Ok(info_resp) = self.send_request("GetInfo", Map::new()).await {
                    if let Some(Value::Object(info)) = info_resp.get("info") {
                        server_name = info
                            .get("name")
                            .and_then(Value::as_str)
                            .unwrap_or("")
                            .to_string();
                        server_ver = info
                            .get("version")
                            .and_then(Value::as_str)
                            .unwrap_or("")
                            .to_string();
                    }
                }
            }

            let actions = self.refresh_actions().await.unwrap_or_default();
            if forward_events {
                let mut extra = Map::new();
                extra.insert("events".to_string(), sb_supported_events());
                let _ = self.send_request("Subscribe", extra).await;
            }

            self.set_status(BridgeStatus {
                state: BridgeState::Connected,
                address: addr.to_string(),
                server_name,
                server_version: server_ver,
                action_count: actions.len(),
                last_error: String::new(),
            });
            Ok(())
        })
    }

    fn handle_incoming(&self, raw: &str) {
        let Ok(Value::Object(msg)) = serde_json::from_str::<Value>(raw) else {
            return;
        };
        if let Some(id) = msg
            .get("id")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
        {
            let sender = self.inner.state.write().pending.remove(id);
            if let Some(tx) = sender {
                let _ = tx.send(msg);
                return;
            }
        }
        if let Some(Value::Object(ev_map)) = msg.get("event") {
            let src = ev_map
                .get("source")
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_string();
            let typ = ev_map
                .get("type")
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_string();
            let ts = msg
                .get("timeStamp")
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_string();
            let data = match msg.get("data") {
                Some(Value::Object(m)) => m.clone(),
                _ => Map::new(),
            };
            if let Some(ref cb) = self.inner.on_event {
                if !src.is_empty() || !typ.is_empty() {
                    cb(BridgeEvent {
                        source: src,
                        event_type: typ,
                        timestamp: ts,
                        data,
                    });
                }
            }
        }
    }

    async fn reconnect_loop(&self, mut stop_rx: watch::Receiver<bool>) {
        let mut interval = tokio::time::interval(Duration::from_secs(4));
        interval.tick().await;
        loop {
            tokio::select! {
                _ = stop_rx.changed() => {
                    if *stop_rx.borrow() {
                        return;
                    }
                }
                _ = interval.tick() => {
                    let (host, port, ep, pw, fwd) = {
                        let st = self.inner.state.read();
                        if st.closed || !st.auto_reconnect || st.tx.is_some() {
                            return;
                        }
                        (
                            st.host.clone(),
                            st.port,
                            st.endpoint.clone(),
                            st.password.clone(),
                            st.forward_events,
                        )
                    };
                    let addr = format_ws_url(&host, port, &ep);
                    if self.dial_and_init(&addr, &pw, fwd, stop_rx.clone()).await.is_ok() {
                        return;
                    }
                }
            }
        }
    }

    /// Fetches the latest actions from the remote Streamer.bot server.
    pub async fn refresh_actions(&self) -> Result<Vec<RemoteAction>, BridgeError> {
        let resp = self.send_request("GetActions", Map::new()).await?;
        let mut actions = Vec::new();
        if let Some(Value::Array(raw_list)) = resp.get("actions") {
            for item in raw_list {
                let Some(m) = item.as_object() else {
                    continue;
                };
                actions.push(RemoteAction {
                    id: m
                        .get("id")
                        .and_then(Value::as_str)
                        .unwrap_or("")
                        .to_string(),
                    name: m
                        .get("name")
                        .and_then(Value::as_str)
                        .unwrap_or("")
                        .to_string(),
                    group: m
                        .get("group")
                        .and_then(Value::as_str)
                        .unwrap_or("")
                        .to_string(),
                    enabled: m.get("enabled").and_then(Value::as_bool).unwrap_or(false),
                });
            }
        }
        let mut st = self.inner.state.write();
        st.cached_actions = actions.clone();
        st.status.action_count = actions.len();
        Ok(actions)
    }

    /// Executes an action on the remote Streamer.bot server by action ID or exact name.
    pub async fn do_action(
        &self,
        action_id_or_name: &str,
        args: Option<&HashMap<String, String>>,
    ) -> Result<(), BridgeError> {
        let target = action_id_or_name.trim();
        if target.is_empty() {
            return Err(BridgeError::InvalidInput(
                "streamer.bot target action ID or name is required".to_string(),
            ));
        }

        let mut action_ref = Map::new();
        {
            let st = self.inner.state.read();
            for a in &st.cached_actions {
                if a.id.eq_ignore_ascii_case(target) || a.name.eq_ignore_ascii_case(target) {
                    action_ref.insert("id".to_string(), Value::String(a.id.clone()));
                    break;
                }
            }
        }
        if action_ref.is_empty() {
            action_ref.insert("name".to_string(), Value::String(target.to_string()));
        }

        let mut extra = Map::new();
        extra.insert("action".to_string(), Value::Object(action_ref));
        if let Some(args) = args {
            if !args.is_empty() {
                let mut arg_map = Map::new();
                for (k, v) in args {
                    arg_map.insert(k.clone(), Value::String(v.clone()));
                }
                extra.insert("args".to_string(), Value::Object(arg_map));
            }
        }

        let resp = self.send_request("DoAction", extra).await?;
        check_sb_ws_status(&resp, "DoAction")
    }

    /// Retrieves all persisted or temporary global variables from the remote Streamer.bot server.
    pub async fn get_globals(&self, persisted: bool) -> Result<Map<String, Value>, BridgeError> {
        let mut extra = Map::new();
        extra.insert("persisted".to_string(), Value::Bool(persisted));
        let resp = self.send_request("GetGlobals", extra).await?;
        check_sb_ws_status(&resp, "GetGlobals")?;
        Ok(match resp.get("variables") {
            Some(Value::Object(m)) => m.clone(),
            _ => Map::new(),
        })
    }

    /// Retrieves a single persisted or temporary global variable from the remote Streamer.bot server.
    pub async fn get_global(
        &self,
        variable: &str,
        persisted: bool,
    ) -> Result<Option<Value>, BridgeError> {
        let clean = variable.trim();
        if clean.is_empty() {
            return Err(BridgeError::InvalidInput(
                "variable name is required".to_string(),
            ));
        }
        let mut extra = Map::new();
        extra.insert("variable".to_string(), Value::String(clean.to_string()));
        extra.insert("persisted".to_string(), Value::Bool(persisted));
        let resp = self.send_request("GetGlobal", extra).await?;
        if let Some(st) = resp.get("status").and_then(Value::as_str) {
            if !st.is_empty() && !st.eq_ignore_ascii_case("ok") {
                let err_msg = resp
                    .get("error")
                    .and_then(Value::as_str)
                    .filter(|s| !s.is_empty())
                    .unwrap_or("remote GetGlobal returned error");
                if err_msg.to_ascii_lowercase().contains("not found") {
                    return Ok(None);
                }
                return Err(BridgeError::Remote(err_msg.to_string()));
            }
        }
        if let Some(val) = resp.get("value") {
            return Ok(Some(val.clone()));
        }
        if let Some(Value::Object(vars)) = resp.get("variables") {
            if let Some(Value::Object(entry)) = vars.get(clean) {
                if let Some(val) = entry.get("value") {
                    return Ok(Some(val.clone()));
                }
            }
        }
        Ok(None)
    }

    /// Retrieves connected broadcaster/bot info from the remote Streamer.bot server.
    pub async fn get_broadcaster(&self) -> Result<Map<String, Value>, BridgeError> {
        let resp = self.send_request("GetBroadcaster", Map::new()).await?;
        check_sb_ws_status(&resp, "GetBroadcaster")?;
        Ok(match resp.get("platforms") {
            Some(Value::Object(m)) => m.clone(),
            _ => Map::new(),
        })
    }

    /// Retrieves the configured commands list from the remote Streamer.bot server.
    pub async fn get_commands(&self) -> Result<Vec<Map<String, Value>>, BridgeError> {
        let resp = self.send_request("GetCommands", Map::new()).await?;
        check_sb_ws_status(&resp, "GetCommands")?;
        let mut out = Vec::new();
        if let Some(Value::Array(list)) = resp.get("commands") {
            for item in list {
                if let Value::Object(m) = item {
                    out.push(m.clone());
                }
            }
        }
        Ok(out)
    }

    /// Fires a registered custom code trigger on the remote Streamer.bot server.
    pub async fn execute_code_trigger(
        &self,
        trigger_name: &str,
        args: Option<&HashMap<String, String>>,
    ) -> Result<(), BridgeError> {
        let clean = trigger_name.trim();
        if clean.is_empty() {
            return Err(BridgeError::InvalidInput(
                "triggerName is required".to_string(),
            ));
        }
        let mut extra = Map::new();
        extra.insert("triggerName".to_string(), Value::String(clean.to_string()));
        if let Some(args) = args {
            if !args.is_empty() {
                let mut arg_map = Map::new();
                for (k, v) in args {
                    arg_map.insert(k.clone(), Value::String(v.clone()));
                }
                extra.insert("args".to_string(), Value::Object(arg_map));
            }
        }
        let resp = self.send_request("ExecuteCodeTrigger", extra).await?;
        check_sb_ws_status(&resp, "ExecuteCodeTrigger")
    }

    /// Closes the active outbound connection and cancels auto-reconnect.
    pub async fn disconnect(&self) {
        let stop_tx = {
            let mut st = self.inner.state.write();
            let stop_tx = st.stop_tx.take();
            st.tx = None;
            st.conn_gen += 1;
            st.auto_reconnect = false;
            st.pending.clear();
            stop_tx
        };
        if let Some(tx) = stop_tx {
            let _ = tx.send(true);
        }
        self.set_status(BridgeStatus {
            state: BridgeState::Disconnected,
            ..Default::default()
        });
    }

    /// Permanently shuts down the outbound bridge.
    pub async fn close(&self) {
        self.inner.state.write().closed = true;
        self.disconnect().await;
    }

    fn next_id(&self) -> String {
        let n = self.inner.req_seq.fetch_add(1, Ordering::Relaxed) + 1;
        format!("tc-sb-{n}")
    }

    async fn send_request(
        &self,
        req_type: &str,
        mut extra: Map<String, Value>,
    ) -> Result<Map<String, Value>, BridgeError> {
        let (tx_ws, id, rx) = {
            let mut st = self.inner.state.write();
            let Some(tx_ws) = st.tx.clone() else {
                return Err(BridgeError::NotConnected);
            };
            let id = self.next_id();
            let (resp_tx, resp_rx) = oneshot::channel();
            st.pending.insert(id.clone(), resp_tx);
            (tx_ws, id, resp_rx)
        };

        extra.insert("request".to_string(), Value::String(req_type.to_string()));
        extra.insert("id".to_string(), Value::String(id.clone()));
        let payload = Value::Object(extra).to_string();

        if tx_ws.send(Message::Text(payload.into())).is_err() {
            self.inner.state.write().pending.remove(&id);
            return Err(BridgeError::ConnectionClosed);
        }

        match tokio::time::timeout(Duration::from_secs(5), rx).await {
            Ok(Ok(resp)) => Ok(resp),
            Ok(Err(_)) => {
                self.inner.state.write().pending.remove(&id);
                Err(BridgeError::ConnectionClosed)
            }
            Err(_) => {
                self.inner.state.write().pending.remove(&id);
                Err(BridgeError::Timeout)
            }
        }
    }

    fn set_status(&self, st: BridgeStatus) {
        self.inner.state.write().status = st.clone();
        if let Some(ref cb) = self.inner.on_status {
            cb(st);
        }
    }
}

fn check_sb_ws_status(resp: &Map<String, Value>, op: &str) -> Result<(), BridgeError> {
    if let Some(st) = resp.get("status").and_then(Value::as_str) {
        if !st.is_empty() && !st.eq_ignore_ascii_case("ok") {
            let err_msg = resp
                .get("error")
                .and_then(Value::as_str)
                .filter(|s| !s.is_empty())
                .map(str::to_string)
                .unwrap_or_else(|| format!("remote {op} returned error"));
            return Err(BridgeError::Remote(err_msg));
        }
    }
    Ok(())
}
