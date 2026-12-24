//! Persistent HTTP client for a TownCrier remote processing worker.
//!
//! Ported from Go `pkg/remote/client.go`.

use std::collections::hash_map::RandomState;
use std::collections::BTreeMap;
use std::hash::{BuildHasher, Hasher};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use bytes::Bytes;
use parking_lot::{Mutex, RwLock};
use reqwest::header::{HeaderMap, HeaderName, HeaderValue, AUTHORIZATION, CONTENT_TYPE};
use reqwest::{Method, Response, StatusCode};
use tokio::sync::watch;
use tokio::task::JoinHandle;
use url::Url;

use crate::{
    hex_encode, model_key, normalize_endpoint, EnsureModelsRequest, InfoResponse, LlmChatRequest,
    LlmChatResponse, ModelState, RemoteError, MODEL_KIND_TTS, MODEL_STATUS_ERROR,
    MODEL_STATUS_READY, STATE_ERROR, STATE_LOADING, STATE_READY,
};

const DEFAULT_HEARTBEAT_INTERVAL: Duration = Duration::from_secs(15);
const DEFAULT_WAIT_POLL_INTERVAL: Duration = Duration::from_millis(1200);
const DEFAULT_WAIT_MODEL_TIMEOUT: Duration = Duration::from_secs(15 * 60);
const DEFAULT_LLM_CHAT_TIMEOUT: Duration = Duration::from_secs(60);
const MAX_INFO_BODY_BYTES: usize = 4 << 20;

/// Invoked when connection status, server info, or error state changes.
pub type StatusListener = Arc<dyn Fn(bool, &InfoResponse, &str) + Send + Sync>;

static CLIENT_SEQ: AtomicU64 = AtomicU64::new(1);

fn generate_client_id() -> String {
    let host = std::env::var("COMPUTERNAME")
        .or_else(|_| std::env::var("HOSTNAME"))
        .ok()
        .filter(|s| !s.trim().is_empty())
        .unwrap_or_else(|| "towncrier".to_string());
    let mut hasher = RandomState::new().build_hasher();
    hasher.write_u64(CLIENT_SEQ.fetch_add(1, Ordering::Relaxed));
    if let Ok(d) = SystemTime::now().duration_since(UNIX_EPOCH) {
        hasher.write_u128(d.as_nanos());
    }
    let bytes = hasher.finish().to_le_bytes();
    format!("{host}-{}", hex_encode(&bytes[..4]))
}

struct ClientState {
    closed: bool,
    connected: bool,
    last_err: String,
    info: InfoResponse,
    desired_models: Option<EnsureModelsRequest>,
    listeners: BTreeMap<u64, StatusListener>,
    sub_seq: u64,
}

struct ClientInner {
    endpoint: String,
    origin: Option<Url>,
    auth_token: String,
    client_id: String,
    http_cli: reqwest::Client,
    stream_cli: reqwest::Client,
    llm_cli: reqwest::Client,
    state: RwLock<ClientState>,
    cancel_tx: watch::Sender<bool>,
    hb_handle: Mutex<Option<JoinHandle<()>>>,
}

/// Manages a persistent session with a TownCrier remote processing server
/// (heartbeats, capability & per-model state tracking, model ensure/sync, and streaming HTTP).
#[derive(Clone)]
pub struct Client {
    inner: Arc<ClientInner>,
}

impl Client {
    /// Creates a remote processing client targeting `endpoint` (e.g. `"http://192.168.86.50:8770"`).
    ///
    /// If the server is currently offline or busy loading models, `new` still succeeds and
    /// tracks connection and model state in the background so local fallback can operate seamlessly.
    pub async fn new(endpoint: &str, auth_token: &str) -> Result<Self, RemoteError> {
        let norm = normalize_endpoint(endpoint)?;
        let origin = Url::parse(&norm).ok();

        let http_cli = reqwest::Client::builder()
            .connect_timeout(Duration::from_secs(3))
            .timeout(Duration::from_secs(5))
            .pool_max_idle_per_host(8)
            .pool_idle_timeout(Duration::from_secs(60))
            .no_gzip()
            .build()
            .map_err(|e| RemoteError::Http(e.to_string()))?;

        let stream_cli = reqwest::Client::builder()
            .connect_timeout(Duration::from_secs(3))
            .pool_max_idle_per_host(8)
            .pool_idle_timeout(Duration::from_secs(60))
            .no_gzip()
            .build()
            .map_err(|e| RemoteError::Http(e.to_string()))?;

        let origin_for_redirect = origin.clone();
        let redirect_policy = reqwest::redirect::Policy::custom(move |attempt| {
            let Some(ref expected) = origin_for_redirect else {
                return attempt.error("cross-origin redirect rejected for remote LLM chat");
            };
            let target = attempt.url();
            let same_scheme = target.scheme().eq_ignore_ascii_case(expected.scheme());
            let same_host = match (target.host_str(), expected.host_str()) {
                (Some(a), Some(b)) => a.eq_ignore_ascii_case(b),
                _ => false,
            };
            let same_port = target.port_or_known_default() == expected.port_or_known_default();
            if !same_scheme || !same_host || !same_port {
                return attempt.error("cross-origin redirect rejected for remote LLM chat");
            }
            if attempt.previous().len() >= 10 {
                return attempt.error("stopped after 10 redirects");
            }
            attempt.follow()
        });

        let llm_cli = reqwest::Client::builder()
            .connect_timeout(Duration::from_secs(3))
            .pool_max_idle_per_host(8)
            .pool_idle_timeout(Duration::from_secs(60))
            .redirect(redirect_policy)
            .no_gzip()
            .build()
            .map_err(|e| RemoteError::Http(e.to_string()))?;

        let (cancel_tx, cancel_rx) = watch::channel(false);
        let client = Self {
            inner: Arc::new(ClientInner {
                endpoint: norm,
                origin,
                auth_token: auth_token.trim().to_string(),
                client_id: generate_client_id(),
                http_cli,
                stream_cli,
                llm_cli,
                state: RwLock::new(ClientState {
                    closed: false,
                    connected: false,
                    last_err: String::new(),
                    info: InfoResponse {
                        state: STATE_LOADING.to_string(),
                        message: "Connecting to remote server...".to_string(),
                        ..Default::default()
                    },
                    desired_models: None,
                    listeners: BTreeMap::new(),
                    sub_seq: 0,
                }),
                cancel_tx,
                hb_handle: Mutex::new(None),
            }),
        };

        let _ = client.refresh_info(Duration::from_secs(2)).await;

        let hb_client = client.clone();
        let mut hb_cancel = cancel_rx;
        let handle = tokio::spawn(async move {
            let mut ticker = tokio::time::interval(DEFAULT_HEARTBEAT_INTERVAL);
            ticker.tick().await; // skip immediate first tick
            loop {
                tokio::select! {
                    _ = hb_cancel.changed() => {
                        if *hb_cancel.borrow() {
                            break;
                        }
                    }
                    _ = ticker.tick() => {
                        let _ = hb_client.send_heartbeat(Duration::from_secs(4)).await;
                    }
                }
            }
        });
        *client.inner.hb_handle.lock() = Some(handle);

        Ok(client)
    }

    /// Returns the normalized base URL of the remote server.
    pub fn endpoint(&self) -> &str {
        &self.inner.endpoint
    }

    /// Returns the configured origin URL if parsable.
    pub fn origin(&self) -> Option<&Url> {
        self.inner.origin.as_ref()
    }

    /// Returns the unique per-instance identifier sent in `X-TownCrier-Client-ID`.
    pub fn client_id(&self) -> &str {
        &self.inner.client_id
    }

    /// Reports whether the last probe or request reached the remote server cleanly.
    pub fn connected(&self) -> bool {
        self.inner.state.read().connected
    }

    /// Returns a snapshot of the latest server [`InfoResponse`].
    pub fn info(&self) -> InfoResponse {
        self.inner.state.read().info.clone()
    }

    /// Returns the most recent connection or auth error string, if any.
    pub fn last_error(&self) -> String {
        self.inner.state.read().last_err.clone()
    }

    /// Returns `(connected, info, last_err)`.
    pub fn status(&self) -> (bool, InfoResponse, String) {
        let st = self.inner.state.read();
        (st.connected, st.info.clone(), st.last_err.clone())
    }

    /// Returns the latest tracked state for a given model kind and ID.
    pub fn model_state(&self, kind: &str, id: &str) -> Option<ModelState> {
        self.inner
            .state
            .read()
            .info
            .models
            .get(&model_key(kind, id))
            .cloned()
    }

    /// Registers a callback invoked whenever connectivity or model info updates.
    /// Returns a subscription ID that can be passed to [`Client::unsubscribe_status`].
    pub fn subscribe_status(&self, listener: StatusListener) -> u64 {
        let mut st = self.inner.state.write();
        st.sub_seq += 1;
        let id = st.sub_seq;
        st.listeners.insert(id, listener);
        id
    }

    /// Removes a previously registered status listener.
    pub fn unsubscribe_status(&self, id: u64) {
        self.inner.state.write().listeners.remove(&id);
    }

    fn notify_listeners(&self, connected: bool, info: &InfoResponse, last_err: &str) {
        let subs: Vec<StatusListener> = {
            let st = self.inner.state.read();
            st.listeners.values().cloned().collect()
        };
        for fn_cb in subs {
            fn_cb(connected, info, last_err);
        }
    }

    /// Builds default client identification and bearer authentication headers.
    pub fn apply_headers(&self, headers: &mut HeaderMap) {
        if let Ok(v) = HeaderValue::from_str(&self.inner.client_id) {
            headers.insert(HeaderName::from_static("x-towncrier-client-id"), v);
        }
        if !self.inner.auth_token.is_empty() {
            if let Ok(v) = HeaderValue::from_str(&format!("Bearer {}", self.inner.auth_token)) {
                headers.insert(AUTHORIZATION, v);
            }
        }
    }

    /// Queries `GET /v1/health` and updates cached server and model metadata.
    pub async fn refresh_info(&self, timeout: Duration) -> Result<(), RemoteError> {
        let mut headers = HeaderMap::new();
        self.apply_headers(&mut headers);
        let url = format!("{}/v1/health", self.inner.endpoint);
        let req = self
            .inner
            .http_cli
            .get(url)
            .headers(headers)
            .timeout(timeout);
        self.do_info_request(req).await
    }

    async fn send_heartbeat(&self, timeout: Duration) -> Result<(), RemoteError> {
        let mut headers = HeaderMap::new();
        self.apply_headers(&mut headers);
        let url = format!("{}/v1/client/heartbeat", self.inner.endpoint);
        let req = self
            .inner
            .http_cli
            .post(url)
            .headers(headers)
            .timeout(timeout);
        self.do_info_request(req).await
    }

    async fn do_info_request(&self, req: reqwest::RequestBuilder) -> Result<(), RemoteError> {
        let resp = match req.send().await {
            Ok(r) => r,
            Err(e) => {
                let msg = e.to_string();
                self.mark_offline(Some(&msg));
                return Err(RemoteError::ServerOfflineDetail(msg));
            }
        };

        if resp.status() == StatusCode::UNAUTHORIZED {
            let info = {
                let mut st = self.inner.state.write();
                st.connected = false;
                st.last_err = RemoteError::Unauthorized.to_string();
                st.info.clone()
            };
            self.notify_listeners(false, &info, &RemoteError::Unauthorized.to_string());
            return Err(RemoteError::Unauthorized);
        }

        let body = match resp.bytes().await {
            Ok(b) => b,
            Err(e) => {
                let msg = e.to_string();
                let info = {
                    let mut st = self.inner.state.write();
                    st.connected = false;
                    st.last_err = msg.clone();
                    st.info.clone()
                };
                self.notify_listeners(false, &info, &msg);
                return Err(RemoteError::Http(msg));
            }
        };
        let limited = &body[..body.len().min(MAX_INFO_BODY_BYTES)];
        let info: InfoResponse = match serde_json::from_slice(limited) {
            Ok(i) => i,
            Err(e) => {
                let msg = e.to_string();
                let snap = {
                    let mut st = self.inner.state.write();
                    st.connected = false;
                    st.last_err = msg.clone();
                    st.info.clone()
                };
                self.notify_listeners(false, &snap, &msg);
                return Err(RemoteError::Json(e));
            }
        };

        let (snap, resync_req) = {
            let mut st = self.inner.state.write();
            let was_offline = !st.connected;
            st.connected = true;
            st.last_err.clear();
            st.info = info.clone();
            let resync = if was_offline && !st.closed {
                st.desired_models.clone()
            } else {
                None
            };
            (info, resync)
        };

        self.notify_listeners(true, &snap, "");
        if let Some(resync) = resync_req {
            let cli = self.clone();
            tokio::spawn(async move {
                let _ =
                    tokio::time::timeout(Duration::from_secs(10), cli.ensure_models(resync)).await;
            });
        }
        Ok(())
    }

    /// Records an unreachable/network failure state and notifies subscribers.
    pub fn mark_offline(&self, err: Option<&str>) {
        let msg = err.unwrap_or("").to_string();
        let snap = {
            let mut st = self.inner.state.write();
            st.connected = false;
            st.last_err = msg.clone();
            st.info.clone()
        };
        self.notify_listeners(false, &snap, &msg);
    }

    /// Updates cached [`InfoResponse`] from a 503 response body.
    pub fn update_info_from_response(&self, info: InfoResponse) {
        {
            let mut st = self.inner.state.write();
            st.connected = true;
            st.last_err.clear();
            st.info = info.clone();
        }
        self.notify_listeners(true, &info, "");
    }

    /// Asks the server to install/load the requested TTS, STT, Translate models and custom blends.
    /// Remembered so if the server restarts or reconnects, models are automatically re-synced.
    pub async fn ensure_models(
        &self,
        req_payload: EnsureModelsRequest,
    ) -> Result<InfoResponse, RemoteError> {
        {
            let mut st = self.inner.state.write();
            if st.closed {
                return Err(RemoteError::ClientClosed);
            }
            st.desired_models = Some(req_payload.clone());
        }
        self.post_json_for_info("/v1/models/ensure", &req_payload)
            .await
    }

    /// Returns a snapshot of the last [`EnsureModelsRequest`] passed to this client.
    pub fn desired_models(&self) -> EnsureModelsRequest {
        self.inner
            .state
            .read()
            .desired_models
            .clone()
            .unwrap_or_default()
    }

    /// Triggers a read-only check on the server for upstream model updates.
    pub async fn check_updates(&self) -> Result<InfoResponse, RemoteError> {
        self.post_json_for_info("/v1/models/check-updates", &serde_json::json!({}))
            .await
    }

    /// Asks the server to apply pending model updates immediately.
    pub async fn apply_updates(&self) -> Result<InfoResponse, RemoteError> {
        self.post_json_for_info("/v1/models/apply-updates", &serde_json::json!({}))
            .await
    }

    async fn post_json_for_info<T: serde::Serialize>(
        &self,
        path: &str,
        payload: &T,
    ) -> Result<InfoResponse, RemoteError> {
        let mut headers = HeaderMap::new();
        headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
        self.apply_headers(&mut headers);
        let url = format!("{}{path}", self.inner.endpoint);

        let resp = match self
            .inner
            .http_cli
            .post(url)
            .headers(headers)
            .json(payload)
            .send()
            .await
        {
            Ok(r) => r,
            Err(e) => {
                let msg = e.to_string();
                self.mark_offline(Some(&msg));
                return Err(RemoteError::ServerOfflineDetail(msg));
            }
        };

        let status = resp.status();
        if status == StatusCode::UNAUTHORIZED {
            return Err(RemoteError::Unauthorized);
        }

        let raw = resp
            .bytes()
            .await
            .map_err(|e| RemoteError::Http(e.to_string()))?;
        let limited = &raw[..raw.len().min(MAX_INFO_BODY_BYTES)];
        let info: InfoResponse = if !limited.is_empty() {
            serde_json::from_slice(limited).unwrap_or_default()
        } else {
            InfoResponse::default()
        };

        if status.as_u16() >= 400 && status != StatusCode::SERVICE_UNAVAILABLE {
            #[derive(serde::Deserialize)]
            struct ErrObj {
                #[serde(default)]
                error: String,
            }
            let msg = serde_json::from_slice::<ErrObj>(limited)
                .ok()
                .map(|o| o.error.trim().to_string())
                .filter(|s| !s.is_empty())
                .or_else(|| {
                    let s = String::from_utf8_lossy(limited).trim().to_string();
                    if s.is_empty() {
                        None
                    } else {
                        Some(s)
                    }
                })
                .unwrap_or_else(|| format!("HTTP {}", status.as_u16()));
            return Err(RemoteError::Other(msg));
        }

        if !info.state.is_empty() {
            self.update_info_from_response(info.clone());
        }
        Ok(info)
    }

    /// Polls the server until the specified model reaches [`MODEL_STATUS_READY`].
    pub async fn wait_for_model(
        &self,
        kind: &str,
        id: &str,
        timeout: Duration,
    ) -> Result<(), RemoteError> {
        let timeout = if timeout.is_zero() {
            DEFAULT_WAIT_MODEL_TIMEOUT
        } else {
            timeout
        };
        let deadline = tokio::time::Instant::now() + timeout;
        let key = model_key(kind, id);
        let id_norm = id.trim().to_ascii_lowercase();

        loop {
            if tokio::time::Instant::now() >= deadline {
                return Err(RemoteError::Timeout);
            }
            if self.inner.state.read().closed {
                return Err(RemoteError::ClientClosed);
            }

            let probe_timeout = Duration::from_secs(4).min(deadline - tokio::time::Instant::now());
            match self.refresh_info(probe_timeout).await {
                Err(e) if e.is_offline() || matches!(e, RemoteError::Unauthorized) => {
                    return Err(e);
                }
                Err(_) => {
                    // Transient decode error on a reachable server: retry until deadline.
                }
                Ok(()) => {
                    let info = self.info();
                    if let Some(st) = info.models.get(&key) {
                        if st.status == MODEL_STATUS_READY {
                            return Ok(());
                        }
                        if st.status == MODEL_STATUS_ERROR {
                            let msg = if st.error.trim().is_empty() {
                                "model installation failed"
                            } else {
                                st.error.trim()
                            };
                            return Err(RemoteError::Other(format!(
                                "remote {kind} model {id:?} failed: {msg}"
                            )));
                        }
                    } else if info.state == STATE_READY
                        && kind == MODEL_KIND_TTS
                        && info.loaded_families.iter().any(|f| f == &id_norm)
                    {
                        return Ok(());
                    }
                    if info.state == STATE_ERROR && info.models.is_empty() {
                        return Err(RemoteError::Other(format!(
                            "remote server error: {}",
                            info.message
                        )));
                    }
                }
            }

            let now = tokio::time::Instant::now();
            if now >= deadline {
                return Err(RemoteError::Timeout);
            }
            let sleep_dur = DEFAULT_WAIT_POLL_INTERVAL.min(deadline - now);
            tokio::time::sleep(sleep_dur).await;
        }
    }

    /// Executes an HTTP request using the long-lived streaming client, mapping network errors
    /// to [`RemoteError::ServerOfflineDetail`] and HTTP 401 to [`RemoteError::Unauthorized`].
    pub async fn do_stream_request(
        &self,
        method: Method,
        path: &str,
        body: Option<Bytes>,
        content_type: Option<&str>,
        extra_headers: &[(&str, &str)],
    ) -> Result<Response, RemoteError> {
        if self.inner.state.read().closed {
            return Err(RemoteError::ClientClosed);
        }

        let mut headers = HeaderMap::new();
        if let Some(ct) = content_type {
            if !ct.is_empty() {
                if let Ok(v) = HeaderValue::from_str(ct) {
                    headers.insert(CONTENT_TYPE, v);
                }
            }
        }
        for (k, v) in extra_headers {
            if let (Ok(hk), Ok(hv)) = (
                HeaderName::from_bytes(k.as_bytes()),
                HeaderValue::from_str(v),
            ) {
                headers.insert(hk, hv);
            }
        }
        self.apply_headers(&mut headers);

        let url = format!("{}{path}", self.inner.endpoint);
        let mut req = self.inner.stream_cli.request(method, url).headers(headers);
        if let Some(b) = body {
            req = req.body(b);
        }

        let resp = match req.send().await {
            Ok(r) => r,
            Err(e) => {
                if e.is_timeout() {
                    return Err(RemoteError::Timeout);
                }
                let msg = e.to_string();
                self.mark_offline(Some(&msg));
                return Err(RemoteError::ServerOfflineDetail(msg));
            }
        };

        if resp.status() == StatusCode::UNAUTHORIZED {
            return Err(RemoteError::Unauthorized);
        }
        Ok(resp)
    }

    /// Sends a chat completion request to `POST /v1/llm/chat` on the remote worker.
    ///
    /// Rejects cross-origin redirects and preserves online state on caller timeout.
    pub async fn llm_chat(
        &self,
        req_payload: LlmChatRequest,
        timeout: Duration,
    ) -> Result<LlmChatResponse, RemoteError> {
        if self.inner.state.read().closed {
            return Err(RemoteError::ClientClosed);
        }

        let timeout = if timeout.is_zero() {
            DEFAULT_LLM_CHAT_TIMEOUT
        } else {
            timeout
        };
        let raw_body = serde_json::to_vec(&req_payload)?;
        let mut headers = HeaderMap::new();
        headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
        self.apply_headers(&mut headers);

        let url = format!("{}/v1/llm/chat", self.inner.endpoint);
        let send_fut = self
            .inner
            .llm_cli
            .post(url)
            .headers(headers)
            .body(raw_body)
            .send();

        let resp = match tokio::time::timeout(timeout, send_fut).await {
            Err(_) => {
                // Deadline expiration must NOT mark a reachable worker offline.
                return Err(RemoteError::Timeout);
            }
            Ok(Ok(r)) => r,
            Ok(Err(e)) => {
                if e.is_redirect() || e.to_string().contains("cross-origin") {
                    let mut detail = e.to_string();
                    let mut cur = std::error::Error::source(&e);
                    while let Some(src) = cur {
                        detail.push_str(": ");
                        detail.push_str(&src.to_string());
                        cur = src.source();
                    }
                    return Err(RemoteError::Http(detail));
                }
                if e.is_timeout() {
                    return Err(RemoteError::Timeout);
                }
                let msg = e.to_string();
                self.mark_offline(Some(&msg));
                return Err(RemoteError::ServerOfflineDetail(msg));
            }
        };

        let status = resp.status();
        if status == StatusCode::UNAUTHORIZED {
            return Err(RemoteError::Unauthorized);
        }
        if status == StatusCode::SERVICE_UNAVAILABLE {
            if let Ok(info) = resp.json::<InfoResponse>().await {
                if !info.state.is_empty() {
                    self.update_info_from_response(info);
                }
            }
            return Err(RemoteError::ModelNotReady);
        }
        if status != StatusCode::OK {
            let raw = resp.bytes().await.unwrap_or_default();
            let snippet = String::from_utf8_lossy(&raw[..raw.len().min(512)]);
            return Err(RemoteError::Http(format!(
                "remote llm chat HTTP {}: {}",
                status.as_u16(),
                snippet.trim()
            )));
        }

        let out = resp
            .json::<LlmChatResponse>()
            .await
            .map_err(|e| RemoteError::Http(format!("decode llm chat response: {e}")))?;
        Ok(out)
    }

    /// Notifies the remote server of client disconnection and stops background heartbeats.
    pub async fn close(&self) {
        {
            let mut st = self.inner.state.write();
            if st.closed {
                return;
            }
            st.closed = true;
        }
        let _ = self.inner.cancel_tx.send(true);
        let handle = self.inner.hb_handle.lock().take();
        if let Some(h) = handle {
            let _ = h.await;
        }

        let mut headers = HeaderMap::new();
        self.apply_headers(&mut headers);
        let url = format!("{}/v1/client/disconnect", self.inner.endpoint);
        let _ = self
            .inner
            .http_cli
            .post(url)
            .headers(headers)
            .timeout(Duration::from_secs(1))
            .send()
            .await;
    }
}

impl Drop for ClientInner {
    fn drop(&mut self) {
        let _ = self.cancel_tx.send(true);
    }
}

/// Probes a remote processing server's `/v1/health` endpoint and returns its [`InfoResponse`] and RTT.
pub async fn test_connection(
    endpoint: &str,
    auth_token: &str,
    timeout: Duration,
) -> Result<(InfoResponse, Duration), RemoteError> {
    let norm = normalize_endpoint(endpoint)?;
    let timeout = if timeout.is_zero() {
        Duration::from_secs(5)
    } else {
        timeout
    };
    let cli = reqwest::Client::builder()
        .timeout(timeout)
        .build()
        .map_err(|e| RemoteError::Http(e.to_string()))?;

    let mut headers = HeaderMap::new();
    let tok = auth_token.trim();
    if !tok.is_empty() {
        if let Ok(v) = HeaderValue::from_str(&format!("Bearer {tok}")) {
            headers.insert(AUTHORIZATION, v);
        }
    }

    let start = Instant::now();
    let resp = match cli
        .get(format!("{norm}/v1/health"))
        .headers(headers)
        .send()
        .await
    {
        Ok(r) => r,
        Err(e) => return Err(RemoteError::ServerOfflineDetail(e.to_string())),
    };
    let rtt = start.elapsed();

    let status = resp.status();
    if status == StatusCode::UNAUTHORIZED {
        return Err(RemoteError::Unauthorized);
    }
    let body = resp.bytes().await.map_err(|e| {
        RemoteError::Http(format!("invalid response from server (HTTP {status}): {e}"))
    })?;
    let limited = &body[..body.len().min(MAX_INFO_BODY_BYTES)];
    let info: InfoResponse = serde_json::from_slice(limited).map_err(|e| {
        RemoteError::Http(format!("invalid response from server (HTTP {status}): {e}"))
    })?;
    Ok((info, rtt))
}
