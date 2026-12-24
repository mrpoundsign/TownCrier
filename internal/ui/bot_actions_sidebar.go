package ui

import (
	"image/color"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type actionSearchEntry struct {
	widget.Entry
	onKeyEscape func()
}

func newActionSearchEntry() *actionSearchEntry {
	return newActionSearchEntryWithPlaceholder("Search actions...")
}

func newActionSearchEntryWithPlaceholder(placeholder string) *actionSearchEntry {
	e := &actionSearchEntry{}
	e.ExtendBaseWidget(e)
	e.SetPlaceHolder(placeholder)
	return e
}

func (e *actionSearchEntry) TypedKey(ev *fyne.KeyEvent) {
	if ev != nil && ev.Name == fyne.KeyEscape && e.onKeyEscape != nil {
		e.onKeyEscape()
		return
	}
	e.Entry.TypedKey(ev)
}

func actionMatchesSearch(a config.BotActionDef, hasNamedGroups bool, query string) bool {
	if strings.TrimSpace(query) == "" {
		return true
	}
	group := strings.TrimSpace(a.Group)
	if group == "" && hasNamedGroups {
		group = "Ungrouped"
	}
	haystack := strings.Join([]string{a.Name, group, a.ID}, " ")
	return matchesAllSearchWords(haystack, query)
}

// actionSidebarRow renders either a flush-left collapsible category header or an indented
// selectable action item inside the Bot -> Actions & Sub-Actions left sidebar.
type actionSidebarRow struct {
	widget.BaseWidget

	isCategory bool
	expanded   bool
	selected   bool
	enabled    bool
	dotColor   color.Color
	title      string
	badge      string
	hovered    bool
	onTap      func()
}

var (
	_ fyne.Tappable     = (*actionSidebarRow)(nil)
	_ desktop.Hoverable = (*actionSidebarRow)(nil)
)

// botSidebarRowModel is the lightweight data model rendered by recycled actionSidebarRow templates
// inside VirtualList-backed Bot master-detail sidebars.
type botSidebarRowModel struct {
	isCategory bool
	expanded   bool
	selected   bool
	enabled    bool
	dotColor   color.Color
	title      string
	badge      string
	onTap      func()
}

// SetRow updates an existing actionSidebarRow in-place for VirtualList template recycling.
func (r *actionSidebarRow) SetRow(m botSidebarRowModel) {
	changed := r.isCategory != m.isCategory ||
		r.expanded != m.expanded ||
		r.selected != m.selected ||
		r.enabled != m.enabled ||
		r.dotColor != m.dotColor ||
		r.title != m.title ||
		r.badge != m.badge
	r.isCategory = m.isCategory
	r.expanded = m.expanded
	r.selected = m.selected
	r.enabled = m.enabled
	r.dotColor = m.dotColor
	r.title = m.title
	r.badge = m.badge
	r.onTap = m.onTap
	if changed {
		r.hovered = false
		r.Refresh()
	}
}

func newRecyclableSidebarRow() *actionSidebarRow {
	r := &actionSidebarRow{}
	r.ExtendBaseWidget(r)
	return r
}

func (r *actionSidebarRow) Tapped(_ *fyne.PointEvent) {
	if r.onTap != nil {
		r.onTap()
	}
}

func (r *actionSidebarRow) MouseIn(_ *desktop.MouseEvent) {
	if !r.hovered {
		r.hovered = true
		r.Refresh()
	}
}

func (r *actionSidebarRow) MouseMoved(_ *desktop.MouseEvent) {}

func (r *actionSidebarRow) MouseOut() {
	if r.hovered {
		r.hovered = false
		r.Refresh()
	}
}

func (r *actionSidebarRow) MinSize() fyne.Size {
	r.ExtendBaseWidget(r)
	if r.isCategory {
		return fyne.NewSize(160, 26)
	}
	return fyne.NewSize(160, 22)
}

func (r *actionSidebarRow) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(color.Transparent)
	bg.CornerRadius = 5
	bg.StrokeWidth = 1

	accent := canvas.NewRectangle(color.Transparent)
	accent.CornerRadius = 1.5

	guide := canvas.NewRectangle(color.Transparent)

	prefix := canvas.NewText("", colorSlateMuted)
	title := canvas.NewText(r.title, colorChromeWhite)
	badge := canvas.NewText(r.badge, colorDisabledSlate)

	rend := &actionSidebarRowRenderer{
		row:    r,
		bg:     bg,
		accent: accent,
		guide:  guide,
		prefix: prefix,
		title:  title,
		badge:  badge,
	}
	rend.sync()
	return rend
}

type actionSidebarRowRenderer struct {
	row    *actionSidebarRow
	bg     *canvas.Rectangle
	accent *canvas.Rectangle
	guide  *canvas.Rectangle
	prefix *canvas.Text
	title  *canvas.Text
	badge  *canvas.Text
}

func (rend *actionSidebarRowRenderer) sync() {
	r := rend.row
	rend.title.Text = r.title
	rend.badge.Text = r.badge

	if r.isCategory {
		rend.guide.FillColor = color.Transparent
		rend.accent.FillColor = color.Transparent
		if r.hovered {
			rend.bg.FillColor = colorHoverSurface
			rend.bg.StrokeColor = colorCardBorder
		} else {
			rend.bg.FillColor = colorCardHeader
			rend.bg.StrokeColor = colorCardHeaderSep
		}
		if r.expanded {
			rend.prefix.Text = "v"
			rend.prefix.Color = colorSkySoft
		} else {
			rend.prefix.Text = ">"
			rend.prefix.Color = colorSlateMuted
		}
		rend.prefix.TextSize = 12
		rend.prefix.TextStyle = fyne.TextStyle{Bold: true}
		rend.title.TextSize = 12.5
		rend.title.TextStyle = fyne.TextStyle{Bold: true}
		rend.title.Color = colorChromeWhite
		rend.badge.TextSize = 10.5
		rend.badge.Color = colorDisabledSlate
		return
	}

	// Indented action item row (smaller font than category header).
	rend.guide.FillColor = colorCardHeaderSep
	switch {
	case r.selected:
		rend.bg.FillColor = colorRailActiveBg
		rend.bg.StrokeColor = colorRailActiveBorder
		rend.accent.FillColor = colorSkyBlue
		rend.title.Color = colorChromeWhite
		rend.title.TextStyle = fyne.TextStyle{Bold: true}
	case r.hovered:
		rend.bg.FillColor = colorSlateSurface
		rend.bg.StrokeColor = color.Transparent
		rend.accent.FillColor = color.Transparent
		rend.title.Color = colorChromeWhite
		rend.title.TextStyle = fyne.TextStyle{}
	default:
		rend.bg.FillColor = color.Transparent
		rend.bg.StrokeColor = color.Transparent
		rend.accent.FillColor = color.Transparent
		if r.enabled {
			rend.title.Color = colorSlateMuted
		} else {
			rend.title.Color = colorDisabledSlate
		}
		rend.title.TextStyle = fyne.TextStyle{}
	}
	switch {
	case r.dotColor != nil:
		rend.prefix.Text = "●"
		rend.prefix.Color = r.dotColor
	case r.enabled:
		rend.prefix.Text = "●"
		rend.prefix.Color = colorSuccessGreen
	default:
		rend.prefix.Text = "○"
		rend.prefix.Color = colorDisabledSlate
	}
	rend.prefix.TextSize = 8.5
	rend.prefix.TextStyle = fyne.TextStyle{}
	rend.title.TextSize = 11
	rend.badge.TextSize = 10
	rend.badge.Color = colorDisabledSlate
}

func fitActionSidebarText(txt *canvas.Text, full string, maxW float32) {
	if maxW <= 0 || full == "" {
		txt.Text = full
		return
	}
	if fyne.MeasureText(full, txt.TextSize, txt.TextStyle).Width <= maxW {
		txt.Text = full
		return
	}
	runes := []rune(full)
	const ellipsis = "…"
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cand := string(runes[:mid]) + ellipsis
		if fyne.MeasureText(cand, txt.TextSize, txt.TextStyle).Width <= maxW {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo <= 0 {
		txt.Text = ellipsis
		return
	}
	txt.Text = string(runes[:lo]) + ellipsis
}

func (rend *actionSidebarRowRenderer) Layout(size fyne.Size) {
	r := rend.row
	if r.isCategory {
		rend.bg.Move(fyne.NewPos(0, 1))
		rend.bg.Resize(fyne.NewSize(size.Width, max(size.Height-2, 1)))
		rend.guide.Resize(fyne.NewSize(0, 0))
		rend.accent.Resize(fyne.NewSize(0, 0))

		pMin := rend.prefix.MinSize()
		bMin := rend.badge.MinSize()

		rend.prefix.Move(fyne.NewPos(6, (size.Height-pMin.Height)/2))
		rend.prefix.Resize(pMin)

		badgeRightPad := float32(8)
		badgeX := max(size.Width-bMin.Width-badgeRightPad, 40)
		rend.badge.Move(fyne.NewPos(badgeX, (size.Height-bMin.Height)/2))
		rend.badge.Resize(bMin)

		titleX := float32(20)
		titleW := max(badgeX-titleX-6, 20)
		fitActionSidebarText(rend.title, r.title, titleW)
		tMin := rend.title.MinSize()
		rend.title.Move(fyne.NewPos(titleX, (size.Height-tMin.Height)/2))
		rend.title.Resize(fyne.NewSize(titleW, tMin.Height))
		return
	}

	// Indented child row with subtle vertical guide rail on the left.
	const indentX float32 = 16
	rend.guide.Move(fyne.NewPos(9, 0))
	rend.guide.Resize(fyne.NewSize(1, size.Height))

	rend.bg.Move(fyne.NewPos(indentX, 1))
	rend.bg.Resize(fyne.NewSize(max(size.Width-indentX, 1), max(size.Height-2, 1)))

	rend.accent.Move(fyne.NewPos(indentX+1, 4))
	rend.accent.Resize(fyne.NewSize(2.5, max(size.Height-8, 4)))

	pMin := rend.prefix.MinSize()
	bMin := rend.badge.MinSize()

	rend.prefix.Move(fyne.NewPos(indentX+7, (size.Height-pMin.Height)/2))
	rend.prefix.Resize(pMin)

	badgeRightPad := float32(8)
	badgeX := max(size.Width-bMin.Width-badgeRightPad, indentX+40)
	rend.badge.Move(fyne.NewPos(badgeX, (size.Height-bMin.Height)/2))
	rend.badge.Resize(bMin)

	titleX := indentX + 18
	titleW := max(badgeX-titleX-6, 20)
	fitActionSidebarText(rend.title, r.title, titleW)
	tMin := rend.title.MinSize()
	rend.title.Move(fyne.NewPos(titleX, (size.Height-tMin.Height)/2))
	rend.title.Resize(fyne.NewSize(titleW, tMin.Height))
}

func (rend *actionSidebarRowRenderer) MinSize() fyne.Size {
	return rend.row.MinSize()
}

func (rend *actionSidebarRowRenderer) Refresh() {
	rend.sync()
	if sz := rend.row.Size(); !sz.IsZero() {
		rend.Layout(sz)
	}
	rend.bg.Refresh()
	rend.accent.Refresh()
	rend.guide.Refresh()
	rend.prefix.Refresh()
	rend.title.Refresh()
	rend.badge.Refresh()
}

func (r *actionSidebarRow) ResetHover() {
	if r != nil && r.hovered {
		r.hovered = false
		r.Refresh()
	}
}

func (rend *actionSidebarRowRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{
		rend.guide,
		rend.bg,
		rend.accent,
		rend.prefix,
		rend.title,
		rend.badge,
	}
}

func (rend *actionSidebarRowRenderer) Destroy() {}
