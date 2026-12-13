package audio

import (
	"math"
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/audio/hrtf"
)

func testSpeechSignal(sampleRate, numSamples int) []float32 {
	out := make([]float32, numSamples)
	for i := range out {
		t := float64(i) / float64(sampleRate)
		// Rich vocal-like harmonic stack (220 Hz .. 2.2 kHz) with smooth envelope
		env := 1.0
		if i < 120 {
			env = float64(i) / 120.0
		} else if i > numSamples-120 {
			env = float64(numSamples-i) / 120.0
		}
		sig := 0.25*math.Sin(2*math.Pi*220*t) +
			0.22*math.Sin(2*math.Pi*440*t) +
			0.18*math.Sin(2*math.Pi*880*t) +
			0.12*math.Sin(2*math.Pi*1650*t) +
			0.08*math.Sin(2*math.Pi*2400*t)
		out[i] = float32(sig * env)
	}
	return out
}

func stereoChannelRMS(interleaved []float32) (rmsL, rmsR float64) {
	frames := len(interleaved) / 2
	if frames == 0 {
		return 0, 0
	}
	var sumL, sumR float64
	for i := range frames {
		l := float64(interleaved[i*2])
		r := float64(interleaved[i*2+1])
		sumL += l * l
		sumR += r * r
	}
	return math.Sqrt(sumL / float64(frames)), math.Sqrt(sumR / float64(frames))
}

func estimateITDLagSamples(interleaved []float32, maxLag int) int {
	frames := len(interleaved) / 2
	bestLag := 0
	bestCorr := -1e30
	// Positive lag means Right leads Left (i.e. R[n] correlates with L[n+lag], source on Right).
	for lag := -maxLag; lag <= maxLag; lag++ {
		var corr float64
		for i := range frames {
			j := i + lag
			if j < 0 || j >= frames {
				continue
			}
			corr += float64(interleaved[i*2+1]) * float64(interleaved[j*2])
		}
		if corr > bestCorr {
			bestCorr = corr
			bestLag = lag
		}
	}
	return bestLag
}

func TestSpatializeLeftRightEnergyAndITD(t *testing.T) {
	mono := testSpeechSignal(24000, 2400)

	leftOut := SpatializeMonoToStereo(mono, 24000, SpatialOptions{
		Position: SpatialPosition{AzimuthDeg: -60, ElevationDeg: 0, DistanceM: 2.0},
		Gain:     1.0,
	})
	lRMS, rRMS := stereoChannelRMS(leftOut)
	if lRMS <= rRMS*1.35 {
		t.Fatalf("expected -60° left ear RMS significantly louder than right (L=%f, R=%f)", lRMS, rRMS)
	}
	if lag := estimateITDLagSamples(leftOut, 24); lag >= -2 {
		t.Fatalf("expected -60° left ear to lead right ear (negative lag), got lag=%d", lag)
	}

	rightOut := SpatializeMonoToStereo(mono, 24000, SpatialOptions{
		Position: SpatialPosition{AzimuthDeg: 60, ElevationDeg: 0, DistanceM: 2.0},
		Gain:     1.0,
	})
	lRMS, rRMS = stereoChannelRMS(rightOut)
	if rRMS <= lRMS*1.35 {
		t.Fatalf("expected +60° right ear RMS significantly louder than left (L=%f, R=%f)", lRMS, rRMS)
	}
	if lag := estimateITDLagSamples(rightOut, 24); lag <= 2 {
		t.Fatalf("expected +60° right ear to lead left ear (positive lag), got lag=%d", lag)
	}
}

func TestSpatializeDistanceAndRoomAmbience(t *testing.T) {
	mono := testSpeechSignal(24000, 2400)

	nearOut := SpatializeMonoToStereo(mono, 24000, SpatialOptions{
		Position:     SpatialPosition{AzimuthDeg: 15, ElevationDeg: 0, DistanceM: 1.8},
		RoomAmbience: 0.50,
	})
	farOut := SpatializeMonoToStereo(mono, 24000, SpatialOptions{
		Position:     SpatialPosition{AzimuthDeg: 15, ElevationDeg: 0, DistanceM: 4.8},
		RoomAmbience: 0.50,
	})
	nearL, nearR := stereoChannelRMS(nearOut[:len(mono)*2])
	farL, farR := stereoChannelRMS(farOut[:len(mono)*2])
	if (nearL + nearR) <= (farL + farR) {
		t.Fatalf("expected near (1.8m) louder than far (4.8m), got near=%f far=%f", nearL+nearR, farL+farR)
	}
	// Back-row intelligibility floor should keep far signal clearly audible (>= 38% of near).
	if (farL + farR) < 0.38*(nearL+nearR) {
		t.Fatalf("far signal attenuated too aggressively: near=%f far=%f", nearL+nearR, farL+farR)
	}

	// Physical DRR cue: ratio of room tail RMS to direct body RMS must be strictly higher at 4.8m than 1.8m.
	nearTailL, nearTailR := stereoChannelRMS(nearOut[len(mono)*2:])
	farTailL, farTailR := stereoChannelRMS(farOut[len(mono)*2:])
	nearRatio := (nearTailL + nearTailR) / (nearL + nearR)
	farRatio := (farTailL + farTailR) / (farL + farR)
	if farRatio <= nearRatio {
		t.Fatalf("expected far (4.8m) tail-to-body ratio > near (1.8m), got far=%f near=%f", farRatio, nearRatio)
	}

	// RoomAmbience > 0 should add BRIR + FDN tail energy in Flush().
	dryProc := NewSpatialProcessor(24000, SpatialOptions{
		Position:     SpatialPosition{AzimuthDeg: -25, ElevationDeg: 5, DistanceM: 2.0},
		RoomAmbience: 0.0,
	})
	_ = dryProc.Process(mono)
	dryTail := dryProc.Flush()

	wetProc := NewSpatialProcessor(24000, SpatialOptions{
		Position:     SpatialPosition{AzimuthDeg: -25, ElevationDeg: 5, DistanceM: 2.0},
		RoomAmbience: 0.5,
	})
	_ = wetProc.Process(mono)
	wetTail := wetProc.Flush()

	if len(wetTail) <= len(dryTail) {
		t.Fatalf("expected wet Flush() tail longer than dry tail (wet=%d, dry=%d)", len(wetTail), len(dryTail))
	}
	wetL, wetR := stereoChannelRMS(wetTail)
	if wetL+wetR <= 1e-4 {
		t.Fatalf("expected audible BRIR + FDN tail energy, got L=%f R=%f", wetL, wetR)
	}
}

func TestSpatialProcessorStreamingContinuity(t *testing.T) {
	mono := testSpeechSignal(24000, 2400)
	opts := SpatialOptions{
		Position:     SpatialPosition{AzimuthDeg: 35, ElevationDeg: 8, DistanceM: 1.7},
		RoomAmbience: 0.4,
		Gain:         1.0,
	}

	oneShot := SpatializeMonoToStereo(mono, 24000, opts)

	proc := NewSpatialProcessor(24000, opts)
	streamed := make([]float32, 0, len(oneShot))
	streamed = append(streamed, proc.Process(mono[:700])...)
	streamed = append(streamed, proc.Process(mono[700:1600])...)
	streamed = append(streamed, proc.Process(mono[1600:])...)
	streamed = append(streamed, proc.Flush()...)

	if len(streamed) != len(oneShot) {
		t.Fatalf("length mismatch: streamed=%d oneShot=%d", len(streamed), len(oneShot))
	}
	for i := range oneShot {
		if diff := math.Abs(float64(streamed[i] - oneShot[i])); diff > 1e-4 {
			t.Fatalf("streaming mismatch at sample %d: streamed=%f oneShot=%f (diff=%g)", i, streamed[i], oneShot[i], diff)
		}
	}
}

func TestSpatializeResampledRatesAndPeakSafety(t *testing.T) {
	for _, sr := range []int{44100, 48000} {
		mono := testSpeechSignal(sr, sr/10)
		out := SpatializeMonoToStereo(mono, sr, SpatialOptions{
			Position:     SpatialPosition{AzimuthDeg: -40, ElevationDeg: 10, DistanceM: 1.5},
			RoomAmbience: 0.35,
			Gain:         1.0,
		})
		if len(out) <= len(mono)*2 {
			t.Fatalf("rate %d: expected stereo output with tail, got len=%d", sr, len(out))
		}
		lRMS, rRMS := stereoChannelRMS(out)
		if lRMS <= rRMS {
			t.Fatalf("rate %d: expected -40° L > R, got L=%f R=%f", sr, lRMS, rRMS)
		}
	}

	// Loud signal with Gain=2.0 must stay finite and bounded within [-1.0, 1.0].
	loud := make([]float32, 1024)
	for i := range loud {
		loud[i] = 1.5 * float32(math.Sin(float64(i)*0.2))
	}
	out := SpatializeMonoToStereo(loud, 24000, SpatialOptions{
		Position:     SpatialPosition{AzimuthDeg: 20, ElevationDeg: 0, DistanceM: 0.8},
		RoomAmbience: 1.0,
		Gain:         2.0,
	})
	for i, s := range out {
		if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) {
			t.Fatalf("non-finite sample at %d", i)
		}
		if s < -1.0 || s > 1.0 {
			t.Fatalf("sample %d exceeded [-1.0, 1.0]: %f", i, s)
		}
	}
}

func stereoEnergy(interleaved []float32) float64 {
	var sum float64
	for _, s := range interleaved {
		v := float64(s)
		sum += v * v
	}
	return sum
}

func TestSpatialRoomAmbienceSliderDynamicRange(t *testing.T) {
	mono := testSpeechSignal(24000, 48*256) // 512ms exact block multiple so Flush() contains pure tail
	pos := SpatialPosition{AzimuthDeg: 25, ElevationDeg: 0, DistanceM: 2.5}

	dryProc := NewSpatialProcessor(24000, SpatialOptions{Position: pos, RoomAmbience: 0.0})
	dryBody := dryProc.Process(mono)
	dryTail := dryProc.Flush()

	subtleProc := NewSpatialProcessor(24000, SpatialOptions{Position: pos, RoomAmbience: 0.25})
	_ = subtleProc.Process(mono)
	subtleTail := subtleProc.Flush()

	livelyProc := NewSpatialProcessor(24000, SpatialOptions{Position: pos, RoomAmbience: 1.0})
	_ = livelyProc.Process(mono)
	livelyTail := livelyProc.Flush()

	dryEnergy := stereoEnergy(dryTail)
	subEnergy := stereoEnergy(subtleTail)
	livEnergy := stereoEnergy(livelyTail)

	if subEnergy <= dryEnergy*2.0 {
		t.Fatalf("expected Subtle (25%%) total tail energy > 2x Dry (0%%), got sub=%f dry=%f", subEnergy, dryEnergy)
	}
	if len(livelyTail) <= len(subtleTail) {
		t.Fatalf("expected Lively Room (100%%) tail longer than Subtle (25%%): lively=%d subtle=%d", len(livelyTail), len(subtleTail))
	}
	if livEnergy <= subEnergy*4.0 {
		t.Fatalf("expected Lively Room (100%%) total tail energy > 4x Subtle (25%%), got lively=%f subtle=%f", livEnergy, subEnergy)
	}
	// Reflections must stay cleanly below the direct voice (never muddy/louder than dry body).
	bodyL, bodyR := stereoChannelRMS(dryBody)
	livL, livR := stereoChannelRMS(livelyTail)
	if (livL + livR) >= (bodyL+bodyR)*0.65 {
		t.Fatalf("expected room tail RMS cleanly below direct voice body, tail=%f body=%f", livL+livR, bodyL+bodyR)
	}

	// Verify 100% tail decays stably over time and stays finite in [-1.0, 1.0].
	first100ms := livelyTail[:min(len(livelyTail), 2400*2)]
	last100ms := livelyTail[max(0, len(livelyTail)-2400*2):]
	fL, fR := stereoChannelRMS(first100ms)
	lL, lR := stereoChannelRMS(last100ms)
	if lL+lR >= fL+fR {
		t.Fatalf("expected Lively Room tail to decay over time, start=%f end=%f", fL+fR, lL+lR)
	}
	for i, s := range livelyTail {
		if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) || s < -1.0 || s > 1.0 {
			t.Fatalf("invalid room tail sample at %d: %f", i, s)
		}
	}
}

func TestSpatialDryDistanceCues(t *testing.T) {
	// Even with RoomAmbience = 0.0 (completely dry), 5.5m must be noticeably quieter and darker
	// (air roll-off) than 1.0m.
	sr := 24000
	n := 24 * 256
	highSig := make([]float32, n)
	for i := range highSig {
		tSec := float64(i) / float64(sr)
		highSig[i] = float32(0.4 * math.Sin(2*math.Pi*5500*tSec))
	}

	nearDry := SpatializeMonoToStereo(highSig, sr, SpatialOptions{
		Position:     SpatialPosition{AzimuthDeg: 0, ElevationDeg: 0, DistanceM: 1.0},
		RoomAmbience: 0.0,
	})
	farDry := SpatializeMonoToStereo(highSig, sr, SpatialOptions{
		Position:     SpatialPosition{AzimuthDeg: 0, ElevationDeg: 0, DistanceM: 5.5},
		RoomAmbience: 0.0,
	})
	nL, nR := stereoChannelRMS(nearDry[:n*2])
	fL, fR := stereoChannelRMS(farDry[:n*2])
	if (fL + fR) >= 0.45*(nL+nR) {
		t.Fatalf("expected dry 5.5m high-band RMS < 45%% of dry 1.0m (near=%f far=%f)", nL+nR, fL+fR)
	}
}

func TestSpatialSampleRateBounds(t *testing.T) {
	t.Parallel()

	for _, invalid := range []int{-1, 0, 100, 100_000_000} {
		if got := NormalizeSpatialSampleRate(invalid); got != hrtf.SampleRate() {
			t.Fatalf("NormalizeSpatialSampleRate(%d) = %d, want %d", invalid, got, hrtf.SampleRate())
		}
		proc := NewSpatialProcessor(invalid, SpatialOptions{
			Position: SpatialPosition{AzimuthDeg: 25, DistanceM: 2.5},
			Gain:     1.0,
		})
		if proc.sampleRate != hrtf.SampleRate() {
			t.Fatalf("NewSpatialProcessor(%d).sampleRate = %d, want %d", invalid, proc.sampleRate, hrtf.SampleRate())
		}
	}

	if got := NormalizeSpatialSampleRate(48000); got != 48000 {
		t.Fatalf("NormalizeSpatialSampleRate(48000) = %d, want 48000", got)
	}

	// PrepareSpatialPCM defaults <=0 to 24kHz, preserves 8k..96kHz, downsamples 96k..384kHz,
	// and rejects absurd rates without distorting pitch or expanding memory.
	raw := testSpeechSignal(48000, 1920)
	if out, sr, err := PrepareSpatialPCM(raw, 0); err != nil || sr != hrtf.SampleRate() || len(out) != len(raw) {
		t.Fatalf("PrepareSpatialPCM(0) = (%d samples, %d Hz, %v), want unchanged length at %d Hz", len(out), sr, err, hrtf.SampleRate())
	}
	if out, sr, err := PrepareSpatialPCM(raw, 48000); err != nil || sr != 48000 || len(out) != len(raw) {
		t.Fatalf("PrepareSpatialPCM(48000) = (%d samples, %d Hz, %v), want unchanged 48000 Hz", len(out), sr, err)
	}
	hi := testSpeechSignal(192000, 19200)
	if out, sr, err := PrepareSpatialPCM(hi, 192000); err != nil || sr != hrtf.SampleRate() || len(out) != 2400 {
		t.Fatalf("PrepareSpatialPCM(192000) = (%d samples, %d Hz, %v), want 2400 samples at %d Hz", len(out), sr, err, hrtf.SampleRate())
	}
	for _, bogus := range []int{10, 100_000_000} {
		if _, _, err := PrepareSpatialPCM(raw, bogus); err == nil {
			t.Fatalf("PrepareSpatialPCM(%d) expected error, got nil", bogus)
		}
	}
	if _, _, err := PrepareSpatialPCM([]float32{0.5}, 192000); err == nil {
		t.Fatal("PrepareSpatialPCM(1 sample @ 192000 Hz) expected error, got nil")
	}
}
