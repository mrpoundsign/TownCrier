use std::time::Duration;

use egui::{Color32, Pos2, Rect, Vec2};

use crate::*;

#[test]
fn theme_scale_normalization_and_labels_roundtrip() {
    for (raw, expected) in [
        ("0.75", UI_SCALE_075),
        ("75%", UI_SCALE_075),
        ("0.90", UI_SCALE_090),
        ("1", UI_SCALE_100),
        ("100%", UI_SCALE_100),
        ("1.25", UI_SCALE_125),
        ("1.50", UI_SCALE_150),
        ("AUTO", UI_SCALE_AUTO),
        ("bogus", UI_SCALE_100),
    ] {
        assert_eq!(normalize_ui_scale(raw), expected, "raw={raw}");
    }

    for &label in ui_scale_options() {
        let mode = parse_ui_scale_label(label);
        assert_eq!(format_ui_scale_label(mode), label);
    }

    assert_eq!(ui_scale_zoom_factor("1.25"), Some(1.25));
    assert_eq!(ui_scale_zoom_factor("auto"), None);
}

#[test]
fn hex_color_roundtrip() {
    assert_eq!(parse_hex_color("#38bdf8"), Some(COLOR_SKY_BLUE));
    assert_eq!(format_hex_color(COLOR_SKY_BLUE), "#38BDF8");
    assert_eq!(
        parse_hex_color("#0F172A80"),
        Some(Color32::from_rgba_unmultiplied(0x0F, 0x17, 0x2A, 0x80))
    );
    assert_eq!(parse_hex_color("bad"), None);
}

#[test]
fn hotkey_parsing_and_egui_shortcut() {
    let spec = parse_hotkey("Ctrl+Shift+M").expect("parse Ctrl+Shift+M");
    assert!(spec.ctrl && spec.shift && !spec.alt);
    assert_eq!(spec.key, "M");
    assert_eq!(spec.to_string(), "Ctrl+Shift+M");
    assert_eq!(spec.win_vk, b'M' as u32);
    assert!(spec.to_egui_shortcut().is_some());

    let f9 = parse_hotkey("f9").expect("parse f9");
    assert_eq!(f9.key, "F9");
    assert_eq!(f9.win_vk, 0x70 + 8);

    assert!(parse_hotkey("").is_err());
    assert!(parse_hotkey("M").is_err(), "bare letter requires modifier");
    assert!(parse_hotkey("Ctrl+A+B").is_err());
}

#[test]
fn resolve_windows_shell_target_handles_file_and_https() {
    assert_eq!(
        resolve_windows_shell_target("https://example.com/path?a=1").unwrap(),
        "https://example.com/path?a=1"
    );
    assert_eq!(
        resolve_windows_shell_target("file:///C:/Users/Alice/test.log").unwrap(),
        "C:\\Users\\Alice\\test.log"
    );
    assert!(resolve_windows_shell_target("   ").is_err());
}

#[test]
fn window_geometry_and_clamp() {
    assert_eq!(
        normalize_window_size(0, 0),
        (DEFAULT_WINDOW_WIDTH, DEFAULT_WINDOW_HEIGHT)
    );
    assert_eq!(
        normalize_window_size(300, 200),
        (MIN_WINDOW_WIDTH, MIN_WINDOW_HEIGHT)
    );

    let bounds = Rect::from_min_size(Pos2::ZERO, Vec2::new(1920.0, 1080.0));
    let off = Rect::from_min_size(Pos2::new(1800.0, 1000.0), Vec2::new(400.0, 300.0));
    let clamped = clamp_window_rect(off, bounds);
    assert!(clamped.right() <= bounds.right() + 0.01);
    assert!(clamped.bottom() <= bounds.bottom() + 0.01);
}

#[test]
fn tray_controller_tracks_state() {
    let tray = NullTrayController::new();
    assert!(!tray.is_available());
    tray.update_state(&TrayState {
        tooltip: "TownCrier (Live)".into(),
        panicked: true,
        paused: false,
        tts_enabled: true,
        hidden_in_tray: false,
    });
    assert!(tray.last_state.lock().panicked);
    assert!(tray.poll_action().is_none());
}

#[test]
fn ui_bus_coalesces_high_frequency_events() {
    let bus = UiBus::new();
    for i in 0..50 {
        bus.send(UiEvent::MicLevel {
            db: -(i as f32),
            speaking: i == 49,
        });
        bus.send(UiEvent::VolumeChanged(i as f32 / 50.0));
        bus.send(UiEvent::PluginStatusChanged);
    }
    bus.send(UiEvent::StatusMessage("Ready".into()));

    let drained = bus.drain_coalesced();
    let mic_count = drained
        .iter()
        .filter(|e| matches!(e, UiEvent::MicLevel { .. }))
        .count();
    let vol_count = drained
        .iter()
        .filter(|e| matches!(e, UiEvent::VolumeChanged(_)))
        .count();
    let plugin_count = drained
        .iter()
        .filter(|e| matches!(e, UiEvent::PluginStatusChanged))
        .count();

    assert_eq!(mic_count, 1);
    assert_eq!(vol_count, 1);
    assert_eq!(plugin_count, 1);
    assert!(drained
        .iter()
        .any(|e| matches!(e, UiEvent::MicLevel { db, speaking } if (*db - -49.0).abs() < 0.01 && *speaking)));
}

#[test]
fn media_url_validation_and_animation_timing() {
    assert!(validate_image_url("https://cdn.example.com/a.png", false).is_ok());
    assert!(validate_image_url("http://127.0.0.1:8080/a.png", false).is_err());
    assert!(validate_image_url("http://127.0.0.1:8080/a.png", true).is_ok());
    assert!(validate_image_url("https://user:pass@example.com/a.png", false).is_err());
    assert!(validate_image_url("javascript:alert(1)", false).is_err());

    let delays = [
        Duration::from_millis(100),
        Duration::from_millis(200),
        Duration::from_millis(100),
    ];
    assert_eq!(animation_frame_index(&delays, Duration::from_millis(50)), 0);
    assert_eq!(
        animation_frame_index(&delays, Duration::from_millis(150)),
        1
    );
    assert_eq!(
        animation_frame_index(&delays, Duration::from_millis(350)),
        2
    );
    assert_eq!(
        animation_frame_index(&delays, Duration::from_millis(450)),
        0
    );
}

#[test]
fn voice_blender_normalizes_and_validates() {
    let mut state = VoiceBlenderState::default();
    assert!(state.build_blend().is_err(), "empty name must fail");

    state.name = "Warm Host".into();
    state.ingredients = vec![
        BlendIngredient {
            voice_id: "af_heart".into(),
            weight: 3.0,
        },
        BlendIngredient {
            voice_id: "am_adam".into(),
            weight: 1.0,
        },
    ];
    state.pitch_semitones = 2.5;
    let blend = state.build_blend().expect("valid blend");
    assert_eq!(blend.name, "Warm Host");
    assert_eq!(blend.family, "kokoro");
    assert_eq!(blend.voice_a, "af_heart");
    assert_eq!(blend.voice_b, "am_adam");
    assert!((blend.weight_b - 0.25).abs() < 0.001);
    assert!((blend.pitch - 2.5).abs() < 0.001);
}

#[test]
fn headless_harness_renders_obsidian_components() {
    let mut h = TestUiHarness::default();
    let mut switched = true;
    let mut hex = "#38BDF8".to_string();
    let segments = vec![
        ImpactSegment {
            family_id: "base".into(),
            label: "Base".into(),
            fraction: 0.25,
            value_text: "120 MB".into(),
        },
        ImpactSegment {
            family_id: "kokoro".into(),
            label: "Kokoro".into(),
            fraction: 0.5,
            value_text: "350 MB".into(),
        },
    ];

    h.run_frame(|ui| {
        section_card_with_header_right(
            ui,
            "Audio Engine",
            "Live neural TTS output routing",
            |ui| {
                badge_pill(ui, "DirectML GPU", BadgeTone::Emerald);
            },
            |ui| {
                callout_banner(ui, "Ready to synthesize.", BadgeTone::Sky);
                form_row(ui, 120.0, "Enabled", |ui| {
                    toggle_switch(ui, &mut switched);
                });
                row_card(ui, |ui| {
                    platform_connection_badge(ui, "twitch", "connected", 2, "2 streams");
                    metric_tile(ui, "Queue Depth", "3", BadgeTone::Sky);
                    vu_meter(ui, -18.0, -32.0, true);
                    stacked_impact_bar(ui, &segments, "470 MB");
                    color_picker_row(ui, "Accent", &mut hex, &["#38BDF8", "#22C55E"]);
                });
            },
        );
    });

    h.assert_contains_text("Audio Engine");
    h.assert_contains_text("DirectML GPU");
    h.assert_contains_text("Ready to synthesize.");
    h.assert_contains_text("Queue Depth");
}

#[test]
fn svg_detection_rasterization_and_shared_atlas_deduplication() {
    let svg = br##"  <?xml version="1.0" encoding="UTF-8"?>
    <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">
      <rect x="2" y="2" width="20" height="20" rx="4" fill="#38BDF8"/>
    </svg>"##;
    assert!(is_svg_bytes(svg));
    assert!(!is_svg_bytes(b"\x89PNG\r\n\x1a\n"));

    let decoded = decode_image_bytes(svg).expect("SVG should decode via resvg");
    let img = decoded.first_frame();
    assert!(img.width() >= 48 && img.height() >= 48);
    let center = img[(img.width() / 2, img.height() / 2)];
    assert!(
        center.a() > 200,
        "center pixel should be opaque: {center:?}"
    );

    // Render the same SvgIcon 50 times in one Context -> must reuse exactly 1 texture handle.
    let mut h = TestUiHarness::default();
    let mut ids = Vec::new();
    h.run_frame(|ui| {
        for _ in 0..50 {
            let tex = svg_icon_texture(ui.ctx(), SvgIcon::PlatformTwitch);
            ids.push(tex.id());
            svg_icon(ui, SvgIcon::PlatformTwitch, Vec2::splat(16.0));
        }
    });
    assert_eq!(svg_icon_cache_len(&h.ctx), 1);
    assert!(ids.iter().all(|id| *id == ids[0]));
}

#[test]
fn circular_avatar_mask_and_emote_span_splitting() {
    let square = egui::ColorImage::filled([32, 32], Color32::from_rgb(0x38, 0xBD, 0xF8));
    let masked = apply_circular_mask(&square);
    assert_eq!(masked[(0, 0)].a(), 0, "corner pixel must be transparent");
    assert_eq!(masked[(31, 0)].a(), 0, "corner pixel must be transparent");
    assert_eq!(masked[(16, 16)].a(), 255, "center pixel must stay opaque");

    // Multi-byte UTF-8 + CTCP /me + valid & overlapping spans
    let raw = "\x01ACTION こんにちは PogChamp hi!\x01";
    let prefix = "\x01ACTION ".chars().count();
    let pog_start = prefix + "こんにちは ".chars().count();
    let spans = vec![
        tc_chat::EmoteSpan {
            start: pog_start,
            end: pog_start + 8,
            id: "305954156".into(),
            name: "PogChamp".into(),
            ..Default::default()
        },
        // Overlapping span must be skipped safely
        tc_chat::EmoteSpan {
            start: pog_start + 2,
            end: pog_start + 6,
            id: "dup".into(),
            name: "Dup".into(),
            ..Default::default()
        },
        // Out-of-bounds span must be dropped safely
        tc_chat::EmoteSpan {
            start: 100,
            end: 120,
            id: "oob".into(),
            name: "OOB".into(),
            ..Default::default()
        },
    ];
    let (segs, is_action) = split_message_with_emotes(raw, "twitch", &spans);
    assert!(is_action);
    assert_eq!(segs.len(), 3);
    assert_eq!(segs[0], MessageSegment::Text("こんにちは "));
    match &segs[1] {
        MessageSegment::Emote { name, url, .. } => {
            assert_eq!(*name, "PogChamp");
            assert!(url.contains("/305954156/default/dark/1.0"));
        }
        other => panic!("expected Emote segment, got {other:?}"),
    }
    assert_eq!(segs[2], MessageSegment::Text(" hi!"));
}
