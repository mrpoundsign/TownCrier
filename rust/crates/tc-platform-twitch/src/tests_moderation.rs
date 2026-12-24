use std::collections::HashMap;
use std::sync::Arc;

use axum::body::Bytes;
use axum::extract::{Query, State};
use axum::http::StatusCode;
use axum::routing::{delete, get, post};
use axum::{Json, Router};
use parking_lot::Mutex;
use serde_json::{json, Value};
use tc_secrets::MemoryStore;
use tokio::net::TcpListener;

use crate::connector::Connector;
use crate::moderation::parse_automod_event;
use crate::oauth::{OAuthManager, TokenResponse};

#[test]
fn parse_automod_event_cases() {
    let hold_raw = json!({
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "user_id": "2002",
        "user_login": "toxictroll99",
        "user_name": "ToxicTroll99",
        "message_id": "msg-hold-1",
        "message": {"text": "what the heck is wrong with this boss fight?!"},
        "reason": "automod",
        "automod": {"category": "aggression", "level": 2},
        "held_at": "2026-10-23T07:28:14Z"
    });
    let ev = parse_automod_event("automod.message.hold", &hold_raw, "fallback")
        .unwrap()
        .expect("hold");
    assert_eq!(ev.message_id, "msg-hold-1");
    assert_eq!(ev.user_login, "toxictroll99");
    assert_eq!(ev.user_name, "ToxicTroll99");
    assert_eq!(ev.reason, "AutoMod: aggression (Lvl 2)");
    assert_eq!(ev.status, "PENDING");

    let blocked_raw = json!({
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "user_id": "3003",
        "user_login": "cryptobot_promo",
        "user_name": "CryptoBot_Promo",
        "message_id": "msg-hold-2",
        "message": {"text": "Buy cheap followers now"},
        "reason": "blocked_term",
        "blocked_term": {
            "terms_found": [{"boundary": {"start_pos": 0, "end_pos": 8}}]
        },
        "held_at": "2026-10-23T07:27:19Z"
    });
    let ev2 = parse_automod_event("automod.message.hold", &blocked_raw, "fallback")
        .unwrap()
        .expect("blocked");
    assert_eq!(ev2.reason, r#"Blocked Term: "Buy cheap""#);

    let update_raw = json!({
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "user_id": "2002",
        "user_login": "toxictroll99",
        "user_name": "ToxicTroll99",
        "message_id": "msg-hold-1",
        "message": {"text": "what the heck is wrong with this boss fight?!"},
        "status": "APPROVED"
    });
    let ev3 = parse_automod_event("automod.message.update", &update_raw, "fallback")
        .unwrap()
        .expect("update");
    assert_eq!(ev3.status, "APPROVED");
}

#[tokio::test]
async fn helix_moderation_endpoints() {
    #[derive(Default)]
    struct St {
        deleted_msg_id: String,
        ban_user_id: String,
        ban_duration: i32,
        ban_reason: String,
        automod_id: String,
        automod_act: String,
    }
    let st = Arc::new(Mutex::new(St::default()));
    let app = Router::new()
        .route(
            "/validate",
            get(|| async { Json(json!({"user_id":"1001","login":"mrpoundsign"})) }),
        )
        .route(
            "/helix/moderation/chat",
            delete(|State(st): State<Arc<Mutex<St>>>, Query(q): Query<HashMap<String, String>>| async move {
                st.lock().deleted_msg_id = q.get("message_id").cloned().unwrap_or_default();
                StatusCode::NO_CONTENT
            }),
        )
        .route(
            "/helix/moderation/bans",
            post(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                let v: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
                let mut s = st.lock();
                s.ban_user_id = v["data"]["user_id"].as_str().unwrap_or("").to_string();
                s.ban_duration = v["data"]["duration"].as_i64().unwrap_or(0) as i32;
                s.ban_reason = v["data"]["reason"].as_str().unwrap_or("").to_string();
                let uid = s.ban_user_id.clone();
                Json(json!({"data":[{"user_id": uid}]}))
            }),
        )
        .route(
            "/helix/moderation/automod/message",
            post(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                let v: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
                let mut s = st.lock();
                s.automod_id = v["msg_id"].as_str().unwrap_or("").to_string();
                s.automod_act = v["action"].as_str().unwrap_or("").to_string();
                StatusCode::NO_CONTENT
            }),
        )
        .with_state(st.clone());

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    let base = format!("http://{addr}");

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("test-client", store);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-123".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_channel_and_broadcaster_for_test("mrpoundsign", "");
    conn.set_event_sub_endpoints(
        "",
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );

    conn.delete_chat_message("msg-999").await.unwrap();
    assert_eq!(st.lock().deleted_msg_id, "msg-999");

    conn.ban_or_timeout_user("2002", "toxictroll99", 600, "Aggression")
        .await
        .unwrap();
    {
        let s = st.lock();
        assert_eq!(s.ban_user_id, "2002");
        assert_eq!(s.ban_duration, 600);
        assert_eq!(s.ban_reason, "Aggression");
    }

    conn.ban_or_timeout_user("3003", "cryptobot", 0, "Spam bot")
        .await
        .unwrap();
    {
        let s = st.lock();
        assert_eq!(s.ban_user_id, "3003");
        assert_eq!(s.ban_duration, 0);
        assert_eq!(s.ban_reason, "Spam bot");
    }

    conn.resolve_automod_message("msg-hold-1", "ALLOW")
        .await
        .unwrap();
    {
        let s = st.lock();
        assert_eq!(s.automod_id, "msg-hold-1");
        assert_eq!(s.automod_act, "ALLOW");
    }
}

#[tokio::test]
async fn resolve_automod_message_not_found() {
    let app = Router::new()
        .route(
            "/validate",
            get(|| async { Json(json!({"user_id":"1001","login":"mrpoundsign"})) }),
        )
        .route(
            "/helix/moderation/automod/message",
            post(|| async {
                (
                    StatusCode::NOT_FOUND,
                    Json(
                        json!({"error":"Not Found","status":404,"message":"msg_id was not found"}),
                    ),
                )
            }),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    let base = format!("http://{addr}");

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("test-client", store);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-123".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_channel_and_broadcaster_for_test("mrpoundsign", "");
    conn.set_event_sub_endpoints(
        "",
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );

    let err = conn
        .resolve_automod_message("expired-msg-1", "ALLOW")
        .await
        .unwrap_err();
    assert!(err.is_automod_not_found(), "got {err:?}");
}
