use std::collections::HashMap;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use chrono::Utc;
use futures_util::{SinkExt, StreamExt};
use parking_lot::Mutex;
use serde_json::{json, Value};
use tc_chat::{EmoteSpan, Event, EventKind, ModerationAction, ModerationEvent};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::http::HeaderValue;
use tokio_tungstenite::tungstenite::Message;
use tokio_tungstenite::{connect_async, MaybeTlsStream, WebSocketStream};

use crate::ws_bridge::*;
use crate::ws_server::*;

type TestWs = WebSocketStream<MaybeTlsStream<TcpStream>>;

#[derive(Default)]
struct MockState {
    actions: Vec<WSActionInfo>,
    called_id: String,
    called_nm: String,
    args: HashMap<String, String>,
    globals: HashMap<String, WSGlobalVar>,
    temp_globals: HashMap<String, WSGlobalVar>,
    user_globals: Vec<WSUserGlobalVar>,
    broadcaster: WSBroadcasterInfo,
    commands: Vec<WSCommandInfo>,
    code_triggers: Vec<WSCodeTriggerInfo>,
    fired_trig: String,
    fired_trig_arg: HashMap<String, String>,
}

#[derive(Default)]
struct MockWSBackend {
    state: Mutex<MockState>,
}

impl MockWSBackend {
    fn new(init: impl FnOnce(&mut MockState)) -> Arc<Self> {
        let mut st = MockState::default();
        init(&mut st);
        Arc::new(Self {
            state: Mutex::new(st),
        })
    }
}

impl WSBackend for MockWSBackend {
    fn app_version(&self) -> String {
        "0.4.3-test".to_string()
    }
    fn instance_id(&self) -> String {
        "tc-test-instance".to_string()
    }
    fn list_actions(&self) -> Vec<WSActionInfo> {
        self.state.lock().actions.clone()
    }
    fn do_action(
        &self,
        action_id: &str,
        action_name: &str,
        args: HashMap<String, String>,
    ) -> Result<(), String> {
        let mut st = self.state.lock();
        st.called_id = action_id.to_string();
        st.called_nm = action_name.to_string();
        st.args = args;
        Ok(())
    }
    fn as_state_backend(&self) -> Option<&dyn WSStateBackend> {
        Some(self)
    }
}

impl WSStateBackend for MockWSBackend {
    fn list_globals(&self, persisted: bool) -> Vec<WSGlobalVar> {
        let st = self.state.lock();
        let src = if persisted {
            &st.globals
        } else {
            &st.temp_globals
        };
        src.values().cloned().collect()
    }
    fn get_global(&self, name: &str, persisted: bool) -> Option<WSGlobalVar> {
        let st = self.state.lock();
        let src = if persisted {
            &st.globals
        } else {
            &st.temp_globals
        };
        src.get(name).cloned()
    }
    fn list_user_globals(&self, platform: &str, variable: &str) -> Vec<WSUserGlobalVar> {
        let st = self.state.lock();
        st.user_globals
            .iter()
            .filter(|u| {
                (platform.is_empty() || u.platform.eq_ignore_ascii_case(platform))
                    && (variable.is_empty() || u.name == variable)
            })
            .cloned()
            .collect()
    }
    fn get_broadcaster(&self) -> WSBroadcasterInfo {
        self.state.lock().broadcaster.clone()
    }
    fn list_commands(&self) -> Vec<WSCommandInfo> {
        self.state.lock().commands.clone()
    }
    fn list_code_triggers(&self) -> Vec<WSCodeTriggerInfo> {
        self.state.lock().code_triggers.clone()
    }
    fn execute_code_trigger(
        &self,
        trigger_name: &str,
        args: HashMap<String, String>,
    ) -> Result<(), String> {
        let mut st = self.state.lock();
        st.fired_trig = trigger_name.to_string();
        st.fired_trig_arg = args;
        Ok(())
    }
}

async fn spawn_shared_server(srv: &WSServer) -> (SocketAddr, tokio::task::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("local_addr");
    let app = srv.router();
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (addr, handle)
}

async fn dial_ws(url: &str, origin: &str) -> TestWs {
    let mut req = url.into_client_request().expect("client request");
    req.headers_mut().insert(
        "Origin",
        HeaderValue::from_str(origin).expect("origin header"),
    );
    let (ws, _) = connect_async(req).await.expect("ws connect");
    ws
}

async fn recv_json(ws: &mut TestWs) -> Value {
    let msg = tokio::time::timeout(Duration::from_secs(3), ws.next())
        .await
        .expect("recv timeout")
        .expect("stream open")
        .expect("ws frame");
    let text = msg.into_text().expect("text frame");
    serde_json::from_str(&text).expect("valid json")
}

async fn send_json(ws: &mut TestWs, payload: Value) {
    ws.send(Message::Text(payload.to_string().into()))
        .await
        .expect("send json");
}

async fn http_get_raw(addr: SocketAddr, origin: Option<&str>) -> (u16, String) {
    let mut stream = TcpStream::connect(addr).await.expect("tcp connect");
    let mut req = format!("GET / HTTP/1.1\r\nHost: {addr}\r\nConnection: close\r\n");
    if let Some(o) = origin {
        req.push_str(&format!("Origin: {o}\r\n"));
    }
    req.push_str("\r\n");
    stream.write_all(req.as_bytes()).await.expect("write req");
    let mut buf = String::new();
    stream.read_to_string(&mut buf).await.expect("read resp");
    let status_line = buf.lines().next().unwrap_or("");
    let code = status_line
        .split_whitespace()
        .nth(1)
        .and_then(|s| s.parse::<u16>().ok())
        .unwrap_or(0);
    (code, buf)
}

#[tokio::test]
async fn ws_server_protocol_and_subscriptions() {
    let backend = MockWSBackend::new(|st| {
        st.actions.push(WSActionInfo {
            id: "act-1".to_string(),
            name: "Greet Chatter".to_string(),
            enabled: true,
            group: "Chat".to_string(),
            subaction_count: 2,
            trigger_count: 1,
        });
    });
    let srv = WSServer::new(backend.clone());
    srv.set_enabled(true);
    let (addr, _handle) = spawn_shared_server(&srv).await;
    let ws_url = format!("ws://{addr}/");

    let mut conn = dial_ws(&ws_url, "http://127.0.0.1").await;
    let hello = recv_json(&mut conn).await;
    assert_eq!(hello["request"], "Hello");
    assert_eq!(hello["info"]["name"], "TownCrier");
    assert_eq!(hello["info"]["version"], "0.4.3-test");

    // GetEvents
    send_json(&mut conn, json!({"request": "GetEvents", "id": "e1"})).await;
    let ev_resp = recv_json(&mut conn).await;
    assert_eq!(ev_resp["status"], "ok");
    assert!(!ev_resp["events"].is_null());

    // GetActions
    send_json(&mut conn, json!({"request": "GetActions", "id": "a1"})).await;
    let act_resp = recv_json(&mut conn).await;
    assert_eq!(act_resp["status"], "ok");
    assert_eq!(act_resp["count"], 1);

    // DoAction by name + args
    send_json(
        &mut conn,
        json!({
            "request": "DoAction",
            "id": "d1",
            "action": {"name": "Greet Chatter"},
            "args": {"user": "alice", "amount": 50}
        }),
    )
    .await;
    let do_resp = recv_json(&mut conn).await;
    assert_eq!(do_resp["status"], "ok");
    {
        let st = backend.state.lock();
        assert_eq!(st.called_nm, "Greet Chatter");
        assert_eq!(st.args.get("user").map(String::as_str), Some("alice"));
        assert_eq!(st.args.get("amount").map(String::as_str), Some("50"));
    }

    // Subscribe to Twitch.ChatMessage and General.Custom
    send_json(
        &mut conn,
        json!({
            "request": "Subscribe",
            "id": "s1",
            "events": {"Twitch": ["ChatMessage"], "General": ["Custom"]}
        }),
    )
    .await;
    let sub_resp = recv_json(&mut conn).await;
    assert_eq!(sub_resp["status"], "ok");

    // Follow event should NOT be delivered; ChatMessage SHOULD be delivered.
    srv.broadcast_chat_event(&Event {
        platform: "twitch".to_string(),
        kind: EventKind::Follow,
        user_name: "bob".to_string(),
        display_name: "Bob".to_string(),
        ..Default::default()
    });
    srv.broadcast_chat_event(&Event {
        id: "m1".to_string(),
        platform: "twitch".to_string(),
        channel: "mrpoundsign".to_string(),
        kind: EventKind::Message,
        user_id: "u-42".to_string(),
        user_name: "alice".to_string(),
        display_name: "Alice".to_string(),
        roles: vec!["subscriber".to_string()],
        text: "hello chat".to_string(),
        ..Default::default()
    });
    let chat_push = recv_json(&mut conn).await;
    assert_eq!(chat_push["event"]["source"], "Twitch");
    assert_eq!(chat_push["event"]["type"], "ChatMessage");
    assert_eq!(chat_push["data"]["message"]["message"], "hello chat");

    // BroadcastCustomEvent -> General.Custom
    srv.broadcast_custom_event("shoutout_banner", r#"{"target":"bob"}"#);
    let cust_push = recv_json(&mut conn).await;
    assert_eq!(cust_push["event"]["source"], "General");
    assert_eq!(cust_push["event"]["type"], "Custom");
    assert_eq!(cust_push["data"]["eventName"], "shoutout_banner");
    assert_eq!(cust_push["data"]["target"], "bob");

    // UnSubscribe from General.Custom
    send_json(
        &mut conn,
        json!({
            "request": "UnSubscribe",
            "id": "u1",
            "events": {"General": ["Custom"]}
        }),
    )
    .await;
    let unsub_resp = recv_json(&mut conn).await;
    assert_eq!(unsub_resp["status"], "ok");

    // Disabled server returns 403
    srv.set_enabled(false);
    let (code, _) = http_get_raw(addr, None).await;
    assert_eq!(code, 403);

    srv.close().await;
}

#[tokio::test]
async fn ws_server_authentication_and_dedicated_listener() {
    let backend = MockWSBackend::new(|st| {
        st.actions.push(WSActionInfo {
            id: "act-99".to_string(),
            name: "Secret Action".to_string(),
            enabled: true,
            group: "Core".to_string(),
            ..Default::default()
        });
    });
    let srv = WSServer::new(backend.clone());
    srv.set_enabled(true);
    srv.set_password("super-secret-pw");
    srv.start_dedicated("127.0.0.1", 0)
        .await
        .expect("start_dedicated");

    assert!(srv.is_dedicated_running());
    let addr = srv.dedicated_addr();
    assert!(addr.starts_with("ws://127.0.0.1:"));

    // 1. Unauthenticated request fails, bad password fails.
    let mut bad_conn = dial_ws(&addr, "http://127.0.0.1").await;
    let hello = recv_json(&mut bad_conn).await;
    assert_eq!(hello["request"], "Hello");
    assert!(!hello["authentication"]["salt"]
        .as_str()
        .unwrap_or("")
        .is_empty());
    assert!(!hello["authentication"]["challenge"]
        .as_str()
        .unwrap_or("")
        .is_empty());

    send_json(&mut bad_conn, json!({"request": "GetActions", "id": "x1"})).await;
    let unauth_resp = recv_json(&mut bad_conn).await;
    assert_eq!(unauth_resp["status"], "error");

    send_json(
        &mut bad_conn,
        json!({"request": "Authenticate", "id": "auth-bad", "authentication": "wrong-hash"}),
    )
    .await;
    let bad_auth_resp = recv_json(&mut bad_conn).await;
    assert_eq!(bad_auth_resp["status"], "error");

    // 2. Connect WSBridge with valid password and test DoAction + event forwarding.
    let (ev_tx, mut ev_rx) = tokio::sync::mpsc::channel(4);
    let bridge = WSBridge::new(
        Some(Arc::new(move |ev: BridgeEvent| {
            let _ = ev_tx.try_send(ev);
        })),
        None,
    );

    bridge
        .connect(
            "127.0.0.1",
            srv.dedicated_port(),
            "/",
            "super-secret-pw",
            false,
            true,
        )
        .await
        .expect("bridge connect");
    assert!(bridge.is_connected());

    let cached = bridge.cached_actions();
    assert_eq!(cached.len(), 1);
    assert_eq!(cached[0].id, "act-99");

    let mut args = HashMap::new();
    args.insert("foo".to_string(), "bar".to_string());
    bridge
        .do_action("Secret Action", Some(&args))
        .await
        .expect("bridge do_action");
    {
        let st = backend.state.lock();
        assert_eq!(st.called_id, "act-99");
        assert_eq!(st.args.get("foo").map(String::as_str), Some("bar"));
    }

    srv.broadcast_custom_event("bridge_ping", r#"{"ok":true}"#);
    let got_ev = tokio::time::timeout(Duration::from_secs(3), ev_rx.recv())
        .await
        .expect("timeout waiting for bridge event")
        .expect("bridge event");
    assert_eq!(got_ev.source, "General");
    assert_eq!(got_ev.event_type, "Custom");
    assert_eq!(got_ev.data.get("eventName"), Some(&json!("bridge_ping")));

    bridge.close().await;
    srv.close().await;
}

#[tokio::test]
async fn ws_server_dedicated_only_mode() {
    let backend = MockWSBackend::new(|st| {
        st.actions.push(WSActionInfo {
            id: "act-ded".to_string(),
            name: "Dedicated Only Action".to_string(),
            enabled: true,
            group: "Core".to_string(),
            ..Default::default()
        });
    });
    let srv = WSServer::new(backend);
    srv.set_shared_enabled(false);
    srv.start_dedicated("127.0.0.1", 0)
        .await
        .expect("start_dedicated");

    assert!(!srv.is_shared_enabled());
    assert!(srv.is_dedicated_running());
    assert!(srv.is_active());

    let (shared_addr, _handle) = spawn_shared_server(&srv).await;
    let (code, _) = http_get_raw(shared_addr, None).await;
    assert_eq!(code, 403);

    let mut conn = dial_ws(&srv.dedicated_addr(), "http://127.0.0.1").await;
    let hello = recv_json(&mut conn).await;
    assert_eq!(hello["request"], "Hello");

    send_json(
        &mut conn,
        json!({
            "request": "Subscribe",
            "id": "sub-ded",
            "events": {"Twitch": ["ChatMessage"], "General": ["Custom"]}
        }),
    )
    .await;
    let sub_resp = recv_json(&mut conn).await;
    assert_eq!(sub_resp["status"], "ok");

    srv.broadcast_chat_event(&Event {
        id: "m-ded".to_string(),
        platform: "twitch".to_string(),
        channel: "mrpoundsign".to_string(),
        kind: EventKind::Message,
        user_id: "u-1".to_string(),
        user_name: "bob".to_string(),
        display_name: "Bob".to_string(),
        text: "dedicated only!".to_string(),
        ..Default::default()
    });
    let push = recv_json(&mut conn).await;
    assert_eq!(push["event"]["source"], "Twitch");
    assert_eq!(push["event"]["type"], "ChatMessage");

    srv.broadcast_custom_event("ded_custom", r#"{"ok":true}"#);
    let c_push = recv_json(&mut conn).await;
    assert_eq!(c_push["event"]["source"], "General");
    assert_eq!(c_push["event"]["type"], "Custom");

    srv.close().await;
}

#[tokio::test]
async fn ws_server_phase3_requests_and_rich_events() {
    let now = Utc::now();
    let backend = MockWSBackend::new(|st| {
        st.actions.push(WSActionInfo {
            id: "act-1".to_string(),
            name: "Phase3 Action".to_string(),
            enabled: true,
            group: "Core".to_string(),
            ..Default::default()
        });
        st.globals.insert(
            "counter".to_string(),
            WSGlobalVar {
                name: "counter".to_string(),
                value: json!(7),
                last_write: Some(now),
            },
        );
        st.temp_globals.insert(
            "tempKey".to_string(),
            WSGlobalVar {
                name: "tempKey".to_string(),
                value: json!("abc"),
                last_write: Some(now),
            },
        );
        st.user_globals.push(WSUserGlobalVar {
            platform: "twitch".to_string(),
            user_id: "u1".to_string(),
            user_login: "alice".to_string(),
            user_name: "Alice".to_string(),
            name: "pts".to_string(),
            value: json!(50),
            last_write: Some(now),
        });
        st.user_globals.push(WSUserGlobalVar {
            platform: "youtube".to_string(),
            user_id: "y1".to_string(),
            user_login: "bob".to_string(),
            user_name: "Bob".to_string(),
            name: "pts".to_string(),
            value: json!(12),
            last_write: Some(now),
        });
        st.broadcaster.platforms.insert(
            "twitch".to_string(),
            WSBroadcasterPlatform {
                user_id: "100".to_string(),
                user_login: "hostlogin".to_string(),
                user_name: "HostDisplay".to_string(),
                bot_user_id: "101".to_string(),
                bot_user_login: "botlogin".to_string(),
                bot_user_name: "BotDisplay".to_string(),
                connected: true,
            },
        );
        st.broadcaster.connected = vec!["twitch".to_string()];
        st.broadcaster.disconnected = vec!["youtube".to_string(), "kick".to_string()];
        st.commands.push(WSCommandInfo {
            id: "cmd-1".to_string(),
            name: "Ping".to_string(),
            enabled: true,
            commands: vec!["!ping".to_string()],
            sources: 1,
            ..Default::default()
        });
        st.code_triggers.push(WSCodeTriggerInfo {
            name: "Boss Spawn".to_string(),
            event_name: "boss_spawn".to_string(),
            category: "Game".to_string(),
        });
    });

    let srv = WSServer::new(backend.clone());
    srv.set_shared_enabled(true);
    let (addr, _handle) = spawn_shared_server(&srv).await;
    let mut conn = dial_ws(&format!("ws://{addr}/"), "http://127.0.0.1").await;
    let hello = recv_json(&mut conn).await;
    assert_eq!(hello["info"]["mode"], "normal");

    // GetGlobals & GetGlobal
    send_json(
        &mut conn,
        json!({"request": "GetGlobals", "id": "g1", "persisted": true}),
    )
    .await;
    let g_resp = recv_json(&mut conn).await;
    assert_eq!(g_resp["status"], "ok");
    assert_eq!(g_resp["variables"]["counter"]["value"], 7);

    send_json(
        &mut conn,
        json!({"request": "GetGlobal", "id": "g2", "variable": "tempKey", "persisted": false}),
    )
    .await;
    let one_resp = recv_json(&mut conn).await;
    assert_eq!(one_resp["status"], "ok");
    assert_eq!(one_resp["value"], "abc");

    send_json(
        &mut conn,
        json!({"request": "GetGlobal", "id": "g3", "variable": "missing"}),
    )
    .await;
    let miss_resp = recv_json(&mut conn).await;
    assert_eq!(miss_resp["status"], "error");

    // TwitchGetUserGlobals
    send_json(
        &mut conn,
        json!({"request": "TwitchGetUserGlobals", "id": "ug1", "variable": "pts"}),
    )
    .await;
    let ug_resp = recv_json(&mut conn).await;
    assert_eq!(ug_resp["status"], "ok");
    assert_eq!(ug_resp["count"], 1);

    // GetBroadcaster
    send_json(&mut conn, json!({"request": "GetBroadcaster", "id": "b1"})).await;
    let b_resp = recv_json(&mut conn).await;
    assert_eq!(b_resp["status"], "ok");
    assert_eq!(
        b_resp["platforms"]["twitch"]["broadcastUser"],
        "HostDisplay"
    );
    assert_eq!(b_resp["platforms"]["twitch"]["botUserName"], "botlogin");

    // GetCommands, GetCodeTriggers, ExecuteCodeTrigger
    send_json(&mut conn, json!({"request": "GetCommands", "id": "c1"})).await;
    let c_resp = recv_json(&mut conn).await;
    assert_eq!(c_resp["count"], 1);

    send_json(&mut conn, json!({"request": "GetCodeTriggers", "id": "t1"})).await;
    let t_resp = recv_json(&mut conn).await;
    assert_eq!(t_resp["count"], 1);

    send_json(
        &mut conn,
        json!({
            "request": "ExecuteCodeTrigger",
            "id": "et1",
            "triggerName": "boss_spawn",
            "args": {"boss": "Dragon"}
        }),
    )
    .await;
    let et_resp = recv_json(&mut conn).await;
    assert_eq!(et_resp["status"], "ok");
    {
        let st = backend.state.lock();
        assert_eq!(st.fired_trig, "boss_spawn");
        assert_eq!(
            st.fired_trig_arg.get("boss").map(String::as_str),
            Some("Dragon")
        );
    }

    // Subscribe wildcard
    send_json(
        &mut conn,
        json!({
            "request": "Subscribe",
            "id": "sub-all",
            "events": {
                "Twitch": ["*"],
                "Command": ["Triggered"],
                "Misc": ["GlobalVariableUpdated"],
                "Obs": ["*"],
                "Raw": ["*"]
            }
        }),
    )
    .await;
    let _ = recv_json(&mut conn).await;

    srv.broadcast_chat_event(&Event {
        id: "m-rich".to_string(),
        platform: "twitch".to_string(),
        channel: "hostlogin".to_string(),
        kind: EventKind::Message,
        user_id: "u1".to_string(),
        user_name: "alice".to_string(),
        display_name: "Alice".to_string(),
        roles: vec!["moderator".to_string(), "subscriber".to_string()],
        is_reply: true,
        reply_to_user: "bob".to_string(),
        text: "/me waves!".to_string(),
        emote_spans: vec![EmoteSpan {
            id: "e1".to_string(),
            name: "Wave".to_string(),
            start: 4,
            end: 8,
            ..Default::default()
        }],
        ..Default::default()
    });
    let msg_ev = recv_json(&mut conn).await;
    assert_eq!(msg_ev["data"]["message"]["isAction"], true);
    assert_eq!(msg_ev["data"]["message"]["isReply"], true);
    assert_eq!(msg_ev["data"]["message"]["isModerator"], true);
    assert_eq!(msg_ev["data"]["message"]["replyToUser"], "bob");

    // GetActiveViewers
    send_json(
        &mut conn,
        json!({"request": "GetActiveViewers", "id": "av1"}),
    )
    .await;
    let av_resp = recv_json(&mut conn).await;
    assert_eq!(av_resp["status"], "ok");
    assert_eq!(av_resp["count"], 1);

    srv.broadcast_chat_event(&Event {
        platform: "twitch".to_string(),
        kind: EventKind::Announcement,
        user_id: "u1".to_string(),
        user_name: "alice".to_string(),
        text: "Big news!".to_string(),
        ..Default::default()
    });
    let ann_ev = recv_json(&mut conn).await;
    assert_eq!(ann_ev["event"]["type"], "Announcement");

    srv.broadcast_command_triggered(
        "cmd-1", "Ping", "!ping", "twitch", "u1", "alice", "Alice", "now",
    );
    let cmd_ev = recv_json(&mut conn).await;
    assert_eq!(cmd_ev["event"]["source"], "Command");
    assert_eq!(cmd_ev["event"]["type"], "Triggered");

    srv.broadcast_global_variable_updated("counter", json!(7), json!(8), true);
    let gv_ev = recv_json(&mut conn).await;
    assert_eq!(gv_ev["event"]["source"], "Misc");
    assert_eq!(gv_ev["event"]["type"], "GlobalVariableUpdated");
    assert_eq!(gv_ev["data"]["newValue"], 8);

    let mut obs_data = serde_json::Map::new();
    obs_data.insert("sceneName".to_string(), json!("Gaming"));
    srv.broadcast_obs_event("CurrentProgramSceneChanged", Some(&obs_data));
    let obs_ev = recv_json(&mut conn).await;
    assert_eq!(obs_ev["event"]["source"], "Obs");
    assert_eq!(obs_ev["event"]["type"], "SceneChanged");
    assert_eq!(obs_ev["data"]["scene"], "Gaming");

    srv.broadcast_obs_connection_state(true, "127.0.0.1:4455");
    let obs_conn_ev = recv_json(&mut conn).await;
    assert_eq!(obs_conn_ev["event"]["type"], "Connected");

    srv.broadcast_action_lifecycle("act-1", "Phase3 Action", false);
    let act_ev = recv_json(&mut conn).await;
    assert_eq!(act_ev["event"]["source"], "Raw");
    assert_eq!(act_ev["event"]["type"], "Action");

    srv.broadcast_moderation_event(&ModerationEvent {
        platform: "twitch".to_string(),
        channel: String::new(),
        action: ModerationAction::DeleteMessage,
        target_message_id: "m-rich".to_string(),
        target_user_id: String::new(),
        timestamp: now,
    });
    let mod_ev = recv_json(&mut conn).await;
    assert_eq!(mod_ev["event"]["type"], "ChatMessageDeleted");

    srv.close().await;
}

#[tokio::test]
async fn ws_bridge_phase3_helpers() {
    let backend = MockWSBackend::new(|st| {
        st.actions.push(WSActionInfo {
            id: "a1".to_string(),
            name: "Act".to_string(),
            enabled: true,
            ..Default::default()
        });
        st.globals.insert(
            "wins".to_string(),
            WSGlobalVar {
                name: "wins".to_string(),
                value: json!(3),
                last_write: None,
            },
        );
        st.broadcaster.platforms.insert(
            "twitch".to_string(),
            WSBroadcasterPlatform {
                user_id: "1".to_string(),
                user_login: "streamer".to_string(),
                user_name: "Streamer".to_string(),
                connected: true,
                ..Default::default()
            },
        );
        st.broadcaster.connected = vec!["twitch".to_string()];
        st.commands.push(WSCommandInfo {
            id: "c1".to_string(),
            name: "Hello".to_string(),
            enabled: true,
            commands: vec!["!hi".to_string()],
            ..Default::default()
        });
    });
    let srv = WSServer::new(backend.clone());
    srv.start_dedicated("127.0.0.1", 0)
        .await
        .expect("start_dedicated");

    let bridge = WSBridge::new(None, None);
    bridge
        .connect("127.0.0.1", srv.dedicated_port(), "/", "", false, false)
        .await
        .expect("bridge connect");

    let globals = bridge.get_globals(true).await.expect("get_globals");
    assert!(globals.contains_key("wins"));

    let val = bridge.get_global("wins", true).await.expect("get_global");
    assert_eq!(val, Some(json!(3)));

    let miss = bridge
        .get_global("nope", true)
        .await
        .expect("get_global miss");
    assert_eq!(miss, None);

    let plats = bridge.get_broadcaster().await.expect("get_broadcaster");
    assert!(plats.contains_key("twitch"));

    let cmds = bridge.get_commands().await.expect("get_commands");
    assert_eq!(cmds.len(), 1);

    let mut args = HashMap::new();
    args.insert("x".to_string(), "1".to_string());
    bridge
        .execute_code_trigger("remote_trig", Some(&args))
        .await
        .expect("execute_code_trigger");
    {
        let st = backend.state.lock();
        assert_eq!(st.fired_trig, "remote_trig");
        assert_eq!(st.fired_trig_arg.get("x").map(String::as_str), Some("1"));
    }

    bridge.close().await;
    srv.close().await;
}

#[test]
fn ws_server_chatrd_payloads_and_debug_toggle() {
    let srv = WSServer::new(MockWSBackend::new(|_| {}));
    assert!(!srv.is_debug());
    srv.set_debug(true);
    assert!(srv.is_debug());

    // 1. Twitch.ChatMessage
    let (src, ev_type, data) = map_chat_event_to_sb(&Event {
        id: "tw-msg-1".to_string(),
        platform: "twitch".to_string(),
        channel: "mrpoundsign".to_string(),
        kind: EventKind::Message,
        user_id: "100".to_string(),
        user_name: "octothorpebot".to_string(),
        display_name: "OctothorpeBot".to_string(),
        user_color: "#38BDF8".to_string(),
        roles: vec!["moderator".to_string(), "subscriber".to_string()],
        text: "hello Kappa world".to_string(),
        emote_spans: vec![EmoteSpan {
            id: "25".to_string(),
            name: "Kappa".to_string(),
            start: 6,
            end: 11,
            ..Default::default()
        }],
        ..Default::default()
    })
    .expect("twitch chat message");
    assert_eq!(src, "Twitch");
    assert_eq!(ev_type, "ChatMessage");
    assert_eq!(data["messageId"], "tw-msg-1");
    assert!(data.contains_key("meta"));
    assert_eq!(data["user"]["name"], "OctothorpeBot");
    assert_eq!(data["user"]["role"], 3);
    let badges = data["user"]["badges"].as_array().expect("badges");
    assert_eq!(badges.len(), 1);
    assert_eq!(badges[0]["name"], "moderator");
    let parts = data["parts"].as_array().expect("parts");
    assert_eq!(parts.len(), 3);
    assert_eq!(parts[1]["type"], "emote");
    assert_eq!(parts[1]["text"], "Kappa");
    assert!(parts[1]["imageUrl"]
        .as_str()
        .unwrap_or("")
        .contains("emoticons/v2/25/"));

    // 2. Kick.ChatMessage
    let (src, ev_type, data) = map_chat_event_to_sb(&Event {
        id: "kick-msg-1".to_string(),
        platform: "kick".to_string(),
        channel: "mrpoundsign".to_string(),
        kind: EventKind::Message,
        user_id: "200".to_string(),
        user_name: "mrpoundsign".to_string(),
        display_name: "MrPoundSign".to_string(),
        avatar_url: "https://example.com/avatar.png".to_string(),
        roles: vec!["broadcaster".to_string(), "subscriber".to_string()],
        text: "hi kick".to_string(),
        ..Default::default()
    })
    .expect("kick chat message");
    assert_eq!(src, "Kick");
    assert_eq!(ev_type, "ChatMessage");
    assert_eq!(data["messageId"], "kick-msg-1");
    assert_eq!(data["user"]["role"], 4);
    assert_eq!(
        data["user"]["profilePicture"],
        "https://example.com/avatar.png"
    );
    let k_badges = data["user"]["badges"].as_array().expect("kick badges");
    assert_eq!(k_badges.len(), 2);
    assert_eq!(k_badges[0]["id"], "broadcaster");
    assert!(data.contains_key("sender"));

    // 3. YouTube.Message
    let (src, ev_type, data) = map_chat_event_to_sb(&Event {
        id: "yt-msg-1".to_string(),
        platform: "youtube".to_string(),
        channel: "UC123".to_string(),
        stream_id: "vid-9".to_string(),
        stream_orientation: "vertical".to_string(),
        kind: EventKind::Message,
        user_id: "UCuser".to_string(),
        user_name: "ytviewer".to_string(),
        display_name: "YTViewer".to_string(),
        roles: vec!["subscriber".to_string()],
        text: "!hello :wave:".to_string(),
        ..Default::default()
    })
    .expect("youtube message");
    assert_eq!(src, "YouTube");
    assert_eq!(ev_type, "Message");
    assert_eq!(data["eventId"], "yt-msg-1");
    assert_eq!(data["message"].as_str(), Some("!hello :wave:"));
    assert_eq!(data["broadcast"]["id"], "vid-9");
    assert_eq!(data["broadcast"]["channelId"], "UC123");
    assert_eq!(data["broadcast"]["tags"], json!(["vertical"]));
    assert_eq!(data["user"]["isSponsor"], true);
    assert!(data["user"]["url"]
        .as_str()
        .unwrap_or("")
        .contains("UCuser"));
}

#[tokio::test]
async fn ws_server_origin_hardening() {
    let srv = WSServer::new(MockWSBackend::new(|_| {}));
    srv.set_shared_enabled(true);
    let (addr, _handle) = spawn_shared_server(&srv).await;
    let ws_url = format!("ws://{addr}/");

    // 1. Non-local Origin HTTP request without password -> 403 and no ACAO header.
    let (code, resp) = http_get_raw(addr, Some("https://evil.example.com")).await;
    assert_eq!(code, 403);
    assert!(!resp
        .to_ascii_lowercase()
        .contains("access-control-allow-origin:"));

    // 2. Non-local Origin WS handshake without password must fail.
    let mut evil_req = ws_url.as_str().into_client_request().expect("req");
    evil_req.headers_mut().insert(
        "Origin",
        HeaderValue::from_static("https://evil.example.com"),
    );
    assert!(
        connect_async(evil_req).await.is_err(),
        "expected cross-origin /sb-ws handshake without password to fail"
    );

    // 3. Loopback Origin WS handshake without password succeeds.
    let conn_local = dial_ws(&ws_url, "http://127.0.0.1:8080").await;
    drop(conn_local);

    // 4. With password set, cross-origin handshake is allowed.
    srv.set_password("sb-secret");
    let conn_pass = dial_ws(&ws_url, "https://remote.example.com").await;
    drop(conn_pass);

    srv.close().await;
}

#[test]
fn sha256_matches_nist_vectors() {
    // Empty string
    assert_eq!(
        hex_encode(&sha256_digest(b"")),
        "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
    );
    // "abc"
    assert_eq!(
        hex_encode(&sha256_digest(b"abc")),
        "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
    );
    // 56-byte boundary vector
    assert_eq!(
        hex_encode(&sha256_digest(
            b"abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"
        )),
        "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1"
    );
}

fn hex_encode(bytes: &[u8]) -> String {
    let mut s = String::with_capacity(bytes.len() * 2);
    for b in bytes {
        s.push_str(&format!("{b:02x}"));
    }
    s
}
