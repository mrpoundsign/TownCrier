//! Desktop log & detached live log window appearance settings and editor UI.
//!
//! Ported from Go `internal/ui/log_style_editor.go`.

use egui::{Color32, RichText, Slider, Ui};
use serde::{Deserialize, Serialize};
use tc_ui_kit::{
    color_picker_row, form_row, parse_hex_color, section_card, subgroup_box, subsection_header,
    toggle_switch, COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE, COLOR_OBSIDIAN_SLATE, COLOR_SKY_BLUE,
    COLOR_SLATE_MUTED,
};

const BG_PRESETS: &[&str] = &["#0F172A", "#151F32", "#0B1120", "#111827", "#000000"];
const TEXT_PRESETS: &[&str] = &["#F8FAFC", "#E2EAF4", "#CBD5E1", "#FEF3C7", "#BAE6FD"];
const NAME_PRESETS: &[&str] = &["#38BDF8", "#A78BFA", "#34D399", "#FBBF24", "#FB7185"];

/// Customizable appearance settings for log rows and detached Live Log windows.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct LogStyleSettings {
    pub font_size: f32,
    pub opacity: f32,
    pub bg_color: String,
    pub text_color: String,
    pub name_color: String,
    pub translated_color: String,
    pub show_timestamps: bool,
    pub show_avatars: bool,
    pub show_stt: bool,
    pub show_badges: bool,
    pub show_platform_tags: bool,
    pub show_status_pills: bool,
    pub show_emotes: bool,
    pub use_user_name_colors: bool,
    pub platform_name_colors: bool,
    pub platform_row_colors: bool,
    pub group_consecutive: bool,
    pub sync_with_overlay: bool,
}

impl Default for LogStyleSettings {
    fn default() -> Self {
        Self {
            font_size: 13.0,
            opacity: 1.0,
            bg_color: "#0F172A".to_string(),
            text_color: "#F8FAFC".to_string(),
            name_color: "#38BDF8".to_string(),
            translated_color: "#BAE6FD".to_string(),
            show_timestamps: true,
            show_avatars: true,
            show_stt: true,
            show_badges: true,
            show_platform_tags: true,
            show_status_pills: true,
            show_emotes: true,
            use_user_name_colors: true,
            platform_name_colors: false,
            platform_row_colors: false,
            group_consecutive: false,
            sync_with_overlay: false,
        }
    }
}

impl LogStyleSettings {
    pub fn from_json_str(raw: &str) -> Self {
        let trimmed = raw.trim();
        if trimmed.is_empty() {
            return Self::default();
        }
        serde_json::from_str(trimmed).unwrap_or_default()
    }

    pub fn to_json_string(&self) -> String {
        serde_json::to_string(self).unwrap_or_default()
    }

    pub fn bg_color32(&self) -> Color32 {
        let base = parse_hex_color(&self.bg_color).unwrap_or(COLOR_OBSIDIAN_SLATE);
        let alpha = (self.opacity.clamp(0.1, 1.0) * 255.0).round() as u8;
        Color32::from_rgba_unmultiplied(base.r(), base.g(), base.b(), alpha)
    }

    pub fn text_color32(&self) -> Color32 {
        parse_hex_color(&self.text_color).unwrap_or(COLOR_CHROME_WHITE)
    }

    pub fn name_color32(&self) -> Color32 {
        parse_hex_color(&self.name_color).unwrap_or(COLOR_SKY_BLUE)
    }

    pub fn translated_color32(&self) -> Color32 {
        parse_hex_color(&self.translated_color).unwrap_or(Color32::from_rgb(0xBA, 0xE6, 0xFD))
    }

    pub fn clamped(&self) -> Self {
        let mut s = self.clone();
        s.font_size = s.font_size.clamp(9.0, 32.0);
        s.opacity = s.opacity.clamp(0.1, 1.0);
        s
    }
}

/// Interactive Obsidian Slate editor for [`LogStyleSettings`].
#[derive(Debug, Clone, Default)]
pub struct LogStyleEditor {
    pub settings: LogStyleSettings,
    pub dirty: bool,
    pub last_saved_message: String,
}

impl LogStyleEditor {
    pub fn new(settings: LogStyleSettings) -> Self {
        Self {
            settings: settings.clamped(),
            dirty: false,
            last_saved_message: String::new(),
        }
    }

    pub fn reset_to_defaults(&mut self) {
        self.settings = LogStyleSettings::default();
        self.dirty = true;
        self.last_saved_message = "Reset log appearance to Obsidian Slate defaults.".to_string();
    }

    /// Renders the appearance editor and returns `true` when any setting changed this frame.
    pub fn ui(&mut self, ui: &mut Ui) -> bool {
        let mut changed = false;

        section_card(
            ui,
            "Log Appearance & Colors",
            "Customize typography, background opacity, hex colors, and visible row elements.",
            |ui| {
                ui.horizontal(|ui| {
                    if toggle_switch(ui, &mut self.settings.sync_with_overlay).changed() {
                        changed = true;
                    }
                    ui.label(
                        RichText::new("Mirror Live Chat Overlay style automatically")
                            .color(COLOR_SLATE_MUTED),
                    );
                });

                ui.add_space(6.0);
                subsection_header(ui, "Typography & Surface");
                subgroup_box(ui, |ui| {
                    form_row(ui, 140.0, "Font Size (px):", |ui| {
                        if ui
                            .add(
                                Slider::new(&mut self.settings.font_size, 9.0..=32.0).suffix(" px"),
                            )
                            .changed()
                        {
                            changed = true;
                        }
                    });
                    form_row(ui, 140.0, "Window Opacity:", |ui| {
                        let mut pct = (self.settings.opacity * 100.0).round();
                        if ui
                            .add(Slider::new(&mut pct, 10.0..=100.0).suffix("%"))
                            .changed()
                        {
                            self.settings.opacity = (pct / 100.0).clamp(0.1, 1.0);
                            changed = true;
                        }
                    });
                });

                ui.add_space(6.0);
                subsection_header(ui, "Colors (Hex)");
                subgroup_box(ui, |ui| {
                    if color_picker_row(ui, "Background:", &mut self.settings.bg_color, BG_PRESETS)
                    {
                        changed = true;
                    }
                    if color_picker_row(
                        ui,
                        "Message Text:",
                        &mut self.settings.text_color,
                        TEXT_PRESETS,
                    ) {
                        changed = true;
                    }
                    if color_picker_row(
                        ui,
                        "Default Name:",
                        &mut self.settings.name_color,
                        NAME_PRESETS,
                    ) {
                        changed = true;
                    }
                    if color_picker_row(
                        ui,
                        "Translation:",
                        &mut self.settings.translated_color,
                        TEXT_PRESETS,
                    ) {
                        changed = true;
                    }
                });

                ui.add_space(6.0);
                subsection_header(ui, "Visible Elements");
                subgroup_box(ui, |ui| {
                    egui::Grid::new("log_style_toggles")
                        .num_columns(2)
                        .spacing([24.0, 6.0])
                        .show(ui, |ui| {
                            if ui
                                .checkbox(&mut self.settings.show_timestamps, "Show Timestamps")
                                .changed()
                            {
                                changed = true;
                            }
                            if ui
                                .checkbox(&mut self.settings.show_avatars, "Show Avatars")
                                .changed()
                            {
                                changed = true;
                            }
                            ui.end_row();

                            if ui
                                .checkbox(&mut self.settings.show_stt, "Show STT Transcripts")
                                .changed()
                            {
                                changed = true;
                            }
                            if ui
                                .checkbox(&mut self.settings.show_badges, "Show Role Badges")
                                .changed()
                            {
                                changed = true;
                            }
                            ui.end_row();

                            if ui
                                .checkbox(
                                    &mut self.settings.show_platform_tags,
                                    "Show Platform Tags",
                                )
                                .changed()
                            {
                                changed = true;
                            }
                            if ui
                                .checkbox(
                                    &mut self.settings.show_status_pills,
                                    "Show Outcome Pills",
                                )
                                .changed()
                            {
                                changed = true;
                            }
                            ui.end_row();

                            if ui
                                .checkbox(&mut self.settings.show_emotes, "Show Emote Tags")
                                .changed()
                            {
                                changed = true;
                            }
                            if ui
                                .checkbox(
                                    &mut self.settings.use_user_name_colors,
                                    "Use Chatter Name Colors",
                                )
                                .changed()
                            {
                                changed = true;
                            }
                            ui.end_row();

                            if ui
                                .checkbox(
                                    &mut self.settings.platform_name_colors,
                                    "Color Names by Platform",
                                )
                                .changed()
                            {
                                changed = true;
                            }
                            if ui
                                .checkbox(
                                    &mut self.settings.platform_row_colors,
                                    "Tint Rows by Platform",
                                )
                                .changed()
                            {
                                changed = true;
                            }
                            ui.end_row();
                        });
                });

                ui.add_space(8.0);
                // Live mini-preview
                subsection_header(ui, "Preview");
                egui::Frame::NONE
                    .fill(self.settings.bg_color32())
                    .corner_radius(egui::CornerRadius::same(6))
                    .stroke(egui::Stroke::new(1.0, tc_ui_kit::COLOR_CARD_BORDER))
                    .inner_margin(egui::Margin::symmetric(10, 7))
                    .show(ui, |ui| {
                        ui.horizontal_wrapped(|ui| {
                            if self.settings.show_timestamps {
                                ui.label(
                                    RichText::new("14:32:08")
                                        .monospace()
                                        .size((self.settings.font_size - 2.0).max(9.0))
                                        .color(COLOR_DISABLED_SLATE),
                                );
                            }
                            if self.settings.show_platform_tags {
                                tc_ui_kit::badge_pill_small(ui, "TW", tc_ui_kit::BadgeTone::Purple);
                            }
                            if self.settings.show_badges {
                                ui.label(RichText::new("MOD").size(10.0).color(COLOR_SKY_BLUE));
                            }
                            ui.label(
                                RichText::new("StreamLead")
                                    .strong()
                                    .size(self.settings.font_size)
                                    .color(self.settings.name_color32()),
                            );
                            ui.label(
                                RichText::new("Hello chat! Welcome to the stream.")
                                    .size(self.settings.font_size)
                                    .color(self.settings.text_color32()),
                            );
                            if self.settings.show_status_pills {
                                tc_ui_kit::badge_pill_small(
                                    ui,
                                    "spoken",
                                    tc_ui_kit::BadgeTone::Emerald,
                                );
                            }
                        });
                    });

                ui.add_space(8.0);
                ui.horizontal(|ui| {
                    if ui.button("Reset to Defaults").clicked() {
                        self.reset_to_defaults();
                        changed = true;
                    }
                    if !self.last_saved_message.is_empty() {
                        ui.label(
                            RichText::new(&self.last_saved_message)
                                .size(11.5)
                                .color(COLOR_DISABLED_SLATE),
                        );
                    }
                });
            },
        );

        if changed {
            self.dirty = true;
        }
        changed
    }
}
