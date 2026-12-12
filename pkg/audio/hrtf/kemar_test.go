package hrtf

import (
	"math"
	"testing"
)

func irEnergy(ir []float32) float64 {
	var sum float64
	for _, v := range ir {
		sum += float64(v) * float64(v)
	}
	return sum
}

func irPeakIndex(ir []float32) int {
	bestIdx := 0
	bestAbs := 0.0
	for i, v := range ir {
		if a := math.Abs(float64(v)); a > bestAbs {
			bestAbs = a
			bestIdx = i
		}
	}
	return bestIdx
}

func speechBandRMS(left, right []float32, sr int) float64 {
	const steps = 64
	var sumSq float64
	for i := range steps {
		f := 300.0 + (3000.0-300.0)*float64(i)/float64(steps-1)
		omega := 2.0 * math.Pi * f / float64(sr)
		var reL, imL, reR, imR float64
		for n := range left {
			ang := omega * float64(n)
			c, s := math.Cos(ang), math.Sin(ang)
			reL += float64(left[n]) * c
			imL -= float64(left[n]) * s
			reR += float64(right[n]) * c
			imR -= float64(right[n]) * s
		}
		sumSq += 0.5 * (reL*reL + imL*imL + reR*reR + imR*imR)
	}
	return math.Sqrt(sumSq / float64(steps))
}

func TestKEMARDatasetHeaderAndCoverage(t *testing.T) {
	ds, err := loadDataset()
	if err != nil {
		t.Fatalf("loadDataset failed: %v", err)
	}
	if ds.sampleRate != 24000 || SampleRate() != 24000 {
		t.Fatalf("unexpected sample rate: ds=%d helper=%d", ds.sampleRate, SampleRate())
	}
	if ds.tapCount != 72 || TapCount() != 72 {
		t.Fatalf("unexpected tap count: ds=%d helper=%d", ds.tapCount, TapCount())
	}
	if len(ds.elevations) != 8 {
		t.Fatalf("expected 8 elevations (-30..40), got %d", len(ds.elevations))
	}
	if ds.elevations[0].elevDeg != -30 || ds.elevations[len(ds.elevations)-1].elevDeg != 40 {
		t.Fatalf("unexpected elevation bounds: %d..%d", ds.elevations[0].elevDeg, ds.elevations[len(ds.elevations)-1].elevDeg)
	}
}

func TestKEMARSymmetryAndPolarity(t *testing.T) {
	lCenter, rCenter := Interpolate(0, 0)
	if len(lCenter) != 72 || len(rCenter) != 72 {
		t.Fatalf("unexpected IR lengths (%d, %d)", len(lCenter), len(rCenter))
	}
	for i := range lCenter {
		if diff := math.Abs(float64(lCenter[i] - rCenter[i])); diff > 1e-4 {
			t.Fatalf("expected symmetric center IR at tap %d, got L=%f R=%f", i, lCenter[i], rCenter[i])
		}
	}

	lPos, rPos := Interpolate(45, 10)
	lNeg, rNeg := Interpolate(-45, 10)
	for i := range lPos {
		if math.Abs(float64(lPos[i]-rNeg[i])) > 1e-5 || math.Abs(float64(rPos[i]-lNeg[i])) > 1e-5 {
			t.Fatalf("expected mirror symmetry at tap %d", i)
		}
	}

	// Positive azimuth = source to the RIGHT -> Right ear louder and arrives earlier.
	lRightSrc, rRightSrc := Interpolate(60, 0)
	if irEnergy(rRightSrc) <= irEnergy(lRightSrc) {
		t.Fatalf("expected +60° right ear energy > left ear energy (R=%f, L=%f)", irEnergy(rRightSrc), irEnergy(lRightSrc))
	}
	if irPeakIndex(rRightSrc) >= irPeakIndex(lRightSrc) {
		t.Fatalf("expected +60° right ear arrival earlier than left ear (R=%d, L=%d)", irPeakIndex(rRightSrc), irPeakIndex(lRightSrc))
	}

	// Negative azimuth = source to the LEFT -> Left ear louder and arrives earlier.
	lLeftSrc, rLeftSrc := Interpolate(-60, 0)
	if irEnergy(lLeftSrc) <= irEnergy(rLeftSrc) {
		t.Fatalf("expected -60° left ear energy > right ear energy (L=%f, R=%f)", irEnergy(lLeftSrc), irEnergy(rLeftSrc))
	}
	if irPeakIndex(lLeftSrc) >= irPeakIndex(rLeftSrc) {
		t.Fatalf("expected -60° left ear arrival earlier than right ear (L=%d, R=%d)", irPeakIndex(lLeftSrc), irPeakIndex(rLeftSrc))
	}
}

func TestKEMARSpeechBandUnityNormalization(t *testing.T) {
	l, r := Interpolate(0, 0)
	rms := speechBandRMS(l, r, SampleRate())
	if rms < 0.84 || rms > 1.19 {
		t.Fatalf("expected speech-band RMS at (0°, 0°) within [0.84, 1.19], got %f", rms)
	}

	// Interpolated intermediate position should remain finite and non-zero.
	li, ri := Interpolate(-33.5, 12.5)
	if irEnergy(li) == 0 || irEnergy(ri) == 0 {
		t.Fatal("expected non-zero interpolated HRIR energy")
	}
	for i := range li {
		if math.IsNaN(float64(li[i])) || math.IsInf(float64(li[i]), 0) || math.IsNaN(float64(ri[i])) || math.IsInf(float64(ri[i]), 0) {
			t.Fatalf("non-finite sample at tap %d", i)
		}
	}
}

func TestKEMAR360AndDiffuseFieldFlatness(t *testing.T) {
	// Rear azimuths (+135 and -135) must mirror each other and differ spectrally from front (+45).
	lRearR, rRearR := Interpolate(135, 0)
	lRearL, rRearL := Interpolate(-135, 0)
	for i := range lRearR {
		if math.Abs(float64(lRearR[i]-rRearL[i])) > 1e-5 || math.Abs(float64(rRearR[i]-lRearL[i])) > 1e-5 {
			t.Fatalf("expected rear symmetry at tap %d", i)
		}
	}
	_, rFrontR := Interpolate(45, 0)
	var diffSum float64
	for i := range rRearR {
		d := float64(rRearR[i] - rFrontR[i])
		diffSum += d * d
	}
	if diffSum < 0.05 {
		t.Fatalf("expected rear (+135°) HRIR to differ from front (+45°), diffSum=%f", diffSum)
	}

	// Diffuse-field average across stored angles should be flat within ±3 dB from 250 Hz to 7.5 kHz.
	ds, err := loadDataset()
	if err != nil {
		t.Fatalf("loadDataset failed: %v", err)
	}
	freqs := []float64{250, 500, 1000, 2000, 3000, 5000, 7500}
	for _, f := range freqs {
		omega := 2.0 * math.Pi * f / float64(ds.sampleRate)
		var power, count float64
		for _, el := range ds.elevations {
			for _, e := range el.entries {
				for _, ir := range [][]float32{e.left, e.right} {
					var re, im float64
					for n, h := range ir {
						ang := omega * float64(n)
						re += float64(h) * math.Cos(ang)
						im -= float64(h) * math.Sin(ang)
					}
					power += re*re + im*im
					count++
				}
			}
		}
		db := 20.0 * math.Log10(math.Sqrt(power/count)+1e-12)
		if db < -3.0 || db > 3.0 {
			t.Fatalf("diffuse-field response at %.0f Hz out of ±3 dB flatness: %+.2f dB", f, db)
		}
	}
}
