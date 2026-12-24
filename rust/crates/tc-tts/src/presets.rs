//! TTS model catalogs, hardware presets, voice family routing, and impact estimation.
//!
//! Ported from Go `pkg/tts/presets.go`.

use std::collections::BTreeSet;

use crate::blend::{
    custom_voice_blends, custom_voice_options_for_models, format_custom_blend_label,
};
use crate::engine::{
    resolve_speaker_id_for_model, voice_display_labels, voice_id_from_label, OwnedVoiceOption,
    VoiceOption, DEFAULT_VOICE_ID, KOKORO_VOICE_CATALOG, KOKORO_VOICE_NAMES,
};
use crate::hardware::{
    normalize_compute_mode, LocalHardware, COMPUTE_MODE_CPU_FAST, COMPUTE_MODE_CPU_LOW_RAM,
    COMPUTE_MODE_GPU,
};

pub const MODEL_KOKORO: &str = "kokoro";
pub const MODEL_KOKORO_INTL: &str = "kokoro_intl";
pub const MODEL_SUPERTONIC: &str = "supertonic";
pub const MODEL_KITTEN_MINI: &str = "kitten_mini";
pub const MODEL_KITTEN_NANO: &str = "kitten_nano";
pub const MODEL_PIPER: &str = "piper";

pub const PRESET_ULTRA_LOW: &str = "ultra_low";
pub const PRESET_FAST_LEAN: &str = "fast_lean";
pub const PRESET_BALANCED: &str = "balanced";
pub const PRESET_BEEFY: &str = "beefy";
pub const PRESET_CUSTOM: &str = "custom";

/// Describes a downloadable neural TTS model pack and its resource characteristics.
#[derive(Debug, Clone, Copy)]
pub struct ModelFamilySpec {
    pub id: &'static str,
    pub name: &'static str,
    pub short_name: &'static str,
    pub sub_dir: &'static str,
    pub download_size_mb: i32,
    pub idle_ram_mb: i32,
    pub active_ram_mb: i32,
    pub gpu_idle_ram_mb: i32,
    pub gpu_active_ram_mb: i32,
    pub cpu_rtf: f64,
    pub gpu_rtf: f64,
    pub supports_gpu: bool,
    pub summary: &'static str,
    pub voices: &'static [VoiceOption],
}

/// 10 built-in voices in Supertonic INT8 (0..9 = F1..F5, M1..M5).
pub const SUPERTONIC_VOICE_CATALOG: &[VoiceOption] = &[
    VoiceOption {
        id: "supertonic:f1",
        label: "Supertonic F1 — Warm US Female (supertonic:f1)",
        sid_v019: 0,
        sid_v10: 0,
    },
    VoiceOption {
        id: "supertonic:f2",
        label: "Supertonic F2 — Bright US Female (supertonic:f2)",
        sid_v019: 1,
        sid_v10: 0,
    },
    VoiceOption {
        id: "supertonic:f3",
        label: "Supertonic F3 — Calm US Female (supertonic:f3)",
        sid_v019: 2,
        sid_v10: 0,
    },
    VoiceOption {
        id: "supertonic:f4",
        label: "Supertonic F4 — Expressive US Female (supertonic:f4)",
        sid_v019: 3,
        sid_v10: 0,
    },
    VoiceOption {
        id: "supertonic:f5",
        label: "Supertonic F5 — Clear US Female (supertonic:f5)",
        sid_v019: 4,
        sid_v10: 0,
    },
    VoiceOption {
        id: "supertonic:m1",
        label: "Supertonic M1 — Light Tenor Male (supertonic:m1)",
        sid_v019: 5,
        sid_v10: 0,
    },
    VoiceOption {
        id: "supertonic:m2",
        label: "Supertonic M2 — Deep US Male (supertonic:m2)",
        sid_v019: 6,
        sid_v10: 0,
    },
    VoiceOption {
        id: "supertonic:m3",
        label: "Supertonic M3 — Calm Baritone Male (supertonic:m3)",
        sid_v019: 7,
        sid_v10: 0,
    },
    VoiceOption {
        id: "supertonic:m4",
        label: "Supertonic M4 — Narrator US Male (supertonic:m4)",
        sid_v019: 8,
        sid_v10: 0,
    },
    VoiceOption {
        id: "supertonic:m5",
        label: "Supertonic M5 — Deep Casual Male (supertonic:m5)",
        sid_v019: 9,
        sid_v10: 0,
    },
];

/// 8 built-in voices in Kitten v0.8 Mini (odd=female, even=male per model metadata).
pub const KITTEN_MINI_VOICE_CATALOG: &[VoiceOption] = &[
    VoiceOption {
        id: "kitten_mini:f1",
        label: "Kitten Mini F1 — Bright US Female (kitten_mini:f1)",
        sid_v019: 1,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_mini:f2",
        label: "Kitten Mini F2 — Soft US Female (kitten_mini:f2)",
        sid_v019: 3,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_mini:f3",
        label: "Kitten Mini F3 — Clear US Female (kitten_mini:f3)",
        sid_v019: 5,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_mini:f4",
        label: "Kitten Mini F4 — High Anime Female (kitten_mini:f4)",
        sid_v019: 7,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_mini:m1",
        label: "Kitten Mini M1 — Deep US Male (kitten_mini:m1)",
        sid_v019: 2,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_mini:m2",
        label: "Kitten Mini M2 — Tenor US Male (kitten_mini:m2)",
        sid_v019: 0,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_mini:m3",
        label: "Kitten Mini M3 — Light Tenor Male (kitten_mini:m3)",
        sid_v019: 4,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_mini:m4",
        label: "Kitten Mini M4 — Androgynous / High Pitch (kitten_mini:m4)",
        sid_v019: 6,
        sid_v10: 0,
    },
];

/// 8 built-in voices in Kitten v0.8 Nano INT8.
pub const KITTEN_NANO_VOICE_CATALOG: &[VoiceOption] = &[
    VoiceOption {
        id: "kitten_nano:f1",
        label: "Kitten Nano F1 — Bright US Female (kitten_nano:f1)",
        sid_v019: 1,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_nano:f2",
        label: "Kitten Nano F2 — Soft US Female (kitten_nano:f2)",
        sid_v019: 3,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_nano:f3",
        label: "Kitten Nano F3 — Clear US Female (kitten_nano:f3)",
        sid_v019: 5,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_nano:f4",
        label: "Kitten Nano F4 — High Anime Female (kitten_nano:f4)",
        sid_v019: 7,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_nano:m1",
        label: "Kitten Nano M1 — Deep US Male (kitten_nano:m1)",
        sid_v019: 2,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_nano:m2",
        label: "Kitten Nano M2 — Tenor US Male (kitten_nano:m2)",
        sid_v019: 0,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_nano:m3",
        label: "Kitten Nano M3 — Light Tenor Male (kitten_nano:m3)",
        sid_v019: 4,
        sid_v10: 0,
    },
    VoiceOption {
        id: "kitten_nano:m4",
        label: "Kitten Nano M4 — Androgynous / High Pitch (kitten_nano:m4)",
        sid_v019: 6,
        sid_v10: 0,
    },
];

/// Curated speaker voices from Piper LibriTTS-High INT8 (904 speakers total).
pub const PIPER_VOICE_CATALOG: &[VoiceOption] = &[
    VoiceOption {
        id: "piper:spk_0",
        label: "Piper LibriTTS — Clear US Female (piper:spk_0)",
        sid_v019: 0,
        sid_v10: 0,
    },
    VoiceOption {
        id: "piper:spk_1",
        label: "Piper LibriTTS — Warm US Male (piper:spk_1)",
        sid_v019: 1,
        sid_v10: 0,
    },
    VoiceOption {
        id: "piper:spk_2",
        label: "Piper LibriTTS — Soft US Female (piper:spk_2)",
        sid_v019: 2,
        sid_v10: 0,
    },
    VoiceOption {
        id: "piper:spk_3",
        label: "Piper LibriTTS — Deep US Male (piper:spk_3)",
        sid_v019: 3,
        sid_v10: 0,
    },
    VoiceOption {
        id: "piper:spk_4",
        label: "Piper LibriTTS — Classic UK Female (piper:spk_4)",
        sid_v019: 4,
        sid_v10: 0,
    },
    VoiceOption {
        id: "piper:spk_5",
        label: "Piper LibriTTS — Classic UK Male (piper:spk_5)",
        sid_v019: 5,
        sid_v10: 0,
    },
    VoiceOption {
        id: "piper:spk_10",
        label: "Piper LibriTTS — Storyteller Female (piper:spk_10)",
        sid_v019: 10,
        sid_v10: 0,
    },
    VoiceOption {
        id: "piper:spk_20",
        label: "Piper LibriTTS — Storyteller Male (piper:spk_20)",
        sid_v019: 20,
        sid_v10: 0,
    },
];

/// 26 multilingual international Kokoro voices (ES/FR/HI/IT/JA/PT/ZH).
pub const KOKORO_INTL_VOICE_CATALOG: &[VoiceOption] = &[
    VoiceOption {
        id: "kokoro_intl:ef_dora",
        label: "Dora — Spanish Female (kokoro_intl:ef_dora)",
        sid_v019: 0,
        sid_v10: 28,
    },
    VoiceOption {
        id: "kokoro_intl:em_alex",
        label: "Alex — Spanish Male (kokoro_intl:em_alex)",
        sid_v019: 0,
        sid_v10: 29,
    },
    VoiceOption {
        id: "kokoro_intl:em_santa",
        label: "Santa — Spanish Male (kokoro_intl:em_santa)",
        sid_v019: 0,
        sid_v10: 53,
    },
    VoiceOption {
        id: "kokoro_intl:ff_siwis",
        label: "Siwis — French Female (kokoro_intl:ff_siwis)",
        sid_v019: 0,
        sid_v10: 30,
    },
    VoiceOption {
        id: "kokoro_intl:hf_alpha",
        label: "Alpha — Hindi Female (kokoro_intl:hf_alpha)",
        sid_v019: 0,
        sid_v10: 31,
    },
    VoiceOption {
        id: "kokoro_intl:hf_beta",
        label: "Beta — Hindi Female (kokoro_intl:hf_beta)",
        sid_v019: 0,
        sid_v10: 32,
    },
    VoiceOption {
        id: "kokoro_intl:hm_omega",
        label: "Omega — Hindi Male (kokoro_intl:hm_omega)",
        sid_v019: 0,
        sid_v10: 33,
    },
    VoiceOption {
        id: "kokoro_intl:hm_psi",
        label: "Psi — Hindi Male (kokoro_intl:hm_psi)",
        sid_v019: 0,
        sid_v10: 34,
    },
    VoiceOption {
        id: "kokoro_intl:if_sara",
        label: "Sara — Italian Female (kokoro_intl:if_sara)",
        sid_v019: 0,
        sid_v10: 35,
    },
    VoiceOption {
        id: "kokoro_intl:im_nicola",
        label: "Nicola — Italian Male (kokoro_intl:im_nicola)",
        sid_v019: 0,
        sid_v10: 36,
    },
    VoiceOption {
        id: "kokoro_intl:jf_alpha",
        label: "Alpha — Japanese Female (kokoro_intl:jf_alpha)",
        sid_v019: 0,
        sid_v10: 37,
    },
    VoiceOption {
        id: "kokoro_intl:jf_gongitsune",
        label: "Gongitsune — Japanese Female (kokoro_intl:jf_gongitsune)",
        sid_v019: 0,
        sid_v10: 38,
    },
    VoiceOption {
        id: "kokoro_intl:jf_nezumi",
        label: "Nezumi — Japanese Female (kokoro_intl:jf_nezumi)",
        sid_v019: 0,
        sid_v10: 39,
    },
    VoiceOption {
        id: "kokoro_intl:jf_tebukuro",
        label: "Tebukuro — Japanese Female (kokoro_intl:jf_tebukuro)",
        sid_v019: 0,
        sid_v10: 40,
    },
    VoiceOption {
        id: "kokoro_intl:jm_kumo",
        label: "Kumo — Japanese Male (kokoro_intl:jm_kumo)",
        sid_v019: 0,
        sid_v10: 41,
    },
    VoiceOption {
        id: "kokoro_intl:pf_dora",
        label: "Dora — Portuguese Female (kokoro_intl:pf_dora)",
        sid_v019: 0,
        sid_v10: 42,
    },
    VoiceOption {
        id: "kokoro_intl:pm_alex",
        label: "Alex — Portuguese Male (kokoro_intl:pm_alex)",
        sid_v019: 0,
        sid_v10: 43,
    },
    VoiceOption {
        id: "kokoro_intl:pm_santa",
        label: "Santa — Portuguese Male (kokoro_intl:pm_santa)",
        sid_v019: 0,
        sid_v10: 44,
    },
    VoiceOption {
        id: "kokoro_intl:zf_xiaobei",
        label: "Xiaobei — Mandarin Female (kokoro_intl:zf_xiaobei)",
        sid_v019: 0,
        sid_v10: 45,
    },
    VoiceOption {
        id: "kokoro_intl:zf_xiaoni",
        label: "Xiaoni — Mandarin Female (kokoro_intl:zf_xiaoni)",
        sid_v019: 0,
        sid_v10: 46,
    },
    VoiceOption {
        id: "kokoro_intl:zf_xiaoxiao",
        label: "Xiaoxiao — Mandarin Female (kokoro_intl:zf_xiaoxiao)",
        sid_v019: 0,
        sid_v10: 47,
    },
    VoiceOption {
        id: "kokoro_intl:zf_xiaoyi",
        label: "Xiaoyi — Mandarin Female (kokoro_intl:zf_xiaoyi)",
        sid_v019: 0,
        sid_v10: 48,
    },
    VoiceOption {
        id: "kokoro_intl:zm_yunjian",
        label: "Yunjian — Mandarin Male (kokoro_intl:zm_yunjian)",
        sid_v019: 0,
        sid_v10: 49,
    },
    VoiceOption {
        id: "kokoro_intl:zm_yunxi",
        label: "Yunxi — Mandarin Male (kokoro_intl:zm_yunxi)",
        sid_v019: 0,
        sid_v10: 50,
    },
    VoiceOption {
        id: "kokoro_intl:zm_yunxia",
        label: "Yunxia — Mandarin Male (kokoro_intl:zm_yunxia)",
        sid_v019: 0,
        sid_v10: 51,
    },
    VoiceOption {
        id: "kokoro_intl:zm_yunyang",
        label: "Yunyang — Mandarin Male (kokoro_intl:zm_yunyang)",
        sid_v019: 0,
        sid_v10: 52,
    },
];

pub fn kokoro_intl_voice_catalog() -> &'static [VoiceOption] {
    KOKORO_INTL_VOICE_CATALOG
}

/// All supported neural TTS model packs in display order.
pub const ALL_MODEL_FAMILIES: &[ModelFamilySpec] = &[
    ModelFamilySpec {
        id: MODEL_KOKORO,
        name: "Kokoro-82M Neural (28 Voices — Highest Naturalness)",
        short_name: "Kokoro-82M",
        sub_dir: "kokoro-en",
        download_size_mb: 408,
        idle_ram_mb: 190,
        active_ram_mb: 260,
        gpu_idle_ram_mb: 650,
        gpu_active_ram_mb: 850,
        cpu_rtf: 0.74,
        gpu_rtf: 0.09,
        supports_gpu: true,
        summary: "Most natural-sounding voices (28 voices). Fastest on a graphics card; on CPU, uses more time or memory than Supertonic.",
        voices: KOKORO_VOICE_CATALOG,
    },
    ModelFamilySpec {
        id: MODEL_KOKORO_INTL,
        name: "Kokoro-82M International (26 Voices — ES/FR/HI/IT/JA/PT/ZH)",
        short_name: "Kokoro Intl",
        sub_dir: "kokoro-en",
        download_size_mb: 0,
        idle_ram_mb: 190,
        active_ram_mb: 260,
        gpu_idle_ram_mb: 650,
        gpu_active_ram_mb: 850,
        cpu_rtf: 0.74,
        gpu_rtf: 0.09,
        supports_gpu: true,
        summary: "Adds 26 multilingual international voices (Spanish, French, Hindi, Italian, Japanese, Portuguese, Mandarin). Shares Kokoro-82M engine with zero extra RAM or download overhead.",
        voices: KOKORO_INTL_VOICE_CATALOG,
    },
    ModelFamilySpec {
        id: MODEL_SUPERTONIC,
        name: "Supertonic-66M INT8 (10 Voices — Ultra-Fast CPU, 44.1 kHz)",
        short_name: "Supertonic INT8",
        sub_dir: "supertonic-en",
        download_size_mb: 81,
        idle_ram_mb: 110,
        active_ram_mb: 150,
        gpu_idle_ram_mb: 110,
        gpu_active_ram_mb: 150,
        cpu_rtf: 0.06,
        gpu_rtf: 0.06,
        supports_gpu: false,
        summary: "Recommended Streamer Default: 66M-param 6x-compressed flow-matching model (~600 MB total RAM, ~0.2s instant start, 44.1 kHz).",
        voices: SUPERTONIC_VOICE_CATALOG,
    },
    ModelFamilySpec {
        id: MODEL_KITTEN_MINI,
        name: "Kitten v0.8 Mini-80M (8 Voices — Fast Lightweight Kokoro)",
        short_name: "Kitten Mini v0.8",
        sub_dir: "kitten-mini-en",
        download_size_mb: 65,
        idle_ram_mb: 105,
        active_ram_mb: 170,
        gpu_idle_ram_mb: 105,
        gpu_active_ram_mb: 170,
        cpu_rtf: 0.37,
        gpu_rtf: 0.37,
        supports_gpu: false,
        summary: "Distilled 80M Kokoro-style voices (~0.9s CPU start, ~620 MB total RAM).",
        voices: KITTEN_MINI_VOICE_CATALOG,
    },
    ModelFamilySpec {
        id: MODEL_KITTEN_NANO,
        name: "Kitten v0.8 Nano-15M INT8 (8 Voices — Smallest RAM Weights)",
        short_name: "Kitten Nano INT8",
        sub_dir: "kitten-nano-en",
        download_size_mb: 30,
        idle_ram_mb: 60,
        active_ram_mb: 95,
        gpu_idle_ram_mb: 60,
        gpu_active_ram_mb: 95,
        cpu_rtf: 0.18,
        gpu_rtf: 0.18,
        supports_gpu: false,
        summary: "Tiny 15M-param (24 MB) weights for lowest RAM (~545 MB total), though its iSTFTNet conv vocoder uses ~3x more CPU math per word than Supertonic (~0.4s start).",
        voices: KITTEN_NANO_VOICE_CATALOG,
    },
    ModelFamilySpec {
        id: MODEL_PIPER,
        name: "Piper LibriTTS-High INT8 (Multi-Speaker VITS)",
        short_name: "Piper LibriTTS INT8",
        sub_dir: "piper-libritts-en",
        download_size_mb: 35,
        idle_ram_mb: 65,
        active_ram_mb: 115,
        gpu_idle_ram_mb: 65,
        gpu_active_ram_mb: 115,
        cpu_rtf: 0.85,
        gpu_rtf: 0.85,
        supports_gpu: false,
        summary: "Classic VITS multi-speaker pack (~565 MB total RAM, 904 speaker indices available).",
        voices: PIPER_VOICE_CATALOG,
    },
];

pub fn all_model_families() -> &'static [ModelFamilySpec] {
    ALL_MODEL_FAMILIES
}

/// Returns the [`ModelFamilySpec`] for a model family ID.
pub fn model_spec_by_id(family: &str) -> Option<&'static ModelFamilySpec> {
    let fam = family.trim().to_ascii_lowercase();
    ALL_MODEL_FAMILIES.iter().find(|s| s.id == fam)
}

/// Returns all predefined voice options across all model families plus active manual custom blends.
pub fn all_voice_options() -> Vec<OwnedVoiceOption> {
    let mut all = Vec::new();
    for spec in ALL_MODEL_FAMILIES {
        for v in spec.voices {
            all.push(OwnedVoiceOption::from(v));
        }
    }
    for b in custom_voice_blends() {
        let label = format_custom_blend_label(&b);
        all.push(OwnedVoiceOption {
            id: b.id,
            label,
            sid_v019: 0,
            sid_v10: 0,
        });
    }
    all
}

/// Reports whether `voice_id` belongs to the Kokoro international voice catalog.
pub fn is_kokoro_intl_voice(voice_id: &str) -> bool {
    let id = voice_id_from_label(voice_id);
    if id.starts_with("kokoro_intl:") {
        return true;
    }
    let trimmed = id.strip_prefix("kokoro:").unwrap_or(&id);
    let prefixed = format!("kokoro_intl:{trimmed}");
    KOKORO_INTL_VOICE_CATALOG.iter().any(|v| {
        v.id == id || v.id == prefixed || v.id.strip_prefix("kokoro_intl:") == Some(trimmed)
    })
}

/// Returns the canonical model family ID owning the given voice ID or display label.
pub fn voice_family(voice_id: &str) -> &'static str {
    let id = voice_id_from_label(voice_id);
    if let Some((prefix, _)) = id.split_once(':') {
        match prefix {
            MODEL_KOKORO | "kokoro_blend" => return MODEL_KOKORO,
            MODEL_KOKORO_INTL => return MODEL_KOKORO_INTL,
            MODEL_SUPERTONIC | "supertonic_blend" => return MODEL_SUPERTONIC,
            MODEL_KITTEN_MINI | "kitten" => return MODEL_KITTEN_MINI,
            MODEL_KITTEN_NANO => return MODEL_KITTEN_NANO,
            MODEL_PIPER => return MODEL_PIPER,
            _ => {}
        }
    }
    if is_kokoro_intl_voice(&id) {
        return MODEL_KOKORO_INTL;
    }
    MODEL_KOKORO
}

/// Resolves a voice ID (e.g. `"supertonic:m2"`, `"piper:spk_10"`, `"af_bella"`) to its integer
/// speaker index within its model family.
pub fn resolve_family_speaker_id(family: &str, voice_id: &str, num_speakers: i32) -> i32 {
    let id = voice_id_from_label(voice_id);
    if family.is_empty() || family == MODEL_KOKORO || family == MODEL_KOKORO_INTL {
        let trimmed = id
            .strip_prefix("kokoro:")
            .or_else(|| id.strip_prefix("kokoro_intl:"))
            .unwrap_or(&id);
        return resolve_speaker_id_for_model(trimmed, num_speakers);
    }

    if let Some(spec) = model_spec_by_id(family) {
        for v in spec.voices {
            if v.id == id && (num_speakers <= 0 || v.sid_v019 < num_speakers) {
                return v.sid_v019;
            }
        }
    }

    if family == MODEL_PIPER {
        let raw = id.strip_prefix("piper:").unwrap_or(&id);
        let raw = raw.strip_prefix("spk_").unwrap_or(raw);
        if let Ok(n) = raw.parse::<i32>() {
            if n >= 0 && (num_speakers <= 0 || n < num_speakers) {
                return n;
            }
        }
    }

    0
}

/// Returns human-friendly display labels for all voices in `enabled_models` (plus manual custom blends).
pub fn voice_display_labels_for_models<S: AsRef<str>>(enabled_models: &[S]) -> Vec<String> {
    if enabled_models.is_empty() {
        return voice_display_labels();
    }
    let enabled_set: BTreeSet<String> = enabled_models
        .iter()
        .map(|m| m.as_ref().trim().to_ascii_lowercase())
        .collect();

    let mut labels = Vec::new();
    for spec in ALL_MODEL_FAMILIES {
        if !enabled_set.contains(spec.id) {
            continue;
        }
        for v in spec.voices {
            labels.push(v.label.to_string());
        }
    }
    for opt in custom_voice_options_for_models(enabled_models) {
        labels.push(opt.label);
    }
    if labels.is_empty() {
        voice_display_labels()
    } else {
        labels
    }
}

/// Returns canonical voice IDs for all voices in `enabled_models` (plus manual custom blends).
pub fn voice_ids_for_models<S: AsRef<str>>(enabled_models: &[S]) -> Vec<String> {
    if enabled_models.is_empty() {
        return KOKORO_VOICE_NAMES.iter().map(|s| s.to_string()).collect();
    }
    let enabled_set: BTreeSet<String> = enabled_models
        .iter()
        .map(|m| m.as_ref().trim().to_ascii_lowercase())
        .collect();

    let mut ids = Vec::new();
    for spec in ALL_MODEL_FAMILIES {
        if !enabled_set.contains(spec.id) {
            continue;
        }
        for v in spec.voices {
            ids.push(v.id.to_string());
        }
    }
    for opt in custom_voice_options_for_models(enabled_models) {
        ids.push(opt.id);
    }
    if ids.is_empty() {
        KOKORO_VOICE_NAMES.iter().map(|s| s.to_string()).collect()
    } else {
        ids
    }
}

/// Curated Hardware & Performance Preset.
#[derive(Debug, Clone, Copy)]
pub struct PresetSpec {
    pub id: &'static str,
    pub label: &'static str,
    pub enabled_models: &'static [&'static str],
    pub use_gpu: bool,
    pub num_threads: i32,
    pub max_clause_words: i32,
    pub idle_unload_minutes: i32,
    pub default_voice: &'static str,
    pub description: &'static str,
}

/// All selectable hardware presets in the Settings UI.
pub const HARDWARE_PRESETS: &[PresetSpec] = &[
    PresetSpec {
        id: PRESET_ULTRA_LOW,
        label: "Ultra-Low Resource — Kitten Nano INT8 (~545 MB)",
        enabled_models: &[MODEL_KITTEN_NANO],
        use_gpu: false,
        num_threads: 2,
        max_clause_words: 8,
        idle_unload_minutes: 5,
        default_voice: "kitten_nano:f1",
        description: "Lowest possible RAM (~545 MB active, auto-unloads when idle) and fast CPU response (~0.4s).",
    },
    PresetSpec {
        id: PRESET_FAST_LEAN,
        label: "Fast & Lean CPU (Default) — Supertonic INT8 (~600 MB)",
        enabled_models: &[MODEL_SUPERTONIC],
        use_gpu: false,
        num_threads: 4,
        max_clause_words: 12,
        idle_unload_minutes: 0,
        default_voice: "supertonic:f1",
        description: "Recommended for streamers: 15x real-time CPU speed (~0.2s start, 0% GPU, 44.1 kHz, ~600 MB RAM) with near-Kokoro naturalness.",
    },
    PresetSpec {
        id: PRESET_BALANCED,
        label: "Studio Quality CPU — Kokoro-82M INT8 (~710 MB)",
        enabled_models: &[MODEL_KOKORO],
        use_gpu: false,
        num_threads: 4,
        max_clause_words: 12,
        idle_unload_minutes: 0,
        default_voice: DEFAULT_VOICE_ID,
        description: "Most natural-sounding voices in ~710 MB RAM on CPU, with ~2.5–3.5s delay before speaking.",
    },
    PresetSpec {
        id: PRESET_BEEFY,
        label: "Beefy Stream Rig — DirectML GPU + Multi-Pack (~1.7 GB)",
        enabled_models: &[MODEL_KOKORO, MODEL_SUPERTONIC, MODEL_KITTEN_MINI, MODEL_PIPER],
        use_gpu: true,
        num_threads: 6,
        max_clause_words: 16,
        idle_unload_minutes: 0,
        default_voice: DEFAULT_VOICE_ID,
        description: "Uses your graphics card (when available) for instant Kokoro speech (~0.3s start) plus Supertonic, Kitten Mini, and Piper voices (~1.7 GB total RAM).",
    },
    PresetSpec {
        id: PRESET_CUSTOM,
        label: "Custom Configuration (Manual Selection)",
        enabled_models: &[],
        use_gpu: false,
        num_threads: 0,
        max_clause_words: 0,
        idle_unload_minutes: 0,
        default_voice: "",
        description: "Customize GPU acceleration, CPU threads, clause chunking, and voice model packs below.",
    },
];

/// Looks up a [`PresetSpec`] by ID, defaulting to `fast_lean`.
pub fn preset_by_id(id: &str) -> &'static PresetSpec {
    let clean = id.trim().to_ascii_lowercase();
    HARDWARE_PRESETS
        .iter()
        .find(|p| p.id == clean)
        .unwrap_or(&HARDWARE_PRESETS[1])
}

/// Looks up a [`PresetSpec`] by its dropdown display label.
pub fn preset_by_label(label: &str) -> Option<&'static PresetSpec> {
    HARDWARE_PRESETS.iter().find(|p| p.label == label)
}

/// One additive colored slice in a stacked hardware impact graph.
#[derive(Debug, Clone, PartialEq)]
pub struct ImpactSegment {
    pub family_id: String,
    pub label: String,
    pub value: f64,
    pub fraction: f64,
}

/// Estimated resource meters (0.0..=1.0), stacked segments, and UI explanations.
#[derive(Debug, Clone, PartialEq)]
pub struct HardwareImpact {
    pub idle_ram_mb: i32,
    pub active_ram_mb: i32,
    pub ram_meter: f64,
    pub ram_text: String,
    pub ram_bar_text: String,
    pub ram_segments: Vec<ImpactSegment>,
    pub cpu_meter: f64,
    pub cpu_text: String,
    pub cpu_bar_text: String,
    pub cpu_segments: Vec<ImpactSegment>,
    pub gpu_meter: f64,
    pub vram_mb: i32,
    pub gpu_provider: String,
    pub gpu_text: String,
    pub gpu_bar_text: String,
    pub gpu_segments: Vec<ImpactSegment>,
    pub latency_meter: f64,
    pub latency_text: String,
    pub latency_bar_text: String,
    pub latency_segments: Vec<ImpactSegment>,
    pub tradeoff_notice: String,
    pub recommendation: String,
    pub host_hardware: LocalHardware,
}

fn short_gpu_display_name(name: &str) -> String {
    let s = name.trim();
    let s = s.strip_prefix("NVIDIA GeForce ").unwrap_or(s);
    let s = s.strip_prefix("NVIDIA ").unwrap_or(s);
    s.trim().to_string()
}

fn format_local_hardware_summary(hw: &LocalHardware) -> String {
    let mut parts = Vec::new();
    if hw.total_ram_mb > 0 {
        parts.push(format!("{:.0} GB RAM", hw.total_ram_mb as f64 / 1024.0));
    }
    if !hw.gpu_name.is_empty() {
        let mut gpu = short_gpu_display_name(&hw.gpu_name);
        if hw.vram_total_mb > 0 {
            gpu = format!("{gpu} ({:.0} GB VRAM)", hw.vram_total_mb as f64 / 1024.0);
        }
        parts.push(gpu);
    } else if hw.vram_total_mb > 0 {
        parts.push(format!(
            "{:.0} GB VRAM GPU",
            hw.vram_total_mb as f64 / 1024.0
        ));
    }
    if hw.cpu_threads > 0 {
        parts.push(format!("{} CPU threads", hw.cpu_threads));
    }
    if parts.is_empty() {
        String::new()
    } else {
        format!("Your PC: {}.", parts.join(", "))
    }
}

fn normalize_segments(segs: Vec<ImpactSegment>, full_scale: f64) -> (Vec<ImpactSegment>, f64) {
    if segs.is_empty() || full_scale <= 0.0 {
        return (Vec::new(), 0.0);
    }
    let sum: f64 = segs.iter().filter(|s| s.value > 0.0).map(|s| s.value).sum();
    if sum <= 0.0 {
        return (Vec::new(), 0.0);
    }
    let denom = full_scale.max(sum);
    let out = segs
        .into_iter()
        .filter(|s| s.value > 0.0)
        .map(|mut s| {
            s.fraction = s.value / denom;
            s
        })
        .collect();
    (out, (sum / full_scale).min(1.0))
}

/// Estimates hardware impact assuming DirectML GPU availability when `use_gpu` is `true`.
pub fn estimate_hardware_impact<S: AsRef<str>>(
    enabled_models: &[S],
    use_gpu: bool,
    num_threads: i32,
) -> HardwareImpact {
    estimate_hardware_impact_for_provider(enabled_models, use_gpu, num_threads, "directml")
}

/// Estimates hardware impact for the given execution provider (`"directml"`, `"cuda"`, `"coreml"`, or `"cpu"`).
pub fn estimate_hardware_impact_for_provider<S: AsRef<str>>(
    enabled_models: &[S],
    use_gpu: bool,
    num_threads: i32,
    gpu_provider: &str,
) -> HardwareImpact {
    estimate_hardware_impact_for_hardware(
        enabled_models,
        use_gpu,
        num_threads,
        LocalHardware {
            gpu_provider: gpu_provider.to_string(),
            ..Default::default()
        },
    )
}

/// Estimates hardware impact relative to detected local PC specs and active provider.
pub fn estimate_hardware_impact_for_hardware<S: AsRef<str>>(
    enabled_models: &[S],
    use_gpu: bool,
    num_threads: i32,
    hw: LocalHardware,
) -> HardwareImpact {
    estimate_hardware_impact_for_mode(
        enabled_models,
        normalize_compute_mode("", use_gpu),
        num_threads,
        hw,
    )
}

/// Estimates hardware impact for an explicit local Kokoro compute mode (`"gpu"`, `"cpu_fast"`,
/// or `"cpu_low_ram"`) relative to detected local PC specs.
pub fn estimate_hardware_impact_for_mode<S: AsRef<str>>(
    enabled_models: &[S],
    compute_mode: &str,
    mut num_threads: i32,
    mut hw: LocalHardware,
) -> HardwareImpact {
    let models_owned: Vec<String> = if enabled_models.is_empty() {
        vec![MODEL_SUPERTONIC.to_string()]
    } else {
        enabled_models
            .iter()
            .map(|s| s.as_ref().to_string())
            .collect()
    };

    let mode = normalize_compute_mode(compute_mode, false);
    let mut norm_prov = hw.gpu_provider.trim().to_ascii_lowercase();
    if norm_prov.is_empty() {
        norm_prov = "cpu".to_string();
    }
    hw.gpu_provider = norm_prov.clone();
    let has_gpu_provider = matches!(norm_prov.as_str(), "directml" | "cuda" | "coreml");
    let gpu_active = mode == COMPUTE_MODE_GPU && has_gpu_provider;
    let cpu_fast = mode == COMPUTE_MODE_CPU_FAST || (mode == COMPUTE_MODE_GPU && !has_gpu_provider);
    let prov_label = match norm_prov.as_str() {
        "cuda" => "NVIDIA CUDA",
        "directml" => "Windows GPU",
        "coreml" => "Apple GPU",
        "cpu" => "CPU",
        _ => "Graphics Card",
    };
    if num_threads <= 0 {
        num_threads = 4;
    }

    const BASE_RAM_MB: i32 = 450;
    let mut idle_mb = BASE_RAM_MB;
    let mut active_mb = BASE_RAM_MB;
    let mut worst_cpu_rtf = 0.0f64;
    let mut sum_cpu_rtf = 0.0f64;
    let mut has_kokoro = false;
    let mut has_fast_cpu_model = false;

    let ram_base = vec![ImpactSegment {
        family_id: "base".to_string(),
        label: format!("Base App: {BASE_RAM_MB} MB"),
        value: BASE_RAM_MB as f64,
        fraction: 0.0,
    }];
    let mut ram_segs = ram_base;
    let mut cpu_segs = Vec::new();
    let mut gpu_segs = Vec::new();
    let mut lat_segs = Vec::new();

    let mut vram_mb = 0i32;
    let mut ram_parts = vec![format!("Base {BASE_RAM_MB} MB")];
    let mut cpu_parts = Vec::new();
    let mut gpu_parts = Vec::new();
    let mut lat_parts = Vec::new();

    let mut kokoro_counted = false;
    for id in &models_owned {
        let Some(spec) = model_spec_by_id(id) else {
            continue;
        };
        let is_kokoro_fam = spec.id == MODEL_KOKORO || spec.id == MODEL_KOKORO_INTL;
        if is_kokoro_fam {
            has_kokoro = true;
        }
        if spec.id == MODEL_SUPERTONIC || spec.id == MODEL_KITTEN_NANO {
            has_fast_cpu_model = true;
        }
        if is_kokoro_fam && kokoro_counted {
            ram_parts.push(format!("{} +0 MB (shared)", spec.short_name));
            continue;
        }
        if is_kokoro_fam {
            kokoro_counted = true;
        }

        let (model_idle, model_active, rtf, gpu_load) = if gpu_active && spec.supports_gpu {
            let mut mi = spec.gpu_idle_ram_mb;
            let mut ma = spec.gpu_active_ram_mb;
            if norm_prov == "cuda" {
                mi += 250;
                ma += 300;
            }
            vram_mb += 1300;
            (mi, ma, spec.gpu_rtf, 0.65)
        } else if cpu_fast && spec.supports_gpu {
            (
                spec.gpu_idle_ram_mb,
                spec.gpu_active_ram_mb,
                spec.cpu_rtf * 0.85,
                0.0,
            )
        } else {
            let mut ma = spec.active_ram_mb;
            if num_threads > 4 && is_kokoro_fam {
                ma += (num_threads - 4) * 28;
            }
            let mut r = spec.cpu_rtf;
            if num_threads < 4 {
                r *= 4.0 / (num_threads.max(1) as f64) * 0.7;
            }
            (spec.idle_ram_mb, ma, r, 0.0)
        };

        idle_mb += model_idle;
        active_mb += model_active;
        sum_cpu_rtf += rtf;
        if rtf > worst_cpu_rtf {
            worst_cpu_rtf = rtf;
        }

        let lead_sec = (rtf * 3.5).max(0.18);

        ram_segs.push(ImpactSegment {
            family_id: spec.id.to_string(),
            label: format!("{}: +{} MB", spec.short_name, model_active),
            value: model_active as f64,
            fraction: 0.0,
        });
        ram_parts.push(format!("{} +{} MB", spec.short_name, model_active));

        cpu_segs.push(ImpactSegment {
            family_id: spec.id.to_string(),
            label: format!("{}: {:.0}%", spec.short_name, rtf * 100.0),
            value: rtf,
            fraction: 0.0,
        });
        cpu_parts.push(format!("{} {:.0}%", spec.short_name, rtf * 100.0));

        if gpu_load > 0.0 {
            gpu_segs.push(ImpactSegment {
                family_id: spec.id.to_string(),
                label: format!(
                    "{}: ~{:.1} GB VRAM",
                    spec.short_name,
                    vram_mb as f64 / 1024.0
                ),
                value: gpu_load,
                fraction: 0.0,
            });
            gpu_parts.push(format!(
                "{} ~{:.1} GB VRAM",
                spec.short_name,
                vram_mb as f64 / 1024.0
            ));
        }

        lat_segs.push(ImpactSegment {
            family_id: spec.id.to_string(),
            label: format!("{}: ~{:.1}s", spec.short_name, lead_sec),
            value: lead_sec,
            fraction: 0.0,
        });
        lat_parts.push(format!("{} ~{:.1}s", spec.short_name, lead_sec));
    }

    let (norm_ram_segs, ram_meter) = normalize_segments(ram_segs, 1600.0);
    let (norm_cpu_segs, cpu_meter) = normalize_segments(cpu_segs, 1.0);
    let (norm_gpu_segs, gpu_meter) = normalize_segments(gpu_segs, 1.0);
    let (norm_lat_segs, latency_meter) = normalize_segments(lat_segs, 3.5);

    let mut ram_tier = if active_mb >= 950 {
        "High"
    } else if active_mb >= 650 {
        "Moderate"
    } else {
        "Low"
    };
    let ram_text = if hw.total_ram_mb > 0 {
        let pct = (active_mb as f64) * 100.0 / (hw.total_ram_mb as f64);
        ram_tier = if pct >= 12.0 {
            "High"
        } else if pct >= 5.5 {
            "Moderate"
        } else {
            "Low"
        };
        format!(
            "~{:.1} GB of your {:.0} GB RAM ({pct:.0}% — {ram_tier})",
            active_mb as f64 / 1024.0,
            hw.total_ram_mb as f64 / 1024.0
        )
    } else {
        format!("~{idle_mb} MB Idle / ~{active_mb} MB Active ({ram_tier})")
    };
    let ram_bar_text = format!("~{active_mb} MB Total ({})", ram_parts.join(" + "));

    let short_gpu = short_gpu_display_name(&hw.gpu_name);
    let (gpu_text, gpu_bar_text) = if !norm_gpu_segs.is_empty() {
        let gt = if hw.vram_total_mb > 0 && !short_gpu.is_empty() {
            format!(
                "Using Graphics Card — ~{:.1} GB of your {:.0} GB VRAM + ~{:.1} GB RAM ({short_gpu}, ~0.3s start)",
                vram_mb as f64 / 1024.0,
                hw.vram_total_mb as f64 / 1024.0,
                active_mb as f64 / 1024.0
            )
        } else {
            format!(
                "Using Graphics Card ({prov_label}) — ~{:.1} GB VRAM + ~{:.1} GB RAM (~0.3s start)",
                vram_mb as f64 / 1024.0,
                active_mb as f64 / 1024.0
            )
        };
        (gt, gpu_parts.join(" + "))
    } else if cpu_fast && has_kokoro {
        let gt = if hw.vram_total_mb > 0 && !short_gpu.is_empty() {
            format!(
                "Not using GPU — 0 MB of your {:.0} GB VRAM ({short_gpu} free for gaming)",
                hw.vram_total_mb as f64 / 1024.0
            )
        } else {
            "Not using GPU — 0 MB VRAM used (running Kokoro on CPU — Faster)".to_string()
        };
        (gt, "Running on CPU — Faster Mode (0 MB VRAM)".to_string())
    } else if mode == COMPUTE_MODE_GPU {
        (
            "Not using GPU — selected voice packs run on CPU (0 MB VRAM)".to_string(),
            "0 MB VRAM (CPU-only voice packs)".to_string(),
        )
    } else {
        let gt = if hw.vram_total_mb > 0 && !short_gpu.is_empty() {
            format!(
                "Not using GPU — 0 MB of your {:.0} GB VRAM ({short_gpu} free for gaming)",
                hw.vram_total_mb as f64 / 1024.0
            )
        } else {
            "Not using GPU — 0 MB VRAM used (CPU Low-RAM mode)".to_string()
        };
        (gt, "Running on CPU — Low RAM Mode (0 MB VRAM)".to_string())
    };

    let speed_factor = if worst_cpu_rtf > 0.0 {
        1.0 / worst_cpu_rtf
    } else {
        1.0
    };
    let thread_suffix = if hw.cpu_threads > 0 {
        format!(
            "{} of your {} CPU threads",
            num_threads.min(hw.cpu_threads),
            hw.cpu_threads
        )
    } else {
        format!("{num_threads} worker threads")
    };
    let cpu_text = if gpu_active && has_kokoro && models_owned.len() == 1 {
        "Light (~9% — your graphics card handles Kokoro speech)".to_string()
    } else if worst_cpu_rtf <= 0.10 {
        format!("Ultra-Light (~{speed_factor:.0}x faster than real-time across {thread_suffix})")
    } else if worst_cpu_rtf <= 0.30 {
        format!("Light-Moderate (~{speed_factor:.1}x faster than real-time across {thread_suffix})")
    } else if worst_cpu_rtf <= 0.50 {
        format!("Moderate (~{speed_factor:.1}x faster than real-time across {thread_suffix})")
    } else {
        format!("Heavy while speaking (~{speed_factor:.1}x real-time across {thread_suffix})")
    };
    let cpu_bar_text = format!(
        "{:.0}% Combined CPU Load ({})",
        sum_cpu_rtf * 100.0,
        cpu_parts.join(" + ")
    );

    let est_lead_sec = (worst_cpu_rtf * 3.5).max(0.18);
    let latency_text = if est_lead_sec <= 0.30 {
        format!("Instant (~{est_lead_sec:.1}s max delay before speaking)")
    } else if est_lead_sec <= 1.4 {
        format!("Fast (~{est_lead_sec:.1}s max delay before speaking)")
    } else {
        format!("Noticeable Delay (up to ~{est_lead_sec:.1}s CPU work before speaking)")
    };
    let latency_bar_text = lat_parts.join("  |  ");

    let gpu_host_ram_gb = if norm_prov == "cuda" { 1.6 } else { 1.3 };
    let recommendation = if has_gpu_provider
        && has_kokoro
        && hw.vram_total_mb > 0
        && hw.vram_total_mb < 6000
    {
        "Recommended: Choose CPU (Faster) or CPU (Low RAM) to keep VRAM free for games (or use Supertonic for instant CPU voices).".to_string()
    } else if has_gpu_provider && has_kokoro {
        format!(
            "Recommended: Graphics Card (GPU) gives instant (~0.3s) Kokoro speech (~1.3 GB VRAM + ~{gpu_host_ram_gb:.1} GB RAM), or choose CPU (Faster) to keep 0 MB GPU VRAM used."
        )
    } else if !has_gpu_provider && has_kokoro && hw.total_ram_mb >= 14000 {
        "This build runs Kokoro on your CPU (0 GPU memory used). Recommended: Choose CPU (Faster) for quicker speech, or switch to Supertonic for instant CPU voices.".to_string()
    } else if !has_gpu_provider && has_kokoro {
        "This build runs Kokoro on your CPU (0 GPU memory used). Recommended: Choose CPU (Low RAM) to save ~600 MB RAM, or switch to Supertonic for instant CPU voices.".to_string()
    } else {
        "Recommended: Current voice packs run lightly on your CPU with 0 GPU VRAM used.".to_string()
    };

    let mut notice = if models_owned.len() > 1 {
        format!(
            "Multi-Pack Mode: {} voice packs are loaded in RAM (~{active_mb} MB total). Each pack's RAM, CPU, GPU, and startup delay is shown above.",
            models_owned.len()
        )
    } else if mode == COMPUTE_MODE_CPULOW_RAM_COMPAT && has_kokoro && !has_fast_cpu_model {
        "CPU (Low RAM) keeps Kokoro around ~710 MB RAM (0 MB VRAM), with ~2.5–3.5s delay before speaking. Switch to CPU (Faster) for quicker CPU speed or Supertonic for instant (~0.2s) CPU voices.".to_string()
    } else if cpu_fast && has_kokoro {
        "CPU (Faster) keeps Kokoro on your CPU (0 MB VRAM) and uses ~1.3 GB RAM for faster speech than Low RAM mode. Use Graphics Card (GPU) when available for instant (~0.3s) speech, or Supertonic for instant (~0.2s) CPU voices.".to_string()
    } else if gpu_active && has_kokoro {
        format!(
            "Graphics Card (GPU) gives Kokoro instant (~0.3s) speech start using both ~{:.1} GB GPU VRAM and ~{:.1} GB system RAM (restart TownCrier after switching off GPU to fully release driver memory).",
            vram_mb as f64 / 1024.0,
            active_mb as f64 / 1024.0
        )
    } else if has_fast_cpu_model && !has_kokoro {
        "Fast CPU Mode: Supertonic uses very little CPU (~6%) and ~600 MB total RAM with instant (~0.2s) speech; Kitten Nano trims weight size further (~545 MB RAM) with slightly more CPU work.".to_string()
    } else {
        format!(
            "Active Packs: {} voice pack(s) loaded in RAM (~{active_mb} MB active).",
            models_owned.len()
        )
    };
    let hw_summary = format_local_hardware_summary(&hw);
    if !hw_summary.is_empty() {
        notice = format!("{hw_summary} {recommendation}\n{notice}");
    } else {
        notice = format!("{recommendation}\n{notice}");
    }

    HardwareImpact {
        idle_ram_mb: idle_mb,
        active_ram_mb: active_mb,
        ram_meter,
        ram_text,
        ram_bar_text,
        ram_segments: norm_ram_segs,
        cpu_meter,
        cpu_text,
        cpu_bar_text,
        cpu_segments: norm_cpu_segs,
        gpu_meter,
        vram_mb,
        gpu_provider: norm_prov,
        gpu_text,
        gpu_bar_text,
        gpu_segments: norm_gpu_segs,
        latency_meter,
        latency_text,
        latency_bar_text,
        latency_segments: norm_lat_segs,
        tradeoff_notice: notice,
        recommendation,
        host_hardware: hw,
    }
}

const COMPUTE_MODE_CPULOW_RAM_COMPAT: &str = COMPUTE_MODE_CPU_LOW_RAM;
