//! Shared per-platform Chat Rules & Voice Overrides panel.
//!
//! Ported from Go `internal/ui/platform_overrides.go`, including `default_pitch`
//! (`-12.0..=12.0` semitones, step `0.5`, Reset) and Inherit/Custom voice selection.

use egui::{ComboBox, RichText, Slider, Ui};
use tc_config::{
    clamp_pitch_semitones, coalesce_seconds_to_override_mode, duplicate_words_to_override_mode,
    normalize_bool_override_mode, normalize_coalesce_override_mode,
    normalize_duplicate_words_override_mode, normalize_ignore_mentions_mode,
    normalize_ignore_mentions_override_mode, normalize_voice_override_mode, Config,
    PlatformOverrides, IGNORE_MENTIONS_ALL, IGNORE_MENTIONS_OFF,
    IGNORE_MENTIONS_REPLIES_AND_LEADING, MAX_PITCH_SEMITONES, MIN_PITCH_SEMITONES,
    OVERRIDE_MODE_CUSTOM, OVERRIDE_MODE_GLOBAL, OVERRIDE_MODE_OFF, OVERRIDE_MODE_ON,
};
use tc_ui_kit::{
    form_row, section_card, subgroup_box, subtle_divider, voice_picker, UiContext,
    COLOR_DISABLED_SLATE,
};

use crate::template_vars::{format_pitch_semitones, format_voice_speed_pitch_summary};

const BOOL_ON_SPEAK_NAMES: &str = "On (Speak Names)";
const BOOL_OFF_SPEAK_NAMES: &str = "Off (Don't Speak Names)";
const BOOL_ON_NATURALIZE: &str = "On (Naturalize Handles)";
const BOOL_OFF_NATURALIZE: &str = "Off (Raw Handles)";
const BOOL_ON_SPEAK_EMOTES: &str = "On (Speak Emotes)";
const BOOL_OFF_SPEAK_EMOTES: &str = "Off (Strip Emotes)";
const BOOL_ON_DEDUPE_EMOTES: &str = "On (Once per Sentence)";
const BOOL_OFF_DEDUPE_EMOTES: &str = "Off (Allow Repeats)";
const BOOL_ON_STRIP_EMOTE_PREFIXES: &str = "On (Strip Prefixes)";
const BOOL_OFF_STRIP_EMOTE_PREFIXES: &str = "Off (Keep Full Name)";
const BOOL_ON_PLATFORM_NAME: &str = "On (Speak Platform)";
const BOOL_OFF_PLATFORM_NAME: &str = "Off (Don't Speak Platform)";
const BOOL_ON_TRANSLATE: &str = "On (Translate Foreign Chat)";
const BOOL_OFF_TRANSLATE: &str = "Off (Don't Translate)";
const BOOL_ON_HASH_VOICES: &str = "On (Auto-Assign Voices)";
const BOOL_OFF_HASH_VOICES: &str = "Off (Use Default Voice)";
const BOOL_ON_SMART_GENDER: &str = "On (Smart Gender)";
const BOOL_OFF_SMART_GENDER: &str = "Off (Any Gender)";
const BOOL_ON_ALLOW_BCASTER: &str = "On (Read Broadcaster @)";
const BOOL_OFF_ALLOW_BCASTER: &str = "Off (Ignore Broadcaster @)";
const BOOL_ON_ALERT_MENTION: &str = "On (Play Alert Sound)";
const BOOL_OFF_ALERT_MENTION: &str = "Off (No Alert Sound)";
const BOOL_ON_STRIP_ZALGO: &str = "On (Strip Zalgo Marks)";
const BOOL_OFF_STRIP_ZALGO: &str = "Off (Allow Zalgo Marks)";
const BOOL_ON_STRIP_ASCII: &str = "On (Strip Braille/ASCII Art)";
const BOOL_OFF_STRIP_ASCII: &str = "Off (Allow Braille/ASCII Art)";

const COALESCE_OPTIONS: &[(&str, &str)] = &[
    (OVERRIDE_MODE_OFF, "Off (Always Speak Name)"),
    ("10", "10 seconds"),
    ("15", "15 seconds"),
    ("20", "20 seconds (Default)"),
    ("30", "30 seconds"),
    ("60", "60 seconds"),
];

const DUP_WORDS_OPTIONS: &[(&str, &str)] = &[
    (OVERRIDE_MODE_OFF, "Off (Unlimited)"),
    ("1", "1"),
    ("2", "2 (Default)"),
    ("3", "3"),
];

const COPYPASTA_OPTIONS: &[(&str, &str)] = &[
    (OVERRIDE_MODE_OFF, "Off (Allow All)"),
    ("15", "15 seconds"),
    ("30", "30 seconds (Default)"),
    ("60", "60 seconds"),
];

const MENTIONS_OPTIONS: &[(&str, &str)] = &[
    (IGNORE_MENTIONS_OFF, "Off (Read All @ Mentions)"),
    (
        IGNORE_MENTIONS_REPLIES_AND_LEADING,
        "Ignore Replies & Leading @",
    ),
    (IGNORE_MENTIONS_ALL, "Ignore Any @ Mention"),
];

fn coalesce_label(seconds: i32) -> String {
    match seconds {
        v if v < 0 => "Off (Always Speak Name)".to_string(),
        10 => "10 seconds".to_string(),
        15 => "15 seconds".to_string(),
        0 | 20 => "20 seconds (Default)".to_string(),
        30 => "30 seconds".to_string(),
        60 => "60 seconds".to_string(),
        v => format!("{v} seconds"),
    }
}

fn dup_words_label(val: i32) -> String {
    match val {
        v if v < 0 => "Off (Unlimited)".to_string(),
        1 => "1".to_string(),
        0 | 2 => "2 (Default)".to_string(),
        3 => "3".to_string(),
        v => v.to_string(),
    }
}

fn copypasta_label(seconds: i32) -> String {
    match seconds {
        v if v < 0 => "Off (Allow All)".to_string(),
        15 => "15 seconds".to_string(),
        0 | 30 => "30 seconds (Default)".to_string(),
        60 => "60 seconds".to_string(),
        v => format!("{v} seconds"),
    }
}

fn mentions_label(mode: &str) -> &'static str {
    match normalize_ignore_mentions_mode(mode) {
        IGNORE_MENTIONS_REPLIES_AND_LEADING => "Ignore Replies & Leading @",
        IGNORE_MENTIONS_ALL => "Ignore Any @ Mention",
        _ => "Off (Read All @ Mentions)",
    }
}

/// Shared panel exposing per-platform chat filtering, voice, speed, and pitch overrides.
#[derive(Debug, Clone)]
pub struct PlatformOverridesPanel {
    pub platform_key: String,
    pub platform_title: String,
    pub overrides: PlatformOverrides,
}

impl PlatformOverridesPanel {
    /// Creates an overrides panel initialized from `cfg`.
    pub fn new(
        platform_key: impl Into<String>,
        platform_title: impl Into<String>,
        cfg: &Config,
    ) -> Self {
        let key = platform_key.into();
        let overrides = cfg
            .platforms
            .get(&key)
            .map(|p| p.overrides.clone())
            .unwrap_or_default();
        Self {
            platform_key: key,
            platform_title: platform_title.into(),
            overrides,
        }
    }

    /// Synchronizes local override state from the active `Config`.
    pub fn sync_from_config(&mut self, cfg: &Config) {
        if let Some(p) = cfg.platforms.get(&self.platform_key) {
            self.overrides = p.overrides.clone();
        }
    }

    /// Switches `voice_override_mode` to `"global"` (inherit) or `"custom"`,
    /// copying global voice, speed, and pitch on first switch to `"custom"`.
    pub fn set_voice_override_mode(&mut self, mode: &str, cfg: &mut Config) {
        let norm = normalize_voice_override_mode(mode);
        let p = cfg.platforms.entry(self.platform_key.clone()).or_default();
        if norm == OVERRIDE_MODE_GLOBAL {
            p.overrides.voice_override_mode = OVERRIDE_MODE_GLOBAL.to_string();
        } else {
            let was_custom = normalize_voice_override_mode(&p.overrides.voice_override_mode)
                == OVERRIDE_MODE_CUSTOM;
            p.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.to_string();
            if p.overrides.default_voice.trim().is_empty() {
                p.overrides.default_voice = cfg.global_chat_rules.default_voice.clone();
            }
            if p.overrides.default_speed <= 0.0 {
                let sp = cfg.global_chat_rules.default_speed;
                p.overrides.default_speed = if sp > 0.0 { sp } else { 1.0 };
            }
            if !was_custom && p.overrides.default_pitch == 0.0 {
                p.overrides.default_pitch =
                    clamp_pitch_semitones(cfg.global_chat_rules.default_pitch);
            }
        }
        self.overrides = p.overrides.clone();
    }

    /// Sets a boolean override mode (`"global"`, `"on"`, or `"off"`) and updates legacy bool field.
    pub fn set_bool_override(&mut self, field: BoolOverrideField, mode: &str, cfg: &mut Config) {
        let norm = normalize_bool_override_mode(mode);
        let p = cfg.platforms.entry(self.platform_key.clone()).or_default();
        let ov = &mut p.overrides;
        let is_on = norm == OVERRIDE_MODE_ON;
        let mode_str = norm.to_string();
        match field {
            BoolOverrideField::SpeakNames => {
                ov.speak_names_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.speak_names = is_on;
                }
            }
            BoolOverrideField::NaturalizeNames => {
                ov.naturalize_names_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.naturalize_names = is_on;
                }
            }
            BoolOverrideField::SpeakEmotes => {
                ov.speak_emotes_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.speak_emotes = is_on;
                }
            }
            BoolOverrideField::DeduplicateEmotes => {
                ov.deduplicate_emotes_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.deduplicate_emotes = is_on;
                }
            }
            BoolOverrideField::StripEmotePrefixes => {
                ov.strip_emote_prefixes_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.strip_emote_prefixes = is_on;
                }
            }
            BoolOverrideField::StripZalgo => ov.strip_zalgo_mode = mode_str,
            BoolOverrideField::StripAsciiArt => ov.strip_ascii_art_mode = mode_str,
            BoolOverrideField::SpeakPlatformName => {
                ov.speak_platform_name_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.speak_platform_name = is_on;
                }
            }
            BoolOverrideField::Translate => ov.translate_mode = mode_str,
            BoolOverrideField::HashChatterVoices => {
                ov.hash_chatter_voices_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.hash_chatter_voices = is_on;
                }
            }
            BoolOverrideField::SmartGenderVoices => {
                ov.smart_gender_voices_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.smart_gender_voices = is_on;
                }
            }
            BoolOverrideField::AllowBroadcasterMentions => {
                ov.allow_broadcaster_mentions_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.allow_broadcaster_mentions = is_on;
                }
            }
            BoolOverrideField::PlayAlertOnIgnoredMention => {
                ov.play_alert_on_ignored_mention_mode = mode_str;
                if norm != OVERRIDE_MODE_GLOBAL {
                    ov.play_alert_on_ignored_mention = is_on;
                }
            }
        }
        self.overrides = p.overrides.clone();
    }

    /// Sets the platform default pitch override in semitones (clamped to `-12.0..=12.0`, snapped to `0.5` st steps).
    pub fn set_default_pitch(&mut self, pitch: f32, cfg: &mut Config) {
        let clamped = clamp_pitch_semitones(pitch);
        let p = cfg.platforms.entry(self.platform_key.clone()).or_default();
        p.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.to_string();
        p.overrides.default_pitch = clamped;
        self.overrides = p.overrides.clone();
    }

    /// Sets the platform default speed override (clamped to `0.5..=2.0`).
    pub fn set_default_speed(&mut self, speed: f32, cfg: &mut Config) {
        let clamped = if speed.is_finite() {
            speed.clamp(0.5, 2.0)
        } else {
            1.0
        };
        let p = cfg.platforms.entry(self.platform_key.clone()).or_default();
        p.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.to_string();
        p.overrides.default_speed = clamped;
        self.overrides = p.overrides.clone();
    }

    /// Renders the Obsidian Slate `Chat Rules & Voice Overrides` section card.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let cfg = ctx.session.config();
        let g = cfg.global_chat_rules.clone();
        let tr_enabled = cfg.translation.enabled;
        let enabled_models = cfg.tts.effective_enabled_models();
        let eff_rules = cfg.effective_chat_rules(&self.platform_key);
        let (eff_hash, _) = cfg.effective_chatter_voice_rules(&self.platform_key);
        let (eff_mentions, _, _) = cfg.effective_mention_rules(&self.platform_key);

        let key = self.platform_key.clone();
        let title = self.platform_title.clone();
        let subtitle = format!(
            "Choose Global to inherit global settings or set an explicit override for {title}"
        );

        let mut pending_mutation: Option<OverrideMutation> = None;

        section_card(ui, "Chat Rules & Voice Overrides", &subtitle, |ui| {
            let label_w = 240.0;

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Speak Chatter Names:",
                ("ov_speak_names", &key),
                &self.overrides.speak_names_mode,
                g.speak_names,
                BOOL_ON_SPEAK_NAMES,
                BOOL_OFF_SPEAK_NAMES,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(BoolOverrideField::SpeakNames, m));
            }

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Naturalize Usernames:",
                ("ov_naturalize", &key),
                &self.overrides.naturalize_names_mode,
                g.naturalize_names,
                BOOL_ON_NATURALIZE,
                BOOL_OFF_NATURALIZE,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(
                    BoolOverrideField::NaturalizeNames,
                    m,
                ));
            }

            if let Some(m) = enum_override_row(
                ui,
                label_w,
                "Coalesce Consecutive Speaker:",
                ("ov_coalesce", &key),
                &normalize_coalesce_override_mode(&self.overrides.coalesce_consecutive_mode),
                &format!(
                    "Global ({})",
                    coalesce_label(g.coalesce_consecutive_seconds)
                ),
                COALESCE_OPTIONS,
                eff_rules.speak_names,
            ) {
                pending_mutation = Some(OverrideMutation::Coalesce(m));
            }

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Speak Emotes & Emojis:",
                ("ov_speak_emotes", &key),
                &self.overrides.speak_emotes_mode,
                g.speak_emotes,
                BOOL_ON_SPEAK_EMOTES,
                BOOL_OFF_SPEAK_EMOTES,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(BoolOverrideField::SpeakEmotes, m));
            }

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Deduplicate Emotes & Emojis:",
                ("ov_dedupe_emotes", &key),
                &self.overrides.deduplicate_emotes_mode,
                g.deduplicate_emotes,
                BOOL_ON_DEDUPE_EMOTES,
                BOOL_OFF_DEDUPE_EMOTES,
                eff_rules.speak_emotes,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(
                    BoolOverrideField::DeduplicateEmotes,
                    m,
                ));
            }

            if key == "twitch" {
                if let Some(m) = bool_override_row(
                    ui,
                    label_w,
                    "Strip Twitch Emote Prefixes:",
                    ("ov_strip_emote_prefixes", &key),
                    &self.overrides.strip_emote_prefixes_mode,
                    g.strip_emote_prefixes,
                    BOOL_ON_STRIP_EMOTE_PREFIXES,
                    BOOL_OFF_STRIP_EMOTE_PREFIXES,
                    eff_rules.speak_emotes,
                ) {
                    pending_mutation = Some(OverrideMutation::Bool(
                        BoolOverrideField::StripEmotePrefixes,
                        m,
                    ));
                }
            }

            if let Some(m) = enum_override_row(
                ui,
                label_w,
                "Max Consecutive Duplicate Words:",
                ("ov_dup_words", &key),
                &normalize_duplicate_words_override_mode(&self.overrides.max_duplicate_words_mode),
                &format!("Global ({})", dup_words_label(g.max_duplicate_words)),
                DUP_WORDS_OPTIONS,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::DupWords(m));
            }

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Strip Zalgo Combining Marks:",
                ("ov_strip_zalgo", &key),
                &self.overrides.strip_zalgo_mode,
                g.strip_zalgo,
                BOOL_ON_STRIP_ZALGO,
                BOOL_OFF_STRIP_ZALGO,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(BoolOverrideField::StripZalgo, m));
            }

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Strip Braille & ASCII Art:",
                ("ov_strip_ascii", &key),
                &self.overrides.strip_ascii_art_mode,
                g.strip_ascii_art,
                BOOL_ON_STRIP_ASCII,
                BOOL_OFF_STRIP_ASCII,
                true,
            ) {
                pending_mutation =
                    Some(OverrideMutation::Bool(BoolOverrideField::StripAsciiArt, m));
            }

            if let Some(m) = enum_override_row(
                ui,
                label_w,
                "Suppress Copypasta Waves:",
                ("ov_copypasta", &key),
                &normalize_coalesce_override_mode(&self.overrides.deduplicate_copypasta_mode),
                &format!(
                    "Global ({})",
                    copypasta_label(g.deduplicate_copypasta_window_seconds)
                ),
                COPYPASTA_OPTIONS,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::Copypasta(m));
            }

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Speak Platform Name Prefix:",
                ("ov_platform_name", &key),
                &self.overrides.speak_platform_name_mode,
                g.speak_platform_name,
                BOOL_ON_PLATFORM_NAME,
                BOOL_OFF_PLATFORM_NAME,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(
                    BoolOverrideField::SpeakPlatformName,
                    m,
                ));
            }

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Translate Foreign Chat:",
                ("ov_translate", &key),
                &self.overrides.translate_mode,
                tr_enabled,
                BOOL_ON_TRANSLATE,
                BOOL_OFF_TRANSLATE,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(BoolOverrideField::Translate, m));
            }

            ui.add_space(4.0);
            subtle_divider(ui);
            ui.add_space(4.0);

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Auto-Assign Chatter Voices:",
                ("ov_hash_voices", &key),
                &self.overrides.hash_chatter_voices_mode,
                g.hash_chatter_voices,
                BOOL_ON_HASH_VOICES,
                BOOL_OFF_HASH_VOICES,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(
                    BoolOverrideField::HashChatterVoices,
                    m,
                ));
            }

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Smart Gender Detection:",
                ("ov_smart_gender", &key),
                &self.overrides.smart_gender_voices_mode,
                g.smart_gender_voices,
                BOOL_ON_SMART_GENDER,
                BOOL_OFF_SMART_GENDER,
                eff_hash,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(
                    BoolOverrideField::SmartGenderVoices,
                    m,
                ));
            }

            ui.add_space(4.0);
            subtle_divider(ui);
            ui.add_space(4.0);

            if let Some(m) = enum_override_row(
                ui,
                label_w,
                "@ Mentions & Replies:",
                ("ov_mentions_mode", &key),
                normalize_ignore_mentions_override_mode(&self.overrides.ignore_mentions_override),
                &format!("Global ({})", mentions_label(&g.ignore_mentions_mode)),
                MENTIONS_OPTIONS,
                true,
            ) {
                pending_mutation = Some(OverrideMutation::MentionsMode(m));
            }

            let mentions_active = eff_mentions != IGNORE_MENTIONS_OFF;
            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Allow Broadcaster @ Mentions:",
                ("ov_allow_bcaster", &key),
                &self.overrides.allow_broadcaster_mentions_mode,
                g.allow_broadcaster_mentions,
                BOOL_ON_ALLOW_BCASTER,
                BOOL_OFF_ALLOW_BCASTER,
                mentions_active,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(
                    BoolOverrideField::AllowBroadcasterMentions,
                    m,
                ));
            }

            if let Some(m) = bool_override_row(
                ui,
                label_w,
                "Alert Sound on Ignored Mention:",
                ("ov_alert_mention", &key),
                &self.overrides.play_alert_on_ignored_mention_mode,
                g.play_alert_on_ignored_mention,
                BOOL_ON_ALERT_MENTION,
                BOOL_OFF_ALERT_MENTION,
                mentions_active,
            ) {
                pending_mutation = Some(OverrideMutation::Bool(
                    BoolOverrideField::PlayAlertOnIgnoredMention,
                    m,
                ));
            }

            ui.add_space(4.0);
            subtle_divider(ui);
            ui.add_space(4.0);

            // Voice Override selector (Inherit Global / Custom) + inline editor
            let global_speed = if g.default_speed > 0.0 {
                g.default_speed
            } else {
                1.0
            };
            let global_pitch = clamp_pitch_semitones(g.default_pitch);
            let is_custom = normalize_voice_override_mode(&self.overrides.voice_override_mode)
                == OVERRIDE_MODE_CUSTOM;
            let custom_voice = if self.overrides.default_voice.trim().is_empty() {
                g.default_voice.as_str()
            } else {
                self.overrides.default_voice.as_str()
            };
            let custom_speed = if self.overrides.default_speed > 0.0 {
                self.overrides.default_speed
            } else {
                global_speed
            };
            let custom_pitch = if !is_custom && self.overrides.default_pitch == 0.0 {
                global_pitch
            } else {
                clamp_pitch_semitones(self.overrides.default_pitch)
            };

            let global_opt_label = format!(
                "Inherit Global ({})",
                format_voice_speed_pitch_summary(&g.default_voice, global_speed, global_pitch)
            );
            let custom_opt_label = format!(
                "Custom ({})",
                format_voice_speed_pitch_summary(custom_voice, custom_speed, custom_pitch)
            );
            let selected_label = if is_custom {
                custom_opt_label.as_str()
            } else {
                global_opt_label.as_str()
            };

            let voice_row_lbl = format!("{title} Default Voice & Speed:");
            form_row(ui, label_w, &voice_row_lbl, |ui| {
                ComboBox::from_id_salt(("ov_voice_mode", &key))
                    .selected_text(selected_label)
                    .width(ui.available_width().clamp(200.0, 420.0))
                    .show_ui(ui, |ui| {
                        if ui.selectable_label(!is_custom, &global_opt_label).clicked() && is_custom
                        {
                            pending_mutation =
                                Some(OverrideMutation::VoiceMode(OVERRIDE_MODE_GLOBAL.into()));
                        }
                        if ui.selectable_label(is_custom, &custom_opt_label).clicked() && !is_custom
                        {
                            pending_mutation =
                                Some(OverrideMutation::VoiceMode(OVERRIDE_MODE_CUSTOM.into()));
                        }
                    });
            });

            if is_custom {
                ui.add_space(4.0);
                subgroup_box(ui, |ui| {
                    form_row(ui, 130.0, "Voice:", |ui| {
                        let mut selected_voice = if self.overrides.default_voice.trim().is_empty() {
                            g.default_voice.clone()
                        } else {
                            self.overrides.default_voice.clone()
                        };
                        if voice_picker(
                            ui,
                            ("ov_voice_picker", &key),
                            &mut selected_voice,
                            &enabled_models,
                            false,
                        ) {
                            pending_mutation = Some(OverrideMutation::VoiceId(selected_voice));
                        }
                    });

                    form_row(ui, 130.0, "Speed:", |ui| {
                        let mut speed = if self.overrides.default_speed > 0.0 {
                            self.overrides.default_speed
                        } else {
                            global_speed
                        };
                        let resp =
                            ui.add(Slider::new(&mut speed, 0.5..=2.0).step_by(0.05).suffix("x"));
                        if resp.changed() {
                            pending_mutation = Some(OverrideMutation::Speed(speed));
                        }
                        if ui.small_button("Reset").clicked() {
                            pending_mutation = Some(OverrideMutation::Speed(1.0));
                        }
                    });

                    form_row(ui, 130.0, "Default Pitch:", |ui| {
                        let mut pitch = clamp_pitch_semitones(self.overrides.default_pitch);
                        let resp = ui.add(
                            Slider::new(&mut pitch, MIN_PITCH_SEMITONES..=MAX_PITCH_SEMITONES)
                                .step_by(0.5)
                                .suffix(" st"),
                        );
                        ui.label(
                            RichText::new(format_pitch_semitones(pitch))
                                .size(12.0)
                                .color(COLOR_DISABLED_SLATE),
                        );
                        if resp.changed() {
                            pending_mutation = Some(OverrideMutation::Pitch(pitch));
                        }
                        if ui.small_button("Reset").clicked() {
                            pending_mutation = Some(OverrideMutation::Pitch(0.0));
                        }
                    });
                });
            }
        });

        if let Some(mutation) = pending_mutation {
            self.apply_mutation(mutation, ctx);
        }
    }

    fn apply_mutation(&mut self, mutation: OverrideMutation, ctx: &mut UiContext) {
        let key = self.platform_key.clone();
        let mut updated = None;
        let res = ctx.session.update_config(|cfg| {
            match mutation {
                OverrideMutation::Bool(field, mode) => {
                    self.set_bool_override(field, &mode, cfg);
                }
                OverrideMutation::Coalesce(mode) => {
                    let p = cfg.platforms.entry(key.clone()).or_default();
                    if mode == OVERRIDE_MODE_GLOBAL {
                        p.overrides.coalesce_consecutive_mode = OVERRIDE_MODE_GLOBAL.to_string();
                    } else if mode == OVERRIDE_MODE_OFF {
                        p.overrides.coalesce_consecutive_mode = OVERRIDE_MODE_OFF.to_string();
                        p.overrides.coalesce_consecutive_seconds = -1;
                    } else if let Ok(secs) = mode.parse::<i32>() {
                        p.overrides.coalesce_consecutive_mode =
                            coalesce_seconds_to_override_mode(secs);
                        p.overrides.coalesce_consecutive_seconds = secs;
                    }
                }
                OverrideMutation::DupWords(mode) => {
                    let p = cfg.platforms.entry(key.clone()).or_default();
                    if mode == OVERRIDE_MODE_GLOBAL {
                        p.overrides.max_duplicate_words_mode = OVERRIDE_MODE_GLOBAL.to_string();
                    } else if mode == OVERRIDE_MODE_OFF {
                        p.overrides.max_duplicate_words_mode = OVERRIDE_MODE_OFF.to_string();
                        p.overrides.max_duplicate_words = -1;
                    } else if let Ok(val) = mode.parse::<i32>() {
                        p.overrides.max_duplicate_words_mode =
                            duplicate_words_to_override_mode(val);
                        p.overrides.max_duplicate_words = val;
                    }
                }
                OverrideMutation::Copypasta(mode) => {
                    let p = cfg.platforms.entry(key.clone()).or_default();
                    p.overrides.deduplicate_copypasta_mode = mode;
                }
                OverrideMutation::MentionsMode(mode) => {
                    let p = cfg.platforms.entry(key.clone()).or_default();
                    p.overrides.ignore_mentions_override = mode.clone();
                    if mode != OVERRIDE_MODE_GLOBAL {
                        p.overrides.ignore_mentions_mode = mode;
                    }
                }
                OverrideMutation::VoiceMode(mode) => {
                    self.set_voice_override_mode(&mode, cfg);
                }
                OverrideMutation::VoiceId(voice_id) => {
                    let p = cfg.platforms.entry(key.clone()).or_default();
                    p.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.to_string();
                    p.overrides.default_voice = voice_id;
                }
                OverrideMutation::Speed(speed) => {
                    self.set_default_speed(speed, cfg);
                }
                OverrideMutation::Pitch(pitch) => {
                    self.set_default_pitch(pitch, cfg);
                }
            }
            if let Some(p) = cfg.platforms.get(&key) {
                updated = Some(p.overrides.clone());
            }
        });
        if let Some(ov) = updated {
            self.overrides = ov;
        }
        match res {
            Ok(()) => ctx.set_status("Settings saved."),
            Err(e) => ctx.set_status(format!("Failed to save settings: {e}")),
        }
    }
}

/// Identifies a boolean three-state (`global`/`on`/`off`) override setting.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum BoolOverrideField {
    SpeakNames,
    NaturalizeNames,
    SpeakEmotes,
    DeduplicateEmotes,
    StripEmotePrefixes,
    StripZalgo,
    StripAsciiArt,
    SpeakPlatformName,
    Translate,
    HashChatterVoices,
    SmartGenderVoices,
    AllowBroadcasterMentions,
    PlayAlertOnIgnoredMention,
}

enum OverrideMutation {
    Bool(BoolOverrideField, String),
    Coalesce(String),
    DupWords(String),
    Copypasta(String),
    MentionsMode(String),
    VoiceMode(String),
    VoiceId(String),
    Speed(f32),
    Pitch(f32),
}

#[allow(clippy::too_many_arguments)]
fn bool_override_row(
    ui: &mut Ui,
    label_width: f32,
    label: &str,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    current_mode: &str,
    global_val: bool,
    on_label: &str,
    off_label: &str,
    enabled: bool,
) -> Option<String> {
    let norm = normalize_bool_override_mode(current_mode);
    let global_opt = if global_val {
        format!("Global ({on_label})")
    } else {
        format!("Global ({off_label})")
    };
    let selected_text = match norm {
        OVERRIDE_MODE_ON => on_label,
        OVERRIDE_MODE_OFF => off_label,
        _ => global_opt.as_str(),
    };
    let mut next: Option<String> = None;
    form_row(ui, label_width, label, |ui| {
        ui.add_enabled_ui(enabled, |ui| {
            ComboBox::from_id_salt(id_salt)
                .selected_text(selected_text)
                .width(ui.available_width().clamp(180.0, 320.0))
                .show_ui(ui, |ui| {
                    if ui
                        .selectable_label(norm == OVERRIDE_MODE_GLOBAL, &global_opt)
                        .clicked()
                        && norm != OVERRIDE_MODE_GLOBAL
                    {
                        next = Some(OVERRIDE_MODE_GLOBAL.to_string());
                    }
                    if ui
                        .selectable_label(norm == OVERRIDE_MODE_ON, on_label)
                        .clicked()
                        && norm != OVERRIDE_MODE_ON
                    {
                        next = Some(OVERRIDE_MODE_ON.to_string());
                    }
                    if ui
                        .selectable_label(norm == OVERRIDE_MODE_OFF, off_label)
                        .clicked()
                        && norm != OVERRIDE_MODE_OFF
                    {
                        next = Some(OVERRIDE_MODE_OFF.to_string());
                    }
                });
        });
    });
    next
}

#[allow(clippy::too_many_arguments)]
fn enum_override_row(
    ui: &mut Ui,
    label_width: f32,
    label: &str,
    id_salt: impl std::hash::Hash + std::fmt::Debug,
    current_mode: &str,
    global_opt_label: &str,
    options: &[(&str, &str)],
    enabled: bool,
) -> Option<String> {
    let selected_text = if current_mode == OVERRIDE_MODE_GLOBAL {
        global_opt_label.to_string()
    } else {
        options
            .iter()
            .find(|(k, _)| *k == current_mode)
            .map(|(_, l)| (*l).to_string())
            .unwrap_or_else(|| format!("{current_mode} seconds"))
    };
    let mut next: Option<String> = None;
    form_row(ui, label_width, label, |ui| {
        ui.add_enabled_ui(enabled, |ui| {
            ComboBox::from_id_salt(id_salt)
                .selected_text(&selected_text)
                .width(ui.available_width().clamp(180.0, 320.0))
                .show_ui(ui, |ui| {
                    if ui
                        .selectable_label(current_mode == OVERRIDE_MODE_GLOBAL, global_opt_label)
                        .clicked()
                        && current_mode != OVERRIDE_MODE_GLOBAL
                    {
                        next = Some(OVERRIDE_MODE_GLOBAL.to_string());
                    }
                    for (val, opt_lbl) in options {
                        if ui
                            .selectable_label(current_mode == *val, *opt_lbl)
                            .clicked()
                            && current_mode != *val
                        {
                            next = Some((*val).to_string());
                        }
                    }
                });
        });
    });
    next
}
