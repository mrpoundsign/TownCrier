package ui

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// --- Sub-tab 2: Actions & Sub-Actions ---

func (v *BotTabView) buildActionsTab() fyne.CanvasObject {
	v.actionsSummaryBox = container.NewHBox()
	v.actionsSearchEntry = newActionSearchEntry()

	v.actionsSidebarList = NewVirtualList(
		func() int { return len(v.actionsSidebarRows) },
		func() fyne.CanvasObject { return newRecyclableSidebarRow() },
		func(id int, obj fyne.CanvasObject) {
			if id < 0 || id >= len(v.actionsSidebarRows) {
				return
			}
			if row, ok := obj.(*actionSidebarRow); ok {
				row.SetRow(v.actionsSidebarRows[id])
			}
		},
	)
	v.actionsSidebarList.RowGap = sharedCompactActionsTheme.Size(theme.SizeNamePadding)
	v.actionsSidebarList.MinWidth = 140
	v.actionsSidebarList.Overscan = 4
	v.actionsSidebarList.FallbackViewportH = 600
	v.actionsSidebarList.ItemMetrics = func(id int, _ float32) (float32, bool) {
		if id >= 0 && id < len(v.actionsSidebarRows) && v.actionsSidebarRows[id].isCategory {
			return 26, false
		}
		return 22, false
	}
	v.actionsSidebarList.OnRecycle = func(obj fyne.CanvasObject) {
		if row, ok := obj.(*actionSidebarRow); ok {
			row.ResetHover()
		}
	}
	v.actionsSidebarScroll = v.actionsSidebarList.scroller
	v.actionsSidebarBox = v.actionsSidebarList.content

	v.actionsSidebarEmptyLbl = widget.NewLabel("No actions yet.")
	v.actionsSidebarNoMatchLbl = widget.NewLabel("")
	v.actionsSidebarNoMatchLbl.Wrapping = fyne.TextWrapWord
	v.actionsSidebarClearBtn = widget.NewButtonWithIcon("Clear Search", theme.CancelIcon(), func() {
		if v.actionsSearchEntry != nil {
			v.actionsSearchEntry.SetText("")
			if v.window != nil && v.window.Canvas() != nil {
				v.window.Canvas().Focus(v.actionsSearchEntry)
			}
		}
	})
	v.actionsSidebarClearBtn.Importance = widget.LowImportance
	v.actionsSidebarEmptyBox = container.NewVBox(
		v.actionsSidebarEmptyLbl,
		newPaddingBox(8, 8, 8, 4, container.NewThemeOverride(v.actionsSidebarNoMatchLbl, sharedCompactMutedTextTheme)),
		newPaddingBox(8, 0, 8, 4, v.actionsSidebarClearBtn),
	)
	v.actionsSidebarEmptyBox.Hide()

	v.actionsNoItemsDetail = widget.NewLabel("No actions configured yet. Click 'New Action' or 'Import .sb…' to build a workflow.")
	emptyActLbl := widget.NewLabel("Expand a category on the left and select an action to inspect or edit its sub-action steps.")
	emptyActLbl.Wrapping = fyne.TextWrapWord
	v.actionsEmptyDetail = newPaddingBox(12, 16, 12, 16, container.NewThemeOverride(emptyActLbl, sharedCompactMutedTextTheme))

	v.actionsBox = container.NewVBox()
	v.actionsDetailScroll = newPanelVScroll(v.actionsBox)
	v.initActionsDragLayer()

	clearBtn := widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		v.actionsSearchEntry.SetText("")
		if v.window != nil && v.window.Canvas() != nil {
			v.window.Canvas().Focus(v.actionsSearchEntry)
		}
	})
	clearBtn.Importance = widget.LowImportance
	clearBtn.Hide()
	v.actionsSearchEntry.Icon = theme.SearchIcon()
	v.actionsSearchEntry.ActionItem = clearBtn

	v.actionsSearchEntry.OnChanged = func(text string) {
		if text == "" {
			clearBtn.Hide()
		} else {
			clearBtn.Show()
		}
		clear(v.searchCollapsedActionGroups)
		v.refreshActions(v.currentConfig().Bot)
		if v.actionsSidebarList != nil {
			v.actionsSidebarList.ScrollToTop()
		} else if v.actionsSidebarScroll != nil {
			v.actionsSidebarScroll.ScrollToTop()
		}
	}
	v.actionsSearchEntry.OnSubmitted = func(_ string) {
		if strings.TrimSpace(v.actionsSearchEntry.Text) != "" && v.firstVisibleActionID != "" {
			v.selectedActionID = v.firstVisibleActionID
			v.refreshActions(v.currentConfig().Bot)
			if v.actionsDetailScroll != nil {
				v.actionsDetailScroll.ScrollToTop()
			}
		}
	}
	v.actionsSearchEntry.onKeyEscape = func() {
		if v.actionsSearchEntry.Text != "" {
			v.actionsSearchEntry.SetText("")
		}
	}

	addActBtn := widget.NewButtonWithIcon("New Action", theme.ContentAddIcon(), func() {
		v.openActionDialog(-1)
	})
	addActBtn.Importance = widget.HighImportance

	importSBBtn := widget.NewButtonWithIcon("Import .sb…", theme.FolderOpenIcon(), func() {
		v.openSBImportDialog()
	})

	expandAllBtn := widget.NewButton("Expand All", func() {
		b := v.currentConfig().Bot
		if v.expandedActionGroups == nil {
			v.expandedActionGroups = make(map[string]bool)
		}
		clear(v.searchCollapsedActionGroups)
		for _, a := range b.Actions {
			v.expandedActionGroups[strings.ToLower(strings.TrimSpace(a.Group))] = true
		}
		v.refreshActions(b)
	})
	collapseAllBtn := widget.NewButton("Collapse All", func() {
		b := v.currentConfig().Bot
		if v.actionsSearchEntry != nil && strings.TrimSpace(v.actionsSearchEntry.Text) != "" {
			if v.searchCollapsedActionGroups == nil {
				v.searchCollapsedActionGroups = make(map[string]bool)
			}
			v.searchCollapsedActionGroups[""] = true
			for _, a := range b.Actions {
				v.searchCollapsedActionGroups[strings.ToLower(strings.TrimSpace(a.Group))] = true
			}
			v.refreshActions(b)
			return
		}
		clear(v.expandedActionGroups)
		v.refreshActions(b)
	})

	sidebarPane := container.NewBorder(
		newPaddingBox(0, 0, 4, 6, v.actionsSearchEntry),
		nil,
		nil,
		nil,
		container.NewStack(v.actionsSidebarList, v.actionsSidebarEmptyBox),
	)
	split := container.NewHSplit(sidebarPane, container.NewStack(v.actionsDetailScroll, v.actionsDragLayer))
	split.SetOffset(0.30)

	actionsTip := NewCalloutBanner("Tip: Pick a category & action on the left to view, reorder, duplicate/copy/paste (row menu or right-click), or test-run its sub-action steps.", badgeSky)
	v.actionsBody = container.NewBorder(
		newPaddingBox(0, 0, 0, 4, v.actionsSummaryBox),
		newPaddingBox(0, 4, 0, 0, actionsTip),
		nil,
		nil,
		split,
	)
	v.actionsCard = NewSectionCard(
		"Actions & Sub-Action Chains",
		"Ordered workflows of TTS, chat messages, moderation, variables, HTTP, OBS, and plugin actions",
		v.actionsBody,
	)
	v.actionsCard.SetHeaderRight(container.NewHBox(importSBBtn, expandAllBtn, collapseAllBtn, newPaddingBox(6, 0, 0, 0, addActBtn)))
	return v.actionsCard
}

func (v *BotTabView) clearActionSearchQuiet() {
	if v.actionsSearchEntry == nil || v.actionsSearchEntry.Text == "" {
		return
	}
	prev := v.actionsSearchEntry.OnChanged
	v.actionsSearchEntry.OnChanged = nil
	v.actionsSearchEntry.SetText("")
	v.actionsSearchEntry.OnChanged = prev
	if btn, ok := v.actionsSearchEntry.ActionItem.(*widget.Button); ok {
		btn.Hide()
	}
	clear(v.searchCollapsedActionGroups)
}

func (v *BotTabView) openSBImportDialog() {
	dlg := NewSBImportDialog(v.window, v.session, func(summary streamerbot.ApplySummary) {
		if len(summary.ImportedActionIDs) > 0 {
			v.clearActionSearchQuiet()
			v.selectedActionID = summary.ImportedActionIDs[0]
			v.pendingScrollActionSidebar = true
			if v.expandedActionGroups == nil {
				v.expandedActionGroups = make(map[string]bool)
			}
			actions := v.currentConfig().Bot.Actions
			hasNamed := len(actionGroupNames(actions)) > 0
			for _, a := range actions {
				if a.ID == v.selectedActionID {
					gk := strings.ToLower(strings.TrimSpace(a.Group))
					if !hasNamed {
						gk = ""
					}
					v.expandedActionGroups[gk] = true
					break
				}
			}
		}
		v.Refresh()
		if v.onConfigChanged != nil {
			v.onConfigChanged()
		}
	}, v.onStatus)
	dlg.Show()
}

func (v *BotTabView) buildActionRowCard(b config.BotAutomationConfig, actIdx int, linkIdx botLinkIndex) fyne.CanvasObject {
	a := b.Actions[actIdx]
	qName := a.QueueID
	if qName == "" {
		qName = "default"
	}

	enabledChk := widget.NewCheck("Enabled", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
			curIdx := findActionIndexByID(cfg, a.ID, actIdx)
			if curIdx >= 0 {
				cfg.Actions[curIdx].Enabled = checked
			}
		})
	})
	deckChk := widget.NewCheck("Deck", func(checked bool) {
		if v.initializing {
			return
		}
		var targetLabel string
		updated := false
		_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
			curIdx := findActionIndexByID(cfg, a.ID, actIdx)
			if curIdx >= 0 {
				cfg.Actions[curIdx].ExposeToDeck = checked
				targetLabel = actionDisplayLabel(cfg.Actions[curIdx])
				updated = true
			}
		})
		if updated {
			if checked {
				v.reportStatus(fmt.Sprintf("Exported action %q to external decks.", targetLabel))
			} else {
				v.reportStatus(fmt.Sprintf("Hid action %q from external decks.", targetLabel))
			}
		}
	})
	v.initializing = true
	enabledChk.SetChecked(a.Enabled)
	deckChk.SetChecked(a.ExposeToDeck)
	v.initializing = false

	testBtn := widget.NewButtonWithIcon("Test Run", theme.MediaPlayIcon(), func() {
		v.selectedActionID = a.ID
		v.runSelectedActionTest()
	})
	addSubBtn := widget.NewButtonWithIcon("Add Step", theme.ContentAddIcon(), func() {
		v.openSubActionDialog(actIdx, -1)
	})
	pasteSubBtn := widget.NewButtonWithIcon("Paste Step", theme.ContentPasteIcon(), func() {
		v.pasteSubActionsAt(actIdx, a.ID, nil, -1)
	})
	editActBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		v.openActionDialog(actIdx)
	})
	delActBtn := widget.NewButtonWithIcon("", resIconTrashMuted, func() {
		curBot := v.currentConfig().Bot
		curAct := a
		if curIdx := findActionIndexByID(&curBot, a.ID, actIdx); curIdx >= 0 {
			curAct = curBot.Actions[curIdx]
		}
		stepTotal := countTotalSubActions(curAct.SubActions)
		msg := fmt.Sprintf("Delete action %q (%d sub-action step(s))?", actionDisplayLabel(curAct), stepTotal)
		if refs := describeActionReferences(curBot, curAct.ID); len(refs) > 0 {
			shown := refs
			extra := ""
			if len(shown) > 6 {
				extra = fmt.Sprintf("\n• (+%d more)", len(shown)-6)
				shown = shown[:6]
			}
			msg += "\n\nWarning — Still referenced by:\n• " + strings.Join(shown, "\n• ") + extra
		}
		v.confirmDestructiveAction("Delete Action", msg, "Delete", func() {
			deleted := false
			_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
				delIdx := findActionIndexByID(cfg, curAct.ID, actIdx)
				if delIdx >= 0 {
					cfg.Actions = slices.Delete(cfg.Actions, delIdx, delIdx+1)
					deleted = true
				}
			})
			if deleted {
				v.reportStatus(fmt.Sprintf("Deleted action %q.", actionDisplayLabel(curAct)))
			}
		})
	})
	delActBtn.Importance = widget.LowImportance

	subRows := make([]fyne.CanvasObject, 0, len(a.SubActions)*2+1)
	if len(a.SubActions) == 0 {
		subRows = append(subRows, widget.NewLabel("  (no sub-actions — click Add Step or Paste Step)"))
	} else {
		dragCtrl := newSubActionDragController(v, actIdx, a.ID, a)
		subRows = append(subRows, v.renderSubActionRows(b, actIdx, a.ID, a, nil, a.SubActions, 0, dragCtrl)...)
	}

	stepUnit := "steps"
	if len(a.SubActions) == 1 {
		stepUnit = "step"
	}
	qTone := badgeSlate
	if strings.Contains(strings.ToLower(v.queueName(b, qName)), "concurrent") {
		qTone = badgeSky
	}
	titleLbl := widget.NewLabelWithStyle(a.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	titleLbl.Truncation = fyne.TextTruncateEllipsis
	hdrToolbar := container.NewHBox(
		deckChk,
		enabledChk,
		newPaddingBox(4, 0, 0, 0, container.NewThemeOverride(testBtn, sharedSkyButtonTheme)),
		addSubBtn,
		pasteSubBtn,
		editActBtn,
		newPaddingBox(4, 0, 0, 0, delActBtn),
	)
	hdrTop := container.NewBorder(nil, nil, nil, hdrToolbar, titleLbl)
	metaPills := make([]fyne.CanvasObject, 0, 5)
	if grp := strings.TrimSpace(a.Group); grp != "" {
		metaPills = append(metaPills, NewBadgePill(grp, badgeAmber))
	}
	metaPills = append(metaPills,
		NewBadgePill(v.queueName(b, qName), qTone),
		NewBadgePill(fmt.Sprintf("%d %s", len(a.SubActions), stepUnit), badgeSlate),
	)
	if a.ExposeToDeck {
		metaPills = append(metaPills, NewBadgePill("Deck", badgeEmerald))
	}
	metaPills = append(metaPills, layout.NewSpacer())
	hdr := container.NewVBox(hdrTop, newPaddingBox(2, 2, 0, 0, container.NewHBox(metaPills...)))
	incomingLinks := linkIdx.incomingByAction[a.ID]
	outgoingLinks := linkIdx.outgoingByAction[a.ID]
	var linksStrip fyne.CanvasObject
	if len(incomingLinks) > 0 || len(outgoingLinks) > 0 {
		actWidthFn := func() float32 {
			if v.actionsBox != nil && v.actionsBox.Size().Width > 80 {
				return v.actionsBox.Size().Width - 28
			}
			return 640
		}
		var linkRows []fyne.CanvasObject
		if len(incomingLinks) > 0 {
			linkRows = append(linkRows, buildAssocPillsFlow(v, "Triggered by:", nil, nil, incomingLinks, botLinkMaxActionCardPills, actWidthFn, "Triggered / Called By"))
		}
		if len(outgoingLinks) > 0 {
			linkRows = append(linkRows, buildAssocPillsFlow(v, "Calls:", nil, nil, outgoingLinks, botLinkMaxActionCardPills, actWidthFn, "Outgoing Action Links"))
		}
		linksStrip = newPaddingBox(2, 2, 0, 2, container.NewVBox(linkRows...))
	}
	var detailItems []fyne.CanvasObject
	if len(a.Variables) > 0 {
		varBadges := make([]string, 0, len(a.Variables))
		for _, av := range a.Variables {
			avCopy := av
			avCopy.Scope = "action"
			effKind, _ := effectiveDeclaredVarKind(avCopy, nil)
			valDisp := formatBotVarDisplayValue(effKind, av.DefaultValue, av.Sensitive, false)
			varBadges = append(varBadges, fmt.Sprintf("%%action.%s%% (%s=%s)", av.Name, effKind, valDisp))
		}
		varLbl := widget.NewLabel("Action Vars: " + strings.Join(varBadges, ", "))
		varLbl.Wrapping = fyne.TextWrapWord
		detailItems = append(detailItems, container.NewThemeOverride(varLbl, sharedCompactSubtleTextTheme))
	}
	detailItems = append(detailItems, subRows...)
	detailsBox := newPaddingBox(6, 4, 0, 2, NewSubgroupBox(container.NewVBox(detailItems...)))

	if linksStrip != nil {
		return NewRowCard(container.NewVBox(hdr, linksStrip, detailsBox))
	}
	return NewRowCard(container.NewVBox(hdr, detailsBox))
}

func (v *BotTabView) setActionsDetailSingle(obj fyne.CanvasObject) {
	if v.actionsBox == nil || obj == nil {
		return
	}
	if len(v.actionsBox.Objects) == 1 && v.actionsBox.Objects[0] == obj {
		return
	}
	v.actionsBox.Objects = []fyne.CanvasObject{obj}
	v.actionsBox.Refresh()
}

func (v *BotTabView) ensureActionsEmptyPlaceholders() {
	if v.actionsNoItemsDetail == nil {
		v.actionsNoItemsDetail = widget.NewLabel("No actions configured yet. Click 'New Action' or 'Import .sb…' to build a workflow.")
	}
	if v.actionsEmptyDetail == nil {
		emptyActLbl := widget.NewLabel("Expand a category on the left and select an action to inspect or edit its sub-action steps.")
		emptyActLbl.Wrapping = fyne.TextWrapWord
		v.actionsEmptyDetail = newPaddingBox(12, 16, 12, 16, container.NewThemeOverride(emptyActLbl, sharedCompactMutedTextTheme))
	}
}

func (v *BotTabView) refreshActions(b config.BotAutomationConfig) {
	v.hideSubActionDragOverlay()
	if v.actionsBox == nil {
		return
	}
	v.ensureActionsEmptyPlaceholders()
	searchQuery := ""
	if v.actionsSearchEntry != nil {
		searchQuery = v.actionsSearchEntry.Text
	}
	searching := strings.TrimSpace(searchQuery) != ""
	v.firstVisibleActionID = ""

	namedGroups := actionGroupNames(b.Actions)
	if len(b.Actions) == 0 {
		if v.actionsSummaryBox != nil {
			v.actionsSummaryBox.Objects = []fyne.CanvasObject{
				NewBadgePill("0 Actions", badgeSlate),
				NewBadgePill("0 Enabled", badgeEmerald),
				NewBadgePill("0 Total Steps", badgeSky),
				layout.NewSpacer(),
			}
			v.actionsSummaryBox.Refresh()
		}
		v.actionsSidebarRows = v.actionsSidebarRows[:0]
		if v.actionsSidebarList != nil {
			v.actionsSidebarList.RecycleAll()
			v.actionsSidebarList.Hide()
			if v.actionsSidebarEmptyBox != nil {
				v.actionsSidebarEmptyLbl.Show()
				v.actionsSidebarNoMatchLbl.Hide()
				v.actionsSidebarClearBtn.Hide()
				v.actionsSidebarEmptyBox.Show()
				v.actionsSidebarBox = v.actionsSidebarEmptyBox
			}
		} else if v.actionsSidebarBox != nil {
			v.actionsSidebarBox.Objects = []fyne.CanvasObject{widget.NewLabel("No actions yet.")}
			v.actionsSidebarBox.Refresh()
		}
		v.setActionsDetailSingle(v.actionsNoItemsDetail)
		if v.actionsBody != nil {
			v.actionsBody.Refresh()
		}
		if v.actionsCard != nil {
			v.actionsCard.Refresh()
		}
		refreshPanelVScroll(v.actionsSidebarScroll)
		refreshPanelVScroll(v.actionsDetailScroll)
		return
	}

	type groupBucket struct {
		key          string
		title        string
		indices      []int
		enabledCount int
	}
	var buckets []*groupBucket
	matchedCount := 0
	hasNamedGroups := len(namedGroups) > 0
	if !hasNamedGroups {
		all := &groupBucket{key: "", title: "All Actions"}
		for _, idx := range sortedActionIndices(b.Actions) {
			if !actionMatchesSearch(b.Actions[idx], hasNamedGroups, searchQuery) {
				continue
			}
			all.indices = append(all.indices, idx)
			matchedCount++
			if b.Actions[idx].Enabled {
				all.enabledCount++
			}
		}
		buckets = []*groupBucket{all}
	} else {
		buckets = make([]*groupBucket, 0, len(namedGroups)+1)
		byKey := make(map[string]*groupBucket, len(namedGroups)+1)
		for _, gName := range namedGroups {
			k := strings.ToLower(gName)
			gb := &groupBucket{key: k, title: gName}
			buckets = append(buckets, gb)
			byKey[k] = gb
		}
		ungrouped := &groupBucket{key: "", title: "Ungrouped"}
		for _, idx := range sortedActionIndices(b.Actions) {
			a := b.Actions[idx]
			if !actionMatchesSearch(a, hasNamedGroups, searchQuery) {
				continue
			}
			k := strings.ToLower(strings.TrimSpace(a.Group))
			target := ungrouped
			if k != "" {
				if gb, ok := byKey[k]; ok {
					target = gb
				}
			}
			target.indices = append(target.indices, idx)
			matchedCount++
			if a.Enabled {
				target.enabledCount++
			}
		}
		if len(ungrouped.indices) > 0 {
			buckets = append(buckets, ungrouped)
		}
	}

	if v.actionsSummaryBox != nil {
		enabledCount := 0
		totalSteps := 0
		for _, a := range b.Actions {
			if a.Enabled {
				enabledCount++
			}
			totalSteps += len(a.SubActions)
		}
		summaryPills := []fyne.CanvasObject{
			NewBadgePill(fmt.Sprintf("%d Actions", len(b.Actions)), badgeSlate),
			NewBadgePill(fmt.Sprintf("%d Enabled", enabledCount), badgeEmerald),
			NewBadgePill(fmt.Sprintf("%d Total Steps", totalSteps), badgeSky),
		}
		if len(namedGroups) > 0 {
			groupUnit := "Groups"
			if len(namedGroups) == 1 {
				groupUnit = "Group"
			}
			summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d %s", len(namedGroups), groupUnit), badgeAmber))
		}
		if searching {
			matchTone := badgeSky
			if matchedCount == 0 {
				matchTone = badgeAmber
			}
			summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d of %d Matching", matchedCount, len(b.Actions)), matchTone))
		}
		summaryPills = append(summaryPills, layout.NewSpacer())
		v.actionsSummaryBox.Objects = summaryPills
		v.actionsSummaryBox.Refresh()
	}

	// Resolve currently selected action for the right-hand detail pane.
	// By default everything starts collapsed with no action selected until the user clicks one.
	selectedIdx := -1
	for i, a := range b.Actions {
		if a.ID == v.selectedActionID {
			selectedIdx = i
			break
		}
	}
	if selectedIdx < 0 && v.selectedActionID == "" && len(v.expandedActions) > 0 {
		for i, a := range b.Actions {
			if v.expandedActions[a.ID] {
				selectedIdx = i
				v.selectedActionID = a.ID
				break
			}
		}
	}
	if selectedIdx < 0 {
		v.selectedActionID = ""
	}

	for _, gb := range buckets {
		if len(gb.indices) > 0 {
			v.firstVisibleActionID = b.Actions[gb.indices[0]].ID
			break
		}
	}

	if v.actionsSidebarList != nil || v.actionsSidebarBox != nil {
		if searching && matchedCount == 0 {
			v.pendingScrollActionSidebar = false
			v.actionsSidebarRows = v.actionsSidebarRows[:0]
			if v.actionsSidebarList != nil {
				v.actionsSidebarList.RecycleAll()
				v.actionsSidebarList.Hide()
				if v.actionsSidebarEmptyBox != nil {
					v.actionsSidebarEmptyLbl.Hide()
					v.actionsSidebarNoMatchLbl.SetText(fmt.Sprintf("No actions match %q.", strings.TrimSpace(searchQuery)))
					v.actionsSidebarNoMatchLbl.Show()
					v.actionsSidebarClearBtn.Show()
					v.actionsSidebarEmptyBox.Show()
					v.actionsSidebarBox = v.actionsSidebarEmptyBox
				}
			} else {
				noMatchLbl := widget.NewLabel(fmt.Sprintf("No actions match %q.", strings.TrimSpace(searchQuery)))
				noMatchLbl.Wrapping = fyne.TextWrapWord
				v.actionsSidebarBox.Objects = []fyne.CanvasObject{
					newPaddingBox(8, 8, 8, 4, container.NewThemeOverride(noMatchLbl, sharedCompactMutedTextTheme)),
				}
				v.actionsSidebarBox.Refresh()
			}
		} else {
			rows := v.actionsSidebarRows[:0]
			selRowIdx := -1
			for _, gb := range buckets {
				if len(gb.indices) == 0 {
					continue
				}
				groupKey := gb.key
				var isExpanded bool
				if searching {
					isExpanded = v.searchCollapsedActionGroups == nil || !v.searchCollapsedActionGroups[groupKey]
				} else {
					isExpanded = v.expandedActionGroups != nil && v.expandedActionGroups[groupKey]
				}

				rows = append(rows, botSidebarRowModel{
					isCategory: true,
					expanded:   isExpanded,
					title:      gb.title,
					badge:      strconv.Itoa(len(gb.indices)),
					onTap: func() {
						if searching {
							if v.searchCollapsedActionGroups == nil {
								v.searchCollapsedActionGroups = make(map[string]bool)
							}
							if isExpanded {
								v.searchCollapsedActionGroups[groupKey] = true
							} else {
								delete(v.searchCollapsedActionGroups, groupKey)
							}
						} else {
							if v.expandedActionGroups == nil {
								v.expandedActionGroups = make(map[string]bool)
							}
							if isExpanded {
								delete(v.expandedActionGroups, groupKey)
							} else {
								v.expandedActionGroups[groupKey] = true
							}
						}
						v.refreshActions(v.currentConfig().Bot)
					},
				})

				if isExpanded {
					for _, actIdx := range gb.indices {
						a := b.Actions[actIdx]
						actID := a.ID
						if actID == v.selectedActionID {
							selRowIdx = len(rows)
						}
						rows = append(rows, botSidebarRowModel{
							isCategory: false,
							selected:   actID == v.selectedActionID,
							enabled:    a.Enabled,
							title:      a.Name,
							badge:      strconv.Itoa(len(a.SubActions)),
							onTap: func() {
								v.selectedActionID = actID
								v.refreshActions(v.currentConfig().Bot)
								if v.actionsDetailScroll != nil {
									v.actionsDetailScroll.ScrollToTop()
								}
							},
						})
					}
				}
			}
			v.actionsSidebarRows = rows
			if v.actionsSidebarList != nil {
				if v.actionsSidebarEmptyBox != nil {
					v.actionsSidebarEmptyBox.Hide()
				}
				v.actionsSidebarList.Show()
				v.actionsSidebarList.RefreshData()
				v.actionsSidebarBox = v.actionsSidebarList.content
				if v.pendingScrollActionSidebar {
					v.pendingScrollActionSidebar = false
					if selRowIdx >= 0 {
						v.actionsSidebarList.ScrollToIndex(selRowIdx)
					}
				}
			} else {
				objs := make([]fyne.CanvasObject, len(rows))
				for i, rm := range rows {
					row := newRecyclableSidebarRow()
					row.SetRow(rm)
					objs[i] = row
				}
				v.actionsSidebarBox.Objects = objs
				v.actionsSidebarBox.Refresh()
			}
		}
	}

	if selectedIdx >= 0 && selectedIdx < len(b.Actions) {
		linkIdx := buildBotLinkIndex(b, v)
		v.setActionsDetailSingle(v.buildActionRowCard(b, selectedIdx, linkIdx))
	} else {
		v.setActionsDetailSingle(v.actionsEmptyDetail)
	}
	if v.actionsBody != nil {
		v.actionsBody.Refresh()
	}
	if v.actionsCard != nil {
		v.actionsCard.Refresh()
	}
	refreshPanelVScroll(v.actionsSidebarScroll)
	refreshPanelVScroll(v.actionsDetailScroll)
}

func cleanBotScopeLabel(scope string) string {
	switch canonicalBotVarScope(scope) {
	case "session":
		return "Session"
	case "action":
		return "Per-Action"
	case "user_persistent":
		return "Per-User"
	case "arg":
		return "Argument"
	default:
		return "Global"
	}
}

func summarizeSendChatPlatforms(sa config.BotSubActionDef) string {
	targets := sa.TargetChatPlatforms()
	if len(targets) == 0 {
		return "Triggering / Connected"
	}
	if len(targets) == 1 && targets[0] == "all" {
		return "All Connected"
	}
	labels := make([]string, 0, len(targets))
	for _, t := range targets {
		labels = append(labels, modPlatformDisplayName(t))
	}
	return strings.Join(labels, ", ")
}

func buildAudioOutputDisplayMap(fullCfg config.Config, savedID string) (labels []string, labelToID map[string]string, idToLabel map[string]string) {
	const defaultOutputLabel = "Default (Primary Output)"
	labels = []string{defaultOutputLabel}
	labelToID = map[string]string{defaultOutputLabel: ""}
	idToLabel = map[string]string{"": defaultOutputLabel}

	nameCounts := make(map[string]int, len(fullCfg.Audio.Outputs))
	for _, out := range fullCfg.Audio.Outputs {
		name := strings.TrimSpace(out.Name)
		if name == "" {
			name = out.ID
		}
		nameCounts[name]++
	}
	seenCounts := make(map[string]int, len(fullCfg.Audio.Outputs))
	for _, out := range fullCfg.Audio.Outputs {
		base := strings.TrimSpace(out.Name)
		if base == "" {
			base = out.ID
		}
		lbl := base
		if nameCounts[base] > 1 {
			seenCounts[base]++
			lbl = fmt.Sprintf("%s (#%d)", base, seenCounts[base])
		}
		labels = append(labels, lbl)
		labelToID[lbl] = out.ID
		idToLabel[out.ID] = lbl
	}
	if len(labels) > 2 {
		sortStringsNaturalFold(labels[1:])
	}
	cleanSaved := strings.TrimSpace(savedID)
	if cleanSaved != "" {
		if _, ok := idToLabel[cleanSaved]; !ok {
			if out, found := fullCfg.Audio.FindAudioOutput(cleanSaved); found {
				if lbl, exists := idToLabel[out.ID]; exists {
					idToLabel[cleanSaved] = lbl
					return labels, labelToID, idToLabel
				}
			}
			missingLbl := fmt.Sprintf("Missing Output (%s)", cleanSaved)
			labels = append(labels, missingLbl)
			labelToID[missingLbl] = cleanSaved
			idToLabel[cleanSaved] = missingLbl
		}
	}
	return labels, labelToID, idToLabel
}

func (v *BotTabView) audioOutputDisplayMap(fullCfg config.Config, savedID string) (labels []string, labelToID map[string]string, idToLabel map[string]string) {
	return buildAudioOutputDisplayMap(fullCfg, savedID)
}

func (v *BotTabView) audioOutputName(id string) string {
	clean := strings.TrimSpace(id)
	if clean == "" {
		return ""
	}
	cfg := v.currentConfig()
	if clean == config.BotVoiceAudioOutputSentinel {
		if cfg != nil {
			if respID := strings.TrimSpace(cfg.VoiceDetection.ResponseOutputID); respID != "" {
				if out, ok := cfg.Audio.FindAudioOutput(respID); ok && strings.TrimSpace(out.Name) != "" {
					return "Bot Output (" + out.Name + ")"
				}
				return "Bot Output (" + respID + ")"
			}
		}
		return "Bot Output (Primary)"
	}
	if cfg != nil {
		if out, ok := cfg.Audio.FindAudioOutput(clean); ok && strings.TrimSpace(out.Name) != "" {
			return out.Name
		}
	}
	return clean
}

func (v *BotTabView) isActionExclusivelyVoiceLinked(b config.BotAutomationConfig, actionID string) bool {
	cleanID := strings.TrimSpace(actionID)
	if cleanID == "" {
		return false
	}
	linkIdx := buildBotLinkIndex(b, v)
	links := linkIdx.incomingByAction[cleanID]
	if len(links) == 0 {
		return false
	}
	for _, l := range links {
		if l.Kind != "voice" {
			return false
		}
	}
	return true
}

func (v *BotTabView) summarizeSubAction(b config.BotAutomationConfig, sa config.BotSubActionDef) string {
	out := v.summarizeSubActionInner(b, sa)
	if sa.StopOnError && !isNonFailingSubActionKind(sa.Kind) {
		out += " [stop on error]"
	}
	return out
}

func isNonFailingSubActionKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "comment", "break", "delay":
		return true
	default:
		return false
	}
}

func (v *BotTabView) summarizeSubActionInner(b config.BotAutomationConfig, sa config.BotSubActionDef) string {
	switch sa.Kind {
	case "speak_tts":
		base := fmt.Sprintf("Speak TTS: %q", sa.Text)
		switch config.NormalizeTTSVoiceMode(sa.VoiceMode) {
		case config.TTSVoiceModeBot:
			base = fmt.Sprintf("Speak TTS (Bot Voice): %q", sa.Text)
		case config.TTSVoiceModeDefault:
			base = fmt.Sprintf("Speak TTS: %q", sa.Text)
		case config.TTSVoiceModeCustom:
			if strings.TrimSpace(sa.VoiceID) != "" {
				voiceLbl := cleanVoiceDisplayName(sa.VoiceID)
				if p := config.ClampPitchSemitones(sa.Pitch); p != 0 {
					voiceLbl += ", " + FormatPitchSemitones(p)
				}
				base = fmt.Sprintf("Speak TTS (%s): %q", voiceLbl, sa.Text)
			} else if p := config.ClampPitchSemitones(sa.Pitch); p != 0 {
				base = fmt.Sprintf("Speak TTS (%s): %q", FormatPitchSemitones(p), sa.Text)
			}
		default:
			if strings.TrimSpace(sa.VoiceID) != "" {
				voiceLbl := cleanVoiceDisplayName(sa.VoiceID)
				if p := config.ClampPitchSemitones(sa.Pitch); p != 0 {
					voiceLbl += ", " + FormatPitchSemitones(p)
				}
				base = fmt.Sprintf("Speak TTS (%s): %q", voiceLbl, sa.Text)
			} else if p := config.ClampPitchSemitones(sa.Pitch); p != 0 {
				base = fmt.Sprintf("Speak TTS (%s): %q", FormatPitchSemitones(p), sa.Text)
			}
		}
		if outName := v.audioOutputName(sa.AudioOutputID); outName != "" {
			return base + " -> " + outName
		}
		return base
	case "send_chat":
		return fmt.Sprintf("Send Chat (%s): %q", summarizeSendChatPlatforms(sa), sa.Text)
	case "play_sound":
		src := strings.TrimSpace(sa.SoundPath)
		if strings.TrimSpace(sa.SoundPreset) != "" {
			src = audio.SoundPresetLabel(sa.SoundPreset)
		}
		if src == "" {
			src = "(none)"
		}
		summary := "Play Sound: " + src
		if sa.SoundVolume > 0 {
			if pct := int(sa.SoundVolume*100 + 0.5); pct != 100 {
				summary += fmt.Sprintf(" (%d%%)", pct)
			}
		}
		if outName := v.audioOutputName(sa.AudioOutputID); outName != "" {
			summary += " -> " + outName
		}
		return summary
	case "platform_action":
		platName := modPlatformDisplayName(sa.Platform)
		if strings.TrimSpace(sa.Platform) == "" {
			platName = "Twitch"
		}
		op := strings.ToLower(strings.TrimSpace(sa.Operation))
		switch op {
		case "lookup_user":
			target := strings.TrimSpace(sa.Target)
			if target == "" {
				target = "%targetUser%"
			}
			return fmt.Sprintf("Platform (%s): Lookup User %s", platName, target)
		case "broadcaster_info":
			return fmt.Sprintf("Platform (%s): Get Broadcaster Info", platName)
		case "follow_age":
			target := strings.TrimSpace(sa.Target)
			if target == "" {
				target = "%targetUser%"
			}
			return fmt.Sprintf("Platform (%s): Follow Age %s", platName, target)
		case "shoutout":
			target := strings.TrimSpace(sa.Target)
			if target == "" {
				target = "%targetUser%"
			}
			return fmt.Sprintf("Platform (%s): Shoutout %s", platName, target)
		case "announcement":
			if c := strings.TrimSpace(sa.AnnouncementColor); c != "" {
				return fmt.Sprintf("Platform (%s): Announcement [%s] %q", platName, c, sa.Text)
			}
			return fmt.Sprintf("Platform (%s): Announcement %q", platName, sa.Text)
		case "toggle_reward":
			rw := strings.TrimSpace(sa.RewardID)
			if rw == "" {
				rw = strings.TrimSpace(sa.Target)
			}
			return fmt.Sprintf("Platform (%s): Reward (%s) %q", platName, botOptionLabel(botRewardToggleModeOptions, sa.Mode), rw)
		case "clear_chat":
			return fmt.Sprintf("Platform (%s): Clear Chat", platName)
		case "chat_mode":
			return fmt.Sprintf("Platform (%s): Chat Mode → %s", platName, botOptionLabel(botTwitchChatModeOptions, sa.Mode))
		case "shield_mode":
			return fmt.Sprintf("Platform (%s): Shield Mode → %s", platName, botOptionLabel(botShieldModeOptions, sa.Mode))
		case "commercial":
			dur := sa.DurationSeconds
			if dur <= 0 {
				dur = 30
			}
			return fmt.Sprintf("Platform (%s): Commercial (%ds)", platName, dur)
		case "raid":
			if strings.EqualFold(strings.TrimSpace(sa.Mode), "cancel") {
				return fmt.Sprintf("Platform (%s): Cancel Raid", platName)
			}
			target := strings.TrimSpace(sa.Target)
			if target == "" {
				target = "%targetUser%"
			}
			return fmt.Sprintf("Platform (%s): Raid %s", platName, target)
		case "update_broadcast":
			return fmt.Sprintf("Platform (%s): Update Broadcast %q", platName, sa.Text)
		case "ad_break":
			dur := sa.DurationSeconds
			if dur <= 0 {
				if strings.EqualFold(sa.Platform, "kick") {
					dur = 60
				} else {
					dur = 30
				}
			}
			if strings.EqualFold(sa.Platform, "kick") {
				return fmt.Sprintf("Platform (%s): Run Ad Break (%ds)", platName, dur)
			}
			return fmt.Sprintf("Platform (%s): Ad Break Cuepoint (%ds)", platName, dur)
		case "create_clip":
			if sv := strings.TrimSpace(sa.SaveVar); sv != "" {
				return fmt.Sprintf("Platform (%s): Create Clip → %%%s%%", platName, sv)
			}
			return fmt.Sprintf("Platform (%s): Create Clip", platName)
		case "stream_marker":
			if desc := strings.TrimSpace(sa.Text); desc != "" {
				return fmt.Sprintf("Platform (%s): Stream Marker %q", platName, desc)
			}
			return fmt.Sprintf("Platform (%s): Create Stream Marker", platName)
		case "update_channel_info":
			var parts []string
			if t := strings.TrimSpace(sa.Text); t != "" {
				parts = append(parts, fmt.Sprintf("title=%q", t))
			}
			if c := strings.TrimSpace(sa.ChannelCategory); c != "" {
				parts = append(parts, "category="+c)
			}
			if len(sa.ChannelTags) > 0 {
				parts = append(parts, "tags="+strings.Join(sa.ChannelTags, ","))
			}
			if len(parts) > 0 {
				return fmt.Sprintf("Platform (%s): Update Channel (%s)", platName, strings.Join(parts, ", "))
			}
			return fmt.Sprintf("Platform (%s): Update Channel Info", platName)
		default:
			opts := botPlatformOpOptionsFor(sa.Platform)
			return fmt.Sprintf("Platform (%s): %s", platName, botOptionLabel(opts, sa.Operation))
		}
	case "moderate":
		return fmt.Sprintf("Moderate %s: %s %s", modPlatformDisplayName(sa.Platform), botOptionLabel(botModerationOpOptions, sa.Operation), sa.Target)
	case "redemption_status":
		stLbl := botOptionLabel(botRedemptionStatusOptions, sa.RedemptionStatus)
		if strings.TrimSpace(sa.RedemptionStatus) == "" {
			stLbl = botOptionLabel(botRedemptionStatusOptions, "FULFILLED")
		}
		var extras []string
		if p := strings.TrimSpace(sa.Platform); p != "" {
			extras = append(extras, p)
		}
		if r := strings.TrimSpace(sa.RewardID); r != "" {
			extras = append(extras, "reward="+r)
		}
		if len(extras) > 0 {
			return fmt.Sprintf("Redemption: %s (%s)", stLbl, strings.Join(extras, ", "))
		}
		return "Redemption: " + stLbl
	case "set_var":
		valDisp := fmt.Sprintf("%q", sa.Value)
		if isBotSubActionVarSensitive(b, v.selectedActionID, sa) && strings.TrimSpace(sa.Value) != "" {
			valDisp = maskedSecretDisplay
		}
		switch strings.ToLower(strings.TrimSpace(sa.ValueMode)) {
		case "list_add_unique":
			return fmt.Sprintf("Set Var (%s): %s += unique %s", cleanBotScopeLabel(sa.Scope), sa.Key, valDisp)
		case "list_append":
			return fmt.Sprintf("Set Var (%s): %s += %s", cleanBotScopeLabel(sa.Scope), sa.Key, valDisp)
		case "list_remove":
			return fmt.Sprintf("Set Var (%s): %s -= %s", cleanBotScopeLabel(sa.Scope), sa.Key, valDisp)
		case "list_clear":
			return fmt.Sprintf("Set Var (%s): %s = [] (Clear List)", cleanBotScopeLabel(sa.Scope), sa.Key)
		case "regex_extract":
			return fmt.Sprintf("Set Var (%s): %s = regex extract /%s/ -> %q on %s", cleanBotScopeLabel(sa.Scope), sa.Key, sa.RegexPattern, sa.RegexOutput, valDisp)
		case "regex_replace":
			return fmt.Sprintf("Set Var (%s): %s = regex replace /%s/ -> %q on %s", cleanBotScopeLabel(sa.Scope), sa.Key, sa.RegexPattern, sa.RegexOutput, valDisp)
		default:
			return fmt.Sprintf("Set Var (%s): %s = %s", cleanBotScopeLabel(sa.Scope), sa.Key, valDisp)
		}
	case "inc_var":
		return fmt.Sprintf("Inc Var (%s): %s += %g", cleanBotScopeLabel(sa.Scope), sa.Key, sa.Delta)
	case "if_else":
		opLabel := botOptionLabel(botConditionOperatorOptions, sa.Operator)
		if isTextConditionOp(sa.Operator) && !sa.IsCaseInsensitive() {
			opLabel += " (case-sensitive)"
		}
		base := fmt.Sprintf("If %q %s %q", sa.LHS, opLabel, sa.RHS)
		if len(sa.ThenSubActions) == 0 && len(sa.ElseSubActions) == 0 {
			return base
		}
		var parts []string
		if len(sa.ThenSubActions) > 0 {
			parts = append(parts, "Then: "+v.summarizeConditionBranch(b, sa.ThenSubActions))
		}
		if len(sa.ElseSubActions) > 0 {
			parts = append(parts, "Else: "+v.summarizeConditionBranch(b, sa.ElseSubActions))
		}
		return base + " (" + strings.Join(parts, "; ") + ")"
	case "delay":
		if expr := strings.TrimSpace(sa.DelayExpr); expr != "" {
			return fmt.Sprintf("Wait %s ms", expr)
		}
		return fmt.Sprintf("Wait %d ms", sa.DelayMs)
	case "http_request":
		return fmt.Sprintf("HTTP %s %s", sa.Method, sa.URL)
	case "run_action":
		return "Run Action > " + v.actionName(b, sa.TargetActionID)
	case "foreach":
		itemVar := strings.TrimSpace(sa.ItemVar)
		if itemVar == "" {
			itemVar = "item"
		}
		var base string
		if sa.IsInlineLoop() {
			stepWord := "steps"
			if len(sa.SubActions) == 1 {
				stepWord = "step"
			}
			base = fmt.Sprintf("For Each %%%s%% in %q (%d %s)", itemVar, strings.TrimSpace(sa.ListSource), len(sa.SubActions), stepWord)
		} else {
			base = fmt.Sprintf("For Each %%%s%% in %q -> %s", itemVar, strings.TrimSpace(sa.ListSource), v.actionName(b, sa.TargetActionID))
		}
		var extras []string
		if sa.DelayMs > 0 {
			extras = append(extras, fmt.Sprintf("%dms delay", sa.DelayMs))
		}
		if !sa.IsInlineLoop() && sa.StopOnBreak {
			extras = append(extras, "stop on break")
		}
		if len(extras) > 0 {
			return base + " (" + strings.Join(extras, ", ") + ")"
		}
		return base
	case "repeat":
		cnt := strings.TrimSpace(sa.RepeatCount)
		if cnt == "" {
			cnt = "0"
		}
		var base string
		if sa.IsInlineLoop() {
			stepWord := "steps"
			if len(sa.SubActions) == 1 {
				stepWord = "step"
			}
			base = fmt.Sprintf("Repeat %s time(s) (%d %s)", cnt, len(sa.SubActions), stepWord)
		} else {
			base = fmt.Sprintf("Repeat %s time(s) -> %s", cnt, v.actionName(b, sa.TargetActionID))
		}
		var extras []string
		if sa.DelayMs > 0 {
			extras = append(extras, fmt.Sprintf("%dms delay", sa.DelayMs))
		}
		if !sa.IsInlineLoop() && sa.StopOnBreak {
			extras = append(extras, "stop on break")
		}
		if len(extras) > 0 {
			return base + " (" + strings.Join(extras, ", ") + ")"
		}
		return base
	case "overlay_broadcast":
		return fmt.Sprintf("Overlay Event (%s): %s", v.pluginName(sa.PluginUUID), sa.EventName)
	case "overlay_visibility":
		mode := strings.TrimSpace(sa.Mode)
		if mode == "" {
			mode = "toggle"
		}
		return fmt.Sprintf("Unified Overlay: %s • %s", botOptionLabel(botOverlayVisibilityModeOptions, mode), v.overlayObjectLabel(sa.Target))
	case "obs":
		if strings.EqualFold(sa.OBSOperation, "set_scene") && strings.TrimSpace(sa.OBSScene) != "" {
			if m := strings.TrimSpace(sa.OBSMode); m != "" && !strings.EqualFold(m, "program") {
				return fmt.Sprintf("OBS: Switch Scene (%s) • %s", botOptionLabel(botOBSSceneTargetOptions, m), strings.TrimSpace(sa.OBSScene))
			}
			return "OBS: Switch Scene • " + strings.TrimSpace(sa.OBSScene)
		}
		if strings.EqualFold(sa.OBSOperation, "toggle_stream") {
			switch strings.ToLower(strings.TrimSpace(sa.OBSMode)) {
			case "start":
				return "OBS: Start Streaming"
			case "stop":
				return "OBS: Stop Streaming"
			default:
				return "OBS: Toggle Streaming"
			}
		}
		if strings.EqualFold(sa.OBSOperation, "set_mute") {
			verb := "Toggle Mute"
			switch strings.ToLower(strings.TrimSpace(sa.OBSMode)) {
			case "mute":
				verb = "Mute Input"
			case "unmute":
				verb = "Unmute Input"
			}
			if inp := strings.TrimSpace(sa.OBSInput); inp != "" {
				return fmt.Sprintf("OBS: %s • %s", verb, inp)
			}
			return "OBS: " + verb
		}
		opLbl := botOptionLabel(botOBSOperationOptions, sa.OBSOperation)
		var details []string
		if s := strings.TrimSpace(sa.OBSScene); s != "" {
			details = append(details, "scene="+s)
		}
		if s := strings.TrimSpace(sa.OBSSource); s != "" {
			details = append(details, "src="+s)
		}
		if s := strings.TrimSpace(sa.OBSFilter); s != "" {
			details = append(details, "filter="+s)
		}
		if s := strings.TrimSpace(sa.OBSInput); s != "" {
			details = append(details, "input="+s)
		}
		if s := strings.TrimSpace(sa.OBSTransition); s != "" {
			details = append(details, "transition="+s)
		}
		if strings.EqualFold(sa.OBSOperation, "zoom_source") && sa.OBSZoomFactor > 0 {
			details = append(details, fmt.Sprintf("factor=%.2gx", sa.OBSZoomFactor))
		}
		if strings.EqualFold(sa.OBSOperation, "set_volume") {
			if strings.EqualFold(sa.OBSMode, "step") {
				details = append(details, fmt.Sprintf("delta=%+.0f%%", sa.OBSVolumePct))
			} else {
				details = append(details, fmt.Sprintf("vol=%.0f%%", sa.OBSVolumePct))
			}
		}
		if strings.EqualFold(sa.OBSOperation, "custom_request") && strings.TrimSpace(sa.OBSRequestType) != "" {
			details = append(details, "req="+strings.TrimSpace(sa.OBSRequestType))
		}
		if m := strings.TrimSpace(sa.OBSMode); m != "" && (!strings.EqualFold(sa.OBSOperation, "set_scene") || !strings.EqualFold(m, "program")) {
			details = append(details, "mode="+m)
		}
		if len(details) > 0 {
			return fmt.Sprintf("OBS: %s (%s)", opLbl, strings.Join(details, " "))
		}
		return "OBS: " + opLbl
	case "voice_subtitles":
		op := strings.TrimSpace(sa.Operation)
		if op == "" {
			op = "toggle"
		}
		return "Voice Subtitles (CC): " + botOptionLabel(botVoiceSubtitlesOpOptions, op)
	case "plugin_action":
		if summary, ok := formatCSharpPluginSubActionSummary(sa); ok {
			return summary
		}
		summary := fmt.Sprintf("Plugin Action: %s — %s", v.pluginName(sa.PluginUUID), v.pluginActionName(sa.PluginUUID, sa.PluginActionID))
		var parts []string
		for _, k := range slices.Sorted(maps.Keys(sa.Params)) {
			if strings.HasPrefix(k, "__tc_") {
				continue
			}
			if val := strings.TrimSpace(sa.Params[k]); val != "" {
				parts = append(parts, k+"="+val)
			}
		}
		if len(parts) > 0 {
			summary += " (" + strings.Join(parts, ", ") + ")"
		}
		return summary
	case "deck_visual":
		target := "This Action"
		if cleanID := strings.TrimSpace(sa.TargetActionID); cleanID != "" {
			target = v.actionName(b, cleanID)
		}
		dv := sa.DeckVisual
		if dv != nil && dv.Reset {
			return fmt.Sprintf("Set Deck Visual: %s (Reset to Default)", target)
		}
		var detail []string
		if dv != nil {
			if c := strings.TrimSpace(dv.Color); c != "" {
				detail = append(detail, c)
			}
			if t := strings.TrimSpace(dv.Title); t != "" {
				detail = append(detail, fmt.Sprintf("%q", t))
			}
			if s := strings.TrimSpace(dv.Subtitle); s != "" {
				detail = append(detail, "("+s+")")
			}
			if len(detail) == 0 && strings.TrimSpace(dv.Icon) != "" {
				detail = append(detail, "icon="+dv.Icon)
			}
		}
		if len(detail) == 0 {
			return "Set Deck Visual: " + target
		}
		return fmt.Sprintf("Set Deck Visual: %s → %s", target, strings.Join(detail, " "))
	case "streamerbot_action":
		return "Streamer.bot Action: " + strings.TrimSpace(sa.TargetActionID)
	case "file_io":
		return fmt.Sprintf("File I/O (%s): %s", botOptionLabel(botFileIOOpOptions, sa.Operation), strings.TrimSpace(sa.FilePath))
	case "bot_control":
		opLbl := botOptionLabel(botBotControlOpOptions, sa.Operation)
		if t := strings.TrimSpace(sa.Target); t != "" {
			return fmt.Sprintf("Bot Control: %s • %s", opLbl, t)
		}
		return "Bot Control: " + opLbl
	case "quote":
		op := strings.TrimSpace(sa.Operation)
		if op == "" {
			op = "get"
		}
		return fmt.Sprintf("Quote (%s)", op)
	case "input_dialog":
		if t := strings.TrimSpace(sa.Title); t != "" {
			return "Input Dialog: " + t
		}
		return "Input Dialog"
	case "run_program":
		state := "Blocked (Needs Approval)"
		if sa.Approved {
			state = "Approved"
		}
		if p := strings.TrimSpace(sa.FilePath); p != "" {
			return fmt.Sprintf("Run Program (%s): %s", state, p)
		}
		return "Run Program (" + state + ")"
	case "while":
		opLbl := botOptionLabel(botConditionOperatorOptions, sa.Operator)
		return fmt.Sprintf("While %q %s %q (%d step(s))", sa.LHS, opLbl, sa.RHS, len(sa.SubActions))
	case "notification":
		title := strings.TrimSpace(sa.Title)
		msg := strings.TrimSpace(sa.Text)
		if title != "" && msg != "" {
			return fmt.Sprintf("Notification: %s — %s", title, msg)
		}
		if title != "" {
			return "Notification: " + title
		}
		if msg != "" {
			return "Notification: " + msg
		}
		return "OS Desktop Notification"
	case "random_group":
		return fmt.Sprintf("Random Group (%d step(s))", len(sa.SubActions))
	case "comment":
		prefix := "Comment"
		if strings.EqualFold(strings.TrimSpace(sa.Operation), "log") {
			prefix = "Log"
		}
		if txt := strings.TrimSpace(sa.Text); txt != "" {
			return fmt.Sprintf("%s: %s", prefix, txt)
		}
		return prefix
	case "break":
		switch sa.BreakMode() {
		case "loop":
			return "Break Loop (Exit Enclosing Loop)"
		case "continue":
			return "Continue Loop (Next Iteration)"
		default:
			return "Stop Action (Break)"
		}
	default:
		return botOptionLabel(botSubActionKindOptions, sa.Kind)
	}
}

func (v *BotTabView) summarizeConditionBranch(b config.BotAutomationConfig, steps []config.BotSubActionDef) string {
	mode, targetID, custom := decodeConditionBranch(steps)
	switch mode {
	case "break":
		return "Stop"
	case "run_action":
		return "Run " + v.actionName(b, targetID)
	case "run_action_break":
		return "Run " + v.actionName(b, targetID) + " & Stop"
	default:
		if len(custom) == 1 {
			return "1 step"
		}
		return fmt.Sprintf("%d steps", len(custom))
	}
}

func (v *BotTabView) openActionDialog(idx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig().Bot
	editing := idx >= 0 && idx < len(cfg.Actions)
	var cur config.BotActionDef
	if editing {
		cur = cfg.Actions[idx]
	} else {
		cur = config.BotActionDef{ID: newBotItemID("act"), Enabled: true, QueueID: "default", StopOnError: true}
	}
	stopOnErrorChk := widget.NewCheck("Stop action if any step errors", nil)
	stopOnErrorChk.SetChecked(cur.StopOnError)
	curVars := slices.Clone(cur.Variables)
	curTestArgs := maps.Clone(cur.TestArgs)
	if curTestArgs == nil {
		curTestArgs = make(map[string]string)
	}

	nameEntry := widget.NewEntry()
	nameEntry.SetText(cur.Name)

	existingGroups := actionGroupNames(cfg.Actions)
	var groupWidget fyne.CanvasObject
	var groupEntry *widget.Entry
	if len(existingGroups) > 0 {
		groupSelect := widget.NewSelectEntry(existingGroups)
		groupSelect.SetPlaceHolder("Optional group (e.g. Shoutouts, OBS)")
		groupSelect.SetText(cur.Group)
		groupWidget = groupSelect
		groupEntry = &groupSelect.Entry
	} else {
		groupEntry = widget.NewEntry()
		groupEntry.SetPlaceHolder("Optional group (e.g. Shoutouts, OBS)")
		groupEntry.SetText(cur.Group)
		groupWidget = groupEntry
	}

	qLabels, qLabelToID, qIDToLabel := v.queueDisplayMap(cfg)
	qSelect := widget.NewSelect(qLabels, nil)
	if lbl, ok := qIDToLabel[cur.QueueID]; ok {
		qSelect.SetSelected(lbl)
	} else if len(qLabels) > 0 {
		qSelect.SetSelected(qLabels[0])
	}

	varNameEntry := widget.NewEntry()
	varNameEntry.SetPlaceHolder("name (e.g. stepCount)")
	varKindSel := widget.NewSelect(botOptionLabels(botVarKindOptions), nil)
	varKindSel.SetSelected(botOptionLabel(botVarKindOptions, "string"))
	varDefEntry := widget.NewEntry()
	varDefEntry.SetPlaceHolder("default value")
	var varDefToggleBtn *widget.Button
	varDefToggleBtn = widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
		varDefEntry.Password = !varDefEntry.Password
		if varDefEntry.Password {
			varDefToggleBtn.SetIcon(theme.VisibilityIcon())
		} else {
			varDefToggleBtn.SetIcon(theme.VisibilityOffIcon())
		}
		varDefEntry.Refresh()
	})
	varDefToggleBtn.Importance = widget.LowImportance
	varDefToggleBtn.Hide()
	varDefSensChk := widget.NewCheck("Sensitive (mask value)", func(checked bool) {
		varDefEntry.Password = checked
		if checked {
			varDefToggleBtn.SetIcon(theme.VisibilityIcon())
			varDefToggleBtn.Show()
		} else {
			varDefToggleBtn.Hide()
		}
		varDefEntry.Refresh()
	})
	varDefBox := container.NewBorder(nil, nil, nil, varDefToggleBtn, varDefEntry)
	revealedActionVars := make(map[string]bool)
	actionVarsBox := container.NewVBox()
	type actionVarRename struct {
		oldName string
		newName string
		newKind string
	}
	var pendingActionVarRenames []actionVarRename

	var refreshActionVars func()
	refreshActionVars = func() {
		if len(curVars) == 0 {
			actionVarsBox.Objects = []fyne.CanvasObject{
				widget.NewLabelWithStyle("No per-action variables declared yet.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}),
			}
			actionVarsBox.Refresh()
			return
		}
		rows := make([]fyne.CanvasObject, 0, len(curVars))
		for i, av := range curVars {
			vIdx := i
			avCopy := av
			avCopy.Scope = "action"
			effKind, _ := effectiveDeclaredVarKind(avCopy, nil)
			varKeyLower := strings.ToLower(strings.TrimSpace(av.Name))
			revealed := revealedActionVars[varKeyLower]
			editVarBtn := widget.NewButtonWithIcon("", theme.DocumentCreateIcon(), func() {
				if vIdx >= len(curVars) {
					return
				}
				oldName := strings.TrimSpace(curVars[vIdx].Name)
				oldKind := curVars[vIdx].Kind
				openEditActionVarDialog(v.window, curVars, vIdx, func(updated config.BotVariableDef) {
					curVars[vIdx] = updated
					if oldName != updated.Name || !strings.EqualFold(oldKind, updated.Kind) {
						pendingActionVarRenames = append(pendingActionVarRenames, actionVarRename{
							oldName: oldName,
							newName: updated.Name,
							newKind: updated.Kind,
						})
					}
					delete(revealedActionVars, strings.ToLower(strings.TrimSpace(oldName)))
					refreshActionVars()
				})
			})
			editVarBtn.Importance = widget.LowImportance
			rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				if vIdx < len(curVars) {
					delete(revealedActionVars, strings.ToLower(strings.TrimSpace(curVars[vIdx].Name)))
					curVars = slices.Delete(curVars, vIdx, vIdx+1)
					refreshActionVars()
				}
			})
			rmBtn.Importance = widget.LowImportance
			valDisp := formatBotVarDisplayValue(effKind, av.DefaultValue, av.Sensitive, revealed)
			sensTag := ""
			if av.Sensitive {
				sensTag = " [Sensitive]"
			}
			lbl := widget.NewLabel(fmt.Sprintf("%%action.%s%% (%s%s) • default = %s", av.Name, botOptionLabel(botVarKindOptions, effKind), sensTag, valDisp))
			lbl.Wrapping = fyne.TextWrapWord
			btnItems := make([]fyne.CanvasObject, 0, 3)
			if av.Sensitive {
				revIcon := theme.VisibilityIcon()
				if revealed {
					revIcon = theme.VisibilityOffIcon()
				}
				revBtn := widget.NewButtonWithIcon("", revIcon, func() {
					revealedActionVars[varKeyLower] = !revealed
					refreshActionVars()
				})
				revBtn.Importance = widget.LowImportance
				btnItems = append(btnItems, revBtn)
			}
			btnItems = append(btnItems, editVarBtn, rmBtn)
			rows = append(rows, container.NewBorder(nil, nil, nil, newPaddingBox(8, 0, 0, 0, container.NewHBox(btnItems...)), lbl))
		}
		actionVarsBox.Objects = rows
		actionVarsBox.Refresh()
	}
	refreshActionVars()

	addActionVarBtn := widget.NewButtonWithIcon("Add Variable", theme.ContentAddIcon(), func() {
		name := strings.TrimSpace(varNameEntry.Text)
		if name == "" {
			return
		}
		kind := botOptionKey(botVarKindOptions, varKindSel.Selected)
		defVal := varDefEntry.Text
		if kind == "list" {
			defVal = config.FormatBotList(config.ParseBotList(defVal))
		}
		nv := config.BotVariableDef{
			Name:         name,
			Scope:        "action",
			Kind:         kind,
			DefaultValue: defVal,
			Sensitive:    varDefSensChk.Checked,
		}
		replaced := false
		for i := range curVars {
			if strings.EqualFold(curVars[i].Name, name) {
				curVars[i] = nv
				replaced = true
				break
			}
		}
		if !replaced {
			curVars = append(curVars, nv)
		}
		varNameEntry.SetText("")
		varDefEntry.SetText("")
		varDefSensChk.SetChecked(false)
		delete(revealedActionVars, strings.ToLower(strings.TrimSpace(name)))
		refreshActionVars()
	})

	testArgKeyEntry := widget.NewSelectEntry([]string{
		"amount", "arg0", "count", "displayName", "item",
		"message", "platform", "rawInput", "reward", "targetUser", "user",
	})
	testArgKeyEntry.SetPlaceHolder("token (e.g. arg0)")
	testArgValEntry := widget.NewEntry()
	testArgValEntry.SetPlaceHolder("test value (e.g. @KarenChauDesigns)")
	testArgsBox := container.NewVBox()

	var refreshTestArgs func()
	refreshTestArgs = func() {
		if len(curTestArgs) == 0 {
			testArgsBox.Objects = []fyne.CanvasObject{
				widget.NewLabelWithStyle("No custom Test Run overrides yet (defaults: user=\"tester\", arg0=\"test\").", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}),
			}
			testArgsBox.Refresh()
			return
		}
		keys := slices.Sorted(maps.Keys(curTestArgs))
		rows := make([]fyne.CanvasObject, 0, len(keys))
		for _, k := range keys {
			argKey := k
			rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				delete(curTestArgs, argKey)
				refreshTestArgs()
			})
			lbl := widget.NewLabel(fmt.Sprintf("%%%s%% = %q", argKey, curTestArgs[argKey]))
			lbl.Wrapping = fyne.TextWrapWord
			rows = append(rows, container.NewBorder(nil, nil, nil, newPaddingBox(8, 0, 0, 0, container.NewVBox(rmBtn)), lbl))
		}
		testArgsBox.Objects = rows
		testArgsBox.Refresh()
	}
	refreshTestArgs()

	addTestArgBtn := widget.NewButtonWithIcon("Add Test Var", theme.ContentAddIcon(), func() {
		k := strings.TrimSpace(strings.Trim(strings.TrimSpace(testArgKeyEntry.Text), "%"))
		if k == "" {
			return
		}
		curTestArgs[k] = testArgValEntry.Text
		testArgKeyEntry.SetText("")
		testArgValEntry.SetText("")
		refreshTestArgs()
	})

	exportToDeckChk := widget.NewCheck("Export to Deck (PoundControl / Stream Deck)", nil)
	exportToDeckChk.SetChecked(cur.ExposeToDeck)
	exportToDeckHint := widget.NewLabel("Unchecked actions stay hidden as internal/library actions and won't appear in PoundControl or Stream Deck pickers.")
	exportToDeckHint.Wrapping = fyne.TextWrapWord

	deckEditor := newBotActionDefaultDeckEditor(v.window, cur.DeckVisual, v.botTemplateVars(cfg, &cur), v.onStatus)
	deckAcc := widget.NewAccordion(
		widget.NewAccordionItem("Deck Button Appearance (Optional)", deckEditor.CanvasObject()),
	)
	if deckEditor.HasCustom() {
		deckAcc.Open(0)
	}

	form := container.NewVScroll(container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Action Name", nameEntry),
			widget.NewFormItem("Group", groupWidget),
			widget.NewFormItem("Execution Queue", qSelect),
			widget.NewFormItem("Error Handling", stopOnErrorChk),
		),
		widget.NewSeparator(),
		exportToDeckChk,
		container.NewThemeOverride(exportToDeckHint, sharedSubtleTextTheme),
		deckAcc,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Per-Action Variables (reset to default on each run of this action)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		container.NewVBox(
			container.NewGridWithColumns(4, varNameEntry, varKindSel, varDefBox, addActionVarBtn),
			varDefSensChk,
		),
		actionVarsBox,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Test Run Variables (applied only when pressing Test Run)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		container.NewGridWithColumns(3, testArgKeyEntry, testArgValEntry, addTestArgBtn),
		testArgsBox,
	))
	form.SetMinSize(fyne.NewSize(380, 280))

	title := "New Bot Action"
	if editing {
		title = "Edit Bot Action"
	}
	showCompactBotConfirm(title, "Save", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		cur.Name = strings.TrimSpace(nameEntry.Text)
		if cur.Name == "" {
			cur.Name = "Untitled Action"
		}
		cur.Group = strings.TrimSpace(groupEntry.Text)
		if v.expandedActionGroups == nil {
			v.expandedActionGroups = make(map[string]bool)
		}
		v.expandedActionGroups[strings.ToLower(cur.Group)] = true
		if qID, ok := qLabelToID[qSelect.Selected]; ok {
			cur.QueueID = qID
		}
		cur.ExposeToDeck = exportToDeckChk.Checked
		cur.StopOnError = stopOnErrorChk.Checked
		deckEditor.ApplyTo(&cur)
		cur.Variables = curVars
		refactoredRefs := 0
		for _, rn := range pendingActionVarRenames {
			refactoredRefs += config.RefactorActionVariableUsages(&cur, rn.oldName, rn.newName, rn.newKind)
		}
		if len(curTestArgs) == 0 {
			cur.TestArgs = nil
		} else {
			cur.TestArgs = maps.Clone(curTestArgs)
		}
		if !editing {
			v.clearActionSearchQuiet()
			v.selectedActionID = cur.ID
			v.pendingScrollActionSidebar = true
		} else if v.actionsSearchEntry != nil && strings.TrimSpace(v.actionsSearchEntry.Text) != "" {
			nextActions := slices.Clone(v.currentConfig().Bot.Actions)
			if idx < len(nextActions) {
				nextActions[idx] = cur
			}
			hasNamed := len(actionGroupNames(nextActions)) > 0
			if !actionMatchesSearch(cur, hasNamed, v.actionsSearchEntry.Text) {
				v.clearActionSearchQuiet()
			}
			v.pendingScrollActionSidebar = true
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			if editing && idx < len(b.Actions) {
				b.Actions[idx] = cur
			} else {
				b.Actions = append(b.Actions, cur)
			}
		})
		if refactoredRefs > 0 {
			v.reportStatus(fmt.Sprintf("Saved action %q (updated %d per-action variable reference(s)).", cur.Name, refactoredRefs))
		}
	}, v.window, 620, 540)
}

