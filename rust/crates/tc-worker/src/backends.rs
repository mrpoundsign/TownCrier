//! Worker processing backends (TTS, STT, Translate/LLM Ollama pool),
//! GPU telemetry probe, and optional managed Ollama subprocess lifecycle.
//!
//! Ported from Go `internal/worker/backends.go`.

use std::collections::{BTreeSet, HashMap, HashSet};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use async_trait::async_trait;
use chrono::Utc;
use parking_lot::Mutex;
use reqwest::multipart::{Form, Part};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use tc_config::{
    CustomVoiceBlend, DEFAULT_OLLAMA_MODEL, DEFAULT_OLLAMA_URL, TRANSLATION_PROVIDER_OLLAMA,
    TRANSLATION_ROUTING_PRIORITY,
};
use tc_remote::{
    encode_pcm16le, GpuInfo, GpuProbe, LlmBackend, LlmChatMessage, LlmChatRequest, LlmChatResponse,
    ModelState, ModelUpdateInfo, ProgressCallback, SttBackend, SttTranscribeResponse,
    TranslateBackend, TranslateRequest, TranslateResponse, TtsBackend, MODEL_KIND_STT,
    MODEL_KIND_TRANSLATE, MODEL_KIND_TTS, MODEL_STATUS_LOADING, MODEL_STATUS_NOT_INSTALLED,
    MODEL_STATUS_READY,
};
use tc_stt::{
    all_model_specs as all_stt_model_specs, check_stt_model_update, download_model_with_context,
    force_download_model_with_context, is_ggml_model_installed,
    is_model_installed as is_stt_model_installed, model_spec_by_id as stt_model_spec_by_id,
    new_best_engine as new_best_stt_engine, normalize_model_family, normalize_spoken_lang,
    sanitize_prompt, Engine as SttEngine, TranscribeOptions,
    DEFAULT_MODEL_FAMILY as DEFAULT_STT_MODEL_FAMILY,
};
use tc_translate::{OllamaPromptConfig, Service as TranslateService, TranslateOptions};
use tc_tts::{
    all_model_families, check_model_updates, download_kokoro_model_for_mode, download_model_family,
    force_update_model_family, inspect_all_local_model_statuses, is_model_family_installed,
    model_spec_by_id as tts_model_spec_by_id, outdated_model_families, reclaim_os_memory,
    set_custom_voice_blends, DownloadProgressFunc, Engine as TtsEngine, MultiEngine,
    StreamingEngine, MODEL_KOKORO, MODEL_KOKORO_INTL,
};
use tokio::sync::Mutex as AsyncMutex;
use tokio::task::JoinSet;
use url::Url;

use crate::autostart::{configure_subprocess, configure_tokio_subprocess};
use crate::config::parse_ollama_url_list;

/// Receives formatted diagnostic log lines from worker backends and runner.
pub type LogFunc = Arc<dyn Fn(&str) + Send + Sync>;

pub(crate) fn default_logf() -> LogFunc {
    Arc::new(|msg: &str| {
        tracing::info!("{msg}");
    })
}

fn to_tts_progress(
    display: String,
    on_progress: Option<ProgressCallback>,
) -> Option<DownloadProgressFunc> {
    let cb = on_progress?;
    let last_pct = Arc::new(AtomicI32::new(-1));
    Some(Arc::new(move |cur: i64, tot: i64| {
        if tot <= 0 {
            return;
        }
        let pct = ((cur * 100) / tot).clamp(0, 99) as i32;
        if last_pct.swap(pct, Ordering::Relaxed) != pct {
            cb(pct, &format!("Downloading {display}"));
        }
    }))
}

// --- TTS Backend ---

struct TtsInner {
    eng: Option<MultiEngine>,
    loaded_set: HashSet<String>,
    blends: Vec<CustomVoiceBlend>,
}

/// Implements [`TtsBackend`] using local `sherpa-onnx` TTS models via [`MultiEngine`].
pub struct WorkerTtsBackend {
    model_dir: PathBuf,
    threads: i32,
    use_gpu: bool,
    max_clause: i32,
    idle_unload_min: i32,
    logf: LogFunc,
    allowed_set: Option<HashSet<String>>,
    inner: Mutex<TtsInner>,
}

impl WorkerTtsBackend {
    /// Initializes a local multi-family TTS backend for the worker.
    pub fn new(
        model_dir: impl Into<PathBuf>,
        threads: i32,
        use_gpu: bool,
        max_clause: i32,
        idle_unload_min: i32,
        logf: Option<LogFunc>,
        allowed_families: &[String],
    ) -> Self {
        let logf = logf.unwrap_or_else(default_logf);
        let allowed_set = if allowed_families.is_empty() {
            None
        } else {
            let mut set = HashSet::new();
            for fam in allowed_families {
                let mut norm = fam.trim().to_ascii_lowercase();
                if norm == MODEL_KOKORO_INTL {
                    norm = MODEL_KOKORO.to_string();
                }
                if !norm.is_empty() {
                    set.insert(norm);
                }
            }
            if set.is_empty() {
                None
            } else {
                Some(set)
            }
        };

        let backend = Self {
            model_dir: model_dir.into(),
            threads: threads.max(1),
            use_gpu,
            max_clause: max_clause.max(4),
            idle_unload_min,
            logf,
            allowed_set,
            inner: Mutex::new(TtsInner {
                eng: None,
                loaded_set: HashSet::new(),
                blends: Vec::new(),
            }),
        };
        backend.reload_installed();
        backend
    }

    #[cfg(test)]
    pub(crate) fn new_for_test(use_gpu: bool) -> Self {
        Self {
            model_dir: PathBuf::new(),
            threads: 1,
            use_gpu,
            max_clause: 12,
            idle_unload_min: 0,
            logf: default_logf(),
            allowed_set: None,
            inner: Mutex::new(TtsInner {
                eng: None,
                loaded_set: HashSet::new(),
                blends: Vec::new(),
            }),
        }
    }

    pub(crate) fn effective_use_gpu(&self) -> bool {
        self.use_gpu
    }

    fn installed_families(&self) -> Vec<String> {
        let use_gpu = self.effective_use_gpu();
        let mut out = Vec::new();
        for spec in all_model_families() {
            if spec.id == MODEL_KOKORO_INTL {
                continue;
            }
            if let Some(ref allow) = self.allowed_set {
                if !allow.contains(spec.id) {
                    continue;
                }
            }
            if is_model_family_installed(&self.model_dir, spec.id, use_gpu) {
                out.push(spec.id.to_string());
            }
        }
        out
    }

    fn reload_installed(&self) {
        let installed = self.installed_families();
        if installed.is_empty() {
            return;
        }
        let mut inner = self.inner.lock();
        if let Some(eng) = inner.eng.take() {
            let _ = eng.close();
            reclaim_os_memory();
        }
        set_custom_voice_blends(&inner.blends);
        match MultiEngine::new(
            &self.model_dir,
            &installed,
            self.threads,
            self.effective_use_gpu(),
            self.max_clause,
            self.idle_unload_min,
        ) {
            Ok(eng) => {
                inner.loaded_set = eng.loaded_families().into_iter().collect();
                inner.eng = Some(eng);
            }
            Err(err) => {
                (self.logf)(&format!(
                    "[Worker-TTS] Warning: could not load installed families {installed:?}: {err}"
                ));
            }
        }
    }
}

#[async_trait]
impl TtsBackend for WorkerTtsBackend {
    fn synthesize(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
    ) -> Result<(Vec<f32>, u32), String> {
        let inner = self.inner.lock();
        let Some(ref eng) = inner.eng else {
            return Err("TTS model not found".to_string());
        };
        eng.synthesize(text, voice_id, speed)
            .map_err(|e| e.to_string())
    }

    fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: &mut dyn FnMut(&[f32], u32) -> bool,
    ) -> Result<(), String> {
        let inner = self.inner.lock();
        let Some(ref eng) = inner.eng else {
            return Err("TTS model not found".to_string());
        };
        eng.synthesize_stream(text, voice_id, speed, on_chunk)
            .map_err(|e| e.to_string())
    }

    async fn ensure_model(
        &self,
        family: &str,
        on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        let mut fam = family.trim().to_ascii_lowercase();
        if fam == MODEL_KOKORO_INTL {
            fam = MODEL_KOKORO.to_string();
        }
        let display = tts_model_spec_by_id(&fam)
            .map(|s| s.short_name.to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| fam.clone());

        let use_gpu = self.effective_use_gpu();
        if !is_model_family_installed(&self.model_dir, &fam, use_gpu) {
            let prog = to_tts_progress(display.clone(), on_progress.clone());
            if fam == MODEL_KOKORO {
                download_kokoro_model_for_mode(&self.model_dir, use_gpu, prog)
                    .await
                    .map_err(|e| e.to_string())?;
            } else {
                download_model_family(&self.model_dir, &fam, use_gpu, prog)
                    .await
                    .map_err(|e| e.to_string())?;
            }
        }

        if let Some(ref cb) = on_progress {
            cb(100, &format!("Loading {display}"));
        }

        let need_reload = {
            let inner = self.inner.lock();
            !inner.loaded_set.contains(&fam) || inner.eng.is_none()
        };
        if need_reload {
            self.reload_installed();
        }

        let inner = self.inner.lock();
        let loaded = inner.loaded_set.contains(&fam);
        let provider = inner
            .eng
            .as_ref()
            .map(|e| e.provider())
            .unwrap_or_else(|| "CPU".to_string());
        if !loaded {
            return Err(format!("downloaded {fam} but engine failed to load"));
        }
        Ok(ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: fam,
            display_name: display,
            status: MODEL_STATUS_READY.to_string(),
            progress_pct: 100,
            loaded: true,
            provider,
            installed_at: Utc::now().to_rfc3339(),
            ..Default::default()
        })
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        let inner = self.inner.lock();
        let statuses = inspect_all_local_model_statuses(&self.model_dir, self.effective_use_gpu());
        let mut out = Vec::new();
        for spec in all_model_families() {
            if spec.id == MODEL_KOKORO_INTL {
                continue;
            }
            if let Some(ref allow) = self.allowed_set {
                if !allow.contains(spec.id) {
                    continue;
                }
            }
            let st = statuses.get(spec.id);
            let installed = st.is_some_and(|s| s.installed);
            let loaded = inner.loaded_set.contains(spec.id);
            if !installed && !loaded {
                continue;
            }
            let status = if loaded {
                MODEL_STATUS_READY
            } else if installed {
                MODEL_STATUS_LOADING
            } else {
                MODEL_STATUS_NOT_INSTALLED
            };
            let provider = inner
                .eng
                .as_ref()
                .map(|e| {
                    let fp = e.family_provider(spec.id);
                    if fp.is_empty() {
                        e.provider()
                    } else {
                        fp
                    }
                })
                .unwrap_or_default();
            out.push(ModelState {
                kind: MODEL_KIND_TTS.to_string(),
                id: spec.id.to_string(),
                display_name: spec.short_name.to_string(),
                status: status.to_string(),
                progress_pct: 100,
                loaded,
                provider,
                update_available: st.is_some_and(|s| s.update_available),
                update_reason: st.map(|s| s.reason.clone()).unwrap_or_default(),
                installed_at: st.map(|s| s.installed_at.clone()).unwrap_or_default(),
                ..Default::default()
            });
        }
        out
    }

    fn sync_blends(&self, blends: &[CustomVoiceBlend]) -> Result<(), String> {
        let mut inner = self.inner.lock();
        inner.blends = blends.to_vec();
        if let Some(ref eng) = inner.eng {
            eng.sync_custom_blends(blends).map_err(|e| e.to_string())
        } else {
            set_custom_voice_blends(blends);
            Ok(())
        }
    }

    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        let statuses = check_model_updates(&self.model_dir, self.use_gpu)
            .await
            .map_err(|e| e.to_string())?;
        let outdated: HashSet<String> = outdated_model_families(&statuses).into_iter().collect();
        let mut res = Vec::new();
        for spec in all_model_families() {
            if spec.id == MODEL_KOKORO_INTL {
                continue;
            }
            let Some(st) = statuses.get(spec.id) else {
                continue;
            };
            if !st.installed {
                continue;
            }
            res.push(ModelUpdateInfo {
                id: spec.id.to_string(),
                display_name: spec.short_name.to_string(),
                update_available: outdated.contains(spec.id) || st.update_available,
                reason: st.reason.clone(),
            });
        }
        Ok(res)
    }

    async fn apply_updates(
        &self,
        families: &[String],
        on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        {
            let mut inner = self.inner.lock();
            if let Some(eng) = inner.eng.take() {
                let _ = eng.close();
                inner.loaded_set.clear();
                reclaim_os_memory();
            }
        }
        let mut first_err: Option<String> = None;
        for fam in families {
            let prog = to_tts_progress(fam.clone(), on_progress.clone());
            if let Err(err) =
                force_update_model_family(&self.model_dir, fam, self.use_gpu, prog).await
            {
                if first_err.is_none() {
                    first_err = Some(err.to_string());
                }
            }
        }
        self.reload_installed();
        match first_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }

    fn voices(&self) -> Vec<String> {
        self.inner
            .lock()
            .eng
            .as_ref()
            .map(|e| e.voices())
            .unwrap_or_default()
    }

    fn num_speakers(&self) -> i32 {
        self.inner
            .lock()
            .eng
            .as_ref()
            .map(|e| e.num_speakers() as i32)
            .unwrap_or(0)
    }

    fn loaded_families(&self) -> Vec<String> {
        self.inner
            .lock()
            .eng
            .as_ref()
            .map(|e| e.loaded_families())
            .unwrap_or_default()
    }

    fn provider(&self) -> String {
        self.inner
            .lock()
            .eng
            .as_ref()
            .map(|e| e.provider())
            .unwrap_or_else(|| "none".to_string())
    }

    fn close(&self) -> Result<(), String> {
        let mut inner = self.inner.lock();
        inner.loaded_set.clear();
        if let Some(eng) = inner.eng.take() {
            return eng.close().map_err(|e| e.to_string());
        }
        Ok(())
    }
}

// --- STT Backend ---

/// Implements [`SttBackend`] using local Whisper engines or an external `whisper.cpp` sidecar URL.
pub struct WorkerSttBackend {
    model_dir: PathBuf,
    threads: i32,
    use_gpu: bool,
    whisper_url: String,
    engines: Mutex<HashMap<String, Arc<dyn SttEngine>>>,
    http_cli: reqwest::Client,
}

impl WorkerSttBackend {
    /// Constructs a speech-to-text backend for the worker.
    pub fn new(model_dir: &str, threads: i32, use_gpu: bool, whisper_url: &str) -> Self {
        let http_cli = reqwest::Client::builder()
            .timeout(Duration::from_secs(45))
            .build()
            .unwrap_or_else(|_| reqwest::Client::new());
        Self {
            model_dir: PathBuf::from(model_dir),
            threads: threads.max(1),
            use_gpu,
            whisper_url: whisper_url.trim().trim_end_matches('/').to_string(),
            engines: Mutex::new(HashMap::new()),
            http_cli,
        }
    }

    fn compute_device(&self) -> &'static str {
        if self.use_gpu {
            "auto"
        } else {
            "cpu"
        }
    }

    async fn transcribe_via_sidecar(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        prompt: &str,
    ) -> Result<SttTranscribeResponse, String> {
        let start = Instant::now();
        let wav_bytes = encode_wav16(samples, sample_rate);
        let file_part = Part::bytes(wav_bytes)
            .file_name("audio.wav")
            .mime_str("audio/wav")
            .map_err(|e| e.to_string())?;
        let mut form = Form::new()
            .part("file", file_part)
            .text("response_format", "verbose_json");
        if spoken_langs.len() == 1 {
            form = form.text("language", spoken_langs[0].clone());
        }
        if !prompt.is_empty() {
            form = form.text("prompt", prompt.to_string());
        }

        let target_url = if self.whisper_url.ends_with("/inference")
            || self.whisper_url.ends_with("/transcriptions")
        {
            self.whisper_url.clone()
        } else {
            format!("{}/inference", self.whisper_url)
        };

        let resp = self
            .http_cli
            .post(target_url)
            .multipart(form)
            .send()
            .await
            .map_err(|e| e.to_string())?;
        let status = resp.status();
        let raw = resp.bytes().await.map_err(|e| e.to_string())?;
        if !status.is_success() {
            return Err(format!(
                "whisper sidecar HTTP {}: {}",
                status.as_u16(),
                String::from_utf8_lossy(&raw).trim()
            ));
        }

        #[derive(Deserialize)]
        struct SidecarResp {
            #[serde(default)]
            text: String,
            #[serde(default)]
            language: String,
        }
        let parsed: SidecarResp =
            serde_json::from_slice(&raw[..raw.len().min(2 << 20)]).map_err(|e| e.to_string())?;
        let text = parsed.text.trim().to_string();
        let dur_ms = (samples.len() as i64) * 1000 / (sample_rate.max(16000) as i64);
        Ok(SttTranscribeResponse {
            raw_text: text.clone(),
            text,
            detected_lang: normalize_spoken_lang(&parsed.language).to_string(),
            provider: "Whisper Server".to_string(),
            audio_duration_ms: dur_ms,
            latency_ms: start.elapsed().as_millis() as i64,
        })
    }
}

#[async_trait]
impl SttBackend for WorkerSttBackend {
    async fn transcribe(
        &self,
        family: &str,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> Result<SttTranscribeResponse, String> {
        self.transcribe_with_prompt(family, samples, sample_rate, spoken_langs, "")
            .await
    }

    async fn transcribe_with_prompt(
        &self,
        family: &str,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        prompt: &str,
    ) -> Result<SttTranscribeResponse, String> {
        let prompt = sanitize_prompt(prompt);
        if !self.whisper_url.is_empty() {
            return self
                .transcribe_via_sidecar(samples, sample_rate, spoken_langs, &prompt)
                .await;
        }
        let norm = normalize_model_family(family);
        let existing = self.engines.lock().get(norm).cloned();
        let eng = match existing {
            Some(e) => e,
            None => {
                let _ = self.ensure_model(norm, None).await?;
                self.engines
                    .lock()
                    .get(norm)
                    .cloned()
                    .ok_or_else(|| "STT model not found".to_string())?
            }
        };
        let opts = TranscribeOptions { prompt };
        let tr = eng
            .transcribe_with_options(samples, sample_rate, spoken_langs, &opts)
            .await
            .map_err(|e| e.to_string())?;
        Ok(SttTranscribeResponse {
            text: tr.text,
            raw_text: tr.raw_text,
            detected_lang: tr.detected_lang,
            provider: eng.provider(),
            audio_duration_ms: tr.audio_duration.as_millis() as i64,
            latency_ms: tr.latency.as_millis() as i64,
        })
    }

    async fn ensure_model(
        &self,
        family: &str,
        on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        let norm = normalize_model_family(family);
        let display = stt_model_spec_by_id(norm)
            .map(|s| s.display_name.to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| norm.to_string());

        if !self.whisper_url.is_empty() {
            return Ok(ModelState {
                kind: MODEL_KIND_STT.to_string(),
                id: norm.to_string(),
                display_name: display,
                status: MODEL_STATUS_READY.to_string(),
                progress_pct: 100,
                loaded: true,
                provider: "Whisper Server".to_string(),
                installed_at: Utc::now().to_rfc3339(),
                ..Default::default()
            });
        }

        if !is_stt_model_installed(&self.model_dir, norm) {
            let prog = to_tts_progress(display.clone(), on_progress.clone());
            download_model_with_context(None, &self.model_dir, norm, prog)
                .await
                .map_err(|e| e.to_string())?;
        }
        if let Some(ref cb) = on_progress {
            cb(100, &format!("Loading {display}"));
        }

        let existing = self.engines.lock().get(norm).cloned();
        let eng = match existing {
            Some(e) => e,
            None => {
                let new_eng =
                    new_best_stt_engine(norm, &self.model_dir, self.threads, self.compute_device())
                        .map_err(|e| e.to_string())?;
                let mut map = self.engines.lock();
                if let Some(ex) = map.get(norm).cloned() {
                    let _ = new_eng.close();
                    ex
                } else {
                    map.insert(norm.to_string(), new_eng.clone());
                    new_eng
                }
            }
        };

        Ok(ModelState {
            kind: MODEL_KIND_STT.to_string(),
            id: norm.to_string(),
            display_name: display,
            status: MODEL_STATUS_READY.to_string(),
            progress_pct: 100,
            loaded: true,
            provider: eng.provider(),
            installed_at: Utc::now().to_rfc3339(),
            ..Default::default()
        })
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        let map = self.engines.lock();
        let mut out = Vec::new();
        for spec in all_stt_model_specs() {
            let installed = is_stt_model_installed(&self.model_dir, spec.id);
            let eng = map.get(spec.id);
            let loaded = eng.is_some();
            if !installed && !loaded && self.whisper_url.is_empty() {
                continue;
            }
            if !installed && !self.whisper_url.is_empty() && spec.id != DEFAULT_STT_MODEL_FAMILY {
                continue;
            }
            let provider = if let Some(e) = eng {
                e.provider()
            } else if !self.whisper_url.is_empty() {
                "Whisper Server".to_string()
            } else {
                "On disk (loads on demand)".to_string()
            };
            out.push(ModelState {
                kind: MODEL_KIND_STT.to_string(),
                id: spec.id.to_string(),
                display_name: spec.display_name.to_string(),
                status: MODEL_STATUS_READY.to_string(),
                progress_pct: 100,
                loaded: loaded || !self.whisper_url.is_empty(),
                provider,
                ..Default::default()
            });
        }
        out
    }

    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        if !self.whisper_url.is_empty() {
            return Ok(Vec::new());
        }
        let mut out = Vec::new();
        for spec in all_stt_model_specs() {
            if !is_ggml_model_installed(&self.model_dir, spec.id) {
                continue;
            }
            let (avail, _, _) = check_stt_model_update(&self.model_dir, spec.id).await;
            let reason = if avail {
                "Updated Whisper GGML weights available".to_string()
            } else {
                String::new()
            };
            out.push(ModelUpdateInfo {
                id: spec.id.to_string(),
                display_name: spec.display_name.to_string(),
                update_available: avail,
                reason,
            });
        }
        Ok(out)
    }

    async fn apply_updates(
        &self,
        families: &[String],
        on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        if !self.whisper_url.is_empty() {
            return Ok(());
        }
        let mut first_err: Option<String> = None;
        for fam in families {
            let norm = normalize_model_family(fam);
            if let Some(eng) = self.engines.lock().remove(norm) {
                let _ = eng.close();
            }
            let prog = to_tts_progress(norm.to_string(), on_progress.clone());
            if let Err(err) =
                force_download_model_with_context(None, &self.model_dir, norm, prog).await
            {
                if first_err.is_none() {
                    first_err = Some(err.to_string());
                }
                continue;
            }
            if let Ok(eng) =
                new_best_stt_engine(norm, &self.model_dir, self.threads, self.compute_device())
            {
                self.engines.lock().insert(norm.to_string(), eng);
            }
        }
        match first_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }

    fn provider(&self) -> String {
        if !self.whisper_url.is_empty() {
            return "Whisper Server".to_string();
        }
        if let Some(eng) = self.engines.lock().values().next() {
            return eng.provider();
        }
        "local".to_string()
    }

    fn close(&self) -> Result<(), String> {
        let drained: Vec<_> = self.engines.lock().drain().map(|(_, v)| v).collect();
        for eng in drained {
            let _ = eng.close();
        }
        Ok(())
    }
}

fn encode_wav16(samples: &[f32], sample_rate: u32) -> Vec<u8> {
    let sr = if sample_rate == 0 { 16000 } else { sample_rate };
    let pcm = encode_pcm16le(samples);
    let data_len = pcm.len() as u32;
    let mut buf = Vec::with_capacity(44 + pcm.len());
    buf.extend_from_slice(b"RIFF");
    buf.extend_from_slice(&(36 + data_len).to_le_bytes());
    buf.extend_from_slice(b"WAVEfmt ");
    buf.extend_from_slice(&16u32.to_le_bytes());
    buf.extend_from_slice(&1u16.to_le_bytes());
    buf.extend_from_slice(&1u16.to_le_bytes());
    buf.extend_from_slice(&sr.to_le_bytes());
    buf.extend_from_slice(&(sr * 2).to_le_bytes());
    buf.extend_from_slice(&2u16.to_le_bytes());
    buf.extend_from_slice(&16u16.to_le_bytes());
    buf.extend_from_slice(b"data");
    buf.extend_from_slice(&data_len.to_le_bytes());
    buf.extend_from_slice(&pcm);
    buf
}

// --- Translate Backend (Ollama Pool) ---

struct OllamaInstance {
    url: String,
    in_flight: AtomicI32,
    models: Mutex<HashSet<String>>,
    reachable: AtomicBool,
}

impl OllamaInstance {
    fn has_model(&self, model: &str) -> bool {
        let target = model.trim().to_ascii_lowercase();
        if target.is_empty() {
            return false;
        }
        let models = self.models.lock();
        if models.contains(&target) {
            return true;
        }
        if !target.contains(':') && models.contains(&format!("{target}:latest")) {
            return true;
        }
        false
    }
}

struct InFlightGuard<'a>(&'a AtomicI32);

impl Drop for InFlightGuard<'_> {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::SeqCst);
    }
}

struct TranslateInner {
    default_model: String,
    prompt_cfg: Option<OllamaPromptConfig>,
    models: HashMap<String, ModelState>,
    wait_poll_interval: Duration,
}

/// Implements [`TranslateBackend`] and [`LlmBackend`] backed by one or more Ollama
/// endpoints with model-affinity routing and least-in-flight selection.
pub struct WorkerTranslateBackend {
    instances: Vec<Arc<OllamaInstance>>,
    logf: LogFunc,
    svc: TranslateService,
    http_cli: reqwest::Client,
    stream_cli: reqwest::Client,
    inner: Mutex<TranslateInner>,
}

impl WorkerTranslateBackend {
    /// Constructs a translation backend targeting a single `ollama_url`.
    pub fn new(ollama_url: &str, logf: Option<LogFunc>) -> Self {
        let urls = parse_ollama_url_list(&[ollama_url]);
        Self::new_pool_sync(&urls, logf)
    }

    /// Constructs a translation/LLM backend pool targeting one or more Ollama URLs
    /// without blocking to fetch initial tags.
    pub fn new_pool_sync(ollama_urls: &[String], logf: Option<LogFunc>) -> Self {
        let logf = logf.unwrap_or_else(default_logf);
        let mut urls = parse_ollama_url_list(ollama_urls);
        if urls.is_empty() {
            urls.push(DEFAULT_OLLAMA_URL.to_string());
        }
        let instances = urls
            .into_iter()
            .map(|url| {
                Arc::new(OllamaInstance {
                    url,
                    in_flight: AtomicI32::new(0),
                    models: Mutex::new(HashSet::new()),
                    reachable: AtomicBool::new(false),
                })
            })
            .collect();

        let svc = TranslateService::new();
        let svc_cli = reqwest::Client::builder()
            .timeout(Duration::from_secs(15))
            .build()
            .unwrap_or_else(|_| reqwest::Client::new());
        svc.set_http_client(svc_cli);

        let http_cli = reqwest::Client::builder()
            .timeout(Duration::from_secs(10))
            .build()
            .unwrap_or_else(|_| reqwest::Client::new());
        let stream_cli = reqwest::Client::new();

        Self {
            instances,
            logf,
            svc,
            http_cli,
            stream_cli,
            inner: Mutex::new(TranslateInner {
                default_model: DEFAULT_OLLAMA_MODEL.to_string(),
                prompt_cfg: None,
                models: HashMap::new(),
                wait_poll_interval: Duration::from_secs(1),
            }),
        }
    }

    /// Constructs a translation/LLM backend pool and performs an initial `/api/tags` refresh.
    pub async fn new_pool(ollama_urls: &[String], logf: Option<LogFunc>) -> Self {
        let backend = Self::new_pool_sync(ollama_urls, logf);
        backend.refresh_tags().await;
        backend
    }

    #[cfg(test)]
    pub(crate) fn set_wait_poll_interval(&self, interval: Duration) {
        self.inner.lock().wait_poll_interval = interval;
    }

    /// Sets the worker-configured fallback Ollama translation model.
    pub fn set_default_model(&self, model: &str) {
        let trimmed = model.trim();
        let mut inner = self.inner.lock();
        if trimmed.is_empty() {
            inner.default_model = DEFAULT_OLLAMA_MODEL.to_string();
        } else {
            inner.default_model = trimmed.to_string();
        }
    }

    /// Sets an optional custom Ollama prompt configuration for worker translation calls.
    pub fn set_prompt_config(&self, cfg: Option<OllamaPromptConfig>) {
        self.inner.lock().prompt_cfg = cfg;
    }

    fn effective_model(&self, model: &str) -> String {
        let trimmed = model.trim();
        if !trimmed.is_empty() {
            return trimmed.to_string();
        }
        let def = self.inner.lock().default_model.trim().to_string();
        if !def.is_empty() {
            def
        } else {
            DEFAULT_OLLAMA_MODEL.to_string()
        }
    }

    /// Refreshes `/api/tags` concurrently across all configured Ollama instances.
    pub async fn refresh_tags(&self) {
        let mut set = JoinSet::new();
        for (idx, inst) in self.instances.iter().enumerate() {
            let cli = self.http_cli.clone();
            let url = inst.url.clone();
            set.spawn(async move {
                let res = fetch_tags_with_client(&cli, &url).await;
                (idx, res)
            });
        }
        let mut results: Vec<Option<Vec<String>>> = vec![None; self.instances.len()];
        while let Some(joined) = set.join_next().await {
            if let Ok((idx, Ok(names))) = joined {
                results[idx] = Some(names);
            }
        }

        let mut inner = self.inner.lock();
        let mut any_reachable = false;
        let mut merged: HashMap<String, ModelState> = HashMap::new();
        for (idx, inst) in self.instances.iter().enumerate() {
            match &results[idx] {
                Some(names) => {
                    inst.reachable.store(true, Ordering::SeqCst);
                    any_reachable = true;
                    let mut inst_models = HashSet::with_capacity(names.len());
                    for name in names {
                        inst_models.insert(name.to_ascii_lowercase());
                        merged.entry(name.clone()).or_insert_with(|| {
                            let prev_installed = inner
                                .models
                                .get(name)
                                .map(|m| m.installed_at.clone())
                                .unwrap_or_default();
                            ModelState {
                                kind: MODEL_KIND_TRANSLATE.to_string(),
                                id: name.clone(),
                                display_name: name.clone(),
                                status: MODEL_STATUS_READY.to_string(),
                                progress_pct: 100,
                                loaded: true,
                                provider: "Ollama".to_string(),
                                installed_at: prev_installed,
                                ..Default::default()
                            }
                        });
                    }
                    *inst.models.lock() = inst_models;
                }
                None => {
                    inst.reachable.store(false, Ordering::SeqCst);
                }
            }
        }
        if any_reachable {
            inner.models = merged;
        }
    }

    fn select_instance(&self, model: &str) -> Option<Arc<OllamaInstance>> {
        if self.instances.is_empty() {
            return None;
        }
        if self.instances.len() == 1 {
            return Some(self.instances[0].clone());
        }
        let mut best: Option<&Arc<OllamaInstance>> = None;
        let mut best_has_model = false;
        let mut best_in_flight = i32::MAX;
        for inst in &self.instances {
            let has_model = inst.has_model(model);
            let in_flight = inst.in_flight.load(Ordering::SeqCst);
            if best.is_none()
                || (has_model && !best_has_model)
                || (has_model == best_has_model && in_flight < best_in_flight)
            {
                best = Some(inst);
                best_has_model = has_model;
                best_in_flight = in_flight;
            }
        }
        best.cloned()
    }

    async fn has_model_on(&self, base_url: &str, model: &str) -> bool {
        let Ok(resp) = self
            .http_cli
            .post(format!("{base_url}/api/show"))
            .json(&json!({ "model": model }))
            .send()
            .await
        else {
            return false;
        };
        resp.status().is_success()
    }

    pub(crate) async fn pull_model_on(
        &self,
        base_url: &str,
        model: &str,
        on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        let mut resp = self
            .stream_cli
            .post(format!("{base_url}/api/pull"))
            .json(&json!({ "model": model, "stream": true }))
            .send()
            .await
            .map_err(|e| e.to_string())?;
        if !resp.status().is_success() {
            let status = resp.status().as_u16();
            let raw = resp.bytes().await.unwrap_or_default();
            let txt = String::from_utf8_lossy(&raw[..raw.len().min(1024)]);
            return Err(format!("ollama pull HTTP {status}: {}", txt.trim()));
        }

        #[derive(Deserialize)]
        struct PullChunk {
            #[serde(default)]
            status: String,
            #[serde(default)]
            error: String,
            #[serde(default)]
            total: i64,
            #[serde(default)]
            completed: i64,
        }

        let mut buf = Vec::new();
        let mut last_pct = -1i32;
        let mut saw_success = false;

        let mut process_line = |line: &[u8]| -> Result<(), String> {
            let trimmed = line.trim_ascii();
            if trimmed.is_empty() {
                return Ok(());
            }
            let Ok(chunk) = serde_json::from_slice::<PullChunk>(trimmed) else {
                return Ok(());
            };
            if !chunk.error.is_empty() {
                return Err(chunk.error);
            }
            if chunk.status.trim().eq_ignore_ascii_case("success") {
                saw_success = true;
            }
            if chunk.total > 0 {
                if let Some(ref cb) = on_progress {
                    let pct = ((chunk.completed * 100) / chunk.total).clamp(0, 99) as i32;
                    if pct != last_pct {
                        last_pct = pct;
                        cb(pct, &chunk.status);
                    }
                }
            }
            Ok(())
        };

        while let Some(chunk) = resp.chunk().await.map_err(|e| e.to_string())? {
            buf.extend_from_slice(&chunk);
            while let Some(pos) = buf.iter().position(|&b| b == b'\n') {
                let line: Vec<u8> = buf.drain(..=pos).collect();
                process_line(&line)?;
            }
        }
        if !buf.is_empty() {
            process_line(&buf)?;
        }

        if !saw_success {
            return Err(format!(
                "ollama pull {model:?} ended before reporting success"
            ));
        }
        Ok(())
    }

    async fn wait_for_ollama(&self, max_wait: Duration) -> Result<(), String> {
        let deadline = Instant::now() + max_wait;
        let poll_interval = {
            let d = self.inner.lock().wait_poll_interval;
            if d.is_zero() {
                Duration::from_secs(1)
            } else {
                d
            }
        };
        loop {
            let mut set = JoinSet::new();
            for (idx, inst) in self.instances.iter().enumerate() {
                let cli = self.http_cli.clone();
                let url = inst.url.clone();
                set.spawn(async move {
                    let res = fetch_tags_with_client(&cli, &url).await;
                    (idx, res)
                });
            }
            let mut ready = false;
            let mut last_err: Option<String> = None;
            while let Some(joined) = set.join_next().await {
                match joined {
                    Ok((idx, Ok(_))) => {
                        self.instances[idx].reachable.store(true, Ordering::SeqCst);
                        ready = true;
                    }
                    Ok((_, Err(e))) => {
                        if last_err.is_none() {
                            last_err = Some(e);
                        }
                    }
                    Err(_) => {}
                }
            }
            if ready {
                return Ok(());
            }
            if Instant::now() >= deadline {
                let urls: Vec<&str> = self.instances.iter().map(|i| i.url.as_str()).collect();
                return Err(format!(
                    "ollama unavailable at {} after {max_wait:?}: {}",
                    urls.join(", "),
                    last_err.unwrap_or_default()
                ));
            }
            tokio::time::sleep(poll_interval).await;
        }
    }

    async fn warm_model_on(&self, base_url: &str, model: &str) -> Result<(), String> {
        // Intentionally omit `keep_alive` so Ollama honors OLLAMA_KEEP_ALIVE.
        let resp = self
            .stream_cli
            .post(format!("{base_url}/api/generate"))
            .timeout(Duration::from_secs(120))
            .json(&json!({
                "model": model,
                "prompt": "",
                "stream": false,
            }))
            .send()
            .await
            .map_err(|e| e.to_string())?;
        if !resp.status().is_success() {
            let status = resp.status().as_u16();
            let raw = resp.bytes().await.unwrap_or_default();
            let txt = String::from_utf8_lossy(&raw[..raw.len().min(1024)]);
            return Err(format!("ollama warm HTTP {status}: {}", txt.trim()));
        }
        Ok(())
    }

    /// Issues a zero-prompt generate call so reachable Ollama instances hosting `model`
    /// preload weights into VRAM.
    pub async fn warm_model(&self, model: &str) -> Result<(), String> {
        let m = self.effective_model(model);
        self.refresh_tags().await;

        let mut targets = Vec::new();
        let mut fallback: Option<Arc<OllamaInstance>> = None;
        for inst in &self.instances {
            let reach = inst.reachable.load(Ordering::SeqCst);
            if reach && fallback.is_none() {
                fallback = Some(inst.clone());
            }
            if reach && inst.has_model(&m) {
                targets.push(inst.clone());
            }
        }
        if targets.is_empty() {
            if let Some(fb) = fallback {
                targets.push(fb);
            } else if let Some(first) = self.instances.first() {
                targets.push(first.clone());
            }
        }

        let mut last_err = None;
        let mut warmed = 0;
        for inst in targets {
            match self.warm_model_on(&inst.url, &m).await {
                Ok(()) => warmed += 1,
                Err(e) => last_err = Some(e),
            }
        }
        if warmed == 0 {
            if let Some(e) = last_err {
                return Err(e);
            }
        }
        Ok(())
    }

    /// Async variant of [`TranslateBackend::inspect_models`] that refreshes `/api/tags` first.
    pub async fn inspect_models_async(&self) -> Vec<ModelState> {
        self.refresh_tags().await;
        self.inspect_models()
    }

    async fn chat_ollama_once(
        &self,
        base_url: &str,
        model: &str,
        messages: &[LlmChatMessage],
        temp: f64,
        think: bool,
        format: Option<&Value>,
    ) -> Result<LlmChatResponse, ChatAttemptError> {
        #[derive(Serialize)]
        struct ChatOptions {
            temperature: f64,
        }
        #[derive(Serialize)]
        struct ChatReq<'a> {
            model: &'a str,
            messages: &'a [LlmChatMessage],
            stream: bool,
            think: bool,
            #[serde(skip_serializing_if = "Option::is_none")]
            format: Option<&'a Value>,
            options: ChatOptions,
        }
        #[derive(Deserialize)]
        struct ChatRespMsg {
            #[serde(default)]
            content: String,
            #[serde(default)]
            thinking: String,
        }
        #[derive(Deserialize)]
        struct ChatResp {
            #[serde(default)]
            message: Option<ChatRespMsg>,
            #[serde(default)]
            done_reason: String,
            #[serde(default)]
            prompt_eval_count: i32,
            #[serde(default)]
            eval_count: i32,
            #[serde(default)]
            error: String,
        }

        // Intentionally omit `keep_alive` and `options.num_ctx` so Ollama honors
        // OLLAMA_KEEP_ALIVE and OLLAMA_CONTEXT_LENGTH and shares the loaded runner.
        let payload = ChatReq {
            model,
            messages,
            stream: false,
            think,
            format,
            options: ChatOptions { temperature: temp },
        };
        let start = Instant::now();
        let resp = self
            .stream_cli
            .post(format!("{base_url}/api/chat"))
            .timeout(Duration::from_secs(60))
            .json(&payload)
            .send()
            .await
            .map_err(|e| ChatAttemptError::Other(format!("ollama chat failed: {e}")))?;

        if !resp.status().is_success() {
            let status = resp.status().as_u16();
            let raw = resp.bytes().await.unwrap_or_default();
            let txt = String::from_utf8_lossy(&raw[..raw.len().min(512)]);
            return Err(ChatAttemptError::Other(format!(
                "ollama chat HTTP {status}: {}",
                txt.trim()
            )));
        }

        let parsed: ChatResp = resp
            .json()
            .await
            .map_err(|e| ChatAttemptError::Other(format!("decode ollama chat response: {e}")))?;
        if !parsed.error.is_empty() {
            return Err(ChatAttemptError::Other(format!(
                "ollama chat error: {}",
                parsed.error
            )));
        }

        let msg = parsed.message.unwrap_or(ChatRespMsg {
            content: String::new(),
            thinking: String::new(),
        });
        let content = msg.content.trim().to_string();
        if content.is_empty() {
            if think && (!msg.thinking.trim().is_empty() || parsed.done_reason == "length") {
                return Err(ChatAttemptError::EmptyThinkContent);
            }
            return Err(ChatAttemptError::Other(
                "ollama chat returned empty content".to_string(),
            ));
        }

        Ok(LlmChatResponse {
            content,
            model: model.to_string(),
            provider: format!("Ollama ({model})"),
            prompt_tokens: parsed.prompt_eval_count,
            eval_tokens: parsed.eval_count,
            latency_ms: start.elapsed().as_millis() as i64,
        })
    }
}

enum ChatAttemptError {
    EmptyThinkContent,
    Other(String),
}

async fn fetch_tags_with_client(
    cli: &reqwest::Client,
    base_url: &str,
) -> Result<Vec<String>, String> {
    let resp = cli
        .get(format!("{base_url}/api/tags"))
        .timeout(Duration::from_secs(2))
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(format!("HTTP {}", resp.status().as_u16()));
    }
    let body = resp.bytes().await.map_err(|e| e.to_string())?;
    #[derive(Deserialize)]
    struct TagsResp {
        #[serde(default)]
        models: Vec<TagItem>,
    }
    #[derive(Deserialize)]
    struct TagItem {
        #[serde(default)]
        name: String,
    }
    let parsed: TagsResp =
        serde_json::from_slice(&body[..body.len().min(2 << 20)]).map_err(|e| e.to_string())?;
    let mut names: Vec<String> = parsed
        .models
        .into_iter()
        .map(|m| m.name.trim().to_string())
        .filter(|n| !n.is_empty())
        .collect();
    names.sort();
    Ok(names)
}

#[async_trait]
impl TranslateBackend for WorkerTranslateBackend {
    async fn translate(&self, req: TranslateRequest) -> Result<TranslateResponse, String> {
        let model = self.effective_model(&req.model);
        let prompt_cfg = self.inner.lock().prompt_cfg.clone();
        let inst = self
            .select_instance(&model)
            .ok_or_else(|| "no ollama instances configured".to_string())?;
        inst.in_flight.fetch_add(1, Ordering::SeqCst);
        let _guard = InFlightGuard(&inst.in_flight);

        let opts = TranslateOptions {
            provider: TRANSLATION_PROVIDER_OLLAMA.to_string(),
            endpoint_url: inst.url.clone(),
            model: model.clone(),
            source_lang: req.source_lang.clone(),
            target_lang: req.target_lang.clone(),
            bypass_cache: true,
            force_translate: req.force_translate,
            ollama_prompt: prompt_cfg,
            ..Default::default()
        };

        if !req.target_langs.is_empty() {
            let items = self
                .svc
                .translate_multi(
                    &req.text,
                    &req.source_lang,
                    &req.target_langs,
                    TRANSLATION_ROUTING_PRIORITY,
                    &[opts],
                )
                .await
                .map_err(|e| e.to_string())?;
            let mut out_map = std::collections::BTreeMap::new();
            for item in items {
                out_map.insert(item.lang, item.text);
            }
            let main = out_map.get(&req.target_lang).cloned().unwrap_or_default();
            return Ok(TranslateResponse {
                translated_text: main,
                source_lang: req.source_lang,
                provider: format!("Ollama ({model})"),
                translations: out_map,
            });
        }

        let res = self
            .svc
            .translate(&req.text, opts)
            .await
            .map_err(|e| e.to_string())?;
        Ok(TranslateResponse {
            translated_text: res.translated_text,
            source_lang: res.source_lang,
            provider: format!("Ollama ({model})"),
            translations: Default::default(),
        })
    }

    async fn ensure_model(
        &self,
        model: &str,
        on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        let m = self.effective_model(model);
        self.wait_for_ollama(Duration::from_secs(20)).await?;
        self.refresh_tags().await;

        let mut with_model = Vec::new();
        let mut reachable = Vec::new();
        for inst in &self.instances {
            if !inst.reachable.load(Ordering::SeqCst) {
                continue;
            }
            reachable.push(inst.clone());
            if self.has_model_on(&inst.url, &m).await {
                inst.models.lock().insert(m.to_ascii_lowercase());
                with_model.push(inst.clone());
            }
        }

        if with_model.is_empty() {
            let pull_target = reachable
                .first()
                .cloned()
                .or_else(|| self.instances.first().cloned())
                .ok_or_else(|| "no ollama instances configured".to_string())?;
            self.pull_model_on(&pull_target.url, &m, on_progress.clone())
                .await?;
            pull_target.reachable.store(true, Ordering::SeqCst);
            pull_target.models.lock().insert(m.to_ascii_lowercase());
            with_model.push(pull_target);
        }

        for inst in &with_model {
            if let Err(err) = self.warm_model_on(&inst.url, &m).await {
                (self.logf)(&format!(
                    "[Worker-Translate] Warning: failed to warm Ollama model {m:?} on {} into VRAM: {err}",
                    inst.url
                ));
            }
        }
        if let Some(ref cb) = on_progress {
            cb(100, "Ready");
        }
        let st = ModelState {
            kind: MODEL_KIND_TRANSLATE.to_string(),
            id: m.clone(),
            display_name: m.clone(),
            status: MODEL_STATUS_READY.to_string(),
            progress_pct: 100,
            loaded: true,
            provider: "Ollama".to_string(),
            installed_at: Utc::now().to_rfc3339(),
            ..Default::default()
        };
        self.inner.lock().models.insert(m, st.clone());
        Ok(st)
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        let target = self.effective_model("");
        let inner = self.inner.lock();
        for inst in &self.instances {
            if inst.has_model(&target) {
                if let Some(st) = inner.models.get(&target) {
                    return vec![st.clone()];
                }
                if !target.contains(':') {
                    if let Some(mut st) = inner.models.get(&format!("{target}:latest")).cloned() {
                        st.id = target.clone();
                        st.display_name = target;
                        return vec![st];
                    }
                }
                return vec![ModelState {
                    kind: MODEL_KIND_TRANSLATE.to_string(),
                    id: target.clone(),
                    display_name: target,
                    status: MODEL_STATUS_READY.to_string(),
                    progress_pct: 100,
                    loaded: true,
                    provider: "Ollama".to_string(),
                    ..Default::default()
                }];
            }
        }
        inner.models.get(&target).cloned().into_iter().collect()
    }

    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        let target = self.effective_model("");
        if target.is_empty() {
            return Ok(Vec::new());
        }
        let inner = self.inner.lock();
        if let Some(m) = inner.models.get(&target) {
            let disp = if m.display_name.trim().is_empty() {
                target.clone()
            } else {
                m.display_name.clone()
            };
            return Ok(vec![ModelUpdateInfo {
                id: target,
                display_name: disp,
                update_available: m.update_available,
                reason: m.update_reason.clone(),
            }]);
        }
        if !target.contains(':') {
            if let Some(m) = inner.models.get(&format!("{target}:latest")) {
                return Ok(vec![ModelUpdateInfo {
                    id: target.clone(),
                    display_name: target,
                    update_available: m.update_available,
                    reason: m.update_reason.clone(),
                }]);
            }
        }
        Ok(Vec::new())
    }

    async fn apply_updates(
        &self,
        models: &[String],
        on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        self.refresh_tags().await;
        let mut first_err: Option<String> = None;
        for m in models {
            let mut targets = Vec::new();
            let mut fallback: Option<Arc<OllamaInstance>> = None;
            for inst in &self.instances {
                if inst.reachable.load(Ordering::SeqCst) && fallback.is_none() {
                    fallback = Some(inst.clone());
                }
                if inst.has_model(m) {
                    targets.push(inst.clone());
                }
            }
            if targets.is_empty() {
                if let Some(fb) = fallback {
                    targets.push(fb);
                } else if let Some(first) = self.instances.first() {
                    targets.push(first.clone());
                }
            }
            for inst in targets {
                if let Err(err) = self.pull_model_on(&inst.url, m, on_progress.clone()).await {
                    if first_err.is_none() {
                        first_err = Some(err);
                    }
                }
            }
        }
        self.refresh_tags().await;
        match first_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }

    fn provider(&self) -> String {
        if self.instances.len() > 1 {
            format!("Ollama ({} instances)", self.instances.len())
        } else {
            "Ollama".to_string()
        }
    }

    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

#[async_trait]
impl LlmBackend for WorkerTranslateBackend {
    async fn chat(&self, req: LlmChatRequest) -> Result<LlmChatResponse, String> {
        let model = self.effective_model("");
        let temp = req.temperature.unwrap_or(0.35);
        let format_val = req
            .format_schema
            .clone()
            .or_else(|| req.format_json.then(|| json!("json")));

        let inst = self
            .select_instance(&model)
            .ok_or_else(|| "no ollama instances configured".to_string())?;
        inst.in_flight.fetch_add(1, Ordering::SeqCst);
        let _guard = InFlightGuard(&inst.in_flight);

        match self
            .chat_ollama_once(
                &inst.url,
                &model,
                &req.messages,
                temp,
                req.think,
                format_val.as_ref(),
            )
            .await
        {
            Ok(res) => Ok(res),
            Err(ChatAttemptError::EmptyThinkContent) if req.think => {
                (self.logf)(&format!(
                    "[WorkerLLM] model={model} exhausted context while thinking; retrying with think=false"
                ));
                self.chat_ollama_once(
                    &inst.url,
                    &model,
                    &req.messages,
                    temp,
                    false,
                    format_val.as_ref(),
                )
                .await
                .map_err(|e| match e {
                    ChatAttemptError::EmptyThinkContent => {
                        "ollama chat returned empty content".to_string()
                    }
                    ChatAttemptError::Other(msg) => msg,
                })
            }
            Err(ChatAttemptError::EmptyThinkContent) => {
                Err("ollama chat returned empty content".to_string())
            }
            Err(ChatAttemptError::Other(msg)) => Err(msg),
        }
    }
}

// --- GPU Telemetry Probe ---

/// Returns a cached GPU telemetry probe invoking `nvidia-smi` without visible console windows.
pub fn new_nvidia_smi_probe() -> GpuProbe {
    let cache: Arc<Mutex<(Option<GpuInfo>, Option<Instant>)>> = Arc::new(Mutex::new((None, None)));
    Arc::new(move || {
        {
            let guard = cache.lock();
            if let Some(at) = guard.1 {
                if at.elapsed() < Duration::from_secs(15) {
                    return guard.0.clone();
                }
            }
        }

        let mut cmd = std::process::Command::new("nvidia-smi");
        cmd.args([
            "--query-gpu=name,memory.used,memory.total",
            "--format=csv,noheader,nounits",
        ]);
        configure_subprocess(&mut cmd);

        let info = cmd.output().ok().and_then(|out| {
            if !out.status.success() {
                return None;
            }
            let text = String::from_utf8_lossy(&out.stdout);
            let line = text.lines().next()?.trim();
            let mut parts = line.split(',');
            let name = parts.next()?.trim().to_string();
            let used = parts.next()?.trim().parse::<i32>().unwrap_or(0);
            let total = parts.next()?.trim().parse::<i32>().unwrap_or(0);
            Some(GpuInfo {
                name,
                vram_used_mb: used,
                vram_total_mb: total,
            })
        });

        let mut guard = cache.lock();
        *guard = (info.clone(), Some(Instant::now()));
        info
    })
}

// --- Ollama Discovery & Optional Auto-Start ---

/// Summarizes reachability and installed models for a single Ollama endpoint.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct OllamaInstanceStatus {
    pub url: String,
    pub reachable: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub models: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub error: String,
}

/// Summarizes live reachability, available models, and local installation state of Ollama.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct OllamaStatus {
    pub reachable: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub models: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub error: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub binary_path: String,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub managed_running: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub instances: Vec<OllamaInstanceStatus>,
}

/// Locates the local `ollama` executable if installed in `PATH` or standard Windows paths.
pub fn find_ollama_binary() -> String {
    let exe_name = if cfg!(windows) {
        "ollama.exe"
    } else {
        "ollama"
    };
    if let Ok(path_var) = std::env::var("PATH") {
        for dir in std::env::split_paths(&path_var) {
            let cand = dir.join(exe_name);
            if cand.is_file() {
                return cand.to_string_lossy().into_owned();
            }
        }
    }
    let mut candidates = Vec::new();
    if let Ok(local_app) = std::env::var("LOCALAPPDATA") {
        if !local_app.is_empty() {
            candidates.push(
                Path::new(&local_app)
                    .join("Programs")
                    .join("Ollama")
                    .join("ollama.exe"),
            );
        }
    }
    if let Ok(prog_files) = std::env::var("ProgramFiles") {
        if !prog_files.is_empty() {
            candidates.push(Path::new(&prog_files).join("Ollama").join("ollama.exe"));
        }
    }
    for cand in candidates {
        if cand.is_file() {
            return cand.to_string_lossy().into_owned();
        }
    }
    String::new()
}

async fn check_single_ollama(base_url: &str) -> OllamaInstanceStatus {
    let target = base_url.trim().trim_end_matches('/');
    let url = if target.is_empty() {
        DEFAULT_OLLAMA_URL.to_string()
    } else {
        target.to_string()
    };
    let cli = reqwest::Client::builder()
        .timeout(Duration::from_secs(2))
        .build()
        .unwrap_or_else(|_| reqwest::Client::new());
    match fetch_tags_with_client(&cli, &url).await {
        Ok(models) => OllamaInstanceStatus {
            url,
            reachable: true,
            models,
            error: String::new(),
        },
        Err(error) => OllamaInstanceStatus {
            url,
            reachable: false,
            models: Vec::new(),
            error,
        },
    }
}

/// Probes `ollama_url/api/tags` and returns its live reachability and model tags.
pub async fn check_ollama(ollama_url: &str) -> OllamaStatus {
    let urls = parse_ollama_url_list(&[ollama_url]);
    check_ollama_pool(&urls).await
}

/// Probes all configured Ollama endpoints concurrently and aggregates reachability and models.
pub async fn check_ollama_pool(ollama_urls: &[String]) -> OllamaStatus {
    let mut urls = parse_ollama_url_list(ollama_urls);
    if urls.is_empty() {
        urls.push(DEFAULT_OLLAMA_URL.to_string());
    }
    let mut status = OllamaStatus {
        binary_path: find_ollama_binary(),
        instances: vec![OllamaInstanceStatus::default(); urls.len()],
        ..Default::default()
    };

    let mut set = JoinSet::new();
    for (idx, u) in urls.into_iter().enumerate() {
        set.spawn(async move {
            let st = check_single_ollama(&u).await;
            (idx, st)
        });
    }
    while let Some(joined) = set.join_next().await {
        if let Ok((idx, inst)) = joined {
            status.instances[idx] = inst;
        }
    }

    let mut model_set = BTreeSet::new();
    let mut errs = Vec::new();
    let single = status.instances.len() == 1;
    for inst in &status.instances {
        if inst.reachable {
            status.reachable = true;
            for m in &inst.models {
                model_set.insert(m.clone());
            }
        } else if !inst.error.is_empty() {
            if single {
                errs.push(inst.error.clone());
            } else {
                errs.push(format!("{}: {}", inst.url, inst.error));
            }
        }
    }
    status.models = model_set.into_iter().collect();
    if !status.reachable && !errs.is_empty() {
        status.error = errs.join("; ");
    }
    status
}

/// Reports whether `raw_url` points to `localhost`, `127.0.0.1`, or `::1`.
pub fn is_loopback_url(raw_url: &str) -> bool {
    let Ok(parsed) = Url::parse(raw_url.trim()) else {
        return false;
    };
    let Some(host) = parsed.host_str() else {
        return false;
    };
    tc_netguard::is_loopback_host(host)
}

/// Optionally spawns and tracks a managed local `ollama serve` subprocess.
/// Stops ONLY the subprocess it spawned.
pub struct OllamaManager {
    child: AsyncMutex<Option<tokio::process::Child>>,
    running: AtomicBool,
    logf: LogFunc,
}

impl OllamaManager {
    /// Creates an [`OllamaManager`] with optional diagnostic logging.
    pub fn new(logf: Option<LogFunc>) -> Self {
        Self {
            child: AsyncMutex::new(None),
            running: AtomicBool::new(false),
            logf: logf.unwrap_or_else(default_logf),
        }
    }

    /// Reports whether a managed `ollama serve` child spawned by this manager is alive.
    pub fn running(&self) -> bool {
        self.running.load(Ordering::SeqCst)
    }

    /// Starts local `ollama serve` if `ollama_url` is loopback, Ollama is unreachable,
    /// and an `ollama` binary is installed.
    pub async fn ensure_started(&self, ollama_url: &str) -> Result<(), String> {
        let target = ollama_url.trim().trim_end_matches('/');
        let url = if target.is_empty() {
            DEFAULT_OLLAMA_URL
        } else {
            target
        };
        if !is_loopback_url(url) {
            return Ok(());
        }
        if check_ollama(url).await.reachable {
            return Ok(());
        }
        let bin = find_ollama_binary();
        if bin.is_empty() {
            return Err(
                "ollama binary not found in PATH or standard install locations".to_string(),
            );
        }

        let mut guard = self.child.lock().await;
        if let Some(ref mut existing) = *guard {
            if existing.try_wait().ok().flatten().is_none() {
                return Ok(());
            }
            *guard = None;
            self.running.store(false, Ordering::SeqCst);
        }

        let mut cmd = tokio::process::Command::new(&bin);
        cmd.arg("serve")
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null());
        configure_tokio_subprocess(&mut cmd);
        if let Ok(parsed) = Url::parse(url) {
            if let Some(host_str) = parsed.host_str() {
                let host_header = match parsed.port() {
                    Some(p) => format!("{host_str}:{p}"),
                    None => host_str.to_string(),
                };
                cmd.env("OLLAMA_HOST", host_header);
            }
        }
        let child = cmd
            .spawn()
            .map_err(|e| format!("start ollama serve: {e}"))?;
        *guard = Some(child);
        self.running.store(true, Ordering::SeqCst);
        drop(guard);

        (self.logf)(&format!(
            "[Worker-Ollama] Started local Ollama daemon ({bin})"
        ));

        let deadline = Instant::now() + Duration::from_secs(5);
        while Instant::now() < deadline {
            if check_ollama(url).await.reachable {
                return Ok(());
            }
            let exited = {
                let mut g = self.child.lock().await;
                if let Some(ref mut c) = *g {
                    if c.try_wait().ok().flatten().is_some() {
                        *g = None;
                        self.running.store(false, Ordering::SeqCst);
                        true
                    } else {
                        false
                    }
                } else {
                    true
                }
            };
            if exited {
                return Err("ollama serve exited immediately after startup".to_string());
            }
            tokio::time::sleep(Duration::from_millis(250)).await;
        }
        Ok(())
    }

    /// Terminates the managed `ollama serve` child if one was spawned by this manager.
    pub async fn stop(&self) -> Result<(), String> {
        let child_opt = {
            let mut guard = self.child.lock().await;
            self.running.store(false, Ordering::SeqCst);
            guard.take()
        };
        if let Some(mut child) = child_opt {
            let _ = child.kill().await;
            let _ = child.wait().await;
        }
        Ok(())
    }
}
