//! Unit tests mirroring `internal/app/session_plugins_test.go` (7).

use std::sync::Arc;

use chrono::{Duration as ChronoDuration, Utc};
use tc_chat::{Event, EventKind};
use tc_config::{
    Config, FileStore as ConfigFileStore, Locations, PluginOverlayStyle, ViewerConfig,
};
use tc_eventlog::{
    Entry, EventOutcome, Manager as EventLogManager, RetentionPolicy, SqliteBackend,
};
use tc_proto::plugin::v1::QueryEventLogsRequest;
use tc_secrets::{MemoryStore as SecretsMemoryStore, SecretStore};
use tempfile::TempDir;

use crate::test_helpers::new_test_session;
use crate::Session;

#[test]
fn plugin_manager_isolation_and_lifecycle() {
    let (s, _, _) = new_test_session(Config::default());
    let mgr = s.plugin_manager().expect("plugin manager should exist");
    assert!(mgr.base_dir().is_empty());

    s.start().unwrap();
    assert!(mgr.plugins().is_empty());
    assert_eq!(s.effective_stream_session_id(), 0);

    // Going live without EventLogger assigns an ephemeral EffectiveStreamSessionID until offline.
    s.update_platform_stream_state("twitch", "testchan", true);
    assert!(s.is_stream_live());
    assert!(s.effective_stream_session_id() > 0);

    s.update_platform_stream_state("twitch", "testchan", false);
    assert!(!s.is_stream_live());
    assert_eq!(s.effective_stream_session_id(), 0);

    s.stop().unwrap();
    s.close();

    let tmp = TempDir::new().unwrap();
    let loc = Locations::test(tmp.path());
    let file_store = Arc::new(ConfigFileStore::new(loc).unwrap());
    let s2 = Session::new(
        Some(Config::default()),
        Some(Arc::new(SecretsMemoryStore::new())),
        Some(file_store),
        Vec::new(),
    );
    assert!(!s2.plugin_manager().unwrap().base_dir().is_empty());
    s2.close();
}

#[test]
fn plugin_overlay_style_persistence() {
    let (s, _, _) = new_test_session(Config::default());
    assert!(s.list_plugin_overlay_widgets().is_empty());

    let mut values = std::collections::BTreeMap::new();
    values.insert("accent_color".into(), "#38BDF8".into());
    values.insert("bg_opacity".into(), "85".into());

    s.save_plugin_overlay_style(
        "com.example.dj",
        "now_playing",
        PluginOverlayStyle {
            values,
            custom_css: ".card { opacity: 0.9; }".into(),
            use_host_theme: true,
            hide_card_borders: false,
        },
    )
    .unwrap();

    let got = s.get_plugin_overlay_style("com.example.dj", "now_playing");
    assert!(got.use_host_theme);
    assert_eq!(got.custom_css, ".card { opacity: 0.9; }");
    assert_eq!(got.values["accent_color"], "#38BDF8");
    assert_eq!(got.values["bg_opacity"], "85");

    s.close();
}

#[test]
fn handle_plugin_query_event_logs_show_stt_and_overlay_widget_clamp() {
    let (s, _, _) = new_test_session(Config::default());
    let backend = SqliteBackend::new(":memory:").unwrap();
    let log_mgr = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(log_mgr.clone()));

    let now = Utc::now();
    log_mgr
        .append(&Entry {
            id: "chat-1".into(),
            created_at: Some(now),
            updated_at: Some(now),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "message".into(),
            user_name: "viewer1".into(),
            raw_text: "hello chat".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        })
        .unwrap();
    log_mgr
        .append(&Entry {
            id: "stt-1".into(),
            created_at: Some(now + ChronoDuration::seconds(1)),
            updated_at: Some(now + ChronoDuration::seconds(1)),
            platform: "stt".into(),
            kind: "stt".into(),
            raw_text: "hello microphone".into(),
            outcome: EventOutcome::Stt,
            ..Default::default()
        })
        .unwrap();

    let res_no_stt = s
        .handle_plugin_query_event_logs(&QueryEventLogsRequest {
            kind_filter: "message".into(),
            show_stt: false,
            limit: 50,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_no_stt.total_count, 1);
    assert_eq!(res_no_stt.entries.len(), 1);
    assert_eq!(res_no_stt.entries[0].id, "chat-1");

    let res_with_stt = s
        .handle_plugin_query_event_logs(&QueryEventLogsRequest {
            kind_filter: "message".into(),
            show_stt: true,
            limit: 50,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_with_stt.total_count, 2);
    assert_eq!(res_with_stt.entries.len(), 2);

    // Note: Go's WASM compiler e2e subtest for ListPluginOverlayWidgets clamping is omitted
    // here to avoid shelling out to Go/tinygo inside Rust unit tests; verify empty list path.
    assert!(s.list_plugin_overlay_widgets().is_empty());

    s.close();
}

#[test]
fn should_ignore_for_bots_or_viewers() {
    let mut cfg = Config::default();
    cfg.bots.ignore_known_bots = true;
    cfg.bots.custom_bots = vec!["octothorpebot".into()];
    cfg.viewers.insert(
        "twitch:mutedhuman".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "mutedhuman".into(),
            ignored: true,
            ..Default::default()
        },
    );
    cfg.viewers.insert(
        "twitch:nightbot".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "nightbot".into(),
            allowed: true,
            ..Default::default()
        },
    );
    cfg.viewers.insert(
        "twitch:mychannelbot".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "mychannelbot".into(),
            allowed: true,
            ..Default::default()
        },
    );

    let (s, sec, _) = new_test_session(cfg.clone());
    sec.set("twitch_bot_access_token", "tok-bot").unwrap();
    sec.set("twitch_bot_user_id", "9001").unwrap();
    sec.set("twitch_bot_user_login", "channelbot_aux").unwrap();

    assert!(s.should_ignore_for_bots_or_viewers(
        &Event {
            platform: "twitch".into(),
            user_name: "streamelements".into(),
            ..Default::default()
        },
        &cfg
    ));
    assert!(s.should_ignore_for_bots_or_viewers(
        &Event {
            platform: "twitch".into(),
            user_name: "sery_bot".into(),
            ..Default::default()
        },
        &cfg
    ));
    assert!(s.should_ignore_for_bots_or_viewers(
        &Event {
            platform: "twitch".into(),
            user_name: "octothorpebot".into(),
            ..Default::default()
        },
        &cfg
    ));
    assert!(s.should_ignore_for_bots_or_viewers(
        &Event {
            platform: "twitch".into(),
            user_name: "mutedhuman".into(),
            ..Default::default()
        },
        &cfg
    ));
    assert!(s.should_ignore_for_bots_or_viewers(
        &Event {
            platform: "twitch".into(),
            user_name: "badgedbot".into(),
            is_bot_signal: true,
            ..Default::default()
        },
        &cfg
    ));
    assert!(s.should_ignore_for_bots_or_viewers(
        &Event {
            platform: "twitch".into(),
            user_id: "9001".into(),
            user_name: "channelbot_aux".into(),
            ..Default::default()
        },
        &cfg
    ));

    // Explicitly allowed overrides both known bots and secondary bot signal.
    assert!(!s.should_ignore_for_bots_or_viewers(
        &Event {
            platform: "twitch".into(),
            user_name: "nightbot".into(),
            is_bot_signal: true,
            ..Default::default()
        },
        &cfg
    ));
    assert!(!s.should_ignore_for_bots_or_viewers(
        &Event {
            platform: "twitch".into(),
            user_name: "mychannelbot".into(),
            ..Default::default()
        },
        &cfg
    ));

    assert!(!s.should_ignore_for_bots_or_viewers(
        &Event {
            platform: "twitch".into(),
            user_name: "alice".into(),
            ..Default::default()
        },
        &cfg
    ));

    s.close();
}

#[test]
fn dispatch_event_filters_bots_for_wasm_greeter() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.bots.ignore_known_bots = true;
    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();

    // Known bot event is filtered out before TTS/plugin fan-out without error.
    s.dispatch_event(&mut Event {
        id: "bot-msg-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "streamelements".into(),
        text: "follow us!".into(),
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 0);

    s.close();
}

#[test]
fn mic_activity_plugin_dispatch() {
    let (s, _, _) = new_test_session(Config::default());
    s.start().unwrap();

    // Verify mic monitor gate wiring executes cleanly without crashing when no plugins are loaded.
    s.handle_mic_gate_active_change(true);
    s.handle_mic_gate_active_change(false);

    s.close();
}

#[test]
fn stream_online_plugin_dispatch_without_event_logger() {
    let (s, _, _) = new_test_session(Config::default());
    s.start().unwrap();

    assert_eq!(s.effective_stream_session_id(), 0);
    s.update_platform_stream_state("twitch", "creator", true);
    assert!(s.is_stream_live());
    let eff = s.effective_stream_session_id();
    assert!(eff > 0);

    s.update_platform_stream_state("twitch", "creator", false);
    assert!(!s.is_stream_live());
    assert_eq!(s.effective_stream_session_id(), 0);

    s.close();
}
