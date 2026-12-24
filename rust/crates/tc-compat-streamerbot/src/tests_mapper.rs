use std::collections::{BTreeMap, HashSet};
use std::path::PathBuf;

use base64::engine::general_purpose::STANDARD;
use base64::Engine;
use tc_config::{
    default_bot_automation_config, BotActionDef, BotAutomationConfig, BotCommandDef, BotTimerDef,
};

use crate::decode::decode_file;
use crate::decode::decode_string;
use crate::mapper::*;

fn sel_indices(indices: &[usize]) -> Option<HashSet<usize>> {
    Some(indices.iter().copied().collect())
}

#[test]
fn normalize_template_rewrites_aliases() {
    let input = "Welcome %userName%! Target=%targetUserName%, arg0=%input0%, arg2=%input2%, esc=%rawInputEscaped%, bits=%bits%, viewers=%viewers%, scene=%currentScene%, literal 50% off, keep=%global.count%";
    let got = normalize_template(input);
    let want = "Welcome %user%! Target=%targetUser%, arg0=%arg0%, arg2=%arg2%, esc=%rawInputEscaped%, bits=%amount%, viewers=%count%, scene=%obs.scene%, literal 50% off, keep=%global.count%";
    assert_eq!(got, want);
}

#[test]
fn map_package_comprehensive() {
    let raw_json = r#"{
        "meta": {
            "version": "1.0.0",
            "name": "Comprehensive Compat Pack",
            "author": "MrPoundSign"
        },
        "data": {
            "queues": [
                {"id": "q-1", "name": "Alerts Queue", "blocking": true}
            ],
            "commands": [
                {
                    "id": "cmd-so",
                    "name": "Shoutout",
                    "enabled": false,
                    "command": "!so",
                    "commands": ["!shoutout"],
                    "location": 0,
                    "globalCooldown": 15,
                    "userCooldown": 5,
                    "permittedGroups": ["Moderators", "Broadcaster"],
                    "sources": ["TwitchChat"]
                }
            ],
            "timers": [
                {
                    "id": "tmr-1",
                    "name": "Hydrate Timer",
                    "enabled": true,
                    "interval": 900,
                    "lines": 5,
                    "onlineOnly": true,
                    "actionId": "act-reminder"
                }
            ],
            "actions": [
                {
                    "id": "act-so",
                    "name": "Shoutout Workflow",
                    "group": "Moderation",
                    "subActions": [
                        {"id": "s1", "type": "Twitch.User.SendShoutout", "data": {"userName": "%input0%"}},
                        {"id": "s2", "type": "Twitch.Chat.SendMessage", "data": {"message": "Go check out %targetUserName%!", "useBot": true}},
                        {"id": "s3", "type": "SpeakerBot.Speak", "data": {"message": "Shoutout to %targetUserName%", "voiceId": "af_bella", "speed": 1.1}},
                        {"id": "s4", "type": "Core.Globals.GlobalIncrement", "data": {"variableName": "soCount", "value": 1, "persisted": true}},
                        {"id": "s5", "type": "Core.Logic.IfElse", "data": {"input": "user", "operation": "neq", "value": ""}, "subActions": [
                            {"id": "s5a", "type": "Core.Actions.RunAction", "data": {"actionId": "act-follow"}}
                        ]}
                    ],
                    "triggers": [
                        {"id": "t1", "type": "Core.Command", "name": "!so", "commandId": "cmd-so"}
                    ]
                },
                {
                    "id": "act-follow",
                    "name": "Follow Alert + OBS",
                    "group": "Alerts",
                    "concurrent": true,
                    "subActions": [
                        {"id": "f1", "type": "OBS.SetActiveScene", "data": {"sceneName": "Alerts"}},
                        {"id": "f2", "type": "Core.Delay", "data": {"value": 2500}},
                        {"id": "f3", "type": "Core.Network.FetchURL", "data": {"method": "POST", "url": "https://example.com/hook", "body": "{\"user\":\"%userName%\"}", "variableName": "hookResp"}},
                        {"id": "f4", "type": "Core.WebSocket.Broadcast", "data": {"eventName": "follow_banner", "data": "{\"name\":\"%userName%\"}"}}
                    ],
                    "triggers": [
                        {"id": "tf1", "type": "Twitch.Follow", "name": "Twitch Follow"}
                    ]
                },
                {
                    "id": "act-reminder",
                    "name": "Hydrate Reminder",
                    "group": "Timers",
                    "subActions": [
                        {"id": "r1", "type": "Twitch.Chat.SendAnnouncement", "data": {"message": "Remember to hydrate!"}},
                        {"id": "r2", "type": "Core.Sounds.PlaySoundFromFolder", "data": {"folder": "C:\\sounds\\chimes"}}
                    ]
                },
                {
                    "id": "act-csharp",
                    "name": "Custom C# Script",
                    "group": "Advanced",
                    "subActions": [
                        {"id": "c1", "type": "Core.CSharp.ExecuteCode", "name": "Counter Script", "data": {"code": "using System;\npublic class CPHInline {\n  public bool Execute() {\n    CPH.LogInfo(\"hi\");\n    return true;\n  }\n}", "references": ["System.dll"]}}
                    ]
                },
                {
                    "id": "act-unsupported",
                    "name": "VoiceMod Switch",
                    "subActions": [
                        {"id": "u1", "type": "VoiceMod.SelectVoice", "name": "Switch VoiceMod"}
                    ]
                }
            ]
        }
    }"#;

    let pkg = decode_string(raw_json).expect("decode");
    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.summary.total_actions, 5);
    assert_eq!(res.summary.supported_actions, 2);
    assert_eq!(res.summary.partial_actions, 1);
    assert_eq!(res.summary.csharp_actions, 1);
    assert_eq!(res.summary.unsupported_actions, 1);
    assert_eq!(res.summary.total_commands, 1);
    assert_eq!(res.summary.total_triggers, 1);
    assert_eq!(res.summary.total_timers, 1);
    assert_eq!(res.summary.total_csharp_scripts, 1);

    // Shoutout action mappings.
    let so = &res.actions[0];
    assert_eq!(so.status, SupportStatus::Supported);
    assert_eq!(so.commands.len(), 1);
    assert_eq!(so.commands[0].trigger, "!so");
    assert_eq!(so.commands[0].aliases, vec!["!shoutout"]);
    assert_eq!(so.commands[0].allowed_roles, vec!["mod", "broadcaster"]);
    assert_eq!(so.action.sub_actions.len(), 5);
    assert_eq!(so.action.sub_actions[0].kind, "platform_action");
    assert_eq!(so.action.sub_actions[0].operation, "shoutout");
    assert_eq!(so.action.sub_actions[0].target, "%arg0%");
    assert_eq!(so.action.sub_actions[1].kind, "send_chat");
    assert_eq!(so.action.sub_actions[1].send_as, "bot");
    assert_eq!(so.action.sub_actions[1].text, "Go check out %targetUser%!");
    assert_eq!(so.action.sub_actions[2].kind, "speak_tts");
    assert_eq!(so.action.sub_actions[2].voice_id, "af_bella");
    assert_eq!(so.action.sub_actions[3].kind, "inc_var");
    assert_eq!(so.action.sub_actions[4].kind, "if_else");
    assert_eq!(so.action.sub_actions[4].lhs, "%user%");
    assert_eq!(so.action.sub_actions[4].then_sub_actions.len(), 1);
    assert_eq!(
        so.action.sub_actions[4].then_sub_actions[0].kind,
        "run_action"
    );

    // Follow Alert + OBS + Concurrent queue.
    let follow = &res.actions[1];
    assert_eq!(follow.status, SupportStatus::Supported);
    assert_eq!(follow.action.queue_id, "concurrent");
    assert_eq!(follow.action.sub_actions[0].kind, "obs");
    assert_eq!(follow.action.sub_actions[0].obs_operation, "set_scene");
    assert_eq!(follow.action.sub_actions[0].obs_scene, "Alerts");
    assert_eq!(follow.action.sub_actions[1].delay_ms, 2500);
    assert_eq!(follow.action.sub_actions[2].kind, "http_request");
    assert_eq!(follow.action.sub_actions[3].kind, "overlay_broadcast");
    assert_eq!(follow.triggers.len(), 1);
    assert_eq!(follow.triggers[0].source, "platform_event");
    assert_eq!(follow.triggers[0].platform, "twitch");
    assert_eq!(follow.triggers[0].event_kind, "follow");

    // Timer attachment & Partial status.
    let rem = &res.actions[2];
    assert_eq!(rem.status, SupportStatus::Partial);
    assert_eq!(rem.timers.len(), 1);
    assert_eq!(rem.timers[0].interval_seconds, 900);
    assert!(rem.timers[0].live_only);
    assert!(rem.action.sub_actions[0].as_announcement);

    // C# detection.
    let cs = &res.actions[3];
    assert_eq!(cs.status, SupportStatus::CSharp);
    assert!(cs.has_csharp);
    assert_eq!(cs.csharp_scripts.len(), 1);
    assert_eq!(cs.csharp_scripts[0].line_count, 7);
    assert!(cs.action.sub_actions.is_empty());

    let res_with_plugin = map_package(
        &pkg,
        &MapOptions {
            csharp_plugin_uuid: "com.towncrier.sb-csharp".to_string(),
        },
    );
    assert_eq!(res_with_plugin.actions[3].status, SupportStatus::Supported);
    assert_eq!(res_with_plugin.actions[3].action.sub_actions.len(), 1);
    assert_eq!(
        res_with_plugin.actions[3].action.sub_actions[0].kind,
        "plugin_action"
    );
    assert_eq!(
        res_with_plugin.actions[3].action.sub_actions[0].plugin_uuid,
        "com.towncrier.sb-csharp"
    );

    // ApplySelection collision handling, ID remapping, and normalization.
    let mut cfg = default_bot_automation_config();
    cfg.actions.push(BotActionDef {
        id: "act-follow".to_string(),
        name: "Existing Follow Action".to_string(),
        enabled: true,
        ..Default::default()
    });
    let sum = apply_selection(
        &mut cfg,
        &res,
        &ImportSelection {
            selected_action_indices: sel_indices(&[0, 1, 2, 3]),
            enable_imported_commands: true,
            enable_bot_engine: true,
            ..Default::default()
        },
    );
    assert!(cfg.enabled);
    assert_eq!(sum.actions_added, 4);
    assert_eq!(sum.commands_added, 1);
    assert_eq!(sum.triggers_added, 1);
    assert_eq!(sum.timers_added, 1);
    assert_eq!(sum.csharp_skipped, 1);
    assert_eq!(cfg.actions.len(), 5);
    assert_eq!(cfg.actions[0].name, "Existing Follow Action");

    let imported_follow_id = cfg.actions[2].id.clone();
    assert_ne!(imported_follow_id, "act-follow");
    assert_eq!(
        cfg.actions[1].sub_actions[4].then_sub_actions[0].target_action_id,
        imported_follow_id
    );
    assert_eq!(cfg.triggers[0].action_id, imported_follow_id);
    assert!(cfg.commands[0].enabled);
}

#[test]
fn sample_sb_fixture_decodes_and_maps() {
    let sample_path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("..")
        .join("..")
        .join("..")
        .join("examples")
        .join("streamerbot")
        .join("towncrier_sample.sb");
    let pkg = decode_file(&sample_path).expect("decode sample.sb");

    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.summary.total_actions, 4);
    assert!(res.summary.supported_actions >= 2);
    assert!(res.summary.partial_actions >= 1);
    assert!(res.summary.total_csharp_scripts >= 1);
}

#[test]
fn map_package_streamerbot_10x_numeric_ids_and_sbae() {
    let csharp_src =
        "using System;\npublic class CPHInline\n{\n    public bool Execute() => true;\n}";
    let byte_code = STANDARD.encode(csharp_src.as_bytes());

    let raw_json = format!(
        r#"{{
            "meta": {{"name": "SB 1.0.x Test", "author": "Tester", "version": "1.0.0"}},
            "version": 24,
            "exportedFrom": "1.0.7",
            "data": {{
                "commands": [
                    {{
                        "id": "cmd-conv",
                        "name": "Convert Cmd",
                        "enabled": false,
                        "command": "!convert\n!conv",
                        "sources": 2098177,
                        "userCooldown": 10
                    }}
                ],
                "actions": [
                    {{
                        "id": "act-conv",
                        "name": "Unit Check",
                        "group": "Tools",
                        "enabled": true,
                        "subActions": [
                            {{
                                "id": "grp-opts",
                                "type": 99900,
                                "name": "Options",
                                "weight": 0.0,
                                "subActions": [
                                    {{"id": "sa-arg", "type": 123, "weight": 0.0, "variableName": "sendAsBot", "value": true}}
                                ]
                            }},
                            {{
                                "id": "sa-cs",
                                "type": 99999,
                                "name": "Unit Script",
                                "weight": 0.0,
                                "byteCode": "{byte_code}",
                                "references": ["mscorlib.dll"]
                            }},
                            {{
                                "id": "sa-if",
                                "type": 120,
                                "input": "%rawInput%",
                                "operation": 3,
                                "value": "(?I)floz",
                                "subActions": [
                                    {{
                                        "id": "sa-then",
                                        "type": 99901,
                                        "subActions": [
                                            {{"id": "sa-msg", "type": 123, "variableName": "message", "value": "ok"}},
                                            {{"id": "sa-csm", "type": 99998, "executeCodeId": "sa-cs", "method": "SendMessageToPlatform"}},
                                            {{"id": "sa-brk", "type": 124}}
                                        ]
                                    }},
                                    {{
                                        "id": "sa-else",
                                        "type": 99902,
                                        "subActions": [
                                            {{"id": "sa-else-arg", "type": 123, "variableName": "fallback", "value": "1"}}
                                        ]
                                    }}
                                ]
                            }}
                        ],
                        "triggers": [
                            {{"id": "trg-cmd", "type": 401, "commandId": "cmd-conv", "enabled": true}}
                        ]
                    }}
                ]
            }}
        }}"#
    );

    let pkg = decode_string(&raw_json).expect("decode");
    assert_eq!(pkg.meta.streamer_bot_version, "1.0.7");

    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.summary.total_actions, 1);
    assert_eq!(res.summary.total_commands, 1);
    assert_eq!(res.summary.total_csharp_scripts, 2);

    let act = &res.actions[0];
    assert_eq!(act.status, SupportStatus::Partial);
    assert!(act.has_csharp);
    assert_eq!(act.commands.len(), 1);
    assert_eq!(act.commands[0].trigger, "!convert");
    assert_eq!(act.commands[0].aliases, vec!["!conv"]);
    assert_eq!(act.commands[0].platforms, vec!["twitch", "youtube", "kick"]);
    assert_eq!(act.trigger_reports[0].source_name, "Convert Cmd");

    assert_eq!(act.action.sub_actions.len(), 2);
    assert_eq!(act.action.sub_actions[0].kind, "set_var");
    assert_eq!(act.action.sub_actions[0].scope, "arg");
    assert_eq!(act.action.sub_actions[0].key, "sendAsBot");
    assert_eq!(act.action.sub_actions[0].value, "true");

    assert_eq!(
        act.sub_action_reports[0].source_name,
        "Options → Set Argument (sendAsBot)"
    );
    assert!(act.sub_action_reports[2].source_name.contains("If / Else"));

    let if_step = &act.action.sub_actions[1];
    assert_eq!(if_step.kind, "if_else");
    assert_eq!(if_step.operator, "regex");
    assert_eq!(if_step.rhs, "(?i)floz");
    assert_eq!(if_step.then_sub_actions.len(), 2);
    assert_eq!(if_step.then_sub_actions[0].kind, "set_var");
    assert_eq!(if_step.then_sub_actions[1].kind, "break");
    assert_eq!(if_step.else_sub_actions.len(), 1);
    assert_eq!(if_step.else_sub_actions[0].kind, "set_var");

    assert_eq!(act.csharp_scripts[0].line_count, 5);
    assert_eq!(
        act.csharp_scripts[1].sub_action_name,
        "Execute C# Method: SendMessageToPlatform"
    );

    let res_plugin = map_package(
        &pkg,
        &MapOptions {
            csharp_plugin_uuid: "com.towncrier.sb-csharp".to_string(),
        },
    );
    assert_eq!(res_plugin.actions[0].action.sub_actions.len(), 3);
    assert_eq!(
        res_plugin.actions[0].action.sub_actions[1].kind,
        "plugin_action"
    );
    assert_eq!(
        res_plugin.actions[0].action.sub_actions[1].plugin_action_id,
        "run_csharp_script"
    );
    assert_eq!(
        res_plugin.actions[0].action.sub_actions[2]
            .then_sub_actions
            .len(),
        3
    );
    assert_eq!(
        res_plugin.actions[0].action.sub_actions[2].then_sub_actions[1].kind,
        "plugin_action"
    );
    assert_eq!(
        res_plugin.actions[0].action.sub_actions[2].then_sub_actions[1].plugin_action_id,
        "run_csharp_method"
    );

    let mut cfg = default_bot_automation_config();
    let sum = apply_selection(
        &mut cfg,
        &res,
        &ImportSelection {
            selected_action_indices: sel_indices(&[0]),
            enable_imported_commands: true,
            enable_bot_engine: true,
            ..Default::default()
        },
    );
    assert_eq!(sum.actions_added, 1);
    assert_eq!(sum.commands_added, 1);
    assert_eq!(sum.scripts_added, 1);
    assert_eq!(sum.csharp_skipped, 2);
    assert_eq!(cfg.csharp_scripts.len(), 1);
    assert_eq!(cfg.csharp_scripts[0].id, "sa-cs");
    assert!(cfg.csharp_scripts[0]
        .code
        .contains("public class CPHInline"));

    let sum_plugin = apply_selection(
        &mut cfg,
        &res_plugin,
        &ImportSelection {
            selected_action_indices: sel_indices(&[0]),
            ..Default::default()
        },
    );
    assert_eq!(sum_plugin.actions_added, 1);
    assert_eq!(sum_plugin.csharp_skipped, 0);
    assert_eq!(sum_plugin.scripts_added, 0);
    assert_eq!(cfg.csharp_scripts.len(), 1);
}

#[test]
fn map_package_followage_numeric_types_21_50_51() {
    let json_export = r#"{
        "data": {
            "commands": [{"id": "cmd-fa", "name": "!followage", "enabled": false, "command": "!followage", "sources": 1}],
            "actions": [{
                "id": "act-fa",
                "name": "FollowageC#",
                "enabled": true,
                "triggers": [{"id": "tr-fa", "type": 401, "commandId": "cmd-fa", "enabled": true}],
                "subActions": [
                    {"id": "sa-21", "type": 21, "enabled": true},
                    {"id": "sa-50", "type": 50, "userLogin": "%input0%", "enabled": true},
                    {"id": "sa-51", "type": 51, "userLogin": "%follower%", "enabled": true}
                ]
            }]
        }
    }"#;
    let pkg = decode_string(json_export).expect("decode");
    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.actions.len(), 1);
    let act = &res.actions[0];
    assert_eq!(act.status, SupportStatus::Supported);
    assert_eq!(act.action.sub_actions.len(), 3);

    assert_eq!(act.action.sub_actions[0].kind, "platform_action");
    assert_eq!(act.action.sub_actions[0].platform, "twitch");
    assert_eq!(act.action.sub_actions[0].operation, "broadcaster_info");
    assert_eq!(
        act.sub_action_reports[0].source_name,
        "Twitch: Get Broadcaster Info"
    );

    assert_eq!(act.action.sub_actions[1].kind, "platform_action");
    assert_eq!(act.action.sub_actions[1].operation, "lookup_user");
    assert_eq!(act.action.sub_actions[1].target, "%arg0%");
    assert_eq!(
        act.sub_action_reports[1].source_name,
        "Twitch: Add Target Info"
    );

    assert_eq!(act.action.sub_actions[2].kind, "platform_action");
    assert_eq!(act.action.sub_actions[2].operation, "follow_age");
    assert_eq!(act.action.sub_actions[2].target, "%follower%");
    assert_eq!(
        act.sub_action_reports[2].source_name,
        "Twitch: Get Follow Age"
    );
}

#[test]
fn map_package_phase4_numeric_triggers() {
    let json_export = r#"{
        "data": {
            "actions": [{
                "id": "act-trgs",
                "name": "All Numeric Triggers",
                "enabled": true,
                "triggers": [
                    {"id": "t1", "type": 101, "name": "TwFollow", "enabled": true},
                    {"id": "t2", "type": 102, "name": "TwCheer", "minBits": 100, "enabled": true},
                    {"id": "t3", "type": 103, "name": "TwSub", "enabled": true},
                    {"id": "t4", "type": 104, "name": "TwReSub", "enabled": true},
                    {"id": "t5", "type": 106, "name": "TwGiftBomb", "enabled": true},
                    {"id": "t6", "type": 107, "name": "TwRaid", "enabled": true},
                    {"id": "t7", "type": 112, "name": "TwRedeem", "rewardId": "rw-1", "enabled": true},
                    {"id": "t8", "type": 133, "name": "TwChat", "enabled": true},
                    {"id": "t9", "type": 138, "name": "TwAnnounce", "enabled": true},
                    {"id": "t10", "type": 141, "name": "TwCharity", "enabled": true},
                    {"id": "y1", "type": 4003, "name": "YTMsg", "enabled": true},
                    {"id": "y2", "type": 4006, "name": "YTSuperChat", "enabled": true},
                    {"id": "y3", "type": 4007, "name": "YTSuperSticker", "enabled": true},
                    {"id": "y4", "type": 4008, "name": "YTSub", "enabled": true},
                    {"id": "y5", "type": 4009, "name": "YTMilestone", "enabled": true},
                    {"id": "y6", "type": 4015, "name": "YTGift", "enabled": true},
                    {"id": "k1", "type": 35010, "name": "KickChat", "enabled": true},
                    {"id": "k2", "type": 35011, "name": "KickFollow", "enabled": true},
                    {"id": "k3", "type": 35014, "name": "KickSub", "enabled": true},
                    {"id": "k4", "type": 35015, "name": "KickReSub", "enabled": true},
                    {"id": "k5", "type": 35017, "name": "KickMassGift", "enabled": true},
                    {"id": "k6", "type": 35024, "name": "KickRedeem", "enabled": true},
                    {"id": "k7", "type": 35025, "name": "KickKicks", "enabled": true},
                    {"id": "o1", "type": 14004, "name": "ObsScene", "sceneName": "Live", "enabled": true},
                    {"id": "o2", "type": 14005, "name": "ObsStreamStart", "enabled": true},
                    {"id": "o3", "type": 14007, "name": "ObsRecStart", "enabled": true},
                    {"id": "o4", "type": 14003, "name": "ObsCustom", "eventName": "VendorEvent", "enabled": true},
                    {"id": "c1", "type": 18001, "name": "MyCustom", "eventName": "overlay_ping", "enabled": true},
                    {"id": "tm1", "type": 701, "name": "Every60", "intervalSeconds": 60, "liveOnly": true, "enabled": true}
                ],
                "subActions": [{"id": "sa-c", "type": "Core.Logic.Comment", "comment": "hello", "enabled": true}]
            }]
        }
    }"#;
    let pkg = decode_string(json_export).expect("decode");
    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.actions.len(), 1);
    let act = &res.actions[0];
    assert_eq!(act.status, SupportStatus::Supported);
    assert_eq!(act.triggers.len(), 28);
    assert_eq!(act.timers.len(), 1);
    assert_eq!(act.timers[0].interval_seconds, 60);
    assert!(act.timers[0].live_only);

    assert_eq!(act.triggers[0].platform, "twitch");
    assert_eq!(act.triggers[0].event_kind, "follow");
    assert_eq!(act.triggers[1].min_amount, 100.0);
    assert_eq!(act.triggers[8].event_kind, "announcement");
    assert_eq!(act.triggers[9].event_kind, "charity_donation");
    assert_eq!(act.triggers[11].event_kind, "super_chat");
    assert_eq!(act.triggers[16].platform, "kick");
    assert_eq!(act.triggers[22].event_kind, "cheer");
    assert_eq!(act.triggers[23].source, "obs_event");
    assert_eq!(act.triggers[23].event_kind, "CurrentProgramSceneChanged");
    assert_eq!(act.triggers[23].obs_input_filter, "Live");
    assert_eq!(act.triggers[24].event_kind, "StreamStateChanged");
    assert_eq!(act.triggers[25].event_kind, "RecordStateChanged");
    assert_eq!(act.triggers[26].event_kind, "VendorEvent");
    assert_eq!(act.triggers[27].source, "plugin_trigger");
    assert_eq!(act.triggers[27].event_kind, "overlay_ping");
}

#[test]
fn map_package_phase4_sub_actions() {
    let tmpl = normalize_template("Raw=%rawInput%, uid=%userId%, game=%game%, global=~myCount~");
    assert_eq!(
        tmpl,
        "Raw=%rawInput%, uid=%userId%, game=%category%, global=~myCount~"
    );

    let csharp_src = "public class CPHInline { public bool Check() => false; }";
    let b64 = STANDARD.encode(csharp_src.as_bytes());
    let json_export = format!(
        r#"{{
            "data": {{
                "actions": [{{
                    "id": "act-p4",
                    "name": "Phase 4 Showcase",
                    "enabled": true,
                    "subActions": [
                        {{"id": "g1", "type": "Core.Globals.GlobalGet", "variableName": "score", "destinationVariable": "curScore", "enabled": true}},
                        {{"id": "g2", "type": "Core.Globals.UserGlobalGet", "variableName": "points", "destinationVariable": "uPts", "enabled": true}},
                        {{"id": "m1", "type": "Core.Arguments.Math", "destinationVariable": "nextScore", "expression": "%curScore% + 5", "enabled": true}},
                        {{"id": "r1", "type": "Core.Arguments.RandomNumber", "destinationVariable": "roll", "min": 1, "max": 20, "enabled": true}},
                        {{"id": "u1", "type": "Core.Arguments.Remove", "variableName": "tempVal", "enabled": true}},
                        {{"id": "c1", "type": "Core.Logic.Comment", "comment": "Section break", "enabled": true}},
                        {{"id": "l1", "type": "Core.System.Log", "message": "User %userName% rolled %roll%", "enabled": true}},
                        {{"id": "f1", "type": "Core.FileIO.ReadRandomLineFromFile", "filePath": "C:/quotes.txt", "variableName": "quote", "enabled": true}},
                        {{"id": "f2", "type": "Core.FileIO.WriteToFile", "filePath": "C:/log.txt", "value": "hi %userName%", "append": true, "enabled": true}},
                        {{"id": "b1", "type": "Core.Actions.SetActionState", "actionName": "Shoutout", "state": 2, "enabled": true}},
                        {{"id": "b2", "type": "Core.Groups.AddUserToGroup", "groupName": "VIPs", "userName": "%targetUserName%", "enabled": true}},
                        {{"id": "b3", "type": "Core.Actions.ClearQueue", "queueName": "Default", "enabled": true}},
                        {{"id": "d1", "type": "Discord.SendWebhook", "webhookUrl": "https://discord.com/api/webhooks/1/2", "content": "Hi %userName%", "username": "TownCrier", "enabled": true}},
                        {{
                            "id": "rg1",
                            "type": 99900,
                            "name": "Random Reply",
                            "random": true,
                            "enabled": true,
                            "subActions": [
                                {{"id": "rg-a", "type": "Twitch.Chat.SendMessage", "message": "Hello!", "weight": 3, "enabled": true}},
                                {{"id": "rg-cs", "type": 99999, "name": "CheckScript", "byteCode": "{b64}", "saveResultToVariable": true, "saveToVariable": "csResult", "weight": 2, "enabled": true}}
                            ]
                        }},
                        {{"id": "tw1", "type": "Twitch.Chat.SendAnnouncement", "message": "Live now", "color": "purple", "enabled": true}},
                        {{"id": "tw2", "type": "Twitch.Rewards.SetPaused", "rewardId": "rw-99", "paused": true, "enabled": true}},
                        {{"id": "tw3", "type": "Twitch.Chat.ClearChat", "enabled": true}},
                        {{"id": "tw4", "type": "Twitch.Chat.SlowMode", "enabled": true, "duration": 10}},
                        {{"id": "tw5", "type": "Twitch.Moderation.ShieldMode", "enabled": true}},
                        {{"id": "tw6", "type": "Twitch.Channel.RunCommercial", "length": 90, "enabled": true}},
                        {{"id": "tw7", "type": "Twitch.Channel.StartRaid", "targetUser": "%input0%", "enabled": true}},
                        {{"id": "yt1", "type": "YouTube.Broadcast.UpdateTitle", "title": "Cozy Stream", "description": "Testing", "enabled": true}},
                        {{"id": "yt2", "type": "YouTube.Broadcast.AdBreak", "duration": 45, "enabled": true}},
                        {{"id": "yt3", "type": "YouTube.Moderation.BanUser", "userName": "%targetUserName%", "enabled": true}},
                        {{"id": "kk1", "type": "Kick.Channel.AdBreak", "duration": 60, "enabled": true}},
                        {{"id": "obs1", "type": "OBS.SetPreviewScene", "sceneName": "Starting", "enabled": true}},
                        {{"id": "obs2", "type": "OBS.SetTransition", "transitionName": "Fade", "duration": 400, "enabled": true}},
                        {{"id": "obs3", "type": "OBS.SetStudioMode", "state": 1, "enabled": true}},
                        {{"id": "obs4", "type": "OBS.SetBrowserSourceUrl", "inputName": "Overlay", "url": "https://localhost:9000/%userName%", "enabled": true}},
                        {{"id": "obs5", "type": "OBS.SetTransform", "sceneName": "Main", "sourceName": "Cam", "positionX": 100, "scaleX": 0.5, "enabled": true}}
                    ]
                }}]
            }}
        }}"#
    );
    let pkg = decode_string(&json_export).expect("decode");

    let res = map_package(
        &pkg,
        &MapOptions {
            csharp_plugin_uuid: "com.mrpoundsign.towncrier.sbcompat".to_string(),
        },
    );
    assert_eq!(res.actions.len(), 1);
    let act = &res.actions[0];
    assert_eq!(act.status, SupportStatus::Supported);
    let subs = &act.action.sub_actions;
    assert_eq!(subs.len(), 30);

    assert_eq!(subs[0].value, "%global.score%");
    assert_eq!(subs[1].value, "%user.points%");
    assert_eq!(subs[2].value, "$math(%curScore% + 5)$");
    assert_eq!(subs[3].value, "%random(1,20)%");
    assert!(subs[4].delete);
    assert_eq!(subs[5].kind, "comment");
    assert_eq!(subs[6].operation, "log");
    assert_eq!(subs[6].text, "User %user% rolled %roll%");

    assert_eq!(subs[7].kind, "file_io");
    assert_eq!(subs[7].operation, "read_random_line");
    assert_eq!(subs[7].save_var, "quote");
    assert_eq!(subs[8].operation, "append_line");
    assert_eq!(subs[9].kind, "bot_control");
    assert_eq!(subs[9].operation, "set_action_enabled");
    assert_eq!(subs[9].mode, "toggle");
    assert_eq!(subs[10].operation, "add_user_to_group");
    assert_eq!(subs[10].target, "VIPs");
    assert_eq!(subs[10].key, "%targetUser%");
    assert_eq!(subs[11].operation, "resume_queue");
    assert_eq!(subs[11].mode, "clear");
    assert_eq!(subs[12].kind, "http_request");
    assert_eq!(subs[12].method, "POST");
    assert!(subs[12].body.contains("Hi %user%"));

    let rg = &subs[13];
    assert_eq!(rg.kind, "random_group");
    assert_eq!(rg.sub_actions.len(), 2);
    assert_eq!(rg.sub_actions[0].weight, 3.0);
    assert_eq!(rg.sub_actions[1].weight, 2.0);
    assert_eq!(rg.sub_actions[1].kind, "plugin_action");
    assert_eq!(
        rg.sub_actions[1]
            .params
            .get("save_result_var")
            .map(String::as_str),
        Some("csResult")
    );

    assert_eq!(subs[14].announcement_color, "purple");
    assert_eq!(subs[15].operation, "toggle_reward");
    assert_eq!(subs[15].mode, "pause");
    assert_eq!(subs[16].operation, "clear_chat");
    assert_eq!(subs[17].mode, "slow_on");
    assert_eq!(subs[17].duration_seconds, 10);
    assert_eq!(subs[18].operation, "shield_mode");
    assert_eq!(subs[19].operation, "commercial");
    assert_eq!(subs[19].duration_seconds, 90);
    assert_eq!(subs[20].operation, "raid");
    assert_eq!(subs[20].target, "%arg0%");
    assert_eq!(subs[21].platform, "youtube");
    assert_eq!(subs[21].operation, "update_broadcast");
    assert_eq!(subs[22].operation, "ad_break");
    assert_eq!(subs[23].kind, "moderate");
    assert_eq!(subs[23].platform, "youtube");
    assert_eq!(subs[24].platform, "kick");
    assert_eq!(subs[24].operation, "ad_break");

    assert_eq!(subs[25].obs_operation, "set_scene");
    assert_eq!(subs[25].obs_mode, "preview");
    assert_eq!(subs[26].obs_operation, "set_transition");
    assert_eq!(subs[26].obs_duration_ms, 400);
    assert_eq!(subs[27].obs_operation, "studio_mode");
    assert_eq!(subs[27].obs_mode, "enable");
    assert_eq!(subs[28].obs_operation, "custom_request");
    assert_eq!(subs[28].obs_request_type, "SetInputSettings");
    assert!(subs[28]
        .obs_request_data
        .contains("https://localhost:9000/%user%"));
    assert_eq!(subs[29].obs_operation, "set_transform");
    let tr = subs[29].obs_transform.as_ref().expect("obs_transform");
    assert!((tr.position_x.expect("position_x") - 100.0).abs() < 0.001);

    let mut cfg = default_bot_automation_config();
    let sum = apply_selection(
        &mut cfg,
        &res,
        &ImportSelection {
            selected_action_indices: sel_indices(&[0]),
            ..Default::default()
        },
    );
    assert_eq!(sum.actions_added, 1);
    assert_eq!(sum.csharp_skipped, 0);
    assert_eq!(cfg.csharp_scripts.len(), 1);
}

#[test]
fn map_package_phase5_twitch_helix_mappings() {
    let json_export = r##"{
        "data": {
            "actions": [{
                "id": "act-p5",
                "name": "Phase 5 Twitch Helix",
                "enabled": true,
                "subActions": [
                    {"id": "s1", "type": "Twitch.Chat.SendWhisper", "userName": "%userName%", "message": "Secret hello", "enabled": true},
                    {"id": "s2", "type": "Twitch.Moderation.WarnUser", "userName": "%targetUserName%", "reason": "No spam", "enabled": true},
                    {"id": "s3", "type": "Twitch.Moderation.AddVip", "userName": "%targetUserName%", "enabled": true},
                    {"id": "s4", "type": "Twitch.Moderation.RemoveModerator", "userName": "%targetUserName%", "enabled": true},
                    {"id": "s5", "type": "Twitch.Polls.Create", "title": "Next Game?", "choices": ["Hades", "Balatro"], "duration": 90, "enabled": true},
                    {"id": "s6", "type": "Twitch.Polls.Archive", "pollId": "poll-1", "enabled": true},
                    {"id": "s7", "type": "Twitch.Predictions.Create", "title": "Win?", "outcomes": ["Yes", "No"], "duration": 180, "enabled": true},
                    {"id": "s8", "type": "Twitch.Predictions.Resolve", "predictionId": "pred-1", "winningOutcomeId": "out-1", "enabled": true},
                    {"id": "s9", "type": "Twitch.Rewards.UpdateCost", "rewardId": "rw-1", "cost": 500, "enabled": true},
                    {"id": "s10", "type": "Twitch.Rewards.UpdateBackgroundColor", "rewardId": "rw-1", "backgroundColor": "#38BDF8", "enabled": true}
                ]
            }]
        }
    }"##;
    let pkg = decode_string(json_export).expect("decode");
    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.actions.len(), 1);
    let act = &res.actions[0];
    assert_eq!(act.status, SupportStatus::Supported);
    let subs = &act.action.sub_actions;
    assert_eq!(subs.len(), 10);

    assert_eq!(subs[0].operation, "whisper");
    assert_eq!(subs[0].target, "%user%");
    assert_eq!(subs[0].text, "Secret hello");
    assert_eq!(subs[1].operation, "warn_user");
    assert_eq!(subs[1].reason, "No spam");
    assert_eq!(subs[2].operation, "add_vip");
    assert_eq!(subs[3].operation, "remove_moderator");
    assert_eq!(subs[4].operation, "create_poll");
    assert_eq!(subs[4].channel_tags, vec!["Hades", "Balatro"]);
    assert_eq!(subs[4].duration_seconds, 90);
    assert_eq!(subs[5].operation, "end_poll");
    assert_eq!(subs[5].mode, "ARCHIVED");
    assert_eq!(subs[6].operation, "create_prediction");
    assert_eq!(subs[6].duration_seconds, 180);
    assert_eq!(subs[7].operation, "end_prediction");
    assert_eq!(subs[7].mode, "RESOLVED");
    assert_eq!(subs[7].reason, "out-1");
    assert_eq!(subs[8].operation, "update_reward");
    assert_eq!(subs[8].mode, "cost");
    assert_eq!(subs[8].duration_seconds, 500);
    assert_eq!(subs[9].mode, "color");
    assert_eq!(subs[9].value, "#38BDF8");
}

#[test]
fn map_package_numeric_global_set_122() {
    let json_export = r#"{
        "data": {
            "actions": [{
                "id": "9835733a-5c12-4566-8c27-14db3b3caea4",
                "name": "[YouTube] Member Emotes",
                "enabled": true,
                "subActions": [
                    {"id": "g-persist", "type": 122, "destination": 0, "variableName": "chatrdytcustomemotes", "persisted": true, "source": 0, "value": "%chatrdytcustomemotes%", "autoType": true, "enabled": true},
                    {"id": "g-ephem", "type": 122, "destination": 0, "variableName": "tempKey", "persisted": false, "value": "val2", "enabled": true},
                    {"id": "g-user", "type": 122, "destination": 1, "variableName": "userKey", "persisted": true, "value": "val3", "enabled": true}
                ]
            }]
        }
    }"#;
    let pkg = decode_string(json_export).expect("decode");
    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.actions.len(), 1);
    let act = &res.actions[0];
    assert_eq!(act.status, SupportStatus::Supported);
    assert_eq!(act.action.sub_actions.len(), 3);

    assert_eq!(
        act.sub_action_reports[0].source_name,
        "Set Global Variable (chatrdytcustomemotes)"
    );
    assert_eq!(act.sub_action_reports[0].status, SupportStatus::Supported);
    assert_eq!(act.action.sub_actions[0].kind, "set_var");
    assert_eq!(act.action.sub_actions[0].scope, "global_persistent");
    assert_eq!(act.action.sub_actions[0].key, "chatrdytcustomemotes");
    assert_eq!(act.action.sub_actions[0].value, "%chatrdytcustomemotes%");

    assert_eq!(act.action.sub_actions[1].scope, "global_ephemeral");
    assert_eq!(act.action.sub_actions[1].key, "tempKey");

    assert_eq!(act.action.sub_actions[2].scope, "user_persistent");
    assert_eq!(act.action.sub_actions[2].key, "userKey");
}

#[test]
fn map_package_numeric_send_message_10_and_comment_1009() {
    let cs_code = r#"public class CPHInline { public bool Execute() { CPH.SetArgument("calculatorResponse", "42"); return true; } }"#;
    let cs_b64 = STANDARD.encode(cs_code.as_bytes());
    let json_export = format!(
        r#"{{
            "meta": {{"name": "Calculator", "author": "PhaiTing", "version": "4.0.0"}},
            "version": 24,
            "exportedFrom": "1.0.7",
            "data": {{
                "commands": [
                    {{"id": "cmd-calc", "name": "Calculator", "enabled": false, "mode": 1, "command": "^=", "sources": 1}}
                ],
                "actions": [{{
                    "id": "act-calc",
                    "name": "Calculator",
                    "enabled": true,
                    "subActions": [
                        {{"id": "c-1", "type": 1009, "value": "CALCULATOR by PhaiTing", "color": "", "enabled": true, "index": 0}},
                        {{"id": "c-2", "type": 1009, "value": "  Example:\n  \"= (3 + 4) * 5\"  ", "color": "", "enabled": true, "index": 1}},
                        {{"id": "cs-1", "type": 99999, "name": "Calculator script", "byteCode": "{cs_b64}", "enabled": true, "index": 2}},
                        {{"id": "msg-1", "type": 10, "text": "@%user% %calculatorResponse%", "pin": false, "pinToStreamEnd": false, "useBot": true, "fallback": true, "enabled": true, "index": 3}}
                    ],
                    "triggers": [
                        {{"id": "trg-calc", "type": 401, "commandId": "cmd-calc", "enabled": true}}
                    ]
                }}]
            }}
        }}"#
    );

    let pkg = decode_string(&json_export).expect("decode");
    let res = map_package(
        &pkg,
        &MapOptions {
            csharp_plugin_uuid: "com.mrpoundsign.towncrier.sbcompat".to_string(),
        },
    );
    assert_eq!(res.summary.supported_actions, 1);
    assert_eq!(res.summary.partial_actions, 0);
    assert_eq!(res.summary.unsupported_actions, 0);
    assert_eq!(res.summary.unsupported_steps, 0);
    assert_eq!(res.summary.total_csharp_scripts, 1);
    assert_eq!(res.summary.total_commands, 1);

    assert_eq!(res.actions.len(), 1);
    let act = &res.actions[0];
    assert_eq!(act.status, SupportStatus::Supported);
    assert_eq!(act.action.sub_actions.len(), 4);

    assert_eq!(act.action.sub_actions[0].kind, "comment");
    assert_eq!(act.action.sub_actions[0].text, "CALCULATOR by PhaiTing");
    assert_eq!(
        act.sub_action_reports[0].source_name,
        "Comment (CALCULATOR by PhaiTing)"
    );

    assert_eq!(act.action.sub_actions[1].kind, "comment");
    assert_eq!(
        act.sub_action_reports[1].source_name,
        r#"Comment (Example: "= (3 + 4) * 5")"#
    );

    assert_eq!(act.action.sub_actions[2].kind, "plugin_action");
    assert_eq!(
        act.action.sub_actions[2].plugin_action_id,
        "run_csharp_script"
    );

    let send = &act.action.sub_actions[3];
    assert_eq!(send.kind, "send_chat");
    assert_eq!(send.platform, "twitch");
    assert_eq!(send.send_as, "bot");
    assert_eq!(send.text, "@%user% %calculatorResponse%");
    assert_eq!(
        act.sub_action_reports[3].source_name,
        "Twitch: Send Message"
    );
}

#[test]
fn map_package_unsupported_steps_summary_count() {
    let json_export = r#"{
        "data": {
            "commands": [
                {"id": "cmd-1", "name": "TestCmd", "enabled": true, "command": "!test"}
            ],
            "actions": [{
                "id": "act-mixed",
                "name": "Mixed Action",
                "enabled": true,
                "subActions": [
                    {"id": "s-ok", "type": 123, "variableName": "x", "value": "1", "enabled": true},
                    {"id": "s-unsup-1", "type": 88888, "enabled": true},
                    {"id": "s-unsup-2", "type": 88889, "enabled": true},
                    {"id": "s-if", "type": 120, "input": "%x%", "operation": "0", "value": "1", "enabled": true, "subActions": [
                        {"id": "b-then", "type": 99901, "subActions": [
                            {"id": "s-unsup-nested", "type": 88890, "enabled": true}
                        ]}
                    ]}
                ],
                "triggers": [
                    {"id": "trg-1", "type": 401, "commandId": "cmd-1", "enabled": true}
                ]
            }]
        }
    }"#;

    let pkg = decode_string(json_export).expect("decode");
    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.actions.len(), 1);
    assert_eq!(res.actions[0].status, SupportStatus::Partial);
    assert_eq!(res.summary.unsupported_actions, 0);
    assert_eq!(res.summary.unsupported_steps, 3);
}

#[test]
fn map_package_extended_sub_actions_triggers_and_timer_remapping() {
    let json_export = r#"{
        "data": {
            "timers": [
                {"id": "sb-tm-1", "name": "Hourly Shoutout", "enabled": true, "interval": 3600, "repeat": true}
            ],
            "actions": [
                {
                    "id": "act-target",
                    "name": "Target Action",
                    "enabled": true,
                    "subActions": [
                        {"id": "s-log", "type": 1020, "logLevel": 1, "message": "Timer ran for %user%", "enabled": true}
                    ],
                    "triggers": [
                        {"id": "trg-timer", "type": 701, "timerId": "sb-tm-1", "enabled": true},
                        {"id": "trg-fw", "type": 120, "enabled": true},
                        {"id": "trg-raid", "type": 159, "enabled": true}
                    ]
                },
                {
                    "id": "act-all",
                    "name": "All New SubActions",
                    "enabled": true,
                    "subActions": [
                        {"id": "s-write", "type": 3, "file": "C:/alerts/notes.txt", "text": "hello", "append": true, "enabled": true},
                        {"id": "s-run", "type": 4, "actionId": "act-target", "runImmediately": true, "enabled": true},
                        {"id": "s-tm-en", "type": 8, "timerId": "sb-tm-1", "state": 0, "enabled": true},
                        {"id": "s-tm-dis", "type": 8, "timerId": "sb-tm-1", "state": 1, "enabled": true},
                        {"id": "s-tm-tog", "type": 8, "timerId": "sb-tm-1", "state": 2, "enabled": true},
                        {"id": "s-ann", "type": 23, "text": "Hello stream!", "color": 4, "enabled": true},
                        {"id": "s-vis-show", "type": 30, "sceneName": "Main", "sourceName": "Banner", "state": 0, "enabled": true},
                        {"id": "s-vis-hide", "type": 30, "sceneName": "Main", "sourceName": "Banner", "state": 1, "enabled": true},
                        {"id": "s-vis-tog", "type": 30, "sceneName": "Main", "sourceName": "Banner", "state": 2, "enabled": true},
                        {"id": "s-strm-stop", "type": 33, "state": 0, "enabled": true},
                        {"id": "s-strm-start", "type": 33, "state": 1, "enabled": true},
                        {"id": "s-strm-tog", "type": 33, "state": 2, "enabled": true},
                        {"id": "s-browser", "type": 38, "sourceName": "AlertBox", "url": "https://example.com/%user%", "enabled": true},
                        {"id": "s-gget-def", "type": 121, "variableName": "counter", "persisted": true, "defaultValue": "42", "enabled": true},
                        {"id": "s-gget-sess", "type": 121, "variableName": "ephem", "destinationVariable": "localEphem", "persisted": false, "enabled": true},
                        {
                            "id": "s-while", "type": 128, "input": "%n%", "operation": 4, "value": "0", "enabled": true,
                            "subActions": [
                                {"id": "s-delay-dyn", "type": 1002, "value": "%waitMs%", "enabled": true}
                            ]
                        },
                        {
                            "id": "s-if-ops", "type": 120, "input": "%msg%", "operation": 7, "value": "hi", "enabled": true,
                            "subActions": [
                                {"id": "b-then", "type": 99901, "subActions": [
                                    {"id": "s-toast", "type": 1024, "title": "Alert", "message": "Toast %user%", "enabled": true}
                                ]},
                                {"id": "b-else", "type": 99902, "subActions": [
                                    {"id": "s-fexists", "type": 1039, "file": "C:/tmp/a.txt", "variableName": "fileFound", "enabled": true},
                                    {"id": "s-dexists", "type": 1040, "folder": "C:/tmp", "variableName": "dirFound", "enabled": true},
                                    {"id": "s-discord", "type": 7001, "webhookUrl": "https://discord.com/api/webhooks/1/2", "content": "Hi discord", "username": "Bot", "enabled": true}
                                ]}
                            ]
                        },
                        {"id": "s-if-neq", "type": 120, "input": "%a%", "operation": 8, "value": "b", "enabled": true},
                        {"id": "s-if-empty6", "type": 120, "input": "%a%", "operation": 6, "enabled": true},
                        {"id": "s-if-empty9", "type": 120, "input": "%a%", "operation": 9, "enabled": true}
                    ]
                }
            ]
        }
    }"#;

    let pkg = decode_string(json_export).expect("decode");
    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.summary.unsupported_steps, 0);
    assert_eq!(res.summary.unsupported_actions, 0);
    assert_eq!(res.summary.supported_actions, 2);

    let target_act = res
        .actions
        .iter()
        .find(|a| a.action.name == "Target Action")
        .expect("target action");
    let all_act = res
        .actions
        .iter()
        .find(|a| a.action.name == "All New SubActions")
        .expect("all action");

    assert_eq!(target_act.timers.len(), 1);
    assert_eq!(target_act.timers[0].name, "Hourly Shoutout");
    assert_eq!(target_act.timers[0].interval_seconds, 3600);
    assert_eq!(target_act.triggers.len(), 2);
    assert_eq!(target_act.triggers[0].event_kind, "first_words");
    assert_eq!(target_act.triggers[1].event_kind, "outgoing_raid");
    assert_eq!(target_act.action.sub_actions[0].kind, "comment");
    assert_eq!(target_act.action.sub_actions[0].operation, "log");

    let sas = &all_act.action.sub_actions;
    assert_eq!(sas.len(), 20);
    assert_eq!(sas[0].kind, "file_io");
    assert_eq!(sas[0].operation, "append_line");
    assert_eq!(sas[1].kind, "run_action");
    assert_eq!(sas[1].target_action_id, "act-target");
    assert_eq!(sas[2].kind, "bot_control");
    assert_eq!(sas[2].mode, "enable");
    assert_eq!(sas[3].mode, "disable");
    assert_eq!(sas[4].mode, "toggle");
    assert_eq!(sas[5].kind, "platform_action");
    assert_eq!(sas[5].operation, "announcement");
    assert_eq!(sas[5].announcement_color, "purple");
    assert_eq!(sas[6].obs_mode, "show");
    assert_eq!(sas[7].obs_mode, "hide");
    assert_eq!(sas[8].obs_mode, "toggle");
    assert_eq!(sas[9].obs_mode, "stop");
    assert_eq!(sas[10].obs_mode, "start");
    assert_eq!(sas[11].obs_mode, "toggle");
    assert_eq!(sas[12].obs_operation, "custom_request");
    assert_eq!(sas[12].obs_request_type, "SetInputSettings");
    assert!(sas[12]
        .obs_request_data
        .contains("https://example.com/%user%"));
    assert_eq!(sas[13].kind, "set_var");
    assert_eq!(sas[13].key, "global_counter");
    assert_eq!(sas[13].default_value, "42");
    assert_eq!(sas[13].value, "%global.counter%");
    assert_eq!(sas[14].value, "%session.ephem%");
    assert_eq!(sas[15].kind, "while");
    assert_eq!(sas[15].operator, "gt");
    assert_eq!(sas[15].sub_actions.len(), 1);
    assert_eq!(sas[15].sub_actions[0].kind, "delay");
    assert_eq!(sas[15].sub_actions[0].delay_expr, "%waitMs%");
    assert_eq!(sas[16].kind, "if_else");
    assert_eq!(sas[16].operator, "eq");
    assert!(sas[16].is_case_insensitive());
    assert_eq!(sas[16].then_sub_actions[0].kind, "notification");
    assert_eq!(sas[16].then_sub_actions[0].title, "Alert");
    assert_eq!(sas[16].else_sub_actions[0].operation, "file_exists");
    assert_eq!(sas[16].else_sub_actions[1].operation, "folder_exists");
    assert_eq!(sas[16].else_sub_actions[2].kind, "http_request");
    assert_eq!(sas[16].else_sub_actions[2].method, "POST");
    assert_eq!(sas[17].operator, "neq");
    assert!(sas[17].is_case_insensitive());
    assert_eq!(sas[18].operator, "empty");
    assert_eq!(sas[19].operator, "empty");

    assert_eq!(map_sb_while_operator("5"), "lt");

    let mut cfg = BotAutomationConfig {
        timers: vec![BotTimerDef {
            id: "sb-tm-1".to_string(),
            name: "Existing Timer".to_string(),
            ..Default::default()
        }],
        ..Default::default()
    };
    let sum = apply_selection(
        &mut cfg,
        &res,
        &ImportSelection {
            selected_action_indices: sel_indices(&[0, 1]),
            ..Default::default()
        },
    );
    assert_eq!(sum.actions_added, 2);
    assert_eq!(sum.timers_added, 1);
    assert_eq!(cfg.timers.len(), 2);
    let new_timer_id = cfg.timers[1].id.clone();
    assert_ne!(new_timer_id, "sb-tm-1");
    let remapped_target = cfg
        .actions
        .iter()
        .find(|a| a.name == "All New SubActions")
        .expect("imported all action")
        .sub_actions[2]
        .target
        .clone();
    assert_eq!(remapped_target, new_timer_id);
}

#[test]
fn map_package_comment_highlight_color_and_literal_text() {
    let json_export = r##"{
        "data": {
            "actions": [{
                "id": "act-comments",
                "name": "Comment Styling",
                "enabled": true,
                "subActions": [
                    {"id": "c-blue", "type": 1009, "value": "Example: $math(1+1)$ %user%", "color": "#0080FF", "enabled": true},
                    {"id": "c-empty", "type": 1009, "value": "Plain muted note", "color": "", "enabled": true}
                ]
            }]
        }
    }"##;

    let pkg = decode_string(json_export).expect("decode");
    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.actions.len(), 1);
    let sas = &res.actions[0].action.sub_actions;
    assert_eq!(sas.len(), 2);

    assert_eq!(sas[0].kind, "comment");
    assert_eq!(sas[0].text, "Example: $math(1+1)$ %user%");
    assert_eq!(sas[0].comment_color, "#0080ff");

    assert_eq!(sas[1].kind, "comment");
    assert_eq!(sas[1].text, "Plain muted note");
    assert_eq!(sas[1].comment_color, "");
}

#[test]
fn community_audit_numeric_sub_actions_triggers_and_remapping() {
    let json_export = r##"{
        "data": {
            "commands": [
                {"id": "cmd-1", "name": "Ping", "group": "Utility", "command": "!ping", "enabled": true}
            ],
            "actions": [
                {
                    "id": "act-target",
                    "name": "Target Action",
                    "enabled": true,
                    "subActions": [{"id": "sa-t", "type": 10, "message": "target"}]
                },
                {
                    "id": "act-audit",
                    "name": "Audit All",
                    "enabled": true,
                    "triggers": [
                        {"id": "tr-702", "type": 702, "name": "Test", "variables": {"user": "Alice", "%customArg%": "val1"}},
                        {"id": "tr-108", "type": 108},
                        {"id": "tr-111", "type": 111},
                        {"id": "tr-118", "type": 118},
                        {"id": "tr-124", "type": 124},
                        {"id": "tr-136", "type": 136},
                        {"id": "tr-139", "type": 139},
                        {"id": "tr-145", "type": 145},
                        {"id": "tr-154", "type": 154},
                        {"id": "tr-155", "type": 155},
                        {"id": "tr-173", "type": 173},
                        {"id": "tr-4017", "type": 4017},
                        {"id": "tr-35009", "type": 35009},
                        {"id": "tr-201", "type": 201},
                        {"id": "tr-1201", "type": 1201},
                        {"id": "tr-7001", "type": 7001},
                        {"id": "tr-402", "type": 402, "commandId": "cmd-1"},
                        {"id": "tr-504", "type": 504},
                        {"id": "tr-602", "type": 602},
                        {"id": "tr-803", "type": 803},
                        {"id": "tr-804", "type": 804},
                        {"id": "tr-805", "type": 805},
                        {"id": "tr-14001", "type": 14001},
                        {"id": "tr-14002", "type": 14002},
                        {"id": "tr-25009", "type": 25009}
                    ],
                    "subActions": [
                        {"id": "sa-1", "type": 1, "soundFile": "ding.wav", "volume": 0.75},
                        {"id": "sa-5", "type": 5, "file": "lines.txt", "count": 2},
                        {"id": "sa-6", "type": 6, "program": "notepad.exe", "arguments": "test.txt", "waitForExit": true},
                        {"id": "sa-9-en", "type": 9, "commandId": "cmd-1", "state": 0},
                        {"id": "sa-9-dis", "type": 9, "commandId": "cmd-1", "state": 1},
                        {"id": "sa-9-tog", "type": 9, "commandId": "cmd-1", "state": 2},
                        {"id": "sa-12-on", "type": 12, "status": 0},
                        {"id": "sa-12-off", "type": 12, "status": 1},
                        {"id": "sa-13-on", "type": 13, "status": 0},
                        {"id": "sa-13-off", "type": 13, "status": 1},
                        {"id": "sa-14-on", "type": 14, "status": 0, "duration": 15},
                        {"id": "sa-14-off", "type": 14, "status": 1},
                        {"id": "sa-16", "type": 16, "game": "Just Chatting"},
                        {"id": "sa-17", "type": 17, "description": "Boss fight"},
                        {"id": "sa-19", "type": 19, "duration": 60},
                        {"id": "sa-20", "type": 20, "displayName": "troll", "duration": 120, "reason": "spam"},
                        {"id": "sa-22", "type": 22, "count": 3},
                        {"id": "sa-24", "type": 24},
                        {"id": "sa-28-on", "type": 28, "status": 0, "duration": 43200},
                        {"id": "sa-28-off", "type": 28, "status": 1},
                        {"id": "sa-29", "type": 29, "userLogin": "friend"},
                        {"id": "sa-34", "type": 34, "sceneName": "Gaming"},
                        {"id": "sa-39", "type": 39, "sceneName": "Main", "sourceName": "Banner", "text": "Live!"},
                        {"id": "sa-43", "type": 43},
                        {"id": "sa-46", "type": 46, "raw": "{\"requestType\":\"GetVersion\",\"requestData\":{}}", "prefix": "obsRaw", "resultsToArgs": true},
                        {"id": "sa-52", "type": 52, "userLogin": "teammate"},
                        {"id": "sa-211-en", "type": 211, "groupName": "Alerts", "state": 0},
                        {"id": "sa-211-dis", "type": 211, "groupName": "Alerts", "state": 1},
                        {"id": "sa-211-tog", "type": 211, "groupName": "Alerts", "state": 2},
                        {"id": "sa-500", "type": 500, "userLogin": "raidtarget"},
                        {"id": "sa-506", "type": 506},
                        {"id": "sa-550", "type": 550, "userIndex": 2},
                        {"id": "sa-553", "type": 553, "userLogin": "alice", "groupName": "VIPs"},
                        {"id": "sa-558", "type": 558, "userLogin": "alice", "groupName": "VIPs"},
                        {"id": "sa-560", "type": 560, "text": "hi back", "replyId": "%msgId%", "preferredAccount": "bot"},
                        {"id": "sa-601", "type": 601, "alias": "en_US-amy", "message": "hello TTS"},
                        {"id": "sa-1000-rnd", "type": 1000, "quoteType": 0},
                        {"id": "sa-1000-id", "type": 1000, "quoteType": 1, "quoteId": "42"},
                        {"id": "sa-1004-en", "type": 1004, "actionId": "act-target", "state": 0},
                        {"id": "sa-1004-dis", "type": 1004, "actionId": "act-target", "state": 1},
                        {"id": "sa-1004-tog", "type": 1004, "actionId": "act-target", "state": 2},
                        {"id": "sa-1006", "type": 1006, "file": "notes.txt", "variableName": "notes"},
                        {"id": "sa-1007", "type": 1007, "url": "https://example.com/api.json", "variableName": "apiData", "parseAsJson": true},
                        {"id": "sa-1013", "type": 1013, "groupName": "Utility", "variableName": "cmds"},
                        {"id": "sa-1021", "type": 1021, "file": "notes.txt", "count": 4, "variableName": "line4"},
                        {"id": "sa-1023", "type": 1023, "title": "Reason", "prompt": "Why?", "originalText": "default", "variableName": "reason"},
                        {"id": "sa-1036", "type": 1036, "quoteId": "42"},
                        {"id": "sa-1037", "type": 1037, "quoteVariable": "newQuote"},
                        {"id": "sa-11001", "type": 11001, "buttonId": "btn-1", "title": "ON AIR", "state": 1},
                        {"id": "sa-11002", "type": 11002, "buttonId": "btn-1", "color": "#22C55E", "state": 0},
                        {"id": "sa-11008", "type": 11008, "buttonId": "btn-1", "value": "42"},
                        {"id": "sa-120-v02", "type": 120, "input": "%user%", "value": "Alice", "actionId": "act-target", "falseActionId": "00000000-0000-0000-0000-000000000000", "afterAction": 0},
                        {"id": "sa-120-nil", "type": 120, "input": "%user%", "value": "Bob", "actionId": "00000000-0000-0000-0000-000000000000", "afterAction": 1}
                    ]
                }
            ]
        }
    }"##;

    let pkg = decode_string(json_export).expect("decode");
    let res = map_package(&pkg, &MapOptions::default());
    assert_eq!(res.actions.len(), 2);
    let audit = &res.actions[1];

    let mut expected_args = BTreeMap::new();
    expected_args.insert("user".to_string(), "Alice".to_string());
    expected_args.insert("customArg".to_string(), "val1".to_string());
    assert_eq!(audit.action.test_args, expected_args);
    assert_eq!(audit.trigger_reports[0].status, SupportStatus::Supported);
    assert!(audit.trigger_reports[0]
        .target_summary
        .contains("2 test args"));

    let mut trovo_found = false;
    let mut cooldown_found = false;
    let mut obs_conn_found = false;
    let mut obs_disc_found = false;
    for tr in &audit.trigger_reports {
        assert_ne!(
            tr.status,
            SupportStatus::Unsupported,
            "unexpected unsupported trigger: {tr:?}"
        );
        if tr.source_type == "25009" {
            trovo_found = true;
            assert_eq!(tr.status, SupportStatus::Partial);
        }
    }
    for trg in &audit.triggers {
        match trg.event_kind.as_str() {
            "command_cooldown" => cooldown_found = true,
            "ObsConnected" => obs_conn_found = true,
            "ObsDisconnected" => obs_disc_found = true,
            _ => {}
        }
    }
    assert!(trovo_found);
    assert!(cooldown_found);
    assert!(obs_conn_found);
    assert!(obs_disc_found);

    let sas = &audit.action.sub_actions;
    assert_eq!(sas.len(), 53);
    assert_eq!(sas[0].kind, "play_sound");
    assert!((sas[0].sound_volume - 0.75).abs() < 0.001);
    assert_eq!(sas[1].operation, "read_random_line");
    assert_eq!(sas[1].count, 2);
    assert_eq!(sas[2].kind, "run_program");
    assert!(!sas[2].enabled);
    assert!(!sas[2].approved);
    assert_eq!(sas[3].mode, "enable");
    assert_eq!(sas[4].mode, "disable");
    assert_eq!(sas[5].mode, "toggle");
    assert_eq!(sas[6].mode, "sub_on");
    assert_eq!(sas[7].mode, "sub_off");
    assert_eq!(sas[8].mode, "emote_on");
    assert_eq!(sas[9].mode, "emote_off");
    assert_eq!(sas[10].mode, "slow_on");
    assert_eq!(sas[10].duration_seconds, 15);
    assert_eq!(sas[11].mode, "slow_off");
    assert_eq!(sas[18].mode, "follower_on");
    assert_eq!(sas[18].duration_seconds, 43200);
    assert_eq!(sas[19].mode, "follower_off");
    assert_eq!(sas[24].obs_request_type, "GetVersion");
    assert_eq!(sas[24].prefix, "obsRaw");
    assert!(sas[24].parse_json);
    assert_eq!(sas[26].mode, "enable");
    assert_eq!(sas[27].mode, "disable");
    assert_eq!(sas[28].mode, "toggle");
    assert_eq!(sas[33].operation, "user_in_group");
    assert_eq!(sas[34].reply_to_message_id, "%messageId%");
    assert_eq!(sas[34].send_as, "bot");
    assert_eq!(sas[35].kind, "speak_tts");
    assert_eq!(sas[35].voice_id, "en_US-amy");
    assert_eq!(sas[36].kind, "quote");
    assert_eq!(sas[36].mode, "random");
    assert_eq!(sas[37].mode, "by_id");
    assert_eq!(sas[37].value, "42");
    assert_eq!(sas[38].mode, "enable");
    assert_eq!(sas[39].mode, "disable");
    assert_eq!(sas[40].mode, "toggle");
    assert_eq!(sas[42].kind, "http_request");
    assert!(sas[42].parse_json);
    assert_eq!(sas[43].operation, "get_commands");
    assert_eq!(sas[44].value, "4");
    assert_eq!(sas[45].kind, "input_dialog");
    assert_eq!(sas[45].default_value, "default");
    assert_eq!(sas[46].operation, "delete");
    assert_eq!(sas[47].operation, "add");
    assert_eq!(sas[48].kind, "deck_visual");
    assert_eq!(sas[48].deck_visual.as_ref().expect("dv").title, "ON AIR");
    assert_eq!(
        sas[49].deck_visual.as_ref().expect("dv").background_color,
        "#22C55E"
    );
    assert_eq!(sas[50].deck_visual.as_ref().expect("dv").subtitle, "42");

    let if_v02 = &sas[51];
    assert_eq!(if_v02.then_sub_actions.len(), 2);
    assert_eq!(if_v02.then_sub_actions[0].kind, "run_action");
    assert_eq!(if_v02.then_sub_actions[0].target_action_id, "act-target");
    assert_eq!(if_v02.then_sub_actions[1].kind, "break");
    assert!(if_v02.else_sub_actions.is_empty());

    let if_nil = &sas[52];
    assert!(if_nil.then_sub_actions.is_empty());
    assert!(if_nil.else_sub_actions.is_empty());

    let mut cfg = BotAutomationConfig {
        actions: vec![BotActionDef {
            id: "act-target".to_string(),
            name: "Collision Act".to_string(),
            ..Default::default()
        }],
        commands: vec![BotCommandDef {
            id: "cmd-1".to_string(),
            name: "Collision Cmd".to_string(),
            ..Default::default()
        }],
        ..Default::default()
    };
    apply_selection(
        &mut cfg,
        &res,
        &ImportSelection {
            selected_action_indices: sel_indices(&[0, 1]),
            include_standalone_commands: true,
            ..Default::default()
        },
    );
    let new_target_act_id = cfg
        .actions
        .iter()
        .find(|a| a.name == "Target Action")
        .expect("Target Action")
        .id
        .clone();
    let new_cmd_id = cfg
        .commands
        .iter()
        .find(|c| c.name == "Ping")
        .expect("Ping")
        .id
        .clone();
    assert_ne!(new_target_act_id, "act-target");
    assert_ne!(new_cmd_id, "cmd-1");
    let audit_imported = cfg
        .actions
        .iter()
        .find(|a| a.name == "Audit All")
        .expect("Audit All");
    assert_eq!(audit_imported.sub_actions[3].target, new_cmd_id);
    assert_eq!(audit_imported.sub_actions[38].target, new_target_act_id);
}
