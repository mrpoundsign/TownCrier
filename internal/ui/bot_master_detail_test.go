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
	view.varsBrowser.selectAndRevealGroup(rtKey, "", varFallbackRuntimeKey)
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

func TestBotMasterDetail_DraftPreservationGroupNamespacesAndScroll(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "alpha", Group: "General", Scope: "global", Kind: "string", DefaultValue: "orig"},
		{Name: "reserved_var", Group: varFallbackRuntimeKey, Scope: "global", Kind: "string", DefaultValue: "ok"},
	}
	for i := range 20 {
		cfg.Bot.Commands = append(cfg.Bot.Commands, config.BotCommandDef{
			ID:      "cmd-" + string(rune('a'+i)),
			Name:    "Cmd " + string(rune('A'+i)),
			Trigger: "!c" + string(rune('a'+i)),
			Enabled: true,
		})
	}
	for i := range 15 {
		cfg.Bot.Actions = append(cfg.Bot.Actions, config.BotActionDef{
			ID:      "act-" + string(rune('a'+i)),
			Name:    "Action " + string(rune('A'+i)),
			Enabled: true,
		})
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())
	require.NoError(t, sess.BotEngine().Store().SetGlobalVar("alpha", "string", "orig", false))
	require.NoError(t, sess.BotEngine().Store().SetGlobalVar("rt_only", "string", "live", false))

	win := fyneApp.NewWindow("Draft & Scroll Test")
	defer win.Close()
	view := NewBotTabView(win, sess, nil)
	tabs := view.Build().(*container.AppTabs)
	win.SetContent(tabs)
	win.Resize(fyne.NewSize(960, 420))

	// 1. Custom group named "__runtime__" expands independently from fallback "Runtime (Undeclared)".
	require.Equal(t, []string{"__runtime__", "General", "Runtime (Undeclared)"}, sidebarRowTitles(view.varsBrowser.sidebarBox))
	test.Tap(view.varsBrowser.sidebarBox.Objects[0].(*actionSidebarRow)) // expand custom "__runtime__"
	require.Equal(t, []string{"__runtime__", "reserved_var", "General", "Runtime (Undeclared)"}, sidebarRowTitles(view.varsBrowser.sidebarBox))

	// 2. Variable draft is preserved across search & sort refreshes; switching row prompts discard.
	alphaKey := varCardKey("global", "alpha")
	view.varsBrowser.selectAndRevealGroup(alphaKey, "General", varFallbackUngroupedKey)
	view.setVarExpanded(alphaKey, true)
	view.refreshQueuesAndVars(sess.Config().Bot)

	var draftEntry *widget.Entry
	findWidgetsInTree(view.varsBox, func(o fyne.CanvasObject) {
		if e, ok := o.(*widget.Entry); ok && e.MultiLine && draftEntry == nil {
			draftEntry = e
		}
	})
	require.NotNil(t, draftEntry)
	draftEntry.SetText("unsaved draft text")
	require.True(t, view.isVarDirty(alphaKey))

	// Search & sort must NOT replace detailBox or wipe draftEntry.
	view.varsBrowser.searchEntry.SetText("reserved")
	view.varsBrowser.sortSelect.SetSelected("Name (Z–A)")
	view.varsBrowser.clearSearch()

	var afterEntry *widget.Entry
	findWidgetsInTree(view.varsBox, func(o fyne.CanvasObject) {
		if e, ok := o.(*widget.Entry); ok && e.MultiLine && afterEntry == nil {
			afterEntry = e
		}
	})
	require.Same(t, draftEntry, afterEntry)
	require.Equal(t, "unsaved draft text", afterEntry.Text)

	// Switching selection while dirty prompts confirm; confirming discards & switches.
	var confirmPrompted bool
	view.confirmActionFn = func(title, _, _ string, onConfirm func()) {
		confirmPrompted = true
		require.Equal(t, "Discard Unsaved Changes", title)
		onConfirm()
	}
	resKey := varCardKey("global", "reserved_var")
	view.varsBrowser.selectItem(resKey)
	require.True(t, confirmPrompted)
	require.Equal(t, resKey, view.varsBrowser.selectedID)
	require.False(t, view.isVarDirty(alphaKey))

	// 3. Adding/revealing a command clears search and scrolls sidebar down to the item.
	view.commandsBrowser.searchEntry.SetText("zzz-filter")
	view.commandsBrowser.selectAndReveal("cmd-t", "")
	view.refreshCommandsAndTriggers(sess.Config().Bot)
	require.Empty(t, view.commandsBrowser.searchEntry.Text)
	require.Equal(t, "cmd-t", view.commandsBrowser.selectedID)
	require.Greater(t, view.commandsBrowser.sidebarScroll.Offset.Y, float32(0))

	// 4. clearActionSearchQuiet clears non-matching search and scrolls Actions sidebar on reveal.
	view.actionsSearchEntry.SetText("zzz-no-match")
	view.clearActionSearchQuiet()
	require.Empty(t, view.actionsSearchEntry.Text)
	view.expandedActionGroups[""] = true
	view.selectedActionID = "act-o"
	view.pendingScrollActionSidebar = true
	view.refreshActions(sess.Config().Bot)
	require.Greater(t, view.actionsSidebarScroll.Offset.Y, float32(0))

	// 5. sectionedPanel.SyncVisibility preserves scroll offset on the active page and resets on page change.
	page0 := container.NewVBox()
	page1 := container.NewVBox()
	for range 30 {
		page0.Add(widget.NewLabel("row"))
		page1.Add(widget.NewLabel("row"))
	}
	sp := newPagedSectionPanel([]panelSection{
		{Label: "Page 0", Target: page0},
		{Label: "Page 1", Target: page1},
	})
	sp.Scroll().Offset = fyne.NewPos(0, 120)
	sp.SyncVisibility()
	require.Equal(t, float32(120), sp.Scroll().Offset.Y)
	sp.ScrollTo(1)
	require.Equal(t, float32(0), sp.Scroll().Offset.Y)
}
