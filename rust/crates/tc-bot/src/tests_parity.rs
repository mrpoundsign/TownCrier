use std::collections::{BTreeMap, HashMap};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::body::Bytes;
use axum::extract::{Path, State};
use axum::http::header::CONTENT_TYPE;
use axum::routing::{get, post};
use axum::Router;
use parking_lot::{Mutex, RwLock};
use serde_json::{json, Map, Value};
use tc_chat::{Event, EventKind};
use tc_config::{
    default_config, BotActionDef, BotCSharpScriptDef, BotCommandDef, BotDeckVisualDef, BotQueueDef,
    BotSubActionDef, BotTimerDef, BotTriggerDef, BotVariableDef, BotVoiceCommandDef, Config,
};
use tc_proto::plugin::v1::{ActionArgs, ActionValue};
use tokio::net::TcpListener;
use tokio::sync::Notify;

use crate::engine::{
    BotControlRequest, Engine, HostBridge, PlatformActionRequest, PlatformActionResult,
};
use crate::error::BotError;
use crate::store::Store;
use crate::subactions::MAX_WHILE_ITERATIONS;
use crate::tests_obs_mock::MockObsServer;
use crate::trace::{StepStatus, SENSITIVE_VALUE_MASK};

async fn wait_until<F: Fn() -> bool>(cond: F) {
    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    loop {
        if cond() {
            return;
        }
        assert!(tokio::time::Instant::now() < deadline, "timed out waiting");
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
}

fn new_speak_engine(cfg: Arc<RwLock<Config>>) -> (Engine, Arc<Mutex<Vec<String>>>) {
    let st = Store::open(":memory:").unwrap();
    let spoken = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&spoken);
    let c_cb = Arc::clone(&cfg);
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || c_cb.read().clone())),
            speak_tts: Some(Arc::new(move |text, _v, _sp, _pr, _u| {
                s_cb.lock().push(text);
                Ok(())
            })),
            ..Default::default()
        },
    );
    (eng, spoken)
}

#[tokio::test]
async fn inline_repeat_and_for_each_with_nested_var_restore() {
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-nested".into(),
        name: "Nested Inline Loops".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "fe-1".into(),
            kind: "foreach".into(),
            mode: "inline".into(),
            enabled: true,
            list_source: "alpha,beta".into(),
            item_var: "word".into(),
            sub_actions: vec![
                BotSubActionDef {
                    id: "spk-before".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "outer-before:%word%:%loopIndex%/%loopIteration%/%loopCount%".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "rep-inner".into(),
                    kind: "repeat".into(),
                    mode: "inline".into(),
                    enabled: true,
                    repeat_count: "2".into(),
                    sub_actions: vec![BotSubActionDef {
                        id: "spk-inner".into(),
                        kind: "speak_tts".into(),
                        enabled: true,
                        text: "inner:%word%:%loopIndex%/%loopIteration%/%loopCount%".into(),
                        ..Default::default()
                    }],
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "spk-after".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "outer-after:%word%:%loopIndex%/%loopIteration%/%loopCount%".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        }],
        ..Default::default()
    }];
    let (eng, spoken) = new_speak_engine(Arc::new(RwLock::new(cfg)));
    let res = eng
        .test_action_by_id("act-nested", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(
        *spoken.lock(),
        vec![
            "outer-before:alpha:0/1/2",
            "inner:alpha:0/1/2",
            "inner:alpha:1/2/2",
            "outer-after:alpha:0/1/2",
            "outer-before:beta:1/2/2",
            "inner:beta:0/1/2",
            "inner:beta:1/2/2",
            "outer-after:beta:1/2/2",
        ]
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn loop_break_and_continue_modes() {
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-break-continue".into(),
            name: "Break and Continue".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "rep-1".into(),
                    kind: "repeat".into(),
                    mode: "inline".into(),
                    enabled: true,
                    repeat_count: "5".into(),
                    sub_actions: vec![
                        BotSubActionDef {
                            id: "if-skip-2".into(),
                            kind: "if_else".into(),
                            enabled: true,
                            lhs: "%loopIteration%".into(),
                            operator: "eq".into(),
                            rhs: "2".into(),
                            then_sub_actions: vec![BotSubActionDef {
                                id: "cont-1".into(),
                                kind: "break".into(),
                                mode: "continue".into(),
                                enabled: true,
                                ..Default::default()
                            }],
                            ..Default::default()
                        },
                        BotSubActionDef {
                            id: "if-stop-4".into(),
                            kind: "if_else".into(),
                            enabled: true,
                            lhs: "%loopIteration%".into(),
                            operator: "eq".into(),
                            rhs: "4".into(),
                            then_sub_actions: vec![BotSubActionDef {
                                id: "brk-loop".into(),
                                kind: "break".into(),
                                mode: "loop".into(),
                                enabled: true,
                                ..Default::default()
                            }],
                            ..Default::default()
                        },
                        BotSubActionDef {
                            id: "spk-iter".into(),
                            kind: "speak_tts".into(),
                            enabled: true,
                            text: "iter:%loopIteration%".into(),
                            ..Default::default()
                        },
                    ],
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "spk-done".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "after-loop".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-stop-action".into(),
            name: "Stop Action Inside Loop".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "rep-stop".into(),
                    kind: "repeat".into(),
                    mode: "inline".into(),
                    enabled: true,
                    repeat_count: "3".into(),
                    sub_actions: vec![
                        BotSubActionDef {
                            id: "spk-1".into(),
                            kind: "speak_tts".into(),
                            enabled: true,
                            text: "step:%loopIteration%".into(),
                            ..Default::default()
                        },
                        BotSubActionDef {
                            id: "brk-act".into(),
                            kind: "break".into(),
                            mode: "action".into(),
                            enabled: true,
                            ..Default::default()
                        },
                    ],
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "spk-never".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "unreachable".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-while-continue".into(),
            name: "While Continue and Break".into(),
            enabled: true,
            variables: vec![BotVariableDef {
                name: "i".into(),
                group: String::new(),
                scope: "action".into(),
                kind: "int".into(),
                default_value: "0".into(),
                sensitive: false,
            }],
            sub_actions: vec![BotSubActionDef {
                id: "wh-1".into(),
                kind: "while".into(),
                enabled: true,
                lhs: "%action.i%".into(),
                operator: "lt".into(),
                rhs: "4".into(),
                sub_actions: vec![
                    BotSubActionDef {
                        id: "inc-i".into(),
                        kind: "inc_var".into(),
                        scope: "action".into(),
                        key: "i".into(),
                        delta: 1.0,
                        enabled: true,
                        ..Default::default()
                    },
                    BotSubActionDef {
                        id: "if-eq-2".into(),
                        kind: "if_else".into(),
                        enabled: true,
                        lhs: "%action.i%".into(),
                        operator: "eq".into(),
                        rhs: "2".into(),
                        then_sub_actions: vec![BotSubActionDef {
                            id: "wh-cont".into(),
                            kind: "break".into(),
                            mode: "continue".into(),
                            enabled: true,
                            ..Default::default()
                        }],
                        ..Default::default()
                    },
                    BotSubActionDef {
                        id: "spk-w".into(),
                        kind: "speak_tts".into(),
                        enabled: true,
                        text: "w:%action.i%".into(),
                        ..Default::default()
                    },
                ],
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    let (eng, spoken) = new_speak_engine(Arc::new(RwLock::new(cfg)));

    let r1 = eng
        .test_action_by_id("act-break-continue", HashMap::new())
        .await
        .unwrap();
    assert_eq!(r1.status, "completed");
    assert_eq!(*spoken.lock(), vec!["iter:1", "iter:3", "after-loop"]);
    spoken.lock().clear();

    let r2 = eng
        .test_action_by_id("act-stop-action", HashMap::new())
        .await
        .unwrap();
    assert_eq!(r2.status, "stopped");
    assert_eq!(*spoken.lock(), vec!["step:1"]);
    spoken.lock().clear();

    let r3 = eng
        .test_action_by_id("act-while-continue", HashMap::new())
        .await
        .unwrap();
    assert_eq!(r3.status, "completed");
    assert_eq!(*spoken.lock(), vec!["w:1", "w:3", "w:4"]);
    eng.close().await.unwrap();
}

#[tokio::test]
async fn legacy_target_action_repeat_and_out_of_loop_warnings() {
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-target".into(),
            name: "Target Beep".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "s1".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "beep-%loopIteration%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-legacy-repeat".into(),
            name: "Legacy Repeat".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "rep-legacy".into(),
                kind: "repeat".into(),
                enabled: true,
                repeat_count: "2".into(),
                target_action_id: "act-target".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-out-of-loop".into(),
            name: "Out Of Loop Warnings".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "c1".into(),
                    kind: "break".into(),
                    mode: "continue".into(),
                    enabled: true,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "spk-mid".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "still-ran".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "b1".into(),
                    kind: "break".into(),
                    mode: "loop".into(),
                    enabled: true,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "spk-end".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "halted".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];
    let (eng, spoken) = new_speak_engine(Arc::new(RwLock::new(cfg)));

    let r1 = eng
        .test_action_by_id("act-legacy-repeat", HashMap::new())
        .await
        .unwrap();
    assert_eq!(r1.status, "completed");
    assert_eq!(*spoken.lock(), vec!["beep-1", "beep-2"]);
    spoken.lock().clear();

    let r2 = eng
        .test_action_by_id("act-out-of-loop", HashMap::new())
        .await
        .unwrap();
    assert_eq!(r2.status, "stopped");
    assert_eq!(*spoken.lock(), vec!["still-ran"]);
    let saw_cont = r2.steps.iter().any(|s| {
        s.status == StepStatus::Warning
            && s.detail.to_lowercase().contains("not inside a loop")
            && s.summary.contains("Continue")
    });
    let saw_brk = r2.steps.iter().any(|s| {
        s.status == StepStatus::Warning
            && s.detail.to_lowercase().contains("not inside a loop")
            && s.summary.contains("Break Loop")
    });
    assert!(saw_cont && saw_brk);
    eng.close().await.unwrap();
}

#[tokio::test]
async fn while_condition_uses_initialized_counters_and_ambiguous_legacy_target_wins() {
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-while-counter".into(),
            name: "While Counter Condition".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "wh-idx".into(),
                kind: "while".into(),
                enabled: true,
                lhs: "%loopIndex%".into(),
                operator: "lt".into(),
                rhs: "3".into(),
                sub_actions: vec![BotSubActionDef {
                    id: "spk-idx".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "idx:%loopIndex%:%loopIteration%".into(),
                    ..Default::default()
                }],
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-target".into(),
            name: "Target Action".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "t1".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "target-%loopIteration%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-legacy-with-stale-body".into(),
            name: "Legacy Target With Stale Body".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "rep-ambig".into(),
                kind: "repeat".into(),
                enabled: true,
                repeat_count: "2".into(),
                target_action_id: "act-target".into(),
                sub_actions: vec![BotSubActionDef {
                    id: "stale".into(),
                    kind: "speak_tts".into(),
                    enabled: true,
                    text: "stale-body".into(),
                    ..Default::default()
                }],
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    assert!(!cfg.bot.actions[2].sub_actions[0].is_inline_loop());

    let (eng, spoken) = new_speak_engine(Arc::new(RwLock::new(cfg)));
    let mut input = HashMap::new();
    input.insert("loopIndex".into(), "99".into());
    input.insert("loopIteration".into(), "100".into());
    let res = eng
        .test_action_by_id("act-while-counter", input)
        .await
        .unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(*spoken.lock(), vec!["idx:0:1", "idx:1:2", "idx:2:3"]);
    assert_eq!(
        res.final_args.get("loopIndex").map(String::as_str),
        Some("99")
    );
    assert_eq!(
        res.final_args.get("loopIteration").map(String::as_str),
        Some("100")
    );
    spoken.lock().clear();

    let r2 = eng
        .test_action_by_id("act-legacy-with-stale-body", HashMap::new())
        .await
        .unwrap();
    assert_eq!(r2.status, "completed");
    assert_eq!(*spoken.lock(), vec!["target-1", "target-2"]);
    eng.close().await.unwrap();
}

#[tokio::test]
async fn for_each_rejects_reserved_loop_counter_item_var() {
    let mut base = default_config();
    base.bot.enabled = true;
    let cfg = Arc::new(RwLock::new(base));
    let (eng, spoken) = new_speak_engine(Arc::clone(&cfg));

    for item_var in ["loopIndex", "loopIteration", "loopCount", "LOOPINDEX"] {
        for mode in ["inline", "action"] {
            cfg.write().bot.actions = vec![
                BotActionDef {
                    id: "act-target".into(),
                    name: "Target".into(),
                    enabled: true,
                    sub_actions: vec![BotSubActionDef {
                        id: "t-spk".into(),
                        kind: "speak_tts".into(),
                        enabled: true,
                        text: format!("%{item_var}%"),
                        ..Default::default()
                    }],
                    ..Default::default()
                },
                BotActionDef {
                    id: "act-loop".into(),
                    name: "Loop".into(),
                    enabled: true,
                    sub_actions: vec![BotSubActionDef {
                        id: "fe-1".into(),
                        kind: "foreach".into(),
                        mode: mode.into(),
                        enabled: true,
                        list_source: "alpha,beta".into(),
                        item_var: item_var.into(),
                        target_action_id: "act-target".into(),
                        sub_actions: vec![BotSubActionDef {
                            id: "i-spk".into(),
                            kind: "speak_tts".into(),
                            enabled: true,
                            text: format!("%{item_var}%"),
                            ..Default::default()
                        }],
                        ..Default::default()
                    }],
                    ..Default::default()
                },
            ];
            spoken.lock().clear();
            let res = eng
                .test_action_by_id("act-loop", HashMap::new())
                .await
                .unwrap();
            assert_eq!(res.status, "completed");
            assert!(spoken.lock().is_empty());
            assert!(res.steps.iter().any(|s| {
                s.status == StepStatus::Warning
                    && s.detail.to_lowercase().contains("reserved loop counter")
            }));
        }
    }

    cfg.write().bot.actions = vec![BotActionDef {
        id: "act-loop".into(),
        name: "Loop".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "fe-ok".into(),
            kind: "foreach".into(),
            mode: "inline".into(),
            enabled: true,
            list_source: "alpha,beta".into(),
            item_var: "item".into(),
            sub_actions: vec![BotSubActionDef {
                id: "i-spk".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "%item%".into(),
                ..Default::default()
            }],
            ..Default::default()
        }],
        ..Default::default()
    }];
    let res = eng
        .test_action_by_id("act-loop", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(*spoken.lock(), vec!["alpha", "beta"]);
    eng.close().await.unwrap();
}

#[tokio::test]
async fn overlay_visibility_sub_action_and_template() {
    let st = Store::open(":memory:").unwrap();
    let vis = Arc::new(Mutex::new(HashMap::from([
        ("tts".to_string(), true),
        ("chat".to_string(), false),
        ("plugin:com.ex.dj:track".to_string(), true),
    ])));

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-toggle-tts".into(),
            name: "Toggle Now Speaking".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![
                BotSubActionDef {
                    id: "s1".into(),
                    kind: "overlay_visibility".into(),
                    enabled: true,
                    target: "%targetObj%".into(),
                    mode: "%targetMode%".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "s2".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "session".into(),
                    key: "last_vis".into(),
                    var_kind: "string".into(),
                    value: "%overlayObjectVisible%|%overlay.visible(tts)%|%overlay.visible:chat%"
                        .into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-branch".into(),
            name: "Branch On Overlay Visibility".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "b1".into(),
                kind: "if_else".into(),
                enabled: true,
                lhs: "%overlay.visible(plugin:com.ex.dj:track)%".into(),
                operator: "eq".into(),
                rhs: "true".into(),
                then_sub_actions: vec![BotSubActionDef {
                    id: "t1".into(),
                    kind: "overlay_visibility".into(),
                    enabled: true,
                    target: "plugin:com.ex.dj:track".into(),
                    mode: "hide".into(),
                    ..Default::default()
                }],
                else_sub_actions: vec![BotSubActionDef {
                    id: "e1".into(),
                    kind: "overlay_visibility".into(),
                    enabled: true,
                    target: "plugin:com.ex.dj:track".into(),
                    mode: "show".into(),
                    ..Default::default()
                }],
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-errors".into(),
            name: "Error Cases".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![
                BotSubActionDef {
                    id: "err1".into(),
                    kind: "overlay_visibility".into(),
                    enabled: true,
                    target: String::new(),
                    mode: "toggle".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "err2".into(),
                    kind: "overlay_visibility".into(),
                    enabled: true,
                    target: "tts".into(),
                    mode: "spin".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "err3".into(),
                    kind: "overlay_visibility".into(),
                    enabled: true,
                    target: "unknown".into(),
                    mode: "show".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];

    let v1 = Arc::clone(&vis);
    let v2 = Arc::clone(&vis);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            is_overlay_object_visible: Some(Arc::new(move |target| v1.lock().get(target).copied())),
            set_overlay_object_visible: Some(Arc::new(move |target, mode| {
                let mut map = v2.lock();
                let Some(cur) = map.get(target).copied() else {
                    return Err(BotError::Bridge("unknown overlay object".into()));
                };
                let next = match mode {
                    "show" | "enable" => true,
                    "hide" | "disable" => false,
                    _ => !cur,
                };
                map.insert(target.to_string(), next);
                Ok(next)
            })),
            ..Default::default()
        },
    );

    let mut in1 = HashMap::new();
    in1.insert("targetObj".into(), "tts".into());
    in1.insert("targetMode".into(), "toggle".into());
    let r1 = eng.test_action_by_id("act-toggle-tts", in1).await.unwrap();
    assert_eq!(r1.steps[0].status, StepStatus::Ok);
    assert!(r1.steps[0].detail.contains("visible=false"));
    assert_eq!(
        st.get_global_var("last_vis", true).unwrap().value,
        "false|false|false"
    );

    let mut in2 = HashMap::new();
    in2.insert("targetObj".into(), "tts".into());
    in2.insert("targetMode".into(), String::new());
    let r2 = eng.test_action_by_id("act-toggle-tts", in2).await.unwrap();
    assert_eq!(r2.steps[0].status, StepStatus::Ok);
    assert_eq!(
        st.get_global_var("last_vis", true).unwrap().value,
        "true|true|false"
    );

    eng.test_action_by_id("act-branch", HashMap::new())
        .await
        .unwrap();
    assert!(!vis.lock()["plugin:com.ex.dj:track"]);
    eng.test_action_by_id("act-branch", HashMap::new())
        .await
        .unwrap();
    assert!(vis.lock()["plugin:com.ex.dj:track"]);

    let err_res = eng
        .test_action_by_id("act-errors", HashMap::new())
        .await
        .unwrap();
    assert_eq!(err_res.steps.len(), 3);
    for s in &err_res.steps {
        assert_eq!(s.status, StepStatus::Error);
    }
    eng.close().await.unwrap();
}

#[tokio::test]
async fn phase4_file_io_bot_control_random_group_comment_and_csharp_save_var() {
    let st = Store::open(":memory:").unwrap();
    let dir = tempfile::tempdir().unwrap();
    let quotes_file = dir.path().join("quotes.txt");
    std::fs::write(&quotes_file, b"alpha\nbeta\ngamma\n").unwrap();
    let out_file = dir.path().join("sub").join("out.txt");

    let logged = Arc::new(Mutex::new(Vec::<String>::new()));
    let bc_reqs = Arc::new(Mutex::new(Vec::<BotControlRequest>::new()));

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.csharp_scripts = vec![BotCSharpScriptDef {
        id: "cs-bool".into(),
        name: "BoolCheck".into(),
        code: "public class CPHInline { public bool Check() => false; }".into(),
        ..Default::default()
    }];
    let mut cs_params = BTreeMap::new();
    cs_params.insert("script_id".into(), "cs-bool".into());
    cs_params.insert("method".into(), "Check".into());
    cs_params.insert("save_result_var".into(), "checkOk".into());

    cfg.bot.actions = vec![BotActionDef {
        id: "act-p4-rt".into(),
        name: "Phase 4 Runtime".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "s-cmt".into(),
                kind: "comment".into(),
                enabled: true,
                text: "Trace only %user%".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-log".into(),
                kind: "comment".into(),
                enabled: true,
                operation: "log".into(),
                text: "Hello %user%".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-f1".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "read_random_line".into(),
                file_path: quotes_file.to_string_lossy().into_owned(),
                save_var: "picked".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-f2".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "read_line".into(),
                file_path: quotes_file.to_string_lossy().into_owned(),
                value: "1".into(),
                save_var: "secondLine".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-f3".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "write_line".into(),
                file_path: out_file.to_string_lossy().into_owned(),
                text: "first".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-f4".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "append_line".into(),
                file_path: out_file.to_string_lossy().into_owned(),
                text: "second".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-f5".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "read_lines".into(),
                file_path: out_file.to_string_lossy().into_owned(),
                save_var: "allOut".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-bc1".into(),
                kind: "bot_control".into(),
                enabled: true,
                operation: "add_user_to_group".into(),
                target: "VIPs".into(),
                platform: "twitch".into(),
                key: "alice".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-bc2".into(),
                kind: "bot_control".into(),
                enabled: true,
                operation: "set_action_enabled".into(),
                target: "Other".into(),
                mode: "disable".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-bc3".into(),
                kind: "bot_control".into(),
                enabled: true,
                operation: "pause_queue".into(),
                target: "default".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-bc4".into(),
                kind: "bot_control".into(),
                enabled: true,
                operation: "resume_queue".into(),
                target: "default".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-rg".into(),
                kind: "random_group".into(),
                enabled: true,
                sub_actions: vec![
                    BotSubActionDef {
                        id: "rg-off".into(),
                        kind: "set_var".into(),
                        enabled: false,
                        weight: 100.0,
                        scope: "arg".into(),
                        key: "rgPicked".into(),
                        value: "disabled".into(),
                        ..Default::default()
                    },
                    BotSubActionDef {
                        id: "rg-on".into(),
                        kind: "set_var".into(),
                        enabled: true,
                        weight: 5.0,
                        scope: "arg".into(),
                        key: "rgPicked".into(),
                        value: "chosen".into(),
                        ..Default::default()
                    },
                ],
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-cs".into(),
                kind: "plugin_action".into(),
                enabled: true,
                plugin_uuid: "com.mrpoundsign.towncrier.sbcompat".into(),
                plugin_action_id: "run_csharp_method".into(),
                params: cs_params,
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-after".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "ranAfter".into(),
                value: "yes".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];
    let cfg_lock = Arc::new(RwLock::new(cfg));
    let c_cb = Arc::clone(&cfg_lock);
    let l_cb = Arc::clone(&logged);
    let bc_cb = Arc::clone(&bc_reqs);

    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || c_cb.read().clone())),
            log: Some(Arc::new(move |msg| l_cb.lock().push(msg))),
            bot_control: Some(Arc::new(move |req| {
                bc_cb.lock().push(req);
                Ok(true)
            })),
            run_plugin_action: Some(Arc::new(|_, _, _| {
                Box::pin(async {
                    Ok((
                        false,
                        Some(ActionArgs {
                            args: HashMap::new(),
                        }),
                    ))
                })
            })),
            ..Default::default()
        },
    );

    let mut input = HashMap::new();
    input.insert("user".into(), "Alice".into());
    let res = eng
        .test_action_by_id("act-p4-rt", input.clone())
        .await
        .unwrap();

    let picked = res.final_args.get("picked").unwrap().as_str();
    assert!(["alpha", "beta", "gamma"].contains(&picked));
    assert_eq!(
        res.final_args.get("lineCount").map(String::as_str),
        Some("3")
    );
    assert_eq!(
        res.final_args.get("secondLine").map(String::as_str),
        Some("beta")
    );
    assert_eq!(
        res.final_args.get("allOut").map(String::as_str),
        Some("firstsecond")
    );
    assert_eq!(std::fs::read_to_string(&out_file).unwrap(), "firstsecond\n");
    assert_eq!(
        res.final_args.get("rgPicked").map(String::as_str),
        Some("chosen")
    );
    assert_eq!(
        res.final_args.get("checkOk").map(String::as_str),
        Some("false")
    );
    assert_eq!(
        res.final_args.get("ranAfter").map(String::as_str),
        Some("yes")
    );
    assert!(st.is_user_in_group_by_name("VIPs", "twitch", "alice"));
    assert_eq!(
        *bc_reqs.lock(),
        vec![BotControlRequest {
            operation: "set_action_enabled".into(),
            target: "Other".into(),
            mode: "disable".into(),
        }]
    );
    assert!(!logged.lock().is_empty());

    let cmt = res
        .steps
        .iter()
        .find(|s| s.kind == "comment" && s.summary == "Comment")
        .unwrap();
    assert_eq!(cmt.detail, "Trace only %user%");
    let log_step = res
        .steps
        .iter()
        .find(|s| s.kind == "comment" && s.summary == "Log Message")
        .unwrap();
    assert_eq!(log_step.detail, "Hello Alice");

    logged.lock().clear();
    cfg_lock.write().bot.actions.push(BotActionDef {
        id: "act-cmt-live".into(),
        name: "Live Comment".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "c1".into(),
            kind: "comment".into(),
            enabled: true,
            text: "Live note $math(1+1)$ %user%".into(),
            ..Default::default()
        }],
        ..Default::default()
    });
    eng.run_action_by_id("act-cmt-live", Some(input), true)
        .await
        .unwrap();
    assert!(logged.lock().is_empty());
    eng.close().await.unwrap();
}

#[tokio::test]
async fn execute_multi_platform_actions_and_variables() {
    let st = Store::open(":memory:").unwrap();
    let recorded = Arc::new(Mutex::new(Vec::<PlatformActionRequest>::new()));
    let r_cb = Arc::clone(&recorded);
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            platform_action: Some(Arc::new(move |req| {
                r_cb.lock().push(req.clone());
                Box::pin(async move {
                    match req.operation.as_str() {
                        "lookup_user" => Ok(PlatformActionResult {
                            user_exists: Some(true),
                            resolved_id: "9901".into(),
                            resolved_user: req.target,
                            resolved_display: "FriendChan".into(),
                            stream_title: "Cozy Builds".into(),
                            category: "Science & Technology".into(),
                            ..Default::default()
                        }),
                        "toggle_reward" => Ok(PlatformActionResult {
                            resolved_title: "Hydrate".into(),
                            ..Default::default()
                        }),
                        "raid" => Ok(PlatformActionResult {
                            resolved_id: "777".into(),
                            resolved_user: req.target,
                            ..Default::default()
                        }),
                        _ => Ok(PlatformActionResult::default()),
                    }
                })
            })),
            ..Default::default()
        },
    );

    let steps = vec![
        BotSubActionDef {
            id: "t-mod".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "twitch".into(),
            operation: "chat_mode".into(),
            mode: "slow_on".into(),
            duration_seconds: 15,
            send_as: "bot".into(),
            ..Default::default()
        },
        BotSubActionDef {
            id: "t-shield".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "twitch".into(),
            operation: "shield_mode".into(),
            mode: "on".into(),
            send_as: "broadcaster".into(),
            ..Default::default()
        },
        BotSubActionDef {
            id: "t-comm".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "twitch".into(),
            operation: "commercial".into(),
            duration_seconds: 90,
            ..Default::default()
        },
        BotSubActionDef {
            id: "t-raid".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "twitch".into(),
            operation: "raid".into(),
            mode: "start".into(),
            target: "friendchan".into(),
            ..Default::default()
        },
        BotSubActionDef {
            id: "t-clr".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "twitch".into(),
            operation: "clear_chat".into(),
            send_as: "bot".into(),
            ..Default::default()
        },
        BotSubActionDef {
            id: "t-rew".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "twitch".into(),
            operation: "toggle_reward".into(),
            reward_id: "Hydrate".into(),
            mode: "pause".into(),
            ..Default::default()
        },
        BotSubActionDef {
            id: "y-bc".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "youtube".into(),
            operation: "update_broadcast".into(),
            text: "Stream %user%".into(),
            reason: "Hello YouTube".into(),
            ..Default::default()
        },
        BotSubActionDef {
            id: "y-ad".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "youtube".into(),
            operation: "ad_break".into(),
            duration_seconds: 30,
            ..Default::default()
        },
        BotSubActionDef {
            id: "k-look".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "kick".into(),
            operation: "lookup_user".into(),
            target: "friendkick".into(),
            ..Default::default()
        },
        BotSubActionDef {
            id: "k-chan".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "kick".into(),
            operation: "update_channel_info".into(),
            text: "Kick Title".into(),
            channel_category: "Software".into(),
            channel_tags: vec!["go".into()],
            ..Default::default()
        },
        BotSubActionDef {
            id: "k-rew".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "kick".into(),
            operation: "toggle_reward".into(),
            reward_id: "Hydrate".into(),
            mode: "enable".into(),
            ..Default::default()
        },
        BotSubActionDef {
            id: "k-ad".into(),
            kind: "platform_action".into(),
            enabled: true,
            platform: "kick".into(),
            operation: "ad_break".into(),
            duration_seconds: 90,
            ..Default::default()
        },
    ];
    let step_count = steps.len();
    cfg.bot.actions = vec![BotActionDef {
        id: "act-multi-pa".into(),
        name: "Multi".into(),
        enabled: true,
        sub_actions: steps,
        ..Default::default()
    }];
    let cfg2 = cfg.clone();
    let st2 = Store::open(":memory:").unwrap();
    let rec2 = Arc::new(Mutex::new(Vec::<PlatformActionRequest>::new()));
    let r2_cb = Arc::clone(&rec2);
    let eng2 = Engine::new(
        st2,
        HostBridge {
            get_config: Some(Arc::new(move || cfg2.clone())),
            platform_action: Some(Arc::new(move |req| {
                r2_cb.lock().push(req.clone());
                Box::pin(async move {
                    match req.operation.as_str() {
                        "lookup_user" => Ok(PlatformActionResult {
                            user_exists: Some(true),
                            resolved_id: "9901".into(),
                            resolved_user: req.target,
                            resolved_display: "FriendChan".into(),
                            stream_title: "Cozy Builds".into(),
                            category: "Science & Technology".into(),
                            ..Default::default()
                        }),
                        "toggle_reward" => Ok(PlatformActionResult {
                            resolved_title: "Hydrate".into(),
                            ..Default::default()
                        }),
                        "raid" => Ok(PlatformActionResult {
                            resolved_id: "777".into(),
                            resolved_user: req.target,
                            ..Default::default()
                        }),
                        _ => Ok(PlatformActionResult::default()),
                    }
                })
            })),
            ..Default::default()
        },
    );

    let mut input = HashMap::new();
    input.insert("user".into(), "alice".into());
    let res = eng2.test_action_by_id("act-multi-pa", input).await.unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(
        res.final_args.get("lookupExists").map(String::as_str),
        Some("true")
    );
    assert_eq!(
        res.final_args.get("lookupUser").map(String::as_str),
        Some("friendkick")
    );
    assert_eq!(
        res.final_args.get("lookupDisplayName").map(String::as_str),
        Some("FriendChan")
    );
    assert_eq!(
        res.final_args.get("lookupUserId").map(String::as_str),
        Some("9901")
    );
    assert_eq!(
        res.final_args.get("lookupStreamTitle").map(String::as_str),
        Some("Cozy Builds")
    );
    assert_eq!(
        res.final_args.get("lookupCategory").map(String::as_str),
        Some("Science & Technology")
    );
    assert_eq!(
        res.final_args.get("shoutoutUserId").map(String::as_str),
        Some("777")
    );

    {
        let recs = rec2.lock();
        assert_eq!(recs.len(), step_count);
        assert_eq!(recs[0].platform, "twitch");
        assert_eq!(recs[0].operation, "chat_mode");
        assert_eq!(recs[0].duration, 15);
        assert_eq!(recs[6].platform, "youtube");
        assert_eq!(recs[6].text, "Stream alice");
        assert_eq!(recs[6].description, "Hello YouTube");
        assert_eq!(recs[8].platform, "kick");
        assert_eq!(recs[8].operation, "lookup_user");
    }
    let _ = recorded;
    eng.close().await.unwrap();
    eng2.close().await.unwrap();
}

#[tokio::test]
async fn engine_concurrent_actions_vars_sync_and_close_race() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.queues = vec![BotQueueDef {
        id: "q-race".into(),
        name: "RaceQueue".into(),
        blocking: true,
        max_pending: 64,
    }];
    cfg.bot.variables = vec![BotVariableDef {
        name: "hits".into(),
        group: String::new(),
        kind: "int".into(),
        scope: "session".into(),
        default_value: "0".into(),
        sensitive: false,
    }];
    cfg.bot.actions = vec![BotActionDef {
        id: "act-race".into(),
        name: "Race Action".into(),
        enabled: true,
        queue_id: "q-race".into(),
        sub_actions: vec![BotSubActionDef {
            id: "sa-inc".into(),
            kind: "inc_var".into(),
            enabled: true,
            scope: "global_ephemeral".into(),
            key: "hits".into(),
            delta: 1.0,
            ..Default::default()
        }],
        ..Default::default()
    }];
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-race".into(),
        name: "Race Cmd".into(),
        enabled: true,
        trigger: "!race".into(),
        action_id: "act-race".into(),
        ..Default::default()
    }];
    let cfg = Arc::new(RwLock::new(cfg));
    let c_cb = Arc::clone(&cfg);
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || c_cb.read().clone())),
            ..Default::default()
        },
    );
    eng.start();

    let e1 = eng.clone();
    let t1 = tokio::spawn(async move {
        for i in 0..20 {
            let mut a = HashMap::new();
            a.insert("iter".into(), i.to_string());
            let _ = e1.run_action_by_id("act-race", Some(a), false).await;
        }
    });
    let e2 = eng.clone();
    let t2 = tokio::spawn(async move {
        for _ in 0..15 {
            let mut a = HashMap::new();
            a.insert("user".into(), "tester".into());
            let _ = e2.test_action_by_id("act-race", a).await;
        }
    });
    let e3 = eng.clone();
    let t3 = tokio::spawn(async move {
        for i in 0..20 {
            let _ = e3.on_event(&Event {
                id: format!("ev-{i}"),
                platform: "twitch".into(),
                channel: "streamer".into(),
                kind: EventKind::Message,
                user_id: "u1".into(),
                user_name: "chatter".into(),
                text: "!race".into(),
                ..Default::default()
            });
        }
    });
    let s4 = st.clone();
    let e4 = eng.clone();
    let t4 = tokio::spawn(async move {
        for i in 0..15 {
            let _ = s4.set_global_var("runtime_var", "string", &format!("v-{i}"), true);
            let _ = s4.get_global_var("runtime_var", true);
            let _ = e4.queue_stats();
        }
    });
    let e5 = eng.clone();
    let t5 = tokio::spawn(async move {
        for _ in 0..10 {
            e5.sync_config();
        }
    });

    t1.await.unwrap();
    t2.await.unwrap();
    t3.await.unwrap();
    t4.await.unwrap();
    t5.await.unwrap();
    eng.close().await.unwrap();
}

#[tokio::test]
async fn while_loop_and_iteration_cap() {
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-while-count".into(),
            name: "While Counter".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "init".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "arg".into(),
                    key: "count".into(),
                    var_kind: "int".into(),
                    value: "0".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "loop".into(),
                    kind: "while".into(),
                    enabled: true,
                    lhs: "%count%".into(),
                    operator: "lt".into(),
                    rhs: "3".into(),
                    sub_actions: vec![BotSubActionDef {
                        id: "bump".into(),
                        kind: "set_var".into(),
                        enabled: true,
                        scope: "arg".into(),
                        key: "count".into(),
                        var_kind: "int".into(),
                        value: "$math(%count%+1)$".into(),
                        ..Default::default()
                    }],
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-while-cap".into(),
            name: "While Cap".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "init".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "arg".into(),
                    key: "loops".into(),
                    var_kind: "int".into(),
                    value: "0".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "loop-forever".into(),
                    kind: "while".into(),
                    enabled: true,
                    lhs: "1".into(),
                    operator: "eq".into(),
                    rhs: "1".into(),
                    sub_actions: vec![BotSubActionDef {
                        id: "bump".into(),
                        kind: "set_var".into(),
                        enabled: true,
                        scope: "arg".into(),
                        key: "loops".into(),
                        var_kind: "int".into(),
                        value: "$math(%loops%+1)$".into(),
                        ..Default::default()
                    }],
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];
    let (eng, _) = new_speak_engine(Arc::new(RwLock::new(cfg)));
    let r1 = eng
        .test_action_by_id("act-while-count", HashMap::new())
        .await
        .unwrap();
    assert_eq!(r1.status, "completed");
    assert_eq!(r1.final_args.get("count").map(String::as_str), Some("3"));

    let r2 = eng
        .test_action_by_id("act-while-cap", HashMap::new())
        .await
        .unwrap();
    assert_eq!(r2.status, "completed");
    assert_eq!(
        r2.final_args.get("loops").map(String::as_str),
        Some(MAX_WHILE_ITERATIONS.to_string().as_str())
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn delay_expr_default_value_file_folder_exists_regex_captures_and_notification() {
    let st = Store::open(":memory:").unwrap();
    let dir = tempfile::tempdir().unwrap();
    let existing_file = dir.path().join("present.txt");
    std::fs::write(&existing_file, b"ok").unwrap();
    let missing_file = dir.path().join("missing.txt");
    let existing_dir = dir.path().join("sub");
    std::fs::create_dir_all(&existing_dir).unwrap();
    let missing_dir = dir.path().join("nosub");

    let notifs: Arc<Mutex<Vec<(String, String)>>> = Arc::new(Mutex::new(Vec::new()));
    let n_cb = Arc::clone(&notifs);

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-parity".into(),
        name: "Parity SubActions".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "d1".into(),
                kind: "delay".into(),
                enabled: true,
                delay_expr: "$math(2+3)$".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sv-empty".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "fallbackEmpty".into(),
                value: "%global.missingKey%".into(),
                default_value: "defaultVal".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sv-set".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "fallbackKeep".into(),
                value: "actualVal".into(),
                default_value: "defaultVal".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "fe1".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "file_exists".into(),
                file_path: existing_file.to_string_lossy().into_owned(),
                save_var: "hasFile".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "fe2".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "file_exists".into(),
                file_path: missing_file.to_string_lossy().into_owned(),
                save_var: "noFile".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "de1".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "folder_exists".into(),
                file_path: existing_dir.to_string_lossy().into_owned(),
                save_var: "hasDir".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "de2".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "folder_exists".into(),
                file_path: missing_dir.to_string_lossy().into_owned(),
                save_var: "noDir".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "rx1".into(),
                kind: "if_else".into(),
                enabled: true,
                lhs: "%inputText%".into(),
                operator: "regex".into(),
                rhs: r"^(?<timerHours>\d+)h(\d+)m$".into(),
                then_sub_actions: vec![BotSubActionDef {
                    id: "n1".into(),
                    kind: "notification".into(),
                    enabled: true,
                    title: "Timer %timerHours%".into(),
                    text: "Match %match[0]% / %match[2]%".into(),
                    ..Default::default()
                }],
                ..Default::default()
            },
        ],
        ..Default::default()
    }];
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_notification: Some(Arc::new(move |t, b| n_cb.lock().push((t, b)))),
            ..Default::default()
        },
    );

    let mut input = HashMap::new();
    input.insert("inputText".into(), "02h15m".into());
    let res = eng.test_action_by_id("act-parity", input).await.unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(
        res.final_args.get("fallbackEmpty").map(String::as_str),
        Some("defaultVal")
    );
    assert_eq!(
        res.final_args.get("fallbackKeep").map(String::as_str),
        Some("actualVal")
    );
    assert_eq!(
        res.final_args.get("hasFile").map(String::as_str),
        Some("True")
    );
    assert_eq!(
        res.final_args.get("noFile").map(String::as_str),
        Some("False")
    );
    assert_eq!(
        res.final_args.get("hasDir").map(String::as_str),
        Some("True")
    );
    assert_eq!(
        res.final_args.get("noDir").map(String::as_str),
        Some("False")
    );
    assert_eq!(
        res.final_args.get("timerHours").map(String::as_str),
        Some("02")
    );
    assert_eq!(
        res.final_args.get("match[0]").map(String::as_str),
        Some("02h15m")
    );
    assert_eq!(
        res.final_args.get("match[2]").map(String::as_str),
        Some("15")
    );
    assert_eq!(
        *notifs.lock(),
        vec![("Timer 02".into(), "Match 02h15m / 15".into())]
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn triggers_first_words_outgoing_raid_timer_and_event_args() {
    let st = Store::open(":memory:").unwrap();
    st.add_user_to_group("Supporters", "twitch", "u1", "chatter1")
        .unwrap();
    st.add_user_to_group("VIPs", "twitch", "u1", "chatter1")
        .unwrap();

    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&sent);

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-hi".into(),
        name: "HiCmd".into(),
        enabled: true,
        trigger: "!hi".into(),
        action_id: "act-hi".into(),
        ..Default::default()
    }];
    cfg.bot.triggers = vec![
        BotTriggerDef {
            id: "trg-fw".into(),
            name: "First Words".into(),
            enabled: true,
            source: "platform_event".into(),
            event_kind: "first_words".into(),
            action_id: "act-fw".into(),
            ..Default::default()
        },
        BotTriggerDef {
            id: "trg-out-raid".into(),
            name: "Outgoing Raid".into(),
            enabled: true,
            source: "platform_event".into(),
            event_kind: "outgoing_raid".into(),
            action_id: "act-out-raid".into(),
            ..Default::default()
        },
    ];
    cfg.bot.timers = vec![BotTimerDef {
        id: "tm-1".into(),
        name: "Reminder".into(),
        enabled: true,
        interval_seconds: 10,
        action_id: "act-timer".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-hi".into(),
            name: "Hi".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "s-hi".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "cmd:%triggerName%|%userGroups%|%reply.userName%|%reply.msgBody%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-fw".into(),
            name: "FW".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "s-fw".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "fw:%user%:%triggerName%:%userGroups%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-out-raid".into(),
            name: "OR".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "s-r".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "raid:%user%:%viewers%:%triggerName%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-timer".into(),
            name: "TM".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "s-t".into(),
                kind: "send_chat".into(),
                enabled: true,
                platform: "twitch".into(),
                text: "tm:%triggerName%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, text, _r, _a, _sa| {
                s_cb.lock().push(text);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );

    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "chatter1".into(),
        display_name: "Chatter1".into(),
        is_reply: true,
        reply_to_user: "ParentUser".into(),
        reply_to_text: "ParentBody".into(),
        text: "!hi".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "chatter1".into(),
        display_name: "Chatter1".into(),
        text: "hello again".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::OutgoingRaid,
        user_id: "target-1".into(),
        user_name: "targetchan".into(),
        display_name: "TargetChan".into(),
        count: 42,
        ..Default::default()
    });

    let now = chrono::Utc::now();
    eng.evaluate_timers(now);
    eng.evaluate_timers(now + chrono::Duration::seconds(11));

    wait_until(|| sent.lock().len() == 4).await;
    let got = sent.lock().clone();
    assert!(got.contains(&"cmd:Command|Supporters,VIPs|ParentUser|ParentBody".into()));
    assert!(got.contains(&"fw:chatter1:First Words:Supporters,VIPs".into()));
    assert!(got.contains(&"raid:targetchan:42:outgoing_raid".into()));
    assert!(got.contains(&"tm:Timed Actions".into()));
    eng.close().await.unwrap();
}

#[tokio::test]
async fn obs_toggle_stream_modes() {
    let st = Store::open(":memory:").unwrap();
    let req_types = Arc::new(Mutex::new(Vec::<String>::new()));
    let stream_active = Arc::new(AtomicBool::new(false));
    let rt_cb = Arc::clone(&req_types);
    let sa_cb = Arc::clone(&stream_active);

    let srv = MockObsServer::start(Arc::new(move |req_type, _| {
        if matches!(req_type, "StartStream" | "StopStream" | "ToggleStream") {
            rt_cb.lock().push(req_type.to_string());
        }
        let mut resp = Map::new();
        match req_type {
            "GetStreamStatus" => {
                resp.insert(
                    "outputActive".into(),
                    Value::Bool(sa_cb.load(Ordering::SeqCst)),
                );
            }
            "StartStream" => sa_cb.store(true, Ordering::SeqCst),
            "StopStream" => sa_cb.store(false, Ordering::SeqCst),
            "ToggleStream" => {
                let next = !sa_cb.load(Ordering::SeqCst);
                sa_cb.store(next, Ordering::SeqCst);
                resp.insert("outputActive".into(), Value::Bool(next));
            }
            _ => {}
        }
        resp
    }))
    .await;

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-stream-modes".into(),
        name: "Stream Modes".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "s1".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "toggle_stream".into(),
                obs_mode: "start".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s2".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "toggle_stream".into(),
                obs_mode: "stop".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s3".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "toggle_stream".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];

    let connected = Arc::new(Notify::new());
    let conn_cb = Arc::clone(&connected);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            on_obs_event: Some(Arc::new(move |ev| {
                if ev.event_type == "Connected" {
                    conn_cb.notify_one();
                }
            })),
            ..Default::default()
        },
    );

    eng.obs_client()
        .connect(&srv.host(), srv.port(), "")
        .await
        .unwrap();
    tokio::time::timeout(Duration::from_secs(2), connected.notified())
        .await
        .expect("connected");

    let res = eng
        .test_action_by_id("act-stream-modes", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(
        *req_types.lock(),
        vec!["StartStream", "StopStream", "ToggleStream"]
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn sensitive_variable_trace_masking_and_live_interpolation() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![
        BotVariableDef {
            name: "apiKey".into(),
            group: String::new(),
            scope: "global".into(),
            kind: "string".into(),
            default_value: "init-key".into(),
            sensitive: true,
        },
        BotVariableDef {
            name: "sessToken".into(),
            group: String::new(),
            scope: "session".into(),
            kind: "string".into(),
            default_value: "init-tok".into(),
            sensitive: true,
        },
    ];
    cfg.bot.actions = vec![BotActionDef {
        id: "act-sec".into(),
        name: "Sensitive Flow".into(),
        enabled: true,
        variables: vec![BotVariableDef {
            name: "localSec".into(),
            group: String::new(),
            scope: "action".into(),
            kind: "string".into(),
            default_value: "loc-init".into(),
            sensitive: true,
        }],
        sub_actions: vec![
            BotSubActionDef {
                id: "s1".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "global_persistent".into(),
                key: "apiKey".into(),
                value: "super-secret-123".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s2".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "session".into(),
                key: "sessToken".into(),
                value: "sess-secret-456".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s3".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "action".into(),
                key: "localSec".into(),
                value: "local-secret-789".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s4".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "combined".into(),
                value: "%global.apiKey%|%session.sessToken%|%action.localSec%".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];
    st.set_global_var("apiKey", "string", "old-key", false)
        .unwrap();

    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            ..Default::default()
        },
    );

    let res = eng
        .test_action_by_id("act-sec", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(
        res.final_args.get("combined").map(String::as_str),
        Some("super-secret-123|sess-secret-456|local-secret-789")
    );
    assert_eq!(
        st.get_global_var("apiKey", false).unwrap().value,
        "super-secret-123"
    );
    assert_eq!(
        res.final_action_vars.get("localSec").map(String::as_str),
        Some(SENSITIVE_VALUE_MASK)
    );
    assert_eq!(res.var_changes.len(), 4);
    for vc in &res.var_changes[..3] {
        assert!(vc.sensitive);
        assert_eq!(vc.after, SENSITIVE_VALUE_MASK);
        assert!(!vc.after.contains("secret"));
    }
    assert!(!res.var_changes[3].sensitive);
    assert_eq!(res.var_changes[0].before, SENSITIVE_VALUE_MASK);
    assert_eq!(res.var_changes[1].before, "");
    assert_eq!(res.var_changes[2].before, SENSITIVE_VALUE_MASK);
    for step in &res.steps[..3] {
        assert!(step.detail.contains(SENSITIVE_VALUE_MASK));
        assert!(!step.detail.contains("super-secret-123"));
        assert!(!step.detail.contains("sess-secret-456"));
        assert!(!step.detail.contains("local-secret-789"));
    }
    eng.close().await.unwrap();
}

#[tokio::test]
async fn nested_run_action_preserves_caller_action_name_and_relative_bot_data_dir() {
    let st = Store::open(":memory:").unwrap();
    let dir = tempfile::tempdir().unwrap();
    let bot_data_dir = dir.path().join("bot-data");
    let rel_cfg = std::path::Path::new("config")
        .join("%actionName%.config")
        .to_string_lossy()
        .into_owned();

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-caller".into(),
            name: "Stream Notes with Discord".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "call-helper".into(),
                    kind: "run_action".into(),
                    enabled: true,
                    target_action_id: "act-helper".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "caller-capture".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "arg".into(),
                    key: "callerAfterHelper".into(),
                    value: "%actionName%|%actionId%".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "rel-write".into(),
                    kind: "file_io".into(),
                    enabled: true,
                    operation: "write_line".into(),
                    file_path: rel_cfg.clone(),
                    text: "ok=true".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "rel-exists".into(),
                    kind: "file_io".into(),
                    enabled: true,
                    operation: "file_exists".into(),
                    file_path: rel_cfg.clone(),
                    save_var: "cfgExists".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "rel-read".into(),
                    kind: "file_io".into(),
                    enabled: true,
                    operation: "read_lines".into(),
                    file_path: rel_cfg,
                    save_var: "cfgContent".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-helper".into(),
            name: "[Utilities] Configuration Helper".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "helper-capture".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "arg".into(),
                key: "helperSawAction".into(),
                value: "%actionName%|%actionId%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            bot_data_dir: bot_data_dir.to_string_lossy().into_owned(),
            ..Default::default()
        },
    );

    let res = eng
        .test_action_by_id("act-caller", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(
        res.final_args.get("helperSawAction").map(String::as_str),
        Some("Stream Notes with Discord|act-caller")
    );
    assert_eq!(
        res.final_args.get("callerAfterHelper").map(String::as_str),
        Some("Stream Notes with Discord|act-caller")
    );
    assert!(res
        .steps
        .iter()
        .any(|s| s.kind == "set_var" && s.action_name == "[Utilities] Configuration Helper"));
    assert_eq!(
        res.final_args.get("cfgExists").map(String::as_str),
        Some("True")
    );
    assert_eq!(
        res.final_args.get("cfgContent").map(String::as_str),
        Some("ok=true")
    );
    let disk = std::fs::read_to_string(
        bot_data_dir
            .join("config")
            .join("Stream Notes with Discord.config"),
    )
    .unwrap();
    assert!(disk.contains("ok=true"));
    eng.close().await.unwrap();
}

#[tokio::test]
async fn phai_ting_parity_fixes() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![
        BotActionDef { id: "act-2param".into(), name: "2 Param".into(), enabled: true, sub_actions: vec![BotSubActionDef { id: "s-2p".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "p1=%param1%|p2=%param2%|m0=%match[0]%|m1=%match[1]%".into(), ..Default::default() }], ..Default::default() },
        BotActionDef { id: "act-spotlight".into(), name: "Spotlight Command".into(), enabled: true, sub_actions: vec![BotSubActionDef { id: "s-sp".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "spot=%spotlightUser%|sub=%isSubscriber%|sub2=%isSubscribed%|bc=%broadcaster%|bcId=%broadcasterId%".into(), ..Default::default() }], ..Default::default() },
        BotActionDef { id: "act-vtimer".into(), name: "Visual Timer".into(), enabled: true, sub_actions: vec![BotSubActionDef { id: "s-vt".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "vt=%match[1]%".into(), ..Default::default() }], ..Default::default() },
        BotActionDef {
            id: "act-note".into(), name: "Stream Notes".into(), enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "s-note-reply".into(), kind: "if_else".into(), enabled: true, lhs: "%reply.msgBody%".into(), operator: "empty".into(),
                then_sub_actions: vec![BotSubActionDef { id: "s-n1".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "note:%rawInput%|msg=%message%|bc=%broadcaster%|ug=%userGroups%|reply=none".into(), ..Default::default() }],
                else_sub_actions: vec![BotSubActionDef { id: "s-n2".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "note:%rawInput%|msg=%message%|bc=%broadcaster%|ru=%reply.userName%|rb=%reply.msgBody%".into(), ..Default::default() }],
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-unset".into(), name: "Unset And Voice".into(), enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "u1".into(), kind: "if_else".into(), enabled: true, lhs: "%neverSetVar%".into(), operator: "empty".into(),
                    then_sub_actions: vec![BotSubActionDef { id: "t1".into(), kind: "set_var".into(), enabled: true, scope: "arg".into(), key: "unsetResult".into(), value: "empty".into(), ..Default::default() }],
                    else_sub_actions: vec![BotSubActionDef { id: "e1".into(), kind: "set_var".into(), enabled: true, scope: "arg".into(), key: "unsetResult".into(), value: "not-empty".into(), ..Default::default() }],
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "u2".into(), kind: "if_else".into(), enabled: true, lhs: "%neverSetVar%".into(), operator: "not_empty".into(),
                    then_sub_actions: vec![BotSubActionDef { id: "t2".into(), kind: "set_var".into(), enabled: true, scope: "arg".into(), key: "notEmptyResult".into(), value: "truthy".into(), ..Default::default() }],
                    else_sub_actions: vec![BotSubActionDef { id: "e2".into(), kind: "set_var".into(), enabled: true, scope: "arg".into(), key: "notEmptyResult".into(), value: "falsy".into(), ..Default::default() }],
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "u3".into(), kind: "if_else".into(), enabled: true, lhs: "%not a token%".into(), operator: "empty".into(),
                    then_sub_actions: vec![BotSubActionDef { id: "t3".into(), kind: "set_var".into(), enabled: true, scope: "arg".into(), key: "litResult".into(), value: "empty".into(), ..Default::default() }],
                    else_sub_actions: vec![BotSubActionDef { id: "e3".into(), kind: "set_var".into(), enabled: true, scope: "arg".into(), key: "litResult".into(), value: "literal".into(), ..Default::default() }],
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "u4".into(), kind: "if_else".into(), enabled: true, lhs: "%user%".into(), operator: "eq".into(), rhs: String::new(),
                    then_sub_actions: vec![BotSubActionDef { id: "t4".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "voice:nouser|bc=%broadcaster%|tr=%transcript%".into(), ..Default::default() }],
                    else_sub_actions: vec![BotSubActionDef { id: "e4".into(), kind: "send_chat".into(), enabled: true, platform: "twitch".into(), text: "voice:user=%user%".into(), ..Default::default() }],
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];
    cfg.bot.commands = vec![
        BotCommandDef {
            id: "cmd-2p".into(),
            name: "2 Param".into(),
            enabled: true,
            trigger: r"!2param (?<param1>\S+)(\s+(?<param2>\S+))?".into(),
            match_mode: "regex".into(),
            action_id: "act-2param".into(),
            ..Default::default()
        },
        BotCommandDef {
            id: "cmd-sp".into(),
            name: "Spotlight".into(),
            enabled: true,
            trigger: r"!spotlight @?(?<spotlightUser>.*)".into(),
            match_mode: "regex".into(),
            action_id: "act-spotlight".into(),
            ..Default::default()
        },
        BotCommandDef {
            id: "cmd-vt".into(),
            name: "Visual Timer".into(),
            enabled: true,
            trigger: r"!vtimer (.*)".into(),
            match_mode: "regex".into(),
            action_id: "act-vtimer".into(),
            ..Default::default()
        },
        BotCommandDef {
            id: "cmd-note".into(),
            name: "Stream Notes".into(),
            enabled: true,
            trigger: "!note".into(),
            match_mode: "prefix".into(),
            action_id: "act-note".into(),
            ..Default::default()
        },
    ];
    cfg.bot.voice_commands = vec![BotVoiceCommandDef {
        id: "vc-clip".into(),
        name: "Voice Clip".into(),
        enabled: true,
        phrase: "clip it".into(),
        match_mode: "contains".into(),
        ignore_wake_word: true,
        action_id: "act-unset".into(),
        ..Default::default()
    }];

    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let s_cb = Arc::clone(&sent);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            lookup_broadcaster_info: Some(Arc::new(|plat| {
                if plat == "twitch" {
                    ("999".into(), "mrpoundsign".into(), "MrPoundsign".into())
                } else {
                    (String::new(), String::new(), String::new())
                }
            })),
            send_chat: Some(Arc::new(move |_p, _c, text, _r, _a, _sa| {
                s_cb.lock().push(text);
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );

    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        display_name: "Alice".into(),
        roles: vec!["subscriber".into()],
        text: "!2param foo bar".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        display_name: "Alice".into(),
        roles: vec!["subscriber".into()],
        text: "!spotlight @Bob".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u1".into(),
        user_name: "alice".into(),
        display_name: "Alice".into(),
        text: "!vtimer 5:00".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u2".into(),
        user_name: "bob".into(),
        display_name: "Bob".into(),
        is_reply: true,
        reply_to_user: "KarenChauDesigns".into(),
        reply_to_text: "Check this out".into(),
        text: "@KarenChauDesigns !note great idea".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u2".into(),
        user_name: "bob".into(),
        display_name: "Bob".into(),
        is_reply: false,
        text: "@KarenChauDesigns !note should not fire".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_id: "u2".into(),
        user_name: "bob".into(),
        display_name: "Bob".into(),
        text: "!note solo note".into(),
        ..Default::default()
    });
    let ev = eng.on_voice_transcript("Clip it.");
    assert!(ev.matches[0].fired);

    wait_until(|| sent.lock().len() == 6).await;
    let got = sent.lock().clone();
    assert!(got.contains(&"p1=foo|p2=bar|m0=!2param foo bar|m1=foo".into()));
    assert!(got.contains(&"spot=Bob|sub=true|sub2=true|bc=mrpoundsign|bcId=999".into()));
    assert!(got.contains(&"vt=5:00".into()));
    assert!(got.contains(&"note:great idea|msg=@KarenChauDesigns !note great idea|bc=mrpoundsign|ru=KarenChauDesigns|rb=Check this out".into()));
    assert!(
        got.contains(&"note:solo note|msg=!note solo note|bc=mrpoundsign|ug=|reply=none".into())
    );
    assert!(got.contains(&"voice:nouser|bc=mrpoundsign|tr=Clip it.".into()));

    let tr = eng
        .test_action_by_id("act-unset", HashMap::new())
        .await
        .unwrap();
    assert_eq!(tr.status, "completed");
    assert_eq!(
        tr.final_args.get("unsetResult").map(String::as_str),
        Some("empty")
    );
    assert_eq!(
        tr.final_args.get("notEmptyResult").map(String::as_str),
        Some("falsy")
    );
    assert_eq!(
        tr.final_args.get("litResult").map(String::as_str),
        Some("literal")
    );
    assert_eq!(
        tr.final_args.get("broadcaster").map(String::as_str),
        Some("mrpoundsign")
    );
    assert_eq!(
        tr.final_args.get("broadcasterId").map(String::as_str),
        Some("999")
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn json_aware_interpolation_escapes_quotes_backslashes_and_newlines() {
    let st = Store::open(":memory:").unwrap();
    type HttpCapture = Arc<Mutex<Vec<(String, String)>>>;
    let got_http: HttpCapture = Arc::new(Mutex::new(Vec::new()));
    let app = Router::new()
        .route(
            "/{path}",
            post(
                |State(cap): State<HttpCapture>, Path(path): Path<String>, body: Bytes| async move {
                    cap.lock().push((
                        format!("/{path}"),
                        String::from_utf8_lossy(&body).into_owned(),
                    ));
                    "ok"
                },
            ),
        )
        .with_state(Arc::clone(&got_http));
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let http_url = format!("http://{}", listener.local_addr().unwrap());
    let http_srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let got_obs: Arc<Mutex<Map<String, Value>>> = Arc::new(Mutex::new(Map::new()));
    let o_cb = Arc::clone(&got_obs);
    let obs_srv = MockObsServer::start(Arc::new(move |req_type, req_data| {
        if req_type == "SetInputSettings" {
            *o_cb.lock() = req_data.clone();
        }
        Map::new()
    }))
    .await;

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-json".into(),
        name: "JSON Interpolation".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "http-json".into(),
                kind: "http_request".into(),
                enabled: true,
                method: "POST".into(),
                url: format!("{http_url}/json"),
                headers: BTreeMap::from([("Content-Type".into(), "application/json".into())]),
                body: r#"{"content":"%prefix% %streamNote%"}"#.into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "http-plain".into(),
                kind: "http_request".into(),
                enabled: true,
                method: "POST".into(),
                url: format!("{http_url}/plain"),
                headers: BTreeMap::from([("Content-Type".into(), "text/plain".into())]),
                body: r#"{"raw":"%rawText%"}"#.into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "http-num".into(),
                kind: "http_request".into(),
                enabled: true,
                method: "POST".into(),
                url: format!("{http_url}/num"),
                headers: BTreeMap::from([("Content-Type".into(), "application/json".into())]),
                body: r#"{"count": %n%}"#.into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "ov-json".into(),
                kind: "overlay_broadcast".into(),
                enabled: true,
                plugin_uuid: "ov-plug".into(),
                event_name: "note".into(),
                payload: r#"{"text":"%streamNote%"}"#.into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "obs-json".into(),
                kind: "obs".into(),
                enabled: true,
                obs_operation: "custom_request".into(),
                obs_request_type: "SetInputSettings".into(),
                obs_request_data:
                    r#"{"inputName":"Browser","inputSettings":{"url":"%localPath%"}}"#.into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];

    let got_overlay = Arc::new(Mutex::new(String::new()));
    let ov_cb = Arc::clone(&got_overlay);
    let connected = Arc::new(Notify::new());
    let conn_cb = Arc::clone(&connected);
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            overlay_broadcast: Some(Arc::new(move |_, _, payload| *ov_cb.lock() = payload)),
            on_obs_event: Some(Arc::new(move |ev| {
                if ev.event_type == "Connected" {
                    conn_cb.notify_one();
                }
            })),
            ..Default::default()
        },
    );
    eng.set_allow_private_http(true);
    eng.obs_client()
        .connect(&obs_srv.host(), obs_srv.port(), "")
        .await
        .unwrap();
    tokio::time::timeout(Duration::from_secs(2), connected.notified())
        .await
        .expect("connected");

    let special_note = "Line 1 \"quoted\" <tag> & C:\\notes\nLine 2";
    let local_path = r#"C:\overlays\"timer".html"#;
    let mut input = HashMap::new();
    input.insert("prefix".into(), "Note:".into());
    input.insert("streamNote".into(), special_note.into());
    input.insert("rawText".into(), r#"say "hi""#.into());
    input.insert("n".into(), "42".into());
    input.insert("localPath".into(), local_path.into());

    let res = eng.test_action_by_id("act-json", input).await.unwrap();
    assert_eq!(res.status, "completed");

    {
        let http = got_http.lock();
        assert_eq!(http.len(), 3);
        assert_eq!(http[0].0, "/json");
        assert!(!http[0].1.contains(r"\u0026"));
        assert!(!http[0].1.contains(r"\u003c"));
        let parsed_json: Value = serde_json::from_str(&http[0].1).unwrap();
        assert_eq!(
            parsed_json["content"].as_str(),
            Some(format!("Note: {special_note}").as_str())
        );

        assert_eq!(http[1].0, "/plain");
        assert_eq!(http[1].1, r#"{"raw":"say "hi""}"#);
        assert_eq!(http[2].0, "/num");
        assert_eq!(http[2].1, r#"{"count": 42}"#);
    }

    let ov: Value = serde_json::from_str(&got_overlay.lock()).unwrap();
    assert_eq!(ov["text"].as_str(), Some(special_note));

    {
        let obs = got_obs.lock();
        assert_eq!(
            obs.get("inputName").and_then(Value::as_str),
            Some("Browser")
        );
        assert_eq!(
            obs.get("inputSettings")
                .and_then(|v| v.get("url"))
                .and_then(Value::as_str),
            Some(local_path)
        );
    }
    eng.close().await.unwrap();
    http_srv.abort();
}

#[tokio::test]
async fn community_audit_runtime_sub_actions_and_triggers() {
    let st = Store::open(":memory:").unwrap();
    st.add_user_to_group("VIPs", "twitch", "u-1", "Alice")
        .unwrap();

    let app = Router::new().route(
        "/",
        get(|| async {
            (
                [(CONTENT_TYPE, "application/json")],
                json!({"user": {"name": "Alice", "level": 9}}).to_string(),
            )
        }),
    );
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let api_url = format!("http://{}", listener.local_addr().unwrap());
    let api_srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let sent_reply_id = Arc::new(Mutex::new(String::new()));
    let r_cb = Arc::clone(&sent_reply_id);

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.allow_run_program = false;
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-ping".into(),
        name: "Ping".into(),
        group: "Utility".into(),
        enabled: true,
        trigger: "!ping".into(),
        global_cooldown_sec: 60,
        action_id: "act-noop".into(),
        ..Default::default()
    }];
    cfg.bot.triggers = vec![BotTriggerDef {
        id: "trg-cd".into(),
        name: "Cooldown".into(),
        enabled: true,
        source: "plugin_trigger".into(),
        event_kind: "command_cooldown".into(),
        action_id: "act-cd".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-noop".into(),
            name: "Noop".into(),
            enabled: true,
            ..Default::default()
        },
        BotActionDef {
            id: "act-cd".into(),
            name: "OnCooldown".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "cd-1".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "global_ephemeral".into(),
                key: "cdHit".into(),
                value: "%command%".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-parity".into(),
            name: "Parity".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "q-add".into(),
                    kind: "quote".into(),
                    enabled: true,
                    operation: "add".into(),
                    text: "Quote one".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "q-get".into(),
                    kind: "quote".into(),
                    enabled: true,
                    operation: "get".into(),
                    mode: "by_id".into(),
                    value: "%quoteId%".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "q-del".into(),
                    kind: "quote".into(),
                    enabled: true,
                    operation: "delete".into(),
                    value: "%quoteId%".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "bc-uig".into(),
                    kind: "bot_control".into(),
                    enabled: true,
                    operation: "user_in_group".into(),
                    target: "VIPs".into(),
                    platform: "twitch".into(),
                    key: "Alice".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "bc-gc".into(),
                    kind: "bot_control".into(),
                    enabled: true,
                    operation: "get_commands".into(),
                    target: "Utility".into(),
                    save_var: "utilCmds".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "sc-1".into(),
                    kind: "send_chat".into(),
                    enabled: true,
                    platform: "twitch".into(),
                    text: "reply".into(),
                    reply_to_message_id: "%msgId%".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "ht-1".into(),
                    kind: "http_request".into(),
                    enabled: true,
                    method: "GET".into(),
                    url: api_url,
                    save_var: "api".into(),
                    parse_json: true,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "id-1".into(),
                    kind: "input_dialog".into(),
                    enabled: true,
                    title: "Ask".into(),
                    default_value: "fallbackVal".into(),
                    save_var: "dlgVal".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "rp-1".into(),
                    kind: "run_program".into(),
                    enabled: true,
                    approved: false,
                    file_path: "cmd.exe".into(),
                    program_args: "/c echo hi".into(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "dv-1".into(),
                    kind: "deck_visual".into(),
                    enabled: true,
                    target_action_id: "btn-ext".into(),
                    deck_visual: Some(BotDeckVisualDef {
                        title: "T1".into(),
                        ..Default::default()
                    }),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "dv-2".into(),
                    kind: "deck_visual".into(),
                    enabled: true,
                    target_action_id: "btn-ext".into(),
                    deck_visual: Some(BotDeckVisualDef {
                        subtitle: "S1".into(),
                        ..Default::default()
                    }),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
    ];
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            send_chat: Some(Arc::new(move |_p, _c, _t, reply_id, _a, _sa| {
                *r_cb.lock() = reply_id;
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );
    eng.set_allow_private_http(true);

    let mut input = HashMap::new();
    input.insert("platform".into(), "twitch".into());
    input.insert("user".into(), "Alice".into());
    input.insert("userId".into(), "u-1".into());
    input.insert("msgId".into(), "msg-99".into());
    let res = eng.test_action_by_id("act-parity", input).await.unwrap();
    assert_eq!(
        res.final_args.get("quote").map(String::as_str),
        Some("Quote one")
    );
    assert_eq!(
        res.final_args.get("quoteFound").map(String::as_str),
        Some("True")
    );
    assert_eq!(
        res.final_args.get("quoteDeleted").map(String::as_str),
        Some("True")
    );
    assert_eq!(
        res.final_args.get("inGroup").map(String::as_str),
        Some("True")
    );
    assert_eq!(
        res.final_args.get("utilCmds").map(String::as_str),
        Some("!ping")
    );
    assert_eq!(*sent_reply_id.lock(), "msg-99");
    assert_eq!(
        res.final_args.get("api.user.name").map(String::as_str),
        Some("Alice")
    );
    assert_eq!(
        res.final_args.get("api.user.level").map(String::as_str),
        Some("9")
    );
    assert_eq!(
        res.final_args.get("dlgVal").map(String::as_str),
        Some("fallbackVal")
    );

    let vis = eng.action_visual("btn-ext").unwrap();
    assert_eq!(vis.title, "T1");
    assert_eq!(vis.subtitle, "S1");

    eng.on_event(&Event {
        kind: EventKind::Message,
        platform: "twitch".into(),
        user_id: "u-1".into(),
        user_name: "Alice".into(),
        text: "!ping".into(),
        ..Default::default()
    });
    eng.on_event(&Event {
        kind: EventKind::Message,
        platform: "twitch".into(),
        user_id: "u-1".into(),
        user_name: "Alice".into(),
        text: "!ping".into(),
        ..Default::default()
    });
    wait_until(|| {
        st.get_global_var("cdHit", true)
            .is_some_and(|v| v.value == "!ping")
    })
    .await;

    // Verify run_program gated when AllowRunProgram=false even with Approved=true.
    let mut cfg_gated = cfg.clone();
    cfg_gated.bot.actions.push(BotActionDef {
        id: "act-rp-gated".into(),
        name: "RP Gated".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "rp-g".into(),
            kind: "run_program".into(),
            enabled: true,
            approved: true,
            file_path: "echo".into(),
            ..Default::default()
        }],
        ..Default::default()
    });
    let st2 = Store::open(":memory:").unwrap();
    let cfg_g_cb = cfg_gated.clone();
    let eng2 = Engine::new(
        st2,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_g_cb.clone())),
            ..Default::default()
        },
    );
    let rg = eng2
        .test_action_by_id("act-rp-gated", HashMap::new())
        .await
        .unwrap();
    assert_eq!(rg.steps[0].status, StepStatus::Warning);

    // Verify interactive PromptInput ok & cancel paths via non-test run_action_by_id.
    let mut cfg_dlg = cfg.clone();
    cfg_dlg.bot.actions.push(BotActionDef {
        id: "act-dlg".into(),
        name: "Dlg".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "d-1".into(),
                kind: "input_dialog".into(),
                enabled: true,
                title: "Prompt".into(),
                default_value: "def".into(),
                save_var: "ans".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "d-2".into(),
                kind: "set_var".into(),
                enabled: true,
                scope: "session".into(),
                key: "dlgRes".into(),
                value: "%ans%|%inputCanceled%".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    });
    let ok_flag = Arc::new(AtomicBool::new(true));
    let f_cb = Arc::clone(&ok_flag);
    let st3 = Store::open(":memory:").unwrap();
    let cfg_d_cb = cfg_dlg.clone();
    let eng3 = Engine::new(
        st3.clone(),
        HostBridge {
            get_config: Some(Arc::new(move || cfg_d_cb.clone())),
            prompt_input: Some(Arc::new(move |_, _, def| {
                let ok = f_cb.load(Ordering::SeqCst);
                Box::pin(async move {
                    if ok {
                        Some("typed".into())
                    } else {
                        let _ = def;
                        None
                    }
                })
            })),
            ..Default::default()
        },
    );
    eng3.run_action_by_id("act-dlg", None, true).await.unwrap();
    assert_eq!(
        st3.get_global_var("dlgRes", true).unwrap().value,
        "typed|False"
    );
    ok_flag.store(false, Ordering::SeqCst);
    eng3.run_action_by_id("act-dlg", None, true).await.unwrap();
    assert_eq!(
        st3.get_global_var("dlgRes", true).unwrap().value,
        "def|True"
    );

    let _ = ActionValue::default();
    eng.close().await.unwrap();
    eng2.close().await.unwrap();
    eng3.close().await.unwrap();
    api_srv.abort();
}

#[tokio::test]
async fn speak_tts_resolves_voice_modes_pitch_and_at_bot_output() {
    use crate::engine::SpeakTtsRequest;
    use tc_config::{
        BOT_VOICE_AUDIO_OUTPUT_SENTINEL, TTS_VOICE_MODE_BOT, TTS_VOICE_MODE_CUSTOM,
        TTS_VOICE_MODE_DEFAULT,
    };

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.global_chat_rules.default_voice = "am_michael".into();
    cfg.global_chat_rules.default_speed = 1.0;
    cfg.voice_detection.response_voice_id = "bm_daniel".into();
    cfg.voice_detection.response_speed = 1.3;
    cfg.voice_detection.response_pitch = 2.5;
    cfg.voice_detection.response_output_id = "bot-out-1".into();
    cfg.bot.actions = vec![BotActionDef {
        id: "act-voices".into(),
        name: "Voices".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "s-bot".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "From bot mode".into(),
                voice_mode: TTS_VOICE_MODE_BOT.into(),
                audio_output_id: BOT_VOICE_AUDIO_OUTPUT_SENTINEL.into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-default".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "From default mode".into(),
                voice_mode: TTS_VOICE_MODE_DEFAULT.into(),
                audio_output_id: BOT_VOICE_AUDIO_OUTPUT_SENTINEL.into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-custom".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "From custom mode".into(),
                voice_mode: TTS_VOICE_MODE_CUSTOM.into(),
                voice_id: "af_bella".into(),
                speed: 1.15,
                pitch: -3.0,
                audio_output_id: "custom-out".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "s-legacy".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "From legacy voice".into(),
                voice_id: "bm_lewis".into(),
                speed: 1.25,
                pitch: 1.5,
                ..Default::default()
            },
        ],
        ..Default::default()
    }];

    let captured = Arc::new(Mutex::new(Vec::<SpeakTtsRequest>::new()));
    let cap_c = Arc::clone(&captured);
    let cfg_arc = Arc::new(RwLock::new(cfg));
    let cfg_cb = Arc::clone(&cfg_arc);
    let st = Store::open(":memory:").unwrap();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.read().clone())),
            speak_tts_with_options: Some(Arc::new(move |req| {
                cap_c.lock().push(req);
                Ok(())
            })),
            ..Default::default()
        },
    );

    let res = eng
        .test_action_by_id("act-voices", HashMap::new())
        .await
        .unwrap();
    assert_eq!(res.status, "completed");

    let calls = captured.lock().clone();
    assert_eq!(calls.len(), 4);

    assert_eq!(calls[0].voice_id, "bm_daniel");
    assert!((calls[0].speed - 1.3).abs() < 1e-4);
    assert!((calls[0].pitch - 2.5).abs() < 1e-4);
    assert!(calls[0].has_pitch);
    assert_eq!(calls[0].output_id, "bot-out-1");

    assert_eq!(calls[1].voice_id, "");
    assert!((calls[1].speed - 0.0).abs() < 1e-4);
    assert!(!calls[1].has_pitch);
    assert_eq!(calls[1].output_id, "bot-out-1");

    assert_eq!(calls[2].voice_id, "af_bella");
    assert!((calls[2].speed - 1.15).abs() < 1e-4);
    assert!((calls[2].pitch - (-3.0)).abs() < 1e-4);
    assert!(calls[2].has_pitch);
    assert_eq!(calls[2].output_id, "custom-out");

    assert_eq!(calls[3].voice_id, "bm_lewis");
    assert!((calls[3].speed - 1.25).abs() < 1e-4);
    assert!((calls[3].pitch - 1.5).abs() < 1e-4);
    assert!(calls[3].has_pitch);
    assert_eq!(calls[3].output_id, "");

    eng.close().await.unwrap();
}
