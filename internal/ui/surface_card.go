package ui

import (
	"fmt"
	"image/color"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type badgeTone int

const (
	badgeSlate badgeTone = iota
	badgeSky
	badgeEmerald
	badgeAmber
	badgeRose
)

// SectionCard renders an elevated Obsidian Slate section card with a distinct header band,
// vertical Sky Blue accent indicator, muted subtitle, optional right-hand header slot, and 1px border.
type SectionCard struct {
	widget.BaseWidget
	Title       string
	Subtitle    string
	Content     fyne.CanvasObject
	HeaderRight fyne.CanvasObject
	AccentColor color.Color
	Highlighted bool
}

// NewSectionCard creates a styled SectionCard with title, subtitle, and body content.
func NewSectionCard(title, subtitle string, content fyne.CanvasObject) *SectionCard {
	c := &SectionCard{
		Title:       title,
		Subtitle:    subtitle,
		Content:     content,
		AccentColor: colorSkyBlue,
	}
	c.ExtendBaseWidget(c)
	return c
}

// SetContent replaces the card's body object and refreshes the card.
func (c *SectionCard) SetContent(content fyne.CanvasObject) {
	c.Content = content
	c.Refresh()
}

// SetHeaderRight attaches an optional header-right accessory object (such as a status pill).
func (c *SectionCard) SetHeaderRight(obj fyne.CanvasObject) {
	c.HeaderRight = obj
	c.Refresh()
}

// SetHighlighted toggles the Sky Blue focus border highlight used when jumping to a setting.
func (c *SectionCard) SetHighlighted(highlighted bool) {
	if c.Highlighted == highlighted {
		return
	}
	c.Highlighted = highlighted
	c.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (c *SectionCard) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(colorCardSurface)
	bg.CornerRadius = 10
	bg.StrokeColor = colorCardBorder
	bg.StrokeWidth = 1

	headerBg := canvas.NewRectangle(colorCardHeader)
	headerBg.CornerRadius = 9

	headerFlat := canvas.NewRectangle(colorCardHeader)
	headerSep := canvas.NewRectangle(colorCardHeaderSep)

	accentCol := c.AccentColor
	if accentCol == nil {
		accentCol = colorSkyBlue
	}
	accentBar := canvas.NewRectangle(accentCol)
	accentBar.CornerRadius = 2

	titleText := canvas.NewText(c.Title, colorChromeWhite)
	titleText.TextStyle = fyne.TextStyle{Bold: true}
	titleText.TextSize = 18

	subLabel := widget.NewLabel(c.Subtitle)
	subLabel.Wrapping = fyne.TextWrapWord
	subWrap := container.NewThemeOverride(subLabel, sharedMutedTextTheme)

	r := &sectionCardRenderer{
		card:       c,
		bg:         bg,
		headerBg:   headerBg,
		headerFlat: headerFlat,
		headerSep:  headerSep,
		accentBar:  accentBar,
		titleText:  titleText,
		subLabel:   subLabel,
		subWrap:    subWrap,
	}
	r.syncState()
	return r
}

type sectionCardRenderer struct {
	card       *SectionCard
	bg         *canvas.Rectangle
	headerBg   *canvas.Rectangle
	headerFlat *canvas.Rectangle
	headerSep  *canvas.Rectangle
	accentBar  *canvas.Rectangle
	titleText  *canvas.Text
	subLabel   *widget.Label
	subWrap    fyne.CanvasObject
}

const (
	scMarginX    float32 = 6
	scMarginY    float32 = 2
	scPadX       float32 = 13
	scPadTop     float32 = 7
	scPadBottom  float32 = 10
	scHdrPadTop  float32 = 6
	scHdrPadBot  float32 = 6
	scAccentW    float32 = 3
	scAccentGap  float32 = 9
	scTitleSubGp float32 = 0
)

func (r *sectionCardRenderer) hasHeader() bool {
	return strings.TrimSpace(r.card.Title) != "" ||
		strings.TrimSpace(r.card.Subtitle) != "" ||
		r.card.HeaderRight != nil
}

func (r *sectionCardRenderer) subtitleHeightEstimate(textW float32) float32 {
	sub := strings.TrimSpace(r.card.Subtitle)
	if sub == "" {
		return 0
	}
	sz := fyne.MeasureText(sub, 12.5, fyne.TextStyle{})
	lines := max(int((sz.Width+max(textW, 240)-1)/max(textW, 240)), 1)
	lineH := max(sz.Height, 15)
	// Account for widget.Label's built-in top/bottom inner padding once.
	return float32(lines)*lineH + 14
}

func (r *sectionCardRenderer) headerHeight(cardW float32) (hdrH float32, textX float32, textW float32, titleH float32, subH float32, rightSz fyne.Size) {
	if !r.hasHeader() {
		return 0, 0, 0, 0, 0, fyne.Size{}
	}
	innerW := max(cardW-2*scPadX, 80)
	var rightReserved float32
	if r.card.HeaderRight != nil && r.card.HeaderRight.Visible() {
		rightSz = r.card.HeaderRight.MinSize()
		rightReserved = rightSz.Width + 12
	}
	textX = scMarginX + scPadX + scAccentW + scAccentGap
	textW = max(innerW-scAccentW-scAccentGap-rightReserved, 80)

	if strings.TrimSpace(r.card.Title) != "" {
		titleH = r.titleText.MinSize().Height
	}
	if strings.TrimSpace(r.card.Subtitle) != "" {
		est := r.subtitleHeightEstimate(textW)
		r.subWrap.Resize(fyne.NewSize(textW, est))
		subH = max(r.subWrap.MinSize().Height, est)
	}
	textBlockH := titleH
	if titleH > 0 && subH > 0 {
		textBlockH += scTitleSubGp
	}
	textBlockH += subH
	blockH := max(textBlockH, rightSz.Height)
	hdrBot := scHdrPadBot
	if subH > 0 {
		hdrBot = 1
	}
	hdrH = scHdrPadTop + blockH + hdrBot
	return hdrH, textX, textW, titleH, subH, rightSz
}

func (r *sectionCardRenderer) MinSize() fyne.Size {
	var minW float32 = 240
	hasBody := r.card.Content != nil && r.card.Content.Visible()
	var contentMin fyne.Size
	if hasBody {
		contentMin = r.card.Content.MinSize()
		minW = max(minW, contentMin.Width+2*scPadX+2*scMarginX)
	}
	hasHdr := r.hasHeader()
	if hasHdr {
		hdrNeedW := scMarginX*2 + scPadX*2 + scAccentW + scAccentGap + r.titleText.MinSize().Width
		if r.card.HeaderRight != nil && r.card.HeaderRight.Visible() {
			hdrNeedW += r.card.HeaderRight.MinSize().Width + 16
		}
		minW = max(minW, hdrNeedW)
	}

	layoutW := max(r.card.Size().Width, minW)
	cardW := max(layoutW-2*scMarginX, 240)
	hdrH, _, _, _, _, _ := r.headerHeight(cardW)
	if hasHdr && !hasBody {
		return fyne.NewSize(minW, 2*scMarginY+hdrH+2)
	}
	topOffset := scPadTop
	if hdrH > 0 {
		topOffset = hdrH + 1 + scPadTop
	}
	bodyH := float32(0)
	if hasBody {
		bodyH = contentMin.Height
	}
	return fyne.NewSize(minW, 2*scMarginY+topOffset+bodyH+scPadBottom)
}

func (r *sectionCardRenderer) Layout(size fyne.Size) {
	cardW := max(size.Width-2*scMarginX, 0)
	cardH := max(size.Height-2*scMarginY, 0)

	r.bg.Move(fyne.NewPos(scMarginX, scMarginY))
	r.bg.Resize(fyne.NewSize(cardW, cardH))

	hasHdr := r.hasHeader()
	hasBody := r.card.Content != nil && r.card.Content.Visible()
	bodyTop := scMarginY + scPadTop

	if hasHdr {
		innerW := max(cardW-2*scPadX, 40)
		var rightSz fyne.Size
		var rightReserved float32
		if r.card.HeaderRight != nil && r.card.HeaderRight.Visible() {
			rightSz = r.card.HeaderRight.MinSize()
			rightReserved = rightSz.Width + 12
		}
		textX := scMarginX + scPadX + scAccentW + scAccentGap
		textW := max(innerW-scAccentW-scAccentGap-rightReserved, 60)

		var titleH, subH float32
		if strings.TrimSpace(r.card.Title) != "" {
			titleH = r.titleText.MinSize().Height
		}
		if strings.TrimSpace(r.card.Subtitle) != "" {
			r.subWrap.Resize(fyne.NewSize(textW, r.subtitleHeightEstimate(textW)))
			subH = max(r.subWrap.MinSize().Height, r.subtitleHeightEstimate(textW))
		}
		textBlockH := titleH
		if titleH > 0 && subH > 0 {
			textBlockH += scTitleSubGp
		}
		textBlockH += subH
		blockH := max(textBlockH, rightSz.Height)
		hdrBot := scHdrPadBot
		if subH > 0 {
			hdrBot = 1
		}
		hdrH := scHdrPadTop + blockH + hdrBot

		hdrW := max(cardW-2, 0)
		r.headerBg.Show()
		r.headerBg.Move(fyne.NewPos(scMarginX+1, scMarginY+1))
		if !hasBody {
			r.headerBg.Resize(fyne.NewSize(hdrW, max(cardH-2, 0)))
			r.headerFlat.Hide()
			r.headerSep.Hide()
		} else {
			r.headerBg.Resize(fyne.NewSize(hdrW, max(hdrH-1, 0)))
			flatH := min(float32(12), max(hdrH-1, 0))
			r.headerFlat.Show()
			r.headerFlat.Move(fyne.NewPos(scMarginX+1, scMarginY+hdrH-flatH))
			r.headerFlat.Resize(fyne.NewSize(hdrW, flatH))

			r.headerSep.Show()
			r.headerSep.Move(fyne.NewPos(scMarginX+1, scMarginY+hdrH))
			r.headerSep.Resize(fyne.NewSize(hdrW, 1))
		}

		accentTop := scMarginY + scHdrPadTop + 2
		accentH := max(textBlockH-4, 14)
		r.accentBar.Show()
		r.accentBar.Move(fyne.NewPos(scMarginX+scPadX, accentTop))
		r.accentBar.Resize(fyne.NewSize(scAccentW, accentH))

		curY := scMarginY + scHdrPadTop + (blockH-textBlockH)/2
		if strings.TrimSpace(r.card.Title) != "" {
			r.titleText.Show()
			r.titleText.Move(fyne.NewPos(textX, curY))
			r.titleText.Resize(fyne.NewSize(textW, titleH))
			curY += titleH + scTitleSubGp
		} else {
			r.titleText.Hide()
		}
		if strings.TrimSpace(r.card.Subtitle) != "" {
			r.subWrap.Show()
			r.subWrap.Move(fyne.NewPos(textX, curY))
			r.subWrap.Resize(fyne.NewSize(textW, subH))
		} else {
			r.subWrap.Hide()
		}
		if r.card.HeaderRight != nil && r.card.HeaderRight.Visible() {
			rx := scMarginX + cardW - scPadX - rightSz.Width
			ry := scMarginY + (hdrH-rightSz.Height)/2
			r.card.HeaderRight.Move(fyne.NewPos(rx, ry))
			r.card.HeaderRight.Resize(rightSz)
		}

		bodyTop = scMarginY + hdrH + 1 + scPadTop
	} else {
		r.headerBg.Hide()
		r.headerFlat.Hide()
		r.headerSep.Hide()
		r.accentBar.Hide()
		r.titleText.Hide()
		r.subWrap.Hide()
	}

	if hasBody {
		contentW := max(cardW-2*scPadX, 0)
		availH := max(size.Height-bodyTop-scMarginY-scPadBottom, 0)
		r.card.Content.Move(fyne.NewPos(scMarginX+scPadX, bodyTop))
		r.card.Content.Resize(fyne.NewSize(contentW, availH))
	}
}

func (r *sectionCardRenderer) syncState() {
	r.titleText.Text = r.card.Title
	if r.subLabel.Text != r.card.Subtitle {
		r.subLabel.SetText(r.card.Subtitle)
	}
	if r.card.AccentColor != nil {
		r.accentBar.FillColor = r.card.AccentColor
	} else {
		r.accentBar.FillColor = colorSkyBlue
	}
	if r.card.Highlighted {
		r.bg.StrokeColor = colorSkyBlue
		r.bg.StrokeWidth = 2
	} else {
		r.bg.StrokeColor = colorCardBorder
		r.bg.StrokeWidth = 1
	}
}

func (r *sectionCardRenderer) Refresh() {
	r.syncState()
	r.bg.Refresh()
	r.headerBg.Refresh()
	r.headerFlat.Refresh()
	r.headerSep.Refresh()
	r.accentBar.Refresh()
	r.titleText.Refresh()
	r.Layout(r.card.Size())
	canvas.Refresh(r.card)
}

func (r *sectionCardRenderer) Objects() []fyne.CanvasObject {
	objs := []fyne.CanvasObject{
		r.bg,
		r.headerBg,
		r.headerFlat,
		r.headerSep,
		r.accentBar,
		r.titleText,
		r.subWrap,
	}
	if r.card.HeaderRight != nil {
		objs = append(objs, r.card.HeaderRight)
	}
	if r.card.Content != nil {
		objs = append(objs, r.card.Content)
	}
	return objs
}

func (r *sectionCardRenderer) Destroy() {}

// paddingLayout applies asymmetric horizontal/vertical inner padding around child objects.
type paddingLayout struct {
	padLeft, padTop, padRight, padBottom float32
	sectionTitle                         string
}

func (l *paddingLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	w := max(size.Width-l.padLeft-l.padRight, 0)
	h := max(size.Height-l.padTop-l.padBottom, 0)
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		obj.Move(fyne.NewPos(l.padLeft, l.padTop))
		obj.Resize(fyne.NewSize(w, h))
	}
}

func (l *paddingLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	var maxW, maxH float32
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		ms := obj.MinSize()
		maxW = max(maxW, ms.Width)
		maxH = max(maxH, ms.Height)
	}
	return fyne.NewSize(maxW+l.padLeft+l.padRight, maxH+l.padTop+l.padBottom)
}

func newPaddingBox(padLeft, padTop, padRight, padBottom float32, child fyne.CanvasObject) fyne.CanvasObject {
	return container.New(&paddingLayout{
		padLeft:   padLeft,
		padTop:    padTop,
		padRight:  padRight,
		padBottom: padBottom,
	}, child)
}

type fixedWidthLayout struct {
	width float32
}

func (l *fixedWidthLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		ms := obj.MinSize()
		y := max((size.Height-ms.Height)/2, 0)
		obj.Move(fyne.NewPos(0, y))
		obj.Resize(fyne.NewSize(min(l.width, size.Width), ms.Height))
	}
}

func (l *fixedWidthLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	var maxH float32
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		maxH = max(maxH, obj.MinSize().Height)
	}
	return fyne.NewSize(l.width, maxH)
}

type minWidthLayout struct {
	minWidth float32
}

func (l *minWidthLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		ms := obj.MinSize()
		y := max((size.Height-ms.Height)/2, 0)
		obj.Move(fyne.NewPos(0, y))
		obj.Resize(fyne.NewSize(size.Width, ms.Height))
	}
}

func (l *minWidthLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	maxW := l.minWidth
	var maxH float32
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		ms := obj.MinSize()
		maxW = max(maxW, ms.Width)
		maxH = max(maxH, ms.Height)
	}
	return fyne.NewSize(maxW, maxH)
}

type vCenterRuleLayout struct{}

func (l *vCenterRuleLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		h := obj.MinSize().Height
		y := max((size.Height-h)/2, 0)
		obj.Move(fyne.NewPos(0, y))
		obj.Resize(fyne.NewSize(size.Width, h))
	}
}

func (l *vCenterRuleLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	var minSz fyne.Size
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		ms := obj.MinSize()
		minSz.Width = max(minSz.Width, ms.Width)
		minSz.Height = max(minSz.Height, ms.Height)
	}
	return minSz
}

// NewSubsectionHeader renders a distinct Tier-2 section marker with a Sky Blue vertical accent pill,
// uppercase Sky 300 label, and an extending horizontal rule.
func NewSubsectionHeader(title string) fyne.CanvasObject {
	dot := canvas.NewRectangle(colorSkyBlue)
	dot.CornerRadius = 2
	dot.SetMinSize(fyne.NewSize(3, 14))

	lbl := canvas.NewText(strings.ToUpper(strings.TrimSpace(title)), colorSkySoft)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 13

	rule := canvas.NewRectangle(colorRowBorder)
	rule.SetMinSize(fyne.NewSize(16, 1))

	row := container.NewBorder(
		nil,
		nil,
		container.NewHBox(container.NewCenter(dot), lbl),
		nil,
		container.New(&vCenterRuleLayout{}, rule),
	)
	return container.New(&paddingLayout{
		padLeft:      0,
		padTop:       10,
		padRight:     0,
		padBottom:    4,
		sectionTitle: strings.TrimSpace(title),
	}, row)
}

// NewSubgroupBox frames a related group of settings inside a subtle inset panel.
func NewSubgroupBox(content fyne.CanvasObject) fyne.CanvasObject {
	bg := canvas.NewRectangle(colorSubgroupSurface)
	bg.CornerRadius = 8
	bg.StrokeColor = colorCardHeaderSep
	bg.StrokeWidth = 1
	return container.NewStack(bg, newPaddingBox(12, 8, 12, 8, content))
}

// NewRowCard frames a repeating item row (command, trigger, viewer, model pack, provider) cleanly.
func NewRowCard(content fyne.CanvasObject) fyne.CanvasObject {
	bg := canvas.NewRectangle(colorRowSurface)
	bg.CornerRadius = 8
	bg.StrokeColor = colorRowBorder
	bg.StrokeWidth = 1
	inner := container.NewStack(bg, newPaddingBox(12, 8, 12, 8, content))
	return newPaddingBox(0, 2, 0, 2, inner)
}

// NewCompactRowCard frames a dense repeating row with tightened vertical padding.
func NewCompactRowCard(content fyne.CanvasObject) fyne.CanvasObject {
	bg := canvas.NewRectangle(colorRowSurface)
	bg.CornerRadius = 8
	bg.StrokeColor = colorRowBorder
	bg.StrokeWidth = 1
	inner := container.NewStack(bg, newPaddingBox(12, 5, 12, 5, content))
	return newPaddingBox(0, 1, 0, 1, inner)
}

// rowCardBorderLayout places a full-bleed background rect alongside left, right, and centered children
// inside a single container so tests inspecting direct Border children still locate left/right containers.
type rowCardBorderLayout struct {
	padX, padY float32
	gap        float32
}

func (l *rowCardBorderLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	if len(objects) < 4 {
		return
	}
	bg, center, left, right := objects[0], objects[1], objects[2], objects[3]
	if bg != nil && bg.Visible() {
		bg.Move(fyne.NewPos(0, 0))
		bg.Resize(size)
	}
	innerH := max(size.Height-l.padY*2, 0)
	var leftW, rightW float32
	if left != nil && left.Visible() {
		ms := left.MinSize()
		leftW = ms.Width
		h := min(ms.Height, innerH)
		if ms.Height <= 0 {
			h = innerH
		}
		y := l.padY + max((innerH-h)/2, 0)
		left.Move(fyne.NewPos(l.padX, y))
		left.Resize(fyne.NewSize(leftW, h))
	}
	if right != nil && right.Visible() {
		ms := right.MinSize()
		rightW = ms.Width
		h := min(ms.Height, innerH)
		if ms.Height <= 0 {
			h = innerH
		}
		y := l.padY + max((innerH-h)/2, 0)
		x := max(size.Width-l.padX-rightW, l.padX)
		right.Move(fyne.NewPos(x, y))
		right.Resize(fyne.NewSize(rightW, h))
	}
	if center != nil && center.Visible() {
		x := l.padX
		if leftW > 0 {
			x += leftW + l.gap
		}
		endX := size.Width - l.padX
		if rightW > 0 {
			endX -= rightW + l.gap
		}
		cw := max(endX-x, 0)
		ch := center.MinSize().Height
		if ch <= 0 || ch > innerH {
			ch = innerH
		}
		y := l.padY + max((innerH-ch)/2, 0)
		center.Move(fyne.NewPos(x, y))
		center.Resize(fyne.NewSize(cw, ch))
	}
}

func (l *rowCardBorderLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	if len(objects) < 4 {
		return fyne.Size{}
	}
	_, center, left, right := objects[0], objects[1], objects[2], objects[3]
	var w, h float32
	if left != nil && left.Visible() {
		ms := left.MinSize()
		w += ms.Width + l.gap
		h = max(h, ms.Height)
	}
	if center != nil && center.Visible() {
		ms := center.MinSize()
		w += ms.Width
		h = max(h, ms.Height)
	}
	if right != nil && right.Visible() {
		ms := right.MinSize()
		w += ms.Width + l.gap
		h = max(h, ms.Height)
	}
	return fyne.NewSize(w+l.padX*2, h+l.padY*2)
}

// NewBorderRowCard renders a bordered row card preserving left and right as direct container children.
func NewBorderRowCard(left, right, center fyne.CanvasObject) *fyne.Container {
	bg := canvas.NewRectangle(colorRowSurface)
	bg.CornerRadius = 8
	bg.StrokeColor = colorRowBorder
	bg.StrokeWidth = 1
	return container.New(&rowCardBorderLayout{padX: 10, padY: 1, gap: 8}, bg, center, left, right)
}

// NewAccentRowCard frames a highlighted row card with a tonal fill, border, and 3px left accent bar.
func NewAccentRowCard(content fyne.CanvasObject, tone badgeTone) fyne.CanvasObject {
	fill, border, accent := badgeToneColors(tone)
	bg := canvas.NewRectangle(fill)
	bg.CornerRadius = 8
	bg.StrokeColor = border
	bg.StrokeWidth = 1

	bar := canvas.NewRectangle(accent)
	bar.CornerRadius = 2
	bar.SetMinSize(fyne.NewSize(3, 18))

	body := container.NewBorder(nil, nil, newPaddingBox(0, 0, 8, 0, bar), nil, content)
	inner := container.NewStack(bg, newPaddingBox(12, 9, 12, 9, body))
	return newPaddingBox(0, 2, 0, 2, inner)
}

func badgeToneColors(tone badgeTone) (fill, border, text color.NRGBA) {
	switch tone {
	case badgeSky:
		return color.NRGBA{R: 0x0E, G: 0x2F, B: 0x47, A: 0xFF}, color.NRGBA{R: 0x02, G: 0x84, B: 0xC7, A: 0xCC}, colorSkySoft
	case badgeEmerald:
		return color.NRGBA{R: 0x0E, G: 0x33, B: 0x22, A: 0xFF}, color.NRGBA{R: 0x22, G: 0xC5, B: 0x5E, A: 0x99}, color.NRGBA{R: 0x6E, G: 0xE7, B: 0xB7, A: 0xFF}
	case badgeAmber:
		return color.NRGBA{R: 0x3A, G: 0x28, B: 0x0C, A: 0xFF}, color.NRGBA{R: 0xF5, G: 0x9E, B: 0x0B, A: 0x99}, color.NRGBA{R: 0xFC, G: 0xD3, B: 0x4D, A: 0xFF}
	case badgeRose:
		return color.NRGBA{R: 0x3B, G: 0x16, B: 0x22, A: 0xFF}, color.NRGBA{R: 0xEF, G: 0x44, B: 0x44, A: 0x99}, color.NRGBA{R: 0xFC, G: 0xA5, B: 0xA5, A: 0xFF}
	default:
		return color.NRGBA{R: 0x24, G: 0x32, B: 0x48, A: 0xFF}, color.NRGBA{R: 0x64, G: 0x74, B: 0x8B, A: 0xCC}, color.NRGBA{R: 0xF1, G: 0xF5, B: 0xF9, A: 0xFF}
	}
}

// NewBadgePill renders a compact bordered status pill at 100% scale.
func NewBadgePill(text string, tone badgeTone) fyne.CanvasObject {
	return NewScaledBadgePill(text, tone, 1.0)
}

// NewScaledBadgePill renders a compact bordered status pill scaled by the given multiplier.
func NewScaledBadgePill(text string, tone badgeTone, scale float32) fyne.CanvasObject {
	if scale <= 0 {
		scale = 1.0
	}
	padS := chatPaddingScale(scale)
	fill, border, fg := badgeToneColors(tone)
	bg := canvas.NewRectangle(fill)
	bg.CornerRadius = 10 * padS
	bg.StrokeColor = border
	bg.StrokeWidth = 1

	lbl := canvas.NewText(text, fg)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 12.5 * scale

	padX := 10 * padS
	padY := 4 * padS
	return container.NewCenter(container.NewStack(bg, newPaddingBox(padX, padY, padX, padY, lbl)))
}

// NewScaledCustomBadgePill renders a compact bordered status pill tinted from an arbitrary accent color.
func NewScaledCustomBadgePill(text string, accent color.NRGBA, scale float32) fyne.CanvasObject {
	if scale <= 0 {
		scale = 1.0
	}
	padS := chatPaddingScale(scale)
	fill := blendNRGBA(colorObsidianSlate, accent, 0.22)
	border := color.NRGBA{R: accent.R, G: accent.G, B: accent.B, A: uint8(int(accent.A) * 0xCC / 0xFF)}
	fg := ensureReadableOnDark(accent)
	fg.A = 0xFF // keep pill text legible even when the accent is translucent

	bg := canvas.NewRectangle(fill)
	bg.CornerRadius = 10 * padS
	bg.StrokeColor = border
	bg.StrokeWidth = 1

	lbl := canvas.NewText(text, fg)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 12.5 * scale

	padX := 10 * padS
	padY := 4 * padS
	return container.NewCenter(container.NewStack(bg, newPaddingBox(padX, padY, padX, padY, lbl)))
}

func platformTagStyle(platform string) (label string, bgCol, fgCol color.NRGBA) {
	label = strings.ToUpper(strings.TrimSpace(platform))
	if label == "" {
		label = "CHAT"
	}
	bgCol = color.NRGBA{R: 0x33, G: 0x41, B: 0x55, A: 0xFF}
	fgCol = colorChromeWhite
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		label = "TWITCH"
		bgCol = color.NRGBA{R: 0x91, G: 0x46, B: 0xFF, A: 0xFF}
	case "youtube":
		label = "YOUTUBE"
		bgCol = color.NRGBA{R: 0xFF, G: 0x00, B: 0x33, A: 0xFF}
	case "kick":
		label = "KICK"
		bgCol = color.NRGBA{R: 0x53, G: 0xFC, B: 0x18, A: 0xFF}
		fgCol = color.NRGBA{R: 0x09, G: 0x0D, B: 0x16, A: 0xFF}
	case "tiktok":
		label = "TIKTOK"
		bgCol = color.NRGBA{R: 0x00, G: 0xF2, B: 0xFE, A: 0xFF}
		fgCol = color.NRGBA{R: 0x09, G: 0x0D, B: 0x16, A: 0xFF}
	case "stt":
		label = "STT"
		bgCol = color.NRGBA{R: 0x02, G: 0x84, B: 0xC7, A: 0xFF}
		fgCol = colorChromeWhite
	}
	return label, bgCol, fgCol
}

// NewScaledPlatformTagPill renders a compact brand-colored platform pill matching the OBS Chat Overlay tag style.
func NewScaledPlatformTagPill(platform string, scale float32) fyne.CanvasObject {
	if scale <= 0 {
		scale = 1.0
	}
	padS := chatPaddingScale(scale)
	label, bgCol, fgCol := platformTagStyle(platform)

	bg := canvas.NewRectangle(bgCol)
	bg.CornerRadius = 4 * padS

	lbl := canvas.NewText(label, fgCol)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 10.5 * scale

	padX := 6 * padS
	padY := 2 * padS
	return container.NewCenter(container.NewStack(bg, newPaddingBox(padX, padY, padX, padY, lbl)))
}

// NewCalloutBanner renders a non-italic word-wrapped informational or warning callout with a left accent bar.
func NewCalloutBanner(text string, tone badgeTone) fyne.CanvasObject {
	fill, border, accent := badgeToneColors(tone)
	bg := canvas.NewRectangle(fill)
	bg.CornerRadius = 8
	bg.StrokeColor = border
	bg.StrokeWidth = 1

	bar := canvas.NewRectangle(accent)
	bar.SetMinSize(fyne.NewSize(3, 16))
	bar.CornerRadius = 2

	iconRes := theme.InfoIcon()
	if tone == badgeAmber || tone == badgeRose {
		iconRes = theme.WarningIcon()
	}
	ico := widget.NewIcon(iconRes)

	lbl := widget.NewLabel(text)
	lbl.Wrapping = fyne.TextWrapWord

	body := container.NewBorder(nil, nil, container.NewHBox(bar, container.NewCenter(ico)), nil, container.NewThemeOverride(lbl, sharedSubtleTextTheme))
	return container.NewStack(bg, newPaddingBox(10, 8, 12, 8, body))
}

// NewFormRow aligns a fixed-width label column with a right-hand control so form fields share one vertical axis.
func NewFormRow(labelWidth float32, label string, control fyne.CanvasObject) fyne.CanvasObject {
	lbl := widget.NewLabel(label)
	left := container.New(&fixedWidthLayout{width: labelWidth}, container.NewThemeOverride(lbl, sharedSubtleTextTheme))
	return container.NewBorder(nil, nil, left, nil, control)
}

// NewStatTile renders an elevated metric summary card with a colored left accent bar.
func NewStatTile(label, value, subtext string, accent color.NRGBA) fyne.CanvasObject {
	tile, _ := NewStatTileWithValueRef(label, value, subtext, accent)
	return tile
}

// NewStatTileWithValueRef renders an elevated metric summary card and returns the value text object for live updates.
func NewStatTileWithValueRef(label, value, subtext string, accent color.NRGBA) (fyne.CanvasObject, *canvas.Text) {
	bg := canvas.NewRectangle(colorRowSurface)
	bg.CornerRadius = 8
	bg.StrokeColor = colorRowBorder
	bg.StrokeWidth = 1

	bar := canvas.NewRectangle(accent)
	bar.SetMinSize(fyne.NewSize(3, 24))
	bar.CornerRadius = 2

	titleLbl := canvas.NewText(strings.ToUpper(strings.TrimSpace(label)), colorSlateMuted)
	titleLbl.TextStyle = fyne.TextStyle{Bold: true}
	titleLbl.TextSize = 12.5

	valLbl := canvas.NewText(value, colorChromeWhite)
	valLbl.TextStyle = fyne.TextStyle{Bold: true}
	valLbl.TextSize = 20

	col := container.NewVBox(titleLbl, valLbl)
	if strings.TrimSpace(subtext) != "" {
		subTxt := canvas.NewText(subtext, colorSlateMuted)
		subTxt.TextSize = 12.5
		col.Add(subTxt)
	}

	inner := container.NewBorder(nil, nil, bar, nil, col)
	return container.NewStack(bg, newPaddingBox(12, 8, 14, 8, inner)), valLbl
}

// LevelMeter renders an Obsidian Slate horizontal audio/engine level bar whose fill starts at 0px width when value=0.
type LevelMeter struct {
	widget.BaseWidget
	value float64
}

// NewLevelMeter constructs a LevelMeter initialized to 0%.
func NewLevelMeter() *LevelMeter {
	m := &LevelMeter{}
	m.ExtendBaseWidget(m)
	return m
}

// SetValue updates the meter fill fraction in [0, 1].
func (m *LevelMeter) SetValue(v float64) {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	m.value = v
	m.Refresh()
}

// Value returns the current normalized level in [0, 1].
func (m *LevelMeter) Value() float64 {
	return m.value
}

// CreateRenderer implements fyne.Widget.
func (m *LevelMeter) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(colorInputWell)
	bg.CornerRadius = 6
	bg.StrokeColor = colorSlateBorder
	bg.StrokeWidth = 1

	fill := canvas.NewRectangle(colorSkyBlue)
	fill.CornerRadius = 5

	lbl := canvas.NewText("0%", colorSlateMuted)
	lbl.Alignment = fyne.TextAlignCenter
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 11.5

	return &levelMeterRenderer{m: m, bg: bg, fill: fill, lbl: lbl}
}

type levelMeterRenderer struct {
	m    *LevelMeter
	bg   *canvas.Rectangle
	fill *canvas.Rectangle
	lbl  *canvas.Text
}

func (r *levelMeterRenderer) Layout(size fyne.Size) {
	r.bg.Move(fyne.NewPos(0, 0))
	r.bg.Resize(size)

	innerW := max(size.Width-4, 0)
	innerH := max(size.Height-4, 0)
	fillW := float32(r.m.value) * innerW
	if fillW <= 0.5 {
		r.fill.Hide()
	} else {
		r.fill.Show()
		r.fill.Move(fyne.NewPos(2, 2))
		r.fill.Resize(fyne.NewSize(max(fillW, 6), innerH))
	}

	lblSz := r.lbl.MinSize()
	r.lbl.Move(fyne.NewPos(0, max((size.Height-lblSz.Height)/2, 0)))
	r.lbl.Resize(fyne.NewSize(size.Width, lblSz.Height))
}

func (r *levelMeterRenderer) MinSize() fyne.Size {
	return fyne.NewSize(120, 28)
}

func (r *levelMeterRenderer) Refresh() {
	pct := int(r.m.value*100 + 0.5)
	r.lbl.Text = fmt.Sprintf("%d%%", pct)
	if pct >= 45 {
		r.lbl.Color = colorObsidianSlate
	} else {
		r.lbl.Color = color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF}
	}
	r.lbl.Refresh()
	r.bg.Refresh()
	r.fill.Refresh()
	r.Layout(r.m.Size())
	canvas.Refresh(r.m)
}

func (r *levelMeterRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.fill, r.lbl}
}

func (r *levelMeterRenderer) Destroy() {}
