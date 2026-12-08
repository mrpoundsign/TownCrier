//go:build !nosherpa

package tts

import "testing"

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
			name:     "Client GPU false auto-uses CUDA when FP32 GPU model and CUDA runtime exist",
			useGPU:   false,
			gpuProv:  "cuda",
			hasFP32:  true,
			hasINT8:  true,
			wantFP32: true,
			wantProv: "cuda",
		},
		{
			name:     "Client GPU false auto-uses DirectML when FP32 GPU model and DML runtime exist",
			useGPU:   false,
			gpuProv:  "directml",
			hasFP32:  true,
			hasINT8:  true,
			wantFP32: true,
			wantProv: "directml",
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
			gotFP32, gotProv := selectKokoroModelAndProvider(tc.useGPU, tc.gpuProv, tc.hasFP32, tc.hasINT8)
			if gotFP32 != tc.wantFP32 || gotProv != tc.wantProv {
				t.Fatalf("selectKokoroModelAndProvider(%v, %q, %v, %v) = (%v, %q), want (%v, %q)",
					tc.useGPU, tc.gpuProv, tc.hasFP32, tc.hasINT8, gotFP32, gotProv, tc.wantFP32, tc.wantProv)
			}
		})
	}
}
