//! Interim speech partial accumulator and Silero VAD pre-roll ring buffer.
//!
//! Ported from Go `pkg/stt/partial.go`.

use crate::engine::{
    DEFAULT_MAX_SPEECH_SEC, DEFAULT_PARTIAL_INTERVAL_MS, DEFAULT_PRE_ROLL_MS, DEFAULT_SAMPLE_RATE,
};

/// Buffers in-progress speech PCM frames (with a short pre-roll ring) so interim
/// Whisper snapshots can be emitted before Silero VAD finishes an utterance.
pub struct PartialAccumulator {
    pre_roll_cap: usize,
    min_partial_samples: usize,
    step_samples: usize,
    max_buf_samples: usize,
    pre_roll: Vec<f32>,
    active_buf: Vec<f32>,
    samples_since_partial: usize,
    in_speech: bool,
}

impl PartialAccumulator {
    pub fn new(
        sample_rate: u32,
        min_speech_ms: i32,
        partial_interval_ms: i32,
        max_speech_seconds: i32,
    ) -> Self {
        let sr = if sample_rate == 0 {
            DEFAULT_SAMPLE_RATE as usize
        } else {
            sample_rate as usize
        };
        let interval_ms = if partial_interval_ms <= 0 {
            DEFAULT_PARTIAL_INTERVAL_MS as usize
        } else {
            partial_interval_ms as usize
        };
        let max_sec = if max_speech_seconds <= 0 {
            DEFAULT_MAX_SPEECH_SEC as usize
        } else {
            max_speech_seconds as usize
        };
        let min_ms = min_speech_ms.max(500) as usize;
        Self {
            pre_roll_cap: (sr * DEFAULT_PRE_ROLL_MS as usize / 1000).max(1),
            min_partial_samples: sr * min_ms / 1000,
            step_samples: (sr * interval_ms / 1000).max(1),
            max_buf_samples: (sr * max_sec).max(sr),
            pre_roll: Vec::new(),
            active_buf: Vec::new(),
            samples_since_partial: 0,
            in_speech: false,
        }
    }

    pub fn append_chunk(&mut self, samples: &[f32], speech_active: bool) {
        if samples.is_empty() {
            return;
        }
        if !speech_active {
            self.active_buf.clear();
            self.samples_since_partial = 0;
            self.in_speech = false;
            self.pre_roll.extend_from_slice(samples);
            if self.pre_roll.len() > self.pre_roll_cap {
                let excess = self.pre_roll.len() - self.pre_roll_cap;
                self.pre_roll.drain(0..excess);
            }
            return;
        }

        if !self.in_speech {
            self.active_buf.clear();
            self.active_buf.extend_from_slice(&self.pre_roll);
            self.pre_roll.clear();
            self.samples_since_partial = 0;
            self.in_speech = true;
        }

        self.active_buf.extend_from_slice(samples);
        if self.active_buf.len() > self.max_buf_samples {
            let excess = self.active_buf.len() - self.max_buf_samples;
            self.active_buf.drain(0..excess);
        }
        self.samples_since_partial += samples.len();
    }

    pub fn finish_step(&mut self, emitted_final: bool, after_speech: bool) -> Option<Vec<f32>> {
        if emitted_final || !after_speech {
            self.active_buf.clear();
            self.samples_since_partial = 0;
            self.in_speech = after_speech;
            return None;
        }
        if !self.in_speech
            || self.active_buf.len() < self.min_partial_samples
            || self.samples_since_partial < self.step_samples
        {
            return None;
        }
        self.samples_since_partial = 0;
        Some(self.active_buf.clone())
    }

    pub fn reset(&mut self, clear_pre_roll: bool) {
        self.active_buf.clear();
        self.samples_since_partial = 0;
        self.in_speech = false;
        if clear_pre_roll {
            self.pre_roll.clear();
        }
    }

    #[cfg(test)]
    pub(crate) fn pre_roll_is_empty(&self) -> bool {
        self.pre_roll.is_empty()
    }

    #[cfg(test)]
    pub(crate) fn active_buf_is_empty(&self) -> bool {
        self.active_buf.is_empty()
    }
}

/// Retains recent PCM frames with absolute stream offsets so finalized Silero VAD
/// segments include leading pre-roll context right before speech detection.
pub struct VadPreRollRing {
    buf: Vec<f32>,
    cap_samples: usize,
    pre_roll_samples: usize,
    write_pos: usize,
    total_samples: i64,
    last_emitted_end: i64,
}

impl VadPreRollRing {
    pub fn new(sample_rate: u32, pre_roll_ms: i32, max_speech_seconds: i32) -> Self {
        let sr = if sample_rate == 0 {
            DEFAULT_SAMPLE_RATE as usize
        } else {
            sample_rate as usize
        };
        let pr_ms = if pre_roll_ms <= 0 {
            DEFAULT_PRE_ROLL_MS as usize
        } else {
            pre_roll_ms as usize
        };
        let max_sec = if max_speech_seconds <= 0 {
            DEFAULT_MAX_SPEECH_SEC as usize
        } else {
            max_speech_seconds as usize
        };
        let pre_roll = (sr * pr_ms / 1000).max(1);
        let cap_sec = (max_sec + 4).max(20);
        let cap_samples = (cap_sec * sr).max(pre_roll * 2);
        Self::new_raw(cap_samples, pre_roll)
    }

    pub(crate) fn new_raw(cap_samples: usize, pre_roll_samples: usize) -> Self {
        Self {
            buf: vec![0.0; cap_samples],
            cap_samples,
            pre_roll_samples,
            write_pos: 0,
            total_samples: 0,
            last_emitted_end: 0,
        }
    }

    pub fn pre_roll_samples(&self) -> usize {
        self.pre_roll_samples
    }

    pub fn cap_samples(&self) -> usize {
        self.cap_samples
    }

    pub fn append_samples(&mut self, samples: &[f32]) {
        let n = samples.len();
        if n == 0 || self.cap_samples == 0 {
            return;
        }
        if n >= self.cap_samples {
            self.buf.copy_from_slice(&samples[n - self.cap_samples..]);
            self.write_pos = 0;
            self.total_samples += n as i64;
            return;
        }
        let first = n.min(self.cap_samples - self.write_pos);
        self.buf[self.write_pos..self.write_pos + first].copy_from_slice(&samples[..first]);
        if first < n {
            self.buf[..n - first].copy_from_slice(&samples[first..]);
        }
        self.write_pos = (self.write_pos + n) % self.cap_samples;
        self.total_samples += n as i64;
    }

    pub fn reset(&mut self) {
        self.write_pos = 0;
        self.total_samples = 0;
        self.last_emitted_end = 0;
    }

    pub fn prepend_pre_roll(&mut self, seg_start: i32, seg_samples: &[f32]) -> Vec<f32> {
        if seg_samples.is_empty() {
            return Vec::new();
        }
        let start = seg_start as i64;
        let seg_end = start + seg_samples.len() as i64;
        let oldest = (self.total_samples - self.cap_samples as i64).max(0);
        if start <= oldest || start > self.total_samples {
            self.last_emitted_end = self.last_emitted_end.max(seg_end);
            return seg_samples.to_vec();
        }
        let want_start = (start - self.pre_roll_samples as i64)
            .max(oldest)
            .max(self.last_emitted_end);
        self.last_emitted_end = self.last_emitted_end.max(seg_end);
        if want_start >= start {
            return seg_samples.to_vec();
        }

        let pre_len = (start - want_start) as usize;
        let mut out = Vec::with_capacity(pre_len + seg_samples.len());
        let dist = (self.total_samples - want_start) as usize;
        let ring_idx =
            (self.write_pos + self.cap_samples - (dist % self.cap_samples)) % self.cap_samples;
        let first = pre_len.min(self.cap_samples - ring_idx);
        out.extend_from_slice(&self.buf[ring_idx..ring_idx + first]);
        if first < pre_len {
            out.extend_from_slice(&self.buf[..pre_len - first]);
        }
        out.extend_from_slice(seg_samples);
        out
    }
}
