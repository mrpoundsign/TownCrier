//! Port of Go `pkg/platform/kick/moderation_test.go`.

use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;

use axum::extract::{Form, Query};
use axum::http::StatusCode;
use axum::response::IntoResponse;
use axum::routing::{delete, get, post};
use axum::{Json, Router};
use chrono::{TimeDelta, Utc};
use parking_lot::Mutex;
use serde_json::{json, Value};
use tc_secrets::MemoryStore;
use tokio::net::TcpListener;
use url::Url;

use crate::connector::Connector;
use crate::oauth::{OAuthManager, TokenData};

async fn spawn_router(app: Router) -> (String, tokio::task::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("local_addr");
    let url = format!("http://{addr}");
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (url, handle)
}

#[tokio::test]
async fn kick_oauth_pkce_and_moderation() {
    let deleted_msg_id = Arc::new(Mutex::new(String::new()));
    let ban_body: Arc<Mutex<Option<Value>>> = Arc::new(Mutex::new(None));
    let live_queried_slug = Arc::new(Mutex::new(String::new()));
    let fail_refresh = Arc::new(AtomicBool::new(false));

    let del_srv = Arc::clone(&deleted_msg_id);
    let ban_srv = Arc::clone(&ban_body);
    let live_srv = Arc::clone(&live_queried_slug);
    let fail_srv = Arc::clone(&fail_refresh);

    let app = Router::new()
        .route(
            "/oauth/token",
            post(move |Form(form): Form<HashMap<String, String>>| {
                let fail_srv = Arc::clone(&fail_srv);
                async move {
                    let grant = form.get("grant_type").map(String::as_str).unwrap_or("");
                    if grant == "refresh_token" {
                        if fail_srv.load(Ordering::SeqCst) {
                            return (
                                StatusCode::BAD_REQUEST,
                                Json(json!({ "error": "invalid_grant" })),
                            )
                                .into_response();
                        }
                        return (
                            StatusCode::OK,
                            Json(json!({
                                "access_token": "refreshed_tok",
                                "refresh_token": "new_ref",
                                "expires_in": 3600
                            })),
                        )
                            .into_response();
                    }
                    (
                        StatusCode::OK,
                        Json(json!({
                            "access_token": "kick_tok_1",
                            "refresh_token": "kick_ref_1",
                            "expires_in": 3600
                        })),
                    )
                        .into_response()
                }
            }),
        )
        .route(
            "/public/v1/channels",
            get(move |Query(q): Query<HashMap<String, String>>| {
                let live_srv = Arc::clone(&live_srv);
                async move {
                    if let Some(slug) = q.get("slug").filter(|s| !s.is_empty()) {
                        *live_srv.lock() = slug.clone();
                    }
                    Json(json!({
                        "data": [{
                            "broadcaster_user_id": 777888,
                            "slug": "kickstreamer",
                            "stream": { "is_live": true }
                        }]
                    }))
                }
            }),
        )
        .route(
            "/public/v1/chat/msg-999",
            delete(move || {
                let del_srv = Arc::clone(&del_srv);
                async move {
                    *del_srv.lock() = "msg-999".to_string();
                    StatusCode::NO_CONTENT
                }
            }),
        )
        .route(
            "/public/v1/moderation/bans",
            post(move |Json(body): Json<Value>| {
                let ban_srv = Arc::clone(&ban_srv);
                async move {
                    *ban_srv.lock() = Some(body);
                    (StatusCode::OK, Json(json!({ "data": {} })))
                }
            }),
        );

    let (url, _srv) = spawn_router(app).await;

    let store = Arc::new(MemoryStore::new());
    let mgr = OAuthManager::new("test_cid", "test_sec", store);
    mgr.set_endpoints(
        Some(&format!("{url}/oauth/authorize")),
        Some(&format!("{url}/oauth/token")),
        Some(&format!("{url}/public/v1")),
    );
    mgr.set_redirect_port(0);

    let auth_changes = Arc::new(AtomicI32::new(0));
    let ac = Arc::clone(&auth_changes);
    mgr.set_on_auth_change(Some(Arc::new(move || {
        ac.fetch_add(1, Ordering::SeqCst);
    })));

    let tok = mgr
        .authenticate_pkce(|auth_url| {
            let u = Url::parse(&auth_url).map_err(|e| e.to_string())?;
            let redirect_uri = u
                .query_pairs()
                .find(|(k, _)| k == "redirect_uri")
                .map(|(_, v)| v.into_owned())
                .unwrap_or_default();
            let state = u
                .query_pairs()
                .find(|(k, _)| k == "state")
                .map(|(_, v)| v.into_owned())
                .unwrap_or_default();
            let cb_url = format!("{redirect_uri}?code=auth_code_123&state={}", state);
            // CallbackServer binds 127.0.0.1; replace localhost with 127.0.0.1 if needed for reliability.
            let cb_url = cb_url.replace("http://localhost:", "http://127.0.0.1:");
            tokio::spawn(async move {
                let _ = reqwest::Client::new().get(cb_url).send().await;
            });
            Ok(())
        })
        .await
        .expect("authenticate_pkce");

    assert_eq!(tok.broadcaster_user_id, 777888);
    assert_eq!(tok.slug, "kickstreamer");

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(mgr.clone());
    conn.set_public_api_base_url(&format!("{url}/public/v1"));

    // 1. delete_chat_message
    conn.delete_chat_message("msg-999")
        .await
        .expect("delete_chat_message");
    assert_eq!(*deleted_msg_id.lock(), "msg-999");

    // 2. Timeout user (600s -> 10m)
    *ban_body.lock() = None;
    conn.ban_or_timeout_user("555666", 600, "spamming")
        .await
        .expect("ban_or_timeout_user timeout");
    {
        let body = ban_body.lock().clone().expect("ban body");
        assert_eq!(body["duration"], 10);
        assert_eq!(body["user_id"], 555666);
    }

    // 3. Permanent ban (duration_seconds = 0 -> no duration field)
    *ban_body.lock() = None;
    conn.ban_or_timeout_user("555666", 0, "permaban")
        .await
        .expect("ban_or_timeout_user ban");
    {
        let body = ban_body.lock().clone().expect("permaban body");
        assert!(
            body.get("duration").is_none(),
            "expected no duration field for permanent ban, got {body}"
        );
    }

    // 4. Live check via Official Public API v1
    let is_live = conn
        .check_live_public_v1("kickstreamer")
        .await
        .expect("check_live_public_v1");
    assert!(is_live);
    assert_eq!(*live_queried_slug.lock(), "kickstreamer");

    // 5. handle_unauthorized auto-disconnects and fires on_auth_change when refresh token is invalid
    fail_refresh.store(true, Ordering::SeqCst);
    let before = auth_changes.load(Ordering::SeqCst);
    let _ = mgr.handle_unauthorized().await;
    assert!(
        !mgr.has_token(),
        "expected has_token() == false after handle_unauthorized()"
    );
    assert!(
        auth_changes.load(Ordering::SeqCst) > before,
        "expected on_auth_change callback to fire on handle_unauthorized()"
    );
}

#[tokio::test]
async fn kick_transient_refresh_error_preserves_tokens() {
    let app = Router::new().route(
        "/oauth/token",
        post(|| async {
            (
                StatusCode::INTERNAL_SERVER_ERROR,
                Json(json!({ "error": "server_error" })),
            )
        }),
    );
    let (url, _srv) = spawn_router(app).await;

    let store = Arc::new(MemoryStore::new());
    let mgr = OAuthManager::new("cid", "sec", store);
    mgr.set_endpoints(
        Some(&format!("{url}/oauth/authorize")),
        Some(&format!("{url}/oauth/token")),
        Some(&format!("{url}/public/v1")),
    );
    mgr.save_token(&TokenData {
        access_token: "kick-acc".into(),
        refresh_token: "kick-ref".into(),
        expires_at: Utc::now() + TimeDelta::hours(1),
        ..Default::default()
    })
    .expect("save_token");

    let auth_changes = Arc::new(AtomicI32::new(0));
    let ac = Arc::clone(&auth_changes);
    mgr.set_on_auth_change(Some(Arc::new(move || {
        ac.fetch_add(1, Ordering::SeqCst);
    })));

    assert!(
        mgr.handle_unauthorized().await.is_err(),
        "expected error from HTTP 500 refresh"
    );
    assert!(
        mgr.has_token(),
        "expected has_token() == true after transient 500 error"
    );
    assert_eq!(
        auth_changes.load(Ordering::SeqCst),
        0,
        "expected 0 auth changes on transient error"
    );
}
