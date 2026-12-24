//! Obsidian Slate startup progress splash (`LauncherSplash`).
//!
//! Mirrors Go `internal/ui/launcher.go` with a compact, fixed-max-width checklist,
//! indeterminate and determinate download progress bars, and Retry/Skip/Quit error recovery.

use std::sync::Arc;
use std::time::{Duration, Instant};

use egui::{
    Align, Align2, Color32, CornerRadius, FontId, Frame, Layout, Margin, ProgressBar, RichText,
    Sense, Stroke, Ui, Vec2,
};
use tc_ui_kit::{
    badge_pill_small, danger_button, primary_button, subtle_divider, BadgeTone, COLOR_CARD_BORDER,
    COLOR_CARD_SURFACE, COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE, COLOR_OBSIDIAN_SLATE,
    COLOR_SKY_BLUE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED, COLOR_STATUS_GRAY, COLOR_SUCCESS_GREEN,
    COLOR_WARNING_AMBER,
};

/// Current lifecycle phase of an asynchronous launch step.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum LaunchStepState {
    Pending,
    Ready(String),
    Warning(String),
    Error(String),
}

impl LaunchStepState {
    pub fn dot_color(&self) -> Color32 {
        match self {
            Self::Pending => COLOR_STATUS_GRAY,
            Self::Ready(_) => COLOR_SUCCESS_GREEN,
            Self::Warning(_) => COLOR_WARNING_AMBER,
            Self::Error(_) => tc_ui_kit::COLOR_DANGER_RED,
        }
    }

    pub fn detail(&self, prefix: &str, pending_default: &str) -> String {
        match self {
            Self::Pending => pending_default.to_string(),
            Self::Ready(msg) => format!("{prefix}: {msg}"),
            Self::Warning(msg) => format!("Warning: {prefix}: {msg}"),
            Self::Error(msg) => format!("Error: {prefix}: {msg}"),
        }
    }
}

/// Optional action callbacks invoked when a fatal startup error occurs.
pub struct LaunchErrorActions {
    pub on_retry: Option<Arc<dyn Fn() + Send + Sync>>,
    pub on_skip: Option<Arc<dyn Fn() + Send + Sync>>,
    pub on_quit: Option<Arc<dyn Fn() + Send + Sync>>,
}

/// Obsidian Slate startup splash tracking Config, Audio, and Neural TTS initialization.
pub struct LauncherSplash {
    pub app_version: String,
    pub status_text: String,
    pub config_step: LaunchStepState,
    pub audio_step: LaunchStepState,
    pub tts_step: LaunchStepState,
    pub download_model: String,
    pub download_current: u64,
    pub download_total: u64,
    pub downloading: bool,
    pub fatal_error: bool,
    pub finished: bool,
    last_download_update: Option<Instant>,
    pub actions: LaunchErrorActions,
}

impl Default for LauncherSplash {
    fn default() -> Self {
        Self::new(env!("CARGO_PKG_VERSION"))
    }
}

impl LauncherSplash {
    /// Creates a new `LauncherSplash` initialized to the startup checklist.
    pub fn new(app_version: impl Into<String>) -> Self {
        Self {
            app_version: app_version.into(),
            status_text: "Starting up subsystems...".to_string(),
            config_step: LaunchStepState::Pending,
            audio_step: LaunchStepState::Pending,
            tts_step: LaunchStepState::Pending,
            download_model: String::new(),
            download_current: 0,
            download_total: 0,
            downloading: false,
            fatal_error: false,
            finished: false,
            last_download_update: None,
            actions: LaunchErrorActions {
                on_retry: None,
                on_skip: None,
                on_quit: None,
            },
        }
    }

    pub fn set_status(&mut self, msg: impl Into<String>) {
        self.status_text = msg.into();
    }

    pub fn set_config_status(&mut self, ok: bool, detail: impl Into<String>) {
        let d = detail.into();
        self.config_step = if ok {
            LaunchStepState::Ready(d)
        } else {
            LaunchStepState::Warning(d)
        };
    }

    pub fn set_audio_status(&mut self, ok: bool, detail: impl Into<String>) {
        let d = detail.into();
        self.audio_step = if ok {
            LaunchStepState::Ready(d)
        } else {
            LaunchStepState::Warning(d)
        };
    }

    pub fn set_tts_status(&mut self, ok: bool, detail: impl Into<String>) {
        let d = detail.into();
        self.downloading = false;
        self.tts_step = if ok {
            self.fatal_error = false;
            LaunchStepState::Ready(d)
        } else {
            LaunchStepState::Error(d)
        };
    }

    pub fn set_download_model(&mut self, name: impl Into<String>) {
        self.download_model = name.into();
    }

    /// Throttled determinate download progress update (up to ~20 Hz while in progress).
    pub fn set_download_progress(&mut self, current: u64, total: u64) {
        let now = Instant::now();
        if current < total {
            if let Some(prev) = self.last_download_update {
                if now.saturating_duration_since(prev) < Duration::from_millis(50) {
                    return;
                }
            }
        }
        self.last_download_update = Some(now);
        self.downloading = true;
        self.fatal_error = false;
        self.download_current = current;
        self.download_total = total;

        let model_name = if self.download_model.trim().is_empty() {
            "Voice"
        } else {
            self.download_model.trim()
        };
        let cur_mb = current as f64 / (1024.0 * 1024.0);
        let tot_mb = total as f64 / (1024.0 * 1024.0);
        let pct = if total > 0 {
            ((current as f64 / total as f64) * 100.0).clamp(0.0, 100.0)
        } else {
            0.0
        };
        self.status_text =
            format!("Downloading & extracting {model_name} models... {cur_mb:.1} / {tot_mb:.1} MB");
        self.tts_step = LaunchStepState::Ready(format!("Downloading ({pct:.0}%)..."));
    }

    pub fn show_fatal_error(
        &mut self,
        status_msg: impl Into<String>,
        tts_detail: impl Into<String>,
        actions: LaunchErrorActions,
    ) {
        self.downloading = false;
        self.fatal_error = true;
        self.status_text = status_msg.into();
        self.tts_step = LaunchStepState::Error(tts_detail.into());
        self.actions = actions;
    }

    pub fn mark_ready(&mut self) {
        self.finished = true;
        self.downloading = false;
        self.fatal_error = false;
    }

    /// Returns the clamped download fraction in `[0.0, 1.0]`.
    pub fn download_fraction(&self) -> f32 {
        if self.download_total == 0 {
            0.0
        } else {
            (self.download_current as f64 / self.download_total as f64).clamp(0.0, 1.0) as f32
        }
    }

    /// Renders the centered Obsidian Slate splash card with compact max width (480px).
    pub fn ui(&mut self, ui: &mut Ui) {
        let avail = ui.available_size();
        ui.painter()
            .rect_filled(ui.max_rect(), CornerRadius::ZERO, COLOR_OBSIDIAN_SLATE);

        let card_w = 460.0_f32.min((avail.x - 24.0).max(280.0));
        ui.vertical_centered(|ui| {
            let top_pad = ((avail.y - 265.0) * 0.42).max(6.0);
            ui.add_space(top_pad);

            ui.allocate_ui_with_layout(
                Vec2::new(card_w, 0.0),
                Layout::top_down(Align::Center),
                |ui| {
                    ui.set_max_width(card_w);
                    Frame::NONE
                        .fill(COLOR_CARD_SURFACE)
                        .stroke(Stroke::new(1.0, COLOR_CARD_BORDER))
                        .corner_radius(CornerRadius::same(12))
                        .inner_margin(Margin::symmetric(20, 14))
                        .show(ui, |ui| {
                            ui.set_max_width(card_w - 40.0);
                            ui.set_min_width((card_w - 40.0).max(200.0));

                            // Brand glyph + Title
                            ui.vertical_centered(|ui| {
                                let (glyph_rect, _) =
                                    ui.allocate_exact_size(Vec2::splat(38.0), Sense::hover());
                                ui.painter().rect_filled(
                                    glyph_rect,
                                    CornerRadius::same(10),
                                    COLOR_SKY_BLUE,
                                );
                                ui.painter().text(
                                    glyph_rect.center(),
                                    Align2::CENTER_CENTER,
                                    "TC",
                                    FontId::proportional(18.0),
                                    COLOR_OBSIDIAN_SLATE,
                                );
                                ui.add_space(6.0);
                                ui.label(
                                    RichText::new(format!("TownCrier v{}", self.app_version))
                                        .size(18.0)
                                        .strong()
                                        .color(COLOR_CHROME_WHITE),
                                );
                                ui.label(
                                    RichText::new("Local Neural TTS Stream Chat Reader")
                                        .size(11.5)
                                        .italics()
                                        .color(COLOR_DISABLED_SLATE),
                                );
                            });

                            ui.add_space(8.0);

                            // Progress bar (indeterminate or determinate download)
                            if self.fatal_error {
                                badge_pill_small(ui, "Startup Interrupted", BadgeTone::Rose);
                            } else if self.downloading {
                                ui.add(
                                    ProgressBar::new(self.download_fraction())
                                        .show_percentage()
                                        .fill(COLOR_SKY_BLUE)
                                        .desired_width(ui.available_width()),
                                );
                            } else {
                                let t = ui.input(|i| i.time) as f32;
                                let pulse = (t * 0.65).fract();
                                ui.add(
                                    ProgressBar::new(pulse)
                                        .animate(true)
                                        .fill(COLOR_SKY_BLUE)
                                        .desired_width(ui.available_width()),
                                );
                                ui.ctx().request_repaint();
                            }

                            ui.add_space(5.0);
                            // Truncated single-line status message so long errors never stretch width
                            ui.add(
                                egui::Label::new(
                                    RichText::new(&self.status_text)
                                        .size(12.0)
                                        .color(COLOR_SLATE_MUTED),
                                )
                                .truncate(),
                            );

                            ui.add_space(6.0);
                            subtle_divider(ui);
                            ui.add_space(6.0);

                            // Phased checklist
                            render_step_row(
                                ui,
                                self.config_step.dot_color(),
                                &self
                                    .config_step
                                    .detail("Configuration", "Reading configuration..."),
                            );
                            render_step_row(
                                ui,
                                self.audio_step.dot_color(),
                                &self.audio_step.detail(
                                    "Audio Playback",
                                    "Enumerating WASAPI playback devices...",
                                ),
                            );
                            render_step_row(
                                ui,
                                self.tts_step.dot_color(),
                                &self
                                    .tts_step
                                    .detail("Neural TTS", "Loading neural TTS engine..."),
                            );

                            // Fatal error recovery controls
                            if self.fatal_error {
                                ui.add_space(8.0);
                                ui.horizontal_wrapped(|ui| {
                                    if self.actions.on_retry.is_some()
                                        && primary_button(ui, "Retry Download").clicked()
                                    {
                                        if let Some(cb) = self.actions.on_retry.clone() {
                                            self.fatal_error = false;
                                            self.tts_step = LaunchStepState::Pending;
                                            self.status_text = "Retrying startup...".to_string();
                                            cb();
                                        }
                                    }
                                    if self.actions.on_skip.is_some()
                                        && ui.button("Skip & Launch App").clicked()
                                    {
                                        if let Some(cb) = self.actions.on_skip.clone() {
                                            self.fatal_error = false;
                                            self.status_text =
                                                "Skipping failed model & launching app..."
                                                    .to_string();
                                            cb();
                                        }
                                    }
                                    if self.actions.on_quit.is_some()
                                        && danger_button(ui, "Quit", false).clicked()
                                    {
                                        if let Some(cb) = self.actions.on_quit.clone() {
                                            cb();
                                        }
                                    }
                                });
                            }
                        });
                },
            );
        });
    }
}

fn render_step_row(ui: &mut Ui, dot_color: Color32, text: &str) {
    ui.horizontal(|ui| {
        let (dot_rect, _) = ui.allocate_exact_size(Vec2::splat(10.0), Sense::hover());
        ui.painter()
            .circle_filled(dot_rect.center(), 4.0, dot_color);
        ui.add(
            egui::Label::new(
                RichText::new(text)
                    .size(12.0)
                    .color(COLOR_SKY_SOFT.lerp_to_gamma(COLOR_SLATE_MUTED, 0.7)),
            )
            .truncate(),
        );
    });
    ui.add_space(3.0);
}
