//! Remote worker authentication token, connectivity subscription, model sync,
//! and failover propagation helpers for `Session`.
//!
//! Ported from Go `internal/app/session_remote.go`.

use std::sync::atomic::Ordering;
use std::sync::Arc;
use std::time::Duration;

use tc_config::{normalize_remote_tts_models, Config, ALL_REMOTE_TTS_MODELS};
use tc_queue::EngineHandle;
use tc_remote::{
    normalize_endpoint, Client as RemoteClient, EnsureModelsRequest, InfoResponse, MODEL_KIND_TTS,
};
use tc_tts::{
    all_model_families, canonical_blend_family, default_model_dir, effective_auto_blends,
    is_any_model_family_installed, is_model_family_installed, set_auto_voice_blends,
    set_custom_voice_blends, BlendSyncEngine, FailoverConfig, FailoverEngine, MultiEngine,
    RemoteEngine, SyncAsyncEngine, MODEL_KOKORO_INTL,
};

use crate::session::{run_sync, RemoteStatusFn, Session, REMOTE_AUTH_TOKEN_SECRET_KEY};

fn build_local_multi_engine(cfg: &Config) -> tc_tts::Result<Arc<MultiEngine>> {
    let model_dir = default_model_dir();
    let enabled = cfg.tts.effective_enabled_models();
    let threads = cfg.tts.num_threads.max(4);
    let max_clause = if cfg.tts.max_clause_words > 0 {
        cfg.tts.max_clause_words
    } else {
        tc_tts::DEFAULT_MAX_CLAUSE_WORDS
    };
    set_custom_voice_blends(&cfg.tts.custom_blends);
    set_auto_voice_blends(&effective_auto_blends(
        &enabled,
        &cfg.global_chat_rules.disabled_chatter_voices,
        cfg.global_chat_rules.hash_chatter_voices,
        cfg.global_chat_rules.auto_blend_count,
    ));
    let compute_mode = cfg.tts.effective_kokoro_compute_mode();
    let eng = MultiEngine::new_with_compute_mode(
        &model_dir,
        &enabled,
        threads,
        compute_mode,
        max_clause,
        cfg.tts.idle_unload_minutes,
    )?;
    Ok(Arc::new(eng))
}

/// Returns the canonical TTS model families served by `cli`
/// (or all known families while connecting so custom blends and voice choices sync cleanly).
pub fn resolve_remote_tts_models_for_client(
    cfg: Option<&Config>,
    cli: Option<&RemoteClient>,
) -> Vec<String> {
    let Some(c) = cfg else {
        return Vec::new();
    };
    if !c.effective_remote_tts_enabled() {
        return Vec::new();
    }
    if let Some(client) = cli {
        let (conn, info, _) = client.status();
        if conn {
            if !info.capabilities.tts {
                return Vec::new();
            }
            if !info.allowed_tts_models.is_empty() {
                let refs: Vec<&str> = info.allowed_tts_models.iter().map(String::as_str).collect();
                return normalize_remote_tts_models(&refs);
            }
            let mut raw = Vec::new();
            for m in info.models.values() {
                if m.kind == MODEL_KIND_TTS && !m.id.trim().is_empty() {
                    raw.push(m.id.clone());
                }
            }
            raw.extend(info.loaded_families.clone());
            let refs: Vec<&str> = raw.iter().map(String::as_str).collect();
            let norm = normalize_remote_tts_models(&refs);
            if !norm.is_empty() {
                return norm;
            }
        }
    }
    ALL_REMOTE_TTS_MODELS
        .iter()
        .map(|s| (*s).to_string())
        .collect()
}

impl Session {
    pub fn remote_auth_token(&self) -> String {
        if let Ok(val) = self.inner.secrets.get(REMOTE_AUTH_TOKEN_SECRET_KEY) {
            if !val.trim().is_empty() {
                return val.trim().to_string();
            }
        }
        self.config_snapshot().remote.auth_token.trim().to_string()
    }

    pub fn set_remote_auth_token(&self, token: &str) -> Result<(), String> {
        let trimmed = token.trim();
        if trimmed.is_empty() {
            let _ = self.inner.secrets.delete(REMOTE_AUTH_TOKEN_SECRET_KEY);
            return Ok(());
        }
        self.inner
            .secrets
            .set(REMOTE_AUTH_TOKEN_SECRET_KEY, trimmed)
            .map_err(|e| e.to_string())
    }

    /// Attaches (or replaces/clears) the active `RemoteClient` for this session,
    /// closing the previous client if replaced.
    pub fn set_remote_client(&self, cli: Option<Arc<RemoteClient>>) {
        let (prev_cli, prev_sub) = {
            let mut rm = self.inner.remote_mu.write();
            let prev_cli = rm.client.take();
            let prev_sub = rm.sub_id.take();
            if let Some(ref c) = cli {
                let weak = self.downgrade();
                let c_weak = Arc::downgrade(c);
                let sub_id = c.subscribe_status(Arc::new(move |connected, info, last_err| {
                    let Some(s) = Session::from_weak(&weak) else {
                        return;
                    };
                    if connected {
                        s.translator()
                            .reset_provider_backoff(tc_translate::PROVIDER_REMOTE);
                        if let Some(client) = c_weak.upgrade() {
                            s.sync_remote_tts_desired_models(&client);
                        }
                    }
                    s.notify_remote_status(connected, info.clone(), last_err.to_string());
                }));
                rm.client = Some(Arc::clone(c));
                rm.sub_id = Some(sub_id);
            }
            (prev_cli, prev_sub)
        };

        if let (Some(prev), Some(sub_id)) = (&prev_cli, prev_sub) {
            prev.unsubscribe_status(sub_id);
        }
        if let Some(prev) = prev_cli {
            let same = cli.as_ref().is_some_and(|c| Arc::ptr_eq(&prev, c));
            if !same {
                run_sync(self.inner.rt_handle.as_ref(), async move {
                    let _ =
                        tokio::time::timeout(std::time::Duration::from_secs(2), prev.close()).await;
                });
            }
        }
        if let Some(c) = cli {
            let (conn, info, last_err) = c.status();
            if conn {
                self.sync_remote_tts_desired_models(&c);
            }
            self.notify_remote_status(conn, info, last_err);
        } else {
            self.notify_remote_status(false, InfoResponse::default(), String::new());
        }
    }

    /// Attempts to initialize the local neural TTS engine (`MultiEngine`) and attach it
    /// to this session when TTS is enabled and remote TTS offload is not active.
    pub fn initialize_local_tts_engine(&self) -> Result<(), String> {
        let cfg = self.config();
        if !cfg.tts.enabled {
            return Ok(());
        }
        let eng = build_local_multi_engine(&cfg).map_err(|e| e.to_string())?;
        self.set_engine(Some(EngineHandle::from_streaming(eng)));
        Ok(())
    }

    /// Reconciles the session's active `RemoteClient`, `RemoteEngine` / `FailoverEngine`,
    /// synchronous `EngineHandle` bridge, and subsystem routing (`reload_config`) against
    /// the current session configuration and auth token.
    ///
    /// Returns `Ok(true)` if remote processing is enabled and connected, or `Ok(false)` if
    /// disabled or currently offline/connecting.
    pub async fn reconcile_remote_connection(&self) -> Result<bool, String> {
        let cfg = self.config();
        let token = self.remote_auth_token();

        let want_endpoint = if cfg.effective_remote_enabled() {
            normalize_endpoint(&cfg.remote.endpoint_url).map_err(|e| e.to_string())?
        } else {
            String::new()
        };

        if want_endpoint.is_empty() {
            self.inner.remote_mu.write().last_token.clear();
            if self.remote_client().is_some() {
                self.set_remote_client(None);
            }
            if self.failover_tts_engine().is_some() {
                self.set_failover_tts_engine(None);
                self.set_engine(None);
                if cfg.tts.enabled {
                    let _ = self.initialize_local_tts_engine();
                }
            }
            let _ = self.reload_config(&cfg);
            return Ok(false);
        }

        let reuse = {
            let rm = self.inner.remote_mu.read();
            rm.client
                .as_ref()
                .filter(|c| c.endpoint() == want_endpoint && rm.last_token == token)
                .cloned()
        };

        let active_cli = match reuse {
            Some(cli) => cli,
            None => {
                let new_cli = Arc::new(
                    RemoteClient::new(&want_endpoint, &token)
                        .await
                        .map_err(|e| e.to_string())?,
                );
                self.inner.remote_mu.write().last_token = token.clone();
                self.set_remote_client(Some(Arc::clone(&new_cli)));
                new_cli
            }
        };

        set_custom_voice_blends(&cfg.tts.custom_blends);

        if cfg.tts.enabled && cfg.effective_remote_tts_enabled() {
            let models =
                resolve_remote_tts_models_for_client(Some(&cfg), Some(active_cli.as_ref()));
            let rem_tts = Arc::new(
                RemoteEngine::new((*active_cli).clone(), &models).map_err(|e| e.to_string())?,
            );

            let model_dir = default_model_dir();
            let model_dir_check = model_dir.clone();
            let models_for_local = models.clone();
            let needs_fp32 = cfg.tts.needs_kokoro_fp32();
            let threads = cfg.tts.num_threads.max(4);
            let compute_mode = cfg.tts.effective_kokoro_compute_mode().to_string();
            let max_clause = if cfg.tts.max_clause_words > 0 {
                cfg.tts.max_clause_words
            } else {
                tc_tts::DEFAULT_MAX_CLAUSE_WORDS
            };
            let idle_min = cfg.tts.idle_unload_minutes;

            let failover = FailoverEngine::new(FailoverConfig {
                remote: rem_tts,
                remote_families: models,
                primary_local: None,
                fallback_to_local: cfg.remote.fallback_to_local,
                local_ready_check: Some(Arc::new(move || {
                    is_any_model_family_installed(&model_dir_check)
                })),
                local_factory: Some(Arc::new(move || {
                    let mut installed = Vec::new();
                    for fam in &models_for_local {
                        if is_model_family_installed(&model_dir, fam, needs_fp32) {
                            installed.push(fam.clone());
                        }
                    }
                    if installed.is_empty() {
                        for spec in all_model_families() {
                            if spec.id == MODEL_KOKORO_INTL {
                                continue;
                            }
                            if is_model_family_installed(&model_dir, spec.id, needs_fp32) {
                                installed.push(spec.id.to_string());
                                break;
                            }
                        }
                    }
                    let multi = MultiEngine::new_with_compute_mode(
                        &model_dir,
                        &installed,
                        threads,
                        &compute_mode,
                        max_clause,
                        idle_min,
                    )?;
                    let eng: Arc<dyn BlendSyncEngine> = Arc::new(multi);
                    Ok(eng)
                })),
                fallback_unload_grace: Duration::from_secs(60),
                on_mode_change: None,
            })
            .map_err(|e| e.to_string())?;

            self.set_failover_tts_engine(Some(Arc::clone(&failover)));
            let rt_handle = self
                .inner
                .rt_handle
                .clone()
                .unwrap_or_else(tokio::runtime::Handle::current);
            let adapter = Arc::new(SyncAsyncEngine::new(failover, rt_handle));
            self.set_engine(Some(EngineHandle::from_streaming(adapter)));
        } else if self.failover_tts_engine().is_some() {
            self.set_failover_tts_engine(None);
            self.set_engine(None);
        }

        let _ = self.reload_config(&cfg);

        if cfg.effective_remote_enabled() && !Self::is_test_build() {
            let cli_bg = Arc::clone(&active_cli);
            let req = self.build_ensure_remote_models_request(&cfg);
            let spawn_handle = self
                .inner
                .rt_handle
                .clone()
                .unwrap_or_else(tokio::runtime::Handle::current);
            spawn_handle.spawn(async move {
                let _ =
                    tokio::time::timeout(Duration::from_secs(15), cli_bg.ensure_models(req)).await;
            });
        }

        Ok(active_cli.connected())
    }

    pub(crate) fn sync_remote_tts_desired_models(&self, cli: &RemoteClient) {
        let models = resolve_remote_tts_models_for_client(Some(&self.config_snapshot()), Some(cli));
        if let Some(fe) = self.failover_tts_engine() {
            fe.set_remote_families(&models);
            fe.remote_engine().set_desired_models(&models);
        }
    }

    pub fn remote_client(&self) -> Option<Arc<RemoteClient>> {
        self.inner.remote_mu.read().client.clone()
    }

    pub fn add_on_remote_status(&self, f: RemoteStatusFn) -> u64 {
        let id = self.inner.remote_sub_seq.fetch_add(1, Ordering::Relaxed) + 1;
        self.inner.remote_mu.write().on_status.insert(id, f);
        id
    }

    pub fn remove_on_remote_status(&self, id: u64) {
        self.inner.remote_mu.write().on_status.remove(&id);
    }

    fn notify_remote_status(&self, connected: bool, info: InfoResponse, last_err: String) {
        let subs: Vec<RemoteStatusFn> = self
            .inner
            .remote_mu
            .read()
            .on_status
            .values()
            .cloned()
            .collect();
        for f in subs {
            f(connected, info.clone(), last_err.clone());
        }
    }

    pub fn resolve_remote_tts_models(&self, cfg: &Config) -> Vec<String> {
        let cli = self.remote_client();
        resolve_remote_tts_models_for_client(Some(cfg), cli.as_deref())
    }

    pub fn build_ensure_remote_models_request(&self, cfg: &Config) -> EnsureModelsRequest {
        let mut req = EnsureModelsRequest::default();
        if cfg.effective_remote_tts_enabled() {
            let remote_models = self.resolve_remote_tts_models(cfg);
            if !remote_models.is_empty() {
                for b in &cfg.tts.custom_blends {
                    let fam = canonical_blend_family(&b.family);
                    if remote_models.iter().any(|m| m == fam) {
                        req.custom_blends.push(b.clone());
                    }
                }
            }
        }
        if cfg.effective_remote_stt_enabled() {
            req.ensure_stt = true;
        }
        if cfg.effective_remote_translate_enabled() {
            req.ensure_translate = true;
        }
        req
    }

    pub async fn ensure_remote_models(&self) -> Result<InfoResponse, String> {
        let cli = self
            .remote_client()
            .ok_or_else(|| "remote client is not configured".to_string())?;
        let req = self.build_ensure_remote_models_request(&self.config());
        cli.ensure_models(req).await.map_err(|e| e.to_string())
    }

    pub fn sync_remote_state(&self, cfg: &Config) {
        if let Some(fe) = self.failover_tts_engine() {
            fe.set_fallback_to_local(cfg.remote.fallback_to_local);
        }
        if let Some(cli) = self.remote_client() {
            if cfg.effective_remote_enabled() && !Self::is_test_build() {
                let req = self.build_ensure_remote_models_request(cfg);
                if let Some(ref h) = self.inner.rt_handle {
                    h.spawn(async move {
                        let _ = cli.ensure_models(req).await;
                    });
                }
            }
        }
    }
}
