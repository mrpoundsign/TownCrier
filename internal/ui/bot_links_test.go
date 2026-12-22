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
	view.commandsBrowser.selectAndReveal("cmd-1", "")
	view.triggersBrowser.selectAndReveal("trig-1", "")
	view.timersBrowser.selectAndReveal("tm-1", "")
	view.voiceBrowser.selectAndReveal("vc-1", "")
	view.refreshCommandsAndTriggers(cfg.Bot)
	view.refreshTimersAndVoice(cfg.Bot)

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

	// Navigate to Command pill -> switches to Commands & Voice tab, Chat Commands page, clears search, expands group, selects item, and opens Edit Command dialog.
	view.commandsBrowser.searchEntry.SetText("nonexistent-cmd")
	view.navigateToLink(botAssocLink{Kind: "command", ID: "cmd-1"})
	require.Equal(t, view.commandsVoiceTabItem, view.subTabs.Selected())
	require.Equal(t, "Chat Commands", view.commandsPanel.ActiveSectionLabel())
	require.Empty(t, view.commandsBrowser.searchEntry.Text)
	require.Equal(t, "cmd-1", view.commandsBrowser.selectedID)
	require.NotNil(t, win.Canvas().Overlays().Top())
	win.Canvas().Overlays().Remove(win.Canvas().Overlays().Top())

	// Navigate to Trigger pill -> switches to Triggers & Timers tab, Event Triggers page, clears search, selects item, and opens Edit Trigger dialog.
	view.triggersBrowser.searchEntry.SetText("nonexistent-trig")
	view.navigateToLink(botAssocLink{Kind: "trigger", ID: "trig-1"})
	require.Equal(t, view.triggersTimersTabItem, view.subTabs.Selected())
	require.Equal(t, "Event Triggers", view.triggersTimersPanel.ActiveSectionLabel())
	require.Empty(t, view.triggersBrowser.searchEntry.Text)
	require.Equal(t, "trig-1", view.triggersBrowser.selectedID)
	require.NotNil(t, win.Canvas().Overlays().Top())
	win.Canvas().Overlays().Remove(win.Canvas().Overlays().Top())

	// Navigate to Timer pill -> switches to Triggers & Timers tab, Interval Timers page, clears search, selects item, and opens Edit Timer dialog.
	view.timersBrowser.searchEntry.SetText("nonexistent-timer")
	view.navigateToLink(botAssocLink{Kind: "timer", ID: "tm-1"})
	require.Equal(t, view.triggersTimersTabItem, view.subTabs.Selected())
	require.Equal(t, "Interval Timers", view.triggersTimersPanel.ActiveSectionLabel())
	require.Empty(t, view.timersBrowser.searchEntry.Text)
	require.Equal(t, "tm-1", view.timersBrowser.selectedID)
	require.NotNil(t, win.Canvas().Overlays().Top())
	win.Canvas().Overlays().Remove(win.Canvas().Overlays().Top())

	// Navigate to Voice pill -> switches to Commands & Voice tab, Whisper Voice page, clears search, selects item, and opens Edit Voice Command dialog.
	view.voiceBrowser.searchEntry.SetText("nonexistent-vc")
	view.navigateToLink(botAssocLink{Kind: "voice", ID: "vc-1"})
	require.Equal(t, view.commandsVoiceTabItem, view.subTabs.Selected())
	require.Equal(t, "Whisper Voice", view.commandsPanel.ActiveSectionLabel())
	require.Empty(t, view.voiceBrowser.searchEntry.Text)
	require.Equal(t, "vc-1", view.voiceBrowser.selectedID)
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

func TestBotLinkCodeRabbitEdgeCases(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	win := fyneApp.NewWindow("Bot Link Edge Cases")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-overlay",
			Name:    "Overlay & Regex Target",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "ov-1", Kind: "overlay_visibility", Target: "tts", Mode: "toggle", Enabled: true},
				// Action-mode repeat with stale inline body referencing act-stale should NOT index act-stale.
				{
					ID:             "rep-act",
					Kind:           "repeat",
					Mode:           "action",
					RepeatCount:    "2",
					TargetActionID: "act-dup-1",
					SubActions: []config.BotSubActionDef{
						{ID: "stale-call", Kind: "run_action", TargetActionID: "act-stale", Enabled: true},
					},
				},
				{ID: "bc-act", Kind: "bot_control", Operation: "set_action_enabled", Target: "Shared Name", Enabled: true},
				{ID: "bc-cmd", Kind: "bot_control", Operation: "set_command_enabled", Target: "Shared Cmd", Enabled: true},
			},
		},
		{ID: "act-dup-1", Name: "Shared Name", Enabled: true},
		{ID: "act-dup-2", Name: "Shared Name", Enabled: true},
		{ID: "act-stale", Name: "Stale Target", Enabled: true},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-a", Name: "Shared Cmd", Trigger: "!shared1", Enabled: true, ActionID: "act-dup-1"},
		{ID: "cmd-b", Name: "Shared Cmd", Trigger: "!shared2", Enabled: true, ActionID: "act-dup-2"},
	}
	cfg.Bot.Triggers = []config.BotTriggerDef{
		// Name-based ActionID rather than raw ID.
		{ID: "trig-by-name", Name: "Named Trigger", Source: "platform_event", EventKind: "follow", Enabled: true, ActionID: "Overlay & Regex Target"},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-regex", Name: "Regex Voice", Phrase: "(hi, hello) there", MatchMode: "regex", Enabled: true, ActionID: "Overlay & Regex Target"},
	}

	view := NewBotTabView(win, nil, nil)
	idx := buildBotLinkIndex(cfg.Bot, view)

	// 1. Overlay step summary uses ASCII punctuation in tooltip (no '•').
	actTooltip := formatActionLinkTooltip(cfg.Bot.Actions[0], cfg.Bot, view, "Action")
	require.NotContains(t, actTooltip, "•")
	require.NotContains(t, actTooltip, "→")
	require.Contains(t, actTooltip, "Unified Overlay: Toggle -")

	// 2. Regex voice command tooltip does not expand "(hi, hello)" as 2 variants.
	vcTooltip := formatVoiceLinkTooltip(cfg.Bot.VoiceCommands[0], cfg.Bot, view)
	require.NotContains(t, vcTooltip, "variants")
	require.Contains(t, vcTooltip, "Regular Expression (Regex)")

	// 3. Name-based ActionID resolves to canonical act-overlay for target, incoming, and sibling links.
	trigLink := idx.actionTargetLink(cfg.Bot, "Overlay & Regex Target", view)
	require.Equal(t, "action", trigLink.Kind)
	require.Equal(t, "act-overlay", trigLink.ID)
	require.Len(t, idx.incomingByAction["act-overlay"], 2)
	sibs := idx.siblingLinksFor("Overlay & Regex Target", "trigger", "trig-by-name")
	require.Len(t, sibs, 1)
	require.Equal(t, "vc-regex", sibs[0].ID)

	// 4. Stale SubActions on action-mode repeat are ignored.
	require.Empty(t, idx.incomingByAction["act-stale"])
	for _, out := range idx.outgoingByAction["act-overlay"] {
		require.NotEqual(t, "act-stale", out.ID)
	}

	// 5. Bot Control targeting a shared name links ALL matching actions and commands.
	require.Len(t, idx.incomingByAction["act-dup-1"], 2) // cmd-a + caller_action(act-overlay)
	require.Len(t, idx.incomingByAction["act-dup-2"], 2) // cmd-b + caller_action(act-overlay)
	var cmdOutCount int
	for _, out := range idx.outgoingByAction["act-overlay"] {
		if out.Kind == "command" {
			cmdOutCount++
		}
	}
	require.Equal(t, 2, cmdOutCount)
}

func TestBotLinkDeckVisualTooltipsAndActionResolutionParity(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	win := fyneApp.NewWindow("Bot Link Parity")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-caller",
			Name:    "Caller",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-vis", Kind: "deck_visual", TargetActionID: "act-visual", Enabled: true},
				{ID: "s-run", Kind: "run_action", TargetActionID: "act-run", Enabled: true},
				{ID: "s-greek", Kind: "run_action", TargetActionID: "ος", Enabled: true},
			},
		},
		{ID: "act-visual", Name: "Visual Tile", Enabled: true},
		{ID: "act-run", Name: "Run Target", Enabled: true},
		{ID: "a", Name: "b", Enabled: true},
		{ID: "b", Name: "Second", Enabled: true},
		{ID: "act-greek", Name: "ΟΣ", Enabled: true},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-ambig", Name: "Ambig", Trigger: "!ambig", Enabled: true, ActionID: "b"},
	}

	view := NewBotTabView(win, nil, nil)
	idx := buildBotLinkIndex(cfg.Bot, view)

	// 1. deck_visual tooltips use visual-update phrasing while run_action keeps call phrasing.
	outTooltips := make(map[string]string)
	for _, out := range idx.outgoingByAction["act-caller"] {
		outTooltips[out.ID] = out.Tooltip
		require.NotEqual(t, "missing_action", out.Kind)
	}
	require.Contains(t, outTooltips["act-visual"], "Updates Deck Visual")
	require.NotContains(t, outTooltips["act-visual"], "Calls Action")
	require.Contains(t, outTooltips["act-run"], "Calls Action")

	require.Len(t, idx.incomingByAction["act-visual"], 1)
	require.Contains(t, idx.incomingByAction["act-visual"][0].Tooltip, "Deck Visual updated by")
	require.Len(t, idx.incomingByAction["act-run"], 1)
	require.Contains(t, idx.incomingByAction["act-run"][0].Tooltip, "Called by Action")

	// 2. First-match resolution parity with engine.go: targeting "b" picks {ID:"a", Name:"b"} before {ID:"b", Name:"Second"}.
	ambigLink := idx.actionTargetLink(cfg.Bot, "b", view)
	require.Equal(t, "action", ambigLink.Kind)
	require.Equal(t, "a", ambigLink.ID)
	require.Len(t, idx.incomingByAction["a"], 1)
	require.Equal(t, "cmd-ambig", idx.incomingByAction["a"][0].ID)
	require.Empty(t, idx.incomingByAction["b"])

	// 3. Unicode EqualFold matching: "ΟΣ" matches "ος".
	require.Contains(t, outTooltips["act-greek"], "Calls Action")
	require.Len(t, idx.incomingByAction["act-greek"], 1)
}
