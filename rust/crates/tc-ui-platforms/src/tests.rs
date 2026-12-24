//! Comprehensive headless UI unit tests for `tc-ui-platforms`.
//!
//! Strictly isolated via `tc_ui_kit::create_isolated_test_ui_context()` — never touches
//! real `%APPDATA%` / `~/.config` directories.

use std::path::PathBuf;
use std::sync::Arc;

use egui::Vec2;
use tc_config::{OVERRIDE_MODE_CUSTOM, OVERRIDE_MODE_GLOBAL, OVERRIDE_MODE_OFF, OVERRIDE_MODE_ON};
use tc_platform_kick::oauth::TokenData as KickTokenData;
use tc_platform_youtube::oauth::TokenData as YouTubeTokenData;
use tc_ui_kit::{create_isolated_test_ui_context, MockPlatformDialogs, TestUiHarness, UiEvent};

use crate::{
    event_template_vars, format_pitch_semitones, format_voice_speed_pitch_summary,
    parse_comma_prefixes, BoolOverrideField, KickTabView, PlatformOverridesPanel, TikTokTabView,
    TwitchTabView, YouTubeTabView, KICK_CHANNEL_INFO_LOOKUP_URL,
};

#[test]
fn pitch_formatting_and_summary_parity() {
    assert_eq!(format_pitch_semitones(0.0), "0 st");
    assert_eq!(format_pitch_semitones(3.0), "+3 st");
    assert_eq!(format_pitch_semitones(-2.5), "-2.5 st");
    assert_eq!(format_pitch_semitones(20.0), "+12 st");
    assert_eq!(format_pitch_semitones(-20.0), "-12 st");
    assert_eq!(format_pitch_semitones(f32::NAN), "0 st");

    let zero_sum = format_voice_speed_pitch_summary("af_bella", 1.1, 0.0);
    assert!(!zero_sum.contains("st"), "unexpected st in {zero_sum:?}");
    let pos_sum = format_voice_speed_pitch_summary("af_bella", 1.1, 4.5);
    assert!(
        pos_sum.contains("+4.5 st"),
        "missing +4.5 st in {pos_sum:?}"
    );
    let neg_sum = format_voice_speed_pitch_summary("", 0.0, -3.0);
    assert!(neg_sum.contains("Global Default"));
    assert!(neg_sum.contains("-3 st"));
}

#[test]
fn parse_comma_prefixes_trims_and_skips_empty() {
    assert_eq!(parse_comma_prefixes("!, ?, , $"), vec!["!", "?", "$"]);
    assert!(parse_comma_prefixes("   ,  ").is_empty());
}

#[test]
fn event_template_vars_cover_all_platforms() {
    assert!(event_template_vars("twitch", "cheer")
        .iter()
        .any(|v| v.token == "{amount}"));
    assert!(event_template_vars("twitch", "outgoing_raid")
        .iter()
        .any(|v| v.token == "{viewers}"));
    assert!(event_template_vars("youtube", "super_chat")
        .iter()
        .any(|v| v.token == "{currency}"));
    assert!(event_template_vars("kick", "redemption")
        .iter()
        .any(|v| v.token == "{reward}"));
    assert!(event_template_vars("tiktok", "gift")
        .iter()
        .any(|v| v.token == "{gift}"));
    assert!(event_template_vars("unknown", "other")
        .iter()
        .any(|v| v.token == "{user}"));
}

#[test]
fn overrides_panel_bool_modes_and_pitch_copy_from_global() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            c.global_chat_rules.default_voice = "supertonic:f1".into();
            c.global_chat_rules.default_speed = 1.15;
            c.global_chat_rules.default_pitch = 4.5;
        })
        .unwrap();

    let mut cfg = session.config();
    let mut panel = PlatformOverridesPanel::new("twitch", "Twitch", &cfg);

    // Flip all major bool overrides and verify effective config
    panel.set_bool_override(BoolOverrideField::SpeakNames, OVERRIDE_MODE_OFF, &mut cfg);
    panel.set_bool_override(
        BoolOverrideField::NaturalizeNames,
        OVERRIDE_MODE_OFF,
        &mut cfg,
    );
    panel.set_bool_override(BoolOverrideField::SpeakEmotes, OVERRIDE_MODE_ON, &mut cfg);
    panel.set_bool_override(
        BoolOverrideField::DeduplicateEmotes,
        OVERRIDE_MODE_OFF,
        &mut cfg,
    );
    panel.set_bool_override(
        BoolOverrideField::StripEmotePrefixes,
        OVERRIDE_MODE_OFF,
        &mut cfg,
    );
    panel.set_bool_override(
        BoolOverrideField::SpeakPlatformName,
        OVERRIDE_MODE_ON,
        &mut cfg,
    );
    panel.set_bool_override(BoolOverrideField::Translate, OVERRIDE_MODE_ON, &mut cfg);
    panel.set_bool_override(
        BoolOverrideField::HashChatterVoices,
        OVERRIDE_MODE_ON,
        &mut cfg,
    );
    panel.set_bool_override(
        BoolOverrideField::SmartGenderVoices,
        OVERRIDE_MODE_OFF,
        &mut cfg,
    );
    panel.set_bool_override(
        BoolOverrideField::AllowBroadcasterMentions,
        OVERRIDE_MODE_ON,
        &mut cfg,
    );
    panel.set_bool_override(
        BoolOverrideField::PlayAlertOnIgnoredMention,
        OVERRIDE_MODE_ON,
        &mut cfg,
    );

    let eff = cfg.effective_chat_rules("twitch");
    assert!(!eff.speak_names);
    assert!(eff.speak_emotes);
    assert!(!eff.deduplicate_emotes);
    assert!(eff.speak_platform_name);
    assert!(!cfg.effective_naturalize_names("twitch"));
    assert!(!cfg.effective_strip_emote_prefixes("twitch"));
    assert!(cfg.effective_translation_enabled("twitch"));
    assert_eq!(cfg.effective_chatter_voice_rules("twitch"), (true, false));
    assert!(cfg.effective_mention_rules("twitch").1);
    assert!(cfg.effective_mention_rules("twitch").2);

    // Switching from Inherit Global -> Custom must copy global voice and pitch (+4.5 st)
    // while preserving the platform's existing positive default_speed (1.0 from default_platforms).
    panel.set_voice_override_mode(OVERRIDE_MODE_CUSTOM, &mut cfg);
    let ov = &cfg.platforms["twitch"].overrides;
    assert_eq!(ov.voice_override_mode, OVERRIDE_MODE_CUSTOM);
    assert_eq!(ov.default_voice, "supertonic:f1");
    assert!((ov.default_speed - 1.0).abs() < 1e-4);
    assert!((ov.default_pitch - 4.5).abs() < 1e-4);

    // When default_speed is unset (<= 0), switching to Custom copies global default_speed too.
    cfg.platforms
        .get_mut("twitch")
        .unwrap()
        .overrides
        .voice_override_mode = OVERRIDE_MODE_GLOBAL.into();
    cfg.platforms
        .get_mut("twitch")
        .unwrap()
        .overrides
        .default_speed = 0.0;
    cfg.platforms
        .get_mut("twitch")
        .unwrap()
        .overrides
        .default_pitch = 0.0;
    panel.set_voice_override_mode(OVERRIDE_MODE_CUSTOM, &mut cfg);
    let ov = &cfg.platforms["twitch"].overrides;
    assert!((ov.default_speed - 1.15).abs() < 1e-4);
    assert!((ov.default_pitch - 4.5).abs() < 1e-4);

    // Pitch clamping & speed clamping
    panel.set_default_pitch(99.0, &mut cfg);
    assert_eq!(cfg.platforms["twitch"].overrides.default_pitch, 12.0);
    panel.set_default_pitch(-99.0, &mut cfg);
    assert_eq!(cfg.platforms["twitch"].overrides.default_pitch, -12.0);
    panel.set_default_pitch(0.0, &mut cfg);
    assert_eq!(cfg.platforms["twitch"].overrides.default_pitch, 0.0);
    panel.set_default_speed(5.0, &mut cfg);
    assert_eq!(cfg.platforms["twitch"].overrides.default_speed, 2.0);
    panel.set_default_speed(0.1, &mut cfg);
    assert_eq!(cfg.platforms["twitch"].overrides.default_speed, 0.5);

    // Back to Global inherits global pitch again
    panel.set_voice_override_mode(OVERRIDE_MODE_GLOBAL, &mut cfg);
    assert!((cfg.effective_chat_pitch("twitch") - 4.5).abs() < 1e-4);

    // Render overrides panel cleanly in headless egui (twitch shows Strip Twitch Emote Prefixes)
    session.reload_config(&cfg).unwrap();
    let mut harness = TestUiHarness::new(Vec2::new(1100.0, 900.0));
    panel.sync_from_config(&session.config());
    harness.run_frame(|ui| {
        panel.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("Chat Rules & Voice Overrides");
    harness.assert_contains_text("Strip Twitch Emote Prefixes:");
    harness.assert_contains_text("Twitch Default Voice & Speed:");

    // Custom mode reveals inline Voice / Speed / Default Pitch sliders
    session
        .update_config(|c| {
            let p = c.platforms.entry("twitch".into()).or_default();
            p.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.into();
            p.overrides.default_pitch = 3.5;
        })
        .unwrap();
    panel.sync_from_config(&session.config());
    harness.run_frame(|ui| {
        panel.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("Default Pitch:");
    harness.assert_contains_text("+3.5 st");

    // Non-Twitch platform hides Strip Twitch Emote Prefixes
    let mut yt_panel = PlatformOverridesPanel::new("youtube", "YouTube", &session.config());
    harness.run_frame(|ui| {
        yt_panel.ui(ui, &mut ctx);
    });
    harness.assert_not_contains_text("Strip Twitch Emote Prefixes:");
}

#[test]
fn twitch_tab_renders_handles_events_and_oauth_gating() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            let p = c.platforms.entry("twitch".into()).or_default();
            p.enabled = true;
            p.account_name = "mrpoundsign".into();
            p.mod_commands_enabled = true;
        })
        .unwrap();

    let mut tab = TwitchTabView::new(Arc::clone(&session));
    assert_eq!(
        tab.status(),
        ("waiting", "Waiting for Stream (mrpoundsign)...")
    );
    assert_eq!(tab.transport_badge(), "Public IRC");
    assert!(!tab.oauth_connected());

    let mut harness = TestUiHarness::new(Vec2::new(1280.0, 900.0));
    harness.run_frame(|ui| {
        tab.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("Twitch Connection");
    harness.assert_contains_text("Public IRC");
    harness.assert_contains_text("Read Rules");

    // Simulate live PlatformStatus event
    tab.handle_event(&UiEvent::PlatformStatus {
        platform: "twitch".into(),
        status: "live".into(),
        detail: "mrpoundsign".into(),
    });
    assert_eq!(tab.status(), ("live", "Live (mrpoundsign)"));

    // Ignore events for other platforms
    tab.handle_event(&UiEvent::PlatformStatus {
        platform: "kick".into(),
        status: "connecting".into(),
        detail: "other".into(),
    });
    assert_eq!(tab.status(), ("live", "Live (mrpoundsign)"));

    // Store OAuth token in memory secret store and refresh
    session
        .secrets()
        .set("twitch_access_token", "valid_tok_123")
        .unwrap();
    session
        .secrets()
        .set("twitch_user_login", "mrpoundsign")
        .unwrap();
    tab.sync_from_config();
    assert!(tab.oauth_connected());
    assert_eq!(tab.transport_badge(), "EventSub WebSocket");

    harness.run_frame(|ui| {
        tab.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("EventSub WebSocket");
    harness.assert_contains_text("OAuth Connected");

    // Disabling TTS hides Read Rules subnav tabs
    session
        .update_config(|c| {
            c.tts.enabled = false;
        })
        .unwrap();
    tab.handle_event(&UiEvent::ConfigChanged);
    assert!(!tab.tts_enabled);
    harness.run_frame(|ui| {
        tab.ui(ui, &mut ctx);
    });
    harness.assert_not_contains_text("Voice & Filter Overrides");
}

#[test]
fn notifications_card_pitch_sound_and_threshold_round_trip() {
    let dialogs = Arc::new(MockPlatformDialogs::new());
    *dialogs.next_open_file.lock() = Some(PathBuf::from("sounds/cheer.wav"));

    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    ctx.dialogs = dialogs;

    let mut tab = TwitchTabView::new(Arc::clone(&session));
    tab.notifications.set_event_pitch("cheer", 5.5, &mut ctx);
    tab.notifications
        .set_event_sound_file("cheer", "sounds/cheer.wav".into(), &mut ctx);
    tab.notifications
        .set_event_threshold_text("cheer", "250", &mut ctx);

    let saved = &session.config().platforms["twitch"].notifications["cheer"];
    assert!((saved.pitch - 5.5).abs() < 1e-4);
    assert_eq!(saved.sound_file, "sounds/cheer.wav");
    assert!((saved.threshold - 250.0).abs() < 1e-6);

    // Invalid / negative threshold clamps to 0.0; out-of-range pitch clamps to [-12, 12]
    tab.notifications
        .set_event_threshold_text("cheer", "-5", &mut ctx);
    tab.notifications.set_event_pitch("cheer", -99.0, &mut ctx);
    let saved = &session.config().platforms["twitch"].notifications["cheer"];
    assert_eq!(saved.threshold, 0.0);
    assert_eq!(saved.pitch, -12.0);

    // Expand audio controls and render NotificationsCard headlessly with enough height for all 13 Twitch rows
    tab.notifications.expanded_event = Some("cheer".into());
    let mut harness = TestUiHarness::new(Vec2::new(1280.0, 1800.0));
    harness.run_frame(|ui| {
        tab.notifications
            .ui(ui, "Test subtitle", None, false, &mut ctx);
    });
    harness.assert_contains_text("Cheer (Bits)");
    harness.assert_contains_text("Pitch (st):");
    harness.assert_contains_text("-12 st");
    harness.assert_contains_text("Sound File:");
    harness.assert_contains_text("Follow (Requires OAuth)");
}

#[test]
fn youtube_tab_renders_latency_note_and_multi_profile_switching() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let mut tab = YouTubeTabView::new(Arc::clone(&session));
    assert_eq!(tab.status(), ("disabled", "Disabled"));
    assert!(!tab.oauth_connected());

    let mut harness = TestUiHarness::new(Vec2::new(1280.0, 900.0));
    harness.run_frame(|ui| {
        tab.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("YouTube Live Connection");
    harness.assert_contains_text("Live Chat Latency Note");
    harness.assert_contains_text("Zero-Config Mode");

    // Save two OAuth profiles and verify auto-fill + switching
    session
        .youtube_oauth()
        .save_token(&YouTubeTokenData {
            access_token: "yt-tok-1".into(),
            refresh_token: "yt-ref-1".into(),
            channel_id: "UC_TEST_1".into(),
            channel_title: "MrPoundSign".into(),
            channel_handle: "@mrpoundsign".into(),
            ..Default::default()
        })
        .unwrap();
    session
        .youtube_oauth()
        .save_token(&YouTubeTokenData {
            access_token: "yt-tok-2".into(),
            refresh_token: "yt-ref-2".into(),
            channel_id: "UC_TEST_2".into(),
            channel_title: "Alt Channel".into(),
            channel_handle: "@altchannel".into(),
            ..Default::default()
        })
        .unwrap();

    tab.refresh_oauth_cache();
    assert!(tab.oauth_connected());
    assert_eq!(tab.profile_labels().len(), 2);
    assert!(tab.select_profile("MrPoundSign (@mrpoundsign)") || tab.select_profile("@mrpoundsign"));
    assert_eq!(tab.channel, "mrpoundsign");

    tab.handle_event(&UiEvent::PlatformStatus {
        platform: "youtube".into(),
        status: "waiting".into(),
        detail: "mrpoundsign".into(),
    });
    assert_eq!(
        tab.status(),
        ("waiting", "Waiting for Stream to Go Live (mrpoundsign)...")
    );

    harness.run_frame(|ui| {
        tab.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("YouTube OAuth: Connected");
}

#[test]
fn kick_tab_renders_status_errors_and_oauth_visibility() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    assert_eq!(KICK_CHANNEL_INFO_LOOKUP_URL, "https://b3ck.com/kick/info/");

    let mut tab = KickTabView::new(Arc::clone(&session));
    let mut harness = TestUiHarness::new(Vec2::new(1280.0, 900.0));
    harness.run_frame(|ui| {
        tab.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("Kick Connection");
    harness.assert_contains_text("b3ck.com/kick/info");

    session
        .update_config(|c| {
            let p = c.platforms.entry("kick".into()).or_default();
            p.enabled = true;
            p.account_name = "nanaseriously#4014200".into();
        })
        .unwrap();
    tab.sync_from_config();

    tab.handle_event(&UiEvent::PlatformStatus {
        platform: "kick".into(),
        status: "disconnected".into(),
        detail: "Channel lookup failed".into(),
    });
    assert_eq!(
        tab.status(),
        ("disconnected", "Disconnected (Channel lookup failed)")
    );

    tab.handle_event(&UiEvent::PlatformStatus {
        platform: "kick".into(),
        status: "waiting".into(),
        detail: "nanaseriously".into(),
    });
    assert_eq!(
        tab.status(),
        ("waiting", "Connected to Chat (Waiting for Stream)...")
    );

    session
        .kick_oauth()
        .save_token(&KickTokenData {
            access_token: "kick-tok".into(),
            refresh_token: String::new(),
            token_type: "Bearer".into(),
            scope: "user:read".into(),
            expires_at: chrono::Utc::now() + chrono::Duration::hours(1),
            broadcaster_user_id: 42,
            slug: "nanaseriously".into(),
            ..Default::default()
        })
        .unwrap();
    tab.refresh_oauth_cache();
    assert!(tab.oauth_connected());

    harness.run_frame(|ui| {
        tab.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("Kick OAuth: Connected (@nanaseriously)");
}

#[test]
fn tiktok_tab_fan_club_gating_and_tikfinity_outbound() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    let mut tab = TikTokTabView::new(Arc::clone(&session));
    assert_eq!(tab.status(), ("disabled", "Disabled"));

    // Min fan club level clamps to >= 1 and persists
    tab.read_rules.set_min_fan_club_level_text("15", &mut ctx);
    assert_eq!(
        session.config().platforms["tiktok"]
            .read_rules
            .min_fan_club_level,
        15
    );
    tab.read_rules.set_min_fan_club_level_text("0", &mut ctx);
    assert_eq!(
        session.config().platforms["tiktok"]
            .read_rules
            .min_fan_club_level,
        1
    );

    // Enabling Streamer.bot listener updates Bot config
    tab.enable_streamerbot_listener(&mut ctx);
    let sb = &session.config().bot.streamerbot;
    assert!(sb.dedicated_listener);
    assert!(sb.server_enabled);

    let mut harness = TestUiHarness::new(Vec2::new(1280.0, 900.0));
    harness.run_frame(|ui| {
        tab.ui(ui, &mut ctx);
    });
    harness.assert_contains_text("TikTok Live Connection");
    harness.assert_contains_text("Zero-Config WebCast");

    tab.handle_event(&UiEvent::PlatformStatus {
        platform: "tiktok".into(),
        status: "connected".into(),
        detail: "@creator".into(),
    });
    assert_eq!(tab.status(), ("connected", "Live (@creator)"));
}
