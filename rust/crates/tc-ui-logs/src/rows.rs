//! Rich virtualized log row rendering matching TownCrier's Obsidian Slate styling.

use egui::{
    Align, Color32, CornerRadius, Frame, Layout, Margin, Response, RichText, Sense, Stroke, Ui,
    Vec2,
};
use tc_eventlog::{Entry, EventOutcome};
use tc_ui_kit::{
    badge_pill_small, parse_hex_color, platform_color, BadgeTone, COLOR_CARD_BORDER,
    COLOR_DISABLED_SLATE, COLOR_HOVER_SURFACE, COLOR_RAIL_ACTIVE_BG, COLOR_ROW_SURFACE,
    COLOR_SKY_BLUE, COLOR_SKY_SOFT, COLOR_WARNING_AMBER,
};

use crate::filter::LogDensity;
use crate::style::LogStyleSettings;

/// Compact outcome pill classification for log rows.
pub fn outcome_pill_meta(entry: &Entry) -> (&'static str, BadgeTone) {
    match &entry.outcome {
        EventOutcome::Spoken => ("spoken", BadgeTone::Emerald),
        EventOutcome::Queued => ("queued", BadgeTone::Sky),
        EventOutcome::Skipped
        | EventOutcome::DroppedStale
        | EventOutcome::DroppedPanic
        | EventOutcome::TtsDisabled => ("skipped", BadgeTone::Slate),
        EventOutcome::DroppedBot
        | EventOutcome::DroppedBotCommand
        | EventOutcome::DroppedReadRules
        | EventOutcome::DroppedDisabled
        | EventOutcome::DroppedThreshold
        | EventOutcome::DroppedSanitized
        | EventOutcome::DroppedModeration => ("blocked", BadgeTone::Rose),
        EventOutcome::HeldForReview => ("held", BadgeTone::Amber),
        EventOutcome::ErrorTts => ("error", BadgeTone::Rose),
        EventOutcome::ModerationEvent => ("mod", BadgeTone::Amber),
        EventOutcome::Stt => ("stt", BadgeTone::Sky),
        EventOutcome::Other(s) if s.is_empty() => {
            if entry.spoken {
                ("spoken", BadgeTone::Emerald)
            } else {
                ("logged", BadgeTone::Slate)
            }
        }
        EventOutcome::Other(_) => ("event", BadgeTone::Slate),
    }
}

/// Returns short platform tag label and tone.
pub fn platform_badge_meta(entry: &Entry) -> (&'static str, BadgeTone) {
    if entry.kind.eq_ignore_ascii_case("stt") || entry.outcome == EventOutcome::Stt {
        return ("STT", BadgeTone::Sky);
    }
    match entry.platform.trim().to_ascii_lowercase().as_str() {
        "twitch" => ("TW", BadgeTone::Purple),
        "youtube" | "yt" => ("YT", BadgeTone::Rose),
        "kick" => ("KK", BadgeTone::Emerald),
        "tiktok" => ("TT", BadgeTone::Rose),
        _ => ("EV", BadgeTone::Slate),
    }
}

/// Returns role badge icon/label and color for a viewer role string.
pub fn role_badge_meta(role: &str) -> Option<(&'static str, Color32)> {
    match role.trim().to_ascii_lowercase().as_str() {
        "broadcaster" | "owner" => Some(("HOST", Color32::from_rgb(0xFB, 0x71, 0x85))),
        "moderator" | "mod" => Some(("MOD", Color32::from_rgb(0x34, 0xD3, 0x99))),
        "vip" => Some(("VIP", Color32::from_rgb(0xF4, 0x72, 0xB6))),
        "subscriber" | "sub" | "member" => Some(("SUB", COLOR_SKY_SOFT)),
        "bot" => Some(("BOT", COLOR_DISABLED_SLATE)),
        _ => None,
    }
}

/// Resolves display color for a chatter's name according to style settings.
pub fn resolve_name_color(entry: &Entry, style: &LogStyleSettings) -> Color32 {
    if style.use_user_name_colors && !entry.user_color.trim().is_empty() {
        if let Some(c) = parse_hex_color(&entry.user_color) {
            return c;
        }
    }
    if style.platform_name_colors {
        return platform_color(&entry.platform);
    }
    style.name_color32()
}

/// Computes background color for a row given zebra index, selection, and platform tinting.
pub fn resolve_row_bg(
    entry: &Entry,
    row_idx: usize,
    selected: bool,
    style: &LogStyleSettings,
) -> Color32 {
    if selected {
        return COLOR_RAIL_ACTIVE_BG;
    }
    if entry.outcome == EventOutcome::HeldForReview {
        return Color32::from_rgb(0x2D, 0x1A, 0x08);
    }
    if style.platform_row_colors {
        return match entry.platform.trim().to_ascii_lowercase().as_str() {
            "twitch" => Color32::from_rgb(0x1C, 0x14, 0x33),
            "youtube" | "yt" => Color32::from_rgb(0x2A, 0x12, 0x19),
            "kick" => Color32::from_rgb(0x10, 0x24, 0x18),
            "tiktok" => Color32::from_rgb(0x11, 0x22, 0x2D),
            _ => style.bg_color32(),
        };
    }
    if row_idx % 2 == 1 {
        Color32::from_rgb(0x14, 0x1E, 0x30)
    } else {
        COLOR_ROW_SURFACE
    }
}

/// Renders one fixed-height log row inside a virtualized `ScrollArea::show_rows` pass.
#[allow(clippy::too_many_arguments)]
pub fn render_log_row(
    ui: &mut Ui,
    entry: &Entry,
    row_idx: usize,
    row_height: f32,
    density: LogDensity,
    font_scale: f32,
    selected: bool,
    grouped: bool,
    style: &LogStyleSettings,
) -> Response {
    let is_stt = entry.kind.eq_ignore_ascii_case("stt") || entry.outcome == EventOutcome::Stt;
    let width = ui.available_width().max(240.0);
    let (rect, resp) = ui.allocate_exact_size(Vec2::new(width, row_height), Sense::click());

    if !ui.is_rect_visible(rect) {
        return resp;
    }

    let bg = if resp.hovered() && !selected {
        COLOR_HOVER_SURFACE
    } else {
        resolve_row_bg(entry, row_idx, selected, style)
    };
    let border = if selected {
        Stroke::new(1.0, COLOR_SKY_BLUE)
    } else if entry.outcome == EventOutcome::HeldForReview {
        Stroke::new(1.0, COLOR_WARNING_AMBER)
    } else {
        Stroke::new(0.5, COLOR_CARD_BORDER)
    };

    let painter = ui.painter();
    painter.rect(
        rect,
        CornerRadius::same(4),
        bg,
        border,
        egui::StrokeKind::Inside,
    );

    let font_px = (style.font_size * font_scale).clamp(9.0, 28.0);
    let meta_px = (font_px - 2.0).max(9.0);
    let display_name = if !entry.display_name.is_empty() {
        entry.display_name.as_str()
    } else if !entry.user_name.is_empty() {
        entry.user_name.as_str()
    } else if is_stt {
        "Mic (STT)"
    } else {
        "system"
    };

    let body_text = if !entry.raw_text.is_empty() {
        entry.raw_text.as_str()
    } else if !entry.spoken_text.is_empty() {
        entry.spoken_text.as_str()
    } else if !entry.item_name.is_empty() {
        entry.item_name.as_str()
    } else {
        entry.reward_title.as_str()
    };

    let inner_rect = rect.shrink2(Vec2::new(8.0, 2.0));
    let mut child_ui = ui.new_child(
        egui::UiBuilder::new()
            .max_rect(inner_rect)
            .layout(Layout::left_to_right(Align::Center)),
    );
    child_ui.set_clip_rect(ui.clip_rect().intersect(inner_rect));

    if density == LogDensity::Expanded {
        child_ui.vertical(|ui| {
            ui.horizontal(|ui| {
                render_header_strip(
                    ui,
                    entry,
                    display_name,
                    meta_px,
                    font_px,
                    grouped,
                    is_stt,
                    style,
                );
            });
            ui.horizontal(|ui| {
                if grouped {
                    ui.add_space(18.0);
                }
                ui.label(
                    RichText::new(body_text)
                        .size(font_px)
                        .color(style.text_color32()),
                );
                if style.show_emotes && !entry.emotes.is_empty() {
                    let count = entry.emotes.len();
                    badge_pill_small(
                        ui,
                        &format!("[{count} emote{}]", if count == 1 { "" } else { "s" }),
                        BadgeTone::Slate,
                    );
                }
                if !entry.translated_text.is_empty() {
                    badge_pill_small(
                        ui,
                        &format!(
                            "TR{}: {}",
                            if entry.source_lang.is_empty() {
                                String::new()
                            } else {
                                format!(" ({})", entry.source_lang)
                            },
                            entry.translated_text
                        ),
                        BadgeTone::Sky,
                    );
                }
            });
        });
    } else {
        render_header_strip(
            &mut child_ui,
            entry,
            display_name,
            meta_px,
            font_px,
            grouped,
            is_stt,
            style,
        );
        child_ui.add_space(4.0);

        let text_rt = RichText::new(body_text)
            .size(font_px)
            .color(style.text_color32());
        let text_rt = if entry.is_action {
            text_rt.italics()
        } else {
            text_rt
        };
        child_ui.add(egui::Label::new(text_rt).truncate());

        if !entry.translated_text.is_empty() {
            child_ui.add_space(4.0);
            child_ui.label(
                RichText::new(format!("→ {}", entry.translated_text))
                    .size(meta_px)
                    .italics()
                    .color(style.translated_color32()),
            );
        }

        if style.show_emotes && !entry.emotes.is_empty() {
            let names: Vec<&str> = entry
                .emotes
                .iter()
                .take(2)
                .map(|em| em.name.as_str())
                .filter(|n| !n.is_empty())
                .collect();
            if !names.is_empty() {
                badge_pill_small(&mut child_ui, &names.join(" "), BadgeTone::Slate);
            }
        }
    }

    resp
}

#[allow(clippy::too_many_arguments)]
fn render_header_strip(
    ui: &mut Ui,
    entry: &Entry,
    display_name: &str,
    meta_px: f32,
    font_px: f32,
    grouped: bool,
    is_stt: bool,
    style: &LogStyleSettings,
) {
    if style.show_timestamps {
        let ts = entry
            .created_at
            .map(|dt| dt.format("%H:%M:%S").to_string())
            .unwrap_or_else(|| "--:--:--".to_string());
        ui.label(
            RichText::new(ts)
                .monospace()
                .size(meta_px)
                .color(COLOR_DISABLED_SLATE),
        );
    }

    if style.show_platform_tags {
        let (ptag, ptone) = platform_badge_meta(entry);
        badge_pill_small(ui, ptag, ptone);
    }

    if style.show_stt && is_stt {
        badge_pill_small(ui, "MIC", BadgeTone::Sky);
    }

    if !grouped {
        if style.show_avatars {
            let initial = display_name
                .chars()
                .next()
                .map(|c| c.to_ascii_uppercase())
                .unwrap_or('?');
            let accent = resolve_name_color(entry, style);
            Frame::NONE
                .fill(Color32::from_rgba_unmultiplied(
                    accent.r(),
                    accent.g(),
                    accent.b(),
                    55,
                ))
                .stroke(Stroke::new(1.0, accent))
                .corner_radius(CornerRadius::same(10))
                .inner_margin(Margin::symmetric(5, 1))
                .show(ui, |ui| {
                    ui.label(
                        RichText::new(initial.to_string())
                            .strong()
                            .size(meta_px)
                            .color(accent),
                    );
                });
        }

        if style.show_badges {
            for role in entry.roles.iter().take(2) {
                if let Some((label, color)) = role_badge_meta(role) {
                    ui.label(
                        RichText::new(label)
                            .strong()
                            .size(meta_px - 1.0)
                            .color(color),
                    );
                }
            }
        }

        let name_color = resolve_name_color(entry, style);
        ui.label(
            RichText::new(format!("{display_name}:"))
                .strong()
                .size(font_px)
                .color(name_color),
        );
    } else {
        ui.label(RichText::new("↳").size(meta_px).color(COLOR_DISABLED_SLATE));
    }

    if style.show_status_pills {
        let (pill_label, pill_tone) = outcome_pill_meta(entry);
        badge_pill_small(ui, pill_label, pill_tone);
    }
}
