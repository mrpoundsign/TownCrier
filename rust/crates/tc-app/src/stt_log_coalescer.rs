//! Live STT thought coalescer and refinement job scheduler.
//!
//! Ported from Go `internal/app/stt_log_coalescer.go`.

use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use chrono::{DateTime, Utc};
use parking_lot::Mutex;
use tc_bot::VoiceTranscriptEvent;
use tc_eventlog::{
    ContentUpdate, Entry, EventLogError, EventOutcome, Manager as EventLogManager,
    Result as EventLogResult, SttCompactResult,
};
use tc_stt::DEFAULT_SAMPLE_RATE;
use tc_translate::normalize_lang_code;
use tc_ws::SubtitleEvent;

pub(crate) const STT_LOG_MERGE_GAP_COMPLETE: Duration = Duration::from_millis(2500);
pub(crate) const STT_LOG_MERGE_GAP_INCOMPLETE: Duration = Duration::from_millis(4500);
pub(crate) const STT_LOG_MAX_AUDIO_DURATION: Duration = Duration::from_secs(28);
pub(crate) const STT_LOG_MAX_SAMPLES: usize =
    (STT_LOG_MAX_AUDIO_DURATION.as_secs() as usize) * (DEFAULT_SAMPLE_RATE as usize);
pub(crate) const STT_LOG_MAX_TEXT_RUNES: usize = 600;
pub(crate) const STT_LOG_REFINE_MAX_DECODE_MS: i64 = 1500;
pub(crate) const STT_LOG_SPEAKING_RETRY_DELAY: Duration = Duration::from_millis(750);
pub(crate) const STT_LOG_MAX_SPEAKING_RETRIES: i32 = 16;

#[derive(Debug, Clone)]
pub(crate) struct SttUtterance {
    pub samples: Vec<f32>,
    pub captured_at: DateTime<Utc>,
}

#[derive(Debug, Clone)]
pub(crate) struct SttRefineJob {
    pub entry_id: String,
    #[allow(dead_code)]
    pub session_id: i64,
    pub db_epoch: u64,
    pub samples: Vec<f32>,
    pub spoken_langs: Vec<String>,
    pub has_translation: bool,
    pub fragment_count: usize,
    pub total_decode_ms: i64,
    pub fallback_raw_text: String,
    pub fallback_translated_text: String,
    pub fallback_lang: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct SttTransLine {
    pub lang: String,
    pub text: String,
}

struct SttActiveLogEntry {
    entry_id: String,
    session_id: i64,
    created_at: DateTime<Utc>,
    last_segment_end: DateTime<Utc>,
    raw_text: String,
    trans_lines: Vec<SttTransLine>,
    source_lang: String,
    total_decode_ms: i64,
    fragment_count: usize,
    audio_samples: Vec<f32>,
    spoken_langs: Vec<String>,
    has_translation: bool,
    refine_pending: bool,
    generation: u64,
}

pub(crate) type IsSpeakingFn = Arc<dyn Fn() -> bool + Send + Sync>;
pub(crate) type EnqueueRefineFn = Arc<dyn Fn(SttRefineJob) + Send + Sync>;

pub(crate) struct SttLogRecordParams<'a> {
    pub elog: &'a EventLogManager,
    pub event_id: String,
    #[allow(dead_code)]
    pub session_id: i64,
    pub eval: VoiceTranscriptEvent,
    pub sub_ev: SubtitleEvent,
    pub samples: Vec<f32>,
    pub audio_dur: Duration,
    pub captured_at: DateTime<Utc>,
    pub spoken_langs: Vec<String>,
    pub has_translation: bool,
    pub fired_names: Vec<String>,
}

pub(crate) struct SttLogCoalescerInner {
    state: Mutex<Option<SttActiveLogEntry>>,
    pub(crate) db_mu: Mutex<()>,
    pub(crate) db_epoch: AtomicU64,
    is_speaking: Option<IsSpeakingFn>,
    enqueue_refine: Option<EnqueueRefineFn>,
    pub(crate) complete_gap: Duration,
    pub(crate) incomplete_gap: Duration,
    pub(crate) speaking_retry_delay: Duration,
    pub(crate) settle_override: Option<Duration>,
    /// Tracks active timer token for cancellation when a new fragment merges or entry seals.
    timer_seq: AtomicU64,
    active_timer_token: AtomicU64,
}

#[derive(Clone)]
pub(crate) struct SttLogCoalescer {
    inner: Arc<SttLogCoalescerInner>,
}

impl SttLogCoalescer {
    pub fn new(is_speaking: Option<IsSpeakingFn>, enqueue_refine: Option<EnqueueRefineFn>) -> Self {
        Self {
            inner: Arc::new(SttLogCoalescerInner {
                state: Mutex::new(None),
                db_mu: Mutex::new(()),
                db_epoch: AtomicU64::new(0),
                is_speaking,
                enqueue_refine,
                complete_gap: STT_LOG_MERGE_GAP_COMPLETE,
                incomplete_gap: STT_LOG_MERGE_GAP_INCOMPLETE,
                speaking_retry_delay: STT_LOG_SPEAKING_RETRY_DELAY,
                settle_override: None,
                timer_seq: AtomicU64::new(0),
                active_timer_token: AtomicU64::new(0),
            }),
        }
    }

    #[allow(dead_code)]
    pub fn with_timings(
        is_speaking: Option<IsSpeakingFn>,
        enqueue_refine: Option<EnqueueRefineFn>,
        complete_gap: Duration,
        incomplete_gap: Duration,
        speaking_retry_delay: Duration,
        settle_override: Option<Duration>,
    ) -> Self {
        Self {
            inner: Arc::new(SttLogCoalescerInner {
                state: Mutex::new(None),
                db_mu: Mutex::new(()),
                db_epoch: AtomicU64::new(0),
                is_speaking,
                enqueue_refine,
                complete_gap: if complete_gap.is_zero() {
                    STT_LOG_MERGE_GAP_COMPLETE
                } else {
                    complete_gap
                },
                incomplete_gap: if incomplete_gap.is_zero() {
                    STT_LOG_MERGE_GAP_INCOMPLETE
                } else {
                    incomplete_gap
                },
                speaking_retry_delay: if speaking_retry_delay.is_zero() {
                    STT_LOG_SPEAKING_RETRY_DELAY
                } else {
                    speaking_retry_delay
                },
                settle_override,
                timer_seq: AtomicU64::new(0),
                active_timer_token: AtomicU64::new(0),
            }),
        }
    }

    pub fn db_epoch(&self) -> u64 {
        self.inner.db_epoch.load(Ordering::SeqCst)
    }

    pub fn bump_db_epoch(&self) -> u64 {
        self.inner.db_epoch.fetch_add(1, Ordering::SeqCst) + 1
    }

    pub fn lock_db(&self) -> parking_lot::MutexGuard<'_, ()> {
        self.inner.db_mu.lock()
    }

    fn merge_gap_for(&self, prev_text: &str) -> Duration {
        if stt_text_looks_complete(prev_text) {
            self.inner.complete_gap
        } else {
            self.inner.incomplete_gap
        }
    }

    fn settle_delay_for(&self, prev_text: &str) -> Duration {
        self.inner
            .settle_override
            .unwrap_or_else(|| self.merge_gap_for(prev_text))
    }

    fn build_refine_job_locked(&self, act: &SttActiveLogEntry) -> Option<SttRefineJob> {
        if !act.refine_pending || act.audio_samples.is_empty() {
            return None;
        }
        Some(SttRefineJob {
            entry_id: act.entry_id.clone(),
            session_id: act.session_id,
            db_epoch: self.inner.db_epoch.load(Ordering::SeqCst),
            samples: act.audio_samples.clone(),
            spoken_langs: act.spoken_langs.clone(),
            has_translation: act.has_translation,
            fragment_count: act.fragment_count,
            total_decode_ms: act.total_decode_ms,
            fallback_raw_text: act.raw_text.clone(),
            fallback_translated_text: format_stt_trans_lines(&act.trans_lines),
            fallback_lang: act.source_lang.clone(),
        })
    }

    fn arm_settle_timer(&self, entry_id: String, gen: u64, delay: Duration, retries: i32) {
        let token = self.inner.timer_seq.fetch_add(1, Ordering::SeqCst) + 1;
        self.inner.active_timer_token.store(token, Ordering::SeqCst);
        let weak = Arc::downgrade(&self.inner);
        std::thread::spawn(move || {
            let start = Instant::now();
            // Poll in short slices so obsolete timers exit promptly on cancellation.
            while start.elapsed() < delay {
                let remaining = delay.saturating_sub(start.elapsed());
                std::thread::sleep(remaining.min(Duration::from_millis(25)));
                let Some(inner) = weak.upgrade() else {
                    return;
                };
                if inner.active_timer_token.load(Ordering::SeqCst) != token {
                    return;
                }
            }
            let Some(inner) = weak.upgrade() else {
                return;
            };
            let coalescer = SttLogCoalescer { inner };
            coalescer.on_settle_timer(entry_id, gen, token, retries);
        });
    }

    fn on_settle_timer(&self, entry_id: String, gen: u64, token: u64, retries: i32) {
        let retry_delay = self.inner.speaking_retry_delay;
        let maybe_job = {
            let mut guard = self.inner.state.lock();
            if self.inner.active_timer_token.load(Ordering::SeqCst) != token {
                return;
            }
            let Some(act) = guard.as_ref() else {
                return;
            };
            if act.entry_id != entry_id || act.generation != gen {
                return;
            }
            let speaking = self.inner.is_speaking.as_ref().is_some_and(|f| f());
            if speaking && retries < STT_LOG_MAX_SPEAKING_RETRIES {
                drop(guard);
                self.arm_settle_timer(entry_id, gen, retry_delay, retries + 1);
                return;
            }
            let job = self.build_refine_job_locked(act);
            *guard = None;
            job
        };

        if let (Some(job), Some(enq)) = (maybe_job, &self.inner.enqueue_refine) {
            enq(job);
        }
    }

    /// Closes the currently active STT thought entry (if any), optionally enqueuing its refinement job.
    pub fn seal(&self, enqueue_refine: bool) {
        let maybe_job = {
            let mut guard = self.inner.state.lock();
            self.inner.active_timer_token.store(0, Ordering::SeqCst);
            let act = guard.take();
            if enqueue_refine {
                act.as_ref().and_then(|a| self.build_refine_job_locked(a))
            } else {
                None
            }
        };
        if let (Some(job), Some(enq)) = (maybe_job, &self.inner.enqueue_refine) {
            enq(job);
        }
    }

    pub fn seal_and_run<F>(&self, f: F) -> EventLogResult<SttCompactResult>
    where
        F: FnOnce() -> EventLogResult<SttCompactResult>,
    {
        let _db_guard = self.inner.db_mu.lock();
        self.seal(false);
        self.inner.db_epoch.fetch_add(1, Ordering::SeqCst);
        f()
    }

    pub fn seal_and_run_err(&self, f: &dyn Fn() -> EventLogResult<()>) -> EventLogResult<()> {
        let _db_guard = self.inner.db_mu.lock();
        self.seal(false);
        self.inner.db_epoch.fetch_add(1, Ordering::SeqCst);
        f()
    }

    pub fn record(&self, p: SttLogRecordParams<'_>) {
        let raw_text = p.eval.raw_text.trim().to_string();
        if raw_text.is_empty() || !p.elog.is_enabled() {
            return;
        }
        let ts = if p.eval.timestamp.timestamp_nanos_opt().unwrap_or(0) != 0 {
            p.eval.timestamp
        } else {
            p.captured_at
        };
        let captured_utc = p.captured_at;
        let source_lang = {
            let l = normalize_lang_code(&p.eval.detected_lang);
            if l.is_empty() {
                normalize_lang_code(&p.sub_ev.source_lang)
            } else {
                l
            }
        };
        let trans_lines = extract_stt_trans_lines(&p.sub_ev, &raw_text);

        // Fired bot voice commands always seal any prior thought and log as standalone entries.
        if !p.fired_names.is_empty() {
            self.seal(true);
            let detail =
                format_stt_outcome_detail(&source_lang, p.eval.decode_ms, &p.fired_names, 1, false);
            let _db_guard = self.inner.db_mu.lock();
            let _ = p.elog.append(&Entry {
                id: p.event_id,
                session_id: p.session_id,
                created_at: Some(ts),
                updated_at: Some(ts),
                platform: "stt".to_string(),
                kind: "stt".to_string(),
                is_paid_or_event: false,
                raw_text,
                translated_text: format_stt_trans_lines(&trans_lines),
                source_lang,
                passed_filters: false,
                spoken: false,
                outcome: EventOutcome::Stt,
                outcome_detail: detail,
                ..Default::default()
            });
            return;
        }

        let audio_dur = if !p.audio_dur.is_zero() {
            p.audio_dur
        } else if !p.samples.is_empty() {
            Duration::from_nanos(
                (p.samples.len() as u64) * 1_000_000_000u64 / (DEFAULT_SAMPLE_RATE as u64),
            )
        } else {
            Duration::ZERO
        };
        let seg_start = captured_utc - chrono::Duration::from_std(audio_dur).unwrap_or_default();

        let initial_samples: Vec<f32> = if p.samples.len() > STT_LOG_MAX_SAMPLES {
            p.samples[p.samples.len() - STT_LOG_MAX_SAMPLES..].to_vec()
        } else {
            p.samples.clone()
        };

        let make_fresh_active = || SttActiveLogEntry {
            entry_id: p.event_id.clone(),
            session_id: p.session_id,
            created_at: ts,
            last_segment_end: captured_utc,
            raw_text: raw_text.clone(),
            trans_lines: trans_lines.clone(),
            source_lang: source_lang.clone(),
            total_decode_ms: p.eval.decode_ms,
            fragment_count: 1,
            audio_samples: initial_samples.clone(),
            spoken_langs: p.spoken_langs.clone(),
            has_translation: p.has_translation,
            refine_pending: false,
            generation: 1,
        };
        let make_fresh_entry = || Entry {
            id: p.event_id.clone(),
            session_id: p.session_id,
            created_at: Some(ts),
            updated_at: Some(ts),
            platform: "stt".to_string(),
            kind: "stt".to_string(),
            is_paid_or_event: false,
            raw_text: raw_text.clone(),
            translated_text: format_stt_trans_lines(&trans_lines),
            source_lang: source_lang.clone(),
            passed_filters: false,
            spoken: false,
            outcome: EventOutcome::Stt,
            outcome_detail: format_stt_outcome_detail(
                &source_lang,
                p.eval.decode_ms,
                &[],
                1,
                false,
            ),
            ..Default::default()
        };

        let mut seal_job: Option<SttRefineJob> = None;
        let mut is_update = false;
        let mut target_id = String::new();
        let mut arm_gen = 0u64;
        let mut arm_delay = Duration::ZERO;
        let mut append_entry: Option<Entry> = None;
        let mut content_upd = ContentUpdate::default();
        let op_epoch;

        {
            let mut guard = self.inner.state.lock();
            op_epoch = self.inner.db_epoch.load(Ordering::SeqCst);

            let can_merge = if let Some(act) = guard.as_ref() {
                if act.session_id == p.session_id {
                    let silence_gap = (seg_start - act.last_segment_end)
                        .to_std()
                        .unwrap_or(Duration::ZERO);
                    let merged_text = join_stt_text(&act.raw_text, &raw_text);
                    silence_gap <= self.merge_gap_for(&act.raw_text)
                        && merged_text.chars().count() <= STT_LOG_MAX_TEXT_RUNES
                        && act.audio_samples.len() + p.samples.len() <= STT_LOG_MAX_SAMPLES
                } else {
                    false
                }
            } else {
                false
            };

            if can_merge {
                self.inner.active_timer_token.store(0, Ordering::SeqCst);
                let act = guard.as_mut().expect("checked above");
                act.raw_text = join_stt_text(&act.raw_text, &raw_text);
                act.trans_lines = merge_stt_trans_lines(&act.trans_lines, &trans_lines);
                if !source_lang.is_empty() {
                    act.source_lang = source_lang.clone();
                }
                if p.eval.decode_ms > 0 {
                    act.total_decode_ms += p.eval.decode_ms;
                }
                act.fragment_count += 1;
                act.last_segment_end = captured_utc;
                if !p.samples.is_empty() {
                    act.audio_samples.extend_from_slice(&p.samples);
                }
                act.spoken_langs = p.spoken_langs.clone();
                act.has_translation = act.has_translation || p.has_translation;
                act.refine_pending = !act.audio_samples.is_empty();
                act.generation += 1;
                arm_gen = act.generation;
                arm_delay = self.settle_delay_for(&act.raw_text);

                is_update = true;
                target_id = act.entry_id.clone();
                let _ = act.created_at;
                content_upd = ContentUpdate {
                    raw_text: act.raw_text.clone(),
                    translated_text: format_stt_trans_lines(&act.trans_lines),
                    source_lang: act.source_lang.clone(),
                    outcome_detail: format_stt_outcome_detail(
                        &act.source_lang,
                        act.total_decode_ms,
                        &[],
                        act.fragment_count,
                        false,
                    ),
                    updated_at: Some(ts),
                };
            } else {
                if let Some(prev) = guard.take() {
                    self.inner.active_timer_token.store(0, Ordering::SeqCst);
                    seal_job = self.build_refine_job_locked(&prev);
                }
                *guard = Some(make_fresh_active());
                append_entry = Some(make_fresh_entry());
            }
        }

        if let (Some(job), Some(enq)) = (seal_job, &self.inner.enqueue_refine) {
            enq(job);
        }

        let mut append_failed = false;
        let appended_fresh_id = append_entry.as_ref().map(|e| e.id.clone());
        {
            let _db_guard = self.inner.db_mu.lock();
            if is_update {
                let epoch_changed = self.inner.db_epoch.load(Ordering::SeqCst) != op_epoch;
                let upd_res = if epoch_changed {
                    Err(EventLogError::EntryNotFound)
                } else {
                    p.elog.update_content(&target_id, &content_upd)
                };
                if epoch_changed || matches!(upd_res, Err(EventLogError::EntryNotFound)) {
                    let err = p.elog.append(&make_fresh_entry());
                    let mut guard = self.inner.state.lock();
                    if err.is_ok() {
                        if guard.as_ref().is_none_or(|a| a.entry_id == target_id) {
                            *guard = Some(make_fresh_active());
                        }
                    } else if guard.as_ref().is_some_and(|a| a.entry_id == target_id) {
                        self.inner.active_timer_token.store(0, Ordering::SeqCst);
                        *guard = None;
                    }
                    is_update = false;
                }
            } else if let Some(ref entry) = append_entry {
                if p.elog.append(entry).is_err() {
                    append_failed = true;
                }
            }
        }

        if append_failed {
            if let Some(fid) = appended_fresh_id {
                let mut guard = self.inner.state.lock();
                if guard
                    .as_ref()
                    .is_some_and(|a| a.entry_id == fid && a.generation == 1)
                {
                    self.inner.active_timer_token.store(0, Ordering::SeqCst);
                    *guard = None;
                }
            }
        }

        if is_update {
            self.arm_settle_timer(target_id, arm_gen, arm_delay, 0);
        }
    }
}

pub(crate) fn is_cjk_rune(r: char) -> bool {
    matches!(
        r as u32,
        0x3040..=0x30FF // Hiragana + Katakana
            | 0x3400..=0x4DBF // CJK Unified Ideographs Ext A
            | 0x4E00..=0x9FFF // CJK Unified Ideographs
            | 0xAC00..=0xD7AF // Hangul Syllables
            | 0xF900..=0xFAFF // CJK Compatibility Ideographs
            | 0x20000..=0x2A6DF // CJK Ext B
    )
}

pub(crate) fn is_sentence_abbreviation(lower_word: &str) -> bool {
    matches!(
        lower_word,
        "mr."
            | "mrs."
            | "ms."
            | "dr."
            | "st."
            | "jr."
            | "sr."
            | "vs."
            | "etc."
            | "e.g."
            | "i.e."
            | "u.s."
            | "a.m."
            | "p.m."
    )
}

pub(crate) fn stt_text_looks_complete(text: &str) -> bool {
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return false;
    }
    let Some(last_field) = trimmed.split_whitespace().last() else {
        return false;
    };
    let last_tok =
        last_field.trim_end_matches(['"', '\'', '”', '’', ')', ']', '}', '」', '』', '）']);
    if last_tok.is_empty() || last_tok.ends_with("..") || last_tok.ends_with('…') {
        return false;
    }
    let Some(last_r) = last_tok.chars().last() else {
        return false;
    };
    if !matches!(last_r, '.' | '!' | '?' | '。' | '！' | '？') {
        return false;
    }
    if last_r == '.' {
        let clean = last_tok
            .to_lowercase()
            .trim_start_matches(['"', '\'', '“', '‘', '(', '[', '{'])
            .to_string();
        if clean.chars().count() <= 2 || is_sentence_abbreviation(&clean) {
            return false;
        }
    }
    true
}

pub(crate) fn join_stt_text(prev: &str, next: &str) -> String {
    let p = prev.trim();
    let mut n = next.trim();
    if p.is_empty() {
        return n.to_string();
    }
    if n.is_empty() {
        return p.to_string();
    }
    if p.ends_with("...") || p.ends_with('…') {
        if let Some(after) = n.strip_prefix("...") {
            n = after.trim();
        } else if let Some(after) = n.strip_prefix('…') {
            n = after.trim();
        }
        if n.is_empty() {
            return p.to_string();
        }
    }
    let last_r = p.chars().last().unwrap_or(' ');
    let first_r = n.chars().next().unwrap_or(' ');
    if is_cjk_rune(last_r) && is_cjk_rune(first_r) {
        format!("{p}{n}")
    } else {
        format!("{p} {n}")
    }
}

pub(crate) fn extract_stt_trans_lines(sub_ev: &SubtitleEvent, raw_text: &str) -> Vec<SttTransLine> {
    let mut out = Vec::new();
    for line in &sub_ev.lines {
        if line.is_original {
            continue;
        }
        let txt = line.text.trim();
        if txt.is_empty() || txt.eq_ignore_ascii_case(raw_text) {
            continue;
        }
        out.push(SttTransLine {
            lang: normalize_lang_code(&line.lang).to_uppercase(),
            text: txt.to_string(),
        });
    }
    out
}

pub(crate) fn merge_stt_trans_lines(
    existing: &[SttTransLine],
    added: &[SttTransLine],
) -> Vec<SttTransLine> {
    if added.is_empty() {
        return existing.to_vec();
    }
    if existing.is_empty() {
        return added.to_vec();
    }
    let mut out = existing.to_vec();
    for add in added {
        if let Some(slot) = out.iter_mut().find(|e| e.lang == add.lang) {
            slot.text = join_stt_text(&slot.text, &add.text);
        } else {
            out.push(add.clone());
        }
    }
    out
}

pub(crate) fn format_stt_trans_lines(trans_lines: &[SttTransLine]) -> String {
    match trans_lines.len() {
        0 => String::new(),
        1 => trans_lines[0].text.clone(),
        _ => trans_lines
            .iter()
            .map(|tl| {
                if !tl.lang.is_empty() {
                    format!("[{}] {}", tl.lang, tl.text)
                } else {
                    tl.text.clone()
                }
            })
            .collect::<Vec<_>>()
            .join(" • "),
    }
}

pub(crate) fn format_stt_outcome_detail(
    source_lang: &str,
    decode_ms: i64,
    fired_names: &[String],
    fragment_count: usize,
    refined: bool,
) -> String {
    let mut parts = Vec::new();
    if !source_lang.is_empty() {
        parts.push(source_lang.to_string());
    }
    if decode_ms > 0 {
        parts.push(format!("{decode_ms}ms"));
    }
    if fragment_count > 1 {
        parts.push(format!("{fragment_count} parts"));
    }
    if refined {
        parts.push("refined".to_string());
    }
    if !fired_names.is_empty() {
        parts.push(format!("Fired: {}", fired_names.join(", ")));
    }
    parts.join(" • ")
}
