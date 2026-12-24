//! Deterministic pre-compiled auto-blend generation for unique chatter voice hashing.
//!
//! Ported from Go `pkg/tts/auto_blend.go`.

use std::collections::{BTreeMap, BTreeSet};

use once_cell::sync::Lazy;
use parking_lot::RwLock;
use tc_config::{normalize_auto_blend_count, normalize_custom_voice_blends, CustomVoiceBlend};

use crate::blend::{
    blend_prefix_for_family, canonical_blend_family, custom_voice_blends,
    extract_clean_voice_token, format_custom_blend_label, KOKORO_BLEND_PREFIX,
    SUPERTONIC_BLEND_PREFIX,
};
use crate::engine::KOKORO_VOICE_CATALOG;
use crate::presets::{
    ALL_MODEL_FAMILIES, KOKORO_INTL_VOICE_CATALOG, MODEL_KOKORO, MODEL_KOKORO_INTL,
    MODEL_SUPERTONIC, SUPERTONIC_VOICE_CATALOG,
};

/// Identifies internally generated pre-compiled auto-blended voices kept separate from
/// user-authored Voice Blender presets.
pub const AUTO_BLEND_SLUG_PREFIX: &str = "auto_";

#[derive(Default)]
struct AutoBlendRegistry {
    list: Vec<CustomVoiceBlend>,
    by_id: BTreeMap<String, CustomVoiceBlend>,
    by_label: BTreeMap<String, CustomVoiceBlend>,
}

static AUTO_BLENDS: Lazy<RwLock<AutoBlendRegistry>> =
    Lazy::new(|| RwLock::new(AutoBlendRegistry::default()));

/// Reports whether `voice_id` refers to a generated auto-blend voice.
pub fn is_auto_blend_voice_id(voice_id: &str) -> bool {
    let clean = extract_clean_voice_token(voice_id);
    clean.starts_with(&format!("{KOKORO_BLEND_PREFIX}{AUTO_BLEND_SLUG_PREFIX}"))
        || clean.starts_with(&format!(
            "{SUPERTONIC_BLEND_PREFIX}{AUTO_BLEND_SLUG_PREFIX}"
        ))
}

/// Reports whether `enabled_models` includes at least one blend-capable model family
/// (Kokoro, Kokoro International, or Supertonic).
pub fn has_blend_capable_model<S: AsRef<str>>(enabled_models: &[S]) -> bool {
    if enabled_models.is_empty() {
        return true;
    }
    enabled_models
        .iter()
        .any(|m| !canonical_blend_family(m.as_ref()).is_empty())
}

/// Updates the global in-memory auto-blend registry (without exposing entries in manual pickers).
pub fn set_auto_voice_blends(blends: &[CustomVoiceBlend]) {
    let norm = normalize_custom_voice_blends(blends);
    let mut by_id = BTreeMap::new();
    let mut by_label = BTreeMap::new();
    for b in &norm {
        let id = b.id.trim().to_ascii_lowercase();
        by_id.insert(id, b.clone());
        by_label.insert(format_custom_blend_label(b).to_ascii_lowercase(), b.clone());
    }
    let mut guard = AUTO_BLENDS.write();
    guard.list = norm;
    guard.by_id = by_id;
    guard.by_label = by_label;
}

/// Returns a copy of all currently registered auto-blend voices.
pub fn auto_voice_blends() -> Vec<CustomVoiceBlend> {
    AUTO_BLENDS.read().list.clone()
}

/// Resolves an auto-blend voice by canonical ID or formatted display label.
pub fn auto_voice_blend_by_id(voice_id_or_label: &str) -> Option<CustomVoiceBlend> {
    let s = voice_id_or_label.trim();
    if s.is_empty() {
        return None;
    }
    let lower = s.to_ascii_lowercase();
    let guard = AUTO_BLENDS.read();
    if let Some(b) = guard.by_id.get(&lower) {
        return Some(b.clone());
    }
    if let Some(b) = guard.by_label.get(&lower) {
        return Some(b.clone());
    }
    let extracted = extract_clean_voice_token(s);
    if !extracted.is_empty() {
        if let Some(b) = guard.by_id.get(&extracted) {
            return Some(b.clone());
        }
    }
    None
}

/// Returns canonical voice IDs for active auto-blends whose parent family is in `enabled_models`.
pub fn auto_voice_ids_for_models<S: AsRef<str>>(enabled_models: &[S]) -> Vec<String> {
    let enabled_fam: BTreeSet<&'static str> = if enabled_models.is_empty() {
        [MODEL_KOKORO].into_iter().collect()
    } else {
        enabled_models
            .iter()
            .map(|m| canonical_blend_family(m.as_ref()))
            .filter(|f| !f.is_empty())
            .collect()
    };
    if enabled_fam.is_empty() {
        return Vec::new();
    }
    AUTO_BLENDS
        .read()
        .list
        .iter()
        .filter(|b| enabled_fam.contains(canonical_blend_family(&b.family)))
        .map(|b| b.id.clone())
        .collect()
}

/// Returns the combined deduplicated list of manual custom blends and auto-blends compiled into engines.
pub fn all_engine_blends() -> Vec<CustomVoiceBlend> {
    let custom = custom_voice_blends();
    let auto = auto_voice_blends();
    if custom.is_empty() && auto.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::with_capacity(custom.len() + auto.len());
    let mut seen = BTreeSet::new();
    for b in custom.into_iter().chain(auto) {
        let k = b.id.trim().to_ascii_lowercase();
        if k.is_empty() || !seen.insert(k) {
            continue;
        }
        out.push(b);
    }
    out
}

/// Computes active auto-blend definitions, returning empty whenever `hash_enabled` is false or `count <= 0`.
pub fn effective_auto_blends<S1: AsRef<str>, S2: AsRef<str>>(
    enabled_models: &[S1],
    disabled_voices: &[S2],
    hash_enabled: bool,
    count: i32,
) -> Vec<CustomVoiceBlend> {
    if !hash_enabled || count <= 0 {
        return Vec::new();
    }
    generate_auto_blends(enabled_models, disabled_voices, count)
}

fn canonical_disabled_key(voice_id: &str) -> String {
    let id = voice_id.trim().to_ascii_lowercase();
    id.strip_prefix("kokoro:").unwrap_or(&id).to_string()
}

/// Infers `"f"`, `"m"`, or `""` from a base Kokoro/Supertonic voice ID.
pub fn base_voice_gender(voice_id: &str) -> &'static str {
    let mut id = voice_id.trim().to_ascii_lowercase();
    if let Some(after) = id.strip_prefix("supertonic:") {
        if after.starts_with('f') {
            return "f";
        }
        if after.starts_with('m') {
            return "m";
        }
        return "";
    }
    if let Some(rest) = id.strip_prefix("kokoro_intl:") {
        id = rest.to_string();
    }
    if let Some(rest) = id.strip_prefix("kokoro:") {
        id = rest.to_string();
    }
    if id == "af" {
        return "f";
    }
    let bytes = id.as_bytes();
    if bytes.len() >= 3 && bytes[2] == b'_' {
        return match bytes[1] {
            b'f' => "f",
            b'm' => "m",
            _ => "",
        };
    }
    ""
}

fn short_voice_display_name(voice_id: &str) -> String {
    let id = voice_id.trim().to_ascii_lowercase();
    for spec in ALL_MODEL_FAMILIES {
        for opt in spec.voices {
            if opt.id.eq_ignore_ascii_case(&id) {
                if let Some((head, _)) = opt.label.split_once(" — ") {
                    return head.trim().to_string();
                }
            }
        }
    }
    voice_id.to_string()
}

fn is_near_clone_kokoro_pair(a: &str, b: &str) -> bool {
    let strip = |s: &str| -> String {
        let s = s.to_ascii_lowercase();
        let s = s.strip_prefix("kokoro_intl:").unwrap_or(&s);
        s.strip_prefix("kokoro:").unwrap_or(s).to_string()
    };
    let mut ca = strip(a);
    let mut cb = strip(b);
    if ca > cb {
        std::mem::swap(&mut ca, &mut cb);
    }
    matches!(
        format!("{ca}+{cb}").as_str(),
        "ef_dora+pf_dora" | "em_alex+pm_alex" | "af_bella+af_heart"
    )
}

#[derive(Clone)]
struct BlendCandidatePair {
    voice_a: String,
    voice_b: String,
    weight_b: f32,
}

fn enumerate_same_gender_blend_pairs(voices: &[String]) -> Vec<BlendCandidatePair> {
    let n = voices.len();
    if n < 2 {
        return Vec::new();
    }
    let weights = [0.50f32, 0.35, 0.65];
    let mut primary = Vec::new();
    let mut secondary = Vec::new();
    let mut seen = BTreeSet::new();

    for w in weights {
        for gap in 1..n {
            for start in 0..n {
                let j = (start + gap) % n;
                if start == j {
                    continue;
                }
                let (mut a, mut b) = (voices[start].as_str(), voices[j].as_str());
                if a > b {
                    std::mem::swap(&mut a, &mut b);
                }
                let key = format!("{a}+{b}@{w:.2}");
                if !seen.insert(key) {
                    continue;
                }
                let pair = BlendCandidatePair {
                    voice_a: a.to_string(),
                    voice_b: b.to_string(),
                    weight_b: w,
                };
                if is_near_clone_kokoro_pair(a, b) {
                    secondary.push(pair);
                } else {
                    primary.push(pair);
                }
            }
        }
    }
    primary.extend(secondary);
    primary
}

fn enumerate_neutral_blend_pairs(masc: &[String], fem: &[String]) -> Vec<BlendCandidatePair> {
    if masc.is_empty() || fem.is_empty() {
        return Vec::new();
    }
    let max_n = masc.len().max(fem.len());
    let mut out = Vec::with_capacity(masc.len() * fem.len());
    let mut seen = BTreeSet::new();

    for gap in 0..max_n {
        for (i, a) in masc.iter().enumerate() {
            let j = (i + gap) % fem.len();
            let b = &fem[j];
            let key = format!("{a}+{b}");
            if !seen.insert(key) {
                continue;
            }
            out.push(BlendCandidatePair {
                voice_a: a.clone(),
                voice_b: b.clone(),
                weight_b: 0.50,
            });
        }
    }
    out
}

struct FamilyBasePool {
    family: &'static str,
    fem: Vec<String>,
    masc: Vec<String>,
    fem_pairs: Vec<BlendCandidatePair>,
    masc_pairs: Vec<BlendCandidatePair>,
    neut_pairs: Vec<BlendCandidatePair>,
}

impl FamilyBasePool {
    fn base_count(&self) -> usize {
        self.fem.len() + self.masc.len()
    }

    fn max_blends(&self) -> usize {
        self.fem_pairs.len() + self.masc_pairs.len() + self.neut_pairs.len()
    }
}

fn interleave_voices(a: Vec<String>, b: Vec<String>) -> Vec<String> {
    if a.is_empty() {
        return b;
    }
    if b.is_empty() {
        return a;
    }
    let max_len = a.len().max(b.len());
    let mut out = Vec::with_capacity(a.len() + b.len());
    for i in 0..max_len {
        if let Some(v) = a.get(i) {
            out.push(v.clone());
        }
        if let Some(v) = b.get(i) {
            out.push(v.clone());
        }
    }
    out
}

fn collect_auto_blend_pools<S1: AsRef<str>, S2: AsRef<str>>(
    enabled_models: &[S1],
    disabled_voices: &[S2],
) -> Vec<FamilyBasePool> {
    let enabled_set: BTreeSet<String> = if enabled_models.is_empty() {
        [MODEL_KOKORO.to_string()].into_iter().collect()
    } else {
        enabled_models
            .iter()
            .map(|m| m.as_ref().trim().to_ascii_lowercase())
            .filter(|s| !s.is_empty())
            .collect()
    };
    let disabled_set: BTreeSet<String> = disabled_voices
        .iter()
        .map(|d| canonical_disabled_key(d.as_ref()))
        .filter(|s| !s.is_empty())
        .collect();

    let mut pools = Vec::new();

    if enabled_set.contains(MODEL_KOKORO) || enabled_set.contains(MODEL_KOKORO_INTL) {
        let mut en_fem = Vec::new();
        let mut en_masc = Vec::new();
        let mut intl_fem = Vec::new();
        let mut intl_masc = Vec::new();
        let has_heart = enabled_set.contains(MODEL_KOKORO) && !disabled_set.contains("af_heart");

        if enabled_set.contains(MODEL_KOKORO) {
            for opt in KOKORO_VOICE_CATALOG {
                if disabled_set.contains(&canonical_disabled_key(opt.id)) {
                    continue;
                }
                if opt.id == "af" && has_heart {
                    continue;
                }
                match base_voice_gender(opt.id) {
                    "f" => en_fem.push(opt.id.to_string()),
                    "m" => en_masc.push(opt.id.to_string()),
                    _ => {}
                }
            }
        }
        if enabled_set.contains(MODEL_KOKORO_INTL) {
            for opt in KOKORO_INTL_VOICE_CATALOG {
                if disabled_set.contains(&canonical_disabled_key(opt.id)) {
                    continue;
                }
                match base_voice_gender(opt.id) {
                    "f" => intl_fem.push(opt.id.to_string()),
                    "m" => intl_masc.push(opt.id.to_string()),
                    _ => {}
                }
            }
        }

        let fem = interleave_voices(en_fem, intl_fem);
        let masc = interleave_voices(en_masc, intl_masc);
        let fem_pairs = enumerate_same_gender_blend_pairs(&fem);
        let masc_pairs = enumerate_same_gender_blend_pairs(&masc);
        let neut_pairs = enumerate_neutral_blend_pairs(&masc, &fem);
        let pool = FamilyBasePool {
            family: MODEL_KOKORO,
            fem,
            masc,
            fem_pairs,
            masc_pairs,
            neut_pairs,
        };
        if pool.max_blends() > 0 {
            pools.push(pool);
        }
    }

    if enabled_set.contains(MODEL_SUPERTONIC) {
        let mut fem = Vec::new();
        let mut masc = Vec::new();
        for opt in SUPERTONIC_VOICE_CATALOG {
            if disabled_set.contains(&canonical_disabled_key(opt.id)) {
                continue;
            }
            match base_voice_gender(opt.id) {
                "f" => fem.push(opt.id.to_string()),
                "m" => masc.push(opt.id.to_string()),
                _ => {}
            }
        }
        let fem_pairs = enumerate_same_gender_blend_pairs(&fem);
        let masc_pairs = enumerate_same_gender_blend_pairs(&masc);
        let neut_pairs = enumerate_neutral_blend_pairs(&masc, &fem);
        let pool = FamilyBasePool {
            family: MODEL_SUPERTONIC,
            fem,
            masc,
            fem_pairs,
            masc_pairs,
            neut_pairs,
        };
        if pool.max_blends() > 0 {
            pools.push(pool);
        }
    }

    pools
}

fn allocate_gender_quotas_across_families(
    want: usize,
    caps: &[usize],
    weights: &[usize],
) -> Vec<usize> {
    let mut quotas = vec![0usize; caps.len()];
    if want == 0 || caps.is_empty() {
        return quotas;
    }
    if caps.len() == 1 {
        quotas[0] = want.min(caps[0]);
        return quotas;
    }

    let total_weight: usize = weights
        .iter()
        .enumerate()
        .filter(|&(i, _)| caps[i] > 0)
        .map(|(_, &w)| w.max(1))
        .sum();
    let mut assigned = 0usize;
    for (i, &c) in caps.iter().enumerate() {
        if c == 0 {
            continue;
        }
        let w = weights[i].max(1);
        let q = (want * w / total_weight.max(1)).min(c);
        quotas[i] = q;
        assigned += q;
    }
    while assigned > want {
        let mut trimmed = false;
        for i in (0..caps.len()).rev() {
            if assigned <= want {
                break;
            }
            if quotas[i] > 0 {
                quotas[i] -= 1;
                assigned -= 1;
                trimmed = true;
            }
        }
        if !trimmed {
            break;
        }
    }
    while assigned < want {
        let mut added = false;
        for (i, &c) in caps.iter().enumerate() {
            if assigned >= want {
                break;
            }
            if quotas[i] < c {
                quotas[i] += 1;
                assigned += 1;
                added = true;
            }
        }
        if !added {
            break;
        }
    }
    quotas
}

/// Deterministically generates up to `count` pre-compiled blended voices split across
/// Feminine (`F×F`), Masculine (`M×M`), and Neutral (`50/50 M×F`), breaking remainder ties
/// Male first then Neutral.
pub fn generate_auto_blends<S1: AsRef<str>, S2: AsRef<str>>(
    enabled_models: &[S1],
    disabled_voices: &[S2],
    count: i32,
) -> Vec<CustomVoiceBlend> {
    let target = normalize_auto_blend_count(count);
    if target <= 0 {
        return Vec::new();
    }
    let mut target = target as usize;

    let pools = collect_auto_blend_pools(enabled_models, disabled_voices);
    if pools.is_empty() {
        return Vec::new();
    }

    let fem_caps: Vec<usize> = pools.iter().map(|p| p.fem_pairs.len()).collect();
    let masc_caps: Vec<usize> = pools.iter().map(|p| p.masc_pairs.len()).collect();
    let neut_caps: Vec<usize> = pools.iter().map(|p| p.neut_pairs.len()).collect();
    let fem_weights: Vec<usize> = pools.iter().map(|p| p.fem.len()).collect();
    let masc_weights: Vec<usize> = pools.iter().map(|p| p.masc.len()).collect();
    let neut_weights: Vec<usize> = pools.iter().map(|p| p.base_count()).collect();

    let cap_fem: usize = fem_caps.iter().sum();
    let cap_masc: usize = masc_caps.iter().sum();
    let cap_neut: usize = neut_caps.iter().sum();

    let total_max = cap_fem + cap_masc + cap_neut;
    if target > total_max {
        target = total_max;
    }
    if target == 0 {
        return Vec::new();
    }

    let base = target / 3;
    let rem = target % 3;
    let mut want_fem = base;
    let mut want_masc = base + usize::from(rem >= 1);
    let mut want_neut = base + usize::from(rem >= 2);

    let mut overflow = 0usize;
    if want_fem > cap_fem {
        overflow += want_fem - cap_fem;
        want_fem = cap_fem;
    }
    if want_masc > cap_masc {
        overflow += want_masc - cap_masc;
        want_masc = cap_masc;
    }
    if want_neut > cap_neut {
        overflow += want_neut - cap_neut;
        want_neut = cap_neut;
    }
    while overflow > 0 {
        let mut progressed = false;
        if want_masc < cap_masc && overflow > 0 {
            let add = overflow.min(cap_masc - want_masc);
            want_masc += add;
            overflow -= add;
            progressed = true;
        }
        if want_neut < cap_neut && overflow > 0 {
            let add = overflow.min(cap_neut - want_neut);
            want_neut += add;
            overflow -= add;
            progressed = true;
        }
        if want_fem < cap_fem && overflow > 0 {
            let add = overflow.min(cap_fem - want_fem);
            want_fem += add;
            overflow -= add;
            progressed = true;
        }
        if !progressed {
            break;
        }
    }

    let fem_quotas = allocate_gender_quotas_across_families(want_fem, &fem_caps, &fem_weights);
    let masc_quotas = allocate_gender_quotas_across_families(want_masc, &masc_caps, &masc_weights);
    let neut_quotas = allocate_gender_quotas_across_families(want_neut, &neut_caps, &neut_weights);

    let mut out = Vec::new();
    for (idx, p) in pools.iter().enumerate() {
        let prefix = blend_prefix_for_family(p.family);
        for (i, pair) in p.fem_pairs.iter().take(fem_quotas[idx]).enumerate() {
            out.push(CustomVoiceBlend {
                id: format!("{prefix}{AUTO_BLEND_SLUG_PREFIX}f_{:02}", i + 1),
                name: format!(
                    "Auto Blend — {} × {}",
                    short_voice_display_name(&pair.voice_a),
                    short_voice_display_name(&pair.voice_b)
                ),
                family: p.family.to_string(),
                voice_a: pair.voice_a.clone(),
                voice_b: pair.voice_b.clone(),
                weight_b: pair.weight_b,
                gender: "f".to_string(),
                pitch: 0.0,
            });
        }
        for (i, pair) in p.masc_pairs.iter().take(masc_quotas[idx]).enumerate() {
            out.push(CustomVoiceBlend {
                id: format!("{prefix}{AUTO_BLEND_SLUG_PREFIX}m_{:02}", i + 1),
                name: format!(
                    "Auto Blend — {} × {}",
                    short_voice_display_name(&pair.voice_a),
                    short_voice_display_name(&pair.voice_b)
                ),
                family: p.family.to_string(),
                voice_a: pair.voice_a.clone(),
                voice_b: pair.voice_b.clone(),
                weight_b: pair.weight_b,
                gender: "m".to_string(),
                pitch: 0.0,
            });
        }
        for (i, pair) in p.neut_pairs.iter().take(neut_quotas[idx]).enumerate() {
            out.push(CustomVoiceBlend {
                id: format!("{prefix}{AUTO_BLEND_SLUG_PREFIX}n_{:02}", i + 1),
                name: format!(
                    "Auto Blend — {} × {}",
                    short_voice_display_name(&pair.voice_a),
                    short_voice_display_name(&pair.voice_b)
                ),
                family: p.family.to_string(),
                voice_a: pair.voice_a.clone(),
                voice_b: pair.voice_b.clone(),
                weight_b: pair.weight_b,
                gender: "n".to_string(),
                pitch: 0.0,
            });
        }
    }

    normalize_custom_voice_blends(&out)
}

/// Estimates the actual generated auto-blend count and incremental RAM/disk footprint (in MB).
pub fn estimate_auto_blend_footprint<S1: AsRef<str>, S2: AsRef<str>>(
    enabled_models: &[S1],
    disabled_voices: &[S2],
    count: i32,
) -> (usize, f64, f64) {
    let blends = generate_auto_blends(enabled_models, disabled_voices, count);
    if blends.is_empty() {
        return (0, 0.0, 0.0);
    }
    let mut kokoro_count = 0usize;
    let mut supertonic_count = 0usize;
    for b in &blends {
        match canonical_blend_family(&b.family) {
            MODEL_KOKORO => kokoro_count += 1,
            MODEL_SUPERTONIC => supertonic_count += 1,
            _ => {}
        }
    }
    let ram_mb = kokoro_count as f64 * 0.50 + supertonic_count as f64 * 0.05;
    let mut disk_mb = 0.0;
    if kokoro_count > 0 {
        disk_mb += 26.9 + kokoro_count as f64 * 0.50;
    }
    if supertonic_count > 0 {
        disk_mb += 0.50 + supertonic_count as f64 * 0.05;
    }
    (blends.len(), ram_mb, disk_mb)
}
