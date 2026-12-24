use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use chrono::{TimeZone, Utc};
use parking_lot::Mutex;
use tc_chat::{Event, EventKind};
use tc_config::{default_config, BotActionDef, BotCommandDef, BotSubActionDef, BotTimerDef};

use crate::engine::{Engine, HostBridge, PlatformActionRequest, PlatformActionResult};
use crate::error::BotError;
use crate::store::Store;
use crate::trace::StepStatus;

#[derive(Debug, Clone, PartialEq, Eq)]
struct RecordedSendChat {
    platform: String,
    text: String,
    as_announcement: bool,
    send_as: String,
}

async fn wait_until<F: Fn() -> bool>(cond: F) {
    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    loop {
        if cond() {
            return;
        }
        assert!(tokio::time::Instant::now() < deadline, "timed out waiting");
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
}

#[tokio::test]
async fn engine_send_chat_timer_connected_fallback_vs_command_origin() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.timers = vec![BotTimerDef {
        id: "tm-pp".into(),
        name: "Draw On Me!".into(),
        enabled: true,
        interval_seconds: 10,
        action_id: "act-pp".into(),
        ..Default::default()
    }];
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-pp".into(),
        name: "PixelParty".into(),
        enabled: true,
        trigger: "!pp".into(),
        match_mode: "exact".into(),
        action_id: "act-pp".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![BotActionDef {
        id: "act-pp".into(),
        name: "PixelParty".into(),
        enabled: true,
        queue_id: "concurrent".into(),
        sub_actions: vec![BotSubActionDef {
            id: "sa-1".into(),
            kind: "send_chat".into(),
            enabled: true,
            text: "Draw on my stream!".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let sends: Arc<Mutex<Vec<RecordedSendChat>>> = Arc::new(Mutex::new(Vec::new()));
    let s_cb = Arc::clone(&sends);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            connected_chat_platforms: Some(Arc::new(|| vec!["twitch".into(), "youtube".into()])),
            send_chat: Some(Arc::new(
                move |platform, _ch, text, _reply, as_ann, send_as| {
                    s_cb.lock().push(RecordedSendChat {
                        platform,
                        text,
                        as_announcement: as_ann,
                        send_as,
                    });
                    Box::pin(async { Ok(()) })
                },
            )),
            ..Default::default()
        },
    );

    let base = Utc.timestamp_opt(1_700_000_000, 0).unwrap();
    eng.evaluate_timers(base);
    eng.evaluate_timers(base + chrono::Duration::seconds(10));
    wait_until(|| sends.lock().len() == 2).await;

    assert_eq!(
        *sends.lock(),
        vec![
            RecordedSendChat {
                platform: "twitch".into(),
                text: "Draw on my stream!".into(),
                as_announcement: false,
                send_as: String::new(),
            },
            RecordedSendChat {
                platform: "youtube".into(),
                text: "Draw on my stream!".into(),
                as_announcement: false,
                send_as: String::new(),
            },
        ]
    );
    sends.lock().clear();

    eng.on_event(&Event {
        kind: EventKind::Message,
        platform: "twitch".into(),
        user_name: "viewer1".into(),
        text: "!pp".into(),
        ..Default::default()
    });
    wait_until(|| sends.lock().len() == 1).await;
    assert_eq!(
        *sends.lock(),
        vec![RecordedSendChat {
            platform: "twitch".into(),
            text: "Draw on my stream!".into(),
            as_announcement: false,
            send_as: String::new(),
        }]
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_send_chat_multi_select_and_platform_specific_options() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-multi".into(),
        name: "Multi Promo".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "sa-m".into(),
            kind: "send_chat".into(),
            enabled: true,
            platforms: vec!["kick".into(), "twitch".into()],
            text: "Hello chats!".into(),
            as_announcement: true,
            send_as: "broadcaster".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let fail_kick = Arc::new(AtomicBool::new(false));
    let fk_cb = Arc::clone(&fail_kick);
    let sends: Arc<Mutex<Vec<RecordedSendChat>>> = Arc::new(Mutex::new(Vec::new()));
    let s_cb = Arc::clone(&sends);
    let logs: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));
    let l_cb = Arc::clone(&logs);
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(
                move |platform, _ch, text, _reply, as_ann, send_as| {
                    s_cb.lock().push(RecordedSendChat {
                        platform: platform.clone(),
                        text,
                        as_announcement: as_ann,
                        send_as,
                    });
                    let should_fail = fk_cb.load(Ordering::SeqCst) && platform == "kick";
                    Box::pin(async move {
                        if should_fail {
                            Err(BotError::Bridge("kick offline".into()))
                        } else {
                            Ok(())
                        }
                    })
                },
            )),
            log: Some(Arc::new(move |msg| l_cb.lock().push(msg))),
            ..Default::default()
        },
    );

    let res = eng
        .test_action_by_id("act-multi", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(res.steps.len(), 1);
    assert_eq!(res.steps[0].status, StepStatus::Ok);
    assert!(res.steps[0].detail.contains("[twitch, kick]"));
    assert_eq!(
        *sends.lock(),
        vec![
            RecordedSendChat {
                platform: "twitch".into(),
                text: "Hello chats!".into(),
                as_announcement: true,
                send_as: "broadcaster".into(),
            },
            RecordedSendChat {
                platform: "kick".into(),
                text: "Hello chats!".into(),
                as_announcement: false,
                send_as: String::new(),
            },
        ]
    );
    sends.lock().clear();
    fail_kick.store(true, Ordering::SeqCst);

    let res = eng
        .test_action_by_id("act-multi", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.status, "error");
    assert_eq!(res.steps[0].status, StepStatus::Error);
    assert!(res.steps[0].detail.contains("kick: kick offline"));
    assert_eq!(sends.lock().len(), 2);
    assert!(!logs.lock().is_empty());
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_send_chat_no_connected_platforms_logs_skip() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-empty".into(),
        name: "Empty Send".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "sa-e".into(),
            kind: "send_chat".into(),
            enabled: true,
            text: "Anyone here?".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let logs: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));
    let l_cb = Arc::clone(&logs);
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            connected_chat_platforms: Some(Arc::new(Vec::new)),
            send_chat: Some(Arc::new(|_, _, _, _, _, _| {
                panic!("send_chat should not be called with no connected platforms");
            })),
            log: Some(Arc::new(move |msg| l_cb.lock().push(msg))),
            ..Default::default()
        },
    );

    let res = eng
        .test_action_by_id("act-empty", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(res.steps.len(), 1);
    assert_eq!(res.steps[0].status, StepStatus::Warning);
    assert!(res.steps[0]
        .detail
        .contains("no target or connected outbound chat platforms"));
    assert!(logs.lock().iter().any(|l| l.contains("Send Chat skipped")));
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_platform_action_announcement() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-ann".into(),
            name: "Announce Banner".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "sa-ann".into(),
                kind: "platform_action".into(),
                enabled: true,
                platform: "twitch".into(),
                operation: "announcement".into(),
                text: "Welcome %user%!".into(),
                announcement_color: "purple".into(),
                send_as: "broadcaster".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-ann-empty".into(),
            name: "Empty Announce".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "sa-ann-e".into(),
                kind: "platform_action".into(),
                enabled: true,
                platform: "twitch".into(),
                operation: "announcement".into(),
                text: "   ".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];

    let reqs: Arc<Mutex<Vec<PlatformActionRequest>>> = Arc::new(Mutex::new(Vec::new()));
    let r_cb = Arc::clone(&reqs);
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            platform_action: Some(Arc::new(move |req| {
                r_cb.lock().push(req);
                Box::pin(async { Ok(PlatformActionResult::default()) })
            })),
            ..Default::default()
        },
    );

    let mut input = HashMap::new();
    input.insert("user".into(), "Mookie".into());
    let res = eng.test_action_by_id("act-ann", input).await.unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(res.steps.len(), 1);
    assert_eq!(res.steps[0].status, StepStatus::Ok);
    assert!(res.steps[0].detail.contains("Announcement (purple)"));
    assert!(res.steps[0].detail.contains("Welcome Mookie!"));

    {
        let got = reqs.lock();
        assert_eq!(got.len(), 1);
        assert_eq!(got[0].platform, "twitch");
        assert_eq!(got[0].operation, "announcement");
        assert_eq!(got[0].text, "Welcome Mookie!");
        assert_eq!(got[0].color, "purple");
        assert_eq!(got[0].send_as, "broadcaster");
    }

    let res_empty = eng
        .test_action_by_id("act-ann-empty", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res_empty.status, "error");
    assert!(res_empty.steps[0]
        .detail
        .contains("announcement message text is required"));
    eng.close().await.unwrap();
}
