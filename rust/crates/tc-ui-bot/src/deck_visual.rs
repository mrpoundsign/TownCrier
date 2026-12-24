//! Deck Button Visual editor and live Obsidian Slate tile preview.

use egui::{Align2, CornerRadius, FontId, RichText, Sense, Stroke, StrokeKind, Ui, Vec2};
use tc_bot::{normalize_deck_icon, DEFAULT_BOT_DECK_BG, DEFAULT_BOT_DECK_COLOR};
use tc_config::BotDeckVisualDef;
use tc_ui_kit::{
    color_picker_row, form_row, parse_hex_color, template_help_popup, COLOR_CHROME_WHITE,
    COLOR_DISABLED_SLATE, COLOR_SKY_BLUE,
};

use crate::labels::{BOT_TEMPLATE_VARS, DECK_COLOR_PRESETS, DECK_ICON_OPTIONS};

/// Renders a compact live preview tile matching PoundControl / Stream Deck rendering.
pub fn render_deck_tile_preview(ui: &mut Ui, vis: &BotDeckVisualDef, fallback_title: &str) {
    let size = Vec2::splat(72.0);
    let (rect, _resp) = ui.allocate_exact_size(size, Sense::hover());
    if !ui.is_rect_visible(rect) {
        return;
    }
    let bg = parse_hex_color(&vis.background_color)
        .or_else(|| parse_hex_color(DEFAULT_BOT_DECK_BG))
        .unwrap_or(egui::Color32::from_rgb(0x0F, 0x17, 0x2A));
    let accent = parse_hex_color(&vis.color)
        .or_else(|| parse_hex_color(DEFAULT_BOT_DECK_COLOR))
        .unwrap_or(COLOR_SKY_BLUE);
    let border_w = if vis.state == 1 { 2.5 } else { 1.5 };

    ui.painter().rect(
        rect,
        CornerRadius::same(10),
        bg,
        Stroke::new(border_w, accent),
        StrokeKind::Inside,
    );

    // Top accent strip
    let strip = egui::Rect::from_min_size(
        egui::pos2(rect.left() + 6.0, rect.top() + 5.0),
        Vec2::new(rect.width() - 12.0, 3.0),
    );
    ui.painter()
        .rect_filled(strip, CornerRadius::same(2), accent);

    // Icon badge text
    let icon_key = if vis.icon.trim().is_empty() {
        "towncrier"
    } else {
        normalize_deck_icon(&vis.icon)
    };
    let glyph = deck_icon_short_label(icon_key);
    ui.painter().text(
        egui::pos2(rect.center().x, rect.top() + 26.0),
        Align2::CENTER_CENTER,
        glyph,
        FontId::proportional(11.0),
        accent,
    );

    let title = if vis.title.trim().is_empty() {
        fallback_title
    } else {
        vis.title.trim()
    };
    let short_title = truncate_label(title, 10);
    ui.painter().text(
        egui::pos2(rect.center().x, rect.top() + 45.0),
        Align2::CENTER_CENTER,
        short_title,
        FontId::proportional(10.5),
        COLOR_CHROME_WHITE,
    );

    if !vis.subtitle.trim().is_empty() {
        let short_sub = truncate_label(vis.subtitle.trim(), 12);
        ui.painter().text(
            egui::pos2(rect.center().x, rect.top() + 59.0),
            Align2::CENTER_CENTER,
            short_sub,
            FontId::proportional(8.5),
            COLOR_DISABLED_SLATE,
        );
    }
}

fn deck_icon_short_label(icon: &str) -> &'static str {
    match icon {
        "bell" => "ALERT",
        "chat" => "CHAT",
        "mic" => "MIC",
        "mute" => "MUTE",
        "volume" => "TTS",
        "play" => "PLAY",
        "pause" => "PAUSE",
        "stop" => "STOP",
        "scene" => "SCENE",
        "camera" => "CAM",
        "record" => "REC",
        "stream" => "LIVE",
        "bolt" => "ZAP",
        "star" => "STAR",
        "heart" => "LIKE",
        "music" => "SFX",
        "timer" => "TIME",
        "gear" => "CFG",
        _ => "TC",
    }
}

fn truncate_label(s: &str, max_chars: usize) -> String {
    if s.chars().count() <= max_chars {
        return s.to_string();
    }
    let mut out: String = s.chars().take(max_chars.saturating_sub(1)).collect();
    out.push('…');
    out
}

/// Renders the full Deck Button Visual editor for an action or `deck_visual` sub-action.
/// Returns `true` if any field changed.
pub fn render_deck_visual_editor(
    ui: &mut Ui,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    vis: &mut BotDeckVisualDef,
    fallback_title: &str,
    allow_reset: bool,
) -> bool {
    let mut changed = false;
    let id = ui.make_persistent_id(id_salt);

    ui.horizontal_top(|ui| {
        render_deck_tile_preview(ui, vis, fallback_title);
        ui.add_space(10.0);
        ui.vertical(|ui| {
            if allow_reset {
                changed |= ui
                    .checkbox(&mut vis.reset, "Reset tile back to Action defaults")
                    .changed();
            }

            if !allow_reset || !vis.reset {
                form_row(ui, 110.0, "Tile Title", |ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut vis.title)
                                .hint_text("Blank = Action name")
                                .desired_width(220.0),
                        )
                        .changed();
                    template_help_popup(ui, id.with("title_help"), BOT_TEMPLATE_VARS);
                });
                form_row(ui, 110.0, "Subtitle", |ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut vis.subtitle)
                                .hint_text("e.g. LIVE / MUTED")
                                .desired_width(220.0),
                        )
                        .changed();
                });
                form_row(ui, 110.0, "Icon", |ui| {
                    let current = if vis.icon.trim().is_empty() {
                        "Default (TownCrier)"
                    } else {
                        DECK_ICON_OPTIONS
                            .iter()
                            .find(|o| o.key.eq_ignore_ascii_case(vis.icon.trim()))
                            .map(|o| o.label)
                            .unwrap_or(vis.icon.as_str())
                    };
                    egui::ComboBox::from_id_salt(id.with("icon"))
                        .selected_text(current)
                        .show_ui(ui, |ui| {
                            if ui
                                .selectable_label(vis.icon.is_empty(), "Default (TownCrier)")
                                .clicked()
                            {
                                vis.icon.clear();
                                changed = true;
                            }
                            for opt in DECK_ICON_OPTIONS {
                                if ui
                                    .selectable_label(
                                        vis.icon.eq_ignore_ascii_case(opt.key),
                                        opt.label,
                                    )
                                    .clicked()
                                {
                                    vis.icon = opt.key.to_string();
                                    changed = true;
                                }
                            }
                        });
                });
                form_row(ui, 110.0, "Accent Color", |ui| {
                    changed |= color_picker_row(ui, "", &mut vis.color, DECK_COLOR_PRESETS);
                });
                form_row(ui, 110.0, "Background", |ui| {
                    changed |= color_picker_row(
                        ui,
                        "",
                        &mut vis.background_color,
                        &["#0F172A", "#1E293B", "#0C2D48", "#3B0764"],
                    );
                });
                form_row(ui, 110.0, "Tile State", |ui| {
                    let lbl = if vis.state == 1 {
                        "Active / Alert (1)"
                    } else {
                        "Normal (0)"
                    };
                    egui::ComboBox::from_id_salt(id.with("state"))
                        .selected_text(lbl)
                        .show_ui(ui, |ui| {
                            if ui.selectable_label(vis.state != 1, "Normal (0)").clicked() {
                                vis.state = 0;
                                changed = true;
                            }
                            if ui
                                .selectable_label(vis.state == 1, "Active / Alert (1)")
                                .clicked()
                            {
                                vis.state = 1;
                                changed = true;
                            }
                        });
                });
            } else {
                ui.label(
                    RichText::new(
                        "Clears dynamic overrides and restores the action's default tile.",
                    )
                    .size(11.5)
                    .color(COLOR_DISABLED_SLATE),
                );
            }
        });
    });

    changed
}
