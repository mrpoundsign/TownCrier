package ui

import (
	"image/color"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// ---------------------------------------------------------------------------
// 1. Gap — Zero-draw fixed spacer replacing transparent canvas.NewRectangle hacks
// ---------------------------------------------------------------------------

// Gap occupies a fixed minimum size without issuing any GL/canvas draw calls.
type Gap struct {
	widget.BaseWidget
	minSize fyne.Size
}

// NewGap creates a zero-draw spacing widget of width w and height h.
func NewGap(w, h float32) *Gap {
	g := &Gap{minSize: fyne.NewSize(max(w, 0), max(h, 0))}
	g.ExtendBaseWidget(g)
	return g
}

// MinSize implements fyne.Widget.
func (g *Gap) MinSize() fyne.Size {
	g.ExtendBaseWidget(g)
	return g.minSize
}

// CreateRenderer implements fyne.Widget.
func (g *Gap) CreateRenderer() fyne.WidgetRenderer {
	return &gapRenderer{g: g}
}

type gapRenderer struct {
	g *Gap
}

func (r *gapRenderer) Layout(fyne.Size)             {}
func (r *gapRenderer) MinSize() fyne.Size           { return r.g.minSize }
func (r *gapRenderer) Refresh()                     {}
func (r *gapRenderer) Objects() []fyne.CanvasObject { return nil }
func (r *gapRenderer) Destroy()                     {}

// ---------------------------------------------------------------------------
// 2. Divider — Reusable 1px Obsidian Slate horizontal/vertical rule
// ---------------------------------------------------------------------------

// Divider renders a crisp 1px structural hairline in Obsidian Slate theme color.
type Divider struct {
	widget.BaseWidget
	vertical bool
	padX     float32
	padY     float32
	color    color.Color
}

// NewDivider creates a horizontal 1px divider with optional vertical padding.
func NewDivider(padY float32) *Divider {
	d := &Divider{padY: max(padY, 0), color: colorCardHeaderSep}
	d.ExtendBaseWidget(d)
	return d
}

// NewPaddedDivider creates a horizontal 1px divider with explicit horizontal and vertical padding.
func NewPaddedDivider(padX, padY float32) *Divider {
	d := &Divider{padX: max(padX, 0), padY: max(padY, 0), color: colorCardHeaderSep}
	d.ExtendBaseWidget(d)
	return d
}

// NewVerticalDivider creates a vertical 1px divider with optional horizontal padding.
func NewVerticalDivider(padX float32) *Divider {
	d := &Divider{vertical: true, padX: max(padX, 0), color: colorCardHeaderSep}
	d.ExtendBaseWidget(d)
	return d
}

// CreateRenderer implements fyne.Widget.
func (d *Divider) CreateRenderer() fyne.WidgetRenderer {
	col := d.color
	if col == nil {
		col = colorCardHeaderSep
	}
	line := canvas.NewRectangle(col)
	return &dividerRenderer{d: d, line: line}
}

type dividerRenderer struct {
	d    *Divider
	line *canvas.Rectangle
}

func (r *dividerRenderer) Layout(size fyne.Size) {
	if r.d.vertical {
		x := max((size.Width-1)/2, 0)
		h := max(size.Height-2*r.d.padY, 0)
		r.line.Move(fyne.NewPos(x, r.d.padY))
		r.line.Resize(fyne.NewSize(1, h))
		return
	}
	y := max((size.Height-1)/2, 0)
	w := max(size.Width-2*r.d.padX, 0)
	r.line.Move(fyne.NewPos(r.d.padX, y))
	r.line.Resize(fyne.NewSize(w, 1))
}

func (r *dividerRenderer) MinSize() fyne.Size {
	if r.d.vertical {
		return fyne.NewSize(1+2*r.d.padX, 12+2*r.d.padY)
	}
	return fyne.NewSize(12+2*r.d.padX, 1+2*r.d.padY)
}

func (r *dividerRenderer) Refresh() {
	if r.d.color != nil {
		r.line.FillColor = r.d.color
	}
	r.line.Refresh()
	r.Layout(r.d.Size())
}

func (r *dividerRenderer) Objects() []fyne.CanvasObject { return []fyne.CanvasObject{r.line} }
func (r *dividerRenderer) Destroy()                     {}

// ---------------------------------------------------------------------------
// 3. StatusPill — Mutable, recyclable Obsidian Slate status pill / badge
// ---------------------------------------------------------------------------

// StatusPill renders a compact bordered status pill that updates text, tone, and
// optional leading dot in-place without container tear-downs.
type StatusPill struct {
	widget.BaseWidget
	text    string
	tone    badgeTone
	scale   float32
	showDot bool
}

// NewStatusPill creates a mutable StatusPill at 100% scale.
func NewStatusPill(text string, tone badgeTone) *StatusPill {
	return NewScaledStatusPill(text, tone, 1.0)
}

// NewScaledStatusPill creates a mutable StatusPill scaled by the given multiplier.
func NewScaledStatusPill(text string, tone badgeTone, scale float32) *StatusPill {
	if scale <= 0 {
		scale = 1.0
	}
	p := &StatusPill{
		text:  text,
		tone:  tone,
		scale: scale,
	}
	p.ExtendBaseWidget(p)
	return p
}

// Text returns the pill's current label.
func (p *StatusPill) Text() string { return p.text }

// Tone returns the pill's current semantic tone.
func (p *StatusPill) Tone() badgeTone { return p.tone }

// SetText updates the pill label in-place if changed.
func (p *StatusPill) SetText(text string) {
	if p.text == text {
		return
	}
	p.text = text
	p.Refresh()
}

// SetTone updates the pill semantic tone in-place if changed.
func (p *StatusPill) SetTone(tone badgeTone) {
	if p.tone == tone {
		return
	}
	p.tone = tone
	p.Refresh()
}

// SetState updates text and tone atomically with a single refresh.
func (p *StatusPill) SetState(text string, tone badgeTone) {
	if p.text == text && p.tone == tone {
		return
	}
	p.text = text
	p.tone = tone
	p.Refresh()
}

// SetShowDot toggles a small semantic indicator dot before the pill label.
func (p *StatusPill) SetShowDot(show bool) {
	if p.showDot == show {
		return
	}
	p.showDot = show
	p.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (p *StatusPill) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(colorRowSurface)
	bg.StrokeWidth = 1

	dot := canvas.NewCircle(colorSkySoft)
	lbl := canvas.NewText(p.text, colorSkySoft)
	lbl.TextStyle = fyne.TextStyle{Bold: true}

	r := &statusPillRenderer{p: p, bg: bg, dot: dot, lbl: lbl}
	r.sync()
	return r
}

type statusPillRenderer struct {
	p   *StatusPill
	bg  *canvas.Rectangle
	dot *canvas.Circle
	lbl *canvas.Text
}

func (r *statusPillRenderer) metrics() (padX, padY, dotSz, dotGap float32) {
	padS := chatPaddingScale(r.p.scale)
	padX = 10 * padS
	padY = 4 * padS
	dotSz = 7 * padS
	dotGap = 5 * padS
	return
}

func (r *statusPillRenderer) sync() {
	fill, border, fg := badgeToneColors(r.p.tone)
	padS := chatPaddingScale(r.p.scale)
	r.bg.FillColor = fill
	r.bg.StrokeColor = border
	r.bg.CornerRadius = 10 * padS

	r.dot.FillColor = fg
	if r.p.showDot {
		r.dot.Show()
	} else {
		r.dot.Hide()
	}

	r.lbl.Text = r.p.text
	r.lbl.Color = fg
	r.lbl.TextSize = 12.5 * r.p.scale
}

func (r *statusPillRenderer) MinSize() fyne.Size {
	padX, padY, dotSz, dotGap := r.metrics()
	tSz := r.lbl.MinSize()
	w := tSz.Width + 2*padX
	if r.p.showDot {
		w += dotSz + dotGap
	}
	h := max(tSz.Height, dotSz) + 2*padY
	return fyne.NewSize(w, h)
}

func (r *statusPillRenderer) Layout(size fyne.Size) {
	padX, padY, dotSz, dotGap := r.metrics()
	minSz := r.MinSize()
	pillW := min(size.Width, minSz.Width)
	if pillW <= 0 {
		pillW = size.Width
	}
	pillH := min(size.Height, minSz.Height)
	if pillH <= 0 {
		pillH = size.Height
	}
	topY := max((size.Height-pillH)/2, 0)

	r.bg.Move(fyne.NewPos(0, topY))
	r.bg.Resize(fyne.NewSize(pillW, pillH))

	curX := padX
	if r.p.showDot {
		r.dot.Move(fyne.NewPos(curX, topY+(pillH-dotSz)/2))
		r.dot.Resize(fyne.NewSize(dotSz, dotSz))
		curX += dotSz + dotGap
	}

	tSz := r.lbl.MinSize()
	textY := topY + max((pillH-tSz.Height)/2, padY/2)
	r.lbl.Move(fyne.NewPos(curX, textY))
	r.lbl.Resize(fyne.NewSize(max(pillW-curX-padX, 0), tSz.Height))
}

func (r *statusPillRenderer) Refresh() {
	r.sync()
	r.bg.Refresh()
	r.dot.Refresh()
	r.lbl.Refresh()
	r.Layout(r.p.Size())
	canvas.Refresh(r.p)
}

func (r *statusPillRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.dot, r.lbl}
}

func (r *statusPillRenderer) Destroy() {}

// ---------------------------------------------------------------------------
// 4. SectionHeader — Flat single-widget Tier-2 subsection marker
// ---------------------------------------------------------------------------

// SectionHeader renders a Tier-2 subsection header (vertical Sky Blue accent bar,
// uppercase Sky Soft label, and extending hairline rule) as a single lightweight widget.
type SectionHeader struct {
	widget.BaseWidget
	title string
}

// NewSectionHeader constructs a SectionHeader with the given title.
func NewSectionHeader(title string) *SectionHeader {
	h := &SectionHeader{title: strings.TrimSpace(title)}
	h.ExtendBaseWidget(h)
	return h
}

// Title returns the unformatted section title (also used by settings search indexing).
func (h *SectionHeader) Title() string { return h.title }

// SetTitle updates the subsection header title in-place.
func (h *SectionHeader) SetTitle(title string) {
	clean := strings.TrimSpace(title)
	if h.title == clean {
		return
	}
	h.title = clean
	h.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (h *SectionHeader) CreateRenderer() fyne.WidgetRenderer {
	accent := canvas.NewRectangle(colorSkyBlue)
	accent.CornerRadius = 2

	lbl := canvas.NewText(strings.ToUpper(h.title), colorSkySoft)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 13

	rule := canvas.NewRectangle(colorRowBorder)
	return &sectionHeaderRenderer{h: h, accent: accent, lbl: lbl, rule: rule}
}

type sectionHeaderRenderer struct {
	h      *SectionHeader
	accent *canvas.Rectangle
	lbl    *canvas.Text
	rule   *canvas.Rectangle
}

const (
	shPadTop    float32 = 10
	shPadBottom float32 = 4
	shAccentW   float32 = 3
	shAccentH   float32 = 14
	shGap       float32 = 8
)

func (r *sectionHeaderRenderer) MinSize() fyne.Size {
	tSz := r.lbl.MinSize()
	h := max(tSz.Height, shAccentH) + shPadTop + shPadBottom
	w := shAccentW + shGap + tSz.Width + shGap + 16
	return fyne.NewSize(w, h)
}

func (r *sectionHeaderRenderer) Layout(size fyne.Size) {
	tSz := r.lbl.MinSize()
	rowH := max(tSz.Height, shAccentH)
	rowTop := shPadTop

	r.accent.Move(fyne.NewPos(0, rowTop+(rowH-shAccentH)/2))
	r.accent.Resize(fyne.NewSize(shAccentW, shAccentH))

	lblX := shAccentW + shGap
	r.lbl.Move(fyne.NewPos(lblX, rowTop+(rowH-tSz.Height)/2))
	r.lbl.Resize(tSz)

	ruleX := lblX + tSz.Width + shGap
	ruleW := max(size.Width-ruleX, 0)
	if ruleW < 1 {
		r.rule.Hide()
	} else {
		r.rule.Show()
		r.rule.Move(fyne.NewPos(ruleX, rowTop+rowH/2))
		r.rule.Resize(fyne.NewSize(ruleW, 1))
	}
}

func (r *sectionHeaderRenderer) Refresh() {
	r.lbl.Text = strings.ToUpper(r.h.title)
	r.lbl.Refresh()
	r.accent.Refresh()
	r.rule.Refresh()
	r.Layout(r.h.Size())
	canvas.Refresh(r.h)
}

func (r *sectionHeaderRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.accent, r.lbl, r.rule}
}

func (r *sectionHeaderRenderer) Destroy() {}

// ---------------------------------------------------------------------------
// 5. KeyValueRow — Fast aligned key + value/control + optional trailing widget
// ---------------------------------------------------------------------------

// KeyValueRow aligns a fixed-width key label column with a mutable value label (or custom
// control CanvasObject) and an optional trailing accessory widget.
type KeyValueRow struct {
	widget.BaseWidget
	keyWidth float32
	key      string
	value    string
	control  fyne.CanvasObject
	trailing fyne.CanvasObject
}

// NewKeyValueRow creates a KeyValueRow showing a text key and mutable text value.
func NewKeyValueRow(keyWidth float32, key, value string) *KeyValueRow {
	if keyWidth <= 0 {
		keyWidth = 150
	}
	r := &KeyValueRow{
		keyWidth: keyWidth,
		key:      key,
		value:    value,
	}
	r.ExtendBaseWidget(r)
	return r
}

// NewKeyControlRow creates a KeyValueRow pairing a fixed-width key label with an interactive control.
func NewKeyControlRow(keyWidth float32, key string, control fyne.CanvasObject) *KeyValueRow {
	if keyWidth <= 0 {
		keyWidth = 150
	}
	r := &KeyValueRow{
		keyWidth: keyWidth,
		key:      key,
		control:  control,
	}
	r.ExtendBaseWidget(r)
	return r
}

// SetKey updates the key label text in-place.
func (r *KeyValueRow) SetKey(key string) {
	if r.key == key {
		return
	}
	r.key = key
	r.Refresh()
}

// SetValue updates the value text in-place (when no custom control is set).
func (r *KeyValueRow) SetValue(value string) {
	if r.value == value {
		return
	}
	r.value = value
	r.Refresh()
}

// SetTrailing sets or clears an optional right-aligned accessory object.
func (r *KeyValueRow) SetTrailing(obj fyne.CanvasObject) {
	r.trailing = obj
	r.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (r *KeyValueRow) CreateRenderer() fyne.WidgetRenderer {
	keyTxt := canvas.NewText(r.key, colorSlateMuted)
	keyTxt.TextSize = 13.5

	valLbl := widget.NewLabel(r.value)
	valLbl.Wrapping = fyne.TextWrapWord
	if r.control != nil {
		valLbl.Hide()
	}

	return &keyValueRowRenderer{
		row:    r,
		keyTxt: keyTxt,
		valLbl: valLbl,
	}
}

type keyValueRowRenderer struct {
	row    *KeyValueRow
	keyTxt *canvas.Text
	valLbl *widget.Label
}

func (r *keyValueRowRenderer) activeCenter() fyne.CanvasObject {
	if r.row.control != nil {
		return r.row.control
	}
	return r.valLbl
}

func (r *keyValueRowRenderer) MinSize() fyne.Size {
	const gap float32 = 10
	keyMin := r.keyTxt.MinSize()
	w := max(r.row.keyWidth, keyMin.Width)
	h := keyMin.Height

	if center := r.activeCenter(); center != nil && center.Visible() {
		cMin := center.MinSize()
		w += gap + cMin.Width
		h = max(h, cMin.Height)
	}
	if r.row.trailing != nil && r.row.trailing.Visible() {
		tMin := r.row.trailing.MinSize()
		w += gap + tMin.Width
		h = max(h, tMin.Height)
	}
	return fyne.NewSize(w, max(h, 24))
}

func (r *keyValueRowRenderer) Layout(size fyne.Size) {
	const gap float32 = 10
	keyMin := r.keyTxt.MinSize()
	keyW := min(r.row.keyWidth, size.Width)
	r.keyTxt.Move(fyne.NewPos(0, max((size.Height-keyMin.Height)/2, 0)))
	r.keyTxt.Resize(fyne.NewSize(keyW, keyMin.Height))

	rightEdge := size.Width
	if r.row.trailing != nil && r.row.trailing.Visible() {
		tMin := r.row.trailing.MinSize()
		tx := max(size.Width-tMin.Width, keyW+gap)
		r.row.trailing.Move(fyne.NewPos(tx, max((size.Height-tMin.Height)/2, 0)))
		r.row.trailing.Resize(fyne.NewSize(min(tMin.Width, size.Width-tx), tMin.Height))
		rightEdge = max(tx-gap, keyW+gap)
	}

	center := r.activeCenter()
	if center != nil && center.Visible() {
		cx := keyW + gap
		cw := max(rightEdge-cx, 0)
		// Resize width first so wrapping labels report accurate wrapped height.
		center.Resize(fyne.NewSize(cw, size.Height))
		ch := center.MinSize().Height
		if ch <= 0 || ch > size.Height {
			ch = size.Height
		}
		center.Move(fyne.NewPos(cx, max((size.Height-ch)/2, 0)))
		center.Resize(fyne.NewSize(cw, ch))
	}
}

func (r *keyValueRowRenderer) Refresh() {
	r.keyTxt.Text = r.row.key
	r.keyTxt.Refresh()
	if r.row.control != nil {
		r.valLbl.Hide()
	} else {
		r.valLbl.Show()
		if r.valLbl.Text != r.row.value {
			r.valLbl.SetText(r.row.value)
		}
	}
	r.Layout(r.row.Size())
	canvas.Refresh(r.row)
}

func (r *keyValueRowRenderer) Objects() []fyne.CanvasObject {
	objs := []fyne.CanvasObject{r.keyTxt, r.valLbl}
	if r.row.control != nil {
		objs = append(objs, r.row.control)
	}
	if r.row.trailing != nil {
		objs = append(objs, r.row.trailing)
	}
	return objs
}

func (r *keyValueRowRenderer) Destroy() {}

// ---------------------------------------------------------------------------
// 6. ActionRow — Recyclable Obsidian Slate list row widget (widget.List-ready)
// ---------------------------------------------------------------------------

// ActionRow renders a bordered Obsidian Slate row card with optional left semantic accent bar,
// leading icon, primary title, secondary subtitle, inline StatusPill badge, and trailing action
// slot. Designed for zero-allocation recycling inside widget.List CreateItem/UpdateItem.
type ActionRow struct {
	widget.BaseWidget
	title       string
	subtitle    string
	badgeText   string
	badgeTone   badgeTone
	accentTone  badgeTone
	showAccent  bool
	leadingIcon fyne.Resource
	trailing    fyne.CanvasObject
	selected    bool
	hovered     bool
	onTap       func()
}

var (
	_ fyne.Tappable     = (*ActionRow)(nil)
	_ desktop.Hoverable = (*ActionRow)(nil)
)

// NewActionRow constructs a recyclable ActionRow widget.
func NewActionRow(title, subtitle string, trailing fyne.CanvasObject) *ActionRow {
	r := &ActionRow{
		title:      title,
		subtitle:   subtitle,
		trailing:   trailing,
		accentTone: badgeSky,
	}
	r.ExtendBaseWidget(r)
	return r
}

// SetContent updates title and subtitle in a single refresh (ideal for widget.List UpdateItem).
func (r *ActionRow) SetContent(title, subtitle string) {
	if r.title == title && r.subtitle == subtitle {
		return
	}
	r.title = title
	r.subtitle = subtitle
	r.Refresh()
}

// SetLeadingIcon sets or clears a 18x18 leading icon resource.
func (r *ActionRow) SetLeadingIcon(res fyne.Resource) {
	if r.leadingIcon == res {
		return
	}
	r.leadingIcon = res
	r.Refresh()
}

// SetAccent enables or disables the 3px semantic left accent bar.
func (r *ActionRow) SetAccent(show bool, tone badgeTone) {
	if r.showAccent == show && r.accentTone == tone {
		return
	}
	r.showAccent = show
	r.accentTone = tone
	r.Refresh()
}

// SetBadge sets or clears an inline StatusPill badge next to the title.
func (r *ActionRow) SetBadge(text string, tone badgeTone) {
	if r.badgeText == text && r.badgeTone == tone {
		return
	}
	r.badgeText = text
	r.badgeTone = tone
	r.Refresh()
}

// SetSelected toggles the active selection border/tint.
func (r *ActionRow) SetSelected(selected bool) {
	if r.selected == selected {
		return
	}
	r.selected = selected
	r.Refresh()
}

// SetOnTapped registers an optional tap callback.
func (r *ActionRow) SetOnTapped(fn func()) {
	r.onTap = fn
	if r.hovered {
		r.Refresh()
	}
}

// ResetHover clears stale hover state when recycling an ActionRow inside a list.
func (r *ActionRow) ResetHover() {
	if r.hovered {
		r.hovered = false
		r.Refresh()
	}
}

// Tapped implements fyne.Tappable.
func (r *ActionRow) Tapped(_ *fyne.PointEvent) {
	if r.onTap != nil {
		r.onTap()
	}
}

// MouseIn implements desktop.Hoverable.
func (r *ActionRow) MouseIn(_ *desktop.MouseEvent) {
	if !r.hovered {
		r.hovered = true
		r.Refresh()
	}
}

// MouseMoved implements desktop.Hoverable.
func (r *ActionRow) MouseMoved(_ *desktop.MouseEvent) {}

// MouseOut implements desktop.Hoverable.
func (r *ActionRow) MouseOut() {
	if r.hovered {
		r.hovered = false
		r.Refresh()
	}
}

// CreateRenderer implements fyne.Widget.
func (r *ActionRow) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(colorRowSurface)
	bg.CornerRadius = 8
	bg.StrokeColor = colorRowBorder
	bg.StrokeWidth = 1

	accent := canvas.NewRectangle(colorSkyBlue)
	accent.CornerRadius = 2

	icon := &canvas.Image{FillMode: canvas.ImageFillContain}

	title := canvas.NewText(r.title, colorChromeWhite)
	title.TextStyle = fyne.TextStyle{Bold: true}
	title.TextSize = 14

	subtitle := canvas.NewText(r.subtitle, colorDisabledSlate)
	subtitle.TextSize = 12.5

	pill := NewStatusPill(r.badgeText, r.badgeTone)

	rend := &actionRowRenderer{
		row:      r,
		bg:       bg,
		accent:   accent,
		icon:     icon,
		title:    title,
		subtitle: subtitle,
		pill:     pill,
	}
	rend.sync()
	return rend
}

type actionRowRenderer struct {
	row       *ActionRow
	bg        *canvas.Rectangle
	accent    *canvas.Rectangle
	icon      *canvas.Image
	iconRes   fyne.Resource
	iconScale float32
	title     *canvas.Text
	subtitle  *canvas.Text
	pill      *StatusPill
}

const (
	arMarginY float32 = 2
	arPadX    float32 = 12
	arPadY    float32 = 8
	arIconSz  float32 = 18
)

func (rend *actionRowRenderer) sync() {
	r := rend.row
	switch {
	case r.selected:
		rend.bg.FillColor = colorRailActiveBg
		rend.bg.StrokeColor = colorSkyBlue
	case r.hovered && r.onTap != nil:
		rend.bg.FillColor = colorSlateSurface
		rend.bg.StrokeColor = colorCardBorder
	default:
		rend.bg.FillColor = colorRowSurface
		rend.bg.StrokeColor = colorRowBorder
	}

	if r.showAccent {
		_, _, accentCol := badgeToneColors(r.accentTone)
		rend.accent.FillColor = accentCol
		rend.accent.Show()
	} else {
		rend.accent.Hide()
	}

	if r.leadingIcon != nil {
		sc := canvasScaleForObject(r)
		if rend.iconRes != r.leadingIcon || rend.iconScale != sc {
			rend.iconRes = r.leadingIcon
			rend.iconScale = sc
			bindCachedSVGImage(rend.icon, r.leadingIcon, fyne.NewSize(arIconSz, arIconSz), r)
		}
		rend.icon.Show()
	} else {
		rend.icon.Hide()
	}

	rend.title.Text = r.title
	rend.subtitle.Text = r.subtitle
	if strings.TrimSpace(r.subtitle) == "" {
		rend.subtitle.Hide()
	} else {
		rend.subtitle.Show()
	}

	if strings.TrimSpace(r.badgeText) != "" {
		rend.pill.SetState(r.badgeText, r.badgeTone)
		rend.pill.Show()
	} else {
		rend.pill.Hide()
	}
}

func (rend *actionRowRenderer) MinSize() fyne.Size {
	r := rend.row
	titleSz := rend.title.MinSize()
	topH := titleSz.Height
	topW := titleSz.Width
	if strings.TrimSpace(r.badgeText) != "" {
		pSz := rend.pill.MinSize()
		topW += 8 + pSz.Width
		topH = max(topH, pSz.Height)
	}

	textH := topH
	textW := topW
	if strings.TrimSpace(r.subtitle) != "" {
		subSz := rend.subtitle.MinSize()
		textH += 3 + subSz.Height
		textW = max(textW, subSz.Width)
	}

	w := 2*arPadX + textW
	if r.showAccent {
		w += 3 + 10
	}
	if r.leadingIcon != nil {
		w += arIconSz + 8
	}
	h := textH
	if r.trailing != nil && r.trailing.Visible() {
		tSz := r.trailing.MinSize()
		w += 10 + tSz.Width
		h = max(h, tSz.Height)
	}
	return fyne.NewSize(max(w, 220), h+2*arPadY+2*arMarginY)
}

func (rend *actionRowRenderer) Layout(size fyne.Size) {
	r := rend.row
	cardH := max(size.Height-2*arMarginY, 0)
	rend.bg.Move(fyne.NewPos(0, arMarginY))
	rend.bg.Resize(fyne.NewSize(size.Width, cardH))

	leftX := arPadX
	if r.showAccent {
		accentH := max(cardH-2*arPadY, 18)
		rend.accent.Move(fyne.NewPos(leftX, arMarginY+(cardH-accentH)/2))
		rend.accent.Resize(fyne.NewSize(3, accentH))
		leftX += 3 + 10
	}

	if r.leadingIcon != nil {
		rend.icon.Move(fyne.NewPos(leftX, arMarginY+(cardH-arIconSz)/2))
		rend.icon.Resize(fyne.NewSize(arIconSz, arIconSz))
		leftX += arIconSz + 8
	}

	rightX := size.Width - arPadX
	if r.trailing != nil && r.trailing.Visible() {
		tSz := r.trailing.MinSize()
		tx := max(rightX-tSz.Width, leftX)
		r.trailing.Move(fyne.NewPos(tx, arMarginY+max((cardH-tSz.Height)/2, 0)))
		r.trailing.Resize(fyne.NewSize(min(tSz.Width, rightX-tx), tSz.Height))
		rightX = max(tx-10, leftX)
	}

	availW := max(rightX-leftX, 0)
	titleSz := rend.title.MinSize()
	hasBadge := strings.TrimSpace(r.badgeText) != ""
	var badgeSz fyne.Size
	if hasBadge {
		badgeSz = rend.pill.MinSize()
	}
	topH := max(titleSz.Height, badgeSz.Height)

	hasSub := strings.TrimSpace(r.subtitle) != ""
	var subSz fyne.Size
	if hasSub {
		subSz = rend.subtitle.MinSize()
	}
	blockH := topH
	if hasSub {
		blockH += 3 + subSz.Height
	}
	curY := arMarginY + max((cardH-blockH)/2, arPadY/2)

	titleMaxW := availW
	if hasBadge {
		titleMaxW = max(availW-badgeSz.Width-8, 0)
	}
	if titleMaxW > 0 {
		fitActionSidebarText(rend.title, r.title, titleMaxW)
	} else {
		rend.title.Text = ""
	}
	titleSz = rend.title.MinSize()
	titleW := min(titleSz.Width, titleMaxW)
	rend.title.Move(fyne.NewPos(leftX, curY+(topH-titleSz.Height)/2))
	rend.title.Resize(fyne.NewSize(titleW, titleSz.Height))

	if hasBadge {
		rend.pill.Move(fyne.NewPos(leftX+titleW+8, curY+(topH-badgeSz.Height)/2))
		rend.pill.Resize(badgeSz)
	}

	if hasSub {
		if availW > 0 {
			fitActionSidebarText(rend.subtitle, r.subtitle, availW)
		} else {
			rend.subtitle.Text = ""
		}
		rend.subtitle.Move(fyne.NewPos(leftX, curY+topH+3))
		rend.subtitle.Resize(fyne.NewSize(availW, subSz.Height))
	}
}

func (rend *actionRowRenderer) Refresh() {
	rend.sync()
	rend.bg.Refresh()
	rend.accent.Refresh()
	rend.icon.Refresh()
	rend.title.Refresh()
	rend.subtitle.Refresh()
	rend.pill.Refresh()
	rend.Layout(rend.row.Size())
	canvas.Refresh(rend.row)
}

func (rend *actionRowRenderer) Objects() []fyne.CanvasObject {
	objs := []fyne.CanvasObject{
		rend.bg,
		rend.accent,
		rend.icon,
		rend.title,
		rend.subtitle,
		rend.pill,
	}
	if rend.row.trailing != nil {
		objs = append(objs, rend.row.trailing)
	}
	return objs
}

func (rend *actionRowRenderer) Destroy() {}

// ---------------------------------------------------------------------------
// 7. EmptyState — Centered Obsidian Slate empty-list placeholder
// ---------------------------------------------------------------------------

// EmptyState displays a styled empty-state panel with optional icon, title, description,
// and primary action button.
type EmptyState struct {
	widget.BaseWidget
	icon        fyne.Resource
	title       string
	description string
	actionLabel string
	onAction    func()
}

// NewEmptyState constructs an EmptyState widget.
func NewEmptyState(icon fyne.Resource, title, description string) *EmptyState {
	e := &EmptyState{
		icon:        icon,
		title:       title,
		description: description,
	}
	e.ExtendBaseWidget(e)
	return e
}

// SetMessage updates the empty-state title and description in-place.
func (e *EmptyState) SetMessage(title, description string) {
	if e.title == title && e.description == description {
		return
	}
	e.title = title
	e.description = description
	e.Refresh()
}

// SetAction configures or hides the optional primary action button.
func (e *EmptyState) SetAction(label string, onTap func()) {
	e.actionLabel = label
	e.onAction = onTap
	e.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (e *EmptyState) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(colorSubgroupSurface)
	bg.CornerRadius = 8
	bg.StrokeColor = colorCardHeaderSep
	bg.StrokeWidth = 1

	ico := &canvas.Image{FillMode: canvas.ImageFillContain}
	ico.SetMinSize(fyne.NewSize(28, 28))

	title := canvas.NewText(e.title, colorChromeWhite)
	title.TextStyle = fyne.TextStyle{Bold: true}
	title.TextSize = 15
	title.Alignment = fyne.TextAlignCenter

	desc := widget.NewLabel(e.description)
	desc.Alignment = fyne.TextAlignCenter
	desc.Wrapping = fyne.TextWrapWord
	descWrap := container.NewThemeOverride(desc, sharedMutedTextTheme)

	btn := widget.NewButton(e.actionLabel, func() {
		if e.onAction != nil {
			e.onAction()
		}
	})
	btn.Importance = widget.HighImportance

	icoWrap := container.NewCenter(ico)
	btnWrap := container.NewCenter(btn)
	col := container.NewVBox(
		icoWrap,
		title,
		descWrap,
		btnWrap,
	)
	root := container.NewStack(bg, newPaddingBox(20, 18, 20, 18, container.NewCenter(col)))

	r := &emptyStateRenderer{
		e:        e,
		root:     root,
		ico:      ico,
		icoWrap:  icoWrap,
		title:    title,
		desc:     desc,
		descWrap: descWrap,
		btn:      btn,
		btnWrap:  btnWrap,
	}
	r.sync()
	return r
}

type emptyStateRenderer struct {
	e         *EmptyState
	root      fyne.CanvasObject
	ico       *canvas.Image
	icoRes    fyne.Resource
	icoScale  float32
	icoWrap   fyne.CanvasObject
	title     *canvas.Text
	desc      *widget.Label
	descWrap  fyne.CanvasObject
	btn       *widget.Button
	btnWrap   fyne.CanvasObject
}

func (r *emptyStateRenderer) sync() {
	if r.e.icon != nil {
		sc := canvasScaleForObject(r.e)
		if r.icoRes != r.e.icon || r.icoScale != sc {
			r.icoRes = r.e.icon
			r.icoScale = sc
			bindCachedSVGImage(r.ico, r.e.icon, fyne.NewSize(28, 28), r.e)
		}
		r.icoWrap.Show()
	} else {
		r.icoWrap.Hide()
	}
	r.title.Text = r.e.title
	if strings.TrimSpace(r.e.title) == "" {
		r.title.Hide()
	} else {
		r.title.Show()
	}
	if r.desc.Text != r.e.description {
		r.desc.SetText(r.e.description)
	}
	if strings.TrimSpace(r.e.description) == "" {
		r.descWrap.Hide()
	} else {
		r.descWrap.Show()
	}
	if strings.TrimSpace(r.e.actionLabel) != "" && r.e.onAction != nil {
		if r.btn.Text != r.e.actionLabel {
			r.btn.SetText(r.e.actionLabel)
		}
		r.btnWrap.Show()
	} else {
		r.btnWrap.Hide()
	}
}

func (r *emptyStateRenderer) Layout(size fyne.Size) {
	r.root.Move(fyne.NewPos(0, 0))
	r.root.Resize(size)
}

func (r *emptyStateRenderer) MinSize() fyne.Size { return r.root.MinSize() }

func (r *emptyStateRenderer) Refresh() {
	r.sync()
	r.title.Refresh()
	r.ico.Refresh()
	r.root.Refresh()
}

func (r *emptyStateRenderer) Objects() []fyne.CanvasObject { return []fyne.CanvasObject{r.root} }
func (r *emptyStateRenderer) Destroy()                     {}

// ---------------------------------------------------------------------------
// 8. CollapsibleSection — Show/Hide accordion section with zero .Objects = churn
// ---------------------------------------------------------------------------

// CollapsibleSection pairs an interactive Obsidian Slate header bar with collapsible
// body content controlled strictly via Show()/Hide().
type CollapsibleSection struct {
	widget.BaseWidget
	title     string
	summary   string
	content   fyne.CanvasObject
	expanded  bool
	onChanged func(expanded bool)
}

// NewCollapsibleSection constructs a CollapsibleSection.
func NewCollapsibleSection(title, summary string, content fyne.CanvasObject, expanded bool) *CollapsibleSection {
	c := &CollapsibleSection{
		title:    title,
		summary:  summary,
		content:  content,
		expanded: expanded,
	}
	c.ExtendBaseWidget(c)
	return c
}

// Expanded reports whether the section body is currently expanded.
func (c *CollapsibleSection) Expanded() bool { return c.expanded }

// SetExpanded toggles the section's expanded state and notifies OnChanged if changed.
func (c *CollapsibleSection) SetExpanded(expanded bool) {
	if c.expanded == expanded {
		return
	}
	c.expanded = expanded
	c.Refresh()
	if c.onChanged != nil {
		c.onChanged(expanded)
	}
}

// SetOnChanged registers a callback invoked whenever expansion toggles.
func (c *CollapsibleSection) SetOnChanged(fn func(expanded bool)) {
	c.onChanged = fn
}

// SetSummary updates the optional right-aligned summary text in the header.
func (c *CollapsibleSection) SetSummary(summary string) {
	if c.summary == summary {
		return
	}
	c.summary = summary
	c.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (c *CollapsibleSection) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(colorCardSurface)
	bg.CornerRadius = 8
	bg.StrokeColor = colorCardBorder
	bg.StrokeWidth = 1

	toggleBtn := widget.NewButtonWithIcon(c.title, theme.MenuExpandIcon(), func() {
		c.SetExpanded(!c.expanded)
	})
	toggleBtn.Importance = widget.LowImportance
	toggleBtn.Alignment = widget.ButtonAlignLeading

	summaryTxt := canvas.NewText(c.summary, colorDisabledSlate)
	summaryTxt.TextSize = 12

	sep := NewDivider(0)
	r := &collapsibleSectionRenderer{
		sec:        c,
		bg:         bg,
		toggleBtn:  toggleBtn,
		summaryTxt: summaryTxt,
		sep:        sep,
	}
	r.sync()
	return r
}

type collapsibleSectionRenderer struct {
	sec        *CollapsibleSection
	bg         *canvas.Rectangle
	toggleBtn  *widget.Button
	summaryTxt *canvas.Text
	sep        *Divider
}

func (r *collapsibleSectionRenderer) sync() {
	if r.sec.expanded {
		if r.toggleBtn.Icon != theme.MenuDropUpIcon() {
			r.toggleBtn.SetIcon(theme.MenuDropUpIcon())
		}
		r.sep.Show()
		if r.sec.content != nil {
			r.sec.content.Show()
		}
	} else {
		if r.toggleBtn.Icon != theme.MenuExpandIcon() {
			r.toggleBtn.SetIcon(theme.MenuExpandIcon())
		}
		r.sep.Hide()
		if r.sec.content != nil {
			r.sec.content.Hide()
		}
	}
	if r.toggleBtn.Text != r.sec.title {
		r.toggleBtn.SetText(r.sec.title)
	}
	r.summaryTxt.Text = r.sec.summary
	if strings.TrimSpace(r.sec.summary) == "" {
		r.summaryTxt.Hide()
	} else {
		r.summaryTxt.Show()
	}
}

func (r *collapsibleSectionRenderer) MinSize() fyne.Size {
	hdrBtnSz := r.toggleBtn.MinSize()
	sumSz := fyne.Size{}
	if r.summaryTxt.Visible() {
		sumSz = r.summaryTxt.MinSize()
	}
	hdrW := hdrBtnSz.Width + sumSz.Width + 28
	hdrH := max(hdrBtnSz.Height, sumSz.Height) + 8

	w := hdrW
	h := hdrH
	if r.sec.expanded && r.sec.content != nil && r.sec.content.Visible() {
		cMin := r.sec.content.MinSize()
		w = max(w, cMin.Width+24)
		h += 1 + cMin.Height + 16
	}
	return fyne.NewSize(w, h)
}

func (r *collapsibleSectionRenderer) Layout(size fyne.Size) {
	r.bg.Move(fyne.NewPos(0, 0))
	r.bg.Resize(size)

	hdrBtnSz := r.toggleBtn.MinSize()
	sumSz := fyne.Size{}
	if r.summaryTxt.Visible() {
		sumSz = r.summaryTxt.MinSize()
	}
	hdrH := max(hdrBtnSz.Height, sumSz.Height) + 8

	rightPad := float32(12)
	btnRight := size.Width - rightPad
	if r.summaryTxt.Visible() {
		sx := max(size.Width-rightPad-sumSz.Width, 12)
		r.summaryTxt.Move(fyne.NewPos(sx, (hdrH-sumSz.Height)/2))
		r.summaryTxt.Resize(sumSz)
		btnRight = max(sx-8, 12)
	}

	r.toggleBtn.Move(fyne.NewPos(6, (hdrH-hdrBtnSz.Height)/2))
	r.toggleBtn.Resize(fyne.NewSize(max(btnRight-6, 0), hdrBtnSz.Height))

	if r.sec.expanded && r.sec.content != nil {
		r.sep.Move(fyne.NewPos(1, hdrH))
		r.sep.Resize(fyne.NewSize(max(size.Width-2, 0), 1))

		bodyY := hdrH + 9
		bodyH := max(size.Height-bodyY-8, 0)
		r.sec.content.Move(fyne.NewPos(12, bodyY))
		r.sec.content.Resize(fyne.NewSize(max(size.Width-24, 0), bodyH))
	}
}

func (r *collapsibleSectionRenderer) Refresh() {
	r.sync()
	r.bg.Refresh()
	r.summaryTxt.Refresh()
	r.sep.Refresh()
	r.Layout(r.sec.Size())
	canvas.Refresh(r.sec)
}

func (r *collapsibleSectionRenderer) Objects() []fyne.CanvasObject {
	objs := []fyne.CanvasObject{r.bg, r.toggleBtn, r.summaryTxt, r.sep}
	if r.sec.content != nil {
		objs = append(objs, r.sec.content)
	}
	return objs
}

func (r *collapsibleSectionRenderer) Destroy() {}

// ---------------------------------------------------------------------------
// 9. SearchBar — Reusable Obsidian Slate search bar with clear button & count
// ---------------------------------------------------------------------------

// SearchBar pairs a ScrollPassEntry with a search/clear action icon and optional
// live match-count caption.
type SearchBar struct {
	widget.BaseWidget
	entry     *ScrollPassEntry
	countTxt  *canvas.Text
	onChanged func(string)
	root      fyne.CanvasObject
}

// NewSearchBar creates a SearchBar with placeholder text and change handler.
func NewSearchBar(placeholder string, onChanged func(string)) *SearchBar {
	sb := &SearchBar{
		entry:     NewScrollPassEntry(),
		countTxt:  canvas.NewText("", colorDisabledSlate),
		onChanged: onChanged,
	}
	sb.entry.SetPlaceHolder(placeholder)
	sb.countTxt.TextSize = 12.5
	sb.countTxt.Hide()

	searchIcon := widget.NewIcon(theme.SearchIcon())
	var clearBtn *widget.Button
	wasEmpty := true
	clearBtn = widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		sb.entry.SetText("")
	})
	clearBtn.Importance = widget.LowImportance
	sb.entry.ActionItem = searchIcon

	sb.entry.OnChanged = func(s string) {
		isEmpty := strings.TrimSpace(s) == ""
		if isEmpty != wasEmpty {
			wasEmpty = isEmpty
			if isEmpty {
				sb.entry.ActionItem = searchIcon
			} else {
				sb.entry.ActionItem = clearBtn
			}
			sb.entry.Refresh()
		}
		if sb.onChanged != nil {
			sb.onChanged(s)
		}
	}

	sb.root = container.NewBorder(
		nil,
		nil,
		nil,
		newPaddingBox(10, 0, 0, 0, container.NewCenter(sb.countTxt)),
		sb.entry,
	)
	sb.ExtendBaseWidget(sb)
	return sb
}

// Entry exposes the underlying ScrollPassEntry for tests or custom focus handling.
func (sb *SearchBar) Entry() *ScrollPassEntry { return sb.entry }

// Text returns the current search query.
func (sb *SearchBar) Text() string { return sb.entry.Text }

// SetText updates the search query.
func (sb *SearchBar) SetText(text string) { sb.entry.SetText(text) }

// SetCountText updates the trailing count caption (hides when empty).
func (sb *SearchBar) SetCountText(text string) {
	if sb.countTxt.Text == text && sb.countTxt.Visible() == (strings.TrimSpace(text) != "") {
		return
	}
	sb.countTxt.Text = text
	if strings.TrimSpace(text) == "" {
		sb.countTxt.Hide()
	} else {
		sb.countTxt.Show()
	}
	sb.countTxt.Refresh()
}

// SetParentScroll forwards wheel scrolling to the enclosing scroll container.
func (sb *SearchBar) SetParentScroll(s *container.Scroll) {
	sb.entry.SetParentScroll(s)
}

// CreateRenderer implements fyne.Widget.
func (sb *SearchBar) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(sb.root)
}

// ---------------------------------------------------------------------------
// 10. ValidatedField — Form field wrapper with inline helper/error caption
// ---------------------------------------------------------------------------

// ValidatedField pairs a field label, an interactive control, and a collapsible inline
// validation error or helper message.
type ValidatedField struct {
	widget.BaseWidget
	label      string
	control    fyne.CanvasObject
	helperText string
	errorText  string
}

// NewValidatedField creates a ValidatedField wrapping control with an optional helper caption.
func NewValidatedField(label string, control fyne.CanvasObject, helperText string) *ValidatedField {
	f := &ValidatedField{
		label:      label,
		control:    control,
		helperText: helperText,
	}
	f.ExtendBaseWidget(f)
	return f
}

// SetError displays a red inline validation error message (or clears it when empty).
func (f *ValidatedField) SetError(msg string) {
	clean := strings.TrimSpace(msg)
	if f.errorText == clean {
		return
	}
	f.errorText = clean
	f.Refresh()
}

// ClearError clears any active validation error message.
func (f *ValidatedField) ClearError() { f.SetError("") }

// HasError reports whether a validation error is currently displayed.
func (f *ValidatedField) HasError() bool { return f.errorText != "" }

// SetHelper updates the non-error helper caption.
func (f *ValidatedField) SetHelper(msg string) {
	clean := strings.TrimSpace(msg)
	if f.helperText == clean {
		return
	}
	f.helperText = clean
	f.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (f *ValidatedField) CreateRenderer() fyne.WidgetRenderer {
	lbl := canvas.NewText(f.label, colorSlateMuted)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 12.5

	caption := canvas.NewText("", colorDisabledSlate)
	caption.TextSize = 11.5

	r := &validatedFieldRenderer{f: f, lbl: lbl, caption: caption}
	r.sync()
	return r
}

type validatedFieldRenderer struct {
	f       *ValidatedField
	lbl     *canvas.Text
	caption *canvas.Text
}

func (r *validatedFieldRenderer) sync() {
	r.lbl.Text = r.f.label
	if strings.TrimSpace(r.f.label) == "" {
		r.lbl.Hide()
	} else {
		r.lbl.Show()
	}

	switch {
	case r.f.errorText != "":
		r.caption.Text = r.f.errorText
		r.caption.Color = colorDangerRed
		r.caption.Show()
	case r.f.helperText != "":
		r.caption.Text = r.f.helperText
		r.caption.Color = colorDisabledSlate
		r.caption.Show()
	default:
		r.caption.Text = ""
		r.caption.Hide()
	}
}

func (r *validatedFieldRenderer) MinSize() fyne.Size {
	var w, h float32
	if r.lbl.Visible() {
		lSz := r.lbl.MinSize()
		w = max(w, lSz.Width)
		h += lSz.Height + 4
	}
	if r.f.control != nil {
		cSz := r.f.control.MinSize()
		w = max(w, cSz.Width)
		h += cSz.Height
	}
	if r.caption.Visible() {
		capSz := r.caption.MinSize()
		w = max(w, capSz.Width)
		h += 3 + capSz.Height
	}
	return fyne.NewSize(w, h)
}

func (r *validatedFieldRenderer) Layout(size fyne.Size) {
	curY := float32(0)
	if r.lbl.Visible() {
		lSz := r.lbl.MinSize()
		r.lbl.Move(fyne.NewPos(0, curY))
		r.lbl.Resize(fyne.NewSize(size.Width, lSz.Height))
		curY += lSz.Height + 4
	}
	if r.f.control != nil {
		cSz := r.f.control.MinSize()
		r.f.control.Move(fyne.NewPos(0, curY))
		r.f.control.Resize(fyne.NewSize(size.Width, cSz.Height))
		curY += cSz.Height
	}
	if r.caption.Visible() {
		capSz := r.caption.MinSize()
		r.caption.Move(fyne.NewPos(0, curY+3))
		r.caption.Resize(fyne.NewSize(size.Width, capSz.Height))
	}
}

func (r *validatedFieldRenderer) Refresh() {
	r.sync()
	r.lbl.Refresh()
	r.caption.Refresh()
	r.Layout(r.f.Size())
	canvas.Refresh(r.f)
}

func (r *validatedFieldRenderer) Objects() []fyne.CanvasObject {
	objs := []fyne.CanvasObject{r.lbl, r.caption}
	if r.f.control != nil {
		objs = append(objs, r.f.control)
	}
	return objs
}

func (r *validatedFieldRenderer) Destroy() {}
