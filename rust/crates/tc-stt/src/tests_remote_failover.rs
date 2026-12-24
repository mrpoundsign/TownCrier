//! Ported tests from Go `pkg/stt/remote_failover_test.go`.
//!
//! Go `Test*` inventory checklist (2 / 2):
//! - [x] TestSTTFailoverEngineWaitsWhileInstallingAndFallsBackOffline
//! - [x] TestRemoteSTTPromptForwardingAndKeepAliveReuse

use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use parking_lot::Mutex;
use tc_remote::{
    Client, ModelState, ModelUpdateInfo, ProgressCallback, Server, ServerConfig, SttBackend,
    SttTranscribeResponse, MODEL_KIND_STT, MODEL_STATUS_READY,
};
use tokio::net::TcpListener;

use crate::engine::{Engine, TranscribeOptions, Transcript, MODEL_WHISPER_TURBO};
use crate::error::Result;
use crate::failover_engine::{FailoverConfig, FailoverEngine};
use crate::remote_engine::RemoteEngine;

struct StubSttBackend {
    inner: Mutex<StubSttInner>,
}

struct StubSttInner {
    ready: bool,
    last_len: usize,
    last_prompt: String,
}

impl StubSttBackend {
    fn new(ready: bool) -> Arc<Self> {
        Arc::new(Self {
            inner: Mutex::new(StubSttInner {
                ready,
                last_len: 0,
                last_prompt: String::new(),
            }),
        })
    }

    fn last_prompt(&self) -> String {
        self.inner.lock().last_prompt.clone()
    }
}

#[async_trait]
impl SttBackend for StubSttBackend {
    async fn transcribe(
        &self,
        family: &str,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> std::result::Result<SttTranscribeResponse, String> {
        self.transcribe_with_prompt(family, samples, sample_rate, spoken_langs, "")
            .await
    }

    async fn transcribe_with_prompt(
        &self,
        _family: &str,
        samples: &[f32],
        _sample_rate: u32,
        _spoken_langs: &[String],
        prompt: &str,
    ) -> std::result::Result<SttTranscribeResponse, String> {
        let mut inner = self.inner.lock();
        inner.last_len = samples.len();
        inner.last_prompt = prompt.to_string();
        Ok(SttTranscribeResponse {
            text: "remote transcript".to_string(),
            raw_text: "remote transcript".to_string(),
            detected_lang: "en".to_string(),
            provider: "CUDA".to_string(),
            ..Default::default()
        })
    }

    async fn ensure_model(
        &self,
        family: &str,
        _on_progress: Option<ProgressCallback>,
    ) -> std::result::Result<ModelState, String> {
        self.inner.lock().ready = true;
        Ok(ModelState {
            kind: MODEL_KIND_STT.to_string(),
            id: family.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            provider: "CUDA".to_string(),
            ..Default::default()
        })
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        if !self.inner.lock().ready {
            return Vec::new();
        }
        vec![ModelState {
            kind: MODEL_KIND_STT.to_string(),
            id: MODEL_WHISPER_TURBO.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            provider: "CUDA".to_string(),
            ..Default::default()
        }]
    }

    async fn check_updates(&self) -> std::result::Result<Vec<ModelUpdateInfo>, String> {
        Ok(Vec::new())
    }

    async fn apply_updates(
        &self,
        _families: &[String],
        _on_progress: Option<ProgressCallback>,
    ) -> std::result::Result<(), String> {
        Ok(())
    }

    fn provider(&self) -> String {
        "CUDA".to_string()
    }

    fn close(&self) -> std::result::Result<(), String> {
        Ok(())
    }
}

struct StubLocalStt {
    closed: AtomicBool,
}

#[async_trait]
impl Engine for StubLocalStt {
    async fn transcribe(
        &self,
        _samples: &[f32],
        _sample_rate: u32,
        _spoken_langs: &[String],
    ) -> Result<Transcript> {
        Ok(Transcript {
            text: "local transcript".to_string(),
            detected_lang: "en".to_string(),
            ..Default::default()
        })
    }

    fn model_family(&self) -> &str {
        MODEL_WHISPER_TURBO
    }

    fn provider(&self) -> String {
        "local".to_string()
    }

    fn set_idle_timeout(&self, _d: Duration) {}

    fn close(&self) -> Result<()> {
        self.closed.store(true, Ordering::SeqCst);
        Ok(())
    }
}

async fn spawn_remote(srv: &Arc<Server>) -> (String, tokio::task::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("addr");
    let router = srv.router();
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });
    (format!("http://{addr}"), handle)
}

#[tokio::test]
async fn test_stt_failover_engine_waits_while_installing_and_falls_back_offline() {
    let back = StubSttBackend::new(false);
    let srv = Server::new(ServerConfig {
        stt: Some(back),
        ..Default::default()
    });
    srv.start();
    let (url, handle) = spawn_remote(&srv).await;

    let cli = Client::new(&url, "").await.expect("Client::new");
    let rem_eng =
        Arc::new(RemoteEngine::new(cli.clone(), MODEL_WHISPER_TURBO).expect("RemoteEngine"));

    let local_created = Arc::new(AtomicI32::new(0));
    let local_stub = Arc::new(StubLocalStt {
        closed: AtomicBool::new(false),
    });

    let lc = local_created.clone();
    let ls = local_stub.clone();
    let failover = FailoverEngine::new(FailoverConfig {
        remote: rem_eng,
        fallback_to_local: true,
        local_ready_check: Some(Arc::new(|| true)),
        fallback_unload_grace: Duration::from_millis(50),
        local_factory: Some(Arc::new(move || {
            lc.fetch_add(1, Ordering::SeqCst);
            Ok(ls.clone())
        })),
        on_mode_change: None,
    })
    .expect("FailoverEngine::new");

    let pcm = [0.1f32, -0.1, 0.2, -0.2];
    let tr = failover
        .transcribe(&pcm, 16000, &["en".to_string()])
        .await
        .expect("transcribe online wait");
    assert_eq!(tr.text, "remote transcript");
    assert_eq!(local_created.load(Ordering::SeqCst), 0);

    // Simulate server going offline -> lazy local fallback activates
    handle.abort();
    cli.mark_offline(Some("offline"));

    let tr2 = failover
        .transcribe(&pcm, 16000, &["en".to_string()])
        .await
        .expect("transcribe offline fallback");
    assert_eq!(tr2.text, "local transcript");
    assert_eq!(local_created.load(Ordering::SeqCst), 1);

    // Simulate recovery -> local unloads after grace
    let srv2 = Server::new(ServerConfig {
        stt: Some(StubSttBackend::new(true)),
        ..Default::default()
    });
    srv2.start();
    cli.update_info_from_response(srv2.info());

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while !local_stub.closed.load(Ordering::SeqCst) && tokio::time::Instant::now() < deadline {
        tokio::time::sleep(Duration::from_millis(15)).await;
    }
    assert!(
        local_stub.closed.load(Ordering::SeqCst),
        "expected temporary local STT fallback engine to close on recovery"
    );

    let _ = failover.close();
    srv2.stop().await;
    srv.stop().await;
    cli.close().await;
}

#[tokio::test]
async fn test_remote_stt_prompt_forwarding_and_keep_alive_reuse() {
    let back = StubSttBackend::new(true);
    let srv = Server::new(ServerConfig {
        stt: Some(back.clone()),
        ..Default::default()
    });
    srv.start();

    struct CountingListener {
        inner: TcpListener,
        conns: Arc<AtomicI32>,
    }
    impl axum::serve::Listener for CountingListener {
        type Io = tokio::net::TcpStream;
        type Addr = std::net::SocketAddr;
        async fn accept(&mut self) -> (Self::Io, Self::Addr) {
            loop {
                match self.inner.accept().await {
                    Ok(pair) => {
                        self.conns.fetch_add(1, Ordering::SeqCst);
                        return pair;
                    }
                    Err(_) => tokio::time::sleep(Duration::from_millis(5)).await,
                }
            }
        }
        fn local_addr(&self) -> std::io::Result<Self::Addr> {
            self.inner.local_addr()
        }
    }

    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("addr");
    let new_conns = Arc::new(AtomicI32::new(0));
    let counting = CountingListener {
        inner: listener,
        conns: new_conns.clone(),
    };
    let router = srv.router();
    let srv_handle = tokio::spawn(async move {
        let _ = axum::serve(counting, router).await;
    });

    let cli = Client::new(&format!("http://{addr}"), "")
        .await
        .expect("Client::new");
    let rem_eng = RemoteEngine::new(cli.clone(), MODEL_WHISPER_TURBO).expect("RemoteEngine");

    let pcm = [0.1f32, -0.1, 0.2, -0.2];
    for _ in 0..5 {
        let tr = rem_eng
            .transcribe_with_options(
                &pcm,
                16000,
                &["en".to_string()],
                &TranscribeOptions {
                    prompt: "MrPoundsign, TownCrier.".to_string(),
                },
            )
            .await
            .expect("transcribe_with_options");
        assert_eq!(tr.text, "remote transcript");
    }

    assert_eq!(back.last_prompt(), "MrPoundsign, TownCrier.");
    let n = new_conns.load(Ordering::SeqCst);
    assert!(
        n <= 2,
        "expected HTTP Keep-Alive connection reuse (<= 2 TCP conns across 5 sequential STT calls), got {n}"
    );

    let _ = rem_eng.close();
    cli.close().await;
    srv_handle.abort();
    srv.stop().await;
}
