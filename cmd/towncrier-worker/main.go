package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// AppVersion is injected at build time via -ldflags "-X main.AppVersion=...".
var AppVersion = "dev"

type workerConfig struct {
	Listen              string `json:"listen"`
	DiscoveryPort       int    `json:"discovery_port"`
	Name                string `json:"name"`
	ModelDir            string `json:"model_dir"`
	STTModelDir         string `json:"stt_model_dir"`
	UseGPU              bool   `json:"use_gpu"`
	Threads             int    `json:"threads"`
	MaxClauseWords      int    `json:"max_clause_words"`
	IdleUnloadMin       int    `json:"idle_unload_minutes"`
	OllamaURL           string `json:"ollama_url"`
	WhisperURL          string `json:"whisper_url"`
	UpdateCheckInterval string `json:"update_check_interval"`
	UpdateIdleDuration  string `json:"update_idle_duration"`
	BlendIdleDuration   string `json:"blend_idle_duration"`
	MaxCustomBlends     int    `json:"max_custom_blends"`
	Token               string `json:"token"`
}

func defaultWorkerConfig() workerConfig {
	host, _ := os.Hostname()
	if host == "" {
		host = "towncrier-worker"
	}
	return workerConfig{
		Listen:              fmt.Sprintf(":%d", remote.DefaultPort),
		DiscoveryPort:       remote.DefaultDiscoveryPort,
		Name:                host,
		ModelDir:            tts.DefaultModelDir(),
		STTModelDir:         stt.DefaultSTTModelDir(),
		UseGPU:              true,
		Threads:             4,
		MaxClauseWords:      tts.DefaultMaxClauseWords,
		IdleUnloadMin:       0,
		OllamaURL:           translate.DefaultOllamaURL,
		WhisperURL:          os.Getenv("TOWNCRIER_WHISPER_URL"),
		UpdateCheckInterval: "30m",
		UpdateIdleDuration:  "1h",
		BlendIdleDuration:   "24h",
		MaxCustomBlends:     remote.DefaultMaxCustomBlends,
		Token:               os.Getenv("TOWNCRIER_REMOTE_TOKEN"),
	}
}

func loadJSONConfig(path string, cfg *workerConfig) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, cfg)
}

func parsePort(listen string) int {
	_, portStr, err := net.SplitHostPort(listen)
	if err != nil {
		return remote.DefaultPort
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p <= 0 {
		return remote.DefaultPort
	}
	return p
}

// --- TTS Backend ---

type workerTTSBackend struct {
	mu            sync.Mutex
	modelDir      string
	threads       int
	useGPU        bool
	maxClause     int
	idleUnloadMin int
	eng           *tts.MultiEngine
	loadedSet     map[string]bool
	blends        []config.CustomVoiceBlend
}

func newWorkerTTSBackend(modelDir string, threads int, useGPU bool, maxClause, idleUnloadMin int) *workerTTSBackend {
	b := &workerTTSBackend{
		modelDir:      modelDir,
		threads:       max(threads, 1),
		useGPU:        useGPU,
		maxClause:     max(maxClause, 4),
		idleUnloadMin: idleUnloadMin,
		loadedSet:     make(map[string]bool),
	}
	b.reloadInstalledLocked()
	return b
}

func (b *workerTTSBackend) installedFamiliesLocked() []string {
	var out []string
	for _, spec := range tts.AllModelFamilies {
		if spec.ID == tts.ModelKokoroIntl {
			continue
		}
		if tts.IsModelFamilyInstalled(b.modelDir, spec.ID, b.useGPU) {
			out = append(out, spec.ID)
		}
	}
	return out
}

func (b *workerTTSBackend) reloadInstalledLocked() {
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
	eng, err := tts.NewMultiEngine(b.modelDir, installed, b.threads, b.useGPU, b.maxClause, b.idleUnloadMin)
	if err != nil {
		log.Printf("[Worker-TTS] Warning: could not load installed families %v: %v", installed, err)
		return
	}
	b.eng = eng
	b.loadedSet = make(map[string]bool, len(installed))
	for _, fam := range eng.LoadedFamilies() {
		b.loadedSet[fam] = true
	}
}

func (b *workerTTSBackend) EnsureModel(ctx context.Context, family string, onProgress remote.ProgressCallback) (remote.ModelState, error) {
	fam := strings.ToLower(strings.TrimSpace(family))
	if fam == tts.ModelKokoroIntl {
		fam = tts.ModelKokoro
	}
	spec, ok := tts.ModelSpecByID(fam)
	display := fam
	if ok && spec.ShortName != "" {
		display = spec.ShortName
	}

	if !tts.IsModelFamilyInstalled(b.modelDir, fam, b.useGPU) {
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
			if err := tts.DownloadKokoroModelForModeWithContext(ctx, b.modelDir, b.useGPU, prog); err != nil {
				return remote.ModelState{}, err
			}
		} else {
			if err := tts.DownloadModelFamilyWithContext(ctx, b.modelDir, fam, b.useGPU, prog); err != nil {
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
	status := remote.ModelStatusReady
	if !loaded {
		return remote.ModelState{}, fmt.Errorf("downloaded %s but engine failed to load", fam)
	}
	return remote.ModelState{
		Kind:        remote.ModelKindTTS,
		ID:          fam,
		DisplayName: display,
		Status:      status,
		ProgressPct: 100,
		Loaded:      loaded,
		Provider:    prov,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

func (b *workerTTSBackend) InspectModels() []remote.ModelState {
	b.mu.Lock()
	defer b.mu.Unlock()
	statuses := tts.InspectAllLocalModelStatuses(b.modelDir, b.useGPU)
	var out []remote.ModelState
	for _, spec := range tts.AllModelFamilies {
		if spec.ID == tts.ModelKokoroIntl {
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
			prov = b.eng.Provider()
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

func (b *workerTTSBackend) SyncBlends(blends []config.CustomVoiceBlend) error {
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

func (b *workerTTSBackend) CheckUpdates(ctx context.Context) ([]remote.ModelUpdateInfo, error) {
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

func (b *workerTTSBackend) ApplyUpdates(ctx context.Context, families []string, onProgress remote.ProgressCallback) error {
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

func (b *workerTTSBackend) Synthesize(text, voiceID string, speed float32) ([]float32, int, error) {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return nil, 0, tts.ErrModelNotFound
	}
	return eng.Synthesize(text, voiceID, speed)
}

func (b *workerTTSBackend) SynthesizeStream(text, voiceID string, speed float32, onChunk func([]float32, int) bool) error {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return tts.ErrModelNotFound
	}
	return eng.SynthesizeStream(text, voiceID, speed, onChunk)
}

func (b *workerTTSBackend) Voices() []string {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return nil
	}
	return eng.Voices()
}

func (b *workerTTSBackend) NumSpeakers() int {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return 0
	}
	return eng.NumSpeakers()
}

func (b *workerTTSBackend) LoadedFamilies() []string {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return nil
	}
	return eng.LoadedFamilies()
}

func (b *workerTTSBackend) Provider() string {
	b.mu.Lock()
	eng := b.eng
	b.mu.Unlock()
	if eng == nil {
		return "none"
	}
	return eng.Provider()
}

func (b *workerTTSBackend) Close() error {
	b.mu.Lock()
	eng := b.eng
	b.eng = nil
	b.mu.Unlock()
	if eng != nil {
		return eng.Close()
	}
	return nil
}

// --- STT Backend ---

type workerSTTBackend struct {
	mu         sync.Mutex
	modelDir   string
	threads    int
	useGPU     bool
	whisperURL string
	engines    map[string]stt.Engine
	httpCli    *http.Client
}

func newWorkerSTTBackend(modelDir string, threads int, useGPU bool, whisperURL string) *workerSTTBackend {
	return &workerSTTBackend{
		modelDir:   modelDir,
		threads:    max(threads, 1),
		useGPU:     useGPU,
		whisperURL: strings.TrimRight(strings.TrimSpace(whisperURL), "/"),
		engines:    make(map[string]stt.Engine),
		httpCli:    &http.Client{Timeout: 45 * time.Second},
	}
}

func (b *workerSTTBackend) computeDevice() string {
	if b.useGPU {
		return "auto"
	}
	return "cpu"
}

func (b *workerSTTBackend) EnsureModel(ctx context.Context, family string, onProgress remote.ProgressCallback) (remote.ModelState, error) {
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

func (b *workerSTTBackend) InspectModels() []remote.ModelState {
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
		prov := "Whisper Server"
		if eng != nil {
			prov = eng.Provider()
		}
		status := remote.ModelStatusLoading
		if loaded || b.whisperURL != "" {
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

func (b *workerSTTBackend) CheckUpdates(ctx context.Context) ([]remote.ModelUpdateInfo, error) {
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

func (b *workerSTTBackend) ApplyUpdates(ctx context.Context, families []string, onProgress remote.ProgressCallback) error {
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

func (b *workerSTTBackend) Transcribe(ctx context.Context, family string, samples []float32, sampleRate int, spokenLangs []string) (remote.STTTranscribeResponse, error) {
	if b.whisperURL != "" {
		return b.transcribeViaSidecar(ctx, samples, sampleRate, spokenLangs)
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
	tr, err := eng.Transcribe(samples, sampleRate, spokenLangs)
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

func (b *workerSTTBackend) transcribeViaSidecar(ctx context.Context, samples []float32, sampleRate int, spokenLangs []string) (remote.STTTranscribeResponse, error) {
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
	_ = mw.Close()

	url := b.whisperURL
	if !strings.HasSuffix(url, "/inference") && !strings.HasSuffix(url, "/transcriptions") {
		url += "/inference"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
	if err != nil {
		return remote.STTTranscribeResponse{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := b.httpCli.Do(req)
	if err != nil {
		return remote.STTTranscribeResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()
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

func (b *workerSTTBackend) Provider() string {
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

func (b *workerSTTBackend) Close() error {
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

type workerTranslateBackend struct {
	mu               sync.Mutex
	ollamaURL        string
	svc              *translate.Service
	httpCli          *http.Client
	models           map[string]remote.ModelState
	waitPollInterval time.Duration
}

func newWorkerTranslateBackend(ollamaURL string) *workerTranslateBackend {
	url := strings.TrimRight(strings.TrimSpace(ollamaURL), "/")
	if url == "" {
		url = translate.DefaultOllamaURL
	}
	b := &workerTranslateBackend{
		ollamaURL:        url,
		svc:              translate.NewService(),
		httpCli:          &http.Client{Timeout: 10 * time.Second},
		models:           make(map[string]remote.ModelState),
		waitPollInterval: time.Second,
	}
	b.svc.SetHTTPClient(&http.Client{Timeout: 15 * time.Second})
	b.refreshTags()
	return b
}

func (b *workerTranslateBackend) refreshTags() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.ollamaURL+"/api/tags", nil)
	if err != nil {
		return
	}
	resp, err := b.httpCli.Do(req)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var parsed struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&parsed); err != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range parsed.Models {
		b.models[m.Name] = remote.ModelState{
			Kind:        remote.ModelKindTranslate,
			ID:          m.Name,
			DisplayName: m.Name,
			Status:      remote.ModelStatusReady,
			ProgressPct: 100,
			Loaded:      true,
			Provider:    "Ollama",
		}
	}
}

func (b *workerTranslateBackend) hasModel(ctx context.Context, model string) bool {
	payload, _ := json.Marshal(map[string]string{"model": model})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.ollamaURL+"/api/show", bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.httpCli.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (b *workerTranslateBackend) pullModel(ctx context.Context, model string, onProgress remote.ProgressCallback) error {
	payload, _ := json.Marshal(map[string]any{"model": model, "stream": true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.ollamaURL+"/api/pull", bytes.NewReader(payload))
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

func (b *workerTranslateBackend) waitForOllama(ctx context.Context, maxWait time.Duration) error {
	deadline := time.Now().Add(maxWait)
	pollInterval := b.waitPollInterval
	if pollInterval <= 0 {
		pollInterval = time.Second
	}
	for {
		reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, b.ollamaURL+"/api/tags", nil)
		var ready bool
		var lastErr error
		if err != nil {
			lastErr = err
		} else {
			resp, doErr := b.httpCli.Do(req)
			if doErr != nil {
				lastErr = doErr
			} else {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					ready = true
				} else {
					lastErr = fmt.Errorf("ollama /api/tags HTTP %d", resp.StatusCode)
				}
			}
		}
		cancel()
		if ready {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("ollama unavailable at %s after %s: %w", b.ollamaURL, maxWait, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func (b *workerTranslateBackend) warmModel(ctx context.Context, model string) error {
	warmCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	payload, _ := json.Marshal(map[string]any{
		"model":      model,
		"prompt":     "",
		"stream":     false,
		"keep_alive": "30m",
	})
	req, err := http.NewRequestWithContext(warmCtx, http.MethodPost, b.ollamaURL+"/api/generate", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	warmCli := &http.Client{Timeout: 0}
	resp, err := warmCli.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("ollama warm HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (b *workerTranslateBackend) EnsureModel(ctx context.Context, model string, onProgress remote.ProgressCallback) (remote.ModelState, error) {
	m := strings.TrimSpace(model)
	if m == "" {
		m = translate.DefaultOllamaModel
	}
	if err := b.waitForOllama(ctx, 20*time.Second); err != nil {
		return remote.ModelState{}, err
	}
	if !b.hasModel(ctx, m) {
		if err := b.pullModel(ctx, m, onProgress); err != nil {
			return remote.ModelState{}, err
		}
	}
	if err := b.warmModel(ctx, m); err != nil {
		log.Printf("[Worker-Translate] Warning: failed to warm Ollama model %q into VRAM: %v", m, err)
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

func (b *workerTranslateBackend) InspectModels() []remote.ModelState {
	b.refreshTags()
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]remote.ModelState, 0, len(b.models))
	for _, m := range b.models {
		out = append(out, m)
	}
	return out
}

func (b *workerTranslateBackend) CheckUpdates(_ context.Context) ([]remote.ModelUpdateInfo, error) {
	// Ollama tags can be refreshed cleanly during ApplyUpdates on the 1h idle schedule.
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]remote.ModelUpdateInfo, 0, len(b.models))
	for _, m := range b.models {
		out = append(out, remote.ModelUpdateInfo{
			ID:              m.ID,
			DisplayName:     m.DisplayName,
			UpdateAvailable: false,
		})
	}
	return out, nil
}

func (b *workerTranslateBackend) ApplyUpdates(ctx context.Context, models []string, onProgress remote.ProgressCallback) error {
	var firstErr error
	for _, m := range models {
		if err := b.pullModel(ctx, m, onProgress); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	b.refreshTags()
	return firstErr
}

func (b *workerTranslateBackend) Translate(ctx context.Context, req remote.TranslateRequest) (remote.TranslateResponse, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = translate.DefaultOllamaModel
	}
	opts := translate.Options{
		Provider:       translate.ProviderOllama,
		EndpointURL:    b.ollamaURL,
		Model:          model,
		SourceLang:     req.SourceLang,
		TargetLang:     req.TargetLang,
		BypassCache:    true,
		ForceTranslate: req.ForceTranslate,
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

func (b *workerTranslateBackend) Provider() string { return "Ollama" }
func (b *workerTranslateBackend) Close() error     { return nil }

// --- GPU Telemetry Probe ---

func newNvidiaSMIProbe() remote.GPUProbe {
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
		out, err := exec.CommandContext(ctx, "nvidia-smi",
			"--query-gpu=name,memory.used,memory.total",
			"--format=csv,noheader,nounits").Output()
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

func main() {
	cfg := defaultWorkerConfig()

	configPath := flag.String("config", "", "Optional path to JSON worker config file")
	listen := flag.String("listen", cfg.Listen, "HTTP listen address (e.g. :8770)")
	discPort := flag.Int("discovery-port", cfg.DiscoveryPort, "UDP LAN discovery port (0 to disable)")
	name := flag.String("name", cfg.Name, "Worker display name for LAN discovery")
	modelDir := flag.String("model-dir", cfg.ModelDir, "Directory for TTS model packs and requested_models.json")
	sttModelDir := flag.String("stt-model-dir", cfg.STTModelDir, "Directory for Whisper STT model packs")
	useGPU := flag.Bool("gpu", cfg.UseGPU, "Enable GPU execution provider where supported")
	threads := flag.Int("threads", cfg.Threads, "CPU inference threads")
	maxClause := flag.Int("max-clause", cfg.MaxClauseWords, "Max clause words per streaming TTS chunk")
	idleUnload := flag.Int("idle-unload", cfg.IdleUnloadMin, "Idle minutes before unloading local model sessions (0 = keep loaded)")
	ollamaURL := flag.String("ollama-url", cfg.OllamaURL, "Ollama endpoint URL for remote translation")
	whisperURL := flag.String("whisper-url", cfg.WhisperURL, "Optional external whisper.cpp HTTP server URL")
	updateCheckStr := flag.String("update-check-interval", cfg.UpdateCheckInterval, "Interval to check upstream model digests (e.g. 30m)")
	updateIdleStr := flag.String("update-idle", cfg.UpdateIdleDuration, "Zero-client idle duration before applying automatic model updates (e.g. 1h)")
	blendIdleStr := flag.String("blend-idle", cfg.BlendIdleDuration, "Idle duration with 0 client references before evicting a custom blend (e.g. 24h)")
	maxBlendsFlag := flag.Int("max-blends", cfg.MaxCustomBlends, "Maximum active custom voice blends allowed on worker (capped at 100)")
	token := flag.String("token", cfg.Token, "Optional Bearer auth token (or TOWNCRIER_REMOTE_TOKEN env)")
	flag.Parse()

	if *configPath != "" {
		if err := loadJSONConfig(*configPath, &cfg); err != nil {
			log.Fatalf("[Worker] Failed to load config %s: %v", *configPath, err)
		}
	}
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "listen":
			cfg.Listen = *listen
		case "discovery-port":
			cfg.DiscoveryPort = *discPort
		case "name":
			cfg.Name = *name
		case "model-dir":
			cfg.ModelDir = *modelDir
		case "stt-model-dir":
			cfg.STTModelDir = *sttModelDir
		case "gpu":
			cfg.UseGPU = *useGPU
		case "threads":
			cfg.Threads = *threads
		case "max-clause":
			cfg.MaxClauseWords = *maxClause
		case "idle-unload":
			cfg.IdleUnloadMin = *idleUnload
		case "ollama-url":
			cfg.OllamaURL = *ollamaURL
		case "whisper-url":
			cfg.WhisperURL = *whisperURL
		case "update-check-interval":
			cfg.UpdateCheckInterval = *updateCheckStr
		case "update-idle":
			cfg.UpdateIdleDuration = *updateIdleStr
		case "blend-idle":
			cfg.BlendIdleDuration = *blendIdleStr
		case "max-blends":
			cfg.MaxCustomBlends = *maxBlendsFlag
		case "token":
			cfg.Token = *token
		}
	})

	updateCheckInterval, err := time.ParseDuration(cfg.UpdateCheckInterval)
	if err != nil || updateCheckInterval <= 0 {
		updateCheckInterval = 30 * time.Minute
	}
	updateIdleDuration, err := time.ParseDuration(cfg.UpdateIdleDuration)
	if err != nil || updateIdleDuration <= 0 {
		updateIdleDuration = remote.DefaultUpdateIdleDuration
	}
	blendIdleDuration, err := time.ParseDuration(cfg.BlendIdleDuration)
	if err != nil || blendIdleDuration <= 0 {
		blendIdleDuration = remote.DefaultBlendIdleDuration
	}
	maxCustomBlends := cfg.MaxCustomBlends
	if maxCustomBlends <= 0 || maxCustomBlends > remote.DefaultMaxCustomBlends {
		maxCustomBlends = remote.DefaultMaxCustomBlends
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ttsBack := newWorkerTTSBackend(cfg.ModelDir, cfg.Threads, cfg.UseGPU, cfg.MaxClauseWords, cfg.IdleUnloadMin)
	sttBack := newWorkerSTTBackend(cfg.STTModelDir, cfg.Threads, cfg.UseGPU, cfg.WhisperURL)
	trBack := newWorkerTranslateBackend(cfg.OllamaURL)

	reqPath := filepath.Join(cfg.ModelDir, "requested_models.json")
	srv := remote.NewServer(remote.ServerConfig{
		Version:             AppVersion,
		AuthToken:           cfg.Token,
		RequestedModelsPath: reqPath,
		UpdateCheckInterval: updateCheckInterval,
		UpdateIdleDuration:  updateIdleDuration,
		MaxCustomBlends:     maxCustomBlends,
		BlendIdleDuration:   blendIdleDuration,
		TTS:                 ttsBack,
		STT:                 sttBack,
		Translate:           trBack,
		GPUProbe:            newNvidiaSMIProbe(),
	})
	srv.Start(ctx)
	defer srv.Stop()

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	httpPort := parsePort(cfg.Listen)
	if cfg.DiscoveryPort > 0 {
		if dErr := remote.StartDiscoveryResponder(ctx, cfg.DiscoveryPort, func() remote.DiscoveryBeacon {
			return srv.Beacon(cfg.Name, httpPort)
		}); dErr != nil {
			log.Printf("[Worker] Warning: UDP discovery failed on :%d: %v", cfg.DiscoveryPort, dErr)
		} else {
			log.Printf("[Worker] UDP LAN discovery listening on :%d (name=%q)", cfg.DiscoveryPort, cfg.Name)
		}
	}

	go func() {
		log.Printf("[Worker] TownCrier remote processing worker listening on %s (update-idle=%s, blend-idle=%s, max-blends=%d)",
			cfg.Listen, updateIdleDuration, blendIdleDuration, maxCustomBlends)
		if lErr := httpSrv.ListenAndServe(); lErr != nil && !errors.Is(lErr, http.ErrServerClosed) {
			log.Fatalf("[Worker] HTTP server error: %v", lErr)
		}
	}()

	<-ctx.Done()
	log.Println("[Worker] Shutting down...")
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = httpSrv.Shutdown(shutCtx)
	shutCancel()

	_ = ttsBack.Close()
	_ = sttBack.Close()
	_ = trBack.Close()
	log.Println("[Worker] Stopped.")
}
