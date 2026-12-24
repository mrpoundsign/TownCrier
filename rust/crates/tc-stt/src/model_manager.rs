//! STT & Silero VAD model directory resolution, fail-closed SHA-256 verification,
//! GGML & `.tar.bz2` archive downloading, manifest tracking, and update checking.
//!
//! Ported from Go `pkg/stt/model_manager.go`.

use std::collections::BTreeMap;
use std::fs::{self, File};
use std::io::{self, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicI64, Ordering};
use std::sync::Arc;
use std::time::Duration;

use bzip2::read::BzDecoder;
use chrono::Utc;
use futures_util::StreamExt;
use once_cell::sync::Lazy;
use parking_lot::{Mutex, RwLock};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use tar::{Archive, EntryType};
use tokio::sync::watch;

use crate::engine::{model_spec_by_id, normalize_model_family};
use crate::error::{Result, SttError};

pub const DEFAULT_ASR_MODELS_RELEASE_API_URL: &str =
    "https://api.github.com/repos/k2-fsa/sherpa-onnx/releases/tags/asr-models";

pub const SILERO_VAD_URL: &str =
    "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx";
pub const SILERO_VAD_SHA256: &str =
    "9e2449e1087496d8d4caba907f23e0bd3f78d91fa552479bb9c23ac09cbb1fd6";
pub const SILERO_VAD_SIZE: i64 = 643_854;

/// Progress callback reporting `(current_bytes, total_bytes)`.
pub type DownloadProgressFunc = Arc<dyn Fn(i64, i64) + Send + Sync>;

/// Optional per-model URL/SHA-256/size overrides (used in tests and custom mirrors).
#[derive(Debug, Clone, Default)]
pub struct ModelSpecOverride {
    pub ggml_file: Option<String>,
    pub ggml_url: Option<String>,
    pub ggml_sha256: Option<String>,
    pub ggml_size: Option<i64>,
    pub archive_url: Option<String>,
    pub archive_sha256: Option<String>,
    pub archive_size: Option<i64>,
}

/// Configurable upstream STT model endpoints and digests.
#[derive(Debug, Clone)]
pub struct SttEndpoints {
    pub silero_vad_url: String,
    pub silero_vad_sha256: String,
    pub silero_vad_size: i64,
    pub release_api_url: String,
    pub spec_overrides: BTreeMap<String, ModelSpecOverride>,
}

impl Default for SttEndpoints {
    fn default() -> Self {
        Self {
            silero_vad_url: SILERO_VAD_URL.to_string(),
            silero_vad_sha256: SILERO_VAD_SHA256.to_string(),
            silero_vad_size: SILERO_VAD_SIZE,
            release_api_url: DEFAULT_ASR_MODELS_RELEASE_API_URL.to_string(),
            spec_overrides: BTreeMap::new(),
        }
    }
}

impl SttEndpoints {
    pub fn spec_override_mut(&mut self, family: &str) -> Option<&mut ModelSpecOverride> {
        let norm = normalize_model_family(family).to_string();
        Some(self.spec_overrides.entry(norm).or_default())
    }
}

#[derive(Debug, Clone)]
struct ResolvedModelSpec {
    id: &'static str,
    ggml_file: String,
    ggml_url: String,
    ggml_sha256: String,
    ggml_size: i64,
    archive_url: String,
    archive_sha256: String,
    archive_size: i64,
}

fn resolve_effective_spec(family: &str, ep: &SttEndpoints) -> Result<ResolvedModelSpec> {
    let base = model_spec_by_id(family).ok_or_else(|| {
        SttError::ModelNotFound(format!("unsupported STT model family {family:?}"))
    })?;
    let ov = ep.spec_overrides.get(base.id);
    Ok(ResolvedModelSpec {
        id: base.id,
        ggml_file: ov
            .and_then(|o| o.ggml_file.clone())
            .unwrap_or_else(|| base.ggml_file.to_string()),
        ggml_url: ov
            .and_then(|o| o.ggml_url.clone())
            .unwrap_or_else(|| base.ggml_url.to_string()),
        ggml_sha256: ov
            .and_then(|o| o.ggml_sha256.clone())
            .unwrap_or_else(|| base.ggml_sha256.to_string()),
        ggml_size: ov.and_then(|o| o.ggml_size).unwrap_or(base.ggml_size),
        archive_url: ov
            .and_then(|o| o.archive_url.clone())
            .unwrap_or_else(|| base.archive_url.to_string()),
        archive_sha256: ov
            .and_then(|o| o.archive_sha256.clone())
            .unwrap_or_else(|| base.archive_sha256.to_string()),
        archive_size: ov.and_then(|o| o.archive_size).unwrap_or(base.archive_size),
    })
}

static ENDPOINTS: Lazy<RwLock<SttEndpoints>> = Lazy::new(|| RwLock::new(SttEndpoints::default()));
static MANIFEST_LOCK: Lazy<Mutex<()>> = Lazy::new(|| Mutex::new(()));
static STT_HTTP_CLIENT: Lazy<reqwest::Client> = Lazy::new(tc_tts::new_download_http_client);

#[cfg(test)]
tokio::task_local! {
    static TASK_LOCAL_ENDPOINTS: SttEndpoints;
}

/// Returns the active [`SttEndpoints`] (task-local override in tests, global otherwise).
pub fn current_stt_endpoints() -> SttEndpoints {
    #[cfg(test)]
    if let Ok(ep) = TASK_LOCAL_ENDPOINTS.try_with(Clone::clone) {
        return ep;
    }
    ENDPOINTS.read().clone()
}

/// Overrides global [`SttEndpoints`].
pub fn set_stt_endpoints(endpoints: SttEndpoints) {
    *ENDPOINTS.write() = endpoints;
}

#[cfg(test)]
pub(crate) async fn with_test_stt_endpoints<F: std::future::Future>(
    endpoints: SttEndpoints,
    fut: F,
) -> F::Output {
    TASK_LOCAL_ENDPOINTS.scope(endpoints, fut).await
}

/// Resolves the local cache directory for offline STT & VAD models.
///
/// In `#[cfg(test)]`, strictly isolated under `std::env::temp_dir()` so tests NEVER touch
/// real `%LOCALAPPDATA%` or `~/.cache` directories.
pub fn default_stt_model_dir() -> PathBuf {
    #[cfg(test)]
    {
        std::env::temp_dir()
            .join("tc-stt-test-isolated")
            .join("com.github.mrpoundsign.towncrier")
            .join("models")
            .join("stt")
    }
    #[cfg(not(test))]
    {
        let kokoro_dir = tc_tts::default_model_dir();
        kokoro_dir
            .parent()
            .map(|p| p.join("stt"))
            .unwrap_or_else(|| PathBuf::from("models").join("stt"))
    }
}

fn effective_base_dir(base_stt_dir: &Path) -> PathBuf {
    if base_stt_dir.as_os_str().is_empty() {
        default_stt_model_dir()
    } else {
        base_stt_dir.to_path_buf()
    }
}

/// Returns the file path to `silero_vad.onnx` inside `base_stt_dir`.
pub fn vad_model_path(base_stt_dir: &Path) -> PathBuf {
    effective_base_dir(base_stt_dir).join("silero_vad.onnx")
}

/// Returns the subdirectory path for a specific Whisper model family inside `base_stt_dir`.
pub fn model_family_dir(base_stt_dir: &Path, family: &str) -> PathBuf {
    effective_base_dir(base_stt_dir).join(normalize_model_family(family))
}

/// Returns `true` when `p` exists as a regular non-empty file.
pub fn file_exists_non_empty(p: &Path) -> bool {
    fs::metadata(p).is_ok_and(|m| m.is_file() && m.len() > 0)
}

/// Reports whether `silero_vad.onnx` is present in `base_stt_dir`.
pub fn is_vad_installed(base_stt_dir: &Path) -> bool {
    #[cfg(test)]
    if base_stt_dir.as_os_str().is_empty() {
        return false;
    }
    file_exists_non_empty(&vad_model_path(base_stt_dir))
}

/// Resolved legacy `sherpa-onnx` Whisper ONNX file paths.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct WhisperOnnxFiles {
    pub encoder_path: PathBuf,
    pub decoder_path: PathBuf,
    pub tokens_path: PathBuf,
    pub using_fp: bool,
}

/// Locates encoder, decoder, and tokens files for `family` inside `base_stt_dir`.
pub fn resolve_whisper_files(
    base_stt_dir: &Path,
    family: &str,
    prefer_fp: bool,
) -> Result<WhisperOnnxFiles> {
    let spec = model_spec_by_id(family)
        .ok_or_else(|| SttError::ModelNotFound(format!("unknown model family {family:?}")))?;
    let dir = model_family_dir(base_stt_dir, spec.id);

    let tokens_path = [
        format!("{}-tokens.txt", spec.prefix),
        "tokens.txt".to_string(),
    ]
    .into_iter()
    .map(|name| dir.join(name))
    .find(|p| file_exists_non_empty(p))
    .ok_or_else(|| {
        SttError::ModelNotFound(format!(
            "missing {}-tokens.txt in {}",
            spec.prefix,
            dir.display()
        ))
    })?;

    let fp_enc = dir.join(format!("{}-encoder.onnx", spec.prefix));
    let fp_dec = dir.join(format!("{}-decoder.onnx", spec.prefix));
    let int8_enc = dir.join(format!("{}-encoder.int8.onnx", spec.prefix));
    let int8_dec = dir.join(format!("{}-decoder.int8.onnx", spec.prefix));

    let has_fp = file_exists_non_empty(&fp_enc) && file_exists_non_empty(&fp_dec);
    let has_int8 = file_exists_non_empty(&int8_enc) && file_exists_non_empty(&int8_dec);

    if prefer_fp && has_fp {
        return Ok(WhisperOnnxFiles {
            encoder_path: fp_enc,
            decoder_path: fp_dec,
            tokens_path,
            using_fp: true,
        });
    }
    if has_int8 {
        return Ok(WhisperOnnxFiles {
            encoder_path: int8_enc,
            decoder_path: int8_dec,
            tokens_path,
            using_fp: false,
        });
    }
    if has_fp {
        return Ok(WhisperOnnxFiles {
            encoder_path: fp_enc,
            decoder_path: fp_dec,
            tokens_path,
            using_fp: true,
        });
    }

    Err(SttError::ModelNotFound(format!(
        "missing whisper {} encoder/decoder ONNX files in {}",
        spec.prefix,
        dir.display()
    )))
}

/// Returns the target file path for the quantized GGML Whisper model of `family`.
pub fn ggml_model_path(base_stt_dir: &Path, family: &str) -> Result<PathBuf> {
    let ep = current_stt_endpoints();
    let spec = resolve_effective_spec(family, &ep)?;
    if spec.ggml_file.trim().is_empty() {
        return Err(SttError::ModelNotFound(format!(
            "model family {family:?} has no GGML file configured"
        )));
    }
    Ok(model_family_dir(base_stt_dir, spec.id).join(spec.ggml_file))
}

fn has_ggml_file(base_stt_dir: &Path, family: &str, ep: &SttEndpoints) -> bool {
    let Ok(spec) = resolve_effective_spec(family, ep) else {
        return false;
    };
    if spec.ggml_file.trim().is_empty() {
        return false;
    }
    file_exists_non_empty(&model_family_dir(base_stt_dir, spec.id).join(spec.ggml_file))
}

/// Reports whether both `silero_vad.onnx` and the GGML Whisper model exist in `base_stt_dir`.
pub fn is_ggml_model_installed(base_stt_dir: &Path, family: &str) -> bool {
    let ep = current_stt_endpoints();
    is_vad_installed(base_stt_dir) && has_ggml_file(base_stt_dir, family, &ep)
}

/// Reports whether `silero_vad.onnx` and legacy `sherpa-onnx` Whisper ONNX files exist.
pub fn is_sherpa_model_installed(base_stt_dir: &Path, family: &str) -> bool {
    is_vad_installed(base_stt_dir) && resolve_whisper_files(base_stt_dir, family, false).is_ok()
}

/// Reports whether `silero_vad.onnx` and either GGML or legacy ONNX Whisper weights are installed.
pub fn is_model_installed(base_stt_dir: &Path, family: &str) -> bool {
    is_ggml_model_installed(base_stt_dir, family) || is_sherpa_model_installed(base_stt_dir, family)
}

/// Records installed STT asset SHA-256 digests in `<dir>/.manifest.json`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct ModelManifest {
    #[serde(default)]
    pub assets: BTreeMap<String, String>,
    #[serde(default)]
    pub installed_at: String,
}

fn is_valid_sha256_hex(s: &str) -> bool {
    s.len() == 64 && hex::decode(s).is_ok()
}

fn url_basename(asset_url: &str) -> String {
    let stripped = asset_url.split('?').next().unwrap_or(asset_url);
    stripped.rsplit('/').next().unwrap_or(stripped).to_string()
}

/// Removes the leading archive directory component and rejects path traversal.
pub fn strip_top_level_archive_dir(tar_entry_name: &str) -> Option<String> {
    let normalized = tar_entry_name.replace('\\', "/");
    let trimmed = normalized.trim_start_matches('/');
    if trimmed.is_empty() || trimmed == "." {
        return None;
    }

    let mut clean_parts: Vec<&str> = Vec::new();
    for part in trimmed.split('/') {
        if part.is_empty() || part == "." {
            continue;
        }
        if part == ".." {
            return None;
        }
        clean_parts.push(part);
    }

    if clean_parts.len() < 2 {
        return None;
    }
    let rel = clean_parts[1..].join("/");
    if rel.is_empty() || rel == "." {
        None
    } else {
        Some(rel)
    }
}

fn record_manifest_hash(dir: &Path, asset_name: &str, sha256_hex: &str) {
    if dir.as_os_str().is_empty() || asset_name.is_empty() || sha256_hex.is_empty() {
        return;
    }
    let _guard = MANIFEST_LOCK.lock();
    let manifest_path = dir.join(".manifest.json");
    let mut m: ModelManifest = fs::read(&manifest_path)
        .ok()
        .and_then(|data| serde_json::from_slice(&data).ok())
        .unwrap_or_default();
    m.assets
        .insert(asset_name.to_string(), sha256_hex.to_ascii_lowercase());
    m.installed_at = Utc::now().to_rfc3339();
    if let Ok(data) = serde_json::to_vec_pretty(&m) {
        let _ = fs::write(&manifest_path, data);
    }
}

/// Loads the recorded `.manifest.json` from an STT directory.
pub fn read_model_manifest(dir: &Path) -> Result<ModelManifest> {
    if dir.as_os_str().is_empty() {
        return Err(SttError::Other("empty stt model directory".to_string()));
    }
    let _guard = MANIFEST_LOCK.lock();
    let data = fs::read(dir.join(".manifest.json"))?;
    let m: ModelManifest = serde_json::from_slice(&data)?;
    Ok(m)
}

fn is_cancelled(cancel: &Option<watch::Receiver<bool>>) -> bool {
    cancel.as_ref().is_some_and(|rx| *rx.borrow())
}

async fn verify_download_sha256(
    name: &str,
    asset_url: &str,
    expected_sha256: &str,
    computed_hex: &str,
    ep: &SttEndpoints,
) -> Result<()> {
    let mut expected = expected_sha256
        .trim()
        .to_ascii_lowercase()
        .trim_start_matches("sha256:")
        .to_string();
    if expected.is_empty() {
        expected = fetch_remote_asset_sha256(asset_url, ep).await;
    }
    if expected.is_empty() {
        return Err(SttError::ChecksumMismatch(format!(
            "({name}): missing required SHA-256 verification digest"
        )));
    }
    if computed_hex.eq_ignore_ascii_case(&expected) {
        return Ok(());
    }
    if asset_url.starts_with("https://huggingface.co/")
        || asset_url.starts_with("https://github.com/k2-fsa/sherpa-onnx/")
    {
        let remote_digest = fetch_remote_asset_sha256(asset_url, ep).await;
        if is_valid_sha256_hex(&remote_digest) && computed_hex.eq_ignore_ascii_case(&remote_digest)
        {
            return Ok(());
        }
    }
    Err(SttError::ChecksumMismatch(format!(
        "({name}): expected {expected}, got {computed_hex}"
    )))
}

async fn fetch_remote_asset_sha256(asset_url: &str, ep: &SttEndpoints) -> String {
    let d = fetch_huggingface_lfs_digest(asset_url).await;
    if is_valid_sha256_hex(&d) {
        return d;
    }
    let d = fetch_github_asr_release_digest(asset_url, ep).await;
    if is_valid_sha256_hex(&d) {
        return d;
    }
    String::new()
}

async fn fetch_huggingface_lfs_digest(asset_url: &str) -> String {
    if !asset_url.starts_with("https://huggingface.co/") && !asset_url.contains("/ggml-") {
        return String::new();
    }
    let Ok(client) = reqwest::Client::builder()
        .connect_timeout(Duration::from_secs(8))
        .timeout(Duration::from_secs(8))
        .redirect(reqwest::redirect::Policy::none())
        .build()
    else {
        return String::new();
    };
    let Ok(resp) = client.head(asset_url).send().await else {
        return String::new();
    };
    for hdr in ["X-Linked-Etag", "X-Repo-Commit-Sha256", "ETag"] {
        if let Some(val) = resp.headers().get(hdr).and_then(|v| v.to_str().ok()) {
            let clean = val
                .trim()
                .trim_matches('"')
                .to_ascii_lowercase()
                .trim_start_matches("sha256:")
                .to_string();
            if is_valid_sha256_hex(&clean) {
                return clean;
            }
        }
    }
    String::new()
}

async fn fetch_github_asr_release_digest(asset_url: &str, ep: &SttEndpoints) -> String {
    const PREFIX: &str = "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/";
    if ep.release_api_url == DEFAULT_ASR_MODELS_RELEASE_API_URL && !asset_url.starts_with(PREFIX) {
        return String::new();
    }
    let target_name = url_basename(asset_url);
    if target_name.is_empty() || target_name == "." {
        return String::new();
    }

    let Ok(resp) = STT_HTTP_CLIENT
        .get(&ep.release_api_url)
        .header("Accept", "application/vnd.github+json")
        .timeout(Duration::from_secs(10))
        .send()
        .await
    else {
        return String::new();
    };
    if !resp.status().is_success() {
        return String::new();
    }

    #[derive(Deserialize)]
    struct ReleaseAsset {
        name: String,
        #[serde(default)]
        digest: String,
    }
    #[derive(Deserialize)]
    struct Release {
        #[serde(default)]
        assets: Vec<ReleaseAsset>,
    }

    let Ok(body) = resp.bytes().await else {
        return String::new();
    };
    let slice = if body.len() > (4 << 20) {
        &body[..4 << 20]
    } else {
        &body
    };
    let Ok(release) = serde_json::from_slice::<Release>(slice) else {
        return String::new();
    };
    for asset in release.assets {
        if asset.name == target_name {
            return asset
                .digest
                .trim()
                .to_ascii_lowercase()
                .trim_start_matches("sha256:")
                .to_string();
        }
    }
    String::new()
}

/// Ensures `silero_vad.onnx` is downloaded and SHA-256 verified inside `base_stt_dir`.
pub async fn ensure_vad_model(base_stt_dir: &Path) -> Result<()> {
    let dir = effective_base_dir(base_stt_dir);
    if is_vad_installed(&dir) {
        return Ok(());
    }
    fs::create_dir_all(&dir)?;
    let ep = current_stt_endpoints();
    let total = Arc::new(AtomicI64::new(ep.silero_vad_size));
    download_single_asset(
        None,
        "silero_vad",
        &ep.silero_vad_url,
        &ep.silero_vad_sha256,
        ep.silero_vad_size,
        &vad_model_path(&dir),
        &total,
        None,
        &ep,
    )
    .await
}

/// Downloads and installs `silero_vad.onnx` and the requested Whisper model family.
pub async fn download_model(
    base_stt_dir: &Path,
    family: &str,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    download_model_internal(None, base_stt_dir, family, false, on_progress).await
}

/// Downloads with cancellation support and strict fail-closed SHA-256 verification.
pub async fn download_model_with_context(
    cancel: Option<watch::Receiver<bool>>,
    base_stt_dir: &Path,
    family: &str,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    download_model_internal(cancel, base_stt_dir, family, false, on_progress).await
}

/// Downloads (or updates in-place) `silero_vad.onnx` and the requested Whisper model
/// even if already installed.
pub async fn force_download_model_with_context(
    cancel: Option<watch::Receiver<bool>>,
    base_stt_dir: &Path,
    family: &str,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    download_model_internal(cancel, base_stt_dir, family, true, on_progress).await
}

async fn download_model_internal(
    cancel: Option<watch::Receiver<bool>>,
    base_stt_dir: &Path,
    family: &str,
    force_whisper: bool,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    if is_cancelled(&cancel) {
        return Err(SttError::Cancelled);
    }

    let dir = effective_base_dir(base_stt_dir);
    let ep = current_stt_endpoints();
    let spec = resolve_effective_spec(family, &ep)?;

    let use_ggml = !spec.ggml_url.trim().is_empty() && !spec.ggml_file.trim().is_empty();
    if !force_whisper {
        if use_ggml {
            if is_vad_installed(&dir) && has_ggml_file(&dir, spec.id, &ep) {
                return Ok(());
            }
        } else if is_sherpa_model_installed(&dir, spec.id) {
            return Ok(());
        }
    }

    fs::create_dir_all(&dir)?;

    let need_vad = !is_vad_installed(&dir);
    let (need_whisper, whisper_expected_bytes) = if use_ggml {
        (
            force_whisper || !has_ggml_file(&dir, spec.id, &ep),
            spec.ggml_size,
        )
    } else {
        let missing = resolve_whisper_files(&dir, spec.id, false).is_err();
        (force_whisper || missing, spec.archive_size)
    };

    let mut total_expected = 0i64;
    if need_vad {
        total_expected += ep.silero_vad_size;
    }
    if need_whisper {
        total_expected += whisper_expected_bytes;
    }
    if total_expected == 0 {
        return Ok(());
    }

    let downloaded_bytes = Arc::new(AtomicI64::new(0));
    let total_atomic = Arc::new(AtomicI64::new(total_expected));
    let prog_mu = Arc::new(Mutex::new(()));

    let report_progress: Option<Arc<dyn Fn(i64) + Send + Sync>> = on_progress.map(|cb| {
        let db = downloaded_bytes.clone();
        let ta = total_atomic.clone();
        let pm = prog_mu.clone();
        Arc::new(move |delta: i64| {
            let cur = db.fetch_add(delta, Ordering::SeqCst) + delta;
            let _g = pm.lock();
            let tot = cur.max(ta.load(Ordering::SeqCst));
            cb(cur, tot);
        }) as Arc<dyn Fn(i64) + Send + Sync>
    });

    if need_vad {
        download_single_asset(
            cancel.clone(),
            "silero_vad",
            &ep.silero_vad_url,
            &ep.silero_vad_sha256,
            ep.silero_vad_size,
            &vad_model_path(&dir),
            &total_atomic,
            report_progress.clone(),
            &ep,
        )
        .await?;
    }

    if need_whisper {
        let family_dir = model_family_dir(&dir, spec.id);
        if use_ggml {
            let ggml_path = family_dir.join(&spec.ggml_file);
            download_single_asset(
                cancel,
                spec.id,
                &spec.ggml_url,
                &spec.ggml_sha256,
                spec.ggml_size,
                &ggml_path,
                &total_atomic,
                report_progress,
                &ep,
            )
            .await?;
        } else {
            download_and_extract_tar_bz2(
                cancel,
                spec.id,
                &spec.archive_url,
                &spec.archive_sha256,
                spec.archive_size,
                &family_dir,
                &total_atomic,
                report_progress,
                &ep,
            )
            .await?;
        }
    }

    if use_ggml && !(is_vad_installed(&dir) && has_ggml_file(&dir, spec.id, &ep)) {
        return Err(SttError::Other(format!(
            "stt model download finished but GGML files are still missing for {} in {}",
            spec.id,
            dir.display()
        )));
    }
    if !(is_vad_installed(&dir)
        && (has_ggml_file(&dir, spec.id, &ep)
            || resolve_whisper_files(&dir, spec.id, false).is_ok()))
    {
        return Err(SttError::Other(format!(
            "stt model installation finished but required files are still missing for {} in {}",
            spec.id,
            dir.display()
        )));
    }
    Ok(())
}

#[allow(clippy::too_many_arguments)]
async fn download_single_asset(
    cancel: Option<watch::Receiver<bool>>,
    name: &str,
    asset_url: &str,
    expected_sha256: &str,
    expected_size: i64,
    target_path: &Path,
    total_atomic: &AtomicI64,
    on_bytes_read: Option<Arc<dyn Fn(i64) + Send + Sync>>,
    ep: &SttEndpoints,
) -> Result<()> {
    if is_cancelled(&cancel) {
        return Err(SttError::Cancelled);
    }

    let resp = STT_HTTP_CLIENT
        .get(asset_url)
        .send()
        .await
        .map_err(|e| SttError::Http(format!("download {name}: {e}")))?;

    if !resp.status().is_success() {
        return Err(SttError::Http(format!(
            "download {name} failed with HTTP status {}",
            resp.status().as_u16()
        )));
    }

    if let Some(cl) = resp.content_length() {
        let cl_i64 = cl as i64;
        if cl_i64 > 0 && expected_size > 0 && cl_i64 != expected_size {
            total_atomic.fetch_add(cl_i64 - expected_size, Ordering::SeqCst);
        }
    }

    let parent = target_path.parent().unwrap_or_else(|| Path::new("."));
    fs::create_dir_all(parent)?;

    let stage_path = PathBuf::from(format!("{}.part", target_path.display()));
    let mut file = File::create(&stage_path)?;
    let mut hasher = Sha256::new();
    let mut stream = resp.bytes_stream();

    let result: Result<()> = async {
        while let Some(chunk_res) = stream.next().await {
            if is_cancelled(&cancel) {
                return Err(SttError::Cancelled);
            }
            let chunk = chunk_res.map_err(|e| SttError::Http(format!("read {name}: {e}")))?;
            hasher.update(&chunk);
            file.write_all(&chunk)?;
            if let Some(ref cb) = on_bytes_read {
                cb(chunk.len() as i64);
            }
        }
        file.flush()?;
        Ok(())
    }
    .await;
    drop(file);

    if let Err(e) = result {
        let _ = fs::remove_file(&stage_path);
        return Err(e);
    }

    let computed = hex::encode(hasher.finalize());
    if let Err(e) = verify_download_sha256(name, asset_url, expected_sha256, &computed, ep).await {
        let _ = fs::remove_file(&stage_path);
        return Err(e);
    }

    fs::rename(&stage_path, target_path)?;
    record_manifest_hash(parent, &url_basename(asset_url), &computed);
    Ok(())
}

#[allow(clippy::too_many_arguments)]
async fn download_and_extract_tar_bz2(
    cancel: Option<watch::Receiver<bool>>,
    name: &str,
    archive_url: &str,
    expected_sha256: &str,
    expected_size: i64,
    dest_dir: &Path,
    total_atomic: &AtomicI64,
    on_bytes_read: Option<Arc<dyn Fn(i64) + Send + Sync>>,
    ep: &SttEndpoints,
) -> Result<()> {
    if is_cancelled(&cancel) {
        return Err(SttError::Cancelled);
    }

    let resp = STT_HTTP_CLIENT
        .get(archive_url)
        .send()
        .await
        .map_err(|e| SttError::Http(format!("download {name} archive: {e}")))?;

    if !resp.status().is_success() {
        return Err(SttError::Http(format!(
            "download {name} archive failed with HTTP status {}",
            resp.status().as_u16()
        )));
    }

    if let Some(cl) = resp.content_length() {
        let cl_i64 = cl as i64;
        if cl_i64 > 0 && expected_size > 0 && cl_i64 != expected_size {
            total_atomic.fetch_add(cl_i64 - expected_size, Ordering::SeqCst);
        }
    }

    fs::create_dir_all(dest_dir)?;

    let archive_stage = dest_dir.join(format!(".{name}.tar.bz2.part"));
    let mut tmp_file = File::create(&archive_stage)?;
    let mut hasher = Sha256::new();
    let mut stream = resp.bytes_stream();

    let dl_res: Result<()> = async {
        while let Some(chunk_res) = stream.next().await {
            if is_cancelled(&cancel) {
                return Err(SttError::Cancelled);
            }
            let chunk = chunk_res.map_err(|e| SttError::Http(format!("read {name}: {e}")))?;
            hasher.update(&chunk);
            tmp_file.write_all(&chunk)?;
            if let Some(ref cb) = on_bytes_read {
                cb(chunk.len() as i64);
            }
        }
        tmp_file.flush()?;
        Ok(())
    }
    .await;
    drop(tmp_file);

    if let Err(e) = dl_res {
        let _ = fs::remove_file(&archive_stage);
        return Err(e);
    }

    let computed = hex::encode(hasher.finalize());
    if let Err(e) = verify_download_sha256(name, archive_url, expected_sha256, &computed, ep).await
    {
        let _ = fs::remove_file(&archive_stage);
        return Err(e);
    }

    let dest_owned = dest_dir.to_path_buf();
    let archive_owned = archive_stage.clone();
    let name_owned = name.to_string();

    let extract_res = tokio::task::spawn_blocking(move || -> Result<()> {
        let f = File::open(&archive_owned)?;
        let bz = BzDecoder::new(f);
        let mut archive = Archive::new(bz);
        let mut staged: Vec<(PathBuf, PathBuf)> = Vec::new();

        let entries = archive.entries()?;
        for entry_res in entries {
            let mut entry = entry_res?;
            let path_str = entry.path()?.to_string_lossy().to_string();
            let Some(rel_path) = strip_top_level_archive_dir(&path_str) else {
                continue;
            };
            let target_path = dest_owned.join(&rel_path);
            match entry.header().entry_type() {
                EntryType::Directory => {
                    fs::create_dir_all(&target_path)?;
                }
                EntryType::Regular => {
                    if let Some(parent) = target_path.parent() {
                        fs::create_dir_all(parent)?;
                    }
                    let stage_path =
                        PathBuf::from(format!("{}.{}.part", target_path.display(), name_owned));
                    let mut out = File::create(&stage_path)?;
                    if let Err(e) = io::copy(&mut entry, &mut out) {
                        drop(out);
                        let _ = fs::remove_file(&stage_path);
                        for (sp, _) in &staged {
                            let _ = fs::remove_file(sp);
                        }
                        return Err(e.into());
                    }
                    staged.push((stage_path, target_path));
                }
                _ => {}
            }
        }

        for (sp, tp) in staged {
            fs::rename(&sp, &tp)?;
        }
        Ok(())
    })
    .await
    .map_err(|e| SttError::Other(format!("extract task join error: {e}")))?;

    let _ = fs::remove_file(&archive_stage);
    extract_res?;

    record_manifest_hash(dest_dir, &url_basename(archive_url), &computed);
    Ok(())
}

/// Checks whether an installed GGML Whisper model has a newer SHA-256 digest available.
pub async fn check_stt_model_update(base_stt_dir: &Path, family: &str) -> (bool, String, String) {
    let ep = current_stt_endpoints();
    let Ok(spec) = resolve_effective_spec(family, &ep) else {
        return (false, String::new(), String::new());
    };
    if !(is_vad_installed(base_stt_dir) && has_ggml_file(base_stt_dir, spec.id, &ep)) {
        return (false, String::new(), String::new());
    }
    let fam_dir = model_family_dir(base_stt_dir, spec.id);
    let local_sha = read_model_manifest(&fam_dir)
        .ok()
        .and_then(|m| m.assets.get(&spec.ggml_file).cloned())
        .map(|s| s.trim().to_ascii_lowercase())
        .unwrap_or_default();

    let mut remote_sha = spec.ggml_sha256.trim().to_ascii_lowercase();
    let live_sha = fetch_remote_asset_sha256(&spec.ggml_url, &ep).await;
    if is_valid_sha256_hex(&live_sha) {
        remote_sha = live_sha;
    }

    if !local_sha.is_empty()
        && !remote_sha.is_empty()
        && !local_sha.eq_ignore_ascii_case(&remote_sha)
    {
        return (true, local_sha, remote_sha);
    }
    (false, local_sha, remote_sha)
}
