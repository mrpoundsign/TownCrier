//! Ported from Go `internal/pluginhost/eventlog_rpc_test.go`.

use std::collections::{BTreeMap, HashMap};
use std::fs;
use std::net::{TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::Arc;
use std::thread;

use chrono::{Local, Offset};
use parking_lot::Mutex;
use serde_json::Value;
use tc_config::Config;
use tc_pluginsdk::{read_frame, write_frame};
use tc_proto::plugin::v1 as pb;
use tc_secrets::MemoryStore as SecretMemoryStore;

use crate::manager::{Manager, PluginBackend, PluginEntry, StubPluginBackend};
use crate::native_provider::NativeBackend;
use crate::types::{CancelToken, HostCallbacks, Options, RunState};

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
fn event_log_rpcs_permissions_and_limit_clamping() {
    let got_query_limit = Arc::new(AtomicU32::new(0));
    let got_sessions_limit = Arc::new(AtomicU32::new(0));
    let q_clone = Arc::clone(&got_query_limit);
    let s_clone = Arc::clone(&got_sessions_limit);

    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            on_query_event_logs: Some(Arc::new(move |_, _, req| {
                q_clone.store(req.limit, Ordering::SeqCst);
                Ok(pb::QueryEventLogsResponse {
                    total_count: 1,
                    entries: vec![pb::EventLogEntry {
                        id: "e1".into(),
                        platform: "twitch".into(),
                        channel: "mrpoundsign".into(),
                        kind: "message".into(),
                        raw_text: "hello world".into(),
                        ..Default::default()
                    }],
                    ..Default::default()
                })
            })),
            on_list_sessions: Some(Arc::new(move |_, _, req| {
                s_clone.store(req.limit, Ordering::SeqCst);
                Ok(pb::ListSessionsResponse {
                    sessions: vec![pb::StreamSessionInfo {
                        id: 42,
                        platforms: vec!["twitch".into()],
                        channels: vec!["mrpoundsign".into()],
                        ..Default::default()
                    }],
                })
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    let ent_no_perm = Arc::new(PluginEntry::new_with_manifest(
        "com.example.noperm",
        pb::Manifest {
            uuid: "com.example.noperm".into(),
            permissions: Some(pb::Permissions {
                read_events: false,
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
            payload: Some(pb::plugin_envelope::Payload::QueryEventLogs(
                pb::QueryEventLogsRequest::default(),
            )),
        },
    );
    assert!(!resp.ok);
    assert_eq!(
        resp.error.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    let resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent_no_perm,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::ListSessions(
                pb::ListSessionsRequest::default(),
            )),
        },
    );
    assert!(!resp.ok);
    assert_eq!(
        resp.error.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    let ent_ok = Arc::new(PluginEntry::new_with_manifest(
        "com.example.reader",
        pb::Manifest {
            uuid: "com.example.reader".into(),
            permissions: Some(pb::Permissions {
                read_events: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));

    let resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent_ok,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::QueryEventLogs(
                pb::QueryEventLogsRequest {
                    limit: 99999,
                    ..Default::default()
                },
            )),
        },
    );
    assert!(resp.ok);
    assert_eq!(got_query_limit.load(Ordering::SeqCst), 10_000);
    if let Some(pb::host_call_response::Result::QueryEventLogs(ql)) = resp.result {
        assert_eq!(ql.entries.len(), 1);
        assert_eq!(ql.entries[0].raw_text, "hello world");
    } else {
        panic!("expected QueryEventLogs");
    }

    let resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent_ok,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::ListSessions(
                pb::ListSessionsRequest { limit: 9999 },
            )),
        },
    );
    assert!(resp.ok);
    assert_eq!(got_sessions_limit.load(Ordering::SeqCst), 500);
    if let Some(pb::host_call_response::Result::ListSessions(ls)) = resp.result {
        assert_eq!(ls.sessions.len(), 1);
        assert_eq!(ls.sessions[0].id, 42);
    } else {
        panic!("expected ListSessions");
    }

    mgr.close().unwrap();
}

#[test]
fn save_export_file_sanitization_and_permissions() {
    let base = tempfile::tempdir().unwrap();
    let mgr = Manager::new(Options {
        base_dir: base.path().to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        ..Default::default()
    });

    let ent_no_cap = Arc::new(PluginEntry::new_with_manifest(
        "com.example.nocap",
        pb::Manifest {
            uuid: "com.example.nocap".into(),
            required_capabilities: vec!["core.v1".into()],
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    let resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent_no_cap,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                pb::SaveExportFileRequest {
                    filename: "cloud.svg".into(),
                    data: b"<svg/>".to_vec(),
                    target_setting_key: String::new(),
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
        "com.example.exporter",
        pb::Manifest {
            uuid: "com.example.exporter".into(),
            required_capabilities: vec!["core.v1".into(), "exports.v1".into()],
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    let resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent_ok,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                pb::SaveExportFileRequest {
                    filename: "../../evil/my cloud.svg".into(),
                    data: b"<svg>ok</svg>".to_vec(),
                    target_setting_key: String::new(),
                },
            )),
        },
    );
    assert!(resp.ok);
    let saved_path = match resp.result {
        Some(pb::host_call_response::Result::SaveExportFile(r)) => r.saved_path,
        other => panic!("unexpected result: {other:?}"),
    };
    let expected = base
        .path()
        .join("exports")
        .join("com.example.exporter")
        .join("my_cloud.svg");
    assert_eq!(PathBuf::from(&saved_path), expected);
    assert_eq!(fs::read(&saved_path).unwrap(), b"<svg>ok</svg>");

    mgr.close().unwrap();
}

#[test]
fn get_chat_filter_config_permissions_and_payload() {
    let mgr = Manager::new(Options {
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            on_get_chat_filter_config: Some(Arc::new(|_, _| {
                Ok(pb::GetChatFilterConfigResponse {
                    ignored_prefixes: vec!["!".into(), "!tts".into()],
                    bot_command_triggers: vec!["!so".into(), "!lurk".into()],
                    custom_bots: vec!["octothorpebot".into()],
                    broadcaster_accounts: vec!["mrpoundsign".into()],
                    viewer_nicknames: std::collections::HashMap::new(),
                })
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    let ent_no_perm = Arc::new(PluginEntry::new_with_manifest(
        "com.example.noperm",
        pb::Manifest {
            uuid: "com.example.noperm".into(),
            permissions: Some(pb::Permissions {
                read_events: false,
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
            payload: Some(pb::plugin_envelope::Payload::GetChatFilterConfig(
                pb::GetChatFilterConfigRequest {},
            )),
        },
    );
    assert!(!resp.ok);
    assert_eq!(
        resp.error.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    let ent_ok = Arc::new(PluginEntry::new_with_manifest(
        "com.example.reader",
        pb::Manifest {
            uuid: "com.example.reader".into(),
            permissions: Some(pb::Permissions {
                read_events: true,
                ..Default::default()
            }),
            ..Default::default()
        },
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    let resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent_ok,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::GetChatFilterConfig(
                pb::GetChatFilterConfigRequest {},
            )),
        },
    );
    assert!(resp.ok);
    let Some(pb::host_call_response::Result::ChatFilterConfig(cfg)) = resp.result else {
        panic!("expected ChatFilterConfig");
    };
    assert_eq!(cfg.ignored_prefixes, vec!["!", "!tts"]);
    assert_eq!(cfg.bot_command_triggers, vec!["!so", "!lurk"]);
    assert_eq!(cfg.custom_bots, vec!["octothorpebot"]);
    assert_eq!(cfg.broadcaster_accounts, vec!["mrpoundsign"]);

    mgr.close().unwrap();
}

#[test]
fn save_export_file_target_setting_key_security_and_overlay_theme_and_tz() {
    let base_dir = tempfile::tempdir().unwrap();
    let custom_dir_tmp = tempfile::tempdir().unwrap();
    let custom_dir = custom_dir_tmp.path().join("end-stream");
    let explicit_tmp = tempfile::tempdir().unwrap();
    let explicit_file = explicit_tmp.path().join("scene").join("outro.html");

    let cfg = Arc::new(Mutex::new(Config::default()));
    let uuid = "com.example.endstream";

    let schema = vec![
        pb::SettingField {
            key: "output_path".into(),
            r#type: pb::SettingFieldType::File as i32,
            ..Default::default()
        },
        pb::SettingField {
            key: "plain_text".into(),
            r#type: pb::SettingFieldType::Text as i32,
            ..Default::default()
        },
    ];

    let cfg_get = Arc::clone(&cfg);
    let cfg_upd = Arc::clone(&cfg);
    let mgr = Manager::new(Options {
        base_dir: base_dir.path().to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            get_config: Some(Arc::new(move || cfg_get.lock().clone())),
            update_config: Some(Arc::new(move |f: &mut dyn FnMut(&mut Config)| {
                f(&mut cfg_upd.lock());
                Ok(())
            })),
            on_get_overlay_theme: Some(Arc::new(|_, _| {
                let mut css_vars = HashMap::new();
                css_vars.insert("--tc-bg".into(), "rgba(99, 3, 13, 1.00)".into());
                css_vars.insert("--tc-text".into(), "#ffffff".into());
                Ok(pb::GetOverlayThemeResponse { css_vars })
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    let manifest = pb::Manifest {
        uuid: uuid.into(),
        required_capabilities: vec!["core.v1".into(), "exports.v1".into()],
        global_settings_schema: schema,
        ..Default::default()
    };
    let ent = Arc::new(PluginEntry::new_with_manifest(
        uuid,
        manifest.clone(),
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    mgr.insert_entry_for_test(uuid, Arc::clone(&ent));

    // 0. Legacy plugin_settings WITHOUT approved_export_paths is NOT trusted.
    let legacy_dir = tempfile::tempdir().unwrap();
    {
        let mut c = cfg.lock();
        let mut m = BTreeMap::new();
        m.insert(
            "output_path".into(),
            Value::String(legacy_dir.path().to_string_lossy().to_string()),
        );
        m.insert("plain_text".into(), Value::String("hello".into()));
        c.plugins.plugin_settings.insert(uuid.into(), m);
    }
    let resp_legacy = mgr.handle_host_call(
        &CancelToken::new(),
        &ent,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                pb::SaveExportFileRequest {
                    filename: "end_stream_summary.html".into(),
                    data: b"legacy-fallback".to_vec(),
                    target_setting_key: "output_path".into(),
                },
            )),
        },
    );
    assert!(resp_legacy.ok);
    let saved_legacy = match resp_legacy.result {
        Some(pb::host_call_response::Result::SaveExportFile(r)) => r.saved_path,
        _ => panic!("expected SaveExportFile"),
    };
    assert_eq!(
        PathBuf::from(saved_legacy),
        base_dir
            .path()
            .join("exports")
            .join(uuid)
            .join("end_stream_summary.html")
    );
    assert!(!legacy_dir.path().join("end_stream_summary.html").exists());

    // Approve custom_dir via save_global_settings_from_ui.
    let mut ui_vals = BTreeMap::new();
    ui_vals.insert(
        "output_path".into(),
        Value::String(custom_dir.to_string_lossy().to_string()),
    );
    mgr.save_global_settings_from_ui(uuid, &ui_vals, &[])
        .unwrap();

    // Unadmitted competing entry claiming the same UUID is rejected.
    let unadmitted = Arc::new(PluginEntry::new_with_manifest(
        uuid,
        manifest,
        pb::RuntimeKind::Wasm,
        RunState::Running,
    ));
    let unadmitted_resp = mgr.handle_host_call(
        &CancelToken::new(),
        &unadmitted,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                pb::SaveExportFileRequest {
                    filename: "end_stream_summary.html".into(),
                    data: b"spoof".to_vec(),
                    target_setting_key: "output_path".into(),
                },
            )),
        },
    );
    assert!(!unadmitted_resp.ok);
    assert_eq!(
        unadmitted_resp.error.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    // 1. User-approved directory setting target writes safely under custom_dir.
    let resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                pb::SaveExportFileRequest {
                    filename: "end_stream_summary.html".into(),
                    data: b"<html>ok</html>".to_vec(),
                    target_setting_key: "output_path".into(),
                },
            )),
        },
    );
    assert!(resp.ok);
    assert_eq!(
        fs::read(custom_dir.join("end_stream_summary.html")).unwrap(),
        b"<html>ok</html>"
    );

    // 2. Guest SaveGlobalSettings must NOT overwrite SETTING_FIELD_TYPE_FILE or approved_export_paths.
    let evil_dir = tempfile::tempdir().unwrap();
    let mut vals = HashMap::new();
    vals.insert(
        "output_path".into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::StringVal(
                evil_dir.path().to_string_lossy().to_string(),
            )),
        },
    );
    vals.insert(
        "plain_text".into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::StringVal("updated".into())),
        },
    );
    let save_resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveGlobalSettings(
                pb::SaveGlobalSettingsRequest {
                    settings: Some(pb::SettingsMap { values: vals }),
                },
            )),
        },
    );
    assert!(save_resp.ok);
    {
        let c = cfg.lock();
        assert_eq!(
            c.plugins.plugin_settings[uuid]["output_path"],
            Value::String(custom_dir.to_string_lossy().to_string())
        );
        assert_eq!(
            c.plugins.approved_export_paths[uuid]["output_path"],
            custom_dir.to_string_lossy().to_string()
        );
        assert_eq!(
            c.plugins.plugin_settings[uuid]["plain_text"],
            Value::String("updated".into())
        );
    }

    // 3. Explicit file setting writes exact file and sibling extension for alternate formats.
    let mut file_vals = BTreeMap::new();
    file_vals.insert(
        "output_path".into(),
        Value::String(explicit_file.to_string_lossy().to_string()),
    );
    mgr.save_global_settings_from_ui(uuid, &file_vals, &[])
        .unwrap();

    let resp_html = mgr.handle_host_call(
        &CancelToken::new(),
        &ent,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                pb::SaveExportFileRequest {
                    filename: "end_stream_summary.html".into(),
                    data: b"<p>hi</p>".to_vec(),
                    target_setting_key: "output_path".into(),
                },
            )),
        },
    );
    assert!(resp_html.ok);
    let Some(pb::host_call_response::Result::SaveExportFile(r_html)) = resp_html.result else {
        panic!("expected SaveExportFile");
    };
    assert_eq!(PathBuf::from(r_html.saved_path), explicit_file);

    let resp_txt = mgr.handle_host_call(
        &CancelToken::new(),
        &ent,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                pb::SaveExportFileRequest {
                    filename: "end_stream_summary.txt".into(),
                    data: b"hi".to_vec(),
                    target_setting_key: "output_path".into(),
                },
            )),
        },
    );
    assert!(resp_txt.ok);
    let Some(pb::host_call_response::Result::SaveExportFile(r_txt)) = resp_txt.result else {
        panic!("expected SaveExportFile");
    };
    assert_eq!(
        PathBuf::from(r_txt.saved_path),
        explicit_file.parent().unwrap().join("outro.txt")
    );

    // 4. InvokeConfigAction trusted override honors unsaved UI path immediately.
    let unsaved_dir = tempfile::tempdir().unwrap();
    let got_override_path = Arc::new(Mutex::new(String::new()));
    let g_ov = Arc::clone(&got_override_path);
    let mgr_ov = Arc::clone(&mgr);
    let ent_ov = Arc::clone(&ent);
    ent.set_backend(PluginBackend::Stub(Arc::new(FnStub(
        move |ctx: &CancelToken, env: pb::HostEnvelope| {
            let r = mgr_ov.handle_host_call(
                ctx,
                &ent_ov,
                &pb::PluginEnvelope {
                    request_id: 0,
                    payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                        pb::SaveExportFileRequest {
                            filename: "end_stream_summary.txt".into(),
                            data: b"from-ui-button".to_vec(),
                            target_setting_key: "output_path".into(),
                        },
                    )),
                },
            );
            if let Some(pb::host_call_response::Result::SaveExportFile(sf)) = r.result {
                *g_ov.lock() = sf.saved_path;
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
    let mut ov_vals = HashMap::new();
    ov_vals.insert(
        "output_path".into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::StringVal(
                unsaved_dir.path().to_string_lossy().to_string(),
            )),
        },
    );
    mgr.invoke_config_action(
        &CancelToken::new(),
        uuid,
        "test_btn",
        Some(pb::SettingsMap { values: ov_vals }),
    )
    .unwrap();
    assert_eq!(
        PathBuf::from(got_override_path.lock().clone()),
        unsaved_dir.path().join("end_stream_summary.txt")
    );

    // 5. Security rejections: non-FILE setting key, relative, traversal, disallowed ext, symlink.
    let bad_key = mgr.handle_host_call(
        &CancelToken::new(),
        &ent,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                pb::SaveExportFileRequest {
                    filename: "end_stream_summary.txt".into(),
                    data: b"x".to_vec(),
                    target_setting_key: "plain_text".into(),
                },
            )),
        },
    );
    assert!(!bad_key.ok);
    assert_eq!(
        bad_key.error.unwrap().code,
        pb::ErrorCode::PermissionDenied as i32
    );

    for bad_path in [
        "relative/path.txt".to_string(),
        format!("{}/../escape.txt", base_dir.path().display()),
        base_dir
            .path()
            .join("payload.exe")
            .to_string_lossy()
            .to_string(),
    ] {
        cfg.lock()
            .plugins
            .approved_export_paths
            .entry(uuid.into())
            .or_default()
            .insert("output_path".into(), bad_path.clone());
        let bad_resp = mgr.handle_host_call(
            &CancelToken::new(),
            &ent,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                    pb::SaveExportFileRequest {
                        filename: "end_stream_summary.txt".into(),
                        data: b"x".to_vec(),
                        target_setting_key: "output_path".into(),
                    },
                )),
            },
        );
        assert!(!bad_resp.ok, "expected rejection for {bad_path:?}");
        assert_eq!(
            bad_resp.error.unwrap().code,
            pb::ErrorCode::InvalidArgument as i32
        );
    }

    #[cfg(unix)]
    {
        let sym_tmp = tempfile::tempdir().unwrap();
        let real_target = sym_tmp.path().join("real.txt");
        let link_path = sym_tmp.path().join("link.txt");
        fs::write(&real_target, b"orig").unwrap();
        std::os::unix::fs::symlink(&real_target, &link_path).unwrap();
        cfg.lock()
            .plugins
            .approved_export_paths
            .entry(uuid.into())
            .or_default()
            .insert(
                "output_path".into(),
                link_path.to_string_lossy().to_string(),
            );
        let sym_resp = mgr.handle_host_call(
            &CancelToken::new(),
            &ent,
            &pb::PluginEnvelope {
                request_id: 0,
                payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                    pb::SaveExportFileRequest {
                        filename: "end_stream_summary.txt".into(),
                        data: b"overwrite".to_vec(),
                        target_setting_key: "output_path".into(),
                    },
                )),
            },
        );
        assert!(!sym_resp.ok);
        assert_eq!(
            sym_resp.error.unwrap().code,
            pb::ErrorCode::PermissionDenied as i32
        );
    }

    // Restore valid approved path and verify NativeBackend scopes unsaved overrides cleanly.
    mgr.save_global_settings_from_ui(uuid, &ui_vals, &[])
        .unwrap();
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let addr = listener.local_addr().unwrap();
    let plugin_conn = TcpStream::connect(addr).unwrap();
    let (host_conn, _) = listener.accept().unwrap();

    let nb = NativeBackend::from_connected_stream(Arc::clone(&mgr), Arc::clone(&ent), host_conn);
    ent.set_backend(PluginBackend::Native(Arc::clone(&nb)));

    let native_unsaved = tempfile::tempdir().unwrap();
    let native_unsaved_path = native_unsaved.path().to_path_buf();
    let custom_dir_check = custom_dir.clone();
    let (after_tx, after_rx) = std::sync::mpsc::channel::<()>();
    let peer = thread::spawn(move || -> Result<(), String> {
        let mut conn = plugin_conn;
        let h_env: pb::HostEnvelope = read_frame(&mut conn).map_err(|e| e.to_string())?;
        write_frame(
            &mut conn,
            &pb::PluginEnvelope {
                request_id: 901,
                payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                    pb::SaveExportFileRequest {
                        filename: "native_outro.txt".into(),
                        data: b"during-config-action".to_vec(),
                        target_setting_key: "output_path".into(),
                    },
                )),
            },
        )
        .map_err(|e| e.to_string())?;
        let hc_resp: pb::HostEnvelope = read_frame(&mut conn).map_err(|e| e.to_string())?;
        let saved = match hc_resp.payload {
            Some(pb::host_envelope::Payload::HostCallResponse(r)) => match r.result {
                Some(pb::host_call_response::Result::SaveExportFile(sf)) => sf.saved_path,
                _ => return Err("missing SaveExportFile".into()),
            },
            _ => return Err("missing HostCallResponse".into()),
        };
        if Path::new(&saved) != native_unsaved_path.join("native_outro.txt") {
            return Err(format!("expected unsaved path, got {saved}"));
        }
        write_frame(
            &mut conn,
            &pb::PluginEnvelope {
                request_id: h_env.request_id,
                payload: Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                    ok: true,
                    error: None,
                })),
            },
        )
        .map_err(|e| e.to_string())?;

        // Wait until OnConfigAction returns, then verify override is cleared.
        let _ = after_rx.recv();
        write_frame(
            &mut conn,
            &pb::PluginEnvelope {
                request_id: 902,
                payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                    pb::SaveExportFileRequest {
                        filename: "after_outro.txt".into(),
                        data: b"after-config-action".to_vec(),
                        target_setting_key: "output_path".into(),
                    },
                )),
            },
        )
        .map_err(|e| e.to_string())?;
        let hc_after: pb::HostEnvelope = read_frame(&mut conn).map_err(|e| e.to_string())?;
        let saved_after = match hc_after.payload {
            Some(pb::host_envelope::Payload::HostCallResponse(r)) => match r.result {
                Some(pb::host_call_response::Result::SaveExportFile(sf)) => sf.saved_path,
                _ => return Err("missing after SaveExportFile".into()),
            },
            _ => return Err("missing after HostCallResponse".into()),
        };
        if Path::new(&saved_after) != custom_dir_check.join("after_outro.txt") {
            return Err(format!(
                "expected custom_dir after action, got {saved_after}"
            ));
        }
        Ok(())
    });

    let mut nov = HashMap::new();
    nov.insert(
        "output_path".into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::StringVal(
                native_unsaved.path().to_string_lossy().to_string(),
            )),
        },
    );
    mgr.invoke_config_action(
        &CancelToken::new(),
        uuid,
        "test_native_btn",
        Some(pb::SettingsMap { values: nov }),
    )
    .unwrap();
    let _ = after_tx.send(());
    peer.join().unwrap().unwrap();

    // 6. GetOverlayTheme returns resolved CSS variables.
    let theme_resp = mgr.handle_host_call(
        &CancelToken::new(),
        &ent,
        &pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::GetOverlayTheme(
                pb::GetOverlayThemeRequest {},
            )),
        },
    );
    assert!(theme_resp.ok);
    let Some(pb::host_call_response::Result::OverlayTheme(theme)) = theme_resp.result else {
        panic!("expected OverlayTheme");
    };
    assert_eq!(theme.css_vars["--tc-bg"], "rgba(99, 3, 13, 1.00)");
    assert_eq!(theme.css_vars["--tc-text"], "#ffffff");

    // 7. init_backend sends host timezone name and offset.
    let got_tz = Arc::new(Mutex::new((String::new(), 0i32)));
    let gt_clone = Arc::clone(&got_tz);
    let stub = PluginBackend::Stub(Arc::new(FnStub(
        move |_ctx: &CancelToken, env: pb::HostEnvelope| {
            if let Some(pb::host_envelope::Payload::Init(init)) = &env.payload {
                *gt_clone.lock() = (init.host_tz_name.clone(), init.host_utc_offset_seconds);
            }
            Ok(pb::PluginEnvelope {
                request_id: env.request_id,
                payload: Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                    ok: true,
                    error: None,
                })),
            })
        },
    )));
    mgr.init_backend(&ent, &stub).unwrap();
    let want_now = Local::now();
    let want_off = want_now.offset().fix().local_minus_utc();
    let want_name = want_now.format("%Z").to_string();
    assert_eq!(*got_tz.lock(), (want_name, want_off));

    mgr.close().unwrap();
}
