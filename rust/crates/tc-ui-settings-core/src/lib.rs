//! Core TownCrier Settings views (`General`, `TTS`, `Audio`, `Translation`,
//! `Rules & Safety`, `Remote`, `Logs & Backups`, and `About`) plus supporting
//! modals (`ModelDownloadModal`, `BackupImportDialog`, `UpdateDialog`).

#![forbid(unsafe_code)]

pub mod about;
pub mod audio;
pub mod backup_dialog;
pub mod common;
pub mod general;
pub mod logs_backups;
pub mod remote;
pub mod rules_safety;
pub mod translation;
pub mod tts;

pub use about::{
    check_latest_github_release, is_newer_version, sanitize_release_notes, AboutSettingsView,
    UpdateDialog,
};
pub use audio::AudioSettingsView;
pub use backup_dialog::BackupImportDialog;
pub use common::{
    format_bytes_human, APP_DOCS_URL, APP_LICENSE, APP_RELEASES_URL, APP_REPOSITORY_URL,
    APP_VERSION,
};
pub use general::GeneralSettingsView;
pub use logs_backups::LogsBackupsSettingsView;
pub use remote::RemoteSettingsView;
pub use rules_safety::{PronunciationRule, RulesSafetySettingsView};
pub use translation::TranslationSettingsView;
pub use tts::{ModelDownloadModal, TtsSettingsView};

#[cfg(test)]
mod tests;
