//! Headless UI unit tests for `tc-ui-settings`:
//! mirrors Go `settings_search_test.go`, `settings_sidebar_test.go`,
//! section navigation/rendering, event forwarding, and dynamic plugin sub-tab syncing.

use std::time::Duration;

use egui::{Event, Key, Modifiers};
use tc_pluginhost::{Manager as PluginManager, Options as PluginHostOptions};
use tc_ui_kit::{create_isolated_test_ui_context, TestUiHarness, UiEvent};

use crate::{
    build_settings_search_index, rank_settings_search_entries, SettingsSection, SettingsView,
    SidebarGroup,
};

#[test]
fn search_index_covers_required_keywords_and_ranking() {
    let plugin_views = vec![("demo.uuid:panel".to_string(), "Demo Config".to_string())];
    let idx = build_settings_search_index(&plugin_views);
    assert!(!idx.is_empty(), "expected non-empty settings search index");

    let queries = [
        ("pitch", SettingsSection::TextToSpeech),
        ("semitones", SettingsSection::TextToSpeech),
        ("wazero cache", SettingsSection::Plugins),
        ("tiktok likes popup", SettingsSection::ObsOverlays),
        ("hotkeys", SettingsSection::General),
        ("spatial audio", SettingsSection::AudioDevices),
        ("hrtf", SettingsSection::AudioDevices),
        ("backups", SettingsSection::LogsBackups),
        ("whisper", SettingsSection::SpeechRecognition),
        ("stream deck", SettingsSection::General),
        ("ignore broadcaster", SettingsSection::RulesSafety),
        (
            "demo config",
            SettingsSection::PluginView("demo.uuid:panel".to_string()),
        ),
    ];

    for (query, expected) in queries {
        let matches = rank_settings_search_entries(&idx, query, 12);
        assert!(
            !matches.is_empty(),
            "expected search matches for query {query:?}"
        );
        assert!(
            matches.iter().any(|m| m.section == expected),
            "expected query {query:?} to match section {expected:?}, got {:?}",
            matches.iter().map(|m| &m.section).collect::<Vec<_>>()
        );
    }

    // Streamer.bot keyword resolves to General or TikTok bridge
    let sb = rank_settings_search_entries(&idx, "streamer.bot", 12);
    assert!(
        !sb.is_empty(),
        "expected matches for 'streamer.bot' keyword"
    );

    // Unknown query yields 0 results
    assert!(rank_settings_search_entries(&idx, "nonexistentxyzsetting", 12).is_empty());

    // Broadcaster returns both ignore broadcaster and allow @ mentions
    let broadcaster = rank_settings_search_entries(&idx, "broadcaster", 12);
    assert!(
        broadcaster.len() >= 2,
        "expected >=2 matches for 'broadcaster', got {}",
        broadcaster.len()
    );
    assert!(broadcaster.iter().any(|m| m
        .setting_title
        .to_ascii_lowercase()
        .contains("ignore broadcaster")));
    assert!(broadcaster.iter().any(|m| m
        .setting_title
        .to_ascii_lowercase()
        .contains("allow @ mentions")));

    // Synonym matching ("directml" -> GPU preset, "obs token" -> WebSocket auth token)
    assert!(!rank_settings_search_entries(&idx, "directml", 12).is_empty());
    assert!(!rank_settings_search_entries(&idx, "obs token", 12).is_empty());

    // Multi-token ranking puts Twitch at the top for "twitch role"
    let twitch_role = rank_settings_search_entries(&idx, "twitch role", 12);
    assert!(!twitch_role.is_empty());
    assert_eq!(twitch_role[0].section, SettingsSection::Twitch);
}

#[test]
fn search_jump_and_highlight_banner() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = SettingsView::new(session);
    let mut harness = TestUiHarness::default();

    // Collapse Broadcast first to ensure search jump expands it automatically.
    view.set_group_collapsed(SidebarGroup::Broadcast, true);
    assert!(view.is_group_collapsed(SidebarGroup::Broadcast));

    view.set_search_query("ignore broadcaster");
    assert!(view.is_search_open());
    assert!(!view.search_results().is_empty());
    assert_eq!(
        view.search_results()[0].section,
        SettingsSection::RulesSafety
    );

    // Render two frames so egui's Area overlay finishes initial sizing
    harness.run_frames(2, |ui| view.ui(ui, &mut ui_ctx));
    harness.assert_contains_text("Ignore Broadcaster");
    harness.assert_contains_text("Rules & Safety");

    // Simulate clicking/jumping to the top result
    let top = view.search_results()[0].clone();
    view.select_section(top.section.clone());
    view.search.highlight_entry(&top);

    assert!(!view.is_search_open());
    assert_eq!(view.active_section, SettingsSection::RulesSafety);
    assert!(!view.is_group_collapsed(SidebarGroup::Broadcast));
    assert!(view.highlighted_target().is_some());

    // Banner renders in content pane
    harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
    harness.assert_contains_text("TARGET");
    harness.assert_contains_text("Settings / Broadcast / ");
    harness.assert_contains_text("Rules & Safety");

    // Expire highlight deterministically
    view.search.highlight_duration = Duration::from_millis(0);
    view.search.highlight_entry(&top);
    assert!(view.highlighted_target().is_none());
}

#[test]
fn search_keyboard_navigation_and_ctrl_k() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = SettingsView::new(session);
    let mut harness = TestUiHarness::default();

    // Ctrl+K triggers search focus request
    harness.run_frame_with_events(
        vec![Event::Key {
            key: Key::K,
            physical_key: None,
            pressed: true,
            repeat: false,
            modifiers: Modifiers::CTRL,
        }],
        |ui| view.ui(ui, &mut ui_ctx),
    );
    // Note: Ctrl+K sets request_focus which is consumed immediately in the same frame's TextEdit,
    // so run a second frame to confirm it keeps running cleanly and focuses without panicking.
    harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));

    view.set_search_query("bot");
    assert!(view.search_results().len() >= 2);
    assert_eq!(view.search.selected_idx, 0);

    view.search.move_selection(1);
    assert_eq!(view.search.selected_idx, 1);

    view.search.move_selection(-1);
    assert_eq!(view.search.selected_idx, 0);

    // Wrapping backward from 0 goes to last result
    view.search.move_selection(-1);
    assert_eq!(view.search.selected_idx, view.search_results().len() - 1);

    // Dismiss hides overlay without clearing text
    view.dismiss_search();
    assert!(!view.is_search_open());
    assert_eq!(view.search_query(), "bot");

    // Clear resets text and matches
    view.search.clear();
    assert_eq!(view.search_query(), "");
    assert!(view.search_results().is_empty());
}

#[test]
fn sidebar_groups_collapse_and_render_all_sections() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = SettingsView::new(session);
    let mut harness = TestUiHarness::default();

    harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
    for label in [
        "CORE",
        "VOICE",
        "BROADCAST",
        "EXTENSIONS",
        "PLATFORMS",
        "INFO",
        "General",
        "Text-to-Speech",
        "Audio & Devices",
        "Translation",
        "Speech Recognition",
        "Subtitles",
        "OBS & Overlays",
        "Rules & Safety",
        "Remote Processing",
        "Logs & Backups",
        "Plugins",
        "Twitch",
        "YouTube",
        "Kick",
        "TikTok",
        "About",
        "Changes save automatically",
    ] {
        harness.assert_contains_text(label);
    }

    // Collapsing a group hides its children (switch away from General so its Streaming Services card doesn't contain platform names)
    view.select_section(SettingsSection::About);
    view.set_group_collapsed(SidebarGroup::Platforms, true);
    harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
    harness.assert_not_contains_text("Twitch");
    harness.assert_not_contains_text("Kick");
    harness.assert_contains_text("PLATFORMS");
}

#[test]
fn select_section_by_key_and_render_every_builtin_section() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = SettingsView::new(session);
    let mut harness = TestUiHarness::default();

    let key_map = [
        ("general", SettingsSection::General, "General"),
        ("tts", SettingsSection::TextToSpeech, "Text-to-Speech"),
        ("audio", SettingsSection::AudioDevices, "Audio & Devices"),
        ("translation", SettingsSection::Translation, "Translation"),
        (
            "speech_rec",
            SettingsSection::SpeechRecognition,
            "Speech Recognition",
        ),
        ("subtitles", SettingsSection::Subtitles, "Subtitles"),
        ("rules", SettingsSection::RulesSafety, "Rules & Safety"),
        ("overlays", SettingsSection::ObsOverlays, "OBS & Overlays"),
        (
            "remote",
            SettingsSection::RemoteProcessing,
            "Remote Processing",
        ),
        ("logs", SettingsSection::LogsBackups, "Logs & Backups"),
        ("plugins", SettingsSection::Plugins, "Plugins"),
        ("twitch", SettingsSection::Twitch, "Twitch"),
        ("youtube", SettingsSection::YouTube, "YouTube"),
        ("kick", SettingsSection::Kick, "Kick"),
        ("tiktok", SettingsSection::TikTok, "TikTok"),
        ("about", SettingsSection::About, "About"),
    ];

    for (key, expected_sec, expected_crumb) in key_map {
        assert!(view.select_section_by_key(key), "key {key:?} should map");
        assert_eq!(view.active_section(), &expected_sec);
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text(expected_crumb);
    }

    assert!(!view.select_section_by_key("unknown_section_key"));
}

#[test]
fn handle_event_forwards_status_config_and_update_events() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = SettingsView::new(session.clone());
    let mut harness = TestUiHarness::default();

    // PlatformStatus updates sidebar dot status
    view.handle_event(&UiEvent::PlatformStatus {
        platform: "Twitch".to_string(),
        status: "connected".to_string(),
        detail: "mrpoundsign".to_string(),
    });
    assert_eq!(view.platform_status("twitch"), "connected");
    assert_eq!(view.platform_status("youtube"), "offline");

    // ConfigChanged updates cached disabled hints
    let _ = session.update_config(|c| {
        c.translation.enabled = true;
        c.tts.enabled = false;
    });
    view.handle_event(&UiEvent::ConfigChanged);
    assert!(view.translation_enabled);
    assert!(!view.tts_enabled);

    // UpdateAvailable opens the UpdateDialog (even from General section)
    view.select_section(SettingsSection::General);
    view.open_update_dialog(
        "v9.9.9".to_string(),
        "Release notes ![img](https://example.com/x.png)\n- Faster startup".to_string(),
        "https://github.com/mrpoundsign/TownCrier/releases/tag/v9.9.9".to_string(),
    );
    assert!(view.about_view().update_dialog.is_open());
    harness.run_frames(2, |ui| view.ui(ui, &mut ui_ctx));
    harness.assert_contains_text("Update Available");
    harness.assert_contains_text("v9.9.9");

    // Remote/STT/Subtitle events forward cleanly without panicking
    view.handle_event(&UiEvent::MicLevel {
        db: -18.0,
        speaking: true,
    });
    view.handle_event(&UiEvent::SttStatus {
        speaking: true,
        transcribing: false,
        err: String::new(),
    });
    view.handle_event(&UiEvent::OverlayLayoutChanged);
    view.handle_event(&UiEvent::PluginStatusChanged);
}

#[test]
fn sync_plugin_tabs_with_isolated_tempdir() {
    let tmp = tempfile::tempdir().expect("tempdir");
    let mgr = PluginManager::new(PluginHostOptions {
        base_dir: tmp.path().to_string_lossy().to_string(),
        kv_db_path: ":memory:".to_string(),
        ..Default::default()
    });

    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session.set_plugin_manager(Some(mgr));

    let mut view = SettingsView::new(session);
    view.sync_plugin_tabs();
    assert!(view.plugin_subtab_keys().is_empty());
    assert!(!view.has_untrusted_plugins());

    // Rendering Plugins section & missing dynamic PluginView fallback stay clean
    view.select_section(SettingsSection::PluginView("missing:view".to_string()));
    let mut harness = TestUiHarness::default();
    harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
    harness.assert_contains_text("Plugin view unavailable.");

    // Re-syncing resets dangling active PluginView back to Plugins
    view.sync_plugin_tabs();
    assert_eq!(view.active_section(), &SettingsSection::Plugins);
}
