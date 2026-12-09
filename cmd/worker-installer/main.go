package main

import (
	"context"
	"embed"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mrpoundsign/appinstaller/pkg/installer"
	"github.com/mrpoundsign/appinstaller/pkg/installerui"

	"github.com/mrpoundsign/TownCrier/assets"
	"github.com/mrpoundsign/TownCrier/internal/worker"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

//go:embed payload/*
var payloadFS embed.FS

// AppVersion is injected at build time via -ldflags "-X main.AppVersion=...".
var (
	AppVersion = "0.5.0-beta2"

	modelDirOverride     string
	sttModelDirOverride  string
	hasNvidiaGPUOverride *bool
)

func main() {
	spec := buildAppSpec()
	os.Exit(installerui.RunMain(spec, assets.WorkerIcon))
}

func hasNvidiaGPU() bool {
	if hasNvidiaGPUOverride != nil {
		return *hasNvidiaGPUOverride
	}
	return worker.HasNvidiaGPU()
}

func resolveTTSModelDir() string {
	if modelDirOverride != "" {
		return modelDirOverride
	}
	return tts.DefaultModelDir()
}

func resolveSTTModelDir() string {
	if sttModelDirOverride != "" {
		return sttModelDirOverride
	}
	return stt.DefaultSTTModelDir()
}

func buildAppSpec() installer.AppSpec {
	return installer.AppSpec{
		AppName:       "TownCrier Worker",
		AppID:         "com.github.mrpoundsign.towncrier-worker",
		Description:   "Dedicated LAN processing worker for TownCrier neural TTS, Whisper STT, and Ollama translation",
		Publisher:     "mrpoundsign",
		Version:       AppVersion,
		RepoOwner:     "mrpoundsign",
		RepoName:      "TownCrier",
		BinaryName:    "TownCrier-Worker.exe",
		PayloadFS:     payloadFS,
		PayloadSubdir: "payload",
		FileRenames: map[string]string{
			"towncrier-worker-core.exe": "TownCrier-Worker.exe",
		},
		DataDirsToPurge: func() []string {
			var dirs []string
			if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
				dirs = append(dirs, filepath.Join(cfgDir, "com.github.mrpoundsign.towncrier-worker"))
			}
			if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
				dirs = append(dirs, filepath.Join(localApp, "com.github.mrpoundsign.towncrier-worker"))
			} else if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
				dirs = append(dirs, filepath.Join(cacheDir, "com.github.mrpoundsign.towncrier-worker"))
			}
			return dirs
		},
		OptionalComponents: []installer.ComponentSpec{
			{
				ID:          "supertonic",
				Title:       "Pre-download Supertonic TTS Model Pack",
				Description: "Fast & lean neural voices (~265 MB, recommended default)",
				DefaultOn:   true,
				Run: func(ctx context.Context, _ string, progress func(cur, total int64, status string)) error {
					modelDir := resolveTTSModelDir()
					if tts.IsModelFamilyInstalled(modelDir, tts.ModelSupertonic, false) {
						progress(1, 1, "Supertonic TTS models already installed.")
						return nil
					}
					return tts.DownloadModelFamilyWithContext(ctx, modelDir, tts.ModelSupertonic, false, func(cur, total int64) {
						curMB := float64(cur) / (1024 * 1024)
						totMB := float64(total) / (1024 * 1024)
						progress(cur, total, fmt.Sprintf("Downloading Supertonic TTS models... %.1f / %.1f MB", curMB, totMB))
					})
				},
			},
			{
				ID:          "kokoro_gpu",
				Title:       "Pre-download Kokoro-82M FP32 GPU TTS Model Pack",
				Description: "High-fidelity DirectML GPU neural voices (~345 MB)",
				DefaultOn:   false,
				Run: func(ctx context.Context, _ string, progress func(cur, total int64, status string)) error {
					modelDir := resolveTTSModelDir()
					if tts.IsKokoroInstalledForMode(modelDir, true) {
						progress(1, 1, "Kokoro-82M GPU TTS models already installed.")
						return nil
					}
					return tts.DownloadKokoroModelForModeWithContext(ctx, modelDir, true, func(cur, total int64) {
						curMB := float64(cur) / (1024 * 1024)
						totMB := float64(total) / (1024 * 1024)
						progress(cur, total, fmt.Sprintf("Downloading Kokoro-82M GPU TTS models... %.1f / %.1f MB", curMB, totMB))
					})
				},
			},
			{
				ID:          "whisper_small",
				Title:       "Pre-download Whisper Small GGML STT Model",
				Description: "GPU-accelerated Vulkan speech recognition weights (~466 MB)",
				DefaultOn:   false,
				Run: func(ctx context.Context, _ string, progress func(cur, total int64, status string)) error {
					sttDir := resolveSTTModelDir()
					if stt.IsGGMLModelInstalled(sttDir, stt.ModelWhisperSmall) {
						progress(1, 1, "Whisper Small GGML model already installed.")
						return nil
					}
					return stt.DownloadModelWithContext(ctx, sttDir, stt.ModelWhisperSmall, func(cur, total int64) {
						curMB := float64(cur) / (1024 * 1024)
						totMB := float64(total) / (1024 * 1024)
						progress(cur, total, fmt.Sprintf("Downloading Whisper Small GGML model... %.1f / %.1f MB", curMB, totMB))
					})
				},
			},
			{
				ID:          "nvidia_cuda",
				Title:       "Install NVIDIA CUDA 12 + cuDNN 9 GPU Acceleration",
				Description: "Fastest Kokoro TTS on NVIDIA RTX/GTX GPUs (~1.9 GB download; recommended for NVIDIA workers)",
				DefaultOn:   hasNvidiaGPU(),
				RunOnUpdate: true,
				IsInstalled: worker.IsCUDARuntimeInstalled,
				Run:         worker.InstallCUDARuntime,
			},
		},
	}
}
