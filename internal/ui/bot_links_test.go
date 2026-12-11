package ui

import (
	"fmt"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestBotLinkIndexTooltipsAndNavigation(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-main",
			Name:    "Main Celebration",
			Group:   "Alerts",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "sa-1", Kind: "speak_tts", Enabled: true, Text: "Hello %user%!"},
				{ID: "sa-2", Kind: "run_action", Enabled: true, TargetActionID: "act-sub"},
				{ID: "sa-3", Kind: "run_action", Enabled: true, TargetActionID: "act-missing"},
			},
		},
		{
			ID:      "act-sub",
			Name:    "Sub Beep",
			Group:   "SFX",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "sa-4", Kind: "play_sound", Enabled: true, SoundPreset: "chime"},
			},
		},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-1", Name: "Celebrate", Trigger: "!party", MatchMode: "prefix", Aliases: []string{"!p"}, GlobalCooldownSec: 10, Enabled: true, ActionID: "act-main"},
	}
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{ID: "trig-1", Name: "Raid Party", Source: "platform_event", Platform: "twitch", EventKind: "raid", MinAmount: 5, Enabled: true, ActionID: "act-main"},
	}
	cfg.Bot.Timers = []config.BotTimerDef{
		{ID: "tm-1", Name: "Party Reminder", IntervalSeconds: 300, LiveOnly: true, Enabled: true, ActionID: "act-main"},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-1", Name: "Voice Party", Phrase: "party time", MatchMode: "contains", CooldownSec: 5, Enabled: true, ActionID: "act-main"},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Bot Links Test")
	win.Resize(fyne.NewSize(1000, 720))
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()

	idx := buildBotLinkIndex(cfg.Bot, view)
	require.Len(t, idx.incomingByAction["act-main"], 4)
	require.Len(t, idx.outgoingByAction["act-main"], 2)
	require.Len(t, idx.incomingByAction["act-sub"], 1)
	require.Equal(t, "caller_action", idx.incomingByAction["act-sub"][0].Kind)

	// Verify single-line plain ASCII tooltips across all links.
	for _, links := range [][]botAssocLink{idx.incomingByAction["act-main"], idx.outgoingByAction["act-main"], idx.incomingByAction["act-sub"]} {
		for _, l := range links {
			require.NotEmpty(t, l.Tooltip)
			require.NotContains(t, l.Tooltip, "\n")
			require.NotContains(t, l.Tooltip, "\r")
			require.NotContains(t, l.Tooltip, "•")
		}
	}

	// Verify sibling exclusion.
	cmdSiblings := idx.siblingLinksFor("act-main", "command", "cmd-1")
	require.Len(t, cmdSiblings, 3)
	for _, s := range cmdSiblings {
		require.False(t, s.Kind == "command" && s.ID == "cmd-1")
	}

	// Verify pills render in Commands, Triggers, Timers, Voice Commands, and Actions views.
	collectPillLabels := func(root fyne.CanvasObject) (labels []string, tips []string) {
		var walk func(obj fyne.CanvasObject)
		walk = func(obj fyne.CanvasObject) {
			if obj == nil {
				return
			}
			switch x := obj.(type) {
			case *hoverStatusPillWidget:
				tips = append(tips, x.tooltip)
				walk(x.pill)
			case *fyne.Container:
				for _, ch := range x.Objects {
					walk(ch)
				}
			default:
				if txt, ok := obj.(interface{ Refresh() }); ok {
					_ = txt
				}
			}
			// Collect canvas.Text inside hoverStatusPillWidget via helper
		}
		walk(root)
		return labels, tips
	}
	_, cmdTips := collectPillLabels(view.commandsBox)
	require.NotEmpty(t, cmdTips)
	require.Contains(t, strings.Join(cmdTips, " || "), "Main Celebration")
	require.Contains(t, strings.Join(cmdTips, " || "), "+1 more")

	_, trigTips := collectPillLabels(view.triggersBox)
	require.Contains(t, strings.Join(trigTips, " || "), "Main Celebration")

	_, timerTips := collectPillLabels(view.timersBox)
	require.Contains(t, strings.Join(timerTips, " || "), "Main Celebration")

	_, vcTips := collectPillLabels(view.voiceCmdsBox)
	require.Contains(t, strings.Join(vcTips, " || "), "Main Celebration")

	// Navigate to Action pill -> selects Actions tab, clears search, expands group, selects action.
	view.actionsSearchEntry.SetText("something-nonexistent")
	view.navigateToLink(botAssocLink{Kind: "action", ID: "act-sub"})
	require.Equal(t, view.actionsTabItem, view.subTabs.Selected())
	require.Empty(t, view.actionsSearchEntry.Text)
	require.Equal(t, "act-sub", view.selectedActionID)
	require.True(t, view.expandedActionGroups["sfx"])

	// Navigate to Command pill -> switches to Commands & Voice tab and opens Edit Command dialog.
	view.navigateToLink(botAssocLink{Kind: "command", ID: "cmd-1"})
	require.Equal(t, view.commandsVoiceTabItem, view.subTabs.Selected())
	require.NotNil(t, win.Canvas().Overlays().Top())
	win.Canvas().Overlays().Remove(win.Canvas().Overlays().Top())

	// Navigate to Trigger pill -> switches to Triggers & Timers tab and opens Edit Trigger dialog.
	view.navigateToLink(botAssocLink{Kind: "trigger", ID: "trig-1"})
	require.Equal(t, view.triggersTimersTabItem, view.subTabs.Selected())
	require.NotNil(t, win.Canvas().Overlays().Top())
	win.Canvas().Overlays().Remove(win.Canvas().Overlays().Top())

	// Navigate to Timer pill -> switches to Triggers & Timers tab and opens Edit Timer dialog.
	view.navigateToLink(botAssocLink{Kind: "timer", ID: "tm-1"})
	require.Equal(t, view.triggersTimersTabItem, view.subTabs.Selected())
	require.NotNil(t, win.Canvas().Overlays().Top())
	win.Canvas().Overlays().Remove(win.Canvas().Overlays().Top())

	// Navigate to Voice pill -> switches to Commands & Voice tab and opens Edit Voice Command dialog.
	view.navigateToLink(botAssocLink{Kind: "voice", ID: "vc-1"})
	require.Equal(t, view.commandsVoiceTabItem, view.subTabs.Selected())
	require.NotNil(t, win.Canvas().Overlays().Top())
	win.Canvas().Overlays().Remove(win.Canvas().Overlays().Top())
}

func TestBotLinkOverflowCapping(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	win := fyneApp.NewWindow("Bot Overflow Test")
	defer win.Close()

	links := make([]botAssocLink, 0, 7)
	for i := range 7 {
		links = append(links, botAssocLink{
			Kind:    "command",
			ID:      fmt.Sprintf("cmd-%d", i),
			Label:   fmt.Sprintf("!c%d", i),
			Tooltip: fmt.Sprintf("Command !c%d", i),
			Enabled: true,
		})
	}
	view := NewBotTabView(win, nil, nil)
	flow := buildAssocPillsFlow(view, "Triggered by:", nil, nil, links, botLinkMaxActionCardPills, func() float32 { return 600 }, "Triggered By")
	c := flow.(*fyne.Container)
	// 1 prefix label + 4 visible pills + 1 "+3 more" overflow pill = 6 objects
	require.Len(t, c.Objects, 6)
	overflowWidget, ok := c.Objects[5].(*hoverStatusPillWidget)
	require.True(t, ok)
	require.Contains(t, overflowWidget.tooltip, "Also linked:")
	require.Contains(t, overflowWidget.tooltip, "!c4")
	require.NotContains(t, overflowWidget.tooltip, "\n")

	// Tapping overflow opens searchable picker dialog.
	test.Tap(overflowWidget)
	require.NotNil(t, win.Canvas().Overlays().Top())
	win.Canvas().Overlays().Remove(win.Canvas().Overlays().Top())
}
