//! Two-tier priority speech queue with D30 staleness TTL protection, fast catchup,
//! microphone VAD gating, moderation sync (D29), emergency panic mute (D28),
//! secondary output routing, spatial audio streaming/non-streaming dispatch,
//! and translation chime prepending.
//!
//! Ported from Go `pkg/queue/queue.go`.

use std::collections::VecDeque;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{mpsc, Arc};
use std::thread::{self, JoinHandle};
use std::time::{Duration, Instant};

use parking_lot::{Condvar, Mutex};
use tc_audio::{
    clamp_pitch_semitones, default_translation_chime_samples, prepare_spatial_pcm, resample_pcm,
    shift_pitch_semitones, AlertSoundCache, PlayOptions, Player, SoftwarePlayer, SpatialOptions,
    SpatialPosition, SpatialProcessor, StereoPlayer,
};
use tc_chat::Event;
use tc_config::Config;
use tc_tts::{custom_blend_pitch, Engine, StreamingEngine};

use crate::audio_cache::AudioCache;
use crate::error::QueueError;

/// Default staleness TTL for Tier 1 chat items (D30).
pub const DEFAULT_MAX_AGE_SECS: u64 = 30;
/// Default pending queue depth threshold that enables fast catchup.
pub const DEFAULT_CATCHUP_THRESHOLD: usize = 5;
/// Default speed multiplier applied when pending queue depth meets threshold.
pub const DEFAULT_CATCHUP_SPEED: f32 = 1.3;

const DEFAULT_PREBUFFER_SAMPLE_RATE: i32 = 24_000;
const PLAYBACK_POLL_INTERVAL: Duration = Duration::from_millis(20);

/// Callback returning the active configuration snapshot.
pub type ConfigFn = Arc<dyn Fn() -> Arc<Config> + Send + Sync>;
/// Predicate returning `true` when the microphone VAD gate is holding speech.
pub type MicGateFn = Arc<dyn Fn() -> bool + Send + Sync>;
/// Resolver returning a secondary [`PlayerHandle`] for a named `Item::output_id`.
pub type PlayerResolverFn = Arc<dyn Fn(&str) -> Result<PlayerHandle, String> + Send + Sync>;

/// Callback invoked when an item starts synthesis/speech or finishes/aborts.
pub type ItemCallback = Arc<dyn Fn(&Item) + Send + Sync>;
/// Callback invoked when an item reaches a terminal outcome.
pub type OutcomeCallback = Arc<dyn Fn(&Item, bool, &str, &str) + Send + Sync>;
/// Callback invoked when queue depth changes.
pub type DepthCallback = Arc<dyn Fn(usize) + Send + Sync>;
/// Callback invoked when paused or panicked state changes.
pub type StateCallback = Arc<dyn Fn(bool, bool) + Send + Sync>;
/// Callback invoked on panic latch or panic clear transitions.
pub type PanicCallback = Arc<dyn Fn() + Send + Sync>;
/// Callback invoked when microphone VAD gate pause state changes.
pub type MicGateCallback = Arc<dyn Fn(bool) + Send + Sync>;

/// Wrapper carrying a [`Player`] and an optional [`StereoPlayer`] view for spatial streaming.
///
/// Mirrors Go's `player.(audio.StereoPlayer)` runtime interface assertion without altering
/// upstream `tc-audio` traits.
#[derive(Clone)]
pub struct PlayerHandle {
    player: Arc<dyn Player>,
    stereo: Option<Arc<dyn StereoPlayer>>,
}

impl PlayerHandle {
    /// Wraps a standard mono/options [`Player`].
    pub fn from_player(player: Arc<dyn Player>) -> Self {
        Self {
            player,
            stereo: None,
        }
    }

    /// Wraps a player implementing both [`Player`] and [`StereoPlayer`].
    pub fn from_stereo<P: StereoPlayer + 'static>(player: Arc<P>) -> Self {
        let stereo: Arc<dyn StereoPlayer> = player.clone();
        let base: Arc<dyn Player> = player;
        Self {
            player: base,
            stereo: Some(stereo),
        }
    }

    /// Returns the underlying [`Player`] reference.
    pub fn as_player(&self) -> &dyn Player {
        self.player.as_ref()
    }

    /// Returns the underlying [`StereoPlayer`] reference if available.
    pub fn as_stereo(&self) -> Option<&dyn StereoPlayer> {
        self.stereo.as_deref()
    }

    /// Reports whether two handles point to the same underlying player instance.
    pub fn same_instance(&self, other: &Self) -> bool {
        Arc::ptr_eq(&self.player, &other.player)
    }
}

impl From<Arc<dyn Player>> for PlayerHandle {
    fn from(player: Arc<dyn Player>) -> Self {
        Self::from_player(player)
    }
}

impl From<Arc<SoftwarePlayer>> for PlayerHandle {
    fn from(player: Arc<SoftwarePlayer>) -> Self {
        Self::from_stereo(player)
    }
}

/// Wrapper carrying an [`Engine`] and an optional [`StreamingEngine`] view.
///
/// Mirrors Go's `engine.(tts.StreamingEngine)` runtime interface assertion without altering
/// upstream `tc-tts` traits.
#[derive(Clone)]
pub struct EngineHandle {
    engine: Arc<dyn Engine>,
    streaming: Option<Arc<dyn StreamingEngine>>,
}

impl EngineHandle {
    /// Wraps a non-streaming [`Engine`].
    pub fn from_engine(engine: Arc<dyn Engine>) -> Self {
        Self {
            engine,
            streaming: None,
        }
    }

    /// Wraps an engine implementing both [`Engine`] and [`StreamingEngine`].
    pub fn from_streaming<E: StreamingEngine + 'static>(engine: Arc<E>) -> Self {
        let streaming: Arc<dyn StreamingEngine> = engine.clone();
        let base: Arc<dyn Engine> = engine;
        Self {
            engine: base,
            streaming: Some(streaming),
        }
    }

    /// Returns the underlying [`Engine`] reference.
    pub fn as_engine(&self) -> &dyn Engine {
        self.engine.as_ref()
    }

    /// Returns the underlying [`StreamingEngine`] reference if available.
    pub fn as_streaming(&self) -> Option<&dyn StreamingEngine> {
        self.streaming.as_deref()
    }
}

impl From<Arc<dyn Engine>> for EngineHandle {
    fn from(engine: Arc<dyn Engine>) -> Self {
        Self::from_engine(engine)
    }
}

/// Represents an enqueued speech payload ready for synthesis and playback.
#[derive(Debug, Clone)]
pub struct Item {
    pub id: String,
    pub event: Option<Event>,
    pub text: String,
    pub voice_id: String,
    pub speed: f32,
    /// Optional pitch shift in semitones `[-12.0, +12.0]`.
    pub pitch: f32,
    /// Enqueue timestamp; `None` behaves like Go's zero `time.Time` and is filled on enqueue.
    pub enqueued_at: Option<Instant>,
    /// `0` = High (Paid/Events, never dropped for staleness), `1` = Normal (Chat).
    pub priority: i32,
    /// Optional named `AudioConfig.outputs` ID (empty = primary device).
    pub output_id: String,
    /// Optional 3D audience position for headphone spatialization.
    pub spatial: Option<SpatialPosition>,
    /// Optional hint for the opt-in Issue #21 [`AudioCache`] to promote on first sight.
    pub is_alert_template: bool,
}

impl Default for Item {
    fn default() -> Self {
        Self {
            id: String::new(),
            event: None,
            text: String::new(),
            voice_id: String::new(),
            speed: 0.0,
            pitch: 0.0,
            enqueued_at: None,
            priority: 0,
            output_id: String::new(),
            spatial: None,
            is_alert_template: false,
        }
    }
}

enum PlaybackError {
    Aborted,
    Other(String),
}

struct DepthNotice {
    depth: usize,
    primary: Option<DepthCallback>,
    extras: Vec<DepthCallback>,
}

struct QueueState {
    events_queue: VecDeque<Item>,
    chat_queue: VecDeque<Item>,

    player: Option<PlayerHandle>,
    active_player: Option<PlayerHandle>,
    player_resolver: Option<PlayerResolverFn>,
    engine: Option<EngineHandle>,
    audio_cache: Option<Arc<AudioCache>>,
    cfg_fn: ConfigFn,
    mic_gate_fn: Option<MicGateFn>,

    current_item: Option<Item>,
    current_aborted: bool,
    current_abort_outcome: String,
    current_abort_detail: String,

    paused: bool,
    mic_paused: bool,
    mic_gate_seq: u64,
    panicked: bool,
    closed: bool,

    on_item_started: Option<ItemCallback>,
    on_item_finished: Option<ItemCallback>,
    on_item_outcome: Option<OutcomeCallback>,
    on_depth_changed: Option<DepthCallback>,
    on_state_changed: Option<StateCallback>,
    on_panic: Option<PanicCallback>,
    on_panic_cleared: Option<PanicCallback>,
    on_mic_gate_state_changed: Option<MicGateCallback>,

    extra_started: Vec<ItemCallback>,
    extra_finished: Vec<ItemCallback>,
    extra_depth: Vec<DepthCallback>,
    extra_state: Vec<StateCallback>,

    depth_tx: Option<mpsc::Sender<DepthNotice>>,
}

struct QueueShared {
    mu: Mutex<QueueState>,
    cond: Condvar,
    mic_sync_mu: Mutex<()>,
    stop_playback_mu: Mutex<u64>,
    stop_playback_cond: Condvar,
    panic_epoch: AtomicU64,
    closed_atomic: AtomicBool,
    translation_chime_cache: AlertSoundCache,
}

struct QueueThreads {
    dispatcher: Option<JoinHandle<()>>,
    depth: Option<JoinHandle<()>>,
}

/// Coordinates the two-tier priority speech queue, staleness TTL, fast catchup,
/// microphone VAD gating, moderation cancellation, panic mute, and audio dispatch.
pub struct Queue {
    shared: Arc<QueueShared>,
    threads: Mutex<QueueThreads>,
}

impl Queue {
    /// Creates a new priority speech queue and starts its background dispatcher thread.
    pub fn new(
        player: Option<PlayerHandle>,
        engine: Option<EngineHandle>,
        cfg_fn: Option<ConfigFn>,
    ) -> Self {
        let cfg_fn: ConfigFn = cfg_fn.unwrap_or_else(|| {
            let default_cfg = Arc::new(Config::default());
            Arc::new(move || Arc::clone(&default_cfg))
        });

        let (depth_tx, depth_rx) = mpsc::channel::<DepthNotice>();

        let shared = Arc::new(QueueShared {
            mu: Mutex::new(QueueState {
                events_queue: VecDeque::new(),
                chat_queue: VecDeque::new(),
                player,
                active_player: None,
                player_resolver: None,
                engine,
                audio_cache: None,
                cfg_fn,
                mic_gate_fn: None,
                current_item: None,
                current_aborted: false,
                current_abort_outcome: String::new(),
                current_abort_detail: String::new(),
                paused: false,
                mic_paused: false,
                mic_gate_seq: 0,
                panicked: false,
                closed: false,
                on_item_started: None,
                on_item_finished: None,
                on_item_outcome: None,
                on_depth_changed: None,
                on_state_changed: None,
                on_panic: None,
                on_panic_cleared: None,
                on_mic_gate_state_changed: None,
                extra_started: Vec::new(),
                extra_finished: Vec::new(),
                extra_depth: Vec::new(),
                extra_state: Vec::new(),
                depth_tx: Some(depth_tx),
            }),
            cond: Condvar::new(),
            mic_sync_mu: Mutex::new(()),
            stop_playback_mu: Mutex::new(0),
            stop_playback_cond: Condvar::new(),
            panic_epoch: AtomicU64::new(0),
            closed_atomic: AtomicBool::new(false),
            translation_chime_cache: AlertSoundCache::new(),
        });

        let depth_handle = thread::Builder::new()
            .name("tc-queue-depth".to_string())
            .spawn(move || {
                while let Ok(notice) = depth_rx.recv() {
                    if let Some(ref f) = notice.primary {
                        f(notice.depth);
                    }
                    for ex in &notice.extras {
                        ex(notice.depth);
                    }
                }
            })
            .ok();

        let shared_disp = Arc::clone(&shared);
        let disp_handle = thread::Builder::new()
            .name("tc-queue-dispatch".to_string())
            .spawn(move || dispatcher_loop(&shared_disp))
            .ok();

        Self {
            shared,
            threads: Mutex::new(QueueThreads {
                dispatcher: disp_handle,
                depth: depth_handle,
            }),
        }
    }

    /// Registers an optional predicate that returns `true` when the streamer's
    /// microphone VAD gate is actively holding speech in pause mode.
    pub fn set_mic_gate_func(&self, func: Option<MicGateFn>) {
        {
            let mut g = self.shared.mu.lock();
            g.mic_gate_fn = func;
            g.mic_gate_seq = g.mic_gate_seq.wrapping_add(1);
        }
        self.sync_mic_gate_state();
    }

    /// Wakes the dispatcher and immediately pauses or resumes active playback when
    /// the microphone VAD gate state changes.
    pub fn notify_mic_gate_changed(&self) {
        self.sync_mic_gate_state();
    }

    /// Reports whether the microphone VAD gate is currently pausing speech.
    pub fn is_mic_paused(&self) -> bool {
        self.shared.mu.lock().mic_paused
    }

    fn is_mic_gated(&self) -> bool {
        let func = self.shared.mu.lock().mic_gate_fn.clone();
        func.is_some_and(|f| f())
    }

    fn sync_mic_gate_state(&self) {
        let _sync_guard = self.shared.mic_sync_mu.lock();
        let gated = self.is_mic_gated();

        let (changed, manual_paused, panicked, closed, player, cb) = {
            let mut g = self.shared.mu.lock();
            g.mic_gate_seq = g.mic_gate_seq.wrapping_add(1);
            let changed = g.mic_paused != gated;
            g.mic_paused = gated;
            let manual_paused = g.paused;
            let panicked = g.panicked;
            let closed = g.closed;
            let player = g.player.clone();
            let cb = g.on_mic_gate_state_changed.clone();
            if !gated || changed {
                self.shared.cond.notify_all();
            }
            (changed, manual_paused, panicked, closed, player, cb)
        };

        if !closed && !panicked {
            if let Some(ref p) = player {
                if gated {
                    p.as_player().pause();
                } else if changed && !manual_paused {
                    p.as_player().resume_from_sentence_start();
                }
            }
        }
        drop(_sync_guard);

        if changed {
            if let Some(f) = cb {
                f(gated);
            }
        }
    }

    /// Enqueues an item into Tier 0 (`priority == 0`, paid/events) or Tier 1 (chat).
    pub fn enqueue(&self, mut item: Item) -> Result<(), QueueError> {
        let outcome_to_drop = {
            let mut g = self.shared.mu.lock();
            if g.closed {
                return Err(QueueError::QueueClosed);
            }

            // While Panic Mode is latched active, drop incoming speech items and report outcome.
            if g.panicked {
                g.on_item_outcome.clone()
            } else {
                if item.enqueued_at.is_none() {
                    item.enqueued_at = Some(Instant::now());
                }
                if item.priority == 0 {
                    g.events_queue.push_back(item);
                } else {
                    g.chat_queue.push_back(item);
                }
                let depth = g.events_queue.len() + g.chat_queue.len();
                notify_depth_locked(&g, depth);
                self.shared.cond.notify_one();
                return Ok(());
            }
        };

        if let Some(cb) = outcome_to_drop {
            cb(
                &item,
                false,
                "dropped_panic",
                "Dropped while Emergency Panic Mute active",
            );
        }
        Ok(())
    }

    /// Returns the total count of pending items in both priority tiers.
    pub fn depth(&self) -> usize {
        let g = self.shared.mu.lock();
        g.events_queue.len() + g.chat_queue.len()
    }

    /// Returns a clone of the item currently being synthesized or spoken, if any.
    pub fn current_item(&self) -> Option<Item> {
        self.shared.mu.lock().current_item.clone()
    }

    /// Checks whether the currently active routed player matches `handle`.
    pub fn active_player_matches(&self, handle: &PlayerHandle) -> bool {
        self.shared
            .mu
            .lock()
            .active_player
            .as_ref()
            .is_some_and(|ap| ap.same_instance(handle))
    }

    /// Pauses the queue and any currently playing speech.
    pub fn pause(&self) {
        let (player, active, cb, extras, panicked) = {
            let mut g = self.shared.mu.lock();
            g.paused = true;
            (
                g.player.clone(),
                g.active_player.clone(),
                g.on_state_changed.clone(),
                g.extra_state.clone(),
                g.panicked,
            )
        };

        if let Some(ref p) = player {
            p.as_player().pause();
        }
        if let Some(ref ap) = active {
            if player.as_ref().is_none_or(|p| !ap.same_instance(p)) {
                ap.as_player().pause();
            }
        }

        if let Some(f) = cb {
            f(true, panicked);
        }
        for ex in extras {
            ex(true, panicked);
        }
    }

    /// Unpauses the queue (clearing Panic Mode if active), resumes speech from sentence start,
    /// and wakes up the dispatcher.
    pub fn resume(&self) {
        self.resume_impl(true);
    }

    /// Unpauses the queue (clearing Panic Mode if active) and resumes speech from the exact
    /// mid-word pause point.
    pub fn resume_exact(&self) {
        self.resume_impl(false);
    }

    fn resume_impl(&self, from_sentence_start: bool) {
        let (mic_paused, player, active, cb, extras) = {
            let mut g = self.shared.mu.lock();
            g.paused = false;
            let mic_paused = g.mic_paused;
            let was_panicked = g.panicked;
            g.panicked = false;
            if was_panicked {
                reset_panic_locked(&g);
            }
            if !mic_paused {
                self.shared.cond.notify_one();
            }
            (
                mic_paused,
                g.player.clone(),
                g.active_player.clone(),
                g.on_state_changed.clone(),
                g.extra_state.clone(),
            )
        };

        if !mic_paused {
            if let Some(ref p) = player {
                if from_sentence_start {
                    p.as_player().resume_from_sentence_start();
                } else {
                    p.as_player().resume();
                }
            }
            if let Some(ref ap) = active {
                if player.as_ref().is_none_or(|p| !ap.same_instance(p)) {
                    if from_sentence_start {
                        ap.as_player().resume_from_sentence_start();
                    } else {
                        ap.as_player().resume();
                    }
                }
            }
        }

        if let Some(f) = cb {
            f(false, false);
        }
        for ex in extras {
            ex(false, false);
        }
    }

    /// Rewinds the currently playing speech to the previous sentence boundary.
    pub fn rewind_sentence(&self) {
        let (player, active) = {
            let g = self.shared.mu.lock();
            (g.player.clone(), g.active_player.clone())
        };
        if let Some(ap) = active {
            ap.as_player().rewind_sentence();
            return;
        }
        if let Some(p) = player {
            p.as_player().rewind_sentence();
        }
    }

    /// Returns `true` if the queue is manually paused.
    pub fn is_paused(&self) -> bool {
        self.shared.mu.lock().paused
    }

    /// Returns `true` if Emergency Panic Mute mode is currently latched active.
    pub fn is_panicked(&self) -> bool {
        self.shared.mu.lock().panicked
    }

    /// Aborts the currently speaking audio and moves to the next queued item.
    pub fn skip(&self) {
        let mut g = self.shared.mu.lock();
        abort_with_reason_locked(&self.shared, &mut g, "skipped", "Skipped by user");
    }

    /// Flushes all pending items in both tiers without interrupting current speech.
    pub fn clear(&self) {
        let (flushed, outcome_fn) = {
            let mut g = self.shared.mu.lock();
            let mut flushed = Vec::with_capacity(g.events_queue.len() + g.chat_queue.len());
            flushed.extend(g.events_queue.drain(..));
            flushed.extend(g.chat_queue.drain(..));
            notify_depth_locked(&g, 0);
            (flushed, g.on_item_outcome.clone())
        };

        if let Some(cb) = outcome_fn {
            for it in &flushed {
                cb(it, false, "skipped", "Pending queue cleared by user");
            }
        }
    }

    /// Flushes all pending items in both tiers without interrupting the currently speaking item,
    /// recording `"tts_disabled"` outcomes. Returns the number of flushed items.
    pub fn flush_pending_for_activity(&self) -> usize {
        let (flushed, outcome_fn) = {
            let mut g = self.shared.mu.lock();
            let mut flushed = Vec::with_capacity(g.events_queue.len() + g.chat_queue.len());
            flushed.extend(g.events_queue.drain(..));
            flushed.extend(g.chat_queue.drain(..));
            if !flushed.is_empty() {
                notify_depth_locked(&g, 0);
            }
            (flushed, g.on_item_outcome.clone())
        };

        if flushed.is_empty() {
            return 0;
        }
        if let Some(cb) = outcome_fn {
            for it in &flushed {
                cb(
                    it,
                    false,
                    "tts_disabled",
                    "Flushed on user activity (TTS mode inactive)",
                );
            }
        }
        flushed.len()
    }

    /// Executes Emergency Panic Mute (<50ms, D28): latches Panic Mode, flushes all queues,
    /// and halts audio instantly without blocking on a slow player preparation call.
    pub fn panic(&self) {
        let (flushed, state_fn, extra_state, outcome_fn) = {
            let mut g = self.shared.mu.lock();
            g.panicked = true;
            self.shared.panic_epoch.fetch_add(1, Ordering::AcqRel);
            g.paused = true;

            let mut flushed = Vec::with_capacity(g.events_queue.len() + g.chat_queue.len());
            flushed.extend(g.events_queue.drain(..));
            flushed.extend(g.chat_queue.drain(..));

            notify_depth_locked(&g, 0);
            let state_fn = g.on_state_changed.clone();
            let extra_state = g.extra_state.clone();
            let outcome_fn = g.on_item_outcome.clone();

            abort_with_reason_locked(
                &self.shared,
                &mut g,
                "dropped_panic",
                "Aborted by Emergency Panic Mute",
            );
            if let Some(ref on_panic) = g.on_panic {
                on_panic();
            }
            (flushed, state_fn, extra_state, outcome_fn)
        };

        if let Some(cb) = outcome_fn {
            for it in &flushed {
                cb(
                    it,
                    false,
                    "dropped_panic",
                    "Flushed by Emergency Panic Mute",
                );
            }
        }
        if let Some(f) = state_fn {
            f(true, true);
        }
        for ex in extra_state {
            ex(true, true);
        }
    }

    /// Unlatches Panic Mode and resumes normal queue processing.
    pub fn clear_panic(&self) {
        self.resume();
    }

    /// Toggles Emergency Panic Mute mode on or off, returning the new panicked state.
    pub fn toggle_panic(&self) -> bool {
        if self.is_panicked() {
            self.clear_panic();
            return false;
        }
        self.panic();
        true
    }

    /// Returns a monotonic counter incremented on each panic transition.
    pub fn panic_epoch(&self) -> u64 {
        self.shared.panic_epoch.load(Ordering::Acquire)
    }

    /// Moderation Sync (D29): drops matching message from queue or halts playback immediately.
    pub fn cancel_message(&self, target_message_id: &str) {
        if target_message_id.is_empty() {
            return;
        }

        let (removed, outcome_fn) = {
            let mut g = self.shared.mu.lock();
            if g.current_item
                .as_ref()
                .is_some_and(|cur| cur.id == target_message_id)
            {
                abort_with_reason_locked(
                    &self.shared,
                    &mut g,
                    "dropped_moderation",
                    "Cancelled by message deletion",
                );
            }

            let mut removed = Vec::new();
            filter_out(&mut g.events_queue, &mut removed, |it| {
                it.id == target_message_id
            });
            filter_out(&mut g.chat_queue, &mut removed, |it| {
                it.id == target_message_id
            });

            let depth = g.events_queue.len() + g.chat_queue.len();
            notify_depth_primary_locked(&g, depth);
            (removed, g.on_item_outcome.clone())
        };

        if let Some(cb) = outcome_fn {
            for it in &removed {
                cb(
                    it,
                    false,
                    "dropped_moderation",
                    "Removed from queue by message deletion",
                );
            }
        }
    }

    /// Moderation Sync (D29): drops all messages from the specified user and halts current
    /// audio if that user is currently speaking.
    pub fn cancel_user(&self, platform: &str, target_user_id: &str) {
        if target_user_id.is_empty() {
            return;
        }

        let (removed, outcome_fn) = {
            let mut g = self.shared.mu.lock();
            if g.current_item
                .as_ref()
                .and_then(|c| c.event.as_ref())
                .is_some_and(|ev| matches_platform_and_user(ev, platform, target_user_id))
            {
                abort_with_reason_locked(
                    &self.shared,
                    &mut g,
                    "dropped_moderation",
                    "Cancelled by user ban/timeout",
                );
            }

            let mut removed = Vec::new();
            filter_out(&mut g.events_queue, &mut removed, |it| {
                it.event
                    .as_ref()
                    .is_some_and(|ev| matches_platform_and_user(ev, platform, target_user_id))
            });
            filter_out(&mut g.chat_queue, &mut removed, |it| {
                it.event
                    .as_ref()
                    .is_some_and(|ev| matches_platform_and_user(ev, platform, target_user_id))
            });

            let depth = g.events_queue.len() + g.chat_queue.len();
            notify_depth_primary_locked(&g, depth);
            (removed, g.on_item_outcome.clone())
        };

        if let Some(cb) = outcome_fn {
            for it in &removed {
                cb(
                    it,
                    false,
                    "dropped_moderation",
                    "Removed from queue by user ban/timeout",
                );
            }
        }
    }

    /// Drops all queued items and halts active speech for a platform on `clear_chat` moderation.
    pub fn cancel_all_for_platform(&self, platform: &str) {
        if platform.is_empty() {
            return;
        }

        let (removed, outcome_fn) = {
            let mut g = self.shared.mu.lock();
            if g.current_item
                .as_ref()
                .and_then(|c| c.event.as_ref())
                .is_some_and(|ev| ev.platform.eq_ignore_ascii_case(platform))
            {
                abort_with_reason_locked(
                    &self.shared,
                    &mut g,
                    "dropped_moderation",
                    "Cancelled by platform clear_chat",
                );
            }

            let mut removed = Vec::new();
            filter_out(&mut g.events_queue, &mut removed, |it| {
                it.event
                    .as_ref()
                    .is_some_and(|ev| ev.platform.eq_ignore_ascii_case(platform))
            });
            filter_out(&mut g.chat_queue, &mut removed, |it| {
                it.event
                    .as_ref()
                    .is_some_and(|ev| ev.platform.eq_ignore_ascii_case(platform))
            });

            let depth = g.events_queue.len() + g.chat_queue.len();
            notify_depth_primary_locked(&g, depth);
            (removed, g.on_item_outcome.clone())
        };

        if let Some(cb) = outcome_fn {
            for it in &removed {
                cb(
                    it,
                    false,
                    "dropped_moderation",
                    "Removed from queue by platform clear_chat",
                );
            }
        }
    }

    /// Dynamically updates the primary audio output player.
    pub fn set_player(&self, player: Option<PlayerHandle>) {
        let should_pause = {
            let mut g = self.shared.mu.lock();
            g.player = player.clone();
            (g.paused || g.mic_paused) && !g.panicked && !g.closed
        };
        if should_pause {
            if let Some(p) = player {
                p.as_player().pause();
            }
        }
    }

    /// Registers an optional resolver used when an item targets a named secondary output.
    pub fn set_player_resolver(&self, resolver: Option<PlayerResolverFn>) {
        self.shared.mu.lock().player_resolver = resolver;
    }

    /// Dynamically updates the TTS synthesis engine.
    pub fn set_engine(&self, engine: Option<EngineHandle>) {
        self.shared.mu.lock().engine = engine;
    }

    /// Registers or clears the opt-in Issue #21 frequency-gated [`AudioCache`].
    pub fn set_audio_cache(&self, cache: Option<Arc<AudioCache>>) {
        self.shared.mu.lock().audio_cache = cache;
    }

    /// Registers a callback invoked when an item begins synthesis/speech.
    pub fn set_on_item_started(&self, cb: Option<ItemCallback>) {
        self.shared.mu.lock().on_item_started = cb;
    }

    /// Registers a callback invoked when an item finishes speaking or is aborted.
    pub fn set_on_item_finished(&self, cb: Option<ItemCallback>) {
        self.shared.mu.lock().on_item_finished = cb;
    }

    /// Registers a callback invoked when an item reaches a terminal outcome.
    pub fn set_on_item_outcome(&self, cb: Option<OutcomeCallback>) {
        self.shared.mu.lock().on_item_outcome = cb;
    }

    /// Registers a callback invoked whenever queue depth changes.
    pub fn set_on_queue_depth_changed(&self, cb: Option<DepthCallback>) {
        self.shared.mu.lock().on_depth_changed = cb;
    }

    /// Registers a callback invoked whenever paused or panicked state changes.
    pub fn set_on_state_changed(&self, cb: Option<StateCallback>) {
        self.shared.mu.lock().on_state_changed = cb;
    }

    /// Registers a callback invoked inside `panic()` while the queue mutex is held.
    pub fn set_on_panic(&self, cb: Option<PanicCallback>) {
        self.shared.mu.lock().on_panic = cb;
    }

    /// Registers a callback invoked inside `resume()`/`resume_exact()` when panic mode clears.
    pub fn set_on_panic_cleared(&self, cb: Option<PanicCallback>) {
        self.shared.mu.lock().on_panic_cleared = cb;
    }

    /// Registers a callback invoked when the mic VAD gate pause state changes.
    pub fn set_on_mic_gate_state_changed(&self, cb: Option<MicGateCallback>) {
        self.shared.mu.lock().on_mic_gate_state_changed = cb;
    }

    /// Registers an additional observer invoked when an item begins synthesis/speech.
    pub fn add_on_item_started(&self, cb: ItemCallback) {
        self.shared.mu.lock().extra_started.push(cb);
    }

    /// Registers an additional observer invoked when an item finishes speaking or is aborted.
    pub fn add_on_item_finished(&self, cb: ItemCallback) {
        self.shared.mu.lock().extra_finished.push(cb);
    }

    /// Registers an additional observer invoked whenever queue depth changes.
    pub fn add_on_queue_depth_changed(&self, cb: DepthCallback) {
        self.shared.mu.lock().extra_depth.push(cb);
    }

    /// Registers an additional observer invoked whenever paused or panicked state changes.
    pub fn add_on_state_changed(&self, cb: StateCallback) {
        self.shared.mu.lock().extra_state.push(cb);
    }

    /// Halts the dispatcher thread and releases resources.
    pub fn close(&self) {
        let already_closed = {
            let mut g = self.shared.mu.lock();
            if g.closed {
                true
            } else {
                g.closed = true;
                self.shared.closed_atomic.store(true, Ordering::Release);
                abort_with_reason_locked(&self.shared, &mut g, "skipped", "Queue closed");
                g.depth_tx = None;
                self.shared.cond.notify_all();
                false
            }
        };
        if already_closed {
            return;
        }

        let (disp, depth) = {
            let mut t = self.threads.lock();
            (t.dispatcher.take(), t.depth.take())
        };
        let cur_id = thread::current().id();
        if let Some(h) = disp {
            if h.thread().id() != cur_id {
                let _ = h.join();
            }
        }
        if let Some(h) = depth {
            if h.thread().id() != cur_id {
                let _ = h.join();
            }
        }
    }
}

impl Drop for Queue {
    fn drop(&mut self) {
        self.close();
    }
}

fn reset_panic_locked(g: &QueueState) {
    if let Some(ref p) = g.player {
        p.as_player().reset_panic();
    }
    if let Some(ref ap) = g.active_player {
        if g.player.as_ref().is_none_or(|p| !ap.same_instance(p)) {
            ap.as_player().reset_panic();
        }
    }
    if let Some(ref cb) = g.on_panic_cleared {
        cb();
    }
}

fn notify_depth_locked(g: &QueueState, depth: usize) {
    if g.on_depth_changed.is_none() && g.extra_depth.is_empty() {
        return;
    }
    if let Some(ref tx) = g.depth_tx {
        let _ = tx.send(DepthNotice {
            depth,
            primary: g.on_depth_changed.clone(),
            extras: g.extra_depth.clone(),
        });
    }
}

fn notify_depth_primary_locked(g: &QueueState, depth: usize) {
    if let Some(ref primary) = g.on_depth_changed {
        if let Some(ref tx) = g.depth_tx {
            let _ = tx.send(DepthNotice {
                depth,
                primary: Some(Arc::clone(primary)),
                extras: Vec::new(),
            });
        }
    }
}

fn abort_with_reason_locked(shared: &QueueShared, g: &mut QueueState, outcome: &str, detail: &str) {
    g.current_aborted = true;
    if g.current_abort_outcome.is_empty() {
        g.current_abort_outcome = outcome.to_string();
        g.current_abort_detail = detail.to_string();
    }
    if let Some(ref p) = g.player {
        if g.panicked {
            p.as_player().panic_stop();
        } else {
            p.as_player().stop();
        }
    }
    if let Some(ref ap) = g.active_player {
        if g.player.as_ref().is_none_or(|p| !ap.same_instance(p)) {
            if g.panicked {
                ap.as_player().panic_stop();
            } else {
                ap.as_player().stop();
            }
        }
    }
    shared.cond.notify_all();
    {
        let mut seq = shared.stop_playback_mu.lock();
        *seq = seq.wrapping_add(1);
        shared.stop_playback_cond.notify_all();
    }
}

fn dispatcher_loop(shared: &QueueShared) {
    while let Some((item, depth)) = pop_next(shared) {
        process_item(shared, item, depth);
    }
}

fn pop_next(shared: &QueueShared) -> Option<(Item, usize)> {
    let mut g = shared.mu.lock();
    loop {
        if g.closed {
            return None;
        }
        if g.paused || g.mic_paused {
            shared.cond.wait(&mut g);
            continue;
        }

        if (!g.events_queue.is_empty() || !g.chat_queue.is_empty()) && g.mic_gate_fn.is_some() {
            let func = g.mic_gate_fn.clone().expect("checked is_some");
            let seq = g.mic_gate_seq;
            drop(g);
            let gated = func();
            g = shared.mu.lock();
            if g.closed {
                return None;
            }
            // Re-evaluate instead of latching mic_paused if sync_mic_gate_state() or
            // set_mic_gate_func() updated state concurrently.
            if g.mic_gate_seq != seq || g.paused || g.mic_paused {
                continue;
            }
            if gated {
                g.mic_paused = true;
                shared.cond.wait(&mut g);
                continue;
            }
        }

        // 1. Pop from Events / Paid tier (Tier 0) - NEVER dropped for staleness.
        if let Some(item) = g.events_queue.pop_front() {
            g.current_item = Some(item.clone());
            g.current_aborted = false;
            g.current_abort_outcome.clear();
            g.current_abort_detail.clear();
            let depth = g.events_queue.len() + g.chat_queue.len();
            notify_depth_locked(&g, depth);
            return Some((item, depth));
        }

        // 2. Pop from Chat tier (Tier 1) - dropped if older than max_age (D30).
        if !g.chat_queue.is_empty() {
            let cfg_fn = g.cfg_fn.clone();
            drop(g);
            let cfg = cfg_fn();
            g = shared.mu.lock();
            if g.closed {
                return None;
            }
            if g.paused || g.mic_paused || g.chat_queue.is_empty() || !g.events_queue.is_empty() {
                continue;
            }

            let max_age = if cfg.queue.max_age_seconds > 0 {
                Duration::from_secs(cfg.queue.max_age_seconds as u64)
            } else {
                Duration::from_secs(DEFAULT_MAX_AGE_SECS)
            };

            let item = g.chat_queue.pop_front().expect("checked non-empty");
            let age = item
                .enqueued_at
                .map(|t| t.elapsed())
                .unwrap_or(Duration::ZERO);
            if age > max_age {
                let depth = g.events_queue.len() + g.chat_queue.len();
                notify_depth_locked(&g, depth);
                let outcome_fn = g.on_item_outcome.clone();
                drop(g);
                if let Some(cb) = outcome_fn {
                    cb(
                        &item,
                        false,
                        "dropped_stale",
                        &format!(
                            "Exceeded {}s queue staleness TTL (waited {:.1}s)",
                            max_age.as_secs(),
                            age.as_secs_f64()
                        ),
                    );
                }
                g = shared.mu.lock();
                continue;
            }

            g.current_item = Some(item.clone());
            g.current_aborted = false;
            g.current_abort_outcome.clear();
            g.current_abort_detail.clear();
            let depth = g.events_queue.len() + g.chat_queue.len();
            notify_depth_locked(&g, depth);
            return Some((item, depth));
        }

        shared.cond.wait(&mut g);
    }
}

struct ProcessGuard<'a> {
    shared: &'a QueueShared,
    item: Item,
    on_finished: Option<ItemCallback>,
    extra_finished: Vec<ItemCallback>,
    on_outcome: Option<OutcomeCallback>,
    synth_or_play_err: String,
}

impl Drop for ProcessGuard<'_> {
    fn drop(&mut self) {
        let (aborted, mut abort_outcome, mut abort_detail, panicked) = {
            let mut g = self.shared.mu.lock();
            let aborted = g.current_aborted || g.closed;
            let abort_outcome = std::mem::take(&mut g.current_abort_outcome);
            let abort_detail = std::mem::take(&mut g.current_abort_detail);
            let panicked = g.panicked;
            g.current_item = None;
            g.active_player = None;
            g.current_aborted = false;
            (aborted, abort_outcome, abort_detail, panicked)
        };

        if let Some(ref cb) = self.on_outcome {
            if aborted {
                if abort_outcome.is_empty() {
                    if panicked {
                        abort_outcome = "dropped_panic".to_string();
                        abort_detail = "Aborted by Emergency Panic Mute".to_string();
                    } else {
                        abort_outcome = "skipped".to_string();
                        abort_detail = "Aborted during playback".to_string();
                    }
                }
                cb(&self.item, false, &abort_outcome, &abort_detail);
            } else if !self.synth_or_play_err.is_empty() {
                cb(&self.item, false, "error_tts", &self.synth_or_play_err);
            } else {
                cb(&self.item, true, "spoken", "");
            }
        }

        if let Some(ref cb) = self.on_finished {
            cb(&self.item);
        }
        for ex in &self.extra_finished {
            ex(&self.item);
        }
    }
}

fn process_item(shared: &QueueShared, item: Item, depth: usize) {
    let (
        on_started,
        extra_started,
        on_finished,
        extra_finished,
        on_outcome,
        engine,
        audio_cache,
        default_player,
        resolver,
        cfg_fn,
    ) = {
        let g = shared.mu.lock();
        (
            g.on_item_started.clone(),
            g.extra_started.clone(),
            g.on_item_finished.clone(),
            g.extra_finished.clone(),
            g.on_item_outcome.clone(),
            g.engine.clone(),
            g.audio_cache.clone(),
            g.player.clone(),
            g.player_resolver.clone(),
            g.cfg_fn.clone(),
        )
    };

    let cfg = cfg_fn();

    let mut guard = ProcessGuard {
        shared,
        item,
        on_finished,
        extra_finished,
        on_outcome,
        synth_or_play_err: String::new(),
    };

    // Calculate base speed, falling back to global_chat_rules.default_speed (or 1.0).
    let mut speed = guard.item.speed;
    if speed <= 0.0 {
        speed = if cfg.global_chat_rules.default_speed > 0.0 {
            cfg.global_chat_rules.default_speed
        } else {
            1.0
        };
    }

    // Apply fast catchup multiplier when pending depth meets threshold.
    let catchup_threshold = if cfg.queue.catchup_threshold > 0 {
        cfg.queue.catchup_threshold as usize
    } else {
        DEFAULT_CATCHUP_THRESHOLD
    };
    let catchup_speed = if cfg.queue.catchup_speed > 0.0 {
        cfg.queue.catchup_speed
    } else {
        DEFAULT_CATCHUP_SPEED
    };
    if depth >= catchup_threshold {
        speed *= catchup_speed;
    }
    guard.item.speed = speed;

    if let Some(ref cb) = on_started {
        cb(&guard.item);
    }
    for ex in &extra_started {
        ex(&guard.item);
    }

    if guard.item.text.is_empty() {
        return;
    }

    let player = {
        let target_out = guard.item.output_id.trim();
        if !target_out.is_empty() {
            let Some(ref res_fn) = resolver else {
                guard.synth_or_play_err = format!("audio output {target_out:?} unavailable");
                return;
            };
            match res_fn(target_out) {
                Ok(p) => Some(p),
                Err(e) => {
                    guard.synth_or_play_err = format!("audio output {target_out:?} error: {e}");
                    return;
                }
            }
        } else {
            default_player
        }
    };
    shared.mu.lock().active_player.clone_from(&player);

    let Some(ref eng_handle) = engine else {
        tracing::debug!("synthesis skipped: TTS engine is None");
        return;
    };

    tracing::debug!(
        text = %guard.item.text,
        voice = %guard.item.voice_id,
        speed,
        "synthesizing speech"
    );

    let needs_translation_chime = guard
        .item
        .event
        .as_ref()
        .is_some_and(|e| !e.translated_text.trim().is_empty())
        && cfg.translation.play_chime_before_speak;

    let spatial_opts = if cfg.audio.spatial_audio.enabled {
        guard.item.spatial.map(|position| SpatialOptions {
            position,
            room_ambience: cfg.audio.spatial_audio.room_ambience,
            gain: 1.0,
        })
    } else {
        None
    };

    if let Some(stream_eng) = eng_handle.as_streaming() {
        let ok = dispatch_streaming(
            shared,
            stream_eng,
            player.as_ref(),
            &guard.item,
            speed,
            &cfg,
            needs_translation_chime,
            spatial_opts,
            &mut guard.synth_or_play_err,
        );
        if !ok {
            return;
        }
    } else {
        let ok = dispatch_non_streaming(
            shared,
            eng_handle.as_engine(),
            audio_cache.as_deref(),
            player.as_ref(),
            &guard.item,
            speed,
            &cfg,
            needs_translation_chime,
            spatial_opts,
            &mut guard.synth_or_play_err,
        );
        if !ok {
            return;
        }
    }

    let Some(player) = player else {
        return;
    };

    // Wait for playback completion or interruption.
    loop {
        let aborted = {
            let g = shared.mu.lock();
            g.current_aborted || g.closed
        };
        if aborted || !player.as_player().is_playing() {
            break;
        }

        let mut seq = shared.stop_playback_mu.lock();
        let before = *seq;
        shared
            .stop_playback_cond
            .wait_for(&mut seq, PLAYBACK_POLL_INTERVAL);
        if *seq != before {
            return;
        }
    }
}

fn is_aborted(shared: &QueueShared) -> bool {
    let g = shared.mu.lock();
    g.current_aborted || g.closed || g.panicked
}

fn submit_playback(
    shared: &QueueShared,
    player: &PlayerHandle,
    mark_boundary: bool,
    play_fn: impl FnOnce() -> Result<(), tc_audio::AudioError>,
) -> Result<(), PlaybackError> {
    let start_epoch = {
        let g = shared.mu.lock();
        if g.current_aborted || g.closed || g.panicked {
            return Err(PlaybackError::Aborted);
        }
        shared.panic_epoch.load(Ordering::Acquire)
    };

    // Run player preparation/submission without holding mu so panic()/skip() stay non-blocking (<50ms).
    if mark_boundary {
        player.as_player().mark_sentence_boundary();
    }
    if let Err(e) = play_fn() {
        return Err(PlaybackError::Other(e.to_string()));
    }

    let g = shared.mu.lock();
    let aborted_now = g.current_aborted
        || g.closed
        || g.panicked
        || shared.panic_epoch.load(Ordering::Acquire) != start_epoch;
    if aborted_now {
        if g.panicked {
            player.as_player().panic_stop();
        } else {
            player.as_player().stop();
        }
        return Err(PlaybackError::Aborted);
    }
    Ok(())
}

struct AudioChunk {
    samples: Vec<f32>,
    rate: i32,
}

#[allow(clippy::too_many_arguments)]
fn dispatch_streaming(
    shared: &QueueShared,
    stream_eng: &dyn StreamingEngine,
    player: Option<&PlayerHandle>,
    item: &Item,
    speed: f32,
    cfg: &Config,
    needs_translation_chime: bool,
    spatial_opts: Option<SpatialOptions>,
    synth_or_play_err: &mut String,
) -> bool {
    let effective_pitch = clamp_pitch_semitones(item.pitch + custom_blend_pitch(&item.voice_id));
    let mut chunk_count = 0usize;
    let mut started_playing = false;
    let mut aborted_during_play = false;
    let mut pre_buffer_chunks: Vec<AudioChunk> = Vec::new();
    let mut pre_buffer_samples = 0usize;
    let mut pre_buffer_sr = DEFAULT_PREBUFFER_SAMPLE_RATE;
    let mut spatial_proc: Option<SpatialProcessor> = None;
    let mut spatial_proc_sr = 0i32;

    let mut play_chunk = |samples: &[f32], sample_rate: i32| -> Result<(), PlaybackError> {
        let Some(p) = player else {
            return Ok(());
        };
        if is_aborted(shared) {
            return Err(PlaybackError::Aborted);
        }
        if let Some(ref opts) = spatial_opts {
            let (prep_samples, sr) = prepare_spatial_pcm(samples, sample_rate)
                .map_err(|e| PlaybackError::Other(e.to_string()))?;
            if let Some(sp) = p.as_stereo() {
                if let Some(ref mut proc_ref) = spatial_proc {
                    if spatial_proc_sr != sr {
                        let prev_tail = proc_ref.flush();
                        if !prev_tail.is_empty() {
                            let prev_sr = spatial_proc_sr;
                            submit_playback(shared, p, false, || {
                                sp.play_stereo(&prev_tail, prev_sr)
                            })?;
                        }
                        spatial_proc = None;
                    }
                }
                if spatial_proc.is_none() {
                    spatial_proc = Some(SpatialProcessor::new(sr, opts));
                    spatial_proc_sr = sr;
                }
                let stereo = spatial_proc
                    .as_mut()
                    .expect("initialized above")
                    .process(&prep_samples);
                return submit_playback(shared, p, true, || sp.play_stereo(&stereo, sr));
            }
            let play_opts = PlayOptions {
                gain: 1.0,
                pan: 0.0,
                spatial: Some(*opts),
            };
            return submit_playback(shared, p, true, || {
                p.as_player()
                    .play_with_options(&prep_samples, sr, &play_opts)
            });
        }
        submit_playback(shared, p, true, || p.as_player().play(samples, sample_rate))
    };

    let err = stream_eng.synthesize_stream(
        &item.text,
        &item.voice_id,
        speed,
        &mut |raw_samples, rate_u32| {
            if is_aborted(shared) {
                tracing::debug!("playback aborted during streaming synthesis");
                return false;
            }
            if raw_samples.is_empty() {
                return true;
            }
            chunk_count += 1;
            if player.is_none() {
                tracing::debug!("playback skipped: audio player is None");
                return false;
            }
            let sample_rate = rate_u32 as i32;
            if sample_rate > 0 {
                pre_buffer_sr = sample_rate;
            }

            let pitched_storage: Vec<f32>;
            let chunk_samples: &[f32] = if effective_pitch != 0.0 {
                pitched_storage = shift_pitch_semitones(raw_samples, sample_rate, effective_pitch);
                &pitched_storage
            } else {
                raw_samples
            };

            let samples: Vec<f32> = if chunk_count == 1 && needs_translation_chime {
                let chime = translation_chime_for_rate(shared, cfg, pre_buffer_sr);
                if !chime.is_empty() {
                    let mut combined = Vec::with_capacity(chime.len() + chunk_samples.len());
                    combined.extend_from_slice(&chime);
                    combined.extend_from_slice(chunk_samples);
                    combined
                } else {
                    chunk_samples.to_vec()
                }
            } else {
                chunk_samples.to_vec()
            };

            // Pre-buffer ~0.9s before starting playback so short openings don't underrun.
            let min_pre_buffer_samples = (pre_buffer_sr * 9 / 10).max(0) as usize;
            if !started_playing {
                pre_buffer_samples += samples.len();
                pre_buffer_chunks.push(AudioChunk {
                    samples,
                    rate: sample_rate,
                });
                if pre_buffer_samples >= min_pre_buffer_samples {
                    started_playing = true;
                    let buffered = std::mem::take(&mut pre_buffer_chunks);
                    for ch in &buffered {
                        match play_chunk(&ch.samples, ch.rate) {
                            Ok(()) => {}
                            Err(PlaybackError::Aborted) => {
                                aborted_during_play = true;
                                return false;
                            }
                            Err(PlaybackError::Other(msg)) => {
                                *synth_or_play_err = format!("audio play error: {msg}");
                                return false;
                            }
                        }
                    }
                }
                return true;
            }

            match play_chunk(&samples, sample_rate) {
                Ok(()) => true,
                Err(PlaybackError::Aborted) => {
                    aborted_during_play = true;
                    false
                }
                Err(PlaybackError::Other(msg)) => {
                    *synth_or_play_err = format!("audio play error: {msg}");
                    false
                }
            }
        },
    );

    if aborted_during_play {
        return false;
    }
    if err.is_err() || chunk_count == 0 {
        if let Err(e) = err {
            *synth_or_play_err = format!("synthesis error: {e}");
        } else {
            *synth_or_play_err = "synthesis returned no audio samples".to_string();
        }
        return false;
    }

    if !started_playing && !pre_buffer_chunks.is_empty() && player.is_some() {
        for ch in &pre_buffer_chunks {
            match play_chunk(&ch.samples, ch.rate) {
                Ok(()) => {}
                Err(PlaybackError::Aborted) => return false,
                Err(PlaybackError::Other(msg)) => {
                    *synth_or_play_err = format!("audio play error: {msg}");
                    return false;
                }
            }
        }
    }

    if !is_aborted(shared) {
        if let (Some(ref mut proc_ref), Some(p)) = (spatial_proc, player) {
            if let Some(sp) = p.as_stereo() {
                let tail = proc_ref.flush();
                if !tail.is_empty() {
                    match submit_playback(shared, p, false, || {
                        sp.play_stereo(&tail, spatial_proc_sr)
                    }) {
                        Ok(()) => {}
                        Err(PlaybackError::Aborted) => return false,
                        Err(PlaybackError::Other(msg)) => {
                            *synth_or_play_err = format!("audio play error: {msg}");
                            return false;
                        }
                    }
                }
            }
        }
    }

    true
}

#[allow(clippy::too_many_arguments)]
fn dispatch_non_streaming(
    shared: &QueueShared,
    engine: &dyn Engine,
    audio_cache: Option<&AudioCache>,
    player: Option<&PlayerHandle>,
    item: &Item,
    speed: f32,
    cfg: &Config,
    needs_translation_chime: bool,
    spatial_opts: Option<SpatialOptions>,
    synth_or_play_err: &mut String,
) -> bool {
    let effective_pitch = clamp_pitch_semitones(item.pitch + custom_blend_pitch(&item.voice_id));
    let active_cache = if effective_pitch == 0.0 {
        audio_cache
    } else {
        None
    };
    let model_tag = engine.provider();
    let (mut samples, sample_rate) = if let Some(hit) =
        active_cache.and_then(|c| c.get(&item.voice_id, speed, &item.text, &model_tag))
    {
        (hit.samples.to_vec(), hit.sample_rate as i32)
    } else {
        match engine.synthesize(&item.text, &item.voice_id, speed) {
            Ok((s, sr)) if !s.is_empty() => {
                if let Some(cache) = active_cache {
                    if let Err(e) = cache.record_and_maybe_store(
                        &item.voice_id,
                        speed,
                        &item.text,
                        &model_tag,
                        &s,
                        sr,
                        item.is_alert_template,
                    ) {
                        tracing::warn!(error = %e, "audio cache store failed");
                    }
                }
                let final_samples = if effective_pitch != 0.0 {
                    shift_pitch_semitones(&s, sr as i32, effective_pitch)
                } else {
                    s
                };
                (final_samples, sr as i32)
            }
            Ok(_) => {
                *synth_or_play_err = "synthesis returned empty samples".to_string();
                return false;
            }
            Err(e) => {
                *synth_or_play_err = format!("synthesis error: {e}");
                return false;
            }
        }
    };

    if is_aborted(shared) {
        tracing::debug!("playback aborted: item cancelled during synthesis");
        return false;
    }

    let Some(p) = player else {
        tracing::debug!("playback skipped: audio player is None");
        return false;
    };

    if needs_translation_chime {
        let chime = translation_chime_for_rate(shared, cfg, sample_rate);
        if !chime.is_empty() {
            let mut combined = Vec::with_capacity(chime.len() + samples.len());
            combined.extend_from_slice(&chime);
            combined.extend_from_slice(&samples);
            samples = combined;
        }
    }

    let play_res = if let Some(ref opts) = spatial_opts {
        let (prep_samples, sr) = match prepare_spatial_pcm(&samples, sample_rate) {
            Ok(pair) => pair,
            Err(e) => {
                *synth_or_play_err = format!("audio play error: {e}");
                return false;
            }
        };
        let play_opts = PlayOptions {
            gain: 1.0,
            pan: 0.0,
            spatial: Some(*opts),
        };
        submit_playback(shared, p, true, || {
            p.as_player()
                .play_with_options(&prep_samples, sr, &play_opts)
        })
    } else {
        submit_playback(shared, p, true, || {
            p.as_player().play(&samples, sample_rate)
        })
    };

    match play_res {
        Ok(()) => true,
        Err(PlaybackError::Aborted) => false,
        Err(PlaybackError::Other(msg)) => {
            *synth_or_play_err = format!("audio play error: {msg}");
            false
        }
    }
}

fn translation_chime_for_rate(shared: &QueueShared, cfg: &Config, target_rate: i32) -> Vec<f32> {
    if !cfg.translation.play_chime_before_speak {
        return Vec::new();
    }
    let (samples, rate) = match shared
        .translation_chime_cache
        .resolve_translation_chime(&cfg.translation.chime_sound_path)
    {
        Ok((s, r)) if !s.is_empty() => (s.to_vec(), r),
        Ok(_) => {
            let (s, r) = default_translation_chime_samples();
            (s.to_vec(), r)
        }
        Err(e) => {
            tracing::warn!(error = %e, "custom translation chime load failed, using default");
            let (s, r) = default_translation_chime_samples();
            (s.to_vec(), r)
        }
    };
    if target_rate > 0 && rate > 0 && target_rate != rate {
        resample_pcm(&samples, rate, target_rate)
    } else {
        samples
    }
}

fn matches_platform_and_user(ev: &Event, platform: &str, target_user_id: &str) -> bool {
    if !ev.platform.eq_ignore_ascii_case(platform) {
        return false;
    }
    ev.user_id.eq_ignore_ascii_case(target_user_id)
        || ev.user_name.eq_ignore_ascii_case(target_user_id)
}

fn filter_out(queue: &mut VecDeque<Item>, removed: &mut Vec<Item>, pred: impl Fn(&Item) -> bool) {
    let mut kept = VecDeque::with_capacity(queue.len());
    while let Some(it) = queue.pop_front() {
        if pred(&it) {
            removed.push(it);
        } else {
            kept.push_back(it);
        }
    }
    *queue = kept;
}
