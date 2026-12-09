//go:build !windows

package app

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func acquirePlatformInstanceLock(name string) (func(), error) {
	safeName := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, name)
	lockPath := filepath.Join(os.TempDir(), safeName+".lock")

	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, ErrInstanceAlreadyRunning
	}

	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// FocusExistingInstance is a no-op outside Windows and reports false.
func FocusExistingInstance() bool {
	return false
}
