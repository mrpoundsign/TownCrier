//! Event logging, retention, STT privacy toggle, and Backup & Restore Wizard view.

use std::fs::{self, File};
use std::path::Path;
use std::sync::Arc;

use chrono::Utc;
use egui::{RichText, Ui};
use tc_app::Session;
use tc_backup::{default_zip_filename, parse_archive_bytes, write_support_zip, WriteOptions};
use tc_ui_kit::{
    badge_pill_small, callout_banner, form_row, metric_tile, primary_button, section_card,
    section_card_with_header_right, subtle_divider, toggle_switch, BadgeTone, UiContext, UiEvent,
    COLOR_DISABLED_SLATE,
};

use crate::backup_dialog::BackupImportDialog;
use crate::common::{apply_config_update, format_bytes_human, APP_VERSION};

/// Event logging, retention policies, STT privacy, and backup/restore settings view.
pub struct LogsBackupsSettingsView {
    session: Arc<Session>,
    // Logging
    logging_enabled: bool,
    chat_retention_days: i32,
    event_retention_days: i32,
    log_stt: bool,
    log_stt_when_offline: bool,
    // Export options
    export_include_config: bool,
    export_include_db: bool,
    export_include_logs: bool,
    export_notes: String,
    // Interactive import modal
    pub import_dialog: BackupImportDialog,
    last_backup_message: Option<String>,
}

impl LogsBackupsSettingsView {
    /// Creates a new [`LogsBackupsSettingsView`] initialized from `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            logging_enabled: true,
            chat_retention_days: 30,
            event_retention_days: 90,
            log_stt: true,
            log_stt_when_offline: false,
            export_include_config: true,
            export_include_db: true,
            export_include_logs: false,
            export_notes: String::new(),
            import_dialog: BackupImportDialog::new(),
            last_backup_message: None,
        };
        view.sync_from_config();
        view
    }

    /// Reloads all widget state from `session.config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.logging_enabled = cfg.logging.enabled;
        self.chat_retention_days = cfg.logging.chat_retention_days.clamp(1, 3650);
        self.event_retention_days = cfg.logging.event_retention_days.clamp(1, 3650);
        self.log_stt = cfg.logging.effective_log_stt();
        self.log_stt_when_offline = cfg.logging.log_stt_when_offline;
    }

    /// Handles incoming reactive UI events.
    pub fn handle_event(&mut self, event: &UiEvent) {
        if matches!(event, UiEvent::ConfigChanged) {
            self.sync_from_config();
        }
    }

    /// Exports a `.json` config-only backup (with secrets scrubbed) to `path`.
    pub fn export_json_to(&mut self, path: &Path) -> Result<(), String> {
        let cfg = self.session.config();
        tc_config::write_backup_file(path, &cfg, APP_VERSION)
            .map_err(|e| format!("export JSON backup: {e}"))?;
        self.last_backup_message = Some(format!("Exported JSON backup to {}", path.display()));
        Ok(())
    }

    /// Exports a compressed `.zip` backup archive (config + optional DB/logs) to `path`.
    pub fn export_zip_to(&mut self, path: &Path) -> Result<Vec<String>, String> {
        if let Some(parent) = path.parent() {
            if !parent.as_os_str().is_empty() {
                fs::create_dir_all(parent).map_err(|e| format!("create directory: {e}"))?;
            }
        }
        let file = File::create(path).map_err(|e| format!("create zip file: {e}"))?;
        let cfg = self.session.config();
        let elog = self.session.event_logger();
        let opts = WriteOptions {
            include_config: self.export_include_config,
            include_database: self.export_include_db,
            include_logs: self.export_include_logs,
            user_notes: self.export_notes.clone(),
            log_file_path: None,
        };
        let included = write_support_zip(file, Some(&cfg), elog.as_deref(), APP_VERSION, &opts)
            .map_err(|e| format!("write backup zip: {e}"))?;
        self.last_backup_message = Some(format!(
            "Exported {} items to {}",
            included.len(),
            path.display()
        ));
        Ok(included)
    }

    /// Reads and parses a `.zip` or `.json` backup file and opens [`BackupImportDialog`].
    pub fn load_backup_for_import(&mut self, path: &Path) -> Result<(), String> {
        let bytes = fs::read(path).map_err(|e| format!("read backup file: {e}"))?;
        let archive =
            parse_archive_bytes(&bytes).map_err(|e| format!("parse backup archive: {e}"))?;
        let name = path
            .file_name()
            .map(|n| n.to_string_lossy().into_owned())
            .unwrap_or_else(|| path.display().to_string());
        self.import_dialog.open_archive(name, archive);
        Ok(())
    }

    /// Renders the Logs & Backups settings view plus active import dialog.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        self.import_dialog.ui(ui.ctx(), ctx);

        egui::ScrollArea::vertical()
            .id_salt("settings_logs_backups_scroll")
            .show(ui, |ui| {
                // 1. Event Logging & Retention
                let db_size = self
                    .session
                    .event_logger()
                    .map(|m| m.db_file_size())
                    .unwrap_or(0);
                let db_active = self.session.event_logger().is_some();

                section_card_with_header_right(
                    ui,
                    "Event & Chat Logging",
                    "Local SQLite session history, retention policy, and database size",
                    |ui| {
                        badge_pill_small(
                            ui,
                            if db_active {
                                "SQLite Active"
                            } else {
                                "Inactive"
                            },
                            if db_active {
                                BadgeTone::Emerald
                            } else {
                                BadgeTone::Slate
                            },
                        );
                    },
                    |ui| {
                        let mut changed = false;
                        form_row(ui, 210.0, "Enable Event Logging:", |ui| {
                            changed |= toggle_switch(ui, &mut self.logging_enabled).changed();
                        });
                        form_row(ui, 210.0, "Chat Retention (days):", |ui| {
                            changed |= ui
                                .add(
                                    egui::Slider::new(&mut self.chat_retention_days, 1..=365)
                                        .suffix("d"),
                                )
                                .changed();
                        });
                        form_row(ui, 210.0, "Stream Event Retention (days):", |ui| {
                            changed |= ui
                                .add(
                                    egui::Slider::new(&mut self.event_retention_days, 1..=730)
                                        .suffix("d"),
                                )
                                .changed();
                        });
                        if changed {
                            let en = self.logging_enabled;
                            let cr = self.chat_retention_days;
                            let er = self.event_retention_days;
                            apply_config_update(&self.session, ctx, "logging settings", |c| {
                                c.logging.enabled = en;
                                c.logging.chat_retention_days = cr;
                                c.logging.event_retention_days = er;
                            });
                        }

                        ui.add_space(6.0);
                        ui.horizontal(|ui| {
                            metric_tile(
                                ui,
                                "SQLite DB Size",
                                &format_bytes_human(db_size),
                                BadgeTone::Sky,
                            );
                            if let Some(elog) = self.session.event_logger() {
                                if ui.button("Prune Expired Rows").clicked() {
                                    match elog.prune_now() {
                                        Ok(n) => {
                                            ctx.toast_success(format!("Pruned {n} expired entries"))
                                        }
                                        Err(err) => ctx.toast_error(format!("Prune failed: {err}")),
                                    }
                                }
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 2. STT Logging Privacy
                section_card(
                    ui,
                    "STT Transcript Privacy",
                    "Control when recognized microphone speech is stored in the event log",
                    |ui| {
                        let mut changed = false;
                        form_row(ui, 210.0, "Log STT Transcripts:", |ui| {
                            changed |= toggle_switch(ui, &mut self.log_stt).changed();
                        });
                        form_row(ui, 210.0, "Log STT While Offline:", |ui| {
                            changed |= toggle_switch(ui, &mut self.log_stt_when_offline).changed();
                        });
                        if changed {
                            let ls = self.log_stt;
                            let lo = self.log_stt_when_offline;
                            apply_config_update(&self.session, ctx, "STT privacy", |c| {
                                c.logging.set_log_stt(ls);
                                c.logging.log_stt_when_offline = lo;
                            });
                        }
                        ui.label(
                            RichText::new("By default, mic transcripts are logged only while live.")
                                .size(11.5)
                                .color(COLOR_DISABLED_SLATE),
                        );
                    },
                );

                ui.add_space(10.0);

                // 3. Backup & Restore Wizard
                section_card(
                    ui,
                    "Backup & Restore Wizard",
                    "Export or import portable TownCrier configuration JSON or full .zip archives",
                    |ui| {
                        callout_banner(
                            ui,
                            "Secret Scrubbing Active: OAuth tokens, remote auth tokens, WebSocket tokens, and provider API keys are automatically stripped from all exported backups.",
                            BadgeTone::Emerald,
                        );
                        ui.add_space(6.0);
                        ui.horizontal(|ui| {
                            ui.checkbox(&mut self.export_include_config, "Include Config");
                            ui.checkbox(&mut self.export_include_db, "Include Event DB");
                            ui.checkbox(&mut self.export_include_logs, "Include App Logs");
                        });
                        form_row(ui, 160.0, "Support Notes:", |ui| {
                            ui.add(
                                egui::TextEdit::singleline(&mut self.export_notes)
                                    .hint_text("optional notes included in .zip archive")
                                    .desired_width(320.0),
                            );
                        });
                        subtle_divider(ui);
                        ui.add_space(4.0);
                        ui.horizontal(|ui| {
                            if primary_button(ui, "Export Backup (.zip)...").clicked() {
                                let default_name = default_zip_filename(Utc::now(), APP_VERSION);
                                if let Some(path) =
                                    ctx.dialogs
                                        .save_file("Export TownCrier Backup", &default_name, &["zip"])
                                {
                                    match self.export_zip_to(&path) {
                                        Ok(items) => ctx.toast_success(format!(
                                            "Exported backup archive ({} files)",
                                            items.len()
                                        )),
                                        Err(err) => ctx.toast_error(err),
                                    }
                                }
                            }
                            if ui.button("Export Config (.json)...").clicked() {
                                if let Some(path) = ctx.dialogs.save_file(
                                    "Export Config JSON",
                                    "towncrier-config-backup.json",
                                    &["json"],
                                ) {
                                    match self.export_json_to(&path) {
                                        Ok(()) => ctx.toast_success("Exported config JSON backup"),
                                        Err(err) => ctx.toast_error(err),
                                    }
                                }
                            }
                            if ui.button("Import Backup...").clicked() {
                                if let Some(path) = ctx.dialogs.pick_file(
                                    "Import TownCrier Backup",
                                    &["zip", "json"],
                                ) {
                                    if let Err(err) = self.load_backup_for_import(&path) {
                                        ctx.toast_error(err);
                                    }
                                }
                            }
                        });
                        if let Some(msg) = &self.last_backup_message {
                            ui.add_space(4.0);
                            ui.label(
                                RichText::new(msg)
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        }
                    },
                );
            });
    }
}
