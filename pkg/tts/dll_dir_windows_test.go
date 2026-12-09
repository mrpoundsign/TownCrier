//go:build windows

package tts

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var procSetDllDirectoryW = kernel32.NewProc("SetDllDirectoryW")

func init() {
	// Register local build/bin with SetDllDirectoryW so that bundled onnxruntime.dll
	// takes precedence over Windows 11 system version in C:\Windows\System32 during unit tests.
	for _, rel := range []string{"build/bin", "../../build/bin", "../build/bin"} {
		if abs, err := filepath.Abs(rel); err == nil {
			if _, err := os.Stat(filepath.Join(abs, "onnxruntime.dll")); err == nil {
				if ptr, err := syscall.UTF16PtrFromString(abs); err == nil {
					_, _, _ = procSetDllDirectoryW.Call(uintptr(unsafe.Pointer(ptr)))
					break
				}
			}
		}
	}
}
