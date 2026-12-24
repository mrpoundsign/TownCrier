//! Unit and concurrency stress tests ported 1:1 from Go `pkg/queue/queue_test.go`.

use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::{mpsc, Arc, Once};
use std::thread;
use std::time::{Duration, Instant};

use parking_lot::{Condvar, Mutex};
use tc_audio::{
    AudioError, FallbackListener, PlayOptions, Player, SoftwarePlayer, SpatialPosition,
    StereoPlayer,
};
use tc_chat::Event;
use tc_config::Config;
use tc_tts::{Engine, Result as TtsResult, StreamCallback, StreamingEngine};

use crate::{ConfigFn, EngineHandle, Item, PlayerHandle, Queue};

fn cfg_fn(cfg: Config) -> Option<ConfigFn> {
    let shared = Arc::new(cfg);
    Some(Arc::new(move || Arc::clone(&shared)))
}

#[derive(Default)]
struct MockPlayerInner {
    samples: Vec<f32>,
}

#[derive(Default)]
struct MockPlayer {
    inner: Mutex<MockPlayerInner>,
    playing: AtomicBool,
    paused: AtomicBool,
    stop_count: AtomicI32,
    pause_count: AtomicI32,
    resume_sentence_count: AtomicI32,
    boundary_count: AtomicI32,
}

impl MockPlayer {
    fn new() -> Arc<Self> {
        Arc::new(Self::default())
    }

    fn samples_len(&self) -> usize {
        self.inner.lock().samples.len()
    }

    fn samples_snapshot(&self) -> Vec<f32> {
        self.inner.lock().samples.clone()
    }
}

impl Player for MockPlayer {
    fn play(&self, samples: &[f32], _sample_rate: i32) -> Result<(), AudioError> {
        self.inner.lock().samples.extend_from_slice(samples);
        Ok(())
    }

    fn play_with_options(
        &self,
        samples: &[f32],
        sample_rate: i32,
        _opts: &PlayOptions,
    ) -> Result<(), AudioError> {
        self.play(samples, sample_rate)
    }

    fn pause(&self) {
        self.paused.store(true, Ordering::Release);
        self.pause_count.fetch_add(1, Ordering::AcqRel);
    }

    fn resume(&self) {
        self.paused.store(false, Ordering::Release);
    }

    fn resume_from_sentence_start(&self) {
        self.paused.store(false, Ordering::Release);
        self.resume_sentence_count.fetch_add(1, Ordering::AcqRel);
    }

    fn rewind_sentence(&self) {}

    fn is_paused(&self) -> bool {
        self.paused.load(Ordering::Acquire)
    }

    fn mark_sentence_boundary(&self) {
        self.boundary_count.fetch_add(1, Ordering::AcqRel);
    }

    fn stop(&self) {
        self.stop_count.fetch_add(1, Ordering::AcqRel);
        self.playing.store(false, Ordering::Release);
        self.paused.store(false, Ordering::Release);
        self.inner.lock().samples.clear();
    }

    fn panic_stop(&self) {
        self.stop();
    }

    fn reset_panic(&self) {
        self.playing.store(false, Ordering::Release);
        self.paused.store(false, Ordering::Release);
    }

    fn switch_device(&self, _target_device_id_hex: &str) -> Result<(), AudioError> {
        Ok(())
    }

    fn set_volume(&self, _vol: f32) {}

    fn volume(&self) -> f32 {
        1.0
    }

    fn is_playing(&self) -> bool {
        self.playing.load(Ordering::Acquire)
    }

    fn close(&self) -> Result<(), AudioError> {
        Ok(())
    }

    fn set_fallback_listener(&self, _listener: Option<FallbackListener>) {}
}

#[derive(Default)]
struct MockEngineInner {
    synthesized: Vec<String>,
    speeds: Vec<f32>,
    synth_latency: Duration,
}

#[derive(Default)]
struct MockEngine {
    inner: Mutex<MockEngineInner>,
}

impl MockEngine {
    fn new() -> Arc<Self> {
        Arc::new(Self::default())
    }

    fn with_latency(lat: Duration) -> Arc<Self> {
        Arc::new(Self {
            inner: Mutex::new(MockEngineInner {
                synth_latency: lat,
                ..Default::default()
            }),
        })
    }

    fn first_speed(&self) -> Option<f32> {
        self.inner.lock().speeds.first().copied()
    }
}

impl Engine for MockEngine {
    fn synthesize(&self, text: &str, _voice_id: &str, speed: f32) -> TtsResult<(Vec<f32>, u32)> {
        let lat = {
            let mut g = self.inner.lock();
            g.synthesized.push(text.to_string());
            g.speeds.push(speed);
            g.synth_latency
        };
        if !lat.is_zero() {
            thread::sleep(lat);
        }
        Ok((vec![0.1, 0.2, 0.3], 24000))
    }

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".to_string()]
    }

    fn num_speakers(&self) -> usize {
        1
    }

    fn close(&self) -> TtsResult<()> {
        Ok(())
    }
}

// -------------------------------------------------------------------------
// 1. TestQueuePriority
// -------------------------------------------------------------------------
#[test]
fn queue_priority() {
    let player = MockPlayer::new();
    let engine = MockEngine::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(player.clone())),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    );

    q.pause();

    q.enqueue(Item {
        id: "chat-1".to_string(),
        text: "chat message 1".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();

    q.enqueue(Item {
        id: "sub-1".to_string(),
        text: "user subscribed!".to_string(),
        priority: 0,
        ..Default::default()
    })
    .unwrap();

    assert_eq!(q.depth(), 2, "expected depth 2");

    let (tx, rx) = mpsc::channel::<String>();
    let player_for_cb = player.clone();
    q.set_on_item_finished(Some(Arc::new(move |item| {
        let _ = tx.send(item.id.clone());
        player_for_cb.stop();
    })));

    q.resume();

    let first = rx
        .recv_timeout(Duration::from_secs(2))
        .expect("timed out waiting for first item");
    let second = rx
        .recv_timeout(Duration::from_secs(2))
        .expect("timed out waiting for second item");

    assert_eq!(
        vec![first, second],
        vec!["sub-1".to_string(), "chat-1".to_string()]
    );
    q.close();
}

// -------------------------------------------------------------------------
// 2. TestQueueStalenessD30
// -------------------------------------------------------------------------
#[test]
fn queue_staleness_d30() {
    let player = MockPlayer::new();
    let engine = MockEngine::new();
    let mut cfg = Config::default();
    cfg.queue.max_age_seconds = 1;

    let q = Queue::new(
        Some(PlayerHandle::from_player(player.clone())),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(cfg),
    );

    q.pause();

    let stale_time = Instant::now() - Duration::from_secs(2);
    q.enqueue(Item {
        id: "stale-chat".to_string(),
        text: "this chat is stale".to_string(),
        priority: 1,
        enqueued_at: Some(stale_time),
        ..Default::default()
    })
    .unwrap();

    q.enqueue(Item {
        id: "old-event".to_string(),
        text: "this event is old but preserved".to_string(),
        priority: 0,
        enqueued_at: Some(stale_time),
        ..Default::default()
    })
    .unwrap();

    q.enqueue(Item {
        id: "fresh-chat".to_string(),
        text: "this chat is fresh".to_string(),
        priority: 1,
        enqueued_at: Some(Instant::now()),
        ..Default::default()
    })
    .unwrap();

    let (tx, rx) = mpsc::channel::<String>();
    let (stale_tx, stale_rx) = mpsc::channel::<String>();
    q.set_on_item_outcome(Some(Arc::new(move |item, spoken, outcome, _| {
        if !spoken && outcome == "dropped_stale" {
            let _ = stale_tx.send(item.id.clone());
        }
    })));
    let player_cb = player.clone();
    q.set_on_item_finished(Some(Arc::new(move |item| {
        let _ = tx.send(item.id.clone());
        player_cb.stop();
    })));

    q.resume();

    let finished = vec![
        rx.recv_timeout(Duration::from_secs(2))
            .expect("timed out waiting for item 1"),
        rx.recv_timeout(Duration::from_secs(2))
            .expect("timed out waiting for item 2"),
    ];
    assert!(
        !finished.iter().any(|id| id == "stale-chat"),
        "stale chat message was processed: {finished:?}"
    );
    assert_eq!(finished, vec!["old-event", "fresh-chat"]);
    assert_eq!(
        stale_rx
            .recv_timeout(Duration::from_secs(1))
            .expect("expected dropped_stale outcome"),
        "stale-chat"
    );
    q.close();
}

// -------------------------------------------------------------------------
// 3. TestQueueModerationCancel
// -------------------------------------------------------------------------
#[test]
fn queue_moderation_cancel() {
    let player = MockPlayer::new();
    let engine = MockEngine::with_latency(Duration::from_millis(50));
    let q = Queue::new(
        Some(PlayerHandle::from_player(player)),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    );
    q.pause();

    q.enqueue(Item {
        id: "msg-1".to_string(),
        event: Some(Event {
            platform: "twitch".to_string(),
            user_id: "bad_user".to_string(),
            id: "msg-1".to_string(),
            ..Default::default()
        }),
        text: "bad message 1".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();
    q.enqueue(Item {
        id: "msg-2".to_string(),
        event: Some(Event {
            platform: "twitch".to_string(),
            user_id: "bad_user".to_string(),
            id: "msg-2".to_string(),
            ..Default::default()
        }),
        text: "bad message 2".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();
    q.enqueue(Item {
        id: "msg-3".to_string(),
        event: Some(Event {
            platform: "twitch".to_string(),
            user_id: "good_user".to_string(),
            id: "msg-3".to_string(),
            ..Default::default()
        }),
        text: "good message".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();

    q.cancel_user("twitch", "bad_user");
    assert_eq!(q.depth(), 1, "expected depth 1 after user cancellation");

    q.cancel_message("msg-3");
    assert_eq!(q.depth(), 0, "expected depth 0 after message cancellation");

    // Also cover cancel_all_for_platform
    q.enqueue(Item {
        id: "yt-1".to_string(),
        event: Some(Event {
            platform: "youtube".to_string(),
            user_id: "u1".to_string(),
            ..Default::default()
        }),
        text: "hi".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();
    q.enqueue(Item {
        id: "tw-1".to_string(),
        event: Some(Event {
            platform: "twitch".to_string(),
            user_id: "u2".to_string(),
            ..Default::default()
        }),
        text: "hello".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();
    q.cancel_all_for_platform("YOUTUBE");
    assert_eq!(q.depth(), 1);
    q.close();
}

// -------------------------------------------------------------------------
// 4. TestQueuePanicMute
// -------------------------------------------------------------------------
#[test]
fn queue_panic_mute() {
    let player = MockPlayer::new();
    let engine = MockEngine::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(player.clone())),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    );

    q.pause();
    for i in 0..5 {
        q.enqueue(Item {
            id: ((b'a' + i) as char).to_string(),
            text: "message".to_string(),
            priority: 1,
            ..Default::default()
        })
        .unwrap();
    }
    assert_eq!(q.depth(), 5);

    q.panic();
    assert!(q.is_panicked(), "expected panicked state after panic()");
    assert_eq!(q.depth(), 0, "expected depth 0 after panic()");
    assert!(
        player.stop_count.load(Ordering::Acquire) > 0,
        "expected player.stop() to be called on panic()"
    );

    q.enqueue(Item {
        id: "ignored".to_string(),
        text: "should drop".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();
    assert_eq!(q.depth(), 0, "item enqueued during panic must be dropped");

    assert!(
        !q.toggle_panic(),
        "toggle_panic should return false when clearing panic"
    );
    assert!(!q.is_panicked() && !q.is_paused());
    q.close();
}

// -------------------------------------------------------------------------
// 5. TestQueueFastCatchup
// -------------------------------------------------------------------------
#[test]
fn queue_fast_catchup() {
    let player = MockPlayer::new();
    let engine = MockEngine::new();
    let mut cfg = Config::default();
    cfg.global_chat_rules.default_speed = 1.2;
    cfg.queue.catchup_threshold = 5;
    cfg.queue.catchup_speed = 1.3;

    let q = Queue::new(
        Some(PlayerHandle::from_player(player)),
        Some(EngineHandle::from_engine(engine.clone())),
        cfg_fn(cfg),
    );
    q.pause();

    for i in 0..6 {
        q.enqueue(Item {
            id: ((b'1' + i) as char).to_string(),
            text: "message".to_string(),
            speed: 0.0,
            priority: 1,
            ..Default::default()
        })
        .unwrap();
    }

    let started_speed = Arc::new(Mutex::new(0.0_f32));
    let started_speed_cb = Arc::clone(&started_speed);
    let once = Arc::new(Once::new());
    let once_cb = Arc::clone(&once);
    q.set_on_item_started(Some(Arc::new(move |item| {
        once_cb.call_once(|| {
            *started_speed_cb.lock() = item.speed;
        });
    })));

    let (tx, rx) = mpsc::channel::<()>();
    let tx_cb = Mutex::new(Some(tx));
    q.set_on_item_finished(Some(Arc::new(move |_| {
        if let Some(sender) = tx_cb.lock().take() {
            let _ = sender.send(());
        }
    })));

    q.resume();
    rx.recv_timeout(Duration::from_secs(2))
        .expect("timed out waiting for catchup item");

    let first_speed = engine.first_speed().unwrap_or(0.0);
    assert!(
        (1.55..=1.57).contains(&first_speed),
        "expected fast catchup speed ~1.56 (1.2 * 1.3), got {first_speed}"
    );
    let got_started = *started_speed.lock();
    assert!(
        (1.55..=1.57).contains(&got_started),
        "expected on_item_started item.speed ~1.56, got {got_started}"
    );
    q.close();
}

// -------------------------------------------------------------------------
// 6. TestQueuePauseResume
// -------------------------------------------------------------------------
#[test]
fn queue_pause_resume() {
    let player = MockPlayer::new();
    let engine = MockEngine::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(player)),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    );

    q.pause();
    assert!(q.is_paused());

    q.enqueue(Item {
        id: "msg-1".to_string(),
        text: "test".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();

    thread::sleep(Duration::from_millis(50));
    assert_eq!(q.depth(), 1, "item must remain queued while paused");

    let (tx, rx) = mpsc::channel::<()>();
    q.set_on_item_finished(Some(Arc::new(move |_| {
        let _ = tx.send(());
    })));

    q.resume();
    assert!(!q.is_paused());
    rx.recv_timeout(Duration::from_secs(2))
        .expect("timed out waiting for item after resume");
    q.close();
}

// -------------------------------------------------------------------------
// 7. TestQueueMidSpeechPauseResume
// -------------------------------------------------------------------------
#[test]
fn queue_mid_speech_pause_resume() {
    let player = MockPlayer::new();
    let engine = MockEngine::with_latency(Duration::from_millis(10));
    let q = Queue::new(
        Some(PlayerHandle::from_player(player.clone())),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    );

    let (started_tx, started_rx) = mpsc::channel::<()>();
    let player_cb = player.clone();
    q.set_on_item_started(Some(Arc::new(move |_| {
        player_cb.playing.store(true, Ordering::Release);
        let _ = started_tx.send(());
    })));

    q.enqueue(Item {
        id: "msg-mid-pause".to_string(),
        text: "Pause me mid speech please".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();

    started_rx
        .recv_timeout(Duration::from_secs(2))
        .expect("timed out waiting for item to start");

    thread::sleep(Duration::from_millis(20));

    q.pause();
    assert!(q.is_paused());
    assert!(player.is_paused());

    q.rewind_sentence();

    q.resume();
    assert!(!q.is_paused());
    assert!(!player.is_paused());

    player.playing.store(false, Ordering::Release);
    q.close();
}

struct MockStreamingEngine {
    clauses: Vec<Vec<f32>>,
}

impl Engine for MockStreamingEngine {
    fn synthesize(&self, _text: &str, _voice_id: &str, _speed: f32) -> TtsResult<(Vec<f32>, u32)> {
        Ok((vec![0.1, 0.2, 0.3], 24000))
    }

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".to_string()]
    }

    fn num_speakers(&self) -> usize {
        1
    }

    fn close(&self) -> TtsResult<()> {
        Ok(())
    }
}

impl StreamingEngine for MockStreamingEngine {
    fn synthesize_stream(
        &self,
        _text: &str,
        _voice_id: &str,
        _speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> TtsResult<()> {
        for c in &self.clauses {
            if !on_chunk(c, 24000) {
                break;
            }
        }
        Ok(())
    }
}

// -------------------------------------------------------------------------
// 8. TestQueueStreamingClauses
// -------------------------------------------------------------------------
#[test]
fn queue_streaming_clauses() {
    let player = MockPlayer::new();
    let s_eng = Arc::new(MockStreamingEngine {
        clauses: vec![vec![0.1, 0.2], vec![0.3, 0.4], vec![0.5, 0.6]],
    });
    let q = Queue::new(
        Some(PlayerHandle::from_player(player.clone())),
        Some(EngineHandle::from_streaming(s_eng)),
        cfg_fn(Config::default()),
    );

    let (tx, rx) = mpsc::channel::<()>();
    q.set_on_item_finished(Some(Arc::new(move |_| {
        let _ = tx.send(());
    })));

    q.enqueue(Item {
        id: "stream-1".to_string(),
        text: "Clause one, clause two, clause three.".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();

    rx.recv_timeout(Duration::from_secs(2))
        .expect("timed out waiting for streaming item");

    let last_samples = player.samples_snapshot();
    assert_eq!(last_samples.len(), 6);
    assert_eq!(last_samples[0], 0.1);
    assert_eq!(last_samples[5], 0.6);
    q.close();
}

// -------------------------------------------------------------------------
// 9. TestQueueFlushPendingForActivity
// -------------------------------------------------------------------------
#[test]
fn queue_flush_pending_for_activity() {
    let player = MockPlayer::new();
    let engine = MockEngine::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(player.clone())),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    );

    q.pause();
    q.enqueue(Item {
        id: "1".to_string(),
        text: "first".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();
    q.enqueue(Item {
        id: "2".to_string(),
        text: "second".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();

    let flushed = q.flush_pending_for_activity();
    assert_eq!(flushed, 2);
    assert_eq!(q.depth(), 0);
    assert_eq!(
        player.stop_count.load(Ordering::Acquire),
        0,
        "player.stop() must NOT be called during flush_pending_for_activity"
    );
    q.close();
}

// -------------------------------------------------------------------------
// 10. TestQueueMicGateHoldsDispatchWhileSpeaking
// -------------------------------------------------------------------------
#[test]
fn queue_mic_gate_holds_dispatch_while_speaking() {
    let player = MockPlayer::new();
    let engine = MockEngine::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(player)),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    );

    let gated = Arc::new(AtomicBool::new(true));
    let gated_fn = Arc::clone(&gated);
    q.set_mic_gate_func(Some(Arc::new(move || gated_fn.load(Ordering::Acquire))));

    let (tx, rx) = mpsc::channel::<String>();
    q.set_on_item_started(Some(Arc::new(move |item| {
        let _ = tx.send(item.id.clone());
    })));

    q.enqueue(Item {
        id: "gated-msg-1".to_string(),
        text: "hold until streamer finishes talking".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();

    assert!(
        rx.recv_timeout(Duration::from_millis(60)).is_err(),
        "item must be held while mic gate is active"
    );

    gated.store(false, Ordering::Release);
    q.notify_mic_gate_changed();

    let id = rx
        .recv_timeout(Duration::from_secs(1))
        .expect("timed out waiting for item after mic gate released");
    assert_eq!(id, "gated-msg-1");
    q.close();
}

struct BlockingStreamEngine {
    chunk1_done: (Mutex<bool>, Condvar),
    allow_chunk2: (Mutex<bool>, Condvar),
}

impl BlockingStreamEngine {
    fn new() -> Arc<Self> {
        Arc::new(Self {
            chunk1_done: (Mutex::new(false), Condvar::new()),
            allow_chunk2: (Mutex::new(false), Condvar::new()),
        })
    }

    fn wait_chunk1(&self, timeout: Duration) -> bool {
        let (lock, cv) = &self.chunk1_done;
        let mut done = lock.lock();
        if *done {
            return true;
        }
        cv.wait_for(&mut done, timeout);
        *done
    }

    fn release_chunk2(&self) {
        let (lock, cv) = &self.allow_chunk2;
        *lock.lock() = true;
        cv.notify_all();
    }
}

impl Engine for BlockingStreamEngine {
    fn synthesize(&self, _text: &str, _voice_id: &str, _speed: f32) -> TtsResult<(Vec<f32>, u32)> {
        Ok((vec![0.1], 24000))
    }

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".to_string()]
    }

    fn num_speakers(&self) -> usize {
        1
    }

    fn close(&self) -> TtsResult<()> {
        Ok(())
    }
}

impl StreamingEngine for BlockingStreamEngine {
    fn synthesize_stream(
        &self,
        _text: &str,
        _voice_id: &str,
        _speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> TtsResult<()> {
        let c1 = vec![0.1_f32; 24000];
        on_chunk(&c1, 24000);
        {
            let (lock, cv) = &self.chunk1_done;
            *lock.lock() = true;
            cv.notify_all();
        }
        {
            let (lock, cv) = &self.allow_chunk2;
            let mut allow = lock.lock();
            while !*allow {
                cv.wait(&mut allow);
            }
        }
        let c2 = vec![0.2_f32; 2400];
        on_chunk(&c2, 24000);
        Ok(())
    }
}

// -------------------------------------------------------------------------
// 11. TestQueueMicGatePausesMidSpeechAndResumesSentence
// -------------------------------------------------------------------------
#[test]
fn queue_mic_gate_pauses_mid_speech_and_resumes_sentence() {
    let player = MockPlayer::new();
    player.playing.store(true, Ordering::Release);
    let eng = BlockingStreamEngine::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(player.clone())),
        Some(EngineHandle::from_streaming(eng.clone())),
        cfg_fn(Config::default()),
    );

    let gated = Arc::new(AtomicBool::new(false));
    let gated_fn = Arc::clone(&gated);
    q.set_mic_gate_func(Some(Arc::new(move || gated_fn.load(Ordering::Acquire))));

    let (tx, rx) = mpsc::channel::<()>();
    q.set_on_item_finished(Some(Arc::new(move |_| {
        let _ = tx.send(());
    })));

    q.enqueue(Item {
        id: "mid-1".to_string(),
        text: "Sentence one. Sentence two.".to_string(),
        priority: 1,
        ..Default::default()
    })
    .unwrap();

    assert!(
        eng.wait_chunk1(Duration::from_secs(2)),
        "timed out waiting for chunk 1"
    );

    gated.store(true, Ordering::Release);
    q.notify_mic_gate_changed();

    assert!(
        player.is_paused(),
        "player must pause when mic gate activates"
    );
    assert!(q.is_mic_paused(), "queue.is_mic_paused() must be true");

    eng.release_chunk2();
    let deadline = Instant::now() + Duration::from_secs(1);
    while Instant::now() < deadline && player.boundary_count.load(Ordering::Acquire) < 2 {
        thread::sleep(Duration::from_millis(10));
    }
    assert!(
        player.boundary_count.load(Ordering::Acquire) >= 2,
        "expected second clause to buffer while paused"
    );

    gated.store(false, Ordering::Release);
    q.notify_mic_gate_changed();

    assert!(!player.is_paused());
    assert_eq!(player.resume_sentence_count.load(Ordering::Acquire), 1);

    player.playing.store(false, Ordering::Release);
    rx.recv_timeout(Duration::from_secs(2))
        .expect("timed out waiting for item to finish");
    q.close();
}

// -------------------------------------------------------------------------
// 12. TestQueuePopNextMicGateNoLostWakeupDeterministic
// -------------------------------------------------------------------------
#[test]
fn queue_pop_next_mic_gate_no_lost_wakeup_deterministic() {
    let player = MockPlayer::new();
    let engine = MockEngine::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(player)),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    );

    let gated = Arc::new(AtomicBool::new(false));
    let armed = Arc::new(AtomicBool::new(false));
    let entered = Arc::new((Mutex::new(false), Condvar::new()));
    let release = Arc::new((Mutex::new(false), Condvar::new()));

    let gated_fn = Arc::clone(&gated);
    let armed_fn = Arc::clone(&armed);
    let entered_fn = Arc::clone(&entered);
    let release_fn = Arc::clone(&release);
    q.set_mic_gate_func(Some(Arc::new(move || {
        if armed_fn
            .compare_exchange(true, false, Ordering::AcqRel, Ordering::Acquire)
            .is_ok()
        {
            {
                let (lock, cv) = &*entered_fn;
                *lock.lock() = true;
                cv.notify_all();
            }
            {
                let (lock, cv) = &*release_fn;
                let mut rel = lock.lock();
                while !*rel {
                    cv.wait(&mut rel);
                }
            }
            // Return stale true even though notify_mic_gate_changed already cleared gate.
            return true;
        }
        gated_fn.load(Ordering::Acquire)
    })));

    let (tx, rx) = mpsc::channel::<String>();
    q.set_on_item_finished(Some(Arc::new(move |it| {
        let _ = tx.send(it.id.clone());
    })));

    armed.store(true, Ordering::Release);
    q.enqueue(Item {
        id: "no-lost-wakeup".to_string(),
        priority: 1,
        text: "hello".to_string(),
        ..Default::default()
    })
    .unwrap();

    {
        let (lock, cv) = &*entered;
        let mut e = lock.lock();
        if !*e {
            cv.wait_for(&mut e, Duration::from_secs(2));
        }
        assert!(*e, "timed out waiting for pop_next to enter mic_gate_fn");
    }

    gated.store(false, Ordering::Release);
    q.notify_mic_gate_changed();
    {
        let (lock, cv) = &*release;
        *lock.lock() = true;
        cv.notify_all();
    }

    let got = rx
        .recv_timeout(Duration::from_secs(2))
        .expect("lost wakeup: dispatcher wedged in mic_paused");
    assert_eq!(got, "no-lost-wakeup");
    assert!(!q.is_mic_paused());
    q.close();
}

// -------------------------------------------------------------------------
// 13. TestQueueMicGateConcurrentStress
// -------------------------------------------------------------------------
#[test]
fn queue_mic_gate_concurrent_stress() {
    let player = MockPlayer::new();
    let engine = MockEngine::new();
    let q = Arc::new(Queue::new(
        Some(PlayerHandle::from_player(player)),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    ));

    let gated = Arc::new(AtomicBool::new(false));
    let gated_fn = Arc::clone(&gated);
    q.set_mic_gate_func(Some(Arc::new(move || gated_fn.load(Ordering::Acquire))));

    const TOTAL_ITEMS: usize = 40;
    let (tx, rx) = mpsc::channel::<String>();
    q.set_on_item_finished(Some(Arc::new(move |it| {
        let _ = tx.send(it.id.clone());
    })));

    let mut handles = Vec::new();
    for worker_id in 0..3 {
        let gated_w = Arc::clone(&gated);
        let q_w = Arc::clone(&q);
        handles.push(thread::spawn(move || {
            for step in 0..60 {
                gated_w.store((worker_id + step) % 2 == 0, Ordering::Release);
                q_w.notify_mic_gate_changed();
            }
        }));
    }
    let q_enq = Arc::clone(&q);
    handles.push(thread::spawn(move || {
        for i in 0..TOTAL_ITEMS {
            q_enq
                .enqueue(Item {
                    id: format!("stress-{i}"),
                    priority: 1,
                    text: "hi".to_string(),
                    ..Default::default()
                })
                .unwrap();
        }
    }));

    for h in handles {
        h.join().unwrap();
    }

    gated.store(false, Ordering::Release);
    q.notify_mic_gate_changed();

    for i in 0..TOTAL_ITEMS {
        rx.recv_timeout(Duration::from_secs(5)).unwrap_or_else(|_| {
            panic!(
                "timed out waiting for stress item {i}/{TOTAL_ITEMS} (mic_paused={}, depth={})",
                q.is_mic_paused(),
                q.depth()
            )
        });
    }
    assert!(!q.is_mic_paused());
    q.close();
}

// -------------------------------------------------------------------------
// 14. TestQueueOutputRoutingFailClosedAndPanic
// -------------------------------------------------------------------------
#[test]
fn queue_output_routing_fail_closed_and_panic() {
    let primary = MockPlayer::new();
    let headphones = MockPlayer::new();
    let engine = MockEngine::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(primary.clone())),
        Some(EngineHandle::from_engine(engine)),
        cfg_fn(Config::default()),
    );

    let hp_for_res = headphones.clone();
    q.set_player_resolver(Some(Arc::new(move |output_id| match output_id {
        "hp" => Ok(PlayerHandle::from_player(hp_for_res.clone())),
        _ => Err("device disconnected".to_string()),
    })));

    let (tx, rx) = mpsc::channel::<(String, bool, String)>();
    q.set_on_item_outcome(Some(Arc::new(move |it, spoken, code, _| {
        let _ = tx.send((it.id.clone(), spoken, code.to_string()));
    })));

    q.enqueue(Item {
        id: "i1".to_string(),
        priority: 0,
        text: "public stream".to_string(),
        ..Default::default()
    })
    .unwrap();
    q.enqueue(Item {
        id: "i2".to_string(),
        priority: 0,
        text: "private mic reminder".to_string(),
        output_id: "hp".to_string(),
        ..Default::default()
    })
    .unwrap();
    q.enqueue(Item {
        id: "i3".to_string(),
        priority: 0,
        text: "should fail closed".to_string(),
        output_id: "missing".to_string(),
        ..Default::default()
    })
    .unwrap();

    let got = [
        rx.recv_timeout(Duration::from_secs(3)).unwrap(),
        rx.recv_timeout(Duration::from_secs(3)).unwrap(),
        rx.recv_timeout(Duration::from_secs(3)).unwrap(),
    ];
    assert_eq!(got[0], ("i1".to_string(), true, "spoken".to_string()));
    assert_eq!(got[1], ("i2".to_string(), true, "spoken".to_string()));
    assert_eq!(got[2], ("i3".to_string(), false, "error_tts".to_string()));

    assert_eq!(primary.samples_len(), 3);
    assert_eq!(headphones.samples_len(), 3);

    headphones.playing.store(true, Ordering::Release);
    let (started_tx, started_rx) = mpsc::channel::<()>();
    q.set_on_item_started(Some(Arc::new(move |it| {
        if it.id == "i4" {
            let _ = started_tx.send(());
        }
    })));
    q.enqueue(Item {
        id: "i4".to_string(),
        priority: 0,
        text: "interrupt me".to_string(),
        output_id: "hp".to_string(),
        ..Default::default()
    })
    .unwrap();
    started_rx
        .recv_timeout(Duration::from_secs(2))
        .expect("timed out waiting for i4 start");

    let hp_handle = PlayerHandle::from_player(headphones.clone());
    let deadline = Instant::now() + Duration::from_secs(2);
    while headphones.playing.load(Ordering::Acquire) {
        if q.active_player_matches(&hp_handle) {
            break;
        }
        assert!(
            Instant::now() < deadline,
            "timed out waiting for active_player == headphones"
        );
        thread::sleep(Duration::from_millis(5));
    }

    let prev_stop = headphones.stop_count.load(Ordering::Acquire);
    q.panic();
    let oc = rx.recv_timeout(Duration::from_secs(2)).unwrap();
    assert_eq!(oc, ("i4".to_string(), false, "dropped_panic".to_string()));
    assert!(headphones.stop_count.load(Ordering::Acquire) > prev_stop);
    q.close();
}

#[derive(Default)]
struct MockSpatialStereoPlayer {
    base: MockPlayer,
    play_opts_calls: Mutex<Vec<PlayOptions>>,
    play_stereo_calls: Mutex<Vec<Vec<f32>>>,
    stereo_rates: Mutex<Vec<i32>>,
}

impl MockSpatialStereoPlayer {
    fn new() -> Arc<Self> {
        Arc::new(Self::default())
    }
}

impl Player for MockSpatialStereoPlayer {
    fn play(&self, samples: &[f32], sample_rate: i32) -> Result<(), AudioError> {
        self.base.play(samples, sample_rate)
    }

    fn play_with_options(
        &self,
        samples: &[f32],
        _sample_rate: i32,
        opts: &PlayOptions,
    ) -> Result<(), AudioError> {
        self.play_opts_calls.lock().push(*opts);
        self.base.inner.lock().samples.extend_from_slice(samples);
        Ok(())
    }

    fn pause(&self) {
        self.base.pause();
    }

    fn resume(&self) {
        self.base.resume();
    }

    fn resume_from_sentence_start(&self) {
        self.base.resume_from_sentence_start();
    }

    fn rewind_sentence(&self) {
        self.base.rewind_sentence();
    }

    fn is_paused(&self) -> bool {
        self.base.is_paused()
    }

    fn mark_sentence_boundary(&self) {
        self.base.mark_sentence_boundary();
    }

    fn stop(&self) {
        self.base.stop();
    }

    fn panic_stop(&self) {
        self.base.panic_stop();
    }

    fn reset_panic(&self) {
        self.base.reset_panic();
    }

    fn switch_device(&self, target_device_id_hex: &str) -> Result<(), AudioError> {
        self.base.switch_device(target_device_id_hex)
    }

    fn set_volume(&self, vol: f32) {
        self.base.set_volume(vol);
    }

    fn volume(&self) -> f32 {
        self.base.volume()
    }

    fn is_playing(&self) -> bool {
        self.base.is_playing()
    }

    fn close(&self) -> Result<(), AudioError> {
        self.base.close()
    }

    fn set_fallback_listener(&self, listener: Option<FallbackListener>) {
        self.base.set_fallback_listener(listener);
    }
}

impl StereoPlayer for MockSpatialStereoPlayer {
    fn play_stereo(&self, interleaved_stereo: &[f32], sample_rate: i32) -> Result<(), AudioError> {
        self.stereo_rates.lock().push(sample_rate);
        self.play_stereo_calls
            .lock()
            .push(interleaved_stereo.to_vec());
        Ok(())
    }
}

struct MockTwoChunkStreamEngine;

impl Engine for MockTwoChunkStreamEngine {
    fn synthesize(&self, _text: &str, _voice_id: &str, _speed: f32) -> TtsResult<(Vec<f32>, u32)> {
        Ok((vec![0.1, 0.2, 0.3], 24000))
    }

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".to_string()]
    }

    fn num_speakers(&self) -> usize {
        1
    }

    fn close(&self) -> TtsResult<()> {
        Ok(())
    }
}

impl StreamingEngine for MockTwoChunkStreamEngine {
    fn synthesize_stream(
        &self,
        _text: &str,
        _voice_id: &str,
        _speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> TtsResult<()> {
        let chunk = vec![0.25_f32; 12000];
        if !on_chunk(&chunk, 24000) {
            return Ok(());
        }
        on_chunk(&chunk, 24000);
        Ok(())
    }
}

// -------------------------------------------------------------------------
// 15. TestQueueSpatialAudioStreamingAndNonStreaming
// -------------------------------------------------------------------------
#[test]
fn queue_spatial_audio_streaming_and_non_streaming() {
    let mut cfg = Config::default();
    cfg.audio.spatial_audio.enabled = true;
    cfg.audio.spatial_audio.room_ambience = 0.35;

    let stream_player = MockSpatialStereoPlayer::new();
    let q_stream = Queue::new(
        Some(PlayerHandle::from_stereo(stream_player.clone())),
        Some(EngineHandle::from_streaming(Arc::new(
            MockTwoChunkStreamEngine,
        ))),
        cfg_fn(cfg.clone()),
    );

    let (tx, rx) = mpsc::channel::<bool>();
    q_stream.set_on_item_outcome(Some(Arc::new(move |_, spoken, _, _| {
        let _ = tx.send(spoken);
    })));

    q_stream
        .enqueue(Item {
            id: "s1".to_string(),
            priority: 1,
            text: "hello spatial world".to_string(),
            spatial: Some(SpatialPosition {
                azimuth_deg: -45.0,
                elevation_deg: 0.0,
                distance_m: 1.4,
            }),
            ..Default::default()
        })
        .unwrap();

    assert!(
        rx.recv_timeout(Duration::from_secs(3)).unwrap(),
        "expected streaming spatial item to succeed"
    );
    assert_eq!(
        stream_player.play_stereo_calls.lock().len(),
        3,
        "expected 3 play_stereo calls (2 chunks + 1 tail flush)"
    );
    q_stream.close();

    // Non-streaming path
    let cfg_cell = Arc::new(Mutex::new(cfg));
    let cfg_cell_fn = Arc::clone(&cfg_cell);
    let non_stream_player = MockSpatialStereoPlayer::new();
    let q_sync = Queue::new(
        Some(PlayerHandle::from_stereo(non_stream_player.clone())),
        Some(EngineHandle::from_engine(MockEngine::new())),
        Some(Arc::new(move || Arc::new(cfg_cell_fn.lock().clone()))),
    );
    let (tx2, rx2) = mpsc::channel::<bool>();
    q_sync.set_on_item_outcome(Some(Arc::new(move |_, spoken, _, _| {
        let _ = tx2.send(spoken);
    })));

    q_sync
        .enqueue(Item {
            id: "n1".to_string(),
            priority: 1,
            text: "non streaming spatial".to_string(),
            spatial: Some(SpatialPosition {
                azimuth_deg: 50.0,
                elevation_deg: 5.0,
                distance_m: 1.75,
            }),
            ..Default::default()
        })
        .unwrap();
    assert!(rx2.recv_timeout(Duration::from_secs(3)).unwrap());
    {
        let calls = non_stream_player.play_opts_calls.lock();
        assert_eq!(calls.len(), 1);
        assert_eq!(
            calls[0]
                .spatial
                .expect("expected spatial opts")
                .position
                .azimuth_deg,
            50.0
        );
    }

    // Disable spatial audio
    cfg_cell.lock().audio.spatial_audio.enabled = false;
    q_sync
        .enqueue(Item {
            id: "n2".to_string(),
            priority: 1,
            text: "spatial disabled".to_string(),
            spatial: Some(SpatialPosition {
                azimuth_deg: 50.0,
                elevation_deg: 5.0,
                distance_m: 1.75,
            }),
            ..Default::default()
        })
        .unwrap();
    assert!(rx2.recv_timeout(Duration::from_secs(3)).unwrap());
    assert_eq!(non_stream_player.play_opts_calls.lock().len(), 1);
    assert_eq!(non_stream_player.base.samples_len(), 6);
    q_sync.close();
}

struct MockPanicDuringStreamEngine {
    chunk: Vec<f32>,
    on_chunk: Mutex<Option<Box<dyn Fn() + Send + Sync>>>,
}

impl Engine for MockPanicDuringStreamEngine {
    fn synthesize(&self, _text: &str, _voice_id: &str, _speed: f32) -> TtsResult<(Vec<f32>, u32)> {
        Ok((vec![0.1], 24000))
    }

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".to_string()]
    }

    fn num_speakers(&self) -> usize {
        1
    }

    fn close(&self) -> TtsResult<()> {
        Ok(())
    }
}

impl StreamingEngine for MockPanicDuringStreamEngine {
    fn synthesize_stream(
        &self,
        _text: &str,
        _voice_id: &str,
        _speed: f32,
        cb: StreamCallback<'_>,
    ) -> TtsResult<()> {
        if !cb(&self.chunk, 24000) {
            return Ok(());
        }
        if let Some(ref f) = *self.on_chunk.lock() {
            f();
        }
        Ok(())
    }
}

// -------------------------------------------------------------------------
// 16. TestQueueSpatialAudioPanicPreventsTailPlayback
// -------------------------------------------------------------------------
#[test]
fn queue_spatial_audio_panic_prevents_tail_playback() {
    let mut cfg = Config::default();
    cfg.audio.spatial_audio.enabled = true;
    cfg.audio.spatial_audio.room_ambience = 0.25;

    // Case 1: Short pre-buffer (<0.9s) panicked before synthesize_stream returns.
    let player_short = MockSpatialStereoPlayer::new();
    let eng_short = Arc::new(MockPanicDuringStreamEngine {
        chunk: vec![0.0_f32; 1200],
        on_chunk: Mutex::new(None),
    });
    let q_short = Arc::new(Queue::new(
        Some(PlayerHandle::from_stereo(player_short.clone())),
        Some(EngineHandle::from_streaming(eng_short.clone())),
        cfg_fn(cfg.clone()),
    ));
    let q_short_cb = Arc::clone(&q_short);
    *eng_short.on_chunk.lock() = Some(Box::new(move || q_short_cb.panic()));

    let (tx1, rx1) = mpsc::channel::<(bool, String)>();
    q_short.set_on_item_outcome(Some(Arc::new(move |_, spoken, outcome, _| {
        let _ = tx1.send((spoken, outcome.to_string()));
    })));
    q_short
        .enqueue(Item {
            id: "panic-short".to_string(),
            text: "Short spatial utterance".to_string(),
            voice_id: "af_bella".to_string(),
            speed: 1.0,
            spatial: Some(SpatialPosition {
                azimuth_deg: -20.0,
                elevation_deg: 0.0,
                distance_m: 2.5,
            }),
            ..Default::default()
        })
        .unwrap();
    let (spoken, outcome) = rx1.recv_timeout(Duration::from_secs(2)).unwrap();
    assert!(!spoken);
    assert_eq!(outcome, "dropped_panic");
    assert_eq!(player_short.play_stereo_calls.lock().len(), 0);
    q_short.close();

    // Case 2: Long chunk (>=0.9s) starts playback, then panic fires before tail flush.
    let player_long = MockSpatialStereoPlayer::new();
    let eng_long = Arc::new(MockPanicDuringStreamEngine {
        chunk: vec![0.1_f32; 24000],
        on_chunk: Mutex::new(None),
    });
    let q_long = Arc::new(Queue::new(
        Some(PlayerHandle::from_stereo(player_long.clone())),
        Some(EngineHandle::from_streaming(eng_long.clone())),
        cfg_fn(cfg),
    ));
    let q_long_cb = Arc::clone(&q_long);
    *eng_long.on_chunk.lock() = Some(Box::new(move || q_long_cb.panic()));

    let (tx2, rx2) = mpsc::channel::<(bool, String)>();
    q_long.set_on_item_outcome(Some(Arc::new(move |_, spoken, outcome, _| {
        let _ = tx2.send((spoken, outcome.to_string()));
    })));
    q_long
        .enqueue(Item {
            id: "panic-tail".to_string(),
            text: "Longer spatial utterance with tail".to_string(),
            voice_id: "af_bella".to_string(),
            speed: 1.0,
            spatial: Some(SpatialPosition {
                azimuth_deg: 25.0,
                elevation_deg: 0.0,
                distance_m: 3.0,
            }),
            ..Default::default()
        })
        .unwrap();
    let (spoken2, outcome2) = rx2.recv_timeout(Duration::from_secs(2)).unwrap();
    assert!(!spoken2);
    assert_eq!(outcome2, "dropped_panic");
    assert_eq!(player_long.play_stereo_calls.lock().len(), 1);
    q_long.close();
}

struct SlowPlayPlayer {
    base: MockPlayer,
    in_play: (Mutex<bool>, Condvar),
    release: (Mutex<bool>, Condvar),
}

impl SlowPlayPlayer {
    fn new() -> Arc<Self> {
        Arc::new(Self {
            base: MockPlayer::default(),
            in_play: (Mutex::new(false), Condvar::new()),
            release: (Mutex::new(false), Condvar::new()),
        })
    }
}

impl Player for SlowPlayPlayer {
    fn play(&self, samples: &[f32], sample_rate: i32) -> Result<(), AudioError> {
        self.play_with_options(samples, sample_rate, &PlayOptions::default())
    }

    fn play_with_options(
        &self,
        samples: &[f32],
        _sample_rate: i32,
        _opts: &PlayOptions,
    ) -> Result<(), AudioError> {
        {
            let (lock, cv) = &self.in_play;
            *lock.lock() = true;
            cv.notify_all();
        }
        {
            let (lock, cv) = &self.release;
            let mut rel = lock.lock();
            while !*rel {
                cv.wait(&mut rel);
            }
        }
        self.base.inner.lock().samples.extend_from_slice(samples);
        Ok(())
    }

    fn pause(&self) {
        self.base.pause();
    }

    fn resume(&self) {
        self.base.resume();
    }

    fn resume_from_sentence_start(&self) {
        self.base.resume_from_sentence_start();
    }

    fn rewind_sentence(&self) {
        self.base.rewind_sentence();
    }

    fn is_paused(&self) -> bool {
        self.base.is_paused()
    }

    fn mark_sentence_boundary(&self) {
        self.base.mark_sentence_boundary();
    }

    fn stop(&self) {
        self.base.stop();
    }

    fn panic_stop(&self) {
        self.base.panic_stop();
    }

    fn reset_panic(&self) {
        self.base.reset_panic();
    }

    fn switch_device(&self, target_device_id_hex: &str) -> Result<(), AudioError> {
        self.base.switch_device(target_device_id_hex)
    }

    fn set_volume(&self, vol: f32) {
        self.base.set_volume(vol);
    }

    fn volume(&self) -> f32 {
        self.base.volume()
    }

    fn is_playing(&self) -> bool {
        self.base.is_playing()
    }

    fn close(&self) -> Result<(), AudioError> {
        self.base.close()
    }

    fn set_fallback_listener(&self, listener: Option<FallbackListener>) {
        self.base.set_fallback_listener(listener);
    }
}

// -------------------------------------------------------------------------
// 17. TestQueuePanicDoesNotBlockOnSlowPlayer
// -------------------------------------------------------------------------
#[test]
fn queue_panic_does_not_block_on_slow_player() {
    let player = SlowPlayPlayer::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(player.clone())),
        Some(EngineHandle::from_engine(MockEngine::new())),
        cfg_fn(Config::default()),
    );

    let (tx, rx) = mpsc::channel::<String>();
    q.set_on_item_outcome(Some(Arc::new(move |_, _, outcome, _| {
        let _ = tx.send(outcome.to_string());
    })));

    q.enqueue(Item {
        id: "slow-1".to_string(),
        text: "Hello".to_string(),
        voice_id: "af_bella".to_string(),
        speed: 1.0,
        ..Default::default()
    })
    .unwrap();

    {
        let (lock, cv) = &player.in_play;
        let mut inside = lock.lock();
        if !*inside {
            cv.wait_for(&mut inside, Duration::from_secs(2));
        }
        assert!(*inside, "timed out waiting for play_with_options entry");
    }

    let start = Instant::now();
    q.panic();
    let elapsed = start.elapsed();

    {
        let (lock, cv) = &player.release;
        *lock.lock() = true;
        cv.notify_all();
    }

    assert!(
        elapsed < Duration::from_millis(50),
        "q.panic() blocked for {elapsed:?}, want <50ms"
    );
    assert_eq!(
        rx.recv_timeout(Duration::from_secs(2)).unwrap(),
        "dropped_panic"
    );
    assert!(player.base.stop_count.load(Ordering::Acquire) >= 1);
    q.close();
}

struct MixedRateStreamEngine {
    chunks: Vec<(Vec<f32>, u32)>,
}

impl Engine for MixedRateStreamEngine {
    fn synthesize(&self, _text: &str, _voice_id: &str, _speed: f32) -> TtsResult<(Vec<f32>, u32)> {
        Ok((vec![0.1], 24000))
    }

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".to_string()]
    }

    fn num_speakers(&self) -> usize {
        1
    }

    fn close(&self) -> TtsResult<()> {
        Ok(())
    }
}

impl StreamingEngine for MixedRateStreamEngine {
    fn synthesize_stream(
        &self,
        _text: &str,
        _voice_id: &str,
        _speed: f32,
        cb: StreamCallback<'_>,
    ) -> TtsResult<()> {
        for (samples, rate) in &self.chunks {
            if !cb(samples, *rate) {
                return Ok(());
            }
        }
        Ok(())
    }
}

// -------------------------------------------------------------------------
// 18. TestQueueSpatialStreamingRateChangeFlushesAndDownsamples
// -------------------------------------------------------------------------
#[test]
fn queue_spatial_streaming_rate_change_flushes_and_downsamples() {
    let mut cfg = Config::default();
    cfg.audio.spatial_audio.enabled = true;
    cfg.audio.spatial_audio.room_ambience = 0.25;

    let eng = Arc::new(MixedRateStreamEngine {
        chunks: vec![
            (vec![0.1_f32; 48000], 48000),
            (vec![0.1_f32; 48000], 192000),
        ],
    });
    let player = MockSpatialStereoPlayer::new();
    let q = Queue::new(
        Some(PlayerHandle::from_stereo(player.clone())),
        Some(EngineHandle::from_streaming(eng)),
        cfg_fn(cfg),
    );

    let (tx, rx) = mpsc::channel::<bool>();
    q.set_on_item_outcome(Some(Arc::new(move |_, spoken, _, _| {
        let _ = tx.send(spoken);
    })));

    q.enqueue(Item {
        id: "rate-switch".to_string(),
        text: "Rate transition test".to_string(),
        voice_id: "af_bella".to_string(),
        speed: 1.0,
        spatial: Some(SpatialPosition {
            azimuth_deg: -30.0,
            elevation_deg: 0.0,
            distance_m: 2.5,
        }),
        ..Default::default()
    })
    .unwrap();

    assert!(rx.recv_timeout(Duration::from_secs(3)).unwrap());

    let rates = player.stereo_rates.lock().clone();
    assert!(
        rates.len() >= 3,
        "expected flushed tail on rate switch, got {rates:?}"
    );
    assert_eq!(rates[0], 48000);
    assert_eq!(rates[1], 48000);
    assert_eq!(rates[2], 24000);
    q.close();
}

// -------------------------------------------------------------------------
// 19. TestQueueResumeInvokesOnPanicCleared
// -------------------------------------------------------------------------
#[test]
fn queue_resume_invokes_on_panic_cleared() {
    let q = Queue::new(
        Some(PlayerHandle::from_player(MockPlayer::new())),
        Some(EngineHandle::from_engine(MockEngine::new())),
        cfg_fn(Config::default()),
    );

    let panicked = Arc::new(AtomicI32::new(0));
    let cleared = Arc::new(AtomicI32::new(0));
    let panicked_cb = Arc::clone(&panicked);
    let cleared_cb = Arc::clone(&cleared);
    q.set_on_panic(Some(Arc::new(move || {
        panicked_cb.fetch_add(1, Ordering::AcqRel);
    })));
    q.set_on_panic_cleared(Some(Arc::new(move || {
        cleared_cb.fetch_add(1, Ordering::AcqRel);
    })));

    // Ordinary Pause -> Resume must not fire either callback.
    q.pause();
    q.resume();
    assert_eq!(panicked.load(Ordering::Acquire), 0);
    assert_eq!(cleared.load(Ordering::Acquire), 0);

    // Panic -> Resume must fire both.
    q.panic();
    q.resume();
    assert_eq!(panicked.load(Ordering::Acquire), 1);
    assert_eq!(cleared.load(Ordering::Acquire), 1);

    // Panic -> ResumeExact must also fire both.
    q.panic();
    q.resume_exact();
    assert_eq!(panicked.load(Ordering::Acquire), 2);
    assert_eq!(cleared.load(Ordering::Acquire), 2);
    q.close();
}

struct BlockingSoftwarePlayer {
    inner: SoftwarePlayer,
    in_play_once: Once,
    in_play: (Mutex<bool>, Condvar),
    release: (Mutex<bool>, Condvar),
    call_count: AtomicI32,
    second_queued: AtomicBool,
}

impl BlockingSoftwarePlayer {
    fn new() -> Arc<Self> {
        Arc::new(Self {
            inner: SoftwarePlayer::new(24000),
            in_play_once: Once::new(),
            in_play: (Mutex::new(false), Condvar::new()),
            release: (Mutex::new(false), Condvar::new()),
            call_count: AtomicI32::new(0),
            second_queued: AtomicBool::new(false),
        })
    }
}

impl Player for BlockingSoftwarePlayer {
    fn play(&self, samples: &[f32], sample_rate: i32) -> Result<(), AudioError> {
        self.play_with_options(samples, sample_rate, &PlayOptions::default())
    }

    fn play_with_options(
        &self,
        samples: &[f32],
        sample_rate: i32,
        opts: &PlayOptions,
    ) -> Result<(), AudioError> {
        let call = self.call_count.fetch_add(1, Ordering::AcqRel) + 1;
        self.in_play_once.call_once(|| {
            let (lock, cv) = &self.in_play;
            *lock.lock() = true;
            cv.notify_all();
        });
        {
            let (lock, cv) = &self.release;
            let mut rel = lock.lock();
            while !*rel {
                cv.wait(&mut rel);
            }
        }
        self.inner.play_with_options(samples, sample_rate, opts)?;
        if call == 2 && self.inner.is_playing() {
            self.second_queued.store(true, Ordering::Release);
            self.inner.stop();
        }
        Ok(())
    }

    fn pause(&self) {
        self.inner.pause();
    }

    fn resume(&self) {
        self.inner.resume();
    }

    fn resume_from_sentence_start(&self) {
        self.inner.resume_from_sentence_start();
    }

    fn rewind_sentence(&self) {
        self.inner.rewind_sentence();
    }

    fn is_paused(&self) -> bool {
        self.inner.is_paused()
    }

    fn mark_sentence_boundary(&self) {
        self.inner.mark_sentence_boundary();
    }

    fn stop(&self) {
        self.inner.stop();
    }

    fn panic_stop(&self) {
        self.inner.panic_stop();
    }

    fn reset_panic(&self) {
        self.inner.reset_panic();
    }

    fn switch_device(&self, target_device_id_hex: &str) -> Result<(), AudioError> {
        self.inner.switch_device(target_device_id_hex)
    }

    fn set_volume(&self, vol: f32) {
        self.inner.set_volume(vol);
    }

    fn volume(&self) -> f32 {
        self.inner.volume()
    }

    fn is_playing(&self) -> bool {
        self.inner.is_playing()
    }

    fn close(&self) -> Result<(), AudioError> {
        self.inner.close()
    }

    fn set_fallback_listener(&self, listener: Option<FallbackListener>) {
        self.inner.set_fallback_listener(listener);
    }
}

// -------------------------------------------------------------------------
// 20. TestQueueSubmitPlaybackCleanupCannotRelatchAfterResume
// -------------------------------------------------------------------------
#[test]
fn queue_submit_playback_cleanup_cannot_relatch_after_resume() {
    let p = BlockingSoftwarePlayer::new();
    let q = Queue::new(
        Some(PlayerHandle::from_player(p.clone())),
        Some(EngineHandle::from_engine(MockEngine::new())),
        cfg_fn(Config::default()),
    );

    let (tx, rx) = mpsc::channel::<bool>();
    q.set_on_item_outcome(Some(Arc::new(move |_, spoken, _, _| {
        let _ = tx.send(spoken);
    })));

    q.enqueue(Item {
        id: "relatch-1".to_string(),
        text: "First".to_string(),
        voice_id: "af_bella".to_string(),
        speed: 1.0,
        ..Default::default()
    })
    .unwrap();

    {
        let (lock, cv) = &p.in_play;
        let mut inside = lock.lock();
        if !*inside {
            cv.wait_for(&mut inside, Duration::from_secs(2));
        }
        assert!(*inside, "timed out waiting for play_with_options entry");
    }

    // Panic and immediately resume BEFORE the blocked play_with_options returns.
    q.panic();
    q.resume();
    {
        let (lock, cv) = &p.release;
        *lock.lock() = true;
        cv.notify_all();
    }

    assert!(
        !rx.recv_timeout(Duration::from_secs(2)).unwrap(),
        "aborted item 1 must not report spoken=true"
    );

    // Subsequent item must speak without re-latched panic.
    q.enqueue(Item {
        id: "relatch-2".to_string(),
        text: "Second".to_string(),
        voice_id: "af_bella".to_string(),
        speed: 1.0,
        ..Default::default()
    })
    .unwrap();
    assert!(
        rx.recv_timeout(Duration::from_secs(2)).unwrap(),
        "expected item 2 to speak without re-latched panic"
    );
    assert!(
        p.second_queued.load(Ordering::Acquire),
        "expected second item to enqueue samples into SoftwarePlayer"
    );
    q.close();
}
