//! Interactive Streamer.bot `.sb` / JSON import preview dialog backed by `tc_compat_streamerbot`.

use std::collections::{BTreeSet, HashSet};

use egui::{Align2, RichText, ScrollArea, Vec2, Window};
use tc_compat_streamerbot::{
    apply_selection, decode_string, map_package, ApplySummary, ImportSelection, MapOptions,
    MappingResult, SupportStatus,
};
use tc_config::BotAutomationConfig;
use tc_ui_kit::{
    badge_pill_small, callout_banner, empty_state, metric_tile, primary_button, row_card,
    BadgeTone, UiContext, COLOR_DISABLED_SLATE,
};

/// State for the Streamer.bot export importer modal.
#[derive(Debug, Clone)]
pub struct SbImportDialogState {
    pub open: bool,
    pub paste_text: String,
    pub error_msg: Option<String>,
    pub result: Option<MappingResult>,
    pub selected_actions: BTreeSet<usize>,
    pub include_standalone_commands: bool,
    pub include_standalone_timers: bool,
    pub enable_imported_commands: bool,
    pub enable_bot_engine: bool,
    pub last_summary: Option<ApplySummary>,
}

impl Default for SbImportDialogState {
    fn default() -> Self {
        Self {
            open: false,
            paste_text: String::new(),
            error_msg: None,
            result: None,
            selected_actions: BTreeSet::new(),
            include_standalone_commands: true,
            include_standalone_timers: true,
            enable_imported_commands: false,
            enable_bot_engine: false,
            last_summary: None,
        }
    }
}

impl SbImportDialogState {
    /// Decodes a raw Streamer.bot `.sb` / `SBAE` / `SBE1` / `NS4E` / Base64 / Gzip / JSON string
    /// and populates the preview list without modifying config.
    pub fn load_payload(&mut self, raw: &str, csharp_plugin_uuid: &str) -> Result<(), String> {
        let pkg = match decode_string(raw) {
            Ok(p) => p,
            Err(e) => {
                self.result = None;
                self.selected_actions.clear();
                self.error_msg = Some(e.to_string());
                return Err(e.to_string());
            }
        };

        self.error_msg = None;
        let opts = MapOptions {
            csharp_plugin_uuid: csharp_plugin_uuid.to_string(),
        };
        let mapped = map_package(&pkg, &opts);
        self.selected_actions.clear();
        for (i, item) in mapped.actions.iter().enumerate() {
            if matches!(
                item.status,
                SupportStatus::Supported | SupportStatus::Partial
            ) {
                self.selected_actions.insert(i);
            }
        }
        self.include_standalone_commands = !mapped.standalone_commands.is_empty();
        self.include_standalone_timers = !mapped.standalone_timers.is_empty();
        self.result = Some(mapped);
        Ok(())
    }

    /// Returns count of currently selected actions plus standalone commands/timers.
    pub fn selected_count(&self) -> usize {
        let Some(ref res) = self.result else {
            return 0;
        };
        let mut count = self.selected_actions.len();
        if self.include_standalone_commands {
            count += res.standalone_commands.len();
        }
        if self.include_standalone_timers {
            count += res.standalone_timers.len();
        }
        count
    }

    /// Commits selected entities into `cfg` using `tc_compat_streamerbot::apply_selection`.
    pub fn apply_to_config(
        &mut self,
        cfg: &mut BotAutomationConfig,
    ) -> Result<ApplySummary, String> {
        let Some(ref res) = self.result else {
            return Err("Load a Streamer.bot export before importing.".to_string());
        };
        if self.selected_count() == 0 {
            return Err("Select at least one action, command, or timer to import.".to_string());
        }
        let selected_set: HashSet<usize> = self.selected_actions.iter().copied().collect();
        let sel = ImportSelection {
            selected_action_indices: Some(selected_set),
            include_standalone_commands: self.include_standalone_commands,
            include_standalone_timers: self.include_standalone_timers,
            enable_imported_commands: self.enable_imported_commands,
            enable_bot_engine: self.enable_bot_engine,
        };
        let summary = apply_selection(cfg, res, &sel);
        self.last_summary = Some(summary.clone());
        self.open = false;
        Ok(summary)
    }

    /// Renders the modal dialog. Returns `true` if items were imported into `cfg`.
    pub fn ui(
        &mut self,
        egui_ctx: &egui::Context,
        ui_ctx: &mut UiContext,
        cfg: &mut BotAutomationConfig,
    ) -> bool {
        if !self.open {
            return false;
        }

        let mut open = self.open;
        let mut imported = false;
        let csharp_uuid = ui_ctx.session.csharp_sidecar_plugin_uuid();

        Window::new("Import Streamer.bot Export (.sb / JSON)")
            .open(&mut open)
            .anchor(Align2::CENTER_CENTER, Vec2::ZERO)
            .default_size(Vec2::new(760.0, 580.0))
            .resizable(true)
            .collapsible(false)
            .show(egui_ctx, |ui| {
                ui.label(
                    RichText::new(
                        "Choose a .sb / .json export file or paste a Streamer.bot string (SBAE / SBE1 / NS4E / Base64 / JSON).",
                    )
                    .size(12.0)
                    .color(COLOR_DISABLED_SLATE),
                );
                ui.add_space(6.0);

                ui.horizontal(|ui| {
                    if ui.button("Open .sb / .json File...").clicked() {
                        if let Some(path) = ui_ctx
                            .dialogs
                            .pick_file("Select Streamer.bot Export", &["sb", "json", "txt"])
                        {
                            match std::fs::read_to_string(&path) {
                                Ok(raw) => {
                                    self.paste_text = raw.clone();
                                    let _ = self.load_payload(&raw, &csharp_uuid);
                                }
                                Err(e) => {
                                    self.error_msg = Some(format!("Failed to read file: {e}"));
                                }
                            }
                        }
                    }
                    if primary_button(ui, "Parse & Preview").clicked() {
                        let raw = self.paste_text.clone();
                        let _ = self.load_payload(&raw, &csharp_uuid);
                    }
                    if ui.button("Clear").clicked() {
                        self.paste_text.clear();
                        self.result = None;
                        self.selected_actions.clear();
                        self.error_msg = None;
                    }
                });

                ui.add_space(4.0);
                ui.add(
                    egui::TextEdit::multiline(&mut self.paste_text)
                        .desired_rows(4)
                        .desired_width(ui.available_width())
                        .hint_text("Paste SBAE / SBE1 / NS4E / Base64 / raw JSON export here..."),
                );

                if let Some(ref err) = self.error_msg {
                    ui.add_space(4.0);
                    callout_banner(ui, err, BadgeTone::Rose);
                }

                ui.separator();

                if let Some(res) = self.result.clone() {
                    ui.horizontal_wrapped(|ui| {
                        metric_tile(
                            ui,
                            "Actions",
                            &res.summary.total_actions.to_string(),
                            BadgeTone::Sky,
                        );
                        metric_tile(
                            ui,
                            "Supported",
                            &res.summary.supported_actions.to_string(),
                            BadgeTone::Emerald,
                        );
                        metric_tile(
                            ui,
                            "Partial",
                            &res.summary.partial_actions.to_string(),
                            BadgeTone::Amber,
                        );
                        metric_tile(
                            ui,
                            "Unsupported",
                            &res.summary.unsupported_actions.to_string(),
                            BadgeTone::Rose,
                        );
                        metric_tile(
                            ui,
                            "C# Scripts",
                            &res.summary.total_csharp_scripts.to_string(),
                            BadgeTone::Purple,
                        );
                    });

                    ui.add_space(6.0);
                    ui.horizontal(|ui| {
                        if ui.small_button("Select Supported").clicked() {
                            self.selected_actions.clear();
                            for (i, item) in res.actions.iter().enumerate() {
                                if matches!(
                                    item.status,
                                    SupportStatus::Supported | SupportStatus::Partial
                                ) {
                                    self.selected_actions.insert(i);
                                }
                            }
                        }
                        if ui.small_button("Select All").clicked() {
                            self.selected_actions = (0..res.actions.len()).collect();
                        }
                        if ui.small_button("Select None").clicked() {
                            self.selected_actions.clear();
                        }
                        if !res.standalone_commands.is_empty() {
                            ui.checkbox(
                                &mut self.include_standalone_commands,
                                format!("Standalone Commands ({})", res.standalone_commands.len()),
                            );
                        }
                        if !res.standalone_timers.is_empty() {
                            ui.checkbox(
                                &mut self.include_standalone_timers,
                                format!("Standalone Timers ({})", res.standalone_timers.len()),
                            );
                        }
                    });

                    ui.add_space(4.0);
                    ScrollArea::vertical()
                        .max_height(240.0)
                        .auto_shrink([false, false])
                        .show(ui, |ui| {
                            for (i, item) in res.actions.iter().enumerate() {
                                let mut checked = self.selected_actions.contains(&i);
                                row_card(ui, |ui| {
                                    ui.horizontal(|ui| {
                                        if ui.checkbox(&mut checked, "").changed() {
                                            if checked {
                                                self.selected_actions.insert(i);
                                            } else {
                                                self.selected_actions.remove(&i);
                                            }
                                        }
                                        let (lbl, tone) = support_status_badge(item.status);
                                        badge_pill_small(ui, lbl, tone);
                                        ui.label(RichText::new(&item.name).strong().size(12.5));
                                        if !item.group.is_empty() {
                                            badge_pill_small(ui, &item.group, BadgeTone::Slate);
                                        }
                                        ui.label(
                                            RichText::new(format!(
                                                "{} step(s)",
                                                item.action.sub_actions.len()
                                            ))
                                            .size(11.0)
                                            .color(COLOR_DISABLED_SLATE),
                                        );
                                    });
                                    for note in item.notes.iter().take(2) {
                                        ui.label(
                                            RichText::new(format!("• {note}"))
                                                .size(11.0)
                                                .color(COLOR_DISABLED_SLATE),
                                        );
                                    }
                                });
                                ui.add_space(3.0);
                            }
                        });

                    ui.separator();
                    ui.horizontal(|ui| {
                        ui.checkbox(&mut self.enable_imported_commands, "Enable imported commands");
                        ui.checkbox(&mut self.enable_bot_engine, "Enable Bot Engine on import");
                        ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                            let count = self.selected_count();
                            let can_import = count > 0;
                            if ui
                                .add_enabled(
                                    can_import,
                                    egui::Button::new(format!("Import {count} Selected")),
                                )
                                .clicked()
                            {
                                match self.apply_to_config(cfg) {
                                    Ok(summary) => {
                                        imported = true;
                                        ui_ctx.toast_success(format!(
                                            "Imported {} action(s), {} command(s), {} trigger(s), {} timer(s).",
                                            summary.actions_added,
                                            summary.commands_added,
                                            summary.triggers_added,
                                            summary.timers_added
                                        ));
                                    }
                                    Err(e) => {
                                        self.error_msg = Some(e);
                                    }
                                }
                            }
                            if ui.button("Cancel").clicked() {
                                self.open = false;
                            }
                        });
                    });
                } else {
                    empty_state(
                        ui,
                        "No export loaded",
                        "Paste a Streamer.bot export string or open a .sb / .json file, then click Parse & Preview.",
                    );
                }
            });

        self.open = open;
        imported
    }
}

pub fn support_status_badge(status: SupportStatus) -> (&'static str, BadgeTone) {
    match status {
        SupportStatus::Supported => ("Supported", BadgeTone::Emerald),
        SupportStatus::Partial => ("Partial", BadgeTone::Amber),
        SupportStatus::Unsupported => ("Unsupported", BadgeTone::Rose),
        SupportStatus::CSharp => ("C# Sidecar", BadgeTone::Purple),
    }
}
