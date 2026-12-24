use std::collections::HashMap;

use tc_config::{Config, ViewerConfig};
use tc_tts::{
    effective_auto_blends, set_auto_voice_blends, set_custom_voice_blends, voice_ids_for_models,
    MODEL_KOKORO, MODEL_KOKORO_INTL, MODEL_SUPERTONIC,
};

use crate::event::{Event, EventKind};
use crate::gender::{
    classify_voice_gender, deduplicate_chatter_voice_pool, filter_permitted_voices,
    select_smart_chatter_voice, VoiceGender, UNKNOWN_GENDER_BALANCED,
};
use crate::router::Router;
use crate::tests_gender::BLEND_TEST_LOCK;
use crate::voice_tracker::{ChatterVoiceSelectOptions, ChatterVoiceTracker};

struct BlendGuard;
impl Drop for BlendGuard {
    fn drop(&mut self) {
        set_auto_voice_blends(&[]);
        set_custom_voice_blends(&[]);
    }
}

#[test]
fn deduplicate_chatter_voice_pool_af_and_af_heart() {
    let both = deduplicate_chatter_voice_pool(&["af", "af_heart", "af_bella", "kokoro:af_bella"]);
    assert_eq!(both, vec!["af_heart", "af_bella"]);

    let without_heart = deduplicate_chatter_voice_pool(&["af", "af_bella"]);
    assert_eq!(without_heart, vec!["af", "af_bella"]);
}

#[test]
fn chatter_voice_tracker_collision_avoidance() {
    let pool = filter_permitted_voices(
        &voice_ids_for_models(&[MODEL_KOKORO, MODEL_KOKORO_INTL, MODEL_SUPERTONIC]),
        &["af_nicole"],
    );
    let pool_refs: Vec<&str> = pool.iter().map(String::as_str).collect();

    let tracker = ChatterVoiceTracker::new();
    let expected_home = select_smart_chatter_voice(
        "twitch",
        "huntershinobu",
        "huntershinobu",
        &pool_refs,
        "af_heart",
        true,
        UNKNOWN_GENDER_BALANCED,
        None,
    );

    let mut collider = String::new();
    for i in 0..500 {
        let cand = format!("chatter_collide_{i}");
        if select_smart_chatter_voice(
            "twitch",
            &cand,
            &cand,
            &pool_refs,
            "af_heart",
            true,
            UNKNOWN_GENDER_BALANCED,
            None,
        ) == expected_home
        {
            collider = cand;
            break;
        }
    }
    assert!(!collider.is_empty(), "failed to find colliding handle");

    let v1 = tracker.select(&ChatterVoiceSelectOptions {
        platform: "twitch",
        user_name: "huntershinobu",
        display_name: "huntershinobu",
        available_voices: &pool_refs,
        default_voice: "af_heart",
        smart_gender: true,
        unknown_policy: UNKNOWN_GENDER_BALANCED,
        pronouns: None,
        reserved_voices: &[],
        commit: true,
    });
    let v2 = tracker.select(&ChatterVoiceSelectOptions {
        platform: "twitch",
        user_name: &collider,
        display_name: &collider,
        available_voices: &pool_refs,
        default_voice: "af_heart",
        smart_gender: true,
        unknown_policy: UNKNOWN_GENDER_BALANCED,
        pronouns: None,
        reserved_voices: &[],
        commit: true,
    });

    assert_eq!(v1, expected_home);
    assert_ne!(v2, v1);
    assert_eq!(classify_voice_gender(&v2), VoiceGender::Feminine);

    let v1_again = tracker.select(&ChatterVoiceSelectOptions {
        platform: "twitch",
        user_name: "huntershinobu",
        display_name: "huntershinobu",
        available_voices: &pool_refs,
        default_voice: "af_heart",
        smart_gender: true,
        unknown_policy: UNKNOWN_GENDER_BALANCED,
        pronouns: None,
        reserved_voices: &[],
        commit: true,
    });
    let v2_again = tracker.select(&ChatterVoiceSelectOptions {
        platform: "twitch",
        user_name: &collider,
        display_name: &collider,
        available_voices: &pool_refs,
        default_voice: "af_heart",
        smart_gender: true,
        unknown_policy: UNKNOWN_GENDER_BALANCED,
        pronouns: None,
        reserved_voices: &[],
        commit: true,
    });
    assert_eq!(v1_again, v1);
    assert_eq!(v2_again, v2);
}

#[test]
fn chatter_voice_tracker_avoid_reserved_and_saturation() {
    let small_fem_pool = [
        "supertonic:f1",
        "supertonic:f2",
        "supertonic:f3",
        "supertonic:f4",
        "supertonic:f5",
    ];
    let tracker = ChatterVoiceTracker::new();

    let mut target_user = String::new();
    for i in 0..200 {
        let cand = format!("lady_user_{i}");
        if select_smart_chatter_voice(
            "twitch",
            &cand,
            &cand,
            &small_fem_pool,
            "supertonic:f1",
            true,
            UNKNOWN_GENDER_BALANCED,
            None,
        ) == "supertonic:f1"
        {
            target_user = cand;
            break;
        }
    }
    assert!(!target_user.is_empty());

    let got = tracker.select(&ChatterVoiceSelectOptions {
        platform: "twitch",
        user_name: &target_user,
        display_name: &target_user,
        available_voices: &small_fem_pool,
        default_voice: "supertonic:f1",
        smart_gender: true,
        unknown_policy: UNKNOWN_GENDER_BALANCED,
        pronouns: None,
        reserved_voices: &["supertonic:f1"],
        commit: true,
    });
    assert_ne!(got, "supertonic:f1");

    let mut counts: HashMap<String, usize> = HashMap::new();
    *counts.entry(got).or_insert(0) += 1;
    for i in 0..7 {
        let u = format!("lady_crowd_{i}");
        let v = tracker.select(&ChatterVoiceSelectOptions {
            platform: "twitch",
            user_name: &u,
            display_name: &u,
            available_voices: &small_fem_pool,
            default_voice: "supertonic:f1",
            smart_gender: true,
            unknown_policy: UNKNOWN_GENDER_BALANCED,
            pronouns: None,
            reserved_voices: &["supertonic:f1"],
            commit: true,
        });
        *counts.entry(v).or_insert(0) += 1;
    }
    for (v, c) in &counts {
        assert!(*c <= 2, "voice {v} assigned {c} times: {counts:?}");
    }
    assert_eq!(counts.len(), 5, "expected all 5 voices used: {counts:?}");
}

#[test]
fn router_commit_deferral_reset_and_auto_blends() {
    let _lock = BLEND_TEST_LOCK.lock();
    let _guard = BlendGuard;

    let mut cfg = Config::default();
    cfg.tts.enabled_models = vec![MODEL_SUPERTONIC.into()];
    cfg.global_chat_rules.hash_chatter_voices = true;
    cfg.global_chat_rules.smart_gender_voices = true;
    cfg.global_chat_rules.auto_blend_count = 10;
    cfg.global_chat_rules.avoid_reserved_chatter_voices = true;
    cfg.global_chat_rules.default_voice = "supertonic:f1".into();
    cfg.viewers.insert(
        "twitch:regular".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "regular".into(),
            voice: "supertonic:m1".into(),
            ..Default::default()
        },
    );

    let auto_blends = effective_auto_blends(
        &cfg.tts.effective_enabled_models(),
        &[] as &[&str],
        true,
        cfg.global_chat_rules.auto_blend_count,
    );
    set_auto_voice_blends(&auto_blends);

    let r = Router::new();
    let ev_a = Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "huntershinobu".into(),
        display_name: "huntershinobu".into(),
        text: "hello".into(),
        ..Default::default()
    };
    let ev_b = Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "theaestheticlyaesthetic".into(),
        display_name: "TheAestheticlyAesthetic".into(),
        text: "hey".into(),
        ..Default::default()
    };

    let res_preview = r.resolve_with_options(Some(&ev_a), Some(&cfg), false);
    assert!(!res_preview.voice_id.is_empty());
    r.record_chatter_voice(Some(&ev_a), &res_preview.voice_id);

    let res_b = r.resolve_with_options(Some(&ev_b), Some(&cfg), false);
    r.record_chatter_voice(Some(&ev_b), &res_b.voice_id);

    assert_ne!(res_preview.voice_id, "supertonic:f1");
    assert_ne!(res_b.voice_id, "supertonic:f1");
    assert_ne!(res_preview.voice_id, res_b.voice_id);

    r.reset_speaker();
    let res_b_after_mute = r.resolve_with_options(Some(&ev_b), Some(&cfg), false);
    assert_eq!(res_b_after_mute.voice_id, res_b.voice_id);

    r.reset_chatter_voices();
    let res_a_clear = r.resolve_with_options(Some(&ev_a), Some(&cfg), false);
    assert_eq!(res_a_clear.voice_id, res_preview.voice_id);
}
