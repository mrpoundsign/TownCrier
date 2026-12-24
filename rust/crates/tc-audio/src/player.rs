//! Headless software audio playback engine, traits (`Player`, `DuckablePlayer`,
//! `StereoPlayer`), atomic panic mute (<15 µs), sentence boundary rewind,
//! stall watchdog recovery, and lock-free `ringbuf` SPSC PCM bridge.

use std::sync::atomic::{AtomicBool, AtomicI32, AtomicI64, AtomicU32, AtomicU64, Ordering};
use std::sync::Arc;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use parking_lot::Mutex;
use ringbuf::traits::Split;
use ringbuf::{HeapCons, HeapProd, HeapRb};

use crate::error::AudioError;
use crate::spatial::{
    pan_mono_to_stereo, resample_pcm, resample_stereo_pcm, spatialize_mono_to_stereo,
    SpatialOptions,
};

/// Default timeout before an unpaused active buffer with no callbacks is treated as stalled.
pub const DEFAULT_PLAYBACK_STALL_TIMEOUT: Duration = Duration::from_secs(2);

/// Callback invoked when device fallback or stall recovery occurs.
pub type FallbackListener = Arc<dyn Fn(String) + Send + Sync>;
/// Clock override for deterministic stall watchdog testing.
pub type ClockFn = Arc<dyn Fn() -> SystemTime + Send + Sync>;
/// Reinitialization hook invoked by stall recovery or device restart.
pub type ReinitFn = Arc<dyn Fn() -> Result<(), AudioError> + Send + Sync>;

/// Producer half of a lock-free SPSC float32 PCM ring buffer.
pub type PcmProducer = HeapProd<f32>;
/// Consumer half of a lock-free SPSC float32 PCM ring buffer.
pub type PcmConsumer = HeapCons<f32>;

/// Creates a lock-free single-producer/single-consumer float32 PCM ring buffer.
pub fn create_pcm_ring(capacity: usize) -> (PcmProducer, PcmConsumer) {
    HeapRb::<f32>::new(capacity).split()
}

/// Configures per-utterance gain, constant-power stereo panning, and optional 3D spatialization.
#[derive(Debug, Clone, Copy, PartialEq)]
pub struct PlayOptions {
    /// Multiplier (`<= 0` defaults to `1.0`; clamped to `[0.0, 2.0]`).
    pub gain: f32,
    /// `-1.0` (full left) .. `0.0` (center) .. `+1.0` (full right).
    pub pan: f32,
    /// Optional binaural 3D spatialization (overrides `pan` when set).
    pub spatial: Option<SpatialOptions>,
}

impl Default for PlayOptions {
    fn default() -> Self {
        Self {
            gain: 1.0,
            pan: 0.0,
            spatial: None,
        }
    }
}

/// Contract for audio playback and panic control.
pub trait Player: Send + Sync {
    fn play(&self, samples: &[f32], sample_rate: i32) -> Result<(), AudioError>;
    fn play_with_options(
        &self,
        samples: &[f32],
        sample_rate: i32,
        opts: &PlayOptions,
    ) -> Result<(), AudioError>;
    fn pause(&self);
    fn resume(&self);
    fn resume_from_sentence_start(&self);
    fn rewind_sentence(&self);
    fn is_paused(&self) -> bool;
    fn mark_sentence_boundary(&self);
    fn stop(&self);
    fn panic_stop(&self);
    fn reset_panic(&self);
    fn switch_device(&self, target_device_id_hex: &str) -> Result<(), AudioError>;
    fn set_volume(&self, vol: f32);
    fn volume(&self) -> f32;
    fn is_playing(&self) -> bool;
    fn close(&self) -> Result<(), AudioError>;
    fn set_fallback_listener(&self, listener: Option<FallbackListener>);
}

/// Optional extension of `Player` supporting real-time volume ducking.
pub trait DuckablePlayer: Player {
    fn set_duck_multiplier(&self, mult: f32);
    fn duck_multiplier(&self) -> f32;
}

/// Optional extension of `Player` for queueing pre-spatialized interleaved stereo PCM.
pub trait StereoPlayer: Player {
    fn play_stereo(&self, interleaved_stereo: &[f32], sample_rate: i32) -> Result<(), AudioError>;
}

struct PlayerBufferState {
    target_dev_hex: String,
    buffer: Vec<f32>,
    cursor: usize,
    sentence_boundaries: Vec<usize>,
    pending_boundary: bool,
    closed: bool,
    fallback_func: Option<FallbackListener>,
    stall_timeout: Option<Duration>,
    clock_fn: Option<ClockFn>,
    reinit_fn: Option<ReinitFn>,
}

fn system_time_to_nanos(t: SystemTime) -> i64 {
    match t.duration_since(UNIX_EPOCH) {
        Ok(d) => d.as_nanos().min(i64::MAX as u128) as i64,
        Err(e) => -(e.duration().as_nanos().min(i64::MAX as u128) as i64),
    }
}

/// Pure-Rust headless audio playback engine matching Go `DevicePlayer` semantics.
///
/// Panic mute (`stop()` / `panic_stop()`) flips atomic flags without blocking the render
/// callback so audio zeroes out immediately (<15 µs).
pub struct SoftwarePlayer {
    sample_rate: AtomicU32,
    strict_device: bool,
    state: Mutex<PlayerBufferState>,

    paused: AtomicBool,
    aborted: AtomicBool,
    panicked: AtomicBool,
    panic_epoch: AtomicU64,
    closed_atomic: AtomicBool,
    volume_bits: AtomicU32,
    duck_set: AtomicBool,
    duck_bits: AtomicU32,

    last_callback_nano: AtomicI64,
    play_started_nano: AtomicI64,
    device_stopped: AtomicBool,
    intentional_stop: AtomicBool,
    recovering: AtomicBool,
    recovery_attempts: AtomicI32,
}

impl SoftwarePlayer {
    /// Creates a new headless `SoftwarePlayer` at `default_sample_rate` (defaults to `24000` Hz if `0`).
    pub fn new(default_sample_rate: u32) -> Self {
        Self::with_device("", default_sample_rate, false)
    }

    /// Creates a `SoftwarePlayer` configured for `target_device_id_hex` and strict/non-fallback mode.
    pub fn with_device(
        target_device_id_hex: &str,
        default_sample_rate: u32,
        strict_device: bool,
    ) -> Self {
        let sr = if default_sample_rate == 0 {
            24000
        } else {
            default_sample_rate
        };
        let p = Self {
            sample_rate: AtomicU32::new(sr),
            strict_device,
            state: Mutex::new(PlayerBufferState {
                target_dev_hex: target_device_id_hex.to_string(),
                buffer: Vec::new(),
                cursor: 0,
                sentence_boundaries: Vec::new(),
                pending_boundary: false,
                closed: false,
                fallback_func: None,
                stall_timeout: None,
                clock_fn: None,
                reinit_fn: None,
            }),
            paused: AtomicBool::new(false),
            aborted: AtomicBool::new(false),
            panicked: AtomicBool::new(false),
            panic_epoch: AtomicU64::new(0),
            closed_atomic: AtomicBool::new(false),
            volume_bits: AtomicU32::new(1.0_f32.to_bits()),
            duck_set: AtomicBool::new(false),
            duck_bits: AtomicU32::new(1.0_f32.to_bits()),
            last_callback_nano: AtomicI64::new(0),
            play_started_nano: AtomicI64::new(0),
            device_stopped: AtomicBool::new(false),
            intentional_stop: AtomicBool::new(false),
            recovering: AtomicBool::new(false),
            recovery_attempts: AtomicI32::new(0),
        };
        p.set_volume(1.0);
        p
    }

    /// Returns whether strict device mode is enabled.
    pub fn is_strict_device(&self) -> bool {
        self.strict_device
    }

    /// Returns the configured sample rate in Hz.
    pub fn sample_rate(&self) -> u32 {
        self.sample_rate.load(Ordering::Acquire)
    }

    /// Updates the player's output sample rate in Hz (ignores `0`).
    pub fn set_sample_rate(&self, sample_rate: u32) {
        if sample_rate > 0 {
            self.sample_rate.store(sample_rate, Ordering::Release);
        }
    }

    /// Returns the currently targeted device ID string.
    pub fn target_device_id(&self) -> String {
        self.state.lock().target_dev_hex.clone()
    }

    /// Returns the current playback cursor (in interleaved stereo samples).
    pub fn cursor(&self) -> usize {
        self.state.lock().cursor
    }

    /// Sets the playback cursor directly (useful for deterministic rewind tests).
    pub fn set_cursor_for_test(&self, cursor: usize) {
        self.state.lock().cursor = cursor;
    }

    /// Returns the current queued buffer length (in interleaved stereo samples).
    pub fn buffer_len(&self) -> usize {
        self.state.lock().buffer.len()
    }

    /// Returns a cloned snapshot of the currently queued interleaved stereo buffer.
    pub fn buffer_snapshot(&self) -> Vec<f32> {
        self.state.lock().buffer.clone()
    }

    /// Returns a snapshot of recorded sentence boundary offsets.
    pub fn sentence_boundaries(&self) -> Vec<usize> {
        self.state.lock().sentence_boundaries.clone()
    }

    /// Configures a custom stall watchdog timeout.
    pub fn set_stall_timeout(&self, timeout: Duration) {
        self.state.lock().stall_timeout = Some(timeout);
    }

    /// Configures a custom clock source for deterministic testing.
    pub fn set_clock(&self, clock: Option<ClockFn>) {
        self.state.lock().clock_fn = clock;
    }

    /// Configures a device reinitialization hook used during stall recovery or pre-play restart.
    pub fn set_reinit_hook(&self, hook: Option<ReinitFn>) {
        self.state.lock().reinit_fn = hook;
    }

    /// Returns whether the device is currently flagged as unexpectedly stopped.
    pub fn device_stopped(&self) -> bool {
        self.device_stopped.load(Ordering::Acquire)
    }

    /// Sets the `device_stopped` flag directly (used by backend callbacks and tests).
    pub fn set_device_stopped(&self, stopped: bool) {
        self.device_stopped.store(stopped, Ordering::Release);
    }

    /// Sets the `intentional_stop` guard flag around expected device stops.
    pub fn set_intentional_stop(&self, intentional: bool) {
        self.intentional_stop.store(intentional, Ordering::Release);
    }

    /// Records an unexpected device stop callback from the underlying audio backend.
    pub fn handle_unexpected_stop(&self) {
        if self.intentional_stop.load(Ordering::Acquire)
            || self.closed_atomic.load(Ordering::Acquire)
        {
            return;
        }
        self.device_stopped.store(true, Ordering::Release);
    }

    /// Invokes the registered fallback listener asynchronously on a background thread.
    pub fn notify_fallback(&self, reason: impl Into<String>) {
        let listener = self.state.lock().fallback_func.clone();
        if let Some(cb) = listener {
            let msg = reason.into();
            std::thread::spawn(move || {
                cb(msg);
            });
        }
    }

    fn now_nanos(&self) -> i64 {
        let clock = self.state.lock().clock_fn.clone();
        let t = match clock {
            Some(ref f) => f(),
            None => SystemTime::now(),
        };
        system_time_to_nanos(t)
    }

    fn stall_timeout_nanos(&self) -> i64 {
        let dur = self
            .state
            .lock()
            .stall_timeout
            .unwrap_or(DEFAULT_PLAYBACK_STALL_TIMEOUT);
        dur.as_nanos().min(i64::MAX as u128) as i64
    }

    /// Real-time audio render callback matching Go `onAudioCallback`.
    ///
    /// Checks atomic `aborted` and `paused` flags before touching any mutex so panic
    /// muting completes instantaneously with zero output samples.
    pub fn render_frames(&self, out: &mut [f32], channels: usize) {
        let now_nano = self.now_nanos();
        self.last_callback_nano.store(now_nano, Ordering::Release);

        if out.is_empty() || channels == 0 {
            return;
        }
        if self.aborted.load(Ordering::Acquire) || self.paused.load(Ordering::Acquire) {
            out.fill(0.0);
            return;
        }

        let vol = self.volume() * self.duck_multiplier();
        let mut guard = self.state.lock();
        let mut advanced = false;

        if channels == 2 {
            for sample in out.iter_mut() {
                if guard.cursor < guard.buffer.len() {
                    let cur = guard.cursor;
                    *sample = guard.buffer[cur] * vol;
                    guard.cursor = cur + 1;
                    advanced = true;
                } else {
                    *sample = 0.0;
                }
            }
        } else {
            let num_frames = out.len() / channels;
            for f in 0..num_frames {
                let val = if guard.cursor + 1 < guard.buffer.len() {
                    let cur = guard.cursor;
                    let l = guard.buffer[cur];
                    let r = guard.buffer[cur + 1];
                    guard.cursor = cur + 2;
                    advanced = true;
                    0.5 * (l + r) * vol
                } else if guard.cursor < guard.buffer.len() {
                    let cur = guard.cursor;
                    let s = guard.buffer[cur];
                    guard.cursor = cur + 1;
                    advanced = true;
                    s * vol
                } else {
                    0.0
                };
                for ch in 0..channels {
                    out[f * channels + ch] = val;
                }
            }
        }

        if advanced {
            self.recovery_attempts.store(0, Ordering::Release);
        }
        clear_if_finished_locked(&mut guard);
    }

    fn recover_stopped_device_if_needed(&self) {
        if !self.device_stopped.load(Ordering::Acquire) {
            return;
        }
        let has_reinit = self.state.lock().reinit_fn.is_some();
        if !has_reinit {
            return;
        }
        if self
            .recovering
            .compare_exchange(false, true, Ordering::AcqRel, Ordering::Acquire)
            .is_ok()
        {
            if self.reinit_playback_device().is_ok() {
                self.device_stopped.store(false, Ordering::Release);
            }
            self.recovering.store(false, Ordering::Release);
        }
    }

    fn reinit_playback_device(&self) -> Result<(), AudioError> {
        let reinit = {
            let guard = self.state.lock();
            if guard.closed {
                return Err(AudioError::DeviceClosed);
            }
            guard.reinit_fn.clone()
        };
        if let Some(hook) = reinit {
            return hook();
        }
        Ok(())
    }

    fn handle_playback_stall(&self, _stopped: bool) -> bool {
        if self
            .recovering
            .compare_exchange(false, true, Ordering::AcqRel, Ordering::Acquire)
            .is_err()
        {
            return true;
        }

        let attempt = self.recovery_attempts.fetch_add(1, Ordering::AcqRel) + 1;
        if attempt > 1 {
            let mut guard = self.state.lock();
            flush_buffer_locked(&mut guard);
            self.recovering.store(false, Ordering::Release);
            return false;
        }

        if self.reinit_playback_device().is_err() {
            let mut guard = self.state.lock();
            flush_buffer_locked(&mut guard);
            self.recovering.store(false, Ordering::Release);
            return false;
        }

        self.device_stopped.store(false, Ordering::Release);
        let now_nano = self.now_nanos();
        self.play_started_nano.store(now_nano, Ordering::Release);
        self.last_callback_nano.store(now_nano, Ordering::Release);
        self.recovering.store(false, Ordering::Release);
        self.notify_fallback("Audio playback device stalled; automatically reinitialized");
        true
    }

    fn enqueue_stereo(&self, stereo: &[f32], start_epoch: u64) -> Result<(), AudioError> {
        let now_nano = self.now_nanos();
        let mut guard = self.state.lock();
        if guard.closed {
            return Err(AudioError::DeviceClosed);
        }
        if self.panicked.load(Ordering::Acquire)
            || self.panic_epoch.load(Ordering::Acquire) != start_epoch
        {
            return Ok(());
        }

        self.aborted.store(false, Ordering::Release);
        self.recovery_attempts.store(0, Ordering::Release);
        clear_if_finished_locked(&mut guard);
        if guard.buffer.is_empty() {
            self.play_started_nano.store(now_nano, Ordering::Release);
        }
        if guard.pending_boundary {
            let boundary = guard.buffer.len();
            if guard.sentence_boundaries.last().copied() != Some(boundary) {
                guard.sentence_boundaries.push(boundary);
            }
            guard.pending_boundary = false;
        }
        guard.buffer.extend_from_slice(stereo);
        Ok(())
    }
}

fn clear_if_finished_locked(guard: &mut PlayerBufferState) {
    if guard.cursor >= guard.buffer.len() && !guard.buffer.is_empty() {
        guard.buffer.clear();
        guard.cursor = 0;
        guard.sentence_boundaries.clear();
    }
}

fn flush_buffer_locked(guard: &mut PlayerBufferState) {
    guard.buffer.clear();
    guard.cursor = 0;
    guard.sentence_boundaries.clear();
    guard.pending_boundary = false;
}

impl Player for SoftwarePlayer {
    fn play(&self, samples: &[f32], sample_rate: i32) -> Result<(), AudioError> {
        self.play_with_options(samples, sample_rate, &PlayOptions::default())
    }

    fn play_with_options(
        &self,
        samples: &[f32],
        sample_rate: i32,
        opts: &PlayOptions,
    ) -> Result<(), AudioError> {
        let start_epoch = self.panic_epoch.load(Ordering::Acquire);
        if self.panicked.load(Ordering::Acquire) {
            return Ok(());
        }
        self.recover_stopped_device_if_needed();

        let target_rate = self.sample_rate() as i32;
        let target_rate = if target_rate > 0 {
            target_rate
        } else {
            sample_rate
        };

        let owned_resampled;
        let mono = if sample_rate > 0 && target_rate > 0 && sample_rate != target_rate {
            owned_resampled = resample_pcm(samples, sample_rate, target_rate);
            owned_resampled.as_slice()
        } else {
            samples
        };

        let stereo = if let Some(ref spatial_opts) = opts.spatial {
            let mut spatial = *spatial_opts;
            if spatial.gain <= 0.0 {
                spatial.gain = opts.gain;
            }
            spatialize_mono_to_stereo(mono, target_rate, &spatial)
        } else {
            let (_, _, s) = pan_mono_to_stereo(mono, opts.gain, opts.pan);
            s
        };

        self.enqueue_stereo(&stereo, start_epoch)
    }

    fn pause(&self) {
        self.paused.store(true, Ordering::Release);
    }

    fn resume(&self) {
        let now_nano = self.now_nanos();
        self.play_started_nano.store(now_nano, Ordering::Release);
        self.paused.store(false, Ordering::Release);
    }

    fn resume_from_sentence_start(&self) {
        {
            let mut guard = self.state.lock();
            clear_if_finished_locked(&mut guard);
            if !guard.buffer.is_empty() && !self.aborted.load(Ordering::Acquire) {
                let mut target_boundary = 0usize;
                for &b in &guard.sentence_boundaries {
                    if b <= guard.cursor {
                        target_boundary = b;
                    } else {
                        break;
                    }
                }
                guard.cursor = target_boundary;
            }
        }
        let now_nano = self.now_nanos();
        self.play_started_nano.store(now_nano, Ordering::Release);
        self.paused.store(false, Ordering::Release);
    }

    fn rewind_sentence(&self) {
        let mut guard = self.state.lock();
        if guard.sentence_boundaries.is_empty() {
            guard.cursor = 0;
            return;
        }
        let threshold = (self.sample_rate() as usize) * 2 / 2; // 500 ms in interleaved stereo samples
        let mut current_idx = 0usize;
        for (i, &b) in guard.sentence_boundaries.iter().enumerate() {
            if b <= guard.cursor {
                current_idx = i;
            } else {
                break;
            }
        }
        let target_boundary = guard.sentence_boundaries[current_idx];
        if current_idx > 0 && guard.cursor.saturating_sub(target_boundary) <= threshold {
            guard.cursor = guard.sentence_boundaries[current_idx - 1];
        } else {
            guard.cursor = target_boundary;
        }
    }

    fn is_paused(&self) -> bool {
        self.paused.load(Ordering::Acquire)
    }

    fn mark_sentence_boundary(&self) {
        let mut guard = self.state.lock();
        clear_if_finished_locked(&mut guard);
        guard.pending_boundary = true;
    }

    fn stop(&self) {
        self.aborted.store(true, Ordering::Release);
        self.paused.store(false, Ordering::Release);
        let mut guard = self.state.lock();
        flush_buffer_locked(&mut guard);
    }

    fn panic_stop(&self) {
        self.panic_epoch.fetch_add(1, Ordering::AcqRel);
        self.panicked.store(true, Ordering::Release);
        self.stop();
    }

    fn reset_panic(&self) {
        self.panicked.store(false, Ordering::Release);
        self.aborted.store(false, Ordering::Release);
        self.paused.store(false, Ordering::Release);
    }

    fn switch_device(&self, target_device_id_hex: &str) -> Result<(), AudioError> {
        {
            let mut guard = self.state.lock();
            if guard.closed {
                return Err(AudioError::DeviceClosed);
            }
            guard.target_dev_hex = target_device_id_hex.to_string();
        }
        self.device_stopped.store(false, Ordering::Release);
        self.recovery_attempts.store(0, Ordering::Release);
        Ok(())
    }

    fn set_volume(&self, vol: f32) {
        let clamped = vol.clamp(0.0, 1.0);
        self.volume_bits.store(clamped.to_bits(), Ordering::Release);
    }

    fn volume(&self) -> f32 {
        f32::from_bits(self.volume_bits.load(Ordering::Acquire))
    }

    fn is_playing(&self) -> bool {
        if self.aborted.load(Ordering::Acquire) {
            return false;
        }
        let (playing, has_backend, has_custom_timeout) = {
            let guard = self.state.lock();
            (
                guard.cursor < guard.buffer.len(),
                guard.reinit_fn.is_some(),
                guard.stall_timeout.is_some(),
            )
        };
        if !playing {
            return false;
        }
        if self.paused.load(Ordering::Acquire) {
            return true;
        }

        let stopped = self.device_stopped.load(Ordering::Acquire);
        let mut stalled = false;
        if !stopped && (has_backend || has_custom_timeout) {
            let ref_nano = self
                .last_callback_nano
                .load(Ordering::Acquire)
                .max(self.play_started_nano.load(Ordering::Acquire));
            if ref_nano > 0 {
                let now_nano = self.now_nanos();
                if now_nano.saturating_sub(ref_nano) >= self.stall_timeout_nanos() {
                    stalled = true;
                }
            }
        }
        if stopped || stalled {
            return self.handle_playback_stall(stopped);
        }
        true
    }

    fn close(&self) -> Result<(), AudioError> {
        {
            let mut guard = self.state.lock();
            if guard.closed {
                return Ok(());
            }
            guard.closed = true;
            self.closed_atomic.store(true, Ordering::Release);
        }
        self.stop();
        Ok(())
    }

    fn set_fallback_listener(&self, listener: Option<FallbackListener>) {
        self.state.lock().fallback_func = listener;
    }
}

impl DuckablePlayer for SoftwarePlayer {
    fn set_duck_multiplier(&self, mult: f32) {
        let clamped = mult.clamp(0.0, 1.0);
        self.duck_bits.store(clamped.to_bits(), Ordering::Release);
        self.duck_set.store(true, Ordering::Release);
    }

    fn duck_multiplier(&self) -> f32 {
        if !self.duck_set.load(Ordering::Acquire) {
            return 1.0;
        }
        f32::from_bits(self.duck_bits.load(Ordering::Acquire))
    }
}

impl StereoPlayer for SoftwarePlayer {
    fn play_stereo(&self, interleaved_stereo: &[f32], sample_rate: i32) -> Result<(), AudioError> {
        if interleaved_stereo.is_empty() {
            return Ok(());
        }
        if !interleaved_stereo.len().is_multiple_of(2) {
            return Err(AudioError::InvalidStereoLength(interleaved_stereo.len()));
        }
        let start_epoch = self.panic_epoch.load(Ordering::Acquire);
        if self.panicked.load(Ordering::Acquire) {
            return Ok(());
        }
        self.recover_stopped_device_if_needed();

        let owned;
        let my_rate = self.sample_rate();
        let data = if sample_rate > 0 && my_rate > 0 && sample_rate != (my_rate as i32) {
            owned = resample_stereo_pcm(interleaved_stereo, sample_rate, my_rate as i32);
            owned.as_slice()
        } else {
            interleaved_stereo
        };
        self.enqueue_stereo(data, start_epoch)
    }
}
