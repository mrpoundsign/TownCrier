//! Shared sorting, grouping, and instant search helpers for Bot Studio master-detail panes.

use std::cmp::Ordering;
use std::collections::BTreeSet;

use egui::{RichText, Ui};
use tc_ui_kit::{COLOR_OBSIDIAN_SLATE, COLOR_SKY_BLUE, COLOR_SLATE_MUTED};

use crate::labels::compare_natural_fold;

/// Sort mode shared across Bot Studio master-detail sidebars.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum SortField {
    #[default]
    Name,
    Group,
    Enabled,
}

impl SortField {
    pub const ALL: &'static [SortField] = &[Self::Name, Self::Group, Self::Enabled];

    pub fn label(self) -> &'static str {
        match self {
            Self::Name => "Name",
            Self::Group => "Group",
            Self::Enabled => "Enabled",
        }
    }
}

/// Special group chip sentinel representing all items.
pub const GROUP_FILTER_ALL: &str = "__all__";
/// Special group chip sentinel representing items with an empty group.
pub const GROUP_FILTER_UNGROUPED: &str = "__ungrouped__";

/// Collects sorted distinct non-empty group names.
pub fn collect_groups<'a>(iter: impl IntoIterator<Item = &'a str>) -> Vec<String> {
    let mut set = BTreeSet::new();
    for g in iter {
        let trimmed = g.trim();
        if !trimmed.is_empty() {
            set.insert(trimmed.to_string());
        }
    }
    let mut out: Vec<String> = set.into_iter().collect();
    out.sort_by(|a, b| compare_natural_fold(a, b));
    out
}

/// Returns whether an item with `group` matches `active_filter`.
pub fn matches_group_filter(group: &str, active_filter: &str) -> bool {
    match active_filter {
        "" | GROUP_FILTER_ALL => true,
        GROUP_FILTER_UNGROUPED => group.trim().is_empty(),
        other => group.trim().eq_ignore_ascii_case(other.trim()),
    }
}

/// Compares two items according to `sort_field`.
pub fn compare_items(
    sort_field: SortField,
    a_name: &str,
    a_group: &str,
    a_enabled: bool,
    b_name: &str,
    b_group: &str,
    b_enabled: bool,
) -> Ordering {
    match sort_field {
        SortField::Name => compare_natural_fold(a_name, b_name),
        SortField::Group => {
            let ga = a_group.trim();
            let gb = b_group.trim();
            match (ga.is_empty(), gb.is_empty()) {
                (false, true) => Ordering::Less,
                (true, false) => Ordering::Greater,
                _ => {
                    compare_natural_fold(ga, gb).then_with(|| compare_natural_fold(a_name, b_name))
                }
            }
        }
        SortField::Enabled => b_enabled
            .cmp(&a_enabled)
            .then_with(|| compare_natural_fold(a_name, b_name)),
    }
}

/// Renders compact group filter chips (`All`, `Ungrouped`, and each group).
pub fn render_group_chips(
    ui: &mut Ui,
    groups: &[String],
    has_ungrouped: bool,
    selected: &mut String,
) {
    ui.horizontal_wrapped(|ui| {
        ui.spacing_mut().item_spacing = egui::vec2(4.0, 4.0);
        if chip_button(
            ui,
            "All",
            selected == GROUP_FILTER_ALL || selected.is_empty(),
        ) {
            *selected = GROUP_FILTER_ALL.to_string();
        }
        if has_ungrouped && chip_button(ui, "Ungrouped", selected == GROUP_FILTER_UNGROUPED) {
            *selected = GROUP_FILTER_UNGROUPED.to_string();
        }
        for g in groups {
            let active = selected.eq_ignore_ascii_case(g);
            if chip_button(ui, g, active) {
                *selected = g.clone();
            }
        }
    });
}

fn chip_button(ui: &mut Ui, label: &str, active: bool) -> bool {
    let text = if active {
        RichText::new(label)
            .size(11.0)
            .strong()
            .color(COLOR_OBSIDIAN_SLATE)
    } else {
        RichText::new(label).size(11.0).color(COLOR_SLATE_MUTED)
    };
    let btn = egui::Button::new(text)
        .corner_radius(egui::CornerRadius::same(10))
        .fill(if active {
            COLOR_SKY_BLUE
        } else {
            egui::Color32::from_rgb(0x1E, 0x29, 0x3B)
        });
    ui.add(btn).clicked()
}

/// Renders a compact sort dropdown (`Name` / `Group` / `Enabled`).
pub fn render_sort_combo(
    ui: &mut Ui,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    sort: &mut SortField,
) {
    egui::ComboBox::from_id_salt(id_salt)
        .selected_text(format!("Sort: {}", sort.label()))
        .width(120.0)
        .show_ui(ui, |ui| {
            for &opt in SortField::ALL {
                if ui.selectable_label(*sort == opt, opt.label()).clicked() {
                    *sort = opt;
                }
            }
        });
}

/// Renders a target-action selector with an optional Jump button.
/// Returns `(changed, jump_to_action_id)`.
pub fn render_action_picker(
    ui: &mut Ui,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    action_id: &mut String,
    actions: &[tc_config::BotActionDef],
) -> (bool, Option<String>) {
    let mut changed = false;
    let mut jump = None;
    let current_label = if action_id.trim().is_empty() {
        "(None)".to_string()
    } else {
        actions
            .iter()
            .find(|a| a.id == *action_id)
            .map(|a| {
                if a.name.trim().is_empty() {
                    a.id.clone()
                } else {
                    a.name.clone()
                }
            })
            .unwrap_or_else(|| format!("Unknown ({action_id})"))
    };

    egui::ComboBox::from_id_salt(id_salt)
        .selected_text(current_label)
        .width(220.0)
        .show_ui(ui, |ui| {
            if ui
                .selectable_label(action_id.is_empty(), "(None)")
                .clicked()
            {
                action_id.clear();
                changed = true;
            }
            for a in actions {
                let lbl = if a.name.trim().is_empty() {
                    a.id.as_str()
                } else {
                    a.name.as_str()
                };
                if ui.selectable_label(*action_id == a.id, lbl).clicked() {
                    *action_id = a.id.clone();
                    changed = true;
                }
            }
        });

    if !action_id.trim().is_empty()
        && ui
            .small_button("Open Action ->")
            .on_hover_text("Jump to this action in the Actions tab")
            .clicked()
    {
        jump = Some(action_id.clone());
    }

    (changed, jump)
}
