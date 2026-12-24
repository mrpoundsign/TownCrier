//! Ported from Go `pkg/tts/blend_test.go`.
//!
//! Checklist of Go tests in `blend_test.go`:
//! - [x] `TestWriteThinExternalONNX` -> `write_thin_external_onnx_test`
//! - [x] `TestPrepareFamilyBlendsKokoroAndCleanup` -> `prepare_family_blends_kokoro_and_cleanup`
//! - [x] `TestPrepareFamilyBlendsSupertonicAndCleanup` -> `prepare_family_blends_supertonic_and_cleanup`
//! - [x] `TestCustomBlendRegistryCatalogAndUsageAudit` -> `custom_blend_registry_catalog_and_usage_audit`

use std::collections::BTreeMap;
use std::fs;
use std::io::Cursor;
use std::time::Duration;

use tc_config::{
    default_config, BotActionDef, BotSubActionDef, CustomVoiceBlend, ViewerConfig,
    OVERRIDE_MODE_CUSTOM, OVERRIDE_MODE_GLOBAL,
};
use tempfile::TempDir;

use crate::blend::{
    parse_supertonic_voice_header, BLENDS_MANIFEST_FILE_NAME, KOKORO_BLENDED_FP32_MODEL_NAME,
    KOKORO_BLENDED_INT8_MODEL_NAME, KOKORO_BLENDED_VOICES_NAME, KOKORO_BYTES_PER_SP,
    KOKORO_FLOATS_PER_SP, SUPERTONIC_BLENDED_VOICE_NAME,
};
use crate::onnx_metadata::{encode_onnx_string_entry, parse_onnx_string_entry, read_varint_at};
use crate::tests_auto_blend::BLEND_TEST_MUTEX;
use crate::{
    apply_voice_usage_replacements, find_specific_voice_usages, make_custom_blend_id,
    prepare_family_blends, read_onnx_metadata, set_custom_voice_blends, voice_display_name,
    voice_family, voice_id_from_label, voice_ids_for_models, write_thin_external_onnx,
    VoiceReplacement, MODEL_KOKORO, MODEL_KOKORO_INTL, MODEL_SUPERTONIC, USAGE_KIND_GLOBAL,
};

fn encode_varint(dst: &mut Vec<u8>, mut v: u64) {
    loop {
        let mut b = (v & 0x7f) as u8;
        v >>= 7;
        if v != 0 {
            b |= 0x80;
            dst.push(b);
        } else {
            dst.push(b);
            break;
        }
    }
}

fn append_bytes_field(dst: &mut Vec<u8>, fn_num: u64, data: &[u8]) {
    encode_varint(dst, (fn_num << 3) | 2);
    encode_varint(dst, data.len() as u64);
    dst.extend_from_slice(data);
}

fn build_synthetic_onnx(
    num_speakers: i32,
    speaker_map: &str,
    raw_payload: &[u8],
    small_payload: &[u8],
) -> Vec<u8> {
    let mut buf = Vec::new();
    encode_varint(&mut buf, 1 << 3);
    encode_varint(&mut buf, 7);

    let make_tensor = |name: &str, payload: &[u8]| {
        let mut tb = Vec::new();
        append_bytes_field(&mut tb, 8, name.as_bytes());
        encode_varint(&mut tb, 2 << 3);
        encode_varint(&mut tb, 1);
        append_bytes_field(&mut tb, 9, payload);
        tb
    };

    let mut graph = Vec::new();
    append_bytes_field(&mut graph, 2, b"test_graph");
    append_bytes_field(&mut graph, 5, &make_tensor("weight_large", raw_payload));
    append_bytes_field(&mut graph, 5, &make_tensor("weight_small", small_payload));

    append_bytes_field(&mut buf, 7, &graph);
    append_bytes_field(
        &mut buf,
        14,
        &encode_onnx_string_entry("style_dim", "510,1,256"),
    );
    append_bytes_field(
        &mut buf,
        14,
        &encode_onnx_string_entry("n_speakers", &num_speakers.to_string()),
    );
    if !speaker_map.is_empty() {
        append_bytes_field(
            &mut buf,
            14,
            &encode_onnx_string_entry("id2speaker", speaker_map),
        );
    }
    buf
}

struct CustomBlendGuard;
impl Drop for CustomBlendGuard {
    fn drop(&mut self) {
        set_custom_voice_blends(&[]);
    }
}

#[test]
fn write_thin_external_onnx_test() {
    let dir = TempDir::new().unwrap();
    let src_path = dir.path().join("model.onnx");
    let dst_path = dir.path().join("model.blended.onnx");

    let large_raw: Vec<u8> = [0xAB, 0xCD, 0xEF, 0x12].repeat(1024);
    let small_raw: Vec<u8> = vec![1, 2, 3, 4];
    let src_data = build_synthetic_onnx(
        54,
        "0->af_alloy,2->af_bella,11->am_adam",
        &large_raw,
        &small_raw,
    );
    fs::write(&src_path, &src_data).unwrap();

    write_thin_external_onnx(&src_path, &dst_path, 56).unwrap();

    let meta = read_onnx_metadata(&dst_path).unwrap();
    assert_eq!(meta.get("n_speakers").map(String::as_str), Some("56"));
    assert_eq!(meta.get("style_dim").map(String::as_str), Some("510,1,256"));

    let dst_data = fs::read(&dst_path).unwrap();
    assert!(dst_data.len() < src_data.len());

    let mut r = Cursor::new(&dst_data);
    let mut found_large_ext = false;
    let mut found_small_raw = false;
    let mut pos = 0u64;
    while pos < dst_data.len() as u64 {
        let (tag, tb) = read_varint_at(&mut r, pos).unwrap();
        pos += tb as u64;
        let (fn_num, wt) = (tag >> 3, tag & 0x7);
        match wt {
            0 => {
                let (_, vb) = read_varint_at(&mut r, pos).unwrap();
                pos += vb as u64;
            }
            2 => {
                let (l, lb) = read_varint_at(&mut r, pos).unwrap();
                pos += lb as u64;
                let p_start = pos;
                let p_len = l;
                pos += p_len;
                if fn_num == 7 {
                    let g_end = p_start + p_len;
                    let mut gp = p_start;
                    while gp < g_end {
                        let (gtag, gtb) = read_varint_at(&mut r, gp).unwrap();
                        gp += gtb as u64;
                        let (gfn, gwt) = (gtag >> 3, gtag & 0x7);
                        assert_eq!(gwt, 2);
                        let (gl, glb) = read_varint_at(&mut r, gp).unwrap();
                        gp += glb as u64;
                        let t_start = gp;
                        let t_len = gl;
                        gp += t_len;
                        if gfn == 5 {
                            let t_bytes = &dst_data[t_start as usize..(t_start + t_len) as usize];
                            let mut tr = Cursor::new(t_bytes);
                            let mut tp = 0u64;
                            let mut name = String::new();
                            let mut data_loc = 0u64;
                            let mut ext = BTreeMap::new();
                            let mut has_raw = false;
                            let mut raw_got = Vec::new();
                            while tp < t_bytes.len() as u64 {
                                let (ttag, ttb) = read_varint_at(&mut tr, tp).unwrap();
                                tp += ttb as u64;
                                let (tfn, twt) = (ttag >> 3, ttag & 0x7);
                                match twt {
                                    0 => {
                                        let (v, vb) = read_varint_at(&mut tr, tp).unwrap();
                                        tp += vb as u64;
                                        if tfn == 14 {
                                            data_loc = v;
                                        }
                                    }
                                    2 => {
                                        let (tl, tlb) = read_varint_at(&mut tr, tp).unwrap();
                                        tp += tlb as u64;
                                        let val = &t_bytes[tp as usize..(tp + tl) as usize];
                                        tp += tl;
                                        match tfn {
                                            8 => name = String::from_utf8(val.to_vec()).unwrap(),
                                            9 => {
                                                has_raw = true;
                                                raw_got = val.to_vec();
                                            }
                                            13 => {
                                                let (k, v) = parse_onnx_string_entry(val).unwrap();
                                                ext.insert(k, v);
                                            }
                                            _ => {}
                                        }
                                    }
                                    _ => panic!("unexpected wire type {twt}"),
                                }
                            }
                            match name.as_str() {
                                "weight_large" => {
                                    assert!(!has_raw && data_loc == 1);
                                    assert_eq!(
                                        ext.get("location").map(String::as_str),
                                        Some("model.onnx")
                                    );
                                    let off: usize = ext["offset"].parse().unwrap();
                                    let ln: usize = ext["length"].parse().unwrap();
                                    assert_eq!(&src_data[off..off + ln], large_raw.as_slice());
                                    found_large_ext = true;
                                }
                                "weight_small" => {
                                    assert!(has_raw && data_loc == 0 && raw_got == small_raw);
                                    found_small_raw = true;
                                }
                                _ => {}
                            }
                        }
                    }
                }
            }
            _ => panic!("unexpected wire type {wt}"),
        }
    }
    assert!(found_large_ext && found_small_raw);
}

#[test]
fn prepare_family_blends_kokoro_and_cleanup() {
    let dir = TempDir::new().unwrap();
    let base_count = 54usize;
    let mut voices_data = vec![0u8; base_count * KOKORO_BYTES_PER_SP];
    let fill_speaker = |buf: &mut [u8], sid: usize, val: f32| {
        let off = sid * KOKORO_BYTES_PER_SP;
        let bits = val.to_le_bytes();
        for i in 0..KOKORO_FLOATS_PER_SP {
            buf[off + i * 4..off + i * 4 + 4].copy_from_slice(&bits);
        }
    };
    fill_speaker(&mut voices_data, 2, 1.0); // af_bella
    fill_speaker(&mut voices_data, 11, 3.0); // am_adam

    fs::write(dir.path().join("voices.bin"), &voices_data).unwrap();
    let onnx_payload = build_synthetic_onnx(
        base_count as i32,
        "2->af_bella,11->am_adam",
        &[1, 2, 3, 4].repeat(512),
        &[9, 9],
    );
    fs::write(dir.path().join("model.onnx"), &onnx_payload).unwrap();
    fs::write(dir.path().join("model.int8.onnx"), &onnx_payload).unwrap();

    let blends = vec![CustomVoiceBlend {
        id: "kokoro_blend:warm_host".to_string(),
        name: "Warm Host".to_string(),
        family: MODEL_KOKORO.to_string(),
        voice_a: "af_bella".to_string(),
        voice_b: "am_adam".to_string(),
        weight_b: 0.25,
        gender: String::new(),
        pitch: 0.0,
    }];
    let preview = CustomVoiceBlend {
        family: MODEL_KOKORO.to_string(),
        voice_a: "af_bella".to_string(),
        voice_b: "am_adam".to_string(),
        weight_b: 0.5,
        ..Default::default()
    };

    let prep = prepare_family_blends(MODEL_KOKORO, dir.path(), &blends, Some(&preview))
        .unwrap()
        .expect("prepared blends");
    assert_eq!(prep.base_speakers, 54);
    assert_eq!(prep.total_speakers, 56);
    assert_eq!(prep.speaker_map.get("kokoro_blend:warm_host"), Some(&54));
    assert_eq!(prep.speaker_map.get("kokoro_blend:__preview__"), Some(&55));

    let out_voices = fs::read(&prep.blended_voices_path).unwrap();
    assert_eq!(out_voices.len(), 56 * KOKORO_BYTES_PER_SP);
    let got_saved = f32::from_le_bytes(
        out_voices[54 * KOKORO_BYTES_PER_SP..54 * KOKORO_BYTES_PER_SP + 4]
            .try_into()
            .unwrap(),
    );
    let got_preview = f32::from_le_bytes(
        out_voices[55 * KOKORO_BYTES_PER_SP..55 * KOKORO_BYTES_PER_SP + 4]
            .try_into()
            .unwrap(),
    );
    assert!((got_saved - 1.5).abs() <= 1e-5, "got_saved={got_saved}");
    assert!(
        (got_preview - 2.0).abs() <= 1e-5,
        "got_preview={got_preview}"
    );

    for mp in [
        prep.blended_fp32_model_path.as_ref().unwrap(),
        prep.blended_int8_model_path.as_ref().unwrap(),
    ] {
        let meta = read_onnx_metadata(mp).unwrap();
        assert_eq!(meta.get("n_speakers").map(String::as_str), Some("56"));
    }

    // Second call with identical state hits cache without rewriting
    let before = fs::metadata(&prep.blended_voices_path)
        .unwrap()
        .modified()
        .unwrap();
    std::thread::sleep(Duration::from_millis(20));
    let prep2 = prepare_family_blends(MODEL_KOKORO, dir.path(), &blends, Some(&preview))
        .unwrap()
        .unwrap();
    let after = fs::metadata(&prep2.blended_voices_path)
        .unwrap()
        .modified()
        .unwrap();
    assert_eq!(
        before, after,
        "expected cache hit without rewriting voices.blended.bin"
    );

    // Cleanup removes derived files while preserving stock files
    let none = prepare_family_blends(MODEL_KOKORO, dir.path(), &[], None).unwrap();
    assert!(none.is_none());
    for removed in [
        BLENDS_MANIFEST_FILE_NAME,
        KOKORO_BLENDED_VOICES_NAME,
        KOKORO_BLENDED_FP32_MODEL_NAME,
        KOKORO_BLENDED_INT8_MODEL_NAME,
    ] {
        assert!(
            !dir.path().join(removed).exists(),
            "{removed} should be removed"
        );
    }
    for kept in ["voices.bin", "model.onnx", "model.int8.onnx"] {
        assert!(dir.path().join(kept).exists(), "{kept} should remain");
    }
}

#[test]
fn prepare_family_blends_supertonic_and_cleanup() {
    let dir = TempDir::new().unwrap();
    let base_count = 10usize;
    let ttl1 = 2usize;
    let ttl2 = 4usize;
    let dp1 = 1usize;
    let dp2 = 4usize;
    let ttl_floats = ttl1 * ttl2;
    let dp_floats = dp1 * dp2;
    let mut raw = vec![0u8; 48 + base_count * (ttl_floats + dp_floats) * 4];
    let dims = [
        base_count as i64,
        ttl1 as i64,
        ttl2 as i64,
        base_count as i64,
        dp1 as i64,
        dp2 as i64,
    ];
    for (i, d) in dims.iter().enumerate() {
        raw[i * 8..i * 8 + 8].copy_from_slice(&(*d as u64).to_le_bytes());
    }
    let ttl_start = 48;
    let dp_start = 48 + base_count * ttl_floats * 4;
    let write_spk = |buf: &mut [u8], sid: usize, ttl_val: f32, dp_val: f32| {
        for i in 0..ttl_floats {
            let off = ttl_start + sid * ttl_floats * 4 + i * 4;
            buf[off..off + 4].copy_from_slice(&ttl_val.to_le_bytes());
        }
        for i in 0..dp_floats {
            let off = dp_start + sid * dp_floats * 4 + i * 4;
            buf[off..off + 4].copy_from_slice(&dp_val.to_le_bytes());
        }
    };
    write_spk(&mut raw, 0, 2.0, 10.0); // supertonic:f1
    write_spk(&mut raw, 6, 6.0, 20.0); // supertonic:m2

    fs::write(dir.path().join("voice.bin"), &raw).unwrap();

    let blends = vec![CustomVoiceBlend {
        id: "supertonic_blend:calm_host".to_string(),
        name: "Calm Host".to_string(),
        family: MODEL_SUPERTONIC.to_string(),
        voice_a: "supertonic:f1".to_string(),
        voice_b: "supertonic:m2".to_string(),
        weight_b: 0.25,
        gender: String::new(),
        pitch: 0.0,
    }];

    let prep = prepare_family_blends(MODEL_SUPERTONIC, dir.path(), &blends, None)
        .unwrap()
        .unwrap();
    assert_eq!(prep.base_speakers, 10);
    assert_eq!(prep.total_speakers, 11);
    assert_eq!(
        prep.speaker_map.get("supertonic_blend:calm_host"),
        Some(&10)
    );

    let out_bytes = fs::read(&prep.blended_voices_path).unwrap();
    let (out_dims, out_ttl, out_dp) = parse_supertonic_voice_header(&out_bytes).unwrap();
    assert_eq!(out_dims[0], 11);
    assert_eq!(out_dims[3], 11);
    assert_eq!(out_ttl, ttl_floats);
    assert_eq!(out_dp, dp_floats);

    let out_ttl_start = 48;
    let out_dp_start = 48 + 11 * ttl_floats * 4;
    let got_ttl = f32::from_le_bytes(
        out_bytes[out_ttl_start + 10 * ttl_floats * 4..out_ttl_start + 10 * ttl_floats * 4 + 4]
            .try_into()
            .unwrap(),
    );
    let got_dp = f32::from_le_bytes(
        out_bytes[out_dp_start + 10 * dp_floats * 4..out_dp_start + 10 * dp_floats * 4 + 4]
            .try_into()
            .unwrap(),
    );
    assert!((got_ttl - 3.0).abs() <= 1e-5);
    assert!((got_dp - 12.5).abs() <= 1e-5);

    assert!(
        prepare_family_blends(MODEL_SUPERTONIC, dir.path(), &[], None)
            .unwrap()
            .is_none()
    );
    assert!(!dir.path().join(SUPERTONIC_BLENDED_VOICE_NAME).exists());
    assert!(!dir.path().join(BLENDS_MANIFEST_FILE_NAME).exists());
    assert!(dir.path().join("voice.bin").exists());
}

#[test]
fn custom_blend_registry_catalog_and_usage_audit() {
    let _lock = BLEND_TEST_MUTEX.blocking_lock();
    let _guard = CustomBlendGuard;

    let blends = vec![
        CustomVoiceBlend {
            id: "kokoro_blend:warm_host".to_string(),
            name: "Warm Host".to_string(),
            family: MODEL_KOKORO.to_string(),
            voice_a: "af_bella".to_string(),
            voice_b: "am_adam".to_string(),
            weight_b: 0.3,
            gender: "f".to_string(),
            pitch: 0.0,
        },
        CustomVoiceBlend {
            id: "supertonic_blend:deep_calm".to_string(),
            name: "Deep Calm".to_string(),
            family: MODEL_SUPERTONIC.to_string(),
            voice_a: "supertonic:f1".to_string(),
            voice_b: "supertonic:m2".to_string(),
            weight_b: 0.7,
            gender: "m".to_string(),
            pitch: 0.0,
        },
    ];
    set_custom_voice_blends(&blends);

    assert_eq!(voice_family("kokoro_blend:warm_host"), MODEL_KOKORO);
    assert_eq!(voice_family("supertonic_blend:deep_calm"), MODEL_SUPERTONIC);

    let lbl = voice_display_name("kokoro_blend:warm_host");
    assert_eq!(lbl, "Warm Host — Blended Kokoro (kokoro_blend:warm_host)");
    assert_eq!(voice_id_from_label(&lbl), "kokoro_blend:warm_host");

    let ids = voice_ids_for_models(&[MODEL_KOKORO, MODEL_KOKORO_INTL]);
    let count = ids
        .iter()
        .filter(|id| *id == "kokoro_blend:warm_host")
        .count();
    assert_eq!(count, 1);
    assert!(!ids.iter().any(|id| id == "supertonic_blend:deep_calm"));

    assert_eq!(
        make_custom_blend_id(MODEL_KOKORO, "Warm Host", &blends),
        "kokoro_blend:warm_host_2"
    );

    let mut cfg = default_config();
    cfg.tts.enabled_models = vec![MODEL_KOKORO.to_string(), MODEL_SUPERTONIC.to_string()];
    cfg.tts.custom_blends = blends;
    cfg.global_chat_rules.default_voice = "kokoro_blend:warm_host".to_string();
    cfg.viewers.insert(
        "twitch:alice".to_string(),
        ViewerConfig {
            platform: "twitch".to_string(),
            user_id: "alice".to_string(),
            voice: "kokoro_blend:warm_host".to_string(),
            ..Default::default()
        },
    );
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.to_string();
        tw.overrides.default_voice = "kokoro_blend:warm_host".to_string();
        tw.notifications.entry("sub".to_string()).or_default().voice =
            "kokoro_blend:warm_host".to_string();
    }
    cfg.voice_detection.response_voice_id = "kokoro_blend:warm_host".to_string();
    cfg.bot.actions = vec![BotActionDef {
        id: "act-1".to_string(),
        name: "Greet".to_string(),
        sub_actions: vec![BotSubActionDef {
            id: "if-1".to_string(),
            kind: "if_else".to_string(),
            then_sub_actions: vec![BotSubActionDef {
                id: "sa-tts".to_string(),
                kind: "speak_tts".to_string(),
                voice_id: "kokoro_blend:warm_host".to_string(),
                speed: 1.1,
                ..Default::default()
            }],
            ..Default::default()
        }],
        ..Default::default()
    }];

    let usages = find_specific_voice_usages(&cfg, "kokoro_blend:warm_host");
    assert_eq!(usages.len(), 6, "got: {usages:?}");

    let reps: Vec<VoiceReplacement> = usages
        .iter()
        .map(|u| {
            if u.kind == USAGE_KIND_GLOBAL {
                VoiceReplacement {
                    voice_id: "af_bella".to_string(),
                    speed: 1.0,
                }
            } else {
                VoiceReplacement {
                    voice_id: String::new(),
                    speed: 0.0,
                }
            }
        })
        .collect();
    apply_voice_usage_replacements(&mut cfg, &usages, &reps);

    assert_eq!(cfg.global_chat_rules.default_voice, "af_bella");
    assert!(!cfg.viewers.contains_key("twitch:alice"));
    assert_eq!(
        cfg.platforms["twitch"].overrides.voice_override_mode,
        OVERRIDE_MODE_GLOBAL
    );
    assert!(cfg.platforms["twitch"].notifications["sub"]
        .voice
        .is_empty());
    assert!(cfg.voice_detection.response_voice_id.is_empty());
    assert!(cfg.bot.actions[0].sub_actions[0].then_sub_actions[0]
        .voice_id
        .is_empty());
    assert!(find_specific_voice_usages(&cfg, "kokoro_blend:warm_host").is_empty());
    assert!(voice_ids_for_models(&[MODEL_SUPERTONIC])
        .iter()
        .any(|id| id == "supertonic_blend:deep_calm"));
}
