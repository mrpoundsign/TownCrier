//! Ported from Go `internal/pluginhost/pluginhost_test.go`.

use std::collections::{BTreeMap, HashMap};
use std::fs;
use std::sync::atomic::{AtomicI32, Ordering};
use std::sync::{mpsc, Arc};
use std::thread;
use std::time::{Duration, Instant};

use axum::{
    http::{HeaderValue, StatusCode},
    response::IntoResponse,
    routing::get,
    Router,
};
use parking_lot::Mutex;
use serde_json::Value;
use tc_chat::Event;
use tc_config::{Config, TrustedNativePlugin};
use tc_pluginsdk::{get_setting_number, get_setting_string};
use tc_proto::plugin::v1 as pb;
use tc_secrets::MemoryStore as SecretMemoryStore;

use crate::http::{execute_http, is_host_allowed};
use crate::kvstore::KvStore;
use crate::manager::{Manager, PluginBackend, PluginEntry, StubPluginBackend};
use crate::native_provider::{resolve_native_work_dir, NativeDescriptor};
use crate::types::{CancelToken, HostCallbacks, Options, PluginUiUpdate, RunState};
use crate::version::{check_capabilities, check_version, validate_manifest};

struct FnStub<F>(F);
impl<F> StubPluginBackend for FnStub<F>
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
fn check_version_and_capabilities() {
    assert!(check_version(1, 0).is_none());

    let err_zero = check_version(0, 0).unwrap();
    assert_eq!(err_zero.code, pb::ErrorCode::UnsupportedApiVersion as i32);

    let err_major = check_version(2, 0).unwrap();
    assert_eq!(err_major.code, pb::ErrorCode::UnsupportedApiVersion as i32);
    assert!(err_major.message.contains("update TownCrier"));

    let err_minor = check_version(1, 99).unwrap();
    assert_eq!(err_minor.code, pb::ErrorCode::UnsupportedApiVersion as i32);
    assert!(err_minor.message.contains("v1.99+"));

    assert!(check_capabilities(&["core.v1".into(), "kv.v1".into()]).is_none());
    let err_cap = check_capabilities(&["core.v1".into(), "future.v9".into()]).unwrap();
    assert_eq!(err_cap.code, pb::ErrorCode::UnsupportedCapability as i32);
    assert_eq!(err_cap.missing_capability, "future.v9");
}

#[test]
fn kvstore_lifecycle() {
    let kv = KvStore::new(":memory:");
    let (_, found) = kv.get("com.example.p", "count").unwrap();
    assert!(!found);

    kv.set("com.example.p", "count", b"42").unwrap();
    kv.set("com.example.p", "user:alice", b"10").unwrap();
    kv.set("com.example.other", "count", b"99").unwrap();

    let (val, found) = kv.get("com.example.p", "count").unwrap();
    assert!(found);
    assert_eq!(val, b"42");

    let keys = kv.list("com.example.p", "user:", 0).unwrap();
    assert_eq!(keys, vec!["user:alice"]);

    kv.delete("com.example.p", "count").unwrap();
    let (_, found) = kv.get("com.example.p", "count").unwrap();
    assert!(!found);

    let (val_other, found_other) = kv.get("com.example.other", "count").unwrap();
    assert!(found_other);
    assert_eq!(val_other, b"99");

    kv.close();
}

#[test]
fn kvstore_file_backed_concurrent_sets() {
    let tmp = tempfile::tempdir().unwrap();
    let db_path = tmp.path().join("plugin_kv.db");
    let kv = Arc::new(KvStore::new(db_path.to_string_lossy().to_string()));

    let mut handles = Vec::new();
    for i in 0..20 {
        let kv_c = Arc::clone(&kv);
        handles.push(thread::spawn(move || {
            let key = format!("k-{i}");
            kv_c.set("com.example.concurrent", &key, b"val").unwrap();
        }));
    }
    for h in handles {
        h.join().unwrap();
    }

    let keys = kv.list("com.example.concurrent", "", 100).unwrap();
    assert_eq!(keys.len(), 20);
    kv.close();
}

#[test]
fn is_host_allowed_and_execute_http() {
    assert!(is_host_allowed(
        "https://api.twitch.tv/helix/users",
        &["api.twitch.tv".into()]
    ));
    assert!(is_host_allowed(
        "https://sub.example.com/path",
        &["*.example.com".into()]
    ));
    assert!(!is_host_allowed(
        "https://example.com/path",
        &["*.example.com".into()]
    ));
    assert!(!is_host_allowed(
        "http://user:pass@api.twitch.tv/",
        &["api.twitch.tv".into()]
    ));
    assert!(!is_host_allowed("file:///etc/passwd", &["*".into()]));

    let disallowed_hits = Arc::new(AtomicI32::new(0));
    let dh_clone = Arc::clone(&disallowed_hits);

    let rt = crate::http::io_runtime();
    let (main_addr, target_addr, redir_addr, stop_tx, join) = rt.block_on(async move {
        let main_app = Router::new().route(
            "/",
            get(|| async {
                let mut headers = axum::http::HeaderMap::new();
                headers.insert("X-Test", HeaderValue::from_static("ok"));
                (StatusCode::OK, headers, "pong")
            }),
        );
        let main_ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let main_addr = main_ln.local_addr().unwrap();

        let target_app = Router::new().route(
            "/internal",
            get(move || {
                let dh = Arc::clone(&dh_clone);
                async move {
                    dh.fetch_add(1, Ordering::SeqCst);
                    "secret"
                }
            }),
        );
        let target_ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let target_addr = target_ln.local_addr().unwrap();

        let loc = format!("http://{target_addr}/internal");
        let redir_app = Router::new().route(
            "/start",
            get(move || {
                let loc = loc.clone();
                async move {
                    let mut resp = StatusCode::FOUND.into_response();
                    resp.headers_mut()
                        .insert("location", HeaderValue::from_str(&loc).unwrap());
                    resp
                }
            }),
        );
        let redir_ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let redir_addr = redir_ln.local_addr().unwrap();

        let (tx, rx) = tokio::sync::watch::channel(false);
        let mut r1 = rx.clone();
        let mut r2 = rx.clone();
        let mut r3 = rx;
        let h1 = tokio::spawn(async move {
            let _ = axum::serve(main_ln, main_app)
                .with_graceful_shutdown(async move {
                    let _ = r1.changed().await;
                })
                .await;
        });
        let h2 = tokio::spawn(async move {
            let _ = axum::serve(target_ln, target_app)
                .with_graceful_shutdown(async move {
                    let _ = r2.changed().await;
                })
                .await;
        });
        let h3 = tokio::spawn(async move {
            let _ = axum::serve(redir_ln, redir_app)
                .with_graceful_shutdown(async move {
                    let _ = r3.changed().await;
                })
                .await;
        });
        (main_addr, target_addr, redir_addr, tx, (h1, h2, h3))
    });

    let (_, api_err) = execute_http(
        &["example.com".into()],
        true,
        Some(&pb::HttpRequest {
            method: "GET".into(),
            url: format!("http://{main_addr}/"),
            ..Default::default()
        }),
    );
    assert_eq!(
        api_err.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    let (resp, api_err) = execute_http(
        &["127.0.0.1:*".into()],
        true,
        Some(&pb::HttpRequest {
            method: "GET".into(),
            url: format!("http://{main_addr}/"),
            ..Default::default()
        }),
    );
    assert!(api_err.is_none());
    let resp = resp.unwrap();
    assert_eq!(resp.status, 200);
    assert_eq!(resp.body, b"pong");
    assert_eq!(resp.headers.get("x-test").map(String::as_str), Some("ok"));

    // Redirect to disallowed host must be blocked without hitting target server.
    let (redir_resp, redir_err) = execute_http(
        &[redir_addr.to_string()],
        true,
        Some(&pb::HttpRequest {
            method: "GET".into(),
            url: format!("http://{redir_addr}/start"),
            ..Default::default()
        }),
    );
    assert_eq!(
        redir_err.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );
    assert_eq!(redir_resp.unwrap().status, 403);
    assert_eq!(disallowed_hits.load(Ordering::SeqCst), 0);

    // Redirect to explicitly allowed host succeeds.
    let (ok_resp, ok_err) = execute_http(
        &[redir_addr.to_string(), target_addr.to_string()],
        true,
        Some(&pb::HttpRequest {
            method: "GET".into(),
            url: format!("http://{redir_addr}/start"),
            ..Default::default()
        }),
    );
    assert!(ok_err.is_none());
    let ok_resp = ok_resp.unwrap();
    assert_eq!(ok_resp.status, 200);
    assert_eq!(ok_resp.body, b"secret");
    assert_eq!(disallowed_hits.load(Ordering::SeqCst), 1);

    let _ = stop_tx.send(true);
    rt.block_on(async {
        let _ = join.0.await;
        let _ = join.1.await;
        let _ = join.2.await;
    });
}

#[test]
fn settings_keyring_routing() {
    let cfg = Arc::new(Mutex::new(Config::default()));
    let sec = Arc::new(SecretMemoryStore::new());
    let cfg_get = Arc::clone(&cfg);
    let cfg_upd = Arc::clone(&cfg);
    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(sec),
        callbacks: HostCallbacks {
            get_config: Some(Arc::new(move || cfg_get.lock().clone())),
            update_config: Some(Arc::new(move |f: &mut dyn FnMut(&mut Config)| {
                f(&mut cfg_upd.lock());
                Ok(())
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    let uuid = "com.example.secret";
    mgr.insert_entry_for_test(
        uuid,
        Arc::new(PluginEntry::new_with_manifest(
            uuid,
            pb::Manifest {
                uuid: uuid.into(),
                name: "Secret Plugin".into(),
                global_settings_schema: vec![
                    pb::SettingField {
                        key: "greeting".into(),
                        r#type: pb::SettingFieldType::Text as i32,
                        ..Default::default()
                    },
                    pb::SettingField {
                        key: "apiKey".into(),
                        r#type: pb::SettingFieldType::Password as i32,
                        ..Default::default()
                    },
                ],
                ..Default::default()
            },
            pb::RuntimeKind::Wasm,
            RunState::Stopped,
        )),
    );

    let mut form = BTreeMap::new();
    form.insert("greeting".into(), Value::String("hi".into()));
    form.insert("apiKey".into(), Value::String("super-secret".into()));
    mgr.save_global_settings_from_ui(uuid, &form, &[]).unwrap();

    {
        let c = cfg.lock();
        assert!(!c.plugins.plugin_settings[uuid].contains_key("apiKey"));
        assert_eq!(
            c.plugins.plugin_settings[uuid]["greeting"],
            Value::String("hi".into())
        );
    }
    assert!(mgr.has_secret(uuid, "apiKey"));

    let merged = mgr.get_global_settings(uuid);
    assert_eq!(get_setting_string(Some(&merged), "greeting", ""), "hi");
    assert_eq!(
        get_setting_string(Some(&merged), "apiKey", ""),
        "super-secret"
    );

    let mut form2 = BTreeMap::new();
    form2.insert("greeting".into(), Value::String("yo".into()));
    mgr.save_global_settings_from_ui(uuid, &form2, &[]).unwrap();
    assert!(mgr.has_secret(uuid, "apiKey"));

    mgr.save_global_settings_from_ui(uuid, &form2, &["apiKey".into()])
        .unwrap();
    assert!(!mgr.has_secret(uuid, "apiKey"));

    mgr.close().unwrap();
}

#[test]
fn native_trust_gate_and_tamper_detection() {
    let base = tempfile::tempdir().unwrap();
    let plug_dir = base.path().join("native").join("demo");
    fs::create_dir_all(&plug_dir).unwrap();
    let bin_path = plug_dir.join("demo.bin");
    fs::write(&bin_path, b"binary-v1").unwrap();

    let manifest_json = r#"{
        "uuid": "com.example.native.demo",
        "name": "Demo Native",
        "version": "1.0.0",
        "binaries": {
            "linux/amd64": "demo.bin",
            "windows/amd64": "demo.bin",
            "darwin/arm64": "demo.bin",
            "darwin/amd64": "demo.bin"
        }
    }"#;
    fs::write(plug_dir.join("plugin.json"), manifest_json).unwrap();

    let cfg = Arc::new(Mutex::new(Config::default()));
    let cg = Arc::clone(&cfg);
    let cu = Arc::clone(&cfg);
    let mgr = Manager::new(Options {
        base_dir: base.path().to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            get_config: Some(Arc::new(move || cg.lock().clone())),
            update_config: Some(Arc::new(move |f: &mut dyn FnMut(&mut Config)| {
                f(&mut cu.lock());
                Ok(())
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    mgr.start().unwrap();
    let list = mgr.plugins();
    assert_eq!(list.len(), 1);
    assert_eq!(list[0].state, RunState::AwaitingTrust);
    let orig_hash = list[0].binary_sha256.clone();
    assert!(!orig_hash.is_empty());

    cfg.lock().plugins.trusted_native.insert(
        "com.example.native.demo".into(),
        TrustedNativePlugin {
            sha256: orig_hash.clone(),
            ..Default::default()
        },
    );
    fs::write(&bin_path, b"binary-tampered").unwrap();
    mgr.reload().unwrap();
    let list = mgr.plugins();
    assert_eq!(list.len(), 1);
    assert_eq!(list[0].state, RunState::AwaitingTrust);
    assert_ne!(list[0].binary_sha256, orig_hash);

    mgr.close().unwrap();
}

#[test]
fn native_link_discovery_and_security_boundaries() {
    let root = tempfile::tempdir().unwrap();
    let base_dir = root.path().join("towncrier-plugins");
    let native_dir = base_dir.join("native");
    fs::create_dir_all(&native_dir).unwrap();

    let external_dir = root.path().join("CrowdDJ");
    fs::create_dir_all(&external_dir).unwrap();
    fs::write(external_dir.join("demo.bin"), b"crowddj-bin").unwrap();

    let manifest_json = r#"{
        "uuid": "com.example.native.linked",
        "name": "Linked Native",
        "version": "1.0.0",
        "binaries": {
            "linux/amd64": "demo.bin",
            "windows/amd64": "demo.bin",
            "darwin/arm64": "demo.bin",
            "darwin/amd64": "demo.bin"
        }
    }"#;
    fs::write(external_dir.join("plugin.json"), manifest_json).unwrap();
    let mut bom_link = vec![0xEF, 0xBB, 0xBF];
    bom_link.extend_from_slice(
        format!(
            r#"{{"plugin_dir":"{}"}}"#,
            external_dir.to_string_lossy().replace('\\', "/")
        )
        .as_bytes(),
    );
    fs::write(native_dir.join("crowddj.link.json"), bom_link).unwrap();

    // Invalid links must be ignored cleanly.
    fs::write(
        native_dir.join("rel.link.json"),
        br#"{"plugin_dir":"relative/dir"}"#,
    )
    .unwrap();
    fs::write(native_dir.join("bad.link.json"), b"{not-json").unwrap();
    fs::write(
        native_dir.join("missing.link.json"),
        format!(
            r#"{{"plugin_dir":"{}"}}"#,
            root.path()
                .join("MissingApp")
                .to_string_lossy()
                .replace('\\', "/")
        ),
    )
    .unwrap();

    // Escaping binary path must still fail validation.
    let escape_dir = root.path().join("EscapePlugin");
    fs::create_dir_all(&escape_dir).unwrap();
    let escape_manifest = r#"{
        "uuid": "com.example.native.escape",
        "name": "Escape Native",
        "version": "1.0.0",
        "binaries": {
            "linux/amd64": "../CrowdDJ/demo.bin",
            "windows/amd64": "../CrowdDJ/demo.bin",
            "darwin/arm64": "../CrowdDJ/demo.bin",
            "darwin/amd64": "../CrowdDJ/demo.bin"
        }
    }"#;
    fs::write(escape_dir.join("plugin.json"), escape_manifest).unwrap();
    fs::write(
        native_dir.join("escape.link.json"),
        format!(
            r#"{{"plugin_dir":"{}"}}"#,
            escape_dir.to_string_lossy().replace('\\', "/")
        ),
    )
    .unwrap();

    let cfg = Arc::new(Mutex::new(Config::default()));
    let cg = Arc::clone(&cfg);
    let mgr = Manager::new(Options {
        base_dir: base_dir.to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            get_config: Some(Arc::new(move || cg.lock().clone())),
            ..Default::default()
        },
        ..Default::default()
    });

    mgr.start().unwrap();
    let list = mgr.plugins();
    assert_eq!(list.len(), 2);
    let by_uuid: HashMap<_, _> = list.into_iter().map(|s| (s.uuid.clone(), s)).collect();

    let linked = &by_uuid["com.example.native.linked"];
    assert_eq!(linked.state, RunState::AwaitingTrust);
    assert!(!linked.binary_sha256.is_empty());

    let escaped = &by_uuid["com.example.native.escape"];
    assert_eq!(escaped.state, RunState::Error);
    assert!(
        escaped.error.contains("escapes plugin directory"),
        "err={}",
        escaped.error
    );
    mgr.close().unwrap();
}

#[test]
fn validate_manifest_ui_views_permission() {
    let err = validate_manifest(Some(&pb::Manifest {
        uuid: "com.example.noui".into(),
        name: "No UI Perm".into(),
        views: vec![pb::ViewDescriptor {
            id: "main".into(),
            title: "Main".into(),
            placement: pb::ViewPlacement::MainTab as i32,
            ..Default::default()
        }],
        ..Default::default()
    }))
    .unwrap();
    assert_eq!(err.code, pb::ErrorCode::PermissionDenied as i32);

    assert!(validate_manifest(Some(&pb::Manifest {
        uuid: "com.example.ui".into(),
        name: "UI Perm".into(),
        permissions: Some(pb::Permissions {
            ui_views: true,
            ..Default::default()
        }),
        views: vec![pb::ViewDescriptor {
            id: "main".into(),
            title: "Main".into(),
            placement: pb::ViewPlacement::MainTab as i32,
            ..Default::default()
        }],
        ..Default::default()
    }))
    .is_none());
}

#[test]
fn push_ui_update_host_call_and_subscription() {
    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        ..Default::default()
    });
    let got = Arc::new(Mutex::new(Vec::<PluginUiUpdate>::new()));
    let got_c = Arc::clone(&got);
    let sub_id = mgr.subscribe_ui_update(Arc::new(move |u| got_c.lock().push(u)));

    let ent_no_perm = Arc::new(PluginEntry::new_with_manifest(
        "com.example.noperm",
        pb::Manifest {
            uuid: "com.example.noperm".into(),
            permissions: Some(pb::Permissions {
                ui_views: false,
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
            payload: Some(pb::plugin_envelope::Payload::PushUiPatch(
                pb::UiPatchBatch {
                    view_id: "main".into(),
                    base_revision: 1,
                    revision: 2,
                    ..Default::default()
                },
            )),
        },
    );
    assert!(!resp.ok);
    assert_eq!(
        resp.error.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    let ent_ok = Arc::new(PluginEntry::new_with_manifest(
        "com.example.ui",
        pb::Manifest {
            uuid: "com.example.ui".into(),
            permissions: Some(pb::Permissions {
                ui_views: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    assert!(
        mgr.handle_host_call(
            &CancelToken::new(),
            &ent_ok,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::PushUiSnapshot(
                    pb::UiSnapshot {
                        view_id: "main".into(),
                        revision: 1,
                        ..Default::default()
                    },
                )),
            },
        )
        .ok
    );
    assert!(
        mgr.handle_host_call(
            &CancelToken::new(),
            &ent_ok,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::PushUiPatch(
                    pb::UiPatchBatch {
                        view_id: "main".into(),
                        base_revision: 1,
                        revision: 2,
                        ..Default::default()
                    },
                )),
            },
        )
        .ok
    );

    let list = got.lock();
    assert_eq!(list.len(), 2);
    assert!(list[0].snapshot.is_some());
    assert!(list[1].patch.is_some());
    mgr.unsubscribe_ui_update(sub_id);
    mgr.close().unwrap();
}

#[test]
fn before_tts_and_run_plugin_action_and_bot_host_calls() {
    let sent_chat = Arc::new(Mutex::new(None::<pb::SendChatRequest>));
    let mod_req = Arc::new(Mutex::new(None::<pb::ModerateRequest>));
    let set_var_req = Arc::new(Mutex::new(None::<pb::SetVarRequest>));
    let emitted_trig = Arc::new(Mutex::new(None::<pb::EmitTriggerRequest>));
    let ran_action = Arc::new(Mutex::new(None::<pb::RunBotActionRequest>));

    let sc = Arc::clone(&sent_chat);
    let mr = Arc::clone(&mod_req);
    let sv = Arc::clone(&set_var_req);
    let et = Arc::clone(&emitted_trig);
    let ra = Arc::clone(&ran_action);

    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            on_send_chat: Some(Arc::new(move |_, _, req| {
                *sc.lock() = Some(req.clone());
                Ok(())
            })),
            on_moderate: Some(Arc::new(move |_, _, req| {
                *mr.lock() = Some(req.clone());
                Ok(())
            })),
            on_get_var: Some(Arc::new(|_, _, req| {
                if req.key == "points" {
                    Ok((
                        Some(pb::ActionValue {
                            kind: Some(pb::action_value::Kind::IntVal(77)),
                        }),
                        true,
                    ))
                } else {
                    Ok((None, false))
                }
            })),
            on_set_var: Some(Arc::new(move |_, _, req| {
                *sv.lock() = Some(req.clone());
                Ok(())
            })),
            on_emit_trigger: Some(Arc::new(move |_, _, req| {
                *et.lock() = Some(req.clone());
                Ok(())
            })),
            on_run_bot_action: Some(Arc::new(move |_, _, req| {
                *ra.lock() = Some(req.clone());
                Ok(())
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    let ent = Arc::new(PluginEntry::new_with_manifest(
        "com.example.bot",
        pb::Manifest {
            uuid: "com.example.bot".into(),
            name: "Bot Plugin".into(),
            subscribed_events: vec!["before_tts".into()],
            permissions: Some(pb::Permissions {
                read_events: true,
                send_chat: true,
                moderate: true,
                kv_storage: true,
                run_actions: true,
                ..Default::default()
            }),
            actions: vec![pb::ActionDescriptor {
                id: "shout".into(),
                name: "Shout".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    ent.set_backend(PluginBackend::Stub(Arc::new(FnStub(
        |_: &CancelToken, env: pb::HostEnvelope| match env.payload {
            Some(pb::host_envelope::Payload::BeforeTts(req)) => {
                if req.proposed_text == "secret command" {
                    Ok(pb::PluginEnvelope {
                        request_id: 0,
                        payload: Some(pb::plugin_envelope::Payload::BeforeTtsResponse(
                            pb::BeforeTtsResponse {
                                consume: true,
                                ..Default::default()
                            },
                        )),
                    })
                } else {
                    Ok(pb::PluginEnvelope {
                        request_id: 0,
                        payload: Some(pb::plugin_envelope::Payload::BeforeTtsResponse(
                            pb::BeforeTtsResponse {
                                override_text: "rewritten text".into(),
                                override_voice: "af_heart".into(),
                                override_speed: 1.25,
                                consume: false,
                            },
                        )),
                    })
                }
            }
            Some(pb::host_envelope::Payload::RunAction(ra)) => {
                let mut args = HashMap::new();
                args.insert(
                    "result".into(),
                    pb::ActionValue {
                        kind: Some(pb::action_value::Kind::StringVal(format!(
                            "ok-{}",
                            ra.action_id
                        ))),
                    },
                );
                Ok(pb::PluginEnvelope {
                    request_id: 0,
                    payload: Some(pb::plugin_envelope::Payload::RunActionResponse(
                        pb::RunActionResponse {
                            continue_chain: true,
                            updated_args: Some(pb::ActionArgs { args }),
                            error: None,
                        },
                    )),
                })
            }
            _ => Ok(pb::PluginEnvelope::default()),
        },
    ))));
    mgr.insert_entry_for_test("com.example.bot", Arc::clone(&ent));

    let res = mgr.invoke_before_tts(
        &CancelToken::new(),
        &Event::default(),
        "hello",
        "af_bella",
        1.0,
        1,
        true,
    );
    assert!(!res.consume);
    assert_eq!(res.final_text, "rewritten text");
    assert_eq!(res.final_voice, "af_heart");
    assert!((res.final_speed - 1.25).abs() < 0.01);

    let res2 = mgr.invoke_before_tts(
        &CancelToken::new(),
        &Event::default(),
        "secret command",
        "af_bella",
        1.0,
        1,
        true,
    );
    assert!(res2.consume);

    let (cont, upd) = mgr
        .run_plugin_action(&CancelToken::new(), "com.example.bot", "shout", None)
        .unwrap();
    assert!(cont);
    assert_eq!(
        upd.unwrap().args["result"].kind,
        Some(pb::action_value::Kind::StringVal("ok-shout".into()))
    );

    let ctx = CancelToken::new();
    assert!(
        mgr.handle_host_call(
            &ctx,
            &ent,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::SendChat(
                    pb::SendChatRequest {
                        platform: "twitch".into(),
                        text: "hi".into(),
                        ..Default::default()
                    },
                )),
            },
        )
        .ok
    );
    assert_eq!(sent_chat.lock().as_ref().unwrap().text, "hi");

    assert!(
        mgr.handle_host_call(
            &ctx,
            &ent,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::Moderate(
                    pb::ModerateRequest {
                        platform: "twitch".into(),
                        action: "timeout".into(),
                        user_name: "troll".into(),
                        duration_seconds: 60,
                        ..Default::default()
                    },
                )),
            },
        )
        .ok
    );
    assert_eq!(mod_req.lock().as_ref().unwrap().user_name, "troll");

    let gv = mgr.handle_host_call(
        &ctx,
        &ent,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::GetVar(pb::GetVarRequest {
                key: "points".into(),
                ..Default::default()
            })),
        },
    );
    assert!(gv.ok);
    if let Some(pb::host_call_response::Result::GetVar(g)) = gv.result {
        assert!(g.found);
        assert_eq!(
            g.value.unwrap().kind,
            Some(pb::action_value::Kind::IntVal(77))
        );
    } else {
        panic!("expected GetVar");
    }

    assert!(
        mgr.handle_host_call(
            &ctx,
            &ent,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::SetVar(pb::SetVarRequest {
                    key: "points".into(),
                    value: Some(pb::ActionValue {
                        kind: Some(pb::action_value::Kind::IntVal(80)),
                    }),
                    ..Default::default()
                })),
            },
        )
        .ok
    );
    assert_eq!(
        set_var_req
            .lock()
            .as_ref()
            .unwrap()
            .value
            .as_ref()
            .unwrap()
            .kind,
        Some(pb::action_value::Kind::IntVal(80))
    );

    assert!(
        mgr.handle_host_call(
            &ctx,
            &ent,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::EmitTrigger(
                    pb::EmitTriggerRequest {
                        trigger_id: "on_custom".into(),
                        ..Default::default()
                    },
                )),
            },
        )
        .ok
    );
    assert_eq!(
        emitted_trig.lock().as_ref().unwrap().trigger_id,
        "on_custom"
    );

    assert!(
        mgr.handle_host_call(
            &ctx,
            &ent,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::RunBotAction(
                    pb::RunBotActionRequest {
                        action_id_or_name: "act1".into(),
                        run_immediately: true,
                        ..Default::default()
                    },
                )),
            },
        )
        .ok
    );
    assert_eq!(
        ran_action.lock().as_ref().unwrap().action_id_or_name,
        "act1"
    );

    let denied = Arc::new(PluginEntry::new_with_manifest(
        "com.example.denied",
        pb::Manifest {
            uuid: "com.example.denied".into(),
            permissions: Some(pb::Permissions::default()),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    let dr = mgr.handle_host_call(
        &ctx,
        &denied,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SendChat(
                pb::SendChatRequest {
                    text: "hi".into(),
                    ..Default::default()
                },
            )),
        },
    );
    assert!(!dr.ok);
    assert_eq!(
        dr.error.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    mgr.close().unwrap();
}

#[test]
fn before_tts_middleware_and_timeout_budget() {
    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        ..Default::default()
    });
    let ent = Arc::new(PluginEntry::new_with_manifest(
        "com.example.rewriter",
        pb::Manifest {
            uuid: "com.example.rewriter".into(),
            name: "Rewriter".into(),
            required_capabilities: vec!["bot.before_tts.v1".into()],
            subscribed_events: vec!["before_tts".into()],
            permissions: Some(pb::Permissions {
                read_events: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    ent.set_backend(PluginBackend::Stub(Arc::new(FnStub(
        |_: &CancelToken, env: pb::HostEnvelope| {
            if let Some(pb::host_envelope::Payload::BeforeTts(req)) = env.payload {
                let consume = req.event.as_ref().is_some_and(|e| e.text == "suppress me");
                return Ok(pb::PluginEnvelope {
                    request_id: 0,
                    payload: Some(pb::plugin_envelope::Payload::BeforeTtsResponse(
                        pb::BeforeTtsResponse {
                            consume,
                            override_text: format!("Rewritten: {}", req.proposed_text),
                            override_voice: "bf_emma".into(),
                            override_speed: 1.25,
                        },
                    )),
                });
            }
            Ok(pb::PluginEnvelope::default())
        },
    ))));
    mgr.insert_entry_for_test("com.example.rewriter", Arc::clone(&ent));

    let ev = Event {
        platform: "twitch".into(),
        kind: tc_chat::EventKind::Message,
        user_name: "alice".into(),
        text: "hello world".into(),
        ..Default::default()
    };
    let r = mgr.invoke_before_tts(
        &CancelToken::new(),
        &ev,
        "hello world",
        "af_heart",
        1.0,
        7,
        true,
    );
    assert!(!r.consume);
    assert_eq!(r.final_text, "Rewritten: hello world");
    assert_eq!(r.final_voice, "bf_emma");
    assert!((r.final_speed - 1.25).abs() < 0.001);

    let ev_sup = Event {
        text: "suppress me".into(),
        ..ev.clone()
    };
    let r2 = mgr.invoke_before_tts(
        &CancelToken::new(),
        &ev_sup,
        "suppress me",
        "af_heart",
        1.0,
        7,
        true,
    );
    assert!(r2.consume);

    ent.set_backend(PluginBackend::Stub(Arc::new(FnStub(
        |ctx: &CancelToken, _: pb::HostEnvelope| {
            let _ = ctx.wait_cancelled();
            Err("deadline exceeded".into())
        },
    ))));
    let start = Instant::now();
    let r3 = mgr.invoke_before_tts(
        &CancelToken::new(),
        &ev,
        "original",
        "af_heart",
        1.0,
        7,
        true,
    );
    assert!(!r3.consume);
    assert_eq!(r3.final_text, "original");
    assert!(start.elapsed() < Duration::from_millis(900));

    mgr.close().unwrap();
}

#[test]
fn run_plugin_action_and_bot_host_calls() {
    let vars = Arc::new(Mutex::new(HashMap::<String, pb::ActionValue>::new()));
    let vc_get = Arc::clone(&vars);
    let vc_set = Arc::clone(&vars);
    let sent_chat = Arc::new(Mutex::new(None::<pb::SendChatRequest>));
    let mod_req = Arc::new(Mutex::new(None::<pb::ModerateRequest>));
    let emitted = Arc::new(Mutex::new(None::<pb::EmitTriggerRequest>));
    let ran_action = Arc::new(Mutex::new(None::<pb::RunBotActionRequest>));
    let sc = Arc::clone(&sent_chat);
    let mr = Arc::clone(&mod_req);
    let em = Arc::clone(&emitted);
    let ra = Arc::clone(&ran_action);

    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            on_send_chat: Some(Arc::new(move |_, _, req| {
                *sc.lock() = Some(req.clone());
                Ok(())
            })),
            on_moderate: Some(Arc::new(move |_, _, req| {
                *mr.lock() = Some(req.clone());
                Ok(())
            })),
            on_get_var: Some(Arc::new(move |_, _, req| {
                let v = vc_get.lock().get(&req.key).cloned();
                let found = v.is_some();
                Ok((v, found))
            })),
            on_set_var: Some(Arc::new(move |_, _, req| {
                if req.delete {
                    vc_set.lock().remove(&req.key);
                } else if let Some(val) = &req.value {
                    vc_set.lock().insert(req.key.clone(), val.clone());
                }
                Ok(())
            })),
            on_emit_trigger: Some(Arc::new(move |_, _, req| {
                *em.lock() = Some(req.clone());
                Ok(())
            })),
            on_run_bot_action: Some(Arc::new(move |_, _, req| {
                *ra.lock() = Some(req.clone());
                Ok(())
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    let ent = Arc::new(PluginEntry::new_with_manifest(
        "com.example.botplug",
        pb::Manifest {
            uuid: "com.example.botplug".into(),
            name: "BotPlugin".into(),
            required_capabilities: vec![
                "bot.actions.v1".into(),
                "bot.chat.v1".into(),
                "bot.moderate.v1".into(),
                "bot.variables.v1".into(),
            ],
            permissions: Some(pb::Permissions {
                send_chat: true,
                moderate: true,
                kv_storage: true,
                run_actions: true,
                ..Default::default()
            }),
            actions: vec![pb::ActionDescriptor {
                id: "do_thing".into(),
                name: "Do Thing".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    ent.set_backend(PluginBackend::Stub(Arc::new(FnStub(
        |_: &CancelToken, env: pb::HostEnvelope| {
            let mut args = HashMap::new();
            args.insert(
                "out".into(),
                pb::ActionValue {
                    kind: Some(pb::action_value::Kind::StringVal("done".into())),
                },
            );
            Ok(pb::PluginEnvelope {
                request_id: env.request_id,
                payload: Some(pb::plugin_envelope::Payload::RunActionResponse(
                    pb::RunActionResponse {
                        continue_chain: true,
                        updated_args: Some(pb::ActionArgs { args }),
                        error: None,
                    },
                )),
            })
        },
    ))));
    mgr.insert_entry_for_test("com.example.botplug", Arc::clone(&ent));

    let (cont, out_args) = mgr
        .run_plugin_action(&CancelToken::new(), "com.example.botplug", "do_thing", None)
        .unwrap();
    assert!(cont);
    assert_eq!(
        out_args.unwrap().args["out"].kind,
        Some(pb::action_value::Kind::StringVal("done".into()))
    );

    assert!(
        mgr.handle_host_call(
            &CancelToken::new(),
            &ent,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::UpdateActionVisual(
                    pb::ActionVisualState {
                        action_id: "do_thing".into(),
                        title: "PLAY".into(),
                        subtitle: "PLAYING".into(),
                        color: "#22C55E".into(),
                        image_data_uri: "data:image/svg+xml;utf8,abc".into(),
                        ..Default::default()
                    },
                )),
            },
        )
        .ok
    );
    let plugins = mgr.plugins();
    assert_eq!(plugins.len(), 1);
    assert_eq!(plugins[0].action_visuals["do_thing"].subtitle, "PLAYING");

    mgr.close().unwrap();
}

#[test]
fn overlay_widgets_capability_validation_and_style_notify() {
    assert!(check_version(1, 1).is_none());
    assert!(check_capabilities(&["core.v1".into(), "overlay.widgets.v1".into()]).is_none());

    assert_eq!(
        validate_manifest(Some(&pb::Manifest {
            uuid: "com.example.noperm".into(),
            name: "NoPerm".into(),
            overlay_widgets: vec![pb::OverlayWidgetDescriptor {
                id: "now_playing".into(),
                name: "Now Playing".into(),
                ..Default::default()
            }],
            ..Default::default()
        }))
        .unwrap()
        .code,
        pb::ErrorCode::PermissionDenied as i32
    );

    assert_eq!(
        validate_manifest(Some(&pb::Manifest {
            uuid: "com.example.badid".into(),
            name: "BadID".into(),
            required_capabilities: vec!["overlay.widgets.v1".into()],
            overlay_widgets: vec![pb::OverlayWidgetDescriptor {
                id: "../evil".into(),
                name: "Bad".into(),
                ..Default::default()
            }],
            ..Default::default()
        }))
        .unwrap()
        .code,
        pb::ErrorCode::InvalidArgument as i32
    );

    assert_eq!(
        validate_manifest(Some(&pb::Manifest {
            uuid: "com.example.dup".into(),
            name: "Dup".into(),
            required_capabilities: vec!["overlay.widgets.v1".into()],
            overlay_widgets: vec![
                pb::OverlayWidgetDescriptor {
                    id: "card".into(),
                    name: "Card 1".into(),
                    ..Default::default()
                },
                pb::OverlayWidgetDescriptor {
                    id: "card".into(),
                    name: "Card 2".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        }))
        .unwrap()
        .code,
        pb::ErrorCode::InvalidArgument as i32
    );

    let valid_man = pb::Manifest {
        uuid: "com.example.widget".into(),
        name: "WidgetPlugin".into(),
        required_capabilities: vec!["overlay.widgets.v1".into()],
        permissions: Some(pb::Permissions {
            overlay_broadcast: true,
            ..Default::default()
        }),
        overlay_widgets: vec![pb::OverlayWidgetDescriptor {
            id: "now_playing".into(),
            name: "Now Playing".into(),
            supports_host_theme: true,
            style_schema: vec![
                pb::SettingField {
                    key: "accent".into(),
                    r#type: pb::SettingFieldType::Color as i32,
                    ..Default::default()
                },
                pb::SettingField {
                    key: "opacity".into(),
                    r#type: pb::SettingFieldType::Number as i32,
                    min_value: 0.0,
                    max_value: 100.0,
                    step: 5.0,
                    ..Default::default()
                },
            ],
            ..Default::default()
        }],
        ..Default::default()
    };
    assert!(validate_manifest(Some(&valid_man)).is_none());

    let mgr = Manager::new(Options::default());
    assert!(!mgr.has_running_overlay_widgets());

    let got_style = Arc::new(Mutex::new(None::<pb::OnOverlayStyleChangedRequest>));
    let gs_c = Arc::clone(&got_style);
    let ent = Arc::new(PluginEntry::new_with_manifest(
        &valid_man.uuid,
        valid_man.clone(),
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    ent.set_backend(PluginBackend::Stub(Arc::new(FnStub(
        move |_: &CancelToken, env: pb::HostEnvelope| {
            if let Some(pb::host_envelope::Payload::OnOverlayStyleChanged(req)) = env.payload {
                *gs_c.lock() = Some(req);
            }
            Ok(pb::PluginEnvelope {
                request_id: env.request_id,
                payload: Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                    ok: true,
                    error: None,
                })),
            })
        },
    ))));
    mgr.insert_entry_for_test(&valid_man.uuid, ent);
    assert!(mgr.has_running_overlay_widgets());

    let mut vals = BTreeMap::new();
    vals.insert("accent".into(), Value::String("#38BDF8".into()));
    vals.insert("opacity".into(), Value::from(85));
    mgr.notify_overlay_style_changed(
        &CancelToken::new(),
        &valid_man.uuid,
        "now_playing",
        &vals,
        ".card { color: red; }",
        true,
    )
    .unwrap();
    let req = got_style.lock().clone().unwrap();
    assert_eq!(req.widget_id, "now_playing");
    assert_eq!(req.custom_css, ".card { color: red; }");
    assert!(req.use_host_theme);
    assert_eq!(
        get_setting_string(req.values.as_ref(), "accent", ""),
        "#38BDF8"
    );
    assert_eq!(
        get_setting_number(req.values.as_ref(), "opacity", 0.0),
        85.0
    );

    mgr.close().unwrap();
}

#[test]
fn dispatch_mic_activity_and_subscribers() {
    let mgr = Manager::new(Options::default());
    assert!(!mgr.has_running_mic_activity_subscribers());

    let wildcard = Arc::new(PluginEntry::new_with_manifest(
        "com.example.wildcard",
        pb::Manifest {
            uuid: "com.example.wildcard".into(),
            subscribed_events: vec!["*".into()],
            permissions: Some(pb::Permissions {
                read_events: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    let empty = Arc::new(PluginEntry::new_with_manifest(
        "com.example.empty",
        pb::Manifest {
            uuid: "com.example.empty".into(),
            permissions: Some(pb::Permissions {
                read_events: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    mgr.insert_entry_for_test("com.example.wildcard", wildcard);
    mgr.insert_entry_for_test("com.example.empty", empty);
    assert!(!mgr.has_running_mic_activity_subscribers());

    let (tx, rx) = mpsc::channel();
    let mic_ent = Arc::new(PluginEntry::new_with_manifest(
        "com.example.micduck",
        pb::Manifest {
            uuid: "com.example.micduck".into(),
            subscribed_events: vec!["message".into(), "mic_activity".into()],
            permissions: Some(pb::Permissions {
                read_events: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    mic_ent.set_backend(PluginBackend::Stub(Arc::new(FnStub(
        move |_: &CancelToken, env: pb::HostEnvelope| {
            if let Some(pb::host_envelope::Payload::OnEvent(on_ev)) = env.payload {
                if let Some(pb::on_event_request::Event::MicActivity(ma)) = on_ev.event {
                    let _ = tx.send(ma);
                }
            }
            Ok(pb::PluginEnvelope {
                request_id: env.request_id,
                payload: Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                    ok: true,
                    error: None,
                })),
            })
        },
    ))));
    mic_ent.start_event_worker();
    mgr.insert_entry_for_test("com.example.micduck", Arc::clone(&mic_ent));
    assert!(mgr.has_running_mic_activity_subscribers());

    mgr.dispatch_mic_activity(pb::MicActivityEvent {
        active: true,
        level_db: -21.5,
        timestamp_unix_ms: 4242,
    });
    let got = rx.recv_timeout(Duration::from_secs(2)).unwrap();
    assert!(got.active);
    assert!((got.level_db - (-21.5)).abs() < 0.01);
    assert_eq!(got.timestamp_unix_ms, 4242);

    mic_ent.set_state(RunState::Stopped);
    assert!(!mgr.has_running_mic_activity_subscribers());
    mgr.close().unwrap();
}

#[test]
fn find_running_plugin_by_capability_and_compat_streamerbot_v1() {
    assert!(check_capabilities(&["compat.streamerbot.v1".into()]).is_none());
    let mgr = Manager::new(Options::default());
    assert!(mgr
        .find_running_plugin_by_capability("compat.streamerbot.v1")
        .is_none());

    mgr.insert_entry_for_test(
        "com.mrpoundsign.towncrier.sbcompat",
        Arc::new(PluginEntry::new_with_manifest(
            "com.mrpoundsign.towncrier.sbcompat",
            pb::Manifest {
                uuid: "com.mrpoundsign.towncrier.sbcompat".into(),
                name: "SB C# Sidecar".into(),
                ..Default::default()
            },
            pb::RuntimeKind::Native,
            RunState::AwaitingTrust,
        )),
    );
    let st = mgr
        .find_plugin_by_capability("compat.streamerbot.v1")
        .unwrap();
    assert_eq!(st.state, RunState::AwaitingTrust);
    assert!(mgr
        .find_running_plugin_by_capability("compat.streamerbot.v1")
        .is_none());

    mgr.insert_entry_for_test(
        "com.mrpoundsign.towncrier.sbcompat",
        Arc::new(PluginEntry::new_with_manifest(
            "com.mrpoundsign.towncrier.sbcompat",
            pb::Manifest {
                uuid: "com.mrpoundsign.towncrier.sbcompat".into(),
                name: "SB C# Sidecar".into(),
                required_capabilities: vec![
                    "bot.actions.v1".into(),
                    "compat.streamerbot.v1".into(),
                ],
                ..Default::default()
            },
            pb::RuntimeKind::Native,
            RunState::Running,
        )),
    );
    assert_eq!(
        mgr.find_running_plugin_by_capability("compat.streamerbot.v1")
            .as_deref(),
        Some("com.mrpoundsign.towncrier.sbcompat")
    );
    mgr.close().unwrap();
}

#[test]
fn v120_host_capabilities_and_dispatch() {
    assert!(check_version(1, 2).is_none());
    assert!(check_capabilities(&[
        "bot.obs.v1".into(),
        "bot.groups.v1".into(),
        "bot.sound.v1".into(),
        "bot.platform.v1".into(),
        "bot.control.v1".into(),
    ])
    .is_none());

    let mgr = Manager::new(Options {
        callbacks: HostCallbacks {
            on_obs: Some(Arc::new(|_, _, req| {
                Ok(pb::ObsResponse {
                    connected: true,
                    current_scene: "Main".into(),
                    response_data_json: format!(r#"{{"req":"{}"}}"#, req.request_type),
                })
            })),
            on_play_sound: Some(Arc::new(|_, _, _| {
                Ok(pb::PlaySoundResponse {
                    duration_seconds: 1.5,
                })
            })),
            on_group: Some(Arc::new(|_, _, req| {
                Ok(pb::GroupResponse {
                    result: true,
                    groups: vec![req.group_name.clone()],
                    ..Default::default()
                })
            })),
            on_list_vars: Some(Arc::new(|_, _, _| {
                Ok(pb::ListVarsResponse {
                    items: vec![pb::VarItem {
                        key: "score".into(),
                        value: Some(pb::ActionValue {
                            kind: Some(pb::action_value::Kind::IntVal(42)),
                        }),
                        ..Default::default()
                    }],
                })
            })),
            on_platform_action: Some(Arc::new(|_, _, req| {
                Ok(pb::PlatformActionResponse {
                    resolved_user: req.target.clone(),
                    user_exists: true,
                    ..Default::default()
                })
            })),
            on_bot_control: Some(Arc::new(|_, _, _| {
                Ok(pb::BotControlResponse {
                    result: true,
                    ..Default::default()
                })
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    let denied = Arc::new(PluginEntry::new_with_manifest(
        "com.example.restricted",
        pb::Manifest {
            permissions: Some(pb::Permissions::default()),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    let r_den = mgr.handle_host_call(
        &CancelToken::new(),
        &denied,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::ObsRequest(pb::ObsRequest {
                operation: "status".into(),
                ..Default::default()
            })),
        },
    );
    assert!(!r_den.ok);
    assert_eq!(
        r_den.error.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    let full = Arc::new(PluginEntry::new_with_manifest(
        "com.example.full",
        pb::Manifest {
            permissions: Some(pb::Permissions {
                run_actions: true,
                speak_tts: true,
                kv_storage: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    let ctx = CancelToken::new();
    let obs = mgr.handle_host_call(
        &ctx,
        &full,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::ObsRequest(pb::ObsRequest {
                request_type: "GetVersion".into(),
                ..Default::default()
            })),
        },
    );
    assert!(obs.ok);
    if let Some(pb::host_call_response::Result::ObsResponse(r)) = obs.result {
        assert!(r.connected);
        assert_eq!(r.current_scene, "Main");
    } else {
        panic!("expected ObsResponse");
    }

    let snd = mgr.handle_host_call(
        &ctx,
        &full,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::PlaySound(
                pb::PlaySoundRequest {
                    file_path: "ding.wav".into(),
                    volume: 0.8,
                    ..Default::default()
                },
            )),
        },
    );
    assert!(snd.ok);
    let grp = mgr.handle_host_call(
        &ctx,
        &full,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::GroupRequest(
                pb::GroupRequest {
                    operation: "list_groups".into(),
                    group_name: "VIPs".into(),
                    ..Default::default()
                },
            )),
        },
    );
    assert!(grp.ok);
    let lv = mgr.handle_host_call(
        &ctx,
        &full,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::ListVars(
                pb::ListVarsRequest {
                    scope: pb::VarScope::GlobalPersistent as i32,
                    ..Default::default()
                },
            )),
        },
    );
    assert!(lv.ok);
    let plat = mgr.handle_host_call(
        &ctx,
        &full,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::PlatformAction(
                pb::PlatformActionRequest {
                    platform: "twitch".into(),
                    operation: "lookup_user".into(),
                    target: "alice".into(),
                    ..Default::default()
                },
            )),
        },
    );
    assert!(plat.ok);
    let bot = mgr.handle_host_call(
        &ctx,
        &full,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::BotControl(
                pb::BotControlRequest {
                    operation: "action_exists".into(),
                    target: "Test".into(),
                    ..Default::default()
                },
            )),
        },
    );
    assert!(bot.ok);
    mgr.close().unwrap();
}

#[test]
fn resolve_native_work_dir_cases() {
    let tmp = tempfile::tempdir().unwrap();
    let bin_dir = tmp.path().join("plugins").join("native").join("sbcompat");
    let bin_path = bin_dir.join("plugin.exe");
    let bot_data = tmp.path().join("bot-data");

    let mut work_dirs = BTreeMap::new();
    work_dirs.insert(
        "COM.MRPOUNDSIGN.TOWNCRIER.SBCOMPAT".into(),
        bot_data.to_string_lossy().to_string(),
    );
    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        plugin_work_dirs: work_dirs,
        ..Default::default()
    });

    let got = resolve_native_work_dir(
        &mgr,
        &PluginEntry::new_with_manifest(
            "com.mrpoundsign.towncrier.sbcompat",
            pb::Manifest::default(),
            pb::RuntimeKind::Native,
            RunState::Stopped,
        ),
        &NativeDescriptor {
            uuid: "com.mrpoundsign.towncrier.sbcompat".into(),
            ..Default::default()
        },
        &bin_path,
    );
    assert_eq!(got, bot_data);
    assert!(bot_data.is_dir());

    let got_other = resolve_native_work_dir(
        &mgr,
        &PluginEntry::new_with_manifest(
            "com.other.plugin",
            pb::Manifest::default(),
            pb::RuntimeKind::Native,
            RunState::Stopped,
        ),
        &NativeDescriptor {
            uuid: "com.other.plugin".into(),
            ..Default::default()
        },
        &bin_path,
    );
    assert_eq!(got_other, bin_dir);
    mgr.close().unwrap();
}

#[test]
fn dispatch_voice_transcript_filtering() {
    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        ..Default::default()
    });

    let (sub_tx, sub_rx) = mpsc::channel();
    let (unsub_tx, unsub_rx) = mpsc::channel();
    let (unsub_sent_tx, unsub_sent_rx) = mpsc::channel();
    let (noperm_tx, noperm_rx) = mpsc::channel();
    let (noperm_sent_tx, noperm_sent_rx) = mpsc::channel();

    let make_ent = |uuid: &str,
                    read_events: bool,
                    subs: Vec<String>,
                    out_tx: mpsc::Sender<pb::VoiceTranscriptEvent>,
                    sentinel_tx: Option<mpsc::Sender<()>>| {
        let ent = Arc::new(PluginEntry::new_with_manifest(
            uuid,
            pb::Manifest {
                uuid: uuid.into(),
                name: uuid.into(),
                subscribed_events: subs,
                permissions: Some(pb::Permissions {
                    read_events,
                    ..Default::default()
                }),
                ..Default::default()
            },
            pb::RuntimeKind::Wasm,
            RunState::Running,
        ));
        ent.set_backend(PluginBackend::Stub(Arc::new(FnStub(
            move |_: &CancelToken, env: pb::HostEnvelope| {
                if let Some(pb::host_envelope::Payload::OnEvent(on_ev)) = env.payload {
                    match on_ev.event {
                        Some(pb::on_event_request::Event::VoiceTranscript(vt)) => {
                            let _ = out_tx.send(vt);
                        }
                        Some(pb::on_event_request::Event::StreamEvent(se))
                            if se.id == "sentinel" =>
                        {
                            if let Some(ref stx) = sentinel_tx {
                                let _ = stx.send(());
                            }
                        }
                        _ => {}
                    }
                }
                Ok(pb::PluginEnvelope {
                    request_id: env.request_id,
                    payload: Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                        ok: true,
                        error: None,
                    })),
                })
            },
        ))));
        ent.start_event_worker();
        ent
    };

    let sub_ent = make_ent(
        "com.example.stt.sub",
        true,
        vec!["message".into(), "stt_transcript".into()],
        sub_tx,
        None,
    );
    let unsub_ent = make_ent(
        "com.example.stt.unsub",
        true,
        vec!["message".into()],
        unsub_tx,
        Some(unsub_sent_tx),
    );
    let noperm_ent = make_ent(
        "com.example.stt.noperm",
        false,
        vec!["stt_transcript".into()],
        noperm_tx,
        Some(noperm_sent_tx),
    );
    mgr.insert_entry_for_test("com.example.stt.sub", sub_ent);
    mgr.insert_entry_for_test("com.example.stt.unsub", Arc::clone(&unsub_ent));
    mgr.insert_entry_for_test("com.example.stt.noperm", Arc::clone(&noperm_ent));

    mgr.dispatch_voice_transcript(pb::VoiceTranscriptEvent {
        id: "stt-42".into(),
        text: "testing voice cloud".into(),
        detected_lang: "en".into(),
        timestamp_unix_ms: 9999,
        stream_session_id: 3,
        ..Default::default()
    });

    let got = sub_rx.recv_timeout(Duration::from_secs(2)).unwrap();
    assert_eq!(got.id, "stt-42");
    assert_eq!(got.text, "testing voice cloud");
    assert_eq!(got.stream_session_id, 3);

    let sentinel = pb::OnEventRequest {
        event: Some(pb::on_event_request::Event::StreamEvent(pb::StreamEvent {
            id: "sentinel".into(),
            ..Default::default()
        })),
    };
    unsub_ent.enqueue_event(sentinel.clone());
    noperm_ent.enqueue_event(sentinel);
    unsub_sent_rx.recv_timeout(Duration::from_secs(2)).unwrap();
    noperm_sent_rx.recv_timeout(Duration::from_secs(2)).unwrap();
    assert!(unsub_rx.try_recv().is_err());
    assert!(noperm_rx.try_recv().is_err());

    mgr.close().unwrap();
}
