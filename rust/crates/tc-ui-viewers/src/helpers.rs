//! Pure helper functions, filter/sort enums, pitch/speed calculations, and viewer profile
//! formatting/validation utilities for `tc-ui-viewers`.

use std::cmp::Ordering;
use std::collections::BTreeMap;

use tc_chat::resolve_effective_speed;
use tc_config::{clamp_pitch_semitones, viewer_key, Config, ViewerAccount, ViewerConfig};
use tc_tts::voice_display_name;

/// Canonical ordered list of supported streaming platform identifiers.
pub const SUPPORTED_PLATFORMS: &[&str] = &["twitch", "youtube", "kick", "tiktok"];

/// Minimum explicit per-viewer speed multiplier (when not inheriting `0.0`).
pub const MIN_VIEWER_SPEED: f32 = 0.5;
/// Maximum explicit per-viewer speed multiplier.
pub const MAX_VIEWER_SPEED: f32 = 2.0;

/// Filter pill selection for the viewers list toolbar.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum ViewerFilter {
    #[default]
    All,
    CustomVoice,
    Ignored,
    Allowed,
}

impl ViewerFilter {
    pub const ALL: &'static [Self] = &[Self::All, Self::CustomVoice, Self::Ignored, Self::Allowed];

    pub fn label(self) -> &'static str {
        match self {
            Self::All => "All",
            Self::CustomVoice => "Custom Voice",
            Self::Ignored => "Ignored",
            Self::Allowed => "Allowed/VIP",
        }
    }
}

/// Sort selector for the viewers list toolbar.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum ViewerSort {
    #[default]
    Name,
    Platform,
    Voice,
}

impl ViewerSort {
    pub const ALL: &'static [Self] = &[Self::Name, Self::Platform, Self::Voice];

    pub fn label(self) -> &'static str {
        match self {
            Self::Name => "Name",
            Self::Platform => "Platform",
            Self::Voice => "Voice",
        }
    }
}

/// Summary statistics displayed in the top KPI row and filter pill counts.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct ViewerStats {
    pub total: usize,
    pub custom_voice: usize,
    pub ignored: usize,
    pub allowed: usize,
}

/// Computes aggregate counts across all configured viewer overrides.
pub fn compute_viewer_stats(viewers: &BTreeMap<String, ViewerConfig>) -> ViewerStats {
    let mut stats = ViewerStats {
        total: viewers.len(),
        ..ViewerStats::default()
    };
    for vc in viewers.values() {
        if has_custom_voice(vc) {
            stats.custom_voice += 1;
        }
        if vc.ignored {
            stats.ignored += 1;
        }
        if vc.allowed {
            stats.allowed += 1;
        }
    }
    stats
}

/// Returns `true` when the viewer profile specifies a non-empty custom voice override.
pub fn has_custom_voice(vc: &ViewerConfig) -> bool {
    !vc.voice.trim().is_empty()
}

/// Normalizes a viewer speed input: non-finite or `<= 0.0` becomes `0.0` (inherit base),
/// while positive values are clamped to `[0.5, 2.0]`.
pub fn normalize_viewer_speed(speed: f32) -> f32 {
    if !speed.is_finite() || speed <= 0.0 {
        0.0
    } else {
        speed.clamp(MIN_VIEWER_SPEED, MAX_VIEWER_SPEED)
    }
}

/// Combines platform/global base pitch and viewer pitch offset additively, clamped to
/// `[-12.0, +12.0]` semitones (matches Go `chat.ResolveEffectivePitch`).
pub fn resolve_effective_pitch(base_pitch: f32, viewer_offset: f32) -> f32 {
    clamp_pitch_semitones(clamp_pitch_semitones(base_pitch) + clamp_pitch_semitones(viewer_offset))
}

/// Formats a pitch shift in semitones with explicit sign and one decimal place,
/// e.g. `"+2.0 st"`, `"-3.5 st"`, or `"0.0 st"`.
pub fn format_pitch_semitones(st: f32) -> String {
    let clamped = clamp_pitch_semitones(st);
    if clamped == 0.0 {
        "0.0 st".to_string()
    } else {
        // Round to nearest 0.1 st to avoid displaying "-0.0 st"
        let rounded = (clamped * 10.0).round() / 10.0;
        if rounded == 0.0 {
            "0.0 st".to_string()
        } else {
            format!("{rounded:+.1} st")
        }
    }
}

/// Formats all linked accounts and optional spoken nickname for a viewer profile.
/// Matches Go `formatViewerAccountsTitle` verbatim:
/// `[TWITCH] mrpoundsign  •  [YOUTUBE] @MrPoundSignYT (Spoken as: "Pound")`
pub fn format_viewer_accounts_title(vc: &ViewerConfig) -> String {
    let accs = vc.effective_accounts();
    let mut parts = Vec::with_capacity(accs.len());
    for acc in &accs {
        parts.push(format!("[{}] {}", acc.platform.to_uppercase(), acc.user_id));
    }
    let mut title = parts.join("  •  ");
    if title.is_empty() {
        title = format!("[{}] {}", vc.platform.to_uppercase(), vc.user_id);
    }
    if !vc.nickname.is_empty() {
        title.push_str(&format!(" (Spoken as: \"{}\")", vc.nickname));
    }
    title
}

/// Formats only the linked accounts portion (without nickname suffix) for compact row display.
pub fn format_viewer_accounts_compact(vc: &ViewerConfig) -> String {
    let accs = vc.effective_accounts();
    if accs.is_empty() {
        return format!("[{}] {}", vc.platform.to_uppercase(), vc.user_id);
    }
    accs.iter()
        .map(|acc| format!("[{}] {}", acc.platform.to_uppercase(), acc.user_id))
        .collect::<Vec<_>>()
        .join("  •  ")
}

/// Returns a human-friendly voice name with the trailing ` (voice_id)` stripped.
/// Returns `"Inherit Default"` when `voice_id` is blank.
pub fn clean_voice_display_name(voice_id: &str) -> String {
    let trimmed = voice_id.trim();
    if trimmed.is_empty() {
        return "Inherit Default".to_string();
    }
    let name = voice_display_name(trimmed);
    if let Some(open_idx) = name.rfind(" (") {
        if name.ends_with(')') && open_idx > 0 {
            return name[..open_idx].trim().to_string();
        }
    }
    name
}

/// Returns the effective primary platform for a viewer profile (lowercased).
pub fn primary_platform(vc: &ViewerConfig) -> String {
    let plat = vc.platform.trim().to_ascii_lowercase();
    if !plat.is_empty() {
        return plat;
    }
    vc.accounts
        .first()
        .map(|a| a.platform.trim().to_ascii_lowercase())
        .unwrap_or_default()
}

/// Returns the effective primary user ID/handle for sorting and display.
pub fn primary_user_id(vc: &ViewerConfig) -> String {
    let uid = vc.user_id.trim();
    if !uid.is_empty() {
        return uid.to_string();
    }
    vc.accounts
        .first()
        .map(|a| a.user_id.trim().to_string())
        .unwrap_or_default()
}

/// Resolves the effective base speed for a platform from `Config`.
pub fn effective_base_speed(cfg: &Config, platform: &str) -> f32 {
    let p = platform.trim().to_ascii_lowercase();
    if !p.is_empty() {
        let rules = cfg.effective_chat_rules(&p);
        if rules.speed > 0.0 {
            return rules.speed;
        }
    }
    if cfg.global_chat_rules.default_speed > 0.0 {
        cfg.global_chat_rules.default_speed
    } else {
        1.0
    }
}

/// Resolves the effective base pitch offset in semitones for a platform from `Config`.
pub fn effective_base_pitch(cfg: &Config, platform: &str) -> f32 {
    let p = platform.trim().to_ascii_lowercase();
    if !p.is_empty() {
        cfg.effective_chat_pitch(&p)
    } else {
        clamp_pitch_semitones(cfg.global_chat_rules.default_pitch)
    }
}

/// Computes the speed summary string for a viewer row (showing effective speed when base differs).
pub fn format_speed_summary(base_speed: f32, viewer_speed: f32) -> String {
    let mult = normalize_viewer_speed(viewer_speed);
    if mult == 0.0 {
        let eff = resolve_effective_speed(base_speed, 1.0);
        if (eff - 1.0).abs() >= 0.005 {
            format!("Inherit ({eff:.2}x)")
        } else {
            "Inherit (1.00x)".to_string()
        }
    } else {
        let eff = resolve_effective_speed(base_speed, mult);
        if (eff - mult).abs() >= 0.005 {
            format!("{mult:.2}x ({eff:.2}x eff)")
        } else {
            format!("{mult:.2}x")
        }
    }
}

/// Returns `true` if `vc` matches the active search query (case-insensitive across key,
/// user ID, nickname, and all linked platform accounts).
pub fn viewer_matches_query(key: &str, vc: &ViewerConfig, query: &str) -> bool {
    let q = query.trim().to_ascii_lowercase();
    if q.is_empty() {
        return true;
    }
    if key.to_ascii_lowercase().contains(&q)
        || vc.nickname.to_ascii_lowercase().contains(&q)
        || vc.user_id.to_ascii_lowercase().contains(&q)
        || vc.platform.to_ascii_lowercase().contains(&q)
        || vc.voice.to_ascii_lowercase().contains(&q)
    {
        return true;
    }
    for acc in vc.effective_accounts() {
        if acc.platform.to_ascii_lowercase().contains(&q)
            || acc.user_id.to_ascii_lowercase().contains(&q)
        {
            return true;
        }
    }
    false
}

/// Returns `true` if `vc` passes the active [`ViewerFilter`].
pub fn viewer_matches_filter(vc: &ViewerConfig, filter: ViewerFilter) -> bool {
    match filter {
        ViewerFilter::All => true,
        ViewerFilter::CustomVoice => has_custom_voice(vc),
        ViewerFilter::Ignored => vc.ignored,
        ViewerFilter::Allowed => vc.allowed,
    }
}

/// Sorts viewer map keys in place according to `sort`, breaking ties deterministically by key.
pub fn sort_viewer_keys(
    viewers: &BTreeMap<String, ViewerConfig>,
    keys: &mut [String],
    sort: ViewerSort,
) {
    keys.sort_by(|ka, kb| {
        let Some(va) = viewers.get(ka) else {
            return ka.cmp(kb);
        };
        let Some(vb) = viewers.get(kb) else {
            return ka.cmp(kb);
        };
        let ord = match sort {
            ViewerSort::Name => {
                let na = primary_user_id(va).to_ascii_lowercase();
                let nb = primary_user_id(vb).to_ascii_lowercase();
                na.cmp(&nb)
            }
            ViewerSort::Platform => {
                let pa = primary_platform(va);
                let pb = primary_platform(vb);
                pa.cmp(&pb).then_with(|| {
                    primary_user_id(va)
                        .to_ascii_lowercase()
                        .cmp(&primary_user_id(vb).to_ascii_lowercase())
                })
            }
            ViewerSort::Voice => {
                let voice_a = clean_voice_display_name(&va.voice).to_ascii_lowercase();
                let voice_b = clean_voice_display_name(&vb.voice).to_ascii_lowercase();
                let rank_a = if has_custom_voice(va) { 0 } else { 1 };
                let rank_b = if has_custom_voice(vb) { 0 } else { 1 };
                rank_a.cmp(&rank_b).then_with(|| voice_a.cmp(&voice_b))
            }
        };
        if ord == Ordering::Equal {
            ka.to_ascii_lowercase().cmp(&kb.to_ascii_lowercase())
        } else {
            ord
        }
    });
}

/// Normalizes a platform handle (trims whitespace and strips leading `@`).
pub fn normalize_account_handle(raw: &str) -> String {
    raw.trim().trim_start_matches('@').trim().to_string()
}

/// Deduplicates and normalizes linked platform accounts while preserving insertion order.
pub fn normalize_accounts(accounts: &[ViewerAccount]) -> Vec<ViewerAccount> {
    let mut out = Vec::with_capacity(accounts.len());
    for acc in accounts {
        let uid = normalize_account_handle(&acc.user_id);
        if uid.is_empty() {
            continue;
        }
        let plat = {
            let p = acc.platform.trim().to_ascii_lowercase();
            if p.is_empty() {
                "twitch".to_string()
            } else {
                p
            }
        };
        let exists = out
            .iter()
            .any(|a: &ViewerAccount| a.platform == plat && a.user_id.eq_ignore_ascii_case(&uid));
        if !exists {
            out.push(ViewerAccount {
                platform: plat,
                user_id: uid,
            });
        }
    }
    out
}

/// Validates and constructs a canonical `(viewer_key, ViewerConfig)` pair for persistence.
#[allow(clippy::too_many_arguments)]
pub fn build_viewer_profile(
    accounts: Vec<ViewerAccount>,
    voice_id: &str,
    speed: f32,
    pitch: f32,
    nickname: &str,
    ignored: bool,
    allowed: bool,
) -> Result<(String, ViewerConfig), String> {
    let clean_accounts = normalize_accounts(&accounts);
    if clean_accounts.is_empty() {
        return Err("At least one platform username or user ID is required.".to_string());
    }
    let primary = &clean_accounts[0];
    let key = viewer_key(&primary.platform, &primary.user_id);
    let vc = ViewerConfig {
        platform: primary.platform.clone(),
        user_id: primary.user_id.clone(),
        accounts: clean_accounts,
        voice: voice_id.trim().to_string(),
        speed: normalize_viewer_speed(speed),
        pitch: clamp_pitch_semitones(pitch),
        nickname: nickname.trim().to_string(),
        ignored,
        allowed,
    };
    Ok((key, vc))
}

/// Builds a compact additive pitch hint string comparing platform/global base pitch
/// and the viewer's offset.
pub fn format_effective_pitch_hint(base_pitch: f32, viewer_offset: f32) -> String {
    let base = clamp_pitch_semitones(base_pitch);
    let offset = clamp_pitch_semitones(viewer_offset);
    let eff = resolve_effective_pitch(base, offset);
    if base == 0.0 && offset == 0.0 {
        "Effective pitch: 0.0 st (inherits base pitch)".to_string()
    } else if base == 0.0 {
        format!(
            "Effective pitch: {} (base 0.0 st + viewer {})",
            format_pitch_semitones(eff),
            format_pitch_semitones(offset)
        )
    } else {
        format!(
            "Effective pitch: {} (base {} + viewer {}, clamped to ±12.0 st)",
            format_pitch_semitones(eff),
            format_pitch_semitones(base),
            format_pitch_semitones(offset)
        )
    }
}
