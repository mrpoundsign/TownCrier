//! Core TTS engine traits, voice catalogs, speaker ID resolution, and display labels.
//!
//! Ported from Go `pkg/tts/engine.go`.

use std::collections::BTreeMap;

use async_trait::async_trait;
use once_cell::sync::Lazy;
use tc_config::CustomVoiceBlend;

use crate::blend::{custom_voice_blend_by_id, custom_voice_blends, format_custom_blend_label};
use crate::error::Result;
use crate::presets::all_model_families;

/// Default voice ID used across TownCrier.
pub const DEFAULT_VOICE_ID: &str = "af_bella";

/// Describes a neural voice with its internal ID, human-friendly label, and speaker indices.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct VoiceOption {
    pub id: &'static str,
    pub label: &'static str,
    /// Speaker index in `kokoro-en-v0_19` (11 speakers) or single-table models.
    pub sid_v019: i32,
    /// Speaker index in `kokoro-multi-lang-v1_0` (53/54 speakers).
    pub sid_v10: i32,
}

/// Owned variant of [`VoiceOption`] used when combining static catalogs with dynamic custom blends.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OwnedVoiceOption {
    pub id: String,
    pub label: String,
    pub sid_v019: i32,
    pub sid_v10: i32,
}

impl From<&VoiceOption> for OwnedVoiceOption {
    fn from(v: &VoiceOption) -> Self {
        Self {
            id: v.id.to_string(),
            label: v.label.to_string(),
            sid_v019: v.sid_v019,
            sid_v10: v.sid_v10,
        }
    }
}

/// Built-in English Kokoro voices with human-readable labels (28 named + 1 default blend = 29).
pub const KOKORO_VOICE_CATALOG: &[VoiceOption] = &[
    VoiceOption {
        id: "af",
        label: "Default Blend — US Female (af)",
        sid_v019: 0,
        sid_v10: 3,
    },
    VoiceOption {
        id: "af_heart",
        label: "Heart — US Female (af_heart)",
        sid_v019: 0,
        sid_v10: 3,
    },
    VoiceOption {
        id: "af_alloy",
        label: "Alloy — US Female (af_alloy)",
        sid_v019: 0,
        sid_v10: 0,
    },
    VoiceOption {
        id: "af_aoede",
        label: "Aoede — US Female (af_aoede)",
        sid_v019: 1,
        sid_v10: 1,
    },
    VoiceOption {
        id: "af_bella",
        label: "Bella — US Female (af_bella)",
        sid_v019: 1,
        sid_v10: 2,
    },
    VoiceOption {
        id: "af_jessica",
        label: "Jessica — US Female (af_jessica)",
        sid_v019: 2,
        sid_v10: 4,
    },
    VoiceOption {
        id: "af_kore",
        label: "Kore — US Female (af_kore)",
        sid_v019: 2,
        sid_v10: 5,
    },
    VoiceOption {
        id: "af_nicole",
        label: "Nicole — US Female (af_nicole)",
        sid_v019: 2,
        sid_v10: 6,
    },
    VoiceOption {
        id: "af_nova",
        label: "Nova — US Female (af_nova)",
        sid_v019: 3,
        sid_v10: 7,
    },
    VoiceOption {
        id: "af_river",
        label: "River — US Female (af_river)",
        sid_v019: 3,
        sid_v10: 8,
    },
    VoiceOption {
        id: "af_sarah",
        label: "Sarah — US Female (af_sarah)",
        sid_v019: 3,
        sid_v10: 9,
    },
    VoiceOption {
        id: "af_sky",
        label: "Sky — US Female (af_sky)",
        sid_v019: 4,
        sid_v10: 10,
    },
    VoiceOption {
        id: "am_adam",
        label: "Adam — US Male (am_adam)",
        sid_v019: 5,
        sid_v10: 11,
    },
    VoiceOption {
        id: "am_echo",
        label: "Echo — US Male (am_echo)",
        sid_v019: 5,
        sid_v10: 12,
    },
    VoiceOption {
        id: "am_eric",
        label: "Eric — US Male (am_eric)",
        sid_v019: 5,
        sid_v10: 13,
    },
    VoiceOption {
        id: "am_fenrir",
        label: "Fenrir — US Male (am_fenrir)",
        sid_v019: 6,
        sid_v10: 14,
    },
    VoiceOption {
        id: "am_liam",
        label: "Liam — US Male (am_liam)",
        sid_v019: 6,
        sid_v10: 15,
    },
    VoiceOption {
        id: "am_michael",
        label: "Michael — US Male (am_michael)",
        sid_v019: 6,
        sid_v10: 16,
    },
    VoiceOption {
        id: "am_onyx",
        label: "Onyx — US Male (am_onyx)",
        sid_v019: 6,
        sid_v10: 17,
    },
    VoiceOption {
        id: "am_puck",
        label: "Puck — US Male (am_puck)",
        sid_v019: 6,
        sid_v10: 18,
    },
    VoiceOption {
        id: "am_santa",
        label: "Santa — US Male (am_santa)",
        sid_v019: 5,
        sid_v10: 19,
    },
    VoiceOption {
        id: "bf_alice",
        label: "Alice — UK Female (bf_alice)",
        sid_v019: 7,
        sid_v10: 20,
    },
    VoiceOption {
        id: "bf_emma",
        label: "Emma — UK Female (bf_emma)",
        sid_v019: 7,
        sid_v10: 21,
    },
    VoiceOption {
        id: "bf_isabella",
        label: "Isabella — UK Female (bf_isabella)",
        sid_v019: 8,
        sid_v10: 22,
    },
    VoiceOption {
        id: "bf_lily",
        label: "Lily — UK Female (bf_lily)",
        sid_v019: 8,
        sid_v10: 23,
    },
    VoiceOption {
        id: "bm_daniel",
        label: "Daniel — UK Male (bm_daniel)",
        sid_v019: 9,
        sid_v10: 24,
    },
    VoiceOption {
        id: "bm_fable",
        label: "Fable — UK Male (bm_fable)",
        sid_v019: 9,
        sid_v10: 25,
    },
    VoiceOption {
        id: "bm_george",
        label: "George — UK Male (bm_george)",
        sid_v019: 9,
        sid_v10: 26,
    },
    VoiceOption {
        id: "bm_lewis",
        label: "Lewis — UK Male (bm_lewis)",
        sid_v019: 10,
        sid_v10: 27,
    },
];

/// Returns the English Kokoro voice catalog slice.
pub fn kokoro_voice_catalog() -> &'static [VoiceOption] {
    KOKORO_VOICE_CATALOG
}

/// All predefined English Kokoro voice IDs.
pub const KOKORO_VOICE_NAMES: &[&str] = &[
    "af",
    "af_heart",
    "af_alloy",
    "af_aoede",
    "af_bella",
    "af_jessica",
    "af_kore",
    "af_nicole",
    "af_nova",
    "af_river",
    "af_sarah",
    "af_sky",
    "am_adam",
    "am_echo",
    "am_eric",
    "am_fenrir",
    "am_liam",
    "am_michael",
    "am_onyx",
    "am_puck",
    "am_santa",
    "bf_alice",
    "bf_emma",
    "bf_isabella",
    "bf_lily",
    "bm_daniel",
    "bm_fable",
    "bm_george",
    "bm_lewis",
];

static KNOWN_KOKORO_VOICES: Lazy<BTreeMap<&'static str, i32>> = Lazy::new(|| {
    [
        ("af", 0),
        ("af_bella", 1),
        ("af_nicole", 2),
        ("af_sarah", 3),
        ("af_sky", 4),
        ("am_adam", 5),
        ("am_michael", 6),
        ("bf_emma", 7),
        ("bf_isabella", 8),
        ("bm_george", 9),
        ("bm_lewis", 10),
    ]
    .into_iter()
    .collect()
});

static KNOWN_KOKORO_V10_VOICES: Lazy<BTreeMap<&'static str, i32>> = Lazy::new(|| {
    [
        ("af", 3),
        ("af_alloy", 0),
        ("af_aoede", 1),
        ("af_bella", 2),
        ("af_heart", 3),
        ("af_jessica", 4),
        ("af_kore", 5),
        ("af_nicole", 6),
        ("af_nova", 7),
        ("af_river", 8),
        ("af_sarah", 9),
        ("af_sky", 10),
        ("am_adam", 11),
        ("am_echo", 12),
        ("am_eric", 13),
        ("am_fenrir", 14),
        ("am_liam", 15),
        ("am_michael", 16),
        ("am_onyx", 17),
        ("am_puck", 18),
        ("am_santa", 19),
        ("bf_alice", 20),
        ("bf_emma", 21),
        ("bf_isabella", 22),
        ("bf_lily", 23),
        ("bm_daniel", 24),
        ("bm_fable", 25),
        ("bm_george", 26),
        ("bm_lewis", 27),
        ("ef_dora", 28),
        ("em_alex", 29),
        ("ff_siwis", 30),
        ("hf_alpha", 31),
        ("hf_beta", 32),
        ("hm_omega", 33),
        ("hm_psi", 34),
        ("if_sara", 35),
        ("im_nicola", 36),
        ("jf_alpha", 37),
        ("jf_gongitsune", 38),
        ("jf_nezumi", 39),
        ("jf_tebukuro", 40),
        ("jm_kumo", 41),
        ("pf_dora", 42),
        ("pm_alex", 43),
        ("pm_santa", 44),
        ("zf_xiaobei", 45),
        ("zf_xiaoni", 46),
        ("zf_xiaoxiao", 47),
        ("zf_xiaoyi", 48),
        ("zm_yunjian", 49),
        ("zm_yunxi", 50),
        ("zm_yunxia", 51),
        ("zm_yunyang", 52),
        ("em_santa", 53),
    ]
    .into_iter()
    .collect()
});

/// Returns the `kokoro-en-v0_19` speaker ID lookup table (11 speakers).
pub fn known_kokoro_voices() -> &'static BTreeMap<&'static str, i32> {
    &KNOWN_KOKORO_VOICES
}

/// Returns the `kokoro-multi-lang-v1_0` speaker ID lookup table (55 entries: 54 speakers + `af` alias).
pub fn known_kokoro_v10_voices() -> &'static BTreeMap<&'static str, i32> {
    &KNOWN_KOKORO_V10_VOICES
}

/// Returns the human-friendly display strings for English Kokoro UI dropdowns.
pub fn voice_display_labels() -> Vec<String> {
    KOKORO_VOICE_CATALOG
        .iter()
        .map(|v| v.label.to_string())
        .collect()
}

/// Returns the human-friendly display label for a voice ID across all model families.
pub fn voice_display_name(voice_id: &str) -> String {
    if let Some(b) = custom_voice_blend_by_id(voice_id) {
        return format_custom_blend_label(&b);
    }
    let id = voice_id_from_label(voice_id);
    if let Some(b) = custom_voice_blend_by_id(&id) {
        return format_custom_blend_label(&b);
    }
    for spec in all_model_families() {
        for v in spec.voices {
            if v.id == id {
                return v.label.to_string();
            }
        }
    }
    if id.is_empty() {
        "Bella — US Female (af_bella)".to_string()
    } else {
        id
    }
}

/// Extracts the canonical voice ID (e.g. `"af_bella"` or `"supertonic:f1"`) from a display
/// label or raw ID.
pub fn voice_id_from_label(label_or_id: &str) -> String {
    let s = label_or_id.trim();
    if s.is_empty() {
        return DEFAULT_VOICE_ID.to_string();
    }
    if let Some(b) = custom_voice_blend_by_id(s) {
        return b.id;
    }
    let lower = s.to_ascii_lowercase();
    for spec in all_model_families() {
        for v in spec.voices {
            if v.label.eq_ignore_ascii_case(s) || v.id == lower {
                return v.id.to_string();
            }
        }
    }
    for b in custom_voice_blends() {
        if b.id == lower || format_custom_blend_label(&b).eq_ignore_ascii_case(s) {
            return b.id;
        }
    }
    if let Some(open_idx) = lower.rfind('(') {
        if lower.ends_with(')') && open_idx + 1 < lower.len() - 1 {
            let extracted = lower[open_idx + 1..lower.len() - 1].trim();
            if !extracted.is_empty() {
                return extracted.to_string();
            }
        }
    }
    lower
}

/// Callback receiving synthesized audio chunks (clauses) as they are generated.
/// Returning `false` aborts synthesis of remaining clauses immediately.
pub type StreamCallback<'a> = &'a mut dyn FnMut(&[f32], u32) -> bool;

/// Synchronous offline speech synthesis contract (local engines).
pub trait Engine: Send + Sync {
    fn synthesize(&self, text: &str, voice_id: &str, speed: f32) -> Result<(Vec<f32>, u32)>;
    fn voices(&self) -> Vec<String>;
    fn num_speakers(&self) -> usize;
    fn close(&self) -> Result<()>;

    fn provider(&self) -> String {
        String::new()
    }
}

/// Extension of [`Engine`] supporting clause-by-clause streaming synthesis.
pub trait StreamingEngine: Engine {
    fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> Result<()>;
}

/// Optional extension for local engines that accept custom blend syncs (used by `FailoverEngine`).
pub trait BlendSyncEngine: Engine {
    fn sync_custom_blends(&self, _blends: &[CustomVoiceBlend]) -> Result<()> {
        Ok(())
    }

    fn synthesize_blend_preview(
        &self,
        draft: &CustomVoiceBlend,
        text: &str,
        speed: f32,
    ) -> Result<(Vec<f32>, u32)> {
        self.synthesize(text, &draft.voice_a, speed)
    }

    fn synthesize_stream_opt(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> Result<()> {
        let (samples, sr) = self.synthesize(text, voice_id, speed)?;
        on_chunk(&samples, sr);
        Ok(())
    }
}

/// Async speech synthesis contract implemented by network/failover engines (`RemoteEngine`, `FailoverEngine`).
#[async_trait]
pub trait AsyncEngine: Send + Sync {
    async fn synthesize(&self, text: &str, voice_id: &str, speed: f32) -> Result<(Vec<f32>, u32)>;
    async fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: &mut (dyn for<'a> FnMut(&'a [f32], u32) -> bool + Send),
    ) -> Result<()>;
    fn voices(&self) -> Vec<String>;
    fn num_speakers(&self) -> usize;
    fn provider(&self) -> String;
    fn close(&self) -> Result<()>;
}

/// Resolves a voice ID or display label to the speaker index matching the loaded model's
/// speaker count.
pub fn resolve_speaker_id_for_model(voice_id: &str, num_speakers: i32) -> i32 {
    let mut v = voice_id_from_label(voice_id);
    if let Some(rest) = v.strip_prefix("kokoro:") {
        v = rest.to_string();
    }
    if let Some(rest) = v.strip_prefix("kokoro_intl:") {
        v = rest.to_string();
    }
    if num_speakers >= 53 || num_speakers <= 0 {
        if let Some(&id) = KNOWN_KOKORO_V10_VOICES.get(v.as_str()) {
            if num_speakers <= 0 || id < num_speakers {
                return id;
            }
            if v == "em_santa" {
                if let Some(&fallback) = KNOWN_KOKORO_V10_VOICES.get("em_alex") {
                    if fallback < num_speakers {
                        return fallback;
                    }
                }
            }
        }
    }
    if let Some(&id) = KNOWN_KOKORO_VOICES.get(v.as_str()) {
        if num_speakers <= 0 || id < num_speakers {
            return id;
        }
    }
    0
}
