package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mrpoundsign/TownCrier/internal/app"
	pkglogging "github.com/mrpoundsign/TownCrier/pkg/logging"
)

func TestParseLogCWDFlagEarly(t *testing.T) {
	if pkglogging.ParseLogCWDFlag([]string{"towncrier"}) {
		t.Error("expected false when -log-cwd is absent")
	}
	if !pkglogging.ParseLogCWDFlag([]string{"towncrier", "-log-cwd"}) {
		t.Error("expected true for -log-cwd")
	}
	if !pkglogging.ParseLogCWDFlag([]string{"towncrier", "--log-cwd"}) {
		t.Error("expected true for --log-cwd")
	}
	if pkglogging.ParseLogCWDFlag([]string{"towncrier", "-log-cwd=false"}) {
		t.Error("expected false for -log-cwd=false")
	}
}

func TestParseConfigDirFlagEarly(t *testing.T) {
	t.Setenv("TOWNCRIER_CONFIG_DIR", "")

	if got := parseConfigDirFlagEarly([]string{"towncrier"}); got != "" {
		t.Errorf("expected empty config dir, got %q", got)
	}
	if got := parseConfigDirFlagEarly([]string{"towncrier", "--config-dir", "/tmp/tc-iso"}); got != "/tmp/tc-iso" {
		t.Errorf("expected '/tmp/tc-iso', got %q", got)
	}
	if got := parseConfigDirFlagEarly([]string{"towncrier", "-config-dir=/tmp/tc-eq"}); got != "/tmp/tc-eq" {
		t.Errorf("expected '/tmp/tc-eq', got %q", got)
	}

	t.Setenv("TOWNCRIER_CONFIG_DIR", "/tmp/tc-env")
	if got := parseConfigDirFlagEarly([]string{"towncrier"}); got != "/tmp/tc-env" {
		t.Errorf("expected env fallback '/tmp/tc-env', got %q", got)
	}
	if got := parseConfigDirFlagEarly([]string{"towncrier", "--config-dir=/tmp/tc-override"}); got != "/tmp/tc-override" {
		t.Errorf("expected CLI flag to override env, got %q", got)
	}
}

func TestInstanceMutexName(t *testing.T) {
	if got := instanceMutexName(""); got != app.DefaultInstanceMutexName {
		t.Errorf("expected default mutex name %q, got %q", app.DefaultInstanceMutexName, got)
	}

	dirA := filepath.Join(t.TempDir(), "profile-a")
	dirB := filepath.Join(t.TempDir(), "profile-b")
	lockA := instanceMutexName(dirA)
	lockB := instanceMutexName(dirB)

	if lockA == app.DefaultInstanceMutexName {
		t.Errorf("expected isolated mutex name to differ from default")
	}
	if !strings.HasPrefix(lockA, app.DefaultInstanceMutexName+"_") {
		t.Errorf("expected prefix %q, got %q", app.DefaultInstanceMutexName+"_", lockA)
	}
	if lockA == lockB {
		t.Errorf("expected distinct mutex names for distinct dirs, both got %q", lockA)
	}
	if instanceMutexName(dirA) != lockA {
		t.Errorf("expected deterministic mutex name for %q", dirA)
	}
}
