//! Shared Read Rules card, Notifications card, and status indicator helpers
//! reused across all four streaming platform tabs.

use std::collections::BTreeMap;

use egui::{CornerRadius, RichText, Sense, Slider, TextEdit, Ui, Vec2};
use tc_config::{
    clamp_pitch_semitones, Config, NotificationEventConfig, ReadRules, MAX_PITCH_SEMITONES,
    MIN_PITCH_SEMITONES,
};
use tc_ui_kit::{
    callout_banner, row_card, section_card, status_dot_color, subgroup_box, subsection_header,
    template_help_popup, toggle_switch, voice_picker, BadgeTone, UiContext, COLOR_CHROME_WHITE,
    COLOR_DISABLED_SLATE, COLOR_SLATE_MUTED,
};

use crate::template_vars::{event_template_vars, format_pitch_semitones, PlatformRoleDef};

/// Metadata defining a single notification event row in [`NotificationsCard`].
#[derive(Debug, Clone, Copy)]
pub struct NotificationEventSpec {
    pub key: &'static str,
    pub label: &'static str,
    pub fallback_template: &'static str,
    pub default_enabled: bool,
    pub has_threshold: bool,
    pub threshold_label: &'static str,
    pub requires_oauth: bool,
}

/// Shared Read Rules section card state for a single platform.
#[derive(Debug, Clone)]
pub struct ReadRulesCard {
    pub platform_key: String,
    pub rules: ReadRules,
    pub ignored_prefixes_text: String,
    pub roles: &'static [PlatformRoleDef],
    pub show_fan_club_level: bool,
    pub min_fan_club_text: String,
    pub paid_only_label: &'static str,
}

impl ReadRulesCard {
    /// Creates a `ReadRulesCard` initialized from `cfg`.
    pub fn new(
        platform_key: impl Into<String>,
        cfg: &Config,
        roles: &'static [PlatformRoleDef],
        paid_only_label: &'static str,
        show_fan_club_level: bool,
    ) -> Self {
        let key = platform_key.into();
        let rules = cfg
            .platforms
            .get(&key)
            .map(|p| p.read_rules.clone())
            .unwrap_or_default();
        let ignored_prefixes_text = if rules.ignored_prefixes.is_empty() && rules.ignore_prefixes {
            "!".to_string()
        } else {
            rules.ignored_prefixes.join(", ")
        };
        let min_fan_club_text = rules.min_fan_club_level.max(1).to_string();
        Self {
            platform_key: key,
            rules,
            ignored_prefixes_text,
            roles,
            show_fan_club_level,
            min_fan_club_text,
            paid_only_label,
        }
    }

    /// Synchronizes local state from `cfg`.
    pub fn sync_from_config(&mut self, cfg: &Config) {
        if let Some(p) = cfg.platforms.get(&self.platform_key) {
            self.rules = p.read_rules.clone();
            self.ignored_prefixes_text =
                if self.rules.ignored_prefixes.is_empty() && self.rules.ignore_prefixes {
                    "!".to_string()
                } else {
                    self.rules.ignored_prefixes.join(", ")
                };
            self.min_fan_club_text = self.rules.min_fan_club_level.max(1).to_string();
        }
    }

    /// Sets `min_fan_club_level` directly from a string value (clamped to `>= 1`).
    pub fn set_min_fan_club_level_text(&mut self, raw: &str, ctx: &mut UiContext) {
        self.min_fan_club_text = raw.to_string();
        let lvl = raw.trim().parse::<i32>().unwrap_or(1).max(1);
        self.rules.min_fan_club_level = lvl;
        let key = self.platform_key.clone();
        let _ = ctx.session.update_config(|c| {
            let p = c.platforms.entry(key.clone()).or_default();
            p.read_rules.min_fan_club_level = lvl;
        });
        ctx.set_status("Settings saved.");
    }

    /// Renders the Obsidian Slate Read Rules card and persists changes via `ctx.session`.
    pub fn ui(&mut self, ui: &mut Ui, subtitle: &str, ctx: &mut UiContext) {
        let mut dirty = false;
        let key = self.platform_key.clone();

        section_card(ui, "Read Rules", subtitle, |ui| {
            ui.columns(2, |cols| {
                // Left column: Speak modes
                subgroup_box(&mut cols[0], |ui| {
                    subsection_header(ui, "SPEAK MODES");
                    ui.add_space(4.0);

                    ui.horizontal(|ui| {
                        ui.spacing_mut().item_spacing.x = 8.0;
                        if toggle_switch(ui, &mut self.rules.all_chat).changed() {
                            dirty = true;
                        }
                        ui.label("Read All Chat Messages");
                    });
                    if self.rules.all_chat {
                        ui.label(
                            RichText::new(
                                "Reading all chat messages — turn off to restrict to prefix or paid events.",
                            )
                            .size(11.5)
                            .color(COLOR_DISABLED_SLATE),
                        );
                    }

                    ui.add_space(4.0);
                    ui.horizontal(|ui| {
                        ui.spacing_mut().item_spacing.x = 8.0;
                        if toggle_switch(ui, &mut self.rules.prefix_only).changed() {
                            dirty = true;
                        }
                        ui.label("Prefix / Command Only");
                        let resp = ui.add_enabled(
                            self.rules.prefix_only,
                            TextEdit::singleline(&mut self.rules.prefix)
                                .hint_text("!tts")
                                .desired_width(90.0),
                        );
                        if resp.changed() {
                            dirty = true;
                        }
                    });

                    ui.add_space(4.0);
                    ui.horizontal(|ui| {
                        ui.spacing_mut().item_spacing.x = 8.0;
                        if toggle_switch(ui, &mut self.rules.paid_only).changed() {
                            dirty = true;
                        }
                        ui.label(self.paid_only_label);
                    });
                });

                // Right column: Filters & Role gating
                subgroup_box(&mut cols[1], |ui| {
                    subsection_header(ui, "FILTERS & ROLE GATING");
                    ui.add_space(4.0);

                    ui.horizontal(|ui| {
                        ui.spacing_mut().item_spacing.x = 8.0;
                        if toggle_switch(ui, &mut self.rules.ignore_prefixes).changed() {
                            dirty = true;
                        }
                        ui.label("Ignore Bot Prefixes:");
                        let resp = ui.add_enabled(
                            self.rules.ignore_prefixes,
                            TextEdit::singleline(&mut self.ignored_prefixes_text)
                                .hint_text("!, ?")
                                .desired_width(100.0),
                        );
                        if resp.changed() {
                            self.rules.ignored_prefixes = parse_comma_prefixes(&self.ignored_prefixes_text);
                            dirty = true;
                        }
                    });

                    ui.add_space(4.0);
                    ui.horizontal(|ui| {
                        ui.spacing_mut().item_spacing.x = 8.0;
                        if toggle_switch(ui, &mut self.rules.role_gated).changed() {
                            dirty = true;
                        }
                        ui.label("Role Gated (checked roles only)");
                    });

                    if self.rules.role_gated {
                        ui.indent(("roles_indent", &key), |ui| {
                            ui.horizontal_wrapped(|ui| {
                                for role in self.roles {
                                    let mut checked = self
                                        .rules
                                        .roles
                                        .iter()
                                        .any(|r| r.eq_ignore_ascii_case(role.key));
                                    if ui.checkbox(&mut checked, role.label).changed() {
                                        if checked {
                                            if !self
                                                .rules
                                                .roles
                                                .iter()
                                                .any(|r| r.eq_ignore_ascii_case(role.key))
                                            {
                                                self.rules.roles.push(role.key.to_string());
                                            }
                                        } else {
                                            self.rules
                                                .roles
                                                .retain(|r| !r.eq_ignore_ascii_case(role.key));
                                        }
                                        dirty = true;
                                    }
                                }
                            });

                            if self.show_fan_club_level {
                                let fc_checked = self
                                    .rules
                                    .roles
                                    .iter()
                                    .any(|r| r.eq_ignore_ascii_case("fan_club"));
                                ui.add_space(2.0);
                                ui.horizontal(|ui| {
                                    ui.label(
                                        RichText::new("Min Fan Club Level:")
                                            .size(12.0)
                                            .color(COLOR_SLATE_MUTED),
                                    );
                                    let resp = ui.add_enabled(
                                        fc_checked,
                                        TextEdit::singleline(&mut self.min_fan_club_text)
                                            .hint_text("1")
                                            .desired_width(56.0),
                                    );
                                    if resp.changed() {
                                        self.rules.min_fan_club_level = self
                                            .min_fan_club_text
                                            .trim()
                                            .parse::<i32>()
                                            .unwrap_or(1)
                                            .max(1);
                                        dirty = true;
                                    }
                                });
                            }
                        });
                    } else {
                        ui.label(
                            RichText::new(
                                "Turn on Role Gated to restrict TTS to selected chatter roles.",
                            )
                            .size(11.5)
                            .color(COLOR_DISABLED_SLATE),
                        );
                    }
                });
            });
        });

        if dirty {
            let mut rules_to_save = self.rules.clone();
            rules_to_save.prefix = rules_to_save.prefix.trim().to_string();
            let res = ctx.session.update_config(|c| {
                let p = c.platforms.entry(key.clone()).or_default();
                p.read_rules = rules_to_save.clone();
            });
            match res {
                Ok(()) => ctx.set_status("Settings saved."),
                Err(e) => ctx.set_status(format!("Failed to save settings: {e}")),
            }
        }
    }
}

/// Shared Notification Events card with per-event toggle, template editor, `? Variables` popup,
/// voice picker, pitch slider (`-12..+12` st, step `0.5`, Reset), sound file picker, and threshold input.
#[derive(Debug, Clone)]
pub struct NotificationsCard {
    pub platform_key: String,
    pub specs: &'static [NotificationEventSpec],
    pub configs: BTreeMap<String, NotificationEventConfig>,
    pub threshold_texts: BTreeMap<String, String>,
    pub expanded_event: Option<String>,
}

impl NotificationsCard {
    /// Creates a `NotificationsCard` initialized from `cfg`.
    pub fn new(
        platform_key: impl Into<String>,
        specs: &'static [NotificationEventSpec],
        cfg: &Config,
    ) -> Self {
        let key = platform_key.into();
        let mut card = Self {
            platform_key: key,
            specs,
            configs: BTreeMap::new(),
            threshold_texts: BTreeMap::new(),
            expanded_event: None,
        };
        card.sync_from_config(cfg);
        card
    }

    /// Synchronizes all event configs and threshold text buffers from `cfg`.
    pub fn sync_from_config(&mut self, cfg: &Config) {
        let p_notifs = cfg
            .platforms
            .get(&self.platform_key)
            .map(|p| &p.notifications);
        for spec in self.specs {
            let conf = p_notifs
                .and_then(|m| m.get(spec.key))
                .cloned()
                .unwrap_or_else(|| NotificationEventConfig {
                    enabled: spec.default_enabled,
                    template: spec.fallback_template.to_string(),
                    voice: String::new(),
                    pitch: 0.0,
                    sound_file: String::new(),
                    threshold: 0.0,
                });
            let thresh_str = if conf.threshold > 0.0 {
                format_threshold(conf.threshold)
            } else {
                String::new()
            };
            self.configs.insert(spec.key.to_string(), conf);
            self.threshold_texts
                .insert(spec.key.to_string(), thresh_str);
        }
    }

    /// Sets the pitch override (semitones) for one event and persists it.
    pub fn set_event_pitch(&mut self, event_key: &str, pitch: f32, ctx: &mut UiContext) {
        let clamped = clamp_pitch_semitones(pitch);
        let conf = self.configs.entry(event_key.to_string()).or_default();
        conf.pitch = clamped;
        let saved = conf.clone();
        let pkey = self.platform_key.clone();
        let ekey = event_key.to_string();
        let _ = ctx.session.update_config(|c| {
            let p = c.platforms.entry(pkey.clone()).or_default();
            p.notifications.insert(ekey.clone(), saved.clone());
        });
        ctx.set_status("Settings saved.");
    }

    /// Sets the sound file path for one event and persists it.
    pub fn set_event_sound_file(&mut self, event_key: &str, path: String, ctx: &mut UiContext) {
        let conf = self.configs.entry(event_key.to_string()).or_default();
        conf.sound_file = path;
        let saved = conf.clone();
        let pkey = self.platform_key.clone();
        let ekey = event_key.to_string();
        let _ = ctx.session.update_config(|c| {
            let p = c.platforms.entry(pkey.clone()).or_default();
            p.notifications.insert(ekey.clone(), saved.clone());
        });
        ctx.set_status("Settings saved.");
    }

    /// Sets the threshold for one event directly from text (negative/invalid clamped to `0.0`).
    pub fn set_event_threshold_text(&mut self, event_key: &str, raw: &str, ctx: &mut UiContext) {
        self.threshold_texts
            .insert(event_key.to_string(), raw.to_string());
        let parsed = raw
            .trim()
            .parse::<f64>()
            .ok()
            .filter(|v| v.is_finite() && *v > 0.0)
            .unwrap_or(0.0);
        let conf = self.configs.entry(event_key.to_string()).or_default();
        conf.threshold = parsed;
        let saved = conf.clone();
        let pkey = self.platform_key.clone();
        let ekey = event_key.to_string();
        let _ = ctx.session.update_config(|c| {
            let p = c.platforms.entry(pkey.clone()).or_default();
            p.notifications.insert(ekey.clone(), saved.clone());
        });
        ctx.set_status("Settings saved.");
    }

    /// Renders the Obsidian Slate Notification Events section card.
    pub fn ui(
        &mut self,
        ui: &mut Ui,
        subtitle: &str,
        oauth_hint: Option<&str>,
        oauth_connected: bool,
        ctx: &mut UiContext,
    ) {
        let enabled_models = ctx.session.config().tts.effective_enabled_models();
        let pkey = self.platform_key.clone();
        let mut changed_events: Vec<(String, NotificationEventConfig)> = Vec::new();

        section_card(ui, "Notification Events", subtitle, |ui| {
            if let Some(hint) = oauth_hint {
                if !oauth_connected {
                    callout_banner(ui, hint, BadgeTone::Amber);
                    ui.add_space(6.0);
                }
            }

            for spec in self.specs {
                let is_locked = spec.requires_oauth && !oauth_connected;
                let conf = self.configs.entry(spec.key.to_string()).or_insert_with(|| {
                    NotificationEventConfig {
                        enabled: spec.default_enabled,
                        template: spec.fallback_template.to_string(),
                        ..Default::default()
                    }
                });
                let thresh_buf = self
                    .threshold_texts
                    .entry(spec.key.to_string())
                    .or_insert_with(|| {
                        if conf.threshold > 0.0 {
                            format_threshold(conf.threshold)
                        } else {
                            String::new()
                        }
                    });
                let mut row_dirty = false;
                let is_expanded = self.expanded_event.as_deref() == Some(spec.key);

                row_card(ui, |ui| {
                    ui.add_enabled_ui(!is_locked, |ui| {
                        ui.horizontal(|ui| {
                            if toggle_switch(ui, &mut conf.enabled).changed() {
                                row_dirty = true;
                            }
                            let label_text = if is_locked {
                                format!("{} (Requires OAuth)", spec.label)
                            } else {
                                spec.label.to_string()
                            };
                            ui.label(RichText::new(label_text).strong().color(COLOR_CHROME_WHITE));

                            let vars = event_template_vars(&pkey, spec.key);
                            template_help_popup(ui, ("notif_vars", &pkey, spec.key), &vars);

                            if spec.has_threshold {
                                ui.label(
                                    RichText::new(spec.threshold_label)
                                        .size(11.5)
                                        .color(COLOR_SLATE_MUTED),
                                );
                                let t_resp = ui.add(
                                    TextEdit::singleline(thresh_buf)
                                        .hint_text("0")
                                        .desired_width(64.0),
                                );
                                if t_resp.changed() {
                                    let parsed = thresh_buf
                                        .trim()
                                        .parse::<f64>()
                                        .ok()
                                        .filter(|v| v.is_finite() && *v > 0.0)
                                        .unwrap_or(0.0);
                                    conf.threshold = parsed;
                                    row_dirty = true;
                                }
                            }

                            let btn_label = if is_expanded {
                                "Hide Audio"
                            } else {
                                "Voice / Sound"
                            };
                            if ui.small_button(btn_label).clicked() {
                                if is_expanded {
                                    self.expanded_event = None;
                                } else {
                                    self.expanded_event = Some(spec.key.to_string());
                                }
                            }
                        });

                        ui.add_space(3.0);
                        let tmpl_resp = ui.add(
                            TextEdit::singleline(&mut conf.template)
                                .hint_text(spec.fallback_template)
                                .desired_width(ui.available_width().max(220.0)),
                        );
                        if tmpl_resp.changed() {
                            row_dirty = true;
                        }

                        if is_expanded {
                            ui.add_space(6.0);
                            subgroup_box(ui, |ui| {
                                ui.horizontal(|ui| {
                                    ui.label(
                                        RichText::new("Voice Override:")
                                            .size(12.0)
                                            .color(COLOR_SLATE_MUTED),
                                    );
                                    if voice_picker(
                                        ui,
                                        ("notif_voice", &pkey, spec.key),
                                        &mut conf.voice,
                                        &enabled_models,
                                        true,
                                    ) {
                                        row_dirty = true;
                                    }
                                });

                                ui.horizontal(|ui| {
                                    ui.label(
                                        RichText::new("Pitch (st):")
                                            .size(12.0)
                                            .color(COLOR_SLATE_MUTED),
                                    );
                                    let p_resp = ui.add(
                                        Slider::new(
                                            &mut conf.pitch,
                                            MIN_PITCH_SEMITONES..=MAX_PITCH_SEMITONES,
                                        )
                                        .step_by(0.5)
                                        .suffix(" st"),
                                    );
                                    if p_resp.changed() {
                                        conf.pitch = clamp_pitch_semitones(conf.pitch);
                                        row_dirty = true;
                                    }
                                    ui.label(
                                        RichText::new(format_pitch_semitones(conf.pitch))
                                            .size(11.5)
                                            .color(COLOR_DISABLED_SLATE),
                                    );
                                    if ui.small_button("Reset").clicked() {
                                        conf.pitch = 0.0;
                                        row_dirty = true;
                                    }
                                });

                                ui.horizontal(|ui| {
                                    ui.label(
                                        RichText::new("Sound File:")
                                            .size(12.0)
                                            .color(COLOR_SLATE_MUTED),
                                    );
                                    let sf_resp = ui.add(
                                        TextEdit::singleline(&mut conf.sound_file)
                                            .hint_text("Optional .wav / .mp3 / .ogg alert")
                                            .desired_width(
                                                ui.available_width().clamp(140.0, 320.0),
                                            ),
                                    );
                                    if sf_resp.changed() {
                                        row_dirty = true;
                                    }
                                    if ui.small_button("Browse...").clicked() {
                                        if let Some(path) = ctx.dialogs.pick_file(
                                            "Select Notification Sound",
                                            &["wav", "mp3", "ogg", "flac"],
                                        ) {
                                            conf.sound_file = path.to_string_lossy().into_owned();
                                            row_dirty = true;
                                        }
                                    }
                                    if !conf.sound_file.is_empty()
                                        && ui.small_button("Clear").clicked()
                                    {
                                        conf.sound_file.clear();
                                        row_dirty = true;
                                    }
                                });
                            });
                        }
                    });
                });

                if row_dirty {
                    changed_events.push((spec.key.to_string(), conf.clone()));
                }
                ui.add_space(4.0);
            }
        });

        if !changed_events.is_empty() {
            let res = ctx.session.update_config(|c| {
                let p = c.platforms.entry(pkey.clone()).or_default();
                for (ekey, val) in &changed_events {
                    p.notifications.insert(ekey.clone(), val.clone());
                }
            });
            match res {
                Ok(()) => ctx.set_status("Settings saved."),
                Err(e) => ctx.set_status(format!("Failed to save settings: {e}")),
            }
        }
    }
}

/// Renders a colored status dot followed by bold status label text.
pub fn status_indicator_row(ui: &mut Ui, status_code: &str, detail: &str) {
    ui.horizontal(|ui| {
        ui.spacing_mut().item_spacing.x = 8.0;
        let color = status_dot_color(status_code);
        let (rect, _) = ui.allocate_exact_size(Vec2::splat(10.0), Sense::hover());
        ui.painter().circle_filled(rect.center(), 4.5, color);
        ui.label(
            RichText::new(detail)
                .size(13.0)
                .strong()
                .color(COLOR_CHROME_WHITE),
        );
    });
}

/// Renders a subtle section tab strip inside a platform tab so long tabs stay navigable.
pub fn platform_subnav_bar(
    ui: &mut Ui,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    sections: &[&str],
    active_idx: &mut usize,
) {
    ui.push_id(id_salt, |ui| {
        ui.horizontal_wrapped(|ui| {
            for (idx, label) in sections.iter().enumerate() {
                let selected = *active_idx == idx;
                let btn = egui::Button::new(RichText::new(*label).strong().size(12.5).color(
                    if selected {
                        tc_ui_kit::COLOR_OBSIDIAN_SLATE
                    } else {
                        COLOR_SLATE_MUTED
                    },
                ))
                .fill(if selected {
                    tc_ui_kit::COLOR_SKY_BLUE
                } else {
                    tc_ui_kit::COLOR_BUTTON_SURFACE
                })
                .corner_radius(CornerRadius::same(6));
                if ui.add(btn).clicked() {
                    *active_idx = idx;
                }
            }
        });
    });
}

/// Parses a comma-separated list of ignored chat command prefixes.
pub fn parse_comma_prefixes(raw: &str) -> Vec<String> {
    raw.split(',')
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToOwned::to_owned)
        .collect()
}

fn format_threshold(val: f64) -> String {
    if (val - val.round()).abs() < 1e-6 {
        format!("{:.0}", val.round())
    } else {
        format!("{val}")
    }
}
