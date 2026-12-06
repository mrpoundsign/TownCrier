package ui

import (
	"slices"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func walkCanvasSubtree(obj fyne.CanvasObject, fn func(fyne.CanvasObject) bool) bool {
	if obj == nil {
		return false
	}
	if fn(obj) {
		return true
	}
	switch v := obj.(type) {
	case *fyne.Container:
		for _, child := range v.Objects {
			if walkCanvasSubtree(child, fn) {
				return true
			}
		}
		return false
	case *container.ThemeOverride:
		return walkCanvasSubtree(v.Content, fn)
	case *container.Scroll:
		return walkCanvasSubtree(v.Content, fn)
	case *widget.PopUp:
		return walkCanvasSubtree(v.Content, fn)
	}
	if w, ok := obj.(fyne.Widget); ok {
		for _, child := range test.WidgetRenderer(w).Objects() {
			if walkCanvasSubtree(child, fn) {
				return true
			}
		}
	}
	return false
}

func findFirstEntryInCanvas(obj fyne.CanvasObject) *widget.Entry {
	var found *widget.Entry
	walkCanvasSubtree(obj, func(o fyne.CanvasObject) bool {
		if ent, ok := o.(*widget.Entry); ok {
			found = ent
			return true
		}
		return false
	})
	return found
}

func findFirstSelectInCanvas(obj fyne.CanvasObject) *widget.Select {
	var found *widget.Select
	walkCanvasSubtree(obj, func(o fyne.CanvasObject) bool {
		if sel, ok := o.(*widget.Select); ok {
			found = sel
			return true
		}
		return false
	})
	return found
}

func findFirstMenuInCanvas(obj fyne.CanvasObject) *widget.Menu {
	var found *widget.Menu
	walkCanvasSubtree(obj, func(o fyne.CanvasObject) bool {
		switch v := o.(type) {
		case *widget.PopUpMenu:
			found = v.Menu
			return true
		case *widget.Menu:
			found = v
			return true
		}
		return false
	})
	return found
}

func collectPickerButtons(obj fyne.CanvasObject) []string {
	var out []string
	walkCanvasSubtree(obj, func(o fyne.CanvasObject) bool {
		if btn, ok := o.(*widget.Button); ok {
			if btn.Text != "" && btn.Text != "Close" {
				out = append(out, btn.Text)
			}
		}
		return false
	})
	return out
}

func collectLabelsFromObject(obj fyne.CanvasObject, out *[]string) {
	walkCanvasSubtree(obj, func(o fyne.CanvasObject) bool {
		switch v := o.(type) {
		case *canvas.Text:
			*out = append(*out, v.Text)
		case *widget.Label:
			*out = append(*out, v.Text)
		case *widget.RichText:
			*out = append(*out, v.String())
		}
		return false
	})
}

func readSelectEntryPopupTexts(t *testing.T, win fyne.Window, sel *widget.SelectEntry) (int, []string) {
	t.Helper()
	_ = test.WidgetRenderer(sel)
	tap, ok := sel.ActionItem.(fyne.Tappable)
	require.True(t, ok, "SelectEntry ActionItem should implement fyne.Tappable")
	test.Tap(tap)

	top := win.Canvas().Overlays().Top()
	require.NotNil(t, top)
	menu := findFirstMenuInCanvas(top)
	require.NotNil(t, menu, "expected *widget.Menu inside overlay %T", top)
	defer func() {
		menu.Dismiss()
		if win.Canvas().Overlays().Top() == top {
			win.Canvas().Overlays().Remove(top)
		}
	}()

	var texts []string
	for _, it := range menu.Items {
		collectLabelsFromObject(it, &texts)
	}
	return len(menu.Items), texts
}

func TestFitBotDialogSize(t *testing.T) {
	require.Equal(t, fyne.NewSize(660, 560), fitBotDialogSize(nil, 660, 560))

	app := test.NewApp()
	defer app.Quit()
	win := app.NewWindow("Fit Size")
	defer win.Close()

	win.Resize(fyne.NewSize(100, 100))
	require.Equal(t, fyne.NewSize(660, 560), fitBotDialogSize(win, 660, 560))

	win.Resize(fyne.NewSize(520, 420))
	fitted := fitBotDialogSize(win, 780, 560)
	require.Equal(t, float32(484), fitted.Width)
	require.Equal(t, float32(384), fitted.Height)

	win.Resize(fyne.NewSize(1400, 900))
	require.Equal(t, fyne.NewSize(780, 560), fitBotDialogSize(win, 780, 560))
}

func TestMatchesAllSearchWordsAndFilterSelectOptions(t *testing.T) {
	require.True(t, matchesAllSearchWords("OBS Studio — Input Mute State Changed", ""))
	require.True(t, matchesAllSearchWords("OBS Studio — Input Mute State Changed", "mute obs changed"))
	require.False(t, matchesAllSearchWords("OBS Studio — Input Mute State Changed", "mute obs record"))

	all := []string{
		"%obs.scene% — Current OBS Scene",
		"%obs.streaming% — OBS livestream active",
		"%obs.recording% — OBS recording active",
		"%global.goxlr.mic_muted% — GoXLR mic muted",
	}

	require.Equal(t, all, filterSelectOptions(all, ""))
	require.Equal(t, all, filterSelectOptions(all, "%obs.streaming%"))
	require.Equal(t, all, filterSelectOptions(all, "%OBS.STREAMING% — OBS livestream active"))

	filtered := filterSelectOptions(all, "obs stream")
	require.Equal(t, []string{"%obs.streaming% — OBS livestream active"}, filtered)

	multiWord := filterSelectOptions(all, "goxlr muted")
	require.Equal(t, []string{"%global.goxlr.mic_muted% — GoXLR mic muted"}, multiWord)

	require.Empty(t, filterSelectOptions(all, "totally-custom-literal"))
}

func TestBotPickerGroupingHelpers(t *testing.T) {
	kindItems := botSubActionKindPickerItems()
	require.Len(t, kindItems, len(botSubActionKindOptions))
	for _, it := range kindItems {
		require.NotEmpty(t, it.Key)
		require.NotEmpty(t, it.Label)
		require.NotEmpty(t, it.Group)
		require.NotEqual(t, "Other", it.Group, "step kind %q should belong to an explicit group", it.Key)
	}

	obsItems := botOBSOperationPickerItems()
	require.Len(t, obsItems, len(botOBSOperationOptions))
	for _, it := range obsItems {
		require.NotEmpty(t, it.Key)
		require.NotEmpty(t, it.Label)
		require.NotEmpty(t, it.Group)
		require.NotEqual(t, "OBS", it.Group, "OBS op %q should belong to an explicit group", it.Key)
	}

	bcItems := botBotControlOpPickerItems()
	require.Len(t, bcItems, len(botBotControlOpOptions))
	for _, it := range bcItems {
		require.NotEmpty(t, it.Key)
		require.NotEmpty(t, it.Label)
		require.NotEmpty(t, it.Group)
		require.NotEqual(t, "Bot Control", it.Group, "bot control op %q should belong to an explicit group", it.Key)
	}

	twItems := botPlatformOpPickerItems("twitch")
	require.Len(t, twItems, len(botTwitchActionOpOptions))
	for _, it := range twItems {
		require.NotEmpty(t, it.Group)
		require.NotEqual(t, "Twitch", it.Group, "twitch op %q should belong to an explicit group", it.Key)
	}

	lhsItems := botConditionLHSPickerItems(botConditionLHSPresetOptions)
	require.Len(t, lhsItems, len(botConditionLHSPresetOptions))
	for _, it := range lhsItems {
		require.NotEmpty(t, it.Key)
		require.NotEmpty(t, it.Label)
		require.NotEmpty(t, it.Group)
	}

	cfg := config.BotAutomationConfig{
		Actions: []config.BotActionDef{
			{ID: "act-1", Name: "Sync Mic", Group: "GoXLR", Enabled: true, SubActions: make([]config.BotSubActionDef, 2)},
			{ID: "act-2", Name: "Go Live", Group: "", Enabled: false},
		},
	}
	actItems := botActionPickerItems(cfg, "")
	require.Len(t, actItems, 2)
	require.Equal(t, "act-1", actItems[0].Key)
	require.Equal(t, "GoXLR", actItems[0].Group)
	require.Equal(t, "2 steps", actItems[0].Detail)
	require.Equal(t, "act-2", actItems[1].Key)
	require.Equal(t, "Ungrouped", actItems[1].Group)
	require.Contains(t, actItems[1].Detail, "disabled")

	excluded := botActionPickerItems(cfg, "act-1")
	require.Len(t, excluded, 1)
	require.Equal(t, "act-2", excluded[0].Key)

	lblItems := botActionLabelsToPickerItems(
		[]string{"GoXLR / Sync Mic", "Quick Test"},
		map[string]string{"GoXLR / Sync Mic": "act-1", "Quick Test": "act-2"},
	)
	require.Len(t, lblItems, 2)
	require.Equal(t, "act-1", lblItems[0].Key)
	require.Equal(t, "GoXLR", lblItems[0].Group)
	require.Equal(t, "act-2", lblItems[1].Key)
	require.Equal(t, "Ungrouped", lblItems[1].Group)
}

func TestFilterBotTemplateVarsMultiWord(t *testing.T) {
	vars := BotTemplateVars()
	matches := filterBotTemplateVars(vars, botVarCategoryAll, "obs stream")
	found := false
	for _, tv := range matches {
		if tv.Var == "%obs.streaming%" {
			found = true
			break
		}
	}
	require.True(t, found, "multi-word query 'obs stream' should match %%obs.streaming%%")
}

func TestOpenSearchablePickerDialogMultiGroupEmptyInitialAndSearch(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	win := app.NewWindow("Searchable Picker Test")
	win.Resize(fyne.NewSize(900, 700))
	defer win.Close()

	var chosen botPickerItem
	called := false
	openSearchablePickerDialog(
		win,
		"Pick OBS Operation",
		"Search OBS...",
		botOBSOperationPickerItems(),
		"set_scene",
		func(it botPickerItem) {
			chosen = it
			called = true
		},
	)

	topOverlay := win.Canvas().Overlays().Top()
	require.NotNil(t, topOverlay)

	catSelect := findFirstSelectInCanvas(topOverlay)
	require.NotNil(t, catSelect)
	require.Empty(t, catSelect.Selected, "grouped picker must start with no group selected")
	require.Empty(t, collectPickerButtons(topOverlay), "grouped picker must show no items before group selection or search")

	searchEntry := findFirstEntryInCanvas(topOverlay)
	require.NotNil(t, searchEntry)
	require.Equal(t, searchEntry, win.Canvas().Focused())

	// Picking a group populates only items in that group.
	catSelect.SetSelected("Audio & Media")
	audioBtns := collectPickerButtons(topOverlay)
	require.Contains(t, audioBtns, "Mute / Unmute / Toggle Input")
	require.NotContains(t, audioBtns, "✓ Switch Scene")
	require.NotContains(t, audioBtns, "Switch Scene")

	// Clear overlay and verify searching across all groups without picking a category.
	win.Canvas().Overlays().Remove(topOverlay)
	openSearchablePickerDialog(
		win,
		"Pick OBS Operation",
		"Search OBS...",
		botOBSOperationPickerItems(),
		"set_scene",
		func(it botPickerItem) {
			chosen = it
			called = true
		},
	)
	topOverlay = win.Canvas().Overlays().Top()
	require.NotNil(t, topOverlay)
	searchEntry = findFirstEntryInCanvas(topOverlay)
	require.NotNil(t, searchEntry)
	searchEntry.SetText("mute input")
	require.NotNil(t, searchEntry.OnSubmitted)
	searchEntry.OnSubmitted(searchEntry.Text)

	require.True(t, called)
	require.Equal(t, "set_mute", chosen.Key)
	require.Nil(t, win.Canvas().Overlays().Top())
}

func TestSearchableSelectTriggerOpensPickerAndSyncsSelection(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	win := app.NewWindow("Trigger Test")
	win.Resize(fyne.NewSize(900, 700))
	defer win.Close()

	sel := widget.NewSelect(botOptionLabels(botOBSOperationOptions), nil)
	sel.SetSelected(botOptionLabel(botOBSOperationOptions, "set_scene"))

	trigger := newSearchableSelectTrigger(sel, "Select OBS operation...", func() {
		openSearchablePickerDialog(
			win,
			"Pick OBS Operation",
			"Search OBS...",
			botOBSOperationPickerItems(),
			botOptionKey(botOBSOperationOptions, sel.Selected),
			func(it botPickerItem) {
				sel.SetSelected(it.Label)
			},
		)
	})
	win.SetContent(trigger)

	txt, isPlaceholder := trigger.displayText()
	require.False(t, isPlaceholder)
	require.Equal(t, "Switch Scene", txt)

	// Programmatic updates on the backing Select refresh the trigger display.
	sel.SetSelected("Toggle Streaming")
	txt, _ = trigger.displayText()
	require.Equal(t, "Toggle Streaming", txt)

	// Tapping the pulldown opens the grouped searchable picker and updates selection on Enter.
	test.Tap(trigger)
	topOverlay := win.Canvas().Overlays().Top()
	require.NotNil(t, topOverlay)
	searchEntry := findFirstEntryInCanvas(topOverlay)
	require.NotNil(t, searchEntry)
	searchEntry.SetText("mute input")
	searchEntry.OnSubmitted(searchEntry.Text)

	require.Equal(t, "Mute / Unmute / Toggle Input", sel.Selected)
	txt, _ = trigger.displayText()
	require.Equal(t, "Mute / Unmute / Toggle Input", txt)
}

func TestBotConditionEditorLHSGroupedPickerAndRHSTypeAhead(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	win := app.NewWindow("Condition Grouped Picker Test")
	win.Resize(fyne.NewSize(900, 700))
	defer win.Close()

	ed := newBotConditionEditor(win, nil, config.BotSubActionDef{Kind: "if_else"}, nil, nil, nil, nil, nil, nil)
	defer ed.Close()
	win.SetContent(ed.CanvasObject())

	tap, ok := ed.lhsEntry.ActionItem.(fyne.Tappable)
	require.True(t, ok, "lhsEntry ActionItem dropdown button should implement fyne.Tappable")
	test.Tap(tap)

	topOverlay := win.Canvas().Overlays().Top()
	require.NotNil(t, topOverlay)
	catSelect := findFirstSelectInCanvas(topOverlay)
	require.NotNil(t, catSelect)
	require.Empty(t, catSelect.Selected)
	require.Empty(t, collectPickerButtons(topOverlay))

	searchEntry := findFirstEntryInCanvas(topOverlay)
	require.NotNil(t, searchEntry)
	searchEntry.SetText("obs stream")
	searchEntry.OnSubmitted(searchEntry.Text)

	require.Equal(t, "%obs.streaming%", ed.lhsEntry.Text)
	require.Nil(t, win.Canvas().Overlays().Top())

	// Boolean RHS offers true/false and supports live type-ahead filtering.
	cnt, texts := readSelectEntryPopupTexts(t, win, ed.rhsEntry)
	require.Equal(t, 2, cnt)
	require.True(t, slices.Contains(texts, "true"))
	require.True(t, slices.Contains(texts, "false"))

	ed.rhsEntry.SetText("fa")
	cntFiltered, textsFiltered := readSelectEntryPopupTexts(t, win, ed.rhsEntry)
	require.Equal(t, 1, cntFiltered)
	require.Contains(t, strings.Join(textsFiltered, "\n"), "false")

	ed.rhsEntry.SetText("")
	cntRestored, _ := readSelectEntryPopupTexts(t, win, ed.rhsEntry)
	require.Equal(t, 2, cntRestored)
}

func TestTemplateHelpMarkerBotVarsStartsUnselectedAndSearchesEnter(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	win := app.NewWindow("Bot Vars Unselected Test")
	win.Resize(fyne.NewSize(900, 700))
	defer win.Close()

	target := widget.NewEntry()
	marker := newTemplateHelpMarker(win, "bot_vars", "Left Value", BotTemplateVars(), nil, target)
	marker.Tapped(nil)

	topOverlay := win.Canvas().Overlays().Top()
	require.NotNil(t, topOverlay)
	catSelect := findFirstSelectInCanvas(topOverlay)
	require.NotNil(t, catSelect)
	require.Empty(t, catSelect.Selected, "template help modal should start with no category selected")
	require.Empty(t, collectPickerButtons(topOverlay), "template help modal should render no variable buttons until grouped or searched")

	searchEntry := findFirstEntryInCanvas(topOverlay)
	require.NotNil(t, searchEntry)
	searchEntry.SetText("obs stream")
	require.Contains(t, collectPickerButtons(topOverlay), "%obs.streaming%")
	searchEntry.OnSubmitted(searchEntry.Text)

	require.Contains(t, target.Text, "%obs.streaming%")
	require.Nil(t, win.Canvas().Overlays().Top())
}
