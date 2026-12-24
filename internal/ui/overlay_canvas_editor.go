package ui

import (
	"context"
	"fmt"
	"image/color"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type canvasStageItem struct {
	key        string
	title      string
	sampleBody string
	available  bool
	enabled    bool
	minW       float64
	minH       float64
	rect       ws.UnifiedWidgetLayout
}

type unifiedCanvasStage struct {
	widget.BaseWidget
	canvasW     int
	canvasH     int
	snapGrid    bool
	selectedKey string
	items       []canvasStageItem

	snappedCX bool
	snappedCY bool

	dragActive    bool
	dragMiss      bool
	dragKey       string
	dragResize    bool
	dragOrig      ws.UnifiedWidgetLayout
	dragMinW      float64
	dragMinH      float64
	dragAccumX    float32
	dragAccumY    float32
	lastStageSize fyne.Size
	lastStagePos  fyne.Position
	lastAvailW    float32

	onSelect func(key string)
	onChange func(key string, rect ws.UnifiedWidgetLayout, commit bool)
}

var (
	_ fyne.Tappable     = (*unifiedCanvasStage)(nil)
	_ fyne.Draggable    = (*unifiedCanvasStage)(nil)
	_ desktop.Hoverable = (*unifiedCanvasStage)(nil)
)

func newUnifiedCanvasStage(
	onSelect func(key string),
	onChange func(key string, rect ws.UnifiedWidgetLayout, commit bool),
) *unifiedCanvasStage {
	s := &unifiedCanvasStage{
		canvasW:  1920,
		canvasH:  1080,
		snapGrid: true,
		onSelect: onSelect,
		onChange: onChange,
	}
	s.ExtendBaseWidget(s)
	return s
}

func (s *unifiedCanvasStage) SetState(w, h int, snap bool, selected string, items []canvasStageItem) {
	s.canvasW, s.canvasH = config.NormalizeUnifiedOverlaySize(w, h)
	s.snapGrid = snap
	s.selectedKey = selected
	s.items = append([]canvasStageItem(nil), items...)
	s.Refresh()
}

func (s *unifiedCanvasStage) stageMetrics(avail fyne.Size) (fyne.Position, fyne.Size) {
	cw := float32(max(1, s.canvasW))
	ch := float32(max(1, s.canvasH))
	maxW := min(avail.Width, float32(1200))
	maxH := float32(680)
	if ch > cw {
		maxW = min(avail.Width, float32(460))
		maxH = float32(620)
	}
	if maxW < 120 {
		maxW = avail.Width
	}
	if avail.Height > 120 {
		maxH = min(avail.Height, maxH)
	}
	stageW := maxW
	stageH := stageW * ch / cw
	if stageH > maxH {
		stageH = maxH
		stageW = stageH * cw / ch
	}
	posX := max(float32(0), (avail.Width-stageW)/2)
	posY := max(float32(0), (avail.Height-stageH)/2)
	return fyne.NewPos(posX, posY), fyne.NewSize(stageW, stageH)
}

func (s *unifiedCanvasStage) MinSize() fyne.Size {
	s.ExtendBaseWidget(s)
	cw := float32(max(1, s.canvasW))
	ch := float32(max(1, s.canvasH))
	if ch > cw {
		return fyne.NewSize(340, 560)
	}
	targetW := float32(900)
	if s.lastAvailW > 460 {
		targetW = min(s.lastAvailW, float32(1120))
	}
	h := max(float32(360), min(float32(620), targetW*ch/cw))
	return fyne.NewSize(460, h)
}

func (s *unifiedCanvasStage) sortedAscendingVisible() []canvasStageItem {
	var vis []canvasStageItem
	for _, it := range s.items {
		if it.enabled && it.rect.Visible {
			vis = append(vis, it)
		}
	}
	slices.SortStableFunc(vis, func(a, b canvasStageItem) int {
		if a.rect.Z != b.rect.Z {
			return a.rect.Z - b.rect.Z
		}
		return strings.Compare(a.key, b.key)
	})
	return vis
}

func (s *unifiedCanvasStage) hitTest(pos fyne.Position) (key string, isResize bool, ok bool) {
	stagePos := s.lastStagePos
	stageSize := s.lastStageSize
	if stageSize.Width <= 0 || stageSize.Height <= 0 {
		stagePos, stageSize = s.stageMetrics(s.Size())
	}
	vis := s.sortedAscendingVisible()
	for _, it := range slices.Backward(vis) {
		bx := stagePos.X + float32(it.rect.X/100)*stageSize.Width
		by := stagePos.Y + float32(it.rect.Y/100)*stageSize.Height
		bw := float32(it.rect.W/100) * stageSize.Width
		bh := float32(it.rect.H/100) * stageSize.Height
		if pos.X >= bx && pos.X <= bx+bw && pos.Y >= by && pos.Y <= by+bh {
			handleSize := float32(22)
			resize := pos.X >= bx+bw-handleSize && pos.Y >= by+bh-handleSize
			return it.key, resize, true
		}
	}
	return "", false, false
}

func (s *unifiedCanvasStage) Tapped(ev *fyne.PointEvent) {
	if ev == nil {
		return
	}
	if key, _, ok := s.hitTest(ev.Position); ok {
		s.selectedKey = key
		s.Refresh()
		if s.onSelect != nil {
			s.onSelect(key)
		}
	}
}

func (s *unifiedCanvasStage) snapVal(v float64) float64 {
	if s.snapGrid {
		return math.Round(v/2.0) * 2.0
	}
	return math.Round(v*10.0) / 10.0
}

func (s *unifiedCanvasStage) Dragged(ev *fyne.DragEvent) {
	if ev == nil {
		return
	}
	if !s.dragActive {
		s.dragActive = true
		key, resize, ok := s.hitTest(ev.Position)
		if !ok {
			s.dragMiss = true
			return
		}
		s.dragMiss = false
		s.dragKey = key
		s.dragResize = resize
		s.dragAccumX = 0
		s.dragAccumY = 0
		s.selectedKey = key
		for _, it := range s.items {
			if it.key == key {
				s.dragOrig = it.rect
				s.dragMinW = max(8.0, it.minW)
				s.dragMinH = max(6.0, it.minH)
				break
			}
		}
		if s.onSelect != nil {
			s.onSelect(key)
		}
	}
	if s.dragMiss || s.dragKey == "" {
		return
	}

	stageSize := s.lastStageSize
	if stageSize.Width <= 0 || stageSize.Height <= 0 {
		_, stageSize = s.stageMetrics(s.Size())
	}
	if stageSize.Width <= 0 || stageSize.Height <= 0 {
		return
	}

	s.dragAccumX += ev.Dragged.DX
	s.dragAccumY += ev.Dragged.DY
	dxPct := float64(s.dragAccumX/stageSize.Width) * 100.0
	dyPct := float64(s.dragAccumY/stageSize.Height) * 100.0

	updated := s.dragOrig
	s.snappedCX = false
	s.snappedCY = false
	if s.dragResize {
		updated.W = clampCanvasFloat(s.snapVal(s.dragOrig.W+dxPct), s.dragMinW, 100.0-s.dragOrig.X)
		updated.H = clampCanvasFloat(s.snapVal(s.dragOrig.H+dyPct), s.dragMinH, 100.0-s.dragOrig.Y)
	} else {
		rawX := clampCanvasFloat(s.dragOrig.X+dxPct, 0, 100.0-s.dragOrig.W)
		rawY := clampCanvasFloat(s.dragOrig.Y+dyPct, 0, 100.0-s.dragOrig.H)
		centerX := math.Round(((100.0-s.dragOrig.W)/2.0)*10.0) / 10.0
		centerY := math.Round(((100.0-s.dragOrig.H)/2.0)*10.0) / 10.0
		if math.Abs(rawX-centerX) <= 1.5 {
			updated.X = centerX
			s.snappedCX = true
		} else {
			updated.X = clampCanvasFloat(s.snapVal(rawX), 0, 100.0-s.dragOrig.W)
		}
		if math.Abs(rawY-centerY) <= 1.5 {
			updated.Y = centerY
			s.snappedCY = true
		} else {
			updated.Y = clampCanvasFloat(s.snapVal(rawY), 0, 100.0-s.dragOrig.H)
		}
	}

	for i := range s.items {
		if s.items[i].key == s.dragKey {
			s.items[i].rect = updated
			break
		}
	}
	s.Refresh()
	if s.onChange != nil {
		s.onChange(s.dragKey, updated, false)
	}
}

func (s *unifiedCanvasStage) DragEnd() {
	if !s.dragActive {
		return
	}
	wasMiss := s.dragMiss
	key := s.dragKey
	s.dragActive = false
	s.dragMiss = false
	s.dragKey = ""
	s.snappedCX = false
	s.snappedCY = false

	var finalRect ws.UnifiedWidgetLayout
	found := false
	if !wasMiss && key != "" {
		for _, it := range s.items {
			if it.key == key {
				finalRect = it.rect
				found = true
				break
			}
		}
	}
	s.Refresh()
	if found && s.onChange != nil {
		s.onChange(key, finalRect, true)
	}
}

func (s *unifiedCanvasStage) MouseIn(_ *desktop.MouseEvent)    {}
func (s *unifiedCanvasStage) MouseMoved(_ *desktop.MouseEvent) {}
func (s *unifiedCanvasStage) MouseOut()                        {}

func (s *unifiedCanvasStage) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(color.NRGBA{R: 0x09, G: 0x0D, B: 0x16, A: 0xFF})
	bg.CornerRadius = 8
	bg.StrokeWidth = 1.5
	bg.StrokeColor = color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0x73}

	gridCol := color.NRGBA{R: 0x94, G: 0xA3, B: 0xB8, A: 0x18}
	gridX := make([]*canvas.Line, 19)
	gridY := make([]*canvas.Line, 19)
	for i := range 19 {
		lx := canvas.NewLine(gridCol)
		lx.StrokeWidth = 1
		gridX[i] = lx
		ly := canvas.NewLine(gridCol)
		ly.StrokeWidth = 1
		gridY[i] = ly
	}

	cx := canvas.NewLine(color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0x40})
	cx.StrokeWidth = 1
	cy := canvas.NewLine(color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0x40})
	cy.StrokeWidth = 1

	return &canvasStageRenderer{
		stage:   s,
		bg:      bg,
		gridX:   gridX,
		gridY:   gridY,
		centerX: cx,
		centerY: cy,
	}
}

type canvasStageBoxNodes struct {
	bg     *canvas.Rectangle
	hdr    *canvas.Rectangle
	title  *canvas.Text
	dim    *canvas.Text
	body   *canvas.Text
	handle *canvas.Rectangle
}

type canvasStageRenderer struct {
	stage   *unifiedCanvasStage
	bg      *canvas.Rectangle
	gridX   []*canvas.Line
	gridY   []*canvas.Line
	centerX *canvas.Line
	centerY *canvas.Line
	boxes   []canvasStageBoxNodes
}

func (r *canvasStageRenderer) ensureBoxPool(n int) {
	for len(r.boxes) < n {
		bg := canvas.NewRectangle(color.NRGBA{R: 0x0F, G: 0x17, B: 0x2A, A: 0xCC})
		bg.CornerRadius = 8
		bg.StrokeWidth = 2
		bg.StrokeColor = color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xB8}

		hdr := canvas.NewRectangle(color.NRGBA{R: 0x1E, G: 0x29, B: 0x3B, A: 0xEA})
		hdr.CornerRadius = 6

		title := canvas.NewText("", colorSkyBlue)
		title.TextStyle = fyne.TextStyle{Bold: true}
		title.TextSize = 11

		dim := canvas.NewText("", colorDisabledSlate)
		dim.TextSize = 10

		body := canvas.NewText("", colorSlateMuted)
		body.Alignment = fyne.TextAlignCenter
		body.TextSize = 11

		handle := canvas.NewRectangle(colorSkyBlue)
		handle.CornerRadius = 2

		r.boxes = append(r.boxes, canvasStageBoxNodes{
			bg:     bg,
			hdr:    hdr,
			title:  title,
			dim:    dim,
			body:   body,
			handle: handle,
		})
	}
}

func fitCanvasText(txt *canvas.Text, raw string, maxW float32) string {
	if txt == nil || maxW <= 8 {
		return ""
	}
	txt.Text = raw
	if txt.MinSize().Width <= maxW {
		return raw
	}
	runes := []rune(raw)
	for len(runes) > 1 {
		runes = runes[:len(runes)-1]
		cand := string(runes) + "…"
		txt.Text = cand
		if txt.MinSize().Width <= maxW {
			return cand
		}
	}
	return ""
}

func (r *canvasStageRenderer) Layout(size fyne.Size) {
	if size.Width > 120 && math.Abs(float64(size.Width-r.stage.lastAvailW)) > 8 {
		r.stage.lastAvailW = size.Width
	}
	stagePos, stageSize := r.stage.stageMetrics(size)
	r.stage.lastStagePos = stagePos
	r.stage.lastStageSize = stageSize

	r.bg.Move(stagePos)
	r.bg.Resize(stageSize)

	for i := range 19 {
		frac := float32(i+1) * 0.05
		x := stagePos.X + stageSize.Width*frac
		r.gridX[i].Position1 = fyne.NewPos(x, stagePos.Y)
		r.gridX[i].Position2 = fyne.NewPos(x, stagePos.Y+stageSize.Height)

		y := stagePos.Y + stageSize.Height*frac
		r.gridY[i].Position1 = fyne.NewPos(stagePos.X, y)
		r.gridY[i].Position2 = fyne.NewPos(stagePos.X+stageSize.Width, y)
	}

	r.centerX.Position1 = fyne.NewPos(stagePos.X+stageSize.Width/2, stagePos.Y)
	r.centerX.Position2 = fyne.NewPos(stagePos.X+stageSize.Width/2, stagePos.Y+stageSize.Height)
	r.centerY.Position1 = fyne.NewPos(stagePos.X, stagePos.Y+stageSize.Height/2)
	r.centerY.Position2 = fyne.NewPos(stagePos.X+stageSize.Width, stagePos.Y+stageSize.Height/2)

	vis := r.stage.sortedAscendingVisible()
	r.ensureBoxPool(len(vis))
	for i := range r.boxes {
		bn := &r.boxes[i]
		if i >= len(vis) {
			bn.bg.Hide()
			bn.hdr.Hide()
			bn.title.Hide()
			bn.dim.Hide()
			bn.body.Hide()
			bn.handle.Hide()
			continue
		}
		it := vis[i]
		bx := stagePos.X + float32(it.rect.X/100)*stageSize.Width
		by := stagePos.Y + float32(it.rect.Y/100)*stageSize.Height
		bw := max(float32(28), float32(it.rect.W/100)*stageSize.Width)
		bh := max(float32(24), float32(it.rect.H/100)*stageSize.Height)

		bn.bg.Show()
		bn.bg.Move(fyne.NewPos(bx, by))
		bn.bg.Resize(fyne.NewSize(bw, bh))

		hdrH := min(float32(22), bh)
		bn.hdr.Show()
		bn.hdr.Move(fyne.NewPos(bx+1, by+1))
		bn.hdr.Resize(fyne.NewSize(max(float32(0), bw-2), max(float32(0), hdrH-1)))

		pxW := int(math.Round(it.rect.W * float64(r.stage.canvasW) / 100.0))
		pxH := int(math.Round(it.rect.H * float64(r.stage.canvasH) / 100.0))
		bn.dim.Text = fmt.Sprintf("Z:%d · %d×%d", it.rect.Z, pxW, pxH)

		dimSize := bn.dim.MinSize()
		showHeaderDim := bw > dimSize.Width+80
		titleMaxW := bw - 12
		if showHeaderDim {
			bn.dim.Show()
			bn.dim.Move(fyne.NewPos(bx+bw-dimSize.Width-6, by+4))
			titleMaxW = bw - dimSize.Width - 18
		} else {
			bn.dim.Hide()
		}
		fittedTitle := fitCanvasText(bn.title, it.title, titleMaxW)
		if fittedTitle != "" {
			bn.title.Text = fittedTitle
			bn.title.Show()
			bn.title.Move(fyne.NewPos(bx+6, by+3))
		} else {
			bn.title.Hide()
		}

		if !showHeaderDim && bh >= 48 && bw >= 70 {
			dimOnly := fmt.Sprintf("%d×%d", pxW, pxH)
			bn.body.Text = dimOnly
			bodyMin := bn.body.MinSize()
			if bodyMin.Width <= bw-12 {
				bn.body.Show()
				bn.body.Move(fyne.NewPos(bx+6, by+hdrH+(bh-hdrH-bodyMin.Height)/2))
				bn.body.Resize(fyne.NewSize(max(float32(0), bw-12), bodyMin.Height))
			} else {
				bn.body.Hide()
			}
		} else {
			bn.body.Hide()
		}

		bn.handle.Show()
		bn.handle.Move(fyne.NewPos(bx+bw-13, by+bh-13))
		bn.handle.Resize(fyne.NewSize(11, 11))
	}
}

func (r *canvasStageRenderer) MinSize() fyne.Size {
	return r.stage.MinSize()
}

func (r *canvasStageRenderer) Refresh() {
	if r.stage.snappedCX {
		r.centerX.StrokeColor = color.NRGBA{R: 0x34, G: 0xD3, B: 0x99, A: 0xFF}
		r.centerX.StrokeWidth = 1.5
	} else {
		r.centerX.StrokeColor = color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0x40}
		r.centerX.StrokeWidth = 1
	}
	if r.stage.snappedCY {
		r.centerY.StrokeColor = color.NRGBA{R: 0x34, G: 0xD3, B: 0x99, A: 0xFF}
		r.centerY.StrokeWidth = 1.5
	} else {
		r.centerY.StrokeColor = color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0x40}
		r.centerY.StrokeWidth = 1
	}
	r.centerX.Refresh()
	r.centerY.Refresh()

	vis := r.stage.sortedAscendingVisible()
	r.ensureBoxPool(len(vis))
	for i, it := range vis {
		bn := &r.boxes[i]
		selected := it.key == r.stage.selectedKey
		if selected {
			bn.bg.StrokeColor = color.NRGBA{R: 0x34, G: 0xD3, B: 0x99, A: 0xFF}
			bn.title.Color = color.NRGBA{R: 0x34, G: 0xD3, B: 0x99, A: 0xFF}
			bn.handle.FillColor = color.NRGBA{R: 0x34, G: 0xD3, B: 0x99, A: 0xFF}
		} else {
			bn.bg.StrokeColor = color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xB8}
			bn.title.Color = colorSkyBlue
			bn.handle.FillColor = colorSkyBlue
		}
	}
	r.Layout(r.stage.Size())
	canvas.Refresh(r.stage)
}

func (r *canvasStageRenderer) Objects() []fyne.CanvasObject {
	vis := r.stage.sortedAscendingVisible()
	r.ensureBoxPool(len(vis))
	objs := make([]fyne.CanvasObject, 0, 1+len(r.gridX)+len(r.gridY)+2+len(r.boxes)*6)
	objs = append(objs, r.bg)
	for _, l := range r.gridX {
		objs = append(objs, l)
	}
	for _, l := range r.gridY {
		objs = append(objs, l)
	}
	for i := range r.boxes {
		bn := &r.boxes[i]
		objs = append(objs, bn.bg, bn.hdr, bn.title, bn.dim, bn.body, bn.handle)
	}
	objs = append(objs, r.centerX, r.centerY)
	return objs
}

func (r *canvasStageRenderer) Destroy() {}

func clampCanvasFloat(v, lo, hi float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return lo
	}
	return max(lo, min(hi, v))
}

type canvasModuleRowRefs struct {
	key        string
	upBtn      *widget.Button
	downBtn    *widget.Button
	visCheck   *widget.Check
	summaryLbl *widget.Label
	scaleLbl   *widget.Label
	scaleSld   *widget.Slider
	xEntry     *ScrollPassEntry
	yEntry     *ScrollPassEntry
	wEntry     *ScrollPassEntry
	hEntry     *ScrollPassEntry
}

type canvasPendingSave struct {
	w          int
	h          int
	layoutJSON string
}

type overlayCanvasEditor struct {
	settings *SettingsView
	card     *SectionCard
	body     fyne.CanvasObject

	resSelect *widget.Select
	widthEnt  *ScrollPassEntry
	heightEnt *ScrollPassEntry
	snapCheck *widget.Check
	stage     *unifiedCanvasStage
	layersBox *fyne.Container

	bus           *UIBus
	ownBus        bool
	tasks         *TaskRunner
	closed        atomic.Bool
	pendingSave   atomic.Pointer[canvasPendingSave]
	syncing       bool
	canvasW       int
	canvasH       int
	selectedKey   string
	pluginWidgets []ws.PluginOverlayWidget
	layoutMap     map[string]ws.UnifiedWidgetLayout
	rowRefs       map[string]*canvasModuleRowRefs
	lastOrderSig  string
}

var unifiedCanvasPresetOptions = []string{
	"1920×1080 (1080p)",
	"1280×720 (720p)",
	"2560×1440 (1440p)",
	"3840×2160 (4K)",
	"1080×1920 (Vertical)",
	"Custom...",
}

func newOverlayCanvasEditor(settings *SettingsView) *overlayCanvasEditor {
	var bus *UIBus
	ownBus := false
	if settings != nil {
		bus = settings.ensureBus()
	} else {
		bus = NewUIBus()
		ownBus = true
	}
	e := &overlayCanvasEditor{
		settings:  settings,
		bus:       bus,
		ownBus:    ownBus,
		tasks:     NewTaskRunner(context.Background(), bus),
		syncing:   true,
		canvasW:   1920,
		canvasH:   1080,
		layoutMap: make(map[string]ws.UnifiedWidgetLayout),
		rowRefs:   make(map[string]*canvasModuleRowRefs),
	}

	previewBtn := widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		if e.settings != nil {
			e.settings.openOverlayPreview()
		}
	})
	previewBtn.Importance = widget.MediumImportance

	resetBtn := widget.NewButtonWithIcon("Reset Layout", theme.ViewRefreshIcon(), func() {
		e.resetToDefaults()
	})
	resetBtn.Importance = widget.LowImportance

	e.resSelect = widget.NewSelect(unifiedCanvasPresetOptions, func(selected string) {
		if e.syncing || selected == "Custom..." {
			return
		}
		w, h := 1920, 1080
		switch selected {
		case "1280×720 (720p)":
			w, h = 1280, 720
		case "2560×1440 (1440p)":
			w, h = 2560, 1440
		case "3840×2160 (4K)":
			w, h = 3840, 2160
		case "1080×1920 (Vertical)":
			w, h = 1080, 1920
		}
		e.canvasW, e.canvasH = w, h
		e.syncResolutionControls()
		e.syncStageFromState()
		e.syncRowLabels()
		e.commitNow("Unified OBS Canvas layout updated.")
	})

	e.widthEnt = NewScrollPassEntry()
	e.widthEnt.SetPlaceHolder("1920")
	e.heightEnt = NewScrollPassEntry()
	e.heightEnt.SetPlaceHolder("1080")

	applyCustomDims := func() {
		if e.syncing {
			return
		}
		wVal, errW := strconv.Atoi(strings.TrimSpace(e.widthEnt.Text))
		hVal, errH := strconv.Atoi(strings.TrimSpace(e.heightEnt.Text))
		if errW != nil {
			wVal = e.canvasW
		}
		if errH != nil {
			hVal = e.canvasH
		}
		e.canvasW, e.canvasH = config.NormalizeUnifiedOverlaySize(wVal, hVal)
		e.syncResolutionControls()
		e.syncStageFromState()
		e.syncRowLabels()
		e.commitNow(fmt.Sprintf("Unified OBS Canvas resolution set to %d×%d.", e.canvasW, e.canvasH))
	}
	e.widthEnt.OnSubmitted = func(string) { applyCustomDims() }
	e.heightEnt.OnSubmitted = func(string) { applyCustomDims() }
	applyDimsBtn := widget.NewButton("Apply", applyCustomDims)
	applyDimsBtn.Importance = widget.LowImportance

	e.snapCheck = widget.NewCheck("Snap Drag & Resize to 2% Grid", func(checked bool) {
		if e.stage != nil {
			e.stage.snapGrid = checked
		}
	})
	e.snapCheck.SetChecked(true)

	e.stage = newUnifiedCanvasStage(
		func(key string) {
			e.selectedKey = key
		},
		func(key string, rect ws.UnifiedWidgetLayout, commit bool) {
			e.layoutMap[key] = rect
			e.syncRowInputs(key)
			e.syncRowLabels()
			if commit {
				e.commitNow("Auto-saved Unified Canvas placement.")
			}
		},
	)

	e.layersBox = container.NewVBox()

	dimInputs := container.NewHBox(
		container.New(&fixedWidthLayout{width: 72}, e.widthEnt),
		widget.NewLabel("×"),
		container.New(&fixedWidthLayout{width: 72}, e.heightEnt),
		applyDimsBtn,
	)

	inlineResetBtn := widget.NewButtonWithIcon("Reset Layout", theme.ViewRefreshIcon(), func() {
		e.resetToDefaults()
	})
	inlineResetBtn.Importance = widget.LowImportance

	topControls := NewSubgroupBox(container.NewVBox(
		container.NewGridWithColumns(2,
			NewFormRow(96, "Preset:", wrapSelectMinWidth(e.resSelect, unifiedCanvasPresetOptions...)),
			NewFormRow(96, "Size (px):", dimInputs),
		),
		container.NewBorder(nil, nil, nil, inlineResetBtn, e.snapCheck),
	))

	helpLbl := widget.NewLabel("Check modules below to include them on the unified canvas, drag boxes to position, drag the bottom-right corner to resize, and expand Style & Options to customize each module.")
	helpLbl.Wrapping = fyne.TextWrapWord

	body := container.NewVBox(
		NewSubsectionHeader("Canvas Layout"),
		topControls,
		NewSubgroupBox(e.stage),
		NewSubsectionHeader("Enabled Modules & Layers (Top = Front)"),
		e.layersBox,
		container.NewThemeOverride(helpLbl, sharedMutedTextTheme),
	)

	e.body = body
	e.card = NewSectionCard(
		"Unified Canvas Layout",
		"Arrange, resize, and layer modules on /overlay directly inside TownCrier",
		body,
	)
	e.card.SetHeaderRight(container.NewHBox(previewBtn, resetBtn))
	e.syncing = false
	e.RefreshFromConfig()
	return e
}

func (e *overlayCanvasEditor) Card() *SectionCard {
	return e.card
}

func (e *overlayCanvasEditor) Content() fyne.CanvasObject {
	return e.body
}

func (e *overlayCanvasEditor) ClearLayers() {
	if e == nil || e.layersBox == nil {
		return
	}
	e.layersBox.Objects = nil
	e.lastOrderSig = ""
	clear(e.rowRefs)
	e.layersBox.Refresh()
}

func (e *overlayCanvasEditor) RefreshLayout() {
	if e == nil {
		return
	}
	if e.layersBox != nil {
		e.layersBox.Refresh()
	}
	if e.body != nil {
		e.body.Refresh()
	}
}

func (e *overlayCanvasEditor) SelectWidget(key string) {
	e.selectedKey = key
	if e.stage != nil {
		e.stage.selectedKey = key
		e.stage.Refresh()
	}
}

func (e *overlayCanvasEditor) currentItems() []canvasStageItem {
	var ttsSvc, chatSvc, subSvc bool
	var ttsOn, chatOn, subOn bool
	if e.settings != nil {
		if cfg := e.settings.currentConfig(); cfg != nil {
			ttsSvc = cfg.TTS.Enabled
			chatSvc = cfg.Logging.Enabled
			subSvc = cfg.VoiceSubtitles.Enabled
			_, ttsOn, chatOn, _ = cfg.EffectiveWebSocketFeatures()
			subOn = cfg.EffectiveSubtitlesOverlayEnabled()
		}
	}
	items := make([]canvasStageItem, 0, 3+len(e.pluginWidgets))
	items = append(items,
		canvasStageItem{
			key:        "tts",
			title:      "Now Speaking",
			sampleBody: "StreamerFan42 says: This stream overlay looks awesome!",
			available:  ttsSvc,
			enabled:    ttsOn,
			minW:       10,
			minH:       8,
			rect:       e.layoutMap["tts"],
		},
		canvasStageItem{
			key:        "chat",
			title:      "Live Chat",
			sampleBody: "NightOwl: Let's gooo!  •  Carlos_MX: ¡Hola amigos!",
			available:  chatSvc,
			enabled:    chatOn,
			minW:       10,
			minH:       8,
			rect:       e.layoutMap["chat"],
		},
		canvasStageItem{
			key:        "subtitles",
			title:      "Voice Subtitles",
			sampleBody: "[EN] Hello everyone!  •  [ES] ¡Hola a todos!",
			available:  subSvc,
			enabled:    subOn,
			minW:       10,
			minH:       8,
			rect:       e.layoutMap["subtitles"],
		},
	)
	for _, pw := range e.pluginWidgets {
		minW := pw.MinW
		if minW <= 0 {
			minW = 10
		}
		minH := pw.MinH
		if minH <= 0 {
			minH = 8
		}
		title := strings.TrimSpace(pw.Name)
		if title == "" {
			title = pw.WidgetID
		}
		sample := strings.TrimSpace(pw.Description)
		if sample == "" {
			sample = "Plugin Overlay Widget"
		}
		items = append(items, canvasStageItem{
			key:        pw.Key,
			title:      title,
			sampleBody: sample,
			available:  true,
			enabled:    true,
			minW:       minW,
			minH:       minH,
			rect:       e.layoutMap[pw.Key],
		})
	}
	return items
}

func (e *overlayCanvasEditor) RefreshFromConfig() {
	if e.settings == nil {
		return
	}
	cfg := e.settings.currentConfig()
	if cfg == nil {
		return
	}
	if e.settings.session != nil {
		e.pluginWidgets = e.settings.session.ListPluginOverlayWidgets()
	} else {
		e.pluginWidgets = nil
	}

	e.canvasW, e.canvasH = config.NormalizeUnifiedOverlaySize(cfg.WebSocket.UnifiedOverlayWidth, cfg.WebSocket.UnifiedOverlayHeight)
	e.layoutMap = ws.ParseUnifiedLayout(cfg.WebSocket.UnifiedLayoutJSON, e.pluginWidgets)

	e.syncResolutionControls()
	e.rebuildLayerRowsIfNeeded()
	e.syncStageFromState()
	e.syncRowLabels()
}

func (e *overlayCanvasEditor) syncResolutionControls() {
	e.syncing = true
	defer func() { e.syncing = false }()

	preset := fmt.Sprintf("%d×%d", e.canvasW, e.canvasH)
	label := "Custom..."
	switch preset {
	case "1920×1080":
		label = "1920×1080 (1080p)"
	case "1280×720":
		label = "1280×720 (720p)"
	case "2560×1440":
		label = "2560×1440 (1440p)"
	case "3840×2160":
		label = "3840×2160 (4K)"
	case "1080×1920":
		label = "1080×1920 (Vertical)"
	}
	if e.resSelect != nil {
		e.resSelect.SetSelected(label)
	}
	if e.widthEnt != nil {
		e.widthEnt.SetText(strconv.Itoa(e.canvasW))
	}
	if e.heightEnt != nil {
		e.heightEnt.SetText(strconv.Itoa(e.canvasH))
	}
}

func (e *overlayCanvasEditor) syncStageFromState() {
	if e.stage == nil {
		return
	}
	snap := true
	if e.snapCheck != nil {
		snap = e.snapCheck.Checked
	}
	e.stage.SetState(e.canvasW, e.canvasH, snap, e.selectedKey, e.currentItems())
}

func (e *overlayCanvasEditor) enabledSortedDescending() []canvasStageItem {
	var enabled []canvasStageItem
	for _, it := range e.currentItems() {
		if it.enabled {
			enabled = append(enabled, it)
		}
	}
	slices.SortStableFunc(enabled, func(a, b canvasStageItem) int {
		if b.rect.Z != a.rect.Z {
			return b.rect.Z - a.rect.Z
		}
		return strings.Compare(a.key, b.key)
	})
	return enabled
}

func (e *overlayCanvasEditor) availableSortedDescending() []canvasStageItem {
	var avail []canvasStageItem
	for _, it := range e.currentItems() {
		if it.available {
			avail = append(avail, it)
		}
	}
	slices.SortStableFunc(avail, func(a, b canvasStageItem) int {
		if a.enabled != b.enabled {
			if a.enabled {
				return -1
			}
			return 1
		}
		if b.rect.Z != a.rect.Z {
			return b.rect.Z - a.rect.Z
		}
		return strings.Compare(a.key, b.key)
	})
	return avail
}

func (e *overlayCanvasEditor) moduleStyleContent(key string) fyne.CanvasObject {
	if e.settings == nil {
		return nil
	}
	switch key {
	case "tts":
		if e.settings.overlayChatTTSEd != nil {
			return e.settings.overlayChatTTSEd.TTSContent()
		}
	case "chat":
		if e.settings.overlayChatTTSEd != nil {
			return e.settings.overlayChatTTSEd.ChatContent()
		}
	case "subtitles":
		if e.settings.overlaySubtitlesEd != nil {
			return e.settings.overlaySubtitlesEd.Content()
		}
	default:
		if strings.HasPrefix(key, "plugin:") && e.settings.overlayPluginEd != nil {
			for _, pw := range e.pluginWidgets {
				if pw.Key == key {
					return e.settings.overlayPluginEd.BuildWidgetContent(pw)
				}
			}
		}
	}
	return nil
}

func (e *overlayCanvasEditor) setCoreModuleEnabled(key string, checked bool) {
	if e.settings == nil {
		return
	}
	e.settings.updateConfig(func(c *config.Config) {
		switch key {
		case "tts":
			c.WebSocket.TTSOverlayEnabled = checked
		case "chat":
			c.WebSocket.ChatOverlayEnabled = checked
		case "subtitles":
			c.WebSocket.SubtitlesOverlayEnabled = checked
		}
	})
	if e.settings.wsTTSOverlayCheck != nil && key == "tts" {
		prevInit := e.settings.initializing
		e.settings.initializing = true
		e.settings.wsTTSOverlayCheck.SetChecked(checked)
		e.settings.initializing = prevInit
	}
	if e.settings.wsChatOverlayCheck != nil && key == "chat" {
		prevInit := e.settings.initializing
		e.settings.initializing = true
		e.settings.wsChatOverlayCheck.SetChecked(checked)
		e.settings.initializing = prevInit
	}
	if e.settings.wsSubtitlesOverlayCheck != nil && key == "subtitles" {
		prevInit := e.settings.initializing
		e.settings.initializing = true
		e.settings.wsSubtitlesOverlayCheck.SetChecked(checked)
		e.settings.initializing = prevInit
	}
	cur := e.layoutMap[key]
	cur.Visible = checked
	e.layoutMap[key] = cur
	e.lastOrderSig = ""
	e.commitNow("Updated Unified Canvas modules.")
	e.settings.refreshWSStatusLabel()
	if key == "chat" && e.settings.logsView != nil {
		e.settings.logsView.refreshLiveLogCards()
	}
	if e.settings.onOverlayChanged != nil {
		e.settings.onOverlayChanged()
	}
}

func (e *overlayCanvasEditor) rebuildLayerRowsIfNeeded() {
	prevSync := e.syncing
	e.syncing = true
	defer func() { e.syncing = prevSync }()

	ordered := e.availableSortedDescending()
	enabledOrdered := e.enabledSortedDescending()
	sigParts := make([]string, 0, len(ordered))
	for _, it := range ordered {
		sigParts = append(sigParts, fmt.Sprintf("%s:%d:%t", it.key, it.rect.Z, it.enabled))
	}
	sig := strings.Join(sigParts, "|")
	if sig == e.lastOrderSig && len(e.rowRefs) == len(enabledOrdered) {
		for _, it := range enabledOrdered {
			e.syncRowInputs(it.key)
		}
		return
	}
	e.lastOrderSig = sig
	e.layersBox.Objects = nil
	clear(e.rowRefs)

	if len(ordered) == 0 {
		emptyLbl := widget.NewLabel("Enable at least one service (Chat TTS, Chat Logging, Voice Subtitles, or a plugin widget) to configure modules here.")
		emptyLbl.Wrapping = fyne.TextWrapWord
		e.layersBox.Objects = []fyne.CanvasObject{NewSubgroupBox(container.NewThemeOverride(emptyLbl, sharedMutedTextTheme))}
		e.layersBox.Refresh()
		return
	}

	cards := make([]fyne.CanvasObject, 0, len(ordered))
	enabledIdx := 0
	for _, item := range ordered {
		it := item
		isPlugin := strings.HasPrefix(it.key, "plugin:")

		if !it.enabled {
			enableCheck := widget.NewCheck(it.title, nil)
			enableCheck.SetChecked(false)
			enableCheck.OnChanged = func(checked bool) {
				if e.syncing {
					return
				}
				e.setCoreModuleEnabled(it.key, checked)
			}
			cards = append(cards, NewRowCard(enableCheck))
			continue
		}

		rowIdx := enabledIdx
		enabledIdx++

		upBtn := widget.NewButtonWithIcon("", theme.MoveUpIcon(), func() {
			e.moveLayer(it.key, -1)
		})
		upBtn.Importance = widget.LowImportance
		if rowIdx == 0 {
			upBtn.Disable()
		}

		downBtn := widget.NewButtonWithIcon("", theme.MoveDownIcon(), func() {
			e.moveLayer(it.key, +1)
		})
		downBtn.Importance = widget.LowImportance
		if rowIdx == len(enabledOrdered)-1 {
			downBtn.Disable()
		}

		visCheck := widget.NewCheck(it.title, nil)
		visCheck.SetChecked(it.rect.Visible)
		visCheck.OnChanged = func(checked bool) {
			if e.syncing {
				return
			}
			if !isPlugin {
				e.setCoreModuleEnabled(it.key, checked)
				return
			}
			cur := e.layoutMap[it.key]
			cur.Visible = checked
			e.layoutMap[it.key] = cur
			e.syncStageFromState()
			e.commitNow("Updated module visibility.")
		}

		summaryLbl := widget.NewLabel("")
		topRow := container.NewBorder(
			nil, nil,
			container.NewHBox(upBtn, downBtn, visCheck),
			summaryLbl,
		)

		scaleLbl := widget.NewLabel(fmt.Sprintf("%d%%", it.rect.Scale))
		scaleSld := widget.NewSlider(50, 200)
		scaleSld.Step = 1
		scaleSld.Value = float64(it.rect.Scale)
		scaleSld.OnChanged = func(val float64) {
			if e.syncing {
				return
			}
			sc := max(50, min(200, int(math.Round(val))))
			cur := e.layoutMap[it.key]
			cur.Scale = sc
			e.layoutMap[it.key] = cur
			scaleLbl.SetText(fmt.Sprintf("%d%%", sc))
			e.syncStageFromState()
			e.syncRowLabels()
			e.scheduleSave("Auto-saved widget scale.")
		}

		alignBtn := func(lbl string, fn func(r *ws.UnifiedWidgetLayout)) *widget.Button {
			b := widget.NewButton(lbl, func() {
				cur := e.layoutMap[it.key]
				fn(&cur)
				cur.X = clampCanvasFloat(math.Round(cur.X*10)/10, 0, 100-cur.W)
				cur.Y = clampCanvasFloat(math.Round(cur.Y*10)/10, 0, 100-cur.H)
				e.layoutMap[it.key] = cur
				e.syncRowInputs(it.key)
				e.syncStageFromState()
				e.syncRowLabels()
				e.commitNow("Aligned module on Unified Canvas.")
			})
			b.Importance = widget.LowImportance
			return b
		}
		alignRow := container.NewHBox(
			alignBtn("Left", func(r *ws.UnifiedWidgetLayout) { r.X = 0 }),
			alignBtn("Center H", func(r *ws.UnifiedWidgetLayout) { r.X = (100 - r.W) / 2 }),
			alignBtn("Right", func(r *ws.UnifiedWidgetLayout) { r.X = 100 - r.W }),
			alignBtn("Center V", func(r *ws.UnifiedWidgetLayout) { r.Y = (100 - r.H) / 2 }),
		)

		scaleRow := container.NewBorder(
			nil, nil,
			widget.NewLabel("Scale:"),
			container.NewHBox(container.New(&fixedWidthLayout{width: 48}, scaleLbl), alignRow),
			scaleSld,
		)

		makeCoordEntry := func(field string, initial float64) *ScrollPassEntry {
			ent := NewScrollPassEntry()
			ent.SetText(fmt.Sprintf("%.1f", initial))
			commitCoord := func(raw string) {
				if e.syncing {
					return
				}
				val, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
				if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
					e.syncRowInputs(it.key)
					return
				}
				val = math.Round(val*10) / 10
				cur := e.layoutMap[it.key]
				switch field {
				case "x":
					cur.X = clampCanvasFloat(val, 0, 100-cur.W)
				case "y":
					cur.Y = clampCanvasFloat(val, 0, 100-cur.H)
				case "w":
					cur.W = clampCanvasFloat(val, max(8.0, it.minW), 100-cur.X)
				case "h":
					cur.H = clampCanvasFloat(val, max(6.0, it.minH), 100-cur.Y)
				}
				e.layoutMap[it.key] = cur
				e.syncRowInputs(it.key)
				e.syncStageFromState()
				e.syncRowLabels()
				e.commitNow("Updated module geometry.")
			}
			ent.OnSubmitted = commitCoord
			return ent
		}

		xEnt := makeCoordEntry("x", it.rect.X)
		yEnt := makeCoordEntry("y", it.rect.Y)
		wEnt := makeCoordEntry("w", it.rect.W)
		hEnt := makeCoordEntry("h", it.rect.H)

		applyCoordsBtn := widget.NewButton("Set", func() {
			if e.syncing {
				return
			}
			parseField := func(raw string, fallback float64) float64 {
				val, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
				if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
					return fallback
				}
				return math.Round(val*10) / 10
			}
			cur := e.layoutMap[it.key]
			// Clamp dimensions first so X/Y clamp against the new W/H atomically in a single commit.
			cur.W = clampCanvasFloat(parseField(wEnt.Text, cur.W), max(8.0, it.minW), 100)
			cur.H = clampCanvasFloat(parseField(hEnt.Text, cur.H), max(6.0, it.minH), 100)
			cur.X = clampCanvasFloat(parseField(xEnt.Text, cur.X), 0, 100-cur.W)
			cur.Y = clampCanvasFloat(parseField(yEnt.Text, cur.Y), 0, 100-cur.H)
			e.layoutMap[it.key] = cur
			e.syncRowInputs(it.key)
			e.syncStageFromState()
			e.syncRowLabels()
			e.commitNow("Updated module geometry.")
		})
		applyCoordsBtn.Importance = widget.LowImportance

		coordGrid := container.NewGridWithColumns(4,
			NewFormRow(36, "X %", xEnt),
			NewFormRow(36, "Y %", yEnt),
			NewFormRow(38, "W %", wEnt),
			NewFormRow(38, "H %", hEnt),
		)
		coordRow := container.NewBorder(nil, nil, nil, applyCoordsBtn, coordGrid)

		e.rowRefs[it.key] = &canvasModuleRowRefs{
			key:        it.key,
			upBtn:      upBtn,
			downBtn:    downBtn,
			visCheck:   visCheck,
			summaryLbl: summaryLbl,
			scaleLbl:   scaleLbl,
			scaleSld:   scaleSld,
			xEntry:     xEnt,
			yEntry:     yEnt,
			wEntry:     wEnt,
			hEntry:     hEnt,
		}

		cardItems := []fyne.CanvasObject{
			topRow,
			scaleRow,
			coordRow,
		}
		if styleContent := e.moduleStyleContent(it.key); styleContent != nil {
			var onRelayout func()
			if e.settings != nil {
				onRelayout = e.settings.refreshOverlayLayout
			}
			cardItems = append(cardItems, newOverlayFoldingSection("Style & Options", styleContent, onRelayout))
		}
		cards = append(cards, NewRowCard(container.NewVBox(cardItems...)))
	}

	e.layersBox.Objects = cards
	e.layersBox.Refresh()
}

func (e *overlayCanvasEditor) moveLayer(key string, delta int) {
	ordered := e.enabledSortedDescending()
	idx := -1
	for i, it := range ordered {
		if it.key == key {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	target := idx + delta
	if target < 0 || target >= len(ordered) {
		return
	}
	ordered[idx], ordered[target] = ordered[target], ordered[idx]
	total := len(ordered)
	for i, it := range ordered {
		cur := e.layoutMap[it.key]
		cur.Z = total - i
		e.layoutMap[it.key] = cur
	}
	e.selectedKey = key
	e.rebuildLayerRowsIfNeeded()
	e.syncStageFromState()
	e.syncRowLabels()
	e.commitNow("Updated layer order.")
}

func (e *overlayCanvasEditor) syncRowInputs(key string) {
	ref, ok := e.rowRefs[key]
	if !ok || ref == nil {
		return
	}
	cur := e.layoutMap[key]
	e.syncing = true
	defer func() { e.syncing = false }()

	if ref.visCheck != nil {
		ref.visCheck.SetChecked(cur.Visible)
	}
	if ref.scaleSld != nil {
		ref.scaleSld.Value = float64(cur.Scale)
		ref.scaleSld.Refresh()
	}
	if ref.scaleLbl != nil {
		ref.scaleLbl.SetText(fmt.Sprintf("%d%%", cur.Scale))
	}
	if ref.xEntry != nil {
		ref.xEntry.SetText(fmt.Sprintf("%.1f", cur.X))
	}
	if ref.yEntry != nil {
		ref.yEntry.SetText(fmt.Sprintf("%.1f", cur.Y))
	}
	if ref.wEntry != nil {
		ref.wEntry.SetText(fmt.Sprintf("%.1f", cur.W))
	}
	if ref.hEntry != nil {
		ref.hEntry.SetText(fmt.Sprintf("%.1f", cur.H))
	}
}

func (e *overlayCanvasEditor) syncRowLabels() {
	for k, ref := range e.rowRefs {
		if ref == nil || ref.summaryLbl == nil {
			continue
		}
		cur := e.layoutMap[k]
		pxW := int(math.Round(cur.W * float64(e.canvasW) / 100.0))
		pxH := int(math.Round(cur.H * float64(e.canvasH) / 100.0))
		ref.summaryLbl.SetText(fmt.Sprintf("Z:%d · %.1f%%, %.1f%% · %d×%d (%d%%)", cur.Z, cur.X, cur.Y, pxW, pxH, cur.Scale))
	}
}

func (e *overlayCanvasEditor) resetToDefaults() {
	if e.tasks != nil {
		e.tasks.CancelKey("save")
	}
	e.pendingSave.Store(nil)

	e.canvasW = 1920
	e.canvasH = 1080
	e.layoutMap = ws.DefaultUnifiedLayout(e.pluginWidgets)
	e.lastOrderSig = ""

	e.syncResolutionControls()
	e.rebuildLayerRowsIfNeeded()
	e.syncStageFromState()
	e.syncRowLabels()
	e.persistSnapshot(1920, 1080, "", "Reset Unified Canvas Layout to 1920×1080 Default.", false)
}

func (e *overlayCanvasEditor) Close() {
	if e == nil {
		return
	}
	e.closed.Store(true)
	if e.tasks != nil {
		e.tasks.CloseWithTimeout(time.Second)
	}
	if snap := e.pendingSave.Swap(nil); snap != nil && e.settings != nil && e.settings.session != nil {
		e.persistSnapshot(snap.w, snap.h, snap.layoutJSON, "", false)
	}
	if e.ownBus && e.bus != nil {
		e.bus.Close()
		e.ownBus = false
	}
}

func (e *overlayCanvasEditor) hasPendingSave() bool {
	return e != nil && e.tasks != nil && e.tasks.PendingKeyCount() > 0
}

func (e *overlayCanvasEditor) scheduleSave(statusMsg string) {
	if e.closed.Load() {
		return
	}
	w := e.canvasW
	h := e.canvasH
	layoutJSON := ws.MarshalUnifiedLayout(e.layoutMap)
	e.pendingSave.Store(&canvasPendingSave{w: w, h: h, layoutJSON: layoutJSON})

	e.tasks.RunDebounced("save", 150*time.Millisecond, func(ctx context.Context) UIEvent {
		if e.closed.Load() || ctx.Err() != nil {
			return nil
		}
		e.pendingSave.Store(nil)
		e.persistSnapshot(w, h, layoutJSON, statusMsg, true)
		return nil
	})
}

func (e *overlayCanvasEditor) commitNow(statusMsg string) {
	e.pendingSave.Store(nil)
	if e.tasks != nil {
		e.tasks.CancelKey("save")
	}

	layoutJSON := ws.MarshalUnifiedLayout(e.layoutMap)
	e.persistSnapshot(e.canvasW, e.canvasH, layoutJSON, statusMsg, false)
}

func (e *overlayCanvasEditor) persistSnapshot(w, h int, layoutJSON, statusMsg string, asyncUI bool) {
	if e.settings == nil {
		return
	}
	uw, uh := config.NormalizeUnifiedOverlaySize(w, h)
	if e.settings.session != nil {
		_ = e.settings.session.SaveUnifiedLayout(uw, uh, layoutJSON)
		if srv := e.settings.session.WSServer(); srv != nil {
			srv.BroadcastOverlayReload()
		}
		if statusMsg != "" {
			if asyncUI {
				if !e.closed.Load() && e.bus != nil {
					e.bus.Post(func() {
						if !e.closed.Load() {
							e.settings.setStatus(statusMsg)
						}
					})
				}
			} else if !e.closed.Load() {
				e.settings.setStatus(statusMsg)
			}
		}
		return
	}
	applyAndNotify := func() {
		e.settings.updateConfig(func(c *config.Config) {
			c.WebSocket.UnifiedOverlayWidth = uw
			c.WebSocket.UnifiedOverlayHeight = uh
			c.WebSocket.UnifiedLayoutJSON = layoutJSON
		})
		if statusMsg != "" {
			e.settings.setStatus(statusMsg)
		}
	}
	if asyncUI {
		if !e.closed.Load() && e.bus != nil {
			e.bus.Post(func() {
				if !e.closed.Load() {
					applyAndNotify()
				}
			})
		}
	} else {
		applyAndNotify()
	}
}
