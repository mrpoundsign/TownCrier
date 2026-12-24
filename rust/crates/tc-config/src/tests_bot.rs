//! Tests ported from Go `pkg/config/bot_deck_export_test.go` and `bot_var_refactor_test.go`.
//!
//! Go `Test*` checklist (8/8):
//! - [x] `TestLoadMigratesBotDeckExportsOnce`
//! - [x] `TestRefactorBotVariableUsages_GlobalAndSession`
//! - [x] `TestRefactorBotVariableUsages_RetypeClearsIncompatibleMode`
//! - [x] `TestRefactorActionVariableUsages`
//! - [x] `TestRefactorBotVariableUsages_DeckVisualAndPreserveInternalParams`
//! - [x] `TestRefactorAndCloneBotRepeatCount`
//! - [x] `TestNormalizeCommentColor`
//! - [x] `TestSensitiveVariableHelpersAndClone`

use crate::*;
use std::collections::BTreeMap;

#[test]
fn test_load_migrates_bot_deck_exports_once() {
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");

    let raw_json = r##"{
  "version": 2,
  "bot": {
    "enabled": true,
    "actions": [
      {
        "id": "act-default-visual",
        "name": "Default Visual Action",
        "enabled": true,
        "deck_visual": {
          "title": "MIC",
          "icon": "mic"
        }
      },
      {
        "id": "act-self-step",
        "name": "Self Visual Step",
        "enabled": true,
        "sub_actions": [
          {
            "id": "sa-self",
            "kind": "deck_visual",
            "enabled": true,
            "deck_visual": {
              "title": "SELF"
            }
          }
        ]
      },
      {
        "id": "act-targeted-id",
        "name": "Targeted By ID",
        "enabled": true
      },
      {
        "id": "act-targeted-name",
        "name": "Targeted By Name",
        "enabled": true
      },
      {
        "id": "act-caller",
        "name": "Caller Action",
        "enabled": true,
        "sub_actions": [
          {
            "id": "sa-branch",
            "kind": "if_else",
            "enabled": true,
            "then_sub_actions": [
              {
                "id": "sa-target-id",
                "kind": "deck_visual",
                "enabled": true,
                "target_action_id": "act-targeted-id",
                "deck_visual": {
                  "subtitle": "LIVE"
                }
              }
            ],
            "else_sub_actions": [
              {
                "id": "sa-target-name",
                "kind": "deck_visual",
                "enabled": true,
                "target_action_id": "targeted by name",
                "deck_visual": {
                  "color": "#22C55E"
                }
              }
            ]
          }
        ]
      },
      {
        "id": "act-library",
        "name": "Internal Helper",
        "enabled": true,
        "sub_actions": [
          {
            "id": "sa-lib",
            "kind": "set_var",
            "enabled": true,
            "key": "helper",
            "value": "1"
          }
        ]
      }
    ]
  }
}"##;
    std::fs::write(&cfg_path, raw_json).unwrap();

    let mut loaded = load(&cfg_path).unwrap();
    assert!(loaded.bot.deck_export_migrated);

    let by_id: BTreeMap<_, _> = loaded
        .bot
        .actions
        .iter()
        .map(|a| (a.id.as_str(), a.expose_to_deck))
        .collect();

    for id in [
        "act-default-visual",
        "act-self-step",
        "act-targeted-id",
        "act-targeted-name",
    ] {
        assert_eq!(
            by_id.get(id),
            Some(&true),
            "expected {id} expose_to_deck = true"
        );
    }
    for id in ["act-caller", "act-library"] {
        assert_eq!(
            by_id.get(id),
            Some(&false),
            "expected {id} expose_to_deck = false"
        );
    }

    // Explicitly uncheck a visual action and verify reloading preserves false.
    for a in &mut loaded.bot.actions {
        if a.id == "act-default-visual" {
            a.expose_to_deck = false;
        }
    }
    save(&cfg_path, &loaded).unwrap();

    let reloaded = load(&cfg_path).unwrap();
    for a in &reloaded.bot.actions {
        if a.id == "act-default-visual" {
            assert!(!a.expose_to_deck);
        }
    }
}

#[test]
fn test_refactor_bot_variable_usages_global_and_session() {
    let mut cfg = BotAutomationConfig {
        enabled: true,
        actions: vec![
            BotActionDef {
                id: "act-1".into(),
                name: "Shoutout Flow".into(),
                enabled: true,
                sub_actions: vec![
                    BotSubActionDef {
                        id: "sa-1".into(),
                        kind: "set_var".into(),
                        enabled: true,
                        scope: "global_persistent".into(),
                        key: "foo".into(),
                        var_kind: "list".into(),
                        value_mode: "list_add_unique".into(),
                        value: "%user% (%global.foo.count%)".into(),
                        ..Default::default()
                    },
                    BotSubActionDef {
                        id: "sa-2".into(),
                        kind: "if_else".into(),
                        enabled: true,
                        lhs: "%global.foo%".into(),
                        operator: "list_contains".into(),
                        rhs: "%user%".into(),
                        then_sub_actions: vec![BotSubActionDef {
                            id: "sa-2a".into(),
                            kind: "send_chat".into(),
                            enabled: true,
                            text: "50% off! List: %global.foo.join%, first=%global.foo[0]%, rand=%global.foo.random%, len=%global.foo.length% (unrelated: %global.foobar%)".into(),
                            ..Default::default()
                        }],
                        else_sub_actions: vec![BotSubActionDef {
                            id: "sa-2b".into(),
                            kind: "foreach".into(),
                            enabled: true,
                            list_source: "%global.foo%".into(),
                            target_action_id: "act-2".into(),
                            ..Default::default()
                        }],
                        ..Default::default()
                    },
                    BotSubActionDef {
                        id: "sa-3".into(),
                        kind: "inc_var".into(),
                        enabled: true,
                        scope: "session".into(),
                        key: "deaths".into(),
                        delta: 1.0,
                        ..Default::default()
                    },
                    BotSubActionDef {
                        id: "sa-4".into(),
                        kind: "http_request".into(),
                        enabled: true,
                        url: "https://example.com?d=%session.deaths%".into(),
                        headers: BTreeMap::from([("X-Deaths".into(), "%session.deaths%".into())]),
                        save_var: "deaths".into(),
                        ..Default::default()
                    },
                    BotSubActionDef {
                        id: "sa-5".into(),
                        kind: "obs".into(),
                        enabled: true,
                        obs_scene: "%global.foo[1]%".into(),
                        ..Default::default()
                    },
                ],
                ..Default::default()
            },
            BotActionDef {
                id: "act-2".into(),
                name: "Unrelated Action".into(),
                enabled: true,
                sub_actions: vec![BotSubActionDef {
                    id: "sa-u1".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "Keeping %global.foobar% and %session.other%".into(),
                    ..Default::default()
                }],
                ..Default::default()
            },
        ],
        ..Default::default()
    };

    let stats =
        refactor_bot_variable_usages(&mut cfg, "global", "foo", "session", "shoutouts", "list");
    assert_eq!(stats.actions_updated, 1);
    assert_eq!(stats.references_updated, 9);

    let sa1 = &cfg.actions[0].sub_actions[0];
    assert_eq!(sa1.scope, "session");
    assert_eq!(sa1.key, "shoutouts");
    assert_eq!(sa1.value, "%user% (%session.shoutouts.count%)");

    let sa2 = &cfg.actions[0].sub_actions[1];
    assert_eq!(sa2.lhs, "%session.shoutouts%");
    assert_eq!(
        sa2.then_sub_actions[0].text,
        "50% off! List: %session.shoutouts.join%, first=%session.shoutouts[0]%, rand=%session.shoutouts.random%, len=%session.shoutouts.length% (unrelated: %global.foobar%)"
    );
    assert_eq!(sa2.else_sub_actions[0].list_source, "%session.shoutouts%");
    assert_eq!(
        cfg.actions[0].sub_actions[4].obs_scene,
        "%session.shoutouts[1]%"
    );
    assert_eq!(
        cfg.actions[1].sub_actions[0].text,
        "Keeping %global.foobar% and %session.other%"
    );

    let stats2 =
        refactor_bot_variable_usages(&mut cfg, "session", "deaths", "session", "ripCount", "int");
    assert_eq!(stats2.actions_updated, 1);
    assert_eq!(stats2.references_updated, 4);
    assert_eq!(cfg.actions[0].sub_actions[2].key, "ripCount");
    assert_eq!(
        cfg.actions[0].sub_actions[3].url,
        "https://example.com?d=%session.ripCount%"
    );
    assert_eq!(
        cfg.actions[0].sub_actions[3]
            .headers
            .get("X-Deaths")
            .map(String::as_str),
        Some("%session.ripCount%")
    );
    assert_eq!(cfg.actions[0].sub_actions[3].save_var, "ripCount");
}

#[test]
fn test_refactor_bot_variable_usages_retype_clears_incompatible_mode() {
    let mut cfg = BotAutomationConfig {
        actions: vec![BotActionDef {
            id: "act-1".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "sa-1".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "global_persistent".into(),
                key: "items".into(),
                var_kind: "list".into(),
                value_mode: "list_add_unique".into(),
                value: "Alice".into(),
                ..Default::default()
            }],
            ..Default::default()
        }],
        ..Default::default()
    };

    let stats =
        refactor_bot_variable_usages(&mut cfg, "global", "items", "global", "items", "string");
    assert_eq!(stats.actions_updated, 1);
    assert_eq!(stats.references_updated, 1);
    assert_eq!(cfg.actions[0].sub_actions[0].var_kind, "string");
    assert_eq!(cfg.actions[0].sub_actions[0].value_mode, "");
}

#[test]
fn test_refactor_action_variable_usages() {
    let mut act = BotActionDef {
        id: "act-local".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "sa-1".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "action".into(),
                key: "tmp".into(),
                var_kind: "string".into(),
                value: "hello".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sa-2".into(),
                kind: "if_else".into(),
                enabled: true,
                lhs: "%action.tmp%".into(),
                operator: "neq".into(),
                rhs: String::new(),
                then_sub_actions: vec![BotSubActionDef {
                    id: "sa-2a".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    text: "a=%action.tmp% l=%local.tmp% g=%global.tmp%".into(),
                    ..Default::default()
                }],
                ..Default::default()
            },
        ],
        ..Default::default()
    };

    let n = refactor_action_variable_usages(&mut act, "tmp", "greeting", "string");
    assert_eq!(n, 4);
    assert_eq!(act.sub_actions[0].key, "greeting");
    assert_eq!(act.sub_actions[1].lhs, "%action.greeting%");
    assert_eq!(
        act.sub_actions[1].then_sub_actions[0].text,
        "a=%action.greeting% l=%local.greeting% g=%global.tmp%"
    );
}

#[test]
fn test_refactor_bot_variable_usages_deck_visual_and_preserve_internal_params() {
    let mut cfg = BotAutomationConfig {
        actions: vec![BotActionDef {
            id: "act-mic".into(),
            name: "Toggle Mic".into(),
            enabled: true,
            deck_visual: Some(BotDeckVisualDef {
                title: "MIC".into(),
                subtitle: "LIVE".into(),
                color: "#22C55E".into(),
                icon: "mic".into(),
                ..Default::default()
            }),
            sub_actions: vec![
                BotSubActionDef {
                    id: "sa-1".into(),
                    kind: "deck_visual".into(),
                    enabled: true,
                    target_action_id: "act-mic".into(),
                    deck_visual: Some(BotDeckVisualDef {
                        title: "%session.micTitle%".into(),
                        subtitle: "STATE:%session.micTitle%".into(),
                        color: "%session.micColor%".into(),
                        background_color: "%session.micBg%".into(),
                        ..Default::default()
                    }),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "sa-2".into(),
                    kind: "plugin_action".into(),
                    enabled: true,
                    plugin_uuid: "p1".into(),
                    plugin_action_id: "a1".into(),
                    params: BTreeMap::from([
                        ("__tc_script_ref".into(), "%session.micTitle%".into()),
                        ("mode".into(), "%session.micTitle%".into()),
                    ]),
                    ..Default::default()
                },
            ],
            ..Default::default()
        }],
        ..Default::default()
    };

    let mut cloned = cfg.clone();
    cloned.actions[0].deck_visual.as_mut().unwrap().color = "#EF4444".into();
    assert_eq!(
        cfg.actions[0].deck_visual.as_ref().unwrap().color,
        "#22C55E"
    );

    let stats = refactor_bot_variable_usages(
        &mut cfg, "session", "micTitle", "global", "micLabel", "string",
    );
    assert_eq!(stats.actions_updated, 1);
    assert_eq!(stats.references_updated, 3);
    let dv = cfg.actions[0].sub_actions[0].deck_visual.as_ref().unwrap();
    assert_eq!(dv.title, "%global.micLabel%");
    assert_eq!(dv.subtitle, "STATE:%global.micLabel%");
    assert_eq!(dv.color, "%session.micColor%");
    assert_eq!(
        cfg.actions[0].sub_actions[1]
            .params
            .get("__tc_script_ref")
            .map(String::as_str),
        Some("%session.micTitle%")
    );
    assert_eq!(
        cfg.actions[0].sub_actions[1]
            .params
            .get("mode")
            .map(String::as_str),
        Some("%global.micLabel%")
    );
}

#[test]
fn test_refactor_and_clone_bot_repeat_count() {
    let mut cfg = BotAutomationConfig {
        enabled: true,
        actions: vec![BotActionDef {
            id: "act-1".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "sa-rep".into(),
                kind: "repeat".into(),
                enabled: true,
                repeat_count: "%global.beeps%".into(),
                target_action_id: "act-beep".into(),
                delay_ms: 250,
                stop_on_break: true,
                ..Default::default()
            }],
            ..Default::default()
        }],
        ..Default::default()
    };

    let mut cloned = cfg.clone();
    cloned.actions[0].sub_actions[0].repeat_count = "9".into();
    assert_eq!(cfg.actions[0].sub_actions[0].repeat_count, "%global.beeps%");

    let stats =
        refactor_bot_variable_usages(&mut cfg, "global", "beeps", "session", "beepCount", "int");
    assert_eq!(stats.actions_updated, 1);
    assert_eq!(stats.references_updated, 1);
    assert_eq!(
        cfg.actions[0].sub_actions[0].repeat_count,
        "%session.beepCount%"
    );
}

#[test]
fn test_normalize_comment_color() {
    let cases = [
        ("#0080FF", "#0080ff"),
        (" 0080ff ", "#0080ff"),
        ("#08F", "#0088ff"),
        ("#FF0080FF", "#0080ff"),
        ("80112233", "#112233"),
        ("", ""),
        ("not-a-color", ""),
        ("#12345", ""),
    ];
    for (input, want) in cases {
        assert_eq!(normalize_comment_color(input), want, "input={input:?}");
    }
}

#[test]
fn test_sensitive_variable_helpers_and_clone() {
    let cfg = BotAutomationConfig {
        variables: vec![
            BotVariableDef {
                name: "apiKey".into(),
                group: String::new(),
                scope: "global".into(),
                kind: "string".into(),
                default_value: "sec-1".into(),
                sensitive: true,
            },
            BotVariableDef {
                name: "sessTok".into(),
                group: String::new(),
                scope: "session".into(),
                kind: "string".into(),
                default_value: "tok-2".into(),
                sensitive: true,
            },
            BotVariableDef {
                name: "publicVar".into(),
                group: String::new(),
                scope: "global".into(),
                kind: "string".into(),
                default_value: "hello".into(),
                sensitive: false,
            },
        ],
        actions: vec![BotActionDef {
            id: "act-1".into(),
            name: "Act".into(),
            variables: vec![
                BotVariableDef {
                    name: "localSec".into(),
                    group: String::new(),
                    scope: "action".into(),
                    kind: "string".into(),
                    default_value: "loc".into(),
                    sensitive: true,
                },
                BotVariableDef {
                    name: "localPub".into(),
                    group: String::new(),
                    scope: "action".into(),
                    kind: "string".into(),
                    default_value: "pub".into(),
                    sensitive: false,
                },
            ],
            ..Default::default()
        }],
        ..Default::default()
    };

    assert!(cfg.is_variable_sensitive("global", "apiKey"));
    assert!(cfg.is_variable_sensitive("global_persistent", "APIKEY"));
    assert!(cfg.is_variable_sensitive("session", "sesstok"));
    assert!(cfg.is_variable_sensitive("global_ephemeral", "sessTok"));
    assert!(!cfg.is_variable_sensitive("global", "publicVar"));
    assert!(!cfg.is_variable_sensitive("user_persistent", "apiKey"));

    assert!(cfg.actions[0].is_action_variable_sensitive("LOCALSEC"));
    assert!(!cfg.actions[0].is_action_variable_sensitive("localPub"));
    assert!(!cfg.actions[0].is_action_variable_sensitive("missing"));

    let mut cloned = cfg.clone();
    cloned.variables[0].sensitive = false;
    assert!(cfg.variables[0].sensitive);
    assert!(cloned.actions[0].variables[0].sensitive);
}
