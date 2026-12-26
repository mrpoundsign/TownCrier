package ui

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/kick"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestMainWindowCreation(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
	}()
	if mw == nil || mw.Window == nil {
		t.Fatal("expected non-nil MainWindow and Window")
	}

	if mw.dashboardBtn == nil || mw.viewersBtn == nil || mw.logsBtn == nil || mw.settingsBtn == nil {
		t.Fatal("expected non-nil navigation buttons")
	}

	if mw.dashboardBtn.Text != "Dashboard" {
		t.Errorf("expected 'Dashboard', got %q", mw.dashboardBtn.Text)
	}
	if mw.viewersBtn.Text != "Viewers" {
		t.Errorf("expected 'Viewers', got %q", mw.viewersBtn.Text)
	}
	if mw.logsBtn.Text != "Logs" {
		t.Errorf("expected 'Logs', got %q", mw.logsBtn.Text)
	}
	if mw.settingsBtn.Text != "Settings" {
		t.Errorf("expected 'Settings' for settings button, got %q", mw.settingsBtn.Text)
	}

	if mw.currentTab != TabIndexDashboard {
		t.Errorf("expected initial tab Dashboard (%d), got %d", TabIndexDashboard, mw.currentTab)
	}

	// Test switching tabs
	mw.SelectTab(TabIndexLogs)
	if mw.currentTab != TabIndexLogs {
		t.Errorf("expected current tab Logs (%d), got %d", TabIndexLogs, mw.currentTab)
	}
}

func TestMainWindowCloseIntercept(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()
	_ = session.Start()

	mw := NewMainWindow(appObj, session)
	if mw == nil || mw.Window == nil {
		t.Fatal("expected non-nil MainWindow")
	}

	// Trigger window close (invokes SetCloseIntercept)
	mw.Window.Close()

	if session.IsRunning() {
		t.Error("expected session to be stopped after window close intercept")
	}
}

func TestMainWindowPanicToggle(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()
	_ = session.Start()

	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
	}()

	if session.IsPanicked() {
		t.Fatal("expected session to not be panicked initially")
	}

	// Activate Panic Mode
	mw.triggerTogglePanic()
	var panickedBtnText string
	mw.Bus().RunUI(func() {
		panickedBtnText = mw.panicBtn.Text
	})
	if !session.IsPanicked() {
		t.Error("expected session to be panicked after first toggle")
	}
	if panickedBtnText != "PANIC MUTED — Click or Ctrl+Shift+M to Unmute" {
		t.Errorf("unexpected panicBtn text when panicked: %q", panickedBtnText)
	}

	// Deactivate Panic Mode
	mw.triggerTogglePanic()
	var unmutedBtnText string
	mw.Bus().RunUI(func() {
		unmutedBtnText = mw.panicBtn.Text
	})
	if session.IsPanicked() {
		t.Error("expected session to not be panicked after second toggle")
	}
	if unmutedBtnText != "PANIC MUTE (Esc / Ctrl+Shift+M)" {
		t.Errorf("unexpected panicBtn text when unmuted: %q", unmutedBtnText)
	}

	// Test custom hotkey application
	_ = session.UpdateConfig(func(c *config.Config) {
		c.Safety.PanicHotkey = "Alt+F9"
	})
	hotkeyErr := mw.ApplyPanicHotkey("Alt+F9")
	var hotkeyBtnText string
	mw.Bus().RunUI(func() {
		hotkeyBtnText = mw.panicBtn.Text
	})
	if hotkeyErr != nil {
		t.Errorf("ApplyPanicHotkey failed: %v", hotkeyErr)
	}
	if hotkeyBtnText != "PANIC MUTE (Esc / Alt+F9)" {
		t.Errorf("unexpected panicBtn text after hotkey change: %q", hotkeyBtnText)
	}
}

func TestMainWindowServiceVisibilityToggle(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
	}()
	mw.EnsureSettingsBuilt()

	// Settings sub-tabs initially have 12 items: General, Audio & Devices, Text-to-Speech, Rules & Safety, OBS & Overlays, Logs & Backups, Remote Processing, Plugins, Twitch, YouTube, TikTok, Kick
	if len(mw.settingsTab.subTabs.Items) != 12 {
		t.Fatalf("expected 12 settings sub-tabs initially, got %d", len(mw.settingsTab.subTabs.Items))
	}

	// Disable YouTube in Settings
	mw.settingsTab.youtubeCheck.SetChecked(false)
	if len(mw.settingsTab.subTabs.Items) != 11 {
		t.Fatalf("expected 11 settings sub-tabs after disabling YouTube, got %d", len(mw.settingsTab.subTabs.Items))
	}
	if mw.youtubeStatusDot.Visible() {
		t.Error("expected youtubeStatusDot to be hidden when YouTube service is disabled")
	}
	if session.Config().Platforms["youtube"].Enabled {
		t.Error("expected youtube Enabled to be false when unchecked in Settings")
	}

	// Re-enable YouTube in Settings
	mw.settingsTab.youtubeCheck.SetChecked(true)
	if len(mw.settingsTab.subTabs.Items) != 12 {
		t.Fatalf("expected 12 settings sub-tabs after re-enabling YouTube, got %d", len(mw.settingsTab.subTabs.Items))
	}
	if !mw.youtubeStatusDot.Visible() {
		t.Error("expected youtubeStatusDot to be visible when YouTube service is enabled")
	}
	if !session.Config().Platforms["youtube"].Enabled {
		t.Error("expected youtube Enabled to be true when checked in Settings")
	}

	// Disable TikTok in Settings
	mw.settingsTab.tiktokCheck.SetChecked(false)
	if len(mw.settingsTab.subTabs.Items) != 11 {
		t.Fatalf("expected 11 settings sub-tabs after disabling TikTok, got %d", len(mw.settingsTab.subTabs.Items))
	}
	if mw.tiktokStatusDot.Visible() {
		t.Error("expected tiktokStatusDot to be hidden when TikTok service is disabled")
	}

	// Disable Kick in Settings
	mw.settingsTab.kickCheck.SetChecked(false)
	if len(mw.settingsTab.subTabs.Items) != 10 {
		t.Fatalf("expected 10 settings sub-tabs after disabling Kick, got %d", len(mw.settingsTab.subTabs.Items))
	}
	if mw.kickStatusDot.Visible() {
		t.Error("expected kickStatusDot to be hidden when Kick service is disabled")
	}
}

func TestMainWindowPlatformStatusResolution(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := config.DefaultConfig()
	cfg.Platforms["twitch"] = config.PlatformConfig{
		Enabled:     false,
		AccountName: "",
	}
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()
	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
		mw.Window.Close()
	}()

	// 1. Disabled platform returns gray Inactive
	dot, tip := mw.resolvePlatformStatus("twitch", "disconnected", "")
	if dot != "gray" || tip != "Twitch: Inactive" {
		t.Errorf("expected gray Twitch: Inactive, got %s %s", dot, tip)
	}

	// 2. Enabled but no channel returns yellow Enabled (No Channel Configured)
	c := session.Config()
	pCfg := c.Platforms["twitch"]
	pCfg.Enabled = true
	pCfg.AccountName = ""
	c.Platforms["twitch"] = pCfg
	_ = session.ReloadConfig(c)

	dot, tip = mw.resolvePlatformStatus("twitch", "disconnected", "")
	if dot != "yellow" || tip != "Twitch: Enabled (No Channel Configured)" {
		t.Errorf("expected yellow Twitch: Enabled (No Channel Configured), got %s %s", dot, tip)
	}

	// 3. Enabled with channel configured
	pCfg.AccountName = "streamer"
	c.Platforms["twitch"] = pCfg
	_ = session.ReloadConfig(c)

	dot, tip = mw.resolvePlatformStatus("twitch", "connected", "#streamer")
	if dot != "green" || tip != "Twitch: Live (#streamer)" {
		t.Errorf("expected green Twitch: Live (#streamer), got %s %s", dot, tip)
	}

	dot, tip = mw.resolvePlatformStatus("twitch", "waiting", "")
	if dot != "yellow" || tip != "Twitch: Waiting for stream..." {
		t.Errorf("expected yellow Twitch: Waiting for stream..., got %s %s", dot, tip)
	}

	dot, tip = mw.resolvePlatformStatus("twitch", "connecting", "")
	if dot != "yellow" || tip != "Twitch: Connecting..." {
		t.Errorf("expected yellow Twitch: Connecting..., got %s %s", dot, tip)
	}

	dot, tip = mw.resolvePlatformStatus("twitch", "disconnected", "network down")
	if dot != "red" || tip != "Twitch: Disconnected (network down)" {
		t.Errorf("expected red Twitch: Disconnected (network down), got %s %s", dot, tip)
	}

	// 4. Test updatePlatformBadge propagates to status badge widget
	mw.updatePlatformBadge("twitch", "connected", "live")
	if mw.twitchStatusDot.StatusDot() != "green" {
		t.Errorf("expected badge status dot green, got %s", mw.twitchStatusDot.StatusDot())
	}
	if mw.twitchStatusDot.Tooltip() != "Twitch: Live (live)" {
		t.Errorf("expected badge tooltip 'Twitch: Live (live)', got %s", mw.twitchStatusDot.Tooltip())
	}

	// 5. Test clicking platform badge routes to Settings -> platform sub-tab
	test.Tap(mw.twitchStatusDot)
	if mw.currentTab != TabIndexSettings {
		t.Errorf("expected currentTab to be Settings (%d), got %d", TabIndexSettings, mw.currentTab)
	}
	if sel := mw.settingsTab.subTabs.Selected(); sel == nil || sel.Text != "Twitch" {
		t.Errorf("expected selected Settings sub-tab to be 'Twitch', got %+v", sel)
	}
}

func TestMainWindowGeometryPersistence(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	// 1. Default config opens at 1200x820
	defCfg := config.DefaultConfig()
	defCfg.WindowWidth = 0
	defCfg.WindowHeight = 0
	defSess := app.NewSession(defCfg, secrets.NewMemoryStore(), config.NewMemoryStore(defCfg))
	defer func() { _ = defSess.Close() }()

	mwDef := NewMainWindow(appObj, defSess)
	gotDef := mwDef.Window.Canvas().Size()
	if gotDef.Width != float32(config.DefaultWindowWidth) || gotDef.Height != float32(config.DefaultWindowHeight) {
		t.Fatalf("expected default canvas size %dx%d, got %vx%v", config.DefaultWindowWidth, config.DefaultWindowHeight, gotDef.Width, gotDef.Height)
	}
	if mwDef.hotkeyMgr != nil {
		mwDef.hotkeyMgr.Close()
	}
	mwDef.Window.Close()

	// 2. Saved config restores custom size and persists resized dimensions on close/save
	cfg := config.DefaultConfig()
	cfg.WindowWidth = 1360
	cfg.WindowHeight = 880
	memStore := config.NewMemoryStore(cfg)
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), memStore)
	defer func() { _ = sess.Close() }()

	mw := NewMainWindow(appObj, sess)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
		mw.Window.Close()
	}()

	got := mw.Window.Canvas().Size()
	if got.Width != 1360 || got.Height != 880 {
		t.Fatalf("expected restored canvas size 1360x880, got %vx%v", got.Width, got.Height)
	}

	mw.Window.Resize(fyne.NewSize(1480, 920))
	mw.persistWindowGeometry()

	savedCfg, err := memStore.Load()
	if err != nil {
		t.Fatalf("memStore.Load: %v", err)
	}
	if savedCfg.WindowWidth != 1480 || savedCfg.WindowHeight != 920 {
		t.Fatalf("expected persisted window size 1480x920, got %dx%d", savedCfg.WindowWidth, savedCfg.WindowHeight)
	}
}

func TestMainWindowServiceVisibilityToggleWhileRunningRace(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()
	_ = session.Start()

	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
		mw.Window.Close()
	}()
	mw.EnsureSettingsBuilt()

	for range 3 {
		mw.settingsTab.youtubeCheck.SetChecked(false)
		mw.settingsTab.tiktokCheck.SetChecked(false)
		mw.settingsTab.kickCheck.SetChecked(false)
		mw.settingsTab.youtubeCheck.SetChecked(true)
		mw.settingsTab.tiktokCheck.SetChecked(true)
		mw.settingsTab.kickCheck.SetChecked(true)
	}
}

func TestMainWindowPlatformStatusUpdateAndTapRace(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()
	_ = session.Start()

	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
		mw.Window.Close()
	}()

	c := session.Config()
	for _, tc := range []struct {
		platform string
		badge    *platformConnectionBadge
	}{
		{platform: "twitch", badge: mw.twitchStatusDot},
		{platform: "youtube", badge: mw.youtubeStatusDot},
		{platform: "tiktok", badge: mw.tiktokStatusDot},
		{platform: "kick", badge: mw.kickStatusDot},
	} {
		pCfg := c.Platforms[tc.platform]
		pCfg.Enabled = true
		pCfg.AccountName = ""
		c.Platforms[tc.platform] = pCfg
		_ = session.ReloadConfig(c)

		mw.updatePlatformBadge(tc.platform, "connected", "live")
		// Serialize Tapped with concurrent PlatformStatusEvent drains on the UI bus
		// (and avoid test.Tap's unlocked WalkVisibleObjectTree).
		mw.Bus().RunUI(func() {
			tc.badge.Tapped(&fyne.PointEvent{})
		})

		pCfg.Enabled = false
		pCfg.AccountName = ""
		c.Platforms[tc.platform] = pCfg
		_ = session.ReloadConfig(c)

		mw.updatePlatformBadge(tc.platform, "disconnected", "reset")
		mw.Bus().RunUI(func() {
			tc.badge.Tapped(&fyne.PointEvent{})
		})
	}
}

type blockingClosePlayer struct {
	closeCalled atomic.Bool
	unblock     chan struct{}
	closeDone   chan struct{}
}

func (p *blockingClosePlayer) Play([]float32, int) error { return nil }
func (p *blockingClosePlayer) PlayWithOptions([]float32, int, audio.PlayOptions) error {
	return nil
}
func (p *blockingClosePlayer) Pause()                       {}
func (p *blockingClosePlayer) Resume()                      {}
func (p *blockingClosePlayer) ResumeFromSentenceStart()     {}
func (p *blockingClosePlayer) RewindSentence()              {}
func (p *blockingClosePlayer) IsPaused() bool               { return false }
func (p *blockingClosePlayer) MarkSentenceBoundary()        {}
func (p *blockingClosePlayer) Stop()                        {}
func (p *blockingClosePlayer) PanicStop()                   {}
func (p *blockingClosePlayer) ResetPanic()                  {}
func (p *blockingClosePlayer) SwitchDevice(string) error    { return nil }
func (p *blockingClosePlayer) SetVolume(float32)            {}
func (p *blockingClosePlayer) Volume() float32              { return 1.0 }
func (p *blockingClosePlayer) IsPlaying() bool              { return false }
func (p *blockingClosePlayer) SetFallbackListener(func(string)) {}
func (p *blockingClosePlayer) Close() error {
	p.closeCalled.Store(true)
	<-p.unblock
	close(p.closeDone)
	return nil
}

func TestMainWindowCloseTimeoutDoesNotDeadlockOnClosed(t *testing.T) {
	prevTimeout := mainWindowCloseTimeout
	mainWindowCloseTimeout = 50 * time.Millisecond
	defer func() {
		mainWindowCloseTimeout = prevTimeout
	}()

	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	player := &blockingClosePlayer{
		unblock:   make(chan struct{}),
		closeDone: make(chan struct{}),
	}
	defer func() {
		close(player.unblock)
		<-player.closeDone
	}()
	session.SetPlayer(player)
	_ = session.Start()

	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
	}()

	start := time.Now()
	mw.closeIntercept()
	callElapsed := time.Since(start)
	if callElapsed > 500*time.Millisecond {
		t.Fatalf("expected closeIntercept to return without blocking GLFW thread, took %v", callElapsed)
	}

	select {
	case <-mw.closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("MainWindow closeIntercept deadlocked when subsystem cleanup timed out")
	}

	elapsed := time.Since(start)
	if !player.closeCalled.Load() {
		t.Error("expected blockingClosePlayer.Close() to be invoked by SetCloseIntercept")
	}
	if elapsed < 40*time.Millisecond {
		t.Errorf("expected SetCloseIntercept timeout path (>=40ms) to run, elapsed=%v", elapsed)
	}
}

func TestMainWindowQuitWatchdogForcesExitOnHungEventLoop(t *testing.T) {
	prevCloseTimeout := mainWindowCloseTimeout
	prevWatchdogTimeout := mainWindowQuitWatchdogTimeout
	prevForceExit := mainWindowForceExit
	prevEnableTest := mainWindowEnableQuitWatchdog
	mainWindowCloseTimeout = 50 * time.Millisecond
	mainWindowQuitWatchdogTimeout = 40 * time.Millisecond
	mainWindowEnableQuitWatchdog = true

	exitCh := make(chan int, 1)
	mainWindowForceExit = func(code int) {
		select {
		case exitCh <- code:
		default:
		}
	}
	defer func() {
		mainWindowCloseTimeout = prevCloseTimeout
		mainWindowQuitWatchdogTimeout = prevWatchdogTimeout
		mainWindowForceExit = prevForceExit
		mainWindowEnableQuitWatchdog = prevEnableTest
	}()

	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
	}()

	// Do NOT call NotifyAppLoopExited(); watchdog should trigger force exit.
	mw.closeIntercept()

	select {
	case <-mw.closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("closeDone did not signal")
	}

	select {
	case code := <-exitCh:
		if code != 0 {
			t.Errorf("expected force exit code 0, got %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected post-Quit watchdog to invoke force exit when app loop did not exit")
	}
}

func TestMainWindowPermissionNotifications(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	appObj.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	store := secrets.NewMemoryStore()
	session := app.NewSession(cfg, store, config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
	}()

	if mw.reauthBtn == nil {
		t.Fatal("expected non-nil reauthBtn")
	}
	if mw.reauthBtn.Visible() {
		t.Fatal("expected reauthBtn hidden when no OAuth tokens exist")
	}

	// Simulate an existing Twitch login missing newer bot action scopes.
	if err := session.TwitchOAuth().SaveTokens(&twitch.TokenResponse{
		AccessToken: "old-twitch-tok",
		Scope:       []string{"user:read:chat"},
		ExpiresIn:   3600,
	}); err != nil {
		t.Fatalf("SaveTokens failed: %v", err)
	}
	fyne.DoAndWait(func() {
		mw.refreshPermissionBadge()
	})
	if len(session.PendingPlatformPermissionUpdates()) == 0 {
		t.Fatal("expected pending Twitch permission update notice")
	}
	if !mw.reauthBtn.Visible() {
		t.Fatal("expected reauthBtn visible when Twitch token lacks scopes")
	}

	// Granting full default scopes hides the header notification button.
	if err := session.TwitchOAuth().SaveTokens(&twitch.TokenResponse{
		AccessToken: "new-twitch-tok",
		Scope:       twitch.DefaultTwitchScopes,
		ExpiresIn:   3600,
	}); err != nil {
		t.Fatalf("SaveTokens failed: %v", err)
	}
	fyne.DoAndWait(func() {
		mw.refreshPermissionBadge()
	})
	if mw.reauthBtn.Visible() {
		t.Fatal("expected reauthBtn hidden once Twitch token has all scopes")
	}

	// Missing Kick scopes trigger the notification until upgraded.
	if err := session.KickOAuth().SaveToken(&kick.TokenData{
		AccessToken: "old-kick-tok",
		Scope:       "user:read channel:read chat:write",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("Kick SaveToken failed: %v", err)
	}
	fyne.DoAndWait(func() {
		mw.refreshPermissionBadge()
	})
	if !mw.reauthBtn.Visible() {
		t.Fatal("expected reauthBtn visible when Kick token lacks channel:write / channel:rewards:write")
	}

	// Opening the permissions dialog and hiding on full scope grant works cleanly.
	fyne.DoAndWait(func() {
		mw.openPlatformPermissionsDialog()
		overlays := mw.Window.Canvas().Overlays().List()
		if len(overlays) == 0 {
			t.Error("expected permissions review dialog overlay to open")
		}
		for _, ov := range overlays {
			ov.Hide()
		}
	})

	if err := session.KickOAuth().SaveToken(&kick.TokenData{
		AccessToken: "new-kick-tok",
		Scope:       "user:read channel:read channel:write channel:rewards:write chat:write ads:write events:subscribe",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("Kick SaveToken failed: %v", err)
	}
	fyne.DoAndWait(func() {
		mw.refreshPermissionBadge()
	})
	if mw.reauthBtn.Visible() {
		t.Fatal("expected reauthBtn hidden once Kick token has all scopes")
	}

	// Secondary Twitch Bot account missing BotAccountTwitchScopes triggers notification until upgraded.
	if err := session.TwitchBotOAuth().SaveTokens(&twitch.TokenResponse{
		AccessToken: "old-bot-tok",
		Scope:       []string{"user:write:chat"},
		ExpiresIn:   3600,
	}); err != nil {
		t.Fatalf("TwitchBot SaveTokens failed: %v", err)
	}
	fyne.DoAndWait(func() {
		mw.refreshPermissionBadge()
	})
	if !mw.reauthBtn.Visible() {
		t.Fatal("expected reauthBtn visible when TwitchBot token lacks BotAccountTwitchScopes")
	}

	if err := session.TwitchBotOAuth().SaveTokens(&twitch.TokenResponse{
		AccessToken: "new-bot-tok",
		Scope:       twitch.BotAccountTwitchScopes,
		ExpiresIn:   3600,
	}); err != nil {
		t.Fatalf("TwitchBot SaveTokens failed: %v", err)
	}
	fyne.DoAndWait(func() {
		mw.refreshPermissionBadge()
	})
	if mw.reauthBtn.Visible() {
		t.Fatal("expected reauthBtn hidden once TwitchBot token has BotAccountTwitchScopes")
	}
}

func TestApplyPostShowWindowState_ForegroundOrder(t *testing.T) {
	prevMax := maximizeWindowFunc
	prevFG := bringWindowToForegroundFunc
	t.Cleanup(func() {
		maximizeWindowFunc = prevMax
		bringWindowToForegroundFunc = prevFG
	})

	var calls []string
	var maxWin, fgWin fyne.Window
	maximizeWindowFunc = func(w fyne.Window) {
		calls = append(calls, "maximize")
		maxWin = w
	}
	bringWindowToForegroundFunc = func(w fyne.Window) {
		calls = append(calls, "foreground")
		fgWin = w
	}

	w := test.NewWindow(nil)
	defer w.Close()

	// Normal (non-maximized) launch should skip maximize and still bring to foreground.
	mwNormal := &MainWindow{Window: w, initialMaximized: false}
	mwNormal.ApplyPostShowWindowState()
	if !slices.Equal(calls, []string{"foreground"}) {
		t.Fatalf("normal launch calls = %v, want [foreground]", calls)
	}
	if maxWin != nil || fgWin != w {
		t.Fatalf("unexpected window args for normal launch: maxWin=%v fgWin=%v", maxWin, fgWin)
	}

	// Maximized launch should maximize first, then promote to foreground.
	calls = nil
	maxWin = nil
	fgWin = nil
	mwMax := &MainWindow{Window: w, initialMaximized: true}
	mwMax.ApplyPostShowWindowState()
	if !slices.Equal(calls, []string{"maximize", "foreground"}) {
		t.Fatalf("maximized launch calls = %v, want [maximize foreground]", calls)
	}
	if maxWin != w || fgWin != w {
		t.Fatalf("unexpected window args for maximized launch: maxWin=%v fgWin=%v", maxWin, fgWin)
	}

	// Nil receiver/window must be safe no-ops.
	calls = nil
	(*MainWindow)(nil).ApplyPostShowWindowState()
	(&MainWindow{}).ApplyPostShowWindowState()
	if len(calls) != 0 {
		t.Fatalf("expected nil receiver/window to be no-ops, got %v", calls)
	}
}

func TestMainWindowRemoteStatusPill(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	mw := NewMainWindow(appObj, session)
	defer func() {
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
		mw.Window.Close()
	}()

	// 1. Disabled -> pill hidden.
	mw.refreshRemoteStatusPill()
	if mw.remotePillBox.Visible() {
		t.Fatal("expected remote status pill hidden when remote offload is disabled")
	}

	// 2. Enable Remote Config -> offline fallback shows Amber pill with "Local Fallback".
	_ = session.UpdateConfig(func(c *config.Config) {
		c.Remote.Enabled = true
		c.Remote.EndpointURL = "http://192.168.86.125:8770"
		c.Remote.FallbackToLocal = true
	})
	mw.syncRemoteStatusPill(false, remote.InfoResponse{}, "dial tcp: timeout")
	if !mw.remotePillBox.Visible() {
		t.Fatal("expected remote status pill visible when remote is enabled")
	}
	wantAmber := DefaultSVGRasterCache().Get(resStatusDotAmber, fyne.NewSize(12, 12), canvasScaleForObject(mw.remotePillDot), mw.remotePillDot)
	wantGreen := DefaultSVGRasterCache().Get(resStatusDotGreen, fyne.NewSize(12, 12), canvasScaleForObject(mw.remotePillDot), mw.remotePillDot)

	if mw.remotePillDotRes != resStatusDotAmber || mw.remotePillDot.Resource() != resStatusDotAmber || mw.remotePillDot.BoundImage() != wantAmber || !strings.Contains(mw.remotePillBtn.Text, "Local Fallback") {
		t.Fatalf("expected Amber Local Fallback pill with bound amber raster, got text=%q", mw.remotePillBtn.Text)
	}

	// 3. Downloading model -> Amber pill showing progress %.
	mw.syncRemoteStatusPill(true, remote.InfoResponse{
		State: remote.StateLoading,
		Models: map[string]remote.ModelState{
			"tts:kokoro": {Kind: remote.ModelKindTTS, ID: "kokoro", DisplayName: "Kokoro-82M", Status: remote.ModelStatusDownloading, ProgressPct: 62},
		},
	}, "")
	if mw.remotePillDotRes != resStatusDotAmber || mw.remotePillDot.Resource() != resStatusDotAmber || mw.remotePillDot.BoundImage() != wantAmber || !strings.Contains(mw.remotePillBtn.Text, "Downloading Kokoro-82M (62%)") {
		t.Fatalf("expected Downloading Kokoro-82M (62%%) with bound amber raster, got %q", mw.remotePillBtn.Text)
	}

	// 4. Connected Ready with RTX 2070 SUPER -> Green pill with GPU name + VRAM.
	mw.syncRemoteStatusPill(true, remote.InfoResponse{
		State: remote.StateReady,
		GPU:   &remote.GPUInfo{Name: "NVIDIA GeForce RTX 2070 SUPER", VRAMUsedMB: 1536, VRAMTotalMB: 8192},
		Models: map[string]remote.ModelState{
			"tts:kokoro": {Kind: remote.ModelKindTTS, ID: "kokoro", DisplayName: "Kokoro-82M", Status: remote.ModelStatusReady, ProgressPct: 100},
		},
	}, "")
	if mw.remotePillDotRes != resStatusDotGreen || mw.remotePillDot.Resource() != resStatusDotGreen || mw.remotePillDot.BoundImage() != wantGreen || mw.remotePillDot.BoundImage() == wantAmber || !strings.Contains(mw.remotePillBtn.Text, "RTX 2070 SUPER") {
		t.Fatalf("expected Green RTX 2070 SUPER pill with bound green raster (not amber), got %q", mw.remotePillBtn.Text)
	}
}

func TestMainWindowLazyBuildsBotTab(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	mw := NewMainWindow(appObj, sess)
	defer mw.Window.Close()

	if mw.botTab == nil {
		t.Fatal("expected botTab controller to be initialized")
	}
	if mw.botObj != nil {
		t.Fatal("expected botObj to remain nil until TabIndexBot is selected")
	}

	mw.SelectTab(TabIndexBot)
	if mw.botObj == nil {
		t.Fatal("expected SelectTab(TabIndexBot) to lazily build botObj")
	}
	if !mw.botObj.Visible() {
		t.Fatal("expected lazily built botObj to be visible after SelectTab(TabIndexBot)")
	}
}

func TestMainWindowLazyMountsNonDashboardTabsAndTrayPausesActiveTab(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	mw := NewMainWindow(appObj, sess)
	defer mw.Window.Close()

	// Only Dashboard should be constructed on startup.
	if mw.dashboardObj == nil {
		t.Fatal("expected Dashboard to be eagerly built on startup")
	}
	if mw.viewersObj != nil || mw.chatLogsObj != nil || mw.settingsObj != nil || mw.botObj != nil {
		t.Fatalf("expected non-Dashboard tabs to remain unbuilt at startup (viewers=%v logs=%v settings=%v bot=%v)",
			mw.viewersObj != nil, mw.chatLogsObj != nil, mw.settingsObj != nil, mw.botObj != nil)
	}

	// Hide to tray pauses active Dashboard tab; ShowAndFocus resumes it.
	mw.hideToTray()
	if mw.dashboardTab.tabActive {
		t.Fatal("expected Dashboard tabActive=false while hidden in tray")
	}
	mw.ShowAndFocus()
	if !mw.dashboardTab.tabActive {
		t.Fatal("expected Dashboard tabActive=true after restoring from tray")
	}

	// First visit mounts each remaining tab lazily.
	mw.SelectTab(TabIndexViewers)
	if mw.viewersObj == nil || !mw.tabDeck.Slot(tabIDViewers).IsBuilt() {
		t.Fatal("expected SelectTab(TabIndexViewers) to lazily build Viewers tab")
	}
	if mw.dashboardTab.tabActive {
		t.Fatal("expected Dashboard OnHide to clear tabActive when switching away")
	}

	mw.SelectTab(TabIndexLogs)
	if mw.chatLogsObj == nil || !mw.tabDeck.Slot(tabIDLogs).IsBuilt() {
		t.Fatal("expected SelectTab(TabIndexLogs) to lazily build Logs tab")
	}

	mw.SelectTab(TabIndexSettings)
	if mw.settingsObj == nil || !mw.tabDeck.Slot(tabIDSettings).IsBuilt() {
		t.Fatal("expected SelectTab(TabIndexSettings) to lazily build Settings tab")
	}
}
