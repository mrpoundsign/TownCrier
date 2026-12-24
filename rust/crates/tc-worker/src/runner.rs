//! Full lifecycle runner for the TownCrier remote processing HTTP + UDP server.
//!
//! Ported from Go `internal/worker/runner.go`.

use std::path::PathBuf;
use std::sync::Arc;
use std::time::Duration;

use parking_lot::RwLock;
use serde::{Deserialize, Serialize};
use tc_config::DEFAULT_OLLAMA_MODEL;
use tc_remote::{
    start_discovery_responder, start_peer_discovery_responder, GpuProbe, InfoResponse, LlmBackend,
    Server, ServerConfig, SttBackend, TranslateBackend, TtsBackend, DEFAULT_BLEND_IDLE_DURATION,
    DEFAULT_MAX_CUSTOM_BLENDS, DEFAULT_UPDATE_IDLE_DURATION, STATE_OFFLINE,
};
use tc_stt::normalize_model_family;
use tc_translate::load_ollama_prompt_config;
use tokio::sync::{watch, Mutex as AsyncMutex};
use tokio::task::JoinHandle;

use crate::backends::{
    check_ollama_pool, default_logf, is_loopback_url, new_nvidia_smi_probe, LogFunc, OllamaManager,
    OllamaStatus, WorkerSttBackend, WorkerTranslateBackend, WorkerTtsBackend,
};
use crate::config::{
    local_bound_addresses, normalize_bind_addr, parse_go_duration, parse_ollama_url_list,
    parse_port, primary_lan_url, BoundAddress, Config,
};
use crate::tts_peer::CompositeTtsBackend;

/// Point-in-time summary of the running worker, remote server state, and Ollama status.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct StatusSnapshot {
    pub running: bool,
    pub listen_addr: String,
    pub lan_url: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub bound_addresses: Vec<BoundAddress>,
    pub discovery_active: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub last_error: String,
    pub info: InfoResponse,
    pub ollama: OllamaStatus,
}

struct ActiveState {
    running: bool,
    listen_addr: String,
    discovery_active: bool,
    last_error: String,
    srv: Option<Arc<Server>>,
    cancel_tx: Option<watch::Sender<bool>>,
    serve_handle: Option<JoinHandle<()>>,
    tts_back: Option<Arc<dyn TtsBackend>>,
    comp_tts: Option<Arc<CompositeTtsBackend>>,
    stt_back: Option<Arc<dyn SttBackend>>,
    tr_back: Option<Arc<dyn TranslateBackend>>,
    tr_pool: Option<Arc<WorkerTranslateBackend>>,
    llm_back: Option<Arc<WorkerTranslateBackend>>,
    owns_backends: bool,
}

/// Manages the full lifecycle of the TownCrier remote processing HTTP + UDP server.
pub struct Runner {
    lifecycle: AsyncMutex<()>,
    cfg: RwLock<Config>,
    version: String,
    logf: LogFunc,

    injected_tts: Option<Arc<dyn TtsBackend>>,
    injected_stt: Option<Arc<dyn SttBackend>>,
    injected_tr: Option<Arc<dyn TranslateBackend>>,
    has_injected_backends: bool,
    gpu_probe: Option<GpuProbe>,
    has_injected_gpu_probe: bool,

    ollama_mgr: Arc<OllamaManager>,
    active: Arc<RwLock<ActiveState>>,
}

impl Runner {
    /// Constructs a [`Runner`] for `cfg` and `version`.
    pub fn new(cfg: Config, version: &str) -> Self {
        let logf = default_logf();
        let ollama_mgr = Arc::new(OllamaManager::new(Some(logf.clone())));
        Self {
            lifecycle: AsyncMutex::new(()),
            cfg: RwLock::new(cfg),
            version: version.trim().to_string(),
            logf,
            injected_tts: None,
            injected_stt: None,
            injected_tr: None,
            has_injected_backends: false,
            gpu_probe: None,
            has_injected_gpu_probe: false,
            ollama_mgr,
            active: Arc::new(RwLock::new(ActiveState {
                running: false,
                listen_addr: String::new(),
                discovery_active: false,
                last_error: String::new(),
                srv: None,
                cancel_tx: None,
                serve_handle: None,
                tts_back: None,
                comp_tts: None,
                stt_back: None,
                tr_back: None,
                tr_pool: None,
                llm_back: None,
                owns_backends: false,
            })),
        }
    }

    /// Injects custom TTS, STT, and Translate backends instead of constructing local engines.
    pub fn with_backends(
        mut self,
        tts: Option<Arc<dyn TtsBackend>>,
        stt: Option<Arc<dyn SttBackend>>,
        tr: Option<Arc<dyn TranslateBackend>>,
    ) -> Self {
        self.injected_tts = tts;
        self.injected_stt = stt;
        self.injected_tr = tr;
        self.has_injected_backends = true;
        self
    }

    /// Overrides the GPU telemetry probe used by `tc_remote::Server`.
    pub fn with_gpu_probe(mut self, probe: GpuProbe) -> Self {
        self.gpu_probe = Some(probe);
        self.has_injected_gpu_probe = true;
        self
    }

    /// Sets the diagnostic log sink used by the runner and its backends.
    pub fn with_logger(mut self, logf: LogFunc) -> Self {
        self.logf = logf.clone();
        self.ollama_mgr = Arc::new(OllamaManager::new(Some(logf)));
        self
    }

    fn set_error(&self, err: Option<&str>) {
        self.active.write().last_error = err.unwrap_or_default().to_string();
    }

    /// Starts the worker HTTP server, optional UDP discovery responder, and optional Ollama daemon.
    pub async fn start(&self) -> Result<(), String> {
        let _guard = self.lifecycle.lock().await;
        self.start_locked().await
    }

    async fn start_locked(&self) -> Result<(), String> {
        if self.active.read().running {
            return Ok(());
        }
        let cfg = self.cfg.read().clone();

        if cfg.auto_start_ollama && !cfg.disable_translate {
            if let Some(loop_url) = first_loopback_ollama_url(&cfg.effective_ollama_urls()) {
                if let Err(err) = self.ollama_mgr.ensure_started(&loop_url).await {
                    (self.logf)(&format!("[Worker-Ollama] Auto-start skipped: {err}"));
                }
            }
        }

        let mut tts_back: Option<Arc<dyn TtsBackend>>;
        let mut stt_back: Option<Arc<dyn SttBackend>> = None;
        let mut tr_back: Option<Arc<dyn TranslateBackend>> = None;
        let mut tr_pool: Option<Arc<WorkerTranslateBackend>> = None;
        let mut llm_back: Option<Arc<WorkerTranslateBackend>> = None;
        let mut dedicated_llm = false;

        let owns_backends = if self.has_injected_backends {
            tts_back = self.injected_tts.clone();
            if !cfg.disable_stt {
                stt_back = self.injected_stt.clone();
            }
            if !cfg.disable_translate {
                tr_back = self.injected_tr.clone();
            }
            false
        } else {
            let mut prompt_cfg = None;
            if !cfg.disable_translate && !cfg.translate_prompt_file.trim().is_empty() {
                let p = cfg.translate_prompt_file.trim();
                match load_ollama_prompt_config(p) {
                    Ok(pc) => prompt_cfg = Some(pc),
                    Err(e) => {
                        let _ = self.ollama_mgr.stop().await;
                        let msg = format!("load translate prompt file {p}: {e}");
                        self.set_error(Some(&msg));
                        return Err(msg);
                    }
                }
            }

            let tts_models = cfg.effective_tts_models();
            tts_back = Some(Arc::new(WorkerTtsBackend::new(
                &cfg.model_dir,
                cfg.threads,
                cfg.effective_tts_use_gpu(),
                cfg.max_clause_words,
                cfg.idle_unload_minutes,
                Some(self.logf.clone()),
                &tts_models,
            )));

            if !cfg.disable_stt {
                stt_back = Some(Arc::new(WorkerSttBackend::new(
                    &cfg.stt_model_dir,
                    cfg.threads,
                    cfg.use_gpu,
                    &cfg.whisper_url,
                )));
            } else {
                (self.logf)("[Worker-STT] Disabled by configuration (--disable-stt)");
            }

            if !cfg.disable_translate {
                let ollama_urls = cfg.effective_ollama_urls();
                let tb = Arc::new(
                    WorkerTranslateBackend::new_pool(&ollama_urls, Some(self.logf.clone())).await,
                );
                tb.set_default_model(&cfg.translate_model);
                if let Some(pc) = prompt_cfg {
                    tb.set_prompt_config(Some(pc));
                    (self.logf)(&format!(
                        "[Worker-Translate] Loaded custom prompt config from {}",
                        cfg.translate_prompt_file.trim()
                    ));
                }
                tr_pool = Some(tb.clone());
                tr_back = Some(tb);

                let llm_urls = cfg.effective_llm_ollama_urls();
                if !llm_urls.is_empty() {
                    let lb = Arc::new(
                        WorkerTranslateBackend::new_pool(&llm_urls, Some(self.logf.clone())).await,
                    );
                    lb.set_default_model(&cfg.translate_model);
                    llm_back = Some(lb);
                    dedicated_llm = true;
                    (self.logf)(&format!(
                        "[Worker-LLM] Dedicated Ollama pool enabled ({} instance(s)): {}",
                        llm_urls.len(),
                        llm_urls.join(", ")
                    ));
                }
            } else {
                (self.logf)("[Worker-Translate] Disabled by configuration (--disable-translate)");
            }
            true
        };

        let probe = if self.has_injected_gpu_probe {
            self.gpu_probe.clone()
        } else {
            Some(new_nvidia_smi_probe())
        };

        let update_check_interval = parse_go_duration(&cfg.update_check_interval)
            .filter(|d| !d.is_zero())
            .unwrap_or(Duration::from_secs(30 * 60));
        let update_idle_duration = parse_go_duration(&cfg.update_idle_duration)
            .filter(|d| !d.is_zero())
            .unwrap_or(DEFAULT_UPDATE_IDLE_DURATION);
        let blend_idle_duration = parse_go_duration(&cfg.blend_idle_duration)
            .filter(|d| !d.is_zero())
            .unwrap_or(DEFAULT_BLEND_IDLE_DURATION);
        let max_custom_blends =
            if cfg.max_custom_blends == 0 || cfg.max_custom_blends > DEFAULT_MAX_CUSTOM_BLENDS {
                DEFAULT_MAX_CUSTOM_BLENDS
            } else {
                cfg.max_custom_blends
            };

        let bind_addr = normalize_bind_addr(&cfg.listen);
        let listener = match tokio::net::TcpListener::bind(&bind_addr).await {
            Ok(l) => l,
            Err(err) => {
                if owns_backends {
                    if let Some(ref b) = tts_back {
                        let _ = b.close();
                    }
                    if let Some(ref b) = stt_back {
                        let _ = b.close();
                    }
                    if let Some(ref b) = tr_back {
                        let _ = b.close();
                    }
                    if let Some(ref b) = llm_back {
                        let _ = b.close();
                    }
                }
                let _ = self.ollama_mgr.stop().await;
                let msg = format!("listen {bind_addr}: {err}");
                self.set_error(Some(&msg));
                return Err(msg);
            }
        };

        let actual_listen = listener
            .local_addr()
            .map(|a| a.to_string())
            .unwrap_or_else(|_| bind_addr.clone());
        let http_port = parse_port(&actual_listen);
        if cfg.token.trim().is_empty() && !tc_netguard::is_loopback_addr(&actual_listen) {
            (self.logf)(&format!(
                "[Worker] WARNING: listening on non-loopback address {actual_listen} without an auth token; configure a bearer token to protect LAN offload endpoints"
            ));
        }

        let mut comp_tts: Option<Arc<CompositeTtsBackend>> = None;
        let peer_urls = cfg.effective_tts_peer_urls();
        if (!peer_urls.is_empty() || cfg.discover_tts_peers) && !cfg.peer_only {
            if let Some(local_tts) = tts_back.clone() {
                let comp = CompositeTtsBackend::new_with_ownership(
                    Some(local_tts),
                    owns_backends,
                    &cfg.effective_tts_models(),
                    &peer_urls,
                    &cfg.effective_tts_peer_token(),
                    cfg.discover_tts_peers,
                    cfg.discovery_port,
                    http_port,
                    Some(self.logf.clone()),
                )
                .await;
                tts_back = Some(comp.clone());
                comp_tts = Some(comp);
            }
        }

        let req_path = (!cfg.model_dir.trim().is_empty())
            .then(|| PathBuf::from(&cfg.model_dir).join("requested_models.json"));

        let llm_iface: Option<Arc<dyn LlmBackend>> = llm_back
            .as_ref()
            .map(|b| b.clone() as Arc<dyn LlmBackend>)
            .or_else(|| tr_pool.as_ref().map(|b| b.clone() as Arc<dyn LlmBackend>));

        let llm_owned_by_translate = llm_back.is_none() && tr_pool.is_some();

        let srv = Server::new(ServerConfig {
            version: self.version.clone(),
            auth_token: cfg.token.clone(),
            requested_models_path: req_path,
            update_check_interval,
            update_idle_duration,
            max_custom_blends,
            blend_idle_duration,
            auto_install_missing: Some(true),
            now_func: None,
            stt_model: normalize_model_family(&cfg.stt_model).to_string(),
            translate_model: cfg.translate_model.clone(),
            tts_models: cfg.effective_tts_models(),
            preload_allowed_tts: !self.has_injected_backends
                && !cfg.effective_tts_models().is_empty(),
            tts: tts_back.clone(),
            stt: stt_back.clone(),
            translate: tr_back.clone(),
            llm: llm_iface,
            llm_owned_by_translate,
            dedicated_llm,
            gpu_probe: probe,
        });

        srv.start();

        let (cancel_tx, cancel_rx) = watch::channel(false);
        let mut discovery_active = false;
        if cfg.discovery_port > 0 {
            let srv_for_beacon = srv.clone();
            let name_for_beacon = cfg.name.clone();
            if cfg.peer_only {
                let res = start_peer_discovery_responder(
                    cancel_rx.clone(),
                    cfg.discovery_port,
                    Arc::new(move || {
                        let mut b = srv_for_beacon.beacon(&name_for_beacon, http_port);
                        b.role = "peer".to_string();
                        b
                    }),
                )
                .await;
                match res {
                    Ok(()) => {
                        discovery_active = true;
                        (self.logf)(&format!(
                            "[Worker] UDP peer-only discovery listening on :{} (invisible to clients; name={:?})",
                            cfg.discovery_port, cfg.name
                        ));
                    }
                    Err(e) => {
                        (self.logf)(&format!(
                            "[Worker] Warning: UDP peer discovery failed on :{}: {e}",
                            cfg.discovery_port
                        ));
                    }
                }
            } else {
                let res = start_discovery_responder(
                    cancel_rx.clone(),
                    cfg.discovery_port,
                    Arc::new(move || {
                        let mut b = srv_for_beacon.beacon(&name_for_beacon, http_port);
                        b.role = "primary".to_string();
                        b
                    }),
                )
                .await;
                match res {
                    Ok(()) => {
                        discovery_active = true;
                        (self.logf)(&format!(
                            "[Worker] UDP LAN discovery listening on :{} (name={:?})",
                            cfg.discovery_port, cfg.name
                        ));
                    }
                    Err(e) => {
                        (self.logf)(&format!(
                            "[Worker] Warning: UDP discovery failed on :{}: {e}",
                            cfg.discovery_port
                        ));
                    }
                }
            }
        }

        let router = srv.router();
        let mut shut_rx = cancel_rx;
        let logf_bg = self.logf.clone();
        let active_bg = self.active.clone();
        let serve_handle = tokio::spawn(async move {
            let res = axum::serve(listener, router)
                .with_graceful_shutdown(async move {
                    let _ = shut_rx.changed().await;
                })
                .await;
            if let Err(err) = res {
                let msg = format!("[Worker] HTTP server error: {err}");
                (logf_bg)(&msg);
                let mut st = active_bg.write();
                st.last_error = err.to_string();
                st.running = false;
            }
        });

        {
            let mut st = self.active.write();
            st.running = true;
            st.listen_addr = actual_listen.clone();
            st.discovery_active = discovery_active;
            st.last_error.clear();
            st.srv = Some(srv);
            st.cancel_tx = Some(cancel_tx);
            st.serve_handle = Some(serve_handle);
            st.tts_back = tts_back;
            st.comp_tts = comp_tts;
            st.stt_back = stt_back;
            st.tr_back = tr_back;
            st.tr_pool = tr_pool;
            st.llm_back = llm_back;
            st.owns_backends = owns_backends;
        }

        (self.logf)(&format!(
            "[Worker] Listening on {actual_listen} (LAN: {}, update-idle={update_idle_duration:?}, blend-idle={blend_idle_duration:?}, max-blends={max_custom_blends})",
            primary_lan_url(http_port)
        ));
        Ok(())
    }

    /// Idempotently shuts down the HTTP server, UDP responder, backends, and any managed Ollama daemon.
    pub async fn stop(&self) -> Result<(), String> {
        let _guard = self.lifecycle.lock().await;
        self.stop_locked().await
    }

    async fn stop_locked(&self) -> Result<(), String> {
        let (cancel_tx, serve_handle, srv, tts_back, comp_tts, stt_back, tr_back, llm_back, owns) = {
            let mut st = self.active.write();
            if !st.running && st.srv.is_none() && st.serve_handle.is_none() {
                return Ok(());
            }
            st.running = false;
            st.discovery_active = false;
            (
                st.cancel_tx.take(),
                st.serve_handle.take(),
                st.srv.take(),
                st.tts_back.take(),
                st.comp_tts.take(),
                st.stt_back.take(),
                st.tr_back.take(),
                st.llm_back.take(),
                std::mem::replace(&mut st.owns_backends, false),
            )
        };

        if let Some(tx) = cancel_tx {
            let _ = tx.send(true);
        }
        if let Some(handle) = serve_handle {
            let _ = tokio::time::timeout(Duration::from_secs(3), handle).await;
        }
        if let Some(s) = srv {
            s.stop().await;
        }
        if let Some(comp) = comp_tts {
            let _ = comp.close_async().await;
        } else if owns {
            if let Some(b) = tts_back {
                let _ = b.close();
            }
        }
        if owns {
            if let Some(b) = stt_back {
                let _ = b.close();
            }
            if let Some(b) = tr_back {
                let _ = b.close();
            }
            if let Some(b) = llm_back {
                let _ = b.close();
            }
        }
        let _ = self.ollama_mgr.stop().await;
        (self.logf)("[Worker] Stopped.");
        Ok(())
    }

    /// Stops the worker if running, updates `Config`, and starts the worker again.
    pub async fn restart(&self, new_cfg: Config) -> Result<(), String> {
        let _guard = self.lifecycle.lock().await;
        self.stop_locked().await?;
        *self.cfg.write() = new_cfg;
        self.start_locked().await
    }

    /// Updates the stored `Config` when stopped (without starting).
    pub fn set_config(&self, cfg: Config) {
        *self.cfg.write() = cfg;
    }

    /// Returns a copy of the worker `Config`.
    pub fn config(&self) -> Config {
        self.cfg.read().clone()
    }

    /// Reports whether the HTTP server is currently running.
    pub fn running(&self) -> bool {
        self.active.read().running
    }

    /// Returns the active bound TCP address (or configured address when stopped).
    pub fn listen_addr(&self) -> String {
        let st = self.active.read();
        if !st.listen_addr.is_empty() {
            st.listen_addr.clone()
        } else {
            self.cfg.read().listen.clone()
        }
    }

    /// Returns the most recent startup or runtime error message, if any.
    pub fn last_error(&self) -> String {
        self.active.read().last_error.clone()
    }

    /// Triggers an immediate upstream model update check on the active `tc_remote::Server`.
    pub async fn check_updates_now(&self) -> Result<(), String> {
        let srv = self.active.read().srv.clone();
        let Some(s) = srv else {
            return Err("worker is stopped".to_string());
        };
        s.check_updates_now().await.map_err(|e| e.to_string())
    }

    /// Triggers an immediate update installation on the active `tc_remote::Server`.
    pub async fn apply_updates_now(&self) -> Result<(), String> {
        let srv = self.active.read().srv.clone();
        let Some(s) = srv else {
            return Err("worker is stopped".to_string());
        };
        s.apply_updates_now().await.map_err(|e| e.to_string())
    }

    /// Ensures Ollama is reachable, checks whether `model` is installed, and warms it into VRAM.
    pub async fn warm_ollama(&self, model: &str) -> Result<String, String> {
        let cfg = self.cfg.read().clone();
        let tr_pool = self.active.read().tr_pool.clone();

        if cfg.auto_start_ollama {
            if let Some(loop_url) = first_loopback_ollama_url(&cfg.effective_ollama_urls()) {
                if let Err(err) = self.ollama_mgr.ensure_started(&loop_url).await {
                    (self.logf)(&format!("[Worker-Ollama] Auto-start note: {err}"));
                }
            }
        }

        let all_urls = all_configured_ollama_urls(&cfg);
        let st = check_ollama_pool(&all_urls).await;
        if !st.reachable {
            return if !st.error.is_empty() {
                Err(format!("ollama unreachable: {}", st.error))
            } else {
                Err("ollama unreachable".to_string())
            };
        }

        let target = {
            let m = model.trim();
            if !m.is_empty() {
                m.to_string()
            } else if !cfg.translate_model.trim().is_empty() {
                cfg.translate_model.trim().to_string()
            } else {
                DEFAULT_OLLAMA_MODEL.to_string()
            }
        };
        let Some(matched) = find_installed_ollama_model(&st.models, &target) else {
            return Ok(format!(
                "Connected ({} model(s)) — {target} not pulled yet (auto-pulls on client connect)",
                st.models.len()
            ));
        };

        let pool = match tr_pool {
            Some(p) => p,
            None => Arc::new(
                WorkerTranslateBackend::new_pool(
                    &cfg.effective_ollama_urls(),
                    Some(self.logf.clone()),
                )
                .await,
            ),
        };
        pool.warm_model(&matched).await?;
        Ok(format!("Connected — warmed {matched}"))
    }

    /// Collects the current worker state, remote server telemetry, and live Ollama status.
    pub async fn snapshot(&self) -> StatusSnapshot {
        let (running, listen_addr, discovery_active, last_error, srv) = {
            let st = self.active.read();
            let addr = if st.listen_addr.is_empty() {
                self.cfg.read().listen.clone()
            } else {
                st.listen_addr.clone()
            };
            (
                st.running,
                addr,
                st.discovery_active,
                st.last_error.clone(),
                st.srv.clone(),
            )
        };
        let cfg = self.cfg.read().clone();
        let port = parse_port(&listen_addr);
        let bound = local_bound_addresses(port);
        let lan_url = bound
            .first()
            .map(|b| b.url.clone())
            .unwrap_or_else(|| primary_lan_url(port));

        let info = match srv {
            Some(s) => s.info(),
            None => InfoResponse {
                state: STATE_OFFLINE.to_string(),
                message: "Stopped".to_string(),
                version: self.version.clone(),
                ..Default::default()
            },
        };

        let mut ollama = tokio::time::timeout(
            Duration::from_millis(1500),
            check_ollama_pool(&all_configured_ollama_urls(&cfg)),
        )
        .await
        .unwrap_or_else(|_| OllamaStatus {
            error: "timeout".to_string(),
            ..Default::default()
        });
        ollama.managed_running = self.ollama_mgr.running();

        StatusSnapshot {
            running,
            listen_addr,
            lan_url,
            bound_addresses: bound,
            discovery_active,
            last_error,
            info,
            ollama,
        }
    }
}

fn first_loopback_ollama_url(urls: &[String]) -> Option<String> {
    urls.iter().find(|u| is_loopback_url(u)).cloned()
}

fn all_configured_ollama_urls(cfg: &Config) -> Vec<String> {
    let mut combined = cfg.effective_ollama_urls();
    combined.extend(cfg.effective_llm_ollama_urls());
    parse_ollama_url_list(&combined)
}

fn find_installed_ollama_model(models: &[String], target: &str) -> Option<String> {
    for m in models {
        if m.eq_ignore_ascii_case(target) {
            return Some(m.clone());
        }
        if !target.contains(':') && m.eq_ignore_ascii_case(&format!("{target}:latest")) {
            return Some(m.clone());
        }
    }
    None
}
