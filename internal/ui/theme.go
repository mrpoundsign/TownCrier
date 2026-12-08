package ui

import (
	"fmt"
	"image/color"
	"math"
	"os"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

// UI scale mode constants and display labels.
const (
	UIScale075  = "0.75"
	UIScale085  = "0.85"
	UIScale090  = "0.9"
	UIScale100  = "1.0"
	UIScale115  = "1.15"
	UIScale125  = "1.25"
	UIScale150  = "1.5"
	UIScaleAuto = "auto"

	uiScaleLabel075  = "75%"
	uiScaleLabel085  = "85%"
	uiScaleLabel090  = "90%"
	uiScaleLabel100  = "100% (Default — Lock DPI)"
	uiScaleLabel115  = "115%"
	uiScaleLabel125  = "125%"
	uiScaleLabel150  = "150%"
	uiScaleLabelAuto = "Auto (Per-Monitor EDID)"
)

// UIScaleOptions returns the human-readable labels for the UI Scale selector.
func UIScaleOptions() []string {
	return []string{
		uiScaleLabel075,
		uiScaleLabel085,
		uiScaleLabel090,
		uiScaleLabel100,
		uiScaleLabel115,
		uiScaleLabel125,
		uiScaleLabel150,
		uiScaleLabelAuto,
	}
}

// NormalizeUIScale Mode returns a canonical UI scale mode string ("0.75", "0.85", "0.9", "1.0", "1.15", "1.25", "1.5", or "auto").
func NormalizeUIScale(mode string) string {
	switch strings.TrimSpace(strings.ToLower(mode)) {
	case UIScale075, "75%":
		return UIScale075
	case UIScale085, "85%":
		return UIScale085
	case UIScale090, "0.90", "90%":
		return UIScale090
	case UIScale100, "1", "100%":
		return UIScale100
	case UIScale115, "115%":
		return UIScale115
	case UIScale125, "125%":
		return UIScale125
	case UIScale150, "1.50", "150%":
		return UIScale150
	case UIScaleAuto:
		return UIScaleAuto
	default:
		return UIScale100
	}
}

// FormatUIScaleLabel maps a persisted config UIScale mode to its dropdown label.
func FormatUIScaleLabel(mode string) string {
	switch NormalizeUIScale(mode) {
	case UIScale075:
		return uiScaleLabel075
	case UIScale085:
		return uiScaleLabel085
	case UIScale090:
		return uiScaleLabel090
	case UIScale115:
		return uiScaleLabel115
	case UIScale125:
		return uiScaleLabel125
	case UIScale150:
		return uiScaleLabel150
	case UIScaleAuto:
		return uiScaleLabelAuto
	default:
		return uiScaleLabel100
	}
}

// ParseUIScaleLabel maps a dropdown label back to its persisted config UIScale mode.
func ParseUIScaleLabel(label string) string {
	switch strings.TrimSpace(label) {
	case uiScaleLabel075:
		return UIScale075
	case uiScaleLabel085:
		return UIScale085
	case uiScaleLabel090:
		return UIScale090
	case uiScaleLabel115:
		return UIScale115
	case uiScaleLabel125:
		return UIScale125
	case uiScaleLabel150:
		return UIScale150
	case uiScaleLabelAuto:
		return UIScaleAuto
	default:
		return UIScale100
	}
}

// ApplyUIScale configures Fyne's DPI detection and user scale environment variables,
// and triggers a live scale reload across all open windows if appObj is non-nil.
// By default ("1.0"), Fyne's EDID-based per-monitor DPI detection is disabled so Windows DWM
// handles multi-monitor scaling without zoom jumps when dragging between laptop and desktop screens.
// Physical window pixel dimensions are preserved across live scale changes so changing UI Scale
// zooms the interface contents cleanly without ballooning or shrinking the OS window.
func ApplyUIScale(appObj fyne.App, scaleMode string) {
	mode := NormalizeUIScale(scaleMode)
	if mode == UIScaleAuto {
		_ = os.Setenv("FYNE_DISABLE_DPI_DETECTION", "false")
		_ = os.Setenv("FYNE_SCALE", "auto")
	} else {
		_ = os.Setenv("FYNE_DISABLE_DPI_DETECTION", "true")
		_ = os.Setenv("FYNE_SCALE", mode)
	}
	if appObj == nil {
		return
	}

	type winSnapshot struct {
		win          fyne.Window
		physW        float32
		physH        float32
		wasMaximized bool
	}
	var snaps []winSnapshot

	if drv := appObj.Driver(); drv != nil {
		for _, w := range drv.AllWindows() {
			if w == nil || w.Canvas() == nil {
				continue
			}
			sc := w.Canvas().Scale()
			sz := w.Canvas().Size()
			if sc > 0 && sz.Width > 0 && sz.Height > 0 {
				snaps = append(snaps, winSnapshot{
					win:          w,
					physW:        sz.Width * sc,
					physH:        sz.Height * sc,
					wasMaximized: isWindowMaximized(w),
				})
			}
		}
	}

	appObj.Settings().SetTheme(NewObsidianTheme())

	for _, snap := range snaps {
		if snap.wasMaximized {
			restoreMaximizedWindow(snap.win)
			if content := snap.win.Canvas().Content(); content != nil {
				content.Refresh()
			}
			continue
		}
		newScale := snap.win.Canvas().Scale()
		if newScale <= 0 {
			continue
		}
		targetDIP := fyne.NewSize(snap.physW/newScale, snap.physH/newScale)
		snap.win.Resize(targetDIP)
		if content := snap.win.Canvas().Content(); content != nil {
			content.Refresh()
		}
	}
}

// ObsidianTheme implements the custom visual identity for TownCrier.
// Palette: Obsidian Slate (#0F172A), Chrome White (#F8FAFC), Electric Sky Blue (#38BDF8).
type ObsidianTheme struct{}

var _ fyne.Theme = (*ObsidianTheme)(nil)

var (
	colorObsidianSlate   = color.NRGBA{R: 0x0F, G: 0x17, B: 0x2A, A: 0xFF} // #0F172A (Window Background)
	colorFooterSurface   = color.NRGBA{R: 0x13, G: 0x1C, B: 0x2E, A: 0xFF} // #131C2E (Header & Footer Surface)
	colorScrollTrack     = color.NRGBA{R: 0x13, G: 0x1C, B: 0x2E, A: 0xFF} // #131C2E (Scrollbar Track)
	colorCardSurface     = color.NRGBA{R: 0x15, G: 0x1F, B: 0x32, A: 0xFF} // #151F32 (Elevated SectionCard Surface)
	colorCardHeader      = color.NRGBA{R: 0x1A, G: 0x26, B: 0x3C, A: 0xFF} // #1A263C (SectionCard Header Band)
	colorCardBorder      = color.NRGBA{R: 0x2B, G: 0x3B, B: 0x52, A: 0xFF} // #2B3B52 (SectionCard 1px Border)
	colorCardHeaderSep   = color.NRGBA{R: 0x26, G: 0x35, B: 0x4C, A: 0xFF} // #26354C (Header Divider & Subsection Rule)
	colorRowSurface      = color.NRGBA{R: 0x1B, G: 0x27, B: 0x3B, A: 0xFF} // #1B273B (Nested Row Card Surface)
	colorRowBorder       = color.NRGBA{R: 0x2D, G: 0x3E, B: 0x57, A: 0xFF} // #2D3E57 (Nested Row Border)
	colorSubgroupSurface = color.NRGBA{R: 0x11, G: 0x1A, B: 0x2B, A: 0xFF} // #111A2B (Inset Subgroup Panel)
	colorSlateSurface    = color.NRGBA{R: 0x1E, G: 0x29, B: 0x3B, A: 0xFF} // #1E293B (Overlay & Menu Surface)
	colorInputWell       = color.NRGBA{R: 0x0B, G: 0x11, B: 0x20, A: 0xFF} // #0B1120 (Recessed Input Field Well)
	colorButtonSurface   = color.NRGBA{R: 0x28, G: 0x35, B: 0x48, A: 0xFF} // #283548 (Elevated Button & Select Surface)
	colorDisabledButton  = color.NRGBA{R: 0x14, G: 0x1E, B: 0x30, A: 0xFF} // #141E30 (Recessed Disabled Surface)
	colorHoverSurface    = color.NRGBA{R: 0x33, G: 0x41, B: 0x55, A: 0xFF} // #334155 (Control Hover Highlight)
	colorSlateBorder     = color.NRGBA{R: 0x33, G: 0x41, B: 0x55, A: 0xFF} // #334155 (Structural Border)
	colorInputBorder     = color.NRGBA{R: 0x5A, G: 0x6B, B: 0x82, A: 0xFF} // #5A6B82 (Crisp >=3:1 Input & Checkbox Outline)
	colorScrollBar       = color.NRGBA{R: 0x47, G: 0x55, B: 0x69, A: 0xCC} // #475569CC (Visible Scrollbar Thumb)
	colorSkyBlue         = color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF} // #38BDF8 (Primary Accent & Hyperlinks)
	colorSkySoft         = color.NRGBA{R: 0x7D, G: 0xD3, B: 0xFC, A: 0xFF} // #7DD3FC (Subsection Headers & Soft Accent Text)
	colorSkyBlueDim      = color.NRGBA{R: 0x02, G: 0x84, B: 0xC7, A: 0xFF} // #0284C7 (Active Selection)
	colorRailActiveBg    = color.NRGBA{R: 0x1A, G: 0x32, B: 0x52, A: 0xFF} // #1A3252 (Tinted Section Rail Active Fill)
	colorChromeWhite     = color.NRGBA{R: 0xF8, G: 0xFA, B: 0xFC, A: 0xFF} // #F8FAFC (Headings & Primary Text)
	colorSlateMuted      = color.NRGBA{R: 0xE2, G: 0xEA, B: 0xF4, A: 0xFF} // #E2EAF4 (Secondary / Field Label Text)
	colorDangerRed       = color.NRGBA{R: 0xEF, G: 0x44, B: 0x44, A: 0xFF} // #EF4444 (Panic / Error)
	colorSuccessGreen    = color.NRGBA{R: 0x22, G: 0xC5, B: 0x5E, A: 0xFF} // #22C55E (Connected / Success)
	colorWarningAmber    = color.NRGBA{R: 0xF5, G: 0x9E, B: 0x0B, A: 0xFF} // #F59E0B (Warning / Fallback)
	colorDisabledSlate   = color.NRGBA{R: 0xB4, G: 0xC2, B: 0xD4, A: 0xFF} // #B4C2D4 (WCAG AA Disabled & Secondary Metadata Slate)
	colorPlaceholderGray = color.NRGBA{R: 0xA8, G: 0xB8, B: 0xCC, A: 0xFF} // #A8B8CC (Accessible Input Placeholder Text)
)

func NewObsidianTheme() *ObsidianTheme {
	return &ObsidianTheme{}
}

func (t *ObsidianTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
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
	case theme.ColorNamePrimary:
		return colorSkyBlue
	case theme.ColorNameHyperlink:
		return colorSkyBlue
	case theme.ColorNameFocus:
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
		return colorScrollTrack
	case theme.ColorNamePlaceHolder:
		return colorPlaceholderGray
	default:
		return theme.DefaultTheme().Color(name, theme.VariantDark)
	}
}

func (t *ObsidianTheme) Font(style fyne.TextStyle) fyne.Resource {
	return theme.DefaultTheme().Font(style)
}

func (t *ObsidianTheme) Icon(name fyne.ThemeIconName) fyne.Resource {
	return theme.DefaultTheme().Icon(name)
}

func (t *ObsidianTheme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNameInputRadius, theme.SizeNameSelectionRadius:
		return 6
	case theme.SizeNameCaptionText:
		return 12.5
	case theme.SizeNameScrollBar:
		return 14
	case theme.SizeNameScrollBarSmall:
		return 6
	default:
		return theme.DefaultTheme().Size(name)
	}
}

// mutedTextTheme renders non-italic muted slate helper copy without losing readability.
type mutedTextTheme struct {
	ObsidianTheme
}

func (t *mutedTextTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameForeground {
		return color.NRGBA{R: 0xDD, G: 0xE7, B: 0xF2, A: 0xFF}
	}
	return t.ObsidianTheme.Color(name, variant)
}

func (t *mutedTextTheme) Size(name fyne.ThemeSizeName) float32 {
	if name == theme.SizeNameText {
		return 13.5
	}
	return t.ObsidianTheme.Size(name)
}

// dangerButtonTheme gives destructive actions (Delete) a quiet muted rose surface at rest
// with brighter rose emphasis on hover so they stay visually distinct from neutral Edit buttons.
type dangerButtonTheme struct {
	ObsidianTheme
}

func (t *dangerButtonTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameButton:
		return color.NRGBA{R: 0x52, G: 0x1B, B: 0x2E, A: 0xFF}
	case theme.ColorNameHover:
		return color.NRGBA{R: 0x70, G: 0x22, B: 0x3C, A: 0xFF}
	case theme.ColorNameForeground:
		return color.NRGBA{R: 0xFF, G: 0xE4, B: 0xE6, A: 0xFF}
	case theme.ColorNamePrimary:
		return color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF}
	default:
		return t.ObsidianTheme.Color(name, variant)
	}
}

// skyButtonTheme gives non-primary action buttons (such as Test Run) a subtle deep-sky
// surface at rest so they stand apart cleanly from neutral secondary controls.
type skyButtonTheme struct {
	ObsidianTheme
}

func (t *skyButtonTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameButton:
		return color.NRGBA{R: 0x0C, G: 0x4A, B: 0x6E, A: 0xFF}
	case theme.ColorNameHover:
		return color.NRGBA{R: 0x03, G: 0x69, B: 0xA1, A: 0xFF}
	case theme.ColorNameForeground:
		return color.NRGBA{R: 0xE0, G: 0xF2, B: 0xFE, A: 0xFF}
	case theme.ColorNamePrimary:
		return color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF}
	default:
		return t.ObsidianTheme.Color(name, variant)
	}
}

// subtleTextTheme renders soft Chrome-Slate labels (#E2E8F0) for form field titles and callouts.
type subtleTextTheme struct {
	ObsidianTheme
}

func (t *subtleTextTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameForeground {
		return color.NRGBA{R: 0xE2, G: 0xE8, B: 0xF0, A: 0xFF}
	}
	return t.ObsidianTheme.Color(name, variant)
}

// linkUserTheme renders clickable chatter handles with a configurable foreground color
// (defaulting to soft Electric Sky #BAE6FD) without neon glare against Obsidian Slate rows.
type linkUserTheme struct {
	ScaledChatTheme
	fg color.Color
}

func newLinkUserTheme(scale float32) *linkUserTheme {
	return newColoredUserTheme(scale, color.NRGBA{R: 0xBA, G: 0xE6, B: 0xFD, A: 0xFF})
}

func newColoredUserTheme(scale float32, fg color.Color) *linkUserTheme {
	if fg == nil {
		fg = color.NRGBA{R: 0xBA, G: 0xE6, B: 0xFD, A: 0xFF}
	}
	return &linkUserTheme{
		ScaledChatTheme: *NewScaledChatTheme(scale),
		fg:              fg,
	}
}

func (t *linkUserTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameForeground && t.fg != nil {
		return t.fg
	}
	return t.ScaledChatTheme.Color(name, variant)
}

func srgbChannelLinear(v uint8) float64 {
	c := float64(v) / 255.0
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

func relativeLuminance(c color.NRGBA) float64 {
	return 0.2126*srgbChannelLinear(c.R) + 0.7152*srgbChannelLinear(c.G) + 0.0722*srgbChannelLinear(c.B)
}

// blendNRGBA linearly blends alpha (0..1) of accent over base across all RGBA channels.
// Opaque inputs always produce an opaque result.
func blendNRGBA(base, accent color.NRGBA, alpha float64) color.NRGBA {
	if alpha <= 0 {
		return base
	}
	if alpha >= 1 {
		return accent
	}
	lerp := func(x, y uint8) uint8 {
		return uint8(max(0, min(255, int(math.Round(float64(x)*(1-alpha)+float64(y)*alpha)))))
	}
	return color.NRGBA{
		R: lerp(base.R, accent.R),
		G: lerp(base.G, accent.G),
		B: lerp(base.B, accent.B),
		A: lerp(base.A, accent.A),
	}
}

// ensureReadableOnDark lifts overly dark colors toward Chrome White so usernames and pill text stay legible on Obsidian Slate.
// The input's alpha channel is preserved.
func ensureReadableOnDark(c color.NRGBA) color.NRGBA {
	alpha := c.A
	c.A = 0xFF
	if relativeLuminance(c) >= 0.22 {
		c.A = alpha
		return c
	}
	for step := 1; step <= 12; step++ {
		lifted := blendNRGBA(c, colorChromeWhite, float64(step)/12.0)
		if relativeLuminance(lifted) >= 0.22 {
			lifted.A = alpha
			return lifted
		}
	}
	out := colorChromeWhite
	out.A = alpha
	return out
}

// timeMutedTheme renders secondary metadata timestamps quietly behind usernames and messages.
type timeMutedTheme struct {
	ScaledChatTheme
}

func newTimeMutedTheme(scale float32) *timeMutedTheme {
	return &timeMutedTheme{ScaledChatTheme: *NewScaledChatTheme(scale)}
}

func (t *timeMutedTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameForeground {
		return color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF}
	}
	return t.ScaledChatTheme.Color(name, variant)
}

func (t *timeMutedTheme) Size(name fyne.ThemeSizeName) float32 {
	s := t.scale
	if s <= 0 {
		s = 1.0
	}
	switch name {
	case theme.SizeNameText:
		return 13 * s
	case theme.SizeNameInnerPadding:
		return 4 * chatPaddingScale(s)
	default:
		return t.ScaledChatTheme.Size(name)
	}
}

// sectionRailTheme softens active right-hand rail buttons to a subtle tinted Slate-Blue fill.
type sectionRailTheme struct {
	ObsidianTheme
}

func (t *sectionRailTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNamePrimary:
		return colorRailActiveBg
	case theme.ColorNameForegroundOnPrimary:
		return colorSkySoft
	case theme.ColorNameForeground:
		return color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF}
	case theme.ColorNameHover:
		return color.NRGBA{R: 0x1E, G: 0x2D, B: 0x45, A: 0xFF}
	default:
		return t.ObsidianTheme.Color(name, variant)
	}
}

// pagedSectionRailTheme styles horizontal underline sub-tabs so they remain subordinate to
// the top navigation bar and left settings sidebar without heavy filled pill boxes.
type pagedSectionRailTheme struct {
	ObsidianTheme
}

func (t *pagedSectionRailTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNamePrimary:
		return color.Transparent
	case theme.ColorNameForegroundOnPrimary:
		return colorChromeWhite
	case theme.ColorNameForeground:
		return color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF}
	case theme.ColorNameHover:
		return color.NRGBA{R: 0x18, G: 0x24, B: 0x38, A: 0xFF}
	default:
		return t.ObsidianTheme.Color(name, variant)
	}
}

// Chat panel independent scaling constants and helpers.
const (
	ChatScaleMin     = 50
	ChatScaleMax     = 300
	ChatScaleDefault = 100

	ChatScaleLabelDefault = "100% (Default)"
	ChatScaleLabelCustom  = "Custom..."
)

// NormalizeChatScale clamps non-zero percentages to [50, 300] and defaults <= 0 to 100.
func NormalizeChatScale(pct int) int {
	if pct <= 0 {
		return ChatScaleDefault
	}
	if pct < ChatScaleMin {
		return ChatScaleMin
	}
	if pct > ChatScaleMax {
		return ChatScaleMax
	}
	return pct
}

// IsStandardChatScalePreset reports whether pct matches one of the built-in dropdown presets.
func IsStandardChatScalePreset(pct int) bool {
	switch pct {
	case 75, 90, 100, 115, 125, 150, 175, 200:
		return true
	default:
		return false
	}
}

// ChatScaleOptions returns the dropdown options for the Default Chat Panel Scale in Settings -> Event Logs.
func ChatScaleOptions() []string {
	return []string{
		"75%",
		"90%",
		ChatScaleLabelDefault,
		"115%",
		"125%",
		"150%",
		"175%",
		"200%",
		ChatScaleLabelCustom,
	}
}

// FormatDefaultInheritLabel formats the "Default (X%)" option label for a Live Log preset selector.
func FormatDefaultInheritLabel(defaultPct int) string {
	return fmt.Sprintf("Default (%d%%)", NormalizeChatScale(defaultPct))
}

// ChatScalePresetOptions returns the dropdown options for a Live Log preset card (including Default Inherit).
func ChatScalePresetOptions(defaultPct int) []string {
	return []string{
		FormatDefaultInheritLabel(defaultPct),
		"75%",
		"90%",
		"100%",
		"115%",
		"125%",
		"150%",
		"175%",
		"200%",
		ChatScaleLabelCustom,
	}
}

// FormatChatScaleLabel maps a persisted default ChatScale percentage to its Settings dropdown option.
func FormatChatScaleLabel(pct int) string {
	norm := NormalizeChatScale(pct)
	if norm == ChatScaleDefault {
		return ChatScaleLabelDefault
	}
	if IsStandardChatScalePreset(norm) {
		return fmt.Sprintf("%d%%", norm)
	}
	return ChatScaleLabelCustom
}

// FormatPresetChatScaleLabel maps a LiveLogPreset's ChatScale (0 = inherit) to its preset dialog dropdown option.
func FormatPresetChatScaleLabel(presetPct, defaultPct int) string {
	if presetPct <= 0 {
		return FormatDefaultInheritLabel(defaultPct)
	}
	norm := NormalizeChatScale(presetPct)
	if IsStandardChatScalePreset(norm) {
		return fmt.Sprintf("%d%%", norm)
	}
	return ChatScaleLabelCustom
}

// ParseChatScaleLabel parses a dropdown selection from either the Settings or Live Log preset scale selector.
func ParseChatScaleLabel(label string) (pct int, isCustom bool, isInherit bool) {
	clean := strings.TrimSpace(label)
	lower := strings.ToLower(clean)
	if strings.HasPrefix(lower, "default") {
		return 0, false, true
	}
	if strings.HasPrefix(lower, "custom") {
		return 0, true, false
	}
	clean = strings.TrimSuffix(clean, "(Default)")
	clean = strings.TrimSpace(clean)
	clean = strings.TrimSuffix(clean, "%")
	clean = strings.TrimSpace(clean)
	if val, err := strconv.Atoi(clean); err == nil && val > 0 {
		return NormalizeChatScale(val), false, false
	}
	return ChatScaleDefault, false, false
}

// ParseCustomChatScaleInput parses a user-entered custom percentage string and clamps it to [50, 300].
func ParseCustomChatScaleInput(text string, fallback int) int {
	clean := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "%"))
	if val, err := strconv.Atoi(clean); err == nil && val > 0 {
		return NormalizeChatScale(val)
	}
	return NormalizeChatScale(fallback)
}

// chatPaddingScale scales cell/pill padding proportionally below 1.0 and caps growth
// above 1.0 at 1.5x so 200%-300% chat text remains crisp without wasting horizontal space.
func chatPaddingScale(scale float32) float32 {
	if scale <= 0 {
		return 1.0
	}
	if scale > 1.5 {
		return 1.5
	}
	return scale
}

// chatIconScale scales inline role and platform icons proportionally below 1.0 and caps
// growth above 1.0 at 2.0x so 300% rows remain balanced without crowding usernames.
func chatIconScale(scale float32) float32 {
	if scale <= 0 {
		return 1.0
	}
	if scale > 2.0 {
		return 2.0
	}
	return scale
}

func chatBaseTextSize() float32 {
	return (&ObsidianTheme{}).Size(theme.SizeNameText)
}

func chatBaseInnerPadding() float32 {
	return (&ObsidianTheme{}).Size(theme.SizeNameInnerPadding)
}

// ScaledChatTheme wraps ObsidianTheme to scale text, inline icons, and cell padding inside chat panels
// without affecting the rest of the application UI.
type ScaledChatTheme struct {
	ObsidianTheme
	scale float32
}

var _ fyne.Theme = (*ScaledChatTheme)(nil)

// NewScaledChatTheme constructs a ScaledChatTheme for the given multiplier (e.g., 1.25 for 125%).
func NewScaledChatTheme(scale float32) *ScaledChatTheme {
	if scale <= 0 {
		scale = 1.0
	}
	return &ScaledChatTheme{scale: scale}
}

// Size scales typography, inline icons, and spacing proportionally by the chat panel scale factor.
func (t *ScaledChatTheme) Size(name fyne.ThemeSizeName) float32 {
	base := t.ObsidianTheme.Size(name)
	s := t.scale
	if s <= 0 {
		s = 1.0
	}
	switch name {
	case theme.SizeNameText,
		theme.SizeNameSubHeadingText,
		theme.SizeNameCaptionText,
		theme.SizeNameHeadingText,
		theme.SizeNameInlineIcon,
		theme.SizeNameLineSpacing:
		return base * s
	case theme.SizeNamePadding,
		theme.SizeNameInnerPadding:
		return base * chatPaddingScale(s)
	default:
		return base
	}
}

// compactActionsTheme renders denser, smaller typography and tighter padding for the
// Bot Actions & Sub-Actions master-detail workspace so large workflows fit comfortably.
type compactActionsTheme struct {
	ObsidianTheme
}

var _ fyne.Theme = (*compactActionsTheme)(nil)

func (t *compactActionsTheme) Size(name fyne.ThemeSizeName) float32 {
	base := t.ObsidianTheme.Size(name)
	switch name {
	case theme.SizeNameText,
		theme.SizeNameSubHeadingText,
		theme.SizeNameCaptionText,
		theme.SizeNameHeadingText,
		theme.SizeNameInlineIcon:
		return base * 0.84
	case theme.SizeNameLineSpacing:
		return base * 0.82
	case theme.SizeNamePadding,
		theme.SizeNameInnerPadding:
		return base * 0.72
	default:
		return base
	}
}

// compactSubtleTextTheme preserves compactActionsTheme's tighter scale while tinting
// secondary labels inside Bot pickers and help popups.
type compactSubtleTextTheme struct {
	compactActionsTheme
}

var _ fyne.Theme = (*compactSubtleTextTheme)(nil)

func (t *compactSubtleTextTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameForeground {
		return color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF}
	}
	return t.compactActionsTheme.Color(name, variant)
}

// compactSkyButtonTheme preserves compactActionsTheme's tighter scale while rendering
// subtle deep-sky pill buttons for Bot variable chips.
type compactSkyButtonTheme struct {
	compactActionsTheme
}

var _ fyne.Theme = (*compactSkyButtonTheme)(nil)

func (t *compactSkyButtonTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameButton:
		return color.NRGBA{R: 0x0C, G: 0x4A, B: 0x6E, A: 0xFF}
	case theme.ColorNameHover:
		return color.NRGBA{R: 0x03, G: 0x69, B: 0xA1, A: 0xFF}
	case theme.ColorNameForeground:
		return color.NRGBA{R: 0xE0, G: 0xF2, B: 0xFE, A: 0xFF}
	case theme.ColorNamePrimary:
		return color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF}
	default:
		return t.compactActionsTheme.Color(name, variant)
	}
}

// Shared immutable theme singletons reused across container.NewThemeOverride sites
// so Fyne font/style caches share stable theme instances without per-widget allocations.
var (
	sharedMutedTextTheme         fyne.Theme = &mutedTextTheme{}
	sharedDangerButtonTheme      fyne.Theme = &dangerButtonTheme{}
	sharedSkyButtonTheme         fyne.Theme = &skyButtonTheme{}
	sharedSubtleTextTheme        fyne.Theme = &subtleTextTheme{}
	sharedSectionRailTheme       fyne.Theme = &sectionRailTheme{}
	sharedPagedSectionRailTheme  fyne.Theme = &pagedSectionRailTheme{}
	sharedCompactActionsTheme    fyne.Theme = &compactActionsTheme{}
	sharedCompactSubtleTextTheme fyne.Theme = &compactSubtleTextTheme{}
	sharedCompactSkyButtonTheme  fyne.Theme = &compactSkyButtonTheme{}
)
