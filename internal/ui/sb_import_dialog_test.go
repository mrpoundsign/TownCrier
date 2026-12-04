package ui

import (
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"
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
