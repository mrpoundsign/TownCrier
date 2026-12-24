//! Core STT model metadata, spoken language normalization, transcript types,
//! and engine/segmenter traits.
//!
//! Ported from Go `pkg/stt/engine.go`.

use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;

use crate::error::Result;

pub const MODEL_WHISPER_TINY: &str = "whisper_tiny";
pub const MODEL_WHISPER_BASE: &str = "whisper_base";
pub const MODEL_WHISPER_SMALL: &str = "whisper_small";
pub const MODEL_WHISPER_TURBO: &str = "whisper_turbo";

pub const DEFAULT_MODEL_FAMILY: &str = MODEL_WHISPER_TURBO;
pub const DEFAULT_SAMPLE_RATE: u32 = 16_000;

pub const DEFAULT_VAD_THRESHOLD: f32 = 0.50;
pub const DEFAULT_MIN_SILENCE_MS: i32 = 450;
pub const DEFAULT_MIN_SPEECH_MS: i32 = 150;
pub const DEFAULT_PRE_ROLL_MS: i32 = 300;
pub const DEFAULT_MAX_SPEECH_SEC: i32 = 12;
pub const DEFAULT_PARTIAL_INTERVAL_MS: i32 = 750;

/// Describes an offline multilingual Whisper model pack (quantized GGML for Vulkan
/// GPU/iGPU/CPU + legacy ONNX support).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ModelSpec {
    pub id: &'static str,
    /// Filename prefix inside legacy sherpa-onnx archives (`"tiny"`, `"base"`, `"small"`, `"turbo"`).
    pub prefix: &'static str,
    pub display_name: &'static str,
    pub label: &'static str,
    pub ggml_file: &'static str,
    pub ggml_url: &'static str,
    pub ggml_sha256: &'static str,
    pub ggml_size: i64,
    pub archive_url: &'static str,
    pub archive_sha256: &'static str,
    pub archive_size: i64,
    pub approx_size_mb: i32,
    pub supports_fp32: bool,
    pub recommended: bool,
    pub description: &'static str,
}

static ALL_MODEL_SPECS: [ModelSpec; 4] = [
    ModelSpec {
        id: MODEL_WHISPER_TURBO,
        prefix: "turbo",
        display_name: "Whisper Large-v3-Turbo (Q5_0)",
        label: "Whisper Large-v3-Turbo (Q5_0) — Best Taglish & Multilingual (~547 MB)",
        ggml_file: "ggml-large-v3-turbo-q5_0.bin",
        ggml_url: "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-large-v3-turbo-q5_0.bin",
        ggml_sha256: "394221709cd5ad1f40c46e6031ca61bce88931e6e088c188294c6d5a55ffa7e2",
        ggml_size: 574_041_195,
        archive_url: "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-whisper-turbo.tar.bz2",
        archive_sha256: "",
        archive_size: 563_790_207,
        approx_size_mb: 547,
        supports_fp32: true,
        recommended: true,
        description: "Compressed 4-layer decoder from Whisper Large-v3. Highest accuracy for Filipino/Tagalog, Taglish, Japanese, and English on Vulkan GPUs, modern iGPUs, and fast CPUs.",
    },
    ModelSpec {
        id: MODEL_WHISPER_SMALL,
        prefix: "small",
        display_name: "Whisper Small (Q5_1)",
        label: "Whisper Small (Q5_1) — Balanced iGPU / GPU / CPU (~181 MB)",
        ggml_file: "ggml-small-q5_1.bin",
        ggml_url: "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small-q5_1.bin",
        ggml_sha256: "ae85e4a935d7a567bd102fe55afc16bb595bdb618e11b2fc7591bc08120411bb",
        ggml_size: 190_085_487,
        archive_url: "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-whisper-small.tar.bz2",
        archive_sha256: "",
        archive_size: 639_387_718,
        approx_size_mb: 181,
        supports_fp32: true,
        recommended: false,
        description: "Great balance of multilingual accuracy and low memory bandwidth — ideal sweet spot for laptop Intel/AMD iGPUs and older GPUs.",
    },
    ModelSpec {
        id: MODEL_WHISPER_BASE,
        prefix: "base",
        display_name: "Whisper Base (Q5_1)",
        label: "Whisper Base (Q5_1) — Fast & Lightweight for Older iGPUs (~57 MB)",
        ggml_file: "ggml-base-q5_1.bin",
        ggml_url: "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-base-q5_1.bin",
        ggml_sha256: "422f1ae452ade6f30a004d7e5c6a43195e4433bc370bf23fac9cc591f01a8898",
        ggml_size: 59_707_625,
        archive_url: "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-whisper-base.tar.bz2",
        archive_sha256: "",
        archive_size: 207_557_382,
        approx_size_mb: 57,
        supports_fp32: true,
        recommended: false,
        description: "Very fast multilingual model for older integrated GPUs (e.g. Intel HD 630) and low-RAM laptops.",
    },
    ModelSpec {
        id: MODEL_WHISPER_TINY,
        prefix: "tiny",
        display_name: "Whisper Tiny (Q5_1)",
        label: "Whisper Tiny (Q5_1) — Ultra-Light Baseline (~31 MB)",
        ggml_file: "ggml-tiny-q5_1.bin",
        ggml_url: "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-tiny-q5_1.bin",
        ggml_sha256: "818710568da3ca15689e31a743197b520007872ff9576237bda97bd1b469c3d7",
        ggml_size: 32_152_673,
        archive_url: "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-whisper-tiny.tar.bz2",
        archive_sha256: "",
        archive_size: 116_204_861,
        approx_size_mb: 31,
        supports_fp32: true,
        recommended: false,
        description: "Smallest footprint for quick latency testing on constrained hardware (lower accuracy on non-English speech).",
    },
];

/// Returns all supported offline multilingual Whisper model specs in UI display order.
pub fn all_model_specs() -> &'static [ModelSpec] {
    &ALL_MODEL_SPECS
}

/// Returns a canonical Whisper model family ID, defaulting to [`MODEL_WHISPER_TURBO`].
pub fn normalize_model_family(family: &str) -> &'static str {
    match family.trim().to_ascii_lowercase().as_str() {
        MODEL_WHISPER_TINY | "tiny" => MODEL_WHISPER_TINY,
        MODEL_WHISPER_BASE | "base" => MODEL_WHISPER_BASE,
        MODEL_WHISPER_SMALL | "small" => MODEL_WHISPER_SMALL,
        MODEL_WHISPER_TURBO | "turbo" | "large-v3-turbo" | "whisper-large-v3-turbo" => {
            MODEL_WHISPER_TURBO
        }
        _ => DEFAULT_MODEL_FAMILY,
    }
}

/// Looks up a [`ModelSpec`] by model family ID (falling back to [`DEFAULT_MODEL_FAMILY`] if empty).
pub fn model_spec_by_id(family: &str) -> Option<&'static ModelSpec> {
    let norm = normalize_model_family(family);
    let trimmed = family.trim();
    if !trimmed.is_empty() && norm == DEFAULT_MODEL_FAMILY {
        let clean = trimmed.to_ascii_lowercase();
        if !matches!(
            clean.as_str(),
            MODEL_WHISPER_TURBO | "turbo" | "large-v3-turbo" | "whisper-large-v3-turbo"
        ) {
            return None;
        }
    }
    ALL_MODEL_SPECS.iter().find(|s| s.id == norm)
}

/// Returns the ordered UI dropdown labels for all supported Whisper models.
pub fn model_display_labels() -> Vec<&'static str> {
    ALL_MODEL_SPECS.iter().map(|s| s.label).collect()
}

/// Returns the UI dropdown label for a Whisper model family ID.
pub fn model_label_for_id(family: &str) -> &'static str {
    let norm = normalize_model_family(family);
    ALL_MODEL_SPECS
        .iter()
        .find(|s| s.id == norm)
        .map(|s| s.label)
        .unwrap_or(ALL_MODEL_SPECS[0].label)
}

/// Resolves a UI dropdown label, display name, or raw ID back to a canonical Whisper model family ID.
pub fn model_id_from_label(label_or_id: &str) -> &'static str {
    let trimmed = label_or_id.trim();
    for s in &ALL_MODEL_SPECS {
        if s.label.eq_ignore_ascii_case(trimmed)
            || s.display_name.eq_ignore_ascii_case(trimmed)
            || s.id.eq_ignore_ascii_case(trimmed)
        {
            return s.id;
        }
    }
    normalize_model_family(trimmed)
}

/// Represents a selectable spoken language that the speaker may use on microphone.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct SpokenLanguage {
    pub code: &'static str,
    pub name: &'static str,
}

static SUPPORTED_SPOKEN_LANGUAGES: [SpokenLanguage; 20] = [
    SpokenLanguage {
        code: "en",
        name: "English",
    },
    SpokenLanguage {
        code: "tl",
        name: "Tagalog (Filipino)",
    },
    SpokenLanguage {
        code: "ja",
        name: "Japanese",
    },
    SpokenLanguage {
        code: "es",
        name: "Spanish",
    },
    SpokenLanguage {
        code: "fr",
        name: "French",
    },
    SpokenLanguage {
        code: "de",
        name: "German",
    },
    SpokenLanguage {
        code: "it",
        name: "Italian",
    },
    SpokenLanguage {
        code: "pt",
        name: "Portuguese",
    },
    SpokenLanguage {
        code: "ko",
        name: "Korean",
    },
    SpokenLanguage {
        code: "zh",
        name: "Chinese (Mandarin)",
    },
    SpokenLanguage {
        code: "ru",
        name: "Russian",
    },
    SpokenLanguage {
        code: "hi",
        name: "Hindi",
    },
    SpokenLanguage {
        code: "id",
        name: "Indonesian",
    },
    SpokenLanguage {
        code: "vi",
        name: "Vietnamese",
    },
    SpokenLanguage {
        code: "th",
        name: "Thai",
    },
    SpokenLanguage {
        code: "ar",
        name: "Arabic",
    },
    SpokenLanguage {
        code: "nl",
        name: "Dutch",
    },
    SpokenLanguage {
        code: "pl",
        name: "Polish",
    },
    SpokenLanguage {
        code: "tr",
        name: "Turkish",
    },
    SpokenLanguage {
        code: "uk",
        name: "Ukrainian",
    },
];

/// Lists Whisper-supported spoken languages in UI selection order.
pub fn supported_spoken_languages() -> &'static [SpokenLanguage] {
    &SUPPORTED_SPOKEN_LANGUAGES
}

/// Normalizes language tags (including `"fil"` / `"tgl"` -> `"tl"`) to a Whisper ISO-639-1 code.
/// Returns `""` if the code is unrecognized or empty.
pub fn normalize_spoken_lang(code: &str) -> &'static str {
    let mut clean = code
        .trim()
        .to_ascii_lowercase()
        .trim_matches(|c| matches!(c, '<' | '>' | '|'))
        .to_string();
    if let Some(idx) = clean.find(['-', '_']) {
        if idx > 0 {
            clean.truncate(idx);
        }
    }
    let mapped = match clean.as_str() {
        "fil" | "tgl" | "tagalog" | "filipino" | "philippino" | "philipino" => "tl",
        "eng" | "english" => "en",
        "jpn" | "japanese" => "ja",
        "spa" | "spanish" => "es",
        "fra" | "fre" | "french" => "fr",
        "deu" | "ger" | "german" => "de",
        "ita" | "italian" => "it",
        "por" | "portuguese" => "pt",
        "kor" | "korean" => "ko",
        "cmn" | "zho" | "chi" | "chinese" => "zh",
        "rus" | "russian" => "ru",
        "hin" | "hindi" => "hi",
        "ind" | "indonesian" => "id",
        "vie" | "vietnamese" => "vi",
        "tha" | "thai" => "th",
        "ara" | "arb" | "arabic" => "ar",
        "nld" | "dut" | "dutch" => "nl",
        "pol" | "polish" => "pl",
        "tur" | "turkish" => "tr",
        "ukr" | "ukrainian" => "uk",
        other => other,
    };
    SUPPORTED_SPOKEN_LANGUAGES
        .iter()
        .find(|l| l.code == mapped)
        .map(|l| l.code)
        .unwrap_or("")
}

/// Deduplicates and normalizes a list of spoken language codes, falling back to
/// `fallback_defaults` when non-empty and no valid codes were supplied.
pub fn normalize_spoken_language_list<S: AsRef<str>, D: AsRef<str>>(
    langs: &[S],
    fallback_defaults: &[D],
) -> Vec<String> {
    let mut out = Vec::with_capacity(langs.len());
    for raw in langs {
        let code = normalize_spoken_lang(raw.as_ref());
        if !code.is_empty() && !out.iter().any(|existing| existing == code) {
            out.push(code.to_string());
        }
    }
    if out.is_empty() && !fallback_defaults.is_empty() {
        for raw in fallback_defaults {
            let code = normalize_spoken_lang(raw.as_ref());
            if !code.is_empty() && !out.iter().any(|existing| existing == code) {
                out.push(code.to_string());
            }
        }
    }
    out
}

/// Returns the human-readable name for a normalized spoken language code.
pub fn spoken_language_name(code: &str) -> String {
    let norm = normalize_spoken_lang(code);
    if let Some(l) = SUPPORTED_SPOKEN_LANGUAGES.iter().find(|l| l.code == norm) {
        return l.name.to_string();
    }
    if code.is_empty() {
        return "Auto-Detect".to_string();
    }
    code.trim().to_uppercase()
}

/// Completed offline speech recognition result for a VAD segment.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Transcript {
    pub text: String,
    pub raw_text: String,
    pub detected_lang: String,
    pub audio_duration: Duration,
    pub latency: Duration,
}

/// Optional per-utterance hints supplied to an STT [`Engine`].
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct TranscribeOptions {
    pub prompt: String,
}

/// Contract for offline and remote speech-to-text recognition engines.
#[async_trait]
pub trait Engine: Send + Sync {
    async fn transcribe(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> Result<Transcript>;

    /// Decodes audio with optional stateless per-utterance prompt hints.
    /// Backends that do not support prompt hints fall back cleanly to [`Engine::transcribe`].
    async fn transcribe_with_options(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        opts: &TranscribeOptions,
    ) -> Result<Transcript> {
        let _ = opts;
        self.transcribe(samples, sample_rate, spoken_langs).await
    }

    fn model_family(&self) -> &str;
    fn provider(&self) -> String;
    fn set_idle_timeout(&self, d: Duration);
    fn close(&self) -> Result<()>;
}

pub type SpeechStateCallback = Arc<dyn Fn(bool) + Send + Sync>;
pub type AudioSamplesCallback = Arc<dyn Fn(Vec<f32>) + Send + Sync>;

/// Configures neural Voice Activity Detection utterance segmentation.
#[derive(Clone)]
pub struct SegmenterConfig {
    pub vad_model_path: String,
    pub sample_rate: u32,
    pub threshold: f32,
    pub min_silence_ms: i32,
    pub min_speech_ms: i32,
    pub pre_roll_ms: i32,
    pub max_speech_seconds: i32,
    pub partial_interval_ms: i32,
    pub num_threads: i32,
    pub on_speech_state: Option<SpeechStateCallback>,
    pub on_partial: Option<AudioSamplesCallback>,
    pub on_segment: Option<AudioSamplesCallback>,
}

impl Default for SegmenterConfig {
    fn default() -> Self {
        Self {
            vad_model_path: String::new(),
            sample_rate: DEFAULT_SAMPLE_RATE,
            threshold: DEFAULT_VAD_THRESHOLD,
            min_silence_ms: DEFAULT_MIN_SILENCE_MS,
            min_speech_ms: DEFAULT_MIN_SPEECH_MS,
            pre_roll_ms: DEFAULT_PRE_ROLL_MS,
            max_speech_seconds: DEFAULT_MAX_SPEECH_SEC,
            partial_interval_ms: DEFAULT_PARTIAL_INTERVAL_MS,
            num_threads: 1,
            on_speech_state: None,
            on_partial: None,
            on_segment: None,
        }
    }
}

/// Consumes streaming 16 kHz mono float32 microphone frames and emits speech utterances.
pub trait Segmenter: Send + Sync {
    fn feed_samples(&self, samples: &[f32]);
    fn flush(&self);
    fn reset(&self);
    fn is_speech(&self) -> bool;
    fn close(&self) -> Result<()>;
}
