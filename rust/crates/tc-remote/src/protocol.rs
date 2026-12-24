//! Wire protocol types, constants, errors, PCM framing, endpoint normalization,
//! and content-addressed voice blend IDs.
//!
//! Ported from Go `pkg/remote/protocol.go`.

use std::collections::BTreeMap;
use std::io::{self, Read, Write};
use std::time::Duration;

use serde::{Deserialize, Serialize};
use tc_config::{CustomVoiceBlend, MAX_CUSTOM_VOICE_BLENDS};
use thiserror::Error;

/// Default HTTP port for the TownCrier remote processing worker.
pub const DEFAULT_PORT: u16 = 8770;
/// Default UDP port for LAN server discovery.
pub const DEFAULT_DISCOVERY_PORT: u16 = 8771;

/// UDP probe payload broadcast by desktop clients.
pub const DISCOVERY_MAGIC: &str = "TOWNCRIER_REMOTE_DISCOVER";
/// UDP probe payload used by primary workers to find peer-only workers.
pub const PEER_DISCOVERY_MAGIC: &str = "TOWNCRIER_PEER_DISCOVER";
/// Legacy LAN TTS UDP probe payload still accepted by workers.
pub const LEGACY_DISCOVERY_MAGIC: &str = "TOWNCRIER_TTS_DISCOVER";

/// Canonical default Whisper model family served when none is configured.
pub const DEFAULT_STT_MODEL: &str = "whisper_turbo";

/// Required zero-client idle window before automatic updates apply (1 hour).
pub const DEFAULT_UPDATE_IDLE_DURATION: Duration = Duration::from_secs(3600);
/// Hard ceiling on active or persisted custom voice blends on a server.
pub const DEFAULT_MAX_CUSTOM_BLENDS: usize = MAX_CUSTOM_VOICE_BLENDS;
/// Default unreferenced idle lifetime before a custom blend is evicted (24 hours).
pub const DEFAULT_BLEND_IDLE_DURATION: Duration = Duration::from_secs(86400);

// Server lifecycle states.
pub const STATE_LOADING: &str = "loading";
pub const STATE_UPDATING: &str = "updating";
pub const STATE_READY: &str = "ready";
pub const STATE_ERROR: &str = "error";
pub const STATE_OFFLINE: &str = "offline";

// Model kinds tracked in `InfoResponse::models`.
pub const MODEL_KIND_TTS: &str = "tts";
pub const MODEL_KIND_STT: &str = "stt";
pub const MODEL_KIND_TRANSLATE: &str = "translate";

// Per-model lifecycle statuses.
pub const MODEL_STATUS_NOT_INSTALLED: &str = "not_installed";
pub const MODEL_STATUS_QUEUED: &str = "queued";
pub const MODEL_STATUS_DOWNLOADING: &str = "downloading";
pub const MODEL_STATUS_LOADING: &str = "loading";
pub const MODEL_STATUS_READY: &str = "ready";
pub const MODEL_STATUS_UPDATING: &str = "updating";
pub const MODEL_STATUS_ERROR: &str = "error";

/// Safety cap per PCM frame chunk: 16M samples (~64 MB).
pub const MAX_PCM_FRAME_SAMPLES: usize = 16 * 1024 * 1024;

/// Errors returned by `tc-remote` client, server, and protocol helpers.
#[derive(Debug, Error)]
pub enum RemoteError {
    #[error("remote server is offline")]
    ServerOffline,
    #[error("remote server is offline: {0}")]
    ServerOfflineDetail(String),
    #[error("unauthorized: invalid remote auth token")]
    Unauthorized,
    #[error("requested remote model is not ready")]
    ModelNotReady,
    #[error("remote client is closed")]
    ClientClosed,
    #[error("custom voice blend limit reached")]
    BlendLimitReached,
    #[error("operation canceled")]
    Canceled,
    #[error("request timed out")]
    Timeout,
    #[error("invalid endpoint: {0}")]
    InvalidEndpoint(String),
    #[error("invalid pcm frame: {0}")]
    InvalidFrame(String),
    #[error("io error: {0}")]
    Io(#[from] io::Error),
    #[error("json error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("http error: {0}")]
    Http(String),
    #[error("{0}")]
    Other(String),
}

impl RemoteError {
    /// Returns `true` when this error represents an unreachable/offline server.
    pub fn is_offline(&self) -> bool {
        matches!(self, Self::ServerOffline | Self::ServerOfflineDetail(_))
    }
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

fn is_zero_i64(v: &i64) -> bool {
    *v == 0
}

fn is_false(v: &bool) -> bool {
    !*v
}

/// Processing subsystems configured on a remote worker.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct Capabilities {
    pub tts: bool,
    pub stt: bool,
    pub translate: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub llm: bool,
}

/// Optional GPU name and VRAM telemetry from the remote worker.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct GpuInfo {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub vram_used_mb: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub vram_total_mb: i32,
}

/// Live installation, load, and update status of a single model on the worker.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct ModelState {
    pub kind: String,
    pub id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub display_name: String,
    pub status: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub progress_pct: i32,
    pub loaded: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub provider: String,
    #[serde(skip_serializing_if = "is_false")]
    pub update_available: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub update_reason: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub installed_at: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub error: String,
}

/// Returns the canonical map key (`"kind:id"`) for [`InfoResponse::models`].
pub fn model_key(kind: &str, id: &str) -> String {
    format!(
        "{}:{}",
        kind.trim().to_ascii_lowercase(),
        id.trim().to_ascii_lowercase()
    )
}

/// Remote worker health, capabilities, GPU telemetry, and per-model state.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct InfoResponse {
    pub state: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub message: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub version: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub provider: String,
    pub capabilities: Capabilities,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub gpu: Option<GpuInfo>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub loaded_families: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub allowed_tts_models: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub voices: Vec<String>,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub num_speakers: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub stt_model: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub translate_model: String,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub models: BTreeMap<String, ModelState>,
    pub active_clients: i32,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub idle_seconds: i64,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub update_idle_seconds: i64,
    #[serde(skip_serializing_if = "is_false")]
    pub updates_pending: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub active_blends: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub max_blends: i32,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub blend_idle_seconds: i64,
}

/// Lists the models and custom voice blends a connected client wants ready on the server.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct EnsureModelsRequest {
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub tts_models: Vec<String>,
    #[serde(skip_serializing_if = "is_false")]
    pub ensure_stt: bool,
    /// Legacy field ignored by server in favor of its configured `stt_model`.
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub stt_models: Vec<String>,
    #[serde(skip_serializing_if = "is_false")]
    pub ensure_translate: bool,
    /// Legacy field ignored by server in favor of its configured `translate_model`.
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub translate_models: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub custom_blends: Vec<CustomVoiceBlend>,
}

/// JSON payload sent to `POST /v1/tts/synthesize` (and `/v1/synthesize`).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct SynthesizeRequest {
    pub text: String,
    pub voice_id: String,
    pub speed: f32,
    pub stream: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub blend: Option<CustomVoiceBlend>,
}

/// JSON payload returned by `POST /v1/stt/transcribe`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct SttTranscribeResponse {
    pub text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub raw_text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub detected_lang: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub provider: String,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub audio_duration_ms: i64,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub latency_ms: i64,
}

/// JSON payload sent to `POST /v1/translate`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct TranslateRequest {
    pub text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub source_lang: String,
    pub target_lang: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub target_langs: Vec<String>,
    /// Legacy field ignored by server in favor of its configured `translate_model`.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub model: String,
    #[serde(skip_serializing_if = "is_false")]
    pub force_translate: bool,
}

/// JSON payload returned by `POST /v1/translate`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct TranslateResponse {
    pub translated_text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub source_lang: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub provider: String,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub translations: BTreeMap<String, String>,
}

/// One role/content turn in `POST /v1/llm/chat`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct LlmChatMessage {
    pub role: String,
    pub content: String,
}

/// JSON payload sent to `POST /v1/llm/chat`.
///
/// Model selection is strictly server-owned; clients cannot request or override the chat model.
/// Requests always run at low priority so real-time TTS, STT, and translation preempt them.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct LlmChatRequest {
    pub messages: Vec<LlmChatMessage>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub temperature: Option<f64>,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub num_ctx: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub think: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub format_json: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub format_schema: Option<serde_json::Value>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub priority: String,
}

/// JSON payload returned by `POST /v1/llm/chat`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct LlmChatResponse {
    pub content: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub model: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub provider: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub prompt_tokens: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub eval_tokens: i32,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub latency_ms: i64,
}

/// JSON payload returned by a remote worker in response to UDP discovery.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct DiscoveryBeacon {
    pub name: String,
    pub port: u16,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub role: String,
    pub state: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub message: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub provider: String,
    pub capabilities: Capabilities,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub gpu: Option<GpuInfo>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub loaded_families: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub allowed_tts_models: Vec<String>,
    pub requires_auth: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub version: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
}

/// Normalizes a user-provided host/URL into an `http(s)` base URL without trailing slash.
pub fn normalize_endpoint(raw: &str) -> Result<String, RemoteError> {
    let mut s = raw.trim().to_string();
    if s.is_empty() {
        return Err(RemoteError::InvalidEndpoint(
            "remote endpoint URL is empty".to_string(),
        ));
    }
    if !s.contains("://") {
        s.insert_str(0, "http://");
    }
    while s.ends_with('/') {
        s.pop();
    }
    Ok(s)
}

/// Returns a deterministic, collision-free blend voice ID derived from the blend's
/// family, `voice_a`, `voice_b`, `weight_b`, and `gender`.
pub fn blend_content_id(b: &CustomVoiceBlend) -> String {
    let raw_fam = b.family.trim().to_ascii_lowercase();
    let (prefix, fam) = if raw_fam == "supertonic" {
        ("supertonic_blend:", "supertonic")
    } else {
        ("kokoro_blend:", "kokoro")
    };
    let mut w = b.weight_b as f64;
    if w.is_nan() || w.is_infinite() {
        w = 0.5;
    }
    w = w.clamp(0.0, 1.0);
    let payload = format!(
        "{fam}|{}|{}|{w:.4}|{}",
        b.voice_a.trim().to_ascii_lowercase(),
        b.voice_b.trim().to_ascii_lowercase(),
        b.gender.trim().to_ascii_lowercase(),
    );
    let sum = sha256(payload.as_bytes());
    format!("{prefix}h_{}", hex_encode(&sum[..6]))
}

/// Writes a binary float32 little-endian PCM chunk:
/// `[4B u32LE sampleRate][4B u32LE numSamples][f32LE samples...]`.
pub fn write_pcm_frame<W: Write>(
    w: &mut W,
    sample_rate: u32,
    samples: &[f32],
) -> Result<(), RemoteError> {
    if sample_rate == 0 {
        return Err(RemoteError::InvalidFrame(format!(
            "invalid sample rate: {sample_rate}"
        )));
    }
    if samples.len() > MAX_PCM_FRAME_SAMPLES {
        return Err(RemoteError::InvalidFrame(format!(
            "pcm frame too large: {} samples",
            samples.len()
        )));
    }
    let mut hdr = [0u8; 8];
    hdr[0..4].copy_from_slice(&sample_rate.to_le_bytes());
    hdr[4..8].copy_from_slice(&(samples.len() as u32).to_le_bytes());
    w.write_all(&hdr)?;
    if samples.is_empty() {
        return Ok(());
    }
    let mut buf = Vec::with_capacity(samples.len() * 4);
    for &s in samples {
        buf.extend_from_slice(&s.to_bits().to_le_bytes());
    }
    w.write_all(&buf)?;
    Ok(())
}

/// Encodes a single binary float32 little-endian PCM chunk into a `Vec<u8>`.
pub fn encode_pcm_frame(sample_rate: u32, samples: &[f32]) -> Result<Vec<u8>, RemoteError> {
    if sample_rate == 0 {
        return Err(RemoteError::InvalidFrame(format!(
            "invalid sample rate: {sample_rate}"
        )));
    }
    if samples.len() > MAX_PCM_FRAME_SAMPLES {
        return Err(RemoteError::InvalidFrame(format!(
            "pcm frame too large: {} samples",
            samples.len()
        )));
    }
    let mut out = Vec::with_capacity(8 + samples.len() * 4);
    out.extend_from_slice(&sample_rate.to_le_bytes());
    out.extend_from_slice(&(samples.len() as u32).to_le_bytes());
    for &s in samples {
        out.extend_from_slice(&s.to_bits().to_le_bytes());
    }
    Ok(out)
}

/// Reads a single binary float32 little-endian PCM chunk.
/// Returns `Ok(None)` when the stream ends cleanly at a frame boundary.
pub fn read_pcm_frame<R: Read>(r: &mut R) -> Result<Option<(Vec<f32>, u32)>, RemoteError> {
    let mut hdr = [0u8; 8];
    let mut read = 0usize;
    while read < 8 {
        match r.read(&mut hdr[read..]) {
            Ok(0) => {
                if read == 0 {
                    return Ok(None);
                }
                return Err(RemoteError::Io(io::Error::new(
                    io::ErrorKind::UnexpectedEof,
                    "truncated pcm frame header",
                )));
            }
            Ok(n) => read += n,
            Err(e) if e.kind() == io::ErrorKind::Interrupted => continue,
            Err(e) => return Err(RemoteError::Io(e)),
        }
    }
    let sample_rate = u32::from_le_bytes([hdr[0], hdr[1], hdr[2], hdr[3]]);
    let num_samples = u32::from_le_bytes([hdr[4], hdr[5], hdr[6], hdr[7]]) as usize;
    if sample_rate == 0 {
        return Err(RemoteError::InvalidFrame(format!(
            "invalid pcm frame sample rate: {sample_rate}"
        )));
    }
    if num_samples > MAX_PCM_FRAME_SAMPLES {
        return Err(RemoteError::InvalidFrame(format!(
            "invalid pcm frame sample count: {num_samples}"
        )));
    }
    if num_samples == 0 {
        return Ok(Some((Vec::new(), sample_rate)));
    }
    let mut buf = vec![0u8; num_samples * 4];
    r.read_exact(&mut buf)?;
    let mut samples = Vec::with_capacity(num_samples);
    for chunk in buf.as_chunks::<4>().0 {
        samples.push(f32::from_bits(u32::from_le_bytes(*chunk)));
    }
    Ok(Some((samples, sample_rate)))
}

/// Converts normalized `[-1.0, 1.0]` float32 samples into little-endian signed 16-bit PCM bytes.
pub fn encode_pcm16le(samples: &[f32]) -> Vec<u8> {
    let mut out = Vec::with_capacity(samples.len() * 2);
    for &s in samples {
        let clamped = s.clamp(-1.0, 1.0);
        let v = ((clamped as f64) * 32767.0).round() as i16;
        out.extend_from_slice(&v.to_le_bytes());
    }
    out
}

/// Converts little-endian signed 16-bit PCM bytes back into normalized float32 samples.
pub fn decode_pcm16le(data: &[u8]) -> Result<Vec<f32>, RemoteError> {
    if !data.len().is_multiple_of(2) {
        return Err(RemoteError::InvalidFrame(format!(
            "invalid pcm16 byte length: {}",
            data.len()
        )));
    }
    let mut out = Vec::with_capacity(data.len() / 2);
    for chunk in data.as_chunks::<2>().0 {
        let v = i16::from_le_bytes(*chunk);
        out.push(v as f32 / 32767.0);
    }
    Ok(out)
}

/// Maps a voice or blend ID (e.g. `"af_heart"`, `"supertonic:f1"`, `"supertonic_blend:h_abc"`)
/// to its canonical TTS model family ID.
pub fn infer_tts_family_from_voice(voice_id: &str) -> String {
    let mut s = voice_id.trim().to_ascii_lowercase();
    if let Some(open_idx) = s.rfind('(') {
        if s.ends_with(')') {
            let extracted = s[open_idx + 1..s.len() - 1].trim().to_string();
            if !extracted.is_empty() {
                s = extracted;
            }
        }
    }
    if let Some(colon_idx) = s.find(':') {
        if colon_idx > 0 {
            let prefix = &s[..colon_idx];
            match prefix {
                "kokoro" | "kokoro_intl" | "kokoro_blend" => return "kokoro".to_string(),
                "supertonic" | "supertonic_blend" => return "supertonic".to_string(),
                "kitten" | "kitten_mini" => return "kitten_mini".to_string(),
                "kitten_nano" | "piper" => return prefix.to_string(),
                _ => {}
            }
        }
    }
    "kokoro".to_string()
}

pub(crate) fn hex_encode(bytes: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for &b in bytes {
        out.push(HEX[(b >> 4) as usize] as char);
        out.push(HEX[(b & 0x0f) as usize] as char);
    }
    out
}

pub(crate) fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (&x, &y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

pub(crate) fn base64_decode_std(input: &str) -> Option<Vec<u8>> {
    fn val(b: u8) -> Option<u8> {
        match b {
            b'A'..=b'Z' => Some(b - b'A'),
            b'a'..=b'z' => Some(b - b'a' + 26),
            b'0'..=b'9' => Some(b - b'0' + 52),
            b'+' => Some(62),
            b'/' => Some(63),
            _ => None,
        }
    }
    let bytes: Vec<u8> = input
        .bytes()
        .filter(|b| !matches!(b, b' ' | b'\t' | b'\r' | b'\n'))
        .collect();
    if bytes.is_empty() {
        return Some(Vec::new());
    }
    if !bytes.len().is_multiple_of(4) {
        return None;
    }
    let mut out = Vec::with_capacity(bytes.len() / 4 * 3);
    for chunk in bytes.as_chunks::<4>().0 {
        let a = val(chunk[0])?;
        let b = val(chunk[1])?;
        out.push((a << 2) | (b >> 4));
        if chunk[2] != b'=' {
            let c = val(chunk[2])?;
            out.push((b << 4) | (c >> 2));
            if chunk[3] != b'=' {
                let d = val(chunk[3])?;
                out.push((c << 6) | d);
            }
        } else if chunk[3] != b'=' {
            return None;
        }
    }
    Some(out)
}

/// Pure-Rust FIPS 180-4 SHA-256 (avoids adding an external crate to `Cargo.lock`).
pub(crate) fn sha256(data: &[u8]) -> [u8; 32] {
    const K: [u32; 64] = [
        0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4,
        0xab1c5ed5, 0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe,
        0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f,
        0x4a7484aa, 0x5cb0a9dc, 0x76f988da, 0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7,
        0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967, 0x27b70a85, 0x2e1b2138, 0x4d2c6dfc,
        0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85, 0xa2bfe8a1, 0xa81a664b,
        0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070, 0x19a4c116,
        0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
        0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7,
        0xc67178f2,
    ];
    let mut h: [u32; 8] = [
        0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab,
        0x5be0cd19,
    ];

    let bit_len = (data.len() as u64) * 8;
    let mut msg = Vec::with_capacity((data.len() + 9).div_ceil(64) * 64);
    msg.extend_from_slice(data);
    msg.push(0x80);
    while (msg.len() % 64) != 56 {
        msg.push(0);
    }
    msg.extend_from_slice(&bit_len.to_be_bytes());

    for block in msg.as_chunks::<64>().0 {
        let mut w = [0u32; 64];
        for i in 0..16 {
            w[i] = u32::from_be_bytes([
                block[i * 4],
                block[i * 4 + 1],
                block[i * 4 + 2],
                block[i * 4 + 3],
            ]);
        }
        for i in 16..64 {
            let s0 = w[i - 15].rotate_right(7) ^ w[i - 15].rotate_right(18) ^ (w[i - 15] >> 3);
            let s1 = w[i - 2].rotate_right(17) ^ w[i - 2].rotate_right(19) ^ (w[i - 2] >> 10);
            w[i] = w[i - 16]
                .wrapping_add(s0)
                .wrapping_add(w[i - 7])
                .wrapping_add(s1);
        }
        let [mut a, mut b, mut c, mut d, mut e, mut f, mut g, mut hh] = h;
        for i in 0..64 {
            let s1 = e.rotate_right(6) ^ e.rotate_right(11) ^ e.rotate_right(25);
            let ch = (e & f) ^ ((!e) & g);
            let temp1 = hh
                .wrapping_add(s1)
                .wrapping_add(ch)
                .wrapping_add(K[i])
                .wrapping_add(w[i]);
            let s0 = a.rotate_right(2) ^ a.rotate_right(13) ^ a.rotate_right(22);
            let maj = (a & b) ^ (a & c) ^ (b & c);
            let temp2 = s0.wrapping_add(maj);

            hh = g;
            g = f;
            f = e;
            e = d.wrapping_add(temp1);
            d = c;
            c = b;
            b = a;
            a = temp1.wrapping_add(temp2);
        }
        h[0] = h[0].wrapping_add(a);
        h[1] = h[1].wrapping_add(b);
        h[2] = h[2].wrapping_add(c);
        h[3] = h[3].wrapping_add(d);
        h[4] = h[4].wrapping_add(e);
        h[5] = h[5].wrapping_add(f);
        h[6] = h[6].wrapping_add(g);
        h[7] = h[7].wrapping_add(hh);
    }

    let mut out = [0u8; 32];
    for (i, word) in h.iter().enumerate() {
        out[i * 4..i * 4 + 4].copy_from_slice(&word.to_be_bytes());
    }
    out
}

#[cfg(test)]
mod unit_tests {
    use super::*;

    #[test]
    fn test_sha256_vectors() {
        assert_eq!(
            hex_encode(&sha256(b"")),
            "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
        );
        assert_eq!(
            hex_encode(&sha256(b"abc")),
            "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
        );
    }

    #[test]
    fn test_infer_tts_family_and_normalize_endpoint() {
        assert_eq!(infer_tts_family_from_voice("af_heart"), "kokoro");
        assert_eq!(infer_tts_family_from_voice("supertonic:f1"), "supertonic");
        assert_eq!(
            infer_tts_family_from_voice("My Mix (supertonic_blend:h_1234)"),
            "supertonic"
        );
        assert_eq!(infer_tts_family_from_voice("kitten:k1"), "kitten_mini");
        assert_eq!(infer_tts_family_from_voice("piper:en_us"), "piper");

        assert_eq!(
            normalize_endpoint("192.168.1.5:8770/").unwrap(),
            "http://192.168.1.5:8770"
        );
        assert_eq!(
            normalize_endpoint("https://worker.local///").unwrap(),
            "https://worker.local"
        );
        assert!(normalize_endpoint("   ").is_err());
    }
}
