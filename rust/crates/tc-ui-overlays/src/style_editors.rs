//! Per-widget overlay style editors: Global Theme, TTS Now Speaking card, Live Chat overlay
//! (including TikTok Likes display mode `off` / `ticker` / `feed`), Voice Subtitles, Plugin
//! widget styles, and monospaced Custom CSS editor.

use std::collections::BTreeMap;

use egui::{RichText, Ui};
use serde_json::Value;
use tc_app::Session;
use tc_config::{
    default_live_log_presets, normalize_chat_overlay_fade_seconds,
    normalize_chat_overlay_scroll_direction, normalize_chat_overlay_summary_position,
    normalize_chat_overlay_tiktok_likes_mode, LiveLogPreset, PluginOverlayStyle,
    DEFAULT_VOICE_SUBTITLE_MAX_LINES, SCROLL_DIRECTION_DOWN, SCROLL_DIRECTION_UP,
    SUMMARY_POSITION_BOTTOM, SUMMARY_POSITION_TOP, TIKTOK_LIKES_MODE_FEED, TIKTOK_LIKES_MODE_OFF,
    TIKTOK_LIKES_MODE_TICKER,
};
use tc_ui_kit::{
    color_picker_row, form_row, section_card, section_card_with_header_right, subgroup_box,
    subsection_header, UiContext, COLOR_DISABLED_SLATE, COLOR_SLATE_MUTED,
};
use tc_ws::{
    default_overlay_color_override, parse_chat_tts_overlay_style, parse_subtitles_overlay_style,
    ChatTTSOverlayStyle, OverlayColorOverride, PlatformEventColors, PluginOverlayWidget,
    SubtitlesOverlayStyle,
};

const BG_PRESETS: &[&str] = &["#0f172a", "#1e293b", "#111827", "#000000"];
const ACCENT_PRESETS: &[&str] = &["#38bdf8", "#34d399", "#f59e0b", "#ef4444", "#a78bfa"];
const TEXT_PRESETS: &[&str] = &["#f8fafc", "#e2e8f0", "#bae6fd", "#fef08a"];

/// Platform badge display options.
pub const BADGE_MODE_OPTIONS: &[(&str, &str)] = &[
    ("tag", "Text Tag (TWITCH, YOUTUBE...)"),
    ("icon", "Platform Icon"),
    ("both", "Icon + Text Tag"),
    ("off", "Hidden"),
];

/// TTS card anchor position options.
pub const TTS_POSITION_OPTIONS: &[(&str, &str)] = &[("bottom", "Bottom (Default)"), ("top", "Top")];

/// Chat overlay scroll direction options.
pub const CHAT_SCROLL_OPTIONS: &[(&str, &str)] = &[
    (SCROLL_DIRECTION_UP, "Scroll Up (Newest at Bottom)"),
    (SCROLL_DIRECTION_DOWN, "Scroll Down (Newest at Top)"),
];

/// Chat overlay summary bar position options.
pub const CHAT_SUMMARY_POS_OPTIONS: &[(&str, &str)] = &[
    (SUMMARY_POSITION_BOTTOM, "Bottom (Default)"),
    (SUMMARY_POSITION_TOP, "Top"),
];

/// Chat overlay auto-fade seconds options.
pub const CHAT_FADE_OPTIONS: &[(i32, &str)] = &[
    (0, "Never Fade (Default)"),
    (15, "15 seconds"),
    (30, "30 seconds"),
    (60, "1 minute"),
    (120, "2 minutes"),
    (300, "5 minutes"),
];

/// TikTok likes display mode options matching Go `internal/ui/settings.go`.
pub const TIKTOK_LIKES_MODE_OPTIONS: &[(&str, &str)] = &[
    (TIKTOK_LIKES_MODE_OFF, "Off"),
    (TIKTOK_LIKES_MODE_TICKER, "Compact Bottom Popup (ticker)"),
    (TIKTOK_LIKES_MODE_FEED, "Chat Feed Rows (feed)"),
];

/// Subtitles text alignment options.
pub const SUBTITLES_ALIGN_OPTIONS: &[(&str, &str)] = &[
    ("left", "Left"),
    ("center", "Center"),
    ("right", "Right"),
    ("justify", "Justify"),
];

/// Subtitles box overflow options.
pub const SUBTITLES_OVERFLOW_OPTIONS: &[(&str, &str)] = &[
    ("overflow", "Allow Overflow (Expand)"),
    ("strict", "Strict Box (Contain & Scroll)"),
];

/// Subtitles overflow direction options.
pub const SUBTITLES_OVERFLOW_DIR_OPTIONS: &[(&str, &str)] =
    &[("up", "Up (Anchor Bottom)"), ("down", "Down (Anchor Top)")];

/// Subtitles provisional caption mode options.
pub const SUBTITLES_PARTIAL_MODE_OPTIONS: &[(&str, &str)] = &[
    ("italic", "Italic (Default)"),
    ("blocks", "Blocks (Animated)"),
    ("garbled", "Garbled"),
    ("confirmed", "Confirmed Only"),
    ("off", "Off"),
];

/// Subtitles max lines options (`-1` = Unlimited).
pub const SUBTITLES_MAX_LINES_OPTIONS: &[(i32, &str)] = &[
    (2, "2 lines (Default)"),
    (3, "3 lines"),
    (4, "4 lines"),
    (6, "6 lines"),
    (-1, "Unlimited"),
];

/// Formats a `chat_overlay_tiktok_likes_mode` value to its human-readable option label.
pub fn format_tiktok_likes_mode_option(mode: &str) -> &'static str {
    match normalize_chat_overlay_tiktok_likes_mode(mode) {
        TIKTOK_LIKES_MODE_TICKER => "Compact Bottom Popup (ticker)",
        TIKTOK_LIKES_MODE_FEED => "Chat Feed Rows (feed)",
        _ => "Off",
    }
}

/// Parses a TikTok likes display option label (or raw mode value) back into a canonical mode ID.
pub fn parse_tiktok_likes_mode_option(opt: &str) -> &'static str {
    let lower = opt.trim().to_ascii_lowercase();
    if lower.contains("ticker") || lower.contains("popup") || lower.contains("compact") {
        TIKTOK_LIKES_MODE_TICKER
    } else if lower.contains("feed") || lower.contains("row") {
        TIKTOK_LIKES_MODE_FEED
    } else {
        TIKTOK_LIKES_MODE_OFF
    }
}

/// Active target inside the monospaced Custom CSS editor.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum CustomCssTarget {
    #[default]
    ChatAndTts,
    Subtitles,
}

/// Local editable state for Chat overlay behavior options.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ChatOverlayStyleState {
    pub preset_id: String,
    pub scroll_direction: String,
    pub show_summary: bool,
    pub summary_position: String,
    pub fade_seconds: i32,
    pub group_messages: bool,
    pub show_tiktok_likes_counter: bool,
    pub tiktok_likes_mode: String,
    pub available_presets: Vec<LiveLogPreset>,
}

impl Default for ChatOverlayStyleState {
    fn default() -> Self {
        Self {
            preset_id: "default-latest-session".to_string(),
            scroll_direction: SCROLL_DIRECTION_UP.to_string(),
            show_summary: false,
            summary_position: SUMMARY_POSITION_BOTTOM.to_string(),
            fade_seconds: 0,
            group_messages: false,
            show_tiktok_likes_counter: false,
            tiktok_likes_mode: TIKTOK_LIKES_MODE_OFF.to_string(),
            available_presets: default_live_log_presets(),
        }
    }
}

/// Local editable state for TTS Now Speaking card options.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TtsOverlayStyleState {
    pub position: String,
}

impl Default for TtsOverlayStyleState {
    fn default() -> Self {
        Self {
            position: "bottom".to_string(),
        }
    }
}

/// Local editable state for Voice Subtitles overlay options.
#[derive(Debug, Clone, PartialEq)]
pub struct SubtitlesOverlayStyleState {
    pub style: SubtitlesOverlayStyle,
    pub max_lines: i32,
    pub custom_css: String,
}

impl Default for SubtitlesOverlayStyleState {
    fn default() -> Self {
        Self {
            style: SubtitlesOverlayStyle::default(),
            max_lines: DEFAULT_VOICE_SUBTITLE_MAX_LINES,
            custom_css: String::new(),
        }
    }
}

/// Local editable state for a plugin-provided overlay widget.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct PluginOverlayStyleState {
    pub selected_key: String,
    pub widgets: Vec<PluginOverlayWidget>,
    pub active_style: PluginOverlayStyle,
}

/// Manages Global Theme, TTS Now Speaking, Live Chat, Subtitles, Plugin styles, and Custom CSS.
pub struct OverlayStyleEditors {
    pub shared_style: ChatTTSOverlayStyle,
    pub chat_css_draft: String,
    pub tts_state: TtsOverlayStyleState,
    pub chat_state: ChatOverlayStyleState,
    pub subtitles_state: SubtitlesOverlayStyleState,
    pub plugin_state: PluginOverlayStyleState,
    pub css_target: CustomCssTarget,
}

impl Default for OverlayStyleEditors {
    fn default() -> Self {
        Self::new()
    }
}

impl OverlayStyleEditors {
    pub fn new() -> Self {
        Self {
            shared_style: ChatTTSOverlayStyle::default(),
            chat_css_draft: String::new(),
            tts_state: TtsOverlayStyleState::default(),
            chat_state: ChatOverlayStyleState::default(),
            subtitles_state: SubtitlesOverlayStyleState::default(),
            plugin_state: PluginOverlayStyleState::default(),
            css_target: CustomCssTarget::ChatAndTts,
        }
    }

    /// Synchronizes all style editor states from [`Session`].
    pub fn sync_from_session(&mut self, session: &Session) {
        let cfg = session.config_snapshot();

        self.shared_style = parse_chat_tts_overlay_style(&cfg.websocket.overlay_style_json);
        self.chat_css_draft = cfg.websocket.overlay_custom_css.clone();

        self.tts_state.position = if cfg
            .websocket
            .tts_overlay_position
            .trim()
            .eq_ignore_ascii_case("top")
        {
            "top".to_string()
        } else {
            "bottom".to_string()
        };

        let presets = if cfg.logging.live_logs.is_empty() {
            default_live_log_presets()
        } else {
            cfg.logging.live_logs.clone()
        };
        let active_preset = if cfg.websocket.chat_overlay_preset_id.trim().is_empty() {
            presets
                .first()
                .map(|p| p.id.clone())
                .unwrap_or_else(|| "default-latest-session".to_string())
        } else {
            cfg.websocket.chat_overlay_preset_id.trim().to_string()
        };

        self.chat_state = ChatOverlayStyleState {
            preset_id: active_preset,
            scroll_direction: normalize_chat_overlay_scroll_direction(
                &cfg.websocket.chat_overlay_scroll_direction,
            )
            .to_string(),
            show_summary: cfg.websocket.chat_overlay_show_summary,
            summary_position: normalize_chat_overlay_summary_position(
                &cfg.websocket.chat_overlay_summary_position,
            )
            .to_string(),
            fade_seconds: normalize_chat_overlay_fade_seconds(
                cfg.websocket.chat_overlay_fade_seconds,
            ),
            group_messages: cfg.websocket.chat_overlay_group_messages,
            show_tiktok_likes_counter: cfg.websocket.chat_overlay_show_tiktok_likes_counter,
            tiktok_likes_mode: cfg
                .websocket
                .effective_chat_overlay_tiktok_likes_mode()
                .to_string(),
            available_presets: presets,
        };

        let mut sub_style = parse_subtitles_overlay_style(&cfg.voice_subtitles.overlay_style_json);
        let eff_partial = cfg.voice_subtitles.effective_partial_mode();
        if !eff_partial.is_empty() {
            sub_style.sub_partial_mode = eff_partial.to_string();
        }
        let max_lines = if cfg.voice_subtitles.overlay_max_lines == 0 {
            DEFAULT_VOICE_SUBTITLE_MAX_LINES
        } else {
            cfg.voice_subtitles.overlay_max_lines
        };
        self.subtitles_state = SubtitlesOverlayStyleState {
            style: sub_style,
            max_lines,
            custom_css: cfg.voice_subtitles.overlay_custom_css.clone(),
        };

        let widgets = session.list_plugin_overlay_widgets();
        if !widgets
            .iter()
            .any(|w| w.key == self.plugin_state.selected_key)
        {
            self.plugin_state.selected_key =
                widgets.first().map(|w| w.key.clone()).unwrap_or_default();
        }
        let active_style = widgets
            .iter()
            .find(|w| w.key == self.plugin_state.selected_key)
            .map(|w| session.get_plugin_overlay_style(&w.plugin_uuid, &w.widget_id))
            .unwrap_or_default();
        self.plugin_state.widgets = widgets;
        self.plugin_state.active_style = active_style;
    }

    /// Saves the shared Chat/TTS theme style and regenerated CSS via [`Session`].
    pub fn persist_shared_style(&mut self, session: &Session) -> Result<(), String> {
        let css = self.shared_style.generate_css();
        let json = self.shared_style.marshal_json_string();
        self.chat_css_draft = css.clone();
        session.save_overlay_style(&css, &json)?;
        broadcast_reload(session);
        Ok(())
    }

    /// Resets the shared Chat/TTS theme style to Obsidian Slate defaults.
    pub fn reset_shared_style(&mut self, session: &Session) -> Result<(), String> {
        self.shared_style = ChatTTSOverlayStyle::default();
        self.chat_css_draft.clear();
        session.save_overlay_style("", "")?;
        broadcast_reload(session);
        Ok(())
    }

    /// Persists the TTS Now Speaking card anchor position (`"bottom"` / `"top"`).
    pub fn set_tts_position(&mut self, session: &Session, pos: &str) -> Result<(), String> {
        let norm = if pos.trim().eq_ignore_ascii_case("top") {
            "top"
        } else {
            "bottom"
        };
        self.tts_state.position = norm.to_string();
        session.update_config(|c| {
            c.websocket.tts_overlay_position = norm.to_string();
        })?;
        broadcast_reload(session);
        Ok(())
    }

    /// Persists the Chat overlay TikTok likes display mode (`off` / `ticker` / `feed`),
    /// keeping the legacy `chat_overlay_show_tiktok_likes_feed` flag synchronized.
    pub fn set_tiktok_likes_mode(&mut self, session: &Session, mode: &str) -> Result<(), String> {
        let norm = normalize_chat_overlay_tiktok_likes_mode(mode);
        self.chat_state.tiktok_likes_mode = norm.to_string();
        session.update_config(|c| {
            c.websocket.chat_overlay_tiktok_likes_mode = norm.to_string();
            c.websocket.chat_overlay_show_tiktok_likes_feed = norm != TIKTOK_LIKES_MODE_OFF;
        })?;
        broadcast_reload(session);
        Ok(())
    }

    /// Persists all Chat overlay behavior options.
    pub fn persist_chat_behavior(&self, session: &Session) -> Result<(), String> {
        let preset_id = self.chat_state.preset_id.clone();
        let scroll_dir =
            normalize_chat_overlay_scroll_direction(&self.chat_state.scroll_direction).to_string();
        let show_summary = self.chat_state.show_summary;
        let summary_pos =
            normalize_chat_overlay_summary_position(&self.chat_state.summary_position).to_string();
        let fade_sec = normalize_chat_overlay_fade_seconds(self.chat_state.fade_seconds);
        let group_msgs = self.chat_state.group_messages;
        let likes_counter = self.chat_state.show_tiktok_likes_counter;
        let likes_mode =
            normalize_chat_overlay_tiktok_likes_mode(&self.chat_state.tiktok_likes_mode)
                .to_string();

        session.update_config(|c| {
            c.websocket.chat_overlay_preset_id = preset_id;
            c.websocket.chat_overlay_scroll_direction = scroll_dir;
            c.websocket.chat_overlay_show_summary = show_summary;
            c.websocket.chat_overlay_summary_position = summary_pos;
            c.websocket.chat_overlay_fade_seconds = fade_sec;
            c.websocket.chat_overlay_group_messages = group_msgs;
            c.websocket.chat_overlay_show_tiktok_likes_counter = likes_counter;
            c.websocket.chat_overlay_tiktok_likes_mode = likes_mode.clone();
            c.websocket.chat_overlay_show_tiktok_likes_feed = likes_mode != TIKTOK_LIKES_MODE_OFF;
        })?;
        broadcast_reload(session);
        Ok(())
    }

    /// Persists Voice Subtitles overlay style, generated CSS, and max lines.
    pub fn persist_subtitles_style(&mut self, session: &Session) -> Result<(), String> {
        let css = self.subtitles_state.style.generate_css();
        let json = self.subtitles_state.style.marshal_json_string();
        let max_lines = self.subtitles_state.max_lines;
        self.subtitles_state.custom_css = css.clone();
        session.save_subtitles_overlay_style(&css, &json)?;
        session.update_config(|c| {
            c.voice_subtitles.overlay_max_lines = max_lines;
        })?;
        broadcast_reload(session);
        Ok(())
    }

    /// Resets Voice Subtitles overlay style and max lines to defaults.
    pub fn reset_subtitles_style(&mut self, session: &Session) -> Result<(), String> {
        self.subtitles_state = SubtitlesOverlayStyleState::default();
        session.save_subtitles_overlay_style("", "")?;
        session.update_config(|c| {
            c.voice_subtitles.overlay_max_lines = DEFAULT_VOICE_SUBTITLE_MAX_LINES;
        })?;
        broadcast_reload(session);
        Ok(())
    }

    /// Applies the monospaced Custom CSS draft for the active target without overwriting style JSON.
    pub fn apply_custom_css(&self, session: &Session) -> Result<(), String> {
        match self.css_target {
            CustomCssTarget::ChatAndTts => {
                let json = self.shared_style.marshal_json_string();
                session.save_overlay_style(&self.chat_css_draft, &json)?;
            }
            CustomCssTarget::Subtitles => {
                let json = self.subtitles_state.style.marshal_json_string();
                session.save_subtitles_overlay_style(&self.subtitles_state.custom_css, &json)?;
            }
        }
        broadcast_reload(session);
        Ok(())
    }

    /// Clears the Custom CSS override for the active target.
    pub fn reset_custom_css(&mut self, session: &Session) -> Result<(), String> {
        match self.css_target {
            CustomCssTarget::ChatAndTts => {
                self.chat_css_draft.clear();
                let json = self.shared_style.marshal_json_string();
                session.save_overlay_style("", &json)?;
            }
            CustomCssTarget::Subtitles => {
                self.subtitles_state.custom_css.clear();
                let json = self.subtitles_state.style.marshal_json_string();
                session.save_subtitles_overlay_style("", &json)?;
            }
        }
        broadcast_reload(session);
        Ok(())
    }

    /// Saves the currently selected plugin widget style.
    pub fn persist_plugin_style(&self, session: &Session) -> Result<(), String> {
        let Some(widget) = self
            .plugin_state
            .widgets
            .iter()
            .find(|w| w.key == self.plugin_state.selected_key)
        else {
            return Err("No plugin overlay widget selected.".to_string());
        };
        session.save_plugin_overlay_style(
            &widget.plugin_uuid,
            &widget.widget_id,
            self.plugin_state.active_style.clone(),
        )
    }

    /// Renders the Global Theme card.
    pub fn ui_global_theme(&mut self, ui: &mut Ui, session: &Session, ctx: &mut UiContext) {
        let mut dirty = false;
        let mut reset = false;
        section_card_with_header_right(
            ui,
            "Global Overlay Colors & Theme",
            "Shared defaults inherited by Live Chat, Now Speaking, Voice Subtitles & host-themed plugins",
            |ui| {
                if ui.small_button("Reset Global Theme").clicked() {
                    reset = true;
                }
            },
            |ui| {
                subgroup_box(ui, |ui| {
                    dirty |= color_picker_row(
                        ui,
                        "Card Background:",
                        &mut self.shared_style.bg_color,
                        BG_PRESETS,
                    );
                    dirty |= opacity_slider_row(
                        ui,
                        "Background Opacity:",
                        &mut self.shared_style.bg_opacity,
                    );
                    dirty |= color_picker_row(
                        ui,
                        "Paid / Alert Bg:",
                        &mut self.shared_style.paid_bg_color,
                        BG_PRESETS,
                    );
                    dirty |= opacity_slider_row(
                        ui,
                        "Paid Bg Opacity:",
                        &mut self.shared_style.paid_bg_opacity,
                    );
                    dirty |= color_picker_row(
                        ui,
                        "Border Color:",
                        &mut self.shared_style.border_color,
                        ACCENT_PRESETS,
                    );
                    dirty |= color_picker_row(
                        ui,
                        "Accent / Username:",
                        &mut self.shared_style.name_color,
                        ACCENT_PRESETS,
                    );
                    dirty |= color_picker_row(
                        ui,
                        "Primary Text:",
                        &mut self.shared_style.text_color,
                        TEXT_PRESETS,
                    );
                    dirty |= color_picker_row(
                        ui,
                        "Foreign / Trans Text:",
                        &mut self.shared_style.trans_color,
                        TEXT_PRESETS,
                    );
                });

                ui.add_space(6.0);
                subgroup_box(ui, |ui| {
                    dirty |= ui
                        .checkbox(
                            &mut self.shared_style.show_card_borders,
                            "Show Card Borders & Drop Shadow",
                        )
                        .changed();
                    dirty |= slider_row_f64(
                        ui,
                        "Font Size Scale:",
                        &mut self.shared_style.font_scale,
                        70.0..=200.0,
                        "%",
                    );
                    dirty |= slider_row_f64(
                        ui,
                        "Corner Radius:",
                        &mut self.shared_style.card_radius,
                        0.0..=24.0,
                        "px",
                    );
                });
            },
        );

        if reset {
            match self.reset_shared_style(session) {
                Ok(()) => ctx.toast_info("Reset Global Overlay Theme to Obsidian Slate defaults."),
                Err(err) => ctx.toast_error(err),
            }
        } else if dirty {
            if let Err(err) = self.persist_shared_style(session) {
                ctx.toast_error(err);
            }
        }
    }

    /// Renders the TTS Now Speaking card style editor.
    pub fn ui_tts_style(&mut self, ui: &mut Ui, session: &Session, ctx: &mut UiContext) {
        let mut style_dirty = false;
        let mut new_pos: Option<&'static str> = None;

        section_card(
            ui,
            "Now Speaking (TTS) Card Style",
            "Customize position, badge, voice pill, and optional color overrides for /overlay/tts",
            |ui| {
                subgroup_box(ui, |ui| {
                    form_row(ui, 160.0, "Card Position:", |ui| {
                        let current_label = TTS_POSITION_OPTIONS
                            .iter()
                            .find(|(k, _)| *k == self.tts_state.position)
                            .map(|(_, l)| *l)
                            .unwrap_or("Bottom (Default)");
                        egui::ComboBox::from_id_salt("tts_overlay_position")
                            .selected_text(current_label)
                            .show_ui(ui, |ui| {
                                for &(val, label) in TTS_POSITION_OPTIONS {
                                    if ui
                                        .selectable_label(self.tts_state.position == val, label)
                                        .clicked()
                                    {
                                        new_pos = Some(val);
                                    }
                                }
                            });
                    });
                    form_row(ui, 160.0, "Platform Badge:", |ui| {
                        style_dirty |= select_from_pairs(
                            ui,
                            "tts_badge_mode",
                            &mut self.shared_style.platform_badge_mode,
                            BADGE_MODE_OPTIONS,
                        );
                    });
                    style_dirty |= ui
                        .checkbox(
                            &mut self.shared_style.show_voice_pill,
                            "Show Voice Badge on Now-Speaking Card",
                        )
                        .changed();
                });

                ui.add_space(6.0);
                let mut enabled = self
                    .shared_style
                    .tts_override
                    .as_ref()
                    .is_some_and(|o| o.enabled);
                if ui
                    .checkbox(&mut enabled, "Override Global Colors & Style for TTS Card")
                    .changed()
                {
                    let mut ov = self
                        .shared_style
                        .tts_override
                        .take()
                        .unwrap_or_else(|| default_overlay_color_override(&self.shared_style));
                    ov.enabled = enabled;
                    self.shared_style.tts_override = Some(ov);
                    style_dirty = true;
                }

                if enabled {
                    if let Some(ov) = self.shared_style.tts_override.as_mut() {
                        style_dirty |= ui_override_box(ui, ov);
                    }
                }
            },
        );

        if let Some(pos) = new_pos {
            if let Err(err) = self.set_tts_position(session, pos) {
                ctx.toast_error(err);
            } else {
                ctx.set_status(format!("TTS overlay position set to {pos}."));
            }
        }
        if style_dirty {
            if let Err(err) = self.persist_shared_style(session) {
                ctx.toast_error(err);
            }
        }
    }

    /// Renders the Live Chat overlay style & TikTok likes display mode editor.
    pub fn ui_chat_style(&mut self, ui: &mut Ui, session: &Session, ctx: &mut UiContext) {
        let mut behavior_dirty = false;
        let mut style_dirty = false;
        let mut new_likes_mode: Option<&'static str> = None;

        section_card(
            ui,
            "Chat Overlay Style & Behavior",
            "Preset, scroll direction, summary bar, auto-fade, message grouping, and TikTok Likes display mode",
            |ui| {
                subsection_header(ui, "Feed Behavior & TikTok Likes");
                subgroup_box(ui, |ui| {
                    form_row(ui, 175.0, "Live Log Preset:", |ui| {
                        let sel_name = self
                            .chat_state
                            .available_presets
                            .iter()
                            .find(|p| p.id == self.chat_state.preset_id)
                            .map(|p| p.name.as_str())
                            .unwrap_or("Latest Session");
                        egui::ComboBox::from_id_salt("chat_overlay_preset")
                            .selected_text(sel_name)
                            .show_ui(ui, |ui| {
                                for preset in &self.chat_state.available_presets {
                                    if ui
                                        .selectable_label(
                                            self.chat_state.preset_id == preset.id,
                                            &preset.name,
                                        )
                                        .clicked()
                                    {
                                        self.chat_state.preset_id = preset.id.clone();
                                        behavior_dirty = true;
                                    }
                                }
                            });
                    });

                    form_row(ui, 175.0, "Scroll Direction:", |ui| {
                        behavior_dirty |= select_from_pairs(
                            ui,
                            "chat_scroll_dir",
                            &mut self.chat_state.scroll_direction,
                            CHAT_SCROLL_OPTIONS,
                        );
                    });

                    form_row(ui, 175.0, "Summary Bar Position:", |ui| {
                        behavior_dirty |= select_from_pairs(
                            ui,
                            "chat_summary_pos",
                            &mut self.chat_state.summary_position,
                            CHAT_SUMMARY_POS_OPTIONS,
                        );
                    });

                    form_row(ui, 175.0, "Auto-Fade:", |ui| {
                        let cur_label = CHAT_FADE_OPTIONS
                            .iter()
                            .find(|(s, _)| *s == self.chat_state.fade_seconds)
                            .map(|(_, l)| (*l).to_string())
                            .unwrap_or_else(|| format!("{}s", self.chat_state.fade_seconds));
                        egui::ComboBox::from_id_salt("chat_fade_seconds")
                            .selected_text(cur_label)
                            .show_ui(ui, |ui| {
                                for &(secs, label) in CHAT_FADE_OPTIONS {
                                    if ui
                                        .selectable_label(
                                            self.chat_state.fade_seconds == secs,
                                            label,
                                        )
                                        .clicked()
                                    {
                                        self.chat_state.fade_seconds = secs;
                                        behavior_dirty = true;
                                    }
                                }
                            });
                    });

                    form_row(ui, 175.0, "TikTok Likes Display:", |ui| {
                        let cur_label =
                            format_tiktok_likes_mode_option(&self.chat_state.tiktok_likes_mode);
                        egui::ComboBox::from_id_salt("chat_tiktok_likes_mode")
                            .selected_text(cur_label)
                            .show_ui(ui, |ui| {
                                for &(val, label) in TIKTOK_LIKES_MODE_OPTIONS {
                                    if ui
                                        .selectable_label(
                                            self.chat_state.tiktok_likes_mode == val,
                                            label,
                                        )
                                        .clicked()
                                    {
                                        new_likes_mode = Some(val);
                                    }
                                }
                            });
                    });

                    ui.horizontal_wrapped(|ui| {
                        behavior_dirty |= ui
                            .checkbox(&mut self.chat_state.show_summary, "Show Events Summary Bar")
                            .changed();
                        behavior_dirty |= ui
                            .checkbox(
                                &mut self.chat_state.show_tiktok_likes_counter,
                                "Show TikTok Live Likes Counter",
                            )
                            .changed();
                        behavior_dirty |= ui
                            .checkbox(
                                &mut self.chat_state.group_messages,
                                "Group Consecutive Messages from Same User",
                            )
                            .changed();
                    });
                });

                ui.add_space(8.0);
                subsection_header(ui, "Elements & Colors");
                subgroup_box(ui, |ui| {
                    form_row(ui, 175.0, "Platform Badge:", |ui| {
                        style_dirty |= select_from_pairs(
                            ui,
                            "chat_badge_mode",
                            &mut self.shared_style.platform_badge_mode,
                            BADGE_MODE_OPTIONS,
                        );
                    });
                    ui.horizontal_wrapped(|ui| {
                        style_dirty |= ui
                            .checkbox(&mut self.shared_style.show_user_avatars, "Show User Avatars")
                            .changed();
                        style_dirty |= ui
                            .checkbox(
                                &mut self.shared_style.use_user_name_colors,
                                "Use Chatter Name Colors",
                            )
                            .changed();
                        style_dirty |= ui
                            .checkbox(
                                &mut self.shared_style.platform_name_colors,
                                "Color Names by Platform",
                            )
                            .changed();
                        style_dirty |= ui
                            .checkbox(
                                &mut self.shared_style.platform_row_colors,
                                "Color Rows by Platform",
                            )
                            .changed();
                        style_dirty |= ui
                            .checkbox(
                                &mut self.shared_style.event_type_colors,
                                "Colorize by Event Type",
                            )
                            .changed();
                        style_dirty |= ui
                            .checkbox(&mut self.shared_style.show_status_icon, "Show Status Icon")
                            .changed();
                        style_dirty |= ui
                            .checkbox(
                                &mut self.shared_style.show_original_trans,
                                "Show Original Foreign Text",
                            )
                            .changed();
                    });
                });

                if self.shared_style.platform_row_colors {
                    ui.add_space(4.0);
                    subgroup_box(ui, |ui| {
                        ui.label(
                            RichText::new("Platform Row Backgrounds")
                                .size(12.0)
                                .strong()
                                .color(COLOR_SLATE_MUTED),
                        );
                        style_dirty |= color_picker_row(
                            ui,
                            "Twitch:",
                            &mut self.shared_style.platform_bg_twitch,
                            &["#1c1433", "#2a1155"],
                        );
                        style_dirty |= color_picker_row(
                            ui,
                            "YouTube:",
                            &mut self.shared_style.platform_bg_youtube,
                            &["#2a1219", "#3b1118"],
                        );
                        style_dirty |= color_picker_row(
                            ui,
                            "Kick:",
                            &mut self.shared_style.platform_bg_kick,
                            &["#102418", "#0c2b14"],
                        );
                        style_dirty |= color_picker_row(
                            ui,
                            "TikTok:",
                            &mut self.shared_style.platform_bg_tiktok,
                            &["#11222d", "#0e2938"],
                        );
                    });
                }

                if self.shared_style.event_type_colors {
                    ui.add_space(4.0);
                    subgroup_box(ui, |ui| {
                        style_dirty |= ui
                            .checkbox(
                                &mut self.shared_style.event_colors_by_platform,
                                "Per-Platform Event Colors",
                            )
                            .changed();
                        if !self.shared_style.event_colors_by_platform {
                            style_dirty |= color_picker_row(
                                ui,
                                "Positive:",
                                &mut self.shared_style.event_color_positive,
                                ACCENT_PRESETS,
                            );
                            style_dirty |= color_picker_row(
                                ui,
                                "Actionable:",
                                &mut self.shared_style.event_color_actionable,
                                ACCENT_PRESETS,
                            );
                            style_dirty |= color_picker_row(
                                ui,
                                "Moderation:",
                                &mut self.shared_style.event_color_mod,
                                ACCENT_PRESETS,
                            );
                        } else {
                            for (plat_key, plat_lbl) in [
                                ("twitch", "Twitch"),
                                ("youtube", "YouTube"),
                                ("kick", "Kick"),
                                ("tiktok", "TikTok"),
                            ] {
                                ui.label(
                                    RichText::new(plat_lbl)
                                        .size(11.5)
                                        .strong()
                                        .color(COLOR_DISABLED_SLATE),
                                );
                                let entry = self
                                    .shared_style
                                    .platform_event_colors
                                    .entry(plat_key.to_string())
                                    .or_insert_with(|| PlatformEventColors {
                                        positive: self.shared_style.event_color_positive.clone(),
                                        actionable: self
                                            .shared_style
                                            .event_color_actionable
                                            .clone(),
                                        mod_color: self.shared_style.event_color_mod.clone(),
                                    });
                                style_dirty |= color_picker_row(
                                    ui,
                                    "Positive:",
                                    &mut entry.positive,
                                    ACCENT_PRESETS,
                                );
                                style_dirty |= color_picker_row(
                                    ui,
                                    "Actionable:",
                                    &mut entry.actionable,
                                    ACCENT_PRESETS,
                                );
                                style_dirty |= color_picker_row(
                                    ui,
                                    "Moderation:",
                                    &mut entry.mod_color,
                                    ACCENT_PRESETS,
                                );
                            }
                        }
                    });
                }

                ui.add_space(6.0);
                let mut enabled = self
                    .shared_style
                    .chat_override
                    .as_ref()
                    .is_some_and(|o| o.enabled);
                if ui
                    .checkbox(&mut enabled, "Override Global Colors & Style for Chat Overlay")
                    .changed()
                {
                    let mut ov = self
                        .shared_style
                        .chat_override
                        .take()
                        .unwrap_or_else(|| default_overlay_color_override(&self.shared_style));
                    ov.enabled = enabled;
                    self.shared_style.chat_override = Some(ov);
                    style_dirty = true;
                }
                if enabled {
                    if let Some(ov) = self.shared_style.chat_override.as_mut() {
                        style_dirty |= ui_override_box(ui, ov);
                    }
                }
            },
        );

        if let Some(mode) = new_likes_mode {
            match self.set_tiktok_likes_mode(session, mode) {
                Ok(()) => {
                    ctx.set_status(format!(
                        "TikTok Likes display mode set to: {}",
                        format_tiktok_likes_mode_option(mode)
                    ));
                }
                Err(err) => ctx.toast_error(err),
            }
        } else if behavior_dirty {
            if let Err(err) = self.persist_chat_behavior(session) {
                ctx.toast_error(err);
            }
        }

        if style_dirty {
            if let Err(err) = self.persist_shared_style(session) {
                ctx.toast_error(err);
            }
        }
    }

    /// Renders the Voice Subtitles overlay style editor and monospaced Custom CSS editor.
    pub fn ui_subtitles_and_css(&mut self, ui: &mut Ui, session: &Session, ctx: &mut UiContext) {
        let mut sub_dirty = false;
        let mut sub_reset = false;

        section_card_with_header_right(
            ui,
            "Voice Subtitles Style",
            "Colors, outline, alignment, and overflow behavior for /overlay/subtitles",
            |ui| {
                if ui.small_button("Reset Subtitles Style").clicked() {
                    sub_reset = true;
                }
            },
            |ui| {
                subgroup_box(ui, |ui| {
                    ui.horizontal_wrapped(|ui| {
                        sub_dirty |= ui
                            .checkbox(
                                &mut self.subtitles_state.style.sub_show_mic_pill,
                                "Show Listening Mic Pill",
                            )
                            .changed();
                        sub_dirty |= ui
                            .checkbox(
                                &mut self.subtitles_state.style.sub_show_lang_badges,
                                "Show Language Tags",
                            )
                            .changed();
                        sub_dirty |= ui
                            .checkbox(
                                &mut self.subtitles_state.style.sub_highlight_original,
                                "Highlight Spoken Language",
                            )
                            .changed();
                        sub_dirty |= ui
                            .checkbox(
                                &mut self.subtitles_state.style.sub_show_dividers,
                                "Show Row Dividers",
                            )
                            .changed();
                        sub_dirty |= ui
                            .checkbox(
                                &mut self.subtitles_state.style.sub_show_card_bg,
                                "Show Card Background",
                            )
                            .changed();
                    });
                });

                ui.add_space(6.0);
                subgroup_box(ui, |ui| {
                    form_row(ui, 165.0, "Provisional Captions:", |ui| {
                        sub_dirty |= select_from_pairs(
                            ui,
                            "sub_partial_mode",
                            &mut self.subtitles_state.style.sub_partial_mode,
                            SUBTITLES_PARTIAL_MODE_OPTIONS,
                        );
                    });
                    form_row(ui, 165.0, "Text Alignment:", |ui| {
                        sub_dirty |= select_from_pairs(
                            ui,
                            "sub_text_align",
                            &mut self.subtitles_state.style.sub_text_align,
                            SUBTITLES_ALIGN_OPTIONS,
                        );
                    });
                    form_row(ui, 165.0, "Box Overflow:", |ui| {
                        sub_dirty |= select_from_pairs(
                            ui,
                            "sub_overflow_mode",
                            &mut self.subtitles_state.style.sub_overflow_mode,
                            SUBTITLES_OVERFLOW_OPTIONS,
                        );
                    });
                    form_row(ui, 165.0, "Overflow Direction:", |ui| {
                        sub_dirty |= select_from_pairs(
                            ui,
                            "sub_overflow_dir",
                            &mut self.subtitles_state.style.sub_overflow_dir,
                            SUBTITLES_OVERFLOW_DIR_OPTIONS,
                        );
                    });
                    form_row(ui, 165.0, "Max Lines:", |ui| {
                        let cur_label = SUBTITLES_MAX_LINES_OPTIONS
                            .iter()
                            .find(|(v, _)| *v == self.subtitles_state.max_lines)
                            .map(|(_, l)| *l)
                            .unwrap_or("2 lines (Default)");
                        egui::ComboBox::from_id_salt("sub_max_lines")
                            .selected_text(cur_label)
                            .show_ui(ui, |ui| {
                                for &(lines, label) in SUBTITLES_MAX_LINES_OPTIONS {
                                    if ui
                                        .selectable_label(
                                            self.subtitles_state.max_lines == lines,
                                            label,
                                        )
                                        .clicked()
                                    {
                                        self.subtitles_state.max_lines = lines;
                                        sub_dirty = true;
                                    }
                                }
                            });
                    });
                    sub_dirty |= ui
                        .checkbox(
                            &mut self.subtitles_state.style.sub_edge_fade,
                            "Soft Scroll Edge Fade",
                        )
                        .changed();
                });

                ui.add_space(6.0);
                subgroup_box(ui, |ui| {
                    sub_dirty |= ui
                        .checkbox(
                            &mut self.subtitles_state.style.sub_text_outline,
                            "Enable Text Outline",
                        )
                        .changed();
                    sub_dirty |= color_picker_row(
                        ui,
                        "Outline Color:",
                        &mut self.subtitles_state.style.sub_outline_color,
                        &["#000000", "#0f172a", "#ffffff"],
                    );
                    sub_dirty |= slider_row_f64(
                        ui,
                        "Outline Thickness:",
                        &mut self.subtitles_state.style.sub_outline_width,
                        1.0..=5.0,
                        "px",
                    );
                });

                ui.add_space(6.0);
                let mut override_global = !self.subtitles_state.style.use_global_theme;
                if ui
                    .checkbox(
                        &mut override_global,
                        "Override Global Colors & Style for Subtitles",
                    )
                    .changed()
                {
                    self.subtitles_state.style.use_global_theme = !override_global;
                    sub_dirty = true;
                }
                if override_global {
                    subgroup_box(ui, |ui| {
                        sub_dirty |= color_picker_row(
                            ui,
                            "Card Background:",
                            &mut self.subtitles_state.style.sub_bg_color,
                            BG_PRESETS,
                        );
                        sub_dirty |= opacity_slider_row(
                            ui,
                            "Background Opacity:",
                            &mut self.subtitles_state.style.sub_bg_opacity,
                        );
                        sub_dirty |= color_picker_row(
                            ui,
                            "Border & Accent:",
                            &mut self.subtitles_state.style.sub_border_color,
                            ACCENT_PRESETS,
                        );
                        sub_dirty |= color_picker_row(
                            ui,
                            "Language Tag Color:",
                            &mut self.subtitles_state.style.sub_badge_color,
                            ACCENT_PRESETS,
                        );
                        sub_dirty |= color_picker_row(
                            ui,
                            "Translated Text:",
                            &mut self.subtitles_state.style.sub_text_color,
                            TEXT_PRESETS,
                        );
                        sub_dirty |= color_picker_row(
                            ui,
                            "Original Text:",
                            &mut self.subtitles_state.style.sub_orig_text_color,
                            TEXT_PRESETS,
                        );
                        sub_dirty |= ui
                            .checkbox(
                                &mut self.subtitles_state.style.sub_show_card_borders,
                                "Show Card Border & Drop Shadow",
                            )
                            .changed();
                        sub_dirty |= slider_row_f64(
                            ui,
                            "Subtitle Font Scale:",
                            &mut self.subtitles_state.style.sub_font_scale,
                            60.0..=220.0,
                            "%",
                        );
                        sub_dirty |= slider_row_f64(
                            ui,
                            "Corner Radius:",
                            &mut self.subtitles_state.style.sub_card_radius,
                            0.0..=28.0,
                            "px",
                        );
                    });
                }
            },
        );

        if sub_reset {
            match self.reset_subtitles_style(session) {
                Ok(()) => ctx.toast_info("Reset Voice Subtitles style to defaults."),
                Err(err) => ctx.toast_error(err),
            }
        } else if sub_dirty {
            if let Err(err) = self.persist_subtitles_style(session) {
                ctx.toast_error(err);
            }
        }

        ui.add_space(10.0);

        // Monospaced Custom CSS Editor
        section_card(
            ui,
            "Custom CSS Editor",
            "Inject custom CSS into OBS Browser Sources (advanced override)",
            |ui| {
                ui.horizontal(|ui| {
                    ui.selectable_value(
                        &mut self.css_target,
                        CustomCssTarget::ChatAndTts,
                        "Chat & Now Speaking CSS",
                    );
                    ui.selectable_value(
                        &mut self.css_target,
                        CustomCssTarget::Subtitles,
                        "Voice Subtitles CSS",
                    );
                });
                ui.add_space(6.0);

                let css_buf = match self.css_target {
                    CustomCssTarget::ChatAndTts => &mut self.chat_css_draft,
                    CustomCssTarget::Subtitles => &mut self.subtitles_state.custom_css,
                };
                ui.add(
                    egui::TextEdit::multiline(css_buf)
                        .code_editor()
                        .desired_rows(10)
                        .desired_width(ui.available_width().max(300.0))
                        .hint_text("/* Enter custom OBS overlay CSS here */"),
                );

                ui.add_space(6.0);
                ui.horizontal(|ui| {
                    if ui.button("Apply CSS").clicked() {
                        match self.apply_custom_css(session) {
                            Ok(()) => {
                                ctx.toast_success("Applied custom overlay CSS.");
                                ctx.set_status("Applied custom CSS.");
                            }
                            Err(err) => ctx.toast_error(err),
                        }
                    }
                    if ui.button("Generate from Style").clicked() {
                        match self.css_target {
                            CustomCssTarget::ChatAndTts => {
                                self.chat_css_draft = self.shared_style.generate_css();
                            }
                            CustomCssTarget::Subtitles => {
                                self.subtitles_state.custom_css =
                                    self.subtitles_state.style.generate_css();
                            }
                        }
                    }
                    if ui.button("Reset CSS").clicked() {
                        match self.reset_custom_css(session) {
                            Ok(()) => {
                                ctx.toast_info("Cleared custom overlay CSS.");
                                ctx.set_status("Reset custom CSS.");
                            }
                            Err(err) => ctx.toast_error(err),
                        }
                    }
                });
            },
        );
    }

    /// Renders plugin overlay widget styles when running plugins register widgets.
    pub fn ui_plugin_styles(&mut self, ui: &mut Ui, session: &Session, ctx: &mut UiContext) {
        if self.plugin_state.widgets.is_empty() {
            return;
        }
        let mut dirty = false;
        let mut selected_changed = false;

        section_card(
            ui,
            "Plugin Overlay Styles",
            "Customize style fields declared by active plugins",
            |ui| {
                form_row(ui, 150.0, "Plugin Widget:", |ui| {
                    let cur_label = self
                        .plugin_state
                        .widgets
                        .iter()
                        .find(|w| w.key == self.plugin_state.selected_key)
                        .map(|w| format!("{} — {}", w.plugin_name, w.name))
                        .unwrap_or_else(|| "Select widget...".to_string());
                    egui::ComboBox::from_id_salt("plugin_overlay_widget_sel")
                        .selected_text(cur_label)
                        .show_ui(ui, |ui| {
                            for w in &self.plugin_state.widgets {
                                let label = format!("{} — {}", w.plugin_name, w.name);
                                if ui
                                    .selectable_label(
                                        self.plugin_state.selected_key == w.key,
                                        label,
                                    )
                                    .clicked()
                                {
                                    self.plugin_state.selected_key = w.key.clone();
                                    selected_changed = true;
                                }
                            }
                        });
                });

                if let Some(widget) = self
                    .plugin_state
                    .widgets
                    .iter()
                    .find(|w| w.key == self.plugin_state.selected_key)
                    .cloned()
                {
                    ui.add_space(6.0);
                    subgroup_box(ui, |ui| {
                        if widget.supports_host_theme {
                            dirty |= ui
                                .checkbox(
                                    &mut self.plugin_state.active_style.use_host_theme,
                                    "Inherit TownCrier Global Theme",
                                )
                                .changed();
                        }
                        dirty |= ui
                            .checkbox(
                                &mut self.plugin_state.active_style.hide_card_borders,
                                "Hide Card Borders",
                            )
                            .changed();

                        let values = &mut self.plugin_state.active_style.values;
                        for field in &widget.style_schema {
                            match field.field_type.as_str() {
                                "color" => {
                                    let mut hex = values
                                        .get(&field.key)
                                        .and_then(Value::as_str)
                                        .map(str::to_string)
                                        .unwrap_or_else(|| {
                                            field
                                                .default
                                                .as_ref()
                                                .and_then(Value::as_str)
                                                .unwrap_or("#38bdf8")
                                                .to_string()
                                        });
                                    if color_picker_row(
                                        ui,
                                        &format!("{}:", field.label),
                                        &mut hex,
                                        ACCENT_PRESETS,
                                    ) {
                                        values.insert(field.key.clone(), Value::String(hex));
                                        dirty = true;
                                    }
                                }
                                "bool" => {
                                    let mut b = values
                                        .get(&field.key)
                                        .and_then(Value::as_bool)
                                        .unwrap_or_else(|| {
                                            field
                                                .default
                                                .as_ref()
                                                .and_then(Value::as_bool)
                                                .unwrap_or(false)
                                        });
                                    if ui.checkbox(&mut b, &field.label).changed() {
                                        values.insert(field.key.clone(), Value::Bool(b));
                                        dirty = true;
                                    }
                                }
                                "number" => {
                                    let mut n = values
                                        .get(&field.key)
                                        .and_then(Value::as_f64)
                                        .unwrap_or_else(|| {
                                            field
                                                .default
                                                .as_ref()
                                                .and_then(Value::as_f64)
                                                .unwrap_or(0.0)
                                        });
                                    let lo = field.min.unwrap_or(0.0);
                                    let hi = field.max.unwrap_or(100.0);
                                    if slider_row_f64(
                                        ui,
                                        &format!("{}:", field.label),
                                        &mut n,
                                        lo..=hi,
                                        "",
                                    ) {
                                        values.insert(field.key.clone(), Value::from(n));
                                        dirty = true;
                                    }
                                }
                                "info" => {
                                    ui.label(
                                        RichText::new(&field.label)
                                            .size(11.5)
                                            .color(COLOR_DISABLED_SLATE),
                                    );
                                }
                                _ => {
                                    let mut s = values
                                        .get(&field.key)
                                        .and_then(Value::as_str)
                                        .map(str::to_string)
                                        .unwrap_or_else(|| {
                                            field
                                                .default
                                                .as_ref()
                                                .and_then(Value::as_str)
                                                .unwrap_or("")
                                                .to_string()
                                        });
                                    form_row(ui, 150.0, &format!("{}:", field.label), |ui| {
                                        if ui
                                            .add(
                                                egui::TextEdit::singleline(&mut s)
                                                    .desired_width(220.0),
                                            )
                                            .changed()
                                        {
                                            values.insert(field.key.clone(), Value::String(s));
                                            dirty = true;
                                        }
                                    });
                                }
                            }
                        }

                        if widget.allow_custom_css {
                            ui.add_space(4.0);
                            ui.label(RichText::new("Widget Custom CSS:").color(COLOR_SLATE_MUTED));
                            if ui
                                .add(
                                    egui::TextEdit::multiline(
                                        &mut self.plugin_state.active_style.custom_css,
                                    )
                                    .code_editor()
                                    .desired_rows(4)
                                    .desired_width(ui.available_width().max(240.0)),
                                )
                                .changed()
                            {
                                dirty = true;
                            }
                        }
                    });
                }
            },
        );

        if selected_changed {
            if let Some(w) = self
                .plugin_state
                .widgets
                .iter()
                .find(|w| w.key == self.plugin_state.selected_key)
            {
                self.plugin_state.active_style =
                    session.get_plugin_overlay_style(&w.plugin_uuid, &w.widget_id);
            }
        } else if dirty {
            if let Err(err) = self.persist_plugin_style(session) {
                ctx.toast_error(err);
            }
        }
    }
}

/// Ensures missing style map values are populated from a widget schema defaults.
pub fn seed_plugin_defaults(widget: &PluginOverlayWidget, style: &mut PluginOverlayStyle) {
    let mut next: BTreeMap<String, Value> = style.values.clone();
    for field in &widget.style_schema {
        if !next.contains_key(&field.key) {
            if let Some(ref def) = field.default {
                next.insert(field.key.clone(), def.clone());
            }
        }
    }
    style.values = next;
}

fn ui_override_box(ui: &mut Ui, ov: &mut OverlayColorOverride) -> bool {
    let mut dirty = false;
    subgroup_box(ui, |ui| {
        dirty |= color_picker_row(ui, "Background:", &mut ov.bg_color, BG_PRESETS);
        dirty |= opacity_slider_row(ui, "Bg Opacity:", &mut ov.bg_opacity);
        dirty |= color_picker_row(ui, "Paid Bg:", &mut ov.paid_bg_color, BG_PRESETS);
        dirty |= opacity_slider_row(ui, "Paid Opacity:", &mut ov.paid_bg_opacity);
        dirty |= color_picker_row(ui, "Border Color:", &mut ov.border_color, ACCENT_PRESETS);
        dirty |= color_picker_row(ui, "Accent / Name:", &mut ov.name_color, ACCENT_PRESETS);
        dirty |= color_picker_row(ui, "Text Color:", &mut ov.text_color, TEXT_PRESETS);
        dirty |= color_picker_row(ui, "Foreign Text:", &mut ov.trans_color, TEXT_PRESETS);
        dirty |= ui
            .checkbox(&mut ov.show_card_borders, "Show Card Borders & Drop Shadow")
            .changed();
        dirty |= slider_row_f64(ui, "Font Scale:", &mut ov.font_scale, 70.0..=200.0, "%");
        dirty |= slider_row_f64(ui, "Corner Radius:", &mut ov.card_radius, 0.0..=24.0, "px");
    });
    dirty
}

fn select_from_pairs(
    ui: &mut Ui,
    id_salt: &str,
    current: &mut String,
    options: &[(&str, &str)],
) -> bool {
    let mut changed = false;
    let cur_label = options
        .iter()
        .find(|(k, _)| *k == current.as_str())
        .map(|(_, l)| *l)
        .unwrap_or_else(|| options.first().map(|(_, l)| *l).unwrap_or(""));
    egui::ComboBox::from_id_salt(id_salt)
        .selected_text(cur_label)
        .show_ui(ui, |ui| {
            for &(val, label) in options {
                if ui.selectable_label(current == val, label).clicked() && current != val {
                    *current = val.to_string();
                    changed = true;
                }
            }
        });
    changed
}

fn opacity_slider_row(ui: &mut Ui, label: &str, val: &mut f64) -> bool {
    slider_row_f64(ui, label, val, 0.0..=100.0, "%")
}

fn slider_row_f64(
    ui: &mut Ui,
    label: &str,
    val: &mut f64,
    range: std::ops::RangeInclusive<f64>,
    suffix: &str,
) -> bool {
    let mut changed = false;
    form_row(ui, 165.0, label, |ui| {
        changed = ui
            .add(egui::Slider::new(val, range).suffix(suffix))
            .changed();
    });
    changed
}

fn broadcast_reload(session: &Session) {
    if let Some(srv) = session.ws_server() {
        if srv.is_running() {
            srv.broadcast_overlay_reload();
        }
    }
}
