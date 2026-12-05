package ui

import (
	"fmt"
	"image/color"
	"math"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
)

// parseHexColor parses #rrggbb (opaque) or #rrggbbaa into a color.NRGBA.
func parseHexColor(hex string) (color.NRGBA, bool) {
	clean := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(clean) != 6 && len(clean) != 8 {
		return color.NRGBA{}, false
	}
	v, err := strconv.ParseUint(clean, 16, 32)
	if err != nil {
		return color.NRGBA{}, false
	}
	if len(clean) == 6 {
		v = v<<8 | 0xFF
	}
	return color.NRGBA{
		R: uint8((v >> 24) & 0xFF),
		G: uint8((v >> 16) & 0xFF),
		B: uint8((v >> 8) & 0xFF),
		A: uint8(v & 0xFF),
	}, true
}

// formatHexColor renders #rrggbb for opaque colors and #rrggbbaa when the color carries transparency.
func formatHexColor(c color.Color) string {
	if c == nil {
		return "#000000"
	}
	n := color.NRGBAModel.Convert(c).(color.NRGBA)
	if n.A == 0xFF {
		return fmt.Sprintf("#%02x%02x%02x", n.R, n.G, n.B)
	}
	return fmt.Sprintf("#%02x%02x%02x%02x", n.R, n.G, n.B, n.A)
}

func opacityPctToAlpha(pct int) uint8 {
	return uint8(max(0, min(255, int(math.Round(float64(pct)*255/100)))))
}

func alphaToOpacityPct(a uint8) int {
	return max(0, min(100, int(math.Round(float64(a)*100/255))))
}

type colorSwatchButton struct {
	widget.BaseWidget
	fill    color.NRGBA
	hovered bool
	onTap   func()
}

var (
	_ fyne.Tappable     = (*colorSwatchButton)(nil)
	_ desktop.Hoverable = (*colorSwatchButton)(nil)
)

func newColorSwatchButton(initial color.NRGBA, onTap func()) *colorSwatchButton {
	b := &colorSwatchButton{
		fill:  initial,
		onTap: onTap,
	}
	b.ExtendBaseWidget(b)
	return b
}

func (b *colorSwatchButton) SetFill(c color.NRGBA) {
	b.fill = c
	b.Refresh()
}

func (b *colorSwatchButton) Tapped(_ *fyne.PointEvent) {
	if b.onTap != nil {
		b.onTap()
	}
}

func (b *colorSwatchButton) MouseIn(_ *desktop.MouseEvent) {
	if !b.hovered {
		b.hovered = true
		b.Refresh()
	}
}

func (b *colorSwatchButton) MouseMoved(_ *desktop.MouseEvent) {}

func (b *colorSwatchButton) MouseOut() {
	if b.hovered {
		b.hovered = false
		b.Refresh()
	}
}

func (b *colorSwatchButton) MinSize() fyne.Size {
	b.ExtendBaseWidget(b)
	return fyne.NewSize(36, 26)
}

func (b *colorSwatchButton) CreateRenderer() fyne.WidgetRenderer {
	rect := canvas.NewRectangle(b.fill)
	rect.CornerRadius = 6
	rect.StrokeWidth = 1.5
	rect.StrokeColor = colorInputBorder
	return &colorSwatchRenderer{btn: b, rect: rect}
}

type colorSwatchRenderer struct {
	btn  *colorSwatchButton
	rect *canvas.Rectangle
}

func (r *colorSwatchRenderer) Layout(size fyne.Size) {
	r.rect.Move(fyne.NewPos(0, 0))
	r.rect.Resize(size)
}

func (r *colorSwatchRenderer) MinSize() fyne.Size {
	return r.btn.MinSize()
}

func (r *colorSwatchRenderer) Refresh() {
	r.rect.FillColor = r.btn.fill
	if r.btn.hovered {
		r.rect.StrokeColor = colorSkyBlue
	} else {
		r.rect.StrokeColor = colorInputBorder
	}
	r.rect.Refresh()
}

func (r *colorSwatchRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.rect}
}

func (r *colorSwatchRenderer) Destroy() {}

type overlayColorField struct {
	win         fyne.Window
	label       string
	defaultHex  string
	colorHex    string
	opacity     int
	withOpacity bool
	syncing     bool
	onChange    func()

	swatch     *colorSwatchButton
	hexEntry   *ScrollPassEntry
	slider     *widget.Slider
	opacityLbl *widget.Label
	row        fyne.CanvasObject
}

func newOverlayColorField(win fyne.Window, label, initialHex string, withOpacity bool, initialOpacity int, onChange func()) *overlayColorField {
	col, ok := parseHexColor(initialHex)
	if !ok {
		initialHex = "#0f172a"
		col, _ = parseHexColor(initialHex)
	}
	if initialOpacity < 0 {
		initialOpacity = 0
	} else if initialOpacity > 100 {
		initialOpacity = 100
	}

	f := &overlayColorField{
		win:         win,
		label:       label,
		defaultHex:  strings.ToLower(initialHex),
		colorHex:    strings.ToLower(initialHex),
		opacity:     initialOpacity,
		withOpacity: withOpacity,
		onChange:    onChange,
	}

	f.swatch = newColorSwatchButton(col, func() {
		if f.win == nil {
			return
		}
		curCol, ok := parseHexColor(f.colorHex)
		if !ok {
			curCol, _ = parseHexColor(f.defaultHex)
		}
		if f.withOpacity {
			curCol.A = opacityPctToAlpha(f.opacity)
		}
		picker := dialog.NewColorPicker(f.label, "Select color", func(picked color.Color) {
			if picked == nil {
				return
			}
			f.applyPicked(color.NRGBAModel.Convert(picked).(color.NRGBA))
			if f.onChange != nil {
				f.onChange()
			}
		}, f.win)
		picker.Advanced = true
		picker.SetColor(curCol)
		picker.Show()
	})

	f.hexEntry = NewScrollPassEntry()
	if withOpacity {
		f.hexEntry.SetPlaceHolder("#rrggbb")
	} else {
		f.hexEntry.SetPlaceHolder("#rrggbbaa")
	}
	f.hexEntry.SetText(f.colorHex)
	f.hexEntry.OnChanged = func(txt string) {
		if f.syncing {
			return
		}
		parsed, ok := parseHexColor(txt)
		if !ok {
			return
		}
		if f.withOpacity {
			if hasHexAlpha(txt) {
				f.SetOpacity(alphaToOpacityPct(parsed.A))
			}
			parsed.A = 0xFF
		}
		f.colorHex = formatHexColor(parsed)
		f.swatch.SetFill(parsed)
		if f.onChange != nil {
			f.onChange()
		}
	}
	f.hexEntry.OnSubmitted = func(txt string) {
		parsed, ok := parseHexColor(txt)
		if !ok {
			f.SetColorHex(f.colorHex)
			return
		}
		if f.withOpacity && !hasHexAlpha(txt) {
			parsed.A = opacityPctToAlpha(f.opacity)
		}
		f.applyPicked(parsed)
		if f.onChange != nil {
			f.onChange()
		}
	}

	hexBox := container.New(&fixedWidthLayout{width: 104}, f.hexEntry)
	leftPart := container.NewHBox(container.NewCenter(f.swatch), hexBox)

	var control fyne.CanvasObject = leftPart
	if withOpacity {
		f.opacityLbl = widget.NewLabel(fmt.Sprintf("%d%%", initialOpacity))
		f.slider = widget.NewSlider(0, 100)
		f.slider.Step = 1
		f.slider.Value = float64(initialOpacity)
		f.slider.OnChanged = func(val float64) {
			if f.syncing {
				return
			}
			pct := max(0, min(100, int(val+0.5)))
			f.opacity = pct
			f.opacityLbl.SetText(fmt.Sprintf("%d%%", pct))
			if f.onChange != nil {
				f.onChange()
			}
		}
		opWrap := container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 44}, f.opacityLbl), f.slider)
		control = container.NewBorder(nil, nil, leftPart, nil, opWrap)
	}

	f.row = NewFormRow(210, label+":", control)
	return f
}

// applyPicked stores a picked RGBA color. Fields with a dedicated opacity slider route the alpha
// channel to that slider and keep their hex opaque; other fields persist alpha as #rrggbbaa.
func (f *overlayColorField) applyPicked(c color.NRGBA) {
	if f.withOpacity {
		f.SetOpacity(alphaToOpacityPct(c.A))
		c.A = 0xFF
	}
	f.SetColorHex(formatHexColor(c))
}

func hasHexAlpha(txt string) bool {
	return len(strings.TrimPrefix(strings.TrimSpace(txt), "#")) == 8
}

func (f *overlayColorField) SetColorHex(hex string) {
	parsed, ok := parseHexColor(hex)
	if !ok {
		parsed, _ = parseHexColor(f.defaultHex)
	}
	if f.withOpacity {
		parsed.A = 0xFF
	}
	norm := formatHexColor(parsed)
	f.syncing = true
	f.colorHex = norm
	if f.swatch != nil {
		f.swatch.SetFill(parsed)
	}
	if f.hexEntry != nil && f.hexEntry.Text != norm {
		f.hexEntry.SetText(norm)
	}
	f.syncing = false
}

func (f *overlayColorField) ColorHex() string {
	return f.colorHex
}

func (f *overlayColorField) SetOpacity(pct int) {
	pct = max(0, min(100, pct))
	f.syncing = true
	f.opacity = pct
	if f.slider != nil {
		f.slider.Value = float64(pct)
		f.slider.Refresh()
	}
	if f.opacityLbl != nil {
		f.opacityLbl.SetText(fmt.Sprintf("%d%%", pct))
	}
	f.syncing = false
}

func (f *overlayColorField) Opacity() int {
	return f.opacity
}

func (f *overlayColorField) Row() fyne.CanvasObject {
	return f.row
}
