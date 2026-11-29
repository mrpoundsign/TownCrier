//go:build windows

package ui

import (
	"fmt"
	"net/url"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	shell32           = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW = shell32.NewProc("ShellExecuteW")
)

func shellExecuteOpen(target string) error {
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	ret, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		0,
		0,
		swNormal,
	)
	if ret <= 32 {
		return fmt.Errorf("ShellExecuteW(%q) failed (code %d): %w", target, ret, callErr)
	}
	return nil
}

func openExternalURLPlatform(u *url.URL) error {
	target, err := resolveWindowsShellTarget(u)
	if err != nil {
		return err
	}
	return shellExecuteOpen(target)
}

func openLocalPathPlatform(path string) error {
	return shellExecuteOpen(filepath.Clean(path))
}
