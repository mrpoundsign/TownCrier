//! Local mock OBS WebSocket v5 server helper built on `axum` for unit tests.

use std::net::SocketAddr;
use std::sync::Arc;

use axum::extract::ws::{Message, WebSocket, WebSocketUpgrade};
use axum::extract::State;
use axum::response::Response;
use axum::routing::get;
use axum::Router;
use serde_json::{json, Map, Value};
use tokio::net::TcpListener;
use tokio::sync::oneshot;

pub type ObsMockHandler =
    Arc<dyn Fn(&str, &Map<String, Value>) -> Map<String, Value> + Send + Sync>;

pub struct MockObsServer {
    pub addr: SocketAddr,
    shutdown_tx: Option<oneshot::Sender<()>>,
}

impl MockObsServer {
    pub async fn start(handler: ObsMockHandler) -> Self {
        let app = Router::new()
            .route("/", get(ws_upgrade))
            .with_state(handler);
        let listener = TcpListener::bind("127.0.0.1:0")
            .await
            .expect("bind mock OBS server");
        let addr = listener.local_addr().expect("local addr");
        let (tx, rx) = oneshot::channel::<()>();
        tokio::spawn(async move {
            let _ = axum::serve(listener, app)
                .with_graceful_shutdown(async move {
                    let _ = rx.await;
                })
                .await;
        });
        Self {
            addr,
            shutdown_tx: Some(tx),
        }
    }

    pub fn host(&self) -> String {
        self.addr.ip().to_string()
    }

    pub fn port(&self) -> u16 {
        self.addr.port()
    }
}

impl Drop for MockObsServer {
    fn drop(&mut self) {
        if let Some(tx) = self.shutdown_tx.take() {
            let _ = tx.send(());
        }
    }
}

async fn ws_upgrade(ws: WebSocketUpgrade, State(handler): State<ObsMockHandler>) -> Response {
    ws.on_upgrade(move |socket| handle_socket(socket, handler))
}

async fn handle_socket(mut ws: WebSocket, handler: ObsMockHandler) {
    let hello = json!({
        "op": 0,
        "d": { "obsWebSocketVersion": "5.4.2", "rpcVersion": 1 }
    });
    if ws
        .send(Message::Text(hello.to_string().into()))
        .await
        .is_err()
    {
        return;
    }
    // Wait for Identify
    match ws.recv().await {
        Some(Ok(Message::Text(_))) => {}
        _ => return,
    }
    let identified = json!({
        "op": 2,
        "d": { "negotiatedRpcVersion": 1 }
    });
    if ws
        .send(Message::Text(identified.to_string().into()))
        .await
        .is_err()
    {
        return;
    }
    while let Some(Ok(msg)) = ws.recv().await {
        let text = match msg {
            Message::Text(t) => t,
            Message::Close(_) => return,
            _ => continue,
        };
        let Ok(env) = serde_json::from_str::<Value>(&text) else {
            continue;
        };
        let d = env.get("d").cloned().unwrap_or(Value::Null);
        let req_type = d
            .get("requestType")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string();
        let req_id = d
            .get("requestId")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string();
        let req_data = d
            .get("requestData")
            .and_then(Value::as_object)
            .cloned()
            .unwrap_or_default();
        let resp_data = handler(&req_type, &req_data);
        let reply = json!({
            "op": 7,
            "d": {
                "requestType": req_type,
                "requestId": req_id,
                "requestStatus": { "result": true, "code": 100 },
                "responseData": resp_data,
            }
        });
        if ws
            .send(Message::Text(reply.to_string().into()))
            .await
            .is_err()
        {
            return;
        }
    }
}
