//! Shared helpers for TownCrier core settings views.

use std::sync::Arc;

use egui::Ui;
use tc_app::Session;
use tc_config::Config;
use tc_ui_kit::{UiContext, COLOR_DISABLED_SLATE, COLOR_INPUT_WELL, COLOR_ROW_BORDER};

/// Default TownCrier application version displayed in About and backup manifests.
pub const APP_VERSION: &str = "v0.5.0-beta2";

/// Official repository URL.
pub const APP_REPOSITORY_URL: &str = "https://github.com/mrpoundsign/TownCrier";

/// Releases page URL.
pub const APP_RELEASES_URL: &str = "https://github.com/mrpoundsign/TownCrier/releases";

/// Documentation URL.
pub const APP_DOCS_URL: &str = "https://github.com/mrpoundsign/TownCrier#readme";

/// License string displayed in About.
pub const APP_LICENSE: &str = "GNU Affero General Public License v3.0 (AGPL-3.0)";

/// Safely updates the session config and surfaces any error as a toast.
pub(crate) fn apply_config_update(
    session: &Arc<Session>,
    ctx: &mut UiContext,
    label: &str,
    f: impl FnOnce(&mut Config),
) -> bool {
    match session.update_config(f) {
        Ok(()) => {
            ctx.emit(tc_ui_kit::UiEvent::ConfigChanged);
            true
        }
        Err(err) => {
            ctx.toast_error(format!("Failed to save {label}: {err}"));
            false
        }
    }
}

/// Renders a masked password/token text box with a Show/Hide toggle button.
/// Returns `true` if the value changed.
pub(crate) fn masked_secret_edit(
    ui: &mut Ui,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    value: &mut String,
    reveal: &mut bool,
    hint: &str,
    width: f32,
) -> bool {
    let mut changed = false;
    ui.horizontal(|ui| {
        let edit = egui::TextEdit::singleline(value)
            .password(!*reveal)
            .hint_text(hint)
            .desired_width(width);
        let resp = ui.push_id(id_salt, |ui| ui.add(edit)).inner;
        if resp.changed() {
            changed = true;
        }
        let btn_lbl = if *reveal { "Hide" } else { "Show" };
        if ui.small_button(btn_lbl).clicked() {
            *reveal = !*reveal;
        }
    });
    changed
}

/// Formats a byte count into a human-friendly size string (`B`, `KB`, `MB`, `GB`).
pub fn format_bytes_human(bytes: u64) -> String {
    const KB: f64 = 1024.0;
    const MB: f64 = KB * 1024.0;
    const GB: f64 = MB * 1024.0;
    let b = bytes as f64;
    if b >= GB {
        format!("{:.2} GB", b / GB)
    } else if b >= MB {
        format!("{:.1} MB", b / MB)
    } else if b >= KB {
        format!("{:.1} KB", b / KB)
    } else {
        format!("{bytes} B")
    }
}

/// Renders a small monospaced info chip for diagnostic paths or short IDs.
pub(crate) fn path_readout_row(ui: &mut Ui, label: &str, path: &str, on_open: impl FnOnce()) {
    ui.horizontal(|ui| {
        ui.label(
            egui::RichText::new(label)
                .size(12.5)
                .color(COLOR_DISABLED_SLATE),
        );
        egui::Frame::NONE
            .fill(COLOR_INPUT_WELL)
            .stroke(egui::Stroke::new(1.0, COLOR_ROW_BORDER))
            .corner_radius(egui::CornerRadius::same(5))
            .inner_margin(egui::Margin::symmetric(8, 4))
            .show(ui, |ui| {
                ui.label(egui::RichText::new(path).monospace().size(11.5));
            });
        if ui.small_button("Open").clicked() {
            on_open();
        }
    });
}
