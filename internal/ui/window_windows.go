//go:build windows

package ui

import (
	"unsafe"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver"
)

var (
	procIsZoomed            = user32.NewProc("IsZoomed")
	procIsIconic            = user32.NewProc("IsIconic")
	procShowWindow          = user32.NewProc("ShowWindow")
	procGetClientRect       = user32.NewProc("GetClientRect")
	procBringWindowToTop    = user32.NewProc("BringWindowToTop")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procSetWindowPos        = user32.NewProc("SetWindowPos")
)

const (
	swNormal      uintptr = 1
	swMaximize    uintptr = 3
	swShow        uintptr = 5
	swRestore     uintptr = 9
	hwndTopMost           = ^uintptr(0)
	hwndNoTopMost         = ^uintptr(1)
	swpNoSize     uintptr = 0x0001
	swpNoMove     uintptr = 0x0002
	swpShowWindow uintptr = 0x0040
)

type winRect struct {
	Left, Top, Right, Bottom int32
}

func getWin32Handle(w fyne.Window) uintptr {
	if w == nil {
		return 0
	}
	nw, ok := w.(driver.NativeWindow)
	if !ok {
		return 0
	}
	var hwnd uintptr
	nw.RunNative(func(ctx any) {
		if winCtx, ok := ctx.(driver.WindowsWindowContext); ok {
			hwnd = winCtx.HWND
		}
	})
	return hwnd
}

func isWindowMaximized(w fyne.Window) bool {
	hwnd := getWin32Handle(w)
	if hwnd == 0 {
		return false
	}
	ret, _, _ := procIsZoomed.Call(hwnd)
	return ret != 0
}

func restoreMaximizedWindow(w fyne.Window) {
	hwnd := getWin32Handle(w)
	if hwnd == 0 {
		return
	}
	// Reset and re-maximize so Win32 snaps the window back to the monitor work area
	// after GLFW's RescaleContext SetSize call, and sync Fyne's canvas to the client rect.
	_, _, _ = procShowWindow.Call(hwnd, swNormal)
	_, _, _ = procShowWindow.Call(hwnd, swMaximize)

	var rc winRect
	if ret, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); ret != 0 {
		clientW := float32(rc.Right - rc.Left)
		clientH := float32(rc.Bottom - rc.Top)
		sc := w.Canvas().Scale()
		if clientW > 0 && clientH > 0 && sc > 0 {
			if cr, ok := w.Canvas().(interface{ Resize(fyne.Size) }); ok {
				cr.Resize(fyne.NewSize(clientW/sc, clientH/sc))
			}
		}
	}
}

func maximizeWindow(w fyne.Window) {
	hwnd := getWin32Handle(w)
	if hwnd == 0 {
		return
	}
	_, _, _ = procShowWindow.Call(hwnd, swMaximize)

	var rc winRect
	if ret, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); ret != 0 {
		clientW := float32(rc.Right - rc.Left)
		clientH := float32(rc.Bottom - rc.Top)
		sc := w.Canvas().Scale()
		if clientW > 0 && clientH > 0 && sc > 0 {
			if cr, ok := w.Canvas().(interface{ Resize(fyne.Size) }); ok {
				cr.Resize(fyne.NewSize(clientW/sc, clientH/sc))
			}
		}
	}
}

func bringHWNDToForeground(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
	} else if zoomed, _, _ := procIsZoomed.Call(hwnd); zoomed != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swMaximize)
	} else {
		_, _, _ = procShowWindow.Call(hwnd, swShow)
	}

	_, _, _ = procBringWindowToTop.Call(hwnd)
	if fg, _, _ := procSetForegroundWindow.Call(hwnd); fg != 0 {
		return
	}

	// Fallback when Windows' foreground lock rejects SetForegroundWindow:
	// temporarily lift the window in Z-order without AttachThreadInput hang risk.
	flags := swpNoMove | swpNoSize | swpShowWindow
	_, _, _ = procSetWindowPos.Call(hwnd, hwndTopMost, 0, 0, 0, 0, flags)
	_, _, _ = procSetWindowPos.Call(hwnd, hwndNoTopMost, 0, 0, 0, 0, flags)
	_, _, _ = procBringWindowToTop.Call(hwnd)
	_, _, _ = procSetForegroundWindow.Call(hwnd)
}

func bringWindowToForeground(w fyne.Window) {
	if w == nil {
		return
	}
	hwnd := getWin32Handle(w)
	if hwnd == 0 {
		w.RequestFocus()
		return
	}
	bringHWNDToForeground(hwnd)
}

// BringWindowToForeground promotes the given Fyne window to the front on Windows.
func BringWindowToForeground(w fyne.Window) {
	bringWindowToForeground(w)
}
