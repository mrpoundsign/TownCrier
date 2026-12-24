//! Desktop log & detached live log window appearance editor synced to `tc_ws::ChatTTSOverlayStyle`.
//!
//! Ported from Go `internal/ui/log_style_editor.go`.

use egui::{Color32, CornerRadius, Frame, Margin, RichText, Stroke, Ui};
use tc_config::Config;
use tc_ui_kit::{
    color_picker_row, form_row, parse_hex_color, section_card, subgroup_box, subsection_header,
    svg_icon, toggle_switch, BadgeTone, SvgIcon, COLOR_CARD_BORDER, COLOR_CHROME_WHITE,
    COLOR_DISABLED_SLATE, COLOR_OBSIDIAN_SLATE, COLOR_SKY_BLUE, COLOR_SLATE_MUTED,
};
pub use tc_ws::{parse_chat_tts_overlay_style, ChatTTSOverlayStyle, PlatformEventColors};

const BG_PRESETS: &[&str] = &["#0f172a", "#151f32", "#0b1120", "#111827", "#000000"];
const TEXT_PRESETS: &[&str] = &["#f8fafc", "#e2eaf4", "#cbd5e1", "#fef3c7", "#bae6fd"];
const NAME_PRESETS: &[&str] = &["#38bdf8", "#a78bfa", "#34d399", "#fbbf24", "#fb7185"];
const PLAT_BG_PRESETS: &[&str] = &["#1c1433", "#2a1219", "#102418", "#11222d", "#0f172a"];
const EVENT_POS_PRESETS: &[&str] = &["#34d399", "#10b981", "#14532d", "#0c4a6e", "#4c1d95"];
const EVENT_ACT_PRESETS: &[&str] = &["#f59e0b", "#d97706", "#78350f", "#0369a1", "#6d28d9"];
const EVENT_MOD_PRESETS: &[&str] = &["#ef4444", "#dc2626", "#7f1d1d", "#9a3412", "#475569"];

const BADGE_MODE_OPTIONS: &[(&str, &str)] = &[
    ("tag", "Text Tag (TWITCH, YOUTUBE...)"),
    ("icon", "Platform Icon"),
    ("both", "Icon + Text Tag"),
    ("off", "Hidden"),
];

const EVENT_PLATFORMS: &[(&str, &str)] = &[
    ("twitch", "Twitch"),
    ("youtube", "YouTube"),
    ("kick", "Kick"),
    ("tiktok", "TikTok"),
];

/// Resolves the active desktop log style matching Go `LogsView.effectiveLogStyle()`:
/// when `cfg.logging.effective_use_chat_overlay_style()` is `true` (default), mirrors
/// `cfg.websocket.overlay_style_json` (with `chat_override` applied); otherwise parses
/// `cfg.logging.log_style_json` as `ChatTTSOverlayStyle`.
pub fn resolve_effective_log_style(cfg: &Config) -> ChatTTSOverlayStyle {
    if cfg.logging.effective_use_chat_overlay_style() {
        parse_chat_tts_overlay_style(&cfg.websocket.overlay_style_json).effective_chat_style()
    } else {
        parse_chat_tts_overlay_style(&cfg.logging.log_style_json)
    }
}

/// Parses `style.bg_color` into an opaque `Color32` (falling back to Obsidian Slate).
pub fn style_bg_color32(style: &ChatTTSOverlayStyle) -> Color32 {
    parse_hex_color(&style.bg_color).unwrap_or(COLOR_OBSIDIAN_SLATE)
}

/// Parses `style.text_color` into a `Color32` (falling back to Chrome White).
pub fn style_text_color32(style: &ChatTTSOverlayStyle) -> Color32 {
    parse_hex_color(&style.text_color).unwrap_or(COLOR_CHROME_WHITE)
}

/// Parses `style.name_color` into a `Color32` (falling back to Sky Blue).
pub fn style_name_color32(style: &ChatTTSOverlayStyle) -> Color32 {
    parse_hex_color(&style.name_color).unwrap_or(COLOR_SKY_BLUE)
}

/// Parses `style.trans_color` into a `Color32` (falling back to `#BAE6FD`).
pub fn style_trans_color32(style: &ChatTTSOverlayStyle) -> Color32 {
    parse_hex_color(&style.trans_color).unwrap_or(Color32::from_rgb(0xBA, 0xE6, 0xFD))
}

/// Computes the base logical font size in pixels from `style.font_scale` (default `100.0` -> `13.0px`).
pub fn style_base_font_px(style: &ChatTTSOverlayStyle) -> f32 {
    let pct = if style.font_scale <= 0.0 {
        100.0
    } else {
        style.font_scale as f32
    };
    (13.0 * (pct / 100.0)).clamp(9.0, 28.0)
}

fn badge_mode_label(mode: &str) -> &'static str {
    let norm = mode.trim().to_ascii_lowercase();
    BADGE_MODE_OPTIONS
        .iter()
        .find(|(id, _)| *id == norm)
        .map(|(_, lbl)| *lbl)
        .unwrap_or("Text Tag (TWITCH, YOUTUBE...)")
}

/// Interactive Obsidian Slate editor for desktop `ChatTTSOverlayStyle` + overlay sync mode.
#[derive(Debug, Clone)]
pub struct LogStyleEditor {
    pub synced_with_overlay: bool,
    pub style: ChatTTSOverlayStyle,
    pub animate_emotes: bool,
    pub group_consecutive: bool,
    pub dirty: bool,
    pub last_saved_message: String,
    plat_bg_expanded: bool,
    event_colors_expanded: bool,
}

impl Default for LogStyleEditor {
    fn default() -> Self {
        Self::new(ChatTTSOverlayStyle::default())
    }
}

impl LogStyleEditor {
    pub fn new(style: ChatTTSOverlayStyle) -> Self {
        Self {
            synced_with_overlay: true,
            style,
            animate_emotes: true,
            group_consecutive: false,
            dirty: false,
            last_saved_message: String::new(),
            plat_bg_expanded: false,
            event_colors_expanded: false,
        }
    }

    pub fn reset_to_defaults(&mut self) {
        self.synced_with_overlay = false;
        self.style = ChatTTSOverlayStyle::default();
        self.dirty = true;
        self.last_saved_message =
            "Reset desktop log appearance to Obsidian Slate defaults.".to_string();
    }

    /// Synchronizes editor state from `cfg`.
    pub fn sync_from_config(&mut self, cfg: &Config) {
        self.synced_with_overlay = cfg.logging.effective_use_chat_overlay_style();
        self.style = resolve_effective_log_style(cfg);
        self.animate_emotes = cfg.logging.animate_emotes;
        self.group_consecutive = cfg.logging.group_consecutive_messages;
    }

    /// Renders the appearance editor and returns `true` when any setting changed this frame.
    pub fn ui(&mut self, ui: &mut Ui) -> bool {
        self.ui_with_overlay_seed(ui, None)
    }

    /// Renders the editor; when un-checking sync with no saved `log_style_json`, seeds from
    /// `overlay_seed` so the user edits their current overlay look instead of starting blank.
    pub fn ui_with_overlay_seed(
        &mut self,
        ui: &mut Ui,
        overlay_seed: Option<&ChatTTSOverlayStyle>,
    ) -> bool {
        let mut changed = false;

        section_card(
            ui,
            "Log Appearance & Colors",
            "Colorize desktop Event Logs, Dashboard Activity Feed, and Live Log pop-outs (synced to Live Chat Overlay by default)",
            |ui| {
                ui.horizontal(|ui| {
                    let prev_sync = self.synced_with_overlay;
                    if toggle_switch(ui, &mut self.synced_with_overlay).changed() {
                        changed = true;
                        if prev_sync && !self.synced_with_overlay {
                            if let Some(seed) = overlay_seed {
                                self.style = seed.clone();
                            }
                            self.last_saved_message =
                                "Customized desktop log appearance independently.".to_string();
                        } else if self.synced_with_overlay {
                            if let Some(seed) = overlay_seed {
                                self.style = seed.clone();
                            }
                            self.last_saved_message =
                                "Desktop logs synced to Live Chat Overlay style.".to_string();
                        }
                    }
                    ui.label(
                        RichText::new(
                            "Use Live Chat Overlay Style (Sync Colors, Badges & Avatars)",
                        )
                        .color(COLOR_CHROME_WHITE),
                    );
                });

                ui.add_space(4.0);
                ui.horizontal_wrapped(|ui| {
                    if ui
                        .checkbox(&mut self.animate_emotes, "Animate Emotes (GIF)")
                        .changed()
                    {
                        changed = true;
                    }
                    ui.add_space(12.0);
                    if ui
                        .checkbox(
                            &mut self.group_consecutive,
                            "Group Consecutive Messages from Same Chatter",
                        )
                        .changed()
                    {
                        changed = true;
                    }
                });

                if self.synced_with_overlay {
                    ui.add_space(6.0);
                    subgroup_box(ui, |ui| {
                        ui.label(
                            RichText::new(
                                "Desktop Event Logs, Dashboard Activity Feed, and Live Log windows automatically mirror your Live Chat Overlay colors, platform badges, and avatars.",
                            )
                            .size(12.0)
                            .color(COLOR_DISABLED_SLATE),
                        );
                    });
                } else {
                    ui.add_space(6.0);
                    subsection_header(ui, "Elements & Badges");
                    subgroup_box(ui, |ui| {
                        form_row(ui, 150.0, "Platform Badge:", |ui| {
                            let cur_mode = if self.style.platform_badge_mode.trim().is_empty() {
                                if self.style.show_platform_tag {
                                    "tag".to_string()
                                } else {
                                    "off".to_string()
                                }
                            } else {
                                self.style.platform_badge_mode.clone()
                            };
                            egui::ComboBox::from_id_salt("log_style_badge_mode")
                                .selected_text(badge_mode_label(&cur_mode))
                                .width(230.0)
                                .show_ui(ui, |ui| {
                                    for &(mode_id, lbl) in BADGE_MODE_OPTIONS {
                                        if ui
                                            .selectable_label(cur_mode == mode_id, lbl)
                                            .clicked()
                                        {
                                            self.style.platform_badge_mode = mode_id.to_string();
                                            self.style.show_platform_tag = mode_id != "off";
                                            changed = true;
                                        }
                                    }
                                });
                        });

                        egui::Grid::new("log_style_toggles")
                            .num_columns(2)
                            .spacing([24.0, 6.0])
                            .show(ui, |ui| {
                                if ui
                                    .checkbox(
                                        &mut self.style.show_user_avatars,
                                        "Show User Avatars (Profile Icons)",
                                    )
                                    .changed()
                                {
                                    changed = true;
                                }
                                if ui
                                    .checkbox(
                                        &mut self.style.use_user_name_colors,
                                        "Use Chatter's Platform Name Color",
                                    )
                                    .changed()
                                {
                                    changed = true;
                                }
                                ui.end_row();

                                if ui
                                    .checkbox(
                                        &mut self.style.platform_name_colors,
                                        "Color Usernames by Platform",
                                    )
                                    .changed()
                                {
                                    changed = true;
                                }
                                if ui
                                    .checkbox(
                                        &mut self.style.show_status_icon,
                                        "Show TTS Status Icons",
                                    )
                                    .changed()
                                {
                                    changed = true;
                                }
                                ui.end_row();

                                if ui
                                    .checkbox(
                                        &mut self.style.platform_row_colors,
                                        "Color Message Background by Platform",
                                    )
                                    .changed()
                                {
                                    changed = true;
                                }
                                if ui
                                    .checkbox(
                                        &mut self.style.event_type_colors,
                                        "Colorize by Event Type",
                                    )
                                    .changed()
                                {
                                    changed = true;
                                }
                                ui.end_row();
                            });
                    });

                    ui.add_space(6.0);
                    subsection_header(ui, "Base Colors");
                    subgroup_box(ui, |ui| {
                        if color_picker_row(
                            ui,
                            "Row Background:",
                            &mut self.style.bg_color,
                            BG_PRESETS,
                        ) {
                            changed = true;
                        }
                        if color_picker_row(
                            ui,
                            "Default Username:",
                            &mut self.style.name_color,
                            NAME_PRESETS,
                        ) {
                            changed = true;
                        }
                        if color_picker_row(
                            ui,
                            "Message Text:",
                            &mut self.style.text_color,
                            TEXT_PRESETS,
                        ) {
                            changed = true;
                        }
                        if color_picker_row(
                            ui,
                            "Translated Text:",
                            &mut self.style.trans_color,
                            TEXT_PRESETS,
                        ) {
                            changed = true;
                        }
                    });

                    ui.add_space(6.0);
                    let plat_header = if self.plat_bg_expanded {
                        "▾ Platform Row Backgrounds"
                    } else {
                        "▸ Platform Row Backgrounds"
                    };
                    if ui
                        .selectable_label(false, RichText::new(plat_header).strong().color(COLOR_SLATE_MUTED))
                        .clicked()
                    {
                        self.plat_bg_expanded = !self.plat_bg_expanded;
                    }
                    if self.plat_bg_expanded {
                        subgroup_box(ui, |ui| {
                            if color_picker_row(
                                ui,
                                "Twitch Background:",
                                &mut self.style.platform_bg_twitch,
                                PLAT_BG_PRESETS,
                            ) {
                                changed = true;
                            }
                            if color_picker_row(
                                ui,
                                "YouTube Background:",
                                &mut self.style.platform_bg_youtube,
                                PLAT_BG_PRESETS,
                            ) {
                                changed = true;
                            }
                            if color_picker_row(
                                ui,
                                "Kick Background:",
                                &mut self.style.platform_bg_kick,
                                PLAT_BG_PRESETS,
                            ) {
                                changed = true;
                            }
                            if color_picker_row(
                                ui,
                                "TikTok Background:",
                                &mut self.style.platform_bg_tiktok,
                                PLAT_BG_PRESETS,
                            ) {
                                changed = true;
                            }
                        });
                    }

                    ui.add_space(4.0);
                    let ev_header = if self.event_colors_expanded {
                        "▾ Event Type Colors"
                    } else {
                        "▸ Event Type Colors"
                    };
                    if ui
                        .selectable_label(false, RichText::new(ev_header).strong().color(COLOR_SLATE_MUTED))
                        .clicked()
                    {
                        self.event_colors_expanded = !self.event_colors_expanded;
                    }
                    if self.event_colors_expanded {
                        subgroup_box(ui, |ui| {
                            if color_picker_row(
                                ui,
                                "Positive (Follow/Sub/Cheer/Raid):",
                                &mut self.style.event_color_positive,
                                EVENT_POS_PRESETS,
                            ) {
                                changed = true;
                            }
                            if color_picker_row(
                                ui,
                                "Actionable (Redeem/Held):",
                                &mut self.style.event_color_actionable,
                                EVENT_ACT_PRESETS,
                            ) {
                                changed = true;
                            }
                            if color_picker_row(
                                ui,
                                "Moderation:",
                                &mut self.style.event_color_mod,
                                EVENT_MOD_PRESETS,
                            ) {
                                changed = true;
                            }
                            ui.add_space(4.0);
                            if ui
                                .checkbox(
                                    &mut self.style.event_colors_by_platform,
                                    "Customize Event Colors per Platform",
                                )
                                .changed()
                            {
                                changed = true;
                            }
                            if self.style.event_colors_by_platform {
                                for &(plat_key, plat_label) in EVENT_PLATFORMS {
                                    ui.add_space(4.0);
                                    ui.horizontal(|ui| {
                                        svg_icon(
                                            ui,
                                            tc_ui_kit::platform_svg_icon(plat_key),
                                            egui::Vec2::splat(16.0),
                                        );
                                        ui.label(RichText::new(plat_label).strong());
                                    });
                                    let fallback = self.style.effective_platform_event_colors(plat_key);
                                    let entry = self
                                        .style
                                        .platform_event_colors
                                        .entry(plat_key.to_string())
                                        .or_insert(fallback);
                                    if color_picker_row(
                                        ui,
                                        "  Positive:",
                                        &mut entry.positive,
                                        EVENT_POS_PRESETS,
                                    ) {
                                        changed = true;
                                    }
                                    if color_picker_row(
                                        ui,
                                        "  Actionable:",
                                        &mut entry.actionable,
                                        EVENT_ACT_PRESETS,
                                    ) {
                                        changed = true;
                                    }
                                    if color_picker_row(
                                        ui,
                                        "  Moderation:",
                                        &mut entry.mod_color,
                                        EVENT_MOD_PRESETS,
                                    ) {
                                        changed = true;
                                    }
                                }
                            }
                        });
                    }
                }

                ui.add_space(8.0);
                subsection_header(ui, "Preview");
                let bg = style_bg_color32(&self.style);
                let txt = style_text_color32(&self.style);
                let name = style_name_color32(&self.style);
                let trans = style_trans_color32(&self.style);
                let font_px = style_base_font_px(&self.style);
                let badge_mode = self.style.platform_badge_mode.trim().to_ascii_lowercase();
                Frame::NONE
                    .fill(bg)
                    .corner_radius(CornerRadius::same(6))
                    .stroke(Stroke::new(1.0, COLOR_CARD_BORDER))
                    .inner_margin(Margin::symmetric(10, 7))
                    .show(ui, |ui| {
                        ui.horizontal_wrapped(|ui| {
                            ui.label(
                                RichText::new("14:32:08")
                                    .monospace()
                                    .size((font_px - 2.0).max(9.0))
                                    .color(COLOR_DISABLED_SLATE),
                            );
                            if badge_mode == "icon" || badge_mode == "both" {
                                svg_icon(ui, SvgIcon::PlatformTwitch, egui::Vec2::splat(16.0));
                            }
                            if badge_mode == "tag" || badge_mode == "both" || badge_mode.is_empty() {
                                tc_ui_kit::badge_pill_small(ui, "TW", BadgeTone::Purple);
                            }
                            svg_icon(ui, SvgIcon::RoleModerator, egui::Vec2::splat(14.0));
                            ui.label(
                                RichText::new("StreamLead:")
                                    .strong()
                                    .size(font_px)
                                    .color(name),
                            );
                            ui.label(
                                RichText::new("Hello chat! Welcome to the stream.")
                                    .size(font_px)
                                    .color(txt),
                            );
                            ui.label(
                                RichText::new("→ ¡Hola chat!")
                                    .size((font_px - 1.5).max(9.0))
                                    .italics()
                                    .color(trans),
                            );
                            if self.style.show_status_icon {
                                svg_icon(ui, SvgIcon::FilterPassed, egui::Vec2::splat(14.0));
                                svg_icon(ui, SvgIcon::SpokenYes, egui::Vec2::splat(14.0));
                            }
                        });
                    });

                ui.add_space(8.0);
                ui.horizontal(|ui| {
                    if ui.button("Reset Log Colors to Default").clicked() {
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
