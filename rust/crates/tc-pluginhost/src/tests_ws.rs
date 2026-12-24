//! Ported from Go `internal/pluginhost/ws_test.go`.

use std::sync::Arc;
use std::time::{Duration, Instant};

use axum::{
    extract::ws::{Message, WebSocket, WebSocketUpgrade},
    routing::get,
    Router,
};
use parking_lot::Mutex;
use tc_proto::plugin::v1 as pb;

use crate::http::is_ws_allowed;
use crate::manager::{PluginBackend, PluginEntry, StubPluginBackend};
use crate::types::{CancelToken, RunState};
use crate::ws::{WsHub, MAX_WS_MESSAGE_BYTES};

struct WsEventStub(Arc<Mutex<Vec<pb::WsEvent>>>);
impl StubPluginBackend for WsEventStub {
    fn dispatch(
        &self,
        _ctx: &CancelToken,
        env: pb::HostEnvelope,
    ) -> Result<pb::PluginEnvelope, String> {
        if let Some(pb::host_envelope::Payload::OnWsEvent(req)) = env.payload {
            if let Some(ev) = req.event {
                self.0.lock().push(ev);
            }
        }
        Ok(pb::PluginEnvelope {
            request_id: env.request_id,
            payload: Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                error: None,
            })),
        })
    }
}

#[test]
fn is_ws_allowed_patterns() {
    let allowed: Vec<String> = vec![
        "127.0.0.1:*".into(),
        "localhost:14564".into(),
        "*.example.com".into(),
        "ws.exact.local".into(),
    ];

    assert!(is_ws_allowed(
        "ws://127.0.0.1:14564/api/websocket",
        &allowed
    ));
    assert!(is_ws_allowed("wss://127.0.0.1:8443/ws", &allowed));
    assert!(is_ws_allowed(
        "ws://localhost:14564/api/websocket",
        &allowed
    ));
    assert!(is_ws_allowed("wss://sub.example.com/socket", &allowed));
    assert!(is_ws_allowed("ws://ws.exact.local/stream", &allowed));

    assert!(!is_ws_allowed(
        "http://127.0.0.1:14564/api/websocket",
        &allowed
    ));
    assert!(!is_ws_allowed("https://sub.example.com/socket", &allowed));
    assert!(!is_ws_allowed(
        "ws://localhost:9999/api/websocket",
        &allowed
    ));
    assert!(!is_ws_allowed(
        "ws://user:pass@127.0.0.1:14564/ws",
        &allowed
    ));
    assert!(!is_ws_allowed("ws://evil.com/ws", &allowed));
    assert!(!is_ws_allowed("", &allowed));
    assert!(!is_ws_allowed("ws://127.0.0.1:14564", &[]));
}

#[test]
fn ws_hub_validation_and_limits() {
    let hub = Arc::new(WsHub::new());
    let allowed = vec!["127.0.0.1:*".into()];

    let err_missing_id = hub
        .connect(
            &allowed,
            true,
            Some(&pb::WsConnectRequest {
                url: "ws://127.0.0.1:14564".into(),
                ..Default::default()
            }),
        )
        .unwrap();
    assert_eq!(err_missing_id.code, pb::ErrorCode::InvalidArgument as i32);

    let err_scheme = hub
        .connect(
            &allowed,
            true,
            Some(&pb::WsConnectRequest {
                conn_id: "a".into(),
                url: "http://127.0.0.1:14564".into(),
                ..Default::default()
            }),
        )
        .unwrap();
    assert_eq!(err_scheme.code, pb::ErrorCode::InvalidArgument as i32);

    let err_denied = hub
        .connect(
            &allowed,
            true,
            Some(&pb::WsConnectRequest {
                conn_id: "a".into(),
                url: "ws://10.0.0.5:14564".into(),
                ..Default::default()
            }),
        )
        .unwrap();
    assert_eq!(err_denied.code, pb::ErrorCode::PermissionDenied as i32);

    let err_missing = hub
        .send(Some(&pb::WsSendRequest {
            conn_id: "missing".into(),
            text: "hi".into(),
            ..Default::default()
        }))
        .unwrap();
    assert_eq!(err_missing.code, pb::ErrorCode::NotFound as i32);

    let err_big = hub
        .send(Some(&pb::WsSendRequest {
            conn_id: "a".into(),
            text: "x".repeat(MAX_WS_MESSAGE_BYTES + 1),
            ..Default::default()
        }))
        .unwrap();
    assert_eq!(err_big.code, pb::ErrorCode::InvalidArgument as i32);

    hub.stop();
    hub.wait();
}

#[test]
fn wasm_plugin_websocket_lifecycle_end_to_end() {
    let rt = crate::http::io_runtime();
    let (addr, stop_tx, join) = rt.block_on(async {
        async fn ws_handler(ws: WebSocketUpgrade) -> impl axum::response::IntoResponse {
            ws.on_upgrade(|mut socket: WebSocket| async move {
                while let Some(Ok(msg)) = socket.recv().await {
                    match msg {
                        Message::Text(t) if t.as_str() == "server-close" => break,
                        other => {
                            if socket.send(other).await.is_err() {
                                break;
                            }
                        }
                    }
                }
            })
        }
        let app = Router::new().route("/ws", get(ws_handler));
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let (tx, rx) = tokio::sync::oneshot::channel::<()>();
        let join = tokio::spawn(async move {
            let _ = axum::serve(listener, app)
                .with_graceful_shutdown(async {
                    let _ = rx.await;
                })
                .await;
        });
        (addr, tx, join)
    });

    let ws_url = format!("ws://{addr}/ws");
    let events = Arc::new(Mutex::new(Vec::<pb::WsEvent>::new()));
    let ent = Arc::new(PluginEntry::new_with_manifest(
        "com.example.wstest",
        pb::Manifest {
            uuid: "com.example.wstest".into(),
            required_capabilities: vec!["ws.v1".into()],
            permissions: Some(pb::Permissions {
                allowed_hosts: vec!["127.0.0.1:*".into()],
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    ent.set_backend(PluginBackend::Stub(Arc::new(WsEventStub(Arc::clone(
        &events,
    )))));
    let hub = Arc::clone(&ent.ws);
    hub.start(Arc::clone(&ent));

    // Disallowed host rejected synchronously.
    let err = hub
        .connect(
            &["127.0.0.1:*".into()],
            true,
            Some(&pb::WsConnectRequest {
                conn_id: "bad".into(),
                url: "ws://blocked.example.com:14564/ws".into(),
                ..Default::default()
            }),
        )
        .unwrap();
    assert_eq!(err.code, pb::ErrorCode::PermissionDenied as i32);

    // Connect to allowed loopback WS server.
    assert!(hub
        .connect(
            &["127.0.0.1:*".into()],
            true,
            Some(&pb::WsConnectRequest {
                conn_id: "goxlr".into(),
                url: ws_url.clone(),
                ..Default::default()
            }),
        )
        .is_none());

    wait_until(
        || {
            events
                .lock()
                .iter()
                .any(|e| e.kind == pb::WsEventKind::Open as i32)
        },
        Duration::from_secs(5),
    );

    assert!(hub
        .send(Some(&pb::WsSendRequest {
            conn_id: "goxlr".into(),
            text: r#"{"data":"GetStatus"}"#.into(),
            is_binary: false,
            ..Default::default()
        }))
        .is_none());
    assert!(hub
        .send(Some(&pb::WsSendRequest {
            conn_id: "goxlr".into(),
            binary: b"bin-payload".to_vec(),
            is_binary: true,
            ..Default::default()
        }))
        .is_none());

    wait_until(|| events.lock().len() >= 3, Duration::from_secs(5));
    {
        let evs = events.lock();
        assert_eq!(evs[1].text, r#"{"data":"GetStatus"}"#);
        assert!(!evs[1].is_binary);
        assert_eq!(evs[2].binary, b"bin-payload");
        assert!(evs[2].is_binary);
    }

    // Replacing active conn_id closes prior socket without emitting stale CLOSED.
    assert!(hub
        .connect(
            &["127.0.0.1:*".into()],
            true,
            Some(&pb::WsConnectRequest {
                conn_id: "goxlr".into(),
                url: ws_url,
                ..Default::default()
            }),
        )
        .is_none());
    wait_until(
        || {
            let evs = events.lock();
            let opens = evs
                .iter()
                .filter(|e| e.kind == pb::WsEventKind::Open as i32)
                .count();
            let closes = evs
                .iter()
                .filter(|e| e.kind == pb::WsEventKind::Closed as i32)
                .count();
            opens == 2 && closes == 0
        },
        Duration::from_secs(5),
    );

    // Server-initiated close emits Closed.
    assert!(hub
        .send(Some(&pb::WsSendRequest {
            conn_id: "goxlr".into(),
            text: "server-close".into(),
            ..Default::default()
        }))
        .is_none());
    wait_until(
        || {
            events
                .lock()
                .last()
                .is_some_and(|e| e.kind == pb::WsEventKind::Closed as i32)
        },
        Duration::from_secs(5),
    );

    hub.stop();
    hub.wait();
    let _ = stop_tx.send(());
    let _ = rt.block_on(join);
}

fn wait_until<F: Fn() -> bool>(pred: F, timeout: Duration) {
    let dl = Instant::now() + timeout;
    while Instant::now() < dl {
        if pred() {
            return;
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    panic!("condition not met within {timeout:?}");
}
