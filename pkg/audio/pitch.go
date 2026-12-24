package audio

import "math"

const (
	// MinPitchSemitones is the lowest supported speech pitch shift (-1 octave).
	MinPitchSemitones float32 = -12.0
	// MaxPitchSemitones is the highest supported speech pitch shift (+1 octave).
	MaxPitchSemitones float32 = 12.0

	pitchSnapZeroEpsilon float32 = 0.05
)

const (
	speechMinPitchHz = 65
	speechMaxPitchHz = 400
)

// ClampPitchSemitones clamps a pitch shift in semitones to [-12.0, +12.0],
// sanitizing NaN/Inf to 0 and snapping near-zero values (< 0.05 st) to 0.
func ClampPitchSemitones(semitones float32) float32 {
	if math.IsNaN(float64(semitones)) || math.IsInf(float64(semitones), 0) {
		return 0
	}
	if semitones < MinPitchSemitones {
		return MinPitchSemitones
	}
	if semitones > MaxPitchSemitones {
		return MaxPitchSemitones
	}
	if semitones > -pitchSnapZeroEpsilon && semitones < pitchSnapZeroEpsilon {
		return 0
	}
	return semitones
}

// PitchRatioFromSemitones converts a semitone offset into a frequency ratio (2^(semitones/12)).
func PitchRatioFromSemitones(semitones float32) float64 {
	st := ClampPitchSemitones(semitones)
	if st == 0 {
		return 1.0
	}
	return math.Pow(2.0, float64(st)/12.0)
}

// ShiftPitchSemitones shifts the pitch of mono float32 PCM speech by semitones in [-12, +12]
// while preserving playback duration. Uses a pure-Go speech-tuned pitch-synchronous time-scale
// modifier (Sonic/PICOLA AMDF period matching with raised-cosine overlap-add) paired with
// anti-aliased Catmull-Rom cubic resampling.
//
// When semitones is effectively 0, samples is returned untouched with zero allocations.
func ShiftPitchSemitones(samples []float32, sampleRate int, semitones float32) []float32 {
	st := ClampPitchSemitones(semitones)
	if len(samples) == 0 || sampleRate <= 0 || st == 0 {
		return samples
	}

	ratio := PitchRatioFromSemitones(st)
	stretched := timeScaleSpeech(samples, sampleRate, 1.0/ratio)

	// When pitching up (resampling stride > 1), attenuate harmonics above the new Nyquist
	// before cubic decimation to prevent high-frequency aliasing hiss.
	if ratio > 1.02 {
		cutoffHz := 0.45 * float64(sampleRate) / ratio
		applyLowPassBiquadInPlace(stretched, sampleRate, cutoffHz)
	}

	return resampleCubic(stretched, ratio)
}

// timeScaleSpeech modifies the duration of mono speech PCM by speed (outputLen ≈ inputLen / speed)
// without changing its pitch, using AMDF pitch-period detection and raised-cosine overlap-add.
func timeScaleSpeech(samples []float32, sampleRate int, speed float64) []float32 {
	n := len(samples)
	if n == 0 || sampleRate <= 0 || speed <= 0 || math.Abs(speed-1.0) < 1e-4 {
		out := make([]float32, n)
		copy(out, samples)
		return out
	}

	minPeriod := max(4, sampleRate/speechMaxPitchHz)
	maxPeriod := max(minPeriod+1, sampleRate/speechMinPitchHz)
	if n < 2*maxPeriod {
		out := make([]float32, n)
		copy(out, samples)
		return out
	}

	skip := max(1, sampleRate/4000)
	estCap := max(n, int(float64(n)/speed)+maxPeriod*2)
	out := make([]float32, 0, estCap)

	pos := 0
	prevPeriod := 0
	fracCarry := 0.0

	if speed < 1.0 {
		// Time-stretch (insert one pitch period per cycle) so upspeed resampling preserves duration.
		for pos+2*maxPeriod <= n {
			p := findSpeechPitchPeriod(samples, pos, minPeriod, maxPeriod, skip, prevPeriod)
			prevPeriod = p

			exactConsume := float64(p)*speed/(1.0-speed) + fracCarry
			consume := max(p, int(math.Floor(exactConsume)))
			fracCarry = exactConsume - float64(consume)

			// 1. Copy first pitch period A = samples[pos : pos+p]
			out = append(out, samples[pos:pos+p]...)
			// 2. Crossfade B -> A so boundaries stay C0/C1 continuous at both ends
			out = appendOverlapAdd(out, samples[pos+p:pos+2*p], samples[pos:pos+p])
			// 3. Copy remaining passthrough samples beyond p before the next splice
			if consume > p {
				end := min(pos+consume, n)
				out = append(out, samples[pos+p:end]...)
				if end >= n {
					pos = n
					break
				}
			}
			pos += consume
		}
	} else {
		// Time-compress (skip one pitch period per cycle) so downspeed resampling preserves duration.
		for pos+2*maxPeriod <= n {
			p := findSpeechPitchPeriod(samples, pos, minPeriod, maxPeriod, skip, prevPeriod)
			prevPeriod = p

			exactOut := float64(p)/(speed-1.0) + fracCarry
			outStep := max(p, int(math.Floor(exactOut)))
			fracCarry = exactOut - float64(outStep)

			// 1. Crossfade A -> B, collapsing 2*p input samples into p output samples
			out = appendOverlapAdd(out, samples[pos:pos+p], samples[pos+p:pos+2*p])
			// 2. Copy remaining passthrough samples after the collapsed period
			extra := outStep - p
			if extra > 0 {
				copyStart := pos + 2*p
				copyEnd := min(copyStart+extra, n)
				if copyEnd > copyStart {
					out = append(out, samples[copyStart:copyEnd]...)
				}
				if copyEnd >= n {
					pos = n
					break
				}
			}
			pos += outStep + p
		}
	}

	if pos < n {
		out = append(out, samples[pos:]...)
	}
	return out
}

// findSpeechPitchPeriod estimates the local fundamental pitch period in [minPeriod, maxPeriod]
// using coarse-to-fine normalized AMDF (Average Magnitude Difference Function) with continuity bias.
func findSpeechPitchPeriod(samples []float32, pos, minPeriod, maxPeriod, skip, prevPeriod int) int {
	// Fast silence guard: avoid erratic period jumps across pauses/breaths.
	var maxAbs float32
	checkEnd := min(len(samples), pos+maxPeriod)
	for i := pos; i < checkEnd; i += skip {
		v := samples[i]
		if v < 0 {
			v = -v
		}
		if v > maxAbs {
			maxAbs = v
		}
	}
	if maxAbs < 1e-4 {
		if prevPeriod >= minPeriod && prevPeriod <= maxPeriod {
			return prevPeriod
		}
		return (minPeriod + maxPeriod) / 2
	}

	evalAMDF := func(period, step int) float64 {
		var sum float64
		count := 0
		for i := 0; i < period; i += step {
			d := float64(samples[pos+i]) - float64(samples[pos+period+i])
			if d < 0 {
				d = -d
			}
			sum += d
			count++
		}
		if count == 0 {
			return math.Inf(1)
		}
		return sum / float64(count)
	}

	// Coarse scan across [minPeriod, maxPeriod] stepping by skip.
	bestPeriod := minPeriod
	bestDiff := math.Inf(1)
	for p := minPeriod; p <= maxPeriod; p += skip {
		diff := evalAMDF(p, skip)
		if diff < bestDiff {
			bestDiff = diff
			bestPeriod = p
		}
	}

	// Fine scan around the coarse minimum.
	if skip > 1 {
		fineLo := max(minPeriod, bestPeriod-skip)
		fineHi := min(maxPeriod, bestPeriod+skip)
		fineStep := max(1, skip/2)
		bestDiff = math.Inf(1)
		for p := fineLo; p <= fineHi; p++ {
			diff := evalAMDF(p, fineStep)
			if diff < bestDiff {
				bestDiff = diff
				bestPeriod = p
			}
		}
	}

	// Continuity bias (prevents octave doubling / sub-harmonic jumps on voiced vowels).
	if prevPeriod >= minPeriod && prevPeriod <= maxPeriod {
		prevDiff := evalAMDF(prevPeriod, max(1, skip/2))
		if prevDiff <= bestDiff*1.18 {
			return prevPeriod
		}
	}
	return bestPeriod
}

// appendOverlapAdd appends a raised-cosine crossfade from a (weight 1->0) to b (weight 0->1).
func appendOverlapAdd(dst, a, b []float32) []float32 {
	n := min(len(a), len(b))
	if n <= 0 {
		return dst
	}
	invN := math.Pi / float64(n)
	for i := range n {
		wIn := float32(0.5 * (1.0 - math.Cos(float64(i)*invN)))
		wOut := 1.0 - wIn
		dst = append(dst, a[i]*wOut+b[i]*wIn)
	}
	return dst
}

// applyLowPassBiquadInPlace applies a 2nd-order Butterworth low-pass filter in-place.
func applyLowPassBiquadInPlace(samples []float32, sampleRate int, cutoffHz float64) {
	if len(samples) == 0 || sampleRate <= 0 {
		return
	}
	nyquist := 0.5 * float64(sampleRate)
	if cutoffHz <= 0 || cutoffHz >= nyquist*0.96 {
		return
	}

	omega := 2.0 * math.Pi * cutoffHz / float64(sampleRate)
	sinW := math.Sin(omega)
	cosW := math.Cos(omega)
	alpha := sinW / math.Sqrt2 // Q = 1/sqrt(2) Butterworth

	b0 := (1.0 - cosW) * 0.5
	b1 := 1.0 - cosW
	b2 := b0
	a0 := 1.0 + alpha
	a1 := -2.0 * cosW
	a2 := 1.0 - alpha

	nb0 := b0 / a0
	nb1 := b1 / a0
	nb2 := b2 / a0
	na1 := a1 / a0
	na2 := a2 / a0

	var x1, x2, y1, y2 float64
	for i, s := range samples {
		x0 := float64(s)
		if math.IsNaN(x0) || math.IsInf(x0, 0) {
			x0 = 0
		}
		y0 := nb0*x0 + nb1*x1 + nb2*x2 - na1*y1 - na2*y2
		x2, x1 = x1, x0
		y2, y1 = y1, y0
		samples[i] = float32(y0)
	}
}

// resampleCubic resamples mono float32 PCM by stepping through input at stride ratio using
// Catmull-Rom cubic interpolation.
func resampleCubic(samples []float32, ratio float64) []float32 {
	n := len(samples)
	if n == 0 || ratio <= 0 || math.Abs(ratio-1.0) < 1e-6 {
		return samples
	}
	outLen := max(1, int(math.Round(float64(n)/ratio)))
	out := make([]float32, outLen)
	last := n - 1

	at := func(idx int) float64 {
		var raw float64
		switch {
		case idx < 0:
			raw = float64(samples[0])
		case idx > last:
			raw = float64(samples[last])
		default:
			raw = float64(samples[idx])
		}
		if math.IsNaN(raw) || math.IsInf(raw, 0) {
			return 0
		}
		return raw
	}

	for i := range outLen {
		pos := float64(i) * ratio
		idx := int(pos)
		t := pos - float64(idx)

		y0 := at(idx - 1)
		y1 := at(idx)
		y2 := at(idx + 1)
		y3 := at(idx + 2)

		a0 := -0.5*y0 + 1.5*y1 - 1.5*y2 + 0.5*y3
		a1 := y0 - 2.5*y1 + 2.0*y2 - 0.5*y3
		a2 := -0.5*y0 + 0.5*y2
		a3 := y1

		v := ((a0*t+a1)*t+a2)*t + a3
		switch {
		case math.IsNaN(v) || math.IsInf(v, 0):
			v = 0
		case v > 1.0:
			v = 1.0
		case v < -1.0:
			v = -1.0
		}
		out[i] = float32(v)
	}
	return out
}
