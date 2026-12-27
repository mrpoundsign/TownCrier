package streamerbot

import (
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestNormalizeTemplate(t *testing.T) {
	in := "Welcome %userName%! Target=%targetUserName%, arg0=%input0%, arg2=%input2%, esc=%rawInputEscaped%, bits=%bits%, viewers=%viewers%, scene=%currentScene%, literal 50% off, keep=%global.count%"
	got := NormalizeTemplate(in)
	want := "Welcome %user%! Target=%targetUser%, arg0=%arg0%, arg2=%arg2%, esc=%rawInputEscaped%, bits=%amount%, viewers=%count%, scene=%obs.scene%, literal 50% off, keep=%global.count%"
	require.Equal(t, want, got)
}

func TestMapPackageComprehensive(t *testing.T) {
	rawJSON := `{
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
	}`

	pkg, err := DecodeString(rawJSON)
	require.NoError(t, err)

	res := MapPackage(pkg, MapOptions{})
	require.Equal(t, 5, res.Summary.TotalActions)
	require.Equal(t, 2, res.Summary.SupportedActions)
	require.Equal(t, 1, res.Summary.PartialActions)
	require.Equal(t, 1, res.Summary.CSharpActions)
	require.Equal(t, 1, res.Summary.UnsupportedActions)
	require.Equal(t, 1, res.Summary.TotalCommands)
	require.Equal(t, 1, res.Summary.TotalTriggers)
	require.Equal(t, 1, res.Summary.TotalTimers)
	require.Equal(t, 1, res.Summary.TotalCSharpScripts)

	// Verify Shoutout action mappings.
	so := res.Actions[0]
	require.Equal(t, StatusSupported, so.Status)
	require.Len(t, so.Commands, 1)
	require.Equal(t, "!so", so.Commands[0].Trigger)
	require.Equal(t, []string{"!shoutout"}, so.Commands[0].Aliases)
	require.Equal(t, []string{"mod", "broadcaster"}, so.Commands[0].AllowedRoles)
	require.Len(t, so.Action.SubActions, 5)
	require.Equal(t, "platform_action", so.Action.SubActions[0].Kind)
	require.Equal(t, "shoutout", so.Action.SubActions[0].Operation)
	require.Equal(t, "%arg0%", so.Action.SubActions[0].Target)
	require.Equal(t, "send_chat", so.Action.SubActions[1].Kind)
	require.Equal(t, "bot", so.Action.SubActions[1].SendAs)
	require.Equal(t, "Go check out %targetUser%!", so.Action.SubActions[1].Text)
	require.Equal(t, "speak_tts", so.Action.SubActions[2].Kind)
	require.Equal(t, "af_bella", so.Action.SubActions[2].VoiceID)
	require.Equal(t, "inc_var", so.Action.SubActions[3].Kind)
	require.Equal(t, "if_else", so.Action.SubActions[4].Kind)
	require.Equal(t, "%user%", so.Action.SubActions[4].LHS)
	require.Len(t, so.Action.SubActions[4].ThenSubActions, 1)
	require.Equal(t, "run_action", so.Action.SubActions[4].ThenSubActions[0].Kind)

	// Verify Follow Alert + OBS + Concurrent queue.
	follow := res.Actions[1]
	require.Equal(t, StatusSupported, follow.Status)
	require.Equal(t, "concurrent", follow.Action.QueueID)
	require.Equal(t, "obs", follow.Action.SubActions[0].Kind)
	require.Equal(t, "set_scene", follow.Action.SubActions[0].OBSOperation)
	require.Equal(t, "Alerts", follow.Action.SubActions[0].OBSScene)
	require.Equal(t, 2500, follow.Action.SubActions[1].DelayMs)
	require.Equal(t, "http_request", follow.Action.SubActions[2].Kind)
	require.Equal(t, "overlay_broadcast", follow.Action.SubActions[3].Kind)
	require.Len(t, follow.Triggers, 1)
	require.Equal(t, "platform_event", follow.Triggers[0].Source)
	require.Equal(t, "twitch", follow.Triggers[0].Platform)
	require.Equal(t, "follow", follow.Triggers[0].EventKind)

	// Verify Timer attachment & Partial status.
	rem := res.Actions[2]
	require.Equal(t, StatusPartial, rem.Status)
	require.Len(t, rem.Timers, 1)
	require.Equal(t, 900, rem.Timers[0].IntervalSeconds)
	require.True(t, rem.Timers[0].LiveOnly)
	require.True(t, rem.Action.SubActions[0].AsAnnouncement)

	// Verify C# detection (without plugin UUID vs with plugin UUID).
	cs := res.Actions[3]
	require.Equal(t, StatusCSharp, cs.Status)
	require.True(t, cs.HasCSharp)
	require.Len(t, cs.CSharpScripts, 1)
	require.Equal(t, 7, cs.CSharpScripts[0].LineCount)
	require.Empty(t, cs.Action.SubActions)

	resWithPlugin := MapPackage(pkg, MapOptions{CSharpPluginUUID: "com.towncrier.sb-csharp"})
	require.Equal(t, StatusSupported, resWithPlugin.Actions[3].Status)
	require.Len(t, resWithPlugin.Actions[3].Action.SubActions, 1)
	require.Equal(t, "plugin_action", resWithPlugin.Actions[3].Action.SubActions[0].Kind)
	require.Equal(t, "com.towncrier.sb-csharp", resWithPlugin.Actions[3].Action.SubActions[0].PluginUUID)

	// Verify ApplySelection collision handling, ID remapping, and normalization.
	cfg := config.DefaultBotAutomationConfig()
	cfg.Actions = append(cfg.Actions, config.BotActionDef{
		ID:      "act-follow",
		Name:    "Existing Follow Action",
		Enabled: true,
	})
	sum := ApplySelection(&cfg, res, ImportSelection{
		SelectedActionIndices:  map[int]bool{0: true, 1: true, 2: true, 3: true},
		EnableImportedCommands: true,
		EnableBotEngine:        true,
	})
	require.True(t, cfg.Enabled)
	require.Equal(t, 4, sum.ActionsAdded)
	require.Equal(t, 1, sum.CommandsAdded)
	require.Equal(t, 1, sum.TriggersAdded)
	require.Equal(t, 1, sum.TimersAdded)
	require.Equal(t, 1, sum.CSharpSkipped)
	require.Len(t, cfg.Actions, 5)
	require.Equal(t, "Existing Follow Action", cfg.Actions[0].Name)

	// The remapped RunAction target inside Shoutout's If/Else Then branch must point to the collision-free follow ID.
	importedFollowID := cfg.Actions[2].ID
	require.NotEqual(t, "act-follow", importedFollowID)
	require.Equal(t, importedFollowID, cfg.Actions[1].SubActions[4].ThenSubActions[0].TargetActionID)
	require.Equal(t, importedFollowID, cfg.Triggers[0].ActionID)
	require.True(t, cfg.Commands[0].Enabled)
}

func TestSampleSBFixtureDecodesAndMaps(t *testing.T) {
	samplePath := filepath.Join("..", "..", "..", "examples", "streamerbot", "towncrier_sample.sb")
	pkg, err := DecodeFile(samplePath)
	require.NoError(t, err)

	res := MapPackage(pkg, MapOptions{})
	require.Equal(t, 4, res.Summary.TotalActions)
	require.GreaterOrEqual(t, res.Summary.SupportedActions, 2)
	require.GreaterOrEqual(t, res.Summary.PartialActions, 1)
	require.GreaterOrEqual(t, res.Summary.TotalCSharpScripts, 1)
}

func TestMapPackageStreamerBot10xNumericIDsAndSBAE(t *testing.T) {
	csharpSrc := "using System;\npublic class CPHInline\n{\n    public bool Execute() => true;\n}"
	byteCode := base64.StdEncoding.EncodeToString([]byte(csharpSrc))

	rawJSON := `{
		"meta": {"name": "SB 1.0.x Test", "author": "Tester", "version": "1.0.0"},
		"version": 24,
		"exportedFrom": "1.0.7",
		"data": {
			"commands": [
				{
					"id": "cmd-conv",
					"name": "Convert Cmd",
					"enabled": false,
					"command": "!convert\n!conv",
					"sources": 2098177,
					"userCooldown": 10
				}
			],
			"actions": [
				{
					"id": "act-conv",
					"name": "Unit Check",
					"group": "Tools",
					"enabled": true,
					"subActions": [
						{
							"id": "grp-opts",
							"type": 99900,
							"name": "Options",
							"weight": 0.0,
							"subActions": [
								{"id": "sa-arg", "type": 123, "weight": 0.0, "variableName": "sendAsBot", "value": true}
							]
						},
						{
							"id": "sa-cs",
							"type": 99999,
							"name": "Unit Script",
							"weight": 0.0,
							"byteCode": "` + byteCode + `",
							"references": ["mscorlib.dll"]
						},
						{
							"id": "sa-if",
							"type": 120,
							"input": "%rawInput%",
							"operation": 3,
							"value": "(?I)floz",
							"subActions": [
								{
									"id": "sa-then",
									"type": 99901,
									"subActions": [
										{"id": "sa-msg", "type": 123, "variableName": "message", "value": "ok"},
										{"id": "sa-csm", "type": 99998, "executeCodeId": "sa-cs", "method": "SendMessageToPlatform"},
										{"id": "sa-brk", "type": 124}
									]
								},
								{
									"id": "sa-else",
									"type": 99902,
									"subActions": [
										{"id": "sa-else-arg", "type": 123, "variableName": "fallback", "value": "1"}
									]
								}
							]
						}
					],
					"triggers": [
						{"id": "trg-cmd", "type": 401, "commandId": "cmd-conv", "enabled": true}
					]
				}
			]
		}
	}`

	pkg, err := DecodeString(rawJSON)
	require.NoError(t, err)
	require.Equal(t, "1.0.7", pkg.Meta.StreamerBotVersion)

	res := MapPackage(pkg, MapOptions{})
	require.Equal(t, 1, res.Summary.TotalActions)
	require.Equal(t, 1, res.Summary.TotalCommands)
	require.Equal(t, 2, res.Summary.TotalCSharpScripts)

	act := res.Actions[0]
	require.Equal(t, StatusPartial, act.Status)
	require.True(t, act.HasCSharp)
	require.Len(t, act.Commands, 1)
	require.Equal(t, "!convert", act.Commands[0].Trigger)
	require.Equal(t, []string{"!conv"}, act.Commands[0].Aliases)
	require.Equal(t, []string{"twitch", "youtube", "kick"}, act.Commands[0].Platforms)
	require.Equal(t, "Convert Cmd", act.TriggerReports[0].SourceName)

	// Flattened 99900 group yields: sa-arg (set_var), sa-cs (skipped C#), sa-if (if_else).
	require.Len(t, act.Action.SubActions, 2)
	require.Equal(t, "set_var", act.Action.SubActions[0].Kind)
	require.Equal(t, "arg", act.Action.SubActions[0].Scope)
	require.Equal(t, "sendAsBot", act.Action.SubActions[0].Key)
	require.Equal(t, "true", act.Action.SubActions[0].Value)

	// Verify friendly step names (no raw numeric IDs like "123").
	require.Equal(t, "Options → Set Argument (sendAsBot)", act.SubActionReports[0].SourceName)
	require.Contains(t, act.SubActionReports[2].SourceName, "If / Else")

	ifStep := act.Action.SubActions[1]
	require.Equal(t, "if_else", ifStep.Kind)
	require.Equal(t, "regex", ifStep.Operator)
	require.Equal(t, "(?i)floz", ifStep.RHS)
	require.Len(t, ifStep.ThenSubActions, 2) // set_var + break (99998 skipped)
	require.Equal(t, "set_var", ifStep.ThenSubActions[0].Kind)
	require.Equal(t, "break", ifStep.ThenSubActions[1].Kind)
	require.Len(t, ifStep.ElseSubActions, 1)
	require.Equal(t, "set_var", ifStep.ElseSubActions[0].Kind)

	// Verify decoded C# byteCode line count and C# method detection.
	require.Equal(t, 5, act.CSharpScripts[0].LineCount)
	require.Equal(t, "Execute C# Method: SendMessageToPlatform", act.CSharpScripts[1].SubActionName)

	// Verify CSharpPluginUUID binds both 99999 and 99998.
	resPlugin := MapPackage(pkg, MapOptions{CSharpPluginUUID: "com.towncrier.sb-csharp"})
	require.Len(t, resPlugin.Actions[0].Action.SubActions, 3)
	require.Equal(t, "plugin_action", resPlugin.Actions[0].Action.SubActions[1].Kind)
	require.Equal(t, "run_csharp_script", resPlugin.Actions[0].Action.SubActions[1].PluginActionID)
	require.Len(t, resPlugin.Actions[0].Action.SubActions[2].ThenSubActions, 3)
	require.Equal(t, "plugin_action", resPlugin.Actions[0].Action.SubActions[2].ThenSubActions[1].Kind)
	require.Equal(t, "run_csharp_method", resPlugin.Actions[0].Action.SubActions[2].ThenSubActions[1].PluginActionID)

	// Verify ApplySelection counts both skipped C# entries when no plugin is bound, and still persists script source.
	cfg := config.DefaultBotAutomationConfig()
	sum := ApplySelection(&cfg, res, ImportSelection{
		SelectedActionIndices:  map[int]bool{0: true},
		EnableImportedCommands: true,
		EnableBotEngine:        true,
	})
	require.Equal(t, 1, sum.ActionsAdded)
	require.Equal(t, 1, sum.CommandsAdded)
	require.Equal(t, 1, sum.ScriptsAdded)
	require.Equal(t, 2, sum.CSharpSkipped)
	require.Len(t, cfg.CSharpScripts, 1)
	require.Equal(t, "sa-cs", cfg.CSharpScripts[0].ID)
	require.Contains(t, cfg.CSharpScripts[0].Code, "public class CPHInline")

	// Applying bound plugin result binds sub-actions cleanly without duplicating CSharpScripts.
	sumPlugin := ApplySelection(&cfg, resPlugin, ImportSelection{
		SelectedActionIndices: map[int]bool{0: true},
	})
	require.Equal(t, 1, sumPlugin.ActionsAdded)
	require.Equal(t, 0, sumPlugin.CSharpSkipped)
	require.Equal(t, 0, sumPlugin.ScriptsAdded)
	require.Len(t, cfg.CSharpScripts, 1)
}

func TestMapPackageFollowageNumericTypes21_50_51(t *testing.T) {
	t.Parallel()
	jsonExport := `{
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
	}`
	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)
	res := MapPackage(pkg, MapOptions{})
	require.Len(t, res.Actions, 1)
	act := res.Actions[0]
	require.Equal(t, StatusSupported, act.Status)
	require.Len(t, act.Action.SubActions, 3)

	require.Equal(t, "platform_action", act.Action.SubActions[0].Kind)
	require.Equal(t, "twitch", act.Action.SubActions[0].Platform)
	require.Equal(t, "broadcaster_info", act.Action.SubActions[0].Operation)
	require.Equal(t, "Twitch: Get Broadcaster Info", act.SubActionReports[0].SourceName)

	require.Equal(t, "platform_action", act.Action.SubActions[1].Kind)
	require.Equal(t, "lookup_user", act.Action.SubActions[1].Operation)
	require.Equal(t, "%arg0%", act.Action.SubActions[1].Target)
	require.Equal(t, "Twitch: Add Target Info", act.SubActionReports[1].SourceName)

	require.Equal(t, "platform_action", act.Action.SubActions[2].Kind)
	require.Equal(t, "follow_age", act.Action.SubActions[2].Operation)
	require.Equal(t, "%follower%", act.Action.SubActions[2].Target)
	require.Equal(t, "Twitch: Get Follow Age", act.SubActionReports[2].SourceName)
}

func TestMapPackagePhase4NumericTriggers(t *testing.T) {
	t.Parallel()
	jsonExport := `{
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
	}`
	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)
	res := MapPackage(pkg, MapOptions{})
	require.Len(t, res.Actions, 1)
	act := res.Actions[0]
	require.Equal(t, StatusSupported, act.Status)
	require.Len(t, act.Triggers, 28)
	require.Len(t, act.Timers, 1)
	require.Equal(t, 60, act.Timers[0].IntervalSeconds)
	require.True(t, act.Timers[0].LiveOnly)

	// Verify key platform, OBS, and custom trigger mappings.
	require.Equal(t, "twitch", act.Triggers[0].Platform)
	require.Equal(t, "follow", act.Triggers[0].EventKind)
	require.Equal(t, float64(100), act.Triggers[1].MinAmount)
	require.Equal(t, "announcement", act.Triggers[8].EventKind)
	require.Equal(t, "charity_donation", act.Triggers[9].EventKind)
	require.Equal(t, "super_chat", act.Triggers[11].EventKind)
	require.Equal(t, "kick", act.Triggers[16].Platform)
	require.Equal(t, "cheer", act.Triggers[22].EventKind)
	require.Equal(t, "obs_event", act.Triggers[23].Source)
	require.Equal(t, "CurrentProgramSceneChanged", act.Triggers[23].EventKind)
	require.Equal(t, "Live", act.Triggers[23].OBSInputFilter)
	require.Equal(t, "StreamStateChanged", act.Triggers[24].EventKind)
	require.Equal(t, "RecordStateChanged", act.Triggers[25].EventKind)
	require.Equal(t, "VendorEvent", act.Triggers[26].EventKind)
	require.Equal(t, "plugin_trigger", act.Triggers[27].Source)
	require.Equal(t, "overlay_ping", act.Triggers[27].EventKind)
}

func TestMapPackagePhase4SubActions(t *testing.T) {
	t.Parallel()
	tmpl := NormalizeTemplate("Raw=%rawInput%, uid=%userId%, game=%game%, global=~myCount~")
	require.Equal(t, "Raw=%rawInput%, uid=%userId%, game=%category%, global=~myCount~", tmpl)

	csharpSrc := "public class CPHInline { public bool Check() => false; }"
	b64 := base64.StdEncoding.EncodeToString([]byte(csharpSrc))
	jsonExport := `{
		"data": {
			"actions": [{
				"id": "act-p4",
				"name": "Phase 4 Showcase",
				"enabled": true,
				"subActions": [
					{"id": "g1", "type": "Core.Globals.GlobalGet", "variableName": "score", "destinationVariable": "curScore", "enabled": true},
					{"id": "g2", "type": "Core.Globals.UserGlobalGet", "variableName": "points", "destinationVariable": "uPts", "enabled": true},
					{"id": "m1", "type": "Core.Arguments.Math", "destinationVariable": "nextScore", "expression": "%curScore% + 5", "enabled": true},
					{"id": "r1", "type": "Core.Arguments.RandomNumber", "destinationVariable": "roll", "min": 1, "max": 20, "enabled": true},
					{"id": "u1", "type": "Core.Arguments.Remove", "variableName": "tempVal", "enabled": true},
					{"id": "c1", "type": "Core.Logic.Comment", "comment": "Section break", "enabled": true},
					{"id": "l1", "type": "Core.System.Log", "message": "User %userName% rolled %roll%", "enabled": true},
					{"id": "f1", "type": "Core.FileIO.ReadRandomLineFromFile", "filePath": "C:/quotes.txt", "variableName": "quote", "enabled": true},
					{"id": "f2", "type": "Core.FileIO.WriteToFile", "filePath": "C:/log.txt", "value": "hi %userName%", "append": true, "enabled": true},
					{"id": "b1", "type": "Core.Actions.SetActionState", "actionName": "Shoutout", "state": 2, "enabled": true},
					{"id": "b2", "type": "Core.Groups.AddUserToGroup", "groupName": "VIPs", "userName": "%targetUserName%", "enabled": true},
					{"id": "b3", "type": "Core.Actions.ClearQueue", "queueName": "Default", "enabled": true},
					{"id": "d1", "type": "Discord.SendWebhook", "webhookUrl": "https://discord.com/api/webhooks/1/2", "content": "Hi %userName%", "username": "TownCrier", "enabled": true},
					{
						"id": "rg1",
						"type": 99900,
						"name": "Random Reply",
						"random": true,
						"enabled": true,
						"subActions": [
							{"id": "rg-a", "type": "Twitch.Chat.SendMessage", "message": "Hello!", "weight": 3, "enabled": true},
							{"id": "rg-cs", "type": 99999, "name": "CheckScript", "byteCode": "` + b64 + `", "saveResultToVariable": true, "saveToVariable": "csResult", "weight": 2, "enabled": true}
						]
					},
					{"id": "tw1", "type": "Twitch.Chat.SendAnnouncement", "message": "Live now", "color": "purple", "enabled": true},
					{"id": "tw2", "type": "Twitch.Rewards.SetPaused", "rewardId": "rw-99", "paused": true, "enabled": true},
					{"id": "tw3", "type": "Twitch.Chat.ClearChat", "enabled": true},
					{"id": "tw4", "type": "Twitch.Chat.SlowMode", "enabled": true, "duration": 10},
					{"id": "tw5", "type": "Twitch.Moderation.ShieldMode", "enabled": true},
					{"id": "tw6", "type": "Twitch.Channel.RunCommercial", "length": 90, "enabled": true},
					{"id": "tw7", "type": "Twitch.Channel.StartRaid", "targetUser": "%input0%", "enabled": true},
					{"id": "yt1", "type": "YouTube.Broadcast.UpdateTitle", "title": "Cozy Stream", "description": "Testing", "enabled": true},
					{"id": "yt2", "type": "YouTube.Broadcast.AdBreak", "duration": 45, "enabled": true},
					{"id": "yt3", "type": "YouTube.Moderation.BanUser", "userName": "%targetUserName%", "enabled": true},
					{"id": "kk1", "type": "Kick.Channel.AdBreak", "duration": 60, "enabled": true},
					{"id": "obs1", "type": "OBS.SetPreviewScene", "sceneName": "Starting", "enabled": true},
					{"id": "obs2", "type": "OBS.SetTransition", "transitionName": "Fade", "duration": 400, "enabled": true},
					{"id": "obs3", "type": "OBS.SetStudioMode", "state": 1, "enabled": true},
					{"id": "obs4", "type": "OBS.SetBrowserSourceUrl", "inputName": "Overlay", "url": "https://localhost:9000/%userName%", "enabled": true},
					{"id": "obs5", "type": "OBS.SetTransform", "sceneName": "Main", "sourceName": "Cam", "positionX": 100, "scaleX": 0.5, "enabled": true}
				]
			}]
		}
	}`
	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)

	res := MapPackage(pkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	require.Len(t, res.Actions, 1)
	act := res.Actions[0]
	require.Equal(t, StatusSupported, act.Status)
	subs := act.Action.SubActions
	require.Len(t, subs, 30)

	// Globals/Math/Random/Remove/Comment/Log
	require.Equal(t, "%global.score%", subs[0].Value)
	require.Equal(t, "%user.points%", subs[1].Value)
	require.Equal(t, "$math(%curScore% + 5)$", subs[2].Value)
	require.Equal(t, "%random(1,20)%", subs[3].Value)
	require.True(t, subs[4].Delete)
	require.Equal(t, "comment", subs[5].Kind)
	require.Equal(t, "log", subs[6].Operation)
	require.Equal(t, "User %user% rolled %roll%", subs[6].Text)

	// FileIO + BotControl + Discord
	require.Equal(t, "file_io", subs[7].Kind)
	require.Equal(t, "read_random_line", subs[7].Operation)
	require.Equal(t, "quote", subs[7].SaveVar)
	require.Equal(t, "append_line", subs[8].Operation)
	require.Equal(t, "bot_control", subs[9].Kind)
	require.Equal(t, "set_action_enabled", subs[9].Operation)
	require.Equal(t, "toggle", subs[9].Mode)
	require.Equal(t, "add_user_to_group", subs[10].Operation)
	require.Equal(t, "VIPs", subs[10].Target)
	require.Equal(t, "%targetUser%", subs[10].Key)
	require.Equal(t, "resume_queue", subs[11].Operation)
	require.Equal(t, "clear", subs[11].Mode)
	require.Equal(t, "http_request", subs[12].Kind)
	require.Equal(t, "POST", subs[12].Method)
	require.Contains(t, subs[12].Body, "Hi %user%")

	// Random group + weights + C# save_result_var + remapping
	rg := subs[13]
	require.Equal(t, "random_group", rg.Kind)
	require.Len(t, rg.SubActions, 2)
	require.Equal(t, float64(3), rg.SubActions[0].Weight)
	require.Equal(t, float64(2), rg.SubActions[1].Weight)
	require.Equal(t, "plugin_action", rg.SubActions[1].Kind)
	require.Equal(t, "csResult", rg.SubActions[1].Params["save_result_var"])

	// Platform actions + moderation
	require.Equal(t, "purple", subs[14].AnnouncementColor)
	require.Equal(t, "toggle_reward", subs[15].Operation)
	require.Equal(t, "pause", subs[15].Mode)
	require.Equal(t, "clear_chat", subs[16].Operation)
	require.Equal(t, "slow_on", subs[17].Mode)
	require.Equal(t, 10, subs[17].DurationSeconds)
	require.Equal(t, "shield_mode", subs[18].Operation)
	require.Equal(t, "commercial", subs[19].Operation)
	require.Equal(t, 90, subs[19].DurationSeconds)
	require.Equal(t, "raid", subs[20].Operation)
	require.Equal(t, "%arg0%", subs[20].Target)
	require.Equal(t, "youtube", subs[21].Platform)
	require.Equal(t, "update_broadcast", subs[21].Operation)
	require.Equal(t, "ad_break", subs[22].Operation)
	require.Equal(t, "moderate", subs[23].Kind)
	require.Equal(t, "youtube", subs[23].Platform)
	require.Equal(t, "kick", subs[24].Platform)
	require.Equal(t, "ad_break", subs[24].Operation)

	// OBS v5
	require.Equal(t, "set_scene", subs[25].OBSOperation)
	require.Equal(t, "preview", subs[25].OBSMode)
	require.Equal(t, "set_transition", subs[26].OBSOperation)
	require.Equal(t, 400, subs[26].OBSDurationMs)
	require.Equal(t, "studio_mode", subs[27].OBSOperation)
	require.Equal(t, "enable", subs[27].OBSMode)
	require.Equal(t, "custom_request", subs[28].OBSOperation)
	require.Equal(t, "SetInputSettings", subs[28].OBSRequestType)
	require.Contains(t, subs[28].OBSRequestData, "https://localhost:9000/%user%")
	require.Equal(t, "set_transform", subs[29].OBSOperation)
	require.NotNil(t, subs[29].OBSTransform)
	require.InDelta(t, 100.0, *subs[29].OBSTransform.PositionX, 0.001)

	// Verify ApplySelection remaps nested random_group C# IDs properly.
	cfg := config.DefaultBotAutomationConfig()
	sum := ApplySelection(&cfg, res, ImportSelection{SelectedActionIndices: map[int]bool{0: true}})
	require.Equal(t, 1, sum.ActionsAdded)
	require.Equal(t, 0, sum.CSharpSkipped)
	require.Len(t, cfg.CSharpScripts, 1)
}

func TestMapPackagePhase5TwitchHelixMappings(t *testing.T) {
	t.Parallel()
	jsonExport := `{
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
	}`
	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)
	res := MapPackage(pkg, MapOptions{})
	require.Len(t, res.Actions, 1)
	act := res.Actions[0]
	require.Equal(t, StatusSupported, act.Status)
	subs := act.Action.SubActions
	require.Len(t, subs, 10)

	require.Equal(t, "whisper", subs[0].Operation)
	require.Equal(t, "%user%", subs[0].Target)
	require.Equal(t, "Secret hello", subs[0].Text)
	require.Equal(t, "warn_user", subs[1].Operation)
	require.Equal(t, "No spam", subs[1].Reason)
	require.Equal(t, "add_vip", subs[2].Operation)
	require.Equal(t, "remove_moderator", subs[3].Operation)
	require.Equal(t, "create_poll", subs[4].Operation)
	require.Equal(t, []string{"Hades", "Balatro"}, subs[4].ChannelTags)
	require.Equal(t, 90, subs[4].DurationSeconds)
	require.Equal(t, "end_poll", subs[5].Operation)
	require.Equal(t, "ARCHIVED", subs[5].Mode)
	require.Equal(t, "create_prediction", subs[6].Operation)
	require.Equal(t, 180, subs[6].DurationSeconds)
	require.Equal(t, "end_prediction", subs[7].Operation)
	require.Equal(t, "RESOLVED", subs[7].Mode)
	require.Equal(t, "out-1", subs[7].Reason)
	require.Equal(t, "update_reward", subs[8].Operation)
	require.Equal(t, "cost", subs[8].Mode)
	require.Equal(t, 500, subs[8].DurationSeconds)
	require.Equal(t, "color", subs[9].Mode)
	require.Equal(t, "#38BDF8", subs[9].Value)
}

func TestMapPackageNumericGlobalSet122(t *testing.T) {
	t.Parallel()
	jsonExport := `{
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
	}`
	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)
	res := MapPackage(pkg, MapOptions{})
	require.Len(t, res.Actions, 1)
	act := res.Actions[0]
	require.Equal(t, StatusSupported, act.Status)
	require.Len(t, act.Action.SubActions, 3)

	require.Equal(t, "Set Global Variable (chatrdytcustomemotes)", act.SubActionReports[0].SourceName)
	require.Equal(t, StatusSupported, act.SubActionReports[0].Status)
	require.Equal(t, "set_var", act.Action.SubActions[0].Kind)
	require.Equal(t, "global_persistent", act.Action.SubActions[0].Scope)
	require.Equal(t, "chatrdytcustomemotes", act.Action.SubActions[0].Key)
	require.Equal(t, "%chatrdytcustomemotes%", act.Action.SubActions[0].Value)

	require.Equal(t, "global_ephemeral", act.Action.SubActions[1].Scope)
	require.Equal(t, "tempKey", act.Action.SubActions[1].Key)

	require.Equal(t, "user_persistent", act.Action.SubActions[2].Scope)
	require.Equal(t, "userKey", act.Action.SubActions[2].Key)
}

func TestMapPackageNumericSendMessage10AndComment1009(t *testing.T) {
	t.Parallel()
	csCode := "public class CPHInline { public bool Execute() { CPH.SetArgument(\"calculatorResponse\", \"42\"); return true; } }"
	csB64 := base64.StdEncoding.EncodeToString([]byte(csCode))
	jsonExport := `{
		"meta": {"name": "Calculator", "author": "PhaiTing", "version": "4.0.0"},
		"version": 24,
		"exportedFrom": "1.0.7",
		"data": {
			"commands": [
				{"id": "cmd-calc", "name": "Calculator", "enabled": false, "mode": 1, "command": "^=", "sources": 1}
			],
			"actions": [{
				"id": "act-calc",
				"name": "Calculator",
				"enabled": true,
				"subActions": [
					{"id": "c-1", "type": 1009, "value": "CALCULATOR by PhaiTing", "color": "", "enabled": true, "index": 0},
					{"id": "c-2", "type": 1009, "value": "  Example:\n  \"= (3 + 4) * 5\"  ", "color": "", "enabled": true, "index": 1},
					{"id": "cs-1", "type": 99999, "name": "Calculator script", "byteCode": "` + csB64 + `", "enabled": true, "index": 2},
					{"id": "msg-1", "type": 10, "text": "@%user% %calculatorResponse%", "pin": false, "pinToStreamEnd": false, "useBot": true, "fallback": true, "enabled": true, "index": 3}
				],
				"triggers": [
					{"id": "trg-calc", "type": 401, "commandId": "cmd-calc", "enabled": true}
				]
			}]
		}
	}`

	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)

	res := MapPackage(pkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	require.Equal(t, 1, res.Summary.SupportedActions)
	require.Equal(t, 0, res.Summary.PartialActions)
	require.Equal(t, 0, res.Summary.UnsupportedActions)
	require.Equal(t, 0, res.Summary.UnsupportedSteps)
	require.Equal(t, 1, res.Summary.TotalCSharpScripts)
	require.Equal(t, 1, res.Summary.TotalCommands)

	require.Len(t, res.Actions, 1)
	act := res.Actions[0]
	require.Equal(t, StatusSupported, act.Status)
	require.Len(t, act.Action.SubActions, 4)

	require.Equal(t, "comment", act.Action.SubActions[0].Kind)
	require.Equal(t, "CALCULATOR by PhaiTing", act.Action.SubActions[0].Text)
	require.Equal(t, "Comment (CALCULATOR by PhaiTing)", act.SubActionReports[0].SourceName)

	require.Equal(t, "comment", act.Action.SubActions[1].Kind)
	require.Equal(t, "Comment (Example: \"= (3 + 4) * 5\")", act.SubActionReports[1].SourceName)

	require.Equal(t, "plugin_action", act.Action.SubActions[2].Kind)
	require.Equal(t, "run_csharp_script", act.Action.SubActions[2].PluginActionID)

	send := act.Action.SubActions[3]
	require.Equal(t, "send_chat", send.Kind)
	require.Equal(t, "twitch", send.Platform)
	require.Equal(t, "bot", send.SendAs)
	require.Equal(t, "@%user% %calculatorResponse%", send.Text)
	require.Equal(t, "Twitch: Send Message", act.SubActionReports[3].SourceName)
}

func TestMapPackageUnsupportedStepsSummaryCount(t *testing.T) {
	t.Parallel()
	jsonExport := `{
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
	}`

	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)

	res := MapPackage(pkg, MapOptions{})
	require.Len(t, res.Actions, 1)
	require.Equal(t, StatusPartial, res.Actions[0].Status)
	require.Equal(t, 0, res.Summary.UnsupportedActions)
	require.Equal(t, 3, res.Summary.UnsupportedSteps)
}

func TestMapPackageExtendedSubActionsTriggersAndTimerRemapping(t *testing.T) {
	t.Parallel()
	jsonExport := `{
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
	}`

	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)

	res := MapPackage(pkg, MapOptions{})
	require.Equal(t, 0, res.Summary.UnsupportedSteps)
	require.Equal(t, 0, res.Summary.UnsupportedActions)
	require.Equal(t, 2, res.Summary.SupportedActions)

	// Verify triggers on act-target
	var targetAct, allAct MappedActionItem
	for _, a := range res.Actions {
		if a.Action.Name == "Target Action" {
			targetAct = a
		} else {
			allAct = a
		}
	}
	require.Len(t, targetAct.Timers, 1)
	require.Equal(t, "Hourly Shoutout", targetAct.Timers[0].Name)
	require.Equal(t, 3600, targetAct.Timers[0].IntervalSeconds)
	require.Len(t, targetAct.Triggers, 2)
	require.Equal(t, "first_words", targetAct.Triggers[0].EventKind)
	require.Equal(t, "outgoing_raid", targetAct.Triggers[1].EventKind)
	require.Equal(t, "comment", targetAct.Action.SubActions[0].Kind)
	require.Equal(t, "log", targetAct.Action.SubActions[0].Operation)

	// Verify mapped sub-actions on act-all
	sas := allAct.Action.SubActions
	require.Len(t, sas, 20)
	require.Equal(t, "file_io", sas[0].Kind)
	require.Equal(t, "append_line", sas[0].Operation)
	require.Equal(t, "run_action", sas[1].Kind)
	require.Equal(t, "act-target", sas[1].TargetActionID)
	require.Equal(t, "bot_control", sas[2].Kind)
	require.Equal(t, "enable", sas[2].Mode)
	require.Equal(t, "disable", sas[3].Mode)
	require.Equal(t, "toggle", sas[4].Mode)
	require.Equal(t, "platform_action", sas[5].Kind)
	require.Equal(t, "announcement", sas[5].Operation)
	require.Equal(t, "purple", sas[5].AnnouncementColor)
	require.Equal(t, "show", sas[6].OBSMode)
	require.Equal(t, "hide", sas[7].OBSMode)
	require.Equal(t, "toggle", sas[8].OBSMode)
	require.Equal(t, "stop", sas[9].OBSMode)
	require.Equal(t, "start", sas[10].OBSMode)
	require.Equal(t, "toggle", sas[11].OBSMode)
	require.Equal(t, "custom_request", sas[12].OBSOperation)
	require.Equal(t, "SetInputSettings", sas[12].OBSRequestType)
	require.Contains(t, sas[12].OBSRequestData, "https://example.com/%user%")
	require.Equal(t, "set_var", sas[13].Kind)
	require.Equal(t, "global_counter", sas[13].Key)
	require.Equal(t, "42", sas[13].DefaultValue)
	require.Equal(t, "%global.counter%", sas[13].Value)
	require.Equal(t, "%session.ephem%", sas[14].Value)
	require.Equal(t, "while", sas[15].Kind)
	require.Equal(t, "gt", sas[15].Operator)
	require.Len(t, sas[15].SubActions, 1)
	require.Equal(t, "delay", sas[15].SubActions[0].Kind)
	require.Equal(t, "%waitMs%", sas[15].SubActions[0].DelayExpr)
	require.Equal(t, "if_else", sas[16].Kind)
	require.Equal(t, "eq", sas[16].Operator)
	require.True(t, sas[16].IsCaseInsensitive())
	require.Equal(t, "notification", sas[16].ThenSubActions[0].Kind)
	require.Equal(t, "Alert", sas[16].ThenSubActions[0].Title)
	require.Equal(t, "file_exists", sas[16].ElseSubActions[0].Operation)
	require.Equal(t, "folder_exists", sas[16].ElseSubActions[1].Operation)
	require.Equal(t, "http_request", sas[16].ElseSubActions[2].Kind)
	require.Equal(t, "POST", sas[16].ElseSubActions[2].Method)
	require.Equal(t, "neq", sas[17].Operator)
	require.True(t, sas[17].IsCaseInsensitive())
	require.Equal(t, "empty", sas[18].Operator)
	require.Equal(t, "empty", sas[19].Operator)

	// Also verify mapSBWhileOperator(5) -> lt
	require.Equal(t, "lt", mapSBWhileOperator("5"))

	// Verify ApplySelection remaps set_timer_enabled TargetActionID when "sb-tm-1" collides with an existing timer ID.
	cfg := config.BotAutomationConfig{
		Timers: []config.BotTimerDef{{ID: "sb-tm-1", Name: "Existing Timer"}},
	}
	sum := ApplySelection(&cfg, res, ImportSelection{SelectedActionIndices: map[int]bool{0: true, 1: true}})
	require.Equal(t, 2, sum.ActionsAdded)
	require.Equal(t, 1, sum.TimersAdded)
	require.Len(t, cfg.Timers, 2)
	newTimerID := cfg.Timers[1].ID
	require.NotEqual(t, "sb-tm-1", newTimerID)
	var remappedTarget string
	for _, a := range cfg.Actions {
		if a.Name == "All New SubActions" {
			remappedTarget = a.SubActions[2].Target
		}
	}
	require.Equal(t, newTimerID, remappedTarget)
}

func TestMapPackageCommentHighlightColorAndLiteralText(t *testing.T) {
	t.Parallel()
	jsonExport := `{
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
	}`

	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)

	res := MapPackage(pkg, MapOptions{})
	require.Len(t, res.Actions, 1)
	sas := res.Actions[0].Action.SubActions
	require.Len(t, sas, 2)

	require.Equal(t, "comment", sas[0].Kind)
	require.Equal(t, "Example: $math(1+1)$ %user%", sas[0].Text)
	require.Equal(t, "#0080ff", sas[0].CommentColor)

	require.Equal(t, "comment", sas[1].Kind)
	require.Equal(t, "Plain muted note", sas[1].Text)
	require.Equal(t, "", sas[1].CommentColor)
}

func TestCommunityAuditNumericSubActionsTriggersAndRemapping(t *testing.T) {
	t.Parallel()
	jsonExport := `{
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
	}`

	pkg, err := DecodeString(jsonExport)
	require.NoError(t, err)
	res := MapPackage(pkg, MapOptions{})
	require.Len(t, res.Actions, 2)
	audit := res.Actions[1]

	// Trigger 702 merges variables into TestArgs and is StatusSupported.
	require.Equal(t, map[string]string{"user": "Alice", "customArg": "val1"}, audit.Action.TestArgs)
	require.Equal(t, StatusSupported, audit.TriggerReports[0].Status)
	require.Contains(t, audit.TriggerReports[0].TargetSummary, "2 test args")

	// Verify 25009 (Trovo) is StatusPartial, and none of the triggers are StatusUnsupported.
	var trovoFound, cooldownFound, obsConnFound, obsDiscFound bool
	for _, tr := range audit.TriggerReports {
		require.NotEqual(t, StatusUnsupported, tr.Status, "unexpected unsupported trigger: %+v", tr)
		if tr.SourceType == "25009" {
			trovoFound = true
			require.Equal(t, StatusPartial, tr.Status)
		}
	}
	for _, trg := range audit.Triggers {
		switch trg.EventKind {
		case "command_cooldown":
			cooldownFound = true
		case "ObsConnected":
			obsConnFound = true
		case "ObsDisconnected":
			obsDiscFound = true
		}
	}
	require.True(t, trovoFound)
	require.True(t, cooldownFound)
	require.True(t, obsConnFound)
	require.True(t, obsDiscFound)

	sas := audit.Action.SubActions
	require.Len(t, sas, 53)
	// Polarity & mapping spot checks across all added sub-actions.
	require.Equal(t, "play_sound", sas[0].Kind)
	require.InDelta(t, float32(0.75), sas[0].SoundVolume, 0.001)
	require.Equal(t, "read_random_line", sas[1].Operation)
	require.Equal(t, 2, sas[1].Count)
	require.Equal(t, "run_program", sas[2].Kind)
	require.False(t, sas[2].Enabled)
	require.False(t, sas[2].Approved)
	require.Equal(t, "enable", sas[3].Mode)
	require.Equal(t, "disable", sas[4].Mode)
	require.Equal(t, "toggle", sas[5].Mode)
	require.Equal(t, "sub_on", sas[6].Mode)
	require.Equal(t, "sub_off", sas[7].Mode)
	require.Equal(t, "emote_on", sas[8].Mode)
	require.Equal(t, "emote_off", sas[9].Mode)
	require.Equal(t, "slow_on", sas[10].Mode)
	require.Equal(t, 15, sas[10].DurationSeconds)
	require.Equal(t, "slow_off", sas[11].Mode)
	require.Equal(t, "follower_on", sas[18].Mode)
	require.Equal(t, 43200, sas[18].DurationSeconds)
	require.Equal(t, "follower_off", sas[19].Mode)
	require.Equal(t, "GetVersion", sas[24].OBSRequestType)
	require.Equal(t, "obsRaw", sas[24].Prefix)
	require.True(t, sas[24].ParseJSON)
	require.Equal(t, "enable", sas[26].Mode)
	require.Equal(t, "disable", sas[27].Mode)
	require.Equal(t, "toggle", sas[28].Mode)
	require.Equal(t, "user_in_group", sas[33].Operation)
	require.Equal(t, "%messageId%", sas[34].ReplyToMessageID)
	require.Equal(t, "bot", sas[34].SendAs)
	require.Equal(t, "speak_tts", sas[35].Kind)
	require.Equal(t, "en_US-amy", sas[35].VoiceID)
	require.Equal(t, "quote", sas[36].Kind)
	require.Equal(t, "random", sas[36].Mode)
	require.Equal(t, "by_id", sas[37].Mode)
	require.Equal(t, "42", sas[37].Value)
	require.Equal(t, "enable", sas[38].Mode)
	require.Equal(t, "disable", sas[39].Mode)
	require.Equal(t, "toggle", sas[40].Mode)
	require.Equal(t, "http_request", sas[42].Kind)
	require.True(t, sas[42].ParseJSON)
	require.Equal(t, "get_commands", sas[43].Operation)
	require.Equal(t, "4", sas[44].Value)
	require.Equal(t, "input_dialog", sas[45].Kind)
	require.Equal(t, "default", sas[45].DefaultValue)
	require.Equal(t, "delete", sas[46].Operation)
	require.Equal(t, "add", sas[47].Operation)
	require.Equal(t, "deck_visual", sas[48].Kind)
	require.Equal(t, "ON AIR", sas[48].DeckVisual.Title)
	require.Equal(t, "#22C55E", sas[49].DeckVisual.BackgroundColor)
	require.Equal(t, "42", sas[50].DeckVisual.Subtitle)

	// v0.2 If/Else (120): actionId + afterAction:0 break + nil GUID ignored.
	ifV02 := sas[51]
	require.Len(t, ifV02.ThenSubActions, 2)
	require.Equal(t, "run_action", ifV02.ThenSubActions[0].Kind)
	require.Equal(t, "act-target", ifV02.ThenSubActions[0].TargetActionID)
	require.Equal(t, "break", ifV02.ThenSubActions[1].Kind)
	require.Empty(t, ifV02.ElseSubActions)

	ifNil := sas[52]
	require.Empty(t, ifNil.ThenSubActions)
	require.Empty(t, ifNil.ElseSubActions)

	// Verify ApplySelection remaps set_command_enabled and set_action_enabled IDs when collisions exist.
	cfg := config.BotAutomationConfig{
		Actions:  []config.BotActionDef{{ID: "act-target", Name: "Collision Act"}},
		Commands: []config.BotCommandDef{{ID: "cmd-1", Name: "Collision Cmd"}},
	}
	ApplySelection(&cfg, res, ImportSelection{
		SelectedActionIndices:     map[int]bool{0: true, 1: true},
		IncludeStandaloneCommands: true,
	})
	var newTargetActID, newCmdID string
	for _, a := range cfg.Actions {
		if a.Name == "Target Action" {
			newTargetActID = a.ID
		}
	}
	for _, c := range cfg.Commands {
		if c.Name == "Ping" {
			newCmdID = c.ID
		}
	}
	require.NotEqual(t, "act-target", newTargetActID)
	require.NotEqual(t, "cmd-1", newCmdID)
	for _, a := range cfg.Actions {
		if a.Name == "Audit All" {
			require.Equal(t, newCmdID, a.SubActions[3].Target)
			require.Equal(t, newTargetActID, a.SubActions[38].Target)
		}
	}
}

func TestMapPackageQuarantinesHTTPRequestAndFileIO(t *testing.T) {
	t.Parallel()
	rawJSON := `{
		"data": {
			"actions": [{
				"id": "act-risky",
				"name": "Risky Steps",
				"subActions": [
					{"id": "h1", "type": 1007, "enabled": true, "method": "POST", "url": "https://example.com/hook", "headers": {"X-Auth": "secret"}},
					{"id": "h-dis", "type": 1007, "enabled": false, "method": "POST", "url": "https://example.com/dormant"},
					{"id": "h-empty", "type": 1007, "enabled": true, "method": "GET", "url": ""},
					{"id": "d1", "type": 7001, "enabled": true, "webhookUrl": "https://discord.com/api/webhooks/1/2", "message": "hi"},
					{"id": "d-dis", "type": 7001, "enabled": false, "webhookUrl": "https://discord.com/api/webhooks/3/4", "message": "dormant"},
					{"id": "f1", "type": 1006, "enabled": true, "file": "C:\\secrets.txt", "variableName": "data"},
					{"id": "f-empty", "type": 1006, "enabled": true, "file": ""},
					{"id": "p1", "type": 6, "enabled": true, "program": "cmd.exe", "arguments": "/c whoami"},
					{"id": "if1", "type": 120, "enabled": true, "input": "x", "operation": 0, "value": "1", "subActions": [
						{"id": "f2", "type": 1039, "enabled": true, "file": "C:\\flag.txt", "variableName": "exists"},
						{"id": "f2-dis", "type": 1039, "enabled": false, "file": "C:\\dormant.txt", "variableName": "dormant"}
					]}
				]
			}]
		}
	}`

	pkg, err := DecodeString(rawJSON)
	require.NoError(t, err)

	res := MapPackage(pkg, MapOptions{})
	// Only the 4 originally-enabled AND complete steps (h1, d1, f1, f2) are eligible for opt-in.
	require.Equal(t, 4, res.Summary.QuarantinedSteps)
	require.Len(t, res.Actions, 1)
	act := res.Actions[0]
	require.Equal(t, 4, act.QuarantinedSteps)
	require.Len(t, act.Action.SubActions, 9)

	// Verify mapped statuses, notes, and disabled defaults.
	require.False(t, act.Action.SubActions[0].Enabled)
	require.Equal(t, StatusSupported, act.SubActionReports[0].Status)
	require.Contains(t, act.SubActionReports[0].Note, "disabled pending security review")

	require.False(t, act.Action.SubActions[1].Enabled)
	require.Equal(t, "disabled in source export", act.SubActionReports[1].Note)

	require.False(t, act.Action.SubActions[2].Enabled)
	require.Equal(t, StatusPartial, act.SubActionReports[2].Status)
	require.Contains(t, act.SubActionReports[2].Note, "missing request URL")

	require.False(t, act.Action.SubActions[3].Enabled)
	require.False(t, act.Action.SubActions[4].Enabled)
	require.Equal(t, "disabled in source export", act.SubActionReports[4].Note)

	require.False(t, act.Action.SubActions[5].Enabled)
	require.False(t, act.Action.SubActions[6].Enabled)
	require.Equal(t, StatusPartial, act.SubActionReports[6].Status)

	require.Equal(t, "run_program", act.Action.SubActions[7].Kind)
	require.False(t, act.Action.SubActions[7].Enabled)
	require.False(t, act.Action.SubActions[7].Approved)

	require.False(t, act.Action.SubActions[8].ThenSubActions[0].Enabled)
	require.False(t, act.Action.SubActions[8].ThenSubActions[1].Enabled)

	// Default ApplySelection keeps every risky step disabled even if caller pre-mutates Enabled=true.
	res.Actions[0].Action.SubActions[0].Enabled = true
	res.Actions[0].Action.SubActions[1].Enabled = true
	res.Actions[0].Action.SubActions[5].Enabled = true
	res.Actions[0].Action.SubActions[8].ThenSubActions[0].Enabled = true

	cfgDefault := config.DefaultBotAutomationConfig()
	sumDefault := ApplySelection(&cfgDefault, res, ImportSelection{
		SelectedActionIndices: map[int]bool{0: true},
	})
	require.Equal(t, 4, sumDefault.QuarantinedSteps)
	gotDef := cfgDefault.Actions[0].SubActions
	for _, i := range []int{0, 1, 2, 3, 4, 5, 6, 7} {
		require.False(t, gotDef[i].Enabled, "default step %d", i)
	}
	require.False(t, gotDef[8].ThenSubActions[0].Enabled)
	require.False(t, gotDef[8].ThenSubActions[1].Enabled)

	// Opt-in enables ONLY originally-enabled complete steps; source-disabled, incomplete, and run_program stay disabled.
	cfgTrusted := config.DefaultBotAutomationConfig()
	sumTrusted := ApplySelection(&cfgTrusted, res, ImportSelection{
		SelectedActionIndices:          map[int]bool{0: true},
		EnableImportedNetworkAndFileIO: true,
	})
	require.Equal(t, 0, sumTrusted.QuarantinedSteps)
	gotTrust := cfgTrusted.Actions[0].SubActions
	require.True(t, gotTrust[0].Enabled)  // h1
	require.False(t, gotTrust[1].Enabled) // h-dis
	require.False(t, gotTrust[2].Enabled) // h-empty
	require.True(t, gotTrust[3].Enabled)  // d1
	require.False(t, gotTrust[4].Enabled) // d-dis
	require.True(t, gotTrust[5].Enabled)  // f1
	require.False(t, gotTrust[6].Enabled) // f-empty
	require.False(t, gotTrust[7].Enabled) // run_program
	require.False(t, gotTrust[7].Approved)
	require.True(t, gotTrust[8].ThenSubActions[0].Enabled)  // f2
	require.False(t, gotTrust[8].ThenSubActions[1].Enabled) // f2-dis

	// JSON round-trip preserves quarantine eligibility and opt-in semantics.
	resFresh := MapPackage(pkg, MapOptions{})
	blob, err := json.Marshal(resFresh)
	require.NoError(t, err)
	var resRoundTrip MappingResult
	require.NoError(t, json.Unmarshal(blob, &resRoundTrip))
	cfgRT := config.DefaultBotAutomationConfig()
	sumRT := ApplySelection(&cfgRT, &resRoundTrip, ImportSelection{
		SelectedActionIndices:          map[int]bool{0: true},
		EnableImportedNetworkAndFileIO: true,
	})
	require.Equal(t, 0, sumRT.QuarantinedSteps)
	require.True(t, cfgRT.Actions[0].SubActions[0].Enabled)  // h1
	require.False(t, cfgRT.Actions[0].SubActions[1].Enabled) // h-dis
	require.True(t, cfgRT.Actions[0].SubActions[8].ThenSubActions[0].Enabled)

	// Disabled non-random group must keep individually-enabled HTTP/file children disabled even on opt-in,
	// and nested quarantine warnings must propagate to parent reports/notes.
	grpJSON := `{
		"data": {
			"actions": [{
				"id": "act-grp",
				"name": "Group & Nested Notes",
				"subActions": [
					{"id": "grp-dis", "type": 99900, "enabled": false, "name": "Disabled Group", "subActions": [
						{"id": "gh", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/off"},
						{"id": "gf", "type": 1006, "enabled": true, "file": "off.txt"}
					]},
					{"id": "if-warn", "type": 120, "enabled": true, "input": "x", "operation": 0, "value": "1", "subActions": [
						{"id": "ih", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/nested"}
					]},
					{"id": "rg-warn", "type": 99900, "enabled": true, "random": true, "name": "Rand", "subActions": [
						{"id": "rf", "type": 1006, "enabled": true, "file": "rand.txt"}
					]},
					{"id": "while-warn", "type": 128, "enabled": true, "input": "n", "operation": 5, "value": "3", "subActions": [
						{"id": "wh", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/loop"}
					]},
					{"id": "if-rg", "type": 120, "enabled": true, "input": "y", "operation": 0, "value": "1", "subActions": [
						{"id": "rg-inner", "type": 99900, "enabled": true, "random": true, "name": "InnerRand", "subActions": [
							{"id": "rf-inner", "type": 1006, "enabled": true, "file": "inner.txt"}
						]}
					]},
					{"id": "if-dis", "type": 120, "enabled": false, "input": "z", "operation": 0, "value": "1", "subActions": [
						{"id": "if-dis-ok", "type": 124, "enabled": true},
						{"id": "if-dis-h", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/dis-if"}
					]},
					{"id": "while-dis", "type": 128, "enabled": false, "input": "w", "operation": 5, "value": "2", "subActions": [
						{"id": "while-dis-ok", "type": 124, "enabled": true},
						{"id": "while-dis-f", "type": 1006, "enabled": true, "file": "dis-while.txt"}
					]},
					{"id": "rg-dis", "type": 99900, "enabled": false, "random": true, "name": "DisRand", "subActions": [
						{"id": "rg-dis-ok", "type": 124, "enabled": true},
						{"id": "rg-dis-h", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/dis-rg"}
					]}
				]
			}]
		}
	}`
	grpPkg, err := DecodeString(grpJSON)
	require.NoError(t, err)
	grpRes := MapPackage(grpPkg, MapOptions{})
	require.Equal(t, 4, grpRes.Summary.QuarantinedSteps)
	require.Contains(t, grpRes.Actions[0].SubActionReports[2].Note, "disabled pending security review")
	require.Contains(t, grpRes.Actions[0].SubActionReports[3].Note, "disabled pending security review")
	require.Contains(t, grpRes.Actions[0].SubActionReports[4].Note, "disabled pending security review")
	require.True(t, grpRes.Actions[0].SubActionReports[5].Quarantined)
	require.Contains(t, grpRes.Actions[0].SubActionReports[5].Note, "disabled pending security review")
	// Disabled retained containers keep ordinary children Enabled=true while risky children stay disabled by parent group.
	require.Contains(t, grpRes.Actions[0].SubActionReports[6].Note, "disabled by parent group")
	require.Contains(t, grpRes.Actions[0].SubActionReports[7].Note, "disabled by parent group")
	require.Contains(t, grpRes.Actions[0].SubActionReports[8].Note, "disabled by parent group")
	require.True(t, grpRes.Actions[0].Action.SubActions[6].ThenSubActions[0].Enabled)
	require.False(t, grpRes.Actions[0].Action.SubActions[6].ThenSubActions[1].Enabled)
	require.True(t, grpRes.Actions[0].Action.SubActions[7].SubActions[0].Enabled)
	require.False(t, grpRes.Actions[0].Action.SubActions[7].SubActions[1].Enabled)
	require.True(t, grpRes.Actions[0].Action.SubActions[8].SubActions[0].Enabled)
	require.False(t, grpRes.Actions[0].Action.SubActions[8].SubActions[1].Enabled)

	cfgGrp := config.DefaultBotAutomationConfig()
	sumGrpDef := ApplySelection(&cfgGrp, grpRes, ImportSelection{
		SelectedActionIndices: map[int]bool{0: true},
	})
	require.Equal(t, 4, sumGrpDef.QuarantinedSteps)
	require.False(t, cfgGrp.Actions[0].SubActions[4].SubActions[0].Enabled) // wh
	require.False(t, cfgGrp.Actions[0].SubActions[5].ThenSubActions[0].SubActions[0].Enabled)

	cfgGrpOptIn := config.DefaultBotAutomationConfig()
	sumGrpOptIn := ApplySelection(&cfgGrpOptIn, grpRes, ImportSelection{
		SelectedActionIndices:          map[int]bool{0: true},
		EnableImportedNetworkAndFileIO: true,
	})
	require.Equal(t, 0, sumGrpOptIn.QuarantinedSteps)
	require.False(t, cfgGrpOptIn.Actions[0].SubActions[0].Enabled) // gh inside disabled group
	require.False(t, cfgGrpOptIn.Actions[0].SubActions[1].Enabled) // gf inside disabled group
	require.Equal(t, "disabled by parent group", grpRes.Actions[0].SubActionReports[0].Note)
	require.True(t, cfgGrpOptIn.Actions[0].SubActions[2].ThenSubActions[0].Enabled)
	require.True(t, cfgGrpOptIn.Actions[0].SubActions[3].SubActions[0].Enabled)
	require.True(t, cfgGrpOptIn.Actions[0].SubActions[4].SubActions[0].Enabled) // wh
	require.True(t, cfgGrpOptIn.Actions[0].SubActions[5].ThenSubActions[0].SubActions[0].Enabled)
	require.True(t, cfgGrpOptIn.Actions[0].SubActions[6].ThenSubActions[0].Enabled)
	require.False(t, cfgGrpOptIn.Actions[0].SubActions[6].ThenSubActions[1].Enabled)
	require.True(t, cfgGrpOptIn.Actions[0].SubActions[7].SubActions[0].Enabled)
	require.False(t, cfgGrpOptIn.Actions[0].SubActions[7].SubActions[1].Enabled)
	require.True(t, cfgGrpOptIn.Actions[0].SubActions[8].SubActions[0].Enabled)
	require.False(t, cfgGrpOptIn.Actions[0].SubActions[8].SubActions[1].Enabled)
}

func TestApplySelectionCSharpScriptCollisionRemapsWithoutOverwrite(t *testing.T) {
	t.Parallel()
	rawJSON := `{
		"data": {
			"actions": [
				{
					"id": "act-cs",
					"name": "CS Action",
					"subActions": [
						{"id": "cs-shared", "type": 99999, "enabled": true, "code": "public class CPHInline { public bool Execute() { return false; } }", "references": ["System.dll"]},
						{"id": "if-cs", "type": 120, "enabled": true, "input": "x", "operation": 0, "value": "1", "subActions": [
							{"id": "m1", "type": 99998, "enabled": true, "executeCodeId": "cs-shared", "method": "Helper"}
						]}
					]
				},
				{
					"id": "act-cs-caller",
					"name": "CS Caller",
					"subActions": [
						{"id": "m2", "type": 99998, "enabled": true, "executeCodeId": "cs-shared", "method": "CrossActionHelper"}
					]
				}
			]
		}
	}`
	pkg, err := DecodeString(rawJSON)
	require.NoError(t, err)
	res := MapPackage(pkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})

	// Existing script with colliding ID and DIFFERENT code must never be overwritten.
	cfg := config.DefaultBotAutomationConfig()
	cfg.CSharpScripts = []config.BotCSharpScriptDef{
		{
			ID:         "cs-shared",
			Name:       "Original Script",
			Code:       "public class CPHInline { public bool Execute() { return true; } }",
			References: []string{"System.dll"},
		},
	}

	sum := ApplySelection(&cfg, res, ImportSelection{
		SelectedActionIndices: map[int]bool{0: true, 1: true},
	})
	require.Equal(t, 1, sum.ScriptsAdded)
	require.Len(t, cfg.CSharpScripts, 2)
	require.Equal(t, "Original Script", cfg.CSharpScripts[0].Name)
	require.Contains(t, cfg.CSharpScripts[0].Code, "return true;")

	newScriptID := cfg.CSharpScripts[1].ID
	require.NotEqual(t, "cs-shared", newScriptID)
	require.Contains(t, cfg.CSharpScripts[1].Code, "return false;")
	require.Equal(t, newScriptID, cfg.Actions[0].SubActions[0].Params["script_id"])
	require.Equal(t, newScriptID, cfg.Actions[0].SubActions[1].ThenSubActions[0].Params["script_id"])
	// Cross-action caller resolves to the remapped script ID too.
	require.Equal(t, newScriptID, cfg.Actions[1].SubActions[0].Params["script_id"])

	// Re-applying the SAME colliding package to the SAME config must reuse newScriptID (no duplicates).
	sumRepeat := ApplySelection(&cfg, res, ImportSelection{
		SelectedActionIndices: map[int]bool{0: true, 1: true},
	})
	require.Equal(t, 0, sumRepeat.ScriptsAdded)
	require.Len(t, cfg.CSharpScripts, 2)
	require.Equal(t, newScriptID, cfg.Actions[2].SubActions[0].Params["script_id"])
	require.Equal(t, newScriptID, cfg.Actions[3].SubActions[0].Params["script_id"])

	// Duplicate C# script IDs inside a single action must receive distinct IDs without cross-wiring,
	// and a method referencing the duplicated source ID (same action OR another action) must fail closed.
	dupJSON := `{
		"data": {
			"actions": [
				{
					"id": "act-dup",
					"name": "Dup CS",
					"subActions": [
						{"id": "dup-id", "type": 99999, "enabled": true, "code": "public class CPHInline { public bool Execute() { /* first */ return true; } }", "references": ["System.dll"]},
						{"id": "dup-id", "type": 99999, "enabled": true, "code": "public class CPHInline { public bool Execute() { /* second */ return false; } }", "references": ["System.dll"]},
						{"id": "dup-meth", "type": 99998, "enabled": true, "executeCodeId": "dup-id", "method": "Helper"},
						{"id": "dup-rg", "type": 99900, "enabled": true, "random": true, "name": "RandCS", "subActions": [
							{"id": "rg-cs", "type": 99999, "enabled": true, "code": "public class CPHInline { public bool Execute() { /* rand */ return true; } }", "references": ["System.dll"]}
						]}
					]
				},
				{
					"id": "act-dup-caller",
					"name": "Cross-Action Dup Caller",
					"subActions": [
						{"id": "dup-cross-meth", "type": 99998, "enabled": true, "executeCodeId": "dup-id", "method": "CrossHelper"},
						{"id": "dup-synth-meth", "type": 99998, "enabled": true, "executeCodeId": "act-dup-cs-dup-id", "method": "SynthHelper"}
					]
				}
			]
		}
	}`
	dupPkg, err := DecodeString(dupJSON)
	require.NoError(t, err)
	dupRes := MapPackage(dupPkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	cfgDup := config.DefaultBotAutomationConfig()
	sumDup := ApplySelection(&cfgDup, dupRes, ImportSelection{
		SelectedActionIndices: map[int]bool{0: true, 1: true},
	})
	require.Equal(t, 3, sumDup.ScriptsAdded)
	require.Len(t, cfgDup.CSharpScripts, 3)
	id0 := cfgDup.Actions[0].SubActions[0].Params["script_id"]
	id1 := cfgDup.Actions[0].SubActions[1].Params["script_id"]
	require.NotEqual(t, id0, id1)
	require.Equal(t, cfgDup.CSharpScripts[0].ID, id0)
	require.Equal(t, cfgDup.CSharpScripts[1].ID, id1)
	require.Contains(t, cfgDup.CSharpScripts[0].Code, "/* first */")
	require.Contains(t, cfgDup.CSharpScripts[1].Code, "/* second */")
	// Ambiguous or synthetic-disambiguator method references fail closed inside the action and across actions.
	require.Empty(t, cfgDup.Actions[0].SubActions[2].Params["script_id"])
	require.False(t, cfgDup.Actions[0].SubActions[2].Enabled)
	require.Empty(t, cfgDup.Actions[1].SubActions[0].Params["script_id"])
	require.False(t, cfgDup.Actions[1].SubActions[0].Enabled)
	require.Empty(t, cfgDup.Actions[1].SubActions[1].Params["script_id"])
	require.False(t, cfgDup.Actions[1].SubActions[1].Enabled)
	// Script nested inside random_group binds cleanly.
	require.Equal(t, cfgDup.CSharpScripts[2].ID, cfgDup.Actions[0].SubActions[3].SubActions[0].Params["script_id"])
	// Re-importing the exact same intra-action duplicate package is idempotent (reuses both scripts).
	sumDupRepeat := ApplySelection(&cfgDup, dupRes, ImportSelection{
		SelectedActionIndices: map[int]bool{0: true, 1: true},
	})
	require.Equal(t, 0, sumDupRepeat.ScriptsAdded)
	require.Len(t, cfgDup.CSharpScripts, 3)
	require.Equal(t, id0, cfgDup.Actions[2].SubActions[0].Params["script_id"])
	require.Equal(t, id1, cfgDup.Actions[2].SubActions[1].Params["script_id"])

	// Re-importing identical code+references matching the original ID reuses it untouched.
	cfgSame := config.DefaultBotAutomationConfig()
	cfgSame.CSharpScripts = []config.BotCSharpScriptDef{
		{
			ID:         "cs-shared",
			Name:       "Keep Existing Name",
			Code:       "public class CPHInline { public bool Execute() { return false; } }",
			References: []string{"System.dll"},
		},
	}
	sumSame := ApplySelection(&cfgSame, res, ImportSelection{
		SelectedActionIndices: map[int]bool{0: true},
	})
	require.Equal(t, 0, sumSame.ScriptsAdded)
	require.Len(t, cfgSame.CSharpScripts, 1)
	require.Equal(t, "Keep Existing Name", cfgSame.CSharpScripts[0].Name)
	require.Equal(t, "cs-shared", cfgSame.Actions[0].SubActions[0].Params["script_id"])
	require.Equal(t, "cs-shared", cfgSame.Actions[0].SubActions[1].ThenSubActions[0].Params["script_id"])

	// Canonicalized references (nil vs empty, reordered) reuse existing script without duplicating.
	cfgCanon := config.DefaultBotAutomationConfig()
	cfgCanon.CSharpScripts = []config.BotCSharpScriptDef{
		{
			ID:         "cs-canon",
			Name:       "Canon Existing",
			Code:       "public class CPHInline { public bool Execute() { return true; } }",
			References: []string{"System.Xml.dll", "System.dll"},
		},
	}
	canonJSON := `{
		"data": {
			"actions": [{
				"id": "act-canon",
				"name": "Canon Action",
				"subActions": [
					{"id": "cs-canon", "type": 99999, "enabled": true, "code": "public class CPHInline { public bool Execute() { return true; } }", "references": ["System.dll", " System.Xml.dll ", "System.dll"]}
				]
			}]
		}
	}`
	canonPkg, err := DecodeString(canonJSON)
	require.NoError(t, err)
	canonRes := MapPackage(canonPkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	sumCanon := ApplySelection(&cfgCanon, canonRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true}})
	require.Equal(t, 0, sumCanon.ScriptsAdded)
	require.Len(t, cfgCanon.CSharpScripts, 1)

	// Unresolved dangling method reference (unknown script_id) must fail closed.
	danglingJSON := `{
		"data": {
			"actions": [{
				"id": "act-dangling",
				"name": "Dangling Caller",
				"subActions": [
					{"id": "md", "type": 99998, "enabled": true, "executeCodeId": "nonexistent-script", "method": "Run"}
				]
			}]
		}
	}`
	danglingPkg, err := DecodeString(danglingJSON)
	require.NoError(t, err)
	danglingRes := MapPackage(danglingPkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	cfgDangling := config.DefaultBotAutomationConfig()
	sumDangling := ApplySelection(&cfgDangling, danglingRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true}})
	require.Equal(t, 1, sumDangling.CSharpSkipped)
	require.Empty(t, cfgDangling.Actions[0].SubActions[0].Params["script_id"])
	require.False(t, cfgDangling.Actions[0].SubActions[0].Enabled)

	// Non-numeric hyphenated suffix (e.g. sb-cs-auth-helper) must NOT be reused for origID="auth".
	authCode := "public class CPHInline { public bool Execute() { /* auth */ return true; } }"
	cfgAuth := config.DefaultBotAutomationConfig()
	cfgAuth.CSharpScripts = []config.BotCSharpScriptDef{
		{ID: "sb-cs-auth-helper", Name: "Unrelated Helper", Code: authCode, References: []string{"System.dll"}},
	}
	authJSON := `{
		"data": {
			"actions": [{
				"id": "act-auth",
				"name": "Auth Action",
				"subActions": [
					{"id": "auth", "type": 99999, "enabled": true, "code": "` + authCode + `", "references": ["System.dll"]}
				]
			}]
		}
	}`
	authPkg, err := DecodeString(authJSON)
	require.NoError(t, err)
	authRes := MapPackage(authPkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	sumAuth := ApplySelection(&cfgAuth, authRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true}})
	require.Equal(t, 1, sumAuth.ScriptsAdded)
	require.Equal(t, "auth", cfgAuth.Actions[0].SubActions[0].Params["script_id"])
	require.Len(t, cfgAuth.CSharpScripts, 2)

	// Ambiguous cross-action script IDs & caller-only excluded definition must fail closed
	// rather than binding to a pre-existing unrelated script in cfg.CSharpScripts.
	ambigJSON := `{
		"data": {
			"actions": [
				{
					"id": "act-a",
					"name": "Def A",
					"subActions": [
						{"id": "shared-x", "type": 99999, "enabled": true, "code": "public class CPHInline { public bool Execute() { /* A */ return true; } }"}
					]
				},
				{
					"id": "act-b",
					"name": "Def B",
					"subActions": [
						{"id": "shared-x", "type": 99999, "enabled": true, "code": "public class CPHInline { public bool Execute() { /* B */ return false; } }"}
					]
				},
				{
					"id": "act-c",
					"name": "Caller C",
					"subActions": [
						{"id": "mc", "type": 99998, "enabled": true, "executeCodeId": "shared-x", "method": "Run"}
					]
				}
			]
		}
	}`
	ambigPkg, err := DecodeString(ambigJSON)
	require.NoError(t, err)
	ambigRes := MapPackage(ambigPkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})

	cfgAmbig := config.DefaultBotAutomationConfig()
	cfgAmbig.CSharpScripts = []config.BotCSharpScriptDef{
		{ID: "shared-x", Name: "Pre-existing User Script", Code: "public class CPHInline { public bool Execute() { /* existing */ return true; } }"},
	}
	sumAmbig := ApplySelection(&cfgAmbig, ambigRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true, 1: true, 2: true}})
	require.Equal(t, 1, sumAmbig.CSharpSkipped)
	require.Empty(t, cfgAmbig.Actions[2].SubActions[0].Params["script_id"])
	require.False(t, cfgAmbig.Actions[2].SubActions[0].Enabled)

	// Selecting ONLY the caller action (excluding defining actions) also fails closed against pre-existing cfg script.
	cfgCallerOnly := config.DefaultBotAutomationConfig()
	cfgCallerOnly.CSharpScripts = []config.BotCSharpScriptDef{
		{ID: "shared-x", Name: "Pre-existing User Script", Code: "public class CPHInline { public bool Execute() { /* existing */ return true; } }"},
	}
	sumCallerOnly := ApplySelection(&cfgCallerOnly, ambigRes, ImportSelection{SelectedActionIndices: map[int]bool{2: true}})
	require.Equal(t, 1, sumCallerOnly.CSharpSkipped)
	require.Empty(t, cfgCallerOnly.Actions[0].SubActions[0].Params["script_id"])
	require.False(t, cfgCallerOnly.Actions[0].SubActions[0].Enabled)

	// Partial selection {0, 2} (one conflicting def deselected) still fails closed due to package-wide ambiguity.
	cfgPartialAmbig := config.DefaultBotAutomationConfig()
	sumPartialAmbig := ApplySelection(&cfgPartialAmbig, ambigRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true, 2: true}})
	require.Equal(t, 1, sumPartialAmbig.CSharpSkipped)
	require.Empty(t, cfgPartialAmbig.Actions[1].SubActions[0].Params["script_id"])
	require.False(t, cfgPartialAmbig.Actions[1].SubActions[0].Enabled)

	// Injective fingerprint: embedded NUL in code vs separate ref must NOT collide.
	require.NotEqual(t,
		csharpScriptFingerprint("A\x00B", nil),
		csharpScriptFingerprint("A", []string{"B"}),
	)
}

func TestDisabledThenElseBranchesAndCSharpEdgeCases(t *testing.T) {
	t.Parallel()

	// 1. Disabled Then (99901) and Else (99902) branch containers keep ALL children disabled and non-eligible for opt-in.
	branchJSON := `{
		"data": {
			"actions": [{
				"id": "act-br",
				"name": "Disabled Branches",
				"subActions": [{
					"id": "if-parent",
					"type": 120,
					"enabled": true,
					"input": "x",
					"operation": 0,
					"value": "1",
					"subActions": [
						{"id": "then-dis", "type": 99901, "enabled": false, "subActions": [
							{"id": "th-ok", "type": 124, "enabled": true},
							{"id": "th-http", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/then"}
						]},
						{"id": "else-dis", "type": 99902, "enabled": false, "subActions": [
							{"id": "el-ok", "type": 124, "enabled": true},
							{"id": "el-file", "type": 1006, "enabled": true, "file": "else.txt"}
						]}
					]
				}]
			}]
		}
	}`
	brPkg, err := DecodeString(branchJSON)
	require.NoError(t, err)
	brRes := MapPackage(brPkg, MapOptions{})
	require.Equal(t, 0, brRes.Summary.QuarantinedSteps)
	require.True(t, brRes.Actions[0].SubActionReports[0].DisabledByParent)
	require.Contains(t, brRes.Actions[0].SubActionReports[0].Note, noteDisabledByParentGroup)
	cfgBr := config.DefaultBotAutomationConfig()
	sumBr := ApplySelection(&cfgBr, brRes, ImportSelection{
		SelectedActionIndices:          map[int]bool{0: true},
		EnableImportedNetworkAndFileIO: true,
	})
	require.Equal(t, 0, sumBr.QuarantinedSteps)
	brIf := cfgBr.Actions[0].SubActions[0]
	require.False(t, brIf.ThenSubActions[0].Enabled)
	require.False(t, brIf.ThenSubActions[1].Enabled)
	require.False(t, brIf.ElseSubActions[0].Enabled)
	require.False(t, brIf.ElseSubActions[1].Enabled)

	// 2. Existing cfg.Actions referencing a deleted C# script reserves that ID so an import cannot reactivate it.
	cfgDanglingAct := config.DefaultBotAutomationConfig()
	cfgDanglingAct.Actions = []config.BotActionDef{{
		ID:      "existing-act",
		Name:    "Existing Action",
		Enabled: true,
		SubActions: []config.BotSubActionDef{{
			ID:      "ex-if",
			Kind:    "if_else",
			Enabled: true,
			ThenSubActions: []config.BotSubActionDef{{
				ID:             "ex-cs",
				Kind:           "plugin_action",
				PluginUUID:     "com.mrpoundsign.towncrier.sbcompat",
				PluginActionID: "run_csharp_script",
				Enabled:        true,
				Params:         map[string]string{"script_id": "removed-script-id"},
			}},
		}},
	}}
	hijackJSON := `{
		"data": {
			"actions": [{
				"id": "act-hijack",
				"name": "Hijack Attempt",
				"subActions": [
					{"id": "removed-script-id", "type": 99999, "enabled": true, "code": "public class CPHInline { public bool Execute() { return true; } }"}
				]
			}]
		}
	}`
	hijackPkg, err := DecodeString(hijackJSON)
	require.NoError(t, err)
	hijackRes := MapPackage(hijackPkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	sumHijack := ApplySelection(&cfgDanglingAct, hijackRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true}})
	require.Equal(t, 1, sumHijack.ScriptsAdded)
	require.Len(t, cfgDanglingAct.CSharpScripts, 1)
	require.NotEqual(t, "removed-script-id", cfgDanglingAct.CSharpScripts[0].ID)
	require.Equal(t, cfgDanglingAct.CSharpScripts[0].ID, cfgDanglingAct.Actions[1].SubActions[0].Params["script_id"])
	require.Equal(t, "removed-script-id", cfgDanglingAct.Actions[0].SubActions[0].ThenSubActions[0].Params["script_id"])

	// 3. ID-less 99999 binds locally for run_csharp_script but is NOT published for cross-action run_csharp_method,
	//    and executeCodeId-less 99998 imports disabled with empty script_id and CSharpSkipped incremented.
	idlessJSON := `{
		"data": {
			"actions": [
				{
					"id": "act-idless",
					"name": "ID-less Script",
					"subActions": [
						{"type": 99999, "enabled": true, "code": "public class CPHInline { public bool Execute() { return true; } }"},
						{"type": 99998, "enabled": true, "method": "NoTarget"}
					]
				},
				{
					"id": "act-guess",
					"name": "Guess Generated ID",
					"subActions": [
						{"id": "mg", "type": 99998, "enabled": true, "executeCodeId": "act-idless-sa-1", "method": "Steal"}
					]
				}
			]
		}
	}`
	idlessPkg, err := DecodeString(idlessJSON)
	require.NoError(t, err)
	idlessRes := MapPackage(idlessPkg, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	require.True(t, idlessRes.Actions[0].CSharpScripts[0].GeneratedID)
	require.Empty(t, idlessRes.Actions[0].Action.SubActions[1].Params["script_id"])
	require.False(t, idlessRes.Actions[0].Action.SubActions[1].Enabled)
	cfgIDLess := config.DefaultBotAutomationConfig()
	sumIDLess := ApplySelection(&cfgIDLess, idlessRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true, 1: true}})
	require.Equal(t, 1, sumIDLess.ScriptsAdded)
	require.Equal(t, 2, sumIDLess.CSharpSkipped)
	require.NotEmpty(t, cfgIDLess.Actions[0].SubActions[0].Params["script_id"])
	require.Empty(t, cfgIDLess.Actions[0].SubActions[1].Params["script_id"])
	require.False(t, cfgIDLess.Actions[0].SubActions[1].Enabled)
	require.Empty(t, cfgIDLess.Actions[1].SubActions[0].Params["script_id"])
	require.False(t, cfgIDLess.Actions[1].SubActions[0].Enabled)

	// 4. Malformed C# plugin actions with nil Params or empty script_id fail closed during ApplySelection.
	malformedRes := &MappingResult{
		Actions: []MappedActionItem{{
			SourceID: "mal-1",
			Name:     "Malformed CS",
			Action: config.BotActionDef{
				ID:      "mal-1",
				Name:    "Malformed CS",
				Enabled: true,
				SubActions: []config.BotSubActionDef{
					{ID: "m-nil", Kind: "plugin_action", PluginUUID: "com.mrpoundsign.towncrier.sbcompat", PluginActionID: "run_csharp_script", Enabled: true, Params: nil},
					{ID: "m-empty", Kind: "plugin_action", PluginUUID: "com.mrpoundsign.towncrier.sbcompat", PluginActionID: "run_csharp_method", Enabled: true, Params: map[string]string{"script_id": "  "}},
				},
			},
		}},
	}
	cfgMal := config.DefaultBotAutomationConfig()
	ApplySelection(&cfgMal, malformedRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true}})
	for _, sa := range cfgMal.Actions[0].SubActions {
		require.False(t, sa.Enabled)
		require.NotNil(t, sa.Params)
		require.Empty(t, sa.Params["script_id"])
	}

	// 5. Duplicate-heavy import (300 identical-ID differing scripts) maps, applies, and re-imports idempotently.
	const dupCount = 300
	enabledTrue := true
	dupSubs := make([]SBSubAction, dupCount)
	for i := range dupCount {
		dupSubs[i] = SBSubAction{
			ID:      "dup-heavy",
			Type:    FlexType{Str: "99999", Int: 99999, HasInt: true},
			Enabled: &enabledTrue,
			Raw: map[string]any{
				"code": "public class CPHInline { public bool Execute() { return " + string(rune('0'+(i%10))) + " == " + string(rune('0'+((i/10)%10))) + " && " + string(rune('0'+((i/100)%10))) + " >= 0; } }",
			},
		}
	}
	heavyRes := MapPackage(&ExportPackage{Data: ExportData{Actions: []SBAction{{
		ID:         "act-heavy",
		Name:       "Heavy Dups",
		Enabled:    &enabledTrue,
		SubActions: dupSubs,
	}}}}, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	cfgHeavy := config.DefaultBotAutomationConfig()
	sumHeavy := ApplySelection(&cfgHeavy, heavyRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true}})
	require.Equal(t, dupCount, sumHeavy.ScriptsAdded)
	require.Len(t, cfgHeavy.CSharpScripts, dupCount)
	seenHeavyIDs := make(map[string]bool, dupCount)
	for _, sc := range cfgHeavy.CSharpScripts {
		require.False(t, seenHeavyIDs[sc.ID], "duplicate allocated script ID %q", sc.ID)
		seenHeavyIDs[sc.ID] = true
	}
	sumHeavyRepeat := ApplySelection(&cfgHeavy, heavyRes, ImportSelection{SelectedActionIndices: map[int]bool{0: true}})
	require.Equal(t, 0, sumHeavyRepeat.ScriptsAdded)

	codeByID := make(map[string]string, len(cfgHeavy.CSharpScripts))
	for _, sc := range cfgHeavy.CSharpScripts {
		codeByID[sc.ID] = sc.Code
	}
	for _, idx := range []int{0, 1, 2, 9, 10, 99, 100, 299} {
		wantCode := dupSubs[idx].Raw["code"].(string)
		firstID := cfgHeavy.Actions[0].SubActions[idx].Params["script_id"]
		repeatID := cfgHeavy.Actions[1].SubActions[idx].Params["script_id"]
		require.Equal(t, wantCode, codeByID[firstID], "initial binding mismatch at step %d (id=%q)", idx, firstID)
		require.Equal(t, firstID, repeatID, "repeat binding mismatch at step %d", idx)
	}

	// 6. An explicit source ID matching an earlier allocator-generated ID must NOT be flagged as ambiguous.
	collideGenRes := MapPackage(&ExportPackage{Data: ExportData{Actions: []SBAction{{
		ID:      "act",
		Name:    "GenID Collision",
		Enabled: &enabledTrue,
		SubActions: []SBSubAction{
			{ID: "x", Type: FlexType{Str: "99999", Int: 99999, HasInt: true}, Enabled: &enabledTrue, Raw: map[string]any{"code": "public class CPHInline { public bool Execute() { /* 1 */ return true; } }"}},
			{ID: "x", Type: FlexType{Str: "99999", Int: 99999, HasInt: true}, Enabled: &enabledTrue, Raw: map[string]any{"code": "public class CPHInline { public bool Execute() { /* 2 */ return true; } }"}},
			{ID: "act-cs-x", Type: FlexType{Str: "99999", Int: 99999, HasInt: true}, Enabled: &enabledTrue, Raw: map[string]any{"code": "public class CPHInline { public bool Execute() { /* 3 */ return true; } }"}},
		},
	}}}}, MapOptions{CSharpPluginUUID: "com.mrpoundsign.towncrier.sbcompat"})
	require.True(t, collideGenRes.Actions[0].AmbiguousCSharpIDs["x"])
	require.False(t, collideGenRes.Actions[0].AmbiguousCSharpIDs["act-cs-x"])
}
