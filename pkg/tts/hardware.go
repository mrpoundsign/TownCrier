package tts

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Kokoro compute mode constants ("gpu", "cpu_fast", "cpu_low_ram").
const (
	ComputeModeGPU       = "gpu"
	ComputeModeCPUFast   = "cpu_fast"
	ComputeModeCPULowRAM = "cpu_low_ram"
)

// NormalizeComputeMode canonicalizes a local Kokoro compute mode string, falling
// back to legacyUseGPU ("gpu" vs "cpu_low_ram") when mode is empty or unknown.
func NormalizeComputeMode(mode string, legacyUseGPU bool) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ComputeModeGPU:
		return ComputeModeGPU
	case ComputeModeCPUFast:
		return ComputeModeCPUFast
	case ComputeModeCPULowRAM:
		return ComputeModeCPULowRAM
	default:
		if legacyUseGPU {
			return ComputeModeGPU
		}
		return ComputeModeCPULowRAM
	}
}

// ComputeModeNeedsFP32 reports whether the given compute mode requires the FP32 model.onnx weights.
func ComputeModeNeedsFP32(mode string) bool {
	norm := NormalizeComputeMode(mode, false)
	return norm == ComputeModeGPU || norm == ComputeModeCPUFast
}

// LocalHardware describes the host machine's memory, CPU threads, GPU adapter,
// and active ONNX Runtime execution provider.
type LocalHardware struct {
	TotalRAMMB  int    // Total physical system RAM in MB (0 if unknown)
	CPUThreads  int    // Logical CPU threads (runtime.NumCPU())
	GPUName     string // Detected discrete GPU name if available
	VRAMTotalMB int    // Total GPU VRAM in MB (0 if unknown)
	GPUProvider string // Active runtime provider: "directml", "cuda", "coreml", or "cpu"
}

var (
	localHardwareMu            sync.Mutex
	localHardwareCached        LocalHardware
	localHardwareCachePopulated bool
	localHardwareProbeOverride func() LocalHardware
)

// SetLocalHardwareProbe installs a test override for DetectLocalHardware (pass nil to restore).
func SetLocalHardwareProbe(fn func() LocalHardware) {
	localHardwareMu.Lock()
	defer localHardwareMu.Unlock()
	localHardwareProbeOverride = fn
	localHardwareCachePopulated = false
}

// DetectLocalHardware probes and caches the local machine's RAM, CPU thread count,
// discrete GPU name/VRAM (when nvidia-smi is present), and runtime GPU provider.
func DetectLocalHardware() LocalHardware {
	localHardwareMu.Lock()
	if localHardwareProbeOverride != nil {
		fn := localHardwareProbeOverride
		localHardwareMu.Unlock()
		hw := fn()
		if hw.CPUThreads <= 0 {
			hw.CPUThreads = runtime.NumCPU()
		}
		if strings.TrimSpace(hw.GPUProvider) == "" {
			hw.GPUProvider = DetectRuntimeGPUProvider()
		}
		return hw
	}
	if localHardwareCachePopulated {
		hw := localHardwareCached
		localHardwareMu.Unlock()
		return hw
	}
	localHardwareMu.Unlock()

	var hw LocalHardware
	if testing.Testing() {
		hw = LocalHardware{
			CPUThreads:  runtime.NumCPU(),
			GPUProvider: DetectRuntimeGPUProvider(),
		}
	} else {
		hw = detectOSLocalHardware()
		if hw.CPUThreads <= 0 {
			hw.CPUThreads = runtime.NumCPU()
		}
		hw.GPUProvider = DetectRuntimeGPUProvider()
	}

	localHardwareMu.Lock()
	if localHardwareProbeOverride == nil {
		localHardwareCached = hw
		localHardwareCachePopulated = true
	}
	localHardwareMu.Unlock()
	return hw
}

func parseNvidiaSMICSV(raw []byte) (name string, vramTotalMB int) {
	for line := range strings.SplitSeq(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		parts := strings.Split(trimmed, ",")
		if len(parts) < 2 {
			continue
		}
		gpuName := strings.TrimSpace(parts[0])
		vramMB, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil || vramMB <= 0 {
			vramMB = 0
		}
		return gpuName, vramMB
	}
	return "", 0
}
