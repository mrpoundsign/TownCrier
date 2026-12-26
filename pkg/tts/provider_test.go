//go:build !nosherpa

package tts

import (
	"strings"
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

func init() { testguard.Enable() }

func TestSelectKokoroModelAndProvider(t *testing.T) {
	tests := []struct {
		name     string
		useGPU   bool
		gpuProv  string
		hasFP32  bool
		hasINT8  bool
		wantFP32 bool
		wantProv string
	}{
		{
			name:     "GPU with CUDA prefers FP32 and cuda",
			useGPU:   true,
			gpuProv:  "cuda",
			hasFP32:  true,
			hasINT8:  true,
			wantFP32: true,
			wantProv: "cuda",
		},
		{
			name:     "GPU with DirectML prefers FP32 and directml",
			useGPU:   true,
			gpuProv:  "directml",
			hasFP32:  true,
			hasINT8:  true,
			wantFP32: true,
			wantProv: "directml",
		},
		{
			name:     "Client GPU false forces CPU INT8 even when FP32 GPU model and CUDA runtime exist",
			useGPU:   false,
			gpuProv:  "cuda",
			hasFP32:  true,
			hasINT8:  true,
			wantFP32: false,
			wantProv: "cpu",
		},
		{
			name:     "Client GPU false forces CPU INT8 even when FP32 GPU model and DML runtime exist",
			useGPU:   false,
			gpuProv:  "directml",
			hasFP32:  true,
			hasINT8:  true,
			wantFP32: false,
			wantProv: "cpu",
		},
		{
			name:     "GPU enabled on CPU-only runtime prefers FP32 on cpu",
			useGPU:   true,
			gpuProv:  "cpu",
			hasFP32:  true,
			hasINT8:  true,
			wantFP32: true,
			wantProv: "cpu",
		},
		{
			name:     "GPU disabled on CPU runtime uses INT8 for lower RAM",
			useGPU:   false,
			gpuProv:  "cpu",
			hasFP32:  true,
			hasINT8:  true,
			wantFP32: false,
			wantProv: "cpu",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotFP32, gotProv := selectKokoroModelAndProviderForMode(NormalizeComputeMode("", tc.useGPU), tc.gpuProv, tc.hasFP32, tc.hasINT8)
			if gotFP32 != tc.wantFP32 || gotProv != tc.wantProv {
				t.Fatalf("selectKokoroModelAndProviderForMode(NormalizeComputeMode(\"\", %v), %q, %v, %v) = (%v, %q), want (%v, %q)",
					tc.useGPU, tc.gpuProv, tc.hasFP32, tc.hasINT8, gotFP32, gotProv, tc.wantFP32, tc.wantProv)
			}
		})
	}
}

func TestEstimateHardwareImpactForProvider(t *testing.T) {
	dml := EstimateHardwareImpactForProvider([]string{ModelKokoro}, true, 4, "directml")
	if dml.VRAMMB <= 0 || dml.GPUMeter <= 0 || dml.GPUProvider != "directml" {
		t.Fatalf("expected positive VRAM and directml provider, got %+v", dml)
	}

	cuda := EstimateHardwareImpactForProvider([]string{ModelKokoro}, true, 4, "cuda")
	if cuda.VRAMMB <= 0 || cuda.GPUMeter <= 0 || cuda.GPUProvider != "cuda" {
		t.Fatalf("expected positive VRAM and cuda provider, got %+v", cuda)
	}

	cpuFP32 := EstimateHardwareImpactForProvider([]string{ModelKokoro}, true, 4, "cpu")
	if cpuFP32.VRAMMB != 0 || cpuFP32.GPUMeter != 0 || cpuFP32.GPUProvider != "cpu" {
		t.Fatalf("expected 0 VRAM and 0 GPUMeter on cpu-only runtime, got %+v", cpuFP32)
	}

	cpuINT8 := EstimateHardwareImpactForProvider([]string{ModelKokoro}, false, 4, "directml")
	if cpuINT8.VRAMMB != 0 || cpuINT8.GPUMeter != 0 {
		t.Fatalf("expected 0 VRAM and 0 GPUMeter when UseGPU=false, got %+v", cpuINT8)
	}
}

func TestEstimateHardwareImpactForHardwareAndProbe(t *testing.T) {
	t.Cleanup(func() { SetLocalHardwareProbe(nil) })
	SetLocalHardwareProbe(func() LocalHardware {
		return LocalHardware{
			TotalRAMMB:  32768,
			CPUThreads:  16,
			GPUName:     "NVIDIA GeForce RTX 4070 Laptop GPU",
			VRAMTotalMB: 8192,
			GPUProvider: "cpu",
		}
	})
	hw := DetectLocalHardware()
	if hw.TotalRAMMB != 32768 || hw.CPUThreads != 16 || hw.VRAMTotalMB != 8192 || hw.GPUProvider != "cpu" {
		t.Fatalf("unexpected DetectLocalHardware override result: %+v", hw)
	}

	assertNoJargon := func(t *testing.T, imp HardwareImpact) {
		t.Helper()
		combined := imp.RAMText + " " + imp.GPUText + " " + imp.GPUBarText + " " + imp.CPUText + " " + imp.TradeoffNotice + " " + imp.Recommendation
		for _, jargon := range []string{"AVX2", "FP32", "INT8", "UTMOS"} {
			if strings.Contains(combined, jargon) {
				t.Fatalf("unexpected technical jargon %q in impact output: %s", jargon, combined)
			}
		}
	}

	// CPU-only build on 32 GB RAM + 8 GB GPU -> 0 MB VRAM used, recommends Faster CPU Mode or Supertonic.
	cpuOnly := EstimateHardwareImpactForHardware([]string{ModelKokoro}, true, 4, hw)
	assertNoJargon(t, cpuOnly)
	if cpuOnly.VRAMMB != 0 || !strings.Contains(cpuOnly.GPUText, "0 MB of your 8 GB VRAM") {
		t.Fatalf("expected 0 MB of 8 GB VRAM text, got %+v", cpuOnly)
	}
	if !strings.Contains(cpuOnly.RAMText, "of your 32 GB RAM") {
		t.Fatalf("expected RAMText relative to 32 GB, got %q", cpuOnly.RAMText)
	}
	if !strings.Contains(cpuOnly.Recommendation, "Choose CPU (Faster)") {
		t.Fatalf("expected Choose CPU (Faster) recommendation for 32 GB PC, got %q", cpuOnly.Recommendation)
	}

	// GPU-enabled build on 32 GB RAM + 8 GB GPU -> shows ~1.3 GB of your 8 GB VRAM.
	hwGPU := hw
	hwGPU.GPUProvider = "directml"
	gpuActive := EstimateHardwareImpactForHardware([]string{ModelKokoro}, true, 4, hwGPU)
	assertNoJargon(t, gpuActive)
	if gpuActive.VRAMMB <= 0 || !strings.Contains(gpuActive.GPUText, "of your 8 GB VRAM") {
		t.Fatalf("expected positive VRAM against 8 GB VRAM, got %+v", gpuActive)
	}
	if !strings.Contains(gpuActive.Recommendation, "Graphics Card (GPU)") {
		t.Fatalf("expected Graphics Card (GPU) recommendation, got %q", gpuActive.Recommendation)
	}

	// Low-VRAM GPU (4 GB) -> recommends unchecking Use Graphics Card to save VRAM for games.
	hwLowVRAM := hwGPU
	hwLowVRAM.VRAMTotalMB = 4096
	lowVRAM := EstimateHardwareImpactForHardware([]string{ModelKokoro}, true, 4, hwLowVRAM)
	assertNoJargon(t, lowVRAM)
	if !strings.Contains(lowVRAM.Recommendation, "Choose CPU (Faster)") {
		t.Fatalf("expected Choose CPU (Faster) recommendation for 4 GB GPU, got %q", lowVRAM.Recommendation)
	}

	// Low-RAM CPU-only PC (8 GB) -> recommends unchecking Faster CPU Mode to save RAM.
	hwLowRAM := hw
	hwLowRAM.TotalRAMMB = 8192
	lowRAM := EstimateHardwareImpactForHardware([]string{ModelKokoro}, true, 4, hwLowRAM)
	assertNoJargon(t, lowRAM)
	if !strings.Contains(lowRAM.Recommendation, "Choose CPU (Low RAM)") {
		t.Fatalf("expected Choose CPU (Low RAM) recommendation for 8 GB RAM PC, got %q", lowRAM.Recommendation)
	}
}

func TestSelectKokoroModelAndProviderForModeAndEstimate(t *testing.T) {
	modeTests := []struct {
		name     string
		mode     string
		gpuProv  string
		hasFP32  bool
		hasINT8  bool
		wantFP32 bool
		wantProv string
	}{
		{"gpu mode with cuda", ComputeModeGPU, "cuda", true, true, true, "cuda"},
		{"gpu mode with directml", ComputeModeGPU, "directml", true, true, true, "directml"},
		{"gpu mode on cpu-only runtime falls back to cpu fp32", ComputeModeGPU, "cpu", true, true, true, "cpu"},
		{"cpu_fast forces cpu even when cuda and fp32 exist", ComputeModeCPUFast, "cuda", true, true, true, "cpu"},
		{"cpu_fast forces cpu even when directml and fp32 exist", ComputeModeCPUFast, "directml", true, true, true, "cpu"},
		{"cpu_low_ram forces cpu int8 even when cuda and fp32 exist", ComputeModeCPULowRAM, "cuda", true, true, false, "cpu"},
		{"cpu_low_ram forces cpu int8 even when directml and fp32 exist", ComputeModeCPULowRAM, "directml", true, true, false, "cpu"},
	}
	for _, tc := range modeTests {
		t.Run(tc.name, func(t *testing.T) {
			gotFP32, gotProv := selectKokoroModelAndProviderForMode(tc.mode, tc.gpuProv, tc.hasFP32, tc.hasINT8)
			if gotFP32 != tc.wantFP32 || gotProv != tc.wantProv {
				t.Fatalf("selectKokoroModelAndProviderForMode(%q, %q, %v, %v) = (%v, %q), want (%v, %q)",
					tc.mode, tc.gpuProv, tc.hasFP32, tc.hasINT8, gotFP32, gotProv, tc.wantFP32, tc.wantProv)
			}
		})
	}

	hw := LocalHardware{
		TotalRAMMB:  32768,
		CPUThreads:  16,
		GPUName:     "NVIDIA GeForce RTX 4070 Laptop GPU",
		VRAMTotalMB: 8192,
		GPUProvider: "cuda",
	}

	gpuImp := EstimateHardwareImpactForMode([]string{ModelKokoro}, ComputeModeGPU, 4, hw)
	if gpuImp.VRAMMB != 1300 || gpuImp.ActiveRAMMB != 1600 || gpuImp.GPUMeter <= 0 {
		t.Fatalf("expected CUDA GPU mode 1300MB VRAM and 1600MB RAM, got %+v", gpuImp)
	}

	cpuFastImp := EstimateHardwareImpactForMode([]string{ModelKokoro}, ComputeModeCPUFast, 4, hw)
	if cpuFastImp.VRAMMB != 0 || cpuFastImp.ActiveRAMMB != 1300 || cpuFastImp.GPUMeter != 0 {
		t.Fatalf("expected CPU Faster mode 0MB VRAM and 1300MB RAM, got %+v", cpuFastImp)
	}

	cpuLowImp := EstimateHardwareImpactForMode([]string{ModelKokoro}, ComputeModeCPULowRAM, 4, hw)
	if cpuLowImp.VRAMMB != 0 || cpuLowImp.ActiveRAMMB != 710 || cpuLowImp.GPUMeter != 0 {
		t.Fatalf("expected CPU Low RAM mode 0MB VRAM and 710MB RAM, got %+v", cpuLowImp)
	}

	for _, imp := range []HardwareImpact{gpuImp, cpuFastImp, cpuLowImp} {
		combined := imp.RAMText + " " + imp.GPUText + " " + imp.GPUBarText + " " + imp.CPUText + " " + imp.TradeoffNotice + " " + imp.Recommendation
		for _, jargon := range []string{"AVX2", "FP32", "INT8", "UTMOS"} {
			if strings.Contains(combined, jargon) {
				t.Fatalf("unexpected technical jargon %q in mode impact: %s", jargon, combined)
			}
		}
	}
}
