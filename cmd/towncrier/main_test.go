package main

import (
	"io"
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

func TestParseCLIFlagsConfigDir(t *testing.T) {
	t.Setenv("TOWNCRIER_CONFIG_DIR", "")

	opts, err := parseCLIFlags(nil, io.Discard)
	if err != nil {
		t.Fatalf("parseCLIFlags(nil) error = %v", err)
	}
	if opts.configDir != "" {
		t.Errorf("expected empty config dir, got %q", opts.configDir)
	}

	opts, err = parseCLIFlags([]string{"--config-dir", "/tmp/tc-iso"}, io.Discard)
	if err != nil {
		t.Fatalf("parseCLIFlags(--config-dir) error = %v", err)
	}
	if opts.configDir != "/tmp/tc-iso" {
		t.Errorf("expected '/tmp/tc-iso', got %q", opts.configDir)
	}

	opts, err = parseCLIFlags([]string{"-config-dir=/tmp/tc-eq"}, io.Discard)
	if err != nil {
		t.Fatalf("parseCLIFlags(-config-dir=) error = %v", err)
	}
	if opts.configDir != "/tmp/tc-eq" {
		t.Errorf("expected '/tmp/tc-eq', got %q", opts.configDir)
	}

	t.Setenv("TOWNCRIER_CONFIG_DIR", "/tmp/tc-env")
	opts, err = parseCLIFlags(nil, io.Discard)
	if err != nil {
		t.Fatalf("parseCLIFlags(env) error = %v", err)
	}
	if opts.configDir != "/tmp/tc-env" {
		t.Errorf("expected env fallback '/tmp/tc-env', got %q", opts.configDir)
	}

	opts, err = parseCLIFlags([]string{"--config-dir=/tmp/tc-override"}, io.Discard)
	if err != nil {
		t.Fatalf("parseCLIFlags(override) error = %v", err)
	}
	if opts.configDir != "/tmp/tc-override" {
		t.Errorf("expected CLI flag to override env, got %q", opts.configDir)
	}
}

func TestParseCLIFlagsMinimized(t *testing.T) {
	t.Setenv("TOWNCRIER_CONFIG_DIR", "")

	cases := []struct {
		name string
		args []string
		want bool
	}{
		{name: "absent", args: []string{"--twitch-channel", "foo"}, want: false},
		{name: "single dash", args: []string{"-minimized"}, want: true},
		{name: "double dash", args: []string{"--minimized"}, want: true},
		{name: "equals 1", args: []string{"--minimized=1"}, want: true},
		{name: "equals TRUE", args: []string{"--minimized=TRUE"}, want: true},
		{name: "equals false", args: []string{"--minimized=false"}, want: false},
		{name: "after terminator", args: []string{"--", "--minimized"}, want: false},
		{name: "consumed as log value", args: []string{"-log", "--minimized"}, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := parseCLIFlags(tc.args, io.Discard)
			if err != nil {
				t.Fatalf("parseCLIFlags(%v) error = %v", tc.args, err)
			}
			if opts.minimized != tc.want {
				t.Errorf("parseCLIFlags(%v).minimized = %v, want %v", tc.args, opts.minimized, tc.want)
			}
		})
	}
}

func TestResolveInstanceLockDir(t *testing.T) {
	isoDir := filepath.Join(t.TempDir(), "profile-a")
	if got := resolveInstanceLockDir(isoDir); got != isoDir {
		t.Errorf("expected isolated lock dir %q, got %q", isoDir, got)
	}
}
