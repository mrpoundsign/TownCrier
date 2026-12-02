//go:build !nosherpa

package tts

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sherpa "github.com/k2-fsa/sherpa-onnx-go/sherpa_onnx"
)

// SherpaEngine wraps sherpa-onnx OfflineTts for neural speech synthesis.
type SherpaEngine struct {
	mu             sync.Mutex
	tts            *sherpa.OfflineTts
	family         string
	modelDir       string
	numThreads     int
	useGPU         bool
	maxClauseWords int
	idleTimeout    time.Duration
	idleTimer      *time.Timer
	sampleRate     int
	numSpk         int
	speakerMap     map[string]int
	provider       string
	closed         bool
}

// NewFamilySherpaEngine creates a SherpaEngine for the specified model family ("kokoro", "supertonic", "kitten_mini", "kitten_nano", "piper").
func NewFamilySherpaEngine(family string, modelDir string, numThreads int, useGPU bool) (*SherpaEngine, error) {
	if numThreads <= 0 {
		numThreads = 4
	}
	if family == "" {
		family = ModelKokoro
	}

	e := &SherpaEngine{
		family:         family,
		modelDir:       modelDir,
		numThreads:     numThreads,
		useGPU:         useGPU,
		maxClauseWords: DefaultMaxClauseWords,
	}

	if err := e.ensureLoadedLocked(); err != nil {
		return nil, err
	}

	return e, nil
}

func (e *SherpaEngine) ensureLoadedLocked() error {
	if e.closed {
		return ErrEngineClosed
	}
	if e.tts != nil {
		return nil
	}

	provider := "cpu"
	var config *sherpa.OfflineTtsConfig
	var kokoroModelFile string

	switch e.family {
	case ModelSupertonic:
		config = &sherpa.OfflineTtsConfig{
			Model: sherpa.OfflineTtsModelConfig{
				Supertonic: sherpa.OfflineTtsSupertonicModelConfig{
					DurationPredictor: filepath.Join(e.modelDir, "duration_predictor.int8.onnx"),
					TextEncoder:       filepath.Join(e.modelDir, "text_encoder.int8.onnx"),
					VectorEstimator:   filepath.Join(e.modelDir, "vector_estimator.int8.onnx"),
					Vocoder:           filepath.Join(e.modelDir, "vocoder.int8.onnx"),
					TtsJson:           filepath.Join(e.modelDir, "tts.json"),
					UnicodeIndexer:    filepath.Join(e.modelDir, "unicode_indexer.bin"),
					VoiceStyle:        filepath.Join(e.modelDir, "voice.bin"),
				},
				NumThreads: e.numThreads,
				Debug:      0,
				Provider:   "cpu",
			},
		}
	case ModelKittenMini, ModelKittenNano:
		modelFile := filepath.Join(e.modelDir, "model.int8.onnx")
		for _, candidate := range []string{"model.int8.onnx", "model.fp16.onnx", "model.onnx"} {
			if p := filepath.Join(e.modelDir, candidate); fileExists(p) {
				modelFile = p
				break
			}
		}
		config = &sherpa.OfflineTtsConfig{
			Model: sherpa.OfflineTtsModelConfig{
				Kitten: sherpa.OfflineTtsKittenModelConfig{
					Model:       modelFile,
					Voices:      filepath.Join(e.modelDir, "voices.bin"),
					Tokens:      filepath.Join(e.modelDir, "tokens.txt"),
					DataDir:     filepath.Join(e.modelDir, "espeak-ng-data"),
					LengthScale: 1.0,
				},
				NumThreads: e.numThreads,
				Debug:      0,
				Provider:   "cpu",
			},
		}
	case ModelPiper:
		config = &sherpa.OfflineTtsConfig{
			Model: sherpa.OfflineTtsModelConfig{
				Vits: sherpa.OfflineTtsVitsModelConfig{
					Model:       filepath.Join(e.modelDir, "en_US-libritts-high.onnx"),
					Tokens:      filepath.Join(e.modelDir, "tokens.txt"),
					DataDir:     filepath.Join(e.modelDir, "espeak-ng-data"),
					NoiseScale:  0.667,
					NoiseScaleW: 0.8,
					LengthScale: 1.0,
				},
				NumThreads: e.numThreads,
				Debug:      0,
				Provider:   "cpu",
			},
		}
	default:
		voicesFile := filepath.Join(e.modelDir, "voices.bin")
		tokensFile := filepath.Join(e.modelDir, "tokens.txt")
		dataDir := filepath.Join(e.modelDir, "espeak-ng-data")

		var modelFile string
		if e.useGPU {
			fpModel := filepath.Join(e.modelDir, "model.onnx")
			if _, err := os.Stat(fpModel); err == nil {
				modelFile = fpModel
			} else {
				modelFile = filepath.Join(e.modelDir, "model.int8.onnx")
			}
			provider = "directml"
		} else {
			int8Model := filepath.Join(e.modelDir, "model.int8.onnx")
			if _, err := os.Stat(int8Model); err == nil {
				modelFile = int8Model
			} else {
				modelFile = filepath.Join(e.modelDir, "model.onnx")
			}
		}

		var lexicons []string
		for _, lexName := range []string{"lexicon-us-en.txt", "lexicon-zh.txt"} {
			lexPath := filepath.Join(e.modelDir, lexName)
			if fileExists(lexPath) {
				lexicons = append(lexicons, lexPath)
			}
		}
		lexiconStr := strings.Join(lexicons, ",")
		kokoroModelFile = modelFile

		config = &sherpa.OfflineTtsConfig{
			Model: sherpa.OfflineTtsModelConfig{
				Kokoro: sherpa.OfflineTtsKokoroModelConfig{
					Model:       modelFile,
					Voices:      voicesFile,
					Tokens:      tokensFile,
					DataDir:     dataDir,
					LengthScale: 1.0,
					Lexicon:     lexiconStr,
				},
				NumThreads: e.numThreads,
				Debug:      0,
				Provider:   provider,
			},
		}
	}

	tts := sherpa.NewOfflineTts(config)
	if tts == nil && e.useGPU && (e.family == "" || e.family == ModelKokoro || e.family == ModelKokoroIntl) {
		// Fallback to CPU with INT8 model if DirectML fails on host system
		config.Model.Provider = "cpu"
		int8Model := filepath.Join(e.modelDir, "model.int8.onnx")
		if _, err := os.Stat(int8Model); err == nil {
			config.Model.Kokoro.Model = int8Model
			kokoroModelFile = int8Model
		}
		tts = sherpa.NewOfflineTts(config)
		provider = "cpu"
	}

	if tts == nil {
		return fmt.Errorf("initialize sherpa-onnx OfflineTts (%s) from %s: %w", e.family, e.modelDir, ErrModelNotFound)
	}

	sampleRate := tts.SampleRate()
	if sampleRate <= 0 {
		sampleRate = 24000
	}

	var speakerMap map[string]int
	if kokoroModelFile != "" {
		spkMap, err := ReadONNXSpeakerMap(kokoroModelFile)
		if err != nil {
			log.Printf("[TTS] Could not read speaker metadata from %s (using built-in mapping): %v", kokoroModelFile, err)
		} else if len(spkMap) > 0 {
			speakerMap = spkMap
		}
	}

	e.tts = tts
	e.sampleRate = sampleRate
	e.numSpk = tts.NumSpeakers()
	e.speakerMap = speakerMap
	e.provider = provider

	ReclaimOSMemory()
	return nil
}

// Family returns the model family ID ("kokoro", "supertonic", "kitten_mini", "kitten_nano", "piper").
func (e *SherpaEngine) Family() string {
	return e.family
}

// Provider returns the active execution provider ("directml" or "cpu").
func (e *SherpaEngine) Provider() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.provider
}

// SetMaxClauseWords configures the maximum words per synthesized prosodic clause.
func (e *SherpaEngine) SetMaxClauseWords(maxWords int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if maxWords <= 0 {
		maxWords = DefaultMaxClauseWords
	}
	e.maxClauseWords = maxWords
}

// MaxClauseWords returns the configured maximum words per synthesized prosodic clause.
func (e *SherpaEngine) MaxClauseWords() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.maxClauseWords <= 0 {
		return DefaultMaxClauseWords
	}
	return e.maxClauseWords
}

// SetIdleTimeout configures automatic native model unloading after d of inactivity (0 disables).
func (e *SherpaEngine) SetIdleTimeout(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.idleTimeout = d
	e.resetIdleTimerLocked()
}

func (e *SherpaEngine) resetIdleTimerLocked() {
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
	if e.idleTimeout > 0 && !e.closed && e.tts != nil {
		d := e.idleTimeout
		e.idleTimer = time.AfterFunc(d, e.unloadIfIdle)
	}
}

func (e *SherpaEngine) unloadIfIdle() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.tts == nil {
		return
	}
	log.Printf("[TTS] Unloading idle Kokoro engine after %v of inactivity to reclaim RAM...", e.idleTimeout)
	sherpa.DeleteOfflineTts(e.tts)
	e.tts = nil
	e.speakerMap = nil
	ReclaimOSMemory()
}

func (e *SherpaEngine) generateAudio(text, voiceID string, speed float32) ([]float32, int, error) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, 0, ErrEngineClosed
	}
	if err := e.ensureLoadedLocked(); err != nil {
		e.mu.Unlock()
		return nil, 0, err
	}
	fallbackSR := e.sampleRate
	if fallbackSR <= 0 {
		fallbackSR = 24000
	}
	var sid int
	if e.family == "" || e.family == ModelKokoro || e.family == ModelKokoroIntl {
		sid = ResolveKokoroSpeakerID(voiceID, e.numSpk, e.speakerMap)
	} else {
		sid = ResolveFamilySpeakerID(e.family, voiceID, e.numSpk)
	}
	audio := e.tts.Generate(text, sid, speed)
	e.resetIdleTimerLocked()
	e.mu.Unlock()

	if audio == nil || len(audio.Samples) == 0 {
		return nil, 0, ErrSynthesisFailed
	}

	chunkSR := audio.SampleRate
	if chunkSR <= 0 {
		chunkSR = fallbackSR
	}
	return audio.Samples, chunkSR, nil
}

// SynthesizeStream splits input text into complete sentences and invokes onChunk for each sentence.
// Avoiding mid-sentence splits preserves natural prosody across all neural TTS models.
func (e *SherpaEngine) SynthesizeStream(text string, voiceID string, speed float32, onChunk StreamCallback) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return ErrEngineClosed
	}
	sr := e.sampleRate
	if sr <= 0 {
		sr = 24000
	}
	e.mu.Unlock()

	if text == "" {
		return nil
	}

	if speed <= 0.2 {
		speed = 1.0
	} else if speed > 3.0 {
		speed = 3.0
	}

	clauses := SplitIntoSentences(text)
	if len(clauses) == 0 {
		return nil
	}

	emittedAny := false
	for i, clause := range clauses {
		var (
			chunkSamples []float32
			chunkSR      = sr
		)

		if e.family == ModelSupertonic {
			prepared := NormalizeSupertonicPausePunctuation(clause)
			if prepared == "" {
				continue
			}
			samples, genSR, err := e.generateAudio(prepared, voiceID, speed)
			if err != nil {
				return err
			}
			chunkSamples = samples
			chunkSR = genSR
		} else {
			if e.family == ModelKittenMini || e.family == ModelKittenNano {
				// Kitten v0.8 INT8/FP16 models suffer an 85% amplitude collapse (peak 0.076 vs 0.490)
				// when short phrases end with token ID 5 ('!'). Replacing '!' with '.' preserves full volume and prosody.
				clause = strings.ReplaceAll(clause, "!", ".")
			}

			rawSegments := SplitPauseSegments(clause)
			if len(rawSegments) == 0 {
				continue
			}
			segments := make([]string, 0, len(rawSegments))
			for _, seg := range rawSegments {
				cleaned := CleanEspeakStrayDots(seg)
				if cleaned != "" && hasSpeakableContent(cleaned) {
					segments = append(segments, cleaned)
				}
			}
			if len(segments) == 0 {
				continue
			}

			rendered := make([][]float32, 0, len(segments))
			for j, seg := range segments {
				if len(segments) > 1 && j < len(segments)-1 {
					seg = ensureContinuationComma(seg)
				}
				samples, segSR, err := e.generateAudio(seg, voiceID, speed)
				if err != nil {
					return err
				}
				if segSR > 0 {
					chunkSR = segSR
				}
				rendered = append(rendered, samples)
			}

			if len(rendered) == 1 {
				chunkSamples = rendered[0]
			} else {
				chunkSamples = JoinPauseSegments(rendered, chunkSR, DefaultPausePunctuationMs, speed)
			}
		}

		// Append a brief ~30ms prosodic pause between clauses (except the final clause)
		if i < len(clauses)-1 {
			padLen := chunkSR * 30 / 1000
			if padLen > 0 {
				padded := make([]float32, len(chunkSamples)+padLen)
				copy(padded, chunkSamples)
				chunkSamples = padded
			}
		}

		emittedAny = true
		if onChunk != nil && !onChunk(chunkSamples, chunkSR) {
			return nil
		}
	}

	if !emittedAny && onChunk != nil {
		silenceLen := max(1, sr*emptyPauseFallbackMs/1000)
		onChunk(make([]float32, silenceLen), sr)
	}

	return nil
}

// Synthesize produces float32 PCM samples and sample rate for the input text.
func (e *SherpaEngine) Synthesize(text string, voiceID string, speed float32) ([]float32, int, error) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, 0, ErrEngineClosed
	}
	sr := e.sampleRate
	if sr <= 0 {
		sr = 24000
	}
	e.mu.Unlock()

	if text == "" {
		return []float32{}, sr, nil
	}

	var allSamples []float32
	outSR := sr

	err := e.SynthesizeStream(text, voiceID, speed, func(samples []float32, sampleRate int) bool {
		if sampleRate > 0 {
			outSR = sampleRate
		}
		allSamples = append(allSamples, samples...)
		return true
	})
	if err != nil {
		return nil, 0, err
	}
	if len(allSamples) == 0 {
		return nil, 0, ErrSynthesisFailed
	}

	return allSamples, outSR, nil
}

// Voices returns available voice IDs for this engine's model family.
func (e *SherpaEngine) Voices() []string {
	if spec, ok := ModelSpecByID(e.family); ok && len(spec.Voices) > 0 {
		out := make([]string, len(spec.Voices))
		for i, v := range spec.Voices {
			out[i] = v.ID
		}
		return out
	}
	return KokoroVoiceNames
}

// NumSpeakers returns the total speaker count in the loaded model.
func (e *SherpaEngine) NumSpeakers() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.numSpk
}

// Close destroys the native sherpa-onnx TTS engine and reclaims OS working set memory.
func (e *SherpaEngine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return nil
	}
	e.closed = true

	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}

	if e.tts != nil {
		sherpa.DeleteOfflineTts(e.tts)
		e.tts = nil
		e.speakerMap = nil
	}

	ReclaimOSMemory()
	return nil
}

