package stt

import "slices"

// partialAccumulator buffers in-progress speech PCM frames (with a short pre-roll ring)
// so interim Whisper snapshots can be emitted before Silero VAD finishes an utterance.
type partialAccumulator struct {
	sampleRate          int
	preRollCap          int
	minPartialSamples   int
	stepSamples         int
	maxBufSamples       int
	preRoll             []float32
	activeBuf           []float32
	samplesSincePartial int
	inSpeech            bool
}

func newPartialAccumulator(sampleRate, minSpeechMs, partialIntervalMs, maxSpeechSeconds int) *partialAccumulator {
	if sampleRate <= 0 {
		sampleRate = DefaultSampleRate
	}
	if partialIntervalMs <= 0 {
		partialIntervalMs = DefaultPartialIntervalMs
	}
	if maxSpeechSeconds <= 0 {
		maxSpeechSeconds = DefaultMaxSpeechSec
	}
	minMs := max(minSpeechMs, 500)
	return &partialAccumulator{
		sampleRate:        sampleRate,
		preRollCap:        max(1, sampleRate*DefaultPreRollMs/1000),
		minPartialSamples: sampleRate * minMs / 1000,
		stepSamples:       max(1, sampleRate*partialIntervalMs/1000),
		maxBufSamples:     max(sampleRate, sampleRate*maxSpeechSeconds),
	}
}

func (a *partialAccumulator) appendChunk(samples []float32, speechActive bool) {
	if len(samples) == 0 {
		return
	}
	if !speechActive {
		a.activeBuf = a.activeBuf[:0]
		a.samplesSincePartial = 0
		a.inSpeech = false
		a.preRoll = append(a.preRoll, samples...)
		if len(a.preRoll) > a.preRollCap {
			copy(a.preRoll, a.preRoll[len(a.preRoll)-a.preRollCap:])
			a.preRoll = a.preRoll[:a.preRollCap]
		}
		return
	}

	if !a.inSpeech {
		a.activeBuf = append(a.activeBuf[:0], a.preRoll...)
		a.preRoll = a.preRoll[:0]
		a.samplesSincePartial = 0
		a.inSpeech = true
	}

	a.activeBuf = append(a.activeBuf, samples...)
	if len(a.activeBuf) > a.maxBufSamples {
		excess := len(a.activeBuf) - a.maxBufSamples
		copy(a.activeBuf, a.activeBuf[excess:])
		a.activeBuf = a.activeBuf[:a.maxBufSamples]
	}
	a.samplesSincePartial += len(samples)
}

func (a *partialAccumulator) finishStep(emittedFinal bool, afterSpeech bool) []float32 {
	if emittedFinal || !afterSpeech {
		a.activeBuf = a.activeBuf[:0]
		a.samplesSincePartial = 0
		a.inSpeech = afterSpeech
		return nil
	}
	if !a.inSpeech || len(a.activeBuf) < a.minPartialSamples || a.samplesSincePartial < a.stepSamples {
		return nil
	}
	a.samplesSincePartial = 0
	return slices.Clone(a.activeBuf)
}

func (a *partialAccumulator) reset(clearPreRoll bool) {
	a.activeBuf = a.activeBuf[:0]
	a.samplesSincePartial = 0
	a.inSpeech = false
	if clearPreRoll {
		a.preRoll = a.preRoll[:0]
	}
}

// vadPreRollRing retains recent PCM frames with absolute stream offsets so finalized
// Silero VAD segments include leading pre-roll context right before speech detection.
type vadPreRollRing struct {
	buf            []float32
	capSamples     int
	preRollSamples int
	writePos       int
	totalSamples   int64
	lastEmittedEnd int64
}

func newVadPreRollRing(sampleRate, preRollMs, maxSpeechSeconds int) *vadPreRollRing {
	if sampleRate <= 0 {
		sampleRate = DefaultSampleRate
	}
	if preRollMs <= 0 {
		preRollMs = DefaultPreRollMs
	}
	if maxSpeechSeconds <= 0 {
		maxSpeechSeconds = DefaultMaxSpeechSec
	}
	preRoll := max(1, sampleRate*preRollMs/1000)
	capSec := max(maxSpeechSeconds+4, 20)
	capSamples := max(capSec*sampleRate, preRoll*2)
	return &vadPreRollRing{
		buf:            make([]float32, capSamples),
		capSamples:     capSamples,
		preRollSamples: preRoll,
	}
}

func (r *vadPreRollRing) appendSamples(samples []float32) {
	n := len(samples)
	if n == 0 || r.capSamples <= 0 {
		return
	}
	if n >= r.capSamples {
		copy(r.buf, samples[n-r.capSamples:])
		r.writePos = 0
		r.totalSamples += int64(n)
		return
	}
	first := min(n, r.capSamples-r.writePos)
	copy(r.buf[r.writePos:], samples[:first])
	if first < n {
		copy(r.buf, samples[first:])
	}
	r.writePos = (r.writePos + n) % r.capSamples
	r.totalSamples += int64(n)
}

func (r *vadPreRollRing) reset() {
	r.writePos = 0
	r.totalSamples = 0
	r.lastEmittedEnd = 0
}

func (r *vadPreRollRing) prependPreRoll(segStart int, segSamples []float32) []float32 {
	if len(segSamples) == 0 {
		return nil
	}
	start := int64(segStart)
	segEnd := start + int64(len(segSamples))
	oldest := max(int64(0), r.totalSamples-int64(r.capSamples))
	if start <= oldest || start > r.totalSamples {
		r.lastEmittedEnd = max(r.lastEmittedEnd, segEnd)
		return slices.Clone(segSamples)
	}
	wantStart := max(start-int64(r.preRollSamples), oldest, r.lastEmittedEnd)
	r.lastEmittedEnd = max(r.lastEmittedEnd, segEnd)
	if wantStart >= start {
		return slices.Clone(segSamples)
	}

	preLen := int(start - wantStart)
	out := make([]float32, preLen+len(segSamples))
	dist := int(r.totalSamples - wantStart)
	ringIdx := (r.writePos - dist%r.capSamples + r.capSamples) % r.capSamples
	first := min(preLen, r.capSamples-ringIdx)
	copy(out[:first], r.buf[ringIdx:ringIdx+first])
	if first < preLen {
		copy(out[first:preLen], r.buf[:preLen-first])
	}
	copy(out[preLen:], segSamples)
	return out
}
