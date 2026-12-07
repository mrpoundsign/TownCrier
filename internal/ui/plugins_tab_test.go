package ui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestSettingsPluginsTabVisibilityAndTrustRefresh(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	w := fyneApp.NewWindow("TestPluginsTab")

	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	store, err := config.NewFileStore(loc)
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), store)
	defer func() { _ = sess.Close() }()

	// Seed an untrusted native plugin in isolated tempDir/plugins/native
	plugDir := filepath.Join(tmpDir, "plugins", "native", "testplug")
	require.NoError(t, os.MkdirAll(plugDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "testplug.bin"), []byte("dummy"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(`{
		"uuid": "com.example.ui.native",
		"name": "UI Native Test",
		"version": "1.0.0",
		"binaries": {
			"linux/amd64": "testplug.bin",
			"windows/amd64": "testplug.bin",
			"darwin/arm64": "testplug.bin",
			"darwin/amd64": "testplug.bin"
		}
	}`), 0o644))
	require.NoError(t, sess.PluginManager().Start())

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "spk1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	_ = view.Build()
	defer func() {
		if view.pluginsTab != nil {
			view.pluginsTab.Close()
		}
	}()

	require.True(t, slices.Contains(view.subTabs.Items, view.pluginsTabItem), "expected Plugins sub-tab to always be visible")
	require.NotNil(t, view.pluginsTab)
	require.Len(t, view.pluginsTab.cardsBox.Objects, 1)
}

func inspectCuratedOverlay(obj fyne.CanvasObject) (texts, buttons []string, popupWidth float32) {
	var walk func(fyne.CanvasObject)
	walk = func(o fyne.CanvasObject) {
		if o == nil {
			return
		}
		if pop, ok := o.(*widget.PopUp); ok && pop.Content != nil {
			popupWidth = pop.Content.Size().Width
		}
		switch v := o.(type) {
		case *widget.Label:
			texts = append(texts, v.Text)
			return
		case *widget.Button:
			buttons = append(buttons, v.Text)
			return
		case *fyne.Container:
			for _, child := range v.Objects {
				walk(child)
			}
			return
		}
		if w, ok := o.(fyne.Widget); ok {
			for _, child := range test.WidgetRenderer(w).Objects() {
				walk(child)
			}
		}
	}
	walk(obj)
	return texts, buttons, popupWidth
}

func TestBrowseCuratedDialogRefreshesAndResizesAfterAsyncLoad(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	w := fyneApp.NewWindow("TestBrowseCurated")
	w.Resize(fyne.NewSize(900, 650))

	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	store, err := config.NewFileStore(loc)
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), store)
	defer func() { _ = sess.Close() }()

	tab := NewPluginsTabView(w, sess, nil)

	t.Run("success populates and resizes", func(t *testing.T) {
		release := make(chan struct{})
		var releaseOnce sync.Once
		closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(closeRelease)

		var done <-chan struct{}
		var initialTexts []string
		var initialPopupWidth float32
		fyne.DoAndWait(func() {
			done = tab.browseCuratedWithFetcher(func(ctx context.Context) ([]pluginhost.CuratedRelease, bool, error) {
				select {
				case <-release:
				case <-ctx.Done():
					return nil, false, ctx.Err()
				}
				return []pluginhost.CuratedRelease{
					{
						UUID:     "com.example.curated.demo",
						Name:     "Demo Curated Plugin",
						Version:  "1.2.3",
						Platform: pluginhost.CuratedPlatformWASM,
					},
				}, false, nil
			})
			top := w.Canvas().Overlays().Top()
			require.NotNil(t, top)
			initialTexts, _, initialPopupWidth = inspectCuratedOverlay(top)
		})
		require.Contains(t, initialTexts, "Loading catalog…")

		closeRelease()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Browse Plugins async refresh")
		}

		var finalTexts, finalButtons []string
		var updatedPopupWidth float32
		fyne.DoAndWait(func() {
			top := w.Canvas().Overlays().Top()
			require.NotNil(t, top)
			finalTexts, finalButtons, updatedPopupWidth = inspectCuratedOverlay(top)
			top.Hide()
		})

		require.NotContains(t, finalTexts, "Loading catalog…")
		require.Contains(t, finalTexts, "Demo Curated Plugin 1.2.3")
		require.Contains(t, finalButtons, "Install")
		require.GreaterOrEqual(t, updatedPopupWidth, float32(460))
		require.Greater(t, updatedPopupWidth, initialPopupWidth)
	})

	t.Run("error replaces loading label", func(t *testing.T) {
		release := make(chan struct{})
		var releaseOnce sync.Once
		closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(closeRelease)

		var done <-chan struct{}
		fyne.DoAndWait(func() {
			done = tab.browseCuratedWithFetcher(func(ctx context.Context) ([]pluginhost.CuratedRelease, bool, error) {
				select {
				case <-release:
				case <-ctx.Done():
					return nil, false, ctx.Err()
				}
				return nil, false, errors.New("catalog unavailable")
			})
		})
		closeRelease()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Browse Plugins async error state")
		}

		var finalTexts []string
		fyne.DoAndWait(func() {
			top := w.Canvas().Overlays().Top()
			require.NotNil(t, top)
			finalTexts, _, _ = inspectCuratedOverlay(top)
			top.Hide()
		})
		require.NotContains(t, finalTexts, "Loading catalog…")
		require.Contains(t, finalTexts, "catalog unavailable")
	})
}
