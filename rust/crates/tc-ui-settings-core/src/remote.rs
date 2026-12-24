//! Remote processing settings view: worker URL/token, live Test & Save probe,
//! LAN discovery, per-model routing (local vs remote), live VRAM `stacked_impact_bar`,
//! Multi-Ollama status card, model sync, and health pills updated by `UiEvent::RemoteStatus`.

use std::sync::Arc;
use std::time::Duration;

use egui::{Key, RichText, Ui};
use tc_app::Session;
use tc_config::{ALL_REMOTE_TTS_MODELS, DEFAULT_OLLAMA_MODEL};
use tc_remote::{
    discover_servers, normalize_endpoint, test_connection, DiscoveryBeacon, InfoResponse,
    DEFAULT_DISCOVERY_PORT,
};
use tc_ui_kit::{
    badge_pill, badge_pill_small, callout_banner, form_row, metric_tile, primary_button, row_card,
    section_card, section_card_with_header_right, stacked_impact_bar, subsection_header, svg_icon,
    toggle_switch, BadgeTone, ImpactSegment, SvgIcon, ToastKind, UiContext, UiEvent,
    COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
};

use crate::common::{apply_config_update, masked_secret_edit};

/// Remote LAN GPU / Cloud worker offloading settings view.
pub struct RemoteSettingsView {
    session: Arc<Session>,
    enabled: bool,
    endpoint_url: String,
    auth_token: String,
    reveal_token: bool,
    offload_tts: bool,
    tts_models: Vec<String>,
    offload_stt: bool,
    offload_translate: bool,
    fallback_to_local: bool,
    translate_model: String,
    // Live status updated via UiEvent::RemoteStatus
    connected: bool,
    last_info: InfoResponse,
    last_err: String,
    // Async action feedback & busy indicators
    testing: Arc<parking_lot::Mutex<bool>>,
    test_feedback: Arc<parking_lot::Mutex<Option<(bool, String)>>>,
    syncing_models: Arc<parking_lot::Mutex<bool>>,
    // LAN discovery results
    discovered: Arc<parking_lot::Mutex<Vec<DiscoveryBeacon>>>,
    discovering: Arc<parking_lot::Mutex<bool>>,
}

impl RemoteSettingsView {
    /// Creates a new [`RemoteSettingsView`] initialized from `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            enabled: false,
            endpoint_url: String::new(),
            auth_token: String::new(),
            reveal_token: false,
            offload_tts: true,
            tts_models: vec!["kokoro".into()],
            offload_stt: true,
            offload_translate: true,
            fallback_to_local: true,
            translate_model: DEFAULT_OLLAMA_MODEL.into(),
            connected: false,
            last_info: InfoResponse::default(),
            last_err: String::new(),
            testing: Arc::new(parking_lot::Mutex::new(false)),
            test_feedback: Arc::new(parking_lot::Mutex::new(None)),
            syncing_models: Arc::new(parking_lot::Mutex::new(false)),
            discovered: Arc::new(parking_lot::Mutex::new(Vec::new())),
            discovering: Arc::new(parking_lot::Mutex::new(false)),
        };
        view.sync_from_config();
        view
    }

    /// Returns whether the remote worker is currently marked connected.
    pub fn is_connected(&self) -> bool {
        self.connected
    }

    /// Returns the most recent worker telemetry received via [`UiEvent::RemoteStatus`].
    pub fn last_info(&self) -> &InfoResponse {
        &self.last_info
    }

    /// Returns the most recent remote connection error string.
    pub fn last_error(&self) -> &str {
        &self.last_err
    }

    /// Reloads all widget state from `session.config()` and secrets store.
    pub fn sync_from_config(&mut self) {
        let rc = self.session.remote_config();
        self.enabled = rc.enabled;
        self.endpoint_url = rc.endpoint_url.clone();
        self.auth_token = self.session.remote_auth_token();
        self.offload_tts = rc.offload_tts;
        self.tts_models = rc.effective_tts_models();
        self.offload_stt = rc.offload_stt;
        self.offload_translate = rc.offload_translate;
        self.fallback_to_local = rc.fallback_to_local;
        self.translate_model = if rc.translate_model.trim().is_empty() {
            DEFAULT_OLLAMA_MODEL.into()
        } else {
            rc.translate_model
        };
        if let Some(cli) = self.session.remote_client() {
            let (conn, info, err) = cli.status();
            self.connected = conn;
            self.last_info = info;
            self.last_err = err;
        }
    }

    /// Handles incoming reactive UI events, updating health/VRAM/Ollama telemetry.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::ConfigChanged => self.sync_from_config(),
            UiEvent::RemoteStatus {
                connected,
                info,
                err,
            } => {
                self.connected = *connected;
                self.last_info = info.clone();
                self.last_err = err.clone();
            }
            _ => {}
        }
    }

    /// Persists settings to config + keyring and asynchronously reconciles the live
    /// `RemoteClient`, `FailoverEngine`, STT, and translation routing.
    ///
    /// When `run_test` is true and an endpoint is configured, also runs an active
    /// `test_connection` health probe and displays RTT + provider feedback.
    pub fn apply_and_reconcile(&self, ctx: &mut UiContext, run_test: bool) {
        let en = self.enabled;
        let url = self.endpoint_url.trim().to_string();
        let token = self.auth_token.trim().to_string();
        let offload_tts = self.offload_tts;
        let models = self.tts_models.clone();
        let offload_stt = self.offload_stt;
        let offload_tr = self.offload_translate;
        let fallback = self.fallback_to_local;
        let tr_model = self.translate_model.trim().to_string();

        if let Err(err) = self.session.set_remote_auth_token(&token) {
            ctx.toast_error(format!("Failed to save auth token: {err}"));
        }

        let saved = apply_config_update(&self.session, ctx, "remote settings", |c| {
            c.remote.enabled = en;
            c.remote.endpoint_url = url.clone();
            // Keep inline auth token cleared when stored in the session secret store.
            c.remote.auth_token.clear();
            c.remote.offload_tts = offload_tts;
            c.remote.tts_models = models;
            c.remote.offload_stt = offload_stt;
            c.remote.offload_translate = offload_tr;
            c.remote.fallback_to_local = fallback;
            c.remote.translate_model = tr_model;
        });
        if !saved {
            return;
        }

        if run_test && url.is_empty() {
            *self.test_feedback.lock() = Some((false, "Enter a worker endpoint URL first.".into()));
            ctx.toast_warn("Enter a remote server URL first");
            return;
        }

        let sess = Arc::clone(&self.session);
        let bus = ctx.bus.clone();
        let testing = Arc::clone(&self.testing);
        let feedback = Arc::clone(&self.test_feedback);
        if run_test {
            *testing.lock() = true;
            *feedback.lock() = None;
            bus.send(UiEvent::StatusMessage(format!(
                "Probing remote worker {url}..."
            )));
        }

        ctx.spawn(async move {
            if let Err(err) = sess.reconcile_remote_connection().await {
                if run_test {
                    *testing.lock() = false;
                    *feedback.lock() =
                        Some((false, format!("Invalid remote configuration: {err}")));
                }
                bus.send(UiEvent::Toast {
                    kind: ToastKind::Error,
                    message: format!("Remote processing error: {err}"),
                });
                bus.send(UiEvent::StatusMessage(format!(
                    "Remote configuration error: {err}"
                )));
                return;
            }

            if run_test && !url.is_empty() {
                match test_connection(&url, &token, Duration::from_secs(5)).await {
                    Ok((info, rtt)) => {
                        let msg = format!(
                            "Connected to {url} ({}, {}ms)",
                            if info.state.is_empty() {
                                "ready"
                            } else {
                                &info.state
                            },
                            rtt.as_millis()
                        );
                        if let Some(cli) = sess.remote_client() {
                            cli.update_info_from_response(info.clone());
                            let sess_bg = Arc::clone(&sess);
                            tokio::spawn(async move {
                                let _ = tokio::time::timeout(
                                    Duration::from_secs(10),
                                    sess_bg.ensure_remote_models(),
                                )
                                .await;
                            });
                        }
                        *feedback.lock() = Some((true, msg.clone()));
                        *testing.lock() = false;
                        bus.send(UiEvent::RemoteStatus {
                            connected: true,
                            info,
                            err: String::new(),
                        });
                        bus.send(UiEvent::Toast {
                            kind: ToastKind::Success,
                            message: msg.clone(),
                        });
                        bus.send(UiEvent::StatusMessage(msg));
                    }
                    Err(err) => {
                        let msg = format!("Connection failed: {err}");
                        *feedback.lock() = Some((false, msg.clone()));
                        *testing.lock() = false;
                        bus.send(UiEvent::Toast {
                            kind: ToastKind::Error,
                            message: msg.clone(),
                        });
                        bus.send(UiEvent::StatusMessage(msg));
                    }
                }
            } else if let Some(cli) = sess.remote_client() {
                let (conn, info, err) = cli.status();
                bus.send(UiEvent::RemoteStatus {
                    connected: conn,
                    info,
                    err,
                });
            } else {
                bus.send(UiEvent::RemoteStatus {
                    connected: false,
                    info: InfoResponse::default(),
                    err: String::new(),
                });
            }
        });
    }

    /// Renders the Remote Processing settings view.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        egui::ScrollArea::vertical()
            .id_salt("settings_remote_scroll")
            .show(ui, |ui| {
                // 1. Remote Worker Connection & Health
                let (health_label, health_icon, health_tone) = if !self.enabled {
                    ("Disabled".into(), SvgIcon::NodeDisabled, BadgeTone::Slate)
                } else if self.connected {
                    let label = if self.last_info.state.is_empty() {
                        "Connected".into()
                    } else {
                        format!("Connected ({})", self.last_info.state)
                    };
                    (label, SvgIcon::NodeHealthy, BadgeTone::Emerald)
                } else if !self.last_err.is_empty() {
                    (
                        "Offline / Error".into(),
                        SvgIcon::NodeBackoff,
                        BadgeTone::Rose,
                    )
                } else {
                    (
                        "Connecting...".into(),
                        SvgIcon::NodeBackoff,
                        BadgeTone::Amber,
                    )
                };

                let is_testing = *self.testing.lock();
                let origin_icon = if self.enabled && self.connected {
                    SvgIcon::OriginRemote
                } else {
                    SvgIcon::OriginLocal
                };
                let mut trigger_save = false;
                let mut trigger_test = false;

                section_card_with_header_right(
                    ui,
                    "Remote Processing Worker (LAN GPU / Cloud)",
                    "Offload neural TTS, Whisper STT, and Ollama translation to another machine",
                    |ui| {
                        badge_pill(ui, &health_label, health_tone);
                        svg_icon(ui, health_icon, egui::Vec2::splat(16.0));
                        svg_icon(ui, origin_icon, egui::Vec2::splat(16.0));
                    },
                    |ui| {
                        form_row(ui, 200.0, "Enable Remote Offload:", |ui| {
                            if toggle_switch(ui, &mut self.enabled).changed() {
                                trigger_save = true;
                            }
                        });
                        form_row(ui, 200.0, "Worker Endpoint URL:", |ui| {
                            ui.horizontal(|ui| {
                                let resp = ui.add(
                                    egui::TextEdit::singleline(&mut self.endpoint_url)
                                        .hint_text("http://192.168.1.50:8770")
                                        .desired_width(300.0),
                                );
                                if resp.lost_focus() && ui.input(|i| i.key_pressed(Key::Enter)) {
                                    trigger_test = true;
                                }
                                let btn_lbl = if is_testing {
                                    "Testing..."
                                } else {
                                    "Test & Save"
                                };
                                if ui
                                    .add_enabled(!is_testing, egui::Button::new(btn_lbl))
                                    .clicked()
                                {
                                    trigger_test = true;
                                }
                            });
                        });
                        form_row(ui, 200.0, "Auth Token:", |ui| {
                            let _ = masked_secret_edit(
                                ui,
                                "remote_auth_token",
                                &mut self.auth_token,
                                &mut self.reveal_token,
                                "optional bearer token",
                                240.0,
                            );
                        });
                        form_row(ui, 200.0, "Fallback to Local on Error:", |ui| {
                            if toggle_switch(ui, &mut self.fallback_to_local).changed() {
                                trigger_save = true;
                            }
                        });
                        if let Some((ok, msg)) = self.test_feedback.lock().clone() {
                            ui.add_space(4.0);
                            callout_banner(
                                ui,
                                &msg,
                                if ok {
                                    BadgeTone::Emerald
                                } else {
                                    BadgeTone::Rose
                                },
                            );
                        }
                        if !self.last_err.is_empty() && !self.connected {
                            ui.add_space(4.0);
                            callout_banner(
                                ui,
                                &format!("Worker error: {}", self.last_err),
                                BadgeTone::Rose,
                            );
                        }
                    },
                );

                if trigger_test {
                    self.apply_and_reconcile(ctx, true);
                } else if trigger_save {
                    self.apply_and_reconcile(ctx, false);
                }

                ui.add_space(10.0);

                // 2. Per-Model Routing (Local vs Remote)
                let mut routing_changed = false;
                section_card(
                    ui,
                    "Subsystem & Per-Model Routing",
                    "Choose which subsystems and TTS model packs run on the remote worker",
                    |ui| {
                        form_row(ui, 200.0, "Offload TTS Synthesis:", |ui| {
                            routing_changed |= toggle_switch(ui, &mut self.offload_tts).changed();
                        });
                        form_row(ui, 200.0, "Offload STT (Whisper):", |ui| {
                            routing_changed |= toggle_switch(ui, &mut self.offload_stt).changed();
                        });
                        form_row(ui, 200.0, "Offload Translation:", |ui| {
                            routing_changed |=
                                toggle_switch(ui, &mut self.offload_translate).changed();
                        });
                        if self.offload_tts {
                            ui.add_space(4.0);
                            subsection_header(ui, "Remote TTS Model Families");
                            ui.horizontal_wrapped(|ui| {
                                for &fam in ALL_REMOTE_TTS_MODELS {
                                    let mut is_remote = self.tts_models.iter().any(|m| m == fam);
                                    if ui.checkbox(&mut is_remote, fam).changed() {
                                        if is_remote {
                                            if !self.tts_models.iter().any(|m| m == fam) {
                                                self.tts_models.push(fam.to_string());
                                            }
                                        } else {
                                            self.tts_models.retain(|m| m != fam);
                                        }
                                        routing_changed = true;
                                    }
                                    ui.add_space(10.0);
                                }
                            });
                        }
                    },
                );
                if routing_changed {
                    self.apply_and_reconcile(ctx, false);
                }

                ui.add_space(10.0);

                // 3. Live VRAM & Multi-Ollama Status Card
                let is_syncing = *self.syncing_models.lock();
                let mut trigger_sync_models = false;
                section_card_with_header_right(
                    ui,
                    "Worker Telemetry & Multi-Ollama Status",
                    "Live GPU VRAM usage, loaded models, and active translation backend",
                    |ui| {
                        let enabled = self.connected && !is_syncing;
                        if ui
                            .add_enabled(
                                enabled,
                                egui::Button::new(if is_syncing {
                                    "Syncing..."
                                } else {
                                    "Sync Models Now"
                                }),
                            )
                            .clicked()
                        {
                            trigger_sync_models = true;
                        }
                    },
                    |ui| {
                        if let Some(gpu) = &self.last_info.gpu {
                            let total = gpu.vram_total_mb.max(1) as f32;
                            let used = gpu.vram_used_mb.max(0) as f32;
                            let frac = (used / total).clamp(0.0, 1.0);
                            subsection_header(ui, &format!("GPU VRAM — {}", gpu.name));
                            stacked_impact_bar(
                                ui,
                                &[ImpactSegment {
                                    family_id: "kokoro".into(),
                                    label: format!("{:.0} / {:.0} MB", used, total),
                                    fraction: frac,
                                    value_text: format!("{:.0} MB", used),
                                }],
                                &format!(
                                    "{:.1} / {:.1} GB VRAM used",
                                    used / 1024.0,
                                    total / 1024.0
                                ),
                            );
                            ui.label(
                                RichText::new(format!(
                                    "{:.1} GB used of {:.1} GB VRAM ({:.0}%)",
                                    used / 1024.0,
                                    total / 1024.0,
                                    frac * 100.0
                                ))
                                .size(12.0)
                                .color(COLOR_SLATE_MUTED),
                            );
                        } else {
                            ui.label(
                                RichText::new("No GPU telemetry reported yet.")
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        }

                        ui.add_space(8.0);
                        ui.horizontal(|ui| {
                            metric_tile(
                                ui,
                                "Active Clients",
                                &self.last_info.active_clients.to_string(),
                                BadgeTone::Sky,
                            );
                            let ollama_model = if self.last_info.translate_model.is_empty() {
                                self.translate_model.as_str()
                            } else {
                                self.last_info.translate_model.as_str()
                            };
                            metric_tile(
                                ui,
                                "Ollama Translate Model",
                                ollama_model,
                                if self.last_info.capabilities.translate {
                                    BadgeTone::Emerald
                                } else {
                                    BadgeTone::Slate
                                },
                            );
                            metric_tile(
                                ui,
                                "Provider",
                                if self.last_info.provider.is_empty() {
                                    "—"
                                } else {
                                    &self.last_info.provider
                                },
                                BadgeTone::Purple,
                            );
                        });

                        if !self.last_info.models.is_empty() {
                            ui.add_space(8.0);
                            subsection_header(ui, "Loaded Models");
                            for st in self.last_info.models.values() {
                                row_card(ui, |ui| {
                                    ui.horizontal(|ui| {
                                        ui.label(
                                            RichText::new(format!("{}:{}", st.kind, st.id))
                                                .monospace()
                                                .color(COLOR_SKY_SOFT),
                                        );
                                        let tone = match st.status.as_str() {
                                            "ready" => BadgeTone::Emerald,
                                            "downloading" | "loading" | "updating" => {
                                                BadgeTone::Sky
                                            }
                                            "error" => BadgeTone::Rose,
                                            _ => BadgeTone::Slate,
                                        };
                                        badge_pill_small(ui, &st.status, tone);
                                        if !st.provider.is_empty() {
                                            ui.label(
                                                RichText::new(&st.provider)
                                                    .size(11.5)
                                                    .color(COLOR_DISABLED_SLATE),
                                            );
                                        }
                                    });
                                });
                            }
                        }
                    },
                );
                if trigger_sync_models {
                    let sess = Arc::clone(&self.session);
                    let bus = ctx.bus.clone();
                    let syncing = Arc::clone(&self.syncing_models);
                    *syncing.lock() = true;
                    bus.send(UiEvent::StatusMessage(
                        "Syncing required models & custom blends to remote worker...".into(),
                    ));
                    ctx.spawn(async move {
                        match sess.ensure_remote_models().await {
                            Ok(info) => {
                                *syncing.lock() = false;
                                bus.send(UiEvent::RemoteStatus {
                                    connected: true,
                                    info,
                                    err: String::new(),
                                });
                                bus.send(UiEvent::Toast {
                                    kind: ToastKind::Success,
                                    message: "Remote worker models synced.".into(),
                                });
                                bus.send(UiEvent::StatusMessage(
                                    "Remote worker models synced.".into(),
                                ));
                            }
                            Err(err) => {
                                *syncing.lock() = false;
                                bus.send(UiEvent::Toast {
                                    kind: ToastKind::Error,
                                    message: format!("Model sync failed: {err}"),
                                });
                                bus.send(UiEvent::StatusMessage(format!(
                                    "Model sync failed: {err}"
                                )));
                            }
                        }
                    });
                }

                ui.add_space(10.0);

                // 4. LAN Worker Discovery
                let is_scanning = *self.discovering.lock();
                let mut start_scan = false;
                let mut picked_url: Option<String> = None;
                section_card_with_header_right(
                    ui,
                    "LAN Worker Discovery",
                    "Broadcast UDP probe to locate TownCrier GPU workers on your local network",
                    |ui| {
                        if ui
                            .add_enabled(
                                !is_scanning,
                                egui::Button::new(if is_scanning {
                                    "Scanning..."
                                } else {
                                    "Scan LAN"
                                }),
                            )
                            .clicked()
                        {
                            start_scan = true;
                        }
                    },
                    |ui| {
                        let beacons = self.discovered.lock().clone();
                        if beacons.is_empty() {
                            ui.label(
                                RichText::new(
                                    "No LAN workers discovered yet. Click Scan LAN to search.",
                                )
                                .size(12.0)
                                .color(COLOR_DISABLED_SLATE),
                            );
                        } else {
                            for b in &beacons {
                                row_card(ui, |ui| {
                                    ui.horizontal(|ui| {
                                        ui.vertical(|ui| {
                                            ui.label(RichText::new(&b.name).strong());
                                            ui.label(
                                                RichText::new(format!("{}  •  {}", b.url, b.state))
                                                    .size(11.5)
                                                    .color(COLOR_DISABLED_SLATE),
                                            );
                                        });
                                        ui.with_layout(
                                            egui::Layout::right_to_left(egui::Align::Center),
                                            |ui| {
                                                if primary_button(ui, "Use Worker").clicked() {
                                                    picked_url = Some(b.url.clone());
                                                }
                                            },
                                        );
                                    });
                                });
                            }
                        }
                    },
                );
                if let Some(url) = picked_url {
                    let prev_norm = normalize_endpoint(self.endpoint_url.trim()).ok();
                    let next_norm = normalize_endpoint(url.trim()).ok();
                    if prev_norm.is_some()
                        && next_norm.is_some()
                        && prev_norm != next_norm
                        && !self.auth_token.trim().is_empty()
                    {
                        self.auth_token.clear();
                        ctx.toast_info("Cleared previous auth token for new remote worker");
                    }
                    self.endpoint_url = url;
                    self.enabled = true;
                    self.apply_and_reconcile(ctx, true);
                }
                if start_scan {
                    let list_slot = Arc::clone(&self.discovered);
                    let busy_slot = Arc::clone(&self.discovering);
                    let bus = ctx.bus.clone();
                    *busy_slot.lock() = true;
                    bus.send(UiEvent::StatusMessage(
                        "Scanning LAN for TownCrier remote workers...".into(),
                    ));
                    ctx.spawn(async move {
                        let found =
                            discover_servers(DEFAULT_DISCOVERY_PORT, Duration::from_millis(1200))
                                .await
                                .unwrap_or_default();
                        let count = found.len();
                        *list_slot.lock() = found;
                        *busy_slot.lock() = false;
                        if count == 0 {
                            bus.send(UiEvent::StatusMessage(
                                "No TownCrier remote workers responded on UDP :8771.".into(),
                            ));
                        } else {
                            bus.send(UiEvent::StatusMessage(format!(
                                "Found {count} TownCrier remote worker(s) on LAN."
                            )));
                        }
                    });
                }
            });
    }
}
