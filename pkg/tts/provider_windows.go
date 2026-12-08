//go:build windows && !nosherpa

package tts

import (
	"os"
	"path/filepath"
	"syscall"
)

func sidecarDLLPath(name string) string {
	if exe, err := os.Executable(); err == nil && exe != "" {
		cand := filepath.Join(filepath.Dir(exe), name)
		if info, sErr := os.Stat(cand); sErr == nil && !info.IsDir() {
			return cand
		}
	}
	return name
}

func hasNonEmptyFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

func detectOSGPUProvider() string {
	// Detect NVIDIA CUDA when sidecar CUDA EP + CUDA 12 / cuDNN 9 DLLs are present and loadable.
	// Do not call LoadLibrary directly on onnxruntime_providers_cuda.dll because its DllMain
	// expects initialization via ONNX Runtime's internal provider loader.
	if exe, err := os.Executable(); err == nil && exe != "" {
		exeDir := filepath.Dir(exe)
		cudaEP := filepath.Join(exeDir, "onnxruntime_providers_cuda.dll")
		cudart := filepath.Join(exeDir, "cudart64_12.dll")
		cublas := filepath.Join(exeDir, "cublas64_12.dll")
		cudnn := filepath.Join(exeDir, "cudnn64_9.dll")
		if hasNonEmptyFile(cudaEP) && hasNonEmptyFile(cudart) && hasNonEmptyFile(cublas) && hasNonEmptyFile(cudnn) {
			if syscall.NewLazyDLL(cudart).Load() == nil && syscall.NewLazyDLL(cudnn).Load() == nil {
				return "cuda"
			}
		}
	}

	// Only report DirectML if onnxruntime.dll exports the DML EP entry point and DirectML.dll loads.
	ort := syscall.NewLazyDLL(sidecarDLLPath("onnxruntime.dll"))
	if ort.NewProc("OrtSessionOptionsAppendExecutionProvider_DML").Find() == nil {
		dml := syscall.NewLazyDLL(sidecarDLLPath("DirectML.dll"))
		if dml.Load() == nil {
			return "directml"
		}
	}

	return "cpu"
}
