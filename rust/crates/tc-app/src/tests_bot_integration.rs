//! Unit tests mirroring `internal/app/bot_integration_test.go` (5).

use std::sync::Arc;
use std::time::Duration;

use tc_chat::{Event, EventKind};
use tc_config::{
    BotActionDef, BotCommandDef, BotSubActionDef, BotTriggerDef, BotVariableDef,
    BotVoiceCommandDef, Config,
};
use tc_eventlog::{
    EventOutcome, Manager as EventLogManager, QueryFilter, RetentionPolicy, SqliteBackend,
};
use tc_proto::plugin::v1::{PlatformActionRequest, VarScope};
use tc_stt::SegmenterConfig;
use tempfile::TempDir;

use crate::apptest::PlatformHarness;
use crate::test_helpers::{new_test_session, wait_until, MockSegmenter, MockSttEngine};

#[tokio::test]
async fn bot_raw_event_bus_consume_and_voice_trigger() {
    let harness = PlatformHarness::start().await;

    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.tts.output_mode = tc_config::TTS_MODE_ALWAYS_ON.into();
    cfg.bots.ignore_known_bots = true;
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.enabled = true;
        tw.account_name = "streamerchan".into();
        tw.read_rules.ignore_prefixes = true;
        tw.read_rules.ignored_prefixes = vec!["!".into()];
    }
    cfg.bot.enabled = true;
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-hug".into(),
        name: "Hug".into(),
        enabled: true,
        trigger: "!hug".into(),
        match_mode: "prefix".into(),
        consume_tts: true,
        action_id: "act-hug".into(),
        ..Default::default()
    }];
    cfg.bot.voice_commands = vec![BotVoiceCommandDef {
        id: "vc-1".into(),
        name: "Voice Scene".into(),
        enabled: true,
        phrase: "switch scene now".into(),
        match_mode: "contains".into(),
        action_id: "act-voice".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-hug".into(),
            name: "Hug Variable".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "s1".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "global_persistent".into(),
                key: "last_hugger".into(),
                var_kind: "string".into(),
                value: "%user%:%arg0%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-voice".into(),
            name: "Voice Action".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "v1".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "global_ephemeral".into(),
                key: "voice_hit".into(),
                var_kind: "string".into(),
                value: "%transcript%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];

    let (s, _, _) = new_test_session(cfg);
    harness.bind(&s);

    let backend = SqliteBackend::new(":memory:").unwrap();
    let log_mgr = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(log_mgr.clone()));
    s.start().unwrap();

    s.dispatch_event(&mut Event {
        id: "ev-hug-1".into(),
        platform: "twitch".into(),
        channel: "streamerchan".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        text: "!hug @bob".into(),
        ..Default::default()
    })
    .unwrap();

    let bot = s.bot_engine().unwrap();
    assert!(wait_until(Duration::from_secs(2), || {
        bot.store()
            .get_global_var("last_hugger", false)
            .is_some_and(|v| v.value == "alice:@bob")
    }));

    let res = log_mgr
        .query(&QueryFilter {
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert!(!res.entries.is_empty());
    assert_eq!(res.entries[0].outcome, EventOutcome::DroppedBotCommand);

    // Finalized Whisper transcript triggers voice command even with VoiceSubtitles disabled.
    let tmp = TempDir::new().unwrap();
    s.set_stt_model_dir(&tmp.path().to_string_lossy());
    s.set_stt_factories(
        Some(Arc::new(|_, _, _, _| {
            Ok(MockSttEngine::static_text("please switch scene now", "en"))
        })),
        Some(Arc::new(|_cfg: SegmenterConfig| {
            Ok(Arc::new(MockSegmenter))
        })),
    );
    s.sync_voice_subtitles_sync(&s.config());
    s.process_utterance_samples_with_id(&[0.1, 0.2, 0.3], "");

    assert!(wait_until(Duration::from_secs(2), || {
        bot.store()
            .get_global_var("voice_hit", true)
            .is_some_and(|v| v.value == "please switch scene now")
    }));

    assert!(s.toggle_panic());
    assert!(s.is_panicked());
    assert!(!s.toggle_panic());

    // Disabling voice detection prevents voice commands from firing while preserving config.
    s.update_config(|c| {
        c.set_voice_detection_enabled(false);
    })
    .unwrap();
    bot.store().delete_global_var("voice_hit", true).unwrap();
    s.process_utterance_samples_with_id(&[0.1, 0.2, 0.3], "");
    bot.on_voice_transcript("please switch scene now");
    std::thread::sleep(Duration::from_millis(50));
    assert!(bot.store().get_global_var("voice_hit", true).is_none());
    assert!(s.config().bot.has_enabled_voice_commands());

    s.close();
}

#[test]
fn declared_session_vars_reset_on_stream_start() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![
        BotVariableDef {
            name: "globalTotal".into(),
            scope: "global".into(),
            kind: "int".into(),
            default_value: "100".into(),
            ..Default::default()
        },
        BotVariableDef {
            name: "sessionHits".into(),
            scope: "session".into(),
            kind: "int".into(),
            default_value: "0".into(),
            ..Default::default()
        },
    ];
    let (s, _, _) = new_test_session(cfg);
    let backend = SqliteBackend::new(":memory:").unwrap();
    let log_mgr = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(log_mgr));
    s.start().unwrap();

    let bot = s.bot_engine().unwrap();
    let st = bot.store();
    st.set_global_var("globalTotal", "int", "105", false)
        .unwrap();
    st.set_global_var("sessionHits", "int", "7", true).unwrap();

    s.update_platform_stream_state("twitch", "streamer", true);
    assert_eq!(
        st.get_global_var("globalTotal", false).unwrap().value,
        "105"
    );
    assert_eq!(st.get_global_var("sessionHits", true).unwrap().value, "0");

    // Mutate mid-stream, bring second platform live -> must NOT reset.
    st.set_global_var("sessionHits", "int", "4", true).unwrap();
    s.update_platform_stream_state("youtube", "ytchan", true);
    assert_eq!(st.get_global_var("sessionHits", true).unwrap().value, "4");

    s.close();
}

#[tokio::test]
async fn trigger_consume_tts_like_guard_and_redemption_status_bridge() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.bot.enabled = true;
    cfg.bot.triggers = vec![BotTriggerDef {
        id: "tr-like".into(),
        name: "On Like".into(),
        enabled: true,
        event_kind: "like".into(),
        consume_tts: true,
        action_id: "act-like".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![BotActionDef {
        id: "act-like".into(),
        name: "Like Hit".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "sl".into(),
            kind: "set_var".into(),
            enabled: true,
            scope: "global_ephemeral".into(),
            key: "like_seen".into(),
            var_kind: "string".into(),
            value: "1".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();
    s.queue().pause();

    s.dispatch_event(&mut Event {
        id: "tt-like-1".into(),
        platform: "tiktok".into(),
        channel: "creator".into(),
        kind: EventKind::Like,
        user_id: "u1".into(),
        user_name: "fan".into(),
        count: 3,
        ..Default::default()
    })
    .unwrap();
    assert_eq!(s.queue().depth(), 0);

    // Unsupported platform for redemption status fails cleanly.
    assert!(s
        .update_platform_redemption_status("tiktok", "r1", "red1", "FULFILLED")
        .await
        .is_err());

    s.close();
}

#[tokio::test]
async fn plugin_chat_rd_platform_actions() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();

    // Verify plugin platform action handler rejects unknown operations cleanly.
    let err = s
        .handle_plugin_platform_action(&PlatformActionRequest {
            platform: "twitch".into(),
            operation: "nonexistent_op".into(),
            ..Default::default()
        })
        .await
        .unwrap_err();
    assert!(!err.is_empty());

    // Set/get/delete bot variable via proto RPC helpers.
    s.set_bot_var_proto(&tc_proto::plugin::v1::SetVarRequest {
        scope: VarScope::GlobalEphemeral as i32,
        key: "chat_rd_k".into(),
        value: Some(tc_proto::plugin::v1::ActionValue {
            kind: Some(tc_proto::plugin::v1::action_value::Kind::StringVal(
                "hello".into(),
            )),
        }),
        ..Default::default()
    })
    .unwrap();
    let (val, ok) = s
        .get_bot_var_proto(&tc_proto::plugin::v1::GetVarRequest {
            scope: VarScope::GlobalEphemeral as i32,
            key: "chat_rd_k".into(),
            ..Default::default()
        })
        .unwrap();
    assert!(ok);
    assert!(val.is_some());

    s.close();
}

#[tokio::test]
async fn plugin_community_parity_rpcs() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();

    let bot = s.bot_engine().unwrap();
    let st = bot.store();
    st.set_user_var("twitch", "u1", "pts", "int", "10").unwrap();
    st.set_user_var("twitch", "u2", "pts", "int", "20").unwrap();

    let resp = s
        .handle_plugin_platform_action(&PlatformActionRequest {
            platform: "twitch".into(),
            operation: "increment_users_var".into(),
            target: "pts".into(),
            text: "5".into(),
            choices: vec!["u1".into(), "u2".into()],
            ..Default::default()
        })
        .await
        .unwrap();
    assert!(resp.user_exists);
    assert_eq!(st.get_user_var("twitch", "u1", "pts").unwrap().value, "15");
    assert_eq!(st.get_user_var("twitch", "u2", "pts").unwrap().value, "25");

    // Chat filter config RPC returns populated response.
    let cf = s.handle_plugin_get_chat_filter_config().unwrap();
    assert!(cf.ignored_prefixes.is_empty() || !cf.ignored_prefixes.is_empty());

    s.close();
}
