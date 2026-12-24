//! Port of Go `pkg/platform/kick/actions_test.go`.

use std::sync::atomic::{AtomicBool, AtomicU16, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::extract::State;
use axum::http::{HeaderMap, StatusCode};
use axum::response::IntoResponse;
use axum::routing::{get, patch, post};
use axum::{Json, Router};
use chrono::{TimeDelta, Utc};
use parking_lot::Mutex;
use serde_json::{json, Value};
use tc_secrets::MemoryStore;
use tokio::net::TcpListener;

use crate::connector::Connector;
use crate::oauth::{required_scopes_for_action, OAuthManager, TokenData};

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
async fn kick_send_chat_message() {
    let got_req: Arc<Mutex<Option<Value>>> = Arc::new(Mutex::new(None));
    let got_req_srv = Arc::clone(&got_req);

    let app = Router::new().route(
        "/chat",
        post(move |headers: HeaderMap, Json(body): Json<Value>| {
            let got_req = Arc::clone(&got_req_srv);
            async move {
                let auth = headers
                    .get("authorization")
                    .and_then(|v| v.to_str().ok())
                    .unwrap_or("");
                assert_eq!(auth, "Bearer kick-tok");
                *got_req.lock() = Some(body);
                StatusCode::OK
            }
        }),
    );
    let (url, _srv) = spawn_router(app).await;

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("kick-cid", "kick-sec", store);
    oauth.set_endpoints(
        Some(&format!("{url}/oauth/authorize")),
        Some(&format!("{url}/oauth/token")),
        Some(&url),
    );
    oauth
        .save_token(&TokenData {
            access_token: "kick-tok".into(),
            broadcaster_user_id: 7788,
            expires_at: Utc::now() + TimeDelta::hours(1),
            ..Default::default()
        })
        .expect("save_token");

    let conn = Connector::new(None, None, None);
    conn.set_public_api_base_url(&url);
    conn.set_http_client(reqwest::Client::new());
    conn.set_oauth_manager(oauth);

    conn.send_chat_message("Hello Kick!", "msg-9")
        .await
        .expect("send_chat_message");

    let req = got_req.lock().clone().expect("captured request");
    assert_eq!(req["broadcaster_user_id"], 7788);
    assert_eq!(req["content"], "Hello Kick!");
    assert_eq!(req["reply_to_message_id"], "msg-9");
}

#[tokio::test]
async fn kick_list_custom_rewards() {
    let status_code = Arc::new(AtomicU16::new(200));
    let status_srv = Arc::clone(&status_code);

    let app = Router::new()
        .route(
            "/channels/rewards",
            get(move |State(code): State<Arc<AtomicU16>>| async move {
                let status = StatusCode::from_u16(code.load(Ordering::SeqCst))
                    .unwrap_or(StatusCode::INTERNAL_SERVER_ERROR);
                if status == StatusCode::OK {
                    (
                        status,
                        Json(json!({
                            "data": [{
                                "id": 123,
                                "title": "Drink Water",
                                "cost": 250,
                                "prompt": "Stay hydrated",
                                "is_enabled": true
                            }]
                        })),
                    )
                        .into_response()
                } else {
                    status.into_response()
                }
            }),
        )
        .with_state(status_srv);

    let (url, _srv) = spawn_router(app).await;

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("kick-cid", "kick-sec", store);
    oauth.set_endpoints(
        Some(&format!("{url}/oauth/authorize")),
        Some(&format!("{url}/oauth/token")),
        Some(&url),
    );
    oauth
        .save_token(&TokenData {
            access_token: "kick-tok".into(),
            broadcaster_user_id: 7788,
            expires_at: Utc::now() + TimeDelta::hours(1),
            ..Default::default()
        })
        .expect("save_token");

    let conn = Connector::new(None, None, None);
    conn.set_public_api_base_url(&url);
    conn.set_http_client(reqwest::Client::new());
    conn.set_oauth_manager(oauth);

    let rewards = conn
        .list_custom_rewards()
        .await
        .expect("list_custom_rewards");
    assert_eq!(rewards.len(), 1);
    assert_eq!(rewards[0].id, "123");
    assert_eq!(rewards[0].title, "Drink Water");
    assert_eq!(rewards[0].cost, 250);

    // 404 returns empty slice gracefully
    status_code.store(404, Ordering::SeqCst);
    let rewards = conn
        .list_custom_rewards()
        .await
        .expect("list_custom_rewards 404");
    assert!(rewards.is_empty());
}

#[tokio::test]
async fn kick_channel_actions_lookup_and_scopes() {
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("kick-cid", "kick-sec", store);
    oauth
        .save_token(&TokenData {
            access_token: "kick-tok".into(),
            broadcaster_user_id: 7788,
            scope: "user:read channel:read chat:write".into(),
            expires_at: Utc::now() + TimeDelta::hours(1),
            ..Default::default()
        })
        .expect("save_token");

    assert!(oauth.has_scope("chat:write"));
    assert!(!oauth.has_scope("channel:write"));
    assert_eq!(
        oauth.missing_scopes(required_scopes_for_action("update_channel_info")),
        vec!["channel:write"]
    );
    assert_eq!(
        oauth.missing_scopes(required_scopes_for_action("toggle_reward")),
        vec!["channel:rewards:write"]
    );
    assert_eq!(
        oauth.missing_scopes(required_scopes_for_action("ad_break")),
        vec!["ads:write"]
    );

    let patch_channel: Arc<Mutex<Option<Value>>> = Arc::new(Mutex::new(None));
    let patch_reward: Arc<Mutex<Option<Value>>> = Arc::new(Mutex::new(None));
    let post_ad_break: Arc<Mutex<Option<Value>>> = Arc::new(Mutex::new(None));

    let pc = Arc::clone(&patch_channel);
    let pr = Arc::clone(&patch_reward);
    let pa = Arc::clone(&post_ad_break);

    let app = Router::new()
        .route(
            "/channels",
            get(|| async {
                Json(json!({
                    "data": [{
                        "broadcaster_user_id": 9901,
                        "slug": "friendkick",
                        "stream_title": "Chill Coding",
                        "category": { "id": 42, "name": "Software Development" }
                    }]
                }))
            })
            .patch(move |Json(body): Json<Value>| {
                let pc = Arc::clone(&pc);
                async move {
                    *pc.lock() = Some(body);
                    StatusCode::NO_CONTENT
                }
            }),
        )
        .route(
            "/categories",
            get(|| async {
                Json(json!({
                    "data": [{ "id": 42, "name": "Software Development" }]
                }))
            }),
        )
        .route(
            "/channels/rewards",
            get(|| async {
                Json(json!({
                    "data": [{ "id": 123, "title": "Hydrate", "cost": 250, "is_enabled": true }]
                }))
            }),
        )
        .route(
            "/channels/rewards/123",
            patch(move |Json(body): Json<Value>| {
                let pr = Arc::clone(&pr);
                async move {
                    *pr.lock() = Some(body);
                    StatusCode::NO_CONTENT
                }
            }),
        )
        .route(
            "/ads/ad-break",
            post(move |Json(body): Json<Value>| {
                let pa = Arc::clone(&pa);
                async move {
                    *pa.lock() = Some(body);
                    StatusCode::NO_CONTENT
                }
            }),
        )
        .route(
            "/oauth/token",
            post(|| async {
                Json(json!({
                    "access_token": "kick-tok-2",
                    "refresh_token": "kick-ref-2",
                    "expires_in": 3600
                }))
            }),
        );

    let (url, _srv) = spawn_router(app).await;

    oauth.set_endpoints(
        Some(&format!("{url}/oauth/authorize")),
        Some(&format!("{url}/oauth/token")),
        Some(&url),
    );
    oauth.set_http_client(reqwest::Client::new());

    let conn = Connector::new(None, None, None);
    conn.set_public_api_base_url(&url);
    conn.set_http_client(reqwest::Client::new());
    conn.set_oauth_manager(oauth.clone());

    let info = conn
        .lookup_channel("@FriendKick")
        .await
        .expect("lookup_channel")
        .expect("channel found");
    assert_eq!(info.broadcaster_user_id, 9901);
    assert_eq!(info.stream_title, "Chill Coding");
    assert_eq!(info.category, "Software Development");

    let cat_id = conn
        .resolve_category_id("Software Development")
        .await
        .expect("resolve_category_id");
    assert_eq!(cat_id, 42);

    conn.update_channel_info(
        "Updated Kick Stream",
        "Software Development",
        &["go".into(), "coding".into()],
    )
    .await
    .expect("update_channel_info");
    {
        let body = patch_channel.lock().clone().expect("patch_channel body");
        assert_eq!(body["stream_title"], "Updated Kick Stream");
        assert_eq!(body["category_id"], 42);
    }

    let title = conn
        .update_custom_reward_state("Hydrate", "disable")
        .await
        .expect("update_custom_reward_state");
    assert_eq!(title, "Hydrate");
    {
        let body = patch_reward.lock().clone().expect("patch_reward body");
        assert_eq!(body["is_enabled"], false);
    }

    conn.start_ad_break(90).await.expect("start_ad_break");
    {
        let body = post_ad_break.lock().clone().expect("post_ad_break body");
        assert_eq!(body["broadcaster_user_id"], 7788);
        assert_eq!(body["duration"], 90);
    }

    // Refresh without "scope" in JSON response preserves previous scopes.
    let refreshed = oauth.refresh_token("old-ref").await.expect("refresh_token");
    assert_eq!(refreshed.scope, "user:read channel:read chat:write");

    // exchange_code notifies registered auth-change listeners.
    let auth_changed = Arc::new(AtomicBool::new(false));
    let ac = Arc::clone(&auth_changed);
    oauth.add_on_auth_change(Arc::new(move || {
        ac.store(true, Ordering::SeqCst);
    }));
    let _ = oauth
        .exchange_code(
            "auth-code",
            "http://localhost:54321/kick/callback",
            "verifier",
        )
        .await
        .expect("exchange_code");
    tokio::time::sleep(Duration::from_millis(10)).await;
    assert!(
        auth_changed.load(Ordering::SeqCst),
        "expected notify_auth_change on Kick exchange_code completion"
    );
}
