//go:build windows

package worker

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"

	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

const (
	windowsRunKeyPath   = `Software\Microsoft\Windows\CurrentVersion\Run`
	windowsRunValueName = "TownCrierWorker"
)

// AutostartSupported reports whether start-at-login registration is supported on this OS.
func AutostartSupported() bool {
	return true
}

// IsStartAtLoginEnabled reports whether TownCrier Worker is registered in HKCU Run.
// During test execution, it always returns false without accessing the Windows Registry.
func IsStartAtLoginEnabled() (bool, error) {
	if testguard.Active() {
		return false, nil
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKeyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer func() { _ = k.Close() }()

	val, _, err := k.GetStringValue(windowsRunValueName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(val) != "", nil
}

// SetStartAtLogin creates or removes the HKCU Run entry for TownCrier Worker.
// During test execution, it returns nil without modifying the Windows Registry.
func SetStartAtLogin(enabled bool, exePath string, startMinimized bool) error {
	if testguard.Active() {
		return nil
	}
	if !enabled {
		k, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKeyPath, registry.SET_VALUE)
		if err != nil {
			if errors.Is(err, registry.ErrNotExist) {
				return nil
			}
			return err
		}
		defer func() { _ = k.Close() }()

		err = k.DeleteValue(windowsRunValueName)
		if err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}

	target := strings.TrimSpace(exePath)
	if target == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("resolve executable path: %w", err)
		}
		target = exe
	}
	cmdLine := `"` + target + `"`
	if startMinimized {
		cmdLine += " --minimized"
	}

	k, _, err := registry.CreateKey(registry.CURRENT_USER, windowsRunKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { _ = k.Close() }()

	return k.SetStringValue(windowsRunValueName, cmdLine)
}
