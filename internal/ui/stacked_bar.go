package ui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// ModelFamilyColor returns the distinct visual color assigned to a model family (or "base") on stacked hardware impact graphs.
func ModelFamilyColor(familyID string) color.NRGBA {
	switch familyID {
	case "base":
		return color.NRGBA{R: 0x47, G: 0x55, B: 0x69, A: 0xFF} // Slate 600 (Base App)
	case tts.ModelSupertonic:
		return color.NRGBA{R: 0x02, G: 0x84, B: 0xC7, A: 0xFF} // Sky Blue 600 (Supertonic INT8)
	case tts.ModelKokoro:
		return color.NRGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF} // Emerald 500 (Kokoro-82M)
	case tts.ModelKokoroIntl:
		return color.NRGBA{R: 0x63, G: 0x66, B: 0xF1, A: 0xFF} // Indigo 500 (Kokoro Intl)
	case tts.ModelKittenMini:
		return color.NRGBA{R: 0xD9, G: 0x77, B: 0x06, A: 0xFF} // Amber 600 (Kitten Mini)
	case tts.ModelKittenNano:
		return color.NRGBA{R: 0x93, G: 0x33, B: 0xEA, A: 0xFF} // Purple 600 (Kitten Nano)
	case tts.ModelPiper:
		return color.NRGBA{R: 0xE1, G: 0x1D, B: 0x48, A: 0xFF} // Rose 600 (Piper LibriTTS)
	case "custom_blend":
		return color.NRGBA{R: 0xA8, G: 0x55, B: 0xF7, A: 0xFF} // Purple 500 (Custom Blends)
	default:
		return color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF}
	}
}

// NewModelColorBadge creates a small colored square swatch paired with a label for legends or model rows.
func NewModelColorBadge(familyID string, text string, bold bool) fyne.CanvasObject {
	swatch := canvas.NewRectangle(ModelFamilyColor(familyID))
	swatch.CornerRadius = 3
	swatch.SetMinSize(fyne.NewSize(12, 12))
	swatchWrap := container.NewCenter(swatch)

	lbl := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: bold})
	return container.NewHBox(swatchWrap, container.NewCenter(lbl))
}

// StackedImpactBar is a sleek horizontal multi-segment meter visualizing additive contributions per model family.
type StackedImpactBar struct {
	widget.BaseWidget
	segments []tts.ImpactSegment
	text     string
}

// NewStackedImpactBar creates a new StackedImpactBar widget.
func NewStackedImpactBar() *StackedImpactBar {
	b := &StackedImpactBar{}
	b.ExtendBaseWidget(b)
	return b
}

// SetData updates the segments and summary metadata on the stacked bar and refreshes its canvas.
func (b *StackedImpactBar) SetData(segments []tts.ImpactSegment, text string) {
	b.segments = append(b.segments[:0], segments...)
	b.text = text
	b.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (b *StackedImpactBar) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(colorInputWell)
	bg.CornerRadius = 5
	bg.StrokeColor = colorRowBorder
	bg.StrokeWidth = 1

	r := &stackedImpactBarRenderer{
		bar: b,
		bg:  bg,
	}
	r.Refresh()
	return r
}

type stackedImpactBarRenderer struct {
	bar   *StackedImpactBar
	bg    *canvas.Rectangle
	rects []*canvas.Rectangle
}

func (r *stackedImpactBarRenderer) MinSize() fyne.Size {
	return fyne.NewSize(180, 14)
}

func (r *stackedImpactBarRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
	r.bg.Move(fyne.NewPos(0, 0))

	x := float32(1)
	innerW := max(size.Width-2, 0)
	innerH := max(size.Height-2, 0)
	segGap := float32(1)

	for i, seg := range r.bar.segments {
		if i >= len(r.rects) {
			break
		}
		rect := r.rects[i]
		w := innerW * float32(seg.Fraction)
		if w < 3 && seg.Fraction > 0 {
			w = 3
		}
		drawW := w
		if i < len(r.bar.segments)-1 && drawW > segGap+2 {
			drawW -= segGap
		}
		if x+drawW > size.Width-1 {
			drawW = max(size.Width-1-x, 0)
		}
		rect.Move(fyne.NewPos(x, 1))
		rect.Resize(fyne.NewSize(drawW, innerH))
		x += w
	}
}

func (r *stackedImpactBarRenderer) Refresh() {
	for len(r.rects) < len(r.bar.segments) {
		rect := canvas.NewRectangle(color.Transparent)
		rect.CornerRadius = 2
		r.rects = append(r.rects, rect)
	}
	for i := range r.rects {
		if i < len(r.bar.segments) {
			seg := r.bar.segments[i]
			r.rects[i].FillColor = ModelFamilyColor(seg.FamilyID)
			r.rects[i].Show()
		} else {
			r.rects[i].Hide()
		}
		r.rects[i].Refresh()
	}

	r.bg.Refresh()
	r.Layout(r.bar.Size())
	canvas.Refresh(r.bar)
}

func (r *stackedImpactBarRenderer) Objects() []fyne.CanvasObject {
	objs := make([]fyne.CanvasObject, 0, len(r.rects)+1)
	objs = append(objs, r.bg)
	for _, rect := range r.rects {
		objs = append(objs, rect)
	}
	return objs
}

func (r *stackedImpactBarRenderer) Destroy() {}
