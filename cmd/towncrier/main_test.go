package main

import (
	"path/filepath"
	"testing"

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

func TestParseMinimizedFlagEarly(t *testing.T) {
	if parseMinimizedFlagEarly([]string{"--twitch-channel", "foo"}) {
		t.Error("expected false when -minimized is absent")
	}
	if !parseMinimizedFlagEarly([]string{"-minimized"}) {
		t.Error("expected true for -minimized")
	}
	if !parseMinimizedFlagEarly([]string{"--minimized"}) {
		t.Error("expected true for --minimized")
	}
	if !parseMinimizedFlagEarly([]string{"--minimized=true"}) {
		t.Error("expected true for --minimized=true")
	}
	if parseMinimizedFlagEarly([]string{"--minimized", "--minimized=false"}) {
		t.Error("expected false when --minimized=false overrides earlier flag")
	}
}

func TestResolveInstanceLockDir(t *testing.T) {
	isoDir := filepath.Join(t.TempDir(), "profile-a")
	if got := resolveInstanceLockDir(isoDir); got != isoDir {
		t.Errorf("expected isolated lock dir %q, got %q", isoDir, got)
	}
}
