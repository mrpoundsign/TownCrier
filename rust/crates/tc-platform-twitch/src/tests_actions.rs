use std::collections::HashMap;
use std::sync::Arc;
use std::time::Duration;

use axum::body::Bytes;
use axum::extract::{Query, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::IntoResponse;
use axum::routing::{delete, get, patch, post, put};
use axum::{Json, Router};
use parking_lot::Mutex;
use serde_json::{json, Value};
use tc_secrets::{MemoryStore, SecretStore};
use tokio::net::TcpListener;
use tokio::sync::mpsc;

use crate::actions::{ClipQueryOptions, CustomRewardUpdate};
use crate::connector::Connector;
use crate::oauth::{
    required_scopes_for_action, OAuthManager, TokenResponse, BOT_WRITE_TWITCH_SCOPES,
    SECRET_TWITCH_USER_ID, SECRET_TWITCH_USER_LOGIN,
};

async fn spawn_axum(app: Router) -> String {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("local_addr");
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    format!("http://{addr}")
}

#[tokio::test]
async fn bot_oauth_scopes_and_prefix_isolation() {
    let store = Arc::new(MemoryStore::new());
    let broadcaster = OAuthManager::new("cid-broadcaster", store.clone());
    let bot = OAuthManager::new_bot("cid-bot", store);

    broadcaster
        .save_tokens(&TokenResponse {
            access_token: "tok-broadcaster".into(),
            scope: vec!["user:read:chat".into(), "bits:read".into()],
            expires_in: 3600,
            ..Default::default()
        })
        .expect("save broadcaster");
    bot.save_tokens(&TokenResponse {
        access_token: "tok-bot".into(),
        scope: vec!["user:write:chat".into()],
        expires_in: 3600,
        ..Default::default()
    })
    .expect("save bot");

    assert_eq!(
        broadcaster.get_valid_access_token().await.unwrap(),
        "tok-broadcaster"
    );
    assert_eq!(bot.get_valid_access_token().await.unwrap(), "tok-bot");

    assert!(!broadcaster.has_scope("user:write:chat"));
    assert!(!broadcaster
        .missing_scopes(BOT_WRITE_TWITCH_SCOPES)
        .is_empty());
    assert!(bot.has_scope("user:write:chat"));
}

#[derive(Default)]
struct OutboundState {
    calls: Vec<String>,
    last_chat_auth: String,
    last_chat_body: Value,
    last_announce_auth: String,
    last_announce_mod_id: String,
    announce_reject_bot: bool,
}

#[tokio::test]
async fn twitch_outbound_actions_with_bot_account() {
    let state = Arc::new(Mutex::new(OutboundState::default()));

    let app = Router::new()
        .route(
            "/validate",
            get(|headers: HeaderMap| async move {
                let auth = headers
                    .get("authorization")
                    .and_then(|v| v.to_str().ok())
                    .unwrap_or("");
                let tok = auth
                    .strip_prefix("OAuth ")
                    .or_else(|| auth.strip_prefix("Bearer "))
                    .unwrap_or(auth);
                let (uid, login) = if tok == "tok-bot" {
                    ("555", "octothorpebot")
                } else {
                    ("111", "streamerchan")
                };
                Json(json!({"user_id": uid, "login": login}))
            }),
        )
        .route(
            "/users",
            get(
                |State(st): State<Arc<Mutex<OutboundState>>>,
                 headers: HeaderMap,
                 Query(q): Query<HashMap<String, String>>| async move {
                    st.lock().calls.push("GET /users".into());
                    let login = q.get("login").cloned().unwrap_or_default();
                    if login == "missinguser" {
                        return Json(json!({"data": []}));
                    }
                    let auth = headers
                        .get("authorization")
                        .and_then(|v| v.to_str().ok())
                        .unwrap_or("");
                    let id = if login == "octothorpebot"
                        || (auth == "Bearer tok-bot" && login.is_empty())
                    {
                        "555"
                    } else if login == "streamerchan"
                        || (auth == "Bearer tok-broadcaster" && login.is_empty())
                    {
                        "111"
                    } else {
                        "999"
                    };
                    Json(json!({"data": [{"id": id, "login": login, "display_name": login}]}))
                },
            ),
        )
        .route(
            "/games",
            get(
                |State(st): State<Arc<Mutex<OutboundState>>>,
                 Query(q): Query<HashMap<String, String>>| async move {
                    st.lock().calls.push("GET /games".into());
                    let name = q.get("name").cloned().unwrap_or_default();
                    if name.eq_ignore_ascii_case("Software and Game Development") {
                        Json(json!({"data": [{"id": "1469308723", "name": "Software and Game Development"}]}))
                    } else {
                        Json(json!({"data": []}))
                    }
                },
            ),
        )
        .route(
            "/chat/messages",
            post(
                |State(st): State<Arc<Mutex<OutboundState>>>, headers: HeaderMap, body: Bytes| async move {
                    let mut s = st.lock();
                    s.calls.push("POST /chat/messages".into());
                    s.last_chat_auth = headers
                        .get("authorization")
                        .and_then(|v| v.to_str().ok())
                        .unwrap_or("")
                        .to_string();
                    s.last_chat_body = serde_json::from_slice(&body).unwrap_or(Value::Null);
                    StatusCode::OK
                },
            ),
        )
        .route(
            "/chat/announcements",
            post(
                |State(st): State<Arc<Mutex<OutboundState>>>,
                 headers: HeaderMap,
                 Query(q): Query<HashMap<String, String>>| async move {
                    let auth = headers
                        .get("authorization")
                        .and_then(|v| v.to_str().ok())
                        .unwrap_or("")
                        .to_string();
                    let mut s = st.lock();
                    s.calls.push("POST /chat/announcements".into());
                    if s.announce_reject_bot && auth == "Bearer tok-bot" {
                        return (
                            StatusCode::FORBIDDEN,
                            r#"{"error":"Forbidden","status":403,"message":"bot is not a moderator"}"#,
                        )
                            .into_response();
                    }
                    s.last_announce_auth = auth;
                    s.last_announce_mod_id = q.get("moderator_id").cloned().unwrap_or_default();
                    StatusCode::NO_CONTENT.into_response()
                },
            ),
        )
        .route(
            "/chat/shoutouts",
            post(|State(st): State<Arc<Mutex<OutboundState>>>| async move {
                st.lock().calls.push("POST /chat/shoutouts".into());
                StatusCode::NO_CONTENT
            }),
        )
        .route(
            "/channel_points/custom_rewards/redemptions",
            patch(|State(st): State<Arc<Mutex<OutboundState>>>| async move {
                st.lock()
                    .calls
                    .push("PATCH /channel_points/custom_rewards/redemptions".into());
                StatusCode::OK
            }),
        )
        .route(
            "/channel_points/custom_rewards",
            get(|State(st): State<Arc<Mutex<OutboundState>>>| async move {
                st.lock()
                    .calls
                    .push("GET /channel_points/custom_rewards".into());
                Json(json!({
                    "data": [
                        {
                            "id": "rew-1",
                            "title": "Hydrate",
                            "cost": 500,
                            "prompt": "Drink water",
                            "is_enabled": true,
                            "is_paused": false,
                            "is_user_input_required": false
                        },
                        {
                            "id": "rew-2",
                            "title": "TTS Alert",
                            "cost": 1000,
                            "is_enabled": true,
                            "is_user_input_required": true
                        }
                    ]
                }))
            }),
        )
        .route(
            "/clips",
            post(|State(st): State<Arc<Mutex<OutboundState>>>| async move {
                st.lock().calls.push("POST /clips".into());
                Json(json!({"data": [{"id": "ClipABC", "edit_url": "https://clips.twitch.tv/ClipABC/edit"}]}))
            }),
        )
        .route(
            "/streams/markers",
            post(|State(st): State<Arc<Mutex<OutboundState>>>| async move {
                st.lock().calls.push("POST /streams/markers".into());
                StatusCode::OK
            }),
        )
        .route(
            "/channels",
            patch(|State(st): State<Arc<Mutex<OutboundState>>>| async move {
                st.lock().calls.push("PATCH /channels".into());
                StatusCode::NO_CONTENT
            }),
        )
        .route(
            "/moderation/bans",
            delete(|State(st): State<Arc<Mutex<OutboundState>>>| async move {
                st.lock().calls.push("DELETE /moderation/bans".into());
                StatusCode::NO_CONTENT
            }),
        )
        .with_state(state.clone());

    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid-broadcaster", store.clone());
    oauth.set_helix_base_url(&base);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-broadcaster".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set(SECRET_TWITCH_USER_ID, "111").unwrap();
    store.set(SECRET_TWITCH_USER_LOGIN, "streamerchan").unwrap();

    let bot_oauth = OAuthManager::new_bot("cid-bot", store.clone());
    bot_oauth.set_helix_base_url(&base);
    bot_oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-bot".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set("twitch_bot_user_id", "555").unwrap();
    store.set("twitch_bot_user_login", "octothorpebot").unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_bot_oauth_manager(Some(bot_oauth));
    conn.set_channel_and_broadcaster_for_test("streamerchan", "111");
    conn.set_event_sub_endpoints("", &base, &format!("{base}/validate"), None);

    conn.reply_chat_message("hello chat", "msg-42")
        .await
        .unwrap();
    {
        let s = state.lock();
        assert_eq!(s.last_chat_auth, "Bearer tok-bot");
        assert_eq!(s.last_chat_body["sender_id"], "555");
        assert_eq!(s.last_chat_body["broadcaster_id"], "111");
        assert_eq!(s.last_chat_body["reply_parent_message_id"], "msg-42");
    }

    // 1. auto prefers bot account for announcements
    conn.send_announcement("Live now!", "blue").await.unwrap();
    {
        let s = state.lock();
        assert_eq!(s.last_announce_auth, "Bearer tok-bot");
        assert_eq!(s.last_announce_mod_id, "555");
    }

    // 2. explicit broadcaster override
    conn.send_announcement_as("Streamer announcement", "purple", "broadcaster")
        .await
        .unwrap();
    {
        let s = state.lock();
        assert_eq!(s.last_announce_auth, "Bearer tok-broadcaster");
        assert_eq!(s.last_announce_mod_id, "111");
    }

    // 3. 403 fallback on auto, error on explicit bot
    state.lock().announce_reject_bot = true;
    assert!(conn
        .send_announcement_as("Bot only", "", "bot")
        .await
        .is_err());
    conn.send_announcement_as("Auto fallback", "", "auto")
        .await
        .unwrap();
    {
        let mut s = state.lock();
        assert_eq!(s.last_announce_auth, "Bearer tok-broadcaster");
        assert_eq!(s.last_announce_mod_id, "111");
        s.announce_reject_bot = false;
    }

    conn.send_shoutout("", "friendchan").await.unwrap();
    conn.update_redemption_status("rew-1", "red-1", "FULFILLED")
        .await
        .unwrap();

    let rewards = conn.list_custom_rewards().await.unwrap();
    assert_eq!(rewards.len(), 2);
    assert_eq!(rewards[0].id, "rew-1");
    assert_eq!(rewards[0].title, "Hydrate");
    assert_eq!(rewards[0].cost, 500);
    assert!(rewards[1].is_user_input_required);

    let clip_url = conn.create_clip().await.unwrap();
    assert_eq!(clip_url, "https://clips.twitch.tv/ClipABC/edit");

    conn.create_stream_marker("Cool moment").await.unwrap();
    conn.modify_channel_info("Building TownCrier", "509658", &["Coding".into()])
        .await
        .unwrap();
    conn.unban_user("999", "friendchan").await.unwrap();

    {
        let calls = state.lock().calls.clone();
        for expected in [
            "POST /chat/messages",
            "POST /chat/announcements",
            "POST /chat/shoutouts",
            "GET /channel_points/custom_rewards",
            "PATCH /channel_points/custom_rewards/redemptions",
            "POST /clips",
            "POST /streams/markers",
            "PATCH /channels",
            "DELETE /moderation/bans",
        ] {
            assert!(
                calls.iter().any(|c| c == expected),
                "missing call {expected} in {calls:?}"
            );
        }
    }

    // 4. SendShoutoutAs validates user existence before calling /chat/shoutouts
    let before = state.lock().calls.len();
    let err = conn
        .send_shoutout_as("", "@missinguser", "auto")
        .await
        .unwrap_err();
    assert!(err.to_string().contains("not found"), "got {err}");
    assert!(!state.lock().calls[before..]
        .iter()
        .any(|c| c == "POST /chat/shoutouts"));

    let err = conn
        .send_shoutout_as("", "   @  ", "auto")
        .await
        .unwrap_err();
    assert!(err.to_string().contains("required"), "got {err}");

    let (res_login, res_id) = conn
        .send_shoutout_as("", "@friendchan", "broadcaster")
        .await
        .unwrap();
    assert_eq!(res_login, "friendchan");
    assert_eq!(res_id, "999");

    // ResolveGameID
    assert_eq!(conn.resolve_game_id("509658").await.unwrap(), "509658");
    assert_eq!(
        conn.resolve_game_id("Software and Game Development")
            .await
            .unwrap(),
        "1469308723"
    );
    let err = conn
        .resolve_game_id("Nonexistent Category XYZ")
        .await
        .unwrap_err();
    assert!(err.to_string().contains("not found"), "got {err}");
}

#[tokio::test]
async fn lookup_user_caches_found_and_missing_and_skips_errors() {
    #[derive(Default)]
    struct St {
        count: usize,
        fail: bool,
    }
    let st = Arc::new(Mutex::new(St::default()));
    let app = Router::new()
        .route(
            "/users",
            get(
                |State(st): State<Arc<Mutex<St>>>, Query(q): Query<HashMap<String, String>>| async move {
                    let fail = {
                        let mut s = st.lock();
                        s.count += 1;
                        s.fail
                    };
                    if fail {
                        return (
                            StatusCode::INTERNAL_SERVER_ERROR,
                            Json(json!({"error": "server error"})),
                        )
                            .into_response();
                    }
                    match q.get("login").map(String::as_str) {
                        Some("karenchaudesigns") => (
                            StatusCode::OK,
                            Json(json!({"data": [{"id": "4242", "login": "karenchaudesigns", "display_name": "KarenChauDesigns"}]})),
                        )
                            .into_response(),
                        Some("bad!name") => (
                            StatusCode::BAD_REQUEST,
                            Json(json!({"error": "Bad Request", "status": 400})),
                        )
                            .into_response(),
                        _ => (StatusCode::OK, Json(json!({"data": []}))).into_response(),
                    }
                },
            ),
        )
        .with_state(st.clone());

    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid", store);
    oauth.set_helix_base_url(&base);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-broadcaster".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_event_sub_endpoints("", &base, "", None);

    // 1. Found user cached
    let (info, exists) = conn.lookup_user("@KarenChauDesigns").await.unwrap();
    assert!(exists);
    assert_eq!(info.id, "4242");
    assert_eq!(info.login, "karenchaudesigns");
    assert_eq!(info.display_name, "KarenChauDesigns");
    assert_eq!(st.lock().count, 1);

    let (info2, exists2) = conn.lookup_user("KARENCHAUDESIGNS").await.unwrap();
    assert!(exists2);
    assert_eq!(info, info2);
    assert_eq!(st.lock().count, 1);

    // 2. Missing cached
    let (_, exists) = conn.lookup_user("nobody_here").await.unwrap();
    assert!(!exists);
    assert_eq!(st.lock().count, 2);
    let (_, exists) = conn.lookup_user("nobody_here").await.unwrap();
    assert!(!exists);
    assert_eq!(st.lock().count, 2);

    // 3. 400 returns exists=false
    let (_, exists) = conn.lookup_user("bad!name").await.unwrap();
    assert!(!exists);
    assert_eq!(st.lock().count, 3);

    // 4. 500 not cached
    st.lock().fail = true;
    assert!(conn.lookup_user("flakyuser").await.is_err());
    assert_eq!(st.lock().count, 4);
    st.lock().fail = false;
    let (_, exists) = conn.lookup_user("flakyuser").await.unwrap();
    assert!(!exists);
    assert_eq!(st.lock().count, 5);
}

#[tokio::test]
async fn get_channel_info_direct_by_id_and_by_login_caching() {
    #[derive(Default)]
    struct St {
        calls: Vec<String>,
        fail: bool,
    }
    let st = Arc::new(Mutex::new(St::default()));
    let app = Router::new()
        .route(
            "/users",
            get(
                |State(st): State<Arc<Mutex<St>>>, Query(q): Query<HashMap<String, String>>| async move {
                    let login = q.get("login").cloned().unwrap_or_default();
                    let fail = {
                        let mut s = st.lock();
                        s.calls.push(format!("/users?login={login}"));
                        s.fail
                    };
                    if fail {
                        return (StatusCode::INTERNAL_SERVER_ERROR, Json(json!({"error":"err"}))).into_response();
                    }
                    if login == "friendchan" {
                        Json(json!({"data": [{"id": "999", "login": "friendchan", "display_name": "FriendChan"}]})).into_response()
                    } else {
                        Json(json!({"data": []})).into_response()
                    }
                },
            ),
        )
        .route(
            "/channels",
            get(
                |State(st): State<Arc<Mutex<St>>>, Query(q): Query<HashMap<String, String>>| async move {
                    let bid = q.get("broadcaster_id").cloned().unwrap_or_default();
                    let fail = {
                        let mut s = st.lock();
                        s.calls.push(format!("/channels?broadcaster_id={bid}"));
                        s.fail
                    };
                    if fail {
                        return (StatusCode::INTERNAL_SERVER_ERROR, Json(json!({"error":"err"}))).into_response();
                    }
                    match bid.as_str() {
                        "9001" => Json(json!({"data":[{"broadcaster_id":"9001","broadcaster_login":"raiderchan","broadcaster_name":"RaiderChan","broadcaster_language":"en","game_id":"509658","game_name":"Just Chatting","title":"Late Night Co-Working!","tags":["Cozy","Dev"]}]})).into_response(),
                        "999" => Json(json!({"data":[{"broadcaster_id":"999","broadcaster_login":"friendchan","broadcaster_name":"FriendChan","broadcaster_language":"en","game_id":"1469308723","game_name":"Software and Game Development","title":"Building Bot Actions","tags":["Go"]}]})).into_response(),
                        "badid" => (StatusCode::BAD_REQUEST, Json(json!({"error":"Bad Request","status":400}))).into_response(),
                        _ => Json(json!({"data": []})).into_response(),
                    }
                },
            ),
        )
        .with_state(st.clone());

    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid", store);
    oauth.set_helix_base_url(&base);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-broadcaster".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_event_sub_endpoints("", &base, "", None);

    let (info, found) = conn.get_channel_info("9001", "raiderchan").await.unwrap();
    assert!(found);
    assert_eq!(info.title, "Late Night Co-Working!");
    assert_eq!(info.category, "Just Chatting");
    assert_eq!(info.tags, vec!["Cozy", "Dev"]);

    let (info2, found2) = conn.get_channel_info("9001", "raiderchan").await.unwrap();
    assert!(found2);
    assert_eq!(info, info2);
    assert_eq!(st.lock().calls, vec!["/channels?broadcaster_id=9001"]);

    let (finfo, ffound) = conn.get_channel_info("", "@FriendChan").await.unwrap();
    assert!(ffound);
    assert_eq!(finfo.title, "Building Bot Actions");
    assert_eq!(finfo.category, "Software and Game Development");

    let (finfo2, ffound2) = conn.get_channel_info("", "friendchan").await.unwrap();
    assert!(ffound2);
    assert_eq!(finfo, finfo2);
    assert_eq!(
        st.lock().calls,
        vec![
            "/channels?broadcaster_id=9001",
            "/users?login=friendchan",
            "/channels?broadcaster_id=999",
        ]
    );

    assert!(!conn.get_channel_info("badid", "").await.unwrap().1);
    assert!(!conn.get_channel_info("badid", "").await.unwrap().1);
    assert!(!conn.get_channel_info("emptyid", "").await.unwrap().1);
    assert!(!conn.get_channel_info("emptyid", "").await.unwrap().1);

    st.lock().fail = true;
    let before = st.lock().calls.len();
    assert!(conn.get_channel_info("9001-flaky", "").await.is_err());
    st.lock().fail = false;
    assert_eq!(st.lock().calls.len(), before + 1);
    assert!(!conn.get_channel_info("9001-flaky", "").await.unwrap().1);
    assert_eq!(st.lock().calls.len(), before + 2);
}

#[tokio::test]
async fn twitch_extended_platform_actions_and_scopes() {
    assert!(required_scopes_for_action("toggle_reward").contains(&"channel:manage:redemptions"));
    assert!(required_scopes_for_action("clear_chat").contains(&"moderator:manage:chat_messages"));
    assert!(required_scopes_for_action("chat_mode").contains(&"moderator:manage:chat_settings"));
    assert!(required_scopes_for_action("shield_mode").contains(&"moderator:manage:shield_mode"));
    assert!(required_scopes_for_action("commercial").contains(&"channel:edit:commercial"));
    assert!(required_scopes_for_action("raid").contains(&"channel:manage:raids"));

    #[derive(Default)]
    struct St {
        calls: Vec<String>,
        last_patch_reward: Value,
        last_chat_settings: Value,
        last_shield: Value,
        last_commercial: Value,
        raid_to_id: String,
    }
    let st = Arc::new(Mutex::new(St::default()));
    let app = Router::new()
        .route(
            "/channel_points/custom_rewards",
            get(|| async {
                Json(json!({"data": [{"id": "rew-1", "title": "Hydrate", "is_enabled": true, "is_paused": false}]}))
            })
            .patch(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                st.lock().last_patch_reward = serde_json::from_slice(&body).unwrap_or(Value::Null);
                Json(json!({"data": [{"id": "rew-1", "title": "Hydrate"}]}))
            }),
        )
        .route(
            "/moderation/chat",
            delete(|State(st): State<Arc<Mutex<St>>>| async move {
                st.lock().calls.push("DELETE /moderation/chat".into());
                StatusCode::NO_CONTENT
            }),
        )
        .route(
            "/chat/settings",
            patch(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                st.lock().last_chat_settings = serde_json::from_slice(&body).unwrap_or(Value::Null);
                Json(json!({"data": [{}]}))
            }),
        )
        .route(
            "/moderation/shield_mode",
            put(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                st.lock().last_shield = serde_json::from_slice(&body).unwrap_or(Value::Null);
                Json(json!({"data": [{"is_active": true}]}))
            }),
        )
        .route(
            "/channels/commercial",
            post(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                st.lock().last_commercial = serde_json::from_slice(&body).unwrap_or(Value::Null);
                Json(json!({"data": [{"length": 60}]}))
            }),
        )
        .route(
            "/users",
            get(|Query(q): Query<HashMap<String, String>>| async move {
                let login = q.get("login").cloned().unwrap_or_default();
                Json(json!({"data": [{"id": "777", "login": login, "display_name": login}]}))
            }),
        )
        .route(
            "/raids",
            post(|State(st): State<Arc<Mutex<St>>>, Query(q): Query<HashMap<String, String>>| async move {
                st.lock().raid_to_id = q.get("to_broadcaster_id").cloned().unwrap_or_default();
                Json(json!({"data": [{"created_at": "now"}]}))
            })
            .delete(|State(st): State<Arc<Mutex<St>>>| async move {
                st.lock().calls.push("DELETE /raids".into());
                StatusCode::NO_CONTENT
            }),
        )
        .with_state(st.clone());

    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid-b", store.clone());
    oauth.set_helix_base_url(&base);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-b".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set(SECRET_TWITCH_USER_ID, "111").unwrap();
    store.set(SECRET_TWITCH_USER_LOGIN, "streamer").unwrap();

    let bot_oauth = OAuthManager::new_bot("cid-bot", store.clone());
    bot_oauth.set_helix_base_url(&base);
    bot_oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-bot".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set("twitch_bot_user_id", "555").unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_bot_oauth_manager(Some(bot_oauth));
    conn.set_channel_and_broadcaster_for_test("streamer", "111");
    conn.set_event_sub_endpoints("", &base, &format!("{base}/validate"), None);

    let title = conn
        .update_custom_reward_state("Hydrate", "pause")
        .await
        .unwrap();
    assert_eq!(title, "Hydrate");
    assert_eq!(st.lock().last_patch_reward["is_paused"], true);

    conn.clear_chat_as("bot").await.unwrap();
    conn.update_chat_settings_as("slow_on", 10, "bot")
        .await
        .unwrap();
    assert_eq!(st.lock().last_chat_settings["slow_mode"], true);
    assert_eq!(st.lock().last_chat_settings["slow_mode_wait_time"], 10);

    conn.set_shield_mode_as(true, "broadcaster").await.unwrap();
    assert_eq!(st.lock().last_shield["is_active"], true);

    conn.start_commercial(60).await.unwrap();
    assert_eq!(st.lock().last_commercial["length"], 60);

    let (login, id) = conn.start_raid("", "@Friend").await.unwrap();
    assert_eq!(login, "friend");
    assert_eq!(id, "777");
    assert_eq!(st.lock().raid_to_id, "777");

    conn.cancel_raid().await.unwrap();

    let calls = st.lock().calls.clone();
    assert!(calls.contains(&"DELETE /moderation/chat".to_string()));
    assert!(calls.contains(&"DELETE /raids".to_string()));
}

#[tokio::test]
async fn bot_account_scopes_poll_token_string_and_notify() {
    #[derive(Default)]
    struct St {
        requested_scopes: String,
        poll_count: usize,
    }
    let st = Arc::new(Mutex::new(St::default()));
    let app = Router::new()
        .route(
            "/device",
            post(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                st.lock().requested_scopes = String::from_utf8_lossy(&body).to_string();
                Json(json!({
                    "device_code": "dev-1",
                    "user_code": "ABCD-EFGH",
                    "verification_uri": "https://www.twitch.tv/activate",
                    "expires_in": 600,
                    "interval": 1
                }))
            }),
        )
        .route(
            "/token",
            post(|State(st): State<Arc<Mutex<St>>>| async move {
                let n = {
                    let mut s = st.lock();
                    s.poll_count += 1;
                    s.poll_count
                };
                if n == 1 {
                    (
                        StatusCode::OK,
                        r#"{"access_token":"bot-tok-1","refresh_token":"bot-ref-1","expires_in":3600,"token_type":"bearer","scope":"user:write:chat moderator:manage:announcements"}"#,
                    )
                        .into_response()
                } else {
                    (StatusCode::OK, "not-json").into_response()
                }
            }),
        )
        .route(
            "/users",
            get(|| async {
                Json(json!({"data": [{"id": "555", "login": "mybot", "display_name": "MyBot"}]}))
            }),
        )
        .with_state(st.clone());

    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let bot_oauth = OAuthManager::new_bot("cid-bot", store);
    bot_oauth.set_endpoints(format!("{base}/device"), format!("{base}/token"));
    bot_oauth.set_helix_base_url(&base);

    let (tx, mut rx) = mpsc::channel(2);
    bot_oauth.add_on_auth_change(Arc::new(move || {
        let _ = tx.try_send(());
    }));

    let d_resp = bot_oauth.request_device_code(&[]).await.unwrap();
    assert_eq!(d_resp.device_code, "dev-1");
    let req_scopes = st.lock().requested_scopes.clone();
    assert!(
        req_scopes.contains("user%3Awrite%3Achat"),
        "got {req_scopes}"
    );
    assert!(!req_scopes.contains("channel%3Aedit%3Acommercial"));
    assert!(!req_scopes.contains("channel%3Amanage%3Araids"));

    let t_resp = bot_oauth
        .poll_token_with_interval("dev-1", Duration::from_millis(20))
        .await
        .unwrap();
    assert_eq!(
        t_resp.scope,
        vec!["user:write:chat", "moderator:manage:announcements"]
    );
    assert!(rx.try_recv().is_ok(), "expected auth change notification");

    assert!(bot_oauth
        .poll_token_with_interval("dev-1", Duration::from_millis(20))
        .await
        .is_err());
}

#[tokio::test]
async fn get_broadcaster_info_and_get_follow_age() {
    let app = Router::new()
        .route(
            "/users",
            get(|Query(q): Query<HashMap<String, String>>| async move {
                let id = q.get("id").map(String::as_str).unwrap_or("");
                let login = q.get("login").map(String::as_str).unwrap_or("");
                if id == "111" || login == "streamerchan" {
                    Json(json!({"data": [{"id": "111", "login": "streamerchan", "display_name": "StreamerChan"}]}))
                } else if login == "alice" {
                    Json(json!({"data": [{"id": "222", "login": "alice", "display_name": "Alice"}]}))
                } else if login == "bob" {
                    Json(json!({"data": [{"id": "333", "login": "bob", "display_name": "Bob"}]}))
                } else {
                    Json(json!({"data": []}))
                }
            }),
        )
        .route(
            "/channels",
            get(|| async {
                Json(json!({"data": [{
                    "broadcaster_id": "111",
                    "broadcaster_name": "StreamerChan",
                    "title": "Late Night Coding",
                    "game_name": "Software and Game Development"
                }]}))
            }),
        )
        .route(
            "/channels/followers",
            get(|Query(q): Query<HashMap<String, String>>| async move {
                if q.get("user_id").map(String::as_str) == Some("222") {
                    Json(json!({"data": [{
                        "user_id": "222",
                        "user_login": "alice",
                        "user_name": "Alice",
                        "followed_at": "2024-01-15T10:20:30Z"
                    }]}))
                } else {
                    Json(json!({"data": []}))
                }
            }),
        );

    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid-broadcaster", store.clone());
    oauth.set_helix_base_url(&base);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-broadcaster".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set(SECRET_TWITCH_USER_ID, "111").unwrap();
    store.set(SECRET_TWITCH_USER_LOGIN, "streamerchan").unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_channel_and_broadcaster_for_test("streamerchan", "111");
    conn.set_event_sub_endpoints("", &base, "", None);

    let b_info = conn.get_broadcaster_info().await.unwrap();
    assert_eq!(b_info.id, "111");
    assert_eq!(b_info.login, "streamerchan");
    assert_eq!(b_info.display_name, "StreamerChan");
    assert_eq!(b_info.title, "Late Night Coding");
    assert_eq!(b_info.game, "Software and Game Development");

    let fa_alice = conn.get_follow_age("@Alice").await.unwrap();
    assert!(fa_alice.following);
    assert_eq!(fa_alice.user_id, "222");
    assert_eq!(fa_alice.user_name, "Alice");
    assert_eq!(chrono::Datelike::year(&fa_alice.followed_at.unwrap()), 2024);

    let fa_bob = conn.get_follow_age("bob").await.unwrap();
    assert!(!fa_bob.following);
    assert_eq!(fa_bob.user_id, "333");

    assert!(!conn.get_follow_age("streamerchan").await.unwrap().following);
    assert!(
        !conn
            .get_follow_age("nobody_exists")
            .await
            .unwrap()
            .following
    );
}

#[tokio::test]
async fn phase5_twitch_helix_polls_predictions_whisper_warn_mods_vips_clips_rewards() {
    assert_eq!(
        required_scopes_for_action("create_poll"),
        &["channel:manage:polls"]
    );
    assert_eq!(
        required_scopes_for_action("create_prediction"),
        &["channel:manage:predictions"]
    );
    assert_eq!(
        required_scopes_for_action("whisper"),
        &["user:manage:whispers"]
    );
    assert_eq!(
        required_scopes_for_action("warn_user"),
        &["moderator:manage:warnings"]
    );
    assert_eq!(
        required_scopes_for_action("add_moderator"),
        &["channel:manage:moderators"]
    );
    assert_eq!(
        required_scopes_for_action("list_vips"),
        &["channel:manage:vips"]
    );
    assert_eq!(
        required_scopes_for_action("update_reward"),
        &["channel:manage:redemptions"]
    );
    assert!(required_scopes_for_action("get_clips").is_empty());

    let last_reward_patch = Arc::new(Mutex::new(Value::Null));
    let app = Router::new()
        .route(
            "/users",
            get(|Query(q): Query<HashMap<String, String>>| async move {
                let login = q.get("login").cloned().unwrap_or_default();
                Json(json!({"data": [{"id": "999", "login": login, "display_name": login}]}))
            }),
        )
        .route(
            "/polls",
            post(|| async { Json(json!({"data": [{"id": "poll-123"}]})) })
                .patch(|| async { Json(json!({"data": []})) }),
        )
        .route(
            "/predictions",
            post(|| async { Json(json!({"data": [{"id": "pred-456"}]})) })
                .patch(|| async { Json(json!({"data": []})) }),
        )
        .route("/whispers", post(|| async { StatusCode::NO_CONTENT }))
        .route(
            "/moderation/warnings",
            post(|| async { Json(json!({"data": [{"user_id": "999"}]})) }),
        )
        .route(
            "/moderation/moderators",
            post(|| async { StatusCode::NO_CONTENT }).delete(|| async { StatusCode::NO_CONTENT }),
        )
        .route(
            "/channels/vips",
            post(|| async { StatusCode::NO_CONTENT })
                .delete(|| async { StatusCode::NO_CONTENT })
                .get(|| async {
                    Json(json!({"data": [{"user_id": "77", "user_login": "vip1", "user_name": "VipOne"}]}))
                }),
        )
        .route(
            "/clips",
            get(|| async {
                Json(json!({"data": [{"id": "clip-1", "url": "https://clips.twitch.tv/clip-1", "title": "Nice", "creator_id": "42", "is_featured": true, "created_at": "2026-01-01T00:00:00Z"}]}))
            }),
        )
        .route(
            "/channel_points/custom_rewards",
            get(|| async {
                Json(json!({"data": [{"id": "rw-1", "title": "Hydrate", "cost": 250, "is_enabled": true}]}))
            })
            .patch(|State(p): State<Arc<Mutex<Value>>>, body: Bytes| async move {
                *p.lock() = serde_json::from_slice(&body).unwrap_or(Value::Null);
                Json(json!({"data": []}))
            }),
        )
        .with_state(last_reward_patch.clone());

    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid-broadcaster", store.clone());
    oauth.set_helix_base_url(&base);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-b".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set(SECRET_TWITCH_USER_ID, "111").unwrap();
    store.set(SECRET_TWITCH_USER_LOGIN, "streamerchan").unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_channel_and_broadcaster_for_test("streamerchan", "111");
    conn.set_event_sub_endpoints("", &base, "", None);

    let poll_id = conn
        .create_poll("Lunch?", &["Pizza".into(), "Tacos".into()], 60, 100)
        .await
        .unwrap();
    assert_eq!(poll_id, "poll-123");
    conn.end_poll(&poll_id, "TERMINATED").await.unwrap();

    let pred_id = conn
        .create_prediction("Win?", &["Yes".into(), "No".into()], 120)
        .await
        .unwrap();
    assert_eq!(pred_id, "pred-456");
    conn.end_prediction(&pred_id, "RESOLVED", "out-1")
        .await
        .unwrap();

    conn.send_whisper_as("", "alice", "hello", "")
        .await
        .unwrap();
    conn.warn_user_as("", "alice", "be kind", "").await.unwrap();
    conn.add_moderator("", "alice").await.unwrap();
    conn.remove_moderator("", "alice").await.unwrap();
    conn.add_vip("", "alice").await.unwrap();
    conn.remove_vip("", "alice").await.unwrap();

    let vips = conn.list_vips().await.unwrap();
    assert_eq!(vips.len(), 1);
    assert_eq!(vips[0].login, "vip1");

    let clips = conn
        .get_clips(ClipQueryOptions {
            broadcaster_login: "alice".into(),
            first: 5,
            is_featured: Some(true),
            ..Default::default()
        })
        .await
        .unwrap();
    assert_eq!(clips.len(), 1);
    assert_eq!(clips[0].id, "clip-1");

    conn.update_custom_reward(
        "Hydrate",
        CustomRewardUpdate {
            cost: Some(50),
            cost_additive: true,
            ..Default::default()
        },
    )
    .await
    .unwrap();
    assert_eq!(last_reward_patch.lock()["cost"], 300);
}

#[tokio::test]
async fn community_audit_twitch_helix_endpoints() {
    assert_eq!(
        required_scopes_for_action("add_blocked_term"),
        &["moderator:manage:blocked_terms"]
    );
    assert_eq!(
        required_scopes_for_action("add_channel_tag"),
        &["channel:manage:broadcast"]
    );
    assert_eq!(
        required_scopes_for_action("toggle_reward_group"),
        &["channel:manage:redemptions"]
    );
    assert_eq!(
        required_scopes_for_action("follower_count"),
        &["moderator:read:followers"]
    );
    assert_eq!(
        required_scopes_for_action("random_users"),
        &["moderator:read:chatters"]
    );
    assert!(required_scopes_for_action("viewer_count").is_empty());

    #[derive(Default)]
    struct St {
        patch_payloads: Vec<String>,
        last_blocked_term: String,
    }
    let st = Arc::new(Mutex::new(St::default()));
    let app = Router::new()
        .route(
            "/users",
            get(|| async {
                Json(json!({"data": [{"id": "222", "login": "targetuser", "display_name": "TargetUser"}]}))
            }),
        )
        .route(
            "/streams",
            get(|| async { Json(json!({"data": [{"viewer_count": 421}]})) }),
        )
        .route(
            "/channels/followers",
            get(|| async { Json(json!({"total": 9876, "data": []})) }),
        )
        .route(
            "/teams/channel",
            get(|| async {
                Json(json!({"data": [{"id": "tm-1", "team_name": "coolteam", "team_display_name": "Cool Team"}]}))
            }),
        )
        .route(
            "/chat/chatters",
            get(|| async {
                Json(json!({"data": [{"user_id": "10", "user_login": "chatter1", "user_name": "Chatter1"}]}))
            }),
        )
        .route(
            "/channels",
            get(|| async {
                Json(json!({"data": [{"broadcaster_id": "111", "title": "Test", "game_name": "Coding", "tags": ["Go", "Live"]}]}))
            })
            .patch(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                st.lock()
                    .patch_payloads
                    .push(String::from_utf8_lossy(&body).to_string());
                StatusCode::NO_CONTENT
            }),
        )
        .route(
            "/moderation/blocked_terms",
            post(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                st.lock().last_blocked_term = String::from_utf8_lossy(&body).to_string();
                Json(json!({"data": [{"id": "bt-1"}]}))
            }),
        )
        .route(
            "/chat/settings",
            patch(|State(st): State<Arc<Mutex<St>>>, body: Bytes| async move {
                st.lock()
                    .patch_payloads
                    .push(String::from_utf8_lossy(&body).to_string());
                Json(json!({"data": []}))
            }),
        )
        .with_state(st.clone());

    let base = spawn_axum(app).await;
    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid-b", store.clone());
    oauth.set_helix_base_url(&base);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-b".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();
    store.set(SECRET_TWITCH_USER_ID, "111").unwrap();
    store.set(SECRET_TWITCH_USER_LOGIN, "streamerchan").unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_channel_and_broadcaster_for_test("streamerchan", "111");
    conn.set_event_sub_endpoints("", &base, "", None);

    let (vc, live) = conn.get_stream_viewer_count().await.unwrap();
    assert!(live);
    assert_eq!(vc, 421);

    let fc = conn.get_follower_count().await.unwrap();
    assert_eq!(fc, 9876);

    let teams = conn.get_channel_teams("targetuser").await.unwrap();
    assert_eq!(teams.len(), 1);
    assert_eq!(teams[0].team_display_name, "Cool Team");

    let chatters = conn.get_chatters(10).await.unwrap();
    assert_eq!(chatters.len(), 1);
    assert_eq!(chatters[0].login, "chatter1");

    conn.add_blocked_term("badword").await.unwrap();
    conn.add_channel_tag("TTS").await.unwrap();
    conn.remove_channel_tag("Live").await.unwrap();
    conn.update_chat_settings_as("sub_on", 0, "").await.unwrap();
    conn.update_chat_settings_as("sub_off", 0, "")
        .await
        .unwrap();

    let s = st.lock();
    assert!(s.last_blocked_term.contains("\"badword\""));
    assert_eq!(s.patch_payloads.len(), 4);
    assert!(s.patch_payloads[0].contains("\"TTS\""));
    assert!(!s.patch_payloads[1].contains("\"Live\""));
    assert!(s.patch_payloads[2].contains("\"subscriber_mode\":true"));
    assert!(s.patch_payloads[3].contains("\"subscriber_mode\":false"));
}
