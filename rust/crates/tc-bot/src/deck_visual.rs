//! External Deck tile visuals and SVG renderer for TownCrier Bot Actions.
//!
//! Ported from Go `internal/bot/deck_visual.go`.

use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use base64::Engine as _;
use serde::{Deserialize, Serialize};
use tc_config::BotActionDef;

/// Default Electric Sky Blue accent for Bot Action tiles.
pub const DEFAULT_BOT_DECK_COLOR: &str = "#38BDF8";
/// Default Obsidian Slate background for Bot Action tiles.
pub const DEFAULT_BOT_DECK_BG: &str = "#0F172A";
/// Default TownCrier megaphone mark on deck tiles.
pub const DEFAULT_BOT_DECK_ICON: &str = "towncrier";

/// Live deck tile appearance for a TownCrier Bot Action.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ActionVisual {
    pub title: String,
    pub subtitle: String,
    pub color: String,
    pub background_color: String,
    pub image: String,
    pub icon: String,
    pub state: i32,
    pub has_progress: bool,
    pub progress_percent: i32,
    pub feedback_value: String,
}

/// Maps a deck icon preset key to a canonical supported identifier.
pub fn normalize_deck_icon(icon: &str) -> &'static str {
    match icon.trim().to_ascii_lowercase().as_str() {
        "" | "towncrier" | "logo" | "megaphone" => DEFAULT_BOT_DECK_ICON,
        "bolt" | "bot" | "lightning" => "bolt",
        "mic" | "microphone" => "mic",
        "mic_off" | "mic-off" | "micoff" | "mic_muted" => "mic_off",
        "volume" | "speaker" | "audio" => "volume",
        "volume_off" | "volume-off" | "mute" | "muted" => "volume_off",
        "eye" | "show" | "visible" => "eye",
        "eye_off" | "eye-off" | "hide" | "hidden" => "eye_off",
        "broadcast" | "live" | "stream" => "broadcast",
        "record" | "rec" => "record",
        "alert" | "warning" | "warn" => "alert",
        "check" | "ok" | "success" => "check",
        "play" => "play",
        "pause" => "pause",
        _ => DEFAULT_BOT_DECK_ICON,
    }
}

/// Computes the resting deck tile appearance for `act` from its optional
/// `deck_visual` overrides and TownCrier logo defaults.
pub fn default_bot_action_visual(act: &BotActionDef) -> ActionVisual {
    let mut title = act.name.trim().to_string();
    if title.is_empty() {
        title = act.id.trim().to_string();
    }
    let mut subtitle = String::new();
    let mut color = DEFAULT_BOT_DECK_COLOR.to_string();
    let mut bg = DEFAULT_BOT_DECK_BG.to_string();
    let mut icon = DEFAULT_BOT_DECK_ICON.to_string();
    let mut state = 0;

    if let Some(dv) = act.deck_visual.as_ref() {
        if !dv.title.trim().is_empty() {
            title = dv.title.trim().to_string();
        }
        if !dv.subtitle.trim().is_empty() {
            subtitle = dv.subtitle.trim().to_string();
        }
        let c = sanitize_hex_color(&dv.color, "");
        if !c.is_empty() {
            color = c;
        }
        let b = sanitize_hex_color(&dv.background_color, "");
        if !b.is_empty() {
            bg = b;
        }
        if !dv.icon.trim().is_empty() {
            icon = normalize_deck_icon(&dv.icon).to_string();
        }
        if dv.state != 0 {
            state = dv.state;
        }
    }

    let fb = if subtitle.is_empty() {
        title.clone()
    } else {
        subtitle.clone()
    };

    ActionVisual {
        image: render_bot_deck_tile_svg(&icon, &color, &bg, &title, &subtitle, state),
        title,
        subtitle,
        color,
        background_color: bg,
        icon,
        state,
        has_progress: false,
        progress_percent: 0,
        feedback_value: fb,
    }
}

pub(crate) fn sanitize_hex_color(raw: &str, fallback: &str) -> String {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return fallback.to_string();
    }
    let hex_part = trimmed.strip_prefix('#').unwrap_or(trimmed);
    if is_hex_digits(hex_part) && matches!(hex_part.len(), 3 | 6 | 8) {
        return format!("#{}", hex_part.to_ascii_uppercase());
    }
    fallback.to_string()
}

fn is_hex_digits(s: &str) -> bool {
    !s.is_empty() && s.bytes().all(|b| b.is_ascii_hexdigit())
}

fn truncate_deck_label(s: &str, max_chars: usize) -> String {
    let trimmed = s.trim();
    if max_chars == 0 || trimmed.is_empty() {
        return String::new();
    }
    let count = trimmed.chars().count();
    if count <= max_chars {
        return trimmed.to_string();
    }
    if max_chars <= 1 {
        return "…".to_string();
    }
    let prefix: String = trimmed.chars().take(max_chars - 1).collect();
    format!("{prefix}…")
}

fn escape_xml(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for ch in s.chars() {
        match ch {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&#34;"),
            '\'' => out.push_str("&#39;"),
            _ => out.push(ch),
        }
    }
    out
}

/// Renders a 144x144 Obsidian Slate SVG tile encoded as a base64 data URI.
/// All rounded rects explicitly set both `rx` and `ry` so oksvg rasterizers preserve corner curves.
pub fn render_bot_deck_tile_svg(
    icon: &str,
    color: &str,
    bg_color: &str,
    title: &str,
    subtitle: &str,
    state: i32,
) -> String {
    let accent = sanitize_hex_color(color, DEFAULT_BOT_DECK_COLOR);
    let bg = sanitize_hex_color(bg_color, DEFAULT_BOT_DECK_BG);
    let norm_icon = normalize_deck_icon(icon);

    let fg_accent = if accent.eq_ignore_ascii_case(&bg) {
        "#F8FAFC"
    } else {
        accent.as_str()
    };

    let safe_title = escape_xml(&truncate_deck_label(title, 14));
    let safe_sub = escape_xml(&truncate_deck_label(subtitle, 16));

    let icon_markup = render_deck_icon_markup(norm_icon, fg_accent);
    let border_elem = if state != 0 {
        format!(
            r#"<rect x="4" y="4" width="136" height="136" rx="12" ry="12" fill="none" stroke="{fg_accent}" stroke-width="5"/>"#
        )
    } else if bg.eq_ignore_ascii_case(DEFAULT_BOT_DECK_BG)
        && !accent.eq_ignore_ascii_case(DEFAULT_BOT_DECK_COLOR)
    {
        format!(
            r#"<rect x="4" y="4" width="136" height="136" rx="12" ry="12" fill="none" stroke="{fg_accent}" stroke-width="3"/>"#
        )
    } else {
        String::new()
    };

    let sub_elem = if safe_sub.is_empty() {
        String::new()
    } else {
        format!(
            r#"<text x="72" y="125" text-anchor="middle" font-family="sans-serif" font-size="12" font-weight="700" fill="{fg_accent}">{safe_sub}</text>"#
        )
    };
    let title_y = if safe_sub.is_empty() { "114" } else { "106" };

    let svg = format!(
        r##"<svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144"><rect width="144" height="144" rx="14" ry="14" fill="{bg}"/>{border_elem}{icon_markup}<text x="72" y="{title_y}" text-anchor="middle" font-family="sans-serif" font-size="14" font-weight="700" fill="#F8FAFC">{safe_title}</text>{sub_elem}</svg>"##
    );
    format!(
        "data:image/svg+xml;base64,{}",
        BASE64_STANDARD.encode(svg.as_bytes())
    )
}

fn render_deck_icon_markup(icon: &str, accent: &str) -> String {
    match icon {
        "bolt" => {
            format!(r#"<polygon points="78,22 50,56 70,56 64,82 94,46 74,46" fill="{accent}"/>"#)
        }
        "mic" => format!(
            r#"<rect x="61" y="24" width="22" height="36" rx="11" ry="11" fill="none" stroke="{accent}" stroke-width="4"/><path d="M51,48 A21,21 0 0 0 93,48" fill="none" stroke="{accent}" stroke-width="4" stroke-linecap="round"/><line x1="72" y1="69" x2="72" y2="82" stroke="{accent}" stroke-width="4" stroke-linecap="round"/><line x1="58" y1="82" x2="86" y2="82" stroke="{accent}" stroke-width="4" stroke-linecap="round"/>"#
        ),
        "mic_off" => format!(
            r#"<rect x="61" y="24" width="22" height="36" rx="11" ry="11" fill="none" stroke="{accent}" stroke-width="4"/><path d="M51,48 A21,21 0 0 0 93,48" fill="none" stroke="{accent}" stroke-width="4" stroke-linecap="round"/><line x1="72" y1="69" x2="72" y2="82" stroke="{accent}" stroke-width="4" stroke-linecap="round"/><line x1="58" y1="82" x2="86" y2="82" stroke="{accent}" stroke-width="4" stroke-linecap="round"/><line x1="48" y1="26" x2="96" y2="76" stroke="{accent}" stroke-width="5" stroke-linecap="round"/>"#
        ),
        "volume" => format!(
            r##"<polygon points="40,42 54,42 70,26 70,70 54,54 40,54" fill="#F8FAFC"/><path d="M80,37 Q90,48 80,59" fill="none" stroke="{accent}" stroke-width="4" stroke-linecap="round"/><path d="M90,29 Q104,48 90,67" fill="none" stroke="{accent}" stroke-width="4" stroke-linecap="round"/>"##
        ),
        "volume_off" => format!(
            r##"<polygon points="40,42 54,42 70,26 70,70 54,54 40,54" fill="#F8FAFC"/><line x1="82" y1="38" x2="100" y2="58" stroke="{accent}" stroke-width="5" stroke-linecap="round"/><line x1="100" y1="38" x2="82" y2="58" stroke="{accent}" stroke-width="5" stroke-linecap="round"/>"##
        ),
        "eye" => format!(
            r##"<path d="M36,50 Q72,22 108,50 Q72,78 36,50 Z" fill="none" stroke="{accent}" stroke-width="4" stroke-linejoin="round"/><circle cx="72" cy="50" r="9" fill="#F8FAFC"/>"##
        ),
        "eye_off" => format!(
            r#"<path d="M36,50 Q72,22 108,50 Q72,78 36,50 Z" fill="none" stroke="{accent}" stroke-width="4" stroke-linejoin="round"/><circle cx="72" cy="50" r="8" fill="none" stroke="{accent}" stroke-width="3"/><line x1="44" y1="26" x2="100" y2="74" stroke="{accent}" stroke-width="5" stroke-linecap="round"/>"#
        ),
        "broadcast" => format!(
            r##"<circle cx="72" cy="50" r="8" fill="{accent}"/><path d="M55,34 Q44,50 55,66" fill="none" stroke="{accent}" stroke-width="4" stroke-linecap="round"/><path d="M89,34 Q100,50 89,66" fill="none" stroke="{accent}" stroke-width="4" stroke-linecap="round"/><path d="M44,24 Q28,50 44,76" fill="none" stroke="#F8FAFC" stroke-width="4" stroke-linecap="round"/><path d="M100,24 Q116,50 100,76" fill="none" stroke="#F8FAFC" stroke-width="4" stroke-linecap="round"/>"##
        ),
        "record" => format!(
            r##"<circle cx="72" cy="50" r="24" fill="none" stroke="#F8FAFC" stroke-width="4"/><circle cx="72" cy="50" r="13" fill="{accent}"/>"##
        ),
        "alert" => format!(
            r##"<polygon points="72,22 104,76 40,76" fill="none" stroke="{accent}" stroke-width="4" stroke-linejoin="round"/><line x1="72" y1="38" x2="72" y2="56" stroke="#F8FAFC" stroke-width="4" stroke-linecap="round"/><circle cx="72" cy="66" r="3" fill="#F8FAFC"/>"##
        ),
        "check" => format!(
            r##"<circle cx="72" cy="50" r="24" fill="none" stroke="{accent}" stroke-width="4"/><polyline points="59,51 68,60 87,40" fill="none" stroke="#F8FAFC" stroke-width="4.5" stroke-linecap="round" stroke-linejoin="round"/>"##
        ),
        "play" => format!(r#"<polygon points="56,28 98,50 56,72" fill="{accent}"/>"#),
        "pause" => format!(
            r#"<rect x="52" y="28" width="13" height="44" rx="4" ry="4" fill="{accent}"/><rect x="79" y="28" width="13" height="44" rx="4" ry="4" fill="{accent}"/>"#
        ),
        _ => format!(
            r##"<path d="M62,67 L67,66 L70,76 C71.5,79 76.5,77.5 76,74 L73,64 L78,63 L81,75 C83,82 68,85 65,77 Z" fill="#CBD5E1"/><polygon points="45,56 87,22 101,58 52,70" fill="#F8FAFC"/><polygon points="50,66 97,48 101,58 52,70" fill="#CBD5E1"/><polygon points="45,56 51,51 58,68 52,70" fill="{accent}"/><path d="M39,59 C37,60 36,62.5 38,65 L41,71.5 C42,74 45,74.5 47,73.5 L50,72 L43,57 Z" fill="{accent}"/><path d="M86,19 C82.5,19 83.3,28.4 87.6,39.6 C92.0,50.8 98.3,60 101.8,60 C105.2,60 104.4,50.8 100.1,39.6 C95.7,28.4 89.4,19 86,19 Z" fill="#0F172A" stroke="{accent}" stroke-width="3"/>"##
        ),
    }
}
