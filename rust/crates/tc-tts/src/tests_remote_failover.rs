//! Ported from Go `pkg/tts/remote_failover_test.go`.
//!
//! Checklist of Go tests in `remote_failover_test.go`:
//! - [x] `TestCollectRequiredTTSModelsCoversMappings` -> `collect_required_tts_models_covers_mappings`
//! - [x] `TestFailoverEngineWaitsWhileDownloadingAndFallsBackOnlyOffline` -> `failover_engine_waits_while_downloading_and_falls_back_only_offline`
//! - [x] `TestHybridFailoverRoutingAndBlendSync` -> `hybrid_failover_routing_and_blend_sync`
//! - [x] `TestRemoteEnginePushCustomBlendsPreservesEnsureSTT` -> `remote_engine_push_custom_blends_preserves_ensure_stt`

use std::collections::BTreeMap;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use parking_lot::Mutex;
use tc_config::{
    default_config, CustomVoiceBlend, NotificationEventConfig, PlatformConfig, PlatformOverrides,
    ViewerConfig,
};
use tc_remote::{
    Client, EnsureModelsRequest, ModelState, ModelUpdateInfo, ProgressCallback, Server,
    ServerConfig, TtsBackend, MODEL_KIND_TTS, MODEL_STATUS_READY,
};
use tokio::net::TcpListener;

use crate::tests_auto_blend::BLEND_TEST_MUTEX;
use crate::{
    collect_required_tts_models, custom_voice_blends, set_custom_voice_blends, BlendSyncEngine,
    Engine, FailoverConfig, FailoverEngine, RemoteEngine, Result as TtsResult, MODEL_KITTEN_MINI,
    MODEL_KOKORO, MODEL_PIPER, MODEL_SUPERTONIC, MODE_LOCAL_FALLBACK,
};

struct StubTtsBackend {
    ready: Mutex<bool>,
    last_voice_id: Mutex<String>,
    synth_samples: Vec<f32>,
    synth_count: AtomicUsize,
    synced_blends: Mutex<Vec<CustomVoiceBlend>>,
}

impl StubTtsBackend {
    fn new(ready: bool, synth_samples: Vec<f32>) -> Self {
        Self {
            ready: Mutex::new(ready),
            last_voice_id: Mutex::new(String::new()),
            synth_samples,
            synth_count: AtomicUsize::new(0),
            synced_blends: Mutex::new(Vec::new()),
        }
    }
}

#[async_trait]
impl TtsBackend for StubTtsBackend {
    fn synthesize(
        &self,
        _text: &str,
        voice_id: &str,
        _speed: f32,
    ) -> Result<(Vec<f32>, u32), String> {
        *self.last_voice_id.lock() = voice_id.to_string();
        self.synth_count.fetch_add(1, Ordering::SeqCst);
        Ok((self.synth_samples.clone(), 24000))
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
        _on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        *self.ready.lock() = true;
        Ok(ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: family.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            provider: "CUDA".to_string(),
            ..Default::default()
        })
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        if !*self.ready.lock() {
            return Vec::new();
        }
        vec![ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: MODEL_KOKORO.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            provider: "CUDA".to_string(),
            ..Default::default()
        }]
    }

    fn sync_blends(&self, blends: &[CustomVoiceBlend]) -> Result<(), String> {
        *self.synced_blends.lock() = blends.to_vec();
        Ok(())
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

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".to_string()]
    }

    fn num_speakers(&self) -> i32 {
        54
    }

    fn loaded_families(&self) -> Vec<String> {
        vec![MODEL_KOKORO.to_string()]
    }

    fn provider(&self) -> String {
        "CUDA".to_string()
    }

    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

struct StubLocalEngine {
    closed: Arc<AtomicBool>,
    synth_samples: Vec<f32>,
    synth_count: Arc<AtomicUsize>,
    synced_blends: Arc<Mutex<Vec<CustomVoiceBlend>>>,
}

impl StubLocalEngine {
    fn new(synth_samples: Vec<f32>) -> Arc<Self> {
        Arc::new(Self {
            closed: Arc::new(AtomicBool::new(false)),
            synth_samples,
            synth_count: Arc::new(AtomicUsize::new(0)),
            synced_blends: Arc::new(Mutex::new(Vec::new())),
        })
    }
}

impl Engine for StubLocalEngine {
    fn synthesize(&self, _text: &str, _voice_id: &str, _speed: f32) -> TtsResult<(Vec<f32>, u32)> {
        self.synth_count.fetch_add(1, Ordering::SeqCst);
        let out = if self.synth_samples.is_empty() {
            vec![0.99]
        } else {
            self.synth_samples.clone()
        };
        Ok((out, 22050))
    }

    fn voices(&self) -> Vec<String> {
        vec!["af_bella".to_string()]
    }

    fn num_speakers(&self) -> usize {
        11
    }

    fn close(&self) -> TtsResult<()> {
        self.closed.store(true, Ordering::SeqCst);
        Ok(())
    }
}

impl BlendSyncEngine for StubLocalEngine {
    fn sync_custom_blends(&self, blends: &[CustomVoiceBlend]) -> TtsResult<()> {
        *self.synced_blends.lock() = blends.to_vec();
        Ok(())
    }
}

async fn spawn_test_server(
    backend: Arc<StubTtsBackend>,
) -> (Arc<Server>, String, tokio::task::JoinHandle<()>) {
    let srv = Server::new(ServerConfig {
        tts: Some(backend),
        ..Default::default()
    });
    srv.start();
    let app = srv.router();
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (srv, format!("http://{addr}"), handle)
}

#[test]
fn collect_required_tts_models_covers_mappings() {
    let mut cfg = default_config();
    cfg.tts.enabled_models = vec![MODEL_SUPERTONIC.to_string()];
    cfg.global_chat_rules.default_voice = "af_bella".to_string();
    let mut notifs = BTreeMap::new();
    notifs.insert(
        "sub".to_string(),
        NotificationEventConfig {
            enabled: true,
            voice: "piper:0".to_string(),
            ..Default::default()
        },
    );
    cfg.platforms.insert(
        "twitch".to_string(),
        PlatformConfig {
            overrides: PlatformOverrides {
                default_voice: "kitten_mini:expr-voice-2-f".to_string(),
                ..Default::default()
            },
            notifications: notifs,
            ..Default::default()
        },
    );
    cfg.viewers.insert(
        "vip_user".to_string(),
        ViewerConfig {
            voice: "kokoro_intl:jf_alpha".to_string(),
            ..Default::default()
        },
    );
    cfg.tts.custom_blends = vec![CustomVoiceBlend {
        id: "kokoro_blend:host".to_string(),
        family: "kokoro".to_string(),
        voice_a: "af_bella".to_string(),
        voice_b: "am_adam".to_string(),
        weight_b: 0.5,
        ..Default::default()
    }];

    let got = collect_required_tts_models(&cfg);
    for fam in [
        MODEL_SUPERTONIC,
        MODEL_KOKORO,
        MODEL_PIPER,
        MODEL_KITTEN_MINI,
    ] {
        assert!(got.iter().any(|m| m == fam), "missing {fam} in {got:?}");
    }
}

#[tokio::test]
async fn failover_engine_waits_while_downloading_and_falls_back_only_offline() {
    let _blend_lock = BLEND_TEST_MUTEX.lock().await;
    struct BlendCleanupGuard;
    impl Drop for BlendCleanupGuard {
        fn drop(&mut self) {
            set_custom_voice_blends(&[]);
        }
    }
    let _blend_guard = BlendCleanupGuard;

    set_custom_voice_blends(&[CustomVoiceBlend {
        id: "kokoro_blend:warm".to_string(),
        name: "Warm".to_string(),
        family: "kokoro".to_string(),
        voice_a: "af_bella".to_string(),
        voice_b: "am_adam".to_string(),
        weight_b: 0.4,
        gender: String::new(),
        pitch: 0.0,
    }]);

    let back = Arc::new(StubTtsBackend::new(false, vec![0.42, 0.43]));
    let (srv, url, srv_handle) = spawn_test_server(back.clone()).await;

    let cli = Client::new(&url, "").await.unwrap();
    let rem_eng = Arc::new(RemoteEngine::new(cli.clone(), &[MODEL_KOKORO]).unwrap());

    let local_created = Arc::new(AtomicUsize::new(0));
    let local_stub = StubLocalEngine::new(vec![]);
    let local_stub_clone = local_stub.clone();
    let local_created_clone = local_created.clone();

    let failover = FailoverEngine::new(FailoverConfig {
        remote: rem_eng,
        remote_families: Vec::new(),
        primary_local: None,
        fallback_to_local: true,
        local_ready_check: Some(Arc::new(|| true)),
        local_factory: Some(Arc::new(move || {
            local_created_clone.fetch_add(1, Ordering::SeqCst);
            Ok(local_stub_clone.clone() as Arc<dyn BlendSyncEngine>)
        })),
        fallback_unload_grace: Duration::from_millis(50),
        on_mode_change: None,
    })
    .unwrap();

    // 1. Server ONLINE but kokoro not ready yet -> wait on server (NO local fallback)
    let (samples, sr) = failover
        .synthesize("hello chat", "kokoro_blend:warm", 1.0)
        .await
        .unwrap();
    assert_eq!(sr, 24000);
    assert_eq!(samples, vec![0.42, 0.43]);
    assert_eq!(local_created.load(Ordering::SeqCst), 0);
    let got_voice = back.last_voice_id.lock().clone();
    assert!(!got_voice.is_empty() && got_voice != "kokoro_blend:warm");

    // 2. Server goes OFFLINE -> lazy fallback to local engine
    srv_handle.abort();
    srv.stop().await;
    cli.mark_offline(Some("offline"));

    let mut streamed = Vec::new();
    failover
        .synthesize_stream("offline fallback", "af_bella", 1.0, &mut |s, _rate| {
            streamed.extend_from_slice(s);
            true
        })
        .await
        .unwrap();
    assert_eq!(streamed, vec![0.99]);
    assert_eq!(local_created.load(Ordering::SeqCst), 1);
    assert_eq!(failover.active_mode(), MODE_LOCAL_FALLBACK);

    // 3. Reconnect -> local fallback unloads after grace period
    let back2 = Arc::new(StubTtsBackend::new(true, vec![0.5]));
    let (srv2, _url2, srv2_handle) = spawn_test_server(back2).await;
    cli.update_info_from_response(srv2.info());

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while !local_stub.closed.load(Ordering::SeqCst) && tokio::time::Instant::now() < deadline {
        tokio::time::sleep(Duration::from_millis(15)).await;
    }
    assert!(
        local_stub.closed.load(Ordering::SeqCst),
        "expected temporary local fallback engine to unload after recovery"
    );

    failover.close().unwrap();
    cli.close().await;
    srv2_handle.abort();
    srv2.stop().await;
}

#[tokio::test]
async fn hybrid_failover_routing_and_blend_sync() {
    let _blend_lock = BLEND_TEST_MUTEX.lock().await;
    struct BlendCleanupGuard;
    impl Drop for BlendCleanupGuard {
        fn drop(&mut self) {
            set_custom_voice_blends(&[]);
        }
    }
    let _blend_guard = BlendCleanupGuard;

    let back = Arc::new(StubTtsBackend::new(true, vec![0.42]));
    let (srv, url, srv_handle) = spawn_test_server(back.clone()).await;

    let cli = Client::new(&url, "").await.unwrap();
    let rem_eng = Arc::new(RemoteEngine::new(cli.clone(), &[MODEL_KOKORO]).unwrap());

    let primary_local = StubLocalEngine::new(vec![0.11]);
    let fallback_stub = StubLocalEngine::new(vec![0.88]);
    let fb_clone = fallback_stub.clone();

    let fe = FailoverEngine::new(FailoverConfig {
        remote: rem_eng,
        remote_families: vec![MODEL_KOKORO.to_string()],
        primary_local: Some(primary_local.clone() as Arc<dyn BlendSyncEngine>),
        fallback_to_local: true,
        local_ready_check: Some(Arc::new(|| true)),
        local_factory: Some(Arc::new(move || {
            Ok(fb_clone.clone() as Arc<dyn BlendSyncEngine>)
        })),
        fallback_unload_grace: Duration::from_secs(60),
        on_mode_change: None,
    })
    .unwrap();

    // 1. CPU model (supertonic) routes directly to PrimaryLocal without calling Remote
    let (s_local, _) = fe
        .synthesize("fast cpu line", "supertonic:f1", 1.0)
        .await
        .unwrap();
    assert_eq!(s_local, vec![0.11]);
    assert_eq!(primary_local.synth_count.load(Ordering::SeqCst), 1);
    assert_eq!(back.synth_count.load(Ordering::SeqCst), 0);

    // 2. GPU model (kokoro) routes to RemoteEngine when online
    let (s_rem, _) = fe.synthesize("gpu line", "af_bella", 1.0).await.unwrap();
    assert_eq!(s_rem, vec![0.42]);

    // 3. SyncCustomBlends pushes ONLY Kokoro blends to Remote while keeping BOTH locally
    let blends = vec![
        CustomVoiceBlend {
            id: "kokoro_blend:k_mix".to_string(),
            name: "K Mix".to_string(),
            family: MODEL_KOKORO.to_string(),
            voice_a: "af_bella".to_string(),
            voice_b: "am_adam".to_string(),
            weight_b: 0.5,
            gender: String::new(),
            pitch: 0.0,
        },
        CustomVoiceBlend {
            id: "supertonic_blend:s_mix".to_string(),
            name: "S Mix".to_string(),
            family: MODEL_SUPERTONIC.to_string(),
            voice_a: "supertonic:f1".to_string(),
            voice_b: "supertonic:m1".to_string(),
            weight_b: 0.5,
            gender: String::new(),
            pitch: 0.0,
        },
    ];
    fe.sync_custom_blends(&blends).await.unwrap();
    assert_eq!(custom_voice_blends().len(), 2);
    let rem_blends = back.synced_blends.lock().clone();
    assert_eq!(rem_blends.len(), 1);
    assert_eq!(rem_blends[0].family, MODEL_KOKORO);
    assert_eq!(primary_local.synced_blends.lock().len(), 2);

    // 4. Server offline -> Kokoro falls back lazily while Supertonic stays on PrimaryLocal
    srv_handle.abort();
    srv.stop().await;
    cli.mark_offline(Some("offline"));

    let (s_fb, _) = fe
        .synthesize("offline kokoro", "af_bella", 1.0)
        .await
        .unwrap();
    assert_eq!(s_fb, vec![0.88]);
    let (s_local2, _) = fe
        .synthesize("still primary local", "supertonic:f1", 1.0)
        .await
        .unwrap();
    assert_eq!(s_local2, vec![0.11]);

    fe.close().unwrap();
    cli.close().await;
}

#[tokio::test]
async fn remote_engine_push_custom_blends_preserves_ensure_stt() {
    let back = Arc::new(StubTtsBackend::new(true, vec![0.1]));
    let (srv, url, srv_handle) = spawn_test_server(back).await;

    let cli = Client::new(&url, "").await.unwrap();
    cli.ensure_models(EnsureModelsRequest {
        tts_models: vec![MODEL_KOKORO.to_string()],
        ensure_stt: true,
        ensure_translate: true,
        ..Default::default()
    })
    .await
    .unwrap();

    let rem_eng = RemoteEngine::new(cli.clone(), &[MODEL_KOKORO]).unwrap();
    rem_eng
        .push_custom_blends(&[CustomVoiceBlend {
            id: "kokoro_blend:k_mix".to_string(),
            name: "K Mix".to_string(),
            family: MODEL_KOKORO.to_string(),
            voice_a: "af_bella".to_string(),
            voice_b: "am_adam".to_string(),
            weight_b: 0.5,
            gender: String::new(),
            pitch: 0.0,
        }])
        .await
        .unwrap();

    let desired = cli.desired_models();
    assert!(desired.ensure_stt);
    assert!(desired.ensure_translate);

    rem_eng.close().unwrap();
    cli.close().await;
    srv_handle.abort();
    srv.stop().await;
}

#[tokio::test]
async fn remote_engine_synthesize_stream_decodes_multi_sample_f32_frames() {
    use crate::AsyncEngine;

    // 128 f32 samples (512 bytes) ensures byte_len != num_samples and catches missing `* 4`.
    let expected: Vec<f32> = (0..128).map(|i| (i as f32 - 64.0) / 100.0).collect();
    let back = Arc::new(StubTtsBackend::new(true, expected.clone()));
    let (srv, url, srv_handle) = spawn_test_server(back).await;

    let cli = Client::new(&url, "").await.unwrap();
    let rem_eng = RemoteEngine::new(cli.clone(), &[MODEL_KOKORO]).unwrap();

    let mut received = Vec::new();
    let mut got_sr = 0u32;
    rem_eng
        .synthesize_stream("hello stream", "af_bella", 1.0, &mut |samples, sr| {
            got_sr = sr;
            received.extend_from_slice(samples);
            true
        })
        .await
        .expect("synthesize_stream must decode full f32LE PCM frames");

    assert_eq!(got_sr, 24000);
    assert_eq!(received.len(), expected.len());
    for (a, b) in received.iter().zip(expected.iter()) {
        assert!((a - b).abs() < 1e-6, "sample mismatch: got {a}, want {b}");
    }

    rem_eng.close().unwrap();
    cli.close().await;
    srv_handle.abort();
    srv.stop().await;
}

#[test]
fn sync_async_engine_streaming_decodes_multi_frame_f32_pcm() {
    use crate::{StreamingEngine, SyncAsyncEngine};
    use axum::body::Body;
    use axum::http::header::CONTENT_TYPE;
    use axum::routing::post;
    use axum::Router;
    use tc_remote::encode_pcm_frame;

    let rt = tokio::runtime::Builder::new_multi_thread()
        .worker_threads(2)
        .enable_all()
        .build()
        .unwrap();

    let frame1: Vec<f32> = (0..64).map(|i| i as f32 * 0.01).collect();
    let frame2: Vec<f32> = (64..140).map(|i| i as f32 * 0.01).collect();
    let mut raw_stream = encode_pcm_frame(24000, &frame1).unwrap();
    raw_stream.extend_from_slice(&encode_pcm_frame(24000, &frame2).unwrap());
    let expected_all: Vec<f32> = frame1.into_iter().chain(frame2).collect();

    let (url, srv_handle) = rt.block_on(async move {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let bytes_payload = raw_stream.clone();
        let app = Router::new()
            .route(
                "/v1/health",
                axum::routing::get(|| async {
                    axum::Json(serde_json::json!({
                        "state": "ready",
                        "capabilities": {"tts": true},
                        "loaded_families": ["kokoro"],
                        "voices": ["af_bella"]
                    }))
                }),
            )
            .route(
                "/v1/tts/synthesize",
                post(move || {
                    let payload = bytes_payload.clone();
                    async move {
                        let chunks: Vec<Result<Vec<u8>, std::io::Error>> =
                            payload.chunks(17).map(|c| Ok(c.to_vec())).collect();
                        (
                            [(CONTENT_TYPE, "application/octet-stream")],
                            Body::from_stream(futures_util::stream::iter(chunks)),
                        )
                    }
                }),
            );
        let h = tokio::spawn(async move {
            let _ = axum::serve(listener, app).await;
        });
        (format!("http://{addr}"), h)
    });

    let cli = rt.block_on(Client::new(&url, "")).unwrap();
    let rem_eng = Arc::new(RemoteEngine::new(cli.clone(), &[MODEL_KOKORO]).unwrap());
    let adapter = SyncAsyncEngine::new(rem_eng, rt.handle().clone());

    let mut received = Vec::new();
    adapter
        .synthesize_stream("split frame test", "af_bella", 1.0, &mut |samples, sr| {
            assert_eq!(sr, 24000);
            received.extend_from_slice(samples);
            true
        })
        .expect("SyncAsyncEngine streaming must reassemble split f32LE PCM frames");

    assert_eq!(received.len(), expected_all.len());
    for (a, b) in received.iter().zip(expected_all.iter()) {
        assert!((a - b).abs() < 1e-6);
    }

    rt.block_on(cli.close());
    srv_handle.abort();
}
