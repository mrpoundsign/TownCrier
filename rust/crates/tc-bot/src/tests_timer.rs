use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use chrono::{TimeZone, Utc};
use parking_lot::Mutex;
use tc_chat::{Event, EventKind};
use tc_config::{
    default_config, normalize_bot_automation_config, BotActionDef, BotAutomationConfig,
    BotCommandDef, BotSubActionDef, BotTimerDef,
};

use crate::engine::{Engine, HostBridge};
use crate::store::Store;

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
async fn engine_timer_min_gap_round_robin_and_immediate_user_commands() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.timer_min_gap_seconds = 100;
    cfg.bot.timers = vec![
        BotTimerDef {
            id: "tm-a".into(),
            name: "Timer A".into(),
            enabled: true,
            interval_seconds: 300,
            action_id: "act-a".into(),
            ..Default::default()
        },
        BotTimerDef {
            id: "tm-b".into(),
            name: "Timer B".into(),
            enabled: true,
            interval_seconds: 300,
            action_id: "act-b".into(),
            ..Default::default()
        },
        BotTimerDef {
            id: "tm-c".into(),
            name: "Timer C".into(),
            enabled: true,
            interval_seconds: 300,
            action_id: "act-c".into(),
            ..Default::default()
        },
    ];
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-a".into(),
        name: "Cmd A".into(),
        enabled: true,
        trigger: "!discord".into(),
        match_mode: "exact".into(),
        action_id: "act-a".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-a".into(),
            name: "Act A".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "sa-a".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "A".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-b".into(),
            name: "Act B".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "sa-b".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "B".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-c".into(),
            name: "Act C".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "sa-c".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "C".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];

    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&sent);
    let base = Utc.timestamp_opt(1_700_000_000, 0).unwrap();
    let cur_now = Arc::new(Mutex::new(base));
    let n_cb = Arc::clone(&cur_now);
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, text, _r, _a, _sa| {
                s_cb.lock().push(text);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.set_now_func(Arc::new(move || *n_cb.lock()));

    eng.evaluate_timers(base);
    eng.evaluate_timers(base + chrono::Duration::seconds(300));
    wait_until(|| sent.lock().len() == 1).await;

    *cur_now.lock() = base + chrono::Duration::seconds(350);
    eng.evaluate_timers(base + chrono::Duration::seconds(350));
    let consumed = eng.on_event(&Event {
        kind: EventKind::Message,
        platform: "twitch".into(),
        user_name: "viewer1".into(),
        text: "!discord".into(),
        ..Default::default()
    });
    assert!(!consumed);
    wait_until(|| sent.lock().len() == 2).await;

    for (sec, want_len) in [(400, 3), (500, 4), (600, 5), (700, 6), (800, 7)] {
        eng.evaluate_timers(base + chrono::Duration::seconds(sec));
        wait_until(|| sent.lock().len() == want_len).await;
    }

    assert_eq!(*sent.lock(), vec!["A", "A", "B", "C", "A", "B", "C"]);
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_timer_initial_delay_and_live_only_anchor() {
    let st = Store::open(":memory:").unwrap();
    let live = Arc::new(AtomicBool::new(false));
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.timers = vec![BotTimerDef {
        id: "tm-init".into(),
        name: "Staggered Promo".into(),
        enabled: true,
        interval_seconds: 300,
        initial_delay_seconds: 60,
        live_only: true,
        action_id: "act-promo".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![BotActionDef {
        id: "act-promo".into(),
        name: "Promo".into(),
        enabled: true,
        queue_id: "concurrent".into(),
        sub_actions: vec![BotSubActionDef {
            id: "sa-p".into(),
            kind: "send_chat".into(),
            enabled: true,
            platform: "twitch".into(),
            text: "promo".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let fired = Arc::new(Mutex::new(0usize));
    let f_cb = Arc::clone(&fired);
    let l_cb = Arc::clone(&live);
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

    let base = Utc.timestamp_opt(1_700_000_000, 0).unwrap();
    eng.evaluate_timers(base);
    eng.evaluate_timers(base + chrono::Duration::seconds(1200));

    live.store(true, Ordering::SeqCst);
    eng.evaluate_timers(base + chrono::Duration::seconds(1200));
    eng.evaluate_timers(base + chrono::Duration::seconds(1259));
    tokio::time::sleep(Duration::from_millis(30)).await;
    assert_eq!(*fired.lock(), 0);

    eng.evaluate_timers(base + chrono::Duration::seconds(1260));
    wait_until(|| *fired.lock() == 1).await;

    eng.evaluate_timers(base + chrono::Duration::seconds(1320));
    eng.evaluate_timers(base + chrono::Duration::seconds(1559));
    tokio::time::sleep(Duration::from_millis(30)).await;
    assert_eq!(*fired.lock(), 1);

    eng.evaluate_timers(base + chrono::Duration::seconds(1560));
    wait_until(|| *fired.lock() == 2).await;
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_timer_reset_on_manual_run() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.timer_min_gap_seconds = 60;
    cfg.bot.timers = vec![
        BotTimerDef {
            id: "tm-reset".into(),
            name: "Discord".into(),
            enabled: true,
            interval_seconds: 300,
            reset_on_manual_run: true,
            action_id: "act-discord".into(),
            ..Default::default()
        },
        BotTimerDef {
            id: "tm-keep".into(),
            name: "Merch".into(),
            enabled: true,
            interval_seconds: 300,
            reset_on_manual_run: false,
            action_id: "act-merch".into(),
            ..Default::default()
        },
    ];
    cfg.bot.commands = vec![
        BotCommandDef {
            id: "cmd-discord".into(),
            name: "Discord".into(),
            enabled: true,
            trigger: "!discord".into(),
            match_mode: "exact".into(),
            action_id: "act-discord".into(),
            ..Default::default()
        },
        BotCommandDef {
            id: "cmd-merch".into(),
            name: "Merch".into(),
            enabled: true,
            trigger: "!merch".into(),
            match_mode: "exact".into(),
            action_id: "act-merch".into(),
            ..Default::default()
        },
    ];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-discord".into(),
            name: "Discord".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "sa-d".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "discord".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-merch".into(),
            name: "Merch".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "sa-m".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "merch".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];

    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&sent);
    let base = Utc.timestamp_opt(1_700_000_000, 0).unwrap();
    let cur_now = Arc::new(Mutex::new(base));
    let n_cb = Arc::clone(&cur_now);
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, text, _r, _a, _sa| {
                s_cb.lock().push(text);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.set_now_func(Arc::new(move || *n_cb.lock()));

    eng.evaluate_timers(base);
    *cur_now.lock() = base + chrono::Duration::seconds(200);
    let _ = eng
        .test_action_by_id("act-discord", HashMap::new())
        .await
        .unwrap();

    *cur_now.lock() = base + chrono::Duration::seconds(250);
    eng.on_event(&Event {
        kind: EventKind::Message,
        platform: "twitch".into(),
        user_name: "u1".into(),
        text: "!discord".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        kind: EventKind::Message,
        platform: "twitch".into(),
        user_name: "u1".into(),
        text: "!merch".into(),
        ..Default::default()
    });
    wait_until(|| sent.lock().len() == 3).await;
    sent.lock().clear();

    eng.evaluate_timers(base + chrono::Duration::seconds(300));
    wait_until(|| sent.lock().len() == 1).await;
    assert_eq!(*sent.lock(), vec!["merch"]);

    eng.evaluate_timers(base + chrono::Duration::seconds(549));
    tokio::time::sleep(Duration::from_millis(30)).await;
    assert_eq!(*sent.lock(), vec!["merch"]);

    eng.evaluate_timers(base + chrono::Duration::seconds(550));
    wait_until(|| sent.lock().len() == 2).await;
    assert_eq!(*sent.lock(), vec!["merch", "discord"]);
    eng.close().await.unwrap();
}

#[tokio::test]
async fn engine_timer_ignore_min_gap() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.timer_min_gap_seconds = 100;
    cfg.bot.timers = vec![
        BotTimerDef {
            id: "tm-a".into(),
            name: "Timer A".into(),
            enabled: true,
            interval_seconds: 300,
            action_id: "act-a".into(),
            ..Default::default()
        },
        BotTimerDef {
            id: "tm-b".into(),
            name: "Timer B".into(),
            enabled: true,
            interval_seconds: 300,
            action_id: "act-b".into(),
            ..Default::default()
        },
        BotTimerDef {
            id: "tm-x".into(),
            name: "Fast Sync X".into(),
            enabled: true,
            interval_seconds: 55,
            ignore_min_gap: true,
            action_id: "act-x".into(),
            ..Default::default()
        },
    ];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-a".into(),
            name: "Act A".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "sa-a".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "A".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-b".into(),
            name: "Act B".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "sa-b".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "B".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-x".into(),
            name: "Act X".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "sa-x".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "X".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];

    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&sent);
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, text, _r, _a, _sa| {
                s_cb.lock().push(text);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );

    let base = Utc.timestamp_opt(1_700_000_000, 0).unwrap();
    eng.evaluate_timers(base);
    eng.evaluate_timers(base + chrono::Duration::seconds(300));
    wait_until(|| sent.lock().len() == 2).await;
    {
        let mut v = sent.lock().clone();
        v.sort();
        assert_eq!(v, vec!["A", "X"]);
    }
    sent.lock().clear();

    eng.evaluate_timers(base + chrono::Duration::seconds(355));
    wait_until(|| sent.lock().len() == 1).await;
    assert_eq!(*sent.lock(), vec!["X"]);
    sent.lock().clear();

    eng.evaluate_timers(base + chrono::Duration::seconds(399));
    tokio::time::sleep(Duration::from_millis(30)).await;
    assert!(sent.lock().is_empty());

    eng.evaluate_timers(base + chrono::Duration::seconds(400));
    wait_until(|| sent.lock().len() == 1).await;
    assert_eq!(*sent.lock(), vec!["B"]);
    eng.close().await.unwrap();
}

#[test]
fn normalize_bot_automation_config_timer_bounds() {
    let mut b = BotAutomationConfig {
        timer_min_gap_seconds: -10,
        timers: vec![BotTimerDef {
            id: "tm1".into(),
            interval_seconds: 60,
            initial_delay_seconds: -5,
            min_chat_lines: -3,
            ..Default::default()
        }],
        ..Default::default()
    };
    normalize_bot_automation_config(&mut b);
    assert_eq!(b.timer_min_gap_seconds, 0);
    assert_eq!(b.timers[0].initial_delay_seconds, 0);
    assert_eq!(b.timers[0].min_chat_lines, 0);
}
