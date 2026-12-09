//go:build !windows

package worker

// AutostartSupported reports whether start-at-login registration is supported on this OS.
func AutostartSupported() bool {
	return false
}

// IsStartAtLoginEnabled reports whether start-at-login is enabled (unsupported on non-Windows).
func IsStartAtLoginEnabled() (bool, error) {
	return false, nil
}

// SetStartAtLogin is a no-op on non-Windows platforms.
func SetStartAtLogin(_ bool, _ string, _ bool) error {
	return nil
}
