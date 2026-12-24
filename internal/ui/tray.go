package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/systray"
)

// MainWindowTitle is the application window title and system tray tooltip for TownCrier.
const MainWindowTitle = "TownCrier"

var (
	setSystemTrayOnTappedFunc = systray.SetOnTapped
	setSystemTrayTooltipFunc  = systray.SetTooltip
)

// SetSystemTrayOnTapped registers the desktop tray icon left-click callback.
func SetSystemTrayOnTapped(fn func()) {
	if setSystemTrayOnTappedFunc != nil {
		setSystemTrayOnTappedFunc(fn)
	}
}

// SetSystemTrayTooltip sets the hover tooltip text shown on the desktop system tray icon.
func SetSystemTrayTooltip(tooltip string) {
	if setSystemTrayTooltipFunc != nil {
		setSystemTrayTooltipFunc(tooltip)
	}
}

// KeepInTrayOnClose reports whether closing the main window hides it to the system tray instead of quitting.
func (mw *MainWindow) KeepInTrayOnClose() bool {
	if mw == nil || mw.Session == nil {
		return true
	}
	return mw.Session.ConfigSnapshot().Tray.EffectiveKeepInTrayOnClose()
}

// SetKeepInTrayOnClose persists whether closing the main window keeps TownCrier running in the system tray.
func (mw *MainWindow) SetKeepInTrayOnClose(enabled bool) {
	if mw == nil || mw.Session == nil {
		return
	}
	_ = mw.Session.SaveTrayConfig(enabled, mw.StartMinimizedToTray())
}

// StartMinimizedToTray reports whether TownCrier launches hidden in the system tray without showing the main window.
func (mw *MainWindow) StartMinimizedToTray() bool {
	if mw == nil || mw.Session == nil {
		return false
	}
	return mw.Session.ConfigSnapshot().Tray.StartMinimizedToTray
}

// SetStartMinimizedToTray persists whether TownCrier starts minimized to the system tray.
func (mw *MainWindow) SetStartMinimizedToTray(enabled bool) {
	if mw == nil || mw.Session == nil {
		return
	}
	_ = mw.Session.SaveTrayConfig(mw.KeepInTrayOnClose(), enabled)
}

// SetInitiallyHiddenInTray marks whether the main window started hidden in the tray before ever being shown.
func (mw *MainWindow) SetInitiallyHiddenInTray(hidden bool) {
	if mw == nil {
		return
	}
	mw.hiddenInTray.Store(hidden)
	if mw.tabDeck != nil {
		mw.tabDeck.SetWindowVisible(!hidden)
	}
	if hidden && mw.tasks != nil {
		mw.tasks.CancelKey("window.geometry_save")
	}
}

// ShowAndFocus presents the main window, restores it if minimized, resumes active tab updates, and requests OS focus.
func (mw *MainWindow) ShowAndFocus() {
	if mw == nil || mw.Window == nil {
		return
	}
	mw.hiddenInTray.Store(false)
	mw.Window.Show()
	mw.ApplyPostShowWindowState()
	if mw.tabDeck != nil {
		mw.tabDeck.SetWindowVisible(true)
	}
	mw.Window.RequestFocus()
}

// SetupSystemTray registers the desktop system tray icon, menu, and window-restore handler.
// It must be called on the UI thread with a desktop.App before showing or hiding the window.
func (mw *MainWindow) SetupSystemTray(icon fyne.Resource) bool {
	if mw == nil || mw.fyneApp == nil || mw.Window == nil {
		return false
	}
	desk, ok := mw.fyneApp.(desktop.App)
	if !ok || !mw.isTrayAvailable() {
		return false
	}

	panicLabel := "Panic Mute"
	if mw.Session != nil && mw.Session.IsPanicked() {
		panicLabel = "Unmute Panic"
	}
	panicItem := fyne.NewMenuItem(panicLabel, mw.triggerTogglePanic)
	quitItem := fyne.NewMenuItem("Quit", mw.RequestQuit)
	quitItem.IsQuit = true

	menu := fyne.NewMenu(
		"TownCrier",
		fyne.NewMenuItem("Show TownCrier", mw.ShowAndFocus),
		panicItem,
		fyne.NewMenuItemSeparator(),
		quitItem,
	)

	mw.trayMenu = menu
	mw.trayPanicItem = panicItem

	if icon != nil {
		desk.SetSystemTrayIcon(icon)
	}
	desk.SetSystemTrayWindow(mw.Window)
	desk.SetSystemTrayMenu(menu)
	SetSystemTrayTooltip(MainWindowTitle)
	SetSystemTrayOnTapped(func() {
		if mw.bus != nil {
			mw.bus.Emit(mwShowAndFocusEvent{})
			return
		}
		mw.ShowAndFocus()
	})

	// Re-bind close intercept after SetSystemTrayWindow, which overwrites it with win.Hide.
	mw.Window.SetCloseIntercept(mw.closeIntercept)
	mw.trayRegistered = true
	return true
}

func (mw *MainWindow) isTrayAvailable() bool {
	if mw == nil {
		return false
	}
	check := mw.trayAvailable
	if check == nil {
		check = IsSystemTrayAvailable
	}
	return check()
}

func (mw *MainWindow) canHideToTray() bool {
	return mw != nil && mw.trayRegistered && mw.isTrayAvailable()
}

func (mw *MainWindow) handleCloseRequest() {
	if mw.canHideToTray() && mw.KeepInTrayOnClose() {
		mw.hideToTray()
		return
	}
	if mw.performQuit != nil {
		mw.performQuit()
	}
}

func (mw *MainWindow) hideToTray() {
	if mw == nil || mw.Window == nil {
		return
	}
	if mw.tooltipBubble != nil {
		mw.tooltipBubble.Hide()
	}
	mw.persistWindowGeometry()
	mw.hiddenInTray.Store(true)
	if mw.tabDeck != nil {
		mw.tabDeck.SetWindowVisible(false)
	}
	mw.Window.Hide()
}

// RequestQuit shuts down TownCrier subsystems and closes the application cleanly.
func (mw *MainWindow) RequestQuit() {
	if mw == nil || mw.performQuit == nil {
		return
	}
	mw.performQuit()
}
