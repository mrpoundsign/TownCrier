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
		preRollCap:        max(1, sampleRate*3/10), // 300 ms pre-roll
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
