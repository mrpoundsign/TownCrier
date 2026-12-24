//! OBS Browser Source URL cards and WebSocket server configuration panel.

use std::sync::Arc;

use egui::{RichText, Ui};
use tc_app::Session;
use tc_config::{normalize_overlay_mode, DEFAULT_WEBSOCKET_HOST, DEFAULT_WEBSOCKET_PORT};
use tc_ui_kit::{
    badge_pill, badge_pill_small, callout_banner, form_row, open_external_url, row_card,
    section_card_with_header_right, subgroup_box, subsection_header, toggle_switch, BadgeTone,
    UiContext, COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
};
use tc_ws::{format_masked_url, generate_auth_token};

/// Snapshot of WebSocket/OBS overlay server configuration shown in [`OverlayUrlCards`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OverlayServerState {
    pub enabled: bool,
    pub overlay_mode: String,
    pub host: String,
    pub port_text: String,
    pub auth_token: String,
    pub reveal_token: bool,
    pub reveal_ip: bool,
    pub tts_overlay_enabled: bool,
    pub chat_overlay_enabled: bool,
    pub subtitles_overlay_enabled: bool,
    pub overlay_designer_enabled: bool,
    pub server_running: bool,
    pub last_error: String,
}

impl Default for OverlayServerState {
    fn default() -> Self {
        Self {
            enabled: true,
            overlay_mode: "unified".to_string(),
            host: DEFAULT_WEBSOCKET_HOST.to_string(),
            port_text: DEFAULT_WEBSOCKET_PORT.to_string(),
            auth_token: String::new(),
            reveal_token: false,
            reveal_ip: false,
            tts_overlay_enabled: false,
            chat_overlay_enabled: false,
            subtitles_overlay_enabled: false,
            overlay_designer_enabled: false,
            server_running: false,
            last_error: String::new(),
        }
    }
}

/// One OBS Browser Source endpoint card descriptor.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OverlayUrlEntry {
    pub id: &'static str,
    pub label: &'static str,
    pub path: &'static str,
    pub url: String,
    pub masked_url: String,
    pub description: &'static str,
    pub enabled: bool,
    pub unified_only: bool,
}

/// Renders and manages OBS Browser Source URL cards and WebSocket server settings.
#[derive(Debug, Default)]
pub struct OverlayUrlCards {
    pub state: OverlayServerState,
}

impl OverlayUrlCards {
    pub fn new() -> Self {
        Self::default()
    }

    /// Refreshes local form state from the live [`Session`] config and WebSocket server.
    pub fn sync_from_session(&mut self, session: &Session) {
        let cfg = session.config_snapshot();
        let (_, tts_on, chat_on, _) = cfg.effective_websocket_features();
        let sub_on = cfg.effective_subtitles_overlay_enabled();
        let (running, last_err) = session
            .ws_server()
            .map(|srv| (srv.is_running(), srv.last_error()))
            .unwrap_or((false, String::new()));

        self.state.enabled = cfg.websocket.enabled;
        self.state.overlay_mode = normalize_overlay_mode(&cfg.websocket.overlay_mode).to_string();
        self.state.host = if cfg.websocket.host.trim().is_empty() {
            DEFAULT_WEBSOCKET_HOST.to_string()
        } else {
            cfg.websocket.host.trim().to_string()
        };
        self.state.port_text = if cfg.websocket.port > 0 && cfg.websocket.port <= 65535 {
            cfg.websocket.port.to_string()
        } else {
            DEFAULT_WEBSOCKET_PORT.to_string()
        };
        self.state.auth_token = session.websocket_auth_token();
        self.state.tts_overlay_enabled = tts_on;
        self.state.chat_overlay_enabled = chat_on;
        self.state.subtitles_overlay_enabled = sub_on;
        self.state.overlay_designer_enabled = cfg.websocket.overlay_designer_enabled;
        self.state.server_running = running;
        self.state.last_error = last_err;
    }

    /// Builds the ordered list of OBS Browser Source URL entries for the current session.
    pub fn build_url_entries(&self, session: &Session) -> Vec<OverlayUrlEntry> {
        let host_opt = session.resolve_overlay_host();
        let alias = host_opt.label.as_str();
        let is_unified = self.state.overlay_mode == "unified";

        let make = |id, label, path, description, enabled, unified_only| {
            let url = session.overlay_url(path, None);
            let masked_url = format_masked_url(&url, alias, self.state.reveal_ip);
            OverlayUrlEntry {
                id,
                label,
                path,
                url,
                masked_url,
                description,
                enabled,
                unified_only,
            }
        };

        let mut entries = vec![
            make(
                "unified",
                "Unified Overlay Canvas",
                "/overlay",
                "Single OBS Browser Source combining Now Speaking, Live Chat, Subtitles & plugin widgets",
                is_unified,
                true,
            ),
            make(
                "tts",
                "Now Speaking (TTS)",
                "/overlay/tts",
                "Standalone card showing the active TTS speaker and spoken caption",
                !is_unified && self.state.tts_overlay_enabled,
                false,
            ),
            make(
                "chat",
                "Live Chat Feed",
                "/overlay/chat",
                "Standalone scrolling chat feed with optional summary bar & TikTok likes",
                !is_unified && self.state.chat_overlay_enabled,
                false,
            ),
            make(
                "subtitles",
                "Voice Subtitles",
                "/overlay/subtitles",
                "Standalone multilingual live voice captions from local Whisper STT",
                !is_unified && self.state.subtitles_overlay_enabled,
                false,
            ),
        ];

        if self.state.overlay_designer_enabled {
            let url = session.local_overlay_url("/overlay/designer", None);
            let masked_url = format_masked_url(&url, "Localhost", true);
            entries.push(OverlayUrlEntry {
                id: "designer",
                label: "Legacy Web Overlay Designer",
                path: "/overlay/designer",
                url,
                masked_url,
                description: "Opt-in browser-based overlay designer (local loopback only)",
                enabled: true,
                unified_only: false,
            });
        }

        entries
    }

    /// Generates and persists a fresh cryptographic WebSocket auth token.
    pub fn regenerate_token(&mut self, session: &Session) -> Result<String, String> {
        let token = generate_auth_token(None)?;
        session.set_websocket_auth_token(&token)?;
        self.state.auth_token = token.clone();
        Ok(token)
    }

    /// Persists host/port changes back to [`Session`].
    pub fn apply_server_endpoint(&mut self, session: &Session) -> Result<(), String> {
        let host = if self.state.host.trim().is_empty() {
            DEFAULT_WEBSOCKET_HOST.to_string()
        } else {
            self.state.host.trim().to_string()
        };
        let port: i32 = self
            .state
            .port_text
            .trim()
            .parse::<u16>()
            .map(|p| i32::from(p.max(1)))
            .map_err(|_| "Port must be a number between 1 and 65535.".to_string())?;

        self.state.host = host.clone();
        self.state.port_text = port.to_string();
        session.update_config(|c| {
            c.websocket.host = host;
            c.websocket.port = port;
        })
    }

    /// Renders the server settings and OBS Browser Source URL cards.
    pub fn ui(&mut self, ui: &mut Ui, session: &Arc<Session>, ctx: &mut UiContext) {
        let (status_text, status_tone) = if !self.state.last_error.is_empty() {
            ("Server Error", BadgeTone::Rose)
        } else if self.state.server_running {
            ("Listening", BadgeTone::Emerald)
        } else if self.state.enabled {
            ("Stopped", BadgeTone::Amber)
        } else {
            ("Disabled", BadgeTone::Slate)
        };

        section_card_with_header_right(
            ui,
            "OBS Browser Source & WebSocket Server",
            "Local control API and tokenized OBS overlay source URLs",
            |ui| {
                badge_pill(ui, status_text, status_tone);
            },
            |ui| {
                if !self.state.last_error.is_empty() {
                    callout_banner(
                        ui,
                        &format!("WebSocket server error: {}", self.state.last_error),
                        BadgeTone::Rose,
                    );
                    ui.add_space(6.0);
                }

                subgroup_box(ui, |ui| {
                    form_row(ui, 150.0, "WebSocket Server:", |ui| {
                        let mut enabled = self.state.enabled;
                        if toggle_switch(ui, &mut enabled).changed() {
                            self.state.enabled = enabled;
                            let _ = session.update_config(|c| {
                                c.websocket.enabled = enabled;
                            });
                            ctx.set_status(if enabled {
                                "WebSocket control server enabled."
                            } else {
                                "WebSocket control server disabled."
                            });
                        }
                        ui.add_space(8.0);
                        ui.label(
                            RichText::new(if self.state.enabled {
                                "Enabled"
                            } else {
                                "Disabled"
                            })
                            .color(COLOR_SLATE_MUTED),
                        );
                    });

                    form_row(ui, 150.0, "Overlay Mode:", |ui| {
                        let is_unified = self.state.overlay_mode == "unified";
                        if ui
                            .selectable_label(is_unified, "Unified Canvas (/overlay)")
                            .clicked()
                            && !is_unified
                        {
                            self.state.overlay_mode = "unified".to_string();
                            let _ = session.update_config(|c| {
                                c.websocket.overlay_mode = "unified".to_string();
                            });
                            ctx.toast_info("Switched to Unified Canvas overlay mode.");
                        }
                        if ui
                            .selectable_label(!is_unified, "Individual Browser Sources")
                            .clicked()
                            && is_unified
                        {
                            self.state.overlay_mode = "individual".to_string();
                            let _ = session.update_config(|c| {
                                c.websocket.overlay_mode = "individual".to_string();
                            });
                            ctx.toast_info("Switched to Individual Browser Sources mode.");
                        }
                    });

                    form_row(ui, 150.0, "Bind Host & Port:", |ui| {
                        ui.add(
                            egui::TextEdit::singleline(&mut self.state.host)
                                .desired_width(140.0)
                                .hint_text(DEFAULT_WEBSOCKET_HOST),
                        );
                        ui.label(":");
                        ui.add(
                            egui::TextEdit::singleline(&mut self.state.port_text)
                                .desired_width(68.0)
                                .hint_text("8765"),
                        );
                        if ui.button("Apply Endpoint").clicked() {
                            match self.apply_server_endpoint(session) {
                                Ok(()) => {
                                    ctx.toast_success("WebSocket endpoint updated.");
                                    ctx.set_status("Updated WebSocket server host/port.");
                                }
                                Err(err) => {
                                    ctx.toast_error(err);
                                }
                            }
                        }
                        ui.checkbox(&mut self.state.reveal_ip, "Reveal LAN IP");
                    });

                    form_row(ui, 150.0, "Auth Token:", |ui| {
                        let display_tok = if self.state.auth_token.is_empty() {
                            "(none)".to_string()
                        } else if self.state.reveal_token {
                            self.state.auth_token.clone()
                        } else {
                            "••••••••••••••••••••••••".to_string()
                        };
                        ui.label(RichText::new(display_tok).monospace().color(COLOR_SKY_SOFT));
                        if ui
                            .small_button(if self.state.reveal_token {
                                "Hide"
                            } else {
                                "Show"
                            })
                            .clicked()
                        {
                            self.state.reveal_token = !self.state.reveal_token;
                        }
                        if ui.small_button("Copy Token").clicked()
                            && !self.state.auth_token.is_empty()
                        {
                            ui.ctx().copy_text(self.state.auth_token.clone());
                            ctx.toast_info("Copied WebSocket auth token to clipboard.");
                        }
                        if ui.small_button("Regenerate Token").clicked() {
                            match self.regenerate_token(session) {
                                Ok(_) => {
                                    ctx.toast_success(
                                        "Regenerated auth token — update OBS Browser Sources.",
                                    );
                                    ctx.set_status("Regenerated WebSocket auth token.");
                                }
                                Err(err) => {
                                    ctx.toast_error(format!("Failed to generate token: {err}"));
                                }
                            }
                        }
                    });

                    form_row(ui, 150.0, "Legacy Web Designer:", |ui| {
                        let mut designer = self.state.overlay_designer_enabled;
                        if toggle_switch(ui, &mut designer).changed() {
                            self.state.overlay_designer_enabled = designer;
                            let _ = session.update_config(|c| {
                                c.websocket.overlay_designer_enabled = designer;
                            });
                            if let Some(srv) = session.ws_server() {
                                srv.set_overlay_designer_enabled(designer);
                            }
                            ctx.set_status(if designer {
                                "Legacy Web Overlay Designer enabled."
                            } else {
                                "Legacy Web Overlay Designer disabled."
                            });
                        }
                        ui.label(
                            RichText::new("Opt-in /overlay/designer endpoint (loopback only)")
                                .size(11.5)
                                .color(COLOR_DISABLED_SLATE),
                        );
                    });
                });

                ui.add_space(10.0);
                ui.horizontal(|ui| {
                    subsection_header(ui, "Browser Source URLs");
                    ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                        if ui.small_button("Open Live Preview").clicked() {
                            let preview_url = session.local_overlay_url("/overlay/preview", None);
                            let _ = open_external_url(&preview_url);
                            ctx.toast_info("Opening live overlay preview in browser.");
                        }
                    });
                });
                ui.add_space(4.0);

                let entries = self.build_url_entries(session);
                for entry in entries {
                    row_card(ui, |ui| {
                        ui.horizontal(|ui| {
                            ui.vertical(|ui| {
                                ui.horizontal(|ui| {
                                    ui.spacing_mut().item_spacing.x = 8.0;
                                    ui.label(
                                        RichText::new(entry.label)
                                            .strong()
                                            .color(COLOR_CHROME_WHITE),
                                    );
                                    ui.label(
                                        RichText::new(entry.path)
                                            .monospace()
                                            .size(11.5)
                                            .color(COLOR_SKY_SOFT),
                                    );
                                    let (pill_label, tone) = if entry.enabled {
                                        ("Active", BadgeTone::Emerald)
                                    } else if self.state.overlay_mode == "unified"
                                        && !entry.unified_only
                                    {
                                        ("Unified Mode", BadgeTone::Slate)
                                    } else {
                                        ("Disabled", BadgeTone::Amber)
                                    };
                                    badge_pill_small(ui, pill_label, tone);
                                });
                                ui.label(
                                    RichText::new(entry.description)
                                        .size(11.5)
                                        .color(COLOR_DISABLED_SLATE),
                                );
                                ui.label(
                                    RichText::new(&entry.masked_url)
                                        .monospace()
                                        .size(11.5)
                                        .color(COLOR_SLATE_MUTED),
                                );
                            });
                            ui.with_layout(
                                egui::Layout::right_to_left(egui::Align::Center),
                                |ui| {
                                    if ui.button("Open in Browser").clicked() {
                                        match open_external_url(&entry.url) {
                                            Ok(()) => {
                                                ctx.toast_info(format!(
                                                    "Opened {} in browser.",
                                                    entry.label
                                                ));
                                            }
                                            Err(err) => {
                                                ctx.toast_error(format!(
                                                    "Failed to open URL: {err}"
                                                ));
                                            }
                                        }
                                    }
                                    if ui.button("Copy URL").clicked() {
                                        ui.ctx().copy_text(entry.url.clone());
                                        ctx.toast_success(format!(
                                            "Copied {} URL (token included).",
                                            entry.label
                                        ));
                                        ctx.set_status(format!("Copied: {}", entry.masked_url));
                                    }
                                },
                            );
                        });
                    });
                    ui.add_space(4.0);
                }
            },
        );
    }
}
