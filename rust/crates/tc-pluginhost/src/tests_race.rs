//! Ported from Go `internal/pluginhost/race_test.go`.

use std::collections::BTreeMap;
use std::sync::Arc;
use std::thread;

use serde_json::Value;
use tc_chat::Event;
use tc_config::Config;
use tc_proto::plugin::v1 as pb;
use tc_secrets::MemoryStore as SecretMemoryStore;

use crate::manager::Manager;
use crate::types::{CancelToken, HostCallbacks, Options, PluginUiUpdate};

#[test]
fn manager_concurrent_access_subscriptions_kv_and_close_race() {
    let mut cfg = Config::default();
    cfg.plugins.enabled = true;
    let base = tempfile::tempdir().unwrap();

    let mgr = Manager::new(Options {
        base_dir: base.path().to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            get_config: Some(Arc::new(move || cfg.clone())),
            ..Default::default()
        },
        ..Default::default()
    });
    mgr.start().unwrap();

    let mut handles = Vec::new();

    {
        let m = Arc::clone(&mgr);
        handles.push(thread::spawn(move || {
            for _ in 0..25 {
                let _ = m.plugins();
                let _ = m.has_running_overlay_widgets();
                let _ = m.plugin_logs("com.example.missing");
                let _ =
                    m.get_overlay_asset(&CancelToken::new(), "com.example.missing", "index.html");
            }
        }));
    }
    {
        let m = Arc::clone(&mgr);
        handles.push(thread::spawn(move || {
            for _ in 0..20 {
                let s = m.subscribe_status_change(Arc::new(|| {}));
                let u = m.subscribe_ui_update(Arc::new(|_| {}));
                m.notify_status_change();
                m.notify_ui_update(PluginUiUpdate {
                    plugin_uuid: "com.example.missing".into(),
                    view_id: "main".into(),
                    snapshot: None,
                    patch: None,
                });
                m.unsubscribe_ui_update(u);
                m.unsubscribe_status_change(s);
            }
        }));
    }
    {
        let m = Arc::clone(&mgr);
        handles.push(thread::spawn(move || {
            for i in 0..25 {
                m.dispatch_stream_event(&Event {
                    id: format!("ev-{i}"),
                    platform: "twitch".into(),
                    user_name: "alice".into(),
                    text: "hi".into(),
                    ..Default::default()
                });
                m.dispatch_tts_lifecycle(pb::TtsSpeechLifecycleEvent {
                    id: format!("tts-{i}"),
                    text: "hi".into(),
                    platform: "twitch".into(),
                    finished: i % 2 == 1,
                    ..Default::default()
                });
            }
        }));
    }
    {
        let m = Arc::clone(&mgr);
        handles.push(thread::spawn(move || {
            for i in 0..25 {
                let key = format!("k-{}", i % 5);
                let _ = m
                    .kv_store
                    .set("com.example.race", &key, format!("v-{i}").as_bytes());
                let _ = m.kv_store.get("com.example.race", &key);
                let _ = m.kv_store.list("com.example.race", "k-", 10);
            }
        }));
    }
    {
        let m = Arc::clone(&mgr);
        handles.push(thread::spawn(move || {
            let mut vals = BTreeMap::new();
            vals.insert("k".into(), Value::String("v".into()));
            for _ in 0..10 {
                let _ = m.notify_overlay_style_changed(
                    &CancelToken::new(),
                    "com.example.missing",
                    "w1",
                    &vals,
                    "",
                    false,
                );
                let _ = m.reload();
            }
        }));
    }

    for h in handles {
        h.join().unwrap();
    }
    mgr.close().unwrap();
}
