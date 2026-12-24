use std::sync::Arc;

use axum::extract::Query;
use axum::http::{HeaderMap, StatusCode};
use axum::routing::{get, post};
use axum::{Json, Router};
use chrono::{TimeDelta, Utc};
use parking_lot::Mutex;
use serde::Deserialize;
use serde_json::{json, Value};
use tc_secrets::MemoryStore;
use tokio::net::TcpListener;

use crate::actions::YouTubeLiveChatMessageInsertRequest;
use crate::connector::Connector;
use crate::oauth::{OAuthManager, TokenData};

/// Go parity: `actions_test.go::TestYouTubeSendChatMessage`
#[tokio::test]
async fn youtube_send_chat_message() {
    let got_chat_id = Arc::new(Mutex::new(String::new()));
    let got_text = Arc::new(Mutex::new(String::new()));

    let cid = Arc::clone(&got_chat_id);
    let txt = Arc::clone(&got_text);

    let app = Router::new().route(
        "/liveChat/messages",
        post(
            move |headers: HeaderMap, Json(req): Json<YouTubeLiveChatMessageInsertRequest>| {
                let cid = Arc::clone(&cid);
                let txt = Arc::clone(&txt);
                async move {
                    assert_eq!(
                        headers.get("authorization").and_then(|v| v.to_str().ok()),
                        Some("Bearer yt-tok")
                    );
                    *cid.lock() = req.snippet.live_chat_id;
                    *txt.lock() = req.snippet.text_message_details.message_text;
                    StatusCode::OK
                }
            },
        ),
    );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let api_base = format!("http://{}", listener.local_addr().unwrap());
    let srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("yt-cid", "", store);
    oauth
        .save_token(&TokenData {
            access_token: "yt-tok".into(),
            refresh_token: "yt-ref".into(),
            expires_at: Some(Utc::now() + TimeDelta::hours(1)),
            ..Default::default()
        })
        .unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_api_base_url(&api_base);
    conn.set_active_live_chat_id_for_test("LCID-123");
    conn.set_oauth_manager(Some(oauth));

    conn.send_chat_message("Hello YouTube chat!")
        .await
        .expect("send_chat_message failed");
    assert_eq!(*got_chat_id.lock(), "LCID-123");
    assert_eq!(*got_text.lock(), "Hello YouTube chat!");

    srv.abort();
}

#[derive(Deserialize)]
struct CueQuery {
    id: String,
}

/// Go parity: `actions_test.go::TestYouTubeUpdateBroadcastMetadataAndCuepoint`
#[tokio::test]
async fn youtube_update_broadcast_metadata_and_cuepoint() {
    let put_body: Arc<Mutex<Option<Value>>> = Arc::new(Mutex::new(None));
    let cue_body: Arc<Mutex<Option<Value>>> = Arc::new(Mutex::new(None));
    let cue_broadcast_id = Arc::new(Mutex::new(String::new()));

    let put_b = Arc::clone(&put_body);
    let cue_b = Arc::clone(&cue_body);
    let cue_id = Arc::clone(&cue_broadcast_id);

    let app = Router::new()
        .route(
            "/liveBroadcasts",
            get(|headers: HeaderMap| async move {
                assert_eq!(
                    headers.get("authorization").and_then(|v| v.to_str().ok()),
                    Some("Bearer yt-tok")
                );
                Json(json!({
                    "items": [{
                        "id": "bc-123",
                        "snippet": {
                            "title": "Old Title",
                            "description": "Old Desc",
                            "scheduledStartTime": "2026-01-01T00:00:00Z",
                            "liveChatId": "LCID-123"
                        },
                        "status": {
                            "privacyStatus": "public"
                        }
                    }]
                }))
            })
            .put(move |headers: HeaderMap, Json(body): Json<Value>| {
                let put_b = Arc::clone(&put_b);
                async move {
                    assert_eq!(
                        headers.get("authorization").and_then(|v| v.to_str().ok()),
                        Some("Bearer yt-tok")
                    );
                    *put_b.lock() = Some(body);
                    (StatusCode::OK, r#"{"id":"bc-123"}"#)
                }
            }),
        )
        .route(
            "/liveBroadcasts/cuepoint",
            post(
                move |headers: HeaderMap, Query(q): Query<CueQuery>, Json(body): Json<Value>| {
                    let cue_b = Arc::clone(&cue_b);
                    let cue_id = Arc::clone(&cue_id);
                    async move {
                        assert_eq!(
                            headers.get("authorization").and_then(|v| v.to_str().ok()),
                            Some("Bearer yt-tok")
                        );
                        *cue_id.lock() = q.id;
                        *cue_b.lock() = Some(body);
                        (StatusCode::OK, r#"{"cueType":"cueTypeAd"}"#)
                    }
                },
            ),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let api_base = format!("http://{}", listener.local_addr().unwrap());
    let srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("yt-cid", "", store);
    oauth
        .save_token(&TokenData {
            access_token: "yt-tok".into(),
            refresh_token: "yt-ref".into(),
            expires_at: Some(Utc::now() + TimeDelta::hours(1)),
            ..Default::default()
        })
        .unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_api_base_url(&api_base);
    conn.set_active_live_chat_id_for_test("LCID-123");
    conn.set_oauth_manager(Some(oauth));

    conn.update_broadcast_metadata("New Live Title", "Updated description")
        .await
        .expect("update_broadcast_metadata failed");
    let put = put_body.lock().clone().expect("missing PUT body");
    assert_eq!(put["id"], "bc-123");
    assert_eq!(put["snippet"]["title"], "New Live Title");
    assert_eq!(put["snippet"]["description"], "Updated description");

    conn.insert_cuepoint(45)
        .await
        .expect("insert_cuepoint failed");
    assert_eq!(*cue_broadcast_id.lock(), "bc-123");
    let cue = cue_body.lock().clone().expect("missing cuepoint body");
    assert_eq!(cue["cueType"], "cueTypeAd");
    assert_eq!(cue["durationSecs"], 45);

    srv.abort();
}
