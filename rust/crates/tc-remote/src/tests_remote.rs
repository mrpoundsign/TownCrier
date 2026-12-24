//! Ported tests from Go `pkg/remote/remote_test.go`.
//!
//! Go `Test*` inventory checklist (13 / 13):
//! - [x] TestPCMFramesAndPCM16RoundTrip
//! - [x] TestBlendContentIDIsolation
//! - [x] TestServerEnsureModelsWaitAndBlendIsolation
//! - [x] TestOneHourIdleAutoUpdateGating
//! - [x] TestClientAutoResyncsAfterServerRestart
//! - [x] TestBlendIdleEvictionOnRegenerationAndPreview
//! - [x] TestBlendCap100EnforcedAndDisplacementOnRegeneration
//! - [x] TestServerTranslateModelOwnedByServer
//! - [x] TestServerManagedSTTModelIgnoresClientOverride
//! - [x] TestServerCheckUpdatesFiltersToConfiguredModelsOnly
//! - [x] TestPeerDiscoveryResponderInvisibleToClientDiscovery
//! - [x] TestServerPreloadsConfiguredAllowedTTSModelsOnStart
//! - [x] TestServerRejectsDisallowedInlineBlendBeforeEnqueue

use std::collections::BTreeMap;
use std::sync::atomic::{AtomicI32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use chrono::{DateTime, TimeZone, Utc};
use parking_lot::Mutex;
use tc_config::{CustomVoiceBlend, DEFAULT_OLLAMA_MODEL};
use tokio::net::{TcpListener, UdpSocket};
use tokio::sync::watch;

use crate::{
    blend_content_id, decode_pcm16le, encode_pcm16le, read_pcm_frame,
    start_peer_discovery_responder, test_connection, write_pcm_frame, Capabilities, Client,
    DiscoveryBeacon, EnsureModelsRequest, ModelState, ModelUpdateInfo, ProgressCallback,
    RemoteError, Server, ServerConfig, SttBackend, SttTranscribeResponse, SynthesizeRequest,
    TranslateBackend, TranslateRequest, TranslateResponse, TtsBackend, DISCOVERY_MAGIC,
    LEGACY_DISCOVERY_MAGIC, MODEL_KIND_STT, MODEL_KIND_TRANSLATE, MODEL_KIND_TTS,
    MODEL_STATUS_READY, PEER_DISCOVERY_MAGIC, STATE_READY,
};

async fn spawn_http_server(srv: &Arc<Server>) -> (String, tokio::task::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("local_addr");
    let url = format!("http://{addr}");
    let router = srv.router();
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });
    (url, handle)
}

#[derive(Default)]
struct MockTtsInner {
    models: BTreeMap<String, ModelState>,
    blends: Vec<CustomVoiceBlend>,
    updates: BTreeMap<String, ModelUpdateInfo>,
    ensure_count: BTreeMap<String, usize>,
    last_voice_id: String,
    synth_samples: Vec<f32>,
}

struct MockTtsBackend {
    inner: Mutex<MockTtsInner>,
    ensure_delay: Duration,
    apply_count: AtomicI32,
}

impl MockTtsBackend {
    fn new() -> Arc<Self> {
        Arc::new(Self {
            inner: Mutex::new(MockTtsInner {
                synth_samples: vec![0.1, -0.2, 0.3, -0.4],
                ..Default::default()
            }),
            ensure_delay: Duration::ZERO,
            apply_count: AtomicI32::new(0),
        })
    }

    fn with_ensure_delay(delay: Duration) -> Arc<Self> {
        Arc::new(Self {
            inner: Mutex::new(MockTtsInner {
                synth_samples: vec![0.1, -0.2, 0.3, -0.4],
                ..Default::default()
            }),
            ensure_delay: delay,
            apply_count: AtomicI32::new(0),
        })
    }
}

#[async_trait]
impl TtsBackend for MockTtsBackend {
    fn synthesize(
        &self,
        text: &str,
        voice_id: &str,
        _speed: f32,
    ) -> Result<(Vec<f32>, u32), String> {
        let mut inner = self.inner.lock();
        inner.last_voice_id = voice_id.to_string();
        let samples = inner.synth_samples.clone();
        drop(inner);
        if text.is_empty() {
            return Err("empty".to_string());
        }
        Ok((samples, 24000))
    }

    fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: &mut dyn FnMut(&[f32], u32) -> bool,
    ) -> Result<(), String> {
        let (samples, sr) = self.synthesize(text, voice_id, speed)?;
        on_chunk(&samples, sr);
        Ok(())
    }

    async fn ensure_model(
        &self,
        family: &str,
        on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        if let Some(ref cb) = on_progress {
            cb(50, &format!("downloading {family}"));
        }
        if !self.ensure_delay.is_zero() {
            tokio::time::sleep(self.ensure_delay).await;
        }
        let mut inner = self.inner.lock();
        *inner.ensure_count.entry(family.to_string()).or_insert(0) += 1;
        let st = ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: family.to_string(),
            display_name: family.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            progress_pct: 100,
            loaded: true,
            provider: "CUDA".to_string(),
            ..Default::default()
        };
        inner.models.insert(family.to_string(), st.clone());
        Ok(st)
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        self.inner.lock().models.values().cloned().collect()
    }

    fn sync_blends(&self, blends: &[CustomVoiceBlend]) -> Result<(), String> {
        self.inner.lock().blends = blends.to_vec();
        Ok(())
    }

    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(self.inner.lock().updates.values().cloned().collect())
    }

    async fn apply_updates(
        &self,
        families: &[String],
        on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        self.apply_count.fetch_add(1, Ordering::SeqCst);
        if let Some(ref cb) = on_progress {
            cb(100, "reloaded");
        }
        let mut inner = self.inner.lock();
        for f in families {
            if let Some(st) = inner.models.get_mut(f) {
                st.status = MODEL_STATUS_READY.to_string();
                st.update_available = false;
                st.update_reason.clear();
            }
            inner.updates.remove(f);
        }
        Ok(())
    }

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".to_string()]
    }

    fn num_speakers(&self) -> i32 {
        54
    }

    fn loaded_families(&self) -> Vec<String> {
        self.inner.lock().models.keys().cloned().collect()
    }

    fn provider(&self) -> String {
        "CUDA".to_string()
    }

    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

#[derive(Default)]
struct MockSttInner {
    models: BTreeMap<String, ModelState>,
    last_len: usize,
    ensured: Vec<String>,
    transcribed: Vec<String>,
    last_prompt: Option<String>,
}

struct MockSttBackend {
    inner: Mutex<MockSttInner>,
}

impl MockSttBackend {
    fn new() -> Arc<Self> {
        let mut models = BTreeMap::new();
        models.insert(
            "whisper_turbo".to_string(),
            ModelState {
                kind: MODEL_KIND_STT.to_string(),
                id: "whisper_turbo".to_string(),
                status: MODEL_STATUS_READY.to_string(),
                loaded: true,
                provider: "CUDA".to_string(),
                ..Default::default()
            },
        );
        Arc::new(Self {
            inner: Mutex::new(MockSttInner {
                models,
                ..Default::default()
            }),
        })
    }

    fn empty() -> Arc<Self> {
        Arc::new(Self {
            inner: Mutex::new(MockSttInner::default()),
        })
    }
}

#[async_trait]
impl SttBackend for MockSttBackend {
    async fn transcribe(
        &self,
        family: &str,
        samples: &[f32],
        _sample_rate: u32,
        _spoken_langs: &[String],
    ) -> Result<SttTranscribeResponse, String> {
        let mut inner = self.inner.lock();
        inner.last_len = samples.len();
        inner.transcribed.push(family.to_string());
        Ok(SttTranscribeResponse {
            text: "hello world".to_string(),
            detected_lang: "en".to_string(),
            provider: "CUDA".to_string(),
            ..Default::default()
        })
    }

    async fn transcribe_with_prompt(
        &self,
        family: &str,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        prompt: &str,
    ) -> Result<SttTranscribeResponse, String> {
        self.inner.lock().last_prompt = Some(prompt.to_string());
        self.transcribe(family, samples, sample_rate, spoken_langs)
            .await
    }

    async fn ensure_model(
        &self,
        family: &str,
        _on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        let mut inner = self.inner.lock();
        inner.ensured.push(family.to_string());
        let st = ModelState {
            kind: MODEL_KIND_STT.to_string(),
            id: family.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            provider: "CUDA".to_string(),
            ..Default::default()
        };
        inner.models.insert(family.to_string(), st.clone());
        Ok(st)
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        self.inner.lock().models.values().cloned().collect()
    }

    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(Vec::new())
    }

    async fn apply_updates(
        &self,
        _families: &[String],
        _on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        Ok(())
    }

    fn provider(&self) -> String {
        "CUDA".to_string()
    }

    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

struct MockTranslateBackend;

#[async_trait]
impl TranslateBackend for MockTranslateBackend {
    async fn translate(&self, req: TranslateRequest) -> Result<TranslateResponse, String> {
        Ok(TranslateResponse {
            translated_text: format!("translated:{}", req.text),
            source_lang: "es".to_string(),
            provider: "ollama".to_string(),
            ..Default::default()
        })
    }

    async fn ensure_model(
        &self,
        model: &str,
        _on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        Ok(ModelState {
            kind: MODEL_KIND_TRANSLATE.to_string(),
            id: model.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            provider: "ollama".to_string(),
            ..Default::default()
        })
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        vec![ModelState {
            kind: MODEL_KIND_TRANSLATE.to_string(),
            id: DEFAULT_OLLAMA_MODEL.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            provider: "ollama".to_string(),
            ..Default::default()
        }]
    }

    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(Vec::new())
    }

    async fn apply_updates(
        &self,
        _models: &[String],
        _on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        Ok(())
    }

    fn provider(&self) -> String {
        "ollama".to_string()
    }

    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

fn make_test_blend(idx: usize, w: f32) -> CustomVoiceBlend {
    CustomVoiceBlend {
        id: format!("kokoro_blend:b_{idx:03}"),
        name: format!("Blend {idx:03}"),
        family: "kokoro".to_string(),
        voice_a: "af_bella".to_string(),
        voice_b: "am_adam".to_string(),
        weight_b: w,
        gender: String::new(),
        pitch: 0.0,
    }
}

// 1. TestPCMFramesAndPCM16RoundTrip
#[test]
fn test_pcm_frames_and_pcm16_round_trip() {
    let input = vec![-1.0_f32, -0.5, 0.0, 0.25, 0.99];
    let mut buf = Vec::new();
    write_pcm_frame(&mut buf, 24000, &input).expect("write_pcm_frame");
    let (out, sr) = read_pcm_frame(&mut buf.as_slice())
        .expect("read_pcm_frame")
        .expect("expected frame");
    assert_eq!(sr, 24000);
    assert_eq!(out, input);

    // Clean EOF at frame boundary
    let mut empty = &[][..];
    assert!(read_pcm_frame(&mut empty).expect("eof").is_none());

    let encoded = encode_pcm16le(&input);
    let decoded = decode_pcm16le(&encoded).expect("decode_pcm16le");
    assert_eq!(decoded.len(), input.len());
    for (a, b) in input.iter().zip(decoded.iter()) {
        assert!((b - a).abs() <= 0.001, "pcm16 mismatch: {b} vs {a}");
    }
}

// 2. TestBlendContentIDIsolation
#[test]
fn test_blend_content_id_isolation() {
    let a = CustomVoiceBlend {
        id: "kokoro_blend:host".to_string(),
        family: "kokoro".to_string(),
        voice_a: "af_bella".to_string(),
        voice_b: "am_adam".to_string(),
        weight_b: 0.4,
        ..Default::default()
    };
    let b = CustomVoiceBlend {
        id: "kokoro_blend:host".to_string(),
        family: "kokoro".to_string(),
        voice_a: "af_heart".to_string(),
        voice_b: "bf_emma".to_string(),
        weight_b: 0.4,
        ..Default::default()
    };
    let a2 = CustomVoiceBlend {
        id: "kokoro_blend:different_name".to_string(),
        family: "kokoro".to_string(),
        voice_a: "af_bella".to_string(),
        voice_b: "am_adam".to_string(),
        weight_b: 0.4,
        ..Default::default()
    };

    assert_ne!(blend_content_id(&a), blend_content_id(&b));
    assert_eq!(blend_content_id(&a), blend_content_id(&a2));
    assert!(blend_content_id(&a).starts_with("kokoro_blend:h_"));
    assert_eq!(blend_content_id(&a).len(), "kokoro_blend:h_".len() + 12);

    // Supertonic prefix + NaN clamping
    let s = CustomVoiceBlend {
        family: "supertonic".to_string(),
        voice_a: "f1".to_string(),
        voice_b: "m1".to_string(),
        weight_b: f32::NAN,
        ..Default::default()
    };
    assert!(blend_content_id(&s).starts_with("supertonic_blend:h_"));
}

// 3. TestServerEnsureModelsWaitAndBlendIsolation
#[tokio::test]
async fn test_server_ensure_models_wait_and_blend_isolation() {
    let tts_back = MockTtsBackend::with_ensure_delay(Duration::from_millis(40));
    let dir = tempfile::tempdir().expect("tempdir");
    let req_path = dir.path().join("requested_models.json");

    let srv = Server::new(ServerConfig {
        version: "test".to_string(),
        auth_token: "secret-tok".to_string(),
        requested_models_path: Some(req_path.clone()),
        tts: Some(tts_back.clone()),
        stt: Some(MockSttBackend::new()),
        translate: Some(Arc::new(MockTranslateBackend)),
        ..Default::default()
    });
    srv.start();
    let (url, _jh) = spawn_http_server(&srv).await;

    // Unauthenticated client fails
    let err = test_connection(&url, "wrong", Duration::from_secs(5))
        .await
        .expect_err("expected unauthorized");
    assert!(matches!(err, RemoteError::Unauthorized));

    let cli = Client::new(&url, "secret-tok").await.expect("new client");

    let blend_a = CustomVoiceBlend {
        id: "kokoro_blend:shared_name".to_string(),
        name: "Shared".to_string(),
        family: "kokoro".to_string(),
        voice_a: "af_bella".to_string(),
        voice_b: "am_adam".to_string(),
        weight_b: 0.35,
        gender: String::new(),
        pitch: 0.0,
    };
    let blend_b = CustomVoiceBlend {
        id: "kokoro_blend:shared_name".to_string(),
        name: "Shared".to_string(),
        family: "kokoro".to_string(),
        voice_a: "af_heart".to_string(),
        voice_b: "bf_emma".to_string(),
        weight_b: 0.65,
        gender: String::new(),
        pitch: 0.0,
    };

    cli.ensure_models(EnsureModelsRequest {
        tts_models: vec!["supertonic".to_string(), "supertonic".to_string()],
        custom_blends: vec![blend_a, blend_b],
        ..Default::default()
    })
    .await
    .expect("ensure_models");

    cli.wait_for_model(MODEL_KIND_TTS, "supertonic", Duration::from_secs(5))
        .await
        .expect("wait supertonic");
    cli.wait_for_model(MODEL_KIND_TTS, "kokoro", Duration::from_secs(5))
        .await
        .expect("wait kokoro");

    let (super_count, blend_count) = {
        let inner = tts_back.inner.lock();
        (
            inner.ensure_count.get("supertonic").copied().unwrap_or(0),
            inner.blends.len(),
        )
    };
    assert_eq!(super_count, 1, "expected deduplicated ensure count 1");
    assert_eq!(
        blend_count, 2,
        "expected 2 distinct content-hashed blends despite same name"
    );

    // Verify persistence file reloads cleanly into a new Server instance
    let srv2 = Server::new(ServerConfig {
        version: "test".to_string(),
        requested_models_path: Some(req_path),
        tts: Some(MockTtsBackend::new()),
        ..Default::default()
    });
    let persisted = srv2.persisted_requested_models();
    assert!(persisted.tts_models.len() >= 2);
    assert_eq!(persisted.custom_blends.len(), 2);

    cli.close().await;
    srv.stop().await;
}

// 4. TestOneHourIdleAutoUpdateGating
#[tokio::test]
async fn test_one_hour_idle_auto_update_gating() {
    let start: DateTime<Utc> = Utc.with_ymd_and_hms(2026, 12, 7, 10, 0, 0).unwrap();
    let clock = Arc::new(Mutex::new(start));
    let clock_fn = {
        let clock = clock.clone();
        Arc::new(move || *clock.lock())
    };
    let advance = |d: chrono::Duration| {
        let mut c = clock.lock();
        *c += d;
    };

    let tts_back = MockTtsBackend::new();
    {
        let mut inner = tts_back.inner.lock();
        inner.models.insert(
            "kokoro".to_string(),
            ModelState {
                kind: MODEL_KIND_TTS.to_string(),
                id: "kokoro".to_string(),
                status: MODEL_STATUS_READY.to_string(),
                loaded: true,
                ..Default::default()
            },
        );
        inner.updates.insert(
            "kokoro".to_string(),
            ModelUpdateInfo {
                id: "kokoro".to_string(),
                display_name: "Kokoro-82M".to_string(),
                update_available: true,
                reason: "new weights".to_string(),
            },
        );
    }

    let srv = Server::new(ServerConfig {
        update_check_interval: Duration::from_secs(300),
        update_idle_duration: Duration::from_secs(3600),
        now_func: Some(clock_fn),
        tts: Some(tts_back.clone()),
        ..Default::default()
    });

    // 1. Check updates marks UpdateAvailable=true, but idle is 0m -> must NOT apply.
    srv.run_scheduled_update_tick().await;
    assert!(srv.info().updates_pending);
    assert_eq!(tts_back.apply_count.load(Ordering::SeqCst), 0);

    // 2. Client connects -> must NOT apply.
    srv.touch_client("client-1");
    advance(chrono::Duration::seconds(10));
    srv.run_scheduled_update_tick().await;
    assert_eq!(tts_back.apply_count.load(Ordering::SeqCst), 0);

    // 3. Client disconnects, advance 45 minutes (< 1h) -> must NOT apply yet.
    srv.remove_client("client-1");
    advance(chrono::Duration::minutes(45));
    srv.run_scheduled_update_tick().await;
    assert_eq!(tts_back.apply_count.load(Ordering::SeqCst), 0);

    // 4. Advance another 16 minutes (total 61m >= 1h, 0 active clients) -> MUST apply!
    advance(chrono::Duration::minutes(16));
    srv.run_scheduled_update_tick().await;
    assert_eq!(tts_back.apply_count.load(Ordering::SeqCst), 1);
    assert!(!srv.info().updates_pending);
}

// 5. TestClientAutoResyncsAfterServerRestart
#[tokio::test]
async fn test_client_auto_resyncs_after_server_restart() {
    let tts_back = MockTtsBackend::new();
    let srv = Server::new(ServerConfig {
        tts: Some(tts_back.clone()),
        ..Default::default()
    });
    srv.start();
    let (url, _jh) = spawn_http_server(&srv).await;

    let cli = Client::new(&url, "").await.expect("new client");
    cli.ensure_models(EnsureModelsRequest {
        tts_models: vec!["piper".to_string()],
        ..Default::default()
    })
    .await
    .expect("ensure piper");
    cli.wait_for_model(MODEL_KIND_TTS, "piper", Duration::from_secs(5))
        .await
        .expect("wait piper");

    // Simulate transient offline then server coming back online without piper loaded
    cli.mark_offline(Some("connection reset"));
    let prev_count = {
        let mut inner = tts_back.inner.lock();
        inner.models.remove("piper");
        inner.ensure_count.get("piper").copied().unwrap_or(0)
    };
    srv.remove_model_for_test(MODEL_KIND_TTS, "piper");

    cli.refresh_info(Duration::from_secs(5))
        .await
        .expect("refresh_info");
    cli.wait_for_model(MODEL_KIND_TTS, "piper", Duration::from_secs(5))
        .await
        .expect("wait piper after reconnect");
    let new_count = tts_back
        .inner
        .lock()
        .ensure_count
        .get("piper")
        .copied()
        .unwrap_or(0);
    assert!(
        new_count > prev_count,
        "expected piper re-ensured after reconnect: new={new_count} prev={prev_count}"
    );

    cli.close().await;
    srv.stop().await;
}

// 6. TestBlendIdleEvictionOnRegenerationAndPreview
#[tokio::test]
async fn test_blend_idle_eviction_on_regeneration_and_preview() {
    let start: DateTime<Utc> = Utc.with_ymd_and_hms(2026, 12, 7, 12, 0, 0).unwrap();
    let clock = Arc::new(Mutex::new(start));
    let clock_fn = {
        let clock = clock.clone();
        Arc::new(move || *clock.lock())
    };
    let advance = |d: chrono::Duration| {
        let mut c = clock.lock();
        *c += d;
    };

    let dir = tempfile::tempdir().expect("tempdir");
    let req_path = dir.path().join("requested_models.json");
    let tts_back = MockTtsBackend::new();
    tts_back.inner.lock().models.insert(
        "kokoro".to_string(),
        ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: "kokoro".to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            ..Default::default()
        },
    );

    let srv = Server::new(ServerConfig {
        requested_models_path: Some(req_path),
        blend_idle_duration: Duration::from_secs(1800),
        now_func: Some(clock_fn),
        tts: Some(tts_back.clone()),
        ..Default::default()
    });
    srv.start();
    let (url, _jh) = spawn_http_server(&srv).await;

    let cli = Client::new(&url, "").await.expect("new client");

    let blend_old = make_test_blend(1, 0.25);
    let blend_keep = make_test_blend(2, 0.50);
    let blend_preview = make_test_blend(99, 0.75);

    cli.ensure_models(EnsureModelsRequest {
        tts_models: vec!["kokoro".to_string()],
        custom_blends: vec![blend_old.clone(), blend_keep.clone()],
        ..Default::default()
    })
    .await
    .expect("ensure initial");

    // Inline transient preview synthesis (not part of EnsureModels -> 0 client refs)
    let preview_req = SynthesizeRequest {
        text: "preview".to_string(),
        voice_id: blend_content_id(&blend_preview),
        speed: 1.0,
        stream: false,
        blend: Some(blend_preview),
    };
    let resp = reqwest::Client::new()
        .post(format!("{url}/v1/tts/synthesize"))
        .json(&preview_req)
        .send()
        .await
        .expect("preview POST");
    assert_eq!(resp.status(), reqwest::StatusCode::OK);
    assert_eq!(srv.info().active_blends, 3);

    // Advance 45m while heartbeats keep referenced blends alive; preview (0 refs) MUST evict
    advance(chrono::Duration::minutes(45));
    cli.refresh_info(Duration::from_secs(5))
        .await
        .expect("refresh");
    assert_eq!(srv.evict_idle_blends(), 1);

    // Client regenerates blends: drops blend_old and adds blend_new
    let blend_new = make_test_blend(3, 0.40);
    cli.ensure_models(EnsureModelsRequest {
        tts_models: vec!["kokoro".to_string()],
        custom_blends: vec![blend_keep, blend_new],
        ..Default::default()
    })
    .await
    .expect("ensure regenerate");

    // Before idle timeout (20m < 30m), dropped blend_old still exists
    advance(chrono::Duration::minutes(20));
    cli.refresh_info(Duration::from_secs(5))
        .await
        .expect("refresh");
    assert_eq!(srv.evict_idle_blends(), 0);

    // Past idle timeout (35m >= 30m), dropped blend_old is evicted
    advance(chrono::Duration::minutes(15));
    cli.refresh_info(Duration::from_secs(5))
        .await
        .expect("refresh");
    assert_eq!(srv.evict_idle_blends(), 1);
    assert_eq!(tts_back.inner.lock().blends.len(), 2);

    cli.close().await;
    srv.stop().await;
}

// 7. TestBlendCap100EnforcedAndDisplacementOnRegeneration
#[tokio::test]
async fn test_blend_cap_100_enforced_and_displacement_on_regeneration() {
    let tts_back = MockTtsBackend::new();
    let srv = Server::new(ServerConfig {
        max_custom_blends: 100,
        tts: Some(tts_back),
        ..Default::default()
    });
    srv.start();
    let (url, _jh) = spawn_http_server(&srv).await;

    // 1. Sending 101 unique blends returns HTTP 400 Bad Request
    let over_limit: Vec<CustomVoiceBlend> = (0..101)
        .map(|i| make_test_blend(i, (i as f32) / 200.0))
        .collect();
    let resp = reqwest::Client::new()
        .post(format!("{url}/v1/models/ensure"))
        .json(&EnsureModelsRequest {
            custom_blends: over_limit,
            ..Default::default()
        })
        .send()
        .await
        .expect("over limit POST");
    assert_eq!(resp.status(), reqwest::StatusCode::BAD_REQUEST);

    // 2. Client A registers 60 blends and Client B registers 40 distinct blends = 100 active
    let cli_a = Client::new(&url, "").await.expect("cli_a");
    let cli_b = Client::new(&url, "").await.expect("cli_b");
    let batch_a: Vec<CustomVoiceBlend> = (0..60)
        .map(|i| make_test_blend(i, (i as f32) / 500.0))
        .collect();
    let batch_b: Vec<CustomVoiceBlend> = (60..100)
        .map(|i| make_test_blend(i, (i as f32) / 500.0))
        .collect();
    cli_a
        .ensure_models(EnsureModelsRequest {
            custom_blends: batch_a.clone(),
            ..Default::default()
        })
        .await
        .expect("cli_a 60");
    cli_b
        .ensure_models(EnsureModelsRequest {
            custom_blends: batch_b,
            ..Default::default()
        })
        .await
        .expect("cli_b 40");
    let info = srv.info();
    assert_eq!(info.active_blends, 100);
    assert_eq!(info.max_blends, 100);

    // 3. Client C tries to add a 101st distinct blend -> ErrBlendLimitReached
    let cli_c = Client::new(&url, "").await.expect("cli_c");
    let err = cli_c
        .ensure_models(EnsureModelsRequest {
            custom_blends: vec![make_test_blend(200, 0.991)],
            ..Default::default()
        })
        .await
        .expect_err("expected blend limit reached");
    assert!(
        err.to_string()
            .contains(&RemoteError::BlendLimitReached.to_string()),
        "got {err}"
    );

    // 4. Client A regenerates its first blend -> displaced seamlessly
    let mut regen_a = batch_a;
    regen_a[0] = make_test_blend(200, 0.991);
    let info = cli_a
        .ensure_models(EnsureModelsRequest {
            custom_blends: regen_a,
            ..Default::default()
        })
        .await
        .expect("regen should succeed");
    assert_eq!(info.active_blends, 100);

    cli_a.close().await;
    cli_b.close().await;
    cli_c.close().await;
    srv.stop().await;
}

struct TrackingTranslateBackend {
    models: Mutex<BTreeMap<String, ModelState>>,
    ensured: Mutex<Vec<String>>,
    translated: Mutex<Vec<String>>,
}

#[async_trait]
impl TranslateBackend for TrackingTranslateBackend {
    async fn translate(&self, req: TranslateRequest) -> Result<TranslateResponse, String> {
        self.translated.lock().push(req.model.clone());
        Ok(TranslateResponse {
            translated_text: format!("translated:{}", req.text),
            source_lang: "es".to_string(),
            provider: format!("Ollama ({})", req.model),
            ..Default::default()
        })
    }

    async fn ensure_model(
        &self,
        model: &str,
        _on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        self.ensured.lock().push(model.to_string());
        let st = ModelState {
            kind: MODEL_KIND_TRANSLATE.to_string(),
            id: model.to_string(),
            display_name: model.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            provider: "Ollama".to_string(),
            ..Default::default()
        };
        self.models.lock().insert(model.to_string(), st.clone());
        Ok(st)
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        self.models.lock().values().cloned().collect()
    }

    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(Vec::new())
    }

    async fn apply_updates(
        &self,
        _models: &[String],
        _on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        Ok(())
    }

    fn provider(&self) -> String {
        "Ollama".to_string()
    }

    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

// 8. TestServerTranslateModelOwnedByServer
#[tokio::test]
async fn test_server_translate_model_owned_by_server() {
    let tr = Arc::new(TrackingTranslateBackend {
        models: Mutex::new(BTreeMap::new()),
        ensured: Mutex::new(Vec::new()),
        translated: Mutex::new(Vec::new()),
    });
    let srv = Server::new(ServerConfig {
        translate_model: "translategemma:4b".to_string(),
        translate: Some(tr.clone()),
        ..Default::default()
    });
    srv.start();
    assert_eq!(srv.info().translate_model, "translategemma:4b");
    let (url, _jh) = spawn_http_server(&srv).await;

    let http = reqwest::Client::new();
    let resp = http
        .post(format!("{url}/v1/models/ensure"))
        .json(&EnsureModelsRequest {
            ensure_translate: true,
            translate_models: vec!["untrusted-client-model:99b".to_string()],
            ..Default::default()
        })
        .send()
        .await
        .expect("ensure");
    assert_eq!(resp.status(), reqwest::StatusCode::OK);
    let ensure_info: crate::InfoResponse = resp.json().await.expect("json");
    assert_eq!(ensure_info.translate_model, "translategemma:4b");

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if srv.is_model_ready(MODEL_KIND_TRANSLATE, "translategemma:4b") {
            break;
        }
        tokio::time::sleep(Duration::from_millis(15)).await;
    }
    assert_eq!(*tr.ensured.lock(), vec!["translategemma:4b".to_string()]);

    let t_resp = http
        .post(format!("{url}/v1/translate"))
        .json(&TranslateRequest {
            text: "Hola".to_string(),
            target_lang: "en".to_string(),
            model: "untrusted-client-model:99b".to_string(),
            ..Default::default()
        })
        .send()
        .await
        .expect("translate");
    assert_eq!(t_resp.status(), reqwest::StatusCode::OK);
    assert_eq!(*tr.translated.lock(), vec!["translategemma:4b".to_string()]);

    let def_srv = Server::new(ServerConfig {
        translate: Some(tr),
        ..Default::default()
    });
    assert_eq!(def_srv.info().translate_model, DEFAULT_OLLAMA_MODEL);

    srv.stop().await;
}

// 9. TestServerManagedSTTModelIgnoresClientOverride
#[tokio::test]
async fn test_server_managed_stt_model_ignores_client_override() {
    let stt_back = MockSttBackend::empty();
    let srv = Server::new(ServerConfig {
        stt_model: "small".to_string(),
        stt: Some(stt_back.clone()),
        ..Default::default()
    });
    srv.start();
    let (url, _jh) = spawn_http_server(&srv).await;

    assert_eq!(srv.info().stt_model, "whisper_small");

    let http = reqwest::Client::new();
    let resp = http
        .post(format!("{url}/v1/models/ensure"))
        .json(&EnsureModelsRequest {
            stt_models: vec!["whisper_turbo".to_string()],
            ..Default::default()
        })
        .send()
        .await
        .expect("ensure");
    assert_eq!(resp.status(), reqwest::StatusCode::OK);
    let ensure_info: crate::InfoResponse = resp.json().await.expect("json");
    assert_eq!(ensure_info.stt_model, "whisper_small");

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if srv.is_model_ready(MODEL_KIND_STT, "whisper_small") {
            break;
        }
        tokio::time::sleep(Duration::from_millis(15)).await;
    }
    assert_eq!(
        stt_back.inner.lock().ensured,
        vec!["whisper_small".to_string()]
    );

    let resp2 = http
        .post(format!("{url}/v1/models/ensure"))
        .json(&EnsureModelsRequest {
            ensure_stt: true,
            ..Default::default()
        })
        .send()
        .await
        .expect("ensure_stt");
    assert_eq!(resp2.status(), reqwest::StatusCode::OK);

    let pcm = encode_pcm16le(&[0.1, -0.1, 0.2, -0.2]);
    let t_resp = http
        .post(format!("{url}/v1/stt/transcribe"))
        .header("Content-Type", "application/octet-stream")
        .header("X-TownCrier-STT-Model", "whisper_turbo")
        .header("X-TownCrier-STT-Prompt-B64", "aGVsbG8gIHdvcmxkCg==")
        .body(pcm)
        .send()
        .await
        .expect("transcribe");
    assert_eq!(t_resp.status(), reqwest::StatusCode::OK);

    {
        let inner = stt_back.inner.lock();
        assert_eq!(inner.transcribed, vec!["whisper_small".to_string()]);
        assert_eq!(inner.last_prompt.as_deref(), Some("hello world"));
    }

    let def_srv = Server::new(ServerConfig {
        stt: Some(stt_back),
        ..Default::default()
    });
    assert_eq!(def_srv.info().stt_model, crate::DEFAULT_STT_MODEL);

    srv.stop().await;
}

struct UpdateFilterMockTts(Arc<MockTtsBackend>);

#[async_trait]
impl TtsBackend for UpdateFilterMockTts {
    fn synthesize(&self, t: &str, v: &str, s: f32) -> Result<(Vec<f32>, u32), String> {
        self.0.synthesize(t, v, s)
    }
    fn synthesize_stream(
        &self,
        t: &str,
        v: &str,
        s: f32,
        cb: &mut dyn FnMut(&[f32], u32) -> bool,
    ) -> Result<(), String> {
        self.0.synthesize_stream(t, v, s, cb)
    }
    async fn ensure_model(
        &self,
        f: &str,
        cb: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        self.0.ensure_model(f, cb).await
    }
    fn inspect_models(&self) -> Vec<ModelState> {
        self.0.inspect_models()
    }
    fn sync_blends(&self, b: &[CustomVoiceBlend]) -> Result<(), String> {
        self.0.sync_blends(b)
    }
    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(vec![
            ModelUpdateInfo {
                id: "kokoro".to_string(),
                display_name: "Kokoro-82M".to_string(),
                update_available: true,
                reason: "kokoro update".to_string(),
            },
            ModelUpdateInfo {
                id: "supertonic".to_string(),
                display_name: "Supertonic INT8".to_string(),
                update_available: true,
                reason: "supertonic update".to_string(),
            },
        ])
    }
    async fn apply_updates(
        &self,
        f: &[String],
        cb: Option<ProgressCallback>,
    ) -> Result<(), String> {
        self.0.apply_updates(f, cb).await
    }
    fn voices(&self) -> Vec<String> {
        self.0.voices()
    }
    fn num_speakers(&self) -> i32 {
        self.0.num_speakers()
    }
    fn loaded_families(&self) -> Vec<String> {
        self.0.loaded_families()
    }
    fn provider(&self) -> String {
        self.0.provider()
    }
    fn close(&self) -> Result<(), String> {
        self.0.close()
    }
}

struct UpdateFilterMockStt(Arc<MockSttBackend>);

#[async_trait]
impl SttBackend for UpdateFilterMockStt {
    async fn transcribe(
        &self,
        f: &str,
        s: &[f32],
        sr: u32,
        l: &[String],
    ) -> Result<SttTranscribeResponse, String> {
        self.0.transcribe(f, s, sr, l).await
    }
    async fn ensure_model(
        &self,
        f: &str,
        cb: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        self.0.ensure_model(f, cb).await
    }
    fn inspect_models(&self) -> Vec<ModelState> {
        self.0.inspect_models()
    }
    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(vec![
            ModelUpdateInfo {
                id: "whisper_turbo".to_string(),
                display_name: "Whisper Large-v3-Turbo (Q5_0)".to_string(),
                update_available: false,
                reason: String::new(),
            },
            ModelUpdateInfo {
                id: "whisper_small".to_string(),
                display_name: "Whisper Small (Q5_1)".to_string(),
                update_available: true,
                reason: String::new(),
            },
        ])
    }
    async fn apply_updates(
        &self,
        f: &[String],
        cb: Option<ProgressCallback>,
    ) -> Result<(), String> {
        self.0.apply_updates(f, cb).await
    }
    fn provider(&self) -> String {
        self.0.provider()
    }
    fn close(&self) -> Result<(), String> {
        self.0.close()
    }
}

struct UpdateFilterMockTranslate;

#[async_trait]
impl TranslateBackend for UpdateFilterMockTranslate {
    async fn translate(&self, req: TranslateRequest) -> Result<TranslateResponse, String> {
        MockTranslateBackend.translate(req).await
    }
    async fn ensure_model(
        &self,
        model: &str,
        cb: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        MockTranslateBackend.ensure_model(model, cb).await
    }
    fn inspect_models(&self) -> Vec<ModelState> {
        MockTranslateBackend.inspect_models()
    }
    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(vec![
            ModelUpdateInfo {
                id: "gemma4:12b".to_string(),
                display_name: "gemma4:12b".to_string(),
                update_available: false,
                reason: String::new(),
            },
            ModelUpdateInfo {
                id: "qwen3:8b".to_string(),
                display_name: "qwen3:8b".to_string(),
                update_available: false,
                reason: String::new(),
            },
            ModelUpdateInfo {
                id: "gemma3:4b".to_string(),
                display_name: "gemma3:4b".to_string(),
                update_available: false,
                reason: String::new(),
            },
        ])
    }
    async fn apply_updates(
        &self,
        m: &[String],
        cb: Option<ProgressCallback>,
    ) -> Result<(), String> {
        MockTranslateBackend.apply_updates(m, cb).await
    }
    fn provider(&self) -> String {
        MockTranslateBackend.provider()
    }
    fn close(&self) -> Result<(), String> {
        MockTranslateBackend.close()
    }
}

// 10. TestServerCheckUpdatesFiltersToConfiguredModelsOnly
#[tokio::test]
async fn test_server_check_updates_filters_to_configured_models_only() {
    let inner_tts = MockTtsBackend::new();
    {
        let mut inner = inner_tts.inner.lock();
        inner.models.insert(
            "kokoro".to_string(),
            ModelState {
                kind: MODEL_KIND_TTS.to_string(),
                id: "kokoro".to_string(),
                display_name: "Kokoro-82M".to_string(),
                status: MODEL_STATUS_READY.to_string(),
                loaded: true,
                ..Default::default()
            },
        );
        inner.models.insert(
            "supertonic".to_string(),
            ModelState {
                kind: MODEL_KIND_TTS.to_string(),
                id: "supertonic".to_string(),
                display_name: "Supertonic INT8".to_string(),
                status: MODEL_STATUS_READY.to_string(),
                loaded: true,
                ..Default::default()
            },
        );
    }

    let srv = Server::new(ServerConfig {
        tts_models: vec!["kokoro".to_string()],
        stt_model: "whisper_turbo".to_string(),
        translate_model: "gemma4:12b".to_string(),
        tts: Some(Arc::new(UpdateFilterMockTts(inner_tts))),
        stt: Some(Arc::new(UpdateFilterMockStt(MockSttBackend::new()))),
        translate: Some(Arc::new(UpdateFilterMockTranslate)),
        ..Default::default()
    });
    srv.check_updates_now().await.expect("check_updates_now");

    let info = srv.info();
    for forbidden in [
        "tts:supertonic",
        "stt:whisper_small",
        "translate:qwen3:8b",
        "translate:gemma3:4b",
    ] {
        assert!(
            !info.models.contains_key(forbidden),
            "expected {forbidden} to be filtered out, got {:?}",
            info.models.keys().collect::<Vec<_>>()
        );
    }
    let kok = info.models.get("tts:kokoro").expect("tts:kokoro missing");
    assert!(kok.update_available);
    assert!(info.models.contains_key("stt:whisper_turbo"));
    assert!(info.models.contains_key("translate:gemma4:12b"));
}

// 11. TestPeerDiscoveryResponderInvisibleToClientDiscovery
#[tokio::test]
async fn test_peer_discovery_responder_invisible_to_client_discovery() {
    let probe_sock = UdpSocket::bind("127.0.0.1:0").await.expect("bind probe");
    let port = probe_sock.local_addr().expect("addr").port();
    drop(probe_sock);

    let (cancel_tx, cancel_rx) = watch::channel(false);
    start_peer_discovery_responder(
        cancel_rx,
        port,
        Arc::new(|| DiscoveryBeacon {
            name: "dev-tts-cpu".to_string(),
            port: 8770,
            state: STATE_READY.to_string(),
            capabilities: Capabilities {
                tts: true,
                ..Default::default()
            },
            allowed_tts_models: vec!["supertonic".to_string(), "piper".to_string()],
            ..Default::default()
        }),
    )
    .await
    .expect("start_peer_discovery_responder");

    let cli = UdpSocket::bind("127.0.0.1:0").await.expect("bind client");
    let dst = format!("127.0.0.1:{port}");
    let mut buf = [0u8; 4096];

    // Standard desktop client probes must be ignored silently.
    for magic in [DISCOVERY_MAGIC, LEGACY_DISCOVERY_MAGIC] {
        cli.send_to(magic.as_bytes(), &dst).await.expect("send");
        let res = tokio::time::timeout(Duration::from_millis(120), cli.recv_from(&mut buf)).await;
        assert!(
            res.is_err(),
            "expected peer responder to ignore {magic:?}, but got reply"
        );
    }

    // Primary worker peer probe receives beacon with role="peer".
    cli.send_to(PEER_DISCOVERY_MAGIC.as_bytes(), &dst)
        .await
        .expect("send peer magic");
    let (n, _) = tokio::time::timeout(Duration::from_secs(1), cli.recv_from(&mut buf))
        .await
        .expect("timeout")
        .expect("recv_from");
    let beacon: DiscoveryBeacon = serde_json::from_slice(&buf[..n]).expect("unmarshal beacon");
    assert_eq!(beacon.role, "peer");
    assert_eq!(beacon.name, "dev-tts-cpu");
    assert_eq!(
        beacon.allowed_tts_models,
        vec!["supertonic".to_string(), "piper".to_string()]
    );

    let _ = cancel_tx.send(true);
}

// 12. TestServerPreloadsConfiguredAllowedTTSModelsOnStart
#[tokio::test]
async fn test_server_preloads_configured_allowed_tts_models_on_start() {
    let tts_back = MockTtsBackend::new();
    let srv = Server::new(ServerConfig {
        tts_models: vec![
            "supertonic".to_string(),
            "kitten_mini".to_string(),
            "piper".to_string(),
        ],
        preload_allowed_tts: true,
        tts: Some(tts_back),
        ..Default::default()
    });
    srv.start();

    let deadline = tokio::time::Instant::now() + Duration::from_secs(3);
    let mut ok = false;
    while tokio::time::Instant::now() < deadline {
        let info = srv.info();
        if info
            .models
            .get("tts:supertonic")
            .is_some_and(|m| m.status == MODEL_STATUS_READY)
            && info
                .models
                .get("tts:kitten_mini")
                .is_some_and(|m| m.status == MODEL_STATUS_READY)
            && info
                .models
                .get("tts:piper")
                .is_some_and(|m| m.status == MODEL_STATUS_READY)
        {
            ok = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(15)).await;
    }
    assert!(ok, "expected allowed TTS models preloaded on start");
    srv.stop().await;
}

// 13. TestServerRejectsDisallowedInlineBlendBeforeEnqueue
#[tokio::test]
async fn test_server_rejects_disallowed_inline_blend_before_enqueue() {
    let tts_back = MockTtsBackend::new();
    let srv = Server::new(ServerConfig {
        tts_models: vec!["kokoro".to_string()],
        auto_install_missing: Some(true),
        tts: Some(tts_back.clone()),
        ..Default::default()
    });
    srv.start();
    let (url, _jh) = spawn_http_server(&srv).await;

    let body = SynthesizeRequest {
        text: "hello disallowed blend".to_string(),
        voice_id: "supertonic_blend:custom".to_string(),
        speed: 1.0,
        stream: false,
        blend: Some(CustomVoiceBlend {
            name: "CPU Mix".to_string(),
            family: "supertonic".to_string(),
            voice_a: "supertonic:f1".to_string(),
            voice_b: "supertonic:m1".to_string(),
            weight_b: 0.5,
            ..Default::default()
        }),
    };
    let resp = reqwest::Client::new()
        .post(format!("{url}/v1/tts/synthesize"))
        .json(&body)
        .send()
        .await
        .expect("POST");
    assert_eq!(resp.status(), reqwest::StatusCode::BAD_REQUEST);

    let info = srv.info();
    assert_eq!(info.active_blends, 0);
    assert!(!info.models.contains_key("tts:supertonic"));
    assert_eq!(
        tts_back
            .inner
            .lock()
            .ensure_count
            .get("supertonic")
            .copied()
            .unwrap_or(0),
        0
    );

    srv.stop().await;
}
