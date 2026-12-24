package ui

import (
	"context"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const logsIconLegendText = "Click any username to moderate"

func newFilterFieldLabel(text string) fyne.CanvasObject {
	lbl := canvas.NewText(text, colorSlateMuted)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = theme.TextSize()
	return container.NewCenter(container.NewPadded(lbl))
}

func newFixedFilterLabel(width float32, text string) fyne.CanvasObject {
	lbl := canvas.NewText(text, colorSlateMuted)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = theme.TextSize()
	return container.New(&fixedWidthLayout{width: width}, container.NewPadded(lbl))
}

func newBorderedControl(ctrl fyne.CanvasObject) fyne.CanvasObject {
	box := canvas.NewRectangle(colorInputWell)
	box.StrokeColor = colorInputBorder
	box.StrokeWidth = 1
	box.CornerRadius = 4
	return container.NewStack(box, ctrl)
}

func (v *LogsView) currentSummaryWidth() float32 {
	w := v.currentTableWidth() - 24
	if w < 200 {
		return 200
	}
	return w
}

func (v *LogsView) initSummaryTotalsBanner() {
	v.summaryTotalsLabel = widget.NewLabelWithStyle("", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	v.summaryTotalsItemsBox = container.New(&pillFlowLayout{getWidth: v.currentSummaryWidth, getScale: v.chatScaleFactor}, v.summaryTotalsLabel)
	totalsBg := canvas.NewRectangle(colorSlateSurface)
	totalsBorder := canvas.NewRectangle(colorSkyBlueDim)
	totalsBorder.SetMinSize(fyne.NewSize(1, 1))
	v.summaryTotalsContainer = container.NewStack(
		totalsBg,
		container.NewBorder(nil, totalsBorder, nil, nil, newPaddingBox(12, 5, 12, 5, v.summaryTotalsItemsBox)),
	)
	v.summaryTotalsContainer.Hide()
}

func (v *LogsView) placeSummaryBanner() {
	if v == nil || v.summaryTotalsContainer == nil {
		return
	}
	pos := v.effectiveSummaryPosition()
	syncSlot := func(slot *fyne.Container, wantVisible bool) {
		if slot == nil {
			return
		}
		if wantVisible {
			if len(slot.Objects) == 1 && slot.Objects[0] == v.summaryTotalsContainer {
				return
			}
			slot.Objects = []fyne.CanvasObject{v.summaryTotalsContainer}
			slot.Refresh()
		} else if len(slot.Objects) > 0 {
			slot.Objects = nil
			slot.Refresh()
		}
	}
	syncSlot(v.summaryTopSlot, pos == config.SummaryPositionTop)
	syncSlot(v.summaryBottomSlot, pos == config.SummaryPositionBottom)
}

func (v *LogsView) updateSummaryTotalsBanner(showSum bool, summary eventlog.QuerySummary) {
	if v.summaryTotalsLabel == nil {
		return
	}
	txt := formatSummaryTotals(summary)
	if showSum && txt != "" {
		v.summaryTotalsLabel.SetText(txt)
		if v.summaryTotalsItemsBox != nil {
			v.summaryTotalsItemsBox.Objects = v.buildSummaryTotalsObjects(summary)
			v.summaryTotalsItemsBox.Refresh()
		}
		if v.summaryTotalsContainer != nil {
			v.summaryTotalsContainer.Show()
			v.summaryTotalsContainer.Refresh()
		}
	} else {
		v.summaryTotalsLabel.SetText("")
		if v.summaryTotalsItemsBox != nil {
			v.summaryTotalsItemsBox.Objects = nil
			v.summaryTotalsItemsBox.Refresh()
		}
		if v.summaryTotalsContainer != nil {
			v.summaryTotalsContainer.Hide()
			v.summaryTotalsContainer.Refresh()
		}
	}
}

func (v *LogsView) updatePaginationControls(total, page, pageSize int) {
	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	if v.pageInfoLabel != nil {
		if totalPages > 0 {
			v.pageInfoLabel.SetText(fmt.Sprintf("Page %d of %d", page+1, totalPages))
			v.pageInfoLabel.Show()
		} else {
			v.pageInfoLabel.SetText("")
			v.pageInfoLabel.Hide()
		}
	}

	singlePage := page == 0 && total <= pageSize
	if v.prevPageBtn != nil {
		if singlePage {
			v.prevPageBtn.Hide()
		} else {
			v.prevPageBtn.Show()
			if page > 0 {
				v.prevPageBtn.Enable()
			} else {
				v.prevPageBtn.Disable()
			}
		}
	}
	if v.nextPageBtn != nil {
		if singlePage {
			v.nextPageBtn.Hide()
		} else {
			v.nextPageBtn.Show()
			if (page+1)*pageSize < total {
				v.nextPageBtn.Enable()
			} else {
				v.nextPageBtn.Disable()
			}
		}
	}
}

func pluralUnit(count int, singular, plural string) string {
	if count == 1 {
		return singular
	}
	return plural
}

func pluralFloatUnit(count float64, singular, plural string) string {
	if count == 1 {
		return singular
	}
	return plural
}

func (v *LogsView) buildSummaryTotalsObjects(s eventlog.QuerySummary) []fyne.CanvasObject {
	var items []string
	if s.TotalBits > 0 {
		items = append(items, fmt.Sprintf("%.0f %s", s.TotalBits, pluralFloatUnit(s.TotalBits, "Bit", "Bits")))
	}
	if s.TotalDiamonds > 0 {
		items = append(items, fmt.Sprintf("%.0f %s", s.TotalDiamonds, pluralFloatUnit(s.TotalDiamonds, "Diamond", "Diamonds")))
	}
	if s.TotalJewels > 0 {
		items = append(items, fmt.Sprintf("%.0f %s", s.TotalJewels, pluralFloatUnit(s.TotalJewels, "Jewel", "Jewels")))
	}
	if len(s.SuperChatByCurr) > 0 {
		currs := make([]string, 0, len(s.SuperChatByCurr))
		for curr := range s.SuperChatByCurr {
			currs = append(currs, curr)
		}
		slices.Sort(currs)
		for _, curr := range currs {
			amt := s.SuperChatByCurr[curr]
			if amt > 0 {
				items = append(items, fmt.Sprintf("%.0f %s", amt, curr))
			}
		}
	}
	if s.TotalSubs > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalSubs, pluralUnit(s.TotalSubs, "Sub", "Subs")))
	}
	if s.TotalGiftSubs > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalGiftSubs, pluralUnit(s.TotalGiftSubs, "Gift Sub", "Gift Subs")))
	}
	if s.TotalKicks > 0 {
		items = append(items, fmt.Sprintf("%.0f %s", s.TotalKicks, pluralFloatUnit(s.TotalKicks, "Kick", "Kicks")))
	}
	if s.TotalFollows > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalFollows, pluralUnit(s.TotalFollows, "Follow", "Follows")))
	}
	if s.TotalRaids > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalRaids, pluralUnit(s.TotalRaids, "Raid", "Raids")))
	}
	if s.TotalRedemptions > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalRedemptions, pluralUnit(s.TotalRedemptions, "Redemption", "Redemptions")))
	}
	if len(items) == 0 {
		return nil
	}

	selSession := v.selectedSessionID
	scale := v.chatScaleFactor()
	padS := chatPaddingScale(scale)
	var objs []fyne.CanvasObject
	switch {
	case v.zeroChrome && v.dashboardMode:
		scopeTitle := "Session Totals:"
		if selSession == sessionIDAll {
			scopeTitle = "All Sessions:"
		}
		scopeLbl := canvas.NewText(scopeTitle, colorSlateMuted)
		scopeLbl.TextSize = 12.5 * scale
		scopeLbl.TextStyle = fyne.TextStyle{Bold: true}
		objs = append(objs, container.NewCenter(newPaddingBox(0, 0, 2*padS, 0, scopeLbl)))
	case v.zeroChrome:
		objs = append(objs, container.NewCenter(NewScaledBadgePill("LIVE", badgeEmerald, scale)))
		scopeTitle := "This Session:"
		if selSession == sessionIDAll {
			scopeTitle = "All Sessions:"
		}
		scopeLbl := canvas.NewText(scopeTitle, colorSlateMuted)
		scopeLbl.TextSize = 12.5 * scale
		scopeLbl.TextStyle = fyne.TextStyle{Bold: true}
		objs = append(objs, container.NewCenter(newPaddingBox(2*padS, 0, 2*padS, 0, scopeLbl)))
	default:
		matchLbl := canvas.NewText("Matching Totals:", colorSlateMuted)
		matchLbl.TextSize = 12.5 * scale
		matchLbl.TextStyle = fyne.TextStyle{Bold: true}
		objs = append(objs, container.NewCenter(newPaddingBox(0, 0, 2*padS, 0, matchLbl)))
	}
	for _, text := range items {
		objs = append(objs, container.NewCenter(NewScaledBadgePill(text, badgeSlate, scale)))
	}
	return objs
}

func formatSummaryTotals(s eventlog.QuerySummary) string {
	var parts []string
	if s.TotalBits > 0 {
		parts = append(parts, fmt.Sprintf("%.0f %s", s.TotalBits, pluralFloatUnit(s.TotalBits, "Bit", "Bits")))
	}
	if s.TotalDiamonds > 0 {
		parts = append(parts, fmt.Sprintf("%.0f %s", s.TotalDiamonds, pluralFloatUnit(s.TotalDiamonds, "Diamond", "Diamonds")))
	}
	if s.TotalJewels > 0 {
		parts = append(parts, fmt.Sprintf("%.0f %s", s.TotalJewels, pluralFloatUnit(s.TotalJewels, "Jewel", "Jewels")))
	}
	if len(s.SuperChatByCurr) > 0 {
		currs := make([]string, 0, len(s.SuperChatByCurr))
		for curr := range s.SuperChatByCurr {
			currs = append(currs, curr)
		}
		slices.Sort(currs)
		for _, curr := range currs {
			amt := s.SuperChatByCurr[curr]
			if amt > 0 {
				parts = append(parts, fmt.Sprintf("%.0f %s", amt, curr))
			}
		}
	}
	if s.TotalSubs > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalSubs, pluralUnit(s.TotalSubs, "Sub", "Subs")))
	}
	if s.TotalGiftSubs > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalGiftSubs, pluralUnit(s.TotalGiftSubs, "Gift Sub", "Gift Subs")))
	}
	if s.TotalKicks > 0 {
		parts = append(parts, fmt.Sprintf("%.0f %s", s.TotalKicks, pluralFloatUnit(s.TotalKicks, "Kick", "Kicks")))
	}
	if s.TotalFollows > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalFollows, pluralUnit(s.TotalFollows, "Follow", "Follows")))
	}
	if s.TotalRaids > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalRaids, pluralUnit(s.TotalRaids, "Raid", "Raids")))
	}
	if s.TotalRedemptions > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalRedemptions, pluralUnit(s.TotalRedemptions, "Redemption", "Redemptions")))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "   •   ")
}

func (v *LogsView) buildFilterDrawer() (fyne.CanvasObject, *fyne.Container) {
	v.liveTailCheck = widget.NewCheck("Follow New Events", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.liveTail = checked
			if checked {
				v.currentPage = 0
				v.refreshQueryUI()
			}
		})
	})
	v.liveTailCheck.SetChecked(true)

	v.hideBotsCheck = widget.NewCheck("Hide Bots", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.hideBots = checked
			v.currentPage = 0
			v.refreshQueryUI()
		})
	})
	v.hideBotsCheck.SetChecked(v.hideBots)

	v.showSummaryCheck = widget.NewCheck("Show Summary", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.showSummary = checked
			v.renderEntriesUI()
		})
	})
	v.showSummaryCheck.SetChecked(v.showSummary)

	v.showSTTCheck = widget.NewCheck("Show STT", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.showSTT = checked
			v.currentPage = 0
			v.refreshQueryUI()
		})
	})
	v.showSTTCheck.SetChecked(v.showSTT)

	presets := []string{
		datePresetAllTime,
		datePresetToday,
		datePresetLast24h,
		datePresetLast7d,
		datePresetLast30d,
		datePresetCustom,
	}
	v.datePresetSel = widget.NewSelect(presets, func(selected string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			now := time.Now()
			switch selected {
			case datePresetAllTime:
				v.setDateRange(nil, nil)
			case datePresetToday:
				start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
				end := time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 59, int(time.Second-time.Nanosecond), now.Location())
				v.setDateRange(&start, &end)
			case datePresetLast24h:
				start := now.Add(-24 * time.Hour)
				v.setDateRange(&start, nil)
			case datePresetLast7d:
				start := now.AddDate(0, 0, -7)
				v.setDateRange(&start, nil)
			case datePresetLast30d:
				start := now.AddDate(0, 0, -30)
				v.setDateRange(&start, nil)
			}
			v.currentPage = 0
			v.refreshQueryUI()
		})
	})
	v.datePresetSel.SetSelected(datePresetAllTime)

	v.fromDateBtn = widget.NewButtonWithIcon("From: Any", theme.CalendarIcon(), func() {
		v.showDatePickerDialog("Select Start Date (From)", v.fromDate, false, func(chosen *time.Time) {
			v.bus.RunUI(func() {
				v.initializing = true
				v.datePresetSel.SetSelected(datePresetCustom)
				v.initializing = false
				v.setDateRange(chosen, v.toDate)
				v.currentPage = 0
				v.refreshQueryUI()
			})
		})
	})

	v.toDateBtn = widget.NewButtonWithIcon("To: Any", theme.CalendarIcon(), func() {
		v.showDatePickerDialog("Select End Date (To)", v.toDate, true, func(chosen *time.Time) {
			v.bus.RunUI(func() {
				v.initializing = true
				v.datePresetSel.SetSelected(datePresetCustom)
				v.initializing = false
				v.setDateRange(v.fromDate, chosen)
				v.currentPage = 0
				v.refreshQueryUI()
			})
		})
	})

	v.sessionMap = map[string]int64{
		sessionOptionAll:    sessionIDAll,
		sessionOptionLatest: sessionIDLatest,
		sessionOptionMulti:  sessionIDMulti,
	}
	v.sessionSel = widget.NewSelect([]string{sessionOptionAll, sessionOptionLatest, sessionOptionMulti}, func(selected string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			sid := v.sessionMap[selected]
			if sid == sessionIDMulti {
				v.showMultiSessionDialog()
				return
			}
			v.selectedSessionID = sid
			v.selectedSessionIDs = nil
			v.currentPage = 0
			if v.multiSessionBtn != nil {
				v.multiSessionBtn.SetText("Multi")
			}
			v.refreshQueryUI()
		})
	})
	v.sessionSel.SetSelected(sessionOptionAll)

	v.multiSessionBtn = widget.NewButton("Multi", func() {
		v.showMultiSessionDialog()
	})
	v.multiSessionBtn.Importance = widget.MediumImportance

	v.platformSel = widget.NewSelect([]string{platformOptionAll, "Twitch", "YouTube", "TikTok", "Kick"}, func(selected string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.selectedPlatform = normalizePlatformOption(selected)
			v.currentPage = 0
			v.refreshQueryUI()
		})
	})
	v.platformSel.SetSelected(platformOptionAll)

	v.eventTypeSel = widget.NewSelect([]string{
		eventTypeAll,
		eventTypeChatOnly,
		eventTypeAlertsOnly,
		eventTypeFollows,
		eventTypeSubs,
		eventTypeCheers,
		eventTypeRaids,
		eventTypeRedemptions,
		eventTypeModeration,
		eventTypeSTT,
	}, func(_ string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.currentPage = 0
			v.refreshQueryUI()
		})
	})
	v.eventTypeSel.SetSelected(eventTypeAll)

	v.outcomeSel = widget.NewSelect([]string{
		outcomeLabelAll,
		outcomeLabelSpoken,
		outcomeLabelPassed,
		outcomeLabelDroppedQ,
		outcomeLabelFiltered,
		outcomeLabelMod,
	}, func(_ string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.currentPage = 0
			v.refreshQueryUI()
		})
	})
	v.outcomeSel.SetSelected(outcomeLabelAll)

	v.userSearchEntry = NewScrollPassEntry()
	v.userSearchEntry.SetPlaceHolder("Username or user ID...")
	v.userSearchEntry.OnChanged = func(_ string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.currentPage = 0
			v.scheduleSearch()
		})
	}

	v.textSearchEntry = NewScrollPassEntry()
	v.textSearchEntry.SetPlaceHolder("Search message or spoken text...")
	v.textSearchEntry.OnChanged = func(_ string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.currentPage = 0
			v.scheduleSearch()
		})
	}

	clearAllBtn := widget.NewButtonWithIcon("Clear All", theme.ContentClearIcon(), func() {
		v.ResetFilters()
	})
	clearAllBtn.Importance = widget.MediumImportance

	refreshBtn := widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), func() {
		v.bus.RunUI(func() {
			v.refreshSessionDropdown()
			v.refreshQueryUI()
		})
	})
	refreshBtn.Importance = widget.HighImportance

	sessionControls := container.NewBorder(nil, nil, nil, newPaddingBox(8, 0, 0, 0, newBorderedControl(v.multiSessionBtn)), newBorderedControl(v.sessionSel))

	searchFields := container.NewGridWithColumns(2,
		newPaddingBox(0, 0, 8, 0, container.NewBorder(nil, nil, newFixedFilterLabel(76, "User / ID:"), nil, v.userSearchEntry)),
		container.NewBorder(nil, nil, newFixedFilterLabel(74, "Message:"), nil, v.textSearchEntry),
	)
	row1 := container.NewBorder(
		nil,
		nil,
		nil,
		newPaddingBox(8, 0, 0, 0, container.NewHBox(clearAllBtn, newPaddingBox(6, 0, 0, 0, refreshBtn))),
		searchFields,
	)

	row2 := container.NewGridWithColumns(4,
		newPaddingBox(0, 0, 10, 0, container.NewBorder(nil, nil, newFixedFilterLabel(72, "Session:"), nil, sessionControls)),
		newPaddingBox(0, 0, 10, 0, container.NewBorder(nil, nil, newFixedFilterLabel(76, "Platform:"), nil, newBorderedControl(v.platformSel))),
		newPaddingBox(0, 0, 10, 0, container.NewBorder(nil, nil, newFixedFilterLabel(92, "Event Type:"), nil, newBorderedControl(v.eventTypeSel))),
		container.NewBorder(nil, nil, newFixedFilterLabel(90, "TTS Status:"), nil, newBorderedControl(v.outcomeSel)),
	)

	dateControls := container.NewHBox(
		newFixedFilterLabel(52, "Date:"),
		newBorderedControl(v.datePresetSel),
		newPaddingBox(6, 0, 0, 0, newBorderedControl(v.fromDateBtn)),
		newPaddingBox(6, 0, 0, 0, newBorderedControl(v.toDateBtn)),
	)

	row3 := container.NewBorder(
		nil,
		nil,
		container.NewHBox(v.hideBotsCheck, v.showSummaryCheck, v.showSTTCheck, v.liveTailCheck, newPaddingBox(18, 0, 0, 0, dateControls)),
		nil,
	)

	return NewRowCard(row1), container.NewStack(NewSubgroupBox(container.NewVBox(
		row2,
		newPaddingBox(0, 4, 0, 0, row3),
	)))
}

func (v *LogsView) refreshSessionDropdown() {
	if v.sessionSel == nil {
		return
	}
	var sessions []eventlog.StreamSession
	if v.session != nil && v.session.EventLogger() != nil {
		sList, err := v.session.EventLogger().ListSessions(context.Background(), 25)
		if err == nil {
			sessions = sList
		}
	}

	options := []string{sessionOptionAll, sessionOptionLatest, sessionOptionMulti}
	newMap := map[string]int64{
		sessionOptionAll:    sessionIDAll,
		sessionOptionLatest: sessionIDLatest,
		sessionOptionMulti:  sessionIDMulti,
	}

	activeSID := int64(0)
	if v.session != nil {
		activeSID = v.session.ActiveSessionID()
	}

	latestSID := activeSID
	if latestSID <= 0 && len(sessions) > 0 {
		latestSID = sessions[0].ID
	}
	v.latestSessionID = latestSID
	multiCount := len(v.selectedSessionIDs)

	for _, s := range sessions {
		durStr := ""
		endStr := "LIVE"
		if !s.EndedAt.IsZero() {
			endStr = s.EndedAt.Local().Format("15:04")
			dur := s.EndedAt.Sub(s.StartedAt).Round(time.Minute)
			durStr = fmt.Sprintf(" (%s)", dur)
		} else if s.ID == activeSID {
			endStr = "LIVE NOW"
		}
		platStr := strings.Join(s.Platforms, "/")
		if platStr == "" {
			platStr = "Stream"
		}
		label := fmt.Sprintf("#%d: %s %s–%s%s", s.ID, platStr, s.StartedAt.Local().Format("01/02 15:04"), endStr, durStr)
		if s.ID == activeSID {
			label = "• " + label
		}
		options = append(options, label)
		newMap[label] = s.ID
	}

	v.sessionMap = newMap
	v.sessionSel.Options = options
	selectedLabel := sessionOptionAll
	if multiCount > 0 {
		selectedLabel = sessionOptionMulti
	} else {
		for lbl, id := range v.sessionMap {
			if id == v.selectedSessionID {
				selectedLabel = lbl
				break
			}
		}
	}
	prevInit := v.initializing
	v.initializing = true
	v.sessionSel.SetSelected(selectedLabel)
	v.initializing = prevInit
	v.sessionSel.Refresh()
}

// SetSelectedSessions configures the search filter to match one or more specific session IDs.
func (v *LogsView) SetSelectedSessions(ids []int64) {
	v.bus.RunUI(func() {
		var clean []int64
		for _, id := range ids {
			if id > 0 && !slices.Contains(clean, id) {
				clean = append(clean, id)
			}
		}
		switch len(clean) {
		case 0:
			v.selectedSessionIDs = nil
			v.selectedSessionID = sessionIDAll
		case 1:
			v.selectedSessionIDs = nil
			v.selectedSessionID = clean[0]
		default:
			v.selectedSessionIDs = clean
			v.selectedSessionID = sessionIDMulti
		}
		v.currentPage = 0

		if v.multiSessionBtn != nil {
			if len(clean) > 1 {
				v.multiSessionBtn.SetText(fmt.Sprintf("Multi (%d)", len(clean)))
			} else {
				v.multiSessionBtn.SetText("Multi")
			}
		}
		v.refreshSessionDropdown()
		v.refreshQueryUI()
	})
}

func (v *LogsView) showMultiSessionDialog() {
	if v.window == nil {
		return
	}
	var sessions []eventlog.StreamSession
	if v.session != nil && v.session.EventLogger() != nil {
		if sList, err := v.session.EventLogger().ListSessions(context.Background(), 50); err == nil {
			sessions = sList
		}
	}

	activeSID := int64(0)
	if v.session != nil {
		activeSID = v.session.ActiveSessionID()
	}

	optLabels := make([]string, 0, len(sessions))
	labelToID := make(map[string]int64, len(sessions))
	var preSelected []string

	currentMulti := slices.Clone(v.selectedSessionIDs)
	currentSingle := v.selectedSessionID

	for _, s := range sessions {
		endStr := "LIVE"
		durStr := ""
		if !s.EndedAt.IsZero() {
			endStr = s.EndedAt.Local().Format("15:04")
			dur := s.EndedAt.Sub(s.StartedAt).Round(time.Minute)
			durStr = fmt.Sprintf(" (%s)", dur)
		} else if s.ID == activeSID {
			endStr = "LIVE NOW"
		}
		platStr := strings.Join(s.Platforms, "/")
		if platStr == "" {
			platStr = "Stream"
		}
		label := fmt.Sprintf("#%d: %s %s–%s%s", s.ID, platStr, s.StartedAt.Local().Format("01/02 15:04"), endStr, durStr)
		if s.ID == activeSID {
			label = "• " + label
		}
		optLabels = append(optLabels, label)
		labelToID[label] = s.ID
		if slices.Contains(currentMulti, s.ID) || (len(currentMulti) == 0 && currentSingle == s.ID) {
			preSelected = append(preSelected, label)
		}
	}

	checkGroup := widget.NewCheckGroup(optLabels, nil)
	checkGroup.SetSelected(preSelected)

	selectAllBtn := widget.NewButton("Select All", func() {
		checkGroup.SetSelected(optLabels)
	})
	clearBtn := widget.NewButton("Clear", func() {
		checkGroup.SetSelected(nil)
	})

	scrollBox := container.NewVScroll(checkGroup)
	scrollBox.SetMinSize(fyne.NewSize(420, 260))

	content := container.NewBorder(
		container.NewHBox(widget.NewLabel("Choose one or more stream sessions:"), selectAllBtn, clearBtn),
		nil,
		nil,
		nil,
		scrollBox,
	)

	dialog.ShowCustomConfirm("Select Stream Sessions", "Apply", "Cancel", content, func(ok bool) {
		if !ok {
			v.refreshSessionDropdown()
			return
		}
		var chosen []int64
		for _, lbl := range checkGroup.Selected {
			if id, exists := labelToID[lbl]; exists && id > 0 {
				chosen = append(chosen, id)
			}
		}
		v.SetSelectedSessions(chosen)
	}, v.window)
}

func (v *LogsView) resolveSessionID(selectedID int64) int64 {
	if selectedID != sessionIDLatest {
		return selectedID
	}
	if v.session != nil {
		if active := v.session.ActiveSessionID(); active > 0 {
			return active
		}
	}
	if v.latestSessionID > 0 {
		return v.latestSessionID
	}
	if v.session != nil && v.session.EventLogger() != nil {
		if sList, err := v.session.EventLogger().ListSessions(context.Background(), 1); err == nil && len(sList) > 0 {
			v.latestSessionID = sList[0].ID
			return sList[0].ID
		}
	}
	return 0
}

func (v *LogsView) buildPaginationBar() *fyne.Container {
	v.filterToggleBtn = widget.NewButton("> Filters", func() {
		v.filtersExpanded = !v.filtersExpanded
		if v.filtersExpanded {
			v.filterToggleBtn.SetText("v Filters")
			if v.filterDrawer != nil {
				v.filterDrawer.Show()
			}
		} else {
			v.filterToggleBtn.SetText("> Filters")
			if v.filterDrawer != nil {
				v.filterDrawer.Hide()
			}
		}
	})

	v.summaryLabel = widget.NewLabelWithStyle("0 matching events", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.hoverInfoLabel = v.newHoverCellLabel(logsIconLegendText, "", fyne.TextStyle{})
	v.hoverInfoLabel.Alignment = fyne.TextAlignCenter
	v.hoverInfoLabel.textColor = color.NRGBA{R: 0xDD, G: 0xE7, B: 0xF2, A: 0xFF}
	v.hoverInfoLabel.textSize = 13.5
	v.hoverInfoLabel.innerPad = chatBaseInnerPadding()

	v.pageSizeSel = widget.NewSelect(logsPageSizeOptions, func(selected string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			v.pageSize = parseLogsPageSize(selected)
			v.currentPage = 0
			v.scrolledFromTop = false
			v.pendingScrollToLive = true
			v.scrollToLiveEdge()
			v.refreshQueryUI()
		})
	})
	prevInit := v.initializing
	v.initializing = true
	v.pageSizeSel.SetSelected(formatLogsPageSize(v.effectivePageSize()))
	v.initializing = prevInit
	pageSizeCtrl := newBorderedControl(container.NewStack(NewGap(120, 1), v.pageSizeSel))

	v.pageInfoLabel = widget.NewLabelWithStyle("", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	v.pageInfoLabel.Hide()

	v.prevPageBtn = widget.NewButtonWithIcon("Prev", theme.NavigateBackIcon(), func() {
		v.bus.RunUI(func() {
			if v.currentPage > 0 {
				v.currentPage--
			}
			v.scrolledFromTop = false
			v.pendingScrollToLive = true
			v.scrollToLiveEdge()
			v.refreshQueryUI()
		})
	})
	v.prevPageBtn.Disable()

	v.nextPageBtn = widget.NewButtonWithIcon("Next", theme.NavigateNextIcon(), func() {
		v.bus.RunUI(func() {
			v.currentPage++
			v.liveTail = false
			v.scrolledFromTop = false
			v.pendingScrollToLive = true
			if v.liveTailCheck != nil {
				v.liveTailCheck.SetChecked(false)
			}
			v.scrollToLiveEdge()
			v.refreshQueryUI()
		})
	})
	v.nextPageBtn.Disable()

	leftBox := container.NewHBox(v.filterToggleBtn, widget.NewSeparator(), v.summaryLabel)
	navBox := container.NewHBox(pageSizeCtrl, widget.NewSeparator(), v.prevPageBtn, v.pageInfoLabel, v.nextPageBtn)
	return container.NewBorder(nil, widget.NewSeparator(), leftBox, navBox, v.hoverInfoLabel)
}

func (v *LogsView) buildTableHeader() fyne.CanvasObject {
	headerBg := canvas.NewRectangle(colorSlateSurface)
	bottomBorder := NewDivider(1)

	colHdr := func(title string, align fyne.TextAlign) *widget.Label {
		lbl := widget.NewLabelWithStyle(title, align, fyne.TextStyle{Bold: true})
		lbl.Truncation = fyne.TextTruncateEllipsis
		return lbl
	}

	v.headerLayout = &logTableLayout{
		getWidth: v.currentTableWidth,
		getScale: v.chatScaleFactor,
		getOpts:  v.effectiveColumnOpts,
		isHeader: true,
	}
	cols := container.New(v.headerLayout,
		colHdr("Time", fyne.TextAlignLeading),
		colHdr("Service", fyne.TextAlignCenter),
		colHdr("User", fyne.TextAlignLeading),
		colHdr("Message", fyne.TextAlignLeading),
		colHdr("TTS Status", fyne.TextAlignCenter),
	)
	v.headerRowCols = cols
	v.tableHeaderThemeOverride = container.NewThemeOverride(cols, NewScaledChatTheme(min(v.chatScaleFactor(), 1.0)))

	return container.NewStack(
		headerBg,
		container.NewBorder(nil, bottomBorder, nil, nil, v.tableHeaderThemeOverride),
	)
}

// ResetFilters clears all active search filters and restores Live Tail mode.
func (v *LogsView) ResetFilters() {
	v.bus.RunUI(func() {
		v.initializing = true
		v.selectedSessionID = sessionIDAll
		v.selectedSessionIDs = nil
		if v.sessionSel != nil {
			v.sessionSel.SetSelected(sessionOptionAll)
		}
		if v.multiSessionBtn != nil {
			v.multiSessionBtn.SetText("Multi")
		}
		v.setDateRange(nil, nil)
		if v.datePresetSel != nil {
			v.datePresetSel.SetSelected(datePresetAllTime)
		}
		if v.platformSel != nil {
			v.platformSel.SetSelected(platformOptionAll)
		}
		if v.eventTypeSel != nil {
			v.eventTypeSel.SetSelected(eventTypeAll)
		}
		if v.outcomeSel != nil {
			v.outcomeSel.SetSelected(outcomeLabelAll)
		}
		if v.userSearchEntry != nil {
			v.userSearchEntry.SetText("")
		}
		if v.textSearchEntry != nil {
			v.textSearchEntry.SetText("")
		}
		if v.liveTailCheck != nil {
			v.liveTailCheck.SetChecked(true)
		}
		if v.hideBotsCheck != nil {
			v.hideBotsCheck.SetChecked(true)
		}
		if v.showSummaryCheck != nil {
			v.showSummaryCheck.SetChecked(true)
		}
		if v.showSTTCheck != nil {
			v.showSTTCheck.SetChecked(false)
		}
		v.activePreset = nil
		v.selectedPlatform = ""
		v.liveTail = true
		v.hideBots = true
		v.showSummary = true
		v.showSTT = false
		v.currentPage = 0
		v.initializing = false

		v.refreshQueryUI()
	})
}

func normalizePlatformOption(opt string) string {
	clean := strings.ToLower(strings.TrimSpace(opt))
	switch clean {
	case "", "all", strings.ToLower(platformOptionAll):
		return ""
	default:
		return clean
	}
}

func (v *LogsView) setDateRange(from, to *time.Time) {
	v.fromDate = from
	v.toDate = to

	if v.fromDateBtn != nil {
		if from == nil || from.IsZero() {
			v.fromDateBtn.SetText("From: Any")
		} else {
			v.fromDateBtn.SetText("From: " + from.Format("2006-01-02 15:04:05"))
		}
	}
	if v.toDateBtn != nil {
		if to == nil || to.IsZero() {
			v.toDateBtn.SetText("To: Any")
		} else {
			v.toDateBtn.SetText("To: " + to.Format("2006-01-02 15:04:05"))
		}
	}
}

func (v *LogsView) currentFilter() eventlog.QueryFilter {
	from := v.fromDate
	to := v.toDate
	page := v.currentPage
	hideBots := v.hideBots
	showSTT := v.showSTT
	selectedSession := v.selectedSessionID
	multiSessions := slices.Clone(v.selectedSessionIDs)
	plat := v.selectedPlatform
	var presetCopy *config.LiveLogPreset
	if v.activePreset != nil {
		cp := *v.activePreset
		presetCopy = &cp
	}

	sessionID := int64(0)
	if len(multiSessions) == 0 {
		sessionID = v.resolveSessionID(selectedSession)
	}

	limit := v.effectivePageSize()

	if presetCopy != nil {
		var excludedUsers []string
		if presetCopy.HideBots {
			var cfg *config.Config
			if v.session != nil {
				cfg = v.session.ConfigSnapshot()
			}
			excludedUsers = v.excludedBotUsers(cfg)
		}
		f := eventlog.FilterFromPreset(*presetCopy, sessionID, excludedUsers, limit)
		if len(multiSessions) > 0 {
			f.SessionID = 0
			f.SessionIDs = multiSessions
		}
		f.From = from
		f.To = to
		f.Offset = page * limit
		f.SkipSummary = page > 0
		return f
	}

	if v.platformSel != nil {
		plat = normalizePlatformOption(v.platformSel.Selected)
	}

	kindFilter := ""
	if v.eventTypeSel != nil {
		switch v.eventTypeSel.Selected {
		case eventTypeChatOnly:
			kindFilter = "chat"
		case eventTypeAlertsOnly:
			kindFilter = "alerts"
		case eventTypeFollows:
			kindFilter = "follow"
		case eventTypeSubs:
			kindFilter = "sub"
		case eventTypeCheers:
			kindFilter = "cheer"
		case eventTypeRaids:
			kindFilter = "raid"
		case eventTypeRedemptions:
			kindFilter = "redemption"
		case eventTypeModeration:
			kindFilter = "moderation"
		case eventTypeSTT:
			kindFilter = "stt"
		}
	}

	mode := eventlog.FilterOutcomeAll
	if v.outcomeSel != nil {
		switch v.outcomeSel.Selected {
		case outcomeLabelSpoken:
			mode = eventlog.FilterOutcomeSpokenOnly
		case outcomeLabelPassed:
			mode = eventlog.FilterOutcomePassedFilters
		case outcomeLabelDroppedQ:
			mode = eventlog.FilterOutcomeDroppedQueue
		case outcomeLabelFiltered:
			mode = eventlog.FilterOutcomeFilteredOut
		case outcomeLabelMod:
			mode = eventlog.FilterOutcomeModeration
		}
	}

	userQ := ""
	if v.userSearchEntry != nil {
		userQ = strings.TrimSpace(v.userSearchEntry.GetText())
	}
	textQ := ""
	if v.textSearchEntry != nil {
		textQ = strings.TrimSpace(v.textSearchEntry.GetText())
	}

	var excludedUsers []string
	if hideBots {
		var cfg *config.Config
		if v.session != nil {
			cfg = v.session.Config()
		}
		excludedUsers = v.excludedBotUsers(cfg)
	}

	return eventlog.QueryFilter{
		SessionID:     sessionID,
		SessionIDs:    multiSessions,
		From:          from,
		To:            to,
		Platform:      plat,
		KindFilter:    kindFilter,
		UserQuery:     userQ,
		TextQuery:     textQ,
		OutcomeMode:   mode,
		HideBots:      hideBots,
		ShowSTT:       showSTT,
		ExcludedUsers: excludedUsers,
		Limit:         limit,
		Offset:        page * limit,
		SkipSummary:   page > 0,
	}
}

// showDatePickerDialog opens an interactive Calendar Date Picker modal with month/year navigation,
// a 7-column day grid, direct YYYY-MM-DD input, and Today / Clear buttons.
func (v *LogsView) showDatePickerDialog(title string, initial *time.Time, endOfDay bool, onSelect func(*time.Time)) {
	if v.window == nil {
		return
	}
	now := time.Now()
	viewDate := now
	if initial != nil && !initial.IsZero() {
		viewDate = initial.Local()
	}

	dateEntry := widget.NewEntry()
	dateEntry.SetPlaceHolder("YYYY-MM-DD")
	if initial != nil && !initial.IsZero() {
		dateEntry.SetText(initial.Local().Format("2006-01-02"))
	}

	timeEntry := widget.NewEntry()
	timeEntry.SetPlaceHolder("HH:MM:SS")
	switch {
	case initial != nil && !initial.IsZero():
		timeEntry.SetText(initial.Local().Format("15:04:05"))
	case endOfDay:
		timeEntry.SetText("23:59:59")
	default:
		timeEntry.SetText("00:00:00")
	}

	monthLabel := widget.NewLabelWithStyle("", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	gridBox := container.NewGridWithColumns(7)

	var renderCalendar func()
	renderCalendar = func() {
		monthLabel.SetText(viewDate.Format("January 2006"))
		gridBox.Objects = nil

		for _, wd := range []string{"Su", "Mo", "Tu", "We", "Th", "Fr", "Sa"} {
			gridBox.Add(widget.NewLabelWithStyle(wd, fyne.TextAlignCenter, fyne.TextStyle{Bold: true}))
		}

		firstOfMonth := time.Date(viewDate.Year(), viewDate.Month(), 1, 0, 0, 0, 0, now.Location())
		startWeekday := int(firstOfMonth.Weekday())
		daysInMonth := time.Date(viewDate.Year(), viewDate.Month()+1, 0, 0, 0, 0, 0, now.Location()).Day()

		for range startWeekday {
			gridBox.Add(widget.NewLabel(""))
		}

		selectedStr := strings.TrimSpace(dateEntry.Text)
		for day := 1; day <= daysInMonth; day++ {
			d := day
			dayDate := time.Date(viewDate.Year(), viewDate.Month(), d, 0, 0, 0, 0, now.Location())
			dayStr := dayDate.Format("2006-01-02")
			btn := widget.NewButton(strconv.Itoa(d), func() {
				dateEntry.SetText(dayStr)
				renderCalendar()
			})
			if dayStr == selectedStr {
				btn.Importance = widget.HighImportance
			}
			gridBox.Add(btn)
		}
		gridBox.Refresh()
	}

	prevMonthBtn := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
		viewDate = viewDate.AddDate(0, -1, 0)
		renderCalendar()
	})
	nextMonthBtn := widget.NewButtonWithIcon("", theme.NavigateNextIcon(), func() {
		viewDate = viewDate.AddDate(0, 1, 0)
		renderCalendar()
	})

	todayBtn := widget.NewButton("Today", func() {
		viewDate = time.Now()
		dateEntry.SetText(viewDate.Format("2006-01-02"))
		renderCalendar()
	})
	nowBtn := widget.NewButton("Now", func() {
		viewDate = time.Now()
		dateEntry.SetText(viewDate.Format("2006-01-02"))
		timeEntry.SetText(viewDate.Format("15:04:05"))
		renderCalendar()
	})
	clearBtn := widget.NewButton("Clear (Any)", func() {
		dateEntry.SetText("")
		timeEntry.SetText("")
		renderCalendar()
	})

	renderCalendar()

	navRow := container.NewBorder(nil, nil, prevMonthBtn, nextMonthBtn, monthLabel)
	entryRow := container.NewBorder(nil, nil, widget.NewLabel("Date (YYYY-MM-DD):"), container.NewHBox(todayBtn, nowBtn, clearBtn), dateEntry)
	timeRow := container.NewBorder(nil, nil, widget.NewLabel("Time (HH:MM:SS):"), nil, timeEntry)

	content := container.NewVBox(
		navRow,
		gridBox,
		widget.NewSeparator(),
		entryRow,
		timeRow,
	)

	dialog.ShowCustomConfirm(title, "Apply", "Cancel", content, func(ok bool) {
		if !ok {
			return
		}
		dTxt := strings.TrimSpace(dateEntry.Text)
		if dTxt == "" {
			onSelect(nil)
			return
		}
		tTxt := strings.TrimSpace(timeEntry.Text)
		if tTxt == "" {
			if endOfDay {
				tTxt = "23:59:59"
			} else {
				tTxt = "00:00:00"
			}
		}

		combined := dTxt + " " + tTxt
		parsed, err := time.ParseInLocation("2006-01-02 15:04:05", combined, now.Location())
		if err != nil {
			parsed, err = time.ParseInLocation("2006-01-02 15:04", combined, now.Location())
			if err != nil {
				parsed, err = time.ParseInLocation("2006-01-02", dTxt, now.Location())
				if err != nil {
					v.setStatus("Warning: Invalid date/time format. Use YYYY-MM-DD and HH:MM:SS.")
					return
				}
				if endOfDay {
					parsed = time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 23, 59, 59, 0, now.Location())
				}
			}
		}
		onSelect(&parsed)
	}, v.window)
}
