//! Local mock HTTP test servers for testing YouTube connectors and OAuth managers
//! without dialing live `youtube.com` or `googleapis.com` endpoints.
//!
//! Ported from Go `pkg/platform/youtube/youtubetest/server.go`.

use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;

use axum::extract::{Query, State};
use axum::http::{header, StatusCode, Uri};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Json, Router};
use chrono::Utc;
use parking_lot::Mutex;
use serde::Deserialize;
use serde_json::{json, Value};
use tokio::net::TcpListener;
use tokio::task::JoinHandle;

use crate::connector::Connector;
use crate::oauth::OAuthManager;

#[derive(Clone)]
struct QueuedChatMsg {
    id: String,
    author: String,
    text: String,
    usec: i64,
}

#[derive(Default)]
struct ServerState {
    live_targets: HashSet<String>,
    pending_msgs: Vec<QueuedChatMsg>,
    msg_seq: usize,
}

/// Local `axum`-backed YouTube web, InnerTube, Data API v3, and OAuth test server.
pub struct Server {
    url: String,
    http_client: reqwest::Client,
    state: Arc<Mutex<ServerState>>,
    task: JoinHandle<()>,
}

impl Drop for Server {
    fn drop(&mut self) {
        self.task.abort();
    }
}

impl Server {
    /// Starts and returns a new local YouTube test server with all targets initially offline.
    pub async fn start() -> Self {
        let state = Arc::new(Mutex::new(ServerState::default()));
        let app = Router::new()
            .route(
                "/youtubei/v1/live_chat/get_live_chat",
                post(handle_get_live_chat),
            )
            .route(
                "/youtube/v3/{*rest}",
                get(handle_data_api)
                    .post(handle_data_api)
                    .put(handle_data_api)
                    .delete(handle_data_api),
            )
            .route("/oauth/token", post(handle_oauth_token))
            .route("/watch", get(handle_watch))
            .fallback(handle_channel_page)
            .with_state(Arc::clone(&state));

        let listener = TcpListener::bind("127.0.0.1:0")
            .await
            .expect("failed to bind youtubetest listener");
        let addr = listener.local_addr().expect("failed to read local addr");
        let url = format!("http://{addr}");
        let http_client = reqwest::Client::builder()
            .timeout(Duration::from_secs(15))
            .build()
            .expect("failed to build reqwest client");

        let task = tokio::spawn(async move {
            let _ = axum::serve(listener, app).await;
        });

        Self {
            url,
            http_client,
            state,
            task,
        }
    }

    /// Returns the base URL (e.g. `http://127.0.0.1:54321`) of this test server.
    pub fn url(&self) -> &str {
        &self.url
    }

    /// Returns a reusable `reqwest::Client` configured for this test server.
    pub fn http_client(&self) -> reqwest::Client {
        self.http_client.clone()
    }

    /// Shuts down the underlying HTTP server.
    pub fn close(self) {
        self.task.abort();
    }

    /// Wires a [`Connector`] to use this local test server.
    pub fn bind(&self, conn: &Connector) {
        conn.set_endpoints(
            &self.url,
            &format!("{}/youtube/v3", self.url),
            Some(self.http_client.clone()),
        );
    }

    /// Wires an [`OAuthManager`] to use this local test server.
    pub fn bind_oauth(&self, mgr: &OAuthManager) {
        mgr.set_endpoints(
            format!("{}/oauth/authorize", self.url),
            format!("{}/oauth/token", self.url),
        );
        mgr.set_api_base_url(format!("{}/youtube/v3", self.url));
        mgr.set_http_client(self.http_client.clone());
    }

    /// Marks `target` (e.g. `"@channel"` or `"channel"`) as live or offline.
    pub fn set_live(&self, target: &str, live: bool) {
        let clean = normalize_target_key(target);
        if clean.is_empty() {
            return;
        }
        let mut st = self.state.lock();
        if live {
            st.live_targets.insert(clean);
        } else {
            st.live_targets.remove(&clean);
        }
    }

    /// Reports whether `target` is currently marked live on this test server.
    pub fn is_live(&self, target: &str) -> bool {
        is_live_locked(&self.state.lock(), target)
    }

    /// Queues a chat message delivered on the next InnerTube `get_live_chat` poll.
    pub fn send_chat_message(&self, author: &str, text: &str) {
        let mut st = self.state.lock();
        st.msg_seq += 1;
        let id = format!("yt-msg-{}", st.msg_seq);
        st.pending_msgs.push(QueuedChatMsg {
            id,
            author: author.to_string(),
            text: text.to_string(),
            usec: Utc::now().timestamp_micros(),
        });
    }
}

fn is_live_locked(st: &ServerState, target: &str) -> bool {
    let clean = normalize_target_key(target);
    if st.live_targets.contains(&clean) {
        return true;
    }
    if let Some(after) = clean.strip_prefix("vid-") {
        return st.live_targets.contains(after);
    }
    false
}

fn normalize_target_key(target: &str) -> String {
    target.trim().trim_start_matches('@').to_lowercase()
}

fn live_watch_html(video_id: &str) -> Response {
    let video_id_json = serde_json::to_string(video_id).unwrap_or_else(|_| "\"\"".to_string());
    let body = format!(
        r#"<html><script>var ytcfg = {{"INNERTUBE_API_KEY":"TestAPIKey"}}; var ytInitialPlayerResponse = {{"videoDetails":{{"videoId":{video_id_json},"title":"Test Live Stream","isLive":true,"isLiveContent":true}}}}; var ytInitialData = {{"contents":{{"liveChatRenderer":{{"continuations":[{{"timedContinuationData":{{"continuation":"cont-1","timeoutMs":50}}}}]}}}}}};</script></html>"#
    );
    (StatusCode::OK, [(header::CONTENT_TYPE, "text/html")], body).into_response()
}

async fn handle_channel_page(State(state): State<Arc<Mutex<ServerState>>>, uri: Uri) -> Response {
    let trimmed = uri.path().trim_matches('/');
    let parts: Vec<&str> = trimmed.split('/').collect();
    if parts.is_empty() || parts[0].is_empty() {
        return StatusCode::NOT_FOUND.into_response();
    }
    let target = parts[0];
    let live = is_live_locked(&state.lock(), target);
    if !live {
        return (
            StatusCode::OK,
            [(header::CONTENT_TYPE, "text/html")],
            "<html><body>Channel is offline</body></html>",
        )
            .into_response();
    }
    if parts.len() > 1 && parts[1] == "streams" {
        return (
            StatusCode::OK,
            [(header::CONTENT_TYPE, "text/html")],
            format!(r#"<html><a href="/watch?v=vid-{target}">Live</a></html>"#),
        )
            .into_response();
    }
    live_watch_html(&format!("vid-{target}"))
}

#[derive(Deserialize)]
struct WatchQuery {
    #[serde(default)]
    v: String,
}

async fn handle_watch(
    State(state): State<Arc<Mutex<ServerState>>>,
    Query(q): Query<WatchQuery>,
) -> Response {
    let vid = q.v.trim();
    let live = is_live_locked(&state.lock(), vid);
    if !live {
        return (
            StatusCode::OK,
            [(header::CONTENT_TYPE, "text/html")],
            "<html><body>Stream offline</body></html>",
        )
            .into_response();
    }
    live_watch_html(vid)
}

async fn handle_get_live_chat(State(state): State<Arc<Mutex<ServerState>>>) -> Json<Value> {
    let msgs: Vec<QueuedChatMsg> = {
        let mut st = state.lock();
        std::mem::take(&mut st.pending_msgs)
    };

    let actions: Vec<Value> = msgs
        .into_iter()
        .map(|m| {
            json!({
                "addChatItemAction": {
                    "item": {
                        "liveChatTextMessageRenderer": {
                            "id": m.id,
                            "timestampUsec": m.usec.to_string(),
                            "authorName": { "simpleText": m.author },
                            "message": {
                                "runs": [{ "text": m.text }]
                            }
                        }
                    }
                }
            })
        })
        .collect();

    Json(json!({
        "continuationContents": {
            "liveChatContinuation": {
                "continuations": [
                    { "timedContinuationData": { "continuation": "cont-next", "timeoutMs": 50 } }
                ],
                "actions": actions
            }
        }
    }))
}

async fn handle_data_api() -> Response {
    (
        StatusCode::OK,
        [(header::CONTENT_TYPE, "application/json")],
        r#"{"items":[]}"#,
    )
        .into_response()
}

async fn handle_oauth_token() -> Json<Value> {
    Json(json!({
        "access_token": "yt-test-access",
        "refresh_token": "yt-test-refresh",
        "expires_in": 3600,
        "token_type": "Bearer"
    }))
}
