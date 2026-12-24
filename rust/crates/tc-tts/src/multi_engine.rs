//! Multi-family local TTS engine manager and voice router.
//!
//! Ported from Go `pkg/tts/multi_engine.go`.

use std::collections::{BTreeMap, HashSet};
use std::path::Path;
use std::sync::Arc;
use std::time::Duration;

use parking_lot::RwLock;
use tc_config::CustomVoiceBlend;
use tracing::warn;

use crate::auto_blend::{all_engine_blends, set_auto_voice_blends};
use crate::blend::{
    canonical_blend_family, custom_voice_options_for_models, make_preview_blend,
    set_custom_voice_blends,
};
use crate::chunker::DEFAULT_MAX_CLAUSE_WORDS;
use crate::engine::{BlendSyncEngine, Engine, StreamCallback, StreamingEngine, DEFAULT_VOICE_ID};
use crate::error::{Result, TtsError};
use crate::hardware::{normalize_compute_mode, reclaim_os_memory};
use crate::model_manager::model_family_dir;
use crate::presets::{
    model_spec_by_id, voice_family, MODEL_KITTEN_MINI, MODEL_KITTEN_NANO, MODEL_KOKORO,
    MODEL_KOKORO_INTL,
};
use crate::sherpa::SherpaEngine;

struct MultiInner {
    engines: BTreeMap<String, Arc<SherpaEngine>>,
    order: Vec<String>,
    primary_family: String,
    closed: bool,
}

/// Manages one or more [`SherpaEngine`] instances across enabled model families and routes
/// synthesis requests based on the voice ID's family prefix.
pub struct MultiEngine {
    inner: RwLock<MultiInner>,
}

impl MultiEngine {
    /// Loads all enabled and installed model families from `base_kokoro_dir`.
    pub fn new(
        base_kokoro_dir: &Path,
        enabled_models: &[String],
        num_threads: i32,
        use_gpu: bool,
        max_clause_words: i32,
        idle_unload_minutes: i32,
    ) -> Result<Self> {
        Self::new_with_compute_mode(
            base_kokoro_dir,
            enabled_models,
            num_threads,
            normalize_compute_mode("", use_gpu),
            max_clause_words,
            idle_unload_minutes,
        )
    }

    /// Loads all enabled and installed model families using an explicit compute mode
    /// (`"gpu"`, `"cpu_fast"`, or `"cpu_low_ram"`).
    pub fn new_with_compute_mode(
        base_kokoro_dir: &Path,
        enabled_models: &[String],
        num_threads: i32,
        compute_mode: &str,
        max_clause_words: i32,
        idle_unload_minutes: i32,
    ) -> Result<Self> {
        let norm_mode = normalize_compute_mode(compute_mode, false);
        let models: Vec<String> = if enabled_models.is_empty() {
            vec![MODEL_KOKORO.to_string()]
        } else {
            enabled_models.to_vec()
        };
        let threads = if num_threads <= 0 { 4 } else { num_threads };
        let clause_words = if max_clause_words <= 0 {
            DEFAULT_MAX_CLAUSE_WORDS
        } else {
            max_clause_words
        };
        let idle_timeout =
            (idle_unload_minutes > 0).then(|| Duration::from_secs(idle_unload_minutes as u64 * 60));

        let mut engines: BTreeMap<String, Arc<SherpaEngine>> = BTreeMap::new();
        let mut order: Vec<String> = Vec::new();
        let mut primary_family = String::new();
        let mut first_err: Option<TtsError> = None;

        for raw_fam in &models {
            let fam = raw_fam.trim().to_ascii_lowercase();
            if fam.is_empty() || engines.contains_key(&fam) {
                continue;
            }
            if fam == MODEL_KOKORO || fam == MODEL_KOKORO_INTL {
                let other = if fam == MODEL_KOKORO {
                    MODEL_KOKORO_INTL
                } else {
                    MODEL_KOKORO
                };
                if let Some(existing) = engines.get(other).cloned() {
                    engines.insert(fam.clone(), existing);
                    order.push(fam);
                    continue;
                }
            }

            let dir = model_family_dir(base_kokoro_dir, &fam);
            match SherpaEngine::new_for_family(&fam, &dir, threads, norm_mode) {
                Ok(eng) => {
                    eng.set_max_clause_words(clause_words);
                    eng.set_idle_timeout(idle_timeout);
                    engines.insert(fam.clone(), Arc::new(eng));
                    order.push(fam.clone());
                    if primary_family.is_empty() {
                        primary_family = fam;
                    }
                }
                Err(e) => {
                    warn!(family = %fam, dir = %dir.display(), error = %e, "could not load TTS model family");
                    if first_err.is_none() {
                        first_err = Some(e);
                    }
                }
            }
        }

        if engines.is_empty() {
            match SherpaEngine::new_for_family(MODEL_KOKORO, base_kokoro_dir, threads, norm_mode) {
                Ok(eng) => {
                    eng.set_max_clause_words(clause_words);
                    eng.set_idle_timeout(idle_timeout);
                    engines.insert(MODEL_KOKORO.to_string(), Arc::new(eng));
                    order.push(MODEL_KOKORO.to_string());
                    primary_family = MODEL_KOKORO.to_string();
                }
                Err(e) => {
                    return Err(first_err.unwrap_or(e));
                }
            }
        }

        Ok(Self {
            inner: RwLock::new(MultiInner {
                engines,
                order,
                primary_family,
                closed: false,
            }),
        })
    }

    /// Returns the ordered list of currently loaded model family IDs.
    pub fn loaded_families(&self) -> Vec<String> {
        self.inner.read().order.clone()
    }

    /// Returns the active execution provider for a specific loaded model family.
    pub fn family_provider(&self, family: &str) -> String {
        let mut fam = family.trim().to_ascii_lowercase();
        if fam == MODEL_KOKORO_INTL {
            fam = MODEL_KOKORO.to_string();
        }
        self.inner
            .read()
            .engines
            .get(&fam)
            .map(|e| e.provider())
            .unwrap_or_default()
    }

    fn resolve_engine_and_voice(&self, voice_id: &str) -> Result<(Arc<SherpaEngine>, String)> {
        let guard = self.inner.read();
        if guard.closed || guard.engines.is_empty() {
            return Err(TtsError::EngineClosed);
        }

        let target_fam = voice_family(voice_id);
        if let Some(eng) = guard.engines.get(target_fam) {
            return Ok((eng.clone(), voice_id.to_string()));
        }

        match target_fam {
            MODEL_KITTEN_MINI => {
                if let Some(eng) = guard.engines.get(MODEL_KITTEN_NANO) {
                    return Ok((
                        eng.clone(),
                        voice_id.replacen("kitten_mini:", "kitten_nano:", 1),
                    ));
                }
            }
            MODEL_KITTEN_NANO => {
                if let Some(eng) = guard.engines.get(MODEL_KITTEN_MINI) {
                    return Ok((
                        eng.clone(),
                        voice_id.replacen("kitten_nano:", "kitten_mini:", 1),
                    ));
                }
            }
            _ => {}
        }

        let primary = guard
            .engines
            .get(&guard.primary_family)
            .or_else(|| guard.engines.values().next())
            .cloned()
            .ok_or(TtsError::EngineClosed)?;

        let fallback_voice = primary
            .voices()
            .into_iter()
            .next()
            .unwrap_or_else(|| DEFAULT_VOICE_ID.to_string());
        warn!(
            voice = %voice_id,
            disabled_family = %target_fam,
            fallback_voice = %fallback_voice,
            fallback_family = %primary.family(),
            "voice belongs to disabled model; falling back"
        );
        Ok((primary, fallback_voice))
    }

    /// Updates the global custom blend registry and reloads any loaded blend-capable engines.
    pub fn sync_custom_blends(&self, blends: &[CustomVoiceBlend]) -> Result<()> {
        set_custom_voice_blends(blends);
        self.reload_engine_blends()
    }

    /// Updates the global auto-blend registry and reloads any loaded blend-capable engines.
    pub fn sync_auto_blends(&self, auto_blends: &[CustomVoiceBlend]) -> Result<()> {
        set_auto_voice_blends(auto_blends);
        self.reload_engine_blends()
    }

    /// Updates both custom and auto-blend registries and reloads any loaded blend-capable engines.
    pub fn sync_all_blends(
        &self,
        custom_blends: &[CustomVoiceBlend],
        auto_blends: &[CustomVoiceBlend],
    ) -> Result<()> {
        set_custom_voice_blends(custom_blends);
        set_auto_voice_blends(auto_blends);
        self.reload_engine_blends()
    }

    fn reload_engine_blends(&self) -> Result<()> {
        let targets: Vec<Arc<SherpaEngine>> = {
            let guard = self.inner.read();
            if guard.closed {
                return Err(TtsError::EngineClosed);
            }
            let mut seen: HashSet<*const SherpaEngine> = HashSet::new();
            let mut list = Vec::new();
            for fam in &guard.order {
                if canonical_blend_family(fam).is_empty() {
                    continue;
                }
                if let Some(eng) = guard.engines.get(fam) {
                    if seen.insert(Arc::as_ptr(eng)) {
                        list.push(eng.clone());
                    }
                }
            }
            list
        };

        let norm = all_engine_blends();
        for eng in targets {
            eng.reload_with_blends(&norm, None)?;
        }
        Ok(())
    }

    /// Compiles a transient preview blend into the target family engine and synthesizes sample audio.
    pub fn synthesize_blend_preview(
        &self,
        blend: &CustomVoiceBlend,
        text: &str,
        speed: f32,
    ) -> Result<(Vec<f32>, u32)> {
        let pb = make_preview_blend(blend)?;
        let eng = {
            let guard = self.inner.read();
            if guard.closed {
                return Err(TtsError::EngineClosed);
            }
            guard
                .engines
                .get(&pb.family)
                .or_else(|| {
                    if pb.family == MODEL_KOKORO {
                        guard.engines.get(MODEL_KOKORO_INTL)
                    } else {
                        None
                    }
                })
                .cloned()
        };

        let Some(eng) = eng else {
            let name = model_spec_by_id(&pb.family)
                .map(|s| s.short_name)
                .unwrap_or(&pb.family);
            return Err(TtsError::Invalid(format!(
                "{name} model pack is not currently enabled"
            )));
        };

        eng.reload_with_blends(&all_engine_blends(), Some(&pb))?;
        eng.synthesize(text, &pb.id, speed)
    }
}

impl Engine for MultiEngine {
    fn synthesize(&self, text: &str, voice_id: &str, speed: f32) -> Result<(Vec<f32>, u32)> {
        let (eng, resolved) = self.resolve_engine_and_voice(voice_id)?;
        eng.synthesize(text, &resolved, speed)
    }

    fn voices(&self) -> Vec<String> {
        let guard = self.inner.read();
        let mut all = Vec::new();
        for fam in &guard.order {
            if let Some(spec) = model_spec_by_id(fam) {
                if !spec.voices.is_empty() {
                    for v in spec.voices {
                        all.push(v.id.to_string());
                    }
                    continue;
                }
            }
            if let Some(eng) = guard.engines.get(fam) {
                all.extend(eng.voices());
            }
        }
        for opt in custom_voice_options_for_models(&guard.order) {
            all.push(opt.id);
        }
        all
    }

    fn num_speakers(&self) -> usize {
        let guard = self.inner.read();
        let mut seen: HashSet<*const SherpaEngine> = HashSet::new();
        let mut total = 0usize;
        for eng in guard.engines.values() {
            if seen.insert(Arc::as_ptr(eng)) {
                total += eng.num_speakers();
            }
        }
        total
    }

    fn provider(&self) -> String {
        let guard = self.inner.read();
        if guard.order.is_empty() {
            return "none".to_string();
        }
        if guard.order.len() == 1 {
            let fam = &guard.order[0];
            if let Some(eng) = guard.engines.get(fam) {
                return if let Some(spec) = model_spec_by_id(fam) {
                    format!("{} ({})", spec.short_name, eng.provider())
                } else {
                    eng.provider()
                };
            }
        }
        let mut parts = Vec::with_capacity(guard.order.len());
        for fam in &guard.order {
            if let Some(eng) = guard.engines.get(fam) {
                if let Some(spec) = model_spec_by_id(fam) {
                    parts.push(format!("{}:{}", spec.short_name, eng.provider()));
                } else {
                    parts.push(format!("{fam}:{}", eng.provider()));
                }
            }
        }
        parts.join(", ")
    }

    fn close(&self) -> Result<()> {
        let to_close: Vec<Arc<SherpaEngine>> = {
            let mut guard = self.inner.write();
            if guard.closed {
                return Ok(());
            }
            guard.closed = true;
            let mut seen: HashSet<*const SherpaEngine> = HashSet::new();
            let mut list = Vec::new();
            for eng in guard.engines.values() {
                if seen.insert(Arc::as_ptr(eng)) {
                    list.push(eng.clone());
                }
            }
            guard.engines.clear();
            guard.order.clear();
            list
        };
        for eng in to_close {
            let _ = eng.close();
        }
        reclaim_os_memory();
        Ok(())
    }
}

impl StreamingEngine for MultiEngine {
    fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> Result<()> {
        let (eng, resolved) = self.resolve_engine_and_voice(voice_id)?;
        eng.synthesize_stream(text, &resolved, speed, on_chunk)
    }
}

impl BlendSyncEngine for MultiEngine {
    fn sync_custom_blends(&self, blends: &[CustomVoiceBlend]) -> Result<()> {
        MultiEngine::sync_custom_blends(self, blends)
    }

    fn synthesize_blend_preview(
        &self,
        draft: &CustomVoiceBlend,
        text: &str,
        speed: f32,
    ) -> Result<(Vec<f32>, u32)> {
        MultiEngine::synthesize_blend_preview(self, draft, text, speed)
    }

    fn synthesize_stream_opt(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> Result<()> {
        self.synthesize_stream(text, voice_id, speed, on_chunk)
    }
}
