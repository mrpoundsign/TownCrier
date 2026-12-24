//! Unit tests mirroring `internal/app/session_platform_actions_test.go` (1).

use std::collections::HashMap;
use std::time::Duration;

use tc_config::{BotActionDef, BotDeckVisualDef, BotSubActionDef, Config};

use crate::test_helpers::{new_test_session, wait_until};

#[test]
fn list_external_actions_filters_expose_to_deck_and_preserves_run() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-exported".into(),
            name: "Switch Scene".into(),
            group: "OBS".into(),
            enabled: true,
            expose_to_deck: true,
            deck_visual: Some(BotDeckVisualDef {
                title: "OBS CAM".into(),
                color: "#22C55E".into(),
                ..Default::default()
            }),
            sub_actions: vec![BotSubActionDef {
                id: "sa-exp".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "global_ephemeral".into(),
                key: "exp_ran".into(),
                var_kind: "string".into(),
                value: "yes".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-hidden".into(),
            name: "Helper Function".into(),
            group: "Library".into(),
            enabled: true,
            expose_to_deck: false,
            sub_actions: vec![BotSubActionDef {
                id: "sa-hid".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "global_ephemeral".into(),
                key: "hid_ran".into(),
                var_kind: "string".into(),
                value: "yes".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];

    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();

    let cat = s.list_external_actions();
    assert_eq!(cat.bot_actions.len(), 1);
    assert_eq!(cat.bot_actions[0].id, "act-exported");
    assert_eq!(cat.bot_actions[0].name, "Switch Scene");
    assert_eq!(cat.bot_actions[0].group, "OBS");
    assert_eq!(cat.bot_actions[0].default_title, "OBS CAM");
    assert_eq!(cat.bot_actions[0].default_color, "#22C55E");

    // Hidden/library actions are omitted from catalog, but direct execution still works.
    s.run_external_bot_action("act-hidden", HashMap::new(), true)
        .unwrap();
    let bot = s.bot_engine().unwrap();
    assert!(wait_until(Duration::from_secs(2), || {
        bot.store()
            .get_global_var("hid_ran", true)
            .is_some_and(|v| v.value == "yes")
    }));

    s.close();
}
