//! OBS Browser Source style parsing, normalization, CSS generation, and unified layout math.
//!
//! Ported from Go `internal/ws/overlay_style.go`.

use std::collections::BTreeMap;
use std::f64::consts::PI;

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::plugin_overlay::PluginOverlayWidget;

const ORDERED_OVERLAY_PLATFORMS: &[&str] = &["twitch", "youtube", "kick", "tiktok"];
const ORDERED_EVENT_COLOR_CATEGORIES: &[&str] = &["positive", "actionable", "moderation"];

fn is_known_overlay_platform(plat: &str) -> bool {
    ORDERED_OVERLAY_PLATFORMS.contains(&plat)
}

/// Three event-category accent colors for one platform.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct PlatformEventColors {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub positive: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub actionable: String,
    #[serde(rename = "mod", skip_serializing_if = "String::is_empty")]
    pub mod_color: String,
}

/// Wrapper map serializer so `platformEventColors` uses `"mod"` on the wire.
mod platform_event_colors_map_serde {
    use super::PlatformEventColors;
    use serde::{Deserialize, Deserializer, Serialize, Serializer};
    use std::collections::BTreeMap;

    #[derive(Serialize, Deserialize)]
    struct Raw {
        #[serde(default, skip_serializing_if = "String::is_empty")]
        positive: String,
        #[serde(default, skip_serializing_if = "String::is_empty")]
        actionable: String,
        #[serde(default, rename = "mod", skip_serializing_if = "String::is_empty")]
        mod_color: String,
    }

    pub fn serialize<S: Serializer>(
        m: &BTreeMap<String, PlatformEventColors>,
        s: S,
    ) -> Result<S::Ok, S::Error> {
        let raw: BTreeMap<&String, Raw> = m
            .iter()
            .map(|(k, v)| {
                (
                    k,
                    Raw {
                        positive: v.positive.clone(),
                        actionable: v.actionable.clone(),
                        mod_color: v.mod_color.clone(),
                    },
                )
            })
            .collect();
        raw.serialize(s)
    }

    pub fn deserialize<'de, D: Deserializer<'de>>(
        d: D,
    ) -> Result<BTreeMap<String, PlatformEventColors>, D::Error> {
        let raw: BTreeMap<String, Raw> = BTreeMap::deserialize(d)?;
        Ok(raw
            .into_iter()
            .map(|(k, v)| {
                (
                    k,
                    PlatformEventColors {
                        positive: v.positive,
                        actionable: v.actionable,
                        mod_color: v.mod_color,
                    },
                )
            })
            .collect())
    }
}

/// Optional per-overlay color, opacity, border, font scale, and corner radius overrides
/// applied on top of the Global Overlay Theme.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct OverlayColorOverride {
    pub enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub bg_color: String,
    pub bg_opacity: f64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub paid_bg_color: String,
    pub paid_bg_opacity: f64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub border_color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub name_color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub text_color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub trans_color: String,
    pub show_card_borders: bool,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub font_scale: f64,
    pub card_radius: f64,
}

fn is_zero_f64(v: &f64) -> bool {
    *v == 0.0
}

/// Seeds an inactive `OverlayColorOverride` from the supplied global style.
pub fn default_overlay_color_override(base: &ChatTTSOverlayStyle) -> OverlayColorOverride {
    OverlayColorOverride {
        enabled: false,
        bg_color: base.bg_color.clone(),
        bg_opacity: base.bg_opacity,
        paid_bg_color: base.paid_bg_color.clone(),
        paid_bg_opacity: base.paid_bg_opacity,
        border_color: base.border_color.clone(),
        name_color: base.name_color.clone(),
        text_color: base.text_color.clone(),
        trans_color: base.trans_color.clone(),
        show_card_borders: base.show_card_borders,
        font_scale: base.font_scale,
        card_radius: base.card_radius,
    }
}

/// Global Overlay Theme and Chat/Now-Speaking style options.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct ChatTTSOverlayStyle {
    pub bg_color: String,
    pub bg_opacity: f64,
    pub paid_bg_color: String,
    pub paid_bg_opacity: f64,
    pub border_color: String,
    pub name_color: String,
    pub text_color: String,
    pub trans_color: String,
    pub show_platform_tag: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub platform_badge_mode: String,
    pub show_user_avatars: bool,
    pub use_user_name_colors: bool,
    pub platform_name_colors: bool,
    pub platform_row_colors: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub platform_bg_twitch: String,
    #[serde(rename = "platformBgYouTube", skip_serializing_if = "String::is_empty")]
    pub platform_bg_youtube: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub platform_bg_kick: String,
    #[serde(rename = "platformBgTikTok", skip_serializing_if = "String::is_empty")]
    pub platform_bg_tiktok: String,
    pub event_type_colors: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub event_color_positive: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub event_color_actionable: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub event_color_mod: String,
    #[serde(skip_serializing_if = "is_false")]
    pub event_colors_by_platform: bool,
    #[serde(
        with = "platform_event_colors_map_serde",
        skip_serializing_if = "BTreeMap::is_empty"
    )]
    pub platform_event_colors: BTreeMap<String, PlatformEventColors>,
    pub show_status_icon: bool,
    pub show_original_trans: bool,
    pub show_voice_pill: bool,
    pub show_card_borders: bool,
    pub font_scale: f64,
    pub card_radius: f64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub chat_override: Option<OverlayColorOverride>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub tts_override: Option<OverlayColorOverride>,
}

fn is_false(b: &bool) -> bool {
    !*b
}

impl Default for ChatTTSOverlayStyle {
    fn default() -> Self {
        Self {
            bg_color: "#0f172a".to_string(),
            bg_opacity: 86.0,
            paid_bg_color: "#1e293b".to_string(),
            paid_bg_opacity: 94.0,
            border_color: "#38bdf8".to_string(),
            name_color: "#38bdf8".to_string(),
            text_color: "#f8fafc".to_string(),
            trans_color: "#bae6fd".to_string(),
            show_platform_tag: true,
            platform_badge_mode: "tag".to_string(),
            show_user_avatars: false,
            use_user_name_colors: false,
            platform_name_colors: false,
            platform_row_colors: false,
            platform_bg_twitch: "#1c1433".to_string(),
            platform_bg_youtube: "#2a1219".to_string(),
            platform_bg_kick: "#102418".to_string(),
            platform_bg_tiktok: "#11222d".to_string(),
            event_type_colors: true,
            event_color_positive: "#34d399".to_string(),
            event_color_actionable: "#f59e0b".to_string(),
            event_color_mod: "#ef4444".to_string(),
            event_colors_by_platform: false,
            platform_event_colors: BTreeMap::new(),
            show_status_icon: true,
            show_original_trans: true,
            show_voice_pill: true,
            show_card_borders: true,
            font_scale: 100.0,
            card_radius: 10.0,
            chat_override: None,
            tts_override: None,
        }
    }
}

/// Parses saved `StyleJSON` over defaults and normalizes ranges.
pub fn parse_chat_tts_overlay_style(style_json: &str) -> ChatTTSOverlayStyle {
    let mut st = ChatTTSOverlayStyle::default();
    let mut has_explicit_badge_mode = false;
    let mut has_explicit_event_type_colors = false;

    let trimmed = style_json.trim();
    if !trimmed.is_empty() {
        if let Ok(Value::Object(raw_map)) = serde_json::from_str::<Value>(trimmed) {
            if let Ok(parsed) = serde_json::from_str::<ChatTTSOverlayStyle>(trimmed) {
                st = parsed;
            }
            if let Some(v) = raw_map.get("platformBadgeMode") {
                if !v.is_null() && v.as_str() != Some("") {
                    has_explicit_badge_mode = true;
                }
            }
            if let Some(v) = raw_map.get("eventTypeColors") {
                if !v.is_null() {
                    has_explicit_event_type_colors = true;
                }
            }
        }
    }

    st.bg_color = normalize_hex_or_default(&st.bg_color, "#0f172a");
    st.paid_bg_color = normalize_hex_or_default(&st.paid_bg_color, "#1e293b");
    st.border_color = normalize_hex_or_default(&st.border_color, "#38bdf8");
    st.name_color = normalize_hex_or_default(&st.name_color, "#38bdf8");
    st.text_color = normalize_hex_or_default(&st.text_color, "#f8fafc");
    st.trans_color = normalize_hex_or_default(&st.trans_color, "#bae6fd");
    st.platform_bg_twitch = normalize_hex_or_default(&st.platform_bg_twitch, "#1c1433");
    st.platform_bg_youtube = normalize_hex_or_default(&st.platform_bg_youtube, "#2a1219");
    st.platform_bg_kick = normalize_hex_or_default(&st.platform_bg_kick, "#102418");
    st.platform_bg_tiktok = normalize_hex_or_default(&st.platform_bg_tiktok, "#11222d");
    if !has_explicit_event_type_colors {
        st.event_type_colors = true;
    }
    st.event_color_positive = normalize_hex_or_default(&st.event_color_positive, "#34d399");
    st.event_color_actionable = normalize_hex_or_default(&st.event_color_actionable, "#f59e0b");
    st.event_color_mod = normalize_hex_or_default(&st.event_color_mod, "#ef4444");

    if !st.platform_event_colors.is_empty() {
        let mut cleaned = BTreeMap::new();
        for (raw_plat, cols) in st.platform_event_colors {
            let plat = raw_plat.trim().to_ascii_lowercase();
            if !is_known_overlay_platform(&plat) {
                continue;
            }
            cleaned.insert(
                plat,
                PlatformEventColors {
                    positive: normalize_hex_or_default(&cols.positive, &st.event_color_positive),
                    actionable: normalize_hex_or_default(
                        &cols.actionable,
                        &st.event_color_actionable,
                    ),
                    mod_color: normalize_hex_or_default(&cols.mod_color, &st.event_color_mod),
                },
            );
        }
        st.platform_event_colors = cleaned;
    }

    st.bg_opacity = clamp_float(st.bg_opacity, 0.0, 100.0);
    st.paid_bg_opacity = clamp_float(st.paid_bg_opacity, 0.0, 100.0);
    st.font_scale = if st.font_scale <= 0.0 {
        100.0
    } else {
        clamp_float(st.font_scale, 70.0, 200.0)
    };
    st.card_radius = clamp_float(st.card_radius, 0.0, 24.0);
    if !has_explicit_badge_mode {
        st.platform_badge_mode.clear();
    }
    st.platform_badge_mode =
        normalize_platform_badge_mode(&st.platform_badge_mode, st.show_platform_tag).to_string();
    st.show_platform_tag = st.platform_badge_mode != "off";

    let base_snap = st.clone();
    st.chat_override = normalize_color_override(st.chat_override, &base_snap);
    st.tts_override = normalize_color_override(st.tts_override, &base_snap);
    st
}

fn normalize_color_override(
    ov: Option<OverlayColorOverride>,
    base: &ChatTTSOverlayStyle,
) -> Option<OverlayColorOverride> {
    let mut cp = ov?;
    cp.bg_color = normalize_hex_or_default(&cp.bg_color, &base.bg_color);
    cp.paid_bg_color = normalize_hex_or_default(&cp.paid_bg_color, &base.paid_bg_color);
    cp.border_color = normalize_hex_or_default(&cp.border_color, &base.border_color);
    cp.name_color = normalize_hex_or_default(&cp.name_color, &base.name_color);
    cp.text_color = normalize_hex_or_default(&cp.text_color, &base.text_color);
    cp.trans_color = normalize_hex_or_default(&cp.trans_color, &base.trans_color);
    cp.bg_opacity = clamp_float(cp.bg_opacity, 0.0, 100.0);
    cp.paid_bg_opacity = clamp_float(cp.paid_bg_opacity, 0.0, 100.0);
    cp.font_scale = if cp.font_scale <= 0.0 {
        base.font_scale
    } else {
        clamp_float(cp.font_scale, 70.0, 200.0)
    };
    cp.card_radius = clamp_float(cp.card_radius, 0.0, 24.0);
    Some(cp)
}

fn apply_color_override(
    base: &ChatTTSOverlayStyle,
    ov: Option<&OverlayColorOverride>,
) -> ChatTTSOverlayStyle {
    let Some(ov) = ov.filter(|o| o.enabled) else {
        return base.clone();
    };
    let mut out = base.clone();
    out.bg_color = ov.bg_color.clone();
    out.bg_opacity = ov.bg_opacity;
    out.paid_bg_color = ov.paid_bg_color.clone();
    out.paid_bg_opacity = ov.paid_bg_opacity;
    out.border_color = ov.border_color.clone();
    out.name_color = ov.name_color.clone();
    out.text_color = ov.text_color.clone();
    out.trans_color = ov.trans_color.clone();
    out.show_card_borders = ov.show_card_borders;
    out.font_scale = ov.font_scale;
    out.card_radius = ov.card_radius;
    out
}

fn normalize_platform_badge_mode(raw: &str, legacy_show_tag: bool) -> &'static str {
    match raw.trim().to_ascii_lowercase().as_str() {
        "tag" => "tag",
        "icon" => "icon",
        "both" => "both",
        "off" => "off",
        _ if legacy_show_tag => "tag",
        _ => "off",
    }
}

impl ChatTTSOverlayStyle {
    /// Returns the Chat overlay style with any active `chat_override` applied.
    pub fn effective_chat_style(&self) -> Self {
        apply_color_override(self, self.chat_override.as_ref())
    }

    /// Returns the Now-Speaking overlay style with any active `tts_override` applied.
    pub fn effective_tts_style(&self) -> Self {
        apply_color_override(self, self.tts_override.as_ref())
    }

    /// Produces CSS for the Live Chat overlay using `chat_override` if enabled.
    pub fn generate_chat_css(&self) -> String {
        self.effective_chat_style().generate_css()
    }

    /// Produces CSS for the Now-Speaking overlay using `tts_override` if enabled.
    pub fn generate_tts_css(&self) -> String {
        self.effective_tts_style().generate_css()
    }

    /// Serializes the style to JSON.
    pub fn marshal_json_string(&self) -> String {
        serde_json::to_string(self).unwrap_or_default()
    }

    /// Produces the OBS Browser Source CSS for Chat & Now-Speaking overlays.
    pub fn generate_css(&self) -> String {
        let bg_row = hex_to_rgba(&self.bg_color, self.bg_opacity);
        let bg_paid = hex_to_rgba(&self.paid_bg_color, self.paid_bg_opacity);
        let (border_alpha, paid_border_alpha) = if self.show_card_borders {
            (65.0, 85.0)
        } else {
            (0.0, 0.0)
        };
        let mut lines = vec![
            ":root, .preview-scope {".to_string(),
            format!("  --bg: {bg_row};"),
            format!("  --bg-row: {bg_row};"),
            format!("  --bg-paid: {bg_paid};"),
            format!(
                "  --border: {};",
                hex_to_rgba(&self.border_color, border_alpha)
            ),
            format!(
                "  --border-row: {};",
                hex_to_rgba(&self.border_color, border_alpha)
            ),
            format!(
                "  --border-paid: {};",
                hex_to_rgba(&self.border_color, paid_border_alpha)
            ),
            format!("  --accent: {};", self.name_color),
            format!("  --text: {};", self.text_color),
            format!("  --trans-color: {};", self.trans_color),
            format!("  --font-scale: {:.2};", self.font_scale / 100.0),
            format!("  --card-radius: {}px;", self.card_radius.round() as i64),
            "}".to_string(),
        ];

        match normalize_platform_badge_mode(&self.platform_badge_mode, self.show_platform_tag) {
            "off" => {
                lines.push(".plat, .badge { display: none !important; }".to_string());
                lines.push(".plat-icon, .badge-icon { display: none !important; }".to_string());
            }
            "icon" => {
                lines.push(".plat, .badge { display: none !important; }".to_string());
                lines.push(
                    ".plat-icon, .badge-icon { display: inline-flex !important; }".to_string(),
                );
            }
            "both" => {
                lines.push(".plat, .badge { display: inline-block !important; }".to_string());
                lines.push(
                    ".plat-icon, .badge-icon { display: inline-flex !important; }".to_string(),
                );
            }
            _ => {
                lines.push(".plat-icon, .badge-icon { display: none !important; }".to_string());
            }
        }

        if self.show_user_avatars {
            lines.push(".avatar { display: inline-flex !important; }".to_string());
        } else {
            lines.push(".avatar { display: none !important; }".to_string());
        }
        if self.platform_name_colors {
            lines.push(".user.twitch, .speaker.twitch { color: #B983FF !important; }".to_string());
            lines
                .push(".user.youtube, .speaker.youtube { color: #FF4D6D !important; }".to_string());
            lines.push(".user.kick, .speaker.kick { color: #53FC18 !important; }".to_string());
            lines.push(".user.tiktok, .speaker.tiktok { color: #00F2FE !important; }".to_string());
        }
        if self.use_user_name_colors {
            lines.push(
                ".user.has-user-color, .speaker.has-user-color { color: var(--user-color) !important; }"
                    .to_string(),
            );
        }
        if !self.show_status_icon {
            lines.push(".status { display: none !important; }".to_string());
        }
        if !self.show_original_trans {
            lines.push(".trans { display: none !important; }".to_string());
        }
        if !self.show_voice_pill {
            lines.push(".voice-pill { display: none !important; }".to_string());
        }
        if !self.show_card_borders {
            lines.push(
                ".msg, .msg.paid, .msg.like, .card { border-color: transparent !important; box-shadow: none !important; }"
                    .to_string(),
            );
            lines.push(
                ".text, .user, .speaker, .caption { text-shadow: 0 2px 4px rgba(0,0,0,0.9) !important; }"
                    .to_string(),
            );
        }
        if self.bg_opacity <= 0.0 {
            lines.push(".msg, .card { backdrop-filter: none !important; }".to_string());
        }
        if self.paid_bg_opacity <= 0.0 {
            lines.push(".msg.paid { backdrop-filter: none !important; }".to_string());
        }
        if self.platform_row_colors {
            for plat in ORDERED_OVERLAY_PLATFORMS {
                if let Some(hex) = self.platform_bg_hex(plat) {
                    lines.push(format!(
                        ".msg.plat-{plat} {{ background: {} !important; }}",
                        hex_to_rgba(&hex, self.bg_opacity)
                    ));
                }
            }
        }
        if self.event_type_colors {
            let event_alpha = if self.paid_bg_opacity <= 0.0 {
                self.bg_opacity
            } else {
                self.paid_bg_opacity
            };
            for cat in ORDERED_EVENT_COLOR_CATEGORIES {
                let Some(accent_hex) = self.event_accent_by_category(cat) else {
                    continue;
                };
                lines.push(format!(
                    ".msg.ev-{cat} {{ background: {} !important; }}",
                    hex_to_rgba(&accent_hex, event_alpha)
                ));
                if self.event_colors_by_platform {
                    for plat in ORDERED_OVERLAY_PLATFORMS {
                        let plat_accent = self
                            .platform_event_accent_by_category(plat, cat)
                            .unwrap_or_else(|| accent_hex.clone());
                        lines.push(format!(
                            ".msg.plat-{plat}.ev-{cat} {{ background: {} !important; }}",
                            hex_to_rgba(&plat_accent, event_alpha)
                        ));
                    }
                }
            }
        }

        lines.join("\n")
    }

    /// Returns the configured row background hex color for `platform` when `platform_row_colors` is enabled.
    pub fn platform_bg_hex(&self, platform: &str) -> Option<String> {
        if !self.platform_row_colors {
            return None;
        }
        match platform.trim().to_ascii_lowercase().as_str() {
            "twitch" => Some(normalize_hex_or_default(
                &self.platform_bg_twitch,
                "#1c1433",
            )),
            "youtube" => Some(normalize_hex_or_default(
                &self.platform_bg_youtube,
                "#2a1219",
            )),
            "kick" => Some(normalize_hex_or_default(&self.platform_bg_kick, "#102418")),
            "tiktok" => Some(normalize_hex_or_default(
                &self.platform_bg_tiktok,
                "#11222d",
            )),
            _ => None,
        }
    }

    fn event_accent_by_category(&self, cat: &str) -> Option<String> {
        match cat {
            "positive" => Some(normalize_hex_or_default(
                &self.event_color_positive,
                "#34d399",
            )),
            "actionable" => Some(normalize_hex_or_default(
                &self.event_color_actionable,
                "#f59e0b",
            )),
            "moderation" => Some(normalize_hex_or_default(&self.event_color_mod, "#ef4444")),
            _ => None,
        }
    }

    /// Returns the 3 event-category accent colors for `platform`, falling back per-field to global colors.
    pub fn effective_platform_event_colors(&self, platform: &str) -> PlatformEventColors {
        let mut pos = normalize_hex_or_default(&self.event_color_positive, "#34d399");
        let mut act = normalize_hex_or_default(&self.event_color_actionable, "#f59e0b");
        let mut mod_c = normalize_hex_or_default(&self.event_color_mod, "#ef4444");
        let plat = platform.trim().to_ascii_lowercase();
        if let Some(cols) = self.platform_event_colors.get(&plat) {
            pos = normalize_hex_or_default(&cols.positive, &pos);
            act = normalize_hex_or_default(&cols.actionable, &act);
            mod_c = normalize_hex_or_default(&cols.mod_color, &mod_c);
        }
        PlatformEventColors {
            positive: pos,
            actionable: act,
            mod_color: mod_c,
        }
    }

    fn platform_event_accent_by_category(&self, platform: &str, cat: &str) -> Option<String> {
        let cols = self.effective_platform_event_colors(platform);
        match cat {
            "positive" => Some(cols.positive),
            "actionable" => Some(cols.actionable),
            "moderation" => Some(cols.mod_color),
            _ => None,
        }
    }

    /// Returns the accent hex color for `platform` and event `kind` when `event_type_colors` is enabled.
    pub fn event_accent_for_platform(&self, platform: &str, kind: &str) -> Option<String> {
        if !self.event_type_colors {
            return None;
        }
        let cat = event_color_category(kind);
        if cat.is_empty() {
            return None;
        }
        if self.event_colors_by_platform {
            self.platform_event_accent_by_category(platform, cat)
        } else {
            self.event_accent_by_category(cat)
        }
    }

    /// Returns the global accent hex color for event `kind` when `event_type_colors` is enabled.
    pub fn event_accent_hex(&self, kind: &str) -> Option<String> {
        if !self.event_type_colors {
            return None;
        }
        let cat = event_color_category(kind);
        if cat.is_empty() {
            return None;
        }
        self.event_accent_by_category(cat)
    }
}

/// Visual style configuration for the OBS Voice Subtitles overlay.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct SubtitlesOverlayStyle {
    pub use_global_theme: bool,
    pub sub_bg_color: String,
    pub sub_bg_opacity: f64,
    pub sub_border_color: String,
    pub sub_badge_color: String,
    pub sub_badge_opacity: f64,
    pub sub_text_color: String,
    pub sub_orig_text_color: String,
    pub sub_divider_color: String,
    pub sub_pill_color: String,
    pub sub_show_mic_pill: bool,
    pub sub_show_lang_badges: bool,
    pub sub_highlight_original: bool,
    pub sub_show_dividers: bool,
    pub sub_show_card_bg: bool,
    pub sub_show_card_borders: bool,
    pub sub_text_outline: bool,
    pub sub_outline_color: String,
    pub sub_outline_width: f64,
    pub sub_font_scale: f64,
    pub sub_card_radius: f64,
    pub sub_partial_mode: String,
    pub sub_text_align: String,
    pub sub_overflow_mode: String,
    pub sub_overflow_dir: String,
    pub sub_edge_fade: bool,
}

impl Default for SubtitlesOverlayStyle {
    fn default() -> Self {
        Self {
            use_global_theme: true,
            sub_bg_color: "#0f172a".to_string(),
            sub_bg_opacity: 90.0,
            sub_border_color: "#38bdf8".to_string(),
            sub_badge_color: "#38bdf8".to_string(),
            sub_badge_opacity: 18.0,
            sub_text_color: "#f8fafc".to_string(),
            sub_orig_text_color: "#f8fafc".to_string(),
            sub_divider_color: "#334155".to_string(),
            sub_pill_color: "#38bdf8".to_string(),
            sub_show_mic_pill: true,
            sub_show_lang_badges: true,
            sub_highlight_original: true,
            sub_show_dividers: true,
            sub_show_card_bg: true,
            sub_show_card_borders: true,
            sub_text_outline: false,
            sub_outline_color: "#000000".to_string(),
            sub_outline_width: 2.0,
            sub_font_scale: 100.0,
            sub_card_radius: 14.0,
            sub_partial_mode: "italic".to_string(),
            sub_text_align: "left".to_string(),
            sub_overflow_mode: "overflow".to_string(),
            sub_overflow_dir: "up".to_string(),
            sub_edge_fade: true,
        }
    }
}

/// Parses saved Subtitles `StyleJSON` over defaults and normalizes ranges.
pub fn parse_subtitles_overlay_style(style_json: &str) -> SubtitlesOverlayStyle {
    let mut st = SubtitlesOverlayStyle::default();
    let trimmed = style_json.trim();
    if !trimmed.is_empty() {
        if let Ok(Value::Object(raw_map)) = serde_json::from_str::<Value>(trimmed) {
            if let Ok(parsed) = serde_json::from_str::<SubtitlesOverlayStyle>(trimmed) {
                st = parsed;
            }
            if !raw_map.contains_key("subShowCardBg") && raw_map.contains_key("subShowCardBorders")
            {
                st.sub_show_card_bg = st.sub_show_card_borders;
            }
            if !raw_map.contains_key("useGlobalTheme") {
                st.use_global_theme = false;
            }
        }
    }

    st.sub_bg_color = normalize_hex_or_default(&st.sub_bg_color, "#0f172a");
    st.sub_border_color = normalize_hex_or_default(&st.sub_border_color, "#38bdf8");
    st.sub_badge_color = normalize_hex_or_default(&st.sub_badge_color, "#38bdf8");
    st.sub_text_color = normalize_hex_or_default(&st.sub_text_color, "#f8fafc");
    st.sub_orig_text_color = normalize_hex_or_default(&st.sub_orig_text_color, "#f8fafc");
    st.sub_divider_color = normalize_hex_or_default(&st.sub_divider_color, "#334155");
    st.sub_pill_color = normalize_hex_or_default(&st.sub_pill_color, "#38bdf8");
    st.sub_outline_color = normalize_hex_or_default(&st.sub_outline_color, "#000000");

    st.sub_bg_opacity = clamp_float(st.sub_bg_opacity, 0.0, 100.0);
    st.sub_badge_opacity = clamp_float(st.sub_badge_opacity, 0.0, 100.0);
    st.sub_outline_width = if st.sub_outline_width <= 0.0 {
        2.0
    } else {
        clamp_float(st.sub_outline_width, 1.0, 5.0)
    };
    st.sub_font_scale = if st.sub_font_scale <= 0.0 {
        100.0
    } else {
        clamp_float(st.sub_font_scale, 60.0, 220.0)
    };
    st.sub_card_radius = clamp_float(st.sub_card_radius, 0.0, 28.0);

    st.sub_partial_mode = match st.sub_partial_mode.trim().to_ascii_lowercase().as_str() {
        "italic" => "italic",
        "blocks" => "blocks",
        "garbled" => "garbled",
        "confirmed" => "confirmed",
        "off" => "off",
        _ => "italic",
    }
    .to_string();
    st.sub_text_align = match st.sub_text_align.trim().to_ascii_lowercase().as_str() {
        "left" => "left",
        "center" => "center",
        "right" => "right",
        "justify" => "justify",
        _ => "left",
    }
    .to_string();
    st.sub_overflow_mode = match st.sub_overflow_mode.trim().to_ascii_lowercase().as_str() {
        "overflow" => "overflow",
        "strict" => "strict",
        _ => "overflow",
    }
    .to_string();
    st.sub_overflow_dir = match st.sub_overflow_dir.trim().to_ascii_lowercase().as_str() {
        "up" => "up",
        "down" => "down",
        _ => "up",
    }
    .to_string();
    st
}

fn build_text_outline_shadow(color: &str, width_px: f64) -> String {
    let w = clamp_float(width_px, 1.0, 5.0);
    let c = normalize_hex_or_default(color, "#000000");
    let mut shadows = Vec::with_capacity(25);
    const STEPS: usize = 16;
    for i in 0..STEPS {
        let ang = (i as f64 * 2.0 * PI) / STEPS as f64;
        shadows.push(format!(
            "{:.2}px {:.2}px 0 {c}",
            ang.cos() * w,
            ang.sin() * w
        ));
    }
    if w > 2.0 {
        let inner = w * 0.5;
        for i in 0..8 {
            let ang = (i as f64 * 2.0 * PI) / 8.0;
            shadows.push(format!(
                "{:.2}px {:.2}px 0 {c}",
                ang.cos() * inner,
                ang.sin() * inner
            ));
        }
    }
    shadows.push("0 2px 6px rgba(0,0,0,0.45)".to_string());
    shadows.join(", ")
}

impl SubtitlesOverlayStyle {
    /// Serializes the style to JSON.
    pub fn marshal_json_string(&self) -> String {
        serde_json::to_string(self).unwrap_or_default()
    }

    /// Applies global overlay theme colors, borders, font scale, and corner radius when `use_global_theme` is true.
    pub fn effective_with_global_theme(&self, global: &ChatTTSOverlayStyle) -> Self {
        if !self.use_global_theme {
            return self.clone();
        }
        let mut out = self.clone();
        out.sub_bg_color = global.bg_color.clone();
        out.sub_bg_opacity = global.bg_opacity;
        out.sub_border_color = global.border_color.clone();
        out.sub_badge_color = global.name_color.clone();
        out.sub_pill_color = global.name_color.clone();
        out.sub_text_color = global.text_color.clone();
        out.sub_orig_text_color = global.text_color.clone();
        out.sub_show_card_borders = global.show_card_borders;
        out.sub_font_scale = global.font_scale;
        out.sub_card_radius = global.card_radius;
        out
    }

    /// Produces Voice Subtitles CSS, inheriting global theme when `use_global_theme` is true.
    pub fn generate_css_with_theme(&self, global: &ChatTTSOverlayStyle) -> String {
        self.effective_with_global_theme(global).generate_css()
    }

    /// Produces the OBS Browser Source CSS for Voice Subtitles overlays.
    pub fn generate_css(&self) -> String {
        let show_bg = self.sub_show_card_bg && self.sub_bg_opacity > 0.0;
        let show_border = self.sub_show_card_borders;
        let bg_pct = if show_bg { self.sub_bg_opacity } else { 0.0 };
        let border_pct = if show_border { 55.0 } else { 0.0 };
        let bg_card = hex_to_rgba(&self.sub_bg_color, bg_pct);
        let border_rgba = hex_to_rgba(&self.sub_border_color, border_pct);
        let badge_bg = hex_to_rgba(&self.sub_badge_color, self.sub_badge_opacity);
        let badge_border = hex_to_rgba(
            &self.sub_badge_color,
            100.0_f64.min(self.sub_badge_opacity + 28.0),
        );
        let (orig_badge_bg, orig_badge_text) = if self.sub_highlight_original {
            (
                hex_to_rgba(
                    &self.sub_badge_color,
                    100.0_f64.min(self.sub_badge_opacity + 22.0),
                ),
                "#F8FAFC".to_string(),
            )
        } else {
            (badge_bg.clone(), self.sub_badge_color.clone())
        };
        let divider_pct = if self.sub_show_dividers { 60.0 } else { 0.0 };
        let divider_rgba = hex_to_rgba(&self.sub_divider_color, divider_pct);
        let pill_bg = hex_to_rgba(&self.sub_bg_color, 85.0);

        let mut text_align = "left";
        let mut text_align_last = "auto";
        let mut row_justify = "flex-start";
        let mut pill_align = "flex-start";
        let mut text_flex = "1 1 auto";
        match self.sub_text_align.as_str() {
            "center" => {
                text_align = "center";
                row_justify = "center";
                pill_align = "center";
                if self.sub_show_lang_badges {
                    text_flex = "0 1 auto";
                }
            }
            "right" => {
                text_align = "right";
                row_justify = "flex-end";
                pill_align = "flex-end";
                if self.sub_show_lang_badges {
                    text_flex = "0 1 auto";
                }
            }
            "justify" => {
                text_align = "justify";
                text_align_last = "left";
            }
            _ => {}
        }

        let is_strict = self.sub_overflow_mode == "strict";
        let flex_dir = if self.sub_overflow_dir == "down" {
            "column-reverse"
        } else {
            "column"
        };
        let (box_overflow, card_max_height, card_flex_shrink, card_min_height, rows_overflow_y) =
            if is_strict {
                ("hidden", "100%", "1", "0", "auto")
            } else {
                ("visible", "none", "0", "auto", "visible")
            };

        let mut lines = vec![
            ":root, .subtitles-preview-scope {".to_string(),
            format!("  --bg: {bg_card};"),
            format!("  --border: {border_rgba};"),
            format!("  --accent: {};", self.sub_badge_color),
            format!("  --badge-bg: {badge_bg};"),
            format!("  --badge-border: {badge_border};"),
            format!("  --orig-badge-bg: {orig_badge_bg};"),
            format!("  --orig-badge-text: {orig_badge_text};"),
            format!("  --text: {};", self.sub_text_color),
            format!("  --orig-text: {};", self.sub_orig_text_color),
            format!("  --row-divider: {divider_rgba};"),
            format!("  --pill-bg: {pill_bg};"),
            format!("  --pill-text: {};", self.sub_pill_color),
            format!("  --scale: {:.2};", self.sub_font_scale / 100.0),
            format!(
                "  --card-radius: {}px;",
                self.sub_card_radius.round() as i64
            ),
            format!("  --sub-text-align: {text_align};"),
            format!("  --sub-text-align-last: {text_align_last};"),
            format!("  --sub-row-justify: {row_justify};"),
            format!("  --sub-text-flex: {text_flex};"),
            format!("  --sub-pill-align: {pill_align};"),
            format!("  --sub-flex-dir: {flex_dir};"),
            "  --sub-flex-justify: flex-end;".to_string(),
            format!("  --sub-overflow: {box_overflow};"),
            format!("  --sub-card-max-height: {card_max_height};"),
            format!("  --sub-card-flex-shrink: {card_flex_shrink};"),
            format!("  --sub-card-min-height: {card_min_height};"),
            format!("  --sub-rows-overflow-y: {rows_overflow_y};"),
            "}".to_string(),
        ];

        if !self.sub_show_mic_pill {
            lines.push(".mic-pill { display: none !important; }".to_string());
        }
        if !self.sub_show_lang_badges {
            lines.push(".lang-badge { display: none !important; }".to_string());
        }
        if !self.sub_show_dividers {
            lines.push(".lang-row { border-top-color: transparent !important; }".to_string());
        }
        if !show_bg {
            lines.push(
                ".card { background: transparent !important; backdrop-filter: none !important; }"
                    .to_string(),
            );
        }
        if !show_border {
            lines.push(
                ".card { border-color: transparent !important; box-shadow: none !important; }"
                    .to_string(),
            );
            lines.push(
                ".mic-pill { border-color: transparent !important; box-shadow: none !important; }"
                    .to_string(),
            );
        }
        if self.sub_text_outline {
            lines.push(format!(
                ".lang-text {{ text-shadow: {} !important; }}",
                build_text_outline_shadow(&self.sub_outline_color, self.sub_outline_width)
            ));
        } else if !show_bg {
            lines.push(
                ".lang-text { text-shadow: 0 2px 6px rgba(0,0,0,0.95), 0 0 12px rgba(0,0,0,0.85) !important; }"
                    .to_string(),
            );
        }
        lines.join("\n")
    }
}

/// One module's placement, sizing, Z-order, scale, and visibility on the Unified Canvas.
#[derive(Debug, Clone, Copy, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct UnifiedWidgetLayout {
    pub x: f64,
    pub y: f64,
    pub w: f64,
    pub h: f64,
    pub z: i32,
    pub scale: i32,
    pub visible: bool,
}

/// Returns the default Unified OBS Canvas widget placements for built-in and plugin widgets.
pub fn default_unified_layout(
    plugin_widgets: &[PluginOverlayWidget],
) -> BTreeMap<String, UnifiedWidgetLayout> {
    let mut out = BTreeMap::new();
    out.insert(
        "tts".to_string(),
        UnifiedWidgetLayout {
            x: 24.0,
            y: 4.0,
            w: 52.0,
            h: 16.0,
            z: 1,
            scale: 100,
            visible: true,
        },
    );
    out.insert(
        "chat".to_string(),
        UnifiedWidgetLayout {
            x: 2.0,
            y: 36.0,
            w: 28.0,
            h: 60.0,
            z: 2,
            scale: 100,
            visible: true,
        },
    );
    out.insert(
        "subtitles".to_string(),
        UnifiedWidgetLayout {
            x: 22.0,
            y: 74.0,
            w: 56.0,
            h: 22.0,
            z: 3,
            scale: 100,
            visible: true,
        },
    );
    for (idx, w) in plugin_widgets.iter().enumerate() {
        if w.key.trim().is_empty() {
            continue;
        }
        out.insert(
            w.key.clone(),
            UnifiedWidgetLayout {
                x: w.default_x,
                y: w.default_y,
                w: if w.default_w <= 0.0 {
                    30.0
                } else {
                    w.default_w
                },
                h: if w.default_h <= 0.0 {
                    20.0
                } else {
                    w.default_h
                },
                z: 4 + idx as i32,
                scale: 100,
                visible: w.default_visible,
            },
        );
    }
    out
}

/// Merges saved `UnifiedLayoutJSON` onto defaults, clamping bounds and preserving extra saved plugin slots.
pub fn parse_unified_layout(
    layout_json: &str,
    plugin_widgets: &[PluginOverlayWidget],
) -> BTreeMap<String, UnifiedWidgetLayout> {
    let mut out = default_unified_layout(plugin_widgets);
    let mut min_sizes = BTreeMap::new();
    for w in plugin_widgets {
        if w.key.trim().is_empty() {
            continue;
        }
        min_sizes.insert(
            w.key.as_str(),
            (
                if w.min_w <= 0.0 { 10.0 } else { w.min_w },
                if w.min_h <= 0.0 { 8.0 } else { w.min_h },
            ),
        );
    }

    let trimmed = layout_json.trim();
    if !trimmed.is_empty() {
        if let Ok(Value::Object(raw_map)) = serde_json::from_str::<Value>(trimmed) {
            for (k, raw_val) in raw_map {
                let Some(fields) = raw_val.as_object() else {
                    continue;
                };
                let mut base = out.get(&k).copied().unwrap_or(UnifiedWidgetLayout {
                    x: 0.0,
                    y: 0.0,
                    w: 30.0,
                    h: 20.0,
                    z: (out.len() + 1) as i32,
                    scale: 100,
                    visible: true,
                });
                if let Some(v) = fields.get("x").and_then(Value::as_f64) {
                    base.x = v;
                }
                if let Some(v) = fields.get("y").and_then(Value::as_f64) {
                    base.y = v;
                }
                if let Some(v) = fields.get("w").and_then(Value::as_f64) {
                    base.w = v;
                }
                if let Some(v) = fields.get("h").and_then(Value::as_f64) {
                    base.h = v;
                }
                if let Some(v) = fields.get("z").and_then(Value::as_i64) {
                    base.z = v as i32;
                }
                if let Some(v) = fields.get("scale").and_then(Value::as_i64) {
                    base.scale = v as i32;
                }
                if let Some(v) = fields.get("visible").and_then(Value::as_bool) {
                    base.visible = v;
                }
                out.insert(k, base);
            }
        }
    }

    for (k, st) in out.iter_mut() {
        let (min_w, min_h) = min_sizes.get(k.as_str()).copied().unwrap_or((10.0, 8.0));
        st.w = clamp_float(round_tenth(st.w), min_w, 100.0);
        st.h = clamp_float(round_tenth(st.h), min_h, 100.0);
        st.x = clamp_float(round_tenth(st.x), 0.0, 100.0 - st.w);
        st.y = clamp_float(round_tenth(st.y), 0.0, 100.0 - st.h);
        st.z = st.z.clamp(-999, 999);
        st.scale = if st.scale <= 0 {
            100
        } else {
            st.scale.clamp(50, 200)
        };
    }
    out
}

/// Serializes a unified layout map to JSON.
pub fn marshal_unified_layout(layout: &BTreeMap<String, UnifiedWidgetLayout>) -> String {
    serde_json::to_string(layout).unwrap_or_default()
}

/// Converts a `#rrggbb` or `#rrggbbaa` color into a CSS `rgba()` string.
pub fn hex_to_rgba(hex: &str, alpha_pct: f64) -> String {
    let a = clamp_float(alpha_pct, 0.0, 100.0) / 100.0;
    let Some((rv, gv, bv, av)) = parse_hex_rgba(hex) else {
        return format!("rgba(15, 23, 42, {a:.2})");
    };
    format!("rgba({rv}, {gv}, {bv}, {:.2})", a * (av as f64) / 255.0)
}

/// Validates a `#rrggbb` or `#rrggbbaa` color, returning `fallback` when invalid.
pub fn normalize_hex_or_default(raw: &str, fallback: &str) -> String {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return fallback.to_string();
    }
    let clean = trimmed.strip_prefix('#').unwrap_or(trimmed);
    if (clean.len() != 6 && clean.len() != 8) || u32::from_str_radix(clean, 16).is_err() {
        return fallback.to_string();
    }
    format!("#{clean}")
}

/// Clamps `v` into `[lo, hi]`, returning `lo` for NaN/infinite values.
pub fn clamp_float(v: f64, lo: f64, hi: f64) -> f64 {
    if v.is_nan() || v.is_infinite() {
        return lo;
    }
    v.clamp(lo, hi)
}

/// Rounds `v` to one decimal place.
pub fn round_tenth(v: f64) -> f64 {
    (v * 10.0).round() / 10.0
}

/// Maps an eventlog/chat event kind into `"positive"`, `"actionable"`, `"moderation"`, or `""`.
pub fn event_color_category(kind: &str) -> &'static str {
    match kind.trim().to_ascii_lowercase().as_str() {
        "follow" | "share" | "like" | "watch_streak" | "sub" | "resub" | "gift_sub" | "giftsub"
        | "gift_redemption" | "sub_upgrade" | "membership" | "gift_membership" | "cheer"
        | "bits_powerup" | "bits_badge_tier" | "gift" | "super_chat" | "superchat"
        | "super_sticker" | "supersticker" | "charity_donation" | "raid" => "positive",
        "redemption" | "held_for_review" => "actionable",
        "moderation" => "moderation",
        _ => "",
    }
}

/// Returns the canonical platform username accent color.
pub fn platform_name_hex(platform: &str) -> Option<&'static str> {
    match platform.trim().to_ascii_lowercase().as_str() {
        "twitch" => Some("#B983FF"),
        "youtube" => Some("#FF4D6D"),
        "kick" => Some("#53FC18"),
        "tiktok" => Some("#00F2FE"),
        _ => None,
    }
}

/// Parses `#rrggbb` (alpha 255) or `#rrggbbaa` into `0..=255` channels.
pub fn parse_hex_rgba(hex: &str) -> Option<(u8, u8, u8, u8)> {
    let clean = hex.trim().strip_prefix('#').unwrap_or(hex.trim());
    if clean.len() != 6 && clean.len() != 8 {
        return None;
    }
    let v = u32::from_str_radix(clean, 16).ok()?;
    if clean.len() == 6 {
        Some((
            ((v >> 16) & 0xFF) as u8,
            ((v >> 8) & 0xFF) as u8,
            (v & 0xFF) as u8,
            0xFF,
        ))
    } else {
        Some((
            ((v >> 24) & 0xFF) as u8,
            ((v >> 16) & 0xFF) as u8,
            ((v >> 8) & 0xFF) as u8,
            (v & 0xFF) as u8,
        ))
    }
}
