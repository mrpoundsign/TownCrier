//! Ed25519-verified curated plugin catalog browser dialog with async loading,
//! search filtering, runtime badges, manual-to-curated migration confirmation, and error banners.
//!
//! Ported from Go `internal/ui/curated_plugins.go`.

use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;

use egui::{Align, CornerRadius, Frame, Layout, Margin, RichText, Stroke, Ui, Vec2};
use parking_lot::Mutex;
use tc_config::Config;
use tc_pluginhost::{curated_catalog, CuratedRelease, Manager as PluginManager, PluginStatus};
use tc_proto::plugin::v1 as pb;
use tc_ui_kit::{
    badge_pill, badge_pill_small, callout_banner, empty_state, open_external_url, primary_button,
    row_card, svg_icon, BadgeTone, SvgIcon, UiContext, COLOR_CARD_BORDER, COLOR_CHROME_WHITE,
    COLOR_DISABLED_SLATE, COLOR_OBSIDIAN_SLATE, COLOR_SKY_BLUE, COLOR_SLATE_MUTED,
    COLOR_SUBGROUP_SURFACE, COLOR_WARNING_AMBER,
};
use url::Url;

use crate::CURATED_NATIVE_SECURITY_NOTICE;

/// Injectable fetcher returning verified curated plugin releases (defaults to live GitHub catalog).
pub type CuratedCatalogFetcher = Arc<dyn Fn() -> Result<Vec<CuratedRelease>, String> + Send + Sync>;

/// Computed install/update button metadata for a curated catalog release.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CuratedActionState {
    pub action_title: &'static str,
    pub status_pill_text: Option<&'static str>,
    pub status_pill_tone: BadgeTone,
    pub high_importance: bool,
}

/// Returns the current host platform key matching `tc_pluginhost` curated entries.
pub fn current_platform_key() -> &'static str {
    match (std::env::consts::OS, std::env::consts::ARCH) {
        ("linux", "x86_64") => "linux/amd64",
        ("linux", "aarch64") => "linux/arm64",
        ("windows", "x86_64") => "windows/amd64",
        ("windows", "aarch64") => "windows/arm64",
        ("macos", "x86_64") => "darwin/amd64",
        ("macos", "aarch64") => "darwin/arm64",
        _ => "unknown/unknown",
    }
}

/// Validates that `raw` is a clean `https://` URL without embedded credentials.
pub fn is_valid_https_url(raw: &str) -> bool {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return false;
    }
    let Ok(parsed) = Url::parse(trimmed) else {
        return false;
    };
    parsed.scheme().eq_ignore_ascii_case("https")
        && parsed.host_str().is_some_and(|h| !h.is_empty())
        && parsed.username().is_empty()
        && parsed.password().is_none()
}

/// Determines the button label and status badge for a curated catalog entry relative to installed plugins.
pub fn curated_action_state(
    entry: &CuratedRelease,
    installed: &[PluginStatus],
    cfg: &Config,
) -> CuratedActionState {
    if entry.is_wasm() {
        for st in installed {
            if st.uuid == entry.uuid && st.runtime == pb::RuntimeKind::Wasm {
                if st.version != entry.version {
                    return CuratedActionState {
                        action_title: "Update",
                        status_pill_text: Some("Update Available"),
                        status_pill_tone: BadgeTone::Sky,
                        high_importance: true,
                    };
                }
                return CuratedActionState {
                    action_title: "Reinstall",
                    status_pill_text: Some("Installed"),
                    status_pill_tone: BadgeTone::Emerald,
                    high_importance: false,
                };
            }
        }
        return CuratedActionState {
            action_title: "Install",
            status_pill_text: None,
            status_pill_tone: BadgeTone::Slate,
            high_importance: true,
        };
    }

    if let Some(pin) = cfg.plugins.trusted_native.get(&entry.uuid) {
        if !pin.package_sha256.is_empty() {
            for st in installed {
                if st.uuid == entry.uuid && st.version != entry.version {
                    return CuratedActionState {
                        action_title: "Update",
                        status_pill_text: Some("Update Available"),
                        status_pill_tone: BadgeTone::Sky,
                        high_importance: true,
                    };
                }
            }
            return CuratedActionState {
                action_title: "Reinstall",
                status_pill_text: Some("Installed"),
                status_pill_tone: BadgeTone::Emerald,
                high_importance: false,
            };
        }
    }

    CuratedActionState {
        action_title: "Install",
        status_pill_text: None,
        status_pill_tone: BadgeTone::Slate,
        high_importance: true,
    }
}

#[derive(Debug, Clone)]
enum CatalogState {
    Idle,
    Loading,
    Loaded(Vec<CuratedRelease>),
    Error(String),
}

#[derive(Debug, Clone)]
struct PendingManualMigration {
    release: CuratedRelease,
    manual_path: String,
}

#[derive(Debug, Clone)]
enum InstallOutcome {
    ManualCheckDone {
        release: CuratedRelease,
        result: Result<String, String>,
    },
    InstallDone {
        release: CuratedRelease,
        result: Result<(), String>,
    },
}

/// Modal dialog browsing signed, SHA-256 verified plugins from the TownCrier catalog.
pub struct CuratedPluginsDialog {
    open: bool,
    search_query: String,
    fetcher: CuratedCatalogFetcher,
    state: Arc<Mutex<CatalogState>>,
    loading_flag: Arc<AtomicBool>,
    installing_uuid: Option<String>,
    pending_install_outcomes: Arc<Mutex<Vec<InstallOutcome>>>,
    pending_migration: Option<PendingManualMigration>,
    last_error: Option<String>,
    on_installed: Option<Arc<dyn Fn(String) + Send + Sync>>,
    platform_filter: &'static str,
}

impl Default for CuratedPluginsDialog {
    fn default() -> Self {
        Self::new()
    }
}

impl CuratedPluginsDialog {
    /// Creates a new curated catalog dialog wired to the live Ed25519-verified GitHub catalog.
    pub fn new() -> Self {
        let default_fetcher: CuratedCatalogFetcher =
            Arc::new(|| curated_catalog().map_err(|e| e.to_string()));
        Self::with_fetcher(default_fetcher)
    }

    /// Creates a curated catalog dialog with an injectable fetcher (for deterministic unit tests).
    pub fn with_fetcher(fetcher: CuratedCatalogFetcher) -> Self {
        Self {
            open: false,
            search_query: String::new(),
            fetcher,
            state: Arc::new(Mutex::new(CatalogState::Idle)),
            loading_flag: Arc::new(AtomicBool::new(false)),
            installing_uuid: None,
            pending_install_outcomes: Arc::new(Mutex::new(Vec::new())),
            pending_migration: None,
            last_error: None,
            on_installed: None,
            platform_filter: current_platform_key(),
        }
    }

    /// Overrides the platform key used when filtering non-WASM releases (useful in tests).
    pub fn with_platform_filter(mut self, platform: &'static str) -> Self {
        self.platform_filter = platform;
        self
    }

    /// Registers a callback invoked after a curated plugin finishes installing.
    pub fn set_on_installed(&mut self, cb: Option<Arc<dyn Fn(String) + Send + Sync>>) {
        self.on_installed = cb;
    }

    /// Replaces the catalog fetcher (used by tests or offline mirrors).
    pub fn set_fetcher(&mut self, fetcher: CuratedCatalogFetcher) {
        self.fetcher = fetcher;
    }

    pub fn is_open(&self) -> bool {
        self.open
    }

    pub fn is_loading(&self) -> bool {
        self.loading_flag.load(Ordering::SeqCst)
    }

    pub fn search_query(&self) -> &str {
        &self.search_query
    }

    pub fn set_search_query(&mut self, query: impl Into<String>) {
        self.search_query = query.into();
    }

    pub fn close(&mut self) {
        self.open = false;
        self.pending_migration = None;
    }

    /// Opens the dialog and starts an asynchronous catalog fetch.
    pub fn open(&mut self, rt: &tokio::runtime::Handle, egui_ctx: Option<&egui::Context>) {
        self.open = true;
        self.last_error = None;
        self.refresh(rt, egui_ctx);
    }

    /// Triggers an asynchronous catalog refresh if one is not already running.
    pub fn refresh(&mut self, rt: &tokio::runtime::Handle, egui_ctx: Option<&egui::Context>) {
        if self
            .loading_flag
            .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
            .is_err()
        {
            return;
        }
        *self.state.lock() = CatalogState::Loading;
        self.last_error = None;

        let fetcher = Arc::clone(&self.fetcher);
        let state = Arc::clone(&self.state);
        let loading_flag = Arc::clone(&self.loading_flag);
        let repaint_ctx = egui_ctx.cloned();

        rt.spawn_blocking(move || {
            let res = fetcher();
            let next_state = match res {
                Ok(entries) => CatalogState::Loaded(entries),
                Err(err) => {
                    tracing::warn!(error = %err, "curated plugin catalog load failed");
                    CatalogState::Error(err)
                }
            };
            *state.lock() = next_state;
            loading_flag.store(false, Ordering::SeqCst);
            if let Some(ctx) = repaint_ctx {
                ctx.request_repaint();
            }
        });
    }

    /// Returns the number of currently loaded catalog entries (0 while loading or on error).
    pub fn loaded_count(&self) -> usize {
        match &*self.state.lock() {
            CatalogState::Loaded(items) => items.len(),
            _ => 0,
        }
    }

    /// Returns the current catalog error message, if the last load failed.
    pub fn error_message(&self) -> Option<String> {
        match &*self.state.lock() {
            CatalogState::Error(msg) => Some(msg.clone()),
            _ => None,
        }
    }

    /// Renders the dialog as an `egui::Window` when open.
    pub fn show(&mut self, egui_ctx: &egui::Context, ui_ctx: &mut UiContext) {
        self.drain_install_outcomes(ui_ctx);

        if !self.open {
            return;
        }

        let mut keep_open = self.open;
        let mut close_clicked = false;
        let mut refresh_clicked = false;

        egui::Window::new("Browse Plugins")
            .id(egui::Id::unique("tc_curated_plugins_dialog"))
            .open(&mut keep_open)
            .resizable(true)
            .collapsible(false)
            .default_size(Vec2::new(680.0, 520.0))
            .min_size(Vec2::new(480.0, 320.0))
            .frame(
                Frame::NONE
                    .fill(COLOR_OBSIDIAN_SLATE)
                    .stroke(Stroke::new(1.0, COLOR_CARD_BORDER))
                    .corner_radius(CornerRadius::same(10))
                    .inner_margin(Margin::same(14)),
            )
            .show(egui_ctx, |ui| {
                refresh_clicked = self.render_contents(ui, ui_ctx);
                ui.add_space(8.0);
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if ui.button("Close").clicked() {
                        close_clicked = true;
                    }
                });
            });

        if close_clicked || !keep_open {
            self.close();
        } else if refresh_clicked {
            self.refresh(&ui_ctx.rt, Some(egui_ctx));
        }

        self.show_migration_confirm(egui_ctx, ui_ctx);
    }

    /// Renders the dialog body inline (also usable directly inside headless layout tests).
    pub fn render_contents(&mut self, ui: &mut Ui, ui_ctx: &mut UiContext) -> bool {
        let mut refresh_clicked = false;
        let state_snapshot = self.state.lock().clone();
        let is_loading = self.is_loading();

        let mgr = ui_ctx.session.plugin_manager();
        let installed = mgr.as_ref().map(|m| m.plugins()).unwrap_or_default();
        let cfg = ui_ctx.session.config();

        // Header bar
        ui.horizontal(|ui| {
            ui.vertical(|ui| {
                ui.label(
                    RichText::new("Signed, SHA-256 verified plugins from the TownCrier catalog")
                        .size(12.5)
                        .color(COLOR_SLATE_MUTED),
                );
                ui.horizontal(|ui| match &state_snapshot {
                    CatalogState::Idle | CatalogState::Loading => {
                        badge_pill_small(ui, "Loading…", BadgeTone::Slate);
                    }
                    CatalogState::Error(_) => {
                        badge_pill_small(ui, "Catalog Error", BadgeTone::Rose);
                    }
                    CatalogState::Loaded(entries) => {
                        let visible = self.filter_entries(entries).len();
                        badge_pill_small(ui, &format!("{visible} Available"), BadgeTone::Sky);
                    }
                });
            });

            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                let refresh_label = if is_loading {
                    "Refreshing…"
                } else {
                    "Refresh"
                };
                let btn = egui::Button::new(refresh_label);
                if ui.add_enabled(!is_loading, btn).clicked() {
                    refresh_clicked = true;
                }
            });
        });

        ui.add_space(8.0);

        // Search filter
        ui.horizontal(|ui| {
            ui.label(RichText::new("Filter:").color(COLOR_DISABLED_SLATE));
            ui.add(
                egui::TextEdit::singleline(&mut self.search_query)
                    .hint_text("Search plugins by name, author, ID, or description…")
                    .desired_width(ui.available_width().max(220.0)),
            );
            if !self.search_query.is_empty() && ui.small_button("Clear").clicked() {
                self.search_query.clear();
            }
        });

        if let Some(err) = self.last_error.clone() {
            ui.add_space(6.0);
            callout_banner(ui, &err, BadgeTone::Rose);
        }

        ui.add_space(8.0);

        // Scrollable catalog list
        egui::ScrollArea::vertical()
            .id_salt("curated_catalog_scroll")
            .max_height(360.0)
            .auto_shrink([false, false])
            .show(ui, |ui| match state_snapshot {
                CatalogState::Idle | CatalogState::Loading => {
                    row_card(ui, |ui| {
                        ui.centered_and_justified(|ui| {
                            ui.horizontal(|ui| {
                                ui.spinner();
                                ui.label(
                                    RichText::new("Loading catalog…").color(COLOR_SLATE_MUTED),
                                );
                            });
                        });
                    });
                }
                CatalogState::Error(err) => {
                    callout_banner(ui, &err, BadgeTone::Rose);
                }
                CatalogState::Loaded(entries) => {
                    let filtered = self.filter_entries(&entries);
                    if filtered.is_empty() {
                        let msg = if self.search_query.trim().is_empty() {
                            format!(
                                "No curated releases are currently published for {}.",
                                self.platform_filter
                            )
                        } else {
                            format!("No plugins match \"{}\".", self.search_query.trim())
                        };
                        empty_state(ui, "No matching plugins", &msg);
                    } else {
                        for release in filtered {
                            self.render_release_card(ui, ui_ctx, &mgr, &release, &installed, &cfg);
                            ui.add_space(6.0);
                        }
                    }
                }
            });

        refresh_clicked
    }

    fn filter_entries(&self, entries: &[CuratedRelease]) -> Vec<CuratedRelease> {
        let q = self.search_query.trim().to_ascii_lowercase();
        entries
            .iter()
            .filter(|e| e.is_wasm() || e.platform == self.platform_filter)
            .filter(|e| {
                if q.is_empty() {
                    return true;
                }
                e.name.to_ascii_lowercase().contains(&q)
                    || e.uuid.to_ascii_lowercase().contains(&q)
                    || e.author.to_ascii_lowercase().contains(&q)
                    || e.description.to_ascii_lowercase().contains(&q)
            })
            .cloned()
            .collect()
    }

    fn render_release_card(
        &mut self,
        ui: &mut Ui,
        ui_ctx: &mut UiContext,
        mgr: &Option<Arc<PluginManager>>,
        release: &CuratedRelease,
        installed: &[PluginStatus],
        cfg: &Config,
    ) {
        let action = curated_action_state(release, installed, cfg);
        let is_installing_this = self.installing_uuid.as_deref() == Some(&release.uuid);
        let install_busy = self.installing_uuid.is_some();

        row_card(ui, |ui| {
            ui.horizontal(|ui| {
                // Icon tile (supports PNG/JPEG/WebP/GIF & .svg icons via shared media cache)
                render_icon_tile(ui, release, ui_ctx);
                ui.add_space(8.0);

                // Metadata column
                ui.vertical(|ui| {
                    ui.set_max_width((ui.available_width() - 120.0).max(160.0));
                    ui.horizontal_wrapped(|ui| {
                        ui.label(
                            RichText::new(&release.name)
                                .size(14.5)
                                .strong()
                                .color(COLOR_CHROME_WHITE),
                        );
                        ui.label(
                            RichText::new(format!("v{}", release.version))
                                .size(12.0)
                                .color(COLOR_DISABLED_SLATE),
                        );
                        let author = release.author.trim();
                        if !author.is_empty() {
                            ui.label(
                                RichText::new(format!("by {author}"))
                                    .size(12.0)
                                    .color(COLOR_SLATE_MUTED),
                            );
                        }
                    });

                    ui.horizontal_wrapped(|ui| {
                        if release.is_wasm() {
                            badge_pill(ui, "WASM • Sandboxed", BadgeTone::Sky);
                        } else {
                            badge_pill(ui, "Native • Unsandboxed", BadgeTone::Amber);
                        }
                        if let Some(pill) = action.status_pill_text {
                            badge_pill(ui, pill, action.status_pill_tone);
                        }
                    });

                    let desc = release.description.trim();
                    if !desc.is_empty() {
                        ui.add_space(2.0);
                        ui.label(RichText::new(desc).size(12.5).color(COLOR_SLATE_MUTED));
                    }

                    // Security notice & project link footer
                    let has_home = is_valid_https_url(&release.homepage);
                    if !release.is_wasm() || has_home {
                        ui.add_space(3.0);
                        ui.horizontal_wrapped(|ui| {
                            if !release.is_wasm() {
                                ui.label(
                                    RichText::new(CURATED_NATIVE_SECURITY_NOTICE)
                                        .size(11.5)
                                        .color(COLOR_DISABLED_SLATE),
                                );
                            }
                            if has_home {
                                let url_str = release.homepage.trim().to_string();
                                if ui
                                    .link(
                                        RichText::new("Project Page ↗")
                                            .size(11.5)
                                            .color(COLOR_SKY_BLUE),
                                    )
                                    .clicked()
                                {
                                    let _ = open_external_url(&url_str);
                                }
                            }
                        });
                    }
                });

                // Right-aligned install/update button
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    let btn_label = if is_installing_this {
                        "Installing…"
                    } else {
                        action.action_title
                    };
                    let clicked = ui
                        .add_enabled_ui(!install_busy && mgr.is_some(), |ui| {
                            if action.high_importance {
                                primary_button(ui, btn_label).clicked()
                            } else {
                                ui.button(btn_label).clicked()
                            }
                        })
                        .inner;
                    if clicked {
                        if let Some(manager) = mgr.clone() {
                            self.begin_install_check(manager, release.clone(), ui_ctx, ui.ctx());
                        }
                    }
                });
            });
        });
    }

    fn begin_install_check(
        &mut self,
        mgr: Arc<PluginManager>,
        release: CuratedRelease,
        ui_ctx: &UiContext,
        egui_ctx: &egui::Context,
    ) {
        self.installing_uuid = Some(release.uuid.clone());
        self.last_error = None;
        let outcomes = Arc::clone(&self.pending_install_outcomes);
        let repaint = egui_ctx.clone();
        ui_ctx.rt.spawn_blocking(move || {
            let result = mgr
                .manual_curated_install(&release.uuid)
                .map_err(|e| e.to_string());
            outcomes
                .lock()
                .push(InstallOutcome::ManualCheckDone { release, result });
            repaint.request_repaint();
        });
    }

    fn begin_install(
        &mut self,
        mgr: Arc<PluginManager>,
        release: CuratedRelease,
        approved_manual_dir: String,
        ui_ctx: &UiContext,
        egui_ctx: &egui::Context,
    ) {
        self.installing_uuid = Some(release.uuid.clone());
        self.last_error = None;
        let outcomes = Arc::clone(&self.pending_install_outcomes);
        let repaint = egui_ctx.clone();
        ui_ctx.rt.spawn_blocking(move || {
            let result = mgr
                .install_curated(&release, &approved_manual_dir)
                .map_err(|e| e.to_string());
            outcomes
                .lock()
                .push(InstallOutcome::InstallDone { release, result });
            repaint.request_repaint();
        });
    }

    fn drain_install_outcomes(&mut self, ui_ctx: &mut UiContext) {
        let items: Vec<InstallOutcome> = self.pending_install_outcomes.lock().drain(..).collect();
        if items.is_empty() {
            return;
        }
        let mgr = ui_ctx.session.plugin_manager();
        for item in items {
            match item {
                InstallOutcome::ManualCheckDone { release, result } => match result {
                    Err(err) => {
                        self.installing_uuid = None;
                        self.last_error = Some(err.clone());
                        ui_ctx.toast_error(format!("Install check failed: {err}"));
                    }
                    Ok(manual_path) if manual_path.is_empty() => {
                        if let Some(manager) = mgr.clone() {
                            let outcomes = Arc::clone(&self.pending_install_outcomes);
                            ui_ctx.rt.spawn_blocking(move || {
                                let res = manager
                                    .install_curated(&release, "")
                                    .map_err(|e| e.to_string());
                                outcomes.lock().push(InstallOutcome::InstallDone {
                                    release,
                                    result: res,
                                });
                            });
                        } else {
                            self.installing_uuid = None;
                        }
                    }
                    Ok(manual_path) => {
                        self.installing_uuid = None;
                        self.pending_migration = Some(PendingManualMigration {
                            release,
                            manual_path,
                        });
                    }
                },
                InstallOutcome::InstallDone { release, result } => {
                    self.installing_uuid = None;
                    match result {
                        Ok(()) => {
                            let msg = format!("{} {} installed", release.name, release.version);
                            ui_ctx.set_status(msg.clone());
                            ui_ctx.toast_success(msg.clone());
                            if let Some(cb) = &self.on_installed {
                                cb(msg);
                            }
                            self.close();
                        }
                        Err(err) => {
                            self.last_error = Some(err.clone());
                            ui_ctx.toast_error(format!("Install failed: {err}"));
                        }
                    }
                }
            }
        }
    }

    fn show_migration_confirm(&mut self, egui_ctx: &egui::Context, ui_ctx: &mut UiContext) {
        let Some(pending) = self.pending_migration.clone() else {
            return;
        };
        let mgr = ui_ctx.session.plugin_manager();
        let backup_dir = mgr
            .as_ref()
            .map(|m| PathBuf::from(m.base_dir()).join("manual-backups"))
            .unwrap_or_else(|| PathBuf::from("manual-backups"));
        let item_kind = if pending.release.is_wasm() {
            "file"
        } else {
            "folder"
        };
        let message = format!(
            "Replace the installation at\n{}\nwith {} {}?\n\nTownCrier will verify the download, stop plugins, and reload them after installation. Your original {} will be kept under\n{}.",
            pending.manual_path,
            pending.release.name,
            pending.release.version,
            item_kind,
            backup_dir.display()
        );

        let mut confirm_action: Option<bool> = None;
        egui::Window::new("Stop and reinstall")
            .id(egui::Id::unique("tc_curated_migration_confirm"))
            .collapsible(false)
            .resizable(false)
            .anchor(egui::Align2::CENTER_CENTER, Vec2::ZERO)
            .show(egui_ctx, |ui| {
                ui.set_max_width(460.0);
                ui.label(RichText::new(message).color(COLOR_SLATE_MUTED));
                ui.add_space(10.0);
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if primary_button(ui, "Stop and reinstall").clicked() {
                        confirm_action = Some(true);
                    }
                    if ui.button("Cancel").clicked() {
                        confirm_action = Some(false);
                    }
                });
            });

        if let Some(accepted) = confirm_action {
            self.pending_migration = None;
            if accepted {
                if let Some(manager) = mgr {
                    self.begin_install(
                        manager,
                        pending.release,
                        pending.manual_path,
                        ui_ctx,
                        egui_ctx,
                    );
                }
            }
        }
    }
}

fn render_icon_tile(ui: &mut Ui, release: &CuratedRelease, ui_ctx: &UiContext) {
    let accent = if release.is_wasm() {
        COLOR_SKY_BLUE
    } else {
        COLOR_WARNING_AMBER
    };
    let icon_url = release.icon_url.trim();
    let tex = if !icon_url.is_empty() {
        ui_ctx
            .media
            .plugins
            .get_or_fetch_texture(ui.ctx(), &ui_ctx.rt, icon_url)
    } else {
        None
    };

    Frame::NONE
        .fill(COLOR_SUBGROUP_SURFACE)
        .stroke(Stroke::new(1.0, accent))
        .corner_radius(CornerRadius::same(8))
        .inner_margin(Margin::same(2))
        .show(ui, |ui| {
            if let Some(handle) = tex {
                ui.add(
                    egui::Image::new(&handle)
                        .fit_to_exact_size(Vec2::splat(44.0))
                        .corner_radius(CornerRadius::same(6)),
                );
            } else {
                let fallback = if release.is_wasm() {
                    SvgIcon::CuratedWasmFallback
                } else {
                    SvgIcon::CuratedNativeFallback
                };
                svg_icon(ui, fallback, Vec2::splat(44.0));
            }
        });
}
