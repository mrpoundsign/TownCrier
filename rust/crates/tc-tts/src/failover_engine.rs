//! Hybrid failover TTS engine wrapping a `RemoteEngine`, an optional always-local
//! `primary_local` engine, and an optional lazy offline local fallback.
//!
//! Ported from Go `pkg/tts/failover_engine.go`.

use std::collections::BTreeSet;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use parking_lot::Mutex;
use tc_config::CustomVoiceBlend;
use tc_remote::RemoteError;
use tokio::task::AbortHandle;
use tracing::info;

use crate::blend::{
    canonical_blend_family, custom_voice_blend_by_id, custom_voice_blends,
    is_custom_blend_voice_id, set_custom_voice_blends,
};
use crate::engine::{AsyncEngine, BlendSyncEngine};
use crate::error::{Result, TtsError};
use crate::hardware::reclaim_os_memory;
use crate::presets::{voice_family, MODEL_KOKORO, MODEL_KOKORO_INTL};
use crate::remote_engine::{normalize_desired_tts_models, RemoteEngine};

pub const MODE_REMOTE: &str = "remote";
pub const MODE_LOCAL_FALLBACK: &str = "local_fallback";
pub const MODE_OFFLINE: &str = "offline";

const DEFAULT_TTS_FALLBACK_UNLOAD_GRACE: Duration = Duration::from_secs(60);

pub type LocalReadyCheckFn = Arc<dyn Fn() -> bool + Send + Sync>;
pub type LocalEngineFactoryFn = Arc<dyn Fn() -> Result<Arc<dyn BlendSyncEngine>> + Send + Sync>;
pub type ModeChangeCallback = Arc<dyn Fn(&str, &str) + Send + Sync>;

/// Configures a [`FailoverEngine`].
pub struct FailoverConfig {
    pub remote: Arc<RemoteEngine>,
    /// Optional explicit list of remote-offloaded families; empty routes all families remotely.
    pub remote_families: Vec<String>,
    /// Optional always-local engine for families not in `remote_families` (hybrid mode).
    pub primary_local: Option<Arc<dyn BlendSyncEngine>>,
    pub fallback_to_local: bool,
    pub local_ready_check: Option<LocalReadyCheckFn>,
    pub local_factory: Option<LocalEngineFactoryFn>,
    pub fallback_unload_grace: Duration,
    pub on_mode_change: Option<ModeChangeCallback>,
}

struct FailoverState {
    closed: bool,
    sub_id: u64,
    remote_families: Option<BTreeSet<String>>,
    active_mode: String,
    local_eng: Option<Arc<dyn BlendSyncEngine>>,
    primary_local: Option<Arc<dyn BlendSyncEngine>>,
    unload_abort: Option<AbortHandle>,
}

/// Routes TTS synthesis to a [`RemoteEngine`] while online, keeps non-offloaded CPU families
/// on `primary_local` (hybrid mode), and lazily falls back to local models ONLY when offline.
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
            DEFAULT_TTS_FALLBACK_UNLOAD_GRACE
        } else {
            cfg.fallback_unload_grace
        };
        let initial_mode = if cfg.remote.client().connected() {
            MODE_REMOTE.to_string()
        } else {
            MODE_OFFLINE.to_string()
        };
        let rf_set = make_remote_family_set(&cfg.remote_families);

        let state = Arc::new(Mutex::new(FailoverState {
            closed: false,
            sub_id: 0,
            remote_families: rf_set,
            active_mode: initial_mode,
            local_eng: None,
            primary_local: cfg.primary_local,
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

    pub fn fallback_to_local(&self) -> bool {
        self.fallback_allow.load(Ordering::Relaxed)
    }

    pub fn active_mode(&self) -> String {
        self.state.lock().active_mode.clone()
    }

    pub fn remote_engine(&self) -> &Arc<RemoteEngine> {
        &self.remote
    }

    pub fn set_remote_families<S: AsRef<str>>(&self, families: &[S]) {
        self.state.lock().remote_families = make_remote_family_set(families);
    }

    fn is_remote_family(&self, fam: &str) -> bool {
        let mut norm = fam.trim().to_ascii_lowercase();
        if norm == MODEL_KOKORO_INTL {
            norm = MODEL_KOKORO.to_string();
        }
        let guard = self.state.lock();
        match guard.remote_families {
            Some(ref set) => set.contains(&norm),
            None => true,
        }
    }

    fn voice_family_for_routing(&self, voice_id: &str) -> String {
        if is_custom_blend_voice_id(voice_id) {
            if let Some(b) = custom_voice_blend_by_id(voice_id) {
                let cf = canonical_blend_family(&b.family);
                if !cf.is_empty() {
                    return cf.to_string();
                }
            }
        }
        let fam = voice_family(voice_id);
        if fam == MODEL_KOKORO_INTL {
            MODEL_KOKORO.to_string()
        } else {
            fam.to_string()
        }
    }

    fn set_mode(&self, mode: &str, detail: &str) {
        let changed = {
            let mut st = self.state.lock();
            if st.closed {
                return;
            }
            let ch = st.active_mode != mode;
            st.active_mode = mode.to_string();
            ch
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
                if let Some(abort) = st.unload_abort.take() {
                    abort.abort();
                }
                let prev = st.active_mode.clone();
                if st.local_eng.is_some() && !st.closed {
                    let state_arc = self.state.clone();
                    let grace = self.unload_grace;
                    let spawn_res = tokio::runtime::Handle::try_current().map(|h| {
                        let jh = h.spawn(async move {
                            tokio::time::sleep(grace).await;
                            unload_local_fallback(&state_arc);
                        });
                        jh.abort_handle()
                    });
                    if let Ok(abort_h) = spawn_res {
                        st.unload_abort = Some(abort_h);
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

    fn get_or_init_local_fallback(&self) -> Result<Arc<dyn BlendSyncEngine>> {
        if !self.fallback_allow.load(Ordering::Relaxed) {
            return Err(TtsError::Remote(RemoteError::ServerOffline));
        }
        if let Some(ref check) = self.local_ready {
            if !check() {
                return Err(TtsError::Invalid(
                    "remote server offline and no local TTS models are installed".to_string(),
                ));
            }
        }
        let Some(ref factory) = self.local_factory else {
            return Err(TtsError::Invalid(
                "remote server offline and local fallback factory is unavailable".to_string(),
            ));
        };

        {
            let mut st = self.state.lock();
            if st.closed {
                return Err(TtsError::EngineClosed);
            }
            if let Some(abort) = st.unload_abort.take() {
                abort.abort();
            }
            if let Some(ref eng) = st.local_eng {
                return Ok(eng.clone());
            }
        }

        let eng = factory()?;

        {
            let mut st = self.state.lock();
            if st.closed {
                let _ = eng.close();
                return Err(TtsError::EngineClosed);
            }
            if let Some(ref existing) = st.local_eng {
                let _ = eng.close();
                return Ok(existing.clone());
            }
            st.local_eng = Some(eng.clone());
        }

        self.set_mode(
            MODE_LOCAL_FALLBACK,
            "Remote server offline — using installed local TTS models",
        );
        Ok(eng)
    }

    /// Updates the global blend registry, pushes only remote-offloaded blends to `RemoteEngine`,
    /// and forwards all blends to `primary_local` and any live local fallback engine.
    pub async fn sync_custom_blends(&self, blends: &[CustomVoiceBlend]) -> Result<()> {
        set_custom_voice_blends(blends);

        let (remote_blends, primary, local) = {
            let st = self.state.lock();
            let rb = match st.remote_families {
                None => blends.to_vec(),
                Some(ref set) => blends
                    .iter()
                    .filter(|b| {
                        let cf = canonical_blend_family(&b.family);
                        let key = if cf.is_empty() {
                            b.family.trim().to_ascii_lowercase()
                        } else {
                            cf.to_string()
                        };
                        set.contains(&key)
                    })
                    .cloned()
                    .collect(),
            };
            (rb, st.primary_local.clone(), st.local_eng.clone())
        };

        let mut first_err = self.remote.push_custom_blends(&remote_blends).await.err();
        if let Some(p) = primary {
            if let Err(e) = p.sync_custom_blends(blends) {
                if first_err.is_none() {
                    first_err = Some(e);
                }
            }
        }
        if let Some(l) = local {
            if let Err(e) = l.sync_custom_blends(blends) {
                if first_err.is_none() {
                    first_err = Some(e);
                }
            }
        }
        match first_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }

    /// Routes live Voice Blender previews by model family.
    pub async fn synthesize_blend_preview(
        &self,
        draft: &CustomVoiceBlend,
        text: &str,
        speed: f32,
    ) -> Result<(Vec<f32>, u32)> {
        let fam = {
            let cf = canonical_blend_family(&draft.family);
            if cf.is_empty() {
                MODEL_KOKORO
            } else {
                cf
            }
        };
        if !self.is_remote_family(fam) {
            let primary = self.state.lock().primary_local.clone();
            let Some(p) = primary else {
                return Err(TtsError::Invalid(format!(
                    "local TTS model {fam:?} is not loaded"
                )));
            };
            return p.synthesize_blend_preview(draft, text, speed);
        }

        if self.remote.client().connected() {
            match self
                .remote
                .synthesize_blend_preview(draft, text, speed)
                .await
            {
                Ok(res) => {
                    self.set_mode(MODE_REMOTE, "");
                    return Ok(res);
                }
                Err(e) if e.is_remote_offline() => {
                    self.set_mode(
                        MODE_LOCAL_FALLBACK,
                        "Remote offline — falling back to local voices",
                    );
                }
                Err(e) => return Err(e),
            }
        }

        let eng = self.get_or_init_local_fallback()?;
        self.set_mode(
            MODE_LOCAL_FALLBACK,
            "Remote server offline — using installed local TTS models",
        );
        eng.synthesize_blend_preview(draft, text, speed)
    }

    pub async fn synthesize(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
    ) -> Result<(Vec<f32>, u32)> {
        <Self as AsyncEngine>::synthesize(self, text, voice_id, speed).await
    }

    pub async fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: &mut (dyn for<'a> FnMut(&'a [f32], u32) -> bool + Send),
    ) -> Result<()> {
        <Self as AsyncEngine>::synthesize_stream(self, text, voice_id, speed, on_chunk).await
    }

    pub fn close(&self) -> Result<()> {
        <Self as AsyncEngine>::close(self)
    }
}

fn unload_local_fallback(state: &Arc<Mutex<FailoverState>>) {
    let eng = {
        let mut st = state.lock();
        if st.closed || st.active_mode != MODE_REMOTE {
            return;
        }
        st.unload_abort = None;
        st.local_eng.take()
    };
    if let Some(e) = eng {
        info!("remote server stable; unloading temporary local fallback TTS engine");
        let _ = e.close();
        reclaim_os_memory();
    }
}

fn make_remote_family_set<S: AsRef<str>>(families: &[S]) -> Option<BTreeSet<String>> {
    let norm = normalize_desired_tts_models(families);
    if norm.is_empty() {
        None
    } else {
        Some(norm.into_iter().collect())
    }
}

#[async_trait]
impl AsyncEngine for FailoverEngine {
    async fn synthesize(&self, text: &str, voice_id: &str, speed: f32) -> Result<(Vec<f32>, u32)> {
        let fam = self.voice_family_for_routing(voice_id);
        if !self.is_remote_family(&fam) {
            let primary = self.state.lock().primary_local.clone();
            let Some(p) = primary else {
                return Err(TtsError::Invalid(format!(
                    "local TTS model {fam:?} is not loaded"
                )));
            };
            return p.synthesize(text, voice_id, speed);
        }

        if self.remote.client().connected() {
            match self.remote.synthesize(text, voice_id, speed).await {
                Ok(res) => {
                    self.set_mode(MODE_REMOTE, "");
                    return Ok(res);
                }
                Err(e) if e.is_remote_offline() => {}
                Err(e) => return Err(e),
            }
        }

        let local = self.get_or_init_local_fallback()?;
        self.set_mode(
            MODE_LOCAL_FALLBACK,
            "Remote server offline — using installed local TTS models",
        );
        local.synthesize(text, voice_id, speed)
    }

    async fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: &mut (dyn for<'a> FnMut(&'a [f32], u32) -> bool + Send),
    ) -> Result<()> {
        let fam = self.voice_family_for_routing(voice_id);
        if !self.is_remote_family(&fam) {
            let primary = self.state.lock().primary_local.clone();
            let Some(p) = primary else {
                return Err(TtsError::Invalid(format!(
                    "local TTS model {fam:?} is not loaded"
                )));
            };
            return p.synthesize_stream_opt(text, voice_id, speed, on_chunk);
        }

        if self.remote.client().connected() {
            let mut emitted_any = false;
            let res = self
                .remote
                .synthesize_stream(text, voice_id, speed, &mut |samples, sr| {
                    emitted_any = true;
                    on_chunk(samples, sr)
                })
                .await;
            match res {
                Ok(()) => {
                    self.set_mode(MODE_REMOTE, "");
                    return Ok(());
                }
                Err(e) if e.is_remote_offline() && !emitted_any => {}
                Err(e) => return Err(e),
            }
        }

        let local = self.get_or_init_local_fallback()?;
        self.set_mode(
            MODE_LOCAL_FALLBACK,
            "Remote server offline — using installed local TTS models",
        );
        local.synthesize_stream_opt(text, voice_id, speed, on_chunk)
    }

    fn voices(&self) -> Vec<String> {
        let primary = self.state.lock().primary_local.clone();
        let Some(p) = primary else {
            return self.remote.voices();
        };
        let mut seen = BTreeSet::new();
        let mut out = Vec::new();
        for v in p
            .voices()
            .into_iter()
            .chain(self.remote.voices())
            .chain(custom_voice_blends().into_iter().map(|b| b.id))
        {
            if !v.is_empty() && seen.insert(v.clone()) {
                out.push(v);
            }
        }
        out
    }

    fn num_speakers(&self) -> usize {
        let mut n = self.remote.num_speakers();
        if let Some(ref p) = self.state.lock().primary_local {
            n += p.num_speakers();
        }
        n
    }

    fn provider(&self) -> String {
        let (mode, local, primary) = {
            let st = self.state.lock();
            (
                st.active_mode.clone(),
                st.local_eng.clone(),
                st.primary_local.clone(),
            )
        };
        let remote_desc = if mode == MODE_LOCAL_FALLBACK {
            let lp = local
                .as_ref()
                .map(|e| e.provider())
                .filter(|s| !s.trim().is_empty());
            match lp {
                Some(p) => format!("Local Fallback ({p})"),
                None => "Local Fallback".to_string(),
            }
        } else {
            self.remote.provider()
        };

        if let Some(p) = primary {
            let lp = p.provider();
            let lp = if lp.trim().is_empty() {
                "Local"
            } else {
                lp.trim()
            };
            format!("Hybrid ({remote_desc} | Local: {lp})")
        } else {
            remote_desc
        }
    }

    fn close(&self) -> Result<()> {
        let (sub_id, local, primary) = {
            let mut st = self.state.lock();
            if st.closed {
                return Ok(());
            }
            st.closed = true;
            if let Some(abort) = st.unload_abort.take() {
                abort.abort();
            }
            (st.sub_id, st.local_eng.take(), st.primary_local.take())
        };
        if sub_id != 0 {
            self.remote.client().unsubscribe_status(sub_id);
        }

        let mut err = self.remote.close().err();
        let had_local = primary.is_some() || local.is_some();
        if let Some(p) = primary {
            if let Err(e) = p.close() {
                if err.is_none() {
                    err = Some(e);
                }
            }
        }
        if let Some(l) = local {
            if let Err(e) = l.close() {
                if err.is_none() {
                    err = Some(e);
                }
            }
        }
        if had_local {
            reclaim_os_memory();
        }
        match err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }
}
