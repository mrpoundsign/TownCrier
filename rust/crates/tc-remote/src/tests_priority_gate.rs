//! Ported tests from Go `pkg/remote/priority_gate_test.go`.
//!
//! Go `Test*` inventory checklist (6 / 6):
//! - [x] TestPriorityGateHighPreemptsLowAndSerializesLow
//! - [x] TestServerLLMChatPriorityYieldsToTranslate
//! - [x] TestServerLLMChatModelReadinessAndOwnership
//! - [x] TestClientLLMChatRejectsCrossOriginRedirectAndPreservesOnlineOnTimeout
//! - [x] TestServerLLMChatIgnoresClientModelAndNumCtxOverrides
//! - [x] TestServerDedicatedLLMBypassesPriorityGate

use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use axum::response::Redirect;
use axum::routing::{get, post};
use axum::{Json, Router};
use parking_lot::Mutex;
use tokio::net::TcpListener;
use tokio::sync::{watch, Notify};

use crate::{
    Client, LlmBackend, LlmChatMessage, LlmChatRequest, LlmChatResponse, ModelState,
    ModelUpdateInfo, PriorityGate, ProgressCallback, RemoteError, Server, ServerConfig,
    TranslateBackend, TranslateRequest, TranslateResponse, MODEL_KIND_TRANSLATE,
    MODEL_STATUS_NOT_INSTALLED, MODEL_STATUS_READY,
};

async fn spawn_http_server(srv: &Arc<Server>) -> (String, tokio::task::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let addr = listener.local_addr().expect("local_addr");
    let url = format!("http://{addr}");
    let router = srv.router();
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });
    (url, handle)
}

#[derive(Default)]
struct StubShared {
    tr_active: AtomicI32,
    overlap: AtomicBool,
    last_num_ctx: Mutex<i32>,
    default_model: String,
    not_ready: bool,
}

struct StubLlmBackend(Arc<StubShared>);

#[async_trait]
impl LlmBackend for StubLlmBackend {
    async fn chat(&self, req: LlmChatRequest) -> Result<LlmChatResponse, String> {
        if self.0.tr_active.load(Ordering::SeqCst) > 0 {
            self.0.overlap.store(true, Ordering::SeqCst);
        }
        let model = if self.0.default_model.is_empty() {
            "gemma4:12b".to_string()
        } else {
            self.0.default_model.clone()
        };
        *self.0.last_num_ctx.lock() = req.num_ctx;
        Ok(LlmChatResponse {
            content: "summary ok".to_string(),
            model,
            provider: "Stub".to_string(),
            ..Default::default()
        })
    }
}

struct StubLlmTranslateBackend {
    shared: Arc<StubShared>,
    tr_entered: Option<Arc<Notify>>,
    tr_release: Option<Arc<Notify>>,
    expose_llm: bool,
}

impl StubLlmTranslateBackend {
    fn new(shared: Arc<StubShared>) -> Arc<Self> {
        Arc::new(Self {
            shared,
            tr_entered: None,
            tr_release: None,
            expose_llm: true,
        })
    }
}

#[async_trait]
impl TranslateBackend for StubLlmTranslateBackend {
    async fn translate(&self, req: TranslateRequest) -> Result<TranslateResponse, String> {
        self.shared.tr_active.fetch_add(1, Ordering::SeqCst);
        struct ActiveGuard<'a>(&'a AtomicI32);
        impl Drop for ActiveGuard<'_> {
            fn drop(&mut self) {
                self.0.fetch_sub(1, Ordering::SeqCst);
            }
        }
        let _g = ActiveGuard(&self.shared.tr_active);

        if let Some(ref entered) = self.tr_entered {
            entered.notify_waiters();
        }
        if let Some(ref release) = self.tr_release {
            release.notified().await;
        }
        Ok(TranslateResponse {
            translated_text: req.text,
            provider: "Stub".to_string(),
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
        let status = if self.shared.not_ready {
            MODEL_STATUS_NOT_INSTALLED
        } else {
            MODEL_STATUS_READY
        };
        vec![ModelState {
            kind: MODEL_KIND_TRANSLATE.to_string(),
            id: "gemma4:12b".to_string(),
            status: status.to_string(),
            loaded: !self.shared.not_ready,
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
        "Stub".to_string()
    }

    fn close(&self) -> Result<(), String> {
        Ok(())
    }

    fn as_llm_backend(&self) -> Option<Arc<dyn LlmBackend>> {
        if self.expose_llm {
            Some(Arc::new(StubLlmBackend(self.shared.clone())))
        } else {
            None
        }
    }
}

// 14. TestPriorityGateHighPreemptsLowAndSerializesLow
#[tokio::test]
async fn test_priority_gate_high_preempts_low_and_serializes_low() {
    let g = PriorityGate::new();

    // Already-canceled context must return immediately even when gate is idle.
    let (cancel_tx, cancel_rx) = watch::channel(true);
    drop(cancel_tx);
    let err = g
        .acquire_low(cancel_rx)
        .await
        .expect_err("expected canceled");
    assert!(matches!(err, RemoteError::Canceled));

    let rel_high = g.acquire_high();

    let (low1_tx, mut low1_rx) = tokio::sync::oneshot::channel();
    let g1 = g.clone();
    tokio::spawn(async move {
        let (_tx, rx) = watch::channel(false);
        let rel = g1.acquire_low(rx).await.expect("acquire_low 1");
        let _ = low1_tx.send(rel);
    });

    tokio::time::sleep(Duration::from_millis(30)).await;
    assert!(
        low1_rx.try_recv().is_err(),
        "low-priority caller acquired gate while high-priority request was active"
    );

    // Cancel test while gate is held by high priority.
    let (cancel_tx2, cancel_rx2) = watch::channel(false);
    tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(20)).await;
        let _ = cancel_tx2.send(true);
    });
    let err = g
        .acquire_low(cancel_rx2)
        .await
        .expect_err("expected cancel while waiting");
    assert!(matches!(err, RemoteError::Canceled));

    drop(rel_high);
    let rel_low1 = tokio::time::timeout(Duration::from_secs(1), low1_rx)
        .await
        .expect("timeout waiting for low1")
        .expect("low1 dropped");

    // Second low-priority caller must serialize behind the first.
    let (low2_tx, mut low2_rx) = tokio::sync::oneshot::channel();
    let g2 = g.clone();
    tokio::spawn(async move {
        let (_tx, rx) = watch::channel(false);
        let rel = g2.acquire_low(rx).await.expect("acquire_low 2");
        let _ = low2_tx.send(rel);
    });

    tokio::time::sleep(Duration::from_millis(30)).await;
    assert!(
        low2_rx.try_recv().is_err(),
        "second low-priority caller ran concurrently with first"
    );

    drop(rel_low1);
    let rel_low2 = tokio::time::timeout(Duration::from_secs(1), low2_rx)
        .await
        .expect("timeout waiting for low2")
        .expect("low2 dropped");
    drop(rel_low2);
}

// 15. TestServerLLMChatPriorityYieldsToTranslate
#[tokio::test]
async fn test_server_llm_chat_priority_yields_to_translate() {
    let tr_entered = Arc::new(Notify::new());
    let tr_release = Arc::new(Notify::new());
    let shared = Arc::new(StubShared::default());
    let backend = Arc::new(StubLlmTranslateBackend {
        shared: shared.clone(),
        tr_entered: Some(tr_entered.clone()),
        tr_release: Some(tr_release.clone()),
        expose_llm: true,
    });
    let srv = Server::new(ServerConfig {
        translate_model: "gemma4:12b".to_string(),
        translate: Some(backend),
        ..Default::default()
    });
    let (url, _jh) = spawn_http_server(&srv).await;

    let cli = Arc::new(Client::new(&url, "").await.expect("new client"));
    cli.refresh_info(Duration::from_secs(5))
        .await
        .expect("refresh_info");
    assert!(cli.info().capabilities.llm);

    let entered_wait = tr_entered.notified();
    tokio::pin!(entered_wait);

    let cli_tr = cli.clone();
    let tr_handle = tokio::spawn(async move {
        let resp = cli_tr
            .do_stream_request(
                reqwest::Method::POST,
                "/v1/translate",
                Some(bytes::Bytes::from_static(
                    br#"{"text":"hola","target_lang":"en"}"#,
                )),
                Some("application/json"),
                &[],
            )
            .await
            .expect("translate request");
        assert_eq!(resp.status(), reqwest::StatusCode::OK);
    });

    tokio::time::timeout(Duration::from_secs(2), entered_wait)
        .await
        .expect("timed out waiting for Translate to enter backend");

    // Even with priority="normal", /v1/llm/chat always enforces low-priority gating.
    let cli_llm = cli.clone();
    let llm_handle = tokio::spawn(async move {
        cli_llm
            .llm_chat(
                LlmChatRequest {
                    messages: vec![LlmChatMessage {
                        role: "user".to_string(),
                        content: "summarize".to_string(),
                    }],
                    priority: "normal".to_string(),
                    ..Default::default()
                },
                Duration::from_secs(5),
            )
            .await
    });

    tokio::time::sleep(Duration::from_millis(35)).await;
    assert!(
        !llm_handle.is_finished(),
        "LLMChat bypassed gate while Translate was holding high priority"
    );

    tr_release.notify_waiters();
    tr_handle.await.expect("tr_handle");

    let res = tokio::time::timeout(Duration::from_secs(2), llm_handle)
        .await
        .expect("LLMChat timed out waiting for gate")
        .expect("join")
        .expect("llm_chat ok");
    assert_eq!(res.content, "summary ok");
    assert_eq!(res.model, "gemma4:12b");
    assert!(!shared.overlap.load(Ordering::SeqCst));

    cli.close().await;
}

// 16. TestServerLLMChatModelReadinessAndOwnership
#[tokio::test]
async fn test_server_llm_chat_model_readiness_and_ownership() {
    // 1. When Translate supplies LLM and model is not ready -> ErrModelNotReady.
    let shared_not_ready = Arc::new(StubShared {
        not_ready: true,
        ..Default::default()
    });
    let srv = Server::new(ServerConfig {
        translate_model: "gemma4:12b".to_string(),
        auto_install_missing: Some(false),
        translate: Some(StubLlmTranslateBackend::new(shared_not_ready)),
        ..Default::default()
    });
    let (url, _jh) = spawn_http_server(&srv).await;

    let cli = Client::new(&url, "").await.expect("new client");
    let err = cli
        .llm_chat(
            LlmChatRequest {
                messages: vec![LlmChatMessage {
                    role: "user".to_string(),
                    content: "hi".to_string(),
                }],
                ..Default::default()
            },
            Duration::from_secs(5),
        )
        .await
        .expect_err("expected model not ready");
    assert!(matches!(err, RemoteError::ModelNotReady), "got {err}");
    cli.close().await;

    // 2. Standalone ServerConfig{llm: ...} without Translate must not block on Translate readiness.
    let standalone_shared = Arc::new(StubShared {
        not_ready: true,
        ..Default::default()
    });
    let srv_standalone = Server::new(ServerConfig {
        translate_model: "gemma4:12b".to_string(),
        auto_install_missing: Some(false),
        llm: Some(Arc::new(StubLlmBackend(standalone_shared))),
        ..Default::default()
    });
    let (url_s, _jh_s) = spawn_http_server(&srv_standalone).await;

    let cli_s = Client::new(&url_s, "")
        .await
        .expect("new client standalone");
    let res = cli_s
        .llm_chat(
            LlmChatRequest {
                messages: vec![LlmChatMessage {
                    role: "user".to_string(),
                    content: "hi".to_string(),
                }],
                ..Default::default()
            },
            Duration::from_secs(5),
        )
        .await
        .expect("standalone llm_chat ok");
    assert_eq!(res.content, "summary ok");
    cli_s.close().await;
}

// 17. TestClientLLMChatRejectsCrossOriginRedirectAndPreservesOnlineOnTimeout
#[tokio::test]
async fn test_client_llm_chat_rejects_cross_origin_redirect_and_preserves_online_on_timeout() {
    let other_listener = TcpListener::bind("127.0.0.1:0").await.expect("bind other");
    let other_url = format!("http://{}", other_listener.local_addr().expect("addr"));
    let other_app = Router::new().route("/steal", post(|| async { "stolen" }));
    tokio::spawn(async move {
        let _ = axum::serve(other_listener, other_app).await;
    });

    let redir_listener = TcpListener::bind("127.0.0.1:0").await.expect("bind redir");
    let redir_url = format!("http://{}", redir_listener.local_addr().expect("addr"));
    let steal_target = format!("{other_url}/steal");
    let redir_app = Router::new()
        .route(
            "/v1/health",
            get(|| async {
                Json(serde_json::json!({"state":"ready","capabilities":{"llm":true}}))
            }),
        )
        .route(
            "/v1/info",
            get(|| async {
                Json(serde_json::json!({"state":"ready","capabilities":{"llm":true}}))
            }),
        )
        .route(
            "/v1/llm/chat",
            post(move || {
                let target = steal_target.clone();
                async move { Redirect::temporary(&target) }
            }),
        );
    tokio::spawn(async move {
        let _ = axum::serve(redir_listener, redir_app).await;
    });

    let cli = Client::new(&redir_url, "secret-token")
        .await
        .expect("new client");
    let err = cli
        .llm_chat(
            LlmChatRequest {
                messages: vec![LlmChatMessage {
                    role: "user".to_string(),
                    content: "secret prompt".to_string(),
                }],
                ..Default::default()
            },
            Duration::from_secs(5),
        )
        .await
        .expect_err("expected cross-origin redirect rejection");
    assert!(
        err.to_string().contains("cross-origin"),
        "expected cross-origin error, got {err}"
    );
    cli.close().await;

    // Deadline expiration on caller timeout must return timeout error without marking worker offline.
    let slow_listener = TcpListener::bind("127.0.0.1:0").await.expect("bind slow");
    let slow_url = format!("http://{}", slow_listener.local_addr().expect("addr"));
    let slow_app = Router::new()
        .route(
            "/v1/health",
            get(|| async {
                Json(serde_json::json!({"state":"ready","capabilities":{"llm":true}}))
            }),
        )
        .route(
            "/v1/llm/chat",
            post(|| async {
                tokio::time::sleep(Duration::from_secs(2)).await;
                Json(serde_json::json!({"content":"late"}))
            }),
        );
    tokio::spawn(async move {
        let _ = axum::serve(slow_listener, slow_app).await;
    });

    let slow_cli = Client::new(&slow_url, "").await.expect("slow client");
    assert!(slow_cli.connected());
    let err = slow_cli
        .llm_chat(
            LlmChatRequest {
                messages: vec![LlmChatMessage {
                    role: "user".to_string(),
                    content: "slow".to_string(),
                }],
                ..Default::default()
            },
            Duration::from_millis(40),
        )
        .await
        .expect_err("expected timeout");
    assert!(matches!(err, RemoteError::Timeout), "got {err}");
    assert!(
        slow_cli.connected(),
        "request timeout must not mark reachable worker offline"
    );
    slow_cli.close().await;
}

// 18. TestServerLLMChatIgnoresClientModelAndNumCtxOverrides
#[tokio::test]
async fn test_server_llm_chat_ignores_client_model_and_num_ctx_overrides() {
    let shared = Arc::new(StubShared {
        default_model: "gemma4:12b".to_string(),
        ..Default::default()
    });
    let backend = StubLlmTranslateBackend::new(shared.clone());
    let srv = Server::new(ServerConfig {
        translate_model: "gemma4:12b".to_string(),
        translate: Some(backend),
        ..Default::default()
    });
    let (url, _jh) = spawn_http_server(&srv).await;

    let cli = Client::new(&url, "").await.expect("new client");
    let resp = cli
        .do_stream_request(
            reqwest::Method::POST,
            "/v1/llm/chat",
            Some(bytes::Bytes::from_static(
                br#"{"model":"other-model:70b","num_ctx":16384,"messages":[{"role":"user","content":"hi"}]}"#,
            )),
            Some("application/json"),
            &[],
        )
        .await
        .expect("do_stream_request");
    assert_eq!(resp.status(), reqwest::StatusCode::OK);
    let body = resp.text().await.expect("text");
    assert!(
        body.contains(r#""model":"gemma4:12b""#),
        "expected gemma4:12b in response, got {body}"
    );
    assert_eq!(*shared.last_num_ctx.lock(), 0);
    cli.close().await;
}

// 19. TestServerDedicatedLLMBypassesPriorityGate
#[tokio::test]
async fn test_server_dedicated_llm_bypasses_priority_gate() {
    let tr_entered = Arc::new(Notify::new());
    let tr_release = Arc::new(Notify::new());
    let shared = Arc::new(StubShared::default());
    let backend = Arc::new(StubLlmTranslateBackend {
        shared: shared.clone(),
        tr_entered: Some(tr_entered.clone()),
        tr_release: Some(tr_release.clone()),
        expose_llm: false,
    });
    let llm_backend = Arc::new(StubLlmBackend(Arc::new(StubShared::default())));
    let srv = Server::new(ServerConfig {
        translate_model: "gemma4:12b".to_string(),
        translate: Some(backend),
        llm: Some(llm_backend),
        dedicated_llm: true,
        ..Default::default()
    });
    let (url, _jh) = spawn_http_server(&srv).await;

    let cli = Arc::new(Client::new(&url, "").await.expect("new client"));
    let entered_wait = tr_entered.notified();
    tokio::pin!(entered_wait);

    let cli_tr = cli.clone();
    let tr_handle = tokio::spawn(async move {
        let resp = cli_tr
            .do_stream_request(
                reqwest::Method::POST,
                "/v1/translate",
                Some(bytes::Bytes::from_static(
                    br#"{"text":"hola","target_lang":"en"}"#,
                )),
                Some("application/json"),
                &[],
            )
            .await
            .expect("translate");
        assert_eq!(resp.status(), reqwest::StatusCode::OK);
    });

    tokio::time::timeout(Duration::from_secs(2), entered_wait)
        .await
        .expect("timed out waiting for Translate to enter backend");

    let res = cli
        .llm_chat(
            LlmChatRequest {
                messages: vec![LlmChatMessage {
                    role: "user".to_string(),
                    content: "summarize".to_string(),
                }],
                ..Default::default()
            },
            Duration::from_secs(5),
        )
        .await
        .expect("DedicatedLLM Chat should run without blocking on Translate");
    assert_eq!(res.content, "summary ok");

    tr_release.notify_waiters();
    tr_handle.await.expect("tr_handle");
    cli.close().await;
}
