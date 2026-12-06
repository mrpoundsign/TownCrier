//go:build windows

package app

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"
)

const (
	errorAlreadyExists      syscall.Errno = 183
	processQueryLimitedInfo uintptr       = 0x1000
	swMaximize              uintptr       = 3
	swShow                  uintptr       = 5
	swRestore               uintptr       = 9
	hwndTopMost                           = ^uintptr(0)
	hwndNoTopMost                         = ^uintptr(1)
	swpNoSize               uintptr       = 0x0001
	swpNoMove               uintptr       = 0x0002
	swpShowWindow           uintptr       = 0x0040
)

var (
	modkernel32                   = syscall.NewLazyDLL("kernel32.dll")
	moduser32                     = syscall.NewLazyDLL("user32.dll")
	procCreateMutex               = modkernel32.NewProc("CreateMutexW")
	procOpenProcess               = modkernel32.NewProc("OpenProcess")
	procQueryFullProcessImageName = modkernel32.NewProc("QueryFullProcessImageNameW")
	procCloseHandle               = modkernel32.NewProc("CloseHandle")

	procEnumWindows              = moduser32.NewProc("EnumWindows")
	procIsWindowVisible          = moduser32.NewProc("IsWindowVisible")
	procGetWindowTextW           = moduser32.NewProc("GetWindowTextW")
	procGetWindowThreadProcessId = moduser32.NewProc("GetWindowThreadProcessId")
	procAllowSetForegroundWindow = moduser32.NewProc("AllowSetForegroundWindow")
	procIsIconic                 = moduser32.NewProc("IsIconic")
	procIsZoomed                 = moduser32.NewProc("IsZoomed")
	procShowWindow               = moduser32.NewProc("ShowWindow")
	procBringWindowToTop         = moduser32.NewProc("BringWindowToTop")
	procSetForegroundWindow      = moduser32.NewProc("SetForegroundWindow")
	procSetWindowPos             = moduser32.NewProc("SetWindowPos")

	focusEnumMu       sync.Mutex
	focusEnumOnce     sync.Once
	focusEnumCallback uintptr
	focusSelfPID      uint32
	focusBestHWND     uintptr
	focusBestPID      uint32
	focusBestPriority int
)

func acquirePlatformInstanceLock(name string) (func(), error) {
	mutexName, err := syscall.UTF16PtrFromString(`Local\` + name)
	if err != nil {
		return nil, fmt.Errorf("invalid mutex name %q: %w", name, err)
	}

	handle, _, lastErr := procCreateMutex.Call(
		0,
		0,
		uintptr(unsafe.Pointer(mutexName)),
	)
	if handle == 0 {
		return nil, fmt.Errorf("CreateMutexW failed: %w", lastErr)
	}

	if errors.Is(lastErr, errorAlreadyExists) {
		_, _, _ = procCloseHandle.Call(handle)
		return nil, ErrInstanceAlreadyRunning
	}

	return func() {
		_, _, _ = procCloseHandle.Call(handle)
	}, nil
}

func queryProcessImagePath(pid uint32) string {
	hProc, _, _ := procOpenProcess.Call(processQueryLimitedInfo, 0, uintptr(pid))
	if hProc == 0 {
		return ""
	}
	defer func() {
		_, _, _ = procCloseHandle.Call(hProc)
	}()

	var buf [512]uint16
	size := uint32(len(buf))
	ok, _, _ := procQueryFullProcessImageName.Call(
		hProc,
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if ok == 0 || size == 0 || int(size) > len(buf) {
		return ""
	}
	return syscall.UTF16ToString(buf[:size])
}

func enumExistingTownCrierWindow(hwnd, _ uintptr) uintptr {
	if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
		return 1
	}

	var pid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 || pid == focusSelfPID {
		return 1
	}

	var titleBuf [256]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&titleBuf[0])), uintptr(len(titleBuf)))
	if n == 0 || int(n) > len(titleBuf) {
		return 1
	}
	prio := townCrierWindowPriority(syscall.UTF16ToString(titleBuf[:n]))
	if prio <= focusBestPriority {
		return 1
	}

	if !isTownCrierExePath(queryProcessImagePath(pid)) {
		return 1
	}

	focusBestPriority = prio
	focusBestHWND = hwnd
	focusBestPID = pid
	return 1
}

// FocusExistingInstance finds a visible window owned by an already-running TownCrier process
// and promotes it to the foreground.
func FocusExistingInstance() bool {
	focusEnumMu.Lock()
	focusEnumOnce.Do(func() {
		focusEnumCallback = syscall.NewCallback(enumExistingTownCrierWindow)
	})
	focusSelfPID = uint32(os.Getpid())
	focusBestHWND = 0
	focusBestPID = 0
	focusBestPriority = 0

	_, _, _ = procEnumWindows.Call(focusEnumCallback, 0)
	bestHWND := focusBestHWND
	bestPID := focusBestPID
	focusEnumMu.Unlock()

	if bestHWND == 0 {
		return false
	}

	_, _, _ = procAllowSetForegroundWindow.Call(uintptr(bestPID))
	if iconic, _, _ := procIsIconic.Call(bestHWND); iconic != 0 {
		_, _, _ = procShowWindow.Call(bestHWND, swRestore)
	} else if zoomed, _, _ := procIsZoomed.Call(bestHWND); zoomed != 0 {
		_, _, _ = procShowWindow.Call(bestHWND, swMaximize)
	} else {
		_, _, _ = procShowWindow.Call(bestHWND, swShow)
	}

	_, _, _ = procBringWindowToTop.Call(bestHWND)
	if fg, _, _ := procSetForegroundWindow.Call(bestHWND); fg != 0 {
		return true
	}

	flags := swpNoMove | swpNoSize | swpShowWindow
	_, _, _ = procSetWindowPos.Call(bestHWND, hwndTopMost, 0, 0, 0, 0, flags)
	_, _, _ = procSetWindowPos.Call(bestHWND, hwndNoTopMost, 0, 0, 0, 0, flags)
	_, _, _ = procBringWindowToTop.Call(bestHWND)
	_, _, _ = procSetForegroundWindow.Call(bestHWND)
	return true
}
