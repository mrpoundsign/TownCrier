use std::collections::HashSet;
use std::sync::{Arc, Barrier};

use chrono::{Duration, TimeZone, Utc};
use parking_lot::Mutex;
use tc_config::{Config, ViewerConfig, OVERRIDE_MODE_OFF, OVERRIDE_MODE_ON};

use crate::event::{Event, EventKind};
use crate::router::Router;

#[test]
fn router_voice_resolution_hierarchy() {
    let router = Router::new();
    let mut cfg = Config::default();
    cfg.global_chat_rules.default_voice = "af_bella".into();

    if let Some(p) = cfg.platforms.get_mut("twitch") {
        p.overrides.override_rules = true;
        p.overrides.default_voice = "am_adam".into();
    }

    let ev_global = Event {
        platform: "youtube".into(),
        kind: EventKind::Message,
        text: "hi".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_global), Some(&cfg)).voice_id,
        "af_bella"
    );

    let ev_twitch = Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        text: "hi".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_twitch), Some(&cfg)).voice_id,
        "am_adam"
    );

    let ev_custom = Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        voice_override: "bf_emma".into(),
        text: "hi".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_custom), Some(&cfg)).voice_id,
        "bf_emma"
    );

    cfg.viewers.insert(
        "twitch:vip1".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "vip1".into(),
            voice: "bm_george".into(),
            ..Default::default()
        },
    );
    let ev_viewer = Event {
        platform: "twitch".into(),
        user_id: "vip1".into(),
        voice_override: "bf_emma".into(),
        kind: EventKind::Message,
        text: "hi".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_viewer), Some(&cfg)).voice_id,
        "bm_george"
    );
}

#[test]
fn router_voice_resolution_case_insensitive() {
    let router = Router::new();
    let mut cfg = Config::default();
    cfg.viewers.insert(
        "twitch:mrpoundsign".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "MrPoundSign".into(),
            voice: "am_adam".into(),
            ..Default::default()
        },
    );

    let ev = Event {
        platform: "twitch".into(),
        user_id: "mrpoundsign".into(),
        user_name: "MrPoundSign".into(),
        kind: EventKind::Message,
        text: "test voice".into(),
        ..Default::default()
    };
    assert_eq!(router.resolve(Some(&ev), Some(&cfg)).voice_id, "am_adam");

    let ev_upper = Event {
        platform: "twitch".into(),
        user_id: "MRPOUNDSIGN".into(),
        user_name: "mrpoundsign".into(),
        kind: EventKind::Message,
        text: "test voice".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_upper), Some(&cfg)).voice_id,
        "am_adam"
    );
}

#[test]
fn router_speed_resolution() {
    let router = Router::new();
    let mut cfg = Config::default();
    cfg.global_chat_rules.default_speed = 1.2;

    let ev = Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        text: "hi".into(),
        ..Default::default()
    };
    assert_eq!(router.resolve(Some(&ev), Some(&cfg)).speed, 1.2);

    cfg.viewers.insert(
        "twitch:default_user".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "default_user".into(),
            voice: "af_sarah".into(),
            speed: 1.0,
            ..Default::default()
        },
    );
    let ev_default = Event {
        platform: "twitch".into(),
        user_id: "default_user".into(),
        kind: EventKind::Message,
        text: "hi".into(),
        ..Default::default()
    };
    assert_eq!(router.resolve(Some(&ev_default), Some(&cfg)).speed, 1.2);

    cfg.viewers.insert(
        "twitch:fast_user".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "fast_user".into(),
            speed: 1.25,
            ..Default::default()
        },
    );
    let ev_fast = Event {
        platform: "twitch".into(),
        user_id: "fast_user".into(),
        kind: EventKind::Message,
        text: "hi".into(),
        ..Default::default()
    };
    let s = router.resolve(Some(&ev_fast), Some(&cfg)).speed;
    assert!((s - 1.5).abs() < 0.001, "got {s}");

    if let Some(p) = cfg.platforms.get_mut("twitch") {
        p.overrides.override_rules = true;
        p.overrides.default_speed = 1.1;
    }
    assert_eq!(router.resolve(Some(&ev), Some(&cfg)).speed, 1.1);
    let s2 = router.resolve(Some(&ev_fast), Some(&cfg)).speed;
    assert!((s2 - 1.375).abs() < 0.001, "got {s2}");
}

#[test]
fn router_text_formatting() {
    let router = Router::new();
    let mut cfg = Config::default();
    cfg.global_chat_rules.speak_names = true;

    let mut ev = Event {
        platform: "twitch".into(),
        user_name: "bob".into(),
        display_name: "BobTheStreamer".into(),
        kind: EventKind::Message,
        text: "hello world".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev), Some(&cfg)).text,
        "Bob The Streamer says: hello world"
    );

    cfg.global_chat_rules.naturalize_names = false;
    router.reset_speaker();
    assert_eq!(
        router.resolve(Some(&ev), Some(&cfg)).text,
        "BobTheStreamer says: hello world"
    );
    cfg.global_chat_rules.naturalize_names = true;
    router.reset_speaker();

    cfg.viewers.insert(
        "twitch:bob_id".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "bob_id".into(),
            nickname: "Bobby".into(),
            ..Default::default()
        },
    );
    ev.user_id = "bob_id".into();
    assert_eq!(
        router.resolve(Some(&ev), Some(&cfg)).text,
        "Bobby says: hello world"
    );

    cfg.global_chat_rules.speak_names = false;
    assert_eq!(router.resolve(Some(&ev), Some(&cfg)).text, "hello world");

    cfg.global_chat_rules.speak_platform_name = true;
    assert_eq!(
        router.resolve(Some(&ev), Some(&cfg)).text,
        "twitch, hello world"
    );

    cfg.global_chat_rules.speak_names = true;
    cfg.global_chat_rules.speak_platform_name = false;
    let yt_ev = Event {
        platform: "youtube".into(),
        user_name: "@mrpoundsign".into(),
        display_name: "@mrpoundsign".into(),
        kind: EventKind::Message,
        text: "testing youtube handle".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&yt_ev), Some(&cfg)).text,
        "mrpoundsign says: testing youtube handle"
    );

    if let Some(yt_cfg) = cfg.platforms.get_mut("youtube") {
        yt_cfg.overrides.speak_names_mode = OVERRIDE_MODE_OFF.into();
        yt_cfg.overrides.speak_platform_name_mode = OVERRIDE_MODE_ON.into();
    }
    assert_eq!(
        router.resolve(Some(&yt_ev), Some(&cfg)).text,
        "youtube, testing youtube handle"
    );
}

#[test]
fn router_notification_events() {
    let router = Router::new();
    let cfg = Config::default();

    let ev_sub = Event {
        platform: "twitch".into(),
        user_name: "alice".into(),
        kind: EventKind::Sub,
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_sub), Some(&cfg)).text,
        "alice just subscribed!"
    );

    let ev_resub = Event {
        platform: "twitch".into(),
        user_name: "charlie".into(),
        kind: EventKind::Resub,
        months: 6,
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_resub), Some(&cfg)).text,
        "charlie resubscribed for 6 months!"
    );

    let ev_cheer = Event {
        platform: "twitch".into(),
        user_name: "dan".into(),
        kind: EventKind::Cheer,
        amount: 500.0,
        text: "hype train!".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_cheer), Some(&cfg)).text,
        "dan cheered 500 bits: hype train!"
    );

    let ev_streak = Event {
        platform: "twitch".into(),
        user_name: "wifestreamer".into(),
        kind: EventKind::WatchStreak,
        count: 5,
        amount: 450.0,
        text: "Five in a row!".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_streak), Some(&cfg)).text,
        "wifestreamer is on a 5 stream watch streak! Five in a row!"
    );

    let ev_gift_redemp = Event {
        platform: "youtube".into(),
        user_name: "lucky".into(),
        kind: EventKind::GiftRedemption,
        recipient: "gifter123".into(),
        ..Default::default()
    };
    assert_eq!(
        router.resolve(Some(&ev_gift_redemp), Some(&cfg)).text,
        "lucky received a gift membership from gifter123!"
    );
}

#[test]
fn router_coalesce_consecutive_messages() {
    let router = Router::new();
    let now = Arc::new(Mutex::new(
        Utc.with_ymd_and_hms(2026, 11, 9, 12, 0, 0).unwrap(),
    ));
    let now_clone = Arc::clone(&now);
    router.set_clock(Some(Arc::new(move || *now_clone.lock())));

    let mut cfg = Config::default();
    cfg.global_chat_rules.speak_names = true;
    cfg.global_chat_rules.speak_platform_name = true;
    cfg.global_chat_rules.coalesce_consecutive_seconds = 20;

    let msg1 = Event {
        platform: "twitch".into(),
        user_id: "u-alice".into(),
        user_name: "alice".into(),
        kind: EventKind::Message,
        text: "hey everyone!".into(),
        ..Default::default()
    };
    let res1 = router.resolve(Some(&msg1), Some(&cfg));
    assert!(!res1.coalesced);
    assert_eq!(res1.text, "twitch, alice says: hey everyone!");

    *now.lock() += Duration::seconds(5);
    let msg2 = Event {
        platform: "twitch".into(),
        user_id: "u-alice".into(),
        user_name: "alice".into(),
        kind: EventKind::Message,
        text: "how is the stream going?".into(),
        ..Default::default()
    };
    let res2 = router.resolve(Some(&msg2), Some(&cfg));
    assert!(res2.coalesced);
    assert_eq!(res2.text, "how is the stream going?");

    *now.lock() += Duration::seconds(25);
    let msg3 = Event {
        platform: "twitch".into(),
        user_id: "u-alice".into(),
        user_name: "alice".into(),
        kind: EventKind::Message,
        text: "i am back!".into(),
        ..Default::default()
    };
    let res3 = router.resolve(Some(&msg3), Some(&cfg));
    assert!(!res3.coalesced);
    assert_eq!(res3.text, "twitch, alice says: i am back!");

    *now.lock() += Duration::seconds(15);
    router.touch_speaker(Some(&msg3));
    *now.lock() += Duration::seconds(10);
    let msg4 = Event {
        platform: "twitch".into(),
        user_id: "u-alice".into(),
        user_name: "alice".into(),
        kind: EventKind::Message,
        text: "still within touched window".into(),
        ..Default::default()
    };
    let res4 = router.resolve(Some(&msg4), Some(&cfg));
    assert!(res4.coalesced);
    assert_eq!(res4.text, "still within touched window");

    *now.lock() += Duration::seconds(2);
    let bob_msg = Event {
        platform: "twitch".into(),
        user_id: "u-bob".into(),
        user_name: "bob".into(),
        kind: EventKind::Message,
        text: "hi alice".into(),
        ..Default::default()
    };
    let res_bob = router.resolve(Some(&bob_msg), Some(&cfg));
    assert!(!res_bob.coalesced);
    assert_eq!(res_bob.text, "twitch, bob says: hi alice");

    *now.lock() += Duration::seconds(2);
    let res5 = router.resolve(Some(&msg2), Some(&cfg));
    assert!(!res5.coalesced);
    assert_eq!(res5.text, "twitch, alice says: how is the stream going?");

    *now.lock() += Duration::seconds(2);
    let sub_ev = Event {
        platform: "twitch".into(),
        user_id: "u-charlie".into(),
        user_name: "charlie".into(),
        kind: EventKind::Sub,
        ..Default::default()
    };
    let _ = router.resolve(Some(&sub_ev), Some(&cfg));

    *now.lock() += Duration::seconds(2);
    assert!(!router.resolve(Some(&msg2), Some(&cfg)).coalesced);

    *now.lock() += Duration::seconds(2);
    router.reset_speaker();
    assert!(!router.resolve(Some(&msg2), Some(&cfg)).coalesced);

    router.reset_speaker();
    let preview = router.resolve_with_options(Some(&msg1), Some(&cfg), false);
    assert!(!preview.coalesced);
    let second_no_commit = router.resolve_with_options(Some(&msg2), Some(&cfg), false);
    assert!(!second_no_commit.coalesced);
    router.record_spoken(Some(&msg1), Some(&cfg));
    *now.lock() += Duration::seconds(3);
    let after_commit = router.resolve_with_options(Some(&msg2), Some(&cfg), false);
    assert!(after_commit.coalesced);
    assert_eq!(after_commit.text, "how is the stream going?");
}

#[test]
fn router_outgoing_raid_formatting() {
    let router = Router::new();
    let ev = Event {
        platform: "twitch".into(),
        channel: "mrpoundsign".into(),
        kind: EventKind::OutgoingRaid,
        user_id: "9001".into(),
        user_name: "peeper49".into(),
        display_name: "Peeper49".into(),
        count: 4,
        text: "raided Peeper49 with 4 viewers!".into(),
        ..Default::default()
    };

    let cfg = Config::default();
    assert_eq!(
        router.resolve(Some(&ev), Some(&cfg)).text,
        "Raiding Peeper 49 with 4 viewers!"
    );

    let mut no_notif_cfg = Config::default();
    if let Some(p_cfg) = no_notif_cfg.platforms.get_mut("twitch") {
        p_cfg.notifications.clear();
    }
    assert_eq!(
        router.resolve(Some(&ev), Some(&no_notif_cfg)).text,
        "Raiding Peeper 49 with 4 viewers!"
    );
}

#[test]
fn router_spatial_seat_resolution_and_commit() {
    let router = Router::new();
    let mut cfg = Config::default();

    let msg = Event {
        platform: "twitch".into(),
        user_id: "u1".into(),
        user_name: "chatter_one".into(),
        display_name: "ChatterOne".into(),
        kind: EventKind::Message,
        text: "hello!".into(),
        ..Default::default()
    };
    assert!(router
        .resolve_with_options(Some(&msg), Some(&cfg), true)
        .spatial_seat
        .is_none());
    assert!(router
        .assign_chatter_position(Some(&msg), Some(&cfg))
        .is_none());

    cfg.audio.spatial_audio.enabled = true;
    let res = router.resolve_with_options(Some(&msg), Some(&cfg), false);
    let seat1 = res.spatial_seat.expect("expected spatial seat");
    router.record_chatter_position(Some(&msg), seat1.index);

    let msg2 = Event {
        platform: "twitch".into(),
        user_id: "u2".into(),
        user_name: "chatter_two".into(),
        kind: EventKind::Message,
        text: "hey!".into(),
        ..Default::default()
    };
    let seat2 = router
        .resolve_with_options(Some(&msg2), Some(&cfg), true)
        .spatial_seat
        .expect("expected second spatial seat");
    assert_ne!(seat1.index, seat2.index);

    let alert_ev = Event {
        platform: "twitch".into(),
        user_id: "u3".into(),
        user_name: "raider".into(),
        kind: EventKind::Sub,
        ..Default::default()
    };
    assert!(router
        .resolve_with_options(Some(&alert_ev), Some(&cfg), true)
        .spatial_seat
        .is_none());

    cfg.audio.spatial_audio.spatialize_alerts = true;
    assert!(router
        .resolve_with_options(Some(&alert_ev), Some(&cfg), true)
        .spatial_seat
        .is_some());

    router.reset_chatter_positions();
}

#[test]
fn router_assign_chatter_position_concurrent_distinct() {
    let router = Arc::new(Router::new());
    let mut cfg = Config::default();
    cfg.audio.spatial_audio.enabled = true;
    let cfg = Arc::new(cfg);

    const N: usize = 27;
    let barrier = Arc::new(Barrier::new(N));
    let mut handles = Vec::with_capacity(N);

    for idx in 0..N {
        let router = Arc::clone(&router);
        let cfg = Arc::clone(&cfg);
        let barrier = Arc::clone(&barrier);
        handles.push(std::thread::spawn(move || {
            barrier.wait();
            let platform = if idx % 2 == 1 { "youtube" } else { "twitch" };
            router
                .assign_chatter_position(
                    Some(&Event {
                        platform: platform.into(),
                        user_id: format!("uid-{idx}"),
                        user_name: format!("concurrent_chatter_{idx}"),
                        kind: EventKind::Message,
                        ..Default::default()
                    }),
                    Some(&cfg),
                )
                .map(|s| s.index)
        }));
    }

    let mut seen = HashSet::with_capacity(N);
    for (idx, h) in handles.into_iter().enumerate() {
        let seat = h.join().expect("thread join").unwrap_or_else(|| {
            panic!("thread {idx} received None seat");
        });
        assert!(
            seen.insert(seat),
            "concurrent assign_chatter_position produced duplicate seat {seat}"
        );
    }
}
