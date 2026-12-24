//! Ported from Go `pkg/tts/tts_test.go`.
//!
//! Checklist of Go tests in `tts_test.go`:
//! - [x] `TestResolveSpeakerIDForModel` -> `resolve_speaker_id_for_model_test`
//! - [x] `TestIsModelInstalled` -> `is_model_installed_test`
//! - [x] `TestDownloadKokoroModelParallel` -> `download_kokoro_model_parallel`
//! - [x] `TestSherpaEngineSynthesis` -> `sherpa_engine_synthesis` (gracefully skips when sherpa lib / model absent)
//! - [x] `TestSplitIntoSentences` -> `split_into_sentences_test`
//! - [x] `TestPauseSegmentationAndNormalization` -> `pause_segmentation_and_normalization`
//! - [x] `TestPauseSeamTrimmingAndJoin` -> `pause_seam_trimming_and_join`
//! - [x] `TestSherpaEnginePausePunctuation` -> `sherpa_engine_pause_punctuation` (gracefully skips when sherpa lib / model absent)
//! - [x] `TestDownloadKokoroModelUnified` -> `download_kokoro_model_unified`
//! - [x] `TestMultiModelPresetsAndHardwareImpact` -> `multi_model_presets_and_hardware_impact`
//! - [x] `TestFindVoiceUsagesAndReplacements` -> `find_voice_usages_and_replacements`
//! - [x] `TestKokoroV10VoicesAndIntlPack` -> `kokoro_v10_voices_and_intl_pack`
//! - [x] `TestKokoroIntlHardwareImpactSharing` -> `kokoro_intl_hardware_impact_sharing`
//! - [x] `TestLegacyKokoroV019Detection` -> `legacy_kokoro_v019_detection`
//! - [x] `TestDefaultModelDir` -> `default_model_dir_test`
//! - [x] `TestMigrateModelsDir` -> `migrate_models_dir_test`
//! - [x] `TestCheckModelUpdatesAndForceUpdate` -> `check_model_updates_and_force_update`
//! - [x] `TestReadONNXMetadataAndSpeakerMap` -> `read_onnx_metadata_and_speaker_map`
//! - [x] `TestLocalKokoroONNXMetadataMatchesStaticMap` -> `local_kokoro_onnx_metadata_matches_static_map`

use std::collections::{BTreeMap, HashMap};
use std::fs;
use std::io::{Cursor, Write};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;

use axum::http::StatusCode;
use axum::routing::get;
use axum::Router;
use bzip2::write::BzEncoder;
use bzip2::Compression;
use sha2::{Digest, Sha256};
use tc_config::{
    default_config, NotificationEventConfig, ViewerConfig, OVERRIDE_MODE_CUSTOM,
    OVERRIDE_MODE_GLOBAL,
};
use tempfile::TempDir;
use tokio::net::TcpListener;

use crate::model_manager::{record_model_manifest_hash, with_test_model_endpoints, ModelEndpoints};
use crate::onnx_metadata::read_onnx_metadata_reader;
use crate::{
    apply_voice_usage_replacements, check_model_updates, clean_espeak_stray_dots,
    default_model_dir, default_replacement_voice, disabled_model_families,
    download_kokoro_model_for_mode, download_kokoro_model_for_mode_with_cancel,
    estimate_hardware_impact, find_voice_usages, format_voice_usages_warning,
    has_kokoro_shared_assets, inspect_local_model_status, is_kokoro_intl_voice,
    is_legacy_kokoro_v019_dir, is_model_installed, join_pause_segments, known_kokoro_v10_voices,
    kokoro_intl_voice_catalog, kokoro_voice_catalog, migrate_models_dir,
    normalize_supertonic_pause_punctuation, outdated_model_families, parse_onnx_speaker_map,
    pause_gap_duration_ms, preset_by_id, read_onnx_speaker_map, resolve_family_speaker_id,
    resolve_kokoro_speaker_id, resolve_speaker_id_for_model, split_into_sentences,
    split_pause_segments, trim_leading_silence, trim_trailing_silence,
    voice_display_labels_for_models, voice_display_name, voice_family, voice_id_from_label, Engine,
    SherpaEngine, TtsError, VoiceReplacement, COMPUTE_MODE_CPU_LOW_RAM,
    DEFAULT_PAUSE_PUNCTUATION_MS, KITTEN_NANO_VOICE_CATALOG, MAX_PAUSE_PUNCTUATION_MS,
    MIN_PAUSE_PUNCTUATION_MS, MODEL_KITTEN_MINI, MODEL_KITTEN_NANO, MODEL_KOKORO,
    MODEL_KOKORO_INTL, MODEL_PIPER, MODEL_SUPERTONIC, PAUSE_EDGE_KEEP_MS, PRESET_FAST_LEAN,
    SUPERTONIC_VOICE_CATALOG,
};

fn build_tar_bz2(top_dir: &str, files: &[(&str, &[u8])]) -> Vec<u8> {
    let mut tar_buf = Vec::new();
    {
        let mut builder = tar::Builder::new(&mut tar_buf);
        for (rel, content) in files {
            let mut header = tar::Header::new_gnu();
            header.set_size(content.len() as u64);
            header.set_mode(0o644);
            header.set_cksum();
            let path = format!("{top_dir}/{rel}");
            builder.append_data(&mut header, path, *content).unwrap();
        }
        builder.finish().unwrap();
    }
    let mut enc = BzEncoder::new(Vec::new(), Compression::fast());
    enc.write_all(&tar_buf).unwrap();
    enc.finish().unwrap()
}

fn sha256_hex(data: &[u8]) -> String {
    let mut hasher = Sha256::new();
    hasher.update(data);
    hex::encode(hasher.finalize())
}

#[test]
fn resolve_speaker_id_for_model_test() {
    assert_eq!(resolve_speaker_id_for_model("af", 11), 0);
    assert_eq!(resolve_speaker_id_for_model("af_bella", 11), 1);
    assert_eq!(resolve_speaker_id_for_model("af_nicole", 11), 2);
    assert_eq!(resolve_speaker_id_for_model("  AF_SARAH  ", 11), 3);
    assert_eq!(resolve_speaker_id_for_model("af_sky", 11), 4);
    assert_eq!(resolve_speaker_id_for_model("am_adam", 11), 5);
    assert_eq!(resolve_speaker_id_for_model("am_michael", 11), 6);
    assert_eq!(resolve_speaker_id_for_model("bf_emma", 11), 7);
    assert_eq!(resolve_speaker_id_for_model("bf_isabella", 11), 8);
    assert_eq!(resolve_speaker_id_for_model("bm_george", 11), 9);
    assert_eq!(resolve_speaker_id_for_model("bm_lewis", 11), 10);
    assert_eq!(
        resolve_speaker_id_for_model("Bella — US Female (af_bella)", 11),
        1
    );
    assert_eq!(resolve_speaker_id_for_model("af_bella", 53), 2);
    assert_eq!(
        resolve_speaker_id_for_model("Adam — US Male (am_adam)", 53),
        11
    );
    assert_eq!(voice_id_from_label("Emma — UK Female (bf_emma)"), "bf_emma");
    assert_eq!(
        voice_display_name("am_michael"),
        "Michael — US Male (am_michael)"
    );
    assert_eq!(resolve_speaker_id_for_model("non_existent_voice", 11), 0);
}

#[test]
fn is_model_installed_test() {
    let dir = TempDir::new().unwrap();
    assert!(!is_model_installed(dir.path()));

    fs::write(dir.path().join("model.int8.onnx"), b"x").unwrap();
    fs::write(dir.path().join("voices.bin"), b"x").unwrap();
    fs::write(dir.path().join("tokens.txt"), b"x").unwrap();
    fs::create_dir(dir.path().join("espeak-ng-data")).unwrap();
    assert!(!is_model_installed(dir.path()));

    fs::write(dir.path().join("model.onnx"), b"x").unwrap();
    assert!(is_model_installed(dir.path()));
}

#[tokio::test]
async fn download_kokoro_model_parallel() {
    let fp32_archive = build_tar_bz2(
        "kokoro-multi-lang-v1_0",
        &[
            ("model.onnx", b"fp32-weights"),
            ("voices.bin", b"voices-data"),
            ("tokens.txt", b"tokens-data"),
            ("espeak-ng-data/en_dict", b"dict-data"),
        ],
    );
    let int8_archive = build_tar_bz2(
        "kokoro-int8-multi-lang-v1_0",
        &[
            ("model.int8.onnx", b"int8-weights"),
            ("voices.bin", b"voices-data"),
            ("tokens.txt", b"tokens-data"),
            ("espeak-ng-data/en_dict", b"dict-data"),
        ],
    );
    let fp32_sha = sha256_hex(&fp32_archive);
    let int8_sha = sha256_hex(&int8_archive);

    let fp32_hits = Arc::new(AtomicUsize::new(0));
    let int8_hits = Arc::new(AtomicUsize::new(0));
    let fh = fp32_hits.clone();
    let ih = int8_hits.clone();
    let fa = fp32_archive.clone();
    let ia = int8_archive.clone();

    let app = Router::new()
        .route(
            "/fp32.tar.bz2",
            get(move || {
                let fh = fh.clone();
                let fa = fa.clone();
                async move {
                    fh.fetch_add(1, Ordering::SeqCst);
                    (StatusCode::OK, fa)
                }
            }),
        )
        .route(
            "/int8.tar.bz2",
            get(move || {
                let ih = ih.clone();
                let ia = ia.clone();
                async move {
                    ih.fetch_add(1, Ordering::SeqCst);
                    (StatusCode::OK, ia)
                }
            }),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let srv_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let base_url = format!("http://{addr}");
    let endpoints = ModelEndpoints {
        kokoro_fp32_url: format!("{base_url}/fp32.tar.bz2"),
        kokoro_fp32_sha256: fp32_sha,
        kokoro_fp32_size: fp32_archive.len() as i64,
        kokoro_int8_url: format!("{base_url}/int8.tar.bz2"),
        kokoro_int8_sha256: int8_sha,
        kokoro_int8_size: int8_archive.len() as i64,
        ..ModelEndpoints::default()
    };

    let dest_dir = TempDir::new().unwrap();
    let last_prog = Arc::new(parking_lot::Mutex::new((0i64, 0i64)));
    let lp = last_prog.clone();
    let res = with_test_model_endpoints(endpoints.clone(), async {
        download_kokoro_model_for_mode(
            dest_dir.path(),
            true,
            Some(Arc::new(move |cur, tot| {
                *lp.lock() = (cur, tot);
            })),
        )
        .await
    })
    .await;
    res.unwrap();

    assert!(is_model_installed(dest_dir.path()));
    assert_eq!(fp32_hits.load(Ordering::SeqCst), 1);
    assert_eq!(int8_hits.load(Ordering::SeqCst), 1);
    let (cur, tot) = *last_prog.lock();
    assert!(tot > 0 && cur == tot, "cur={cur} tot={tot}");
    assert_eq!(
        fs::read(dest_dir.path().join("model.onnx")).unwrap(),
        b"fp32-weights"
    );
    assert_eq!(
        fs::read(dest_dir.path().join("model.int8.onnx")).unwrap(),
        b"int8-weights"
    );
    assert_eq!(
        fs::read(dest_dir.path().join("espeak-ng-data/en_dict")).unwrap(),
        b"dict-data"
    );

    // Checksum mismatch cleans up staged files
    let bad_dir = TempDir::new().unwrap();
    let mut bad_ep = endpoints.clone();
    bad_ep.kokoro_int8_sha256 = "0".repeat(64);
    let err = with_test_model_endpoints(bad_ep, async {
        download_kokoro_model_for_mode(bad_dir.path(), true, None).await
    })
    .await
    .unwrap_err();
    assert!(
        matches!(err, TtsError::ChecksumMismatch { .. }),
        "got {err:?}"
    );
    assert!(!bad_dir.path().join("model.int8.onnx").exists());

    // Pre-cancelled token aborts cleanly
    let cancel_dir = TempDir::new().unwrap();
    let cancel = Arc::new(std::sync::atomic::AtomicBool::new(true));
    let err = with_test_model_endpoints(endpoints, async {
        download_kokoro_model_for_mode_with_cancel(cancel_dir.path(), false, cancel, None).await
    })
    .await
    .unwrap_err();
    assert!(matches!(err, TtsError::Canceled), "got {err:?}");

    srv_handle.abort();
}

#[test]
fn sherpa_engine_synthesis() {
    let model_dir = default_model_dir();
    if !is_model_installed(&model_dir) {
        // Gracefully skip when local model or sherpa shared library is absent.
        return;
    }
    let eng =
        match SherpaEngine::new_for_family(MODEL_KOKORO, &model_dir, 2, COMPUTE_MODE_CPU_LOW_RAM) {
            Ok(e) => e,
            Err(TtsError::SherpaUnavailable(_)) => return,
            Err(e) => panic!("unexpected SherpaEngine error: {e}"),
        };
    assert!(!eng.voices().is_empty());
    let (samples, sr) = eng
        .synthesize("Testing audio output.", "af_bella", 1.0)
        .unwrap();
    assert!(!samples.is_empty());
    assert_eq!(sr, 24000);
    eng.close().unwrap();
}

#[test]
fn split_into_sentences_test() {
    assert!(split_into_sentences("   ").is_empty());
    let short = "Hello streamer welcome to the stream";
    assert_eq!(split_into_sentences(short), vec![short]);

    let preview = "Hello! I am reading your livestream chat with natural neural speech.";
    assert_eq!(
        split_into_sentences(preview),
        vec![
            "Hello!",
            "I am reading your livestream chat with natural neural speech."
        ]
    );

    let abbr = "Dr. Smith and Mr. Jones are here! Welcome to St. Louis.";
    assert_eq!(
        split_into_sentences(abbr),
        vec!["Dr. Smith and Mr. Jones are here!", "Welcome to St. Louis."]
    );

    let ellipsis = "Wait... what? \"Hello...\" he said.";
    assert_eq!(
        split_into_sentences(ellipsis),
        vec!["Wait... what?", "\"Hello...\" he said."]
    );
}

#[test]
fn pause_segmentation_and_normalization() {
    let split_cases = [
        ("all...blah", vec!["all", "blah"]),
        ("all…blah", vec!["all", "blah"]),
        ("Wait—what", vec!["Wait", "what"]),
        ("Wait -- what", vec!["Wait", "what"]),
        ("Wait – what", vec!["Wait", "what"]),
        ("10–20", vec!["10–20"]),
        ("well-known", vec!["well-known"]),
        ("3.14", vec!["3.14"]),
        ("\"Hello...\" he said.", vec!["\"Hello", "he said."]),
        ("...", vec![]),
        ("—", vec![]),
    ];
    for (input, want) in split_cases {
        assert_eq!(split_pause_segments(input), want, "input={input:?}");
    }

    let super_cases = [
        ("all...blah", "all... blah"),
        ("Wait—what", "Wait... what"),
        ("Wait -- what", "Wait... what"),
        ("Wait – what", "Wait... what"),
        ("Wait, — what", "Wait... what"),
        ("\"Hello...\" he said.", "\"Hello...\" he said."),
        ("...wait", "wait"),
        ("Hello...", "Hello..."),
        ("Wait—", "Wait..."),
        ("...", ""),
        ("—", ""),
        ("10–20", "10–20"),
    ];
    for (input, want) in super_cases {
        assert_eq!(
            normalize_supertonic_pause_punctuation(input),
            want,
            "input={input:?}"
        );
    }

    let dot_cases = [
        ("Wait . what", "Wait. what"),
        (". what", "what"),
        (".net", ".net"),
        ("3.14", "3.14"),
        (".", ""),
    ];
    for (input, want) in dot_cases {
        assert_eq!(clean_espeak_stray_dots(input), want, "input={input:?}");
    }
}

#[test]
fn pause_seam_trimming_and_join() {
    assert_eq!(pause_gap_duration_ms(0, 1.0), DEFAULT_PAUSE_PUNCTUATION_MS);
    assert_eq!(
        pause_gap_duration_ms(DEFAULT_PAUSE_PUNCTUATION_MS, 1.3),
        169
    );
    assert_eq!(
        pause_gap_duration_ms(DEFAULT_PAUSE_PUNCTUATION_MS, 0.5),
        MAX_PAUSE_PUNCTUATION_MS
    );
    assert_eq!(
        pause_gap_duration_ms(DEFAULT_PAUSE_PUNCTUATION_MS, 3.0),
        MIN_PAUSE_PUNCTUATION_MS
    );

    let sr = 1000usize;
    let mut seg1 = vec![0.0f32; 300];
    for s in seg1.iter_mut().take(100) {
        *s = 0.5;
    }
    let mut seg2 = vec![0.0f32; 300];
    for s in seg2.iter_mut().skip(200) {
        *s = 0.5;
    }

    let (trimmed1, kept_trail) = trim_trailing_silence(&seg1, sr, PAUSE_EDGE_KEEP_MS);
    assert_eq!(kept_trail, PAUSE_EDGE_KEEP_MS);
    assert_eq!(trimmed1.len(), 100 + PAUSE_EDGE_KEEP_MS);
    assert_eq!(*trimmed1.last().unwrap(), 0.0);

    let (trimmed2, kept_lead) = trim_leading_silence(&seg2, sr, PAUSE_EDGE_KEEP_MS);
    assert_eq!(kept_lead, PAUSE_EDGE_KEEP_MS);
    assert_eq!(trimmed2.len(), 100 + PAUSE_EDGE_KEEP_MS);
    assert_eq!(trimmed2[0], 0.0);

    let joined = join_pause_segments(&[seg1.clone(), seg2], sr, DEFAULT_PAUSE_PUNCTUATION_MS, 1.0);
    assert_eq!(joined.len(), 420);
    assert!((joined[0] - 0.5).abs() <= 1e-6);
    assert!((joined[joined.len() - 1] - 0.5).abs() <= 1e-6);
    assert!(joined[100..320].iter().all(|&s| s == 0.0));

    assert_eq!(
        join_pause_segments(
            std::slice::from_ref(&seg1),
            sr,
            DEFAULT_PAUSE_PUNCTUATION_MS,
            1.0
        )
        .len(),
        seg1.len()
    );
    assert!(join_pause_segments(&[], sr, DEFAULT_PAUSE_PUNCTUATION_MS, 1.0).is_empty());
}

#[test]
fn sherpa_engine_pause_punctuation() {
    let model_dir = default_model_dir();
    if !is_model_installed(&model_dir) {
        return;
    }
    let kokoro =
        match SherpaEngine::new_for_family(MODEL_KOKORO, &model_dir, 2, COMPUTE_MODE_CPU_LOW_RAM) {
            Ok(e) => e,
            Err(TtsError::SherpaUnavailable(_)) => return,
            Err(e) => panic!("unexpected error: {e}"),
        };
    let (comma, csr) = kokoro
        .synthesize("I thought about it, then walked away.", "af_bella", 1.0)
        .unwrap();
    let (dash, dsr) = kokoro
        .synthesize("I thought about it — then walked away.", "af_bella", 1.0)
        .unwrap();
    assert!((dash.len() as f64 / dsr as f64) > (comma.len() as f64 / csr as f64));
    kokoro.close().unwrap();
}

#[tokio::test]
async fn download_kokoro_model_unified() {
    let fp32_archive = build_tar_bz2(
        "kokoro-multi-lang-v1_0",
        &[
            ("model.onnx", b"fp32-weights"),
            ("voices.bin", b"voices-data"),
            ("tokens.txt", b"tokens-data"),
            ("espeak-ng-data/en_dict", b"dict-data"),
        ],
    );
    let int8_archive = build_tar_bz2(
        "kokoro-int8-multi-lang-v1_0",
        &[
            ("model.int8.onnx", b"int8-weights"),
            ("voices.bin", b"voices-data"),
            ("tokens.txt", b"tokens-data"),
            ("espeak-ng-data/en_dict", b"dict-data"),
        ],
    );
    let fp32_sha = sha256_hex(&fp32_archive);
    let int8_sha = sha256_hex(&int8_archive);

    let fp32_hits = Arc::new(AtomicUsize::new(0));
    let int8_hits = Arc::new(AtomicUsize::new(0));
    let fh = fp32_hits.clone();
    let ih = int8_hits.clone();
    let app = Router::new()
        .route(
            "/fp32.tar.bz2",
            get(move || {
                let fh = fh.clone();
                let fa = fp32_archive.clone();
                async move {
                    fh.fetch_add(1, Ordering::SeqCst);
                    (StatusCode::OK, fa)
                }
            }),
        )
        .route(
            "/int8.tar.bz2",
            get(move || {
                let ih = ih.clone();
                let ia = int8_archive.clone();
                async move {
                    ih.fetch_add(1, Ordering::SeqCst);
                    (StatusCode::OK, ia)
                }
            }),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let srv_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let endpoints = ModelEndpoints {
        kokoro_fp32_url: format!("http://{addr}/fp32.tar.bz2"),
        kokoro_fp32_sha256: fp32_sha,
        kokoro_fp32_size: 100,
        kokoro_int8_url: format!("http://{addr}/int8.tar.bz2"),
        kokoro_int8_sha256: int8_sha,
        kokoro_int8_size: 100,
        ..ModelEndpoints::default()
    };

    let dest_dir = TempDir::new().unwrap();
    with_test_model_endpoints(endpoints, async {
        download_kokoro_model_for_mode(dest_dir.path(), false, None).await
    })
    .await
    .unwrap();

    assert!(is_model_installed(dest_dir.path()));
    assert_eq!(fp32_hits.load(Ordering::SeqCst), 1);
    assert_eq!(int8_hits.load(Ordering::SeqCst), 1);
    srv_handle.abort();
}

#[test]
fn multi_model_presets_and_hardware_impact() {
    let _blend_guard = crate::tests_auto_blend::BLEND_TEST_MUTEX.blocking_lock();
    crate::set_auto_voice_blends(&[]);
    crate::set_custom_voice_blends(&[]);
    assert_eq!(voice_family("af_bella"), MODEL_KOKORO);
    assert_eq!(voice_family("supertonic:m2"), MODEL_SUPERTONIC);
    assert_eq!(
        voice_family("Supertonic M2 — Deep US Male (supertonic:m2)"),
        MODEL_SUPERTONIC
    );
    assert_eq!(voice_family("kitten_mini:f3"), MODEL_KITTEN_MINI);
    assert_eq!(voice_family("kitten_nano:m1"), MODEL_KITTEN_NANO);
    assert_eq!(voice_family("piper:spk_10"), MODEL_PIPER);

    assert_eq!(
        resolve_family_speaker_id(MODEL_SUPERTONIC, "supertonic:m2", 10),
        6
    );
    assert_eq!(
        resolve_family_speaker_id(MODEL_KITTEN_MINI, "kitten_mini:m4", 8),
        6
    );
    assert_eq!(
        resolve_family_speaker_id(MODEL_PIPER, "piper:spk_42", 904),
        42
    );

    let labels = voice_display_labels_for_models(&[MODEL_SUPERTONIC, MODEL_KITTEN_NANO]);
    assert_eq!(
        labels.len(),
        SUPERTONIC_VOICE_CATALOG.len() + KITTEN_NANO_VOICE_CATALOG.len()
    );

    let p_fast = preset_by_id(PRESET_FAST_LEAN);
    assert_eq!(p_fast.id, PRESET_FAST_LEAN);
    assert_eq!(p_fast.enabled_models, vec![MODEL_SUPERTONIC]);

    let cpu_impact = estimate_hardware_impact(&[MODEL_KOKORO], false, 4);
    let gpu_impact = estimate_hardware_impact(&[MODEL_KOKORO], true, 4);
    let super_impact = estimate_hardware_impact(&[MODEL_SUPERTONIC], false, 4);

    assert_eq!(cpu_impact.active_ram_mb, 710);
    assert_eq!(gpu_impact.active_ram_mb, 1300);
    assert_eq!(super_impact.active_ram_mb, 600);
    assert!(cpu_impact.active_ram_mb < gpu_impact.active_ram_mb);
    assert!(super_impact.latency_meter < cpu_impact.latency_meter);
    assert!(gpu_impact.gpu_meter > 0.0);
    assert!(!cpu_impact.tradeoff_notice.is_empty());

    let multi_impact = estimate_hardware_impact(&[MODEL_SUPERTONIC, MODEL_KITTEN_NANO], false, 4);
    assert_eq!(multi_impact.ram_segments.len(), 3);
    assert_eq!(multi_impact.ram_segments[0].label, "Base App: 450 MB");
    assert_eq!(multi_impact.active_ram_mb, 450 + 150 + 95);
    assert_eq!(multi_impact.cpu_segments.len(), 2);
    assert!(multi_impact.cpu_segments[1].fraction > multi_impact.cpu_segments[0].fraction * 2.5);
}

#[test]
fn find_voice_usages_and_replacements() {
    let _blend_guard = crate::tests_auto_blend::BLEND_TEST_MUTEX.blocking_lock();
    crate::set_auto_voice_blends(&[]);
    crate::set_custom_voice_blends(&[]);
    let mut cfg = default_config();
    cfg.global_chat_rules.default_voice = "supertonic:f1".to_string();
    cfg.global_chat_rules.default_speed = 1.15;
    cfg.viewers.insert(
        "twitch:alice".to_string(),
        ViewerConfig {
            platform: "twitch".to_string(),
            user_id: "alice".to_string(),
            voice: "kitten_nano:f4".to_string(),
            speed: 1.25,
            ..Default::default()
        },
    );
    cfg.viewers.insert(
        "twitch:bob".to_string(),
        ViewerConfig {
            platform: "twitch".to_string(),
            user_id: "bob".to_string(),
            nickname: "Bobby".to_string(),
            voice: "kitten_nano:m1".to_string(),
            speed: 1.0,
            ..Default::default()
        },
    );
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.to_string();
        tw.overrides.default_voice = "supertonic:m2".to_string();
        tw.overrides.default_speed = 1.10;
        tw.notifications.insert(
            "sub".to_string(),
            NotificationEventConfig {
                enabled: true,
                template: "{user} subscribed!".to_string(),
                voice: "kitten_nano:f2".to_string(),
                ..Default::default()
            },
        );
    }

    let usages = find_voice_usages(&cfg, &[MODEL_SUPERTONIC, MODEL_KITTEN_NANO]);
    assert_eq!(usages.len(), 5, "got {usages:?}");

    let warning = format_voice_usages_warning(&usages);
    assert!(warning.contains("Global Default Voice"));
    assert!(warning.contains("alice"));
    assert!(warning.contains("Twitch Platform Default Voice Override"));

    let disabled =
        disabled_model_families(&[MODEL_SUPERTONIC, MODEL_KITTEN_NANO], &[MODEL_SUPERTONIC]);
    assert_eq!(disabled, vec![MODEL_KITTEN_NANO]);

    assert_eq!(
        default_replacement_voice(Some(&cfg), &[MODEL_SUPERTONIC]),
        "supertonic:f1"
    );
    assert_eq!(default_replacement_voice(Some(&cfg), &[MODEL_KOKORO]), "af");

    let replacements = vec![
        VoiceReplacement {
            voice_id: "af_bella".to_string(),
            speed: 1.20,
        },
        VoiceReplacement {
            voice_id: String::new(),
            speed: 1.25,
        },
        VoiceReplacement {
            voice_id: String::new(),
            speed: 1.0,
        },
        VoiceReplacement {
            voice_id: String::new(),
            speed: 1.10,
        },
        VoiceReplacement {
            voice_id: "am_michael".to_string(),
            speed: 1.0,
        },
    ];
    apply_voice_usage_replacements(&mut cfg, &usages, &replacements);

    assert_eq!(cfg.global_chat_rules.default_voice, "af_bella");
    assert!((cfg.global_chat_rules.default_speed - 1.20).abs() <= 1e-6);
    assert!(!cfg.viewers.contains_key("twitch:alice"));
    let bob = cfg.viewers.get("twitch:bob").unwrap();
    assert_eq!(bob.voice, "");
    assert_eq!(bob.nickname, "Bobby");
    let tw = &cfg.platforms["twitch"];
    assert_eq!(tw.overrides.voice_override_mode, OVERRIDE_MODE_GLOBAL);
    assert_eq!(tw.overrides.default_voice, "");
    assert_eq!(tw.notifications["sub"].voice, "am_michael");
}

#[test]
fn kokoro_v10_voices_and_intl_pack() {
    let kokoro_cat = kokoro_voice_catalog();
    let intl_cat = kokoro_intl_voice_catalog();
    let v10_map = known_kokoro_v10_voices();
    assert_eq!(kokoro_cat.len(), 29);
    assert_eq!(intl_cat.len(), 26);
    assert_eq!(v10_map.len(), 55);

    let cases = [
        ("af_heart", 3, MODEL_KOKORO),
        ("af_alloy", 0, MODEL_KOKORO),
        ("af_aoede", 1, MODEL_KOKORO),
        ("af_bella", 2, MODEL_KOKORO),
        ("af_nova", 7, MODEL_KOKORO),
        ("am_fenrir", 14, MODEL_KOKORO),
        ("am_puck", 18, MODEL_KOKORO),
        ("bm_lewis", 27, MODEL_KOKORO),
        ("kokoro_intl:ef_dora", 28, MODEL_KOKORO_INTL),
        ("kokoro_intl:em_alex", 29, MODEL_KOKORO_INTL),
        ("kokoro_intl:ff_siwis", 30, MODEL_KOKORO_INTL),
        ("kokoro_intl:hf_alpha", 31, MODEL_KOKORO_INTL),
        ("kokoro_intl:if_sara", 35, MODEL_KOKORO_INTL),
        ("kokoro_intl:jf_alpha", 37, MODEL_KOKORO_INTL),
        ("kokoro_intl:pf_dora", 42, MODEL_KOKORO_INTL),
        ("kokoro_intl:zf_xiaobei", 45, MODEL_KOKORO_INTL),
        ("kokoro_intl:zm_yunxia", 51, MODEL_KOKORO_INTL),
        ("kokoro_intl:zm_yunyang", 52, MODEL_KOKORO_INTL),
        ("kokoro_intl:em_santa", 53, MODEL_KOKORO_INTL),
    ];
    for (vid, want_sid, want_fam) in cases {
        assert_eq!(voice_family(vid), want_fam, "vid={vid}");
        assert_eq!(
            resolve_family_speaker_id(want_fam, vid, 54),
            want_sid,
            "vid={vid}"
        );
    }

    let mut seen_sid: HashMap<i32, &str> = HashMap::new();
    for v in kokoro_cat.iter().chain(intl_cat.iter()) {
        let bare =
            v.id.strip_prefix("kokoro:")
                .or_else(|| v.id.strip_prefix("kokoro_intl:"))
                .unwrap_or(v.id);
        let &map_sid = v10_map
            .get(bare)
            .unwrap_or_else(|| panic!("missing {bare}"));
        assert_eq!(map_sid, v.sid_v10);
        let fam = voice_family(v.id);
        assert_eq!(resolve_family_speaker_id(fam, v.id, 54), v.sid_v10);
        if bare != "af" {
            assert!(
                seen_sid.insert(v.sid_v10, v.id).is_none(),
                "dup sid {}",
                v.sid_v10
            );
        }
    }
    for sid in 0..54 {
        assert!(seen_sid.contains_key(&sid), "missing sid {sid}");
    }

    assert_eq!(
        resolve_family_speaker_id(MODEL_KOKORO_INTL, "kokoro_intl:em_santa", 53),
        29
    );
    assert_eq!(voice_family("ef_dora"), MODEL_KOKORO_INTL);
    assert_eq!(voice_family("kokoro_intl:zm_yunxia"), MODEL_KOKORO_INTL);
    assert_eq!(
        resolve_family_speaker_id(MODEL_KOKORO_INTL, "ef_dora", 54),
        28
    );

    assert!(is_kokoro_intl_voice("kokoro_intl:ef_dora"));
    assert!(is_kokoro_intl_voice("ef_dora"));
    assert!(is_kokoro_intl_voice("zm_yunxia"));
    assert!(!is_kokoro_intl_voice("af_nova"));
    assert!(!is_kokoro_intl_voice("supertonic:f1"));
}

#[test]
fn kokoro_intl_hardware_impact_sharing() {
    let single = estimate_hardware_impact(&[MODEL_KOKORO], false, 4);
    let both = estimate_hardware_impact(&[MODEL_KOKORO, MODEL_KOKORO_INTL], false, 4);
    assert_eq!(both.active_ram_mb, single.active_ram_mb);
    assert_eq!(both.idle_ram_mb, single.idle_ram_mb);
    assert!(both.ram_bar_text.contains("Kokoro Intl +0 MB (shared)"));
}

#[test]
fn legacy_kokoro_v019_detection() {
    let dir = TempDir::new().unwrap();
    assert!(!is_legacy_kokoro_v019_dir(dir.path()));

    fs::write(dir.path().join("voices.bin"), b"test").unwrap();
    assert!(!is_legacy_kokoro_v019_dir(dir.path()));

    fs::write(dir.path().join("voices.bin"), vec![0u8; 5_750_784]).unwrap();
    assert!(is_legacy_kokoro_v019_dir(dir.path()));
    assert!(!has_kokoro_shared_assets(dir.path()));

    fs::write(dir.path().join("lexicon-us-en.txt"), b"hello").unwrap();
    assert!(!is_legacy_kokoro_v019_dir(dir.path()));
}

#[test]
fn default_model_dir_test() {
    let dir = default_model_dir();
    assert!(!dir.as_os_str().is_empty());
    assert!(dir.is_absolute());
    assert!(dir
        .to_string_lossy()
        .contains("com.github.mrpoundsign.towncrier"));
}

#[test]
fn migrate_models_dir_test() {
    let base = TempDir::new().unwrap();
    let legacy_models = base.path().join("roaming").join("models");
    let legacy_kokoro = legacy_models.join("kokoro-en");
    fs::create_dir_all(&legacy_kokoro).unwrap();

    fs::write(legacy_kokoro.join("model.int8.onnx"), b"int8").unwrap();
    fs::write(legacy_kokoro.join("model.onnx"), b"fp32").unwrap();
    fs::write(legacy_kokoro.join("voices.bin"), b"voices").unwrap();
    fs::write(legacy_kokoro.join("tokens.txt"), b"tokens").unwrap();
    fs::create_dir_all(legacy_kokoro.join("espeak-ng-data")).unwrap();

    let target_models = base.path().join("local").join("models");
    let target_kokoro = target_models.join("kokoro-en");

    assert!(migrate_models_dir(&legacy_models, &target_models));
    assert!(is_model_installed(&target_kokoro));
    assert!(!legacy_models.exists());
}

#[tokio::test]
async fn check_model_updates_and_force_update() {
    let base = TempDir::new().unwrap();
    let kokoro_dir = base.path().join("kokoro-en");
    let super_dir = base.path().join("supertonic-en");
    fs::create_dir_all(&kokoro_dir).unwrap();
    fs::create_dir_all(&super_dir).unwrap();

    for f in [
        "duration_predictor.int8.onnx",
        "text_encoder.int8.onnx",
        "vector_estimator.int8.onnx",
        "vocoder.int8.onnx",
        "tts.json",
        "unicode_indexer.bin",
        "voice.bin",
    ] {
        fs::write(super_dir.join(f), b"old-weights").unwrap();
    }
    record_model_manifest_hash(
        &super_dir,
        "sherpa-onnx-supertonic-tts-int8-2026-03-06.tar.bz2",
        "aaaa1111",
    );

    let local_st = inspect_local_model_status(&kokoro_dir, MODEL_SUPERTONIC, false);
    assert!(local_st.installed && !local_st.update_available);

    let app = Router::new().route(
        "/release",
        get(|| async {
            (
                StatusCode::OK,
                axum::Json(serde_json::json!({
                    "assets": [{
                        "name": "sherpa-onnx-supertonic-tts-int8-2026-03-06.tar.bz2",
                        "digest": "sha256:bbbb2222",
                        "size": 84692981
                    }]
                })),
            )
        }),
    );
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let srv_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let endpoints = ModelEndpoints {
        release_api_url: format!("http://{addr}/release"),
        ..ModelEndpoints::default()
    };

    let statuses = with_test_model_endpoints(endpoints, async {
        check_model_updates(&kokoro_dir, false).await
    })
    .await
    .unwrap();

    let st = statuses.get(MODEL_SUPERTONIC).unwrap();
    assert!(st.installed && st.update_available);
    assert_eq!(st.local_digest, "aaaa1111");
    assert_eq!(st.remote_digest, "bbbb2222");
    assert_eq!(outdated_model_families(&statuses), vec![MODEL_SUPERTONIC]);

    srv_handle.abort();
}

fn build_test_onnx_model_bytes(graph_payload: &[u8], meta: &[(&str, &str)]) -> Vec<u8> {
    let mut buf = Vec::new();
    let write_varint = |b: &mut Vec<u8>, mut v: u64| loop {
        let mut byte = (v & 0x7f) as u8;
        v >>= 7;
        if v != 0 {
            byte |= 0x80;
            b.push(byte);
        } else {
            b.push(byte);
            break;
        }
    };
    let write_bytes_field = |b: &mut Vec<u8>, fn_num: u64, payload: &[u8]| {
        write_varint(b, (fn_num << 3) | 2);
        write_varint(b, payload.len() as u64);
        b.extend_from_slice(payload);
    };

    write_varint(&mut buf, 1 << 3);
    write_varint(&mut buf, 7);
    write_bytes_field(&mut buf, 7, graph_payload);

    for (k, v) in meta {
        let mut entry = Vec::new();
        write_bytes_field(&mut entry, 1, k.as_bytes());
        write_bytes_field(&mut entry, 2, v.as_bytes());
        write_bytes_field(&mut buf, 14, &entry);
    }
    buf
}

#[test]
fn read_onnx_metadata_and_speaker_map() {
    let dummy_graph = vec![0x42u8; 64 * 1024];
    let raw = build_test_onnx_model_bytes(
        &dummy_graph,
        &[
            ("model_type", "kokoro"),
            ("n_speakers", "54"),
            (
                "speaker2id",
                "af_alloy->0,af_heart->3,ff_siwis->30,em_santa->53",
            ),
            (
                "id2speaker",
                "0->af_alloy,3->af_heart,30->ff_siwis,53->em_santa",
            ),
            ("speaker_names", "af_alloy,af_heart"),
        ],
    );

    let meta = read_onnx_metadata_reader(Cursor::new(&raw)).unwrap();
    assert_eq!(meta.get("model_type").map(String::as_str), Some("kokoro"));
    assert_eq!(meta.get("n_speakers").map(String::as_str), Some("54"));

    let spk_map = parse_onnx_speaker_map(&meta).unwrap();
    let want: BTreeMap<String, i32> = [
        ("af_alloy", 0),
        ("af_heart", 3),
        ("ff_siwis", 30),
        ("em_santa", 53),
    ]
    .into_iter()
    .map(|(k, v)| (k.to_string(), v))
    .collect();
    assert_eq!(spk_map, want);

    let id2_meta: BTreeMap<String, String> = [(
        "id2speaker".to_string(),
        "0->af_alloy, 30 -> ff_siwis, 53->em_santa".to_string(),
    )]
    .into_iter()
    .collect();
    let id2_want: BTreeMap<String, i32> = [("af_alloy", 0), ("ff_siwis", 30), ("em_santa", 53)]
        .into_iter()
        .map(|(k, v)| (k.to_string(), v))
        .collect();
    assert_eq!(parse_onnx_speaker_map(&id2_meta).unwrap(), id2_want);

    let names_meta: BTreeMap<String, String> = [(
        "speaker_names".to_string(),
        "af_alloy, af_aoede, af_bella".to_string(),
    )]
    .into_iter()
    .collect();
    let names_want: BTreeMap<String, i32> = [("af_alloy", 0), ("af_aoede", 1), ("af_bella", 2)]
        .into_iter()
        .map(|(k, v)| (k.to_string(), v))
        .collect();
    assert_eq!(parse_onnx_speaker_map(&names_meta).unwrap(), names_want);

    let bad_meta: BTreeMap<String, String> = [("speaker2id".to_string(), "invalid".to_string())]
        .into_iter()
        .collect();
    assert!(parse_onnx_speaker_map(&bad_meta).is_none());

    assert!(read_onnx_metadata_reader(Cursor::new(&[0x3a, 0x7f, 0x01, 0x02][..])).is_err());

    let reordered: BTreeMap<String, i32> = [("af_heart", 9), ("em_alex", 12), ("ff_siwis", 42)]
        .into_iter()
        .map(|(k, v)| (k.to_string(), v))
        .collect();
    assert_eq!(
        resolve_kokoro_speaker_id("kokoro_intl:ff_siwis", 54, Some(&reordered)),
        42
    );
    assert_eq!(resolve_kokoro_speaker_id("af", 54, Some(&reordered)), 9);
    assert_eq!(
        resolve_kokoro_speaker_id("kokoro_intl:em_santa", 53, Some(&reordered)),
        12
    );
    assert_eq!(
        resolve_kokoro_speaker_id("kokoro_intl:ff_siwis", 54, None),
        30
    );
}

#[test]
fn local_kokoro_onnx_metadata_matches_static_map() {
    let model_dir = default_model_dir();
    if !is_model_installed(&model_dir) {
        return;
    }
    let v10 = known_kokoro_v10_voices();
    for filename in ["model.onnx", "model.int8.onnx"] {
        let model_path = model_dir.join(filename);
        if !model_path.is_file() {
            continue;
        }
        let spk_map = read_onnx_speaker_map(&model_path)
            .unwrap()
            .unwrap_or_default();
        assert!(spk_map.len() >= 53, "{filename}: got {}", spk_map.len());
        for (name, sid) in spk_map {
            assert_eq!(
                v10.get(name.as_str()).copied(),
                Some(sid),
                "{filename} {name}"
            );
        }
    }
}
