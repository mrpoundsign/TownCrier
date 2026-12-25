package ui

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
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

	var reloadCalls atomic.Int32
	unsubReload := sess.PluginManager().SubscribeStatusChange(func() {
		reloadCalls.Add(1)
	})
	defer unsubReload()

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "spk1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	_ = view.Build()
	view.EnsureTabBuilt(view.pluginsTabItem)
	defer func() {
		if view.pluginsTab != nil {
			view.pluginsTab.Close()
		}
	}()

	require.Zero(t, reloadCalls.Load(), "PluginsTabView.Build must not trigger Manager.Reload()")
	require.True(t, slices.Contains(view.subTabs.Items, view.pluginsTabItem), "expected Plugins sub-tab to always be visible")
	require.NotNil(t, view.pluginsTab)
	require.Len(t, view.pluginsTab.cardsBox.Objects, 1)

	cardTexts, cardButtons, _, _ := inspectCuratedOverlay(view.pluginsTab.cardsBox.Objects[0])
	require.Contains(t, cardTexts, "Security Notice: Native plugins run unsandboxed with your user permissions. Verify publisher and fingerprint before approving.")
	for _, txt := range cardTexts {
		require.NotContains(t, txt, "Windows user permissions")
	}

	require.Contains(t, cardButtons, "Review & Approve…")
	var dialogTexts []string
	fyne.DoAndWait(func() {
		test.Tap(cardButtons["Review & Approve…"])
		top := w.Canvas().Overlays().Top()
		require.NotNil(t, top)
		dialogTexts, _, _, _ = inspectCuratedOverlay(top)
		top.Hide()
	})
	foundDialogNotice := false
	for _, txt := range dialogTexts {
		require.NotContains(t, txt, "Windows user permissions")
		if strings.Contains(txt, "runs outside the WebAssembly sandbox with your user permissions.") {
			foundDialogNotice = true
		}
	}
	require.True(t, foundDialogNotice, "expected Trust Native Plugin dialog to mention OS-agnostic user permissions, got: %v", dialogTexts)
}

func inspectCuratedOverlay(obj fyne.CanvasObject) (texts []string, buttons map[string]*widget.Button, links []string, popupWidth float32) {
	buttons = make(map[string]*widget.Button)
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
		case *canvas.Text:
			texts = append(texts, v.Text)
			return
		case *widget.Button:
			buttons[v.Text] = v
			return
		case *widget.Hyperlink:
			links = append(links, v.Text)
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
	return texts, buttons, links, popupWidth
}

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.NRGBA{R: 56, G: 189, B: 248, A: 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func TestCuratedIconCache(t *testing.T) {
	pngData := testPNGBytes(t)
	svgData := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="8" fill="#38BDF8"/></svg>`)

	var pngHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/icon.png":
			pngHits.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngData)
		case "/icon.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write(svgData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cache := newCuratedIconCache(srv.Client())
	cache.allowHTTP = true

	fetch := func(u string) (curatedIconResult, error) {
		type outcome struct {
			res curatedIconResult
			err error
		}
		ch := make(chan outcome, 1)
		cache.Fetch(u, func(res curatedIconResult, err error) {
			ch <- outcome{res: res, err: err}
		})
		out := <-ch
		return out.res, out.err
	}

	res, err := fetch(srv.URL + "/icon.png")
	require.NoError(t, err)
	require.NotNil(t, res.img)
	require.Nil(t, res.resource)

	// Cached second fetch should not hit HTTP server again.
	res2, err := fetch(srv.URL + "/icon.png")
	require.NoError(t, err)
	require.NotNil(t, res2.img)
	require.Equal(t, int32(1), pngHits.Load())

	svgRes, err := fetch(srv.URL + "/icon.svg")
	require.NoError(t, err)
	require.NotNil(t, svgRes.resource)
	require.True(t, strings.HasPrefix(svgRes.resource.Name(), "curated_icon_") && strings.HasSuffix(svgRes.resource.Name(), ".svg"),
		"expected content-hashed curated SVG resource name, got %q", svgRes.resource.Name())

	_, err = fetch("ftp://example.com/icon.png")
	require.ErrorContains(t, err, "https://")
	_, err = fetch("https://user:pass@example.com/icon.png")
	require.ErrorContains(t, err, "credentials")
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

	pngData := testPNGBytes(t)
	iconSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngData)
	}))
	defer iconSrv.Close()

	iconCache := newCuratedIconCache(iconSrv.Client())
	iconCache.allowHTTP = true
	warmCh := make(chan error, 1)
	iconCache.Fetch(iconSrv.URL+"/crowddj.png", func(_ curatedIconResult, fetchErr error) {
		warmCh <- fetchErr
	})
	require.NoError(t, <-warmCh)

	tab := NewPluginsTabView(w, sess, nil)
	tab.curatedIcons = iconCache

	t.Run("success populates metadata cards and supports refresh", func(t *testing.T) {
		release := make(chan struct{})
		var releaseOnce sync.Once
		closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(closeRelease)

		var fetchCalls atomic.Int32
		reloaded := make(chan struct{}, 2)
		tab.onCuratedLoaded = func() {
			select {
			case reloaded <- struct{}{}:
			default:
			}
		}
		t.Cleanup(func() { tab.onCuratedLoaded = nil })

		var done <-chan struct{}
		var initialTexts []string
		var initialPopupWidth float32
		fyne.DoAndWait(func() {
			done = tab.browseCuratedWithFetcher(func(ctx context.Context) ([]pluginhost.CuratedRelease, error) {
				call := fetchCalls.Add(1)
				if call == 1 {
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return []pluginhost.CuratedRelease{
					{
						UUID:        "com.example.curated.demo",
						Name:        "Demo Curated Plugin",
						Version:     "1.2.3",
						Platform:    pluginhost.CuratedPlatformWASM,
						Author:      "mrpoundsign",
						Description: "Play requests and automate stream scenes.",
						IconURL:     iconSrv.URL + "/crowddj.png",
						Homepage:    "https://github.com/mrpoundsign/CrowdDJ",
					},
					{
						UUID:        "com.example.curated.native",
						Name:        "Native Helper",
						Version:     "0.2.1",
						Platform:    runtime.GOOS + "/" + runtime.GOARCH,
						Author:      "mrpoundsign",
						Description: "Runs local desktop helper runtime.",
					},
				}, nil
			})
			top := w.Canvas().Overlays().Top()
			require.NotNil(t, top)
			initialTexts, _, _, initialPopupWidth = inspectCuratedOverlay(top)
		})
		require.Contains(t, initialTexts, "Loading catalog…")
		require.GreaterOrEqual(t, initialPopupWidth, float32(460))

		closeRelease()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Browse Plugins async refresh")
		}
		<-reloaded

		var finalTexts, finalLinks []string
		var finalButtons map[string]*widget.Button
		var updatedPopupWidth float32
		fyne.DoAndWait(func() {
			top := w.Canvas().Overlays().Top()
			require.NotNil(t, top)
			finalTexts, finalButtons, finalLinks, updatedPopupWidth = inspectCuratedOverlay(top)
		})

		require.NotContains(t, finalTexts, "Loading catalog…")
		require.Contains(t, finalTexts, "Demo Curated Plugin")
		require.Contains(t, finalTexts, "v1.2.3")
		require.Contains(t, finalTexts, "by mrpoundsign")
		require.Contains(t, finalTexts, "Play requests and automate stream scenes.")
		require.Contains(t, finalTexts, "WASM • Sandboxed")
		require.Contains(t, finalTexts, "Native Helper")
		require.Contains(t, finalTexts, "Native • Unsandboxed")
		require.Contains(t, finalTexts, "Runs unsandboxed with your user permissions.")
		for _, txt := range finalTexts {
			require.NotContains(t, txt, "Windows user permissions")
		}
		require.Contains(t, finalTexts, "2 Available")
		require.Contains(t, finalLinks, "Project Page ↗")
		require.Contains(t, finalButtons, "Install")
		require.Contains(t, finalButtons, "Refresh")
		require.GreaterOrEqual(t, updatedPopupWidth, float32(460))

		// Verify manual Refresh triggers another catalog fetch cleanly.
		fyne.DoAndWait(func() {
			test.Tap(finalButtons["Refresh"])
		})
		select {
		case <-reloaded:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for manual catalog refresh")
		}
		require.Equal(t, int32(2), fetchCalls.Load())

		fyne.DoAndWait(func() {
			if top := w.Canvas().Overlays().Top(); top != nil {
				top.Hide()
			}
		})
	})

	t.Run("error replaces loading label", func(t *testing.T) {
		release := make(chan struct{})
		var releaseOnce sync.Once
		closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(closeRelease)

		var done <-chan struct{}
		fyne.DoAndWait(func() {
			done = tab.browseCuratedWithFetcher(func(ctx context.Context) ([]pluginhost.CuratedRelease, error) {
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return nil, errors.New("catalog unavailable")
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
			finalTexts, _, _, _ = inspectCuratedOverlay(top)
			top.Hide()
		})
		require.NotContains(t, finalTexts, "Loading catalog…")
		require.Contains(t, finalTexts, "Catalog Error")
		require.Contains(t, finalTexts, "catalog unavailable")
	})
}

func TestPluginSettingsForm_FileFieldRendersEntryAndBrowseButton(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	w := fyneApp.NewWindow("TestFileSetting")

	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	store, err := config.NewFileStore(loc)
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	uuid := "com.example.fileform"
	cfg.Plugins.PluginSettings[uuid] = map[string]any{
		"export_dir": filepath.Join(tmpDir, "exports"),
	}
	mgr := pluginhost.NewManager(pluginhost.Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: pluginhost.HostCallbacks{
			GetConfig: func() *config.Config { return cfg },
			UpdateConfig: func(fn func(c *config.Config)) error {
				fn(cfg)
				return store.Save(cfg)
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	schema := []*pluginv1.SettingField{
		{
			Key:         "export_dir",
			Label:       "Output Location",
			Type:        pluginv1.SettingFieldType_SETTING_FIELD_TYPE_FILE,
			Section:     "End-Stream Scene",
			Placeholder: "Folder or file path",
		},
	}
	form := newPluginSettingsForm(w, mgr, uuid, schema, nil)
	obj := form.Build()
	require.NotNil(t, obj)

	var entries []*widget.Entry
	var buttons map[string]*widget.Button
	_, buttons, _, _ = inspectCuratedOverlay(obj)
	var collectEntries func(fyne.CanvasObject)
	collectEntries = func(o fyne.CanvasObject) {
		if o == nil {
			return
		}
		if e, ok := o.(*widget.Entry); ok {
			entries = append(entries, e)
			return
		}
		if e, ok := o.(*ScrollPassEntry); ok {
			entries = append(entries, &e.Entry)
			return
		}
		if c, ok := o.(*fyne.Container); ok {
			for _, ch := range c.Objects {
				collectEntries(ch)
			}
			return
		}
		if wd, ok := o.(fyne.Widget); ok {
			for _, ch := range test.WidgetRenderer(wd).Objects() {
				collectEntries(ch)
			}
		}
	}
	collectEntries(obj)

	require.Len(t, entries, 1)
	require.Equal(t, filepath.Join(tmpDir, "exports"), entries[0].Text)
	require.Contains(t, buttons, "Browse…")

	// Saving through the form approves the FILE destination; Reset Defaults must clear FILE destinations
	// (never trusting a manifest-supplied DefaultValue).
	schema[0].DefaultValue = &pluginv1.SettingValue{
		Kind: &pluginv1.SettingValue_StringVal{StringVal: filepath.Join(tmpDir, "manifest_default")},
	}
	saveBtn, hasSave := buttons["Save Settings"]
	require.True(t, hasSave)
	fyne.DoAndWait(func() {
		test.Tap(saveBtn)
	})
	require.Equal(t, filepath.Join(tmpDir, "exports"), cfg.Plugins.ApprovedExportPaths[uuid]["export_dir"])

	resetBtn, hasReset := buttons["Reset Defaults"]
	require.True(t, hasReset)
	fyne.DoAndWait(func() {
		test.Tap(resetBtn)
	})
	require.Empty(t, cfg.Plugins.PluginSettings[uuid]["export_dir"])
	_, stillApproved := cfg.Plugins.ApprovedExportPaths[uuid]["export_dir"]
	require.False(t, stillApproved, "Reset Defaults must clear ApprovedExportPaths for FILE settings")
}

func TestPluginsTabReloadRunsOffUIThread(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	w := fyneApp.NewWindow("TestAsyncPluginReload")

	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	store, err := config.NewFileStore(loc)
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), store)
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.PluginManager().Start())

	var statusMu sync.Mutex
	var statuses []string
	asyncDone := make(chan struct{}, 1)
	reloadedDone := make(chan struct{}, 1)
	op2Done := make(chan struct{}, 1)
	panicDone := make(chan struct{}, 1)
	clearDone := make(chan struct{}, 1)
	tab := NewPluginsTabView(w, sess, func(msg string) {
		statusMu.Lock()
		statuses = append(statuses, msg)
		statusMu.Unlock()
		switch {
		case msg == "Async op complete":
			select {
			case asyncDone <- struct{}{}:
			default:
			}
		case msg == "Plugins reloaded":
			select {
			case reloadedDone <- struct{}{}:
			default:
			}
		case msg == "Op2 done":
			select {
			case op2Done <- struct{}{}:
			default:
			}
		case msg == "":
			select {
			case clearDone <- struct{}{}:
			default:
			}
		case strings.HasPrefix(msg, "Panic failed: "):
			select {
			case panicDone <- struct{}{}:
			default:
			}
		}
	})
	_ = tab.Build()
	defer tab.Close()

	isReloadDisabled := func() bool {
		var disabled bool
		fyne.DoAndWait(func() {
			disabled = tab.reloadBtn.Disabled()
		})
		return disabled
	}

	started := make(chan struct{})
	release := make(chan struct{})
	fyne.DoAndWait(func() {
		tab.runPluginOp("", "Reloading plugins...", "Async op complete", "Reload failed: ", func() error {
			close(started)
			<-release
			return nil
		})
	})

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("expected async plugin op to start off the UI thread")
	}
	require.True(t, isReloadDisabled(), "reloadBtn should be disabled while background op is running")

	close(release)
	select {
	case <-asyncDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async plugin op completion")
	}
	require.False(t, isReloadDisabled(), "reloadBtn should be re-enabled after async op completes")

	fyne.DoAndWait(func() {
		test.Tap(tab.reloadBtn)
	})
	select {
	case <-reloadedDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Reload All completion")
	}
	require.False(t, isReloadDisabled())

	// Empty doneMsg must clear busy status rather than leaving it stuck on screen.
	fyne.DoAndWait(func() {
		tab.runPluginOp("com.example.clear", "Working...", "", "Failed: ", func() error {
			return nil
		})
	})
	select {
	case <-clearDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for empty doneMsg to clear busy status")
	}
	require.False(t, isReloadDisabled())

	// Multiple queued per-plugin ops must execute strictly in FIFO submission order.
	var orderMu sync.Mutex
	var order []string
	op1Started := make(chan struct{})
	releaseOp1 := make(chan struct{})
	fyne.DoAndWait(func() {
		tab.runPluginOp("com.example.fifo", "Op1...", "Op1 done", "Op1 failed: ", func() error {
			close(op1Started)
			<-releaseOp1
			orderMu.Lock()
			order = append(order, "first")
			orderMu.Unlock()
			return nil
		})
		tab.runPluginOp("com.example.fifo", "Op2...", "Op2 done", "Op2 failed: ", func() error {
			orderMu.Lock()
			order = append(order, "second")
			orderMu.Unlock()
			return nil
		})
	})
	select {
	case <-op1Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first queued op")
	}
	close(releaseOp1)
	select {
	case <-op2Done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for second queued op")
	}
	orderMu.Lock()
	require.Equal(t, []string{"first", "second"}, order)
	orderMu.Unlock()

	// Panic inside background plugin op must recover cleanly and re-enable reloadBtn.
	fyne.DoAndWait(func() {
		tab.runPluginOp("", "Panicking...", "Should not succeed", "Panic failed: ", func() error {
			panic("simulated plugin op crash")
		})
	})
	select {
	case <-panicDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for recovered panic status")
	}
	require.False(t, isReloadDisabled())

	statusMu.Lock()
	gotStatuses := slices.Clone(statuses)
	statusMu.Unlock()
	require.Contains(t, gotStatuses, "Reloading plugins...")
	require.Contains(t, gotStatuses, "Async op complete")
	require.Contains(t, gotStatuses, "Plugins reloaded")
}

func TestPluginStartupErrorDetectsFailedPlugin(t *testing.T) {
	tmpDir := t.TempDir()
	wasmDir := filepath.Join(tmpDir, "wasm")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wasmDir, "broken.wasm"), []byte("not-valid-wasm"), 0o644))

	cfg := config.DefaultConfig()
	mgr := pluginhost.NewManager(pluginhost.Options{
		BaseDir:  tmpDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: pluginhost.HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
		},
	})
	require.NoError(t, mgr.Start())
	defer func() { _ = mgr.Close() }()

	// Invalid WASM fails before manifest UUID is populated, so create a bad native plugin with a known UUID.
	badNativeDir := filepath.Join(tmpDir, "native", "broken-native")
	require.NoError(t, os.MkdirAll(badNativeDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(badNativeDir, "plugin.json"), []byte(`{"uuid":"com.example.broken","name":"Broken","binary":"missing.exe"}`), 0o644))
	require.NoError(t, mgr.Reload())

	err := pluginStartupError(mgr, "com.example.broken")
	require.Error(t, err)
	require.NoError(t, pluginStartupError(mgr, "com.example.nonexistent"))
}
