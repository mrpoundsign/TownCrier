use std::collections::{BTreeMap, HashMap};
use std::sync::Arc;

use chrono::{Duration, TimeZone, Utc};
use parking_lot::Mutex;
use tc_config::{default_config, BotActionDef, BotCSharpScriptDef, BotSubActionDef};
use tc_proto::plugin::v1::{action_value::Kind, ActionArgs, ActionValue};

use crate::csharp_subaction::format_follow_age_components;
use crate::engine::{Engine, HostBridge, PlatformActionResult};
use crate::store::Store;

fn str_val(s: &str) -> ActionValue {
    ActionValue {
        kind: Some(Kind::StringVal(s.to_string())),
    }
}

fn get_str(args: &ActionArgs, key: &str) -> String {
    match args.args.get(key).and_then(|v| v.kind.as_ref()) {
        Some(Kind::StringVal(s)) => s.clone(),
        _ => String::new(),
    }
}

#[tokio::test]
async fn csharp_plugin_action_metadata_unset_and_break() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.csharp_scripts = vec![BotCSharpScriptDef {
        id: "script-conv".into(),
        name: "Convert".into(),
        code: "public class CPHInline { public bool Execute() { return true; } }".into(),
        references: vec!["System.Core.dll".into()],
        ..Default::default()
    }];
    let mut p1 = BTreeMap::new();
    p1.insert("script_id".into(), "script-conv".into());
    p1.insert("script_name".into(), "Convert".into());
    let mut p2 = BTreeMap::new();
    p2.insert("script_id".into(), "script-conv".into());
    p2.insert("method".into(), "SendMessageToPlatform".into());
    let mut pm = BTreeMap::new();
    pm.insert("script_id".into(), "does-not-exist".into());
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-cs".into(),
            name: "C# Conversion".into(),
            enabled: true,
            sub_actions: vec![
                BotSubActionDef {
                    id: "step-exec".into(),
                    kind: "plugin_action".into(),
                    enabled: true,
                    plugin_uuid: "com.mrpoundsign.towncrier.sbcompat".into(),
                    plugin_action_id: "run_csharp_script".into(),
                    params: p1,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "step-method".into(),
                    kind: "plugin_action".into(),
                    enabled: true,
                    plugin_uuid: "com.mrpoundsign.towncrier.sbcompat".into(),
                    plugin_action_id: "run_csharp_method".into(),
                    params: p2,
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "step-after".into(),
                    kind: "set_var".into(),
                    enabled: true,
                    scope: "arg".into(),
                    key: "afterMethod".into(),
                    value: "should-not-run".into(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        },
        BotActionDef {
            id: "act-missing".into(),
            name: "Missing C#".into(),
            enabled: true,
            sub_actions: vec![BotSubActionDef {
                id: "step-missing".into(),
                kind: "plugin_action".into(),
                enabled: true,
                plugin_uuid: "com.mrpoundsign.towncrier.sbcompat".into(),
                plugin_action_id: "run_csharp_script".into(),
                params: pm,
                ..Default::default()
            }],
            ..Default::default()
        },
    ];

    let seen_calls = Arc::new(Mutex::new(Vec::<String>::new()));
    let first_args = Arc::new(Mutex::new(HashMap::<String, String>::new()));
    let sc_cb = Arc::clone(&seen_calls);
    let fa_cb = Arc::clone(&first_args);
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            run_plugin_action: Some(Arc::new(move |_uuid, action_id, args| {
                sc_cb.lock().push(action_id.clone());
                if action_id == "run_csharp_script" {
                    let mut cap = HashMap::new();
                    for (k, v) in &args.args {
                        if let Some(Kind::StringVal(s)) = v.kind.as_ref() {
                            cap.insert(k.clone(), s.clone());
                        }
                    }
                    *fa_cb.lock() = cap;
                    let mut out = HashMap::new();
                    out.insert("numValue".into(), str_val("32"));
                    out.insert("__tc_unset_args".into(), str_val(r#"["toRemove"]"#));
                    out.insert("__tc_ignored".into(), str_val("skip"));
                    return Box::pin(async move { Ok((true, Some(ActionArgs { args: out }))) });
                }
                let nv = get_str(&args, "numValue");
                let mut out = HashMap::new();
                out.insert("numValue".into(), str_val(&nv));
                Box::pin(async move { Ok((false, Some(ActionArgs { args: out }))) })
            })),
            ..Default::default()
        },
    );

    let mut input = HashMap::new();
    input.insert("rawInput".into(), "32f".into());
    input.insert("platform".into(), "twitch".into());
    input.insert("command".into(), "!convert".into());
    input.insert("toRemove".into(), "gone".into());

    let res = eng.test_action_by_id("act-cs", input).await.unwrap();
    assert_eq!(res.status, "stopped");
    assert_eq!(
        *seen_calls.lock(),
        vec!["run_csharp_script", "run_csharp_method"]
    );

    {
        let fa = first_args.lock();
        assert_eq!(
            fa.get("__tc_script_id").map(String::as_str),
            Some("script-conv")
        );
        assert!(fa.get("__tc_script_code").unwrap().contains("CPHInline"));
        assert_eq!(
            fa.get("__tc_script_refs").map(String::as_str),
            Some(r#"["System.Core.dll"]"#)
        );
        assert_eq!(fa.get("__tc_method").map(String::as_str), Some("Execute"));
        assert_eq!(
            fa.get("__tc_event_source").map(String::as_str),
            Some("Twitch")
        );
        assert_eq!(
            fa.get("__tc_event_type").map(String::as_str),
            Some("CommandTriggered")
        );
        assert_eq!(fa.get("commandSource").map(String::as_str), Some("twitch"));
    }

    assert_eq!(
        res.final_args.get("numValue").map(String::as_str),
        Some("32")
    );
    assert!(!res.final_args.contains_key("toRemove"));
    assert!(!res.final_args.contains_key("__tc_ignored"));
    assert!(!res.final_args.contains_key("afterMethod"));

    let missing_res = eng
        .test_action_by_id("act-missing", HashMap::new())
        .await
        .unwrap();
    assert_eq!(missing_res.status, "error");
    assert!(missing_res.error.contains("not found in bot config"));
    eng.close().await.unwrap();
}

#[tokio::test]
async fn follow_age_broadcaster_info_lookup_and_csharp_user_args() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.csharp_scripts = vec![BotCSharpScriptDef {
        id: "cs-who".into(),
        code: "public class CPHInline { public bool Execute() => true; }".into(),
        ..Default::default()
    }];
    let mut p = BTreeMap::new();
    p.insert("script_id".into(), "cs-who".into());
    cfg.bot.actions = vec![BotActionDef {
        id: "act-followage".into(),
        name: "FollowageC#".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "sa-bi".into(),
                kind: "platform_action".into(),
                enabled: true,
                platform: "twitch".into(),
                operation: "broadcaster_info".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sa-lu".into(),
                kind: "platform_action".into(),
                enabled: true,
                platform: "twitch".into(),
                operation: "lookup_user".into(),
                target: "%arg0%".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sa-cs1".into(),
                kind: "plugin_action".into(),
                enabled: true,
                plugin_uuid: "com.mrpoundsign.towncrier.sbcompat".into(),
                plugin_action_id: "run_csharp_script".into(),
                params: p,
                ..Default::default()
            },
            BotSubActionDef {
                id: "sa-fa".into(),
                kind: "platform_action".into(),
                enabled: true,
                platform: "twitch".into(),
                operation: "follow_age".into(),
                target: "%follower%".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];

    let cs_args_self = Arc::new(Mutex::new(HashMap::<String, String>::new()));
    let cs_args_target = Arc::new(Mutex::new(HashMap::<String, String>::new()));
    let s_cb = Arc::clone(&cs_args_self);
    let t_cb = Arc::clone(&cs_args_target);
    let cfg_cb = cfg.clone();

    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            platform_action: Some(Arc::new(|req| {
                Box::pin(async move {
                    match req.operation.as_str() {
                        "broadcaster_info" => Ok(PlatformActionResult {
                            resolved_id: "111".into(),
                            resolved_user: "streamerchan".into(),
                            resolved_display: "StreamerChan".into(),
                            stream_title: "Stream Title".into(),
                            category: "Just Chatting".into(),
                            ..Default::default()
                        }),
                        "lookup_user" if req.target == "alice" => Ok(PlatformActionResult {
                            resolved_id: "222".into(),
                            resolved_user: "alice".into(),
                            resolved_display: "Alice".into(),
                            profile_image_url: "https://cdn.example/alice.png".into(),
                            description: "Just streaming".into(),
                            broadcaster_type: "partner".into(),
                            created_at: "2020-01-02T00:00:00Z".into(),
                            stream_title: "Coding Go".into(),
                            category: "Software and Game Development".into(),
                            category_id: "1469308723".into(),
                            tags: vec!["Go".into(), "CSharp".into()],
                            user_exists: Some(true),
                            ..Default::default()
                        }),
                        "follow_age" if req.target == "Alice" || req.target == "alice" => {
                            Ok(PlatformActionResult {
                                is_following: Some(true),
                                followed_at: Some(Utc::now() - Duration::days(40)),
                                ..Default::default()
                            })
                        }
                        "follow_age" => Ok(PlatformActionResult {
                            is_following: Some(false),
                            ..Default::default()
                        }),
                        _ => Ok(PlatformActionResult::default()),
                    }
                })
            })),
            run_plugin_action: Some(Arc::new(move |_uuid, _aid, args| {
                let mut cap = HashMap::new();
                for (k, v) in &args.args {
                    if let Some(Kind::StringVal(s)) = v.kind.as_ref() {
                        cap.insert(k.clone(), s.clone());
                    }
                }
                if let Some(tu) = cap.get("targetUser").cloned() {
                    *t_cb.lock() = cap;
                    let mut out = HashMap::new();
                    out.insert("follower".into(), str_val(&tu));
                    return Box::pin(async move { Ok((true, Some(ActionArgs { args: out }))) });
                }
                let u = cap.get("user").cloned().unwrap_or_default();
                *s_cb.lock() = cap;
                let mut out = HashMap::new();
                out.insert("follower".into(), str_val(&u));
                Box::pin(async move { Ok((true, Some(ActionArgs { args: out }))) })
            })),
            ..Default::default()
        },
    );

    let mut self_in = HashMap::new();
    self_in.insert("user".into(), "mrpoundsign".into());
    self_in.insert("displayName".into(), "MrPoundsign".into());
    self_in.insert("targetUser".into(), "stale".into());
    let res_self = eng
        .test_action_by_id("act-followage", self_in)
        .await
        .unwrap();
    assert_eq!(res_self.status, "completed");
    assert!(!cs_args_self.lock().contains_key("targetUser"));
    assert_eq!(
        cs_args_self.lock().get("user").map(String::as_str),
        Some("MrPoundsign")
    );
    assert_eq!(
        cs_args_self.lock().get("userName").map(String::as_str),
        Some("mrpoundsign")
    );
    assert_eq!(
        res_self.final_args.get("broadcastUser").map(String::as_str),
        Some("StreamerChan")
    );
    assert_eq!(
        res_self.final_args.get("isFollowing").map(String::as_str),
        Some("false")
    );
    assert!(!res_self.final_args.contains_key("followAgeLong"));

    let mut tgt_in = HashMap::new();
    tgt_in.insert("user".into(), "mrpoundsign".into());
    tgt_in.insert("displayName".into(), "MrPoundsign".into());
    tgt_in.insert("arg0".into(), "alice".into());
    let res_tgt = eng
        .test_action_by_id("act-followage", tgt_in)
        .await
        .unwrap();
    assert_eq!(res_tgt.status, "completed");
    assert_eq!(
        cs_args_target.lock().get("targetUser").map(String::as_str),
        Some("Alice")
    );
    assert_eq!(
        res_tgt.final_args.get("isFollowing").map(String::as_str),
        Some("true")
    );
    assert!(!res_tgt.final_args.get("followAgeLong").unwrap().is_empty());
    assert!(!res_tgt.final_args.get("followAgeShort").unwrap().is_empty());
    assert!(!res_tgt.final_args.get("followAgeDays").unwrap().is_empty());
    assert_eq!(
        res_tgt
            .final_args
            .get("targetUserProfileImageUrl")
            .map(String::as_str),
        Some("https://cdn.example/alice.png")
    );
    assert_eq!(
        res_tgt
            .final_args
            .get("targetDescription")
            .map(String::as_str),
        Some("Just streaming")
    );
    assert_eq!(
        res_tgt
            .final_args
            .get("targetIsPartner")
            .map(String::as_str),
        Some("true")
    );
    assert_eq!(
        res_tgt
            .final_args
            .get("targetIsAffiliate")
            .map(String::as_str),
        Some("false")
    );
    assert_eq!(
        res_tgt.final_args.get("game").map(String::as_str),
        Some("Software and Game Development")
    );
    assert_eq!(
        res_tgt.final_args.get("gameId").map(String::as_str),
        Some("1469308723")
    );
    assert_eq!(
        res_tgt.final_args.get("status").map(String::as_str),
        Some("Coding Go")
    );
    assert_eq!(
        res_tgt.final_args.get("tags").map(String::as_str),
        Some("Go, CSharp")
    );
    assert_eq!(
        res_tgt.final_args.get("tagsDelimited").map(String::as_str),
        Some("Go,CSharp")
    );

    let f = Utc.with_ymd_and_hms(2024, 1, 10, 12, 0, 0).unwrap();
    let n = Utc.with_ymd_and_hms(2026, 4, 24, 12, 0, 0).unwrap();
    let fa = format_follow_age_components(f, n);
    assert_eq!(fa.long_str, "2 years, 3 months, 14 days");
    assert_eq!(fa.short_str, "2y 3mo 14d");

    let f2 = Utc.with_ymd_and_hms(2026, 4, 24, 9, 15, 0).unwrap();
    let n2 = Utc.with_ymd_and_hms(2026, 4, 24, 12, 20, 0).unwrap();
    let fa2 = format_follow_age_components(f2, n2);
    assert_eq!(fa2.long_str, "3 hours, 5 minutes");
    assert_eq!(fa2.short_str, "3h 5m");
    eng.close().await.unwrap();
}
