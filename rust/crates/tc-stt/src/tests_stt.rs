//! Ported tests from Go `pkg/stt/stt_test.go`.
//!
//! Go `Test*` inventory checklist (13 / 13):
//! - [x] TestModelFamilyNormalizationAndLabels
//! - [x] TestSpokenLanguageNormalizationAndLists
//! - [x] TestCleanTranscriptHallucinationAndTagFiltering
//! - [x] TestResolveSpokenLang
//! - [x] TestStripTopLevelArchiveDirSafety
//! - [x] TestResolveWhisperFilesAndDownloadModel
//! - [x] TestPinnedSHA256IntegrityAndFailClosedGGMLDownload
//! - [x] TestSelectGPUDeviceAndSmartSTTThreads
//! - [x] TestWhisperCppHelperProcessSubprocess (embedded python3/sh mock helper script)
//! - [x] TestWhisperCppEngineProtocolAndIGPUIsolation
//! - [x] TestCheckSTTModelUpdateAndForceDownload
//! - [x] TestPartialAccumulatorPreRollCadenceAndReset
//! - [x] TestVadPreRollRingPrependWrapClampAndReset

use std::fs;
use std::io::Cursor;
use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;

use axum::extract::State;
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::routing::get;
use axum::{Json, Router};
use bzip2::write::BzEncoder;
use bzip2::Compression;
use serde_json::json;
use sha2::{Digest, Sha256};
use tar::{Builder, Header};
use tempfile::TempDir;
use tokio::net::TcpListener;

use crate::devices::{
    select_gpu_device, set_gpu_device_enumerator, smart_stt_threads, GpuDevice,
    COMPUTE_DEVICE_AUTO, COMPUTE_DEVICE_CPU, COMPUTE_DEVICE_IGPU,
};
use crate::engine::{
    all_model_specs, model_display_labels, model_id_from_label, model_label_for_id,
    model_spec_by_id, normalize_model_family, normalize_spoken_lang,
    normalize_spoken_language_list, Engine, TranscribeOptions, DEFAULT_MAX_SPEECH_SEC,
    DEFAULT_PRE_ROLL_MS, DEFAULT_SAMPLE_RATE, MODEL_WHISPER_SMALL, MODEL_WHISPER_TINY,
    MODEL_WHISPER_TURBO,
};
use crate::error::SttError;
use crate::filter::{clean_transcript, resolve_spoken_lang};
use crate::model_manager::{
    check_stt_model_update, download_model, download_model_with_context,
    force_download_model_with_context, ggml_model_path, is_ggml_model_installed,
    is_model_installed, model_family_dir, read_model_manifest, resolve_whisper_files,
    strip_top_level_archive_dir, vad_model_path, with_test_stt_endpoints, SttEndpoints,
    SILERO_VAD_SHA256,
};
use crate::partial::{PartialAccumulator, VadPreRollRing};
use crate::whisper_cpp::WhisperCppEngine;

fn sha256_hex(data: &[u8]) -> String {
    let mut hasher = Sha256::new();
    hasher.update(data);
    hex::encode(hasher.finalize())
}

fn build_turbo_tar_bz2() -> Vec<u8> {
    let mut tar_buf = Vec::new();
    {
        let mut builder = Builder::new(&mut tar_buf);
        let files = [
            (
                "sherpa-onnx-whisper-turbo/turbo-encoder.int8.onnx",
                b"enc-int8".as_slice(),
            ),
            (
                "sherpa-onnx-whisper-turbo/turbo-decoder.int8.onnx",
                b"dec-int8".as_slice(),
            ),
            (
                "sherpa-onnx-whisper-turbo/turbo-tokens.txt",
                b"tok-data".as_slice(),
            ),
        ];
        for (name, content) in files {
            let mut hdr = Header::new_gnu();
            hdr.set_size(content.len() as u64);
            hdr.set_mode(0o644);
            hdr.set_cksum();
            builder
                .append_data(&mut hdr, name, Cursor::new(content))
                .expect("append tar");
        }
        builder.finish().expect("finish tar");
    }
    let mut bz_enc = BzEncoder::new(Vec::new(), Compression::default());
    std::io::Write::write_all(&mut bz_enc, &tar_buf).expect("bz write");
    bz_enc.finish().expect("bz finish")
}

#[test]
fn test_model_family_normalization_and_labels() {
    assert_eq!(normalize_model_family(""), MODEL_WHISPER_TURBO);
    assert_eq!(normalize_model_family("  SMALL "), MODEL_WHISPER_SMALL);
    assert_eq!(
        normalize_model_family("large-v3-turbo"),
        MODEL_WHISPER_TURBO
    );

    assert!(model_spec_by_id("nonexistent_model").is_none());

    let specs = all_model_specs();
    let labels = model_display_labels();
    assert_eq!(labels.len(), specs.len());
    for spec in specs {
        let lbl = model_label_for_id(spec.id);
        assert_eq!(model_id_from_label(lbl), spec.id);
    }
}

#[test]
fn test_spoken_language_normalization_and_lists() {
    let cases = [
        ("tl", "tl"),
        ("FIL", "tl"),
        ("tgl", "tl"),
        ("Filipino", "tl"),
        ("Philipino", "tl"),
        ("<|tl|>", "tl"),
        ("en-US", "en"),
        ("JA_JP", "ja"),
        ("unknownxyz", ""),
    ];
    for (input, want) in cases {
        assert_eq!(normalize_spoken_lang(input), want, "input={input:?}");
    }

    let list = normalize_spoken_language_list(&["EN", "fil", "tl", "invalid", "ja"], &["en"]);
    assert_eq!(list, vec!["en", "tl", "ja"]);

    let def_list = normalize_spoken_language_list(&["invalid"], &["en", "tl"]);
    assert_eq!(def_list, vec!["en", "tl"]);
}

#[test]
fn test_clean_transcript_hallucination_and_tag_filtering() {
    let rejected = [
        "",
        "   ",
        "...",
        "[BLANK_AUDIO]",
        "[Music] (applause) *sigh*",
        "♪ upbeat intro music ♪",
        "Thank you for watching!",
        "Thanks for watching.",
        "Please subscribe.",
        "Subtitles by Amara.org community",
        "ご視聴ありがとうございました。",
        "Salamat sa panonood!",
        "po po po po po",
        "thank you thank you thank you thank you",
    ];
    for raw in rejected {
        let got = clean_transcript(raw);
        assert!(
            got.is_none(),
            "expected {raw:?} to be rejected, got {got:?}"
        );
    }

    let accepted = [
        (
            "Magandang gabi po sa inyong lahat!",
            "Magandang gabi po sa inyong lahat!",
        ),
        (
            "[laughter] Wait lang guys, mag-heal muna ako before the boss fight!",
            "Wait lang guys, mag-heal muna ako before the boss fight!",
        ),
        (
            "  Hello   everyone,   welcome back to the stream! (coughing) ",
            "Hello everyone, welcome back to the stream!",
        ),
    ];
    for (raw, want) in accepted {
        assert_eq!(clean_transcript(raw).as_deref(), Some(want), "raw={raw:?}");
    }
}

#[test]
fn test_resolve_spoken_lang() {
    // 1. Tagalog lexical markers override misidentified "en" when ["en", "tl"] are allowed
    assert_eq!(
        resolve_spoken_lang("en", "Magandang gabi guys, kamusta kayo?", &["en", "tl"]),
        "tl"
    );
    // 2. Pure English resolves to "en"
    assert_eq!(
        resolve_spoken_lang(
            "en",
            "Let's check out this dungeon right now.",
            &["en", "tl"]
        ),
        "en"
    );
    // 3. Spurious Whisper language (e.g. Welsh "cy") falls back to allowed list
    assert_eq!(
        resolve_spoken_lang("cy", "Okay let's go!", &["en", "tl"]),
        "en"
    );
    // 4. Single configured spoken language locks resolution
    assert_eq!(resolve_spoken_lang("", "Hello world", &["tl"]), "tl");
    // 5. Non-Latin Kana script always resolves to "ja"
    assert_eq!(
        resolve_spoken_lang("en", "皆さんこんにちは", &["en", "tl", "ja"]),
        "ja"
    );
    // 6. Spanish resolves to "es" when whisper_lang is empty
    assert_eq!(
        resolve_spoken_lang("", "Hola amigos, ¿cómo están hoy?", &["en", "tl", "es"]),
        "es"
    );
    assert_eq!(
        resolve_spoken_lang(
            "",
            "Estoy hablando en espanol con mis amigos",
            &["en", "tl", "es"]
        ),
        "es"
    );
    // 7. Lingua-based detection for French and German
    assert_eq!(
        resolve_spoken_lang(
            "",
            "Bonjour tout le monde, comment allez-vous aujourd'hui?",
            &["en", "fr", "de"]
        ),
        "fr"
    );
    assert_eq!(
        resolve_spoken_lang(
            "",
            "Guten Morgen zusammen, wie geht es euch heute?",
            &["en", "fr", "de"]
        ),
        "de"
    );
}

#[test]
fn test_strip_top_level_archive_dir_safety() {
    assert_eq!(
        strip_top_level_archive_dir("sherpa-onnx-whisper-turbo/turbo-encoder.int8.onnx").as_deref(),
        Some("turbo-encoder.int8.onnx")
    );
    for unsafe_name in [
        "../evil.onnx",
        "sherpa/../../evil.onnx",
        "sherpa-onnx-whisper-turbo",
        "/",
        "",
    ] {
        assert_eq!(
            strip_top_level_archive_dir(unsafe_name),
            None,
            "name={unsafe_name:?}"
        );
    }
}

#[tokio::test]
async fn test_resolve_whisper_files_and_download_model() {
    #[derive(Clone)]
    struct AppState {
        vad: Vec<u8>,
        archive: Vec<u8>,
        vad_hex: String,
        turbo_hex: String,
        vad_hits: Arc<AtomicI32>,
        archive_hits: Arc<AtomicI32>,
        api_hits: Arc<AtomicI32>,
    }

    let vad_bytes = b"fake-silero-vad-onnx-weights".to_vec();
    let turbo_archive = build_turbo_tar_bz2();
    let vad_hex = sha256_hex(&vad_bytes);
    let turbo_hex = sha256_hex(&turbo_archive);

    let state = AppState {
        vad: vad_bytes.clone(),
        archive: turbo_archive.clone(),
        vad_hex: vad_hex.clone(),
        turbo_hex: turbo_hex.clone(),
        vad_hits: Arc::new(AtomicI32::new(0)),
        archive_hits: Arc::new(AtomicI32::new(0)),
        api_hits: Arc::new(AtomicI32::new(0)),
    };

    let router = Router::new()
        .route(
            "/silero_vad.onnx",
            get(|State(s): State<AppState>| async move {
                s.vad_hits.fetch_add(1, Ordering::SeqCst);
                s.vad
            }),
        )
        .route(
            "/sherpa-onnx-whisper-turbo.tar.bz2",
            get(|State(s): State<AppState>| async move {
                s.archive_hits.fetch_add(1, Ordering::SeqCst);
                s.archive
            }),
        )
        .route(
            "/release",
            get(|State(s): State<AppState>| async move {
                s.api_hits.fetch_add(1, Ordering::SeqCst);
                Json(json!({
                    "assets": [
                        {"name": "silero_vad.onnx", "digest": format!("sha256:{}", s.vad_hex)},
                        {"name": "sherpa-onnx-whisper-turbo.tar.bz2", "digest": format!("sha256:{}", s.turbo_hex)}
                    ]
                }))
            }),
        )
        .with_state(state.clone());

    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("addr");
    let srv_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });
    let base_url = format!("http://{addr}");

    let mut ep = SttEndpoints {
        silero_vad_url: format!("{base_url}/silero_vad.onnx"),
        silero_vad_sha256: String::new(),
        silero_vad_size: vad_bytes.len() as i64,
        release_api_url: format!("{base_url}/release"),
        ..Default::default()
    };
    if let Some(turbo) = ep.spec_override_mut(MODEL_WHISPER_TURBO) {
        turbo.ggml_url = Some(String::new());
        turbo.ggml_file = Some(String::new());
        turbo.archive_url = Some(format!("{base_url}/sherpa-onnx-whisper-turbo.tar.bz2"));
        turbo.archive_sha256 = Some(String::new());
        turbo.archive_size = Some(turbo_archive.len() as i64);
    }

    let tmp = TempDir::new().expect("tempdir");
    let base_dir = tmp.path();

    with_test_stt_endpoints(ep.clone(), async {
        assert!(!is_model_installed(base_dir, MODEL_WHISPER_TURBO));

        let last_cur = Arc::new(AtomicI32::new(0));
        let last_tot = Arc::new(AtomicI32::new(0));
        let lc = last_cur.clone();
        let lt = last_tot.clone();
        download_model(
            base_dir,
            MODEL_WHISPER_TURBO,
            Some(Arc::new(move |cur, tot| {
                lc.store(cur as i32, Ordering::SeqCst);
                lt.store(tot as i32, Ordering::SeqCst);
            })),
        )
        .await
        .expect("download_model");

        assert!(is_model_installed(base_dir, MODEL_WHISPER_TURBO));
        assert_eq!(state.vad_hits.load(Ordering::SeqCst), 1);
        assert_eq!(state.archive_hits.load(Ordering::SeqCst), 1);
        assert!(state.api_hits.load(Ordering::SeqCst) >= 1);
        assert_eq!(
            last_cur.load(Ordering::SeqCst),
            last_tot.load(Ordering::SeqCst)
        );
        assert!(last_tot.load(Ordering::SeqCst) > 0);

        let wf = resolve_whisper_files(base_dir, MODEL_WHISPER_TURBO, true).expect("resolve");
        assert!(!wf.using_fp);
        assert_eq!(fs::read_to_string(&wf.encoder_path).unwrap(), "enc-int8");
        assert_eq!(fs::read_to_string(&wf.decoder_path).unwrap(), "dec-int8");
        assert_eq!(fs::read_to_string(&wf.tokens_path).unwrap(), "tok-data");

        let mf = read_model_manifest(&model_family_dir(base_dir, MODEL_WHISPER_TURBO))
            .expect("manifest");
        assert_eq!(
            mf.assets
                .get("sherpa-onnx-whisper-turbo.tar.bz2")
                .map(String::as_str),
            Some(turbo_hex.as_str())
        );

        // Idempotent second call
        download_model(base_dir, MODEL_WHISPER_TURBO, None)
            .await
            .expect("idempotent download");
        assert_eq!(state.vad_hits.load(Ordering::SeqCst), 1);
        assert_eq!(state.archive_hits.load(Ordering::SeqCst), 1);

        // FP preference when unquantized files also exist
        let fam_dir = model_family_dir(base_dir, MODEL_WHISPER_TURBO);
        fs::write(fam_dir.join("turbo-encoder.onnx"), b"enc-fp").unwrap();
        fs::write(fam_dir.join("turbo-decoder.onnx"), b"dec-fp").unwrap();
        assert!(
            resolve_whisper_files(base_dir, MODEL_WHISPER_TURBO, true)
                .unwrap()
                .using_fp
        );
        assert!(
            !resolve_whisper_files(base_dir, MODEL_WHISPER_TURBO, false)
                .unwrap()
                .using_fp
        );
    })
    .await;

    // SHA-256 mismatch aborts cleanly
    let mut bad_ep = ep.clone();
    if let Some(turbo) = bad_ep.spec_override_mut(MODEL_WHISPER_TURBO) {
        turbo.archive_sha256 = Some("f".repeat(64));
    }
    let bad_dir = TempDir::new().unwrap();
    with_test_stt_endpoints(bad_ep, async {
        let err = download_model(bad_dir.path(), MODEL_WHISPER_TURBO, None)
            .await
            .expect_err("expected checksum mismatch");
        assert!(matches!(err, SttError::ChecksumMismatch(_)), "got {err:?}");
        assert!(!is_model_installed(bad_dir.path(), MODEL_WHISPER_TURBO));
    })
    .await;

    // Pre-cancelled context aborts cleanly
    let cancel_dir = TempDir::new().unwrap();
    let (tx, rx) = tokio::sync::watch::channel(true);
    drop(tx);
    with_test_stt_endpoints(ep, async {
        let err =
            download_model_with_context(Some(rx), cancel_dir.path(), MODEL_WHISPER_TURBO, None)
                .await
                .expect_err("expected cancelled error");
        assert!(
            matches!(err, SttError::Cancelled)
                || !is_model_installed(cancel_dir.path(), MODEL_WHISPER_TURBO)
        );
    })
    .await;

    srv_handle.abort();
}

#[tokio::test]
async fn test_pinned_sha256_integrity_and_fail_closed_ggml_download() {
    // 1. Every production ModelSpec + SILERO_VAD_SHA256 must carry a valid 64-hex pinned SHA-256 digest
    assert_eq!(SILERO_VAD_SHA256.len(), 64);
    assert!(hex::decode(SILERO_VAD_SHA256).is_ok());
    for spec in all_model_specs() {
        assert!(
            !spec.ggml_url.is_empty() && !spec.ggml_file.is_empty(),
            "spec={}",
            spec.id
        );
        assert_eq!(spec.ggml_sha256.len(), 64, "spec={}", spec.id);
        assert!(hex::decode(spec.ggml_sha256).is_ok(), "spec={}", spec.id);
    }

    // 2. Test GGML download with matching, corrupt, and missing SHA-256
    let vad_bytes = b"verified-silero-vad-bytes".to_vec();
    let ggml_bytes = b"verified-ggml-whisper-q5-weights".to_vec();
    let vad_hex = sha256_hex(&vad_bytes);
    let ggml_hex = sha256_hex(&ggml_bytes);

    let router = Router::new()
        .route(
            "/silero_vad.onnx",
            get({
                let v = vad_bytes.clone();
                move || async move { v }
            }),
        )
        .route(
            "/ggml-small-q5_1.bin",
            get({
                let g = ggml_bytes.clone();
                move || async move { g }
            }),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("addr");
    let srv_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });
    let base_url = format!("http://{addr}");

    let base_ep = SttEndpoints {
        silero_vad_url: format!("{base_url}/silero_vad.onnx"),
        silero_vad_sha256: vad_hex,
        silero_vad_size: vad_bytes.len() as i64,
        release_api_url: format!("{base_url}/no-release-api"),
        ..Default::default()
    };

    // 2a. Fail-closed when SHA-256 is empty
    let mut no_hash_ep = base_ep.clone();
    if let Some(s) = no_hash_ep.spec_override_mut(MODEL_WHISPER_SMALL) {
        s.ggml_url = Some(format!("{base_url}/ggml-small-q5_1.bin"));
        s.ggml_sha256 = Some(String::new());
        s.ggml_size = Some(ggml_bytes.len() as i64);
    }
    let no_hash_dir = TempDir::new().unwrap();
    with_test_stt_endpoints(no_hash_ep, async {
        let err = download_model(no_hash_dir.path(), MODEL_WHISPER_SMALL, None)
            .await
            .expect_err("expected fail-closed");
        assert!(matches!(err, SttError::ChecksumMismatch(_)), "got {err:?}");
        assert!(!is_ggml_model_installed(
            no_hash_dir.path(),
            MODEL_WHISPER_SMALL
        ));
    })
    .await;

    // 2b. Fail-closed when SHA-256 mismatches
    let mut corrupt_ep = base_ep.clone();
    if let Some(s) = corrupt_ep.spec_override_mut(MODEL_WHISPER_SMALL) {
        s.ggml_url = Some(format!("{base_url}/ggml-small-q5_1.bin"));
        s.ggml_sha256 = Some("0".repeat(64));
        s.ggml_size = Some(ggml_bytes.len() as i64);
    }
    let corrupt_dir = TempDir::new().unwrap();
    with_test_stt_endpoints(corrupt_ep, async {
        let err = download_model(corrupt_dir.path(), MODEL_WHISPER_SMALL, None)
            .await
            .expect_err("expected mismatch");
        assert!(matches!(err, SttError::ChecksumMismatch(_)), "got {err:?}");
        assert!(!is_ggml_model_installed(
            corrupt_dir.path(),
            MODEL_WHISPER_SMALL
        ));
    })
    .await;

    // 2c. Succeeds when SHA-256 matches
    let mut ok_ep = base_ep;
    if let Some(s) = ok_ep.spec_override_mut(MODEL_WHISPER_SMALL) {
        s.ggml_url = Some(format!("{base_url}/ggml-small-q5_1.bin"));
        s.ggml_sha256 = Some(ggml_hex);
        s.ggml_size = Some(ggml_bytes.len() as i64);
    }
    let ok_dir = TempDir::new().unwrap();
    with_test_stt_endpoints(ok_ep, async {
        download_model(ok_dir.path(), MODEL_WHISPER_SMALL, None)
            .await
            .expect("valid download");
        assert!(is_ggml_model_installed(ok_dir.path(), MODEL_WHISPER_SMALL));
    })
    .await;

    srv_handle.abort();
}

#[test]
fn test_select_gpu_device_and_smart_stt_threads() {
    assert_eq!(smart_stt_threads(0, 4, false), 2);
    assert_eq!(smart_stt_threads(0, 8, false), 4);
    assert_eq!(smart_stt_threads(0, 16, true), 2);

    let dual_laptop = vec![
        GpuDevice {
            gpu_index: 0,
            vk_index: 0,
            name: "Vulkan0".to_string(),
            description: "Intel(R) HD Graphics 630".to_string(),
            device_type: "igpu".to_string(),
            memory_free_mb: 0,
            memory_total_mb: 4096,
        },
        GpuDevice {
            gpu_index: 1,
            vk_index: 1,
            name: "Vulkan1".to_string(),
            description: "NVIDIA GeForce GTX 1060".to_string(),
            device_type: "dgpu".to_string(),
            memory_free_mb: 0,
            memory_total_mb: 6144,
        },
    ];

    let dev = select_gpu_device(COMPUTE_DEVICE_AUTO, &dual_laptop).expect("auto");
    assert_eq!(dev.description, "NVIDIA GeForce GTX 1060");

    let dev = select_gpu_device(COMPUTE_DEVICE_IGPU, &dual_laptop).expect("igpu");
    assert_eq!(dev.description, "Intel(R) HD Graphics 630");

    let dev = select_gpu_device("vulkan:Intel(R) HD Graphics 630", &dual_laptop).expect("explicit");
    assert_eq!(dev.vk_index, 0);

    let desktop_only_dgpu = vec![GpuDevice {
        gpu_index: 0,
        vk_index: 0,
        name: "Vulkan0".to_string(),
        description: "NVIDIA GeForce RTX 4080".to_string(),
        device_type: "dgpu".to_string(),
        memory_free_mb: 0,
        memory_total_mb: 16384,
    }];
    assert!(select_gpu_device(COMPUTE_DEVICE_IGPU, &desktop_only_dgpu).is_none());
    assert!(select_gpu_device(COMPUTE_DEVICE_CPU, &dual_laptop).is_none());
}

#[tokio::test]
async fn test_whisper_cpp_engine_protocol_and_igpu_isolation() {
    let _guard = crate::devices::lock_gpu_test_override().await;
    set_gpu_device_enumerator(Some(Arc::new(|| {
        Ok(vec![
            GpuDevice {
                gpu_index: 0,
                vk_index: 0,
                name: "Vulkan0".to_string(),
                description: "NVIDIA GeForce GTX 1060".to_string(),
                device_type: "dgpu".to_string(),
                memory_free_mb: 0,
                memory_total_mb: 6144,
            },
            GpuDevice {
                gpu_index: 1,
                vk_index: 1,
                name: "Vulkan1".to_string(),
                description: "Intel(R) HD Graphics 630".to_string(),
                device_type: "igpu".to_string(),
                memory_free_mb: 0,
                memory_total_mb: 4096,
            },
        ])
    })));

    let tmp = TempDir::new().unwrap();
    let base_dir = tmp.path();
    fs::write(vad_model_path(base_dir), b"vad").unwrap();
    let ggml_path = ggml_model_path(base_dir, MODEL_WHISPER_SMALL).unwrap();
    fs::create_dir_all(ggml_path.parent().unwrap()).unwrap();
    fs::write(&ggml_path, b"ggml-q5").unwrap();

    // Mock towncrier-whisper helper script (equivalent to TestWhisperCppHelperProcessSubprocess)
    let script_path = tmp.path().join("mock-whisper.py");
    let py_script = r#"#!/usr/bin/env python3
import json, os, struct, sys

vis_dev = os.environ.get("GGML_VK_VISIBLE_DEVICES", "")
prov = f"vulkan:Intel(R) HD Graphics 630 [vk={vis_dev}] (igpu)" if vis_dev else "cpu"

def write_frame(obj):
    data = json.dumps(obj).encode("utf-8")
    sys.stdout.buffer.write(struct.pack("<I", len(data)))
    sys.stdout.buffer.write(data)
    sys.stdout.buffer.flush()

def read_exact(n):
    buf = bytearray()
    while len(buf) < n:
        chunk = sys.stdin.buffer.read(n - len(buf))
        if not chunk:
            return None
        buf.extend(chunk)
    return bytes(buf)

write_frame({"ok": True, "ready": True, "prompt_v2": True, "provider": prov})

while True:
    hdr = read_exact(16)
    if hdr is None:
        sys.exit(0)
    magic, n_samples, lang_len, threads = struct.unpack("<IIII", hdr)
    if magic not in (0x54435753, 0x54435732):
        write_frame({"ok": False, "error": "bad magic"})
        sys.exit(2)
    prompt_len = 0
    if magic == 0x54435732:
        pbuf = read_exact(4)
        if pbuf is None:
            sys.exit(0)
        (prompt_len,) = struct.unpack("<I", pbuf)
    lang_bytes = read_exact(lang_len) if lang_len > 0 else b""
    prompt_bytes = read_exact(prompt_len) if prompt_len > 0 else b""
    if n_samples > 0:
        read_exact(n_samples * 4)
    lang_out = lang_bytes.decode("utf-8") if lang_bytes else ""
    if not lang_out or lang_out == "auto":
        lang_out = "tl"
    text_out = "prompt=" + prompt_bytes.decode("utf-8") if prompt_bytes else "Kamusta kayo guys!"
    write_frame({"ok": True, "text": text_out, "lang": lang_out, "decode_ms": 185})
"#;
    fs::write(&script_path, py_script).unwrap();
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let mut perms = fs::metadata(&script_path).unwrap().permissions();
        perms.set_mode(0o755);
        fs::set_permissions(&script_path, perms).unwrap();
    }

    let eng = WhisperCppEngine::new(
        MODEL_WHISPER_SMALL,
        base_dir,
        Some(&script_path),
        0,
        COMPUTE_DEVICE_IGPU,
    )
    .expect("WhisperCppEngine::new");

    assert!(
        eng.provider().contains("vk=1"),
        "expected GGML_VK_VISIBLE_DEVICES=1 isolation, got {:?}",
        eng.provider()
    );

    let tr = eng
        .transcribe(
            &[0.1, -0.2, 0.3, -0.1],
            16000,
            &["en".to_string(), "tl".to_string()],
        )
        .await
        .expect("transcribe");
    assert_eq!(tr.text, "Kamusta kayo guys!");
    assert_eq!(tr.detected_lang, "tl");
    assert!(tr.latency.as_millis() >= 185, "latency={:?}", tr.latency);

    let tr_prompt = eng
        .transcribe_with_options(
            &[0.1, -0.2, 0.3, -0.1],
            16000,
            &["en".to_string(), "tl".to_string()],
            &TranscribeOptions {
                prompt: "MrPoundsign, TownCrier.".to_string(),
            },
        )
        .await
        .expect("transcribe_with_options");
    assert_eq!(tr_prompt.text, "prompt=MrPoundsign, TownCrier.");

    let _ = eng.close();
    set_gpu_device_enumerator(None);
}

#[tokio::test]
async fn test_check_stt_model_update_and_force_download() {
    #[derive(Clone)]
    struct UpdateState {
        vad: Vec<u8>,
        v1: Vec<u8>,
        v2: Vec<u8>,
        v1_hex: String,
        v2_hex: String,
        serve_v2: Arc<AtomicBool>,
    }

    let vad_bytes = b"silero-vad-v1".to_vec();
    let v1_bytes = b"ggml-tiny-v1-weights".to_vec();
    let v2_bytes = b"ggml-tiny-v2-updated-weights".to_vec();
    let vad_hex = sha256_hex(&vad_bytes);
    let v1_hex = sha256_hex(&v1_bytes);
    let v2_hex = sha256_hex(&v2_bytes);
    let serve_v2 = Arc::new(AtomicBool::new(false));

    let state = UpdateState {
        vad: vad_bytes.clone(),
        v1: v1_bytes.clone(),
        v2: v2_bytes.clone(),
        v1_hex: v1_hex.clone(),
        v2_hex: v2_hex.clone(),
        serve_v2: serve_v2.clone(),
    };

    async fn serve_model(State(s): State<UpdateState>, method: axum::http::Method) -> Response {
        let (hex_val, body) = if s.serve_v2.load(Ordering::SeqCst) {
            (s.v2_hex.clone(), s.v2.clone())
        } else {
            (s.v1_hex.clone(), s.v1.clone())
        };
        let mut headers = HeaderMap::new();
        headers.insert("X-Linked-Etag", format!("\"{hex_val}\"").parse().unwrap());
        if method == axum::http::Method::HEAD {
            return (StatusCode::FOUND, headers, Vec::new()).into_response();
        }
        (StatusCode::OK, headers, body).into_response()
    }

    let router = Router::new()
        .route(
            "/silero_vad.onnx",
            get({
                let v = state.vad.clone();
                move || async move { v }
            }),
        )
        .route("/ggml-tiny-q5_1.bin", get(serve_model).head(serve_model))
        .with_state(state);

    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("addr");
    let srv_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });
    let base_url = format!("http://{addr}");

    let mut ep = SttEndpoints {
        silero_vad_url: format!("{base_url}/silero_vad.onnx"),
        silero_vad_sha256: vad_hex,
        silero_vad_size: vad_bytes.len() as i64,
        ..Default::default()
    };
    if let Some(s) = ep.spec_override_mut(MODEL_WHISPER_TINY) {
        s.ggml_url = Some(format!("{base_url}/ggml-tiny-q5_1.bin"));
        s.ggml_sha256 = Some(v1_hex.clone());
        s.ggml_size = Some(v1_bytes.len() as i64);
    }

    let tmp = TempDir::new().unwrap();
    with_test_stt_endpoints(ep.clone(), async {
        download_model(tmp.path(), MODEL_WHISPER_TINY, None)
            .await
            .expect("initial v1 download");
        let (upd, _, _) = check_stt_model_update(tmp.path(), MODEL_WHISPER_TINY).await;
        assert!(!upd);

        // Upstream publishes v2
        serve_v2.store(true, Ordering::SeqCst);
        let (upd, local_sha, remote_sha) =
            check_stt_model_update(tmp.path(), MODEL_WHISPER_TINY).await;
        assert!(upd);
        assert_eq!(local_sha, v1_hex);
        assert_eq!(remote_sha, v2_hex);
    })
    .await;

    let mut ep_v2 = ep;
    if let Some(s) = ep_v2.spec_override_mut(MODEL_WHISPER_TINY) {
        s.ggml_sha256 = Some(v2_hex.clone());
        s.ggml_size = Some(v2_bytes.len() as i64);
    }
    with_test_stt_endpoints(ep_v2, async {
        force_download_model_with_context(None, tmp.path(), MODEL_WHISPER_TINY, None)
            .await
            .expect("force download v2");
        let (upd_after, _, _) = check_stt_model_update(tmp.path(), MODEL_WHISPER_TINY).await;
        assert!(!upd_after);
    })
    .await;

    srv_handle.abort();
}

#[test]
fn test_partial_accumulator_pre_roll_cadence_and_reset() {
    let mut acc = PartialAccumulator::new(1000, 250, 750, 2);

    let silence1: Vec<f32> = (0..200).map(|i| i as f32).collect();
    acc.append_chunk(&silence1, false);
    assert!(acc.finish_step(false, false).is_none());

    let silence2: Vec<f32> = (200..400).map(|i| i as f32).collect();
    acc.append_chunk(&silence2, false);
    assert!(acc.finish_step(false, false).is_none());

    let speech1: Vec<f32> = (1000..1400).map(|i| i as f32).collect();
    acc.append_chunk(&speech1, true);
    assert!(acc.finish_step(false, true).is_none());

    let speech2: Vec<f32> = (2000..2400).map(|i| i as f32).collect();
    acc.append_chunk(&speech2, true);
    let p1 = acc.finish_step(false, true).expect("expected partial");
    assert_eq!(p1.len(), 1100);
    assert_eq!(p1[0], 100.0);
    assert_eq!(p1[300], 1000.0);

    let long_speech = vec![0.0f32; 1500];
    acc.append_chunk(&long_speech, true);
    let p2 = acc
        .finish_step(false, true)
        .expect("expected clamped partial");
    assert_eq!(p2.len(), 2000);

    assert!(acc.finish_step(true, false).is_none());
    acc.reset(true);
    assert!(acc.pre_roll_is_empty() && acc.active_buf_is_empty());
}

#[test]
fn test_vad_pre_roll_ring_prepend_wrap_clamp_and_reset() {
    let def_ring = VadPreRollRing::new(0, 0, 0);
    assert_eq!(
        def_ring.pre_roll_samples(),
        (DEFAULT_SAMPLE_RATE as usize) * (DEFAULT_PRE_ROLL_MS as usize) / 1000
    );
    assert!(
        def_ring.cap_samples()
            >= (DEFAULT_MAX_SPEECH_SEC as usize + 4) * (DEFAULT_SAMPLE_RATE as usize)
    );

    let mut ring = VadPreRollRing::new_raw(10, 3);
    let seq = |start: i32, count: usize| -> Vec<f32> {
        (0..count).map(|i| (start + i as i32) as f32).collect()
    };

    ring.append_samples(&seq(0, 7));
    let seg1 = ring.prepend_pre_roll(4, &seq(4, 3));
    assert_eq!(seg1, vec![1.0, 2.0, 3.0, 4.0, 5.0, 6.0]);

    ring.append_samples(&seq(7, 6));
    let seg2 = ring.prepend_pre_roll(9, &seq(9, 4));
    assert_eq!(seg2, vec![7.0, 8.0, 9.0, 10.0, 11.0, 12.0]);

    ring.append_samples(&seq(13, 16));
    let seg3 = ring.prepend_pre_roll(27, &seq(27, 2));
    assert_eq!(seg3, vec![24.0, 25.0, 26.0, 27.0, 28.0]);

    ring.append_samples(&seq(100, 15));
    let seg4 = ring.prepend_pre_roll(42, &seq(113, 2));
    assert_eq!(seg4, vec![110.0, 111.0, 112.0, 113.0, 114.0]);

    let seg_old = ring.prepend_pre_roll(34, &[99.0, 100.0]);
    assert_eq!(seg_old, vec![99.0, 100.0]);
    let seg_future = ring.prepend_pre_roll(999, &[77.0, 88.0]);
    assert_eq!(seg_future, vec![77.0, 88.0]);

    ring.reset();
    ring.append_samples(&seq(500, 6));
    let seg_reset = ring.prepend_pre_roll(4, &seq(504, 2));
    assert_eq!(seg_reset, vec![501.0, 502.0, 503.0, 504.0, 505.0]);
}

#[test]
fn test_sherpa_unavailable_gracefully_returns_error() {
    use crate::engine::SegmenterConfig;
    use crate::sherpa_whisper::{is_sherpa_available, SherpaSegmenter, SherpaWhisperEngine};

    if is_sherpa_available() {
        return;
    }
    let tmp = TempDir::new().unwrap();
    let err = SherpaWhisperEngine::new(MODEL_WHISPER_TINY, tmp.path(), 1, false)
        .err()
        .expect("expected SherpaUnavailable when shared lib absent");
    assert!(matches!(err, SttError::SherpaUnavailable(_)), "got {err:?}");

    let seg_err = SherpaSegmenter::new(SegmenterConfig {
        vad_model_path: tmp
            .path()
            .join("silero_vad.onnx")
            .to_string_lossy()
            .to_string(),
        ..Default::default()
    })
    .err()
    .expect("expected SherpaUnavailable for segmenter when shared lib absent");
    assert!(
        matches!(seg_err, SttError::SherpaUnavailable(_)),
        "got {seg_err:?}"
    );
}
