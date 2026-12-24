use std::collections::HashMap;
use std::sync::atomic::{AtomicI32, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use axum::body::Bytes;
use axum::extract::ws::{Message, WebSocket, WebSocketUpgrade};
use axum::extract::{Query, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::IntoResponse;
use axum::routing::{get, post};
use axum::{Json, Router};
use parking_lot::Mutex;
use serde_json::{json, Value};
use tc_chat::{Event, EventKind, ModerationAction};
use tc_secrets::{MemoryStore, SecretStore};
use tokio::net::TcpListener;
use tokio::sync::watch;

use crate::connector::Connector;
use crate::eventsub::{parse_event_sub_moderation, parse_event_sub_notification};
use crate::oauth::{OAuthManager, TokenResponse, SECRET_TWITCH_USER_ID, SECRET_TWITCH_USER_LOGIN};

async fn spawn_axum(app: Router) -> (String, String) {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (format!("http://{addr}"), format!("ws://{addr}"))
}

#[test]
fn parse_event_sub_notification_cases() {
    let follow_json = json!({
        "user_id": "1234",
        "user_login": "newfollower",
        "user_name": "NewFollower",
        "broadcaster_user_id": "9999",
        "broadcaster_user_login": "mrpoundsign",
        "broadcaster_user_name": "MrPoundSign",
        "followed_at": "2026-10-19T12:00:00Z"
    });
    let f_ev = parse_event_sub_notification(
        "channel.follow",
        "msg-follow-1",
        &follow_json,
        "mrpoundsign",
    )
    .unwrap()
    .expect("follow");
    assert_eq!(f_ev.kind, EventKind::Follow);
    assert_eq!(f_ev.display_name, "NewFollower");
    assert_eq!(f_ev.user_name, "newfollower");
    assert_eq!(f_ev.channel, "mrpoundsign");

    let redemp_json = json!({
        "id": "redemp-777",
        "broadcaster_user_id": "9999",
        "broadcaster_user_login": "mrpoundsign",
        "broadcaster_user_name": "MrPoundSign",
        "user_id": "5678",
        "user_login": "loyalviewer",
        "user_name": "LoyalViewer",
        "user_input": "Hydrate check!",
        "status": "unfulfilled",
        "redeemed_at": "2026-10-19T12:05:00Z",
        "reward": {
            "id": "reward-abc-123",
            "title": "TTS Message",
            "cost": 500,
            "prompt": "Enter your message"
        }
    });
    let r_ev = parse_event_sub_notification(
        "channel.channel_points_custom_reward_redemption.add",
        "msg-redemp-1",
        &redemp_json,
        "mrpoundsign",
    )
    .unwrap()
    .expect("redemption");
    assert_eq!(r_ev.kind, EventKind::Redemption);
    assert_eq!(r_ev.id, "redemp-777");
    assert_eq!(r_ev.display_name, "LoyalViewer");
    assert_eq!(r_ev.reward_id, "reward-abc-123");
    assert_eq!(r_ev.reward_title, "TTS Message");
    assert_eq!(r_ev.amount, 500.0);
    assert_eq!(r_ev.text, "Hydrate check!");
}

#[tokio::test]
async fn event_sub_end_to_end_websocket() {
    let created_subs: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));
    let subs_ws = created_subs.clone();

    let app = Router::new()
        .route(
            "/validate",
            get(|| async { Json(json!({"user_id":"9999","login":"mrpoundsign"})) }),
        )
        .route(
            "/helix/eventsub/subscriptions",
            post(|State(subs): State<Arc<Mutex<Vec<String>>>>, body: Bytes| async move {
                let v: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
                let ty = v["type"].as_str().unwrap_or("");
                let ver = v["version"].as_str().unwrap_or("");
                subs.lock().push(format!("{ty}:{ver}"));
                (
                    StatusCode::ACCEPTED,
                    Json(json!({"data":[{"id":"sub-1","status":"enabled"}]})),
                )
            }),
        )
        .route(
            "/ws",
            get(move |ws: WebSocketUpgrade| {
                let subs = subs_ws.clone();
                async move {
                    ws.on_upgrade(move |mut socket: WebSocket| async move {
                        let welcome = r#"{
                            "metadata": {"message_id":"w-1","message_type":"session_welcome","message_timestamp":"2026-10-19T12:00:00Z"},
                            "payload": {"session":{"id":"sess-abc","status":"connected","keepalive_timeout_seconds":10}}
                        }"#;
                        if socket.send(Message::Text(welcome.into())).await.is_err() {
                            return;
                        }
                        let deadline = Instant::now() + Duration::from_millis(500);
                        while Instant::now() < deadline && subs.lock().len() < 4 {
                            tokio::time::sleep(Duration::from_millis(10)).await;
                        }
                        let online = r#"{
                            "metadata": {"message_id":"n-0","message_type":"notification","subscription_type":"stream.online"},
                            "payload": {
                                "subscription": {"id":"sub-on","type":"stream.online","version":"1"},
                                "event": {"id":"stream-1","broadcaster_user_id":"9999","broadcaster_user_login":"mrpoundsign"}
                            }
                        }"#;
                        let _ = socket.send(Message::Text(online.into())).await;
                        let follow = r#"{
                            "metadata": {"message_id":"n-1","message_type":"notification","subscription_type":"channel.follow"},
                            "payload": {
                                "subscription": {"id":"sub-f","type":"channel.follow","version":"2"},
                                "event": {"user_id":"101","user_login":"twitchfan","user_name":"TwitchFan","broadcaster_user_login":"mrpoundsign"}
                            }
                        }"#;
                        let _ = socket.send(Message::Text(follow.into())).await;
                        let redemp = r#"{
                            "metadata": {"message_id":"n-2","message_type":"notification","subscription_type":"channel.channel_points_custom_reward_redemption.add"},
                            "payload": {
                                "subscription": {"id":"sub-r","type":"channel.channel_points_custom_reward_redemption.add","version":"1"},
                                "event": {
                                    "id":"red-202",
                                    "user_id":"202",
                                    "user_login":"pointspender",
                                    "user_name":"PointSpender",
                                    "broadcaster_user_login":"mrpoundsign",
                                    "user_input":"Read this aloud!",
                                    "reward": {"id":"rew-1","title":"Speak Message","cost":250}
                                }
                            }
                        }"#;
                        let _ = socket.send(Message::Text(redemp.into())).await;
                        tokio::time::sleep(Duration::from_millis(200)).await;
                    })
                }
            }),
        )
        .with_state(created_subs.clone());

    let (base, ws_base) = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("test-client-id", store);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "valid-access-token".into(),
            refresh_token: "valid-refresh-token".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();

    let received: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let live_states: Arc<Mutex<Vec<bool>>> = Arc::new(Mutex::new(Vec::new()));
    let r_cap = received.clone();
    let l_cap = live_states.clone();
    let conn = Connector::new(Some(Arc::new(move |ev| r_cap.lock().push(ev))), None, None);
    conn.set_on_stream_state_change(Some(Arc::new(move |live| l_cap.lock().push(live))));
    conn.set_oauth_manager(Some(oauth));
    let ws_url = format!("{ws_base}/ws");
    conn.set_event_sub_endpoints(
        &ws_url,
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );
    conn.set_running_for_test(true);

    let (tx, rx) = watch::channel(false);
    let conn_clone = conn.clone();
    let ws_clone = ws_url.clone();
    let task = tokio::spawn(async move {
        let _ = conn_clone
            .connect_and_stream_event_sub(&ws_clone, "mrpoundsign", rx)
            .await;
    });

    let deadline = Instant::now() + Duration::from_millis(1200);
    while Instant::now() < deadline {
        if received.lock().len() >= 2
            && !live_states.lock().is_empty()
            && created_subs.lock().len() >= 14
        {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    let _ = tx.send(true);
    let _ = task.await;

    let subs = created_subs.lock().clone();
    assert_eq!(
        subs,
        vec![
            "channel.chat.message:1",
            "channel.chat.message_delete:1",
            "channel.chat.clear_user_messages:1",
            "channel.chat.clear:1",
            "channel.follow:2",
            "channel.channel_points_custom_reward_redemption.add:1",
            "channel.channel_points_automatic_reward_redemption.add:2",
            "channel.bits.use:1",
            "channel.chat.notification:1",
            "automod.message.hold:2",
            "automod.message.update:2",
            "stream.online:1",
            "stream.offline:1",
            "channel.raid:1",
        ]
    );

    let rec = received.lock();
    assert_eq!(rec.len(), 2);
    assert_eq!(rec[0].kind, EventKind::Follow);
    assert_eq!(rec[0].display_name, "TwitchFan");
    assert_eq!(rec[1].kind, EventKind::Redemption);
    assert_eq!(rec[1].reward_title, "Speak Message");
    assert_eq!(rec[1].text, "Read this aloud!");
    assert!(live_states.lock().first().copied().unwrap_or(false));
    assert!(conn.is_live());
}

#[tokio::test]
async fn twitch_check_channel_live_helix_and_gql() {
    let app = Router::new()
        .route(
            "/helix/streams",
            get(|Query(q): Query<HashMap<String, String>>| async move {
                if q.get("user_login").map(String::as_str) == Some("livechannel") {
                    Json(json!({"data":[{"id":"stream-123","type":"live"}]}))
                } else {
                    Json(json!({"data":[]}))
                }
            }),
        )
        .route(
            "/gql",
            post(|body: Bytes| async move {
                let v: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
                if v["variables"]["login"].as_str() == Some("gqllive") {
                    Json(json!({"data":{"user":{"stream":{"id":"99999"}}}}))
                } else {
                    Json(json!({"data":{"user":{"stream":null}}}))
                }
            }),
        );

    let (base, _) = spawn_axum(app).await;
    let conn = Connector::new(None, None, None);
    conn.set_event_sub_endpoints(
        "",
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );
    conn.set_gql_url(format!("{base}/gql"));

    assert!(conn.check_channel_live("gqllive").await.unwrap());
    assert!(!conn.check_channel_live("gqloffline").await.unwrap());

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("test-client-id", store);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "valid-access-token".into(),
            refresh_token: "valid-refresh-token".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    conn.set_oauth_manager(Some(oauth));

    assert!(conn.check_channel_live("livechannel").await.unwrap());

    conn.set_channel_and_broadcaster_for_test("livechannel", "");
    conn.set_running_for_test(true);
    assert!(conn.check_live().await.unwrap());
    assert!(conn.is_live());
}

#[tokio::test]
async fn check_user_following_and_ttl_cache() {
    #[derive(Default)]
    struct St {
        hits: usize,
        alice_following: bool,
    }
    let st = Arc::new(Mutex::new(St {
        hits: 0,
        alice_following: true,
    }));
    let app = Router::new()
        .route(
            "/validate",
            get(|| async { Json(json!({"user_id":"1001","login":"mrpoundsign"})) }),
        )
        .route(
            "/helix/channels/followers",
            get(|State(st): State<Arc<Mutex<St>>>, Query(q): Query<HashMap<String, String>>| async move {
                let uid = q.get("user_id").cloned().unwrap_or_default();
                let fol = {
                    let mut s = st.lock();
                    s.hits += 1;
                    s.alice_following
                };
                if uid == "2001" && fol {
                    Json(json!({"data":[{"user_id":"2001","user_login":"alice","user_name":"Alice","followed_at":"2026-10-18T12:00:00Z"}],"pagination":{}}))
                } else {
                    Json(json!({"data":[],"pagination":{}}))
                }
            }),
        )
        .with_state(st.clone());

    let (base, _) = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("test-client-id", store);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "valid-access-token".into(),
            refresh_token: "valid-refresh-token".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_event_sub_endpoints(
        "",
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );
    conn.set_follower_cache_ttl(Duration::from_millis(50));
    conn.set_channel_and_broadcaster_for_test("mrpoundsign", "");
    conn.set_running_for_test(true);

    assert!(conn.check_user_following("2001", "alice").await.unwrap());
    assert!(conn.check_user_following("2001", "alice").await.unwrap());
    assert_eq!(st.lock().hits, 1);

    st.lock().alice_following = false;
    tokio::time::sleep(Duration::from_millis(65)).await;
    assert!(!conn.check_user_following("2001", "alice").await.unwrap());
}

#[test]
fn parse_event_sub_chat_notifications() {
    let streak_raw = json!({
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "chatter_user_id": "2002",
        "chatter_user_login": "wifestreamer",
        "chatter_user_name": "WifeStreamer",
        "message_id": "notif-streak-99",
        "notice_type": "watch_streak",
        "message": {"text": "Never missed a stream!"},
        "watch_streak": {"streak_count": 7, "channel_points_awarded": 500}
    });
    let ev = parse_event_sub_notification(
        "channel.chat.notification",
        "env-1",
        &streak_raw,
        "mrpoundsign",
    )
    .unwrap()
    .expect("streak");
    assert_eq!(ev.kind, EventKind::WatchStreak);
    assert_eq!(ev.id, "notif-streak-99");
    assert_eq!(ev.count, 7);
    assert_eq!(ev.amount, 500.0);
    assert_eq!(ev.text, "Never missed a stream!");

    let charity_raw = json!({
        "broadcaster_user_login": "mrpoundsign",
        "chatter_user_id": "3003",
        "chatter_user_login": "kindviewer",
        "chatter_user_name": "KindViewer",
        "message_id": "notif-charity-1",
        "notice_type": "charity_donation",
        "message": {"text": "Great cause!"},
        "charity_donation": {
            "charity_name": "Direct Relief",
            "amount": {"value": 5000, "decimal_places": 2, "currency": "USD"}
        }
    });
    let c_ev = parse_event_sub_notification(
        "channel.chat.notification",
        "env-2",
        &charity_raw,
        "mrpoundsign",
    )
    .unwrap()
    .expect("charity");
    assert_eq!(c_ev.kind, EventKind::CharityDonation);
    assert_eq!(c_ev.amount, 50.0);
    assert_eq!(c_ev.currency, "USD");
    assert_eq!(c_ev.reward_title, "Direct Relief");

    let chat_raw = json!({
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "chatter_user_id": "4004",
        "chatter_user_login": "alice",
        "chatter_user_name": "Alice",
        "message_id": "msg-uuid-123",
        "message_type": "text",
        "message": {
            "text": "Hello Kappa cheer100",
            "fragments": [
                {"type": "text", "text": "Hello "},
                {"type": "emote", "text": "Kappa", "emote": {"id": "25"}},
                {"type": "text", "text": " cheer100"}
            ]
        },
        "badges": [{"set_id": "subscriber", "id": "1"}],
        "cheer": {"bits": 100}
    });
    let m_ev =
        parse_event_sub_notification("channel.chat.message", "env-3", &chat_raw, "mrpoundsign")
            .unwrap()
            .expect("chat");
    assert_eq!(m_ev.id, "msg-uuid-123");
    assert_eq!(m_ev.kind, EventKind::Cheer);
    assert_eq!(m_ev.amount, 100.0);
    assert_eq!(m_ev.emote_spans.len(), 1);
    assert_eq!(m_ev.emote_spans[0].name, "Kappa");

    let reply_raw = json!({
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "chatter_user_id": "4005",
        "chatter_user_login": "bob",
        "chatter_user_name": "Bob",
        "message_id": "msg-uuid-reply-1",
        "message_type": "text",
        "message": {
            "text": "@Alice hey there @Charlie",
            "fragments": [
                {"type": "mention", "text": "@Alice", "mention": {"user_id": "4004", "user_login": "alice", "user_name": "Alice"}},
                {"type": "text", "text": " hey there @Charlie"}
            ]
        },
        "reply": {
            "parent_message_id": "msg-uuid-123",
            "parent_message_body": "Hello Kappa cheer100",
            "parent_user_id": "4004",
            "parent_user_login": "alice",
            "parent_user_name": "Alice"
        }
    });
    let r_ev =
        parse_event_sub_notification("channel.chat.message", "env-3b", &reply_raw, "mrpoundsign")
            .unwrap()
            .expect("reply");
    assert!(r_ev.is_reply);
    assert_eq!(r_ev.reply_to_user, "alice");
    assert_eq!(r_ev.mentions, vec!["alice", "Charlie"]);

    let del_mod = parse_event_sub_moderation(
        "channel.chat.message_delete",
        &json!({"broadcaster_user_login":"mrpoundsign","message_id":"msg-uuid-123"}),
        "mrpoundsign",
    )
    .unwrap()
    .expect("del");
    assert_eq!(del_mod.action, ModerationAction::DeleteMessage);
    assert_eq!(del_mod.target_message_id, "msg-uuid-123");

    let ban_mod = parse_event_sub_moderation(
        "channel.chat.clear_user_messages",
        &json!({"broadcaster_user_login":"mrpoundsign","target_user_login":"troll"}),
        "mrpoundsign",
    )
    .unwrap()
    .expect("ban");
    assert_eq!(ban_mod.action, ModerationAction::BanUser);
    assert_eq!(ban_mod.target_user_id, "troll");

    let clear_mod = parse_event_sub_moderation(
        "channel.chat.clear",
        &json!({"broadcaster_user_login":"mrpoundsign"}),
        "mrpoundsign",
    )
    .unwrap()
    .expect("clear");
    assert_eq!(clear_mod.action, ModerationAction::ClearChat);
}

#[test]
fn parse_event_sub_bits_use_and_automatic_redemptions() {
    let cheer_skip = json!({
        "broadcaster_user_login": "mrpoundsign",
        "user_id": "10",
        "user_login": "cheerer",
        "user_name": "Cheerer",
        "bits": 100,
        "type": "cheer",
        "message": {"text": "cheer100 hype"}
    });
    assert!(
        parse_event_sub_notification("channel.bits.use", "bu-1", &cheer_skip, "mrpoundsign")
            .unwrap()
            .is_none()
    );

    for (name, payload, want_item, want_bits) in [
        (
            "celebration",
            json!({"broadcaster_user_login":"mrpoundsign","user_id":"11","user_login":"bob","user_name":"Bob","bits":500,"type":"power_up","power_up":{"type":"celebration"},"message":{"text":"Woohoo!"}}),
            "On-Screen Celebration",
            500,
        ),
        (
            "gigantify",
            json!({"broadcaster_user_login":"mrpoundsign","user_id":"12","user_login":"alice","user_name":"Alice","bits":300,"type":"power_up","power_up":{"type":"gigantify_an_emote"},"message":{"text":"Kappa"}}),
            "Gigantified Emote",
            300,
        ),
        (
            "combo",
            json!({"broadcaster_user_login":"mrpoundsign","user_id":"13","user_login":"carol","user_name":"Carol","bits":50,"type":"combo"}),
            "Bits Combo",
            50,
        ),
    ] {
        let pev = parse_event_sub_notification(
            "channel.bits.use",
            &format!("bu-{name}"),
            &payload,
            "mrpoundsign",
        )
        .unwrap()
        .expect(name);
        assert_eq!(pev.kind, EventKind::Cheer);
        assert_eq!(pev.item_name, want_item);
        assert_eq!(pev.reward_title, want_item);
        assert_eq!(pev.count, want_bits);
        assert_eq!(pev.currency, "bits");
    }

    let auto_raw = json!({
        "id": "auto-red-99",
        "broadcaster_user_login": "mrpoundsign",
        "user_id": "20",
        "user_login": "viewer",
        "user_name": "Viewer",
        "user_input": "Notice me!",
        "redeemed_at": "2026-10-19T12:10:00Z",
        "reward": {"type": "send_highlighted_message", "channel_points": 300}
    });
    let a_ev = parse_event_sub_notification(
        "channel.channel_points_automatic_reward_redemption.add",
        "env-auto-1",
        &auto_raw,
        "mrpoundsign",
    )
    .unwrap()
    .expect("auto");
    assert_eq!(a_ev.id, "auto-red-99");
    assert_eq!(a_ev.kind, EventKind::Redemption);
    assert_eq!(a_ev.reward_title, "Highlight My Message");
    assert_eq!(a_ev.amount, 300.0);
    assert_eq!(a_ev.currency, "points");
    assert_eq!(a_ev.text, "Notice me!");

    // Leading whitespace rebasing
    let bits_lead = json!({
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "user_id": "14",
        "user_login": "dave",
        "user_name": "Dave",
        "bits": 100,
        "type": "power_up",
        "power_up": {"type": "message_effect"},
        "message": {
            "text": " mrpouEnhance hello",
            "fragments": [
                {"type": "text", "text": " "},
                {"type": "emote", "text": "mrpouEnhance", "emote": {"id": "e1", "owner_id": "1001"}},
                {"type": "text", "text": " hello"}
            ]
        }
    });
    let b_lead =
        parse_event_sub_notification("channel.bits.use", "bu-lead-1", &bits_lead, "mrpoundsign")
            .unwrap()
            .expect("b_lead");
    assert_eq!(b_lead.text, "mrpouEnhance hello");
    assert_eq!(b_lead.emote_spans.len(), 1);
    assert_eq!(b_lead.emote_spans[0].start, 0);
    assert_eq!(b_lead.emote_spans[0].end, 12);

    let auto_lead = json!({
        "id": "auto-lead-1",
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "user_id": "21",
        "user_login": "eve",
        "user_name": "Eve",
        "user_input": " mrpouEnhance hello ",
        "reward": {"type": "send_highlighted_message", "channel_points": 300},
        "message": {
            "text": " mrpouEnhance hello ",
            "fragments": [
                {"type": "text", "text": " "},
                {"type": "emote", "text": "mrpouEnhance", "emote": {"id": "e1", "owner_id": "1001"}},
                {"type": "text", "text": " hello "}
            ]
        }
    });
    let a_lead = parse_event_sub_notification(
        "channel.channel_points_automatic_reward_redemption.add",
        "env-auto-lead",
        &auto_lead,
        "mrpoundsign",
    )
    .unwrap()
    .expect("a_lead");
    assert_eq!(a_lead.text, "mrpouEnhance hello");
    assert_eq!(a_lead.emote_spans.len(), 1);
    assert_eq!(a_lead.emote_spans[0].start, 0);
    assert_eq!(a_lead.emote_spans[0].end, 12);
}

#[tokio::test]
async fn event_sub_deduplicates_automatic_rewards_and_power_ups() {
    async fn run_scenario(reject_new_subs: bool) -> Vec<Event> {
        let subs_done = Arc::new(AtomicI32::new(0));
        let subs_ws = subs_done.clone();

        let app = Router::new()
            .route(
                "/validate",
                get(|| async { Json(json!({"user_id":"9999","login":"mrpoundsign"})) }),
            )
            .route(
                "/helix/eventsub/subscriptions",
                post(move |body: Bytes| {
                    let subs_done = subs_done.clone();
                    async move {
                        let v: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
                        let ty = v["type"].as_str().unwrap_or("");
                        subs_done.fetch_add(1, Ordering::SeqCst);
                        if reject_new_subs
                            && (ty == "channel.bits.use"
                                || ty == "channel.channel_points_automatic_reward_redemption.add")
                        {
                            return (
                                StatusCode::FORBIDDEN,
                                Json(json!({"error":"missing scope"})),
                            )
                                .into_response();
                        }
                        (
                            StatusCode::ACCEPTED,
                            Json(json!({"data":[{"id":"sub-1","status":"enabled"}]})),
                        )
                            .into_response()
                    }
                }),
            )
            .route(
                "/ws",
                get(move |ws: WebSocketUpgrade| {
                    let subs_ws = subs_ws.clone();
                    async move {
                        ws.on_upgrade(move |mut socket: WebSocket| async move {
                            let _ = socket.send(Message::Text(r#"{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":10}}}"#.into())).await;
                            let deadline = Instant::now() + Duration::from_millis(800);
                            while Instant::now() < deadline && subs_ws.load(Ordering::SeqCst) < 14 {
                                tokio::time::sleep(Duration::from_millis(10)).await;
                            }
                            let _ = socket.send(Message::Text(r#"{"metadata":{"message_id":"m-hl","message_type":"notification","subscription_type":"channel.chat.message"},"payload":{"subscription":{"type":"channel.chat.message","version":"1"},"event":{"broadcaster_user_login":"mrpoundsign","chatter_user_id":"1","chatter_user_login":"alice","chatter_user_name":"Alice","message_id":"chat-hl","message_type":"channel_points_highlighted","message":{"text":"Hi!"}}}}"#.into())).await;
                            let _ = socket.send(Message::Text(r#"{"metadata":{"message_id":"m-pu","message_type":"notification","subscription_type":"channel.chat.message"},"payload":{"subscription":{"type":"channel.chat.message","version":"1"},"event":{"broadcaster_user_login":"mrpoundsign","chatter_user_id":"1","chatter_user_login":"alice","chatter_user_name":"Alice","message_id":"chat-pu","message_type":"power_ups_gigantified_emote","message":{"text":"Kappa"}}}}"#.into())).await;
                            if !reject_new_subs {
                                let _ = socket.send(Message::Text(r#"{"metadata":{"message_id":"m-auto","message_type":"notification","subscription_type":"channel.channel_points_automatic_reward_redemption.add"},"payload":{"subscription":{"type":"channel.channel_points_automatic_reward_redemption.add","version":"2"},"event":{"id":"auto-1","broadcaster_user_login":"mrpoundsign","user_id":"1","user_login":"alice","user_name":"Alice","user_input":"Hi!","reward":{"type":"send_highlighted_message","channel_points":300}}}}"#.into())).await;
                                let _ = socket.send(Message::Text(r#"{"metadata":{"message_id":"m-bits","message_type":"notification","subscription_type":"channel.bits.use"},"payload":{"subscription":{"type":"channel.bits.use","version":"1"},"event":{"broadcaster_user_login":"mrpoundsign","user_id":"1","user_login":"alice","user_name":"Alice","bits":300,"type":"power_up","power_up":{"type":"gigantify_an_emote"},"message":{"text":"Kappa"}}}}"#.into())).await;
                            }
                            tokio::time::sleep(Duration::from_millis(120)).await;
                        })
                    }
                }),
            );

        let (base, ws_base) = spawn_axum(app).await;
        let store = Arc::new(MemoryStore::new());
        let oauth = OAuthManager::new("cid", store);
        oauth
            .save_tokens(&TokenResponse {
                access_token: "tok".into(),
                expires_in: 3600,
                ..Default::default()
            })
            .unwrap();

        let got = Arc::new(Mutex::new(Vec::new()));
        let cap = got.clone();
        let conn = Connector::new(Some(Arc::new(move |ev| cap.lock().push(ev))), None, None);
        conn.set_oauth_manager(Some(oauth));
        let ws_url = format!("{ws_base}/ws");
        conn.set_event_sub_endpoints(
            &ws_url,
            &format!("{base}/helix"),
            &format!("{base}/validate"),
            None,
        );
        conn.set_running_for_test(true);

        let (tx, rx) = watch::channel(false);
        let c = conn.clone();
        let w = ws_url.clone();
        let task = tokio::spawn(async move {
            let _ = c.connect_and_stream_event_sub(&w, "mrpoundsign", rx).await;
        });

        let deadline = Instant::now() + Duration::from_millis(1000);
        while Instant::now() < deadline && got.lock().len() < 2 {
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        tokio::time::sleep(Duration::from_millis(60)).await;
        let _ = tx.send(true);
        let _ = task.await;
        let out = got.lock().clone();
        out
    }

    let active = run_scenario(false).await;
    assert_eq!(active.len(), 2, "got {active:?}");
    assert_eq!(active[0].kind, EventKind::Redemption);
    assert_eq!(active[0].amount, 300.0);
    assert_eq!(active[1].kind, EventKind::Cheer);
    assert_eq!(active[1].item_name, "Gigantified Emote");

    let fallback = run_scenario(true).await;
    assert_eq!(fallback.len(), 2);
}

#[tokio::test]
async fn event_sub_401_refreshes_and_retries_subscriptions() {
    let refresh_count = Arc::new(AtomicI32::new(0));
    let authed_subs = Arc::new(AtomicI32::new(0));
    let rc = refresh_count.clone();
    let asubs = authed_subs.clone();

    let app = Router::new()
        .route(
            "/token",
            post(move || {
                let rc = rc.clone();
                async move {
                    rc.fetch_add(1, Ordering::SeqCst);
                    Json(json!({
                        "access_token": "refreshed-access-token",
                        "refresh_token": "refreshed-refresh-token",
                        "expires_in": 3600
                    }))
                }
            }),
        )
        .route(
            "/validate",
            get(|| async { Json(json!({"user_id":"9999","login":"mrpoundsign"})) }),
        )
        .route(
            "/helix/eventsub/subscriptions",
            post(move |headers: HeaderMap| {
                let asubs = asubs.clone();
                async move {
                    if headers.get("authorization").and_then(|v| v.to_str().ok())
                        != Some("Bearer refreshed-access-token")
                    {
                        return (
                            StatusCode::UNAUTHORIZED,
                            Json(json!({"error":"Unauthorized","status":401,"message":"Invalid OAuth token"})),
                        )
                            .into_response();
                    }
                    asubs.fetch_add(1, Ordering::SeqCst);
                    (
                        StatusCode::ACCEPTED,
                        Json(json!({"data":[{"id":"sub-1","status":"enabled"}]})),
                    )
                        .into_response()
                }
            }),
        )
        .route(
            "/ws",
            get(|ws: WebSocketUpgrade| async move {
                ws.on_upgrade(|mut socket: WebSocket| async move {
                    let _ = socket.send(Message::Text(r#"{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":10}}}"#.into())).await;
                    tokio::time::sleep(Duration::from_millis(400)).await;
                })
            }),
        );

    let (base, ws_base) = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid", store.clone());
    oauth.set_endpoints(format!("{base}/device"), format!("{base}/token"));
    oauth
        .save_tokens(&TokenResponse {
            access_token: "stale-access-token".into(),
            refresh_token: "refresh-1".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set(SECRET_TWITCH_USER_ID, "9999").unwrap();
    store.set(SECRET_TWITCH_USER_LOGIN, "mrpoundsign").unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    let ws_url = format!("{ws_base}/ws");
    conn.set_event_sub_endpoints(
        &ws_url,
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );
    conn.set_running_for_test(true);

    let (tx, rx) = watch::channel(false);
    let c = conn.clone();
    let w = ws_url.clone();
    let task = tokio::spawn(async move {
        let _ = c.connect_and_stream_event_sub(&w, "mrpoundsign", rx).await;
    });

    let deadline = Instant::now() + Duration::from_millis(1500);
    while Instant::now() < deadline && authed_subs.load(Ordering::SeqCst) < 14 {
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    let _ = tx.send(true);
    let _ = task.await;

    assert_eq!(refresh_count.load(Ordering::SeqCst), 1);
    assert_eq!(authed_subs.load(Ordering::SeqCst), 14);
}

#[tokio::test]
async fn event_sub_keepalive_read_deadline_triggers_disconnect() {
    let app = Router::new()
        .route(
            "/helix/eventsub/subscriptions",
            post(|| async {
                (
                    StatusCode::ACCEPTED,
                    Json(json!({"data":[{"id":"sub-1","status":"enabled"}]})),
                )
            }),
        )
        .route(
            "/ws",
            get(|ws: WebSocketUpgrade| async move {
                ws.on_upgrade(|mut socket: WebSocket| async move {
                    let _ = socket.send(Message::Text(r#"{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":1}}}"#.into())).await;
                    tokio::time::sleep(Duration::from_secs(3)).await;
                })
            }),
        );

    let (base, ws_base) = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid", store.clone());
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok".into(),
            refresh_token: "ref".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set(SECRET_TWITCH_USER_ID, "9999").unwrap();
    store.set(SECRET_TWITCH_USER_LOGIN, "mrpoundsign").unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    let ws_url = format!("{ws_base}/ws");
    conn.set_event_sub_endpoints(
        &ws_url,
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );
    conn.set_event_sub_keepalive_grace(Duration::from_millis(20));
    conn.set_running_for_test(true);

    let (_tx, rx) = watch::channel(false);
    let start = Instant::now();
    let res = tokio::time::timeout(
        Duration::from_secs(2),
        conn.connect_and_stream_event_sub(&ws_url, "mrpoundsign", rx),
    )
    .await
    .expect("should hit keepalive timeout before 2s");
    let elapsed = start.elapsed();
    assert!(res.is_err(), "expected keepalive deadline error");
    assert!(
        elapsed >= Duration::from_millis(800),
        "returned too fast in {elapsed:?}"
    );
}

#[tokio::test]
async fn event_sub_revocation_authorization_revoked() {
    let app = Router::new()
        .route(
            "/token",
            post(|| async {
                (
                    StatusCode::BAD_REQUEST,
                    Json(json!({"message":"Invalid refresh token"})),
                )
            }),
        )
        .route(
            "/helix/eventsub/subscriptions",
            post(|| async {
                (
                    StatusCode::ACCEPTED,
                    Json(json!({"data":[{"id":"sub-1","status":"enabled"}]})),
                )
            }),
        )
        .route(
            "/ws",
            get(|ws: WebSocketUpgrade| async move {
                ws.on_upgrade(|mut socket: WebSocket| async move {
                    let _ = socket.send(Message::Text(r#"{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":10}}}"#.into())).await;
                    tokio::time::sleep(Duration::from_millis(40)).await;
                    let _ = socket.send(Message::Text(r#"{"metadata":{"message_id":"r-1","message_type":"revocation"},"payload":{"subscription":{"id":"sub-1","type":"channel.chat.message","status":"authorization_revoked"}}}"#.into())).await;
                    tokio::time::sleep(Duration::from_millis(200)).await;
                })
            }),
        );

    let (base, ws_base) = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid", store.clone());
    oauth.set_endpoints(format!("{base}/device"), format!("{base}/token"));
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok".into(),
            refresh_token: "ref".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set(SECRET_TWITCH_USER_ID, "9999").unwrap();
    store.set(SECRET_TWITCH_USER_LOGIN, "mrpoundsign").unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth.clone()));
    let ws_url = format!("{ws_base}/ws");
    conn.set_event_sub_endpoints(
        &ws_url,
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );
    conn.set_running_for_test(true);

    let (_tx, rx) = watch::channel(false);
    let err = tokio::time::timeout(
        Duration::from_secs(2),
        conn.connect_and_stream_event_sub(&ws_url, "mrpoundsign", rx),
    )
    .await
    .expect("timeout")
    .unwrap_err();
    assert!(
        err.to_string().contains("authorization_revoked"),
        "got {err}"
    );
    assert!(!oauth.has_token(), "expected tokens cleared");
}

#[tokio::test]
async fn check_channel_live_401_refreshes_and_retries() {
    let app = Router::new()
        .route(
            "/token",
            post(|| async {
                Json(json!({
                    "access_token": "fresh-tok",
                    "refresh_token": "fresh-ref",
                    "expires_in": 3600
                }))
            }),
        )
        .route(
            "/helix/streams",
            get(|headers: HeaderMap| async move {
                if headers.get("authorization").and_then(|v| v.to_str().ok())
                    != Some("Bearer fresh-tok")
                {
                    return StatusCode::UNAUTHORIZED.into_response();
                }
                Json(json!({"data":[{"id":"stream-123","type":"live"}]})).into_response()
            }),
        );

    let (base, _) = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid", store);
    oauth.set_endpoints(format!("{base}/device"), format!("{base}/token"));
    oauth
        .save_tokens(&TokenResponse {
            access_token: "expired-tok".into(),
            refresh_token: "ref-1".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_event_sub_endpoints(
        "",
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );

    assert!(conn.check_channel_live("mrpoundsign").await.unwrap());
}

#[test]
fn parse_event_sub_bot_badge_signal() {
    let bot_msg = json!({
        "broadcaster_user_id": "9999",
        "broadcaster_user_login": "mrpoundsign",
        "broadcaster_user_name": "MrPoundSign",
        "chatter_user_id": "bot-42",
        "chatter_user_login": "customchannelbot",
        "chatter_user_name": "CustomChannelBot",
        "message_id": "msg-es-bot-1",
        "message_type": "text",
        "message": {"text": "Stream command output", "fragments": []},
        "badges": [{"set_id": "moderator", "id": "1"}, {"set_id": "bot-badge", "id": "1"}]
    });
    let bot_ev = parse_event_sub_notification(
        "channel.chat.message",
        "msg-es-bot-1",
        &bot_msg,
        "mrpoundsign",
    )
    .unwrap()
    .expect("bot");
    assert!(bot_ev.is_bot_signal);

    let human_msg = json!({
        "broadcaster_user_id": "9999",
        "broadcaster_user_login": "mrpoundsign",
        "broadcaster_user_name": "MrPoundSign",
        "chatter_user_id": "user-7",
        "chatter_user_login": "regularchatter",
        "chatter_user_name": "RegularChatter",
        "message_id": "msg-es-human-1",
        "message_type": "text",
        "message": {"text": "Hey everyone!", "fragments": []},
        "badges": [{"set_id": "subscriber", "id": "6"}]
    });
    let human_ev = parse_event_sub_notification(
        "channel.chat.message",
        "msg-es-human-1",
        &human_msg,
        "mrpoundsign",
    )
    .unwrap()
    .expect("human");
    assert!(!human_ev.is_bot_signal);
}

#[tokio::test]
async fn parse_event_sub_user_color_and_lookup_avatar_url() {
    let msg = json!({
        "broadcaster_user_id": "9999",
        "broadcaster_user_login": "mrpoundsign",
        "broadcaster_user_name": "MrPoundSign",
        "chatter_user_id": "user-99",
        "chatter_user_login": "neonchatter",
        "chatter_user_name": "NeonChatter",
        "color": "#9146FF",
        "message_id": "msg-es-color-1",
        "message_type": "text",
        "message": {"text": "Hello!", "fragments": []},
        "badges": []
    });
    let ev = parse_event_sub_notification(
        "channel.chat.message",
        "msg-es-color-1",
        &msg,
        "mrpoundsign",
    )
    .unwrap()
    .expect("ev");
    assert_eq!(ev.user_color, "#9146ff");

    let gql_hits = Arc::new(AtomicI32::new(0));
    let helix_hits = Arc::new(AtomicI32::new(0));
    let gh = gql_hits.clone();
    let hh = helix_hits.clone();

    let app = Router::new()
        .route(
            "/gql",
            post(move || {
                let gh = gh.clone();
                async move {
                    gh.fetch_add(1, Ordering::SeqCst);
                    Json(json!({"data":{"user":{"id":"u1","login":"anonuser","displayName":"AnonUser","profileImageURL":"https://cdn.test/gql-avatar.png"}}}))
                }
            }),
        )
        .route(
            "/helix/users",
            get(move || {
                let hh = hh.clone();
                async move {
                    hh.fetch_add(1, Ordering::SeqCst);
                    Json(json!({"data":[{"id":"u2","login":"helixuser","display_name":"HelixUser","profile_image_url":"https://cdn.test/helix-avatar.png"}]}))
                }
            }),
        );
    let (base, _) = spawn_axum(app).await;

    let conn = Connector::new(None, None, None);
    conn.set_event_sub_endpoints(
        "",
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );
    conn.set_gql_url(format!("{base}/gql"));

    let got = conn.lookup_avatar_url("@AnonUser").await;
    assert_eq!(got, "https://cdn.test/gql-avatar.png");
    let got_cached = conn.lookup_avatar_url("anonuser").await;
    assert_eq!(got_cached, got);
    assert_eq!(gql_hits.load(Ordering::SeqCst), 1);

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("test-client-id", store);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok".into(),
            refresh_token: "ref".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    conn.set_oauth_manager(Some(oauth));

    let got_helix = conn.lookup_avatar_url("helixuser").await;
    assert_eq!(got_helix, "https://cdn.test/helix-avatar.png");
    assert_eq!(helix_hits.load(Ordering::SeqCst), 1);
}

#[test]
fn parse_event_sub_outgoing_raid_and_reply_text() {
    // outgoing_raid
    let raid_json = json!({
        "from_broadcaster_user_id": "9999",
        "from_broadcaster_user_login": "mrpoundsign",
        "from_broadcaster_user_name": "MrPoundSign",
        "to_broadcaster_user_id": "4242",
        "to_broadcaster_user_login": "targetstreamer",
        "to_broadcaster_user_name": "TargetStreamer",
        "viewers": 77
    });
    let ev = parse_event_sub_notification("channel.raid", "raid-1", &raid_json, "mrpoundsign")
        .unwrap()
        .expect("raid");
    assert_eq!(ev.kind, EventKind::OutgoingRaid);
    assert_eq!(ev.user_name, "targetstreamer");
    assert_eq!(ev.display_name, "TargetStreamer");
    assert_eq!(ev.user_id, "4242");
    assert_eq!(ev.amount, 0.0);
    assert_eq!(ev.count, 77);

    // reply_message_body
    let reply_json = json!({
        "broadcaster_user_id": "9999",
        "broadcaster_user_login": "mrpoundsign",
        "broadcaster_user_name": "MrPoundSign",
        "chatter_user_id": "user-2",
        "chatter_user_login": "replier",
        "chatter_user_name": "Replier",
        "message_id": "msg-reply-1",
        "message_type": "text",
        "message": {"text": "Right back at you!", "fragments": []},
        "reply": {
            "parent_message_id": "parent-1",
            "parent_message_body": "How is the stream?",
            "parent_user_id": "user-1",
            "parent_user_login": "origuser",
            "parent_user_name": "OrigUser"
        },
        "badges": []
    });
    let ev = parse_event_sub_notification(
        "channel.chat.message",
        "msg-reply-1",
        &reply_json,
        "mrpoundsign",
    )
    .unwrap()
    .expect("reply");
    assert!(ev.is_reply);
    assert_eq!(ev.reply_to_user, "origuser");
    assert_eq!(ev.reply_to_text, "How is the stream?");

    // ctcp action /me framed
    let action_json = json!({
        "broadcaster_user_id": "100",
        "broadcaster_user_login": "mrpoundsign",
        "chatter_user_id": "200",
        "chatter_user_login": "octothorpebot",
        "chatter_user_name": "OctothorpeBot",
        "message_id": "msg-action-1",
        "message": {
            "text": "\u{0001}ACTION says \"Hello everyone!\" Kappa\u{0001}",
            "fragments": [
                {"type": "text", "text": "\u{0001}ACTION says \"Hello everyone!\" "},
                {"type": "emote", "text": "Kappa", "emote": {"id": "25"}},
                {"type": "text", "text": "\u{0001}"}
            ]
        },
        "badges": [{"set_id": "moderator", "id": "1"}]
    });
    let ev = parse_event_sub_notification(
        "channel.chat.message",
        "msg-action-1",
        &action_json,
        "mrpoundsign",
    )
    .unwrap()
    .expect("action");
    assert!(ev.is_action);
    assert_eq!(ev.kind, EventKind::Message);
    assert_eq!(ev.text, r#"says "Hello everyone!" Kappa"#);
    assert_eq!(ev.emote_spans.len(), 1);
    assert_eq!(ev.emote_spans[0].start, 23);
    assert_eq!(ev.emote_spans[0].end, 28);
    assert_eq!(ev.emote_spans[0].id, "25");

    // ctcp action /me unframed fragments
    let unframed_json = json!({
        "broadcaster_user_id": "100",
        "broadcaster_user_login": "mrpoundsign",
        "chatter_user_id": "201",
        "chatter_user_login": "viewer",
        "chatter_user_name": "Viewer",
        "message_id": "msg-action-unframed-1",
        "message": {
            "text": "\u{0001}ACTION waves Kappa\u{0001}",
            "fragments": [
                {"type": "text", "text": "waves "},
                {"type": "emote", "text": "Kappa", "emote": {"id": "25"}}
            ]
        },
        "badges": []
    });
    let ev = parse_event_sub_notification(
        "channel.chat.message",
        "msg-action-unframed-1",
        &unframed_json,
        "mrpoundsign",
    )
    .unwrap()
    .expect("unframed");
    assert!(ev.is_action);
    assert_eq!(ev.text, "waves Kappa");
    assert_eq!(ev.emote_spans.len(), 1);
    assert_eq!(ev.emote_spans[0].start, 6);
    assert_eq!(ev.emote_spans[0].end, 11);

    // populates OwnerID
    let owner_json = json!({
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "chatter_user_id": "202",
        "chatter_user_login": "viewer",
        "chatter_user_name": "Viewer",
        "message_id": "msg-owner-id-1",
        "message": {
            "text": "Kappa mrpouEnhance",
            "fragments": [
                {"type": "emote", "text": "Kappa", "emote": {"id": "25", "emote_set_id": "0", "owner_id": "0"}},
                {"type": "text", "text": " "},
                {"type": "emote", "text": "mrpouEnhance", "emote": {"id": "emotesv2_123", "emote_set_id": "99", "owner_id": "1001"}}
            ]
        },
        "badges": []
    });
    let ev = parse_event_sub_notification(
        "channel.chat.message",
        "msg-owner-id-1",
        &owner_json,
        "mrpoundsign",
    )
    .unwrap()
    .expect("owner");
    assert_eq!(ev.emote_spans.len(), 2);
    assert_eq!(ev.emote_spans[0].owner_id, "0");
    assert_eq!(ev.emote_spans[1].owner_id, "1001");
}
