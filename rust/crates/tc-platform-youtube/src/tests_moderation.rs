use std::collections::HashMap;
use std::sync::atomic::{AtomicI32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::extract::Query;
use axum::http::{HeaderMap, StatusCode};
use axum::routing::{delete, get, post};
use axum::{Form, Json, Router};
use chrono::{TimeDelta, Utc};
use parking_lot::Mutex;
use serde::Deserialize;
use serde_json::json;
use tc_chat::{Event, ModerationAction, ModerationEvent};
use tc_secrets::MemoryStore;
use tokio::net::TcpListener;
use tokio::sync::mpsc;
use url::Url;

use crate::connector::{ConnectionStatus, Connector};
use crate::moderation::{normalize_data_api_message_id, YouTubeLiveChatBanRequest};
use crate::oauth::{OAuthManager, TokenData, DEFAULT_YOUTUBE_SCOPE};

/// Go parity: `moderation_test.go::TestYouTubeOAuthPKCEAndRefresh`
#[tokio::test]
async fn youtube_oauth_pkce_and_refresh() {
    let store = Arc::new(MemoryStore::new());
    let mgr = OAuthManager::new("", "", store);
    assert!(
        !mgr.has_token(),
        "expected has_token() == false before authentication"
    );

    let app = Router::new()
        .route(
            "/channels",
            get(|| async {
                Json(json!({
                    "items": [{
                        "id": "UC_TEST_1",
                        "snippet": {
                            "title": "MrPoundSign",
                            "customUrl": "@mrpoundsign"
                        }
                    }]
                }))
            }),
        )
        .route(
            "/token",
            post(|Form(form): Form<HashMap<String, String>>| async move {
                let grant_type = form.get("grant_type").map(String::as_str).unwrap_or("");
                match grant_type {
                    "authorization_code" => {
                        let code = form.get("code").map(String::as_str).unwrap_or("");
                        let verifier = form.get("code_verifier").map(String::as_str).unwrap_or("");
                        if code != "test-auth-code" || verifier.is_empty() {
                            return (
                                StatusCode::BAD_REQUEST,
                                Json(json!({"error": "invalid_grant"})),
                            );
                        }
                        (
                            StatusCode::OK,
                            Json(json!({
                                "access_token": "yt-access-1",
                                "refresh_token": "yt-refresh-1",
                                "expires_in": 3600,
                                "token_type": "Bearer",
                                "scope": DEFAULT_YOUTUBE_SCOPE
                            })),
                        )
                    }
                    "refresh_token" => {
                        let ref_tok = form.get("refresh_token").map(String::as_str).unwrap_or("");
                        if ref_tok != "yt-refresh-1" {
                            return (
                                StatusCode::BAD_REQUEST,
                                Json(json!({"error": "invalid_grant"})),
                            );
                        }
                        (
                            StatusCode::OK,
                            Json(json!({
                                "access_token": "yt-access-refreshed",
                                "expires_in": 3600,
                                "token_type": "Bearer",
                                "scope": DEFAULT_YOUTUBE_SCOPE
                            })),
                        )
                    }
                    _ => (
                        StatusCode::BAD_REQUEST,
                        Json(json!({"error": "unsupported_grant_type"})),
                    ),
                }
            }),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let srv_url = format!("http://{}", listener.local_addr().unwrap());
    let srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    mgr.set_endpoints(format!("{srv_url}/auth"), format!("{srv_url}/token"));
    mgr.set_api_base_url(&srv_url);

    let mut tok = tokio::time::timeout(
        Duration::from_secs(5),
        mgr.authenticate_pkce(Some(|auth_url: &str| {
            let parsed = Url::parse(auth_url).map_err(crate::YouTubeError::Url)?;
            let redirect_uri = parsed
                .query_pairs()
                .find(|(k, _)| k == "redirect_uri")
                .map(|(_, v)| v.into_owned())
                .unwrap();
            let state = parsed
                .query_pairs()
                .find(|(k, _)| k == "state")
                .map(|(_, v)| v.into_owned())
                .unwrap();
            tokio::spawn(async move {
                let mut cb = Url::parse(&redirect_uri).unwrap();
                cb.query_pairs_mut()
                    .append_pair("code", "test-auth-code")
                    .append_pair("state", &state);
                let _ = reqwest::get(cb.as_str()).await;
            });
            Ok(())
        })),
    )
    .await
    .expect("authenticate_pkce timed out")
    .expect("authenticate_pkce failed");

    assert_eq!(tok.access_token, "yt-access-1");
    assert_eq!(tok.refresh_token, "yt-refresh-1");
    assert_eq!(tok.channel_id, "UC_TEST_1");
    assert_eq!(tok.channel_handle, "@mrpoundsign");
    assert!(mgr.has_token());

    // Expire access token and verify auto-refresh via get_valid_access_token
    tok.expires_at = Some(Utc::now() - TimeDelta::minutes(1));
    mgr.save_token(&tok).unwrap();

    let valid_tok = mgr
        .get_valid_access_token()
        .await
        .expect("get_valid_access_token failed");
    assert_eq!(valid_tok, "yt-access-refreshed");

    mgr.disconnect().await.expect("disconnect failed");
    assert!(!mgr.has_token());

    srv.abort();
}

#[derive(Deserialize)]
struct DeleteMsgQuery {
    id: String,
}

/// Go parity: `moderation_test.go::TestYouTubeModerationEndpoints`
#[tokio::test]
async fn youtube_moderation_endpoints() {
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("", "", store);
    oauth
        .save_token(&TokenData {
            access_token: "yt-mod-token".into(),
            refresh_token: "yt-refresh-token".into(),
            expires_at: Some(Utc::now() + TimeDelta::hours(1)),
            ..Default::default()
        })
        .unwrap();

    let video_lookup_calls = Arc::new(AtomicI32::new(0));
    let deleted_msg_id = Arc::new(Mutex::new(String::new()));
    let last_ban_type = Arc::new(Mutex::new(String::new()));
    let last_ban_duration = Arc::new(AtomicI32::new(-1));
    let last_banned_channel_id = Arc::new(Mutex::new(String::new()));

    let vlc = Arc::clone(&video_lookup_calls);
    let dmi = Arc::clone(&deleted_msg_id);
    let lbt = Arc::clone(&last_ban_type);
    let lbd = Arc::clone(&last_ban_duration);
    let lbc = Arc::clone(&last_banned_channel_id);

    let app = Router::new()
        .route(
            "/videos",
            get(move |headers: HeaderMap| {
                let vlc = Arc::clone(&vlc);
                async move {
                    if headers.get("authorization").and_then(|v| v.to_str().ok())
                        != Some("Bearer yt-mod-token")
                    {
                        return (StatusCode::UNAUTHORIZED, Json(json!({})));
                    }
                    vlc.fetch_add(1, Ordering::SeqCst);
                    (
                        StatusCode::OK,
                        Json(json!({
                            "items": [{
                                "liveStreamingDetails": {
                                    "activeLiveChatId": "CG0KC2xpdmUtY2hhdC0x"
                                }
                            }]
                        })),
                    )
                }
            }),
        )
        .route(
            "/liveChat/messages",
            delete(move |headers: HeaderMap, Query(q): Query<DeleteMsgQuery>| {
                let dmi = Arc::clone(&dmi);
                async move {
                    if headers.get("authorization").and_then(|v| v.to_str().ok())
                        != Some("Bearer yt-mod-token")
                    {
                        return StatusCode::UNAUTHORIZED;
                    }
                    *dmi.lock() = q.id;
                    StatusCode::NO_CONTENT
                }
            }),
        )
        .route(
            "/liveChat/bans",
            post(
                move |headers: HeaderMap, Json(req): Json<YouTubeLiveChatBanRequest>| {
                    let lbt = Arc::clone(&lbt);
                    let lbd = Arc::clone(&lbd);
                    let lbc = Arc::clone(&lbc);
                    async move {
                        if headers.get("authorization").and_then(|v| v.to_str().ok())
                            != Some("Bearer yt-mod-token")
                        {
                            return (StatusCode::UNAUTHORIZED, "unauthorized");
                        }
                        if req.snippet.live_chat_id != "CG0KC2xpdmUtY2hhdC0x" {
                            return (StatusCode::BAD_REQUEST, "unexpected liveChatId");
                        }
                        *lbt.lock() = req.snippet.ban_type;
                        lbd.store(req.snippet.ban_duration_seconds, Ordering::SeqCst);
                        *lbc.lock() = req.snippet.banned_user_details.channel_id;
                        (StatusCode::OK, r#"{"id":"ban-1"}"#)
                    }
                },
            ),
        )
        .route(
            "/liveBroadcasts",
            get(|headers: HeaderMap| async move {
                if headers.get("authorization").and_then(|v| v.to_str().ok())
                    != Some("Bearer yt-mod-token")
                {
                    return (StatusCode::UNAUTHORIZED, Json(json!({})));
                }
                (
                    StatusCode::OK,
                    Json(json!({
                        "items": [{
                            "id": "unlisted-video-999",
                            "snippet": {
                                "title": "Unlisted Stream",
                                "liveChatId": "CG0KC3VubGlzdGVkLWNoYXQ",
                                "isDefaultBroadcast": false
                            }
                        }]
                    })),
                )
            }),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let api_base = format!("http://{}", listener.local_addr().unwrap());
    let srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_api_base_url(&api_base);
    conn.set_active_video_id_for_test("dQw4w9WgXcQ");

    // 1. DeleteChatMessage
    conn.delete_chat_message("LCC.CikqJwoYVUNfVEVTVC1Nlc3NhZ2UtSUQtMTIzNDU")
        .await
        .expect("delete_chat_message failed");
    assert_eq!(
        *deleted_msg_id.lock(),
        "LCC.CikqJwoYVUNfVEVTVC1Nlc3NhZ2UtSUQtMTIzNDU"
    );

    // 2. Temporary Timeout (300s) -> resolves liveChatId once
    conn.ban_or_timeout_user("UC_TROLL_CHANNEL_ID", 300)
        .await
        .expect("ban_or_timeout_user timeout failed");
    assert_eq!(*last_ban_type.lock(), "temporary");
    assert_eq!(last_ban_duration.load(Ordering::SeqCst), 300);
    assert_eq!(*last_banned_channel_id.lock(), "UC_TROLL_CHANNEL_ID");

    // 3. Permanent Ban (0s) -> reuses cached liveChatId (0 additional /videos lookups)
    conn.ban_or_timeout_user("UC_TROLL_CHANNEL_ID", 0)
        .await
        .expect("ban_or_timeout_user ban failed");
    assert_eq!(*last_ban_type.lock(), "permanent");
    assert_eq!(last_ban_duration.load(Ordering::SeqCst), 0);
    assert_eq!(
        video_lookup_calls.load(Ordering::SeqCst),
        1,
        "expected exactly 1 /videos lookup call (cached across stream)"
    );

    // 4. Authenticated Broadcast Discovery (Unlisted stream detection)
    let streams = conn
        .discover_authenticated_broadcasts()
        .await
        .expect("discover_authenticated_broadcasts failed");
    assert!(!streams.is_empty());
    assert_eq!(streams[0].video_id, "unlisted-video-999");
    assert_eq!(streams[0].live_chat_id, "CG0KC3VubGlzdGVkLWNoYXQ");

    srv.abort();
}

/// Go parity: `moderation_test.go::TestConnectorPrivateStreamDataAPIFallback`
#[tokio::test]
async fn connector_private_stream_data_api_fallback() {
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("", "", store);
    oauth
        .save_token(&TokenData {
            access_token: "yt-private-token".into(),
            refresh_token: "yt-refresh-token".into(),
            expires_at: Some(Utc::now() + TimeDelta::hours(1)),
            channel_id: "UC_BROADCASTER_1".into(),
            channel_title: "Broadcaster".into(),
            channel_handle: "@broadcaster".into(),
            ..Default::default()
        })
        .unwrap();

    let now_iso = Utc::now().to_rfc3339();
    let chat_poll_calls = Arc::new(AtomicI32::new(0));
    let cpc = Arc::clone(&chat_poll_calls);
    let now_iso_clone = now_iso.clone();

    let private_html = r#"<html><script>var ytcfg = {"INNERTUBE_API_KEY":"testKey"}; var ytInitialPlayerResponse = {"playabilityStatus":{"status":"LOGIN_REQUIRED","reason":"This is a private video."},"videoDetails":{"videoId":"private-vid-123","isLive":false}};</script></html>"#;

    let app = Router::new()
        .route(
            "/broadcaster/live",
            get(move || async move { private_html }),
        )
        .route("/watch", get(move || async move { private_html }))
        .route(
            "/liveBroadcasts",
            get(|headers: HeaderMap| async move {
                if headers.get("authorization").and_then(|v| v.to_str().ok())
                    != Some("Bearer yt-private-token")
                {
                    return (StatusCode::UNAUTHORIZED, Json(json!({})));
                }
                (
                    StatusCode::OK,
                    Json(json!({
                        "items": [
                            {
                                "id": "old-completed-vid",
                                "snippet": {
                                    "title": "Yesterday Stream",
                                    "liveChatId": "CG0KC29sZC1jaGF0"
                                },
                                "status": {
                                    "lifeCycleStatus": "complete",
                                    "privacyStatus": "public"
                                }
                            },
                            {
                                "id": "private-vid-123",
                                "snippet": {
                                    "title": "Private Test Stream",
                                    "liveChatId": "CG0KC3ByaXZhdGUtY2hhdC0xMjM"
                                },
                                "status": {
                                    "lifeCycleStatus": "testing",
                                    "privacyStatus": "private"
                                }
                            }
                        ]
                    })),
                )
            }),
        )
        .route(
            "/liveChat/messages",
            get(
                move |headers: HeaderMap, Query(q): Query<HashMap<String, String>>| {
                    let cpc = Arc::clone(&cpc);
                    let now_iso = now_iso_clone.clone();
                    async move {
                        if headers.get("authorization").and_then(|v| v.to_str().ok())
                            != Some("Bearer yt-private-token")
                        {
                            return (StatusCode::UNAUTHORIZED, Json(json!({})));
                        }
                        if q.get("liveChatId").map(String::as_str)
                            != Some("CG0KC3ByaXZhdGUtY2hhdC0xMjM")
                        {
                            return (StatusCode::BAD_REQUEST, Json(json!({})));
                        }
                        let call_num = cpc.fetch_add(1, Ordering::SeqCst) + 1;
                        if call_num == 1 {
                            (
                                StatusCode::OK,
                                Json(json!({
                                    "nextPageToken": "page-2",
                                    "pollingIntervalMillis": 2000,
                                    "items": [
                                        {
                                            "id": "priv-msg-1",
                                            "snippet": {
                                                "type": "textMessageEvent",
                                                "liveChatId": "CG0KC3ByaXZhdGUtY2hhdC0xMjM",
                                                "authorChannelId": "UC_BROADCASTER_1",
                                                "publishedAt": now_iso,
                                                "displayMessage": "Testing my private stream chat!",
                                                "textMessageDetails": {
                                                    "messageText": "Testing my private stream chat!"
                                                }
                                            },
                                            "authorDetails": {
                                                "channelId": "UC_BROADCASTER_1",
                                                "displayName": "@Broadcaster",
                                                "isChatOwner": true,
                                                "isChatModerator": false,
                                                "isChatSponsor": false,
                                                "isVerified": true
                                            }
                                        },
                                        {
                                            "id": "priv-del-1",
                                            "snippet": {
                                                "type": "messageDeletedEvent",
                                                "publishedAt": now_iso,
                                                "messageDeletedDetails": {
                                                    "deletedMessageId": "old-bad-msg-99"
                                                }
                                            }
                                        }
                                    ]
                                })),
                            )
                        } else {
                            (
                                StatusCode::OK,
                                Json(json!({
                                    "offlineAt": now_iso,
                                    "items": []
                                })),
                            )
                        }
                    }
                },
            ),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let base_url = format!("http://{}", listener.local_addr().unwrap());
    let srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let (ev_tx, mut ev_rx) = mpsc::channel::<Event>(4);
    let (mod_tx, mut mod_rx) = mpsc::channel::<ModerationEvent>(4);
    let (st_tx, _st_rx) = mpsc::channel::<ConnectionStatus>(8);

    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            let _ = ev_tx.try_send(ev);
        })),
        Some(Arc::new(move |m| {
            let _ = mod_tx.try_send(m);
        })),
        Some(Arc::new(move |st, _| {
            let _ = st_tx.try_send(st);
        })),
    );
    conn.set_oauth_manager(Some(oauth));
    conn.set_api_base_url(&base_url);
    conn.set_base_url(&base_url);
    conn.set_wait_interval(Duration::from_millis(50));

    // Start with empty target to verify OAuth profile fallback
    conn.start("")
        .expect("Start(\"\") with connected OAuth failed");

    let ev = tokio::time::timeout(Duration::from_secs(3), ev_rx.recv())
        .await
        .expect("timed out waiting for private stream chat event")
        .expect("event channel closed");
    assert_eq!(ev.id, "priv-msg-1");
    assert_eq!(ev.user_name, "Broadcaster");
    assert_eq!(ev.text, "Testing my private stream chat!");
    assert_eq!(ev.roles, vec!["broadcaster", "vip"]);

    let mod_ev = tokio::time::timeout(Duration::from_secs(2), mod_rx.recv())
        .await
        .expect("timed out waiting for moderation event")
        .expect("mod channel closed");
    assert_eq!(mod_ev.action, ModerationAction::DeleteMessage);
    assert_eq!(mod_ev.target_message_id, "old-bad-msg-99");

    let is_live = conn.check_live().await.expect("check_live failed");
    assert!(
        is_live,
        "expected CheckLive() == true for private stream with OAuth"
    );

    conn.stop().await;
    srv.abort();
}

/// Go parity: `moderation_test.go::TestNormalizeDataAPIMessageID`
#[test]
fn normalize_data_api_message_id_cases() {
    let live_chat_id =
        "Cg0KC3dVcGFCM2E3ZFVvKicKGFVDRFhMT1YzUzBHVHdtRDhWOEdQNnc5URILd1VwYUIzYTdkVW8";
    let inner_tube_lcc = "LCC.EhwKGkNPT1ZxS3pPOTVjREZkTVNyUVlkbTRNd0pn";
    let inner_tube_raw = "ChwKGkNPT1ZxS3pPOTVjREZkTVNyUVlkbTRNd0pn";

    let got1 = normalize_data_api_message_id(inner_tube_lcc, live_chat_id);
    let got2 = normalize_data_api_message_id(inner_tube_raw, live_chat_id);
    assert_ne!(
        got1, inner_tube_lcc,
        "expected InnerTube short ID to be upgraded with liveChatID"
    );
    assert_eq!(got1, got2);

    // Already-upgraded Data API IDs (starting with Field 1 tag 0x0a) must be preserved unchanged.
    assert_eq!(normalize_data_api_message_id(&got1, live_chat_id), got1);
}

/// Go parity: `moderation_test.go::TestYouTubeTransientRefreshErrorPreservesTokens`
#[tokio::test]
async fn youtube_transient_refresh_error_preserves_tokens() {
    let app = Router::new().route(
        "/token",
        post(|| async {
            (
                StatusCode::INTERNAL_SERVER_ERROR,
                r#"{"error":"internal_error"}"#,
            )
        }),
    );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let srv_url = format!("http://{}", listener.local_addr().unwrap());
    let srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let store = Arc::new(MemoryStore::new());
    let mgr = OAuthManager::new("cid", "sec", store);
    mgr.set_endpoints(format!("{srv_url}/auth"), format!("{srv_url}/token"));
    mgr.save_token(&TokenData {
        access_token: "yt-acc".into(),
        refresh_token: "yt-ref".into(),
        expires_at: Some(Utc::now() + TimeDelta::hours(1)),
        ..Default::default()
    })
    .unwrap();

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

    srv.abort();
}
