//! Live voice subtitles (STT), Silero VAD segmentation, partial prefix stabilization,
//! OBS mic mute sync, wake-word chimes, STT event log coalescing/refinement, and prompt assembly.
//!
//! Ported from Go `internal/app/voice_subtitles.go`.

use std::collections::HashSet;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc;
use std::sync::Arc;
use std::time::{Duration, Instant};

use chrono::{DateTime, Utc};
use tc_audio::{synthesize_earcon, EarconKind, ALERT_SAMPLE_RATE};
use tc_bot::{normalize_voice_text, VoiceTranscriptEvent};
use tc_config::{
    normalize_voice_subtitles_config, Config, SUBTITLE_PARTIAL_MODE_CONFIRMED,
    SUBTITLE_PARTIAL_MODE_ITALIC, SUBTITLE_PARTIAL_MODE_OFF,
};
use tc_eventlog::{ContentUpdate, SttCompactResult};
use tc_obs::{ClientStatus as ObsClientStatus, ConnectionState as ObsConnState, Event as ObsEvent};
use tc_phrase::split_top_level;
use tc_proto::plugin::v1::VoiceTranscriptEvent as ProtoVoiceTranscriptEvent;
use tc_stt::{
    apply_vocabulary_aliases, build_prompt, default_stt_model_dir, effective_vocabulary_aliases,
    is_model_installed, is_prompt_echo, is_vad_installed, sanitize_prompt, vad_model_path,
    PromptBuildInput, SegmenterConfig, TranscribeOptions, DEFAULT_MIN_SPEECH_MS,
    DEFAULT_PRE_ROLL_MS, DEFAULT_SAMPLE_RATE,
};
use tc_translate::{language_badge, normalize_lang_code};
use tc_ws::{SubtitleEvent, SubtitleLine, SubtitleOverlaySnapshot};
use tokio::sync::watch;

use crate::session::{
    run_sync, MicMuteStateFn, STTEngineFactoryFn, STTNowFn, STTSegmenterFactoryFn, STTStatusFn,
    Session, SttRecentChatter, SubtitlesPauseFn, VoiceSubtitleFn, VoiceTranscriptFn,
};
use crate::stt_log_coalescer::{
    extract_stt_trans_lines, format_stt_outcome_detail, format_stt_trans_lines, is_cjk_rune,
    is_sentence_abbreviation, SttLogCoalescer, SttLogRecordParams, SttRefineJob, SttUtterance,
    STT_LOG_REFINE_MAX_DECODE_MS,
};

const MAX_RECENT_VOICE_TRANSCRIPTS: usize = 25;
const STT_RECENT_CHATTER_TTL: Duration = Duration::from_secs(15 * 60);
const STT_RECENT_CHATTER_LIMIT: usize = 32;
const STT_ROLLING_SPEECH_TTL: Duration = Duration::from_secs(15);

#[derive(Clone)]
struct PartialToken {
    norm: String,
    start: usize,
    end: usize,
}

/// LocalAgreement prefix stabilizer across rolling interim Whisper decodes.
#[derive(Default)]
pub struct PartialStabilizer {
    prev_text: String,
    prev_tokens: Vec<PartialToken>,
    locked_count: usize,
}

impl PartialStabilizer {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn reset(&mut self) {
        self.prev_text.clear();
        self.prev_tokens.clear();
        self.locked_count = 0;
    }

    pub fn is_stub_regression(&self, text: &str) -> bool {
        if self.prev_tokens.len() < 4 {
            return false;
        }
        let cur = tokenize_for_stabilize(text);
        cur.len() <= 2 && cur.len() * 3 <= self.prev_tokens.len()
    }

    pub fn split(&mut self, text: &str) -> (String, String) {
        let cur = tokenize_for_stabilize(text);
        if cur.is_empty() {
            return (String::new(), text.to_string());
        }
        let sent_agree = last_completed_sentence_token_idx(text, &cur);
        let aligned = aligned_agreement_count(&self.prev_text, &self.prev_tokens, text, &cur);
        let mut agree = sent_agree.max(aligned);
        if self.locked_count > agree {
            agree = self.locked_count.min(cur.len());
        }
        self.locked_count = agree;
        self.prev_tokens = cur.clone();
        self.prev_text = text.to_string();

        if agree == 0 {
            return (String::new(), text.to_string());
        }
        if agree >= cur.len() {
            return (text.to_string(), String::new());
        }
        let split_idx = cur[agree].start;
        (text[..split_idx].to_string(), text[split_idx..].to_string())
    }
}

fn is_trim_edge_punct(c: char) -> bool {
    !c.is_alphanumeric() && !c.is_whitespace()
}

fn tokenize_for_stabilize(s: &str) -> Vec<PartialToken> {
    let mut tokens = Vec::new();
    let mut tok_start: Option<usize> = None;

    let flush = |start_opt: &mut Option<usize>, end: usize, tokens: &mut Vec<PartialToken>| {
        if let Some(st) = start_opt.take() {
            if end > st {
                let raw = &s[st..end];
                let norm = raw.trim_matches(is_trim_edge_punct).to_lowercase();
                tokens.push(PartialToken {
                    norm,
                    start: st,
                    end,
                });
            }
        }
    };

    for (idx, ch) in s.char_indices() {
        if ch.is_whitespace() {
            flush(&mut tok_start, idx, &mut tokens);
        } else if is_cjk_rune(ch) {
            flush(&mut tok_start, idx, &mut tokens);
            let end = idx + ch.len_utf8();
            tokens.push(PartialToken {
                norm: s[idx..end].to_string(),
                start: idx,
                end,
            });
        } else if tok_start.is_none() {
            tok_start = Some(idx);
        }
    }
    flush(&mut tok_start, s.len(), &mut tokens);
    tokens
}

fn last_completed_sentence_token_idx(text: &str, cur: &[PartialToken]) -> usize {
    if cur.len() < 2 {
        return 0;
    }
    let mut sent_agree = 0usize;
    for i in 0..cur.len() - 1 {
        let raw = text[cur[i].start..cur[i].end]
            .trim_end_matches(['"', '\'', '”', '’', ')', ']', '}', '」', '』', '）']);
        if raw.is_empty() {
            continue;
        }
        let Some(last_r) = raw.chars().last() else {
            continue;
        };
        if !matches!(last_r, '.' | '!' | '?' | '。' | '！' | '？') {
            continue;
        }
        if raw.ends_with("..") || raw.ends_with('…') {
            continue;
        }
        if last_r == '.' {
            let clean = raw
                .to_lowercase()
                .trim_start_matches(['"', '\'', '“', '‘', '(', '[', '{'])
                .to_string();
            if clean.chars().count() <= 2 || is_sentence_abbreviation(&clean) {
                continue;
            }
        }
        let has_following = cur[i + 1..].iter().any(|t| !t.norm.is_empty());
        if has_following {
            sent_agree = i + 1;
        }
    }
    sent_agree
}

fn aligned_agreement_count(
    prev_text: &str,
    prev: &[PartialToken],
    cur_text: &str,
    cur: &[PartialToken],
) -> usize {
    if prev.is_empty() || cur.is_empty() {
        return 0;
    }
    let tok_eq = |pi: usize, ci: usize| -> bool {
        if !prev[pi].norm.is_empty() && !cur[ci].norm.is_empty() {
            prev[pi].norm == cur[ci].norm
        } else {
            prev_text[prev[pi].start..prev[pi].end] == cur_text[cur[ci].start..cur[ci].end]
        }
    };

    let limit = prev.len().min(cur.len());
    let mut common = 0usize;
    while common < limit && tok_eq(common, common) {
        common += 1;
    }

    let mut best_anchor = 0usize;
    if prev.len() >= 2 && cur.len() >= 2 {
        for pi in 0..prev.len() - 1 {
            if prev[pi].norm.is_empty() && prev[pi + 1].norm.is_empty() {
                continue;
            }
            let lo = pi.saturating_sub(6);
            let hi = (pi + 6).min(cur.len() - 2);
            for ci in lo..=hi {
                if tok_eq(pi, ci) && tok_eq(pi + 1, ci + 1) {
                    let mut k = 2;
                    while pi + k < prev.len() && ci + k < cur.len() && tok_eq(pi + k, ci + k) {
                        k += 1;
                    }
                    let end_ci = ci + k;
                    if end_ci > best_anchor {
                        best_anchor = end_ci;
                    }
                }
            }
        }
    }

    if prev.len() >= 3 && cur.len() >= 3 {
        for pi in 0..prev.len() - 2 {
            let non_empty = (0..3).filter(|d| !prev[pi + d].norm.is_empty()).count();
            if non_empty < 2 {
                continue;
            }
            for ci in 0..cur.len() - 2 {
                if tok_eq(pi, ci) && tok_eq(pi + 1, ci + 1) && tok_eq(pi + 2, ci + 2) {
                    let mut k = 3;
                    while pi + k < prev.len() && ci + k < cur.len() && tok_eq(pi + k, ci + k) {
                        k += 1;
                    }
                    let end_ci = ci + k;
                    if end_ci > best_anchor {
                        best_anchor = end_ci;
                    }
                }
            }
        }
    }

    let mut aligned = common.max(best_anchor);
    if aligned >= cur.len() {
        aligned = cur.len() - 1;
    }
    aligned
}

impl Session {
    pub fn set_stt_model_dir(&self, dir: &str) {
        self.inner.stt_mu.lock().model_dir = dir.trim().to_string();
    }

    pub fn stt_model_dir(&self) -> String {
        let d = self.inner.stt_mu.lock().model_dir.clone();
        if !d.is_empty() {
            return d;
        }
        if Self::is_test_build() {
            return String::new();
        }
        default_stt_model_dir().to_string_lossy().into_owned()
    }

    pub fn set_stt_factories(
        &self,
        engine_fn: Option<STTEngineFactoryFn>,
        seg_fn: Option<STTSegmenterFactoryFn>,
    ) {
        let mut stt = self.inner.stt_mu.lock();
        stt.engine_factory = engine_fn;
        stt.seg_factory = seg_fn;
    }

    pub fn set_stt_now_func(&self, f: Option<STTNowFn>) {
        self.inner.stt_mu.lock().now_func = f;
    }

    pub fn set_on_voice_subtitle(&self, f: Option<VoiceSubtitleFn>) {
        self.inner.stt_mu.lock().on_voice_subtitle = f;
    }

    pub fn set_on_stt_status(&self, f: Option<STTStatusFn>) {
        self.inner.stt_mu.lock().on_stt_status = f;
    }

    pub fn add_on_stt_status(&self, f: STTStatusFn) {
        self.inner.stt_mu.lock().extra_stt_status.push(f);
    }

    pub(crate) fn notify_stt_status(&self, err_text: &str) {
        let (primary, extras) = {
            let stt = self.inner.stt_mu.lock();
            (stt.on_stt_status.clone(), stt.extra_stt_status.clone())
        };
        let speaking = self.inner.stt_speaking.load(Ordering::SeqCst);
        let transcribing = self.inner.stt_transcribing.load(Ordering::SeqCst);
        if let Some(f) = primary {
            f(speaking, transcribing, err_text);
        }
        for f in extras {
            f(speaking, transcribing, err_text);
        }
    }

    pub fn add_on_voice_transcript(&self, f: VoiceTranscriptFn) {
        self.inner.stt_mu.lock().on_voice_transcripts.push(f);
    }

    pub fn recent_voice_transcripts(&self) -> Vec<VoiceTranscriptEvent> {
        self.inner.stt_mu.lock().recent_voice_transcripts.clone()
    }

    pub fn clear_recent_voice_transcripts(&self) {
        self.inner.stt_mu.lock().recent_voice_transcripts.clear();
    }

    fn record_and_notify_voice_transcript(&self, ev: VoiceTranscriptEvent) {
        let listeners = {
            let mut stt = self.inner.stt_mu.lock();
            stt.recent_voice_transcripts.push(ev.clone());
            if stt.recent_voice_transcripts.len() > MAX_RECENT_VOICE_TRANSCRIPTS {
                let drop_n = stt.recent_voice_transcripts.len() - MAX_RECENT_VOICE_TRANSCRIPTS;
                stt.recent_voice_transcripts.drain(0..drop_n);
            }
            stt.on_voice_transcripts.clone()
        };
        for f in listeners {
            f(ev.clone());
        }
    }

    pub fn active_stt_provider(&self) -> String {
        self.inner
            .stt_mu
            .lock()
            .engine
            .as_ref()
            .map(|e| e.provider().to_string())
            .unwrap_or_default()
    }

    pub fn last_stt_decode_ms(&self) -> i64 {
        self.inner.stt_last_decode_ms.load(Ordering::SeqCst)
    }

    pub fn reload_stt_engine(&self) {
        let cfg = self.config();
        self.sync_voice_subtitles(&cfg);
        self.sync_mic_monitor(&cfg);
    }

    pub fn is_mic_muted(&self) -> bool {
        self.inner.mic_muted.load(Ordering::SeqCst)
    }

    pub fn is_obs_mic_muted(&self) -> bool {
        self.inner.obs_mic_muted.load(Ordering::SeqCst)
    }

    pub fn is_mic_manual_override(&self) -> bool {
        self.inner.mic_manual_override.load(Ordering::SeqCst)
    }

    pub fn is_obs_subtitles_muted(&self) -> bool {
        self.is_mic_muted() && self.is_obs_mic_muted()
    }

    pub fn is_bot_subtitles_paused(&self) -> bool {
        self.inner.bot_subtitles_paused.load(Ordering::SeqCst)
    }

    pub fn is_voice_subtitles_paused(&self) -> bool {
        self.is_mic_muted() || self.is_bot_subtitles_paused()
    }

    pub fn add_on_mic_mute_state(&self, f: MicMuteStateFn) {
        self.inner.stt_mu.lock().on_mic_mute_state.push(f);
    }

    fn notify_mic_mute_state(&self) {
        if self.is_closed() {
            return;
        }
        let listeners = self.inner.stt_mu.lock().on_mic_mute_state.clone();
        for f in listeners {
            f();
        }
    }

    pub fn set_mic_muted(&self, muted: bool) {
        self.inner
            .mic_manual_override
            .store(muted != self.is_obs_mic_muted(), Ordering::SeqCst);
        self.apply_effective_mic_mute(muted);
    }

    pub fn toggle_mic_muted(&self) -> bool {
        let next = !self.is_mic_muted();
        self.set_mic_muted(next);
        next
    }

    fn apply_effective_mic_mute(&self, muted: bool) {
        let was_sub_paused = self.is_voice_subtitles_paused();
        let prev = self.inner.mic_muted.swap(muted, Ordering::SeqCst);
        if muted && !prev {
            self.clear_recent_stt_speech();
            self.seal_stt_log_coalescer(true);
        }
        self.inner.mic_monitor.set_muted(muted);
        let now_sub_paused = self.is_voice_subtitles_paused();
        if (!was_sub_paused && now_sub_paused) || (muted && !prev) {
            self.on_subtitles_paused_transition(false);
        } else if prev != muted {
            self.notify_subtitles_pause_state();
        }
        self.notify_mic_mute_state();
    }

    pub fn add_on_subtitles_pause_state(&self, f: SubtitlesPauseFn) {
        self.inner.stt_mu.lock().on_subtitles_pause_state.push(f);
    }

    fn notify_subtitles_pause_state(&self) {
        if self.is_closed() {
            return;
        }
        let listeners = self.inner.stt_mu.lock().on_subtitles_pause_state.clone();
        for f in listeners {
            f();
        }
        self.notify_stt_status("");
    }

    pub fn control_voice_subtitles(&self, operation: &str) -> Result<(), String> {
        match operation.trim().to_lowercase().as_str() {
            "pause" | "disable" | "off" => {
                let was_paused = self.is_voice_subtitles_paused();
                self.inner
                    .bot_subtitles_paused
                    .store(true, Ordering::SeqCst);
                if !was_paused {
                    self.on_subtitles_paused_transition(false);
                } else {
                    self.notify_subtitles_pause_state();
                }
                Ok(())
            }
            "resume" | "enable" | "on" => {
                self.inner
                    .bot_subtitles_paused
                    .store(false, Ordering::SeqCst);
                self.notify_subtitles_pause_state();
                Ok(())
            }
            "toggle" | "" => {
                let was_paused = self.is_voice_subtitles_paused();
                let prev = self.inner.bot_subtitles_paused.load(Ordering::SeqCst);
                self.inner
                    .bot_subtitles_paused
                    .store(!prev, Ordering::SeqCst);
                if !was_paused && self.is_voice_subtitles_paused() {
                    self.on_subtitles_paused_transition(false);
                } else {
                    self.notify_subtitles_pause_state();
                }
                Ok(())
            }
            "clear" => {
                self.clear_voice_subtitles();
                Ok(())
            }
            other => Err(format!("unknown voice subtitles operation {other:?}")),
        }
    }

    fn on_subtitles_paused_transition(&self, mute_all_mic: bool) {
        self.inner.stt_utt_gen.fetch_add(1, Ordering::SeqCst);
        let voice_cmds_active = self.config_snapshot().effective_voice_commands_enabled();
        let (seg, clear_partial, sub_fn) = {
            let mut stt = self.inner.stt_mu.lock();
            let clear_partial = if stt.latest_subtitle.as_ref().is_some_and(|s| s.is_partial) {
                stt.latest_subtitle = None;
                true
            } else {
                false
            };
            (
                stt.segmenter.clone(),
                clear_partial,
                stt.on_voice_subtitle.clone(),
            )
        };

        if mute_all_mic || !voice_cmds_active {
            if mute_all_mic {
                self.clear_recent_stt_speech();
                self.seal_stt_log_coalescer(false);
            }
            if let Some(s) = seg {
                s.reset();
            }
            self.inner.stt_speaking.store(false, Ordering::SeqCst);
        }

        if self
            .inner
            .stt_overlay_speaking
            .swap(false, Ordering::SeqCst)
        {
            if let Some(ws) = self.ws_server() {
                ws.broadcast_subtitle_event(SubtitleEvent {
                    kind: "speaking".to_string(),
                    speaking: false,
                    timestamp: Some(Utc::now()),
                    ..Default::default()
                });
            }
        }
        if clear_partial {
            let clear_ev = SubtitleEvent {
                kind: "clear".to_string(),
                timestamp: Some(Utc::now()),
                ..Default::default()
            };
            if let Some(ws) = self.ws_server() {
                ws.broadcast_subtitle_event(clear_ev.clone());
            }
            if let Some(f) = sub_fn {
                f(clear_ev);
            }
        }
        self.notify_subtitles_pause_state();
    }

    pub(crate) fn apply_obs_mute_target(&self, muted: bool) {
        self.inner.obs_mic_muted.store(muted, Ordering::SeqCst);
        self.inner
            .mic_manual_override
            .store(false, Ordering::SeqCst);
        self.apply_effective_mic_mute(muted);
    }

    fn fail_open_obs_mute(&self) {
        let prev_obs = self.inner.obs_mic_muted.swap(false, Ordering::SeqCst);
        if !self.is_mic_manual_override() {
            if self.is_mic_muted() {
                self.apply_effective_mic_mute(false);
                return;
            }
            if prev_obs {
                self.notify_mic_mute_state();
            }
            return;
        }
        let mut prev_ov = false;
        if !self.is_mic_muted() {
            prev_ov = self.inner.mic_manual_override.swap(false, Ordering::SeqCst);
        }
        if prev_obs || prev_ov {
            self.notify_mic_mute_state();
        }
    }

    pub(crate) fn sync_obs_mute_sync(&self, cfg: &Config) {
        self.sync_obs_mute_sync_force(cfg, false);
    }

    pub(crate) fn sync_obs_mute_sync_force(&self, cfg: &Config, force: bool) {
        let gen = self.inner.obs_mute_sync_gen.fetch_add(1, Ordering::SeqCst) + 1;
        if !cfg.effective_obs_mic_mute_sync_enabled() {
            self.inner.obs_mute_sync_mu.lock().clear();
            self.fail_open_obs_mute();
            return;
        }
        let input = cfg.effective_obs_mic_mute_sync_input();
        if input.is_empty() {
            self.inner.obs_mute_sync_mu.lock().clear();
            self.fail_open_obs_mute();
            return;
        }
        let Some(client) = self.obs_client() else {
            self.inner.obs_mute_sync_mu.lock().clear();
            self.fail_open_obs_mute();
            return;
        };
        if !client.is_connected() {
            self.inner.obs_mute_sync_mu.lock().clear();
            self.fail_open_obs_mute();
            return;
        }
        let key = input.to_lowercase();
        {
            let mut last = self.inner.obs_mute_sync_mu.lock();
            if !force && *last == key {
                return;
            }
            *last = key;
        }

        let s = self.clone();
        let input_c = input.clone();
        let query = async move {
            let res =
                tokio::time::timeout(Duration::from_secs(3), client.get_input_mute(&input_c)).await;
            if s.inner.obs_mute_sync_gen.load(Ordering::SeqCst) != gen {
                return;
            }
            match res {
                Ok(Ok(muted)) => s.apply_obs_mute_target(muted),
                _ => s.fail_open_obs_mute(),
            }
        };

        if Self::is_test_build() {
            run_sync(self.inner.rt_handle.as_ref(), query);
        } else if let Some(ref h) = self.inner.rt_handle {
            h.spawn(query);
        } else {
            std::thread::spawn(move || run_sync(None, query));
        }
    }

    pub(crate) fn handle_obs_status_for_voice_subtitles(&self, st: &ObsClientStatus) {
        if st.state == ObsConnState::Connected {
            let cfg = self.config();
            self.sync_obs_mute_sync_force(&cfg, true);
            return;
        }
        self.inner.obs_mute_sync_gen.fetch_add(1, Ordering::SeqCst);
        self.inner.obs_mute_sync_mu.lock().clear();
        self.fail_open_obs_mute();
    }

    pub(crate) fn handle_obs_event_for_voice_subtitles(&self, ev: &ObsEvent) {
        let cfg = self.config_snapshot();
        if !cfg.effective_obs_mic_mute_sync_enabled() {
            return;
        }
        let target = cfg.effective_obs_mic_mute_sync_input();
        if target.is_empty() {
            return;
        }
        let data = &ev.data;
        match ev.event_type.as_str() {
            "InputMuteStateChanged" => {
                let input_name = data.get("inputName").and_then(|v| v.as_str()).unwrap_or("");
                if !input_name.trim().eq_ignore_ascii_case(&target) {
                    return;
                }
                let muted = data
                    .get("inputMuted")
                    .and_then(|v| v.as_bool())
                    .unwrap_or(false);
                self.inner.obs_mute_sync_gen.fetch_add(1, Ordering::SeqCst);
                self.apply_obs_mute_target(muted);
            }
            "InputNameChanged" => {
                let old_name = data
                    .get("oldInputName")
                    .and_then(|v| v.as_str())
                    .unwrap_or("");
                let new_name = data
                    .get("inputName")
                    .and_then(|v| v.as_str())
                    .unwrap_or("")
                    .trim();
                if !new_name.is_empty()
                    && old_name.trim().eq_ignore_ascii_case(&target)
                    && !target.eq_ignore_ascii_case(new_name)
                {
                    *self.inner.obs_mute_sync_mu.lock() = new_name.to_lowercase();
                    let s = self.clone();
                    let expected_old = target.clone();
                    let next = new_name.to_string();
                    std::thread::spawn(move || {
                        let _ = s.update_config(|c| {
                            if c.effective_obs_mic_mute_sync_input()
                                .eq_ignore_ascii_case(&expected_old)
                            {
                                c.audio.obs_mic_mute_sync_input = next.clone();
                                c.voice_subtitles.obs_mute_sync_input.clear();
                            }
                        });
                    });
                }
            }
            "InputRemoved" => {
                let input_name = data.get("inputName").and_then(|v| v.as_str()).unwrap_or("");
                if input_name.trim().eq_ignore_ascii_case(&target) {
                    self.inner.obs_mute_sync_gen.fetch_add(1, Ordering::SeqCst);
                    self.fail_open_obs_mute();
                }
            }
            _ => {}
        }
    }

    pub fn snapshot_overlay_subtitles(&self) -> SubtitleOverlaySnapshot {
        let cfg = self.config_snapshot();
        let mut vs = cfg.voice_subtitles.clone();
        normalize_voice_subtitles_config(&mut vs);
        let partial_mode = vs.effective_partial_mode().to_string();
        let latest = {
            let stt = self.inner.stt_mu.lock();
            stt.latest_subtitle
                .as_ref()
                .filter(|s| partial_mode != SUBTITLE_PARTIAL_MODE_OFF || !s.is_partial)
                .cloned()
        };
        let custom_css = if vs.overlay_custom_css.is_empty() && vs.overlay_style_json.is_empty() {
            cfg.websocket.overlay_custom_css.clone()
        } else {
            vs.overlay_custom_css.clone()
        };
        SubtitleOverlaySnapshot {
            position: vs.overlay_position,
            align: vs.overlay_align,
            fade_seconds: vs.overlay_fade_seconds,
            scale: vs.overlay_scale,
            max_lines: vs.overlay_max_lines,
            partial_mode,
            target_languages: vs.target_languages,
            custom_css,
            style_json: vs.overlay_style_json,
            overlay_rev: String::new(),
            speaking: self.inner.stt_speaking.load(Ordering::SeqCst)
                && !self.is_voice_subtitles_paused(),
            latest,
        }
    }

    pub fn get_subtitles_overlay_style(&self) -> (String, String) {
        let cfg = self.config_snapshot();
        (
            cfg.voice_subtitles.overlay_custom_css.clone(),
            cfg.voice_subtitles.overlay_style_json.clone(),
        )
    }

    pub fn save_subtitles_overlay_style(
        &self,
        custom_css: &str,
        style_json: &str,
    ) -> Result<(), String> {
        let parsed_mode: Option<String> = if !style_json.trim().is_empty() {
            serde_json::from_str::<serde_json::Value>(style_json)
                .ok()
                .and_then(|v| {
                    v.get("subPartialMode")
                        .and_then(|m| m.as_str())
                        .map(|s| s.trim().to_string())
                        .filter(|s| !s.is_empty())
                })
        } else {
            None
        };
        let css = custom_css.to_string();
        let sj = style_json.to_string();
        self.update_config(|c| {
            c.voice_subtitles.overlay_custom_css = css;
            c.voice_subtitles.overlay_style_json = sj.clone();
            if sj.trim().is_empty() {
                c.voice_subtitles
                    .set_partial_mode(SUBTITLE_PARTIAL_MODE_ITALIC);
            } else if let Some(ref m) = parsed_mode {
                c.voice_subtitles.set_partial_mode(m);
            }
        })
    }

    pub fn clear_voice_subtitles(&self) {
        self.inner.stt_utt_gen.fetch_add(1, Ordering::SeqCst);
        self.clear_recent_stt_speech();
        self.seal_stt_log_coalescer(false);
        let (seg, sub_fn) = {
            let mut stt = self.inner.stt_mu.lock();
            stt.latest_subtitle = None;
            (stt.segmenter.clone(), stt.on_voice_subtitle.clone())
        };
        if let Some(s) = seg {
            s.reset();
        }
        self.inner.stt_speaking.store(false, Ordering::SeqCst);
        self.inner
            .stt_overlay_speaking
            .store(false, Ordering::SeqCst);
        self.inner.stt_transcribing.store(false, Ordering::SeqCst);
        self.notify_stt_status("");

        let clear_ev = SubtitleEvent {
            kind: "clear".to_string(),
            timestamp: Some(Utc::now()),
            ..Default::default()
        };
        if let Some(ws) = self.ws_server() {
            ws.broadcast_subtitle_event(clear_ev.clone());
        }
        if let Some(f) = sub_fn {
            f(clear_ev);
        }
    }

    pub(crate) fn handle_captured_mic_samples(&self, samples: &[f32]) {
        if samples.is_empty() || self.is_panicked() {
            return;
        }
        let cfg = self.config_snapshot();
        if !self.is_running() || !cfg.effective_voice_detection_enabled() {
            return;
        }
        if self.is_voice_subtitles_paused() && !cfg.effective_voice_commands_enabled() {
            return;
        }
        if let Some(seg) = self.inner.stt_mu.lock().segmenter.clone() {
            seg.feed_samples(samples);
        }
    }

    pub(crate) fn sync_voice_subtitles(&self, cfg: &Config) {
        if Self::is_test_build() {
            self.sync_voice_subtitles_sync(cfg);
        } else {
            let s = self.clone();
            let c = cfg.clone();
            std::thread::spawn(move || s.sync_voice_subtitles_sync(&c));
        }
    }

    pub(crate) fn sync_voice_subtitles_sync(&self, cfg: &Config) {
        let _sync_guard = self.inner.stt_sync_mu.lock();
        let mut vs = cfg.voice_subtitles.clone();
        normalize_voice_subtitles_config(&mut vs);

        if !self.is_running() || !cfg.effective_voice_detection_enabled() {
            self.stop_voice_subtitles_locked(true);
            return;
        }

        let base_dir = self.stt_model_dir();
        let (has_custom_eng, has_custom_any) = {
            let stt = self.inner.stt_mu.lock();
            (
                stt.engine_factory.is_some(),
                stt.engine_factory.is_some() || stt.seg_factory.is_some(),
            )
        };

        let rem_cli = self.remote_client();
        let use_remote_stt =
            cfg.effective_remote_stt_enabled() && rem_cli.is_some() && !has_custom_eng;

        let base_path = std::path::Path::new(&base_dir);
        if use_remote_stt {
            if !is_vad_installed(base_path) {
                self.stop_voice_subtitles_locked(false);
                self.notify_stt_status(
                    "Silero VAD model missing — download required for voice activity detection.",
                );
                return;
            }
        } else if !has_custom_any && !is_model_installed(base_path, &vs.model_family) {
            self.stop_voice_subtitles_locked(false);
            self.notify_stt_status(
                "Model not installed — click 'Download Model' to enable offline recognition.",
            );
            return;
        }

        let want_eng_key = format!(
            "{}|{}|{}|{}|remote={}|{}|fb={}",
            vs.model_family,
            base_dir,
            vs.num_threads,
            vs.compute_device,
            use_remote_stt,
            cfg.remote.endpoint_url.trim(),
            cfg.remote.fallback_to_local
        );
        let live_partials = vs.effective_live_partials();
        let want_seg_key = format!(
            "{}|{:.3}|{}|{}|{}|{}",
            base_dir,
            vs.vad_threshold,
            vs.min_silence_ms,
            vs.max_speech_seconds,
            live_partials,
            vs.partial_interval_ms
        );

        let (need_new_eng, need_new_seg, eng_factory, seg_factory) = {
            let mut stt = self.inner.stt_mu.lock();
            let need_eng = stt.engine.is_none() || stt.engine_key != want_eng_key;
            let need_seg = stt.segmenter.is_none() || stt.seg_key != want_seg_key;
            if stt.stop_tx.is_none() {
                let (utt_tx, utt_rx) = mpsc::sync_channel::<SttUtterance>(8);
                let (refine_tx, refine_rx) = mpsc::sync_channel::<SttRefineJob>(4);
                let (partial_tx, partial_rx) = mpsc::sync_channel::<Vec<f32>>(1);
                let (stop_tx, stop_rx) = watch::channel(false);
                stt.utt_tx = Some(utt_tx);
                stt.refine_tx = Some(refine_tx);
                stt.partial_tx = Some(partial_tx);
                stt.stop_tx = Some(stop_tx);
                let s = self.clone();
                let handle = std::thread::spawn(move || {
                    s.voice_subtitle_worker(utt_rx, refine_rx, partial_rx, stop_rx);
                });
                stt.worker_handles.push(handle);
            }
            (
                need_eng,
                need_seg,
                stt.engine_factory.clone(),
                stt.seg_factory.clone(),
            )
        };

        let mut new_eng: Option<Arc<dyn tc_stt::Engine>> = None;
        if need_new_eng {
            let res: Result<Arc<dyn tc_stt::Engine>, String> = if use_remote_stt {
                if let Some(ref cli) = rem_cli {
                    match tc_stt::RemoteEngine::new(cli.as_ref().clone(), &vs.model_family) {
                        Ok(rem_eng) => {
                            let fam = vs.model_family.clone();
                            let bdir = base_dir.clone();
                            let threads = vs.num_threads;
                            let use_gpu = vs.compute_device != "cpu";
                            let compute_dev = vs.compute_device.clone();
                            let f_opt = eng_factory.clone();
                            let local_factory: Option<tc_stt::LocalEngineFactoryFn> =
                                if let Some(f) = f_opt {
                                    Some(Arc::new(move || {
                                        f(&fam, &bdir, threads, use_gpu)
                                            .map_err(tc_stt::SttError::Other)
                                    }))
                                } else if !Self::is_test_build() {
                                    Some(Arc::new(move || {
                                        tc_stt::new_best_engine(
                                            &fam,
                                            std::path::Path::new(&bdir),
                                            threads,
                                            &compute_dev,
                                        )
                                    }))
                                } else {
                                    None
                                };
                            match tc_stt::FailoverEngine::new(tc_stt::FailoverConfig {
                                remote: Arc::new(rem_eng),
                                fallback_to_local: cfg.remote.fallback_to_local,
                                local_ready_check: Some(Arc::new({
                                    let bdir_c = base_dir.clone();
                                    let fam_c = vs.model_family.clone();
                                    move || {
                                        is_model_installed(std::path::Path::new(&bdir_c), &fam_c)
                                    }
                                })),
                                local_factory,
                                fallback_unload_grace: Duration::from_secs(30),
                                on_mode_change: None,
                            }) {
                                Ok(fe) => Ok(fe as Arc<dyn tc_stt::Engine>),
                                Err(e) => Err(e.to_string()),
                            }
                        }
                        Err(e) => Err(e.to_string()),
                    }
                } else {
                    Err("remote STT client unavailable".to_string())
                }
            } else if let Some(ref f) = eng_factory {
                f(
                    &vs.model_family,
                    &base_dir,
                    vs.num_threads,
                    vs.compute_device != "cpu",
                )
            } else if !Self::is_test_build() {
                tc_stt::new_best_engine(
                    &vs.model_family,
                    std::path::Path::new(&base_dir),
                    vs.num_threads,
                    &vs.compute_device,
                )
                .map_err(|e| e.to_string())
            } else {
                Err("no local STT engine factory configured".to_string())
            };
            match res {
                Ok(e) => {
                    new_eng = Some(e);
                    self.inner.stt_last_decode_ms.store(0, Ordering::SeqCst);
                }
                Err(err) => {
                    self.notify_stt_status(&format!("STT model load failed: {err}"));
                    return;
                }
            }
        }

        let mut new_seg = None;
        if need_new_seg {
            let w_st = self.downgrade();
            let w_seg = self.downgrade();
            let w_par = self.downgrade();
            let seg_cfg = SegmenterConfig {
                vad_model_path: vad_model_path(base_path).to_string_lossy().into_owned(),
                sample_rate: DEFAULT_SAMPLE_RATE,
                threshold: vs.vad_threshold,
                min_silence_ms: vs.min_silence_ms,
                min_speech_ms: DEFAULT_MIN_SPEECH_MS,
                pre_roll_ms: DEFAULT_PRE_ROLL_MS,
                max_speech_seconds: vs.max_speech_seconds,
                num_threads: 1,
                partial_interval_ms: if live_partials {
                    vs.partial_interval_ms
                } else {
                    0
                },
                on_speech_state: Some(Arc::new(move |speaking: bool| {
                    if let Some(s) = Session::from_weak(&w_st) {
                        s.handle_stt_speech_state(speaking);
                    }
                })),
                on_segment: Some(Arc::new(move |samples: Vec<f32>| {
                    if let Some(s) = Session::from_weak(&w_seg) {
                        s.enqueue_utterance_samples(samples);
                    }
                })),
                on_partial: live_partials.then(|| {
                    Arc::new(move |samples: Vec<f32>| {
                        if let Some(s) = Session::from_weak(&w_par) {
                            s.enqueue_partial_samples(samples);
                        }
                    }) as Arc<dyn Fn(Vec<f32>) + Send + Sync>
                }),
            };
            let res = if let Some(ref f) = seg_factory {
                f(seg_cfg)
            } else if !Self::is_test_build() {
                tc_stt::SherpaSegmenter::new(seg_cfg)
                    .map(|s| Arc::new(s) as Arc<dyn tc_stt::Segmenter>)
                    .map_err(|e| e.to_string())
            } else {
                Err("no local VAD segmenter factory configured".to_string())
            };
            match res {
                Ok(seg) => new_seg = Some(seg),
                Err(err) => {
                    if let Some(e) = new_eng {
                        let _ = e.close();
                    }
                    self.notify_stt_status(&format!("VAD init failed: {err}"));
                    return;
                }
            }
        }

        let (old_eng, old_seg, clear_partial, sub_fn) = {
            let mut stt = self.inner.stt_mu.lock();
            let old_eng = if let Some(e) = new_eng {
                stt.engine_key = want_eng_key;
                stt.engine.replace(e)
            } else {
                None
            };
            if let Some(ref e) = stt.engine {
                e.set_idle_timeout(Duration::from_secs(
                    (vs.idle_unload_minutes.max(0) as u64) * 60,
                ));
            }
            let old_seg = if let Some(seg) = new_seg {
                stt.seg_key = want_seg_key;
                stt.segmenter.replace(seg)
            } else {
                None
            };
            let clear_partial =
                if !live_partials && stt.latest_subtitle.as_ref().is_some_and(|s| s.is_partial) {
                    stt.latest_subtitle = None;
                    true
                } else {
                    false
                };
            (
                old_eng,
                old_seg,
                clear_partial,
                stt.on_voice_subtitle.clone(),
            )
        };

        if clear_partial {
            let clear_ev = SubtitleEvent {
                kind: "clear".to_string(),
                timestamp: Some(Utc::now()),
                ..Default::default()
            };
            if let Some(ws) = self.ws_server() {
                ws.broadcast_subtitle_event(clear_ev.clone());
            }
            if let Some(f) = sub_fn {
                f(clear_ev);
            }
        }
        if let Some(seg) = old_seg {
            std::thread::spawn(move || {
                let _ = seg.close();
            });
        }
        if let Some(eng) = old_eng {
            std::thread::spawn(move || {
                let _ = eng.close();
            });
        }
        self.notify_stt_status("");
    }

    pub(crate) fn stop_voice_subtitles(&self) {
        let _sync_guard = self.inner.stt_sync_mu.lock();
        self.stop_voice_subtitles_locked(true);
    }

    fn stop_voice_subtitles_locked(&self, broadcast_clear: bool) {
        self.inner.stt_utt_gen.fetch_add(1, Ordering::SeqCst);
        self.clear_recent_stt_speech();
        self.seal_stt_log_coalescer(false);

        let (stop_tx, handles, seg, eng, had_subtitle, sub_fn) = {
            let mut stt = self.inner.stt_mu.lock();
            stt.utt_tx = None;
            stt.refine_tx = None;
            stt.partial_tx = None;
            stt.seg_key.clear();
            stt.engine_key.clear();
            let had_sub = stt.latest_subtitle.take().is_some();
            (
                stt.stop_tx.take(),
                std::mem::take(&mut stt.worker_handles),
                stt.segmenter.take(),
                stt.engine.take(),
                had_sub,
                stt.on_voice_subtitle.clone(),
            )
        };

        if let Some(tx) = stop_tx {
            let _ = tx.send(true);
        }
        // Close STT engine BEFORE joining worker threads so any in-flight Transcribe() unblocks.
        if let Some(e) = eng {
            let _ = e.close();
        }
        for h in handles {
            let _ = h.join();
        }
        if let Some(s) = seg {
            let _ = s.close();
        }

        let was_speaking = self.inner.stt_speaking.swap(false, Ordering::SeqCst);
        let was_overlay_speaking = self
            .inner
            .stt_overlay_speaking
            .swap(false, Ordering::SeqCst);
        self.inner.stt_transcribing.store(false, Ordering::SeqCst);
        self.notify_stt_status("");

        if broadcast_clear && (had_subtitle || was_speaking || was_overlay_speaking) {
            let clear_ev = SubtitleEvent {
                kind: "clear".to_string(),
                timestamp: Some(Utc::now()),
                ..Default::default()
            };
            if let Some(ws) = self.ws_server() {
                ws.broadcast_subtitle_event(clear_ev.clone());
            }
            if let Some(f) = sub_fn {
                f(clear_ev);
            }
        }
    }

    fn handle_stt_speech_state(&self, mut speaking: bool) {
        if self.is_panicked() {
            speaking = false;
        }
        self.inner.stt_speaking.store(speaking, Ordering::SeqCst);
        self.notify_stt_status("");

        let overlay_speaking = speaking && !self.is_voice_subtitles_paused();
        let prev = self
            .inner
            .stt_overlay_speaking
            .swap(overlay_speaking, Ordering::SeqCst);
        if prev != overlay_speaking {
            if let Some(ws) = self.ws_server() {
                ws.broadcast_subtitle_event(SubtitleEvent {
                    kind: "speaking".to_string(),
                    speaking: overlay_speaking,
                    timestamp: Some(Utc::now()),
                    ..Default::default()
                });
            }
        }
    }

    fn enqueue_utterance_samples(&self, samples: Vec<f32>) {
        if samples.is_empty() || self.is_panicked() {
            return;
        }
        let tx = self.inner.stt_mu.lock().utt_tx.clone();
        if let Some(tx) = tx {
            let utt = SttUtterance {
                samples,
                captured_at: self.now_stt(),
            };
            if tx.try_send(utt).is_ok() {
                self.inner
                    .stt_mu
                    .lock()
                    .utt_depth
                    .fetch_add(1, Ordering::SeqCst);
            }
        }
    }

    fn enqueue_partial_samples(&self, samples: Vec<f32>) {
        if samples.is_empty() || self.is_panicked() {
            return;
        }
        let tx = self.inner.stt_mu.lock().partial_tx.clone();
        if let Some(tx) = tx {
            let _ = tx.try_send(samples);
        }
    }

    pub(crate) fn now_stt(&self) -> DateTime<Utc> {
        let f = self.inner.stt_mu.lock().now_func.clone();
        f.map(|cb| cb()).unwrap_or_else(Utc::now)
    }

    fn is_stt_speech_busy(&self) -> bool {
        self.inner.stt_speaking.load(Ordering::SeqCst)
            || self.inner.stt_transcribing.load(Ordering::SeqCst)
            || self.inner.stt_mu.lock().utt_depth.load(Ordering::SeqCst) > 0
    }

    pub(crate) fn ensure_stt_log_coalescer(&self) -> SttLogCoalescer {
        let mut stt = self.inner.stt_mu.lock();
        if let Some(ref c) = stt.log_coalescer {
            return c.clone();
        }
        let w_busy = self.downgrade();
        let w_enq = self.downgrade();
        let c = SttLogCoalescer::new(
            Some(Arc::new(move || {
                Session::from_weak(&w_busy).is_some_and(|s| s.is_stt_speech_busy())
            })),
            Some(Arc::new(move |job| {
                if let Some(s) = Session::from_weak(&w_enq) {
                    s.enqueue_stt_refine_job(job);
                }
            })),
        );
        stt.log_coalescer = Some(c.clone());
        c
    }

    pub(crate) fn seal_stt_log_coalescer(&self, enqueue_refine: bool) {
        let c = self.inner.stt_mu.lock().log_coalescer.clone();
        if let Some(coalescer) = c {
            coalescer.seal(enqueue_refine);
        }
    }

    fn enqueue_stt_refine_job(&self, job: SttRefineJob) {
        if job.samples.is_empty()
            || job.entry_id.is_empty()
            || self.is_panicked()
            || self.is_closed()
        {
            return;
        }
        let tx = self.inner.stt_mu.lock().refine_tx.clone();
        if let Some(tx) = tx {
            let _ = tx.try_send(job);
        }
    }

    fn voice_subtitle_worker(
        &self,
        utt_rx: mpsc::Receiver<SttUtterance>,
        refine_rx: mpsc::Receiver<SttRefineJob>,
        partial_rx: mpsc::Receiver<Vec<f32>>,
        stop_rx: watch::Receiver<bool>,
    ) {
        let mut active_utt_id = String::new();
        let mut active_gen = 0u64;
        let mut last_partial_at: Option<Instant> = None;
        let mut stab = PartialStabilizer::new();

        let utt_depth = Arc::clone(&self.inner.stt_mu.lock().utt_depth);

        let handle_final = |utt: SttUtterance,
                            active_utt_id: &mut String,
                            active_gen: u64,
                            last_partial_at: &mut Option<Instant>,
                            stab: &mut PartialStabilizer| {
            // Drain any stale partial.
            while partial_rx.try_recv().is_ok() {}
            if !utt.samples.is_empty() && !self.is_panicked() {
                if self.inner.stt_utt_gen.load(Ordering::SeqCst) != active_gen {
                    active_utt_id.clear();
                }
                self.process_utterance_samples_at(&utt.samples, active_utt_id, utt.captured_at);
            }
            active_utt_id.clear();
            *last_partial_at = None;
            stab.reset();
        };

        loop {
            if *stop_rx.borrow() {
                return;
            }
            // 1. Prioritize finalized utterances.
            if let Ok(utt) = utt_rx.try_recv() {
                utt_depth.fetch_sub(1, Ordering::SeqCst);
                handle_final(
                    utt,
                    &mut active_utt_id,
                    active_gen,
                    &mut last_partial_at,
                    &mut stab,
                );
                continue;
            }
            // 2. Process quiet refinement jobs.
            if let Ok(job) = refine_rx.try_recv() {
                self.process_stt_refine_job(job, &utt_depth, &stop_rx);
                continue;
            }
            // 3. Process latest interim partial.
            if let Ok(samples) = partial_rx.try_recv() {
                if !samples.is_empty() && !self.is_panicked() && !self.is_voice_subtitles_paused() {
                    let cfg = self.config_snapshot();
                    if cfg.effective_voice_subtitles_enabled()
                        && cfg.voice_subtitles.effective_live_partials()
                    {
                        let mut vs = cfg.voice_subtitles.clone();
                        normalize_voice_subtitles_config(&mut vs);
                        let mut min_wait =
                            Duration::from_millis(vs.partial_interval_ms.max(0) as u64);
                        let last_ms = self.inner.stt_last_decode_ms.load(Ordering::SeqCst);
                        if last_ms > 0 {
                            let adaptive = Duration::from_millis((last_ms * 2) as u64);
                            if adaptive > min_wait {
                                min_wait = adaptive;
                            }
                        }
                        let ok_wait = last_partial_at.is_none_or(|t| t.elapsed() >= min_wait);
                        if ok_wait {
                            let cur_gen = self.inner.stt_utt_gen.load(Ordering::SeqCst);
                            if active_utt_id.is_empty() || active_gen != cur_gen {
                                let seq = self.inner.stt_seq.fetch_add(1, Ordering::SeqCst) + 1;
                                active_utt_id = format!(
                                    "sub-{}-{seq}",
                                    Utc::now().timestamp_nanos_opt().unwrap_or(0)
                                );
                                active_gen = cur_gen;
                                stab.reset();
                            }
                            last_partial_at = Some(Instant::now());
                            self.process_partial_samples(
                                &samples,
                                &active_utt_id,
                                active_gen,
                                &utt_depth,
                                &mut stab,
                            );
                        }
                    }
                }
                continue;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
    }

    pub fn play_wake_word_chime(&self) -> Result<(), String> {
        if self.is_panicked() {
            return Ok(());
        }
        let Some(p) = self.player() else {
            return Ok(());
        };
        let samples = synthesize_earcon(EarconKind::WakeWord, ALERT_SAMPLE_RATE);
        p.as_player()
            .play(&samples, ALERT_SAMPLE_RATE)
            .map_err(|e| e.to_string())
    }

    pub(crate) fn process_partial_samples(
        &self,
        samples: &[f32],
        utt_id: &str,
        gen: u64,
        utt_depth: &AtomicU64,
        stab: &mut PartialStabilizer,
    ) {
        let cfg = self.config_snapshot();
        if !cfg.effective_voice_detection_enabled()
            || !cfg.effective_voice_subtitles_enabled()
            || !cfg.voice_subtitles.effective_live_partials()
            || self.is_voice_subtitles_paused()
        {
            return;
        }
        let mut vs = cfg.voice_subtitles.clone();
        normalize_voice_subtitles_config(&mut vs);
        let Some(eng) = self.inner.stt_mu.lock().engine.clone() else {
            return;
        };

        self.inner.stt_transcribing.store(true, Ordering::SeqCst);
        self.notify_stt_status("");

        let (prompt, glossary) = self.build_stt_prompt(&cfg, false);
        let samples_owned = samples.to_vec();
        let spoken_langs = vs.spoken_languages.clone();
        let res = run_sync(self.inner.rt_handle.as_ref(), async move {
            eng.transcribe_with_options(
                &samples_owned,
                DEFAULT_SAMPLE_RATE,
                &spoken_langs,
                &TranscribeOptions { prompt },
            )
            .await
        });
        self.inner.stt_transcribing.store(false, Ordering::SeqCst);
        let Ok(tr) = res else {
            self.notify_stt_status("");
            return;
        };
        if !tr.latency.is_zero() {
            self.inner
                .stt_last_decode_ms
                .store(tr.latency.as_millis() as i64, Ordering::SeqCst);
        }

        let mut trimmed = tr.text.trim().to_string();
        if trimmed.is_empty()
            || is_prompt_echo(&trimmed, &glossary)
            || self.is_panicked()
            || self.is_voice_subtitles_paused()
            || self.inner.stt_utt_gen.load(Ordering::SeqCst) != gen
            || utt_depth.load(Ordering::SeqCst) > 0
        {
            self.notify_stt_status("");
            return;
        }
        let aliases = effective_vocabulary_aliases(
            &cfg.voice_subtitles.vocabulary_terms,
            &cfg.voice_subtitles.vocabulary_aliases,
        );
        let aliased = apply_vocabulary_aliases(&trimmed, &aliases);
        if aliased != trimmed && is_prompt_echo(&aliased, &glossary) {
            self.notify_stt_status("");
            return;
        }
        trimmed = aliased;
        if stab.is_stub_regression(&trimmed) {
            self.notify_stt_status("");
            return;
        }
        let (confirmed, provisional) = stab.split(&trimmed);
        if cfg.voice_subtitles.effective_partial_mode() == SUBTITLE_PARTIAL_MODE_CONFIRMED
            && confirmed.trim().is_empty()
        {
            self.notify_stt_status("");
            return;
        }

        let lang = if !tr.detected_lang.trim().is_empty() {
            tr.detected_lang.as_str()
        } else {
            cfg.voice_subtitles
                .spoken_languages
                .first()
                .map(|s| s.as_str())
                .unwrap_or("en")
        };
        let norm_lang = {
            let n = normalize_lang_code(lang);
            if n.is_empty() {
                "en".to_string()
            } else {
                n
            }
        };

        let ev = SubtitleEvent {
            kind: "subtitle".to_string(),
            id: utt_id.to_string(),
            is_partial: true,
            timestamp: Some(Utc::now()),
            source_lang: norm_lang.clone(),
            original_text: trimmed.clone(),
            lines: vec![SubtitleLine {
                lang: norm_lang.clone(),
                label: language_badge(&norm_lang),
                text: trimmed,
                confirmed_text: confirmed,
                provisional_text: provisional,
                is_original: true,
            }],
            speaking: false,
        };

        let sub_fn = {
            let mut stt = self.inner.stt_mu.lock();
            stt.latest_subtitle = Some(ev.clone());
            stt.on_voice_subtitle.clone()
        };
        if let Some(ws) = self.ws_server() {
            ws.broadcast_subtitle_event(ev.clone());
        }
        if let Some(f) = sub_fn {
            f(ev);
        }
        self.notify_stt_status("");
    }

    pub(crate) fn finalize_or_clear_orphaned_partial(&self, utt_id: &str) {
        if utt_id.trim().is_empty() {
            return;
        }
        let matched = {
            let stt = self.inner.stt_mu.lock();
            stt.latest_subtitle
                .as_ref()
                .filter(|s| s.is_partial && s.id == utt_id)
                .map(|s| (s.original_text.trim().to_string(), s.source_lang.clone()))
        };
        let Some((orig_text, src_lang)) = matched else {
            return;
        };
        let cfg = self.config_snapshot();
        if !orig_text.is_empty()
            && cfg.effective_voice_subtitles_enabled()
            && !self.is_voice_subtitles_paused()
            && !self.is_panicked()
        {
            let s = self.clone();
            let uid = utt_id.to_string();
            let res = run_sync(self.inner.rt_handle.as_ref(), async move {
                s.process_voice_subtitle_text_with_id(&orig_text, &src_lang, &uid)
                    .await
            });
            if res.is_ok() {
                return;
            }
        }
        let sub_fn = {
            let mut stt = self.inner.stt_mu.lock();
            if stt
                .latest_subtitle
                .as_ref()
                .is_some_and(|s| s.is_partial && s.id == utt_id)
            {
                stt.latest_subtitle = None;
                stt.on_voice_subtitle.clone()
            } else {
                None
            }
        };
        if sub_fn.is_some() {
            let clear_ev = SubtitleEvent {
                kind: "clear".to_string(),
                timestamp: Some(Utc::now()),
                ..Default::default()
            };
            if let Some(ws) = self.ws_server() {
                ws.broadcast_subtitle_event(clear_ev.clone());
            }
            if let Some(f) = sub_fn {
                f(clear_ev);
            }
        }
    }

    #[allow(dead_code)]
    pub(crate) fn process_utterance_samples_with_id(&self, samples: &[f32], utt_id: &str) {
        self.process_utterance_samples_at(samples, utt_id, self.now_stt());
    }

    pub(crate) fn process_utterance_samples_at(
        &self,
        samples: &[f32],
        utt_id: &str,
        captured_at: DateTime<Utc>,
    ) {
        let cfg = self.config_snapshot();
        if !cfg.effective_voice_detection_enabled() {
            return;
        }
        let mut vs = cfg.voice_subtitles.clone();
        normalize_voice_subtitles_config(&mut vs);

        let (eng, has_custom_clock) = {
            let stt = self.inner.stt_mu.lock();
            (stt.engine.clone(), stt.now_func.is_some())
        };
        let Some(eng) = eng else {
            return;
        };

        self.inner.stt_transcribing.store(true, Ordering::SeqCst);
        self.notify_stt_status("");
        let mic_muted = self.is_mic_muted();

        let (prompt, glossary) = self.build_stt_prompt(&cfg, true);
        let samples_owned = samples.to_vec();
        let spoken_langs = vs.spoken_languages.clone();
        let tr_res = run_sync(self.inner.rt_handle.as_ref(), async move {
            eng.transcribe_with_options(
                &samples_owned,
                DEFAULT_SAMPLE_RATE,
                &spoken_langs,
                &TranscribeOptions { prompt },
            )
            .await
        });
        let mut tr = match tr_res {
            Ok(t) => t,
            Err(err) => {
                self.finalize_or_clear_orphaned_partial(utt_id);
                self.inner.stt_transcribing.store(false, Ordering::SeqCst);
                self.notify_stt_status(&format!("Transcription error: {err}"));
                return;
            }
        };
        if !tr.latency.is_zero() {
            self.inner
                .stt_last_decode_ms
                .store(tr.latency.as_millis() as i64, Ordering::SeqCst);
        }

        let trimmed_text = tr.text.trim().to_string();
        let aliases = effective_vocabulary_aliases(
            &cfg.voice_subtitles.vocabulary_terms,
            &cfg.voice_subtitles.vocabulary_aliases,
        );
        let aliased_text = if trimmed_text.is_empty() {
            String::new()
        } else {
            apply_vocabulary_aliases(&trimmed_text, &aliases)
        };
        if trimmed_text.is_empty()
            || is_prompt_echo(&trimmed_text, &glossary)
            || (aliased_text != trimmed_text && is_prompt_echo(&aliased_text, &glossary))
            || self.is_panicked()
        {
            if !self.is_panicked() {
                self.clear_recent_stt_speech();
                self.finalize_or_clear_orphaned_partial(utt_id);
            }
            self.inner.stt_transcribing.store(false, Ordering::SeqCst);
            self.notify_stt_status("");
            return;
        }
        tr.text = aliased_text;
        self.record_recent_stt_speech(&tr.text, self.now_stt());

        let mut eval = if cfg.effective_voice_commands_enabled() {
            if let Some(bot) = self.bot_engine() {
                let mut e = bot.on_voice_transcript(&tr.text);
                if has_custom_clock {
                    e.timestamp = self.now_stt();
                }
                e
            } else {
                VoiceTranscriptEvent {
                    timestamp: self.now_stt(),
                    raw_text: tr.text.trim().to_string(),
                    normalized: normalize_voice_text(&tr.text),
                    detected_lang: String::new(),
                    decode_ms: 0,
                    wake_word: String::new(),
                    wake_state: String::new(),
                    effective: String::new(),
                    matches: Vec::new(),
                    note: "Voice commands off — transcript only".to_string(),
                }
            }
        } else {
            VoiceTranscriptEvent {
                timestamp: self.now_stt(),
                raw_text: tr.text.trim().to_string(),
                normalized: normalize_voice_text(&tr.text),
                detected_lang: String::new(),
                decode_ms: 0,
                wake_word: String::new(),
                wake_state: String::new(),
                effective: String::new(),
                matches: Vec::new(),
                note: "Voice commands off — transcript only".to_string(),
            }
        };
        eval.detected_lang = tr.detected_lang.clone();
        if !tr.latency.is_zero() {
            eval.decode_ms = tr.latency.as_millis() as i64;
        }
        self.record_and_notify_voice_transcript(eval.clone());

        let stt_ts = if eval.timestamp.timestamp_nanos_opt().unwrap_or(0) != 0 {
            eval.timestamp
        } else {
            captured_at
        };
        let seq = self.inner.stt_seq.fetch_add(1, Ordering::SeqCst) + 1;
        let stt_event_id = format!("stt-{}-{seq}", stt_ts.timestamp_nanos_opt().unwrap_or(0));
        let session_id = self.active_session_id();
        let allow_persist = self.is_stream_live() || cfg.logging.log_stt_when_offline;
        let fired_names = collect_fired_voice_commands(&eval);

        if !mic_muted && allow_persist {
            if let Some(pm) = self.plugin_manager() {
                let raw = eval.raw_text.trim();
                if !raw.is_empty() && (eval.wake_state != "armed" || !fired_names.is_empty()) {
                    pm.dispatch_voice_transcript(ProtoVoiceTranscriptEvent {
                        id: stt_event_id.clone(),
                        text: raw.to_string(),
                        normalized_text: eval.normalized.clone(),
                        detected_lang: normalize_lang_code(&eval.detected_lang),
                        decode_ms: eval.decode_ms,
                        timestamp_unix_ms: stt_ts.timestamp_millis(),
                        stream_session_id: session_id,
                        wake_state: eval.wake_state.clone(),
                        fired_commands: fired_names.clone(),
                    });
                }
            }
        }

        if cfg.voice_detection.effective_wake_sound_enabled() {
            let wake_fired =
                eval.wake_state == "same_utterance" && eval.matches.iter().any(|m| m.fired);
            if eval.wake_state == "armed" || wake_fired {
                let s = self.clone();
                std::thread::spawn(move || {
                    let _ = s.play_wake_word_chime();
                });
            }
        }

        if !cfg.effective_voice_subtitles_enabled() || self.is_voice_subtitles_paused() {
            self.record_stt_event_log(
                &cfg,
                eval,
                SubtitleEvent::default(),
                mic_muted,
                &stt_event_id,
                session_id,
                samples,
                tr.audio_duration,
                captured_at,
                &cfg.voice_subtitles.spoken_languages,
                false,
            );
            self.inner.stt_transcribing.store(false, Ordering::SeqCst);
            self.notify_stt_status("");
            return;
        }

        let s_sub = self.clone();
        let text_c = tr.text.clone();
        let lang_c = tr.detected_lang.clone();
        let uid_c = utt_id.to_string();
        let sub_res = run_sync(self.inner.rt_handle.as_ref(), async move {
            s_sub
                .process_voice_subtitle_text_with_id(&text_c, &lang_c, &uid_c)
                .await
        });
        let (sub_ev, tr_err) = match sub_res {
            Ok(ev) => (ev, None),
            Err(e) => (SubtitleEvent::default(), Some(e)),
        };
        self.record_stt_event_log(
            &cfg,
            eval,
            sub_ev,
            mic_muted,
            &stt_event_id,
            session_id,
            samples,
            tr.audio_duration,
            captured_at,
            &cfg.voice_subtitles.spoken_languages,
            true,
        );
        self.inner.stt_transcribing.store(false, Ordering::SeqCst);
        if let Some(e) = tr_err {
            self.notify_stt_status(&format!("Subtitle translation warning: {e}"));
        } else {
            self.notify_stt_status("");
        }
    }

    #[allow(clippy::too_many_arguments)]
    pub(crate) fn record_stt_event_log(
        &self,
        cfg: &Config,
        eval: VoiceTranscriptEvent,
        sub_ev: SubtitleEvent,
        mic_muted: bool,
        event_id: &str,
        session_id: i64,
        samples: &[f32],
        audio_dur: Duration,
        captured_at: DateTime<Utc>,
        spoken_langs: &[String],
        has_translation: bool,
    ) {
        if !cfg.logging.enabled
            || !cfg.logging.effective_log_stt()
            || eval.raw_text.trim().is_empty()
            || mic_muted
        {
            return;
        }
        if !self.is_stream_live() && !cfg.logging.log_stt_when_offline {
            return;
        }
        let Some(elog) = self.event_logger() else {
            return;
        };
        if !elog.is_enabled() {
            return;
        }
        let fired_names = collect_fired_voice_commands(&eval);
        if fired_names.is_empty() && eval.wake_state == "armed" {
            return;
        }
        let ev_id = if event_id.trim().is_empty() {
            let seq = self.inner.stt_seq.fetch_add(1, Ordering::SeqCst) + 1;
            format!(
                "stt-{}-{seq}",
                self.now_stt().timestamp_nanos_opt().unwrap_or(0)
            )
        } else {
            event_id.to_string()
        };
        let c = self.ensure_stt_log_coalescer();
        c.record(SttLogRecordParams {
            elog: &elog,
            event_id: ev_id,
            session_id,
            eval,
            sub_ev,
            samples: samples.to_vec(),
            audio_dur,
            captured_at,
            spoken_langs: spoken_langs.to_vec(),
            has_translation,
            fired_names,
        });
    }

    fn process_stt_refine_job(
        &self,
        job: SttRefineJob,
        utt_depth: &AtomicU64,
        stop_rx: &watch::Receiver<bool>,
    ) {
        if job.samples.is_empty()
            || job.entry_id.is_empty()
            || self.is_panicked()
            || self.is_closed()
            || *stop_rx.borrow()
        {
            return;
        }
        if utt_depth.load(Ordering::SeqCst) > 0 {
            self.enqueue_stt_refine_job(job);
            return;
        }
        let cfg = self.config_snapshot();
        if !cfg.effective_voice_detection_enabled()
            || !cfg.logging.enabled
            || !cfg.logging.effective_log_stt()
        {
            return;
        }
        if self.inner.stt_last_decode_ms.load(Ordering::SeqCst) > STT_LOG_REFINE_MAX_DECODE_MS {
            return;
        }
        let Some(elog) = self.event_logger() else {
            return;
        };
        if !elog.is_enabled() {
            return;
        }
        let c = self.ensure_stt_log_coalescer();
        if c.db_epoch() != job.db_epoch {
            return;
        }
        let Some(eng) = self.inner.stt_mu.lock().engine.clone() else {
            return;
        };

        let (prompt, glossary) = self.build_stt_prompt(&cfg, false);
        let samples_c = job.samples.clone();
        let langs_c = job.spoken_langs.clone();
        let tr_res = run_sync(self.inner.rt_handle.as_ref(), async move {
            eng.transcribe_with_options(
                &samples_c,
                DEFAULT_SAMPLE_RATE,
                &langs_c,
                &TranscribeOptions { prompt },
            )
            .await
        });
        let Ok(tr) = tr_res else {
            return;
        };
        if self.is_panicked() || self.is_closed() || *stop_rx.borrow() {
            return;
        }
        let mut refined_text = tr.text.trim().to_string();
        if refined_text.is_empty() || is_prompt_echo(&refined_text, &glossary) {
            return;
        }
        let aliases = effective_vocabulary_aliases(
            &cfg.voice_subtitles.vocabulary_terms,
            &cfg.voice_subtitles.vocabulary_aliases,
        );
        let aliased = apply_vocabulary_aliases(&refined_text, &aliases);
        if aliased != refined_text && is_prompt_echo(&aliased, &glossary) {
            return;
        }
        refined_text = aliased;

        let fallback_runes = job.fallback_raw_text.trim().chars().count();
        let refined_runes = refined_text.chars().count();
        if fallback_runes >= 20 && refined_runes * 100 < fallback_runes * 35 {
            return;
        }

        let source_lang = {
            let l = normalize_lang_code(&tr.detected_lang);
            if l.is_empty() {
                job.fallback_lang.clone()
            } else {
                l
            }
        };
        let decode_ms = if !tr.latency.is_zero() {
            tr.latency.as_millis() as i64
        } else {
            job.total_decode_ms
        };
        let detail =
            format_stt_outcome_detail(&source_lang, decode_ms, &[], job.fragment_count, true);
        let updated_at = self.now_stt();

        let commit = |translated_text: String| {
            if self.is_panicked() || self.is_closed() || *stop_rx.borrow() {
                return;
            }
            let latest_cfg = self.config_snapshot();
            if !latest_cfg.logging.enabled || !latest_cfg.logging.effective_log_stt() {
                return;
            }
            let _db_guard = c.lock_db();
            let same_elog = self.event_logger().is_some_and(|e| Arc::ptr_eq(&e, &elog));
            if !same_elog || c.db_epoch() != job.db_epoch {
                return;
            }
            let _ = elog.update_content(
                &job.entry_id,
                &ContentUpdate {
                    raw_text: refined_text.clone(),
                    translated_text,
                    source_lang: source_lang.clone(),
                    outcome_detail: detail.clone(),
                    updated_at: Some(updated_at),
                },
            );
        };

        if !job.has_translation {
            commit(job.fallback_translated_text);
            return;
        }

        let s = self.clone();
        let cfg_snap = (*cfg).clone();
        let refined_c = refined_text.clone();
        let src_c = source_lang.clone();
        let tr_lines = run_sync(self.inner.rt_handle.as_ref(), async move {
            tokio::time::timeout(
                Duration::from_secs(15),
                s.translate_stt_sub_lines(&cfg_snap, &refined_c, &src_c),
            )
            .await
        });
        let mut translated = job.fallback_translated_text.clone();
        if let Ok(Ok(lines)) = tr_lines {
            let ext = extract_stt_trans_lines(
                &SubtitleEvent {
                    lines,
                    ..Default::default()
                },
                &refined_text,
            );
            if !ext.is_empty() {
                translated = format_stt_trans_lines(&ext);
            }
        }
        commit(translated);
    }

    pub fn compact_historical_stt_logs(&self, dry_run: bool) -> Result<SttCompactResult, String> {
        self.compact_historical_stt_logs_up_to(dry_run, 0)
    }

    pub fn compact_historical_stt_logs_up_to(
        &self,
        dry_run: bool,
        max_created_at_ms: i64,
    ) -> Result<SttCompactResult, String> {
        let elog = self
            .event_logger()
            .ok_or_else(|| "event log unavailable".to_string())?;
        if dry_run {
            return elog
                .compact_historical_stt_up_to(true, max_created_at_ms)
                .map_err(|e| e.to_string());
        }
        let res = self
            .ensure_stt_log_coalescer()
            .seal_and_run(|| elog.compact_historical_stt_up_to(false, max_created_at_ms))
            .map_err(|e| e.to_string())?;
        if res.rows_removed > 0 {
            if let Some(ws) = self.ws_server() {
                ws.broadcast_overlay_reload();
            }
        }
        Ok(res)
    }

    pub fn is_stt_logs_compacted(&self) -> bool {
        self.event_logger().is_some_and(|e| e.is_stt_compacted())
    }

    pub fn mark_stt_logs_compacted(&self) -> Result<(), String> {
        let elog = self
            .event_logger()
            .ok_or_else(|| "event log unavailable".to_string())?;
        elog.mark_stt_compacted().map_err(|e| e.to_string())
    }

    pub(crate) async fn translate_stt_sub_lines(
        &self,
        cfg: &Config,
        text: &str,
        detected_lang: &str,
    ) -> Result<Vec<SubtitleLine>, String> {
        let trimmed = text.trim();
        if trimmed.is_empty() {
            return Err("subtitle text cannot be empty".to_string());
        }
        let mut vs = cfg.voice_subtitles.clone();
        normalize_voice_subtitles_config(&mut vs);

        let single_spoken = vs.spoken_languages.len() == 1;
        let spoken_norm = if single_spoken {
            normalize_lang_code(&vs.spoken_languages[0])
        } else {
            String::new()
        };
        if single_spoken
            && (vs.target_languages.is_empty()
                || (vs.target_languages.len() == 1
                    && normalize_lang_code(&vs.target_languages[0]) == spoken_norm))
        {
            let lang_code = if !spoken_norm.is_empty() {
                spoken_norm
            } else {
                let d = normalize_lang_code(detected_lang);
                if d.is_empty() {
                    "en".to_string()
                } else {
                    d
                }
            };
            return Ok(vec![SubtitleLine {
                lang: lang_code.clone(),
                label: language_badge(&lang_code),
                text: trimmed.to_string(),
                confirmed_text: trimmed.to_string(),
                provisional_text: String::new(),
                is_original: true,
            }]);
        }

        let chain = self.build_translation_chain(cfg);
        let tr_svc = self.translator();
        let (items, err) = match tr_svc
            .translate_multi(
                trimmed,
                detected_lang,
                &vs.target_languages,
                &cfg.translation.routing_mode,
                &chain,
            )
            .await
        {
            Ok(v) => (v, None),
            Err(e) => (Vec::new(), Some(e)),
        };
        let lines: Vec<SubtitleLine> = items
            .into_iter()
            .filter(|it| !it.text.trim().is_empty())
            .map(|it| SubtitleLine {
                lang: it.lang,
                label: it.language_badge,
                text: it.text.clone(),
                confirmed_text: it.text,
                provisional_text: String::new(),
                is_original: it.is_original,
            })
            .collect();
        if let Some(e) = err {
            if lines.is_empty() {
                return Err(e.to_string());
            }
        }
        Ok(lines)
    }

    pub async fn process_voice_subtitle_text(
        &self,
        text: &str,
        detected_lang: &str,
    ) -> Result<SubtitleEvent, String> {
        self.process_voice_subtitle_text_with_id(text, detected_lang, "")
            .await
    }

    pub(crate) async fn process_voice_subtitle_text_with_id(
        &self,
        text: &str,
        detected_lang: &str,
        utt_id: &str,
    ) -> Result<SubtitleEvent, String> {
        let trimmed = text.trim();
        if trimmed.is_empty() {
            return Err("subtitle text cannot be empty".to_string());
        }
        let cfg = self.config();
        let lines = self
            .translate_stt_sub_lines(&cfg, trimmed, detected_lang)
            .await?;
        if lines.is_empty() {
            return Ok(SubtitleEvent::default());
        }
        if self.is_panicked() {
            return Ok(SubtitleEvent::default());
        }
        let id = if utt_id.trim().is_empty() {
            let seq = self.inner.stt_seq.fetch_add(1, Ordering::SeqCst) + 1;
            format!(
                "sub-{}-{seq}",
                Utc::now().timestamp_nanos_opt().unwrap_or(0)
            )
        } else {
            utt_id.to_string()
        };
        let ev = SubtitleEvent {
            kind: "subtitle".to_string(),
            id,
            timestamp: Some(Utc::now()),
            source_lang: detected_lang.to_string(),
            original_text: trimmed.to_string(),
            lines,
            is_partial: false,
            speaking: false,
        };
        let sub_fn = {
            let mut stt = self.inner.stt_mu.lock();
            stt.latest_subtitle = Some(ev.clone());
            stt.on_voice_subtitle.clone()
        };
        if let Some(ws) = self.ws_server() {
            ws.broadcast_subtitle_event(ev.clone());
        }
        if let Some(f) = sub_fn {
            f(ev.clone());
        }
        Ok(ev)
    }

    pub(crate) fn record_recent_stt_chatter(&self, name: &str) {
        let trimmed = name.trim().trim_start_matches('@').trim();
        if trimmed.is_empty() {
            return;
        }
        let now = self.now_stt();
        let mut chatters = self.inner.stt_chatters_mu.lock();
        let mut next = Vec::with_capacity((chatters.len() + 1).min(STT_RECENT_CHATTER_LIMIT));
        next.push(SttRecentChatter {
            name: trimmed.to_string(),
            seen_at: now,
        });
        for entry in chatters.iter() {
            let age = (now - entry.seen_at).to_std().unwrap_or(Duration::ZERO);
            if age > STT_RECENT_CHATTER_TTL {
                continue;
            }
            if entry.name.eq_ignore_ascii_case(trimmed) {
                continue;
            }
            next.push(entry.clone());
            if next.len() >= STT_RECENT_CHATTER_LIMIT {
                break;
            }
        }
        *chatters = next;
    }

    pub(crate) fn recent_stt_chatter_names(&self, now: DateTime<Utc>, limit: usize) -> Vec<String> {
        if limit == 0 {
            return Vec::new();
        }
        let mut chatters = self.inner.stt_chatters_mu.lock();
        let mut kept = Vec::new();
        let mut out = Vec::new();
        for entry in chatters.iter() {
            let age = (now - entry.seen_at).to_std().unwrap_or(Duration::ZERO);
            if age > STT_RECENT_CHATTER_TTL {
                continue;
            }
            kept.push(entry.clone());
            if out.len() < limit {
                out.push(entry.name.clone());
            }
        }
        *chatters = kept;
        out
    }

    pub(crate) fn record_recent_stt_speech(&self, text: &str, at: DateTime<Utc>) {
        let clean = sanitize_prompt(text);
        if clean.is_empty() {
            return;
        }
        let mut stt = self.inner.stt_mu.lock();
        stt.recent_speech_text = clean;
        stt.recent_speech_at = Some(at);
    }

    pub(crate) fn clear_recent_stt_speech(&self) {
        let mut stt = self.inner.stt_mu.lock();
        stt.recent_speech_text.clear();
        stt.recent_speech_at = None;
    }

    pub(crate) fn build_stt_prompt(
        &self,
        cfg: &Config,
        include_rolling_tail: bool,
    ) -> (String, Vec<String>) {
        let mut vs = cfg.voice_subtitles.clone();
        normalize_voice_subtitles_config(&mut vs);

        let canon_aliases: Vec<String> = vs
            .vocabulary_aliases
            .iter()
            .map(|a| a.canonical.trim().to_string())
            .filter(|s| !s.is_empty())
            .collect();

        let auto_voice = if vs.effective_auto_seed_voice_commands() {
            extract_auto_seed_voice_phrases(cfg)
        } else {
            Vec::new()
        };

        let now = self.now_stt();
        let auto_chatters = if vs.effective_auto_seed_chatters() {
            self.recent_stt_chatter_names(now, 12)
        } else {
            Vec::new()
        };

        let recent_speech = if include_rolling_tail && vs.rolling_prompt_context {
            let stt = self.inner.stt_mu.lock();
            if !stt.recent_speech_text.is_empty() {
                stt.recent_speech_at
                    .filter(|at| {
                        (now - *at).to_std().unwrap_or(Duration::MAX) <= STT_ROLLING_SPEECH_TTL
                    })
                    .map(|_| stt.recent_speech_text.clone())
                    .unwrap_or_default()
            } else {
                String::new()
            }
        } else {
            String::new()
        };

        build_prompt(&PromptBuildInput {
            custom_terms: vs.vocabulary_terms,
            canonical_aliases: canon_aliases,
            auto_seed_chatters: auto_chatters,
            auto_seed_voice_phrases: auto_voice,
            recent_speech,
        })
    }

    pub fn preview_stt_prompt(&self) -> String {
        let cfg = self.config_snapshot();
        self.build_stt_prompt(&cfg, false).0
    }
}

fn collect_fired_voice_commands(eval: &VoiceTranscriptEvent) -> Vec<String> {
    eval.matches
        .iter()
        .filter(|m| m.fired)
        .filter_map(|m| {
            let n = if !m.command_name.trim().is_empty() {
                m.command_name.trim()
            } else {
                m.phrase.trim()
            };
            (!n.is_empty()).then(|| n.to_string())
        })
        .collect()
}

fn extract_auto_seed_voice_phrases(cfg: &Config) -> Vec<String> {
    fn add_phrase(
        out: &mut Vec<String>,
        seen: &mut HashSet<String>,
        raw: &str,
        cap_count: usize,
    ) -> bool {
        let clean = sanitize_prompt(raw);
        if clean.is_empty() {
            return false;
        }
        if seen.insert(clean.to_lowercase()) {
            out.push(clean);
        }
        out.len() >= cap_count
    }

    let mut out = Vec::new();
    let mut seen = HashSet::new();

    let wake = cfg.voice_detection.wake_word.trim();
    if !wake.is_empty() {
        'wake: for alias in split_top_level(wake, ',') {
            for exp in tc_phrase::expand(alias) {
                if add_phrase(&mut out, &mut seen, &exp, 6) {
                    break 'wake;
                }
            }
        }
    }

    let cmd_start = out.len();
    for vc in &cfg.bot.voice_commands {
        if !vc.enabled {
            continue;
        }
        let p = vc.phrase.trim();
        if p.is_empty() {
            continue;
        }
        for alias in split_top_level(p, ',') {
            for exp in tc_phrase::expand(alias) {
                if add_phrase(&mut out, &mut seen, &exp, cmd_start + 8) {
                    return out;
                }
            }
        }
    }
    out
}
