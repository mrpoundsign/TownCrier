package ui

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestOverlayEditorsScheduleSaveAndCloseRace(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.VoiceSubtitles.Enabled = true
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.ChatOverlayEnabled = true
	cfg.WebSocket.SubtitlesOverlayEnabled = true

	// 1. Session-backed SettingsView: concurrent scheduleSave, RefreshFromConfig, and Close.
	view, sess := newIsolatedOverlaySettingsView(t, cfg)
	require.NotNil(t, view.overlayChatTTSEd)
	require.NotNil(t, view.overlaySubtitlesEd)
	require.NotNil(t, view.overlayPluginEd)
	require.NotNil(t, view.overlayCanvasEd)

	var wg sync.WaitGroup
	wg.Add(4)
	// Simulate the single Fyne UI goroutine calling scheduleSave and RefreshFromConfig
	// (Fyne's headless test.driver executes fyne.DoAndWait inline on the caller goroutine).
	go func() {
		defer wg.Done()
		for i := range 20 {
			view.overlayChatTTSEd.scheduleSave("saving chat/tts")
			view.overlaySubtitlesEd.scheduleSave("saving subtitles")
			view.overlayPluginEd.scheduleSave("com.example.p", "w1", "Widget")
			view.overlayCanvasEd.scheduleSave("saving canvas")
			if i%2 == 0 {
				view.overlayChatTTSEd.RefreshFromConfig()
				view.overlaySubtitlesEd.RefreshFromConfig()
			}
			time.Sleep(time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			view.overlayChatTTSEd.persist("", "", "", true)
			view.overlaySubtitlesEd.persist("", "", "", true)
			view.overlayPluginEd.persist("com.example.p", "w1", config.PluginOverlayStyle{}, "", true)
			view.overlayCanvasEd.persistSnapshot(1920, 1080, "", "", true)
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 10 {
			_ = sess.SaveOverlayStyle("", "")
			_ = sess.SaveUnifiedLayout(1920, 1080, "")
			_ = i
		}
	}()
	go func() {
		defer wg.Done()
		time.Sleep(15 * time.Millisecond)
		view.Close()
	}()
	wg.Wait()

	// Drain any queued fyne.Do callbacks and verify post-Close scheduleSave does not arm timers.
	fyne.DoAndWait(func() {
		view.overlayChatTTSEd.scheduleSave("should-not-fire")
		view.overlaySubtitlesEd.scheduleSave("should-not-fire")
		view.overlayPluginEd.scheduleSave("com.example.p", "w1", "Widget")
		view.overlayCanvasEd.scheduleSave("should-not-fire")
	})

	for _, check := range []struct {
		name string
		has  func() bool
	}{
		{"chatTTS", view.overlayChatTTSEd.hasPendingSave},
		{"subtitles", view.overlaySubtitlesEd.hasPendingSave},
		{"plugin", view.overlayPluginEd.hasPendingSave},
		{"canvas", view.overlayCanvasEd.hasPendingSave},
	} {
		require.False(t, check.has(), "expected %s save timer to remain cleared after Close()", check.name)
	}

	// 2. Session-less SettingsView: verify debounce timer persist executes updateConfig on UI thread via fyne.Do.
	fyneApp := test.NewApp()
	t.Cleanup(fyneApp.Quit)
	win := fyneApp.NewWindow("Sessionless Overlay Race Test")
	t.Cleanup(win.Close)

	cfg2 := config.DefaultConfig()
	view2 := NewSettingsView(win, cfg2, nil, nil)
	t.Cleanup(view2.Close)
	view2.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	view2.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Mock Mic", IsDefault: true}}, nil
	})
	var statusHits atomic.Int32
	view2.SetStatusHandler(func(string) {
		statusHits.Add(1)
	})
	require.NotNil(t, view2.Build())
	view2.EnsureTabBuilt(view2.obsTabItem)

	view2.overlayChatTTSEd.persist("", ws.DefaultChatTTSOverlayStyle().MarshalJSONString(), "saved", true)
	fyne.DoAndWait(func() {})
	require.GreaterOrEqual(t, statusHits.Load(), int32(1))

	_ = app.DefaultInstanceMutexName
	_ = secrets.NewMemoryStore()
}
