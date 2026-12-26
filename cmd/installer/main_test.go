package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mrpoundsign/TownCrier/internal/streamdeck"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

func init() { testguard.Enable() }

func TestBuildAppSpecStreamDeckComponent(t *testing.T) {
	tmpRoot := t.TempDir()
	sdDir := filepath.Join(tmpRoot, "Elgato", "StreamDeck", "Plugins")
	installDir := filepath.Join(tmpRoot, "Programs", "TownCrier")

	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}

	prevSD := streamDeckPluginsDirOverride
	streamDeckPluginsDirOverride = sdDir
	defer func() {
		streamDeckPluginsDirOverride = prevSD
	}()

	// Before target directory exists, DefaultOn should be false for the optional integration.
	specBefore := buildAppSpec()
	for _, comp := range specBefore.OptionalComponents {
		if comp.ID == "streamdeck_plugin" {
			if comp.DefaultOn {
				t.Fatalf("expected %s DefaultOn=false when companion app directory does not exist", comp.ID)
			}
			if !comp.RunOnUpdate {
				t.Fatalf("expected %s RunOnUpdate=true", comp.ID)
			}
		}
	}

	// Simulate existing Elgato config folder.
	if err := os.MkdirAll(filepath.Dir(sdDir), 0o755); err != nil {
		t.Fatal(err)
	}

	spec := buildAppSpec()
	var foundSD bool
	for _, comp := range spec.OptionalComponents {
		if comp.ID != "streamdeck_plugin" {
			continue
		}
		foundSD = true
		if !comp.DefaultOn {
			t.Fatal("expected streamdeck_plugin DefaultOn=true when Elgato folder exists")
		}
		if comp.IsInstalled != nil && comp.IsInstalled(installDir) {
			t.Fatal("expected streamdeck_plugin IsInstalled=false before Run")
		}
		if err := comp.Run(context.Background(), installDir, func(_, _ int64, _ string) {}); err != nil {
			t.Fatalf("streamdeck_plugin Run failed: %v", err)
		}
		if comp.IsInstalled == nil || !comp.IsInstalled(installDir) {
			t.Fatal("expected streamdeck_plugin IsInstalled=true after Run")
		}
	}
	if !foundSD {
		t.Fatal("expected streamdeck_plugin component in buildAppSpec()")
	}

	sdSt := streamdeck.CheckPluginStatus(sdDir)
	if !sdSt.Installed || sdSt.NeedsUpdate {
		t.Fatalf("expected Stream Deck plugin installed and up-to-date, got %+v", sdSt)
	}
}
