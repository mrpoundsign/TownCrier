package ui

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func findButtonByLabel(obj fyne.CanvasObject, label string) *widget.Button {
	if obj == nil {
		return nil
	}
	switch v := obj.(type) {
	case *widget.Button:
		if v.Text == label {
			return v
		}
		return nil
	case *fyne.Container:
		for _, child := range v.Objects {
			if found := findButtonByLabel(child, label); found != nil {
				return found
			}
		}
	case *container.Scroll:
		return findButtonByLabel(v.Content, label)
	case *container.ThemeOverride:
		return findButtonByLabel(v.Content, label)
	case *container.AppTabs:
		for _, item := range v.Items {
			if found := findButtonByLabel(item.Content, label); found != nil {
				return found
			}
		}
	case *SectionCard:
		if found := findButtonByLabel(v.HeaderRight, label); found != nil {
			return found
		}
		return findButtonByLabel(v.Content, label)
	}
	return nil
}

func TestBotTabIncludesImportSBButton(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Bot Import Button Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	built := view.Build()
	btn := findButtonByLabel(built, "Import .sb…")
	require.NotNil(t, btn, "expected 'Import .sb…' button in Bot → Actions & Sub-Actions header")
}

func TestSBImportDialogPreviewSelectionAndApply(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = false
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("SB Import Dialog Test")
	defer win.Close()

	var importedSummary streamerbot.ApplySummary
	var statusMsg string
	dlg := NewSBImportDialog(win, sess, func(sum streamerbot.ApplySummary) {
		importedSummary = sum
	}, func(msg string) {
		statusMsg = msg
	})

	samplePath := filepath.Join("..", "..", "examples", "streamerbot", "towncrier_sample.sb")
	rawBytes, err := os.ReadFile(samplePath)
	require.NoError(t, err)

	// Invalid payload must return error and leave Session untouched.
	require.Error(t, dlg.LoadPayload("not-valid-export"))
	require.Nil(t, dlg.Result())
	require.True(t, dlg.errorBox.Visible())
	require.Empty(t, sess.Config().Bot.Actions)

	// Valid payload must populate preview without mutating Session.Config() yet.
	require.NoError(t, dlg.LoadPayload(string(rawBytes)))
	require.False(t, dlg.errorBox.Visible())
	res := dlg.Result()
	require.NotNil(t, res)
	require.Equal(t, 4, res.Summary.TotalActions)
	require.Equal(t, 2, res.Summary.SupportedActions)
	require.Equal(t, 2, res.Summary.PartialActions)
	require.Equal(t, 1, res.Summary.TotalCSharpScripts)
	require.Empty(t, sess.Config().Bot.Actions)

	// By default, Supported and Partial actions (all 4 here, since action 4 has both C# and unsupported? Wait: action 4 is Partial with HasCSharp) are checked.
	// Uncheck action 1 ("Twitch Follow Alert + OBS") and action 3 ("Custom C# Counter & Discord Webhook"), keeping 0 and 2.
	require.Contains(t, dlg.actionChecks, 1)
	require.Contains(t, dlg.actionChecks, 3)
	dlg.actionChecks[1].SetChecked(false)
	dlg.actionChecks[3].SetChecked(false)

	sum, err := dlg.Apply()
	require.NoError(t, err)
	require.Equal(t, 2, sum.ActionsAdded)
	require.Equal(t, 1, sum.CommandsAdded)
	require.Equal(t, 0, sum.TriggersAdded)
	require.Equal(t, 1, sum.TimersAdded)
	require.Equal(t, importedSummary.ActionsAdded, sum.ActionsAdded)
	require.Contains(t, statusMsg, "Imported 2 Streamer.bot action(s)")

	updated := sess.Config().Bot
	require.True(t, updated.Enabled)
	require.Len(t, updated.Actions, 2)
	require.Equal(t, "Shoutout Command", updated.Actions[0].Name)
	require.Equal(t, "Stream Reminder Timer", updated.Actions[1].Name)
	require.Len(t, updated.Commands, 1)
	require.True(t, updated.Commands[0].Enabled)
	require.Equal(t, "!so", updated.Commands[0].Trigger)
	require.Equal(t, updated.Actions[0].ID, updated.Commands[0].ActionID)
	require.Len(t, updated.Timers, 1)
	require.Equal(t, updated.Actions[1].ID, updated.Timers[0].ActionID)

	// Enable imported commands checkbox must default to unchecked so disabled SB commands stay disabled.
	require.False(t, dlg.enableCommandsChk.Checked)
	disabledJSON := `{
		"data": {
			"commands": [{"id": "cmd-dis", "name": "Disabled Cmd", "enabled": false, "command": "!disabled"}],
			"actions": [{
				"id": "act-dis",
				"name": "Disabled Test",
				"subActions": [{"id": "s1", "type": 124}],
				"triggers": [{"id": "t1", "type": 401, "commandId": "cmd-dis"}]
			}]
		}
	}`
	require.NoError(t, dlg.LoadPayload(disabledJSON))
	_, err = dlg.Apply()
	require.NoError(t, err)
	cmdsAfter := sess.Config().Bot.Commands
	require.Len(t, cmdsAfter, 2)
	require.False(t, cmdsAfter[1].Enabled)
}

func TestBotTabStreamerBotCompatSettingsAndSecrets(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("SB Compat Tab Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()

	view.sbServerEnabledChk.SetChecked(true)
	view.sbDedicatedChk.SetChecked(false)
	view.sbServerHostEntry.SetText("127.0.0.1")
	view.sbServerPortEntry.SetText("8085")
	view.sbServerPasswordEntry.SetText("srv-pw")
	view.saveSBServerSettings()

	got := sess.Config().Bot.StreamerBot
	require.True(t, got.ServerEnabled)
	require.Equal(t, 8085, got.ServerPort)
	pw, err := secStore.Get(config.SecretStreamerBotServerPassword)
	require.NoError(t, err)
	require.Equal(t, "srv-pw", pw)
	require.True(t, sess.StreamerBotServer().IsEnabled())
	require.True(t, sess.StreamerBotServer().HasPassword())

	// Dedicated port and shared /sb-ws can also be toggled independently (dedicated only).
	view.sbServerEnabledChk.SetChecked(false)
	view.sbDedicatedChk.SetChecked(true)
	view.sbServerPortEntry.SetText("0")
	view.saveSBServerSettings()

	got = sess.Config().Bot.StreamerBot
	require.False(t, got.ServerEnabled)
	require.True(t, got.DedicatedListener)
	require.False(t, sess.StreamerBotServer().IsSharedEnabled())
	require.True(t, sess.StreamerBotServer().IsDedicatedRunning())
	require.True(t, sess.StreamerBotServer().IsActive())

	// Persisted C# scripts render in the C# Sidecar card and can be removed cleanly.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.Bot.CSharpScripts = []config.BotCSharpScriptDef{
			{
				ID:         "cs-1",
				Name:       "Unit Conv",
				ActionID:   "act-1",
				ActionName: "Convert",
				Code:       "public class CPHInline { public bool Execute() { return true; } }",
			},
		}
	}))
	view.Refresh()
	require.Contains(t, view.sbCSharpStatusLbl.Text, "Not Installed")
	require.Len(t, view.sbCSharpScriptsBox.Objects, 1)

	view.removeSBCSharpScript("cs-1")
	require.Empty(t, sess.Config().Bot.CSharpScripts)
}

func TestNestedIfElseSliceHelpersAndCSharpViewerGuard(t *testing.T) {
	require.True(t, isCSharpSidecarStep(config.BotSubActionDef{Kind: "plugin_action", PluginActionID: "run_csharp_script"}))
	require.True(t, isCSharpSidecarStep(config.BotSubActionDef{Kind: "plugin_action", PluginActionID: "run_csharp_method"}))
	require.False(t, isCSharpSidecarStep(config.BotSubActionDef{Kind: "plugin_action", PluginActionID: "custom_action"}))
	require.False(t, isCSharpSidecarStep(config.BotSubActionDef{Kind: "send_chat"}))

	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-nested",
			Name:    "Unit Conversion",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:       "sa-if-cm",
					Kind:     "if_else",
					Enabled:  true,
					LHS:      "%rawInput%",
					Operator: "regex",
					RHS:      "(?i)cm",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "sa-send", Kind: "plugin_action", Enabled: true, PluginUUID: "com.mrpoundsign.towncrier.sbcompat", PluginActionID: "run_csharp_method", Params: map[string]string{"method": "SendMessageToPlatform"}},
						{ID: "sa-msg", Kind: "set_var", Enabled: true, Scope: "arg", Key: "message", Value: "%numValue% cm"},
					},
					ElseSubActions: []config.BotSubActionDef{
						{
							ID: "sa-nested-if", Kind: "if_else", Enabled: true,
							ElseSubActions: []config.BotSubActionDef{
								{ID: "sa-deep", Kind: "break", Enabled: true},
							},
						},
					},
				},
			},
		},
	}

	act := cfg.Bot.Actions[0]
	top, ok := resolveSubActionSlice(&act, nil)
	require.True(t, ok)
	require.Len(t, *top, 1)

	thenSl, ok := resolveSubActionSlice(&act, []subActionBranchRef{{stepIdx: 0, branch: "then"}})
	require.True(t, ok)
	require.Len(t, *thenSl, 2)
	(*thenSl)[0], (*thenSl)[1] = (*thenSl)[1], (*thenSl)[0]
	require.Equal(t, "sa-msg", act.SubActions[0].ThenSubActions[0].ID)

	deepSl, ok := resolveSubActionSlice(&act, []subActionBranchRef{{stepIdx: 0, branch: "else"}, {stepIdx: 0, branch: "else"}})
	require.True(t, ok)
	require.Len(t, *deepSl, 1)
	require.Equal(t, "sa-deep", (*deepSl)[0].ID)

	_, ok = resolveSubActionSlice(&act, []subActionBranchRef{{stepIdx: 9, branch: "then"}})
	require.False(t, ok)

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Nested Steps Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()
	view.expandedActions["act-nested"] = true
	key := view.ifStepExpandKey("act-nested", nil, cfg.Bot.Actions[0].SubActions[0], 0)
	view.expandedIfSteps[key] = true
	view.Refresh()

	require.NotEmpty(t, view.actionsBox.Objects)
}

func collectCanvasTexts(obj fyne.CanvasObject) []string {
	if obj == nil {
		return nil
	}
	var out []string
	switch v := obj.(type) {
	case *canvas.Text:
		out = append(out, v.Text)
	case *fyne.Container:
		for _, child := range v.Objects {
			out = append(out, collectCanvasTexts(child)...)
		}
	case *container.Scroll:
		out = append(out, collectCanvasTexts(v.Content)...)
	case *container.ThemeOverride:
		out = append(out, collectCanvasTexts(v.Content)...)
	}
	return out
}

func TestSBImportDialogUnsupportedStepsPill(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("SB Import Unsupported Steps Pill Test")
	defer win.Close()

	dlg := NewSBImportDialog(win, sess, nil, nil)

	twoUnsupportedJSON := `{
		"data": {
			"commands": [{"id": "c1", "name": "Cmd", "enabled": true, "command": "!c"}],
			"actions": [{
				"id": "a1",
				"name": "Partial Two",
				"subActions": [
					{"id": "s1", "type": 123, "variableName": "v", "value": "1"},
					{"id": "u1", "type": 88888},
					{"id": "u2", "type": 88889}
				],
				"triggers": [{"id": "t1", "type": 401, "commandId": "c1"}]
			}]
		}
	}`
	require.NoError(t, dlg.LoadPayload(twoUnsupportedJSON))
	require.Equal(t, 0, dlg.Result().Summary.UnsupportedActions)
	require.Equal(t, 2, dlg.Result().Summary.UnsupportedSteps)
	require.Contains(t, collectCanvasTexts(dlg.summaryBox), "2 Unsupported Steps")

	oneUnsupportedJSON := `{
		"data": {
			"commands": [{"id": "c1", "name": "Cmd", "enabled": true, "command": "!c"}],
			"actions": [{
				"id": "a1",
				"name": "Partial One",
				"subActions": [
					{"id": "s1", "type": 123, "variableName": "v", "value": "1"},
					{"id": "u1", "type": 88888}
				],
				"triggers": [{"id": "t1", "type": 401, "commandId": "c1"}]
			}]
		}
	}`
	require.NoError(t, dlg.LoadPayload(oneUnsupportedJSON))
	require.Equal(t, 0, dlg.Result().Summary.UnsupportedActions)
	require.Equal(t, 1, dlg.Result().Summary.UnsupportedSteps)
	require.Contains(t, collectCanvasTexts(dlg.summaryBox), "1 Unsupported Step")
}

type failingSaveStore struct {
	config.Store
	saveErr error
}

func (f failingSaveStore) Save(_ *config.Config) error { return f.saveErr }

func TestSBCompatOAuthCheckboxRollbackOnSaveError(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	baseStore := config.NewMemoryStore(cfg)
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), failingSaveStore{
		Store:   baseStore,
		saveErr: errors.New("disk full"),
	})
	t.Cleanup(func() { _ = sess.Close() })

	win := fyneApp.NewWindow("SB OAuth Rollback Test")
	defer win.Close()

	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) {
		lastStatus = msg
	})
	_ = view.Build()
	require.NotNil(t, view.sbAllowOAuthCredsChk)
	require.False(t, view.sbAllowOAuthCredsChk.Checked)

	view.sbAllowOAuthCredsChk.SetChecked(true)
	require.False(t, view.sbAllowOAuthCredsChk.Checked, "checkbox must remain false when enable save fails")
	require.False(t, sess.Config().Bot.StreamerBot.AllowCSharpOAuthCredentials, "effective config must remain false when enable save fails")
	require.Contains(t, lastStatus, "Failed to update Twitch OAuth token access setting")

	// Also verify failed revocation (true -> false) leaves both checkbox and effective config enabled.
	require.NoError(t, sess.ReloadConfig(func() *config.Config {
		c := sess.Config().Clone()
		c.Bot.StreamerBot.AllowCSharpOAuthCredentials = true
		return c
	}()))
	view.Refresh()
	require.True(t, view.sbAllowOAuthCredsChk.Checked)
	lastStatus = ""
	view.sbAllowOAuthCredsChk.SetChecked(false)
	require.True(t, view.sbAllowOAuthCredsChk.Checked, "checkbox must remain true when revoke save fails")
	require.True(t, sess.Config().Bot.StreamerBot.AllowCSharpOAuthCredentials, "effective config must remain true when revoke save fails")
	require.Contains(t, lastStatus, "Failed to update Twitch OAuth token access setting")
}
