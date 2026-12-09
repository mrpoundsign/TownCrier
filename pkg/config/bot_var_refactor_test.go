package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRefactorBotVariableUsages_GlobalAndSession(t *testing.T) {
	cfg := BotAutomationConfig{
		Enabled: true,
		Actions: []BotActionDef{
			{
				ID:      "act-1",
				Name:    "Shoutout Flow",
				Enabled: true,
				SubActions: []BotSubActionDef{
					{
						ID:        "sa-1",
						Kind:      "set_var",
						Enabled:   true,
						Scope:     "global_persistent",
						Key:       "foo",
						VarKind:   "list",
						ValueMode: "list_add_unique",
						Value:     "%user% (%global.foo.count%)",
					},
					{
						ID:       "sa-2",
						Kind:     "if_else",
						Enabled:  true,
						LHS:      "%global.foo%",
						Operator: "list_contains",
						RHS:      "%user%",
						ThenSubActions: []BotSubActionDef{
							{
								ID:      "sa-2a",
								Kind:    "send_chat",
								Enabled: true,
								Text:    "50% off! List: %global.foo.join%, first=%global.foo[0]%, rand=%global.foo.random%, len=%global.foo.length% (unrelated: %global.foobar%)",
							},
						},
						ElseSubActions: []BotSubActionDef{
							{
								ID:             "sa-2b",
								Kind:           "foreach",
								Enabled:        true,
								ListSource:     "%global.foo%",
								TargetActionID: "act-2",
							},
						},
					},
					{
						ID:        "sa-3",
						Kind:      "inc_var",
						Enabled:   true,
						Scope:     "session",
						Key:       "deaths",
						Delta:     1,
					},
					{
						ID:      "sa-4",
						Kind:    "http_request",
						Enabled: true,
						URL:     "https://example.com?d=%session.deaths%",
						Headers: map[string]string{"X-Deaths": "%session.deaths%"},
						SaveVar: "deaths",
					},
					{
						ID:      "sa-5",
						Kind:    "obs",
						Enabled: true,
						OBSScene: "%global.foo[1]%",
					},
				},
			},
			{
				ID:      "act-2",
				Name:    "Unrelated Action",
				Enabled: true,
				SubActions: []BotSubActionDef{
					{
						ID:      "sa-u1",
						Kind:    "speak_tts",
						Enabled: true,
						Text:    "Keeping %global.foobar% and %session.other%",
					},
				},
			},
		},
	}

	// Rename + move global.foo -> session.shoutouts
	stats := RefactorBotVariableUsages(&cfg, "global", "foo", "session", "shoutouts", "list")
	require.Equal(t, 1, stats.ActionsUpdated)
	require.Equal(t, 9, stats.ReferencesUpdated)

	sa1 := cfg.Actions[0].SubActions[0]
	require.Equal(t, "session", sa1.Scope)
	require.Equal(t, "shoutouts", sa1.Key)
	require.Equal(t, "%user% (%session.shoutouts.count%)", sa1.Value)

	sa2 := cfg.Actions[0].SubActions[1]
	require.Equal(t, "%session.shoutouts%", sa2.LHS)
	require.Equal(t, "50% off! List: %session.shoutouts.join%, first=%session.shoutouts[0]%, rand=%session.shoutouts.random%, len=%session.shoutouts.length% (unrelated: %global.foobar%)", sa2.ThenSubActions[0].Text)
	require.Equal(t, "%session.shoutouts%", sa2.ElseSubActions[0].ListSource)

	sa5 := cfg.Actions[0].SubActions[4]
	require.Equal(t, "%session.shoutouts[1]%", sa5.OBSScene)

	// Unrelated action untouched
	require.Equal(t, "Keeping %global.foobar% and %session.other%", cfg.Actions[1].SubActions[0].Text)

	// Rename session.deaths -> session.ripCount (includes SaveVar and Headers)
	stats2 := RefactorBotVariableUsages(&cfg, "session", "deaths", "session", "ripCount", "int")
	require.Equal(t, 1, stats2.ActionsUpdated)
	require.Equal(t, 4, stats2.ReferencesUpdated)
	require.Equal(t, "ripCount", cfg.Actions[0].SubActions[2].Key)
	require.Equal(t, "https://example.com?d=%session.ripCount%", cfg.Actions[0].SubActions[3].URL)
	require.Equal(t, "%session.ripCount%", cfg.Actions[0].SubActions[3].Headers["X-Deaths"])
	require.Equal(t, "ripCount", cfg.Actions[0].SubActions[3].SaveVar)
}

func TestRefactorBotVariableUsages_RetypeClearsIncompatibleMode(t *testing.T) {
	cfg := BotAutomationConfig{
		Actions: []BotActionDef{
			{
				ID:      "act-1",
				Enabled: true,
				SubActions: []BotSubActionDef{
					{
						ID:        "sa-1",
						Kind:      "set_var",
						Enabled:   true,
						Scope:     "global_persistent",
						Key:       "items",
						VarKind:   "list",
						ValueMode: "list_add_unique",
						Value:     "Alice",
					},
				},
			},
		},
	}

	stats := RefactorBotVariableUsages(&cfg, "global", "items", "global", "items", "string")
	require.Equal(t, 1, stats.ActionsUpdated)
	require.Equal(t, 1, stats.ReferencesUpdated)
	require.Equal(t, "string", cfg.Actions[0].SubActions[0].VarKind)
	require.Equal(t, "", cfg.Actions[0].SubActions[0].ValueMode)
}

func TestRefactorActionVariableUsages(t *testing.T) {
	act := BotActionDef{
		ID:      "act-local",
		Enabled: true,
		SubActions: []BotSubActionDef{
			{
				ID:      "sa-1",
				Kind:    "set_var",
				Enabled: true,
				Scope:   "action",
				Key:     "tmp",
				VarKind: "string",
				Value:   "hello",
			},
			{
				ID:       "sa-2",
				Kind:     "if_else",
				Enabled:  true,
				LHS:      "%action.tmp%",
				Operator: "neq",
				RHS:      "",
				ThenSubActions: []BotSubActionDef{
					{
						ID:      "sa-2a",
						Kind:    "send_chat",
						Enabled: true,
						Text:    "a=%action.tmp% l=%local.tmp% g=%global.tmp%",
					},
				},
			},
		},
	}

	n := RefactorActionVariableUsages(&act, "tmp", "greeting", "string")
	require.Equal(t, 4, n)
	require.Equal(t, "greeting", act.SubActions[0].Key)
	require.Equal(t, "%action.greeting%", act.SubActions[1].LHS)
	require.Equal(t, "a=%action.greeting% l=%local.greeting% g=%global.tmp%", act.SubActions[1].ThenSubActions[0].Text)
}

func TestRefactorBotVariableUsages_DeckVisualAndPreserveInternalParams(t *testing.T) {
	cfg := BotAutomationConfig{
		Actions: []BotActionDef{
			{
				ID:      "act-mic",
				Name:    "Toggle Mic",
				Enabled: true,
				DeckVisual: &BotDeckVisualDef{
					Title:    "MIC",
					Subtitle: "LIVE",
					Color:    "#22C55E",
					Icon:     "mic",
				},
				SubActions: []BotSubActionDef{
					{
						ID:             "sa-1",
						Kind:           "deck_visual",
						Enabled:        true,
						TargetActionID: "act-mic",
						DeckVisual: &BotDeckVisualDef{
							Title:           "%session.micTitle%",
							Subtitle:        "STATE:%session.micTitle%",
							Color:           "%session.micColor%",
							BackgroundColor: "%session.micBg%",
						},
					},
					{
						ID:             "sa-2",
						Kind:           "plugin_action",
						Enabled:        true,
						PluginUUID:     "p1",
						PluginActionID: "a1",
						Params: map[string]string{
							"__tc_script_ref": "%session.micTitle%",
							"mode":            "%session.micTitle%",
						},
					},
				},
			},
		},
	}

	cloned := cloneBotAutomationConfig(cfg)
	cloned.Actions[0].DeckVisual.Color = "#EF4444"
	require.Equal(t, "#22C55E", cfg.Actions[0].DeckVisual.Color)

	stats := RefactorBotVariableUsages(&cfg, "session", "micTitle", "global", "micLabel", "string")
	require.Equal(t, 1, stats.ActionsUpdated)
	require.Equal(t, 3, stats.ReferencesUpdated)
	dv := cfg.Actions[0].SubActions[0].DeckVisual
	require.Equal(t, "%global.micLabel%", dv.Title)
	require.Equal(t, "STATE:%global.micLabel%", dv.Subtitle)
	require.Equal(t, "%session.micColor%", dv.Color)
	require.Equal(t, "%session.micTitle%", cfg.Actions[0].SubActions[1].Params["__tc_script_ref"])
	require.Equal(t, "%global.micLabel%", cfg.Actions[0].SubActions[1].Params["mode"])
}

func TestRefactorAndCloneBotRepeatCount(t *testing.T) {
	cfg := BotAutomationConfig{
		Enabled: true,
		Actions: []BotActionDef{
			{
				ID:      "act-1",
				Enabled: true,
				SubActions: []BotSubActionDef{
					{
						ID:             "sa-rep",
						Kind:           "repeat",
						Enabled:        true,
						RepeatCount:    "%global.beeps%",
						TargetActionID: "act-beep",
						DelayMs:        250,
						StopOnBreak:    true,
					},
				},
			},
		},
	}

	cloned := cloneBotAutomationConfig(cfg)
	cloned.Actions[0].SubActions[0].RepeatCount = "9"
	require.Equal(t, "%global.beeps%", cfg.Actions[0].SubActions[0].RepeatCount)

	stats := RefactorBotVariableUsages(&cfg, "global", "beeps", "session", "beepCount", "int")
	require.Equal(t, 1, stats.ActionsUpdated)
	require.Equal(t, 1, stats.ReferencesUpdated)
	require.Equal(t, "%session.beepCount%", cfg.Actions[0].SubActions[0].RepeatCount)
}

func TestNormalizeCommentColor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{in: "#0080FF", want: "#0080ff"},
		{in: " 0080ff ", want: "#0080ff"},
		{in: "#08F", want: "#0088ff"},
		{in: "#FF0080FF", want: "#0080ff"},
		{in: "80112233", want: "#112233"},
		{in: "", want: ""},
		{in: "not-a-color", want: ""},
		{in: "#12345", want: ""},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, NormalizeCommentColor(tc.in), "input=%q", tc.in)
	}
}

func TestSensitiveVariableHelpersAndClone(t *testing.T) {
	t.Parallel()
	cfg := BotAutomationConfig{
		Variables: []BotVariableDef{
			{Name: "apiKey", Scope: "global", Kind: "string", DefaultValue: "sec-1", Sensitive: true},
			{Name: "sessTok", Scope: "session", Kind: "string", DefaultValue: "tok-2", Sensitive: true},
			{Name: "publicVar", Scope: "global", Kind: "string", DefaultValue: "hello", Sensitive: false},
		},
		Actions: []BotActionDef{
			{
				ID:   "act-1",
				Name: "Act",
				Variables: []BotVariableDef{
					{Name: "localSec", Scope: "action", Kind: "string", DefaultValue: "loc", Sensitive: true},
					{Name: "localPub", Scope: "action", Kind: "string", DefaultValue: "pub", Sensitive: false},
				},
			},
		},
	}

	require.True(t, cfg.IsVariableSensitive("global", "apiKey"))
	require.True(t, cfg.IsVariableSensitive("global_persistent", "APIKEY"))
	require.True(t, cfg.IsVariableSensitive("session", "sesstok"))
	require.True(t, cfg.IsVariableSensitive("global_ephemeral", "sessTok"))
	require.False(t, cfg.IsVariableSensitive("global", "publicVar"))
	require.False(t, cfg.IsVariableSensitive("user_persistent", "apiKey"))

	require.True(t, cfg.Actions[0].IsActionVariableSensitive("LOCALSEC"))
	require.False(t, cfg.Actions[0].IsActionVariableSensitive("localPub"))
	require.False(t, cfg.Actions[0].IsActionVariableSensitive("missing"))

	cloned := cloneBotAutomationConfig(cfg)
	cloned.Variables[0].Sensitive = false
	require.True(t, cfg.Variables[0].Sensitive)
	require.True(t, cloned.Actions[0].Variables[0].Sensitive)
}
