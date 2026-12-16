package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/mrpoundsign/TownCrier/internal/worker"
)

func TestParseWorkerFlagsConfigAndOverrides(t *testing.T) {
	t.Setenv("TOWNCRIER_TTS_GPU", "")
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
		"-gpu",
		"-tts-gpu=false",
		"-stt-model", "small",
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
	if !got.UseGPU {
		t.Fatal("expected UseGPU=true from CLI -gpu flag")
	}
	if got.TTSUseGPU == nil || *got.TTSUseGPU || got.EffectiveTTSUseGPU() {
		t.Fatalf("expected TTSUseGPU=false from -tts-gpu=false, got %v", got.TTSUseGPU)
	}
	if got.STTModel != "small" {
		t.Fatalf("expected STTModel=small, got %q", got.STTModel)
	}
	wantPrompt := filepath.Join(dir, "prompt.json")
	if got.Listen != ":9099" || got.Threads != 8 || got.TranslateModel != "translategemma:4b" || got.TranslatePromptFile != wantPrompt || got.Token != "override-token" {
		t.Fatalf("unexpected CLI overrides: %+v", got)
	}

	// Omitting -tts-gpu leaves TTSUseGPU nil so it inherits UseGPU=false from config file.
	gotInherit, err := parseWorkerFlags([]string{"-config", cfgPath})
	if err != nil {
		t.Fatalf("parseWorkerFlags inherit failed: %v", err)
	}
	if gotInherit.UseGPU || gotInherit.TTSUseGPU != nil || gotInherit.EffectiveTTSUseGPU() {
		t.Fatalf("expected UseGPU=false preserved and TTSUseGPU nil, got UseGPU=%v TTSUseGPU=%v", gotInherit.UseGPU, gotInherit.TTSUseGPU)
	}
}

func TestParseWorkerFlagsMultipleOllamaURLs(t *testing.T) {
	got, err := parseWorkerFlags([]string{
		"--ollama-url", "http://192.168.86.125:11434/",
		"--ollama-url", "http://192.168.86.15:11434,http://192.168.86.125:11434",
		"--llm-ollama-url", "http://192.168.86.20:11434/;http://192.168.86.21:11434",
	})
	if err != nil {
		t.Fatalf("parseWorkerFlags failed: %v", err)
	}
	wantMain := []string{"http://192.168.86.125:11434", "http://192.168.86.15:11434"}
	if !slices.Equal(got.OllamaURLs, wantMain) || got.OllamaURL != wantMain[0] {
		t.Fatalf("unexpected OllamaURLs=%v OllamaURL=%q (want %v)", got.OllamaURLs, got.OllamaURL, wantMain)
	}
	wantLLM := []string{"http://192.168.86.20:11434", "http://192.168.86.21:11434"}
	if !slices.Equal(got.LLMOllamaURLs, wantLLM) {
		t.Fatalf("unexpected LLMOllamaURLs=%v (want %v)", got.LLMOllamaURLs, wantLLM)
	}
}
