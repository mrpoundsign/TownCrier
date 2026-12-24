//! Port of Go `pkg/platform/kick/kick_test.go`.

use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicI32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::body::Bytes;
use axum::extract::ws::{Message, WebSocketUpgrade};
use axum::extract::Query;
use axum::http::{Method, StatusCode};
use axum::response::IntoResponse;
use axum::routing::{delete, get};
use axum::{Json, Router};
use chrono::{TimeDelta, Utc};
use futures_util::{SinkExt, StreamExt};
use parking_lot::Mutex;
use serde::Deserialize;
use serde_json::{json, Value};
use tc_chat::{Event, EventKind, ModerationAction};
use tc_secrets::MemoryStore;
use tokio::net::TcpListener;

use crate::connector::{normalize_channel_info, ConnectionStatus, Connector};
use crate::error::KickError;
use crate::oauth::{OAuthManager, TokenData};
use crate::parser::{parse_kick_emotes, parse_pusher_frame};

fn fixture_dir() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../testdata/kick")
}

async fn spawn_router(app: Router) -> (String, tokio::task::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("local_addr");
    let url = format!("http://{addr}");
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (url, handle)
}

#[test]
fn normalize_channel_info_cases() {
    let cases = [
        ("mrpoundsign", "mrpoundsign", 0),
        ("@KickStreamer", "kickstreamer", 0),
        ("https://kick.com/testchannel", "testchannel", 0),
        ("27670567", "27670567", 27670567),
        ("testchannel#27670567", "testchannel", 27670567),
        ("", "", 0),
    ];

    for (input, want_slug, want_id) in cases {
        let (slug, info) = normalize_channel_info(input);
        assert_eq!(
            (slug.as_str(), info.chatroom_id),
            (want_slug, want_id),
            "normalize_channel_info({input:?})"
        );
    }
}

#[test]
fn parse_kick_emotes_cases() {
    let raw = "Hello [emote:37226:KEKW] world [emote:12345:PogU]!";
    let (clean, spans) = parse_kick_emotes(raw);

    assert_eq!(clean, "Hello KEKW world PogU!");
    assert_eq!(spans.len(), 2);
    assert_eq!(spans[0].name, "KEKW");
    assert_eq!(spans[0].start, 6);
    assert_eq!(spans[0].end, 10);
    assert_eq!(spans[1].name, "PogU");
    assert_eq!(spans[1].start, 17);
    assert_eq!(spans[1].end, 21);
}

#[test]
fn parse_recorded_kick_fixtures() {
    let dir = fixture_dir();

    // 1. chat_message.json
    let chat_raw = std::fs::read(dir.join("chat_message.json")).expect("read chat_message.json");
    let (ev, mod_ev, _) = parse_pusher_frame(&chat_raw).expect("parse chat_message");
    assert!(mod_ev.is_none());
    let ev = ev.expect("expected chat event");
    assert_eq!(ev.id, "8c2e1f9a-4b3d-4e1a-9c8b-7a6f5e4d3c2b");
    assert_eq!(ev.display_name, "KickViewer_01");
    assert_eq!(ev.user_id, "987654");
    assert_eq!(ev.text, "Hello Kick stream! KEKW let's go");
    assert_eq!(ev.emote_spans.len(), 1);
    assert_eq!(ev.emote_spans[0].name, "KEKW");
    assert_eq!(ev.roles.len(), 3);
    assert_eq!(ev.user_color, "#53fc18");

    // 2. subscription.json
    let sub_raw = std::fs::read(dir.join("subscription.json")).expect("read subscription.json");
    let (sub_ev, _, _) = parse_pusher_frame(&sub_raw).expect("parse subscription");
    let sub_ev = sub_ev.expect("expected sub event");
    assert_eq!(sub_ev.kind, EventKind::Resub);
    assert_eq!(sub_ev.months, 4);
    assert_eq!(sub_ev.display_name, "LoyalKickSub");

    // 3. gifted_subscriptions.json
    let gift_raw = std::fs::read(dir.join("gifted_subscriptions.json"))
        .expect("read gifted_subscriptions.json");
    let (gift_ev, _, _) = parse_pusher_frame(&gift_raw).expect("parse gifted_subscriptions");
    let gift_ev = gift_ev.expect("expected gift_sub event");
    assert_eq!(gift_ev.kind, EventKind::GiftSub);
    assert_eq!(gift_ev.count, 5);
    assert_eq!(gift_ev.display_name, "GenerousGifter");

    // 4. message_deleted.json
    let del_raw =
        std::fs::read(dir.join("message_deleted.json")).expect("read message_deleted.json");
    let (_, del_mod, _) = parse_pusher_frame(&del_raw).expect("parse message_deleted");
    let del_mod = del_mod.expect("expected delete mod event");
    assert_eq!(del_mod.action, ModerationAction::DeleteMessage);
    assert_eq!(
        del_mod.target_message_id,
        "8c2e1f9a-4b3d-4e1a-9c8b-7a6f5e4d3c2b"
    );

    // 5. user_banned.json
    let ban_raw = std::fs::read(dir.join("user_banned.json")).expect("read user_banned.json");
    let (_, ban_mod, _) = parse_pusher_frame(&ban_raw).expect("parse user_banned");
    let ban_mod = ban_mod.expect("expected ban mod event");
    assert_eq!(ban_mod.action, ModerationAction::BanUser);
    assert_eq!(ban_mod.target_user_id, "987654");
}

#[tokio::test]
async fn connector_end_to_end_with_mock_pusher() {
    let chat_fixture = std::fs::read_to_string(fixture_dir().join("chat_message.json"))
        .expect("read chat_message.json");
    let subscribed_channel = Arc::new(Mutex::new(String::new()));
    let sub_srv = Arc::clone(&subscribed_channel);
    let chat_fixture_srv = chat_fixture.clone();

    let app = Router::new()
        .route(
            "/api/v2/channels/testkick/chatroom",
            get(|| async { Json(json!({ "id": 27670567 })) }),
        )
        .route(
            "/pusher",
            get(move |ws: WebSocketUpgrade| {
                let sub_srv = Arc::clone(&sub_srv);
                let chat_fixture = chat_fixture_srv.clone();
                async move {
                    ws.on_upgrade(move |socket| async move {
                        let (mut sink, mut stream) = socket.split();
                        if let Some(Ok(Message::Text(sub_msg))) = stream.next().await {
                            if let Ok(env) = serde_json::from_str::<Value>(&sub_msg) {
                                if let Some(ch) = env
                                    .get("data")
                                    .and_then(|d| d.get("channel"))
                                    .and_then(Value::as_str)
                                {
                                    *sub_srv.lock() = ch.to_string();
                                }
                            }
                        }
                        let _ = sink.send(Message::Text(chat_fixture.into())).await;
                        tokio::time::sleep(Duration::from_millis(100)).await;
                    })
                }
            }),
        );

    let (url, _srv) = spawn_router(app).await;
    let ws_url = format!("ws://{}/pusher", url.trim_start_matches("http://"));

    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let ev_cb = Arc::clone(&events);

    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            ev_cb.lock().push(ev);
        })),
        None,
        None,
    );
    conn.set_endpoints(Some(&url), None, Some(&ws_url), None);
    conn.set_reconnect_delay(Duration::from_millis(50));

    conn.start("testkick").await.expect("start");

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if !events.lock().is_empty() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    conn.stop().await.expect("stop");

    assert_eq!(*subscribed_channel.lock(), "chatrooms.27670567.v2");
    let evs = events.lock();
    assert_eq!(evs.len(), 1);
    assert_eq!(evs[0].text, "Hello Kick stream! KEKW let's go");
}

#[test]
fn parse_kick_follow_and_gift_events() {
    // 1. FollowEvent
    let follow_raw = br#"{"event":"App\\Events\\FollowEvent","data":"{\"username\":\"NewKickFollower\"}","channel":"channel.111222"}"#;
    let (f_ev, _, _) = parse_pusher_frame(follow_raw).expect("parse FollowEvent");
    let f_ev = f_ev.expect("expected follow event");
    assert_eq!(f_ev.kind, EventKind::Follow);
    assert_eq!(f_ev.display_name, "NewKickFollower");

    // 2. KicksGifted
    let gift_raw = br#"{"event":"KicksGifted","data":"{\"sender\":{\"username\":\"KickSupporter\"},\"gift\":{\"name\":\"Sub Bomb\",\"amount\":250},\"message\":\"Great stream!\"}","channel":"chatrooms.27670567.v2"}"#;
    let (g_ev, _, _) = parse_pusher_frame(gift_raw).expect("parse KicksGifted");
    let g_ev = g_ev.expect("expected gift event");
    assert_eq!(g_ev.kind, EventKind::Gift);
    assert_eq!(g_ev.display_name, "KickSupporter");
    assert_eq!(g_ev.reward_title, "Sub Bomb");
    assert_eq!(g_ev.count, 250);
    assert_eq!(g_ev.amount, 250.0);
    assert_eq!(g_ev.currency, "kicks");
    assert_eq!(g_ev.text, "Great stream!");

    // 3. RewardRedeemedEvent
    let redemp_raw = br#"{"event":"RewardRedeemedEvent","data":"{\"id\":\"kr-1\",\"username\":\"KickRedeemer\",\"reward_title\":\"Hydrate\",\"cost\":500,\"user_input\":\"Drink water!\"}","channel":"chatrooms.27670567.v2"}"#;
    let (r_ev, _, _) = parse_pusher_frame(redemp_raw).expect("parse RewardRedeemedEvent");
    let r_ev = r_ev.expect("expected redemption event");
    assert_eq!(r_ev.kind, EventKind::Redemption);
    assert_eq!(r_ev.display_name, "KickRedeemer");
    assert_eq!(r_ev.reward_title, "Hydrate");
    assert_eq!(r_ev.amount, 500.0);
    assert_eq!(r_ev.text, "Drink water!");

    // 4. Multi-recipient GiftedSubscriptionsEvent
    let gift_sub_raw = br#"{"event":"GiftedSubscriptionsEvent","data":"{\"gifter_username\":\"BigGifter\",\"gifted_usernames\":[\"Alice\",\"Bob\",\"Charlie\"]}","channel":"chatrooms.27670567.v2"}"#;
    let (gs_ev, _, _) = parse_pusher_frame(gift_sub_raw).expect("parse GiftedSubscriptionsEvent");
    let gs_ev = gs_ev.expect("expected multi-recipient gift sub event");
    assert_eq!(gs_ev.kind, EventKind::GiftSub);
    assert_eq!(gs_ev.count, 3);
    assert_eq!(gs_ev.recipient, "Alice, Bob, Charlie");

    // 5. ChatMessageEvent with type="reply", metadata.original_sender, and @mentions
    let reply_raw = br#"{"event":"App\\Events\\ChatMessageEvent","data":"{\"id\":\"kick-reply-1\",\"chatroom_id\":27670567,\"content\":\"@OriginalChatter I agree with @KickStreamer!\",\"type\":\"reply\",\"created_at\":\"2026-11-01T12:00:00Z\",\"sender\":{\"id\":123,\"username\":\"Replier\",\"slug\":\"replier\"},\"metadata\":{\"original_sender\":{\"id\":456,\"username\":\"OriginalChatter\"},\"original_message\":{\"id\":\"orig-1\",\"content\":\"Hi\"}}}","channel":"chatrooms.27670567.v2"}"#;
    let (rep_ev, _, _) = parse_pusher_frame(reply_raw).expect("parse reply ChatMessageEvent");
    let rep_ev = rep_ev.expect("expected reply event");
    assert!(rep_ev.is_reply);
    assert_eq!(rep_ev.reply_to_user, "OriginalChatter");
    assert_eq!(rep_ev.mentions, vec!["OriginalChatter", "KickStreamer"]);
}

#[tokio::test]
async fn dual_channel_pusher_subscription() {
    let subscribed: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));
    let sub_srv = Arc::clone(&subscribed);

    let app = Router::new()
        .route(
            "/api/v2/channels/dualkick",
            get(|| async { Json(json!({ "id": 999888, "chatroom": { "id": 27670567 } })) }),
        )
        .route(
            "/pusher",
            get(move |ws: WebSocketUpgrade| {
                let sub_srv = Arc::clone(&sub_srv);
                async move {
                    ws.on_upgrade(move |socket| async move {
                        let (mut sink, mut stream) = socket.split();
                        for _ in 0..2 {
                            if let Some(Ok(Message::Text(sub_msg))) = stream.next().await {
                                if let Ok(env) = serde_json::from_str::<Value>(&sub_msg) {
                                    if let Some(ch) = env
                                        .get("data")
                                        .and_then(|d| d.get("channel"))
                                        .and_then(Value::as_str)
                                    {
                                        sub_srv.lock().push(ch.to_string());
                                    }
                                }
                            }
                        }
                        let follow_frame = r#"{"event":"App\\Events\\FollowersUpdated","data":"{\"username\":\"DualFollower\"}","channel":"channel.999888"}"#;
                        let _ = sink.send(Message::Text(follow_frame.into())).await;
                        tokio::time::sleep(Duration::from_millis(100)).await;
                    })
                }
            }),
        );

    let (url, _srv) = spawn_router(app).await;
    let ws_url = format!("ws://{}/pusher", url.trim_start_matches("http://"));

    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let ev_cb = Arc::clone(&events);

    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            ev_cb.lock().push(ev);
        })),
        None,
        None,
    );
    conn.set_endpoints(Some(&url), None, Some(&ws_url), None);
    conn.set_reconnect_delay(Duration::from_millis(50));

    conn.start("dualkick").await.expect("start");

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if !events.lock().is_empty() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    conn.stop().await.expect("stop");

    assert_eq!(
        *subscribed.lock(),
        vec!["chatrooms.27670567.v2", "channel.999888"]
    );
    let evs = events.lock();
    assert_eq!(evs.len(), 1);
    assert_eq!(evs[0].kind, EventKind::Follow);
    assert_eq!(evs[0].display_name, "DualFollower");
}

#[tokio::test]
async fn kick_live_stream_state_transitions() {
    let app = Router::new()
        .route(
            "/api/v2/channels/livekick",
            get(|| async {
                Json(json!({
                    "id": 555666,
                    "chatroom": { "id": 27670567 },
                    "livestream": { "id": 1001, "is_live": true }
                }))
            }),
        )
        .route(
            "/pusher",
            get(|ws: WebSocketUpgrade| async move {
                ws.on_upgrade(|socket| async move {
                    let (mut sink, mut stream) = socket.split();
                    for _ in 0..2 {
                        let _ = stream.next().await;
                    }
                    let offline = r#"{"event":"App\\Events\\StopStreamBroadcast","data":"{}","channel":"channel.555666"}"#;
                    let _ = sink.send(Message::Text(offline.into())).await;
                    tokio::time::sleep(Duration::from_millis(50)).await;
                    let online = r#"{"event":"App\\Events\\StreamerIsLive","data":"{}","channel":"channel.555666"}"#;
                    let _ = sink.send(Message::Text(online.into())).await;
                    tokio::time::sleep(Duration::from_millis(100)).await;
                })
            }),
        );

    let (url, _srv) = spawn_router(app).await;
    let ws_url = format!("ws://{}/pusher", url.trim_start_matches("http://"));

    let states: Arc<Mutex<Vec<bool>>> = Arc::new(Mutex::new(Vec::new()));
    let states_cb = Arc::clone(&states);

    let conn = Connector::new(None, None, None);
    conn.set_endpoints(Some(&url), None, Some(&ws_url), None);
    conn.set_reconnect_delay(Duration::from_millis(50));
    conn.set_on_stream_state_change(Some(Arc::new(move |live| {
        states_cb.lock().push(live);
    })));

    conn.start("livekick").await.expect("start");

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if states.lock().len() >= 3 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    conn.stop().await.expect("stop");
    tokio::time::sleep(Duration::from_millis(30)).await;

    let saved = states.lock().clone();
    assert!(
        saved.len() >= 3 && saved[0] && !saved[1] && saved[2],
        "expected live transitions [true, false, true, ...], got {saved:?}"
    );

    // Verify check_live on live channel
    conn.set_channel_and_running_for_test("livekick", true);
    let is_live = conn.check_live().await.expect("check_live");
    assert!(is_live);
    assert!(conn.is_live());
}

#[test]
fn parse_pusher_error_frame() {
    let raw = br#"{"event":"pusher:error","data":{"code":4001,"message":"App key 32cbd69e4b950bf97679 not in this cluster. Did you forget to specify the cluster?"}}"#;
    let err = parse_pusher_frame(raw).expect_err("expected pusher error");
    match err {
        KickError::Pusher(pe) => {
            assert_eq!(pe.code, 4001);
            assert!(pe.is_fatal());
            assert!(pe.message.contains("32cbd69e4b950bf97679"));
        }
        other => panic!("expected KickError::Pusher, got {other:?}"),
    }
}

#[tokio::test]
async fn connector_pusher_error_backoff_and_status_dedup() {
    let ws_attempts = Arc::new(AtomicI32::new(0));
    let attempts_srv = Arc::clone(&ws_attempts);

    let app = Router::new()
        .route(
            "/api/v2/channels/retiredkey",
            get(|| async { Json(json!({ "id": 111222, "chatroom": { "id": 27670567 } })) }),
        )
        .route(
            "/pusher",
            get(move |ws: WebSocketUpgrade| {
                let attempts_srv = Arc::clone(&attempts_srv);
                async move {
                    ws.on_upgrade(move |socket| async move {
                        attempts_srv.fetch_add(1, Ordering::SeqCst);
                        let (mut sink, _stream) = socket.split();
                        let err_frame = r#"{"event":"pusher:error","data":{"code":4001,"message":"App key 32cbd69e4b950bf97679 not in this cluster."}}"#;
                        let _ = sink.send(Message::Text(err_frame.into())).await;
                        tokio::time::sleep(Duration::from_millis(20)).await;
                        let _ = sink.close().await;
                    })
                }
            }),
        );

    let (url, _srv) = spawn_router(app).await;
    let ws_url = format!("ws://{}/pusher", url.trim_start_matches("http://"));

    let statuses: Arc<Mutex<Vec<(ConnectionStatus, String)>>> = Arc::new(Mutex::new(Vec::new()));
    let st_cb = Arc::clone(&statuses);

    let conn = Connector::new(
        None,
        None,
        Some(Arc::new(move |status, detail| {
            st_cb.lock().push((status, detail));
        })),
    );
    conn.set_endpoints(Some(&url), None, Some(&ws_url), None);
    conn.set_reconnect_delay(Duration::from_millis(15));

    conn.start("retiredkey").await.expect("start");

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if ws_attempts.load(Ordering::SeqCst) >= 2 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(15)).await;
    }
    conn.stop().await.expect("stop");
    tokio::time::sleep(Duration::from_millis(30)).await;

    let captured = statuses.lock().clone();
    for (status, _) in &captured {
        assert_ne!(
            *status,
            ConnectionStatus::Connected,
            "must never enter Connected on Pusher 4001 error: {captured:?}"
        );
        assert_ne!(
            *status,
            ConnectionStatus::WaitingForStream,
            "must never enter WaitingForStream on Pusher 4001 error: {captured:?}"
        );
    }

    let fatal_disconnected_count = captured
        .iter()
        .filter(|(st, detail)| *st == ConnectionStatus::Disconnected && detail.contains("4001"))
        .count();
    assert_eq!(
        fatal_disconnected_count, 1,
        "expected exactly 1 deduplicated Disconnected (4001) update, got {captured:?}"
    );
}

#[test]
fn parse_kick_bot_badge_signal() {
    let bot_frame = br#"{"event":"App\\Events\\ChatMessageEvent","data":"{\"id\":\"kick-bot-1\",\"content\":\"!discord\",\"sender\":{\"id\":555,\"username\":\"KickBot\",\"identity\":{\"badges\":[{\"type\":\"bot\",\"text\":\"Bot\"}]}}}","channel":"chatrooms.27670567.v2"}"#;
    let (bot_ev, _, _) = parse_pusher_frame(bot_frame).expect("parse bot frame");
    let bot_ev = bot_ev.expect("expected bot event");
    assert!(bot_ev.is_bot_signal);

    let human_frame = br#"{"event":"App\\Events\\ChatMessageEvent","data":"{\"id\":\"kick-human-1\",\"content\":\"hello!\",\"sender\":{\"id\":556,\"username\":\"KickHuman\",\"identity\":{\"badges\":[{\"type\":\"subscriber\",\"text\":\"Subscriber\"}]}}}","channel":"chatrooms.27670567.v2"}"#;
    let (human_ev, _, _) = parse_pusher_frame(human_frame).expect("parse human frame");
    let human_ev = human_ev.expect("expected human event");
    assert!(!human_ev.is_bot_signal);
}

#[tokio::test]
async fn kick_inline_profile_pic_and_lookup_avatar_url() {
    let frame = br##"{"event":"App\\Events\\ChatMessageEvent","data":"{\"id\":\"kick-av-1\",\"content\":\"hi\",\"sender\":{\"id\":77,\"username\":\"AvUser\",\"profile_pic\":\"https://files.kick.com/avatars/77.jpg\",\"identity\":{\"color\":\"#FF00AA\"}}}","channel":"chatrooms.27670567.v2"}"##;
    let (ev, _, _) = parse_pusher_frame(frame).expect("parse avatar frame");
    let ev = ev.expect("expected event");
    assert_eq!(ev.avatar_url, "https://files.kick.com/avatars/77.jpg");
    assert_eq!(ev.user_color, "#ff00aa");

    let hits = Arc::new(AtomicI32::new(0));
    let hits_srv = Arc::clone(&hits);
    let app = Router::new().route(
        "/api/v2/channels/mychan/users/{username}",
        get(
            move |axum::extract::Path(username): axum::extract::Path<String>| {
                let hits_srv = Arc::clone(&hits_srv);
                async move {
                    hits_srv.fetch_add(1, Ordering::SeqCst);
                    if username == "avuser" {
                        (
                        StatusCode::OK,
                        Json(json!({ "profile_pic": "https://files.kick.com/avatars/cached.jpg" })),
                    )
                        .into_response()
                    } else {
                        StatusCode::NOT_FOUND.into_response()
                    }
                }
            },
        ),
    );

    let (url, _srv) = spawn_router(app).await;
    let conn = Connector::new(None, None, None);
    conn.set_endpoints(Some(&url), None, None, Some(reqwest::Client::new()));

    assert_eq!(
        conn.lookup_avatar_url("mychan", "AvUser").await,
        "https://files.kick.com/avatars/cached.jpg"
    );
    assert_eq!(
        conn.lookup_avatar_url("mychan", "AvUser").await,
        "https://files.kick.com/avatars/cached.jpg"
    );
    assert_eq!(hits.load(Ordering::SeqCst), 1);

    assert_eq!(conn.lookup_avatar_url("mychan", "missing").await, "");
    // Negative cache should prevent a second HTTP call
    assert_eq!(conn.lookup_avatar_url("mychan", "missing").await, "");
    assert_eq!(hits.load(Ordering::SeqCst), 2);
}

#[tokio::test]
async fn kick_unban_user() {
    let captured: Arc<Mutex<(String, String)>> =
        Arc::new(Mutex::new((String::new(), String::new())));
    let cap_srv = Arc::clone(&captured);

    let app = Router::new().route(
        "/moderation/bans",
        delete(move |method: Method, body: Bytes| {
            let cap_srv = Arc::clone(&cap_srv);
            async move {
                *cap_srv.lock() = (
                    method.to_string(),
                    String::from_utf8_lossy(&body).into_owned(),
                );
                StatusCode::NO_CONTENT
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
    conn.set_oauth_manager(oauth);
    conn.set_public_api_base_url(&url);
    conn.set_http_client(reqwest::Client::new());

    conn.unban_user("4242").await.expect("unban_user");
    let (method, body) = captured.lock().clone();
    assert_eq!(method, "DELETE");
    assert!(
        body.contains(r#""broadcaster_user_id":7788"#) && body.contains(r#""user_id":4242"#),
        "unexpected body: {body}"
    );
}

#[derive(Deserialize)]
struct IdQuery {
    id: Option<String>,
}

#[tokio::test]
async fn kick_lookup_avatar_by_user_id_public_api_and_fallback() {
    let public_hits = Arc::new(AtomicI32::new(0));
    let ph_srv = Arc::clone(&public_hits);

    let app = Router::new()
        .route(
            "/public/v1/users",
            get(move |Query(q): Query<IdQuery>| {
                let ph_srv = Arc::clone(&ph_srv);
                async move {
                    if q.id.as_deref() == Some("77") {
                        ph_srv.fetch_add(1, Ordering::SeqCst);
                        (
                            StatusCode::OK,
                            Json(json!({
                                "data": [{
                                    "user_id": 77,
                                    "name": "MrPoundsign",
                                    "profile_picture": "https://files.kick.com/images/user/77/avatar.webp"
                                }]
                            })),
                        )
                            .into_response()
                    } else {
                        StatusCode::NOT_FOUND.into_response()
                    }
                }
            }),
        )
        .route(
            "/api/v2/channels/mychan/users/legacyuser",
            get(|| async {
                Json(json!({ "profile_pic": "https://files.kick.com/avatars/legacy.jpg" }))
            }),
        );

    let (url, _srv) = spawn_router(app).await;

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("kick-cid", "kick-sec", store);
    oauth.set_endpoints(
        Some(&format!("{url}/oauth/authorize")),
        Some(&format!("{url}/oauth/token")),
        Some(&format!("{url}/public/v1")),
    );
    oauth
        .save_token(&TokenData {
            access_token: "kick-tok".into(),
            expires_at: Utc::now() + TimeDelta::hours(1),
            ..Default::default()
        })
        .expect("save_token");

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(oauth);
    conn.set_endpoints(
        Some(&url),
        Some(&format!("{url}/public/v1")),
        None,
        Some(reqwest::Client::new()),
    );

    const WANT_PUBLIC: &str = "https://files.kick.com/images/user/77/avatar.webp";
    assert_eq!(
        conn.lookup_avatar_by_user_id("77", "mychan", "MrPoundsign")
            .await,
        WANT_PUBLIC
    );
    assert_eq!(
        conn.lookup_avatar_by_user_id("77", "mychan", "MrPoundsign")
            .await,
        WANT_PUBLIC
    );
    assert_eq!(public_hits.load(Ordering::SeqCst), 1);

    // Fallback to lookup_avatar_url when OAuth is unavailable.
    let no_auth_conn = Connector::new(None, None, None);
    no_auth_conn.set_endpoints(Some(&url), None, None, Some(reqwest::Client::new()));
    assert_eq!(
        no_auth_conn
            .lookup_avatar_by_user_id("88", "mychan", "legacyuser")
            .await,
        "https://files.kick.com/avatars/legacy.jpg"
    );
}
