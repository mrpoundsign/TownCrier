//! Comprehensive headless UI tests for `tc-ui-plugins`.
//!
//! Strictly isolated: uses `tempfile::tempdir()` and `tc_ui_kit::create_isolated_test_ui_context()`,
//! never touching real `%APPDATA%` or `~/.config`.

use std::collections::BTreeMap;
use std::fs;
use std::path::PathBuf;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use parking_lot::Mutex;
use serde_json::json;
use tc_config::{Config, TrustedNativePlugin};
use tc_pluginhost::{
    CuratedRelease, HostCallbacks, Manager as PluginManager, Options as PluginHostOptions,
    PluginUiUpdate, RunState,
};
use tc_proto::plugin::v1 as pb;
use tc_secrets::MemoryStore as SecretsMemoryStore;
use tc_ui_kit::{
    create_isolated_test_ui_context, BadgeTone, MockPlatformDialogs, TestUiHarness, UiEvent,
};

use crate::curated::{curated_action_state, current_platform_key, is_valid_https_url};
use crate::{
    compute_wasm_cache_info, format_grouped_sha256, format_permissions_summary,
    format_plugin_display_path, format_plugin_state_label, plugin_startup_error,
    sanitize_plugin_export_filename, CuratedPluginsDialog, PluginSettingsForm, PluginTabHost,
    PluginUiReconciler, PluginsTabView, ReconcilerCallbacks, AWAITING_TRUST_NOTICE,
    CURATED_NATIVE_SECURITY_NOTICE, TRUST_CONFIRM_PHRASE,
};

fn seed_untrusted_native_plugin(base_dir: &std::path::Path, uuid: &str, name: &str) {
    let dir = base_dir.join("native").join("testplug");
    fs::create_dir_all(&dir).expect("create native plugin dir");
    fs::write(dir.join("testplug.bin"), b"dummy-native-binary").expect("write dummy bin");
    let manifest = json!({
        "uuid": uuid,
        "name": name,
        "version": "1.2.0",
        "author": "mrpoundsign",
        "description": "Test native helper plugin.",
        "binaries": {
            "linux/amd64": "testplug.bin",
            "windows/amd64": "testplug.bin",
            "darwin/arm64": "testplug.bin",
            "darwin/amd64": "testplug.bin"
        }
    });
    fs::write(
        dir.join("plugin.json"),
        serde_json::to_vec_pretty(&manifest).expect("serialize manifest"),
    )
    .expect("write plugin.json");
}

fn attach_manager_for_tempdir(
    session: &Arc<tc_app::Session>,
    tmp: &std::path::Path,
) -> Arc<PluginManager> {
    let s_get = Arc::clone(session);
    let s_upd = Arc::clone(session);
    let mgr = PluginManager::new(PluginHostOptions {
        base_dir: tmp.to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        plugin_work_dirs: BTreeMap::new(),
        secrets: Some(Arc::new(SecretsMemoryStore::new())),
        callbacks: HostCallbacks {
            app_version: "1.0.0".into(),
            get_config: Some(Arc::new(move || s_get.config())),
            update_config: Some(Arc::new(move |f| s_upd.update_config(|c| f(c)))),
            ..Default::default()
        },
    });
    mgr.start().expect("start plugin manager");
    session.set_plugin_manager(Some(Arc::clone(&mgr)));
    mgr
}

fn wait_until(cond: impl Fn() -> bool) {
    let deadline = Instant::now() + Duration::from_secs(3);
    while Instant::now() < deadline {
        if cond() {
            return;
        }
        std::thread::sleep(Duration::from_millis(10));
    }
    panic!("timed out waiting for async condition");
}

fn ui_node(id: &str, kind: pb::ui_node::Kind) -> pb::UiNode {
    pb::UiNode {
        id: id.into(),
        hidden: false,
        kind: Some(kind),
    }
}

fn text_node(id: &str, text: &str) -> pb::UiNode {
    ui_node(
        id,
        pb::ui_node::Kind::Text(pb::TextNode {
            text: text.into(),
            ..Default::default()
        }),
    )
}

#[test]
fn plugins_tab_os_agnostic_wording_and_untrusted_detection() {
    let tmp = tempfile::tempdir().expect("tempdir");
    seed_untrusted_native_plugin(tmp.path(), "com.example.ui.native", "UI Native Test");

    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mgr = attach_manager_for_tempdir(&session, tmp.path());

    let mut view = PluginsTabView::new(Arc::clone(&session));
    assert!(view.has_untrusted_plugins());

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });

    // Header actions
    harness.assert_contains_text("Plugin System");
    harness.assert_contains_text("Browse Plugins");
    harness.assert_contains_text("Open Plugins Folder");
    harness.assert_contains_text("Add Extra Path");
    harness.assert_contains_text("Reload All");
    harness.assert_contains_text("Enable Plugins (WASM & Native Subprocess)");

    // WASM Cache card
    harness.assert_contains_text("WASM Compilation Cache");
    harness.assert_contains_text("Disk Cache");

    // Native plugin card
    harness.assert_contains_text("UI Native Test v1.2.0");
    harness.assert_contains_text("Native • Unsandboxed");
    harness.assert_contains_text("Awaiting Trust");
    harness.assert_contains_text("Review & Approve…");
    harness.assert_contains_text(AWAITING_TRUST_NOTICE);
    harness.assert_not_contains_text("Windows user permissions");

    // Open Review & Approve confirm dialog and verify OS-agnostic wording
    assert!(view.open_trust_dialog("com.example.ui.native"));
    assert!(view.is_trust_dialog_open());
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Trust Native Plugin");
    harness.assert_contains_text(TRUST_CONFIRM_PHRASE);
    harness.assert_not_contains_text("Windows user permissions");

    let _ = mgr.close();
}

#[test]
fn plugins_tab_formatting_and_wasm_cache_helpers() {
    assert_eq!(
        format_grouped_sha256("abcdef0123456789abcdef01"),
        "abcdef01 23456789 abcdef01"
    );
    assert_eq!(format_grouped_sha256("short"), "short");
    assert_eq!(format_plugin_state_label(RunState::Running), "Running");
    assert_eq!(
        format_plugin_state_label(RunState::AwaitingTrust),
        "Awaiting Trust"
    );
    assert_eq!(format_plugin_state_label(RunState::Disabled), "Disabled");
    assert_eq!(format_plugin_state_label(RunState::Error), "Failed");
    assert_eq!(format_plugin_state_label(RunState::Stopped), "Stopped");

    let tmp = tempfile::tempdir().expect("tempdir");
    let manifest_path = tmp.path().join("native").join("demo").join("plugin.json");
    let rel = format_plugin_display_path(
        tmp.path().to_string_lossy().as_ref(),
        manifest_path.to_string_lossy().as_ref(),
    );
    assert_eq!(rel, "plugins/native/demo/plugin.json");

    let empty_info = compute_wasm_cache_info("");
    assert!(!empty_info.is_persistent);
    assert_eq!(empty_info.file_count, 0);

    let cache_dir = tmp.path().join("cache").join("wasm");
    fs::create_dir_all(&cache_dir).expect("create cache dir");
    fs::write(cache_dir.join("mod1.cwasm"), vec![0u8; 512]).expect("write cache file");
    let disk_info = compute_wasm_cache_info(tmp.path().to_string_lossy().as_ref());
    assert!(disk_info.is_persistent);
    assert_eq!(disk_info.file_count, 1);
    assert_eq!(disk_info.total_bytes, 512);

    let status = tc_pluginhost::PluginStatus {
        instance_id: 1,
        uuid: "com.example.perms".into(),
        name: "Perms".into(),
        version: "1.0.0".into(),
        author: "dev".into(),
        description: String::new(),
        runtime: pb::RuntimeKind::Wasm,
        path: String::new(),
        binary_path: String::new(),
        binary_sha256: String::new(),
        api_version: "1.0.0".into(),
        required_capabilities: vec![],
        permissions: Some(pb::Permissions {
            read_events: true,
            speak_tts: true,
            kv_storage: true,
            overlay_broadcast: true,
            send_chat: false,
            moderate: false,
            use_llm: true,
            ..Default::default()
        }),
        allowed_hosts: vec!["api.example.com".into()],
        has_global_settings: false,
        global_schema: vec![],
        action_count: 0,
        actions: vec![],
        action_visuals: BTreeMap::new(),
        triggers: vec![],
        views: vec![],
        overlay_widgets: vec![],
        state: RunState::Running,
        error: String::new(),
        api_error: None,
    };
    let summary = format_permissions_summary(&status);
    assert_eq!(
        summary,
        "Permissions: events, speak_tts, kv_storage, overlay, llm | Allowed Hosts: api.example.com"
    );
}

#[test]
fn plugin_startup_error_detects_failed_native_plugin() {
    let tmp = tempfile::tempdir().expect("tempdir");
    let bad_dir = tmp.path().join("native").join("broken-native");
    fs::create_dir_all(&bad_dir).expect("mkdir");
    fs::write(
        bad_dir.join("plugin.json"),
        r#"{"uuid":"com.example.broken","name":"Broken","binary":"missing.exe"}"#,
    )
    .expect("write plugin.json");

    let (session, _ui_ctx, _rt) = create_isolated_test_ui_context();
    let mgr = attach_manager_for_tempdir(&session, tmp.path());

    assert!(plugin_startup_error(&mgr, "com.example.broken").is_some());
    assert!(plugin_startup_error(&mgr, "com.example.nonexistent").is_none());
    let _ = mgr.close();
}

#[test]
fn curated_dialog_async_load_filter_refresh_and_error() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let _ = session;
    let calls = Arc::new(AtomicUsize::new(0));
    let calls_c = Arc::clone(&calls);

    let fetcher = Arc::new(move || {
        calls_c.fetch_add(1, Ordering::SeqCst);
        Ok(vec![
            CuratedRelease {
                uuid: "com.example.curated.wasm".into(),
                name: "Demo WASM Plugin".into(),
                version: "1.2.3".into(),
                platform: tc_pluginhost::CURATED_PLATFORM_WASM.into(),
                url: "https://example.com/demo.wasm".into(),
                sha256: "a".repeat(64),
                description: "Sandboxed chat helper".into(),
                author: "mrpoundsign".into(),
                icon_url: String::new(),
                homepage: "https://github.com/mrpoundsign/TownCrier".into(),
            },
            CuratedRelease {
                uuid: "com.example.curated.native".into(),
                name: "Native Helper".into(),
                version: "0.2.1".into(),
                platform: current_platform_key().into(),
                url: "https://example.com/native.zip".into(),
                sha256: "b".repeat(64),
                description: "Runs local desktop helper runtime.".into(),
                author: "mrpoundsign".into(),
                icon_url: String::new(),
                homepage: String::new(),
            },
            CuratedRelease {
                uuid: "com.example.curated.otheros".into(),
                name: "Unsupported OS Plugin".into(),
                version: "9.9.9".into(),
                platform: "plan9/riscv".into(),
                url: "https://example.com/other.zip".into(),
                sha256: "c".repeat(64),
                description: "Should be filtered out.".into(),
                author: "nobody".into(),
                icon_url: String::new(),
                homepage: String::new(),
            },
        ])
    });

    let mut dlg = CuratedPluginsDialog::with_fetcher(fetcher);
    dlg.open(&ui_ctx.rt, None);
    wait_until(|| !dlg.is_loading());
    assert_eq!(dlg.loaded_count(), 3);
    assert_eq!(calls.load(Ordering::SeqCst), 1);

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        dlg.render_contents(ui, &mut ui_ctx);
    });

    harness.assert_contains_text("Demo WASM Plugin");
    harness.assert_contains_text("v1.2.3");
    harness.assert_contains_text("by mrpoundsign");
    harness.assert_contains_text("WASM • Sandboxed");
    harness.assert_contains_text("Native Helper");
    harness.assert_contains_text("Native • Unsandboxed");
    harness.assert_contains_text(CURATED_NATIVE_SECURITY_NOTICE);
    harness.assert_not_contains_text("Windows user permissions");
    harness.assert_contains_text("2 Available");
    harness.assert_contains_text("Project Page ↗");
    harness.assert_contains_text("Install");
    harness.assert_contains_text("Refresh");
    harness.assert_not_contains_text("Unsupported OS Plugin");

    // Search filter hides non-matching entries
    dlg.set_search_query("Native");
    harness.run_frames(2, |ui| {
        dlg.render_contents(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Native Helper");
    harness.assert_contains_text("1 Available");
    harness.assert_not_contains_text("Demo WASM Plugin");

    // Refresh calls fetcher again
    dlg.refresh(&ui_ctx.rt, None);
    wait_until(|| !dlg.is_loading());
    assert_eq!(calls.load(Ordering::SeqCst), 2);

    // Error state displays rose callout banner
    dlg.set_fetcher(Arc::new(|| Err("catalog unavailable".into())));
    dlg.refresh(&ui_ctx.rt, None);
    wait_until(|| !dlg.is_loading());
    assert_eq!(dlg.error_message().as_deref(), Some("catalog unavailable"));
    harness.run_frames(2, |ui| {
        dlg.render_contents(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Catalog Error");
    harness.assert_contains_text("catalog unavailable");

    // URL validation helper
    assert!(is_valid_https_url(
        "https://github.com/mrpoundsign/TownCrier"
    ));
    assert!(!is_valid_https_url("http://insecure.example.com"));
    assert!(!is_valid_https_url("https://user:pass@example.com"));
    assert!(!is_valid_https_url(""));

    // Action state helper
    let mut cfg = Config::default();
    let wasm_rel = CuratedRelease {
        uuid: "com.example.w".into(),
        name: "W".into(),
        version: "2.0.0".into(),
        platform: "wasm".into(),
        url: "https://example.com/w.wasm".into(),
        sha256: "a".repeat(64),
        description: String::new(),
        author: String::new(),
        icon_url: String::new(),
        homepage: String::new(),
    };
    assert_eq!(
        curated_action_state(&wasm_rel, &[], &cfg).action_title,
        "Install"
    );
    cfg.plugins.trusted_native.insert(
        "com.example.n".into(),
        TrustedNativePlugin {
            package_sha256: "pkg".into(),
            sha256: "bin".into(),
            binary_path: "bin".into(),
            approved_at: String::new(),
        },
    );
    let native_rel = CuratedRelease {
        uuid: "com.example.n".into(),
        name: "N".into(),
        version: "1.0.0".into(),
        platform: current_platform_key().into(),
        url: "https://example.com/n.zip".into(),
        sha256: "b".repeat(64),
        description: String::new(),
        author: String::new(),
        icon_url: String::new(),
        homepage: String::new(),
    };
    let st = curated_action_state(&native_rel, &[], &cfg);
    assert_eq!(st.action_title, "Reinstall");
    assert_eq!(st.status_pill_text, Some("Installed"));
    assert_eq!(st.status_pill_tone, BadgeTone::Emerald);
}

#[test]
fn plugin_settings_form_fields_save_and_reset_defaults() {
    let tmp = tempfile::tempdir().expect("tempdir");
    let export_dir = tmp.path().join("exports").to_string_lossy().to_string();
    let uuid = "com.example.fileform";

    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            let entry = c.plugins.plugin_settings.entry(uuid.into()).or_default();
            entry.insert("export_dir".into(), json!(export_dir));
            entry.insert("title".into(), json!("Stream Alerts"));
            entry.insert("enabled".into(), json!(true));
            entry.insert("volume".into(), json!(75.0));
            entry.insert("mode".into(), json!("compact"));
        })
        .expect("seed config");

    let schema = vec![
        pb::SettingField {
            key: "title".into(),
            label: "Overlay Title".into(),
            r#type: pb::SettingFieldType::Text as i32,
            default_value: Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::StringVal("Default Title".into())),
            }),
            ..Default::default()
        },
        pb::SettingField {
            key: "api_key".into(),
            label: "API Key".into(),
            r#type: pb::SettingFieldType::Password as i32,
            placeholder: "Enter key".into(),
            ..Default::default()
        },
        pb::SettingField {
            key: "enabled".into(),
            label: "Enable Alerts".into(),
            r#type: pb::SettingFieldType::Bool as i32,
            default_value: Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::BoolVal(false)),
            }),
            ..Default::default()
        },
        pb::SettingField {
            key: "volume".into(),
            label: "Alert Volume".into(),
            r#type: pb::SettingFieldType::Number as i32,
            default_value: Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::NumberVal(50.0)),
            }),
            ..Default::default()
        },
        pb::SettingField {
            key: "mode".into(),
            label: "Layout Mode".into(),
            r#type: pb::SettingFieldType::Select as i32,
            options: vec![
                pb::SelectOption {
                    label: "Compact".into(),
                    value: "compact".into(),
                },
                pb::SelectOption {
                    label: "Expanded".into(),
                    value: "expanded".into(),
                },
            ],
            ..Default::default()
        },
        pb::SettingField {
            key: "export_dir".into(),
            label: "Output Location".into(),
            r#type: pb::SettingFieldType::File as i32,
            section: "End-Stream Scene".into(),
            placeholder: "Folder or file path".into(),
            default_value: Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::StringVal(
                    tmp.path()
                        .join("manifest_default")
                        .to_string_lossy()
                        .to_string(),
                )),
            }),
            ..Default::default()
        },
    ];

    let mut form = PluginSettingsForm::new(Arc::clone(&session), uuid, schema);
    assert_eq!(form.get_text("title"), Some("Stream Alerts"));
    assert_eq!(form.get_bool("enabled"), Some(true));
    assert_eq!(form.get_text("mode"), Some("compact"));
    assert_eq!(form.get_text("export_dir"), Some(export_dir.as_str()));

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        form.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Overlay Title");
    harness.assert_contains_text("API Key");
    harness.assert_contains_text("Clear stored secret on save");
    harness.assert_contains_text("Enable Alerts");
    harness.assert_contains_text("Alert Volume");
    harness.assert_contains_text("Layout Mode");
    harness.assert_contains_text("Output Location");
    harness.assert_contains_text("Browse…");
    harness.assert_contains_text("Save Settings");
    harness.assert_contains_text("Reset Defaults");

    // Save approves the FILE destination in config (via session.update_config fallback)
    form.set_text("mode", "expanded");
    form.save(&mut ui_ctx).expect("save settings");
    let cfg = session.config();
    assert_eq!(
        cfg.plugins
            .approved_export_paths
            .get(uuid)
            .and_then(|m| m.get("export_dir"))
            .map(String::as_str),
        Some(export_dir.as_str())
    );
    assert_eq!(
        cfg.plugins
            .plugin_settings
            .get(uuid)
            .and_then(|m| m.get("mode"))
            .and_then(|v| v.as_str()),
        Some("expanded")
    );

    // Reset Defaults must clear FILE destinations (never trusting manifest DefaultValue)
    form.reset_defaults(&mut ui_ctx).expect("reset defaults");
    let cfg_after = session.config();
    assert_eq!(
        cfg_after
            .plugins
            .plugin_settings
            .get(uuid)
            .and_then(|m| m.get("export_dir"))
            .and_then(|v| v.as_str()),
        Some("")
    );
    assert!(cfg_after
        .plugins
        .approved_export_paths
        .get(uuid)
        .is_none_or(|m| !m.contains_key("export_dir")));
    assert_eq!(
        cfg_after
            .plugins
            .plugin_settings
            .get(uuid)
            .and_then(|m| m.get("title"))
            .and_then(|v| v.as_str()),
        Some("Default Title")
    );
}

#[test]
fn plugin_ui_reconciler_snapshot_patch_guards_and_events() {
    let tmp = tempfile::tempdir().expect("tempdir");
    let export_target: PathBuf = tmp.path().join("wordcloud.svg");
    let dialogs = Arc::new(MockPlatformDialogs::new());
    *dialogs.next_save_file.lock() = Some(export_target.clone());

    let (_session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    ui_ctx.dialogs = dialogs;

    let events: Arc<Mutex<Vec<pb::UiEvent>>> = Arc::new(Mutex::new(Vec::new()));
    let resync_calls = Arc::new(AtomicUsize::new(0));
    let toasts: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));

    let events_c = Arc::clone(&events);
    let resync_c = Arc::clone(&resync_calls);
    let toasts_c = Arc::clone(&toasts);

    let mut rec = PluginUiReconciler::new(
        "main",
        ReconcilerCallbacks {
            on_ui_event: Some(Arc::new(move |ev| events_c.lock().push(ev))),
            on_resync: Some(Arc::new(move || {
                resync_c.fetch_add(1, Ordering::SeqCst);
            })),
            on_toast: Some(Arc::new(move |msg, _| toasts_c.lock().push(msg))),
            ..Default::default()
        },
    );

    let snapshot = pb::UiSnapshot {
        view_id: "main".into(),
        revision: 1,
        root: Some(ui_node(
            "root",
            pb::ui_node::Kind::Vbox(pb::VBoxNode {
                children: vec![
                    text_node("title", "Initial Title"),
                    ui_node(
                        "badge",
                        pb::ui_node::Kind::Badge(pb::BadgeNode {
                            text: "LIVE".into(),
                            tone: pb::SemanticTone::ToneSuccess as i32,
                        }),
                    ),
                    ui_node(
                        "play",
                        pb::ui_node::Kind::Button(pb::ButtonNode {
                            label: "Play".into(),
                            importance: pb::ButtonImportance::High as i32,
                            ..Default::default()
                        }),
                    ),
                    ui_node(
                        "search",
                        pb::ui_node::Kind::TextInput(pb::TextInputNode {
                            placeholder: "Type…".into(),
                            value: "beethoven".into(),
                            ..Default::default()
                        }),
                    ),
                    ui_node(
                        "seek",
                        pb::ui_node::Kind::Slider(pb::SliderNode {
                            min: 0.0,
                            max: 100.0,
                            step: 1.0,
                            value: 33.0,
                            disabled: false,
                        }),
                    ),
                    ui_node(
                        "prog",
                        pb::ui_node::Kind::Progress(pb::ProgressNode {
                            value: 0.1,
                            indeterminate: false,
                        }),
                    ),
                    ui_node(
                        "chk",
                        pb::ui_node::Kind::Checkbox(pb::CheckboxNode {
                            label: "Approve".into(),
                            checked: false,
                            disabled: false,
                        }),
                    ),
                    ui_node(
                        "sel",
                        pb::ui_node::Kind::Select(pb::SelectNode {
                            options: vec!["One".into(), "Two".into()],
                            selected: "One".into(),
                            ..Default::default()
                        }),
                    ),
                    ui_node(
                        "tbl",
                        pb::ui_node::Kind::Grid(pb::GridNode {
                            columns: 2,
                            children: vec![text_node("c1", "Track"), text_node("c2", "Artist")],
                        }),
                    ),
                    ui_node("sep", pb::ui_node::Kind::Separator(pb::SeparatorNode {})),
                    ui_node("sp", pb::ui_node::Kind::Spacer(pb::SpacerNode {})),
                ],
            }),
        )),
    };

    rec.apply_snapshot(snapshot);
    assert_eq!(rec.revision(), 1);
    assert_eq!(rec.node_text("title"), Some("Initial Title"));

    // Render one headless frame verifying Obsidian Slate layout renders cleanly
    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        rec.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Initial Title");
    harness.assert_contains_text("LIVE");
    harness.assert_contains_text("Play");
    harness.assert_contains_text("Approve");
    harness.assert_contains_text("Track");

    // Emitted button click
    rec.emit_click("play");
    {
        let evs = events.lock();
        assert_eq!(evs.len(), 1);
        assert_eq!(evs[0].node_id, "play");
        assert_eq!(evs[0].kind, pb::UiEventKind::Click as i32);
    }

    // Focus guard on TextInput + drag guard on Slider
    rec.set_node_focused("search", true);
    rec.set_node_dragging("seek", true);

    let ok = rec.apply_patch(
        pb::UiPatchBatch {
            view_id: "main".into(),
            base_revision: 1,
            revision: 2,
            ops: vec![
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::SetProps(pb::SetPropsOp {
                        target_id: "title".into(),
                        text: Some("Patched Title".into()),
                        ..Default::default()
                    })),
                },
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::SetProps(pb::SetPropsOp {
                        target_id: "search".into(),
                        value: Some("server-echo".into()),
                        ..Default::default()
                    })),
                },
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::SetProps(pb::SetPropsOp {
                        target_id: "seek".into(),
                        number_value: Some(99.0),
                        ..Default::default()
                    })),
                },
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::SetProps(pb::SetPropsOp {
                        target_id: "prog".into(),
                        number_value: Some(0.5),
                        ..Default::default()
                    })),
                },
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::SetProps(pb::SetPropsOp {
                        target_id: "chk".into(),
                        bool_value: Some(true),
                        ..Default::default()
                    })),
                },
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::ShowToast(pb::ShowToastOp {
                        message: "Now Playing".into(),
                        tone: pb::SemanticTone::ToneSuccess as i32,
                    })),
                },
            ],
        },
        Some(&mut ui_ctx),
    );
    assert!(ok);
    assert_eq!(rec.revision(), 2);
    assert_eq!(rec.node_text("title"), Some("Patched Title"));
    assert_eq!(
        rec.node_value("search"),
        Some("beethoven"),
        "focused TextInput must ignore non-forced SetProps value"
    );
    assert_eq!(
        rec.node_number("seek"),
        Some(33.0),
        "dragging Slider must ignore programmatic value update"
    );
    assert_eq!(rec.node_number("prog"), Some(0.5));
    assert_eq!(rec.node_bool("chk"), Some(true));
    assert_eq!(&*toasts.lock(), &vec!["Now Playing".to_string()]);

    // Force value overrides focus guard; releasing drag unlocks slider updates
    rec.set_node_dragging("seek", false);
    assert!(rec.apply_patch(
        pb::UiPatchBatch {
            view_id: "main".into(),
            base_revision: 2,
            revision: 3,
            ops: vec![
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::SetProps(pb::SetPropsOp {
                        target_id: "search".into(),
                        value: Some("forced".into()),
                        force_value: true,
                        ..Default::default()
                    })),
                },
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::SetProps(pb::SetPropsOp {
                        target_id: "seek".into(),
                        number_value: Some(77.0),
                        ..Default::default()
                    })),
                },
            ],
        },
        None,
    ));
    assert_eq!(rec.node_value("search"), Some("forced"));
    assert_eq!(rec.node_number("seek"), Some(77.0));

    // InsertChild, ReplaceSubtree, RemoveChild
    assert!(rec.apply_patch(
        pb::UiPatchBatch {
            view_id: "main".into(),
            base_revision: 3,
            revision: 4,
            ops: vec![
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::InsertChild(pb::InsertChildOp {
                        parent_id: "root".into(),
                        index: 1,
                        node: Some(text_node("extra", "Inserted")),
                    })),
                },
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::ReplaceSubtree(pb::ReplaceSubtreeOp {
                        target_id: "extra".into(),
                        node: Some(text_node("extra", "Replaced")),
                    })),
                },
            ],
        },
        None,
    ));
    assert_eq!(rec.node_text("extra"), Some("Replaced"));

    assert!(rec.apply_patch(
        pb::UiPatchBatch {
            view_id: "main".into(),
            base_revision: 4,
            revision: 5,
            ops: vec![pb::UiPatchOp {
                op: Some(pb::ui_patch_op::Op::RemoveChild(pb::RemoveChildOp {
                    target_id: "extra".into(),
                })),
            }],
        },
        None,
    ));
    assert!(!rec.has_node("extra"));

    // ShowDialog + SaveFile ops
    assert!(rec.apply_patch(
        pb::UiPatchBatch {
            view_id: "main".into(),
            base_revision: 5,
            revision: 6,
            ops: vec![
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::ShowDialog(pb::ShowDialogOp {
                        dialog_id: "confirm-reset".into(),
                        title: "Reset Queue?".into(),
                        body: "Clear all queued items.".into(),
                        confirm_label: "Reset".into(),
                        cancel_label: "Keep".into(),
                    })),
                },
                pb::UiPatchOp {
                    op: Some(pb::ui_patch_op::Op::SaveFile(pb::SaveFileOp {
                        default_filename: "../../evil/wordcloud.svg".into(),
                        data: b"<svg/>".to_vec(),
                        mime_type: "image/svg+xml".into(),
                    })),
                },
            ],
        },
        Some(&mut ui_ctx),
    ));
    assert_eq!(rec.active_dialog_count(), 1);
    assert_eq!(
        fs::read(&export_target).expect("read saved export"),
        b"<svg/>"
    );
    assert!(rec.resolve_dialog("confirm-reset", true));
    assert_eq!(rec.active_dialog_count(), 0);
    assert_eq!(
        events.lock().last().map(|e| e.kind),
        Some(pb::UiEventKind::DialogConfirmed as i32)
    );

    // Base revision mismatch triggers resync callback
    let ok_mismatch = rec.apply_patch(
        pb::UiPatchBatch {
            view_id: "main".into(),
            base_revision: 999,
            revision: 1000,
            ops: vec![pb::UiPatchOp {
                op: Some(pb::ui_patch_op::Op::SetProps(pb::SetPropsOp {
                    target_id: "title".into(),
                    text: Some("ShouldSkip".into()),
                    ..Default::default()
                })),
            }],
        },
        None,
    );
    assert!(!ok_mismatch);
    assert_eq!(resync_calls.load(Ordering::SeqCst), 1);
    assert_eq!(rec.node_text("title"), Some("Patched Title"));

    // Sanitizer unit assertions
    assert_eq!(sanitize_plugin_export_filename(""), "export.bin");
    assert_eq!(sanitize_plugin_export_filename(".."), "export.bin");
    assert_eq!(sanitize_plugin_export_filename("."), "export.bin");
    assert_eq!(
        sanitize_plugin_export_filename("../../evil/cloud.svg"),
        "cloud.svg"
    );
    assert_eq!(
        sanitize_plugin_export_filename(r"..\..\evil\cloud.svg"),
        "cloud.svg"
    );
}

#[test]
fn plugin_tab_host_status_panels_and_live_snapshot() {
    let tmp = tempfile::tempdir().expect("tempdir");
    seed_untrusted_native_plugin(tmp.path(), "com.example.host.native", "Host Native");

    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mgr = attach_manager_for_tempdir(&session, tmp.path());

    let mut host = PluginTabHost::new(
        Arc::clone(&mgr),
        "com.example.host.native",
        "Host Native",
        "main",
    );

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        host.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Host Native Awaiting Trust");
    harness.assert_contains_text(AWAITING_TRUST_NOTICE);
    harness.assert_not_contains_text("Windows user permissions");

    // Receiving a live PluginUiUpdate mounts the declarative view inside the host
    host.handle_event(&UiEvent::PluginUiUpdate(PluginUiUpdate {
        plugin_uuid: "com.example.host.native".into(),
        view_id: "main".into(),
        snapshot: Some(pb::UiSnapshot {
            view_id: "main".into(),
            revision: 1,
            root: Some(text_node("hello", "Hello From Plugin")),
        }),
        patch: None,
    }));
    harness.run_frames(2, |ui| {
        host.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Hello From Plugin");
    assert_eq!(host.reconciler().revision(), 1);

    // Unknown plugin shows isolated Stopped status panel
    let mut missing_host =
        PluginTabHost::new(Arc::clone(&mgr), "com.example.missing", "Missing", "main");
    harness.run_frames(2, |ui| {
        missing_host.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Missing Unavailable");
    harness.assert_contains_text("Plugin is no longer loaded.");

    let _ = mgr.close();
}

#[test]
fn plugin_ui_reconciler_renders_all_layout_and_display_nodes() {
    let (_session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut rec = PluginUiReconciler::new("showcase", ReconcilerCallbacks::default());

    let snapshot = pb::UiSnapshot {
        view_id: "showcase".into(),
        revision: 1,
        root: Some(ui_node(
            "root",
            pb::ui_node::Kind::Scroll(Box::new(pb::ScrollNode {
                horizontal: false,
                min_width: 0.0,
                min_height: 200.0,
                content: Some(Box::new(ui_node(
                    "card",
                    pb::ui_node::Kind::Card(Box::new(pb::CardNode {
                        title: "Showcase Card".into(),
                        subtitle: "Subtitle".into(),
                        content: Some(Box::new(ui_node(
                            "col",
                            pb::ui_node::Kind::Vbox(pb::VBoxNode {
                                children: vec![
                                    ui_node(
                                        "md",
                                        pb::ui_node::Kind::Markdown(pb::MarkdownNode {
                                            markdown: "# Heading\n## Sub\n- Item One".into(),
                                        }),
                                    ),
                                    ui_node(
                                        "meter",
                                        pb::ui_node::Kind::Meter(pb::MeterNode {
                                            value: 0.65,
                                            peak: 0.8,
                                            label: "CPU".into(),
                                            tone: pb::SemanticTone::ToneAccent as i32,
                                        }),
                                    ),
                                    ui_node(
                                        "pad",
                                        pb::ui_node::Kind::Padded(Box::new(pb::PaddedNode {
                                            content: Some(Box::new(text_node(
                                                "padded_txt",
                                                "Padded",
                                            ))),
                                        })),
                                    ),
                                    ui_node(
                                        "border",
                                        pb::ui_node::Kind::Border(Box::new(pb::BorderNode {
                                            top: Some(Box::new(text_node("b_top", "TopSlot"))),
                                            center: Some(Box::new(text_node(
                                                "b_ctr",
                                                "CenterSlot",
                                            ))),
                                            ..Default::default()
                                        })),
                                    ),
                                    ui_node(
                                        "split",
                                        pb::ui_node::Kind::Split(Box::new(pb::SplitNode {
                                            orientation: pb::Orientation::Horizontal as i32,
                                            offset: 0.5,
                                            leading: Some(Box::new(text_node("sp_l", "LeftPane"))),
                                            trailing: Some(Box::new(text_node(
                                                "sp_r",
                                                "RightPane",
                                            ))),
                                        })),
                                    ),
                                    ui_node(
                                        "tabs",
                                        pb::ui_node::Kind::Tabs(pb::TabsNode {
                                            selected_id: "t1".into(),
                                            tabs: vec![
                                                pb::TabItem {
                                                    id: "t1".into(),
                                                    title: "Tab Alpha".into(),
                                                    icon: String::new(),
                                                    content: Some(text_node(
                                                        "t1_body",
                                                        "Alpha Content",
                                                    )),
                                                },
                                                pb::TabItem {
                                                    id: "t2".into(),
                                                    title: "Tab Beta".into(),
                                                    icon: String::new(),
                                                    content: Some(text_node(
                                                        "t2_body",
                                                        "Beta Content",
                                                    )),
                                                },
                                            ],
                                        }),
                                    ),
                                    ui_node(
                                        "empty",
                                        pb::ui_node::Kind::EmptyState(pb::EmptyStateNode {
                                            title: "Nothing Here".into(),
                                            subtitle: "Try adding something".into(),
                                            icon_name: String::new(),
                                            action_id: "add".into(),
                                            action_label: "Add Item".into(),
                                        }),
                                    ),
                                    ui_node(
                                        "img_fallback",
                                        pb::ui_node::Kind::Image(pb::ImageNode {
                                            icon_name: "music".into(),
                                            width: 32.0,
                                            height: 32.0,
                                            ..Default::default()
                                        }),
                                    ),
                                    ui_node(
                                        "vlist",
                                        pb::ui_node::Kind::VirtualList(pb::VirtualListNode {
                                            min_height: 60.0,
                                            rows: vec![
                                                pb::VirtualListRow {
                                                    key: "k1".into(),
                                                    content: Some(text_node("vr1", "Row One")),
                                                },
                                                pb::VirtualListRow {
                                                    key: "k2".into(),
                                                    content: Some(text_node("vr2", "Row Two")),
                                                },
                                            ],
                                        }),
                                    ),
                                ],
                            }),
                        ))),
                    })),
                ))),
            })),
        )),
    };

    rec.apply_snapshot(snapshot);
    assert!(rec.has_node("t1_body"));
    assert!(rec.has_node("vr1"));

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        rec.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Showcase Card");
    harness.assert_contains_text("Heading");
    harness.assert_contains_text("Item One");
    harness.assert_contains_text("CPU");
    harness.assert_contains_text("Padded");
    harness.assert_contains_text("TopSlot");
    harness.assert_contains_text("CenterSlot");
    harness.assert_contains_text("LeftPane");
    harness.assert_contains_text("RightPane");
    harness.assert_contains_text("Tab Alpha");
    harness.assert_contains_text("Alpha Content");
    harness.assert_contains_text("Nothing Here");
    harness.assert_contains_text("Add Item");
    harness.assert_contains_text("Row One");
}

#[test]
fn plugins_tab_handles_events_and_empty_state() {
    let tmp = tempfile::tempdir().expect("tempdir");
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mgr = attach_manager_for_tempdir(&session, tmp.path());

    let mut view = PluginsTabView::new(Arc::clone(&session));
    assert!(!view.has_untrusted_plugins());
    view.handle_event(&UiEvent::PluginStatusChanged);
    view.open_browse_curated();

    let mut harness = TestUiHarness::default();
    // Use an offline mock fetcher so opening Browse Plugins never hits GitHub in tests
    view = view.with_curated_fetcher(Arc::new(|| Ok(Vec::new())));
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("No plugins discovered yet.");
    harness.assert_contains_text("Plugin Runtime & Security Model");
    assert!(view.is_browse_curated_open());
    harness.assert_not_contains_text("Windows user permissions");

    let _ = mgr.close();
}
