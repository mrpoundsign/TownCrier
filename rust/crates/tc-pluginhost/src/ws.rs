//! Host-managed outbound WebSocket hub for sandboxed WASM and Native plugins.
//!
//! Ported from Go `internal/pluginhost/ws.go`.

use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::thread;
use std::time::Duration;

use futures_util::{SinkExt, StreamExt};
use parking_lot::Mutex;
use tc_proto::plugin::v1 as pb;
use tokio::sync::mpsc;
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::http::header::{HeaderName, HeaderValue};
use tokio_tungstenite::tungstenite::Message;
use url::Url;

use crate::http::{io_runtime, is_ws_allowed};
use crate::manager::PluginEntry;
use crate::types::CancelToken;

pub(crate) const MAX_WS_CONNS_PER_PLUGIN: usize = 8;
pub(crate) const WS_DIAL_TIMEOUT: Duration = Duration::from_secs(10);
pub(crate) const WS_WRITE_TIMEOUT: Duration = Duration::from_secs(5);
pub(crate) const MAX_WS_MESSAGE_BYTES: usize = 2 * 1024 * 1024;
pub(crate) const WS_EVENT_QUEUE_SIZE: usize = 128;

enum OutboundFrame {
    Text(String),
    Binary(Vec<u8>),
    Close,
}

struct WsConnHandle {
    id: String,
    gen: u64,
    user_closed: AtomicBool,
    replaced: AtomicBool,
    out_tx: Mutex<Option<mpsc::Sender<OutboundFrame>>>,
    abort_tx: Mutex<Option<tokio::sync::oneshot::Sender<()>>>,
}

impl WsConnHandle {
    fn abort(&self) {
        if let Some(tx) = self.abort_tx.lock().take() {
            let _ = tx.send(());
        }
        if let Some(out) = self.out_tx.lock().take() {
            let _ = out.try_send(OutboundFrame::Close);
        }
    }
}

struct WsHubState {
    started: bool,
    closed: bool,
    next_gen: u64,
    conns: HashMap<String, Arc<WsConnHandle>>,
    event_tx: Option<mpsc::Sender<pb::WsEvent>>,
    disp_join: Option<thread::JoinHandle<()>>,
    sock_tasks: Vec<tokio::task::JoinHandle<()>>,
}

/// Manages outbound WebSocket connections and ordered event dispatch for a single plugin.
pub(crate) struct WsHub {
    state: Mutex<WsHubState>,
}

impl WsHub {
    pub(crate) fn new() -> Self {
        Self {
            state: Mutex::new(WsHubState {
                started: false,
                closed: false,
                next_gen: 0,
                conns: HashMap::new(),
                event_tx: None,
                disp_join: None,
                sock_tasks: Vec::new(),
            }),
        }
    }

    pub(crate) fn start(&self, entry: Arc<PluginEntry>) {
        let mut st = self.state.lock();
        if st.started || st.closed {
            return;
        }
        st.started = true;
        let (tx, mut rx) = mpsc::channel::<pb::WsEvent>(WS_EVENT_QUEUE_SIZE);
        st.event_tx = Some(tx);

        let entry_weak = Arc::downgrade(&entry);
        let join = thread::Builder::new()
            .name("tc-plugin-ws-disp".into())
            .spawn(move || {
                while let Some(ev) = rx.blocking_recv() {
                    let Some(ent) = entry_weak.upgrade() else {
                        break;
                    };
                    let be = ent.backend();
                    let Some(be) = be else {
                        continue;
                    };
                    let res = be.dispatch(
                        &CancelToken::new(),
                        pb::HostEnvelope {
                            request_id: 0,
                            payload: Some(pb::host_envelope::Payload::OnWsEvent(
                                pb::OnWsEventRequest { event: Some(ev) },
                            )),
                        },
                    );
                    if let Err(err) = res {
                        ent.logs.append(&format!("ws event dispatch error: {err}"));
                    }
                }
            })
            .ok();
        st.disp_join = join;
    }

    pub(crate) fn stop(&self) {
        let (handles, tasks) = {
            let mut st = self.state.lock();
            st.closed = true;
            st.event_tx.take();
            let handles: Vec<Arc<WsConnHandle>> = st.conns.drain().map(|(_, h)| h).collect();
            let tasks = std::mem::take(&mut st.sock_tasks);
            (handles, tasks)
        };

        for h in handles {
            h.user_closed.store(true, Ordering::SeqCst);
            h.abort();
        }
        for t in tasks {
            io_runtime().block_on(async {
                let _ = tokio::time::timeout(Duration::from_secs(2), t).await;
            });
        }
    }

    pub(crate) fn wait(&self) {
        let join = self.state.lock().disp_join.take();
        if let Some(j) = join {
            let _ = j.join();
        }
    }

    fn enqueue_event(&self, ev: pb::WsEvent) {
        let tx = {
            let st = self.state.lock();
            if st.closed {
                return;
            }
            st.event_tx.clone()
        };
        if let Some(tx) = tx {
            let _ = tx.try_send(ev);
        }
    }

    fn remove_if_current(&self, conn_id: &str, gen: u64) {
        let mut st = self.state.lock();
        if let Some(cur) = st.conns.get(conn_id) {
            if cur.gen == gen {
                st.conns.remove(conn_id);
            }
        }
    }

    pub(crate) fn connect(
        self: &Arc<Self>,
        allowed_hosts: &[String],
        enforce_allowlist: bool,
        req: Option<&pb::WsConnectRequest>,
    ) -> Option<pb::ApiError> {
        let Some(req) = req else {
            return Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "missing ws_connect payload".into(),
                ..Default::default()
            });
        };
        let conn_id = req.conn_id.trim();
        if conn_id.is_empty() {
            return Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "ws_connect requires a non-empty conn_id".into(),
                ..Default::default()
            });
        }
        let raw_url = req.url.trim();
        if raw_url.is_empty() {
            return Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "ws_connect requires a non-empty url".into(),
                ..Default::default()
            });
        }
        let parsed = match Url::parse(raw_url) {
            Ok(u) => u,
            Err(e) => {
                return Some(pb::ApiError {
                    code: pb::ErrorCode::InvalidArgument as i32,
                    message: format!("invalid websocket URL {raw_url:?}: {e}"),
                    ..Default::default()
                });
            }
        };
        let scheme = parsed.scheme().to_ascii_lowercase();
        if scheme != "ws" && scheme != "wss" {
            return Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: format!(
                    "websocket URL must use ws:// or wss:// scheme (got {:?})",
                    parsed.scheme()
                ),
                ..Default::default()
            });
        }
        if parsed.host_str().is_none()
            || !parsed.username().is_empty()
            || parsed.password().is_some()
        {
            return Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: format!("invalid websocket host in {raw_url:?}"),
                ..Default::default()
            });
        }
        if enforce_allowlist && !is_ws_allowed(raw_url, allowed_hosts) {
            return Some(pb::ApiError {
                code: pb::ErrorCode::PermissionDenied as i32,
                message: format!(
                    "WebSocket connection to {raw_url:?} blocked by plugin allowed_hosts sandbox"
                ),
                detail: "Declare matching hosts in manifest.permissions.allowed_hosts".into(),
                ..Default::default()
            });
        }

        let mut ws_req = match raw_url.into_client_request() {
            Ok(r) => r,
            Err(e) => {
                return Some(pb::ApiError {
                    code: pb::ErrorCode::InvalidArgument as i32,
                    message: format!("invalid websocket configuration: {e}"),
                    ..Default::default()
                });
            }
        };
        for (k, v) in &req.headers {
            if let (Ok(name), Ok(val)) = (
                HeaderName::from_bytes(k.as_bytes()),
                HeaderValue::from_str(v),
            ) {
                ws_req.headers_mut().insert(name, val);
            }
        }
        if !req.subprotocols.is_empty() {
            let joined = req.subprotocols.join(", ");
            if let Ok(val) = HeaderValue::from_str(&joined) {
                ws_req.headers_mut().insert("sec-websocket-protocol", val);
            }
        }

        let (abort_tx, abort_rx) = tokio::sync::oneshot::channel::<()>();

        let (handle, prev) = {
            let mut st = self.state.lock();
            if st.closed {
                return Some(pb::ApiError {
                    code: pb::ErrorCode::HostNotReady as i32,
                    message: "plugin websocket hub is closed".into(),
                    ..Default::default()
                });
            }
            let replacing = st.conns.contains_key(conn_id);
            if !replacing && st.conns.len() >= MAX_WS_CONNS_PER_PLUGIN {
                return Some(pb::ApiError {
                    code: pb::ErrorCode::RateLimited as i32,
                    message: format!(
                        "plugin websocket connection limit ({MAX_WS_CONNS_PER_PLUGIN}) exceeded"
                    ),
                    ..Default::default()
                });
            }
            st.next_gen += 1;
            let gen = st.next_gen;
            let handle = Arc::new(WsConnHandle {
                id: conn_id.to_string(),
                gen,
                user_closed: AtomicBool::new(false),
                replaced: AtomicBool::new(false),
                out_tx: Mutex::new(None),
                abort_tx: Mutex::new(Some(abort_tx)),
            });
            let prev = st.conns.insert(conn_id.to_string(), Arc::clone(&handle));
            if let Some(ref p) = prev {
                p.replaced.store(true, Ordering::SeqCst);
            }
            (handle, prev)
        };

        if let Some(p) = prev {
            p.abort();
        }

        let hub = Arc::clone(self);
        let task = io_runtime().spawn(async move {
            hub.run_conn(handle, ws_req, abort_rx).await;
        });

        let mut st = self.state.lock();
        if st.closed {
            task.abort();
        } else {
            st.sock_tasks.retain(|t| !t.is_finished());
            st.sock_tasks.push(task);
        }

        None
    }

    async fn run_conn(
        self: Arc<Self>,
        handle: Arc<WsConnHandle>,
        ws_req: tokio_tungstenite::tungstenite::http::Request<()>,
        mut abort_rx: tokio::sync::oneshot::Receiver<()>,
    ) {
        let mut ws_cfg = tokio_tungstenite::tungstenite::protocol::WebSocketConfig::default();
        ws_cfg.max_message_size = Some(MAX_WS_MESSAGE_BYTES);
        ws_cfg.max_frame_size = Some(MAX_WS_MESSAGE_BYTES);

        let connect_res = tokio::select! {
            _ = &mut abort_rx => {
                self.remove_if_current(&handle.id, handle.gen);
                return;
            }
            res = tokio::time::timeout(
                WS_DIAL_TIMEOUT,
                tokio_tungstenite::connect_async_with_config(ws_req, Some(ws_cfg), false),
            ) => res,
        };

        let ws_stream = match connect_res {
            Ok(Ok((stream, _))) => stream,
            Ok(Err(e)) => {
                self.remove_if_current(&handle.id, handle.gen);
                if !handle.user_closed.load(Ordering::SeqCst)
                    && !handle.replaced.load(Ordering::SeqCst)
                {
                    self.enqueue_event(pb::WsEvent {
                        conn_id: handle.id.clone(),
                        kind: pb::WsEventKind::Error as i32,
                        error: e.to_string(),
                        ..Default::default()
                    });
                    self.enqueue_event(pb::WsEvent {
                        conn_id: handle.id.clone(),
                        kind: pb::WsEventKind::Closed as i32,
                        ..Default::default()
                    });
                }
                return;
            }
            Err(_) => {
                self.remove_if_current(&handle.id, handle.gen);
                if !handle.user_closed.load(Ordering::SeqCst)
                    && !handle.replaced.load(Ordering::SeqCst)
                {
                    self.enqueue_event(pb::WsEvent {
                        conn_id: handle.id.clone(),
                        kind: pb::WsEventKind::Error as i32,
                        error: "websocket dial timeout".into(),
                        ..Default::default()
                    });
                    self.enqueue_event(pb::WsEvent {
                        conn_id: handle.id.clone(),
                        kind: pb::WsEventKind::Closed as i32,
                        ..Default::default()
                    });
                }
                return;
            }
        };

        if handle.user_closed.load(Ordering::SeqCst) || handle.replaced.load(Ordering::SeqCst) {
            self.remove_if_current(&handle.id, handle.gen);
            return;
        }

        let (mut sink, mut stream) = ws_stream.split();
        let (out_tx, mut out_rx) = mpsc::channel::<OutboundFrame>(64);
        *handle.out_tx.lock() = Some(out_tx);

        self.enqueue_event(pb::WsEvent {
            conn_id: handle.id.clone(),
            kind: pb::WsEventKind::Open as i32,
            ..Default::default()
        });

        let mut close_err: Option<String> = None;
        loop {
            tokio::select! {
                _ = &mut abort_rx => {
                    let _ = tokio::time::timeout(WS_WRITE_TIMEOUT, sink.close()).await;
                    break;
                }
                out_msg = out_rx.recv() => {
                    match out_msg {
                        Some(OutboundFrame::Text(t)) => {
                            let res = tokio::time::timeout(WS_WRITE_TIMEOUT, sink.send(Message::Text(t.into()))).await;
                            if !matches!(res, Ok(Ok(()))) {
                                close_err = Some("websocket write failed".into());
                                break;
                            }
                        }
                        Some(OutboundFrame::Binary(b)) => {
                            let res = tokio::time::timeout(WS_WRITE_TIMEOUT, sink.send(Message::Binary(b.into()))).await;
                            if !matches!(res, Ok(Ok(()))) {
                                close_err = Some("websocket write failed".into());
                                break;
                            }
                        }
                        Some(OutboundFrame::Close) | None => {
                            let _ = tokio::time::timeout(WS_WRITE_TIMEOUT, sink.close()).await;
                            break;
                        }
                    }
                }
                in_msg = stream.next() => {
                    match in_msg {
                        Some(Ok(Message::Text(t))) => {
                            self.enqueue_event(pb::WsEvent {
                                conn_id: handle.id.clone(),
                                kind: pb::WsEventKind::Message as i32,
                                text: t.to_string(),
                                is_binary: false,
                                ..Default::default()
                            });
                        }
                        Some(Ok(Message::Binary(b))) => {
                            self.enqueue_event(pb::WsEvent {
                                conn_id: handle.id.clone(),
                                kind: pb::WsEventKind::Message as i32,
                                binary: b.to_vec(),
                                is_binary: true,
                                ..Default::default()
                            });
                        }
                        Some(Ok(Message::Close(_))) | None => break,
                        Some(Ok(Message::Ping(p))) => {
                            let _ = tokio::time::timeout(WS_WRITE_TIMEOUT, sink.send(Message::Pong(p))).await;
                        }
                        Some(Ok(Message::Pong(_))) | Some(Ok(Message::Frame(_))) => {}
                        Some(Err(e)) => {
                            close_err = Some(e.to_string());
                            break;
                        }
                    }
                }
            }
        }

        handle.out_tx.lock().take();
        self.remove_if_current(&handle.id, handle.gen);

        if !handle.user_closed.load(Ordering::SeqCst) && !handle.replaced.load(Ordering::SeqCst) {
            if let Some(err_msg) = close_err {
                self.enqueue_event(pb::WsEvent {
                    conn_id: handle.id.clone(),
                    kind: pb::WsEventKind::Error as i32,
                    error: err_msg,
                    ..Default::default()
                });
            }
            self.enqueue_event(pb::WsEvent {
                conn_id: handle.id.clone(),
                kind: pb::WsEventKind::Closed as i32,
                ..Default::default()
            });
        }
    }

    pub(crate) fn send(&self, req: Option<&pb::WsSendRequest>) -> Option<pb::ApiError> {
        let Some(req) = req.filter(|r| !r.conn_id.trim().is_empty()) else {
            return Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "ws_send requires a non-empty conn_id".into(),
                ..Default::default()
            });
        };
        let conn_id = req.conn_id.trim();
        let payload_len = if req.is_binary {
            req.binary.len()
        } else {
            req.text.len()
        };
        if payload_len > MAX_WS_MESSAGE_BYTES {
            return Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: format!(
                    "websocket payload size {payload_len} exceeds {MAX_WS_MESSAGE_BYTES} byte limit"
                ),
                ..Default::default()
            });
        }

        let handle = self.state.lock().conns.get(conn_id).cloned();
        let Some(handle) = handle else {
            return Some(pb::ApiError {
                code: pb::ErrorCode::NotFound as i32,
                message: format!("websocket connection {conn_id:?} is not active"),
                ..Default::default()
            });
        };
        let out_tx = handle.out_tx.lock().clone();
        let Some(out_tx) = out_tx else {
            return Some(pb::ApiError {
                code: pb::ErrorCode::HostNotReady as i32,
                message: format!("websocket connection {conn_id:?} is still connecting"),
                ..Default::default()
            });
        };
        let frame = if req.is_binary {
            OutboundFrame::Binary(req.binary.clone())
        } else {
            OutboundFrame::Text(req.text.clone())
        };
        if let Err(e) = out_tx.try_send(frame) {
            return Some(pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: format!("websocket send failed: {e}"),
                ..Default::default()
            });
        }
        None
    }

    pub(crate) fn close_conn(&self, req: Option<&pb::WsCloseRequest>) -> Option<pb::ApiError> {
        let Some(req) = req.filter(|r| !r.conn_id.trim().is_empty()) else {
            return Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "ws_close requires a non-empty conn_id".into(),
                ..Default::default()
            });
        };
        let conn_id = req.conn_id.trim();
        let handle = self.state.lock().conns.remove(conn_id);
        if let Some(h) = handle {
            h.user_closed.store(true, Ordering::SeqCst);
            h.abort();
        }
        None
    }
}
