//! OBS WebSocket v5 connection lifecycle, handshake, RPC correlation, and event dispatch.

use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering};
use std::sync::Arc;
use std::time::Duration;

use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use base64::Engine as _;
use futures_util::stream::SplitSink;
use futures_util::{SinkExt, StreamExt};
use parking_lot::{Mutex, RwLock};
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use sha2::{Digest, Sha256};
use tokio::net::TcpStream;
use tokio::sync::{oneshot, watch, Mutex as AsyncMutex, Notify};
use tokio_tungstenite::tungstenite::Message;
use tokio_tungstenite::{MaybeTlsStream, WebSocketStream};

use crate::actions::ClientState;
use crate::error::ObsError;

/// Default OBS WebSocket v5 host address.
pub const DEFAULT_HOST: &str = "127.0.0.1";
/// Default OBS WebSocket v5 port.
pub const DEFAULT_PORT: u16 = 4455;

pub(crate) const OP_HELLO: u64 = 0;
pub(crate) const OP_IDENTIFY: u64 = 1;
pub(crate) const OP_IDENTIFIED: u64 = 2;
pub(crate) const OP_EVENT: u64 = 5;
pub(crate) const OP_REQUEST: u64 = 6;
pub(crate) const OP_REQUEST_RESPONSE: u64 = 7;

const DEFAULT_EVENT_SUBSCRIPTIONS: u64 = 2047;
const DEFAULT_CONNECT_TIMEOUT: Duration = Duration::from_secs(8);
const DEFAULT_HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(5);
const DEFAULT_CALL_TIMEOUT: Duration = Duration::from_secs(10);
const MAX_RECONNECT_BACKOFF: Duration = Duration::from_secs(15);

type WsStream = WebSocketStream<MaybeTlsStream<TcpStream>>;
type WsSink = SplitSink<WsStream, Message>;
type PendingResult = Result<Map<String, Value>, ObsError>;

/// Connection lifecycle state reported by [`Client::status`].
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "lowercase")]
pub enum ConnectionState {
    #[default]
    Disconnected,
    Connecting,
    Connected,
    Error,
}

/// Snapshot of the client's connection state, endpoint, versions, and latest error.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub struct ClientStatus {
    pub state: ConnectionState,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub address: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub obs_version: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub web_socket_version: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub last_error: String,
}

/// Asynchronous event pushed by OBS WebSocket v5 (or synthetic `Connected` / `ObsDisconnected`).
#[derive(Debug, Clone, PartialEq)]
pub struct Event {
    pub event_type: String,
    pub data: Map<String, Value>,
}

/// Callback invoked outside internal locks whenever an event arrives.
pub type EventCallback = Arc<dyn Fn(Event) + Send + Sync>;

/// Callback invoked outside internal locks whenever connection status changes.
pub type StatusCallback = Arc<dyn Fn(ClientStatus) + Send + Sync>;

#[derive(Debug, Serialize, Deserialize)]
struct WsEnvelope {
    op: u64,
    #[serde(default)]
    d: Value,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
struct HelloPayload {
    #[serde(default)]
    obs_web_socket_version: String,
    #[serde(default)]
    rpc_version: i64,
    #[serde(default)]
    authentication: Option<AuthChallenge>,
}

#[derive(Debug, Deserialize)]
struct AuthChallenge {
    challenge: String,
    salt: String,
}

#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
struct IdentifyPayload {
    rpc_version: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    authentication: String,
    event_subscriptions: u64,
}

#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
struct RequestPayload<'a> {
    request_type: &'a str,
    request_id: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    request_data: Option<&'a Map<String, Value>>,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
struct RequestResponsePayload {
    #[serde(default)]
    request_type: String,
    #[serde(default)]
    request_id: String,
    request_status: RequestStatusPayload,
    #[serde(default)]
    response_data: Map<String, Value>,
}

#[derive(Debug, Deserialize)]
struct RequestStatusPayload {
    result: bool,
    code: i64,
    #[serde(default)]
    comment: String,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
struct EventPayload {
    #[serde(default)]
    event_type: String,
    #[serde(default)]
    event_data: Map<String, Value>,
}

struct ConnHandle {
    writer: Arc<AsyncMutex<WsSink>>,
    close_tx: watch::Sender<bool>,
}

struct InnerState {
    conn: Option<ConnHandle>,
    conn_gen: u64,
    status: ClientStatus,
    pending: HashMap<String, oneshot::Sender<PendingResult>>,
    drop_rx: Option<watch::Receiver<bool>>,
    sup_cancel: Option<watch::Sender<bool>>,
    sup_done: Option<watch::Receiver<bool>>,
    closing: bool,
    manual_close: bool,
}

struct ClientInner {
    mu: Mutex<InnerState>,
    req_counter: AtomicU64,
    status_inflight: AtomicUsize,
    status_idle: Notify,
    on_event: Option<EventCallback>,
    on_status: Option<StatusCallback>,
    state: RwLock<ClientState>,
}

/// Computes OBS WebSocket v5 authentication string:
/// `base64(sha256(base64(sha256(password + salt)) + challenge))`.
pub fn compute_auth(password: &str, salt: &str, challenge: &str) -> String {
    let mut secret_hasher = Sha256::new();
    secret_hasher.update(password.as_bytes());
    secret_hasher.update(salt.as_bytes());
    let secret_b64 = BASE64_STANDARD.encode(secret_hasher.finalize());

    let mut auth_hasher = Sha256::new();
    auth_hasher.update(secret_b64.as_bytes());
    auth_hasher.update(challenge.as_bytes());
    BASE64_STANDARD.encode(auth_hasher.finalize())
}

fn join_host_port(host: &str, port: u16) -> String {
    let h = if host.trim().is_empty() {
        DEFAULT_HOST
    } else {
        host.trim()
    };
    let p = if port == 0 { DEFAULT_PORT } else { port };
    if h.contains(':') && !h.starts_with('[') {
        format!("[{h}]:{p}")
    } else {
        format!("{h}:{p}")
    }
}

async fn send_envelope<T: Serialize>(
    sink: &mut WsSink,
    op: u64,
    data: &T,
) -> Result<(), tokio_tungstenite::tungstenite::Error> {
    let raw_data = serde_json::to_value(data).unwrap_or(Value::Null);
    let payload = serde_json::to_string(&WsEnvelope { op, d: raw_data }).unwrap_or_default();
    sink.send(Message::Text(payload.into())).await
}

async fn recv_envelope(
    stream: &mut futures_util::stream::SplitStream<WsStream>,
) -> Result<WsEnvelope, String> {
    while let Some(item) = stream.next().await {
        match item {
            Ok(Message::Text(text)) => {
                return serde_json::from_str::<WsEnvelope>(&text)
                    .map_err(|e| format!("decode OBS envelope: {e}"));
            }
            Ok(Message::Binary(bytes)) => {
                return serde_json::from_slice::<WsEnvelope>(&bytes)
                    .map_err(|e| format!("decode OBS binary envelope: {e}"));
            }
            Ok(Message::Close(frame)) => {
                let reason = frame
                    .map(|f| format!("code {}: {}", f.code, f.reason))
                    .unwrap_or_else(|| "remote closed".to_string());
                return Err(format!("WebSocket closed ({reason})"));
            }
            Ok(Message::Ping(_)) | Ok(Message::Pong(_)) | Ok(Message::Frame(_)) => continue,
            Err(e) => return Err(e.to_string()),
        }
    }
    Err("EOF".to_string())
}

/// Thread-safe OBS WebSocket v5 client supporting automatic reconnection.
#[derive(Clone)]
pub struct Client {
    inner: Arc<ClientInner>,
}

impl Client {
    /// Creates a new disconnected client. Callbacks are always invoked outside internal locks.
    pub fn new(on_event: Option<EventCallback>, on_status: Option<StatusCallback>) -> Self {
        Self {
            inner: Arc::new(ClientInner {
                mu: Mutex::new(InnerState {
                    conn: None,
                    conn_gen: 0,
                    status: ClientStatus {
                        state: ConnectionState::Disconnected,
                        ..ClientStatus::default()
                    },
                    pending: HashMap::new(),
                    drop_rx: None,
                    sup_cancel: None,
                    sup_done: None,
                    closing: false,
                    manual_close: false,
                }),
                req_counter: AtomicU64::new(0),
                status_inflight: AtomicUsize::new(0),
                status_idle: Notify::new(),
                on_event,
                on_status,
                state: RwLock::new(ClientState::default()),
            }),
        }
    }

    pub(crate) fn state(&self) -> &RwLock<ClientState> {
        &self.inner.state
    }

    pub(crate) fn has_event_callback(&self) -> bool {
        self.inner.on_event.is_some()
    }

    pub(crate) fn emit_event_inline(&self, ev: Event) {
        if let Some(cb) = &self.inner.on_event {
            cb(ev);
        }
    }

    /// Returns the current connection status snapshot.
    pub fn status(&self) -> ClientStatus {
        self.inner.mu.lock().status.clone()
    }

    /// Reports whether an authenticated WebSocket session is active.
    pub fn is_connected(&self) -> bool {
        let g = self.inner.mu.lock();
        g.conn.is_some() && g.status.state == ConnectionState::Connected
    }

    /// Stops any auto-reconnect supervisor, connects to `host:port`, completes the OBS v5
    /// handshake, and starts reading events.
    pub async fn connect(&self, host: &str, port: u16, password: &str) -> Result<(), ObsError> {
        self.connect_with_timeout(host, port, password, DEFAULT_CONNECT_TIMEOUT)
            .await
    }

    /// Same as [`Self::connect`] with an explicit overall connect timeout.
    pub async fn connect_with_timeout(
        &self,
        host: &str,
        port: u16,
        password: &str,
        timeout: Duration,
    ) -> Result<(), ObsError> {
        self.stop_supervisor().await;
        self.connect_once(host, port, password, timeout).await
    }

    async fn connect_once(
        &self,
        host: &str,
        port: u16,
        password: &str,
        timeout: Duration,
    ) -> Result<(), ObsError> {
        let addr = join_host_port(host, port);
        let ws_url = format!("ws://{addr}");
        let deadline = tokio::time::Instant::now() + timeout;

        self.close_active_conn(false, "reconnecting");
        self.set_status(ClientStatus {
            state: ConnectionState::Connecting,
            address: addr.clone(),
            ..ClientStatus::default()
        });

        let ws_stream = match tokio::time::timeout_at(
            deadline,
            tokio_tungstenite::connect_async(&ws_url),
        )
        .await
        {
            Ok(Ok((stream, _))) => stream,
            Ok(Err(e)) => {
                let msg = e.to_string();
                self.set_status(ClientStatus {
                    state: ConnectionState::Error,
                    address: addr.clone(),
                    last_error: msg.clone(),
                    ..ClientStatus::default()
                });
                return Err(ObsError::Connect {
                    address: addr,
                    message: msg,
                });
            }
            Err(_) => {
                let msg = "OBS operation timed out".to_string();
                self.set_status(ClientStatus {
                    state: ConnectionState::Error,
                    address: addr,
                    last_error: msg,
                    ..ClientStatus::default()
                });
                return Err(ObsError::Timeout);
            }
        };

        let (mut sink, mut stream) = ws_stream.split();
        let hs_deadline = deadline.min(tokio::time::Instant::now() + DEFAULT_HANDSHAKE_TIMEOUT);

        // 1. Expect Hello (op 0).
        let hello_env = match tokio::time::timeout_at(hs_deadline, recv_envelope(&mut stream)).await
        {
            Ok(Ok(env)) if env.op == OP_HELLO => env,
            Ok(Ok(env)) => {
                let msg = format!("expected OBS Hello (op 0), got op {}", env.op);
                self.set_error_status(&addr, &msg);
                return Err(ObsError::Handshake(msg));
            }
            Ok(Err(e)) => {
                self.set_error_status(&addr, &e);
                return Err(ObsError::Handshake(e));
            }
            Err(_) => {
                let msg = "OBS operation timed out".to_string();
                self.set_error_status(&addr, &msg);
                return Err(ObsError::Timeout);
            }
        };

        let hello: HelloPayload = serde_json::from_value(hello_env.d).map_err(|e| {
            let msg = format!("decode OBS Hello: {e}");
            self.set_error_status(&addr, &msg);
            ObsError::Handshake(msg)
        })?;

        // 2. Send Identify (op 1).
        let authentication = hello
            .authentication
            .as_ref()
            .map(|a| compute_auth(password, &a.salt, &a.challenge))
            .unwrap_or_default();
        let identify = IdentifyPayload {
            rpc_version: hello.rpc_version.max(1),
            authentication,
            event_subscriptions: DEFAULT_EVENT_SUBSCRIPTIONS,
        };
        if let Err(e) = send_envelope(&mut sink, OP_IDENTIFY, &identify).await {
            let msg = format!("send OBS Identify: {e}");
            self.set_error_status(&addr, &msg);
            return Err(ObsError::Handshake(msg));
        }

        // 3. Expect Identified (op 2).
        let ident_env = match tokio::time::timeout_at(hs_deadline, recv_envelope(&mut stream)).await
        {
            Ok(Ok(env)) => env,
            Ok(Err(e)) => {
                let msg = format!("OBS authentication or handshake failed: {e}");
                self.set_error_status(&addr, "OBS authentication or handshake failed");
                return Err(ObsError::Handshake(msg));
            }
            Err(_) => {
                let msg = "OBS operation timed out".to_string();
                self.set_error_status(&addr, &msg);
                return Err(ObsError::Timeout);
            }
        };

        if ident_env.op != OP_IDENTIFIED {
            let msg = format!("expected OBS Identified (op 2), got op {}", ident_env.op);
            self.set_error_status(&addr, &msg);
            return Err(ObsError::Handshake(msg));
        }

        let writer = Arc::new(AsyncMutex::new(sink));
        let (close_tx, close_rx) = watch::channel(false);
        let (drop_tx, drop_rx) = watch::channel(false);

        let gen = {
            let mut g = self.inner.mu.lock();
            g.conn_gen = g.conn_gen.wrapping_add(1);
            let gen = g.conn_gen;
            g.conn = Some(ConnHandle { writer, close_tx });
            g.manual_close = false;
            g.closing = false;
            g.drop_rx = Some(drop_rx);
            gen
        };

        let read_client = self.clone();
        tokio::spawn(async move {
            read_client.read_loop(stream, gen, close_rx, drop_tx).await;
        });

        let mut obs_version = String::new();
        let mut ws_version = hello.obs_web_socket_version;
        let remaining = deadline.saturating_duration_since(tokio::time::Instant::now());
        let ver_timeout = remaining
            .max(Duration::from_millis(250))
            .min(DEFAULT_CALL_TIMEOUT);
        if let Ok(ver_data) = self
            .call_with_timeout("GetVersion", None, ver_timeout)
            .await
        {
            if let Some(v) = ver_data.get("obsVersion").and_then(Value::as_str) {
                obs_version = v.to_string();
            }
            if let Some(v) = ver_data.get("obsWebSocketVersion").and_then(Value::as_str) {
                if !v.is_empty() {
                    ws_version = v.to_string();
                }
            }
        }

        self.set_status(ClientStatus {
            state: ConnectionState::Connected,
            address: addr,
            obs_version,
            web_socket_version: ws_version,
            last_error: String::new(),
        });

        let hydrate_client = self.clone();
        tokio::spawn(async move {
            hydrate_client.hydrate_discovery().await;
        });

        Ok(())
    }

    /// Maintains an active connection with exponential backoff until [`Self::disconnect`] is called.
    pub fn start_auto_reconnect(&self, host: &str, port: u16, password: &str) {
        let (old_cancel, old_done) = {
            let mut g = self.inner.mu.lock();
            (g.sup_cancel.take(), g.sup_done.take())
        };
        if let Some(tx) = old_cancel {
            let _ = tx.send(true);
        }

        let (cancel_tx, mut cancel_rx) = watch::channel(false);
        let (done_tx, done_rx) = watch::channel(false);

        {
            let mut g = self.inner.mu.lock();
            g.sup_cancel = Some(cancel_tx);
            g.sup_done = Some(done_rx);
            g.manual_close = false;
            g.closing = false;
        }

        let client = self.clone();
        let host = host.to_string();
        let password = password.to_string();
        tokio::spawn(async move {
            if let Some(mut prev_done) = old_done {
                let _ = prev_done.wait_for(|&d| d).await;
            }

            let mut backoff = Duration::from_secs(1);
            loop {
                if *cancel_rx.borrow() {
                    break;
                }

                let connect_res = tokio::select! {
                    res = client.connect_once(&host, port, &password, DEFAULT_CONNECT_TIMEOUT) => Some(res),
                    _ = cancel_rx.wait_for(|&c| c) => None,
                };
                let Some(res) = connect_res else {
                    break;
                };
                if *cancel_rx.borrow() {
                    break;
                }

                if res.is_ok() {
                    backoff = Duration::from_secs(1);
                    let drop_rx = client.inner.mu.lock().drop_rx.clone();
                    if let Some(mut drop_rx) = drop_rx {
                        tokio::select! {
                            _ = cancel_rx.wait_for(|&c| c) => break,
                            _ = drop_rx.wait_for(|&d| d) => {}
                        }
                    }
                }

                tokio::select! {
                    _ = cancel_rx.wait_for(|&c| c) => break,
                    _ = tokio::time::sleep(backoff) => {}
                }
                backoff = (backoff * 2).min(MAX_RECONNECT_BACKOFF);
            }

            let _ = done_tx.send(true);
        });
    }

    /// Stops any background reconnect loop and closes the active WebSocket connection.
    pub async fn disconnect(&self) {
        self.stop_supervisor().await;
        self.close_active_conn(true, "disconnected");

        let (st, cb) = {
            let mut g = self.inner.mu.lock();
            g.closing = true;
            let st = ClientStatus {
                state: ConnectionState::Disconnected,
                ..ClientStatus::default()
            };
            g.status = st.clone();
            (st, self.inner.on_status.clone())
        };

        self.wait_status_callbacks().await;
        if let Some(cb) = cb {
            cb(st);
        }
    }

    /// Issues an OBS WebSocket v5 request and waits for its correlated response.
    pub async fn call(
        &self,
        request_type: &str,
        request_data: Option<Map<String, Value>>,
    ) -> Result<Map<String, Value>, ObsError> {
        self.call_with_timeout(request_type, request_data, DEFAULT_CALL_TIMEOUT)
            .await
    }

    /// Issues an OBS WebSocket v5 request with an explicit timeout.
    pub async fn call_with_timeout(
        &self,
        request_type: &str,
        request_data: Option<Map<String, Value>>,
        timeout: Duration,
    ) -> Result<Map<String, Value>, ObsError> {
        let req_id = format!(
            "req-{}",
            self.inner.req_counter.fetch_add(1, Ordering::Relaxed) + 1
        );
        let (tx, rx) = oneshot::channel();
        let writer = {
            let mut g = self.inner.mu.lock();
            let Some(conn) = &g.conn else {
                return Err(ObsError::NotConnected);
            };
            let writer = Arc::clone(&conn.writer);
            g.pending.insert(req_id.clone(), tx);
            writer
        };

        let send_res = {
            let mut sink = writer.lock().await;
            let payload = RequestPayload {
                request_type,
                request_id: &req_id,
                request_data: request_data.as_ref(),
            };
            send_envelope(&mut sink, OP_REQUEST, &payload).await
        };

        if let Err(e) = send_res {
            self.inner.mu.lock().pending.remove(&req_id);
            return Err(ObsError::Send {
                request_type: request_type.to_string(),
                message: e.to_string(),
            });
        }

        match tokio::time::timeout(timeout, rx).await {
            Ok(Ok(res)) => res,
            Ok(Err(_)) => Err(ObsError::ConnectionClosed(
                "response channel dropped".into(),
            )),
            Err(_) => {
                self.inner.mu.lock().pending.remove(&req_id);
                Err(ObsError::Timeout)
            }
        }
    }

    async fn read_loop(
        &self,
        mut stream: futures_util::stream::SplitStream<WsStream>,
        gen: u64,
        mut close_rx: watch::Receiver<bool>,
        drop_tx: watch::Sender<bool>,
    ) {
        let err_msg = loop {
            if *close_rx.borrow() {
                break None;
            }
            let next_env = tokio::select! {
                _ = close_rx.wait_for(|&c| c) => break None,
                env = recv_envelope(&mut stream) => env,
            };
            let env = match next_env {
                Ok(env) => env,
                Err(e) => break Some(e),
            };

            match env.op {
                OP_REQUEST_RESPONSE => {
                    let Ok(resp) = serde_json::from_value::<RequestResponsePayload>(env.d) else {
                        tracing::debug!("failed to decode OBS RequestResponse payload");
                        continue;
                    };
                    let res = if resp.request_status.result {
                        Ok(resp.response_data)
                    } else {
                        let comment = if resp.request_status.comment.is_empty() {
                            "request failed".to_string()
                        } else {
                            resp.request_status.comment
                        };
                        Err(ObsError::RequestFailed {
                            request_type: resp.request_type,
                            code: resp.request_status.code,
                            comment,
                        })
                    };
                    let waiter = self.inner.mu.lock().pending.remove(&resp.request_id);
                    if let Some(tx) = waiter {
                        let _ = tx.send(res);
                    }
                }
                OP_EVENT => {
                    let Ok(ev_payload) = serde_json::from_value::<EventPayload>(env.d) else {
                        tracing::debug!("failed to decode OBS Event payload");
                        continue;
                    };
                    if !ev_payload.event_type.is_empty() {
                        let ev = Event {
                            event_type: ev_payload.event_type,
                            data: ev_payload.event_data,
                        };
                        self.apply_event_state(&ev);
                        if let Some(cb) = self.inner.on_event.clone() {
                            tokio::spawn(async move {
                                cb(ev);
                            });
                        }
                    }
                }
                _ => {}
            }
        };

        if let Some(err) = err_msg {
            let (same_gen, manual, addr) = {
                let g = self.inner.mu.lock();
                (g.conn_gen == gen, g.manual_close, g.status.address.clone())
            };
            if same_gen {
                tracing::debug!(%addr, %err, "OBS WebSocket read loop ended");
                self.close_active_conn(manual, &err);
                if !manual {
                    self.set_status(ClientStatus {
                        state: ConnectionState::Error,
                        address: addr,
                        last_error: err,
                        ..ClientStatus::default()
                    });
                }
            }
        }

        let _ = drop_tx.send(true);
    }

    async fn stop_supervisor(&self) {
        let (cancel_tx, done_rx) = {
            let mut g = self.inner.mu.lock();
            (g.sup_cancel.take(), g.sup_done.take())
        };
        if let Some(tx) = cancel_tx {
            let _ = tx.send(true);
        }
        if let Some(mut rx) = done_rx {
            let _ = rx.wait_for(|&d| d).await;
        }
    }

    fn close_active_conn(&self, manual: bool, reason: &str) {
        let (conn, was_connected, closing, waiters) = {
            let mut g = self.inner.mu.lock();
            let conn = g.conn.take();
            g.manual_close = manual;
            let was_connected = g.status.state == ConnectionState::Connected;
            let closing = g.closing;
            let waiters: Vec<_> = g.pending.drain().map(|(_, tx)| tx).collect();
            (conn, was_connected, closing, waiters)
        };

        *self.inner.state.write() = ClientState::default();

        if let Some(conn) = conn {
            let _ = conn.close_tx.send(true);
            let writer = conn.writer;
            tokio::spawn(async move {
                let _ = writer.lock().await.close().await;
            });
        }

        for tx in waiters {
            let _ = tx.send(Err(ObsError::ConnectionClosed(reason.to_string())));
        }

        if was_connected && !closing {
            if let Some(cb) = self.inner.on_event.clone() {
                tokio::spawn(async move {
                    cb(Event {
                        event_type: "ObsDisconnected".to_string(),
                        data: Map::new(),
                    });
                });
            }
        }
    }

    fn set_error_status(&self, address: &str, err: &str) {
        self.set_status(ClientStatus {
            state: ConnectionState::Error,
            address: address.to_string(),
            last_error: err.to_string(),
            ..ClientStatus::default()
        });
    }

    fn set_status(&self, st: ClientStatus) {
        let cb = {
            let mut g = self.inner.mu.lock();
            g.status = st.clone();
            if g.closing {
                return;
            }
            let Some(cb) = self.inner.on_status.clone() else {
                return;
            };
            self.inner.status_inflight.fetch_add(1, Ordering::SeqCst);
            cb
        };

        let inner = Arc::clone(&self.inner);
        tokio::spawn(async move {
            cb(st);
            if inner.status_inflight.fetch_sub(1, Ordering::SeqCst) == 1 {
                inner.status_idle.notify_waiters();
            }
        });
    }

    async fn wait_status_callbacks(&self) {
        loop {
            let notified = self.inner.status_idle.notified();
            if self.inner.status_inflight.load(Ordering::SeqCst) == 0 {
                return;
            }
            notified.await;
        }
    }
}
