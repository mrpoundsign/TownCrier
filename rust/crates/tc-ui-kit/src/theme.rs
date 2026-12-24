//! Obsidian Slate design system palette, typography, spacing, and live UI scale helpers.
//!
//! Matches Go `internal/ui/theme.go` and `internal/ui/stacked_bar.go` verbatim.

use egui::{Color32, Context, CornerRadius, FontId, Margin, Stroke, Style, TextStyle, Visuals};
use tc_tts::{
    MODEL_KITTEN_MINI, MODEL_KITTEN_NANO, MODEL_KOKORO, MODEL_KOKORO_INTL, MODEL_PIPER,
    MODEL_SUPERTONIC,
};

pub const MAIN_WINDOW_TITLE: &str = "TownCrier — Livestream Chat TTS";

// Obsidian Slate palette (exact hex parity with Go internal/ui/theme.go)
pub const COLOR_OBSIDIAN_SLATE: Color32 = Color32::from_rgb(0x0F, 0x17, 0x2A); // #0F172A Window bg
pub const COLOR_FOOTER_SURFACE: Color32 = Color32::from_rgb(0x13, 0x1C, 0x2E); // #131C2E Header/footer
pub const COLOR_SCROLL_TRACK: Color32 = Color32::from_rgb(0x13, 0x1C, 0x2E); // #131C2E Scroll track
pub const COLOR_CARD_SURFACE: Color32 = Color32::from_rgb(0x15, 0x1F, 0x32); // #151F32 SectionCard body
pub const COLOR_CARD_HEADER: Color32 = Color32::from_rgb(0x1A, 0x26, 0x3C); // #1A263C SectionCard header
pub const COLOR_CARD_BORDER: Color32 = Color32::from_rgb(0x2B, 0x3B, 0x52); // #2B3B52 SectionCard border
pub const COLOR_CARD_HEADER_SEP: Color32 = Color32::from_rgb(0x26, 0x35, 0x4C); // #26354C Header rule
pub const COLOR_ROW_SURFACE: Color32 = Color32::from_rgb(0x1B, 0x27, 0x3B); // #1B273B RowCard bg
pub const COLOR_ROW_BORDER: Color32 = Color32::from_rgb(0x2D, 0x3E, 0x57); // #2D3E57 RowCard border
pub const COLOR_SUBGROUP_SURFACE: Color32 = Color32::from_rgb(0x11, 0x1A, 0x2B); // #111A2B Inset panel
pub const COLOR_SLATE_SURFACE: Color32 = Color32::from_rgb(0x1E, 0x29, 0x3B); // #1E293B Overlay/menu
pub const COLOR_INPUT_WELL: Color32 = Color32::from_rgb(0x0B, 0x11, 0x20); // #0B1120 Input field
pub const COLOR_BUTTON_SURFACE: Color32 = Color32::from_rgb(0x28, 0x35, 0x48); // #283548 Button bg
pub const COLOR_DISABLED_BUTTON: Color32 = Color32::from_rgb(0x14, 0x1E, 0x30); // #141E30 Disabled btn
pub const COLOR_HOVER_SURFACE: Color32 = Color32::from_rgb(0x33, 0x41, 0x55); // #334155 Hover bg
pub const COLOR_SLATE_BORDER: Color32 = Color32::from_rgb(0x33, 0x41, 0x55); // #334155 Border
pub const COLOR_INPUT_BORDER: Color32 = Color32::from_rgb(0x5A, 0x6B, 0x82); // #5A6B82 Input border
pub const COLOR_SCROLL_BAR: Color32 = Color32::from_rgba_premultiplied(0x38, 0x44, 0x54, 0xCC);
pub const COLOR_SKY_BLUE: Color32 = Color32::from_rgb(0x38, 0xBD, 0xF8); // #38BDF8 Primary accent
pub const COLOR_SKY_SOFT: Color32 = Color32::from_rgb(0x7D, 0xD3, 0xFC); // #7DD3FC Subsection
pub const COLOR_SKY_BLUE_DIM: Color32 = Color32::from_rgb(0x02, 0x84, 0xC7); // #0284C7 Selection
pub const COLOR_RAIL_ACTIVE_BG: Color32 = Color32::from_rgb(0x1A, 0x32, 0x52); // #1A3252 Active rail
pub const COLOR_CHROME_WHITE: Color32 = Color32::from_rgb(0xF8, 0xFA, 0xFC); // #F8FAFC Primary text
pub const COLOR_SLATE_MUTED: Color32 = Color32::from_rgb(0xE2, 0xEA, 0xF4); // #E2EAF4 Secondary text
pub const COLOR_DANGER_RED: Color32 = Color32::from_rgb(0xEF, 0x44, 0x44); // #EF4444 Danger/panic
pub const COLOR_SUCCESS_GREEN: Color32 = Color32::from_rgb(0x22, 0xC5, 0x5E); // #22C55E Connected
pub const COLOR_WARNING_AMBER: Color32 = Color32::from_rgb(0xF5, 0x9E, 0x0B); // #F59E0B Warning
pub const COLOR_DISABLED_SLATE: Color32 = Color32::from_rgb(0xB4, 0xC2, 0xD4); // #B4C2D4 Disabled/meta
pub const COLOR_PLACEHOLDER_GRAY: Color32 = Color32::from_rgb(0xA8, 0xB8, 0xCC); // #A8B8CC Placeholder
pub const COLOR_STATUS_GRAY: Color32 = Color32::from_rgb(0x64, 0x74, 0x8B); // #64748B Offline dot

// Platform brand accents
pub const COLOR_PLATFORM_TWITCH: Color32 = Color32::from_rgb(0x91, 0x46, 0xFF);
pub const COLOR_PLATFORM_YOUTUBE: Color32 = Color32::from_rgb(0xFF, 0x00, 0x00);
pub const COLOR_PLATFORM_KICK: Color32 = Color32::from_rgb(0x53, 0xFC, 0x18);
pub const COLOR_PLATFORM_TIKTOK: Color32 = Color32::from_rgb(0xFE, 0x2C, 0x55);

// UI Scale mode constants
pub const UI_SCALE_075: &str = "0.75";
pub const UI_SCALE_085: &str = "0.85";
pub const UI_SCALE_090: &str = "0.9";
pub const UI_SCALE_100: &str = "1.0";
pub const UI_SCALE_115: &str = "1.15";
pub const UI_SCALE_125: &str = "1.25";
pub const UI_SCALE_150: &str = "1.5";
pub const UI_SCALE_AUTO: &str = "auto";

const UI_SCALE_LABEL_075: &str = "75%";
const UI_SCALE_LABEL_085: &str = "85%";
const UI_SCALE_LABEL_090: &str = "90%";
const UI_SCALE_LABEL_100: &str = "100% (Default — Lock DPI)";
const UI_SCALE_LABEL_115: &str = "115%";
const UI_SCALE_LABEL_125: &str = "125%";
const UI_SCALE_LABEL_150: &str = "150%";
const UI_SCALE_LABEL_AUTO: &str = "Auto (Per-Monitor EDID)";

/// Semantic tone used for pills, callout banners, and status badges.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum BadgeTone {
    #[default]
    Slate,
    Sky,
    Emerald,
    Amber,
    Rose,
    Purple,
}

impl BadgeTone {
    pub fn colors(self) -> (Color32, Color32, Color32) {
        // (background, border, text)
        match self {
            Self::Slate => (
                Color32::from_rgb(0x1E, 0x29, 0x3B),
                Color32::from_rgb(0x47, 0x55, 0x69),
                COLOR_SLATE_MUTED,
            ),
            Self::Sky => (
                Color32::from_rgb(0x0C, 0x2D, 0x48),
                Color32::from_rgb(0x02, 0x84, 0xC7),
                COLOR_SKY_SOFT,
            ),
            Self::Emerald => (
                Color32::from_rgb(0x0B, 0x2E, 0x1E),
                Color32::from_rgb(0x16, 0xA3, 0x4A),
                Color32::from_rgb(0x86, 0xEF, 0xAC),
            ),
            Self::Amber => (
                Color32::from_rgb(0x33, 0x22, 0x0A),
                Color32::from_rgb(0xD9, 0x77, 0x06),
                Color32::from_rgb(0xFC, 0xD3, 0x4D),
            ),
            Self::Rose => (
                Color32::from_rgb(0x36, 0x13, 0x18),
                Color32::from_rgb(0xDC, 0x26, 0x26),
                Color32::from_rgb(0xFC, 0xA5, 0xA5),
            ),
            Self::Purple => (
                Color32::from_rgb(0x27, 0x16, 0x3D),
                Color32::from_rgb(0x7C, 0x3A, 0xED),
                Color32::from_rgb(0xD8, 0xB4, 0xFE),
            ),
        }
    }
}

/// Human-readable UI scale dropdown labels.
pub fn ui_scale_options() -> &'static [&'static str] {
    &[
        UI_SCALE_LABEL_075,
        UI_SCALE_LABEL_085,
        UI_SCALE_LABEL_090,
        UI_SCALE_LABEL_100,
        UI_SCALE_LABEL_115,
        UI_SCALE_LABEL_125,
        UI_SCALE_LABEL_150,
        UI_SCALE_LABEL_AUTO,
    ]
}

/// Normalizes a UI scale mode string to canonical form (`"0.75"`..`"1.5"` or `"auto"`).
pub fn normalize_ui_scale(mode: &str) -> &'static str {
    match mode.trim().to_ascii_lowercase().as_str() {
        "0.75" | "75%" => UI_SCALE_075,
        "0.85" | "85%" => UI_SCALE_085,
        "0.9" | "0.90" | "90%" => UI_SCALE_090,
        "1.0" | "1" | "100%" => UI_SCALE_100,
        "1.15" | "115%" => UI_SCALE_115,
        "1.25" | "125%" => UI_SCALE_125,
        "1.5" | "1.50" | "150%" => UI_SCALE_150,
        "auto" => UI_SCALE_AUTO,
        _ => UI_SCALE_100,
    }
}

/// Maps a persisted config UI scale mode to its dropdown display label.
pub fn format_ui_scale_label(mode: &str) -> &'static str {
    match normalize_ui_scale(mode) {
        UI_SCALE_075 => UI_SCALE_LABEL_075,
        UI_SCALE_085 => UI_SCALE_LABEL_085,
        UI_SCALE_090 => UI_SCALE_LABEL_090,
        UI_SCALE_115 => UI_SCALE_LABEL_115,
        UI_SCALE_125 => UI_SCALE_LABEL_125,
        UI_SCALE_150 => UI_SCALE_LABEL_150,
        UI_SCALE_AUTO => UI_SCALE_LABEL_AUTO,
        _ => UI_SCALE_LABEL_100,
    }
}

/// Maps a dropdown label back to its persisted config UI scale mode.
pub fn parse_ui_scale_label(label: &str) -> &'static str {
    match label.trim() {
        UI_SCALE_LABEL_075 => UI_SCALE_075,
        UI_SCALE_LABEL_085 => UI_SCALE_085,
        UI_SCALE_LABEL_090 => UI_SCALE_090,
        UI_SCALE_LABEL_115 => UI_SCALE_115,
        UI_SCALE_LABEL_125 => UI_SCALE_125,
        UI_SCALE_LABEL_150 => UI_SCALE_150,
        UI_SCALE_LABEL_AUTO => UI_SCALE_AUTO,
        _ => UI_SCALE_100,
    }
}

/// Converts a normalized UI scale mode into an `egui` zoom factor (`None` for `"auto"`).
pub fn ui_scale_zoom_factor(mode: &str) -> Option<f32> {
    match normalize_ui_scale(mode) {
        UI_SCALE_075 => Some(0.75),
        UI_SCALE_085 => Some(0.85),
        UI_SCALE_090 => Some(0.90),
        UI_SCALE_100 => Some(1.0),
        UI_SCALE_115 => Some(1.15),
        UI_SCALE_125 => Some(1.25),
        UI_SCALE_150 => Some(1.50),
        UI_SCALE_AUTO => None,
        _ => Some(1.0),
    }
}

/// Applies the live UI scale zoom factor to the `egui::Context`.
pub fn apply_ui_scale(ctx: &Context, scale_mode: &str) {
    let zoom = ui_scale_zoom_factor(scale_mode).unwrap_or(1.0);
    ctx.set_zoom_factor(zoom);
}

/// Returns the brand accent color for a streaming platform identifier.
pub fn platform_color(platform: &str) -> Color32 {
    match platform.trim().to_ascii_lowercase().as_str() {
        "twitch" => COLOR_PLATFORM_TWITCH,
        "youtube" | "yt" => COLOR_PLATFORM_YOUTUBE,
        "kick" => COLOR_PLATFORM_KICK,
        "tiktok" => COLOR_PLATFORM_TIKTOK,
        _ => COLOR_SKY_BLUE,
    }
}

/// Returns a short display label for a streaming platform identifier.
pub fn platform_display_name(platform: &str) -> &'static str {
    match platform.trim().to_ascii_lowercase().as_str() {
        "twitch" => "Twitch",
        "youtube" | "yt" => "YouTube",
        "kick" => "Kick",
        "tiktok" => "TikTok",
        _ => "Other",
    }
}

/// Returns the canonical status dot color for a connection status string.
pub fn status_dot_color(status: &str) -> Color32 {
    match status.trim().to_ascii_lowercase().as_str() {
        "green" | "connected" | "live" | "ready" | "running" => COLOR_SUCCESS_GREEN,
        "yellow" | "connecting" | "waiting" | "needs_config" | "reconnecting" | "starting" => {
            COLOR_WARNING_AMBER
        }
        "red" | "disconnected" | "error" | "failed" => COLOR_DANGER_RED,
        _ => COLOR_STATUS_GRAY,
    }
}

/// Returns the model family color used in stacked VRAM/RAM hardware impact bars.
pub fn model_family_color(family_id: &str) -> Color32 {
    match family_id {
        "base" => Color32::from_rgb(0x47, 0x55, 0x69),
        MODEL_SUPERTONIC => Color32::from_rgb(0x02, 0x84, 0xC7),
        MODEL_KOKORO => Color32::from_rgb(0x10, 0xB9, 0x81),
        MODEL_KOKORO_INTL => Color32::from_rgb(0x63, 0x66, 0xF1),
        MODEL_KITTEN_MINI => Color32::from_rgb(0xD9, 0x77, 0x06),
        MODEL_KITTEN_NANO => Color32::from_rgb(0x93, 0x33, 0xEA),
        MODEL_PIPER => Color32::from_rgb(0xE1, 0x1D, 0x48),
        "custom_blend" => Color32::from_rgb(0xA8, 0x55, 0xF7),
        _ => COLOR_SKY_BLUE,
    }
}

/// Builds the full Obsidian Slate `egui::Visuals`.
pub fn obsidian_visuals() -> Visuals {
    let mut v = Visuals::dark();
    v.panel_fill = COLOR_OBSIDIAN_SLATE;
    v.window_fill = COLOR_SLATE_SURFACE;
    v.faint_bg_color = COLOR_SUBGROUP_SURFACE;
    v.extreme_bg_color = COLOR_INPUT_WELL;
    v.override_text_color = Some(COLOR_CHROME_WHITE);
    v.hyperlink_color = COLOR_SKY_BLUE;
    v.warn_fg_color = COLOR_WARNING_AMBER;
    v.error_fg_color = COLOR_DANGER_RED;
    v.window_corner_radius = CornerRadius::same(10);
    v.menu_corner_radius = CornerRadius::same(8);
    v.window_stroke = Stroke::new(1.0, COLOR_CARD_BORDER);
    v.selection.bg_fill = COLOR_SKY_BLUE_DIM;
    v.selection.stroke = Stroke::new(1.0, COLOR_SKY_BLUE);
    v.text_cursor.stroke = Stroke::new(2.0, COLOR_SKY_BLUE);

    let r = CornerRadius::same(6);

    v.widgets.noninteractive.bg_fill = COLOR_CARD_SURFACE;
    v.widgets.noninteractive.weak_bg_fill = COLOR_OBSIDIAN_SLATE;
    v.widgets.noninteractive.bg_stroke = Stroke::new(1.0, COLOR_SLATE_BORDER);
    v.widgets.noninteractive.fg_stroke = Stroke::new(1.0, COLOR_SLATE_MUTED);
    v.widgets.noninteractive.corner_radius = r;

    v.widgets.inactive.bg_fill = COLOR_BUTTON_SURFACE;
    v.widgets.inactive.weak_bg_fill = COLOR_BUTTON_SURFACE;
    v.widgets.inactive.bg_stroke = Stroke::new(1.0, COLOR_INPUT_BORDER);
    v.widgets.inactive.fg_stroke = Stroke::new(1.0, COLOR_CHROME_WHITE);
    v.widgets.inactive.corner_radius = r;

    v.widgets.hovered.bg_fill = COLOR_HOVER_SURFACE;
    v.widgets.hovered.weak_bg_fill = COLOR_HOVER_SURFACE;
    v.widgets.hovered.bg_stroke = Stroke::new(1.0, COLOR_SKY_BLUE);
    v.widgets.hovered.fg_stroke = Stroke::new(1.0, COLOR_CHROME_WHITE);
    v.widgets.hovered.corner_radius = r;

    v.widgets.active.bg_fill = COLOR_SKY_BLUE_DIM;
    v.widgets.active.weak_bg_fill = COLOR_SKY_BLUE_DIM;
    v.widgets.active.bg_stroke = Stroke::new(1.5, COLOR_SKY_BLUE);
    v.widgets.active.fg_stroke = Stroke::new(1.0, COLOR_CHROME_WHITE);
    v.widgets.active.corner_radius = r;

    v.widgets.open.bg_fill = COLOR_SLATE_SURFACE;
    v.widgets.open.weak_bg_fill = COLOR_SLATE_SURFACE;
    v.widgets.open.bg_stroke = Stroke::new(1.0, COLOR_SKY_BLUE);
    v.widgets.open.fg_stroke = Stroke::new(1.0, COLOR_CHROME_WHITE);
    v.widgets.open.corner_radius = r;

    v
}

/// Loads and installs the native Obsidian Slate font stack (Segoe UI, Consolas, Segoe UI
/// Symbol, Yu Gothic CJK, with DejaVu Sans fallback) into `ctx`.
///
/// Font files are read once and cached process-wide; registration is guarded per `Context`.
/// Skipped inside unit tests so tests remain OS-independent and fast.
pub fn install_obsidian_fonts(ctx: &Context) {
    if cfg!(test) {
        return;
    }
    let marker = egui::Id::unique("tc_obsidian_fonts_installed");
    let already = ctx.data(|d| d.get_temp::<bool>(marker).unwrap_or(false));
    if already {
        return;
    }

    struct CachedFonts {
        primary_prop: Option<(&'static str, Vec<u8>)>,
        mono: Option<(&'static str, Vec<u8>)>,
        symbol: Option<(&'static str, Vec<u8>)>,
        dejavu: Option<(&'static str, Vec<u8>)>,
        cjk: Option<(&'static str, Vec<u8>)>,
    }

    fn load_first(paths: &[&str]) -> Option<Vec<u8>> {
        for p in paths {
            if let Ok(bytes) = std::fs::read(p) {
                if !bytes.is_empty() {
                    return Some(bytes);
                }
            }
        }
        None
    }

    static FONTS: once_cell::sync::Lazy<CachedFonts> = once_cell::sync::Lazy::new(|| CachedFonts {
        primary_prop: load_first(&[
            r"C:\Windows\Fonts\segoeui.ttf",
            "/mnt/c/Windows/Fonts/segoeui.ttf",
        ])
        .map(|b| ("segoe_ui", b)),
        mono: load_first(&[
            r"C:\Windows\Fonts\consola.ttf",
            "/mnt/c/Windows/Fonts/consola.ttf",
            "/usr/share/fonts/truetype/noto/NotoMono-Regular.ttf",
        ])
        .map(|b| ("consolas", b)),
        symbol: load_first(&[
            r"C:\Windows\Fonts\seguisym.ttf",
            "/mnt/c/Windows/Fonts/seguisym.ttf",
        ])
        .map(|b| ("segoe_symbol", b)),
        dejavu: load_first(&["/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"])
            .map(|b| ("dejavu_sans", b)),
        cjk: load_first(&[
            r"C:\Windows\Fonts\YuGothM.ttc",
            "/mnt/c/Windows/Fonts/YuGothM.ttc",
        ])
        .map(|b| ("yu_gothic", b)),
    });

    let mut defs = egui::FontDefinitions::default();
    let mut added = false;

    if let Some((name, bytes)) = &FONTS.primary_prop {
        defs.font_data.insert(
            (*name).to_string(),
            std::sync::Arc::new(egui::FontData::from_owned(bytes.clone())),
        );
        defs.families
            .entry(egui::FontFamily::Proportional)
            .or_default()
            .insert(0, (*name).to_string());
        added = true;
    }

    if let Some((name, bytes)) = &FONTS.mono {
        defs.font_data.insert(
            (*name).to_string(),
            std::sync::Arc::new(egui::FontData::from_owned(bytes.clone())),
        );
        defs.families
            .entry(egui::FontFamily::Monospace)
            .or_default()
            .insert(0, (*name).to_string());
        added = true;
    }

    if let Some((name, bytes)) = &FONTS.symbol {
        defs.font_data.insert(
            (*name).to_string(),
            std::sync::Arc::new(egui::FontData::from_owned(bytes.clone())),
        );
        defs.families
            .entry(egui::FontFamily::Proportional)
            .or_default()
            .push((*name).to_string());
        defs.families
            .entry(egui::FontFamily::Monospace)
            .or_default()
            .push((*name).to_string());
        added = true;
    }

    if let Some((name, bytes)) = &FONTS.dejavu {
        defs.font_data.insert(
            (*name).to_string(),
            std::sync::Arc::new(egui::FontData::from_owned(bytes.clone())),
        );
        let prop = defs
            .families
            .entry(egui::FontFamily::Proportional)
            .or_default();
        if FONTS.primary_prop.is_none() {
            prop.insert(0, (*name).to_string());
        } else {
            prop.push((*name).to_string());
        }
        defs.families
            .entry(egui::FontFamily::Monospace)
            .or_default()
            .push((*name).to_string());
        added = true;
    }

    if let Some((name, bytes)) = &FONTS.cjk {
        defs.font_data.insert(
            (*name).to_string(),
            std::sync::Arc::new(egui::FontData::from_owned(bytes.clone())),
        );
        defs.families
            .entry(egui::FontFamily::Proportional)
            .or_default()
            .push((*name).to_string());
        defs.families
            .entry(egui::FontFamily::Monospace)
            .or_default()
            .push((*name).to_string());
        added = true;
    }

    if added {
        ctx.set_fonts(defs);
    }
    ctx.data_mut(|d| d.insert_temp(marker, true));
}

/// Applies the Obsidian Slate theme, typography scale, and comfortable spacing to `ctx`.
pub fn apply_obsidian_theme(ctx: &Context) {
    install_obsidian_fonts(ctx);
    let mut style = Style {
        visuals: obsidian_visuals(),
        ..Style::default()
    };

    style.spacing.item_spacing = egui::vec2(8.0, 6.0);
    style.spacing.button_padding = egui::vec2(10.0, 5.0);
    style.spacing.window_margin = Margin::same(12);
    style.spacing.indent = 16.0;
    style.spacing.interact_size = egui::vec2(40.0, 26.0);
    style.spacing.scroll.bar_width = 6.0;
    style.spacing.scroll.bar_inner_margin = 2.0;
    style.spacing.scroll.bar_outer_margin = 2.0;
    style.spacing.scroll.foreground_color = false;
    style.spacing.scroll.floating = true;

    style.text_styles = [
        (TextStyle::Heading, FontId::proportional(19.0)),
        (TextStyle::Body, FontId::proportional(13.5)),
        (TextStyle::Monospace, FontId::monospace(12.5)),
        (TextStyle::Button, FontId::proportional(13.0)),
        (TextStyle::Small, FontId::proportional(11.5)),
    ]
    .into();

    ctx.set_theme(egui::Theme::Dark);
    ctx.set_style_of(egui::Theme::Dark, style);
}

/// Parses a `#RRGGBB` or `#RRGGBBAA` hex color string into `Color32`.
pub fn parse_hex_color(raw: &str) -> Option<Color32> {
    let s = raw.trim().trim_start_matches('#');
    match s.len() {
        6 => {
            let r = u8::from_str_radix(&s[0..2], 16).ok()?;
            let g = u8::from_str_radix(&s[2..4], 16).ok()?;
            let b = u8::from_str_radix(&s[4..6], 16).ok()?;
            Some(Color32::from_rgb(r, g, b))
        }
        8 => {
            let r = u8::from_str_radix(&s[0..2], 16).ok()?;
            let g = u8::from_str_radix(&s[2..4], 16).ok()?;
            let b = u8::from_str_radix(&s[4..6], 16).ok()?;
            let a = u8::from_str_radix(&s[6..8], 16).ok()?;
            Some(Color32::from_rgba_unmultiplied(r, g, b, a))
        }
        _ => None,
    }
}

/// Formats a `Color32` as uppercase `#RRGGBB` (or `#RRGGBBAA` if alpha < 255).
pub fn format_hex_color(c: Color32) -> String {
    if c.a() == 255 {
        format!("#{:02X}{:02X}{:02X}", c.r(), c.g(), c.b())
    } else {
        format!("#{:02X}{:02X}{:02X}{:02X}", c.r(), c.g(), c.b(), c.a())
    }
}

fn srgb_channel_to_linear(v: u8) -> f32 {
    let x = v as f32 / 255.0;
    if x <= 0.04045 {
        x / 12.92
    } else {
        ((x + 0.055) / 1.055).powf(2.4)
    }
}

/// Computes WCAG relative luminance `[0.0, 1.0]` for an sRGB `Color32`.
pub fn relative_luminance(c: Color32) -> f32 {
    0.2126 * srgb_channel_to_linear(c.r())
        + 0.7152 * srgb_channel_to_linear(c.g())
        + 0.0722 * srgb_channel_to_linear(c.b())
}

fn blend_color32(base: Color32, accent: Color32, t: f32) -> Color32 {
    let t = t.clamp(0.0, 1.0);
    let lerp = |a: u8, b: u8| ((a as f32) + ((b as f32) - (a as f32)) * t).round() as u8;
    Color32::from_rgba_unmultiplied(
        lerp(base.r(), accent.r()),
        lerp(base.g(), accent.g()),
        lerp(base.b(), accent.b()),
        lerp(base.a(), accent.a()),
    )
}

/// Lifts overly dark colors toward Chrome White so usernames remain legible on Obsidian Slate.
/// Ported from Go `internal/ui/theme.go:ensureReadableOnDark`.
pub fn ensure_readable_on_dark(c: Color32) -> Color32 {
    let alpha = c.a();
    let opaque = Color32::from_rgb(c.r(), c.g(), c.b());
    if relative_luminance(opaque) >= 0.22 {
        return c;
    }
    for step in 1..=12 {
        let lifted = blend_color32(opaque, COLOR_CHROME_WHITE, step as f32 / 12.0);
        if relative_luminance(lifted) >= 0.22 {
            return Color32::from_rgba_unmultiplied(lifted.r(), lifted.g(), lifted.b(), alpha);
        }
    }
    Color32::from_rgba_unmultiplied(
        COLOR_CHROME_WHITE.r(),
        COLOR_CHROME_WHITE.g(),
        COLOR_CHROME_WHITE.b(),
        alpha,
    )
}

/// Returns dark Obsidian Slate text when placed over a bright row background (e.g. solid event
/// colors like `#34D399` or `#F59E0B`), otherwise returns `preferred_dark_bg_fg`.
pub fn readable_fg_for_bg(bg: Color32, preferred_dark_bg_fg: Color32) -> Color32 {
    if relative_luminance(bg) >= 0.36 {
        COLOR_OBSIDIAN_SLATE
    } else {
        preferred_dark_bg_fg
    }
}
