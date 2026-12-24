//! Remote worker authentication token, connectivity subscription, model sync,
//! and failover propagation helpers for `Session`.
//!
//! Ported from Go `internal/app/session_remote.go`.

use std::sync::atomic::Ordering;
use std::sync::Arc;

use tc_config::{normalize_remote_tts_models, Config, ALL_REMOTE_TTS_MODELS};
use tc_remote::{Client as RemoteClient, EnsureModelsRequest, InfoResponse, MODEL_KIND_TTS};
use tc_tts::canonical_blend_family;

use crate::session::{run_sync, RemoteStatusFn, Session, REMOTE_AUTH_TOKEN_SECRET_KEY};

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
        }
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
