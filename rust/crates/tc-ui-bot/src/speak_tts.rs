//! `speak_tts` sub-action editor with Voice Mode (`Default` / `Bot Voice` / `Custom`),
//! searchable `voice_picker`, Speed slider, Pitch slider (`-12.0..=12.0` st, step `0.5`, Reset),
//! and audio output routing including `@bot` (`BOT_VOICE_AUDIO_OUTPUT_SENTINEL`).

use egui::{RichText, Ui};
use tc_config::{
    clamp_pitch_semitones, normalize_tts_voice_mode, BotSubActionDef, Config,
    BOT_VOICE_AUDIO_OUTPUT_SENTINEL, MAX_PITCH_SEMITONES, MIN_PITCH_SEMITONES, TTS_VOICE_MODE_BOT,
    TTS_VOICE_MODE_CUSTOM, TTS_VOICE_MODE_DEFAULT,
};
use tc_ui_kit::{
    badge_pill_small, form_row, template_help_popup, voice_picker, BadgeTone, ToastKind, UiContext,
    UiEvent, COLOR_DISABLED_SLATE, COLOR_SKY_SOFT,
};

use crate::labels::BOT_TEMPLATE_VARS;

/// Normalized voice mode choice options for the `speak_tts` editor.
pub const VOICE_MODE_DEFAULT_LABEL: &str = "Default Voice (Global)";
pub const VOICE_MODE_BOT_LABEL: &str = "Bot Voice (Response)";
pub const VOICE_MODE_CUSTOM_LABEL: &str = "Custom Voice";
pub const VOICE_MODE_AUTO_LEGACY_LABEL: &str = "Auto (Legacy)";

/// Returns display label for a normalized `voice_mode`.
pub fn voice_mode_display_label(mode: &str, voice_id: &str) -> &'static str {
    match normalize_tts_voice_mode(mode) {
        TTS_VOICE_MODE_BOT => VOICE_MODE_BOT_LABEL,
        TTS_VOICE_MODE_DEFAULT => VOICE_MODE_DEFAULT_LABEL,
        TTS_VOICE_MODE_CUSTOM => VOICE_MODE_CUSTOM_LABEL,
        _ => {
            if !voice_id.trim().is_empty() {
                VOICE_MODE_CUSTOM_LABEL
            } else {
                VOICE_MODE_AUTO_LEGACY_LABEL
            }
        }
    }
}

/// Applies a voice mode change to `sa`, syncing `voice_id` and auto-routing output to `@bot`
/// when switching to `Bot Voice` if the user had not set an explicit output override and a
/// response output is configured on `full_cfg`.
pub fn apply_voice_mode_change(sa: &mut BotSubActionDef, new_mode: &str, full_cfg: &Config) {
    let norm = normalize_tts_voice_mode(new_mode);
    sa.voice_mode = norm.to_string();
    match norm {
        TTS_VOICE_MODE_CUSTOM => {
            if sa.voice_id.trim().is_empty() {
                sa.voice_id = full_cfg.global_chat_rules.default_voice.clone();
            }
            if sa.speed <= 0.0 {
                let def_spd = full_cfg.global_chat_rules.default_speed;
                sa.speed = if def_spd > 0.0 { def_spd } else { 1.0 };
            }
        }
        TTS_VOICE_MODE_BOT => {
            if sa.audio_output_id.trim().is_empty()
                && !full_cfg
                    .voice_detection
                    .response_output_id
                    .trim()
                    .is_empty()
            {
                sa.audio_output_id = BOT_VOICE_AUDIO_OUTPUT_SENTINEL.to_string();
            }
        }
        TTS_VOICE_MODE_DEFAULT => {
            // Keep explicit custom output if user chose one; revert auto `@bot` routing only.
            if sa.audio_output_id.trim() == BOT_VOICE_AUDIO_OUTPUT_SENTINEL {
                sa.audio_output_id.clear();
            }
        }
        _ => {}
    }
}

/// Builds `(output_id, label)` choices for `speak_tts` / `play_sound` audio output routing,
/// always including `""` (Default) and `BOT_VOICE_AUDIO_OUTPUT_SENTINEL` (`"@bot"`).
pub fn audio_output_choices(full_cfg: &Config, current_id: &str) -> Vec<(String, String)> {
    let mut out = Vec::with_capacity(full_cfg.audio.outputs.len() + 3);
    out.push((String::new(), "Default Output (Main TTS)".to_string()));

    let bot_label = if !full_cfg
        .voice_detection
        .response_output_id
        .trim()
        .is_empty()
    {
        if let Some(named) = full_cfg
            .audio
            .find_audio_output(&full_cfg.voice_detection.response_output_id)
        {
            format!("@bot — Bot Response Output ({})", named.name)
        } else {
            format!(
                "@bot — Bot Response Output ({})",
                full_cfg.voice_detection.response_output_id.trim()
            )
        }
    } else {
        "@bot — Bot Response Output (Follows Voice Settings)".to_string()
    };
    out.push((BOT_VOICE_AUDIO_OUTPUT_SENTINEL.to_string(), bot_label));

    for o in &full_cfg.audio.outputs {
        let id = o.id.trim();
        if id.is_empty() {
            continue;
        }
        let lbl = if o.name.trim().is_empty() {
            id.to_string()
        } else {
            format!("{} ({})", o.name.trim(), id)
        };
        out.push((id.to_string(), lbl));
    }

    let cur = current_id.trim();
    if !cur.is_empty() && !out.iter().any(|(id, _)| id.eq_ignore_ascii_case(cur)) {
        out.push((cur.to_string(), format!("Custom / Unknown ({cur})")));
    }

    out
}

/// Resolves effective `(voice_id, speed, pitch, has_pitch, output_id)` for previewing a
/// `speak_tts` sub-action inside the Bot Studio editor.
pub fn resolve_speak_tts_preview(
    sa: &BotSubActionDef,
    full_cfg: &Config,
) -> (String, f32, f32, bool, String) {
    let mode = normalize_tts_voice_mode(&sa.voice_mode);
    let fallback_voice = full_cfg.global_chat_rules.default_voice.trim().to_string();
    let fallback_speed = if full_cfg.global_chat_rules.default_speed > 0.0 {
        full_cfg.global_chat_rules.default_speed
    } else {
        1.0
    };
    let (voice_id, speed, pitch, has_pitch) = match mode {
        TTS_VOICE_MODE_BOT => {
            let v = {
                let rv = full_cfg.voice_detection.response_voice_id.trim();
                if rv.is_empty() {
                    fallback_voice
                } else {
                    rv.to_string()
                }
            };
            let sp = if full_cfg.voice_detection.response_speed > 0.0 {
                full_cfg.voice_detection.response_speed
            } else {
                fallback_speed
            };
            let rp = clamp_pitch_semitones(full_cfg.voice_detection.response_pitch);
            let has_resp = !full_cfg.voice_detection.response_voice_id.trim().is_empty()
                || full_cfg.voice_detection.response_speed > 0.0
                || rp != 0.0;
            (v, sp, rp, has_resp)
        }
        TTS_VOICE_MODE_CUSTOM => {
            let v = {
                let cv = sa.voice_id.trim();
                if cv.is_empty() {
                    fallback_voice
                } else {
                    cv.to_string()
                }
            };
            let sp = if sa.speed > 0.0 {
                sa.speed
            } else {
                fallback_speed
            };
            (v, sp, clamp_pitch_semitones(sa.pitch), true)
        }
        TTS_VOICE_MODE_DEFAULT => (fallback_voice, fallback_speed, 0.0, false),
        _ => {
            let v = {
                let cv = sa.voice_id.trim();
                if cv.is_empty() {
                    fallback_voice
                } else {
                    cv.to_string()
                }
            };
            let sp = if sa.speed > 0.0 {
                sa.speed
            } else {
                fallback_speed
            };
            let p = clamp_pitch_semitones(sa.pitch);
            let hp = !sa.voice_id.trim().is_empty() || p != 0.0;
            (v, sp, p, hp)
        }
    };
    let raw_out = sa.audio_output_id.trim();
    let output_id = if raw_out == BOT_VOICE_AUDIO_OUTPUT_SENTINEL {
        full_cfg
            .voice_detection
            .response_output_id
            .trim()
            .to_string()
    } else {
        raw_out.to_string()
    };
    (voice_id, speed, pitch, has_pitch, output_id)
}

/// Renders the complete `speak_tts` sub-action editor.
/// Returns `true` if `sa` was mutated.
pub fn render_speak_tts_editor(
    ui: &mut Ui,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    sa: &mut BotSubActionDef,
    full_cfg: &Config,
    ctx: &UiContext,
) -> bool {
    let mut changed = false;
    let id = ui.make_persistent_id(id_salt);
    let enabled_models = full_cfg.tts.effective_enabled_models();

    // Speech text + template help
    form_row(ui, 115.0, "Speech Text", |ui| {
        ui.vertical(|ui| {
            ui.horizontal(|ui| {
                ui.label(
                    RichText::new("Supports %variables% and {choice|groups}")
                        .size(11.0)
                        .color(COLOR_DISABLED_SLATE),
                );
                template_help_popup(ui, id.with("tts_tpl_help"), BOT_TEMPLATE_VARS);
            });
            changed |= ui
                .add(
                    egui::TextEdit::multiline(&mut sa.text)
                        .desired_rows(2)
                        .desired_width(ui.available_width().max(220.0))
                        .hint_text("e.g. Welcome %user% to the stream!"),
                )
                .changed();
        });
    });

    ui.add_space(4.0);

    // Voice Mode selector (Default / Bot Voice / Custom)
    form_row(ui, 115.0, "Voice Mode", |ui| {
        let cur_lbl = voice_mode_display_label(&sa.voice_mode, &sa.voice_id);
        egui::ComboBox::from_id_salt(id.with("voice_mode"))
            .selected_text(cur_lbl)
            .width(240.0)
            .show_ui(ui, |ui| {
                for (mode_key, mode_lbl) in [
                    (TTS_VOICE_MODE_DEFAULT, VOICE_MODE_DEFAULT_LABEL),
                    (TTS_VOICE_MODE_BOT, VOICE_MODE_BOT_LABEL),
                    (TTS_VOICE_MODE_CUSTOM, VOICE_MODE_CUSTOM_LABEL),
                ] {
                    let selected = normalize_tts_voice_mode(&sa.voice_mode) == mode_key
                        || (mode_key == TTS_VOICE_MODE_CUSTOM
                            && normalize_tts_voice_mode(&sa.voice_mode).is_empty()
                            && !sa.voice_id.trim().is_empty());
                    if ui.selectable_label(selected, mode_lbl).clicked() {
                        apply_voice_mode_change(sa, mode_key, full_cfg);
                        changed = true;
                    }
                }
            });

        let norm = normalize_tts_voice_mode(&sa.voice_mode);
        match norm {
            TTS_VOICE_MODE_BOT => {
                badge_pill_small(ui, "@bot", BadgeTone::Purple);
            }
            TTS_VOICE_MODE_DEFAULT => {
                badge_pill_small(ui, "Global", BadgeTone::Sky);
            }
            TTS_VOICE_MODE_CUSTOM => {
                badge_pill_small(ui, "Custom", BadgeTone::Emerald);
            }
            _ => {
                if sa.voice_id.trim().is_empty() {
                    badge_pill_small(ui, "Auto", BadgeTone::Slate);
                } else {
                    badge_pill_small(ui, "Custom", BadgeTone::Emerald);
                }
            }
        }
    });

    let effective_mode = {
        let norm = normalize_tts_voice_mode(&sa.voice_mode);
        if norm.is_empty() && !sa.voice_id.trim().is_empty() {
            TTS_VOICE_MODE_CUSTOM
        } else {
            norm
        }
    };

    // Voice picker / summary depending on mode
    form_row(ui, 115.0, "Voice", |ui| match effective_mode {
        TTS_VOICE_MODE_CUSTOM => {
            if voice_picker(
                ui,
                id.with("custom_voice"),
                &mut sa.voice_id,
                &enabled_models,
                true,
            ) {
                changed = true;
            }
        }
        TTS_VOICE_MODE_BOT => {
            let eff = if !full_cfg.voice_detection.response_voice_id.trim().is_empty() {
                full_cfg.voice_detection.response_voice_id.trim()
            } else if !full_cfg.global_chat_rules.default_voice.trim().is_empty() {
                full_cfg.global_chat_rules.default_voice.trim()
            } else {
                "(Global default)"
            };
            ui.label(
                RichText::new(format!("Follows Bot / Voice Response voice: {eff}"))
                    .size(12.0)
                    .color(COLOR_SKY_SOFT),
            );
        }
        _ => {
            let eff = if !full_cfg.global_chat_rules.default_voice.trim().is_empty() {
                full_cfg.global_chat_rules.default_voice.trim()
            } else {
                "(System default)"
            };
            ui.label(
                RichText::new(format!("Follows Global Default voice: {eff}"))
                    .size(12.0)
                    .color(COLOR_DISABLED_SLATE),
            );
        }
    });

    // Speed slider (0.0 = inherit, otherwise 0.5..=2.0 step 0.05)
    form_row(ui, 115.0, "Speed", |ui| {
        let mut spd = if sa.speed <= 0.0 { 1.0 } else { sa.speed };
        let resp = ui.add(
            egui::Slider::new(&mut spd, 0.5..=2.0)
                .step_by(0.05)
                .suffix("x")
                .fixed_decimals(2),
        );
        if resp.changed() {
            sa.speed = spd;
            changed = true;
        }
        if ui.small_button("Reset").clicked() {
            sa.speed = 0.0;
            changed = true;
        }
        if sa.speed <= 0.0 {
            ui.label(
                RichText::new("(inherit)")
                    .size(11.0)
                    .color(COLOR_DISABLED_SLATE),
            );
        }
    });

    // Pitch slider (-12.0..=12.0 st, step 0.5, Reset)
    form_row(ui, 115.0, "Pitch", |ui| {
        let mut pitch = clamp_pitch_semitones(sa.pitch);
        let resp = ui.add(
            egui::Slider::new(&mut pitch, MIN_PITCH_SEMITONES..=MAX_PITCH_SEMITONES)
                .step_by(0.5)
                .suffix(" st")
                .fixed_decimals(1),
        );
        if resp.changed() {
            sa.pitch = clamp_pitch_semitones(pitch);
            changed = true;
        }
        if ui.small_button("Reset").clicked() {
            sa.pitch = 0.0;
            changed = true;
        }
        if sa.pitch.abs() < f32::EPSILON {
            ui.label(
                RichText::new("(0.0 neutral)")
                    .size(11.0)
                    .color(COLOR_DISABLED_SLATE),
            );
        }
    });

    // Audio Output routing (including `@bot`)
    form_row(ui, 115.0, "Audio Output", |ui| {
        let choices = audio_output_choices(full_cfg, &sa.audio_output_id);
        let cur_label = choices
            .iter()
            .find(|(id, _)| id.eq_ignore_ascii_case(sa.audio_output_id.trim()))
            .map(|(_, l)| l.as_str())
            .unwrap_or("Default Output (Main TTS)");
        egui::ComboBox::from_id_salt(id.with("audio_output"))
            .selected_text(cur_label)
            .width(300.0)
            .show_ui(ui, |ui| {
                for (out_id, out_lbl) in &choices {
                    if ui
                        .selectable_label(
                            sa.audio_output_id.trim().eq_ignore_ascii_case(out_id),
                            out_lbl,
                        )
                        .clicked()
                    {
                        sa.audio_output_id = out_id.clone();
                        changed = true;
                    }
                }
            });
    });

    // Priority
    form_row(ui, 115.0, "Priority", |ui| {
        let mut prio = sa.priority;
        if ui
            .add(egui::DragValue::new(&mut prio).range(-10..=10))
            .changed()
        {
            sa.priority = prio;
            changed = true;
        }
        ui.label(
            RichText::new("(higher interrupts normal chat)")
                .size(11.0)
                .color(COLOR_DISABLED_SLATE),
        );
    });

    ui.add_space(4.0);
    ui.horizontal(|ui| {
        if ui.button("▶ Test TTS").clicked() {
            let sample_text = if sa.text.trim().is_empty() {
                "This is a TownCrier voice test.".to_string()
            } else {
                sa.text.trim().to_string()
            };
            let (voice_id, speed, pitch, has_pitch, output_id) =
                resolve_speak_tts_preview(sa, full_cfg);
            match ctx.session.speak_custom(tc_ws::SpeakRequest {
                text: sample_text,
                voice_id,
                speed,
                pitch,
                has_pitch,
                priority: sa.priority,
                username: "BotPreview".to_string(),
                output_id,
            }) {
                Ok(()) => ctx.bus.send(UiEvent::StatusMessage(
                    "Queued Bot TTS voice preview.".to_string(),
                )),
                Err(err) => ctx.bus.send(UiEvent::Toast {
                    kind: ToastKind::Error,
                    message: format!("TTS preview failed: {err}"),
                }),
            }
        }
    });

    changed
}
