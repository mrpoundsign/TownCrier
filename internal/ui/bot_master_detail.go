package ui

import (
	"cmp"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type botBrowserFallbackBucket struct {
	Key   string
	Title string
}

type botBrowserItem struct {
	ID            string
	Title         string
	Badge         string
	Enabled       bool
	DotColor      color.Color
	Group         string
	FallbackKey   string
	FallbackTitle string
	SearchText    string
}

type botBrowserSortOption struct {
	Key   string
	Label string
	Less  func(a, b int) int
}

func browserCustomGroupKey(group string) string {
	return "g:" + strings.ToLower(strings.TrimSpace(group))
}

func browserFallbackGroupKey(fbKey string) string {
	return "f:" + strings.ToLower(strings.TrimSpace(fbKey))
}

type botMasterDetailConfig struct {
	CardTitle              string
	CardSubtitle           string
	ItemNoun               string // singular lowercase, e.g. "command", "trigger", "timer", "variable"
	ItemNounPlural         string // plural lowercase, e.g. "commands", "triggers", "timers", "variables"
	AllBucketTitle         string // e.g. "All Commands"
	SearchPlaceholder      string
	EmptyListText          string
	EmptySelectionText     string
	TipText                string
	CollapseSingleFallback bool
	SortOptions            []botBrowserSortOption
	HeaderRightExtra       []fyne.CanvasObject
	TopSlot                fyne.CanvasObject
	BottomSlot             fyne.CanvasObject
	Window                 fyne.Window
	OnRefresh              func()
	ShouldPreserveDetail   func(selectedID string) bool
	ConfirmChangeSelection func(currentID, nextID string, proceed func())
}

type botMasterDetailView struct {
	cfg botMasterDetailConfig

	summaryBox      *fyne.Container
	searchEntry     *actionSearchEntry
	clearBtn        *widget.Button
	sortSelect      *widget.Select
	sidebarList     *VirtualList
	sidebarRows     []botSidebarRowModel
	sidebarEmptyBox *fyne.Container
	sidebarEmptyLbl *widget.Label
	sidebarNoMatch  *widget.Label
	sidebarClearBtn *widget.Button
	sidebarBox      *fyne.Container
	sidebarScroll   *container.Scroll
	detailBox       *fyne.Container
	detailScroll    *container.Scroll
	emptyListDetail fyne.CanvasObject
	emptySelDetail  fyne.CanvasObject
	body            *fyne.Container
	card            *SectionCard

	selectedID              string
	renderedDetailID        string
	firstVisibleID          string
	expandedGroups          map[string]bool
	searchCollapsedGroups   map[string]bool
	syncingSort             bool
	syncingSearch           bool
	pendingScrollToSelected bool
	sortLabelToKey          map[string]string
	lastGroupKeys           []string
}

func newBotMasterDetailView(cfg botMasterDetailConfig) *botMasterDetailView {
	b := &botMasterDetailView{
		cfg:                   cfg,
		expandedGroups:        make(map[string]bool),
		searchCollapsedGroups: make(map[string]bool),
		sortLabelToKey:        make(map[string]string, len(cfg.SortOptions)),
	}
	b.summaryBox = container.NewHBox()
	b.searchEntry = newActionSearchEntryWithPlaceholder(cfg.SearchPlaceholder)

	b.sidebarList = NewVirtualList(
		func() int { return len(b.sidebarRows) },
		func() fyne.CanvasObject { return newRecyclableSidebarRow() },
		func(id int, obj fyne.CanvasObject) {
			if id < 0 || id >= len(b.sidebarRows) {
				return
			}
			if row, ok := obj.(*actionSidebarRow); ok {
				row.SetRow(b.sidebarRows[id])
			}
		},
	)
	b.sidebarList.RowGap = sharedCompactActionsTheme.Size(theme.SizeNamePadding)
	b.sidebarList.MinWidth = 140
	b.sidebarList.Overscan = 4
	b.sidebarList.FallbackViewportH = 600
	b.sidebarList.ItemMetrics = func(id int, _ float32) (float32, bool) {
		if id >= 0 && id < len(b.sidebarRows) && b.sidebarRows[id].isCategory {
			return 26, false
		}
		return 22, false
	}
	b.sidebarList.OnRecycle = func(obj fyne.CanvasObject) {
		if row, ok := obj.(*actionSidebarRow); ok {
			row.ResetHover()
		}
	}
	b.sidebarScroll = b.sidebarList.scroller
	b.sidebarBox = b.sidebarList.content

	b.sidebarEmptyLbl = widget.NewLabel(fmt.Sprintf("No %s yet.", cfg.ItemNounPlural))
	b.sidebarNoMatch = widget.NewLabel("")
	b.sidebarNoMatch.Wrapping = fyne.TextWrapWord
	b.sidebarClearBtn = widget.NewButtonWithIcon("Clear Search", theme.CancelIcon(), func() {
		if b.searchEntry != nil {
			b.searchEntry.SetText("")
			if b.cfg.Window != nil && b.cfg.Window.Canvas() != nil {
				b.cfg.Window.Canvas().Focus(b.searchEntry)
			}
		}
	})
	b.sidebarClearBtn.Importance = widget.LowImportance
	b.sidebarEmptyBox = container.NewVBox(
		newPaddingBox(6, 4, 6, 4, container.NewThemeOverride(b.sidebarEmptyLbl, sharedCompactMutedTextTheme)),
		newPaddingBox(8, 8, 8, 4, container.NewThemeOverride(b.sidebarNoMatch, sharedCompactMutedTextTheme)),
		newPaddingBox(8, 0, 8, 4, b.sidebarClearBtn),
	)
	b.sidebarEmptyBox.Hide()

	emptyListLbl := widget.NewLabel(cfg.EmptyListText)
	emptyListLbl.Wrapping = fyne.TextWrapWord
	b.emptyListDetail = newPaddingBox(12, 16, 12, 16, container.NewThemeOverride(emptyListLbl, sharedCompactMutedTextTheme))

	emptySelLbl := widget.NewLabel(cfg.EmptySelectionText)
	emptySelLbl.Wrapping = fyne.TextWrapWord
	b.emptySelDetail = newPaddingBox(12, 16, 12, 16, container.NewThemeOverride(emptySelLbl, sharedCompactMutedTextTheme))

	b.detailBox = container.NewVBox()
	b.detailScroll = newPanelVScroll(b.detailBox)

	clearBtn := widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		b.searchEntry.SetText("")
		if b.cfg.Window != nil && b.cfg.Window.Canvas() != nil {
			b.cfg.Window.Canvas().Focus(b.searchEntry)
		}
	})
	clearBtn.Importance = widget.LowImportance
	clearBtn.Hide()
	b.clearBtn = clearBtn
	b.searchEntry.Icon = theme.SearchIcon()
	b.searchEntry.ActionItem = clearBtn

	b.searchEntry.OnChanged = func(text string) {
		if b.syncingSearch {
			return
		}
		if text == "" {
			clearBtn.Hide()
		} else {
			clearBtn.Show()
		}
		clear(b.searchCollapsedGroups)
		if b.cfg.OnRefresh != nil {
			b.cfg.OnRefresh()
		}
		if b.sidebarList != nil {
			b.sidebarList.ScrollToTop()
		} else if b.sidebarScroll != nil {
			b.sidebarScroll.ScrollToTop()
		}
	}
	b.searchEntry.OnSubmitted = func(_ string) {
		if strings.TrimSpace(b.searchEntry.Text) != "" && b.firstVisibleID != "" {
			b.selectItem(b.firstVisibleID)
		}
	}
	b.searchEntry.onKeyEscape = func() {
		if b.searchEntry.Text != "" {
			b.searchEntry.SetText("")
		}
	}

	sortLabels := make([]string, 0, len(cfg.SortOptions))
	for _, opt := range cfg.SortOptions {
		sortLabels = append(sortLabels, opt.Label)
		b.sortLabelToKey[opt.Label] = opt.Key
	}
	b.sortSelect = widget.NewSelect(sortLabels, func(_ string) {
		if b.syncingSort {
			return
		}
		if b.cfg.OnRefresh != nil {
			b.cfg.OnRefresh()
		}
		if b.sidebarList != nil {
			b.sidebarList.ScrollToTop()
		} else if b.sidebarScroll != nil {
			b.sidebarScroll.ScrollToTop()
		}
	})
	if len(sortLabels) > 0 {
		b.syncingSort = true
		b.sortSelect.SetSelected(sortLabels[0])
		b.syncingSort = false
	}

	expandAllBtn := widget.NewButton("Expand All", func() {
		b.expandAll()
		if b.cfg.OnRefresh != nil {
			b.cfg.OnRefresh()
		}
	})
	collapseAllBtn := widget.NewButton("Collapse All", func() {
		b.collapseAll()
		if b.cfg.OnRefresh != nil {
			b.cfg.OnRefresh()
		}
	})

	sortLbl := canvas.NewText("Sort:", colorSlateMuted)
	sortLbl.TextStyle = fyne.TextStyle{Bold: true}
	sortLbl.TextSize = 10.5
	sortRow := container.NewBorder(nil, nil, newPaddingBox(2, 0, 4, 0, container.NewCenter(sortLbl)), nil, b.sortSelect)

	sidebarTop := container.NewVBox(
		newPaddingBox(0, 0, 4, 4, b.searchEntry),
		newPaddingBox(0, 0, 4, 4, sortRow),
	)
	sidebarPane := container.NewBorder(
		sidebarTop,
		nil,
		nil,
		nil,
		container.NewStack(b.sidebarList, b.sidebarEmptyBox),
	)
	split := container.NewHSplit(sidebarPane, b.detailScroll)
	split.SetOffset(0.30)

	topChildren := []fyne.CanvasObject{newPaddingBox(0, 0, 0, 4, b.summaryBox)}
	if cfg.TopSlot != nil {
		topChildren = append(topChildren, newPaddingBox(0, 0, 0, 4, cfg.TopSlot))
	}

	var bottomObj fyne.CanvasObject
	switch {
	case cfg.BottomSlot != nil:
		bottomObj = newPaddingBox(0, 4, 0, 0, cfg.BottomSlot)
	case strings.TrimSpace(cfg.TipText) != "":
		bottomObj = newPaddingBox(0, 4, 0, 0, NewCalloutBanner(cfg.TipText, badgeSky))
	}

	b.body = container.NewBorder(
		container.NewVBox(topChildren...),
		bottomObj,
		nil,
		nil,
		split,
	)
	b.card = NewSectionCard(cfg.CardTitle, cfg.CardSubtitle, b.body)

	headerItems := make([]fyne.CanvasObject, 0, len(cfg.HeaderRightExtra)+2)
	headerItems = append(headerItems, expandAllBtn, collapseAllBtn)
	for i, extra := range cfg.HeaderRightExtra {
		if i == 0 {
			headerItems = append(headerItems, newPaddingBox(6, 0, 0, 0, extra))
		} else {
			headerItems = append(headerItems, extra)
		}
	}
	b.card.SetHeaderRight(container.NewHBox(headerItems...))
	return b
}

func (b *botMasterDetailView) activeSortOption() (botBrowserSortOption, bool) {
	if len(b.cfg.SortOptions) == 0 {
		return botBrowserSortOption{}, false
	}
	if b.sortSelect != nil {
		if key, ok := b.sortLabelToKey[b.sortSelect.Selected]; ok {
			for _, opt := range b.cfg.SortOptions {
				if opt.Key == key {
					return opt, true
				}
			}
		}
	}
	return b.cfg.SortOptions[0], true
}

func (b *botMasterDetailView) activeSortKey() string {
	if opt, ok := b.activeSortOption(); ok {
		return opt.Key
	}
	return ""
}

func (b *botMasterDetailView) clearSearch() {
	if b.searchEntry != nil && b.searchEntry.Text != "" {
		b.searchEntry.SetText("")
	}
}

func (b *botMasterDetailView) clearSearchQuiet() {
	b.syncingSearch = true
	if b.searchEntry != nil && b.searchEntry.Text != "" {
		b.searchEntry.SetText("")
	}
	if b.clearBtn != nil {
		b.clearBtn.Hide()
	}
	clear(b.searchCollapsedGroups)
	b.syncingSearch = false
}

func (b *botMasterDetailView) invalidateDetail() {
	b.renderedDetailID = ""
}

func (b *botMasterDetailView) selectItem(nextID string) {
	if nextID == b.selectedID {
		return
	}
	apply := func() {
		b.selectedID = nextID
		b.renderedDetailID = ""
		if b.cfg.OnRefresh != nil {
			b.cfg.OnRefresh()
		}
		if b.detailScroll != nil {
			b.detailScroll.ScrollToTop()
		}
	}
	if b.selectedID != "" &&
		b.cfg.ShouldPreserveDetail != nil &&
		b.cfg.ShouldPreserveDetail(b.selectedID) &&
		b.cfg.ConfirmChangeSelection != nil {
		b.cfg.ConfirmChangeSelection(b.selectedID, nextID, apply)
		return
	}
	apply()
}

func (b *botMasterDetailView) selectAndReveal(id, groupKey string) {
	b.selectAndRevealGroup(id, groupKey, "")
}

func (b *botMasterDetailView) expandGroup(customGroup, fallbackKey string) {
	if b.expandedGroups == nil {
		b.expandedGroups = make(map[string]bool)
	}
	if strings.TrimSpace(customGroup) != "" {
		b.expandedGroups[browserCustomGroupKey(customGroup)] = true
	} else {
		b.expandedGroups[browserFallbackGroupKey(fallbackKey)] = true
	}
}

func (b *botMasterDetailView) selectAndRevealGroup(id, customGroup, fallbackKey string) {
	b.clearSearchQuiet()
	b.expandGroup(customGroup, fallbackKey)
	b.selectedID = id
	b.renderedDetailID = ""
	b.pendingScrollToSelected = true
	if b.detailScroll != nil {
		b.detailScroll.ScrollToTop()
	}
}

func (b *botMasterDetailView) expandAll() {
	if b.expandedGroups == nil {
		b.expandedGroups = make(map[string]bool)
	}
	clear(b.searchCollapsedGroups)
	for _, k := range b.lastGroupKeys {
		b.expandedGroups[k] = true
	}
}

func (b *botMasterDetailView) collapseAll() {
	if b.searchEntry != nil && strings.TrimSpace(b.searchEntry.Text) != "" {
		if b.searchCollapsedGroups == nil {
			b.searchCollapsedGroups = make(map[string]bool)
		}
		for _, k := range b.lastGroupKeys {
			b.searchCollapsedGroups[k] = true
		}
		return
	}
	clear(b.expandedGroups)
}

func (b *botMasterDetailView) setDetailSingle(obj fyne.CanvasObject) {
	if b.detailBox == nil {
		return
	}
	if len(b.detailBox.Objects) == 1 && b.detailBox.Objects[0] == obj {
		return
	}
	b.detailBox.Objects = []fyne.CanvasObject{obj}
	b.detailBox.Refresh()
}

func (b *botMasterDetailView) render(
	items []botBrowserItem,
	summaryPills []fyne.CanvasObject,
	fallbackOrder []botBrowserFallbackBucket,
	buildDetail func(selectedIdx int) fyne.CanvasObject,
) {
	if b == nil || b.detailBox == nil {
		return
	}
	searchQuery := ""
	if b.searchEntry != nil {
		searchQuery = b.searchEntry.Text
	}
	searching := strings.TrimSpace(searchQuery) != ""
	b.firstVisibleID = ""

	if len(items) == 0 {
		b.lastGroupKeys = nil
		b.selectedID = ""
		b.renderedDetailID = ""
		if b.summaryBox != nil {
			pills := append(slices.Clone(summaryPills), layout.NewSpacer())
			b.summaryBox.Objects = pills
			b.summaryBox.Refresh()
		}
		b.sidebarRows = b.sidebarRows[:0]
		if b.sidebarList != nil {
			b.sidebarList.RecycleAll()
			b.sidebarList.Hide()
		}
		if b.sidebarEmptyBox != nil {
			b.sidebarEmptyLbl.Show()
			b.sidebarNoMatch.Hide()
			b.sidebarClearBtn.Hide()
			b.sidebarEmptyBox.Show()
			b.sidebarBox = b.sidebarEmptyBox
		}
		b.setDetailSingle(b.emptyListDetail)
		b.refreshContainers()
		return
	}

	// Collect named custom groups (case-insensitive dedup, natural-fold sorted).
	namedSeen := make(map[string]string)
	for _, it := range items {
		g := strings.TrimSpace(it.Group)
		if g == "" {
			continue
		}
		k := strings.ToLower(g)
		if _, exists := namedSeen[k]; !exists {
			namedSeen[k] = g
		}
	}
	namedGroups := make([]string, 0, len(namedSeen))
	for _, g := range namedSeen {
		namedGroups = append(namedGroups, g)
	}
	sortStringsNaturalFold(namedGroups)
	hasNamedGroups := len(namedGroups) > 0

	// Build buckets: custom groups first, then ordered fallback buckets.
	type bucket struct {
		key     string
		title   string
		indices []int
	}
	var buckets []*bucket
	byKey := make(map[string]*bucket)

	for _, gName := range namedGroups {
		k := browserCustomGroupKey(gName)
		gb := &bucket{key: k, title: gName}
		buckets = append(buckets, gb)
		byKey[k] = gb
	}

	fbList := slices.Clone(fallbackOrder)
	fallbackByKey := make(map[string]*bucket, len(fbList))
	for _, fb := range fbList {
		k := browserFallbackGroupKey(fb.Key)
		gb := &bucket{key: k, title: fb.Title}
		fallbackByKey[k] = gb
	}

	// Record all non-empty group keys across all items so Expand All works reliably.
	allGroupKeySet := make(map[string]struct{}, len(namedGroups)+len(fbList)+1)
	matchedCount := 0

	// Sort indices according to active sort option before/within bucketing.
	indices := make([]int, len(items))
	for i := range items {
		indices[i] = i
	}
	sortOpt, hasSort := b.activeSortOption()
	slices.SortFunc(indices, func(i, j int) int {
		if hasSort && sortOpt.Less != nil {
			if c := sortOpt.Less(i, j); c != 0 {
				return c
			}
		}
		if c := compareNaturalFold(items[i].Title, items[j].Title); c != 0 {
			return c
		}
		return cmp.Compare(i, j)
	})

	for _, idx := range indices {
		it := items[idx]
		g := strings.TrimSpace(it.Group)
		var targetKey, targetTitle string
		var target *bucket
		includeGroupInSearch := true
		if g != "" {
			targetKey = browserCustomGroupKey(g)
			targetTitle = namedSeen[strings.ToLower(g)]
			target = byKey[targetKey]
		} else {
			fbKey := browserFallbackGroupKey(it.FallbackKey)
			if fb, ok := fallbackByKey[fbKey]; ok {
				targetKey = fb.key
				targetTitle = fb.title
				target = fb
			} else {
				fbTitle := strings.TrimSpace(it.FallbackTitle)
				if fbTitle == "" {
					fbTitle = "Ungrouped"
				}
				targetKey = fbKey
				targetTitle = fbTitle
				fb := &bucket{key: fbKey, title: fbTitle}
				fallbackByKey[fbKey] = fb
				fbList = append(fbList, botBrowserFallbackBucket{Key: it.FallbackKey, Title: fbTitle})
				target = fb
			}
		}
		if !hasNamedGroups && b.cfg.CollapseSingleFallback && len(fbList) <= 1 && b.cfg.AllBucketTitle != "" {
			targetKey = browserFallbackGroupKey("")
			targetTitle = b.cfg.AllBucketTitle
			includeGroupInSearch = false
		}
		allGroupKeySet[targetKey] = struct{}{}

		searchHay := it.SearchText
		if includeGroupInSearch && targetTitle != "" && !strings.Contains(strings.ToLower(searchHay), strings.ToLower(targetTitle)) {
			searchHay += " " + targetTitle
		}
		if searching && !matchesAllSearchWords(searchHay, searchQuery) {
			continue
		}
		if target == nil {
			target = &bucket{key: targetKey, title: targetTitle}
			byKey[targetKey] = target
			buckets = append(buckets, target)
		}
		target.indices = append(target.indices, idx)
		matchedCount++
	}

	// Append fallback buckets in declared order.
	for _, fb := range fbList {
		k := browserFallbackGroupKey(fb.Key)
		if gb, ok := fallbackByKey[k]; ok && len(gb.indices) > 0 {
			buckets = append(buckets, gb)
		}
	}

	// Single-bucket ungrouped collapse label.
	if !hasNamedGroups && b.cfg.CollapseSingleFallback && len(buckets) == 1 && b.cfg.AllBucketTitle != "" {
		buckets[0].key = browserFallbackGroupKey("")
		buckets[0].title = b.cfg.AllBucketTitle
	}

	b.lastGroupKeys = make([]string, 0, len(allGroupKeySet))
	for k := range allGroupKeySet {
		b.lastGroupKeys = append(b.lastGroupKeys, k)
	}

	if b.summaryBox != nil {
		pills := slices.Clone(summaryPills)
		if hasNamedGroups {
			groupUnit := "Groups"
			if len(namedGroups) == 1 {
				groupUnit = "Group"
			}
			pills = append(pills, NewBadgePill(fmt.Sprintf("%d %s", len(namedGroups), groupUnit), badgeAmber))
		}
		if searching {
			matchTone := badgeSky
			if matchedCount == 0 {
				matchTone = badgeAmber
			}
			pills = append(pills, NewBadgePill(fmt.Sprintf("%d of %d Matching", matchedCount, len(items)), matchTone))
		}
		pills = append(pills, layout.NewSpacer())
		b.summaryBox.Objects = pills
		b.summaryBox.Refresh()
	}

	selectedIdx := -1
	if b.selectedID != "" {
		for i, it := range items {
			if it.ID == b.selectedID {
				selectedIdx = i
				break
			}
		}
	}
	if selectedIdx < 0 {
		b.selectedID = ""
	}

	if b.sidebarList != nil {
		if searching && matchedCount == 0 {
			b.pendingScrollToSelected = false
			b.sidebarRows = b.sidebarRows[:0]
			b.sidebarList.RecycleAll()
			b.sidebarList.Hide()
			if b.sidebarEmptyBox != nil {
				b.sidebarEmptyLbl.Hide()
				b.sidebarNoMatch.SetText(fmt.Sprintf("No %s match %q.", b.cfg.ItemNounPlural, strings.TrimSpace(searchQuery)))
				b.sidebarNoMatch.Show()
				b.sidebarClearBtn.Show()
				b.sidebarEmptyBox.Show()
				b.sidebarBox = b.sidebarEmptyBox
			}
		} else {
			rows := b.sidebarRows[:0]
			selRowIdx := -1
			for _, gb := range buckets {
				if len(gb.indices) == 0 {
					continue
				}
				groupKey := gb.key
				var isExpanded bool
				if searching {
					isExpanded = b.searchCollapsedGroups == nil || !b.searchCollapsedGroups[groupKey]
				} else {
					isExpanded = b.expandedGroups != nil && b.expandedGroups[groupKey]
				}

				rows = append(rows, botSidebarRowModel{
					isCategory: true,
					expanded:   isExpanded,
					title:      gb.title,
					badge:      strconv.Itoa(len(gb.indices)),
					onTap: func() {
						if searching {
							if b.searchCollapsedGroups == nil {
								b.searchCollapsedGroups = make(map[string]bool)
							}
							if isExpanded {
								b.searchCollapsedGroups[groupKey] = true
							} else {
								delete(b.searchCollapsedGroups, groupKey)
							}
						} else {
							if b.expandedGroups == nil {
								b.expandedGroups = make(map[string]bool)
							}
							if isExpanded {
								delete(b.expandedGroups, groupKey)
							} else {
								b.expandedGroups[groupKey] = true
							}
						}
						if b.cfg.OnRefresh != nil {
							b.cfg.OnRefresh()
						}
					},
				})

				if isExpanded {
					for _, itemIdx := range gb.indices {
						it := items[itemIdx]
						itemID := it.ID
						if b.firstVisibleID == "" {
							b.firstVisibleID = itemID
						}
						if itemID == b.selectedID {
							selRowIdx = len(rows)
						}
						rows = append(rows, botSidebarRowModel{
							isCategory: false,
							selected:   itemID == b.selectedID,
							enabled:    it.Enabled,
							dotColor:   it.DotColor,
							title:      it.Title,
							badge:      it.Badge,
							onTap: func() {
								b.selectItem(itemID)
							},
						})
					}
				}
			}
			b.sidebarRows = rows
			if b.sidebarEmptyBox != nil {
				b.sidebarEmptyBox.Hide()
			}
			b.sidebarList.Show()
			b.sidebarList.RefreshData()
			b.sidebarBox = b.sidebarList.content
			if b.pendingScrollToSelected {
				b.pendingScrollToSelected = false
				if selRowIdx >= 0 {
					b.sidebarList.ScrollToIndex(selRowIdx)
				}
			}
		}
	}

	if selectedIdx >= 0 && selectedIdx < len(items) && buildDetail != nil {
		preserve := b.cfg.ShouldPreserveDetail != nil &&
			b.cfg.ShouldPreserveDetail(b.selectedID) &&
			b.renderedDetailID == b.selectedID &&
			len(b.detailBox.Objects) > 0
		if !preserve {
			b.setDetailSingle(buildDetail(selectedIdx))
			b.renderedDetailID = b.selectedID
		}
	} else {
		b.renderedDetailID = ""
		b.setDetailSingle(b.emptySelDetail)
	}
	b.refreshContainers()
}

func (b *botMasterDetailView) refreshContainers() {
	if b.body != nil {
		b.body.Refresh()
	}
	if b.card != nil {
		b.card.Refresh()
	}
	refreshPanelVScroll(b.sidebarScroll)
	refreshPanelVScroll(b.detailScroll)
}

func distinctSortedGroups(groups ...string) []string {
	seen := make(map[string]string)
	for _, raw := range groups {
		g := strings.TrimSpace(raw)
		if g == "" {
			continue
		}
		k := strings.ToLower(g)
		if _, ok := seen[k]; !ok {
			seen[k] = g
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for _, g := range seen {
		out = append(out, g)
	}
	sortStringsNaturalFold(out)
	return out
}

func botGroupNames[T any](items []T, getGroup func(T) string) []string {
	raw := make([]string, 0, len(items))
	for _, it := range items {
		raw = append(raw, getGroup(it))
	}
	return distinctSortedGroups(raw...)
}

func newBotGroupSelectEntry(existingGroups []string, current, placeholder string) (fyne.CanvasObject, *widget.Entry) {
	if len(existingGroups) > 0 {
		sel := widget.NewSelectEntry(existingGroups)
		sel.SetPlaceHolder(placeholder)
		sel.SetText(current)
		return sel, &sel.Entry
	}
	e := widget.NewEntry()
	e.SetPlaceHolder(placeholder)
	e.SetText(current)
	return e, e
}
