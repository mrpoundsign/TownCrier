//! Interactive Backup & Restore confirmation dialog matching Go `internal/ui/backup_dialog.go`.

use std::sync::Arc;

use egui::{RichText, Ui};
use tc_app::Session;
use tc_backup::Archive;
use tc_config::{
    apply_backup, summarize_backup, ImportOptions, IMPORT_MODE_FULL_RESTORE,
    IMPORT_MODE_SELECTIVE_MERGE,
};
use tc_ui_kit::{
    callout_banner, primary_button, subtle_divider, BadgeTone, UiContext, UiEvent,
    COLOR_DISABLED_SLATE, COLOR_SLATE_MUTED,
};

/// State for the interactive Backup Import & Selective Merge modal.
pub struct BackupImportDialog {
    open: bool,
    source_name: String,
    archive: Option<Archive>,
    include_config: bool,
    restore_db: bool,
    mode: String,
    include_viewers: bool,
    include_blocked_and_bots: bool,
    include_rules_and_platforms: bool,
    include_live_logs: bool,
    include_translation: bool,
    preserve_machine_paths: bool,
    last_error: Option<String>,
}

impl Default for BackupImportDialog {
    fn default() -> Self {
        Self::new()
    }
}

impl BackupImportDialog {
    pub fn new() -> Self {
        Self {
            open: false,
            source_name: String::new(),
            archive: None,
            include_config: true,
            restore_db: false,
            mode: IMPORT_MODE_SELECTIVE_MERGE.into(),
            include_viewers: true,
            include_blocked_and_bots: true,
            include_rules_and_platforms: true,
            include_live_logs: true,
            include_translation: true,
            preserve_machine_paths: true,
            last_error: None,
        }
    }

    /// Opens the dialog populated with a parsed [`Archive`].
    pub fn open_archive(&mut self, source_name: impl Into<String>, archive: Archive) {
        self.include_config = archive.bundle.is_some();
        self.restore_db = !archive.database_bytes.is_empty();
        self.source_name = source_name.into();
        self.archive = Some(archive);
        self.mode = IMPORT_MODE_SELECTIVE_MERGE.into();
        self.include_viewers = true;
        self.include_blocked_and_bots = true;
        self.include_rules_and_platforms = true;
        self.include_live_logs = true;
        self.include_translation = true;
        self.preserve_machine_paths = true;
        self.last_error = None;
        self.open = true;
    }

    pub fn close(&mut self) {
        self.open = false;
        self.archive = None;
        self.last_error = None;
    }

    pub fn is_open(&self) -> bool {
        self.open
    }

    pub fn set_mode(&mut self, mode: &str) {
        self.mode = if mode == IMPORT_MODE_FULL_RESTORE {
            IMPORT_MODE_FULL_RESTORE.into()
        } else {
            IMPORT_MODE_SELECTIVE_MERGE.into()
        };
    }

    /// Builds [`ImportOptions`] from the current dialog selections.
    pub fn options(&self) -> ImportOptions {
        ImportOptions {
            mode: self.mode.clone(),
            include_viewers: self.include_viewers,
            include_blocked_words_and_bots: self.include_blocked_and_bots,
            include_chat_rules_and_platforms: self.include_rules_and_platforms,
            include_live_logs: self.include_live_logs,
            include_translation: self.include_translation,
            preserve_machine_paths: self.preserve_machine_paths,
        }
    }

    /// Applies the selected backup configuration and optional SQLite database restore to `session`.
    pub fn apply_to_session(&mut self, session: &Arc<Session>) -> Result<String, String> {
        let Some(archive) = self.archive.as_ref() else {
            return Err("No backup archive loaded".into());
        };
        let import_cfg = archive.bundle.is_some() && self.include_config;
        let restore_db = !archive.database_bytes.is_empty() && self.restore_db;
        if !import_cfg && !restore_db {
            return Err(
                "Select at least one item (Configuration or Event Log Database) to import".into(),
            );
        }

        let mut summary_msg = String::new();
        if import_cfg {
            let bundle = archive.bundle.as_ref().unwrap();
            let cur = session.config();
            let applied = apply_backup(&cur, bundle, &self.options())
                .map_err(|e| format!("apply backup: {e}"))?;
            let viewers = applied.viewers.len();
            let blocked = applied.safety.blocked_words.len();
            let bots = applied.bots.custom_bots.len();
            session.update_config(|c| {
                *c = applied;
            })?;
            summary_msg = format!(
                "Imported configuration ({viewers} chatter profiles, {blocked} blocked words, {bots} custom bots)"
            );
        }

        if restore_db {
            if let Some(elog) = session.event_logger() {
                elog.restore_from_bytes(&archive.database_bytes)
                    .map_err(|e| format!("restore event log database: {e}"))?;
                if summary_msg.is_empty() {
                    summary_msg = "Event Log database restored from backup.".into();
                } else {
                    summary_msg.push_str(" + Event Log database restored.");
                }
            } else {
                summary_msg.push_str(" (Event Log database inactive in this session.)");
            }
        }

        Ok(summary_msg)
    }

    /// Renders the interactive import dialog when open.
    pub fn ui(&mut self, egui_ctx: &egui::Context, ctx: &mut UiContext) {
        if !self.open {
            return;
        }
        let Some(archive) = self.archive.as_ref() else {
            self.open = false;
            return;
        };

        let has_cfg = archive.bundle.is_some();
        let has_db = !archive.database_bytes.is_empty();
        let db_kb = (archive.database_bytes.len() / 1024).max(1);
        let sum = archive.bundle.as_ref().map(summarize_backup);

        let mut close_now = false;
        let mut do_apply = false;

        egui::Window::new("Import TownCrier Backup")
            .id(egui::Id::unique("tc_backup_import_dialog"))
            .collapsible(false)
            .resizable(false)
            .anchor(egui::Align2::CENTER_CENTER, egui::Vec2::ZERO)
            .default_width(520.0)
            .show(egui_ctx, |ui: &mut Ui| {
                ui.label(
                    RichText::new(format!("File: {}", self.source_name))
                        .strong()
                        .color(COLOR_SLATE_MUTED),
                );
                if let Some(ref s) = sum {
                    ui.label(
                        RichText::new(format!(
                            "Version: {} (schema v{}) • {} chatter overrides • {} blocked words • {} custom bots • {} Live Log presets",
                            if s.app_version.is_empty() { "unknown" } else { &s.app_version },
                            s.schema_version,
                            s.viewer_count,
                            s.blocked_word_count,
                            s.custom_bot_count,
                            s.live_log_preset_count
                        ))
                        .size(12.0)
                        .color(COLOR_DISABLED_SLATE),
                    );
                }
                subtle_divider(ui);
                ui.add_space(4.0);

                if has_cfg {
                    if has_db {
                        ui.checkbox(
                            &mut self.include_config,
                            "Import Configuration & Chatter Profiles",
                        );
                    }
                    ui.add_enabled_ui(self.include_config, |ui| {
                        ui.horizontal(|ui| {
                            ui.label("Mode:");
                            ui.selectable_value(
                                &mut self.mode,
                                IMPORT_MODE_SELECTIVE_MERGE.into(),
                                "Selective Merge (Recommended)",
                            );
                            ui.selectable_value(
                                &mut self.mode,
                                IMPORT_MODE_FULL_RESTORE.into(),
                                "Full Restore",
                            );
                        });
                        if self.mode == IMPORT_MODE_SELECTIVE_MERGE {
                            ui.checkbox(
                                &mut self.include_viewers,
                                "Chatter Voice & Speed Overrides",
                            );
                            ui.checkbox(
                                &mut self.include_blocked_and_bots,
                                "Blocked Words & Custom Bot Lists",
                            );
                            ui.checkbox(
                                &mut self.include_rules_and_platforms,
                                "Global Chat Rules & Platform Templates",
                            );
                            ui.checkbox(&mut self.include_live_logs, "Live Log Filter Presets");
                            ui.checkbox(
                                &mut self.include_translation,
                                "Translation Preferences (preserves local API keys)",
                            );
                        }
                        ui.checkbox(
                            &mut self.preserve_machine_paths,
                            "Preserve this PC's audio device, hardware preset & local paths",
                        );
                    });
                }

                if has_db {
                    subtle_divider(ui);
                    ui.checkbox(
                        &mut self.restore_db,
                        format!(
                            "Restore Event Log SQLite Database (events.db • ~{db_kb} KB — backs up current DB first)"
                        ),
                    );
                }

                ui.add_space(6.0);
                callout_banner(
                    ui,
                    "Secrets Notice: OAuth tokens and API keys in Windows Credential Manager are never exported or overwritten by backups.",
                    BadgeTone::Sky,
                );

                if let Some(err) = &self.last_error {
                    callout_banner(ui, err, BadgeTone::Rose);
                }

                ui.add_space(8.0);
                ui.horizontal(|ui| {
                    if ui.button("Cancel").clicked() {
                        close_now = true;
                    }
                    if primary_button(ui, "Import & Apply Backup").clicked() {
                        do_apply = true;
                    }
                });
            });

        if do_apply {
            let sess = Arc::clone(&ctx.session);
            match self.apply_to_session(&sess) {
                Ok(msg) => {
                    ctx.toast_success(msg);
                    ctx.emit(UiEvent::ConfigChanged);
                    self.close();
                }
                Err(err) => {
                    self.last_error = Some(err.clone());
                    ctx.toast_error(err);
                }
            }
        } else if close_now {
            self.close();
        }
    }
}
