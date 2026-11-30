package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

func TestLaunchWindowCompactStatusNoHorizontalStretch(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	appObj.Settings().SetTheme(NewObsidianTheme())

	tracker, w := NewLaunchWindow(appObj)
	defer w.Close()

	for name, lbl := range map[string]*widget.Label{
		"statusLabel": tracker.statusLabel,
		"stepConfig":  tracker.stepConfig,
		"stepAudio":   tracker.stepAudio,
		"stepTTS":     tracker.stepTTS,
	} {
		if lbl.Truncation != fyne.TextTruncateEllipsis {
			t.Fatalf("expected %s.Truncation == fyne.TextTruncateEllipsis, got %v", name, lbl.Truncation)
		}
	}

	tracker.SetTTSStatus(true, "Ready")
	fyne.DoAndWait(func() {})
	if tracker.stepTTS.Text != "✓ Neural TTS: Ready" {
		t.Fatalf("expected %q, got %q", "✓ Neural TTS: Ready", tracker.stepTTS.Text)
	}

	tracker.SetTTSStatus(false, strings.Repeat("Kokoro-82M:directml, ", 12))
	fyne.DoAndWait(func() {})
	if minW := w.Content().MinSize().Width; minW > 480 {
		t.Fatalf("expected launch window content MinSize().Width <= 480, got %v", minW)
	}
}
