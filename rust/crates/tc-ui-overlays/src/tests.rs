//! Comprehensive headless unit tests for `tc-ui-overlays`.
//!
//! Strictly isolated: uses `tc_ui_kit::create_isolated_test_ui_context()` and never touches
//! real `%APPDATA%` or `~/.config` directories.

use std::collections::BTreeMap;

use egui::{Pos2, Rect, Vec2};
use serde_json::json;
use tc_config::{TIKTOK_LIKES_MODE_FEED, TIKTOK_LIKES_MODE_OFF, TIKTOK_LIKES_MODE_TICKER};
use tc_ui_kit::{create_isolated_test_ui_context, TestUiHarness, UiEvent};
use tc_ws::{
    marshal_unified_layout, parse_unified_layout, PluginOverlayWidget, PluginOverlayWidgetField,
    UnifiedWidgetLayout,
};

use crate::{
    align_rect, apply_drag_move, apply_resize, clamp_rect, compute_stage_metrics,
    format_tiktok_likes_mode_option, handle_rects, hit_test_stage, move_layer_z,
    normalize_canvas_preset, parse_tiktok_likes_mode_option, seed_plugin_defaults, snap_value,
    widget_screen_rect, CanvasItem, CustomCssTarget, OverlaysSubTab, OverlaysTabView, ResizeHandle,
    WidgetAlignment, WIDGET_KEY_TIKTOK_LIKES,
};

fn sample_rect(x: f64, y: f64, w: f64, h: f64, z: i32) -> UnifiedWidgetLayout {
    UnifiedWidgetLayout {
        x,
        y,
        w,
        h,
        z,
        scale: 100,
        visible: true,
    }
}

fn sample_item(key: &str, rect: UnifiedWidgetLayout) -> CanvasItem {
    CanvasItem {
        key: key.to_string(),
        title: key.to_string(),
        sample_body: "sample".to_string(),
        available: true,
        enabled: true,
        is_plugin: false,
        min_w: 10.0,
        min_h: 8.0,
        rect,
    }
}

#[test]
fn stage_metrics_and_widget_screen_rect() {
    let avail = Rect::from_min_size(Pos2::new(10.0, 20.0), Vec2::new(1000.0, 600.0));
    let m16 = compute_stage_metrics(avail, 1920, 1080);
    let aspect = m16.rect.width() / m16.rect.height();
    assert!(
        (aspect - (16.0 / 9.0)).abs() < 0.02,
        "expected 16:9 aspect, got {aspect}"
    );
    assert!(m16.rect.left() >= avail.left());
    assert!(m16.rect.right() <= avail.right() + 0.5);
    assert!(m16.rect.top() >= avail.top());
    assert!(m16.rect.bottom() <= avail.bottom() + 0.5);

    let m_vert = compute_stage_metrics(avail, 1080, 1920);
    assert!(m_vert.rect.height() > m_vert.rect.width());

    let wr = widget_screen_rect(m16.rect, &sample_rect(25.0, 50.0, 50.0, 25.0, 1));
    assert!((wr.left() - (m16.rect.left() + m16.rect.width() * 0.25)).abs() < 0.5);
    assert!((wr.top() - (m16.rect.top() + m16.rect.height() * 0.50)).abs() < 0.5);
    assert!((wr.width() - m16.rect.width() * 0.50).abs() < 0.5);
    assert!((wr.height() - m16.rect.height() * 0.25).abs() < 0.5);
}

#[test]
fn canvas_preset_labels() {
    assert_eq!(normalize_canvas_preset(1920, 1080), "1920×1080 (1080p)");
    assert_eq!(normalize_canvas_preset(1280, 720), "1280×720 (720p)");
    assert_eq!(normalize_canvas_preset(2560, 1440), "2560×1440 (1440p)");
    assert_eq!(normalize_canvas_preset(3840, 2160), "3840×2160 (4K)");
    assert_eq!(normalize_canvas_preset(1080, 1920), "1080×1920 (Vertical)");
    assert_eq!(normalize_canvas_preset(1600, 900), "Custom...");
}

#[test]
fn hit_test_handles_z_order_and_visibility() {
    let stage = Rect::from_min_size(Pos2::ZERO, Vec2::new(1000.0, 500.0));
    let back = sample_item("tts", sample_rect(20.0, 20.0, 40.0, 40.0, 1));
    let front = sample_item("chat", sample_rect(30.0, 30.0, 40.0, 40.0, 2));
    let mut hidden_r = sample_rect(30.0, 30.0, 40.0, 40.0, 9);
    hidden_r.visible = false;
    let hidden = sample_item("subtitles", hidden_r);

    let items = vec![back.clone(), front.clone(), hidden];

    // Overlap region returns frontmost visible item (chat).
    let hit = hit_test_stage(stage, &items, Pos2::new(400.0, 200.0), None, 12.0);
    assert_eq!(hit, Some(("chat".to_string(), None)));

    // Outside stage misses.
    assert_eq!(
        hit_test_stage(stage, &items, Pos2::new(980.0, 480.0), None, 12.0),
        None
    );

    // Every one of the 8 resize handles on the selected widget registers accurately.
    let br = widget_screen_rect(stage, &back.rect);
    for (expected, hr) in handle_rects(br, 12.0) {
        let h = hit_test_stage(stage, &items, hr.center(), Some("tts"), 12.0);
        assert_eq!(
            h,
            Some(("tts".to_string(), Some(expected))),
            "expected handle {expected:?} at {:?}",
            hr.center()
        );
    }
}

#[test]
fn resize_all_eight_handles_anchors_and_clamps() {
    let orig = sample_rect(20.0, 20.0, 40.0, 40.0, 1);

    // SE grows right/bottom, anchors left/top.
    let se = apply_resize(&orig, ResizeHandle::SE, 10.0, 8.0, false, 10.0, 8.0);
    assert_eq!((se.x, se.y, se.w, se.h), (20.0, 20.0, 50.0, 48.0));

    // NW moves left/top inward, anchors right/bottom (60, 60).
    let nw = apply_resize(&orig, ResizeHandle::NW, 6.0, 4.0, false, 10.0, 8.0);
    assert_eq!((nw.x, nw.y, nw.w, nw.h), (26.0, 24.0, 34.0, 36.0));

    // N changes only top/height.
    let n = apply_resize(&orig, ResizeHandle::N, 15.0, -6.0, false, 10.0, 8.0);
    assert_eq!((n.x, n.y, n.w, n.h), (20.0, 14.0, 40.0, 46.0));

    // NE changes top/height and width, anchors left/bottom.
    let ne = apply_resize(&orig, ResizeHandle::NE, 10.0, -4.0, false, 10.0, 8.0);
    assert_eq!((ne.x, ne.y, ne.w, ne.h), (20.0, 16.0, 50.0, 44.0));

    // E changes only width.
    let e = apply_resize(&orig, ResizeHandle::E, 100.0, 50.0, false, 10.0, 8.0);
    assert_eq!((e.x, e.y, e.w, e.h), (20.0, 20.0, 80.0, 40.0));

    // S changes only height and clamps to 100.
    let s = apply_resize(&orig, ResizeHandle::S, 50.0, 100.0, false, 10.0, 8.0);
    assert_eq!((s.x, s.y, s.w, s.h), (20.0, 20.0, 40.0, 80.0));

    // SW moves left & bottom, anchors right/top.
    let sw = apply_resize(&orig, ResizeHandle::SW, -4.0, 10.0, false, 10.0, 8.0);
    assert_eq!((sw.x, sw.y, sw.w, sw.h), (16.0, 20.0, 44.0, 50.0));

    // W moves left, enforces min_w=12 when dragged past opposite edge.
    let w = apply_resize(&orig, ResizeHandle::W, 80.0, 10.0, false, 12.0, 8.0);
    assert_eq!((w.x, w.y, w.w, w.h), (48.0, 20.0, 12.0, 40.0));
}

#[test]
fn grid_snapping_center_guides_and_alignment() {
    assert_eq!(snap_value(13.1, true), 14.0);
    assert_eq!(snap_value(12.9, true), 12.0);
    assert_eq!(snap_value(13.14, false), 13.1);
    assert_eq!(snap_value(f64::NAN, true), 0.0);

    // Center X for w=40 is 30.0; center Y for h=20 is 40.0.
    let orig = sample_rect(20.0, 30.0, 40.0, 20.0, 1);
    let snapped = apply_drag_move(&orig, 10.8, 9.4, true, 10.0, 8.0);
    assert!(snapped.snapped_cx);
    assert!(snapped.snapped_cy);
    assert_eq!(snapped.rect.x, 30.0);
    assert_eq!(snapped.rect.y, 40.0);

    // Off-center snaps to 2% grid.
    let free = apply_drag_move(&orig, -11.3, 19.2, true, 10.0, 8.0);
    assert!(!free.snapped_cx);
    assert!(!free.snapped_cy);
    assert_eq!(free.rect.x, 8.0);
    assert_eq!(free.rect.y, 50.0);

    // Edge clamping.
    let clamped = apply_drag_move(&orig, 999.0, -999.0, true, 10.0, 8.0);
    assert_eq!(clamped.rect.x, 60.0);
    assert_eq!(clamped.rect.y, 0.0);

    // Align helpers.
    let mut r = sample_rect(15.0, 15.0, 30.0, 20.0, 1);
    align_rect(&mut r, WidgetAlignment::Left);
    assert_eq!(r.x, 0.0);
    align_rect(&mut r, WidgetAlignment::CenterH);
    assert_eq!(r.x, 35.0);
    align_rect(&mut r, WidgetAlignment::Right);
    assert_eq!(r.x, 70.0);
    align_rect(&mut r, WidgetAlignment::CenterV);
    assert_eq!(r.y, 40.0);
    align_rect(&mut r, WidgetAlignment::Top);
    assert_eq!(r.y, 0.0);
    align_rect(&mut r, WidgetAlignment::Bottom);
    assert_eq!(r.y, 80.0);

    let mut invalid = UnifiedWidgetLayout {
        x: f64::INFINITY,
        y: f64::NEG_INFINITY,
        w: f64::NAN,
        h: 150.0,
        z: 5000,
        scale: 10,
        visible: true,
    };
    clamp_rect(&mut invalid, 12.0, 8.0);
    assert_eq!(
        (invalid.x, invalid.y, invalid.w, invalid.h),
        (0.0, 0.0, 12.0, 100.0)
    );
    assert_eq!(invalid.z, 999);
    assert_eq!(invalid.scale, 50);
}

#[test]
fn z_order_bring_forward_and_send_back() {
    let mut layout = BTreeMap::new();
    layout.insert(
        "subtitles".to_string(),
        sample_rect(0.0, 0.0, 50.0, 20.0, 2),
    );
    layout.insert("chat".to_string(), sample_rect(0.0, 0.0, 30.0, 50.0, 2)); // colliding Z
    layout.insert("tts".to_string(), sample_rect(0.0, 0.0, 50.0, 15.0, 1));

    let desc = vec![
        "subtitles".to_string(),
        "chat".to_string(),
        "tts".to_string(),
    ];

    // Frontmost cannot move further forward.
    assert!(!move_layer_z(&mut layout, &desc, "subtitles", 1));
    // Backmost cannot move further back.
    assert!(!move_layer_z(&mut layout, &desc, "tts", -1));

    // Bring chat forward over subtitles.
    assert!(move_layer_z(&mut layout, &desc, "chat", 1));
    assert!(layout["chat"].z > layout["subtitles"].z);
    assert!(layout["subtitles"].z > layout["tts"].z);

    // Send chat back again.
    let desc2 = vec![
        "chat".to_string(),
        "subtitles".to_string(),
        "tts".to_string(),
    ];
    assert!(move_layer_z(&mut layout, &desc2, "chat", -1));
    assert!(layout["subtitles"].z > layout["chat"].z);
    assert!(layout["chat"].z > layout["tts"].z);
}

#[test]
fn layout_json_round_trip_and_persistence() {
    let (session, _ctx, _rt) = create_isolated_test_ui_context();
    let mut view = OverlaysTabView::new(session.clone());

    // Modify built-in + tiktok_likes slots and persist.
    let ed = view.canvas_editor_mut();
    ed.canvas_w = 1280;
    ed.canvas_h = 720;
    ed.layout.insert(
        "tts".to_string(),
        UnifiedWidgetLayout {
            x: 12.0,
            y: 6.0,
            w: 44.0,
            h: 18.0,
            z: 2,
            scale: 115,
            visible: false,
        },
    );
    ed.layout.insert(
        WIDGET_KEY_TIKTOK_LIKES.to_string(),
        UnifiedWidgetLayout {
            x: 64.0,
            y: 80.0,
            w: 32.0,
            h: 14.0,
            z: 5,
            scale: 95,
            visible: true,
        },
    );
    ed.save_layout(&session).expect("save layout");

    let cfg = session.config_snapshot();
    assert_eq!(cfg.websocket.unified_overlay_width, 1280);
    assert_eq!(cfg.websocket.unified_overlay_height, 720);

    let reparsed = parse_unified_layout(&cfg.websocket.unified_layout_json, &[]);
    assert_eq!(reparsed["tts"].x, 12.0);
    assert_eq!(reparsed["tts"].scale, 115);
    assert!(!reparsed["tts"].visible);
    assert_eq!(reparsed[WIDGET_KEY_TIKTOK_LIKES].x, 64.0);
    assert!(reparsed[WIDGET_KEY_TIKTOK_LIKES].visible);

    // Raw JSON round-trip and reset.
    let json = marshal_unified_layout(&reparsed);
    view.canvas_editor_mut().layout_json_draft = json;
    view.canvas_editor_mut()
        .apply_raw_json(&session)
        .expect("apply raw json");

    view.canvas_editor_mut()
        .reset_layout(&session)
        .expect("reset layout");
    let reset_cfg = session.config_snapshot();
    assert_eq!(reset_cfg.websocket.unified_overlay_width, 1920);
    assert_eq!(reset_cfg.websocket.unified_overlay_height, 1080);
    assert!(reset_cfg.websocket.unified_layout_json.is_empty());
}

#[test]
fn tiktok_likes_mode_selector_persistence_and_legacy_migration() {
    assert_eq!(
        format_tiktok_likes_mode_option(TIKTOK_LIKES_MODE_OFF),
        "Off"
    );
    assert_eq!(
        format_tiktok_likes_mode_option(TIKTOK_LIKES_MODE_TICKER),
        "Compact Bottom Popup (ticker)"
    );
    assert_eq!(
        format_tiktok_likes_mode_option(TIKTOK_LIKES_MODE_FEED),
        "Chat Feed Rows (feed)"
    );
    assert_eq!(
        parse_tiktok_likes_mode_option("Compact Bottom Popup (ticker)"),
        TIKTOK_LIKES_MODE_TICKER
    );
    assert_eq!(
        parse_tiktok_likes_mode_option("Chat Feed Rows (feed)"),
        TIKTOK_LIKES_MODE_FEED
    );
    assert_eq!(parse_tiktok_likes_mode_option("Off"), TIKTOK_LIKES_MODE_OFF);

    let (session, _ctx, _rt) = create_isolated_test_ui_context();
    let mut view = OverlaysTabView::new(session.clone());
    assert_eq!(
        view.style_editors().chat_state.tiktok_likes_mode,
        TIKTOK_LIKES_MODE_OFF
    );

    // Switch to ticker -> persists mode + legacy flag true.
    view.style_editors_mut()
        .set_tiktok_likes_mode(&session, TIKTOK_LIKES_MODE_TICKER)
        .expect("set ticker");
    let c1 = session.config_snapshot();
    assert_eq!(
        c1.websocket.chat_overlay_tiktok_likes_mode,
        TIKTOK_LIKES_MODE_TICKER
    );
    assert!(c1.websocket.chat_overlay_show_tiktok_likes_feed);

    // Canvas editor reflects ticker mode enabling tiktok_likes widget.
    view.sync_from_config();
    let tt_item = view
        .canvas_editor()
        .items()
        .into_iter()
        .find(|i| i.key == WIDGET_KEY_TIKTOK_LIKES)
        .expect("tiktok_likes item");
    assert!(
        view.style_editors().chat_state.tiktok_likes_mode == TIKTOK_LIKES_MODE_TICKER
            && tt_item.available
    );

    // Switch to feed -> persists mode + legacy flag true.
    view.style_editors_mut()
        .set_tiktok_likes_mode(&session, TIKTOK_LIKES_MODE_FEED)
        .expect("set feed");
    let c2 = session.config_snapshot();
    assert_eq!(
        c2.websocket.chat_overlay_tiktok_likes_mode,
        TIKTOK_LIKES_MODE_FEED
    );
    assert!(c2.websocket.chat_overlay_show_tiktok_likes_feed);

    // Switch back to off -> clears legacy flag.
    view.style_editors_mut()
        .set_tiktok_likes_mode(&session, TIKTOK_LIKES_MODE_OFF)
        .expect("set off");
    let c3 = session.config_snapshot();
    assert_eq!(
        c3.websocket.chat_overlay_tiktok_likes_mode,
        TIKTOK_LIKES_MODE_OFF
    );
    assert!(!c3.websocket.chat_overlay_show_tiktok_likes_feed);

    // Legacy migration: empty mode + chat_overlay_show_tiktok_likes_feed=true -> ticker.
    session
        .update_config(|c| {
            c.websocket.chat_overlay_tiktok_likes_mode.clear();
            c.websocket.chat_overlay_show_tiktok_likes_feed = true;
        })
        .expect("update legacy");
    view.sync_from_config();
    assert_eq!(
        view.style_editors().chat_state.tiktok_likes_mode,
        TIKTOK_LIKES_MODE_TICKER
    );
}

#[test]
fn style_editors_persist_tts_chat_subtitles_and_custom_css() {
    let (session, _ctx, _rt) = create_isolated_test_ui_context();
    let mut view = OverlaysTabView::new(session.clone());

    // TTS position
    view.style_editors_mut()
        .set_tts_position(&session, "top")
        .expect("set tts pos");
    assert_eq!(
        session.config_snapshot().websocket.tts_overlay_position,
        "top"
    );

    // Chat behavior
    {
        let cs = &mut view.style_editors_mut().chat_state;
        cs.scroll_direction = "down".to_string();
        cs.show_summary = true;
        cs.summary_position = "top".to_string();
        cs.fade_seconds = 60;
        cs.group_messages = true;
        cs.tiktok_likes_mode = TIKTOK_LIKES_MODE_TICKER.to_string();
    }
    view.style_editors()
        .persist_chat_behavior(&session)
        .expect("persist chat behavior");
    let cfg = session.config_snapshot();
    assert_eq!(cfg.websocket.chat_overlay_scroll_direction, "down");
    assert!(cfg.websocket.chat_overlay_show_summary);
    assert_eq!(cfg.websocket.chat_overlay_summary_position, "top");
    assert_eq!(cfg.websocket.chat_overlay_fade_seconds, 60);
    assert!(cfg.websocket.chat_overlay_group_messages);
    assert_eq!(
        cfg.websocket.chat_overlay_tiktok_likes_mode,
        TIKTOK_LIKES_MODE_TICKER
    );

    // Subtitles style & custom CSS
    view.style_editors_mut()
        .subtitles_state
        .style
        .use_global_theme = false;
    view.style_editors_mut()
        .subtitles_state
        .style
        .sub_text_align = "center".to_string();
    view.style_editors_mut()
        .subtitles_state
        .style
        .sub_text_outline = true;
    view.style_editors_mut().subtitles_state.max_lines = 4;
    view.style_editors_mut()
        .persist_subtitles_style(&session)
        .expect("persist subs");
    let scfg = session.config_snapshot();
    assert_eq!(scfg.voice_subtitles.overlay_max_lines, 4);
    assert!(scfg
        .voice_subtitles
        .overlay_custom_css
        .contains("--sub-text-align: center;"));

    // Monospaced Custom CSS apply & reset
    view.style_editors_mut().css_target = CustomCssTarget::ChatAndTts;
    view.style_editors_mut().chat_css_draft = ".msg { opacity: 0.8; }".to_string();
    view.style_editors()
        .apply_custom_css(&session)
        .expect("apply css");
    assert_eq!(
        session.config_snapshot().websocket.overlay_custom_css,
        ".msg { opacity: 0.8; }"
    );
    view.style_editors_mut()
        .reset_custom_css(&session)
        .expect("reset css");
    assert!(session
        .config_snapshot()
        .websocket
        .overlay_custom_css
        .is_empty());

    // Plugin default seeding helper
    let pw = PluginOverlayWidget {
        key: "plugin:test:card".to_string(),
        style_schema: vec![PluginOverlayWidgetField {
            key: "accent".to_string(),
            field_type: "color".to_string(),
            default: Some(json!("#34d399")),
            ..Default::default()
        }],
        ..Default::default()
    };
    let mut pst = tc_config::PluginOverlayStyle::default();
    seed_plugin_defaults(&pw, &mut pst);
    assert_eq!(pst.values.get("accent"), Some(&json!("#34d399")));
}

#[test]
fn url_cards_token_regen_and_endpoints() {
    let (session, _ctx, _rt) = create_isolated_test_ui_context();
    let mut view = OverlaysTabView::new(session.clone());

    let tok1 = view
        .url_cards_mut()
        .regenerate_token(&session)
        .expect("regen 1");
    assert!(tok1.len() >= 16);
    assert_eq!(session.websocket_auth_token(), tok1);

    let tok2 = view
        .url_cards_mut()
        .regenerate_token(&session)
        .expect("regen 2");
    assert_ne!(tok1, tok2);

    let entries = view.url_cards().build_url_entries(&session);
    let paths: Vec<&str> = entries.iter().map(|e| e.path).collect();
    assert_eq!(
        paths,
        vec![
            "/overlay",
            "/overlay/tts",
            "/overlay/chat",
            "/overlay/subtitles"
        ]
    );
    // Masked URLs never leak the raw token.
    for e in &entries {
        assert!(!e.masked_url.contains(&tok2));
        assert!(e.url.contains(&tok2));
    }

    // Opt-in legacy designer adds /overlay/designer.
    session
        .update_config(|c| c.websocket.overlay_designer_enabled = true)
        .expect("enable designer");
    view.sync_from_config();
    let entries2 = view.url_cards().build_url_entries(&session);
    assert!(entries2.iter().any(|e| e.path == "/overlay/designer"));
}

#[test]
fn headless_render_all_subtabs_and_events() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            c.tts.enabled = true;
            c.logging.enabled = true;
            c.voice_subtitles.enabled = true;
            c.websocket.tts_overlay_enabled = true;
            c.websocket.chat_overlay_enabled = true;
            c.websocket.subtitles_overlay_enabled = true;
            c.websocket.chat_overlay_tiktok_likes_mode = TIKTOK_LIKES_MODE_TICKER.to_string();
        })
        .expect("enable overlays");

    let mut view = OverlaysTabView::new(session);
    let mut harness = TestUiHarness::new(Vec2::new(1280.0, 900.0));

    // Overview & URLs
    view.set_active_subtab(OverlaysSubTab::Overview);
    harness.run_frames(2, |ui| view.ui(ui, &mut ctx));
    harness.assert_contains_text("OBS Browser Source & WebSocket Server");
    harness.assert_contains_text("/overlay/tts");
    harness.assert_contains_text("/overlay/chat");
    harness.assert_contains_text("/overlay/subtitles");
    harness.assert_contains_text("Global Overlay Colors & Theme");

    // Unified Canvas
    view.set_active_subtab(OverlaysSubTab::Canvas);
    harness.run_frames(2, |ui| view.ui(ui, &mut ctx));
    harness.assert_contains_text("Unified Canvas Layout");
    harness.assert_contains_text("Now Speaking");
    harness.assert_contains_text("Live Chat");
    harness.assert_contains_text("Voice Subtitles");
    harness.assert_contains_text("TikTok Likes Popup");

    // TTS & Chat Style (including TikTok Likes Display Mode)
    view.set_active_subtab(OverlaysSubTab::TtsAndChat);
    harness.run_frames(2, |ui| view.ui(ui, &mut ctx));
    harness.assert_contains_text("Now Speaking (TTS) Card Style");
    harness.assert_contains_text("Chat Overlay Style & Behavior");
    harness.assert_contains_text("TikTok Likes Display:");
    harness.assert_contains_text("Compact Bottom Popup (ticker)");

    // Subtitles & Custom CSS
    view.set_active_subtab(OverlaysSubTab::SubtitlesAndCss);
    harness.run_frames(2, |ui| view.ui(ui, &mut ctx));
    harness.assert_contains_text("Voice Subtitles Style");
    harness.assert_contains_text("Custom CSS Editor");

    // Event handling refreshes from session
    ctx.session
        .update_config(|c| c.websocket.tts_overlay_position = "top".to_string())
        .expect("update pos");
    view.handle_event(&UiEvent::ConfigChanged);
    assert_eq!(view.style_editors().tts_state.position, "top");

    ctx.session
        .update_config(|c| c.websocket.unified_overlay_width = 2560)
        .expect("update width");
    view.handle_event(&UiEvent::OverlayLayoutChanged);
    assert_eq!(view.canvas_editor().canvas_w, 2560);
}

#[test]
fn canvas_pointer_drag_move_persists_layout() {
    let (session, mut ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            c.tts.enabled = true;
            c.websocket.tts_overlay_enabled = true;
            c.websocket.chat_overlay_enabled = false;
            c.websocket.subtitles_overlay_enabled = false;
        })
        .expect("configure");

    let mut view = OverlaysTabView::new(session.clone());
    view.set_active_subtab(OverlaysSubTab::Canvas);
    let mut harness = TestUiHarness::new(Vec2::new(1280.0, 900.0));

    // Settle layout first
    harness.run_frames(2, |ui| view.ui(ui, &mut ctx));

    let orig_tts = view.canvas_editor().layout["tts"];
    let stage = view
        .canvas_editor()
        .last_stage_rect()
        .expect("stage rect populated after render");
    let start = widget_screen_rect(stage, &orig_tts).center();
    let end = start + Vec2::new(80.0, 60.0);

    harness.run_frame_with_events(
        vec![
            egui::Event::PointerMoved(start),
            egui::Event::PointerButton {
                pos: start,
                button: egui::PointerButton::Primary,
                pressed: true,
                modifiers: egui::Modifiers::NONE,
            },
        ],
        |ui| view.ui(ui, &mut ctx),
    );
    harness.run_frame_with_events(vec![egui::Event::PointerMoved(end)], |ui| {
        view.ui(ui, &mut ctx);
    });
    harness.run_frame_with_events(
        vec![egui::Event::PointerButton {
            pos: end,
            button: egui::PointerButton::Primary,
            pressed: false,
            modifiers: egui::Modifiers::NONE,
        }],
        |ui| view.ui(ui, &mut ctx),
    );

    let after_tts = view.canvas_editor().layout["tts"];
    assert!(
        after_tts.x > orig_tts.x && after_tts.y > orig_tts.y,
        "expected pointer drag to move tts box down-right (stage={stage:?}, start={start:?}, orig={orig_tts:?}, after={after_tts:?})"
    );
    assert!(!session
        .config_snapshot()
        .websocket
        .unified_layout_json
        .is_empty());
}
