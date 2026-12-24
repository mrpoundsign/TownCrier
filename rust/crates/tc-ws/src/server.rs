//! Dual-mode (binary Protobuf + JSON text) WebSocket control server, HTTP REST API,
//! CORS/Origin hardening, loopback-only diagnostic guards, and SSE broadcast hub.
//!
//! Ported from Go `internal/ws/server.go`.

use std::collections::{BTreeMap, HashMap};
use std::net::SocketAddr;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::body::Bytes;
use axum::extract::ws::{Message as WsMessage, WebSocket, WebSocketUpgrade};
use axum::extract::{ConnectInfo, Request, State};
use axum::http::{header, HeaderMap, HeaderValue, Method, StatusCode, Uri};
use axum::middleware::{self, Next};
use axum::response::{IntoResponse, Response};
use axum::routing::{any, get};
use axum::Router;
use futures_util::{SinkExt, StreamExt};
use parking_lot::{Mutex, RwLock};
use prost::Message;
use serde::Deserialize;
use serde_json::Value;
use tc_config::{
    normalize_overlay_mode, normalize_tts_output_mode, PluginOverlayStyle, DEFAULT_WEBSOCKET_HOST,
    DEFAULT_WEBSOCKET_PORT, TTS_MODE_ALWAYS_OFF, TTS_MODE_ALWAYS_ON, TTS_MODE_AUTO_IDLE,
};
use tc_netguard as netguard;
use tc_proto::control::v1::{
    client_envelope, server_envelope, ClientEnvelope, CycleTtsModeCommand, GetStateCommand,
    PanicAction, PanicCommand, QueueAction, QueueActionCommand, ServerEnvelope, SetTtsModeCommand,
    SetVolumeCommand, SpeakCommand, SpeechEvent, StateSnapshot, TtsOutputMode,
};
use tc_proto::protojson::{
    client_envelope_from_json_bytes, server_envelope_to_json_bytes, speak_command_from_json_bytes,
};
use thiserror::Error;
use tokio::net::TcpListener;
use tokio::sync::{mpsc, watch};
use tokio::task::JoinHandle;
use tower::ServiceExt;

use crate::actions_api::{
    handle_http_list_actions, handle_http_run_bot_action, handle_http_run_plugin_action,
    ActionProvider,
};
use crate::netutil::{
    is_loopback_host, is_loopback_remote_addr, is_wildcard_host, join_host_port, normalize_host,
    query_param,
};
use crate::overlay::{
    handle_api_overlay_avatar, handle_api_overlay_chat, handle_api_overlay_events,
    handle_api_overlay_stream, handle_api_overlay_style, handle_overlay_chat,
    handle_overlay_designer, handle_overlay_preview, handle_overlay_tts, handle_overlay_unified,
    resolve_host_theme_vars, AvatarProvider, OverlayProvider, OverlayStreamEvent,
    OverlayStyleProvider, PluginOverlayEvent, TikTokLikesUpdate, UnifiedLayoutProvider,
};
use crate::overlay_assets::handle_overlay_asset;
use crate::overlay_subtitles::{
    handle_api_overlay_subtitles, handle_api_overlay_subtitles_stream, handle_overlay_subtitles,
    SubtitleEvent, SubtitlesOverlayProvider, SubtitlesStyleProvider,
};
use crate::plugin_overlay::{
    handle_plugin_routes, PluginOverlayProvider, PluginOverlayStyleEvent,
    PluginOverlayWidgetProvider,
};

const MAX_WS_PAYLOAD_BYTES: usize = 1 << 20; // 1 MiB per WebSocket frame
const MAX_PLUGIN_CACHED_EVENTS: usize = 32;

/// Errors returned by `Server::start`.
#[derive(Debug, Error)]
pub enum WsError {
    #[error("websocket control server already running")]
    AlreadyRunning,
    #[error("listen {addr}: {source}")]
    Listen {
        addr: String,
        #[source]
        source: std::io::Error,
    },
}

/// Custom TTS synthesis command from a WebSocket or HTTP client.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct SpeakRequest {
    pub text: String,
    pub voice_id: String,
    pub speed: f32,
    pub pitch: f32,
    pub has_pitch: bool,
    pub priority: i32,
    pub username: String,
    pub output_id: String,
}

/// Core operations exposed by the application session to the control server.
///
/// Optional extension providers (actions, overlays, subtitles, plugin overlays) mirror Go's
/// interface assertions via default methods returning `None`.
pub trait Controller: Send + Sync + 'static {
    fn snapshot_state(&self) -> StateSnapshot;
    fn set_control_tts_mode(&self, mode: &str, idle_timeout_sec: Option<i32>)
        -> Result<(), String>;
    fn cycle_control_tts_mode(&self) -> String;
    fn speak_custom(&self, req: SpeakRequest) -> Result<(), String>;
    fn execute_panic_action(&self, action: PanicAction) -> Result<(), String>;
    fn execute_queue_action(&self, action: QueueAction) -> Result<(), String>;
    fn adjust_volume(&self, volume: Option<f32>, delta: Option<f32>) -> Result<(), String>;

    fn as_action_provider(&self) -> Option<&dyn ActionProvider> {
        None
    }
    fn as_overlay_provider(&self) -> Option<&dyn OverlayProvider> {
        None
    }
    fn as_overlay_style_provider(&self) -> Option<&dyn OverlayStyleProvider> {
        None
    }
    fn as_unified_layout_provider(&self) -> Option<&dyn UnifiedLayoutProvider> {
        None
    }
    fn as_avatar_provider(&self) -> Option<&dyn AvatarProvider> {
        None
    }
    fn as_subtitles_overlay_provider(&self) -> Option<&dyn SubtitlesOverlayProvider> {
        None
    }
    fn as_subtitles_style_provider(&self) -> Option<&dyn SubtitlesStyleProvider> {
        None
    }
    fn as_plugin_overlay_provider(&self) -> Option<&dyn PluginOverlayProvider> {
        None
    }
    fn as_plugin_overlay_widget_provider(&self) -> Option<&dyn PluginOverlayWidgetProvider> {
        None
    }
}

/// Converts a config TTS output mode string to its Protobuf enum value.
pub fn mode_to_proto(mode: &str) -> TtsOutputMode {
    match normalize_tts_output_mode(mode) {
        TTS_MODE_AUTO_IDLE => TtsOutputMode::AutoIdle,
        TTS_MODE_ALWAYS_OFF => TtsOutputMode::AlwaysOff,
        _ => TtsOutputMode::AlwaysOn,
    }
}

/// Converts a Protobuf `TtsOutputMode` enum value to its canonical config string.
pub fn proto_to_mode(mode: TtsOutputMode) -> &'static str {
    match mode {
        TtsOutputMode::AutoIdle => TTS_MODE_AUTO_IDLE,
        TtsOutputMode::AlwaysOff => TTS_MODE_ALWAYS_OFF,
        _ => TTS_MODE_ALWAYS_ON,
    }
}

/// Constant-time byte-slice comparison for auth tokens.
fn constant_time_eq(a: &str, b: &str) -> bool {
    let ab = a.as_bytes();
    let bb = b.as_bytes();
    let max_len = ab.len().max(bb.len());
    let mut diff = ab.len() ^ bb.len();
    for i in 0..max_len {
        let x = ab.get(i).copied().unwrap_or(0);
        let y = bb.get(i).copied().unwrap_or(0);
        diff |= (x ^ y) as usize;
    }
    diff == 0
}

struct WsClientHandle {
    binary: AtomicBool,
    tx: mpsc::Sender<WsMessage>,
}

impl WsClientHandle {
    fn send_envelope(&self, env: &ServerEnvelope) {
        let use_binary = self.binary.load(Ordering::Relaxed);
        self.send_envelope_formatted(env, use_binary);
    }

    fn send_envelope_formatted(&self, env: &ServerEnvelope, use_binary: bool) {
        let msg = if use_binary {
            WsMessage::Binary(env.encode_to_vec().into())
        } else {
            match server_envelope_to_json_bytes(env) {
                Ok(bytes) => match String::from_utf8(bytes) {
                    Ok(s) => WsMessage::Text(s.into()),
                    Err(_) => return,
                },
                Err(_) => return,
            }
        };
        let _ = self.tx.try_send(msg);
    }
}

struct ServerState {
    host: String,
    port: u16,
    auth_token: String,
    control_enabled: bool,
    tts_overlay_enabled: bool,
    chat_overlay_enabled: bool,
    overlay_mode: String,
    subtitles_overlay_enabled: bool,
    overlay_designer_enabled: bool,
    running: bool,
    loopback_bound: bool,
    last_start_err: String,
    stop_tx: Option<watch::Sender<bool>>,
    stop_rx: Option<watch::Receiver<bool>>,
    tasks: Vec<JoinHandle<()>>,
    clients: HashMap<u64, Arc<WsClientHandle>>,
    client_seq: u64,
    sb_router: Option<Router>,
}

#[derive(Default)]
struct OverlaySubs {
    overlay_subs: HashMap<u64, mpsc::Sender<OverlayStreamEvent>>,
    overlay_sub_seq: u64,
    subtitle_subs: HashMap<u64, mpsc::Sender<SubtitleEvent>>,
    subtitle_sub_seq: u64,
    plugin_last_events: HashMap<String, HashMap<String, PluginOverlayEvent>>,
}

struct ServerInner {
    ctrl: Arc<dyn Controller>,
    state: RwLock<ServerState>,
    overlay_subs: Mutex<OverlaySubs>,
}

/// Dual-mode WebSocket & HTTP control server and OBS overlay host.
///
/// Cloning `Server` is cheap (wraps an `Arc`).
#[derive(Clone)]
pub struct Server {
    inner: Arc<ServerInner>,
}

impl Server {
    /// Creates a new WebSocket & HTTP control server bound to `ctrl`.
    pub fn new(ctrl: Arc<dyn Controller>) -> Self {
        Self {
            inner: Arc::new(ServerInner {
                ctrl,
                state: RwLock::new(ServerState {
                    host: DEFAULT_WEBSOCKET_HOST.to_string(),
                    port: DEFAULT_WEBSOCKET_PORT as u16,
                    auth_token: String::new(),
                    control_enabled: true,
                    tts_overlay_enabled: true,
                    chat_overlay_enabled: true,
                    overlay_mode: "unified".to_string(),
                    subtitles_overlay_enabled: true,
                    overlay_designer_enabled: false,
                    running: false,
                    loopback_bound: false,
                    last_start_err: String::new(),
                    stop_tx: None,
                    stop_rx: None,
                    tasks: Vec::new(),
                    clients: HashMap::new(),
                    client_seq: 0,
                    sb_router: None,
                }),
                overlay_subs: Mutex::new(OverlaySubs::default()),
            }),
        }
    }

    pub(crate) fn ctrl(&self) -> &dyn Controller {
        self.inner.ctrl.as_ref()
    }

    pub(crate) fn stop_receiver(&self) -> watch::Receiver<bool> {
        let st = self.inner.state.read();
        if let Some(rx) = &st.stop_rx {
            rx.clone()
        } else {
            let (_tx, rx) = watch::channel(true);
            rx
        }
    }

    #[cfg(test)]
    pub(crate) fn is_stopped_for_sse(&self) -> bool {
        *self.stop_receiver().borrow()
    }

    pub(crate) fn add_overlay_stream_tx(&self, tx: mpsc::Sender<OverlayStreamEvent>) -> u64 {
        let mut subs = self.inner.overlay_subs.lock();
        subs.overlay_sub_seq += 1;
        let id = subs.overlay_sub_seq;
        subs.overlay_subs.insert(id, tx);
        id
    }

    pub(crate) fn remove_overlay_stream_tx(&self, id: u64) {
        self.inner.overlay_subs.lock().overlay_subs.remove(&id);
    }

    pub(crate) fn add_subtitle_stream_tx(&self, tx: mpsc::Sender<SubtitleEvent>) -> u64 {
        let mut subs = self.inner.overlay_subs.lock();
        subs.subtitle_sub_seq += 1;
        let id = subs.subtitle_sub_seq;
        subs.subtitle_subs.insert(id, tx);
        id
    }

    pub(crate) fn remove_subtitle_stream_tx(&self, id: u64) {
        self.inner.overlay_subs.lock().subtitle_subs.remove(&id);
    }

    /// Notifies all connected SSE and WebSocket clients to reload their snapshot and style.
    pub fn broadcast_overlay_reload(&self) {
        {
            let mut subs = self.inner.overlay_subs.lock();
            let ev = OverlayStreamEvent {
                kind: "reload".to_string(),
                ..Default::default()
            };
            subs.overlay_subs.retain(|_, tx| !tx.is_closed());
            for tx in subs.overlay_subs.values() {
                let _ = tx.try_send(ev.clone());
            }
            let sub_ev = SubtitleEvent {
                kind: "reload".to_string(),
                ..Default::default()
            };
            subs.subtitle_subs.retain(|_, tx| !tx.is_closed());
            for tx in subs.subtitle_subs.values() {
                let _ = tx.try_send(sub_ev.clone());
            }
        }
        self.broadcast_state();
    }

    /// Notifies connected `/api/overlay/stream` SSE clients that the active chat session changed.
    pub fn broadcast_overlay_chat_reload(&self, session_id: i64) {
        let mut subs = self.inner.overlay_subs.lock();
        let ev = OverlayStreamEvent {
            kind: "chat_reload".to_string(),
            session_id,
            ..Default::default()
        };
        subs.overlay_subs.retain(|_, tx| !tx.is_closed());
        for tx in subs.overlay_subs.values() {
            let _ = tx.try_send(ev.clone());
        }
    }

    /// Pushes an updated live TikTok stream like count to `/api/overlay/stream` SSE clients.
    pub fn broadcast_overlay_tiktok_likes(&self, channel: &str, total: i32) {
        let mut subs = self.inner.overlay_subs.lock();
        let ev = OverlayStreamEvent {
            kind: "tiktok_likes".to_string(),
            tiktok_likes: Some(TikTokLikesUpdate {
                channel: channel.trim().to_string(),
                total: total.max(0),
            }),
            ..Default::default()
        };
        subs.overlay_subs.retain(|_, tx| !tx.is_closed());
        for tx in subs.overlay_subs.values() {
            let _ = tx.try_send(ev.clone());
        }
    }

    /// Pushes a real-time multi-language voice subtitle event to `/api/overlay/subtitles/stream`.
    pub fn broadcast_subtitle_event(&self, ev: SubtitleEvent) {
        let mut subs = self.inner.overlay_subs.lock();
        subs.subtitle_subs.retain(|_, tx| !tx.is_closed());
        for tx in subs.subtitle_subs.values() {
            let _ = tx.try_send(ev.clone());
        }
    }

    /// Pushes a plugin overlay event to SSE subscribers and caches the latest payload per event name.
    pub fn broadcast_plugin_event(&self, plugin_uuid: &str, event_name: &str, json_payload: &str) {
        let plugin_uuid = plugin_uuid.trim().to_string();
        let event_name = event_name.trim().to_string();
        let trimmed = json_payload.trim();
        let payload = if trimmed.is_empty() {
            None
        } else if let Ok(v) = serde_json::from_str::<Value>(trimmed) {
            Some(v)
        } else {
            Some(Value::String(trimmed.to_string()))
        };

        let plugin_ev = PluginOverlayEvent {
            plugin_uuid: plugin_uuid.clone(),
            event_name: event_name.clone(),
            payload,
        };
        let ev = OverlayStreamEvent {
            kind: "plugin".to_string(),
            plugin: Some(plugin_ev.clone()),
            ..Default::default()
        };

        let mut subs = self.inner.overlay_subs.lock();
        if !plugin_uuid.is_empty() {
            let per_plugin = subs.plugin_last_events.entry(plugin_uuid).or_default();
            if per_plugin.contains_key(&event_name) || per_plugin.len() < MAX_PLUGIN_CACHED_EVENTS {
                per_plugin.insert(event_name, plugin_ev);
            }
        }
        subs.overlay_subs.retain(|_, tx| !tx.is_closed());
        for tx in subs.overlay_subs.values() {
            let _ = tx.try_send(ev.clone());
        }
    }

    /// Pushes updated Designer styling and resolved host theme CSS variables to plugin overlay SSE subscribers.
    pub fn broadcast_plugin_style(
        &self,
        plugin_uuid: &str,
        widget_id: &str,
        style: PluginOverlayStyle,
        host_theme: BTreeMap<String, String>,
    ) {
        let ev = OverlayStreamEvent {
            kind: "plugin_style".to_string(),
            plugin_style: Some(PluginOverlayStyleEvent {
                plugin_uuid: plugin_uuid.trim().to_string(),
                widget_id: widget_id.trim().to_string(),
                style,
                host_theme,
            }),
            ..Default::default()
        };
        let mut subs = self.inner.overlay_subs.lock();
        subs.overlay_subs.retain(|_, tx| !tx.is_closed());
        for tx in subs.overlay_subs.values() {
            let _ = tx.try_send(ev.clone());
        }
    }

    pub(crate) fn snapshot_plugin_events(&self, plugin_uuid: &str) -> Vec<PluginOverlayEvent> {
        let subs = self.inner.overlay_subs.lock();
        let Some(per_plugin) = subs.plugin_last_events.get(plugin_uuid.trim()) else {
            return Vec::new();
        };
        let mut out: Vec<PluginOverlayEvent> = per_plugin.values().cloned().collect();
        out.sort_by(|a, b| a.event_name.cmp(&b.event_name));
        out
    }

    pub(crate) fn resolved_host_theme(&self) -> BTreeMap<String, String> {
        let style_json = self
            .inner
            .ctrl
            .as_overlay_style_provider()
            .map(|p| p.get_overlay_style().style_json)
            .unwrap_or_default();
        resolve_host_theme_vars(&style_json)
    }

    fn has_active_plugin_widgets(&self) -> bool {
        self.inner
            .ctrl
            .as_plugin_overlay_widget_provider()
            .is_some_and(|p| !p.list_plugin_overlay_widgets().is_empty())
    }

    pub(crate) fn has_any_overlay_enabled(&self) -> bool {
        self.is_tts_overlay_enabled()
            || self.is_chat_overlay_enabled()
            || self.is_subtitles_overlay_enabled()
            || self.has_active_plugin_widgets()
    }

    /// Dynamically switches between `"unified"` and `"individual"` overlay modes.
    pub fn set_overlay_mode(&self, mode: &str) {
        self.inner.state.write().overlay_mode = normalize_overlay_mode(mode).to_string();
    }

    /// Returns the active overlay mode (`"unified"` or `"individual"`).
    pub fn overlay_mode(&self) -> &'static str {
        normalize_overlay_mode(&self.inner.state.read().overlay_mode)
    }

    /// Dynamically enables or disables `/overlay/subtitles` routes.
    pub fn set_subtitles_overlay_enabled(&self, enabled: bool) {
        self.inner.state.write().subtitles_overlay_enabled = enabled;
    }

    /// Reports whether `/overlay/subtitles` routes are currently enabled.
    pub fn is_subtitles_overlay_enabled(&self) -> bool {
        self.inner.state.read().subtitles_overlay_enabled
    }

    /// Dynamically enables or disables the opt-in legacy `/overlay/designer` route.
    pub fn set_overlay_designer_enabled(&self, enabled: bool) {
        self.inner.state.write().overlay_designer_enabled = enabled;
    }

    /// Reports whether `/overlay/designer` is currently enabled.
    pub fn is_overlay_designer_enabled(&self) -> bool {
        self.inner.state.read().overlay_designer_enabled
    }

    /// Dynamically updates which HTTP/WebSocket route groups are enabled.
    pub fn set_features(
        &self,
        control_enabled: bool,
        tts_overlay_enabled: bool,
        chat_overlay_enabled: bool,
    ) {
        let mut st = self.inner.state.write();
        st.control_enabled = control_enabled;
        st.tts_overlay_enabled = tts_overlay_enabled;
        st.chat_overlay_enabled = chat_overlay_enabled;
    }

    /// Returns `(control_enabled, tts_overlay_enabled, chat_overlay_enabled)`.
    pub fn features(&self) -> (bool, bool, bool) {
        let st = self.inner.state.read();
        (
            st.control_enabled,
            st.tts_overlay_enabled,
            st.chat_overlay_enabled,
        )
    }

    /// Updates the shared bearer/query authentication token at runtime.
    pub fn set_auth_token(&self, token: &str) {
        self.inner.state.write().auth_token = token.trim().to_string();
    }

    /// Registers an optional `axum::Router` mounted at `/sb-ws` (e.g. `tc_compat_streamerbot`).
    pub fn set_streamerbot_handler(&self, router: Option<Router>) {
        self.inner.state.write().sb_router = router;
    }

    pub(crate) fn is_control_enabled(&self) -> bool {
        self.inner.state.read().control_enabled
    }

    pub(crate) fn is_tts_overlay_enabled(&self) -> bool {
        self.inner.state.read().tts_overlay_enabled
    }

    pub(crate) fn is_chat_overlay_enabled(&self) -> bool {
        self.inner.state.read().chat_overlay_enabled
    }

    fn build_router(&self) -> Router {
        let cors_auth = middleware::from_fn_with_state(self.clone(), cors_and_auth_middleware);
        let control_req = middleware::from_fn_with_state(self.clone(), control_required_middleware);
        let loopback_only = middleware::from_fn_with_state(self.clone(), loopback_only_middleware);
        let auth_no_cors = middleware::from_fn_with_state(self.clone(), auth_no_cors_middleware);

        let control_api = Router::new()
            .route("/api/status", any(handle_http_status))
            .route("/api/speak", any(handle_http_speak))
            .route("/api/mode", any(handle_http_mode))
            .route("/api/panic", any(handle_http_panic))
            .route("/api/queue", any(handle_http_queue))
            .route("/api/volume", any(handle_http_volume))
            .route("/api/actions", any(handle_http_list_actions))
            .route("/api/bot/run", any(handle_http_run_bot_action))
            .route("/api/plugins/run", any(handle_http_run_plugin_action))
            .layer(control_req)
            .layer(cors_auth.clone());

        let authed_routes = Router::new()
            .route("/ws", any(handle_ws_upgrade))
            .route("/overlay", any(handle_overlay_unified))
            .route("/overlay/tts", any(handle_overlay_tts))
            .route("/overlay/chat", any(handle_overlay_chat))
            .route("/overlay/subtitles", any(handle_overlay_subtitles))
            .route("/overlay/preview", any(handle_overlay_preview))
            .route("/overlay/designer", any(handle_overlay_designer))
            .route("/api/overlay/chat", any(handle_api_overlay_chat))
            .route("/api/overlay/stream", any(handle_api_overlay_stream))
            .route("/api/overlay/subtitles", any(handle_api_overlay_subtitles))
            .route(
                "/api/overlay/subtitles/stream",
                any(handle_api_overlay_subtitles_stream),
            )
            .route("/api/overlay/events", any(handle_api_overlay_events))
            .route("/api/overlay/style", any(handle_api_overlay_style))
            .route("/api/overlay/avatar", any(handle_api_overlay_avatar))
            .route("/plugins/{*rest}", any(handle_plugin_routes))
            .layer(cors_auth);

        let pprof_routes = Router::new()
            .route("/debug/pprof/", get(handle_pprof_placeholder))
            .route("/debug/pprof/{*sub}", get(handle_pprof_placeholder))
            .layer(auth_no_cors)
            .layer(loopback_only);

        Router::new()
            .route("/sb-ws", any(handle_sb_ws))
            .route(
                "/overlay/assets/{*rest}",
                any(|method: Method, uri: Uri| async move {
                    handle_overlay_asset(method, uri.path()).await
                }),
            )
            .merge(control_api)
            .merge(authed_routes)
            .merge(pprof_routes)
            .with_state(self.clone())
    }

    /// Starts listening on `host:port` (pass `port = 0` for an ephemeral OS port).
    pub async fn start(&self, host: &str, port: u16, auth_token: &str) -> Result<(), WsError> {
        {
            let st = self.inner.state.read();
            if st.running {
                return Err(WsError::AlreadyRunning);
            }
        }

        let mut host = normalize_host(host);
        if host.is_empty() {
            host = DEFAULT_WEBSOCKET_HOST.to_string();
        }
        let addr = join_host_port(&host, port);
        let listener = match TcpListener::bind(&addr).await {
            Ok(ln) => ln,
            Err(err) => {
                self.inner.state.write().last_start_err = err.to_string();
                return Err(WsError::Listen { addr, source: err });
            }
        };

        let actual_port = listener.local_addr().map(|a| a.port()).unwrap_or(port);
        let mut listeners = vec![listener];
        let mut loopback_bound = true;

        if !is_loopback_host(&host) && !is_wildcard_host(&host) {
            let loop_addr = join_host_port("127.0.0.1", actual_port);
            match TcpListener::bind(&loop_addr).await {
                Ok(loop_ln) => listeners.push(loop_ln),
                Err(err) => {
                    loopback_bound = false;
                    tracing::warn!(
                        "[WS] Warning: bound {} but could not also bind {}: {}",
                        join_host_port(&host, actual_port),
                        loop_addr,
                        err
                    );
                }
            }
        }

        let (stop_tx, stop_rx) = watch::channel(false);
        let router = self.build_router();
        let mut tasks = Vec::with_capacity(listeners.len());
        for ln in listeners {
            let app = router.clone();
            let mut rx = stop_rx.clone();
            tasks.push(tokio::spawn(async move {
                let svc = app.into_make_service_with_connect_info::<SocketAddr>();
                let _ = axum::serve(ln, svc)
                    .with_graceful_shutdown(async move {
                        while !*rx.borrow() {
                            if rx.changed().await.is_err() {
                                break;
                            }
                        }
                    })
                    .await;
            }));
        }

        let mut st = self.inner.state.write();
        st.host = host;
        st.port = actual_port;
        st.auth_token = auth_token.trim().to_string();
        st.running = true;
        st.loopback_bound = loopback_bound;
        st.last_start_err.clear();
        st.stop_tx = Some(stop_tx);
        st.stop_rx = Some(stop_rx);
        st.tasks = tasks;
        Ok(())
    }

    /// Gracefully closes all active WebSocket/SSE connections and shuts down listeners.
    pub async fn stop(&self) {
        let (stop_tx, tasks) = {
            let mut st = self.inner.state.write();
            st.running = false;
            st.loopback_bound = false;
            st.last_start_err.clear();
            st.clients.clear();
            let tx = st.stop_tx.take();
            st.stop_rx = None;
            let tasks = std::mem::take(&mut st.tasks);
            (tx, tasks)
        };

        if let Some(tx) = stop_tx {
            let _ = tx.send(true);
        }

        // Wait up to 250ms for graceful shutdown, then abort any lingering tasks.
        let mut handles = tasks;
        let grace = tokio::time::sleep(Duration::from_millis(250));
        tokio::pin!(grace);
        loop {
            if handles.is_empty() {
                break;
            }
            tokio::select! {
                _ = &mut grace => {
                    for h in handles {
                        h.abort();
                    }
                    break;
                }
                _ = handles.last_mut().expect("non-empty") => {
                    handles.pop();
                }
            }
        }
    }

    /// Reports whether the control server is actively listening.
    pub fn is_running(&self) -> bool {
        self.inner.state.read().running
    }

    /// Returns `"host:port"` when running, or empty string otherwise.
    pub fn addr(&self) -> String {
        let st = self.inner.state.read();
        if !st.running {
            return String::new();
        }
        join_host_port(&st.host, st.port)
    }

    /// Returns the configured bind host when running, or empty string otherwise.
    pub fn bind_host(&self) -> String {
        let st = self.inner.state.read();
        if !st.running {
            return String::new();
        }
        st.host.clone()
    }

    /// Returns the active listening TCP port when running, or `0` otherwise.
    pub fn port(&self) -> u16 {
        let st = self.inner.state.read();
        if !st.running {
            return 0;
        }
        st.port
    }

    /// Reports whether `127.0.0.1` is reachable on the active server.
    pub fn is_loopback_bound(&self) -> bool {
        let st = self.inner.state.read();
        st.running && st.loopback_bound
    }

    /// Returns the most recent bind/start error message, if any.
    pub fn last_error(&self) -> String {
        self.inner.state.read().last_start_err.clone()
    }

    /// Reports whether the server is actively running with the given normalized host and port.
    pub fn matches_config(&self, host: &str, port: u16) -> bool {
        let st = self.inner.state.read();
        if !st.running {
            return false;
        }
        let mut norm = normalize_host(host);
        if norm.is_empty() {
            norm = DEFAULT_WEBSOCKET_HOST.to_string();
        }
        if st.host != norm {
            return false;
        }
        port == 0 || st.port == port
    }

    /// Returns the number of currently connected WebSocket clients.
    pub fn client_count(&self) -> usize {
        self.inner.state.read().clients.len()
    }

    /// Sends the latest `StateSnapshot` to all connected WebSocket clients.
    pub fn broadcast_state(&self) {
        let snap = self.inner.ctrl.snapshot_state();
        let env = ServerEnvelope {
            ok: true,
            payload: Some(server_envelope::Payload::State(snap)),
            ..Default::default()
        };
        self.broadcast_envelope(&env, None);
    }

    /// Sends a live `SpeechEvent` to all connected WebSocket clients.
    pub fn broadcast_speech_event(&self, ev: SpeechEvent) {
        let env = ServerEnvelope {
            ok: true,
            payload: Some(server_envelope::Payload::SpeechEvent(ev)),
            ..Default::default()
        };
        self.broadcast_envelope(&env, None);
    }

    fn broadcast_envelope(&self, env: &ServerEnvelope, skip_client_id: Option<u64>) {
        let clients: Vec<(u64, Arc<WsClientHandle>)> = self
            .inner
            .state
            .read()
            .clients
            .iter()
            .filter(|(&id, _)| Some(id) != skip_client_id)
            .map(|(&id, c)| (id, c.clone()))
            .collect();
        for (_, c) in clients {
            c.send_envelope(env);
        }
    }

    fn check_auth(&self, headers: &HeaderMap, query: &str) -> bool {
        let expected = self.inner.state.read().auth_token.clone();
        if expected.is_empty() {
            return true;
        }
        if let Some(q_tok) = query_param(query, "token") {
            let trimmed = q_tok.trim();
            if !trimmed.is_empty() && constant_time_eq(trimmed, &expected) {
                return true;
            }
        }
        let auth_header = headers
            .get(header::AUTHORIZATION)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("")
            .trim();
        if let Some(rest) = auth_header.strip_prefix("Bearer ") {
            if constant_time_eq(rest.trim(), &expected) {
                return true;
            }
        }
        constant_time_eq(auth_header, &expected)
    }

    fn execute_command(&self, cmd_env: &ClientEnvelope) -> (ServerEnvelope, bool) {
        let is_get_state = matches!(cmd_env.command, Some(client_envelope::Command::GetState(_)));
        if !is_get_state && !self.is_control_enabled() {
            return (
                ServerEnvelope {
                    request_id: cmd_env.request_id.clone(),
                    ok: false,
                    error: "external control API is disabled in TownCrier settings".to_string(),
                    payload: Some(server_envelope::Payload::State(
                        self.inner.ctrl.snapshot_state(),
                    )),
                },
                false,
            );
        }

        let mut mutated = false;
        let result: Result<(), String> = match &cmd_env.command {
            Some(client_envelope::Command::GetState(_)) => Ok(()),
            Some(client_envelope::Command::SetTtsMode(c)) => {
                let mode = TtsOutputMode::try_from(c.mode).unwrap_or(TtsOutputMode::Unspecified);
                let res = self
                    .inner
                    .ctrl
                    .set_control_tts_mode(proto_to_mode(mode), c.idle_timeout_seconds);
                mutated = res.is_ok();
                res
            }
            Some(client_envelope::Command::CycleTtsMode(_)) => {
                let _ = self.inner.ctrl.cycle_control_tts_mode();
                mutated = true;
                Ok(())
            }
            Some(client_envelope::Command::Speak(c)) => {
                let res = self.inner.ctrl.speak_custom(SpeakRequest {
                    text: c.text.clone(),
                    voice_id: c.voice_id.clone(),
                    speed: c.speed,
                    pitch: 0.0,
                    has_pitch: false,
                    priority: c.priority,
                    username: c.username.clone(),
                    output_id: String::new(),
                });
                mutated = res.is_ok();
                res
            }
            Some(client_envelope::Command::Panic(c)) => {
                let action = PanicAction::try_from(c.action).unwrap_or(PanicAction::Unspecified);
                let res = self.inner.ctrl.execute_panic_action(action);
                mutated = res.is_ok();
                res
            }
            Some(client_envelope::Command::QueueAction(c)) => {
                let action = QueueAction::try_from(c.action).unwrap_or(QueueAction::Unspecified);
                let res = self.inner.ctrl.execute_queue_action(action);
                mutated = res.is_ok();
                res
            }
            Some(client_envelope::Command::SetVolume(c)) => {
                let res = self.inner.ctrl.adjust_volume(c.volume, c.delta);
                mutated = res.is_ok();
                res
            }
            None => Err("missing or unsupported command in ClientEnvelope".to_string()),
        };

        let resp = ServerEnvelope {
            request_id: cmd_env.request_id.clone(),
            ok: result.is_ok(),
            error: result.err().unwrap_or_default(),
            payload: Some(server_envelope::Payload::State(
                self.inner.ctrl.snapshot_state(),
            )),
        };
        (resp, mutated)
    }
}

fn envelope_response(headers: &HeaderMap, status: StatusCode, env: &ServerEnvelope) -> Response {
    let accept = headers
        .get(header::ACCEPT)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_ascii_lowercase();
    let content_type = headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_ascii_lowercase();

    if accept.contains("application/x-protobuf") || content_type.contains("application/x-protobuf")
    {
        return (
            status,
            [(header::CONTENT_TYPE, "application/x-protobuf")],
            env.encode_to_vec(),
        )
            .into_response();
    }

    let raw = server_envelope_to_json_bytes(env).unwrap_or_default();
    (status, [(header::CONTENT_TYPE, "application/json")], raw).into_response()
}

async fn cors_and_auth_middleware(State(srv): State<Server>, req: Request, next: Next) -> Response {
    let (expected, host) = {
        let st = srv.inner.state.read();
        (st.auth_token.clone(), st.host.clone())
    };
    let origin = req
        .headers()
        .get(header::ORIGIN)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .trim()
        .to_string();

    let mut cors_headers = HeaderMap::new();
    if !expected.is_empty() {
        cors_headers.insert(
            header::ACCESS_CONTROL_ALLOW_ORIGIN,
            HeaderValue::from_static("*"),
        );
    } else if !origin.is_empty() {
        if !netguard::is_allowed_local_origin(&origin, &host) {
            return envelope_response(
                req.headers(),
                StatusCode::FORBIDDEN,
                &ServerEnvelope {
                    ok: false,
                    error: "cross-origin request blocked: configure an auth token for cross-origin access".to_string(),
                    ..Default::default()
                },
            );
        }
        if let Ok(ov) = HeaderValue::from_str(&origin) {
            cors_headers.insert(header::ACCESS_CONTROL_ALLOW_ORIGIN, ov);
            cors_headers.append(header::VARY, HeaderValue::from_static("Origin"));
        }
    }
    cors_headers.insert(
        header::ACCESS_CONTROL_ALLOW_METHODS,
        HeaderValue::from_static("GET, POST, OPTIONS"),
    );
    cors_headers.insert(
        header::ACCESS_CONTROL_ALLOW_HEADERS,
        HeaderValue::from_static("Authorization, Content-Type"),
    );

    if req.method() == Method::OPTIONS {
        return (StatusCode::NO_CONTENT, cors_headers).into_response();
    }

    if !srv.check_auth(req.headers(), req.uri().query().unwrap_or("")) {
        let mut resp = envelope_response(
            req.headers(),
            StatusCode::UNAUTHORIZED,
            &ServerEnvelope {
                ok: false,
                error: "unauthorized: invalid or missing auth token".to_string(),
                ..Default::default()
            },
        );
        resp.headers_mut().extend(cors_headers);
        return resp;
    }

    let mut resp = next.run(req).await;
    for (k, v) in cors_headers {
        if let Some(name) = k {
            resp.headers_mut().append(name, v);
        }
    }
    resp
}

async fn auth_no_cors_middleware(State(srv): State<Server>, req: Request, next: Next) -> Response {
    let host = srv.inner.state.read().host.clone();
    let origin = req
        .headers()
        .get(header::ORIGIN)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .trim();
    if !origin.is_empty() && !netguard::is_allowed_local_origin(origin, &host) {
        return envelope_response(
            req.headers(),
            StatusCode::FORBIDDEN,
            &ServerEnvelope {
                ok: false,
                error: "cross-origin request blocked on diagnostic endpoint".to_string(),
                ..Default::default()
            },
        );
    }
    if !srv.check_auth(req.headers(), req.uri().query().unwrap_or("")) {
        return envelope_response(
            req.headers(),
            StatusCode::UNAUTHORIZED,
            &ServerEnvelope {
                ok: false,
                error: "unauthorized: invalid or missing auth token".to_string(),
                ..Default::default()
            },
        );
    }
    next.run(req).await
}

async fn control_required_middleware(
    State(srv): State<Server>,
    req: Request,
    next: Next,
) -> Response {
    if !srv.is_control_enabled() {
        return envelope_response(
            req.headers(),
            StatusCode::FORBIDDEN,
            &ServerEnvelope {
                ok: false,
                error: "external control API is disabled in TownCrier settings".to_string(),
                ..Default::default()
            },
        );
    }
    next.run(req).await
}

pub(crate) async fn loopback_only_middleware(
    State(_srv): State<Server>,
    req: Request,
    next: Next,
) -> Response {
    let remote = req
        .extensions()
        .get::<ConnectInfo<SocketAddr>>()
        .map(|ci| ci.0.to_string())
        .unwrap_or_default();
    if !is_loopback_remote_addr(&remote) {
        return envelope_response(
            req.headers(),
            StatusCode::FORBIDDEN,
            &ServerEnvelope {
                ok: false,
                error: "diagnostic endpoints are restricted to localhost".to_string(),
                ..Default::default()
            },
        );
    }
    next.run(req).await
}

async fn handle_pprof_placeholder() -> Response {
    (
        StatusCode::OK,
        [(header::CONTENT_TYPE, "text/plain; charset=utf-8")],
        "pprof diagnostic endpoints are not available in Rust builds\n",
    )
        .into_response()
}

async fn handle_sb_ws(State(srv): State<Server>, req: Request) -> Response {
    let router = srv.inner.state.read().sb_router.clone();
    let Some(r) = router else {
        return (
            StatusCode::NOT_FOUND,
            "Streamer.bot compatibility server unavailable",
        )
            .into_response();
    };
    match r.oneshot(req).await {
        Ok(resp) => resp,
        Err(err) => (
            StatusCode::INTERNAL_SERVER_ERROR,
            format!("streamerbot handler error: {err}"),
        )
            .into_response(),
    }
}

async fn handle_ws_upgrade(
    State(srv): State<Server>,
    headers: HeaderMap,
    uri: Uri,
    ws: WebSocketUpgrade,
) -> Response {
    if !srv.is_control_enabled() && !srv.is_tts_overlay_enabled() {
        return envelope_response(
            &headers,
            StatusCode::FORBIDDEN,
            &ServerEnvelope {
                ok: false,
                error: "websocket endpoint is disabled in TownCrier settings".to_string(),
                ..Default::default()
            },
        );
    }

    let (expected, host) = {
        let st = srv.inner.state.read();
        (st.auth_token.clone(), st.host.clone())
    };
    if expected.is_empty() {
        let origin = headers
            .get(header::ORIGIN)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("")
            .trim();
        if !origin.is_empty() && !netguard::is_allowed_local_origin(origin, &host) {
            return (
                StatusCode::FORBIDDEN,
                "cross-origin websocket connection rejected without auth token",
            )
                .into_response();
        }
    }

    let q_fmt = query_param(uri.query().unwrap_or(""), "format")
        .unwrap_or_default()
        .trim()
        .to_ascii_lowercase();
    let proto_hdr = headers
        .get(header::SEC_WEBSOCKET_PROTOCOL)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_ascii_lowercase();
    let default_binary = matches!(q_fmt.as_str(), "protobuf" | "proto" | "bin" | "binary")
        || proto_hdr.contains("protobuf");

    ws.max_message_size(MAX_WS_PAYLOAD_BYTES)
        .on_upgrade(move |socket| handle_ws_socket(srv, socket, default_binary))
}

async fn handle_ws_socket(srv: Server, socket: WebSocket, default_binary: bool) {
    let (mut sink, mut stream) = socket.split();
    let (tx, mut rx) = mpsc::channel::<WsMessage>(64);
    let client = Arc::new(WsClientHandle {
        binary: AtomicBool::new(default_binary),
        tx,
    });

    let client_id = {
        let mut st = srv.inner.state.write();
        st.client_seq += 1;
        let id = st.client_seq;
        st.clients.insert(id, client.clone());
        id
    };

    let mut stop_rx = srv.stop_receiver();
    let writer = tokio::spawn(async move {
        loop {
            tokio::select! {
                _ = stop_rx.changed() => {
                    if *stop_rx.borrow() {
                        break;
                    }
                }
                msg = rx.recv() => {
                    let Some(m) = msg else { break; };
                    if sink.send(m).await.is_err() {
                        break;
                    }
                }
            }
        }
    });

    // Send initial StateSnapshot immediately on connection.
    let init_env = ServerEnvelope {
        ok: true,
        payload: Some(server_envelope::Payload::State(
            srv.inner.ctrl.snapshot_state(),
        )),
        ..Default::default()
    };
    client.send_envelope(&init_env);

    while let Some(Ok(msg)) = stream.next().await {
        let (data, is_binary) = match msg {
            WsMessage::Binary(b) => (b.to_vec(), true),
            WsMessage::Text(t) => (t.as_bytes().to_vec(), false),
            WsMessage::Close(_) => break,
            _ => continue,
        };
        client.binary.store(is_binary, Ordering::Relaxed);

        let parsed = if is_binary {
            ClientEnvelope::decode(data.as_slice()).map_err(|e| e.to_string())
        } else {
            parse_json_client_envelope(&data)
        };

        let cmd_env = match parsed {
            Ok(env) => env,
            Err(err) => {
                client.send_envelope_formatted(
                    &ServerEnvelope {
                        ok: false,
                        error: format!("invalid command payload: {err}"),
                        ..Default::default()
                    },
                    is_binary,
                );
                continue;
            }
        };

        let (resp_env, mutated) = srv.execute_command(&cmd_env);
        client.send_envelope_formatted(&resp_env, is_binary);
        if mutated {
            srv.broadcast_envelope(&resp_env, Some(client_id));
        }
    }

    srv.inner.state.write().clients.remove(&client_id);
    writer.abort();
}

/// Parses either a canonical ProtoJSON `ClientEnvelope` or a flat convenience JSON command
/// (e.g. `{"action":"cycle_tts_mode"}` or `{"action":"speak","text":"hello"}`).
pub fn parse_json_client_envelope(data: &[u8]) -> Result<ClientEnvelope, String> {
    if let Ok(env) = client_envelope_from_json_bytes(data) {
        if env.command.is_some() {
            return Ok(env);
        }
    }

    fn deserialize_f32_or_null<'de, D>(d: D) -> Result<f32, D::Error>
    where
        D: serde::Deserializer<'de>,
    {
        Ok(Option::<f32>::deserialize(d)?.unwrap_or(0.0))
    }

    fn deserialize_i32_or_null<'de, D>(d: D) -> Result<i32, D::Error>
    where
        D: serde::Deserializer<'de>,
    {
        Ok(Option::<i32>::deserialize(d)?.unwrap_or(0))
    }

    #[derive(Default, Deserialize)]
    #[serde(default)]
    struct FlatCommand {
        #[serde(deserialize_with = "crate::actions_api::deserialize_string_or_null")]
        request_id: String,
        #[serde(deserialize_with = "crate::actions_api::deserialize_string_or_null")]
        action: String,
        #[serde(deserialize_with = "crate::actions_api::deserialize_string_or_null")]
        command: String,
        #[serde(deserialize_with = "crate::actions_api::deserialize_string_or_null")]
        mode: String,
        idle_timeout_seconds: Option<i32>,
        #[serde(deserialize_with = "crate::actions_api::deserialize_string_or_null")]
        text: String,
        #[serde(deserialize_with = "crate::actions_api::deserialize_string_or_null")]
        voice_id: String,
        #[serde(deserialize_with = "deserialize_f32_or_null")]
        speed: f32,
        #[serde(deserialize_with = "deserialize_i32_or_null")]
        priority: i32,
        #[serde(deserialize_with = "crate::actions_api::deserialize_string_or_null")]
        username: String,
        volume: Option<f32>,
        delta: Option<f32>,
    }

    let raw: FlatCommand = serde_json::from_slice(data).map_err(|e| e.to_string())?;
    let mut act = raw.action.trim().to_ascii_lowercase();
    if act.is_empty() {
        act = raw.command.trim().to_ascii_lowercase();
    }

    let command = match act.as_str() {
        "get_state" | "state" | "status" => client_envelope::Command::GetState(GetStateCommand {}),
        "cycle_tts_mode" | "cycle_mode" | "toggle_mode" => {
            client_envelope::Command::CycleTtsMode(CycleTtsModeCommand {})
        }
        "set_tts_mode" | "set_mode" | "mode" => {
            client_envelope::Command::SetTtsMode(SetTtsModeCommand {
                mode: mode_to_proto(&raw.mode) as i32,
                idle_timeout_seconds: raw.idle_timeout_seconds,
            })
        }
        "speak" | "tts" => client_envelope::Command::Speak(SpeakCommand {
            text: raw.text,
            voice_id: raw.voice_id,
            speed: raw.speed,
            priority: raw.priority,
            username: raw.username,
        }),
        "panic" | "panic_toggle" | "toggle_panic" => {
            client_envelope::Command::Panic(PanicCommand {
                action: PanicAction::Toggle as i32,
            })
        }
        "panic_mute" | "mute" => client_envelope::Command::Panic(PanicCommand {
            action: PanicAction::Mute as i32,
        }),
        "panic_clear" | "unmute" => client_envelope::Command::Panic(PanicCommand {
            action: PanicAction::Clear as i32,
        }),
        "pause" | "queue_pause" => client_envelope::Command::QueueAction(QueueActionCommand {
            action: QueueAction::Pause as i32,
        }),
        "resume" | "queue_resume" => client_envelope::Command::QueueAction(QueueActionCommand {
            action: QueueAction::Resume as i32,
        }),
        "skip" | "queue_skip" => client_envelope::Command::QueueAction(QueueActionCommand {
            action: QueueAction::Skip as i32,
        }),
        "clear" | "queue_clear" => client_envelope::Command::QueueAction(QueueActionCommand {
            action: QueueAction::Clear as i32,
        }),
        "set_volume" | "volume" => client_envelope::Command::SetVolume(SetVolumeCommand {
            volume: raw.volume,
            delta: raw.delta,
        }),
        other => return Err(format!("unrecognized command action {other:?}")),
    };

    Ok(ClientEnvelope {
        request_id: raw.request_id,
        command: Some(command),
    })
}

async fn handle_http_status(
    State(srv): State<Server>,
    method: Method,
    headers: HeaderMap,
) -> Response {
    if method != Method::GET {
        return envelope_response(
            &headers,
            StatusCode::METHOD_NOT_ALLOWED,
            &ServerEnvelope {
                ok: false,
                error: "method not allowed".to_string(),
                ..Default::default()
            },
        );
    }
    envelope_response(
        &headers,
        StatusCode::OK,
        &ServerEnvelope {
            ok: true,
            payload: Some(server_envelope::Payload::State(
                srv.inner.ctrl.snapshot_state(),
            )),
            ..Default::default()
        },
    )
}

async fn handle_http_speak(
    State(srv): State<Server>,
    method: Method,
    headers: HeaderMap,
    uri: Uri,
    body: Bytes,
) -> Response {
    if method != Method::POST {
        return envelope_response(
            &headers,
            StatusCode::METHOD_NOT_ALLOWED,
            &ServerEnvelope {
                ok: false,
                error: "method not allowed".to_string(),
                ..Default::default()
            },
        );
    }
    let slice = &body[..body.len().min(64 * 1024)];
    let ct = headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_ascii_lowercase();

    let mut speak_cmd = if ct.contains("application/x-protobuf") {
        match SpeakCommand::decode(slice) {
            Ok(c) => c,
            Err(e) => {
                return envelope_response(
                    &headers,
                    StatusCode::BAD_REQUEST,
                    &ServerEnvelope {
                        ok: false,
                        error: e.to_string(),
                        ..Default::default()
                    },
                );
            }
        }
    } else if !slice.is_empty() {
        match speak_command_from_json_bytes(slice) {
            Ok(c) => c,
            Err(e) => {
                return envelope_response(
                    &headers,
                    StatusCode::BAD_REQUEST,
                    &ServerEnvelope {
                        ok: false,
                        error: e.to_string(),
                        ..Default::default()
                    },
                );
            }
        }
    } else {
        SpeakCommand::default()
    };

    if speak_cmd.text.trim().is_empty() {
        if let Some(t) = query_param(uri.query().unwrap_or(""), "text") {
            speak_cmd.text = t.trim().to_string();
        }
    }

    let (resp, mutated) = srv.execute_command(&ClientEnvelope {
        command: Some(client_envelope::Command::Speak(speak_cmd)),
        ..Default::default()
    });
    if mutated {
        srv.broadcast_envelope(&resp, None);
    }
    let status = if resp.ok {
        StatusCode::OK
    } else {
        StatusCode::BAD_REQUEST
    };
    envelope_response(&headers, status, &resp)
}

async fn handle_http_mode(
    State(srv): State<Server>,
    method: Method,
    headers: HeaderMap,
    uri: Uri,
    body: Bytes,
) -> Response {
    if method != Method::POST {
        return envelope_response(
            &headers,
            StatusCode::METHOD_NOT_ALLOWED,
            &ServerEnvelope {
                ok: false,
                error: "method not allowed".to_string(),
                ..Default::default()
            },
        );
    }
    #[derive(Default, Deserialize)]
    #[serde(default)]
    struct ModePayload {
        mode: String,
        idle_timeout_seconds: Option<i32>,
    }
    let slice = &body[..body.len().min(16 * 1024)];
    let mut payload: ModePayload = if slice.is_empty() {
        ModePayload::default()
    } else {
        serde_json::from_slice(slice).unwrap_or_default()
    };
    if payload.mode.is_empty() {
        payload.mode = query_param(uri.query().unwrap_or(""), "mode").unwrap_or_default();
    }

    let mode_lower = payload.mode.trim().to_ascii_lowercase();
    let command = if mode_lower == "cycle" || mode_lower == "toggle" {
        client_envelope::Command::CycleTtsMode(CycleTtsModeCommand {})
    } else {
        client_envelope::Command::SetTtsMode(SetTtsModeCommand {
            mode: mode_to_proto(&payload.mode) as i32,
            idle_timeout_seconds: payload.idle_timeout_seconds,
        })
    };

    let (resp, mutated) = srv.execute_command(&ClientEnvelope {
        command: Some(command),
        ..Default::default()
    });
    if mutated {
        srv.broadcast_envelope(&resp, None);
    }
    envelope_response(&headers, StatusCode::OK, &resp)
}

async fn handle_http_panic(
    State(srv): State<Server>,
    method: Method,
    headers: HeaderMap,
    uri: Uri,
    body: Bytes,
) -> Response {
    if method != Method::POST {
        return envelope_response(
            &headers,
            StatusCode::METHOD_NOT_ALLOWED,
            &ServerEnvelope {
                ok: false,
                error: "method not allowed".to_string(),
                ..Default::default()
            },
        );
    }
    #[derive(Default, Deserialize)]
    #[serde(default)]
    struct PanicPayload {
        action: String,
    }
    let slice = &body[..body.len().min(16 * 1024)];
    let mut payload: PanicPayload = if slice.is_empty() {
        PanicPayload::default()
    } else {
        serde_json::from_slice(slice).unwrap_or_default()
    };
    if payload.action.is_empty() {
        payload.action = query_param(uri.query().unwrap_or(""), "action").unwrap_or_default();
    }

    let action = match payload.action.trim().to_ascii_lowercase().as_str() {
        "mute" | "on" | "panic" => PanicAction::Mute,
        "clear" | "unmute" | "off" | "reset" => PanicAction::Clear,
        _ => PanicAction::Toggle,
    };

    let (resp, mutated) = srv.execute_command(&ClientEnvelope {
        command: Some(client_envelope::Command::Panic(PanicCommand {
            action: action as i32,
        })),
        ..Default::default()
    });
    if mutated {
        srv.broadcast_envelope(&resp, None);
    }
    envelope_response(&headers, StatusCode::OK, &resp)
}

async fn handle_http_queue(
    State(srv): State<Server>,
    method: Method,
    headers: HeaderMap,
    uri: Uri,
    body: Bytes,
) -> Response {
    if method != Method::POST {
        return envelope_response(
            &headers,
            StatusCode::METHOD_NOT_ALLOWED,
            &ServerEnvelope {
                ok: false,
                error: "method not allowed".to_string(),
                ..Default::default()
            },
        );
    }
    #[derive(Default, Deserialize)]
    #[serde(default)]
    struct QueuePayload {
        action: String,
    }
    let slice = &body[..body.len().min(16 * 1024)];
    let mut payload: QueuePayload = if slice.is_empty() {
        QueuePayload::default()
    } else {
        serde_json::from_slice(slice).unwrap_or_default()
    };
    if payload.action.is_empty() {
        payload.action = query_param(uri.query().unwrap_or(""), "action").unwrap_or_default();
    }

    let action = match payload.action.trim().to_ascii_lowercase().as_str() {
        "pause" => QueueAction::Pause,
        "resume" => QueueAction::Resume,
        "skip" => QueueAction::Skip,
        "clear" => QueueAction::Clear,
        _ => QueueAction::Unspecified,
    };

    let (resp, mutated) = srv.execute_command(&ClientEnvelope {
        command: Some(client_envelope::Command::QueueAction(QueueActionCommand {
            action: action as i32,
        })),
        ..Default::default()
    });
    if mutated {
        srv.broadcast_envelope(&resp, None);
    }
    let status = if resp.ok {
        StatusCode::OK
    } else {
        StatusCode::BAD_REQUEST
    };
    envelope_response(&headers, status, &resp)
}

async fn handle_http_volume(
    State(srv): State<Server>,
    method: Method,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    if method != Method::POST {
        return envelope_response(
            &headers,
            StatusCode::METHOD_NOT_ALLOWED,
            &ServerEnvelope {
                ok: false,
                error: "method not allowed".to_string(),
                ..Default::default()
            },
        );
    }
    #[derive(Default, Deserialize)]
    #[serde(default)]
    struct VolumePayload {
        volume: Option<f32>,
        delta: Option<f32>,
    }
    let slice = &body[..body.len().min(16 * 1024)];
    let payload: VolumePayload = if slice.is_empty() {
        VolumePayload::default()
    } else {
        serde_json::from_slice(slice).unwrap_or_default()
    };

    let (resp, mutated) = srv.execute_command(&ClientEnvelope {
        command: Some(client_envelope::Command::SetVolume(SetVolumeCommand {
            volume: payload.volume,
            delta: payload.delta,
        })),
        ..Default::default()
    });
    if mutated {
        srv.broadcast_envelope(&resp, None);
    }
    let status = if resp.ok {
        StatusCode::OK
    } else {
        StatusCode::BAD_REQUEST
    };
    envelope_response(&headers, status, &resp)
}
