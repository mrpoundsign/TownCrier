package main

import (
	"path/filepath"
	"testing"

	"github.com/mrpoundsign/TownCrier/internal/worker"
)

func TestParseWorkerFlagsConfigAndOverrides(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "worker.json")

	base := worker.DefaultConfig()
	base.Name = "from-file"
	base.Listen = ":9001"
	base.DiscoveryPort = 9002
	base.UseGPU = false
	base.ModelDir = filepath.Join(dir, "models")
	base.STTModelDir = filepath.Join(dir, "stt")
	if err := worker.SaveConfig(cfgPath, base); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	got, err := parseWorkerFlags([]string{
		"-config", cfgPath,
		"-listen", ":9099",
		"-threads", "8",
		"-translate-model", "translategemma:4b",
		"-translate-prompt-file", filepath.Join(dir, "prompt.json"),
		"-token", "override-token",
	})
	if err != nil {
		t.Fatalf("parseWorkerFlags failed: %v", err)
	}
	if got.Name != "from-file" {
		t.Fatalf("expected Name from file, got %q", got.Name)
	}
	if got.UseGPU {
		t.Fatal("expected UseGPU=false preserved from file")
	}
	wantPrompt := filepath.Join(dir, "prompt.json")
	if got.Listen != ":9099" || got.Threads != 8 || got.TranslateModel != "translategemma:4b" || got.TranslatePromptFile != wantPrompt || got.Token != "override-token" {
		t.Fatalf("unexpected CLI overrides: %+v", got)
	}
}
