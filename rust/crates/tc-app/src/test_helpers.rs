//! Shared isolated test fixtures and mocks for `tc-app` unit tests.
//!
//! Every test uses `tc_config::MemoryStore`, `tc_secrets::MemoryStore`, `tempfile::TempDir`,
//! and mock audio/TTS/STT implementations — never real `%APPDATA%` or audio hardware.

use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use async_trait::async_trait;
use parking_lot::Mutex;
use tc_audio::{AudioError, DuckablePlayer, FallbackListener, PlayOptions, Player, StereoPlayer};
use tc_config::{Config, MemoryStore as ConfigMemoryStore};
use tc_queue::{EngineHandle, PlayerHandle};
use tc_secrets::MemoryStore as SecretsMemoryStore;
use tc_stt::{Engine as SttEngine, Segmenter as SttSegmenter, TranscribeOptions, Transcript};
use tc_tts::{Engine as TtsEngine, Result as TtsResult};

use crate::Session;

#[allow(dead_code)]
#[derive(Debug, Clone)]
pub struct PlayRecord {
    pub samples_len: usize,
    pub sample_rate: i32,
    pub opts: PlayOptions,
    pub stereo: bool,
}

#[derive(Default)]
pub struct MockPlayer {
    pub records: Mutex<Vec<PlayRecord>>,
    pub paused: AtomicBool,
    pub panicked: AtomicBool,
    pub playing: AtomicBool,
    pub stop_count: AtomicI32,
    pub panic_count: AtomicI32,
    pub reset_panic_count: AtomicI32,
    pub resume_count: AtomicI32,
    pub volume_bits: Mutex<f32>,
    pub duck_bits: Mutex<f32>,
    pub fallback: Mutex<Option<FallbackListener>>,
}

impl MockPlayer {
    pub fn new() -> Arc<Self> {
        Arc::new(Self {
            volume_bits: Mutex::new(1.0),
            duck_bits: Mutex::new(1.0),
            ..Default::default()
        })
    }

    pub fn play_count(&self) -> usize {
        self.records.lock().len()
    }

    pub fn recorded(&self) -> Vec<PlayRecord> {
        self.records.lock().clone()
    }
}

impl Player for MockPlayer {
    fn play(&self, samples: &[f32], sample_rate: i32) -> Result<(), AudioError> {
        if self.panicked.load(Ordering::SeqCst) {
            return Ok(());
        }
        self.records.lock().push(PlayRecord {
            samples_len: samples.len(),
            sample_rate,
            opts: PlayOptions::default(),
            stereo: false,
        });
        Ok(())
    }

    fn play_with_options(
        &self,
        samples: &[f32],
        sample_rate: i32,
        opts: &PlayOptions,
    ) -> Result<(), AudioError> {
        if self.panicked.load(Ordering::SeqCst) {
            return Ok(());
        }
        self.records.lock().push(PlayRecord {
            samples_len: samples.len(),
            sample_rate,
            opts: *opts,
            stereo: false,
        });
        Ok(())
    }

    fn pause(&self) {
        self.paused.store(true, Ordering::SeqCst);
    }

    fn resume(&self) {
        self.paused.store(false, Ordering::SeqCst);
        self.resume_count.fetch_add(1, Ordering::SeqCst);
    }

    fn resume_from_sentence_start(&self) {
        self.resume();
    }

    fn rewind_sentence(&self) {}

    fn is_paused(&self) -> bool {
        self.paused.load(Ordering::SeqCst)
    }

    fn mark_sentence_boundary(&self) {}

    fn stop(&self) {
        self.stop_count.fetch_add(1, Ordering::SeqCst);
        self.playing.store(false, Ordering::SeqCst);
    }

    fn panic_stop(&self) {
        self.panicked.store(true, Ordering::SeqCst);
        self.panic_count.fetch_add(1, Ordering::SeqCst);
        self.playing.store(false, Ordering::SeqCst);
    }

    fn reset_panic(&self) {
        self.panicked.store(false, Ordering::SeqCst);
        self.reset_panic_count.fetch_add(1, Ordering::SeqCst);
    }

    fn switch_device(&self, _target_device_id_hex: &str) -> Result<(), AudioError> {
        Ok(())
    }

    fn set_volume(&self, vol: f32) {
        *self.volume_bits.lock() = vol;
    }

    fn volume(&self) -> f32 {
        *self.volume_bits.lock()
    }

    fn is_playing(&self) -> bool {
        self.playing.load(Ordering::SeqCst)
    }

    fn close(&self) -> Result<(), AudioError> {
        Ok(())
    }

    fn set_fallback_listener(&self, listener: Option<FallbackListener>) {
        *self.fallback.lock() = listener;
    }
}

impl DuckablePlayer for MockPlayer {
    fn set_duck_multiplier(&self, mult: f32) {
        *self.duck_bits.lock() = mult;
    }

    fn duck_multiplier(&self) -> f32 {
        *self.duck_bits.lock()
    }
}

impl StereoPlayer for MockPlayer {
    fn play_stereo(&self, interleaved_stereo: &[f32], sample_rate: i32) -> Result<(), AudioError> {
        if self.panicked.load(Ordering::SeqCst) {
            return Ok(());
        }
        self.records.lock().push(PlayRecord {
            samples_len: interleaved_stereo.len(),
            sample_rate,
            opts: PlayOptions::default(),
            stereo: true,
        });
        Ok(())
    }
}

type SynthCall = (String, String, f32);
type OnSynthFn = Box<dyn Fn(&str) + Send + Sync>;
type SttResponderFn = Box<
    dyn Fn(&[f32], u32, &[String], &TranscribeOptions) -> tc_stt::Result<Transcript> + Send + Sync,
>;

pub struct MockEngine {
    pub calls: Mutex<Vec<SynthCall>>,
    pub on_synth: Mutex<Option<OnSynthFn>>,
}

impl MockEngine {
    pub fn new() -> Arc<Self> {
        Arc::new(Self {
            calls: Mutex::new(Vec::new()),
            on_synth: Mutex::new(None),
        })
    }
}

impl TtsEngine for MockEngine {
    fn synthesize(&self, text: &str, voice_id: &str, speed: f32) -> TtsResult<(Vec<f32>, u32)> {
        self.calls
            .lock()
            .push((text.to_string(), voice_id.to_string(), speed));
        if let Some(cb) = self.on_synth.lock().as_ref() {
            cb(text);
        }
        Ok((vec![0.05; 240], 24_000))
    }

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".into(), "af_heart".into()]
    }

    fn num_speakers(&self) -> usize {
        2
    }

    fn close(&self) -> TtsResult<()> {
        Ok(())
    }

    fn provider(&self) -> String {
        "mock".into()
    }
}

pub struct MockSttEngine {
    pub family: String,
    pub calls: Mutex<Vec<TranscribeOptions>>,
    pub responder: Mutex<SttResponderFn>,
}

impl MockSttEngine {
    pub fn static_text(text: &str, lang: &str) -> Arc<Self> {
        let t = text.to_string();
        let l = lang.to_string();
        Arc::new(Self {
            family: tc_stt::MODEL_WHISPER_TURBO.to_string(),
            calls: Mutex::new(Vec::new()),
            responder: Mutex::new(Box::new(move |samples, sr, _langs, _opts| {
                let dur_ms = if sr > 0 {
                    (samples.len() as u64 * 1000) / sr as u64
                } else {
                    500
                };
                Ok(Transcript {
                    text: t.clone(),
                    raw_text: t.clone(),
                    detected_lang: l.clone(),
                    audio_duration: Duration::from_millis(dur_ms),
                    latency: Duration::from_millis(5),
                })
            })),
        })
    }
}

#[async_trait]
impl SttEngine for MockSttEngine {
    async fn transcribe(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> tc_stt::Result<Transcript> {
        self.transcribe_with_options(
            samples,
            sample_rate,
            spoken_langs,
            &TranscribeOptions::default(),
        )
        .await
    }

    async fn transcribe_with_options(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        opts: &TranscribeOptions,
    ) -> tc_stt::Result<Transcript> {
        self.calls.lock().push(opts.clone());
        let resp = (self.responder.lock())(samples, sample_rate, spoken_langs, opts);
        resp
    }

    fn model_family(&self) -> &str {
        &self.family
    }

    fn provider(&self) -> String {
        "mock".into()
    }

    fn set_idle_timeout(&self, _d: Duration) {}

    fn close(&self) -> tc_stt::Result<()> {
        Ok(())
    }
}

#[derive(Default)]
pub struct MockSegmenter;

impl SttSegmenter for MockSegmenter {
    fn feed_samples(&self, _samples: &[f32]) {}
    fn flush(&self) {}
    fn reset(&self) {}
    fn is_speech(&self) -> bool {
        false
    }
    fn close(&self) -> tc_stt::Result<()> {
        Ok(())
    }
}

pub fn new_test_session(cfg: Config) -> (Session, Arc<SecretsMemoryStore>, Arc<ConfigMemoryStore>) {
    let sec = Arc::new(SecretsMemoryStore::new());
    let store = Arc::new(ConfigMemoryStore::new(Some(cfg.clone())));
    let s = Session::new(
        Some(cfg),
        Some(sec.clone()),
        Some(store.clone()),
        Vec::new(),
    );
    (s, sec, store)
}

pub fn attach_mocks(s: &Session) -> (Arc<MockPlayer>, Arc<MockEngine>) {
    let p = MockPlayer::new();
    let e = MockEngine::new();
    s.set_player(Some(PlayerHandle::from_player(p.clone())));
    s.set_duckable_player(Some(p.clone()));
    s.set_engine(Some(EngineHandle::from_engine(e.clone())));
    (p, e)
}

pub fn wait_until(timeout: Duration, mut pred: impl FnMut() -> bool) -> bool {
    let deadline = Instant::now() + timeout;
    while Instant::now() < deadline {
        if pred() {
            return true;
        }
        std::thread::sleep(Duration::from_millis(10));
    }
    pred()
}
