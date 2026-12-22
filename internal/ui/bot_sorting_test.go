package ui

import (
	"slices"
	"testing"

	"fyne.io/fyne/v2/test"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestCompareNaturalFoldAndOptionSorting(t *testing.T) {
	items := []string{"120 seconds", "30 seconds", "60 seconds", "90 seconds"}
	sortStringsNaturalFold(items)
	require.Equal(t, []string{"30 seconds", "60 seconds", "90 seconds", "120 seconds"}, items)

	mixed := []string{"item 10", "Item 2", "alpha", "Beta"}
	sortStringsNaturalFold(mixed)
	require.Equal(t, []string{"alpha", "Beta", "Item 2", "item 10"}, mixed)

	// Sentinels: Key=="" stays first; Key=="custom" stays last.
	platLabels := botOptionLabels(botPlatformOptions)
	require.Equal(t, "Any Platform", platLabels[0])
	require.True(t, slices.IsSortedFunc(platLabels[1:], compareNaturalFold))

	obsEvLabels := botOptionLabels(botOBSEventPresetOptions)
	require.Equal(t, "Custom OBS Event Type...", obsEvLabels[len(obsEvLabels)-1])
	require.True(t, slices.IsSortedFunc(obsEvLabels[:len(obsEvLabels)-1], compareNaturalFold))

	// Default lookups using opts[0] remain unchanged.
	require.Equal(t, "Any Platform", botOptionLabel(botPlatformOptions, ""))
	require.Equal(t, "", botOptionKey(botPlatformOptions, ""))
	require.Equal(t, "Global (Saved)", botOptionLabel(botGlobalVarScopeOptions, ""))
}

func TestSearchablePickerSortingAndOrderedMode(t *testing.T) {
	items := []botPickerItem{
		{Key: "z", Label: "Zebra", Group: "Group B"},
		{Key: "a10", Label: "Item 10", Group: "Group A"},
		{Key: "a2", Label: "Item 2", Group: "Group A"},
	}

	groups := botPickerItemGroups(items)
	require.Equal(t, []string{"Group A", "Group B"}, groups)

	sorted := filterBotPickerItems(items, botPickerAllCategories, "")
	require.Equal(t, []string{"Item 2", "Item 10", "Zebra"}, []string{sorted[0].Label, sorted[1].Label, sorted[2].Label})

	ordered := filterBotPickerItemsPreserveOrder(items, botPickerAllCategories, "")
	require.Equal(t, []string{"Zebra", "Item 10", "Item 2"}, []string{ordered[0].Label, ordered[1].Label, ordered[2].Label})

	// Pinned sentinels stay before ordinary matches regardless of alphabetical order.
	withPinned := []botPickerItem{
		{Key: "act-a", Label: "Alpha", Group: "Actions"},
		{Key: deckVisualCurrentActionLabel, Label: deckVisualCurrentActionLabel, Group: "General", Pinned: true},
		{Key: "act-z", Label: "Zebra", Group: "Actions"},
	}
	pinnedSorted := filterBotPickerItems(withPinned, botPickerAllCategories, "")
	require.Equal(t, []string{deckVisualCurrentActionLabel, "Alpha", "Zebra"}, []string{pinnedSorted[0].Label, pinnedSorted[1].Label, pinnedSorted[2].Label})
}

func TestDynamicBotPulldownsAreSorted(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	win := fyneApp.NewWindow("Sorting Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "out-z", Name: "Zebra Speaker"},
		{ID: "out-a", Name: "Alpha Headphones"},
	}
	cfg.Bot.Queues = []config.BotQueueDef{
		{ID: "default", Name: "Default (Blocking)", Blocking: true},
		{ID: "z-q", Name: "Zeta Queue"},
		{ID: "a-q", Name: "Alpha Queue"},
		{ID: "concurrent", Name: "Concurrent (Instant)"},
	}

	view := NewBotTabView(win, nil, nil)

	qLabels, _, _ := view.queueDisplayMap(cfg.Bot)
	require.Equal(t, []string{"Alpha Queue", "Concurrent (Instant)", "Default (Blocking)", "Zeta Queue"}, qLabels)

	outLabels, _, _ := view.audioOutputDisplayMap(*cfg, "")
	require.Equal(t, []string{"Default (Primary Output)", "Alpha Headphones", "Zebra Speaker"}, outLabels)

	inputs := sortedOBSInputNames([]obs.InputInfo{
		{Name: "Webcam", Kind: "dshow_input"},
		{Name: "Zeta Mic", Kind: "wasapi_input_capture"},
		{Name: "Alpha Mic", Kind: "wasapi_input_capture"},
		{Name: "Alert Overlay", Kind: "browser_source"},
	}, true)
	require.Equal(t, []string{"Alpha Mic", "Zeta Mic", "Alert Overlay", "Webcam"}, inputs)

	// Trigger editor event options sorted.
	trigEd := newBotTriggerEditor(win, nil, config.BotTriggerDef{Source: "platform_event", EventKind: "follow"}, pluginTriggerChoices{}, nil, nil, nil, nil, nil)
	defer trigEd.Close()
	require.True(t, slices.IsSortedFunc(trigEd.eventSelect.Options, compareNaturalFold))
}
