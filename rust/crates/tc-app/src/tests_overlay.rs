//! Unit tests mirroring `internal/app/overlay_race_test.go` (1) and
//! `internal/app/overlay_visibility_test.go` (1).

use std::collections::HashMap;
use std::sync::atomic::{AtomicI32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use chrono::Utc;
use tc_chat::{Event, EventKind};
use tc_config::{BotActionDef, BotSubActionDef, Config};
use tc_eventlog::{Manager as EventLogManager, RetentionPolicy, SqliteBackend};
use tc_ws::parse_unified_layout;

use crate::test_helpers::new_test_session;

#[tokio::test]
async fn overlay_likes_config_and_close_race() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.logging.enabled = true;
    cfg.websocket.chat_overlay_enabled = true;
    cfg.websocket.tts_overlay_enabled = true;
    cfg.websocket.chat_overlay_show_tiktok_likes_counter = true;
    cfg.websocket.chat_overlay_show_tiktok_likes_feed = true;

    let (s, _, _) = new_test_session(cfg);
    let backend = SqliteBackend::new(":memory:").unwrap();
    let log_mgr = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(log_mgr));
    s.start().unwrap();

    let s1 = s.clone();
    let t1 = std::thread::spawn(move || {
        for i in 0..30 {
            s1.inner
                .tiktok_likes
                .seed_room_likes("@creator", 500 + i * 10);
            let _ = s1.dispatch_event(&mut Event {
                id: format!("tt-like-{i}"),
                platform: "tiktok".into(),
                channel: "creator".into(),
                kind: EventKind::Like,
                user_id: format!("u-{}", i % 4),
                user_name: format!("user{}", i % 4),
                display_name: format!("User {}", i % 4),
                avatar_url: "https://cdn.test/avatar.png".into(),
                count: 5,
                unit_amount: (510 + i * 10) as f64,
                timestamp: Utc::now(),
                ..Default::default()
            });
            if i % 10 == 0 {
                s1.inner.tiktok_likes.reset();
            }
        }
    });

    let s2 = s.clone();
    let t2 = std::thread::spawn(move || {
        for i in 0..25 {
            let _ = s2.dispatch_event(&mut Event {
                id: format!("tw-msg-{i}"),
                platform: "twitch".into(),
                channel: "streamer".into(),
                kind: EventKind::Message,
                user_id: format!("tw-{}", i % 3),
                user_name: format!("chatter{}", i % 3),
                display_name: format!("Chatter {}", i % 3),
                user_color: "#38BDF8".into(),
                text: format!("hello {i}"),
                timestamp: Utc::now(),
                ..Default::default()
            });
        }
    });

    let s3 = s.clone();
    let t3 = std::thread::spawn(move || {
        for _ in 0..20 {
            let _ = s3.query_overlay_chat("", 25);
        }
    });

    let s4 = s.clone();
    let t4 = std::thread::spawn(move || {
        for _ in 0..15 {
            let unsub = s4.subscribe_overlay_chat("", Arc::new(|_| {}));
            std::thread::sleep(Duration::from_millis(2));
            unsub();
        }
    });

    let s5 = s.clone();
    let t5 = std::thread::spawn(move || {
        for i in 0..15 {
            let _ = s5.save_overlay_style(
                &format!(".msg {{ border-radius: {}px; }}", 8 + i % 6),
                &format!(r#"{{"fontScale":{}}}"#, 100 + i),
            );
        }
    });

    t1.join().unwrap();
    t2.join().unwrap();
    t3.join().unwrap();
    t4.join().unwrap();
    t5.join().unwrap();

    s.close();
}

#[tokio::test]
async fn overlay_object_visibility_and_bot_integration() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.logging.enabled = true;
    cfg.voice_subtitles.enabled = false;
    cfg.websocket.overlay_mode = "unified".into();
    cfg.websocket.tts_overlay_enabled = true;
    cfg.websocket.chat_overlay_enabled = false;
    cfg.websocket.subtitles_overlay_enabled = false;
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-hide-tts".into(),
        name: "Hide Now Speaking".into(),
        enabled: true,
        queue_id: "concurrent".into(),
        sub_actions: vec![BotSubActionDef {
            id: "sa-1".into(),
            kind: "overlay_visibility".into(),
            enabled: true,
            target: "tts".into(),
            mode: "hide".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let (s, _, _) = new_test_session(cfg);
    let layout_changed = Arc::new(AtomicI32::new(0));
    let lc = layout_changed.clone();
    s.set_on_overlay_layout_changed(Some(Arc::new(move || {
        lc.fetch_add(1, Ordering::SeqCst);
    })));

    assert_eq!(s.is_overlay_object_visible("tts"), (true, true));
    assert_eq!(s.is_overlay_object_visible("chat"), (false, true));

    assert!(!s.set_overlay_object_visible("tts", "hide").unwrap());
    assert_eq!(layout_changed.load(Ordering::SeqCst), 1);

    let snap = s.config_snapshot();
    assert!(snap.websocket.tts_overlay_enabled);
    let layout = parse_unified_layout(&snap.websocket.unified_layout_json, &[]);
    assert!(!layout["tts"].visible);
    assert_eq!(s.is_overlay_object_visible("tts"), (false, true));

    assert!(s
        .set_overlay_object_visible("Now Speaking", "show")
        .unwrap());
    assert!(s.set_overlay_object_visible("chat", "show").unwrap());
    let snap = s.config_snapshot();
    assert!(snap.websocket.chat_overlay_enabled);
    let layout = parse_unified_layout(&snap.websocket.unified_layout_json, &[]);
    assert!(layout["chat"].visible);

    let err = s
        .set_overlay_object_visible("subtitles", "show")
        .unwrap_err();
    assert!(err.contains("Voice Subtitles"));

    s.update_config(|c| {
        c.voice_subtitles.enabled = true;
        c.voice_detection.enabled = Some(false);
    })
    .unwrap();
    let err = s
        .set_overlay_object_visible("subtitles", "show")
        .unwrap_err();
    assert!(err.contains("Voice Detection"));

    const PLUGIN_KEY: &str = "plugin:com.example.dj:now_playing";
    s.update_config(|c| {
        c.websocket.unified_layout_json =
            r#"{"plugin:com.example.dj:now_playing":{"x":10,"y":10,"w":30,"h":20,"z":4,"scale":100,"visible":true}}"#
                .into();
    })
    .unwrap();
    assert!(!s.set_overlay_object_visible(PLUGIN_KEY, "hide").unwrap());
    assert_eq!(s.is_overlay_object_visible(PLUGIN_KEY), (false, true));
    assert!(s.set_overlay_object_visible(PLUGIN_KEY, "toggle").unwrap());

    assert!(s
        .set_overlay_object_visible("does_not_exist", "toggle")
        .is_err());
    assert!(s
        .set_overlay_object_visible("plugin:garbage", "show")
        .is_err());
    assert!(!s
        .config_snapshot()
        .websocket
        .unified_layout_json
        .contains("plugin:garbage"));
    assert!(s.set_overlay_object_visible("tts", "invalid_mode").is_err());

    let prev_changes = layout_changed.load(Ordering::SeqCst);
    assert!(s.set_overlay_object_visible("tts", "show").unwrap());
    assert_eq!(layout_changed.load(Ordering::SeqCst), prev_changes);

    if let Some(bot) = s.bot_engine() {
        let res = bot
            .test_action_by_id("act-hide-tts", HashMap::new())
            .await
            .unwrap();
        assert_eq!(res.steps.len(), 1);
        assert!(res.steps[0].detail.contains("visible=false"));
        assert_eq!(s.is_overlay_object_visible("tts"), (false, true));
    }

    s.close();
}
