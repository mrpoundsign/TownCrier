//go:build !linux && !freebsd && !openbsd && !netbsd

package ui

// IsSystemTrayAvailable reports whether the host OS provides a desktop system tray.
func IsSystemTrayAvailable() bool {
	return true
}
