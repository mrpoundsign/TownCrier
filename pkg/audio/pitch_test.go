package audio

import (
	"fmt"
	"math"
	"testing"
)

func TestClampAndRatioPitchSemitones(t *testing.T) {
	t.Parallel()

	if got := ClampPitchSemitones(float32(math.NaN())); got != 0 {
		t.Errorf("ClampPitchSemitones(NaN) = %v, want 0", got)
	}
	if got := ClampPitchSemitones(float32(math.Inf(1))); got != 0 {
		t.Errorf("ClampPitchSemitones(+Inf) = %v, want 0", got)
	}
	if got := ClampPitchSemitones(-24); got != MinPitchSemitones {
		t.Errorf("ClampPitchSemitones(-24) = %v, want %v", got, MinPitchSemitones)
	}
	if got := ClampPitchSemitones(24); got != MaxPitchSemitones {
		t.Errorf("ClampPitchSemitones(24) = %v, want %v", got, MaxPitchSemitones)
	}
	if got := ClampPitchSemitones(0.02); got != 0 {
		t.Errorf("ClampPitchSemitones(0.02) = %v, want 0", got)
	}
	if got := ClampPitchSemitones(-3.5); got != -3.5 {
		t.Errorf("ClampPitchSemitones(-3.5) = %v, want -3.5", got)
	}

	if got := PitchRatioFromSemitones(0); math.Abs(got-1.0) > 1e-6 {
		t.Errorf("PitchRatioFromSemitones(0) = %v, want 1.0", got)
	}
	if got := PitchRatioFromSemitones(12); math.Abs(got-2.0) > 1e-6 {
		t.Errorf("PitchRatioFromSemitones(12) = %v, want 2.0", got)
	}
	if got := PitchRatioFromSemitones(-12); math.Abs(got-0.5) > 1e-6 {
		t.Errorf("PitchRatioFromSemitones(-12) = %v, want 0.5", got)
	}
}

func TestShiftPitchSemitones_PassThroughAndEdgeCases(t *testing.T) {
	t.Parallel()

	orig := []float32{0.1, -0.2, 0.3, -0.4}
	out := ShiftPitchSemitones(orig, 24000, 0)
	if &out[0] != &orig[0] {
		t.Fatalf("expected 0 semitones to pass through original slice without reallocating")
	}

	if got := ShiftPitchSemitones(nil, 24000, 4); len(got) != 0 {
		t.Errorf("expected nil/empty input to return empty, got len=%d", len(got))
	}

	// Silence buffer should stay silent and bounded with preserved duration.
	silence := make([]float32, 24000/2)
	shiftedSilence := ShiftPitchSemitones(silence, 24000, 6)
	if math.Abs(float64(len(shiftedSilence)-len(silence))) > float64(len(silence))*0.05 {
		t.Errorf("silence duration drifted: got %d samples, want ~%d", len(shiftedSilence), len(silence))
	}
	for i, s := range shiftedSilence {
		if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) || math.Abs(float64(s)) > 1e-6 {
			t.Fatalf("non-silent or invalid sample at %d: %v", i, s)
		}
	}

	// Very short buffer (< 2*maxPeriod) should not panic or return NaN.
	shortBuf := make([]float32, 64)
	for i := range shortBuf {
		shortBuf[i] = float32(0.5 * math.Sin(2*math.Pi*200*float64(i)/24000))
	}
	shortOut := ShiftPitchSemitones(shortBuf, 24000, 5)
	if len(shortOut) == 0 {
		t.Fatal("expected non-empty output for short buffer")
	}
	for i, s := range shortOut {
		if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) {
			t.Fatalf("invalid sample at %d: %v", i, s)
		}
	}

	// Non-finite input samples must never poison the low-pass biquad feedback state or cubic resampler.
	dirty := make([]float32, 4096)
	for i := range dirty {
		dirty[i] = float32(0.4 * math.Sin(2*math.Pi*180*float64(i)/24000))
	}
	dirty[0] = float32(math.NaN())
	dirty[512] = float32(math.Inf(1))
	dirty[1024] = float32(math.Inf(-1))
	for _, st := range []float32{6, -6} {
		cleanOut := ShiftPitchSemitones(dirty, 24000, st)
		if len(cleanOut) == 0 {
			t.Fatalf("expected non-empty output for dirty input at %+.1f st", st)
		}
		for i, s := range cleanOut {
			if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) || s < -1.0 || s > 1.0 {
				t.Fatalf("non-finite or out-of-range sample at %d (%+.1f st): %v", i, st, s)
			}
		}
	}
}

func TestShiftPitchSemitones_PreservesDurationAndShiftsFrequency(t *testing.T) {
	t.Parallel()

	for _, sr := range []int{24000, 44100} {
		// Synthesize 0.75s of a speech-like harmonic waveform with fundamental f0 = 160 Hz.
		const f0 = 160.0
		n := sr * 3 / 4
		src := make([]float32, n)
		for i := range n {
			phase := 2.0 * math.Pi * f0 * float64(i) / float64(sr)
			v := 0.55*math.Sin(phase) + 0.25*math.Sin(2*phase) + 0.12*math.Sin(3*phase)
			src[i] = float32(v)
		}

		for _, st := range []float32{-12, -6, -3, 3, 6, 12} {
			t.Run(fmt.Sprintf("%dHz_%+.1fst", sr, st), func(t *testing.T) {
				t.Parallel()

				out := ShiftPitchSemitones(src, sr, st)

				// 1. Duration preserved within +/-4%
				relLenErr := math.Abs(float64(len(out)-len(src))) / float64(len(src))
				if relLenErr > 0.04 {
					t.Errorf("duration mismatch: got %d samples, want ~%d (err=%.2f%%)", len(out), len(src), relLenErr*100)
				}

				// 2. Finite & bounded samples
				for i, s := range out {
					if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) || s < -1.0 || s > 1.0 {
						t.Fatalf("out-of-range sample at %d: %v", i, s)
					}
				}

				// 3. Measure dominant fundamental frequency via windowed FFT on the steady middle slice
				fftN := 8192
				if sr >= 44100 {
					fftN = 16384
				}
				start := max((len(out)-fftN)/2, 0)
				buf := make([]complex64, fftN)
				for i := 0; i < fftN && start+i < len(out); i++ {
					win := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(fftN-1)))
					buf[i] = complex(float32(float64(out[start+i])*win), 0)
				}
				fftRadix2(buf, false)

				wantFreq := f0 * PitchRatioFromSemitones(st)
				binHz := float64(sr) / float64(fftN)
				loBin := max(1, int(math.Floor((wantFreq*0.75)/binHz)))
				hiBin := min(fftN/2-1, int(math.Ceil((wantFreq*1.25)/binHz)))

				bestBin := loBin
				bestMag := -1.0
				for k := loBin; k <= hiBin; k++ {
					re := float64(real(buf[k]))
					im := float64(imag(buf[k]))
					mag := math.Hypot(re, im)
					if mag > bestMag {
						bestMag = mag
						bestBin = k
					}
				}
				gotFreq := float64(bestBin) * binHz
				freqErrPct := math.Abs(gotFreq-wantFreq) / wantFreq * 100
				if freqErrPct > 4.0 {
					t.Errorf("dominant frequency = %.1f Hz, want %.1f Hz (err=%.2f%%)", gotFreq, wantFreq, freqErrPct)
				}
			})
		}
	}
}
