//! TTS model directory resolution, migration, parallel downloading, archive extraction
//! (`.tar.bz2`, `.tar.gz`, `.zip`), SHA-256 verification, and update checking.
//!
//! Ported from Go `pkg/tts/model_manager.go`.

use std::collections::BTreeMap;
use std::fs::{self, File};
use std::io::{self, Cursor, Read};
use std::path::{Component, Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicI64, Ordering};
use std::sync::Arc;
use std::time::Duration;

use bzip2::read::BzDecoder;
use chrono::Utc;
use flate2::read::GzDecoder;
use futures_util::StreamExt;
use once_cell::sync::Lazy;
use parking_lot::{Mutex, RwLock};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use crate::error::{Result, TtsError};
use crate::presets::{
    all_model_families, model_spec_by_id, MODEL_KITTEN_MINI, MODEL_KITTEN_NANO, MODEL_KOKORO,
    MODEL_KOKORO_INTL, MODEL_PIPER, MODEL_SUPERTONIC,
};

pub const DEFAULT_KOKORO_FP32_URL: &str =
    "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/kokoro-multi-lang-v1_0.tar.bz2";
pub const DEFAULT_KOKORO_FP32_SIZE: i64 = 349_886_476;

pub const DEFAULT_KOKORO_INT8_URL: &str =
    "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/kokoro-int8-multi-lang-v1_0.tar.bz2";
pub const DEFAULT_KOKORO_INT8_SIZE: i64 = 132_353_410;

pub const DEFAULT_SUPERTONIC_URL: &str =
    "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/sherpa-onnx-supertonic-tts-int8-2026-03-06.tar.bz2";
pub const DEFAULT_SUPERTONIC_SIZE: i64 = 84_692_981;

pub const DEFAULT_KITTEN_MINI_URL: &str =
    "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/kitten-mini-en-v0_8.tar.bz2";
pub const DEFAULT_KITTEN_MINI_SIZE: i64 = 67_547_594;

pub const DEFAULT_KITTEN_NANO_URL: &str =
    "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/kitten-nano-en-v0_8-int8.tar.bz2";
pub const DEFAULT_KITTEN_NANO_SIZE: i64 = 31_220_690;

pub const DEFAULT_PIPER_URL: &str =
    "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/vits-piper-en_US-libritts-high-int8.tar.bz2";
pub const DEFAULT_PIPER_SIZE: i64 = 36_406_088;

pub const DEFAULT_TTS_MODELS_RELEASE_API_URL: &str =
    "https://api.github.com/repos/k2-fsa/sherpa-onnx/releases/tags/tts-models";

/// Progress callback reporting `(current_bytes, total_bytes)`.
pub type DownloadProgressFunc = Arc<dyn Fn(i64, i64) + Send + Sync>;

/// Configurable upstream archive URLs, expected SHA-256 digests, and sizes.
#[derive(Debug, Clone)]
pub struct ModelEndpoints {
    pub kokoro_fp32_url: String,
    pub kokoro_fp32_sha256: String,
    pub kokoro_fp32_size: i64,
    pub kokoro_int8_url: String,
    pub kokoro_int8_sha256: String,
    pub kokoro_int8_size: i64,
    pub supertonic_url: String,
    pub supertonic_sha256: String,
    pub supertonic_size: i64,
    pub kitten_mini_url: String,
    pub kitten_mini_sha256: String,
    pub kitten_mini_size: i64,
    pub kitten_nano_url: String,
    pub kitten_nano_sha256: String,
    pub kitten_nano_size: i64,
    pub piper_url: String,
    pub piper_sha256: String,
    pub piper_size: i64,
    pub release_api_url: String,
}

impl Default for ModelEndpoints {
    fn default() -> Self {
        Self {
            kokoro_fp32_url: DEFAULT_KOKORO_FP32_URL.to_string(),
            kokoro_fp32_sha256: String::new(),
            kokoro_fp32_size: DEFAULT_KOKORO_FP32_SIZE,
            kokoro_int8_url: DEFAULT_KOKORO_INT8_URL.to_string(),
            kokoro_int8_sha256: String::new(),
            kokoro_int8_size: DEFAULT_KOKORO_INT8_SIZE,
            supertonic_url: DEFAULT_SUPERTONIC_URL.to_string(),
            supertonic_sha256: String::new(),
            supertonic_size: DEFAULT_SUPERTONIC_SIZE,
            kitten_mini_url: DEFAULT_KITTEN_MINI_URL.to_string(),
            kitten_mini_sha256: String::new(),
            kitten_mini_size: DEFAULT_KITTEN_MINI_SIZE,
            kitten_nano_url: DEFAULT_KITTEN_NANO_URL.to_string(),
            kitten_nano_sha256: String::new(),
            kitten_nano_size: DEFAULT_KITTEN_NANO_SIZE,
            piper_url: DEFAULT_PIPER_URL.to_string(),
            piper_sha256: String::new(),
            piper_size: DEFAULT_PIPER_SIZE,
            release_api_url: DEFAULT_TTS_MODELS_RELEASE_API_URL.to_string(),
        }
    }
}

static ENDPOINTS: Lazy<RwLock<ModelEndpoints>> =
    Lazy::new(|| RwLock::new(ModelEndpoints::default()));
static MANIFEST_LOCK: Lazy<Mutex<()>> = Lazy::new(|| Mutex::new(()));

#[cfg(test)]
tokio::task_local! {
    static TASK_LOCAL_ENDPOINTS: ModelEndpoints;
}

/// Returns the active [`ModelEndpoints`] (task-local override in tests, global otherwise).
pub fn current_model_endpoints() -> ModelEndpoints {
    #[cfg(test)]
    if let Ok(ep) = TASK_LOCAL_ENDPOINTS.try_with(Clone::clone) {
        return ep;
    }
    ENDPOINTS.read().clone()
}

/// Overrides global [`ModelEndpoints`].
pub fn set_model_endpoints(endpoints: ModelEndpoints) {
    *ENDPOINTS.write() = endpoints;
}

/// Runs an async future with isolated task-local [`ModelEndpoints`] (for parallel tests).
#[cfg(test)]
pub(crate) async fn with_test_model_endpoints<F: std::future::Future>(
    endpoints: ModelEndpoints,
    fut: F,
) -> F::Output {
    TASK_LOCAL_ENDPOINTS.scope(endpoints, fut).await
}

/// Creates an HTTP client configured with dial/connect timeouts for model downloads.
pub fn new_download_http_client() -> reqwest::Client {
    reqwest::Client::builder()
        .connect_timeout(Duration::from_secs(15))
        .build()
        .unwrap_or_else(|_| reqwest::Client::new())
}

/// Resolves the target directory for Kokoro model files.
///
/// In `#[cfg(test)]`, strictly isolated to a temporary directory under `std::env::temp_dir()`
/// so tests NEVER touch real `%APPDATA%`, `%LOCALAPPDATA%`, or `~/.cache` paths or trigger
/// live migration of user files.
pub fn default_model_dir() -> PathBuf {
    #[cfg(test)]
    {
        std::env::temp_dir()
            .join("tc-tts-test-isolated")
            .join("com.github.mrpoundsign.towncrier")
            .join("models")
            .join("kokoro-en")
    }
    #[cfg(not(test))]
    {
        resolve_model_dir_with_bases(dirs::cache_dir(), dirs::config_dir())
    }
}

/// Inner testable implementation of [`default_model_dir`] accepting explicit cache and config bases.
pub fn resolve_model_dir_with_bases(
    cache_dir: Option<PathBuf>,
    config_dir: Option<PathBuf>,
) -> PathBuf {
    let target_dir = if let Some(c) = cache_dir {
        c.join("com.github.mrpoundsign.towncrier")
            .join("models")
            .join("kokoro-en")
    } else if let Some(ref cfg) = config_dir {
        cfg.join("com.github.mrpoundsign.towncrier")
            .join("models")
            .join("kokoro-en")
    } else {
        PathBuf::from("models").join("kokoro-en")
    };

    if is_any_model_family_installed(&target_dir) {
        return target_dir;
    }

    if let Some(cfg) = config_dir {
        let legacy_candidates = [
            cfg.join("com.github.mrpoundsign.towncrier")
                .join("models")
                .join("kokoro-en"),
            cfg.join("TownCrier").join("models").join("kokoro-en"),
            cfg.join("com.github.mrpoundsign.octochorpebot")
                .join("models")
                .join("kokoro-en"),
            cfg.join("OctochorpeBot").join("models").join("kokoro-en"),
        ];
        for legacy in legacy_candidates {
            if legacy != target_dir && is_any_model_family_installed(&legacy) {
                if let (Some(lp), Some(tp)) = (legacy.parent(), target_dir.parent()) {
                    if migrate_models_dir(lp, tp) {
                        return target_dir;
                    }
                }
                return legacy;
            }
        }
    }

    target_dir
}

/// Resolves the shared local cache directory so companion apps (e.g. Hearsay & TownCrier)
/// can share frequency-gated audio and translation caches.
pub fn default_shared_cache_dir() -> PathBuf {
    #[cfg(test)]
    {
        std::env::temp_dir()
            .join("tc-tts-test-isolated")
            .join("com.github.mrpoundsign.towncrier")
            .join("cache")
    }
    #[cfg(not(test))]
    {
        if let Some(c) = dirs::cache_dir() {
            c.join("com.github.mrpoundsign.towncrier").join("cache")
        } else if let Some(cfg) = dirs::config_dir() {
            cfg.join("com.github.mrpoundsign.towncrier").join("cache")
        } else {
            PathBuf::from("cache")
        }
    }
}

/// Moves the contents of `legacy_models_dir` into `target_models_dir`.
pub fn migrate_models_dir(legacy_models_dir: &Path, target_models_dir: &Path) -> bool {
    if legacy_models_dir == target_models_dir {
        return true;
    }
    if fs::create_dir_all(target_models_dir).is_err() {
        return false;
    }

    if let Ok(mut target_entries) = fs::read_dir(target_models_dir) {
        if target_entries.next().is_none() {
            let _ = fs::remove_dir(target_models_dir);
            if fs::rename(legacy_models_dir, target_models_dir).is_ok() {
                return true;
            }
            let _ = fs::create_dir_all(target_models_dir);
        }
    }

    let Ok(entries) = fs::read_dir(legacy_models_dir) else {
        return false;
    };

    let mut success = true;
    for entry in entries.flatten() {
        let src = entry.path();
        let dst = target_models_dir.join(entry.file_name());
        if fs::rename(&src, &dst).is_err() {
            success = false;
        }
    }

    if success {
        let _ = fs::remove_dir(legacy_models_dir);
    }
    success
}

/// Reports whether Kokoro or any sibling model family directory is installed relative to `kokoro_dir`.
pub fn is_any_model_family_installed(kokoro_dir: &Path) -> bool {
    if is_cpu_model_installed(kokoro_dir) || is_gpu_model_installed(kokoro_dir) {
        return true;
    }
    all_model_families()
        .iter()
        .any(|spec| is_model_family_installed(kokoro_dir, spec.id, false))
}

/// Reports whether `dir` contains legacy `kokoro-en-v0_19` assets (11-speaker `voices.bin` ~5.75 MB).
pub fn is_legacy_kokoro_v019_dir(dir: &Path) -> bool {
    if dir.join("lexicon-us-en.txt").is_file() {
        return false;
    }
    if let Ok(meta) = fs::metadata(dir.join("voices.bin")) {
        let sz = meta.len();
        if (5 * 1024 * 1024..=7 * 1024 * 1024).contains(&sz) {
            return true;
        }
    }
    false
}

/// Checks if Kokoro v1.0 shared assets (`voices.bin`, `tokens.txt`, `espeak-ng-data`) are present.
pub fn has_kokoro_shared_assets(dir: &Path) -> bool {
    has_shared_assets(dir) && !is_legacy_kokoro_v019_dir(dir)
}

/// Checks if the INT8 CPU Kokoro model (`model.int8.onnx`) and shared assets are present.
pub fn is_cpu_model_installed(dir: &Path) -> bool {
    dir.join("model.int8.onnx").is_file() && has_kokoro_shared_assets(dir)
}

/// Checks if the FP32 GPU Kokoro model (`model.onnx`) and shared assets are present.
pub fn is_gpu_model_installed(dir: &Path) -> bool {
    dir.join("model.onnx").is_file() && has_kokoro_shared_assets(dir)
}

/// Checks if Kokoro model assets (both FP32 GPU and INT8 CPU fallback + shared assets) are installed.
pub fn is_kokoro_installed_for_mode(dir: &Path, _use_gpu: bool) -> bool {
    is_model_installed(dir)
}

/// Checks if all required Kokoro model assets (FP32 GPU + INT8 CPU + shared assets) are present.
pub fn is_model_installed(dir: &Path) -> bool {
    is_cpu_model_installed(dir) && is_gpu_model_installed(dir)
}

fn has_shared_assets(dir: &Path) -> bool {
    dir.join("voices.bin").is_file()
        && dir.join("tokens.txt").is_file()
        && dir.join("espeak-ng-data").is_dir()
}

/// Resolves the directory for a specific model family relative to the base Kokoro directory.
pub fn model_family_dir(kokoro_dir: &Path, family: &str) -> PathBuf {
    let base = if kokoro_dir.as_os_str().is_empty() {
        default_model_dir()
    } else {
        kokoro_dir.to_path_buf()
    };
    let fam = family.trim().to_ascii_lowercase();
    if fam.is_empty() || fam == MODEL_KOKORO || fam == MODEL_KOKORO_INTL {
        return base;
    }
    let Some(spec) = model_spec_by_id(&fam) else {
        return base;
    };
    let parent = base.parent().unwrap_or_else(|| Path::new("."));
    parent.join(spec.sub_dir)
}

/// Reports whether all required files for `family` are installed on disk.
pub fn is_model_family_installed(kokoro_dir: &Path, family: &str, use_gpu: bool) -> bool {
    let fam = family.trim().to_ascii_lowercase();
    let dir = model_family_dir(kokoro_dir, &fam);
    match fam.as_str() {
        "" | MODEL_KOKORO | MODEL_KOKORO_INTL => is_kokoro_installed_for_mode(&dir, use_gpu),
        MODEL_SUPERTONIC => [
            "duration_predictor.int8.onnx",
            "text_encoder.int8.onnx",
            "vector_estimator.int8.onnx",
            "vocoder.int8.onnx",
            "tts.json",
            "unicode_indexer.bin",
            "voice.bin",
        ]
        .iter()
        .all(|f| dir.join(f).is_file()),
        MODEL_KITTEN_MINI => {
            (dir.join("model.fp16.onnx").is_file() || dir.join("model.onnx").is_file())
                && has_shared_assets(&dir)
        }
        MODEL_KITTEN_NANO => dir.join("model.int8.onnx").is_file() && has_shared_assets(&dir),
        MODEL_PIPER => {
            dir.join("espeak-ng-data").is_dir()
                && dir.join("en_US-libritts-high.onnx").is_file()
                && dir.join("tokens.txt").is_file()
        }
        _ => false,
    }
}

#[derive(Debug, Clone)]
struct ArchiveTask {
    name: &'static str,
    url: String,
    expected_sha256: String,
    expected_size: i64,
    only_file: Option<&'static str>,
}

/// Recorded SHA-256 archive digests and installation timestamp in `<modelDir>/.manifest.json`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct ModelManifest {
    #[serde(default)]
    pub archives: BTreeMap<String, String>,
    #[serde(default)]
    pub installed_at: String,
}

pub(crate) fn record_model_manifest_hash(dest_dir: &Path, archive_name: &str, sha256_hex: &str) {
    if dest_dir.as_os_str().is_empty() || archive_name.is_empty() || sha256_hex.is_empty() {
        return;
    }
    let _guard = MANIFEST_LOCK.lock();
    let manifest_path = dest_dir.join(".manifest.json");
    let mut m: ModelManifest = fs::read(&manifest_path)
        .ok()
        .and_then(|d| serde_json::from_slice(&d).ok())
        .unwrap_or_default();
    m.archives
        .insert(archive_name.to_string(), sha256_hex.to_ascii_lowercase());
    m.installed_at = Utc::now().to_rfc3339();
    if let Ok(data) = serde_json::to_vec_pretty(&m) {
        let _ = fs::write(&manifest_path, data);
    }
}

/// Loads `.manifest.json` from a model family directory.
pub fn read_model_manifest(dir: &Path) -> Result<ModelManifest> {
    if dir.as_os_str().is_empty() {
        return Err(TtsError::Invalid("empty model directory".to_string()));
    }
    let _guard = MANIFEST_LOCK.lock();
    let data = fs::read(dir.join(".manifest.json"))?;
    Ok(serde_json::from_slice(&data)?)
}

#[derive(Debug, Clone, Deserialize)]
struct GitHubReleaseAsset {
    name: String,
    #[serde(default)]
    digest: String,
    #[serde(default)]
    #[allow(dead_code)]
    size: i64,
}

#[derive(Debug, Deserialize)]
struct GitHubRelease {
    #[serde(default)]
    assets: Vec<GitHubReleaseAsset>,
}

async fn fetch_github_release_assets(
    client: &reqwest::Client,
    api_url: &str,
) -> Result<Vec<GitHubReleaseAsset>> {
    let resp = client
        .get(api_url)
        .header("Accept", "application/vnd.github+json")
        .header("User-Agent", "TownCrier-Rust")
        .send()
        .await?;
    let status = resp.status();
    if !status.is_success() {
        return Err(TtsError::Invalid(format!(
            "GitHub release API returned HTTP {}",
            status.as_u16()
        )));
    }
    let mut release: GitHubRelease = resp.json().await?;
    for a in &mut release.assets {
        let trimmed = a.digest.trim().to_ascii_lowercase();
        a.digest = trimmed
            .strip_prefix("sha256:")
            .unwrap_or(&trimmed)
            .to_string();
    }
    Ok(release.assets)
}

async fn fetch_github_release_asset_digest(
    client: &reqwest::Client,
    api_url: &str,
    archive_url: &str,
) -> String {
    const PREFIX: &str = "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/";
    if !archive_url.starts_with(PREFIX) {
        return String::new();
    }
    let asset_name = archive_url.rsplit('/').next().unwrap_or("");
    if asset_name.is_empty() || asset_name == "." {
        return String::new();
    }
    let Ok(assets) = fetch_github_release_assets(client, api_url).await else {
        return String::new();
    };
    assets
        .into_iter()
        .find(|a| a.name == asset_name)
        .map(|a| a.digest)
        .unwrap_or_default()
}

fn strip_top_level_dir(entry_name: &str) -> Option<PathBuf> {
    let normalized = entry_name.replace('\\', "/");
    let cleaned = normalized
        .strip_prefix("./")
        .unwrap_or(&normalized)
        .trim_start_matches('/');
    let (_, rel) = cleaned.split_once('/')?;
    let rel = rel.trim();
    if rel.is_empty() {
        return None;
    }
    let p = Path::new(rel);
    if p.is_absolute()
        || p.components().any(|c| {
            matches!(
                c,
                Component::ParentDir | Component::RootDir | Component::Prefix(_)
            )
        })
    {
        return None;
    }
    Some(p.to_path_buf())
}

fn archive_basename(url: &str) -> &str {
    url.rsplit('/').next().unwrap_or(url)
}

/// Downloads Kokoro archives (both FP32 GPU and INT8 CPU fallback) in parallel.
pub async fn download_kokoro_model_for_mode(
    dest_dir: &Path,
    use_gpu: bool,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    let cancel = Arc::new(AtomicBool::new(false));
    download_kokoro_model_for_mode_with_cancel(dest_dir, use_gpu, cancel, on_progress).await
}

/// Downloads Kokoro archives with cooperative cancellation support.
pub async fn download_kokoro_model_for_mode_with_cancel(
    dest_dir: &Path,
    _use_gpu: bool,
    cancel: Arc<AtomicBool>,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    if is_model_installed(dest_dir) {
        return Ok(());
    }
    download_kokoro_model_inner(dest_dir, false, cancel, on_progress).await
}

async fn download_kokoro_model_inner(
    dest_dir: &Path,
    force: bool,
    cancel: Arc<AtomicBool>,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    if !force && is_model_installed(dest_dir) {
        return Ok(());
    }
    if cancel.load(Ordering::Relaxed) {
        return Err(TtsError::Canceled);
    }

    fs::create_dir_all(dest_dir)?;

    if is_legacy_kokoro_v019_dir(dest_dir) {
        for f in ["model.onnx", "model.int8.onnx", "voices.bin", "tokens.txt"] {
            let _ = fs::remove_file(dest_dir.join(f));
        }
    }

    let ep = current_model_endpoints();
    let shared_present = !force && has_kokoro_shared_assets(dest_dir);
    let need_fp32 = force || !dest_dir.join("model.onnx").is_file() || !shared_present;
    let need_int8 = force || !dest_dir.join("model.int8.onnx").is_file() || !shared_present;

    let mut tasks = Vec::new();
    let mut total_bytes = 0i64;
    if need_fp32 {
        total_bytes += ep.kokoro_fp32_size;
        tasks.push(ArchiveTask {
            name: "fp32",
            url: ep.kokoro_fp32_url.clone(),
            expected_sha256: ep.kokoro_fp32_sha256.clone(),
            expected_size: ep.kokoro_fp32_size,
            only_file: None,
        });
    }
    if need_int8 {
        let only = if need_fp32 || shared_present {
            Some("model.int8.onnx")
        } else {
            None
        };
        total_bytes += ep.kokoro_int8_size;
        tasks.push(ArchiveTask {
            name: "int8",
            url: ep.kokoro_int8_url.clone(),
            expected_sha256: ep.kokoro_int8_sha256.clone(),
            expected_size: ep.kokoro_int8_size,
            only_file: only,
        });
    }

    if tasks.is_empty() {
        return Ok(());
    }

    let downloaded_bytes = Arc::new(AtomicI64::new(0));
    let total_atomic = Arc::new(AtomicI64::new(total_bytes));
    let prog_mu = Arc::new(Mutex::new(()));
    let client = new_download_http_client();
    let api_url = ep.release_api_url;

    let mut join_set = tokio::task::JoinSet::new();
    for task in tasks {
        let client = client.clone();
        let dest = dest_dir.to_path_buf();
        let api_url = api_url.clone();
        let cancel = cancel.clone();
        let downloaded_bytes = downloaded_bytes.clone();
        let total_atomic = total_atomic.clone();
        let prog_mu = prog_mu.clone();
        let on_progress = on_progress.clone();

        join_set.spawn(async move {
            let res = download_and_extract_archive(
                &client,
                &api_url,
                task,
                &dest,
                cancel.clone(),
                total_atomic.clone(),
                Arc::new(move |delta| {
                    let cur = downloaded_bytes.fetch_add(delta, Ordering::Relaxed) + delta;
                    if let Some(ref cb) = on_progress {
                        let _guard = prog_mu.lock();
                        let tot = cur.max(total_atomic.load(Ordering::Relaxed));
                        cb(cur, tot);
                    }
                }),
            )
            .await;
            if res.is_err() {
                cancel.store(true, Ordering::Relaxed);
            }
            res
        });
    }

    let mut first_err: Option<TtsError> = None;
    while let Some(joined) = join_set.join_next().await {
        match joined {
            Ok(Ok(())) => {}
            Ok(Err(e)) => {
                if first_err.is_none() {
                    first_err = Some(e);
                }
            }
            Err(e) => {
                if first_err.is_none() {
                    first_err = Some(TtsError::Invalid(format!("download task panicked: {e}")));
                }
            }
        }
    }

    if let Some(err) = first_err {
        return Err(err);
    }

    if !is_model_installed(dest_dir) {
        return Err(TtsError::ModelNotFound(format!(
            "kokoro model extraction finished but required files are missing in {}",
            dest_dir.display()
        )));
    }
    Ok(())
}

async fn download_and_extract_archive(
    client: &reqwest::Client,
    api_url: &str,
    task: ArchiveTask,
    dest_dir: &Path,
    cancel: Arc<AtomicBool>,
    total_atomic: Arc<AtomicI64>,
    on_bytes_read: Arc<dyn Fn(i64) + Send + Sync>,
) -> Result<()> {
    if cancel.load(Ordering::Relaxed) {
        return Err(TtsError::Canceled);
    }

    let resp = client.get(&task.url).send().await?;
    let status = resp.status();
    if !status.is_success() {
        return Err(TtsError::Invalid(format!(
            "download {} archive failed with HTTP status {}",
            task.name,
            status.as_u16()
        )));
    }

    if let Some(cl) = resp.content_length() {
        let cl = cl as i64;
        if cl > 0 && task.expected_size > 0 && cl != task.expected_size {
            total_atomic.fetch_add(cl - task.expected_size, Ordering::Relaxed);
        }
    }

    let mut hasher = Sha256::new();
    let mut raw_bytes = Vec::new();
    let mut stream = resp.bytes_stream();
    while let Some(chunk) = stream.next().await {
        if cancel.load(Ordering::Relaxed) {
            return Err(TtsError::Canceled);
        }
        let chunk = chunk?;
        hasher.update(&chunk);
        on_bytes_read(chunk.len() as i64);
        raw_bytes.extend_from_slice(&chunk);
    }

    let computed = hex::encode(hasher.finalize());
    let expected = if task.expected_sha256.is_empty() {
        fetch_github_release_asset_digest(client, api_url, &task.url).await
    } else {
        task.expected_sha256.clone()
    };

    if !expected.is_empty() && !computed.eq_ignore_ascii_case(&expected) {
        return Err(TtsError::ChecksumMismatch {
            name: task.name.to_string(),
            expected,
            actual: computed,
        });
    }

    let dest = dest_dir.to_path_buf();
    let url = task.url.clone();
    let task_name = task.name;
    let only_file = task.only_file;
    tokio::task::spawn_blocking(move || {
        extract_archive_bytes(&raw_bytes, &url, &dest, task_name, only_file)
    })
    .await
    .map_err(|e| TtsError::Invalid(format!("extract task failed: {e}")))??;

    record_model_manifest_hash(dest_dir, archive_basename(&task.url), &computed);
    Ok(())
}

/// Extracts a `.tar.bz2`, `.tar.gz`/`.tgz`, or `.zip` archive into `dest_dir` with staging
/// and rollback on error, stripping the top-level archive folder and rejecting path traversal.
pub fn extract_archive_bytes(
    data: &[u8],
    archive_name: &str,
    dest_dir: &Path,
    stage_tag: &str,
    only_file: Option<&str>,
) -> Result<()> {
    let lower = archive_name.to_ascii_lowercase();
    if lower.ends_with(".zip") {
        extract_zip(Cursor::new(data), dest_dir, stage_tag, only_file)
    } else if lower.ends_with(".tar.gz") || lower.ends_with(".tgz") {
        let gz = GzDecoder::new(Cursor::new(data));
        extract_tar(gz, dest_dir, stage_tag, only_file)
    } else {
        let bz = BzDecoder::new(Cursor::new(data));
        extract_tar(bz, dest_dir, stage_tag, only_file)
    }
}

fn extract_tar<R: Read>(
    reader: R,
    dest_dir: &Path,
    stage_tag: &str,
    only_file: Option<&str>,
) -> Result<()> {
    let mut archive = tar::Archive::new(reader);
    let mut staged: Vec<(PathBuf, PathBuf)> = Vec::new();

    let res = (|| -> Result<()> {
        for entry in archive.entries()? {
            let mut entry = entry?;
            let path = entry.path()?.into_owned();
            let path_str = path.to_string_lossy();
            let Some(rel) = strip_top_level_dir(&path_str) else {
                continue;
            };
            if let Some(only) = only_file {
                if rel.to_string_lossy().replace('\\', "/") != only {
                    continue;
                }
            }
            let target = dest_dir.join(&rel);
            match entry.header().entry_type() {
                tar::EntryType::Directory => {
                    fs::create_dir_all(&target)?;
                }
                tar::EntryType::Regular => {
                    if let Some(parent) = target.parent() {
                        fs::create_dir_all(parent)?;
                    }
                    let stage_path =
                        PathBuf::from(format!("{}.{stage_tag}.part", target.display()));
                    let mut out = File::create(&stage_path)?;
                    staged.push((stage_path, target));
                    io::copy(&mut entry, &mut out)?;
                }
                _ => {}
            }
        }
        Ok(())
    })();

    if let Err(e) = res {
        for (stage, _) in staged {
            let _ = fs::remove_file(stage);
        }
        return Err(e);
    }

    for (stage, target) in staged {
        fs::rename(stage, target)?;
    }
    Ok(())
}

fn extract_zip<R: Read + io::Seek>(
    reader: R,
    dest_dir: &Path,
    stage_tag: &str,
    only_file: Option<&str>,
) -> Result<()> {
    let mut archive = zip::ZipArchive::new(reader)?;
    let mut staged: Vec<(PathBuf, PathBuf)> = Vec::new();

    let res = (|| -> Result<()> {
        for i in 0..archive.len() {
            let mut file = archive.by_index(i)?;
            let Some(rel) = strip_top_level_dir(file.name()) else {
                continue;
            };
            if let Some(only) = only_file {
                if rel.to_string_lossy().replace('\\', "/") != only {
                    continue;
                }
            }
            let target = dest_dir.join(&rel);
            if file.is_dir() {
                fs::create_dir_all(&target)?;
            } else {
                if let Some(parent) = target.parent() {
                    fs::create_dir_all(parent)?;
                }
                let stage_path = PathBuf::from(format!("{}.{stage_tag}.part", target.display()));
                let mut out = File::create(&stage_path)?;
                staged.push((stage_path, target));
                io::copy(&mut file, &mut out)?;
            }
        }
        Ok(())
    })();

    if let Err(e) = res {
        for (stage, _) in staged {
            let _ = fs::remove_file(stage);
        }
        return Err(e);
    }

    for (stage, target) in staged {
        fs::rename(stage, target)?;
    }
    Ok(())
}

fn family_expected_archives(family: &str, ep: &ModelEndpoints) -> Result<Vec<ArchiveTask>> {
    match family.trim().to_ascii_lowercase().as_str() {
        "" | MODEL_KOKORO | MODEL_KOKORO_INTL => Ok(vec![
            ArchiveTask {
                name: "fp32",
                url: ep.kokoro_fp32_url.clone(),
                expected_sha256: ep.kokoro_fp32_sha256.clone(),
                expected_size: ep.kokoro_fp32_size,
                only_file: None,
            },
            ArchiveTask {
                name: "int8",
                url: ep.kokoro_int8_url.clone(),
                expected_sha256: ep.kokoro_int8_sha256.clone(),
                expected_size: ep.kokoro_int8_size,
                only_file: Some("model.int8.onnx"),
            },
        ]),
        MODEL_SUPERTONIC => Ok(vec![ArchiveTask {
            name: MODEL_SUPERTONIC,
            url: ep.supertonic_url.clone(),
            expected_sha256: ep.supertonic_sha256.clone(),
            expected_size: ep.supertonic_size,
            only_file: None,
        }]),
        MODEL_KITTEN_MINI => Ok(vec![ArchiveTask {
            name: MODEL_KITTEN_MINI,
            url: ep.kitten_mini_url.clone(),
            expected_sha256: ep.kitten_mini_sha256.clone(),
            expected_size: ep.kitten_mini_size,
            only_file: None,
        }]),
        MODEL_KITTEN_NANO => Ok(vec![ArchiveTask {
            name: MODEL_KITTEN_NANO,
            url: ep.kitten_nano_url.clone(),
            expected_sha256: ep.kitten_nano_sha256.clone(),
            expected_size: ep.kitten_nano_size,
            only_file: None,
        }]),
        MODEL_PIPER => Ok(vec![ArchiveTask {
            name: MODEL_PIPER,
            url: ep.piper_url.clone(),
            expected_sha256: ep.piper_sha256.clone(),
            expected_size: ep.piper_size,
            only_file: None,
        }]),
        other => Err(TtsError::Invalid(format!(
            "unsupported model family: {other}"
        ))),
    }
}

/// Downloads and extracts the archive for `family` if not already installed.
pub async fn download_model_family(
    kokoro_dir: &Path,
    family: &str,
    use_gpu: bool,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    download_model_family_with_cancel(
        kokoro_dir,
        family,
        use_gpu,
        Arc::new(AtomicBool::new(false)),
        on_progress,
    )
    .await
}

/// Downloads and extracts the archive for `family` with cooperative cancellation support.
pub async fn download_model_family_with_cancel(
    kokoro_dir: &Path,
    family: &str,
    use_gpu: bool,
    cancel: Arc<AtomicBool>,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    download_model_family_inner(kokoro_dir, family, use_gpu, false, cancel, on_progress).await
}

/// Forces re-download and extraction of the latest archive(s) for `family`.
pub async fn force_update_model_family(
    kokoro_dir: &Path,
    family: &str,
    use_gpu: bool,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    download_model_family_inner(
        kokoro_dir,
        family,
        use_gpu,
        true,
        Arc::new(AtomicBool::new(false)),
        on_progress,
    )
    .await
}

async fn download_model_family_inner(
    kokoro_dir: &Path,
    family: &str,
    use_gpu: bool,
    force: bool,
    cancel: Arc<AtomicBool>,
    on_progress: Option<DownloadProgressFunc>,
) -> Result<()> {
    let fam = family.trim().to_ascii_lowercase();
    let dir = model_family_dir(kokoro_dir, &fam);
    if fam.is_empty() || fam == MODEL_KOKORO || fam == MODEL_KOKORO_INTL {
        return download_kokoro_model_inner(&dir, force, cancel, on_progress).await;
    }
    if !force && is_model_family_installed(kokoro_dir, &fam, use_gpu) {
        return Ok(());
    }

    let ep = current_model_endpoints();
    let tasks = family_expected_archives(&fam, &ep)?;
    let task = tasks
        .into_iter()
        .next()
        .ok_or_else(|| TtsError::Invalid(format!("unsupported model family: {family}")))?;

    fs::create_dir_all(&dir)?;

    let downloaded = Arc::new(AtomicI64::new(0));
    let total_atomic = Arc::new(AtomicI64::new(task.expected_size));
    let client = new_download_http_client();
    let ta = total_atomic.clone();
    download_and_extract_archive(
        &client,
        &ep.release_api_url,
        task,
        &dir,
        cancel,
        total_atomic,
        Arc::new(move |delta| {
            let cur = downloaded.fetch_add(delta, Ordering::Relaxed) + delta;
            if let Some(ref cb) = on_progress {
                let tot = cur.max(ta.load(Ordering::Relaxed));
                cb(cur, tot);
            }
        }),
    )
    .await?;

    if !is_model_family_installed(kokoro_dir, &fam, use_gpu) {
        return Err(TtsError::ModelNotFound(format!(
            "model family {fam} extraction finished but required files are missing in {}",
            dir.display()
        )));
    }
    Ok(())
}

/// Installation and update state for a single voice model family.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ModelUpdateStatus {
    pub family: String,
    pub installed: bool,
    pub update_available: bool,
    pub reason: String,
    pub installed_at: String,
    pub local_digest: String,
    pub remote_digest: String,
}

/// Performs an instant offline check of installed files and `.manifest.json` for `family`.
pub fn inspect_local_model_status(
    kokoro_dir: &Path,
    family: &str,
    use_gpu: bool,
) -> ModelUpdateStatus {
    let mut fam = family.trim().to_ascii_lowercase();
    if fam.is_empty() {
        fam = MODEL_KOKORO.to_string();
    }
    let dir = model_family_dir(kokoro_dir, &fam);
    let installed = is_model_family_installed(kokoro_dir, &fam, use_gpu);

    if !installed && (fam == MODEL_KOKORO || fam == MODEL_KOKORO_INTL) {
        if is_legacy_kokoro_v019_dir(&dir) {
            return ModelUpdateStatus {
                family: fam,
                installed: true,
                update_available: true,
                reason: "Legacy Kokoro v0.19 installed (v1.0 update available)".to_string(),
                ..Default::default()
            };
        }
        if is_cpu_model_installed(&dir) || is_gpu_model_installed(&dir) {
            return ModelUpdateStatus {
                family: fam,
                installed: true,
                update_available: true,
                reason: "Incomplete CPU/GPU Kokoro model pack".to_string(),
                ..Default::default()
            };
        }
    }

    if !installed {
        return ModelUpdateStatus {
            family: fam,
            installed: false,
            ..Default::default()
        };
    }

    let mut status = ModelUpdateStatus {
        family: fam.clone(),
        installed: true,
        ..Default::default()
    };

    let Ok(manifest) = read_model_manifest(&dir) else {
        return status;
    };
    if manifest.archives.is_empty() {
        return status;
    }
    status.installed_at = manifest.installed_at;

    let ep = current_model_endpoints();
    let Ok(tasks) = family_expected_archives(&fam, &ep) else {
        return status;
    };
    for t in tasks {
        let name = archive_basename(&t.url);
        let Some(local_hash) = manifest.archives.get(name).filter(|h| !h.is_empty()) else {
            status.update_available = true;
            status.reason = format!("Newer archive version configured ({name})");
            return status;
        };
        if status.local_digest.is_empty() {
            status.local_digest = local_hash.clone();
        }
        if !t.expected_sha256.is_empty() && !local_hash.eq_ignore_ascii_case(&t.expected_sha256) {
            status.update_available = true;
            status.remote_digest = t.expected_sha256.to_ascii_lowercase();
            status.reason = format!("Updated checksum for {name}");
            return status;
        }
    }
    status
}

/// Returns the offline [`ModelUpdateStatus`] for every supported model family.
pub fn inspect_all_local_model_statuses(
    kokoro_dir: &Path,
    use_gpu: bool,
) -> BTreeMap<String, ModelUpdateStatus> {
    all_model_families()
        .iter()
        .map(|spec| {
            (
                spec.id.to_string(),
                inspect_local_model_status(kokoro_dir, spec.id, use_gpu),
            )
        })
        .collect()
}

/// Queries GitHub's Releases API and compares remote archive SHA-256 digests against local
/// `.manifest.json` records for all installed model packs.
pub async fn check_model_updates(
    kokoro_dir: &Path,
    use_gpu: bool,
) -> Result<BTreeMap<String, ModelUpdateStatus>> {
    let mut statuses = inspect_all_local_model_statuses(kokoro_dir, use_gpu);
    let ep = current_model_endpoints();
    let client = new_download_http_client();
    let assets = fetch_github_release_assets(&client, &ep.release_api_url).await?;
    let remote_by_name: BTreeMap<String, GitHubReleaseAsset> =
        assets.into_iter().map(|a| (a.name.clone(), a)).collect();

    for spec in all_model_families() {
        let Some(st) = statuses.get_mut(spec.id) else {
            continue;
        };
        if !st.installed || st.update_available {
            continue;
        }
        let dir = model_family_dir(kokoro_dir, spec.id);
        let manifest = read_model_manifest(&dir).ok();
        let Ok(tasks) = family_expected_archives(spec.id, &ep) else {
            continue;
        };

        for t in tasks {
            let archive_name = archive_basename(&t.url);
            let mut remote_digest = t.expected_sha256.to_ascii_lowercase();
            if let Some(ra) = remote_by_name.get(archive_name) {
                if !ra.digest.is_empty() {
                    remote_digest = ra.digest.clone();
                }
            }

            let local_digest = manifest
                .as_ref()
                .and_then(|m| m.archives.get(archive_name))
                .map(|s| s.trim().to_ascii_lowercase())
                .unwrap_or_default();

            if st.local_digest.is_empty() && !local_digest.is_empty() {
                st.local_digest = local_digest.clone();
            }
            if st.remote_digest.is_empty() && !remote_digest.is_empty() {
                st.remote_digest = remote_digest.clone();
            }

            if local_digest.is_empty() {
                st.update_available = true;
                st.reason =
                    "Installed before version tracking (update available to verify latest weights)"
                        .to_string();
                break;
            }
            if !remote_digest.is_empty() && !local_digest.eq_ignore_ascii_case(&remote_digest) {
                st.update_available = true;
                st.remote_digest = remote_digest;
                st.reason = format!("Upstream model weights updated ({archive_name})");
                break;
            }
        }
    }

    if let Some(kokoro_st) = statuses.get(MODEL_KOKORO).cloned() {
        if let Some(intl_st) = statuses.get_mut(MODEL_KOKORO_INTL) {
            if intl_st.installed {
                intl_st.update_available = kokoro_st.update_available;
                intl_st.reason = kokoro_st.reason;
                intl_st.local_digest = kokoro_st.local_digest;
                intl_st.remote_digest = kokoro_st.remote_digest;
            }
        }
    }

    Ok(statuses)
}

/// Returns the deduplicated list of outdated model family IDs in display order
/// (collapsing `kokoro_intl` into `kokoro` since they share weights).
pub fn outdated_model_families(statuses: &BTreeMap<String, ModelUpdateStatus>) -> Vec<String> {
    let mut out = Vec::new();
    let mut seen_kokoro = false;
    for spec in all_model_families() {
        let Some(st) = statuses.get(spec.id) else {
            continue;
        };
        if !st.update_available {
            continue;
        }
        if spec.id == MODEL_KOKORO || spec.id == MODEL_KOKORO_INTL {
            if seen_kokoro {
                continue;
            }
            seen_kokoro = true;
            out.push(MODEL_KOKORO.to_string());
            continue;
        }
        out.push(spec.id.to_string());
    }
    out
}
