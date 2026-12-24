//! Comprehensive headless UI & unit tests for `tc-ui-viewers`.
//!
//! Strictly isolated: uses `tc_ui_kit::create_isolated_test_ui_context()` exclusively
//! (never touches real `%APPDATA%` / `~/.config` paths).

use std::collections::BTreeMap;

use tc_config::{ViewerAccount, ViewerConfig};
use tc_ui_kit::{create_isolated_test_ui_context, TestUiHarness, UiEvent};

use crate::{
    build_viewer_profile, clean_voice_display_name, compute_viewer_stats,
    format_effective_pitch_hint, format_pitch_semitones, format_speed_summary,
    format_viewer_accounts_title, normalize_viewer_speed, resolve_effective_pitch,
    sort_viewer_keys, viewer_matches_filter, viewer_matches_query, ViewerEditorState, ViewerFilter,
    ViewerSort, ViewersTabView,
};

/// Mirrors Go `TestViewersTabViewBuild`.
#[test]
fn viewers_tab_view_build_and_delete() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|cfg| {
            cfg.viewers.insert(
                "twitch:chatter1".to_string(),
                ViewerConfig {
                    platform: "twitch".to_string(),
                    user_id: "chatter1".to_string(),
                    accounts: Vec::new(),
                    voice: "af_sarah".to_string(),
                    speed: 1.2,
                    pitch: 2.0,
                    nickname: "SarahFan".to_string(),
                    ignored: false,
                    allowed: false,
                },
            );
        })
        .expect("insert viewer");

    let mut view = ViewersTabView::new(session.clone());
    assert_eq!(view.viewer_count(), 1);
    assert_eq!(view.visible_keys(), &["twitch:chatter1".to_string()]);

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Viewer Voice & Moderation Overrides");
    harness.assert_contains_text("[TWITCH] chatter1");
    harness.assert_contains_text("Spoken: SarahFan");
    harness.assert_contains_text("+2.0 st");
    harness.assert_contains_text("1.20x");
    harness.assert_contains_text("Test Voice");
    harness.assert_contains_text("Edit");
    harness.assert_contains_text("Delete");

    // Delete viewer
    view.delete_viewer("twitch:chatter1");
    assert_eq!(session.config().viewers.len(), 0);
    assert_eq!(view.viewer_count(), 0);
    assert!(view.visible_keys().is_empty());

    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("No viewer overrides configured.");
}

/// Mirrors Go `TestViewersMultiPlatformFormattingAndSearch`.
#[test]
fn multi_platform_formatting_and_search() {
    let vc = ViewerConfig {
        platform: "twitch".to_string(),
        user_id: "mrpoundsign".to_string(),
        accounts: vec![
            ViewerAccount {
                platform: "twitch".to_string(),
                user_id: "mrpoundsign".to_string(),
            },
            ViewerAccount {
                platform: "youtube".to_string(),
                user_id: "@MrPoundSignYT".to_string(),
            },
        ],
        voice: "am_adam".to_string(),
        speed: 1.1,
        pitch: 0.0,
        nickname: "Pound".to_string(),
        ignored: false,
        allowed: false,
    };

    let title = format_viewer_accounts_title(&vc);
    assert_eq!(
        title,
        "[TWITCH] mrpoundsign  •  [YOUTUBE] @MrPoundSignYT (Spoken as: \"Pound\")"
    );

    assert!(viewer_matches_query(
        "twitch:mrpoundsign",
        &vc,
        "mrpoundsignyt"
    ));
    assert!(viewer_matches_query("twitch:mrpoundsign", &vc, "youtube"));
    assert!(viewer_matches_query("twitch:mrpoundsign", &vc, "pound"));
    assert!(viewer_matches_query("twitch:mrpoundsign", &vc, "am_adam"));
    assert!(!viewer_matches_query("twitch:mrpoundsign", &vc, "kick"));
    assert!(!viewer_matches_query(
        "twitch:mrpoundsign",
        &vc,
        "nonexistent_user"
    ));
}

#[test]
fn pitch_formatting_clamping_and_additive_resolution() {
    assert_eq!(format_pitch_semitones(0.0), "0.0 st");
    assert_eq!(format_pitch_semitones(-0.02), "0.0 st");
    assert_eq!(format_pitch_semitones(f32::NAN), "0.0 st");
    assert_eq!(format_pitch_semitones(2.0), "+2.0 st");
    assert_eq!(format_pitch_semitones(-3.5), "-3.5 st");
    assert_eq!(format_pitch_semitones(18.0), "+12.0 st");
    assert_eq!(format_pitch_semitones(-99.0), "-12.0 st");

    assert_eq!(resolve_effective_pitch(2.0, 3.0), 5.0);
    assert_eq!(resolve_effective_pitch(9.0, 6.0), 12.0);
    assert_eq!(resolve_effective_pitch(-8.0, -7.0), -12.0);
    assert_eq!(resolve_effective_pitch(f32::INFINITY, 2.5), 2.5);

    assert!(format_effective_pitch_hint(0.0, 0.0).contains("0.0 st"));
    let hint = format_effective_pitch_hint(2.0, 3.5);
    assert!(hint.contains("+5.5 st"));
    assert!(hint.contains("+2.0 st"));
    assert!(hint.contains("+3.5 st"));
}

#[test]
fn speed_normalization_and_summary() {
    assert_eq!(normalize_viewer_speed(0.0), 0.0);
    assert_eq!(normalize_viewer_speed(-1.0), 0.0);
    assert_eq!(normalize_viewer_speed(f32::NAN), 0.0);
    assert_eq!(normalize_viewer_speed(0.1), 0.5);
    assert_eq!(normalize_viewer_speed(1.25), 1.25);
    assert_eq!(normalize_viewer_speed(5.0), 2.0);

    assert_eq!(format_speed_summary(1.0, 0.0), "Inherit (1.00x)");
    assert_eq!(format_speed_summary(1.2, 0.0), "Inherit (1.20x)");
    assert_eq!(format_speed_summary(1.0, 1.25), "1.25x");
    assert_eq!(format_speed_summary(1.2, 1.25), "1.25x (1.50x eff)");
}

#[test]
fn filter_and_sort_logic() {
    let mut viewers = BTreeMap::new();
    viewers.insert(
        "youtube:zara".to_string(),
        ViewerConfig {
            platform: "youtube".into(),
            user_id: "Zara".into(),
            voice: "af_bella".into(),
            allowed: true,
            ..Default::default()
        },
    );
    viewers.insert(
        "twitch:alpha".to_string(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "alpha".into(),
            voice: String::new(),
            ignored: true,
            ..Default::default()
        },
    );
    viewers.insert(
        "kick:mike".to_string(),
        ViewerConfig {
            platform: "kick".into(),
            user_id: "Mike".into(),
            voice: "am_adam".into(),
            ..Default::default()
        },
    );

    let stats = compute_viewer_stats(&viewers);
    assert_eq!(stats.total, 3);
    assert_eq!(stats.custom_voice, 2);
    assert_eq!(stats.allowed, 1);
    assert_eq!(stats.ignored, 1);

    assert!(viewer_matches_filter(
        &viewers["youtube:zara"],
        ViewerFilter::All
    ));
    assert!(viewer_matches_filter(
        &viewers["youtube:zara"],
        ViewerFilter::CustomVoice
    ));
    assert!(viewer_matches_filter(
        &viewers["youtube:zara"],
        ViewerFilter::Allowed
    ));
    assert!(!viewer_matches_filter(
        &viewers["twitch:alpha"],
        ViewerFilter::CustomVoice
    ));
    assert!(viewer_matches_filter(
        &viewers["twitch:alpha"],
        ViewerFilter::Ignored
    ));

    let mut keys: Vec<String> = viewers.keys().cloned().collect();
    sort_viewer_keys(&viewers, &mut keys, ViewerSort::Name);
    assert_eq!(keys, vec!["twitch:alpha", "kick:mike", "youtube:zara"]);

    sort_viewer_keys(&viewers, &mut keys, ViewerSort::Platform);
    assert_eq!(keys, vec!["kick:mike", "twitch:alpha", "youtube:zara"]);

    sort_viewer_keys(&viewers, &mut keys, ViewerSort::Voice);
    // Custom voices first (alphabetical by display name), Inherit Default last.
    assert_eq!(keys[2], "twitch:alpha");
    assert!(keys[0] == "kick:mike" || keys[0] == "youtube:zara");
}

#[test]
fn add_edit_rename_delete_lifecycle_with_pitch_and_multi_accounts() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = ViewersTabView::new(session.clone());

    // Open Add dialog and validate empty rejection
    view.open_add_dialog();
    let err = view
        .editor_mut()
        .save_to_session(&session)
        .expect_err("empty account list must fail validation");
    assert!(err.contains("at least one") || err.contains("At least one"));
    assert!(view.editor().open);
    assert!(view.editor().error.is_some());

    // Add Twitch handle + YouTube handle (with leading @ and whitespace + duplicate check)
    {
        let ed = view.editor_mut();
        ed.new_platform = "twitch".to_string();
        ed.new_handle = "  @CoolChatter  ".to_string();
        assert!(ed.add_account_from_input());
        // Duplicate ignored
        ed.new_platform = "twitch".to_string();
        ed.new_handle = "coolchatter".to_string();
        assert!(ed.add_account_from_input());
        assert_eq!(ed.accounts.len(), 1);

        // Leave a second handle pending in new_handle to verify save includes it
        ed.new_platform = "youtube".to_string();
        ed.new_handle = "@CoolChatterYT".to_string();
        ed.nickname = "Cool".to_string();
        ed.voice_id = "af_sarah".to_string();
        ed.speed = 3.5; // should clamp to 2.0
        ed.pitch = 15.0; // should clamp to +12.0
        ed.allowed = true;
    }

    let (saved_key, saved_vc) = view
        .editor_mut()
        .save_to_session(&session)
        .expect("save new viewer");
    assert_eq!(saved_key, "twitch:coolchatter");
    assert_eq!(saved_vc.accounts.len(), 2);
    assert_eq!(saved_vc.accounts[0].user_id, "CoolChatter");
    assert_eq!(saved_vc.accounts[1].platform, "youtube");
    assert_eq!(saved_vc.accounts[1].user_id, "CoolChatterYT");
    assert_eq!(saved_vc.speed, 2.0);
    assert_eq!(saved_vc.pitch, 12.0);
    assert!(saved_vc.allowed);
    assert!(!view.editor().open);

    view.sync_from_config();
    assert_eq!(view.viewer_count(), 1);

    // Edit & remove primary account so canonical key changes to youtube:coolchatteryt
    view.open_edit_dialog(&saved_key);
    assert!(view.editor().open);
    assert_eq!(view.editor().new_platform, "twitch");
    {
        let ed = view.editor_mut();
        ed.remove_account(0);
        ed.pitch = -3.5;
        ed.speed = 0.0; // inherit
        ed.voice_id = String::new(); // inherit default
        ed.ignored = true;
        ed.allowed = false;
    }
    let (renamed_key, renamed_vc) = view
        .editor_mut()
        .save_to_session(&session)
        .expect("save renamed viewer");
    assert_eq!(renamed_key, "youtube:coolchatteryt");
    assert_eq!(renamed_vc.pitch, -3.5);
    assert_eq!(renamed_vc.speed, 0.0);
    assert!(renamed_vc.voice.is_empty());
    assert!(renamed_vc.ignored);
    assert!(!session.config().viewers.contains_key("twitch:coolchatter"));
    assert_eq!(session.config().viewers.len(), 1);

    // Render edit modal headless to verify controls & additive hint render cleanly
    view.handle_event(&UiEvent::ConfigChanged);
    view.open_edit_dialog(&renamed_key);
    view.editor_mut().allowed = true; // both ignored + allowed shows precedence hint
    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Edit Viewer Override");
    harness.assert_contains_text("Linked Platform Accounts");
    harness.assert_contains_text("Pitch Offset:");
    harness.assert_contains_text("-3.5 st");
    harness.assert_contains_text("Note: Ignore takes precedence over Always Allow");

    // Delete
    view.editor_mut().close();
    view.delete_viewer(&renamed_key);
    assert_eq!(view.viewer_count(), 0);
}

#[test]
fn demo_seed_filters_and_renders_all_badges() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = ViewersTabView::new(session);
    view.seed_demo_data();
    assert_eq!(view.viewer_count(), 5);

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Showing 5 of 5 configured overrides");
    harness.assert_contains_text("Allowed");
    harness.assert_contains_text("Ignored");
    harness.assert_contains_text("+1 Linked");
    harness.assert_contains_text("0.0 st");
    harness.assert_contains_text("+2.0 st");
    harness.assert_contains_text("-1.5 st");
    harness.assert_contains_text("+4.5 st");

    // Filter to Ignored
    view.set_filter(ViewerFilter::Ignored);
    assert_eq!(view.visible_keys(), &["youtube:spambot_99".to_string()]);
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Showing 1 of 5 configured overrides");
    harness.assert_contains_text("spambot_99");

    // Filter to Allowed/VIP
    view.set_filter(ViewerFilter::Allowed);
    assert_eq!(view.visible_keys().len(), 2);

    // Search narrows within filter
    view.set_search_query("chipmunk.live");
    assert_eq!(view.visible_keys(), &["kick:highchipmunk".to_string()]);
}

#[test]
fn build_viewer_profile_and_editor_defaults() {
    let ed = ViewerEditorState::default();
    assert!(!ed.open);
    assert_eq!(ed.speed, 0.0);
    assert_eq!(ed.pitch, 0.0);

    assert_eq!(clean_voice_display_name(""), "Inherit Default");
    let bella = clean_voice_display_name("af_bella");
    assert!(!bella.contains("(af_bella)"));

    let (key, vc) = build_viewer_profile(
        vec![ViewerAccount {
            platform: "  Twitch ".into(),
            user_id: "@Alice".into(),
        }],
        "af_heart",
        1.15,
        -2.5,
        "  Ali  ",
        false,
        true,
    )
    .expect("valid profile");
    assert_eq!(key, "twitch:alice");
    assert_eq!(vc.platform, "twitch");
    assert_eq!(vc.user_id, "Alice");
    assert_eq!(vc.nickname, "Ali");
    assert_eq!(vc.pitch, -2.5);
    assert!(vc.allowed);
}
