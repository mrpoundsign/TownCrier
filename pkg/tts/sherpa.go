//go:build !nosherpa

package tts

import (
	"fmt"
	"log"
	"maps"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sherpa "github.com/k2-fsa/sherpa-onnx-go/sherpa_onnx"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// SherpaEngine wraps sherpa-onnx OfflineTts for neural speech synthesis.
type SherpaEngine struct {
	mu              sync.Mutex
	tts             *sherpa.OfflineTts
	family          string
	modelDir        string
	numThreads      int
	useGPU          bool
	computeMode     string
	maxClauseWords  int
	idleTimeout     time.Duration
	idleTimer       *time.Timer
	sampleRate      int
	numSpk          int
	speakerMap      map[string]int
	blendSpeakerMap map[string]int
	customBlends    []config.CustomVoiceBlend
	previewBlend    *config.CustomVoiceBlend
	provider        string
	closed          bool
}

// NewFamilySherpaEngine creates a SherpaEngine for the specified model family ("kokoro", "supertonic", "kitten_mini", "kitten_nano", "piper").
func NewFamilySherpaEngine(family string, modelDir string, numThreads int, useGPU bool) (*SherpaEngine, error) {
	return NewFamilySherpaEngineWithComputeMode(family, modelDir, numThreads, NormalizeComputeMode("", useGPU))
}

// NewFamilySherpaEngineWithComputeMode creates a SherpaEngine using an explicit compute mode
// ("gpu", "cpu_fast", or "cpu_low_ram").
func NewFamilySherpaEngineWithComputeMode(family string, modelDir string, numThreads int, computeMode string) (*SherpaEngine, error) {
	if numThreads <= 0 {
		numThreads = 4
	}
	if family == "" {
		family = ModelKokoro
	}
	normMode := NormalizeComputeMode(computeMode, false)

	e := &SherpaEngine{
		family:         family,
		modelDir:       modelDir,
		numThreads:     numThreads,
		useGPU:         normMode == ComputeModeGPU,
		computeMode:    normMode,
		maxClauseWords: DefaultMaxClauseWords,
		customBlends:   filterBlendsForFamily(family, AllEngineBlends()),
	}

	if err := e.ensureLoadedLocked(); err != nil {
		return nil, err
	}

	return e, nil
}

func filterBlendsForFamily(family string, blends []config.CustomVoiceBlend) []config.CustomVoiceBlend {
	canonFam := CanonicalBlendFamily(family)
	if canonFam == "" || len(blends) == 0 {
		return nil
	}
	norm := config.NormalizeCustomVoiceBlends(blends)
	var out []config.CustomVoiceBlend
	for _, b := range norm {
		if CanonicalBlendFamily(b.Family) == canonFam {
			out = append(out, b)
		}
	}
	return out
}

func clonePreviewForFamily(family string, preview *config.CustomVoiceBlend) *config.CustomVoiceBlend {
	if preview == nil {
		return nil
	}
	canonFam := CanonicalBlendFamily(family)
	if canonFam == "" || CanonicalBlendFamily(preview.Family) != canonFam {
		return nil
	}
	pb, err := MakePreviewBlend(*preview)
	if err != nil {
		return nil
	}
	return &pb
}

func blendsEqual(a, b []config.CustomVoiceBlend) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Family != b[i].Family || a[i].VoiceA != b[i].VoiceA || a[i].VoiceB != b[i].VoiceB {
			return false
		}
		if math.Abs(float64(a[i].WeightB-b[i].WeightB)) > 1e-6 {
			return false
		}
	}
	return true
}

func previewEqual(a, b *config.CustomVoiceBlend) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.ID == b.ID && a.Family == b.Family && a.VoiceA == b.VoiceA && a.VoiceB == b.VoiceB && math.Abs(float64(a.WeightB-b.WeightB)) <= 1e-6
}

// SetCustomBlends updates the custom voice blends stored on this engine for its next load.
func (e *SherpaEngine) SetCustomBlends(blends []config.CustomVoiceBlend, preview *config.CustomVoiceBlend) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.customBlends = filterBlendsForFamily(e.family, blends)
	e.previewBlend = clonePreviewForFamily(e.family, preview)
}

// ReloadWithBlends rebuilds derived blended voice assets and reloads the native engine only if
// the effective blend set for this engine's model family changed.
func (e *SherpaEngine) ReloadWithBlends(blends []config.CustomVoiceBlend, preview *config.CustomVoiceBlend) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return ErrEngineClosed
	}
	nextBlends := filterBlendsForFamily(e.family, blends)
	nextPreview := clonePreviewForFamily(e.family, preview)
	if e.tts != nil && blendsEqual(e.customBlends, nextBlends) && previewEqual(e.previewBlend, nextPreview) {
		return nil
	}

	e.customBlends = nextBlends
	e.previewBlend = nextPreview
	if e.tts != nil {
		sherpa.DeleteOfflineTts(e.tts)
		e.tts = nil
		e.speakerMap = nil
		e.blendSpeakerMap = nil
		ReclaimOSMemory()
	}
	return e.ensureLoadedLocked()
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
	var kokoroINT8Fallback string

	var preparedBlends *PreparedBlends
	if canonFam := CanonicalBlendFamily(e.family); canonFam != "" {
		pb, pbErr := PrepareFamilyBlends(canonFam, e.modelDir, e.customBlends, e.previewBlend)
		if pbErr != nil {
			log.Printf("[TTS] Failed to prepare custom blends for %s (falling back to stock voices): %v", e.family, pbErr)
		} else {
			preparedBlends = pb
		}
	}

	switch e.family {
	case ModelSupertonic:
		voiceStylePath := filepath.Join(e.modelDir, "voice.bin")
		if preparedBlends != nil && preparedBlends.BlendedVoicesPath != "" {
			voiceStylePath = preparedBlends.BlendedVoicesPath
		}
		config = &sherpa.OfflineTtsConfig{
			Model: sherpa.OfflineTtsModelConfig{
				Supertonic: sherpa.OfflineTtsSupertonicModelConfig{
					DurationPredictor: filepath.Join(e.modelDir, "duration_predictor.int8.onnx"),
					TextEncoder:       filepath.Join(e.modelDir, "text_encoder.int8.onnx"),
					VectorEstimator:   filepath.Join(e.modelDir, "vector_estimator.int8.onnx"),
					Vocoder:           filepath.Join(e.modelDir, "vocoder.int8.onnx"),
					TtsJson:           filepath.Join(e.modelDir, "tts.json"),
					UnicodeIndexer:    filepath.Join(e.modelDir, "unicode_indexer.bin"),
					VoiceStyle:        voiceStylePath,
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
		fpModel := filepath.Join(e.modelDir, "model.onnx")
		int8Model := filepath.Join(e.modelDir, "model.int8.onnx")
		if preparedBlends != nil {
			if preparedBlends.BlendedVoicesPath != "" {
				voicesFile = preparedBlends.BlendedVoicesPath
			}
			if preparedBlends.BlendedFP32ModelPath != "" {
				fpModel = preparedBlends.BlendedFP32ModelPath
			}
			if preparedBlends.BlendedINT8ModelPath != "" {
				int8Model = preparedBlends.BlendedINT8ModelPath
			}
		}
		kokoroINT8Fallback = int8Model
		tokensFile := filepath.Join(e.modelDir, "tokens.txt")
		dataDir := filepath.Join(e.modelDir, "espeak-ng-data")

		gpuProv := DetectRuntimeGPUProvider()
		effMode := e.computeMode
		if effMode == "" {
			effMode = NormalizeComputeMode("", e.useGPU)
		}
		useFP32, selProvider := selectKokoroModelAndProviderForMode(effMode, gpuProv, fileExists(fpModel), fileExists(int8Model))
		modelFile := int8Model
		if useFP32 {
			modelFile = fpModel
		}
		provider = selProvider
		if effMode == ComputeModeGPU && provider == "cpu" {
			log.Printf("[TTS] ONNX Runtime DLLs are CPU-only (no CUDA or DirectML support detected); using FP32 CPU mode for %s.", e.family)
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
	if tts == nil && provider != "cpu" && (e.family == "" || e.family == ModelKokoro || e.family == ModelKokoroIntl) {
		// Fallback to CPU if DirectML/CUDA fails at runtime on host system
		config.Model.Provider = "cpu"
		if !e.useGPU && kokoroINT8Fallback != "" && fileExists(kokoroINT8Fallback) {
			config.Model.Kokoro.Model = kokoroINT8Fallback
			kokoroModelFile = kokoroINT8Fallback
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
	if preparedBlends != nil && len(preparedBlends.SpeakerMap) > 0 {
		e.blendSpeakerMap = maps.Clone(preparedBlends.SpeakerMap)
	} else {
		e.blendSpeakerMap = nil
	}
	e.provider = provider

	ReclaimOSMemory()
	return nil
}

func selectKokoroModelAndProvider(useGPU bool, gpuProv string, hasFP32, hasINT8 bool) (useFP32 bool, provider string) {
	return selectKokoroModelAndProviderForMode(NormalizeComputeMode("", useGPU), gpuProv, hasFP32, hasINT8)
}

func selectKokoroModelAndProviderForMode(mode string, gpuProv string, hasFP32, hasINT8 bool) (useFP32 bool, provider string) {
	normProv := strings.ToLower(strings.TrimSpace(gpuProv))
	hasGPUProv := normProv != "" && normProv != "cpu"
	switch NormalizeComputeMode(mode, false) {
	case ComputeModeGPU:
		if hasGPUProv {
			return hasFP32 || !hasINT8, normProv
		}
		return hasFP32 || !hasINT8, "cpu"
	case ComputeModeCPUFast:
		return hasFP32 || !hasINT8, "cpu"
	default: // ComputeModeCPULowRAM
		return !hasINT8 && hasFP32, "cpu"
	}
}

// Family returns the model family ID ("kokoro", "supertonic", "kitten_mini", "kitten_nano", "piper").
func (e *SherpaEngine) Family() string {
	return e.family
}

// Provider returns the active execution provider ("directml", "cuda", "coreml", or "cpu").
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
	canonVoice := strings.ToLower(strings.TrimSpace(VoiceIDFromLabel(voiceID)))
	var sid int
	if id, ok := e.blendSpeakerMap[canonVoice]; ok && (e.numSpk <= 0 || id < e.numSpk) {
		sid = id
	} else if e.family == "" || e.family == ModelKokoro || e.family == ModelKokoroIntl {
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
	customOpts := CustomVoiceOptionsForFamily(e.family)
	var out []string
	if spec, ok := ModelSpecByID(e.family); ok && len(spec.Voices) > 0 {
		out = make([]string, 0, len(spec.Voices)+len(customOpts))
		for _, v := range spec.Voices {
			out = append(out, v.ID)
		}
	} else {
		out = make([]string, 0, len(KokoroVoiceNames)+len(customOpts))
		out = append(out, KokoroVoiceNames...)
	}
	for _, opt := range customOpts {
		out = append(out, opt.ID)
	}
	return out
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
		e.blendSpeakerMap = nil
	}

	ReclaimOSMemory()
	return nil
}

