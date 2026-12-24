package ui

import (
	"context"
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
	CardTitle  string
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

type settingsSearchScrimRect struct {
	widget.BaseWidget
	rect  *canvas.Rectangle
	onTap func()
}

var _ fyne.Tappable = (*settingsSearchScrimRect)(nil)

func newSettingsSearchScrimRect(onTap func()) *settingsSearchScrimRect {
	rect := canvas.NewRectangle(color.NRGBA{R: 0x05, G: 0x08, B: 0x12, A: 0xC2})
	s := &settingsSearchScrimRect{
		rect:  rect,
		onTap: onTap,
	}
	s.ExtendBaseWidget(s)
	return s
}

func (s *settingsSearchScrimRect) Tapped(_ *fyne.PointEvent) {
	if s.onTap != nil {
		s.onTap()
	}
}

func (s *settingsSearchScrimRect) MinSize() fyne.Size {
	return fyne.NewSize(0, 0)
}

func (s *settingsSearchScrimRect) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(s.rect)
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

	var icon *canvas.Image
	if r.entry.TabItem != nil && r.entry.TabItem.Icon != nil {
		icon = &canvas.Image{FillMode: canvas.ImageFillContain}
		icon.SetMinSize(fyne.NewSize(16, 16))
	}

	title := canvas.NewText(truncateSearchText(displaySearchRowTitle(r.entry), 62), colorChromeWhite)
	title.TextSize = 13
	title.TextStyle = fyne.TextStyle{Bold: true}

	crumb := canvas.NewText(truncateSearchText(r.entry.Breadcrumb(), 68), colorSkySoft)
	crumb.TextSize = 11.5

	secBg := canvas.NewRectangle(colorRowSurface)
	secBg.CornerRadius = 4
	secBg.StrokeColor = colorCardBorder
	secBg.StrokeWidth = 1
	secTxt := canvas.NewText(truncateSearchText(r.entry.Section, 18), colorSlateMuted)
	secTxt.TextSize = 10.5
	secTxt.TextStyle = fyne.TextStyle{Bold: true}
	secTxt.Alignment = fyne.TextAlignCenter

	rend := &settingsSearchResultRowRenderer{
		row:    r,
		bg:     bg,
		accent: accent,
		icon:   icon,
		title:  title,
		crumb:  crumb,
		secBg:  secBg,
		secTxt: secTxt,
	}
	rend.sync()
	return rend
}

type settingsSearchResultRowRenderer struct {
	row       *settingsSearchResultRow
	bg        *canvas.Rectangle
	accent    *canvas.Rectangle
	icon      *canvas.Image
	iconRes   fyne.Resource
	iconScale float32
	title     *canvas.Text
	crumb     *canvas.Text
	secBg     *canvas.Rectangle
	secTxt    *canvas.Text
	lastTextW float32
}

func (rend *settingsSearchResultRowRenderer) sync() {
	r := rend.row
	switch {
	case r.selected:
		rend.bg.FillColor = colorRailActiveBg
		rend.bg.StrokeColor = colorRailActiveBorder
		rend.accent.FillColor = colorSkyBlue
		rend.title.Color = colorChromeWhite
		rend.secBg.FillColor = colorCardHeader
		rend.secBg.StrokeColor = colorSkyBlueDim
		rend.secTxt.Color = colorSkySoft
	case r.hovered:
		rend.bg.FillColor = colorSlateSurface
		rend.bg.StrokeColor = colorCardBorder
		rend.accent.FillColor = color.Transparent
		rend.title.Color = colorChromeWhite
		rend.secBg.FillColor = colorRowSurface
		rend.secBg.StrokeColor = colorCardBorder
		rend.secTxt.Color = colorSlateMuted
	default:
		rend.bg.FillColor = color.Transparent
		rend.bg.StrokeColor = color.Transparent
		rend.accent.FillColor = color.Transparent
		rend.title.Color = colorSlateMuted
		rend.secBg.FillColor = colorRowSurface
		rend.secBg.StrokeColor = colorCardBorder
		rend.secTxt.Color = color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF}
	}
	rend.crumb.Color = colorSkySoft
	rowTitle := displaySearchRowTitle(r.entry)
	if rend.lastTextW > 20 {
		maxW := max(float32(80), rend.lastTextW-14)
		rend.title.Text = fitSearchTextToWidth(rowTitle, maxW, 13, fyne.TextStyle{Bold: true})
		rend.crumb.Text = fitSearchTextToWidth(r.entry.Breadcrumb(), maxW, 11.5, fyne.TextStyle{})
	} else {
		rend.title.Text = truncateSearchText(rowTitle, 56)
		rend.crumb.Text = truncateSearchText(r.entry.Breadcrumb(), 64)
	}
	rend.secTxt.Text = truncateSearchText(r.entry.Section, 18)
	if rend.icon != nil && r.entry.TabItem != nil && r.entry.TabItem.Icon != nil {
		sc := canvasScaleForObject(r)
		if rend.iconRes != r.entry.TabItem.Icon || rend.iconScale != sc {
			rend.iconRes = r.entry.TabItem.Icon
			rend.iconScale = sc
			bindCachedSVGImage(rend.icon, r.entry.TabItem.Icon, fyne.NewSize(16, 16), r)
		}
	}
}

func (rend *settingsSearchResultRowRenderer) Layout(size fyne.Size) {
	rend.bg.Move(fyne.NewPos(0, 1))
	rend.bg.Resize(fyne.NewSize(size.Width, max(float32(0), size.Height-2)))

	accentH := min(float32(28), max(float32(0), size.Height-14))
	rend.accent.Move(fyne.NewPos(4, (size.Height-accentH)/2))
	rend.accent.Resize(fyne.NewSize(3, accentH))

	textX := float32(14)
	if rend.icon != nil {
		iconSize := float32(16)
		rend.icon.Move(fyne.NewPos(13, (size.Height-iconSize)/2))
		rend.icon.Resize(fyne.NewSize(iconSize, iconSize))
		textX = 37
	}

	secMin := rend.secTxt.MinSize()
	pillW := secMin.Width + 14
	pillH := secMin.Height + 6
	rightReserve := float32(10)
	if rend.secTxt.Text != "" && size.Width > 220 {
		pillX := size.Width - pillW - 10
		pillY := (size.Height - pillH) / 2
		rend.secBg.Move(fyne.NewPos(pillX, pillY))
		rend.secBg.Resize(fyne.NewSize(pillW, pillH))
		rend.secTxt.Move(fyne.NewPos(pillX+7, pillY+3))
		rend.secTxt.Resize(fyne.NewSize(secMin.Width, secMin.Height))
		rightReserve = pillW + 24
	}

	textW := max(float32(0), size.Width-textX-rightReserve)
	rend.lastTextW = textW
	maxTxtW := max(float32(80), textW-14)
	rowTitle := displaySearchRowTitle(rend.row.entry)
	rend.title.Text = fitSearchTextToWidth(rowTitle, maxTxtW, 13, fyne.TextStyle{Bold: true})
	rend.crumb.Text = fitSearchTextToWidth(rend.row.entry.Breadcrumb(), maxTxtW, 11.5, fyne.TextStyle{})
	titleMin := rend.title.MinSize()
	crumbMin := rend.crumb.MinSize()
	totalH := titleMin.Height + 2 + crumbMin.Height
	startY := max(float32(4), (size.Height-totalH)/2)

	rend.title.Move(fyne.NewPos(textX, startY))
	rend.title.Resize(fyne.NewSize(textW, titleMin.Height))

	rend.crumb.Move(fyne.NewPos(textX, startY+titleMin.Height+2))
	rend.crumb.Resize(fyne.NewSize(textW, crumbMin.Height))
}

func displaySearchRowTitle(e settingsSearchEntry) string {
	setting := strings.TrimSpace(e.Setting)
	if strings.EqualFold(setting, "Broadcaster") && strings.TrimSpace(e.Section) != "" {
		return fmt.Sprintf("%s (%s)", setting, strings.TrimSpace(e.Section))
	}
	return setting
}

func fitSearchTextToWidth(s string, maxW, textSize float32, style fyne.TextStyle) string {
	s = strings.TrimSpace(s)
	if s == "" || maxW <= 20 {
		return s
	}
	if fyne.MeasureText(s, textSize, style).Width <= maxW {
		return s
	}
	runes := []rune(s)
	lo, hi := 1, len(runes)
	best := "…"
	for lo <= hi {
		mid := (lo + hi) / 2
		cand := strings.TrimSpace(string(runes[:mid])) + "…"
		if fyne.MeasureText(cand, textSize, style).Width <= maxW {
			best = cand
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return best
}

func (rend *settingsSearchResultRowRenderer) MinSize() fyne.Size {
	return rend.row.MinSize()
}

func (rend *settingsSearchResultRowRenderer) Refresh() {
	rend.sync()
	rend.bg.Refresh()
	rend.accent.Refresh()
	if rend.icon != nil {
		rend.icon.Refresh()
	}
	rend.secBg.Refresh()
	rend.secTxt.Refresh()
	rend.title.Refresh()
	rend.crumb.Refresh()
}

func (rend *settingsSearchResultRowRenderer) Objects() []fyne.CanvasObject {
	objs := []fyne.CanvasObject{rend.bg, rend.accent}
	if rend.icon != nil {
		objs = append(objs, rend.icon)
	}
	return append(objs, rend.secBg, rend.secTxt, rend.title, rend.crumb)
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
	if v.settingsSearchScrim != nil {
		v.settingsSearchScrim.Move(fyne.NewPos(0, topY))
		v.settingsSearchScrim.Resize(fyne.NewSize(size.Width, max(float32(0), size.Height-topY)))
	}

	maxW := max(float32(280), size.Width-16)
	dropW := min(float32(580), max(float32(480), size.Width-24))
	if dropW > maxW {
		dropW = maxW
	}

	const (
		hdrH       float32 = 34
		ftrH       float32 = 28
		scrollPadV float32 = 12
	)
	availH := max(float32(160), size.Height-topY-16)
	maxDropH := min(float32(500), availH)
	step := settingsSearchRowHeight + theme.Padding()

	var listH float32
	if n := len(v.settingsSearchMatches); n > 0 {
		availRowsH := max(settingsSearchRowHeight, maxDropH-hdrH-ftrH-scrollPadV)
		fitRows := max(1, int((availRowsH+theme.Padding())/step))
		shownRows := min(n, fitRows)
		listH = float32(shownRows)*settingsSearchRowHeight + float32(max(0, shownRows-1))*theme.Padding() + scrollPadV
		v.syncSearchFooterText(shownRows, n)
	} else {
		listH = 52
		v.syncSearchFooterText(0, 0)
	}
	dropH := min(maxDropH, hdrH+ftrH+listH)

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

	hintLbl := canvas.NewText("↑↓ navigate · Enter jump · Esc close", colorSlateMuted)
	hintLbl.TextSize = 11

	dropHdrSep := canvas.NewRectangle(colorCardHeaderSep)
	dropHdrSep.SetMinSize(fyne.NewSize(1, 1))
	dropHeader := container.NewVBox(
		newPaddingBox(10, 6, 10, 6, container.NewBorder(nil, nil, v.settingsSearchHeaderLbl, hintLbl)),
		dropHdrSep,
	)

	v.settingsSearchFooterLbl = canvas.NewText("Click a result or press Enter to jump", colorSlateMuted)
	v.settingsSearchFooterLbl.TextSize = 11
	dropFtrSep := canvas.NewRectangle(colorCardHeaderSep)
	dropFtrSep.SetMinSize(fyne.NewSize(1, 1))
	dropFooter := container.NewVBox(
		dropFtrSep,
		newPaddingBox(10, 5, 10, 5, container.NewBorder(nil, nil, v.settingsSearchFooterLbl, nil)),
	)

	v.settingsSearchResultsBox = container.NewVBox()
	v.settingsSearchScroll = container.NewVScroll(newPaddingBox(6, 6, 6, 6, v.settingsSearchResultsBox))

	dropBg := canvas.NewRectangle(colorCardSurface)
	dropBg.CornerRadius = 10
	dropBg.StrokeColor = colorSkyBlue
	dropBg.StrokeWidth = 1.5

	dropContent := container.NewBorder(dropHeader, dropFooter, nil, nil, v.settingsSearchScroll)
	v.settingsSearchDropCard = container.NewStack(dropBg, dropContent)
	v.settingsSearchScrim = newSettingsSearchScrimRect(func() {
		v.DismissSearch()
	})

	v.settingsSearchOverlay = container.New(&settingsSearchOverlayLayout{view: v}, v.settingsSearchScrim, v.settingsSearchDropCard)
	v.settingsSearchOverlay.Hide()
}

func (v *SettingsView) syncSearchFooterText(shown, total int) {
	if v.settingsSearchFooterLbl == nil {
		return
	}
	var want string
	switch {
	case total <= 0:
		want = "Try keywords like voice, gpu, obs, hotkey, or platform name"
	case shown < total:
		want = fmt.Sprintf("Showing %d of %d matches — scroll for more", shown, total)
	case total == 1:
		want = "1 matching setting — press Enter to jump"
	default:
		want = fmt.Sprintf("Showing all %d matches — press Enter to jump", total)
	}
	if v.settingsSearchFooterLbl.Text != want {
		v.settingsSearchFooterLbl.Text = want
		v.settingsSearchFooterLbl.Refresh()
	}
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
		v.EnsureTabBuilt(entry.TabItem)
		if !slices.Contains(v.subTabs.Items, entry.TabItem) {
			v.subTabs.Append(entry.TabItem)
		}
		v.subTabs.Select(entry.TabItem)
		v.applySelectedSettingsTab(v.subTabs.Selected())
	}

	panel := entry.Panel
	if panel == nil && entry.TabItem != nil {
		panel = v.panelForSettingsTab(entry.TabItem)
	}
	if panel != nil && entry.SectionIdx >= 0 && entry.SectionIdx < len(panel.sections) {
		panel.ScrollTo(entry.SectionIdx)
	}

	targetCard := entry.TargetCard
	if targetCard == nil && panel != nil && entry.SectionIdx >= 0 && entry.SectionIdx < len(panel.sections) {
		targetCard = findSectionCardByTitle(panel.sections[entry.SectionIdx].Target, entry.CardTitle)
	} else if targetCard == nil && entry.TabItem != nil && entry.TabItem.Content != nil {
		targetCard = findSectionCardByTitle(entry.TabItem.Content, entry.CardTitle)
	}

	target := entry.TargetObj
	if target == nil && targetCard != nil {
		target = targetCard
	}

	var scroll *container.Scroll
	if panel != nil {
		scroll = panel.Scroll()
	} else if entry.TabItem != nil {
		scroll = findFirstScroll(entry.TabItem.Content)
	}

	if scroll != nil && target != nil {
		v.scrollPanelToTarget(scroll, target)
		v.ensureBus().Post(func() {
			if !v.closed.Load() {
				v.scrollPanelToTarget(scroll, target)
			}
		})
	}

	v.highlightSettingsCard(targetCard)
}

func findSectionCardByTitle(root fyne.CanvasObject, wantTitle string) *SectionCard {
	if root == nil {
		return nil
	}
	wantLower := strings.ToLower(strings.TrimSpace(wantTitle))
	var firstVisible *SectionCard
	var exact *SectionCard
	var partial *SectionCard

	var walk func(fyne.CanvasObject)
	walk = func(o fyne.CanvasObject) {
		if o == nil || exact != nil {
			return
		}
		switch node := o.(type) {
		case *SectionCard:
			if !node.Visible() {
				return
			}
			if firstVisible == nil {
				firstVisible = node
			}
			if wantLower != "" {
				t := strings.ToLower(strings.TrimSpace(node.Title))
				if t == wantLower {
					exact = node
					return
				}
				if partial == nil && (strings.Contains(t, wantLower) || strings.Contains(wantLower, t)) {
					partial = node
				}
			}
			if node.Content != nil {
				walk(node.Content)
			}
		case *fyne.Container:
			for _, child := range node.Objects {
				walk(child)
			}
		case *container.Scroll:
			walk(node.Content)
		case *container.ThemeOverride:
			walk(node.Content)
		}
	}
	walk(root)
	if exact != nil {
		return exact
	}
	if partial != nil {
		return partial
	}
	return firstVisible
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
	if v.tasks != nil {
		v.tasks.CancelKey("settings_search_highlight")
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
	clearFn := func() {
		v.ensureBus().Post(func() {
			if v.closed.Load() || v.searchHighlightGen.Load() != gen {
				return
			}
			if v.searchHighlightedCard != nil {
				v.searchHighlightedCard.SetHighlighted(false)
				v.searchHighlightedCard = nil
			}
		})
	}
	if v.searchScheduleTimer != nil {
		v.searchHighlightTimer = v.searchScheduleTimer(dur, clearFn)
		return
	}
	v.ensureTasks().RunDebounced("settings_search_highlight", dur, func(ctx context.Context) UIEvent {
		if ctx.Err() != nil {
			return nil
		}
		return uiPostEvent{fn: func() {
			if v.closed.Load() || v.searchHighlightGen.Load() != gen {
				return
			}
			if v.searchHighlightedCard != nil {
				v.searchHighlightedCard.SetHighlighted(false)
				v.searchHighlightedCard = nil
			}
		}}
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
	case v.logsTabItem:
		return v.logsPanel
	case v.remoteTabItem:
		return v.remotePanel
	case v.audioDevicesTabItem:
		return v.audioDevicesPanel
	case v.ttsTabItem:
		return v.ttsPanel
	case v.speechRecTabItem:
		return v.speechRecPanel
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
			continue
		}

		// Unmounted lazy built-in tab: contribute declarative search entries without building widget trees.
		v.appendDeclarativeSearchEntries(item, addEntry)
	}

	return entries
}

type declSearchItem struct {
	subsection string
	sectionIdx int
	cardTitle  string
	setting    string
	keywords   string
	priority   int
}

func (v *SettingsView) appendDeclarativeSearchEntries(item *container.TabItem, add func(settingsSearchEntry)) {
	if item == nil {
		return
	}
	section := strings.TrimSpace(item.Text)
	emit := func(list []declSearchItem) {
		for _, d := range list {
			prio := d.priority
			if prio == 0 {
				prio = 1
			}
			add(settingsSearchEntry{
				Section:    section,
				Subsection: d.subsection,
				Setting:    d.setting,
				Keywords:   d.keywords,
				CardTitle:  d.cardTitle,
				TabItem:    item,
				SectionIdx: d.sectionIdx,
				Priority:   prio,
			})
		}
	}

	switch item {
	case v.audioDevicesTabItem:
		emit([]declSearchItem{
			{subsection: "Input", sectionIdx: 0, cardTitle: "Microphone Input", setting: "Input", priority: 2},
			{subsection: "Input", sectionIdx: 0, cardTitle: "Microphone Input", setting: "Microphone Input", keywords: "mic capture device wasapi input"},
			{subsection: "Input", sectionIdx: 0, cardTitle: "Microphone Input", setting: "Microphone Mute", keywords: "mute mic silence"},
			{subsection: "Input", sectionIdx: 0, cardTitle: "Microphone Input", setting: "Voice Threshold", keywords: "mic gate vad db sensitivity"},
			{subsection: "Input", sectionIdx: 0, cardTitle: "Microphone Input", setting: "Release Hold Delay", keywords: "mic gate release ms"},
			{subsection: "Input", sectionIdx: 0, cardTitle: "OBS Mic Mute Sync", setting: "OBS Mic Mute Sync", keywords: "obs mute sync source microphone"},
			{subsection: "Output", sectionIdx: 1, cardTitle: "Audio Output Device", setting: "Output", priority: 2},
			{subsection: "Output", sectionIdx: 1, cardTitle: "Audio Output Device", setting: "Output Device", keywords: "speakers headphones playback wasapi vb-cable audio device"},
			{subsection: "Output", sectionIdx: 1, cardTitle: "Audio Output Device", setting: "Additional Audio Outputs", keywords: "extra outputs headphones private audio routing"},
			{subsection: "Output", sectionIdx: 1, cardTitle: "3D Audience Spatial Audio (Headphones)", setting: "3D Audience Spatial Audio (Headphones)", keywords: "spatial hrtf binaural headphones stage width distance ambience"},
			{subsection: "Sounds & Alerts", sectionIdx: 2, cardTitle: "Sounds & Alert Chimes", setting: "Sounds & Alerts", priority: 2},
			{subsection: "Sounds & Alerts", sectionIdx: 2, cardTitle: "Sounds & Alert Chimes", setting: "Sounds & Alert Chimes", keywords: "chime alert sound wav mp3"},
			{subsection: "Sounds & Alerts", sectionIdx: 2, cardTitle: "Sounds & Alert Chimes", setting: "Offline / Auto-AFK Fallback Chime", keywords: "afk chime alert sound"},
			{subsection: "Sounds & Alerts", sectionIdx: 2, cardTitle: "Sounds & Alert Chimes", setting: "Wake Phrase Activation Beep", keywords: "wake beep sound"},
			{subsection: "Sounds & Alerts", sectionIdx: 2, cardTitle: "Sounds & Alert Chimes", setting: "Chat Translation Notification Chime", keywords: "translation chime sound"},
			{subsection: "Sounds & Alerts", sectionIdx: 2, cardTitle: "Sounds & Alert Chimes", setting: "Play alert sound on ignored mention", keywords: "mention alert chime sound"},
		})

	case v.ttsTabItem:
		if !v.ttsEnabled {
			return
		}
		emit([]declSearchItem{
			{subsection: "Voice & Output Mode", sectionIdx: 0, cardTitle: "Global Default Voice", setting: "Voice & Output Mode", priority: 2},
			{subsection: "Voice & Output Mode", sectionIdx: 0, cardTitle: "Global Default Voice", setting: "Global Default Voice", keywords: "narrator voice speed pitch semitones default"},
			{subsection: "Voice & Output Mode", sectionIdx: 0, cardTitle: "TTS Output Mode & Auto-AFK", setting: "Output Mode", keywords: "always on auto afk idle mode"},
			{subsection: "Voice & Output Mode", sectionIdx: 0, cardTitle: "TTS Output Mode & Auto-AFK", setting: "Auto-AFK Timeout", keywords: "idle timeout seconds"},
			{subsection: "Mic Gate", sectionIdx: 1, cardTitle: "Microphone Voice Activity Gate & Ducking", setting: "Mic Gate", priority: 2},
			{subsection: "Mic Gate", sectionIdx: 1, cardTitle: "Microphone Voice Activity Gate & Ducking", setting: "Mic VAD Gate Mode", keywords: "duck pause microphone speaking"},
			{subsection: "Mic Gate", sectionIdx: 1, cardTitle: "Microphone Voice Activity Gate & Ducking", setting: "Ducked TTS Volume", keywords: "ducking volume percent"},
			{subsection: "Performance & Impact", sectionIdx: 2, cardTitle: "TTS Hardware Presets & Impact", setting: "Performance & Impact", priority: 2},
			{subsection: "Performance & Impact", sectionIdx: 2, cardTitle: "TTS Hardware Presets & Impact", setting: "Performance Preset", keywords: "fast lean balanced gpu directml ram vram hardware preset"},
			{subsection: "Model Packs & Tuning", sectionIdx: 3, cardTitle: "Voice Model Packs & Downloads", setting: "Model Packs & Tuning", priority: 2},
			{subsection: "Model Packs & Tuning", sectionIdx: 3, cardTitle: "Voice Model Packs & Downloads", setting: "Kokoro-82M Compute Mode", keywords: "gpu directml cuda cpu low ram faster acceleration"},
			{subsection: "Model Packs & Tuning", sectionIdx: 3, cardTitle: "Voice Model Packs & Downloads", setting: "Enabled Voice Model Packs", keywords: "kokoro supertonic piper matcha download voices"},
			{subsection: "Model Packs & Tuning", sectionIdx: 3, cardTitle: "Voice Model Packs & Downloads", setting: "CPU Threads", keywords: "threads tuning performance"},
			{subsection: "Model Packs & Tuning", sectionIdx: 3, cardTitle: "Voice Model Packs & Downloads", setting: "Idle Model Auto-Unload", keywords: "ram unload memory idle"},
			{subsection: "Model Packs & Tuning", sectionIdx: 3, cardTitle: "Voice Model Packs & Downloads", setting: "Check for Voice Updates", keywords: "update voice models"},
			{subsection: "Voice Blender", sectionIdx: 4, cardTitle: "Voice Blender", setting: "Voice Blender", priority: 2, keywords: "blend custom voice mix pitch semitones kokoro supertonic"},
			{subsection: "Voice Blender", sectionIdx: 4, cardTitle: "Saved Custom Voices", setting: "Saved Custom Voices", keywords: "saved blend custom voice delete edit"},
		})

	case v.speechRecTabItem:
		if !v.voiceDetectionEnabled {
			return
		}
		emit([]declSearchItem{
			{subsection: "Whisper Engine", sectionIdx: 0, cardTitle: "Whisper Speech Recognition Engine", setting: "Whisper Engine", priority: 2},
			{subsection: "Whisper Engine", sectionIdx: 0, cardTitle: "Whisper Speech Recognition Engine", setting: "Whisper Model", keywords: "stt speech recognition turbo tiny base small"},
			{subsection: "Whisper Engine", sectionIdx: 0, cardTitle: "Whisper Speech Recognition Engine", setting: "Compute Device", keywords: "vulkan gpu igpu dgpu cpu whisper"},
			{subsection: "Whisper Engine", sectionIdx: 0, cardTitle: "Whisper Speech Recognition Engine", setting: "VAD Phrase Pause", keywords: "silence pause ms"},
			{subsection: "Wake Phrase & Commands", sectionIdx: 1, cardTitle: "Wake Phrase & Bot Voice Commands", setting: "Wake Phrase & Commands", priority: 2},
			{subsection: "Wake Phrase & Commands", sectionIdx: 1, cardTitle: "Wake Phrase & Bot Voice Commands", setting: "Wake Phrase", keywords: "wake word trigger voice commands"},
			{subsection: "Wake Phrase & Commands", sectionIdx: 1, cardTitle: "Wake Phrase & Bot Voice Commands", setting: "Bot / Response Voice", keywords: "response voice output"},
			{subsection: "Languages & Last Heard", sectionIdx: 2, cardTitle: "Spoken Languages & Recent Transcript", setting: "Spoken Languages", priority: 2, keywords: "stt language spoken last heard"},
			{subsection: "Vocabulary & Accuracy", sectionIdx: 3, cardTitle: "Vocabulary & Spelling Accuracy", setting: "Custom Vocabulary", priority: 2, keywords: "prompt vocabulary terms aliases spelling corrections"},
		})

	case v.voiceSubtitlesTabItem:
		if !v.voiceSubtitlesEnabled {
			return
		}
		emit([]declSearchItem{
			{subsection: "Subtitles", sectionIdx: 0, cardTitle: "OBS Display Languages (Configured Target List)", setting: "Subtitles", priority: 2},
			{subsection: "Subtitles", sectionIdx: 0, cardTitle: "OBS Display Languages (Configured Target List)", setting: "Display Languages", keywords: "subtitle languages translate obs cc"},
			{subsection: "Subtitles", sectionIdx: 0, cardTitle: "Subtitle Display & Live Preview", setting: "Overlay Position & Layout", keywords: "position alignment fade scale max lines provisional captions"},
		})

	case v.rulesTabItem:
		if !v.ttsEnabled {
			return
		}
		emit([]declSearchItem{
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Chat Rules", priority: 2},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Speak Chatter Names (e.g. 'User says...')", keywords: "names username"},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Naturalize Usernames (CamelCase / snake_case)", keywords: "naturalize username"},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Coalesce Same-Speaker Delay", keywords: "consecutive speaker seconds"},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Speak Emotes & Emojis", keywords: "emotes emoji deduplicate prefix"},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Strip Twitch Emote Prefixes", keywords: "strip twitch emote prefixes"},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Suppress Copypasta Waves", keywords: "copypasta spam duplicate words"},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Strip Zalgo Combining Marks", keywords: "strip zalgo glitch combining marks unicode"},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Strip Braille & ASCII Symbol Art", keywords: "strip braille ascii symbol art spam"},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "@ Mentions & Replies", keywords: "mentions replies ignore"},
			{subsection: "Chat Rules", sectionIdx: 0, cardTitle: "Chat Rules (Global Defaults)", setting: "Allow @ mentions to broadcaster", keywords: "broadcaster streamer mention reply"},
			{subsection: "Auto-Voices", sectionIdx: 1, cardTitle: "Auto-Assigned Chatter Voices", setting: "Auto-Voices", priority: 2},
			{subsection: "Auto-Voices", sectionIdx: 1, cardTitle: "Auto-Assigned Chatter Voices", setting: "Assign Consistent Random Voices to Chatters", keywords: "hash chatter voices smart gender permitted voices auto blend"},
			{subsection: "Bot Filtering", sectionIdx: 2, cardTitle: "Bot Filters", setting: "Bot Filtering", priority: 2},
			{subsection: "Bot Filtering", sectionIdx: 2, cardTitle: "Bot Filters", setting: "Ignore Known Stream Bots (Nightbot, StreamElements, Fossabot, etc.)", keywords: "bot filter known bots"},
			{subsection: "Bot Filtering", sectionIdx: 2, cardTitle: "Bot Filters", setting: "Ignore Broadcaster / Streamer Self-Chat (skip reading your own chat messages aloud)", keywords: "broadcaster self chat ignore streamer"},
			{subsection: "Bot Filtering", sectionIdx: 2, cardTitle: "Bot Filters", setting: "Custom Bot Usernames", keywords: "custom bots ignore list"},
			{subsection: "Safety & Hotkeys", sectionIdx: 3, cardTitle: "Streamer Safety & Blocklist", setting: "Safety & Hotkeys", priority: 2},
			{subsection: "Safety & Hotkeys", sectionIdx: 3, cardTitle: "Streamer Safety & Blocklist", setting: "Emergency Panic Mute Hotkey", keywords: "hotkey shortcut panic mute stop"},
			{subsection: "Safety & Hotkeys", sectionIdx: 3, cardTitle: "Streamer Safety & Blocklist", setting: "TTS Output Mode Toggle Hotkey", keywords: "hotkey toggle mode afk"},
			{subsection: "Safety & Hotkeys", sectionIdx: 3, cardTitle: "Streamer Safety & Blocklist", setting: "Block Default Bad Words", keywords: "profanity slur blocklist safety filter"},
			{subsection: "Safety & Hotkeys", sectionIdx: 3, cardTitle: "Streamer Safety & Blocklist", setting: "Custom Blocked Words", keywords: "block word profanity filter"},
		})

	case v.translationTabItem:
		if !v.translationEnabled && !v.voiceSubtitlesEnabled {
			return
		}
		emit([]declSearchItem{
			{subsection: "Providers & Cache", sectionIdx: 0, cardTitle: "Shared Translation Service (Providers, Failover & Cache)", setting: "Providers & Cache", priority: 2},
			{subsection: "Providers & Cache", sectionIdx: 0, cardTitle: "Shared Translation Service (Providers, Failover & Cache)", setting: "Translation Routing & Provider Chain", keywords: "mymemory google deepl libretranslate ollama local llm api key failover"},
			{subsection: "Providers & Cache", sectionIdx: 0, cardTitle: "Shared Translation Service (Providers, Failover & Cache)", setting: "Sentence Cache & Test Translation", keywords: "cache clear test translation"},
		})
		if v.translationEnabled {
			emit([]declSearchItem{
				{subsection: "Target Language", sectionIdx: 1, cardTitle: "Incoming Chat Translation (Target Language & Detection)", setting: "Target Language", priority: 2},
				{subsection: "Target Language", sectionIdx: 1, cardTitle: "Incoming Chat Translation (Target Language & Detection)", setting: "Chat Target Language", keywords: "target language foreign detection sensitivity"},
				{subsection: "Target Language", sectionIdx: 1, cardTitle: "Incoming Chat Translation (Target Language & Detection)", setting: "Ignored Phrases (Never Translate)", keywords: "ignore phrase skip translation"},
			})
		}

	case v.obsTabItem:
		emit([]declSearchItem{
			{subsection: "Core Overlays", sectionIdx: 0, cardTitle: "OBS Browser Source Overlays", setting: "Core Overlays", priority: 2},
			{subsection: "Core Overlays", sectionIdx: 0, cardTitle: "OBS Browser Source Overlays", setting: "OBS Browser Source Overlays", keywords: "obs unified canvas individual browser source tts chat subtitles tiktok likes popup ticker overlay"},
			{subsection: "Core Overlays", sectionIdx: 0, cardTitle: "OBS Browser Source Overlays", setting: "Overlay URL Host & LAN Masking", keywords: "lan ip reveal mask overlay url"},
			{subsection: "Stream Deck & API", sectionIdx: 1, cardTitle: "Stream Deck & Control API", setting: "Stream Deck & API", priority: 2},
			{subsection: "Stream Deck & API", sectionIdx: 1, cardTitle: "Stream Deck & Control API", setting: "External Control API & Elgato Stream Deck", keywords: "websocket ws rest api stream deck poundcontrol"},
			{subsection: "Stream Deck & API", sectionIdx: 1, cardTitle: "Stream Deck & Control API", setting: "Auth Token", keywords: "obs token secret bearer keyring auth"},
			{subsection: "Stream Deck & API", sectionIdx: 1, cardTitle: "Stream Deck & Control API", setting: "Listen On & Port", keywords: "host bind port network lan 0.0.0.0 localhost"},
		})

	case v.logsTabItem:
		if v.loggingEnabled {
			emit([]declSearchItem{
				{subsection: "Event Logs", sectionIdx: 0, cardTitle: "Log Retention Policy", setting: "Event Logs", priority: 2},
				{subsection: "Event Logs", sectionIdx: 0, cardTitle: "Log Retention Policy", setting: "Event Log Retention & Storage", keywords: "sqlite database retention compact prune"},
			})
		}
		emit([]declSearchItem{
			{subsection: "Backups & Recovery", sectionIdx: 1, cardTitle: "Backup, Restore & Migration", setting: "Backups & Recovery", priority: 2},
			{subsection: "Backups & Recovery", sectionIdx: 1, cardTitle: "Backup, Restore & Migration", setting: "Export & Import Backup (.zip)", keywords: "backup restore migration zip snapshot"},
			{subsection: "Backups & Recovery", sectionIdx: 1, cardTitle: "Local Storage & Automatic Protection", setting: "Inspect & Roll Back Snapshots", keywords: "schema snapshot rollback"},
		})

	case v.remoteTabItem:
		emit([]declSearchItem{
			{subsection: "Connection", sectionIdx: 0, cardTitle: "Remote Worker Connection", setting: "Connection", priority: 2},
			{subsection: "Connection", sectionIdx: 0, cardTitle: "Remote Worker Connection", setting: "Enable Remote Processing Worker", keywords: "remote worker lan gpu offload server url scan lan auth token"},
			{subsection: "Offload & Fallback", sectionIdx: 1, cardTitle: "Offload Subsystems & Offline Fallback", setting: "Offload & Fallback", priority: 2},
			{subsection: "Offload & Fallback", sectionIdx: 1, cardTitle: "Offload Subsystems & Offline Fallback", setting: "Offload TTS / STT / Translation", keywords: "offload fallback local remote"},
			{subsection: "Server & Model State", sectionIdx: 2, cardTitle: "Server & Model State", setting: "Server & Model State", priority: 2, keywords: "sync models updates vram gpu telemetry"},
		})

	case v.pluginsTabItem:
		emit([]declSearchItem{
			{subsection: "Plugins", sectionIdx: -1, cardTitle: "", setting: "Installed & Curated Plugins", priority: 2, keywords: "plugins wasm native crowddj curated trust approve"},
		})

	case v.twitchSettingsItem:
		emit([]declSearchItem{
			{subsection: "Connection & Read Rules", sectionIdx: 0, cardTitle: "", setting: "Connection & Read Rules", priority: 2},
			{subsection: "Connection & Read Rules", sectionIdx: 0, cardTitle: "", setting: "Twitch Channel & OAuth", keywords: "twitch login connect irc eventsub"},
		})
		if v.ttsEnabled {
			emit([]declSearchItem{
				{subsection: "Connection & Read Rules", sectionIdx: 0, cardTitle: "", setting: "Role Gated", keywords: "twitch role gated subscriber vip moderator follower read mode"},
				{subsection: "Features & Alerts", sectionIdx: 1, cardTitle: "", setting: "Features & Alerts", priority: 2},
				{subsection: "Features & Alerts", sectionIdx: 1, cardTitle: "", setting: "Channel Point Redemptions & Alerts", keywords: "twitch channel point reward bits cheers subs follows raids"},
				{subsection: "Voice & Filter Overrides", sectionIdx: 2, cardTitle: "", setting: "Voice & Filter Overrides", priority: 2, keywords: "twitch voice override chat rules translation"},
			})
		}

	case v.youtubeSettingsItem:
		emit([]declSearchItem{
			{subsection: "Connection", sectionIdx: 0, cardTitle: "", setting: "Connection", priority: 2},
			{subsection: "Connection", sectionIdx: 0, cardTitle: "", setting: "YouTube Channel & OAuth", keywords: "youtube live chat channel oauth"},
		})
		if v.ttsEnabled {
			emit([]declSearchItem{
				{subsection: "Read Rules", sectionIdx: 1, cardTitle: "", setting: "Read Rules", priority: 2, keywords: "youtube role gated read mode"},
				{subsection: "Notifications", sectionIdx: 2, cardTitle: "", setting: "Notifications", priority: 2, keywords: "youtube super chat super sticker membership alerts"},
				{subsection: "Overrides", sectionIdx: 3, cardTitle: "", setting: "Overrides", priority: 2, keywords: "youtube voice override chat rules"},
			})
		}

	case v.tiktokSettingsItem:
		emit([]declSearchItem{
			{subsection: "Connection", sectionIdx: 0, cardTitle: "", setting: "Connection", priority: 2},
			{subsection: "Connection", sectionIdx: 0, cardTitle: "", setting: "TikTok Username & EulerStream", keywords: "tiktok live username eulerstream"},
			{subsection: "Outbound Chat", sectionIdx: 1, cardTitle: "", setting: "Outbound Chat", priority: 2, keywords: "tiktok outbound chat tikfinity webhook"},
		})
		if v.ttsEnabled {
			emit([]declSearchItem{
				{subsection: "Read Rules", sectionIdx: 2, cardTitle: "", setting: "Read Rules", priority: 2, keywords: "tiktok role gated read mode"},
				{subsection: "Notifications", sectionIdx: 3, cardTitle: "", setting: "Notifications", priority: 2, keywords: "tiktok gifts likes follows shares alerts"},
				{subsection: "Overrides", sectionIdx: 4, cardTitle: "", setting: "Overrides", priority: 2, keywords: "tiktok voice override chat rules"},
			})
		}

	case v.kickSettingsItem:
		emit([]declSearchItem{
			{subsection: "Connection", sectionIdx: 0, cardTitle: "", setting: "Connection", priority: 2},
			{subsection: "Connection", sectionIdx: 0, cardTitle: "", setting: "Kick Channel & OAuth", keywords: "kick live chat channel oauth"},
		})
		if v.ttsEnabled {
			emit([]declSearchItem{
				{subsection: "Read Rules", sectionIdx: 1, cardTitle: "", setting: "Read Rules", priority: 2, keywords: "kick role gated read mode"},
				{subsection: "Notifications", sectionIdx: 2, cardTitle: "", setting: "Notifications", priority: 2, keywords: "kick subs gifted hosts alerts"},
				{subsection: "Overrides", sectionIdx: 3, cardTitle: "", setting: "Overrides", priority: 2, keywords: "kick voice override chat rules"},
			})
		}
	}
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
	if (card == v.voiceDetectionCard || card == v.speechWakeCard || card == v.speechLangCard) && !v.voiceDetectionEnabled {
		return true
	}
	if card == v.chatTranslationLangCard && !v.translationEnabled {
		return true
	}
	if !v.ttsEnabled {
		if card == v.globalVoiceCard || card == v.ttsOutputModeCard || card == v.micGateCard {
			return true
		}
		if v.voiceBlender != nil && (card == v.voiceBlender.createCard || card == v.voiceBlender.savedCard) {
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

	case *widget.Accordion:
		for _, item := range co.Items {
			if item == nil {
				continue
			}
			v.walkSettingsSearchTree(item.Detail, ctx)
		}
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
	addIf("system tray", "minimize tray background close hide notification area startup minimized")
	addIf("keep in system tray", "minimize tray close hide background notification area")
	addIf("start minimized", "tray startup launch minimized --minimized")
	addIf("panic", "hotkey shortcut mute esc stop")
	addIf("tts mode", "hotkey shortcut cycle auto idle mute")
	addIf("websocket", "obs overlay api token port host lan dual pc")
	addIf("overlay host", "lan dual pc network ip browser source")
	addIf("tiktok live likes", "tiktok likes counter feed heart tap obs chat overlay")
	addIf("tiktok likes display", "tiktok likes popup ticker bottom compact feed rows heart tap obs chat overlay")
	addIf("events & likes bar", "summary banner position top bottom likes counter obs chat overlay")
	addIf("chat scroll direction", "scroll up down newest top bottom order obs chat overlay")
	addIf("default chat scroll direction", "log window live log scroll up down newest top bottom order")
	addIf("default alerts summary position", "log window live log alerts summary banner top bottom")
	addIf("group consecutive messages", "combine stack repeat same user name icons chat overlay logs")
	addIf("platform badge", "platform icon logo svg badge tag chat overlay")
	addIf("user avatars", "user icons profile picture avatar pfp chat overlay logs")
	addIf("chatter's platform name color", "user chat color username color twitch kick")
	addIf("color message background by platform", "platform row background color twitch youtube kick tiktok chat overlay logs")
	addIf("colorize by event type", "event colors per-platform positive actionable follow sub cheer super chat raid redemption streak like moderation logs")
	addIf("log appearance", "colorize logs log colors avatars badges platform background event type")
	addIf("stream deck", "elgato poundcontrol plugin integration")
	addIf("poundcontrol", "watch wear os stream deck integration")
	addIf("microphone gate", "mic ducking threshold release auto duck")
	addIf("microphone input", "mic input shared audio capture device level meter")
	addIf("audio output device", "speaker playback wasapi virtual cable headset output")
	addIf("3d audience spatial audio", "spatial audio 3d binaural headphones hrtf audience stage width distance room ambience pan")
	addIf("sounds & alert", "chime alert beep notification wake offline sound wav mp3")
	addIf("offline / auto-afk fallback", "alert sound chime fallback")
	addIf("wake phrase activation beep", "wake word wake beep chirp voice command chime")
	addIf("chat translation notification chime", "translation chime sound cue")
	addIf("ignored-mention alert", "mention alert chime")
	addIf("whisper", "stt speech to text speech recognition cc subtitles")
	addIf("wake phrase", "wake word voice command trigger stt speech recognition")
	addIf("subtitles", "cc captions closed captions obs overlay")
	addIf("bad words", "profanity swear filter safety")
	addIf("zalgo", "unicode glitches spam")
	addIf("ascii", "braille art spam")
	addIf("copypasta", "duplicate spam repeat")
	addIf("backup", "export import restore json zip recovery")
	addIf("retention", "sqlite database cleanup prune logs")
	addIf("coalesce", "username repeat consecutive")
	addIf("@ mention", "reply mentions at")
	addIf("voice blender", "custom voice blend mix interpolate style vector kokoro supertonic")
	addIf("saved custom voices", "custom voice blend kokoro supertonic")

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
