//! Multi-Language Voice Subtitles tab view.
//!
//! Covers master subtitles & OBS overlay toggles, source/target language lists with
//! drag-free reorder controls, partial stabilization mode, font scale/color/position/
//! alignment/max-lines/fade styling, OBS Browser Source URL copy/open actions, and a
//! live stacked multi-language subtitle preview box.

use std::sync::Arc;

use egui::{Align, CornerRadius, Frame, Layout, Margin, RichText, ScrollArea, Stroke, Ui};
use tc_app::Session;
use tc_config::{
    normalize_voice_subtitles_config, SUBTITLE_PARTIAL_MODE_ITALIC, SUBTITLE_PARTIAL_MODE_OFF,
};
use tc_stt::spoken_language_name;
use tc_translate::{language_badge, language_name};
use tc_ui_kit::{
    badge_pill_small, color_picker_row, empty_state, form_row, open_external_url, parse_hex_color,
    primary_button, row_card, section_card, section_card_with_header_right, subsection_header,
    subtle_divider, toggle_switch, BadgeTone, TopNavRequest, UiContext, UiEvent, COLOR_CARD_BORDER,
    COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE, COLOR_INPUT_WELL, COLOR_PLACEHOLDER_GRAY,
    COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
};
use tc_ws::{parse_subtitles_overlay_style, SubtitleEvent, SubtitlesOverlayStyle};

use crate::helpers::{
    broadcast_subtitle_overlay_reload, build_spoken_language_options,
    build_target_language_options, format_subtitle_fade_option, format_subtitle_max_lines_option,
    format_subtitle_partial_mode_option, format_subtitle_scale_option, parse_subtitle_fade_option,
    parse_subtitle_max_lines_option, parse_subtitle_partial_mode_option,
    parse_subtitle_scale_option, persist_config_update, SUBTITLE_FADE_OPTIONS,
    SUBTITLE_MAX_LINES_OPTIONS, SUBTITLE_PARTIAL_MODE_OPTIONS, SUBTITLE_SCALE_OPTIONS,
};

const COLOR_PRESETS: &[&str] = &["#F8FAFC", "#38BDF8", "#0F172A", "#FCD34D", "#86EFAC"];

/// Multi-Language Voice Subtitles configuration and live preview view.
pub struct SubtitlesTabView {
    session: Arc<Session>,

    // Core toggles
    subtitles_enabled: bool,
    overlay_enabled: bool,

    // Languages
    spoken_languages: Vec<String>,
    add_spoken_code: String,
    target_languages: Vec<String>,
    add_target_code: String,

    // Layout & behavior
    partial_mode: String,
    overlay_position: String,
    overlay_align: String,
    overlay_fade_seconds: i32,
    overlay_scale: i32,
    overlay_max_lines: i32,

    // Visual style fields backed by SubtitlesOverlayStyle JSON
    style: SubtitlesOverlayStyle,

    // Live subtitle test & preview state
    test_phrase: String,
    test_in_flight: bool,
    latest_subtitle: Option<SubtitleEvent>,
    preview_cleared: bool,
    last_error: String,
}

impl SubtitlesTabView {
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            subtitles_enabled: false,
            overlay_enabled: false,
            spoken_languages: vec!["en".to_string(), "tl".to_string()],
            add_spoken_code: "en".to_string(),
            target_languages: vec!["en".to_string(), "tl".to_string(), "ja".to_string()],
            add_target_code: "es".to_string(),
            partial_mode: SUBTITLE_PARTIAL_MODE_ITALIC.to_string(),
            overlay_position: "bottom".to_string(),
            overlay_align: "center".to_string(),
            overlay_fade_seconds: 10,
            overlay_scale: 100,
            overlay_max_lines: 2,
            style: SubtitlesOverlayStyle::default(),
            test_phrase: "Hello everyone, welcome back to the stream!".to_string(),
            test_in_flight: false,
            latest_subtitle: None,
            preview_cleared: false,
            last_error: String::new(),
        };
        view.sync_from_config();
        view
    }

    /// Returns the live OBS Browser Source URL for `/overlay/subtitles`.
    pub fn obs_overlay_url(&self) -> String {
        self.session.overlay_url("/overlay/subtitles", None)
    }

    /// Returns the latest subtitle event currently displayed in the preview card.
    pub fn latest_subtitle(&self) -> Option<&SubtitleEvent> {
        self.latest_subtitle.as_ref()
    }

    /// Synchronizes all editable fields from `Session::config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        let mut vs = cfg.voice_subtitles.clone();
        normalize_voice_subtitles_config(&mut vs);

        let partial_mode = vs.effective_partial_mode().to_string();
        self.subtitles_enabled = vs.enabled;
        self.overlay_enabled = cfg.websocket.subtitles_overlay_enabled;
        self.spoken_languages = vs.spoken_languages;
        self.target_languages = vs.target_languages;
        self.partial_mode = partial_mode;
        self.overlay_position = if vs.overlay_position.eq_ignore_ascii_case("top") {
            "top".to_string()
        } else {
            "bottom".to_string()
        };
        self.overlay_align = if vs.overlay_align.eq_ignore_ascii_case("left") {
            "left".to_string()
        } else {
            "center".to_string()
        };
        self.overlay_fade_seconds = vs.overlay_fade_seconds;
        self.overlay_scale = vs.overlay_scale;
        self.overlay_max_lines = vs.overlay_max_lines;
        self.style = parse_subtitles_overlay_style(&vs.overlay_style_json);
        if self.style.sub_font_scale <= 0.0 {
            self.style.sub_font_scale = f64::from(vs.overlay_scale.max(50));
        }

        // Advance add_target_code to first unconfigured target language if already added.
        if self
            .target_languages
            .iter()
            .any(|c| c == &self.add_target_code)
        {
            if let Some((code, _)) = build_target_language_options()
                .into_iter()
                .find(|(code, _)| !self.target_languages.iter().any(|c| c == code))
            {
                self.add_target_code = code;
            }
        }
    }

    /// Processes a live reactive [`UiEvent`] from `UiBus`.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::VoiceSubtitle(ev) => {
                self.test_in_flight = false;
                if ev.kind == "clear" {
                    self.latest_subtitle = None;
                    self.preview_cleared = true;
                    self.last_error.clear();
                } else if !ev.lines.is_empty() {
                    self.latest_subtitle = Some(ev.clone());
                    self.preview_cleared = false;
                    self.last_error.clear();
                }
            }
            UiEvent::ConfigChanged => {
                self.sync_from_config();
            }
            UiEvent::SttStatus { err, .. } if !err.trim().is_empty() && self.test_in_flight => {
                self.test_in_flight = false;
                self.last_error = err.trim().to_string();
            }
            _ => {}
        }
    }

    /// Renders the Multi-Language Voice Subtitles tab.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        ScrollArea::vertical()
            .id_salt("subtitles_tab_scroll")
            .auto_shrink([false, false])
            .show(ui, |ui| {
                self.render_header_and_url_card(ui, ctx);
                ui.add_space(10.0);
                self.render_languages_card(ui, ctx);
                ui.add_space(10.0);
                self.render_appearance_card(ui, ctx);
                ui.add_space(10.0);
                self.render_live_preview_card(ui, ctx);
                ui.add_space(8.0);
            });
    }

    fn persist_style(&self, ctx: &mut UiContext) {
        let json = self.style.marshal_json_string();
        let scale_pct = self.style.sub_font_scale.round().clamp(50.0, 300.0) as i32;
        let session = Arc::clone(&self.session);
        persist_config_update(&session, ctx, |c| {
            c.voice_subtitles.overlay_style_json = json;
            c.voice_subtitles.overlay_scale = scale_pct;
        });
        broadcast_subtitle_overlay_reload(&session);
    }

    fn render_header_and_url_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let session = Arc::clone(&self.session);
        let overlay_url = self.obs_overlay_url();
        let mut nav_target: Option<&'static str> = None;

        section_card_with_header_right(
            ui,
            "Multi-Language Voice Subtitles",
            "Live translated captions rendered in OBS Browser Source with provisional streaming stabilization",
            |ui| {
                if ui.small_button("Translation Providers →").clicked() {
                    nav_target = Some("Translation");
                }
                if ui.small_button("Speech Recognition →").clicked() {
                    nav_target = Some("Speech Recognition");
                }
            },
            |ui| {
                ui.horizontal(|ui| {
                    if toggle_switch(ui, &mut self.subtitles_enabled).changed() {
                        let on = self.subtitles_enabled;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_subtitles.enabled = on;
                            if on {
                                c.set_voice_detection_enabled(true);
                                c.websocket.subtitles_overlay_enabled = true;
                            }
                        });
                        if on {
                            self.overlay_enabled = true;
                        }
                        broadcast_subtitle_overlay_reload(&session);
                        ctx.set_status(if on {
                            "Multi-language Voice Subtitles enabled (overlay & Voice Detection armed)."
                        } else {
                            "Multi-language Voice Subtitles disabled."
                        });
                    }
                    ui.label(
                        RichText::new("Enable Multi-Language Voice Subtitles")
                            .strong()
                            .color(COLOR_CHROME_WHITE),
                    );
                });

                ui.horizontal(|ui| {
                    if toggle_switch(ui, &mut self.overlay_enabled).changed() {
                        let on = self.overlay_enabled;
                        persist_config_update(&session, ctx, |c| {
                            c.websocket.subtitles_overlay_enabled = on;
                        });
                        broadcast_subtitle_overlay_reload(&session);
                        ctx.set_status(if on {
                            "OBS Subtitles Browser Source overlay enabled."
                        } else {
                            "OBS Subtitles Browser Source overlay disabled."
                        });
                    }
                    ui.label("Enable OBS Browser Source Subtitles Overlay (/overlay/subtitles)");
                });

                ui.add_space(6.0);
                subtle_divider(ui);
                ui.add_space(6.0);

                subsection_header(ui, "OBS Browser Source URL");
                form_row(ui, 150.0, "Overlay URL:", |ui| {
                    let mut url_display = overlay_url.clone();
                    ui.add(
                        egui::TextEdit::singleline(&mut url_display)
                            .desired_width(360.0)
                            .interactive(false),
                    );
                    if primary_button(ui, "Copy URL").clicked() {
                        ui.ctx().copy_text(overlay_url.clone());
                        ctx.set_status("Copied OBS Subtitles overlay URL to clipboard.");
                        ctx.toast_success("Copied OBS Subtitles URL.");
                    }
                    if ui.button("Open in Browser").clicked() {
                        match open_external_url(&overlay_url) {
                            Ok(()) => ctx.set_status("Opened Subtitles overlay URL in browser."),
                            Err(e) => {
                                ctx.set_status(format!("Failed to open browser URL: {e}"));
                                ctx.toast_error(format!("Failed to open URL: {e}"));
                            }
                        }
                    }
                });
            },
        );
        if let Some(section) = nav_target {
            ctx.navigate(TopNavRequest::SettingsSection(section.to_string()));
        }
    }

    fn render_languages_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let session = Arc::clone(&self.session);
        let spoken_options = build_spoken_language_options();
        let target_options = build_target_language_options();

        section_card(
            ui,
            "Source & Target Display Languages",
            "Configure spoken source languages and reorder the simultaneous OBS target caption stack",
            |ui| {
                subsection_header(ui, "Source (Spoken) Languages");
                form_row(ui, 150.0, "Add Source:", |ui| {
                    let cur = spoken_options
                        .iter()
                        .find(|(c, _)| c == &self.add_spoken_code)
                        .map(|(_, l)| l.as_str())
                        .unwrap_or("English (en)");
                    egui::ComboBox::from_id_salt("sub_add_spoken_combo")
                        .selected_text(cur)
                        .width(230.0)
                        .show_ui(ui, |ui| {
                            for (code, label) in &spoken_options {
                                ui.selectable_value(&mut self.add_spoken_code, code.clone(), label);
                            }
                        });
                    if ui.button("Add Source").clicked() {
                        let code = self.add_spoken_code.clone();
                        if !self.spoken_languages.iter().any(|c| c == &code) {
                            self.spoken_languages.push(code.clone());
                            let list = self.spoken_languages.clone();
                            persist_config_update(&session, ctx, |c| {
                                c.voice_subtitles.spoken_languages = list.clone();
                                normalize_voice_subtitles_config(&mut c.voice_subtitles);
                            });
                            ctx.set_status(format!(
                                "Added source language: {}",
                                spoken_language_name(&code)
                            ));
                        }
                    }
                });

                let mut remove_spoken: Option<String> = None;
                let can_remove_spoken = self.spoken_languages.len() > 1;
                ui.horizontal_wrapped(|ui| {
                    for code in &self.spoken_languages {
                        row_card(ui, |ui| {
                            ui.horizontal(|ui| {
                                badge_pill_small(ui, &language_badge(code), BadgeTone::Sky);
                                ui.label(spoken_language_name(code));
                                if ui
                                    .add_enabled(can_remove_spoken, egui::Button::new("✕").small())
                                    .clicked()
                                {
                                    remove_spoken = Some(code.clone());
                                }
                            });
                        });
                    }
                });
                if let Some(code) = remove_spoken {
                    self.spoken_languages.retain(|c| c != &code);
                    let list = self.spoken_languages.clone();
                    persist_config_update(&session, ctx, |c| {
                        c.voice_subtitles.spoken_languages = list.clone();
                        normalize_voice_subtitles_config(&mut c.voice_subtitles);
                    });
                }

                ui.add_space(6.0);
                subtle_divider(ui);
                ui.add_space(6.0);

                subsection_header(ui, "Target Display Languages (OBS Stack Order)");
                form_row(ui, 150.0, "Add Target:", |ui| {
                    let cur = target_options
                        .iter()
                        .find(|(c, _)| c == &self.add_target_code)
                        .map(|(_, l)| l.as_str())
                        .unwrap_or("Spanish — es");
                    egui::ComboBox::from_id_salt("sub_add_target_combo")
                        .selected_text(cur)
                        .width(230.0)
                        .show_ui(ui, |ui| {
                            for (code, label) in &target_options {
                                ui.selectable_value(&mut self.add_target_code, code.clone(), label);
                            }
                        });
                    if primary_button(ui, "Add Language").clicked() {
                        let code = self.add_target_code.clone();
                        if self.target_languages.iter().any(|c| c == &code) {
                            ctx.set_status(format!(
                                "{} is already in your OBS Display Languages list.",
                                language_name(&code)
                            ));
                        } else {
                            self.target_languages.push(code.clone());
                            let list = self.target_languages.clone();
                            persist_config_update(&session, ctx, |c| {
                                c.voice_subtitles.target_languages = list.clone();
                                normalize_voice_subtitles_config(&mut c.voice_subtitles);
                            });
                            broadcast_subtitle_overlay_reload(&session);
                            ctx.set_status(format!(
                                "Added OBS display language: {}",
                                language_name(&code)
                            ));
                        }
                    }
                });

                let len = self.target_languages.len();
                let mut move_swap: Option<(usize, usize)> = None;
                let mut remove_target: Option<String> = None;

                for (i, code) in self.target_languages.iter().enumerate() {
                    row_card(ui, |ui| {
                        ui.horizontal(|ui| {
                            if ui
                                .add_enabled(i > 0, egui::Button::new("↑").small())
                                .clicked()
                            {
                                move_swap = Some((i, i - 1));
                            }
                            if ui
                                .add_enabled(i + 1 < len, egui::Button::new("↓").small())
                                .clicked()
                            {
                                move_swap = Some((i, i + 1));
                            }
                            ui.label(
                                RichText::new(format!("#{}", i + 1))
                                    .strong()
                                    .color(COLOR_DISABLED_SLATE),
                            );
                            badge_pill_small(ui, &language_badge(code), BadgeTone::Sky);
                            ui.label(
                                RichText::new(language_name(code))
                                    .strong()
                                    .color(COLOR_CHROME_WHITE),
                            );
                            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                                if ui
                                    .add_enabled(len > 1, egui::Button::new("Remove").small())
                                    .clicked()
                                {
                                    remove_target = Some(code.clone());
                                }
                            });
                        });
                    });
                    ui.add_space(3.0);
                }

                if let Some((a, b)) = move_swap {
                    self.target_languages.swap(a, b);
                    let list = self.target_languages.clone();
                    persist_config_update(&session, ctx, |c| {
                        c.voice_subtitles.target_languages = list.clone();
                        normalize_voice_subtitles_config(&mut c.voice_subtitles);
                    });
                    broadcast_subtitle_overlay_reload(&session);
                }
                if let Some(code) = remove_target {
                    self.target_languages.retain(|c| c != &code);
                    let list = self.target_languages.clone();
                    persist_config_update(&session, ctx, |c| {
                        c.voice_subtitles.target_languages = list.clone();
                        normalize_voice_subtitles_config(&mut c.voice_subtitles);
                    });
                    broadcast_subtitle_overlay_reload(&session);
                    ctx.set_status(format!(
                        "Removed display language: {}",
                        language_name(&code)
                    ));
                }
            },
        );
    }

    fn render_appearance_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let session = Arc::clone(&self.session);

        section_card(
            ui,
            "Caption Layout, Stabilization & Style",
            "Control position, alignment, max lines, fade duration, partial stabilization, font scale, and colors",
            |ui| {
                ui.columns(2, |cols| {
                    form_row(&mut cols[0], 125.0, "Position:", |ui| {
                        let cur = if self.overlay_position == "top" {
                            "Top"
                        } else {
                            "Bottom"
                        };
                        egui::ComboBox::from_id_salt("sub_overlay_pos_combo")
                            .selected_text(cur)
                            .width(150.0)
                            .show_ui(ui, |ui| {
                                for (val, label) in [("bottom", "Bottom"), ("top", "Top")] {
                                    if ui
                                        .selectable_label(self.overlay_position == val, label)
                                        .clicked()
                                    {
                                        self.overlay_position = val.to_string();
                                        let pos = self.overlay_position.clone();
                                        persist_config_update(&session, ctx, |c| {
                                            c.voice_subtitles.overlay_position = pos;
                                        });
                                        broadcast_subtitle_overlay_reload(&session);
                                    }
                                }
                            });
                    });

                    form_row(&mut cols[1], 125.0, "Alignment:", |ui| {
                        let cur = if self.overlay_align == "left" {
                            "Left"
                        } else {
                            "Center"
                        };
                        egui::ComboBox::from_id_salt("sub_overlay_align_combo")
                            .selected_text(cur)
                            .width(150.0)
                            .show_ui(ui, |ui| {
                                for (val, label) in [("center", "Center"), ("left", "Left")] {
                                    if ui
                                        .selectable_label(self.overlay_align == val, label)
                                        .clicked()
                                    {
                                        self.overlay_align = val.to_string();
                                        let align = self.overlay_align.clone();
                                        persist_config_update(&session, ctx, |c| {
                                            c.voice_subtitles.overlay_align = align;
                                        });
                                        broadcast_subtitle_overlay_reload(&session);
                                    }
                                }
                            });
                    });

                    form_row(&mut cols[0], 125.0, "Fade Duration:", |ui| {
                        let cur = format_subtitle_fade_option(self.overlay_fade_seconds);
                        egui::ComboBox::from_id_salt("sub_overlay_fade_combo")
                            .selected_text(cur)
                            .width(170.0)
                            .show_ui(ui, |ui| {
                                for opt in SUBTITLE_FADE_OPTIONS {
                                    if ui.selectable_label(cur == *opt, *opt).clicked() {
                                        let sec = parse_subtitle_fade_option(opt);
                                        self.overlay_fade_seconds = sec;
                                        persist_config_update(&session, ctx, |c| {
                                            c.voice_subtitles.overlay_fade_seconds = sec;
                                        });
                                        broadcast_subtitle_overlay_reload(&session);
                                    }
                                }
                            });
                    });

                    form_row(&mut cols[1], 125.0, "Max Lines:", |ui| {
                        let cur = format_subtitle_max_lines_option(self.overlay_max_lines);
                        egui::ComboBox::from_id_salt("sub_overlay_max_lines_combo")
                            .selected_text(&cur)
                            .width(170.0)
                            .show_ui(ui, |ui| {
                                for opt in SUBTITLE_MAX_LINES_OPTIONS {
                                    if ui.selectable_label(cur == *opt, *opt).clicked() {
                                        let lines = parse_subtitle_max_lines_option(opt);
                                        self.overlay_max_lines = lines;
                                        persist_config_update(&session, ctx, |c| {
                                            c.voice_subtitles.overlay_max_lines = lines;
                                        });
                                        broadcast_subtitle_overlay_reload(&session);
                                    }
                                }
                            });
                    });
                });

                ui.add_space(6.0);
                subtle_divider(ui);
                ui.add_space(6.0);

                subsection_header(ui, "Partial Stabilization & Live Partials");
                ui.horizontal(|ui| {
                    let mut partials_on = self.partial_mode != SUBTITLE_PARTIAL_MODE_OFF;
                    if toggle_switch(ui, &mut partials_on).changed() {
                        let next_mode = if partials_on {
                            SUBTITLE_PARTIAL_MODE_ITALIC
                        } else {
                            SUBTITLE_PARTIAL_MODE_OFF
                        };
                        self.partial_mode = next_mode.to_string();
                        persist_config_update(&session, ctx, |c| {
                            c.voice_subtitles.set_partial_mode(next_mode);
                        });
                        broadcast_subtitle_overlay_reload(&session);
                        ctx.set_status(if partials_on {
                            "Partial stabilization / live captions enabled."
                        } else {
                            "Provisional captions disabled (final text only)."
                        });
                    }
                    ui.label("Enable live partial caption stabilization");
                    let cur_mode = format_subtitle_partial_mode_option(&self.partial_mode);
                    egui::ComboBox::from_id_salt("sub_partial_mode_combo")
                        .selected_text(cur_mode)
                        .width(210.0)
                        .show_ui(ui, |ui| {
                            for opt in SUBTITLE_PARTIAL_MODE_OPTIONS {
                                if ui.selectable_label(cur_mode == *opt, *opt).clicked() {
                                    let mode = parse_subtitle_partial_mode_option(opt);
                                    self.partial_mode = mode.to_string();
                                    persist_config_update(&session, ctx, |c| {
                                        c.voice_subtitles.set_partial_mode(mode);
                                    });
                                    broadcast_subtitle_overlay_reload(&session);
                                }
                            }
                        });
                });

                ui.add_space(6.0);
                subtle_divider(ui);
                ui.add_space(6.0);

                subsection_header(ui, "Font Size & Colors");
                let mut style_dirty = false;

                form_row(ui, 150.0, "Font Scale:", |ui| {
                    let cur_scale = format_subtitle_scale_option(self.overlay_scale);
                    egui::ComboBox::from_id_salt("sub_overlay_scale_combo")
                        .selected_text(cur_scale)
                        .width(150.0)
                        .show_ui(ui, |ui| {
                            for opt in SUBTITLE_SCALE_OPTIONS {
                                if ui.selectable_label(cur_scale == *opt, *opt).clicked() {
                                    let pct = parse_subtitle_scale_option(opt);
                                    self.overlay_scale = pct;
                                    self.style.sub_font_scale = f64::from(pct);
                                    style_dirty = true;
                                }
                            }
                        });
                    let slider = ui.add(
                        egui::Slider::new(&mut self.style.sub_font_scale, 50.0..=300.0)
                            .step_by(5.0)
                            .suffix("%"),
                    );
                    if slider.changed() || slider.drag_stopped() {
                        self.overlay_scale = self.style.sub_font_scale.round() as i32;
                        style_dirty = true;
                    }
                });

                if color_picker_row(
                    ui,
                    "Translated Text Color:",
                    &mut self.style.sub_text_color,
                    COLOR_PRESETS,
                ) {
                    style_dirty = true;
                }
                if color_picker_row(
                    ui,
                    "Spoken Original Color:",
                    &mut self.style.sub_orig_text_color,
                    COLOR_PRESETS,
                ) {
                    style_dirty = true;
                }
                if color_picker_row(
                    ui,
                    "Card Background Color:",
                    &mut self.style.sub_bg_color,
                    COLOR_PRESETS,
                ) {
                    style_dirty = true;
                }
                if color_picker_row(
                    ui,
                    "Border Accent Color:  ",
                    &mut self.style.sub_border_color,
                    COLOR_PRESETS,
                ) {
                    style_dirty = true;
                }

                ui.horizontal(|ui| {
                    if ui
                        .checkbox(&mut self.style.sub_show_lang_badges, "Show language badges")
                        .changed()
                    {
                        style_dirty = true;
                    }
                    if ui
                        .checkbox(
                            &mut self.style.sub_highlight_original,
                            "Highlight spoken original line",
                        )
                        .changed()
                    {
                        style_dirty = true;
                    }
                });

                if style_dirty {
                    self.persist_style(ctx);
                }
            },
        );
    }

    fn render_live_preview_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let session = Arc::clone(&self.session);

        section_card(
            ui,
            "Live Subtitle Test & Preview",
            "Preview stacked multi-language subtitles exactly as pushed to OBS Studio",
            |ui| {
                form_row(ui, 100.0, "Test Phrase:", |ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.test_phrase)
                            .hint_text("Enter a phrase to test multi-language subtitles...")
                            .desired_width(380.0),
                    );
                    let can_test = !self.test_in_flight;
                    if ui
                        .add_enabled(
                            can_test,
                            egui::Button::new(
                                RichText::new(if self.test_in_flight {
                                    "Testing…"
                                } else {
                                    "Test"
                                })
                                .strong(),
                            ),
                        )
                        .clicked()
                    {
                        let phrase = if self.test_phrase.trim().is_empty() {
                            "Hello everyone, welcome back to the stream!".to_string()
                        } else {
                            self.test_phrase.trim().to_string()
                        };
                        let cfg = session.config();
                        let det_lang = cfg
                            .voice_subtitles
                            .spoken_languages
                            .first()
                            .cloned()
                            .unwrap_or_else(|| "en".to_string());
                        self.test_in_flight = true;
                        self.last_error.clear();
                        let s = Arc::clone(&session);
                        let bus = ctx.bus.clone();
                        ctx.spawn(async move {
                            match s.process_voice_subtitle_text(&phrase, &det_lang).await {
                                Ok(ev) if !ev.lines.is_empty() => {
                                    bus.send(UiEvent::VoiceSubtitle(ev));
                                }
                                Ok(_) => {
                                    bus.send(UiEvent::SttStatus {
                                        speaking: false,
                                        transcribing: false,
                                        err: "No subtitle lines produced.".to_string(),
                                    });
                                }
                                Err(err) => {
                                    bus.send(UiEvent::SttStatus {
                                        speaking: false,
                                        transcribing: false,
                                        err: format!("Subtitle test failed: {err}"),
                                    });
                                }
                            }
                        });
                    }
                    if ui.button("Clear Active Subtitle").clicked() {
                        session.clear_voice_subtitles();
                        self.latest_subtitle = None;
                        self.preview_cleared = true;
                        self.last_error.clear();
                        ctx.set_status("Cleared active OBS voice subtitle.");
                    }
                });

                ui.add_space(6.0);

                let bg_color =
                    parse_hex_color(&self.style.sub_bg_color).unwrap_or(COLOR_INPUT_WELL);
                let border_color =
                    parse_hex_color(&self.style.sub_border_color).unwrap_or(COLOR_CARD_BORDER);
                let trans_color =
                    parse_hex_color(&self.style.sub_text_color).unwrap_or(COLOR_SLATE_MUTED);
                let orig_color =
                    parse_hex_color(&self.style.sub_orig_text_color).unwrap_or(COLOR_CHROME_WHITE);

                let scale_factor = (self.style.sub_font_scale as f32 / 100.0).clamp(0.65, 2.0);
                let text_px = (14.0 * scale_factor).clamp(11.0, 28.0);
                let align = if self.overlay_align == "left" {
                    Align::Min
                } else {
                    Align::Center
                };

                Frame::NONE
                    .fill(bg_color)
                    .stroke(Stroke::new(1.25, border_color))
                    .corner_radius(CornerRadius::same(8))
                    .inner_margin(Margin::symmetric(16, 12))
                    .show(ui, |ui| {
                        ui.set_min_width(ui.available_width());
                        ui.with_layout(Layout::top_down(align), |ui| {
                            if !self.last_error.is_empty() {
                                ui.label(
                                    RichText::new(&self.last_error)
                                        .size(12.5)
                                        .color(egui::Color32::from_rgb(0xFC, 0xA5, 0xA5)),
                                );
                            } else if self.preview_cleared {
                                ui.label(
                                    RichText::new("Cleared active subtitle card.")
                                        .size(13.0)
                                        .color(COLOR_PLACEHOLDER_GRAY),
                                );
                            } else if let Some(ref ev) = self.latest_subtitle {
                                for ln in &ev.lines {
                                    ui.horizontal(|ui| {
                                        if self.style.sub_show_lang_badges {
                                            let tone = if ln.is_original
                                                && self.style.sub_highlight_original
                                            {
                                                BadgeTone::Sky
                                            } else {
                                                BadgeTone::Slate
                                            };
                                            badge_pill_small(ui, &ln.label, tone);
                                        }
                                        let color = if ln.is_original
                                            && self.style.sub_highlight_original
                                        {
                                            orig_color
                                        } else {
                                            trans_color
                                        };
                                        if ev.is_partial && !ln.confirmed_text.trim().is_empty() {
                                            let mut rt = RichText::new(&ln.confirmed_text)
                                                .size(text_px)
                                                .color(color);
                                            if ln.is_original && self.style.sub_highlight_original {
                                                rt = rt.strong();
                                            }
                                            ui.label(rt);
                                            if !ln.provisional_text.trim().is_empty() {
                                                ui.label(
                                                    RichText::new(format!(
                                                        "{}…",
                                                        ln.provisional_text.trim()
                                                    ))
                                                    .size(text_px)
                                                    .italics()
                                                    .color(COLOR_SKY_SOFT),
                                                );
                                            }
                                        } else {
                                            let mut rt =
                                                RichText::new(&ln.text).size(text_px).color(color);
                                            if ln.is_original && self.style.sub_highlight_original {
                                                rt = rt.strong();
                                            }
                                            if ev.is_partial {
                                                rt = rt.italics();
                                            }
                                            ui.label(rt);
                                        }
                                    });
                                }
                            } else {
                                empty_state(
                                    ui,
                                    "No active subtitle",
                                    "Speak into your microphone or click 'Test' to preview stacked multi-language subtitles.",
                                );
                            }
                        });
                    });

                ui.add_space(4.0);
                ui.label(
                    RichText::new(format!(
                        "Position: {} • Align: {} • Max lines: {} • Fade: {}",
                        if self.overlay_position == "top" {
                            "Top"
                        } else {
                            "Bottom"
                        },
                        if self.overlay_align == "left" {
                            "Left"
                        } else {
                            "Center"
                        },
                        format_subtitle_max_lines_option(self.overlay_max_lines),
                        format_subtitle_fade_option(self.overlay_fade_seconds)
                    ))
                    .size(11.5)
                    .color(COLOR_DISABLED_SLATE),
                );
            },
        );
    }
}
