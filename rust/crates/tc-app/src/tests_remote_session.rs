//! Unit tests mirroring `internal/app/remote_session_test.go` (4).

use std::sync::Arc;

use async_trait::async_trait;
use tc_config::{Config, CustomVoiceBlend, ViewerConfig};
use tc_remote::{
    Client as RemoteClient, ModelState, ModelUpdateInfo, ProgressCallback, Server as RemoteServer,
    ServerConfig, SttBackend, SttTranscribeResponse, TtsBackend, MODEL_KIND_STT, MODEL_KIND_TTS,
    MODEL_STATUS_READY,
};
use tc_stt::{SegmenterConfig, MODEL_WHISPER_SMALL, MODEL_WHISPER_TURBO};
use tc_translate::PROVIDER_REMOTE;
use tc_tts::{
    FailoverConfig, FailoverEngine, RemoteEngine as TtsRemoteEngine, MODEL_KOKORO, MODEL_SUPERTONIC,
};
use tempfile::TempDir;
use tokio::net::TcpListener;

use crate::test_helpers::{new_test_session, MockSegmenter};

struct StubTtsBackend;

#[async_trait]
impl TtsBackend for StubTtsBackend {
    fn synthesize(
        &self,
        _text: &str,
        _voice: &str,
        _speed: f32,
    ) -> Result<(Vec<f32>, u32), String> {
        Ok((vec![0.1], 24_000))
    }
    fn synthesize_stream(
        &self,
        _text: &str,
        _voice: &str,
        _speed: f32,
        _cb: &mut dyn FnMut(&[f32], u32) -> bool,
    ) -> Result<(), String> {
        Ok(())
    }
    async fn ensure_model(
        &self,
        fam: &str,
        _cb: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        Ok(ModelState {
            kind: MODEL_KIND_TTS.into(),
            id: fam.into(),
            status: MODEL_STATUS_READY.into(),
            loaded: true,
            ..Default::default()
        })
    }
    fn inspect_models(&self) -> Vec<ModelState> {
        vec![ModelState {
            kind: MODEL_KIND_TTS.into(),
            id: "kokoro".into(),
            status: MODEL_STATUS_READY.into(),
            loaded: true,
            ..Default::default()
        }]
    }
    fn sync_blends(&self, _blends: &[CustomVoiceBlend]) -> Result<(), String> {
        Ok(())
    }
    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(Vec::new())
    }
    async fn apply_updates(
        &self,
        _ids: &[String],
        _cb: Option<ProgressCallback>,
    ) -> Result<(), String> {
        Ok(())
    }
    fn voices(&self) -> Vec<String> {
        vec!["af_heart".into()]
    }
    fn num_speakers(&self) -> i32 {
        1
    }
    fn loaded_families(&self) -> Vec<String> {
        vec!["kokoro".into()]
    }
    fn provider(&self) -> String {
        "CUDA".into()
    }
    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

struct StubSttBackend;

#[async_trait]
impl SttBackend for StubSttBackend {
    async fn transcribe(
        &self,
        _model: &str,
        _samples: &[f32],
        _sr: u32,
        _langs: &[String],
    ) -> Result<SttTranscribeResponse, String> {
        Ok(SttTranscribeResponse {
            text: "test".into(),
            detected_lang: "en".into(),
            ..Default::default()
        })
    }
    async fn ensure_model(
        &self,
        fam: &str,
        _cb: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        Ok(ModelState {
            kind: MODEL_KIND_STT.into(),
            id: fam.into(),
            status: MODEL_STATUS_READY.into(),
            loaded: true,
            ..Default::default()
        })
    }
    fn inspect_models(&self) -> Vec<ModelState> {
        vec![ModelState {
            kind: MODEL_KIND_STT.into(),
            id: MODEL_WHISPER_TURBO.into(),
            status: MODEL_STATUS_READY.into(),
            loaded: true,
            ..Default::default()
        }]
    }
    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(Vec::new())
    }
    async fn apply_updates(
        &self,
        _ids: &[String],
        _cb: Option<ProgressCallback>,
    ) -> Result<(), String> {
        Ok(())
    }
    fn provider(&self) -> String {
        "CUDA".into()
    }
    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn build_ensure_remote_models_request_and_translation_chain() {
    let mut cfg = Config::default();
    cfg.remote.enabled = true;
    cfg.remote.endpoint_url = "http://192.168.86.50:8770".into();
    cfg.remote.offload_tts = true;
    cfg.remote.offload_stt = true;
    cfg.remote.offload_translate = true;
    cfg.remote.fallback_to_local = true;
    cfg.remote.translate_model = "gemma3:4b".into();
    if let Some(ol) = cfg
        .translation
        .providers
        .iter_mut()
        .find(|p| p.provider == tc_config::TRANSLATION_PROVIDER_OLLAMA)
    {
        ol.enabled = true;
        ol.endpoint_url = "http://127.0.0.1:11434".into();
        ol.model = "gemma3:4b".into();
    }
    cfg.voice_subtitles.model_family = MODEL_WHISPER_SMALL.into();
    cfg.tts.enabled_models = vec![MODEL_KOKORO.into(), MODEL_SUPERTONIC.into()];
    cfg.viewers.insert(
        "chatter1".into(),
        ViewerConfig {
            voice: "piper:0".into(),
            ..Default::default()
        },
    );
    cfg.tts.custom_blends = vec![
        CustomVoiceBlend {
            id: "kokoro_blend:host".into(),
            name: "Host".into(),
            family: "kokoro".into(),
            voice_a: "af_bella".into(),
            voice_b: "am_adam".into(),
            weight_b: 0.5,
            ..Default::default()
        },
        CustomVoiceBlend {
            id: "supertonic_blend:cpu_mix".into(),
            name: "CPU Mix".into(),
            family: "supertonic".into(),
            voice_a: "supertonic:f1".into(),
            voice_b: "supertonic:m1".into(),
            weight_b: 0.5,
            ..Default::default()
        },
    ];

    let (s, _, _) = new_test_session(cfg.clone());
    s.set_remote_auth_token("my-secret-token").unwrap();
    assert_eq!(s.remote_auth_token(), "my-secret-token");

    let req = s.build_ensure_remote_models_request(&cfg);
    assert!(req.ensure_stt);
    assert!(req.stt_models.is_empty());
    assert!(req.ensure_translate);
    assert!(req.translate_models.is_empty());
    assert!(req.tts_models.is_empty());
    assert_eq!(req.custom_blends.len(), 2);

    // Connect to kokoro-only remote server
    let srv = RemoteServer::new(ServerConfig {
        tts_models: vec![MODEL_KOKORO.into()],
        tts: Some(Arc::new(StubTtsBackend)),
        ..Default::default()
    });
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let router = srv.router();
    let task = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });

    let cli = Arc::new(
        RemoteClient::new(&format!("http://{addr}"), "")
            .await
            .unwrap(),
    );
    let _ = cli.refresh_info(std::time::Duration::from_secs(5)).await;
    s.set_remote_client(Some(cli));

    assert_eq!(
        s.resolve_remote_tts_models(&cfg),
        vec![MODEL_KOKORO.to_string()]
    );
    let req2 = s.build_ensure_remote_models_request(&cfg);
    assert!(req2.tts_models.is_empty());
    assert_eq!(req2.custom_blends.len(), 1);
    assert_eq!(req2.custom_blends[0].id, "kokoro_blend:host");

    let chain = s.build_translation_chain(&cfg);
    assert!(chain.len() >= 2);
    assert_eq!(chain[0].provider, PROVIDER_REMOTE);
    assert_eq!(chain[0].model, "");
    assert_eq!(chain[0].api_key, "my-secret-token");

    let mut strict_cfg = cfg.clone();
    strict_cfg.remote.fallback_to_local = false;
    let strict_chain = s.build_translation_chain(&strict_cfg);
    assert_eq!(strict_chain.len(), 1);
    assert_eq!(strict_chain[0].provider, PROVIDER_REMOTE);

    s.close();
    task.abort();
}

#[tokio::test(flavor = "multi_thread")]
async fn remote_stt_only_requires_local_vad() {
    let srv = RemoteServer::new(ServerConfig {
        stt: Some(Arc::new(StubSttBackend)),
        ..Default::default()
    });
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let router = srv.router();
    let task = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });

    let tmp = TempDir::new().unwrap();
    std::fs::write(tmp.path().join("silero_vad.onnx"), b"dummy-vad").unwrap();

    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.voice_subtitles.enabled = true;
    cfg.voice_subtitles.model_family = MODEL_WHISPER_TURBO.into();
    cfg.remote.enabled = true;
    cfg.remote.endpoint_url = format!("http://{addr}");
    cfg.remote.offload_stt = true;
    cfg.remote.fallback_to_local = true;

    let (s, _, _) = new_test_session(cfg);
    let cli = Arc::new(
        RemoteClient::new(&format!("http://{addr}"), "")
            .await
            .unwrap(),
    );
    let _ = cli.refresh_info(std::time::Duration::from_secs(5)).await;
    s.set_stt_model_dir(&tmp.path().to_string_lossy());
    s.set_stt_factories(
        None,
        Some(Arc::new(|_cfg: SegmenterConfig| {
            Ok(Arc::new(MockSegmenter))
        })),
    );
    s.set_remote_client(Some(cli));

    s.start().unwrap();
    assert!(s.inner.stt_mu.lock().engine.is_some());

    s.close();
    task.abort();
}

#[test]
fn config_snapshot_immutability() {
    let mut cfg = Config {
        window_width: 1024,
        ..Default::default()
    };
    cfg.audio.volume = 0.8;
    let (s, _, _) = new_test_session(cfg);

    let snap1 = s.config_snapshot();
    assert_eq!(snap1.window_width, 1024);

    s.save_window_geometry(1280, 720, true).unwrap();
    let snap2 = s.config_snapshot();
    assert_eq!(snap1.window_width, 1024);
    assert!(!snap1.window_maximized);
    assert_eq!(snap2.window_width, 1280);
    assert_eq!(snap2.window_height, 720);
    assert!(snap2.window_maximized);

    s.set_audio_volume(0.45);
    let snap3 = s.config_snapshot();
    assert!((snap2.audio.volume - 0.8).abs() < 1e-6);
    assert!((snap3.audio.volume - 0.45).abs() < 1e-6);

    s.close();
}

#[tokio::test(flavor = "multi_thread")]
async fn remote_connect_refreshes_failover_engine_desired_models() {
    let mut cfg = Config::default();
    cfg.remote.enabled = true;
    cfg.remote.endpoint_url = "http://127.0.0.1:1".into();
    cfg.remote.offload_tts = true;
    cfg.remote.fallback_to_local = true;

    let (s, _, _) = new_test_session(cfg);
    let srv = RemoteServer::new(ServerConfig {
        tts_models: vec![MODEL_KOKORO.into()],
        tts: Some(Arc::new(StubTtsBackend)),
        ..Default::default()
    });
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let router = srv.router();
    let task = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });

    let cli = Arc::new(
        RemoteClient::new(&format!("http://{addr}"), "")
            .await
            .unwrap(),
    );
    let remote_eng = Arc::new(TtsRemoteEngine::new(cli.as_ref().clone(), &[] as &[&str]).unwrap());
    let fe = FailoverEngine::new(FailoverConfig {
        remote: remote_eng,
        remote_families: Vec::new(),
        primary_local: None,
        fallback_to_local: true,
        local_ready_check: None,
        local_factory: None,
        fallback_unload_grace: std::time::Duration::from_secs(30),
        on_mode_change: None,
    })
    .unwrap();
    s.set_failover_tts_engine(Some(fe.clone()));

    let _ = cli.refresh_info(std::time::Duration::from_secs(5)).await;
    s.set_remote_client(Some(cli));

    assert_eq!(
        fe.remote_engine().desired_models(),
        vec![MODEL_KOKORO.to_string()]
    );

    s.close();
    task.abort();
}

#[tokio::test(flavor = "multi_thread")]
async fn reconcile_remote_connection_wires_client_failover_and_sync_engine() {
    let srv = RemoteServer::new(ServerConfig {
        tts_models: vec![MODEL_KOKORO.into()],
        tts: Some(Arc::new(StubTtsBackend)),
        ..Default::default()
    });
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let router = srv.router();
    let task = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });

    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.remote.enabled = true;
    cfg.remote.endpoint_url = format!("http://{addr}");
    cfg.remote.offload_tts = true;
    cfg.remote.fallback_to_local = false;

    let (s, _, _) = new_test_session(cfg);

    let connected = s.reconcile_remote_connection().await.unwrap();
    assert!(connected);
    assert!(s.remote_client().is_some());
    assert!(s.failover_tts_engine().is_some());
    let eng = s.engine().expect("sync engine bridge should be attached");
    let (pcm, sr) = eng
        .as_engine()
        .synthesize("hello world", "af_heart", 1.0)
        .unwrap();
    assert_eq!(sr, 24_000);
    assert!(!pcm.is_empty());

    // Disabling remote tears down client and failover engine cleanly.
    s.update_config(|c| c.remote.enabled = false).unwrap();
    let connected_after = s.reconcile_remote_connection().await.unwrap();
    assert!(!connected_after);
    assert!(s.remote_client().is_none());
    assert!(s.failover_tts_engine().is_none());

    s.close();
    task.abort();
}
