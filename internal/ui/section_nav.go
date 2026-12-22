package ui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// panelSection pairs a human-readable quick-jump label with a target CanvasObject inside a scrollable panel.
// When FillHeight is true on a paged panel, Target is mounted directly to fill the full viewport height
// (for split master-detail views) instead of being wrapped in a VBox/VScroll.
type panelSection struct {
	Label      string
	Target     fyne.CanvasObject
	FillHeight bool
}

// sectionedPanel pairs a compact top section jump bar with a width-clamped vertical scroll container.
type sectionedPanel struct {
	root        *fyne.Container
	scroll      *container.Scroll
	bodySlot    *fyne.Container
	railWrap    *fyne.Container
	railBorder  *fyne.Container
	railCapsule *fyne.Container
	railBox     *fyne.Container
	pageHolder  *fyne.Container
	sections    []panelSection
	buttons     []*widget.Button
	accentBars  []*canvas.Rectangle
	rowWraps    []fyne.CanvasObject
	activeIdx   int
	paged       bool
	OnChanged   func(int)
}

// newSectionedPanelVScroll wraps content in a width-clamped vertical scroll container paired with
// a pinned horizontal quick-jump section bar that scrolls directly to visible sections.
func newSectionedPanelVScroll(content fyne.CanvasObject, sections []panelSection) *sectionedPanel {
	return buildSectionedPanel(content, sections, false)
}

// newPagedSectionPanel renders one section/page at a time under a sleek top segmented view bar
// so tall Settings tabs fit cleanly inside a single viewport without bottom scroll slicing.
func newPagedSectionPanel(sections []panelSection) *sectionedPanel {
	return buildSectionedPanel(nil, sections, true)
}

func buildSectionedPanel(content fyne.CanvasObject, sections []panelSection, paged bool) *sectionedPanel {
	var pageHolder *fyne.Container
	var bodySlot *fyne.Container
	scrollContent := content
	if paged {
		pageHolder = container.NewVBox()
		scrollContent = pageHolder
	}
	scroll := newPanelVScroll(scrollContent)
	var bodyObj fyne.CanvasObject = scroll
	if paged {
		bodySlot = container.NewStack(scroll)
		bodyObj = bodySlot
	}
	railBox := container.NewHBox()
	buttons := make([]*widget.Button, len(sections))
	accentBars := make([]*canvas.Rectangle, len(sections))
	rowWraps := make([]fyne.CanvasObject, len(sections))

	sp := &sectionedPanel{
		scroll:     scroll,
		bodySlot:   bodySlot,
		railBox:    railBox,
		pageHolder: pageHolder,
		sections:   sections,
		buttons:    buttons,
		accentBars: accentBars,
		rowWraps:   rowWraps,
		activeIdx:  -1,
		paged:      paged,
	}

	for i, sec := range sections {
		idx := i
		bar := canvas.NewRectangle(color.Transparent)
		if paged {
			bar.SetMinSize(fyne.NewSize(20, 2.5))
		} else {
			bar.SetMinSize(fyne.NewSize(16, 2))
		}
		bar.CornerRadius = 1

		btn := widget.NewButton(sec.Label, func() {
			sp.ScrollTo(idx)
		})
		btn.Importance = widget.LowImportance
		buttons[i] = btn
		accentBars[i] = bar

		row := container.NewBorder(nil, bar, nil, nil, btn)
		rowWraps[i] = row
		railBox.Add(row)
	}

	scroll.OnScrolled = func(pos fyne.Position) {
		if !sp.paged {
			sp.syncActiveFromScroll(pos.Y)
		}
	}

	if paged {
		railContent := container.NewThemeOverride(railBox, sharedPagedSectionRailTheme)
		saveDot := canvas.NewRectangle(colorSuccessGreen)
		saveDot.CornerRadius = 3
		saveDot.SetMinSize(fyne.NewSize(6, 6))
		saveLbl := canvas.NewText("Changes save automatically", color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF})
		saveLbl.TextSize = 12
		autoSaveRow := container.NewHBox(container.NewCenter(saveDot), container.NewCenter(saveLbl))

		divider := canvas.NewRectangle(colorCardHeaderSep)
		divider.SetMinSize(fyne.NewSize(1, 1))
		topRow := container.NewBorder(nil, nil, railContent, autoSaveRow)
		strip := container.NewBorder(nil, divider, nil, nil, newPaddingBox(10, 2, 10, 0, topRow))
		sp.railBorder = strip
		sp.railWrap = container.NewStack(strip)
	} else {
		hdr := canvas.NewText("JUMP TO:", colorSkySoft)
		hdr.TextStyle = fyne.TextStyle{Bold: true}
		hdr.TextSize = 11.5
		railContent := container.NewHBox(
			container.NewCenter(hdr),
			container.NewThemeOverride(railBox, sharedSectionRailTheme),
		)
		railInner := newPaddingBox(12, 6, 12, 6, railContent)
		bg := canvas.NewRectangle(color.NRGBA{R: 0x11, G: 0x19, B: 0x2A, A: 0xFF})
		divider := canvas.NewRectangle(colorCardHeaderSep)
		divider.SetMinSize(fyne.NewSize(1, 1))
		barBody := container.NewStack(bg, railInner)
		sp.railWrap = container.NewBorder(nil, divider, nil, nil, barBody)
	}
	sp.root = container.New(&sectionedPanelLayout{
		body:     bodyObj,
		railWrap: sp.railWrap,
		minWidth: defaultPanelMinWidth,
	}, bodyObj, sp.railWrap)

	sp.SyncVisibility()
	return sp
}

type sectionedPanelLayout struct {
	body     fyne.CanvasObject
	railWrap fyne.CanvasObject
	minWidth float32
}

func (l *sectionedPanelLayout) Layout(_ []fyne.CanvasObject, size fyne.Size) {
	if l.body == nil {
		return
	}
	barH := float32(0)
	if l.railWrap != nil && l.railWrap.Visible() {
		barH = l.railWrap.MinSize().Height
		if barH > size.Height {
			barH = size.Height
		}
		l.railWrap.Move(fyne.NewPos(0, 0))
		l.railWrap.Resize(fyne.NewSize(size.Width, barH))
	}
	bodyH := max(float32(0), size.Height-barH)
	l.body.Move(fyne.NewPos(0, barH))
	l.body.Resize(fyne.NewSize(size.Width, bodyH))
}

func (l *sectionedPanelLayout) MinSize(_ []fyne.CanvasObject) fyne.Size {
	var minW, minH float32
	if l.body != nil {
		ms := l.body.MinSize()
		minW = ms.Width
		minH = ms.Height
	}
	if l.railWrap != nil && l.railWrap.Visible() {
		rms := l.railWrap.MinSize()
		minW = max(minW, rms.Width)
		minH += rms.Height
	}
	clampW := l.minWidth
	if clampW <= 0 {
		clampW = defaultPanelMinWidth
	}
	if minW > clampW {
		minW = clampW
	}
	return fyne.NewSize(minW, minH)
}

// Root returns the top-level CanvasObject containing the scroll pane and right-hand section rail.
func (sp *sectionedPanel) Root() fyne.CanvasObject {
	if sp == nil {
		return nil
	}
	return sp.root
}

// Scroll returns the underlying vertical scroll container.
func (sp *sectionedPanel) Scroll() *container.Scroll {
	if sp == nil {
		return nil
	}
	return sp.scroll
}

// ScrollTo scrolls the left pane (or activates the target page when paged) so the section at idx sits at the top.
func (sp *sectionedPanel) ScrollTo(idx int) {
	if sp == nil || sp.scroll == nil {
		return
	}
	if idx < 0 || idx >= len(sp.sections) {
		return
	}
	sec := sp.sections[idx]
	if !sp.isSectionVisible(sec) {
		return
	}

	if sp.paged {
		sp.mountPagedSection(sec, true)
		sp.setActiveIndex(idx)
		return
	}

	if sp.scroll.Content == nil {
		return
	}
	targetY, ok := findTargetYOffset(sp.scroll.Content, sec.Target)
	if !ok {
		return
	}
	if targetY < 0 {
		targetY = 0
	}

	if viewH := sp.scroll.Size().Height; viewH > 0 {
		contentH := max(sp.scroll.Content.Size().Height, sp.scroll.Content.MinSize().Height)
		maxY := max(float32(0), contentH-viewH)
		if targetY > maxY {
			targetY = maxY
		}
	}

	sp.scroll.Offset = fyne.NewPos(0, targetY)
	sp.scroll.Refresh()
	sp.setActiveIndex(idx)
}

// SyncVisibility shows/hides section buttons to match target visibility and hides the rail
// automatically when 1 or fewer sections are visible.
func (sp *sectionedPanel) SyncVisibility() {
	if sp == nil {
		return
	}
	visibleCount := 0
	firstVisible := -1
	activeStillVisible := false

	for i, sec := range sp.sections {
		vis := sp.isSectionVisible(sec)
		if btn := sp.buttons[i]; btn != nil {
			if vis {
				btn.Show()
			} else {
				btn.Hide()
			}
		}
		if i < len(sp.rowWraps) && sp.rowWraps[i] != nil {
			if vis {
				sp.rowWraps[i].Show()
			} else {
				sp.rowWraps[i].Hide()
			}
		}
		if vis {
			visibleCount++
			if firstVisible < 0 {
				firstVisible = i
			}
			if i == sp.activeIdx {
				activeStillVisible = true
			}
		}
	}

	if sp.railWrap != nil {
		if visibleCount <= 1 {
			sp.railWrap.Hide()
		} else {
			sp.railWrap.Show()
		}
	}

	if sp.paged {
		targetIdx := sp.activeIdx
		if !activeStillVisible || targetIdx < 0 {
			targetIdx = firstVisible
		}
		if targetIdx >= 0 && targetIdx < len(sp.sections) {
			pageChanged := targetIdx != sp.activeIdx
			sp.mountPagedSection(sp.sections[targetIdx], pageChanged)
			sp.setActiveIndex(targetIdx)
		} else {
			if sp.pageHolder != nil {
				sp.pageHolder.Objects = nil
				sp.pageHolder.Refresh()
			}
			if sp.bodySlot != nil {
				sp.bodySlot.Objects = []fyne.CanvasObject{sp.scroll}
				sp.bodySlot.Refresh()
			}
			sp.setActiveIndex(-1)
		}
	} else if !activeStillVisible {
		sp.setActiveIndex(firstVisible)
	}
	if sp.railBox != nil {
		sp.railBox.Refresh()
	}
	if sp.railCapsule != nil {
		sp.railCapsule.Refresh()
	}
	if sp.railBorder != nil {
		sp.railBorder.Refresh()
	}
	if sp.root != nil {
		sp.root.Refresh()
	}
}

func (sp *sectionedPanel) syncActiveFromScroll(scrollY float32) {
	if sp == nil || sp.scroll == nil || sp.scroll.Content == nil {
		return
	}
	best := -1
	firstVisible := -1
	for i, sec := range sp.sections {
		if !sp.isSectionVisible(sec) {
			continue
		}
		if firstVisible < 0 {
			firstVisible = i
		}
		if y, ok := findTargetYOffset(sp.scroll.Content, sec.Target); ok && y <= scrollY+24 {
			best = i
		}
	}
	if best < 0 {
		best = firstVisible
	}
	if best >= 0 {
		sp.setActiveIndex(best)
	}
}

// ActiveSectionLabel returns the label of the active section, or empty if none.
func (sp *sectionedPanel) ActiveSectionLabel() string {
	if sp == nil || sp.activeIdx < 0 || sp.activeIdx >= len(sp.sections) {
		return ""
	}
	return sp.sections[sp.activeIdx].Label
}

// HasVisibleRail reports whether the panel's sub-tab strip is currently visible.
func (sp *sectionedPanel) HasVisibleRail() bool {
	return sp != nil && sp.railWrap != nil && sp.railWrap.Visible()
}

func (sp *sectionedPanel) setActiveIndex(idx int) {
	changed := sp.activeIdx != idx
	sp.activeIdx = idx
	for i, btn := range sp.buttons {
		if btn == nil {
			continue
		}
		want := widget.LowImportance
		barCol := color.Color(color.Transparent)
		if i == idx {
			want = widget.HighImportance
			barCol = colorSkyBlue
		}
		if btn.Importance != want {
			btn.Importance = want
			btn.Refresh()
		}
		if i < len(sp.accentBars) && sp.accentBars[i] != nil && sp.accentBars[i].FillColor != barCol {
			sp.accentBars[i].FillColor = barCol
			sp.accentBars[i].Refresh()
		}
	}
	if changed && sp.OnChanged != nil {
		sp.OnChanged(idx)
	}
}

func (sp *sectionedPanel) isSectionVisible(sec panelSection) bool {
	if sp == nil || sec.Target == nil || !sec.Target.Visible() {
		return false
	}
	if sp.paged || sp.scroll == nil || sp.scroll.Content == nil {
		return sec.Target.Visible()
	}
	_, ok := findTargetYOffset(sp.scroll.Content, sec.Target)
	return ok
}

// findTargetYOffset returns target's Y coordinate relative to root by summing visible
// descendant Position().Y values from root down to target.
func findTargetYOffset(root, target fyne.CanvasObject) (float32, bool) {
	if root == nil || target == nil {
		return 0, false
	}
	if root == target {
		return 0, true
	}
	return walkTargetYOffset(root, target, 0)
}

func walkTargetYOffset(node, target fyne.CanvasObject, accumY float32) (float32, bool) {
	if node == nil {
		return 0, false
	}
	switch co := node.(type) {
	case *fyne.Container:
		for _, child := range co.Objects {
			if child == nil || !child.Visible() {
				continue
			}
			nextY := accumY + child.Position().Y
			if child == target {
				return nextY, true
			}
			if y, ok := walkTargetYOffset(child, target, nextY); ok {
				return y, true
			}
		}
	case *widget.Card:
		if co.Content != nil && co.Content.Visible() {
			nextY := accumY + co.Content.Position().Y
			if co.Content == target {
				return nextY, true
			}
			if y, ok := walkTargetYOffset(co.Content, target, nextY); ok {
				return y, true
			}
		}
	case *SectionCard:
		if co.Content != nil && co.Content.Visible() {
			nextY := accumY + co.Content.Position().Y
			if co.Content == target {
				return nextY, true
			}
			if y, ok := walkTargetYOffset(co.Content, target, nextY); ok {
				return y, true
			}
		}
	case *container.Scroll:
		if co.Content != nil && co.Content.Visible() {
			nextY := accumY + co.Content.Position().Y
			if co.Content == target {
				return nextY, true
			}
			if y, ok := walkTargetYOffset(co.Content, target, nextY); ok {
				return y, true
			}
		}
	case *container.ThemeOverride:
		if co.Content != nil && co.Content.Visible() {
			nextY := accumY + co.Content.Position().Y
			if co.Content == target {
				return nextY, true
			}
			if y, ok := walkTargetYOffset(co.Content, target, nextY); ok {
				return y, true
			}
		}
	}
	return 0, false
}

func (sp *sectionedPanel) mountPagedSection(sec panelSection, resetScroll bool) {
	if sec.FillHeight && sp.bodySlot != nil {
		if sp.pageHolder != nil {
			sp.pageHolder.Objects = nil
			sp.pageHolder.Refresh()
		}
		if sec.Target != nil {
			sp.bodySlot.Objects = []fyne.CanvasObject{sec.Target}
		} else {
			sp.bodySlot.Objects = nil
		}
		sp.bodySlot.Refresh()
		return
	}
	if sp.pageHolder != nil {
		if sec.Target != nil {
			sp.pageHolder.Objects = []fyne.CanvasObject{sec.Target}
		} else {
			sp.pageHolder.Objects = nil
		}
		sp.pageHolder.Refresh()
	}
	if resetScroll && sp.scroll != nil {
		sp.scroll.Offset = fyne.NewPos(0, 0)
		sp.scroll.Refresh()
	}
	if sp.bodySlot != nil && sp.scroll != nil {
		sp.bodySlot.Objects = []fyne.CanvasObject{sp.scroll}
		sp.bodySlot.Refresh()
	}
}

// RefreshLayout forces the sectioned panel's page holder, body slot, scroll container, and root to re-compute layout.
func (sp *sectionedPanel) RefreshLayout() {
	if sp == nil {
		return
	}
	if sp.pageHolder != nil {
		sp.pageHolder.Refresh()
	}
	if sp.bodySlot != nil {
		sp.bodySlot.Refresh()
	}
	if sp.scroll != nil {
		sp.scroll.Refresh()
	}
	if sp.root != nil {
		sp.root.Refresh()
	}
}
