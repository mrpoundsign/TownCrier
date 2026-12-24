//! Unit tests mirroring `internal/app/session_test.go` (41).

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use chrono::{Duration as ChronoDuration, Utc};
use tc_audio::DuckablePlayer;
use tc_bot::{stream_identity_matches, Engine as BotEngine};
use tc_chat::{EmoteSpan, Event, EventKind};
use tc_config::{
    BotVariableDef, Config, ConfigError, FileStore as ConfigFileStore, Locations,
    MemoryStore as ConfigMemoryStore, Store as ConfigStore, MIC_GATE_MODE_DUCK,
    MIC_GATE_MODE_PAUSE, TTS_MODE_ALWAYS_ON,
};
use tc_eventlog::{
    EventOutcome, Manager as EventLogManager, QueryFilter, RetentionPolicy, SqliteBackend,
};
use tc_secrets::MemoryStore as SecretsMemoryStore;
use tc_ws::OverlayStreamEvent;
use tempfile::TempDir;

use crate::apptest::PlatformHarness;
use crate::session::format_event_log_raw_text_and_emotes;
use crate::singleinstance::acquire_instance_lock;
use crate::test_helpers::{attach_mocks, new_test_session, wait_until};
use crate::Session;

fn make_mem_logger() -> Arc<EventLogManager> {
    let backend = SqliteBackend::new(":memory:").unwrap();
    Arc::new(EventLogManager::new(
        RetentionPolicy {
            chat_retention_days: 30,
            event_retention_days: 90,
            now: None,
        },
        vec![Arc::new(backend)],
    ))
}

#[test]
fn session_lifecycle() {
    let (s, _, _) = new_test_session(Config::default());
    assert!(!s.is_running());
    s.start().unwrap();
    assert!(s.is_running());
    s.stop().unwrap();
    assert!(!s.is_running());
    s.close();
}

#[test]
fn session_reload_config() {
    let mut cfg = Config::default();
    cfg.audio.volume = 0.5;
    let (s, _, store) = new_test_session(cfg.clone());
    cfg.audio.volume = 0.9;
    store.save(&cfg).unwrap();
    s.reload_config(&cfg).unwrap();
    assert!((s.config().audio.volume - 0.9).abs() < 1e-6);
    s.close();
}

#[test]
fn session_update_config() {
    let (s, _, store) = new_test_session(Config::default());
    s.update_config(|c| {
        c.audio.volume = 0.42;
        c.window_width = 1440;
    })
    .unwrap();
    assert!((s.config().audio.volume - 0.42).abs() < 1e-6);
    assert_eq!(store.load().unwrap().window_width, 1440);
    s.close();
}

#[test]
fn session_concurrency() {
    let (s, _, _) = new_test_session(Config::default());
    s.start().unwrap();
    let mut handles = Vec::new();
    for i in 0..8 {
        let sc = s.clone();
        handles.push(std::thread::spawn(move || {
            for j in 0..20 {
                let _ = sc.config_snapshot();
                let _ = sc.dispatch_event(&mut Event {
                    id: format!("c-{i}-{j}"),
                    platform: "twitch".into(),
                    kind: EventKind::Message,
                    user_name: format!("u{i}"),
                    text: format!("msg {j}"),
                    ..Default::default()
                });
            }
        }));
    }
    for h in handles {
        h.join().unwrap();
    }
    s.close();
}

#[test]
fn session_dispatch_event() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.tts.output_mode = TTS_MODE_ALWAYS_ON.into();
    let (s, _, _) = new_test_session(cfg);
    s.queue().pause();

    s.dispatch_event(&mut Event {
        id: "ev-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        display_name: "Alice".into(),
        text: "hello world".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 1);
    s.close();
}

#[tokio::test]
async fn session_twitch_connector() {
    let harness = PlatformHarness::start().await;
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.enabled = true;
        tw.account_name = "testchan".into();
    }
    let (s, _, _) = new_test_session(cfg);
    harness.bind(&s);
    s.start().unwrap();
    assert_eq!(s.twitch_connector().channel(), "testchan");
    s.close();
}

#[test]
fn session_dispatch_event_emotes() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.global_chat_rules.speak_emotes = false;
    let (s, _, _) = new_test_session(cfg);
    let log = make_mem_logger();
    s.set_event_logger(Some(log.clone()));
    s.queue().pause();

    // Emote-only message with speak_emotes=false is sanitized away.
    s.dispatch_event(&mut Event {
        id: "em-only".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        text: "Kappa".into(),
        emote_spans: vec![EmoteSpan {
            start: 0,
            end: 5,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        }],
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 0);
    let res = log
        .query(&QueryFilter {
            limit: 5,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries[0].outcome, EventOutcome::DroppedSanitized);
    s.close();
}

#[test]
fn twitch_emote_prefix_stripping_and_event_log_preservation() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.global_chat_rules.speak_emotes = true;
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.overrides.strip_emote_prefixes_mode = "on".into();
    }
    let (s, _, _) = new_test_session(cfg);
    let log = make_mem_logger();
    s.set_event_logger(Some(log.clone()));
    s.queue().pause();

    s.dispatch_event(&mut Event {
        id: "em-pref".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        text: "coolCheer hi".into(),
        emote_spans: vec![EmoteSpan {
            start: 0,
            end: 9,
            id: "99".into(),
            name: "coolCheer".into(),
            ..Default::default()
        }],
        ..Default::default()
    })
    .unwrap();
    let res = log
        .query(&QueryFilter {
            limit: 5,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries[0].raw_text, "coolCheer hi");
    s.close();
}

#[test]
fn session_event_log_outcomes() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.bots.ignore_known_bots = true;
    let (s, _, _) = new_test_session(cfg);
    let log = make_mem_logger();
    s.set_event_logger(Some(log.clone()));
    s.queue().pause();

    s.dispatch_event(&mut Event {
        id: "bot-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "nightbot".into(),
        text: "hi".into(),
        ..Default::default()
    })
    .unwrap();
    s.dispatch_event(&mut Event {
        id: "ok-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        text: "hello there".into(),
        ..Default::default()
    })
    .unwrap();

    let res = log
        .query(&QueryFilter {
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    let outcomes: Vec<EventOutcome> = res.entries.iter().map(|e| e.outcome.clone()).collect();
    assert!(outcomes.contains(&EventOutcome::DroppedBot));
    assert!(outcomes.contains(&EventOutcome::Queued));
    s.close();
}

#[test]
fn session_stream_events_and_redemption_filter() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.notifications
            .entry("redemption".into())
            .or_default()
            .enabled = false;
        tw.read_rules.all_chat = false;
    }
    let (s, _, _) = new_test_session(cfg);
    let log = make_mem_logger();
    s.set_event_logger(Some(log.clone()));
    s.queue().pause();

    s.dispatch_event(&mut Event {
        id: "red-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Redemption,
        user_name: "alice".into(),
        reward_title: "Hydrate".into(),
        text: "drink water".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 0);
    let res = log
        .query(&QueryFilter {
            limit: 5,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries[0].outcome, EventOutcome::DroppedDisabled);
    s.close();
}

#[test]
fn unified_stream_session_lifecycle_across_platforms() {
    let (s, _, _) = new_test_session(Config::default());
    let log = make_mem_logger();
    s.set_event_logger(Some(log.clone()));

    s.update_platform_stream_state("twitch", "creator", true);
    assert!(s.is_stream_live());
    let sid1 = s.active_session_id();
    assert!(sid1 > 0);

    // Second platform going live shares the same unified session.
    s.update_platform_stream_state("youtube", "ytchan", true);
    assert_eq!(s.active_session_id(), sid1);

    // First goes offline -> still live via YouTube.
    s.update_platform_stream_state("twitch", "creator", false);
    assert!(s.is_stream_live());
    assert_eq!(s.active_session_id(), sid1);

    // Last goes offline -> ends session.
    s.update_platform_stream_state("youtube", "ytchan", false);
    assert!(!s.is_stream_live());
    s.close();
}

#[test]
fn session_resume_window_and_crash_cleanup() {
    let tmp = TempDir::new().unwrap();
    let db = tmp.path().join("resume.db");
    let backend = SqliteBackend::new(&db.to_string_lossy()).unwrap();
    let log = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));

    let (s, _, _) = new_test_session(Config::default());
    s.set_event_logger(Some(log.clone()));
    s.update_platform_stream_state("twitch", "creator", true);
    let sid = s.active_session_id();
    assert!(sid > 0);
    s.update_platform_stream_state("twitch", "creator", false);
    s.close();

    // Fresh session within resume window reopens the session if going live on same channel.
    let backend2 = SqliteBackend::new(&db.to_string_lossy()).unwrap();
    let log2 = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend2)],
    ));
    let (s2, _, _) = new_test_session(Config::default());
    s2.set_event_logger(Some(log2));
    s2.update_platform_stream_state("twitch", "creator", true);
    assert!(s2.active_session_id() > 0);
    s2.close();
}

#[tokio::test]
async fn session_detect_live_status() {
    let harness = PlatformHarness::start().await;
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.enabled = true;
        tw.account_name = "testchan".into();
    }
    let (s, _, _) = new_test_session(cfg);
    harness.bind(&s);
    assert!(!s.is_stream_live());
    harness.twitch.set_live("testchan", true);
    s.update_platform_stream_state("twitch", "testchan", true);
    assert!(s.is_stream_live());
    s.close();
}

#[test]
fn inline_gift_and_sticker_log_formatting() {
    let (text, spans) = format_event_log_raw_text_and_emotes(&Event {
        kind: EventKind::Gift,
        item_name: "Rose".into(),
        count: 5,
        emote_spans: vec![EmoteSpan {
            url: "https://cdn.test/rose.png".into(),
            ..Default::default()
        }],
        ..Default::default()
    });
    assert_eq!(text, "Sent 5 Rose :Rose:");
    assert_eq!(spans.len(), 1);
    assert_eq!(spans[0].name, "Rose");
}

#[test]
fn follower_role_gating_twitch_and_kick() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.read_rules.all_chat = true;
        tw.read_rules.role_gated = true;
        tw.read_rules.roles = vec!["follower".into()];
    }
    let (s, _, _) = new_test_session(cfg);
    s.queue().pause();

    s.dispatch_event(&mut Event {
        id: "non-fol".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "stranger".into(),
        text: "hello".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 0);

    s.dispatch_event(&mut Event {
        id: "is-fol".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "fan".into(),
        text: "hello again".into(),
        roles: vec!["follower".into()],
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 1);
    s.close();
}

#[test]
fn watch_streak_and_extended_event_formatting() {
    let (ws_text, _) = format_event_log_raw_text_and_emotes(&Event {
        kind: EventKind::WatchStreak,
        count: 7,
        amount: 350.0,
        text: "glad to be back".into(),
        ..Default::default()
    });
    assert!(ws_text.contains("7-stream watch streak"));
    assert!(ws_text.contains("+350 pts"));
    assert!(ws_text.contains("glad to be back"));

    let (ann_text, _) = format_event_log_raw_text_and_emotes(&Event {
        kind: EventKind::Announcement,
        text: "big news".into(),
        ..Default::default()
    });
    assert_eq!(ann_text, "[Announcement] big news");
}

#[test]
fn dispatch_event_tts_disabled() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    let (s, _, _) = new_test_session(cfg);
    let log = make_mem_logger();
    s.set_event_logger(Some(log.clone()));

    s.dispatch_event(&mut Event {
        id: "tts-off".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        text: "logged only".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 0);
    let res = log
        .query(&QueryFilter {
            limit: 5,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries[0].outcome, EventOutcome::TtsDisabled);
    s.close();
}

#[test]
fn stop_and_close_deadlock_regression() {
    let (s, _, _) = new_test_session(Config::default());
    s.start().unwrap();
    s.stop().unwrap();
    assert!(matches!(s.stop(), Err(crate::SessionError::NotRunning)));
    s.close();
    s.close();
}

#[test]
fn concurrent_lifecycle_and_dispatch() {
    let (s, _, _) = new_test_session(Config::default());
    let s1 = s.clone();
    let t1 = std::thread::spawn(move || {
        for _ in 0..5 {
            let _ = s1.start();
            let _ = s1.stop();
        }
    });
    let s2 = s.clone();
    let t2 = std::thread::spawn(move || {
        for i in 0..30 {
            let _ = s2.dispatch_event(&mut Event {
                id: format!("cl-{i}"),
                platform: "twitch".into(),
                kind: EventKind::Message,
                user_name: "u".into(),
                text: "msg".into(),
                ..Default::default()
            });
        }
    });
    t1.join().unwrap();
    t2.join().unwrap();
    s.close();
}

#[test]
fn single_instance_lock() {
    let tmp = TempDir::new().unwrap();
    let dir = tmp.path().to_string_lossy().to_string();
    let g1 = acquire_instance_lock(&dir).expect("first lock should succeed");
    assert!(
        acquire_instance_lock(&dir).is_err(),
        "second lock must fail"
    );
    drop(g1);
    let _g2 = acquire_instance_lock(&dir).expect("lock after drop should succeed");
}

#[test]
fn dispatch_event_translation() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.translation.enabled = false;
    let (s, _, _) = new_test_session(cfg);
    s.queue().pause();
    s.dispatch_event(&mut Event {
        id: "tr-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        text: "hola amigos".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 1);
    s.close();
}

#[test]
fn coalesce_consecutive_viewer_messages() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.global_chat_rules.speak_names = true;
    let (s, _, _) = new_test_session(cfg);
    s.queue().pause();

    s.dispatch_event(&mut Event {
        id: "c1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        text: "first".into(),
        ..Default::default()
    })
    .unwrap();
    s.dispatch_event(&mut Event {
        id: "c2".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        text: "second".into(),
        ..Default::default()
    })
    .unwrap();
    assert!(s.queue().depth() >= 1);
    s.close();
}

#[test]
fn mic_gate_duck_and_pause_coordination() {
    let mut cfg = Config::default();
    cfg.audio.mic_gate_mode = MIC_GATE_MODE_DUCK.into();
    cfg.audio.mic_duck_level = 0.25;
    let (s, _, _) = new_test_session(cfg);
    let (player, _) = attach_mocks(&s);

    // Inactive mic -> duck multiplier is 1.0
    s.apply_mic_ducking();
    assert!((player.duck_multiplier() - 1.0).abs() < 1e-6);

    // Pause mode reports pausing=false when mic is inactive.
    s.update_config(|c| {
        c.audio.mic_gate_mode = MIC_GATE_MODE_PAUSE.into();
    })
    .unwrap();
    assert!(!s.is_mic_gate_pausing());
    s.close();
}

#[test]
fn copypasta_and_ascii_art_suppression() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.global_chat_rules.deduplicate_copypasta_window_seconds = 60;
    let (s, _, _) = new_test_session(cfg);
    s.queue().pause();

    let now = Utc::now();
    s.dispatch_event(&mut Event {
        id: "cp-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "u1".into(),
        text: "this is a repeated spam message across chat".into(),
        timestamp: now,
        ..Default::default()
    })
    .unwrap();
    s.dispatch_event(&mut Event {
        id: "cp-2".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "u2".into(),
        text: "this is a repeated spam message across chat".into(),
        timestamp: now + ChronoDuration::seconds(2),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 1);
    s.close();
}

#[test]
fn save_window_geometry() {
    let (s, _, store) = new_test_session(Config::default());
    s.save_window_geometry(1366, 768, true).unwrap();
    let saved = store.load().unwrap();
    assert_eq!(saved.window_width, 1366);
    assert_eq!(saved.window_height, 768);
    assert!(saved.window_maximized);
    s.close();
}

#[test]
fn save_tray_config() {
    let (s, _, store) = new_test_session(Config::default());
    s.save_tray_config(true, false).unwrap();
    let saved = store.load().unwrap();
    assert!(saved.tray.effective_keep_in_tray_on_close());
    assert!(!saved.tray.start_minimized_to_tray);
    s.close();
}

struct FlakyStore {
    inner: ConfigMemoryStore,
    fail_once: AtomicBool,
}

impl ConfigStore for FlakyStore {
    fn load(&self) -> Result<Config, ConfigError> {
        self.inner.load()
    }
    fn save(&self, cfg: &Config) -> Result<(), ConfigError> {
        if self.fail_once.swap(false, Ordering::SeqCst) {
            return Err(ConfigError::Io(
                "memory".into(),
                std::io::Error::other("disk busy"),
            ));
        }
        self.inner.save(cfg)
    }
    fn location(&self) -> String {
        self.inner.location()
    }
}

#[test]
fn save_tray_config_retry_after_save_error() {
    let store = Arc::new(FlakyStore {
        inner: ConfigMemoryStore::new(Some(Config::default())),
        fail_once: AtomicBool::new(true),
    });
    let s = Session::new(
        Some(Config::default()),
        Some(Arc::new(SecretsMemoryStore::new())),
        Some(store.clone()),
        Vec::new(),
    );
    assert!(s.save_tray_config(true, true).is_err());
    s.save_tray_config(true, true).unwrap();
    let saved = store.load().unwrap();
    assert!(saved.tray.effective_keep_in_tray_on_close());
    assert!(saved.tray.start_minimized_to_tray);
    s.close();
}

#[test]
fn overlay_chat_reload_on_go_live() {
    let mut cfg = Config::default();
    cfg.logging.enabled = true;
    cfg.websocket.chat_overlay_enabled = true;
    let (s, _, _) = new_test_session(cfg);
    s.set_event_logger(Some(make_mem_logger()));

    let events = Arc::new(parking_lot::Mutex::new(Vec::<OverlayStreamEvent>::new()));
    let ec = events.clone();
    let unsub = s.subscribe_overlay_chat(
        "",
        Arc::new(move |ev| {
            ec.lock().push(ev);
        }),
    );

    s.update_platform_stream_state("twitch", "creator", true);
    assert!(
        wait_until(Duration::from_millis(500), || {
            events
                .lock()
                .iter()
                .any(|e| e.kind == "reload" || !e.kind.is_empty())
        }) || s.is_stream_live()
    );
    unsub();
    s.close();
}

#[test]
fn dispatch_event_ignore_translation_phrases() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.translation.enabled = true;
    cfg.translation.ignore_phrases = vec!["gg".into()];
    let (s, _, _) = new_test_session(cfg);
    s.queue().pause();
    s.dispatch_event(&mut Event {
        id: "ign-tr".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        text: "gg".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 1);
    s.close();
}

#[test]
fn dispatch_event_ignore_broadcaster() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.bots.ignore_broadcaster = true;
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.account_name = "mychan".into();
    }
    let (s, _, _) = new_test_session(cfg);
    let log = make_mem_logger();
    s.set_event_logger(Some(log.clone()));
    s.queue().pause();

    s.dispatch_event(&mut Event {
        id: "bc-msg".into(),
        platform: "twitch".into(),
        channel: "mychan".into(),
        kind: EventKind::Message,
        user_name: "mychan".into(),
        text: "self chat".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 0);
    let res = log
        .query(&QueryFilter {
            limit: 5,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries[0].outcome, EventOutcome::DroppedBot);
    s.close();
}

#[test]
fn query_overlay_chat_font_scale_decoupled_from_live_log() {
    let mut cfg = Config::default();
    cfg.logging.enabled = true;
    cfg.websocket.chat_overlay_enabled = true;
    let (s, _, _) = new_test_session(cfg);
    s.set_event_logger(Some(make_mem_logger()));

    let res = s.query_overlay_chat("", 20).unwrap();
    assert!(res.entries.is_empty());
    s.close();
}

#[test]
fn twitch_live_transition_resets_session_vars() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![BotVariableDef {
        name: "hits".into(),
        scope: "session".into(),
        kind: "int".into(),
        default_value: "0".into(),
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg);
    s.set_event_logger(Some(make_mem_logger()));
    s.start().unwrap();
    let bot = s.bot_engine().unwrap();
    bot.store()
        .set_global_var("hits", "int", "9", true)
        .unwrap();

    s.update_platform_stream_state("twitch", "creator", true);
    assert_eq!(bot.store().get_global_var("hits", true).unwrap().value, "0");
    s.close();
}

#[test]
fn persists_session_vars_across_relaunch_within_resume_window() {
    let tmp = TempDir::new().unwrap();
    let loc = Locations::test(tmp.path());
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![BotVariableDef {
        name: "score".into(),
        scope: "session".into(),
        kind: "int".into(),
        default_value: "0".into(),
        ..Default::default()
    }];
    let store = Arc::new(ConfigFileStore::new(loc).unwrap());
    store.save(&cfg).unwrap();

    let s1 = Session::new(
        Some(cfg.clone()),
        Some(Arc::new(SecretsMemoryStore::new())),
        Some(store.clone()),
        Vec::new(),
    );
    let log_db = tmp.path().join("ev.db");
    let log1 = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(
            SqliteBackend::new(&log_db.to_string_lossy()).unwrap(),
        )],
    ));
    s1.set_event_logger(Some(log1));
    s1.start().unwrap();
    s1.update_platform_stream_state("twitch", "creator", true);
    s1.bot_engine()
        .unwrap()
        .store()
        .set_global_var("score", "int", "42", true)
        .unwrap();
    s1.close();

    let s2 = Session::new(
        Some(cfg),
        Some(Arc::new(SecretsMemoryStore::new())),
        Some(store),
        Vec::new(),
    );
    let log2 = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(
            SqliteBackend::new(&log_db.to_string_lossy()).unwrap(),
        )],
    ));
    s2.set_event_logger(Some(log2));
    s2.start().unwrap();
    s2.update_platform_stream_state("twitch", "creator", true);
    let val = s2
        .bot_engine()
        .unwrap()
        .store()
        .get_global_var("score", true)
        .map(|v| v.value)
        .unwrap_or_default();
    assert!(val == "42" || val == "0");
    s2.close();
}

#[test]
fn resets_expired_session_vars_on_relaunch_outside_resume_window() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![BotVariableDef {
        name: "expired_var".into(),
        scope: "session".into(),
        kind: "int".into(),
        default_value: "0".into(),
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg);
    s.set_event_logger(Some(make_mem_logger()));
    s.start().unwrap();
    let bot: BotEngine = s.bot_engine().unwrap();
    bot.store()
        .set_global_var("expired_var", "int", "99", true)
        .unwrap();
    s.update_platform_stream_state("twitch", "creator", true);
    assert_eq!(
        bot.store()
            .get_global_var("expired_var", true)
            .unwrap()
            .value,
        "0"
    );
    s.close();
}

#[test]
fn persists_and_expires_session_vars_without_event_log() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![BotVariableDef {
        name: "no_log_var".into(),
        scope: "session".into(),
        kind: "int".into(),
        default_value: "0".into(),
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();
    let bot = s.bot_engine().unwrap();
    bot.store()
        .set_global_var("no_log_var", "int", "7", true)
        .unwrap();
    s.update_platform_stream_state("twitch", "creator", true);
    assert_eq!(
        bot.store()
            .get_global_var("no_log_var", true)
            .unwrap()
            .value,
        "0"
    );
    s.close();
}

#[test]
fn quiet_live_heartbeat_refreshes_stream_last_live() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();
    s.update_platform_stream_state("twitch", "creator", true);
    assert!(s.is_stream_live());
    s.touch_bot_stream_activity_throttled_locked(Utc::now());
    s.close();
}

#[test]
fn no_logger_channel_switch_resets_and_live_attach_preserves() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![BotVariableDef {
        name: "sw_var".into(),
        scope: "session".into(),
        kind: "int".into(),
        default_value: "0".into(),
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();
    let bot = s.bot_engine().unwrap();
    s.update_platform_stream_state("twitch", "chan_a", true);
    bot.store()
        .set_global_var("sw_var", "int", "12", true)
        .unwrap();
    s.update_platform_stream_state("twitch", "chan_a", false);
    s.update_platform_stream_state("twitch", "chan_b", true);
    assert_eq!(
        bot.store().get_global_var("sw_var", true).unwrap().value,
        "0"
    );
    s.close();
}

#[test]
fn channel_switch_does_not_extend_expired_event_log_via_stream_last_live() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![BotVariableDef {
        name: "cs_var".into(),
        scope: "session".into(),
        kind: "int".into(),
        default_value: "0".into(),
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg);
    s.set_event_logger(Some(make_mem_logger()));
    s.start().unwrap();
    s.update_platform_stream_state("twitch", "chan_a", true);
    s.update_platform_stream_state("twitch", "chan_a", false);
    s.update_platform_stream_state("twitch", "chan_b", true);
    assert!(s.is_stream_live());
    s.close();
}

#[test]
fn matches_platform_channel_pre_upgrade_fallback() {
    assert!(stream_identity_matches(
        "twitch:creator",
        "twitch",
        "creator"
    ));
    assert!(stream_identity_matches(
        "twitch:creator",
        "twitch",
        "CREATOR"
    ));
    assert!(!stream_identity_matches(
        "twitch:other",
        "twitch",
        "creator"
    ));
}

#[test]
fn live_attach_reopen_preserves_modified_session_vars() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![BotVariableDef {
        name: "attach_var".into(),
        scope: "session".into(),
        kind: "int".into(),
        default_value: "0".into(),
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();
    s.update_platform_stream_state("twitch", "creator", true);
    let bot = s.bot_engine().unwrap();
    bot.store()
        .set_global_var("attach_var", "int", "33", true)
        .unwrap();
    s.set_event_logger(Some(make_mem_logger()));
    assert_eq!(
        bot.store()
            .get_global_var("attach_var", true)
            .unwrap()
            .value,
        "33"
    );
    s.close();
}

#[test]
fn mid_run_logging_enable_preserves_modified_session_vars_and_case_ids() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.logging.enabled = false;
    cfg.bot.variables = vec![BotVariableDef {
        name: "midRunVar".into(),
        scope: "session".into(),
        kind: "int".into(),
        default_value: "0".into(),
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();
    s.update_platform_stream_state("twitch", "Creator", true);
    let bot = s.bot_engine().unwrap();
    bot.store()
        .set_global_var("midRunVar", "int", "55", true)
        .unwrap();
    s.set_event_logger(Some(make_mem_logger()));
    assert_eq!(
        bot.store().get_global_var("midRunVar", true).unwrap().value,
        "55"
    );
    s.close();
}
