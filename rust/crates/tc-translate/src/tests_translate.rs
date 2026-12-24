//! Ported from Go `pkg/translate/translate_test.go`.

use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::extract::Query;
use axum::http::{HeaderMap, StatusCode};
use axum::response::IntoResponse;
use axum::routing::{get, post};
use axum::{Json, Router};
use chrono::{DateTime, Utc};
use parking_lot::Mutex;
use tc_chat::EmoteSpan;
use tokio::net::TcpListener;

use crate::deepl::DeepLRequest;
use crate::libretranslate::LibreTranslateRequest;
use crate::ollama::{build_ollama_prompt_messages, default_ollama_few_shot};
use crate::{
    compute_backoff_duration, detect_code_switching, detect_source_lang, expand_ignore_phrase,
    is_mixed_taglish, load_ollama_prompt_config, should_translate, should_translate_with_options,
    split_sentences, DetectOptions, IgnoreMatcher, Service, TranslateOptions, ALL_PROVIDERS,
    MAX_EXPANDED_PHRASES_PER_PATTERN, PROVIDER_DEEPL, PROVIDER_GOOGLE, PROVIDER_LIBRETRANSLATE,
    PROVIDER_MYMEMORY, PROVIDER_OLLAMA, ROUTING_PRIORITY, ROUTING_ROUND_ROBIN,
};

async fn spawn_router(app: Router) -> (String, tokio::task::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("local_addr");
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (format!("http://{addr}"), handle)
}

#[test]
fn should_translate_cases() {
    struct Case {
        name: &'static str,
        text: &'static str,
        emotes: Vec<EmoteSpan>,
        target_lang: &'static str,
        min_conf: f64,
        want_trans: bool,
        want_iso: &'static str,
    }

    let cases = vec![
        Case {
            name: "english message when target is en",
            text: "That boss fight was super close!",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "short english phrase testing in english",
            text: "Testing in english",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "short gamer slang in english",
            text: "gg pog lul",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "emote-only message",
            text: "Kappa PogChamp",
            emotes: vec![
                EmoteSpan {
                    start: 0,
                    end: 5,
                    name: "Kappa".to_string(),
                    ..Default::default()
                },
                EmoteSpan {
                    start: 6,
                    end: 14,
                    name: "PogChamp".to_string(),
                    ..Default::default()
                },
            ],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "spanish sentence to english",
            text: "Hola amigos, este directo está increíble hoy!",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: true,
            want_iso: "es",
        },
        Case {
            name: "tagalog greeting to english",
            text: "Magandang gabi po sa inyong lahat!",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: true,
            want_iso: "tl",
        },
        Case {
            name: "japanese sentence to english",
            text: "あのボス戦めっちゃギリギリだった！",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: true,
            want_iso: "ja",
        },
        Case {
            name: "single character japanese kusa to english",
            text: "草",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: true,
            want_iso: "",
        },
        Case {
            name: "russian greeting to english",
            text: "Привет всем в чате!",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: true,
            want_iso: "ru",
        },
        Case {
            name: "japanese message when target is ja",
            text: "こんにちは、配信楽しみにしています",
            emotes: vec![],
            target_lang: "ja",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "english message when target is ja",
            text: "Hello everyone!",
            emotes: vec![],
            target_lang: "ja",
            min_conf: 0.65,
            want_trans: true,
            want_iso: "en",
        },
        Case {
            name: "false positive regression: ohhh lol I see",
            text: "ohhh lol I see",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "false positive regression: ahh I see",
            text: "ahh I see",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "false positive regression: I've been defaced!",
            text: "I've been defaced!",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "false positive regression: look at screen",
            text: "look at screen",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "false positive regression: lol dark",
            text: "lol dark",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "false positive regression: dang not a bambu",
            text: "dang not a bambu...",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
        Case {
            name: "false positive regression: dammit lol",
            text: "dammit lol",
            emotes: vec![],
            target_lang: "en",
            min_conf: 0.65,
            want_trans: false,
            want_iso: "",
        },
    ];

    for tc in cases {
        let (got_trans, got_iso, _) =
            should_translate(tc.text, &tc.emotes, tc.target_lang, tc.min_conf);
        assert_eq!(
            got_trans, tc.want_trans,
            "case {}: should_translate({:?}, target={:?}) = {} (iso={:?}), want {}",
            tc.name, tc.text, tc.target_lang, got_trans, got_iso, tc.want_trans
        );
        if tc.want_trans && !tc.want_iso.is_empty() {
            assert_eq!(
                got_iso, tc.want_iso,
                "case {}: should_translate({:?}) iso = {:?}, want {:?}",
                tc.name, tc.text, got_iso, tc.want_iso
            );
        }
    }

    assert_eq!(detect_source_lang("Testing in english", "en"), "en");
}

#[tokio::test]
async fn mymemory_google_cloud_deepl_and_cache() {
    let mm_hits = Arc::new(AtomicI32::new(0));
    let cloud_hits = Arc::new(AtomicI32::new(0));
    let deepl_hits = Arc::new(AtomicI32::new(0));

    let mm_h = Arc::clone(&mm_hits);
    let cl_h = Arc::clone(&cloud_hits);
    let dl_h = Arc::clone(&deepl_hits);

    let app = Router::new()
        .route(
            "/mymemory",
            get(move |Query(params): Query<HashMap<String, String>>| {
                let mm_h = Arc::clone(&mm_h);
                async move {
                    mm_h.fetch_add(1, Ordering::SeqCst);
                    if params.get("langpair").map(String::as_str) != Some("es|en") {
                        return (StatusCode::BAD_REQUEST, "unexpected langpair").into_response();
                    }
                    if params.get("de").map(String::as_str) != Some("streamer@example.com") {
                        return (StatusCode::BAD_REQUEST, "unexpected email").into_response();
                    }
                    Json(serde_json::json!({
                        "responseData": {"translatedText": "Hello friends!", "match": 1.0},
                        "quotaFinished": false,
                        "responseStatus": 200
                    }))
                    .into_response()
                }
            }),
        )
        .route(
            "/cloud",
            post(move |headers: HeaderMap| {
                let cl_h = Arc::clone(&cl_h);
                async move {
                    cl_h.fetch_add(1, Ordering::SeqCst);
                    if headers.get("x-goog-api-key").and_then(|v| v.to_str().ok())
                        != Some("test-cloud-key")
                    {
                        return (StatusCode::UNAUTHORIZED, "missing key").into_response();
                    }
                    Json(serde_json::json!({
                        "data": {"translations": [{"translatedText": "That boss fight was super close!", "detectedSourceLanguage": "ja"}]}
                    }))
                    .into_response()
                }
            }),
        )
        .route(
            "/deepl",
            post(move |headers: HeaderMap| {
                let dl_h = Arc::clone(&dl_h);
                async move {
                    dl_h.fetch_add(1, Ordering::SeqCst);
                    if headers.get("authorization").and_then(|v| v.to_str().ok())
                        != Some("DeepL-Auth-Key test-deepl-key:fx")
                    {
                        return (StatusCode::UNAUTHORIZED, "missing deepl auth").into_response();
                    }
                    Json(serde_json::json!({
                        "translations": [{"detected_source_language": "TL", "text": "Good evening to all of you!"}]
                    }))
                    .into_response()
                }
            }),
        );

    let (url, handle) = spawn_router(app).await;
    let svc = Service::new();
    svc.set_cloud_endpoints(
        &format!("{url}/mymemory"),
        &format!("{url}/cloud"),
        &format!("{url}/deepl"),
    );

    // 1. MyMemory Free mode (auto-detects source lang via detect_source_lang)
    let res1 = svc
        .translate(
            "¡Hola amigos!",
            TranslateOptions {
                provider: PROVIDER_MYMEMORY.to_string(),
                target_lang: "en".to_string(),
                contact_email: "streamer@example.com".to_string(),
                ..Default::default()
            },
        )
        .await
        .expect("MyMemory translate");
    assert_eq!(res1.translated_text, "Hello friends!");
    assert_eq!(res1.source_lang, "es");

    // Second call with same input hits LRU cache
    let res2 = svc
        .translate(
            "¡Hola amigos!",
            TranslateOptions {
                provider: PROVIDER_MYMEMORY.to_string(),
                target_lang: "en".to_string(),
                contact_email: "streamer@example.com".to_string(),
                ..Default::default()
            },
        )
        .await
        .expect("cached MyMemory translate");
    assert_eq!(res2.translated_text, "Hello friends!");
    assert!(res2.cached);
    assert_eq!(mm_hits.load(Ordering::SeqCst), 1);

    // 2. Google Cloud v2 requires API key
    assert!(
        svc.translate(
            "あのボス戦めっちゃギリギリだった！",
            TranslateOptions {
                provider: PROVIDER_GOOGLE.to_string(),
                target_lang: "en".to_string(),
                ..Default::default()
            },
        )
        .await
        .is_err(),
        "expected error when calling Google Cloud v2 without API key"
    );

    let res_cloud = svc
        .translate(
            "あのボス戦めっちゃギリギリだった！",
            TranslateOptions {
                provider: PROVIDER_GOOGLE.to_string(),
                target_lang: "en".to_string(),
                api_key: "test-cloud-key".to_string(),
                ..Default::default()
            },
        )
        .await
        .expect("Cloud v2 translate");
    assert_eq!(
        res_cloud.translated_text,
        "That boss fight was super close!"
    );
    assert_eq!(res_cloud.source_lang, "ja");
    assert_eq!(cloud_hits.load(Ordering::SeqCst), 1);

    // 3. DeepL API Free/Pro mode
    let res_deepl = svc
        .translate(
            "Magandang gabi po sa inyong lahat!",
            TranslateOptions {
                provider: PROVIDER_DEEPL.to_string(),
                target_lang: "en".to_string(),
                api_key: "test-deepl-key:fx".to_string(),
                ..Default::default()
            },
        )
        .await
        .expect("DeepL translate");
    assert_eq!(res_deepl.translated_text, "Good evening to all of you!");
    assert_eq!(res_deepl.source_lang, "tl");
    assert_eq!(deepl_hits.load(Ordering::SeqCst), 1);

    handle.abort();
}

#[tokio::test]
async fn libretranslate_and_ollama_providers() {
    let app = Router::new()
        .route(
            "/translate",
            post(|Json(req): Json<LibreTranslateRequest>| async move {
                if req.api_key != "lt-secret" {
                    return (
                        StatusCode::FORBIDDEN,
                        Json(serde_json::json!({"error": "invalid api key"})),
                    )
                        .into_response();
                }
                Json(serde_json::json!({
                    "translatedText": "Good game everyone",
                    "detectedLanguage": {"language": "pt", "confidence": 0.95}
                }))
                .into_response()
            }),
        )
        .route(
            "/v1/chat/completions",
            post(|headers: HeaderMap| async move {
                if headers.get("authorization").and_then(|v| v.to_str().ok())
                    != Some("Bearer ollama-secret")
                {
                    return (StatusCode::UNAUTHORIZED, "unauthorized").into_response();
                }
                Json(serde_json::json!({
                    "choices": [{"message": {"role": "assistant", "content": "\"LOL that was hilarious\""}}]
                }))
                .into_response()
            }),
        );

    let (url, handle) = spawn_router(app).await;
    let svc = Service::new();

    let res_lt = svc
        .translate(
            "Bom jogo pessoal",
            TranslateOptions {
                provider: PROVIDER_LIBRETRANSLATE.to_string(),
                target_lang: "en".to_string(),
                endpoint_url: url.clone(),
                api_key: "lt-secret".to_string(),
                ..Default::default()
            },
        )
        .await
        .expect("LibreTranslate");
    assert_eq!(res_lt.translated_text, "Good game everyone");
    assert_eq!(res_lt.source_lang, "pt");

    let res_llm = svc
        .translate(
            "草めっちゃ笑った",
            TranslateOptions {
                provider: PROVIDER_OLLAMA.to_string(),
                target_lang: "en".to_string(),
                source_lang: "ja".to_string(),
                endpoint_url: url,
                model: "qwen2.5:3b".to_string(),
                api_key: "ollama-secret".to_string(),
                ..Default::default()
            },
        )
        .await
        .expect("Ollama translate");
    assert_eq!(res_llm.translated_text, "LOL that was hilarious");
    assert_eq!(res_llm.source_lang, "ja");

    let skip_app = Router::new().route(
        "/v1/chat/completions",
        post(|| async {
            Json(serde_json::json!({
                "choices": [{"message": {"role": "assistant", "content": "SKIP"}}]
            }))
        }),
    );
    let (skip_url, skip_handle) = spawn_router(skip_app).await;

    let res_skip = svc
        .translate(
            "Bom jogo pessoal",
            TranslateOptions {
                provider: PROVIDER_OLLAMA.to_string(),
                target_lang: "en".to_string(),
                source_lang: "pt".to_string(),
                endpoint_url: skip_url,
                model: "translategemma:4b".to_string(),
                ..Default::default()
            },
        )
        .await
        .expect("Ollama SKIP");
    assert_eq!(res_skip.translated_text, "");
    assert_eq!(res_skip.source_lang, "en");

    handle.abort();
    skip_handle.abort();
}

#[tokio::test]
async fn universal_target_language_short_circuit() {
    let total_hits = Arc::new(AtomicI32::new(0));
    let th1 = Arc::clone(&total_hits);
    let th2 = Arc::clone(&total_hits);
    let th3 = Arc::clone(&total_hits);
    let th4 = Arc::clone(&total_hits);
    let th5 = Arc::clone(&total_hits);

    let app = Router::new()
        .route(
            "/mymemory",
            get(move || {
                let th = Arc::clone(&th1);
                async move {
                    th.fetch_add(1, Ordering::SeqCst);
                    (StatusCode::INTERNAL_SERVER_ERROR, "should not be called")
                }
            }),
        )
        .route(
            "/cloud",
            post(move || {
                let th = Arc::clone(&th2);
                async move {
                    th.fetch_add(1, Ordering::SeqCst);
                    (StatusCode::INTERNAL_SERVER_ERROR, "should not be called")
                }
            }),
        )
        .route(
            "/deepl",
            post(move || {
                let th = Arc::clone(&th3);
                async move {
                    th.fetch_add(1, Ordering::SeqCst);
                    (StatusCode::INTERNAL_SERVER_ERROR, "should not be called")
                }
            }),
        )
        .route(
            "/translate",
            post(move || {
                let th = Arc::clone(&th4);
                async move {
                    th.fetch_add(1, Ordering::SeqCst);
                    (StatusCode::INTERNAL_SERVER_ERROR, "should not be called")
                }
            }),
        )
        .route(
            "/v1/chat/completions",
            post(move || {
                let th = Arc::clone(&th5);
                async move {
                    th.fetch_add(1, Ordering::SeqCst);
                    (StatusCode::INTERNAL_SERVER_ERROR, "should not be called")
                }
            }),
        );

    let (url, handle) = spawn_router(app).await;
    let svc = Service::new();
    svc.set_cloud_endpoints(
        &format!("{url}/mymemory"),
        &format!("{url}/cloud"),
        &format!("{url}/deepl"),
    );

    for prov in ALL_PROVIDERS {
        let res = svc
            .translate(
                "Testing in english",
                TranslateOptions {
                    provider: (*prov).to_string(),
                    target_lang: "en".to_string(),
                    endpoint_url: url.clone(),
                    api_key: "dummy-key".to_string(),
                    ..Default::default()
                },
            )
            .await
            .unwrap_or_else(|e| panic!("translate({prov}) unexpected error: {e}"));
        assert_eq!(res.translated_text, "", "provider {prov}");
        assert_eq!(res.source_lang, "en", "provider {prov}");
    }
    assert_eq!(total_hits.load(Ordering::SeqCst), 0);

    handle.abort();
}

#[tokio::test]
async fn translate_chain_priority_fallback_backoff_and_round_robin() {
    assert_eq!(compute_backoff_duration(1, false), Duration::from_secs(15));
    assert_eq!(compute_backoff_duration(2, false), Duration::from_secs(30));
    assert_eq!(
        compute_backoff_duration(10, false),
        Duration::from_secs(3600)
    );
    assert_eq!(compute_backoff_duration(1, true), Duration::from_secs(3600));

    let mm_hits = Arc::new(AtomicI32::new(0));
    let dl_hits = Arc::new(AtomicI32::new(0));
    let fail_mm = Arc::new(AtomicBool::new(false));

    let mm_h = Arc::clone(&mm_hits);
    let fm = Arc::clone(&fail_mm);
    let dl_h = Arc::clone(&dl_hits);

    let app = Router::new()
        .route(
            "/mymemory",
            get(move || {
                let mm_h = Arc::clone(&mm_h);
                let fm = Arc::clone(&fm);
                async move {
                    mm_h.fetch_add(1, Ordering::SeqCst);
                    if fm.load(Ordering::SeqCst) {
                        return (StatusCode::TOO_MANY_REQUESTS, "rate limit").into_response();
                    }
                    Json(serde_json::json!({
                        "responseData": {"translatedText": "Hello from MyMemory", "match": 1.0},
                        "quotaFinished": false,
                        "responseStatus": 200
                    }))
                    .into_response()
                }
            }),
        )
        .route(
            "/deepl",
            post(move || {
                let dl_h = Arc::clone(&dl_h);
                async move {
                    dl_h.fetch_add(1, Ordering::SeqCst);
                    Json(serde_json::json!({
                        "translations": [{"detected_source_language": "ES", "text": "Hello from DeepL"}]
                    }))
                }
            }),
        );

    let (url, handle) = spawn_router(app).await;
    let now = Arc::new(Mutex::new(
        DateTime::parse_from_rfc3339("2026-11-08T12:00:00Z")
            .unwrap()
            .with_timezone(&Utc),
    ));
    let now_clone = Arc::clone(&now);
    let svc = Service::new();
    svc.set_cloud_endpoints(
        &format!("{url}/mymemory"),
        &format!("{url}/cloud"),
        &format!("{url}/deepl"),
    );
    svc.set_clock(Arc::new(move || *now_clone.lock()));

    let chain = vec![
        TranslateOptions {
            provider: PROVIDER_MYMEMORY.to_string(),
            ..Default::default()
        },
        TranslateOptions {
            provider: PROVIDER_DEEPL.to_string(),
            api_key: "deepl-key:fx".to_string(),
            ..Default::default()
        },
    ];

    // 1. Priority mode: MyMemory fails with 429 -> enters 15s backoff and falls back to DeepL
    fail_mm.store(true, Ordering::SeqCst);
    let res1 = svc
        .translate_chain("¡Hola amigos!", "en", "es", ROUTING_PRIORITY, &chain)
        .await
        .expect("priority fallback");
    assert_eq!(res1.provider, PROVIDER_DEEPL);
    assert_eq!(res1.translated_text, "Hello from DeepL");
    let st_mm = svc.provider_status(PROVIDER_MYMEMORY);
    assert!(st_mm.in_backoff(*now.lock()));
    assert_eq!(st_mm.consecutive_fail, 1);

    // Next call 5s later (still in 15s backoff) skips MyMemory
    *now.lock() += chrono::Duration::seconds(5);
    svc.clear_cache();
    let res2 = svc
        .translate_chain("¡Buenos días!", "en", "es", ROUTING_PRIORITY, &chain)
        .await
        .expect("during backoff");
    assert_eq!(res2.provider, PROVIDER_DEEPL);
    assert_eq!(mm_hits.load(Ordering::SeqCst), 1);

    // 2. Manual reset + healthy again -> Priority uses #1 MyMemory
    fail_mm.store(false, Ordering::SeqCst);
    svc.reset_provider_backoff(PROVIDER_MYMEMORY);
    svc.clear_cache();
    let res3 = svc
        .translate_chain("¡Buenas noches!", "en", "es", ROUTING_PRIORITY, &chain)
        .await
        .expect("after reset");
    assert_eq!(res3.provider, PROVIDER_MYMEMORY);
    assert_eq!(res3.translated_text, "Hello from MyMemory");

    // 3. Round-Robin alternates evenly
    svc.clear_cache();
    let rr1 = svc
        .translate_chain(
            "Frase uno en español",
            "en",
            "es",
            ROUTING_ROUND_ROBIN,
            &chain,
        )
        .await
        .expect("rr1");
    svc.clear_cache();
    let rr2 = svc
        .translate_chain(
            "Frase dos en español",
            "en",
            "es",
            ROUTING_ROUND_ROBIN,
            &chain,
        )
        .await
        .expect("rr2");
    assert_ne!(rr1.provider, rr2.provider);

    handle.abort();
}

#[tokio::test]
async fn split_sentences_and_two_tier_cache() {
    let sents = split_sentences(
        "Hola amigos, este directo está increíble hoy! Hoy! 今日の配信最高ですね！ Version 3.14 works.",
    );
    let want_sents = vec![
        "Hola amigos, este directo está increíble hoy!",
        "Hoy!",
        "今日の配信最高ですね！",
        "Version 3.14 works.",
    ];
    assert_eq!(sents, want_sents);

    let api_calls = Arc::new(AtomicI32::new(0));
    let last_q = Arc::new(Mutex::new(String::new()));
    let ac = Arc::clone(&api_calls);
    let lq = Arc::clone(&last_q);

    let app = Router::new().route(
        "/",
        get(move |Query(params): Query<HashMap<String, String>>| {
            let ac = Arc::clone(&ac);
            let lq = Arc::clone(&lq);
            async move {
                ac.fetch_add(1, Ordering::SeqCst);
                let q = params.get("q").cloned().unwrap_or_default();
                *lq.lock() = q.clone();
                let trans = match q.as_str() {
                    "Hola amigos, este directo está increíble hoy!" => {
                        "Hello friends, this stream is incredible today!".to_string()
                    }
                    "Hoy!" => "Today!".to_string(),
                    other => format!("Translated: {other}"),
                };
                Json(serde_json::json!({
                    "responseData": {"translatedText": trans, "match": 1.0},
                    "responseStatus": 200
                }))
            }
        }),
    );

    let (url, handle) = spawn_router(app).await;
    let svc = Service::new();
    svc.set_cloud_endpoints(&url, &url, &url);
    let dir = tempfile::tempdir().expect("tempdir");
    let disk_file = dir.path().join("cache").join("translations.json");
    svc.set_disk_cache_path(&disk_file.to_string_lossy());

    let chain = vec![TranslateOptions {
        provider: PROVIDER_MYMEMORY.to_string(),
        target_lang: "en".to_string(),
        ..Default::default()
    }];

    // Step A: Translate 1st sentence -> 1 API call, L1 RAM (hits=1, disk=0)
    let res1 = svc
        .translate_chain(
            "Hola amigos, este directo está increíble hoy!",
            "en",
            "es",
            ROUTING_PRIORITY,
            &chain,
        )
        .await
        .expect("Step A");
    assert_eq!(
        res1.translated_text,
        "Hello friends, this stream is incredible today!"
    );
    assert_eq!(api_calls.load(Ordering::SeqCst), 1);
    assert_eq!(svc.cache_stats(), (1, 0));

    // Step B: Sentence 1 hits cache (promoted to L2 disk at hit #2!), only "Hoy!" sent to API
    let res2 = svc
        .translate_chain(
            "Hola amigos, este directo está increíble hoy! Hoy!",
            "en",
            "es",
            ROUTING_PRIORITY,
            &chain,
        )
        .await
        .expect("Step B");
    assert_eq!(api_calls.load(Ordering::SeqCst), 2);
    assert_eq!(*last_q.lock(), "Hoy!");
    assert_eq!(
        res2.translated_text,
        "Hello friends, this stream is incredible today! Today!"
    );
    assert_eq!(res2.sentences.len(), 2);
    assert!(res2.sentences[0].from_cache);
    assert!(!res2.sentences[1].from_cache);
    assert_eq!(svc.cache_stats(), (2, 1));

    // Step C: Bilingual cached message -> 0 API calls
    let res3 = svc
        .translate_chain(
            "GG bro! Hola amigos, este directo está increíble hoy!",
            "en",
            "es",
            ROUTING_PRIORITY,
            &chain,
        )
        .await
        .expect("Step C");
    assert_eq!(api_calls.load(Ordering::SeqCst), 2);
    assert_eq!(
        res3.translated_text,
        "GG bro! Hello friends, this stream is incredible today!"
    );

    handle.abort();
}

#[tokio::test]
async fn is_mixed_taglish_and_translate_multi() {
    assert!(!is_mixed_taglish(
        "Hello everyone, welcome back to the stream!"
    ));
    assert!(!is_mixed_taglish("Magandang gabi po sa inyong lahat!"));
    assert!(is_mixed_taglish(
        "Wait lang guys, mag-heal muna ako before the boss fight!"
    ));
    assert_eq!(
        detect_code_switching("Wait amigos, estamos jugando this boss fight!"),
        Some("es")
    );

    let pair_hits: Arc<Mutex<HashMap<String, i32>>> = Arc::new(Mutex::new(HashMap::new()));
    let ph = Arc::clone(&pair_hits);

    let app = Router::new().route(
        "/",
        get(move |Query(params): Query<HashMap<String, String>>| {
            let ph = Arc::clone(&ph);
            async move {
                let lp = params.get("langpair").cloned().unwrap_or_default();
                let q = params.get("q").cloned().unwrap_or_default();
                *ph.lock().entry(lp.clone()).or_insert(0) += 1;

                let out = match lp.as_str() {
                    "en|tl" => {
                        if q.contains("mag-heal") {
                            "Sandali lang mga kasama, magpapagaling muna ako bago ang laban sa boss!"
                                .to_string()
                        } else {
                            "Maligayang pagbabalik sa stream!".to_string()
                        }
                    }
                    "en|ja" => "配信にお帰りなさい！".to_string(),
                    "tl|en" => {
                        if q.contains("mag-heal") {
                            "Wait a second guys, I will heal first before the boss fight!"
                                .to_string()
                        } else {
                            "Good evening to you all!".to_string()
                        }
                    }
                    "tl|ja" => {
                        if q.contains("mag-heal") {
                            "みんなちょっと待って、ボス戦の前にまず回復するね！".to_string()
                        } else {
                            "皆さん、こんばんは！".to_string()
                        }
                    }
                    other => format!("tx:{other}"),
                };
                Json(serde_json::json!({
                    "responseData": {"translatedText": out, "match": 1.0},
                    "responseStatus": 200
                }))
            }
        }),
    );

    let (url, handle) = spawn_router(app).await;
    let svc = Service::new();
    svc.set_cloud_endpoints(&url, &url, &url);
    let chain = vec![TranslateOptions {
        provider: PROVIDER_MYMEMORY.to_string(),
        ..Default::default()
    }];
    let targets = vec!["fil".to_string(), "ja".to_string(), "en".to_string()];

    // Case 1: Pure English
    let items_en = svc
        .translate_multi(
            "Welcome back to the stream!",
            "en",
            &targets,
            ROUTING_PRIORITY,
            &chain,
        )
        .await
        .expect("pure EN");
    assert_eq!(items_en.len(), 3);
    assert_eq!(items_en[0].lang, "tl");
    assert_eq!(items_en[0].language_badge, "FIL");
    assert!(!items_en[0].is_original);
    assert_eq!(items_en[0].text, "Maligayang pagbabalik sa stream!");
    assert_eq!(items_en[1].lang, "ja");
    assert_eq!(items_en[1].language_badge, "JA");
    assert_eq!(items_en[1].text, "配信にお帰りなさい！");
    assert_eq!(items_en[2].lang, "en");
    assert!(items_en[2].is_original);
    assert_eq!(items_en[2].text, "Welcome back to the stream!");
    {
        let mut m = pair_hits.lock();
        assert_eq!(m.get("en|en").copied().unwrap_or(0), 0);
        assert_eq!(m.get("en|tl").copied().unwrap_or(0), 1);
        assert_eq!(m.get("en|ja").copied().unwrap_or(0), 1);
        m.clear();
    }

    // Case 2: Pure Tagalog
    let items_tl = svc
        .translate_multi(
            "Magandang gabi po sa inyong lahat!",
            "tl",
            &targets,
            ROUTING_PRIORITY,
            &chain,
        )
        .await
        .expect("pure TL");
    assert!(items_tl[0].is_original);
    assert_eq!(items_tl[0].text, "Magandang gabi po sa inyong lahat!");
    assert_eq!(items_tl[1].text, "皆さん、こんばんは！");
    assert_eq!(items_tl[2].text, "Good evening to you all!");
    {
        let mut m = pair_hits.lock();
        assert_eq!(m.get("tl|tl").copied().unwrap_or(0), 0);
        assert_eq!(m.get("tl|ja").copied().unwrap_or(0), 1);
        assert_eq!(m.get("tl|en").copied().unwrap_or(0), 1);
        m.clear();
    }

    // Case 3: Mixed Taglish -> translates all 3 targets cleanly
    let taglish = "Wait lang guys, mag-heal muna ako before the boss fight!";
    let items_mix = svc
        .translate_multi(taglish, "tl", &targets, ROUTING_PRIORITY, &chain)
        .await
        .expect("Taglish");
    assert_eq!(
        items_mix[0].text,
        "Sandali lang mga kasama, magpapagaling muna ako bago ang laban sa boss!"
    );
    assert_eq!(
        items_mix[1].text,
        "みんなちょっと待って、ボス戦の前にまず回復するね！"
    );
    assert_eq!(
        items_mix[2].text,
        "Wait a second guys, I will heal first before the boss fight!"
    );
    {
        let m = pair_hits.lock();
        assert_eq!(m.get("en|tl").copied().unwrap_or(0), 1);
        assert_eq!(m.get("tl|ja").copied().unwrap_or(0), 1);
        assert_eq!(m.get("tl|en").copied().unwrap_or(0), 1);
    }

    handle.abort();
}

#[tokio::test]
async fn translate_multi_spanish_and_round_robin_pivot() {
    let deepl_tl = Arc::new(AtomicI32::new(0));
    let dt = Arc::clone(&deepl_tl);

    let mm_app = Router::new().route(
        "/",
        get(|Query(params): Query<HashMap<String, String>>| async move {
            let lp = params.get("langpair").cloned().unwrap_or_default();
            let q = params.get("q").cloned().unwrap_or_default();
            let out = match lp.as_str() {
                "es|en" => "Hello friends, how are you today?".to_string(),
                "es|tl" => q, // Echo identical Spanish to simulate sparse direct non-English pair
                "en|tl" => "Kumusta mga kaibigan, kumusta kayo ngayon?".to_string(),
                "es|ja" => "こんにちは友達、今日はお元気ですか？".to_string(),
                other => format!("mm:{other}"),
            };
            Json(serde_json::json!({
                "responseData": {"translatedText": out, "match": 1.0},
                "responseStatus": 200
            }))
        }),
    );
    let (mm_url, mm_handle) = spawn_router(mm_app).await;

    let dl_app = Router::new().route(
        "/",
        post(move |Json(req): Json<DeepLRequest>| {
            let dt = Arc::clone(&dt);
            async move {
                if req.target_lang == "TL" {
                    dt.fetch_add(1, Ordering::SeqCst);
                    return (
                        StatusCode::BAD_REQUEST,
                        Json(serde_json::json!({"message": "Value for 'target_lang' not supported."})),
                    )
                        .into_response();
                }
                let out = match req.target_lang.as_str() {
                    "EN" => "Hello friends, how are you today?".to_string(),
                    "JA" => "こんにちは友達、今日はお元気ですか？".to_string(),
                    other => format!("dl:{other}"),
                };
                Json(serde_json::json!({
                    "translations": [{"detected_source_language": "ES", "text": out}]
                }))
                .into_response()
            }
        }),
    );
    let (dl_url, dl_handle) = spawn_router(dl_app).await;

    let svc = Service::new();
    svc.set_cloud_endpoints(&mm_url, "", &dl_url);

    let chain = vec![
        TranslateOptions {
            provider: PROVIDER_MYMEMORY.to_string(),
            ..Default::default()
        },
        TranslateOptions {
            provider: PROVIDER_DEEPL.to_string(),
            api_key: "test-key:fx".to_string(),
            ..Default::default()
        },
    ];
    let spanish = "Hola amigos, ¿cómo están hoy?";
    let targets = vec!["en".to_string(), "tl".to_string(), "ja".to_string()];

    let items = svc
        .translate_multi(spanish, "es", &targets, ROUTING_ROUND_ROBIN, &chain)
        .await
        .expect("TranslateMulti Spanish");
    assert_eq!(items.len(), 3);
    assert_eq!(items[0].lang, "en");
    assert!(!items[0].is_original);
    assert_eq!(items[0].text, "Hello friends, how are you today?");
    assert_eq!(items[1].lang, "tl");
    assert_eq!(items[1].language_badge, "FIL");
    assert!(!items[1].is_original);
    assert_eq!(items[1].text, "Kumusta mga kaibigan, kumusta kayo ngayon?");
    assert_eq!(items[2].lang, "ja");
    assert!(!items[2].is_original);
    assert_eq!(items[2].text, "こんにちは友達、今日はお元気ですか？");
    assert_eq!(deepl_tl.load(Ordering::SeqCst), 0);
    assert_eq!(svc.provider_status(PROVIDER_DEEPL).failure_count, 0);

    mm_handle.abort();
    dl_handle.abort();
}

#[test]
fn expand_ignore_phrases() {
    let cases = vec![
        ("plain phrase", "  hi   nana ", vec!["hi nana"]),
        (
            "simple group expansion",
            "(hi, hello) nana",
            vec!["hi nana", "hello nana"],
        ),
        (
            "cartesian multi-group expansion",
            "(hi, hey) (nana, nanay)",
            vec!["hi nana", "hi nanay", "hey nana", "hey nanay"],
        ),
        (
            "optional empty branch at start",
            "(, hi, hey) nana",
            vec!["nana", "hi nana", "hey nana"],
        ),
        (
            "optional empty branch at end",
            "(hi, hey, ) nana",
            vec!["hi nana", "hey nana", "nana"],
        ),
        (
            "nested groups",
            "((hi, hey), good (morning, night)) nana",
            vec![
                "hi nana",
                "hey nana",
                "good morning nana",
                "good night nana",
            ],
        ),
        (
            "unbalanced open paren degrades safely",
            "(hi, hello nana",
            vec!["(hi, hello nana"],
        ),
        (
            "unbalanced close paren degrades safely",
            "(hi, hello) :)",
            vec!["hi :)", "hello :)"],
        ),
        (
            "case-insensitive deduplication",
            "(Hi, hi, HELLO) nana",
            vec!["Hi nana", "HELLO nana"],
        ),
    ];

    for (name, pattern, want) in cases {
        let got = expand_ignore_phrase(pattern);
        assert_eq!(got, want, "case {name}");
    }

    let huge = "(a,b,c,d)(e,f,g,h)(i,j,k,l)(m,n,o,p)(q,r,s,t)";
    let exp_huge = expand_ignore_phrase(huge);
    assert_eq!(exp_huge.len(), MAX_EXPANDED_PHRASES_PER_PATTERN);
}

#[test]
fn should_translate_with_ignore_phrases_and_elongation() {
    for msg in ["hiiii", "heyyyy", "lmaooo", "ggwp!!", "hiiii lmaooo"] {
        let (should, _, _) = should_translate_with_options(
            msg,
            &[],
            &DetectOptions {
                target_lang: "en".to_string(),
                min_confidence: 0.65,
                ignore_phrases: vec![],
            },
        );
        assert!(!should, "expected universal slang {msg:?} not to translate");
    }

    let opts = DetectOptions {
        target_lang: "en".to_string(),
        min_confidence: 0.65,
        ignore_phrases: vec!["(hi, hello) nana".to_string()],
    };
    for msg in [
        "hi nana",
        "Hi, Nana!!",
        "hiii nanaaa",
        "hello nanaa",
        "hellooo nannna!!",
        "HIII NANAAA gg",
    ] {
        let (should, _, _) = should_translate_with_options(msg, &[], &opts);
        assert!(!should, "expected {msg:?} to be ignored");
    }

    let nana_opts = DetectOptions {
        target_lang: "en".to_string(),
        min_confidence: 0.65,
        ignore_phrases: vec!["nana".to_string()],
    };
    assert!(!should_translate_with_options("hey nanaaa!!", &[], &nana_opts).0);
    let matcher = IgnoreMatcher::new(&["nana".to_string()]);
    assert_eq!(matcher.strip_from_probe("hi banana"), "hi banana");

    let (should, iso, clean) =
        should_translate_with_options("Hi nana! ¡Cómo estás hoy?", &[], &opts);
    assert!(should);
    assert_eq!(iso, "es");
    assert_eq!(clean, "Hi nana! ¡Cómo estás hoy?");

    let cjk_opts = DetectOptions {
        target_lang: "en".to_string(),
        min_confidence: 0.65,
        ignore_phrases: vec!["草".to_string()],
    };
    assert!(!should_translate_with_options("草", &[], &cjk_opts).0);
}

#[tokio::test]
async fn translate_chain_ignore_overrides_cached_sentence() {
    let api_calls = Arc::new(AtomicI32::new(0));
    let ac = Arc::clone(&api_calls);

    let app = Router::new().route(
        "/",
        get(move |Query(params): Query<HashMap<String, String>>| {
            let ac = Arc::clone(&ac);
            async move {
                ac.fetch_add(1, Ordering::SeqCst);
                let q = params.get("q").cloned().unwrap_or_default();
                let trans = match q.as_str() {
                    "hi nana" => "Hello girl".to_string(),
                    "¡Cómo estás hoy?" => "How are you today?".to_string(),
                    other => format!("Translated: {other}"),
                };
                Json(serde_json::json!({
                    "responseData": {"translatedText": trans, "match": 1.0},
                    "responseStatus": 200
                }))
            }
        }),
    );

    let (url, handle) = spawn_router(app).await;
    let svc = Service::new();
    svc.set_cloud_endpoints(&url, &url, &url);
    let dir = tempfile::tempdir().expect("tempdir");
    svc.set_disk_cache_path(&dir.path().join("translations.json").to_string_lossy());

    // Pre-populate L1 & L2 cache with "hi nana" (2 hits promotes to disk)
    svc.sentence_cache()
        .store("en", "hi nana", "Hello girl", "fr", PROVIDER_MYMEMORY);
    svc.sentence_cache()
        .store("en", "hi nana", "Hello girl", "fr", PROVIDER_MYMEMORY);

    let chain = vec![TranslateOptions {
        provider: PROVIDER_MYMEMORY.to_string(),
        target_lang: "en".to_string(),
        ignore_phrases: vec!["(hi, hello) nana".to_string()],
        ..Default::default()
    }];

    // 1. Newly ignored phrase overrides L1/L2 cache with 0 API calls
    let res1 = svc
        .translate_chain("hi nana", "en", "fr", ROUTING_PRIORITY, &chain)
        .await
        .expect("ignored");
    assert_eq!(res1.translated_text, "");
    assert_eq!(api_calls.load(Ordering::SeqCst), 0);
    assert_eq!(res1.sentences.len(), 1);
    assert!(res1.sentences[0].skipped_ignored);

    // 2. Mixed sentence keeps "Hi nana!" untouched and translates only Spanish part
    let res2 = svc
        .translate_chain(
            "Hi nana! ¡Cómo estás hoy?",
            "en",
            "auto",
            ROUTING_PRIORITY,
            &chain,
        )
        .await
        .expect("mixed");
    assert_eq!(api_calls.load(Ordering::SeqCst), 1);
    assert_eq!(res2.translated_text, "Hi nana! How are you today?");
    assert_eq!(res2.sentences.len(), 2);
    assert!(res2.sentences[0].skipped_ignored);
    assert!(!res2.sentences[1].skipped_ignored);

    handle.abort();
}

#[tokio::test]
async fn ollama_two_line_prompt_and_parser() {
    let last_body: Arc<Mutex<serde_json::Value>> = Arc::new(Mutex::new(serde_json::Value::Null));
    let reply = Arc::new(Mutex::new(String::new()));
    let lb = Arc::clone(&last_body);
    let rp = Arc::clone(&reply);

    let app = Router::new().route(
        "/v1/chat/completions",
        post(move |Json(body): Json<serde_json::Value>| {
            let lb = Arc::clone(&lb);
            let rp = Arc::clone(&rp);
            async move {
                *lb.lock() = body;
                let text = rp.lock().clone();
                Json(serde_json::json!({
                    "choices": [{"message": {"role": "assistant", "content": text}}]
                }))
            }
        }),
    );

    let (url, handle) = spawn_router(app).await;
    let svc = Service::new();

    // 1. Default auto-skip request
    *reply.lock() = "LANG: en\nOUT: SKIP".to_string();
    let res = svc
        .translate(
            "Bom jogo pessoal",
            TranslateOptions {
                provider: PROVIDER_OLLAMA.to_string(),
                target_lang: "en".to_string(),
                source_lang: "pt".to_string(),
                endpoint_url: url.clone(),
                model: "qwen3:8b".to_string(),
                bypass_cache: true,
                ..Default::default()
            },
        )
        .await
        .expect("auto skip");
    assert_eq!(res.translated_text, "");
    assert_eq!(res.source_lang, "en");
    {
        let body = last_body.lock();
        assert_eq!(body["reasoning_effort"], "none");
        assert_eq!(body["temperature"], 0.0);
        let msgs = body["messages"].as_array().expect("messages array");
        assert_eq!(msgs.len(), 20);
        let sys_content = msgs[0]["content"].as_str().unwrap_or("");
        assert!(sys_content.contains("'haha'/'hahaha'"));
        assert!(!sys_content.contains("{{target_"));
    }

    // 2. LANG: none -> SKIP
    *reply.lock() = "LANG: none\nOUT: NoobMaster99".to_string();
    let res = svc
        .translate(
            "Bom jogo pessoal",
            TranslateOptions {
                provider: PROVIDER_OLLAMA.to_string(),
                target_lang: "en".to_string(),
                source_lang: "pt".to_string(),
                endpoint_url: url.clone(),
                model: "qwen3:8b".to_string(),
                bypass_cache: true,
                ..Default::default()
            },
        )
        .await
        .expect("lang none");
    assert_eq!(res.translated_text, "");
    assert_eq!(res.source_lang, "en");

    // 3. Safety guard: LANG matching target skips
    *reply.lock() = "LANG: en\nOUT: LOL, GG, bro".to_string();
    let res = svc
        .translate(
            "Bom jogo pessoal",
            TranslateOptions {
                provider: PROVIDER_OLLAMA.to_string(),
                target_lang: "en".to_string(),
                source_lang: "pt".to_string(),
                endpoint_url: url.clone(),
                model: "qwen3:8b".to_string(),
                bypass_cache: true,
                ..Default::default()
            },
        )
        .await
        .expect("safety guard");
    assert_eq!(res.translated_text, "");
    assert_eq!(res.source_lang, "en");

    // 4. Foreign translation returns OUT text and detected source_lang
    *reply.lock() = "LANG: ja\nOUT: Haha, that's an insane play!".to_string();
    let res = svc
        .translate(
            "草 88888 マジで神プレイすぎる",
            TranslateOptions {
                provider: PROVIDER_OLLAMA.to_string(),
                target_lang: "en".to_string(),
                endpoint_url: url.clone(),
                model: "qwen3:8b".to_string(),
                bypass_cache: true,
                ..Default::default()
            },
        )
        .await
        .expect("foreign translate");
    assert_eq!(res.translated_text, "Haha, that's an insane play!");
    assert_eq!(res.source_lang, "ja");

    // 5. ForceTranslate uses direct prompt without few-shot examples
    *reply.lock() = "Haha, that's an insane play!".to_string();
    let res = svc
        .translate(
            "草 88888 マジで神プレイすぎる",
            TranslateOptions {
                provider: PROVIDER_OLLAMA.to_string(),
                target_lang: "en".to_string(),
                source_lang: "ja".to_string(),
                endpoint_url: url,
                model: "qwen3:8b".to_string(),
                force_translate: true,
                bypass_cache: true,
                ..Default::default()
            },
        )
        .await
        .expect("force translate");
    assert_eq!(res.translated_text, "Haha, that's an insane play!");
    assert_eq!(res.source_lang, "ja");
    assert_eq!(last_body.lock()["messages"].as_array().unwrap().len(), 2);

    handle.abort();
}

#[tokio::test]
async fn load_ollama_prompt_config_and_custom_override() {
    let dir = tempfile::tempdir().expect("tempdir");

    assert!(load_ollama_prompt_config(dir.path().join("missing.json")).is_err());

    let bad_path = dir.path().join("bad.json");
    std::fs::write(&bad_path, "{not json").unwrap();
    assert!(load_ollama_prompt_config(&bad_path).is_err());

    let cfg_path = dir.path().join("prompt.json");
    let cfg_json = r#"{
        "system_prompt": "Custom prompt for {{target_name}} ({{target_lang}})",
        "force_system_prompt": "Force prompt for {{target_name}}",
        "few_shot": [{"user": "hola {{target_lang}}", "assistant": "OUT: hi"}],
        "temperature": 0.25,
        "reasoning_effort": "default"
    }"#;
    std::fs::write(&cfg_path, cfg_json).unwrap();
    let loaded = load_ollama_prompt_config(&cfg_path).expect("load_ollama_prompt_config");

    let seen_body: Arc<Mutex<serde_json::Value>> = Arc::new(Mutex::new(serde_json::Value::Null));
    let sb = Arc::clone(&seen_body);
    let app = Router::new().route(
        "/v1/chat/completions",
        post(move |Json(body): Json<serde_json::Value>| {
            let sb = Arc::clone(&sb);
            async move {
                *sb.lock() = body;
                Json(serde_json::json!({
                    "choices": [{"message": {"role": "assistant", "content": "OUT: Hello friends"}}]
                }))
            }
        }),
    );
    let (url, handle) = spawn_router(app).await;

    let svc = Service::new();
    let res = svc
        .translate(
            "hola amigos",
            TranslateOptions {
                provider: PROVIDER_OLLAMA.to_string(),
                target_lang: "en".to_string(),
                endpoint_url: url,
                model: "custom-model".to_string(),
                bypass_cache: true,
                ollama_prompt: Some(loaded),
                ..Default::default()
            },
        )
        .await
        .expect("custom prompt translate");
    assert_eq!(res.translated_text, "Hello friends");

    let body = seen_body.lock();
    assert!(body.get("reasoning_effort").is_none());
    assert_eq!(body["temperature"], 0.25);
    let msgs = body["messages"].as_array().expect("messages");
    assert_eq!(msgs.len(), 4);
    assert_eq!(msgs[0]["content"], "Custom prompt for English (en)");

    handle.abort();
}

#[test]
fn default_ollama_few_shot_per_target() {
    assert_eq!(default_ollama_few_shot("es").len(), 9);
    assert_eq!(default_ollama_few_shot("fr").len(), 6);
    assert_eq!(default_ollama_few_shot("de").len(), 2);

    let (es_msgs, _, _) = build_ollama_prompt_messages(
        "hola",
        &TranslateOptions {
            target_lang: "es".to_string(),
            ..Default::default()
        },
    );
    assert_eq!(es_msgs.len(), 20);
    assert!(es_msgs[0].content.contains("'jaja'/'jajaja'"));
    assert!(!es_msgs[0].content.contains("{{target_"));
}
