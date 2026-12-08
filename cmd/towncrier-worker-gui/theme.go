package main

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

var (
	colorObsidianSlate   = color.NRGBA{R: 0x0F, G: 0x17, B: 0x2A, A: 0xFF} // #0F172A Window Background
	colorFooterSurface   = color.NRGBA{R: 0x13, G: 0x1C, B: 0x2E, A: 0xFF} // #131C2E Header Surface & Scroll Track
	colorCardSurface     = color.NRGBA{R: 0x15, G: 0x1F, B: 0x32, A: 0xFF} // #151F32 Section Card Surface
	colorCardHeader      = color.NRGBA{R: 0x1A, G: 0x26, B: 0x3C, A: 0xFF} // #1A263C Section Card Header
	colorCardBorder      = color.NRGBA{R: 0x2B, G: 0x3B, B: 0x52, A: 0xFF} // #2B3B52 Section Card Border
	colorCardHeaderSep   = color.NRGBA{R: 0x26, G: 0x35, B: 0x4C, A: 0xFF} // #26354C Header Divider
	colorSubtleSurface   = color.NRGBA{R: 0x11, G: 0x1A, B: 0x2B, A: 0xFF} // #111A2B Inset Log / Subpanel
	colorSlateSurface    = color.NRGBA{R: 0x1E, G: 0x29, B: 0x3B, A: 0xFF} // #1E293B Overlay & Menu Surface
	colorInputWell       = color.NRGBA{R: 0x0B, G: 0x11, B: 0x20, A: 0xFF} // #0B1120 Input Well
	colorButtonSurface   = color.NRGBA{R: 0x28, G: 0x35, B: 0x48, A: 0xFF} // #283548 Elevated Button
	colorDisabledButton  = color.NRGBA{R: 0x14, G: 0x1E, B: 0x30, A: 0xFF} // #141E30 Disabled Button
	colorHoverSurface    = color.NRGBA{R: 0x33, G: 0x41, B: 0x55, A: 0xFF} // #334155 Hover Highlight
	colorInputBorder     = color.NRGBA{R: 0x5A, G: 0x6B, B: 0x82, A: 0xFF} // #5A6B82 Input Outline
	colorScrollBar       = color.NRGBA{R: 0x47, G: 0x55, B: 0x69, A: 0xCC} // #475569CC Scrollbar Thumb
	colorSkyBlue         = color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF} // #38BDF8 Primary Accent
	colorSkyBlueDim      = color.NRGBA{R: 0x02, G: 0x84, B: 0xC7, A: 0xFF} // #0284C7 Selection
	colorChromeWhite     = color.NRGBA{R: 0xF8, G: 0xFA, B: 0xFC, A: 0xFF} // #F8FAFC Foreground Text
	colorDangerRed       = color.NRGBA{R: 0xEF, G: 0x44, B: 0x44, A: 0xFF} // #EF4444 Error
	colorSuccessGreen    = color.NRGBA{R: 0x22, G: 0xC5, B: 0x5E, A: 0xFF} // #22C55E Running / Connected
	colorWarningAmber    = color.NRGBA{R: 0xF5, G: 0x9E, B: 0x0B, A: 0xFF} // #F59E0B Loading / Updating
	colorDisabledSlate   = color.NRGBA{R: 0xB4, G: 0xC2, B: 0xD4, A: 0xFF} // #B4C2D4 Secondary / Disabled Text
	colorPlaceholderGray = color.NRGBA{R: 0xA8, G: 0xB8, B: 0xCC, A: 0xFF} // #A8B8CC Placeholder Text
)

type obsidianTheme struct{}

var _ fyne.Theme = (*obsidianTheme)(nil)

func newObsidianTheme() *obsidianTheme {
	return &obsidianTheme{}
}

func (t *obsidianTheme) Color(name fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameBackground:
		return colorObsidianSlate
	case theme.ColorNameInputBackground:
		return colorInputWell
	case theme.ColorNameInputBorder:
		return colorInputBorder
	case theme.ColorNameForeground:
		return colorChromeWhite
	case theme.ColorNameForegroundOnPrimary,
		theme.ColorNameForegroundOnError,
		theme.ColorNameForegroundOnSuccess,
		theme.ColorNameForegroundOnWarning:
		return colorObsidianSlate
	case theme.ColorNamePrimary, theme.ColorNameHyperlink, theme.ColorNameFocus:
		return colorSkyBlue
	case theme.ColorNameSelection:
		return colorSkyBlueDim
	case theme.ColorNameButton:
		return colorButtonSurface
	case theme.ColorNameDisabledButton:
		return colorDisabledButton
	case theme.ColorNameHover:
		return colorHoverSurface
	case theme.ColorNameHeaderBackground, theme.ColorNameMenuBackground, theme.ColorNameOverlayBackground:
		return colorSlateSurface
	case theme.ColorNameDisabled:
		return colorDisabledSlate
	case theme.ColorNameError:
		return colorDangerRed
	case theme.ColorNameSuccess:
		return colorSuccessGreen
	case theme.ColorNameWarning:
		return colorWarningAmber
	case theme.ColorNameSeparator:
		return colorCardHeaderSep
	case theme.ColorNameScrollBar:
		return colorScrollBar
	case theme.ColorNameScrollBarBackground:
		return colorFooterSurface
	case theme.ColorNamePlaceHolder:
		return colorPlaceholderGray
	default:
		return theme.DefaultTheme().Color(name, theme.VariantDark)
	}
}

func (t *obsidianTheme) Font(style fyne.TextStyle) fyne.Resource {
	return theme.DefaultTheme().Font(style)
}

func (t *obsidianTheme) Icon(name fyne.ThemeIconName) fyne.Resource {
	return theme.DefaultTheme().Icon(name)
}

func (t *obsidianTheme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNameInputRadius, theme.SizeNameSelectionRadius:
		return 6
	case theme.SizeNameCaptionText:
		return 12.5
	case theme.SizeNameScrollBar:
		return 12
	case theme.SizeNameScrollBarSmall:
		return 6
	default:
		return theme.DefaultTheme().Size(name)
	}
}

type subtleTextTheme struct {
	obsidianTheme
}

func (t *subtleTextTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameForeground {
		return colorDisabledSlate
	}
	return t.obsidianTheme.Color(name, variant)
}

var sharedSubtleTextTheme fyne.Theme = &subtleTextTheme{}

var (
	resDotGreen = statusDotResource("dot_green.svg", "#22C55E")
	resDotAmber = statusDotResource("dot_amber.svg", "#F59E0B")
	resDotRed   = statusDotResource("dot_red.svg", "#EF4444")
	resDotSlate = statusDotResource("dot_slate.svg", "#64748B")
)

func statusDotResource(name, hexColor string) fyne.Resource {
	return fyne.NewStaticResource(name, []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16">`+
			`<circle cx="8" cy="8" r="5" fill="`+hexColor+`"/>`+
			`</svg>`,
	))
}

func newStatusDotIcon(res fyne.Resource) *canvas.Image {
	if res == nil {
		res = resDotSlate
	}
	img := canvas.NewImageFromResource(res)
	img.FillMode = canvas.ImageFillContain
	img.SetMinSize(fyne.NewSize(12, 12))
	return img
}

func sectionCard(title, subtitle string, content fyne.CanvasObject) fyne.CanvasObject {
	cardBg := canvas.NewRectangle(colorCardSurface)
	cardBg.CornerRadius = 8
	cardBg.StrokeColor = colorCardBorder
	cardBg.StrokeWidth = 1

	hdrBg := canvas.NewRectangle(colorCardHeader)
	hdrBg.CornerRadius = 6

	titleLbl := widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	var hdrInner fyne.CanvasObject = titleLbl
	if subtitle != "" {
		subLbl := widget.NewLabel(subtitle)
		subLbl.Wrapping = fyne.TextWrapWord
		hdrInner = container.NewVBox(
			titleLbl,
			container.NewThemeOverride(subLbl, sharedSubtleTextTheme),
		)
	}

	hdrSep := canvas.NewRectangle(colorCardHeaderSep)
	hdrSep.SetMinSize(fyne.NewSize(0, 1))

	hdrBox := container.NewVBox(
		container.NewStack(hdrBg, container.NewPadded(hdrInner)),
		hdrSep,
	)

	body := container.NewVBox(
		hdrBox,
		container.NewPadded(content),
	)
	return container.NewStack(cardBg, body)
}

func fieldLabel(text string) fyne.CanvasObject {
	lbl := widget.NewLabel(text)
	return container.NewThemeOverride(lbl, sharedSubtleTextTheme)
}

func formRow(labelText string, ctrl fyne.CanvasObject) fyne.CanvasObject {
	return container.NewGridWithColumns(2,
		container.NewHBox(fieldLabel(labelText), layout.NewSpacer()),
		ctrl,
	)
}
