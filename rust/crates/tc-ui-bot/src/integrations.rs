//! OBS & Streamer.bot integrations sub-tab: OBS WebSocket v5 settings & controls,
//! Streamer.bot WebSocket compatibility server/bridge, C# sidecar status, and `.sb` importer trigger.

use egui::{RichText, Ui};
use tc_config::{Config, SECRET_OBS_PASSWORD};
use tc_obs::{ClientStatus as ObsClientStatus, ConnectionState as ObsConnState};
use tc_ui_kit::{
    badge_pill, badge_pill_small, callout_banner, form_row, primary_button, row_card,
    section_card_with_header_right, subgroup_box, toggle_switch, BadgeTone, UiContext, UiEvent,
    COLOR_DISABLED_SLATE, COLOR_SKY_SOFT,
};

/// UI state for the OBS & Streamer.bot sub-tab.
#[derive(Debug, Clone, Default)]
pub struct IntegrationsTabState {
    pub obs_password_draft: String,
    pub obs_password_loaded: bool,
    pub show_obs_password: bool,
    pub sb_server_pw_draft: String,
    pub sb_bridge_pw_draft: String,
    pub sb_passwords_loaded: bool,
    pub show_sb_passwords: bool,
    pub last_bridge_test_msg: Option<String>,
}

impl IntegrationsTabState {
    pub fn ensure_secrets_loaded(&mut self, ctx: &UiContext) {
        if !self.obs_password_loaded {
            self.obs_password_draft = ctx
                .session
                .secrets()
                .get(SECRET_OBS_PASSWORD)
                .unwrap_or_default();
            self.obs_password_loaded = true;
        }
        if !self.sb_passwords_loaded {
            self.sb_server_pw_draft = ctx.session.streamerbot_server_password();
            self.sb_bridge_pw_draft = ctx.session.streamerbot_bridge_password();
            self.sb_passwords_loaded = true;
        }
    }

    /// Returns `(config_changed, open_sb_import_dialog)`.
    pub fn ui(
        &mut self,
        ui: &mut Ui,
        ctx: &mut UiContext,
        full_cfg: &mut Config,
        obs_status: &ObsClientStatus,
    ) -> (bool, bool) {
        self.ensure_secrets_loaded(ctx);
        let mut changed = false;
        let mut open_importer = false;

        // ── OBS Studio WebSocket v5 Card ──
        let (obs_lbl, obs_tone) = obs_status_badge(obs_status.state);
        section_card_with_header_right(
            ui,
            "OBS Studio WebSocket v5",
            "Connect to OBS Studio (Tools -> WebSocket Server Settings) for scene, source, mute, and stream automation.",
            |ui| {
                badge_pill(ui, obs_lbl, obs_tone);
            },
            |ui| {
                if !obs_status.obs_version.is_empty() || !obs_status.web_socket_version.is_empty() {
                    ui.label(
                        RichText::new(format!(
                            "Connected: OBS {} / WS {} ({})",
                            obs_status.obs_version,
                            obs_status.web_socket_version,
                            obs_status.address
                        ))
                        .size(12.0)
                        .color(COLOR_SKY_SOFT),
                    );
                    ui.add_space(4.0);
                }
                if !obs_status.last_error.is_empty() {
                    callout_banner(ui, &obs_status.last_error, BadgeTone::Rose);
                    ui.add_space(4.0);
                }

                form_row(ui, 130.0, "Enable OBS Client", |ui| {
                    changed |= toggle_switch(ui, &mut full_cfg.bot.obs.enabled).changed();
                    ui.add_space(16.0);
                    changed |= ui
                        .checkbox(&mut full_cfg.bot.obs.auto_reconnect, "Auto-reconnect")
                        .changed();
                });
                form_row(ui, 130.0, "Host / Port", |ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut full_cfg.bot.obs.host)
                                .desired_width(180.0),
                        )
                        .changed();
                    ui.label(":");
                    changed |= ui
                        .add(egui::DragValue::new(&mut full_cfg.bot.obs.port).range(1..=65535))
                        .changed();
                });
                form_row(ui, 130.0, "Password", |ui| {
                    let resp = ui.add(
                        egui::TextEdit::singleline(&mut self.obs_password_draft)
                            .password(!self.show_obs_password)
                            .hint_text("Stored in OS keyring")
                            .desired_width(220.0),
                    );
                    if resp.changed() {
                        let _ = ctx
                            .session
                            .secrets()
                            .set(SECRET_OBS_PASSWORD, self.obs_password_draft.trim());
                    }
                    if ui
                        .small_button(if self.show_obs_password { "Hide" } else { "Show" })
                        .clicked()
                    {
                        self.show_obs_password = !self.show_obs_password;
                    }
                });

                ui.add_space(4.0);
                ui.horizontal(|ui| {
                    if primary_button(ui, "Connect OBS").clicked() {
                        let _ = ctx
                            .session
                            .secrets()
                            .set(SECRET_OBS_PASSWORD, self.obs_password_draft.trim());
                        if let Some(engine) = ctx.session.bot_engine() {
                            let bus = ctx.bus.clone();
                            ctx.spawn(async move {
                                match engine.connect_obs().await {
                                    Ok(()) => {
                                        bus.send(UiEvent::ObsStatus(engine.obs_client().status()));
                                    }
                                    Err(e) => {
                                        bus.send(UiEvent::Toast {
                                            kind: tc_ui_kit::ToastKind::Error,
                                            message: format!("OBS connect failed: {e}"),
                                        });
                                        bus.send(UiEvent::ObsStatus(engine.obs_client().status()));
                                    }
                                }
                            });
                        } else {
                            ctx.toast_warn("Bot engine is not running in this session.");
                        }
                    }
                    if ui.button("Disconnect").clicked() {
                        if let Some(engine) = ctx.session.bot_engine() {
                            let bus = ctx.bus.clone();
                            ctx.spawn(async move {
                                engine.disconnect_obs().await;
                                bus.send(UiEvent::ObsStatus(engine.obs_client().status()));
                            });
                        }
                    }
                    if ui.button("Refresh Inventory").clicked() {
                        if let Some(obs) = ctx.session.obs_client() {
                            let bus = ctx.bus.clone();
                            ctx.spawn(async move {
                                let _ = obs.list_scenes(true).await;
                                let _ = obs.list_inputs(true).await;
                                let _ = obs.list_transitions(true).await;
                                bus.send(UiEvent::StatusMessage(
                                    "Refreshed OBS discovery inventory.".to_string(),
                                ));
                            });
                        }
                    }
                });

                if let Some(obs) = ctx.session.obs_client() {
                    let snap = obs.discovery_snapshot();
                    ui.add_space(6.0);
                    subgroup_box(ui, |ui| {
                        ui.label(
                            RichText::new(format!(
                                "Cached Inventory: {} scene(s), {} input(s), {} transition(s) — Program: {}",
                                snap.scenes.len(),
                                snap.inputs.len(),
                                snap.transitions.len(),
                                if snap.current_scene.is_empty() {
                                    "(none)"
                                } else {
                                    snap.current_scene.as_str()
                                }
                            ))
                            .size(11.5)
                            .color(COLOR_DISABLED_SLATE),
                        );
                    });
                }
            },
        );

        ui.add_space(10.0);

        // ── Streamer.bot Compatibility Server, Bridge & Importer ──
        let sidecar_status = ctx.session.csharp_sidecar_status();
        let sidecar_badge = if sidecar_status.is_some() {
            ("C# Sidecar Found", BadgeTone::Emerald)
        } else {
            ("C# Sidecar Absent", BadgeTone::Slate)
        };
        section_card_with_header_right(
            ui,
            "Streamer.bot Compatibility & Importer",
            "Host a Streamer.bot-compatible WebSocket server, bridge to a running Streamer.bot instance, or import .sb / JSON packages.",
            |ui| {
                badge_pill(ui, sidecar_badge.0, sidecar_badge.1);
            },
            |ui| {
                ui.horizontal(|ui| {
                    if primary_button(ui, "Import Streamer.bot Export (.sb / JSON)...").clicked() {
                        open_importer = true;
                    }
                    ui.label(
                        RichText::new(format!(
                            "{} imported C# script(s)",
                            full_cfg.bot.csharp_scripts.len()
                        ))
                        .size(12.0)
                        .color(COLOR_DISABLED_SLATE),
                    );
                });
                ui.add_space(8.0);

                // Inbound server settings
                subgroup_box(ui, |ui| {
                    ui.label(
                        RichText::new("Inbound WebSocket Compatibility Server")
                            .strong()
                            .size(12.5)
                            .color(COLOR_SKY_SOFT),
                    );
                    form_row(ui, 130.0, "Server Enabled", |ui| {
                        changed |=
                            toggle_switch(ui, &mut full_cfg.bot.streamerbot.server_enabled)
                                .changed();
                        ui.add_space(12.0);
                        changed |= ui
                            .checkbox(
                                &mut full_cfg.bot.streamerbot.dedicated_listener,
                                "Dedicated Listener",
                            )
                            .changed();
                        changed |= ui
                            .checkbox(&mut full_cfg.bot.streamerbot.debug_logging, "Debug Logging")
                            .changed();
                    });
                    form_row(ui, 130.0, "Bind Host / Port", |ui| {
                        changed |= ui
                            .add(
                                egui::TextEdit::singleline(
                                    &mut full_cfg.bot.streamerbot.server_host,
                                )
                                .desired_width(160.0),
                            )
                            .changed();
                        ui.label(":");
                        changed |= ui
                            .add(
                                egui::DragValue::new(&mut full_cfg.bot.streamerbot.server_port)
                                    .range(1..=65535),
                            )
                            .changed();
                    });
                    form_row(ui, 130.0, "Server Password", |ui| {
                        if ui
                            .add(
                                egui::TextEdit::singleline(&mut self.sb_server_pw_draft)
                                    .password(!self.show_sb_passwords)
                                    .desired_width(200.0),
                            )
                            .changed()
                        {
                            let _ = ctx
                                .session
                                .set_streamerbot_server_password(&self.sb_server_pw_draft);
                        }
                        if ui
                            .small_button(if self.show_sb_passwords { "Hide" } else { "Show" })
                            .clicked()
                        {
                            self.show_sb_passwords = !self.show_sb_passwords;
                        }
                    });
                });

                ui.add_space(6.0);

                // Outbound bridge settings
                subgroup_box(ui, |ui| {
                    ui.label(
                        RichText::new("Outbound Streamer.bot Bridge")
                            .strong()
                            .size(12.5)
                            .color(COLOR_SKY_SOFT),
                    );
                    form_row(ui, 130.0, "Bridge Enabled", |ui| {
                        changed |=
                            toggle_switch(ui, &mut full_cfg.bot.streamerbot.bridge_enabled)
                                .changed();
                        ui.add_space(12.0);
                        changed |= ui
                            .checkbox(
                                &mut full_cfg.bot.streamerbot.bridge_auto_reconnect,
                                "Auto-reconnect",
                            )
                            .changed();
                        changed |= ui
                            .checkbox(
                                &mut full_cfg.bot.streamerbot.bridge_forward_events,
                                "Forward Events",
                            )
                            .changed();
                    });
                    form_row(ui, 130.0, "Target Endpoint", |ui| {
                        changed |= ui
                            .add(
                                egui::TextEdit::singleline(
                                    &mut full_cfg.bot.streamerbot.bridge_host,
                                )
                                .desired_width(140.0),
                            )
                            .changed();
                        ui.label(":");
                        changed |= ui
                            .add(
                                egui::DragValue::new(&mut full_cfg.bot.streamerbot.bridge_port)
                                    .range(1..=65535),
                            )
                            .changed();
                        changed |= ui
                            .add(
                                egui::TextEdit::singleline(
                                    &mut full_cfg.bot.streamerbot.bridge_endpoint,
                                )
                                .desired_width(90.0),
                            )
                            .changed();
                    });
                    form_row(ui, 130.0, "Bridge Password", |ui| {
                        if ui
                            .add(
                                egui::TextEdit::singleline(&mut self.sb_bridge_pw_draft)
                                    .password(!self.show_sb_passwords)
                                    .desired_width(200.0),
                            )
                            .changed()
                        {
                            let _ = ctx
                                .session
                                .set_streamerbot_bridge_password(&self.sb_bridge_pw_draft);
                        }
                    });
                    ui.horizontal(|ui| {
                        if ui.button("Connect Bridge").clicked() {
                            let sess = std::sync::Arc::clone(&ctx.session);
                            let bus = ctx.bus.clone();
                            ctx.spawn(async move {
                                match sess.connect_streamerbot_bridge().await {
                                    Ok(()) => bus.send(UiEvent::Toast {
                                        kind: tc_ui_kit::ToastKind::Success,
                                        message: "Connected to Streamer.bot bridge.".to_string(),
                                    }),
                                    Err(e) => bus.send(UiEvent::Toast {
                                        kind: tc_ui_kit::ToastKind::Error,
                                        message: format!("Streamer.bot bridge error: {e}"),
                                    }),
                                }
                            });
                        }
                        if ui.button("Disconnect").clicked() {
                            let sess = std::sync::Arc::clone(&ctx.session);
                            ctx.spawn(async move {
                                sess.disconnect_streamerbot_bridge().await;
                            });
                        }
                    });
                    if let Some(ref msg) = self.last_bridge_test_msg {
                        ui.label(RichText::new(msg).size(11.5).color(COLOR_DISABLED_SLATE));
                    }
                });

                if !full_cfg.bot.csharp_scripts.is_empty() {
                    ui.add_space(6.0);
                    ui.label(
                        RichText::new(format!(
                            "Imported C# Scripts ({})",
                            full_cfg.bot.csharp_scripts.len()
                        ))
                        .strong()
                        .size(12.0),
                    );
                    for sc in &full_cfg.bot.csharp_scripts {
                        row_card(ui, |ui| {
                            ui.horizontal(|ui| {
                                badge_pill_small(ui, "C#", BadgeTone::Purple);
                                ui.label(
                                    RichText::new(if sc.name.is_empty() {
                                        &sc.id
                                    } else {
                                        &sc.name
                                    })
                                    .strong()
                                    .size(12.0),
                                );
                                if !sc.action_name.is_empty() {
                                    ui.label(
                                        RichText::new(format!("({})", sc.action_name))
                                            .size(11.0)
                                            .color(COLOR_DISABLED_SLATE),
                                    );
                                }
                            });
                        });
                        ui.add_space(2.0);
                    }
                }
            },
        );

        (changed, open_importer)
    }
}

pub fn obs_status_badge(state: ObsConnState) -> (&'static str, BadgeTone) {
    match state {
        ObsConnState::Connected => ("OBS Connected", BadgeTone::Emerald),
        ObsConnState::Connecting => ("Connecting...", BadgeTone::Amber),
        ObsConnState::Error => ("OBS Error", BadgeTone::Rose),
        ObsConnState::Disconnected => ("OBS Offline", BadgeTone::Slate),
    }
}
