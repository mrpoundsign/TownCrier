use std::sync::atomic::{AtomicI32, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use axum::extract::Path;
use axum::http::StatusCode;
use axum::response::IntoResponse;
use axum::routing::get;
use axum::Router;
use once_cell::sync::Lazy;
use parking_lot::Mutex;
use tc_config::{Config, CustomVoiceBlend, OVERRIDE_MODE_OFF};
use tc_tts::{
    auto_voice_ids_for_models, set_auto_voice_blends, set_custom_voice_blends,
    voice_ids_for_models, MODEL_SUPERTONIC,
};

use crate::event::{Event, EventKind};
use crate::gender::{
    classify_voice_gender, filter_permitted_voices, infer_username_gender,
    select_smart_chatter_voice, VoiceGender, UNKNOWN_GENDER_BALANCED, UNKNOWN_GENDER_DEFAULT_VOICE,
    UNKNOWN_GENDER_PREFER_NEUTRAL,
};
use crate::pronouns::PronounCache;
use crate::router::Router as SpeechRouter;

pub(crate) static BLEND_TEST_LOCK: Lazy<Mutex<()>> = Lazy::new(|| Mutex::new(()));

struct BlendGuard;
impl Drop for BlendGuard {
    fn drop(&mut self) {
        set_auto_voice_blends(&[]);
        set_custom_voice_blends(&[]);
    }
}

#[test]
fn classify_voice_gender_cases() {
    let cases = [
        ("supertonic:f1", VoiceGender::Feminine),
        ("supertonic:f5", VoiceGender::Feminine),
        ("supertonic:m1", VoiceGender::Masculine),
        ("supertonic:m5", VoiceGender::Masculine),
        ("af", VoiceGender::Feminine),
        ("af_bella", VoiceGender::Feminine),
        ("bf_emma", VoiceGender::Feminine),
        ("am_adam", VoiceGender::Masculine),
        ("bm_george", VoiceGender::Masculine),
        ("kokoro_intl:ef_dora", VoiceGender::Feminine),
        ("kokoro_intl:zm_yunxi", VoiceGender::Masculine),
        ("kitten_mini:f2", VoiceGender::Feminine),
        ("kitten_mini:m3", VoiceGender::Masculine),
        ("kitten_nano:f4", VoiceGender::Feminine),
        ("kitten_nano:m1", VoiceGender::Masculine),
        ("piper:spk_0", VoiceGender::Feminine),
        ("piper:spk_1", VoiceGender::Masculine),
        ("piper:spk_10", VoiceGender::Feminine),
        ("piper:spk_20", VoiceGender::Masculine),
        ("Bella — US Female (af_bella)", VoiceGender::Feminine),
        ("Adam — US Male (am_adam)", VoiceGender::Masculine),
    ];
    for (voice_id, want) in cases {
        assert_eq!(
            classify_voice_gender(voice_id),
            want,
            "voice_id={voice_id:?}"
        );
    }
}

#[test]
fn tokenize_and_infer_username_gender() {
    let cases = [
        ("MrPoundSign", "mrpoundsign", VoiceGender::Masculine),
        ("QueenSarahTV", "queensarahtv", VoiceGender::Feminine),
        (
            "xX_DarkLord99_Xx",
            "xx_darklord99_xx",
            VoiceGender::Masculine,
        ),
        ("LadyEmilia", "lady_emilia", VoiceGender::Feminine),
        ("sarahgaming", "sarahgaming", VoiceGender::Feminine),
        ("michaelplays", "michaelplays", VoiceGender::Masculine),
        ("RealJessica", "realjessica", VoiceGender::Feminine),
        ("TheBeardedBoi", "thebeardedboi", VoiceGender::Masculine),
        ("CatGirlMia", "catgirlmia", VoiceGender::Feminine),
        ("MoCoMade", "mocomade", VoiceGender::Unknown),
        ("PixelShader42", "pixelshader42", VoiceGender::Unknown),
    ];
    for (display, user, want) in cases {
        assert_eq!(
            infer_username_gender(display, user),
            want,
            "display={display:?} user={user:?}"
        );
    }
}

#[test]
fn pronoun_cache_memory_disk_and_http() {
    let rt = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .expect("tokio runtime");

    let hits = Arc::new(AtomicI32::new(0));
    let hits_handler = Arc::clone(&hits);

    let (base_url, server_handle) = rt.block_on(async move {
        let app = Router::new().route(
            "/{login}",
            get(move |Path(login): Path<String>| {
                let hits_inner = Arc::clone(&hits_handler);
                async move {
                    hits_inner.fetch_add(1, Ordering::SeqCst);
                    match login.as_str() {
                        "alice_streams" => (
                            StatusCode::OK,
                            [(axum::http::header::CONTENT_TYPE, "application/json")],
                            r#"[{"id":"1","login":"alice_streams","pronoun_id":"sheher"}]"#,
                        )
                            .into_response(),
                        "bob_ttv" => (
                            StatusCode::OK,
                            [(axum::http::header::CONTENT_TYPE, "application/json")],
                            r#"{"pronoun_id":"hehim","alt_pronoun_id":"theythem"}"#,
                        )
                            .into_response(),
                        "nb_coder" => (
                            StatusCode::OK,
                            [(axum::http::header::CONTENT_TYPE, "application/json")],
                            r#"[{"id":"3","login":"nb_coder","pronoun_id":"theythem"}]"#,
                        )
                            .into_response(),
                        _ => StatusCode::NOT_FOUND.into_response(),
                    }
                }
            }),
        );
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
            .await
            .expect("bind");
        let addr = listener.local_addr().expect("local_addr");
        let handle = tokio::spawn(async move {
            let _ = axum::serve(listener, app).await;
        });
        (format!("http://{addr}"), handle)
    });

    // Keep the axum server ticking on a background thread while the sync PronounCache test runs.
    let (shutdown_tx, shutdown_rx) = std::sync::mpsc::channel::<()>();
    let server_thread = std::thread::spawn(move || {
        rt.block_on(async move {
            while shutdown_rx.try_recv().is_err() {
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
            server_handle.abort();
        });
    });

    let dir = tempfile::tempdir().expect("tempdir");
    let cache_path = dir.path().join("pronouns.json");

    let pc = PronounCache::new();
    pc.set_http_client(Some(reqwest::Client::new()), &base_url);
    pc.set_disk_cache_path(&cache_path);

    let (g, ok) = pc.lookup_gender("twitch", "alice_streams");
    assert!(
        !ok && g == VoiceGender::Unknown,
        "expected initial cache miss"
    );

    let deadline = Instant::now() + Duration::from_secs(3);
    while Instant::now() < deadline {
        if let (VoiceGender::Feminine, true) = pc.lookup_gender("twitch", "alice_streams") {
            break;
        }
        std::thread::sleep(Duration::from_millis(15));
    }

    let (g, ok) = pc.lookup_gender("twitch", "alice_streams");
    assert!(ok && g == VoiceGender::Feminine, "got ({g:?}, {ok})");
    assert_eq!(hits.load(Ordering::SeqCst), 1);

    let _ = pc.lookup_gender("twitch", "alice_streams");
    assert_eq!(hits.load(Ordering::SeqCst), 1);

    let pc2 = PronounCache::new();
    pc2.set_disk_cache_path(&cache_path);
    let (g2, ok2) = pc2.lookup_gender("twitch", "alice_streams");
    assert!(ok2 && g2 == VoiceGender::Feminine, "got ({g2:?}, {ok2})");

    let _ = shutdown_tx.send(());
    let _ = server_thread.join();
}

#[test]
fn select_smart_chatter_voice_cases() {
    let voices = [
        "supertonic:f1",
        "supertonic:f2",
        "supertonic:f3",
        "supertonic:f4",
        "supertonic:f5",
        "supertonic:m1",
        "supertonic:m2",
        "supertonic:m3",
        "supertonic:m4",
        "supertonic:m5",
    ];
    let pc = PronounCache::new();
    pc.set("pronoun_fem_user", "sheher");
    pc.set("pronoun_masc_user", "hehim");

    let v_fem = select_smart_chatter_voice(
        "twitch",
        "pronoun_fem_user",
        "MysteryUser1",
        &voices,
        "supertonic:f1",
        true,
        UNKNOWN_GENDER_BALANCED,
        Some(&pc),
    );
    assert_eq!(classify_voice_gender(&v_fem), VoiceGender::Feminine);

    let v_masc = select_smart_chatter_voice(
        "twitch",
        "pronoun_masc_user",
        "MysteryUser2",
        &voices,
        "supertonic:f1",
        true,
        UNKNOWN_GENDER_BALANCED,
        Some(&pc),
    );
    assert_eq!(classify_voice_gender(&v_masc), VoiceGender::Masculine);

    let v_name_masc = select_smart_chatter_voice(
        "twitch",
        "mrpoundsign",
        "MrPoundSign",
        &voices,
        "supertonic:f1",
        true,
        UNKNOWN_GENDER_BALANCED,
        Some(&pc),
    );
    assert_eq!(classify_voice_gender(&v_name_masc), VoiceGender::Masculine);

    let v_name_fem = select_smart_chatter_voice(
        "twitch",
        "queensarah",
        "QueenSarah",
        &voices,
        "supertonic:f1",
        true,
        UNKNOWN_GENDER_BALANCED,
        Some(&pc),
    );
    assert_eq!(classify_voice_gender(&v_name_fem), VoiceGender::Feminine);

    let v_def = select_smart_chatter_voice(
        "twitch",
        "mocomade",
        "MoCoMade",
        &voices,
        "supertonic:m4",
        true,
        UNKNOWN_GENDER_DEFAULT_VOICE,
        Some(&pc),
    );
    assert_eq!(v_def, "supertonic:m4");
}

#[test]
fn router_smart_gender_does_not_mutate_viewers() {
    let mut cfg = Config::default();
    cfg.global_chat_rules.hash_chatter_voices = true;
    cfg.global_chat_rules.smart_gender_voices = true;
    cfg.global_chat_rules.unknown_gender_policy = UNKNOWN_GENDER_BALANCED.into();

    let r = SpeechRouter::new();
    r.pronoun_cache().set("sarah_ttv", "sheher");

    let ev = Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "1001".into(),
        user_name: "sarah_ttv".into(),
        display_name: "Sarah_TTV".into(),
        text: "hello stream".into(),
        ..Default::default()
    };

    let res = r.resolve(Some(&ev), Some(&cfg));
    assert_eq!(classify_voice_gender(&res.voice_id), VoiceGender::Feminine);
    assert!(cfg.viewers.is_empty());
}

#[test]
fn filter_permitted_voices_cases() {
    let pool = [
        "supertonic:f1".to_string(),
        "supertonic:f2".to_string(),
        "supertonic:m1".to_string(),
        "af_bella".to_string(),
    ];
    let got = filter_permitted_voices(&pool, &["supertonic:f1", "kokoro:af_bella"]);
    assert_eq!(got, vec!["supertonic:f2", "supertonic:m1"]);

    let empty = filter_permitted_voices(&pool, &pool);
    assert!(empty.is_empty());
}

#[test]
fn router_permitted_voices_and_platform_overrides() {
    let mut cfg = Config::default();
    cfg.tts.enabled_models = vec!["supertonic".into()];
    cfg.global_chat_rules.default_voice = "supertonic:m5".into();
    cfg.global_chat_rules.hash_chatter_voices = true;
    cfg.global_chat_rules.smart_gender_voices = true;
    cfg.global_chat_rules.disabled_chatter_voices = vec![
        "supertonic:f1".into(),
        "supertonic:f2".into(),
        "supertonic:f4".into(),
        "supertonic:f5".into(),
        "supertonic:m1".into(),
        "supertonic:m3".into(),
        "supertonic:m4".into(),
        "supertonic:m5".into(),
    ];

    let r = SpeechRouter::new();
    let ev_fem = Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "2001".into(),
        user_name: "queensarah".into(),
        display_name: "QueenSarah".into(),
        text: "hi".into(),
        ..Default::default()
    };
    assert_eq!(
        r.resolve(Some(&ev_fem), Some(&cfg)).voice_id,
        "supertonic:f3"
    );

    let ev_masc = Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "2002".into(),
        user_name: "mrpoundsign".into(),
        display_name: "MrPoundSign".into(),
        text: "hello".into(),
        ..Default::default()
    };
    assert_eq!(
        r.resolve(Some(&ev_masc), Some(&cfg)).voice_id,
        "supertonic:m2"
    );

    if let Some(p) = cfg.platforms.get_mut("twitch") {
        p.overrides.hash_chatter_voices_mode = OVERRIDE_MODE_OFF.into();
    }
    assert_eq!(
        r.resolve(Some(&ev_fem), Some(&cfg)).voice_id,
        "supertonic:m5"
    );

    let ev_yt = Event {
        platform: "youtube".into(),
        kind: EventKind::Message,
        user_id: "2001".into(),
        user_name: "queensarah".into(),
        display_name: "QueenSarah".into(),
        text: "hi from youtube".into(),
        ..Default::default()
    };
    assert_eq!(
        r.resolve(Some(&ev_yt), Some(&cfg)).voice_id,
        "supertonic:f3"
    );
}

#[test]
fn classify_voice_gender_custom_blends() {
    let _lock = BLEND_TEST_LOCK.lock();
    let _guard = BlendGuard;

    set_custom_voice_blends(&[
        CustomVoiceBlend {
            id: "kokoro_blend:explicit_neutral".into(),
            name: "Explicit Neutral".into(),
            family: tc_tts::MODEL_KOKORO.into(),
            voice_a: "af_bella".into(),
            voice_b: "am_adam".into(),
            weight_b: 0.5,
            gender: "n".into(),
            pitch: 0.0,
        },
        CustomVoiceBlend {
            id: "kokoro_blend:auto_fem".into(),
            name: "Auto Fem".into(),
            family: tc_tts::MODEL_KOKORO.into(),
            voice_a: "af_bella".into(),
            voice_b: "am_adam".into(),
            weight_b: 0.3,
            ..Default::default()
        },
        CustomVoiceBlend {
            id: "supertonic_blend:auto_masc".into(),
            name: "Auto Masc".into(),
            family: MODEL_SUPERTONIC.into(),
            voice_a: "supertonic:f1".into(),
            voice_b: "supertonic:m2".into(),
            weight_b: 0.75,
            ..Default::default()
        },
    ]);

    assert_eq!(
        classify_voice_gender("kokoro_blend:explicit_neutral"),
        VoiceGender::Neutral
    );
    assert_eq!(
        classify_voice_gender("kokoro_blend:auto_fem"),
        VoiceGender::Feminine
    );
    assert_eq!(
        classify_voice_gender("supertonic_blend:auto_masc"),
        VoiceGender::Masculine
    );
}

#[test]
fn neutral_voice_routing_and_prefer_neutral_policy() {
    let _lock = BLEND_TEST_LOCK.lock();
    let _guard = BlendGuard;

    set_auto_voice_blends(&[
        CustomVoiceBlend {
            id: "supertonic_blend:auto_n_01".into(),
            name: "Auto Blend — M1 × F1".into(),
            family: MODEL_SUPERTONIC.into(),
            voice_a: "supertonic:m1".into(),
            voice_b: "supertonic:f1".into(),
            weight_b: 0.50,
            gender: "n".into(),
            pitch: 0.0,
        },
        CustomVoiceBlend {
            id: "supertonic_blend:auto_n_02".into(),
            name: "Auto Blend — M2 × F2".into(),
            family: MODEL_SUPERTONIC.into(),
            voice_a: "supertonic:m2".into(),
            voice_b: "supertonic:f2".into(),
            weight_b: 0.50,
            gender: "n".into(),
            pitch: 0.0,
        },
    ]);

    let mut pool = voice_ids_for_models(&[MODEL_SUPERTONIC]);
    pool.extend(auto_voice_ids_for_models(&[MODEL_SUPERTONIC]));

    let pc = PronounCache::new();
    pc.set("they_user", "theythem");

    let v_they = select_smart_chatter_voice(
        "twitch",
        "they_user",
        "TheyUser",
        &pool,
        "supertonic:f1",
        true,
        UNKNOWN_GENDER_BALANCED,
        Some(&pc),
    );
    assert_eq!(classify_voice_gender(&v_they), VoiceGender::Neutral);

    let v_pref = select_smart_chatter_voice(
        "twitch",
        "mystery_user_1",
        "MysteryUser1",
        &pool,
        "supertonic:f1",
        true,
        UNKNOWN_GENDER_PREFER_NEUTRAL,
        Some(&pc),
    );
    assert_eq!(classify_voice_gender(&v_pref), VoiceGender::Neutral);

    let stock_only = voice_ids_for_models(&[MODEL_SUPERTONIC]);
    let v_fallback = select_smart_chatter_voice(
        "twitch",
        "mystery_user_1",
        "MysteryUser1",
        &stock_only,
        "supertonic:f1",
        true,
        UNKNOWN_GENDER_PREFER_NEUTRAL,
        Some(&pc),
    );
    assert!(!v_fallback.is_empty());
    assert_ne!(classify_voice_gender(&v_fallback), VoiceGender::Neutral);

    let mut fem = 0;
    let mut masc = 0;
    let mut neut = 0;
    for i in 0..30u8 {
        let u = format!("neutral_bal_{}", (b'a' + i) as char);
        match classify_voice_gender(&select_smart_chatter_voice(
            "twitch",
            &u,
            &u,
            &pool,
            "supertonic:f1",
            true,
            UNKNOWN_GENDER_BALANCED,
            None,
        )) {
            VoiceGender::Feminine => fem += 1,
            VoiceGender::Masculine => masc += 1,
            VoiceGender::Neutral => neut += 1,
            VoiceGender::Unknown => {}
        }
    }
    assert!(
        fem > 0 && masc > 0 && neut > 0,
        "expected balanced 3-way routing across F/M/N, got fem={fem} masc={masc} neut={neut}"
    );
}
