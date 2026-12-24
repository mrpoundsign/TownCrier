//! Comprehensive headless unit tests for `tc-ui-logs`.
//! Strictly isolated: uses `tc_ui_kit::create_isolated_test_ui_context()` and `tempfile::tempdir()`.

use std::sync::Arc;
use std::time::Instant;

use chrono::Utc;
use egui::Vec2;
use tc_chat::{EmoteSpan, Event as ChatEvent, EventKind};
use tc_config::{Config, LiveLogPreset};
use tc_eventlog::{
    Entry, EventOutcome, Manager as EventLogManager, RetentionPolicy, SqliteBackend,
};
use tc_ui_kit::{create_isolated_test_ui_context, TestUiHarness, UiEvent};

use crate::{
    build_structured_session_summary, entry_matches_view_filter, outcome_pill_meta,
    platform_badge_meta, role_badge_meta, row_height_for_density, ChatComposerState, ChatTarget,
    LiveLogWindowState, LogDensity, LogEventKindFilter, LogOutcomeFilter, LogPlatformFilter,
    LogStyleEditor, LogStyleSettings, LogsSubTab, LogsView, ModerationBarState,
    SessionSummaryModal, SessionSummaryStatus,
};

fn sample_entry(
    id: &str,
    platform: &str,
    kind: &str,
    user: &str,
    text: &str,
    outcome: EventOutcome,
    session_id: i64,
) -> Entry {
    Entry {
        id: id.to_string(),
        session_id,
        created_at: Some(Utc::now()),
        platform: platform.to_string(),
        channel: "towncrier".to_string(),
        kind: kind.to_string(),
        user_id: format!("uid-{user}"),
        user_name: user.to_ascii_lowercase(),
        display_name: user.to_string(),
        raw_text: text.to_string(),
        spoken: outcome == EventOutcome::Spoken,
        passed_filters: matches!(
            outcome,
            EventOutcome::Spoken | EventOutcome::Queued | EventOutcome::Skipped
        ),
        outcome,
        ..Default::default()
    }
}

#[test]
fn virtualized_10000_rows_render_cleanly_in_headless_harness() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = LogsView::new(session);
    view.seed_demo_data(10_000);
    assert_eq!(view.entries().len(), 10_000);
    assert_eq!(view.filtered_count(), 10_000);

    let mut harness = TestUiHarness::new(Vec2::new(1280.0, 800.0));
    let start = Instant::now();
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    let elapsed = start.elapsed();

    // Two frames of 10,000 rows should complete quickly because show_rows only paints visible rows.
    assert!(
        elapsed.as_secs_f32() < 5.0,
        "10k virtualized render took too long: {elapsed:?}"
    );
    harness.assert_contains_text("Event Logs");
    harness.assert_contains_text("10000 shown");
    assert!(harness.collected_texts().len() < 400);
}

#[test]
fn search_platform_kind_outcome_and_session_filtering() {
    let (session, _ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = LogsView::new(session);

    let mut bot_entry = sample_entry(
        "m-bot",
        "twitch",
        "message",
        "NightBot",
        "!uptime command",
        EventOutcome::DroppedBot,
        1,
    );
    bot_entry.roles.push("bot".to_string());

    let mut translated_entry = sample_entry(
        "m-yt",
        "youtube",
        "message",
        "SakuraJP",
        "こんにちは",
        EventOutcome::Spoken,
        2,
    );
    translated_entry.translated_text = "Good evening streamer".to_string();
    translated_entry.source_lang = "ja".to_string();

    let stt_entry = sample_entry(
        "m-stt",
        "local",
        "stt",
        "Mic",
        "Welcome back everyone",
        EventOutcome::Stt,
        2,
    );

    let held_entry = sample_entry(
        "m-held",
        "kick",
        "message",
        "SketchyUser",
        "free crypto link",
        EventOutcome::HeldForReview,
        2,
    );

    let err_entry = sample_entry(
        "m-err",
        "tiktok",
        "cheer",
        "BigTipper",
        "100 coins",
        EventOutcome::ErrorTts,
        2,
    );

    view.push_entries(vec![
        bot_entry,
        translated_entry,
        stt_entry,
        held_entry,
        err_entry,
    ]);
    assert_eq!(view.filtered_count(), 5);

    // Search matches translated subtitle
    view.filter.search_query = "evening streamer".to_string();
    view.handle_event(&UiEvent::ConfigChanged);
    assert_eq!(view.filtered_count(), 1);
    view.filter.reset_filters();

    // Platform filter: YouTube only
    view.filter.platforms = LogPlatformFilter::from_single_platform("youtube");
    view.filter.show_stt = false;
    assert_eq!(
        view.entries()
            .iter()
            .filter(|e| entry_matches_view_filter(e, &view.filter, 2))
            .count(),
        1
    );

    // Outcome filter: Held only
    view.filter.reset_filters();
    view.filter.outcome = LogOutcomeFilter::Held;
    assert_eq!(
        view.entries()
            .iter()
            .filter(|e| entry_matches_view_filter(e, &view.filter, 2))
            .count(),
        1
    );

    // Outcome filter: Error only
    view.filter.outcome = LogOutcomeFilter::Error;
    assert_eq!(
        view.entries()
            .iter()
            .filter(|e| entry_matches_view_filter(e, &view.filter, 2))
            .count(),
        1
    );

    // Hide bots
    view.filter.reset_filters();
    view.filter.hide_bots = true;
    assert_eq!(
        view.entries()
            .iter()
            .filter(|e| entry_matches_view_filter(e, &view.filter, 2))
            .count(),
        4
    );

    // Kind filter: STT only
    view.filter.reset_filters();
    view.filter.kind = LogEventKindFilter::Stt;
    assert_eq!(
        view.entries()
            .iter()
            .filter(|e| entry_matches_view_filter(e, &view.filter, 2))
            .count(),
        1
    );

    // Session filter: latest (session 2)
    view.filter.reset_filters();
    view.filter.selected_session_id = -1;
    assert_eq!(
        view.entries()
            .iter()
            .filter(|e| entry_matches_view_filter(e, &view.filter, 2))
            .count(),
        4
    );
}

#[test]
fn live_log_window_preset_and_style_editor() {
    let preset = LiveLogPreset {
        id: "preset-tw-alerts".to_string(),
        name: "Twitch Alerts".to_string(),
        session_mode: "latest".to_string(),
        hide_bots: true,
        show_summary: true,
        show_chat_input: true,
        show_stt: false,
        platform: "Twitch".to_string(),
        event_type: "Alerts Only".to_string(),
        outcome: "All Statuses".to_string(),
        chat_scale: 120,
        ..Default::default()
    };

    let mut style = LogStyleSettings {
        font_size: 15.0,
        opacity: 0.85,
        bg_color: "#111827".to_string(),
        text_color: "#F8FAFC".to_string(),
        show_timestamps: true,
        show_avatars: false,
        show_stt: false,
        show_badges: true,
        ..Default::default()
    };
    let json = style.to_json_string();
    let roundtrip = LogStyleSettings::from_json_str(&json);
    assert_eq!(roundtrip.bg_color, "#111827");
    assert_eq!(roundtrip.font_size, 15.0);
    assert!(!roundtrip.show_avatars);
    assert!(!roundtrip.show_stt);
    style.opacity = 5.0;
    assert_eq!(style.clamped().opacity, 1.0);
    assert_eq!(style.bg_color32().a(), 255);

    let mut win = LiveLogWindowState::from_preset(preset.clone(), roundtrip);
    assert!(win.open);
    assert!(win.composer.visible);
    assert_eq!(win.composer.target, ChatTarget::Twitch);
    assert_eq!(win.filter.selected_session_id, -1);
    assert!((win.filter.font_scale - 1.2).abs() < 0.01);

    let entries = vec![
        sample_entry(
            "tw-sub",
            "twitch",
            "sub",
            "SubFan",
            "Subscribed!",
            EventOutcome::Spoken,
            1,
        ),
        sample_entry(
            "yt-chat",
            "youtube",
            "message",
            "Viewer",
            "ignored by preset",
            EventOutcome::Spoken,
            1,
        ),
    ];

    let mut harness = TestUiHarness::new(Vec2::new(820.0, 520.0));
    harness.run_frame(|ui| {
        win.ui(ui, &entries, 1);
    });
    harness.assert_contains_text("Twitch Alerts");
    harness.assert_contains_text("1 rows");
    harness.assert_contains_text("SubFan");
    harness.assert_not_contains_text("ignored by preset");

    let mut editor = LogStyleEditor::new(LogStyleSettings::default());
    harness.run_frame(|ui| {
        editor.ui(ui);
    });
    harness.assert_contains_text("Log Appearance & Colors");
    editor.reset_to_defaults();
    assert!(editor.dirty);
}

#[test]
fn moderation_bar_state_and_held_banner_render() {
    let mut mod_state = ModerationBarState::new();
    let held = sample_entry(
        "held-1",
        "twitch",
        "message",
        "ModTarget",
        "questionable message",
        EventOutcome::HeldForReview,
        1,
    );

    assert!(!mod_state.is_user_muted("twitch", "ModTarget"));
    assert!(mod_state.toggle_user_mute("twitch", "ModTarget"));
    assert!(mod_state.is_user_muted("twitch", "modtarget"));
    assert!(!mod_state.toggle_user_mute("twitch", "ModTarget"));

    mod_state.select_entry(Some(held.id.clone()));
    assert_eq!(mod_state.active_entry_id(), Some("held-1"));

    let mut harness = TestUiHarness::new(Vec2::new(1024.0, 400.0));
    harness.run_frame(|ui| {
        let held_refs = vec![&held];
        let _ = mod_state.ui_held_banner(ui, &held_refs);
        let _ = mod_state.ui_inline_bar(ui, &held);
    });
    harness.assert_contains_text("HELD FOR REVIEW (1)");
    harness.assert_contains_text("Approve");
    harness.assert_contains_text("Deny");
    harness.assert_contains_text("Timeout 60s");
    harness.assert_contains_text("Timeout 600s");
    harness.assert_contains_text("Ban");
    harness.assert_contains_text("Copy Text");
    harness.assert_contains_text("Replay TTS");
}

#[test]
fn chat_composer_reply_target_and_submit() {
    let mut composer = ChatComposerState::new();
    assert!(composer.take_submit().is_none());

    composer.set_reply_to(
        "msg-42".to_string(),
        "kick".to_string(),
        "KickFan".to_string(),
        "Great play!",
    );
    assert_eq!(composer.target, ChatTarget::Kick);
    assert_eq!(
        composer.reply_to.as_ref().map(|r| r.message_id.as_str()),
        Some("msg-42")
    );

    let mut harness = TestUiHarness::new(Vec2::new(900.0, 200.0));
    harness.run_frame(|ui| {
        let _ = composer.ui(ui, "test_composer");
    });
    harness.assert_contains_text("REPLY");
    harness.assert_contains_text("@KickFan");

    composer.draft = "Thanks for watching!".to_string();
    let req = composer.take_submit().expect("expected submit request");
    assert_eq!(req.target, ChatTarget::Kick);
    assert_eq!(req.text, "Thanks for watching!");
    assert_eq!(req.reply_to_msg_id, "msg-42");
    assert!(composer.draft.is_empty());
    assert!(composer.reply_to.is_none());
    assert_eq!(composer.history.len(), 1);
}

#[test]
fn handle_event_dispatched_and_row_metadata() {
    let (session, _ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = LogsView::new(session);

    let ev = ChatEvent {
        id: "ev-99".to_string(),
        platform: "twitch".to_string(),
        channel: "towncrier".to_string(),
        kind: EventKind::Message,
        timestamp: Utc::now(),
        user_id: "u-99".to_string(),
        user_name: "alice".to_string(),
        display_name: "Alice".to_string(),
        roles: vec!["moderator".to_string()],
        text: "PogChamp hello world".to_string(),
        emote_spans: vec![EmoteSpan {
            start: 0,
            end: 8,
            id: "305954156".to_string(),
            name: "PogChamp".to_string(),
            ..Default::default()
        }],
        ..Default::default()
    };

    view.handle_event(&UiEvent::EventDispatched {
        event: Box::new(ev),
        outcome: "spoken".to_string(),
    });

    assert_eq!(view.event_dispatched_count, 1);
    assert_eq!(view.entries().len(), 1);
    let e = &view.entries()[0];
    assert_eq!(outcome_pill_meta(e).0, "spoken");
    assert_eq!(platform_badge_meta(e).0, "TW");
    assert_eq!(role_badge_meta("moderator").map(|m| m.0), Some("MOD"));
    assert_eq!(e.emotes.len(), 1);

    assert_eq!(row_height_for_density(LogDensity::Compact, 1.0), 26.0);
    assert!(row_height_for_density(LogDensity::Expanded, 1.5) > 70.0);
}

#[test]
fn summary_modal_and_custom_generator() {
    let entries = vec![
        sample_entry(
            "1",
            "twitch",
            "message",
            "Alice",
            "hi",
            EventOutcome::Spoken,
            7,
        ),
        sample_entry(
            "2",
            "twitch",
            "sub",
            "Bob",
            "resub!",
            EventOutcome::Spoken,
            7,
        ),
        sample_entry(
            "3",
            "youtube",
            "cheer",
            "Carol",
            "bits",
            EventOutcome::Skipped,
            7,
        ),
    ];

    let md = build_structured_session_summary(&entries, 7);
    assert!(md.contains("Session #7 Summary"));
    assert!(md.contains("**Total Entries:** 3"));
    assert!(md.contains("**Unique Chatters:** 3"));
    assert!(md.contains("@Alice"));

    let mut modal = SessionSummaryModal::new();
    modal.open_and_generate(&entries, 7, "Session #7".to_string());
    assert!(modal.open);
    assert_eq!(modal.status, SessionSummaryStatus::Ready);

    let mut h = TestUiHarness::new(Vec2::new(1000.0, 700.0));
    h.run_frames(2, |ui| {
        let _ = modal.ui(ui.ctx());
    });
    h.assert_contains_text("Session Summary");
    h.assert_contains_text("Copy Summary");

    modal.set_generator(Some(Arc::new(|_entries, _sid| {
        Err("Ollama offline".to_string())
    })));
    modal.open_and_generate(&entries, 7, "Session #7".to_string());
    assert_eq!(
        modal.status,
        SessionSummaryStatus::Error("Ollama offline".to_string())
    );
}

#[test]
fn sqlite_backed_eventlog_integration_and_tabs() {
    let dir = tempfile::tempdir().expect("tempdir");
    let db_path = dir.path().join("events.db");
    let backend = Arc::new(SqliteBackend::new(db_path.to_str().unwrap()).expect("sqlite backend"));
    let mgr = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![backend],
    ));

    let sess = mgr
        .start_session(None, "twitch", "towncrier")
        .expect("start session");
    mgr.append(&sample_entry(
        "db-1",
        "twitch",
        "message",
        "Tester",
        "Hello from SQLite!",
        EventOutcome::Spoken,
        sess.id,
    ))
    .expect("append");

    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session.set_event_logger(Some(mgr));
    let _ = session.update_config(|c: &mut Config| {
        c.logging.show_chat_input = true;
    });

    let mut view = LogsView::new(session);
    view.refresh_from_store(50);
    assert_eq!(view.entries().len(), 1);
    assert_eq!(view.entries()[0].raw_text, "Hello from SQLite!");

    let preset = view.presets[0].clone();
    view.open_live_window(preset);
    assert_eq!(view.open_live_windows().len(), 1);

    let mut harness = TestUiHarness::new(Vec2::new(1280.0, 820.0));
    view.active_tab = LogsSubTab::LiveLogs;
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Saved Live Log Views");

    view.active_tab = LogsSubTab::Appearance;
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Log Appearance & Colors");
}
