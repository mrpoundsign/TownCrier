//! Ported from Go `pkg/translate/remote_test.go`.

use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::http::StatusCode;
use axum::response::IntoResponse;
use axum::routing::post;
use axum::{Json, Router};
use parking_lot::Mutex;
use tc_remote::{
    ModelState, ModelUpdateInfo, ProgressCallback, Server, ServerConfig, TranslateBackend,
    TranslateRequest, TranslateResponse, MODEL_KIND_TRANSLATE, MODEL_STATUS_READY,
};
use tokio::net::TcpListener;

use crate::{
    Service, TranslateOptions, DEFAULT_OLLAMA_MODEL, PROVIDER_OLLAMA, PROVIDER_REMOTE,
    ROUTING_ROUND_ROBIN,
};

struct StubTranslateBack {
    ready: Mutex<bool>,
}

#[async_trait::async_trait]
impl TranslateBackend for StubTranslateBack {
    async fn translate(&self, _req: TranslateRequest) -> Result<TranslateResponse, String> {
        Ok(TranslateResponse {
            translated_text: "Hola mundo translated".to_string(),
            source_lang: "es".to_string(),
            provider: "ollama".to_string(),
            ..Default::default()
        })
    }

    async fn ensure_model(
        &self,
        model: &str,
        _on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        *self.ready.lock() = true;
        Ok(ModelState {
            kind: MODEL_KIND_TRANSLATE.to_string(),
            id: model.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            ..Default::default()
        })
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        if !*self.ready.lock() {
            return Vec::new();
        }
        vec![ModelState {
            kind: MODEL_KIND_TRANSLATE.to_string(),
            id: DEFAULT_OLLAMA_MODEL.to_string(),
            status: MODEL_STATUS_READY.to_string(),
            loaded: true,
            ..Default::default()
        }]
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
        "ollama".to_string()
    }

    fn close(&self) -> Result<(), String> {
        Ok(())
    }
}

async fn spawn_router(app: Router) -> (String, tokio::task::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("local_addr");
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (format!("http://{addr}"), handle)
}

#[tokio::test]
async fn remote_translate_provider_and_wait() {
    let back = Arc::new(StubTranslateBack {
        ready: Mutex::new(false),
    });
    let srv = Server::new(ServerConfig {
        translate: Some(back),
        ..Default::default()
    });
    srv.start();
    let (url, handle) = spawn_router(srv.router()).await;

    let svc = Service::new();
    let res = svc
        .translate(
            "Hola mundo",
            TranslateOptions {
                provider: PROVIDER_REMOTE.to_string(),
                endpoint_url: url,
                target_lang: "en".to_string(),
                source_lang: "es".to_string(),
                model: DEFAULT_OLLAMA_MODEL.to_string(),
                ..Default::default()
            },
        )
        .await
        .expect("translate via remote");

    assert_eq!(res.translated_text, "Hola mundo translated");
    assert_eq!(res.provider, PROVIDER_REMOTE);

    handle.abort();
    srv.stop().await;
}

#[tokio::test]
async fn remote_translate_honors_longer_context_deadline() {
    let app = Router::new().route(
        "/v1/translate",
        post(|| async {
            tokio::time::sleep(Duration::from_millis(120)).await;
            Json(TranslateResponse {
                translated_text: "Hello friends".to_string(),
                source_lang: "es".to_string(),
                provider: "ollama".to_string(),
                ..Default::default()
            })
        }),
    );
    let (url, handle) = spawn_router(app).await;

    let svc = Service::new();
    svc.set_timeout(Duration::from_millis(40));

    let res = svc
        .translate(
            "Hola amigos",
            TranslateOptions {
                provider: PROVIDER_REMOTE.to_string(),
                endpoint_url: url,
                target_lang: "en".to_string(),
                source_lang: "es".to_string(),
                model: DEFAULT_OLLAMA_MODEL.to_string(),
                timeout: Some(Duration::from_secs(2)),
                ..Default::default()
            },
        )
        .await
        .expect("longer deadline should override short HTTP client timeout");

    assert_eq!(res.translated_text, "Hello friends");
    handle.abort();
}

#[tokio::test]
async fn remote_translate_always_first_in_round_robin() {
    let remote_hits = Arc::new(AtomicI32::new(0));
    let fail_remote = Arc::new(AtomicBool::new(false));
    let rh = Arc::clone(&remote_hits);
    let fr = Arc::clone(&fail_remote);

    let rem_app = Router::new().route(
        "/v1/translate",
        post(move || {
            let rh = Arc::clone(&rh);
            let fr = Arc::clone(&fr);
            async move {
                rh.fetch_add(1, Ordering::SeqCst);
                if fr.load(Ordering::SeqCst) {
                    return (
                        StatusCode::INTERNAL_SERVER_ERROR,
                        "remote failed".to_string(),
                    )
                        .into_response();
                }
                Json(TranslateResponse {
                    translated_text: "from-remote".to_string(),
                    source_lang: "es".to_string(),
                    provider: "ollama".to_string(),
                    ..Default::default()
                })
                .into_response()
            }
        }),
    );
    let (rem_url, rem_handle) = spawn_router(rem_app).await;

    let fallback_hits = Arc::new(AtomicI32::new(0));
    let fh = Arc::clone(&fallback_hits);
    let ollama_app = Router::new().route(
        "/v1/chat/completions",
        post(move || {
            let fh = Arc::clone(&fh);
            async move {
                fh.fetch_add(1, Ordering::SeqCst);
                Json(serde_json::json!({
                    "choices": [{"message": {"role": "assistant", "content": "from-ollama-fallback"}}]
                }))
            }
        }),
    );
    let (ollama_url, ollama_handle) = spawn_router(ollama_app).await;

    let svc = Service::new();
    let chain = vec![
        TranslateOptions {
            provider: PROVIDER_REMOTE.to_string(),
            endpoint_url: rem_url,
            model: DEFAULT_OLLAMA_MODEL.to_string(),
            target_lang: "en".to_string(),
            bypass_cache: true,
            ..Default::default()
        },
        TranslateOptions {
            provider: PROVIDER_OLLAMA.to_string(),
            endpoint_url: ollama_url,
            model: DEFAULT_OLLAMA_MODEL.to_string(),
            target_lang: "en".to_string(),
            bypass_cache: true,
            ..Default::default()
        },
    ];

    // While remote is online, 100% of Round-Robin requests must go to Remote first.
    for i in 0..4 {
        let res = svc
            .translate_chain("Hola amigos", "en", "es", ROUTING_ROUND_ROBIN, &chain)
            .await
            .unwrap_or_else(|e| panic!("call {i} failed: {e}"));
        assert_eq!(res.provider, PROVIDER_REMOTE, "call {i}");
        assert_eq!(res.translated_text, "from-remote", "call {i}");
    }
    assert_eq!(fallback_hits.load(Ordering::SeqCst), 0);
    assert_eq!(remote_hits.load(Ordering::SeqCst), 4);

    // When remote fails, fall back cleanly to the configured local fallback provider.
    fail_remote.store(true, Ordering::SeqCst);
    let res = svc
        .translate_chain("Hola amigos", "en", "es", ROUTING_ROUND_ROBIN, &chain)
        .await
        .expect("fallback call");
    assert_eq!(res.provider, PROVIDER_OLLAMA);
    assert_eq!(res.translated_text, "from-ollama-fallback");
    assert_eq!(fallback_hits.load(Ordering::SeqCst), 1);

    rem_handle.abort();
    ollama_handle.abort();
}
