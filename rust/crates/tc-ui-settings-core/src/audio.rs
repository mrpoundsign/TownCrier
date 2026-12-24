//! Audio output, extra named outputs, 3D Spatial HRTF, and Sounds/Earcons settings view.

use std::sync::Arc;

use egui::{RichText, Ui};
use tc_app::Session;
use tc_audio::{
    builtin_sound_presets, sound_preset_label, DeviceEnumerator, DeviceInfo, NullDeviceEnumerator,
};
use tc_config::{
    AudioOutputDef, DEFAULT_ALERT_COOLDOWN_MS, MAX_SPATIAL_DISTANCE_M, MAX_SPATIAL_STAGE_WIDTH_DEG,
    MIN_SPATIAL_DISTANCE_M, MIN_SPATIAL_STAGE_WIDTH_DEG,
};
use tc_ui_kit::{
    form_row, primary_button, row_card, section_card, section_card_with_header_right,
    subtle_divider, toggle_switch, UiContext, UiEvent, COLOR_DANGER_RED, COLOR_DISABLED_SLATE,
    COLOR_SLATE_MUTED,
};

use crate::common::apply_config_update;

/// Audio device routing, extra named outputs, 3D spatial HRTF, and alert earcon settings view.
pub struct AudioSettingsView {
    session: Arc<Session>,
    enumerator: Arc<dyn DeviceEnumerator>,
    devices: Vec<DeviceInfo>,
    device_id: String,
    device_name: String,
    volume: f32,
    extra_outputs: Vec<AudioOutputDef>,
    new_output_name: String,
    // 3D Spatial Audio HRTF
    spatial_enabled: bool,
    spatial_stage_width_deg: f32,
    spatial_distance_m: f32,
    spatial_room_ambience: f32,
    spatial_alerts: bool,
    // Sounds & Earcons
    play_alert_when_disabled: bool,
    alert_cooldown_ms: i32,
    alert_sound_path: String,
    last_status: Option<String>,
}

impl AudioSettingsView {
    /// Creates a new [`AudioSettingsView`] using a safe default device enumerator.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            enumerator: Arc::new(NullDeviceEnumerator),
            devices: Vec::new(),
            device_id: String::new(),
            device_name: String::new(),
            volume: 1.0,
            extra_outputs: Vec::new(),
            new_output_name: String::new(),
            spatial_enabled: false,
            spatial_stage_width_deg: 70.0,
            spatial_distance_m: 2.5,
            spatial_room_ambience: 0.25,
            spatial_alerts: false,
            play_alert_when_disabled: true,
            alert_cooldown_ms: DEFAULT_ALERT_COOLDOWN_MS,
            alert_sound_path: String::new(),
            last_status: None,
        };
        view.sync_from_config();
        view
    }

    /// Injects a hardware or mock [`DeviceEnumerator`] and refreshes the playback device list.
    pub fn set_device_enumerator(&mut self, enumerator: Arc<dyn DeviceEnumerator>) {
        self.enumerator = enumerator;
        self.refresh_devices();
    }

    /// Re-queries playback devices from the injected enumerator.
    pub fn refresh_devices(&mut self) {
        self.devices = self.enumerator.playback_devices().unwrap_or_default();
    }

    /// Returns the currently loaded playback devices.
    pub fn devices(&self) -> &[DeviceInfo] {
        &self.devices
    }

    /// Adds a named secondary audio output and persists it to config.
    pub fn add_extra_output(&mut self, name: &str, ctx: &mut UiContext) -> bool {
        let clean = name.trim();
        if clean.is_empty() {
            return false;
        }
        let id = format!(
            "out-{}-{}",
            self.extra_outputs.len() + 1,
            clean
                .to_lowercase()
                .chars()
                .filter(|c| c.is_ascii_alphanumeric())
                .collect::<String>()
        );
        self.extra_outputs.push(AudioOutputDef {
            id,
            name: clean.to_string(),
            device_id: self.device_id.clone(),
            device_name: self.device_name.clone(),
            volume: 1.0,
        });
        let outputs = self.extra_outputs.clone();
        apply_config_update(&self.session, ctx, "audio outputs", |c| {
            c.audio.outputs = outputs;
        });
        true
    }

    /// Reloads widget state from `session.config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.device_id = cfg.audio.device_id.clone();
        self.device_name = cfg.audio.device_name.clone();
        self.volume = cfg.audio.volume.clamp(0.0, 1.0);
        self.extra_outputs = cfg.audio.outputs.clone();
        self.spatial_enabled = cfg.audio.spatial_audio.enabled;
        self.spatial_stage_width_deg = cfg
            .audio
            .spatial_audio
            .stage_width_deg
            .clamp(MIN_SPATIAL_STAGE_WIDTH_DEG, MAX_SPATIAL_STAGE_WIDTH_DEG);
        self.spatial_distance_m = cfg
            .audio
            .spatial_audio
            .distance_m
            .clamp(MIN_SPATIAL_DISTANCE_M, MAX_SPATIAL_DISTANCE_M);
        self.spatial_room_ambience = cfg.audio.spatial_audio.room_ambience.clamp(0.0, 1.0);
        self.spatial_alerts = cfg.audio.spatial_audio.spatialize_alerts;
        self.play_alert_when_disabled = cfg.tts.play_alert_when_disabled;
        self.alert_cooldown_ms = cfg.tts.alert_cooldown_ms.max(0);
        self.alert_sound_path = cfg.tts.alert_sound_path.clone();
    }

    /// Handles reactive UI events.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::ConfigChanged => self.sync_from_config(),
            UiEvent::VolumeChanged(v) => self.volume = v.clamp(0.0, 1.0),
            _ => {}
        }
    }

    /// Renders the Audio settings view.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        egui::ScrollArea::vertical()
            .id_salt("settings_audio_scroll")
            .show(ui, |ui| {
                // 1. Primary Playback Device & Volume
                let mut refresh_devices_clicked = false;
                section_card_with_header_right(
                    ui,
                    "Primary Audio Output",
                    "Select the WASAPI / playback device routed to OBS or your headphones",
                    |ui| {
                        if ui.small_button("Refresh Devices").clicked() {
                            refresh_devices_clicked = true;
                        }
                    },
                    |ui| {
                        let current_label = if self.device_name.is_empty() {
                            "System Default Playback Device".to_string()
                        } else {
                            self.device_name.clone()
                        };
                        let mut picked: Option<(String, String)> = None;
                        form_row(ui, 190.0, "Playback Device:", |ui| {
                            egui::ComboBox::from_id_salt("audio_primary_device")
                                .selected_text(current_label)
                                .width(340.0)
                                .show_ui(ui, |ui| {
                                    if ui
                                        .selectable_label(
                                            self.device_id.is_empty(),
                                            "System Default Playback Device",
                                        )
                                        .clicked()
                                    {
                                        picked = Some((String::new(), String::new()));
                                    }
                                    for d in &self.devices {
                                        let label = if d.is_default {
                                            format!("{} (Default)", d.name)
                                        } else {
                                            d.name.clone()
                                        };
                                        if ui
                                            .selectable_label(self.device_id == d.id, label)
                                            .clicked()
                                        {
                                            picked = Some((d.id.clone(), d.name.clone()));
                                        }
                                    }
                                });
                        });
                        if let Some((id, name)) = picked {
                            self.device_id = id.clone();
                            self.device_name = name.clone();
                            if let Some(player) = self.session.player() {
                                let target = if !id.is_empty() {
                                    id.as_str()
                                } else {
                                    name.as_str()
                                };
                                if let Err(err) = player.as_player().switch_device(target) {
                                    ctx.toast_warn(format!(
                                        "Could not switch audio device live: {err}"
                                    ));
                                }
                            }
                            apply_config_update(&self.session, ctx, "audio device", |c| {
                                c.audio.device_id = id;
                                c.audio.device_name = name;
                            });
                        }

                        form_row(ui, 190.0, "Master Output Volume:", |ui| {
                            let resp = ui.add(
                                egui::Slider::new(&mut self.volume, 0.0..=1.0)
                                    .custom_formatter(|v, _| format!("{:.0}%", v * 100.0)),
                            );
                            if resp.changed() {
                                let vol = self.volume;
                                self.session.set_audio_volume(vol);
                                apply_config_update(&self.session, ctx, "volume", |c| {
                                    c.audio.volume = vol;
                                });
                            }
                        });
                    },
                );
                if refresh_devices_clicked {
                    self.refresh_devices();
                }

                ui.add_space(10.0);

                // 2. Extra Named Audio Outputs
                section_card(
                    ui,
                    "Extra Named Audio Outputs",
                    "Secondary playback destinations addressable by bots, plugins, and alerts",
                    |ui| {
                        let mut changed = false;
                        let mut remove_idx = None;
                        for (i, out) in self.extra_outputs.iter_mut().enumerate() {
                            row_card(ui, |ui| {
                                ui.horizontal(|ui| {
                                    ui.label(RichText::new(&out.name).strong());
                                    ui.label(
                                        RichText::new(format!("({})", out.id))
                                            .size(11.5)
                                            .color(COLOR_DISABLED_SLATE),
                                    );
                                    if ui
                                        .add(
                                            egui::Slider::new(&mut out.volume, 0.0..=1.0)
                                                .custom_formatter(|v, _| {
                                                    format!("{:.0}%", v * 100.0)
                                                }),
                                        )
                                        .changed()
                                    {
                                        changed = true;
                                    }
                                    if ui.small_button("Test").clicked() {
                                        let sess = Arc::clone(&self.session);
                                        let oid = out.id.clone();
                                        ctx.spawn(async move {
                                            let _ = sess.test_audio_output(&oid).await;
                                        });
                                    }
                                    if ui
                                        .small_button(
                                            RichText::new("Remove").color(COLOR_DANGER_RED),
                                        )
                                        .clicked()
                                    {
                                        remove_idx = Some(i);
                                    }
                                });
                            });
                        }
                        if let Some(i) = remove_idx {
                            self.extra_outputs.remove(i);
                            changed = true;
                        }
                        if changed {
                            let outs = self.extra_outputs.clone();
                            apply_config_update(&self.session, ctx, "audio outputs", |c| {
                                c.audio.outputs = outs;
                            });
                        }

                        ui.add_space(4.0);
                        ui.horizontal(|ui| {
                            ui.add(
                                egui::TextEdit::singleline(&mut self.new_output_name)
                                    .hint_text("e.g., Headphones, Stream Alerts")
                                    .desired_width(240.0),
                            );
                            if primary_button(ui, "Add Output").clicked() {
                                let name = self.new_output_name.clone();
                                if self.add_extra_output(&name, ctx) {
                                    self.new_output_name.clear();
                                }
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 3. 3D Spatial Audio HRTF
                section_card(
                    ui,
                    "3D Spatial Audio (HRTF Binaural)",
                    "Place each chatter at a natural stereo position around the virtual stage",
                    |ui| {
                        let mut changed = false;
                        form_row(ui, 190.0, "Enable 3D Spatial Audio:", |ui| {
                            if toggle_switch(ui, &mut self.spatial_enabled).changed() {
                                changed = true;
                            }
                        });
                        form_row(ui, 190.0, "Stage Spread (°):", |ui| {
                            if ui
                                .add(
                                    egui::Slider::new(
                                        &mut self.spatial_stage_width_deg,
                                        MIN_SPATIAL_STAGE_WIDTH_DEG..=MAX_SPATIAL_STAGE_WIDTH_DEG,
                                    )
                                    .suffix("°"),
                                )
                                .changed()
                            {
                                changed = true;
                            }
                        });
                        form_row(ui, 190.0, "Listener Distance (m):", |ui| {
                            if ui
                                .add(
                                    egui::Slider::new(
                                        &mut self.spatial_distance_m,
                                        MIN_SPATIAL_DISTANCE_M..=MAX_SPATIAL_DISTANCE_M,
                                    )
                                    .step_by(0.1)
                                    .suffix(" m"),
                                )
                                .changed()
                            {
                                changed = true;
                            }
                        });
                        form_row(ui, 190.0, "Room Ambience:", |ui| {
                            if ui
                                .add(
                                    egui::Slider::new(&mut self.spatial_room_ambience, 0.0..=1.0)
                                        .custom_formatter(|v, _| format!("{:.0}%", v * 100.0)),
                                )
                                .changed()
                            {
                                changed = true;
                            }
                        });
                        form_row(ui, 190.0, "Spatialize Alerts:", |ui| {
                            if toggle_switch(ui, &mut self.spatial_alerts).changed() {
                                changed = true;
                            }
                        });
                        if changed {
                            let en = self.spatial_enabled;
                            let sw = self.spatial_stage_width_deg;
                            let dm = self.spatial_distance_m;
                            let ra = self.spatial_room_ambience;
                            let sa = self.spatial_alerts;
                            apply_config_update(&self.session, ctx, "spatial audio", |c| {
                                c.audio.spatial_audio.enabled = en;
                                c.audio.spatial_audio.stage_width_deg = sw;
                                c.audio.spatial_audio.distance_m = dm;
                                c.audio.spatial_audio.room_ambience = ra;
                                c.audio.spatial_audio.spatialize_alerts = sa;
                            });
                        }
                        subtle_divider(ui);
                        ui.add_space(4.0);
                        ui.horizontal(|ui| {
                            if primary_button(ui, "Test Stereo Sweep").clicked() {
                                let sess = Arc::clone(&self.session);
                                self.last_status =
                                    Some("Playing Left → Center → Right sweep...".into());
                                ctx.spawn(async move {
                                    let _ = sess.test_spatial_audio_sweep().await;
                                });
                            }
                            if let Some(st) = &self.last_status {
                                ui.label(
                                    RichText::new(st).size(12.0).color(COLOR_DISABLED_SLATE),
                                );
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 4. Sounds & Earcons
                section_card(
                    ui,
                    "Sounds & Earcons",
                    "Configure chime alerts when TTS is muted, on cooldown, or on mentions",
                    |ui| {
                        let mut changed = false;
                        form_row(ui, 190.0, "Alert When TTS Disabled:", |ui| {
                            if toggle_switch(ui, &mut self.play_alert_when_disabled).changed() {
                                changed = true;
                            }
                        });
                        form_row(ui, 190.0, "Alert Cooldown (ms):", |ui| {
                            if ui
                                .add(
                                    egui::Slider::new(&mut self.alert_cooldown_ms, 0..=15_000)
                                        .step_by(100.0)
                                        .suffix(" ms"),
                                )
                                .changed()
                            {
                                changed = true;
                            }
                        });
                        form_row(ui, 190.0, "Alert Sound / Preset:", |ui| {
                            let label = if self.alert_sound_path.is_empty() {
                                "Default Chime".to_string()
                            } else if let Some(preset) =
                                self.alert_sound_path.strip_prefix("preset:")
                            {
                                sound_preset_label(preset)
                            } else {
                                self.alert_sound_path.clone()
                            };
                            egui::ComboBox::from_id_salt("audio_alert_preset")
                                .selected_text(label)
                                .width(240.0)
                                .show_ui(ui, |ui| {
                                    if ui
                                        .selectable_label(
                                            self.alert_sound_path.is_empty(),
                                            "Default Chime",
                                        )
                                        .clicked()
                                    {
                                        self.alert_sound_path.clear();
                                        changed = true;
                                    }
                                    for p in builtin_sound_presets() {
                                        let token = format!("preset:{}", p.id);
                                        if ui
                                            .selectable_label(
                                                self.alert_sound_path == token,
                                                format!("{} — {}", p.name, p.description),
                                            )
                                            .clicked()
                                        {
                                            self.alert_sound_path = token;
                                            changed = true;
                                        }
                                    }
                                });
                            if ui.button("Browse File...").clicked() {
                                if let Some(path) =
                                    ctx.dialogs.pick_file("Select Alert Sound", &["wav", "mp3"])
                                {
                                    self.alert_sound_path = path.display().to_string();
                                    changed = true;
                                }
                            }
                            if ui.small_button("Preview").clicked() {
                                if let Err(err) = self.session.play_alert_sound(true) {
                                    ctx.toast_warn(format!("Preview unavailable: {err}"));
                                }
                            }
                        });
                        if changed {
                            let alert_en = self.play_alert_when_disabled;
                            let cooldown = self.alert_cooldown_ms;
                            let path = self.alert_sound_path.clone();
                            apply_config_update(&self.session, ctx, "alert sounds", |c| {
                                c.tts.play_alert_when_disabled = alert_en;
                                c.tts.alert_cooldown_ms = cooldown;
                                c.tts.alert_sound_path = path;
                            });
                        }
                        ui.label(
                            RichText::new("Tip: Built-in presets work offline with zero external audio files.")
                                .size(11.5)
                                .color(COLOR_SLATE_MUTED),
                        );
                    },
                );
            });
    }
}
