package ui

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
)

func newSidebarTestSettingsView(t *testing.T, cfg *config.Config) (*SettingsView, *app.Session, fyne.Window, func()) {
	t.Helper()

	appObj := test.NewApp()
	appObj.Settings().SetTheme(NewObsidianTheme())
	w := appObj.NewWindow("TownCrier")

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetSTTModelDir(t.TempDir())

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetModelDir(t.TempDir())
	view.SetSTTModelDir(t.TempDir())
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Mock Microphone", IsDefault: true}}, nil
	})
	view.SetSTTGPUDeviceEnumerator(func() ([]stt.GPUDevice, error) {
		return []stt.GPUDevice{{GPUIndex: 0, VKIndex: 0, Name: "Mock GPU", Type: "dgpu"}}, nil
	})

	cleanup := func() {
		view.closePluginSubTabs()
		if view.pluginsTab != nil {
			view.pluginsTab.Close()
		}
		w.Close()
		_ = sess.Close()
		appObj.Quit()
	}
	return view, sess, w, cleanup
}

func captureSettingsPNG(t *testing.T, w fyne.Window, outDir, filename string) {
	t.Helper()
	// Drain queued fyne.Do callbacks WITHOUT calling w.Canvas().Content().Refresh(),
	// because a manual full-canvas refresh masks layout corruption on unrefreshed hosts.
	fyne.DoAndWait(func() {})
	if outDir == "" {
		return
	}
	img := w.Canvas().Capture()
	if img == nil {
		t.Fatalf("Canvas().Capture() returned nil for %s", filename)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", outDir, err)
	}
	outPath := filepath.Join(outDir, filename)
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

func TestSettingsView_CoreSubsystemTogglePreservesLayout(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.Bot.Enabled = true
	cfg.Translation.Enabled = true
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceSubtitles.Enabled = true

	view, _, w, cleanup := newSidebarTestSettingsView(t, cfg)
	defer cleanup()

	root := view.Build()
	w.SetContent(root)
	w.Show()
	w.Resize(fyne.NewSize(1280, 800))

	// Perform a single initial settle before capturing the baseline.
	fyne.DoAndWait(func() {
		w.Canvas().Content().Refresh()
	})

	shotDir := os.Getenv("CORE_SETTINGS_SHOT_DIR")

	assertGeneralIntact := func(stage string) {
		t.Helper()
		fyne.DoAndWait(func() {})
		if !view.generalPanel.Root().Visible() {
			t.Fatalf("[%s] expected generalPanel.Root() to be visible", stage)
		}
		if pos := view.generalPanel.Root().Position(); pos != fyne.NewPos(0, 0) {
			t.Fatalf("[%s] expected generalPanel.Root().Position() == (0,0), got %v", stage, pos)
		}
		if sz := view.generalPanel.Root().Size(); sz.Width <= 800 || sz.Height <= 600 {
			t.Fatalf("[%s] expected generalPanel.Root().Size() > (800,600), got %v", stage, sz)
		}
		if ssz := view.generalPanel.Scroll().Size(); ssz.Width <= 800 || ssz.Height <= 500 {
			t.Fatalf("[%s] expected generalPanel.Scroll().Size() > (800,500), got %v", stage, ssz)
		}
		if rsz := view.generalPanel.railWrap.Size(); rsz.Height <= 0 {
			t.Fatalf("[%s] expected generalPanel.railWrap.Size().Height > 0, got %v", stage, rsz)
		}
		if len(view.settingsContentHost.Objects) != 1 || view.settingsContentHost.Objects[0] != view.generalTabItem.Content {
			t.Fatalf("[%s] expected settingsContentHost to hold generalTabItem.Content", stage)
		}
	}

	assertGeneralIntact("baseline")
	captureSettingsPNG(t, w, shotDir, "01_baseline.png")

	// Toggle TTS off
	test.Tap(view.enableTTSCheck)
	assertGeneralIntact("tts_off")
	captureSettingsPNG(t, w, shotDir, "02_after_toggle_tts_off.png")

	// Toggle TTS back on
	test.Tap(view.enableTTSCheck)
	assertGeneralIntact("tts_on")
	captureSettingsPNG(t, w, shotDir, "03_after_toggle_tts_on.png")

	// Toggle Logging off & back on
	test.Tap(view.enableLogCheck)
	assertGeneralIntact("log_off")
	captureSettingsPNG(t, w, shotDir, "04_after_toggle_log_off.png")
	test.Tap(view.enableLogCheck)
	assertGeneralIntact("log_on")

	// Toggle Bot off & back on
	test.Tap(view.enableBotCheck)
	assertGeneralIntact("bot_off")
	captureSettingsPNG(t, w, shotDir, "05_after_toggle_bot_off.png")
	test.Tap(view.enableBotCheck)
	assertGeneralIntact("bot_on")

	// Toggle Translation off & back on
	test.Tap(view.enableTranslationCheck)
	assertGeneralIntact("translation_off")
	captureSettingsPNG(t, w, shotDir, "06_after_toggle_translation_off.png")
	test.Tap(view.enableTranslationCheck)
	assertGeneralIntact("translation_on")

	// Toggle Voice Detection off & back on
	test.Tap(view.enableVoiceDetectionCheck)
	assertGeneralIntact("voice_detection_off")
	captureSettingsPNG(t, w, shotDir, "07_after_toggle_voice_detection_off.png")
	test.Tap(view.enableVoiceDetectionCheck)
	assertGeneralIntact("voice_detection_on")
	captureSettingsPNG(t, w, shotDir, "08_after_toggle_voice_detection_on.png")

	// Toggle Voice Subtitles off & back on
	test.Tap(view.enableVoiceSubtitlesCheck)
	assertGeneralIntact("voice_subtitles_off")
	test.Tap(view.enableVoiceSubtitlesCheck)
	assertGeneralIntact("voice_subtitles_on")
}

func TestSettingsTabModel_PreservesSelectionByIdentity(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true

	view, _, _, cleanup := newSidebarTestSettingsView(t, cfg)
	defer cleanup()
	_ = view.Build()

	// Select Plugins (which comes after TTS & Hardware, Rules & Safety, Log Storage)
	view.subTabs.Select(view.pluginsTabItem)
	if view.subTabs.Selected() != view.pluginsTabItem {
		t.Fatalf("expected Plugins tab to be selected, got %v", view.subTabs.Selected())
	}

	// Disabling TTS removes tabs before Plugins; Plugins must remain selected by identity.
	view.enableTTSCheck.SetChecked(false)
	if view.subTabs.Selected() != view.pluginsTabItem {
		t.Fatalf("expected Plugins tab to remain selected after removing earlier tabs, got %v", view.subTabs.Selected())
	}

	// Removing the currently selected item falls back to index 0 (General) and fires OnSelected.
	var selectedCalls int
	var lastSelected *container.TabItem
	tabA := container.NewTabItem("A", nil)
	tabB := container.NewTabItem("B", nil)
	tabC := container.NewTabItem("C", nil)
	m := newSettingsTabModel(tabA, tabB, tabC)
	m.OnSelected = func(item *container.TabItem) {
		selectedCalls++
		lastSelected = item
	}
	m.Select(tabB)
	if m.Selected() != tabB || selectedCalls != 1 {
		t.Fatalf("expected tabB selected with 1 callback, got %v (%d)", m.Selected(), selectedCalls)
	}
	m.SetItems([]*container.TabItem{tabA, tabC})
	if m.Selected() != tabA || lastSelected != tabA || selectedCalls != 2 {
		t.Fatalf("expected fallback to tabA with OnSelected callback, got selected=%v last=%v calls=%d", m.Selected(), lastSelected, selectedCalls)
	}
}
