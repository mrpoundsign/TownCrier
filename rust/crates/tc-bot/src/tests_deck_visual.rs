use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use base64::Engine as _;
use regex::Regex;
use serde_json::{json, Map, Value};
use tc_config::{default_config, BotActionDef, BotDeckVisualDef, BotSubActionDef};
use tokio::sync::Notify;

use crate::deck_visual::{
    default_bot_action_visual, render_bot_deck_tile_svg, DEFAULT_BOT_DECK_BG,
    DEFAULT_BOT_DECK_COLOR, DEFAULT_BOT_DECK_ICON,
};
use crate::engine::{Engine, HostBridge};
use crate::store::Store;
use crate::tests_obs_mock::MockObsServer;

fn decode_data_uri(uri: &str) -> String {
    let prefix = "data:image/svg+xml;base64,";
    let rest = uri.strip_prefix(prefix).expect("svg data URI prefix");
    let raw = BASE64_STANDARD.decode(rest).expect("base64 decode");
    String::from_utf8(raw).expect("utf8 svg")
}

#[test]
fn default_bot_action_visual_and_svg_renderer() {
    let def = default_bot_action_visual(&BotActionDef {
        id: "act-1".into(),
        name: "Unified Mic".into(),
        ..Default::default()
    });
    assert_eq!(def.title, "Unified Mic");
    assert_eq!(def.color, DEFAULT_BOT_DECK_COLOR);
    assert_eq!(def.background_color, DEFAULT_BOT_DECK_BG);
    assert_eq!(def.icon, DEFAULT_BOT_DECK_ICON);

    let svg = decode_data_uri(&def.image);
    assert!(!svg.contains(r#"<rect x="4""#));
    assert!(svg.contains(r#"<polygon points="45,56 87,22 101,58 52,70""#));
    assert!(svg.starts_with("<svg ") && svg.ends_with("</svg>"));

    let custom = render_bot_deck_tile_svg("mic_off", "#EF4444", "#EF4444", "MIC", "MUTED", 1);
    let custom_svg = decode_data_uri(&custom);
    assert!(
        custom_svg.contains(r##"<rect width="144" height="144" rx="14" ry="14" fill="#EF4444"/>"##)
    );
    assert!(custom_svg.contains(r##"fill="#F8FAFC">MUTED</text>"##));
    assert!(!custom_svg.contains(r##"fill="#1E293B""##));

    let rect_re = Regex::new(r"<rect\b[^>]*>").unwrap();
    for m in rect_re.find_iter(&custom_svg) {
        let s = m.as_str();
        assert!(s.contains("rx="), "rect missing rx: {s}");
        assert!(s.contains("ry="), "rect missing ry: {s}");
    }
}

#[tokio::test]
async fn deck_visual_sub_action_and_obs_muted_condition() {
    let st = Store::open(":memory:").unwrap();
    let mic_muted = Arc::new(AtomicBool::new(false));
    let m_cb = Arc::clone(&mic_muted);
    let srv = MockObsServer::start(Arc::new(move |req_type, req_data| {
        let mut resp = Map::new();
        match req_type {
            "GetInputList" => {
                resp.insert("inputs".into(), json!([{"inputName": "Mic/Aux"}]));
            }
            "GetInputMute" => {
                resp.insert(
                    "inputMuted".into(),
                    Value::Bool(m_cb.load(Ordering::SeqCst)),
                );
            }
            "SetInputMute" => {
                if let Some(v) = req_data.get("inputMuted").and_then(Value::as_bool) {
                    m_cb.store(v, Ordering::SeqCst);
                }
            }
            _ => {}
        }
        resp
    }))
    .await;

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-mic-btn".into(),
            name: "Unified Mic".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "s-cond".into(),
                kind: "if_else".into(),
                enabled: true,
                lhs: "%obs.muted(Mic/Aux)%".into(),
                operator: "eq".into(),
                rhs: "true".into(),
                then_sub_actions: vec![BotSubActionDef {
                    id: "s-red".into(),
                    kind: "deck_visual".into(),
                    enabled: true,
                    deck_visual: Some(BotDeckVisualDef {
                        title: "MIC %global.tag%".into(),
                        subtitle: "MUTED".into(),
                        color: "#EF4444".into(),
                        icon: "mic_off".into(),
                        state: 1,
                        ..Default::default()
                    }),
                    ..Default::default()
                }],
                else_sub_actions: vec![BotSubActionDef {
                    id: "s-green".into(),
                    kind: "deck_visual".into(),
                    enabled: true,
                    deck_visual: Some(BotDeckVisualDef {
                        title: "MIC".into(),
                        subtitle: "LIVE".into(),
                        color: "#22C55E".into(),
                        icon: "mic".into(),
                        state: 0,
                        ..Default::default()
                    }),
                    ..Default::default()
                }],
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-reset".into(),
            name: "Reset Mic Button".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "s-reset".into(),
                kind: "deck_visual".into(),
                enabled: true,
                target_action_id: "act-mic-btn".into(),
                deck_visual: Some(BotDeckVisualDef {
                    reset: true,
                    ..Default::default()
                }),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    st.set_global_var("tag", "string", "CH1", false).unwrap();

    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            ..Default::default()
        },
    );
    eng.obs_client()
        .connect(&srv.host(), srv.port(), "")
        .await
        .unwrap();

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    loop {
        if eng
            .obs_client()
            .resolve_input_mute("Mic/Aux")
            .await
            .is_some()
        {
            break;
        }
        assert!(
            tokio::time::Instant::now() < deadline,
            "timeout caching mute"
        );
        tokio::time::sleep(Duration::from_millis(10)).await;
    }

    eng.run_action_by_id("act-mic-btn", None, true)
        .await
        .unwrap();
    let vis = eng.action_visual("act-mic-btn").expect("vis set");
    assert_eq!(vis.color, "#22C55E");
    assert_eq!(vis.subtitle, "LIVE");
    assert_eq!(vis.icon, "mic");

    eng.obs_client()
        .set_input_mute("Mic/Aux", true)
        .await
        .unwrap();
    eng.run_action_by_id("act-mic-btn", None, true)
        .await
        .unwrap();
    let vis = eng.action_visual("act-mic-btn").expect("vis updated");
    assert_eq!(vis.color, "#EF4444");
    assert_eq!(vis.title, "MIC CH1");
    assert_eq!(vis.subtitle, "MUTED");
    assert_eq!(vis.state, 1);

    eng.run_action_by_id("act-reset", None, true).await.unwrap();
    assert!(eng.action_visual("act-mic-btn").is_none());
    eng.close().await.unwrap();
}

#[tokio::test]
async fn obs_streaming_and_recording_template_tokens() {
    let st = Store::open(":memory:").unwrap();
    let stream_active = Arc::new(AtomicBool::new(true));
    let record_active = Arc::new(AtomicBool::new(false));
    let s_cb = Arc::clone(&stream_active);
    let r_cb = Arc::clone(&record_active);

    let srv = MockObsServer::start(Arc::new(move |req_type, _req_data| {
        let mut resp = Map::new();
        match req_type {
            "GetStreamStatus" => {
                resp.insert(
                    "outputActive".into(),
                    Value::Bool(s_cb.load(Ordering::SeqCst)),
                );
            }
            "GetRecordStatus" => {
                resp.insert(
                    "outputActive".into(),
                    Value::Bool(r_cb.load(Ordering::SeqCst)),
                );
            }
            "ToggleStream" => {
                let next = !s_cb.load(Ordering::SeqCst);
                s_cb.store(next, Ordering::SeqCst);
                resp.insert("outputActive".into(), Value::Bool(next));
            }
            "ToggleRecord" => {
                let next = !r_cb.load(Ordering::SeqCst);
                r_cb.store(next, Ordering::SeqCst);
                resp.insert("outputActive".into(), Value::Bool(next));
            }
            _ => {}
        }
        resp
    }))
    .await;

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-stream-check".into(),
        name: "Check Stream Status".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "s1".into(),
            kind: "deck_visual".into(),
            enabled: true,
            deck_visual: Some(BotDeckVisualDef {
                title: "LIVE:%obs.streaming%".into(),
                subtitle: "REC:%obs.recording%".into(),
                ..Default::default()
            }),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let connected = Arc::new(Notify::new());
    let conn_cb = Arc::clone(&connected);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            on_obs_event: Some(Arc::new(move |ev| {
                if ev.event_type == "Connected" {
                    conn_cb.notify_one();
                }
            })),
            ..Default::default()
        },
    );

    eng.run_action_by_id("act-stream-check", None, true)
        .await
        .unwrap();
    let vis = eng.action_visual("act-stream-check").unwrap();
    assert_eq!(vis.title, "LIVE:false");
    assert_eq!(vis.subtitle, "REC:false");

    eng.obs_client()
        .connect(&srv.host(), srv.port(), "")
        .await
        .unwrap();
    tokio::time::timeout(Duration::from_secs(2), connected.notified())
        .await
        .expect("connected event");

    eng.run_action_by_id("act-stream-check", None, true)
        .await
        .unwrap();
    let vis = eng.action_visual("act-stream-check").unwrap();
    assert_eq!(vis.title, "LIVE:true");
    assert_eq!(vis.subtitle, "REC:false");

    eng.obs_client().toggle_stream().await.unwrap();
    eng.obs_client().toggle_record().await.unwrap();
    eng.run_action_by_id("act-stream-check", None, true)
        .await
        .unwrap();
    let vis = eng.action_visual("act-stream-check").unwrap();
    assert_eq!(vis.title, "LIVE:false");
    assert_eq!(vis.subtitle, "REC:true");
    eng.close().await.unwrap();
}
