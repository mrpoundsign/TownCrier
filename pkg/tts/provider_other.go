//go:build !windows || nosherpa

package tts

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

func detectOSGPUProvider() string {
	switch runtime.GOOS {
	case "linux":
		var candidates []string
		if exe, err := os.Executable(); err == nil && exe != "" {
			candidates = append(candidates, filepath.Join(filepath.Dir(exe), "libonnxruntime_providers_cuda.so"))
		}
		candidates = append(candidates,
			"/app/libonnxruntime_providers_cuda.so",
			"/usr/local/lib/libonnxruntime_providers_cuda.so",
		)
		if slices.ContainsFunc(candidates, fileExists) {
			return "cuda"
		}
		return "cpu"
	case "darwin":
		return "coreml"
	default:
		return "cpu"
	}
}
