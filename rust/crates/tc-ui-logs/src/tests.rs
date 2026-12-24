//! Comprehensive headless unit tests for `tc-ui-logs`.
//! Strictly isolated: uses `tc_ui_kit::create_isolated_test_ui_context()` and `tempfile::tempdir()`.

use std::sync::Arc;
use std::time::Instant;

use chrono::Utc;
use egui::Vec2;
use tc_chat::{EmoteSpan, Event as ChatEvent, EventKind};
use tc_config::{Config, LiveLogPreset};
use tc_eventlog::{
    Entry, EventOutcome, Manager as EventLogManager, OutcomeUpdate, RetentionPolicy, SqliteBackend,
};
use tc_ui_kit::{create_isolated_test_ui_context, TestUiHarness, UiEvent};

use crate::{
    build_structured_session_summary, entry_matches_view_filter, outcome_pill_meta,
    parse_chat_tts_overlay_style, platform_badge_meta, render_log_row, resolve_effective_log_style,
    resolve_name_color, resolve_row_bg, role_badge_meta, row_height_for_density, ChatComposerState,
    ChatTTSOverlayStyle, ChatTarget, LiveLogWindowState, LogDensity, LogEventKindFilter,
    LogOutcomeFilter, LogPlatformFilter, LogRowMedia, LogStyleEditor, LogsSubTab, LogsView,
    ModerationBarState, PlatformEventColors, SessionSummaryModal, SessionSummaryStatus,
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

    let style = ChatTTSOverlayStyle {
        bg_color: "#111827".to_string(),
        text_color: "#f8fafc".to_string(),
        show_user_avatars: false,
        platform_badge_mode: "both".to_string(),
        show_platform_tag: true,
        font_scale: 115.0,
        ..Default::default()
    };
    let json = style.marshal_json_string();
    let roundtrip = parse_chat_tts_overlay_style(&json);
    assert_eq!(roundtrip.bg_color, "#111827");
    assert_eq!(roundtrip.platform_badge_mode, "both");
    assert!(!roundtrip.show_user_avatars);
    assert!((roundtrip.font_scale - 115.0).abs() < 0.01);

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

    let mut editor = LogStyleEditor::new(ChatTTSOverlayStyle::default());
    harness.run_frame(|ui| {
        editor.ui(ui);
    });
    harness.assert_contains_text("Log Appearance & Colors");
    editor.reset_to_defaults();
    assert!(editor.dirty);
    assert!(!editor.synced_with_overlay);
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

#[test]
fn logs_view_and_live_windows_auto_load_from_sqlite_db() {
    let dir = tempfile::tempdir().expect("tempdir");
    let db_path = dir.path().join("events.db");
    let backend = Arc::new(SqliteBackend::new(db_path.to_str().unwrap()).expect("sqlite backend"));
    let mgr = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![backend],
    ));

    let base = Utc::now() - chrono::Duration::minutes(10);

    let sess1 = mgr
        .start_session(Some(base), "twitch", "towncrier")
        .expect("start sess1");
    let mut e1 = sample_entry(
        "s1-1",
        "twitch",
        "message",
        "OldViewer",
        "Session one hello",
        EventOutcome::Spoken,
        sess1.id,
    );
    e1.created_at = Some(base + chrono::Duration::seconds(1));
    mgr.append(&e1).expect("append e1");
    mgr.end_session(sess1.id, Some(base + chrono::Duration::seconds(30)))
        .expect("end sess1");

    let sess2 = mgr
        .start_session(
            Some(base + chrono::Duration::minutes(2)),
            "twitch",
            "towncrier",
        )
        .expect("start sess2");
    let mut e2_bot = sample_entry(
        "s2-bot",
        "twitch",
        "message",
        "NightBot",
        "!uptime bot reply",
        EventOutcome::DroppedBot,
        sess2.id,
    );
    e2_bot.roles.push("bot".to_string());
    e2_bot.created_at = Some(base + chrono::Duration::minutes(2) + chrono::Duration::seconds(1));
    mgr.append(&e2_bot).expect("append e2_bot");

    let mut e2_user = sample_entry(
        "s2-user",
        "twitch",
        "message",
        "RealViewer",
        "Session two message",
        EventOutcome::Spoken,
        sess2.id,
    );
    e2_user.created_at = Some(base + chrono::Duration::minutes(2) + chrono::Duration::seconds(5));
    mgr.append(&e2_user).expect("append e2_user");
    mgr.end_session(sess2.id, Some(base + chrono::Duration::minutes(3)))
        .expect("end sess2");

    // Newer offline message with session_id = 0
    let mut offline = sample_entry(
        "off-1",
        "twitch",
        "message",
        "OfflineChatter",
        "Newest offline msg",
        EventOutcome::Queued,
        0,
    );
    offline.created_at = Some(base + chrono::Duration::minutes(5));
    mgr.append(&offline).expect("append offline");

    let (session, _ui_ctx, _rt) = create_isolated_test_ui_context();
    let _ = session.update_config(|c: &mut Config| {
        c.logging.chat_scroll_direction = "down".to_string();
    });
    session.set_event_logger(Some(Arc::clone(&mgr)));

    // LogsView::new auto-loads SQLite rows chronologically without manual refresh.
    let mut view = LogsView::new(session);
    assert_eq!(view.latest_session_id, sess2.id);
    assert!(!view.filter.newest_at_bottom);
    assert_eq!(view.entries().len(), 4);
    assert_eq!(view.entries()[0].id, "s1-1");
    assert_eq!(view.entries()[3].id, "off-1");

    // Open "Latest Session" preset (hide_bots = true) -> queries Session #2 independently!
    let latest_preset = LiveLogPreset {
        id: "preset-latest".to_string(),
        name: "Latest Session".to_string(),
        session_mode: "latest".to_string(),
        hide_bots: true,
        show_stt: true,
        platform: "All Platforms".to_string(),
        ..Default::default()
    };
    view.open_live_window(latest_preset);
    let win_latest = view.open_live_windows()[0].clone();
    let own = win_latest
        .own_entries
        .as_ref()
        .expect("detached window must load own_entries from SQLite");
    assert_eq!(own.len(), 1);
    assert_eq!(own[0].id, "s2-user");

    // Open "All Events" inheriting chat_scroll_direction = "down" (newest at top).
    let all_preset = LiveLogPreset {
        id: "preset-all".to_string(),
        name: "All Events".to_string(),
        session_mode: "all".to_string(),
        hide_bots: false,
        show_stt: true,
        platform: "All Platforms".to_string(),
        ..Default::default()
    };
    view.open_live_window(all_preset);
    assert!(!view.open_live_windows()[1].filter.newest_at_bottom);

    let mut harness = TestUiHarness::new(Vec2::new(820.0, 520.0));
    let latest_sid = view.latest_session_id;
    let main_entries = view.entries().to_vec();
    let mut win_all = view.open_live_windows()[1].clone();
    harness.run_frame(|ui| {
        win_all.ui(ui, &main_entries, latest_sid);
    });
    harness.assert_contains_text("All Events");
    harness.assert_contains_text("4 rows");
    harness.assert_contains_text("Newest offline msg");
    // Verify newest row renders above oldest row when scroll direction is "down".
    fn find_text_y(shapes: &[egui::Shape], needle: &str) -> Option<f32> {
        for shape in shapes {
            match shape {
                egui::Shape::Text(t) if t.galley.job.text.contains(needle) => return Some(t.pos.y),
                egui::Shape::Vec(v) => {
                    if let Some(y) = find_text_y(v, needle) {
                        return Some(y);
                    }
                }
                _ => {}
            }
        }
        None
    }
    let y_newest = find_text_y(&harness.last_shapes, "Newest offline msg").expect("newest y");
    let y_oldest = find_text_y(&harness.last_shapes, "Session one hello").expect("oldest y");
    assert!(
        y_newest < y_oldest,
        "expected newest ({y_newest}) above oldest ({y_oldest}) when scroll_direction == down"
    );

    // Live append + outcome transition via EventLogManager updates both main view and pop-outs with zero dupes.
    let mut live_entry = sample_entry(
        "live-99",
        "twitch",
        "message",
        "LiveFan",
        "Incoming live msg",
        EventOutcome::Queued,
        sess2.id,
    );
    live_entry.created_at = Some(base + chrono::Duration::minutes(6));
    mgr.append(&live_entry).expect("append live");
    mgr.update_outcome(
        "live-99",
        &OutcomeUpdate {
            spoken: true,
            outcome: EventOutcome::Spoken,
            outcome_detail: "done".to_string(),
            speed: 1.15,
            updated_at: Some(Utc::now()),
        },
    )
    .expect("update outcome");

    view.poll_live_updates(None);
    assert_eq!(
        view.entries().iter().filter(|e| e.id == "live-99").count(),
        1
    );
    let main_live = view
        .entries()
        .iter()
        .find(|e| e.id == "live-99")
        .expect("main live entry");
    assert_eq!(main_live.outcome, EventOutcome::Spoken);
    assert!(main_live.spoken);

    let win_latest_own = view.open_live_windows()[0]
        .own_entries
        .as_ref()
        .expect("own_entries");
    assert_eq!(
        win_latest_own.iter().filter(|e| e.id == "live-99").count(),
        1
    );
    let win_live = win_latest_own
        .iter()
        .find(|e| e.id == "live-99")
        .expect("win live entry");
    assert_eq!(win_live.outcome, EventOutcome::Spoken);
    assert!(win_live.spoken);
}

#[test]
fn chat_overlay_style_sync_and_row_color_resolution() {
    let mut cfg = Config::default();
    let overlay_style = ChatTTSOverlayStyle {
        bg_color: "#101828".to_string(),
        show_user_avatars: true,
        platform_badge_mode: "both".to_string(),
        platform_row_colors: true,
        platform_bg_twitch: "#221133".to_string(),
        platform_bg_youtube: "#331111".to_string(),
        platform_bg_kick: "#112811".to_string(),
        platform_bg_tiktok: "#112233".to_string(),
        event_type_colors: true,
        event_colors_by_platform: true,
        use_user_name_colors: true,
        platform_name_colors: true,
        platform_event_colors: [(
            "twitch".to_string(),
            PlatformEventColors {
                positive: "#4c1d95".to_string(),
                actionable: "#78350f".to_string(),
                mod_color: "#7f1d1d".to_string(),
            },
        )]
        .into_iter()
        .collect(),
        ..Default::default()
    };
    cfg.websocket.overlay_style_json = overlay_style.marshal_json_string();
    // Default use_chat_overlay_style is None -> mirrors overlay_style_json!
    assert!(cfg.logging.effective_use_chat_overlay_style());
    let eff = resolve_effective_log_style(&cfg);
    assert_eq!(eff.bg_color, "#101828");
    assert!(eff.show_user_avatars);
    assert_eq!(eff.platform_badge_mode, "both");

    // Un-syncing reads cfg.logging.log_style_json independently.
    cfg.logging.set_use_chat_overlay_style(false);
    cfg.logging.log_style_json = ChatTTSOverlayStyle {
        bg_color: "#090d16".to_string(),
        platform_badge_mode: "icon".to_string(),
        show_user_avatars: false,
        ..Default::default()
    }
    .marshal_json_string();
    let custom = resolve_effective_log_style(&cfg);
    assert_eq!(custom.bg_color, "#090d16");
    assert_eq!(custom.platform_badge_mode, "icon");
    assert!(!custom.show_user_avatars);

    // Row background precedence: selected > event (per-platform) > platform bg > bg_color
    let tw_chat = sample_entry("1", "twitch", "message", "A", "hi", EventOutcome::Spoken, 1);
    let tw_sub = sample_entry("2", "twitch", "sub", "B", "sub!", EventOutcome::Spoken, 1);
    let held = sample_entry(
        "3",
        "twitch",
        "message",
        "C",
        "held",
        EventOutcome::HeldForReview,
        1,
    );
    assert_eq!(
        resolve_row_bg(&tw_chat, 0, false, &eff),
        tc_ui_kit::parse_hex_color("#221133").unwrap()
    );
    assert_eq!(
        resolve_row_bg(&tw_sub, 0, false, &eff),
        tc_ui_kit::parse_hex_color("#4c1d95").unwrap()
    );
    assert_eq!(
        resolve_row_bg(&held, 0, false, &eff),
        tc_ui_kit::parse_hex_color("#78350f").unwrap()
    );
    assert_eq!(
        resolve_row_bg(&tw_chat, 0, true, &eff),
        tc_ui_kit::COLOR_RAIL_ACTIVE_BG
    );

    // Chatter color overrides platform name color when use_user_name_colors is true.
    let mut colored_user = tw_chat.clone();
    colored_user.user_color = "#F472B6".to_string();
    let bg = resolve_row_bg(&colored_user, 0, false, &eff);
    assert_eq!(
        resolve_name_color(&colored_user, bg, &eff),
        tc_ui_kit::parse_hex_color("#F472B6").unwrap()
    );
    assert_eq!(
        resolve_name_color(&tw_chat, bg, &eff),
        tc_ui_kit::parse_hex_color("#B983FF").unwrap()
    );
}

#[test]
fn log_row_renders_avatar_fallback_inline_emote_and_svg_icons() {
    let (_session, ui_ctx, _rt) = create_isolated_test_ui_context();
    let emote_url = "https://example.com/emote-pog.svg";
    let avatar_url = "https://example.com/avatar-alice.svg";
    ui_ctx.media.emotes.insert(
        emote_url,
        tc_ui_kit::decode_image_bytes(
            br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="10" fill="#F59E0B"/></svg>"##,
        )
        .expect("decode emote"),
    );
    ui_ctx.media.avatars.insert(
        avatar_url,
        tc_ui_kit::decode_image_bytes(
            br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect width="24" height="24" fill="#38BDF8"/></svg>"##,
        )
        .expect("decode avatar"),
    );

    let mut e_with_media = sample_entry(
        "m-media",
        "twitch",
        "message",
        "Alice",
        "Hello PogChamp world",
        EventOutcome::Spoken,
        1,
    );
    e_with_media.avatar_url = avatar_url.to_string();
    e_with_media.roles = vec!["moderator".to_string()];
    e_with_media.emotes = vec![EmoteSpan {
        start: 6,
        end: 14,
        id: "305954156".to_string(),
        name: "PogChamp".to_string(),
        url: emote_url.to_string(),
        ..Default::default()
    }];
    e_with_media.outcome_detail = "Processed on Remote LAN".to_string();

    let e_fallback_avatar = sample_entry(
        "m-no-avatar",
        "kick",
        "follow",
        "Zed",
        "Followed!",
        EventOutcome::Spoken,
        1,
    );

    let style = ChatTTSOverlayStyle {
        show_user_avatars: true,
        platform_badge_mode: "both".to_string(),
        show_status_icon: true,
        platform_row_colors: true,
        event_type_colors: true,
        ..Default::default()
    };
    let row_media = LogRowMedia {
        media: &ui_ctx.media,
        rt: Some(&ui_ctx.rt),
        animate_emotes: true,
    };

    let mut harness = TestUiHarness::new(Vec2::new(1000.0, 240.0));
    harness.run_frame(|ui| {
        render_log_row(
            ui,
            &e_with_media,
            0,
            40.0,
            LogDensity::Comfortable,
            1.0,
            false,
            false,
            &style,
            &row_media,
        );
        render_log_row(
            ui,
            &e_fallback_avatar,
            1,
            40.0,
            LogDensity::Comfortable,
            1.0,
            false,
            false,
            &style,
            &row_media,
        );
    });

    // Must render inline emote image instead of legacy "[1 emote]" text pill.
    harness.assert_not_contains_text("emote]");
    harness.assert_contains_text("Alice:");
    harness.assert_contains_text("Zed:");
    // Monogram fallback rendered for Zed (no avatar URL).
    harness.assert_contains_text("Z");

    // Verify distinct GPU textures were loaded for circular avatar and inline emote,
    // and that textured meshes were emitted (SVG icons + avatar + emote).
    assert!(ui_ctx.media.avatars.get_image(avatar_url).is_some());
    assert!(ui_ctx.media.emotes.get_image(emote_url).is_some());
    fn count_textured_quads(shapes: &[egui::Shape]) -> usize {
        shapes
            .iter()
            .map(|s| match s {
                egui::Shape::Mesh(m) if m.texture_id != egui::TextureId::default() => 1,
                egui::Shape::Rect(r) if r.fill_texture_id() != egui::TextureId::default() => 1,
                egui::Shape::Vec(v) => count_textured_quads(v),
                _ => 0,
            })
            .sum()
    }
    let textured = count_textured_quads(&harness.last_shapes);
    assert!(
        textured >= 10,
        "expected >= 10 textured quads (SVG icons + avatar + emote), got {textured}"
    );
}
