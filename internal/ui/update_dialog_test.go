package ui

import (
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"github.com/mrpoundsign/appinstaller/pkg/updater"
	"github.com/mrpoundsign/appinstaller/pkg/updaterui"
)

func TestSanitizeReleaseNotesForDialog(t *testing.T) {
	t.Run("strips standalone markdown and html images while keeping prose", func(t *testing.T) {
		input := strings.Join([]string{
			"## What's New in TownCrier v0.4.0",
			"",
			"![Dashboard](https://example.com/dashboard.png)",
			"",
			"- **Settings Search**: Press `Ctrl+K` to jump anywhere.",
			`<img src="https://example.com/settings.png" width="800" alt="Settings">`,
			"See docs at [mrpoundsign.com/TownCrier](https://mrpoundsign.com/TownCrier/).",
		}, "\n")

		got := sanitizeReleaseNotesForDialog(input)
		if strings.Contains(got, "![") || strings.Contains(got, "<img") || strings.Contains(got, "dashboard.png") || strings.Contains(got, "settings.png") {
			t.Fatalf("expected all images stripped, got:\n%s", got)
		}
		for _, want := range []string{
			"## What's New in TownCrier v0.4.0",
			"- **Settings Search**: Press `Ctrl+K` to jump anywhere.",
			"See docs at [mrpoundsign.com/TownCrier](https://mrpoundsign.com/TownCrier/).",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("expected sanitized notes to retain %q, got:\n%s", want, got)
			}
		}
	})

	t.Run("drops before/after image tables completely", func(t *testing.T) {
		input := strings.Join([]string{
			"### Redesigned Obsidian Slate UI — Before & After (v0.3.0)",
			"",
			"| Before (`v0.2.0`) | After (`v0.3.0` / `v0.3.1`) |",
			"| :---: | :---: |",
			"| ![TownCrier v0.2.0 Dashboard](https://example.com/v0.2.0/dashboard.png) | ![TownCrier v0.3.0 Dashboard](https://example.com/v0.3.0/dashboard.png) |",
			"",
			"- **Elevated Obsidian Slate Interface**: Rebuilt across all tabs.",
		}, "\n")

		got := sanitizeReleaseNotesForDialog(input)
		for _, unwanted := range []string{"Before (`v0.2.0`)", ":---:", "|", "dashboard.png", "!["} {
			if strings.Contains(got, unwanted) {
				t.Errorf("expected image table artifact %q to be removed, got:\n%s", unwanted, got)
			}
		}
		if !strings.Contains(got, "- **Elevated Obsidian Slate Interface**: Rebuilt across all tabs.") {
			t.Errorf("expected surrounding bullet to be preserved, got:\n%s", got)
		}
	})

	t.Run("preserves non-image markdown tables and linked image alt text", func(t *testing.T) {
		input := strings.Join([]string{
			"[![View Docs](https://example.com/badge.png)](https://mrpoundsign.com/TownCrier/)",
			"",
			"| Platform | Status |",
			"| --- | --- |",
			"| Windows | Supported |",
		}, "\n")

		got := sanitizeReleaseNotesForDialog(input)
		if strings.Contains(got, "badge.png") {
			t.Fatalf("expected linked badge image stripped, got:\n%s", got)
		}
		if !strings.Contains(got, "[View Docs](https://mrpoundsign.com/TownCrier/)") {
			t.Errorf("expected linked alt text preserved as link, got:\n%s", got)
		}
		if !strings.Contains(got, "| Windows | Supported |") {
			t.Errorf("expected non-image markdown table preserved, got:\n%s", got)
		}
	})
}

func TestShowTownCrierUpdateDialogDoesNotMutateRelease(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	appObj.Settings().SetTheme(NewObsidianTheme())

	w := appObj.NewWindow("TownCrier Test")
	defer w.Close()
	w.Resize(fyne.NewSize(800, 600))

	rawBody := "## Update\n\n![Screenshot](https://example.com/shot.png)\n\n- Improved stability."
	rel := &updater.ReleaseInfo{
		TagName: "v0.4.0",
		Version: "0.4.0",
		HTMLURL: "https://github.com/mrpoundsign/TownCrier/releases/tag/v0.4.0",
		Body:    rawBody,
	}

	ShowTownCrierUpdateDialog(w, nil, rel)
	if rel.Body != rawBody {
		t.Fatalf("expected caller ReleaseInfo.Body to remain unmodified, got %q", rel.Body)
	}
	if len(w.Canvas().Overlays().List()) == 0 {
		t.Fatal("expected update dialog overlay to be presented")
	}

	for _, ov := range w.Canvas().Overlays().List() {
		ov.Hide()
		w.Canvas().Overlays().Remove(ov)
	}
}

func clearCanvasOverlays(w fyne.Window) {
	for _, ov := range w.Canvas().Overlays().List() {
		ov.Hide()
		w.Canvas().Overlays().Remove(ov)
	}
}

func captureTestWindowPNG(t *testing.T, w fyne.Window, outPath string) {
	t.Helper()
	time.Sleep(150 * time.Millisecond)
	if w.Canvas().Content() != nil {
		w.Canvas().Content().Refresh()
	}
	for _, ov := range w.Canvas().Overlays().List() {
		ov.Refresh()
	}
	time.Sleep(60 * time.Millisecond)

	img := w.Canvas().Capture()
	if img == nil {
		t.Fatalf("Canvas().Capture() returned nil for %s", outPath)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(outPath), err)
	}
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create %s: %v", outPath, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			t.Errorf("close %s: %v", outPath, closeErr)
		}
	}()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode png %s: %v", outPath, err)
	}
}

func TestUpdateDialogScreenshotPreview(t *testing.T) {
	outDir := os.Getenv("UPDATE_DIALOG_SHOT_DIR")
	if outDir == "" {
		t.Skip("set UPDATE_DIALOG_SHOT_DIR to capture before/after update dialog screenshots")
	}

	pngBytes, err := os.ReadFile(filepath.Join("..", "..", "docs", "screenshots", "dashboard.png"))
	if err != nil {
		t.Fatalf("read dashboard.png fixture: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/before.png", "/after.png":
			w.Header().Set("Content-Type", "image/png")
			if _, writeErr := w.Write(pngBytes); writeErr != nil {
				t.Errorf("write png response: %v", writeErr)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rel := &updater.ReleaseInfo{
		TagName: "v0.3.1",
		Version: "0.3.1",
		HTMLURL: "https://github.com/mrpoundsign/TownCrier/releases/tag/v0.3.1",
		Body: strings.Join([]string{
			"## What's New in TownCrier v0.3.1 (includes v0.3.0)",
			"",
			"TownCrier **v0.3.1** brings the ground-up visual redesign of the desktop interface and quick fixes for Event Logs View.",
			"",
			"### Redesigned Obsidian Slate UI — Before & After (v0.3.0)",
			"",
			"| Before (`v0.2.0`) | After (`v0.3.0` / `v0.3.1`) |",
			"| :---: | :---: |",
			"| ![TownCrier v0.2.0 Dashboard](" + srv.URL + "/before.png) | ![TownCrier v0.3.0 Dashboard](" + srv.URL + "/after.png) |",
			"",
			"- **Elevated Obsidian Slate Interface**: Rebuilt across Dashboard, Logs, Bot, Viewers, Plugins, and Settings.",
			"- **Chatter Moderation & Profile Modal**: Click any chatter's username to Delete, Timeout, Ban, Mute, or Assign Voice.",
			"- **Docs & Guides**: See screenshots at [mrpoundsign.com/TownCrier](https://mrpoundsign.com/TownCrier/).",
		}, "\n"),
	}

	appObj := test.NewApp()
	defer appObj.Quit()
	appObj.Settings().SetTheme(NewObsidianTheme())

	w := appObj.NewWindow("TownCrier")
	defer w.Close()
	w.Resize(fyne.NewSize(960, 640))
	w.Show()

	// Before: raw unsanitized release body passed directly to updaterui.ShowUpdateDialog.
	updaterui.ShowUpdateDialog(updaterui.DialogConfig{
		Parent:         w,
		AppName:        "TownCrier",
		CurrentVersion: "v0.3.0",
		Release:        rel,
		Checker:        NewTownCrierUpdater(),
	})
	captureTestWindowPNG(t, w, filepath.Join(outDir, "update-dialog-before.png"))
	clearCanvasOverlays(w)

	// After: sanitized release body via ShowTownCrierUpdateDialog.
	ShowTownCrierUpdateDialog(w, nil, rel)
	captureTestWindowPNG(t, w, filepath.Join(outDir, "update-dialog-after.png"))
	clearCanvasOverlays(w)
}
