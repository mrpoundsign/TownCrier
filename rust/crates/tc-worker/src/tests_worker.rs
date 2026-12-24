use std::collections::BTreeMap;
use std::io::Write;
use std::net::{IpAddr, Ipv4Addr, TcpListener};
use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use axum::extract::State;
use axum::http::{HeaderMap, StatusCode};
use axum::response::IntoResponse;
use axum::routing::{get, post};
use axum::{Json, Router};
use flate2::write::GzEncoder;
use flate2::Compression;
use parking_lot::Mutex as PLMutex;
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use tc_config::CustomVoiceBlend;
use tc_remote::{
    read_pcm_frame, Capabilities, Client, GpuInfo, InfoResponse, LlmBackend, LlmChatMessage,
    LlmChatRequest, LlmChatResponse, ModelState, ModelUpdateInfo, ProgressCallback, SttBackend,
    SttTranscribeResponse, TranslateBackend, TranslateRequest, TranslateResponse, TtsBackend,
    MODEL_KIND_STT, MODEL_KIND_TRANSLATE, MODEL_KIND_TTS, MODEL_STATUS_NOT_INSTALLED,
    MODEL_STATUS_READY, STATE_READY,
};
use tc_stt::{ggml_model_path, vad_model_path, MODEL_WHISPER_BASE, MODEL_WHISPER_TURBO};
use tc_translate::OllamaPromptConfig;

use crate::{
    check_ollama, check_ollama_pool, classify_bound_address, default_config,
    install_cuda_runtime_from_specs, is_cuda_runtime_installed, load_config, save_config,
    sort_bound_candidates, CompositeTtsBackend, CudaArchiveFormat, CudaArchiveSpec, LogRing,
    Runner, WorkerSttBackend, WorkerTranslateBackend, WorkerTtsBackend,
};

/// Serializes tests that mutate process environment variables.
static ENV_LOCK: Mutex<()> = Mutex::new(());

struct EnvGuard {
    prev: Vec<(String, Option<String>)>,
}

impl EnvGuard {
    fn set(vars: &[(&str, &str)]) -> Self {
        let mut prev = Vec::with_capacity(vars.len());
        for (k, v) in vars {
            prev.push(((*k).to_string(), std::env::var(*k).ok()));
            std::env::set_var(k, v);
        }
        Self { prev }
    }
}

impl Drop for EnvGuard {
    fn drop(&mut self) {
        for (k, old) in self.prev.drain(..) {
            match old {
                Some(v) => std::env::set_var(&k, v),
                None => std::env::remove_var(&k),
            }
        }
    }
}

async fn spawn_axum_server(router: Router) -> (String, tokio::sync::oneshot::Sender<()>) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind ephemeral port");
    let addr = listener.local_addr().expect("local_addr");
    let (tx, rx) = tokio::sync::oneshot::channel::<()>();
    tokio::spawn(async move {
        let _ = axum::serve(listener, router)
            .with_graceful_shutdown(async {
                let _ = rx.await;
            })
            .await;
    });
    (format!("http://{addr}"), tx)
}

fn sha256_hex(data: &[u8]) -> String {
    let mut hasher = Sha256::new();
    hasher.update(data);
    hex::encode(hasher.finalize())
}

fn build_mock_tar_gz(entries: &[(&str, &str)]) -> (Vec<u8>, String) {
    let mut buf = Vec::new();
    {
        let enc = GzEncoder::new(&mut buf, Compression::default());
        let mut builder = tar::Builder::new(enc);
        for (name, body) in entries {
            let bytes = body.as_bytes();
            let mut header = tar::Header::new_gnu();
            header.set_size(bytes.len() as u64);
            header.set_mode(0o755);
            header.set_entry_type(tar::EntryType::Regular);
            header.set_cksum();
            builder
                .append_data(&mut header, *name, bytes)
                .expect("append tar entry");
        }
        builder
            .into_inner()
            .expect("finish tar")
            .finish()
            .expect("finish gzip");
    }
    let sha = sha256_hex(&buf);
    (buf, sha)
}

fn build_mock_zip(entries: &[(&str, &str)]) -> (Vec<u8>, String) {
    let mut buf = std::io::Cursor::new(Vec::new());
    {
        let mut zw = zip::ZipWriter::new(&mut buf);
        let opts = zip::write::SimpleFileOptions::default();
        for (name, body) in entries {
            zw.start_file(*name, opts).expect("start zip file");
            zw.write_all(body.as_bytes()).expect("write zip body");
        }
        zw.finish().expect("finish zip");
    }
    let out = buf.into_inner();
    let sha = sha256_hex(&out);
    (out, sha)
}

struct MockTtsBackend {
    closed: AtomicBool,
}

impl MockTtsBackend {
    fn new() -> Self {
        Self {
            closed: AtomicBool::new(false),
        }
    }
}

#[async_trait::async_trait]
impl TtsBackend for MockTtsBackend {
    fn synthesize(
        &self,
        _text: &str,
        _voice_id: &str,
        _speed: f32,
    ) -> Result<(Vec<f32>, u32), String> {
        Ok((vec![0.1, 0.2], 24000))
    }
    fn synthesize_stream(
        &self,
        _text: &str,
        _voice_id: &str,
        _speed: f32,
        on_chunk: &mut dyn FnMut(&[f32], u32) -> bool,
    ) -> Result<(), String> {
        on_chunk(&[0.1], 24000);
        Ok(())
    }
    async fn ensure_model(
        &self,
        family: &str,
        _on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        Ok(ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: family.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            ..Default::default()
        })
    }
    fn inspect_models(&self) -> Vec<ModelState> {
        vec![ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: "supertonic".to_string(),
            display_name: "Supertonic".to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            provider: "Mock".to_string(),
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
        _families: &[String],
        _on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        Ok(())
    }
    fn voices(&self) -> Vec<String> {
        vec!["af_heart".to_string()]
    }
    fn num_speakers(&self) -> i32 {
        1
    }
    fn loaded_families(&self) -> Vec<String> {
        vec!["supertonic".to_string()]
    }
    fn provider(&self) -> String {
        "MockTTS".to_string()
    }
    fn close(&self) -> Result<(), String> {
        self.closed.store(true, Ordering::SeqCst);
        Ok(())
    }
}

struct MockSttBackend;

#[async_trait::async_trait]
impl SttBackend for MockSttBackend {
    async fn transcribe(
        &self,
        _family: &str,
        _samples: &[f32],
        _sample_rate: u32,
        _spoken_langs: &[String],
    ) -> Result<SttTranscribeResponse, String> {
        Ok(SttTranscribeResponse {
            text: "hello".to_string(),
            provider: "MockSTT".to_string(),
            ..Default::default()
        })
    }
    async fn ensure_model(
        &self,
        family: &str,
        _on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        Ok(ModelState {
            kind: MODEL_KIND_STT.to_string(),
            id: family.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            ..Default::default()
        })
    }
    fn inspect_models(&self) -> Vec<ModelState> {
        Vec::new()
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
        "MockSTT".to_string()
    }
    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

struct MockTranslateBackend;

#[async_trait::async_trait]
impl TranslateBackend for MockTranslateBackend {
    async fn translate(&self, req: TranslateRequest) -> Result<TranslateResponse, String> {
        Ok(TranslateResponse {
            translated_text: req.text,
            provider: "MockTranslate".to_string(),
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
            ..Default::default()
        })
    }
    fn inspect_models(&self) -> Vec<ModelState> {
        Vec::new()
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
        "MockTranslate".to_string()
    }
    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

struct SplitFamilyMockTts {
    family: String,
    display_name: String,
    provider: String,
    voices: Vec<String>,
    samples: Vec<f32>,
    updates: Vec<ModelUpdateInfo>,
    synth_calls: AtomicI32,
    stream_calls: AtomicI32,
}

#[async_trait::async_trait]
impl TtsBackend for SplitFamilyMockTts {
    fn synthesize(
        &self,
        _text: &str,
        _voice_id: &str,
        _speed: f32,
    ) -> Result<(Vec<f32>, u32), String> {
        self.synth_calls.fetch_add(1, Ordering::SeqCst);
        Ok((self.samples.clone(), 24000))
    }
    fn synthesize_stream(
        &self,
        _text: &str,
        _voice_id: &str,
        _speed: f32,
        on_chunk: &mut dyn FnMut(&[f32], u32) -> bool,
    ) -> Result<(), String> {
        self.stream_calls.fetch_add(1, Ordering::SeqCst);
        on_chunk(&self.samples, 24000);
        Ok(())
    }
    async fn ensure_model(
        &self,
        family: &str,
        _on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        Ok(ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: family.to_string(),
            display_name: self.display_name.clone(),
            status: MODEL_STATUS_READY.to_string(),
            progress_pct: 100,
            loaded: true,
            provider: self.provider.clone(),
            ..Default::default()
        })
    }
    fn inspect_models(&self) -> Vec<ModelState> {
        vec![ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: self.family.clone(),
            display_name: self.display_name.clone(),
            status: MODEL_STATUS_READY.to_string(),
            progress_pct: 100,
            loaded: true,
            provider: self.provider.clone(),
            ..Default::default()
        }]
    }
    fn sync_blends(&self, _blends: &[CustomVoiceBlend]) -> Result<(), String> {
        Ok(())
    }
    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        Ok(self.updates.clone())
    }
    async fn apply_updates(
        &self,
        _families: &[String],
        _on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        Ok(())
    }
    fn voices(&self) -> Vec<String> {
        self.voices.clone()
    }
    fn num_speakers(&self) -> i32 {
        self.voices.len() as i32
    }
    fn loaded_families(&self) -> Vec<String> {
        vec![self.family.clone()]
    }
    fn provider(&self) -> String {
        self.provider.clone()
    }
    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

// 1. TestInstallCUDARuntimeVerifiedAndFailClosed
#[tokio::test]
async fn install_cuda_runtime_verified_and_fail_closed() {
    let (tar_bytes, tar_sha) = build_mock_tar_gz(&[
        ("pkg/lib/onnxruntime.dll", "ort-cuda"),
        (
            "pkg/lib/onnxruntime_providers_cuda.dll",
            "ort-provider-cuda",
        ),
        ("pkg/lib/sherpa-onnx-c-api.dll", "sherpa-cuda"),
        ("pkg/lib/unrelated.exe", "should-not-extract"),
    ]);
    let (zip_bytes, zip_sha) = build_mock_zip(&[
        ("nvidia/cuda_runtime/bin/cudart64_12.dll", "cudart"),
        ("nvidia/cublas/bin/cublas64_12.dll", "cublas"),
        ("nvidia/cudnn/bin/cudnn64_9.dll", "cudnn"),
        ("nvidia/cudnn/include/cudnn.h", "ignore-header"),
    ]);

    let tb = Arc::new(tar_bytes);
    let zb = Arc::new(zip_bytes);
    let tb_len = tb.len() as i64;
    let zb_len = zb.len() as i64;

    let app = Router::new()
        .route(
            "/sherpa.tar.gz",
            get({
                let tb = tb.clone();
                move || {
                    let tb = tb.clone();
                    async move { (StatusCode::OK, (*tb).clone()) }
                }
            }),
        )
        .route(
            "/cuda.whl",
            get({
                let zb = zb.clone();
                move || {
                    let zb = zb.clone();
                    async move { (StatusCode::OK, (*zb).clone()) }
                }
            }),
        );
    let (base_url, _stop) = spawn_axum_server(app).await;
    let cli = reqwest::Client::new();

    // 1. Checksum mismatch must fail closed without writing DLLs.
    let bad_dir = tempfile::tempdir().expect("bad tempdir");
    let bad_specs = vec![CudaArchiveSpec {
        name: "sherpa".to_string(),
        url: format!("{base_url}/sherpa.tar.gz"),
        sha256: "0".repeat(64),
        size: tb_len,
        format: CudaArchiveFormat::TarGz,
    }];
    assert!(
        install_cuda_runtime_from_specs(bad_dir.path(), &bad_specs, &cli, None)
            .await
            .is_err(),
        "expected checksum mismatch error"
    );
    assert!(!is_cuda_runtime_installed(bad_dir.path()));

    // 2. Valid checksums extract allowlisted DLLs only.
    let good_dir = tempfile::tempdir().expect("good tempdir");
    let good_specs = vec![
        CudaArchiveSpec {
            name: "sherpa".to_string(),
            url: format!("{base_url}/sherpa.tar.gz"),
            sha256: tar_sha,
            size: tb_len,
            format: CudaArchiveFormat::TarGz,
        },
        CudaArchiveSpec {
            name: "cuda".to_string(),
            url: format!("{base_url}/cuda.whl"),
            sha256: zip_sha,
            size: zb_len,
            format: CudaArchiveFormat::Zip,
        },
    ];
    install_cuda_runtime_from_specs(good_dir.path(), &good_specs, &cli, None)
        .await
        .expect("install_cuda_runtime_from_specs should succeed");
    assert!(is_cuda_runtime_installed(good_dir.path()));
    assert!(!good_dir.path().join("unrelated.exe").exists());
    assert!(!good_dir.path().join("cudnn.h").exists());
}

// 2. TestWorkerTranslateEnsureModelWaitsForOllamaAndWarmsVRAM
#[tokio::test]
async fn worker_translate_ensure_model_waits_for_ollama_and_warms_vram() {
    #[derive(Clone)]
    struct St {
        tags_calls: Arc<AtomicI32>,
        warm_seen: Arc<AtomicBool>,
        warm_body: Arc<PLMutex<Option<Value>>>,
    }
    let st = St {
        tags_calls: Arc::new(AtomicI32::new(0)),
        warm_seen: Arc::new(AtomicBool::new(false)),
        warm_body: Arc::new(PLMutex::new(None)),
    };
    let app = Router::new()
        .route(
            "/api/tags",
            get(|State(st): State<St>| async move {
                if st.tags_calls.fetch_add(1, Ordering::SeqCst) + 1 < 3 {
                    return (StatusCode::SERVICE_UNAVAILABLE, Json(json!({})));
                }
                (
                    StatusCode::OK,
                    Json(json!({"models":[{"name":"qwen2.5:3b"}]})),
                )
            }),
        )
        .route(
            "/api/show",
            post(|| async { (StatusCode::OK, Json(json!({"modelfile":"FROM qwen2.5:3b"}))) }),
        )
        .route(
            "/api/generate",
            post(|State(st): State<St>, Json(body): Json<Value>| async move {
                *st.warm_body.lock() = Some(body);
                st.warm_seen.store(true, Ordering::SeqCst);
                (StatusCode::OK, Json(json!({"done":true})))
            }),
        )
        .with_state(st.clone());

    let (base_url, _stop) = spawn_axum_server(app).await;
    let back = WorkerTranslateBackend::new(&base_url, None);
    back.set_wait_poll_interval(Duration::from_millis(15));

    let ms = back
        .ensure_model("qwen2.5:3b", None)
        .await
        .expect("ensure_model");
    assert_eq!(ms.id, "qwen2.5:3b");
    assert_eq!(ms.status, "ready");
    assert!(st.tags_calls.load(Ordering::SeqCst) >= 3);
    assert!(st.warm_seen.load(Ordering::SeqCst));
    let body = st.warm_body.lock().clone().expect("warm body");
    assert_eq!(body.get("prompt").and_then(Value::as_str).unwrap_or(""), "");
    assert!(
        body.get("keep_alive").is_none(),
        "expected warm payload to omit keep_alive, got {body}"
    );
}

// 3. TestConfigLoadSaveRoundTrip
#[test]
fn config_load_save_round_trip() {
    let dir = tempfile::tempdir().expect("tempdir");
    let cfg_path = dir.path().join("worker.json");

    let def_loaded = load_config(&cfg_path).expect("missing file returns defaults");
    assert!(def_loaded.auto_start_server);
    assert!(def_loaded.minimize_to_tray_on_close);
    assert!(def_loaded.threads > 0);

    let mut want = def_loaded;
    want.name = "studio-rig".to_string();
    want.listen = ":9880".to_string();
    want.discovery_port = 0;
    want.use_gpu = false;
    want.auto_start_ollama = true;
    want.translate_model = "translategemma:4b".to_string();
    want.token = "secret-token".to_string();
    want.model_dir = dir.path().join("models").to_string_lossy().into_owned();
    want.stt_model_dir = dir.path().join("stt").to_string_lossy().into_owned();

    save_config(&cfg_path, &want).expect("save_config");
    let got = load_config(&cfg_path).expect("load_config");
    assert_eq!(got.name, want.name);
    assert_eq!(got.listen, want.listen);
    assert_eq!(got.use_gpu, want.use_gpu);
    assert!(got.auto_start_ollama);
    assert_eq!(got.translate_model, want.translate_model);
    assert_eq!(got.token, want.token);
}

// 4. TestRunnerStartStopAndSnapshot
#[tokio::test(flavor = "multi_thread")]
async fn runner_start_stop_and_snapshot() {
    let dir = tempfile::tempdir().expect("tempdir");
    let ollama_app = Router::new().route(
        "/api/tags",
        get(|| async { Json(json!({"models":[{"name":"qwen2.5:3b"}]})) }),
    );
    let (ollama_url, _stop_ollama) = spawn_axum_server(ollama_app).await;

    let mut cfg = default_config();
    cfg.listen = "127.0.0.1:0".to_string();
    cfg.discovery_port = 0;
    cfg.model_dir = dir.path().join("tts").to_string_lossy().into_owned();
    cfg.stt_model_dir = dir.path().join("stt").to_string_lossy().into_owned();
    cfg.ollama_url = ollama_url;
    cfg.translate_model = "translategemma:4b".to_string();

    let ring = Arc::new(LogRing::new(50));
    let ring_cb = ring.clone();
    let runner = Runner::new(cfg, "0.5.0-test")
        .with_backends(
            Some(Arc::new(MockTtsBackend::new())),
            Some(Arc::new(MockSttBackend)),
            Some(Arc::new(MockTranslateBackend)),
        )
        .with_gpu_probe(Arc::new(|| {
            Some(GpuInfo {
                name: "Mock RTX 4090".to_string(),
                vram_used_mb: 1024,
                vram_total_mb: 24576,
            })
        }))
        .with_logger(Arc::new(move |msg| {
            ring_cb.append(msg);
        }));

    runner.start().await.expect("start");
    assert!(runner.running());

    let snap = runner.snapshot().await;
    assert!(snap.running);
    assert_eq!(
        snap.info.gpu.as_ref().map(|g| g.name.as_str()),
        Some("Mock RTX 4090")
    );
    assert!(snap.ollama.reachable);
    assert_eq!(snap.ollama.models, vec!["qwen2.5:3b".to_string()]);
    assert_eq!(snap.info.translate_model, "translategemma:4b");

    let resp = reqwest::Client::builder()
        .timeout(Duration::from_secs(2))
        .build()
        .expect("client")
        .get(format!("http://{}/v1/health", runner.listen_addr()))
        .send()
        .await
        .expect("GET /v1/health");
    assert_eq!(resp.status(), StatusCode::OK);

    runner.stop().await.expect("stop");
    assert!(!runner.running());
    runner.stop().await.expect("second stop idempotent");
}

// 5. TestRunnerPortInUseReturnsError
#[tokio::test(flavor = "multi_thread")]
async fn runner_port_in_use_returns_error() {
    let listener = TcpListener::bind("127.0.0.1:0").expect("bind");
    let addr = listener.local_addr().expect("addr");
    let dir = tempfile::tempdir().expect("tempdir");

    let mut cfg = default_config();
    cfg.listen = addr.to_string();
    cfg.discovery_port = 0;
    cfg.model_dir = dir.path().join("tts").to_string_lossy().into_owned();
    cfg.stt_model_dir = dir.path().join("stt").to_string_lossy().into_owned();

    let runner = Runner::new(cfg, "0.5.0-test")
        .with_backends(
            Some(Arc::new(MockTtsBackend::new())),
            Some(Arc::new(MockSttBackend)),
            Some(Arc::new(MockTranslateBackend)),
        )
        .with_gpu_probe(Arc::new(|| None));

    assert!(runner.start().await.is_err());
    assert!(!runner.running());
    assert!(!runner.last_error().is_empty());
    drop(listener);
}

// 6. TestLogRingBoundsAndConcurrency
#[test]
fn log_ring_bounds_and_concurrency() {
    let ring = Arc::new(LogRing::new(5));
    let mut handles = Vec::new();
    for g in 0..4u8 {
        let r = ring.clone();
        handles.push(std::thread::spawn(move || {
            for i in 0..20u8 {
                let mut guard = r.writer();
                let line = format!("worker line {} {}\n", (b'A' + g) as char, i % 10);
                let _ = guard.write_all(line.as_bytes());
            }
        }));
    }
    for h in handles {
        h.join().expect("join");
    }
    assert_eq!(ring.lines().len(), 5);
    ring.clear();
    assert_eq!(ring.text(), "");
}

// 7. TestCheckOllamaReachableAndUnreachable
#[tokio::test]
async fn check_ollama_reachable_and_unreachable() {
    let app = Router::new().route(
        "/api/tags",
        get(|| async {
            Json(json!({"models":[{"name":"llama3.2:3b"},{"name":"aya-expanse:8b"}]}))
        }),
    );
    let (url, stop) = spawn_axum_server(app).await;

    let st = check_ollama(&url).await;
    assert!(st.reachable);
    assert_eq!(st.models, vec!["aya-expanse:8b", "llama3.2:3b"]);

    let _ = stop.send(());
    tokio::time::sleep(Duration::from_millis(50)).await;

    let dead = check_ollama(&url).await;
    assert!(!dead.reachable);
    assert!(!dead.error.is_empty());
}

// 8. TestBoundAddressClassificationAndSort
#[test]
fn bound_address_classification_and_sort() {
    let raw = [
        ("vEthernet (WSL (Hyper-V firewall))", "172.22.208.1"),
        ("Tailscale", "100.101.1.85"),
        ("Wi-Fi", "192.168.86.95"),
        ("Ethernet", "10.0.0.42"),
    ];
    let mut cands = Vec::new();
    for (iface, ip_str) in raw {
        let ip: Ipv4Addr = ip_str.parse().expect("valid ipv4");
        let cand = classify_bound_address(iface, IpAddr::V4(ip), "8770").expect("valid candidate");
        cands.push(cand);
    }
    let sorted = sort_bound_candidates(cands);
    assert_eq!(sorted.len(), 4);
    assert_eq!(sorted[0].interface, "Ethernet");
    assert!(!sorted[0].virtual_iface);
    assert_eq!(sorted[1].interface, "Wi-Fi");
    assert!(!sorted[1].virtual_iface);
    assert!(sorted[2].virtual_iface);
    assert!(sorted[3].virtual_iface);
}

// 9. TestSTTBackendInspectModelsOnDiskReportsReadyNotLoading
#[test]
fn stt_backend_inspect_models_on_disk_reports_ready_not_loading() {
    let dir = tempfile::tempdir().expect("tempdir");
    std::fs::write(vad_model_path(dir.path()), b"vad").expect("write vad");
    let ggml_path = ggml_model_path(dir.path(), MODEL_WHISPER_BASE).expect("ggml path");
    std::fs::create_dir_all(ggml_path.parent().expect("parent")).expect("mkdir");
    std::fs::write(&ggml_path, b"ggml").expect("write ggml");

    let back = WorkerSttBackend::new(dir.path().to_string_lossy().as_ref(), 2, false, "");
    let models = back.inspect_models();
    assert_eq!(models.len(), 1);
    let m = &models[0];
    assert_eq!(m.status, MODEL_STATUS_READY);
    assert!(!m.loaded);
    assert_eq!(m.provider, "On disk (loads on demand)");
}

// 10. TestTranslateBackendForwardsPromptConfig
#[tokio::test]
async fn translate_backend_forwards_prompt_config() {
    let seen_body: Arc<PLMutex<Option<Value>>> = Arc::new(PLMutex::new(None));
    let seen_cl = seen_body.clone();
    let app = Router::new()
        .route(
            "/api/tags",
            get(|| async { Json(json!({"models":[{"name":"qwen3:8b"}]})) }),
        )
        .route(
            "/v1/chat/completions",
            post(move |Json(body): Json<Value>| {
                let seen_cl = seen_cl.clone();
                async move {
                    *seen_cl.lock() = Some(body);
                    Json(json!({"choices":[{"message":{"role":"assistant","content":"OUT: Hello!"}}]}))
                }
            }),
        );
    let (url, _stop) = spawn_axum_server(app).await;

    let tb = WorkerTranslateBackend::new(&url, None);
    tb.set_default_model("qwen3:8b");
    tb.set_prompt_config(Some(OllamaPromptConfig {
        system_prompt: "Worker custom prompt for {{target_lang}}".to_string(),
        temperature: Some(0.15),
        reasoning_effort: "low".to_string(),
        ..Default::default()
    }));

    let resp = tb
        .translate(TranslateRequest {
            text: "Hola amigos como estan".to_string(),
            source_lang: "es".to_string(),
            target_lang: "en".to_string(),
            ..Default::default()
        })
        .await
        .expect("translate");
    assert_eq!(resp.translated_text, "Hello!");
    let body = seen_body.lock().clone().expect("seen body");
    assert_eq!(
        body.get("reasoning_effort").and_then(Value::as_str),
        Some("low")
    );
    assert_eq!(body.get("temperature").and_then(Value::as_f64), Some(0.15));
    let msgs = body
        .get("messages")
        .and_then(Value::as_array)
        .expect("messages");
    assert_eq!(msgs.len(), 2);
    assert_eq!(
        msgs[0].get("content").and_then(Value::as_str),
        Some("Worker custom prompt for en")
    );
}

// 11. TestRunnerStartFailsCleanlyOnMissingTranslatePromptFile
#[tokio::test(flavor = "multi_thread")]
async fn runner_start_fails_cleanly_on_missing_translate_prompt_file() {
    let dir = tempfile::tempdir().expect("tempdir");
    let mut cfg = default_config();
    cfg.listen = "127.0.0.1:0".to_string();
    cfg.discovery_port = 0;
    cfg.model_dir = dir.path().join("tts").to_string_lossy().into_owned();
    cfg.stt_model_dir = dir.path().join("stt").to_string_lossy().into_owned();
    cfg.use_gpu = false;
    cfg.translate_prompt_file = dir
        .path()
        .join("missing-prompt.json")
        .to_string_lossy()
        .into_owned();

    let runner = Runner::new(cfg, "test");
    assert!(runner.start().await.is_err());
}

// 12. TestTranslateBackendChatAndThinkFallback
#[tokio::test]
async fn translate_backend_chat_and_think_fallback() {
    #[derive(Clone)]
    struct St {
        seen_think: Arc<PLMutex<Vec<bool>>>,
        seen_models: Arc<PLMutex<Vec<String>>>,
        seen_keep_alive: Arc<AtomicBool>,
        seen_num_ctx: Arc<AtomicBool>,
        seen_format_type: Arc<PLMutex<String>>,
    }
    let st = St {
        seen_think: Arc::new(PLMutex::new(Vec::new())),
        seen_models: Arc::new(PLMutex::new(Vec::new())),
        seen_keep_alive: Arc::new(AtomicBool::new(false)),
        seen_num_ctx: Arc::new(AtomicBool::new(false)),
        seen_format_type: Arc::new(PLMutex::new(String::new())),
    };
    let app = Router::new()
        .route(
            "/api/tags",
            get(|| async { Json(json!({"models":[{"name":"gemma4:12b"}]})) }),
        )
        .route(
            "/api/chat",
            post(|State(st): State<St>, Json(raw): Json<Value>| async move {
                if raw.get("keep_alive").is_some() {
                    st.seen_keep_alive.store(true, Ordering::SeqCst);
                }
                if let Some(m) = raw.get("model").and_then(Value::as_str) {
                    st.seen_models.lock().push(m.to_string());
                }
                let think_val = raw.get("think").and_then(Value::as_bool).unwrap_or(false);
                st.seen_think.lock().push(think_val);
                if raw.get("options").and_then(|o| o.get("num_ctx")).is_some() {
                    st.seen_num_ctx.store(true, Ordering::SeqCst);
                }
                if let Some(tp) = raw
                    .get("format")
                    .and_then(|f| f.get("type"))
                    .and_then(Value::as_str)
                {
                    *st.seen_format_type.lock() = tp.to_string();
                }
                if think_val {
                    return Json(json!({
                        "message":{"content":"","thinking":"loop"},
                        "done_reason":"length",
                        "prompt_eval_count":50,
                        "eval_count":100
                    }));
                }
                Json(json!({
                    "message":{"content":"{\"ok\":true}"},
                    "done_reason":"stop",
                    "prompt_eval_count":50,
                    "eval_count":8
                }))
            }),
        )
        .with_state(st.clone());

    let (url, _stop) = spawn_axum_server(app).await;
    let tb = WorkerTranslateBackend::new(&url, None);
    tb.set_default_model("gemma4:12b");

    let res = tb
        .chat(LlmChatRequest {
            messages: vec![LlmChatMessage {
                role: "user".to_string(),
                content: "summarize".to_string(),
            }],
            num_ctx: 16384,
            think: true,
            format_schema: Some(json!({"type":"object","properties":{"ok":{"type":"boolean"}}})),
            ..Default::default()
        })
        .await
        .expect("chat");

    assert_eq!(res.content, r#"{"ok":true}"#);
    assert_eq!(res.model, "gemma4:12b");
    assert_eq!(*st.seen_think.lock(), vec![true, false]);
    assert_eq!(*st.seen_models.lock(), vec!["gemma4:12b", "gemma4:12b"]);
    assert!(!st.seen_keep_alive.load(Ordering::SeqCst));
    assert!(!st.seen_num_ctx.load(Ordering::SeqCst));
    assert_eq!(*st.seen_format_type.lock(), "object");
}

// 13. TestConfigEffectiveTTSUseGPUAndSTTModelEnv
#[test]
fn config_effective_tts_use_gpu_and_stt_model_env() {
    let _guard = ENV_LOCK.lock().expect("env lock");
    {
        let _env = EnvGuard::set(&[("TOWNCRIER_TTS_GPU", ""), ("TOWNCRIER_STT_MODEL", "small")]);
        let mut cfg = default_config();
        assert_eq!(cfg.stt_model, "whisper_small");
        assert!(cfg.use_gpu && cfg.effective_tts_use_gpu());

        cfg.tts_use_gpu = Some(false);
        assert!(!cfg.effective_tts_use_gpu());

        let dir = tempfile::tempdir().expect("tempdir");
        let path = dir.path().join("worker.json");
        save_config(&path, &cfg).expect("save_config");
        let loaded = load_config(&path).expect("load_config");
        assert_eq!(loaded.stt_model, "whisper_small");
        assert_eq!(loaded.tts_use_gpu, Some(false));

        let b_false = WorkerTtsBackend::new_for_test(false);
        assert!(!b_false.effective_use_gpu());
        let b_true = WorkerTtsBackend::new_for_test(true);
        assert!(b_true.effective_use_gpu());
    }
    {
        let _env = EnvGuard::set(&[
            ("TOWNCRIER_TRANSLATE_MODEL", "gemma4:12b"),
            ("TOWNCRIER_TTS_GPU", "false"),
        ]);
        let env_cfg = default_config();
        assert_eq!(env_cfg.translate_model, "gemma4:12b");
        assert!(env_cfg.use_gpu);
        assert!(!env_cfg.effective_tts_use_gpu());
    }
}

// 14. TestConfigMultiOllamaPoolAndRoundTrip
#[test]
fn config_multi_ollama_pool_and_round_trip() {
    let dir = tempfile::tempdir().expect("tempdir");
    let cfg_path = dir.path().join("worker.json");

    let mut cfg = default_config();
    cfg.model_dir = dir.path().join("tts").to_string_lossy().into_owned();
    cfg.stt_model_dir = dir.path().join("stt").to_string_lossy().into_owned();
    cfg.ollama_url = "http://192.168.86.125:11434".to_string();
    cfg.ollama_urls = vec![
        "http://192.168.86.125:11434/".to_string(),
        "http://192.168.86.15:11434".to_string(),
    ];
    cfg.llm_ollama_urls = vec!["http://192.168.86.20:11434".to_string()];

    save_config(&cfg_path, &cfg).expect("save_config");
    let got = load_config(&cfg_path).expect("load_config");
    assert_eq!(
        got.effective_ollama_urls(),
        vec!["http://192.168.86.125:11434", "http://192.168.86.15:11434"]
    );
    assert_eq!(
        got.effective_llm_ollama_urls(),
        vec!["http://192.168.86.20:11434"]
    );
}

// 15. TestTranslateBackendPoolModelAffinityAndLoadBalance
#[tokio::test]
async fn translate_backend_pool_model_affinity_and_load_balance() {
    let hits1 = Arc::new(AtomicI32::new(0));
    let hits2 = Arc::new(AtomicI32::new(0));
    let fail1 = Arc::new(AtomicBool::new(false));
    let entered1 = Arc::new(tokio::sync::Notify::new());
    let release1 = Arc::new(tokio::sync::Notify::new());

    let app1 = Router::new()
        .route(
            "/api/tags",
            get(|| async {
                Json(json!({"models":[{"name":"gemma4:12b"},{"name":"shared:latest"}]}))
            }),
        )
        .route(
            "/v1/chat/completions",
            post({
                let hits1 = hits1.clone();
                let fail1 = fail1.clone();
                let entered1 = entered1.clone();
                let release1 = release1.clone();
                move || {
                    let hits1 = hits1.clone();
                    let fail1 = fail1.clone();
                    let entered1 = entered1.clone();
                    let release1 = release1.clone();
                    async move {
                        hits1.fetch_add(1, Ordering::SeqCst);
                        if fail1.load(Ordering::SeqCst) {
                            return (StatusCode::INTERNAL_SERVER_ERROR, "boom".to_string())
                                .into_response();
                        }
                        entered1.notify_one();
                        release1.notified().await;
                        Json(json!({"choices":[{"message":{"role":"assistant","content":"LANG: es\nOUT: from-1"}}]}))
                            .into_response()
                    }
                }
            }),
        );
    let (url1, _s1) = spawn_axum_server(app1).await;

    let app2 = Router::new()
        .route(
            "/api/tags",
            get(|| async {
                Json(json!({"models":[{"name":"qwen3:8b"},{"name":"shared:latest"}]}))
            }),
        )
        .route(
            "/v1/chat/completions",
            post({
                let hits2 = hits2.clone();
                move || {
                    let hits2 = hits2.clone();
                    async move {
                        hits2.fetch_add(1, Ordering::SeqCst);
                        Json(json!({"choices":[{"message":{"role":"assistant","content":"LANG: es\nOUT: from-2"}}]}))
                    }
                }
            }),
        );
    let (url2, _s2) = spawn_axum_server(app2).await;

    let tb = Arc::new(WorkerTranslateBackend::new_pool(&[url1, url2], None).await);

    // 1. Model affinity: qwen3:8b only lives on srv2.
    let res = tb
        .translate(TranslateRequest {
            text: "hola".to_string(),
            target_lang: "en".to_string(),
            model: "qwen3:8b".to_string(),
            force_translate: true,
            ..Default::default()
        })
        .await
        .expect("affinity translate");
    assert!(res.translated_text.contains("from-2"));
    assert_eq!(hits2.load(Ordering::SeqCst), 1);

    // 2. Least-in-flight: while srv1 is busy with "shared", concurrent call routes to srv2.
    let tb1 = tb.clone();
    let t1 = tokio::spawn(async move {
        tb1.translate(TranslateRequest {
            text: "uno".to_string(),
            target_lang: "en".to_string(),
            model: "shared".to_string(),
            force_translate: true,
            ..Default::default()
        })
        .await
    });
    tokio::time::timeout(Duration::from_secs(2), entered1.notified())
        .await
        .expect("srv1 entered");

    let res2 = tb
        .translate(TranslateRequest {
            text: "dos".to_string(),
            target_lang: "en".to_string(),
            model: "shared".to_string(),
            force_translate: true,
            ..Default::default()
        })
        .await
        .expect("concurrent translate");
    assert!(res2.translated_text.contains("from-2"));
    assert_eq!(hits2.load(Ordering::SeqCst), 2);
    release1.notify_waiters();
    t1.await.expect("join").expect("first translate");

    // 3. Direct error (no automatic model failover).
    fail1.store(true, Ordering::SeqCst);
    let hits2_before = hits2.load(Ordering::SeqCst);
    let err = tb
        .translate(TranslateRequest {
            text: "tres".to_string(),
            target_lang: "en".to_string(),
            model: "shared".to_string(),
            force_translate: true,
            ..Default::default()
        })
        .await;
    assert!(err.is_err());
    assert_eq!(hits2.load(Ordering::SeqCst), hits2_before);
}

// 16. TestCheckOllamaPoolAndRunnerDedicatedLLM
#[tokio::test(flavor = "multi_thread")]
async fn check_ollama_pool_and_runner_dedicated_llm() {
    let tr_hits = Arc::new(AtomicI32::new(0));
    let llm_hits = Arc::new(AtomicI32::new(0));
    let llm_seen_model = Arc::new(PLMutex::new(String::new()));

    let tr_app = Router::new()
        .route(
            "/api/tags",
            get(|| async { Json(json!({"models":[{"name":"gemma4:12b"}]})) }),
        )
        .route(
            "/v1/chat/completions",
            post({
                let tr_hits = tr_hits.clone();
                move || {
                    let tr_hits = tr_hits.clone();
                    async move {
                        tr_hits.fetch_add(1, Ordering::SeqCst);
                        Json(json!({"choices":[{"message":{"role":"assistant","content":"LANG: es\nOUT: Hello"}}]}))
                    }
                }
            }),
        );
    let (tr_url, _s1) = spawn_axum_server(tr_app).await;

    let llm_app = Router::new()
        .route(
            "/api/tags",
            get(|| async { Json(json!({"models":[{"name":"qwen3:8b"}]})) }),
        )
        .route(
            "/api/chat",
            post({
                let llm_hits = llm_hits.clone();
                let llm_seen_model = llm_seen_model.clone();
                move |Json(body): Json<Value>| {
                    let llm_hits = llm_hits.clone();
                    let llm_seen_model = llm_seen_model.clone();
                    async move {
                        llm_hits.fetch_add(1, Ordering::SeqCst);
                        if let Some(m) = body.get("model").and_then(Value::as_str) {
                            *llm_seen_model.lock() = m.to_string();
                        }
                        Json(json!({
                            "message":{"content":"llm ok"},
                            "done_reason":"stop",
                            "prompt_eval_count":10,
                            "eval_count":2
                        }))
                    }
                }
            }),
        );
    let (llm_url, _s2) = spawn_axum_server(llm_app).await;

    let st = check_ollama_pool(&[tr_url.clone(), llm_url.clone()]).await;
    assert!(st.reachable);
    assert_eq!(st.instances.len(), 2);
    assert_eq!(st.models, vec!["gemma4:12b", "qwen3:8b"]);

    let dir = tempfile::tempdir().expect("tempdir");
    let mut cfg = default_config();
    cfg.listen = "127.0.0.1:0".to_string();
    cfg.discovery_port = 0;
    cfg.use_gpu = false;
    cfg.model_dir = dir.path().join("tts").to_string_lossy().into_owned();
    cfg.stt_model_dir = dir.path().join("stt").to_string_lossy().into_owned();
    cfg.ollama_urls = vec![tr_url];
    cfg.llm_ollama_urls = vec![llm_url];
    cfg.translate_model = "gemma4:12b".to_string();

    let runner = Runner::new(cfg, "test").with_gpu_probe(Arc::new(|| None));
    runner.start().await.expect("start");

    let cli = Client::new(&format!("http://{}", runner.listen_addr()), "")
        .await
        .expect("client");

    let tr_resp = cli
        .do_stream_request(
            reqwest::Method::POST,
            "/v1/translate",
            Some(axum::body::Bytes::from_static(
                br#"{"text":"hola","target_lang":"en","force_translate":true}"#,
            )),
            Some("application/json"),
            &[],
        )
        .await
        .expect("translate");
    assert_eq!(tr_resp.status(), StatusCode::OK);

    let llm_resp = cli
        .do_stream_request(
            reqwest::Method::POST,
            "/v1/llm/chat",
            Some(axum::body::Bytes::from_static(
                br#"{"model":"qwen3:8b","messages":[{"role":"user","content":"hi"}]}"#,
            )),
            Some("application/json"),
            &[],
        )
        .await
        .expect("llm chat");
    assert_eq!(llm_resp.status(), StatusCode::OK);
    let res: LlmChatResponse = llm_resp.json().await.expect("decode llm resp");
    assert_eq!(res.content, "llm ok");
    assert_eq!(tr_hits.load(Ordering::SeqCst), 1);
    assert_eq!(llm_hits.load(Ordering::SeqCst), 1);
    assert_eq!(*llm_seen_model.lock(), "gemma4:12b");

    cli.close().await;
    runner.stop().await.expect("stop");
}

// 17. TestTranslateBackendCheckUpdatesReturnsConfiguredModelOnly
#[tokio::test]
async fn translate_backend_check_updates_returns_configured_model_only() {
    let app = Router::new().route(
        "/api/tags",
        get(|| async {
            Json(json!({"models":[{"name":"gemma4:12b"},{"name":"qwen3:8b"},{"name":"gemma3:4b"}]}))
        }),
    );
    let (url, _stop) = spawn_axum_server(app).await;

    let tb = WorkerTranslateBackend::new(&url, None);
    tb.set_default_model("gemma4:12b");
    let _ = tb.inspect_models_async().await;

    let updates = tb.check_updates().await.expect("check_updates");
    assert_eq!(updates.len(), 1);
    assert_eq!(updates[0].id, "gemma4:12b");
}

// 18. TestCompositeTTSBackendRoutingAndPeerOnlyRunner
#[tokio::test(flavor = "multi_thread")]
async fn composite_tts_backend_routing_and_peer_only_runner() {
    let peer_tts = Arc::new(SplitFamilyMockTts {
        family: "supertonic".to_string(),
        display_name: "Supertonic INT8".to_string(),
        provider: "Supertonic INT8:cpu".to_string(),
        voices: vec!["supertonic:f1".to_string(), "supertonic:m1".to_string()],
        samples: vec![0.75, -0.75],
        updates: vec![
            ModelUpdateInfo {
                id: "supertonic".to_string(),
                display_name: "Supertonic INT8".to_string(),
                update_available: true,
                reason: "peer digest".to_string(),
            },
            ModelUpdateInfo {
                id: "piper".to_string(),
                display_name: "Piper VITS".to_string(),
                update_available: true,
                reason: "filtered".to_string(),
            },
        ],
        synth_calls: AtomicI32::new(0),
        stream_calls: AtomicI32::new(0),
    });
    let peer_dir = tempfile::tempdir().expect("peer dir");
    let mut peer_cfg = default_config();
    peer_cfg.listen = "127.0.0.1:0".to_string();
    peer_cfg.discovery_port = 0;
    peer_cfg.peer_only = true;
    peer_cfg.name = "dev-tts-cpu".to_string();
    peer_cfg.model_dir = peer_dir.path().join("tts").to_string_lossy().into_owned();
    peer_cfg.stt_model_dir = peer_dir.path().join("stt").to_string_lossy().into_owned();
    peer_cfg.tts_models = vec!["supertonic".to_string()];
    peer_cfg.disable_stt = true;
    peer_cfg.disable_translate = true;

    let peer_runner = Runner::new(peer_cfg, "test")
        .with_backends(
            Some(peer_tts.clone()),
            Some(Arc::new(MockSttBackend)),
            Some(Arc::new(MockTranslateBackend)),
        )
        .with_gpu_probe(Arc::new(|| None));
    peer_runner.start().await.expect("peer start");

    let peer_url = format!("http://{}", peer_runner.listen_addr());
    let peer_cli = Client::new(&peer_url, "").await.expect("peer cli");
    let peer_info = peer_cli.info();
    assert!(peer_info.capabilities.tts);
    assert!(!peer_info.capabilities.stt);
    assert!(!peer_info.capabilities.translate);
    assert!(!peer_info.capabilities.llm);
    assert_eq!(peer_info.allowed_tts_models, vec!["supertonic"]);

    let primary_tts = Arc::new(SplitFamilyMockTts {
        family: "kokoro".to_string(),
        display_name: "Kokoro-82M".to_string(),
        provider: "Kokoro-82M:cuda".to_string(),
        voices: vec!["af_heart".to_string()],
        samples: vec![0.25, -0.25],
        updates: vec![
            ModelUpdateInfo {
                id: "kokoro".to_string(),
                display_name: "Kokoro-82M".to_string(),
                update_available: false,
                reason: String::new(),
            },
            ModelUpdateInfo {
                id: "piper".to_string(),
                display_name: "Piper VITS".to_string(),
                update_available: true,
                reason: "filtered".to_string(),
            },
        ],
        synth_calls: AtomicI32::new(0),
        stream_calls: AtomicI32::new(0),
    });
    let primary_dir = tempfile::tempdir().expect("primary dir");
    let mut primary_cfg = default_config();
    primary_cfg.listen = "127.0.0.1:0".to_string();
    primary_cfg.discovery_port = 0;
    primary_cfg.name = "pamphlet-voice".to_string();
    primary_cfg.model_dir = primary_dir
        .path()
        .join("tts")
        .to_string_lossy()
        .into_owned();
    primary_cfg.stt_model_dir = primary_dir
        .path()
        .join("stt")
        .to_string_lossy()
        .into_owned();
    primary_cfg.tts_models = vec!["kokoro".to_string()];
    primary_cfg.tts_peer_urls = vec![peer_url];
    primary_cfg.stt_model = "whisper_turbo".to_string();
    primary_cfg.translate_model = "gemma4:12b".to_string();

    let primary_runner = Runner::new(primary_cfg, "test")
        .with_backends(
            Some(primary_tts.clone()),
            Some(Arc::new(MockSttBackend)),
            Some(Arc::new(MockTranslateBackend)),
        )
        .with_gpu_probe(Arc::new(|| None));
    primary_runner.start().await.expect("primary start");

    let primary_url = format!("http://{}", primary_runner.listen_addr());
    let primary_cli = Client::new(&primary_url, "").await.expect("primary cli");

    let info = primary_cli.info();
    assert_eq!(info.allowed_tts_models, vec!["kokoro", "supertonic"]);
    assert!(info.models.contains_key("tts:kokoro"));
    let sup_st = info.models.get("tts:supertonic").expect("tts:supertonic");
    assert!(sup_st.provider.contains("peer:"));
    assert!(info.voices.contains(&"af_heart".to_string()));
    assert!(info.voices.contains(&"supertonic:f1".to_string()));

    let synth_once = |voice_id: &'static str, stream: bool| {
        let cli = primary_cli.clone();
        async move {
            let body = format!(
                r#"{{"text":"hello","voice_id":"{voice_id}","speed":1.0,"stream":{stream}}}"#
            );
            let resp = cli
                .do_stream_request(
                    reqwest::Method::POST,
                    "/v1/tts/synthesize",
                    Some(axum::body::Bytes::from(body)),
                    Some("application/json"),
                    &[],
                )
                .await
                .expect("synth req");
            let status = resp.status();
            if status != StatusCode::OK {
                return (status, Vec::new());
            }
            let raw = resp.bytes().await.expect("read body");
            let mut cursor = std::io::Cursor::new(raw);
            let samples = read_pcm_frame(&mut cursor)
                .expect("read_pcm_frame")
                .map(|(s, _)| s)
                .unwrap_or_default();
            (status, samples)
        }
    };

    let (code, samples) = synth_once("af_heart", false).await;
    assert_eq!(code, StatusCode::OK);
    assert_eq!(samples, vec![0.25, -0.25]);
    assert_eq!(primary_tts.synth_calls.load(Ordering::SeqCst), 1);
    assert_eq!(peer_tts.synth_calls.load(Ordering::SeqCst), 0);

    let (code, samples) = synth_once("supertonic:f1", false).await;
    assert_eq!(code, StatusCode::OK);
    assert_eq!(samples, vec![0.75, -0.75]);
    assert_eq!(primary_tts.synth_calls.load(Ordering::SeqCst), 1);
    assert_eq!(peer_tts.synth_calls.load(Ordering::SeqCst), 1);

    let (code, samples) = synth_once("supertonic:f1", true).await;
    assert_eq!(code, StatusCode::OK);
    assert_eq!(samples, vec![0.75, -0.75]);
    assert_eq!(peer_tts.stream_calls.load(Ordering::SeqCst), 1);

    let (dis_code, _) = synth_once("piper:default", false).await;
    assert_eq!(dis_code, StatusCode::BAD_REQUEST);

    let upd_info = primary_cli.check_updates().await.expect("check_updates");
    assert!(!upd_info.models.contains_key("tts:piper"));
    let sup_upd = upd_info.models.get("tts:supertonic").expect("sup update");
    assert!(sup_upd.update_available);

    primary_cli.close().await;
    peer_cli.close().await;
    primary_runner.stop().await.expect("primary stop");
    peer_runner.stop().await.expect("peer stop");
}

// 19. TestSTTBackendTranscribeWithPromptForwardsSidecarPrompt
#[tokio::test]
async fn stt_backend_transcribe_with_prompt_forwards_sidecar_prompt() {
    let seen_prompt = Arc::new(PLMutex::new(String::new()));
    let sp = seen_prompt.clone();
    let app = Router::new().route(
        "/inference",
        post(move |_headers: HeaderMap, body: axum::body::Bytes| {
            let sp = sp.clone();
            async move {
                // Extract the multipart `prompt` field value from raw bytes.
                let text = String::from_utf8_lossy(&body);
                if let Some(idx) = text.find("name=\"prompt\"") {
                    let after = &text[idx..];
                    if let Some(start) = after.find("\r\n\r\n") {
                        let rest = &after[start + 4..];
                        let end = rest.find("\r\n--").unwrap_or(rest.len());
                        *sp.lock() = rest[..end].to_string();
                    }
                }
                Json(json!({"text":"Hello TownCrier!","language":"en"}))
            }
        }),
    );
    let (url, _stop) = spawn_axum_server(app).await;

    let dir = tempfile::tempdir().expect("tempdir");
    let back = WorkerSttBackend::new(dir.path().to_string_lossy().as_ref(), 2, false, &url);
    let res = back
        .transcribe_with_prompt(
            MODEL_WHISPER_TURBO,
            &[0.1, -0.1, 0.2, -0.2],
            16000,
            &["en".to_string()],
            "MrPoundsign, TownCrier.",
        )
        .await
        .expect("transcribe_with_prompt");
    assert_eq!(res.text, "Hello TownCrier!");
    assert_eq!(*seen_prompt.lock(), "MrPoundsign, TownCrier.");
    let _ = back.close();
}

// 20. TestCompositeTTSBackendInspectModelsPrefersReadyPeer
#[tokio::test(flavor = "multi_thread")]
async fn composite_tts_backend_inspect_models_prefers_ready_peer() {
    let not_ready_app = Router::new().route(
        "/v1/health",
        get(|| async {
            let mut models = BTreeMap::new();
            models.insert(
                "tts:supertonic".to_string(),
                ModelState {
                    kind: MODEL_KIND_TTS.to_string(),
                    id: "supertonic".to_string(),
                    status: MODEL_STATUS_NOT_INSTALLED.to_string(),
                    ..Default::default()
                },
            );
            Json(InfoResponse {
                state: STATE_READY.to_string(),
                capabilities: Capabilities {
                    tts: true,
                    ..Default::default()
                },
                allowed_tts_models: vec!["supertonic".to_string()],
                models,
                ..Default::default()
            })
        }),
    );
    let (nr_url, _s1) = spawn_axum_server(not_ready_app).await;

    let ready_app = Router::new().route(
        "/v1/health",
        get(|| async {
            let mut models = BTreeMap::new();
            models.insert(
                "tts:supertonic".to_string(),
                ModelState {
                    kind: MODEL_KIND_TTS.to_string(),
                    id: "supertonic".to_string(),
                    display_name: "Supertonic From Ready Peer".to_string(),
                    status: MODEL_STATUS_READY.to_string(),
                    loaded: true,
                    provider: "CPU".to_string(),
                    ..Default::default()
                },
            );
            Json(InfoResponse {
                state: STATE_READY.to_string(),
                capabilities: Capabilities {
                    tts: true,
                    ..Default::default()
                },
                allowed_tts_models: vec!["supertonic".to_string()],
                models,
                ..Default::default()
            })
        }),
    );
    let (r_url, _s2) = spawn_axum_server(ready_app).await;

    let local_kokoro = Arc::new(SplitFamilyMockTts {
        family: "kokoro".to_string(),
        display_name: "Kokoro-82M".to_string(),
        provider: "CUDA".to_string(),
        voices: vec!["af_heart".to_string()],
        samples: vec![],
        updates: vec![],
        synth_calls: AtomicI32::new(0),
        stream_calls: AtomicI32::new(0),
    });

    let comp = CompositeTtsBackend::new(
        Some(local_kokoro),
        &["kokoro".to_string()],
        &[nr_url, r_url],
        "",
        false,
        0,
        0,
        None,
    )
    .await;

    let models = comp.inspect_models();
    let sup = models
        .iter()
        .find(|m| m.id == "supertonic")
        .expect("supertonic in inspect_models");
    assert_eq!(sup.status, MODEL_STATUS_READY);
    assert!(sup.loaded);
    assert_eq!(sup.display_name, "Supertonic From Ready Peer");

    let _ = comp.close();
}

// 21. TestLoadConfigLegacyOllamaURLOverridesEnvURLs
#[test]
fn load_config_legacy_ollama_url_overrides_env_urls() {
    let _guard = ENV_LOCK.lock().expect("env lock");
    let _env = EnvGuard::set(&[(
        "TOWNCRIER_OLLAMA_URLS",
        "http://env1:11434,http://env2:11434",
    )]);
    let dir = tempfile::tempdir().expect("tempdir");
    let cfg_path = dir.path().join("worker.json");
    std::fs::write(&cfg_path, r#"{"ollama_url":"http://legacy-json:11434"}"#).expect("write");

    let cfg = load_config(&cfg_path).expect("load_config");
    assert_eq!(
        cfg.effective_ollama_urls(),
        vec!["http://legacy-json:11434"]
    );
}

// 22. TestTranslateBackendPullModelOnRequiresSuccess
#[tokio::test]
async fn translate_backend_pull_model_on_requires_success() {
    let send_success = Arc::new(AtomicBool::new(false));
    let app = Router::new()
        .route("/api/tags", get(|| async { Json(json!({"models":[]})) }))
        .route(
            "/api/pull",
            post({
                let send_success = send_success.clone();
                move || {
                    let send_success = send_success.clone();
                    async move {
                        let mut body = String::from(
                            "{\"status\":\"pulling manifest\"}\n\
                             {\"status\":\"downloading\",\"total\":100,\"completed\":50}\n",
                        );
                        if send_success.load(Ordering::SeqCst) {
                            body.push_str("{\"status\":\"success\"}\n");
                        }
                        (
                            StatusCode::OK,
                            [("content-type", "application/x-ndjson")],
                            body,
                        )
                    }
                }
            }),
        );
    let (url, _stop) = spawn_axum_server(app).await;
    let tb = WorkerTranslateBackend::new(&url, None);

    assert!(tb.pull_model_on(&url, "gemma4:12b", None).await.is_err());

    send_success.store(true, Ordering::SeqCst);
    tb.pull_model_on(&url, "gemma4:12b", None)
        .await
        .expect("pull should succeed when status=success is emitted");
}
