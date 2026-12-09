package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBuildWorkerInstallerAppSpec(t *testing.T) {
	tmpRoot := t.TempDir()
	prevTTS := modelDirOverride
	prevSTT := sttModelDirOverride
	prevGPU := hasNvidiaGPUOverride
	gpuFalse := false
	modelDirOverride = filepath.Join(tmpRoot, "tts")
	sttModelDirOverride = filepath.Join(tmpRoot, "stt")
	hasNvidiaGPUOverride = &gpuFalse
	defer func() {
		modelDirOverride = prevTTS
		sttModelDirOverride = prevSTT
		hasNvidiaGPUOverride = prevGPU
	}()

	spec := buildAppSpec()
	if spec.AppName != "TownCrier Worker" || spec.AppID != "com.github.mrpoundsign.towncrier-worker" {
		t.Fatalf("unexpected AppSpec identity: %+v", spec)
	}
	if spec.BinaryName != "TownCrier-Worker.exe" || spec.FileRenames["towncrier-worker-core.exe"] != "TownCrier-Worker.exe" {
		t.Fatalf("unexpected BinaryName or FileRenames: binary=%q renames=%v", spec.BinaryName, spec.FileRenames)
	}

	seen := make(map[string]bool)
	for _, c := range spec.OptionalComponents {
		seen[c.ID] = true
		switch c.ID {
		case "supertonic":
			if !c.DefaultOn {
				t.Fatal("expected supertonic DefaultOn=true")
			}
		case "kokoro_gpu", "whisper_small", "nvidia_cuda":
			if c.DefaultOn {
				t.Fatalf("expected %s DefaultOn=false when no NVIDIA GPU", c.ID)
			}
		}
	}
	for _, id := range []string{"supertonic", "kokoro_gpu", "whisper_small", "nvidia_cuda"} {
		if !seen[id] {
			t.Fatalf("expected optional component %q in buildAppSpec()", id)
		}
	}

	// Verify nvidia_cuda defaults on when NVIDIA GPU is detected, and IsInstalled checks dir DLLs.
	gpuTrue := true
	hasNvidiaGPUOverride = &gpuTrue
	specGPU := buildAppSpec()
	installDir := filepath.Join(tmpRoot, "install")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, c := range specGPU.OptionalComponents {
		if c.ID != "nvidia_cuda" {
			continue
		}
		if !c.DefaultOn || !c.RunOnUpdate {
			t.Fatalf("expected nvidia_cuda DefaultOn=true and RunOnUpdate=true with NVIDIA GPU, got %+v", c)
		}
		if c.IsInstalled(installDir) {
			t.Fatal("expected nvidia_cuda IsInstalled=false in empty install dir")
		}
		for _, dll := range []string{"onnxruntime_providers_cuda.dll", "cudart64_12.dll", "cublas64_12.dll", "cudnn64_9.dll"} {
			if err := os.WriteFile(filepath.Join(installDir, dll), []byte("dll"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if !c.IsInstalled(installDir) {
			t.Fatal("expected nvidia_cuda IsInstalled=true once required CUDA DLLs are present")
		}
	}
}
