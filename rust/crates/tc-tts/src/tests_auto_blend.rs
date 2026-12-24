//! Ported from Go `pkg/tts/auto_blend_test.go`.
//!
//! Checklist of Go tests in `auto_blend_test.go`:
//! - [x] `TestGenerateAutoBlendsDeterminismAndBalance` -> `generate_auto_blends_determinism_and_balance`
//! - [x] `TestAutoBlendsHiddenFromManualPickersButResolvable` -> `auto_blends_hidden_from_manual_pickers_but_resolvable`
//! - [x] `TestEstimateAutoBlendFootprintAndModelCapability` -> `estimate_auto_blend_footprint_and_model_capability`

use std::collections::HashSet;

use tc_config::CustomVoiceBlend;

use crate::{
    all_engine_blends, all_voice_options, auto_voice_ids_for_models, base_voice_gender,
    canonical_blend_family, custom_voice_blend_by_id, effective_auto_blends,
    estimate_auto_blend_footprint, generate_auto_blends, has_blend_capable_model,
    is_auto_blend_voice_id, set_auto_voice_blends, set_custom_voice_blends,
    voice_display_labels_for_models, voice_display_name, voice_ids_for_models, MODEL_KITTEN_NANO,
    MODEL_KOKORO, MODEL_KOKORO_INTL, MODEL_PIPER, MODEL_SUPERTONIC,
};

/// Serializes tests that touch the process-global blend registries.
/// Sync tests use `.blocking_lock()`, async tests use `.lock().await`.
pub(crate) static BLEND_TEST_MUTEX: once_cell::sync::Lazy<tokio::sync::Mutex<()>> =
    once_cell::sync::Lazy::new(|| tokio::sync::Mutex::new(()));

struct BlendGuard;
impl Drop for BlendGuard {
    fn drop(&mut self) {
        set_auto_voice_blends(&[]);
        set_custom_voice_blends(&[]);
    }
}

#[test]
fn generate_auto_blends_determinism_and_balance() {
    let _lock = BLEND_TEST_MUTEX.blocking_lock();
    let _guard = BlendGuard;

    let empty = generate_auto_blends(&[MODEL_KOKORO], &[] as &[&str], 0);
    assert!(
        empty.is_empty(),
        "expected empty for count=0, got {}",
        empty.len()
    );

    let b1 = generate_auto_blends(
        &[MODEL_KOKORO, MODEL_KOKORO_INTL, MODEL_SUPERTONIC],
        &["af_nicole"],
        40,
    );
    let b2 = generate_auto_blends(
        &[MODEL_KOKORO, MODEL_KOKORO_INTL, MODEL_SUPERTONIC],
        &["af_nicole"],
        40,
    );
    assert_eq!(b1.len(), 40);
    assert_eq!(b1.len(), b2.len());

    let mut fem_count = 0;
    let mut masc_count = 0;
    let mut neut_count = 0;
    let mut kokoro_count = 0;
    let mut super_count = 0;
    let mut has_intl_base = false;
    let mut seen_ids = HashSet::new();

    for i in 0..b1.len() {
        assert_eq!(b1[i], b2[i], "non-deterministic blend at {i}");
        assert!(
            seen_ids.insert(b1[i].id.clone()),
            "duplicate auto-blend ID {}",
            b1[i].id
        );
        assert!(is_auto_blend_voice_id(&b1[i].id));
        assert_ne!(b1[i].voice_a, "af_nicole", "disabled voice leaked");
        assert_ne!(b1[i].voice_b, "af_nicole", "disabled voice leaked");
        assert_ne!(b1[i].voice_a, "af", "alias af should be skipped");
        assert_ne!(b1[i].voice_b, "af", "alias af should be skipped");

        if b1[i].voice_a.starts_with("kokoro_intl:") || b1[i].voice_b.starts_with("kokoro_intl:") {
            has_intl_base = true;
        }
        match b1[i].gender.as_str() {
            "f" => fem_count += 1,
            "m" => masc_count += 1,
            "n" => {
                neut_count += 1;
                assert!((b1[i].weight_b - 0.50).abs() <= 1e-6);
                assert_eq!(base_voice_gender(&b1[i].voice_a), "m");
                assert_eq!(base_voice_gender(&b1[i].voice_b), "f");
            }
            other => panic!("unexpected gender {other:?} in {:?}", b1[i]),
        }
        match canonical_blend_family(&b1[i].family) {
            MODEL_KOKORO => kokoro_count += 1,
            MODEL_SUPERTONIC => super_count += 1,
            _ => {}
        }
    }

    assert_eq!(
        (fem_count, masc_count, neut_count),
        (13, 14, 13),
        "expected 13F/14M/13N split for count=40"
    );
    assert!(kokoro_count > 0 && super_count > 0);
    assert!(has_intl_base);

    let tie_cases = [
        (10, 3, 4, 3),
        (20, 6, 7, 7),
        (30, 10, 10, 10),
        (100, 33, 34, 33),
    ];
    for (count, wf, wm, wn) in tie_cases {
        let got = generate_auto_blends(&[MODEL_KOKORO, MODEL_SUPERTONIC], &[] as &[&str], count);
        let f = got.iter().filter(|b| b.gender == "f").count();
        let m = got.iter().filter(|b| b.gender == "m").count();
        let n = got.iter().filter(|b| b.gender == "n").count();
        assert_eq!((f, m, n), (wf, wm, wn), "count={count}");
    }
}

#[test]
fn auto_blends_hidden_from_manual_pickers_but_resolvable() {
    let _lock = BLEND_TEST_MUTEX.blocking_lock();
    let _guard = BlendGuard;

    let manual = vec![CustomVoiceBlend {
        id: "supertonic_blend:host_custom".to_string(),
        name: "Host Custom".to_string(),
        family: MODEL_SUPERTONIC.to_string(),
        voice_a: "supertonic:f1".to_string(),
        voice_b: "supertonic:f2".to_string(),
        weight_b: 0.5,
        gender: "f".to_string(),
        pitch: 0.0,
    }];
    set_custom_voice_blends(&manual);

    let auto = effective_auto_blends(&[MODEL_SUPERTONIC], &[] as &[&str], true, 10);
    assert_eq!(auto.len(), 10);
    set_auto_voice_blends(&auto);

    let manual_ids = voice_ids_for_models(&[MODEL_SUPERTONIC]);
    assert!(manual_ids
        .iter()
        .any(|id| id == "supertonic_blend:host_custom"));
    assert!(manual_ids.iter().all(|id| !is_auto_blend_voice_id(id)));
    assert!(all_voice_options()
        .iter()
        .all(|opt| !is_auto_blend_voice_id(&opt.id)));
    assert!(voice_display_labels_for_models(&[MODEL_SUPERTONIC])
        .iter()
        .all(|lbl| !lbl.contains("supertonic_blend:auto_")));

    let auto_ids = auto_voice_ids_for_models(&[MODEL_SUPERTONIC]);
    assert_eq!(auto_ids.len(), 10);

    let all_engine = all_engine_blends();
    assert_eq!(all_engine.len(), 11);

    let resolved = custom_voice_blend_by_id(&auto[0].id).expect("resolve auto blend");
    assert_eq!(resolved.id, auto[0].id);
    assert!(voice_display_name(&auto[0].id).contains(&auto[0].id));

    assert!(effective_auto_blends(&[MODEL_SUPERTONIC], &[] as &[&str], false, 10).is_empty());
}

#[test]
fn estimate_auto_blend_footprint_and_model_capability() {
    assert!(has_blend_capable_model(&[MODEL_SUPERTONIC]));
    assert!(has_blend_capable_model(&[MODEL_KOKORO_INTL]));
    assert!(!has_blend_capable_model(&[MODEL_PIPER, MODEL_KITTEN_NANO]));

    let (cnt, ram, disk) = estimate_auto_blend_footprint(&[MODEL_SUPERTONIC], &[] as &[&str], 20);
    assert_eq!(cnt, 20);
    assert!((ram - 1.0).abs() <= 0.05, "ram={ram}");
    assert!((disk - 1.5).abs() <= 0.05, "disk={disk}");

    let (cnt0, ram0, disk0) = estimate_auto_blend_footprint(&[MODEL_PIPER], &[] as &[&str], 40);
    assert_eq!((cnt0, ram0, disk0), (0, 0.0, 0.0));
}
