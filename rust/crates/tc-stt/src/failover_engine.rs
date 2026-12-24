//! Hybrid failover STT engine wrapping a `RemoteEngine` and an optional lazy local fallback.
//!
//! Ported from Go `pkg/stt/failover_engine.go`.

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use parking_lot::Mutex;
use tc_remote::RemoteError;
use tokio::task::AbortHandle;
use tracing::info;

use crate::engine::{Engine, TranscribeOptions, Transcript};
use crate::error::{Result, SttError};
use crate::remote_engine::RemoteEngine;

pub const MODE_REMOTE: &str = "remote";
pub const MODE_LOCAL_FALLBACK: &str = "local_fallback";
pub const MODE_OFFLINE: &str = "offline";

const DEFAULT_STT_FALLBACK_UNLOAD_GRACE: Duration = Duration::from_secs(60);

pub type LocalReadyCheckFn = Arc<dyn Fn() -> bool + Send + Sync>;
pub type LocalEngineFactoryFn = Arc<dyn Fn() -> Result<Arc<dyn Engine>> + Send + Sync>;
pub type ModeChangeCallback = Arc<dyn Fn(&str, &str) + Send + Sync>;

/// Configures an STT [`FailoverEngine`].
pub struct FailoverConfig {
    pub remote: Arc<RemoteEngine>,
    pub fallback_to_local: bool,
    pub local_ready_check: Option<LocalReadyCheckFn>,
    pub local_factory: Option<LocalEngineFactoryFn>,
    pub fallback_unload_grace: Duration,
    pub on_mode_change: Option<ModeChangeCallback>,
}

struct FailoverState {
    closed: bool,
    sub_id: u64,
    active_mode: String,
    idle_timeout: Duration,
    local_eng: Option<Arc<dyn Engine>>,
    unload_abort: Option<AbortHandle>,
}

/// Routes Whisper transcription to [`RemoteEngine`] while reachable and lazily falls back
/// to installed local Whisper models ONLY when the remote server is offline.
pub struct FailoverEngine {
    remote: Arc<RemoteEngine>,
    local_ready: Option<LocalReadyCheckFn>,
    local_factory: Option<LocalEngineFactoryFn>,
    unload_grace: Duration,
    on_mode_change: Option<ModeChangeCallback>,
    fallback_allow: AtomicBool,
    state: Arc<Mutex<FailoverState>>,
}

impl FailoverEngine {
    /// Creates a `FailoverEngine` wrapping `cfg.remote`.
    pub fn new(cfg: FailoverConfig) -> Result<Arc<Self>> {
        let grace = if cfg.fallback_unload_grace.is_zero() {
            DEFAULT_STT_FALLBACK_UNLOAD_GRACE
        } else {
            cfg.fallback_unload_grace
        };

        let initial_mode = if cfg.remote.client().connected() {
            MODE_REMOTE.to_string()
        } else {
            MODE_OFFLINE.to_string()
        };

        let state = Arc::new(Mutex::new(FailoverState {
            closed: false,
            sub_id: 0,
            active_mode: initial_mode,
            idle_timeout: Duration::ZERO,
            local_eng: None,
            unload_abort: None,
        }));

        let engine = Arc::new(Self {
            remote: cfg.remote.clone(),
            local_ready: cfg.local_ready_check,
            local_factory: cfg.local_factory,
            unload_grace: grace,
            on_mode_change: cfg.on_mode_change,
            fallback_allow: AtomicBool::new(cfg.fallback_to_local),
            state,
        });

        let weak = Arc::downgrade(&engine);
        let sub_id =
            cfg.remote
                .client()
                .subscribe_status(Arc::new(move |connected, info, last_err| {
                    if let Some(eng) = weak.upgrade() {
                        eng.handle_client_status(connected, &info.message, last_err);
                    }
                }));
        engine.state.lock().sub_id = sub_id;
        Ok(engine)
    }

    pub fn set_fallback_to_local(&self, enabled: bool) {
        self.fallback_allow.store(enabled, Ordering::Relaxed);
    }

    pub fn active_mode(&self) -> String {
        self.state.lock().active_mode.clone()
    }

    fn set_mode(&self, mode: &str, detail: &str) {
        let changed = {
            let mut st = self.state.lock();
            if st.closed {
                return;
            }
            let diff = st.active_mode != mode;
            st.active_mode = mode.to_string();
            diff
        };
        if changed {
            if let Some(ref cb) = self.on_mode_change {
                cb(mode, detail);
            }
        }
    }

    fn handle_client_status(&self, connected: bool, info_msg: &str, last_err: &str) {
        if connected {
            let prev_mode = {
                let mut st = self.state.lock();
                let has_local = st.local_eng.is_some();
                let prev = st.active_mode.clone();
                if let Some(abort) = st.unload_abort.take() {
                    abort.abort();
                }
                if has_local {
                    let grace = self.unload_grace;
                    let state_arc = self.state.clone();
                    if let Ok(handle) = tokio::runtime::Handle::try_current() {
                        let task = handle.spawn(async move {
                            tokio::time::sleep(grace).await;
                            let to_close = {
                                let mut s = state_arc.lock();
                                if s.closed || s.active_mode != MODE_REMOTE {
                                    None
                                } else {
                                    s.unload_abort = None;
                                    s.local_eng.take()
                                }
                            };
                            if let Some(eng) = to_close {
                                info!("[STT-Failover] Remote server stable; unloading temporary local Whisper fallback");
                                let _ = eng.close();
                            }
                        });
                        st.unload_abort = Some(task.abort_handle());
                    }
                }
                prev
            };
            if prev_mode != MODE_REMOTE {
                self.set_mode(MODE_REMOTE, info_msg);
            }
            return;
        }
        if self.active_mode() != MODE_LOCAL_FALLBACK {
            self.set_mode(MODE_OFFLINE, last_err);
        }
    }

    fn get_or_init_local_fallback(&self) -> Result<Arc<dyn Engine>> {
        if !self.fallback_allow.load(Ordering::Relaxed) {
            return Err(SttError::Remote(RemoteError::ServerOffline));
        }
        if let Some(ref ready) = self.local_ready {
            if !ready() {
                return Err(SttError::Other(
                    "remote STT server offline and no local Whisper model is installed".to_string(),
                ));
            }
        }
        let Some(ref factory) = self.local_factory else {
            return Err(SttError::Other(
                "remote STT server offline and local fallback factory is unavailable".to_string(),
            ));
        };

        let idle = {
            let mut st = self.state.lock();
            if st.closed {
                return Err(SttError::EngineClosed);
            }
            if let Some(abort) = st.unload_abort.take() {
                abort.abort();
            }
            if let Some(ref eng) = st.local_eng {
                return Ok(eng.clone());
            }
            st.idle_timeout
        };

        let eng = factory()?;
        if !idle.is_zero() {
            eng.set_idle_timeout(idle);
        }

        let existing = {
            let mut st = self.state.lock();
            if st.closed {
                drop(st);
                let _ = eng.close();
                return Err(SttError::EngineClosed);
            }
            if let Some(ref cur) = st.local_eng {
                Some(cur.clone())
            } else {
                st.local_eng = Some(eng.clone());
                None
            }
        };

        if let Some(cur) = existing {
            let _ = eng.close();
            return Ok(cur);
        }

        self.set_mode(
            MODE_LOCAL_FALLBACK,
            "Remote server offline — using installed local Whisper model",
        );
        Ok(eng)
    }
}

#[async_trait]
impl Engine for FailoverEngine {
    async fn transcribe(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> Result<Transcript> {
        self.transcribe_with_options(
            samples,
            sample_rate,
            spoken_langs,
            &TranscribeOptions::default(),
        )
        .await
    }

    async fn transcribe_with_options(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        opts: &TranscribeOptions,
    ) -> Result<Transcript> {
        if self.remote.client().connected() {
            match self
                .remote
                .transcribe_with_options(samples, sample_rate, spoken_langs, opts)
                .await
            {
                Ok(tr) => {
                    self.set_mode(MODE_REMOTE, "");
                    return Ok(tr);
                }
                Err(e) if e.is_offline() => {}
                Err(e) => return Err(e),
            }
        }

        let local = self.get_or_init_local_fallback()?;
        self.set_mode(
            MODE_LOCAL_FALLBACK,
            "Remote server offline — using installed local Whisper model",
        );
        local
            .transcribe_with_options(samples, sample_rate, spoken_langs, opts)
            .await
    }

    fn model_family(&self) -> &str {
        self.remote.model_family()
    }

    fn provider(&self) -> String {
        if self.active_mode() == MODE_LOCAL_FALLBACK {
            let eng = self.state.lock().local_eng.clone();
            if let Some(e) = eng {
                return format!("Local Fallback ({})", e.provider());
            }
            return "Local Fallback".to_string();
        }
        self.remote.provider()
    }

    fn set_idle_timeout(&self, d: Duration) {
        let eng = {
            let mut st = self.state.lock();
            st.idle_timeout = d;
            st.local_eng.clone()
        };
        if let Some(e) = eng {
            e.set_idle_timeout(d);
        }
    }

    fn close(&self) -> Result<()> {
        let (sub_id, local) = {
            let mut st = self.state.lock();
            if st.closed {
                return Ok(());
            }
            st.closed = true;
            if let Some(abort) = st.unload_abort.take() {
                abort.abort();
            }
            (st.sub_id, st.local_eng.take())
        };

        if sub_id != 0 {
            self.remote.client().unsubscribe_status(sub_id);
        }
        let _ = self.remote.close();
        if let Some(eng) = local {
            return eng.close();
        }
        Ok(())
    }
}
