//! Ported from Go `internal/pluginhost/e2e_test.go`, including real cross-language E2E tests
//! executing Go-built `wasm-greeter.wasm` and `native-echo` binaries inside Rust `tc-pluginhost`.

use std::collections::HashMap;
use std::fs;
use std::net::{TcpListener, TcpStream};
use std::path::Path;
use std::sync::Arc;
use std::thread;
use std::time::{Duration, Instant};

use axum::{routing::get, Router};
use parking_lot::Mutex;
use tc_chat::{Event, EventKind};
use tc_config::Config;
use tc_pluginsdk::{read_frame, read_preamble, set_setting_string, write_frame, write_preamble};
use tc_proto::plugin::v1 as pb;
use tc_secrets::MemoryStore as SecretMemoryStore;

use crate::manager::Manager;
use crate::types::{CancelToken, HostCallbacks, Options, RunState, SpeakRequest};
use crate::version::{check_version, new_handshake_response};

const WASM_GREETER_FIXTURE: &str = "/home/mrp/.cache/towncrier-rust-fixtures/wasm-greeter.wasm";
const NATIVE_ECHO_FIXTURE: &str = "/home/mrp/.cache/towncrier-rust-fixtures/native-echo";

const GREETER_UUID: &str = "com.github.mrpoundsign.towncrier.examples.wasm-greeter";
const NATIVE_ECHO_UUID: &str = "com.github.mrpoundsign.towncrier.examples.native-echo";

#[test]
fn cross_language_native_echo_e2e() {
    if !Path::new(NATIVE_ECHO_FIXTURE).exists() {
        eprintln!("skipping cross_language_native_echo_e2e: native-echo fixture missing");
        return;
    }

    let tmp = tempfile::tempdir().unwrap();
    let base_dir = tmp.path();
    let native_dir = base_dir.join("native").join("native-echo");
    fs::create_dir_all(&native_dir).unwrap();

    let native_bin_out = native_dir.join("native-echo");
    fs::copy(NATIVE_ECHO_FIXTURE, &native_bin_out).unwrap();
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(&native_bin_out, fs::Permissions::from_mode(0o755)).unwrap();
    }
    let pj = r#"{
  "uuid": "com.github.mrpoundsign.towncrier.examples.native-echo",
  "name": "Native Echo",
  "version": "1.0.0",
  "author": "TownCrier",
  "description": "Reference native subprocess plugin.",
  "binaries": {
    "windows/amd64": "native-echo.exe",
    "linux/amd64": "native-echo",
    "darwin/amd64": "native-echo",
    "darwin/arm64": "native-echo"
  }
}"#;
    fs::write(native_dir.join("plugin.json"), pj).unwrap();

    let rt = crate::http::io_runtime();
    let (http_addr, http_stop, http_join) = rt.block_on(async {
        let app = Router::new().route("/", get(|| async { "async-pong" }));
        let ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = ln.local_addr().unwrap();
        let (tx, rx) = tokio::sync::oneshot::channel::<()>();
        let join = tokio::spawn(async move {
            let _ = axum::serve(ln, app)
                .with_graceful_shutdown(async {
                    let _ = rx.await;
                })
                .await;
        });
        (addr, tx, join)
    });

    let cfg = Arc::new(Mutex::new(Config::default()));
    let broadcasts = Arc::new(Mutex::new(Vec::<String>::new()));
    let br = Arc::clone(&broadcasts);
    let cg = Arc::clone(&cfg);
    let cu = Arc::clone(&cfg);

    let mgr = Manager::new(Options {
        base_dir: base_dir.to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            app_version: "v1.0.0-test".into(),
            on_overlay_broadcast: Some(Arc::new(move |uuid, ev, payload| {
                br.lock().push(format!("{uuid}:{ev}:{payload}"));
            })),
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
    let statuses = mgr.plugins();
    assert_eq!(statuses.len(), 1);
    assert_eq!(statuses[0].uuid, NATIVE_ECHO_UUID);
    assert_eq!(statuses[0].state, RunState::AwaitingTrust);

    // Approve trust -> native-echo starts, handshakes TCRP, sends manifest & Init.
    mgr.trust_native_plugin(NATIVE_ECHO_UUID).unwrap();
    let statuses = mgr.plugins();
    assert_eq!(
        statuses[0].state,
        RunState::Running,
        "err: {}",
        statuses[0].error
    );

    // Dispatch chat message -> native-echo stores KV "last_message" and sends OverlayBroadcast.
    mgr.dispatch_stream_event(&Event {
        id: "ev-msg-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        display_name: "Alice".into(),
        text: "ping".into(),
        ..Default::default()
    });
    wait_until(|| !broadcasts.lock().is_empty(), Duration::from_secs(5));
    assert!(broadcasts.lock()[0].contains(r#""text":"ping""#));
    let (kv_val, found) = mgr.kv_store.get(NATIVE_ECHO_UUID, "last_message").unwrap();
    assert!(found);
    assert_eq!(kv_val, b"ping");

    // Trigger async HTTP via OnConfigAction.
    let mut ping_settings = pb::SettingsMap::default();
    set_setting_string(
        &mut ping_settings,
        "ping_url",
        format!("http://{http_addr}"),
    );
    mgr.invoke_config_action(
        &CancelToken::new(),
        NATIVE_ECHO_UUID,
        "ping",
        Some(ping_settings),
    )
    .unwrap();
    wait_until(
        || broadcasts.lock().iter().any(|b| b.contains("async-pong")),
        Duration::from_secs(5),
    );
    let (http_kv, http_found) = mgr.kv_store.get(NATIVE_ECHO_UUID, "http_ping-1").unwrap();
    assert!(http_found);
    assert_eq!(http_kv, b"async-pong");

    // Verify stdout diagnostic was captured cleanly without corrupting TCP framing.
    let logs = mgr.plugin_logs(NATIVE_ECHO_UUID).join("\n");
    assert!(
        logs.contains("native-echo stdout diagnostic ready"),
        "logs={logs}"
    );

    // Disable -> Disabled, re-enable -> Running.
    mgr.set_plugin_enabled(NATIVE_ECHO_UUID, false).unwrap();
    assert_eq!(
        mgr.get_entry_for_test(NATIVE_ECHO_UUID).unwrap().state(),
        RunState::Disabled
    );
    mgr.set_plugin_enabled(NATIVE_ECHO_UUID, true).unwrap();
    assert_eq!(
        mgr.get_entry_for_test(NATIVE_ECHO_UUID).unwrap().state(),
        RunState::Running
    );

    mgr.close().unwrap();
    let _ = http_stop.send(());
    let _ = rt.block_on(http_join);
}

#[test]
fn wasm_command_start_module_rejected_with_api_error() {
    if !Path::new(WASM_GREETER_FIXTURE).exists() {
        eprintln!("skipping wasm_command_start_module_rejected_with_api_error: fixture missing");
        return;
    }
    let tmp = tempfile::tempdir().unwrap();
    let wasm_dir = tmp.path().join("wasm");
    fs::create_dir_all(&wasm_dir).unwrap();
    fs::copy(WASM_GREETER_FIXTURE, wasm_dir.join("wasm-greeter.wasm")).unwrap();

    let mgr = Manager::new(Options {
        base_dir: tmp.path().to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        ..Default::default()
    });
    mgr.start().unwrap();
    let plugins = mgr.plugins();
    assert_eq!(plugins.len(), 1);
    if plugins[0].state == RunState::Error {
        let ae = plugins[0].api_error.as_ref().expect("api_error set");
        assert_eq!(ae.code, pb::ErrorCode::InvalidArgument as i32);
        assert!(
            ae.message
                .contains("WASI command _start instead of reactor _initialize"),
            "unexpected error: {}",
            ae.message
        );
    } else {
        // Rebuilt with -buildmode=c-shared: should be Running.
        assert_eq!(plugins[0].state, RunState::Running);
    }
    mgr.close().unwrap();
}

#[test]
fn end_to_end_wasm_and_native_reference_plugins() {
    if !Path::new(WASM_GREETER_FIXTURE).exists() || !Path::new(NATIVE_ECHO_FIXTURE).exists() {
        eprintln!("skipping end_to_end_wasm_and_native_reference_plugins: fixtures missing");
        return;
    }

    let tmp = tempfile::tempdir().unwrap();
    let base_dir = tmp.path();
    let wasm_dir = base_dir.join("wasm").join("wasm-greeter");
    let native_dir = base_dir.join("native").join("native-echo");
    fs::create_dir_all(&wasm_dir).unwrap();
    fs::create_dir_all(&native_dir).unwrap();

    fs::copy(WASM_GREETER_FIXTURE, wasm_dir.join("wasm-greeter.wasm")).unwrap();
    let native_bin_out = native_dir.join("native-echo");
    fs::copy(NATIVE_ECHO_FIXTURE, &native_bin_out).unwrap();
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(&native_bin_out, fs::Permissions::from_mode(0o755)).unwrap();
    }
    let pj = r#"{
  "uuid": "com.github.mrpoundsign.towncrier.examples.native-echo",
  "name": "Native Echo",
  "version": "1.0.0",
  "author": "TownCrier",
  "description": "Reference native subprocess plugin.",
  "binaries": {
    "windows/amd64": "native-echo.exe",
    "linux/amd64": "native-echo",
    "darwin/amd64": "native-echo",
    "darwin/arm64": "native-echo"
  }
}"#;
    fs::write(native_dir.join("plugin.json"), pj).unwrap();

    // Local mock HTTP server for native-echo async HTTP fetch test
    let rt = crate::http::io_runtime();
    let (http_addr, http_stop, http_join) = rt.block_on(async {
        let app = Router::new().route("/", get(|| async { "async-pong" }));
        let ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = ln.local_addr().unwrap();
        let (tx, rx) = tokio::sync::oneshot::channel::<()>();
        let join = tokio::spawn(async move {
            let _ = axum::serve(ln, app)
                .with_graceful_shutdown(async {
                    let _ = rx.await;
                })
                .await;
        });
        (addr, tx, join)
    });

    let cfg = Arc::new(Mutex::new(Config::default()));
    let spoken = Arc::new(Mutex::new(Vec::<SpeakRequest>::new()));
    let broadcasts = Arc::new(Mutex::new(Vec::<String>::new()));

    let sp = Arc::clone(&spoken);
    let br = Arc::clone(&broadcasts);
    let cg = Arc::clone(&cfg);
    let cu = Arc::clone(&cfg);

    let mgr = Manager::new(Options {
        base_dir: base_dir.to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            app_version: "v1.0.0-test".into(),
            on_speak: Some(Arc::new(move |req| {
                sp.lock().push(req);
                Ok(())
            })),
            on_overlay_broadcast: Some(Arc::new(move |uuid, ev, payload| {
                br.lock().push(format!("{uuid}:{ev}:{payload}"));
            })),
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

    // Native plugin starts in AwaitingTrust; WASM starts Running immediately
    // (unless fixture was built without -buildmode=c-shared as a WASI _start command module).
    let statuses = mgr.plugins();
    assert_eq!(statuses.len(), 2);
    if statuses.iter().any(|s| {
        s.state == RunState::Error
            && s.error
                .contains("WASI command _start instead of reactor _initialize")
    }) {
        eprintln!(
            "skipping wasm-greeter portion of end_to_end_wasm_and_native_reference_plugins: fixture built without -buildmode=c-shared"
        );
        mgr.close().unwrap();
        let _ = http_stop.send(());
        let _ = rt.block_on(http_join);
        return;
    }
    let by_uuid: HashMap<_, _> = statuses.into_iter().map(|s| (s.uuid.clone(), s)).collect();
    assert_eq!(
        by_uuid[GREETER_UUID].state,
        RunState::Running,
        "wasm error: {}",
        by_uuid[GREETER_UUID].error
    );
    assert_eq!(by_uuid[NATIVE_ECHO_UUID].state, RunState::AwaitingTrust);

    // Approve native plugin trust -> both Running.
    mgr.trust_native_plugin(NATIVE_ECHO_UUID).unwrap();
    for s in mgr.plugins() {
        assert_eq!(
            s.state,
            RunState::Running,
            "plugin {} err: {}",
            s.uuid,
            s.error
        );
    }

    // Trigger WASM config action -> invokes KV + SaveGlobalSettings + Speak.
    let mut gs = mgr.get_global_settings(GREETER_UUID);
    set_setting_string(&mut gs, "template", "Hello {user} (#{count})");
    mgr.invoke_config_action(&CancelToken::new(), GREETER_UUID, "testGreet", Some(gs))
        .unwrap();
    {
        let sp = spoken.lock();
        assert_eq!(sp.len(), 1);
        assert_eq!(sp[0].text, "Hello TestViewer (#1)");
    }

    // Dispatch follow event to WASM (#2) and message event to Native Echo (OverlayBroadcast).
    mgr.dispatch_stream_event(&Event {
        id: "ev-follow-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Follow,
        user_name: "bob".into(),
        display_name: "Bob".into(),
        ..Default::default()
    });
    mgr.dispatch_stream_event(&Event {
        id: "ev-msg-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        display_name: "Alice".into(),
        text: "ping".into(),
        ..Default::default()
    });

    wait_until(
        || spoken.lock().len() >= 2 && !broadcasts.lock().is_empty(),
        Duration::from_secs(5),
    );
    assert_eq!(spoken.lock()[1].text, "Hello Bob (#2)");
    assert!(broadcasts.lock()[0].contains(r#""text":"ping""#));

    // Trigger Native async HTTP via OnConfigAction.
    let mut ping_settings = pb::SettingsMap::default();
    set_setting_string(
        &mut ping_settings,
        "ping_url",
        format!("http://{http_addr}"),
    );
    mgr.invoke_config_action(
        &CancelToken::new(),
        NATIVE_ECHO_UUID,
        "ping",
        Some(ping_settings),
    )
    .unwrap();
    wait_until(
        || broadcasts.lock().iter().any(|b| b.contains("async-pong")),
        Duration::from_secs(5),
    );

    // Verify native stdout was captured in logs without corrupting TCP Protobuf frames.
    let logs = mgr.plugin_logs(NATIVE_ECHO_UUID).join("\n");
    assert!(
        logs.contains("native-echo stdout diagnostic ready"),
        "logs={logs}"
    );

    // Hot reload cleanly tears down and restarts both plugins, preserving KV count (#3).
    mgr.reload().unwrap();
    for s in mgr.plugins() {
        assert_eq!(
            s.state,
            RunState::Running,
            "after reload plugin {} err={}",
            s.uuid,
            s.error
        );
    }
    mgr.invoke_config_action(&CancelToken::new(), GREETER_UUID, "testGreet", None)
        .unwrap();
    {
        let sp = spoken.lock();
        assert_eq!(sp.len(), 3);
        assert_eq!(sp[2].text, "Hello TestViewer (#3)");
    }

    // Per-stream first-message greeting.
    mgr.dispatch_stream_event_with_state(
        &Event {
            id: "ev-msg-offline".into(),
            platform: "twitch".into(),
            kind: EventKind::Message,
            user_id: "u-alice".into(),
            user_name: "alice".into(),
            display_name: "Alice".into(),
            text: "hello offline".into(),
            ..Default::default()
        },
        0,
        false,
    );
    mgr.dispatch_stream_event_with_state(
        &Event {
            id: "ev-msg-s101-1".into(),
            platform: "twitch".into(),
            kind: EventKind::Message,
            user_id: "u-alice".into(),
            user_name: "alice".into(),
            display_name: "Alice".into(),
            text: "hey chat!".into(),
            ..Default::default()
        },
        101,
        true,
    );
    wait_until(|| spoken.lock().len() >= 4, Duration::from_secs(5));
    assert_eq!(spoken.lock()[3].text, "Hey Alice, welcome in!");

    // Disabling/re-enabling native plugin leaves sibling WASM running untouched.
    let wasm_before = mgr.get_entry_for_test(GREETER_UUID).unwrap();
    mgr.set_plugin_enabled(NATIVE_ECHO_UUID, false).unwrap();
    let wasm_after_disable = mgr.get_entry_for_test(GREETER_UUID).unwrap();
    assert!(Arc::ptr_eq(&wasm_before, &wasm_after_disable));
    assert_eq!(
        mgr.get_entry_for_test(NATIVE_ECHO_UUID).unwrap().state(),
        RunState::Disabled
    );

    mgr.set_plugin_enabled(NATIVE_ECHO_UUID, true).unwrap();
    let wasm_after_enable = mgr.get_entry_for_test(GREETER_UUID).unwrap();
    assert!(Arc::ptr_eq(&wasm_before, &wasm_after_enable));
    assert_eq!(
        mgr.get_entry_for_test(NATIVE_ECHO_UUID).unwrap().state(),
        RunState::Running
    );

    mgr.close().unwrap();
    let _ = http_stop.send(());
    let _ = rt.block_on(http_join);
}

#[test]
fn version_mismatch_handshake_error() {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let addr = listener.local_addr().unwrap();
    let mut client_conn = TcpStream::connect(addr).unwrap();
    let (mut server_conn, _) = listener.accept().unwrap();

    let server = thread::spawn(move || -> Result<(), String> {
        let pre = read_preamble(&mut server_conn).map_err(|e| e.to_string())?;
        if pre.token != "tok" {
            return Err("bad token".into());
        }
        let ver_err = check_version(pre.major as u32, pre.min_host_minor as u32);
        write_frame(&mut server_conn, &new_handshake_response(ver_err)).map_err(|e| e.to_string())
    });

    write_preamble(&mut client_conn, 2, 0, "tok").unwrap();
    let resp: pb::HandshakeResponse = read_frame(&mut client_conn).unwrap();
    server.join().unwrap().unwrap();

    assert!(!resp.ok);
    let err = resp.error.unwrap();
    assert_eq!(err.code, pb::ErrorCode::UnsupportedApiVersion as i32);
    assert!(err.message.contains("API v2"));
}

#[test]
fn end_to_end_native_ui_and_overlay_asset_plugin() {
    // Covered in unit tests when ui-demo fixture binary is not pre-built.
    let fixture = "/home/mrp/.cache/towncrier-rust-fixtures/ui-demo";
    if !Path::new(fixture).exists() {
        eprintln!(
            "skipping end_to_end_native_ui_and_overlay_asset_plugin: ui-demo fixture missing"
        );
        return;
    }
    let tmp = tempfile::tempdir().unwrap();
    let plug_dir = tmp.path().join("native").join("ui-demo");
    fs::create_dir_all(&plug_dir).unwrap();
    let bin_out = plug_dir.join("ui-demo");
    fs::copy(fixture, &bin_out).unwrap();
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(&bin_out, fs::Permissions::from_mode(0o755)).unwrap();
    }
    let pj = r#"{"uuid":"com.example.uidemo","name":"UI Demo","version":"1.0.0","binaries":{"linux/amd64":"ui-demo"}}"#;
    fs::write(plug_dir.join("plugin.json"), pj).unwrap();

    let cfg = Arc::new(Mutex::new(Config::default()));
    let cg = Arc::clone(&cfg);
    let cu = Arc::clone(&cfg);
    let mgr = Manager::new(Options {
        base_dir: tmp.path().to_string_lossy().to_string(),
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
    mgr.trust_native_plugin("com.example.uidemo").unwrap();
    let snap = mgr
        .render_view(&CancelToken::new(), "com.example.uidemo", "main")
        .unwrap();
    assert_eq!(snap.view_id, "main");
    mgr.close().unwrap();
}

#[test]
fn reload_plugin_rejects_uuid_collision() {
    if !Path::new(WASM_GREETER_FIXTURE).exists() {
        eprintln!("skipping reload_plugin_rejects_uuid_collision: fixture missing");
        return;
    }
    let tmp = tempfile::tempdir().unwrap();
    let wasm_dir = tmp.path().join("wasm");
    fs::create_dir_all(&wasm_dir).unwrap();
    let greeter_path = wasm_dir.join("wasm-greeter.wasm");
    let dup_path = wasm_dir.join("plugin-a.wasm");
    let greeter_bytes = fs::read(WASM_GREETER_FIXTURE).unwrap();
    fs::write(&greeter_path, &greeter_bytes).unwrap();
    // Write a minimal valid invalid-bytes placeholder for plugin-a initially, then overwrite with greeter.
    fs::write(&dup_path, b"not-a-wasm").unwrap();

    let cfg = Arc::new(Mutex::new(Config::default()));
    let cg = Arc::clone(&cfg);
    let mgr = Manager::new(Options {
        base_dir: tmp.path().to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            get_config: Some(Arc::new(move || cg.lock().clone())),
            ..Default::default()
        },
        ..Default::default()
    });
    mgr.start().unwrap();

    if mgr.plugins().iter().any(|s| {
        s.state == RunState::Error
            && s.error
                .contains("WASI command _start instead of reactor _initialize")
    }) {
        eprintln!(
            "skipping reload_plugin_rejects_uuid_collision: wasm-greeter fixture built without -buildmode=c-shared"
        );
        mgr.close().unwrap();
        return;
    }

    let greeter_before = mgr.get_entry_for_test(GREETER_UUID).unwrap();
    assert_eq!(greeter_before.state(), RunState::Running);

    let err_key = format!("err:{}", dup_path.canonicalize().unwrap().to_string_lossy());
    assert!(mgr.get_entry_for_test(&err_key).is_some());

    // Overwrite plugin-a with wasm-greeter bytes and restart the error entry key -> must detect UUID collision!
    fs::write(&dup_path, &greeter_bytes).unwrap();
    let reload_err = mgr.restart_plugin(&err_key).unwrap_err();
    assert!(
        reload_err.to_string().contains("UUID collision"),
        "err={reload_err}"
    );
    let greeter_after = mgr.get_entry_for_test(GREETER_UUID).unwrap();
    assert!(Arc::ptr_eq(&greeter_before, &greeter_after));
    assert_eq!(greeter_after.state(), RunState::Running);
    let err_after = mgr.get_entry_for_test(&err_key).unwrap();
    assert_eq!(err_after.state(), RunState::Error);
    assert!(err_after.err_msg().contains("UUID collision"));

    mgr.close().unwrap();
}

fn wait_until<F: Fn() -> bool>(pred: F, timeout: Duration) {
    let dl = Instant::now() + timeout;
    while Instant::now() < dl {
        if pred() {
            return;
        }
        thread::sleep(Duration::from_millis(25));
    }
    panic!("condition not met within {timeout:?}");
}
