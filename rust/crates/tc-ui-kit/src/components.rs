//! Bespoke Obsidian Slate component library shared by every TownCrier Rust UI crate.
//!
//! Avoids raw default `egui` chrome: every card, row, pill, banner, meter, toggle, picker,
//! and template-help popover follows the exact TownCrier Obsidian Slate visual language.

use egui::{
    Align, Align2, Color32, CornerRadius, FontId, Frame, Id, Layout, Margin, Rect, Response,
    RichText, Sense, Stroke, StrokeKind, Ui, Vec2,
};

use crate::theme::{
    format_hex_color, model_family_color, parse_hex_color, platform_color, platform_display_name,
    status_dot_color, BadgeTone, COLOR_CARD_BORDER, COLOR_CARD_HEADER, COLOR_CARD_HEADER_SEP,
    COLOR_CARD_SURFACE, COLOR_CHROME_WHITE, COLOR_DANGER_RED, COLOR_DISABLED_SLATE,
    COLOR_INPUT_BORDER, COLOR_INPUT_WELL, COLOR_OBSIDIAN_SLATE, COLOR_PLACEHOLDER_GRAY,
    COLOR_RAIL_ACTIVE_BG, COLOR_ROW_BORDER, COLOR_ROW_SURFACE, COLOR_SKY_BLUE, COLOR_SKY_SOFT,
    COLOR_SLATE_MUTED, COLOR_SUBGROUP_SURFACE, COLOR_SUCCESS_GREEN, COLOR_WARNING_AMBER,
};

/// Segment entry for [`stacked_impact_bar`].
#[derive(Debug, Clone)]
pub struct ImpactSegment {
    pub family_id: String,
    pub label: String,
    pub fraction: f32,
    pub value_text: String,
}

/// Renders an elevated Obsidian Slate section card with header band, Sky Blue accent bar,
/// subtitle, and 1px border.
pub fn section_card(
    ui: &mut Ui,
    title: &str,
    subtitle: &str,
    add_body: impl FnOnce(&mut Ui),
) -> Response {
    section_card_inner(
        ui,
        title,
        subtitle,
        COLOR_SKY_BLUE,
        false,
        None::<fn(&mut Ui)>,
        add_body,
    )
}

/// Variant of [`section_card`] with a right-aligned header accessory slot (e.g., status pill).
pub fn section_card_with_header_right(
    ui: &mut Ui,
    title: &str,
    subtitle: &str,
    header_right: impl FnOnce(&mut Ui),
    add_body: impl FnOnce(&mut Ui),
) -> Response {
    section_card_inner(
        ui,
        title,
        subtitle,
        COLOR_SKY_BLUE,
        false,
        Some(header_right),
        add_body,
    )
}

/// Variant of [`section_card`] supporting custom accent bar color and search-jump highlight.
pub fn section_card_highlighted(
    ui: &mut Ui,
    title: &str,
    subtitle: &str,
    accent: Color32,
    highlighted: bool,
    add_body: impl FnOnce(&mut Ui),
) -> Response {
    section_card_inner(
        ui,
        title,
        subtitle,
        accent,
        highlighted,
        None::<fn(&mut Ui)>,
        add_body,
    )
}

fn section_card_inner(
    ui: &mut Ui,
    title: &str,
    subtitle: &str,
    accent: Color32,
    highlighted: bool,
    header_right: Option<impl FnOnce(&mut Ui)>,
    add_body: impl FnOnce(&mut Ui),
) -> Response {
    let border_color = if highlighted {
        COLOR_SKY_BLUE
    } else {
        COLOR_CARD_BORDER
    };
    let border_width = if highlighted { 1.75 } else { 1.0 };

    Frame::NONE
        .fill(COLOR_CARD_SURFACE)
        .stroke(Stroke::new(border_width, border_color))
        .corner_radius(CornerRadius::same(10))
        .show(ui, |ui| {
            let card_w = ui.available_width();
            ui.set_min_width(card_w);

            // Header band (always stretches edge-to-edge across card width)
            Frame::NONE
                .fill(COLOR_CARD_HEADER)
                .corner_radius(CornerRadius {
                    nw: 9,
                    ne: 9,
                    sw: 0,
                    se: 0,
                })
                .inner_margin(Margin::symmetric(14, 10))
                .show(ui, |ui| {
                    let inner_w = ui.available_width();
                    ui.set_min_width(inner_w);
                    ui.horizontal(|ui| {
                        ui.set_min_width(ui.available_width());
                        let (bar_rect, _) = ui.allocate_exact_size(
                            Vec2::new(4.0, if subtitle.is_empty() { 20.0 } else { 34.0 }),
                            Sense::hover(),
                        );
                        ui.painter()
                            .rect_filled(bar_rect, CornerRadius::same(2), accent);
                        ui.add_space(6.0);
                        ui.vertical(|ui| {
                            ui.label(
                                RichText::new(title)
                                    .size(15.5)
                                    .strong()
                                    .color(COLOR_CHROME_WHITE),
                            );
                            if !subtitle.is_empty() {
                                ui.label(
                                    RichText::new(subtitle)
                                        .size(12.0)
                                        .color(COLOR_DISABLED_SLATE),
                                );
                            }
                        });
                        if let Some(right_fn) = header_right {
                            ui.with_layout(Layout::right_to_left(Align::Center), right_fn);
                        }
                    });
                });

            // Header divider rule
            let (sep_rect, _) =
                ui.allocate_exact_size(Vec2::new(ui.available_width(), 1.0), Sense::hover());
            ui.painter()
                .rect_filled(sep_rect, CornerRadius::ZERO, COLOR_CARD_HEADER_SEP);

            // Body
            Frame::NONE
                .inner_margin(Margin::symmetric(14, 12))
                .show(ui, |ui| {
                    ui.set_min_width(ui.available_width());
                    add_body(ui);
                });
        })
        .response
}

/// Renders a nested rounded row card inside a `section_card`.
pub fn row_card(ui: &mut Ui, add_contents: impl FnOnce(&mut Ui)) -> Response {
    row_card_selected(ui, false, add_contents)
}

/// Variant of [`row_card`] with active selection highlighting.
pub fn row_card_selected(
    ui: &mut Ui,
    selected: bool,
    add_contents: impl FnOnce(&mut Ui),
) -> Response {
    let fill = if selected {
        COLOR_RAIL_ACTIVE_BG
    } else {
        COLOR_ROW_SURFACE
    };
    let stroke = if selected {
        Stroke::new(1.25, COLOR_SKY_BLUE)
    } else {
        Stroke::new(1.0, COLOR_ROW_BORDER)
    };
    Frame::NONE
        .fill(fill)
        .stroke(stroke)
        .corner_radius(CornerRadius::same(8))
        .inner_margin(Margin::symmetric(12, 9))
        .show(ui, |ui| {
            ui.set_min_width(ui.available_width());
            add_contents(ui);
        })
        .response
}

/// Renders an inset dark subgroup panel (`#111A2B`) for tightly grouped controls.
pub fn subgroup_box(ui: &mut Ui, add_contents: impl FnOnce(&mut Ui)) -> Response {
    Frame::NONE
        .fill(COLOR_SUBGROUP_SURFACE)
        .stroke(Stroke::new(1.0, COLOR_CARD_HEADER_SEP))
        .corner_radius(CornerRadius::same(7))
        .inner_margin(Margin::symmetric(10, 8))
        .show(ui, |ui| {
            ui.set_min_width(ui.available_width());
            add_contents(ui);
        })
        .response
}

/// Renders a tinted Obsidian callout banner (info/warning/error/success notice).
pub fn callout_banner(ui: &mut Ui, text: &str, tone: BadgeTone) -> Response {
    let (bg, border, fg) = tone.colors();
    Frame::NONE
        .fill(bg)
        .stroke(Stroke::new(1.0, border))
        .corner_radius(CornerRadius::same(7))
        .inner_margin(Margin::symmetric(12, 8))
        .show(ui, |ui| {
            ui.set_min_width(ui.available_width());
            ui.label(RichText::new(text).size(12.5).color(fg));
        })
        .response
}

/// Renders a pill badge with semantic tone coloring.
pub fn badge_pill(ui: &mut Ui, text: &str, tone: BadgeTone) -> Response {
    badge_pill_sized(ui, text, tone, 11.5, Margin::symmetric(8, 3))
}

/// Renders a compact pill badge suitable for dense list rows and headers.
pub fn badge_pill_small(ui: &mut Ui, text: &str, tone: BadgeTone) -> Response {
    badge_pill_sized(ui, text, tone, 10.5, Margin::symmetric(6, 2))
}

fn badge_pill_sized(
    ui: &mut Ui,
    text: &str,
    tone: BadgeTone,
    font_size: f32,
    margin: Margin,
) -> Response {
    let (bg, border, fg) = tone.colors();
    let font = FontId::proportional(font_size);
    let galley = ui.painter().layout_no_wrap(text.to_string(), font, fg);
    let pad_x = margin.left as f32 + margin.right as f32;
    let pad_y = margin.top as f32 + margin.bottom as f32;
    let desired = Vec2::new(galley.size().x + pad_x, galley.size().y + pad_y);
    let (rect, resp) = ui.allocate_exact_size(desired, Sense::hover());
    if ui.is_rect_visible(rect) {
        let radius = (rect.height() * 0.5).min(12.0).round() as u8;
        ui.painter().rect(
            rect,
            CornerRadius::same(radius),
            bg,
            Stroke::new(1.0, border),
            StrokeKind::Inside,
        );
        let text_pos = egui::pos2(
            rect.left() + margin.left as f32,
            rect.center().y - galley.size().y * 0.5,
        );
        ui.painter().galley(text_pos, galley, fg);
    }
    resp.widget_info(|| egui::WidgetInfo::labeled(egui::Role::Label, true, text));
    resp
}

/// Renders a colored subsection heading in soft Sky Blue.
pub fn subsection_header(ui: &mut Ui, text: &str) {
    ui.label(
        RichText::new(text)
            .size(13.0)
            .strong()
            .color(COLOR_SKY_SOFT),
    );
}

/// Renders a subtle divider rule matching card header separators.
pub fn subtle_divider(ui: &mut Ui) {
    let (rect, _) = ui.allocate_exact_size(Vec2::new(ui.available_width(), 1.0), Sense::hover());
    ui.painter()
        .rect_filled(rect, CornerRadius::ZERO, COLOR_CARD_HEADER_SEP);
}

/// Renders a styled primary Sky Blue action button with dark Obsidian text.
pub fn primary_button(ui: &mut Ui, text: &str) -> Response {
    ui.add(
        egui::Button::new(RichText::new(text).strong().color(COLOR_OBSIDIAN_SLATE))
            .fill(COLOR_SKY_BLUE)
            .stroke(Stroke::new(1.0, COLOR_SKY_SOFT))
            .corner_radius(CornerRadius::same(6)),
    )
}

/// Renders a danger/panic button styled in `#EF4444`.
pub fn danger_button(ui: &mut Ui, text: &str, active: bool) -> Response {
    let fill = if active {
        Color32::from_rgb(0xB9, 0x1C, 0x1C)
    } else {
        COLOR_DANGER_RED
    };
    ui.add(
        egui::Button::new(RichText::new(text).strong().color(COLOR_CHROME_WHITE))
            .fill(fill)
            .stroke(Stroke::new(1.0, Color32::from_rgb(0xFC, 0xA5, 0xA5)))
            .corner_radius(CornerRadius::same(6)),
    )
}

/// Renders a two-column form row with a fixed-width leading label column.
pub fn form_row(ui: &mut Ui, label_width: f32, label: &str, add_control: impl FnOnce(&mut Ui)) {
    ui.horizontal(|ui| {
        ui.spacing_mut().item_spacing.x = 10.0;
        let (lbl_rect, _) = ui.allocate_exact_size(Vec2::new(label_width, 24.0), Sense::hover());
        let font = FontId::proportional(13.0);
        let galley = ui
            .painter()
            .layout_no_wrap(label.to_string(), font, COLOR_SLATE_MUTED);
        let text_pos = egui::pos2(lbl_rect.left(), lbl_rect.center().y - galley.size().y * 0.5);
        ui.painter()
            .with_clip_rect(lbl_rect)
            .galley(text_pos, galley, COLOR_SLATE_MUTED);
        ui.add_space(2.0);
        ui.with_layout(Layout::left_to_right(Align::Center), add_control);
    });
}

/// Renders an Obsidian Slate animated pill toggle switch.
pub fn toggle_switch(ui: &mut Ui, on: &mut bool) -> Response {
    let desired = Vec2::new(38.0, 20.0);
    let (rect, mut resp) = ui.allocate_exact_size(desired, Sense::click());
    if resp.clicked() {
        *on = !*on;
        resp.mark_changed();
    }
    if ui.is_rect_visible(rect) {
        let how_on = ui.ctx().animate_bool_responsive(resp.id, *on);
        let visuals = ui.style().interact(&resp);
        let radius = rect.height() * 0.5;
        let bg = COLOR_INPUT_WELL.lerp_to_gamma(COLOR_SKY_BLUE, how_on);
        let border = if resp.hovered() {
            COLOR_SKY_SOFT
        } else if *on {
            COLOR_SKY_BLUE
        } else {
            COLOR_INPUT_BORDER
        };
        ui.painter().rect(
            rect,
            CornerRadius::same(radius as u8),
            bg,
            Stroke::new(1.0, border),
            StrokeKind::Inside,
        );
        let circle_x = egui::lerp((rect.left() + radius)..=(rect.right() - radius), how_on);
        let center = egui::pos2(circle_x, rect.center().y);
        ui.painter().circle(
            center,
            radius - 3.0,
            if *on {
                COLOR_OBSIDIAN_SLATE
            } else {
                visuals.fg_stroke.color
            },
            Stroke::NONE,
        );
    }
    resp
}

/// Renders a streaming platform badge with its shared SVG logo and status dot (or multi-stream count).
pub fn platform_connection_badge(
    ui: &mut Ui,
    platform: &str,
    status: &str,
    stream_count: usize,
    tooltip: &str,
) -> Response {
    let p_col = platform_color(platform);
    let label = platform_display_name(platform);
    let desired = Vec2::new(40.0, 26.0);
    let (rect, resp) = ui.allocate_exact_size(desired, Sense::click());

    if ui.is_rect_visible(rect) {
        let bg = if resp.hovered() {
            Color32::from_rgb(0x28, 0x35, 0x48)
        } else {
            COLOR_SUBGROUP_SURFACE
        };
        ui.painter().rect(
            rect,
            CornerRadius::same(6),
            bg,
            Stroke::new(
                1.0,
                if resp.hovered() {
                    p_col
                } else {
                    COLOR_ROW_BORDER
                },
            ),
            StrokeKind::Inside,
        );
        let icon_rect = Rect::from_center_size(
            egui::pos2(rect.left() + 13.0, rect.center().y),
            Vec2::splat(18.0),
        );
        crate::icons::paint_svg_icon(
            ui.painter(),
            ui.ctx(),
            crate::icons::platform_svg_icon(platform),
            icon_rect,
            Color32::WHITE,
        );

        let dot_center = egui::pos2(rect.right() - 9.0, rect.center().y);
        if stream_count > 1 && status_dot_color(status) == COLOR_SUCCESS_GREEN {
            ui.painter()
                .circle_filled(dot_center, 7.0, COLOR_SUCCESS_GREEN);
            ui.painter().text(
                dot_center,
                Align2::CENTER_CENTER,
                stream_count.min(9).to_string(),
                FontId::proportional(9.5),
                COLOR_OBSIDIAN_SLATE,
            );
        } else {
            let dot_rect = Rect::from_center_size(dot_center, Vec2::splat(10.0));
            crate::icons::paint_svg_icon(
                ui.painter(),
                ui.ctx(),
                crate::icons::status_dot_svg_icon(status),
                dot_rect,
                Color32::WHITE,
            );
        }
    }

    if tooltip.is_empty() {
        resp.on_hover_text(format!("{label}: {status}"))
    } else {
        resp.on_hover_text(tooltip)
    }
}

/// Renders a colored square swatch + label for model legends.
pub fn model_color_badge(ui: &mut Ui, family_id: &str, text: &str, bold: bool) {
    ui.horizontal(|ui| {
        let (rect, _) = ui.allocate_exact_size(Vec2::splat(12.0), Sense::hover());
        ui.painter()
            .rect_filled(rect, CornerRadius::same(3), model_family_color(family_id));
        let mut rt = RichText::new(text).color(COLOR_CHROME_WHITE);
        if bold {
            rt = rt.strong();
        }
        ui.label(rt);
    });
}

/// Renders a horizontal multi-segment hardware/VRAM impact meter.
pub fn stacked_impact_bar(ui: &mut Ui, segments: &[ImpactSegment], summary_text: &str) {
    let width = ui.available_width().max(180.0);
    let (rect, resp) = ui.allocate_exact_size(Vec2::new(width, 14.0), Sense::hover());
    if ui.is_rect_visible(rect) {
        ui.painter().rect(
            rect,
            CornerRadius::same(5),
            COLOR_INPUT_WELL,
            Stroke::new(1.0, COLOR_ROW_BORDER),
            StrokeKind::Inside,
        );
        let inner_w = (rect.width() - 2.0).max(0.0);
        let mut x = rect.left() + 1.0;
        let last_idx = segments.len().saturating_sub(1);
        for (i, seg) in segments.iter().enumerate() {
            if seg.fraction <= 0.0 {
                continue;
            }
            let mut w = (inner_w * seg.fraction).max(3.0);
            if i < last_idx && w > 3.0 {
                w -= 1.0;
            }
            if x + w > rect.right() - 1.0 {
                w = (rect.right() - 1.0 - x).max(0.0);
            }
            let seg_rect = Rect::from_min_size(
                egui::pos2(x, rect.top() + 1.0),
                Vec2::new(w, (rect.height() - 2.0).max(0.0)),
            );
            ui.painter().rect_filled(
                seg_rect,
                CornerRadius::same(3),
                model_family_color(&seg.family_id),
            );
            x += w + 1.0;
        }
    }
    if !summary_text.is_empty() {
        resp.on_hover_text(summary_text);
    }
}

/// Renders a smooth horizontal microphone VU meter in dBFS (`-60..0`) with VAD threshold marker.
pub fn vu_meter(ui: &mut Ui, db: f32, threshold_db: f32, speaking: bool) {
    let width = ui.available_width().max(120.0);
    let (rect, resp) = ui.allocate_exact_size(Vec2::new(width, 12.0), Sense::hover());
    if ui.is_rect_visible(rect) {
        ui.painter().rect(
            rect,
            CornerRadius::same(4),
            COLOR_INPUT_WELL,
            Stroke::new(1.0, COLOR_ROW_BORDER),
            StrokeKind::Inside,
        );
        let level_frac = ((db + 60.0) / 60.0).clamp(0.0, 1.0);
        let thresh_frac = ((threshold_db + 60.0) / 60.0).clamp(0.0, 1.0);
        let fill_color = if speaking {
            COLOR_SUCCESS_GREEN
        } else if db > -6.0 {
            COLOR_DANGER_RED
        } else if db > -18.0 {
            COLOR_WARNING_AMBER
        } else {
            COLOR_SKY_BLUE
        };
        let fill_w = (rect.width() - 2.0) * level_frac;
        if fill_w > 0.5 {
            let fill_rect = Rect::from_min_size(
                egui::pos2(rect.left() + 1.0, rect.top() + 1.0),
                Vec2::new(fill_w, (rect.height() - 2.0).max(0.0)),
            );
            ui.painter()
                .rect_filled(fill_rect, CornerRadius::same(3), fill_color);
        }
        let tx = rect.left() + 1.0 + (rect.width() - 2.0) * thresh_frac;
        ui.painter().line_segment(
            [egui::pos2(tx, rect.top()), egui::pos2(tx, rect.bottom())],
            Stroke::new(2.0, COLOR_CHROME_WHITE),
        );
    }
    resp.on_hover_text(format!("{db:.1} dBFS (threshold {threshold_db:.1} dBFS)"));
}

/// Renders a compact KPI metric tile (used on Dashboard & Remote Processing cards).
pub fn metric_tile(ui: &mut Ui, label: &str, value: &str, tone: BadgeTone) {
    let (_, border, accent) = tone.colors();
    let label_galley = ui.painter().layout_no_wrap(
        label.to_string(),
        FontId::proportional(10.5),
        COLOR_DISABLED_SLATE,
    );
    let val_galley =
        ui.painter()
            .layout_no_wrap(value.to_string(), FontId::proportional(17.5), accent);
    let pad_x = 12.0;
    let pad_y = 7.0;
    let gap = 2.0;
    let w = label_galley.size().x.max(val_galley.size().x).max(66.0) + pad_x * 2.0;
    let h = label_galley.size().y + gap + val_galley.size().y + pad_y * 2.0;
    let (rect, _) = ui.allocate_exact_size(Vec2::new(w, h), Sense::hover());
    if ui.is_rect_visible(rect) {
        ui.painter().rect(
            rect,
            CornerRadius::same(8),
            COLOR_SUBGROUP_SURFACE,
            Stroke::new(1.0, border),
            StrokeKind::Inside,
        );
        let lpos = egui::pos2(rect.left() + pad_x, rect.top() + pad_y);
        let vpos = egui::pos2(rect.left() + pad_x, lpos.y + label_galley.size().y + gap);
        ui.painter()
            .galley(lpos, label_galley, COLOR_DISABLED_SLATE);
        ui.painter().galley(vpos, val_galley, accent);
    }
}

/// Renders a centered empty-state message with optional subtitle.
pub fn empty_state(ui: &mut Ui, title: &str, subtitle: &str) {
    ui.vertical_centered(|ui| {
        ui.add_space(18.0);
        ui.label(
            RichText::new(title)
                .size(14.5)
                .strong()
                .color(COLOR_SLATE_MUTED),
        );
        if !subtitle.is_empty() {
            ui.add_space(4.0);
            ui.label(
                RichText::new(subtitle)
                    .size(12.0)
                    .color(COLOR_PLACEHOLDER_GRAY),
            );
        }
        ui.add_space(18.0);
    });
}

/// Renders a searchable dropdown picker backed by a popup filter box.
/// Returns `true` if `selected` changed.
pub fn searchable_picker(
    ui: &mut Ui,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    selected: &mut String,
    options: &[(String, String)],
    placeholder: &str,
) -> bool {
    let id = ui.make_persistent_id(id_salt);
    let query_id = id.with("query");
    let current_label = options
        .iter()
        .find(|(v, _)| v == selected)
        .map(|(_, l)| l.as_str())
        .unwrap_or(if selected.is_empty() {
            placeholder
        } else {
            selected.as_str()
        });

    let mut changed = false;
    egui::ComboBox::from_id_salt(id)
        .selected_text(current_label)
        .width(ui.available_width().clamp(160.0, 420.0))
        .show_ui(ui, |ui| {
            let mut query = ui
                .data(|d| d.get_temp::<String>(query_id))
                .unwrap_or_default();
            ui.add(
                egui::TextEdit::singleline(&mut query)
                    .hint_text("Filter...")
                    .desired_width(ui.available_width().max(180.0)),
            );
            let q = query.trim().to_ascii_lowercase();
            ui.data_mut(|d| d.insert_temp(query_id, query));
            ui.separator();

            egui::ScrollArea::vertical()
                .max_height(240.0)
                .show(ui, |ui| {
                    for (val, label) in options {
                        if !q.is_empty()
                            && !label.to_ascii_lowercase().contains(&q)
                            && !val.to_ascii_lowercase().contains(&q)
                        {
                            continue;
                        }
                        if ui.selectable_label(selected == val, label).clicked() {
                            *selected = val.clone();
                            changed = true;
                            ui.close();
                        }
                    }
                });
        });
    changed
}

/// Renders an inline hex color editor paired with a swatch and native egui color picker.
/// Returns `true` if `hex` changed.
pub fn color_picker_row(ui: &mut Ui, label: &str, hex: &mut String, presets: &[&str]) -> bool {
    let mut changed = false;
    ui.horizontal(|ui| {
        if !label.is_empty() {
            ui.label(RichText::new(label).color(COLOR_SLATE_MUTED));
        }
        let mut color = parse_hex_color(hex).unwrap_or(COLOR_SKY_BLUE);
        if ui.color_edit_button_srgba(&mut color).changed() {
            *hex = format_hex_color(color);
            changed = true;
        }
        let resp = ui.add(egui::TextEdit::singleline(hex).desired_width(88.0));
        if resp.changed() && parse_hex_color(hex).is_some() {
            changed = true;
        }
        for preset in presets {
            if let Some(pc) = parse_hex_color(preset) {
                let (r, pr) = ui.allocate_exact_size(Vec2::splat(16.0), Sense::click());
                ui.painter().rect(
                    r,
                    CornerRadius::same(3),
                    pc,
                    Stroke::new(1.0, COLOR_INPUT_BORDER),
                    StrokeKind::Inside,
                );
                if pr.on_hover_text(*preset).clicked() {
                    *hex = (*preset).to_string();
                    changed = true;
                }
            }
        }
    });
    changed
}

/// Template variable reference entry for [`template_help_popup`].
pub struct TemplateVarDoc<'a> {
    pub token: &'a str,
    pub description: &'a str,
}

/// Renders a compact `? Variables` help button that opens a searchable template variable popover.
pub fn template_help_popup(
    ui: &mut Ui,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    vars: &[TemplateVarDoc<'_>],
) {
    let id: Id = ui.make_persistent_id(id_salt);
    let open_id = id.with("open");
    let mut open = ui.data(|d| d.get_temp::<bool>(open_id)).unwrap_or(false);
    if ui.small_button("? Variables").clicked() {
        open = !open;
        ui.data_mut(|d| d.insert_temp(open_id, open));
    }
    if open {
        egui::Window::new("Template Variables")
            .id(id.with("win"))
            .open(&mut open)
            .resizable(true)
            .default_width(360.0)
            .show(ui.ctx(), |ui| {
                egui::ScrollArea::vertical()
                    .max_height(260.0)
                    .show(ui, |ui| {
                        for v in vars {
                            ui.horizontal(|ui| {
                                ui.label(RichText::new(v.token).monospace().color(COLOR_SKY_SOFT));
                                ui.label(
                                    RichText::new(v.description)
                                        .size(12.0)
                                        .color(COLOR_SLATE_MUTED),
                                );
                            });
                        }
                    });
            });
        ui.data_mut(|d| d.insert_temp(open_id, open));
    }
}
