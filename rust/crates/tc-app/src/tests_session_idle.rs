//! Unit tests mirroring `internal/app/session_idle_test.go` (4).

use std::sync::Arc;
use std::time::Duration;

use parking_lot::Mutex;
use tc_chat::{Event, EventKind};
use tc_config::{Config, TTS_MODE_ALWAYS_OFF, TTS_MODE_ALWAYS_ON, TTS_MODE_AUTO_IDLE};
use tc_queue::Item as QueueItem;

use crate::test_helpers::{attach_mocks, new_test_session};

#[test]
fn tts_output_mode_cycle() {
    let (s, _, _) = new_test_session(Config::default());
    assert_eq!(s.tts_output_mode(), TTS_MODE_ALWAYS_ON);
    assert!(s.is_tts_speaking_active());

    assert_eq!(s.cycle_tts_output_mode(), TTS_MODE_AUTO_IDLE);
    assert_eq!(s.cycle_tts_output_mode(), TTS_MODE_ALWAYS_OFF);
    assert!(!s.is_tts_speaking_active());
    assert_eq!(s.cycle_tts_output_mode(), TTS_MODE_ALWAYS_ON);
    assert!(s.is_tts_speaking_active());

    s.close();
}

#[test]
fn auto_idle_transitions_and_flush() {
    let mut cfg = Config::default();
    cfg.tts.output_mode = TTS_MODE_AUTO_IDLE.into();
    cfg.tts.idle_timeout_seconds = 15;
    let (s, _, _) = new_test_session(cfg);

    let idle_dur = Arc::new(Mutex::new(Duration::from_secs(2)));
    let idle_c = idle_dur.clone();
    s.set_idle_provider(Some(Arc::new(move || *idle_c.lock())));

    let q = s.queue();
    q.pause();

    // 1. At computer
    s.evaluate_idle_state();
    assert!(!s.is_user_idle());
    assert!(!s.is_tts_speaking_active());

    s.dispatch_event(&mut Event {
        id: "msg-at-computer".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        text: "hello while streamer is typing".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(q.depth(), 0);

    // 2. AFK
    *idle_dur.lock() = Duration::from_secs(16);
    s.evaluate_idle_state();
    assert!(s.is_user_idle());
    assert!(s.is_tts_speaking_active());

    s.dispatch_event(&mut Event {
        id: "msg-afk-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "bob".into(),
        text: "first message while AFK".into(),
        ..Default::default()
    })
    .unwrap();
    s.dispatch_event(&mut Event {
        id: "msg-afk-2".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "charlie".into(),
        text: "second message while AFK".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(q.depth(), 2);

    // 3. Returns to computer -> flushes pending queue
    *idle_dur.lock() = Duration::from_millis(100);
    s.evaluate_idle_state();
    assert!(!s.is_user_idle());
    assert!(!s.is_tts_speaking_active());
    assert_eq!(q.depth(), 0);

    // 4. Switching Always On -> Always Off flushes queue
    s.set_tts_output_mode(TTS_MODE_ALWAYS_ON).unwrap();
    let _ = q.enqueue(QueueItem {
        id: "manual-1".into(),
        text: "queued item".into(),
        priority: 1,
        ..Default::default()
    });
    assert_eq!(q.depth(), 1);
    s.set_tts_output_mode(TTS_MODE_ALWAYS_OFF).unwrap();
    assert_eq!(q.depth(), 0);

    s.close();
}

#[test]
fn alert_sound_and_cooldown() {
    let mut cfg = Config::default();
    cfg.tts.play_alert_when_disabled = true;
    cfg.tts.alert_cooldown_ms = 5_000;
    cfg.tts.output_mode = TTS_MODE_ALWAYS_OFF.into();
    let (s, _, _) = new_test_session(cfg);
    let (player, _) = attach_mocks(&s);

    s.play_alert_sound(false).unwrap();
    assert_eq!(player.play_count(), 1);

    // Cooldown suppresses immediate repeat
    s.play_alert_sound(false).unwrap();
    assert_eq!(player.play_count(), 1);

    // Force bypasses cooldown
    s.play_alert_sound(true).unwrap();
    assert_eq!(player.play_count(), 2);

    s.close();
}

#[test]
fn ignored_mention_and_alert_sound() {
    let mut cfg = Config::default();
    cfg.tts.play_alert_when_disabled = true;
    cfg.tts.alert_cooldown_ms = 0;
    cfg.global_chat_rules.ignore_mentions_mode =
        tc_config::IGNORE_MENTIONS_REPLIES_AND_LEADING.into();
    cfg.global_chat_rules.play_alert_on_ignored_mention = true;
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.account_name = "mychannel".into();
    }
    let (s, _, _) = new_test_session(cfg);
    let (player, _) = attach_mocks(&s);
    s.queue().pause();

    s.dispatch_event(&mut Event {
        id: "mention-other".into(),
        platform: "twitch".into(),
        channel: "mychannel".into(),
        kind: EventKind::Message,
        user_name: "viewer1".into(),
        text: "@someoneelse hey there".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 0);
    assert!(player.play_count() >= 1);

    s.close();
}
