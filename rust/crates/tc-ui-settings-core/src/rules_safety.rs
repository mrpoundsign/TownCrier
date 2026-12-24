//! Global chat rules, safety/blocked words, known bots manager (`tc_bots`),
//! and pronunciation/phrase expansion replacements (`tc_phrase`).

use std::sync::Arc;

use egui::{RichText, Ui};
use serde::{Deserialize, Serialize};
use tc_app::Session;
use tc_bots::{format_custom_bot_entry, parse_custom_bot_entry, Matcher as BotMatcher};
use tc_config::{
    normalize_auto_blend_count, normalize_ignore_mentions_mode, normalize_unknown_gender_policy,
    AUTO_BLEND_STEP, IGNORE_MENTIONS_ALL, IGNORE_MENTIONS_OFF, IGNORE_MENTIONS_REPLIES_AND_LEADING,
    MAX_AUTO_BLEND_COUNT, UNKNOWN_GENDER_BALANCED, UNKNOWN_GENDER_DEFAULT_VOICE,
    UNKNOWN_GENDER_PREFER_FEMININE, UNKNOWN_GENDER_PREFER_MASCULINE, UNKNOWN_GENDER_PREFER_NEUTRAL,
};
use tc_phrase::expand as expand_phrase;
use tc_ui_kit::{
    badge_pill_small, form_row, primary_button, row_card, section_card, subsection_header,
    toggle_switch, BadgeTone, UiContext, UiEvent, COLOR_DANGER_RED, COLOR_DISABLED_SLATE,
    COLOR_SKY_SOFT, COLOR_SLATE_MUTED, COLOR_SUCCESS_GREEN,
};

use crate::common::apply_config_update;

const PRONUNCIATION_EXTRA_KEY: &str = "pronunciation_replacements";

/// User-configured pronunciation/phrase replacement rule stored in `Config::extra`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PronunciationRule {
    pub pattern: String,
    pub replacement: String,
}

/// Global chat rules, safety filters, known bots, and pronunciation replacements view.
pub struct RulesSafetySettingsView {
    session: Arc<Session>,
    // Global chat rules
    speak_names: bool,
    naturalize_names: bool,
    coalesce_consecutive_seconds: i32,
    speak_emotes: bool,
    deduplicate_emotes: bool,
    strip_emote_prefixes: bool,
    max_duplicate_words: i32,
    strip_zalgo: bool,
    strip_ascii_art: bool,
    deduplicate_copypasta_window_seconds: i32,
    speak_platform_name: bool,
    ignore_mentions_mode: String,
    allow_broadcaster_mentions: bool,
    play_alert_on_ignored_mention: bool,
    hash_chatter_voices: bool,
    smart_gender_voices: bool,
    unknown_gender_policy: String,
    auto_blend_count: i32,
    avoid_reserved_chatter_voices: bool,
    // Safety / blocked words
    block_default_bad_words: bool,
    blocked_words: Vec<String>,
    new_blocked_word: String,
    // Known bots
    ignore_known_bots: bool,
    ignore_broadcaster: bool,
    bots_auto_update: bool,
    custom_bots: Vec<String>,
    new_bot_platform: String,
    new_bot_name: String,
    bot_test_name: String,
    bot_matcher: Option<BotMatcher>,
    // Pronunciation / phrase replacements
    pronunciations: Vec<PronunciationRule>,
    new_pattern: String,
    new_replacement: String,
}

impl RulesSafetySettingsView {
    /// Creates a new [`RulesSafetySettingsView`] initialized from `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            speak_names: true,
            naturalize_names: true,
            coalesce_consecutive_seconds: 20,
            speak_emotes: false,
            deduplicate_emotes: true,
            strip_emote_prefixes: true,
            max_duplicate_words: 2,
            strip_zalgo: true,
            strip_ascii_art: true,
            deduplicate_copypasta_window_seconds: 30,
            speak_platform_name: false,
            ignore_mentions_mode: IGNORE_MENTIONS_OFF.into(),
            allow_broadcaster_mentions: false,
            play_alert_on_ignored_mention: false,
            hash_chatter_voices: false,
            smart_gender_voices: true,
            unknown_gender_policy: UNKNOWN_GENDER_BALANCED.into(),
            auto_blend_count: 0,
            avoid_reserved_chatter_voices: false,
            block_default_bad_words: true,
            blocked_words: Vec::new(),
            new_blocked_word: String::new(),
            ignore_known_bots: true,
            ignore_broadcaster: false,
            bots_auto_update: false,
            custom_bots: Vec::new(),
            new_bot_platform: String::new(),
            new_bot_name: String::new(),
            bot_test_name: String::new(),
            bot_matcher: BotMatcher::new().ok(),
            pronunciations: Vec::new(),
            new_pattern: String::new(),
            new_replacement: String::new(),
        };
        view.sync_from_config();
        view
    }

    /// Returns the active pronunciation rules.
    pub fn pronunciations(&self) -> &[PronunciationRule] {
        &self.pronunciations
    }

    /// Adds a pronunciation rule and persists it into `config.extra`.
    pub fn add_pronunciation(
        &mut self,
        pattern: &str,
        replacement: &str,
        ctx: &mut UiContext,
    ) -> bool {
        let pat = pattern.trim();
        let rep = replacement.trim();
        if pat.is_empty() || rep.is_empty() {
            return false;
        }
        self.pronunciations.push(PronunciationRule {
            pattern: pat.to_string(),
            replacement: rep.to_string(),
        });
        self.persist_pronunciations(ctx);
        true
    }

    fn persist_pronunciations(&self, ctx: &mut UiContext) {
        let rules = self.pronunciations.clone();
        if let Ok(val) = serde_json::to_value(&rules) {
            apply_config_update(&self.session, ctx, "pronunciation rules", |c| {
                c.extra.insert(PRONUNCIATION_EXTRA_KEY.to_string(), val);
            });
        }
    }

    /// Reloads all widget state from `session.config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        let r = &cfg.global_chat_rules;
        self.speak_names = r.speak_names;
        self.naturalize_names = r.naturalize_names;
        self.coalesce_consecutive_seconds = r.coalesce_consecutive_seconds.max(0);
        self.speak_emotes = r.speak_emotes;
        self.deduplicate_emotes = r.deduplicate_emotes;
        self.strip_emote_prefixes = r.strip_emote_prefixes;
        self.max_duplicate_words = r.max_duplicate_words.clamp(0, 10);
        self.strip_zalgo = r.strip_zalgo;
        self.strip_ascii_art = r.strip_ascii_art;
        self.deduplicate_copypasta_window_seconds = r.deduplicate_copypasta_window_seconds.max(0);
        self.speak_platform_name = r.speak_platform_name;
        self.ignore_mentions_mode = normalize_ignore_mentions_mode(&r.ignore_mentions_mode).into();
        self.allow_broadcaster_mentions = r.allow_broadcaster_mentions;
        self.play_alert_on_ignored_mention = r.play_alert_on_ignored_mention;
        self.hash_chatter_voices = r.hash_chatter_voices;
        self.smart_gender_voices = r.smart_gender_voices;
        self.unknown_gender_policy =
            normalize_unknown_gender_policy(&r.unknown_gender_policy).into();
        self.auto_blend_count = normalize_auto_blend_count(r.auto_blend_count);
        self.avoid_reserved_chatter_voices = r.avoid_reserved_chatter_voices;

        self.block_default_bad_words = cfg.safety.block_default_bad_words;
        self.blocked_words = cfg.safety.blocked_words.clone();

        self.ignore_known_bots = cfg.bots.ignore_known_bots;
        self.ignore_broadcaster = cfg.bots.ignore_broadcaster;
        self.bots_auto_update = cfg.bots.auto_update;
        self.custom_bots = cfg.bots.custom_bots.clone();

        self.pronunciations = cfg
            .extra
            .get(PRONUNCIATION_EXTRA_KEY)
            .and_then(|v| serde_json::from_value::<Vec<PronunciationRule>>(v.clone()).ok())
            .unwrap_or_default();
    }

    /// Handles reactive UI events.
    pub fn handle_event(&mut self, event: &UiEvent) {
        if matches!(event, UiEvent::ConfigChanged) {
            self.sync_from_config();
        }
    }

    fn persist_rules(&self, ctx: &mut UiContext) {
        let speak_names = self.speak_names;
        let naturalize_names = self.naturalize_names;
        let coalesce = self.coalesce_consecutive_seconds;
        let speak_emotes = self.speak_emotes;
        let dedup_emotes = self.deduplicate_emotes;
        let strip_prefix = self.strip_emote_prefixes;
        let max_dup = self.max_duplicate_words;
        let zalgo = self.strip_zalgo;
        let ascii = self.strip_ascii_art;
        let copypasta = self.deduplicate_copypasta_window_seconds;
        let speak_plat = self.speak_platform_name;
        let mentions = self.ignore_mentions_mode.clone();
        let allow_bcast = self.allow_broadcaster_mentions;
        let alert_mention = self.play_alert_on_ignored_mention;
        let hash_v = self.hash_chatter_voices;
        let smart_g = self.smart_gender_voices;
        let unk_pol = self.unknown_gender_policy.clone();
        let auto_b = self.auto_blend_count;
        let avoid_res = self.avoid_reserved_chatter_voices;
        apply_config_update(&self.session, ctx, "global chat rules", |c| {
            let r = &mut c.global_chat_rules;
            r.speak_names = speak_names;
            r.naturalize_names = naturalize_names;
            r.coalesce_consecutive_seconds = coalesce;
            r.speak_emotes = speak_emotes;
            r.deduplicate_emotes = dedup_emotes;
            r.strip_emote_prefixes = strip_prefix;
            r.max_duplicate_words = max_dup;
            r.strip_zalgo = zalgo;
            r.strip_ascii_art = ascii;
            r.deduplicate_copypasta_window_seconds = copypasta;
            r.speak_platform_name = speak_plat;
            r.ignore_mentions_mode = mentions;
            r.allow_broadcaster_mentions = allow_bcast;
            r.play_alert_on_ignored_mention = alert_mention;
            r.hash_chatter_voices = hash_v;
            r.smart_gender_voices = smart_g;
            r.unknown_gender_policy = unk_pol;
            r.auto_blend_count = auto_b;
            r.avoid_reserved_chatter_voices = avoid_res;
        });
    }

    /// Renders the Rules, Safety, Bots, and Pronunciation settings view.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        egui::ScrollArea::vertical()
            .id_salt("settings_rules_safety_scroll")
            .show(ui, |ui| {
                // 1. Global Chat Rules
                section_card(
                    ui,
                    "Global Chat Rules",
                    "Default speech sanitization, emote handling, mentions, and voice routing",
                    |ui| {
                        let mut changed = false;
                        subsection_header(ui, "Names & Message Flow");
                        form_row(ui, 230.0, "Speak Chatter Names:", |ui| {
                            changed |= toggle_switch(ui, &mut self.speak_names).changed();
                        });
                        form_row(ui, 230.0, "Naturalize Usernames:", |ui| {
                            changed |= toggle_switch(ui, &mut self.naturalize_names).changed();
                        });
                        form_row(ui, 230.0, "Coalesce Consecutive (sec):", |ui| {
                            changed |= ui
                                .add(
                                    egui::Slider::new(&mut self.coalesce_consecutive_seconds, 0..=120)
                                        .suffix("s"),
                                )
                                .changed();
                        });
                        form_row(ui, 230.0, "Speak Platform Name:", |ui| {
                            changed |= toggle_switch(ui, &mut self.speak_platform_name).changed();
                        });

                        ui.add_space(6.0);
                        subsection_header(ui, "Emotes & Spam Protection");
                        form_row(ui, 230.0, "Speak Emotes:", |ui| {
                            changed |= toggle_switch(ui, &mut self.speak_emotes).changed();
                        });
                        form_row(ui, 230.0, "Deduplicate Emotes:", |ui| {
                            changed |= toggle_switch(ui, &mut self.deduplicate_emotes).changed();
                        });
                        form_row(ui, 230.0, "Strip Emote Prefixes:", |ui| {
                            changed |= toggle_switch(ui, &mut self.strip_emote_prefixes).changed();
                        });
                        form_row(ui, 230.0, "Max Duplicate Words:", |ui| {
                            changed |= ui
                                .add(egui::Slider::new(&mut self.max_duplicate_words, 0..=10))
                                .changed();
                        });
                        form_row(ui, 230.0, "Strip Zalgo Text:", |ui| {
                            changed |= toggle_switch(ui, &mut self.strip_zalgo).changed();
                        });
                        form_row(ui, 230.0, "Strip ASCII Art:", |ui| {
                            changed |= toggle_switch(ui, &mut self.strip_ascii_art).changed();
                        });
                        form_row(ui, 230.0, "Copypasta Dedup Window (sec):", |ui| {
                            changed |= ui
                                .add(
                                    egui::Slider::new(
                                        &mut self.deduplicate_copypasta_window_seconds,
                                        0..=300,
                                    )
                                    .suffix("s"),
                                )
                                .changed();
                        });

                        ui.add_space(6.0);
                        subsection_header(ui, "Mentions Policy");
                        form_row(ui, 230.0, "Ignore @Mentions:", |ui| {
                            egui::ComboBox::from_id_salt("rules_mentions_mode")
                                .selected_text(match self.ignore_mentions_mode.as_str() {
                                    IGNORE_MENTIONS_REPLIES_AND_LEADING => "Replies & Leading @",
                                    IGNORE_MENTIONS_ALL => "All @Mentions",
                                    _ => "Off (Speak All)",
                                })
                                .width(220.0)
                                .show_ui(ui, |ui| {
                                    for (val, lbl) in [
                                        (IGNORE_MENTIONS_OFF, "Off (Speak All)"),
                                        (
                                            IGNORE_MENTIONS_REPLIES_AND_LEADING,
                                            "Replies & Leading @",
                                        ),
                                        (IGNORE_MENTIONS_ALL, "All @Mentions"),
                                    ] {
                                        if ui
                                            .selectable_label(self.ignore_mentions_mode == val, lbl)
                                            .clicked()
                                        {
                                            self.ignore_mentions_mode = val.into();
                                            changed = true;
                                        }
                                    }
                                });
                        });
                        form_row(ui, 230.0, "Allow Broadcaster Mentions:", |ui| {
                            changed |=
                                toggle_switch(ui, &mut self.allow_broadcaster_mentions).changed();
                        });
                        form_row(ui, 230.0, "Play Alert on Ignored Mention:", |ui| {
                            changed |= toggle_switch(ui, &mut self.play_alert_on_ignored_mention)
                                .changed();
                        });

                        ui.add_space(6.0);
                        subsection_header(ui, "Smart Voices & Auto-Blending");
                        form_row(ui, 230.0, "Hash Unique Chatter Voices:", |ui| {
                            changed |= toggle_switch(ui, &mut self.hash_chatter_voices).changed();
                        });
                        form_row(ui, 230.0, "Smart Gender Voice Matching:", |ui| {
                            changed |= toggle_switch(ui, &mut self.smart_gender_voices).changed();
                        });
                        form_row(ui, 230.0, "Unknown Gender Policy:", |ui| {
                            egui::ComboBox::from_id_salt("rules_unknown_gender_policy")
                                .selected_text(&self.unknown_gender_policy)
                                .width(200.0)
                                .show_ui(ui, |ui| {
                                    for val in [
                                        UNKNOWN_GENDER_BALANCED,
                                        UNKNOWN_GENDER_PREFER_FEMININE,
                                        UNKNOWN_GENDER_PREFER_MASCULINE,
                                        UNKNOWN_GENDER_PREFER_NEUTRAL,
                                        UNKNOWN_GENDER_DEFAULT_VOICE,
                                    ] {
                                        if ui
                                            .selectable_label(
                                                self.unknown_gender_policy == val,
                                                val,
                                            )
                                            .clicked()
                                        {
                                            self.unknown_gender_policy = val.into();
                                            changed = true;
                                        }
                                    }
                                });
                        });
                        form_row(ui, 230.0, "Auto-Blend Voice Pool Count:", |ui| {
                            changed |= ui
                                .add(
                                    egui::Slider::new(
                                        &mut self.auto_blend_count,
                                        0..=MAX_AUTO_BLEND_COUNT,
                                    )
                                    .step_by(AUTO_BLEND_STEP as f64),
                                )
                                .changed();
                        });
                        form_row(ui, 230.0, "Avoid Reserved Voices:", |ui| {
                            changed |= toggle_switch(ui, &mut self.avoid_reserved_chatter_voices)
                                .changed();
                        });

                        if changed {
                            self.persist_rules(ctx);
                        }
                    },
                );

                ui.add_space(10.0);

                // 2. Safety & Blocked Words
                section_card(
                    ui,
                    "Safety & Blocked Words",
                    "Prevent profanity, slurs, or custom blocked terms from being spoken aloud",
                    |ui| {
                        form_row(ui, 230.0, "Block Default Bad Words:", |ui| {
                            if toggle_switch(ui, &mut self.block_default_bad_words).changed() {
                                let b = self.block_default_bad_words;
                                apply_config_update(&self.session, ctx, "safety rules", |c| {
                                    c.safety.block_default_bad_words = b;
                                });
                            }
                        });
                        let mut remove_idx = None;
                        ui.horizontal_wrapped(|ui| {
                            for (i, w) in self.blocked_words.iter().enumerate() {
                                egui::Frame::NONE
                                    .fill(tc_ui_kit::COLOR_SUBGROUP_SURFACE)
                                    .stroke(egui::Stroke::new(1.0, tc_ui_kit::COLOR_ROW_BORDER))
                                    .corner_radius(egui::CornerRadius::same(12))
                                    .inner_margin(egui::Margin::symmetric(8, 3))
                                    .show(ui, |ui| {
                                        ui.horizontal(|ui| {
                                            ui.label(RichText::new(w).size(12.0));
                                            if ui
                                                .small_button(
                                                    RichText::new("x").color(COLOR_DANGER_RED),
                                                )
                                                .clicked()
                                            {
                                                remove_idx = Some(i);
                                            }
                                        });
                                    });
                            }
                        });
                        if let Some(i) = remove_idx {
                            self.blocked_words.remove(i);
                            let words = self.blocked_words.clone();
                            apply_config_update(&self.session, ctx, "blocked words", |c| {
                                c.safety.blocked_words = words;
                            });
                        }
                        ui.horizontal(|ui| {
                            ui.add(
                                egui::TextEdit::singleline(&mut self.new_blocked_word)
                                    .hint_text("Add blocked word or phrase...")
                                    .desired_width(240.0),
                            );
                            if primary_button(ui, "Add Word").clicked() {
                                let w = self.new_blocked_word.trim().to_string();
                                if !w.is_empty()
                                    && !self
                                        .blocked_words
                                        .iter()
                                        .any(|existing| existing.eq_ignore_ascii_case(&w))
                                {
                                    self.blocked_words.push(w);
                                    self.new_blocked_word.clear();
                                    let words = self.blocked_words.clone();
                                    apply_config_update(&self.session, ctx, "blocked words", |c| {
                                        c.safety.blocked_words = words;
                                    });
                                }
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 3. Known Bots Manager
                section_card(
                    ui,
                    "Known Bots Manager",
                    "Automatically silence stream bots (Nightbot, StreamElements, etc.) or add custom ones",
                    |ui| {
                        let mut bot_changed = false;
                        form_row(ui, 230.0, "Ignore Known Bots:", |ui| {
                            bot_changed |= toggle_switch(ui, &mut self.ignore_known_bots).changed();
                        });
                        form_row(ui, 230.0, "Ignore Broadcaster Messages:", |ui| {
                            bot_changed |= toggle_switch(ui, &mut self.ignore_broadcaster).changed();
                        });
                        form_row(ui, 230.0, "Auto-Update Bot List:", |ui| {
                            bot_changed |= toggle_switch(ui, &mut self.bots_auto_update).changed();
                        });
                        if bot_changed {
                            let ik = self.ignore_known_bots;
                            let ib = self.ignore_broadcaster;
                            let au = self.bots_auto_update;
                            apply_config_update(&self.session, ctx, "bot settings", |c| {
                                c.bots.ignore_known_bots = ik;
                                c.bots.ignore_broadcaster = ib;
                                c.bots.auto_update = au;
                            });
                        }

                        // Quick bot check
                        ui.horizontal(|ui| {
                            ui.label(
                                RichText::new("Check username:")
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                            ui.add(
                                egui::TextEdit::singleline(&mut self.bot_test_name)
                                    .hint_text("e.g., nightbot")
                                    .desired_width(180.0),
                            );
                            if !self.bot_test_name.trim().is_empty() {
                                let name = self.bot_test_name.trim();
                                let is_known = self
                                    .bot_matcher
                                    .as_ref()
                                    .map(|m| m.is_known_bot(name))
                                    .unwrap_or(false)
                                    || self
                                        .custom_bots
                                        .iter()
                                        .any(|b| parse_custom_bot_entry(b).1.eq_ignore_ascii_case(name));
                                if is_known {
                                    badge_pill_small(ui, "Ignored Bot", BadgeTone::Amber);
                                } else {
                                    badge_pill_small(ui, "Allowed User", BadgeTone::Emerald);
                                }
                            }
                        });

                        ui.add_space(4.0);
                        let mut remove_idx = None;
                        for (i, entry) in self.custom_bots.iter().enumerate() {
                            let (plat, name) = parse_custom_bot_entry(entry);
                            row_card(ui, |ui| {
                                ui.horizontal(|ui| {
                                    if !plat.is_empty() {
                                        badge_pill_small(ui, &plat, BadgeTone::Slate);
                                    }
                                    ui.label(RichText::new(name).strong());
                                    ui.with_layout(
                                        egui::Layout::right_to_left(egui::Align::Center),
                                        |ui| {
                                            if ui
                                                .small_button(
                                                    RichText::new("Remove").color(COLOR_DANGER_RED),
                                                )
                                                .clicked()
                                            {
                                                remove_idx = Some(i);
                                            }
                                        },
                                    );
                                });
                            });
                        }
                        if let Some(i) = remove_idx {
                            self.custom_bots.remove(i);
                            let list = self.custom_bots.clone();
                            apply_config_update(&self.session, ctx, "custom bots", |c| {
                                c.bots.custom_bots = list;
                            });
                        }

                        ui.horizontal(|ui| {
                            egui::ComboBox::from_id_salt("rules_new_bot_platform")
                                .selected_text(if self.new_bot_platform.is_empty() {
                                    "All Platforms"
                                } else {
                                    &self.new_bot_platform
                                })
                                .width(120.0)
                                .show_ui(ui, |ui| {
                                    ui.selectable_value(
                                        &mut self.new_bot_platform,
                                        String::new(),
                                        "All Platforms",
                                    );
                                    for p in ["twitch", "youtube", "kick", "tiktok"] {
                                        ui.selectable_value(
                                            &mut self.new_bot_platform,
                                            p.into(),
                                            p,
                                        );
                                    }
                                });
                            ui.add(
                                egui::TextEdit::singleline(&mut self.new_bot_name)
                                    .hint_text("Bot username...")
                                    .desired_width(180.0),
                            );
                            if primary_button(ui, "Add Bot").clicked() {
                                let name = self.new_bot_name.trim();
                                if !name.is_empty() {
                                    let entry = format_custom_bot_entry(&self.new_bot_platform, name);
                                    if !self.custom_bots.contains(&entry) {
                                        self.custom_bots.push(entry);
                                        self.new_bot_name.clear();
                                        let list = self.custom_bots.clone();
                                        apply_config_update(
                                            &self.session,
                                            ctx,
                                            "custom bots",
                                            |c| c.bots.custom_bots = list,
                                        );
                                    }
                                }
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 4. Pronunciation & Phrase Replacements (`tc_phrase`)
                section_card(
                    ui,
                    "Pronunciation & Phrase Replacements",
                    "Expand choice groups like \"(gg, ggs) wp\" using tc_phrase before speaking",
                    |ui| {
                        let mut remove_idx = None;
                        for (i, rule) in self.pronunciations.iter().enumerate() {
                            row_card(ui, |ui| {
                                ui.horizontal(|ui| {
                                    ui.label(
                                        RichText::new(&rule.pattern)
                                            .monospace()
                                            .color(COLOR_SKY_SOFT),
                                    );
                                    ui.label(RichText::new("->").color(COLOR_DISABLED_SLATE));
                                    ui.label(
                                        RichText::new(&rule.replacement)
                                            .color(COLOR_SUCCESS_GREEN),
                                    );
                                    ui.with_layout(
                                        egui::Layout::right_to_left(egui::Align::Center),
                                        |ui| {
                                            if ui
                                                .small_button(
                                                    RichText::new("Remove").color(COLOR_DANGER_RED),
                                                )
                                                .clicked()
                                            {
                                                remove_idx = Some(i);
                                            }
                                        },
                                    );
                                });
                            });
                        }
                        if let Some(i) = remove_idx {
                            self.pronunciations.remove(i);
                            self.persist_pronunciations(ctx);
                        }

                        ui.horizontal(|ui| {
                            ui.add(
                                egui::TextEdit::singleline(&mut self.new_pattern)
                                    .hint_text("Pattern e.g. (brb, b r b)")
                                    .desired_width(210.0),
                            );
                            ui.label(RichText::new("->").color(COLOR_SLATE_MUTED));
                            ui.add(
                                egui::TextEdit::singleline(&mut self.new_replacement)
                                    .hint_text("Spoken replacement")
                                    .desired_width(210.0),
                            );
                            if primary_button(ui, "Add Rule").clicked() {
                                let pat = self.new_pattern.clone();
                                let rep = self.new_replacement.clone();
                                if self.add_pronunciation(&pat, &rep, ctx) {
                                    self.new_pattern.clear();
                                    self.new_replacement.clear();
                                }
                            }
                        });
                        if !self.new_pattern.trim().is_empty() {
                            let expanded = expand_phrase(&self.new_pattern);
                            if !expanded.is_empty() {
                                ui.label(
                                    RichText::new(format!(
                                        "Expanded matches: {}",
                                        expanded.join(", ")
                                    ))
                                    .size(11.5)
                                    .color(COLOR_DISABLED_SLATE),
                                );
                            }
                        }
                    },
                );
            });
    }
}
