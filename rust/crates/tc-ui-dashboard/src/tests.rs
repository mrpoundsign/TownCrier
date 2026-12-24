//! Headless unit & parity tests for `tc-ui-dashboard`.
//!
//! All tests use `tc_ui_kit::create_isolated_test_ui_context()` and never touch real
//! `%APPDATA%` / `~/.config` directories.

use std::sync::Arc;

use chrono::Utc;
use tc_chat::{Event as ChatEvent, EventKind};
use tc_config::{
    viewer_key, ViewerAccount, ViewerConfig, TTS_MODE_ALWAYS_OFF, TTS_MODE_ALWAYS_ON,
    TTS_MODE_AUTO_IDLE,
};
use tc_eventlog::{
    Entry as LogEntry, EventOutcome, Manager as EventLogManager, RetentionPolicy, SqliteBackend,
};
use tc_queue::Item as QueueItem;
use tc_ui_kit::{
    create_isolated_test_ui_context, BadgeTone, TestUiHarness, TopNavRequest, UiEvent,
};

use crate::{
    format_pitch_label, format_speaking_text_for_item, format_tts_mode_status_summary,
    format_tts_output_mode_label, parse_tts_output_mode_label, tts_mode_status_tone, ActivityEntry,
    DashboardView, MAX_ACTIVITIES, TTS_OUTPUT_MODE_OPTIONS,
};

// --- Go `internal/ui/dashboard_test.go` parity tests ---

#[test]
fn dashboard_view_build() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let mut dash = DashboardView::new(session);
    dash.add_activity(ActivityEntry {
        id: "ev-1".into(),
        timestamp: Utc::now(),
        platform: "twitch".into(),
        user_name: "alice".into(),
        display_name: "Alice".into(),
        user_id: "u1".into(),
        roles: Vec::new(),
        text: "test message".into(),
        translated_text: String::new(),
        source_lang: String::new(),
        voice: "af_bella".into(),
        kind: "chat".into(),
        outcome: "queued".into(),
        ..Default::default()
    });
    assert_eq!(dash.activities.len(), 1);

    let mut harness = TestUiHarness::default();
    harness.run_frame(|ui| {
        dash.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("Currently Speaking");
    harness.assert_contains_text("Queue & Playback Controls");
    harness.assert_contains_text("Quick Speak");
    harness.assert_contains_text("Quick-Assign Viewer Voice & Pitch");
    harness.assert_contains_text("Live Activity Feed");
    harness.assert_contains_text("test message");
}

#[test]
fn dashboard_sync_tts_state() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let mut dash = DashboardView::new(Arc::clone(&session));
    let mut harness = TestUiHarness::default();

    // 1. Disable TTS -> hides Currently Speaking card and shows TTS Disabled summary.
    let _ = session.update_config(|c| c.tts.enabled = false);
    dash.sync_tts_state(false);
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    assert!(!dash.tts_enabled);
    harness.assert_not_contains_text("Currently Speaking");
    harness.assert_contains_text("TTS Disabled");

    // 2. Re-enable TTS -> restores Currently Speaking card and idle status.
    let _ = session.update_config(|c| c.tts.enabled = true);
    dash.sync_tts_state(true);
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    assert!(dash.tts_enabled);
    harness.assert_contains_text("Currently Speaking");
    harness.assert_contains_text("Idle (No speech active)");
    harness.assert_contains_text("Queue: 0 pending items");
}

#[test]
fn dashboard_tab_deferral() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let mut dash = DashboardView::new(session);

    dash.set_tab_active(false);
    dash.add_activity(ActivityEntry {
        id: "defer-1".into(),
        timestamp: Utc::now(),
        platform: "twitch".into(),
        user_name: "bob".into(),
        display_name: "Bob".into(),
        user_id: "u2".into(),
        roles: Vec::new(),
        text: "deferred message".into(),
        translated_text: String::new(),
        source_lang: String::new(),
        voice: String::new(),
        kind: "chat".into(),
        outcome: "queued".into(),
        ..Default::default()
    });

    assert_eq!(dash.activities.len(), 1);
    assert!(
        dash.render_dirty,
        "expected render_dirty=true while inactive"
    );
    assert_eq!(dash.rendered_activity_count, 0);

    dash.set_tab_active(true);
    assert!(
        !dash.render_dirty,
        "expected render_dirty=false after activating tab"
    );
    assert_eq!(dash.rendered_activity_count, 1);

    let mut harness = TestUiHarness::default();
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    harness.assert_contains_text("deferred message");
}

#[test]
fn dashboard_log_view_with_event_logger() {
    let (session, _ctx, _rt) = create_isolated_test_ui_context();
    let _ = session.update_config(|c| c.logging.enabled = true);

    let tmp = tempfile::tempdir().expect("tempdir");
    let db_path = tmp.path().join("dash_events.db");
    let backend = Arc::new(SqliteBackend::new(db_path.to_str().unwrap()).expect("sqlite backend"));
    let mgr = Arc::new(EventLogManager::new(
        RetentionPolicy {
            chat_retention_days: 30,
            event_retention_days: 90,
            now: None,
        },
        vec![backend],
    ));
    mgr.set_enabled(true);
    session.set_event_logger(Some(Arc::clone(&mgr)));

    let mut dash = DashboardView::new(Arc::clone(&session));
    let now = Utc::now();
    let entry = LogEntry {
        id: "ev-live-1".into(),
        created_at: Some(now),
        platform: "twitch".into(),
        kind: "chat".into(),
        user_id: "u-1".into(),
        user_name: "alice".into(),
        display_name: "Alice".into(),
        raw_text: "hello live logview".into(),
        passed_filters: true,
        outcome: EventOutcome::Queued,
        ..Default::default()
    };
    mgr.append(&entry).expect("append log entry");

    // Duplicate IDs while EventLogger is enabled must not create duplicates.
    let act = ActivityEntry {
        id: "ev-live-1".into(),
        timestamp: now,
        platform: "twitch".into(),
        user_name: "alice".into(),
        display_name: "Alice".into(),
        user_id: "u-1".into(),
        roles: Vec::new(),
        text: "hello live logview".into(),
        translated_text: String::new(),
        source_lang: String::new(),
        voice: String::new(),
        kind: "chat".into(),
        outcome: "queued".into(),
        ..Default::default()
    };
    dash.add_activity(act.clone());
    dash.add_activity(act);
    assert_eq!(dash.activities.len(), 1);
    let _ = mgr.close();
}

#[test]
fn dashboard_log_view_fallback_when_logging_disabled() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let _ = session.update_config(|c| c.logging.enabled = false);

    let tmp = tempfile::tempdir().expect("tempdir");
    let db_path = tmp.path().join("dash_disabled.db");
    let backend = Arc::new(SqliteBackend::new(db_path.to_str().unwrap()).expect("sqlite backend"));
    let mgr = Arc::new(EventLogManager::new(
        RetentionPolicy {
            chat_retention_days: 30,
            event_retention_days: 90,
            now: None,
        },
        vec![backend],
    ));
    mgr.set_enabled(false);
    session.set_event_logger(Some(Arc::clone(&mgr)));

    let mut dash = DashboardView::new(Arc::clone(&session));
    dash.add_activity(ActivityEntry {
        id: "fallback-1".into(),
        timestamp: Utc::now(),
        platform: "youtube".into(),
        user_name: "charlie".into(),
        display_name: "Charlie".into(),
        user_id: "u3".into(),
        roles: Vec::new(),
        text: "in-memory fallback message".into(),
        translated_text: String::new(),
        source_lang: String::new(),
        voice: "am_adam".into(),
        kind: "chat".into(),
        outcome: "queued".into(),
        ..Default::default()
    });
    assert_eq!(dash.activities.len(), 1);

    let mut harness = TestUiHarness::default();
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    harness.assert_contains_text("in-memory fallback message");
    let _ = mgr.close();
}

// --- Extended Dashboard tests ---

#[test]
fn tts_mode_labels_summary_and_cycle() {
    assert_eq!(TTS_OUTPUT_MODE_OPTIONS.len(), 3);
    for mode in [TTS_MODE_ALWAYS_ON, TTS_MODE_AUTO_IDLE, TTS_MODE_ALWAYS_OFF] {
        let label = format_tts_output_mode_label(mode);
        assert_eq!(parse_tts_output_mode_label(label), mode);
    }

    assert_eq!(
        format_tts_mode_status_summary(TTS_MODE_ALWAYS_ON, true, false, 15),
        "TTS Speaking Active"
    );
    assert_eq!(
        format_tts_mode_status_summary(TTS_MODE_ALWAYS_OFF, false, false, 15),
        "TTS Muted (Standby)"
    );
    assert!(
        format_tts_mode_status_summary(TTS_MODE_AUTO_IDLE, false, false, 20).contains("20s idle")
    );
    assert!(format_tts_mode_status_summary(TTS_MODE_AUTO_IDLE, true, true, 20).contains("AFK"));
    assert_eq!(
        tts_mode_status_tone(TTS_MODE_AUTO_IDLE, false, false),
        BadgeTone::Amber
    );
    assert_eq!(
        tts_mode_status_tone(TTS_MODE_AUTO_IDLE, true, true),
        BadgeTone::Emerald
    );
    assert_eq!(
        tts_mode_status_tone(TTS_MODE_ALWAYS_OFF, false, false),
        BadgeTone::Slate
    );

    let (session, _ctx, _rt) = create_isolated_test_ui_context();
    let mut dash = DashboardView::new(session);
    assert_eq!(dash.cycle_tts_output_mode(), TTS_MODE_AUTO_IDLE);
    assert_eq!(dash.cycle_tts_output_mode(), TTS_MODE_ALWAYS_OFF);
    assert_eq!(dash.cycle_tts_output_mode(), TTS_MODE_ALWAYS_ON);
}

#[test]
fn quick_speak_controls_validation_pitch_clamp_and_enqueue() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let mut dash = DashboardView::new(Arc::clone(&session));

    // Empty message rejected
    dash.quick_speak.text = "   ".into();
    assert!(dash.quick_speak_submit().is_err());

    // Pitch clamp & NaN/Inf sanitization
    dash.set_quick_speak_pitch(99.0);
    assert_eq!(dash.quick_speak.pitch, 12.0);
    dash.set_quick_speak_pitch(-42.0);
    assert_eq!(dash.quick_speak.pitch, -12.0);
    dash.set_quick_speak_pitch(f32::NAN);
    assert_eq!(dash.quick_speak.pitch, 0.0);
    assert_eq!(format_pitch_label(0.0), "0.0 st");
    assert_eq!(format_pitch_label(2.5), "+2.5 st");
    assert_eq!(format_pitch_label(-3.0), "-3.0 st");

    // Pause queue so the headless test can verify depth before the background worker pops it.
    session.queue().pause();

    // Valid enqueue
    dash.quick_speak.text = "Hello chat!".into();
    dash.quick_speak.voice_id = "af_bella".into();
    dash.quick_speak.speed = 1.25;
    dash.quick_speak.pitch = 2.0;
    let msg = dash.quick_speak_submit().expect("quick speak enqueue");
    assert!(msg.contains("af_bella"));
    assert!(msg.contains("+2.0 st"));
    assert!(dash.quick_speak.text.is_empty());
    assert_eq!(dash.activities.len(), 1);
    assert_eq!(session.queue().depth(), 1);

    let mut harness = TestUiHarness::new(egui::Vec2::new(1280.0, 1080.0));
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    harness.assert_contains_text("Hello chat!");
}

#[test]
fn quick_assign_viewer_voice_and_pitch_clamp_and_link() {
    let (session, _ctx, _rt) = create_isolated_test_ui_context();
    let mut dash = DashboardView::new(Arc::clone(&session));

    // Reject empty username
    dash.quick_assign.username.clear();
    assert!(dash.quick_assign_save().is_err());

    // Create standalone profile with clamped pitch
    dash.quick_assign.platform = "twitch".into();
    dash.quick_assign.username = "StreamerFan".into();
    dash.quick_assign.voice_id = "am_adam".into();
    dash.quick_assign.speed = 1.15;
    dash.set_quick_assign_pitch(25.0);
    assert_eq!(dash.quick_assign.pitch, 12.0);
    dash.quick_assign.ignored = false;

    dash.quick_assign_save().expect("save standalone");
    let cfg = session.config();
    let key = viewer_key("twitch", "StreamerFan");
    let vc = cfg.viewers.get(&key).expect("saved viewer");
    assert_eq!(vc.voice, "am_adam");
    assert!((vc.speed - 1.15).abs() < 0.001);
    assert_eq!(vc.pitch, 12.0);
    assert!(!vc.ignored);

    // Link a second account onto the existing profile
    let existing_key = viewer_key("youtube", "ExistingYT");
    let _ = session.update_config(|c| {
        c.viewers.insert(
            existing_key.clone(),
            ViewerConfig {
                platform: "youtube".into(),
                user_id: "ExistingYT".into(),
                accounts: vec![ViewerAccount {
                    platform: "youtube".into(),
                    user_id: "ExistingYT".into(),
                }],
                voice: "af_sarah".into(),
                speed: 1.0,
                pitch: 0.0,
                nickname: "Existing".into(),
                ignored: false,
                allowed: false,
            },
        );
    });

    dash.quick_assign.link_profile_key = existing_key.clone();
    dash.quick_assign.platform = "kick".into();
    dash.quick_assign.username = "ExistingKick".into();
    dash.quick_assign.voice_id = "af_bella".into();
    dash.set_quick_assign_pitch(-18.0);
    assert_eq!(dash.quick_assign.pitch, -12.0);
    dash.quick_assign.ignored = true;
    dash.quick_assign_save().expect("save linked");

    let updated = session.config();
    let linked = updated.viewers.get(&existing_key).expect("linked viewer");
    assert_eq!(linked.voice, "af_bella");
    assert_eq!(linked.pitch, -12.0);
    assert!(linked.ignored);
    assert_eq!(linked.effective_accounts().len(), 2);

    // Prefill from saved viewer restores pitch & ignored
    dash.prefill_quick_assign("kick", "ExistingKick");
    assert_eq!(dash.quick_assign.pitch, -12.0);
    assert!(dash.quick_assign.ignored);
}

#[test]
fn panic_mute_and_pause_resume_banners() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let mut dash = DashboardView::new(Arc::clone(&session));
    let mut harness = TestUiHarness::default();

    // Pause banner
    session.queue().pause();
    dash.sync_queue_state(true, false);
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    harness.assert_contains_text("Speech Paused");
    harness.assert_contains_text("Resume Speech");

    // Panic banner
    session.panic();
    dash.sync_queue_state(true, true);
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    harness.assert_contains_text("PANIC MUTE ACTIVE");
    harness.assert_contains_text("Unmute & Resume");

    // Clear panic & resume
    session.clear_panic();
    session.queue().resume();
    dash.sync_queue_state(false, false);
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    harness.assert_contains_text("Idle (No speech active)");
}

#[test]
fn handle_event_updates_all_dashboard_state() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let mut dash = DashboardView::new(session);

    let ev = ChatEvent {
        id: "ev-dispatch-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        timestamp: Utc::now(),
        user_name: "viewer1".into(),
        display_name: "ViewerOne".into(),
        text: "EventDispatched works!".into(),
        voice_override: "af_bella".into(),
        ..Default::default()
    };
    dash.handle_event(&UiEvent::EventDispatched {
        event: Box::new(ev),
        outcome: "queued".into(),
    });
    dash.handle_event(&UiEvent::PlatformStatus {
        platform: "twitch".into(),
        status: "connected".into(),
        detail: "#testchannel".into(),
    });
    dash.handle_event(&UiEvent::MicLevel {
        db: -18.5,
        speaking: true,
    });
    dash.handle_event(&UiEvent::TtsModeState {
        mode: TTS_MODE_AUTO_IDLE.into(),
        speaking_active: false,
        user_idle: false,
    });
    dash.handle_event(&UiEvent::SttStatus {
        speaking: false,
        transcribing: true,
        err: String::new(),
    });
    dash.handle_event(&UiEvent::HeldChanged);

    assert_eq!(dash.activities.len(), 1);
    assert_eq!(dash.activities[0].text, "EventDispatched works!");
    let tw = dash
        .platforms
        .iter()
        .find(|p| p.platform == "twitch")
        .unwrap();
    assert_eq!(tw.status, "connected");
    assert_eq!(tw.detail, "#testchannel");
    assert!((dash.mic_status.db - (-18.5)).abs() < 0.01);
    assert!(dash.mic_status.speaking);
    assert_eq!(dash.tts_mode, TTS_MODE_AUTO_IDLE);
    assert!(!dash.tts_speaking_active);
    assert!(!dash.user_idle);
    assert!(dash.stt_status.transcribing);
    assert!(dash.held_dirty);

    let mut harness = TestUiHarness::new(egui::Vec2::new(1280.0, 1080.0));
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    harness.assert_contains_text("EventDispatched works!");
    harness.assert_contains_text("STT: Transcribing");
    harness.assert_contains_text("MIC LIVE");
    harness.assert_contains_text("At Computer");
}

#[test]
fn activity_ring_buffer_bounded_and_demo_data_renders() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let mut dash = DashboardView::new(session);

    for i in 0..(MAX_ACTIVITIES + 15) {
        dash.add_activity(ActivityEntry {
            id: format!("id-{i}"),
            timestamp: Utc::now(),
            platform: "twitch".into(),
            user_name: format!("user{i}"),
            display_name: format!("User{i}"),
            user_id: format!("u{i}"),
            roles: Vec::new(),
            text: format!("msg {i}"),
            translated_text: String::new(),
            source_lang: String::new(),
            voice: String::new(),
            kind: "chat".into(),
            outcome: "queued".into(),
            ..Default::default()
        });
    }
    assert_eq!(dash.activities.len(), MAX_ACTIVITIES);
    assert_eq!(dash.activities.first().unwrap().id, "id-15");

    dash.seed_demo_data();
    let mut harness = TestUiHarness::new(egui::Vec2::new(1280.0, 1080.0));
    harness.run_frame(|ui| dash.ui(ui, &mut ctx));
    harness.assert_contains_text("AliceDev");
    harness.assert_contains_text("Held AutoMod Messages");
    harness.assert_contains_text("NewViewer42");
    harness.assert_contains_text("OBS: Connected");
    harness.assert_contains_text("Remote: CUDA");
}

#[test]
fn format_speaking_text_and_navigation_intent() {
    let item = QueueItem {
        id: "q1".into(),
        event: Some(ChatEvent {
            user_name: "alice".into(),
            display_name: "Alice".into(),
            platform: "twitch".into(),
            ..Default::default()
        }),
        text: "hi there".into(),
        voice_id: "af_bella".into(),
        speed: 1.25,
        pitch: 0.0,
        enqueued_at: None,
        priority: 1,
        output_id: String::new(),
        spatial: None,
        is_alert_template: false,
    };
    let s = format_speaking_text_for_item(&item, false, false);
    assert!(s.contains("Speaking"));
    assert!(s.contains("Alice"));
    assert!(s.contains("hi there"));
    assert!(s.contains("1.25x"));
    assert!(format_speaking_text_for_item(&item, true, false).starts_with("Paused"));
    assert!(format_speaking_text_for_item(&item, false, true).contains("Mic Active"));

    let (_session, mut ctx, _rt) = create_isolated_test_ui_context();
    ctx.navigate(TopNavRequest::SettingsSection("twitch".into()));
    assert_eq!(
        ctx.pending_nav_tab,
        Some(TopNavRequest::SettingsSection("twitch".into()))
    );
}
