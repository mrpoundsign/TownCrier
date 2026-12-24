//! Unified HTTP remote processing server (`axum::Router`) for TTS, STT,
//! Translation, LLM chat, client-driven model installation, per-model telemetry,
//! and idle automatic updates.
//!
//! Ported from Go `pkg/remote/server.go`.

use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use axum::body::{Body, Bytes};
use axum::extract::{DefaultBodyLimit, State};
use axum::http::{header, HeaderMap, HeaderValue, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Json, Router};
use chrono::{DateTime, Utc};
use futures_util::stream;
use parking_lot::{Mutex, RwLock};
use serde::{Deserialize, Serialize};
use tc_config::{normalize_custom_voice_blends, CustomVoiceBlend, DEFAULT_OLLAMA_MODEL};
use tokio::sync::{mpsc, watch};
use tokio::task::JoinHandle;

use crate::{
    base64_decode_std, blend_content_id, constant_time_eq, decode_pcm16le, encode_pcm_frame,
    infer_tts_family_from_voice, model_key, Capabilities, DiscoveryBeacon, EnsureModelsRequest,
    GpuInfo, InfoResponse, LlmChatRequest, LlmChatResponse, ModelState, PriorityGate, RemoteError,
    SttTranscribeResponse, SynthesizeRequest, TranslateRequest, TranslateResponse,
    DEFAULT_BLEND_IDLE_DURATION, DEFAULT_MAX_CUSTOM_BLENDS, DEFAULT_STT_MODEL,
    DEFAULT_UPDATE_IDLE_DURATION, MODEL_KIND_STT, MODEL_KIND_TRANSLATE, MODEL_KIND_TTS,
    MODEL_STATUS_DOWNLOADING, MODEL_STATUS_ERROR, MODEL_STATUS_LOADING, MODEL_STATUS_QUEUED,
    MODEL_STATUS_READY, MODEL_STATUS_UPDATING, STATE_LOADING, STATE_READY, STATE_UPDATING,
};

const DEFAULT_CLIENT_LEASE_TTL: Duration = Duration::from_secs(45);
const DEFAULT_UPDATE_CHECK_INTERVAL: Duration = Duration::from_secs(30 * 60);
const MAX_STT_UPLOAD_BYTES: usize = 32 << 20;
const MAX_REMOTE_STT_PROMPT_BYTES: usize = 400;

/// Reports download/install progress in `[0, 100]`.
pub type ProgressCallback = Arc<dyn Fn(i32, &str) + Send + Sync>;

/// Optional probe returning current GPU utilization/VRAM telemetry.
pub type GpuProbe = Arc<dyn Fn() -> Option<GpuInfo> + Send + Sync>;

/// Clock source used by [`Server`] for lease expiry, idle updates, and blend eviction.
pub type NowFunc = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;

/// Reports whether an installed model has an available upstream update.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ModelUpdateInfo {
    pub id: String,
    pub display_name: String,
    pub update_available: bool,
    pub reason: String,
}

/// Executes TTS synthesis and model lifecycle operations for [`Server`].
#[async_trait]
pub trait TtsBackend: Send + Sync {
    fn synthesize(&self, text: &str, voice_id: &str, speed: f32)
        -> Result<(Vec<f32>, u32), String>;
    fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: &mut dyn FnMut(&[f32], u32) -> bool,
    ) -> Result<(), String>;
    async fn ensure_model(
        &self,
        family: &str,
        on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String>;
    fn inspect_models(&self) -> Vec<ModelState>;
    fn sync_blends(&self, blends: &[CustomVoiceBlend]) -> Result<(), String>;
    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String>;
    async fn apply_updates(
        &self,
        families: &[String],
        on_progress: Option<ProgressCallback>,
    ) -> Result<(), String>;
    fn voices(&self) -> Vec<String>;
    fn num_speakers(&self) -> i32;
    fn loaded_families(&self) -> Vec<String>;
    fn provider(&self) -> String;
    fn close(&self) -> Result<(), String>;

    /// Optional dynamic allowlist for composite peer routers whose allowed TTS families
    /// are the union of local and connected peer workers.
    fn allowed_tts_models(&self) -> Option<Vec<String>> {
        None
    }
}

/// Executes speech transcription and Whisper model lifecycle operations for [`Server`].
#[async_trait]
pub trait SttBackend: Send + Sync {
    async fn transcribe(
        &self,
        family: &str,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> Result<SttTranscribeResponse, String>;

    /// Optional stateless per-request prompt hint (defaults to calling `transcribe`).
    async fn transcribe_with_prompt(
        &self,
        family: &str,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        _prompt: &str,
    ) -> Result<SttTranscribeResponse, String> {
        self.transcribe(family, samples, sample_rate, spoken_langs)
            .await
    }

    async fn ensure_model(
        &self,
        family: &str,
        on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String>;
    fn inspect_models(&self) -> Vec<ModelState>;
    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String>;
    async fn apply_updates(
        &self,
        families: &[String],
        on_progress: Option<ProgressCallback>,
    ) -> Result<(), String>;
    fn provider(&self) -> String;
    fn close(&self) -> Result<(), String>;
}

/// Executes translation and LLM/model lifecycle operations for [`Server`].
#[async_trait]
pub trait TranslateBackend: Send + Sync {
    async fn translate(&self, req: TranslateRequest) -> Result<TranslateResponse, String>;
    async fn ensure_model(
        &self,
        model: &str,
        on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String>;
    fn inspect_models(&self) -> Vec<ModelState>;
    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String>;
    async fn apply_updates(
        &self,
        models: &[String],
        on_progress: Option<ProgressCallback>,
    ) -> Result<(), String>;
    fn provider(&self) -> String;
    fn close(&self) -> Result<(), String>;

    /// Optionally exposes an [`LlmBackend`] backed by this translation host.
    /// When [`ServerConfig::llm`] is `None`, the returned backend is wired with
    /// `llm_owned_by_translate = true` so readiness tracks the configured translate model.
    fn as_llm_backend(&self) -> Option<Arc<dyn LlmBackend>> {
        None
    }
}

/// Executes general chat completions via the worker's LLM host (e.g. Ollama).
#[async_trait]
pub trait LlmBackend: Send + Sync {
    async fn chat(&self, req: LlmChatRequest) -> Result<LlmChatResponse, String>;
}

/// Configures a [`Server`] instance.
#[derive(Default)]
pub struct ServerConfig {
    pub version: String,
    pub auth_token: String,
    pub requested_models_path: Option<PathBuf>,
    pub update_check_interval: Duration,
    pub update_idle_duration: Duration,
    pub max_custom_blends: usize,
    pub blend_idle_duration: Duration,
    /// Defaults to `true` when `None`.
    pub auto_install_missing: Option<bool>,
    pub now_func: Option<NowFunc>,
    pub stt_model: String,
    pub translate_model: String,
    pub tts_models: Vec<String>,
    pub preload_allowed_tts: bool,
    pub tts: Option<Arc<dyn TtsBackend>>,
    pub stt: Option<Arc<dyn SttBackend>>,
    pub translate: Option<Arc<dyn TranslateBackend>>,
    pub llm: Option<Arc<dyn LlmBackend>>,
    /// Explicitly marks `llm` as sharing the configured `translate` model's readiness.
    pub llm_owned_by_translate: bool,
    /// When `true`, `/v1/llm/chat` runs on separate hardware and bypasses the local priority gate.
    pub dedicated_llm: bool,
    pub gpu_probe: Option<GpuProbe>,
}

#[derive(Debug, Clone)]
struct ModelInstallJob {
    kind: String,
    id: String,
}

#[derive(Debug, Clone)]
struct TrackedBlend {
    blend: CustomVoiceBlend,
    last_referenced_at: DateTime<Utc>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
struct PersistedRequests {
    #[serde(flatten)]
    ensure: EnsureModelsRequest,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    blend_last_referenced: BTreeMap<String, i64>,
}

struct ServerState {
    state: String,
    message: String,
    clients: BTreeMap<String, DateTime<Utc>>,
    last_activity_at: DateTime<Utc>,
    models: BTreeMap<String, ModelState>,
    blends_by_id: BTreeMap<String, TrackedBlend>,
    client_blends: BTreeMap<String, BTreeSet<String>>,
    requested: EnsureModelsRequest,
    queued_keys: BTreeSet<String>,
    updating: bool,
    last_checked_at: Option<DateTime<Utc>>,
}

struct LifecycleState {
    started: bool,
    cancel_tx: Option<watch::Sender<bool>>,
    handles: Vec<JoinHandle<()>>,
}

/// Unified remote processing HTTP server exposed as an [`axum::Router`].
pub struct Server {
    version: String,
    auth_token: String,
    requested_models_path: Option<PathBuf>,
    update_check_interval: Duration,
    update_idle_duration: Duration,
    max_custom_blends: usize,
    blend_idle_duration: Duration,
    auto_install_missing: bool,
    now_func: Option<NowFunc>,
    stt_model: String,
    translate_model: String,
    allowed_tts_models: Vec<String>,
    allowed_tts_set: Option<BTreeSet<String>>,
    preload_allowed_tts: bool,
    client_ttl: Duration,

    tts: Option<Arc<dyn TtsBackend>>,
    stt: Option<Arc<dyn SttBackend>>,
    translate: Option<Arc<dyn TranslateBackend>>,
    llm: Option<Arc<dyn LlmBackend>>,
    llm_owned_by_translate: bool,
    dedicated_llm: bool,
    gate: PriorityGate,
    gpu_probe: Option<GpuProbe>,

    install_tx: mpsc::Sender<ModelInstallJob>,
    install_rx: Mutex<Option<mpsc::Receiver<ModelInstallJob>>>,

    inner: RwLock<ServerState>,
    lifecycle: Mutex<LifecycleState>,
}

impl Server {
    /// Constructs a unified remote processing HTTP server wrapped in an `Arc`.
    pub fn new(cfg: ServerConfig) -> Arc<Self> {
        let now_func = cfg.now_func;
        let now = now_func.as_ref().map(|f| f()).unwrap_or_else(Utc::now);

        let check_int = if cfg.update_check_interval.is_zero() {
            DEFAULT_UPDATE_CHECK_INTERVAL
        } else {
            cfg.update_check_interval
        };
        let idle_dur = if cfg.update_idle_duration.is_zero() {
            DEFAULT_UPDATE_IDLE_DURATION
        } else {
            cfg.update_idle_duration
        };
        let max_blends =
            if cfg.max_custom_blends == 0 || cfg.max_custom_blends > DEFAULT_MAX_CUSTOM_BLENDS {
                DEFAULT_MAX_CUSTOM_BLENDS
            } else {
                cfg.max_custom_blends
            };
        let blend_idle = if cfg.blend_idle_duration.is_zero() {
            DEFAULT_BLEND_IDLE_DURATION
        } else {
            cfg.blend_idle_duration
        };
        let auto_install = cfg.auto_install_missing.unwrap_or(true);
        let tr_model = {
            let m = cfg.translate_model.trim();
            if m.is_empty() {
                DEFAULT_OLLAMA_MODEL.to_string()
            } else {
                m.to_string()
            }
        };
        let stt_model = normalize_remote_stt_model(&cfg.stt_model);
        let (allowed_tts_models, allowed_tts_set) = normalize_allowed_tts_models(&cfg.tts_models);

        let mut llm_owned_by_translate = cfg.llm_owned_by_translate;
        let mut llm_backend = cfg.llm;
        if llm_backend.is_none() {
            if let Some(ref tr) = cfg.translate {
                if let Some(lb) = tr.as_llm_backend() {
                    llm_backend = Some(lb);
                    llm_owned_by_translate = true;
                }
            }
        }

        let (install_tx, install_rx) = mpsc::channel(128);

        let srv = Arc::new(Self {
            version: cfg.version.trim().to_string(),
            auth_token: cfg.auth_token.trim().to_string(),
            requested_models_path: cfg.requested_models_path,
            update_check_interval: check_int,
            update_idle_duration: idle_dur,
            max_custom_blends: max_blends,
            blend_idle_duration: blend_idle,
            auto_install_missing: auto_install,
            now_func,
            stt_model,
            translate_model: tr_model,
            allowed_tts_models,
            allowed_tts_set,
            preload_allowed_tts: cfg.preload_allowed_tts,
            client_ttl: DEFAULT_CLIENT_LEASE_TTL,
            tts: cfg.tts,
            stt: cfg.stt,
            translate: cfg.translate,
            llm: llm_backend,
            llm_owned_by_translate,
            dedicated_llm: cfg.dedicated_llm,
            gate: PriorityGate::new(),
            gpu_probe: cfg.gpu_probe,
            install_tx,
            install_rx: Mutex::new(Some(install_rx)),
            inner: RwLock::new(ServerState {
                state: STATE_READY.to_string(),
                message: "Ready".to_string(),
                clients: BTreeMap::new(),
                last_activity_at: now,
                models: BTreeMap::new(),
                blends_by_id: BTreeMap::new(),
                client_blends: BTreeMap::new(),
                requested: EnsureModelsRequest::default(),
                queued_keys: BTreeSet::new(),
                updating: false,
                last_checked_at: None,
            }),
            lifecycle: Mutex::new(LifecycleState {
                started: false,
                cancel_tx: None,
                handles: Vec::new(),
            }),
        });

        srv.seed_initial_models();
        srv.load_persisted_requested_models();
        srv
    }

    /// Builds the `axum::Router` serving all unified `/v1/*` remote processing routes.
    pub fn router(self: &Arc<Self>) -> Router {
        Router::new()
            .route("/v1/health", get(handle_health))
            .route("/v1/info", get(handle_health))
            .route("/v1/client/heartbeat", post(handle_heartbeat))
            .route("/v1/client/disconnect", post(handle_disconnect))
            .route(
                "/v1/models/ensure",
                post(handle_ensure_models).layer(DefaultBodyLimit::max(2 << 20)),
            )
            .route("/v1/models/check-updates", post(handle_check_updates))
            .route("/v1/models/apply-updates", post(handle_apply_updates))
            .route(
                "/v1/tts/synthesize",
                post(handle_synthesize).layer(DefaultBodyLimit::max(1 << 20)),
            )
            .route(
                "/v1/synthesize",
                post(handle_synthesize).layer(DefaultBodyLimit::max(1 << 20)),
            )
            .route(
                "/v1/stt/transcribe",
                post(handle_stt_transcribe).layer(DefaultBodyLimit::max(MAX_STT_UPLOAD_BYTES)),
            )
            .route(
                "/v1/translate",
                post(handle_translate).layer(DefaultBodyLimit::max(1 << 20)),
            )
            .route(
                "/v1/llm/chat",
                post(handle_llm_chat).layer(DefaultBodyLimit::max(1 << 20)),
            )
            .with_state(Arc::clone(self))
    }

    /// Launches background model install workers and the 1-hour idle auto-update loop.
    pub fn start(self: &Arc<Self>) {
        let mut lc = self.lifecycle.lock();
        if lc.started {
            return;
        }
        lc.started = true;
        let (cancel_tx, cancel_rx) = watch::channel(false);
        lc.cancel_tx = Some(cancel_tx);

        let req_copy = self.inner.read().requested.clone();
        if !req_copy.tts_models.is_empty()
            || req_copy.ensure_stt
            || !req_copy.stt_models.is_empty()
            || req_copy.ensure_translate
            || !req_copy.translate_models.is_empty()
            || !req_copy.custom_blends.is_empty()
        {
            self.enqueue_ensure_models(&req_copy);
        }
        if self.tts.is_some() && self.preload_allowed_tts && !self.allowed_tts_models.is_empty() {
            for fam in &self.allowed_tts_models {
                self.enqueue_model(MODEL_KIND_TTS, fam);
            }
        }

        if let Some(mut rx) = self.install_rx.lock().take() {
            let s1 = Arc::clone(self);
            let mut c1 = cancel_rx.clone();
            lc.handles.push(tokio::spawn(async move {
                loop {
                    tokio::select! {
                        _ = c1.changed() => {
                            if *c1.borrow() {
                                break;
                            }
                        }
                        job = rx.recv() => {
                            match job {
                                Some(j) => s1.run_install_job(j).await,
                                None => break,
                            }
                        }
                    }
                }
                // Preserve receiver so a restart is possible if stop() is called.
                *s1.install_rx.lock() = Some(rx);
            }));
        }

        let s2 = Arc::clone(self);
        let mut c2 = cancel_rx;
        let tick_dur = self
            .update_check_interval
            .min(self.blend_idle_duration)
            .min(Duration::from_secs(300))
            .max(Duration::from_secs(1));
        lc.handles.push(tokio::spawn(async move {
            let mut ticker = tokio::time::interval(tick_dur);
            ticker.tick().await;
            loop {
                tokio::select! {
                    _ = c2.changed() => {
                        if *c2.borrow() {
                            break;
                        }
                    }
                    _ = ticker.tick() => {
                        s2.run_scheduled_update_tick().await;
                    }
                }
            }
        }));
    }

    /// Stops background workers started by [`Server::start`].
    pub async fn stop(&self) {
        let (cancel_tx, handles) = {
            let mut lc = self.lifecycle.lock();
            lc.started = false;
            (lc.cancel_tx.take(), std::mem::take(&mut lc.handles))
        };
        if let Some(tx) = cancel_tx {
            let _ = tx.send(true);
        }
        for h in handles {
            let _ = h.await;
        }
    }

    /// Updates the server's top-level lifecycle state and message.
    pub fn set_state(&self, state: &str, message: &str) {
        let mut st = self.inner.write();
        st.state = state.to_string();
        st.message = message.to_string();
    }

    fn now(&self) -> DateTime<Utc> {
        self.now_func.as_ref().map(|f| f()).unwrap_or_else(Utc::now)
    }

    fn effective_stt_model(&self) -> String {
        normalize_remote_stt_model(&self.stt_model)
    }

    fn effective_translate_model(&self) -> String {
        let m = self.translate_model.trim();
        if m.is_empty() {
            DEFAULT_OLLAMA_MODEL.to_string()
        } else {
            m.to_string()
        }
    }

    fn effective_allowed_tts_models(&self) -> (Vec<String>, Option<BTreeSet<String>>) {
        if let Some(ref tts) = self.tts {
            if let Some(dyn_list) = tts.allowed_tts_models() {
                return normalize_allowed_tts_models(&dyn_list);
            }
        }
        (
            self.allowed_tts_models.clone(),
            self.allowed_tts_set.clone(),
        )
    }

    fn is_tts_model_allowed(&self, fam: &str) -> bool {
        let (_, allowed_set) = self.effective_allowed_tts_models();
        match allowed_set {
            None => true,
            Some(ref set) if set.is_empty() => true,
            Some(ref set) => set.contains(&normalize_allowed_tts_family(fam)),
        }
    }

    fn seed_initial_models(&self) {
        let (_, allowed_set) = self.effective_allowed_tts_models();
        let mut st = self.inner.write();
        if let Some(ref tts) = self.tts {
            for m in tts.inspect_models() {
                if let Some(filtered) = self.filter_model_for_server_with_tts_allowed(
                    MODEL_KIND_TTS,
                    m,
                    allowed_set.as_ref(),
                ) {
                    st.models
                        .insert(model_key(MODEL_KIND_TTS, &filtered.id), filtered);
                }
            }
        }
        if let Some(ref stt) = self.stt {
            for m in stt.inspect_models() {
                if let Some(filtered) = self.filter_model_for_server_with_tts_allowed(
                    MODEL_KIND_STT,
                    m,
                    allowed_set.as_ref(),
                ) {
                    st.models
                        .insert(model_key(MODEL_KIND_STT, &filtered.id), filtered);
                }
            }
        }
        if let Some(ref tr) = self.translate {
            for m in tr.inspect_models() {
                if let Some(filtered) = self.filter_model_for_server_with_tts_allowed(
                    MODEL_KIND_TRANSLATE,
                    m,
                    allowed_set.as_ref(),
                ) {
                    st.models
                        .insert(model_key(MODEL_KIND_TRANSLATE, &filtered.id), filtered);
                }
            }
        }
    }

    fn sync_dynamic_tts_models(&self) {
        let Some(ref tts) = self.tts else { return };
        if tts.allowed_tts_models().is_none() {
            return;
        }
        let items = tts.inspect_models();
        let (_, allowed_set) = self.effective_allowed_tts_models();

        let mut st = self.inner.write();
        if let Some(ref set) = allowed_set {
            if !set.is_empty() {
                st.models.retain(|_, ms| {
                    if ms.kind != MODEL_KIND_TTS {
                        return true;
                    }
                    if matches!(
                        ms.status.as_str(),
                        MODEL_STATUS_QUEUED
                            | MODEL_STATUS_DOWNLOADING
                            | MODEL_STATUS_LOADING
                            | MODEL_STATUS_UPDATING
                    ) {
                        return true;
                    }
                    set.contains(&normalize_allowed_tts_family(&ms.id))
                });
            }
        }
        for m in items {
            let Some(mut filtered) = self.filter_model_for_server_with_tts_allowed(
                MODEL_KIND_TTS,
                m,
                allowed_set.as_ref(),
            ) else {
                continue;
            };
            let key = model_key(MODEL_KIND_TTS, &filtered.id);
            if let Some(cur) = st.models.get(&key) {
                if matches!(
                    cur.status.as_str(),
                    MODEL_STATUS_QUEUED
                        | MODEL_STATUS_DOWNLOADING
                        | MODEL_STATUS_LOADING
                        | MODEL_STATUS_UPDATING
                ) {
                    continue;
                }
                if cur.update_available && !filtered.update_available {
                    filtered.update_available = true;
                    filtered.update_reason = cur.update_reason.clone();
                }
            }
            st.models.insert(key, filtered);
        }
    }

    fn filter_model_for_server_with_tts_allowed(
        &self,
        kind: &str,
        mut m: ModelState,
        allowed_tts_set: Option<&BTreeSet<String>>,
    ) -> Option<ModelState> {
        m.kind = kind.to_string();
        match kind {
            MODEL_KIND_TTS => {
                let norm = normalize_allowed_tts_family(&m.id);
                if let Some(set) = allowed_tts_set {
                    if !set.is_empty() && !set.contains(&norm) {
                        return None;
                    }
                }
                m.id = norm;
                Some(m)
            }
            MODEL_KIND_STT => {
                let norm = normalize_remote_stt_model(&m.id);
                if norm != self.effective_stt_model() {
                    return None;
                }
                m.id = norm;
                Some(m)
            }
            MODEL_KIND_TRANSLATE => {
                let target = self.effective_translate_model();
                if !translate_model_matches(&m.id, &target) {
                    return None;
                }
                m.id = target.clone();
                if m.display_name.trim().is_empty()
                    || translate_model_matches(&m.display_name, &target)
                {
                    m.display_name = target;
                }
                Some(m)
            }
            _ => Some(m),
        }
    }

    fn prune_clients_locked(&self, st: &mut ServerState, now: DateTime<Utc>) {
        let ttl = chrono::Duration::from_std(self.client_ttl)
            .unwrap_or_else(|_| chrono::Duration::seconds(45));
        let expired: Vec<String> = st
            .clients
            .iter()
            .filter(|(_, seen)| now.signed_duration_since(**seen) > ttl)
            .map(|(id, _)| id.clone())
            .collect();
        for id in expired {
            st.clients.remove(&id);
            st.client_blends.remove(&id);
        }
    }

    /// Updates a client lease timestamp and refreshes its referenced blends.
    pub fn touch_client(&self, client_id: &str) {
        let id = client_id.trim();
        let now = self.now();
        let mut st = self.inner.write();
        if !id.is_empty() {
            st.clients.insert(id.to_string(), now);
            let refs: Vec<String> = st
                .client_blends
                .get(id)
                .map(|s| s.iter().cloned().collect())
                .unwrap_or_default();
            for cid in refs {
                if let Some(tb) = st.blends_by_id.get_mut(&cid) {
                    tb.last_referenced_at = now;
                }
            }
        }
        self.prune_clients_locked(&mut st, now);
        st.last_activity_at = now;
    }

    /// Removes a client lease and its blend references.
    pub fn remove_client(&self, client_id: &str) {
        let id = client_id.trim();
        if id.is_empty() {
            return;
        }
        let mut st = self.inner.write();
        st.clients.remove(id);
        st.client_blends.remove(id);
    }

    /// Prunes expired leases and returns the current number of active clients.
    pub fn active_clients(&self) -> usize {
        let now = self.now();
        let mut st = self.inner.write();
        self.prune_clients_locked(&mut st, now);
        st.clients.len()
    }

    /// Returns a snapshot of server state, capabilities, GPU telemetry, and per-model state.
    pub fn info(&self) -> InfoResponse {
        self.sync_dynamic_tts_models();
        let (allowed_tts_list, allowed_tts_set) = self.effective_allowed_tts_models();
        let now = self.now();

        let (mut state, mut msg, active, idle_sec, models, updates_pending, active_blends) = {
            let mut st = self.inner.write();
            self.prune_clients_locked(&mut st, now);
            let active = st.clients.len();
            let idle_sec = if active > 0 {
                0
            } else {
                now.signed_duration_since(st.last_activity_at)
                    .num_seconds()
                    .max(0)
            };
            let mut updates_pending = false;
            let mut has_working = false;
            let mut any_ready = false;
            for m in st.models.values() {
                if m.update_available {
                    updates_pending = true;
                }
                if matches!(
                    m.status.as_str(),
                    MODEL_STATUS_QUEUED
                        | MODEL_STATUS_DOWNLOADING
                        | MODEL_STATUS_LOADING
                        | MODEL_STATUS_UPDATING
                ) {
                    has_working = true;
                }
                if m.status == MODEL_STATUS_READY {
                    any_ready = true;
                }
            }
            let mut state = st.state.clone();
            let mut msg = st.message.clone();
            if st.updating && state == STATE_READY {
                state = STATE_UPDATING.to_string();
                msg = "Updating models...".to_string();
            } else if has_working && state == STATE_READY && !any_ready {
                state = STATE_LOADING.to_string();
                msg = "Installing requested models...".to_string();
            }
            (
                state,
                msg,
                active,
                idle_sec,
                st.models.clone(),
                updates_pending,
                st.blends_by_id.len(),
            )
        };

        let _ = (&mut state, &mut msg);
        let mut info = InfoResponse {
            state,
            message: msg,
            version: self.version.clone(),
            capabilities: Capabilities {
                tts: self.tts.is_some(),
                stt: self.stt.is_some(),
                translate: self.translate.is_some(),
                llm: self.llm.is_some(),
            },
            models,
            active_clients: active as i32,
            idle_seconds: idle_sec,
            update_idle_seconds: self.update_idle_duration.as_secs() as i64,
            updates_pending,
            active_blends: active_blends as i32,
            max_blends: self.max_custom_blends as i32,
            blend_idle_seconds: self.blend_idle_duration.as_secs() as i64,
            ..Default::default()
        };

        let mut providers = Vec::new();
        if let Some(ref tts) = self.tts {
            info.voices = tts.voices();
            info.num_speakers = tts.num_speakers();
            let loaded = tts.loaded_families();
            if let Some(ref set) = allowed_tts_set {
                if !set.is_empty() {
                    info.loaded_families = loaded
                        .into_iter()
                        .filter(|fam| set.contains(&normalize_allowed_tts_family(fam)))
                        .collect();
                    info.allowed_tts_models = allowed_tts_list;
                } else {
                    info.loaded_families = loaded;
                }
            } else {
                info.loaded_families = loaded;
            }
            let p = tts.provider();
            if !p.trim().is_empty() {
                providers.push(format!("TTS: {}", p.trim()));
            }
        }
        if let Some(ref stt) = self.stt {
            info.stt_model = self.effective_stt_model();
            let p = stt.provider();
            if !p.trim().is_empty() {
                providers.push(format!("STT: {}", p.trim()));
            }
        }
        if let Some(ref tr) = self.translate {
            info.translate_model = self.effective_translate_model();
            let p = tr.provider();
            if !p.trim().is_empty() {
                providers.push(format!("Translate: {}", p.trim()));
            }
        }
        info.provider = providers.join(" | ");

        if let Some(ref probe) = self.gpu_probe {
            info.gpu = probe();
        }
        info
    }

    /// Constructs a UDP discovery beacon describing this worker.
    pub fn beacon(&self, name: &str, port: u16) -> DiscoveryBeacon {
        let info = self.info();
        DiscoveryBeacon {
            name: name.to_string(),
            port,
            state: info.state,
            message: info.message,
            provider: info.provider,
            capabilities: info.capabilities,
            gpu: info.gpu,
            loaded_families: info.loaded_families,
            allowed_tts_models: info.allowed_tts_models,
            requires_auth: !self.auth_token.is_empty(),
            version: info.version,
            ..Default::default()
        }
    }

    /// Returns whether a model is currently tracked as [`MODEL_STATUS_READY`].
    pub fn is_model_ready(&self, kind: &str, id: &str) -> bool {
        if self.is_model_ready_cached(kind, id) {
            return true;
        }
        if kind == MODEL_KIND_TTS {
            if let Some(ref tts) = self.tts {
                if tts.allowed_tts_models().is_some() {
                    self.sync_dynamic_tts_models();
                    return self.is_model_ready_cached(kind, id);
                }
            }
        }
        false
    }

    fn is_model_ready_cached(&self, kind: &str, id: &str) -> bool {
        let st = self.inner.read();
        if let Some(ms) = st.models.get(&model_key(kind, id)) {
            if ms.status == MODEL_STATUS_READY {
                return true;
            }
        }
        if kind == MODEL_KIND_TTS && id.eq_ignore_ascii_case("kokoro_intl") {
            if let Some(ms) = st.models.get(&model_key(MODEL_KIND_TTS, "kokoro")) {
                if ms.status == MODEL_STATUS_READY {
                    return true;
                }
            }
        }
        if kind == MODEL_KIND_TTS && id.eq_ignore_ascii_case("kokoro") {
            if let Some(ms) = st.models.get(&model_key(MODEL_KIND_TTS, "kokoro_intl")) {
                if ms.status == MODEL_STATUS_READY {
                    return true;
                }
            }
        }
        false
    }

    fn check_auth(&self, headers: &HeaderMap) -> bool {
        if self.auth_token.is_empty() {
            return true;
        }
        let Some(auth) = headers
            .get(header::AUTHORIZATION)
            .and_then(|v| v.to_str().ok())
        else {
            return false;
        };
        let auth = auth.trim();
        let Some(token) = auth.strip_prefix("Bearer ") else {
            return false;
        };
        constant_time_eq(token.as_bytes(), self.auth_token.as_bytes())
    }

    fn client_id_from_headers(headers: &HeaderMap) -> String {
        headers
            .get("x-towncrier-client-id")
            .and_then(|v| v.to_str().ok())
            .map(str::trim)
            .unwrap_or("")
            .to_string()
    }

    fn blend_ref_count_locked(st: &ServerState, cid: &str) -> usize {
        st.client_blends
            .values()
            .filter(|s| s.contains(cid))
            .count()
    }

    fn evict_expired_blends_locked(&self, st: &mut ServerState, now: DateTime<Utc>) -> usize {
        let idle = chrono::Duration::from_std(self.blend_idle_duration)
            .unwrap_or_else(|_| chrono::Duration::hours(24));
        let victims: Vec<String> = st
            .blends_by_id
            .iter()
            .filter(|(cid, tb)| {
                Self::blend_ref_count_locked(st, cid) == 0
                    && now.signed_duration_since(tb.last_referenced_at) >= idle
            })
            .map(|(cid, _)| cid.clone())
            .collect();
        let count = victims.len();
        for cid in victims {
            st.blends_by_id.remove(&cid);
        }
        count
    }

    fn evict_oldest_unreferenced_blend_locked(st: &mut ServerState) -> bool {
        let victim = st
            .blends_by_id
            .iter()
            .filter(|(cid, _)| Self::blend_ref_count_locked(st, cid) == 0)
            .min_by(|(id_a, a), (id_b, b)| {
                a.last_referenced_at
                    .cmp(&b.last_referenced_at)
                    .then_with(|| id_a.cmp(id_b))
            })
            .map(|(cid, _)| cid.clone());
        if let Some(cid) = victim {
            st.blends_by_id.remove(&cid);
            true
        } else {
            false
        }
    }

    fn rebuild_requested_blends_locked(st: &mut ServerState) -> bool {
        let mut blends: Vec<CustomVoiceBlend> = st
            .blends_by_id
            .values()
            .map(|tb| tb.blend.clone())
            .collect();
        blends.sort_by(|a, b| a.id.cmp(&b.id));
        if st.requested.custom_blends == blends {
            return false;
        }
        st.requested.custom_blends = blends;
        true
    }

    fn snapshot_persisted_locked(st: &ServerState) -> PersistedRequests {
        let mut ts = BTreeMap::new();
        for (cid, tb) in &st.blends_by_id {
            if let Some(ns) = tb.last_referenced_at.timestamp_nanos_opt() {
                if ns > 0 {
                    ts.insert(cid.clone(), ns);
                }
            }
        }
        PersistedRequests {
            ensure: st.requested.clone(),
            blend_last_referenced: ts,
        }
    }

    fn sync_client_blends(
        &self,
        client_id: &str,
        raw_blends: &[CustomVoiceBlend],
    ) -> Result<bool, RemoteError> {
        let entries = normalize_blend_entries(raw_blends);
        if entries.len() > self.max_custom_blends {
            return Err(RemoteError::Other(format!(
                "{} (maximum {})",
                RemoteError::BlendLimitReached,
                self.max_custom_blends
            )));
        }

        let now = self.now();
        let (changed, snap) = {
            let mut st = self.inner.write();
            self.prune_clients_locked(&mut st, now);
            let evicted = self.evict_expired_blends_locked(&mut st, now);
            let mut changed = evicted > 0;

            let prev_client_set = if !client_id.is_empty() {
                st.client_blends.get(client_id).cloned()
            } else {
                None
            };
            let prev_blends = st.blends_by_id.clone();

            let new_client_set: BTreeSet<String> = entries.iter().map(|e| e.id.clone()).collect();
            if !client_id.is_empty() {
                if !new_client_set.is_empty() {
                    st.client_blends
                        .insert(client_id.to_string(), new_client_set);
                } else {
                    st.client_blends.remove(client_id);
                }
            }

            for entry in entries {
                let cid = entry.id.clone();
                if let Some(existing) = st.blends_by_id.get(&cid) {
                    if existing.blend != entry {
                        changed = true;
                    }
                    st.blends_by_id.insert(
                        cid,
                        TrackedBlend {
                            blend: entry,
                            last_referenced_at: now,
                        },
                    );
                    continue;
                }
                while st.blends_by_id.len() >= self.max_custom_blends {
                    if !Self::evict_oldest_unreferenced_blend_locked(&mut st) {
                        st.blends_by_id = prev_blends;
                        if !client_id.is_empty() {
                            if let Some(old_set) = prev_client_set {
                                st.client_blends.insert(client_id.to_string(), old_set);
                            } else {
                                st.client_blends.remove(client_id);
                            }
                        }
                        return Err(RemoteError::Other(format!(
                            "{} (maximum {})",
                            RemoteError::BlendLimitReached,
                            self.max_custom_blends
                        )));
                    }
                }
                st.blends_by_id.insert(
                    cid,
                    TrackedBlend {
                        blend: entry,
                        last_referenced_at: now,
                    },
                );
                changed = true;
            }

            if Self::rebuild_requested_blends_locked(&mut st) {
                changed = true;
            }
            let snap = if changed {
                Some(Self::snapshot_persisted_locked(&st))
            } else {
                None
            };
            (changed, snap)
        };

        if let (Some(path), Some(snap)) = (&self.requested_models_path, snap) {
            let _ = save_requested_models_file(path, &snap);
        }
        Ok(changed)
    }

    fn register_inline_blend(&self, b: CustomVoiceBlend) -> Result<(String, bool), RemoteError> {
        let norm = normalize_custom_voice_blends(&[b]);
        let Some(mut entry) = norm.into_iter().next() else {
            return Err(RemoteError::Other("invalid custom voice blend".to_string()));
        };
        let cid = blend_content_id(&entry);
        entry.id = cid.clone();

        let now = self.now();
        let (changed, snap) = {
            let mut st = self.inner.write();
            self.prune_clients_locked(&mut st, now);
            let evicted = self.evict_expired_blends_locked(&mut st, now);
            let mut changed = evicted > 0;

            if let Some(existing) = st.blends_by_id.get(&cid) {
                if existing.blend != entry {
                    changed = true;
                }
                st.blends_by_id.insert(
                    cid.clone(),
                    TrackedBlend {
                        blend: entry,
                        last_referenced_at: now,
                    },
                );
            } else {
                while st.blends_by_id.len() >= self.max_custom_blends {
                    if !Self::evict_oldest_unreferenced_blend_locked(&mut st) {
                        return Err(RemoteError::Other(format!(
                            "{} (maximum {})",
                            RemoteError::BlendLimitReached,
                            self.max_custom_blends
                        )));
                    }
                }
                st.blends_by_id.insert(
                    cid.clone(),
                    TrackedBlend {
                        blend: entry,
                        last_referenced_at: now,
                    },
                );
                changed = true;
            }

            if Self::rebuild_requested_blends_locked(&mut st) {
                changed = true;
            }
            let snap = if changed {
                Some(Self::snapshot_persisted_locked(&st))
            } else {
                None
            };
            (changed, snap)
        };

        if let (Some(path), Some(snap)) = (&self.requested_models_path, snap) {
            let _ = save_requested_models_file(path, &snap);
        }
        Ok((cid, changed))
    }

    fn touch_blend_reference(&self, voice_id: &str) {
        let id = voice_id.trim();
        if id.is_empty() {
            return;
        }
        let now = self.now();
        let mut st = self.inner.write();
        if let Some(tb) = st.blends_by_id.get_mut(id) {
            tb.last_referenced_at = now;
        }
    }

    /// Removes all unreferenced custom blends whose idle duration has reached `blend_idle_duration`.
    pub fn evict_idle_blends(&self) -> usize {
        let now = self.now();
        let (evicted, snap) = {
            let mut st = self.inner.write();
            self.prune_clients_locked(&mut st, now);
            let evicted = self.evict_expired_blends_locked(&mut st, now);
            if evicted == 0 {
                return 0;
            }
            Self::rebuild_requested_blends_locked(&mut st);
            (evicted, Self::snapshot_persisted_locked(&st))
        };

        if let Some(ref path) = self.requested_models_path {
            let _ = save_requested_models_file(path, &snap);
        }
        if let Some(ref tts) = self.tts {
            let _ = tts.sync_blends(&self.all_custom_blends());
        }
        evicted
    }

    fn all_custom_blends(&self) -> Vec<CustomVoiceBlend> {
        let st = self.inner.read();
        let mut out: Vec<CustomVoiceBlend> = st
            .blends_by_id
            .values()
            .map(|tb| tb.blend.clone())
            .collect();
        out.sort_by(|a, b| a.id.cmp(&b.id));
        out
    }

    fn enqueue_ensure_models(&self, req: &EnsureModelsRequest) {
        let mut jobs = Vec::new();
        for b in &req.custom_blends {
            let fam = normalize_allowed_tts_family(&b.family);
            if !fam.is_empty() && self.is_tts_model_allowed(&fam) {
                jobs.push(ModelInstallJob {
                    kind: MODEL_KIND_TTS.to_string(),
                    id: fam,
                });
            }
        }
        if self.tts.is_some() {
            for fam in &req.tts_models {
                let norm = normalize_allowed_tts_family(fam);
                if !norm.is_empty() && self.is_tts_model_allowed(&norm) {
                    jobs.push(ModelInstallJob {
                        kind: MODEL_KIND_TTS.to_string(),
                        id: norm,
                    });
                }
            }
        }
        if self.stt.is_some() && (req.ensure_stt || !req.stt_models.is_empty()) {
            jobs.push(ModelInstallJob {
                kind: MODEL_KIND_STT.to_string(),
                id: self.effective_stt_model(),
            });
        }
        if self.translate.is_some() && (req.ensure_translate || !req.translate_models.is_empty()) {
            jobs.push(ModelInstallJob {
                kind: MODEL_KIND_TRANSLATE.to_string(),
                id: self.effective_translate_model(),
            });
        }

        self.record_persisted_requests(&jobs);
        for j in jobs {
            self.enqueue_model(&j.kind, &j.id);
        }
    }

    fn record_persisted_requests(&self, jobs: &[ModelInstallJob]) {
        if jobs.is_empty() {
            return;
        }
        let snap = {
            let mut st = self.inner.write();
            let mut changed = false;
            for j in jobs {
                match j.kind.as_str() {
                    MODEL_KIND_TTS => {
                        if !st.requested.tts_models.contains(&j.id) {
                            st.requested.tts_models.push(j.id.clone());
                            changed = true;
                        }
                    }
                    MODEL_KIND_STT => {
                        if !st.requested.ensure_stt || !st.requested.stt_models.is_empty() {
                            st.requested.ensure_stt = true;
                            st.requested.stt_models.clear();
                            changed = true;
                        }
                    }
                    MODEL_KIND_TRANSLATE
                        if !st.requested.ensure_translate
                            || !st.requested.translate_models.is_empty() =>
                    {
                        st.requested.ensure_translate = true;
                        st.requested.translate_models.clear();
                        changed = true;
                    }
                    _ => {}
                }
            }
            if Self::rebuild_requested_blends_locked(&mut st) {
                changed = true;
            }
            if changed {
                Some(Self::snapshot_persisted_locked(&st))
            } else {
                None
            }
        };
        if let (Some(path), Some(snap)) = (&self.requested_models_path, snap) {
            let _ = save_requested_models_file(path, &snap);
        }
    }

    fn enqueue_model(&self, kind: &str, id: &str) {
        let kind = kind.trim().to_ascii_lowercase();
        let mut id = id.trim().to_string();
        if kind.is_empty() || id.is_empty() {
            return;
        }
        if kind == MODEL_KIND_TTS {
            id = normalize_allowed_tts_family(&id);
            if id.is_empty() || !self.is_tts_model_allowed(&id) {
                return;
            }
        }
        let key = model_key(&kind, &id);
        {
            let mut st = self.inner.write();
            if st.queued_keys.contains(&key) {
                return;
            }
            if let Some(existing) = st.models.get(&key) {
                if existing.status == MODEL_STATUS_READY && existing.loaded {
                    return;
                }
            }
            st.queued_keys.insert(key.clone());
            let entry = st.models.entry(key.clone()).or_insert_with(|| ModelState {
                kind: kind.clone(),
                id: id.clone(),
                display_name: id.clone(),
                ..Default::default()
            });
            entry.status = MODEL_STATUS_QUEUED.to_string();
            entry.error.clear();
            entry.progress_pct = 0;
        }

        if self
            .install_tx
            .try_send(ModelInstallJob { kind, id })
            .is_err()
        {
            self.inner.write().queued_keys.remove(&key);
        }
    }

    async fn run_install_job(self: &Arc<Self>, job: ModelInstallJob) {
        let key = model_key(&job.kind, &job.id);
        self.update_model_progress(&job.kind, &job.id, MODEL_STATUS_DOWNLOADING, 0, "");

        let s_prog = Arc::clone(self);
        let j_kind = job.kind.clone();
        let j_id = job.id.clone();
        let on_prog: ProgressCallback = Arc::new(move |pct, msg| {
            let status = if pct >= 100 || msg.to_ascii_lowercase().contains("load") {
                MODEL_STATUS_LOADING
            } else {
                MODEL_STATUS_DOWNLOADING
            };
            s_prog.update_model_progress(&j_kind, &j_id, status, pct, "");
        });

        let result: Option<Result<ModelState, String>> = match job.kind.as_str() {
            MODEL_KIND_TTS => match self.tts {
                Some(ref tts) => {
                    let res = tts.ensure_model(&job.id, Some(on_prog)).await;
                    if res.is_ok() {
                        let _ = tts.sync_blends(&self.all_custom_blends());
                    }
                    Some(res)
                }
                None => None,
            },
            MODEL_KIND_STT => match self.stt {
                Some(ref stt) => Some(stt.ensure_model(&job.id, Some(on_prog)).await),
                None => None,
            },
            MODEL_KIND_TRANSLATE => match self.translate {
                Some(ref tr) => Some(tr.ensure_model(&job.id, Some(on_prog)).await),
                None => None,
            },
            _ => None,
        };

        let mut st = self.inner.write();
        st.queued_keys.remove(&key);
        match result {
            Some(Err(err)) => {
                let entry = st.models.entry(key).or_default();
                entry.kind = job.kind;
                entry.id = job.id;
                entry.status = MODEL_STATUS_ERROR.to_string();
                entry.error = err;
            }
            Some(Ok(mut res_state)) => {
                res_state.kind = job.kind;
                if res_state.id.is_empty() {
                    res_state.id = job.id;
                }
                if res_state.status.is_empty() {
                    res_state.status = MODEL_STATUS_READY.to_string();
                }
                res_state.progress_pct = 100;
                res_state.error.clear();
                st.models.insert(key, res_state);
            }
            None => {}
        }
    }

    fn update_model_progress(&self, kind: &str, id: &str, status: &str, pct: i32, err_msg: &str) {
        let key = model_key(kind, id);
        let mut st = self.inner.write();
        let entry = st.models.entry(key).or_default();
        entry.kind = kind.to_string();
        if entry.id.is_empty() {
            entry.id = id.to_string();
        }
        if entry.display_name.is_empty() {
            entry.display_name = id.to_string();
        }
        entry.status = status.to_string();
        if pct >= 0 {
            entry.progress_pct = pct.min(100);
        }
        if !err_msg.is_empty() {
            entry.error = err_msg.to_string();
        }
    }

    /// Evicts expired unreferenced blends, performs a read-only update check when elapsed,
    /// and applies pending updates ONLY if `active_clients == 0` and idle >= `update_idle_duration`.
    pub async fn run_scheduled_update_tick(&self) {
        self.evict_idle_blends();

        let now = self.now();
        let need_check = {
            let st = self.inner.read();
            match st.last_checked_at {
                None => true,
                Some(last) => {
                    let interval = chrono::Duration::from_std(self.update_check_interval)
                        .unwrap_or_else(|_| chrono::Duration::minutes(30));
                    now.signed_duration_since(last) >= interval
                }
            }
        };
        if need_check {
            let _ = self.check_updates_now().await;
        }
        if !self.should_apply_idle_updates() {
            return;
        }
        let _ = self.apply_updates_now().await;
    }

    /// Reports whether zero active clients are connected AND idle time has reached `update_idle_duration`.
    pub fn should_apply_idle_updates(&self) -> bool {
        let now = self.now();
        let mut st = self.inner.write();
        self.prune_clients_locked(&mut st, now);
        let active = st.clients.len();
        let idle = now.signed_duration_since(st.last_activity_at);
        let updating = st.updating;
        let has_pending = st.models.values().any(|m| m.update_available);
        drop(st);

        if updating || !has_pending || active > 0 {
            return false;
        }
        let req = chrono::Duration::from_std(self.update_idle_duration)
            .unwrap_or_else(|_| chrono::Duration::hours(1));
        idle >= req
    }

    /// Queries configured backends for available upstream model updates and refreshes `ModelState` flags.
    pub async fn check_updates_now(&self) -> Result<(), RemoteError> {
        let mut first_err: Option<String> = None;
        let (_, allowed_set) = self.effective_allowed_tts_models();

        let apply_updates_list = |kind: &str, updates: Vec<ModelUpdateInfo>| {
            let mut st = self.inner.write();
            for u in updates {
                let candidate = ModelState {
                    kind: kind.to_string(),
                    id: u.id,
                    display_name: u.display_name,
                    status: MODEL_STATUS_READY.to_string(),
                    ..Default::default()
                };
                let Some(filtered) = self.filter_model_for_server_with_tts_allowed(
                    kind,
                    candidate,
                    allowed_set.as_ref(),
                ) else {
                    continue;
                };
                let key = model_key(kind, &filtered.id);
                let entry = st.models.entry(key).or_insert_with(|| filtered.clone());
                if !filtered.display_name.is_empty() && entry.display_name.is_empty() {
                    entry.display_name = filtered.display_name;
                }
                entry.update_available = u.update_available;
                entry.update_reason = u.reason;
            }
        };

        if let Some(ref tts) = self.tts {
            match tts.check_updates().await {
                Ok(list) => apply_updates_list(MODEL_KIND_TTS, list),
                Err(e) if first_err.is_none() => first_err = Some(e),
                Err(_) => {}
            }
        }
        if let Some(ref stt) = self.stt {
            match stt.check_updates().await {
                Ok(list) => apply_updates_list(MODEL_KIND_STT, list),
                Err(e) if first_err.is_none() => first_err = Some(e),
                Err(_) => {}
            }
        }
        if let Some(ref tr) = self.translate {
            match tr.check_updates().await {
                Ok(list) => apply_updates_list(MODEL_KIND_TRANSLATE, list),
                Err(e) if first_err.is_none() => first_err = Some(e),
                Err(_) => {}
            }
        }

        self.inner.write().last_checked_at = Some(self.now());
        match first_err {
            Some(e) => Err(RemoteError::Other(e)),
            None => Ok(()),
        }
    }

    /// Downloads and reloads any models marked `update_available = true`.
    pub async fn apply_updates_now(&self) -> Result<(), RemoteError> {
        let (tts_ids, stt_ids, tr_ids) = {
            let mut st = self.inner.write();
            if st.updating {
                return Err(RemoteError::Other(
                    "model update is already in progress".to_string(),
                ));
            }
            let mut tts_ids = Vec::new();
            let mut stt_ids = Vec::new();
            let mut tr_ids = Vec::new();
            for m in st.models.values() {
                if !m.update_available {
                    continue;
                }
                match m.kind.as_str() {
                    MODEL_KIND_TTS => tts_ids.push(m.id.clone()),
                    MODEL_KIND_STT => stt_ids.push(m.id.clone()),
                    MODEL_KIND_TRANSLATE => tr_ids.push(m.id.clone()),
                    _ => {}
                }
            }
            if tts_ids.is_empty() && stt_ids.is_empty() && tr_ids.is_empty() {
                return Ok(());
            }
            st.updating = true;
            for id in &tts_ids {
                Self::mark_updating_locked(&mut st, MODEL_KIND_TTS, id);
            }
            for id in &stt_ids {
                Self::mark_updating_locked(&mut st, MODEL_KIND_STT, id);
            }
            for id in &tr_ids {
                Self::mark_updating_locked(&mut st, MODEL_KIND_TRANSLATE, id);
            }
            (tts_ids, stt_ids, tr_ids)
        };

        struct UpdatingGuard<'a>(&'a Server);
        impl Drop for UpdatingGuard<'_> {
            fn drop(&mut self) {
                self.0.inner.write().updating = false;
            }
        }
        let _guard = UpdatingGuard(self);

        let mut first_err: Option<String> = None;
        if !tts_ids.is_empty() {
            if let Some(ref tts) = self.tts {
                if let Err(e) = tts.apply_updates(&tts_ids, None).await {
                    first_err = Some(e);
                } else if let Err(e) = tts.sync_blends(&self.all_custom_blends()) {
                    if first_err.is_none() {
                        first_err = Some(e);
                    }
                }
                self.refresh_backend_models(MODEL_KIND_TTS, tts.inspect_models());
            }
        }
        if !stt_ids.is_empty() {
            if let Some(ref stt) = self.stt {
                if let Err(e) = stt.apply_updates(&stt_ids, None).await {
                    if first_err.is_none() {
                        first_err = Some(e);
                    }
                }
                self.refresh_backend_models(MODEL_KIND_STT, stt.inspect_models());
            }
        }
        if !tr_ids.is_empty() {
            if let Some(ref tr) = self.translate {
                if let Err(e) = tr.apply_updates(&tr_ids, None).await {
                    if first_err.is_none() {
                        first_err = Some(e);
                    }
                }
                self.refresh_backend_models(MODEL_KIND_TRANSLATE, tr.inspect_models());
            }
        }

        match first_err {
            Some(e) => Err(RemoteError::Other(e)),
            None => Ok(()),
        }
    }

    fn mark_updating_locked(st: &mut ServerState, kind: &str, id: &str) {
        let key = model_key(kind, id);
        let entry = st.models.entry(key).or_default();
        entry.kind = kind.to_string();
        entry.id = id.to_string();
        entry.status = MODEL_STATUS_UPDATING.to_string();
        entry.progress_pct = 0;
    }

    fn refresh_backend_models(&self, kind: &str, items: Vec<ModelState>) {
        let (_, allowed_set) = self.effective_allowed_tts_models();
        let mut st = self.inner.write();
        for m in items {
            if let Some(filtered) =
                self.filter_model_for_server_with_tts_allowed(kind, m, allowed_set.as_ref())
            {
                st.models.insert(model_key(kind, &filtered.id), filtered);
            }
        }
    }

    fn load_persisted_requested_models(&self) {
        let Some(ref path) = self.requested_models_path else {
            return;
        };
        let Ok(data) = std::fs::read(path) else {
            return;
        };
        let Ok(persisted) = serde_json::from_slice::<PersistedRequests>(&data) else {
            return;
        };
        let now = self.now();
        let entries = normalize_blend_entries(&persisted.ensure.custom_blends);
        let mut loaded: Vec<TrackedBlend> = entries
            .into_iter()
            .map(|entry| {
                let last_ref = persisted
                    .blend_last_referenced
                    .get(&entry.id)
                    .copied()
                    .filter(|&ns| ns > 0)
                    .map(DateTime::<Utc>::from_timestamp_nanos)
                    .unwrap_or(now);
                TrackedBlend {
                    blend: entry,
                    last_referenced_at: last_ref,
                }
            })
            .collect();

        if loaded.len() > self.max_custom_blends {
            loaded.sort_by(|a, b| {
                b.last_referenced_at
                    .cmp(&a.last_referenced_at)
                    .then_with(|| a.blend.id.cmp(&b.blend.id))
            });
            loaded.truncate(self.max_custom_blends);
        }

        let (_, allowed_set) = self.effective_allowed_tts_models();
        let blends_to_sync: Vec<CustomVoiceBlend> = {
            let mut st = self.inner.write();
            st.requested = persisted.ensure;
            if let Some(ref set) = allowed_set {
                if !set.is_empty() {
                    st.requested.tts_models.retain(|fam| {
                        let norm = normalize_allowed_tts_family(fam);
                        !norm.is_empty() && set.contains(&norm)
                    });
                }
            }
            if !st.requested.stt_models.is_empty() {
                st.requested.ensure_stt = true;
                st.requested.stt_models.clear();
            }
            if !st.requested.translate_models.is_empty() {
                st.requested.ensure_translate = true;
                st.requested.translate_models.clear();
            }
            for tb in loaded {
                st.blends_by_id.insert(tb.blend.id.clone(), tb);
            }
            Self::rebuild_requested_blends_locked(&mut st);
            st.blends_by_id
                .values()
                .map(|tb| tb.blend.clone())
                .collect()
        };

        if let Some(ref tts) = self.tts {
            if !blends_to_sync.is_empty() {
                let _ = tts.sync_blends(&blends_to_sync);
            }
        }
    }

    /// Returns a snapshot of the persisted/requested models (useful for testing).
    pub fn persisted_requested_models(&self) -> EnsureModelsRequest {
        self.inner.read().requested.clone()
    }

    #[cfg(test)]
    pub(crate) fn remove_model_for_test(&self, kind: &str, id: &str) {
        self.inner.write().models.remove(&model_key(kind, id));
    }
}

fn json_error(status: StatusCode, msg: impl Into<String>) -> Response {
    (status, Json(serde_json::json!({ "error": msg.into() }))).into_response()
}

fn info_response_with_status(info: InfoResponse) -> Response {
    if info.state != STATE_READY {
        (
            StatusCode::SERVICE_UNAVAILABLE,
            [(header::RETRY_AFTER, HeaderValue::from_static("2"))],
            Json(info),
        )
            .into_response()
    } else {
        (StatusCode::OK, Json(info)).into_response()
    }
}

fn service_unavailable_info(info: InfoResponse) -> Response {
    (
        StatusCode::SERVICE_UNAVAILABLE,
        [(header::RETRY_AFTER, HeaderValue::from_static("2"))],
        Json(info),
    )
        .into_response()
}

async fn handle_health(State(s): State<Arc<Server>>, headers: HeaderMap) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    let cid = Server::client_id_from_headers(&headers);
    if !cid.is_empty() {
        s.touch_client(&cid);
    }
    info_response_with_status(s.info())
}

async fn handle_heartbeat(State(s): State<Arc<Server>>, headers: HeaderMap) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    let cid = Server::client_id_from_headers(&headers);
    s.touch_client(&cid);
    info_response_with_status(s.info())
}

async fn handle_disconnect(State(s): State<Arc<Server>>, headers: HeaderMap) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    let cid = Server::client_id_from_headers(&headers);
    s.remove_client(&cid);
    StatusCode::NO_CONTENT.into_response()
}

async fn handle_ensure_models(
    State(s): State<Arc<Server>>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    let cid = Server::client_id_from_headers(&headers);
    s.touch_client(&cid);

    let req: EnsureModelsRequest = match serde_json::from_slice(&body) {
        Ok(r) => r,
        Err(_) => return json_error(StatusCode::BAD_REQUEST, "invalid request json"),
    };

    let blends_changed = match s.sync_client_blends(&cid, &req.custom_blends) {
        Ok(c) => c,
        Err(e) => return json_error(StatusCode::BAD_REQUEST, e.to_string()),
    };
    if blends_changed {
        if let Some(ref tts) = s.tts {
            let _ = tts.sync_blends(&s.all_custom_blends());
        }
    }

    s.enqueue_ensure_models(&req);
    (StatusCode::OK, Json(s.info())).into_response()
}

async fn handle_check_updates(State(s): State<Arc<Server>>, headers: HeaderMap) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    s.touch_client(&Server::client_id_from_headers(&headers));
    if let Err(e) = s.check_updates_now().await {
        return json_error(StatusCode::INTERNAL_SERVER_ERROR, e.to_string());
    }
    (StatusCode::OK, Json(s.info())).into_response()
}

async fn handle_apply_updates(State(s): State<Arc<Server>>, headers: HeaderMap) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    s.touch_client(&Server::client_id_from_headers(&headers));
    if let Err(e) = s.apply_updates_now().await {
        let msg = e.to_string();
        if msg.contains("already in progress") {
            return json_error(StatusCode::CONFLICT, msg);
        }
        return json_error(StatusCode::INTERNAL_SERVER_ERROR, msg);
    }
    (StatusCode::OK, Json(s.info())).into_response()
}

async fn handle_synthesize(
    State(s): State<Arc<Server>>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    s.touch_client(&Server::client_id_from_headers(&headers));

    let Some(ref tts) = s.tts else {
        return json_error(
            StatusCode::NOT_IMPLEMENTED,
            "TTS subsystem not enabled on this worker",
        );
    };

    let mut req: SynthesizeRequest = match serde_json::from_slice(&body) {
        Ok(r) => r,
        Err(_) => return json_error(StatusCode::BAD_REQUEST, "invalid request json"),
    };
    if req.text.trim().is_empty() {
        return json_error(StatusCode::BAD_REQUEST, "text is required");
    }
    if req.speed <= 0.0 {
        req.speed = 1.0;
    }

    let mut voice_id = req.voice_id.trim().to_string();
    if let Some(blend) = req.blend.take() {
        let norm_blends = normalize_custom_voice_blends(&[blend]);
        let Some(first) = norm_blends.into_iter().next() else {
            return json_error(StatusCode::BAD_REQUEST, "invalid custom voice blend");
        };
        let fam_blend = {
            let f = normalize_allowed_tts_family(&first.family);
            if f.is_empty() {
                "kokoro".to_string()
            } else {
                f
            }
        };
        if !s.is_tts_model_allowed(&fam_blend) {
            return json_error(
                StatusCode::BAD_REQUEST,
                format!("TTS model family {fam_blend:?} is not enabled on this worker"),
            );
        }
        let (cid, blends_changed) = match s.register_inline_blend(first) {
            Ok(v) => v,
            Err(e) => return json_error(StatusCode::BAD_REQUEST, e.to_string()),
        };
        voice_id = cid;
        if blends_changed {
            let _ = tts.sync_blends(&s.all_custom_blends());
        }
        if s.auto_install_missing {
            s.enqueue_model(MODEL_KIND_TTS, &fam_blend);
        }
    } else {
        s.touch_blend_reference(&voice_id);
    }

    let fam = infer_tts_family_from_voice(&voice_id);
    if !fam.is_empty() && !s.is_tts_model_allowed(&fam) {
        return json_error(
            StatusCode::BAD_REQUEST,
            format!("TTS model family {fam:?} is not enabled on this worker"),
        );
    }
    if !fam.is_empty() && !s.is_model_ready(MODEL_KIND_TTS, &fam) {
        if s.auto_install_missing {
            s.enqueue_model(MODEL_KIND_TTS, &fam);
        }
        return service_unavailable_info(s.info());
    }

    let release_high = s.gate.acquire_high();
    let tts_clone = Arc::clone(tts);
    let text = req.text;
    let speed = req.speed;

    if req.stream {
        let (tx, rx) = mpsc::channel::<Result<Bytes, std::io::Error>>(16);
        tokio::task::spawn_blocking(move || {
            let _permit = release_high;
            let _ = tts_clone.synthesize_stream(&text, &voice_id, speed, &mut |samples, sr| {
                if samples.is_empty() {
                    return true;
                }
                let Ok(frame) = encode_pcm_frame(sr, samples) else {
                    return false;
                };
                tx.blocking_send(Ok(Bytes::from(frame))).is_ok()
            });
        });
        let body_stream = stream::unfold(rx, |mut rx| async move {
            rx.recv().await.map(|item| (item, rx))
        });
        return (
            StatusCode::OK,
            [
                (
                    header::CONTENT_TYPE,
                    HeaderValue::from_static("application/octet-stream"),
                ),
                (
                    header::X_CONTENT_TYPE_OPTIONS,
                    HeaderValue::from_static("nosniff"),
                ),
            ],
            Body::from_stream(body_stream),
        )
            .into_response();
    }

    let res = tokio::task::spawn_blocking(move || {
        let _permit = release_high;
        tts_clone.synthesize(&text, &voice_id, speed)
    })
    .await;

    match res {
        Ok(Ok((samples, sr))) => match encode_pcm_frame(sr, &samples) {
            Ok(frame) => (
                StatusCode::OK,
                [(
                    header::CONTENT_TYPE,
                    HeaderValue::from_static("application/octet-stream"),
                )],
                frame,
            )
                .into_response(),
            Err(e) => json_error(StatusCode::INTERNAL_SERVER_ERROR, e.to_string()),
        },
        Ok(Err(e)) => json_error(StatusCode::INTERNAL_SERVER_ERROR, e),
        Err(e) => json_error(StatusCode::INTERNAL_SERVER_ERROR, e.to_string()),
    }
}

async fn handle_stt_transcribe(
    State(s): State<Arc<Server>>,
    headers: HeaderMap,
    raw_audio: Bytes,
) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    s.touch_client(&Server::client_id_from_headers(&headers));

    let Some(ref stt) = s.stt else {
        return json_error(
            StatusCode::NOT_IMPLEMENTED,
            "STT subsystem not enabled on this worker",
        );
    };

    let family = s.effective_stt_model();
    if !s.is_model_ready(MODEL_KIND_STT, &family) {
        if s.auto_install_missing {
            s.enqueue_model(MODEL_KIND_STT, &family);
        }
        return service_unavailable_info(s.info());
    }

    let sample_rate: u32 = headers
        .get("x-towncrier-sample-rate")
        .and_then(|v| v.to_str().ok())
        .and_then(|s| s.trim().parse::<u32>().ok())
        .filter(|&sr| sr > 0)
        .unwrap_or(16000);

    let spoken_langs: Vec<String> = headers
        .get("x-towncrier-spoken-langs")
        .and_then(|v| v.to_str().ok())
        .map(|raw| {
            raw.split(',')
                .map(str::trim)
                .filter(|p| !p.is_empty())
                .map(ToOwned::to_owned)
                .collect()
        })
        .unwrap_or_default();

    if raw_audio.is_empty() {
        return json_error(StatusCode::BAD_REQUEST, "empty audio payload");
    }

    let format = headers
        .get("x-towncrier-audio-format")
        .and_then(|v| v.to_str().ok())
        .map(|s| s.trim().to_ascii_lowercase())
        .unwrap_or_default();

    let samples: Vec<f32> = match format.as_str() {
        "" | "pcm16le" | "pcm16" => match decode_pcm16le(&raw_audio) {
            Ok(s) => s,
            Err(e) => return json_error(StatusCode::BAD_REQUEST, e.to_string()),
        },
        "pcm32f" | "f32le" => {
            if !raw_audio.len().is_multiple_of(4) {
                return json_error(StatusCode::BAD_REQUEST, "invalid f32le audio length");
            }
            raw_audio
                .as_chunks::<4>()
                .0
                .iter()
                .map(|c| f32::from_bits(u32::from_le_bytes(*c)))
                .collect()
        }
        other => {
            return json_error(
                StatusCode::BAD_REQUEST,
                format!("unsupported audio format: {other}"),
            );
        }
    };

    let prompt = decode_and_sanitize_stt_prompt(&headers);
    let _permit = s.gate.acquire_high();

    let res = if !prompt.is_empty() {
        stt.transcribe_with_prompt(&family, &samples, sample_rate, &spoken_langs, &prompt)
            .await
    } else {
        stt.transcribe(&family, &samples, sample_rate, &spoken_langs)
            .await
    };

    match res {
        Ok(r) => (StatusCode::OK, Json(r)).into_response(),
        Err(e) => json_error(StatusCode::INTERNAL_SERVER_ERROR, e),
    }
}

async fn handle_translate(
    State(s): State<Arc<Server>>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    s.touch_client(&Server::client_id_from_headers(&headers));

    let Some(ref tr) = s.translate else {
        return json_error(
            StatusCode::NOT_IMPLEMENTED,
            "Translation subsystem not enabled on this worker",
        );
    };

    let mut req: TranslateRequest = match serde_json::from_slice(&body) {
        Ok(r) => r,
        Err(_) => return json_error(StatusCode::BAD_REQUEST, "invalid request json"),
    };
    if req.text.trim().is_empty() {
        return json_error(StatusCode::BAD_REQUEST, "text is required");
    }

    let model = s.effective_translate_model();
    req.model = model.clone();

    if !s.is_model_ready(MODEL_KIND_TRANSLATE, &model) {
        if s.auto_install_missing {
            s.enqueue_model(MODEL_KIND_TRANSLATE, &model);
        }
        return service_unavailable_info(s.info());
    }

    let _permit = s.gate.acquire_high();
    match tr.translate(req).await {
        Ok(r) => (StatusCode::OK, Json(r)).into_response(),
        Err(e) => json_error(StatusCode::INTERNAL_SERVER_ERROR, e),
    }
}

async fn handle_llm_chat(
    State(s): State<Arc<Server>>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    if !s.check_auth(&headers) {
        return json_error(StatusCode::UNAUTHORIZED, "unauthorized");
    }
    s.touch_client(&Server::client_id_from_headers(&headers));

    let Some(ref llm) = s.llm else {
        return json_error(
            StatusCode::NOT_IMPLEMENTED,
            "LLM chat subsystem not enabled on this worker",
        );
    };

    let mut req: LlmChatRequest = match serde_json::from_slice(&body) {
        Ok(r) => r,
        Err(_) => return json_error(StatusCode::BAD_REQUEST, "invalid request json"),
    };
    if req.messages.is_empty() {
        return json_error(StatusCode::BAD_REQUEST, "messages are required");
    }
    req.num_ctx = 0;

    let model = s.effective_translate_model();
    if s.llm_owned_by_translate && !s.is_model_ready(MODEL_KIND_TRANSLATE, &model) {
        if s.auto_install_missing {
            s.enqueue_model(MODEL_KIND_TRANSLATE, &model);
        }
        return service_unavailable_info(s.info());
    }

    let _low_permit = if !s.dedicated_llm {
        Some(s.gate.acquire_low_unbounded().await)
    } else {
        None
    };

    match llm.chat(req).await {
        Ok(r) => (StatusCode::OK, Json(r)).into_response(),
        Err(e) => json_error(StatusCode::INTERNAL_SERVER_ERROR, e),
    }
}

pub(crate) fn decode_and_sanitize_stt_prompt(headers: &HeaderMap) -> String {
    let mut raw = String::new();
    if let Some(b64) = headers
        .get("x-towncrier-stt-prompt-b64")
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        if let Some(decoded) = base64_decode_std(b64) {
            if let Ok(text) = String::from_utf8(decoded) {
                raw = text;
            }
        }
    }
    if raw.is_empty() {
        if let Some(plain) = headers
            .get("x-towncrier-stt-prompt")
            .and_then(|v| v.to_str().ok())
        {
            raw = plain.to_string();
        }
    }
    if raw.is_empty() {
        return String::new();
    }
    let mut cleaned = String::with_capacity(raw.len());
    for ch in raw.chars() {
        if ch == char::REPLACEMENT_CHARACTER {
            continue;
        }
        if ch.is_control() {
            if matches!(ch, '\n' | '\r' | '\t') {
                cleaned.push(' ');
            }
            continue;
        }
        cleaned.push(ch);
    }
    let collapsed = cleaned.split_whitespace().collect::<Vec<_>>().join(" ");
    if collapsed.len() <= MAX_REMOTE_STT_PROMPT_BYTES {
        return collapsed;
    }
    let mut cut = 0usize;
    let mut last_space: Option<usize> = None;
    for (i, ch) in collapsed.char_indices() {
        let end = i + ch.len_utf8();
        if end > MAX_REMOTE_STT_PROMPT_BYTES {
            break;
        }
        cut = end;
        if ch.is_whitespace() {
            last_space = Some(i);
        }
    }
    if let Some(sp) = last_space {
        if sp > 0 && sp >= cut / 2 {
            return collapsed[..sp].trim().to_string();
        }
    }
    collapsed[..cut].trim().to_string()
}

fn normalize_remote_stt_model(raw: &str) -> String {
    match raw.trim().to_ascii_lowercase().as_str() {
        "" | "turbo" | "large-v3-turbo" | "whisper_turbo" => DEFAULT_STT_MODEL.to_string(),
        "tiny" | "whisper_tiny" => "whisper_tiny".to_string(),
        "base" | "whisper_base" => "whisper_base".to_string(),
        "small" | "whisper_small" => "whisper_small".to_string(),
        other => other.to_string(),
    }
}

fn normalize_allowed_tts_family(fam: &str) -> String {
    let norm = fam.trim().to_ascii_lowercase();
    if norm == "kokoro_intl" {
        "kokoro".to_string()
    } else {
        norm
    }
}

fn normalize_allowed_tts_models(raw: &[String]) -> (Vec<String>, Option<BTreeSet<String>>) {
    if raw.is_empty() {
        return (Vec::new(), None);
    }
    let mut out = Vec::new();
    let mut set = BTreeSet::new();
    for entry in raw {
        let norm = normalize_allowed_tts_family(entry);
        if norm.is_empty() || !set.insert(norm.clone()) {
            continue;
        }
        out.push(norm);
    }
    if out.is_empty() {
        (Vec::new(), None)
    } else {
        (out, Some(set))
    }
}

fn translate_model_matches(candidate: &str, configured: &str) -> bool {
    let cand = candidate.trim().to_ascii_lowercase();
    let target = configured.trim().to_ascii_lowercase();
    if cand.is_empty() || target.is_empty() {
        return false;
    }
    if cand == target {
        return true;
    }
    !target.contains(':') && cand == format!("{target}:latest")
}

fn normalize_blend_entries(raw_blends: &[CustomVoiceBlend]) -> Vec<CustomVoiceBlend> {
    let mut out = Vec::with_capacity(raw_blends.len());
    let mut seen = BTreeSet::new();
    for raw in raw_blends {
        let norm = normalize_custom_voice_blends(std::slice::from_ref(raw));
        let Some(mut entry) = norm.into_iter().next() else {
            continue;
        };
        let cid = blend_content_id(&entry);
        entry.id = cid.clone();
        if seen.insert(cid) {
            out.push(entry);
        }
    }
    out
}

fn save_requested_models_file(path: &Path, req: &PersistedRequests) -> std::io::Result<()> {
    if let Some(dir) = path.parent() {
        std::fs::create_dir_all(dir)?;
    }
    let data = serde_json::to_vec_pretty(req)?;
    let mut tmp = path.as_os_str().to_os_string();
    tmp.push(".tmp");
    let tmp = PathBuf::from(tmp);
    std::fs::write(&tmp, data)?;
    std::fs::rename(tmp, path)
}
