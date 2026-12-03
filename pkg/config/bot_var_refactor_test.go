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
