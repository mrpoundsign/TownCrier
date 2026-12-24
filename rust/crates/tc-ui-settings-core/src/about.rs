//! About settings view and [`UpdateDialog`] with sanitized release notes.

use std::sync::Arc;
use std::time::Duration;

use egui::{RichText, Ui};
use parking_lot::Mutex;
use serde::Deserialize;
use tc_app::Session;
use tc_ui_kit::{
    badge_pill, callout_banner, open_external_url, open_local_path, primary_button, section_card,
    section_card_with_header_right, subtle_divider, BadgeTone, UiContext, UiEvent,
    COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
};

use crate::common::{
    path_readout_row, APP_DOCS_URL, APP_LICENSE, APP_RELEASES_URL, APP_REPOSITORY_URL, APP_VERSION,
};

/// Strips Markdown image links, HTML `<img>` tags, and image-bearing pipe table rows
/// so release notes render cleanly inside [`UpdateDialog`].
pub fn sanitize_release_notes(markdown: &str) -> String {
    let normalized = markdown.replace("\r\n", "\n");
    let lines: Vec<&str> = normalized.lines().collect();
    let mut out = Vec::with_capacity(lines.len());
    let mut i = 0;

    while i < lines.len() {
        let trimmed = lines[i].trim();
        let is_pipe_table =
            trimmed.len() >= 2 && trimmed.starts_with('|') && trimmed.ends_with('|');
        if is_pipe_table {
            let start = i;
            let mut has_img = false;
            while i < lines.len() {
                let t = lines[i].trim();
                if t.len() >= 2 && t.starts_with('|') && t.ends_with('|') {
                    if t.contains("![") || t.to_ascii_lowercase().contains("<img") {
                        has_img = true;
                    }
                    i += 1;
                } else {
                    break;
                }
            }
            if !has_img {
                for line in &lines[start..i] {
                    out.push(strip_inline_images(line));
                }
            }
            continue;
        }
        out.push(strip_inline_images(lines[i]));
        i += 1;
    }

    let mut result = String::new();
    let mut blank_run = 0;
    for line in out {
        if line.trim().is_empty() {
            blank_run += 1;
            if blank_run <= 1 {
                result.push('\n');
            }
        } else {
            blank_run = 0;
            result.push_str(&line);
            result.push('\n');
        }
    }
    result.trim().to_string()
}

fn strip_inline_images(line: &str) -> String {
    let mut s = line.to_string();
    // Strip markdown images ![alt](url)
    while let Some(start) = s.find("![") {
        let after_alt = match s[start..].find("](") {
            Some(off) => start + off + 2,
            None => break,
        };
        let end = match s[after_alt..].find(')') {
            Some(off) => after_alt + off + 1,
            None => break,
        };
        s.replace_range(start..end, "");
    }
    // Strip <img ...> tags
    loop {
        let lower = s.to_ascii_lowercase();
        let Some(start) = lower.find("<img") else {
            break;
        };
        let Some(rel_end) = lower[start..].find('>') else {
            break;
        };
        s.replace_range(start..start + rel_end + 1, "");
    }
    s.trim_end().to_string()
}

/// Modal dialog displayed when a newer TownCrier release is available.
#[derive(Debug, Clone, Default)]
pub struct UpdateDialog {
    is_open: bool,
    tag: String,
    body: String,
    url: String,
}

impl UpdateDialog {
    pub fn new() -> Self {
        Self::default()
    }

    /// Opens the update dialog with sanitized release notes for `tag`.
    pub fn open(
        &mut self,
        tag: impl Into<String>,
        body: impl Into<String>,
        url: impl Into<String>,
    ) {
        self.tag = tag.into();
        self.body = sanitize_release_notes(&body.into());
        self.url = url.into();
        self.is_open = true;
    }

    pub fn close(&mut self) {
        self.is_open = false;
    }

    pub fn is_open(&self) -> bool {
        self.is_open
    }

    pub fn tag(&self) -> &str {
        &self.tag
    }

    pub fn body(&self) -> &str {
        &self.body
    }

    pub fn url(&self) -> &str {
        &self.url
    }

    /// Renders the Update Available dialog window when open.
    pub fn ui(&mut self, egui_ctx: &egui::Context, ctx: &mut UiContext) {
        if !self.is_open {
            return;
        }
        let mut close_now = false;
        let mut skip_version = false;
        let open_url = self.url.clone();
        let tag = self.tag.clone();

        egui::Window::new(format!("Update Available — {tag}"))
            .id(egui::Id::unique("tc_update_dialog"))
            .collapsible(false)
            .resizable(true)
            .anchor(egui::Align2::CENTER_CENTER, egui::Vec2::ZERO)
            .default_width(520.0)
            .show(egui_ctx, |ui| {
                ui.label(
                    RichText::new(format!(
                        "TownCrier {tag} is available (installed: {APP_VERSION})."
                    ))
                    .size(14.0)
                    .strong(),
                );
                ui.add_space(6.0);
                egui::ScrollArea::vertical()
                    .max_height(260.0)
                    .show(ui, |ui| {
                        ui.label(
                            RichText::new(&self.body)
                                .size(12.5)
                                .color(COLOR_SLATE_MUTED),
                        );
                    });
                subtle_divider(ui);
                ui.add_space(4.0);
                ui.horizontal(|ui| {
                    if primary_button(ui, "Open Release Page").clicked() {
                        let target = if open_url.trim().is_empty() {
                            APP_RELEASES_URL
                        } else {
                            open_url.as_str()
                        };
                        if let Err(err) = open_external_url(target) {
                            ctx.toast_error(format!("Failed to open browser: {err}"));
                        }
                    }
                    if ui.button("Skip This Version").clicked() {
                        skip_version = true;
                        close_now = true;
                    }
                    if ui.button("Remind Me Later").clicked() {
                        close_now = true;
                    }
                });
            });

        if skip_version {
            let ver = tag.clone();
            let _ = ctx.session.update_config(|c| {
                c.update.skipped_version = ver;
            });
            ctx.toast_info(format!("Skipped update {tag}"));
        }
        if close_now {
            self.close();
        }
    }
}

const GITHUB_LATEST_RELEASE_API: &str =
    "https://api.github.com/repos/mrpoundsign/TownCrier/releases/latest";

#[derive(Debug, Deserialize)]
struct GitHubRelease {
    #[serde(default)]
    tag_name: String,
    #[serde(default)]
    body: String,
    #[serde(default)]
    html_url: String,
}

fn parse_semver_core(raw: &str) -> Option<([u64; 3], bool)> {
    let clean = raw.trim().trim_start_matches(['v', 'V']);
    if clean.is_empty() {
        return None;
    }
    let (core, pre) = match clean.split_once('-') {
        Some((c, p)) => (c, !p.trim().is_empty()),
        None => (clean, false),
    };
    let core = core.split_once('+').map(|(c, _)| c).unwrap_or(core);
    let mut parts = [0u64; 3];
    for (idx, seg) in core.split('.').take(3).enumerate() {
        parts[idx] = seg.parse::<u64>().ok()?;
    }
    Some((parts, pre))
}

/// Returns `true` if `latest` represents a newer release version than `current`.
pub fn is_newer_version(latest: &str, current: &str) -> bool {
    let Some((lat, lat_pre)) = parse_semver_core(latest) else {
        return false;
    };
    let Some((cur, cur_pre)) = parse_semver_core(current) else {
        return false;
    };
    if lat != cur {
        return lat > cur;
    }
    // Same core version: stable release is newer than a pre-release.
    !lat_pre && cur_pre
}

/// Queries GitHub Releases for the latest TownCrier release.
///
/// Returns `Ok(Some((tag, body, html_url)))` when a newer version is available,
/// or `Ok(None)` when already up to date.
pub async fn check_latest_github_release() -> Result<Option<(String, String, String)>, String> {
    let client = reqwest::Client::builder()
        .timeout(Duration::from_secs(10))
        .user_agent("TownCrier-rs")
        .build()
        .map_err(|e| format!("create HTTP client: {e}"))?;
    let resp = client
        .get(GITHUB_LATEST_RELEASE_API)
        .header(reqwest::header::ACCEPT, "application/vnd.github+json")
        .send()
        .await
        .map_err(|e| format!("contact GitHub Releases: {e}"))?;
    if !resp.status().is_success() {
        return Err(format!("GitHub Releases returned HTTP {}", resp.status()));
    }
    let rel: GitHubRelease = resp
        .json()
        .await
        .map_err(|e| format!("parse release metadata: {e}"))?;
    if rel.tag_name.trim().is_empty() {
        return Ok(None);
    }
    if is_newer_version(&rel.tag_name, APP_VERSION) {
        let url = if rel.html_url.trim().is_empty() {
            APP_RELEASES_URL.to_string()
        } else {
            rel.html_url
        };
        Ok(Some((rel.tag_name, rel.body, url)))
    } else {
        Ok(None)
    }
}

/// About, licensing, links, diagnostic paths, and update checker view.
pub struct AboutSettingsView {
    session: Arc<Session>,
    check_on_startup: bool,
    checking: bool,
    update_status: Option<String>,
    pending_status: Arc<Mutex<Option<(bool, String)>>>,
    pub update_dialog: UpdateDialog,
}

impl AboutSettingsView {
    /// Creates a new [`AboutSettingsView`] initialized from `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            check_on_startup: true,
            checking: false,
            update_status: None,
            pending_status: Arc::new(Mutex::new(None)),
            update_dialog: UpdateDialog::new(),
        };
        view.sync_from_config();
        view
    }

    /// Reloads update preferences from `session.config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.check_on_startup = cfg.update.check_on_startup;
    }

    /// Handles reactive UI events (including [`UiEvent::UpdateAvailable`]).
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::ConfigChanged => self.sync_from_config(),
            UiEvent::UpdateAvailable { tag, body, url } => {
                self.update_status = Some(format!("Update available: {tag}"));
                self.update_dialog
                    .open(tag.clone(), body.clone(), url.clone());
            }
            _ => {}
        }
    }

    /// Renders the About settings view and active [`UpdateDialog`].
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        if let Some((is_err, msg)) = self.pending_status.lock().take() {
            self.checking = false;
            self.update_status = Some(msg.clone());
            if is_err {
                ctx.toast_error(msg);
            } else {
                ctx.toast_info(msg);
            }
        }
        self.update_dialog.ui(ui.ctx(), ctx);

        egui::ScrollArea::vertical()
            .id_salt("settings_about_scroll")
            .show(ui, |ui| {
                // 1. Version & License
                section_card_with_header_right(
                    ui,
                    "TownCrier",
                    "Open-source local neural TTS & livestream automation studio",
                    |ui| {
                        badge_pill(ui, APP_VERSION, BadgeTone::Sky);
                    },
                    |ui| {
                        ui.label(
                            RichText::new(format!("License: {APP_LICENSE}"))
                                .size(13.0)
                                .color(COLOR_SLATE_MUTED),
                        );
                        ui.add_space(6.0);
                        ui.horizontal(|ui| {
                            if ui.button("GitHub Repository").clicked() {
                                if let Err(err) = open_external_url(APP_REPOSITORY_URL) {
                                    ctx.toast_error(err);
                                }
                            }
                            if ui.button("Releases").clicked() {
                                if let Err(err) = open_external_url(APP_RELEASES_URL) {
                                    ctx.toast_error(err);
                                }
                            }
                            if ui.button("Documentation").clicked() {
                                if let Err(err) = open_external_url(APP_DOCS_URL) {
                                    ctx.toast_error(err);
                                }
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 2. Updates
                section_card(
                    ui,
                    "Software Updates",
                    "Check GitHub Releases for newer TownCrier versions",
                    |ui| {
                        ui.horizontal(|ui| {
                            let mut check = self.check_on_startup;
                            if ui
                                .checkbox(&mut check, "Check for updates on startup")
                                .changed()
                            {
                                self.check_on_startup = check;
                                let _ = self.session.update_config(|c| {
                                    c.update.check_on_startup = check;
                                });
                            }
                        });
                        ui.add_space(4.0);
                        ui.horizontal(|ui| {
                            let btn_lbl = if self.checking {
                                "Checking..."
                            } else {
                                "Check for Updates"
                            };
                            if ui
                                .add_enabled(!self.checking, egui::Button::new(btn_lbl))
                                .clicked()
                            {
                                if cfg!(test) || ctx.demo_mode {
                                    self.update_status = Some(format!(
                                        "TownCrier {APP_VERSION} — check GitHub Releases for updates."
                                    ));
                                    ctx.toast_info("Checked update status");
                                } else {
                                    self.checking = true;
                                    self.update_status =
                                        Some("Checking GitHub Releases...".into());
                                    let status_box = Arc::clone(&self.pending_status);
                                    let bus = ctx.bus.clone();
                                    ctx.spawn(async move {
                                        match check_latest_github_release().await {
                                            Ok(Some((tag, body, url))) => {
                                                *status_box.lock() = Some((
                                                    false,
                                                    format!("Update available: {tag}"),
                                                ));
                                                bus.send(UiEvent::UpdateAvailable {
                                                    tag,
                                                    body,
                                                    url,
                                                });
                                            }
                                            Ok(None) => {
                                                *status_box.lock() = Some((
                                                    false,
                                                    format!("Up to date ({APP_VERSION})."),
                                                ));
                                            }
                                            Err(err) => {
                                                *status_box.lock() = Some((
                                                    true,
                                                    format!("Update check failed: {err}"),
                                                ));
                                            }
                                        }
                                    });
                                }
                            }
                            if let Some(st) = &self.update_status {
                                ui.label(
                                    RichText::new(st)
                                        .size(12.0)
                                        .color(COLOR_SKY_SOFT),
                                );
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 3. Diagnostic Paths
                section_card(
                    ui,
                    "Diagnostic Paths",
                    "Local configuration, logs, model weights, and database locations",
                    |ui| {
                        let cfg_loc = self.session.config_store().location();
                        let log_path = tc_logging::log_path().display().to_string();
                        let model_dir = tc_tts::default_model_dir().display().to_string();
                        let db_path = self.session.config().logging.db_path;
                        let db_display = if db_path.trim().is_empty() {
                            "(default events.db)".to_string()
                        } else {
                            db_path
                        };

                        path_readout_row(ui, "Config:", &cfg_loc, || {
                            let _ = open_local_path(&cfg_loc);
                        });
                        path_readout_row(ui, "Log File:", &log_path, || {
                            let _ = open_local_path(&log_path);
                        });
                        path_readout_row(ui, "Model Dir:", &model_dir, || {
                            let _ = open_local_path(&model_dir);
                        });
                        path_readout_row(ui, "Event DB:", &db_display, || {
                            let _ = open_local_path(&db_display);
                        });

                        ui.add_space(6.0);
                        callout_banner(
                            ui,
                            "Tip: When filing a bug report, attach a sanitized backup archive from Logs & Backups.",
                            BadgeTone::Slate,
                        );
                        let _ = COLOR_DISABLED_SLATE;
                    },
                );
            });
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn semver_comparison_handles_v_prefix_and_prerelease() {
        assert!(is_newer_version("v0.5.0", "v0.5.0-beta2"));
        assert!(is_newer_version("v0.5.1", "v0.5.0-beta2"));
        assert!(is_newer_version("0.6.0-alpha1", "v0.5.0"));
        assert!(!is_newer_version("v0.5.0-beta2", "v0.5.0-beta2"));
        assert!(!is_newer_version("v0.4.9", "v0.5.0"));
        assert!(!is_newer_version("not-a-version", "v0.5.0"));
    }
}
