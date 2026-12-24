//! Settings -> Plugins management view: master enable toggle, Browse Plugins catalog button,
//! extra path management, WASM compilation cache info/clear card, plugin status cards with
//! grouped SHA-256 fingerprint copy, OS-agnostic native plugin trust review & confirmation
//! dialog, settings form drawer, log viewer, and async FIFO background operations.
//!
//! Ported from Go `internal/ui/plugins_tab.go`.

use std::collections::{HashMap, VecDeque};
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use egui::{Align, CornerRadius, Frame, Layout, Margin, RichText, Stroke, Ui, Vec2};
use parking_lot::Mutex;
use tc_app::Session;
use tc_pluginhost::{Manager as PluginManager, PluginStatus, RunState};
use tc_proto::plugin::v1 as pb;
use tc_ui_kit::{
    badge_pill, callout_banner, danger_button, empty_state, form_row, open_local_path,
    primary_button, row_card, section_card, section_card_with_header_right, subgroup_box,
    toggle_switch, BadgeTone, TopNavRequest, UiContext, UiEvent, COLOR_CARD_BORDER,
    COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE, COLOR_OBSIDIAN_SLATE, COLOR_SLATE_MUTED,
    COLOR_WARNING_AMBER,
};

use crate::curated::{CuratedCatalogFetcher, CuratedPluginsDialog};
use crate::settings_form::PluginSettingsForm;

/// OS-agnostic security banner shown on awaiting-trust native plugin cards (issue #246 / PR #247).
pub const AWAITING_TRUST_NOTICE: &str =
    "Security Notice: Native plugins run unsandboxed with your user permissions. Verify publisher and fingerprint before approving.";

/// OS-agnostic trust dialog phrasing for unsandboxed native plugins (issue #246 / PR #247).
pub const TRUST_CONFIRM_PHRASE: &str =
    "runs outside the WebAssembly sandbox with your user permissions.";

/// Snapshot of the plugin WASM compilation cache directory on disk.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct WasmCacheInfo {
    pub path: Option<PathBuf>,
    pub file_count: usize,
    pub total_bytes: u64,
    pub is_persistent: bool,
}

/// Computes non-mutating statistics for `<base_dir>/cache/wasm` (never creates directories).
pub fn compute_wasm_cache_info(base_dir: &str) -> WasmCacheInfo {
    let trimmed = base_dir.trim();
    if trimmed.is_empty() {
        return WasmCacheInfo {
            path: None,
            file_count: 0,
            total_bytes: 0,
            is_persistent: false,
        };
    }
    let cache_dir = PathBuf::from(trimmed).join("cache").join("wasm");
    let mut file_count = 0usize;
    let mut total_bytes = 0u64;
    if cache_dir.is_dir() {
        visit_cache_dir(&cache_dir, &mut file_count, &mut total_bytes);
    }
    WasmCacheInfo {
        path: Some(cache_dir),
        file_count,
        total_bytes,
        is_persistent: true,
    }
}

fn visit_cache_dir(dir: &Path, count: &mut usize, bytes: &mut u64) {
    let Ok(entries) = fs::read_dir(dir) else {
        return;
    };
    for entry in entries.flatten() {
        let Ok(meta) = entry.metadata() else {
            continue;
        };
        if meta.is_dir() {
            visit_cache_dir(&entry.path(), count, bytes);
        } else if meta.is_file() {
            *count += 1;
            *bytes += meta.len();
        }
    }
}

fn format_byte_size(bytes: u64) -> String {
    const KIB: f64 = 1024.0;
    const MIB: f64 = 1024.0 * 1024.0;
    if bytes as f64 >= MIB {
        format!("{:.1} MiB", bytes as f64 / MIB)
    } else if bytes as f64 >= KIB {
        format!("{:.1} KiB", bytes as f64 / KIB)
    } else {
        format!("{bytes} B")
    }
}

/// Formats a plugin run state into its user-facing status pill label.
pub fn format_plugin_state_label(state: RunState) -> &'static str {
    match state {
        RunState::Running => "Running",
        RunState::AwaitingTrust => "Awaiting Trust",
        RunState::Disabled => "Disabled",
        RunState::Error => "Failed",
        RunState::Stopped => "Stopped",
    }
}

/// Groups a SHA-256 hex fingerprint into 8-character space-separated chunks.
pub fn format_grouped_sha256(hex: &str) -> String {
    let clean = hex.trim();
    if clean.len() <= 8 {
        return clean.to_string();
    }
    let chars: Vec<char> = clean.chars().collect();
    chars
        .chunks(8)
        .map(|chunk| chunk.iter().collect::<String>())
        .collect::<Vec<_>>()
        .join(" ")
}

/// Formats a plugin path relative to the plugins base dir when possible.
pub fn format_plugin_display_path(base_dir: &str, path: &str) -> String {
    if path.is_empty() {
        return String::new();
    }
    let base = base_dir.trim();
    if !base.is_empty() {
        if let Ok(rel) = Path::new(path).strip_prefix(base) {
            let rel_str = rel
                .components()
                .filter_map(|c| c.as_os_str().to_str())
                .collect::<Vec<_>>()
                .join("/");
            return format!("plugins/{rel_str}");
        }
    }
    path.to_string()
}

/// Formats a concise permissions & allowed-hosts summary line for a plugin card.
pub fn format_permissions_summary(p: &PluginStatus) -> String {
    let mut caps = Vec::new();
    if let Some(perms) = &p.permissions {
        if perms.read_events {
            caps.push("events");
        }
        if perms.speak_tts {
            caps.push("speak_tts");
        }
        if perms.kv_storage {
            caps.push("kv_storage");
        }
        if perms.overlay_broadcast {
            caps.push("overlay");
        }
        if perms.send_chat {
            caps.push("send_chat");
        }
        if perms.moderate {
            caps.push("moderate");
        }
        if perms.use_llm {
            caps.push("llm");
        }
    }
    let mut parts = Vec::new();
    if !caps.is_empty() {
        parts.push(format!("Permissions: {}", caps.join(", ")));
    }
    if !p.allowed_hosts.is_empty() {
        parts.push(format!("Allowed Hosts: {}", p.allowed_hosts.join(", ")));
    }
    parts.join(" | ")
}

/// Checks whether a plugin UUID is currently in `RunState::Error` and returns its error string.
pub fn plugin_startup_error(mgr: &PluginManager, uuid: &str) -> Option<String> {
    let uuid = uuid.trim();
    if uuid.is_empty() {
        return None;
    }
    for st in mgr.plugins() {
        if st.uuid == uuid {
            if st.state == RunState::Error {
                let msg = st.error.trim();
                return Some(if msg.is_empty() {
                    "plugin failed to start".into()
                } else {
                    msg.to_string()
                });
            }
            return None;
        }
    }
    None
}

type OpClosure = Box<dyn FnOnce() -> Result<(), String> + Send + 'static>;

struct OpTask {
    plugin_uuid: String,
    done_msg: String,
    err_prefix: String,
    op: OpClosure,
}

struct OpResult {
    plugin_uuid: String,
    done_msg: String,
    err_prefix: String,
    result: Result<(), String>,
}

struct OpQueueState {
    queue: VecDeque<OpTask>,
    running: bool,
    completed: Vec<OpResult>,
}

#[derive(Debug, Clone)]
struct TrustConfirmDialog {
    uuid: String,
    name: String,
    publisher: String,
    display_path: String,
    binary_path: String,
    binary_sha256: String,
}

#[derive(Debug, Clone)]
struct LogsDialog {
    name: String,
    text: String,
}

/// Settings → Plugins management view.
pub struct PluginsTabView {
    session: Arc<Session>,
    enabled: bool,
    extra_paths: Vec<String>,
    plugins_cache: Vec<PluginStatus>,
    runtime_details_open: Option<bool>,
    curated_dialog: CuratedPluginsDialog,
    pending_open_curated: bool,
    trust_dialog: Option<TrustConfirmDialog>,
    logs_dialog: Option<LogsDialog>,
    settings_drawer: Option<(String, PluginSettingsForm)>,
    on_open_tab: Option<Arc<dyn Fn(String) + Send + Sync>>,
    cache_info: WasmCacheInfo,
    busy_global: usize,
    busy_plugins: HashMap<String, usize>,
    op_state: Arc<Mutex<OpQueueState>>,
    pending_status_refresh: bool,
}

impl PluginsTabView {
    /// Constructs a new `PluginsTabView` bound to `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            enabled: true,
            extra_paths: Vec::new(),
            plugins_cache: Vec::new(),
            runtime_details_open: None,
            curated_dialog: CuratedPluginsDialog::new(),
            pending_open_curated: false,
            trust_dialog: None,
            logs_dialog: None,
            settings_drawer: None,
            on_open_tab: None,
            cache_info: compute_wasm_cache_info(""),
            busy_global: 0,
            busy_plugins: HashMap::new(),
            op_state: Arc::new(Mutex::new(OpQueueState {
                queue: VecDeque::new(),
                running: false,
                completed: Vec::new(),
            })),
            pending_status_refresh: false,
        };
        view.sync_from_config();
        view
    }

    /// Replaces the curated catalog fetcher (for deterministic unit tests).
    pub fn with_curated_fetcher(mut self, fetcher: CuratedCatalogFetcher) -> Self {
        self.curated_dialog.set_fetcher(fetcher);
        self
    }

    /// Registers an optional callback invoked when clicking `Open <View>` on a running plugin card.
    pub fn set_on_open_tab(&mut self, cb: Option<Arc<dyn Fn(String) + Send + Sync>>) {
        self.on_open_tab = cb;
    }

    /// Synchronizes master enable toggle, extra paths, plugin snapshots, and cache info.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.enabled = cfg.plugins.enabled;
        self.extra_paths = cfg.plugins.extra_paths.clone();
        if let Some(mgr) = self.session.plugin_manager() {
            self.plugins_cache = mgr.plugins();
            self.cache_info = compute_wasm_cache_info(mgr.base_dir());
        } else {
            self.plugins_cache.clear();
            self.cache_info = compute_wasm_cache_info("");
        }
    }

    /// Reports whether any discovered plugin is awaiting trust approval.
    pub fn has_untrusted_plugins(&self) -> bool {
        if let Some(mgr) = self.session.plugin_manager() {
            return mgr
                .plugins()
                .iter()
                .any(|p| p.state == RunState::AwaitingTrust);
        }
        self.plugins_cache
            .iter()
            .any(|p| p.state == RunState::AwaitingTrust)
    }

    /// Opens the curated plugin catalog browser dialog on the next rendered frame.
    pub fn open_browse_curated(&mut self) {
        self.pending_open_curated = true;
    }

    /// Opens the curated plugin catalog browser immediately using `rt` and `egui_ctx`.
    pub fn open_browse_curated_now(
        &mut self,
        rt: &tokio::runtime::Handle,
        egui_ctx: Option<&egui::Context>,
    ) {
        self.pending_open_curated = false;
        self.curated_dialog.open(rt, egui_ctx);
    }

    /// Returns whether the curated plugins browser dialog is currently open.
    pub fn is_browse_curated_open(&self) -> bool {
        self.curated_dialog.is_open()
    }

    /// Mutable access to the curated catalog dialog (useful for tests).
    pub fn curated_dialog_mut(&mut self) -> &mut CuratedPluginsDialog {
        &mut self.curated_dialog
    }

    /// Opens the native trust review dialog for `plugin_uuid` (if awaiting trust).
    pub fn open_trust_dialog(&mut self, plugin_uuid: &str) -> bool {
        let base_dir = self
            .session
            .plugin_manager()
            .map(|m| m.base_dir().to_string())
            .unwrap_or_default();
        let Some(p) = self.plugins_cache.iter().find(|p| p.uuid == plugin_uuid) else {
            return false;
        };
        let publisher = if p.author.trim().is_empty() {
            "Unknown Publisher".to_string()
        } else {
            p.author.clone()
        };
        self.trust_dialog = Some(TrustConfirmDialog {
            uuid: p.uuid.clone(),
            name: p.name.clone(),
            publisher,
            display_path: format_plugin_display_path(&base_dir, &p.path),
            binary_path: p.binary_path.clone(),
            binary_sha256: p.binary_sha256.clone(),
        });
        true
    }

    /// Returns whether the native plugin trust confirmation dialog is currently open.
    pub fn is_trust_dialog_open(&self) -> bool {
        self.trust_dialog.is_some()
    }

    /// Handles reactive `UiEvent` messages from the application bus.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::PluginStatusChanged | UiEvent::ConfigChanged => {
                self.pending_status_refresh = true;
            }
            _ => {}
        }
    }

    /// Renders the complete Plugins management tab and any active modal dialogs/drawers.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        if self.pending_status_refresh {
            self.pending_status_refresh = false;
            self.sync_from_config();
        }
        self.drain_completed_ops(ctx);

        if self.pending_open_curated {
            self.pending_open_curated = false;
            self.curated_dialog.open(&ctx.rt, Some(ui.ctx()));
        }

        let base_dir = self
            .session
            .plugin_manager()
            .map(|m| m.base_dir().to_string())
            .unwrap_or_default();

        egui::ScrollArea::vertical()
            .id_salt("tc_plugins_tab_scroll")
            .auto_shrink([false, false])
            .show(ui, |ui| {
                self.render_header_card(ui, ctx, &base_dir);
                ui.add_space(10.0);
                self.render_wasm_cache_card(ui, ctx);
                ui.add_space(10.0);
                self.render_plugin_cards(ui, ctx, &base_dir);
                ui.add_space(10.0);
                self.render_security_model_card(ui);
            });

        self.curated_dialog.show(ui.ctx(), ctx);
        self.render_trust_dialog(ui.ctx(), ctx);
        self.render_logs_dialog(ui.ctx());
        self.render_settings_drawer(ui.ctx(), ctx);
    }

    fn render_header_card(&mut self, ui: &mut Ui, ctx: &mut UiContext, base_dir: &str) {
        let running_count = self
            .plugins_cache
            .iter()
            .filter(|p| p.state == RunState::Running)
            .count();
        let pending_count = self
            .plugins_cache
            .iter()
            .filter(|p| p.state == RunState::AwaitingTrust)
            .count();
        let total = self.plugins_cache.len();
        let any_busy = self.busy_global > 0;

        section_card_with_header_right(
            ui,
            "Plugin System",
            "Host sandboxed WebAssembly (.wasm) and trusted Native Subprocess plugins via Protobuf v1.0.0.",
            |ui| {
                if pending_count > 0 {
                    badge_pill(
                        ui,
                        &format!("{pending_count} Pending Approval"),
                        BadgeTone::Amber,
                    );
                }
                if total == 0 {
                    badge_pill(ui, "0 Plugins", BadgeTone::Slate);
                } else {
                    badge_pill(ui, &format!("{running_count} Active"), BadgeTone::Emerald);
                }
            },
            |ui| {
                // Master enable toggle
                ui.horizontal(|ui| {
                    ui.spacing_mut().item_spacing.x = 8.0;
                    let mut enabled = self.enabled;
                    if toggle_switch(ui, &mut enabled).changed() {
                        self.enabled = enabled;
                        if let Err(err) = self.session.update_config(|c| {
                            c.plugins.enabled = enabled;
                        }) {
                            ctx.toast_error(format!("Failed saving plugin toggle: {err}"));
                        } else if let Some(mgr) = self.session.plugin_manager() {
                            let done = if enabled {
                                "Plugins enabled"
                            } else {
                                "Plugins disabled"
                            };
                            self.enqueue_op(
                                "",
                                "Reloading plugins...",
                                done,
                                "Plugin reload failed: ",
                                ctx,
                                ui.ctx(),
                                Box::new(move || mgr.reload().map_err(|e| e.to_string())),
                            );
                        } else {
                            self.sync_from_config();
                        }
                    }
                    ui.label(
                        RichText::new("Enable Plugins (WASM & Native Subprocess)")
                            .color(COLOR_CHROME_WHITE),
                    );
                });

                ui.add_space(8.0);

                // Header actions toolbar
                ui.horizontal_wrapped(|ui| {
                    if primary_button(ui, "Browse Plugins").clicked() {
                        self.curated_dialog.open(&ctx.rt, Some(ui.ctx()));
                    }

                    if ui.button("Open Plugins Folder").clicked() {
                        if base_dir.trim().is_empty() {
                            ctx.set_status("Plugins folder unavailable for in-memory config");
                            ctx.toast_warn("Plugins folder unavailable for in-memory config");
                        } else {
                            let _ = fs::create_dir_all(Path::new(base_dir).join("wasm"));
                            let _ = fs::create_dir_all(Path::new(base_dir).join("native"));
                            let _ = open_local_path(base_dir);
                            ctx.set_status(format!("Plugins folder: {base_dir}"));
                        }
                    }

                    if ui.button("Add Extra Path").clicked() {
                        if let Some(folder) = ctx.dialogs.pick_folder("Select Extra Plugin Folder")
                        {
                            let path_str = folder.to_string_lossy().to_string();
                            if let Err(err) = self.session.update_config(|c| {
                                if !c.plugins.extra_paths.contains(&path_str) {
                                    c.plugins.extra_paths.push(path_str.clone());
                                }
                            }) {
                                ctx.toast_error(format!("Failed adding plugin path: {err}"));
                            } else {
                                self.extra_paths = self.session.config().plugins.extra_paths;
                                if let Some(mgr) = self.session.plugin_manager() {
                                    self.enqueue_op(
                                        "",
                                        "Reloading plugins...",
                                        "Plugins reloaded",
                                        "Reload plugins failed: ",
                                        ctx,
                                        ui.ctx(),
                                        Box::new(move || mgr.reload().map_err(|e| e.to_string())),
                                    );
                                }
                            }
                        }
                    }

                    let reload_label = if any_busy { "Reloading…" } else { "Reload All" };
                    if ui
                        .add_enabled(
                            !any_busy && self.session.plugin_manager().is_some(),
                            egui::Button::new(reload_label),
                        )
                        .clicked()
                    {
                        if let Some(mgr) = self.session.plugin_manager() {
                            self.enqueue_op(
                                "",
                                "Reloading plugins...",
                                "Plugins reloaded",
                                "Reload plugins failed: ",
                                ctx,
                                ui.ctx(),
                                Box::new(move || mgr.reload().map_err(|e| e.to_string())),
                            );
                        }
                    }
                });

                // Extra paths list
                if !self.extra_paths.is_empty() {
                    ui.add_space(8.0);
                    let mut remove_path: Option<String> = None;
                    subgroup_box(ui, |ui| {
                        for ep in &self.extra_paths {
                            ui.horizontal(|ui| {
                                ui.label(
                                    RichText::new(format!("Extra Path: {ep}"))
                                        .size(12.5)
                                        .color(COLOR_SLATE_MUTED),
                                );
                                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                                    if ui.small_button("Remove").clicked() {
                                        remove_path = Some(ep.clone());
                                    }
                                });
                            });
                        }
                    });
                    if let Some(rm) = remove_path {
                        if self
                            .session
                            .update_config(|c| {
                                c.plugins.extra_paths.retain(|p| p != &rm);
                            })
                            .is_ok()
                        {
                            self.extra_paths = self.session.config().plugins.extra_paths;
                            if let Some(mgr) = self.session.plugin_manager() {
                                self.enqueue_op(
                                    "",
                                    "Reloading plugins...",
                                    "Plugins reloaded",
                                    "Reload plugins failed: ",
                                    ctx,
                                    ui.ctx(),
                                    Box::new(move || mgr.reload().map_err(|e| e.to_string())),
                                );
                            }
                        }
                    }
                }
            },
        );
    }

    fn render_wasm_cache_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let info = self.cache_info.clone();
        let (status_label, status_tone) = if info.is_persistent {
            ("Disk Cache", BadgeTone::Sky)
        } else {
            ("In-Memory", BadgeTone::Slate)
        };

        section_card_with_header_right(
            ui,
            "WASM Compilation Cache",
            "Pre-compiled WebAssembly module cache for faster plugin startup.",
            |ui| {
                badge_pill(ui, status_label, status_tone);
            },
            |ui| {
                let path_text = info
                    .path
                    .as_ref()
                    .map(|p| p.to_string_lossy().to_string())
                    .unwrap_or_else(|| "In-memory only (no persistent plugin directory)".into());
                form_row(ui, 90.0, "Location:", |ui| {
                    ui.label(
                        RichText::new(&path_text)
                            .monospace()
                            .size(12.0)
                            .color(COLOR_SLATE_MUTED),
                    );
                });
                form_row(ui, 90.0, "Usage:", |ui| {
                    let usage = if info.is_persistent {
                        format!(
                            "{} file(s) • {}",
                            info.file_count,
                            format_byte_size(info.total_bytes)
                        )
                    } else {
                        "Cleared on app exit".into()
                    };
                    ui.label(RichText::new(usage).size(12.5).color(COLOR_CHROME_WHITE));
                });

                if info.is_persistent {
                    ui.add_space(4.0);
                    ui.horizontal(|ui| {
                        let can_clear = info.file_count > 0;
                        if ui
                            .add_enabled(can_clear, egui::Button::new("Clear Cache"))
                            .clicked()
                        {
                            if let Some(dir) = &info.path {
                                match clear_wasm_cache_dir(dir) {
                                    Ok(()) => {
                                        ctx.toast_success("WASM compilation cache cleared");
                                        ctx.set_status("WASM compilation cache cleared");
                                    }
                                    Err(err) => {
                                        ctx.toast_error(format!("Clear cache failed: {err}"));
                                    }
                                }
                                if let Some(mgr) = self.session.plugin_manager() {
                                    self.cache_info = compute_wasm_cache_info(mgr.base_dir());
                                }
                            }
                        }
                    });
                }
            },
        );
    }

    fn render_plugin_cards(&mut self, ui: &mut Ui, ctx: &mut UiContext, base_dir: &str) {
        if self.session.plugin_manager().is_none() {
            section_card(ui, "Installed Plugins", "", |ui| {
                ui.label(RichText::new("Plugin manager unavailable.").color(COLOR_DISABLED_SLATE));
            });
            return;
        }

        if self.plugins_cache.is_empty() {
            let subtitle = if base_dir.trim().is_empty() {
                "Place .wasm modules in plugins/wasm/ or native plugin.json bundles in plugins/native/.".into()
            } else {
                format!(
                    "WASM folder: {}  |  Native folder: {}",
                    Path::new(base_dir).join("wasm").display(),
                    Path::new(base_dir).join("native").display()
                )
            };
            section_card(ui, "Installed Plugins", "", |ui| {
                empty_state(ui, "No plugins discovered yet.", &subtitle);
            });
            return;
        }

        let plugins = self.plugins_cache.clone();
        for p in plugins {
            self.render_plugin_card(ui, ctx, base_dir, &p);
            ui.add_space(8.0);
        }
    }

    fn render_plugin_card(
        &mut self,
        ui: &mut Ui,
        ctx: &mut UiContext,
        base_dir: &str,
        p: &PluginStatus,
    ) {
        let is_native = p.runtime == pb::RuntimeKind::Native;
        let runtime_badge = if is_native {
            "Native • Unsandboxed"
        } else {
            "WASM • Sandboxed"
        };
        let runtime_tone = if is_native {
            BadgeTone::Slate
        } else {
            BadgeTone::Sky
        };
        let state_label = format_plugin_state_label(p.state);
        let state_tone = match p.state {
            RunState::Running => BadgeTone::Emerald,
            RunState::AwaitingTrust => BadgeTone::Amber,
            RunState::Error => BadgeTone::Rose,
            _ => BadgeTone::Slate,
        };

        let title = if p.version.is_empty() {
            p.name.clone()
        } else {
            format!("{} v{}", p.name, p.version)
        };

        let mut sub_parts = Vec::new();
        if !p.api_version.is_empty() && p.api_version != "unspecified" {
            sub_parts.push(format!("API {}", p.api_version));
        }
        if !p.author.is_empty() {
            sub_parts.push(format!("by {}", p.author));
        }
        let subtitle = sub_parts.join(" • ");

        let card_busy = self.busy_global > 0
            || (!p.uuid.is_empty() && self.busy_plugins.get(&p.uuid).copied().unwrap_or(0) > 0);
        let display_path = format_plugin_display_path(base_dir, &p.path);

        let mut open_logs_clicked = false;
        section_card_with_header_right(
            ui,
            &title,
            &subtitle,
            |ui| {
                if !p.uuid.is_empty() && ui.small_button("Logs").clicked() {
                    open_logs_clicked = true;
                }
                badge_pill(ui, state_label, state_tone);
                badge_pill(ui, runtime_badge, runtime_tone);
            },
            |ui| {
                if !p.description.trim().is_empty() {
                    ui.label(RichText::new(&p.description).color(COLOR_SLATE_MUTED));
                    ui.add_space(4.0);
                }

                if p.state == RunState::AwaitingTrust && is_native {
                    callout_banner(ui, AWAITING_TRUST_NOTICE, BadgeTone::Amber);
                    ui.add_space(6.0);
                }

                subgroup_box(ui, |ui| {
                    form_row(ui, 80.0, "ID:", |ui| {
                        ui.label(RichText::new(&p.uuid).strong().color(COLOR_CHROME_WHITE));
                    });
                    if !display_path.is_empty() {
                        form_row(ui, 80.0, "Manifest:", |ui| {
                            ui.label(RichText::new(&display_path).color(COLOR_SLATE_MUTED));
                        });
                    }
                    if !p.binary_sha256.is_empty() {
                        let grouped = format_grouped_sha256(&p.binary_sha256);
                        form_row(ui, 80.0, "SHA-256:", |ui| {
                            ui.horizontal_wrapped(|ui| {
                                ui.label(
                                    RichText::new(&grouped)
                                        .monospace()
                                        .size(12.0)
                                        .color(COLOR_SLATE_MUTED),
                                );
                                if ui.small_button("Copy Hash").clicked() {
                                    ui.ctx().copy_text(p.binary_sha256.clone());
                                    let msg = format!("Copied SHA-256 fingerprint for {}", p.name);
                                    ctx.set_status(msg.clone());
                                    ctx.toast_info(msg);
                                }
                            });
                        });
                    }
                });

                let perm_summary = format_permissions_summary(p);
                if !perm_summary.is_empty() {
                    ui.add_space(4.0);
                    ui.label(
                        RichText::new(perm_summary)
                            .size(12.0)
                            .color(COLOR_DISABLED_SLATE),
                    );
                }

                if !p.error.trim().is_empty() {
                    let mut err_text = format!("Error: {}", p.error);
                    if let Some(ae) = &p.api_error {
                        if !ae.detail.trim().is_empty() {
                            err_text.push('\n');
                            err_text.push_str(&ae.detail);
                        }
                    }
                    ui.add_space(4.0);
                    callout_banner(ui, &err_text, BadgeTone::Rose);
                }

                ui.add_space(6.0);
                ui.horizontal_wrapped(|ui| {
                    if p.state == RunState::AwaitingTrust {
                        let clicked = ui
                            .add_enabled_ui(!card_busy, |ui| {
                                ui.add(
                                    egui::Button::new(
                                        RichText::new("Review & Approve…")
                                            .strong()
                                            .color(COLOR_OBSIDIAN_SLATE),
                                    )
                                    .fill(COLOR_WARNING_AMBER),
                                )
                            })
                            .inner
                            .clicked();
                        if clicked {
                            self.open_trust_dialog(&p.uuid);
                        }
                    } else if is_native
                        && p.state != RunState::Disabled
                        && ui
                            .add_enabled(!card_busy, egui::Button::new("Revoke Trust"))
                            .clicked()
                    {
                        if let Some(mgr) = self.session.plugin_manager() {
                            let uuid = p.uuid.clone();
                            let done = format!("Revoked trust for {}", p.name);
                            self.enqueue_op(
                                &p.uuid,
                                &format!("Revoking trust for {}...", p.name),
                                &done,
                                "Revoke trust failed: ",
                                ctx,
                                ui.ctx(),
                                Box::new(move || {
                                    mgr.revoke_native_trust(&uuid).map_err(|e| e.to_string())
                                }),
                            );
                        }
                    }

                    if !p.uuid.is_empty() && p.state != RunState::AwaitingTrust {
                        let is_disabled = p.state == RunState::Disabled;
                        let toggle_label = if is_disabled { "Enable" } else { "Disable" };
                        if ui
                            .add_enabled(!card_busy, egui::Button::new(toggle_label))
                            .clicked()
                        {
                            if let Some(mgr) = self.session.plugin_manager() {
                                let uuid = p.uuid.clone();
                                let done = if is_disabled {
                                    format!("Enabled {}", p.name)
                                } else {
                                    format!("Disabled {}", p.name)
                                };
                                let busy = if is_disabled {
                                    format!("Enabling {}...", p.name)
                                } else {
                                    format!("Disabling {}...", p.name)
                                };
                                self.enqueue_op(
                                    &p.uuid,
                                    &busy,
                                    &done,
                                    "Plugin update failed: ",
                                    ctx,
                                    ui.ctx(),
                                    Box::new(move || {
                                        mgr.set_plugin_enabled(&uuid, is_disabled)
                                            .map_err(|e| e.to_string())?;
                                        if is_disabled {
                                            if let Some(err) = plugin_startup_error(&mgr, &uuid) {
                                                return Err(err);
                                            }
                                        }
                                        Ok(())
                                    }),
                                );
                            }
                        }
                    }

                    if p.has_global_settings
                        && p.state == RunState::Running
                        && primary_button(ui, "Configure").clicked()
                    {
                        let form = PluginSettingsForm::new(
                            Arc::clone(&self.session),
                            p.uuid.clone(),
                            p.global_schema.clone(),
                        );
                        self.settings_drawer = Some((p.name.clone(), form));
                    }

                    if p.state == RunState::Running {
                        for vd in &p.views {
                            if vd.placement != pb::ViewPlacement::MainTab as i32 {
                                continue;
                            }
                            let view_title = if vd.title.trim().is_empty() {
                                p.name.as_str()
                            } else {
                                vd.title.trim()
                            };
                            let view_key = format!("{}:{}", p.uuid, vd.id);
                            if ui.button(format!("Open {view_title}")).clicked() {
                                ctx.navigate(TopNavRequest::PluginView(view_key.clone()));
                                if let Some(cb) = &self.on_open_tab {
                                    cb(view_key);
                                }
                            }
                        }
                    }

                    if !p.uuid.is_empty()
                        && (p.state == RunState::Running || p.state == RunState::Error)
                    {
                        let label = if p.state == RunState::Error {
                            "Restart"
                        } else {
                            "Reload"
                        };
                        if ui
                            .add_enabled(!card_busy, egui::Button::new(label))
                            .clicked()
                        {
                            if let Some(mgr) = self.session.plugin_manager() {
                                let uuid = p.uuid.clone();
                                let done = if p.state == RunState::Error {
                                    format!("Restarted {title}")
                                } else {
                                    format!("Reloaded {title}")
                                };
                                self.enqueue_op(
                                    &p.uuid,
                                    &format!("{label}ing {title}..."),
                                    &done,
                                    &format!("{label} failed: "),
                                    ctx,
                                    ui.ctx(),
                                    Box::new(move || {
                                        mgr.restart_plugin(&uuid).map_err(|e| e.to_string())?;
                                        if let Some(err) = plugin_startup_error(&mgr, &uuid) {
                                            return Err(err);
                                        }
                                        Ok(())
                                    }),
                                );
                            }
                        }
                    }
                });
            },
        );
        if open_logs_clicked {
            let lines = self
                .session
                .plugin_manager()
                .map(|m| m.plugin_logs(&p.uuid))
                .unwrap_or_default();
            let text = if lines.is_empty() {
                "No log entries yet.".into()
            } else {
                lines.join("\n")
            };
            self.logs_dialog = Some(LogsDialog {
                name: p.name.clone(),
                text,
            });
        }
    }

    fn render_security_model_card(&mut self, ui: &mut Ui) {
        let default_open = self.plugins_cache.is_empty();
        let is_open = self.runtime_details_open.unwrap_or(default_open);
        let mut toggled = false;

        section_card_with_header_right(
            ui,
            "Plugin Runtime & Security Model",
            "Dual-backend Protobuf plugin architecture (protocol v1.0.0)",
            |ui| {
                let lbl = if is_open {
                    "Hide Details"
                } else {
                    "How Security Works"
                };
                if ui.small_button(lbl).clicked() {
                    toggled = true;
                }
            },
            |ui| {
                if !is_open {
                    return;
                }
                row_card(ui, |ui| {
                    ui.horizontal_wrapped(|ui| {
                        badge_pill(ui, "WebAssembly (.wasm)", BadgeTone::Sky);
                        ui.label(
                            RichText::new(
                                "Runs inside an isolated sandbox with explicit host capability grants (plugins/wasm/).",
                            )
                            .color(COLOR_SLATE_MUTED),
                        );
                    });
                });
                ui.add_space(6.0);
                row_card(ui, |ui| {
                    ui.horizontal_wrapped(|ui| {
                        badge_pill(ui, "Native Subprocess", BadgeTone::Amber);
                        ui.label(
                            RichText::new(
                                "Requires manual fingerprint approval or a verified curated installation before auto-launch (plugins/native/).",
                            )
                            .color(COLOR_SLATE_MUTED),
                        );
                    });
                });
            },
        );
        if toggled {
            self.runtime_details_open = Some(!is_open);
        }
    }

    fn render_trust_dialog(&mut self, egui_ctx: &egui::Context, ctx: &mut UiContext) {
        let Some(dlg) = self.trust_dialog.clone() else {
            return;
        };
        let msg = format!(
            "Native plugin \"{}\" {TRUST_CONFIRM_PHRASE}\n\nPublisher: {}\nPlugin ID: {}\nManifest: {}\nBinary: {}\nSHA-256: {}\n\nTrust and launch this binary?",
            dlg.name,
            dlg.publisher,
            dlg.uuid,
            dlg.display_path,
            dlg.binary_path,
            dlg.binary_sha256,
        );
        let mut decision: Option<bool> = None;
        egui::Window::new("Trust Native Plugin")
            .id(egui::Id::unique("tc_trust_native_plugin_dialog"))
            .collapsible(false)
            .resizable(false)
            .anchor(egui::Align2::CENTER_CENTER, Vec2::ZERO)
            .frame(
                Frame::NONE
                    .fill(COLOR_OBSIDIAN_SLATE)
                    .stroke(Stroke::new(1.0, COLOR_CARD_BORDER))
                    .corner_radius(CornerRadius::same(10))
                    .inner_margin(Margin::same(14)),
            )
            .show(egui_ctx, |ui| {
                ui.set_max_width(480.0);
                ui.label(RichText::new(msg).color(COLOR_SLATE_MUTED));
                ui.add_space(12.0);
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if danger_button(ui, "Trust & Launch", false).clicked() {
                        decision = Some(true);
                    }
                    if ui.button("Cancel").clicked() {
                        decision = Some(false);
                    }
                });
            });

        if let Some(approve) = decision {
            self.trust_dialog = None;
            if approve {
                if let Some(mgr) = self.session.plugin_manager() {
                    let uuid = dlg.uuid.clone();
                    let name = dlg.name.clone();
                    self.enqueue_op(
                        &dlg.uuid,
                        &format!("Starting {name}..."),
                        &format!("Started {name}"),
                        "Trust failed: ",
                        ctx,
                        egui_ctx,
                        Box::new(move || {
                            mgr.trust_native_plugin(&uuid).map_err(|e| e.to_string())?;
                            if let Some(err) = plugin_startup_error(&mgr, &uuid) {
                                return Err(err);
                            }
                            Ok(())
                        }),
                    );
                }
            }
        }
    }

    fn render_logs_dialog(&mut self, egui_ctx: &egui::Context) {
        let Some(dlg) = self.logs_dialog.clone() else {
            return;
        };
        let mut open = true;
        egui::Window::new(format!("Plugin Logs — {}", dlg.name))
            .id(egui::Id::unique("tc_plugin_logs_dialog"))
            .open(&mut open)
            .default_size(Vec2::new(620.0, 420.0))
            .show(egui_ctx, |ui| {
                egui::ScrollArea::vertical().show(ui, |ui| {
                    ui.add(
                        egui::TextEdit::multiline(&mut dlg.text.as_str())
                            .desired_width(ui.available_width())
                            .font(egui::TextStyle::Monospace),
                    );
                });
            });
        if !open {
            self.logs_dialog = None;
        }
    }

    fn render_settings_drawer(&mut self, egui_ctx: &egui::Context, ctx: &mut UiContext) {
        let Some((name, mut form)) = self.settings_drawer.take() else {
            return;
        };
        let mut open = true;
        egui::Window::new(format!("Configure — {name}"))
            .id(egui::Id::unique((
                "tc_plugin_settings_drawer",
                form.plugin_uuid(),
            )))
            .open(&mut open)
            .default_size(Vec2::new(560.0, 480.0))
            .show(egui_ctx, |ui| {
                form.ui(ui, ctx);
            });
        if open {
            self.settings_drawer = Some((name, form));
        }
    }

    #[allow(clippy::too_many_arguments)]
    fn enqueue_op(
        &mut self,
        plugin_uuid: &str,
        busy_msg: &str,
        done_msg: &str,
        err_prefix: &str,
        ui_ctx: &mut UiContext,
        egui_ctx: &egui::Context,
        op: OpClosure,
    ) {
        if plugin_uuid.is_empty() {
            self.busy_global += 1;
        } else {
            *self
                .busy_plugins
                .entry(plugin_uuid.to_string())
                .or_insert(0) += 1;
        }
        if !busy_msg.is_empty() {
            ui_ctx.set_status(busy_msg);
        }

        let start_worker = {
            let mut st = self.op_state.lock();
            st.queue.push_back(OpTask {
                plugin_uuid: plugin_uuid.to_string(),
                done_msg: done_msg.to_string(),
                err_prefix: err_prefix.to_string(),
                op,
            });
            if st.running {
                false
            } else {
                st.running = true;
                true
            }
        };

        if start_worker {
            let state = Arc::clone(&self.op_state);
            let repaint = egui_ctx.clone();
            ui_ctx.rt.spawn_blocking(move || loop {
                let task = {
                    let mut st = state.lock();
                    match st.queue.pop_front() {
                        Some(t) => t,
                        None => {
                            st.running = false;
                            break;
                        }
                    }
                };
                let result = (task.op)();
                state.lock().completed.push(OpResult {
                    plugin_uuid: task.plugin_uuid,
                    done_msg: task.done_msg,
                    err_prefix: task.err_prefix,
                    result,
                });
                repaint.request_repaint();
            });
        }
    }

    fn drain_completed_ops(&mut self, ctx: &mut UiContext) {
        let done: Vec<OpResult> = std::mem::take(&mut self.op_state.lock().completed);
        if done.is_empty() {
            return;
        }
        for item in done {
            if item.plugin_uuid.is_empty() {
                self.busy_global = self.busy_global.saturating_sub(1);
            } else if let Some(cnt) = self.busy_plugins.get_mut(&item.plugin_uuid) {
                *cnt = cnt.saturating_sub(1);
                if *cnt == 0 {
                    self.busy_plugins.remove(&item.plugin_uuid);
                }
            }
            match item.result {
                Ok(()) => {
                    if !item.done_msg.is_empty() {
                        ctx.set_status(item.done_msg.clone());
                        ctx.toast_success(item.done_msg);
                    }
                }
                Err(err) => {
                    let msg = format!("{}{err}", item.err_prefix);
                    ctx.set_status(msg.clone());
                    ctx.toast_error(msg);
                }
            }
        }
        self.sync_from_config();
    }
}

fn clear_wasm_cache_dir(dir: &Path) -> Result<(), String> {
    if !dir.exists() {
        return Ok(());
    }
    for entry in fs::read_dir(dir).map_err(|e| e.to_string())? {
        let entry = entry.map_err(|e| e.to_string())?;
        let path = entry.path();
        if path.is_dir() {
            fs::remove_dir_all(&path).map_err(|e| e.to_string())?;
        } else {
            fs::remove_file(&path).map_err(|e| e.to_string())?;
        }
    }
    Ok(())
}
