package ui

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const (
	settingsSearchMaxResults       = 12
	settingsSearchRowHeight        = float32(48)
	settingsSearchHighlightDefault = 1600 * time.Millisecond
)

type settingsSearchEntry struct {
	Section    string
	Subsection string
	Setting    string
	Keywords   string
	TabItem    *container.TabItem
	Panel      *sectionedPanel
	SectionIdx int
	TargetCard *SectionCard
	TargetObj  fyne.CanvasObject
	Priority   int
	Order      int
}

func (e settingsSearchEntry) Breadcrumb() string {
	var parts []string
	if e.Section != "" {
		parts = append(parts, e.Section)
	}
	if e.Subsection != "" && !strings.EqualFold(e.Subsection, e.Section) {
		parts = append(parts, e.Subsection)
	}
	return strings.Join(parts, " › ")
}

type settingsSearchEntryWidget struct {
	widget.Entry
	onKeyDown      func()
	onKeyUp        func()
	onKeyEnter     func()
	onKeyEscape    func()
	onFocusWithTxt func()
}

func newSettingsSearchEntryWidget() *settingsSearchEntryWidget {
	e := &settingsSearchEntryWidget{}
	e.ExtendBaseWidget(e)
	e.SetPlaceHolder("Search settings...")
	return e
}

func (e *settingsSearchEntryWidget) TypedKey(ev *fyne.KeyEvent) {
	if ev == nil {
		return
	}
	switch ev.Name {
	case fyne.KeyDown:
		if e.onKeyDown != nil {
			e.onKeyDown()
			return
		}
	case fyne.KeyUp:
		if e.onKeyUp != nil {
			e.onKeyUp()
			return
		}
	case fyne.KeyReturn, fyne.KeyEnter:
		if e.onKeyEnter != nil {
			e.onKeyEnter()
			return
		}
	case fyne.KeyEscape:
		if e.onKeyEscape != nil {
			e.onKeyEscape()
			return
		}
	}
	e.Entry.TypedKey(ev)
}

func (e *settingsSearchEntryWidget) FocusGained() {
	e.Entry.FocusGained()
	if strings.TrimSpace(e.Text) != "" && e.onFocusWithTxt != nil {
		e.onFocusWithTxt()
	}
}

type settingsSearchResultRow struct {
	widget.BaseWidget
	entry    settingsSearchEntry
	selected bool
	hovered  bool
	onTap    func()
}

var (
	_ fyne.Tappable     = (*settingsSearchResultRow)(nil)
	_ desktop.Hoverable = (*settingsSearchResultRow)(nil)
)

func newSettingsSearchResultRow(entry settingsSearchEntry, selected bool, onTap func()) *settingsSearchResultRow {
	r := &settingsSearchResultRow{
		entry:    entry,
		selected: selected,
		onTap:    onTap,
	}
	r.ExtendBaseWidget(r)
	return r
}

func (r *settingsSearchResultRow) SetSelected(selected bool) {
	if r.selected == selected {
		return
	}
	r.selected = selected
	r.Refresh()
}

func (r *settingsSearchResultRow) Tapped(_ *fyne.PointEvent) {
	if r.onTap != nil {
		r.onTap()
	}
}

func (r *settingsSearchResultRow) MouseIn(_ *desktop.MouseEvent) {
	if !r.hovered {
		r.hovered = true
		r.Refresh()
	}
}

func (r *settingsSearchResultRow) MouseMoved(_ *desktop.MouseEvent) {}

func (r *settingsSearchResultRow) MouseOut() {
	if r.hovered {
		r.hovered = false
		r.Refresh()
	}
}

func (r *settingsSearchResultRow) MinSize() fyne.Size {
	r.ExtendBaseWidget(r)
	return fyne.NewSize(280, settingsSearchRowHeight)
}

func (r *settingsSearchResultRow) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(color.Transparent)
	bg.CornerRadius = 6
	bg.StrokeWidth = 1

	accent := canvas.NewRectangle(color.Transparent)
	accent.CornerRadius = 1.5

	title := canvas.NewText(truncateSearchText(r.entry.Setting, 56), colorChromeWhite)
	title.TextSize = 13
	title.TextStyle = fyne.TextStyle{Bold: true}

	crumb := canvas.NewText(truncateSearchText(r.entry.Breadcrumb(), 66), colorSkySoft)
	crumb.TextSize = 11

	rend := &settingsSearchResultRowRenderer{
		row:    r,
		bg:     bg,
		accent: accent,
		title:  title,
		crumb:  crumb,
	}
	rend.sync()
	return rend
}

type settingsSearchResultRowRenderer struct {
	row    *settingsSearchResultRow
	bg     *canvas.Rectangle
	accent *canvas.Rectangle
	title  *canvas.Text
	crumb  *canvas.Text
}

func (rend *settingsSearchResultRowRenderer) sync() {
	r := rend.row
	switch {
	case r.selected:
		rend.bg.FillColor = colorRailActiveBg
		rend.bg.StrokeColor = colorRailActiveBorder
		rend.accent.FillColor = colorSkyBlue
		rend.title.Color = colorChromeWhite
	case r.hovered:
		rend.bg.FillColor = colorSlateSurface
		rend.bg.StrokeColor = colorCardBorder
		rend.accent.FillColor = color.Transparent
		rend.title.Color = colorChromeWhite
	default:
		rend.bg.FillColor = color.Transparent
		rend.bg.StrokeColor = color.Transparent
		rend.accent.FillColor = color.Transparent
		rend.title.Color = colorSlateMuted
	}
	rend.crumb.Color = colorSkySoft
	rend.title.Text = truncateSearchText(r.entry.Setting, 56)
	rend.crumb.Text = truncateSearchText(r.entry.Breadcrumb(), 66)
}

func (rend *settingsSearchResultRowRenderer) Layout(size fyne.Size) {
	rend.bg.Move(fyne.NewPos(0, 1))
	rend.bg.Resize(fyne.NewSize(size.Width, max(float32(0), size.Height-2)))

	accentH := min(float32(28), max(float32(0), size.Height-14))
	rend.accent.Move(fyne.NewPos(4, (size.Height-accentH)/2))
	rend.accent.Resize(fyne.NewSize(3, accentH))

	textX := float32(14)
	textW := max(float32(0), size.Width-textX-10)
	titleMin := rend.title.MinSize()
	crumbMin := rend.crumb.MinSize()
	totalH := titleMin.Height + 2 + crumbMin.Height
	startY := max(float32(4), (size.Height-totalH)/2)

	rend.title.Move(fyne.NewPos(textX, startY))
	rend.title.Resize(fyne.NewSize(textW, titleMin.Height))

	rend.crumb.Move(fyne.NewPos(textX, startY+titleMin.Height+2))
	rend.crumb.Resize(fyne.NewSize(textW, crumbMin.Height))
}

func (rend *settingsSearchResultRowRenderer) MinSize() fyne.Size {
	return rend.row.MinSize()
}

func (rend *settingsSearchResultRowRenderer) Refresh() {
	rend.sync()
	rend.bg.Refresh()
	rend.accent.Refresh()
	rend.title.Refresh()
	rend.crumb.Refresh()
}

func (rend *settingsSearchResultRowRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{rend.bg, rend.accent, rend.title, rend.crumb}
}

func (rend *settingsSearchResultRowRenderer) Destroy() {}

type settingsSearchOverlayLayout struct {
	view *SettingsView
}

func (l *settingsSearchOverlayLayout) Layout(_ []fyne.CanvasObject, size fyne.Size) {
	v := l.view
	if v == nil || v.settingsSearchDropCard == nil || v.settingsSearchOverlay == nil || !v.settingsSearchOverlay.Visible() {
		return
	}
	topY := float32(50)
	if v.settingsSearchTopBox != nil && v.settingsSearchTopBox.Size().Height > 8 {
		topY = v.settingsSearchTopBox.Size().Height + 4
	}
	maxW := max(float32(240), size.Width-16)
	dropW := min(float32(480), max(float32(340), size.Width-24))
	if dropW > maxW {
		dropW = maxW
	}

	availH := max(float32(140), size.Height-topY-12)
	maxDropH := min(float32(380), availH)
	desiredH := float32(120)
	if v.settingsSearchResultsBox != nil {
		listMin := v.settingsSearchResultsBox.MinSize().Height
		desiredH = listMin + 44
	}
	dropH := min(maxDropH, max(float32(92), desiredH))

	v.settingsSearchDropCard.Move(fyne.NewPos(8, topY))
	v.settingsSearchDropCard.Resize(fyne.NewSize(dropW, dropH))
}

func (l *settingsSearchOverlayLayout) MinSize(_ []fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(0, 0)
}

func (v *SettingsView) initSettingsSearch() {
	v.settingsSearchDirty = true
	v.settingsSearchSelectedIdx = -1
	if v.searchHighlightDur <= 0 {
		v.searchHighlightDur = settingsSearchHighlightDefault
	}

	searchIcon := widget.NewIcon(theme.SearchIcon())
	var clearBtn *widget.Button
	wasEmpty := true

	entry := newSettingsSearchEntryWidget()
	clearBtn = widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		entry.SetText("")
		v.DismissSearch()
		if v.window != nil && v.window.Canvas() != nil {
			v.window.Canvas().Focus(entry)
		}
	})
	clearBtn.Importance = widget.LowImportance
	entry.ActionItem = searchIcon

	entry.OnChanged = func(text string) {
		isEmpty := strings.TrimSpace(text) == ""
		if isEmpty != wasEmpty {
			wasEmpty = isEmpty
			if isEmpty {
				entry.ActionItem = searchIcon
			} else {
				entry.ActionItem = clearBtn
			}
			entry.Refresh()
		}
		v.updateSettingsSearch(text)
	}
	entry.onKeyDown = func() {
		v.moveSearchSelection(1)
	}
	entry.onKeyUp = func() {
		v.moveSearchSelection(-1)
	}
	entry.onKeyEnter = func() {
		v.activateSelectedSearchMatch()
	}
	entry.onKeyEscape = func() {
		if v.settingsSearchOverlay != nil && v.settingsSearchOverlay.Visible() {
			v.DismissSearch()
			return
		}
		if entry.Text != "" {
			entry.SetText("")
		}
	}
	entry.onFocusWithTxt = func() {
		v.updateSettingsSearch(entry.Text)
	}
	v.settingsSearchEntry = entry

	sep := canvas.NewRectangle(colorCardHeaderSep)
	sep.SetMinSize(fyne.NewSize(1, 1))
	v.settingsSearchTopBox = container.NewVBox(
		newPaddingBox(8, 8, 8, 6, entry),
		sep,
	)

	v.settingsSearchHeaderLbl = canvas.NewText("RESULTS", colorSkySoft)
	v.settingsSearchHeaderLbl.TextSize = 10.5
	v.settingsSearchHeaderLbl.TextStyle = fyne.TextStyle{Bold: true}

	hintLbl := canvas.NewText("↑↓ navigate · Enter jump · Esc close", colorDisabledSlate)
	hintLbl.TextSize = 10.5

	dropHdrSep := canvas.NewRectangle(colorCardHeaderSep)
	dropHdrSep.SetMinSize(fyne.NewSize(1, 1))
	dropHeader := container.NewVBox(
		newPaddingBox(10, 6, 10, 6, container.NewBorder(nil, nil, v.settingsSearchHeaderLbl, hintLbl)),
		dropHdrSep,
	)

	v.settingsSearchResultsBox = container.NewVBox()
	v.settingsSearchScroll = container.NewVScroll(newPaddingBox(6, 6, 6, 6, v.settingsSearchResultsBox))

	dropBg := canvas.NewRectangle(colorCardSurface)
	dropBg.CornerRadius = 10
	dropBg.StrokeColor = colorSkyBlueDim
	dropBg.StrokeWidth = 1

	dropContent := container.NewBorder(dropHeader, nil, nil, nil, v.settingsSearchScroll)
	v.settingsSearchDropCard = container.NewStack(dropBg, dropContent)

	v.settingsSearchOverlay = container.New(&settingsSearchOverlayLayout{view: v}, v.settingsSearchDropCard)
	v.settingsSearchOverlay.Hide()
}

// FocusSearch focuses the Settings type-ahead search input and re-opens matches if a query is present.
func (v *SettingsView) FocusSearch() {
	if v == nil || v.settingsSearchEntry == nil {
		return
	}
	if v.window != nil && v.window.Canvas() != nil {
		v.window.Canvas().Focus(v.settingsSearchEntry)
	}
	if strings.TrimSpace(v.settingsSearchEntry.Text) != "" {
		v.updateSettingsSearch(v.settingsSearchEntry.Text)
	}
}

// DismissSearch hides the type-ahead Settings search dropdown if currently open.
func (v *SettingsView) DismissSearch() {
	if v == nil || v.settingsSearchOverlay == nil {
		return
	}
	if v.settingsSearchOverlay.Visible() {
		v.settingsSearchOverlay.Hide()
		v.settingsSearchOverlay.Refresh()
	}
}

func (v *SettingsView) updateSettingsSearch(query string) {
	if v == nil || v.settingsSearchOverlay == nil {
		return
	}
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		v.settingsSearchMatches = nil
		v.settingsSearchSelectedIdx = -1
		v.DismissSearch()
		return
	}

	if v.settingsSearchDirty || len(v.settingsSearchIndex) == 0 {
		v.settingsSearchIndex = v.buildSettingsSearchIndex()
		v.settingsSearchDirty = false
	}

	matches := rankSettingsSearchEntries(v.settingsSearchIndex, trimmed, settingsSearchMaxResults)
	v.settingsSearchMatches = matches
	if len(matches) > 0 {
		v.settingsSearchSelectedIdx = 0
	} else {
		v.settingsSearchSelectedIdx = -1
	}

	v.renderSettingsSearchResults()
	if !v.settingsSearchOverlay.Visible() {
		v.settingsSearchOverlay.Show()
	}
	v.settingsSearchOverlay.Refresh()
	if v.settingsSearchScroll != nil {
		v.settingsSearchScroll.Offset = fyne.NewPos(0, 0)
		v.settingsSearchScroll.Refresh()
	}
}

func (v *SettingsView) renderSettingsSearchResults() {
	if v.settingsSearchResultsBox == nil {
		return
	}
	v.settingsSearchRows = nil

	if len(v.settingsSearchMatches) == 0 {
		if v.settingsSearchHeaderLbl != nil {
			v.settingsSearchHeaderLbl.Text = "NO MATCHES"
			v.settingsSearchHeaderLbl.Refresh()
		}
		empty := widget.NewLabelWithStyle("No matching settings found.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true})
		v.settingsSearchResultsBox.Objects = []fyne.CanvasObject{newPaddingBox(8, 12, 8, 12, empty)}
		v.settingsSearchResultsBox.Refresh()
		return
	}

	if v.settingsSearchHeaderLbl != nil {
		if len(v.settingsSearchMatches) == 1 {
			v.settingsSearchHeaderLbl.Text = "1 MATCH"
		} else {
			v.settingsSearchHeaderLbl.Text = fmt.Sprintf("%d MATCHES", len(v.settingsSearchMatches))
		}
		v.settingsSearchHeaderLbl.Refresh()
	}

	objs := make([]fyne.CanvasObject, 0, len(v.settingsSearchMatches))
	rows := make([]*settingsSearchResultRow, 0, len(v.settingsSearchMatches))
	for i, match := range v.settingsSearchMatches {
		entry := match
		row := newSettingsSearchResultRow(entry, i == v.settingsSearchSelectedIdx, func() {
			v.jumpToSearchResult(entry)
		})
		rows = append(rows, row)
		objs = append(objs, row)
	}
	v.settingsSearchRows = rows
	v.settingsSearchResultsBox.Objects = objs
	v.settingsSearchResultsBox.Refresh()
}

func (v *SettingsView) moveSearchSelection(delta int) {
	if v.settingsSearchOverlay == nil || !v.settingsSearchOverlay.Visible() {
		if v.settingsSearchEntry != nil && strings.TrimSpace(v.settingsSearchEntry.Text) != "" {
			v.updateSettingsSearch(v.settingsSearchEntry.Text)
		}
		return
	}
	n := len(v.settingsSearchMatches)
	if n == 0 {
		return
	}
	next := v.settingsSearchSelectedIdx + delta
	if next < 0 {
		next = n - 1
	} else if next >= n {
		next = 0
	}
	v.settingsSearchSelectedIdx = next
	for i, row := range v.settingsSearchRows {
		if row != nil {
			row.SetSelected(i == next)
		}
	}
	v.ensureSearchRowVisible(next)
}

func (v *SettingsView) ensureSearchRowVisible(idx int) {
	if v.settingsSearchScroll == nil || idx < 0 || idx >= len(v.settingsSearchRows) {
		return
	}
	row := v.settingsSearchRows[idx]
	if row == nil {
		return
	}
	step := settingsSearchRowHeight + theme.Padding()
	rowTop := float32(idx) * step
	rowBot := rowTop + settingsSearchRowHeight
	if pos := row.Position(); pos.Y > 0 || idx == 0 {
		rowTop = pos.Y
		if sz := row.Size(); sz.Height > 0 {
			rowBot = rowTop + sz.Height
		}
	}

	viewH := v.settingsSearchScroll.Size().Height
	if viewH <= 0 {
		return
	}
	curY := v.settingsSearchScroll.Offset.Y
	if rowTop < curY {
		v.settingsSearchScroll.Offset = fyne.NewPos(0, max(float32(0), rowTop))
		v.settingsSearchScroll.Refresh()
	} else if rowBot > curY+viewH {
		v.settingsSearchScroll.Offset = fyne.NewPos(0, max(float32(0), rowBot-viewH))
		v.settingsSearchScroll.Refresh()
	}
}

func (v *SettingsView) activateSelectedSearchMatch() {
	if len(v.settingsSearchMatches) == 0 {
		return
	}
	idx := v.settingsSearchSelectedIdx
	if idx < 0 || idx >= len(v.settingsSearchMatches) {
		idx = 0
	}
	v.jumpToSearchResult(v.settingsSearchMatches[idx])
}

func (v *SettingsView) jumpToSearchResult(entry settingsSearchEntry) {
	v.DismissSearch()

	if v.subTabs != nil && entry.TabItem != nil {
		if !slices.Contains(v.subTabs.Items, entry.TabItem) {
			v.subTabs.Append(entry.TabItem)
		}
		v.subTabs.Select(entry.TabItem)
		v.applySelectedSettingsTab(v.subTabs.Selected())
	}

	if entry.Panel != nil && entry.SectionIdx >= 0 {
		entry.Panel.ScrollTo(entry.SectionIdx)
	}

	target := entry.TargetObj
	if target == nil && entry.TargetCard != nil {
		target = entry.TargetCard
	}

	var scroll *container.Scroll
	if entry.Panel != nil {
		scroll = entry.Panel.Scroll()
	} else if entry.TabItem != nil {
		scroll = findFirstScroll(entry.TabItem.Content)
	}

	if scroll != nil && target != nil {
		v.scrollPanelToTarget(scroll, target)
		fyne.Do(func() {
			v.scrollPanelToTarget(scroll, target)
		})
	}

	v.highlightSettingsCard(entry.TargetCard)
}

func (v *SettingsView) scrollPanelToTarget(scroll *container.Scroll, target fyne.CanvasObject) {
	if scroll == nil || scroll.Content == nil || target == nil {
		return
	}
	y, ok := findTargetYOffset(scroll.Content, target)
	if !ok {
		return
	}
	targetY := max(float32(0), y-16)
	if viewH := scroll.Size().Height; viewH > 0 {
		contentH := max(scroll.Content.Size().Height, scroll.Content.MinSize().Height)
		maxY := max(float32(0), contentH-viewH)
		if targetY > maxY {
			targetY = maxY
		}
	}
	scroll.Offset = fyne.NewPos(0, targetY)
	scroll.Refresh()
}

func (v *SettingsView) highlightSettingsCard(card *SectionCard) {
	if v.searchHighlightTimer != nil {
		v.searchHighlightTimer.Stop()
		v.searchHighlightTimer = nil
	}
	gen := v.searchHighlightGen.Add(1)
	if v.searchHighlightedCard != nil && v.searchHighlightedCard != card {
		v.searchHighlightedCard.SetHighlighted(false)
	}
	v.searchHighlightedCard = card
	if card == nil {
		return
	}
	card.SetHighlighted(true)

	dur := v.searchHighlightDur
	if dur <= 0 {
		dur = settingsSearchHighlightDefault
	}
	schedule := v.searchScheduleTimer
	if schedule == nil {
		schedule = time.AfterFunc
	}
	v.searchHighlightTimer = schedule(dur, func() {
		fyne.Do(func() {
			uiRenderMu.Lock()
			defer uiRenderMu.Unlock()
			if v.searchHighlightGen.Load() != gen {
				return
			}
			if v.searchHighlightedCard != nil {
				v.searchHighlightedCard.SetHighlighted(false)
				v.searchHighlightedCard = nil
			}
		})
	})
}

func findFirstScroll(root fyne.CanvasObject) *container.Scroll {
	if root == nil {
		return nil
	}
	switch node := root.(type) {
	case *container.Scroll:
		return node
	case *fyne.Container:
		for _, child := range node.Objects {
			if s := findFirstScroll(child); s != nil {
				return s
			}
		}
	case *container.ThemeOverride:
		return findFirstScroll(node.Content)
	}
	return nil
}

func (v *SettingsView) panelForSettingsTab(item *container.TabItem) *sectionedPanel {
	switch item {
	case v.generalTabItem:
		return v.generalPanel
	case v.ttsTabItem:
		return v.ttsPanel
	case v.rulesTabItem:
		return v.rulesPanel
	case v.voiceSubtitlesTabItem:
		return v.voiceSubtitlesPanel
	case v.translationTabItem:
		return v.translationPanel
	case v.obsTabItem:
		return v.obsPanel
	case v.twitchSettingsItem:
		if v.twitchTab != nil {
			return v.twitchTab.panel
		}
	case v.youtubeSettingsItem:
		if v.youtubeTab != nil {
			return v.youtubeTab.panel
		}
	case v.tiktokSettingsItem:
		if v.tiktokTab != nil {
			return v.tiktokTab.panel
		}
	case v.kickSettingsItem:
		if v.kickTab != nil {
			return v.kickTab.panel
		}
	}
	return nil
}

func (v *SettingsView) buildSettingsSearchIndex() []settingsSearchEntry {
	if v.subTabs == nil {
		return nil
	}

	var entries []settingsSearchEntry
	seen := make(map[string]struct{})
	addEntry := func(e settingsSearchEntry) {
		e.Section = strings.TrimSpace(e.Section)
		e.Subsection = strings.TrimSpace(e.Subsection)
		e.Setting = strings.TrimSpace(e.Setting)
		if e.Setting == "" {
			return
		}
		dedupeKey := strings.ToLower(e.Section + "\x00" + e.Subsection + "\x00" + e.Setting)
		if _, dup := seen[dedupeKey]; dup {
			return
		}
		seen[dedupeKey] = struct{}{}
		if kw := settingsSearchAliases(e.Section, e.Subsection, e.Setting); kw != "" {
			if e.Keywords != "" {
				e.Keywords += " " + kw
			} else {
				e.Keywords = kw
			}
		}
		e.Order = len(entries)
		entries = append(entries, e)
	}

	for _, item := range v.subTabs.Items {
		if item == nil {
			continue
		}
		sectionName := strings.TrimSpace(item.Text)
		panel := v.panelForSettingsTab(item)
		if panel != nil && len(panel.sections) > 0 {
			for idx, sec := range panel.sections {
				if sec.Target == nil || !sec.Target.Visible() {
					continue
				}
				targetCard, _ := sec.Target.(*SectionCard)
				if v.isSettingsCardHidden(targetCard) {
					continue
				}
				subName := strings.TrimSpace(sec.Label)
				addEntry(settingsSearchEntry{
					Section:    sectionName,
					Subsection: subName,
					Setting:    subName,
					TabItem:    item,
					Panel:      panel,
					SectionIdx: idx,
					TargetCard: targetCard,
					Priority:   2,
				})
				v.walkSettingsSearchTree(sec.Target, searchWalkCtx{
					section:    sectionName,
					subsection: subName,
					tabItem:    item,
					panel:      panel,
					sectionIdx: idx,
					add:        addEntry,
				})
			}
			continue
		}

		if item.Content != nil {
			v.walkSettingsSearchTree(item.Content, searchWalkCtx{
				section:    sectionName,
				subsection: sectionName,
				tabItem:    item,
				sectionIdx: -1,
				add:        addEntry,
			})
		}
	}

	return entries
}

type searchWalkCtx struct {
	section    string
	subsection string
	tabItem    *container.TabItem
	panel      *sectionedPanel
	sectionIdx int
	card       *SectionCard
	subheader  string
	add        func(settingsSearchEntry)
}

func (v *SettingsView) isSettingsCardHidden(card *SectionCard) bool {
	if card == nil {
		return false
	}
	if !card.Visible() {
		return true
	}
	if card == v.voiceDetectionCard && !v.voiceDetectionEnabled {
		return true
	}
	if (card == v.chatTranslationLangCard || card == v.chatTranslationChimeCard) && !v.translationEnabled {
		return true
	}
	if !v.ttsEnabled {
		if card == v.globalVoiceCard || card == v.audioCard || card == v.ttsOutputModeCard || card == v.micGateCard {
			return true
		}
		if v.twitchTab != nil && (card == v.twitchTab.rulesCard || card == v.twitchTab.settingsCard || card == v.twitchTab.notifsCard || card == v.twitchTab.overridesCard) {
			return true
		}
		if v.youtubeTab != nil && (card == v.youtubeTab.rulesCard || card == v.youtubeTab.notifsCard || card == v.youtubeTab.overridesCard) {
			return true
		}
		if v.tiktokTab != nil && (card == v.tiktokTab.rulesCard || card == v.tiktokTab.notifsCard || card == v.tiktokTab.overridesCard) {
			return true
		}
		if v.kickTab != nil && (card == v.kickTab.rulesCard || card == v.kickTab.notifsCard || card == v.kickTab.overridesCard) {
			return true
		}
	}
	return false
}

func (v *SettingsView) walkSettingsSearchTree(node fyne.CanvasObject, ctx searchWalkCtx) {
	if node == nil {
		return
	}

	effectiveSub := ctx.subsection
	if effectiveSub == "" && ctx.card != nil {
		effectiveSub = ctx.card.Title
	}

	switch co := node.(type) {
	case *SectionCard:
		if v.isSettingsCardHidden(co) {
			return
		}
		nextCtx := ctx
		nextCtx.card = co
		nextCtx.subheader = ""
		if nextCtx.subsection == "" {
			nextCtx.subsection = co.Title
		}
		if title := strings.TrimSpace(co.Title); title != "" {
			ctx.add(settingsSearchEntry{
				Section:    ctx.section,
				Subsection: nextCtx.subsection,
				Setting:    title,
				Keywords:   strings.TrimSpace(co.Subtitle),
				TabItem:    ctx.tabItem,
				Panel:      ctx.panel,
				SectionIdx: ctx.sectionIdx,
				TargetCard: co,
				TargetObj:  co,
				Priority:   1,
			})
		}
		v.walkSettingsSearchTree(co.Content, nextCtx)
		return

	case *widget.Card:
		nextCtx := ctx
		if nextCtx.subsection == "" && strings.TrimSpace(co.Title) != "" {
			nextCtx.subsection = strings.TrimSpace(co.Title)
		}
		if title := strings.TrimSpace(co.Title); title != "" {
			ctx.add(settingsSearchEntry{
				Section:    ctx.section,
				Subsection: nextCtx.subsection,
				Setting:    title,
				Keywords:   strings.TrimSpace(co.Subtitle),
				TabItem:    ctx.tabItem,
				Panel:      ctx.panel,
				SectionIdx: ctx.sectionIdx,
				TargetCard: ctx.card,
				TargetObj:  co,
				Priority:   1,
			})
		}
		v.walkSettingsSearchTree(co.Content, nextCtx)
		return

	case *widget.Check:
		txt := strings.TrimSpace(co.Text)
		if txt != "" {
			ctx.add(settingsSearchEntry{
				Section:    ctx.section,
				Subsection: effectiveSub,
				Setting:    txt,
				Keywords:   ctx.subheader,
				TabItem:    ctx.tabItem,
				Panel:      ctx.panel,
				SectionIdx: ctx.sectionIdx,
				TargetCard: ctx.card,
				TargetObj:  co,
				Priority:   0,
			})
		}
		return

	case *widget.Label:
		if clean, ok := extractSearchableLabel(co); ok {
			ctx.add(settingsSearchEntry{
				Section:    ctx.section,
				Subsection: effectiveSub,
				Setting:    clean,
				Keywords:   ctx.subheader,
				TabItem:    ctx.tabItem,
				Panel:      ctx.panel,
				SectionIdx: ctx.sectionIdx,
				TargetCard: ctx.card,
				TargetObj:  co,
				Priority:   0,
			})
		}
		return

	case *widget.Button:
		txt := strings.TrimSpace(co.Text)
		if isSearchableButtonLabel(txt) {
			ctx.add(settingsSearchEntry{
				Section:    ctx.section,
				Subsection: effectiveSub,
				Setting:    txt,
				Keywords:   ctx.subheader,
				TabItem:    ctx.tabItem,
				Panel:      ctx.panel,
				SectionIdx: ctx.sectionIdx,
				TargetCard: ctx.card,
				TargetObj:  co,
				Priority:   0,
			})
		}
		return

	case *container.Scroll:
		v.walkSettingsSearchTree(co.Content, ctx)
		return

	case *container.ThemeOverride:
		v.walkSettingsSearchTree(co.Content, ctx)
		return

	case *fyne.Container:
		if pl, ok := co.Layout.(*paddingLayout); ok && pl.sectionTitle != "" {
			ctx.add(settingsSearchEntry{
				Section:    ctx.section,
				Subsection: effectiveSub,
				Setting:    pl.sectionTitle,
				TabItem:    ctx.tabItem,
				Panel:      ctx.panel,
				SectionIdx: ctx.sectionIdx,
				TargetCard: ctx.card,
				TargetObj:  co,
				Priority:   1,
			})
			return
		}
		curCtx := ctx
		for _, child := range co.Objects {
			if child == nil {
				continue
			}
			if childCont, ok := child.(*fyne.Container); ok {
				if pl, isPL := childCont.Layout.(*paddingLayout); isPL && pl.sectionTitle != "" {
					curCtx.subheader = pl.sectionTitle
				}
			}
			v.walkSettingsSearchTree(child, curCtx)
		}
		return
	}
}

func extractSearchableLabel(lbl *widget.Label) (string, bool) {
	if lbl == nil || lbl.TextStyle.Italic {
		return "", false
	}
	raw := strings.TrimSpace(lbl.Text)
	if raw == "" || len(raw) > 72 {
		return "", false
	}
	hasColon := strings.HasSuffix(raw, ":")
	clean := strings.TrimSpace(strings.TrimSuffix(raw, ":"))
	if len(clean) < 3 {
		return "", false
	}
	if _, err := strconv.ParseFloat(strings.TrimSuffix(clean, "%"), 64); err == nil {
		return "", false
	}
	lower := strings.ToLower(clean)
	switch {
	case strings.HasPrefix(lower, "ready"),
		strings.HasPrefix(lower, "status:"),
		strings.HasPrefix(lower, "currently "),
		strings.HasPrefix(lower, "note:"),
		strings.HasPrefix(lower, "tip:"),
		strings.HasPrefix(lower, "no "),
		strings.HasPrefix(lower, "checking"),
		strings.HasPrefix(lower, "not connected"),
		strings.HasPrefix(lower, "connected as"):
		return "", false
	}
	if hasColon || lbl.TextStyle.Bold {
		return clean, true
	}
	return "", false
}

func isSearchableButtonLabel(txt string) bool {
	if txt == "" || len(txt) > 48 {
		return false
	}
	switch strings.ToLower(txt) {
	case "add", "delete", "remove", "browse", "browse...", "clear", "test",
		"copy", "copy url", "refresh", "reset", "save", "cancel", "done",
		"close", "ok", "apply", "edit", "hide", "show", "reveal", "open",
		"play", "stop", "preview", "disable", "enable":
		return false
	}
	return true
}

func settingsSearchAliases(section, subsection, setting string) string {
	combined := strings.ToLower(section + " " + subsection + " " + setting)
	var extra []string
	addIf := func(trigger, aliases string) {
		if strings.Contains(combined, trigger) {
			extra = append(extra, aliases)
		}
	}

	addIf("broadcaster", "self chat self-chat streamer own messages mute host owner")
	addIf("known stream bots", "nightbot streamelements fossabot moobot bot filter")
	addIf("custom bot", "ignore user blocklist bot filter")
	addIf("gpu", "directml hardware acceleration performance cpu")
	addIf("ui scale", "dpi zoom font size display scaling")
	addIf("panic", "hotkey shortcut mute esc stop")
	addIf("tts mode", "hotkey shortcut cycle auto idle mute")
	addIf("websocket", "obs overlay api token port host lan dual pc")
	addIf("overlay host", "lan dual pc network ip browser source")
	addIf("stream deck", "elgato poundcontrol plugin integration")
	addIf("poundcontrol", "watch wear os stream deck integration")
	addIf("microphone gate", "mic ducking threshold release auto duck")
	addIf("whisper", "stt speech to text voice detection cc subtitles")
	addIf("wake word", "voice command trigger stt")
	addIf("bad words", "profanity swear filter safety")
	addIf("zalgo", "unicode glitches spam")
	addIf("ascii", "braille art spam")
	addIf("copypasta", "duplicate spam repeat")
	addIf("backup", "export import restore json zip recovery")
	addIf("retention", "sqlite database cleanup prune logs")
	addIf("coalesce", "username repeat consecutive")
	addIf("@ mention", "reply mentions at")

	return strings.Join(extra, " ")
}

func rankSettingsSearchEntries(entries []settingsSearchEntry, query string, limit int) []settingsSearchEntry {
	tokens := tokenizeSearchQuery(query)
	if len(tokens) == 0 || len(entries) == 0 {
		return nil
	}

	type scoredEntry struct {
		entry settingsSearchEntry
		score int
	}

	var scored []scoredEntry
	for _, e := range entries {
		s, ok := scoreSearchEntry(e, query, tokens)
		if !ok {
			continue
		}
		scored = append(scored, scoredEntry{entry: e, score: s})
	}

	slices.SortFunc(scored, func(a, b scoredEntry) int {
		if a.score != b.score {
			return b.score - a.score
		}
		if a.entry.Priority != b.entry.Priority {
			return a.entry.Priority - b.entry.Priority
		}
		return a.entry.Order - b.entry.Order
	})

	if limit > 0 && len(scored) > limit {
		scored = scored[:limit]
	}

	out := make([]settingsSearchEntry, len(scored))
	for i, s := range scored {
		out[i] = s.entry
	}
	return out
}

func tokenizeSearchQuery(query string) []string {
	raw := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, tok := range raw {
		if tok != "" {
			out = append(out, tok)
		}
	}
	return out
}

func scoreSearchEntry(e settingsSearchEntry, rawQuery string, tokens []string) (int, bool) {
	qLower := strings.ToLower(strings.TrimSpace(rawQuery))
	settingLower := strings.ToLower(e.Setting)
	subLower := strings.ToLower(e.Subsection)
	secLower := strings.ToLower(e.Section)
	kwLower := strings.ToLower(e.Keywords)

	fullHaystack := settingLower + " " + subLower + " " + secLower + " " + kwLower
	score := 0

	for _, tok := range tokens {
		tokScore := 0
		switch {
		case settingLower == tok:
			tokScore = 120
		case strings.HasPrefix(settingLower, tok):
			tokScore = 95
		case hasWordPrefix(settingLower, tok):
			tokScore = 80
		case strings.Contains(settingLower, tok):
			tokScore = 62
		case hasWordPrefix(subLower, tok):
			tokScore = 48
		case strings.Contains(subLower, tok):
			tokScore = 36
		case hasWordPrefix(secLower, tok):
			tokScore = 32
		case strings.Contains(secLower, tok):
			tokScore = 24
		case strings.Contains(kwLower, tok):
			tokScore = 18
		default:
			return 0, false
		}
		score += tokScore
	}

	if strings.Contains(settingLower, qLower) {
		score += 45
	} else if strings.Contains(fullHaystack, qLower) {
		score += 15
	}

	switch e.Priority {
	case 0:
		score += 14
	case 1:
		score += 6
	}

	return score, true
}

func hasWordPrefix(haystack, token string) bool {
	if haystack == "" || token == "" {
		return false
	}
	for i := 0; i < len(haystack); i++ {
		if i == 0 || !isSearchWordChar(rune(haystack[i-1])) {
			if strings.HasPrefix(haystack[i:], token) {
				return true
			}
		}
	}
	return false
}

func isSearchWordChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func truncateSearchText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}
