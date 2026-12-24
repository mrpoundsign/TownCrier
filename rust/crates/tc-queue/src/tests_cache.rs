//! Unit and concurrency stress tests for the opt-in Issue #21 frequency-gated audio cache.

use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{mpsc, Arc};
use std::thread;
use std::time::Duration;

use tc_audio::{AudioError, FallbackListener, PlayOptions, Player};
use tc_config::Config;
use tc_tts::{Engine, Result as TtsResult};
use tempfile::TempDir;

use crate::{AudioCache, AudioCacheConfig, AudioCacheKey, EngineHandle, Item, PlayerHandle, Queue};

#[test]
fn frequency_gating_skips_one_offs_and_promotes_at_threshold() {
    let tmp = TempDir::new().unwrap();
    let cache = AudioCache::new(AudioCacheConfig {
        cache_dir: tmp.path().to_path_buf(),
        promote_threshold: 2,
        max_ram_entries: 16,
        max_disk_bytes: 1024 * 1024,
    })
    .unwrap();

    // First occurrence: never cached in RAM or on disk.
    let samples = vec![0.1_f32, -0.2, 0.3, -0.4];
    let promoted_first = cache
        .record_and_maybe_store(
            "af_bella",
            1.0,
            "hello chat",
            "kokoro",
            &samples,
            24000,
            false,
        )
        .unwrap();
    assert!(!promoted_first, "one-off phrase must not be cached");
    assert!(cache.get("af_bella", 1.0, "hello chat", "kokoro").is_none());
    let stats_1 = cache.stats();
    assert_eq!(stats_1.ram_entries, 0);
    assert_eq!(stats_1.disk_entries, 0);
    assert_eq!(stats_1.tracked_keys, 1);

    // Second occurrence: promotes to both L1 RAM and L2 disk.
    let promoted_second = cache
        .record_and_maybe_store(
            "af_bella",
            1.0,
            "hello chat",
            "kokoro",
            &samples,
            24000,
            false,
        )
        .unwrap();
    assert!(promoted_second, "second occurrence must promote to disk");
    let hit = cache
        .get("af_bella", 1.0, "hello chat", "kokoro")
        .expect("expected cache hit after promotion");
    assert_eq!(hit.sample_rate, 24000);
    assert_eq!(&*hit.samples, samples.as_slice());
    assert!(hit.promoted_to_disk);

    let stats_2 = cache.stats();
    assert_eq!(stats_2.ram_entries, 1);
    assert_eq!(stats_2.disk_entries, 1);
    assert_eq!(stats_2.promotions, 1);

    // Different voice or speed must compute a distinct key.
    assert_ne!(
        AudioCacheKey::new("af_bella", 1.0, "hello chat", "kokoro"),
        AudioCacheKey::new("am_adam", 1.0, "hello chat", "kokoro")
    );
    assert_ne!(
        AudioCacheKey::new("af_bella", 1.0, "hello chat", "kokoro"),
        AudioCacheKey::new("af_bella", 1.25, "hello chat", "kokoro")
    );
    assert_eq!(
        AudioCacheKey::new("af_bella", 1.0, "  hello chat  ", "kokoro"),
        AudioCacheKey::new("af_bella", 1.0, "hello chat", "kokoro")
    );
}

#[test]
fn alert_template_promotes_immediately_and_survives_reopen() {
    let tmp = TempDir::new().unwrap();
    let cfg = AudioCacheConfig {
        cache_dir: tmp.path().to_path_buf(),
        promote_threshold: 2,
        max_ram_entries: 16,
        max_disk_bytes: 1024 * 1024,
    };
    let samples = vec![0.5_f32, 0.25, -0.25, -0.5];

    {
        let cache = AudioCache::new(cfg.clone()).unwrap();
        let promoted = cache
            .record_and_maybe_store(
                "af_bella",
                1.0,
                "thank you for subscribing",
                "kokoro",
                &samples,
                24000,
                true,
            )
            .unwrap();
        assert!(promoted, "alert template must promote on first sight");
    }

    // Reopen fresh instance (empty RAM): must load from disk L2 cache.
    let reopened = AudioCache::new(cfg).unwrap();
    assert_eq!(reopened.stats().ram_entries, 0);
    assert_eq!(reopened.stats().disk_entries, 1);

    let hit = reopened
        .get("af_bella", 1.0, "thank you for subscribing", "kokoro")
        .expect("expected L2 disk hit after reopen");
    assert_eq!(&*hit.samples, samples.as_slice());
    assert_eq!(hit.sample_rate, 24000);
    assert!(hit.promoted_to_disk);
    assert_eq!(reopened.stats().ram_entries, 1);
}

#[test]
fn clear_and_disk_eviction_enforce_budget() {
    let tmp = TempDir::new().unwrap();
    // Each entry with 64 f32 samples is 12-byte header + 256 bytes = 268 bytes.
    let cache = AudioCache::new(AudioCacheConfig {
        cache_dir: tmp.path().to_path_buf(),
        promote_threshold: 1,
        max_ram_entries: 2,
        max_disk_bytes: 600,
    })
    .unwrap();

    for i in 0..4 {
        let s = vec![i as f32; 64];
        cache
            .record_and_maybe_store(
                "af_bella",
                1.0,
                &format!("phrase-{i}"),
                "kokoro",
                &s,
                24000,
                false,
            )
            .unwrap();
        thread::sleep(Duration::from_millis(15));
    }

    let stats = cache.stats();
    assert!(
        stats.ram_entries <= 2,
        "RAM entries exceeded cap: {stats:?}"
    );
    assert!(
        stats.disk_bytes <= 600,
        "disk bytes exceeded budget: {stats:?}"
    );
    assert!(
        stats.disk_entries <= 2,
        "expected eviction down to <= 2 files"
    );

    cache.clear().unwrap();
    let after = cache.stats();
    assert_eq!(after.ram_entries, 0);
    assert_eq!(after.disk_entries, 0);
    assert_eq!(after.disk_bytes, 0);
    assert_eq!(after.tracked_keys, 0);
}

#[test]
fn concurrent_access_stress() {
    let tmp = TempDir::new().unwrap();
    let cache = Arc::new(
        AudioCache::new(AudioCacheConfig {
            cache_dir: tmp.path().to_path_buf(),
            promote_threshold: 2,
            max_ram_entries: 32,
            max_disk_bytes: 1024 * 1024,
        })
        .unwrap(),
    );

    let mut handles = Vec::new();
    for worker in 0..6 {
        let c = Arc::clone(&cache);
        handles.push(thread::spawn(move || {
            for i in 0..50 {
                let text = format!("phrase-{}", i % 10);
                let samples = vec![(worker as f32) * 0.01; 32];
                let _ = c.get("af_bella", 1.0, &text, "kokoro");
                c.record_and_maybe_store("af_bella", 1.0, &text, "kokoro", &samples, 24000, false)
                    .unwrap();
            }
        }));
    }
    for h in handles {
        h.join().unwrap();
    }

    let stats = cache.stats();
    assert_eq!(stats.disk_entries, 10);
    assert!(stats.total_hits > 0);
    assert_eq!(stats.promotions, 10);
}

struct CountingEngine {
    calls: AtomicUsize,
}

impl Engine for CountingEngine {
    fn synthesize(&self, _text: &str, _voice_id: &str, _speed: f32) -> TtsResult<(Vec<f32>, u32)> {
        self.calls.fetch_add(1, Ordering::AcqRel);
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

struct NoopPlayer;

impl Player for NoopPlayer {
    fn play(&self, _samples: &[f32], _sample_rate: i32) -> Result<(), AudioError> {
        Ok(())
    }
    fn play_with_options(
        &self,
        _samples: &[f32],
        _sample_rate: i32,
        _opts: &PlayOptions,
    ) -> Result<(), AudioError> {
        Ok(())
    }
    fn pause(&self) {}
    fn resume(&self) {}
    fn resume_from_sentence_start(&self) {}
    fn rewind_sentence(&self) {}
    fn is_paused(&self) -> bool {
        false
    }
    fn mark_sentence_boundary(&self) {}
    fn stop(&self) {}
    fn panic_stop(&self) {}
    fn reset_panic(&self) {}
    fn switch_device(&self, _target_device_id_hex: &str) -> Result<(), AudioError> {
        Ok(())
    }
    fn set_volume(&self, _vol: f32) {}
    fn volume(&self) -> f32 {
        1.0
    }
    fn is_playing(&self) -> bool {
        false
    }
    fn close(&self) -> Result<(), AudioError> {
        Ok(())
    }
    fn set_fallback_listener(&self, _listener: Option<FallbackListener>) {}
}

#[test]
fn queue_integrates_opt_in_audio_cache() {
    let tmp = TempDir::new().unwrap();
    let cache = Arc::new(
        AudioCache::new(AudioCacheConfig {
            cache_dir: tmp.path().to_path_buf(),
            promote_threshold: 2,
            max_ram_entries: 16,
            max_disk_bytes: 1024 * 1024,
        })
        .unwrap(),
    );

    let eng = Arc::new(CountingEngine {
        calls: AtomicUsize::new(0),
    });
    let cfg = Arc::new(Config::default());
    let q = Queue::new(
        Some(PlayerHandle::from_player(Arc::new(NoopPlayer))),
        Some(EngineHandle::from_engine(eng.clone())),
        Some(Arc::new(move || Arc::clone(&cfg))),
    );
    q.set_audio_cache(Some(Arc::clone(&cache)));

    let (tx, rx) = mpsc::channel::<bool>();
    q.set_on_item_outcome(Some(Arc::new(move |_, spoken, _, _| {
        let _ = tx.send(spoken);
    })));

    for i in 0..3 {
        q.enqueue(Item {
            id: format!("c-{i}"),
            text: "gg wp".to_string(),
            voice_id: "af_bella".to_string(),
            speed: 1.0,
            priority: 1,
            ..Default::default()
        })
        .unwrap();
        assert!(rx.recv_timeout(Duration::from_secs(2)).unwrap());
    }

    // Call 1: miss (count=1, not cached) -> synth
    // Call 2: miss (count=2, promoted to RAM + disk) -> synth
    // Call 3: hit -> NO synth!
    assert_eq!(eng.calls.load(Ordering::Acquire), 2);
    assert_eq!(cache.stats().total_hits, 1);
    assert_eq!(cache.stats().promotions, 1);
    q.close();
}
