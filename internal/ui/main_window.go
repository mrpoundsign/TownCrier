package ui

import (
	"context"
	"fmt"
	"image/color"
	"log"
	"math"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/appinstaller/pkg/updater"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/logging"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

// Tab index constants for the top-level main window views.
const (
	TabIndexDashboard = 0
	TabIndexViewers   = 1
	TabIndexLogs      = 2
	TabIndexSettings  = 3
	TabIndexBot       = 4
)

const (
	tabIDDashboard = "dashboard"
	tabIDViewers   = "viewers"
	tabIDLogs      = "logs"
	tabIDSettings  = "settings"
	tabIDBot       = "bot"
)

var (
	mainWindowCloseTimeout              = 3 * time.Second
	mainWindowQuitWatchdogTimeout       = 4 * time.Second
	mainWindowForceExit                 = func(code int) { os.Exit(code) }
	mainWindowEnableQuitWatchdog        = true
	mainWindowStartupSchemaCheckEnabled = true
	mainWindowStartupUpdateCheckEnabled = true
	mainWindowPersistGeometryOnResize   = true
	appLoopExited                       atomic.Bool
	maximizeWindowFunc                  = maximizeWindow
	bringWindowToForegroundFunc         = bringWindowToForeground
)

// NotifyAppLoopExited records that the main GUI event loop (fyne.App.Run) has terminated.
func NotifyAppLoopExited() {
	appLoopExited.Store(true)
}

// Internal MainWindow UIBus events.
type mwPromptResp struct {
	val string
	ok  bool
}

type mwPromptInputEvent struct {
	title      string
	prompt     string
	defaultVal string
	reply      chan mwPromptResp
}

func (mwPromptInputEvent) uiEvent() {}

type mwUpdateAvailableEvent struct {
	rel *updater.ReleaseInfo
}

func (mwUpdateAvailableEvent) uiEvent() {}

type mwPermissionsChangedEvent struct {
	resetDismiss bool
}

func (mwPermissionsChangedEvent) uiEvent()            {}
func (mwPermissionsChangedEvent) CoalesceKey() string { return "mw.permissions" }

type mwHotkeyPanicEvent struct{}

func (mwHotkeyPanicEvent) uiEvent() {}

type mwHotkeyCycleModeEvent struct{}

func (mwHotkeyCycleModeEvent) uiEvent() {}

type mwPersistGeometryEvent struct{}

func (mwPersistGeometryEvent) uiEvent()            {}
func (mwPersistGeometryEvent) CoalesceKey() string { return "mw.persist_geometry" }

type mwShowAndFocusEvent struct{}

func (mwShowAndFocusEvent) uiEvent()            {}
func (mwShowAndFocusEvent) CoalesceKey() string { return "mw.show_and_focus" }

type mwTTSFlagEvent struct {
	enabled bool
}

func (mwTTSFlagEvent) uiEvent()            {}
func (mwTTSFlagEvent) CoalesceKey() string { return "mw.tts_flag" }

type mwLoggingFlagEvent struct {
	enabled bool
}

func (mwLoggingFlagEvent) uiEvent()            {}
func (mwLoggingFlagEvent) CoalesceKey() string { return "mw.logging_flag" }

type mwBotFlagEvent struct {
	enabled bool
}

func (mwBotFlagEvent) uiEvent()            {}
func (mwBotFlagEvent) CoalesceKey() string { return "mw.bot_flag" }

type mwRefreshRemotePillEvent struct{}

func (mwRefreshRemotePillEvent) uiEvent()            {}
func (mwRefreshRemotePillEvent) CoalesceKey() string { return "mw.refresh_remote_pill" }

// MainWindow coordinates the primary Fyne desktop window, tabs, header bar, and global panic hotkeys.
// All mutable UI state is owned exclusively by the Fyne UI thread via UIBus (zero view mutexes).
type MainWindow struct {
	fyneApp fyne.App
	Window  fyne.Window
	Session *app.Session

	bus      *UIBus
	tasks    *TaskRunner
	tabDeck  *TabDeck
	unsubBus func()

	headerBar        *fyne.Container
	navButtons       *fyne.Container
	leftSide         *fyne.Container
	contentContainer *fyne.Container
	statusBar        *fyne.Container
	statusLabel      *widget.Label

	currentTab   int
	dashboardBtn *widget.Button
	botBtn       *widget.Button
	viewersBtn   *widget.Button
	logsBtn      *widget.Button
	settingsBtn  *widget.Button

	pluginNavBox       *fyne.Container
	pluginNavKeys      []string
	pluginImageCache   *PluginImageCache
	pluginTabs         map[string]*mountedPluginMainTab
	pluginTabsOrder    []string
	activePluginViewID string
	pluginStatusUnsub  func()
	remoteStatusUnsub  func()

	dashboardObj fyne.CanvasObject
	botObj       fyne.CanvasObject
	viewersObj   fyne.CanvasObject
	chatLogsObj  fyne.CanvasObject
	settingsObj  fyne.CanvasObject

	dashboardTab *DashboardView
	botTab       *BotTabView
	twitchTab    *TwitchTabView
	youtubeTab   *YouTubeTabView
	tiktokTab    *TikTokTabView
	kickTab      *KickTabView
	viewersTab   *ViewersTabView
	chatLogsTab  *LogsView
	settingsTab  *SettingsView

	twitchStatusDot  *platformConnectionBadge
	youtubeStatusDot *platformConnectionBadge
	tiktokStatusDot  *platformConnectionBadge
	kickStatusDot    *platformConnectionBadge
	platformStatuses map[string]platformStatusState
	closeIntercept   func()
	performQuit      func()
	closeDone        chan struct{}
	trayRegistered   bool
	trayAvailable    func() bool
	trayMenu         *fyne.Menu
	trayPanicItem    *fyne.MenuItem
	hiddenInTray     atomic.Bool

	tooltipLayer        *fyne.Container
	tooltipBubble       *fyne.Container
	tooltipText         *canvas.Text
	volumeSlider        *widget.Slider
	volLabel            *widget.Label
	syncingVolumeSlider bool
	pendingVolumeBits   atomic.Uint32
	volumeSavePending   atomic.Bool
	volumeSaveSeq       atomic.Uint64
	volContainer        *fyne.Container
	micMuteBtn          *widget.Button
	updateBtn           *widget.Button
	pluginTrustBtn      *widget.Button
	reauthBtn           *widget.Button
	reauthDismissed     bool
	pendingRelease      *updater.ReleaseInfo
	remotePillBox       *fyne.Container
	remotePillDot       *cachedSVGImage
	remotePillDotRes    fyne.Resource
	remotePillBtn       *widget.Button
	panicBtn            *widget.Button
	hotkeyMgr           *GlobalHotkeyManager
	activeShortcut      *desktop.CustomShortcut
	modeHotkeyMgr       *GlobalHotkeyManager
	activeModeShortcut  *desktop.CustomShortcut

	lastNormalW            int
	lastNormalH            int
	initialMaximized       bool
	appliedInitialMaximize bool
	geomSaveSeq            atomic.Uint64
	geomWriteMu            sync.Mutex // serializes SaveWindowGeometry disk writes against final hide/quit save
}

// NewMainWindow creates and initializes the complete desktop application window.
func NewMainWindow(fyneApp fyne.App, session *app.Session) *MainWindow {
	// Apply Obsidian Slate theme
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	w := fyneApp.NewWindow(MainWindowTitle)

	cfg := session.ConfigSnapshot()
	winW, winH := config.NormalizeWindowSize(cfg.WindowWidth, cfg.WindowHeight)

	appLoopExited.Store(false)

	bus := NewUIBus()
	tasks := NewTaskRunner(context.Background(), bus)
	deck := NewTabDeck()

	mw := &MainWindow{
		fyneApp:          fyneApp,
		Window:           w,
		Session:          session,
		bus:              bus,
		tasks:            tasks,
		tabDeck:          deck,
		platformStatuses: make(map[string]platformStatusState),
		closeDone:        make(chan struct{}),
		lastNormalW:      winW,
		lastNormalH:      winH,
		initialMaximized: cfg.WindowMaximized,
	}

	mw.unsubBus = bus.SubscribeAll(mw.handleBusEvent)

	if session != nil && fyneApp != nil {
		session.SetNotificationHandler(func(title, body string) {
			fyneApp.SendNotification(fyne.NewNotification(title, body))
		})
		session.SetPromptInputHandler(func(ctx context.Context, title, prompt, defaultVal string) (string, bool) {
			ch := make(chan mwPromptResp, 1)
			mw.bus.Emit(mwPromptInputEvent{
				title:      title,
				prompt:     prompt,
				defaultVal: defaultVal,
				reply:      ch,
			})
			var taskDone <-chan struct{}
			if mw.tasks != nil {
				taskDone = mw.tasks.Context().Done()
			}
			select {
			case <-ctx.Done():
				return defaultVal, false
			case <-taskDone:
				return defaultVal, false
			case res := <-ch:
				return res.val, res.ok
			}
		})
	}

	mw.bus.RunUI(func() {
		mw.initStatusBar()
		log.Println("[MainWindow] Initializing views...")
		mw.initViews()
		log.Println("[MainWindow] Initializing header...")
		mw.initHeader()
		mw.syncServiceVisibilityLocked()
		log.Println("[MainWindow] Initializing shortcuts...")
		mw.initShortcuts()
		mw.applyTTSState(session.ConfigSnapshot().TTS.Enabled)
		mw.applyLoggingState(session.ConfigSnapshot().Logging.Enabled)
		mw.applyBotTabVisibility(session.ConfigSnapshot().Bot.Enabled)
		mw.remoteStatusUnsub = session.AddOnRemoteStatus(func(connected bool, info remote.InfoResponse, lastErr string) {
			rc := session.RemoteConfig()
			if !rc.Enabled || strings.TrimSpace(rc.EndpointURL) == "" {
				return
			}
			mw.bus.Emit(RemoteStatusEvent{
				Connected: connected,
				Info:      info,
				LastErr:   lastErr,
			})
		})
		mw.refreshRemoteStatusPillLocked()
		log.Println("[MainWindow] Setting window content...")

		mainContent := container.NewBorder(
			mw.headerBar,
			mw.statusBar,
			nil,
			nil,
			mw.contentContainer,
		)

		mw.tooltipText = canvas.NewText("", color.NRGBA{R: 248, G: 250, B: 252, A: 255})
		mw.tooltipText.TextSize = 11
		mw.tooltipBubble = container.NewStack(
			canvas.NewRectangle(color.NRGBA{R: 15, G: 23, B: 42, A: 235}),
			container.NewPadded(mw.tooltipText),
		)
		mw.tooltipBubble.Hide()
		mw.tooltipLayer = container.NewWithoutLayout(mw.tooltipBubble)

		rootContent := container.NewStack(mainContent, mw.tooltipLayer)

		w.SetContent(newResizeNotifyContainer(rootContent, mw.onMainWindowResized))
		w.Resize(fyne.NewSize(float32(winW), float32(winH)))
		w.CenterOnScreen()
	})

	var cleanupStarted atomic.Bool
	cleanup := func() {
		if !cleanupStarted.CompareAndSwap(false, true) {
			return
		}
		log.Println("[MainWindow] Close requested, shutting down subsystems...")
		if mw.tasks != nil {
			mw.tasks.Close()
		}
		if mw.hotkeyMgr != nil {
			mw.hotkeyMgr.Close()
		}
		if mw.modeHotkeyMgr != nil {
			mw.modeHotkeyMgr.Close()
		}
		_ = session.Close()
		if p := session.Player(); p != nil {
			_ = p.Close()
		}
		if e := session.Engine(); e != nil {
			_ = e.Close()
		}
	}

	var closeRequested atomic.Bool
	var closeDoneOnce sync.Once
	markCloseDone := func() {
		closeDoneOnce.Do(func() {
			close(mw.closeDone)
		})
	}

	detachSubscriptions := func() {
		if mw.pluginStatusUnsub != nil {
			mw.pluginStatusUnsub()
			mw.pluginStatusUnsub = nil
		}
		if mw.remoteStatusUnsub != nil {
			mw.remoteStatusUnsub()
			mw.remoteStatusUnsub = nil
		}
		if mw.unsubBus != nil {
			mw.unsubBus()
			mw.unsubBus = nil
		}
	}

	mw.performQuit = func() {
		if !closeRequested.CompareAndSwap(false, true) {
			return
		}
		if !mw.hiddenInTray.Load() {
			mw.persistWindowGeometry()
		}
		w.Hide()
		detachSubscriptions()
		if mw.tasks != nil {
			mw.tasks.CancelKey("audio.volume_save")
			mw.tasks.Close()
		}
		mw.flushPendingVolumeSave()
		mw.closeAllPluginTabs()
		if mw.pluginImageCache != nil {
			mw.pluginImageCache.Close()
		}
		if mw.settingsTab != nil && mw.settingsTab.pluginSubImageCache != nil {
			mw.settingsTab.pluginSubImageCache.Close()
		}
		if mw.tabDeck != nil {
			mw.tabDeck.Dispose()
		}
		if mw.bus != nil {
			mw.bus.Close()
		}

		timeout := mainWindowCloseTimeout
		watchdogTimeout := mainWindowQuitWatchdogTimeout
		forceExitFn := mainWindowForceExit
		runWatchdog := mainWindowEnableQuitWatchdog

		go func() {
			start := time.Now()
			done := make(chan struct{})
			go func() {
				cleanup()
				close(done)
			}()
			select {
			case <-done:
				log.Printf("[MainWindow] Subsystems shut down in %v; closing window and quitting Fyne...", time.Since(start).Round(time.Millisecond))
			case <-time.After(timeout):
				log.Printf("[MainWindow] Warning: subsystem shutdown timed out after %v; forcing window close", timeout)
			}

			quitUI := func() {
				defer markCloseDone()
				w.Close()
				fyneApp.Quit()
			}
			if fyne.CurrentApp() != nil {
				fyne.Do(quitUI)
			} else {
				quitUI()
			}

			if runWatchdog {
				if watchdogTimeout <= 0 {
					watchdogTimeout = 4 * time.Second
				}
				go func() {
					time.Sleep(watchdogTimeout)
					markCloseDone()
					if appLoopExited.Load() {
						return
					}
					buf := make([]byte, 256*1024)
					n := runtime.Stack(buf, true)
					log.Printf("[MainWindow] FATAL: Fyne event loop did not exit within %v after Quit(); forcing process exit.\nGoroutine dump:\n%s", watchdogTimeout, string(buf[:n]))
					logging.Close()
					if forceExitFn != nil {
						forceExitFn(0)
					}
				}()
			}
		}()
	}
	mw.closeIntercept = mw.handleCloseRequest
	w.SetCloseIntercept(mw.closeIntercept)

	w.SetOnClosed(func() {
		detachSubscriptions()
		if mw.tasks != nil {
			mw.tasks.CancelKey("audio.volume_save")
			mw.tasks.Close()
		}
		mw.flushPendingVolumeSave()
		mw.closeAllPluginTabs()
		if mw.pluginImageCache != nil {
			mw.pluginImageCache.Close()
		}
		if mw.settingsTab != nil && mw.settingsTab.pluginSubImageCache != nil {
			mw.settingsTab.pluginSubImageCache.Close()
		}
		if mw.tabDeck != nil {
			mw.tabDeck.Dispose()
		}
		if mw.bus != nil {
			mw.bus.Close()
		}
		cleanup()
	})

	mw.startStartupSchemaRegressionCheck()
	mw.startStartupUpdateCheck()

	return mw
}

// Bus returns the MainWindow's root UIBus.
func (mw *MainWindow) Bus() *UIBus {
	if mw == nil {
		return nil
	}
	return mw.bus
}

// flushPendingVolumeSave synchronously persists any debounced master volume edit
// that had not yet completed before shutdown closed the task runner.
func (mw *MainWindow) flushPendingVolumeSave() {
	if mw == nil || mw.Session == nil {
		return
	}
	if mw.volumeSavePending.Swap(false) {
		gain := math.Float32frombits(mw.pendingVolumeBits.Load())
		_ = mw.Session.PersistVolume(gain)
	}
}

// Tasks returns the MainWindow's root context-scoped TaskRunner.
func (mw *MainWindow) Tasks() *TaskRunner {
	if mw == nil {
		return nil
	}
	return mw.tasks
}

func (mw *MainWindow) handleBusEvent(ev UIEvent) {
	switch e := ev.(type) {
	case StatusTextEvent:
		if mw.statusLabel != nil && mw.statusLabel.Text != e.Text {
			mw.statusLabel.SetText(e.Text)
		}
	case QueueStateEvent:
		mw.syncPanicUI(e.Paused, e.Panicked)
	case TTSModeEvent:
		mw.applyTTSModeUI(e.Mode, e.SpeakingActive, e.UserIdle)
	case PlatformStatusEvent:
		mw.applyPlatformStatus(e.Platform, e.Status, e.Detail)
	case RemoteStatusEvent:
		mw.applyRemoteStatus(e.Connected, e.Info, e.LastErr)
	case mwRefreshRemotePillEvent:
		mw.refreshRemoteStatusPillLocked()
	case VolumeChangedEvent:
		mw.volumeSaveSeq.Add(1)
		mw.volumeSavePending.Store(false)
		if mw.tasks != nil {
			mw.tasks.CancelKey("audio.volume_save")
		}
		mw.applyVolumeSlider(e.Volume)
	case MicMuteEvent:
		mw.refreshMicMuteButton()
	case PluginStatusEvent:
		mw.syncPluginMainTabs()
	case mwPermissionsChangedEvent:
		if e.resetDismiss {
			mw.reauthDismissed = false
		}
		mw.refreshPermissionBadgeLocked()
	case mwHotkeyPanicEvent:
		mw.triggerTogglePanicLocked()
	case mwHotkeyCycleModeEvent:
		mw.triggerCycleTTSModeLocked()
	case mwPersistGeometryEvent:
		mw.persistWindowGeometryAsync()
	case mwShowAndFocusEvent:
		mw.ShowAndFocus()
	case mwTTSFlagEvent:
		mw.applyTTSState(e.enabled)
	case mwLoggingFlagEvent:
		mw.applyLoggingState(e.enabled)
	case mwBotFlagEvent:
		mw.applyBotTabVisibility(e.enabled)
	case mwUpdateAvailableEvent:
		mw.applyUpdateAvailable(e.rel)
	case mwPromptInputEvent:
		mw.showPromptInputDialog(e)
	case ConfigChangedEvent:
		if e.Domain == "overlay_layout" && mw.isSettingsBuilt() {
			mw.settingsTab.SyncFromConfig()
		}
		if mw.tabDeck != nil {
			mw.tabDeck.BroadcastEvent(e)
		}
	case NavigateEvent:
		if e.PluginViewKey != "" {
			mw.selectPluginViewLocked(e.PluginViewKey)
			return
		}
		mw.selectTabLocked(e.TabIndex)
	}
}

func (mw *MainWindow) showPromptInputDialog(e mwPromptInputEvent) {
	entry := widget.NewEntry()
	entry.SetText(e.defaultVal)
	var items []fyne.CanvasObject
	if strings.TrimSpace(e.prompt) != "" {
		lbl := widget.NewLabel(e.prompt)
		lbl.Wrapping = fyne.TextWrapWord
		items = append(items, lbl)
	}
	items = append(items, entry)
	content := container.NewVBox(items...)
	dlg := dialog.NewCustomConfirm(e.title, "OK", "Cancel", content, func(confirmed bool) {
		if confirmed {
			e.reply <- mwPromptResp{val: entry.Text, ok: true}
		} else {
			e.reply <- mwPromptResp{val: e.defaultVal, ok: false}
		}
	}, mw.Window)
	dlg.Resize(fyne.NewSize(380, 160))
	dlg.Show()
}

func (mw *MainWindow) applyVolumeSlider(newVol float32) {
	if mw.volumeSlider == nil || mw.volLabel == nil {
		return
	}
	mw.syncingVolumeSlider = true
	pct := float64(int(newVol*100 + 0.5))
	mw.volLabel.SetText(fmt.Sprintf("Vol: %d%%", int(pct)))
	mw.volumeSlider.SetValue(pct)
	mw.syncingVolumeSlider = false
}

func (mw *MainWindow) applyRemoteStatus(connected bool, info remote.InfoResponse, lastErr string) {
	if mw.Session == nil {
		return
	}
	rc := mw.Session.RemoteConfig()
	if !rc.Enabled || strings.TrimSpace(rc.EndpointURL) == "" {
		return
	}
	mw.syncRemoteStatusPill(connected, info, lastErr)
	switch {
	case !connected && rc.FallbackToLocal:
		mw.SetStatus("Remote worker offline — using installed local fallback.")
	case !connected:
		mw.SetStatus("Remote worker offline.")
	case info.State == remote.StateUpdating:
		mw.SetStatus("Remote worker is updating models...")
	case info.State == remote.StateReady:
		mw.SetStatus("Remote worker ready (" + rc.EndpointURL + ").")
	}
}

func (mw *MainWindow) applyUpdateAvailable(rel *updater.ReleaseInfo) {
	if rel == nil {
		return
	}
	mw.pendingRelease = rel
	if mw.updateBtn != nil {
		mw.updateBtn.SetText("Update v" + rel.Version)
		mw.updateBtn.Show()
	}
	if mw.headerBar != nil {
		mw.headerBar.Refresh()
	}
	mw.SetStatus("Update available: TownCrier v" + rel.Version + " — click 'Update' in the top bar.")

	if mw.Session == nil || mw.Session.IsStreamLive() {
		return
	}
	curCfg := mw.Session.ConfigSnapshot()
	if curCfg != nil && curCfg.Update.SkippedVersion == rel.Version {
		return
	}
	ShowTownCrierUpdateDialog(mw.Window, mw.Session, rel)
}

func (mw *MainWindow) startStartupSchemaRegressionCheck() {
	if !mainWindowStartupSchemaCheckEnabled || mw.Session == nil {
		return
	}
	CheckAndOfferSchemaDowngradeRestore(mw.Window, mw.Session, func(newCfg *config.Config, dbRestored bool) {
		if mw.settingsTab != nil {
			if newCfg != nil {
				mw.settingsTab.cfg = newCfg.Clone()
			}
			if mw.isSettingsBuilt() {
				mw.settingsTab.SyncFromConfig()
			}
		}
		if mw.viewersTab != nil {
			mw.viewersTab.Refresh()
		}
		if mw.isLogsBuilt() && mw.chatLogsTab != nil {
			mw.chatLogsTab.SyncFromConfig()
			mw.chatLogsTab.ApplyLogLayout()
			mw.chatLogsTab.ApplyLogStyle()
			if dbRestored {
				mw.chatLogsTab.RefreshQuery()
			}
		}
		if mw.dashboardTab != nil {
			mw.dashboardTab.ApplyChatScale()
			mw.dashboardTab.ApplyLogLayout()
			mw.dashboardTab.ApplyLogStyle()
			mw.dashboardTab.SyncLiveLogPreset()
			if dbRestored {
				mw.dashboardTab.RefreshLogs()
			}
		}
		mw.syncServiceVisibility()
	}, mw.SetStatus)
}

func (mw *MainWindow) startStartupUpdateCheck() {
	if !mainWindowStartupUpdateCheckEnabled || mw.Session == nil || mw.tasks == nil {
		return
	}
	cfg := mw.Session.ConfigSnapshot()
	if cfg == nil || !cfg.Update.CheckOnStartup {
		return
	}

	mw.tasks.Run(func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 12*time.Second)
		defer cancel()

		checker := NewTownCrierUpdater()
		rel, isNewer, err := checker.CheckLatest(ctx, AppVersion)
		if err != nil || !isNewer || rel == nil {
			return nil
		}
		return mwUpdateAvailableEvent{rel: rel}
	})
}

func (mw *MainWindow) initStatusBar() {
	mw.statusLabel = widget.NewLabelWithStyle("Ready.", fyne.TextAlignLeading, fyne.TextStyle{})
	mw.statusLabel.Truncation = fyne.TextTruncateEllipsis

	hk := mw.currentHotkeyLabel()
	mw.panicBtn = widget.NewButtonWithIcon(fmt.Sprintf("PANIC MUTE (Esc / %s)", hk), theme.MediaStopIcon(), func() {
		mw.triggerTogglePanic()
	})
	mw.panicBtn.Importance = widget.DangerImportance

	if q := mw.Session.Queue(); q != nil {
		q.SetOnStateChanged(func(paused, panicked bool) {
			mw.bus.Emit(QueueStateEvent{
				Paused:   paused,
				Panicked: panicked,
				MicGated: q.IsMicPaused(),
				Depth:    q.Depth(),
			})
		})
		q.SetOnMicGateStateChanged(func(micGated bool) {
			mw.bus.Emit(QueueStateEvent{
				Paused:   q.IsPaused(),
				Panicked: q.IsPanicked(),
				MicGated: micGated,
				Depth:    q.Depth(),
			})
		})
	}

	mw.remotePillDotRes = resStatusDotSlate
	mw.remotePillDot = newStatusDotIcon(resStatusDotSlate)
	mw.remotePillBtn = widget.NewButton("LAN: Connecting...", mw.openRemoteProcessingSettings)
	mw.remotePillBtn.Importance = widget.LowImportance
	mw.remotePillBox = container.NewHBox(
		newPaddingBox(2, 0, 2, 0, container.NewCenter(mw.remotePillDot)),
		mw.remotePillBtn,
	)
	mw.remotePillBox.Hide()

	statusDot := newStatusDotIcon(resStatusDotGreen)
	statusLeft := container.NewBorder(nil, nil, newPaddingBox(2, 0, 4, 0, container.NewCenter(statusDot)), nil, mw.statusLabel)
	rightControls := container.NewHBox(mw.remotePillBox, mw.panicBtn)
	statusRow := container.NewBorder(nil, nil, nil, rightControls, statusLeft)
	mw.statusBar = container.NewStack(
		canvas.NewRectangle(colorFooterSurface),
		container.NewVBox(
			NewDivider(0),
			container.NewPadded(statusRow),
		),
	)
}

// SetStatus updates the persistent bottom status bar across all tabs (safe from any goroutine).
func (mw *MainWindow) SetStatus(msg string) {
	if mw == nil || mw.bus == nil {
		return
	}
	mw.bus.Emit(StatusTextEvent{Text: msg})
}

func (mw *MainWindow) openRemoteProcessingSettings() {
	mw.SelectTab(TabIndexSettings)
	if mw.settingsTab != nil {
		mw.settingsTab.OpenRemoteProcessingTab()
	}
}

func (mw *MainWindow) refreshRemoteStatusPill() {
	if mw == nil {
		return
	}
	mw.bus.RunUI(mw.refreshRemoteStatusPillLocked)
}

func (mw *MainWindow) refreshRemoteStatusPillLocked() {
	if mw.remotePillBox == nil || mw.Session == nil {
		return
	}
	rc := mw.Session.RemoteConfig()
	if !rc.Enabled || strings.TrimSpace(rc.EndpointURL) == "" {
		if !mw.remotePillBox.Hidden {
			mw.remotePillBox.Hide()
		}
		return
	}
	cli := mw.Session.RemoteClient()
	if cli == nil {
		mw.syncRemoteStatusPill(false, remote.InfoResponse{}, "connecting")
		return
	}
	conn, info, lastErr := cli.Status()
	mw.syncRemoteStatusPill(conn, info, lastErr)
}

func (mw *MainWindow) syncRemoteStatusPill(connected bool, info remote.InfoResponse, lastErr string) {
	if mw.remotePillBox == nil || mw.remotePillBtn == nil || mw.Session == nil {
		return
	}
	rc := mw.Session.RemoteConfig()
	if !rc.Enabled || strings.TrimSpace(rc.EndpointURL) == "" {
		if !mw.remotePillBox.Hidden {
			mw.remotePillBox.Hide()
		}
		return
	}

	var (
		dotRes fyne.Resource
		label  string
	)

	if !connected {
		switch {
		case strings.Contains(strings.ToLower(lastErr), "unauthorized"):
			dotRes = resStatusDotRed
			label = "LAN: Auth Failed"
		case strings.EqualFold(strings.TrimSpace(lastErr), "connecting"):
			dotRes = resStatusDotAmber
			label = "LAN: Connecting..."
		case rc.FallbackToLocal:
			dotRes = resStatusDotAmber
			label = "LAN: Offline (Local Fallback)"
		default:
			dotRes = resStatusDotRed
			label = "LAN: Offline"
		}
	} else {
		dotRes, label = formatConnectedRemotePill(info)
	}

	if mw.remotePillDot != nil && dotRes != nil && mw.remotePillDotRes != dotRes {
		mw.remotePillDotRes = dotRes
		mw.remotePillDot.SetResource(dotRes)
	}
	if mw.remotePillBtn.Text != label {
		mw.remotePillBtn.SetText(label)
	}
	if mw.remotePillBox.Hidden {
		mw.remotePillBox.Show()
	}
}

func formatConnectedRemotePill(info remote.InfoResponse) (fyne.Resource, string) {
	keys := make([]string, 0, len(info.Models))
	for k := range info.Models {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var firstErr *remote.ModelState
	for _, k := range keys {
		m := info.Models[k]
		name := firstNonEmpty(m.DisplayName, m.ID)
		switch m.Status {
		case remote.ModelStatusDownloading:
			return resStatusDotAmber, fmt.Sprintf("LAN: Downloading %s (%d%%)", name, m.ProgressPct)
		case remote.ModelStatusUpdating:
			return resStatusDotAmber, fmt.Sprintf("LAN: Updating %s (%d%%)", name, m.ProgressPct)
		case remote.ModelStatusLoading, remote.ModelStatusQueued:
			return resStatusDotAmber, fmt.Sprintf("LAN: Loading %s...", name)
		case remote.ModelStatusError:
			if firstErr == nil {
				cp := m
				firstErr = &cp
			}
		}
	}
	if firstErr != nil {
		return resStatusDotRed, fmt.Sprintf("LAN: %s Error", firstNonEmpty(firstErr.DisplayName, firstErr.ID))
	}
	if info.State == remote.StateUpdating {
		return resStatusDotAmber, "LAN: Updating models..."
	}
	if info.State == remote.StateLoading {
		return resStatusDotAmber, "LAN: Loading models..."
	}
	if info.GPU != nil && strings.TrimSpace(info.GPU.Name) != "" {
		shortGPU := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(info.GPU.Name), "NVIDIA GeForce "))
		if info.GPU.VRAMTotalMB > 0 {
			return resStatusDotGreen, fmt.Sprintf(
				"LAN: %s (%.1f/%.1f GB)",
				shortGPU,
				float64(info.GPU.VRAMUsedMB)/1024.0,
				float64(info.GPU.VRAMTotalMB)/1024.0,
			)
		}
		return resStatusDotGreen, "LAN: " + shortGPU
	}
	return resStatusDotGreen, "LAN: Ready"
}

func (mw *MainWindow) showTooltipForObject(obj fyne.CanvasObject, tip string, hovered bool) {
	if !hovered || tip == "" {
		if mw.tooltipBubble != nil {
			mw.tooltipBubble.Hide()
		}
		return
	}

	if mw.statusLabel != nil {
		mw.statusLabel.SetText(tip)
	}

	if mw.tooltipBubble == nil || mw.tooltipText == nil || mw.tooltipLayer == nil {
		return
	}

	mw.tooltipText.Text = tip
	mw.tooltipText.Refresh()
	bubbleSize := mw.tooltipBubble.MinSize()
	mw.tooltipBubble.Resize(bubbleSize)

	appInstance := fyne.CurrentApp()
	if appInstance == nil || appInstance.Driver() == nil {
		return
	}
	objPos := appInstance.Driver().AbsolutePositionForObject(obj)
	layerPos := appInstance.Driver().AbsolutePositionForObject(mw.tooltipLayer)
	rel := objPos.Subtract(layerPos)

	x := rel.X + (obj.Size().Width-bubbleSize.Width)/2
	layerSize := mw.tooltipLayer.Size()
	if layerSize.Width > 0 && x+bubbleSize.Width > layerSize.Width-8 {
		x = layerSize.Width - bubbleSize.Width - 8
	}
	if x < 8 {
		x = 8
	}
	y := rel.Y + obj.Size().Height + 4
	if layerSize.Height > 0 && y+bubbleSize.Height > layerSize.Height-8 {
		y = rel.Y - bubbleSize.Height - 4
	}

	mw.tooltipBubble.Move(fyne.NewPos(x, y))
	mw.tooltipBubble.Show()
	mw.tooltipBubble.Refresh()
}

func (mw *MainWindow) currentHotkeyLabel() string {
	hk := mw.Session.ConfigSnapshot().Safety.PanicHotkey
	if hk == "" {
		return "Ctrl+Shift+M"
	}
	return hk
}

func (mw *MainWindow) currentModeToggleHotkeyLabel() string {
	hk := mw.Session.ConfigSnapshot().Safety.ModeToggleHotkey
	if hk == "" {
		return config.DefaultModeToggleHotkey
	}
	return hk
}

func (mw *MainWindow) initViews() {
	cfg := mw.Session.ConfigSnapshot()
	player := mw.Session.Player()
	engine := mw.Session.Engine()

	mw.dashboardTab = NewDashboardViewWithBus(mw.Window, mw.Session, mw.bus)
	mw.dashboardTab.SetStatusHandler(mw.SetStatus)

	mw.twitchTab = NewTwitchTabView(mw.Window, mw.Session)
	mw.twitchTab.SetBus(mw.bus)
	mw.twitchTab.managedStatusByBus = true
	mw.twitchTab.SetStatusHandler(func(msg string) {
		mw.SetStatus(msg)
		mw.updatePlatformBadge("twitch", "", "")
		if mw.isSettingsBuilt() && mw.settingsTab != nil {
			mw.settingsTab.RefreshGeneralSummary()
		}
	})
	mw.youtubeTab = NewYouTubeTabView(mw.Window, mw.Session)
	mw.youtubeTab.SetBus(mw.bus)
	mw.youtubeTab.managedStatusByBus = true
	mw.youtubeTab.SetStatusHandler(func(msg string) {
		mw.SetStatus(msg)
		mw.updatePlatformBadge("youtube", "", "")
		if mw.isSettingsBuilt() && mw.settingsTab != nil {
			mw.settingsTab.RefreshGeneralSummary()
		}
	})
	mw.tiktokTab = NewTikTokTabView(mw.Window, mw.Session)
	mw.tiktokTab.SetBus(mw.bus)
	mw.tiktokTab.managedStatusByBus = true
	mw.tiktokTab.SetStatusHandler(func(msg string) {
		mw.SetStatus(msg)
		mw.updatePlatformBadge("tiktok", "", "")
		if mw.isSettingsBuilt() && mw.settingsTab != nil {
			mw.settingsTab.RefreshGeneralSummary()
		}
	})
	mw.kickTab = NewKickTabView(mw.Window, mw.Session)
	mw.kickTab.SetBus(mw.bus)
	mw.kickTab.managedStatusByBus = true
	mw.kickTab.SetStatusHandler(func(msg string) {
		mw.SetStatus(msg)
		mw.updatePlatformBadge("kick", "", "")
		if mw.isSettingsBuilt() && mw.settingsTab != nil {
			mw.settingsTab.RefreshGeneralSummary()
		}
	})

	mw.viewersTab = NewViewersTabView(mw.Window, mw.Session)
	mw.viewersTab.SetBus(mw.bus)
	mw.viewersTab.SetStatusHandler(mw.SetStatus)

	sharedAvatarCache := NewAvatarCacheWithStore(mw.Session.AvatarStore())
	if mw.dashboardTab != nil && mw.dashboardTab.logView != nil {
		mw.dashboardTab.logView.SetAvatarCache(sharedAvatarCache)
	}

	mw.chatLogsTab = NewLogsViewWithBus(mw.Window, mw.Session, mw.bus)
	mw.chatLogsTab.SetAvatarCache(sharedAvatarCache)
	mw.chatLogsTab.SetTabActive(false)
	mw.chatLogsTab.SetStatusHandler(mw.SetStatus)
	mw.chatLogsTab.SetOnAssignVoice(func(_, _ string) {
		mw.bus.Emit(ConfigChangedEvent{Domain: "viewers"})
	})
	mw.dashboardTab.SetOnAssignVoice(func(_, _ string) {
		mw.bus.Emit(ConfigChangedEvent{Domain: "viewers"})
	})

	mw.settingsTab = NewSettingsViewWithBus(mw.Window, cfg, player, engine, mw.bus)
	mw.settingsTab.OnHide()
	mw.settingsTab.SetSession(mw.Session)
	mw.settingsTab.SetAvatarCache(sharedAvatarCache)
	mw.settingsTab.SetOnPlatformTabBuilt(func(plat string) {
		st, ok := mw.platformStatuses[plat]
		if !ok || (st.status == "" && st.detail == "") {
			return
		}
		switch plat {
		case "twitch":
			if mw.twitchTab != nil {
				mw.twitchTab.UpdateStatus(st.status, st.detail)
			}
		case "youtube":
			if mw.youtubeTab != nil {
				mw.youtubeTab.UpdateStatus(st.status, st.detail)
			}
		case "tiktok":
			if mw.tiktokTab != nil {
				mw.tiktokTab.UpdateStatus(st.status, st.detail)
			}
		case "kick":
			if mw.kickTab != nil {
				mw.kickTab.UpdateStatus(st.status, st.detail)
			}
		}
	})
	mw.settingsTab.SetStatusHandler(mw.SetStatus)
	mw.settingsTab.SetTooltipShower(mw.showTooltipForObject)
	mw.settingsTab.SetOnAssignVoice(func(_, _ string) {
		mw.bus.Emit(ConfigChangedEvent{Domain: "viewers"})
	})
	mw.settingsTab.SetHotkeyChangedHandler(func(hotkey string) error {
		return mw.ApplyPanicHotkey(hotkey)
	})
	mw.settingsTab.SetModeToggleHotkeyChangedHandler(func(hotkey string) error {
		return mw.ApplyModeToggleHotkey(hotkey)
	})
	mw.settingsTab.SetTTSOutputModeChangedHandler(func(mode string) {
		mw.syncTTSModeUI(mode, mw.Session.IsTTSSpeakingActive(), mw.Session.IsUserIdle())
	})
	mw.dashboardTab.SetOnTTSModeChanged(func(mode string) {
		mw.syncTTSModeUI(mode, mw.Session.IsTTSSpeakingActive(), mw.Session.IsUserIdle())
	})
	mw.Session.SetOnTTSModeStateChanged(func(mode string, speakingActive bool, userIdle bool) {
		mw.syncTTSModeUI(mode, speakingActive, userIdle)
	})
	mw.Session.SetOnOverlayLayoutChanged(func() {
		mw.bus.Emit(ConfigChangedEvent{Domain: "overlay_layout"})
	})
	mw.settingsTab.SetServicesChangedHandler(func() {
		mw.syncServiceVisibility()
	})
	mw.settingsTab.SetTTSChangedHandler(func(enabled bool) {
		mw.syncTTSState(enabled)
	})
	mw.settingsTab.SetLoggingChangedHandler(func(enabled bool) {
		mw.syncLoggingState(enabled)
	})
	mw.settingsTab.SetBotChangedHandler(func(enabled bool) {
		mw.syncBotState(enabled)
	})
	mw.settingsTab.SetVoiceDetectionChangedHandler(func(_ bool) {
		if mw.isBotTabBuilt() {
			mw.botTab.Refresh()
		}
	})
	mw.settingsTab.SetPluginOpenTabHandler(func(viewKey string) {
		mw.SelectPluginView(viewKey)
	})
	mw.settingsTab.SetChatScaleChangedHandler(func(_ int) {
		if mw.isLogsBuilt() && mw.chatLogsTab != nil {
			mw.chatLogsTab.ApplyChatScale()
		}
		if mw.dashboardTab != nil {
			mw.dashboardTab.ApplyChatScale()
		}
	})
	mw.chatLogsTab.SetOnChatScaleChanged(func(_ int) {
		if mw.dashboardTab != nil {
			mw.dashboardTab.ApplyChatScale()
		}
	})
	mw.settingsTab.SetLogLayoutChangedHandler(func() {
		if mw.isLogsBuilt() && mw.chatLogsTab != nil {
			mw.chatLogsTab.ApplyLogLayout()
		}
		if mw.dashboardTab != nil {
			mw.dashboardTab.ApplyLogLayout()
		}
	})
	mw.chatLogsTab.SetOnLogLayoutChanged(func() {
		if mw.dashboardTab != nil {
			mw.dashboardTab.ApplyLogLayout()
		}
	})
	mw.settingsTab.SetLogStyleChangedHandler(func() {
		if mw.isLogsBuilt() && mw.chatLogsTab != nil {
			mw.chatLogsTab.ApplyLogStyle()
		}
		if mw.dashboardTab != nil {
			mw.dashboardTab.ApplyLogStyle()
		}
	})
	mw.chatLogsTab.SetOnLogStyleChanged(func() {
		if mw.dashboardTab != nil {
			mw.dashboardTab.ApplyLogStyle()
		}
	})
	DefaultEmoteCache().SetAnimationEnabled(cfg.Logging.AnimateEmotes)
	mw.settingsTab.SetAnimateEmotesChangedHandler(func(enabled bool) {
		DefaultEmoteCache().SetAnimationEnabled(enabled)
	})
	mw.settingsTab.SetOverlayChangedHandler(func() {
		if mw.isLogsBuilt() && mw.chatLogsTab != nil {
			mw.chatLogsTab.refreshLiveLogCards()
		}
	})
	mw.chatLogsTab.SetOnLiveLogsChanged(func() {
		if mw.isSettingsBuilt() && mw.settingsTab != nil {
			mw.settingsTab.RefreshChatOverlayPresets()
		}
		if mw.dashboardTab != nil {
			mw.dashboardTab.SyncLiveLogPreset()
		}
	})
	mw.settingsTab.SetRemoteChangedHandler(func() {
		mw.bus.Emit(mwRefreshRemotePillEvent{})
	})
	mw.settingsTab.SetModelsChangedHandler(func() {
		if mw.isSettingsBuilt() && mw.settingsTab != nil {
			mw.settingsTab.RefreshVoices()
		}
		if mw.isSettingsBuilt() {
			if mw.twitchTab != nil {
				mw.twitchTab.RefreshVoices()
			}
			if mw.youtubeTab != nil {
				mw.youtubeTab.RefreshVoices()
			}
			if mw.tiktokTab != nil {
				mw.tiktokTab.RefreshVoices()
			}
			if mw.kickTab != nil {
				mw.kickTab.RefreshVoices()
			}
		}
		mw.bus.Emit(ConfigChangedEvent{Domain: "models"})
	})
	mw.settingsTab.SetBackupAppliedHandler(func(restoredCfg *config.Config, dbRestored bool) {
		if restoredCfg != nil {
			DefaultEmoteCache().SetAnimationEnabled(restoredCfg.Logging.AnimateEmotes)
		}
		mw.bus.Emit(ConfigChangedEvent{Domain: "backup"})
		if mw.isLogsBuilt() && mw.chatLogsTab != nil {
			mw.chatLogsTab.SyncFromConfig()
			mw.chatLogsTab.ApplyLogLayout()
			mw.chatLogsTab.ApplyLogStyle()
			if dbRestored {
				mw.chatLogsTab.RefreshQuery()
			}
		}
		if mw.dashboardTab != nil {
			mw.dashboardTab.ApplyChatScale()
			mw.dashboardTab.ApplyLogLayout()
			mw.dashboardTab.ApplyLogStyle()
			mw.dashboardTab.SyncLiveLogPreset()
			if dbRestored {
				mw.dashboardTab.RefreshLogs()
			}
		}
	})

	mw.settingsTab.SetPlatformTabs(mw.twitchTab, mw.youtubeTab, mw.tiktokTab, mw.kickTab)
	mw.botTab = NewBotTabViewWithBus(mw.Window, mw.Session, mw.SetStatus, mw.bus)
	mw.botTab.SetTooltipShower(mw.showTooltipForObject)
	mw.botTab.SetOnConfigChanged(func() {
		if mw.isSettingsBuilt() && mw.settingsTab != nil {
			mw.settingsTab.SyncFromConfig()
		}
	})

	// Register all top-level tabs lazily in TabDeck; only Dashboard builds on startup.
	mw.tabDeck.Register(NewLazyTabSlot(tabIDDashboard, &FuncTabController{
		BuildFn: func() fyne.CanvasObject {
			obj := mw.dashboardTab.Build()
			mw.dashboardObj = obj
			return obj
		},
		OnShowFn:  mw.dashboardTab.OnShow,
		OnHideFn:  mw.dashboardTab.OnHide,
		DisposeFn: mw.dashboardTab.Dispose,
	}, nil))

	wrapWidthClamp := func(obj fyne.CanvasObject) fyne.CanvasObject {
		return newWidthClampContainer(obj)
	}

	mw.tabDeck.Register(NewLazyTabSlot(tabIDViewers, &FuncTabController{
		BuildFn: func() fyne.CanvasObject {
			obj := mw.viewersTab.Build()
			mw.viewersObj = obj
			return obj
		},
		OnShowFn:  mw.viewersTab.OnShow,
		OnHideFn:  mw.viewersTab.OnHide,
		OnEventFn: mw.viewersTab.OnEvent,
		DisposeFn: mw.viewersTab.Dispose,
	}, wrapWidthClamp))

	mw.tabDeck.Register(NewLazyTabSlot(tabIDLogs, &FuncTabController{
		BuildFn: func() fyne.CanvasObject {
			obj := mw.chatLogsTab.Build()
			mw.chatLogsObj = obj
			return obj
		},
		OnShowFn: func() {
			mw.chatLogsTab.SetTabActive(true)
			mw.chatLogsTab.OnTabSelected()
		},
		OnHideFn: func() {
			mw.chatLogsTab.SetTabActive(false)
		},
		DisposeFn: func() {
			mw.chatLogsTab.Close()
		},
	}, wrapWidthClamp))

	settingsBuiltForShow := false
	mw.tabDeck.Register(NewLazyTabSlot(tabIDSettings, &FuncTabController{
		BuildFn: func() fyne.CanvasObject {
			settingsBuiltForShow = !mw.hiddenInTray.Load() && mw.currentTab == TabIndexSettings
			obj := mw.settingsTab.Build()
			mw.settingsObj = obj
			return obj
		},
		OnShowFn: func() {
			if settingsBuiltForShow {
				settingsBuiltForShow = false
				mw.settingsTab.viewActive = true
				mw.settingsTab.hiddenByLifecycle.Store(mw.settingsTab.trayHidden)
				return
			}
			mw.settingsTab.OnShow()
		},
		OnHideFn: func() {
			mw.settingsTab.OnHide()
		},
		DisposeFn: func() {
			mw.settingsTab.Close()
		},
	}, nil))

	botBuiltForShow := false
	mw.tabDeck.Register(NewLazyTabSlot(tabIDBot, &FuncTabController{
		BuildFn: func() fyne.CanvasObject {
			botBuiltForShow = !mw.hiddenInTray.Load() && mw.currentTab == TabIndexBot
			obj := mw.botTab.Build()
			mw.botObj = obj
			return obj
		},
		OnShowFn: func() {
			if botBuiltForShow {
				botBuiltForShow = false
				return
			}
			mw.botTab.OnShow()
		},
		OnHideFn:  mw.botTab.OnHide,
		DisposeFn: mw.botTab.Close,
	}, nil))

	mw.contentContainer = mw.tabDeck.Container()

	mw.dashboardBtn = widget.NewButtonWithIcon("Dashboard", theme.HomeIcon(), func() { mw.SelectTab(TabIndexDashboard) })
	mw.botBtn = widget.NewButtonWithIcon("Bot", resTabBot, func() { mw.SelectTab(TabIndexBot) })
	mw.viewersBtn = widget.NewButtonWithIcon("Viewers", theme.AccountIcon(), func() { mw.SelectTab(TabIndexViewers) })
	mw.logsBtn = widget.NewButtonWithIcon("Logs", theme.DocumentIcon(), func() { mw.SelectTab(TabIndexLogs) })
	mw.settingsBtn = widget.NewButtonWithIcon("Settings", theme.SettingsIcon(), func() { mw.SelectTab(TabIndexSettings) })

	mw.selectTabLocked(TabIndexDashboard)
	mw.initPluginTabs()
}

func tabIDForIndex(index int) string {
	switch index {
	case TabIndexDashboard:
		return tabIDDashboard
	case TabIndexViewers:
		return tabIDViewers
	case TabIndexLogs:
		return tabIDLogs
	case TabIndexSettings:
		return tabIDSettings
	case TabIndexBot:
		return tabIDBot
	default:
		return ""
	}
}

func (mw *MainWindow) isSlotBuilt(id string) bool {
	if mw == nil || mw.tabDeck == nil {
		return false
	}
	return mw.tabDeck.Slot(id).IsBuilt()
}

func (mw *MainWindow) ensureSlotBuilt(id string) bool {
	if mw == nil || mw.tabDeck == nil {
		return false
	}
	slot := mw.tabDeck.Slot(id)
	if slot == nil {
		return false
	}
	obj, builtNow := slot.EnsureBuilt()
	if builtNow && obj != nil {
		obj.Hide()
		mw.tabDeck.Container().Add(obj)
	}
	return builtNow
}

func (mw *MainWindow) isBotTabBuilt() bool {
	return mw.isSlotBuilt(tabIDBot)
}

func (mw *MainWindow) isSettingsBuilt() bool {
	return mw.isSlotBuilt(tabIDSettings)
}

func (mw *MainWindow) isLogsBuilt() bool {
	return mw.isSlotBuilt(tabIDLogs)
}

// EnsureSettingsBuilt mounts the lazy Settings tab on demand without changing the active tab.
func (mw *MainWindow) EnsureSettingsBuilt() bool {
	var built bool
	mw.bus.RunUI(func() {
		built = mw.ensureSlotBuilt(tabIDSettings)
	})
	return built
}

// EnsureViewersBuilt mounts the lazy Viewers tab on demand without changing the active tab.
func (mw *MainWindow) EnsureViewersBuilt() bool {
	var built bool
	mw.bus.RunUI(func() {
		built = mw.ensureSlotBuilt(tabIDViewers)
	})
	return built
}

// EnsureLogsBuilt mounts the lazy Logs tab on demand without changing the active tab.
func (mw *MainWindow) EnsureLogsBuilt() bool {
	var built bool
	mw.bus.RunUI(func() {
		built = mw.ensureSlotBuilt(tabIDLogs)
	})
	return built
}

// EnsureBotBuilt mounts the lazy Bot tab on demand without changing the active tab.
func (mw *MainWindow) EnsureBotBuilt() bool {
	var built bool
	mw.bus.RunUI(func() {
		built = mw.ensureSlotBuilt(tabIDBot)
	})
	return built
}

func (mw *MainWindow) syncNavButtonHighlights() {
	setImp := func(btn *widget.Button, active bool) {
		if btn == nil {
			return
		}
		want := widget.MediumImportance
		if active {
			want = widget.HighImportance
		}
		if btn.Importance != want {
			btn.Importance = want
			btn.Refresh()
		}
	}
	setImp(mw.dashboardBtn, mw.activePluginViewID == "" && mw.currentTab == TabIndexDashboard)
	setImp(mw.botBtn, mw.activePluginViewID == "" && mw.currentTab == TabIndexBot)
	setImp(mw.viewersBtn, mw.activePluginViewID == "" && mw.currentTab == TabIndexViewers)
	setImp(mw.logsBtn, mw.activePluginViewID == "" && mw.currentTab == TabIndexLogs)
	setImp(mw.settingsBtn, mw.activePluginViewID == "" && mw.currentTab == TabIndexSettings)
	mw.syncPluginTabHighlight()
}

// SelectTab activates the specified main view (Dashboard, Bot, Viewers, Logs, or Settings).
func (mw *MainWindow) SelectTab(index int) {
	if mw == nil {
		return
	}
	mw.bus.RunUI(func() {
		mw.selectTabLocked(index)
	})
}

func (mw *MainWindow) selectTabLocked(index int) {
	id := tabIDForIndex(index)
	if id == "" || mw.tabDeck == nil {
		return
	}
	mw.activePluginViewID = ""
	mw.currentTab = index
	mw.tabDeck.Select(id)
	mw.syncNavButtonHighlights()
}

func (mw *MainWindow) syncServiceVisibility() {
	if mw == nil {
		return
	}
	mw.bus.RunUI(mw.syncServiceVisibilityLocked)
}

func (mw *MainWindow) syncServiceVisibilityLocked() {
	cfg := mw.Session.ConfigSnapshot()

	twitchCfg, hasTwitch := cfg.Platforms["twitch"]
	twitchVisible := !hasTwitch || twitchCfg.EverEnabled || twitchCfg.Enabled

	ytCfg, hasYT := cfg.Platforms["youtube"]
	ytVisible := !hasYT || ytCfg.EverEnabled || ytCfg.Enabled

	ttCfg, hasTT := cfg.Platforms["tiktok"]
	ttVisible := !hasTT || ttCfg.EverEnabled || ttCfg.Enabled

	kickCfg, hasKick := cfg.Platforms["kick"]
	kickVisible := !hasKick || kickCfg.EverEnabled || kickCfg.Enabled

	if mw.isSettingsBuilt() && mw.settingsTab != nil {
		mw.settingsTab.SyncPlatformTabVisibility()
	}

	setVis := func(badge *platformConnectionBadge, visible bool) {
		if badge == nil {
			return
		}
		if visible {
			badge.Show()
		} else {
			badge.Hide()
		}
	}
	setVis(mw.twitchStatusDot, twitchVisible)
	setVis(mw.youtubeStatusDot, ytVisible)
	setVis(mw.tiktokStatusDot, ttVisible)
	setVis(mw.kickStatusDot, kickVisible)

	mw.applyPlatformStatus("twitch", "", "")
	mw.applyPlatformStatus("youtube", "", "")
	mw.applyPlatformStatus("tiktok", "", "")
	mw.applyPlatformStatus("kick", "", "")

	if mw.headerBar != nil {
		mw.headerBar.Refresh()
	}

	if mw.isSettingsBuilt() {
		if mw.twitchTab != nil {
			mw.twitchTab.SyncFromConfig()
		}
		if mw.youtubeTab != nil {
			mw.youtubeTab.SyncFromConfig()
		}
		if mw.tiktokTab != nil {
			mw.tiktokTab.SyncFromConfig()
		}
		if mw.kickTab != nil {
			mw.kickTab.SyncFromConfig()
		}
	}
}

func (mw *MainWindow) initHeader() {
	cfg := mw.Session.ConfigSnapshot()

	// Platform indicators
	twitchDot, twitchTip := mw.resolvePlatformStatus("twitch", "", "")
	mw.twitchStatusDot = newPlatformConnectionBadge(
		"Twitch",
		resPlatformTwitch,
		twitchDot,
		twitchTip,
		mw.showTooltipForObject,
		func() {
			mw.bus.RunUI(func() {
				mw.selectTabLocked(TabIndexSettings)
				if mw.settingsTab != nil {
					mw.settingsTab.SelectPlatformTab("twitch")
				}
			})
		},
	)

	mw.Session.SetOnTwitchStatus(func(status string, detail string) {
		mw.bus.Emit(PlatformStatusEvent{Platform: "twitch", Status: status, Detail: detail})
	})

	ytDot, ytTip := mw.resolvePlatformStatus("youtube", "", "")
	mw.youtubeStatusDot = newPlatformConnectionBadge(
		"YouTube",
		resPlatformYouTube,
		ytDot,
		ytTip,
		mw.showTooltipForObject,
		func() {
			mw.bus.RunUI(func() {
				mw.selectTabLocked(TabIndexSettings)
				if mw.settingsTab != nil {
					mw.settingsTab.SelectPlatformTab("youtube")
				}
			})
		},
	)

	mw.Session.SetOnYouTubeStatus(func(status string, detail string) {
		mw.bus.Emit(PlatformStatusEvent{Platform: "youtube", Status: status, Detail: detail})
	})

	ttDot, ttTip := mw.resolvePlatformStatus("tiktok", "", "")
	mw.tiktokStatusDot = newPlatformConnectionBadge(
		"TikTok",
		resPlatformTikTok,
		ttDot,
		ttTip,
		mw.showTooltipForObject,
		func() {
			mw.bus.RunUI(func() {
				mw.selectTabLocked(TabIndexSettings)
				if mw.settingsTab != nil {
					mw.settingsTab.SelectPlatformTab("tiktok")
				}
			})
		},
	)

	mw.Session.SetOnTikTokStatus(func(status string, detail string) {
		mw.bus.Emit(PlatformStatusEvent{Platform: "tiktok", Status: status, Detail: detail})
	})

	kickDot, kickTip := mw.resolvePlatformStatus("kick", "", "")
	mw.kickStatusDot = newPlatformConnectionBadge(
		"Kick",
		resPlatformKick,
		kickDot,
		kickTip,
		mw.showTooltipForObject,
		func() {
			mw.bus.RunUI(func() {
				mw.selectTabLocked(TabIndexSettings)
				if mw.settingsTab != nil {
					mw.settingsTab.SelectPlatformTab("kick")
				}
			})
		},
	)

	mw.Session.SetOnKickStatus(func(status string, detail string) {
		mw.bus.Emit(PlatformStatusEvent{Platform: "kick", Status: status, Detail: detail})
	})

	// Master volume slider
	vol := cfg.Audio.Volume
	if vol <= 0 {
		vol = 1.0
	}
	mw.volLabel = widget.NewLabelWithStyle(fmt.Sprintf("Vol: %d%%", int(vol*100)), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	mw.volumeSlider = widget.NewSlider(0, 100)
	mw.volumeSlider.SetValue(float64(vol * 100))
	mw.volumeSlider.OnChanged = func(val float64) {
		gain := float32(val / 100.0)
		mw.volLabel.SetText(fmt.Sprintf("Vol: %d%%", int(val)))
		if mw.syncingVolumeSlider {
			return
		}
		mw.Session.SetAudioVolume(gain)
		seq := mw.volumeSaveSeq.Add(1)
		mw.pendingVolumeBits.Store(math.Float32bits(gain))
		mw.volumeSavePending.Store(true)

		mw.tasks.RunDebounced("audio.volume_save", 200*time.Millisecond, func(context.Context) UIEvent {
			_ = mw.Session.PersistVolume(gain)
			if mw.volumeSaveSeq.Load() == seq {
				mw.volumeSavePending.Store(false)
			}
			if wsSrv := mw.Session.WSServer(); wsSrv != nil {
				wsSrv.BroadcastState()
			}
			return nil
		})
	}
	mw.Session.SetOnVolumeChanged(func(newVol float32) {
		mw.bus.Emit(VolumeChangedEvent{Volume: newVol})
	})

	volContainer := container.NewBorder(nil, nil, mw.volLabel, nil, container.NewStack(NewGap(90, 1), mw.volumeSlider))
	mw.volContainer = volContainer

	mw.pluginTrustBtn = widget.NewButtonWithIcon("Plugin Approval", theme.WarningIcon(), func() {
		mw.SelectTab(TabIndexSettings)
		if mw.settingsTab != nil {
			mw.settingsTab.SelectPluginsTab()
		}
	})
	mw.pluginTrustBtn.Importance = widget.WarningImportance
	mw.pluginTrustBtn.Hide()

	mw.reauthBtn = widget.NewButtonWithIcon("Update Permissions", theme.WarningIcon(), func() {
		mw.openPlatformPermissionsDialog()
	})
	mw.reauthBtn.Importance = widget.WarningImportance
	mw.reauthBtn.Hide()

	mw.updateBtn = widget.NewButtonWithIcon("Update", theme.DownloadIcon(), func() {
		if mw.pendingRelease != nil {
			ShowTownCrierUpdateDialog(mw.Window, mw.Session, mw.pendingRelease)
		} else {
			TriggerManualUpdateCheck(mw.Window, mw.Session, mw.SetStatus)
		}
	})
	mw.updateBtn.Importance = widget.HighImportance
	mw.updateBtn.Hide()

	aboutBtn := widget.NewButtonWithIcon("About", theme.InfoIcon(), func() {
		ShowAboutDialog(mw.Window, mw.Session)
	})

	mw.pluginNavBox = container.NewHBox()
	mw.pluginNavBox.Hide()

	mw.navButtons = container.NewHBox(
		mw.dashboardBtn,
		mw.botBtn,
		mw.pluginNavBox,
		mw.viewersBtn,
		mw.logsBtn,
		mw.settingsBtn,
	)
	mw.leftSide = container.NewHBox(
		mw.twitchStatusDot,
		mw.youtubeStatusDot,
		mw.tiktokStatusDot,
		mw.kickStatusDot,
		NewVerticalDivider(2),
		mw.navButtons,
	)
	mw.micMuteBtn = widget.NewButtonWithIcon("Mic", theme.VolumeUpIcon(), func() {
		if mw.Session == nil {
			return
		}
		muted := mw.Session.ToggleMicMuted()
		mw.refreshMicMuteButton()
		switch {
		case muted:
			mw.SetStatus("Microphone muted across TownCrier.")
		case mw.Session.IsMicManualOverride():
			mw.SetStatus("Microphone unmuted in TownCrier (manual override while OBS source is muted).")
		default:
			mw.SetStatus("Microphone unmuted across TownCrier.")
		}
	})
	mw.micMuteBtn.Importance = widget.LowImportance
	mw.refreshMicMuteButton()
	if mw.Session != nil {
		mw.Session.AddOnMicMuteState(func() {
			mw.bus.Emit(MicMuteEvent{})
		})
	}

	rightSide := container.NewHBox(mw.micMuteBtn, volContainer, mw.reauthBtn, mw.pluginTrustBtn, mw.updateBtn, aboutBtn)

	mw.headerBar = container.NewStack(
		canvas.NewRectangle(colorFooterSurface),
		container.NewVBox(
			container.NewPadded(container.NewHBox(mw.leftSide, layout.NewSpacer(), rightSide)),
			NewDivider(0),
		),
	)
	mw.applyBotTabVisibility(cfg.Bot.Enabled)
	mw.syncPluginMainTabs()
	mw.initPermissionNotifications()
}

func (mw *MainWindow) initPermissionNotifications() {
	mw.refreshPermissionBadgeLocked()
	if mw.Session == nil {
		return
	}
	onAuth := func() {
		mw.bus.Emit(mwPermissionsChangedEvent{resetDismiss: true})
	}
	if twOAuth := mw.Session.TwitchOAuth(); twOAuth != nil {
		twOAuth.AddOnAuthChange(onAuth)
	}
	if twBotOAuth := mw.Session.TwitchBotOAuth(); twBotOAuth != nil {
		twBotOAuth.AddOnAuthChange(onAuth)
	}
	if kkOAuth := mw.Session.KickOAuth(); kkOAuth != nil {
		kkOAuth.AddOnAuthChange(onAuth)
	}
}

func (mw *MainWindow) refreshPermissionBadge() {
	if mw == nil {
		return
	}
	mw.bus.RunUI(mw.refreshPermissionBadgeLocked)
}

func (mw *MainWindow) refreshPermissionBadgeLocked() {
	if mw.reauthBtn == nil {
		return
	}
	var notices []app.PlatformPermissionNotice
	if mw.Session != nil {
		notices = mw.Session.PendingPlatformPermissionUpdates()
	}
	switch {
	case len(notices) == 0:
		mw.reauthDismissed = false
		mw.reauthBtn.Hide()
	case !mw.reauthDismissed:
		if len(notices) == 1 {
			mw.reauthBtn.SetText("Update Permissions (" + notices[0].DisplayName + ")")
		} else {
			mw.reauthBtn.SetText(fmt.Sprintf("Update Permissions (%d)", len(notices)))
		}
		mw.reauthBtn.Show()
	default:
		mw.reauthBtn.Hide()
	}
	if mw.headerBar != nil {
		mw.headerBar.Refresh()
	}
}

func (mw *MainWindow) openPlatformPermissionsDialog() {
	if mw.Window == nil || mw.Session == nil {
		return
	}
	notices := mw.Session.PendingPlatformPermissionUpdates()
	if len(notices) == 0 {
		mw.refreshPermissionBadge()
		return
	}

	var dlg dialog.Dialog
	rows := make([]fyne.CanvasObject, 0, len(notices)+1)
	intro := widget.NewLabel("Your connected account token(s) were authorized before new Bot Action permissions were added. Re-authorize the platform(s) below when convenient to grant the new scopes:")
	intro.Wrapping = fyne.TextWrapWord
	rows = append(rows, intro)

	for _, n := range notices {
		notice := n
		title := widget.NewLabelWithStyle(notice.DisplayName, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		desc := widget.NewLabel(notice.Summary + "\nMissing scopes: " + strings.Join(notice.MissingScopes, ", "))
		desc.Wrapping = fyne.TextWrapWord
		openBtn := widget.NewButton("Open "+notice.DisplayName+" Settings", func() {
			if dlg != nil {
				dlg.Hide()
			}
			mw.bus.RunUI(func() {
				mw.selectTabLocked(TabIndexSettings)
				if mw.settingsTab != nil {
					mw.settingsTab.SelectPlatformTab(notice.Platform)
				}
			})
		})
		openBtn.Importance = widget.HighImportance
		card := NewRowCard(container.NewBorder(nil, nil, nil, container.NewCenter(openBtn), container.NewVBox(title, desc)))
		rows = append(rows, card)
	}

	remindBtn := widget.NewButton("Remind Me Later", func() {
		mw.reauthDismissed = true
		mw.refreshPermissionBadge()
		if dlg != nil {
			dlg.Hide()
		}
	})
	footer := container.NewHBox(layout.NewSpacer(), remindBtn)
	scroll := container.NewVScroll(container.NewVBox(rows...))
	scroll.SetMinSize(fyne.NewSize(560, 260))
	content := container.NewBorder(nil, footer, nil, nil, scroll)

	dlg = dialog.NewCustomWithoutButtons("Update Platform Permissions", content, mw.Window)
	dlg.Resize(fyne.NewSize(580, 340))
	dlg.Show()
}

func (mw *MainWindow) refreshMicMuteButton() {
	if mw.micMuteBtn == nil {
		return
	}
	muted := mw.Session != nil && mw.Session.IsMicMuted()
	override := mw.Session != nil && mw.Session.IsMicManualOverride()
	switch {
	case muted:
		mw.micMuteBtn.SetText("Mic Muted")
		mw.micMuteBtn.SetIcon(theme.VolumeMuteIcon())
		mw.micMuteBtn.Importance = widget.WarningImportance
	case override:
		mw.micMuteBtn.SetText("Mic (Override)")
		mw.micMuteBtn.SetIcon(theme.VolumeUpIcon())
		mw.micMuteBtn.Importance = widget.HighImportance
	default:
		mw.micMuteBtn.SetText("Mic")
		mw.micMuteBtn.SetIcon(theme.VolumeUpIcon())
		mw.micMuteBtn.Importance = widget.LowImportance
	}
	mw.micMuteBtn.Refresh()
}

type mountedPluginMainTab struct {
	key        string
	slotID     string
	pluginUUID string
	viewID     string
	title      string
	iconName   string
	host       *PluginTabHost
	btn        *widget.Button
}

const maxInlinePluginTabs = 3

func (mw *MainWindow) initPluginTabs() {
	if mw.Session == nil || mw.Session.PluginManager() == nil {
		return
	}
	mw.pluginImageCache = NewPluginImageCache(nil)
	mw.pluginTabs = make(map[string]*mountedPluginMainTab)
	mw.pluginStatusUnsub = mw.Session.PluginManager().SubscribeStatusChange(func() {
		mw.bus.Emit(PluginStatusEvent{})
	})
	mw.syncPluginMainTabs()
}

func (mw *MainWindow) closeAllPluginTabs() {
	for _, pt := range mw.pluginTabs {
		if mw.tabDeck != nil && pt.slotID != "" {
			mw.tabDeck.Unregister(pt.slotID)
		} else if pt.host != nil {
			pt.host.Close()
		}
	}
	clear(mw.pluginTabs)
	mw.pluginTabsOrder = nil
	mw.pluginNavKeys = nil
}

// SelectPluginView activates a mounted plugin main tab by key ("<uuid>:<view_id>").
func (mw *MainWindow) SelectPluginView(key string) {
	if mw == nil {
		return
	}
	mw.bus.RunUI(func() {
		mw.selectPluginViewLocked(key)
	})
}

func (mw *MainWindow) selectPluginViewLocked(key string) {
	pt := mw.pluginTabs[key]
	if pt == nil || mw.tabDeck == nil {
		return
	}
	mw.currentTab = -1
	mw.activePluginViewID = key
	mw.tabDeck.Select(pt.slotID)
	mw.syncNavButtonHighlights()
}

func (mw *MainWindow) syncPluginTabHighlight() {
	for _, key := range mw.pluginTabsOrder {
		pt := mw.pluginTabs[key]
		if pt == nil || pt.btn == nil {
			continue
		}
		want := widget.MediumImportance
		if mw.activePluginViewID != "" && mw.activePluginViewID == key {
			want = widget.HighImportance
		}
		if pt.btn.Importance != want {
			pt.btn.Importance = want
			pt.btn.Refresh()
		}
	}
}

func (mw *MainWindow) syncPluginMainTabs() {
	if mw.Session == nil || mw.Session.PluginManager() == nil || mw.tabDeck == nil || mw.pluginNavBox == nil {
		return
	}
	mgr := mw.Session.PluginManager()
	if mw.pluginTabs == nil {
		mw.pluginTabs = make(map[string]*mountedPluginMainTab)
	}
	if mw.pluginImageCache == nil {
		mw.pluginImageCache = NewPluginImageCache(nil)
	}

	type wantView struct {
		key        string
		pluginUUID string
		pluginName string
		desc       *pluginv1.ViewDescriptor
	}
	var desired []wantView
	desiredSet := make(map[string]bool)
	awaitingTrustCount := 0
	for _, st := range mgr.Plugins() {
		if st.State == pluginhost.StatusAwaitingTrust {
			awaitingTrustCount++
		}
		if st.State == pluginhost.StatusDisabled || st.State == pluginhost.StatusAwaitingTrust {
			continue
		}
		for _, vd := range st.Views {
			if vd == nil || vd.GetPlacement() != pluginv1.ViewPlacement_VIEW_PLACEMENT_MAIN_TAB {
				continue
			}
			k := st.UUID + ":" + vd.GetId()
			desired = append(desired, wantView{
				key:        k,
				pluginUUID: st.UUID,
				pluginName: st.Name,
				desc:       vd,
			})
			desiredSet[k] = true
		}
	}

	if mw.pluginTrustBtn != nil {
		if awaitingTrustCount > 0 {
			if awaitingTrustCount == 1 {
				mw.pluginTrustBtn.SetText("1 Plugin Awaiting Approval")
			} else {
				mw.pluginTrustBtn.SetText(fmt.Sprintf("%d Plugins Awaiting Approval", awaitingTrustCount))
			}
			mw.pluginTrustBtn.Show()
		} else {
			mw.pluginTrustBtn.Hide()
		}
		if mw.headerBar != nil {
			mw.headerBar.Refresh()
		}
	}

	// Remove tabs that are no longer desired.
	for key, pt := range mw.pluginTabs {
		if !desiredSet[key] {
			mw.tabDeck.Unregister(pt.slotID)
			delete(mw.pluginTabs, key)
			if mw.activePluginViewID == key {
				mw.selectTabLocked(TabIndexDashboard)
			}
		}
	}

	order := make([]string, 0, len(desired))
	navKeys := make([]string, 0, min(len(desired), maxInlinePluginTabs)+1)
	navObjs := make([]fyne.CanvasObject, 0, min(len(desired), maxInlinePluginTabs)+1)
	var overflow []*mountedPluginMainTab

	for i, wv := range desired {
		pt := mw.pluginTabs[wv.key]
		if pt == nil {
			title := strings.TrimSpace(wv.desc.GetTitle())
			if title == "" {
				title = wv.pluginName
			}
			slotID := "plugin:" + wv.key
			keyCopy := wv.key
			pluginUUID := wv.pluginUUID
			pluginName := wv.pluginName
			viewID := wv.desc.GetId()

			iconRes := resolvePluginIcon(wv.desc.GetIconName())
			var btn *widget.Button
			if iconRes != nil {
				btn = widget.NewButtonWithIcon(title, iconRes, func() { mw.SelectPluginView(keyCopy) })
			} else {
				btn = widget.NewButton(title, func() { mw.SelectPluginView(keyCopy) })
			}

			pt = &mountedPluginMainTab{
				key:        wv.key,
				slotID:     slotID,
				pluginUUID: pluginUUID,
				viewID:     viewID,
				title:      title,
				iconName:   wv.desc.GetIconName(),
				btn:        btn,
			}
			ptRef := pt
			mw.tabDeck.Register(NewLazyTabSlot(slotID, &FuncTabController{
				BuildFn: func() fyne.CanvasObject {
					host := NewPluginTabHostWithBus(mgr, mw.Window, mw.pluginImageCache, pluginUUID, pluginName, viewID, mw.SetStatus, mw.bus)
					ptRef.host = host
					return host.Root()
				},
				DisposeFn: func() {
					if ptRef.host != nil {
						ptRef.host.Close()
						ptRef.host = nil
					}
				},
			}, func(obj fyne.CanvasObject) fyne.CanvasObject {
				return newWidthClampContainer(obj)
			}))
			mw.pluginTabs[wv.key] = pt
		}
		order = append(order, wv.key)
		if i < maxInlinePluginTabs {
			navKeys = append(navKeys, wv.key)
			navObjs = append(navObjs, pt.btn)
		} else {
			overflow = append(overflow, pt)
		}
	}
	mw.pluginTabsOrder = order

	if len(overflow) > 0 {
		overflowKey := "overflow:" + strings.Join(order[maxInlinePluginTabs:], ",")
		navKeys = append(navKeys, overflowKey)
		overflowItems := make([]*fyne.MenuItem, 0, len(overflow))
		for _, pt := range overflow {
			keyCopy := pt.key
			item := fyne.NewMenuItem(pt.title, func() {
				mw.SelectPluginView(keyCopy)
			})
			if res := resolvePluginIcon(pt.iconName); res != nil {
				item.Icon = res
			}
			overflowItems = append(overflowItems, item)
		}
		var overflowBtn *widget.Button
		overflowBtn = widget.NewButton("Plugins v", func() {
			if mw.Window == nil || mw.Window.Canvas() == nil {
				return
			}
			menu := fyne.NewMenu("", overflowItems...)
			pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(overflowBtn).Add(fyne.NewPos(0, overflowBtn.Size().Height))
			widget.ShowPopUpMenuAtPosition(menu, mw.Window.Canvas(), pos)
		})
		navObjs = append(navObjs, overflowBtn)
	}

	if !slices.Equal(mw.pluginNavKeys, navKeys) {
		mw.pluginNavKeys = navKeys
		mw.pluginNavBox.Objects = navObjs
		if len(navObjs) == 0 {
			mw.pluginNavBox.Hide()
		} else {
			mw.pluginNavBox.Show()
		}
		mw.pluginNavBox.Refresh()
		if mw.navButtons != nil {
			mw.navButtons.Refresh()
		}
		if mw.leftSide != nil {
			mw.leftSide.Refresh()
		}
		if mw.headerBar != nil {
			mw.headerBar.Refresh()
		}
	}
	mw.syncPluginTabHighlight()
}

func (mw *MainWindow) triggerTogglePanic() {
	if mw == nil {
		return
	}
	mw.bus.RunUI(mw.triggerTogglePanicLocked)
}

func (mw *MainWindow) triggerTogglePanicLocked() {
	if mw.Session != nil && !mw.Session.ConfigSnapshot().TTS.Enabled {
		return
	}
	panicked := mw.Session.TogglePanic()
	q := mw.Session.Queue()
	if q == nil {
		mw.syncPanicUI(false, panicked)
	}
	hk := mw.currentHotkeyLabel()
	if panicked {
		mw.SetStatus(fmt.Sprintf("PANIC MUTE ACTIVE — Speech halted and queue cleared. Click Unmute or press Esc / %s to resume.", hk))
	} else {
		mw.SetStatus("Panic Mute cleared. Speech queue resumed.")
	}
}

func (mw *MainWindow) syncTTSState(enabled bool) {
	if mw.bus != nil {
		mw.bus.Emit(mwTTSFlagEvent{enabled: enabled})
		return
	}
	mw.applyTTSState(enabled)
}

func (mw *MainWindow) applyTTSState(enabled bool) {
	if mw.volContainer != nil {
		if enabled {
			mw.volContainer.Show()
		} else {
			mw.volContainer.Hide()
		}
	}
	if mw.panicBtn != nil {
		if enabled {
			mw.panicBtn.Show()
		} else {
			mw.panicBtn.Hide()
		}
	}
	if mw.dashboardTab != nil {
		mw.dashboardTab.SyncTTSState(enabled)
	}
	if mw.viewersTab != nil {
		mw.viewersTab.SyncTTSState(enabled)
	}
	if mw.settingsTab != nil {
		mw.settingsTab.ttsEnabled = enabled
		if mw.isSettingsBuilt() {
			mw.settingsTab.SyncTTSState(enabled)
		}
	}
	if mw.twitchTab != nil {
		mw.twitchTab.SyncTTSState(enabled)
	}
	if mw.youtubeTab != nil {
		mw.youtubeTab.SyncTTSState(enabled)
	}
	if mw.tiktokTab != nil {
		mw.tiktokTab.SyncTTSState(enabled)
	}
	if mw.kickTab != nil {
		mw.kickTab.SyncTTSState(enabled)
	}
}

func (mw *MainWindow) syncLoggingState(enabled bool) {
	if mw.bus != nil {
		mw.bus.Emit(mwLoggingFlagEvent{enabled: enabled})
		return
	}
	mw.applyLoggingState(enabled)
}

func (mw *MainWindow) applyLoggingState(enabled bool) {
	if mw.logsBtn != nil {
		if enabled {
			mw.logsBtn.Show()
		} else {
			mw.logsBtn.Hide()
		}
	}
	if !enabled && mw.currentTab == TabIndexLogs {
		mw.selectTabLocked(TabIndexDashboard)
	}
	if mw.isLogsBuilt() && mw.chatLogsTab != nil {
		mw.chatLogsTab.SyncLoggingState(enabled)
	}
	if mw.dashboardTab != nil {
		mw.dashboardTab.SyncLoggingState(enabled)
	}
	if mw.settingsTab != nil {
		mw.settingsTab.loggingEnabled = enabled
		if mw.isSettingsBuilt() {
			mw.settingsTab.SyncLoggingState(enabled)
		}
	}
}

func (mw *MainWindow) applyBotTabVisibility(enabled bool) {
	if mw.botBtn != nil {
		if enabled {
			mw.botBtn.Show()
		} else {
			mw.botBtn.Hide()
		}
	}
	if !enabled && mw.currentTab == TabIndexBot {
		mw.selectTabLocked(TabIndexDashboard)
	}
	if mw.navButtons != nil {
		mw.navButtons.Refresh()
	}
	if mw.leftSide != nil {
		mw.leftSide.Refresh()
	}
	if mw.headerBar != nil {
		mw.headerBar.Refresh()
	}
}

func (mw *MainWindow) syncBotState(enabled bool) {
	if mw.bus != nil {
		mw.bus.Emit(mwBotFlagEvent{enabled: enabled})
		return
	}
	mw.applyBotTabVisibility(enabled)
}

func (mw *MainWindow) syncPanicUI(paused, panicked bool) {
	hk := mw.currentHotkeyLabel()
	if mw.panicBtn != nil {
		var wantText string
		var wantIcon fyne.Resource
		var wantImp widget.Importance
		if panicked {
			wantText = fmt.Sprintf("PANIC MUTED — Click or %s to Unmute", hk)
			wantIcon = theme.VolumeMuteIcon()
			wantImp = widget.WarningImportance
		} else {
			wantText = fmt.Sprintf("PANIC MUTE (Esc / %s)", hk)
			wantIcon = theme.MediaStopIcon()
			wantImp = widget.DangerImportance
		}
		if mw.panicBtn.Text != wantText || mw.panicBtn.Icon != wantIcon || mw.panicBtn.Importance != wantImp {
			mw.panicBtn.SetText(wantText)
			mw.panicBtn.SetIcon(wantIcon)
			mw.panicBtn.Importance = wantImp
			mw.panicBtn.Refresh()
		}
	}
	if mw.trayPanicItem != nil {
		wantTrayLabel := "Panic Mute"
		if panicked {
			wantTrayLabel = "Unmute Panic"
		}
		if mw.trayPanicItem.Label != wantTrayLabel {
			mw.trayPanicItem.Label = wantTrayLabel
			if mw.trayMenu != nil {
				mw.trayMenu.Refresh()
			}
		}
	}
	if mw.dashboardTab != nil {
		mw.dashboardTab.SyncQueueState(paused, panicked)
	}
}

func (mw *MainWindow) triggerCycleTTSMode() {
	if mw == nil {
		return
	}
	mw.bus.RunUI(mw.triggerCycleTTSModeLocked)
}

func (mw *MainWindow) triggerCycleTTSModeLocked() {
	if mw.Session == nil || !mw.Session.ConfigSnapshot().TTS.Enabled {
		return
	}
	nextMode := mw.Session.CycleTTSOutputMode()
	mw.syncTTSModeUI(nextMode, mw.Session.IsTTSSpeakingActive(), mw.Session.IsUserIdle())
	mw.SetStatus(fmt.Sprintf("TTS Output Mode switched to %s (%s)", FormatTTSOutputModeLabel(nextMode), mw.currentModeToggleHotkeyLabel()))
}

func (mw *MainWindow) syncTTSModeUI(mode string, speakingActive bool, userIdle bool) {
	if mw.bus != nil {
		mw.bus.Emit(TTSModeEvent{Mode: mode, SpeakingActive: speakingActive, UserIdle: userIdle})
		return
	}
	mw.applyTTSModeUI(mode, speakingActive, userIdle)
}

func (mw *MainWindow) applyTTSModeUI(mode string, speakingActive bool, userIdle bool) {
	// DashboardView subscribes directly to mw.bus for TTSModeEvent; only call directly
	// if running without a shared bus.
	if mw.bus == nil && mw.dashboardTab != nil {
		mw.dashboardTab.applyTTSModeState(mode, speakingActive, userIdle)
	}
	if mw.isSettingsBuilt() && mw.settingsTab != nil {
		mw.settingsTab.SyncTTSModeState(mode, speakingActive, userIdle)
	}
}

func (mw *MainWindow) initShortcuts() {
	// 1. Escape key panic toggle listener (when TownCrier window is focused)
	mw.Window.Canvas().SetOnTypedKey(func(ke *fyne.KeyEvent) {
		if ke.Name == fyne.KeyEscape {
			mw.triggerTogglePanic()
		}
	})

	// 2. System-wide global panic hotkey + in-window shortcut
	mw.hotkeyMgr = NewGlobalHotkeyManagerWithID(HotkeyIDPanic, func() {
		mw.bus.Emit(mwHotkeyPanicEvent{})
	})

	if err := mw.applyPanicHotkeyLocked(mw.currentHotkeyLabel()); err != nil {
		log.Printf("[MainWindow] Warning: failed to register global panic hotkey: %v", err)
	}

	// 3. System-wide global TTS Mode Toggle hotkey + in-window shortcut
	mw.modeHotkeyMgr = NewGlobalHotkeyManagerWithID(HotkeyIDModeToggle, func() {
		mw.bus.Emit(mwHotkeyCycleModeEvent{})
	})

	if err := mw.applyModeToggleHotkeyLocked(mw.currentModeToggleHotkeyLabel()); err != nil {
		log.Printf("[MainWindow] Warning: failed to register global mode toggle hotkey: %v", err)
	}

	// 4. Settings Search shortcuts: Ctrl+K (anywhere -> Settings search) and Ctrl+F (inside Settings)
	mw.Window.Canvas().AddShortcut(&desktop.CustomShortcut{
		KeyName:  fyne.KeyK,
		Modifier: fyne.KeyModifierShortcutDefault,
	}, func(fyne.Shortcut) {
		if mw.settingsTab == nil {
			return
		}
		if mw.currentTab != TabIndexSettings {
			mw.SelectTab(TabIndexSettings)
		}
		mw.settingsTab.FocusSearch()
	})
	mw.Window.Canvas().AddShortcut(&desktop.CustomShortcut{
		KeyName:  fyne.KeyF,
		Modifier: fyne.KeyModifierShortcutDefault,
	}, func(fyne.Shortcut) {
		if mw.currentTab == TabIndexSettings && mw.settingsTab != nil {
			mw.settingsTab.FocusSearch()
		}
	})
}

// ApplyPanicHotkey dynamically updates both the in-window shortcut and OS-wide global hotkey.
func (mw *MainWindow) ApplyPanicHotkey(hotkeyStr string) error {
	var err error
	mw.bus.RunUI(func() {
		err = mw.applyPanicHotkeyLocked(hotkeyStr)
	})
	return err
}

func (mw *MainWindow) applyPanicHotkeyLocked(hotkeyStr string) error {
	spec, err := ParseHotkey(hotkeyStr)
	if err != nil {
		return err
	}

	if mw.activeShortcut != nil {
		mw.Window.Canvas().RemoveShortcut(mw.activeShortcut)
		mw.activeShortcut = nil
	}

	if spec.FyneModifier() != 0 {
		sc := &desktop.CustomShortcut{
			KeyName:  spec.FyneKeyName(),
			Modifier: spec.FyneModifier(),
		}
		mw.Window.Canvas().AddShortcut(sc, func(fyne.Shortcut) {
			mw.triggerTogglePanic()
		})
		mw.activeShortcut = sc
	}

	var regErr error
	if mw.hotkeyMgr != nil {
		regErr = mw.hotkeyMgr.Register(spec.String())
	}

	q := mw.Session.Queue()
	paused := false
	if q != nil {
		paused = q.IsPaused()
	}
	mw.syncPanicUI(paused, mw.Session.IsPanicked())

	return regErr
}

// ApplyModeToggleHotkey dynamically updates both the in-window shortcut and OS-wide global hotkey for cycling TTS output mode.
func (mw *MainWindow) ApplyModeToggleHotkey(hotkeyStr string) error {
	var err error
	mw.bus.RunUI(func() {
		err = mw.applyModeToggleHotkeyLocked(hotkeyStr)
	})
	return err
}

func (mw *MainWindow) applyModeToggleHotkeyLocked(hotkeyStr string) error {
	spec, err := ParseHotkey(hotkeyStr)
	if err != nil {
		return err
	}

	if mw.activeModeShortcut != nil {
		mw.Window.Canvas().RemoveShortcut(mw.activeModeShortcut)
		mw.activeModeShortcut = nil
	}

	if spec.FyneModifier() != 0 {
		sc := &desktop.CustomShortcut{
			KeyName:  spec.FyneKeyName(),
			Modifier: spec.FyneModifier(),
		}
		mw.Window.Canvas().AddShortcut(sc, func(fyne.Shortcut) {
			mw.triggerCycleTTSMode()
		})
		mw.activeModeShortcut = sc
	}

	var regErr error
	if mw.modeHotkeyMgr != nil {
		regErr = mw.modeHotkeyMgr.Register(spec.String())
	}

	return regErr
}

type platformStatusState struct {
	status string
	detail string
}

func (mw *MainWindow) resolvePlatformStatus(platform, rawStatus, detail string) (string, string) {
	cfg := mw.Session.ConfigSnapshot()
	pCfg := cfg.Platforms[platform]

	var name string
	switch platform {
	case "twitch":
		name = "Twitch"
	case "youtube":
		name = "YouTube"
	case "tiktok":
		name = "TikTok"
	case "kick":
		name = "Kick"
	default:
		name = platform
	}

	if !pCfg.Enabled {
		return "gray", name + ": Inactive"
	}

	if pCfg.AccountName == "" {
		return "yellow", name + ": Enabled (No Channel Configured)"
	}

	switch rawStatus {
	case "connected", "live":
		tip := name + ": Live"
		if detail != "" {
			tip += " (" + detail + ")"
		}
		return "green", tip
	case "connecting":
		tip := name + ": Connecting..."
		if detail != "" {
			tip += " (" + detail + ")"
		}
		return "yellow", tip
	case "waiting":
		tip := name + ": Waiting for stream..."
		if detail != "" {
			tip += " (" + detail + ")"
		}
		return "yellow", tip
	case "disconnected":
		tip := name + ": Disconnected"
		if detail != "" {
			tip += " (" + detail + ")"
		}
		return "red", tip
	default:
		switch platform {
		case "twitch":
			return "yellow", fmt.Sprintf("Twitch: Waiting for stream... (#%s)", pCfg.AccountName)
		case "kick":
			return "yellow", fmt.Sprintf("Kick: Waiting for stream... (%s)", pCfg.AccountName)
		default:
			return "yellow", fmt.Sprintf("%s: Waiting for stream... (%s)", name, pCfg.AccountName)
		}
	}
}

func formatYouTubeStreamsTooltip(baseTip string, streams []youtube.StreamInfo) string {
	if len(streams) == 0 {
		return baseTip
	}
	var b strings.Builder
	b.WriteString(baseTip)
	for _, s := range streams {
		b.WriteString("\n• ")
		switch s.Orientation {
		case youtube.OrientationHorizontal:
			b.WriteString("Horizontal")
		case youtube.OrientationVertical:
			b.WriteString("Vertical")
		default:
			b.WriteString("Live")
		}
		if title := strings.TrimSpace(s.Title); title != "" {
			b.WriteString(": ")
			b.WriteString(title)
		} else if vid := strings.TrimSpace(s.VideoID); vid != "" {
			b.WriteString(": ")
			b.WriteString(vid)
		}
	}
	return b.String()
}

func (mw *MainWindow) updatePlatformBadge(platform, status, detail string) {
	if mw.bus != nil {
		mw.bus.Emit(PlatformStatusEvent{Platform: platform, Status: status, Detail: detail})
		return
	}
	mw.applyPlatformStatus(platform, status, detail)
}

func (mw *MainWindow) applyPlatformStatus(platform, status, detail string) {
	if mw.platformStatuses == nil {
		mw.platformStatuses = make(map[string]platformStatusState)
	}
	if status != "" || detail != "" {
		mw.platformStatuses[platform] = platformStatusState{status: status, detail: detail}
		if mw.isSettingsBuilt() {
			switch platform {
			case "twitch":
				if mw.twitchTab != nil {
					mw.twitchTab.UpdateStatus(status, detail)
				}
			case "youtube":
				if mw.youtubeTab != nil {
					mw.youtubeTab.UpdateStatus(status, detail)
				}
			case "tiktok":
				if mw.tiktokTab != nil {
					mw.tiktokTab.UpdateStatus(status, detail)
				}
			case "kick":
				if mw.kickTab != nil {
					mw.kickTab.UpdateStatus(status, detail)
				}
			}
		}
	}
	current := mw.platformStatuses[platform]

	dot, tip := mw.resolvePlatformStatus(platform, current.status, current.detail)
	streamCount := 0
	if platform == "youtube" && dot == "green" && mw.Session != nil && mw.Session.YouTubeConnector() != nil {
		streams := mw.Session.YouTubeConnector().ActiveStreams()
		streamCount = len(streams)
		tip = formatYouTubeStreamsTooltip(tip, streams)
	}

	switch platform {
	case "twitch":
		if mw.twitchStatusDot != nil {
			mw.twitchStatusDot.SetStatus(dot, tip)
		}
	case "youtube":
		if mw.youtubeStatusDot != nil {
			mw.youtubeStatusDot.SetStatusWithCount(dot, tip, streamCount)
		}
	case "tiktok":
		if mw.tiktokStatusDot != nil {
			mw.tiktokStatusDot.SetStatus(dot, tip)
		}
	case "kick":
		if mw.kickStatusDot != nil {
			mw.kickStatusDot.SetStatus(dot, tip)
		}
	}
}

// ApplyPostShowWindowState restores OS-level maximized window state on first show and brings the window to the foreground.
func (mw *MainWindow) ApplyPostShowWindowState() {
	if mw == nil || mw.Window == nil {
		return
	}
	if mw.initialMaximized && !mw.appliedInitialMaximize {
		maximizeWindowFunc(mw.Window)
		mw.appliedInitialMaximize = true
	}
	bringWindowToForegroundFunc(mw.Window)
}

func (mw *MainWindow) onMainWindowResized() {
	if mw == nil || mw.Window == nil || mw.Window.Canvas() == nil || mw.hiddenInTray.Load() {
		return
	}
	maximized := isWindowMaximized(mw.Window)
	sz := mw.Window.Canvas().Size()

	if !maximized {
		wInt := int(math.Round(float64(sz.Width)))
		hInt := int(math.Round(float64(sz.Height)))
		if wInt >= config.MinWindowWidth && hInt >= config.MinWindowHeight {
			mw.lastNormalW = wInt
			mw.lastNormalH = hInt
		}
	}
	if mainWindowPersistGeometryOnResize && mw.tasks != nil {
		mw.tasks.RunDebounced("window.geometry_save", 500*time.Millisecond, func(context.Context) UIEvent {
			return mwPersistGeometryEvent{}
		})
	}
}

func (mw *MainWindow) persistWindowGeometry() {
	mw.persistWindowGeometryMode(false)
}

func (mw *MainWindow) persistWindowGeometryAsync() {
	mw.persistWindowGeometryMode(true)
}

func (mw *MainWindow) persistWindowGeometryMode(async bool) {
	if mw == nil || mw.Session == nil || mw.Window == nil || mw.hiddenInTray.Load() {
		return
	}
	maximized := isWindowMaximized(mw.Window)
	saveW, saveH := mw.lastNormalW, mw.lastNormalH
	if !maximized && mw.Window.Canvas() != nil {
		sz := mw.Window.Canvas().Size()
		wInt := int(math.Round(float64(sz.Width)))
		hInt := int(math.Round(float64(sz.Height)))
		if wInt >= config.MinWindowWidth && hInt >= config.MinWindowHeight {
			saveW, saveH = wInt, hInt
			mw.lastNormalW = saveW
			mw.lastNormalH = saveH
		}
	}
	sess := mw.Session
	mySeq := mw.geomSaveSeq.Add(1)
	if async && mw.tasks != nil {
		mw.tasks.RunLatest("window.geometry_write", func(ctx context.Context) UIEvent {
			mw.geomWriteMu.Lock()
			defer mw.geomWriteMu.Unlock()
			if ctx.Err() != nil || mw.geomSaveSeq.Load() != mySeq {
				return nil
			}
			_ = sess.SaveWindowGeometry(saveW, saveH, maximized)
			return nil
		})
		return
	}
	if mw.tasks != nil {
		mw.tasks.CancelKey("window.geometry_save")
		mw.tasks.CancelKey("window.geometry_write")
	}
	mw.geomWriteMu.Lock()
	_ = sess.SaveWindowGeometry(saveW, saveH, maximized)
	mw.geomWriteMu.Unlock()
}
