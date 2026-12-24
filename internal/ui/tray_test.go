package ui

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/assets"
	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

type fakeInterceptWindow struct {
	fyne.Window
	closeIntercept func()
	showCount      atomic.Int32
	hideCount      atomic.Int32
	closeCount     atomic.Int32
	focusCount     atomic.Int32
}

func (w *fakeInterceptWindow) SetCloseIntercept(cb func()) {
	w.closeIntercept = cb
	w.Window.SetCloseIntercept(cb)
}

func (w *fakeInterceptWindow) Show() {
	w.showCount.Add(1)
	w.Window.Show()
}

func (w *fakeInterceptWindow) Hide() {
	w.hideCount.Add(1)
	w.Window.Hide()
}

func (w *fakeInterceptWindow) Close() {
	w.closeCount.Add(1)
	w.Window.Close()
}

func (w *fakeInterceptWindow) RequestFocus() {
	w.focusCount.Add(1)
	w.Window.RequestFocus()
}

type fakeDesktopApp struct {
	fyne.App
	windows     []*fakeInterceptWindow
	trayIcon    fyne.Resource
	trayWindow  fyne.Window
	trayMenu    *fyne.Menu
	trayTooltip string
	trayTapped  func()
	quitCount   atomic.Int32
}

func (a *fakeDesktopApp) NewWindow(title string) fyne.Window {
	w := &fakeInterceptWindow{Window: a.App.NewWindow(title)}
	a.windows = append(a.windows, w)
	return w
}

func (a *fakeDesktopApp) Quit() {
	a.quitCount.Add(1)
	a.App.Quit()
}

func (a *fakeDesktopApp) SetSystemTrayMenu(menu *fyne.Menu) {
	a.trayMenu = menu
}

func (a *fakeDesktopApp) SetSystemTrayIcon(icon fyne.Resource) {
	a.trayIcon = icon
}

func (a *fakeDesktopApp) SetSystemTrayWindow(w fyne.Window) {
	a.trayWindow = w
	// Mirror Fyne's desktop driver, which overwrites close intercept with w.Hide.
	w.SetCloseIntercept(w.Hide)
}

func newTestDesktopMainWindow(t *testing.T, cfg *config.Config) (*fakeDesktopApp, *fakeInterceptWindow, *app.Session, *MainWindow) {
	t.Helper()
	baseApp := test.NewApp()
	deskApp := &fakeDesktopApp{App: baseApp}
	t.Cleanup(func() {
		baseApp.Quit()
	})

	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	if err := sess.Start(); err != nil {
		t.Fatalf("sess.Start() error = %v", err)
	}
	t.Cleanup(func() {
		_ = sess.Close()
	})

	mw := NewMainWindow(deskApp, sess)
	mw.trayAvailable = func() bool { return true }
	prevSetOnTapped := setSystemTrayOnTappedFunc
	prevSetTooltip := setSystemTrayTooltipFunc
	setSystemTrayOnTappedFunc = func(fn func()) {
		deskApp.trayTapped = fn
	}
	setSystemTrayTooltipFunc = func(tip string) {
		deskApp.trayTooltip = tip
	}
	t.Cleanup(func() {
		setSystemTrayOnTappedFunc = prevSetOnTapped
		setSystemTrayTooltipFunc = prevSetTooltip
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
		if mw.modeHotkeyMgr != nil {
			mw.modeHotkeyMgr.Close()
		}
	})
	if len(deskApp.windows) == 0 {
		t.Fatal("expected NewMainWindow to create a window")
	}
	return deskApp, deskApp.windows[0], sess, mw
}

func findTrayMenuItem(menu *fyne.Menu, label string) *fyne.MenuItem {
	if menu == nil {
		return nil
	}
	for _, item := range menu.Items {
		if item.Label == label {
			return item
		}
	}
	return nil
}

func waitForCloseDone(t *testing.T, mw *MainWindow) {
	t.Helper()
	select {
	case <-mw.closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for MainWindow closeDone")
	}
}

func TestTrayPreferenceDefaultsAndPersistence(t *testing.T) {
	_, _, sess, mw := newTestDesktopMainWindow(t, nil)

	if !mw.KeepInTrayOnClose() {
		t.Fatal("expected KeepInTrayOnClose to default to true")
	}
	if mw.StartMinimizedToTray() {
		t.Fatal("expected StartMinimizedToTray to default to false")
	}

	mw.SetKeepInTrayOnClose(false)
	mw.SetStartMinimizedToTray(true)

	if mw.KeepInTrayOnClose() {
		t.Fatal("expected KeepInTrayOnClose to persist false")
	}
	if !mw.StartMinimizedToTray() {
		t.Fatal("expected StartMinimizedToTray to persist true")
	}

	loaded, err := sess.ConfigStore().Load()
	if err != nil {
		t.Fatalf("ConfigStore.Load() error = %v", err)
	}
	if loaded.Tray.EffectiveKeepInTrayOnClose() {
		t.Fatal("expected persisted KeepInTrayOnClose=false in ConfigStore")
	}
	if !loaded.Tray.StartMinimizedToTray {
		t.Fatal("expected persisted StartMinimizedToTray=true in ConfigStore")
	}
}

func TestSetupSystemTrayRegistersMenuAndRestoresCloseIntercept(t *testing.T) {
	deskApp, win, _, mw := newTestDesktopMainWindow(t, nil)

	if win.Title() != MainWindowTitle {
		t.Fatalf("expected main window title %q, got %q", MainWindowTitle, win.Title())
	}
	if !mw.SetupSystemTray(assets.AppIcon) {
		t.Fatal("expected SetupSystemTray to return true for desktop.App")
	}
	if !mw.trayRegistered {
		t.Fatal("expected trayRegistered to be true")
	}
	if deskApp.trayIcon == nil {
		t.Fatal("expected SetSystemTrayIcon to be called")
	}
	if deskApp.trayWindow != win {
		t.Fatal("expected SetSystemTrayWindow to receive main window")
	}
	if deskApp.trayMenu == nil {
		t.Fatal("expected SetSystemTrayMenu to be called")
	}
	if deskApp.trayTooltip != MainWindowTitle {
		t.Fatalf("expected tray tooltip %q, got %q", MainWindowTitle, deskApp.trayTooltip)
	}

	showItem := findTrayMenuItem(deskApp.trayMenu, "Show TownCrier")
	if showItem == nil || showItem.Action == nil {
		t.Fatalf("expected Show TownCrier menu item, got %+v", deskApp.trayMenu.Items)
	}
	panicItem := findTrayMenuItem(deskApp.trayMenu, "Panic Mute")
	if panicItem == nil || panicItem.Action == nil {
		t.Fatalf("expected Panic Mute menu item, got %+v", deskApp.trayMenu.Items)
	}
	quitItem := findTrayMenuItem(deskApp.trayMenu, "Quit")
	if quitItem == nil || !quitItem.IsQuit || quitItem.Action == nil {
		t.Fatalf("expected Quit menu item with IsQuit=true and Action, got %+v", quitItem)
	}

	// Verify close intercept was re-bound after SetSystemTrayWindow and honors KeepInTrayOnClose=false.
	mw.SetKeepInTrayOnClose(false)
	if win.closeIntercept == nil {
		t.Fatal("expected close intercept to be set")
	}
	win.closeIntercept()
	waitForCloseDone(t, mw)
	if deskApp.quitCount.Load() != 1 {
		t.Fatalf("expected re-bound close intercept to quit when KeepInTrayOnClose=false, got quitCount=%d", deskApp.quitCount.Load())
	}
}

func TestCloseHidesToTrayAndRestoresWindow(t *testing.T) {
	prevFG := bringWindowToForegroundFunc
	fgCalls := 0
	bringWindowToForegroundFunc = func(fyne.Window) { fgCalls++ }
	t.Cleanup(func() { bringWindowToForegroundFunc = prevFG })

	deskApp, win, sess, mw := newTestDesktopMainWindow(t, nil)
	mw.SetupSystemTray(assets.AppIcon)

	win.closeIntercept()

	if win.hideCount.Load() != 1 {
		t.Fatalf("expected Hide() to be called once, got %d", win.hideCount.Load())
	}
	if win.closeCount.Load() != 0 || deskApp.quitCount.Load() != 0 || !sess.IsRunning() {
		t.Fatalf("expected app and session to stay running in tray (close=%d quit=%d running=%v)", win.closeCount.Load(), deskApp.quitCount.Load(), sess.IsRunning())
	}
	if !mw.hiddenInTray.Load() {
		t.Fatal("expected hiddenInTray to be true after hideToTray")
	}

	showItem := findTrayMenuItem(deskApp.trayMenu, "Show TownCrier")
	showItem.Action()
	if win.showCount.Load() != 1 || win.focusCount.Load() != 1 || fgCalls != 1 {
		t.Fatalf("expected Show TownCrier to show and focus window, got show=%d focus=%d fg=%d", win.showCount.Load(), win.focusCount.Load(), fgCalls)
	}
	if mw.hiddenInTray.Load() {
		t.Fatal("expected hiddenInTray to be cleared after ShowAndFocus")
	}
}

func TestTrayPanicMuteItemTogglesAndUpdatesLabel(t *testing.T) {
	deskApp, _, sess, mw := newTestDesktopMainWindow(t, nil)
	mw.SetupSystemTray(assets.AppIcon)

	panicItem := findTrayMenuItem(deskApp.trayMenu, "Panic Mute")
	if panicItem == nil {
		t.Fatal("expected Panic Mute tray item")
	}

	panicItem.Action()
	if !sess.IsPanicked() {
		t.Fatal("expected tray Panic Mute action to engage panic mode")
	}
	if panicItem.Label != "Unmute Panic" {
		t.Fatalf("expected tray item label to become Unmute Panic, got %q", panicItem.Label)
	}

	panicItem.Action()
	if sess.IsPanicked() {
		t.Fatal("expected second tray Panic Mute action to unmute panic mode")
	}
	if panicItem.Label != "Panic Mute" {
		t.Fatalf("expected tray item label to revert to Panic Mute, got %q", panicItem.Label)
	}
}

func TestTrayQuitCleansUpEvenWhenInitiallyHiddenInTray(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.WindowMaximized = true
	deskApp, win, sess, mw := newTestDesktopMainWindow(t, cfg)
	mw.SetupSystemTray(assets.AppIcon)
	mw.SetInitiallyHiddenInTray(true)

	quitItem := findTrayMenuItem(deskApp.trayMenu, "Quit")
	quitItem.Action()
	waitForCloseDone(t, mw)

	if win.closeCount.Load() != 1 || deskApp.quitCount.Load() != 1 || sess.IsRunning() {
		t.Fatalf("expected tray Quit to stop session and close cleanly (close=%d quit=%d running=%v)", win.closeCount.Load(), deskApp.quitCount.Load(), sess.IsRunning())
	}

	loaded, err := sess.ConfigStore().Load()
	if err != nil {
		t.Fatalf("ConfigStore.Load() error = %v", err)
	}
	if !loaded.WindowMaximized {
		t.Fatal("expected quitting directly from hidden tray not to clobber saved WindowMaximized=true")
	}
}

func TestShowAndFocusAppliesInitialMaximizeOnce(t *testing.T) {
	prevMax := maximizeWindowFunc
	prevFG := bringWindowToForegroundFunc
	var calls []string
	maximizeWindowFunc = func(fyne.Window) { calls = append(calls, "maximize") }
	bringWindowToForegroundFunc = func(fyne.Window) { calls = append(calls, "foreground") }
	t.Cleanup(func() {
		maximizeWindowFunc = prevMax
		bringWindowToForegroundFunc = prevFG
	})

	cfg := config.DefaultConfig()
	cfg.WindowMaximized = true
	_, _, _, mw := newTestDesktopMainWindow(t, cfg)
	mw.SetupSystemTray(assets.AppIcon)
	mw.SetInitiallyHiddenInTray(true)

	mw.ShowAndFocus()
	if !slices.Equal(calls, []string{"maximize", "foreground"}) {
		t.Fatalf("first ShowAndFocus calls = %v, want [maximize foreground]", calls)
	}

	calls = nil
	mw.ShowAndFocus()
	if !slices.Equal(calls, []string{"foreground"}) {
		t.Fatalf("second ShowAndFocus calls = %v, want [foreground]", calls)
	}
}

func TestSettingsGeneralTrayCheckboxesPersistConfig(t *testing.T) {
	_, _, sess, mw := newTestDesktopMainWindow(t, nil)
	mw.EnsureSettingsBuilt()

	if mw.settingsTab == nil || mw.settingsTab.keepInTrayCheck == nil || mw.settingsTab.startMinimizedCheck == nil {
		t.Fatal("expected tray checkboxes to be initialized in SettingsView")
	}
	if !mw.settingsTab.keepInTrayCheck.Checked {
		t.Fatal("expected Keep in system tray on close checkbox to default to checked")
	}
	if mw.settingsTab.startMinimizedCheck.Checked {
		t.Fatal("expected Start minimized to system tray checkbox to default to unchecked")
	}

	test.Tap(mw.settingsTab.keepInTrayCheck)
	test.Tap(mw.settingsTab.startMinimizedCheck)

	if mw.KeepInTrayOnClose() {
		t.Fatal("expected unchecking Keep in system tray on close to update config")
	}
	if !mw.StartMinimizedToTray() {
		t.Fatal("expected checking Start minimized to system tray to update config")
	}

	// Verify SyncFromConfig reflects external config updates without clobbering.
	if err := sess.SaveTrayConfig(true, false); err != nil {
		t.Fatalf("SaveTrayConfig error = %v", err)
	}
	mw.settingsTab.SyncFromConfig()
	if !mw.settingsTab.keepInTrayCheck.Checked {
		t.Fatal("expected SyncFromConfig to restore Keep in system tray on close")
	}
	if mw.settingsTab.startMinimizedCheck.Checked {
		t.Fatal("expected SyncFromConfig to restore Start minimized to system tray")
	}
}

func TestNonDesktopAppDoesNotHideToNonExistentTray(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	if err := sess.Start(); err != nil {
		t.Fatalf("sess.Start() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	mw := NewMainWindow(appObj, sess)
	if mw.SetupSystemTray(assets.AppIcon) {
		t.Fatal("expected SetupSystemTray to return false on non-desktop test.App")
	}
	if mw.trayRegistered {
		t.Fatal("expected trayRegistered to remain false")
	}
	mw.handleCloseRequest()
	waitForCloseDone(t, mw)
	if sess.IsRunning() {
		t.Fatal("expected handleCloseRequest to shut down session when tray is unsupported")
	}
}

func TestUnavailableSystemTraySkipsRegistrationAndFallsBackToNormalClose(t *testing.T) {
	deskApp, win, sess, mw := newTestDesktopMainWindow(t, nil)
	mw.trayAvailable = func() bool { return false }

	if mw.SetupSystemTray(assets.AppIcon) {
		t.Fatal("expected SetupSystemTray to report false when tray watcher is unavailable")
	}
	if mw.trayRegistered {
		t.Fatal("expected trayRegistered to remain false when tray is unavailable")
	}
	if deskApp.trayMenu != nil || deskApp.trayWindow != nil || deskApp.trayTapped != nil || deskApp.trayTooltip != "" {
		t.Fatal("expected SetupSystemTray not to install Fyne tray hooks when tray is unavailable")
	}

	win.closeIntercept()
	waitForCloseDone(t, mw)
	if win.closeCount.Load() != 1 || deskApp.quitCount.Load() != 1 || sess.IsRunning() {
		t.Fatalf("expected normal close + quit when tray is unavailable (close=%d quit=%d running=%v)", win.closeCount.Load(), deskApp.quitCount.Load(), sess.IsRunning())
	}
}

func TestTrayDisappearingAfterSetupFallsBackToNormalClose(t *testing.T) {
	deskApp, win, sess, mw := newTestDesktopMainWindow(t, nil)
	trayReady := true
	mw.trayAvailable = func() bool { return trayReady }

	if !mw.SetupSystemTray(assets.AppIcon) {
		t.Fatal("expected SetupSystemTray to succeed when tray watcher is available")
	}

	win.closeIntercept()
	if win.hideCount.Load() != 1 || win.closeCount.Load() != 0 || deskApp.quitCount.Load() != 0 {
		t.Fatalf("expected close to hide while tray is available (hide=%d close=%d quit=%d)", win.hideCount.Load(), win.closeCount.Load(), deskApp.quitCount.Load())
	}

	// If the tray disappears later, TownCrier performs a normal close + quit instead of stranding hidden.
	trayReady = false
	win.closeIntercept()
	waitForCloseDone(t, mw)
	if win.hideCount.Load() != 2 || win.closeCount.Load() != 1 || deskApp.quitCount.Load() != 1 || sess.IsRunning() {
		t.Fatalf("expected normal close + quit once tray becomes unavailable (hide=%d close=%d quit=%d running=%v)", win.hideCount.Load(), win.closeCount.Load(), deskApp.quitCount.Load(), sess.IsRunning())
	}
}

func TestTrayLeftClickRoutesThroughShowAndFocus(t *testing.T) {
	prevMax := maximizeWindowFunc
	prevFG := bringWindowToForegroundFunc
	var calls []string
	maximizeWindowFunc = func(fyne.Window) { calls = append(calls, "maximize") }
	bringWindowToForegroundFunc = func(fyne.Window) { calls = append(calls, "foreground") }
	t.Cleanup(func() {
		maximizeWindowFunc = prevMax
		bringWindowToForegroundFunc = prevFG
	})

	cfg := config.DefaultConfig()
	cfg.WindowMaximized = true
	deskApp, win, _, mw := newTestDesktopMainWindow(t, cfg)
	if !mw.SetupSystemTray(assets.AppIcon) {
		t.Fatal("expected SetupSystemTray to return true")
	}
	if deskApp.trayTapped == nil {
		t.Fatal("expected SetupSystemTray to register tray left-click tap handler")
	}
	mw.SetInitiallyHiddenInTray(true)

	deskApp.trayTapped()
	if win.showCount.Load() != 1 || win.focusCount.Load() != 1 {
		t.Fatalf("expected tray left-click to show and focus window, got show=%d focus=%d", win.showCount.Load(), win.focusCount.Load())
	}
	if mw.hiddenInTray.Load() {
		t.Fatal("expected tray left-click to clear hiddenInTray")
	}
	if !slices.Equal(calls, []string{"maximize", "foreground"}) {
		t.Fatalf("expected tray left-click to apply initial maximize and foreground, got %v", calls)
	}
}

func TestResizedBeforeFirstShowDoesNotClobberSavedGeometry(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.WindowMaximized = true
	_, _, sess, mw := newTestDesktopMainWindow(t, cfg)
	mw.SetInitiallyHiddenInTray(true)

	mw.onMainWindowResized()
	mw.persistWindowGeometry()

	loaded, err := sess.ConfigStore().Load()
	if err != nil {
		t.Fatalf("ConfigStore.Load() error = %v", err)
	}
	if !loaded.WindowMaximized {
		t.Fatal("expected resize/persist before first presentation not to clobber WindowMaximized=true")
	}
}

func TestLaunchTrackerSetDownloadModelRequestsAttentionBeforeProgress(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	tracker, win := NewLaunchWindow(appObj)
	defer win.Close()

	var attentionCalls atomic.Int32
	tracker.SetOnRequireAttention(func() {
		attentionCalls.Add(1)
	})

	tracker.SetDownloadModel("Kokoro-82M")
	if got := attentionCalls.Load(); got != 1 {
		t.Fatalf("expected SetDownloadModel to trigger attention immediately before progress bytes, got %d", got)
	}

	tracker.SetDownloadProgress(1024, 4096)
	if got := attentionCalls.Load(); got != 1 {
		t.Fatalf("expected subsequent SetDownloadProgress not to duplicate attention call, got %d", got)
	}
}

type failingTrayStore struct {
	inner *config.MemoryStore
	err   error
}

func (s *failingTrayStore) Load() (*config.Config, error) { return s.inner.Load() }
func (s *failingTrayStore) Save(*config.Config) error     { return s.err }
func (s *failingTrayStore) Location() string              { return s.inner.Location() }

func TestSettingsTrayCheckboxRevertsOnSaveError(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := config.DefaultConfig()
	store := &failingTrayStore{
		inner: config.NewMemoryStore(cfg),
		err:   errors.New("disk read-only"),
	}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), store)
	defer func() { _ = sess.Close() }()

	win := appObj.NewWindow("Settings Test")
	defer win.Close()

	var statusMsg string
	sv := NewSettingsView(win, cfg, nil, nil)
	sv.SetSession(sess)
	sv.SetModelDir(t.TempDir())
	sv.SetSTTModelDir(t.TempDir())
	sv.SetStatusHandler(func(msg string) { statusMsg = msg })
	_ = sv.buildTrayCard()

	test.Tap(sv.keepInTrayCheck)
	if !sv.keepInTrayCheck.Checked {
		t.Fatal("expected Keep in system tray on close to revert to checked when save fails")
	}
	if !sess.Config().Tray.EffectiveKeepInTrayOnClose() {
		t.Fatal("expected session tray config to remain true when save fails")
	}
	if !strings.Contains(statusMsg, "Failed to save tray settings") {
		t.Fatalf("expected failure status message, got %q", statusMsg)
	}

	statusMsg = ""
	test.Tap(sv.startMinimizedCheck)
	if sv.startMinimizedCheck.Checked {
		t.Fatal("expected Start minimized to system tray to revert to unchecked when save fails")
	}
	if sess.Config().Tray.StartMinimizedToTray {
		t.Fatal("expected session start-minimized config to remain false when save fails")
	}
	if !strings.Contains(statusMsg, "Failed to save tray settings") {
		t.Fatalf("expected failure status message on start-minimized failure, got %q", statusMsg)
	}
}
