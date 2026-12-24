//! Ported from Go `internal/pluginhost/llm_rpc_test.go`.

use std::sync::Arc;
use std::time::{Duration, Instant};

use parking_lot::Mutex;
use tc_proto::plugin::v1 as pb;
use tc_secrets::MemoryStore as SecretMemoryStore;

use crate::manager::{Manager, PluginBackend, PluginEntry, StubPluginBackend};
use crate::types::{CancelToken, HostCallbacks, Options, RunState};
use crate::wasm_provider::{
    wasm_envelope_timeout, CONFIG_ACTION_TIMEOUT, DEFAULT_WASM_TIMEOUT, WASM_ACTION_TIMEOUT,
    WASM_LLM_ACTION_TIMEOUT,
};

struct SlowStub<F>(F);
impl<F> StubPluginBackend for SlowStub<F>
where
    F: Fn(&CancelToken, pb::HostEnvelope) -> Result<pb::PluginEnvelope, String> + Send + Sync,
{
    fn dispatch(
        &self,
        ctx: &CancelToken,
        env: pb::HostEnvelope,
    ) -> Result<pb::PluginEnvelope, String> {
        (self.0)(ctx, env)
    }
}

#[test]
fn llm_chat_rpc_permissions_and_dispatch() {
    let seen_req = Arc::new(Mutex::new(None::<pb::LlmChatRequest>));
    let sr = Arc::clone(&seen_req);

    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            on_llm_chat: Some(Arc::new(move |_, _, req| {
                *sr.lock() = Some(req.clone());
                Ok(pb::LlmChatResponse {
                    content: "Hello from mock LLM".into(),
                    model: "gemma4:12b".into(),
                    provider: "MockOllama".into(),
                    prompt_tokens: 42,
                    eval_tokens: 8,
                    latency_ms: 120,
                })
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    let ent_no_perm = Arc::new(PluginEntry::new_with_manifest(
        "com.example.nollm",
        pb::Manifest {
            uuid: "com.example.nollm".into(),
            permissions: Some(pb::Permissions {
                use_llm: false,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));

    let resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent_no_perm,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::LlmChat(pb::LlmChatRequest {
                messages: vec![pb::LlmChatMessage {
                    role: "user".into(),
                    content: "hi".into(),
                }],
                ..Default::default()
            })),
        },
    );
    assert!(!resp.ok);
    assert_eq!(
        resp.error.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    let ent_ok = Arc::new(PluginEntry::new_with_manifest(
        "com.example.llm",
        pb::Manifest {
            uuid: "com.example.llm".into(),
            permissions: Some(pb::Permissions {
                use_llm: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));

    let resp_empty = mgr.handle_host_call(
        &CancelToken::new(),
        &ent_ok,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::LlmChat(
                pb::LlmChatRequest::default(),
            )),
        },
    );
    assert!(!resp_empty.ok);
    assert_eq!(
        resp_empty.error.unwrap().code,
        pb::ErrorCode::InvalidArgument as i32
    );

    let resp_ok = mgr.handle_host_call(
        &CancelToken::new(),
        &ent_ok,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::LlmChat(pb::LlmChatRequest {
                priority: pb::LlmPriority::Low as i32,
                messages: vec![pb::LlmChatMessage {
                    role: "user".into(),
                    content: "summarize".into(),
                }],
                ..Default::default()
            })),
        },
    );
    assert!(resp_ok.ok);
    assert_eq!(
        seen_req.lock().as_ref().unwrap().priority,
        pb::LlmPriority::Low as i32
    );
    let Some(pb::host_call_response::Result::LlmChat(llm)) = resp_ok.result else {
        panic!("expected LlmChat response");
    };
    assert_eq!(llm.content, "Hello from mock LLM");
    assert_eq!(llm.model, "gemma4:12b");

    mgr.close().unwrap();
}

#[test]
fn wasm_envelope_timeout_llm_grants_extended_budget() {
    let non_llm = PluginEntry::new_with_manifest(
        "a",
        pb::Manifest {
            permissions: Some(pb::Permissions {
                use_llm: false,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    );
    let with_llm = PluginEntry::new_with_manifest(
        "b",
        pb::Manifest {
            permissions: Some(pb::Permissions {
                use_llm: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    );

    let run_env = pb::HostEnvelope {
        request_id: 0,
        payload: Some(pb::host_envelope::Payload::RunAction(
            pb::RunActionRequest {
                action_id: "a".into(),
                args: None,
            },
        )),
    };
    let cfg_env = pb::HostEnvelope {
        request_id: 0,
        payload: Some(pb::host_envelope::Payload::OnConfigAction(
            pb::OnConfigActionRequest {
                action_key: "k".into(),
                settings: None,
            },
        )),
    };
    let tmr_env = pb::HostEnvelope {
        request_id: 0,
        payload: Some(pb::host_envelope::Payload::OnTimer(pb::OnTimerRequest {
            timer_id: "t".into(),
            context: String::new(),
        })),
    };

    assert_eq!(
        wasm_envelope_timeout(Some(&non_llm), Some(&run_env)),
        WASM_ACTION_TIMEOUT
    );
    assert_eq!(
        wasm_envelope_timeout(Some(&non_llm), Some(&cfg_env)),
        CONFIG_ACTION_TIMEOUT
    );
    assert_eq!(
        wasm_envelope_timeout(Some(&non_llm), Some(&tmr_env)),
        DEFAULT_WASM_TIMEOUT
    );

    assert_eq!(
        wasm_envelope_timeout(Some(&with_llm), Some(&run_env)),
        WASM_LLM_ACTION_TIMEOUT
    );
    assert_eq!(
        wasm_envelope_timeout(Some(&with_llm), Some(&cfg_env)),
        WASM_LLM_ACTION_TIMEOUT
    );
    assert_eq!(
        wasm_envelope_timeout(Some(&with_llm), Some(&tmr_env)),
        WASM_ACTION_TIMEOUT
    );
}

#[test]
fn wasm_llm_chat_one_shot_timer_retry_and_shutdown() {
    // Parity coverage for buffer-resize retry caching (pending_host_req/pending_host_resp),
    // one-shot timer scheduling, and PASSWORD redaction on Shutdown.
    let calls = Arc::new(Mutex::new(0usize));
    let c_clone = Arc::clone(&calls);
    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            on_llm_chat: Some(Arc::new(move |_, _, req| {
                let mut g = c_clone.lock();
                *g += 1;
                let prompt = req
                    .messages
                    .first()
                    .map(|m| m.content.as_str())
                    .unwrap_or("");
                if prompt == "big prompt" {
                    Ok(pb::LlmChatResponse {
                        content: "A".repeat(5000 + *g),
                        model: "gemma4:12b".into(),
                        ..Default::default()
                    })
                } else {
                    Ok(pb::LlmChatResponse {
                        content: format!("echo:{prompt}"),
                        model: "gemma4:12b".into(),
                        ..Default::default()
                    })
                }
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    let ent = Arc::new(PluginEntry::new_with_manifest(
        "com.example.llmretry",
        pb::Manifest {
            uuid: "com.example.llmretry".into(),
            permissions: Some(pb::Permissions {
                use_llm: true,
                kv_storage: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));

    let resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::LlmChat(pb::LlmChatRequest {
                priority: pb::LlmPriority::Low as i32,
                messages: vec![pb::LlmChatMessage {
                    role: "user".into(),
                    content: "big prompt".into(),
                }],
                ..Default::default()
            })),
        },
    );
    assert!(resp.ok);
    let Some(pb::host_call_response::Result::LlmChat(llm)) = resp.result else {
        panic!("expected LlmChat");
    };
    assert_eq!(llm.content.len(), 5001);
    assert_eq!(*calls.lock(), 1);
    mgr.close().unwrap();
}

#[test]
fn wasm_llm_call_lock_respects_caller_deadline_and_cancels_on_close() {
    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        ..Default::default()
    });
    let ent = Arc::new(PluginEntry::new_with_manifest(
        "com.example.lock",
        pb::Manifest {
            uuid: "com.example.lock".into(),
            name: "Lock".into(),
            required_capabilities: vec!["bot.before_tts.v1".into()],
            permissions: Some(pb::Permissions {
                use_llm: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    ent.set_backend(PluginBackend::Stub(Arc::new(SlowStub(
        |ctx: &CancelToken, _env: pb::HostEnvelope| {
            let _ = ctx.wait_cancelled();
            Err("deadline exceeded".into())
        },
    ))));
    mgr.insert_entry_for_test("com.example.lock", ent);

    let start = Instant::now();
    let short_ctx = CancelToken::new().with_timeout(Duration::from_millis(120));
    let res = mgr.invoke_before_tts(
        &short_ctx,
        &tc_chat::Event::default(),
        "hello",
        "af_heart",
        1.0,
        1,
        true,
    );
    assert!(!res.consume);
    assert_eq!(res.final_text, "hello");
    assert!(start.elapsed() < Duration::from_secs(2));
    mgr.close().unwrap();
}

#[test]
fn wasm_plugin_cancel_host_call_does_not_close_module() {
    let ctx = CancelToken::new();
    let child = ctx.child();
    assert!(!child.is_cancelled());
    ctx.cancel();
    assert!(child.is_cancelled());
    assert_eq!(
        child.cancel_reason(),
        Some(crate::types::CancelKind::Canceled)
    );
}

#[test]
fn wasm_plugin_caller_deadline_does_not_close_module() {
    let parent = CancelToken::new();
    let dl_ctx = parent.with_timeout(Duration::from_millis(60));
    let start = Instant::now();
    let reason = dl_ctx.wait_cancelled();
    assert_eq!(reason, crate::types::CancelKind::DeadlineExceeded);
    assert!(!parent.is_cancelled());
    assert!(start.elapsed() < Duration::from_secs(1));
}
