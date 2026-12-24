//! Reusable voice picker, custom voice blender, and voice replacement wizard helpers.
//!
//! Mirrors Go `internal/ui/voice_picker.go`, `voice_blender.go`, and `voice_replacement_wizard.go`.

use std::collections::HashSet;

use egui::Ui;
use tc_config::CustomVoiceBlend;
use tc_tts::{
    all_voice_options, custom_voice_blends, make_custom_blend_id, voice_ids_for_models,
    OwnedVoiceOption,
};

use crate::components::searchable_picker;
use crate::theme::{COLOR_DISABLED_SLATE, COLOR_SKY_SOFT};

/// Filters voice options by case-insensitive substring query across ID and label.
pub fn filter_voices<'a>(voices: &'a [OwnedVoiceOption], query: &str) -> Vec<&'a OwnedVoiceOption> {
    let q = query.trim().to_ascii_lowercase();
    if q.is_empty() {
        return voices.iter().collect();
    }
    voices
        .iter()
        .filter(|v| {
            v.id.to_ascii_lowercase().contains(&q) || v.label.to_ascii_lowercase().contains(&q)
        })
        .collect()
}

/// Renders a searchable voice picker dropdown populated from `enabled_models` plus custom blends.
/// Returns `true` if `selected_voice_id` changed.
pub fn voice_picker(
    ui: &mut Ui,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    selected_voice_id: &mut String,
    enabled_models: &[String],
    include_inherit_option: bool,
) -> bool {
    let allowed: HashSet<String> = if enabled_models.is_empty() {
        HashSet::new()
    } else {
        voice_ids_for_models(enabled_models).into_iter().collect()
    };

    let mut options: Vec<(String, String)> = Vec::new();
    if include_inherit_option {
        options.push((String::new(), "Inherit Default Voice".into()));
    }
    for v in all_voice_options() {
        if allowed.is_empty() || allowed.contains(&v.id) {
            options.push((v.id, v.label));
        }
    }
    for b in custom_voice_blends() {
        let id = b.id.clone();
        if !options.iter().any(|(existing, _)| existing == &id) {
            options.push((id.clone(), format!("Custom: {} ({id})", b.name)));
        }
    }
    searchable_picker(
        ui,
        id_salt,
        selected_voice_id,
        &options,
        "Select a voice...",
    )
}

/// Normalized blend component weight in the Voice Blender UI.
#[derive(Debug, Clone, PartialEq)]
pub struct BlendIngredient {
    pub voice_id: String,
    pub weight: f32,
}

/// Normalizes blend weights so positive entries sum to `1.0`.
pub fn normalize_blend_weights(ingredients: &[BlendIngredient]) -> Vec<BlendIngredient> {
    let sum: f32 = ingredients.iter().map(|i| i.weight.max(0.0)).sum();
    if sum <= f32::EPSILON {
        return ingredients.to_vec();
    }
    ingredients
        .iter()
        .map(|i| BlendIngredient {
            voice_id: i.voice_id.clone(),
            weight: i.weight.max(0.0) / sum,
        })
        .collect()
}

/// Editable state for the Voice Blender modal/panel.
#[derive(Debug, Clone)]
pub struct VoiceBlenderState {
    pub name: String,
    pub family: String,
    pub gender: String,
    pub pitch_semitones: f32,
    pub ingredients: Vec<BlendIngredient>,
}

impl Default for VoiceBlenderState {
    fn default() -> Self {
        Self {
            name: String::new(),
            family: "kokoro".into(),
            gender: String::new(),
            pitch_semitones: 0.0,
            ingredients: vec![
                BlendIngredient {
                    voice_id: "af_heart".into(),
                    weight: 0.6,
                },
                BlendIngredient {
                    voice_id: "am_adam".into(),
                    weight: 0.4,
                },
            ],
        }
    }
}

impl VoiceBlenderState {
    /// Builds a [`CustomVoiceBlend`] from the current two-voice blend state.
    pub fn build_blend(&self) -> Result<CustomVoiceBlend, String> {
        let name = self.name.trim();
        if name.is_empty() {
            return Err("Blend name is required".into());
        }
        let active: Vec<BlendIngredient> = self
            .ingredients
            .iter()
            .filter(|i| !i.voice_id.trim().is_empty() && i.weight > 0.0)
            .cloned()
            .collect();
        if active.len() < 2 {
            return Err("Select at least two voices with weight > 0".into());
        }
        let norm = normalize_blend_weights(&active[..2]);
        let family = if self.family.trim().is_empty() {
            "kokoro"
        } else {
            self.family.trim()
        };
        let existing = custom_voice_blends();
        let id = make_custom_blend_id(family, name, &existing);
        Ok(CustomVoiceBlend {
            id,
            name: name.to_string(),
            family: family.to_string(),
            voice_a: norm[0].voice_id.trim().to_string(),
            voice_b: norm[1].voice_id.trim().to_string(),
            weight_b: norm[1].weight.clamp(0.0, 1.0),
            gender: self.gender.trim().to_string(),
            pitch: tc_config::clamp_pitch_semitones(self.pitch_semitones),
        })
    }

    /// Renders the Voice Blender controls inline inside `ui`. Returns `true` when user clicks Save.
    pub fn ui(&mut self, ui: &mut Ui, enabled_models: &[String]) -> bool {
        let mut save_clicked = false;
        ui.horizontal(|ui| {
            ui.label("Name:");
            ui.text_edit_singleline(&mut self.name);
        });
        ui.horizontal(|ui| {
            ui.label("Family:");
            egui::ComboBox::from_id_salt("voice_blender_family")
                .selected_text(&self.family)
                .show_ui(ui, |ui| {
                    ui.selectable_value(&mut self.family, "kokoro".into(), "kokoro");
                    ui.selectable_value(&mut self.family, "kokoro_intl".into(), "kokoro_intl");
                    ui.selectable_value(&mut self.family, "supertonic".into(), "supertonic");
                });
        });
        ui.horizontal(|ui| {
            ui.label("Baked Pitch (st):");
            ui.add(
                egui::Slider::new(
                    &mut self.pitch_semitones,
                    tc_config::MIN_PITCH_SEMITONES..=tc_config::MAX_PITCH_SEMITONES,
                )
                .step_by(0.5),
            );
            if ui.small_button("Reset").clicked() {
                self.pitch_semitones = 0.0;
            }
        });
        ui.add_space(4.0);
        ui.label(
            egui::RichText::new("Voice Mix")
                .strong()
                .color(COLOR_SKY_SOFT),
        );
        let mut remove_idx = None;
        for (i, ing) in self.ingredients.iter_mut().enumerate() {
            ui.horizontal(|ui| {
                voice_picker(
                    ui,
                    ("blend_ing", i),
                    &mut ing.voice_id,
                    enabled_models,
                    false,
                );
                ui.add(egui::Slider::new(&mut ing.weight, 0.0..=1.0).text("w"));
                if ui.small_button("Remove").clicked() {
                    remove_idx = Some(i);
                }
            });
        }
        if let Some(i) = remove_idx {
            if self.ingredients.len() > 2 {
                self.ingredients.remove(i);
            }
        }
        ui.horizontal(|ui| {
            if ui.button("Normalize").clicked() {
                self.ingredients = normalize_blend_weights(&self.ingredients);
            }
            if ui.button("Save Blend").clicked() {
                save_clicked = true;
            }
        });
        ui.label(
            egui::RichText::new("Weights are automatically normalized when saved.")
                .size(11.0)
                .color(COLOR_DISABLED_SLATE),
        );
        save_clicked
    }
}

/// Wizard state for bulk-replacing a removed voice ID across viewer/platform/bot configs.
#[derive(Debug, Clone, Default)]
pub struct VoiceReplacementState {
    pub open: bool,
    pub missing_voice_id: String,
    pub replacement_voice_id: String,
    pub affected_count: usize,
}
