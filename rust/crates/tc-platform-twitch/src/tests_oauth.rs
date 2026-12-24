use std::sync::atomic::{AtomicI32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::body::Bytes;
use axum::http::StatusCode;
use axum::response::IntoResponse;
use axum::routing::post;
use axum::{Json, Router};
use serde_json::json;
use tc_secrets::{MemoryStore, SecretStore};
use tokio::net::TcpListener;
use tokio::sync::Barrier;

use crate::oauth::{OAuthManager, TokenResponse, SECRET_TWITCH_TOKEN_EXPIRY};

async fn spawn_axum(app: Router) -> String {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    format!("http://{addr}")
}

#[tokio::test]
async fn request_device_code() {
    let app = Router::new().route(
        "/",
        post(|body: Bytes| async move {
            let s = String::from_utf8_lossy(&body);
            assert!(s.contains("client_id=test_client_id"), "body={s}");
            Json(json!({
                "device_code": "dev-123",
                "user_code": "WDJBZSSQ",
                "verification_uri": "https://www.twitch.tv/activate",
                "expires_in": 1800,
                "interval": 1
            }))
        }),
    );
    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let mgr = OAuthManager::new("test_client_id", store);
    mgr.set_endpoints(&base, &base);

    let resp = mgr.request_device_code(&[]).await.unwrap();
    assert_eq!(resp.device_code, "dev-123");
    assert_eq!(resp.user_code, "WDJBZSSQ");
}

#[tokio::test]
async fn poll_token_success() {
    let count = Arc::new(AtomicI32::new(0));
    let c = count.clone();
    let app = Router::new().route(
        "/",
        post(move || {
            let c = c.clone();
            async move {
                if c.fetch_add(1, Ordering::SeqCst) == 0 {
                    return (
                        StatusCode::BAD_REQUEST,
                        Json(json!({"status": 400, "message": "authorization_pending"})),
                    )
                        .into_response();
                }
                (
                    StatusCode::OK,
                    Json(json!({
                        "access_token": "access-abc-123",
                        "refresh_token": "refresh-xyz-789",
                        "expires_in": 3600,
                        "token_type": "bearer"
                    })),
                )
                    .into_response()
            }
        }),
    );
    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let mgr = OAuthManager::new("test_client_id", store);
    mgr.set_endpoints(&base, &base);

    let resp = tokio::time::timeout(
        Duration::from_secs(3),
        mgr.poll_token_with_interval("dev-123", Duration::from_millis(25)),
    )
    .await
    .expect("timeout")
    .unwrap();
    assert_eq!(resp.access_token, "access-abc-123");
    assert_eq!(
        mgr.get_valid_access_token().await.unwrap(),
        "access-abc-123"
    );
}

#[tokio::test]
async fn refresh_token() {
    let app = Router::new().route(
        "/",
        post(|| async {
            Json(json!({
                "access_token": "new-access-token",
                "refresh_token": "new-refresh-token",
                "expires_in": 7200
            }))
        }),
    );
    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let mgr = OAuthManager::new("test_client_id", store);
    mgr.set_endpoints(&base, &base);

    let resp = mgr.refresh_token("old-refresh").await.unwrap();
    assert_eq!(resp.access_token, "new-access-token");
    assert!(mgr.has_token());

    mgr.clear_tokens().await.unwrap();
    assert!(!mgr.has_token());
}

#[tokio::test]
async fn twitch_concurrent_refresh_stampede() {
    let hits = Arc::new(AtomicI32::new(0));
    let h = hits.clone();
    let app = Router::new().route(
        "/",
        post(move |body: Bytes| {
            let h = h.clone();
            async move {
                let s = String::from_utf8_lossy(&body);
                let n = h.fetch_add(1, Ordering::SeqCst) + 1;
                tokio::time::sleep(Duration::from_millis(25)).await;
                if !s.contains("refresh_token=refresh-1") || n > 1 {
                    return (
                        StatusCode::BAD_REQUEST,
                        Json(json!({"status": 400, "message": "Invalid refresh token"})),
                    )
                        .into_response();
                }
                (
                    StatusCode::OK,
                    Json(json!({
                        "access_token": "access-2",
                        "refresh_token": "refresh-2",
                        "expires_in": 3600
                    })),
                )
                    .into_response()
            }
        }),
    );
    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let mgr = OAuthManager::new("test_client_id", store.clone());
    mgr.set_endpoints(&base, &base);

    mgr.save_tokens(&TokenResponse {
        access_token: "access-1".into(),
        refresh_token: "refresh-1".into(),
        expires_in: 1,
        ..Default::default()
    })
    .unwrap();
    store.set(SECRET_TWITCH_TOKEN_EXPIRY, "1").unwrap();

    const WORKERS: usize = 10;
    let barrier = Arc::new(Barrier::new(WORKERS));
    let mut handles = Vec::new();
    for _ in 0..WORKERS {
        let m = mgr.clone();
        let b = barrier.clone();
        handles.push(tokio::spawn(async move {
            b.wait().await;
            m.get_valid_access_token().await
        }));
    }

    for handle in handles {
        let tok = handle.await.unwrap().expect("expected refreshed token");
        assert_eq!(tok, "access-2");
    }
    assert_eq!(hits.load(Ordering::SeqCst), 1);
    assert!(mgr.has_token());
}

#[tokio::test]
async fn twitch_transient_error_preserves_tokens() {
    let app = Router::new().route(
        "/",
        post(|| async {
            (
                StatusCode::INTERNAL_SERVER_ERROR,
                Json(json!({"message": "upstream error"})),
            )
        }),
    );
    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let mgr = OAuthManager::new("test_client_id", store);
    mgr.set_endpoints(&base, &base);

    let auth_changes = Arc::new(AtomicI32::new(0));
    let ac = auth_changes.clone();
    mgr.set_on_auth_change(Some(Arc::new(move || {
        ac.fetch_add(1, Ordering::SeqCst);
    })));

    mgr.save_tokens(&TokenResponse {
        access_token: "access-1".into(),
        refresh_token: "refresh-1".into(),
        expires_in: 3600,
        ..Default::default()
    })
    .unwrap();

    assert!(mgr.handle_unauthorized().await.is_err());
    assert!(mgr.has_token());
    assert_eq!(auth_changes.load(Ordering::SeqCst), 0);
}
