//! Unit tests mirroring `internal/app/session_llm_test.go` (3).

use std::sync::Arc;
use std::time::Duration;

use axum::extract::Request;
use axum::http::{header, StatusCode};
use axum::response::Redirect;
use axum::routing::post;
use axum::{Json, Router};
use parking_lot::Mutex;
use tc_config::{Config, TRANSLATION_PROVIDER_OLLAMA};
use tc_proto::plugin::v1::{LlmChatMessage, LlmChatRequest};
use tc_remote::{LlmChatMessage as RemoteLlmMsg, LlmChatRequest as RemoteLlmReq};
use tokio::net::TcpListener;

use tc_secrets::SecretStore;

use crate::session::Session;
use crate::session_llm::{call_local_ollama_chat, resolve_ollama_native_chat_url};
use crate::test_helpers::new_test_session;

#[test]
fn resolve_ollama_native_chat_url_cases() {
    let cases = [
        ("http://localhost:11434", "http://localhost:11434/api/chat"),
        ("http://localhost:11434/", "http://localhost:11434/api/chat"),
        (
            "http://localhost:11434/v1",
            "http://localhost:11434/api/chat",
        ),
        (
            "http://localhost:11434/v1/",
            "http://localhost:11434/api/chat",
        ),
        (
            "http://localhost:11434/v1/chat/completions",
            "http://localhost:11434/api/chat",
        ),
        (
            "https://proxy.example.com/ollama/v1",
            "https://proxy.example.com/ollama/api/chat",
        ),
        (
            "https://proxy.example.com/ollama/api/chat",
            "https://proxy.example.com/ollama/api/chat",
        ),
    ];
    for (input, want) in cases {
        let got = resolve_ollama_native_chat_url(input).unwrap();
        assert_eq!(got, want, "input={input:?}");
    }
}

#[tokio::test]
async fn handle_plugin_llm_chat_requires_enabled_ollama_fallback() {
    let mut cfg = Config::default();
    for p in &mut cfg.translation.providers {
        if p.provider == TRANSLATION_PROVIDER_OLLAMA {
            p.enabled = false;
        }
    }
    let (s, _, _) = new_test_session(cfg);

    let err = s
        .handle_plugin_llm_chat(&LlmChatRequest {
            messages: vec![LlmChatMessage {
                role: "user".into(),
                content: "hello".into(),
            }],
            ..Default::default()
        })
        .await
        .unwrap_err();
    assert!(
        err.contains("no enabled Ollama provider"),
        "unexpected err: {err}"
    );
    s.close();
}

#[tokio::test]
async fn handle_plugin_llm_chat_ollama_auth_redirect_and_semaphore_timeout() {
    let seen_auth = Arc::new(Mutex::new(String::new()));
    let seen_path = Arc::new(Mutex::new(String::new()));
    let sa = seen_auth.clone();
    let sp = seen_path.clone();

    let app = Router::new().route(
        "/proxy/api/chat",
        post(move |req: Request| {
            let sa = sa.clone();
            let sp = sp.clone();
            async move {
                *sa.lock() = req
                    .headers()
                    .get(header::AUTHORIZATION)
                    .and_then(|v| v.to_str().ok())
                    .unwrap_or("")
                    .to_string();
                *sp.lock() = req.uri().path().to_string();
                Json(serde_json::json!({
                    "message": {"content": "ok from ollama"},
                    "done_reason": "stop",
                    "prompt_eval_count": 5,
                    "eval_count": 2
                }))
            }
        }),
    );
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let srv_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let mut cfg = Config::default();
    for p in &mut cfg.translation.providers {
        if p.provider == TRANSLATION_PROVIDER_OLLAMA {
            p.enabled = true;
            p.endpoint_url = format!("http://{addr}/proxy/v1/chat/completions");
            p.model = "gemma4:12b".into();
        }
    }
    let (s, sec, _) = new_test_session(cfg);
    sec.set(
        &Session::translation_provider_secret_key(TRANSLATION_PROVIDER_OLLAMA),
        "tok-123",
    )
    .unwrap();

    let resp = s
        .handle_plugin_llm_chat(&LlmChatRequest {
            messages: vec![LlmChatMessage {
                role: "user".into(),
                content: "hi".into(),
            }],
            ..Default::default()
        })
        .await
        .unwrap();
    assert_eq!(resp.content, "ok from ollama");
    assert_eq!(*seen_path.lock(), "/proxy/api/chat");
    assert_eq!(*seen_auth.lock(), "Bearer tok-123");

    // Non-loopback insecure http:// URL must refuse Bearer token.
    let err = call_local_ollama_chat(
        "http://192.0.2.10:11434",
        "gemma4:12b",
        "tok-123",
        &RemoteLlmReq {
            messages: vec![RemoteLlmMsg {
                role: "user".into(),
                content: "hi".into(),
            }],
            ..Default::default()
        },
    )
    .await
    .unwrap_err();
    assert!(
        err.contains("non-loopback insecure"),
        "unexpected err: {err}"
    );

    // Cross-origin redirect must be rejected.
    let other_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let other_addr = other_listener.local_addr().unwrap();
    let other_srv = tokio::spawn(async move {
        let app = Router::new().route("/leak", post(|| async { StatusCode::OK }));
        let _ = axum::serve(other_listener, app).await;
    });

    let redir_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let redir_addr = redir_listener.local_addr().unwrap();
    let redir_srv = tokio::spawn(async move {
        let target = format!("http://{other_addr}/leak");
        let app = Router::new().route(
            "/api/chat",
            post(move || {
                let t = target.clone();
                async move { Redirect::temporary(&t) }
            }),
        );
        let _ = axum::serve(redir_listener, app).await;
    });

    let err = call_local_ollama_chat(
        &format!("http://{redir_addr}"),
        "gemma4:12b",
        "",
        &RemoteLlmReq {
            messages: vec![RemoteLlmMsg {
                role: "user".into(),
                content: "hi".into(),
            }],
            ..Default::default()
        },
    )
    .await
    .unwrap_err();
    assert!(
        err.contains("cross-origin redirect"),
        "unexpected err: {err}"
    );

    // Semaphore timeout check
    let _permit = s
        .acquire_plugin_llm_slot_with_timeout(Duration::from_millis(50))
        .await
        .unwrap();
    let err = s
        .acquire_plugin_llm_slot_with_timeout(Duration::from_millis(25))
        .await
        .unwrap_err();
    assert!(
        err.to_lowercase().contains("deadline") || err.to_lowercase().contains("timed out"),
        "unexpected err: {err}"
    );

    s.close();
    srv_handle.abort();
    redir_srv.abort();
    other_srv.abort();
}
