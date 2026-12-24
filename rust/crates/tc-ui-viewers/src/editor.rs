//! Add / Edit Viewer override modal dialog state, validation, persistence, and voice preview.

use std::sync::Arc;

use egui::{
    Align, Align2, Color32, CornerRadius, Frame, Id, Layout, Margin, RichText, Stroke, Ui, Vec2,
};
use tc_app::Session;
use tc_audio::PlayOptions;
use tc_chat::resolve_effective_speed;
use tc_config::{
    clamp_pitch_semitones, Config, ViewerAccount, ViewerConfig, MAX_PITCH_SEMITONES,
    MIN_PITCH_SEMITONES,
};
use tc_tts::DEFAULT_VOICE_ID;
use tc_ui_kit::{
    badge_pill_small, callout_banner, danger_button, platform_color, platform_display_name,
    primary_button, row_card, subgroup_box, subtle_divider, voice_picker, BadgeTone, ToastKind,
    UiContext, UiEvent, COLOR_CARD_BORDER, COLOR_CARD_SURFACE, COLOR_CHROME_WHITE,
    COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
};

use crate::helpers::{
    build_viewer_profile, clean_voice_display_name, effective_base_pitch, effective_base_speed,
    format_effective_pitch_hint, format_pitch_semitones, format_viewer_accounts_title,
    normalize_account_handle, normalize_viewer_speed, resolve_effective_pitch, MAX_VIEWER_SPEED,
    MIN_VIEWER_SPEED, SUPPORTED_PLATFORMS,
};

/// Result emitted by [`ViewerEditorState::ui`] after rendering one frame.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum EditorAction {
    None,
    Cancelled,
    Saved { key: String, title: String },
}

/// Editable state backing the Add / Edit Viewer modal dialog.
#[derive(Debug, Clone)]
pub struct ViewerEditorState {
    pub open: bool,
    pub existing_key: Option<String>,
    pub accounts: Vec<ViewerAccount>,
    pub new_platform: String,
    pub new_handle: String,
    pub nickname: String,
    pub voice_id: String,
    /// `0.0` means inherit platform/global default speed; otherwise `0.5..=2.0`.
    pub speed: f32,
    /// Additive pitch offset in semitones (`-12.0..=12.0`, step `0.5`).
    pub pitch: f32,
    pub ignored: bool,
    pub allowed: bool,
    pub error: Option<String>,
}

impl Default for ViewerEditorState {
    fn default() -> Self {
        Self {
            open: false,
            existing_key: None,
            accounts: Vec::new(),
            new_platform: "twitch".to_string(),
            new_handle: String::new(),
            nickname: String::new(),
            voice_id: String::new(),
            speed: 0.0,
            pitch: 0.0,
            ignored: false,
            allowed: false,
            error: None,
        }
    }
}

impl ViewerEditorState {
    /// Opens the modal in Add mode.
    pub fn open_add(&mut self) {
        *self = Self {
            open: true,
            new_platform: "twitch".to_string(),
            ..Self::default()
        };
    }

    /// Opens the modal in Edit mode populated from an existing viewer profile.
    pub fn open_edit(&mut self, key: &str, vc: &ViewerConfig) {
        let accounts = vc.effective_accounts();
        let next_plat =
            if accounts.len() == 1 && accounts[0].platform.eq_ignore_ascii_case("twitch") {
                "youtube"
            } else {
                "twitch"
            };
        *self = Self {
            open: true,
            existing_key: Some(key.to_string()),
            accounts,
            new_platform: next_plat.to_string(),
            new_handle: String::new(),
            nickname: vc.nickname.clone(),
            voice_id: vc.voice.clone(),
            speed: normalize_viewer_speed(vc.speed),
            pitch: clamp_pitch_semitones(vc.pitch),
            ignored: vc.ignored,
            allowed: vc.allowed,
            error: None,
        };
    }

    /// Closes the modal and clears transient validation errors.
    pub fn close(&mut self) {
        self.open = false;
        self.error = None;
    }

    /// Adds the currently typed `(new_platform, new_handle)` account pair if valid and not a duplicate.
    /// Returns `true` if a handle was processed (added or already existed).
    pub fn add_account_from_input(&mut self) -> bool {
        let uid = normalize_account_handle(&self.new_handle);
        if uid.is_empty() {
            return false;
        }
        let plat = {
            let p = self.new_platform.trim().to_ascii_lowercase();
            if p.is_empty() {
                "twitch".to_string()
            } else {
                p
            }
        };
        let duplicate = self.accounts.iter().any(|a| {
            a.platform.eq_ignore_ascii_case(&plat) && a.user_id.eq_ignore_ascii_case(&uid)
        });
        if !duplicate {
            self.accounts.push(ViewerAccount {
                platform: plat,
                user_id: uid,
            });
        }
        self.new_handle.clear();
        self.error = None;
        true
    }

    /// Removes the linked platform account at `idx` if within bounds.
    pub fn remove_account(&mut self, idx: usize) {
        if idx < self.accounts.len() {
            self.accounts.remove(idx);
        }
    }

    /// Returns the primary platform used for resolving base speed/pitch hints in the dialog.
    pub fn active_platform(&self) -> &str {
        if let Some(first) = self.accounts.first() {
            &first.platform
        } else {
            &self.new_platform
        }
    }

    /// Validates the draft (including any pending typed account handle), clamps speed/pitch,
    /// and saves directly through `session.update_config(...)`.
    pub fn save_to_session(&mut self, session: &Session) -> Result<(String, ViewerConfig), String> {
        if !self.new_handle.trim().is_empty() {
            let _ = self.add_account_from_input();
        }
        let (key, vc) = build_viewer_profile(
            self.accounts.clone(),
            &self.voice_id,
            self.speed,
            self.pitch,
            &self.nickname,
            self.ignored,
            self.allowed,
        )
        .inspect_err(|err| {
            self.error = Some(err.clone());
        })?;

        let existing_key = self.existing_key.clone();
        session
            .update_config(|cfg| {
                if let Some(old) = existing_key.as_deref() {
                    if !old.is_empty() && old != key {
                        cfg.viewers.remove(old);
                    }
                }
                cfg.viewers.insert(key.clone(), vc.clone());
            })
            .inspect_err(|err| {
                self.error = Some(err.clone());
            })?;

        self.open = false;
        self.error = None;
        Ok((key, vc))
    }

    /// Renders the centered Add/Edit Viewer modal dialog.
    pub fn ui(
        &mut self,
        egui_ctx: &egui::Context,
        ctx: &mut UiContext,
        cfg: &Config,
        tts_enabled: bool,
        enabled_models: &[String],
    ) -> EditorAction {
        if !self.open {
            return EditorAction::None;
        }

        let is_edit = self.existing_key.is_some();
        let title = if is_edit {
            "Edit Viewer Override"
        } else {
            "Add Viewer Override"
        };

        let mut action = EditorAction::None;
        let mut keep_open = self.open;

        let base_platform = self.active_platform().to_string();
        let base_speed = effective_base_speed(cfg, &base_platform);
        let base_pitch = effective_base_pitch(cfg, &base_platform);

        let frame = Frame::NONE
            .fill(COLOR_CARD_SURFACE)
            .stroke(Stroke::new(1.5, COLOR_CARD_BORDER))
            .corner_radius(CornerRadius::same(10))
            .inner_margin(Margin::same(16));

        egui::Window::new(title)
            .id(Id::unique("tc_viewer_editor_modal"))
            .open(&mut keep_open)
            .collapsible(false)
            .resizable(false)
            .anchor(Align2::CENTER_CENTER, Vec2::ZERO)
            .fixed_size(Vec2::new(580.0, 690.0))
            .frame(frame)
            .show(egui_ctx, |ui| {
                egui::ScrollArea::vertical()
                    .id_salt("tc_viewer_editor_scroll")
                    .max_height(600.0)
                    .show(ui, |ui| {
                        self.render_accounts_section(ui);
                        ui.add_space(6.0);
                        subtle_divider(ui);
                        ui.add_space(6.0);

                        self.render_identity_section(ui);

                        if tts_enabled {
                            ui.add_space(6.0);
                            subtle_divider(ui);
                            ui.add_space(6.0);
                            self.render_voice_section(
                                ui,
                                ctx,
                                cfg,
                                enabled_models,
                                &base_platform,
                                base_speed,
                                base_pitch,
                            );
                        }

                        ui.add_space(6.0);
                        subtle_divider(ui);
                        ui.add_space(6.0);
                        self.render_moderation_section(ui);

                        if let Some(err) = &self.error {
                            ui.add_space(6.0);
                            callout_banner(ui, err, BadgeTone::Rose);
                        }
                    });

                ui.add_space(8.0);
                subtle_divider(ui);
                ui.add_space(6.0);

                ui.horizontal(|ui| {
                    if tts_enabled && ui.button("Preview Voice").clicked() {
                        let preview_name = if !self.nickname.trim().is_empty() {
                            self.nickname.trim().to_string()
                        } else if let Some(first) = self.accounts.first() {
                            first.user_id.clone()
                        } else {
                            "viewer".to_string()
                        };
                        let preview_voice = if self.voice_id.trim().is_empty() {
                            cfg.effective_chat_rules(&base_platform).voice
                        } else {
                            self.voice_id.clone()
                        };
                        let session = Arc::clone(&ctx.session);
                        trigger_voice_preview(
                            ctx,
                            &session,
                            &preview_name,
                            &preview_voice,
                            resolve_effective_speed(base_speed, self.speed),
                            resolve_effective_pitch(base_pitch, self.pitch),
                        );
                    }

                    ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                        let save_label = if is_edit {
                            "Save Changes"
                        } else {
                            "Add Viewer"
                        };
                        if primary_button(ui, save_label).clicked() {
                            match self.save_to_session(&ctx.session) {
                                Ok((key, vc)) => {
                                    let formatted = format_viewer_accounts_title(&vc);
                                    action = EditorAction::Saved {
                                        key,
                                        title: formatted,
                                    };
                                }
                                Err(err) => {
                                    self.error = Some(err);
                                }
                            }
                        }
                        ui.add_space(6.0);
                        if ui.button("Cancel").clicked() {
                            self.close();
                            action = EditorAction::Cancelled;
                        }
                    });
                });
            });

        if !keep_open && self.open {
            self.close();
            if action == EditorAction::None {
                action = EditorAction::Cancelled;
            }
        }

        action
    }

    fn render_accounts_section(&mut self, ui: &mut Ui) {
        ui.label(
            RichText::new("Linked Platform Accounts")
                .size(13.5)
                .strong()
                .color(COLOR_SKY_SOFT),
        );
        ui.add_space(4.0);

        subgroup_box(ui, |ui| {
            if self.accounts.is_empty() {
                ui.label(
                    RichText::new("No linked platform accounts yet — add one below.")
                        .italics()
                        .size(12.0)
                        .color(COLOR_DISABLED_SLATE),
                );
            } else {
                let mut remove_idx = None;
                for (idx, acc) in self.accounts.iter().enumerate() {
                    row_card(ui, |ui| {
                        ui.horizontal(|ui| {
                            let p_col = platform_color(&acc.platform);
                            badge_pill_small(
                                ui,
                                platform_display_name(&acc.platform),
                                platform_badge_tone(&acc.platform),
                            );
                            ui.label(
                                RichText::new(&acc.user_id)
                                    .strong()
                                    .color(COLOR_CHROME_WHITE),
                            );
                            ui.label(
                                RichText::new(format!(
                                    "({}:{})",
                                    acc.platform,
                                    acc.user_id.to_ascii_lowercase()
                                ))
                                .size(11.0)
                                .color(p_col.lerp_to_gamma(Color32::WHITE, 0.35)),
                            );
                            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                                if danger_button(ui, "Remove", false).clicked() {
                                    remove_idx = Some(idx);
                                }
                            });
                        });
                    });
                    ui.add_space(3.0);
                }
                if let Some(idx) = remove_idx {
                    self.remove_account(idx);
                }
            }
        });

        ui.add_space(6.0);
        ui.label(
            RichText::new("Add Platform Handle:")
                .size(12.0)
                .color(COLOR_SLATE_MUTED),
        );
        ui.horizontal(|ui| {
            egui::ComboBox::from_id_salt("tc_viewer_add_platform")
                .selected_text(platform_display_name(&self.new_platform))
                .width(105.0)
                .show_ui(ui, |ui| {
                    for &plat in SUPPORTED_PLATFORMS {
                        ui.selectable_value(
                            &mut self.new_platform,
                            plat.to_string(),
                            platform_display_name(plat),
                        );
                    }
                });

            let resp = ui.add(
                egui::TextEdit::singleline(&mut self.new_handle)
                    .hint_text("Username or User ID (no @ needed)")
                    .desired_width((ui.available_width() - 108.0).max(160.0)),
            );
            let enter_pressed = resp.lost_focus() && ui.input(|i| i.key_pressed(egui::Key::Enter));
            if ui.button("Add Account").clicked() || enter_pressed {
                let _ = self.add_account_from_input();
            }
        });
    }

    fn render_identity_section(&mut self, ui: &mut Ui) {
        ui.label(
            RichText::new("Spoken Nickname Alias")
                .size(13.5)
                .strong()
                .color(COLOR_SKY_SOFT),
        );
        ui.add_space(4.0);
        ui.add(
            egui::TextEdit::singleline(&mut self.nickname)
                .hint_text("Leave blank to speak actual username")
                .desired_width(ui.available_width()),
        );
    }

    #[allow(clippy::too_many_arguments)]
    fn render_voice_section(
        &mut self,
        ui: &mut Ui,
        _ctx: &mut UiContext,
        cfg: &Config,
        enabled_models: &[String],
        base_platform: &str,
        base_speed: f32,
        base_pitch: f32,
    ) {
        ui.label(
            RichText::new("Assigned Voice, Speed & Pitch")
                .size(13.5)
                .strong()
                .color(COLOR_SKY_SOFT),
        );
        ui.add_space(4.0);

        ui.horizontal(|ui| {
            ui.label(RichText::new("Voice:").size(12.5).color(COLOR_SLATE_MUTED));
            voice_picker(
                ui,
                "tc_viewer_editor_voice_picker",
                &mut self.voice_id,
                enabled_models,
                true,
            );
        });
        if self.voice_id.trim().is_empty() {
            let inherited =
                clean_voice_display_name(&cfg.effective_chat_rules(base_platform).voice);
            ui.label(
                RichText::new(format!("Inherits effective default: {inherited}"))
                    .size(11.5)
                    .color(COLOR_DISABLED_SLATE),
            );
        }

        ui.add_space(4.0);

        // Speed slider (0.0 = inherit, or 0.5..=2.0)
        let mut inherit_speed = self.speed <= 0.0;
        ui.horizontal(|ui| {
            ui.label(RichText::new("Speed:").size(12.5).color(COLOR_SLATE_MUTED));
            if ui.checkbox(&mut inherit_speed, "Inherit").changed() {
                self.speed = if inherit_speed { 0.0 } else { 1.0 };
            }
            if !inherit_speed {
                let mut spd = self.speed.clamp(MIN_VIEWER_SPEED, MAX_VIEWER_SPEED);
                if ui
                    .add(
                        egui::Slider::new(&mut spd, MIN_VIEWER_SPEED..=MAX_VIEWER_SPEED)
                            .step_by(0.05)
                            .suffix("x"),
                    )
                    .changed()
                {
                    self.speed = spd;
                }
                if ui.small_button("Reset").clicked() {
                    self.speed = 1.0;
                }
            } else {
                badge_pill_small(
                    ui,
                    &format!("Inherit ({base_speed:.2}x base)"),
                    BadgeTone::Slate,
                );
            }
        });
        let eff_speed = resolve_effective_speed(base_speed, self.speed);
        ui.label(
            RichText::new(format!(
                "Effective speed: {eff_speed:.2}x (base {base_speed:.2}x × viewer {})",
                if self.speed <= 0.0 {
                    "1.00x".to_string()
                } else {
                    format!("{:.2}x", self.speed)
                }
            ))
            .size(11.5)
            .color(COLOR_DISABLED_SLATE),
        );

        ui.add_space(4.0);

        // Pitch offset slider (-12.0..=12.0 semitones, step 0.5, Reset button, additive hint)
        ui.horizontal(|ui| {
            ui.label(
                RichText::new("Pitch Offset:")
                    .size(12.5)
                    .color(COLOR_SLATE_MUTED),
            );
            let mut pitch = clamp_pitch_semitones(self.pitch);
            if ui
                .add(
                    egui::Slider::new(&mut pitch, MIN_PITCH_SEMITONES..=MAX_PITCH_SEMITONES)
                        .step_by(0.5)
                        .suffix(" st"),
                )
                .changed()
            {
                self.pitch = clamp_pitch_semitones(pitch);
            }
            if ui.small_button("Reset").clicked() {
                self.pitch = 0.0;
            }
            badge_pill_small(
                ui,
                &format_pitch_semitones(self.pitch),
                if clamp_pitch_semitones(self.pitch) != 0.0 {
                    BadgeTone::Sky
                } else {
                    BadgeTone::Slate
                },
            );
        });
        ui.label(
            RichText::new(format_effective_pitch_hint(base_pitch, self.pitch))
                .size(11.5)
                .color(COLOR_DISABLED_SLATE),
        );
    }

    fn render_moderation_section(&mut self, ui: &mut Ui) {
        ui.label(
            RichText::new("Moderation Rules")
                .size(13.5)
                .strong()
                .color(COLOR_SKY_SOFT),
        );
        ui.add_space(4.0);
        ui.checkbox(
            &mut self.ignored,
            "Ignore Chatter (silence completely from TTS)",
        );
        ui.checkbox(
            &mut self.allowed,
            "Always Allow / VIP (bypass bot filter restrictions)",
        );
        if self.ignored && self.allowed {
            ui.add_space(4.0);
            callout_banner(
                ui,
                "Note: Ignore takes precedence over Always Allow for speech output.",
                BadgeTone::Amber,
            );
        }
    }
}

/// Maps a platform ID to a matching semantic [`BadgeTone`].
pub(crate) fn platform_badge_tone(platform: &str) -> BadgeTone {
    match platform.trim().to_ascii_lowercase().as_str() {
        "twitch" => BadgeTone::Purple,
        "youtube" | "yt" => BadgeTone::Rose,
        "kick" => BadgeTone::Emerald,
        "tiktok" => BadgeTone::Sky,
        _ => BadgeTone::Slate,
    }
}

/// Spawns a non-blocking voice preview using the active TTS engine and audio player if available.
pub(crate) fn trigger_voice_preview(
    ctx: &mut UiContext,
    session: &Arc<Session>,
    speaker_name: &str,
    voice_id: &str,
    effective_speed: f32,
    effective_pitch: f32,
) {
    let resolved_voice = if voice_id.trim().is_empty() {
        DEFAULT_VOICE_ID.to_string()
    } else {
        voice_id.trim().to_string()
    };
    let voice_label = clean_voice_display_name(&resolved_voice);
    let pitch_label = format_pitch_semitones(effective_pitch);
    let text = format!("Hello! This is a voice preview for {speaker_name} using {voice_label}.");

    let failover = session.failover_tts_engine();
    let local_engine = session.engine();
    let player = session.player();

    if (failover.is_none() && local_engine.is_none()) || player.is_none() {
        let msg = format!(
            "Voice preview ready: {voice_label} @ {effective_speed:.2}x, {pitch_label} (no active TTS audio engine)"
        );
        ctx.set_status(msg.clone());
        ctx.toast_info(msg);
        return;
    }

    let status_msg = format!("Previewing {voice_label} @ {effective_speed:.2}x, {pitch_label}...");
    ctx.set_status(status_msg.clone());
    ctx.toast_info(status_msg);

    let bus = ctx.bus.clone();
    let player = player.expect("checked above");
    ctx.spawn(async move {
        let synth_res = if let Some(fe) = failover {
            tc_tts::AsyncEngine::synthesize(fe.as_ref(), &text, &resolved_voice, effective_speed)
                .await
                .map_err(|e| e.to_string())
        } else if let Some(eng) = local_engine {
            let v = resolved_voice.clone();
            let t = text.clone();
            tokio::task::spawn_blocking(move || {
                eng.as_engine()
                    .synthesize(&t, &v, effective_speed)
                    .map_err(|e| e.to_string())
            })
            .await
            .map_err(|e| format!("preview task failed: {e}"))
            .and_then(|r| r)
        } else {
            Err("no TTS engine available".to_string())
        };

        match synth_res {
            Ok((samples, sr)) => {
                if let Err(err) = player.as_player().play_with_options(
                    &samples,
                    sr as i32,
                    &PlayOptions::default(),
                ) {
                    bus.send(UiEvent::Toast {
                        kind: ToastKind::Warning,
                        message: format!("Preview playback failed: {err}"),
                    });
                } else {
                    bus.send(UiEvent::StatusMessage(format!(
                        "Played preview: {voice_label} @ {effective_speed:.2}x, {pitch_label}"
                    )));
                }
            }
            Err(err) => {
                bus.send(UiEvent::Toast {
                    kind: ToastKind::Warning,
                    message: format!("Voice preview failed: {err}"),
                });
            }
        }
    });
}
