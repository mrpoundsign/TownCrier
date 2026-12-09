package bot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func TestCSharpPluginActionMetadataUnsetAndBreak(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.CSharpScripts = []config.BotCSharpScriptDef{
		{
			ID:         "script-conv",
			Name:       "Convert",
			Code:       "public class CPHInline { public bool Execute() { return true; } }",
			References: []string{"System.Core.dll"},
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-cs",
			Name:    "C# Conversion",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:             "step-exec",
					Kind:           "plugin_action",
					Enabled:        true,
					PluginUUID:     "com.mrpoundsign.towncrier.sbcompat",
					PluginActionID: "run_csharp_script",
					Params: map[string]string{
						"script_id":   "script-conv",
						"script_name": "Convert",
					},
				},
				{
					ID:             "step-method",
					Kind:           "plugin_action",
					Enabled:        true,
					PluginUUID:     "com.mrpoundsign.towncrier.sbcompat",
					PluginActionID: "run_csharp_method",
					Params: map[string]string{
						"script_id": "script-conv",
						"method":    "SendMessageToPlatform",
					},
				},
				{
					ID:      "step-after",
					Kind:    "set_var",
					Enabled: true,
					Scope:   "arg",
					Key:     "afterMethod",
					Value:   "should-not-run",
				},
			},
		},
		{
			ID:      "act-missing",
			Name:    "Missing C#",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:             "step-missing",
					Kind:           "plugin_action",
					Enabled:        true,
					PluginUUID:     "com.mrpoundsign.towncrier.sbcompat",
					PluginActionID: "run_csharp_script",
					Params: map[string]string{
						"script_id": "does-not-exist",
					},
				},
			},
		},
	}

	var seenCalls []string
	var firstCallArgs map[string]string
	eng := NewEngine(store, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		RunPluginAction: func(_ context.Context, _ string, actionID string, args *pluginv1.ActionArgs) (bool, *pluginv1.ActionArgs, error) {
			seenCalls = append(seenCalls, actionID)
			if actionID == "run_csharp_script" {
				firstCallArgs = make(map[string]string, len(args.GetArgs()))
				for k, v := range args.GetArgs() {
					firstCallArgs[k] = v.GetStringVal()
				}
				return true, &pluginv1.ActionArgs{
					Args: map[string]*pluginv1.ActionValue{
						"numValue":       {Kind: &pluginv1.ActionValue_StringVal{StringVal: "32"}},
						"__tc_unset_args": {Kind: &pluginv1.ActionValue_StringVal{StringVal: `["toRemove"]`}},
						"__tc_ignored":   {Kind: &pluginv1.ActionValue_StringVal{StringVal: "skip"}},
					},
				}, nil
			}
			// Simulate return false halting remaining chain steps.
			return false, &pluginv1.ActionArgs{
				Args: map[string]*pluginv1.ActionValue{
					"numValue": {Kind: &pluginv1.ActionValue_StringVal{StringVal: args.GetArgs()["numValue"].GetStringVal()}},
				},
			}, nil
		},
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-cs", map[string]string{
		"rawInput": "32f",
		"platform": "twitch",
		"command":  "!convert",
		"toRemove": "gone",
	})
	require.NoError(t, err)
	require.Equal(t, "stopped", res.Status)
	require.Equal(t, []string{"run_csharp_script", "run_csharp_method"}, seenCalls)

	require.Equal(t, "script-conv", firstCallArgs["__tc_script_id"])
	require.Contains(t, firstCallArgs["__tc_script_code"], "CPHInline")
	require.Equal(t, `["System.Core.dll"]`, firstCallArgs["__tc_script_refs"])
	require.Equal(t, "Execute", firstCallArgs["__tc_method"])
	require.Equal(t, "Twitch", firstCallArgs["__tc_event_source"])
	require.Equal(t, "CommandTriggered", firstCallArgs["__tc_event_type"])
	require.Equal(t, "twitch", firstCallArgs["commandSource"])

	require.Equal(t, "32", res.FinalArgs["numValue"])
	_, hasRemoved := res.FinalArgs["toRemove"]
	require.False(t, hasRemoved)
	_, hasInternal := res.FinalArgs["__tc_ignored"]
	require.False(t, hasInternal)
	_, hasAfter := res.FinalArgs["afterMethod"]
	require.False(t, hasAfter)

	missingRes, err := eng.TestActionByID(context.Background(), "act-missing", nil)
	require.NoError(t, err)
	require.Equal(t, "error", missingRes.Status)
	require.Contains(t, missingRes.Error, "not found in bot config")
}

func TestFollowAgeBroadcasterInfoLookupAndCSharpUserArgs(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.CSharpScripts = []config.BotCSharpScriptDef{
		{
			ID:   "cs-who",
			Code: "public class CPHInline { public bool Execute() => true; }",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-followage",
			Name:    "FollowageC#",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "sa-bi", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "broadcaster_info"},
				{ID: "sa-lu", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "lookup_user", Target: "%arg0%"},
				{
					ID:             "sa-cs1",
					Kind:           "plugin_action",
					Enabled:        true,
					PluginUUID:     "com.mrpoundsign.towncrier.sbcompat",
					PluginActionID: "run_csharp_script",
					Params:         map[string]string{"script_id": "cs-who"},
				},
				{ID: "sa-fa", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "follow_age", Target: "%follower%"},
			},
		},
	}

	var csArgsSelf map[string]string
	var csArgsTarget map[string]string
	isFollowing := true
	notFollowing := false
	userExists := true

	eng := NewEngine(store, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		PlatformAction: func(_ context.Context, req PlatformActionRequest) (PlatformActionResult, error) {
			switch req.Operation {
			case "broadcaster_info":
				return PlatformActionResult{
					ResolvedID:      "111",
					ResolvedUser:    "streamerchan",
					ResolvedDisplay: "StreamerChan",
					StreamTitle:     "Stream Title",
					Category:        "Just Chatting",
				}, nil
			case "lookup_user":
				if req.Target == "alice" {
					return PlatformActionResult{
						ResolvedID:      "222",
						ResolvedUser:    "alice",
						ResolvedDisplay: "Alice",
						ProfileImageURL: "https://cdn.example/alice.png",
						Description:     "Just streaming",
						BroadcasterType: "partner",
						CreatedAt:       "2020-01-02T00:00:00Z",
						StreamTitle:     "Coding Go",
						Category:        "Software and Game Development",
						CategoryID:      "1469308723",
						Tags:            []string{"Go", "CSharp"},
						UserExists:      &userExists,
					}, nil
				}
				return PlatformActionResult{}, nil
			case "follow_age":
				if req.Target == "Alice" || req.Target == "alice" {
					return PlatformActionResult{
						IsFollowing: &isFollowing,
						FollowedAt:  time.Now().Add(-40 * 24 * time.Hour),
					}, nil
				}
				return PlatformActionResult{IsFollowing: &notFollowing}, nil
			default:
				return PlatformActionResult{}, nil
			}
		},
		RunPluginAction: func(_ context.Context, _ string, _ string, args *pluginv1.ActionArgs) (bool, *pluginv1.ActionArgs, error) {
			captured := make(map[string]string, len(args.GetArgs()))
			for k, v := range args.GetArgs() {
				captured[k] = v.GetStringVal()
			}
			if _, hasTarget := captured["targetUser"]; hasTarget {
				csArgsTarget = captured
				return true, &pluginv1.ActionArgs{
					Args: map[string]*pluginv1.ActionValue{
						"follower": {Kind: &pluginv1.ActionValue_StringVal{StringVal: captured["targetUser"]}},
					},
				}, nil
			}
			csArgsSelf = captured
			return true, &pluginv1.ActionArgs{
				Args: map[string]*pluginv1.ActionValue{
					"follower": {Kind: &pluginv1.ActionValue_StringVal{StringVal: captured["user"]}},
				},
			}, nil
		},
	})
	defer func() { _ = eng.Close() }()

	// 1. Self check: no %arg0% (and stale empty/present targetUser) -> targetUser cleared and omitted in C#.
	resSelf, err := eng.TestActionByID(context.Background(), "act-followage", map[string]string{
		"user":        "mrpoundsign",
		"displayName": "MrPoundsign",
		"targetUser":  "stale",
	})
	require.NoError(t, err)
	require.Equal(t, "completed", resSelf.Status)
	_, hasTargetSelf := csArgsSelf["targetUser"]
	require.False(t, hasTargetSelf)
	require.Equal(t, "MrPoundsign", csArgsSelf["user"])
	require.Equal(t, "mrpoundsign", csArgsSelf["userName"])
	require.Equal(t, "StreamerChan", resSelf.FinalArgs["broadcastUser"])
	require.Equal(t, "false", resSelf.FinalArgs["isFollowing"])
	_, hasFollowAgeSelf := resSelf.FinalArgs["followAgeLong"]
	require.False(t, hasFollowAgeSelf)

	// 2. Target check: %arg0% = "alice" -> lookup_user sets targetUser="Alice", follow_age sets followAgeLong.
	resTarget, err := eng.TestActionByID(context.Background(), "act-followage", map[string]string{
		"user":        "mrpoundsign",
		"displayName": "MrPoundsign",
		"arg0":        "alice",
	})
	require.NoError(t, err)
	require.Equal(t, "completed", resTarget.Status)
	require.Equal(t, "Alice", csArgsTarget["targetUser"])
	require.Equal(t, "true", resTarget.FinalArgs["isFollowing"])
	require.NotEmpty(t, resTarget.FinalArgs["followAgeLong"])
	require.NotEmpty(t, resTarget.FinalArgs["followAgeShort"])
	require.NotEmpty(t, resTarget.FinalArgs["followAgeDays"])
	require.Equal(t, "https://cdn.example/alice.png", resTarget.FinalArgs["targetUserProfileImageUrl"])
	require.Equal(t, "Just streaming", resTarget.FinalArgs["targetDescription"])
	require.Equal(t, "true", resTarget.FinalArgs["targetIsPartner"])
	require.Equal(t, "false", resTarget.FinalArgs["targetIsAffiliate"])
	require.Equal(t, "Software and Game Development", resTarget.FinalArgs["game"])
	require.Equal(t, "1469308723", resTarget.FinalArgs["gameId"])
	require.Equal(t, "Coding Go", resTarget.FinalArgs["status"])
	require.Equal(t, "Go, CSharp", resTarget.FinalArgs["tags"])
	require.Equal(t, "Go,CSharp", resTarget.FinalArgs["tagsDelimited"])

	// Verify calendar duration formatting.
	longStr, shortStr, _, _, _, _, _, _ := formatFollowAgeComponents(time.Date(2024, 1, 10, 12, 0, 0, 0, time.UTC), time.Date(2026, 4, 24, 12, 0, 0, 0, time.UTC))
	require.Equal(t, "2 years, 3 months, 14 days", longStr)
	require.Equal(t, "2y 3mo 14d", shortStr)

	longSubDay, shortSubDay, _, _, _, _, _, _ := formatFollowAgeComponents(time.Date(2026, 4, 24, 9, 15, 0, 0, time.UTC), time.Date(2026, 4, 24, 12, 20, 0, 0, time.UTC))
	require.Equal(t, "3 hours, 5 minutes", longSubDay)
	require.Equal(t, "3h 5m", shortSubDay)
}
