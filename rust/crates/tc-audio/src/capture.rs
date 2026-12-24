//! Pure-Rust microphone RMS dBFS computation and hysteresis VAD gate state machine.

use std::sync::atomic::{AtomicBool, AtomicI64, AtomicU32, Ordering};
use std::sync::Arc;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use parking_lot::Mutex;

use crate::error::AudioError;

/// Floor decibel value reported for silence.
pub const MIN_CAPTURE_DBFS: f32 = -60.0;
/// Default sample rate used for microphone RMS/VAD monitoring.
pub const DEFAULT_CAPTURE_SAMPLE_RATE: u32 = 16000;

/// Calculates the root-mean-square energy of mono float32 PCM samples
/// in decibels relative to full scale (dBFS), clamped to `[MIN_CAPTURE_DBFS, 0.0]`.
pub fn compute_rms_dbfs(samples: &[f32]) -> f32 {
    if samples.is_empty() {
        return MIN_CAPTURE_DBFS;
    }
    let sum_sq: f64 = samples.iter().map(|&s| (s as f64) * (s as f64)).sum();
    let rms = (sum_sq / (samples.len() as f64)).sqrt();
    if rms <= 1e-3 {
        return MIN_CAPTURE_DBFS;
    }
    let db = (20.0 * rms.log10()) as f32;
    if db < MIN_CAPTURE_DBFS {
        return MIN_CAPTURE_DBFS;
    }
    if db > 0.0 {
        return 0.0;
    }
    db
}

type ActiveChangeCb = Arc<dyn Fn(bool) + Send + Sync>;
type LevelUpdateCb = Arc<dyn Fn(f32, bool) + Send + Sync>;
type SamplesCb = Arc<dyn Fn(&[f32]) + Send + Sync>;
type StopHookCb = Arc<dyn Fn() + Send + Sync>;

#[derive(Default)]
struct CaptureState {
    device_id_hex: String,
    running: bool,
    on_active_change: Option<ActiveChangeCb>,
    on_level_update: Option<LevelUpdateCb>,
    on_samples: Option<SamplesCb>,
    stop_hook: Option<StopHookCb>,
}

fn system_time_to_nanos(t: SystemTime) -> i64 {
    match t.duration_since(UNIX_EPOCH) {
        Ok(d) => d.as_nanos().min(i64::MAX as u128) as i64,
        Err(e) => -(e.duration().as_nanos().min(i64::MAX as u128) as i64),
    }
}

/// Pure-Rust microphone RMS/VAD gate monitor with hold/release hysteresis and
/// lock-free teardown semantics (no OS audio/ALSA dependency).
pub struct CaptureMonitor {
    lifecycle_mu: Mutex<()>,
    state: Mutex<CaptureState>,

    threshold_bits: AtomicU32,
    release_nanos: AtomicI64,
    level_db_bits: AtomicU32,
    has_last_above: AtomicBool,
    last_above_nano: AtomicI64,
    active: AtomicBool,
    muted: AtomicBool,
}

impl CaptureMonitor {
    /// Creates a microphone VAD/RMS gate monitor with the given threshold (dBFS) and release hold duration.
    pub fn new(threshold_db: f32, release: Duration) -> Self {
        let m = Self {
            lifecycle_mu: Mutex::new(()),
            state: Mutex::new(CaptureState::default()),
            threshold_bits: AtomicU32::new(0),
            release_nanos: AtomicI64::new(0),
            level_db_bits: AtomicU32::new(MIN_CAPTURE_DBFS.to_bits()),
            has_last_above: AtomicBool::new(false),
            last_above_nano: AtomicI64::new(0),
            active: AtomicBool::new(false),
            muted: AtomicBool::new(false),
        };
        m.set_parameters(threshold_db, release);
        m
    }

    /// Dynamically updates the activation threshold (dBFS, clamped to `[-58.0, -5.0]`)
    /// and release hold duration.
    pub fn set_parameters(&self, threshold_db: f32, release: Duration) {
        let clamped = threshold_db.clamp(-58.0, -5.0);
        let rel_nanos = release.as_nanos().min(i64::MAX as u128) as i64;
        self.threshold_bits
            .store(clamped.to_bits(), Ordering::Release);
        self.release_nanos.store(rel_nanos, Ordering::Release);
    }

    /// Returns the current activation threshold in dBFS.
    pub fn threshold_db(&self) -> f32 {
        f32::from_bits(self.threshold_bits.load(Ordering::Acquire))
    }

    /// Returns the current release hold duration.
    pub fn release_duration(&self) -> Duration {
        let n = self.release_nanos.load(Ordering::Acquire).max(0) as u64;
        Duration::from_nanos(n)
    }

    /// Returns the most recent measured input level in dBFS (`[-60.0, 0.0]`).
    pub fn current_level_db(&self) -> f32 {
        f32::from_bits(self.level_db_bits.load(Ordering::Acquire))
    }

    /// Returns `true` if microphone voice activity is currently detected (including release hold time).
    pub fn is_active(&self) -> bool {
        self.active.load(Ordering::Acquire)
    }

    /// Enables or disables microphone gate muting on the monitor.
    ///
    /// Muting immediately resets any active gate state and suppresses RMS gate/level callbacks
    /// while still forwarding cloned raw samples to `on_samples`.
    pub fn set_muted(&self, muted: bool) {
        let prev = self.muted.swap(muted, Ordering::AcqRel);
        if muted && (!prev || self.active.load(Ordering::Acquire)) {
            self.force_reset();
        }
    }

    /// Reports whether the microphone capture monitor is currently muted.
    pub fn is_muted(&self) -> bool {
        self.muted.load(Ordering::Acquire)
    }

    /// Returns `true` if the capture monitor is currently started.
    pub fn is_running(&self) -> bool {
        self.state.lock().running
    }

    /// Returns the target capture device ID hex currently configured on the monitor.
    pub fn device_id(&self) -> String {
        self.state.lock().device_id_hex.clone()
    }

    /// Registers a callback invoked whenever the gate transitions between active and inactive.
    pub fn set_on_active_change(&self, fn_cb: impl Fn(bool) + Send + Sync + 'static) {
        self.state.lock().on_active_change = Some(Arc::new(fn_cb));
    }

    /// Registers a callback invoked on capture buffers with the current dBFS level and gate state.
    pub fn set_on_level_update(&self, fn_cb: impl Fn(f32, bool) + Send + Sync + 'static) {
        self.state.lock().on_level_update = Some(Arc::new(fn_cb));
    }

    /// Registers a non-aliasing sample tap callback invoked with a cloned copy of each captured
    /// mono float32 PCM buffer.
    pub fn set_on_samples(&self, fn_cb: impl Fn(&[f32]) + Send + Sync + 'static) {
        self.state.lock().on_samples = Some(Arc::new(fn_cb));
    }

    /// Registers a teardown hook executed outside `state` mutex during `start` switch and `stop`.
    pub fn set_stop_hook(&self, hook: impl Fn() + Send + Sync + 'static) {
        self.state.lock().stop_hook = Some(Arc::new(hook));
    }

    /// Evaluates a buffer of mono float32 PCM samples at timestamp `now`, updating the current
    /// dBFS level and gate state with release hysteresis.
    pub fn process_samples(&self, samples: &[f32], now: SystemTime) -> (f32, bool) {
        if self.muted.load(Ordering::Acquire) {
            let samples_fn = self.state.lock().on_samples.clone();
            if let Some(cb) = samples_fn {
                if !samples.is_empty() {
                    let cloned = samples.to_vec();
                    cb(&cloned);
                }
            }
            return (MIN_CAPTURE_DBFS, false);
        }

        let db = compute_rms_dbfs(samples);
        self.level_db_bits.store(db.to_bits(), Ordering::Release);

        let thresh = self.threshold_db();
        let rel_nanos = self.release_nanos.load(Ordering::Acquire).max(0);
        let now_nano = system_time_to_nanos(now);

        let mut state_changed = false;
        let mut new_state = false;

        if db >= thresh {
            self.last_above_nano.store(now_nano, Ordering::Release);
            self.has_last_above.store(true, Ordering::Release);
            if !self.active.swap(true, Ordering::AcqRel) {
                state_changed = true;
                new_state = true;
            }
        } else if self.active.load(Ordering::Acquire) {
            let has_last = self.has_last_above.load(Ordering::Acquire);
            let last = self.last_above_nano.load(Ordering::Acquire);
            if (!has_last || now_nano.saturating_sub(last) >= rel_nanos)
                && self.active.swap(false, Ordering::AcqRel)
            {
                state_changed = true;
                new_state = false;
            }
        }

        let cur_active = self.active.load(Ordering::Acquire);
        let (active_fn, level_fn, samples_fn) = {
            let guard = self.state.lock();
            (
                guard.on_active_change.clone(),
                guard.on_level_update.clone(),
                guard.on_samples.clone(),
            )
        };

        if state_changed {
            if let Some(cb) = active_fn {
                cb(new_state);
            }
        }
        if let Some(cb) = level_fn {
            cb(db, cur_active);
        }
        if let Some(cb) = samples_fn {
            if !samples.is_empty() {
                let cloned = samples.to_vec();
                cb(&cloned);
            }
        }
        (db, cur_active)
    }

    /// Clears any active gate state and resets the input level to `MIN_CAPTURE_DBFS`.
    pub fn force_reset(&self) {
        self.level_db_bits
            .store(MIN_CAPTURE_DBFS.to_bits(), Ordering::Release);
        self.has_last_above.store(false, Ordering::Release);
        self.last_above_nano.store(0, Ordering::Release);
        let was_active = self.active.swap(false, Ordering::AcqRel);

        let (active_fn, level_fn) = {
            let guard = self.state.lock();
            (
                guard.on_active_change.clone(),
                guard.on_level_update.clone(),
            )
        };

        if was_active {
            if let Some(cb) = active_fn {
                cb(false);
            }
        }
        if let Some(cb) = level_fn {
            cb(MIN_CAPTURE_DBFS, false);
        }
    }

    /// Starts the capture monitor state machine for `target_device_id_hex`.
    ///
    /// If already running on the same device ID, this is a no-op. When switching devices,
    /// the teardown hook runs outside the state mutex.
    pub fn start(&self, target_device_id_hex: &str) -> Result<(), AudioError> {
        let _lifecycle = self.lifecycle_mu.lock();

        let (was_running, stop_hook) = {
            let mut guard = self.state.lock();
            if guard.running && guard.device_id_hex == target_device_id_hex {
                return Ok(());
            }
            let was = guard.running;
            let hook = guard.stop_hook.clone();
            guard.running = false;
            (was, hook)
        };

        if was_running {
            if let Some(hook) = stop_hook {
                hook();
            }
        }

        let mut guard = self.state.lock();
        guard.device_id_hex = target_device_id_hex.to_string();
        guard.running = true;
        Ok(())
    }

    /// Halts the capture monitor, executes any teardown hook outside the state mutex,
    /// and resets active gate state.
    pub fn stop(&self) {
        let was_running = {
            let _lifecycle = self.lifecycle_mu.lock();
            let (was, stop_hook) = {
                let mut guard = self.state.lock();
                let was = guard.running;
                let hook = guard.stop_hook.clone();
                guard.running = false;
                (was, hook)
            };

            if let Some(hook) = stop_hook {
                hook();
            }
            was
        };

        if was_running || self.active.load(Ordering::Acquire) {
            self.force_reset();
        }
    }
}
