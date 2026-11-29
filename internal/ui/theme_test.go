package ui

import (
	"image/color"
	"testing"

	"fyne.io/fyne/v2/theme"
)

func TestObsidianThemeColors(t *testing.T) {
	th := NewObsidianTheme()

	bg := th.Color(theme.ColorNameBackground, theme.VariantDark)
	if bg != colorObsidianSlate {
		t.Errorf("expected background %v, got %v", colorObsidianSlate, bg)
	}

	fg := th.Color(theme.ColorNameForeground, theme.VariantDark)
	if fg != colorChromeWhite {
		t.Errorf("expected foreground %v, got %v", colorChromeWhite, fg)
	}

	pri := th.Color(theme.ColorNamePrimary, theme.VariantDark)
	if pri != colorSkyBlue {
		t.Errorf("expected primary %v, got %v", colorSkyBlue, pri)
	}

	errColor := th.Color(theme.ColorNameError, theme.VariantDark)
	if errColor != colorDangerRed {
		t.Errorf("expected error color %v, got %v", colorDangerRed, errColor)
	}
}

func TestChatScaleHelpers(t *testing.T) {
	if got := NormalizeChatScale(0); got != 100 {
		t.Errorf("expected NormalizeChatScale(0) = 100, got %d", got)
	}
	if got := NormalizeChatScale(20); got != 50 {
		t.Errorf("expected NormalizeChatScale(20) = 50, got %d", got)
	}
	if got := NormalizeChatScale(450); got != 300 {
		t.Errorf("expected NormalizeChatScale(450) = 300, got %d", got)
	}
	if got := NormalizeChatScale(135); got != 135 {
		t.Errorf("expected NormalizeChatScale(135) = 135, got %d", got)
	}

	if lbl := FormatChatScaleLabel(100); lbl != ChatScaleLabelDefault {
		t.Errorf("expected %q, got %q", ChatScaleLabelDefault, lbl)
	}
	if lbl := FormatChatScaleLabel(150); lbl != "150%" {
		t.Errorf("expected '150%%', got %q", lbl)
	}
	if lbl := FormatChatScaleLabel(135); lbl != ChatScaleLabelCustom {
		t.Errorf("expected %q for custom scale, got %q", ChatScaleLabelCustom, lbl)
	}

	if lbl := FormatPresetChatScaleLabel(0, 125); lbl != "Default (125%)" {
		t.Errorf("expected 'Default (125%%)', got %q", lbl)
	}
	if lbl := FormatPresetChatScaleLabel(175, 100); lbl != "175%" {
		t.Errorf("expected '175%%', got %q", lbl)
	}
	if lbl := FormatPresetChatScaleLabel(140, 100); lbl != ChatScaleLabelCustom {
		t.Errorf("expected %q, got %q", ChatScaleLabelCustom, lbl)
	}

	pct, isCustom, isInherit := ParseChatScaleLabel("Default (125%)")
	if !isInherit || isCustom || pct != 0 {
		t.Errorf("unexpected ParseChatScaleLabel for Default: pct=%d custom=%v inherit=%v", pct, isCustom, isInherit)
	}
	pct, isCustom, isInherit = ParseChatScaleLabel("Custom...")
	if !isCustom || isInherit || pct != 0 {
		t.Errorf("unexpected ParseChatScaleLabel for Custom: pct=%d custom=%v inherit=%v", pct, isCustom, isInherit)
	}
	pct, isCustom, isInherit = ParseChatScaleLabel("150%")
	if isCustom || isInherit || pct != 150 {
		t.Errorf("unexpected ParseChatScaleLabel for 150%%: pct=%d custom=%v inherit=%v", pct, isCustom, isInherit)
	}

	if got := ParseCustomChatScaleInput("165%", 100); got != 165 {
		t.Errorf("expected 165, got %d", got)
	}
	if got := ParseCustomChatScaleInput("10", 100); got != 50 {
		t.Errorf("expected clamped 50, got %d", got)
	}
	if got := ParseCustomChatScaleInput("999", 100); got != 300 {
		t.Errorf("expected clamped 300, got %d", got)
	}
	if got := ParseCustomChatScaleInput("invalid", 125); got != 125 {
		t.Errorf("expected fallback 125, got %d", got)
	}
}

func TestScaledChatTheme(t *testing.T) {
	base := NewObsidianTheme()
	scaled := NewScaledChatTheme(1.5)

	baseText := base.Size(theme.SizeNameText)
	scaledText := scaled.Size(theme.SizeNameText)
	if scaledText != baseText*1.5 {
		t.Errorf("expected scaled text size %f, got %f", baseText*1.5, scaledText)
	}

	baseScroll := base.Size(theme.SizeNameScrollBar)
	scaledScroll := scaled.Size(theme.SizeNameScrollBar)
	if scaledScroll != baseScroll {
		t.Errorf("expected scrollbar size to remain %f, got %f", baseScroll, scaledScroll)
	}

	// Padding scales linearly up to 1.5x and caps above 1.5x
	basePad := base.Size(theme.SizeNameInnerPadding)
	if got := scaled.Size(theme.SizeNameInnerPadding); got != basePad*1.5 {
		t.Errorf("expected 1.5x inner padding %f, got %f", basePad*1.5, got)
	}
	scaled3x := NewScaledChatTheme(3.0)
	if got := scaled3x.Size(theme.SizeNameInnerPadding); got != basePad*1.5 {
		t.Errorf("expected 3.0x inner padding capped at %f, got %f", basePad*1.5, got)
	}
}

func TestScaledUserAndTimeThemes(t *testing.T) {
	link2x := newLinkUserTheme(2.0)
	wantLink := color.NRGBA{R: 0xBA, G: 0xE6, B: 0xFD, A: 0xFF}
	if got := link2x.Color(theme.ColorNameForeground, theme.VariantDark); got != wantLink {
		t.Errorf("unexpected linkUserTheme foreground color: %v", got)
	}
	baseText := NewObsidianTheme().Size(theme.SizeNameText)
	if got := link2x.Size(theme.SizeNameText); got != baseText*2.0 {
		t.Errorf("expected linkUserTheme(2.0) text size %f, got %f", baseText*2.0, got)
	}

	time2x := newTimeMutedTheme(2.0)
	wantTime := color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF}
	if got := time2x.Color(theme.ColorNameForeground, theme.VariantDark); got != wantTime {
		t.Errorf("unexpected timeMutedTheme foreground color: %v", got)
	}
	if got := time2x.Size(theme.SizeNameText); got != 26 {
		t.Errorf("expected timeMutedTheme(2.0) text size 26, got %f", got)
	}

	// Zero/negative scale falls back to 1.0
	if got := newTimeMutedTheme(0).Size(theme.SizeNameText); got != 13 {
		t.Errorf("expected timeMutedTheme(0) text size 13, got %f", got)
	}
	if got := newLinkUserTheme(0).Size(theme.SizeNameText); got != baseText {
		t.Errorf("expected linkUserTheme(0) text size %f, got %f", baseText, got)
	}

	pill1x := NewBadgePill("LIVE", badgeEmerald)
	pill2x := NewScaledBadgePill("LIVE", badgeEmerald, 2.0)
	if pill2x.MinSize().Height <= pill1x.MinSize().Height {
		t.Errorf("expected 2x scaled badge pill height (%v) > 1x (%v)", pill2x.MinSize().Height, pill1x.MinSize().Height)
	}
}
