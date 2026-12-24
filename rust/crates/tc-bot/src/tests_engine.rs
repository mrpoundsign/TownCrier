use std::collections::{BTreeMap, HashMap};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::routing::get;
use axum::Router;
use chrono::{TimeZone, Utc};
use parking_lot::{Mutex, RwLock};
use serde_json::{json, Map, Value};
use tc_chat::{Event, EventKind};
use tc_config::{
    default_config, format_bot_list, BotActionDef, BotCommandDef, BotQueueDef, BotSubActionDef,
    BotTimerDef, BotTriggerDef, BotVariableDef, BotVoiceCommandDef,
};
use tc_proto::plugin::v1::{action_value::Kind, ActionArgs, ActionValue};
use tokio::net::TcpListener;
use tokio::sync::Notify;

use crate::engine::{ChannelInfo, Engine, HostBridge, PlatformActionRequest, PlatformActionResult};
use crate::error::BotError;
use crate::store::{stream_identity_matches, Store};
use crate::subactions::{eval_condition, MAX_FOR_EACH_ITERATIONS, MAX_REPEAT_ITERATIONS};
use crate::tests_obs_mock::MockObsServer;
use crate::trace::StepStatus;
use crate::triggers::build_event_args;

async fn wait_until<F: Fn() -> bool>(cond: F) {
    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    loop {
        if cond() {
            return;
        }
        assert!(tokio::time::Instant::now() < deadline, "timed out waiting");
        tokio::time::sleep(Duration::from_millis(15)).await;
    }
}

#[tokio::test]
async fn engine_commands_queues_flow_and_sub_actions() {
    let st = Store::open(":memory:").unwrap();
    st.add_user_to_group("VIPPlus", "twitch", "u1", "Alice")
        .unwrap();

    let app = Router::new().route("/", get(|| async { "api-ok" }));
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let http_url = format!("http://{}", listener.local_addr().unwrap());
    let http_srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let obs_scene = Arc::new(Mutex::new(String::new()));
    let os_cb = Arc::clone(&obs_scene);
    let obs_srv = MockObsServer::start(Arc::new(move |req_type, req_data| {
        if req_type == "SetCurrentProgramScene" {
            if let Some(s) = req_data.get("sceneName").and_then(Value::as_str) {
                *os_cb.lock() = s.to_string();
            }
        }
        Map::new()
    }))
    .await;

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-greet".into(),
        name: "VIP Greeting".into(),
        enabled: true,
        trigger: "!greet".into(),
        aliases: vec!["!hi".into()],
        consume_tts: true,
        global_cooldown_sec: 60,
        allowed_groups: vec!["VIPPlus".into()],
        action_id: "act-greet".into(),
        ..Default::default()
    }];
    cfg.bot.voice_commands = vec![BotVoiceCommandDef {
        id: "vc-scene".into(),
        name: "Switch to BRB".into(),
        enabled: true,
        phrase: "be right back".into(),
        action_id: "act-brb".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-greet".into(),
            name: "Greet Flow".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![
                BotSubActionDef {
                    id: "s1".into(),
                    kind: "inc_var".into(),
                    enabled: true,
                    scope: "global_persistent".into(),
                    key: "greets".into(),
                    delta: 1.0,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s2".into(),
                    kind: "http_request".into(),
                    enabled: true,
                    method: "GET".into(),
                    url: http_url,
                    save_var: "apiRes".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s3".into(),
                    kind: "if_else".into(),
                    enabled: true,
                    lhs: "%global.greets%".into(),
                    operator: "eq".into(),
                    rhs: "1".into(),
                    then_sub_actions: vec![
                        BotSubActionDef {
                            id: "s3a".into(),
                            kind: "plugin_action".into(),
                            enabled: true,
                            plugin_uuid: "p1".into(),
                            plugin_action_id: "enrich".into(),
                            params: BTreeMap::from([("who".into(), "%user%".into())]),
                            ..Default::default()
                        },
                        BotSubActionDef {
                            id: "s3b".into(),
                            kind: "send_chat".into(),
                            enabled: true,
                            text: "Hello %user% #%global.greets% (%global.apiRes% %plugOut%)!"
                                .into(),
                            ..Default::default()
                        },
                    ],
                    else_sub_actions: vec![BotSubActionDef {
                        id: "s3c".into(),
                        kind: "break".into(),
                        enabled: true,
                        ..Default::default()
                    }],
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-brb".into(),
            name: "BRB Scene".into(),
            enabled: true,
            queue_id: "default".into(),
            sub_actions: vec![BotSubActionDef {
                id: "o1".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "set_scene".into(),
                obs_scene: "BRB".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];

    let chat_sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let c_cb = Arc::clone(&chat_sent);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, text, _r, _a, _sa| {
                c_cb.lock().push(text);
                Box::pin(async { Ok(()) })
            })),
            run_plugin_action: Some(Arc::new(|_uuid, _aid, args| {
                let who = match args.args.get("who").and_then(|v| v.kind.as_ref()) {
                    Some(Kind::StringVal(s)) => s.clone(),
                    _ => String::new(),
                };
                let mut out = HashMap::new();
                out.insert(
                    "plugOut".into(),
                    ActionValue {
                        kind: Some(Kind::StringVal(format!("{who}-ok"))),
                    },
                );
                Box::pin(async move { Ok((true, Some(ActionArgs { args: out }))) })
            })),
            ..Default::default()
        },
    );
    eng.set_allow_private_http(true);
    eng.obs_client()
        .connect(&obs_srv.host(), obs_srv.port(), "")
        .await
        .unwrap();

    assert!(!eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u2".into(),
        user_name: "Bob".into(),
        text: "!hi".into(),
        ..Default::default()
    }));
    assert!(eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "Alice".into(),
        text: "!hi".into(),
        ..Default::default()
    }));
    wait_until(|| chat_sent.lock().len() == 1).await;
    assert_eq!(chat_sent.lock()[0], "Hello Alice #1 (api-ok Alice-ok)!");

    assert!(!eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "Alice".into(),
        text: "!greet".into(),
        ..Default::default()
    }));
    assert_eq!(chat_sent.lock().len(), 1);

    eng.on_voice_transcript("Hey folks I will be right back in a minute");
    wait_until(|| *obs_scene.lock() == "BRB").await;
    eng.close().await.unwrap();
    http_srv.abort();
}

#[tokio::test]
async fn timer_min_chat_lines_and_live_only() {
    let st = Store::open(":memory:").unwrap();
    let live = Arc::new(AtomicBool::new(false));
    let fired = Arc::new(Mutex::new(0usize));
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.timers = vec![BotTimerDef {
        id: "tm1".into(),
        name: "Discord Link".into(),
        enabled: true,
        interval_seconds: 1,
        live_only: true,
        min_chat_lines: 2,
        action_id: "act-tm".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![BotActionDef {
        id: "act-tm".into(),
        name: "Timer Chat".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "c1".into(),
            kind: "send_chat".into(),
            enabled: true,
            platform: "twitch".into(),
            text: "Join Discord!".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];
    let l_cb = Arc::clone(&live);
    let f_cb = Arc::clone(&fired);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            is_stream_live: Some(Arc::new(move || l_cb.load(Ordering::SeqCst))),
            send_chat: Some(Arc::new(move |_p, _c, _t, _r, _a, _sa| {
                *f_cb.lock() += 1;
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );

    let base = Utc::now();
    eng.evaluate_timers(base);
    eng.evaluate_timers(base + chrono::Duration::seconds(2));
    assert_eq!(*fired.lock(), 0);
    live.store(true, Ordering::SeqCst);
    eng.evaluate_timers(base + chrono::Duration::seconds(3));
    assert_eq!(*fired.lock(), 0);
    eng.on_event(&Event {
        kind: EventKind::Message,
        text: "line 1".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        kind: EventKind::Message,
        text: "line 2".into(),
        ..Default::default()
    });
    eng.evaluate_timers(base + chrono::Duration::seconds(4));
    wait_until(|| *fired.lock() == 1).await;
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_expanded_obs_sub_actions() {
    let st = Store::open(":memory:").unwrap();
    let calls = Arc::new(Mutex::new(Vec::<String>::new()));
    let last_text = Arc::new(Mutex::new(String::new()));
    let last_vis = Arc::new(Mutex::new(None::<bool>));
    let last_filt = Arc::new(Mutex::new(None::<bool>));
    let last_vol = Arc::new(Mutex::new(0.0f64));

    let c_cb = Arc::clone(&calls);
    let lt_cb = Arc::clone(&last_text);
    let lv_cb = Arc::clone(&last_vis);
    let lf_cb = Arc::clone(&last_filt);
    let lvol_cb = Arc::clone(&last_vol);

    let obs_srv = MockObsServer::start(Arc::new(move |req_type, req_data| {
        c_cb.lock().push(req_type.to_string());
        let mut resp = Map::new();
        match req_type {
            "GetVersion" => { resp.insert("obsVersion".into(), json!("30.2.3")); resp.insert("obsWebSocketVersion".into(), json!("5.4.2")); }
            "GetSceneList" => { resp.insert("currentProgramSceneName".into(), json!("Main")); resp.insert("scenes".into(), json!([{"sceneName": "Main"}])); }
            "GetSceneItemId" => { resp.insert("sceneItemId".into(), json!(12)); }
            "GetSourceFilter" => { resp.insert("filterEnabled".into(), json!(false)); }
            "SetSourceFilterEnabled" => { *lf_cb.lock() = req_data.get("filterEnabled").and_then(Value::as_bool); }
            "GetSceneItemTransform" => { resp.insert("sceneItemTransform".into(), json!({"positionX": 100.0, "positionY": 100.0, "rotation": 0.0, "scaleX": 1.0, "scaleY": 1.0, "width": 800.0, "height": 450.0, "alignment": 5, "boundsType": "OBS_BOUNDS_NONE"})); }
            "SetInputSettings" => { if let Some(t) = req_data.get("inputSettings").and_then(|s| s.get("text")).and_then(Value::as_str) { *lt_cb.lock() = t.to_string(); } }
            "GetInputVolume" => { resp.insert("inputVolumeMul".into(), json!(0.125)); }
            "SetInputVolume" => { if let Some(v) = req_data.get("inputVolumeMul").and_then(Value::as_f64) { *lvol_cb.lock() = v; } }
            "SetSceneItemEnabled" => { *lv_cb.lock() = req_data.get("sceneItemEnabled").and_then(Value::as_bool); }
            "CustomEcho" => { let who = req_data.get("who").and_then(Value::as_str).unwrap_or(""); resp.insert("echoed".into(), json!(who)); }
            _ => {}
        }
        resp
    }))
    .await;

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-enhance".into(),
        name: "Enhance Bit".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "s1".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "set_filter_enabled".into(),
                obs_source: "Camera".into(),
                obs_filter: "EnhanceMove".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s2".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "zoom_source".into(),
                obs_scene: "Main".into(),
                obs_source: "Camera".into(),
                obs_zoom_factor: 1.5,
                ..Default::default()
            },
            BotSubActionDef {
                id: "s3".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "reset_transform".into(),
                obs_scene: "Main".into(),
                obs_source: "Camera".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s4".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "set_text".into(),
                obs_input: "BannerText".into(),
                text: "Enhance by %user%".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s5".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "set_volume".into(),
                obs_input: "Mic/Aux".into(),
                obs_mode: "step".into(),
                obs_volume_pct: 25.0,
                ..Default::default()
            },
            BotSubActionDef {
                id: "s6".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "custom_request".into(),
                obs_request_type: "CustomEcho".into(),
                obs_request_data: r#"{"who":"%user%"}"#.into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s7".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "set_source_visible".into(),
                obs_scene: "Main".into(),
                obs_source: "Camera".into(),
                obs_visible: false,
                ..Default::default()
            },
            BotSubActionDef {
                id: "s8".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "resp=%obsResponse%".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];

    let chat = Arc::new(Mutex::new(Vec::<String>::new()));
    let ch_cb = Arc::clone(&chat);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, text, _r, _a, _sa| {
                ch_cb.lock().push(text);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.obs_client()
        .connect(&obs_srv.host(), obs_srv.port(), "")
        .await
        .unwrap();
    let mut input = HashMap::new();
    input.insert("user".into(), "Alice".into());
    eng.run_action_by_id("act-enhance", Some(input), false)
        .await
        .unwrap();
    wait_until(|| !chat.lock().is_empty()).await;
    assert_eq!(chat.lock()[0], r#"resp={"echoed":"Alice"}"#);
    assert_eq!(*last_filt.lock(), Some(true));
    assert_eq!(*last_text.lock(), "Enhance by Alice");
    assert!((*last_vol.lock() - 0.421875).abs() < 0.0001);
    assert_eq!(*last_vis.lock(), Some(false));
    assert!(calls.lock().contains(&"SetSceneItemTransform".to_string()));
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_obs_scene_condition_branching() {
    let st = Store::open(":memory:").unwrap();
    let cur_scene = Arc::new(Mutex::new("Main".to_string()));
    let zoomed = Arc::new(Mutex::new(0usize));
    let switches = Arc::new(Mutex::new(0usize));
    let cs_cb = Arc::clone(&cur_scene);
    let z_cb = Arc::clone(&zoomed);
    let sw_cb = Arc::clone(&switches);

    let obs_srv = MockObsServer::start(Arc::new(move |req_type, req_data| {
        let mut resp = Map::new();
        match req_type {
            "GetSceneList" | "GetCurrentProgramScene" => {
                resp.insert("currentProgramSceneName".into(), json!(cs_cb.lock().clone()));
                resp.insert("scenes".into(), json!([{"sceneName": "Enhance"}, {"sceneName": "Main"}]));
            }
            "SetCurrentProgramScene" => {
                if let Some(s) = req_data.get("sceneName").and_then(Value::as_str) {
                    *cs_cb.lock() = s.to_string();
                    *sw_cb.lock() += 1;
                }
            }
            "GetSceneItemId" => { resp.insert("sceneItemId".into(), json!(12)); }
            "GetSceneItemTransform" => { resp.insert("sceneItemTransform".into(), json!({"positionX": 0.0, "positionY": 0.0, "scaleX": 1.0, "scaleY": 1.0, "width": 1920.0, "height": 1080.0, "alignment": 5, "boundsType": "OBS_BOUNDS_NONE"})); }
            "SetSceneItemTransform" => { *z_cb.lock() += 1; }
            _ => {}
        }
        resp
    }))
    .await;

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-zoom".into(),
            name: "Enhance Zoom".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "z1".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "zoom_source".into(),
                obs_scene: "Enhance".into(),
                obs_source: "Camera".into(),
                obs_zoom_factor: 1.35,
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-enhance".into(),
            name: "Smart Enhance".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "c1".into(),
                    kind: "if_else".into(),
                    enabled: true,
                    lhs: "%obs.scene%".into(),
                    operator: "eq".into(),
                    rhs: "Enhance".into(),
                    then_sub_actions: vec![
                        BotSubActionDef {
                            id: "t1".into(),
                            kind: "run_action".into(),
                            enabled: true,
                            target_action_id: "act-zoom".into(),
                            ..Default::default()
                        },
                        BotSubActionDef {
                            id: "t2".into(),
                            kind: "break".into(),
                            enabled: true,
                            ..Default::default()
                        },
                    ],
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s1".into(),
                    kind: "obs".into(),
                    enabled: true,
                    obs_operation: "set_scene".into(),
                    obs_scene: "Enhance".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            ..Default::default()
        },
    );
    eng.obs_client()
        .connect(&obs_srv.host(), obs_srv.port(), "")
        .await
        .unwrap();

    eng.run_action_by_id("act-enhance", None, true)
        .await
        .unwrap();
    assert_eq!(*cur_scene.lock(), "Enhance");
    assert_eq!(*switches.lock(), 1);
    assert_eq!(*zoomed.lock(), 0);

    eng.run_action_by_id("act-enhance", None, true)
        .await
        .unwrap();
    assert_eq!(*switches.lock(), 1);
    assert_eq!(*zoomed.lock(), 1);
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_declared_global_session_and_per_action_variables() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![
        BotVariableDef {
            name: "lifetime".into(),
            group: String::new(),
            scope: "global".into(),
            kind: "int".into(),
            default_value: "10".into(),
            sensitive: false,
        },
        BotVariableDef {
            name: "deaths".into(),
            group: String::new(),
            scope: "session".into(),
            kind: "int".into(),
            default_value: "0".into(),
            sensitive: false,
        },
    ];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-child".into(),
            name: "Child".into(),
            enabled: true,
            variables: vec![BotVariableDef {
                name: "tmp".into(),
                group: String::new(),
                scope: "action".into(),
                kind: "string".into(),
                default_value: "child-def".into(),
                sensitive: false,
            }],
            sub_actions: vec![BotSubActionDef {
                id: "ch1".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "child=%action.tmp%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-main".into(),
            name: "Main".into(),
            enabled: true,
            variables: vec![BotVariableDef {
                name: "tmp".into(),
                group: String::new(),
                scope: "action".into(),
                kind: "int".into(),
                default_value: "5".into(),
                sensitive: false,
            }],
            sub_actions: vec![
                BotSubActionDef {
                    id: "m1".into(),
                    kind: "inc_var".into(),
                    enabled: true,
                    scope: "global".into(),
                    key: "lifetime".into(),
                    delta: 1.0,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "m2".into(),
                    kind: "inc_var".into(),
                    enabled: true,
                    scope: "session".into(),
                    key: "deaths".into(),
                    delta: 2.0,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "m3".into(),
                    kind: "inc_var".into(),
                    enabled: true,
                    scope: "action".into(),
                    key: "tmp".into(),
                    delta: 3.0,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "m4".into(),
                    kind: "run_action".into(),
                    enabled: true,
                    target_action_id: "act-child".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "m5".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "g=%global.lifetime% s=%session.deaths% a=%action.tmp%".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];
    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&sent);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, text, _r, _a, _sa| {
                s_cb.lock().push(text);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.sync_config();
    assert_eq!(st.get_global_var("lifetime", false).unwrap().value, "10");
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");

    eng.run_action_by_id("act-main", None, true).await.unwrap();
    assert_eq!(*sent.lock(), vec!["child=child-def", "g=11 s=2 a=8"]);
    sent.lock().clear();

    eng.run_action_by_id("act-main", None, true).await.unwrap();
    assert_eq!(*sent.lock(), vec!["child=child-def", "g=12 s=4 a=8"]);

    eng.sync_config();
    assert_eq!(st.get_global_var("lifetime", false).unwrap().value, "12");
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "4");

    eng.on_stream_session_start();
    assert_eq!(st.get_global_var("lifetime", false).unwrap().value, "12");
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");
    eng.close().await.unwrap();
}

#[tokio::test]
async fn platform_triggers_ranges_filters_cooldowns_and_redemption_status() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.triggers = vec![
        BotTriggerDef {
            id: "tr-exact-bits".into(),
            name: "Exact 100 Bits".into(),
            enabled: true,
            source: "platform_event".into(),
            event_kind: "cheer".into(),
            platform: "twitch".into(),
            min_amount: 100.0,
            max_amount: 100.0,
            user_cooldown_sec: 60,
            consume_tts: true,
            action_id: "act-record".into(),
            ..Default::default()
        },
        BotTriggerDef {
            id: "tr-powerup".into(),
            name: "Celebration".into(),
            enabled: true,
            source: "platform_event".into(),
            event_kind: "cheer".into(),
            platform: "twitch".into(),
            reward_filter: "celebration".into(),
            item_filter_mode: "contains".into(),
            action_id: "act-record".into(),
            ..Default::default()
        },
        BotTriggerDef {
            id: "tr-tiktok-gift".into(),
            name: "TikTok Galaxy".into(),
            enabled: true,
            source: "platform_event".into(),
            event_kind: "gift".into(),
            platform: "tiktok".into(),
            reward_filter: "^galaxy|universe$".into(),
            item_filter_mode: "regex".into(),
            min_amount: 500.0,
            max_amount: 2000.0,
            action_id: "act-record".into(),
            ..Default::default()
        },
        BotTriggerDef {
            id: "tr-any-paid".into(),
            name: "Any Paid".into(),
            enabled: true,
            source: "platform_event".into(),
            event_kind: "any_paid".into(),
            min_amount: 10.0,
            action_id: "act-paid".into(),
            ..Default::default()
        },
        BotTriggerDef {
            id: "tr-redemp-fulfill".into(),
            name: "Hydrate".into(),
            enabled: true,
            source: "platform_event".into(),
            event_kind: "redemption".into(),
            platform: "twitch".into(),
            reward_filter: "Hydrate".into(),
            consume_tts: true,
            action_id: "act-fulfill".into(),
            ..Default::default()
        },
    ];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-record".into(),
            name: "Record".into(),
            enabled: true,
            queue_id: "default".into(),
            sub_actions: vec![BotSubActionDef {
                id: "r1".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "global_ephemeral".into(),
                key: "last_hit".into(),
                var_kind: "string".into(),
                value: "%kind%|%item%|%amount%|%currency%|%count%|%months%|%subTier%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-paid".into(),
            name: "Paid".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "p1".into(),
                kind: "inc_var".into(),
                enabled: true,
                scope: "global_ephemeral".into(),
                key: "paid_hits".into(),
                delta: 1.0,
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-fulfill".into(),
            name: "Fulfill".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "f1".into(),
                kind: "redemption_status".into(),
                enabled: true,
                redemption_status: "FULFILLED".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    let fulfills = Arc::new(Mutex::new(Vec::<String>::new()));
    let f_cb = Arc::clone(&fulfills);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            update_redemption_status: Some(Arc::new(move |plat, rid, red_id, status| {
                f_cb.lock().push(format!("{plat}:{rid}:{red_id}:{status}"));
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );

    assert!(eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Cheer,
        user_id: "u1".into(),
        user_name: "alice".into(),
        amount: 100.0,
        count: 100,
        currency: "bits".into(),
        ..Default::default()
    }));
    assert!(!eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Cheer,
        user_id: "u1".into(),
        user_name: "alice".into(),
        amount: 100.0,
        count: 100,
        currency: "bits".into(),
        ..Default::default()
    }));
    assert!(eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Cheer,
        user_id: "u2".into(),
        user_name: "bob".into(),
        amount: 100.0,
        count: 100,
        currency: "bits".into(),
        ..Default::default()
    }));
    assert!(!eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Cheer,
        user_id: "u3".into(),
        user_name: "carol".into(),
        amount: 101.0,
        count: 101,
        currency: "bits".into(),
        ..Default::default()
    }));

    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Cheer,
        user_id: "u4".into(),
        user_name: "dan".into(),
        amount: 500.0,
        count: 500,
        currency: "bits".into(),
        item_name: "On-Screen Celebration".into(),
        reward_title: "On-Screen Celebration".into(),
        ..Default::default()
    });
    wait_until(|| {
        st.get_global_var("last_hit", true)
            .is_some_and(|v| v.value == "cheer|On-Screen Celebration|500|bits|500||")
    })
    .await;

    eng.on_event(&Event {
        platform: "tiktok".into(),
        kind: EventKind::Gift,
        user_id: "u5".into(),
        user_name: "eve".into(),
        item_name: "Galaxy".into(),
        reward_title: "Galaxy".into(),
        amount: 1000.0,
        count: 1,
        currency: "Diamonds".into(),
        ..Default::default()
    });
    wait_until(|| {
        st.get_global_var("last_hit", true)
            .is_some_and(|v| v.value == "gift|Galaxy|1000|Diamonds|1||")
    })
    .await;

    assert!(eng.on_event(&Event {
        id: "red-888".into(),
        platform: "twitch".into(),
        kind: EventKind::Redemption,
        user_id: "u6".into(),
        user_name: "frank".into(),
        reward_id: "rew-hydrate".into(),
        reward_title: "Hydrate".into(),
        amount: 500.0,
        currency: "points".into(),
        ..Default::default()
    }));
    wait_until(|| {
        fulfills.lock().len() == 1 && fulfills.lock()[0] == "twitch:rew-hydrate:red-888:FULFILLED"
    })
    .await;
    wait_until(|| {
        st.get_global_var("paid_hits", true)
            .is_some_and(|v| v.value == "6")
    })
    .await;

    eng.test_trigger(&cfg.bot.triggers[2]).unwrap();
    wait_until(|| {
        st.get_global_var("last_hit", true)
            .is_some_and(|v| v.value == "gift|^galaxy|universe$|500|Diamonds|1||")
    })
    .await;
    eng.test_trigger(&cfg.bot.triggers[1]).unwrap();
    wait_until(|| {
        st.get_global_var("last_hit", true)
            .is_some_and(|v| v.value == "cheer|celebration|100|bits|100||")
    })
    .await;
    eng.close().await.unwrap();
}

#[tokio::test]
async fn obs_event_triggers_mute_filtering_and_voice_subtitles_sub_action() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = false;
    cfg.bot.triggers = vec![
        BotTriggerDef {
            id: "tr-mute-only".into(),
            name: "Mic Muted".into(),
            enabled: true,
            source: "obs_event".into(),
            event_kind: "InputMuteStateChanged".into(),
            obs_input_filter: "mic/aux".into(),
            obs_mute_state: "muted".into(),
            action_id: "act-mute".into(),
            ..Default::default()
        },
        BotTriggerDef {
            id: "tr-unmute-only".into(),
            name: "Mic Unmuted".into(),
            enabled: true,
            source: "obs_event".into(),
            event_kind: "InputMuteStateChanged".into(),
            obs_input_filter: "Mic/Aux".into(),
            obs_mute_state: "unmuted".into(),
            action_id: "act-unmute".into(),
            ..Default::default()
        },
        BotTriggerDef {
            id: "tr-any-mute".into(),
            name: "Any Mute".into(),
            enabled: true,
            source: "obs_event".into(),
            event_kind: "InputMuteStateChanged".into(),
            obs_input_filter: "Desktop Audio".into(),
            obs_mute_state: "any".into(),
            action_id: "act-record-obs".into(),
            ..Default::default()
        },
    ];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-mute".into(),
            name: "Pause CC".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![
                BotSubActionDef {
                    id: "m1".into(),
                    kind: "voice_subtitles".into(),
                    enabled: true,
                    operation: "pause".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "m2".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "session".into(),
                    key: "obs_mute_hit".into(),
                    var_kind: "string".into(),
                    value: "%inputName%|%inputMuted%|%muteState%|%cc.paused%".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-unmute".into(),
            name: "Resume CC".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![
                BotSubActionDef {
                    id: "u1".into(),
                    kind: "voice_subtitles".into(),
                    enabled: true,
                    operation: "resume".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "u2".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "session".into(),
                    key: "obs_unmute_hit".into(),
                    var_kind: "string".into(),
                    value: "%inputName%|%inputMuted%|%muteState%|%cc.paused%".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-record-obs".into(),
            name: "Record OBS".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![
                BotSubActionDef {
                    id: "r1".into(),
                    kind: "voice_subtitles".into(),
                    enabled: true,
                    operation: "toggle".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "r2".into(),
                    kind: "voice_subtitles".into(),
                    enabled: true,
                    operation: "clear".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "r3".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "session".into(),
                    key: "desktop_hit".into(),
                    var_kind: "string".into(),
                    value: "%inputName%|%muteState%".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];
    let cfg_lock = Arc::new(RwLock::new(cfg.clone()));
    let forwarded = Arc::new(Mutex::new(Vec::<tc_obs::Event>::new()));
    let cc_ops = Arc::new(Mutex::new(Vec::<String>::new()));
    let cc_paused = Arc::new(AtomicBool::new(false));
    let c_cb = Arc::clone(&cfg_lock);
    let f_cb = Arc::clone(&forwarded);
    let co_cb = Arc::clone(&cc_ops);
    let cp_cb = Arc::clone(&cc_paused);
    let cp_cb2 = Arc::clone(&cc_paused);
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || c_cb.read().clone())),
            on_obs_event: Some(Arc::new(move |ev| f_cb.lock().push(ev))),
            control_voice_subtitles: Some(Arc::new(move |op| {
                co_cb.lock().push(op.to_string());
                match op {
                    "pause" => cp_cb.store(true, Ordering::SeqCst),
                    "resume" => cp_cb.store(false, Ordering::SeqCst),
                    "toggle" => {
                        let next = !cp_cb.load(Ordering::SeqCst);
                        cp_cb.store(next, Ordering::SeqCst);
                    }
                    _ => {}
                }
                Ok(())
            })),
            is_voice_subtitles_paused: Some(Arc::new(move || cp_cb2.load(Ordering::SeqCst))),
            ..Default::default()
        },
    );

    let ev_mute = tc_obs::Event {
        event_type: "InputMuteStateChanged".into(),
        data: json!({"inputName": "Mic/Aux", "inputMuted": true})
            .as_object()
            .unwrap()
            .clone(),
    };
    eng.on_obs_event(&ev_mute);
    assert_eq!(forwarded.lock().len(), 1);
    assert!(cc_ops.lock().is_empty());

    cfg_lock.write().bot.enabled = true;
    eng.on_obs_event(&ev_mute);
    wait_until(|| {
        st.get_global_var("obs_mute_hit", true)
            .is_some_and(|v| v.value == "Mic/Aux|true|muted|true")
    })
    .await;
    assert!(st.get_global_var("obs_unmute_hit", true).is_none());

    eng.on_obs_event(&tc_obs::Event {
        event_type: "InputMuteStateChanged".into(),
        data: json!({"inputName": "Mic/Aux", "inputMuted": false})
            .as_object()
            .unwrap()
            .clone(),
    });
    wait_until(|| {
        st.get_global_var("obs_unmute_hit", true)
            .is_some_and(|v| v.value == "Mic/Aux|false|unmuted|false")
    })
    .await;

    eng.on_obs_event(&tc_obs::Event {
        event_type: "InputMuteStateChanged".into(),
        data: json!({"inputName": "Other Mic", "inputMuted": true})
            .as_object()
            .unwrap()
            .clone(),
    });
    tokio::time::sleep(Duration::from_millis(40)).await;
    assert!(st.get_global_var("desktop_hit", true).is_none());

    eng.on_obs_event(&tc_obs::Event {
        event_type: "InputMuteStateChanged".into(),
        data: json!({"inputName": "Desktop Audio", "inputMuted": true})
            .as_object()
            .unwrap()
            .clone(),
    });
    wait_until(|| {
        st.get_global_var("desktop_hit", true)
            .is_some_and(|v| v.value == "Desktop Audio|muted")
    })
    .await;
    assert_eq!(*cc_ops.lock(), vec!["pause", "resume", "toggle", "clear"]);

    st.delete_global_var("obs_mute_hit", true).unwrap();
    let tr0 = cfg.bot.triggers[0].clone();
    eng.test_trigger(&tr0).unwrap();
    wait_until(|| {
        st.get_global_var("obs_mute_hit", true)
            .is_some_and(|v| v.value == "mic/aux|true|muted|true")
    })
    .await;
    eng.close().await.unwrap();
}

#[tokio::test]
async fn eval_condition_case_sensitivity_and_neq_consistency() {
    assert!(eval_condition("GZClayground", "eq", "gzclayground", true));
    assert!(!eval_condition("GZClayground", "neq", "gzclayground", true));
    assert!(eval_condition("Hello World", "contains", "world", true));
    assert!(!eval_condition("Alice", "eq", "Bob", true));
    assert!(eval_condition("Alice", "neq", "Bob", true));
    assert!(!eval_condition("GZClayground", "eq", "gzclayground", false));
    assert!(eval_condition("GZClayground", "neq", "gzclayground", false));
    assert!(eval_condition("GZClayground", "eq", "GZClayground", false));
    assert!(!eval_condition(
        "GZClayground",
        "neq",
        "GZClayground",
        false
    ));
    assert!(!eval_condition("Hello World", "contains", "world", false));
    assert!(eval_condition("Hello World", "contains", "World", false));

    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-cond".into(),
        name: "Condition Case".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "c1".into(),
                kind: "if_else".into(),
                enabled: true,
                lhs: "%arg0%".into(),
                operator: "eq".into(),
                rhs: "GZClayground".into(),
                then_sub_actions: vec![BotSubActionDef {
                    id: "t1".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "ci-match".into(),
                    ..Default::default()
                }],
                else_sub_actions: vec![BotSubActionDef {
                    id: "e1".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "ci-miss".into(),
                    ..Default::default()
                }],
                ..Default::default()
            },
            BotSubActionDef {
                id: "c2".into(),
                kind: "if_else".into(),
                enabled: true,
                lhs: "%arg0%".into(),
                operator: "neq".into(),
                rhs: "GZClayground".into(),
                case_insensitive: Some(false),
                then_sub_actions: vec![BotSubActionDef {
                    id: "t2".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "cs-neq".into(),
                    ..Default::default()
                }],
                else_sub_actions: vec![BotSubActionDef {
                    id: "e2".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "cs-eq".into(),
                    ..Default::default()
                }],
                ..Default::default()
            },
        ],
        ..Default::default()
    }];
    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&sent);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                s_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.run_action_by_id(
        "act-cond",
        Some(HashMap::from([("arg0".into(), "gzclayground".into())])),
        true,
    )
    .await
    .unwrap();
    assert_eq!(*sent.lock(), vec!["ci-match", "cs-neq"]);
    sent.lock().clear();
    eng.run_action_by_id(
        "act-cond",
        Some(HashMap::from([("arg0".into(), "GZClayground".into())])),
        true,
    )
    .await
    .unwrap();
    assert_eq!(*sent.lock(), vec!["ci-match", "cs-eq"]);
    eng.close().await.unwrap();
}

#[tokio::test]
async fn set_var_argument_scope_and_regex_transforms() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-normalize-user".into(),
        name: "Normalize".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "sv-1".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "arg0".into(),
                value: "%arg0%".into(),
                value_mode: "regex_extract".into(),
                regex_pattern: r"^@?([A-Za-z0-9_]+)$".into(),
                regex_output: "$1".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sv-2".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "arg0".into(),
                value: "%arg0%".into(),
                value_mode: "regex_extract".into(),
                regex_pattern: r"^gzclayground$".into(),
                regex_output: "GZClayground".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sv-3".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "targetUser".into(),
                value: "%arg0%".into(),
                value_mode: "regex_extract".into(),
                regex_pattern: r"^(?P<handle>[A-Za-z0-9_]+)$".into(),
                regex_output: "${handle}".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sv-4".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "tag".into(),
                value: "GZClayground".into(),
                value_mode: "regex_replace".into(),
                regex_pattern: "gz".into(),
                regex_output: "XX".into(),
                case_insensitive: Some(false),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sv-5".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "arg0".into(),
                value: "%arg0%".into(),
                value_mode: "regex_extract".into(),
                regex_pattern: "[unclosed".into(),
                regex_output: "broken".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sv-6".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "https://twitch.tv/%arg0% (%targetUser% | %tag%)".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];
    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&sent);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                s_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.run_action_by_id(
        "act-normalize-user",
        Some(HashMap::from([("arg0".into(), "@GZclayground".into())])),
        true,
    )
    .await
    .unwrap();
    eng.run_action_by_id(
        "act-normalize-user",
        Some(HashMap::from([("arg0".into(), "@SomeOtherDev".into())])),
        true,
    )
    .await
    .unwrap();
    assert_eq!(
        *sent.lock(),
        vec![
            "https://twitch.tv/GZClayground (GZClayground | GZClayground)",
            "https://twitch.tv/SomeOtherDev (SomeOtherDev | GZClayground)"
        ]
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn platform_action_validation_and_stop_on_error() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-so".into(),
            name: "SO".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "pa-so".into(),
                    kind: "platform_action".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    operation: "shoutout".into(),
                    send_as: "auto".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "pa-c".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "Go follow %shoutoutUser% (%shoutoutUserId%)!".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-clip".into(),
            name: "Clip".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "pa-cl".into(),
                    kind: "platform_action".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    operation: "create_clip".into(),
                    save_var: "last_clip".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "pa-cc".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "Clipped: %clipUrl% | saved=%session.last_clip%".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-bad-chan".into(),
            name: "Bad".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "pa-ch".into(),
                    kind: "platform_action".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    operation: "update_channel_info".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "pa-chc".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "Should never send".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];
    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let reqs = Arc::new(Mutex::new(Vec::<PlatformActionRequest>::new()));
    let s_cb = Arc::clone(&sent);
    let r_cb = Arc::clone(&reqs);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                s_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            platform_action: Some(Arc::new(move |req| {
                r_cb.lock().push(req.clone());
                Box::pin(async move {
                    match req.operation.as_str() {
                        "shoutout" if req.target == "missinguser" => {
                            Err(BotError::Bridge("deadline exceeded".into()))
                        }
                        "shoutout" => Ok(PlatformActionResult {
                            resolved_user: "GZClayground".into(),
                            resolved_id: "4242".into(),
                            ..Default::default()
                        }),
                        "create_clip" => Ok(PlatformActionResult {
                            clip_url: "https://clips.twitch.tv/ClipXYZ".into(),
                            ..Default::default()
                        }),
                        _ => Ok(PlatformActionResult::default()),
                    }
                })
            })),
            ..Default::default()
        },
    );

    eng.run_action_by_id(
        "act-so",
        Some(HashMap::from([(
            "targetUser".into(),
            "@GZClayground".into(),
        )])),
        true,
    )
    .await
    .unwrap();
    assert_eq!(*sent.lock(), vec!["Go follow GZClayground (4242)!"]);
    assert_eq!(reqs.lock()[0].target, "GZClayground");
    sent.lock().clear();
    reqs.lock().clear();

    eng.run_action_by_id(
        "act-so",
        Some(HashMap::from([("arg0".into(), "   @   ".into())])),
        true,
    )
    .await
    .unwrap();
    assert!(reqs.lock().is_empty() && sent.lock().is_empty());

    eng.run_action_by_id(
        "act-so",
        Some(HashMap::from([("arg0".into(), "@missinguser".into())])),
        true,
    )
    .await
    .unwrap();
    assert_eq!(reqs.lock().len(), 1);
    assert!(sent.lock().is_empty());
    reqs.lock().clear();

    eng.run_action_by_id("act-clip", None, true).await.unwrap();
    assert_eq!(
        *sent.lock(),
        vec!["Clipped: https://clips.twitch.tv/ClipXYZ | saved=https://clips.twitch.tv/ClipXYZ"]
    );
    sent.lock().clear();
    reqs.lock().clear();

    eng.run_action_by_id("act-bad-chan", None, true)
        .await
        .unwrap();
    assert!(reqs.lock().is_empty() && sent.lock().is_empty());
    eng.close().await.unwrap();
}

#[tokio::test]
async fn list_variables_first_time_chatter_auto_shoutout_workflow() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![
        BotVariableDef {
            name: "vip_shoutouts".into(),
            group: String::new(),
            scope: "global".into(),
            kind: "list".into(),
            default_value: "GZClayground, FriendTwo".into(),
            sensitive: false,
        },
        BotVariableDef {
            name: "shouted_out".into(),
            group: String::new(),
            scope: "session".into(),
            kind: "list".into(),
            default_value: String::new(),
            sensitive: false,
        },
    ];
    cfg.bot.triggers = vec![BotTriggerDef {
        id: "tr-chat".into(),
        name: "Auto SO".into(),
        enabled: true,
        source: "platform_event".into(),
        event_kind: "message".into(),
        platform: "twitch".into(),
        action_id: "act-vip-so".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![
        BotActionDef { id: "act-vip-so".into(), name: "VIP SO".into(), enabled: true, queue_id: "default".into(), sub_actions: vec![
            BotSubActionDef { id: "s1".into(), kind: "if_else".into(), enabled: true, lhs: "%global.vip_shoutouts%".into(), operator: "list_not_contains".into(), rhs: "%user%".into(), then_sub_actions: vec![BotSubActionDef { id: "b1".into(), kind: "break".into(), enabled: true, ..Default::default() }], ..Default::default() },
            BotSubActionDef { id: "s2".into(), kind: "if_else".into(), enabled: true, lhs: "%session.shouted_out%".into(), operator: "list_contains".into(), rhs: "%user%".into(), then_sub_actions: vec![BotSubActionDef { id: "b2".into(), kind: "break".into(), enabled: true, ..Default::default() }], ..Default::default() },
            BotSubActionDef { id: "s3".into(), kind: "platform_action".into(), enabled: true, platform: "twitch".into(), operation: "shoutout".into(), target: "%user%".into(), ..Default::default() },
            BotSubActionDef { id: "s4".into(), kind: "set_var".into(), enabled: true, scope: "session".into(), key: "shouted_out".into(), var_kind: "list".into(), value_mode: "list_add_unique".into(), value: "%user%".into(), ..Default::default() },
            BotSubActionDef { id: "s5".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "Welcome %shoutoutUser%! Shouted out %session.shouted_out.count%: %session.shouted_out.join%".into(), ..Default::default() },
        ], ..Default::default() },
        BotActionDef { id: "act-list-ops".into(), name: "List Ops".into(), enabled: true, queue_id: "default".into(), sub_actions: vec![
            BotSubActionDef { id: "r1".into(), kind: "set_var".into(), enabled: true, scope: "global".into(), key: "vip_shoutouts".into(), var_kind: "list".into(), value_mode: "list_remove".into(), value: "friendtwo".into(), ..Default::default() },
            BotSubActionDef { id: "c1".into(), kind: "set_var".into(), enabled: true, scope: "session".into(), key: "shouted_out".into(), var_kind: "list".into(), value_mode: "list_clear".into(), ..Default::default() },
        ], ..Default::default() },
    ];
    let shoutouts = Arc::new(Mutex::new(Vec::<String>::new()));
    let chats = Arc::new(Mutex::new(Vec::<String>::new()));
    let so_cb = Arc::clone(&shoutouts);
    let ch_cb = Arc::clone(&chats);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            platform_action: Some(Arc::new(move |req| {
                so_cb.lock().push(req.target.clone());
                Box::pin(async move {
                    Ok(PlatformActionResult {
                        resolved_user: req.target,
                        resolved_id: "777".into(),
                        ..Default::default()
                    })
                })
            })),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                ch_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.sync_config();
    assert!(!eval_condition(
        r#"["GZClayground","FriendTwo"]"#,
        "list_contains",
        "Clay",
        true
    ));

    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u9".into(),
        user_name: "randomviewer".into(),
        text: "hello".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u8".into(),
        user_name: "clay".into(),
        text: "hi".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "gzclayground".into(),
        text: "hey!".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "gzclayground".into(),
        text: "second msg".into(),
        ..Default::default()
    });
    wait_until(|| chats.lock().len() == 1).await;
    tokio::time::sleep(Duration::from_millis(50)).await;
    assert_eq!(*shoutouts.lock(), vec!["gzclayground"]);
    assert_eq!(
        *chats.lock(),
        vec!["Welcome gzclayground! Shouted out 1: gzclayground"]
    );
    shoutouts.lock().clear();
    chats.lock().clear();

    eng.on_stream_session_start();
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "GZClayground".into(),
        text: "new stream!".into(),
        ..Default::default()
    });
    wait_until(|| chats.lock().len() == 1).await;
    assert_eq!(*shoutouts.lock(), vec!["GZClayground"]);

    eng.run_action_by_id("act-list-ops", None, true)
        .await
        .unwrap();
    assert_eq!(
        st.get_global_var("vip_shoutouts", false).unwrap().value,
        r#"["GZClayground"]"#
    );
    assert_eq!(st.get_global_var("shouted_out", true).unwrap().value, "[]");
    eng.close().await.unwrap();
}

#[tokio::test]
async fn for_each_sub_action_loop_continue_stop_delay_and_cap() {
    let st = Store::open(":memory:").unwrap();
    st.set_global_var("vip_list", "list", r#"["Alpha","BadUser","Gamma"]"#, true)
        .unwrap();
    let huge: Vec<String> = (0..260).map(|i| format!("User{i}")).collect();
    st.set_global_var("huge_list", "list", &format_bot_list(&huge), true)
        .unwrap();

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![
        BotVariableDef {
            name: "vip_list".into(),
            scope: "session".into(),
            kind: "list".into(),
            ..Default::default()
        },
        BotVariableDef {
            name: "huge_list".into(),
            scope: "session".into(),
            kind: "list".into(),
            ..Default::default()
        },
    ];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-target".into(),
            name: "SO Item".into(),
            enabled: true,
            queue_id: "default".into(),
            sub_actions: vec![
                BotSubActionDef {
                    id: "chk".into(),
                    kind: "if_else".into(),
                    enabled: true,
                    lhs: "%arg0%".into(),
                    operator: "eq".into(),
                    rhs: "BadUser".into(),
                    then_sub_actions: vec![BotSubActionDef {
                        id: "brk".into(),
                        kind: "break".into(),
                        enabled: true,
                        ..Default::default()
                    }],
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "say".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "Shoutout %arg0% (%loopIndex%/%loopCount%)".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-loop-continue".into(),
            name: "Loop Cont".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "fe-c".into(),
                    kind: "foreach".into(),
                    enabled: true,
                    list_source: "%session.vip_list%".into(),
                    target_action_id: "act-target".into(),
                    item_var: "arg0".into(),
                    stop_on_break: false,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "ac".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "DONE-CONT".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-loop-stop".into(),
            name: "Loop Stop".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "fe-s".into(),
                    kind: "foreach".into(),
                    enabled: true,
                    list_source: "%session.vip_list%".into(),
                    target_action_id: "act-target".into(),
                    item_var: "arg0".into(),
                    stop_on_break: true,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "as".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "DONE-STOP".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-loop-empty".into(),
            name: "Empty".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "fe-e".into(),
                kind: "foreach".into(),
                enabled: true,
                list_source: String::new(),
                target_action_id: "act-target".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-count-target".into(),
            name: "Count".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "cnt".into(),
                kind: "inc_var".into(),
                enabled: true,
                scope: "session".into(),
                key: "cap_hits".into(),
                delta: 1.0,
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-loop-cap".into(),
            name: "Cap".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "fe-cap".into(),
                kind: "foreach".into(),
                enabled: true,
                list_source: "%session.huge_list%".into(),
                target_action_id: "act-count-target".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-self-loop".into(),
            name: "Self".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "fe-self".into(),
                kind: "foreach".into(),
                enabled: true,
                list_source: "one".into(),
                target_action_id: "act-self-loop".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-delay-loop".into(),
            name: "Delay".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "fe-d".into(),
                kind: "foreach".into(),
                enabled: true,
                list_source: "one, two, three".into(),
                target_action_id: "act-target".into(),
                item_var: "arg0".into(),
                delay_ms: 250,
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    let chats = Arc::new(Mutex::new(Vec::<String>::new()));
    let logs = Arc::new(Mutex::new(Vec::<String>::new()));
    let ch_cb = Arc::clone(&chats);
    let l_cb = Arc::clone(&logs);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                ch_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            log: Some(Arc::new(move |msg| l_cb.lock().push(msg))),
            ..Default::default()
        },
    );
    eng.sync_config();

    eng.run_action_by_id("act-loop-continue", None, true)
        .await
        .unwrap();
    assert_eq!(
        *chats.lock(),
        vec!["Shoutout Alpha (0/3)", "Shoutout Gamma (2/3)", "DONE-CONT"]
    );
    chats.lock().clear();

    eng.run_action_by_id("act-loop-stop", None, true)
        .await
        .unwrap();
    assert_eq!(*chats.lock(), vec!["Shoutout Alpha (0/3)", "DONE-STOP"]);
    chats.lock().clear();

    eng.run_action_by_id("act-loop-empty", None, true)
        .await
        .unwrap();
    assert!(chats.lock().is_empty());

    let start = tokio::time::Instant::now();
    let _ = tokio::time::timeout(
        Duration::from_millis(30),
        eng.test_action_by_id("act-delay-loop", HashMap::new()),
    )
    .await;
    assert!(start.elapsed() < Duration::from_millis(200));
    assert_eq!(*chats.lock(), vec!["Shoutout one (0/3)"]);
    chats.lock().clear();

    eng.run_action_by_id("act-loop-cap", None, true)
        .await
        .unwrap();
    assert_eq!(
        st.get_global_var("cap_hits", true).unwrap().value,
        MAX_FOR_EACH_ITERATIONS.to_string()
    );
    assert!(logs
        .lock()
        .iter()
        .any(|l| l.contains("For Each capped at 250 items")));

    eng.run_action_by_id("act-self-loop", None, true)
        .await
        .unwrap();
    eng.close().await.unwrap();
}

#[tokio::test]
async fn bot_lookup_user_branching() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-adduser".into(),
        name: "Add User".into(),
        enabled: true,
        queue_id: "default".into(),
        sub_actions: vec![
            BotSubActionDef {
                id: "pa-lookup".into(),
                kind: "platform_action".into(),
                enabled: true,
                platform: "twitch".into(),
                operation: "lookup_user".into(),
                target: "%targetUser%".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "cond-exists".into(),
                kind: "if_else".into(),
                enabled: true,
                lhs: "%lookupExists%".into(),
                operator: "eq".into(),
                rhs: "false".into(),
                then_sub_actions: vec![
                    BotSubActionDef {
                        id: "nf".into(),
                        kind: "send_chat".into(),
                        enabled: true,
                        platform: "twitch".into(),
                        text: "MISSING:%arg0%".into(),
                        ..Default::default()
                    },
                    BotSubActionDef {
                        id: "brk".into(),
                        kind: "break".into(),
                        enabled: true,
                        ..Default::default()
                    },
                ],
                ..Default::default()
            },
            BotSubActionDef {
                id: "found".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "FOUND:%lookupUser%:%lookupDisplayName%:%lookupUserId%".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];
    let chats = Arc::new(Mutex::new(Vec::<String>::new()));
    let ch_cb = Arc::clone(&chats);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            platform_action: Some(Arc::new(|req| {
                Box::pin(async move {
                    if req.operation == "lookup_user"
                        && req.target.eq_ignore_ascii_case("KarenChauDesigns")
                    {
                        Ok(PlatformActionResult {
                            resolved_user: "karenchaudesigns".into(),
                            resolved_display: "KarenChauDesigns".into(),
                            resolved_id: "777".into(),
                            user_exists: Some(true),
                            ..Default::default()
                        })
                    } else {
                        Ok(PlatformActionResult {
                            user_exists: Some(false),
                            ..Default::default()
                        })
                    }
                })
            })),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                ch_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.sync_config();
    eng.run_action_by_id(
        "act-adduser",
        Some(HashMap::from([
            ("arg0".into(), "@KarenChauDesigns".into()),
            ("targetUser".into(), "KarenChauDesigns".into()),
        ])),
        true,
    )
    .await
    .unwrap();
    eng.run_action_by_id(
        "act-adduser",
        Some(HashMap::from([
            ("arg0".into(), "@ghost_nobody".into()),
            ("targetUser".into(), "ghost_nobody".into()),
        ])),
        true,
    )
    .await
    .unwrap();
    assert_eq!(
        *chats.lock(),
        vec![
            "FOUND:karenchaudesigns:KarenChauDesigns:777",
            "MISSING:@ghost_nobody"
        ]
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_run_action_async_does_not_block_and_bypasses_blocking_queue() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-slow".into(),
            name: "Slow".into(),
            enabled: true,
            queue_id: "default".into(),
            sub_actions: vec![
                BotSubActionDef {
                    id: "s1".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "slow-start".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s2".into(),
                    kind: "delay".into(),
                    enabled: true,
                    delay_ms: 5000,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s3".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "slow-end".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-fast".into(),
            name: "Fast".into(),
            enabled: true,
            queue_id: "default".into(),
            sub_actions: vec![BotSubActionDef {
                id: "f1".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "fast-ran".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    let slow_started = Arc::new(Notify::new());
    let slow_ended = Arc::new(AtomicBool::new(false));
    let fast_ran = Arc::new(Notify::new());
    let ss = Arc::clone(&slow_started);
    let se = Arc::clone(&slow_ended);
    let fr = Arc::clone(&fast_ran);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            speak_tts: Some(Arc::new(move |text, _, _, _, _| {
                match text.as_str() {
                    "slow-start" => ss.notify_one(),
                    "slow-end" => se.store(true, Ordering::SeqCst),
                    "fast-ran" => fr.notify_one(),
                    _ => {}
                }
                Ok(())
            })),
            ..Default::default()
        },
    );
    eng.sync_config();
    assert!(eng.run_action_async("", None, false).is_err());
    assert!(eng.run_action_async("missing", None, true).is_err());

    let t0 = tokio::time::Instant::now();
    eng.run_action_async("act-slow", None, false).unwrap();
    assert!(t0.elapsed() < Duration::from_millis(500));
    tokio::time::timeout(Duration::from_secs(2), slow_started.notified())
        .await
        .expect("slow started");

    let tf = tokio::time::Instant::now();
    eng.run_action_async("act-fast", None, true).unwrap();
    assert!(tf.elapsed() < Duration::from_millis(500));
    tokio::time::timeout(Duration::from_secs(1), fast_ran.notified())
        .await
        .expect("fast ran");

    eng.clear_queues();
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert!(!slow_ended.load(Ordering::SeqCst));
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_obs_sub_action_logs_when_disconnected() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-obs".into(),
        name: "OBS".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "o1".into(),
            kind: "obs".into(),
            enabled: true,
            obs_operation: "set_scene".into(),
            obs_scene: "Main".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];
    let logs = Arc::new(Mutex::new(Vec::<String>::new()));
    let l_cb = Arc::clone(&logs);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            log: Some(Arc::new(move |m| l_cb.lock().push(m))),
            ..Default::default()
        },
    );
    eng.run_action_by_id("act-obs", None, true).await.unwrap();
    assert!(logs
        .lock()
        .iter()
        .any(|l| l.contains(r#"OBS sub-action "set_scene" skipped: OBS is not connected"#)));
    eng.close().await.unwrap();
}

#[tokio::test]
async fn raid_event_target_user_and_lazy_channel_info() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.triggers = vec![
        BotTriggerDef {
            id: "tr-raid-plain".into(),
            name: "Raid Plain".into(),
            enabled: true,
            source: "platform_event".into(),
            platform: "twitch".into(),
            event_kind: "raid".into(),
            action_id: "act-raid-plain".into(),
            ..Default::default()
        },
        BotTriggerDef {
            id: "tr-raid-info".into(),
            name: "Raid Info".into(),
            enabled: true,
            source: "platform_event".into(),
            platform: "twitch".into(),
            event_kind: "raid".into(),
            action_id: "act-raid-info".into(),
            ..Default::default()
        },
        BotTriggerDef {
            id: "tr-giftsub".into(),
            name: "Gift Sub".into(),
            enabled: true,
            source: "platform_event".into(),
            platform: "twitch".into(),
            event_kind: "gift_sub".into(),
            action_id: "act-giftsub".into(),
            ..Default::default()
        },
    ];
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-so".into(),
        enabled: true,
        trigger: "!so".into(),
        action_id: "act-so-info".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![
        BotActionDef { id: "act-raid-plain".into(), name: "RP".into(), enabled: true, queue_id: "concurrent".into(), sub_actions: vec![BotSubActionDef { id: "rp1".into(), kind: "platform_action".into(), enabled: true, platform: "twitch".into(), operation: "shoutout".into(), ..Default::default() }, BotSubActionDef { id: "rp2".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "PLAIN:target=%targetUser%|arg0=%arg0%|user=%user%".into(), ..Default::default() }], ..Default::default() },
        BotActionDef { id: "act-raid-info".into(), name: "RI".into(), enabled: true, queue_id: "concurrent".into(), sub_actions: vec![BotSubActionDef { id: "ri1".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "INFO:%displayName% (%count%): %user.category% - %user.streamTitle% [tcat=%targetUser.category%]".into(), ..Default::default() }], ..Default::default() },
        BotActionDef { id: "act-giftsub".into(), name: "GS".into(), enabled: true, queue_id: "concurrent".into(), sub_actions: vec![BotSubActionDef { id: "gs1".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "GIFT:target=%targetUser%|arg0=%arg0%".into(), ..Default::default() }], ..Default::default() },
        BotActionDef { id: "act-so-info".into(), name: "SO".into(), enabled: true, queue_id: "concurrent".into(), sub_actions: vec![BotSubActionDef { id: "so1".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "SO:%targetUser% -> %targetUser.category% | %targetUser.streamTitle%".into(), ..Default::default() }], ..Default::default() },
    ];
    let chats = Arc::new(Mutex::new(Vec::<String>::new()));
    let shoutouts = Arc::new(Mutex::new(Vec::<String>::new()));
    let lookups = Arc::new(Mutex::new(Vec::<String>::new()));
    let ch_cb = Arc::clone(&chats);
    let so_cb = Arc::clone(&shoutouts);
    let lu_cb = Arc::clone(&lookups);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            platform_action: Some(Arc::new(move |req| {
                let so_c = Arc::clone(&so_cb);
                Box::pin(async move {
                    if req.operation == "shoutout" {
                        so_c.lock().push(req.target.clone());
                        Ok(PlatformActionResult {
                            resolved_user: req.target,
                            resolved_id: "9001".into(),
                            ..Default::default()
                        })
                    } else {
                        Ok(PlatformActionResult::default())
                    }
                })
            })),
            lookup_channel_info: Some(Arc::new(move |plat, uid, login| {
                lu_cb.lock().push(format!("{plat}:{uid}:{login}"));
                Box::pin(async {
                    Ok(ChannelInfo {
                        title: "Late Night Co-Working!".into(),
                        category: "Just Chatting".into(),
                    })
                })
            })),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                ch_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );

    eng.on_event(&Event {
        platform: "twitch".into(),
        channel: "mychannel".into(),
        kind: EventKind::Raid,
        user_id: "9001".into(),
        user_name: "raiderchan".into(),
        display_name: "RaiderChan".into(),
        text: "raided with 42 viewers!".into(),
        count: 42,
        ..Default::default()
    });
    wait_until(|| chats.lock().len() == 2 && shoutouts.lock().len() == 1).await;
    assert_eq!(*shoutouts.lock(), vec!["raiderchan"]);
    assert!(chats
        .lock()
        .contains(&"PLAIN:target=raiderchan|arg0=%arg0%|user=raiderchan".into()));
    assert!(chats.lock().contains(
        &"INFO:RaiderChan (42): Just Chatting - Late Night Co-Working! [tcat=Just Chatting]".into()
    ));
    assert_eq!(*lookups.lock(), vec!["twitch:9001:raiderchan"]);
    chats.lock().clear();
    lookups.lock().clear();

    eng.on_event(&Event {
        platform: "twitch".into(),
        channel: "mychannel".into(),
        kind: EventKind::GiftSub,
        user_id: "500".into(),
        user_name: "kindgifter".into(),
        recipient: "LuckyViewer".into(),
        text: "gifted a sub".into(),
        count: 1,
        ..Default::default()
    });
    wait_until(|| chats.lock().len() == 1).await;
    assert_eq!(*chats.lock(), vec!["GIFT:target=LuckyViewer|arg0=%arg0%"]);
    assert!(lookups.lock().is_empty());
    chats.lock().clear();

    eng.on_event(&Event {
        platform: "twitch".into(),
        channel: "mychannel".into(),
        kind: EventKind::Message,
        user_id: "77".into(),
        user_name: "mod_alex".into(),
        display_name: "Mod_Alex".into(),
        text: "!so @friendchan".into(),
        ..Default::default()
    });
    wait_until(|| chats.lock().len() == 1).await;
    assert_eq!(
        *chats.lock(),
        vec!["SO:friendchan -> Just Chatting | Late Night Co-Working!"]
    );
    assert_eq!(*lookups.lock(), vec!["twitch::friendchan"]);
    chats.lock().clear();
    lookups.lock().clear();

    eng.test_trigger(&cfg.bot.triggers[1]).unwrap();
    wait_until(|| chats.lock().len() == 1).await;
    assert_eq!(
        *chats.lock(),
        vec!["INFO:Tester (25): Just Chatting - Test Stream Title [tcat=Just Chatting]"]
    );
    assert!(lookups.lock().is_empty());
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_test_action_by_id_trace_and_statuses() {
    let st = Store::open(":memory:").unwrap();
    st.set_global_var("vip_list", "list", r#"["Alice"]"#, true)
        .unwrap();
    let app = Router::new().route("/", get(|| async { "pong" }));
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let http_url = format!("http://{}", listener.local_addr().unwrap());
    let http_srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let chat_err = Arc::new(Mutex::new(None::<String>));
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![
        BotVariableDef {
            name: "vip_list".into(),
            scope: "session".into(),
            kind: "list".into(),
            default_value: "[]".into(),
            ..Default::default()
        },
        BotVariableDef {
            name: "runs".into(),
            scope: "global".into(),
            kind: "int".into(),
            default_value: "0".into(),
            ..Default::default()
        },
    ];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-main".into(),
            name: "Traced Main".into(),
            enabled: true,
            variables: vec![BotVariableDef {
                name: "local_note".into(),
                scope: "action".into(),
                kind: "string".into(),
                default_value: "init".into(),
                ..Default::default()
            }],
            sub_actions: vec![
                BotSubActionDef {
                    id: "s1".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "session".into(),
                    key: "vip_list".into(),
                    var_kind: "list".into(),
                    value_mode: "list_add_unique".into(),
                    value: "%arg0%".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s2".into(),
                    kind: "inc_var".into(),
                    enabled: true,
                    scope: "global_persistent".into(),
                    key: "runs".into(),
                    delta: 2.0,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s3".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "action".into(),
                    key: "local_note".into(),
                    var_kind: "string".into(),
                    value: "cat=%user.category%".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s4".into(),
                    kind: "if_else".into(),
                    enabled: true,
                    lhs: "%session.vip_list%".into(),
                    operator: "list_contains".into(),
                    rhs: "Bob".into(),
                    then_sub_actions: vec![
                        BotSubActionDef {
                            id: "s4a".into(),
                            kind: "send_chat".into(),
                            enabled: true,
                            text: "Added Bob (%action.local_note%)".into(),
                            ..Default::default()
                        },
                        BotSubActionDef {
                            id: "s4b".into(),
                            kind: "speak_tts".into(),
                            enabled: false,
                            text: "Disabled".into(),
                            ..Default::default()
                        },
                    ],
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s5".into(),
                    kind: "http_request".into(),
                    enabled: true,
                    method: "GET".into(),
                    url: http_url,
                    save_var: "last_http".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-disabled".into(),
            name: "Disabled".into(),
            enabled: false,
            ..Default::default()
        },
        BotActionDef {
            id: "act-break".into(),
            name: "Break".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "b1".into(),
                    kind: "break".into(),
                    enabled: true,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "b2".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    text: "never".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];
    let ce_cb = Arc::clone(&chat_err);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, _t, _r, _a, _sa| {
                let err = ce_cb.lock().clone();
                Box::pin(async move {
                    match err {
                        Some(e) => Err(BotError::Bridge(e)),
                        None => Ok(()),
                    }
                })
            })),
            ..Default::default()
        },
    );
    eng.set_allow_private_http(true);

    let res = eng
        .test_action_by_id(
            "act-main",
            HashMap::from([
                ("platform".into(), "twitch".into()),
                ("user".into(), "tester".into()),
                ("userId".into(), "test-user-1".into()),
                ("arg0".into(), "Bob".into()),
            ]),
        )
        .await
        .unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(res.action_name, "Traced Main");
    assert_eq!(res.steps.len(), 7);
    assert_eq!(res.steps[3].depth, 0);
    assert_eq!(res.steps[4].depth, 1);
    assert_eq!(res.steps[4].status, StepStatus::Ok);
    assert!(res.steps[4]
        .detail
        .contains("Added Bob (cat=Just Chatting)"));
    assert_eq!(res.steps[5].status, StepStatus::Skipped);
    assert_eq!(res.steps[6].status, StepStatus::Ok);
    assert!(res.steps[6].detail.contains("HTTP 200"));
    assert_eq!(res.var_changes.len(), 4);
    assert_eq!(res.var_changes[0].after, r#"["Alice","Bob"]"#);
    assert_eq!(res.var_changes[1].after, "2");
    assert_eq!(res.var_changes[2].after, "cat=Just Chatting");
    assert_eq!(res.var_changes[3].after, "pong");

    assert_eq!(
        eng.test_action_by_id("act-disabled", HashMap::new())
            .await
            .unwrap()
            .status,
        "disabled"
    );
    let brk = eng
        .test_action_by_id(
            "act-break",
            HashMap::from([("platform".into(), "twitch".into())]),
        )
        .await
        .unwrap();
    assert_eq!(brk.status, "stopped");
    assert_eq!(brk.steps[0].status, StepStatus::Break);

    *chat_err.lock() = Some("chat rate limited".into());
    let er = eng
        .test_action_by_id(
            "act-main",
            HashMap::from([
                ("platform".into(), "twitch".into()),
                ("arg0".into(), "Bob".into()),
            ]),
        )
        .await
        .unwrap();
    assert_eq!(er.status, "error");
    assert!(er.error.contains("chat rate limited"));
    eng.close().await.unwrap();
    http_srv.abort();
}

#[tokio::test]
async fn build_event_args_and_metadata_injection() {
    let cheer_args = build_event_args(
        &Event {
            id: "m-1".into(),
            platform: "twitch".into(),
            channel: "streamer".into(),
            kind: EventKind::Cheer,
            user_id: "u1".into(),
            user_name: "Alice".into(),
            display_name: "AliceDisplay".into(),
            user_color: "#FF00AA".into(),
            roles: vec!["moderator".into(), "subscriber".into()],
            is_reply: true,
            reply_to_user: "bob".into(),
            text: "Cheer100 \"hi\"\nworld".into(),
            amount: 100.0,
            ..Default::default()
        },
        "\"hi\"\nworld",
        &["hello world".into(), "two".into()],
    );
    assert_eq!(cheer_args["userName"], "alice");
    assert_eq!(cheer_args["userType"], "twitch");
    assert_eq!(cheer_args["msgId"], "m-1");
    assert_eq!(cheer_args["color"], "#FF00AA");
    assert_eq!(cheer_args["isModerator"], "true");
    assert_eq!(cheer_args["isSubscribed"], "true");
    assert_eq!(cheer_args["isVip"], "false");
    assert_eq!(cheer_args["role"], "3");
    assert_eq!(cheer_args["rawInputEscaped"], r#"\"hi\"\nworld"#);
    assert_eq!(cheer_args["rawInputUrlEncoded"], "%22hi%22%0Aworld");
    assert_eq!(cheer_args["inputUrlEncoded0"], "hello+world");
    assert_eq!(cheer_args["bits"], "100");

    let raid_args = build_event_args(
        &Event {
            kind: EventKind::Raid,
            count: 42,
            user_name: "raider".into(),
            ..Default::default()
        },
        "",
        &[],
    );
    assert_eq!(raid_args["viewers"], "42");
    let sub_args = build_event_args(
        &Event {
            kind: EventKind::GiftSub,
            sub_tier: "Tier 1".into(),
            months: 6,
            count: 5,
            recipient: "Lucky".into(),
            ..Default::default()
        },
        "",
        &[],
    );
    assert_eq!(sub_args["tier"], "Tier 1");
    assert_eq!(sub_args["cumulativeMonths"], "6");
    assert_eq!(sub_args["gifts"], "5");
    let red_args = build_event_args(
        &Event {
            kind: EventKind::Redemption,
            reward_title: "Hydrate".into(),
            amount: 500.0,
            text: "drink water".into(),
            ..Default::default()
        },
        "",
        &[],
    );
    assert_eq!(red_args["rewardName"], "Hydrate");
    assert_eq!(red_args["rewardCost"], "500");

    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-1".into(),
        name: "Echo Name".into(),
        enabled: true,
        trigger: "!echo".into(),
        action_id: "act-1".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![BotActionDef { id: "act-1".into(), name: "Action One".into(), enabled: true, queue_id: "concurrent".into(), sub_actions: vec![BotSubActionDef { id: "sa-1".into(), kind: "send_chat".into(), enabled: true, text: "%actionId%|%actionName%|%commandId%|%commandName%|%broadcastUser%|%broadcastUserName%|%broadcastUserId%".into(), ..Default::default() }], ..Default::default() }];
    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&sent);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            lookup_broadcaster_info: Some(Arc::new(|_| {
                ("999".into(), "mychan".into(), "MyChan".into())
            })),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                s_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        text: "!echo hi".into(),
        ..Default::default()
    });
    wait_until(|| sent.lock().len() == 1).await;
    assert_eq!(
        sent.lock()[0],
        "act-1|Action One|cmd-1|Echo Name|MyChan|mychan|999"
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_queue_pause_resume_and_command_cooldown_controls() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.queues = vec![BotQueueDef {
        id: "q1".into(),
        name: "WorkQueue".into(),
        blocking: true,
        max_pending: 16,
    }];
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-cd".into(),
        name: "CooldownCmd".into(),
        enabled: true,
        trigger: "!cd".into(),
        global_cooldown_sec: 60,
        user_cooldown_sec: 60,
        action_id: "act-cd".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![BotActionDef {
        id: "act-cd".into(),
        name: "CD".into(),
        enabled: true,
        queue_id: "q1".into(),
        sub_actions: vec![BotSubActionDef {
            id: "sa-cd".into(),
            kind: "send_chat".into(),
            enabled: true,
            platform: "twitch".into(),
            text: "ran:%rawInput%".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];
    let chats = Arc::new(Mutex::new(Vec::<String>::new()));
    let c_cb = Arc::clone(&chats);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                c_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );

    assert!(eng.pause_queue("WorkQueue"));
    eng.run_action_by_id(
        "act-cd",
        Some(HashMap::from([("rawInput".into(), "one".into())])),
        false,
    )
    .await
    .unwrap();
    tokio::time::sleep(Duration::from_millis(60)).await;
    assert!(chats.lock().is_empty());

    assert!(eng.resume_queue("q1", false));
    wait_until(|| chats.lock().len() == 1).await;
    assert_eq!(chats.lock()[0], "ran:one");

    eng.pause_all_queues();
    eng.run_action_by_id(
        "act-cd",
        Some(HashMap::from([("rawInput".into(), "dropped".into())])),
        false,
    )
    .await
    .unwrap();
    tokio::time::sleep(Duration::from_millis(40)).await;
    eng.resume_all_queues(true);
    tokio::time::sleep(Duration::from_millis(60)).await;
    assert_eq!(chats.lock().len(), 1);

    let fixed_now = Utc.with_ymd_and_hms(2026, 12, 4, 12, 0, 0).unwrap();
    eng.set_now_func(Arc::new(move || fixed_now));
    assert!(eng.add_command_user_cooldown("cmd-cd", "twitch", "u1", 120));
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        text: "!cd blocked".into(),
        ..Default::default()
    });
    tokio::time::sleep(Duration::from_millis(40)).await;
    assert_eq!(chats.lock().len(), 1);

    assert!(eng.reset_command_user_cooldown("cmd-cd", "twitch", "u1"));
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        text: "!cd ok1".into(),
        ..Default::default()
    });
    wait_until(|| chats.lock().len() == 2).await;
    assert_eq!(chats.lock()[1], "ran:ok1");

    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u2".into(),
        user_name: "bob".into(),
        text: "!cd blocked2".into(),
        ..Default::default()
    });
    tokio::time::sleep(Duration::from_millis(40)).await;
    assert_eq!(chats.lock().len(), 2);

    assert!(eng.reset_command_global_cooldown("cmd-cd"));
    assert!(eng.add_command_global_cooldown("cmd-cd", 0));
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u2".into(),
        user_name: "bob".into(),
        text: "!cd bobok".into(),
        ..Default::default()
    });
    wait_until(|| chats.lock().len() == 3).await;
    assert_eq!(chats.lock()[2], "ran:bobok");

    assert!(eng.reset_command_global_cooldown("cmd-cd"));
    assert!(eng.reset_command_all_user_cooldowns("cmd-cd"));
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        text: "!cd aliceok".into(),
        ..Default::default()
    });
    wait_until(|| chats.lock().len() == 4).await;
    assert_eq!(chats.lock()[3], "ran:aliceok");
    eng.close().await.unwrap();
}

#[tokio::test]
async fn bot_audio_output_routing_for_play_sound_and_speak_tts() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-audio-route".into(),
        name: "Audio Route".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "s1".into(),
                kind: "play_sound".into(),
                enabled: true,
                sound_preset: "double_beep".into(),
                sound_volume: 0.65,
                audio_output_id: "hp".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s2".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "Mic is still muted".into(),
                audio_output_id: "hp".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];
    let sounds = Arc::new(Mutex::new(Vec::<(String, f32)>::new()));
    let tts = Arc::new(Mutex::new((String::new(), String::new())));
    let sn_cb = Arc::clone(&sounds);
    let tt_cb = Arc::clone(&tts);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            play_sound_with_options: Some(Arc::new(move |oid, preset, path, vol| {
                sn_cb.lock().push((format!("{oid}:{preset}:{path}"), vol));
                Box::pin(async { Ok(()) })
            })),
            speak_tts_on_output: Some(Arc::new(move |text, _, _, _, _, oid| {
                *tt_cb.lock() = (text, oid);
                Ok(())
            })),
            ..Default::default()
        },
    );
    let res = eng
        .test_action_by_id("act-audio-route", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.steps.len(), 2);
    assert_eq!(res.steps[0].status, StepStatus::Ok);
    assert_eq!(res.steps[1].status, StepStatus::Ok);
    assert_eq!(sounds.lock()[0].0, "hp:double_beep:");
    assert!((sounds.lock()[0].1 - 0.65).abs() < 0.001);
    assert_eq!(*tts.lock(), ("Mic is still muted".into(), "hp".into()));
    eng.close().await.unwrap();
}

#[tokio::test]
async fn bot_repeat_sub_action() {
    let st = Store::open(":memory:").unwrap();
    st.set_global_var("dyn_count", "int", "2", false).unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-step".into(),
            name: "Beep Step".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "s1".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "step idx=%loopIndex% iter=%loopIteration% count=%loopCount%".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s2".into(),
                    kind: "if_else".into(),
                    enabled: true,
                    lhs: "%breakOnSecond%".into(),
                    operator: "eq".into(),
                    rhs: "true".into(),
                    then_sub_actions: vec![BotSubActionDef {
                        id: "s2b".into(),
                        kind: "if_else".into(),
                        enabled: true,
                        lhs: "%loopIteration%".into(),
                        operator: "eq".into(),
                        rhs: "2".into(),
                        then_sub_actions: vec![BotSubActionDef {
                            id: "sb".into(),
                            kind: "break".into(),
                            enabled: true,
                            ..Default::default()
                        }],
                        ..Default::default()
                    }],
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-disabled".into(),
            name: "Disabled".into(),
            enabled: false,
            ..Default::default()
        },
        BotActionDef {
            id: "act-count-hit".into(),
            name: "Cap Hit".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "ch1".into(),
                kind: "inc_var".into(),
                enabled: true,
                scope: "session".into(),
                key: "cap_hits".into(),
                delta: 1.0,
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-lit".into(),
            name: "Lit".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "r1".into(),
                    kind: "repeat".into(),
                    enabled: true,
                    repeat_count: "3".into(),
                    target_action_id: "act-step".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "r2".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "after-repeat".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-var".into(),
            name: "Var".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "rv1".into(),
                kind: "repeat".into(),
                enabled: true,
                repeat_count: "%global.dyn_count%".into(),
                target_action_id: "Beep Step".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-stop-break".into(),
            name: "Stop".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "rsb1".into(),
                    kind: "repeat".into(),
                    enabled: true,
                    repeat_count: "4".into(),
                    target_action_id: "act-step".into(),
                    stop_on_break: true,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "rsb2".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "still-runs-parent".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-ignore-break".into(),
            name: "Ignore".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "rib1".into(),
                kind: "repeat".into(),
                enabled: true,
                repeat_count: "3".into(),
                target_action_id: "act-step".into(),
                stop_on_break: false,
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-zero-invalid".into(),
            name: "Zero".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "rz1".into(),
                    kind: "repeat".into(),
                    enabled: true,
                    repeat_count: "0".into(),
                    target_action_id: "act-step".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "rz2".into(),
                    kind: "repeat".into(),
                    enabled: true,
                    repeat_count: "-5".into(),
                    target_action_id: "act-step".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "rz3".into(),
                    kind: "repeat".into(),
                    enabled: true,
                    repeat_count: "not-a-number".into(),
                    target_action_id: "act-step".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "rz4".into(),
                    kind: "repeat".into(),
                    enabled: true,
                    repeat_count: "2".into(),
                    target_action_id: "act-disabled".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-cap".into(),
            name: "Cap".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "rc1".into(),
                kind: "repeat".into(),
                enabled: true,
                repeat_count: "400".into(),
                target_action_id: "act-count-hit".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-self-repeat".into(),
            name: "Self".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "rself".into(),
                kind: "repeat".into(),
                enabled: true,
                repeat_count: "1".into(),
                target_action_id: "act-self-repeat".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-delay-repeat".into(),
            name: "Delay".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "rd".into(),
                kind: "repeat".into(),
                enabled: true,
                repeat_count: "3".into(),
                target_action_id: "act-step".into(),
                delay_ms: 250,
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    let chats = Arc::new(Mutex::new(Vec::<String>::new()));
    let logs = Arc::new(Mutex::new(Vec::<String>::new()));
    let ch_cb = Arc::clone(&chats);
    let l_cb = Arc::clone(&logs);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, t, _r, _a, _sa| {
                ch_cb.lock().push(t);
                Box::pin(async { Ok(()) })
            })),
            log: Some(Arc::new(move |m| l_cb.lock().push(m))),
            ..Default::default()
        },
    );

    eng.run_action_by_id("act-lit", None, true).await.unwrap();
    assert_eq!(
        *chats.lock(),
        vec![
            "step idx=0 iter=1 count=3",
            "step idx=1 iter=2 count=3",
            "step idx=2 iter=3 count=3",
            "after-repeat"
        ]
    );
    chats.lock().clear();

    eng.run_action_by_id("act-var", None, true).await.unwrap();
    assert_eq!(
        *chats.lock(),
        vec!["step idx=0 iter=1 count=2", "step idx=1 iter=2 count=2"]
    );
    chats.lock().clear();

    eng.run_action_by_id(
        "act-stop-break",
        Some(HashMap::from([("breakOnSecond".into(), "true".into())])),
        true,
    )
    .await
    .unwrap();
    assert_eq!(
        *chats.lock(),
        vec![
            "step idx=0 iter=1 count=4",
            "step idx=1 iter=2 count=4",
            "still-runs-parent"
        ]
    );
    chats.lock().clear();

    eng.run_action_by_id(
        "act-ignore-break",
        Some(HashMap::from([("breakOnSecond".into(), "true".into())])),
        true,
    )
    .await
    .unwrap();
    assert_eq!(
        *chats.lock(),
        vec![
            "step idx=0 iter=1 count=3",
            "step idx=1 iter=2 count=3",
            "step idx=2 iter=3 count=3"
        ]
    );
    chats.lock().clear();

    let rz = eng
        .test_action_by_id("act-zero-invalid", HashMap::new())
        .await
        .unwrap();
    assert_eq!(rz.steps.len(), 4);
    assert_eq!(rz.steps[0].status, StepStatus::Ok);
    assert_eq!(rz.steps[1].status, StepStatus::Ok);
    assert_eq!(rz.steps[2].status, StepStatus::Warning);
    assert_eq!(rz.steps[3].status, StepStatus::Warning);

    let start = tokio::time::Instant::now();
    let _ = tokio::time::timeout(
        Duration::from_millis(30),
        eng.test_action_by_id("act-delay-repeat", HashMap::new()),
    )
    .await;
    assert!(start.elapsed() < Duration::from_millis(200));
    assert_eq!(*chats.lock(), vec!["step idx=0 iter=1 count=3"]);

    eng.run_action_by_id("act-cap", None, true).await.unwrap();
    assert_eq!(
        st.get_global_var("cap_hits", true).unwrap().value,
        MAX_REPEAT_ITERATIONS.to_string()
    );
    assert!(logs.lock().iter().any(|l| l.contains(&format!(
        "Repeat capped at {MAX_REPEAT_ITERATIONS} runs (requested 400)"
    ))));

    eng.run_action_by_id("act-self-repeat", None, true)
        .await
        .unwrap();
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_session_var_lifecycle_and_reconciliation() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![
        BotVariableDef {
            name: "deaths".into(),
            scope: "session".into(),
            kind: "int".into(),
            default_value: "0".into(),
            ..Default::default()
        },
        BotVariableDef {
            name: "lifetime".into(),
            scope: "global".into(),
            kind: "int".into(),
            default_value: "100".into(),
            ..Default::default()
        },
    ];
    let now = Arc::new(Mutex::new(
        Utc.with_ymd_and_hms(2026, 12, 11, 20, 0, 0).unwrap(),
    ));
    let started_a = *now.lock() - chrono::Duration::minutes(15);
    let started_b = *now.lock() - chrono::Duration::minutes(5);
    let n_cb = Arc::clone(&now);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            ..Default::default()
        },
    );
    eng.set_now_func(Arc::new(move || *n_cb.lock()));
    eng.sync_config();

    st.set_global_var("lifetime", "int", "105", false).unwrap();
    st.set_global_var("deaths", "int", "7", true).unwrap();
    eng.on_stream_session_started(10, Some(started_a), "twitch:alice")
        .unwrap();
    assert_eq!(st.session_id(), 10);
    assert_eq!(st.session_started_at(), Some(started_a));
    assert_eq!(st.stream_last_live(), Some(*now.lock()));
    assert!(st.session_last_active().is_none());
    assert!(stream_identity_matches(
        &st.stream_identity(),
        "twitch",
        "alice"
    ));
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");
    assert_eq!(st.get_global_var("lifetime", false).unwrap().value, "105");

    st.set_global_var("deaths", "int", "4", true).unwrap();
    st.set_global_var("runtime_note", "string", "boss", true)
        .unwrap();
    *now.lock() += chrono::Duration::minutes(10);
    let cur_now = *now.lock();
    eng.on_stream_session_resumed(10, Some(started_a), "twitch:alice")
        .unwrap();
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "4");
    assert_eq!(
        st.get_global_var("runtime_note", true).unwrap().value,
        "boss"
    );

    eng.on_stream_session_resumed(10, Some(started_b), "twitch:alice")
        .unwrap();
    assert_eq!(st.session_id(), 10);
    assert_eq!(st.session_started_at(), Some(started_b));
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");
    assert!(st.get_global_var("runtime_note", true).is_none());

    st.set_global_var("deaths", "int", "8", true).unwrap();
    eng.on_stream_session_resumed(11, Some(started_b), "twitch:alice")
        .unwrap();
    assert_eq!(st.session_id(), 11);
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");

    st.set_global_var("deaths", "int", "9", true).unwrap();
    st.set_global_var("runtime_note", "string", "kept", true)
        .unwrap();
    eng.reconcile_session_vars(
        true,
        11,
        Some(started_b),
        Some(cur_now - chrono::Duration::minutes(5)),
        Duration::from_secs(3600),
    );
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "9");
    assert!(st.get_global_var("runtime_note", true).is_some());

    st.set_stream_last_live(Some(cur_now - chrono::Duration::minutes(2)))
        .unwrap();
    eng.reconcile_session_vars(
        true,
        11,
        Some(started_b),
        Some(cur_now - chrono::Duration::minutes(75)),
        Duration::from_secs(3600),
    );
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "9");

    eng.reconcile_session_vars(
        true,
        11,
        Some(started_a),
        Some(cur_now - chrono::Duration::minutes(5)),
        Duration::from_secs(3600),
    );
    assert_eq!(st.session_started_at(), Some(started_a));
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");
    assert!(st.get_global_var("runtime_note", true).is_none());

    st.set_global_var("deaths", "int", "6", true).unwrap();
    st.set_global_var("runtime_note", "string", "stale", true)
        .unwrap();
    st.set_stream_last_live(Some(cur_now - chrono::Duration::minutes(90)))
        .unwrap();
    eng.reconcile_session_vars(
        true,
        11,
        Some(started_a),
        Some(cur_now - chrono::Duration::minutes(90)),
        Duration::from_secs(3600),
    );
    assert_eq!(st.session_id(), 0);
    assert!(st.session_started_at().is_none());
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");

    st.set_global_var("deaths", "int", "12", true).unwrap();
    st.set_stream_last_live(Some(cur_now - chrono::Duration::minutes(3)))
        .unwrap();
    eng.reconcile_session_vars(
        true,
        15,
        Some(started_b),
        Some(cur_now - chrono::Duration::minutes(5)),
        Duration::from_secs(3600),
    );
    assert_eq!(st.session_id(), 15);
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");

    st.set_global_var("deaths", "int", "3", true).unwrap();
    st.set_stream_last_live(Some(cur_now - chrono::Duration::minutes(20)))
        .unwrap();
    eng.reconcile_session_vars(false, 0, None, None, Duration::from_secs(3600));
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "3");

    st.set_stream_identity("twitch:alice").unwrap();
    eng.on_stream_session_resumed(0, None, "twitch:bob")
        .unwrap();
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");

    st.set_session_id(0).unwrap();
    st.set_global_var("deaths", "int", "5", true).unwrap();
    eng.bind_stream_session(22, Some(started_b), "twitch:bob")
        .unwrap();
    assert_eq!(st.session_id(), 22);
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "5");

    st.set_stream_last_live(Some(cur_now - chrono::Duration::minutes(90)))
        .unwrap();
    st.set_session_last_active(Some(cur_now - chrono::Duration::minutes(90)))
        .unwrap();
    eng.reconcile_session_vars(false, 0, None, None, Duration::from_secs(3600));
    assert_eq!(st.get_global_var("deaths", true).unwrap().value, "0");
    assert!(st.stream_last_live().is_none());
    assert!(st.session_last_active().is_none());

    st.close().unwrap();
    assert!(eng.reset_session_vars_with_error().is_err());
    assert!(eng.touch_stream_activity(Some(cur_now)).is_err());
    eng.close().await.unwrap();
}
