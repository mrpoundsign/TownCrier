//! Isolated declarative plugin tab host wrapping [`PluginUiReconciler`] with run-state
//! status panels (`Loading`, `Disabled`, `Failed`, `Awaiting Trust`, `Stopped`), live push
//! update subscriptions, and async `UIEvent` dispatch.
//!
//! Ported from Go `internal/ui/plugin_host_tab.go`.

use std::sync::Arc;
use std::time::Duration;

use egui::{RichText, Ui, Vec2};
use parking_lot::Mutex;
use tc_pluginhost::{CancelToken, Manager as PluginManager, PluginUiUpdate, RunState};
use tc_proto::plugin::v1 as pb;
use tc_ui_kit::{
    badge_pill, primary_button, section_card, BadgeTone, UiContext, UiEvent, COLOR_SLATE_MUTED,
};

use crate::reconciler::{PluginUiReconciler, ReconcilerCallbacks};
use crate::AWAITING_TRUST_NOTICE;

#[derive(Debug, Clone)]
enum HostPanelState {
    Loading,
    Ready,
    Status { state: RunState, message: String },
}

enum PendingHostMsg {
    RenderResult(Result<pb::UiSnapshot, String>),
    EventResult(Result<(Option<pb::UiSnapshot>, Option<pb::UiPatchBatch>), String>),
    UiUpdate(PluginUiUpdate),
}

/// Mounts a single declarative plugin view with crash isolation and lifecycle status panels.
pub struct PluginTabHost {
    mgr: Arc<PluginManager>,
    plugin_uuid: String,
    plugin_name: String,
    view_id: String,
    reconciler: PluginUiReconciler,
    panel_state: HostPanelState,
    last_state: Option<RunState>,
    last_instance_id: u64,
    pending: Arc<Mutex<Vec<PendingHostMsg>>>,
    ui_sub_id: Option<u64>,
    state_sub_id: Option<u64>,
    status_dirty: Arc<Mutex<bool>>,
    resync_requested: Arc<Mutex<bool>>,
    repaint_ctx: Arc<Mutex<Option<egui::Context>>>,
    logs_open: bool,
    logs_snapshot: String,
    render_requested: bool,
}

impl PluginTabHost {
    /// Creates a mounted tab host for `(plugin_uuid, view_id)` subscribed to live updates.
    pub fn new(
        mgr: Arc<PluginManager>,
        plugin_uuid: impl Into<String>,
        plugin_name: impl Into<String>,
        view_id: impl Into<String>,
    ) -> Self {
        let plugin_uuid = plugin_uuid.into();
        let plugin_name = plugin_name.into();
        let view_id = view_id.into();
        let (allowed_hosts, enforce_hosts) = mgr.allowed_hosts_for_plugin(&plugin_uuid);

        let pending = Arc::new(Mutex::new(Vec::new()));
        let status_dirty = Arc::new(Mutex::new(true));
        let resync_requested = Arc::new(Mutex::new(false));
        let repaint_ctx: Arc<Mutex<Option<egui::Context>>> = Arc::new(Mutex::new(None));

        let mgr_ev = Arc::clone(&mgr);
        let uuid_ev = plugin_uuid.clone();
        let pending_ev = Arc::clone(&pending);
        let repaint_ev = Arc::clone(&repaint_ctx);
        let on_ui_event = Arc::new(move |ev: pb::UiEvent| {
            let mgr_c = Arc::clone(&mgr_ev);
            let uuid_c = uuid_ev.clone();
            let pending_c = Arc::clone(&pending_ev);
            let repaint_c = Arc::clone(&repaint_ev);
            std::thread::spawn(move || {
                let ctx = CancelToken::new().with_timeout(Duration::from_secs(6));
                let res = mgr_c
                    .send_ui_event(&ctx, &uuid_c, ev)
                    .map_err(|e| e.to_string());
                pending_c.lock().push(PendingHostMsg::EventResult(res));
                if let Some(c) = repaint_c.lock().as_ref() {
                    c.request_repaint();
                }
            });
        });

        let resync_cb_flag = Arc::clone(&resync_requested);
        let repaint_resync = Arc::clone(&repaint_ctx);
        let on_resync = Arc::new(move || {
            *resync_cb_flag.lock() = true;
            if let Some(c) = repaint_resync.lock().as_ref() {
                c.request_repaint();
            }
        });

        let reconciler = PluginUiReconciler::new(
            view_id.clone(),
            ReconcilerCallbacks {
                on_ui_event: Some(on_ui_event),
                on_resync: Some(on_resync),
                on_toast: None,
                allowed_hosts,
                enforce_hosts,
            },
        );

        let uuid_sub = plugin_uuid.clone();
        let view_sub = view_id.clone();
        let pending_sub = Arc::clone(&pending);
        let repaint_sub = Arc::clone(&repaint_ctx);
        let ui_sub_id = mgr.subscribe_ui_update(Arc::new(move |upd| {
            if upd.plugin_uuid != uuid_sub {
                return;
            }
            if !upd.view_id.is_empty() && upd.view_id != view_sub {
                return;
            }
            pending_sub.lock().push(PendingHostMsg::UiUpdate(upd));
            if let Some(c) = repaint_sub.lock().as_ref() {
                c.request_repaint();
            }
        }));

        let dirty_sub = Arc::clone(&status_dirty);
        let repaint_dirty = Arc::clone(&repaint_ctx);
        let state_sub_id = mgr.subscribe_status_change(Arc::new(move || {
            *dirty_sub.lock() = true;
            if let Some(c) = repaint_dirty.lock().as_ref() {
                c.request_repaint();
            }
        }));

        Self {
            mgr,
            plugin_uuid,
            plugin_name,
            view_id,
            reconciler,
            panel_state: HostPanelState::Loading,
            last_state: None,
            last_instance_id: 0,
            pending,
            ui_sub_id: Some(ui_sub_id),
            state_sub_id: Some(state_sub_id),
            status_dirty,
            resync_requested,
            repaint_ctx,
            logs_open: false,
            logs_snapshot: String::new(),
            render_requested: false,
        }
    }

    pub fn plugin_uuid(&self) -> &str {
        &self.plugin_uuid
    }

    pub fn view_id(&self) -> &str {
        &self.view_id
    }

    pub fn reconciler(&self) -> &PluginUiReconciler {
        &self.reconciler
    }

    pub fn reconciler_mut(&mut self) -> &mut PluginUiReconciler {
        &mut self.reconciler
    }

    /// Processes bus events matching this plugin view.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::PluginStatusChanged => {
                *self.status_dirty.lock() = true;
            }
            UiEvent::PluginUiUpdate(upd)
                if upd.plugin_uuid == self.plugin_uuid
                    && (upd.view_id.is_empty() || upd.view_id == self.view_id) =>
            {
                self.pending
                    .lock()
                    .push(PendingHostMsg::UiUpdate(upd.clone()));
            }
            _ => {}
        }
    }

    /// Synchronizes run state against `PluginManager` and applies queued async updates.
    pub fn sync_state(&mut self, ui_ctx: Option<&mut UiContext>) {
        let mut ui_ctx = ui_ctx;
        if *self.status_dirty.lock() {
            *self.status_dirty.lock() = false;
            self.evaluate_plugin_status();
        }
        let wants_resync = {
            let mut f = self.resync_requested.lock();
            let v = *f;
            *f = false;
            v
        };
        if wants_resync && !self.render_requested {
            self.request_render();
        }

        let msgs: Vec<PendingHostMsg> = self.pending.lock().drain(..).collect();
        for msg in msgs {
            match msg {
                PendingHostMsg::RenderResult(Ok(snap)) => {
                    self.render_requested = false;
                    self.reconciler.apply_snapshot(snap);
                    self.panel_state = HostPanelState::Ready;
                }
                PendingHostMsg::RenderResult(Err(err)) => {
                    self.render_requested = false;
                    self.panel_state = HostPanelState::Status {
                        state: RunState::Error,
                        message: err,
                    };
                }
                PendingHostMsg::EventResult(Ok((snap, patch))) => {
                    if let Some(s) = snap {
                        self.reconciler.apply_snapshot(s);
                        self.panel_state = HostPanelState::Ready;
                    }
                    if let Some(p) = patch {
                        self.reconciler.apply_patch(p, ui_ctx.as_deref_mut());
                    }
                }
                PendingHostMsg::EventResult(Err(err)) => {
                    if let Some(ctx) = ui_ctx.as_deref_mut() {
                        ctx.set_status(format!("Plugin UI error: {err}"));
                        ctx.toast_error(format!("Plugin UI error: {err}"));
                    }
                }
                PendingHostMsg::UiUpdate(upd) => {
                    if let Some(s) = upd.snapshot {
                        self.reconciler.apply_snapshot(s);
                        self.panel_state = HostPanelState::Ready;
                    }
                    if let Some(p) = upd.patch {
                        self.reconciler.apply_patch(p, ui_ctx.as_deref_mut());
                    }
                }
            }
        }
    }

    /// Renders either the mounted declarative plugin view or an isolated status card.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        *self.repaint_ctx.lock() = Some(ui.ctx().clone());
        self.sync_state(Some(ctx));

        match &self.panel_state {
            HostPanelState::Loading => {
                section_card(ui, &self.plugin_name, "Loading plugin view", |ui| {
                    ui.horizontal(|ui| {
                        ui.spinner();
                        ui.label(
                            RichText::new(format!("Loading {}…", self.plugin_name))
                                .color(COLOR_SLATE_MUTED),
                        );
                    });
                });
            }
            HostPanelState::Status { state, message } => {
                let (title, tone, pill) = match state {
                    RunState::Disabled => (
                        format!("{} Disabled", self.plugin_name),
                        BadgeTone::Slate,
                        "Disabled",
                    ),
                    RunState::AwaitingTrust => (
                        format!("{} Awaiting Trust", self.plugin_name),
                        BadgeTone::Amber,
                        "Awaiting Trust",
                    ),
                    RunState::Error => (
                        format!("{} Failed", self.plugin_name),
                        BadgeTone::Rose,
                        "Failed",
                    ),
                    RunState::Stopped => (
                        format!("{} Unavailable", self.plugin_name),
                        BadgeTone::Slate,
                        "Stopped",
                    ),
                    RunState::Running => (self.plugin_name.clone(), BadgeTone::Emerald, "Running"),
                };

                let msg_text = if *state == RunState::AwaitingTrust {
                    format!("{AWAITING_TRUST_NOTICE}\n\n{message}")
                } else {
                    message.clone()
                };

                section_card(ui, &title, "Host UI kept isolated cleanly", |ui| {
                    badge_pill(ui, pill, tone);
                    ui.add_space(6.0);
                    ui.label(RichText::new(msg_text).color(COLOR_SLATE_MUTED));
                    ui.add_space(8.0);
                    ui.horizontal(|ui| {
                        if primary_button(ui, "Restart Plugin").clicked() {
                            let mgr = Arc::clone(&self.mgr);
                            let uuid = self.plugin_uuid.clone();
                            let dirty = Arc::clone(&self.status_dirty);
                            ctx.rt.spawn_blocking(move || {
                                let _ = mgr.restart_plugin(&uuid);
                                *dirty.lock() = true;
                            });
                        }
                        if ui.button("View Logs").clicked() {
                            let lines = self.mgr.plugin_logs(&self.plugin_uuid);
                            self.logs_snapshot = if lines.is_empty() {
                                "No log entries yet.".into()
                            } else {
                                lines.join("\n")
                            };
                            self.logs_open = true;
                        }
                    });
                });
            }
            HostPanelState::Ready => {
                self.reconciler.ui(ui, ctx);
            }
        }

        if self.logs_open {
            let mut open = self.logs_open;
            egui::Window::new(format!("Plugin Logs — {}", self.plugin_name))
                .id(egui::Id::unique(("plugin_host_logs", &self.plugin_uuid)))
                .open(&mut open)
                .default_size(Vec2::new(620.0, 400.0))
                .show(ui.ctx(), |ui| {
                    egui::ScrollArea::vertical().show(ui, |ui| {
                        ui.add(
                            egui::TextEdit::multiline(&mut self.logs_snapshot.as_str())
                                .desired_width(ui.available_width())
                                .font(egui::TextStyle::Monospace),
                        );
                    });
                });
            self.logs_open = open;
        }
    }

    fn evaluate_plugin_status(&mut self) {
        let found = self
            .mgr
            .plugins()
            .into_iter()
            .find(|p| p.uuid == self.plugin_uuid);

        let Some(status) = found else {
            self.last_state = Some(RunState::Stopped);
            self.last_instance_id = 0;
            self.panel_state = HostPanelState::Status {
                state: RunState::Stopped,
                message: "Plugin is no longer loaded.".into(),
            };
            return;
        };

        if status.state != RunState::Running {
            self.last_state = Some(status.state);
            self.last_instance_id = 0;
            let message = if status.error.trim().is_empty() {
                format!("Plugin state: {}", status.state)
            } else {
                status.error.clone()
            };
            self.panel_state = HostPanelState::Status {
                state: status.state,
                message,
            };
            return;
        }

        let need_render = self.last_state != Some(RunState::Running)
            || self.last_instance_id != status.instance_id
            || self.reconciler.revision() == 0;
        self.last_state = Some(RunState::Running);
        self.last_instance_id = status.instance_id;

        if need_render && !self.render_requested {
            self.request_render();
        }
    }

    fn request_render(&mut self) {
        self.render_requested = true;
        if self.reconciler.revision() == 0 {
            self.panel_state = HostPanelState::Loading;
        }
        let mgr = Arc::clone(&self.mgr);
        let uuid = self.plugin_uuid.clone();
        let view_id = self.view_id.clone();
        let pending = Arc::clone(&self.pending);
        let repaint = Arc::clone(&self.repaint_ctx);
        std::thread::spawn(move || {
            let ctx = CancelToken::new().with_timeout(Duration::from_secs(6));
            let res = mgr
                .render_view(&ctx, &uuid, &view_id)
                .map_err(|e| e.to_string());
            pending.lock().push(PendingHostMsg::RenderResult(res));
            if let Some(c) = repaint.lock().as_ref() {
                c.request_repaint();
            }
        });
    }
}

impl Drop for PluginTabHost {
    fn drop(&mut self) {
        if let Some(id) = self.ui_sub_id.take() {
            self.mgr.unsubscribe_ui_update(id);
        }
        if let Some(id) = self.state_sub_id.take() {
            self.mgr.unsubscribe_status_change(id);
        }
    }
}
