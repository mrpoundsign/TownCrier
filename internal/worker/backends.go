package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// LogFunc receives formatted diagnostic log lines from worker backends and runner.
type LogFunc func(format string, args ...any)

func defaultLogf(format string, args ...any) {
	log.Printf(format, args...)
}

// --- TTS Backend ---

// TTSBackend implements remote.TTSBackend using local sherpa-onnx TTS models.
type TTSBackend struct {
	mu            sync.Mutex
	modelDir      string
	threads       int
	useGPU        bool
	maxClause     int
	idleUnloadMin int
	logf          LogFunc
	eng           *tts.MultiEngine
	loadedSet     map[string]bool
	allowedSet    map[string]bool
	blends        []config.CustomVoiceBlend
}

// NewTTSBackend initializes a local multi-family TTS backend for the worker.
func NewTTSBackend(modelDir string, threads int, useGPU bool, maxClause, idleUnloadMin int, logf LogFunc, allowedFamilies ...string) *TTSBackend {
	if logf == nil {
		logf = defaultLogf
	}
	var allowedSet map[string]bool
	if len(allowedFamilies) > 0 {
		allowedSet = make(map[string]bool, len(allowedFamilies))
		for _, fam := range allowedFamilies {
			norm := strings.ToLower(strings.TrimSpace(fam))
			if norm == tts.ModelKokoroIntl {
				norm = tts.ModelKokoro
			}
			if norm != "" {
				allowedSet[norm] = true
			}
		}
		if len(allowedSet) == 0 {
			allowedSet = nil
		}
	}
	b := &TTSBackend{
		modelDir:      modelDir,
		threads:       max(threads, 1),
		useGPU:        useGPU,
		maxClause:     max(maxClause, 4),
		idleUnloadMin: idleUnloadMin,
		logf:          logf,
		loadedSet:     make(map[string]bool),
		allowedSet:    allowedSet,
	}
	b.reloadInstalledLocked()
	return b
}

func (b *TTSBackend) effectiveUseGPU() bool {
	return b.useGPU
}

func (b *TTSBackend) installedFamiliesLocked() []string {
	var out []string
	useGPU := b.effectiveUseGPU()
	for _, spec := range tts.AllModelFamilies {
		if spec.ID == tts.ModelKokoroIntl {
			continue
		}
		if len(b.allowedSet) > 0 && !b.allowedSet[spec.ID] {
			continue
		}
		if tts.IsModelFamilyInstalled(b.modelDir, spec.ID, useGPU) {
			out = append(out, spec.ID)
		}
	}
	return out
}

func (b *TTSBackend) reloadInstalledLocked() {
	installed := b.installedFamiliesLocked()
	if len(installed) == 0 {
		return
	}
	if b.eng != nil {
		_ = b.eng.Close()
		b.eng = nil
		tts.ReclaimOSMemory()
	}
	tts.SetCustomVoiceBlends(b.blends)
	eng, err := tts.NewMultiEngine(b.modelDir, installed, b.threads, b.effectiveUseGPU(), b.maxClause, b.idleUnloadMin)
	if err != nil {
		b.logf("[Worker-TTS] Warning: could not load installed families %v: %v", installed, err)
		return
	}
	b.eng = eng
	b.loadedSet = make(map[string]bool, len(installed))
	for _, fam := range eng.LoadedFamilies() {
		b.loadedSet[fam] = true
	}
}

// EnsureModel downloads (if needed) and loads a TTS model family.
func (b *TTSBackend) EnsureModel(ctx context.Context, family string, onProgress remote.ProgressCallback) (remote.ModelState, error) {
	fam := strings.ToLower(strings.TrimSpace(family))
	if fam == tts.ModelKokoroIntl {
		fam = tts.ModelKokoro
	}
	spec, ok := tts.ModelSpecByID(fam)
	display := fam
	if ok && spec.ShortName != "" {
		display = spec.ShortName
	}

	useGPU := b.effectiveUseGPU()
	if !tts.IsModelFamilyInstalled(b.modelDir, fam, useGPU) {
		lastPct := -1
		prog := func(cur, tot int64) {
			if tot <= 0 || onProgress == nil {
				return
			}
			pct := min(max(int(cur*100/tot), 0), 99)
			if pct != lastPct {
				lastPct = pct
				onProgress(pct, "Downloading "+display)
			}
		}
		if fam == tts.ModelKokoro {
			if err := tts.DownloadKokoroModelForModeWithContext(ctx, b.modelDir, useGPU, prog); err != nil {
				return remote.ModelState{}, err
			}
		} else {
			if err := tts.DownloadModelFamilyWithContext(ctx, b.modelDir, fam, useGPU, prog); err != nil {
				return remote.ModelState{}, err
			}
		}
	}

	if onProgress != nil {
		onProgress(100, "Loading "+display)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadedSet[fam] || b.eng == nil {
		b.reloadInstalledLocked()
	}
	loaded := b.loadedSet[fam]
	prov := "CPU"
	if b.eng != nil {
		prov = b.eng.Provider()
	}
	if !loaded {
		return remote.ModelState{}, fmt.Errorf("downloaded %s but engine failed to load", fam)
	}
	return remote.ModelState{
		Kind:        remote.ModelKindTTS,
		ID:          fam,
		DisplayName: display,
		Status:      remote.ModelStatusReady,
		ProgressPct: 100,
		Loaded:      loaded,
		Provider:    prov,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// InspectModels reports installed and loaded TTS model families.
func (b *TTSBackend) InspectModels() []remote.ModelState {
	b.mu.Lock()
	defer b.mu.Unlock()
	statuses := tts.InspectAllLocalModelStatuses(b.modelDir, b.effectiveUseGPU())
	var out []remote.ModelState
	for _, spec := range tts.AllModelFamilies {
		if spec.ID == tts.ModelKokoroIntl {
			continue
		}
		if len(b.allowedSet) > 0 && !b.allowedSet[spec.ID] {
			continue
		}
		st := statuses[spec.ID]
		if !st.Installed && !b.loadedSet[spec.ID] {
			continue
		}
		stateStr := remote.ModelStatusNotInstalled
		if b.loadedSet[spec.ID] {
			stateStr = remote.ModelStatusReady
		} else if st.Installed {
			stateStr = remote.ModelStatusLoading
		}
		prov := ""
		if b.eng != nil {
			prov = b.eng.FamilyProvider(spec.ID)
			if prov == "" {
				prov = b.eng.Provider()
			}
		}
		out = append(out, remote.ModelState{
			Kind:            remote.ModelKindTTS,
			ID:              spec.ID,
			DisplayName:     spec.ShortName,
			Status:          stateStr,
			ProgressPct:     100,
			Loaded:          b.loadedSet[spec.ID],
			Provider:        prov,
			UpdateAvailable: st.UpdateAvailable,
			UpdateReason:    st.Reason,
			InstalledAt:     st.InstalledAt,
		})
	}
	return out
}

// SyncBlends propagates custom voice blend definitions into the active TTS engine.
func (b *TTSBackend) SyncBlends(blends []config.CustomVoiceBlend) error {
	b.mu.Lock()
	b.blends = slices.Clone(blends)
	eng := b.eng
	b.mu.Unlock()

	if eng != nil {
		return eng.SyncCustomBlends(blends)
	}
	tts.SetCustomVoiceBlends(blends)
	return nil
}

// CheckUpdates checks upstream manifests for installed TTS model updates.
func (b *TTSBackend) CheckUpdates(ctx context.Context) ([]remote.ModelUpdateInfo, error) {
	statuses, err := tts.CheckModelUpdates(ctx, b.modelDir, b.useGPU)
	if err != nil {
		return nil, err
	}
	outdated := tts.OutdatedModelFamilies(statuses)
	outdatedSet := make(map[string]bool, len(outdated))
	for _, f := range outdated {
		outdatedSet[f] = true
	}

	var res []remote.ModelUpdateInfo
	for _, spec := range tts.AllModelFamilies {
		if spec.ID == tts.ModelKokoroIntl {
			continue
		}
		st, ok := statuses[spec.ID]
		if !ok || !st.Installed {
			continue
		}
		res = append(res, remote.ModelUpdateInfo{
			ID:              spec.ID,
			DisplayName:     spec.ShortName,
			UpdateAvailable: outdatedSet[spec.ID] || st.UpdateAvailable,
			Reason:          st.Reason,
		})
	}
	return res, nil
}

// ApplyUpdates downloads updated TTS weights and reloads the engine.
func (b *TTSBackend) ApplyUpdates(ctx context.Context, families []string, onProgress remote.ProgressCallback) error {
	b.mu.Lock()
	if b.eng != nil {
		_ = b.eng.Close()
		b.eng = nil
		b.loadedSet = make(map[string]bool)
		tts.ReclaimOSMemory()
	}
	b.mu.Unlock()

	var firstErr error
	for _, fam := range families {
		if ctx.Err() != nil {
			firstErr = ctx.Err()
			break
		}
		err := tts.ForceUpdateModelFamilyWithContext(ctx, b.modelDir, fam, b.useGPU, func(cur, tot int64) {
			if tot > 0 && onProgress != nil {
				onProgress(min(int(cur*100/tot), 99), "Updating "+fam)
			}
		})
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	b.mu.Lock()
	b.reloadInstalledLocked()
	b.mu.Unlock()
	return firstErr
}

// Synthesize generates PCM audio for text using the given voice and speed.
func (b *TTSBackend) Synthesize(text, voiceID string, speed float32) ([]float32, int, error) {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return nil, 0, tts.ErrModelNotFound
	}
	return eng.Synthesize(text, voiceID, speed)
}

// SynthesizeStream streams synthesized PCM clauses via onChunk.
func (b *TTSBackend) SynthesizeStream(text, voiceID string, speed float32, onChunk func([]float32, int) bool) error {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return tts.ErrModelNotFound
	}
	return eng.SynthesizeStream(text, voiceID, speed, onChunk)
}

// Voices returns available voices across loaded TTS engines.
func (b *TTSBackend) Voices() []string {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return nil
	}
	return eng.Voices()
}

// NumSpeakers returns total speaker count across loaded TTS engines.
func (b *TTSBackend) NumSpeakers() int {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return 0
	}
	return eng.NumSpeakers()
}

// LoadedFamilies returns loaded TTS model family IDs.
func (b *TTSBackend) LoadedFamilies() []string {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return nil
	}
	return eng.LoadedFamilies()
}

// Provider reports the active TTS execution provider.
func (b *TTSBackend) Provider() string {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return "none"
	}
	return eng.Provider()
}

// Close releases active TTS engine resources.
func (b *TTSBackend) Close() error {
	b.mu.Lock()
	eng := b.eng
	b.eng = nil
	b.loadedSet = make(map[string]bool)
	b.mu.Unlock()
	if eng != nil {
		return eng.Close()
	}
	return nil
}

// --- STT Backend ---

// STTBackend implements remote.STTBackend using local Whisper engines or a whisper.cpp sidecar URL.
type STTBackend struct {
	mu         sync.Mutex
	modelDir   string
	threads    int
	useGPU     bool
	whisperURL string
	engines    map[string]stt.Engine
	httpCli    *http.Client
}

// NewSTTBackend constructs a speech-to-text backend for the worker.
func NewSTTBackend(modelDir string, threads int, useGPU bool, whisperURL string) *STTBackend {
	return &STTBackend{
		modelDir:   modelDir,
		threads:    max(threads, 1),
		useGPU:     useGPU,
		whisperURL: strings.TrimRight(strings.TrimSpace(whisperURL), "/"),
		engines:    make(map[string]stt.Engine),
		httpCli:    &http.Client{Timeout: 45 * time.Second},
	}
}

func (b *STTBackend) computeDevice() string {
	if b.useGPU {
		return "auto"
	}
	return "cpu"
}

// EnsureModel downloads (if needed) and loads the requested Whisper model family.
func (b *STTBackend) EnsureModel(ctx context.Context, family string, onProgress remote.ProgressCallback) (remote.ModelState, error) {
	norm := stt.NormalizeModelFamily(family)
	spec, _ := stt.ModelSpecByID(norm)
	display := spec.DisplayName
	if display == "" {
		display = norm
	}

	if b.whisperURL != "" {
		return remote.ModelState{
			Kind:        remote.ModelKindSTT,
			ID:          norm,
			DisplayName: display,
			Status:      remote.ModelStatusReady,
			ProgressPct: 100,
			Loaded:      true,
			Provider:    "Whisper Server",
			InstalledAt: time.Now().UTC().Format(time.RFC3339),
		}, nil
	}

	if !stt.IsModelInstalled(b.modelDir, norm) {
		lastPct := -1
		err := stt.DownloadModelWithContext(ctx, b.modelDir, norm, func(cur, tot int64) {
			if tot <= 0 || onProgress == nil {
				return
			}
			pct := min(max(int(cur*100/tot), 0), 99)
			if pct != lastPct {
				lastPct = pct
				onProgress(pct, "Downloading "+display)
			}
		})
		if err != nil {
			return remote.ModelState{}, err
		}
	}

	if onProgress != nil {
		onProgress(100, "Loading "+display)
	}

	b.mu.Lock()
	eng, ok := b.engines[norm]
	b.mu.Unlock()
	if !ok {
		newEng, err := stt.NewBestEngine(norm, b.modelDir, b.threads, b.computeDevice())
		if err != nil {
			return remote.ModelState{}, err
		}
		b.mu.Lock()
		if existing, exists := b.engines[norm]; exists {
			_ = newEng.Close()
			eng = existing
		} else {
			b.engines[norm] = newEng
			eng = newEng
		}
		b.mu.Unlock()
	}

	return remote.ModelState{
		Kind:        remote.ModelKindSTT,
		ID:          norm,
		DisplayName: display,
		Status:      remote.ModelStatusReady,
		ProgressPct: 100,
		Loaded:      true,
		Provider:    eng.Provider(),
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// InspectModels reports installed and loaded Whisper models.
func (b *STTBackend) InspectModels() []remote.ModelState {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []remote.ModelState
	for _, spec := range stt.AllModelSpecs {
		installed := stt.IsModelInstalled(b.modelDir, spec.ID)
		eng, loaded := b.engines[spec.ID]
		if !installed && !loaded && b.whisperURL == "" {
			continue
		}
		if !installed && b.whisperURL != "" && spec.ID != stt.DefaultModelFamily {
			continue
		}
		prov := "On disk (loads on demand)"
		if b.whisperURL != "" && eng == nil {
			prov = "Whisper Server"
		}
		if eng != nil {
			prov = eng.Provider()
		}
		status := remote.ModelStatusReady
		if !loaded && b.whisperURL == "" && installed {
			status = remote.ModelStatusReady
		}
		out = append(out, remote.ModelState{
			Kind:        remote.ModelKindSTT,
			ID:          spec.ID,
			DisplayName: spec.DisplayName,
			Status:      status,
			ProgressPct: 100,
			Loaded:      loaded || b.whisperURL != "",
			Provider:    prov,
		})
	}
	return out
}

// CheckUpdates checks upstream manifests for installed Whisper GGML weights.
func (b *STTBackend) CheckUpdates(ctx context.Context) ([]remote.ModelUpdateInfo, error) {
	if b.whisperURL != "" {
		return nil, nil
	}
	var out []remote.ModelUpdateInfo
	for _, spec := range stt.AllModelSpecs {
		if !stt.IsGGMLModelInstalled(b.modelDir, spec.ID) {
			continue
		}
		avail, _, _ := stt.CheckSTTModelUpdate(ctx, b.modelDir, spec.ID)
		reason := ""
		if avail {
			reason = "Updated Whisper GGML weights available"
		}
		out = append(out, remote.ModelUpdateInfo{
			ID:              spec.ID,
			DisplayName:     spec.DisplayName,
			UpdateAvailable: avail,
			Reason:          reason,
		})
	}
	return out, nil
}

// ApplyUpdates downloads updated Whisper weights and reloads affected engines.
func (b *STTBackend) ApplyUpdates(ctx context.Context, families []string, onProgress remote.ProgressCallback) error {
	if b.whisperURL != "" {
		return nil
	}
	var firstErr error
	for _, fam := range families {
		norm := stt.NormalizeModelFamily(fam)
		b.mu.Lock()
		if eng, ok := b.engines[norm]; ok {
			delete(b.engines, norm)
			_ = eng.Close()
		}
		b.mu.Unlock()

		err := stt.ForceDownloadModelWithContext(ctx, b.modelDir, norm, func(cur, tot int64) {
			if tot > 0 && onProgress != nil {
				onProgress(min(int(cur*100/tot), 99), "Updating "+norm)
			}
		})
		if err != nil && firstErr == nil {
			firstErr = err
			continue
		}
		if eng, eErr := stt.NewBestEngine(norm, b.modelDir, b.threads, b.computeDevice()); eErr == nil {
			b.mu.Lock()
			b.engines[norm] = eng
			b.mu.Unlock()
		}
	}
	return firstErr
}

// Transcribe runs speech recognition over normalized PCM samples.
func (b *STTBackend) Transcribe(ctx context.Context, family string, samples []float32, sampleRate int, spokenLangs []string) (remote.STTTranscribeResponse, error) {
	return b.TranscribeWithPrompt(ctx, family, samples, sampleRate, spokenLangs, "")
}

// TranscribeWithPrompt runs speech recognition over normalized PCM samples with an optional
// stateless per-request initial_prompt hint.
func (b *STTBackend) TranscribeWithPrompt(ctx context.Context, family string, samples []float32, sampleRate int, spokenLangs []string, prompt string) (remote.STTTranscribeResponse, error) {
	prompt = stt.SanitizePrompt(prompt)
	if b.whisperURL != "" {
		return b.transcribeViaSidecar(ctx, samples, sampleRate, spokenLangs, prompt)
	}
	norm := stt.NormalizeModelFamily(family)
	b.mu.Lock()
	eng, ok := b.engines[norm]
	b.mu.Unlock()
	if !ok {
		if _, err := b.EnsureModel(ctx, norm, nil); err != nil {
			return remote.STTTranscribeResponse{}, err
		}
		b.mu.Lock()
		eng = b.engines[norm]
		b.mu.Unlock()
	}
	if eng == nil {
		return remote.STTTranscribeResponse{}, stt.ErrModelNotFound
	}
	tr, err := stt.TranscribeWithOptions(eng, samples, sampleRate, spokenLangs, stt.TranscribeOptions{Prompt: prompt})
	if err != nil {
		return remote.STTTranscribeResponse{}, err
	}
	return remote.STTTranscribeResponse{
		Text:            tr.Text,
		RawText:         tr.RawText,
		DetectedLang:    tr.DetectedLang,
		Provider:        eng.Provider(),
		AudioDurationMs: tr.AudioDuration.Milliseconds(),
		LatencyMs:       tr.Latency.Milliseconds(),
	}, nil
}

func (b *STTBackend) transcribeViaSidecar(ctx context.Context, samples []float32, sampleRate int, spokenLangs []string, prompt string) (remote.STTTranscribeResponse, error) {
	start := time.Now()
	wavBytes := encodeWAV16(samples, sampleRate)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "audio.wav")
	if err != nil {
		return remote.STTTranscribeResponse{}, err
	}
	if _, err := fw.Write(wavBytes); err != nil {
		return remote.STTTranscribeResponse{}, err
	}
	_ = mw.WriteField("response_format", "verbose_json")
	if len(spokenLangs) == 1 {
		_ = mw.WriteField("language", spokenLangs[0])
	}
	if prompt != "" {
		_ = mw.WriteField("prompt", prompt)
	}
	_ = mw.Close()

	targetURL := b.whisperURL
	if !strings.HasSuffix(targetURL, "/inference") && !strings.HasSuffix(targetURL, "/transcriptions") {
		targetURL += "/inference"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, &body)
	if err != nil {
		return remote.STTTranscribeResponse{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return remote.STTTranscribeResponse{}, err
	}
	defer remote.DrainAndCloseBody(resp.Body)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return remote.STTTranscribeResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return remote.STTTranscribeResponse{}, fmt.Errorf("whisper sidecar HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Text     string `json:"text"`
		Language string `json:"language"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return remote.STTTranscribeResponse{}, err
	}
	return remote.STTTranscribeResponse{
		Text:            strings.TrimSpace(parsed.Text),
		RawText:         strings.TrimSpace(parsed.Text),
		DetectedLang:    stt.NormalizeSpokenLang(parsed.Language),
		Provider:        "Whisper Server",
		AudioDurationMs: int64(len(samples)) * 1000 / int64(max(sampleRate, 16000)),
		LatencyMs:       time.Since(start).Milliseconds(),
	}, nil
}

// Provider reports the active STT provider name.
func (b *STTBackend) Provider() string {
	if b.whisperURL != "" {
		return "Whisper Server"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, eng := range b.engines {
		return eng.Provider()
	}
	return "local"
}

// Close releases loaded Whisper engines.
func (b *STTBackend) Close() error {
	b.mu.Lock()
	engines := b.engines
	b.engines = make(map[string]stt.Engine)
	b.mu.Unlock()
	for _, eng := range engines {
		_ = eng.Close()
	}
	return nil
}

func encodeWAV16(samples []float32, sampleRate int) []byte {
	if sampleRate <= 0 {
		sampleRate = 16000
	}
	pcm := remote.EncodePCM16LE(samples)
	dataLen := uint32(len(pcm))
	var buf bytes.Buffer
	buf.Grow(44 + len(pcm))
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, 36+dataLen)
	buf.WriteString("WAVEfmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataLen)
	buf.Write(pcm)
	return buf.Bytes()
}

// --- Translate Backend (Ollama) ---

type ollamaInstance struct {
	idx           int
	url           string
	inFlight      atomic.Int32
	models        map[string]struct{}
	reachable     bool
	cooldownUntil time.Time
}

func (inst *ollamaInstance) hasModelNameLocked(model string) bool {
	target := strings.ToLower(strings.TrimSpace(model))
	if target == "" {
		return false
	}
	if _, ok := inst.models[target]; ok {
		return true
	}
	if !strings.Contains(target, ":") {
		if _, ok := inst.models[target+":latest"]; ok {
			return true
		}
	}
	return false
}

// TranslateBackend implements remote.TranslateBackend and remote.LLMBackend
// backed by one or more Ollama endpoints with model-affinity routing,
// least-in-flight selection, and automatic failover.
type TranslateBackend struct {
	mu               sync.Mutex
	instances        []*ollamaInstance
	defaultModel     string
	promptCfg        *translate.OllamaPromptConfig
	logf             LogFunc
	svc              *translate.Service
	httpCli          *http.Client
	models           map[string]remote.ModelState
	waitPollInterval time.Duration
	failureCooldown  time.Duration
	nowFunc          func() time.Time
}

// NewTranslateBackend constructs a translation backend targeting a single ollamaURL.
func NewTranslateBackend(ollamaURL string, logf LogFunc) *TranslateBackend {
	return NewTranslateBackendPool(ParseOllamaURLList(ollamaURL), logf)
}

// NewTranslateBackendPool constructs a translation/LLM backend backed by one or more Ollama URLs.
func NewTranslateBackendPool(ollamaURLs []string, logf LogFunc) *TranslateBackend {
	if logf == nil {
		logf = defaultLogf
	}
	urls := ParseOllamaURLList(ollamaURLs...)
	if len(urls) == 0 {
		urls = []string{translate.DefaultOllamaURL}
	}
	instances := make([]*ollamaInstance, 0, len(urls))
	for i, u := range urls {
		instances = append(instances, &ollamaInstance{
			idx:    i,
			url:    u,
			models: make(map[string]struct{}),
		})
	}
	b := &TranslateBackend{
		instances:        instances,
		defaultModel:     translate.DefaultOllamaModel,
		logf:             logf,
		svc:              translate.NewService(),
		httpCli:          &http.Client{Timeout: 10 * time.Second},
		models:           make(map[string]remote.ModelState),
		waitPollInterval: time.Second,
		failureCooldown:  15 * time.Second,
		nowFunc:          time.Now,
	}
	b.svc.SetHTTPClient(&http.Client{Timeout: 15 * time.Second})
	b.refreshTags()
	return b
}

func (b *TranslateBackend) now() time.Time {
	if b.nowFunc != nil {
		return b.nowFunc()
	}
	return time.Now()
}

func (b *TranslateBackend) fetchTags(ctx context.Context, baseURL string) ([]string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer remote.DrainAndCloseBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ollama /api/tags HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&parsed); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		if name := strings.TrimSpace(m.Name); name != "" {
			out = append(out, name)
		}
	}
	return out, nil
}

func (b *TranslateBackend) refreshTags() {
	type tagResult struct {
		names     []string
		reachable bool
	}
	results := make([]tagResult, len(b.instances))
	var wg sync.WaitGroup
	for i, inst := range b.instances {
		wg.Add(1)
		go func(idx int, baseURL string) {
			defer wg.Done()
			names, err := b.fetchTags(context.Background(), baseURL)
			if err == nil {
				results[idx] = tagResult{names: names, reachable: true}
			}
		}(i, inst.url)
	}
	wg.Wait()

	b.mu.Lock()
	defer b.mu.Unlock()
	anyReachable := false
	merged := make(map[string]remote.ModelState)
	for i, inst := range b.instances {
		res := results[i]
		inst.reachable = res.reachable
		if !res.reachable {
			continue
		}
		anyReachable = true
		instModels := make(map[string]struct{}, len(res.names))
		for _, name := range res.names {
			instModels[strings.ToLower(name)] = struct{}{}
			if _, exists := merged[name]; !exists {
				prev, hadPrev := b.models[name]
				st := remote.ModelState{
					Kind:        remote.ModelKindTranslate,
					ID:          name,
					DisplayName: name,
					Status:      remote.ModelStatusReady,
					ProgressPct: 100,
					Loaded:      true,
					Provider:    "Ollama",
				}
				if hadPrev && prev.InstalledAt != "" {
					st.InstalledAt = prev.InstalledAt
				}
				merged[name] = st
			}
		}
		inst.models = instModels
	}
	if anyReachable {
		b.models = merged
	}
}

type scoredInstance struct {
	inst     *ollamaInstance
	hasModel bool
	inFlight int32
	cooldown time.Time
}

func (b *TranslateBackend) selectCandidates(model string) []*ollamaInstance {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.instances) <= 1 {
		return slices.Clone(b.instances)
	}
	now := b.now()
	var healthy []scoredInstance
	var cooling []scoredInstance
	for _, inst := range b.instances {
		si := scoredInstance{
			inst:     inst,
			hasModel: inst.hasModelNameLocked(model),
			inFlight: inst.inFlight.Load(),
			cooldown: inst.cooldownUntil,
		}
		if !inst.cooldownUntil.IsZero() && now.Before(inst.cooldownUntil) {
			cooling = append(cooling, si)
		} else {
			healthy = append(healthy, si)
		}
	}
	slices.SortFunc(healthy, func(a, b scoredInstance) int {
		if a.hasModel != b.hasModel {
			if a.hasModel {
				return -1
			}
			return 1
		}
		if a.inFlight != b.inFlight {
			if a.inFlight < b.inFlight {
				return -1
			}
			return 1
		}
		return a.inst.idx - b.inst.idx
	})
	slices.SortFunc(cooling, func(a, b scoredInstance) int {
		if !a.cooldown.Equal(b.cooldown) {
			if a.cooldown.Before(b.cooldown) {
				return -1
			}
			return 1
		}
		if a.hasModel != b.hasModel {
			if a.hasModel {
				return -1
			}
			return 1
		}
		return a.inst.idx - b.inst.idx
	})

	out := make([]*ollamaInstance, 0, len(healthy)+len(cooling))
	for _, s := range healthy {
		out = append(out, s.inst)
	}
	for _, s := range cooling {
		out = append(out, s.inst)
	}
	return out
}

func (b *TranslateBackend) markHealthy(inst *ollamaInstance) {
	b.mu.Lock()
	inst.reachable = true
	inst.cooldownUntil = time.Time{}
	b.mu.Unlock()
}

func (b *TranslateBackend) markFailed(inst *ollamaInstance) {
	cooldown := b.failureCooldown
	if cooldown <= 0 {
		cooldown = 15 * time.Second
	}
	b.mu.Lock()
	inst.reachable = false
	inst.cooldownUntil = b.now().Add(cooldown)
	b.mu.Unlock()
}

func (b *TranslateBackend) hasModelOn(ctx context.Context, baseURL, model string) bool {
	payload, _ := json.Marshal(map[string]string{"model": model})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/show", bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.httpCli.Do(req)
	if err != nil {
		return false
	}
	remote.DrainAndCloseBody(resp.Body)
	return resp.StatusCode == http.StatusOK
}

func (b *TranslateBackend) pullModelOn(ctx context.Context, baseURL, model string, onProgress remote.ProgressCallback) error {
	payload, _ := json.Marshal(map[string]any{"model": model, "stream": true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/pull", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	pullCli := &http.Client{Timeout: 0}
	resp, err := pullCli.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("ollama pull HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lastPct := -1
	for scanner.Scan() {
		var chunk struct {
			Status    string `json:"status"`
			Error     string `json:"error"`
			Total     int64  `json:"total"`
			Completed int64  `json:"completed"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &chunk); err != nil {
			continue
		}
		if chunk.Error != "" {
			return errors.New(chunk.Error)
		}
		if chunk.Total > 0 && onProgress != nil {
			pct := min(max(int(chunk.Completed*100/chunk.Total), 0), 99)
			if pct != lastPct {
				lastPct = pct
				onProgress(pct, chunk.Status)
			}
		}
	}
	return scanner.Err()
}

func (b *TranslateBackend) waitForOllama(ctx context.Context, maxWait time.Duration) error {
	deadline := time.Now().Add(maxWait)
	pollInterval := b.waitPollInterval
	if pollInterval <= 0 {
		pollInterval = time.Second
	}
	for {
		var ready atomic.Bool
		var lastErrMu sync.Mutex
		var lastErr error
		var wg sync.WaitGroup
		for _, inst := range b.instances {
			wg.Add(1)
			go func(target *ollamaInstance) {
				defer wg.Done()
				_, err := b.fetchTags(ctx, target.url)
				if err == nil {
					ready.Store(true)
					b.markHealthy(target)
					return
				}
				lastErrMu.Lock()
				if lastErr == nil {
					lastErr = err
				}
				lastErrMu.Unlock()
			}(inst)
		}
		wg.Wait()
		if ready.Load() {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			urls := make([]string, 0, len(b.instances))
			for _, inst := range b.instances {
				urls = append(urls, inst.url)
			}
			return fmt.Errorf("ollama unavailable at %s after %s: %w", strings.Join(urls, ", "), maxWait, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// SetDefaultModel sets the worker-configured fallback Ollama translation model.
func (b *TranslateBackend) SetDefaultModel(model string) {
	trimmed := strings.TrimSpace(model)
	b.mu.Lock()
	defer b.mu.Unlock()
	if trimmed == "" {
		b.defaultModel = translate.DefaultOllamaModel
		return
	}
	b.defaultModel = trimmed
}

// SetPromptConfig sets an optional custom Ollama prompt configuration for worker translation calls.
func (b *TranslateBackend) SetPromptConfig(cfg *translate.OllamaPromptConfig) {
	b.mu.Lock()
	b.promptCfg = cfg.Clone()
	b.mu.Unlock()
}

func (b *TranslateBackend) effectiveModel(model string) string {
	if trimmed := strings.TrimSpace(model); trimmed != "" {
		return trimmed
	}
	b.mu.Lock()
	def := strings.TrimSpace(b.defaultModel)
	b.mu.Unlock()
	if def != "" {
		return def
	}
	return translate.DefaultOllamaModel
}

func (b *TranslateBackend) warmModelOn(ctx context.Context, baseURL, model string) error {
	warmCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	payload, _ := json.Marshal(map[string]any{
		"model":  model,
		"prompt": "",
		"stream": false,
	})
	req, err := http.NewRequestWithContext(warmCtx, http.MethodPost, baseURL+"/api/generate", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	warmCli := &http.Client{Timeout: 0}
	resp, err := warmCli.Do(req)
	if err != nil {
		return err
	}
	defer remote.DrainAndCloseBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("ollama warm HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// WarmModel issues a zero-prompt generate call so reachable Ollama instances hosting model preload weights into VRAM.
func (b *TranslateBackend) WarmModel(ctx context.Context, model string) error {
	m := b.effectiveModel(model)
	b.refreshTags()

	b.mu.Lock()
	var targets []*ollamaInstance
	var fallback *ollamaInstance
	for _, inst := range b.instances {
		if inst.reachable && fallback == nil {
			fallback = inst
		}
		if inst.hasModelNameLocked(m) && inst.reachable {
			targets = append(targets, inst)
		}
	}
	if len(targets) == 0 {
		if fallback != nil {
			targets = []*ollamaInstance{fallback}
		} else if len(b.instances) > 0 {
			targets = []*ollamaInstance{b.instances[0]}
		}
	}
	b.mu.Unlock()

	var lastErr error
	warmed := 0
	for _, inst := range targets {
		if err := b.warmModelOn(ctx, inst.url, m); err != nil {
			lastErr = err
			continue
		}
		warmed++
	}
	if warmed == 0 && lastErr != nil {
		return lastErr
	}
	return nil
}

// EnsureModel waits for Ollama readiness, pulls the model if absent on any reachable instance, and warms VRAM.
func (b *TranslateBackend) EnsureModel(ctx context.Context, model string, onProgress remote.ProgressCallback) (remote.ModelState, error) {
	m := b.effectiveModel(model)
	if err := b.waitForOllama(ctx, 20*time.Second); err != nil {
		return remote.ModelState{}, err
	}

	b.refreshTags()

	var withModel []*ollamaInstance
	var reachable []*ollamaInstance
	for _, inst := range b.instances {
		b.mu.Lock()
		isReachable := inst.reachable
		b.mu.Unlock()
		if !isReachable {
			continue
		}
		reachable = append(reachable, inst)
		if b.hasModelOn(ctx, inst.url, m) {
			withModel = append(withModel, inst)
			b.mu.Lock()
			inst.models[strings.ToLower(m)] = struct{}{}
			b.mu.Unlock()
		}
	}

	if len(withModel) == 0 {
		var pullTarget *ollamaInstance
		if len(reachable) > 0 {
			pullTarget = reachable[0]
		} else if len(b.instances) > 0 {
			pullTarget = b.instances[0]
		}
		if pullTarget == nil {
			return remote.ModelState{}, errors.New("no ollama instances configured")
		}
		if err := b.pullModelOn(ctx, pullTarget.url, m, onProgress); err != nil {
			return remote.ModelState{}, err
		}
		b.mu.Lock()
		pullTarget.reachable = true
		pullTarget.models[strings.ToLower(m)] = struct{}{}
		b.mu.Unlock()
		withModel = append(withModel, pullTarget)
	}

	for _, inst := range withModel {
		if err := b.warmModelOn(ctx, inst.url, m); err != nil {
			b.logf("[Worker-Translate] Warning: failed to warm Ollama model %q on %s into VRAM: %v", m, inst.url, err)
		}
	}
	if onProgress != nil {
		onProgress(100, "Ready")
	}
	st := remote.ModelState{
		Kind:        remote.ModelKindTranslate,
		ID:          m,
		DisplayName: m,
		Status:      remote.ModelStatusReady,
		ProgressPct: 100,
		Loaded:      true,
		Provider:    "Ollama",
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	}
	b.mu.Lock()
	b.models[m] = st
	b.mu.Unlock()
	return st, nil
}

// InspectModels refreshes Ollama tags and returns only the worker's configured translation model.
func (b *TranslateBackend) InspectModels() []remote.ModelState {
	b.refreshTags()
	target := b.effectiveModel("")

	b.mu.Lock()
	defer b.mu.Unlock()
	for _, inst := range b.instances {
		if inst.hasModelNameLocked(target) {
			if st, ok := b.models[target]; ok {
				return []remote.ModelState{st}
			}
			if !strings.Contains(target, ":") {
				if st, ok := b.models[target+":latest"]; ok {
					st.ID = target
					st.DisplayName = target
					return []remote.ModelState{st}
				}
			}
			return []remote.ModelState{{
				Kind:        remote.ModelKindTranslate,
				ID:          target,
				DisplayName: target,
				Status:      remote.ModelStatusReady,
				ProgressPct: 100,
				Loaded:      true,
				Provider:    "Ollama",
			}}
		}
	}
	if st, ok := b.models[target]; ok {
		return []remote.ModelState{st}
	}
	return nil
}

// CheckUpdates reports update metadata for the worker's configured translation model only.
func (b *TranslateBackend) CheckUpdates(_ context.Context) ([]remote.ModelUpdateInfo, error) {
	target := b.effectiveModel("")
	if target == "" {
		return nil, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if m, ok := b.models[target]; ok {
		disp := strings.TrimSpace(m.DisplayName)
		if disp == "" {
			disp = target
		}
		return []remote.ModelUpdateInfo{{
			ID:              target,
			DisplayName:     disp,
			UpdateAvailable: m.UpdateAvailable,
			Reason:          m.UpdateReason,
		}}, nil
	}
	if !strings.Contains(target, ":") {
		if m, ok := b.models[target+":latest"]; ok {
			return []remote.ModelUpdateInfo{{
				ID:              target,
				DisplayName:     target,
				UpdateAvailable: m.UpdateAvailable,
				Reason:          m.UpdateReason,
			}}, nil
		}
	}
	return nil, nil
}

// ApplyUpdates pulls updates for the requested Ollama model tags across instances hosting them.
func (b *TranslateBackend) ApplyUpdates(ctx context.Context, models []string, onProgress remote.ProgressCallback) error {
	b.refreshTags()
	var firstErr error
	for _, m := range models {
		b.mu.Lock()
		var targets []*ollamaInstance
		var fallback *ollamaInstance
		for _, inst := range b.instances {
			if inst.reachable && fallback == nil {
				fallback = inst
			}
			if inst.hasModelNameLocked(m) {
				targets = append(targets, inst)
			}
		}
		if len(targets) == 0 {
			if fallback != nil {
				targets = []*ollamaInstance{fallback}
			} else if len(b.instances) > 0 {
				targets = []*ollamaInstance{b.instances[0]}
			}
		}
		b.mu.Unlock()

		for _, inst := range targets {
			if err := b.pullModelOn(ctx, inst.url, m, onProgress); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	b.refreshTags()
	return firstErr
}

// Translate translates text (to one or more target languages) via Ollama with model-aware routing and failover.
func (b *TranslateBackend) Translate(ctx context.Context, req remote.TranslateRequest) (remote.TranslateResponse, error) {
	model := b.effectiveModel(req.Model)
	b.mu.Lock()
	promptCfg := b.promptCfg.Clone()
	b.mu.Unlock()

	candidates := b.selectCandidates(model)
	var lastErr error
	for i, inst := range candidates {
		if err := ctx.Err(); err != nil {
			return remote.TranslateResponse{}, err
		}
		inst.inFlight.Add(1)
		res, err := b.translateOn(ctx, inst.url, model, req, promptCfg)
		inst.inFlight.Add(-1)
		if err == nil {
			b.markHealthy(inst)
			return res, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return remote.TranslateResponse{}, err
		}
		b.markFailed(inst)
		if i+1 < len(candidates) {
			b.logf("[Worker-Translate] Ollama instance %s failed (%v); failing over to %s", inst.url, err, candidates[i+1].url)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no ollama instances configured")
	}
	return remote.TranslateResponse{}, lastErr
}

func (b *TranslateBackend) translateOn(
	ctx context.Context,
	baseURL, model string,
	req remote.TranslateRequest,
	promptCfg *translate.OllamaPromptConfig,
) (remote.TranslateResponse, error) {
	opts := translate.Options{
		Provider:       translate.ProviderOllama,
		EndpointURL:    baseURL,
		Model:          model,
		SourceLang:     req.SourceLang,
		TargetLang:     req.TargetLang,
		BypassCache:    true,
		ForceTranslate: req.ForceTranslate,
		OllamaPrompt:   promptCfg,
	}
	if len(req.TargetLangs) > 0 {
		items, err := b.svc.TranslateMulti(ctx, req.Text, req.SourceLang, req.TargetLangs, translate.RoutingPriority, []translate.Options{opts})
		if err != nil {
			return remote.TranslateResponse{}, err
		}
		outMap := make(map[string]string, len(items))
		for _, item := range items {
			outMap[item.Lang] = item.Text
		}
		return remote.TranslateResponse{
			TranslatedText: outMap[req.TargetLang],
			SourceLang:     req.SourceLang,
			Provider:       "Ollama (" + model + ")",
			Translations:   outMap,
		}, nil
	}

	res, err := b.svc.Translate(ctx, req.Text, opts)
	if err != nil {
		return remote.TranslateResponse{}, err
	}
	return remote.TranslateResponse{
		TranslatedText: res.TranslatedText,
		SourceLang:     res.SourceLang,
		Provider:       "Ollama (" + model + ")",
	}, nil
}

// Chat executes a general-purpose chat completion against the worker's Ollama pool.
// It always pins the server's configured model and omits keep_alive and num_ctx so Ollama honors
// its configured OLLAMA_KEEP_ALIVE and OLLAMA_CONTEXT_LENGTH and shares the loaded runner.
// When Think is true and Ollama exhausts context before emitting content, it retries once with Think=false.
func (b *TranslateBackend) Chat(ctx context.Context, req remote.LLMChatRequest) (remote.LLMChatResponse, error) {
	model := b.effectiveModel("")

	temp := 0.35
	if req.Temperature != nil {
		temp = *req.Temperature
	}

	var format any
	if len(req.FormatSchema) > 0 {
		format = req.FormatSchema
	} else if req.FormatJSON {
		format = "json"
	}

	candidates := b.selectCandidates(model)
	var lastErr error
	for i, inst := range candidates {
		if err := ctx.Err(); err != nil {
			return remote.LLMChatResponse{}, err
		}
		inst.inFlight.Add(1)
		res, err := b.chatOllamaOnce(ctx, inst.url, model, req.Messages, temp, req.Think, format)
		if err != nil && req.Think && errors.Is(err, errWorkerEmptyThinkContent) {
			b.logf("[WorkerLLM] model=%s exhausted context while thinking; retrying with think=false", model)
			res, err = b.chatOllamaOnce(ctx, inst.url, model, req.Messages, temp, false, format)
		}
		inst.inFlight.Add(-1)
		if err == nil {
			b.markHealthy(inst)
			return res, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return remote.LLMChatResponse{}, err
		}
		b.markFailed(inst)
		if i+1 < len(candidates) {
			b.logf("[WorkerLLM] Ollama instance %s failed (%v); failing over to %s", inst.url, err, candidates[i+1].url)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no ollama instances configured")
	}
	return remote.LLMChatResponse{}, lastErr
}

var errWorkerEmptyThinkContent = errors.New("ollama exhausted context while thinking")

func (b *TranslateBackend) chatOllamaOnce(
	ctx context.Context,
	baseURL string,
	model string,
	messages []remote.LLMChatMessage,
	temp float64,
	think bool,
	format any,
) (remote.LLMChatResponse, error) {
	type chatOptions struct {
		Temperature float64 `json:"temperature"`
	}
	type chatReq struct {
		Model    string                  `json:"model"`
		Messages []remote.LLMChatMessage `json:"messages"`
		Stream   bool                    `json:"stream"`
		Think    *bool                   `json:"think,omitempty"`
		Format   any                     `json:"format,omitempty"`
		Options  chatOptions             `json:"options"`
	}
	type chatResp struct {
		Message struct {
			Content  string `json:"content"`
			Thinking string `json:"thinking,omitempty"`
		} `json:"message"`
		DoneReason      string `json:"done_reason,omitempty"`
		PromptEvalCount int    `json:"prompt_eval_count"`
		EvalCount       int    `json:"eval_count"`
		Error           string `json:"error,omitempty"`
	}

	payload, err := json.Marshal(chatReq{
		Model:    model,
		Messages: messages,
		Stream:   false,
		Think:    &think,
		Format:   format,
		Options: chatOptions{
			Temperature: temp,
		},
	})
	if err != nil {
		return remote.LLMChatResponse{}, fmt.Errorf("marshal ollama chat request: %w", err)
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		reqCtx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, baseURL+"/api/chat", bytes.NewReader(payload))
	if err != nil {
		return remote.LLMChatResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	start := time.Now()
	client := &http.Client{Timeout: 0}
	resp, err := client.Do(httpReq)
	if err != nil {
		return remote.LLMChatResponse{}, fmt.Errorf("ollama chat failed: %w", err)
	}
	defer remote.DrainAndCloseBody(resp.Body)

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return remote.LLMChatResponse{}, fmt.Errorf("ollama chat HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed chatResp
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return remote.LLMChatResponse{}, fmt.Errorf("decode ollama chat response: %w", err)
	}
	if parsed.Error != "" {
		return remote.LLMChatResponse{}, fmt.Errorf("ollama chat error: %s", parsed.Error)
	}

	content := strings.TrimSpace(parsed.Message.Content)
	if content == "" {
		if think && (strings.TrimSpace(parsed.Message.Thinking) != "" || parsed.DoneReason == "length") {
			return remote.LLMChatResponse{}, errWorkerEmptyThinkContent
		}
		return remote.LLMChatResponse{}, errors.New("ollama chat returned empty content")
	}

	return remote.LLMChatResponse{
		Content:      content,
		Model:        model,
		Provider:     "Ollama (" + model + ")",
		PromptTokens: parsed.PromptEvalCount,
		EvalTokens:   parsed.EvalCount,
		LatencyMs:    time.Since(start).Milliseconds(),
	}, nil
}

// Provider reports the translation backend provider label.
func (b *TranslateBackend) Provider() string {
	if len(b.instances) > 1 {
		return fmt.Sprintf("Ollama (%d instances)", len(b.instances))
	}
	return "Ollama"
}

// Close implements remote.TranslateBackend.
func (b *TranslateBackend) Close() error { return nil }

// --- GPU Telemetry Probe ---

// NewNvidiaSMIProbe returns a cached GPU telemetry probe invoking nvidia-smi cleanly without visible console windows.
func NewNvidiaSMIProbe() remote.GPUProbe {
	var (
		mu       sync.Mutex
		cached   *remote.GPUInfo
		cachedAt time.Time
	)
	return func() *remote.GPUInfo {
		mu.Lock()
		if time.Since(cachedAt) < 15*time.Second {
			out := cached
			mu.Unlock()
			return out
		}
		mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		cmd := exec.CommandContext(ctx, "nvidia-smi",
			"--query-gpu=name,memory.used,memory.total",
			"--format=csv,noheader,nounits")
		configureSubprocess(cmd)
		out, err := cmd.Output()
		cancel()

		var info *remote.GPUInfo
		if err == nil {
			line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
			parts := strings.Split(line, ",")
			if len(parts) == 3 {
				used, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
				total, _ := strconv.Atoi(strings.TrimSpace(parts[2]))
				info = &remote.GPUInfo{
					Name:        strings.TrimSpace(parts[0]),
					VRAMUsedMB:  used,
					VRAMTotalMB: total,
				}
			}
		}

		mu.Lock()
		cached = info
		cachedAt = time.Now()
		mu.Unlock()
		return info
	}
}

// --- Ollama Discovery & Optional Auto-Start ---

// OllamaInstanceStatus summarizes reachability and installed models for a single Ollama endpoint.
type OllamaInstanceStatus struct {
	URL       string   `json:"url"`
	Reachable bool     `json:"reachable"`
	Models    []string `json:"models,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// OllamaStatus summarizes live reachability, available models, and local installation state of Ollama.
type OllamaStatus struct {
	Reachable      bool                   `json:"reachable"`
	Models         []string               `json:"models,omitempty"`
	Error          string                 `json:"error,omitempty"`
	BinaryPath     string                 `json:"binary_path,omitempty"`
	ManagedRunning bool                   `json:"managed_running,omitempty"`
	Instances      []OllamaInstanceStatus `json:"instances,omitempty"`
}

// FindOllamaBinary locates the local ollama executable if installed in PATH or standard Windows install paths.
func FindOllamaBinary() string {
	if p, err := exec.LookPath("ollama"); err == nil && strings.TrimSpace(p) != "" {
		return p
	}
	var candidates []string
	if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
		candidates = append(candidates, filepath.Join(localApp, "Programs", "Ollama", "ollama.exe"))
	}
	if progFiles := os.Getenv("ProgramFiles"); progFiles != "" {
		candidates = append(candidates, filepath.Join(progFiles, "Ollama", "ollama.exe"))
	}
	for _, cand := range candidates {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}

func checkSingleOllama(ctx context.Context, baseURL string) OllamaInstanceStatus {
	target := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if target == "" {
		target = translate.DefaultOllamaURL
	}
	inst := OllamaInstanceStatus{URL: target}

	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target+"/api/tags", nil)
	if err != nil {
		inst.Error = err.Error()
		return inst
	}
	cli := &http.Client{Timeout: 2 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		inst.Error = err.Error()
		return inst
	}
	defer remote.DrainAndCloseBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		inst.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return inst
	}
	var parsed struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&parsed); err != nil {
		inst.Error = err.Error()
		return inst
	}

	models := make([]string, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		if name := strings.TrimSpace(m.Name); name != "" {
			models = append(models, name)
		}
	}
	slices.Sort(models)
	inst.Reachable = true
	inst.Models = models
	return inst
}

// CheckOllama probes ollamaURL/api/tags and returns its live reachability and model tags.
func CheckOllama(ctx context.Context, ollamaURL string) OllamaStatus {
	return CheckOllamaPool(ctx, ParseOllamaURLList(ollamaURL))
}

// CheckOllamaPool probes all configured Ollama endpoints concurrently and aggregates reachability and models.
func CheckOllamaPool(ctx context.Context, ollamaURLs []string) OllamaStatus {
	urls := ParseOllamaURLList(ollamaURLs...)
	if len(urls) == 0 {
		urls = []string{translate.DefaultOllamaURL}
	}
	status := OllamaStatus{
		BinaryPath: FindOllamaBinary(),
		Instances:  make([]OllamaInstanceStatus, len(urls)),
	}
	var wg sync.WaitGroup
	for i, u := range urls {
		wg.Add(1)
		go func(idx int, target string) {
			defer wg.Done()
			status.Instances[idx] = checkSingleOllama(ctx, target)
		}(i, u)
	}
	wg.Wait()

	modelSet := make(map[string]struct{})
	var errs []string
	for _, inst := range status.Instances {
		if inst.Reachable {
			status.Reachable = true
			for _, m := range inst.Models {
				modelSet[m] = struct{}{}
			}
		} else if inst.Error != "" {
			if len(status.Instances) == 1 {
				errs = append(errs, inst.Error)
			} else {
				errs = append(errs, inst.URL+": "+inst.Error)
			}
		}
	}
	if len(modelSet) > 0 {
		models := make([]string, 0, len(modelSet))
		for m := range modelSet {
			models = append(models, m)
		}
		slices.Sort(models)
		status.Models = models
	}
	if !status.Reachable && len(errs) > 0 {
		status.Error = strings.Join(errs, "; ")
	}
	return status
}

// IsLoopbackURL reports whether rawURL points to localhost, 127.0.0.1, or ::1.
func IsLoopbackURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// OllamaManager optionally spawns and tracks a managed local `ollama serve` subprocess.
// It stops ONLY the subprocess it spawned.
type OllamaManager struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	done    chan struct{}
	running bool
	logf    LogFunc
}

// NewOllamaManager creates an OllamaManager with optional diagnostic logging.
func NewOllamaManager(logf LogFunc) *OllamaManager {
	if logf == nil {
		logf = defaultLogf
	}
	return &OllamaManager{logf: logf}
}

// Running reports whether a managed `ollama serve` child spawned by this manager is still alive.
func (m *OllamaManager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

// EnsureStarted starts local `ollama serve` if ollamaURL is loopback, Ollama is unreachable,
// and an ollama binary is installed. It never errors fatally if Ollama is simply missing.
func (m *OllamaManager) EnsureStarted(ctx context.Context, ollamaURL string) error {
	target := strings.TrimRight(strings.TrimSpace(ollamaURL), "/")
	if target == "" {
		target = translate.DefaultOllamaURL
	}
	if !IsLoopbackURL(target) {
		return nil
	}
	if st := CheckOllama(ctx, target); st.Reachable {
		return nil
	}

	bin := FindOllamaBinary()
	if bin == "" {
		return errors.New("ollama binary not found in PATH or standard install locations")
	}

	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return nil
	}
	childCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(childCtx, bin, "serve")
	configureSubprocess(cmd)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if parsed, err := url.Parse(target); err == nil && parsed.Host != "" {
		cmd.Env = append(os.Environ(), "OLLAMA_HOST="+parsed.Host)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		m.mu.Unlock()
		return fmt.Errorf("start ollama serve: %w", err)
	}
	done := make(chan struct{})
	m.cmd = cmd
	m.cancel = cancel
	m.done = done
	m.running = true
	m.mu.Unlock()

	m.logf("[Worker-Ollama] Started local Ollama daemon (%s)", bin)
	go func() {
		err := cmd.Wait()
		m.mu.Lock()
		if m.cmd == cmd {
			m.running = false
			m.cmd = nil
			m.cancel = nil
		}
		m.mu.Unlock()
		close(done)
		if err != nil && childCtx.Err() == nil {
			m.logf("[Worker-Ollama] Local Ollama daemon exited: %v", err)
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if CheckOllama(ctx, target).Reachable {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			return errors.New("ollama serve exited immediately after startup")
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil
}

// Stop terminates the managed `ollama serve` child if one was spawned by this manager.
func (m *OllamaManager) Stop() error {
	m.mu.Lock()
	cancel := m.cancel
	cmd := m.cmd
	done := m.done
	running := m.running
	m.mu.Unlock()

	if !running && cmd == nil {
		return nil
	}
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			if cmd != nil && cmd.Process != nil {
				_ = cmd.Process.Kill()
				<-done
			}
		}
	}
	m.mu.Lock()
	if m.cmd == cmd {
		m.running = false
		m.cmd = nil
		m.cancel = nil
		m.done = nil
	}
	m.mu.Unlock()
	return nil
}
