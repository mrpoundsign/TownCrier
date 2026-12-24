//! Unit tests mirroring `internal/app/moderation_test.go` (2).

use std::sync::Arc;

use axum::http::StatusCode;
use axum::routing::{get, post};
use axum::{Json, Router};
use chrono::Utc;
use tc_config::Config;
use tc_eventlog::{
    EventOutcome, Manager as EventLogManager, QueryFilter, RetentionPolicy, SqliteBackend,
};
use tc_platform_twitch::{
    AutoModHoldEvent, TokenResponse, SECRET_TWITCH_USER_ID, SECRET_TWITCH_USER_LOGIN,
};
use tc_secrets::SecretStore;
use tempfile::TempDir;
use tokio::net::TcpListener;

use crate::test_helpers::new_test_session;

async fn spawn_automod_404_server() -> (String, tokio::task::JoinHandle<()>) {
    let app = Router::new()
        .route(
            "/validate",
            get(|| async { Json(serde_json::json!({"user_id":"111","login":"streamerchan"})) }),
        )
        .route(
            "/moderation/automod/message",
            post(|| async {
                (
                    StatusCode::NOT_FOUND,
                    Json(serde_json::json!({
                        "error":"Not Found",
                        "status":404,
                        "message":"msg_id was not found"
                    })),
                )
            }),
        );
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (format!("http://{addr}"), handle)
}

#[tokio::test]
async fn resolve_held_message_not_found_removes_stale_and_updates_log() {
    let (base, srv) = spawn_automod_404_server().await;
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    let (s, sec, _) = new_test_session(cfg);

    let tmp = TempDir::new().unwrap();
    let db_path = tmp.path().join("automod_404.db");
    let backend = SqliteBackend::new(&db_path.to_string_lossy()).unwrap();
    let mgr = Arc::new(EventLogManager::new(
        RetentionPolicy {
            chat_retention_days: 30,
            event_retention_days: 90,
            now: None,
        },
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(mgr.clone()));

    s.twitch_oauth()
        .save_tokens(&TokenResponse {
            access_token: "tok-mod".into(),
            expires_in: 3600,
            scope: vec!["moderator:manage:automod".into()],
            ..Default::default()
        })
        .unwrap();
    sec.set(SECRET_TWITCH_USER_ID, "111").unwrap();
    sec.set(SECRET_TWITCH_USER_LOGIN, "streamerchan").unwrap();
    s.twitch_connector()
        .set_event_sub_endpoints("", &base, &format!("{base}/validate"), None);
    s.twitch_connector().set_channel("streamerchan").unwrap();

    s.handle_auto_mod_hold(Some(&AutoModHoldEvent {
        message_id: "expired-hold-1".into(),
        broadcaster_user_id: "111".into(),
        broadcaster_user_login: "streamerchan".into(),
        user_id: "222".into(),
        user_login: "chatter".into(),
        user_name: "Chatter".into(),
        channel: "streamerchan".into(),
        text: "flagged text".into(),
        reason: "AutoMod: sexwords (Lvl 1)".into(),
        status: "PENDING".into(),
        held_at: Utc::now(),
    }));
    assert_eq!(s.held_messages().len(), 1);

    let err = s
        .resolve_held_message("expired-hold-1", "ALLOW")
        .await
        .unwrap_err();
    assert!(
        err.to_lowercase().contains("not found") || err.to_lowercase().contains("404"),
        "unexpected err: {err}"
    );
    assert!(s.held_messages().is_empty());

    let res = mgr
        .query(&QueryFilter {
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries.len(), 1);
    assert_eq!(res.entries[0].outcome, EventOutcome::DroppedModeration);
    assert_eq!(
        res.entries[0].outcome_detail,
        "AutoMod Expired / Already Resolved"
    );

    s.close();
    srv.abort();
}

#[tokio::test]
async fn resolve_held_message_late_404_does_not_overwrite_approved_outcome() {
    let (base, srv) = spawn_automod_404_server().await;
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    let (s, sec, _) = new_test_session(cfg);

    let tmp = TempDir::new().unwrap();
    let db_path = tmp.path().join("automod_late_404.db");
    let backend = SqliteBackend::new(&db_path.to_string_lossy()).unwrap();
    let mgr = Arc::new(EventLogManager::new(
        RetentionPolicy {
            chat_retention_days: 30,
            event_retention_days: 90,
            now: None,
        },
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(mgr.clone()));

    s.twitch_oauth()
        .save_tokens(&TokenResponse {
            access_token: "tok-mod".into(),
            expires_in: 3600,
            scope: vec!["moderator:manage:automod".into()],
            ..Default::default()
        })
        .unwrap();
    sec.set(SECRET_TWITCH_USER_ID, "111").unwrap();
    sec.set(SECRET_TWITCH_USER_LOGIN, "streamerchan").unwrap();
    s.twitch_connector()
        .set_event_sub_endpoints("", &base, &format!("{base}/validate"), None);
    s.twitch_connector().set_channel("streamerchan").unwrap();

    s.handle_auto_mod_hold(Some(&AutoModHoldEvent {
        message_id: "already-approved-1".into(),
        broadcaster_user_id: "111".into(),
        broadcaster_user_login: "streamerchan".into(),
        user_id: "222".into(),
        user_login: "chatter".into(),
        user_name: "Chatter".into(),
        channel: "streamerchan".into(),
        text: "flagged text".into(),
        reason: "AutoMod: sexwords (Lvl 1)".into(),
        status: "PENDING".into(),
        held_at: Utc::now(),
    }));
    s.handle_auto_mod_hold(Some(&AutoModHoldEvent {
        message_id: "already-approved-1".into(),
        broadcaster_user_id: "111".into(),
        broadcaster_user_login: "streamerchan".into(),
        user_id: "222".into(),
        user_login: "chatter".into(),
        user_name: "Chatter".into(),
        channel: "streamerchan".into(),
        text: "flagged text".into(),
        reason: String::new(),
        status: "APPROVED".into(),
        held_at: Utc::now(),
    }));
    assert!(s.held_messages().is_empty());

    let err = s
        .resolve_held_message("already-approved-1", "ALLOW")
        .await
        .unwrap_err();
    assert!(
        err.to_lowercase().contains("not found") || err.to_lowercase().contains("404"),
        "unexpected err: {err}"
    );

    let res = mgr
        .query(&QueryFilter {
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    let held = res
        .entries
        .iter()
        .find(|e| e.id == "held-already-approved-1")
        .expect("held entry missing");
    assert_eq!(held.outcome_detail, "AutoMod Approved");

    s.close();
    srv.abort();
}
