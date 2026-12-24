//! Headless unit tests and frame-time micro-benchmark for `tc-ui-shell`.
//!
//! Mirrors Go `internal/ui/main_window_test.go` and `internal/ui/launcher_test.go`
//! with strict temp/in-memory isolation (never touches `%APPDATA%` or `~/.config`).

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Instant;

use egui::{Pos2, RawInput, Rect, Vec2};
use tc_remote::{
    GpuInfo, InfoResponse as RemoteInfoResponse, ModelState, MODEL_KIND_TTS,
    MODEL_STATUS_DOWNLOADING, MODEL_STATUS_READY, STATE_LOADING, STATE_READY,
};
use tc_ui_kit::{
    apply_obsidian_theme, create_isolated_test_ui_context, PromptRequest, TestUiHarness, ToastKind,
    TopNavRequest, UiEvent,
};
use tc_ui_settings::SettingsSection;

use crate::{
    format_connected_remote_pill, resolve_remote_pill, LaunchErrorActions, LauncherSplash, MainTab,
    ShellOptions, TownCrierApp,
};

fn make_test_app(options: ShellOptions) -> (TownCrierApp, tokio::runtime::Runtime) {
    let (session, ui_ctx, rt) = create_isolated_test_ui_context();
    let bus = ui_ctx.bus.clone();
    let app = TownCrierApp::new_headless(session, rt.handle().clone(), bus, options);
    (app, rt)
}

#[test]
fn shell_creation_and_tab_switching() {
    let (mut app, _rt) = make_test_app(ShellOptions::default());
    assert_eq!(app.active_tab, MainTab::Dashboard);

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| app.render_ui(ui));
    harness.assert_contains_text("TownCrier");
    harness.assert_contains_text("Dashboard");
    harness.assert_contains_text("Viewers");
    harness.assert_contains_text("Settings");

    app.select_tab(MainTab::Viewers);
    assert_eq!(app.active_tab, MainTab::Viewers);
    harness.run_frame(|ui| app.render_ui(ui));

    app.select_tab(MainTab::Logs);
    assert_eq!(app.active_tab, MainTab::Logs);
    harness.run_frame(|ui| app.render_ui(ui));

    app.select_tab(MainTab::Bot);
    assert_eq!(app.active_tab, MainTab::Bot);
    harness.run_frame(|ui| app.render_ui(ui));

    app.select_tab(MainTab::Settings);
    assert_eq!(app.active_tab, MainTab::Settings);
    harness.run_frame(|ui| app.render_ui(ui));
}

#[test]
fn shell_panic_mute_toggle_and_custom_hotkey() {
    let (mut app, _rt) = make_test_app(ShellOptions::default());
    assert!(!app.session.is_panicked());

    let p1 = app.toggle_panic();
    assert!(p1);
    assert!(app.session.is_panicked());
    assert!(app.ui_ctx.status_message.contains("PANIC MUTE ACTIVE"));

    let mut harness = TestUiHarness::default();
    harness.run_frame(|ui| app.render_ui(ui));
    harness.assert_contains_text("PANIC MUTED");

    let p2 = app.toggle_panic();
    assert!(!p2);
    assert!(!app.session.is_panicked());
    assert!(app.ui_ctx.status_message.contains("cleared"));

    let _ = app.session.update_config(|c| {
        c.safety.panic_hotkey = "Alt+F9".to_string();
    });
    assert_eq!(app.current_panic_hotkey(), "Alt+F9");
    harness.run_frame(|ui| app.render_ui(ui));
    harness.assert_contains_text("Alt+F9");
}

#[test]
fn platform_status_resolution_and_badge_navigation() {
    let (mut app, _rt) = make_test_app(ShellOptions::default());

    // 1. Disabled -> gray Inactive
    let _ = app.session.update_config(|c| {
        let tw = c.platforms.entry("twitch".into()).or_default();
        tw.enabled = false;
        tw.account_name.clear();
    });
    assert_eq!(
        app.resolve_platform_status("twitch"),
        ("gray", "Twitch: Inactive".to_string())
    );

    // 2. Enabled, no channel -> yellow Needs config
    let _ = app.session.update_config(|c| {
        let tw = c.platforms.entry("twitch".into()).or_default();
        tw.enabled = true;
        tw.account_name.clear();
    });
    assert_eq!(
        app.resolve_platform_status("twitch"),
        (
            "yellow",
            "Twitch: Enabled (No Channel Configured)".to_string()
        )
    );

    // 3. Enabled with channel & connected -> green Live
    let _ = app.session.update_config(|c| {
        let tw = c.platforms.entry("twitch".into()).or_default();
        tw.enabled = true;
        tw.account_name = "streamer".into();
    });
    app.set_platform_status("twitch", "connected", "#streamer");
    assert_eq!(
        app.resolve_platform_status("twitch"),
        ("green", "Twitch: Live (#streamer)".to_string())
    );

    app.set_platform_status("twitch", "waiting", "");
    assert_eq!(app.resolve_platform_status("twitch").0, "yellow");

    app.set_platform_status("twitch", "disconnected", "network down");
    assert_eq!(
        app.resolve_platform_status("twitch"),
        ("red", "Twitch: Disconnected (network down)".to_string())
    );

    // 4. TopNavRequest routes cleanly to Settings -> Twitch
    app.ui_ctx
        .navigate(TopNavRequest::SettingsSection("twitch".into()));
    app.process_pending_nav();
    assert_eq!(app.active_tab, MainTab::Settings);
    assert_eq!(app.settings.active_section, SettingsSection::Twitch);
}

#[test]
fn top_nav_requests_route_every_target() {
    let (mut app, _rt) = make_test_app(ShellOptions::default());

    app.ui_ctx.navigate(TopNavRequest::Viewers);
    app.process_pending_nav();
    assert_eq!(app.active_tab, MainTab::Viewers);

    app.ui_ctx.navigate(TopNavRequest::Logs);
    app.process_pending_nav();
    assert_eq!(app.active_tab, MainTab::Logs);

    app.ui_ctx.navigate(TopNavRequest::Bot);
    app.process_pending_nav();
    assert_eq!(app.active_tab, MainTab::Bot);

    app.ui_ctx.navigate(TopNavRequest::Plugins);
    app.process_pending_nav();
    assert_eq!(app.active_tab, MainTab::Settings);
    assert_eq!(app.settings.active_section, SettingsSection::Plugins);

    app.ui_ctx
        .navigate(TopNavRequest::SettingsSection("remote_processing".into()));
    app.process_pending_nav();
    assert_eq!(app.active_tab, MainTab::Settings);
    assert_eq!(
        app.settings.active_section,
        SettingsSection::RemoteProcessing
    );

    app.ui_ctx.navigate(TopNavRequest::Dashboard);
    app.process_pending_nav();
    assert_eq!(app.active_tab, MainTab::Dashboard);
}

#[test]
fn remote_status_pill_states() {
    let (mut app, _rt) = make_test_app(ShellOptions::default());

    // Disabled -> hidden
    assert!(resolve_remote_pill(&app).is_none());

    // Enabled offline w/ local fallback -> Amber
    let _ = app.session.update_config(|c| {
        c.remote.enabled = true;
        c.remote.endpoint_url = "http://192.168.86.125:8770".into();
        c.remote.fallback_to_local = true;
    });
    app.set_remote_status(false, RemoteInfoResponse::default(), "dial tcp: timeout");
    let (dot, lbl) = resolve_remote_pill(&app).expect("pill visible");
    assert_eq!(dot, "yellow");
    assert!(lbl.contains("Local Fallback"));

    // Downloading model -> Amber %
    let mut dl_info = RemoteInfoResponse {
        state: STATE_LOADING.into(),
        ..Default::default()
    };
    dl_info.models.insert(
        "tts:kokoro".into(),
        ModelState {
            kind: MODEL_KIND_TTS.into(),
            id: "kokoro".into(),
            display_name: "Kokoro-82M".into(),
            status: MODEL_STATUS_DOWNLOADING.into(),
            progress_pct: 62,
            ..Default::default()
        },
    );
    let (dot, lbl) = format_connected_remote_pill(&dl_info);
    assert_eq!(dot, "yellow");
    assert!(lbl.contains("Downloading Kokoro-82M (62%)"));

    // Connected Ready w/ GPU -> Green + short name + VRAM
    let ready_info = RemoteInfoResponse {
        state: STATE_READY.into(),
        gpu: Some(GpuInfo {
            name: "NVIDIA GeForce RTX 2070 SUPER".into(),
            vram_used_mb: 1536,
            vram_total_mb: 8192,
        }),
        models: [(
            "tts:kokoro".into(),
            ModelState {
                kind: MODEL_KIND_TTS.into(),
                id: "kokoro".into(),
                display_name: "Kokoro-82M".into(),
                status: MODEL_STATUS_READY.into(),
                progress_pct: 100,
                ..Default::default()
            },
        )]
        .into_iter()
        .collect(),
        ..Default::default()
    };
    let (dot, lbl) = format_connected_remote_pill(&ready_info);
    assert_eq!(dot, "green");
    assert!(lbl.contains("RTX 2070 SUPER"));
    assert!(lbl.contains("1.5/8.0 GB"));
}

#[test]
fn ui_event_draining_and_update_pill() {
    let (mut app, _rt) = make_test_app(ShellOptions::default());
    let bus = app.ui_ctx.bus.clone();

    bus.send(UiEvent::StatusMessage("Connected to Twitch!".into()));
    bus.send(UiEvent::Toast {
        kind: ToastKind::Success,
        message: "Saved voice profile".into(),
    });
    bus.send(UiEvent::VolumeChanged(0.42));
    bus.send(UiEvent::UpdateAvailable {
        tag: "v2.5.0".into(),
        body: "Release notes".into(),
        url: "https://example.com/release".into(),
    });
    bus.send(UiEvent::PlatformStatus {
        platform: "kick".into(),
        status: "connected".into(),
        detail: "kickuser".into(),
    });

    let drained = app.drain_events();
    assert!(drained >= 4);
    assert!((app.volume_draft - 0.42).abs() < 0.001);
    assert_eq!(
        app.pending_update.as_ref().map(|u| u.tag.as_str()),
        Some("v2.5.0")
    );
    assert!(app
        .ui_ctx
        .toasts
        .iter()
        .any(|t| t.message.contains("Saved voice profile")));

    let mut harness = TestUiHarness::default();
    harness.run_frame(|ui| app.render_ui(ui));
    harness.assert_contains_text("Update v2.5.0");
}

#[test]
fn prompt_input_modal_replies_via_oneshot() {
    let (mut app, _rt) = make_test_app(ShellOptions::default());
    let (tx, mut rx) = tokio::sync::oneshot::channel();
    app.ui_ctx.bus.send(UiEvent::PromptInput(PromptRequest {
        title: "Rename Preset".into(),
        prompt: "Enter new preset name:".into(),
        default_value: "Main Overlay".into(),
        reply: Arc::new(parking_lot::Mutex::new(Some(tx))),
    }));

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| app.render_ui(ui));
    assert!(app.active_prompt.is_some());
    harness.assert_contains_text("Rename Preset");
    harness.assert_contains_text("Enter new preset name:");

    // Simulate clicking OK by delivering reply directly
    if let Some(modal) = app.active_prompt.take() {
        if let Some(sender) = modal.request.reply.lock().take() {
            let _ = sender.send(("Stream Overlay 2".into(), true));
        }
    }
    let (val, ok) = rx.try_recv().expect("oneshot reply");
    assert!(ok);
    assert_eq!(val, "Stream Overlay 2");
}

#[test]
fn demo_mode_renders_rich_shell_and_geometry_persists() {
    let (mut app, _rt) = make_test_app(ShellOptions {
        demo_mode: true,
        ..Default::default()
    });
    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| app.render_ui(ui));

    harness.assert_contains_text("TownCrier");
    harness.assert_contains_text("DEMO");
    harness.assert_contains_text("LIVE");
    harness.assert_contains_text("RTX 2070 SUPER");
    assert!(app.logs.entries().len() >= 250);

    // Geometry persistence writes to isolated MemoryStore
    app.last_window_w = 1480;
    app.last_window_h = 920;
    app.shutdown();
    let loaded = app.session.config_store().load().expect("load cfg");
    assert_eq!(loaded.window_width, 1480);
    assert_eq!(loaded.window_height, 920);
}

#[test]
fn launcher_splash_status_and_error_recovery() {
    let mut splash = LauncherSplash::new("2.0.0-rs");
    splash.set_config_status(true, "Loaded");
    splash.set_audio_status(true, "WASAPI Ready");
    splash.set_download_model("Kokoro-82M");
    splash.set_download_progress(50 * 1024 * 1024, 100 * 1024 * 1024);
    assert!((splash.download_fraction() - 0.5).abs() < 0.01);
    assert!(splash.status_text.contains("Kokoro-82M"));

    let mut harness = TestUiHarness::new(Vec2::new(500.0, 360.0));
    harness.run_frame(|ui| splash.ui(ui));
    harness.assert_contains_text("TownCrier v2.0.0-rs");
    harness.assert_contains_text("Configuration: Loaded");

    // Long error detail must render cleanly without panicking or breaking compact width
    let retried = Arc::new(AtomicBool::new(false));
    let retried_c = Arc::clone(&retried);
    splash.show_fatal_error(
        "Download failed",
        "Kokoro-82M:directml, ".repeat(12),
        LaunchErrorActions {
            on_retry: Some(Arc::new(move || retried_c.store(true, Ordering::SeqCst))),
            on_skip: Some(Arc::new(|| {})),
            on_quit: Some(Arc::new(|| {})),
        },
    );
    harness.run_frames(2, |ui| splash.ui(ui));
    harness.assert_contains_text("Retry Download");
    harness.assert_contains_text("Skip & Launch App");
    harness.assert_contains_text("Quit");
    assert!(!retried.load(Ordering::SeqCst));
}

#[test]
fn perf_hud_toggle_tracks_rolling_fps() {
    let (mut app, _rt) = make_test_app(ShellOptions::default());
    assert!(!app.perf_hud_visible);
    app.perf_hud_visible = true;

    let mut harness = TestUiHarness::default();
    harness.run_frames(5, |ui| app.render_ui(ui));
    assert!(app.avg_frame_ms() >= 0.0);
    harness.assert_contains_text("Perf:");
    harness.assert_contains_text("FPS");
}

fn measure_percentiles(
    warmup: usize,
    iters: usize,
    mut render_fn: impl FnMut(&mut egui::Ui),
) -> (f64, f64, f64) {
    let ctx = egui::Context::default();
    apply_obsidian_theme(&ctx);
    let viewport = Rect::from_min_size(Pos2::ZERO, Vec2::new(1280.0, 820.0));
    let mut t = 0.0_f64;

    for _ in 0..warmup {
        t += 1.0 / 60.0;
        let raw = RawInput {
            screen_rect: Some(viewport),
            time: Some(t),
            ..Default::default()
        };
        let mut out = ctx.run_ui(raw, |ui| {
            render_fn(ui);
        });
        out.textures_delta.clear();
    }

    let mut samples_ms = Vec::with_capacity(iters);
    for _ in 0..iters {
        t += 1.0 / 60.0;
        let raw = RawInput {
            screen_rect: Some(viewport),
            time: Some(t),
            ..Default::default()
        };
        let start = Instant::now();
        let mut out = ctx.run_ui(raw, |ui| {
            render_fn(ui);
        });
        let elapsed_ms = start.elapsed().as_secs_f64() * 1000.0;
        out.textures_delta.clear();
        samples_ms.push(elapsed_ms);
    }

    samples_ms.sort_by(|a, b| a.partial_cmp(b).unwrap_or(std::cmp::Ordering::Equal));
    let pct = |p: f64| -> f64 {
        let idx = ((samples_ms.len() - 1) as f64 * p).round() as usize;
        samples_ms[idx]
    };
    (pct(0.50), pct(0.95), pct(0.99))
}

#[test]
fn benchmark_ui_frame_latencies() {
    let warmup = 20;
    let iters = 60;

    // 1. Dashboard (demo)
    let (mut app, _rt) = make_test_app(ShellOptions {
        demo_mode: true,
        ..Default::default()
    });
    let (d50, d95, d99) = measure_percentiles(warmup, iters, |ui| {
        egui::CentralPanel::default().show(ui, |ui| {
            app.dashboard.ui(ui, &mut app.ui_ctx);
        });
    });

    // 2. Viewers (demo)
    let (v50, v95, v99) = measure_percentiles(warmup, iters, |ui| {
        egui::CentralPanel::default().show(ui, |ui| {
            app.viewers.ui(ui, &mut app.ui_ctx);
        });
    });

    // 3. Logs (10,000 rows virtualized)
    app.logs.clear_entries();
    app.logs.seed_demo_data(10_000);
    let (l50, l95, l99) = measure_percentiles(warmup, iters, |ui| {
        egui::CentralPanel::default().show(ui, |ui| {
            app.logs.ui(ui, &mut app.ui_ctx);
        });
    });

    // 4. Bot Studio (demo)
    let (b50, b95, b99) = measure_percentiles(warmup, iters, |ui| {
        egui::CentralPanel::default().show(ui, |ui| {
            app.bot.ui(ui, &mut app.ui_ctx);
        });
    });

    // 5. Settings + Search
    app.settings.open_search();
    let (s50, s95, s99) = measure_percentiles(warmup, iters, |ui| {
        egui::CentralPanel::default().show(ui, |ui| {
            app.settings.ui(ui, &mut app.ui_ctx);
        });
    });

    // 6. Full MainWindow shell (demo, Dashboard active)
    app.select_tab(MainTab::Dashboard);
    let (m50, m95, m99) = measure_percentiles(warmup, iters, |ui| {
        app.render_ui(ui);
    });

    println!(
        "\n=== TownCrier-rs UI Frame Latency Micro-Benchmark (warmup={warmup}, timed={iters}) ==="
    );
    println!("  Dashboard (demo)       : p50={d50:.3} ms  p95={d95:.3} ms  p99={d99:.3} ms");
    println!("  Viewers (demo)         : p50={v50:.3} ms  p95={v95:.3} ms  p99={v99:.3} ms");
    println!("  Logs (10,000 rows)     : p50={l50:.3} ms  p95={l95:.3} ms  p99={l99:.3} ms");
    println!("  Bot Studio (demo)      : p50={b50:.3} ms  p95={b95:.3} ms  p99={b99:.3} ms");
    println!("  Settings + Search      : p50={s50:.3} ms  p95={s95:.3} ms  p99={s99:.3} ms");
    println!("  Full MainWindow shell  : p50={m50:.3} ms  p95={m95:.3} ms  p99={m99:.3} ms");

    // Ensure valid non-negative timings recorded
    assert!(d50 >= 0.0 && l50 >= 0.0 && m50 >= 0.0);
}

#[test]
fn persisted_window_size_accounts_for_zoom_factor() {
    // Same OS logical size (1280x820) viewed at different zoom factors must persist back as 1280x820.
    for zoom in [0.85_f32, 1.0, 1.25] {
        let egui_rect = Rect::from_min_size(Pos2::ZERO, Vec2::new(1280.0 / zoom, 820.0 / zoom));
        assert_eq!(
            crate::persisted_window_size_from_inner_rect(egui_rect, zoom),
            Some((1280, 820)),
            "zoom={zoom} must not inflate persisted window size"
        );
    }

    // Tiny transient rects below minimum dimensions are ignored.
    let tiny = Rect::from_min_size(Pos2::ZERO, Vec2::new(200.0, 150.0));
    assert_eq!(
        crate::persisted_window_size_from_inner_rect(tiny, 0.85),
        None
    );
}

#[test]
fn clamped_initial_window_inner_size_heals_oversized_window() {
    let zoom = 0.85_f32;
    // User's inflated config window (2421x1775 OS logical px) on a 2560x1440 monitor at zoom=0.85.
    let inner_rect = Rect::from_min_size(Pos2::ZERO, Vec2::new(2421.0 / zoom, 1775.0 / zoom));
    let monitor_size = Vec2::new(2560.0 / zoom, 1440.0 / zoom);
    let target = crate::clamped_initial_window_inner_size(inner_rect, monitor_size, zoom)
        .expect("inflated 1775px-tall window must be clamped on 1440px monitor");
    let target_os_w = (target.x * zoom).round() as i32;
    let target_os_h = (target.y * zoom).round() as i32;
    assert!(target_os_w <= 2544, "width {target_os_w} must fit monitor");
    assert!(
        target_os_h <= 1360,
        "height {target_os_h} must fit monitor minus taskbar/titlebar"
    );

    // Already-fitting window returns None.
    let fitting_rect = Rect::from_min_size(Pos2::ZERO, Vec2::new(1280.0 / zoom, 820.0 / zoom));
    assert_eq!(
        crate::clamped_initial_window_inner_size(fitting_rect, monitor_size, zoom),
        None
    );
}
