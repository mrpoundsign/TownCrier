//! Custom voice vector blending, preview blends, binary `voices.bin`/`voice.bin`
//! materialization, and thin external-data ONNX wrapper generation.
//!
//! Ported from Go `pkg/tts/blend.go`.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::{self, File};
use std::io::{self, BufWriter, Read, Seek, SeekFrom, Write};
use std::path::{Path, PathBuf};
use std::time::UNIX_EPOCH;

use once_cell::sync::Lazy;
use parking_lot::RwLock;
use serde::{Deserialize, Serialize};
use tc_config::{normalize_custom_voice_blends, CustomVoiceBlend};

use crate::auto_blend::auto_voice_blend_by_id;
use crate::engine::OwnedVoiceOption;
use crate::error::{Result, TtsError};
use crate::onnx_metadata::{
    encode_onnx_string_entry, encode_uvarint, parse_onnx_string_entry, read_onnx_speaker_map,
    read_varint_at, resolve_kokoro_speaker_id,
};
use crate::presets::{
    resolve_family_speaker_id, MODEL_KOKORO, MODEL_KOKORO_INTL, MODEL_SUPERTONIC,
};

pub const KOKORO_BLEND_PREFIX: &str = "kokoro_blend:";
pub const SUPERTONIC_BLEND_PREFIX: &str = "supertonic_blend:";
pub const PREVIEW_BLEND_SLUG: &str = "__preview__";

pub(crate) const BLENDS_MANIFEST_FILE_NAME: &str = "blends.manifest.json";
pub(crate) const KOKORO_BLENDED_VOICES_NAME: &str = "voices.blended.bin";
pub(crate) const KOKORO_BLENDED_FP32_MODEL_NAME: &str = "model.blended.onnx";
pub(crate) const KOKORO_BLENDED_INT8_MODEL_NAME: &str = "model.int8.blended.onnx";
pub(crate) const SUPERTONIC_BLENDED_VOICE_NAME: &str = "voice.blended.bin";

pub(crate) const KOKORO_STYLE_ROWS: usize = 510;
pub(crate) const KOKORO_STYLE_DIM: usize = 256;
pub(crate) const KOKORO_FLOATS_PER_SP: usize = KOKORO_STYLE_ROWS * KOKORO_STYLE_DIM;
pub(crate) const KOKORO_BYTES_PER_SP: usize = KOKORO_FLOATS_PER_SP * 4;
const MIN_EXTERNAL_BYTES: u64 = 1024;

#[derive(Default)]
struct CustomBlendRegistry {
    list: Vec<CustomVoiceBlend>,
    by_id: BTreeMap<String, CustomVoiceBlend>,
    by_label: BTreeMap<String, CustomVoiceBlend>,
}

static CUSTOM_BLENDS: Lazy<RwLock<CustomBlendRegistry>> =
    Lazy::new(|| RwLock::new(CustomBlendRegistry::default()));

/// Maps a model family ID (e.g. `"kokoro_intl"`) to its blend-capable parent family
/// (`"kokoro"` or `"supertonic"`). Returns `""` for unsupported families.
pub fn canonical_blend_family(family: &str) -> &'static str {
    match family.trim().to_ascii_lowercase().as_str() {
        MODEL_KOKORO | MODEL_KOKORO_INTL => MODEL_KOKORO,
        MODEL_SUPERTONIC => MODEL_SUPERTONIC,
        _ => "",
    }
}

/// Returns the canonical voice ID prefix for a blend-capable model family.
pub fn blend_prefix_for_family(family: &str) -> &'static str {
    if canonical_blend_family(family) == MODEL_SUPERTONIC {
        SUPERTONIC_BLEND_PREFIX
    } else {
        KOKORO_BLEND_PREFIX
    }
}

/// Reports whether `voice_id` refers to a custom or auto-generated blended voice.
pub fn is_custom_blend_voice_id(voice_id: &str) -> bool {
    let clean = extract_clean_voice_token(voice_id);
    clean.starts_with(KOKORO_BLEND_PREFIX) || clean.starts_with(SUPERTONIC_BLEND_PREFIX)
}

pub(crate) fn extract_clean_voice_token(label_or_id: &str) -> String {
    let s = label_or_id.trim();
    if s.is_empty() {
        return String::new();
    }
    let lower = s.to_ascii_lowercase();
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

/// Generates a unique canonical voice ID for a custom blend name in the target family.
pub fn make_custom_blend_id(family: &str, name: &str, existing: &[CustomVoiceBlend]) -> String {
    let mut fam = canonical_blend_family(family);
    if fam.is_empty() {
        fam = MODEL_KOKORO;
    }
    let prefix = blend_prefix_for_family(fam);
    let mut slug = slugify_blend_name(name);
    if slug.is_empty() || slug == PREVIEW_BLEND_SLUG {
        slug = "custom_voice".to_string();
    }

    let used: BTreeSet<String> = existing
        .iter()
        .map(|b| b.id.trim().to_ascii_lowercase())
        .collect();
    let cand = format!("{prefix}{slug}");
    if !used.contains(&cand) {
        return cand;
    }
    for n in 2usize.. {
        let next = format!("{prefix}{slug}_{n}");
        if !used.contains(&next) {
            return next;
        }
    }
    unreachable!()
}

fn slugify_blend_name(s: &str) -> String {
    let lower = s.trim().to_ascii_lowercase();
    if lower.is_empty() {
        return String::new();
    }
    let mut out = String::with_capacity(lower.len());
    let mut last_underscore = false;
    for ch in lower.chars() {
        if ch.is_ascii_alphanumeric() {
            out.push(ch);
            last_underscore = false;
        } else if !last_underscore && !out.is_empty() {
            out.push('_');
            last_underscore = true;
        }
    }
    out.trim_matches('_').to_string()
}

/// Normalizes a draft [`CustomVoiceBlend`] into a transient preview blend entry.
pub fn make_preview_blend(b: &CustomVoiceBlend) -> Result<CustomVoiceBlend> {
    let fam = canonical_blend_family(&b.family);
    if fam.is_empty() {
        return Err(TtsError::Invalid(format!(
            "voice blending is not supported for model family {:?}",
            b.family
        )));
    }
    let voice_a = b.voice_a.trim();
    let voice_b = b.voice_b.trim();
    if voice_a.is_empty() || voice_b.is_empty() {
        return Err(TtsError::Invalid(
            "both Voice A and Voice B must be selected".to_string(),
        ));
    }
    let name = {
        let trimmed = b.name.trim();
        if trimmed.is_empty() {
            "Blend Preview"
        } else {
            trimmed
        }
    };
    Ok(CustomVoiceBlend {
        id: format!("{}{PREVIEW_BLEND_SLUG}", blend_prefix_for_family(fam)),
        name: name.to_string(),
        family: fam.to_string(),
        voice_a: voice_a.to_string(),
        voice_b: voice_b.to_string(),
        weight_b: clamp_blend_weight(b.weight_b),
        gender: b.gender.trim().to_ascii_lowercase(),
        pitch: tc_config::clamp_pitch_semitones(b.pitch),
    })
}

pub(crate) fn clamp_blend_weight(w: f32) -> f32 {
    if w.is_nan() || w.is_infinite() {
        0.5
    } else {
        w.clamp(0.0, 1.0)
    }
}

/// Formats the human-readable UI label for a custom blended voice.
pub fn format_custom_blend_label(b: &CustomVoiceBlend) -> String {
    let fam_tag = if canonical_blend_family(&b.family) == MODEL_SUPERTONIC {
        "Blended Supertonic"
    } else {
        "Blended Kokoro"
    };
    let name = {
        let trimmed = b.name.trim();
        if trimmed.is_empty() {
            b.id.as_str()
        } else {
            trimmed
        }
    };
    format!("{name} — {fam_tag} ({})", b.id.trim().to_ascii_lowercase())
}

/// Updates the global in-memory custom voice blend registry.
pub fn set_custom_voice_blends(blends: &[CustomVoiceBlend]) {
    let norm = normalize_custom_voice_blends(blends);
    let mut by_id = BTreeMap::new();
    let mut by_label = BTreeMap::new();
    for b in &norm {
        let id = b.id.trim().to_ascii_lowercase();
        by_id.insert(id, b.clone());
        by_label.insert(format_custom_blend_label(b).to_ascii_lowercase(), b.clone());
    }
    let mut guard = CUSTOM_BLENDS.write();
    guard.list = norm;
    guard.by_id = by_id;
    guard.by_label = by_label;
}

/// Returns a copy of all currently registered custom voice blends.
pub fn custom_voice_blends() -> Vec<CustomVoiceBlend> {
    CUSTOM_BLENDS.read().list.clone()
}

/// Resolves a custom or auto-generated voice blend by canonical ID or formatted display label.
pub fn custom_voice_blend_by_id(voice_id_or_label: &str) -> Option<CustomVoiceBlend> {
    let s = voice_id_or_label.trim();
    if s.is_empty() {
        return None;
    }
    let lower = s.to_ascii_lowercase();
    {
        let guard = CUSTOM_BLENDS.read();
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
    }
    auto_voice_blend_by_id(voice_id_or_label)
}

/// Returns the baked-in pitch offset in semitones for a registered custom voice blend,
/// or `0.0` for standard voices and unpitched blends.
pub fn custom_blend_pitch(voice_id_or_label: &str) -> f32 {
    custom_voice_blend_by_id(voice_id_or_label)
        .map(|b| tc_config::clamp_pitch_semitones(b.pitch))
        .unwrap_or(0.0)
}

/// Returns voice options for registered manual blends belonging to `family`.
pub fn custom_voice_options_for_family(family: &str) -> Vec<OwnedVoiceOption> {
    let fam = canonical_blend_family(family);
    if fam.is_empty() {
        return Vec::new();
    }
    CUSTOM_BLENDS
        .read()
        .list
        .iter()
        .filter(|b| canonical_blend_family(&b.family) == fam)
        .map(|b| OwnedVoiceOption {
            id: b.id.clone(),
            label: format_custom_blend_label(b),
            sid_v019: 0,
            sid_v10: 0,
        })
        .collect()
}

/// Returns deduplicated voice options for registered manual blends whose parent family
/// is included in `enabled_models`.
pub fn custom_voice_options_for_models<S: AsRef<str>>(
    enabled_models: &[S],
) -> Vec<OwnedVoiceOption> {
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
    CUSTOM_BLENDS
        .read()
        .list
        .iter()
        .filter(|b| enabled_fam.contains(canonical_blend_family(&b.family)))
        .map(|b| OwnedVoiceOption {
            id: b.id.clone(),
            label: format_custom_blend_label(b),
            sid_v019: 0,
            sid_v10: 0,
        })
        .collect()
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SourceFileStamp {
    pub size: u64,
    pub mod_time_unix_nano: i128,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CompiledBlendEntry {
    pub id: String,
    pub voice_a: String,
    pub voice_b: String,
    pub weight_b: f32,
    pub sid: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct BlendManifest {
    pub family: String,
    pub base_speakers: usize,
    pub total_speakers: usize,
    pub source_files: BTreeMap<String, SourceFileStamp>,
    pub entries: Vec<CompiledBlendEntry>,
}

/// Paths and speaker-ID mappings for a family's compiled blended assets.
#[derive(Debug, Clone)]
pub struct PreparedBlends {
    pub family: String,
    pub base_speakers: usize,
    pub total_speakers: usize,
    pub blended_voices_path: PathBuf,
    pub blended_fp32_model_path: Option<PathBuf>,
    pub blended_int8_model_path: Option<PathBuf>,
    pub speaker_map: BTreeMap<String, i32>,
}

fn file_stamp(path: &Path) -> Result<SourceFileStamp> {
    let meta = fs::metadata(path)?;
    let nanos = meta
        .modified()
        .ok()
        .and_then(|t| t.duration_since(UNIX_EPOCH).ok())
        .map(|d| d.as_nanos() as i128)
        .unwrap_or(0);
    Ok(SourceFileStamp {
        size: meta.len(),
        mod_time_unix_nano: nanos,
    })
}

/// Materializes derived blended voice assets (and thin external-data ONNX wrappers for Kokoro)
/// inside `model_dir` for all saved blends matching `family` plus an optional transient preview.
/// When no blends apply to `family`, stale derived artifacts are removed and `Ok(None)` is returned.
pub fn prepare_family_blends(
    family: &str,
    model_dir: &Path,
    blends: &[CustomVoiceBlend],
    preview: Option<&CustomVoiceBlend>,
) -> Result<Option<PreparedBlends>> {
    let fam = canonical_blend_family(family);
    if fam.is_empty() || model_dir.as_os_str().is_empty() {
        return Ok(None);
    }

    let norm = normalize_custom_voice_blends(blends);
    let mut active: Vec<CustomVoiceBlend> = norm
        .into_iter()
        .filter(|b| canonical_blend_family(&b.family) == fam)
        .collect();
    if let Some(p) = preview {
        if canonical_blend_family(&p.family) == fam {
            active.push(make_preview_blend(p)?);
        }
    }

    if active.is_empty() {
        cleanup_derived_blends(fam, model_dir);
        return Ok(None);
    }

    match fam {
        MODEL_KOKORO => prepare_kokoro_blends(model_dir, &active).map(Some),
        MODEL_SUPERTONIC => prepare_supertonic_blends(model_dir, &active).map(Some),
        _ => Ok(None),
    }
}

fn cleanup_derived_blends(family: &str, model_dir: &Path) {
    let files: &[&str] = match family {
        MODEL_KOKORO => &[
            BLENDS_MANIFEST_FILE_NAME,
            KOKORO_BLENDED_VOICES_NAME,
            KOKORO_BLENDED_FP32_MODEL_NAME,
            KOKORO_BLENDED_INT8_MODEL_NAME,
        ],
        MODEL_SUPERTONIC => &[BLENDS_MANIFEST_FILE_NAME, SUPERTONIC_BLENDED_VOICE_NAME],
        _ => &[],
    };
    for f in files {
        let _ = fs::remove_file(model_dir.join(f));
    }
}

fn prepare_kokoro_blends(model_dir: &Path, active: &[CustomVoiceBlend]) -> Result<PreparedBlends> {
    let voices_path = model_dir.join("voices.bin");
    let voices_stamp = file_stamp(&voices_path)?;
    if voices_stamp.size == 0 || voices_stamp.size % KOKORO_BYTES_PER_SP as u64 != 0 {
        return Err(TtsError::Invalid(format!(
            "unexpected kokoro voices.bin size {}",
            voices_stamp.size
        )));
    }
    let base_count = (voices_stamp.size / KOKORO_BYTES_PER_SP as u64) as usize;

    let fp32_path = model_dir.join("model.onnx");
    let int8_path = model_dir.join("model.int8.onnx");
    let has_fp32 = fp32_path.is_file();
    let has_int8 = int8_path.is_file();
    if !has_fp32 && !has_int8 {
        return Err(TtsError::ModelNotFound(format!(
            "no kokoro ONNX model found in {}",
            model_dir.display()
        )));
    }

    let mut stamps = BTreeMap::new();
    stamps.insert("voices.bin".to_string(), voices_stamp);
    let mut meta_model_path = None;
    if has_fp32 {
        stamps.insert("model.onnx".to_string(), file_stamp(&fp32_path)?);
        meta_model_path = Some(fp32_path.clone());
    }
    if has_int8 {
        stamps.insert("model.int8.onnx".to_string(), file_stamp(&int8_path)?);
        if meta_model_path.is_none() {
            meta_model_path = Some(int8_path.clone());
        }
    }

    let mut entries = Vec::with_capacity(active.len());
    let mut speaker_map = BTreeMap::new();
    for (i, b) in active.iter().enumerate() {
        let sid = (base_count + i) as i32;
        entries.push(CompiledBlendEntry {
            id: b.id.clone(),
            voice_a: b.voice_a.clone(),
            voice_b: b.voice_b.clone(),
            weight_b: b.weight_b,
            sid,
        });
        speaker_map.insert(b.id.to_ascii_lowercase(), sid);
    }

    let blended_voices_path = model_dir.join(KOKORO_BLENDED_VOICES_NAME);
    let blended_fp32_model_path = has_fp32.then(|| model_dir.join(KOKORO_BLENDED_FP32_MODEL_NAME));
    let blended_int8_model_path = has_int8.then(|| model_dir.join(KOKORO_BLENDED_INT8_MODEL_NAME));

    let mut required_files = vec![blended_voices_path.clone()];
    if let Some(ref p) = blended_fp32_model_path {
        required_files.push(p.clone());
    }
    if let Some(ref p) = blended_int8_model_path {
        required_files.push(p.clone());
    }

    let total_speakers = base_count + entries.len();
    let manifest_path = model_dir.join(BLENDS_MANIFEST_FILE_NAME);
    if manifest_matches(
        &manifest_path,
        MODEL_KOKORO,
        base_count,
        total_speakers,
        &stamps,
        &entries,
        &required_files,
    ) {
        return Ok(PreparedBlends {
            family: MODEL_KOKORO.to_string(),
            base_speakers: base_count,
            total_speakers,
            blended_voices_path,
            blended_fp32_model_path,
            blended_int8_model_path,
            speaker_map,
        });
    }

    let model_speakers = meta_model_path
        .as_deref()
        .and_then(|p| read_onnx_speaker_map(p).ok().flatten());
    write_blended_kokoro_voices_file(
        &voices_path,
        &blended_voices_path,
        base_count,
        &entries,
        model_speakers.as_ref(),
    )?;

    if let Some(ref dst) = blended_fp32_model_path {
        write_thin_external_onnx(&fp32_path, dst, total_speakers as i32)?;
    } else {
        let _ = fs::remove_file(model_dir.join(KOKORO_BLENDED_FP32_MODEL_NAME));
    }
    if let Some(ref dst) = blended_int8_model_path {
        write_thin_external_onnx(&int8_path, dst, total_speakers as i32)?;
    } else {
        let _ = fs::remove_file(model_dir.join(KOKORO_BLENDED_INT8_MODEL_NAME));
    }

    let manifest = BlendManifest {
        family: MODEL_KOKORO.to_string(),
        base_speakers: base_count,
        total_speakers,
        source_files: stamps,
        entries,
    };
    write_blend_manifest(&manifest_path, &manifest)?;

    Ok(PreparedBlends {
        family: MODEL_KOKORO.to_string(),
        base_speakers: base_count,
        total_speakers,
        blended_voices_path,
        blended_fp32_model_path,
        blended_int8_model_path,
        speaker_map,
    })
}

fn prepare_supertonic_blends(
    model_dir: &Path,
    active: &[CustomVoiceBlend],
) -> Result<PreparedBlends> {
    let voice_path = model_dir.join("voice.bin");
    let voice_stamp = file_stamp(&voice_path)?;
    let src_data = fs::read(&voice_path)?;
    let (dims, ttl_floats_per_sp, dp_floats_per_sp) = parse_supertonic_voice_header(&src_data)?;
    let base_count = dims[0] as usize;

    let mut stamps = BTreeMap::new();
    stamps.insert("voice.bin".to_string(), voice_stamp);

    let mut entries = Vec::with_capacity(active.len());
    let mut speaker_map = BTreeMap::new();
    for (i, b) in active.iter().enumerate() {
        let sid = (base_count + i) as i32;
        entries.push(CompiledBlendEntry {
            id: b.id.clone(),
            voice_a: b.voice_a.clone(),
            voice_b: b.voice_b.clone(),
            weight_b: b.weight_b,
            sid,
        });
        speaker_map.insert(b.id.to_ascii_lowercase(), sid);
    }

    let total_speakers = base_count + entries.len();
    let blended_voice_path = model_dir.join(SUPERTONIC_BLENDED_VOICE_NAME);
    let manifest_path = model_dir.join(BLENDS_MANIFEST_FILE_NAME);
    if manifest_matches(
        &manifest_path,
        MODEL_SUPERTONIC,
        base_count,
        total_speakers,
        &stamps,
        &entries,
        std::slice::from_ref(&blended_voice_path),
    ) {
        return Ok(PreparedBlends {
            family: MODEL_SUPERTONIC.to_string(),
            base_speakers: base_count,
            total_speakers,
            blended_voices_path: blended_voice_path,
            blended_fp32_model_path: None,
            blended_int8_model_path: None,
            speaker_map,
        });
    }

    write_blended_supertonic_voices_data(
        &src_data,
        dims,
        ttl_floats_per_sp,
        dp_floats_per_sp,
        &blended_voice_path,
        &entries,
    )?;

    let manifest = BlendManifest {
        family: MODEL_SUPERTONIC.to_string(),
        base_speakers: base_count,
        total_speakers,
        source_files: stamps,
        entries,
    };
    write_blend_manifest(&manifest_path, &manifest)?;

    Ok(PreparedBlends {
        family: MODEL_SUPERTONIC.to_string(),
        base_speakers: base_count,
        total_speakers,
        blended_voices_path: blended_voice_path,
        blended_fp32_model_path: None,
        blended_int8_model_path: None,
        speaker_map,
    })
}

fn manifest_matches(
    manifest_path: &Path,
    family: &str,
    base_speakers: usize,
    total_speakers: usize,
    stamps: &BTreeMap<String, SourceFileStamp>,
    entries: &[CompiledBlendEntry],
    required_files: &[PathBuf],
) -> bool {
    if required_files.iter().any(|f| !f.is_file()) {
        return false;
    }
    let Ok(data) = fs::read(manifest_path) else {
        return false;
    };
    let Ok(m) = serde_json::from_slice::<BlendManifest>(&data) else {
        return false;
    };
    if m.family != family || m.base_speakers != base_speakers || m.total_speakers != total_speakers
    {
        return false;
    }
    if m.source_files != *stamps || m.entries.len() != entries.len() {
        return false;
    }
    for (got, want) in m.entries.iter().zip(entries.iter()) {
        if got.id != want.id
            || got.voice_a != want.voice_a
            || got.voice_b != want.voice_b
            || got.sid != want.sid
            || (got.weight_b - want.weight_b).abs() > 1e-6
        {
            return false;
        }
    }
    true
}

fn write_blend_manifest(path: &Path, manifest: &BlendManifest) -> Result<()> {
    let data = serde_json::to_vec_pretty(manifest)?;
    atomic_write_file(path, &data)
}

fn write_blended_kokoro_voices_file(
    src_path: &Path,
    dst_path: &Path,
    base_count: usize,
    entries: &[CompiledBlendEntry],
    model_speakers: Option<&BTreeMap<String, i32>>,
) -> Result<()> {
    let src_data = fs::read(src_path)?;
    if src_data.len() != base_count * KOKORO_BYTES_PER_SP {
        return Err(TtsError::Invalid(format!(
            "unexpected voices.bin size {} (expected {})",
            src_data.len(),
            base_count * KOKORO_BYTES_PER_SP
        )));
    }

    let mut out = vec![0u8; src_data.len() + entries.len() * KOKORO_BYTES_PER_SP];
    out[..src_data.len()].copy_from_slice(&src_data);

    for (i, entry) in entries.iter().enumerate() {
        let sid_a = resolve_kokoro_speaker_id(&entry.voice_a, base_count as i32, model_speakers);
        let sid_b = resolve_kokoro_speaker_id(&entry.voice_b, base_count as i32, model_speakers);
        if sid_a < 0 || sid_a as usize >= base_count || sid_b < 0 || sid_b as usize >= base_count {
            return Err(TtsError::Invalid(format!(
                "kokoro speaker IDs ({sid_a}, {sid_b}) out of range [0, {base_count})"
            )));
        }
        let off_a = sid_a as usize * KOKORO_BYTES_PER_SP;
        let off_b = sid_b as usize * KOKORO_BYTES_PER_SP;
        let dst_off = src_data.len() + i * KOKORO_BYTES_PER_SP;
        blend_float32_slices(
            &src_data[off_a..off_a + KOKORO_BYTES_PER_SP],
            &src_data[off_b..off_b + KOKORO_BYTES_PER_SP],
            &mut out[dst_off..dst_off + KOKORO_BYTES_PER_SP],
            KOKORO_FLOATS_PER_SP,
            entry.weight_b,
        );
    }

    atomic_write_file(dst_path, &out)
}

pub(crate) fn parse_supertonic_voice_header(src_data: &[u8]) -> Result<([i64; 6], usize, usize)> {
    const HEADER_BYTES: usize = 6 * 8;
    if src_data.len() < HEADER_BYTES {
        return Err(TtsError::Invalid(
            "supertonic voice.bin too small".to_string(),
        ));
    }
    let mut dims = [0i64; 6];
    for (i, d) in dims.iter_mut().enumerate() {
        *d = u64::from_le_bytes(src_data[i * 8..i * 8 + 8].try_into().unwrap()) as i64;
    }
    if dims[0] <= 0
        || dims[0] != dims[3]
        || dims[1] <= 0
        || dims[2] <= 0
        || dims[4] <= 0
        || dims[5] <= 0
    {
        return Err(TtsError::Invalid(format!(
            "invalid supertonic voice.bin header dims: {dims:?}"
        )));
    }
    let base_count = dims[0] as usize;
    let ttl_floats_per_sp = (dims[1] * dims[2]) as usize;
    let dp_floats_per_sp = (dims[4] * dims[5]) as usize;
    let expected = HEADER_BYTES + base_count * (ttl_floats_per_sp + dp_floats_per_sp) * 4;
    if src_data.len() != expected {
        return Err(TtsError::Invalid(format!(
            "unexpected supertonic voice.bin size {} (expected {expected})",
            src_data.len()
        )));
    }
    Ok((dims, ttl_floats_per_sp, dp_floats_per_sp))
}

fn write_blended_supertonic_voices_data(
    src_data: &[u8],
    dims: [i64; 6],
    ttl_floats_per_sp: usize,
    dp_floats_per_sp: usize,
    dst_path: &Path,
    entries: &[CompiledBlendEntry],
) -> Result<()> {
    const HEADER_BYTES: usize = 6 * 8;
    let base_count = dims[0] as usize;
    let total_count = base_count + entries.len();

    let ttl_bytes_per_sp = ttl_floats_per_sp * 4;
    let dp_bytes_per_sp = dp_floats_per_sp * 4;
    let total_ttl_src = base_count * ttl_bytes_per_sp;
    let total_dp_src = base_count * dp_bytes_per_sp;

    let ttl_start = HEADER_BYTES;
    let dp_start = HEADER_BYTES + total_ttl_src;

    let mut new_dims = dims;
    new_dims[0] = total_count as i64;
    new_dims[3] = total_count as i64;

    let mut out = vec![0u8; HEADER_BYTES + total_count * (ttl_bytes_per_sp + dp_bytes_per_sp)];
    for (i, d) in new_dims.iter().enumerate() {
        out[i * 8..i * 8 + 8].copy_from_slice(&(*d as u64).to_le_bytes());
    }

    let out_ttl_start = HEADER_BYTES;
    out[out_ttl_start..out_ttl_start + total_ttl_src]
        .copy_from_slice(&src_data[ttl_start..ttl_start + total_ttl_src]);

    let out_dp_start = out_ttl_start + total_count * ttl_bytes_per_sp;
    out[out_dp_start..out_dp_start + total_dp_src]
        .copy_from_slice(&src_data[dp_start..dp_start + total_dp_src]);

    for (i, entry) in entries.iter().enumerate() {
        let sid_a = resolve_family_speaker_id(MODEL_SUPERTONIC, &entry.voice_a, base_count as i32);
        let sid_b = resolve_family_speaker_id(MODEL_SUPERTONIC, &entry.voice_b, base_count as i32);
        if sid_a < 0 || sid_a as usize >= base_count || sid_b < 0 || sid_b as usize >= base_count {
            return Err(TtsError::Invalid(format!(
                "supertonic speaker IDs ({sid_a}, {sid_b}) out of range [0, {base_count})"
            )));
        }
        let sa = sid_a as usize;
        let sb = sid_b as usize;
        let ttl_dst = out_ttl_start + total_ttl_src + i * ttl_bytes_per_sp;
        blend_float32_slices(
            &src_data[ttl_start + sa * ttl_bytes_per_sp..ttl_start + (sa + 1) * ttl_bytes_per_sp],
            &src_data[ttl_start + sb * ttl_bytes_per_sp..ttl_start + (sb + 1) * ttl_bytes_per_sp],
            &mut out[ttl_dst..ttl_dst + ttl_bytes_per_sp],
            ttl_floats_per_sp,
            entry.weight_b,
        );
        let dp_dst = out_dp_start + total_dp_src + i * dp_bytes_per_sp;
        blend_float32_slices(
            &src_data[dp_start + sa * dp_bytes_per_sp..dp_start + (sa + 1) * dp_bytes_per_sp],
            &src_data[dp_start + sb * dp_bytes_per_sp..dp_start + (sb + 1) * dp_bytes_per_sp],
            &mut out[dp_dst..dp_dst + dp_bytes_per_sp],
            dp_floats_per_sp,
            entry.weight_b,
        );
    }

    atomic_write_file(dst_path, &out)
}

fn blend_float32_slices(
    a_bytes: &[u8],
    b_bytes: &[u8],
    dst_bytes: &mut [u8],
    count: usize,
    weight_b: f32,
) {
    let wb = clamp_blend_weight(weight_b);
    let wa = 1.0 - wb;
    for i in 0..count {
        let off = i * 4;
        let a = f32::from_le_bytes(a_bytes[off..off + 4].try_into().unwrap());
        let b = f32::from_le_bytes(b_bytes[off..off + 4].try_into().unwrap());
        dst_bytes[off..off + 4].copy_from_slice(&(wa * a + wb * b).to_le_bytes());
    }
}

pub(crate) fn atomic_write_file(dst_path: &Path, data: &[u8]) -> Result<()> {
    let parent = dst_path.parent().unwrap_or_else(|| Path::new("."));
    let base = dst_path
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or("tmp");
    let nanos = std::time::SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    let tmp_path = parent.join(format!("{base}.{nanos}.tmp"));
    let write_res = (|| -> io::Result<()> {
        let mut f = File::create(&tmp_path)?;
        f.write_all(data)?;
        f.sync_all()?;
        Ok(())
    })();
    if let Err(e) = write_res {
        let _ = fs::remove_file(&tmp_path);
        return Err(TtsError::Io(e));
    }
    if let Err(e) = fs::rename(&tmp_path, dst_path) {
        let _ = fs::remove_file(&tmp_path);
        return Err(TtsError::Io(e));
    }
    Ok(())
}

/// Streams `src_path` and writes a lightweight ONNX `ModelProto` wrapper to `dst_path`
/// with `metadata_props["n_speakers"]` updated to `new_num_speakers` and large graph initializers
/// referenced via ONNX `EXTERNAL` data offsets into `src_path.file_name()`.
pub fn write_thin_external_onnx(
    src_path: &Path,
    dst_path: &Path,
    new_num_speakers: i32,
) -> Result<()> {
    if new_num_speakers <= 0 {
        return Err(TtsError::Invalid(format!(
            "invalid n_speakers {new_num_speakers}"
        )));
    }
    let mut in_file = File::open(src_path)?;
    let total_size = in_file.metadata()?.len();
    let src_base = src_path
        .file_name()
        .and_then(|n| n.to_str())
        .ok_or_else(|| TtsError::Invalid("source ONNX path missing filename".to_string()))?
        .to_string();

    let parent = dst_path.parent().unwrap_or_else(|| Path::new("."));
    let base = dst_path
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or("onnx");
    let nanos = std::time::SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    let tmp_path = parent.join(format!("{base}.{nanos}.tmp"));

    let res = (|| -> Result<()> {
        let out_file = File::create(&tmp_path)?;
        let mut bw = BufWriter::with_capacity(256 * 1024, out_file);
        let mut saw_num_speakers = false;
        let mut varint_buf = Vec::with_capacity(16);

        let mut pos = 0u64;
        while pos < total_size {
            let field_start = pos;
            let (tag, tag_bytes) = read_varint_at(&mut in_file, pos)?;
            pos += tag_bytes as u64;
            let field_num = tag >> 3;
            let wire_type = tag & 0x7;

            match wire_type {
                0 => {
                    let (_, val_bytes) = read_varint_at(&mut in_file, pos)?;
                    pos += val_bytes as u64;
                    copy_onnx_range(&mut bw, &mut in_file, field_start, pos - field_start)?;
                }
                1 => {
                    pos += 8;
                    copy_onnx_range(&mut bw, &mut in_file, field_start, pos - field_start)?;
                }
                5 => {
                    pos += 4;
                    copy_onnx_range(&mut bw, &mut in_file, field_start, pos - field_start)?;
                }
                2 => {
                    let (length, len_bytes) = read_varint_at(&mut in_file, pos)?;
                    pos += len_bytes as u64;
                    let payload_start = pos;
                    pos += length;
                    if pos > total_size {
                        return Err(TtsError::Invalid(format!(
                            "ONNX field {field_num} exceeds EOF"
                        )));
                    }

                    match field_num {
                        7 => {
                            let graph_bytes = rebuild_onnx_graph_external(
                                &mut in_file,
                                payload_start,
                                length,
                                &src_base,
                            )?;
                            varint_buf.clear();
                            encode_uvarint(&mut varint_buf, tag);
                            encode_uvarint(&mut varint_buf, graph_bytes.len() as u64);
                            bw.write_all(&varint_buf)?;
                            bw.write_all(&graph_bytes)?;
                        }
                        14 => {
                            let mut entry_buf = vec![0u8; length as usize];
                            read_full_at(&mut in_file, payload_start, &mut entry_buf)?;
                            let (k, _) = parse_onnx_string_entry(&entry_buf)?;
                            if k == "n_speakers" {
                                saw_num_speakers = true;
                                let patched = encode_onnx_string_entry(
                                    "n_speakers",
                                    &new_num_speakers.to_string(),
                                );
                                varint_buf.clear();
                                encode_uvarint(&mut varint_buf, tag);
                                encode_uvarint(&mut varint_buf, patched.len() as u64);
                                bw.write_all(&varint_buf)?;
                                bw.write_all(&patched)?;
                            } else {
                                copy_onnx_range(
                                    &mut bw,
                                    &mut in_file,
                                    field_start,
                                    pos - field_start,
                                )?;
                            }
                        }
                        _ => {
                            copy_onnx_range(&mut bw, &mut in_file, field_start, pos - field_start)?;
                        }
                    }
                }
                _ => {
                    return Err(TtsError::Invalid(format!(
                        "unsupported ONNX wire type {wire_type} at {field_start}"
                    )));
                }
            }
        }

        if !saw_num_speakers {
            return Err(TtsError::Invalid(
                "source ONNX ModelProto missing metadata_props['n_speakers']".to_string(),
            ));
        }
        bw.flush()?;
        Ok(())
    })();

    if let Err(e) = res {
        let _ = fs::remove_file(&tmp_path);
        return Err(e);
    }
    if let Err(e) = fs::rename(&tmp_path, dst_path) {
        let _ = fs::remove_file(&tmp_path);
        return Err(TtsError::Io(e));
    }
    Ok(())
}

fn rebuild_onnx_graph_external<R: Read + Seek>(
    r: &mut R,
    start: u64,
    length: u64,
    src_base: &str,
) -> Result<Vec<u8>> {
    let end = start + length;
    let mut out = Vec::new();
    let mut pos = start;

    while pos < end {
        let field_start = pos;
        let (tag, tag_bytes) = read_varint_at(r, pos)?;
        pos += tag_bytes as u64;
        let field_num = tag >> 3;
        let wire_type = tag & 0x7;

        match wire_type {
            0 => {
                let (_, vb) = read_varint_at(r, pos)?;
                pos += vb as u64;
                append_onnx_range(&mut out, r, field_start, pos - field_start)?;
            }
            1 => {
                pos += 8;
                append_onnx_range(&mut out, r, field_start, pos - field_start)?;
            }
            5 => {
                pos += 4;
                append_onnx_range(&mut out, r, field_start, pos - field_start)?;
            }
            2 => {
                let (flen, lb) = read_varint_at(r, pos)?;
                pos += lb as u64;
                let payload_start = pos;
                pos += flen;
                if pos > end {
                    return Err(TtsError::Invalid(
                        "ONNX GraphProto field exceeds boundary".to_string(),
                    ));
                }

                if field_num == 5 {
                    if let Some(new_tensor) =
                        externalize_onnx_tensor(r, payload_start, flen, src_base)?
                    {
                        encode_uvarint(&mut out, tag);
                        encode_uvarint(&mut out, new_tensor.len() as u64);
                        out.extend_from_slice(&new_tensor);
                        continue;
                    }
                }
                append_onnx_range(&mut out, r, field_start, pos - field_start)?;
            }
            _ => {
                return Err(TtsError::Invalid(format!(
                    "invalid ONNX GraphProto wire type {wire_type}"
                )));
            }
        }
    }

    Ok(out)
}

fn externalize_onnx_tensor<R: Read + Seek>(
    r: &mut R,
    start: u64,
    length: u64,
    src_base: &str,
) -> Result<Option<Vec<u8>>> {
    let end = start + length;
    let mut raw_info: Option<(u64, u64)> = None;
    let mut kept = Vec::new();
    let mut pos = start;

    while pos < end {
        let field_start = pos;
        let (tag, tag_bytes) = read_varint_at(r, pos)?;
        pos += tag_bytes as u64;
        let field_num = tag >> 3;
        let wire_type = tag & 0x7;

        match wire_type {
            0 => {
                let (_, vb) = read_varint_at(r, pos)?;
                pos += vb as u64;
            }
            1 => pos += 8,
            5 => pos += 4,
            2 => {
                let (flen, lb) = read_varint_at(r, pos)?;
                pos += lb as u64;
                let payload_start = pos;
                pos += flen;
                if pos > end {
                    return Err(TtsError::Invalid(
                        "ONNX TensorProto field exceeds boundary".to_string(),
                    ));
                }
                if field_num == 9 && flen >= MIN_EXTERNAL_BYTES {
                    raw_info = Some((payload_start, flen));
                    continue;
                }
            }
            _ => {
                return Err(TtsError::Invalid(format!(
                    "invalid ONNX TensorProto wire type {wire_type}"
                )));
            }
        }

        if field_num == 13 || field_num == 14 {
            continue;
        }
        kept.push((field_start, pos - field_start));
    }

    let Some((raw_offset, raw_len)) = raw_info else {
        return Ok(None);
    };

    let mut out = Vec::new();
    for (offset, size) in kept {
        append_onnx_range(&mut out, r, offset, size)?;
    }

    // Field 14: data_location = 1 (EXTERNAL)
    encode_uvarint(&mut out, 14 << 3);
    encode_uvarint(&mut out, 1);

    let off_str = raw_offset.to_string();
    let len_str = raw_len.to_string();
    for (k, v) in [
        ("location", src_base),
        ("offset", off_str.as_str()),
        ("length", len_str.as_str()),
    ] {
        let entry = encode_onnx_string_entry(k, v);
        encode_uvarint(&mut out, (13 << 3) | 2);
        encode_uvarint(&mut out, entry.len() as u64);
        out.extend_from_slice(&entry);
    }

    Ok(Some(out))
}

fn read_full_at<R: Read + Seek>(r: &mut R, offset: u64, dst: &mut [u8]) -> io::Result<()> {
    r.seek(SeekFrom::Start(offset))?;
    r.read_exact(dst)
}

fn copy_onnx_range<W: Write, R: Read + Seek>(
    w: &mut W,
    r: &mut R,
    offset: u64,
    size: u64,
) -> io::Result<()> {
    if size == 0 {
        return Ok(());
    }
    r.seek(SeekFrom::Start(offset))?;
    let mut take = r.take(size);
    io::copy(&mut take, w)?;
    Ok(())
}

fn append_onnx_range<R: Read + Seek>(
    dst: &mut Vec<u8>,
    r: &mut R,
    offset: u64,
    size: u64,
) -> io::Result<()> {
    if size == 0 {
        return Ok(());
    }
    let old_len = dst.len();
    dst.resize(old_len + size as usize, 0);
    read_full_at(r, offset, &mut dst[old_len..])
}
