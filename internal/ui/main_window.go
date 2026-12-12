package ui

import (
	"context"
	"fmt"
	"image/color"
	"log"
	"math"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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

var (
	mainWindowCloseTimeout        = 3 * time.Second
	mainWindowQuitWatchdogTimeout = 4 * time.Second
	mainWindowForceExit           = func(code int) { os.Exit(code) }
	enableForceExitWatchdogInTest bool
	appLoopExited                 atomic.Bool
	maximizeWindowFunc            = maximizeWindow
	bringWindowToForegroundFunc   = bringWindowToForeground
)

// NotifyAppLoopExited records that the main GUI event loop (fyne.App.Run) has terminated.
func NotifyAppLoopExited() {
	appLoopExited.Store(true)
}

// MainWindow coordinates the primary Fyne desktop window, tabs, header bar, and global panic hotkeys.
type MainWindow struct {
	fyneApp fyne.App
	Window  fyne.Window
	Session *app.Session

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
	botBuildMu   sync.Mutex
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
	statusMu         sync.RWMutex
	platformStatuses map[string]platformStatusState
	closeIntercept   func()
	performQuit      func()
	closeDone        chan struct{}
	trayRegistered   bool
	trayAvailable    func() bool
	trayMenu               *fyne.Menu
	trayPanicItem          *fyne.MenuItem
	hiddenInTray           atomic.Bool

	tooltipLayer       *fyne.Container
	tooltipBubble      *fyne.Container
	tooltipText        *canvas.Text
	volumeSlider       *widget.Slider
	volContainer       *fyne.Container
	volumeMu           sync.Mutex
	volumeSaveTimer    *time.Timer
	micMuteBtn         *widget.Button
	updateBtn          *widget.Button
	pluginTrustBtn     *widget.Button
	reauthBtn          *widget.Button
	reauthDismissed    bool
	pendingRelease     *updater.ReleaseInfo
	remotePillBox      *fyne.Container
	remotePillDot      *canvas.Image
	remotePillBtn      *widget.Button
	panicBtn           *widget.Button
	hotkeyMgr          *GlobalHotkeyManager
	activeShortcut     *desktop.CustomShortcut
	modeHotkeyMgr      *GlobalHotkeyManager
	activeModeShortcut *desktop.CustomShortcut

	windowGeomMu           sync.Mutex
	lastNormalW            int
	lastNormalH            int
	windowSaveTimer        *time.Timer
	initialMaximized       bool
	appliedInitialMaximize bool
}

// NewMainWindow creates and initializes the complete desktop application window.
func NewMainWindow(fyneApp fyne.App, session *app.Session) *MainWindow {
	// Apply Obsidian Slate theme
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	w := fyneApp.NewWindow("TownCrier " + AppVersion + " — Streamer Neural TTS")

	cfg := session.Config()
	winW, winH := config.NormalizeWindowSize(cfg.WindowWidth, cfg.WindowHeight)

	appLoopExited.Store(false)

	mw := &MainWindow{
		fyneApp:          fyneApp,
		Window:           w,
		Session:          session,
		platformStatuses: make(map[string]platformStatusState),
		closeDone:        make(chan struct{}),
		lastNormalW:      winW,
		lastNormalH:      winH,
		initialMaximized: cfg.WindowMaximized,
	}
	if session != nil && fyneApp != nil {
		session.SetNotificationHandler(func(title, body string) {
			fyneApp.SendNotification(fyne.NewNotification(title, body))
		})
		session.SetPromptInputHandler(func(ctx context.Context, title, prompt, defaultVal string) (string, bool) {
			type promptResp struct {
				val string
				ok  bool
			}
			ch := make(chan promptResp, 1)
			fyne.Do(func() {
				entry := widget.NewEntry()
				entry.SetText(defaultVal)
				var items []fyne.CanvasObject
				if strings.TrimSpace(prompt) != "" {
					lbl := widget.NewLabel(prompt)
					lbl.Wrapping = fyne.TextWrapWord
					items = append(items, lbl)
				}
				items = append(items, entry)
				content := container.NewVBox(items...)
				dlg := dialog.NewCustomConfirm(title, "OK", "Cancel", content, func(confirmed bool) {
					if confirmed {
						ch <- promptResp{val: entry.Text, ok: true}
					} else {
						ch <- promptResp{val: defaultVal, ok: false}
					}
				}, w)
				dlg.Resize(fyne.NewSize(380, 160))
				dlg.Show()
			})
			select {
			case <-ctx.Done():
				return defaultVal, false
			case res := <-ch:
				return res.val, res.ok
			}
		})
	}

	mw.initStatusBar()
	log.Println("[MainWindow] Initializing views...")
	mw.initViews()
	log.Println("[MainWindow] Initializing header...")
	mw.initHeader()
	mw.syncServiceVisibility()
	log.Println("[MainWindow] Initializing shortcuts...")
	mw.initShortcuts()
	mw.syncTTSState(session.Config().TTS.Enabled)
	mw.syncLoggingState(session.Config().Logging.Enabled)
	mw.syncBotState(session.Config().Bot.Enabled)
	mw.remoteStatusUnsub = session.AddOnRemoteStatus(func(connected bool, info remote.InfoResponse, lastErr string) {
		rc := session.RemoteConfig()
		if !rc.Enabled || strings.TrimSpace(rc.EndpointURL) == "" {
			return
		}
		fyne.Do(func() {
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
		})
	})
	mw.refreshRemoteStatusPill()
	log.Println("[MainWindow] Setting window content...")

	uiRenderMu.Lock()
	defer uiRenderMu.Unlock()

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

	var cleanupStarted atomic.Bool
	cleanup := func() {
		if !cleanupStarted.CompareAndSwap(false, true) {
			return
		}
		log.Println("[MainWindow] Close requested, shutting down subsystems...")
		mw.windowGeomMu.Lock()
		if mw.windowSaveTimer != nil {
			mw.windowSaveTimer.Stop()
			mw.windowSaveTimer = nil
		}
		mw.windowGeomMu.Unlock()
		mw.volumeMu.Lock()
		if mw.volumeSaveTimer != nil {
			mw.volumeSaveTimer.Stop()
			mw.volumeSaveTimer = nil
		}
		mw.volumeMu.Unlock()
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

	mw.performQuit = func() {
		if !closeRequested.CompareAndSwap(false, true) {
			return
		}
		if !mw.hiddenInTray.Load() {
			mw.persistWindowGeometry()
		}
		if mw.pluginStatusUnsub != nil {
			mw.pluginStatusUnsub()
			mw.pluginStatusUnsub = nil
		}
		if mw.remoteStatusUnsub != nil {
			mw.remoteStatusUnsub()
			mw.remoteStatusUnsub = nil
		}
		mw.closeAllPluginTabs()
		if mw.dashboardTab != nil {
			mw.dashboardTab.Close()
		}
		if mw.chatLogsTab != nil {
			mw.chatLogsTab.Close()
		}
		if mw.settingsTab != nil {
			mw.settingsTab.Close()
		}
		w.Hide()

		timeout := mainWindowCloseTimeout
		watchdogTimeout := mainWindowQuitWatchdogTimeout
		forceExitFn := mainWindowForceExit
		runWatchdog := !testing.Testing() || enableForceExitWatchdogInTest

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
		if mw.dashboardTab != nil {
			mw.dashboardTab.Close()
		}
		if mw.chatLogsTab != nil {
			mw.chatLogsTab.Close()
		}
		if mw.settingsTab != nil {
			mw.settingsTab.Close()
		}
		cleanup()
	})

	mw.startStartupSchemaRegressionCheck()
	mw.startStartupUpdateCheck()

	return mw
}

func (mw *MainWindow) startStartupSchemaRegressionCheck() {
	if testing.Testing() || mw.Session == nil {
		return
	}
	CheckAndOfferSchemaDowngradeRestore(mw.Window, mw.Session, func(newCfg *config.Config, dbRestored bool) {
		if mw.settingsTab != nil {
			if newCfg != nil {
				mw.settingsTab.cfg = newCfg.Clone()
			}
			mw.settingsTab.SyncFromConfig()
		}
		if mw.viewersTab != nil {
			mw.viewersTab.Refresh()
		}
		if mw.chatLogsTab != nil {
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
	if testing.Testing() || mw.Session == nil {
		return
	}
	cfg := mw.Session.Config()
	if cfg == nil || !cfg.Update.CheckOnStartup {
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()

		checker := NewTownCrierUpdater()
		rel, isNewer, err := checker.CheckLatest(ctx, AppVersion)
		if err != nil || !isNewer || rel == nil {
			return
		}

		fyne.Do(func() {
			mw.pendingRelease = rel
			if mw.updateBtn != nil {
				mw.updateBtn.SetText("Update v" + rel.Version)
				mw.updateBtn.Show()
			}
			if mw.headerBar != nil {
				mw.headerBar.Refresh()
			}
			mw.SetStatus("Update available: TownCrier v" + rel.Version + " — click 'Update' in the top bar.")

			// Never interrupt an active broadcast with a modal update dialog
			if mw.Session.IsStreamLive() {
				return
			}
			curCfg := mw.Session.Config()
			if curCfg != nil && curCfg.Update.SkippedVersion == rel.Version {
				return
			}
			ShowTownCrierUpdateDialog(mw.Window, mw.Session, rel)
		})
	}()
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
			fyne.Do(func() {
				mw.syncPanicUI(paused, panicked)
			})
		})
		q.SetOnMicGateStateChanged(func(_ bool) {
			fyne.Do(func() {
				uiRenderMu.Lock()
				defer uiRenderMu.Unlock()
				if mw.dashboardTab != nil {
					mw.dashboardTab.SyncQueueState(q.IsPaused(), q.IsPanicked())
				}
			})
		})
	}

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
			widget.NewSeparator(),
			container.NewPadded(statusRow),
		),
	)
}

// SetStatus updates the persistent bottom status bar across all tabs.
func (mw *MainWindow) SetStatus(msg string) {
	fyne.Do(func() {
		if mw.statusLabel != nil {
			mw.statusLabel.SetText(msg)
		}
	})
}

func (mw *MainWindow) openRemoteProcessingSettings() {
	mw.SelectTab(TabIndexSettings)
	if mw.settingsTab != nil {
		mw.settingsTab.OpenRemoteProcessingTab()
	}
}

func (mw *MainWindow) refreshRemoteStatusPill() {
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

	if mw.remotePillDot != nil && dotRes != nil && mw.remotePillDot.Resource != dotRes {
		mw.remotePillDot.Resource = dotRes
		mw.remotePillDot.Refresh()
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
	hk := mw.Session.Config().Safety.PanicHotkey
	if hk == "" {
		return "Ctrl+Shift+M"
	}
	return hk
}

func (mw *MainWindow) currentModeToggleHotkeyLabel() string {
	hk := mw.Session.Config().Safety.ModeToggleHotkey
	if hk == "" {
		return config.DefaultModeToggleHotkey
	}
	return hk
}

func (mw *MainWindow) initViews() {
	cfg := mw.Session.Config()
	player := mw.Session.Player()
	engine := mw.Session.Engine()

	mw.dashboardTab = NewDashboardView(mw.Window, mw.Session)
	mw.dashboardTab.SetStatusHandler(mw.SetStatus)
	mw.twitchTab = NewTwitchTabView(mw.Window, mw.Session)
	mw.twitchTab.SetStatusHandler(func(msg string) {
		mw.SetStatus(msg)
		mw.updatePlatformBadge("twitch", "", "")
		if mw.settingsTab != nil {
			mw.settingsTab.RefreshGeneralSummary()
		}
	})
	mw.youtubeTab = NewYouTubeTabView(mw.Window, mw.Session)
	mw.youtubeTab.SetStatusHandler(func(msg string) {
		mw.SetStatus(msg)
		mw.updatePlatformBadge("youtube", "", "")
		if mw.settingsTab != nil {
			mw.settingsTab.RefreshGeneralSummary()
		}
	})
	mw.tiktokTab = NewTikTokTabView(mw.Window, mw.Session)
	mw.tiktokTab.SetStatusHandler(func(msg string) {
		mw.SetStatus(msg)
		mw.updatePlatformBadge("tiktok", "", "")
		if mw.settingsTab != nil {
			mw.settingsTab.RefreshGeneralSummary()
		}
	})
	mw.kickTab = NewKickTabView(mw.Window, mw.Session)
	mw.kickTab.SetStatusHandler(func(msg string) {
		mw.SetStatus(msg)
		mw.updatePlatformBadge("kick", "", "")
		if mw.settingsTab != nil {
			mw.settingsTab.RefreshGeneralSummary()
		}
	})
	mw.viewersTab = NewViewersTabView(mw.Window, mw.Session)
	mw.viewersTab.SetStatusHandler(mw.SetStatus)
	mw.chatLogsTab = NewLogsView(mw.Window, mw.Session)
	mw.chatLogsTab.SetStatusHandler(mw.SetStatus)
	mw.chatLogsTab.SetOnAssignVoice(func(platform, username string) {
		mw.viewersTab.Refresh()
	})
	mw.dashboardTab.SetOnAssignVoice(func(platform, username string) {
		mw.viewersTab.Refresh()
	})
	mw.settingsTab = NewSettingsView(mw.Window, cfg, player, engine)
	mw.settingsTab.SetSession(mw.Session)
	mw.settingsTab.SetStatusHandler(mw.SetStatus)
	mw.settingsTab.SetTooltipShower(mw.showTooltipForObject)
	mw.settingsTab.SetOnAssignVoice(func(platform, username string) {
		mw.viewersTab.Refresh()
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
		fyne.Do(func() {
			if mw.settingsTab != nil {
				mw.settingsTab.SyncFromConfig()
			}
		})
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
		if mw.chatLogsTab != nil {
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
		if mw.chatLogsTab != nil {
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
		if mw.chatLogsTab != nil {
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
		if mw.chatLogsTab != nil {
			mw.chatLogsTab.refreshLiveLogCards()
		}
	})
	mw.chatLogsTab.SetOnLiveLogsChanged(func() {
		if mw.settingsTab != nil {
			mw.settingsTab.RefreshChatOverlayPresets()
		}
		if mw.dashboardTab != nil {
			mw.dashboardTab.SyncLiveLogPreset()
		}
	})
	mw.settingsTab.SetRemoteChangedHandler(func() {
		fyne.Do(mw.refreshRemoteStatusPill)
	})
	mw.settingsTab.SetModelsChangedHandler(func() {
		if mw.settingsTab != nil {
			mw.settingsTab.RefreshVoices()
		}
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
		if mw.viewersTab != nil {
			mw.viewersTab.Refresh()
		}
	})
	mw.settingsTab.SetBackupAppliedHandler(func(restoredCfg *config.Config, dbRestored bool) {
		if restoredCfg != nil {
			DefaultEmoteCache().SetAnimationEnabled(restoredCfg.Logging.AnimateEmotes)
		}
		if mw.viewersTab != nil {
			mw.viewersTab.Refresh()
		}
		if mw.chatLogsTab != nil {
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
	mw.botTab = NewBotTabView(mw.Window, mw.Session, mw.SetStatus)
	mw.botTab.SetTooltipShower(mw.showTooltipForObject)
	mw.botTab.SetOnConfigChanged(func() {
		if mw.settingsTab != nil {
			mw.settingsTab.SyncFromConfig()
		}
	})

	mw.dashboardObj = mw.dashboardTab.Build()
	// BotTabView is lazy-built on first TabIndexBot selection so startup avoids measuring
	// user-configured Bot rewards/scripts (and any emoji fallback fonts in them).
	mw.viewersObj = newWidthClampContainer(mw.viewersTab.Build())
	mw.chatLogsObj = newWidthClampContainer(mw.chatLogsTab.Build())
	mw.settingsObj = mw.settingsTab.Build()

	mw.contentContainer = container.NewStack(
		mw.dashboardObj,
		mw.viewersObj,
		mw.chatLogsObj,
		mw.settingsObj,
	)

	mw.dashboardBtn = widget.NewButtonWithIcon("Dashboard", theme.HomeIcon(), func() { mw.SelectTab(TabIndexDashboard) })
	mw.botBtn = widget.NewButtonWithIcon("Bot", resTabBot, func() { mw.SelectTab(TabIndexBot) })
	mw.viewersBtn = widget.NewButtonWithIcon("Viewers", theme.AccountIcon(), func() { mw.SelectTab(TabIndexViewers) })
	mw.logsBtn = widget.NewButtonWithIcon("Logs", theme.DocumentIcon(), func() { mw.SelectTab(TabIndexLogs) })
	mw.settingsBtn = widget.NewButtonWithIcon("Settings", theme.SettingsIcon(), func() { mw.SelectTab(TabIndexSettings) })

	mw.SelectTab(TabIndexDashboard)
	mw.initPluginTabs()
}

func (mw *MainWindow) isBotTabBuilt() bool {
	if mw == nil || mw.botTab == nil {
		return false
	}
	uiRenderMu.Lock()
	built := mw.botObj != nil
	uiRenderMu.Unlock()
	return built
}

func (mw *MainWindow) ensureBotTabBuilt() bool {
	if mw == nil || mw.botTab == nil {
		return false
	}
	mw.botBuildMu.Lock()
	defer mw.botBuildMu.Unlock()
	uiRenderMu.Lock()
	needBuild := mw.botObj == nil
	uiRenderMu.Unlock()
	if !needBuild {
		return false
	}
	built := mw.botTab.Build()
	uiRenderMu.Lock()
	defer uiRenderMu.Unlock()
	if mw.botObj != nil {
		return false
	}
	mw.botObj = built
	if mw.contentContainer != nil && built != nil {
		mw.contentContainer.Objects = append(mw.contentContainer.Objects, built)
	}
	return true
}

// SelectTab activates the specified main view (Dashboard, Bot, Viewers, Logs, or Settings).
func (mw *MainWindow) SelectTab(index int) {
	if index != TabIndexSettings && mw.settingsTab != nil {
		mw.settingsTab.DismissSearch()
	}
	if mw.dashboardTab != nil {
		mw.dashboardTab.SetTabActive(index == TabIndexDashboard)
	}
	if mw.chatLogsTab != nil {
		mw.chatLogsTab.SetTabActive(index == TabIndexLogs)
	}
	justBuiltBot := false
	if index == TabIndexBot {
		justBuiltBot = mw.ensureBotTabBuilt()
	}

	uiRenderMu.Lock()
	mw.activePluginViewID = ""
	mw.currentTab = index

	if mw.dashboardObj != nil {
		mw.dashboardObj.Hide()
	}
	if mw.botObj != nil {
		mw.botObj.Hide()
	}
	if mw.viewersObj != nil {
		mw.viewersObj.Hide()
	}
	if mw.chatLogsObj != nil {
		mw.chatLogsObj.Hide()
	}
	if mw.settingsObj != nil {
		mw.settingsObj.Hide()
	}

	if mw.dashboardBtn != nil {
		mw.dashboardBtn.Importance = widget.MediumImportance
	}
	if mw.botBtn != nil {
		mw.botBtn.Importance = widget.MediumImportance
	}
	if mw.viewersBtn != nil {
		mw.viewersBtn.Importance = widget.MediumImportance
	}
	if mw.logsBtn != nil {
		mw.logsBtn.Importance = widget.MediumImportance
	}
	if mw.settingsBtn != nil {
		mw.settingsBtn.Importance = widget.MediumImportance
	}

	switch index {
	case TabIndexDashboard:
		if mw.dashboardObj != nil {
			mw.dashboardObj.Show()
		}
		if mw.dashboardBtn != nil {
			mw.dashboardBtn.Importance = widget.HighImportance
		}
	case TabIndexBot:
		if mw.botObj != nil {
			mw.botObj.Show()
		}
		if mw.botBtn != nil {
			mw.botBtn.Importance = widget.HighImportance
		}
	case TabIndexViewers:
		if mw.viewersObj != nil {
			mw.viewersObj.Show()
		}
		if mw.viewersBtn != nil {
			mw.viewersBtn.Importance = widget.HighImportance
		}
	case TabIndexLogs:
		if mw.chatLogsObj != nil {
			mw.chatLogsObj.Show()
		}
		if mw.logsBtn != nil {
			mw.logsBtn.Importance = widget.HighImportance
		}
	case TabIndexSettings:
		if mw.settingsObj != nil {
			mw.settingsObj.Show()
		}
		if mw.settingsBtn != nil {
			mw.settingsBtn.Importance = widget.HighImportance
		}
	}

	if mw.dashboardBtn != nil {
		mw.dashboardBtn.Refresh()
	}
	if mw.botBtn != nil {
		mw.botBtn.Refresh()
	}
	if mw.viewersBtn != nil {
		mw.viewersBtn.Refresh()
	}
	if mw.logsBtn != nil {
		mw.logsBtn.Refresh()
	}
	if mw.settingsBtn != nil {
		mw.settingsBtn.Refresh()
	}
	if mw.contentContainer != nil {
		mw.contentContainer.Refresh()
	}
	mw.syncPluginTabVisibilityAndHighlight()
	uiRenderMu.Unlock()

	switch index {
	case TabIndexBot:
		if !justBuiltBot && mw.isBotTabBuilt() {
			mw.botTab.Refresh()
		}
	case TabIndexViewers:
		if mw.viewersTab != nil {
			mw.viewersTab.Refresh()
		}
	case TabIndexLogs:
		if mw.chatLogsTab != nil {
			mw.chatLogsTab.OnTabSelected()
		}
	case TabIndexSettings:
		if mw.settingsTab != nil {
			mw.settingsTab.SyncFromConfig()
		}
	}
}

func (mw *MainWindow) syncServiceVisibility() {
	uiRenderMu.Lock()
	defer uiRenderMu.Unlock()

	cfg := mw.Session.Config()

	twitchCfg, hasTwitch := cfg.Platforms["twitch"]
	twitchVisible := !hasTwitch || twitchCfg.EverEnabled || twitchCfg.Enabled

	ytCfg, hasYT := cfg.Platforms["youtube"]
	ytVisible := !hasYT || ytCfg.EverEnabled || ytCfg.Enabled

	ttCfg, hasTT := cfg.Platforms["tiktok"]
	ttVisible := !hasTT || ttCfg.EverEnabled || ttCfg.Enabled

	kickCfg, hasKick := cfg.Platforms["kick"]
	kickVisible := !hasKick || kickCfg.EverEnabled || kickCfg.Enabled

	if mw.settingsTab != nil {
		mw.settingsTab.SyncPlatformTabVisibility()
	}

	if mw.twitchStatusDot != nil {
		if twitchVisible {
			mw.twitchStatusDot.Show()
		} else {
			mw.twitchStatusDot.Hide()
		}
	}
	if mw.youtubeStatusDot != nil {
		if ytVisible {
			mw.youtubeStatusDot.Show()
		} else {
			mw.youtubeStatusDot.Hide()
		}
	}
	if mw.tiktokStatusDot != nil {
		if ttVisible {
			mw.tiktokStatusDot.Show()
		} else {
			mw.tiktokStatusDot.Hide()
		}
	}
	if mw.kickStatusDot != nil {
		if kickVisible {
			mw.kickStatusDot.Show()
		} else {
			mw.kickStatusDot.Hide()
		}
	}
	mw.updatePlatformBadgeLocked("twitch", "", "")
	mw.updatePlatformBadgeLocked("youtube", "", "")
	mw.updatePlatformBadgeLocked("tiktok", "", "")
	mw.updatePlatformBadgeLocked("kick", "", "")
	if mw.headerBar != nil {
		mw.headerBar.Refresh()
	}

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

func (mw *MainWindow) initHeader() {
	cfg := mw.Session.Config()

	// Platform indicators
	twitchDot, twitchTip := mw.resolvePlatformStatus("twitch", "", "")
	mw.twitchStatusDot = newPlatformConnectionBadge(
		"Twitch",
		resPlatformTwitch,
		twitchDot,
		twitchTip,
		mw.showTooltipForObject,
		func() {
			mw.SelectTab(TabIndexSettings)
			if mw.settingsTab != nil {
				mw.settingsTab.SelectPlatformTab("twitch")
			}
		},
	)

	mw.Session.SetOnTwitchStatus(func(status string, detail string) {
		if mw.twitchTab != nil {
			mw.twitchTab.UpdateStatus(status, detail)
		}
		mw.updatePlatformBadge("twitch", status, detail)
	})

	ytDot, ytTip := mw.resolvePlatformStatus("youtube", "", "")
	mw.youtubeStatusDot = newPlatformConnectionBadge(
		"YouTube",
		resPlatformYouTube,
		ytDot,
		ytTip,
		mw.showTooltipForObject,
		func() {
			mw.SelectTab(TabIndexSettings)
			if mw.settingsTab != nil {
				mw.settingsTab.SelectPlatformTab("youtube")
			}
		},
	)

	mw.Session.SetOnYouTubeStatus(func(status string, detail string) {
		if mw.youtubeTab != nil {
			mw.youtubeTab.UpdateStatus(status, detail)
		}
		mw.updatePlatformBadge("youtube", status, detail)
	})

	ttDot, ttTip := mw.resolvePlatformStatus("tiktok", "", "")
	mw.tiktokStatusDot = newPlatformConnectionBadge(
		"TikTok",
		resPlatformTikTok,
		ttDot,
		ttTip,
		mw.showTooltipForObject,
		func() {
			mw.SelectTab(TabIndexSettings)
			if mw.settingsTab != nil {
				mw.settingsTab.SelectPlatformTab("tiktok")
			}
		},
	)

	mw.Session.SetOnTikTokStatus(func(status string, detail string) {
		if mw.tiktokTab != nil {
			mw.tiktokTab.UpdateStatus(status, detail)
		}
		mw.updatePlatformBadge("tiktok", status, detail)
	})

	kickDot, kickTip := mw.resolvePlatformStatus("kick", "", "")
	mw.kickStatusDot = newPlatformConnectionBadge(
		"Kick",
		resPlatformKick,
		kickDot,
		kickTip,
		mw.showTooltipForObject,
		func() {
			mw.SelectTab(TabIndexSettings)
			if mw.settingsTab != nil {
				mw.settingsTab.SelectPlatformTab("kick")
			}
		},
	)

	mw.Session.SetOnKickStatus(func(status string, detail string) {
		if mw.kickTab != nil {
			mw.kickTab.UpdateStatus(status, detail)
		}
		mw.updatePlatformBadge("kick", status, detail)
	})

	// Master volume slider
	vol := cfg.Audio.Volume
	if vol <= 0 {
		vol = 1.0
	}
	volLabel := widget.NewLabelWithStyle(fmt.Sprintf("Vol: %d%%", int(vol*100)), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	mw.volumeSlider = widget.NewSlider(0, 100)
	mw.volumeSlider.SetValue(float64(vol * 100))
	var syncingVolumeSlider bool
	mw.volumeSlider.OnChanged = func(val float64) {
		gain := float32(val / 100.0)
		volLabel.SetText(fmt.Sprintf("Vol: %d%%", int(val)))
		if syncingVolumeSlider {
			return
		}
		mw.Session.SetAudioVolume(gain)

		mw.volumeMu.Lock()
		if mw.volumeSaveTimer != nil {
			mw.volumeSaveTimer.Stop()
		}
		mw.volumeSaveTimer = time.AfterFunc(200*time.Millisecond, func() {
			_ = mw.Session.PersistVolume(gain)
			if wsSrv := mw.Session.WSServer(); wsSrv != nil {
				wsSrv.BroadcastState()
			}
		})
		mw.volumeMu.Unlock()
	}
	mw.Session.SetOnVolumeChanged(func(newVol float32) {
		fyne.Do(func() {
			syncingVolumeSlider = true
			pct := float64(int(newVol*100 + 0.5))
			volLabel.SetText(fmt.Sprintf("Vol: %d%%", int(pct)))
			mw.volumeSlider.SetValue(pct)
			syncingVolumeSlider = false
		})
	})

	volSliderSpacer := canvas.NewRectangle(color.Transparent)
	volSliderSpacer.SetMinSize(fyne.NewSize(90, 1))
	volContainer := container.NewBorder(nil, nil, volLabel, nil, container.NewStack(volSliderSpacer, mw.volumeSlider))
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
		widget.NewSeparator(),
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
			fyne.Do(mw.refreshMicMuteButton)
		})
	}

	rightSide := container.NewHBox(mw.micMuteBtn, volContainer, mw.reauthBtn, mw.pluginTrustBtn, mw.updateBtn, aboutBtn)

	mw.headerBar = container.NewStack(
		canvas.NewRectangle(colorFooterSurface),
		container.NewVBox(
			container.NewPadded(container.NewHBox(mw.leftSide, layout.NewSpacer(), rightSide)),
			widget.NewSeparator(),
		),
	)
	mw.applyBotTabVisibility(cfg.Bot.Enabled)
	mw.syncPluginMainTabs()
	mw.initPermissionNotifications()
}

func (mw *MainWindow) initPermissionNotifications() {
	mw.refreshPermissionBadge()
	if mw.Session == nil {
		return
	}
	onAuth := func() {
		mw.reauthDismissed = false
		if fyne.CurrentApp() != nil {
			fyne.Do(mw.refreshPermissionBadge)
		}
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
			mw.SelectTab(TabIndexSettings)
			if mw.settingsTab != nil {
				mw.settingsTab.SelectPlatformTab(notice.Platform)
			}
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
	pluginUUID string
	viewID     string
	title      string
	iconName   string
	host       *PluginTabHost
	obj        fyne.CanvasObject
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
		fyne.Do(mw.syncPluginMainTabs)
	})
	mw.syncPluginMainTabs()
}

func (mw *MainWindow) closeAllPluginTabs() {
	for _, pt := range mw.pluginTabs {
		if pt.host != nil {
			pt.host.Close()
		}
	}
	clear(mw.pluginTabs)
	mw.pluginTabsOrder = nil
}

// SelectPluginView activates a mounted plugin main tab by key ("<uuid>:<view_id>").
func (mw *MainWindow) SelectPluginView(key string) {
	mw.currentTab = -1
	mw.activePluginViewID = key
	if mw.dashboardTab != nil {
		mw.dashboardTab.SetTabActive(false)
	}
	if mw.chatLogsTab != nil {
		mw.chatLogsTab.SetTabActive(false)
	}
	for _, o := range []fyne.CanvasObject{mw.dashboardObj, mw.botObj, mw.viewersObj, mw.chatLogsObj, mw.settingsObj} {
		if o != nil {
			o.Hide()
		}
	}
	for _, b := range []*widget.Button{mw.dashboardBtn, mw.botBtn, mw.viewersBtn, mw.logsBtn, mw.settingsBtn} {
		if b != nil {
			b.Importance = widget.MediumImportance
			b.Refresh()
		}
	}
	mw.syncPluginTabVisibilityAndHighlight()
	if mw.contentContainer != nil {
		mw.contentContainer.Refresh()
	}
}

func (mw *MainWindow) syncPluginTabVisibilityAndHighlight() {
	for _, key := range mw.pluginTabsOrder {
		pt := mw.pluginTabs[key]
		if pt == nil {
			continue
		}
		active := mw.activePluginViewID != "" && mw.activePluginViewID == key
		if pt.obj != nil {
			if active {
				pt.obj.Show()
			} else {
				pt.obj.Hide()
			}
		}
		if pt.btn != nil {
			if active {
				pt.btn.Importance = widget.HighImportance
			} else {
				pt.btn.Importance = widget.MediumImportance
			}
			pt.btn.Refresh()
		}
	}
}

func (mw *MainWindow) syncPluginMainTabs() {
	if mw.Session == nil || mw.Session.PluginManager() == nil || mw.contentContainer == nil || mw.pluginNavBox == nil {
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
			// Keep already-mounted crashed views so user sees isolated Restart / View Logs banner,
			// unless intentionally disabled or untrusted.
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
			if pt.obj != nil {
				mw.contentContainer.Remove(pt.obj)
			}
			if pt.host != nil {
				pt.host.Close()
			}
			delete(mw.pluginTabs, key)
			if mw.activePluginViewID == key {
				mw.SelectTab(TabIndexDashboard)
			}
		}
	}

	var order []string
	var navObjs []fyne.CanvasObject
	var overflow []*mountedPluginMainTab

	for i, wv := range desired {
		pt := mw.pluginTabs[wv.key]
		if pt == nil {
			title := strings.TrimSpace(wv.desc.GetTitle())
			if title == "" {
				title = wv.pluginName
			}
			host := NewPluginTabHost(mgr, mw.Window, mw.pluginImageCache, wv.pluginUUID, wv.pluginName, wv.desc.GetId(), mw.SetStatus)
			wrapped := newWidthClampContainer(host.Root())
			wrapped.Hide()
			mw.contentContainer.Add(wrapped)

			keyCopy := wv.key
			iconRes := resolvePluginIcon(wv.desc.GetIconName())
			var btn *widget.Button
			if iconRes != nil {
				btn = widget.NewButtonWithIcon(title, iconRes, func() { mw.SelectPluginView(keyCopy) })
			} else {
				btn = widget.NewButton(title, func() { mw.SelectPluginView(keyCopy) })
			}

			pt = &mountedPluginMainTab{
				key:        wv.key,
				pluginUUID: wv.pluginUUID,
				viewID:     wv.desc.GetId(),
				title:      title,
				iconName:   wv.desc.GetIconName(),
				host:       host,
				obj:        wrapped,
				btn:        btn,
			}
			mw.pluginTabs[wv.key] = pt
		}
		order = append(order, wv.key)
		if i < maxInlinePluginTabs {
			navObjs = append(navObjs, pt.btn)
		} else {
			overflow = append(overflow, pt)
		}
	}
	mw.pluginTabsOrder = order

	if len(overflow) > 0 {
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

	mw.pluginNavBox.Objects = navObjs
	if len(navObjs) == 0 {
		mw.pluginNavBox.Hide()
	} else {
		mw.pluginNavBox.Show()
	}
	mw.pluginNavBox.Refresh()
	mw.syncPluginTabVisibilityAndHighlight()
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

func (mw *MainWindow) triggerTogglePanic() {
	if mw.Session != nil && !mw.Session.Config().TTS.Enabled {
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
	fyne.Do(func() {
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
			mw.settingsTab.SyncTTSState(enabled)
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
	})
}

func (mw *MainWindow) syncLoggingState(enabled bool) {
	fyne.Do(func() {
		if mw.logsBtn != nil {
			if enabled {
				mw.logsBtn.Show()
			} else {
				mw.logsBtn.Hide()
			}
		}
		if !enabled && mw.currentTab == TabIndexLogs {
			mw.SelectTab(TabIndexDashboard)
		}
		if mw.chatLogsTab != nil {
			mw.chatLogsTab.SyncLoggingState(enabled)
		}
		if mw.dashboardTab != nil {
			mw.dashboardTab.SyncLoggingState(enabled)
		}
		if mw.settingsTab != nil {
			mw.settingsTab.SyncLoggingState(enabled)
		}
	})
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
		mw.SelectTab(TabIndexDashboard)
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
	fyne.Do(func() {
		mw.applyBotTabVisibility(enabled)
	})
}

func (mw *MainWindow) syncPanicUI(paused, panicked bool) {
	uiRenderMu.Lock()
	defer uiRenderMu.Unlock()

	hk := mw.currentHotkeyLabel()
	if mw.panicBtn != nil {
		if panicked {
			mw.panicBtn.SetText(fmt.Sprintf("PANIC MUTED — Click or %s to Unmute", hk))
			mw.panicBtn.SetIcon(theme.VolumeMuteIcon())
			mw.panicBtn.Importance = widget.WarningImportance
		} else {
			mw.panicBtn.SetText(fmt.Sprintf("PANIC MUTE (Esc / %s)", hk))
			mw.panicBtn.SetIcon(theme.MediaStopIcon())
			mw.panicBtn.Importance = widget.DangerImportance
		}
		mw.panicBtn.Refresh()
	}
	if mw.trayPanicItem != nil {
		if panicked {
			mw.trayPanicItem.Label = "Unmute Panic"
		} else {
			mw.trayPanicItem.Label = "Panic Mute"
		}
		if mw.trayMenu != nil {
			mw.trayMenu.Refresh()
		}
	}
	if mw.dashboardTab != nil {
		mw.dashboardTab.SyncQueueState(paused, panicked)
	}
}

func (mw *MainWindow) triggerCycleTTSMode() {
	if mw.Session == nil || !mw.Session.Config().TTS.Enabled {
		return
	}
	nextMode := mw.Session.CycleTTSOutputMode()
	mw.syncTTSModeUI(nextMode, mw.Session.IsTTSSpeakingActive(), mw.Session.IsUserIdle())
	mw.SetStatus(fmt.Sprintf("TTS Output Mode switched to %s (%s)", FormatTTSOutputModeLabel(nextMode), mw.currentModeToggleHotkeyLabel()))
}

func (mw *MainWindow) syncTTSModeUI(mode string, speakingActive bool, userIdle bool) {
	if mw.dashboardTab != nil {
		mw.dashboardTab.SyncTTSModeState(mode, speakingActive, userIdle)
	}
	if mw.settingsTab != nil {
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
		fyne.Do(func() {
			mw.triggerTogglePanic()
		})
	})

	if err := mw.ApplyPanicHotkey(mw.currentHotkeyLabel()); err != nil {
		log.Printf("[MainWindow] Warning: failed to register global panic hotkey: %v", err)
	}

	// 3. System-wide global TTS Mode Toggle hotkey + in-window shortcut
	mw.modeHotkeyMgr = NewGlobalHotkeyManagerWithID(HotkeyIDModeToggle, func() {
		fyne.Do(func() {
			mw.triggerCycleTTSMode()
		})
	})

	if err := mw.ApplyModeToggleHotkey(mw.currentModeToggleHotkeyLabel()); err != nil {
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
	cfg := mw.Session.Config()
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
	mw.updatePlatformBadgeInternal(platform, status, detail, true)
}

func (mw *MainWindow) updatePlatformBadgeLocked(platform, status, detail string) {
	mw.updatePlatformBadgeInternal(platform, status, detail, false)
}

func (mw *MainWindow) updatePlatformBadgeInternal(platform, status, detail string, lockRender bool) {
	mw.statusMu.Lock()
	if mw.platformStatuses == nil {
		mw.platformStatuses = make(map[string]platformStatusState)
	}
	if status != "" || detail != "" {
		mw.platformStatuses[platform] = platformStatusState{status: status, detail: detail}
	}
	current := mw.platformStatuses[platform]
	mw.statusMu.Unlock()

	dot, tip := mw.resolvePlatformStatus(platform, current.status, current.detail)
	streamCount := 0
	if platform == "youtube" && dot == "green" && mw.Session != nil && mw.Session.YouTubeConnector() != nil {
		streams := mw.Session.YouTubeConnector().ActiveStreams()
		streamCount = len(streams)
		tip = formatYouTubeStreamsTooltip(tip, streams)
	}

	applyBadge := func() {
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

	if !lockRender {
		applyBadge()
		return
	}

	fyne.Do(func() {
		uiRenderMu.Lock()
		defer uiRenderMu.Unlock()
		applyBadge()
	})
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

	mw.windowGeomMu.Lock()
	if !maximized {
		wInt := int(math.Round(float64(sz.Width)))
		hInt := int(math.Round(float64(sz.Height)))
		if wInt >= config.MinWindowWidth && hInt >= config.MinWindowHeight {
			mw.lastNormalW = wInt
			mw.lastNormalH = hInt
		}
	}
	if !testing.Testing() {
		if mw.windowSaveTimer != nil {
			mw.windowSaveTimer.Stop()
		}
		mw.windowSaveTimer = time.AfterFunc(500*time.Millisecond, func() {
			fyne.Do(mw.persistWindowGeometry)
		})
	}
	mw.windowGeomMu.Unlock()
}

func (mw *MainWindow) persistWindowGeometry() {
	if mw == nil || mw.Session == nil || mw.Window == nil || mw.hiddenInTray.Load() {
		return
	}
	maximized := isWindowMaximized(mw.Window)
	mw.windowGeomMu.Lock()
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
	mw.windowGeomMu.Unlock()
	_ = mw.Session.SaveWindowGeometry(saveW, saveH, maximized)
}
