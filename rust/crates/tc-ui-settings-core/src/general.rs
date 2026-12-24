//! General settings sub-view: features, service visibility, display/UI scale,
//! system tray, global hotkeys, and Stream Deck integration status.

use std::path::PathBuf;
use std::sync::Arc;

use egui::{RichText, Ui};
use tc_app::Session;
use tc_streamdeck::{check_plugin_status, is_elgato_installed, PluginStatus};
use tc_ui_kit::{
    apply_ui_scale, badge_pill, callout_banner, form_row, parse_hotkey, parse_ui_scale_label,
    primary_button, section_card, section_card_with_header_right, subtle_divider, toggle_switch,
    ui_scale_options, BadgeTone, UiContext, UiEvent, COLOR_DANGER_RED, COLOR_DISABLED_SLATE,
    COLOR_SLATE_MUTED, COLOR_SUCCESS_GREEN,
};

use crate::common::apply_config_update;

const PLATFORMS: &[(&str, &str)] = &[
    ("twitch", "Twitch"),
    ("youtube", "YouTube"),
    ("kick", "Kick"),
    ("tiktok", "TikTok"),
];

/// General application settings view.
pub struct GeneralSettingsView {
    session: Arc<Session>,
    // Features
    tts_enabled: bool,
    bot_enabled: bool,
    logging_enabled: bool,
    subtitles_enabled: bool,
    // Service visibility
    service_twitch: bool,
    service_youtube: bool,
    service_kick: bool,
    service_tiktok: bool,
    // Display & UI scale
    ui_scale: String,
    // System tray
    keep_in_tray_on_close: bool,
    start_minimized_to_tray: bool,
    // Global hotkeys
    panic_hotkey: String,
    panic_hotkey_error: Option<String>,
    mode_toggle_hotkey: String,
    mode_toggle_hotkey_error: Option<String>,
    // Stream Deck status (optionally rooted at an explicit directory for tests)
    streamdeck_plugins_dir: Option<PathBuf>,
    streamdeck_status: PluginStatus,
    elgato_installed: bool,
}

impl GeneralSettingsView {
    /// Creates a new [`GeneralSettingsView`] initialized from `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let dir = if cfg!(test) {
            // Never inspect real %APPDATA% during unit tests.
            Some(PathBuf::new())
        } else {
            None
        };
        let mut view = Self {
            session,
            tts_enabled: true,
            bot_enabled: false,
            logging_enabled: true,
            subtitles_enabled: false,
            service_twitch: true,
            service_youtube: true,
            service_kick: true,
            service_tiktok: true,
            ui_scale: "1.0".into(),
            keep_in_tray_on_close: true,
            start_minimized_to_tray: false,
            panic_hotkey: "Ctrl+Shift+M".into(),
            panic_hotkey_error: None,
            mode_toggle_hotkey: tc_config::DEFAULT_MODE_TOGGLE_HOTKEY.into(),
            mode_toggle_hotkey_error: None,
            streamdeck_plugins_dir: dir,
            streamdeck_status: PluginStatus {
                installed: false,
                installed_version: String::new(),
                bundled_version: tc_streamdeck::bundled_plugin_version(),
                needs_update: false,
            },
            elgato_installed: false,
        };
        view.sync_from_config();
        view.refresh_streamdeck_status();
        view
    }

    /// Overrides the Stream Deck plugins directory inspected by this view (used in tests).
    pub fn set_streamdeck_plugins_dir(&mut self, dir: Option<PathBuf>) {
        self.streamdeck_plugins_dir = dir;
        self.refresh_streamdeck_status();
    }

    /// Refreshes Stream Deck installation status.
    pub fn refresh_streamdeck_status(&mut self) {
        let opt_path = match self.streamdeck_plugins_dir.as_deref() {
            Some(p) if p.as_os_str().is_empty() => {
                self.streamdeck_status = PluginStatus {
                    installed: false,
                    installed_version: String::new(),
                    bundled_version: tc_streamdeck::bundled_plugin_version(),
                    needs_update: false,
                };
                self.elgato_installed = false;
                return;
            }
            Some(p) => Some(p),
            None => None,
        };
        self.elgato_installed = is_elgato_installed(opt_path);
        self.streamdeck_status = check_plugin_status(opt_path);
    }

    /// Returns the last validation error for the panic mute hotkey, if any.
    pub fn panic_hotkey_error(&self) -> Option<&str> {
        self.panic_hotkey_error.as_deref()
    }

    /// Returns the last validation error for the mode toggle hotkey, if any.
    pub fn mode_toggle_hotkey_error(&self) -> Option<&str> {
        self.mode_toggle_hotkey_error.as_deref()
    }

    /// Validates both hotkey strings using [`parse_hotkey`].
    pub fn validate_hotkeys(&mut self) -> bool {
        self.panic_hotkey_error = parse_hotkey(&self.panic_hotkey).err();
        self.mode_toggle_hotkey_error = if self.mode_toggle_hotkey.trim().is_empty() {
            None
        } else {
            parse_hotkey(&self.mode_toggle_hotkey).err()
        };
        self.panic_hotkey_error.is_none() && self.mode_toggle_hotkey_error.is_none()
    }

    /// Sets the panic hotkey draft and validates immediately.
    pub fn set_panic_hotkey_draft(&mut self, hotkey: impl Into<String>) {
        self.panic_hotkey = hotkey.into();
        self.validate_hotkeys();
    }

    /// Sets the mode toggle hotkey draft and validates immediately.
    pub fn set_mode_toggle_hotkey_draft(&mut self, hotkey: impl Into<String>) {
        self.mode_toggle_hotkey = hotkey.into();
        self.validate_hotkeys();
    }

    /// Reloads all widget state from `session.config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.tts_enabled = cfg.tts.enabled;
        self.bot_enabled = cfg.bot.enabled;
        self.logging_enabled = cfg.logging.enabled;
        self.subtitles_enabled = cfg.voice_subtitles.enabled;

        self.service_twitch = cfg
            .platforms
            .get("twitch")
            .map(|p| p.enabled || p.ever_enabled)
            .unwrap_or(true);
        self.service_youtube = cfg
            .platforms
            .get("youtube")
            .map(|p| p.enabled || p.ever_enabled)
            .unwrap_or(true);
        self.service_kick = cfg
            .platforms
            .get("kick")
            .map(|p| p.enabled || p.ever_enabled)
            .unwrap_or(true);
        self.service_tiktok = cfg
            .platforms
            .get("tiktok")
            .map(|p| p.enabled || p.ever_enabled)
            .unwrap_or(true);

        self.ui_scale = tc_ui_kit::normalize_ui_scale(&cfg.ui_scale).to_string();
        self.keep_in_tray_on_close = cfg.tray.effective_keep_in_tray_on_close();
        self.start_minimized_to_tray = cfg.tray.start_minimized_to_tray;
        self.panic_hotkey = cfg.safety.panic_hotkey.clone();
        self.mode_toggle_hotkey = cfg.safety.mode_toggle_hotkey.clone();
        self.validate_hotkeys();
    }

    /// Handles incoming reactive UI events.
    pub fn handle_event(&mut self, event: &UiEvent) {
        if matches!(event, UiEvent::ConfigChanged) {
            self.sync_from_config();
        }
    }

    fn service_flag_mut(&mut self, id: &str) -> &mut bool {
        match id {
            "twitch" => &mut self.service_twitch,
            "youtube" => &mut self.service_youtube,
            "kick" => &mut self.service_kick,
            _ => &mut self.service_tiktok,
        }
    }

    /// Renders the General settings panel.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        egui::ScrollArea::vertical()
            .id_salt("settings_general_scroll")
            .show(ui, |ui| {
                // 1. Features
                section_card(
                    ui,
                    "Features & Subsystems",
                    "Enable or disable major TownCrier modules",
                    |ui| {
                        let mut changed = false;
                        form_row(ui, 210.0, "Text-to-Speech (TTS):", |ui| {
                            if toggle_switch(ui, &mut self.tts_enabled).changed() {
                                changed = true;
                            }
                            ui.label(
                                RichText::new("Speak incoming livestream chat and stream alerts")
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        });
                        form_row(ui, 210.0, "Bot Automation Core:", |ui| {
                            if toggle_switch(ui, &mut self.bot_enabled).changed() {
                                changed = true;
                            }
                            ui.label(
                                RichText::new("Triggers, execution queues, sub-actions & timers")
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        });
                        form_row(ui, 210.0, "Event & Chat Logging:", |ui| {
                            if toggle_switch(ui, &mut self.logging_enabled).changed() {
                                changed = true;
                            }
                            ui.label(
                                RichText::new("Persist session history in local SQLite database")
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        });
                        form_row(ui, 210.0, "Voice Subtitles (STT):", |ui| {
                            if toggle_switch(ui, &mut self.subtitles_enabled).changed() {
                                changed = true;
                            }
                            ui.label(
                                RichText::new("Offline Silero VAD + Whisper live captions")
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        });
                        if changed {
                            let tts = self.tts_enabled;
                            let bot = self.bot_enabled;
                            let log = self.logging_enabled;
                            let sub = self.subtitles_enabled;
                            apply_config_update(&self.session, ctx, "features", |c| {
                                c.tts.enabled = tts;
                                c.bot.enabled = bot;
                                c.logging.enabled = log;
                                c.voice_subtitles.enabled = sub;
                            });
                        }
                    },
                );

                ui.add_space(10.0);

                // 2. Service Visibility
                section_card(
                    ui,
                    "Streaming Services",
                    "Show or hide platform connectors in navigation tabs",
                    |ui| {
                        let mut toggled: Option<(&str, bool)> = None;
                        ui.horizontal_wrapped(|ui| {
                            for &(id, name) in PLATFORMS {
                                let flag = self.service_flag_mut(id);
                                ui.horizontal(|ui| {
                                    if toggle_switch(ui, flag).changed() {
                                        toggled = Some((id, *flag));
                                    }
                                    ui.label(RichText::new(name).color(COLOR_SLATE_MUTED));
                                });
                                ui.add_space(16.0);
                            }
                        });
                        if let Some((id, enabled)) = toggled {
                            let id_owned = id.to_string();
                            apply_config_update(&self.session, ctx, "service visibility", |c| {
                                let entry = c.platforms.entry(id_owned).or_default();
                                entry.enabled = enabled;
                                if enabled {
                                    entry.ever_enabled = true;
                                }
                            });
                        }
                    },
                );

                ui.add_space(10.0);

                // 3. Display & UI Scale
                section_card(
                    ui,
                    "Display & UI Scale",
                    "Adjust interface scaling immediately without restarting",
                    |ui| {
                        let current_label = tc_ui_kit::format_ui_scale_label(&self.ui_scale);
                        let mut picked = self.ui_scale.clone();
                        form_row(ui, 210.0, "Interface Scale:", |ui| {
                            egui::ComboBox::from_id_salt("general_ui_scale_combo")
                                .selected_text(current_label)
                                .width(260.0)
                                .show_ui(ui, |ui| {
                                    for &opt in ui_scale_options() {
                                        let mode = parse_ui_scale_label(opt);
                                        if ui
                                            .selectable_label(self.ui_scale == mode, opt)
                                            .clicked()
                                        {
                                            picked = mode.to_string();
                                        }
                                    }
                                });
                        });
                        if picked != self.ui_scale {
                            self.ui_scale = picked.clone();
                            apply_ui_scale(ui.ctx(), &self.ui_scale);
                            apply_config_update(&self.session, ctx, "UI scale", |c| {
                                c.ui_scale = picked;
                            });
                        }
                    },
                );

                ui.add_space(10.0);

                // 4. System Tray
                section_card(
                    ui,
                    "System Tray",
                    "Control window closing and startup minimization behavior",
                    |ui| {
                        let mut changed = false;
                        form_row(ui, 210.0, "Minimize to Tray on Close:", |ui| {
                            if toggle_switch(ui, &mut self.keep_in_tray_on_close).changed() {
                                changed = true;
                            }
                            ui.label(
                                RichText::new("Closing the window keeps TownCrier running in the tray")
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        });
                        form_row(ui, 210.0, "Start Minimized to Tray:", |ui| {
                            if toggle_switch(ui, &mut self.start_minimized_to_tray).changed() {
                                changed = true;
                            }
                            ui.label(
                                RichText::new("Hide the main window on launch when autostarting")
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        });
                        if changed {
                            if let Err(err) = self.session.save_tray_config(
                                self.keep_in_tray_on_close,
                                self.start_minimized_to_tray,
                            ) {
                                ctx.toast_error(format!("Failed to save tray settings: {err}"));
                            } else {
                                ctx.emit(UiEvent::ConfigChanged);
                            }
                        }
                    },
                );

                ui.add_space(10.0);

                // 5. Global Hotkeys
                section_card(
                    ui,
                    "Global Hotkeys",
                    "System-wide shortcuts for instant silence and TTS mode switching",
                    |ui| {
                        let mut edited = false;
                        form_row(ui, 210.0, "Panic Mute Hotkey:", |ui| {
                            let resp = ui.add(
                                egui::TextEdit::singleline(&mut self.panic_hotkey)
                                    .hint_text("Ctrl+Shift+M")
                                    .desired_width(200.0),
                            );
                            if resp.changed() {
                                edited = true;
                            }
                            match &self.panic_hotkey_error {
                                None => {
                                    ui.label(
                                        RichText::new("Valid").size(12.0).color(COLOR_SUCCESS_GREEN),
                                    );
                                }
                                Some(err) => {
                                    ui.label(
                                        RichText::new(format!("Invalid: {err}"))
                                            .size(12.0)
                                            .color(COLOR_DANGER_RED),
                                    );
                                }
                            }
                        });

                        form_row(ui, 210.0, "Mode Toggle Hotkey:", |ui| {
                            let resp = ui.add(
                                egui::TextEdit::singleline(&mut self.mode_toggle_hotkey)
                                    .hint_text("Ctrl+Shift+T")
                                    .desired_width(200.0),
                            );
                            if resp.changed() {
                                edited = true;
                            }
                            if self.mode_toggle_hotkey.trim().is_empty() {
                                ui.label(
                                    RichText::new("Disabled")
                                        .size(12.0)
                                        .color(COLOR_DISABLED_SLATE),
                                );
                            } else {
                                match &self.mode_toggle_hotkey_error {
                                    None => {
                                        ui.label(
                                            RichText::new("Valid")
                                                .size(12.0)
                                                .color(COLOR_SUCCESS_GREEN),
                                        );
                                    }
                                    Some(err) => {
                                        ui.label(
                                            RichText::new(format!("Invalid: {err}"))
                                                .size(12.0)
                                                .color(COLOR_DANGER_RED),
                                        );
                                    }
                                }
                            }
                        });

                        if edited {
                            self.validate_hotkeys();
                        }

                        subtle_divider(ui);
                        ui.add_space(4.0);
                        ui.horizontal(|ui| {
                            let valid = self.panic_hotkey_error.is_none()
                                && self.mode_toggle_hotkey_error.is_none();
                            if ui
                                .add_enabled(
                                    valid,
                                    egui::Button::new("Save Hotkeys"),
                                )
                                .clicked()
                            {
                                let panic_hk = match parse_hotkey(&self.panic_hotkey) {
                                    Ok(spec) => spec.to_string(),
                                    Err(_) => self.panic_hotkey.trim().to_string(),
                                };
                                let mode_hk = if self.mode_toggle_hotkey.trim().is_empty() {
                                    String::new()
                                } else {
                                    match parse_hotkey(&self.mode_toggle_hotkey) {
                                        Ok(spec) => spec.to_string(),
                                        Err(_) => self.mode_toggle_hotkey.trim().to_string(),
                                    }
                                };
                                self.panic_hotkey = panic_hk.clone();
                                self.mode_toggle_hotkey = mode_hk.clone();
                                if apply_config_update(&self.session, ctx, "hotkeys", |c| {
                                    c.safety.panic_hotkey = panic_hk;
                                    c.safety.mode_toggle_hotkey = mode_hk;
                                }) {
                                    ctx.toast_success("Global hotkeys saved");
                                }
                            }
                            if ui.button("Reset Defaults").clicked() {
                                self.panic_hotkey = "Ctrl+Shift+M".into();
                                self.mode_toggle_hotkey =
                                    tc_config::DEFAULT_MODE_TOGGLE_HOTKEY.into();
                                self.validate_hotkeys();
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 6. Stream Deck Integration
                let status = self.streamdeck_status.clone();
                let (pill_text, pill_tone) = if status.installed && !status.needs_update {
                    (
                        format!("Installed v{}", status.installed_version),
                        BadgeTone::Emerald,
                    )
                } else if status.installed && status.needs_update {
                    (
                        format!(
                            "Update {} → {}",
                            status.installed_version, status.bundled_version
                        ),
                        BadgeTone::Amber,
                    )
                } else {
                    ("Not Installed".into(), BadgeTone::Slate)
                };

                section_card_with_header_right(
                    ui,
                    "Elgato Stream Deck Plugin",
                    "Bundled TownCrier action tiles for panic mute, mode toggle, volume & queue",
                    |ui| {
                        badge_pill(ui, &pill_text, pill_tone);
                    },
                    |ui| {
                        if !self.elgato_installed && !status.installed {
                            callout_banner(
                                ui,
                                "Elgato Stream Deck software was not detected. Install the Stream Deck app first or export the plugin bundle below.",
                                BadgeTone::Slate,
                            );
                        } else if status.needs_update {
                            callout_banner(
                                ui,
                                "A newer bundled Stream Deck plugin version is available.",
                                BadgeTone::Amber,
                            );
                        }
                        ui.add_space(4.0);
                        ui.horizontal(|ui| {
                            ui.label(
                                RichText::new(format!(
                                    "Bundled version: {}",
                                    status.bundled_version
                                ))
                                .size(12.5)
                                .color(COLOR_DISABLED_SLATE),
                            );
                            if primary_button(
                                ui,
                                if status.installed {
                                    "Reinstall / Update Bundle"
                                } else {
                                    "Install Bundle"
                                },
                            )
                            .clicked()
                            {
                                let target = self
                                    .streamdeck_plugins_dir
                                    .as_deref()
                                    .filter(|p| !p.as_os_str().is_empty());
                                match tc_streamdeck::install_plugin(target) {
                                    Ok(dest) => {
                                        self.refresh_streamdeck_status();
                                        ctx.toast_success(format!(
                                            "Stream Deck plugin installed to {}",
                                            dest.display()
                                        ));
                                    }
                                    Err(err) => {
                                        ctx.toast_error(format!(
                                            "Stream Deck install failed: {err}"
                                        ));
                                    }
                                }
                            }
                            if ui.button("Refresh").clicked() {
                                self.refresh_streamdeck_status();
                            }
                        });
                    },
                );
            });
    }
}
