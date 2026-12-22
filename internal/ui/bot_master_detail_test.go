package ui

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func sidebarRowTitles(box *fyne.Container) []string {
	if box == nil {
		return nil
	}
	out := make([]string, 0, len(box.Objects))
	for _, obj := range box.Objects {
		if r, ok := obj.(*actionSidebarRow); ok {
			out = append(out, r.title)
		}
	}
	return out
}

func TestBotMasterDetail_CategoriesSearchAndSortingAcrossAllFiveSections(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Action One", Enabled: true},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-z", Name: "Zebra", Trigger: "!aa", Group: "Fun", Enabled: false, ActionID: "act-1"},
		{ID: "cmd-a", Name: "Alpha", Trigger: "!zz", Group: "Fun", Enabled: true, ActionID: "act-1"},
		{ID: "cmd-u", Name: "ModHelp", Trigger: "!mod", Enabled: true, ActionID: "act-1"},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-b", Name: "Bravo", Phrase: "alpha phrase", Group: "Audio", Enabled: false, MatchMode: "contains", ActionID: "act-1"},
		{ID: "vc-a", Name: "Alpha", Phrase: "zulu phrase", Group: "Audio", Enabled: true, MatchMode: "contains", ActionID: "act-1"},
		{ID: "vc-u", Name: "Solo", Phrase: "solo phrase", Enabled: true, MatchMode: "exact", ActionID: "act-1"},
	}
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{ID: "tr-obs", Name: "Mic Mute", Source: "obs_event", EventKind: "InputMuteStateChanged", Group: "OBS", Enabled: true, ActionID: "act-1"},
		{ID: "tr-sub", Name: "New Sub", Source: "platform_event", Platform: "twitch", EventKind: "sub", Group: "Alerts", Enabled: false, ActionID: "act-1"},
		{ID: "tr-un", Name: "Follow", Source: "platform_event", Platform: "twitch", EventKind: "follow", Enabled: true, ActionID: "act-1"},
	}
	cfg.Bot.Timers = []config.BotTimerDef{
		{ID: "tm-long", Name: "Discord", IntervalSeconds: 600, Group: "Socials", Enabled: false, ActionID: "act-1"},
		{ID: "tm-short", Name: "Hydrate", IntervalSeconds: 120, Group: "Socials", Enabled: true, ActionID: "act-1"},
		{ID: "tm-un", Name: "Ping", IntervalSeconds: 300, Enabled: true, ActionID: "act-1"},
	}
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "deaths", Group: "Counters", Scope: "global", Kind: "int", DefaultValue: "0"},
		{Name: "api_secret", Group: "Secrets", Scope: "global", Kind: "string", DefaultValue: "super-secret-xyz", Sensitive: true},
		{Name: "session_note", Scope: "session", Kind: "string", DefaultValue: "hello"},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	st := sess.BotEngine().Store()
	require.NoError(t, st.SetGlobalVar("api_secret", "string", "live-secret-token-999", false))
	require.NoError(t, st.SetGlobalVar("temp_counter", "int", "7", false))
	require.NoError(t, st.SetUserVar("twitch", "u-1", "score", "int", "10"))

	win := fyneApp.NewWindow("Master Detail Test")
	defer win.Close()
	view := NewBotTabView(win, sess, nil)
	tabs := view.Build().(*container.AppTabs)
	win.SetContent(tabs)
	win.Resize(fyne.NewSize(1100, 720))

	// 1. Chat Commands: collapsed by default, grouped Fun + Ungrouped, expand all, sort modes, search + Escape.
	require.Equal(t, []string{"Fun", "Ungrouped"}, sidebarRowTitles(view.commandsBrowser.sidebarBox))
	view.commandsBrowser.expandAll()
	view.refreshCommandsAndTriggers(sess.Config().Bot)
	require.Equal(t, []string{"Fun", "Alpha", "Zebra", "Ungrouped", "ModHelp"}, sidebarRowTitles(view.commandsBrowser.sidebarBox))

	view.commandsBrowser.sortSelect.SetSelected("Trigger (A–Z)")
	require.Equal(t, []string{"Fun", "Zebra", "Alpha", "Ungrouped", "ModHelp"}, sidebarRowTitles(view.commandsBrowser.sidebarBox))

	view.commandsBrowser.sortSelect.SetSelected("Name (Z–A)")
	require.Equal(t, []string{"Fun", "Zebra", "Alpha", "Ungrouped", "ModHelp"}, sidebarRowTitles(view.commandsBrowser.sidebarBox))

	view.commandsBrowser.sortSelect.SetSelected("Enabled First")
	require.Equal(t, []string{"Fun", "Alpha", "Zebra", "Ungrouped", "ModHelp"}, sidebarRowTitles(view.commandsBrowser.sidebarBox))

	// Multi-word search + Enter selects first visible match.
	view.commandsBrowser.searchEntry.SetText("fun !aa")
	require.Equal(t, []string{"Fun", "Zebra"}, sidebarRowTitles(view.commandsBrowser.sidebarBox))
	view.commandsBrowser.searchEntry.OnSubmitted(view.commandsBrowser.searchEntry.Text)
	require.Equal(t, "cmd-z", view.commandsBrowser.selectedID)

	// Escape clears search and restores collapsed default state.
	view.commandsBrowser.searchEntry.TypedKey(&fyne.KeyEvent{Name: fyne.KeyEscape})
	require.Empty(t, view.commandsBrowser.searchEntry.Text)
	require.Equal(t, []string{"Fun", "Alpha", "Zebra", "Ungrouped", "ModHelp"}, sidebarRowTitles(view.commandsBrowser.sidebarBox))

	// No-match state & Clear Search button.
	view.commandsBrowser.searchEntry.SetText("zzz-missing")
	var clearBtn *widget.Button
	findWidgetsInTree(view.commandsBrowser.sidebarBox, func(o fyne.CanvasObject) {
		if b, ok := o.(*widget.Button); ok && b.Text == "Clear Search" {
			clearBtn = b
		}
	})
	require.NotNil(t, clearBtn)
	test.Tap(clearBtn)
	require.Empty(t, view.commandsBrowser.searchEntry.Text)

	// 2. Whisper Voice Commands: groups, sort by phrase, search.
	view.voiceBrowser.expandAll()
	view.refreshTimersAndVoice(sess.Config().Bot)
	require.Equal(t, []string{"Audio", "Alpha", "Bravo", "Ungrouped", "Solo"}, sidebarRowTitles(view.voiceBrowser.sidebarBox))
	view.voiceBrowser.sortSelect.SetSelected("Phrase (A–Z)")
	require.Equal(t, []string{"Audio", "Bravo", "Alpha", "Ungrouped", "Solo"}, sidebarRowTitles(view.voiceBrowser.sidebarBox))
	view.voiceBrowser.searchEntry.SetText("bravo alpha")
	require.Equal(t, []string{"Audio", "Bravo"}, sidebarRowTitles(view.voiceBrowser.sidebarBox))
	view.voiceBrowser.clearSearch()

	// 3. Event Triggers: groups, sort by Source & Event, Enabled First.
	view.triggersBrowser.expandAll()
	view.refreshCommandsAndTriggers(sess.Config().Bot)
	require.Equal(t, []string{"Alerts", "New Sub", "OBS", "Mic Mute", "Ungrouped", "Follow"}, sidebarRowTitles(view.triggersBrowser.sidebarBox))
	view.triggersBrowser.searchEntry.SetText("obs mute")
	require.Equal(t, []string{"OBS", "Mic Mute"}, sidebarRowTitles(view.triggersBrowser.sidebarBox))
	view.triggersBrowser.clearSearch()

	// 4. Interval Timers: groups, interval sorting.
	view.timersBrowser.expandAll()
	view.refreshTimersAndVoice(sess.Config().Bot)
	require.Equal(t, []string{"Socials", "Discord", "Hydrate", "Ungrouped", "Ping"}, sidebarRowTitles(view.timersBrowser.sidebarBox))
	view.timersBrowser.sortSelect.SetSelected("Interval (Short → Long)")
	require.Equal(t, []string{"Socials", "Hydrate", "Discord", "Ungrouped", "Ping"}, sidebarRowTitles(view.timersBrowser.sidebarBox))
	view.timersBrowser.sortSelect.SetSelected("Interval (Long → Short)")
	require.Equal(t, []string{"Socials", "Discord", "Hydrate", "Ungrouped", "Ping"}, sidebarRowTitles(view.timersBrowser.sidebarBox))

	// 5. Variables: custom groups, Ungrouped, Runtime (Undeclared), Per-User buckets.
	view.varsBrowser.expandAll()
	view.refreshQueuesAndVars(sess.Config().Bot)
	require.Equal(t, []string{
		"Counters", "deaths",
		"Secrets", "api_secret",
		"Ungrouped", "session_note",
		"Runtime (Undeclared)", "temp_counter",
		"Per-User", "score",
	}, sidebarRowTitles(view.varsBrowser.sidebarBox))

	// Sensitive variable values and defaults MUST NOT be searchable.
	view.varsBrowser.searchEntry.SetText("super-secret-xyz")
	require.Empty(t, sidebarRowTitles(view.varsBrowser.sidebarBox))
	view.varsBrowser.searchEntry.SetText("live-secret-token-999")
	require.Empty(t, sidebarRowTitles(view.varsBrowser.sidebarBox))
	// Variable name itself IS searchable.
	view.varsBrowser.searchEntry.SetText("api_secret")
	require.Equal(t, []string{"Secrets", "api_secret"}, sidebarRowTitles(view.varsBrowser.sidebarBox))
	view.varsBrowser.clearSearch()

	// 6. Setting a Group on a Runtime variable promotes it to Declared and moves it into that group.
	rtKey := runtimeVarCardKey(false, "temp_counter")
	view.varsBrowser.selectAndReveal(rtKey, varFallbackRuntimeKey)
	view.setVarExpanded(rtKey, true)
	view.refreshQueuesAndVars(sess.Config().Bot)

	var groupSel *widget.SelectEntry
	var saveBtn *widget.Button
	findWidgetsInTree(view.varsBox, func(o fyne.CanvasObject) {
		if se, ok := o.(*widget.SelectEntry); ok {
			groupSel = se
		}
		if b, ok := o.(*widget.Button); ok && b.Text == "Save Changes" {
			saveBtn = b
		}
	})
	require.NotNil(t, groupSel, "expected Group SelectEntry inside runtime variable editor")
	require.NotNil(t, saveBtn, "expected Save Changes button inside runtime variable editor")
	groupSel.SetText("Counters")
	test.Tap(saveBtn)

	var found bool
	for _, dv := range sess.Config().Bot.Variables {
		if dv.Name == "temp_counter" && dv.Group == "Counters" && dv.Scope == "global" {
			found = true
			break
		}
	}
	require.True(t, found, "expected runtime variable temp_counter to be promoted to Declared group Counters")
	require.Equal(t, varCardKey("global", "temp_counter"), view.varsBrowser.selectedID)
	require.Contains(t, sidebarRowTitles(view.varsBrowser.sidebarBox), "temp_counter")
}
