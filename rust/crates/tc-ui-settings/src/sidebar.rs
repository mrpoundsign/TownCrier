//! Grouped collapsible Obsidian Slate left navigation sidebar for [`crate::SettingsView`].

use std::collections::HashMap;

use egui::{
    Align, Align2, Color32, CornerRadius, FontId, Frame, Layout, Margin, Rect, Response, RichText,
    Sense, Stroke, Ui, Vec2,
};
use tc_ui_kit::{
    badge_pill_small, paint_svg_icon, status_dot_svg_icon, BadgeTone, SvgIcon,
    COLOR_CARD_HEADER_SEP, COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE, COLOR_RAIL_ACTIVE_BG,
    COLOR_SKY_BLUE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED, COLOR_SLATE_SURFACE, COLOR_WARNING_AMBER,
};

use crate::SettingsSection;

/// Fixed width of the Settings left navigation rail in logical pixels.
pub const SIDEBAR_WIDTH: f32 = 228.0;

/// Sidebar background surface color matching Go `colorSidebarSurface` (`#11192A`).
pub const COLOR_SIDEBAR_SURFACE: Color32 = Color32::from_rgb(0x11, 0x19, 0x2A);

/// Active navigation row border color matching Go `colorRailActiveBorder` (`#2A4D7A`).
pub const COLOR_RAIL_ACTIVE_BORDER: Color32 = Color32::from_rgb(0x2A, 0x4D, 0x7A);

/// Logical group headings inside the Settings navigation sidebar.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum SidebarGroup {
    Core,
    Voice,
    Broadcast,
    Extensions,
    Platforms,
    Info,
}

impl SidebarGroup {
    /// Ordered list of all sidebar groups.
    pub const ALL: &'static [SidebarGroup] = &[
        SidebarGroup::Core,
        SidebarGroup::Voice,
        SidebarGroup::Broadcast,
        SidebarGroup::Extensions,
        SidebarGroup::Platforms,
        SidebarGroup::Info,
    ];

    /// Human-readable group title displayed in the sidebar and breadcrumb header.
    pub const fn label(self) -> &'static str {
        match self {
            Self::Core => "Core",
            Self::Voice => "Voice",
            Self::Broadcast => "Broadcast",
            Self::Extensions => "Extensions",
            Self::Platforms => "Platforms",
            Self::Info => "Info",
        }
    }
}

/// One row descriptor inside the Settings navigation sidebar.
#[derive(Debug, Clone)]
pub struct SidebarItem {
    pub section: SettingsSection,
    pub label: String,
    pub icon: Option<SvgIcon>,
    pub status_dot: Option<Color32>,
    pub status_key: Option<String>,
    pub disabled_hint: bool,
    pub show_warning_badge: bool,
}

impl SidebarItem {
    pub fn new(section: SettingsSection, label: impl Into<String>) -> Self {
        Self {
            section,
            label: label.into(),
            icon: None,
            status_dot: None,
            status_key: None,
            disabled_hint: false,
            show_warning_badge: false,
        }
    }

    pub fn with_icon(mut self, icon: SvgIcon) -> Self {
        self.icon = Some(icon);
        self
    }

    pub fn with_status_dot(mut self, color: Color32) -> Self {
        self.status_dot = Some(color);
        self
    }

    pub fn with_status_key(mut self, status: impl Into<String>) -> Self {
        let s = status.into();
        self.status_dot = Some(tc_ui_kit::status_dot_color(&s));
        self.status_key = Some(s);
        self
    }

    pub fn with_disabled_hint(mut self, disabled: bool) -> Self {
        self.disabled_hint = disabled;
        self
    }

    pub fn with_warning_badge(mut self, show: bool) -> Self {
        self.show_warning_badge = show;
        self
    }
}

/// Tracks collapsed/expanded state for each [`SidebarGroup`].
#[derive(Debug, Clone, Default)]
pub struct SidebarState {
    collapsed: HashMap<SidebarGroup, bool>,
}

impl SidebarState {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn is_collapsed(&self, group: SidebarGroup) -> bool {
        self.collapsed.get(&group).copied().unwrap_or(false)
    }

    pub fn set_collapsed(&mut self, group: SidebarGroup, collapsed: bool) {
        self.collapsed.insert(group, collapsed);
    }

    pub fn toggle(&mut self, group: SidebarGroup) {
        let next = !self.is_collapsed(group);
        self.collapsed.insert(group, next);
    }

    /// Ensures the group containing `section` is expanded (used after search jumps).
    pub fn expand_for_section(&mut self, section: &SettingsSection) {
        self.set_collapsed(section.group(), false);
    }
}

/// Returns the fixed obsidian slate sidebar frame.
pub fn sidebar_frame() -> Frame {
    Frame::NONE
        .fill(COLOR_SIDEBAR_SURFACE)
        .inner_margin(Margin::ZERO)
}

/// Draws a subtle 1px horizontal divider inside the sidebar.
pub fn render_sidebar_divider(ui: &mut Ui) {
    let width = ui.available_width();
    let (rect, _) = ui.allocate_exact_size(Vec2::new(width, 9.0), Sense::hover());
    let y = rect.center().y;
    ui.painter().line_segment(
        [
            egui::pos2(rect.left() + 8.0, y),
            egui::pos2(rect.right() - 8.0, y),
        ],
        Stroke::new(1.0, COLOR_CARD_HEADER_SEP),
    );
}

/// Renders a clickable collapsible group heading eyebrow (`▾ CORE` / `▸ CORE`).
pub fn render_sidebar_group_header(
    ui: &mut Ui,
    group: SidebarGroup,
    collapsed: bool,
    warning_dot: bool,
) -> Response {
    let width = ui.available_width();
    let (rect, response) = ui.allocate_exact_size(Vec2::new(width, 22.0), Sense::click());

    if response.hovered() {
        ui.painter().rect_filled(
            rect.shrink2(Vec2::new(2.0, 1.0)),
            CornerRadius::same(4),
            Color32::from_rgba_unmultiplied(0x38, 0xBD, 0xF8, 0x12),
        );
    }

    let chevron = if collapsed { "▸" } else { "▾" };
    let title = format!("{chevron} {}", group.label().to_uppercase());
    ui.painter().text(
        egui::pos2(rect.left() + 8.0, rect.center().y),
        Align2::LEFT_CENTER,
        title,
        FontId::proportional(10.5),
        COLOR_SKY_SOFT,
    );

    if warning_dot {
        ui.painter().circle_filled(
            egui::pos2(rect.right() - 12.0, rect.center().y),
            3.5,
            COLOR_WARNING_AMBER,
        );
    }

    response.widget_info(|| {
        egui::WidgetInfo::labeled(egui::Role::Button, true, format!("{} group", group.label()))
    });
    response
}

/// Renders a single selectable Obsidian Slate navigation row with active accent bar,
/// optional live status dot, and optional muted `(off)` hint badge.
pub fn render_sidebar_row(ui: &mut Ui, item: &SidebarItem, selected: bool) -> Response {
    let width = ui.available_width();
    let (rect, response) = ui.allocate_exact_size(Vec2::new(width, 30.0), Sense::click());
    let hovered = response.hovered();

    let (bg_fill, bg_stroke, accent_fill, text_color) = if selected {
        (
            COLOR_RAIL_ACTIVE_BG,
            Stroke::new(1.0, COLOR_RAIL_ACTIVE_BORDER),
            Some(COLOR_SKY_BLUE),
            COLOR_CHROME_WHITE,
        )
    } else if hovered {
        (COLOR_SLATE_SURFACE, Stroke::NONE, None, COLOR_CHROME_WHITE)
    } else {
        let fg = if item.disabled_hint {
            COLOR_DISABLED_SLATE
        } else {
            COLOR_SLATE_MUTED
        };
        (Color32::TRANSPARENT, Stroke::NONE, None, fg)
    };

    let bg_rect = Rect::from_min_max(
        egui::pos2(rect.left(), rect.top() + 1.0),
        egui::pos2(rect.right(), rect.bottom() - 1.0),
    );
    if bg_fill != Color32::TRANSPARENT || bg_stroke != Stroke::NONE {
        ui.painter().rect(
            bg_rect,
            CornerRadius::same(6),
            bg_fill,
            bg_stroke,
            egui::StrokeKind::Inside,
        );
    }

    if let Some(accent) = accent_fill {
        let bar_h = (rect.height() - 10.0).clamp(0.0, 18.0);
        let bar_rect = Rect::from_min_size(
            egui::pos2(rect.left() + 4.0, rect.center().y - bar_h / 2.0),
            Vec2::new(3.0, bar_h),
        );
        ui.painter()
            .rect_filled(bar_rect, CornerRadius::same(2), accent);
    }

    let mut right_reserve = 10.0;
    if let Some(status_key) = item.status_key.as_deref() {
        let dot_rect = Rect::from_center_size(
            egui::pos2(rect.right() - 13.0, rect.center().y),
            Vec2::splat(10.0),
        );
        paint_svg_icon(
            ui.painter(),
            ui.ctx(),
            status_dot_svg_icon(status_key),
            dot_rect,
            Color32::WHITE,
        );
        right_reserve = 26.0;
    } else if let Some(dot_color) = item.status_dot {
        let dot_center = egui::pos2(rect.right() - 13.0, rect.center().y);
        ui.painter().circle_filled(dot_center, 4.0, dot_color);
        right_reserve = 26.0;
    } else if item.disabled_hint {
        right_reserve = 38.0;
        let badge_rect = Rect::from_center_size(
            egui::pos2(rect.right() - 20.0, rect.center().y),
            Vec2::new(26.0, 15.0),
        );
        ui.painter().rect_filled(
            badge_rect,
            CornerRadius::same(4),
            Color32::from_rgb(0x1B, 0x27, 0x3B),
        );
        ui.painter().text(
            badge_rect.center(),
            Align2::CENTER_CENTER,
            "off",
            FontId::proportional(9.5),
            COLOR_DISABLED_SLATE,
        );
    } else if item.show_warning_badge {
        right_reserve = 24.0;
        ui.painter().circle_filled(
            egui::pos2(rect.right() - 13.0, rect.center().y),
            4.0,
            COLOR_WARNING_AMBER,
        );
    }

    let mut text_x = rect.left() + 14.0;
    if let Some(icon) = item.icon {
        let icon_rect =
            Rect::from_center_size(egui::pos2(text_x + 7.0, rect.center().y), Vec2::splat(16.0));
        let tint = if icon.is_monochrome() {
            if selected {
                COLOR_CHROME_WHITE
            } else {
                text_color
            }
        } else {
            Color32::WHITE
        };
        paint_svg_icon(ui.painter(), ui.ctx(), icon, icon_rect, tint);
        text_x += 22.0;
    }
    let max_text_w = (rect.width() - (text_x - rect.left()) - right_reserve).max(20.0);
    let font = if selected {
        FontId::proportional(13.0)
    } else {
        FontId::proportional(12.5)
    };
    let galley = ui
        .painter()
        .layout_no_wrap(item.label.clone(), font, text_color);
    let clipped = Rect::from_min_size(
        egui::pos2(text_x, rect.center().y - galley.size().y / 2.0),
        Vec2::new(max_text_w, galley.size().y),
    );
    ui.painter()
        .with_clip_rect(clipped)
        .galley(clipped.min, galley, text_color);

    response
        .widget_info(|| egui::WidgetInfo::selected(egui::Role::Tab, true, selected, &item.label));
    response
}

/// Renders the breadcrumb header bar displayed above the active settings view.
pub fn render_breadcrumb_header(ui: &mut Ui, section: &SettingsSection, section_label: &str) {
    let group_label = section.group().label();
    Frame::NONE
        .fill(tc_ui_kit::COLOR_FOOTER_SURFACE)
        .inner_margin(Margin::symmetric(16, 9))
        .show(ui, |ui| {
            ui.horizontal(|ui| {
                ui.label(
                    RichText::new(format!("Settings / {group_label} / "))
                        .size(12.5)
                        .color(COLOR_SLATE_MUTED),
                );
                ui.label(
                    RichText::new(section_label)
                        .size(12.5)
                        .strong()
                        .color(COLOR_CHROME_WHITE),
                );

                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    ui.label(
                        RichText::new("Changes save automatically")
                            .size(11.5)
                            .color(COLOR_SLATE_MUTED),
                    );
                    let (dot_rect, _) =
                        ui.allocate_exact_size(Vec2::new(12.0, 12.0), Sense::hover());
                    ui.painter().circle_filled(
                        dot_rect.center(),
                        3.5,
                        tc_ui_kit::COLOR_SUCCESS_GREEN,
                    );
                });
            });
        });

    let width = ui.available_width();
    let (sep_rect, _) = ui.allocate_exact_size(Vec2::new(width, 1.0), Sense::hover());
    ui.painter().line_segment(
        [sep_rect.left_top(), sep_rect.right_top()],
        Stroke::new(1.0, COLOR_CARD_HEADER_SEP),
    );
}

/// Renders the highlighted target banner shown after jumping from search.
/// Returns `true` if the user clicked Dismiss.
pub fn render_highlighted_target_banner(
    ui: &mut Ui,
    card_title: &str,
    setting_title: &str,
) -> bool {
    let mut dismiss = false;
    Frame::NONE
        .fill(COLOR_RAIL_ACTIVE_BG)
        .stroke(Stroke::new(1.5, COLOR_SKY_BLUE))
        .corner_radius(CornerRadius::same(8))
        .inner_margin(Margin::symmetric(12, 8))
        .show(ui, |ui| {
            ui.horizontal(|ui| {
                badge_pill_small(ui, "TARGET", BadgeTone::Sky);
                ui.add_space(4.0);
                let label =
                    if setting_title.is_empty() || setting_title.eq_ignore_ascii_case(card_title) {
                        card_title.to_string()
                    } else {
                        format!("{card_title} — {setting_title}")
                    };
                ui.label(
                    RichText::new(label)
                        .size(12.5)
                        .strong()
                        .color(COLOR_CHROME_WHITE),
                );
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if ui.small_button("Dismiss").clicked() {
                        dismiss = true;
                    }
                });
            });
        });
    dismiss
}
