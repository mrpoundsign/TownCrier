//! Unit tests mirroring `internal/app/tikfinity_outbound_test.go` (1) and
//! `internal/app/tiktok_likes_test.go` (2).

use std::sync::Arc;
use std::time::Duration;

use parking_lot::Mutex;
use tc_chat::{Event, EventKind};
use tc_config::{default_live_log_presets, Config, LiveLogPreset};
use tc_eventlog::{Manager as EventLogManager, QueryFilter, RetentionPolicy, SqliteBackend};
use tc_ws::OverlayStreamEvent;

use crate::test_helpers::{new_test_session, wait_until};
use crate::tiktok_likes::TikTokLikeTracker;

#[test]
fn tiktok_like_tracker_coalescing_max_hold_and_reset() {
    let total_updates = Arc::new(Mutex::new(Vec::<i32>::new()));
    let feed_entries = Arc::new(Mutex::new(Vec::<tc_eventlog::Entry>::new()));

    let tu = total_updates.clone();
    let fe = feed_entries.clone();
    let tracker = TikTokLikeTracker::new(
        Duration::from_millis(40),
        Duration::from_millis(90),
        Some(Arc::new(move |_ch, total| {
            tu.lock().push(total);
        })),
        Some(Arc::new(move |entry| {
            fe.lock().push(entry);
        })),
    );

    tracker.seed_room_likes("@creator", 1000);
    assert_eq!(tracker.snapshot(), ("creator".into(), 1000));

    tracker.record_like(
        &Event {
            platform: "tiktok".into(),
            channel: "creator".into(),
            kind: EventKind::Like,
            user_id: "u-1".into(),
            user_name: "tapper".into(),
            display_name: "Tapper".into(),
            avatar_url: "https://cdn.test/tapper.png".into(),
            count: 5,
            unit_amount: 1005.0,
            ..Default::default()
        },
        true,
    );
    std::thread::sleep(Duration::from_millis(15));
    tracker.record_like(
        &Event {
            platform: "tiktok".into(),
            channel: "creator".into(),
            kind: EventKind::Like,
            user_id: "u-1".into(),
            user_name: "tapper".into(),
            display_name: "Tapper".into(),
            count: 10,
            unit_amount: 1015.0,
            ..Default::default()
        },
        true,
    );

    assert!(wait_until(Duration::from_millis(600), || {
        feed_entries.lock().len() == 1
    }));

    let entry = feed_entries.lock()[0].clone();
    assert!(total_updates.lock().len() >= 3);
    assert_eq!(*total_updates.lock().last().unwrap(), 1015);
    assert_eq!(entry.kind, "like");
    assert_eq!(entry.platform, "tiktok");
    assert_eq!(entry.count, 15);
    assert_eq!(entry.raw_text, "Liked the stream (×15)");
    assert_eq!(entry.avatar_url, "https://cdn.test/tapper.png");
    assert!(!entry.is_paid_or_event);

    for i in 0..5 {
        tracker.record_like(
            &Event {
                platform: "tiktok".into(),
                channel: "creator".into(),
                kind: EventKind::Like,
                user_id: "u-2".into(),
                user_name: "rapid".into(),
                count: 3,
                unit_amount: (1018 + i * 3) as f64,
                ..Default::default()
            },
            true,
        );
        std::thread::sleep(Duration::from_millis(25));
    }
    assert!(wait_until(Duration::from_millis(600), || {
        feed_entries.lock().len() >= 2
    }));

    tracker.reset();
    assert_eq!(tracker.snapshot(), (String::new(), 0));
    tracker.close();
}

#[test]
fn tiktok_likes_overlay_only_and_filtering() {
    let mut cfg = Config::default();
    cfg.logging.enabled = true;
    cfg.websocket.chat_overlay_enabled = true;
    cfg.websocket.chat_overlay_show_tiktok_likes_counter = true;
    cfg.websocket.chat_overlay_show_tiktok_likes_feed = true;
    let mut presets = default_live_log_presets();
    presets.push(LiveLogPreset {
        id: "twitch-only".into(),
        name: "Twitch Only".into(),
        session_mode: "latest".into(),
        platform: "Twitch".into(),
        event_type: "All Events".into(),
        outcome: "All Statuses".into(),
        ..Default::default()
    });
    cfg.logging.live_logs = presets;

    let (s, _, _) = new_test_session(cfg);

    let backend = SqliteBackend::new(":memory:").unwrap();
    let mem_log = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(mem_log.clone()));

    let all_events = Arc::new(Mutex::new(Vec::<OverlayStreamEvent>::new()));
    let ae = all_events.clone();
    let unsub_all = s.subscribe_overlay_chat(
        "default-latest-session",
        Arc::new(move |ev| {
            ae.lock().push(ev);
        }),
    );

    let tw_events = Arc::new(Mutex::new(Vec::<OverlayStreamEvent>::new()));
    let te = tw_events.clone();
    let unsub_tw = s.subscribe_overlay_chat(
        "twitch-only",
        Arc::new(move |ev| {
            te.lock().push(ev);
        }),
    );

    s.inner
        .tiktok_likes
        .set_windows(Duration::from_millis(30), Duration::from_millis(60));
    s.inner.tiktok_likes.seed_room_likes("creator", 500);
    s.dispatch_event(&mut Event {
        id: "tt-like-a".into(),
        platform: "tiktok".into(),
        channel: "creator".into(),
        kind: EventKind::Like,
        user_id: "u10".into(),
        user_name: "heartfan".into(),
        display_name: "HeartFan".into(),
        count: 7,
        amount: 7.0,
        unit_amount: 507.0,
        currency: "likes".into(),
        ..Default::default()
    })
    .unwrap();
    s.dispatch_event(&mut Event {
        id: "tt-like-b".into(),
        platform: "tiktok".into(),
        channel: "creator".into(),
        kind: EventKind::Like,
        user_id: "u10".into(),
        user_name: "heartfan".into(),
        display_name: "HeartFan".into(),
        count: 8,
        amount: 8.0,
        unit_amount: 515.0,
        currency: "likes".into(),
        ..Default::default()
    })
    .unwrap();

    // Likes must NOT be persisted in the SQLite event log.
    let q = mem_log
        .query(&QueryFilter {
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert!(q.entries.is_empty());

    // Debounced overlay entry arrives on default-latest-session (not twitch-only).
    assert!(wait_until(Duration::from_secs(3), || {
        !all_events.lock().is_empty()
    }));
    assert!(tw_events.lock().is_empty());
    let (_, total) = s.inner.tiktok_likes.snapshot();
    assert_eq!(total, 515);

    unsub_all();
    unsub_tw();
    s.close();
}

#[tokio::test]
async fn send_platform_chat_tiktok_via_tikfinity() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.logging.enabled = false;
    cfg.bot.enabled = false;
    if let Some(tt) = cfg.platforms.get_mut("tiktok") {
        tt.enabled = false;
        tt.tikfinity_outbound_enabled = false;
    }
    let (s, _, _) = new_test_session(cfg);

    // Without TikTok / TikFinity outbound enabled, sending chat must fail closed.
    let err = s
        .send_platform_chat("tiktok", "", "hello chat", "", false, "")
        .await
        .unwrap_err();
    assert!(!err.is_empty());

    s.close();
}
