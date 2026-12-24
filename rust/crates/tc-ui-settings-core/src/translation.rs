//! Translation settings view: enable, target language, confidence, provider chain,
//! masked API keys, ignore phrases, cache stats, and interactive test translation.

use std::sync::Arc;

use chrono::Utc;
use egui::{RichText, Ui};
use tc_app::Session;
use tc_config::{
    normalize_translation_min_confidence, normalize_translation_provider,
    normalize_translation_routing_mode, normalize_translation_target_lang,
    TranslationProviderEntry, TRANSLATION_PROVIDER_DEEPL, TRANSLATION_PROVIDER_GOOGLE,
    TRANSLATION_PROVIDER_LIBRETRANSLATE, TRANSLATION_PROVIDER_MYMEMORY,
    TRANSLATION_PROVIDER_OLLAMA, TRANSLATION_PROVIDER_REMOTE, TRANSLATION_ROUTING_PRIORITY,
    TRANSLATION_ROUTING_ROUND_ROBIN,
};
use tc_ui_kit::{
    badge_pill_small, form_row, primary_button, row_card, section_card,
    section_card_with_header_right, subtle_divider, svg_icon, toggle_switch, BadgeTone, SvgIcon,
    UiContext, UiEvent, COLOR_DANGER_RED, COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
    COLOR_SUCCESS_GREEN,
};

use crate::common::{apply_config_update, masked_secret_edit};

const TARGET_LANGS: &[(&str, &str)] = &[
    ("en", "English (en)"),
    ("es", "Spanish (es)"),
    ("fr", "French (fr)"),
    ("de", "German (de)"),
    ("it", "Italian (it)"),
    ("pt", "Portuguese (pt)"),
    ("ja", "Japanese (ja)"),
    ("ko", "Korean (ko)"),
    ("zh", "Mandarin (zh)"),
    ("ru", "Russian (ru)"),
    ("hi", "Hindi (hi)"),
    ("tl", "Tagalog / Filipino (tl)"),
];

fn provider_display_name(id: &str) -> &'static str {
    match id {
        TRANSLATION_PROVIDER_MYMEMORY => "MyMemory (Free)",
        TRANSLATION_PROVIDER_GOOGLE => "Google Cloud Translate",
        TRANSLATION_PROVIDER_DEEPL => "DeepL API",
        TRANSLATION_PROVIDER_LIBRETRANSLATE => "LibreTranslate (Self-Hosted)",
        TRANSLATION_PROVIDER_OLLAMA => "Ollama (Local LLM)",
        TRANSLATION_PROVIDER_REMOTE => "Remote LAN Worker",
        _ => "Unknown Provider",
    }
}

/// Automatic language detection and multi-provider translation settings view.
pub struct TranslationSettingsView {
    session: Arc<Session>,
    enabled: bool,
    target_lang: String,
    min_confidence: f64,
    routing_mode: String,
    play_chime_before_speak: bool,
    providers: Vec<TranslationProviderEntry>,
    api_key_drafts: Vec<String>,
    api_key_reveals: Vec<bool>,
    ignore_phrases: Vec<String>,
    new_ignore_phrase: String,
    // Interactive test box
    test_provider: String,
    test_input: String,
    test_output: Arc<parking_lot::Mutex<Option<Result<String, String>>>>,
    remote_connected: bool,
}

impl TranslationSettingsView {
    /// Creates a new [`TranslationSettingsView`] initialized from `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            enabled: false,
            target_lang: "en".into(),
            min_confidence: 0.65,
            routing_mode: TRANSLATION_ROUTING_PRIORITY.into(),
            play_chime_before_speak: true,
            providers: Vec::new(),
            api_key_drafts: Vec::new(),
            api_key_reveals: Vec::new(),
            ignore_phrases: Vec::new(),
            new_ignore_phrase: String::new(),
            test_provider: String::new(),
            test_input: "Hola amigos, buenas noches!".into(),
            test_output: Arc::new(parking_lot::Mutex::new(None)),
            remote_connected: false,
        };
        view.sync_from_config();
        view
    }

    /// Returns the ordered list of configured translation providers.
    pub fn providers(&self) -> &[TranslationProviderEntry] {
        &self.providers
    }

    /// Reorders a provider entry up or down in the fallback chain and persists config.
    pub fn move_provider(&mut self, index: usize, up: bool, ctx: &mut UiContext) {
        if up && index == 0 {
            return;
        }
        if !up && index + 1 >= self.providers.len() {
            return;
        }
        let target = if up { index - 1 } else { index + 1 };
        self.providers.swap(index, target);
        self.api_key_drafts.swap(index, target);
        self.api_key_reveals.swap(index, target);
        self.persist_providers(ctx);
    }

    /// Adds a phrase to the ignore-translation list and persists config.
    pub fn add_ignore_phrase(&mut self, phrase: &str, ctx: &mut UiContext) -> bool {
        let clean = phrase.trim();
        if clean.is_empty() {
            return false;
        }
        if self
            .ignore_phrases
            .iter()
            .any(|p| p.eq_ignore_ascii_case(clean))
        {
            return false;
        }
        self.ignore_phrases.push(clean.to_string());
        let list = self.ignore_phrases.clone();
        apply_config_update(&self.session, ctx, "ignore phrases", |c| {
            c.translation.ignore_phrases = list;
        });
        true
    }

    fn persist_providers(&self, ctx: &mut UiContext) {
        let providers = self.providers.clone();
        let primary = providers
            .iter()
            .find(|p| p.enabled)
            .map(|p| p.provider.clone())
            .unwrap_or_else(|| TRANSLATION_PROVIDER_MYMEMORY.to_string());
        apply_config_update(&self.session, ctx, "translation providers", |c| {
            c.translation.providers = providers;
            c.translation.provider = primary;
        });
    }

    /// Reloads all widget state from `session.config()` and secrets store.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.enabled = cfg.translation.enabled;
        self.target_lang =
            normalize_translation_target_lang(&cfg.translation.target_lang).to_string();
        self.min_confidence = normalize_translation_min_confidence(cfg.translation.min_confidence);
        self.routing_mode =
            normalize_translation_routing_mode(&cfg.translation.routing_mode).to_string();
        self.play_chime_before_speak = cfg.translation.play_chime_before_speak;
        self.ignore_phrases = cfg.translation.ignore_phrases.clone();

        let mut list = cfg.translation.providers.clone();
        // Ensure all 6 supported providers (including remote) appear in the chain editor.
        for &pid in &[
            TRANSLATION_PROVIDER_MYMEMORY,
            TRANSLATION_PROVIDER_GOOGLE,
            TRANSLATION_PROVIDER_DEEPL,
            TRANSLATION_PROVIDER_LIBRETRANSLATE,
            TRANSLATION_PROVIDER_OLLAMA,
            TRANSLATION_PROVIDER_REMOTE,
        ] {
            if !list
                .iter()
                .any(|p| normalize_translation_provider(&p.provider) == pid)
            {
                list.push(TranslationProviderEntry {
                    provider: pid.to_string(),
                    enabled: pid == TRANSLATION_PROVIDER_MYMEMORY,
                    ..Default::default()
                });
            }
        }
        self.api_key_drafts = list
            .iter()
            .map(|p| self.session.translation_provider_api_key(&p.provider))
            .collect();
        self.api_key_reveals = vec![false; list.len()];
        self.providers = list;
    }

    /// Handles incoming reactive UI events.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::ConfigChanged => self.sync_from_config(),
            UiEvent::RemoteStatus { connected, .. } => {
                self.remote_connected = *connected;
            }
            _ => {}
        }
    }

    /// Renders the Translation settings view.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        egui::ScrollArea::vertical()
            .id_salt("settings_translation_scroll")
            .show(ui, |ui| {
                // 1. General Translation
                section_card_with_header_right(
                    ui,
                    "Automatic Chat Translation",
                    "Detect foreign-language chat messages and translate before speaking",
                    |ui| {
                        let (l1, l2) = self.session.translation_cache_stats();
                        badge_pill_small(
                            ui,
                            &format!("Cache: {l1} L1 / {l2} L2"),
                            BadgeTone::Slate,
                        );
                    },
                    |ui| {
                        let mut changed = false;
                        form_row(ui, 190.0, "Enable Translation:", |ui| {
                            if toggle_switch(ui, &mut self.enabled).changed() {
                                changed = true;
                            }
                        });
                        form_row(ui, 190.0, "Target Language:", |ui| {
                            let cur = TARGET_LANGS
                                .iter()
                                .find(|(id, _)| *id == self.target_lang)
                                .map(|(_, l)| *l)
                                .unwrap_or("English (en)");
                            egui::ComboBox::from_id_salt("translation_target_lang")
                                .selected_text(cur)
                                .width(220.0)
                                .show_ui(ui, |ui| {
                                    for &(code, label) in TARGET_LANGS {
                                        if ui
                                            .selectable_label(self.target_lang == code, label)
                                            .clicked()
                                        {
                                            self.target_lang = code.into();
                                            changed = true;
                                        }
                                    }
                                });
                        });
                        form_row(ui, 190.0, "Min Language Confidence:", |ui| {
                            if ui
                                .add(
                                    egui::Slider::new(&mut self.min_confidence, 0.10..=0.99)
                                        .custom_formatter(|v, _| format!("{:.0}%", v * 100.0)),
                                )
                                .changed()
                            {
                                changed = true;
                            }
                        });
                        form_row(ui, 190.0, "Routing Mode:", |ui| {
                            if ui
                                .selectable_label(
                                    self.routing_mode == TRANSLATION_ROUTING_PRIORITY,
                                    "Priority Fallback",
                                )
                                .clicked()
                            {
                                self.routing_mode = TRANSLATION_ROUTING_PRIORITY.into();
                                changed = true;
                            }
                            if ui
                                .selectable_label(
                                    self.routing_mode == TRANSLATION_ROUTING_ROUND_ROBIN,
                                    "Round Robin",
                                )
                                .clicked()
                            {
                                self.routing_mode = TRANSLATION_ROUTING_ROUND_ROBIN.into();
                                changed = true;
                            }
                        });
                        form_row(ui, 190.0, "Play Chime Before Speak:", |ui| {
                            if toggle_switch(ui, &mut self.play_chime_before_speak).changed() {
                                changed = true;
                            }
                            if ui.small_button("Clear Cache").clicked() {
                                match self.session.clear_translation_cache() {
                                    Ok(()) => ctx.toast_success("Translation cache cleared"),
                                    Err(err) => {
                                        ctx.toast_error(format!("Clear cache failed: {err}"))
                                    }
                                }
                            }
                        });

                        if changed {
                            let en = self.enabled;
                            let tl = self.target_lang.clone();
                            let mc = self.min_confidence;
                            let rm = self.routing_mode.clone();
                            let ch = self.play_chime_before_speak;
                            apply_config_update(&self.session, ctx, "translation settings", |c| {
                                c.translation.enabled = en;
                                c.translation.target_lang = tl;
                                c.translation.min_confidence = mc;
                                c.translation.routing_mode = rm;
                                c.translation.play_chime_before_speak = ch;
                            });
                        }
                    },
                );

                ui.add_space(10.0);

                // 2. Provider Chain
                section_card(
                    ui,
                    "Provider Chain",
                    "Ordered fallback / load-balancing providers (API keys stored in OS keyring)",
                    |ui| {
                        let now = Utc::now();
                        let mut move_action: Option<(usize, bool)> = None;
                        let mut dirty = false;
                        let len = self.providers.len();
                        let tr = self.session.translator();

                        for i in 0..len {
                            let pid = self.providers[i].provider.clone();
                            let st = tr.provider_status(&pid);
                            let (badge_txt, health_icon, badge_tone) = if st.in_backoff(now) {
                                ("Backoff".into(), SvgIcon::NodeBackoff, BadgeTone::Amber)
                            } else if pid == TRANSLATION_PROVIDER_REMOTE && !self.remote_connected {
                                ("Offline".into(), SvgIcon::NodeDisabled, BadgeTone::Slate)
                            } else if st.success_count > 0 {
                                (
                                    format!("{} ok", st.success_count),
                                    SvgIcon::NodeHealthy,
                                    BadgeTone::Emerald,
                                )
                            } else if self.providers[i].enabled {
                                ("Enabled".into(), SvgIcon::NodeHealthy, BadgeTone::Sky)
                            } else {
                                ("Disabled".into(), SvgIcon::NodeDisabled, BadgeTone::Slate)
                            };
                            let origin_icon = match pid.as_str() {
                                TRANSLATION_PROVIDER_REMOTE => SvgIcon::OriginRemote,
                                TRANSLATION_PROVIDER_OLLAMA => SvgIcon::OriginLocal,
                                TRANSLATION_PROVIDER_LIBRETRANSLATE => SvgIcon::OriginRemote,
                                _ => SvgIcon::OriginCloud,
                            };

                            row_card(ui, |ui| {
                                ui.horizontal(|ui| {
                                    if toggle_switch(ui, &mut self.providers[i].enabled).changed() {
                                        dirty = true;
                                    }
                                    svg_icon(ui, origin_icon, egui::Vec2::splat(16.0));
                                    ui.label(
                                        RichText::new(format!(
                                            "{}. {}",
                                            i + 1,
                                            provider_display_name(&pid)
                                        ))
                                        .strong(),
                                    );
                                    svg_icon(ui, health_icon, egui::Vec2::splat(14.0));
                                    badge_pill_small(ui, &badge_txt, badge_tone);
                                    ui.with_layout(
                                        egui::Layout::right_to_left(egui::Align::Center),
                                        |ui| {
                                            if ui
                                                .add_enabled(
                                                    i + 1 < len,
                                                    egui::Button::new("Down").small(),
                                                )
                                                .clicked()
                                            {
                                                move_action = Some((i, false));
                                            }
                                            if ui
                                                .add_enabled(i > 0, egui::Button::new("Up").small())
                                                .clicked()
                                            {
                                                move_action = Some((i, true));
                                            }
                                        },
                                    );
                                });

                                if self.providers[i].enabled {
                                    ui.add_space(4.0);
                                    match pid.as_str() {
                                        TRANSLATION_PROVIDER_MYMEMORY => {
                                            form_row(ui, 150.0, "Contact Email:", |ui| {
                                                if ui
                                                    .add(
                                                        egui::TextEdit::singleline(
                                                            &mut self.providers[i].contact_email,
                                                        )
                                                        .hint_text("optional — raises free quota")
                                                        .desired_width(260.0),
                                                    )
                                                    .changed()
                                                {
                                                    dirty = true;
                                                }
                                            });
                                        }
                                        TRANSLATION_PROVIDER_LIBRETRANSLATE => {
                                            form_row(ui, 150.0, "Endpoint URL:", |ui| {
                                                if ui
                                                    .add(
                                                        egui::TextEdit::singleline(
                                                            &mut self.providers[i].endpoint_url,
                                                        )
                                                        .hint_text("http://localhost:5000")
                                                        .desired_width(260.0),
                                                    )
                                                    .changed()
                                                {
                                                    dirty = true;
                                                }
                                            });
                                        }
                                        TRANSLATION_PROVIDER_OLLAMA => {
                                            form_row(ui, 150.0, "Endpoint URL:", |ui| {
                                                if ui
                                                    .add(
                                                        egui::TextEdit::singleline(
                                                            &mut self.providers[i].endpoint_url,
                                                        )
                                                        .hint_text("http://localhost:11434")
                                                        .desired_width(260.0),
                                                    )
                                                    .changed()
                                                {
                                                    dirty = true;
                                                }
                                            });
                                            form_row(ui, 150.0, "Model:", |ui| {
                                                if ui
                                                    .add(
                                                        egui::TextEdit::singleline(
                                                            &mut self.providers[i].model,
                                                        )
                                                        .hint_text("qwen2.5:3b")
                                                        .desired_width(200.0),
                                                    )
                                                    .changed()
                                                {
                                                    dirty = true;
                                                }
                                            });
                                        }
                                        _ => {}
                                    }

                                    if matches!(
                                        pid.as_str(),
                                        TRANSLATION_PROVIDER_GOOGLE
                                            | TRANSLATION_PROVIDER_DEEPL
                                            | TRANSLATION_PROVIDER_LIBRETRANSLATE
                                            | TRANSLATION_PROVIDER_OLLAMA
                                    ) {
                                        form_row(ui, 150.0, "API Key:", |ui| {
                                            let key_changed = masked_secret_edit(
                                                ui,
                                                ("tr_api_key", i),
                                                &mut self.api_key_drafts[i],
                                                &mut self.api_key_reveals[i],
                                                "stored in OS keyring",
                                                220.0,
                                            );
                                            if key_changed {
                                                if let Err(err) =
                                                    self.session.set_translation_provider_api_key(
                                                        &pid,
                                                        &self.api_key_drafts[i],
                                                    )
                                                {
                                                    ctx.toast_error(format!(
                                                        "Failed to save API key: {err}"
                                                    ));
                                                }
                                            }
                                        });
                                    }
                                }
                            });
                        }

                        if let Some((idx, up)) = move_action {
                            self.move_provider(idx, up, ctx);
                        } else if dirty {
                            self.persist_providers(ctx);
                        }
                    },
                );

                ui.add_space(10.0);

                // 3. Ignore Phrases
                section_card(
                    ui,
                    "Ignore Phrases",
                    "Skip translating common slang, memes, or short reactions",
                    |ui| {
                        let mut remove_idx = None;
                        ui.horizontal_wrapped(|ui| {
                            for (i, phrase) in self.ignore_phrases.iter().enumerate() {
                                egui::Frame::NONE
                                    .fill(tc_ui_kit::COLOR_SUBGROUP_SURFACE)
                                    .stroke(egui::Stroke::new(1.0, tc_ui_kit::COLOR_ROW_BORDER))
                                    .corner_radius(egui::CornerRadius::same(12))
                                    .inner_margin(egui::Margin::symmetric(8, 3))
                                    .show(ui, |ui| {
                                        ui.horizontal(|ui| {
                                            ui.label(
                                                RichText::new(phrase)
                                                    .size(12.0)
                                                    .color(COLOR_SKY_SOFT),
                                            );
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
                        if let Some(idx) = remove_idx {
                            self.ignore_phrases.remove(idx);
                            let list = self.ignore_phrases.clone();
                            apply_config_update(&self.session, ctx, "ignore phrases", |c| {
                                c.translation.ignore_phrases = list;
                            });
                        }
                        ui.add_space(4.0);
                        ui.horizontal(|ui| {
                            ui.add(
                                egui::TextEdit::singleline(&mut self.new_ignore_phrase)
                                    .hint_text("e.g., gg, lol, poggers, salamat")
                                    .desired_width(240.0),
                            );
                            if primary_button(ui, "Add Phrase").clicked() {
                                let p = self.new_ignore_phrase.clone();
                                if self.add_ignore_phrase(&p, ctx) {
                                    self.new_ignore_phrase.clear();
                                }
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 4. Interactive Test Translation
                section_card(
                    ui,
                    "Test Translation",
                    "Send a sample message through the active provider chain or a single provider",
                    |ui| {
                        ui.horizontal(|ui| {
                            let label = if self.test_provider.is_empty() {
                                "Active Provider Chain"
                            } else {
                                provider_display_name(&self.test_provider)
                            };
                            egui::ComboBox::from_id_salt("translation_test_provider")
                                .selected_text(label)
                                .width(200.0)
                                .show_ui(ui, |ui| {
                                    ui.selectable_value(
                                        &mut self.test_provider,
                                        String::new(),
                                        "Active Provider Chain",
                                    );
                                    for p in &self.providers {
                                        ui.selectable_value(
                                            &mut self.test_provider,
                                            p.provider.clone(),
                                            provider_display_name(&p.provider),
                                        );
                                    }
                                });
                            ui.add(
                                egui::TextEdit::singleline(&mut self.test_input)
                                    .desired_width(280.0),
                            );
                            if primary_button(ui, "Translate").clicked() {
                                let sess = Arc::clone(&self.session);
                                let provider = self.test_provider.clone();
                                let sample = self.test_input.clone();
                                let target_lang_for_log = self.target_lang.clone();
                                let out_slot = Arc::clone(&self.test_output);
                                *out_slot.lock() = Some(Ok("Translating...".into()));
                                ctx.spawn(async move {
                                    let res = sess
                                        .test_translation_for_provider(&provider, &sample)
                                        .await
                                        .map(|(tr, dur)| {
                                            format!(
                                                "{}  [{} -> {}, {}, {} ms]",
                                                tr.translated_text,
                                                tr.source_lang,
                                                target_lang_for_log,
                                                tr.provider,
                                                dur.as_millis()
                                            )
                                        });
                                    *out_slot.lock() = Some(res);
                                });
                            }
                        });
                        subtle_divider(ui);
                        if let Some(res) = self.test_output.lock().as_ref() {
                            match res {
                                Ok(text) => {
                                    ui.label(
                                        RichText::new(text).size(12.5).color(COLOR_SUCCESS_GREEN),
                                    );
                                }
                                Err(err) => {
                                    ui.label(
                                        RichText::new(format!("Error: {err}"))
                                            .size(12.5)
                                            .color(COLOR_DANGER_RED),
                                    );
                                }
                            }
                        } else {
                            ui.label(
                                RichText::new("Results will appear here.")
                                    .size(12.0)
                                    .color(COLOR_SLATE_MUTED),
                            );
                        }
                        let _ = COLOR_DISABLED_SLATE;
                    },
                );
            });
    }
}
