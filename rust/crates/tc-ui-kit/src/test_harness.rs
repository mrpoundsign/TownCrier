//! Headless `egui` test harness and strict temp-isolated `Session` constructor.
//!
//! Guarantees zero access to real `%APPDATA%` / `~/.config` directories during unit tests.

use std::sync::Arc;

use egui::{Context, Event, Pos2, RawInput, Rect, Shape, Vec2};
use tc_app::Session;
use tc_config::{Config, MemoryStore as ConfigMemoryStore};
use tc_secrets::MemoryStore as SecretsMemoryStore;

use crate::bus::{MockPlatformDialogs, UiBus, UiContext};
use crate::theme::apply_obsidian_theme;

/// Headless frame runner for testing any TownCrier UI view without X11/GPU/display servers.
pub struct TestUiHarness {
    pub ctx: Context,
    pub viewport_size: Vec2,
    pub last_shapes: Vec<Shape>,
    pub time_secs: f64,
}

impl Default for TestUiHarness {
    fn default() -> Self {
        Self::new(Vec2::new(1280.0, 820.0))
    }
}

impl TestUiHarness {
    pub fn new(viewport_size: Vec2) -> Self {
        let ctx = Context::default();
        apply_obsidian_theme(&ctx);
        Self {
            ctx,
            viewport_size,
            last_shapes: Vec::new(),
            time_secs: 0.0,
        }
    }

    /// Executes one headless frame rendering `add_contents` inside a `CentralPanel`.
    pub fn run_frame(&mut self, add_contents: impl FnMut(&mut egui::Ui)) {
        self.run_frame_with_events(Vec::new(), add_contents);
    }

    /// Executes one headless frame with injected pointer/keyboard `events`.
    pub fn run_frame_with_events(
        &mut self,
        events: Vec<Event>,
        mut add_contents: impl FnMut(&mut egui::Ui),
    ) {
        self.time_secs += 1.0 / 60.0;
        let raw = RawInput {
            screen_rect: Some(Rect::from_min_size(Pos2::ZERO, self.viewport_size)),
            time: Some(self.time_secs),
            events,
            ..Default::default()
        };
        let mut out = self.ctx.run_ui(raw, |ui| {
            egui::CentralPanel::default().show(ui, |ui| {
                add_contents(ui);
            });
        });
        out.textures_delta.clear();
        self.last_shapes = out.shapes.into_iter().map(|cs| cs.shape).collect();
    }

    /// Runs `n` consecutive frames (useful to settle layout and animations).
    pub fn run_frames(&mut self, n: usize, mut add_contents: impl FnMut(&mut egui::Ui)) {
        for _ in 0..n {
            self.run_frame(&mut add_contents);
        }
    }

    /// Collects all rendered text strings emitted during the most recent frame.
    pub fn collected_texts(&self) -> Vec<String> {
        let mut out = Vec::new();
        for s in &self.last_shapes {
            collect_shape_text(s, &mut out);
        }
        out
    }

    /// Returns `true` if any rendered text shape in the last frame contains `needle`.
    pub fn contains_text(&self, needle: &str) -> bool {
        self.collected_texts().iter().any(|t| t.contains(needle))
    }

    /// Asserts that `needle` appears in the last frame's rendered text.
    pub fn assert_contains_text(&self, needle: &str) {
        let all = self.collected_texts();
        assert!(
            all.iter().any(|t| t.contains(needle)),
            "expected UI text containing {needle:?}, rendered texts: {all:?}"
        );
    }

    /// Asserts that `needle` does NOT appear in the last frame's rendered text.
    pub fn assert_not_contains_text(&self, needle: &str) {
        let all = self.collected_texts();
        assert!(
            !all.iter().any(|t| t.contains(needle)),
            "unexpected UI text containing {needle:?} in rendered texts: {all:?}"
        );
    }
}

fn collect_shape_text(shape: &Shape, out: &mut Vec<String>) {
    match shape {
        Shape::Text(t) => out.push(t.galley.job.text.clone()),
        Shape::Vec(v) => {
            for inner in v {
                collect_shape_text(inner, out);
            }
        }
        _ => {}
    }
}

/// Creates a strictly isolated `(Arc<Session>, UiContext, tokio::runtime::Runtime)` backed
/// exclusively by in-memory config/secret stores (never touches `%APPDATA%` or `~/.config`).
pub fn create_isolated_test_ui_context() -> (Arc<Session>, UiContext, tokio::runtime::Runtime) {
    let rt = tokio::runtime::Builder::new_multi_thread()
        .worker_threads(2)
        .enable_all()
        .build()
        .expect("build tokio runtime for UI test");
    let cfg = Config::default();
    let cfg_store: Arc<dyn tc_config::Store> = Arc::new(ConfigMemoryStore::new(Some(cfg.clone())));
    let secrets: Arc<dyn tc_secrets::SecretStore> = Arc::new(SecretsMemoryStore::new());
    let session = Arc::new(Session::new(
        Some(cfg),
        Some(secrets),
        Some(cfg_store),
        Vec::new(),
    ));
    let bus = UiBus::new();
    let ui_ctx = UiContext::new(Arc::clone(&session), rt.handle().clone(), bus)
        .with_dialogs(Arc::new(MockPlatformDialogs::new()));
    (session, ui_ctx, rt)
}
