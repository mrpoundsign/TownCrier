package remote

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	defaultClientLeaseTTL      = 45 * time.Second
	defaultUpdateCheckInterval = 30 * time.Minute
	maxSTTUploadBytes          = 32 << 20 // 32 MB safety limit per STT request
)

// ProgressCallback reports download/install progress in [0, 100].
type ProgressCallback func(pct int, message string)

// ModelUpdateInfo reports whether an installed model has an available upstream update.
type ModelUpdateInfo struct {
	ID              string
	DisplayName     string
	UpdateAvailable bool
	Reason          string
}

// DynamicTTSAllowlist may be implemented by a TTSBackend (such as a composite peer router)
// whose allowed TTS families are the union of local and connected peer workers.
type DynamicTTSAllowlist interface {
	AllowedTTSModels() []string
}

// TTSBackend executes TTS synthesis and model lifecycle operations for Server.
type TTSBackend interface {
	Synthesize(text string, voiceID string, speed float32) ([]float32, int, error)
	SynthesizeStream(text string, voiceID string, speed float32, onChunk func(samples []float32, sampleRate int) bool) error
	EnsureModel(ctx context.Context, family string, onProgress ProgressCallback) (ModelState, error)
	InspectModels() []ModelState
	SyncBlends(blends []config.CustomVoiceBlend) error
	CheckUpdates(ctx context.Context) ([]ModelUpdateInfo, error)
	ApplyUpdates(ctx context.Context, families []string, onProgress ProgressCallback) error
	Voices() []string
	NumSpeakers() int
	LoadedFamilies() []string
	Provider() string
	Close() error
}

// STTBackend executes speech transcription and Whisper model lifecycle operations for Server.
type STTBackend interface {
	Transcribe(ctx context.Context, family string, samples []float32, sampleRate int, spokenLangs []string) (STTTranscribeResponse, error)
	EnsureModel(ctx context.Context, family string, onProgress ProgressCallback) (ModelState, error)
	InspectModels() []ModelState
	CheckUpdates(ctx context.Context) ([]ModelUpdateInfo, error)
	ApplyUpdates(ctx context.Context, families []string, onProgress ProgressCallback) error
	Provider() string
	Close() error
}

// PromptSTTBackend may optionally be implemented by an STTBackend that supports
// stateless per-request initial_prompt hints without cross-client context bleed.
type PromptSTTBackend interface {
	STTBackend
	TranscribeWithPrompt(ctx context.Context, family string, samples []float32, sampleRate int, spokenLangs []string, prompt string) (STTTranscribeResponse, error)
}

// TranslateBackend executes translation and LLM/model lifecycle operations for Server.
type TranslateBackend interface {
	Translate(ctx context.Context, req TranslateRequest) (TranslateResponse, error)
	EnsureModel(ctx context.Context, model string, onProgress ProgressCallback) (ModelState, error)
	InspectModels() []ModelState
	CheckUpdates(ctx context.Context) ([]ModelUpdateInfo, error)
	ApplyUpdates(ctx context.Context, models []string, onProgress ProgressCallback) error
	Provider() string
	Close() error
}

// LLMBackend executes general chat completions via the worker's LLM host (e.g. Ollama).
type LLMBackend interface {
	Chat(ctx context.Context, req LLMChatRequest) (LLMChatResponse, error)
}

// GPUProbe optionally returns current GPU utilization/VRAM telemetry.
type GPUProbe func() *GPUInfo

// ServerConfig configures a Server instance.
type ServerConfig struct {
	Version             string
	AuthToken           string
	RequestedModelsPath string
	UpdateCheckInterval time.Duration
	UpdateIdleDuration  time.Duration
	MaxCustomBlends     int           // defaults to DefaultMaxCustomBlends (100); capped at 100
	BlendIdleDuration   time.Duration // defaults to DefaultBlendIdleDuration (24h)
	AutoInstallMissing  *bool         // defaults to true when nil
	NowFunc             func() time.Time
	STTModel            string   // server-owned Whisper STT model family (defaults to whisper_turbo)
	TranslateModel      string   // server-owned Ollama translation model (defaults to config.DefaultOllamaModel)
	TTSModels           []string // optional server-owned allowlist of TTS model families (empty = allow any)
	PreloadAllowedTTS   bool     // automatically install & keep all configured TTSModels loaded on Start()
	TTS                 TTSBackend
	STT                 STTBackend
	Translate           TranslateBackend
	LLM                 LLMBackend
	DedicatedLLM        bool // when true, /v1/llm/chat runs on separate hardware and bypasses the local priorityGate
	GPUProbe            GPUProbe
}

type modelInstallJob struct {
	kind string
	id   string
}

type trackedBlend struct {
	Blend            config.CustomVoiceBlend
	LastReferencedAt time.Time
}

type persistedRequests struct {
	EnsureModelsRequest
	BlendLastReferenced map[string]int64 `json:"blend_last_referenced,omitempty"`
}

// Server exposes unified HTTP endpoints for remote TTS, STT, Translation, client-driven model installation,
// per-model telemetry, and 1-hour idle automatic updates.
type Server struct {
	mu                  sync.RWMutex
	version             string
	authToken           string
	requestedModelsPath string
	updateCheckInterval time.Duration
	updateIdleDuration  time.Duration
	maxCustomBlends     int
	blendIdleDuration   time.Duration
	autoInstallMissing  bool
	nowFunc             func() time.Time
	sttModel            string
	translateModel      string
	allowedTTSModels    []string
	allowedTTSSet       map[string]bool
	preloadAllowedTTS   bool

	tts                 TTSBackend
	stt                 STTBackend
	translate           TranslateBackend
	llm                 LLMBackend
	llmOwnedByTranslate bool
	dedicatedLLM        bool
	gate                *priorityGate
	gpuProbe            GPUProbe

	state          string
	message        string
	clients        map[string]time.Time
	clientTTL      time.Duration
	lastActivityAt time.Time

	models        map[string]ModelState
	blendsByID    map[string]trackedBlend
	clientBlends  map[string]map[string]struct{}
	requested     EnsureModelsRequest
	queuedKeys    map[string]bool
	installCh     chan modelInstallJob
	updating      bool
	lastCheckedAt time.Time

	mux *http.ServeMux

	lifecycleMu sync.Mutex
	started     bool
	cancelBg    context.CancelFunc
	wg          sync.WaitGroup
}

// NewServer constructs a unified remote processing HTTP server.
func NewServer(cfg ServerConfig) *Server {
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	checkInt := cfg.UpdateCheckInterval
	if checkInt <= 0 {
		checkInt = defaultUpdateCheckInterval
	}
	idleDur := cfg.UpdateIdleDuration
	if idleDur <= 0 {
		idleDur = DefaultUpdateIdleDuration
	}
	maxBlends := cfg.MaxCustomBlends
	if maxBlends <= 0 || maxBlends > DefaultMaxCustomBlends {
		maxBlends = DefaultMaxCustomBlends
	}
	blendIdle := cfg.BlendIdleDuration
	if blendIdle <= 0 {
		blendIdle = DefaultBlendIdleDuration
	}
	autoInstall := true
	if cfg.AutoInstallMissing != nil {
		autoInstall = *cfg.AutoInstallMissing
	}
	trModel := strings.TrimSpace(cfg.TranslateModel)
	if trModel == "" {
		trModel = config.DefaultOllamaModel
	}
	sttModel := normalizeRemoteSTTModel(cfg.STTModel)
	allowedTTSModels, allowedTTSSet := normalizeAllowedTTSModels(cfg.TTSModels)

	llmOwnedByTranslate := false
	llmBackend := cfg.LLM
	if llmBackend == nil && cfg.Translate != nil {
		if lb, ok := cfg.Translate.(LLMBackend); ok {
			llmBackend = lb
			llmOwnedByTranslate = true
		}
	} else if cfg.LLM != nil && cfg.Translate != nil && any(cfg.LLM) == any(cfg.Translate) {
		llmOwnedByTranslate = true
	}

	s := &Server{
		version:             strings.TrimSpace(cfg.Version),
		authToken:           strings.TrimSpace(cfg.AuthToken),
		requestedModelsPath: strings.TrimSpace(cfg.RequestedModelsPath),
		updateCheckInterval: checkInt,
		updateIdleDuration:  idleDur,
		maxCustomBlends:     maxBlends,
		blendIdleDuration:   blendIdle,
		autoInstallMissing:  autoInstall,
		nowFunc:             nowFn,
		sttModel:            sttModel,
		translateModel:      trModel,
		allowedTTSModels:    allowedTTSModels,
		allowedTTSSet:       allowedTTSSet,
		preloadAllowedTTS:   cfg.PreloadAllowedTTS,
		tts:                 cfg.TTS,
		stt:                 cfg.STT,
		translate:           cfg.Translate,
		llm:                 llmBackend,
		llmOwnedByTranslate: llmOwnedByTranslate,
		dedicatedLLM:        cfg.DedicatedLLM,
		gate:                newPriorityGate(),
		gpuProbe:            cfg.GPUProbe,
		state:               StateReady,
		message:             "Ready",
		clients:             make(map[string]time.Time),
		clientTTL:           defaultClientLeaseTTL,
		lastActivityAt:      nowFn(),
		models:              make(map[string]ModelState),
		blendsByID:          make(map[string]trackedBlend),
		clientBlends:        make(map[string]map[string]struct{}),
		queuedKeys:          make(map[string]bool),
		installCh:           make(chan modelInstallJob, 128),
	}

	s.seedInitialModels()
	s.loadPersistedRequestedModels()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.handleHealth)
	mux.HandleFunc("GET /v1/info", s.handleHealth)
	mux.HandleFunc("POST /v1/client/heartbeat", s.handleHeartbeat)
	mux.HandleFunc("POST /v1/client/disconnect", s.handleDisconnect)
	mux.HandleFunc("POST /v1/models/ensure", s.handleEnsureModels)
	mux.HandleFunc("POST /v1/models/check-updates", s.handleCheckUpdates)
	mux.HandleFunc("POST /v1/models/apply-updates", s.handleApplyUpdates)
	mux.HandleFunc("POST /v1/tts/synthesize", s.handleSynthesize)
	mux.HandleFunc("POST /v1/synthesize", s.handleSynthesize)
	mux.HandleFunc("POST /v1/stt/transcribe", s.handleSTTTranscribe)
	mux.HandleFunc("POST /v1/translate", s.handleTranslate)
	mux.HandleFunc("POST /v1/llm/chat", s.handleLLMChat)
	s.mux = mux

	return s
}

func (s *Server) seedInitialModels() {
	_, allowedSet := s.effectiveAllowedTTSModels()
	if s.tts != nil {
		for _, m := range s.tts.InspectModels() {
			if filtered, ok := s.filterModelForServerWithTTSAllowed(ModelKindTTS, m, allowedSet); ok {
				s.models[ModelKey(ModelKindTTS, filtered.ID)] = filtered
			}
		}
	}
	if s.stt != nil {
		for _, m := range s.stt.InspectModels() {
			if filtered, ok := s.filterModelForServer(ModelKindSTT, m); ok {
				s.models[ModelKey(ModelKindSTT, filtered.ID)] = filtered
			}
		}
	}
	if s.translate != nil {
		for _, m := range s.translate.InspectModels() {
			if filtered, ok := s.filterModelForServer(ModelKindTranslate, m); ok {
				s.models[ModelKey(ModelKindTranslate, filtered.ID)] = filtered
			}
		}
	}
}

// Start launches background model install workers and the 1-hour idle auto-update loop.
func (s *Server) Start(ctx context.Context) {
	s.lifecycleMu.Lock()
	if s.started {
		s.lifecycleMu.Unlock()
		return
	}
	s.started = true
	bgCtx, cancel := context.WithCancel(ctx)
	s.cancelBg = cancel
	s.lifecycleMu.Unlock()

	// Ensure any previously requested models from disk are queued on startup.
	s.mu.RLock()
	reqCopy := cloneEnsureRequest(s.requested)
	s.mu.RUnlock()
	if len(reqCopy.TTSModels) > 0 || reqCopy.EnsureSTT || len(reqCopy.STTModels) > 0 || reqCopy.EnsureTranslate || len(reqCopy.TranslateModels) > 0 || len(reqCopy.CustomBlends) > 0 {
		s.enqueueEnsureModels(reqCopy)
	}
	if s.tts != nil && s.preloadAllowedTTS && len(s.allowedTTSModels) > 0 {
		for _, fam := range s.allowedTTSModels {
			s.enqueueModel(ModelKindTTS, fam)
		}
	}

	s.wg.Add(2)
	go s.installWorker(bgCtx)
	go s.updateLoop(bgCtx)
}

// Stop stops background workers started by Start.
func (s *Server) Stop() {
	s.lifecycleMu.Lock()
	cancel := s.cancelBg
	s.cancelBg = nil
	s.started = false
	s.lifecycleMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

// Handler returns the HTTP handler for the unified remote server.
func (s *Server) Handler() http.Handler {
	return s.mux
}

// SetState updates the server's top-level lifecycle state and message.
func (s *Server) SetState(state, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = state
	s.message = message
}

func (s *Server) now() time.Time {
	if s.nowFunc != nil {
		return s.nowFunc()
	}
	return time.Now()
}

// DefaultSTTModel is the canonical default Whisper model family served when none is configured.
const DefaultSTTModel = "whisper_turbo"

func normalizeRemoteSTTModel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "turbo", "large-v3-turbo", "whisper_turbo":
		return DefaultSTTModel
	case "tiny", "whisper_tiny":
		return "whisper_tiny"
	case "base", "whisper_base":
		return "whisper_base"
	case "small", "whisper_small":
		return "whisper_small"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func (s *Server) effectiveSTTModel() string {
	return normalizeRemoteSTTModel(s.sttModel)
}

func (s *Server) effectiveTranslateModel() string {
	if m := strings.TrimSpace(s.translateModel); m != "" {
		return m
	}
	return config.DefaultOllamaModel
}

func normalizeAllowedTTSFamily(fam string) string {
	norm := strings.ToLower(strings.TrimSpace(fam))
	if norm == "kokoro_intl" {
		return "kokoro"
	}
	return norm
}

func normalizeAllowedTTSModels(raw []string) ([]string, map[string]bool) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out []string
	set := make(map[string]bool, len(raw))
	for _, entry := range raw {
		norm := normalizeAllowedTTSFamily(entry)
		if norm == "" || set[norm] {
			continue
		}
		set[norm] = true
		out = append(out, norm)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, set
}

func (s *Server) effectiveAllowedTTSModels() ([]string, map[string]bool) {
	if dyn, ok := s.tts.(DynamicTTSAllowlist); ok {
		return normalizeAllowedTTSModels(dyn.AllowedTTSModels())
	}
	return s.allowedTTSModels, s.allowedTTSSet
}

func (s *Server) isTTSModelAllowed(fam string) bool {
	_, allowedSet := s.effectiveAllowedTTSModels()
	if len(allowedSet) == 0 {
		return true
	}
	return allowedSet[normalizeAllowedTTSFamily(fam)]
}

// syncDynamicTTSModels refreshes in-memory TTS model entries from a DynamicTTSAllowlist backend
// (outside s.mu) so newly connected or updated peer workers appear immediately in Info and ready checks.
func (s *Server) syncDynamicTTSModels() {
	if s.tts == nil {
		return
	}
	if _, ok := s.tts.(DynamicTTSAllowlist); !ok {
		return
	}
	items := s.tts.InspectModels()
	_, allowedSet := s.effectiveAllowedTTSModels()

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(allowedSet) > 0 {
		for key, st := range s.models {
			if st.Kind != ModelKindTTS {
				continue
			}
			if st.Status == ModelStatusQueued || st.Status == ModelStatusDownloading || st.Status == ModelStatusLoading || st.Status == ModelStatusUpdating {
				continue
			}
			if !allowedSet[normalizeAllowedTTSFamily(st.ID)] {
				delete(s.models, key)
			}
		}
	}
	for _, m := range items {
		filtered, ok := s.filterModelForServerWithTTSAllowed(ModelKindTTS, m, allowedSet)
		if !ok {
			continue
		}
		key := ModelKey(ModelKindTTS, filtered.ID)
		if cur, exists := s.models[key]; exists {
			if cur.Status == ModelStatusQueued || cur.Status == ModelStatusDownloading || cur.Status == ModelStatusLoading || cur.Status == ModelStatusUpdating {
				continue
			}
			// Preserve previously discovered UpdateAvailable flag when backend inspect returns false.
			if cur.UpdateAvailable && !filtered.UpdateAvailable {
				filtered.UpdateAvailable = true
				filtered.UpdateReason = cur.UpdateReason
			}
		}
		s.models[key] = filtered
	}
}

func translateModelMatches(candidate, configured string) bool {
	cand := strings.ToLower(strings.TrimSpace(candidate))
	target := strings.ToLower(strings.TrimSpace(configured))
	if cand == "" || target == "" {
		return false
	}
	if cand == target {
		return true
	}
	return !strings.Contains(target, ":") && cand == target+":latest"
}

func (s *Server) filterModelForServer(kind string, m ModelState) (ModelState, bool) {
	_, allowedSet := s.effectiveAllowedTTSModels()
	return s.filterModelForServerWithTTSAllowed(kind, m, allowedSet)
}

func (s *Server) filterModelForServerWithTTSAllowed(kind string, m ModelState, allowedTTSSet map[string]bool) (ModelState, bool) {
	m.Kind = kind
	switch kind {
	case ModelKindTTS:
		norm := normalizeAllowedTTSFamily(m.ID)
		if len(allowedTTSSet) > 0 && !allowedTTSSet[norm] {
			return ModelState{}, false
		}
		m.ID = norm
		return m, true
	case ModelKindSTT:
		norm := normalizeRemoteSTTModel(m.ID)
		if norm != s.effectiveSTTModel() {
			return ModelState{}, false
		}
		m.ID = norm
		return m, true
	case ModelKindTranslate:
		target := s.effectiveTranslateModel()
		if !translateModelMatches(m.ID, target) {
			return ModelState{}, false
		}
		m.ID = target
		if strings.TrimSpace(m.DisplayName) == "" || translateModelMatches(m.DisplayName, target) {
			m.DisplayName = target
		}
		return m, true
	default:
		return m, true
	}
}

func (s *Server) pruneClientsLocked(now time.Time) {
	for id, seen := range s.clients {
		if now.Sub(seen) > s.clientTTL {
			delete(s.clients, id)
			delete(s.clientBlends, id)
		}
	}
}

func (s *Server) touchClient(clientID string) {
	id := strings.TrimSpace(clientID)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "" {
		s.clients[id] = now
		for cid := range s.clientBlends[id] {
			if tb, ok := s.blendsByID[cid]; ok {
				tb.LastReferencedAt = now
				s.blendsByID[cid] = tb
			}
		}
	}
	s.pruneClientsLocked(now)
	s.lastActivityAt = now
}

func (s *Server) removeClient(clientID string) {
	id := strings.TrimSpace(clientID)
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, id)
	delete(s.clientBlends, id)
}

// ActiveClients prunes expired leases and returns the current number of active clients.
func (s *Server) ActiveClients() int {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneClientsLocked(now)
	return len(s.clients)
}

// Info returns a snapshot of server state, capabilities, GPU telemetry, and per-model state.
func (s *Server) Info() InfoResponse {
	s.syncDynamicTTSModels()
	allowedTTSList, allowedTTSSet := s.effectiveAllowedTTSModels()

	now := s.now()
	s.mu.Lock()
	s.pruneClientsLocked(now)
	state := s.state
	msg := s.message
	ver := s.version
	active := len(s.clients)
	idleDur := max(now.Sub(s.lastActivityAt), 0)
	if active > 0 {
		idleDur = 0
	}
	models := make(map[string]ModelState, len(s.models))
	updatesPending := false
	hasWorkingModel := false
	for k, v := range s.models {
		models[k] = v
		if v.UpdateAvailable {
			updatesPending = true
		}
		if v.Status == ModelStatusQueued || v.Status == ModelStatusDownloading || v.Status == ModelStatusLoading || v.Status == ModelStatusUpdating {
			hasWorkingModel = true
		}
	}
	if s.updating && state == StateReady {
		state = StateUpdating
		msg = "Updating models..."
	} else if hasWorkingModel && state == StateReady {
		// Keep StateReady when at least one model is usable, or report loading only if no models ready yet.
		anyReady := false
		for _, m := range models {
			if m.Status == ModelStatusReady {
				anyReady = true
				break
			}
		}
		if !anyReady {
			state = StateLoading
			msg = "Installing requested models..."
		}
	}
	activeBlends := len(s.blendsByID)
	maxBlends := s.maxCustomBlends
	blendIdleSec := int64(s.blendIdleDuration.Seconds())
	s.mu.Unlock()

	info := InfoResponse{
		State:   state,
		Message: msg,
		Version: ver,
		Capabilities: Capabilities{
			TTS:       s.tts != nil,
			STT:       s.stt != nil,
			Translate: s.translate != nil,
			LLM:       s.llm != nil,
		},
		Models:            models,
		ActiveClients:     active,
		IdleSeconds:       int64(idleDur.Seconds()),
		UpdateIdleSeconds: int64(s.updateIdleDuration.Seconds()),
		UpdatesPending:    updatesPending,
		ActiveBlends:      activeBlends,
		MaxBlends:         maxBlends,
		BlendIdleSeconds:  blendIdleSec,
	}

	var providers []string
	if s.tts != nil {
		info.Voices = s.tts.Voices()
		info.NumSpeakers = s.tts.NumSpeakers()
		loaded := s.tts.LoadedFamilies()
		if len(allowedTTSSet) > 0 {
			filtered := make([]string, 0, len(loaded))
			for _, fam := range loaded {
				if allowedTTSSet[normalizeAllowedTTSFamily(fam)] {
					filtered = append(filtered, fam)
				}
			}
			info.LoadedFamilies = filtered
			info.AllowedTTSModels = slices.Clone(allowedTTSList)
		} else {
			info.LoadedFamilies = loaded
		}
		if p := strings.TrimSpace(s.tts.Provider()); p != "" {
			providers = append(providers, "TTS: "+p)
		}
	}
	if s.stt != nil {
		info.STTModel = s.effectiveSTTModel()
		if p := strings.TrimSpace(s.stt.Provider()); p != "" {
			providers = append(providers, "STT: "+p)
		}
	}
	if s.translate != nil {
		info.TranslateModel = s.effectiveTranslateModel()
		if p := strings.TrimSpace(s.translate.Provider()); p != "" {
			providers = append(providers, "Translate: "+p)
		}
	}
	info.Provider = strings.Join(providers, " | ")

	if s.gpuProbe != nil {
		info.GPU = s.gpuProbe()
	}

	return info
}

// Beacon constructs a UDP discovery response describing this worker.
func (s *Server) Beacon(name string, port int) DiscoveryBeacon {
	info := s.Info()
	return DiscoveryBeacon{
		Name:             name,
		Port:             port,
		State:            info.State,
		Message:          info.Message,
		Provider:         info.Provider,
		Capabilities:     info.Capabilities,
		GPU:              info.GPU,
		LoadedFamilies:   info.LoadedFamilies,
		AllowedTTSModels: info.AllowedTTSModels,
		RequiresAuth:     s.authToken != "",
		Version:          info.Version,
	}
}

func (s *Server) checkAuth(r *http.Request) bool {
	if s.authToken == "" {
		return true
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(auth, prefix) {
		return false
	}
	token := strings.TrimPrefix(auth, prefix)
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.authToken)) == 1
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if cid := strings.TrimSpace(r.Header.Get("X-TownCrier-Client-ID")); cid != "" {
		s.touchClient(cid)
	}
	info := s.Info()
	status := http.StatusOK
	if info.State != StateReady {
		w.Header().Set("Retry-After", "2")
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, info)
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	clientID := strings.TrimSpace(r.Header.Get("X-TownCrier-Client-ID"))
	if clientID == "" {
		clientID = r.RemoteAddr
	}
	s.touchClient(clientID)
	info := s.Info()
	status := http.StatusOK
	if info.State != StateReady {
		w.Header().Set("Retry-After", "2")
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, info)
}

func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	s.removeClient(r.Header.Get("X-TownCrier-Client-ID"))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleEnsureModels(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	clientID := strings.TrimSpace(r.Header.Get("X-TownCrier-Client-ID"))
	if clientID == "" {
		clientID = r.RemoteAddr
	}
	s.touchClient(clientID)

	var req EnsureModelsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request json"})
		return
	}

	blendsChanged, err := s.syncClientBlends(clientID, req.CustomBlends)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if blendsChanged && s.tts != nil {
		_ = s.tts.SyncBlends(s.allCustomBlends())
	}

	s.enqueueEnsureModels(req)
	info := s.Info()
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleCheckUpdates(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	s.touchClient(r.Header.Get("X-TownCrier-Client-ID"))

	if err := s.CheckUpdatesNow(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.Info())
}

func (s *Server) handleApplyUpdates(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	s.touchClient(r.Header.Get("X-TownCrier-Client-ID"))

	if err := s.ApplyUpdatesNow(r.Context()); err != nil {
		if errors.Is(err, errUpdateInProgress) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.Info())
}

func (s *Server) handleSynthesize(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	s.touchClient(r.Header.Get("X-TownCrier-Client-ID"))

	if s.tts == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "TTS subsystem not enabled on this worker"})
		return
	}

	var req SynthesizeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request json"})
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "text is required"})
		return
	}
	if req.Speed <= 0 {
		req.Speed = 1.0
	}

	voiceID := strings.TrimSpace(req.VoiceID)
	if req.Blend != nil {
		normBlends := config.NormalizeCustomVoiceBlends([]config.CustomVoiceBlend{*req.Blend})
		if len(normBlends) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid custom voice blend"})
			return
		}
		famBlend := normalizeAllowedTTSFamily(normBlends[0].Family)
		if famBlend == "" {
			famBlend = "kokoro"
		}
		if !s.isTTSModelAllowed(famBlend) {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("TTS model family %q is not enabled on this worker", famBlend),
			})
			return
		}
		cid, blendsChanged, bErr := s.registerInlineBlend(normBlends[0])
		if bErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": bErr.Error()})
			return
		}
		voiceID = cid
		if blendsChanged && s.tts != nil {
			_ = s.tts.SyncBlends(s.allCustomBlends())
		}
		if s.autoInstallMissing {
			s.enqueueModel(ModelKindTTS, famBlend)
		}
	} else {
		s.touchBlendReference(voiceID)
	}

	fam := InferTTSFamilyFromVoice(voiceID)
	if fam != "" && !s.isTTSModelAllowed(fam) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("TTS model family %q is not enabled on this worker", fam),
		})
		return
	}
	if fam != "" && !s.isModelReady(ModelKindTTS, fam) {
		if s.autoInstallMissing {
			s.enqueueModel(ModelKindTTS, fam)
		}
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusServiceUnavailable, s.Info())
		return
	}

	releaseHigh := s.gate.AcquireHigh()

	if req.Stream {
		defer releaseHigh()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		rc := http.NewResponseController(w)

		ctx := r.Context()
		_ = s.tts.SynthesizeStream(req.Text, voiceID, req.Speed, func(samples []float32, sampleRate int) bool {
			if ctx.Err() != nil {
				return false
			}
			if len(samples) == 0 {
				return true
			}
			_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if wErr := WritePCMFrame(w, sampleRate, samples); wErr != nil {
				return false
			}
			if flusher != nil {
				flusher.Flush()
			}
			_ = rc.SetWriteDeadline(time.Time{})
			return true
		})
		return
	}

	samples, sampleRate, err := s.tts.Synthesize(req.Text, voiceID, req.Speed)
	releaseHigh()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_ = WritePCMFrame(w, sampleRate, samples)
}

func (s *Server) handleSTTTranscribe(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	s.touchClient(r.Header.Get("X-TownCrier-Client-ID"))

	if s.stt == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "STT subsystem not enabled on this worker"})
		return
	}

	family := s.effectiveSTTModel()

	if !s.isModelReady(ModelKindSTT, family) {
		if s.autoInstallMissing {
			s.enqueueModel(ModelKindSTT, family)
		}
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusServiceUnavailable, s.Info())
		return
	}

	sampleRate := 16000
	if srRaw := strings.TrimSpace(r.Header.Get("X-TownCrier-Sample-Rate")); srRaw != "" {
		if parsed, err := strconv.Atoi(srRaw); err == nil && parsed > 0 {
			sampleRate = parsed
		}
	}

	var spokenLangs []string
	if langRaw := strings.TrimSpace(r.Header.Get("X-TownCrier-Spoken-Langs")); langRaw != "" {
		for part := range strings.SplitSeq(langRaw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				spokenLangs = append(spokenLangs, p)
			}
		}
	}

	rawAudio, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSTTUploadBytes))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed reading audio payload"})
		return
	}
	if len(rawAudio) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "empty audio payload"})
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.Header.Get("X-TownCrier-Audio-Format")))
	var samples []float32
	switch format {
	case "", "pcm16le", "pcm16":
		samples, err = DecodePCM16LE(rawAudio)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	case "pcm32f", "f32le":
		if len(rawAudio)%4 != 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid f32le audio length"})
			return
		}
		n := len(rawAudio) / 4
		samples = make([]float32, n)
		for i := range n {
			bits := uint32(rawAudio[i*4]) | uint32(rawAudio[i*4+1])<<8 | uint32(rawAudio[i*4+2])<<16 | uint32(rawAudio[i*4+3])<<24
			samples[i] = math.Float32frombits(bits)
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported audio format: " + format})
		return
	}

	prompt := decodeAndSanitizeSTTPrompt(r)

	releaseHigh := s.gate.AcquireHigh()
	defer releaseHigh()

	var res STTTranscribeResponse
	if prompt != "" {
		if pb, ok := s.stt.(PromptSTTBackend); ok {
			res, err = pb.TranscribeWithPrompt(r.Context(), family, samples, sampleRate, spokenLangs, prompt)
		} else {
			res, err = s.stt.Transcribe(r.Context(), family, samples, sampleRate, spokenLangs)
		}
	} else {
		res, err = s.stt.Transcribe(r.Context(), family, samples, sampleRate, spokenLangs)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

const maxRemoteSTTPromptBytes = 400

func decodeAndSanitizeSTTPrompt(r *http.Request) string {
	var raw string
	if b64 := strings.TrimSpace(r.Header.Get("X-TownCrier-STT-Prompt-B64")); b64 != "" {
		if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
			raw = string(decoded)
		}
	}
	if raw == "" {
		raw = r.Header.Get("X-TownCrier-STT-Prompt")
	}
	if raw == "" {
		return ""
	}
	var cleaned strings.Builder
	cleaned.Grow(len(raw))
	for _, r := range raw {
		if r == utf8.RuneError {
			continue
		}
		if unicode.IsControl(r) {
			if r == '\n' || r == '\r' || r == '\t' {
				cleaned.WriteByte(' ')
			}
			continue
		}
		cleaned.WriteRune(r)
	}
	collapsed := strings.Join(strings.Fields(cleaned.String()), " ")
	if len(collapsed) <= maxRemoteSTTPromptBytes {
		return collapsed
	}
	cut := 0
	lastSpace := -1
	for i, r := range collapsed {
		end := i + utf8.RuneLen(r)
		if end > maxRemoteSTTPromptBytes {
			break
		}
		cut = end
		if unicode.IsSpace(r) {
			lastSpace = i
		}
	}
	if lastSpace > 0 && lastSpace >= cut/2 {
		return strings.TrimSpace(collapsed[:lastSpace])
	}
	return strings.TrimSpace(collapsed[:cut])
}

func (s *Server) handleTranslate(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	s.touchClient(r.Header.Get("X-TownCrier-Client-ID"))

	if s.translate == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "Translation subsystem not enabled on this worker"})
		return
	}

	var req TranslateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request json"})
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "text is required"})
		return
	}
	model := s.effectiveTranslateModel()
	req.Model = model

	if !s.isModelReady(ModelKindTranslate, model) {
		if s.autoInstallMissing {
			s.enqueueModel(ModelKindTranslate, model)
		}
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusServiceUnavailable, s.Info())
		return
	}

	releaseHigh := s.gate.AcquireHigh()
	defer releaseHigh()

	res, err := s.translate.Translate(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLLMChat(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	s.touchClient(r.Header.Get("X-TownCrier-Client-ID"))

	if s.llm == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "LLM chat subsystem not enabled on this worker"})
		return
	}

	var req LLMChatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request json"})
		return
	}
	if len(req.Messages) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "messages are required"})
		return
	}
	req.NumCtx = 0

	// Only enforce ready-state tracking when Translate supplies the LLM backend
	// for the worker's default translate model; if not ready yet, auto-enqueue and return 503.
	if model := s.effectiveTranslateModel(); s.llmOwnedByTranslate && !s.isModelReady(ModelKindTranslate, model) {
		if s.autoInstallMissing {
			s.enqueueModel(ModelKindTranslate, model)
		}
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusServiceUnavailable, s.Info())
		return
	}

	if !s.dedicatedLLM {
		// Always schedule /v1/llm/chat behind the low-priority GPU gate so background
		// or third-party plugin calls cannot preempt live TTS, STT, or translation.
		release, err := s.gate.AcquireLow(r.Context())
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		defer release()
	}

	res, err := s.llm.Chat(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) isModelReady(kind, id string) bool {
	if s.isModelReadyCached(kind, id) {
		return true
	}
	if kind == ModelKindTTS {
		if _, ok := s.tts.(DynamicTTSAllowlist); ok {
			s.syncDynamicTTSModels()
			return s.isModelReadyCached(kind, id)
		}
	}
	return false
}

func (s *Server) isModelReadyCached(kind, id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st, ok := s.models[ModelKey(kind, id)]
	if ok && st.Status == ModelStatusReady {
		return true
	}
	// Kokoro and KokoroIntl share the same underlying directory & engine weights.
	if kind == ModelKindTTS && strings.EqualFold(id, "kokoro_intl") {
		if kSt, kOk := s.models[ModelKey(ModelKindTTS, "kokoro")]; kOk && kSt.Status == ModelStatusReady {
			return true
		}
	}
	if kind == ModelKindTTS && strings.EqualFold(id, "kokoro") {
		if iSt, iOk := s.models[ModelKey(ModelKindTTS, "kokoro_intl")]; iOk && iSt.Status == ModelStatusReady {
			return true
		}
	}
	return false
}

func normalizeBlendEntries(rawBlends []config.CustomVoiceBlend) []config.CustomVoiceBlend {
	out := make([]config.CustomVoiceBlend, 0, len(rawBlends))
	seen := make(map[string]struct{}, len(rawBlends))
	for _, raw := range rawBlends {
		norm := config.NormalizeCustomVoiceBlends([]config.CustomVoiceBlend{raw})
		if len(norm) == 0 {
			continue
		}
		entry := norm[0]
		cid := BlendContentID(entry)
		entry.ID = cid
		if _, dup := seen[cid]; dup {
			continue
		}
		seen[cid] = struct{}{}
		out = append(out, entry)
	}
	return out
}

func (s *Server) blendRefCountLocked(cid string) int {
	count := 0
	for _, set := range s.clientBlends {
		if _, ok := set[cid]; ok {
			count++
		}
	}
	return count
}

func (s *Server) evictExpiredBlendsLocked(now time.Time) int {
	evicted := 0
	for cid, tb := range s.blendsByID {
		if s.blendRefCountLocked(cid) == 0 && now.Sub(tb.LastReferencedAt) >= s.blendIdleDuration {
			delete(s.blendsByID, cid)
			evicted++
		}
	}
	return evicted
}

func (s *Server) evictOldestUnreferencedBlendLocked() bool {
	var (
		victimID   string
		victimTime time.Time
		found      bool
	)
	for cid, tb := range s.blendsByID {
		if s.blendRefCountLocked(cid) != 0 {
			continue
		}
		if !found || tb.LastReferencedAt.Before(victimTime) || (tb.LastReferencedAt.Equal(victimTime) && cid < victimID) {
			victimID = cid
			victimTime = tb.LastReferencedAt
			found = true
		}
	}
	if !found {
		return false
	}
	delete(s.blendsByID, victimID)
	return true
}

func (s *Server) rebuildRequestedBlendsLocked() bool {
	blends := make([]config.CustomVoiceBlend, 0, len(s.blendsByID))
	for _, tb := range s.blendsByID {
		blends = append(blends, tb.Blend)
	}
	slices.SortFunc(blends, func(a, b config.CustomVoiceBlend) int {
		return strings.Compare(a.ID, b.ID)
	})
	if slices.Equal(s.requested.CustomBlends, blends) {
		return false
	}
	s.requested.CustomBlends = blends
	return true
}

func (s *Server) snapshotPersistedLocked() persistedRequests {
	ts := make(map[string]int64, len(s.blendsByID))
	for cid, tb := range s.blendsByID {
		if !tb.LastReferencedAt.IsZero() {
			ts[cid] = tb.LastReferencedAt.UnixNano()
		}
	}
	return persistedRequests{
		EnsureModelsRequest: cloneEnsureRequest(s.requested),
		BlendLastReferenced: ts,
	}
}

func (s *Server) syncClientBlends(clientID string, rawBlends []config.CustomVoiceBlend) (bool, error) {
	entries := normalizeBlendEntries(rawBlends)

	now := s.now()
	s.mu.Lock()
	if len(entries) > s.maxCustomBlends {
		maxCap := s.maxCustomBlends
		s.mu.Unlock()
		return false, fmt.Errorf("%w (maximum %d)", ErrBlendLimitReached, maxCap)
	}

	s.pruneClientsLocked(now)
	evicted := s.evictExpiredBlendsLocked(now)
	changed := evicted > 0

	// Snapshot current state so we can roll back cleanly if capacity is exceeded by active references.
	var prevClientSet map[string]struct{}
	var hadClientSet bool
	if clientID != "" {
		if oldSet, ok := s.clientBlends[clientID]; ok {
			hadClientSet = true
			prevClientSet = maps.Clone(oldSet)
		}
	}
	prevBlends := maps.Clone(s.blendsByID)

	newClientSet := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		newClientSet[e.ID] = struct{}{}
	}
	if clientID != "" {
		if len(newClientSet) > 0 {
			s.clientBlends[clientID] = newClientSet
		} else {
			delete(s.clientBlends, clientID)
		}
	}

	for _, entry := range entries {
		cid := entry.ID
		if existing, ok := s.blendsByID[cid]; ok {
			if existing.Blend != entry {
				changed = true
			}
			s.blendsByID[cid] = trackedBlend{Blend: entry, LastReferencedAt: now}
			continue
		}
		for len(s.blendsByID) >= s.maxCustomBlends {
			if !s.evictOldestUnreferencedBlendLocked() {
				// Restore snapshot on limit error so existing blends/refs stay intact.
				s.blendsByID = prevBlends
				if clientID != "" {
					if hadClientSet {
						s.clientBlends[clientID] = prevClientSet
					} else {
						delete(s.clientBlends, clientID)
					}
				}
				maxCap := s.maxCustomBlends
				s.mu.Unlock()
				return false, fmt.Errorf("%w (maximum %d)", ErrBlendLimitReached, maxCap)
			}
		}
		s.blendsByID[cid] = trackedBlend{Blend: entry, LastReferencedAt: now}
		changed = true
	}

	if s.rebuildRequestedBlendsLocked() {
		changed = true
	}
	path := s.requestedModelsPath
	snap := s.snapshotPersistedLocked()
	s.mu.Unlock()

	if changed && path != "" {
		_ = saveRequestedModelsFile(path, snap)
	}
	return changed, nil
}

func (s *Server) registerInlineBlend(b config.CustomVoiceBlend) (string, bool, error) {
	norm := config.NormalizeCustomVoiceBlends([]config.CustomVoiceBlend{b})
	if len(norm) == 0 {
		return "", false, errors.New("invalid custom voice blend")
	}
	entry := norm[0]
	cid := BlendContentID(entry)
	entry.ID = cid

	now := s.now()
	s.mu.Lock()
	s.pruneClientsLocked(now)
	evicted := s.evictExpiredBlendsLocked(now)
	changed := evicted > 0

	if existing, ok := s.blendsByID[cid]; ok {
		if existing.Blend != entry {
			changed = true
		}
		s.blendsByID[cid] = trackedBlend{Blend: entry, LastReferencedAt: now}
	} else {
		for len(s.blendsByID) >= s.maxCustomBlends {
			if !s.evictOldestUnreferencedBlendLocked() {
				maxCap := s.maxCustomBlends
				s.mu.Unlock()
				return "", false, fmt.Errorf("%w (maximum %d)", ErrBlendLimitReached, maxCap)
			}
		}
		s.blendsByID[cid] = trackedBlend{Blend: entry, LastReferencedAt: now}
		changed = true
	}

	if s.rebuildRequestedBlendsLocked() {
		changed = true
	}
	path := s.requestedModelsPath
	snap := s.snapshotPersistedLocked()
	s.mu.Unlock()

	if changed && path != "" {
		_ = saveRequestedModelsFile(path, snap)
	}
	return cid, changed, nil
}

func (s *Server) touchBlendReference(voiceID string) {
	id := strings.TrimSpace(voiceID)
	if id == "" {
		return
	}
	now := s.now()
	s.mu.Lock()
	if tb, ok := s.blendsByID[id]; ok {
		tb.LastReferencedAt = now
		s.blendsByID[id] = tb
	}
	s.mu.Unlock()
}

// EvictIdleBlends removes all unreferenced custom blends whose idle duration has reached BlendIdleDuration.
func (s *Server) EvictIdleBlends() int {
	now := s.now()
	s.mu.Lock()
	s.pruneClientsLocked(now)
	evicted := s.evictExpiredBlendsLocked(now)
	if evicted == 0 {
		s.mu.Unlock()
		return 0
	}
	s.rebuildRequestedBlendsLocked()
	path := s.requestedModelsPath
	snap := s.snapshotPersistedLocked()
	s.mu.Unlock()

	if path != "" {
		_ = saveRequestedModelsFile(path, snap)
	}
	if s.tts != nil {
		_ = s.tts.SyncBlends(s.allCustomBlends())
	}
	return evicted
}

func (s *Server) allCustomBlends() []config.CustomVoiceBlend {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]config.CustomVoiceBlend, 0, len(s.blendsByID))
	for _, tb := range s.blendsByID {
		out = append(out, tb.Blend)
	}
	slices.SortFunc(out, func(a, b config.CustomVoiceBlend) int {
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (s *Server) enqueueEnsureModels(req EnsureModelsRequest) {
	var jobs []modelInstallJob

	for _, b := range req.CustomBlends {
		if fam := normalizeAllowedTTSFamily(b.Family); fam != "" && s.isTTSModelAllowed(fam) {
			jobs = append(jobs, modelInstallJob{kind: ModelKindTTS, id: fam})
		}
	}

	if s.tts != nil {
		for _, fam := range req.TTSModels {
			norm := normalizeAllowedTTSFamily(fam)
			if norm == "" || !s.isTTSModelAllowed(norm) {
				continue
			}
			jobs = append(jobs, modelInstallJob{kind: ModelKindTTS, id: norm})
		}
	}
	if s.stt != nil && (req.EnsureSTT || len(req.STTModels) > 0) {
		jobs = append(jobs, modelInstallJob{kind: ModelKindSTT, id: s.effectiveSTTModel()})
	}
	if s.translate != nil && (req.EnsureTranslate || len(req.TranslateModels) > 0) {
		jobs = append(jobs, modelInstallJob{kind: ModelKindTranslate, id: s.effectiveTranslateModel()})
	}

	s.recordPersistedRequests(jobs)

	for _, j := range jobs {
		s.enqueueModel(j.kind, j.id)
	}
}

func (s *Server) recordPersistedRequests(jobs []modelInstallJob) {
	if len(jobs) == 0 {
		return
	}
	s.mu.Lock()
	changed := false
	for _, j := range jobs {
		switch j.kind {
		case ModelKindTTS:
			if !slices.Contains(s.requested.TTSModels, j.id) {
				s.requested.TTSModels = append(s.requested.TTSModels, j.id)
				changed = true
			}
		case ModelKindSTT:
			if !s.requested.EnsureSTT || len(s.requested.STTModels) > 0 {
				s.requested.EnsureSTT = true
				s.requested.STTModels = nil
				changed = true
			}
		case ModelKindTranslate:
			if !s.requested.EnsureTranslate || len(s.requested.TranslateModels) > 0 {
				s.requested.EnsureTranslate = true
				s.requested.TranslateModels = nil
				changed = true
			}
		}
	}
	if s.rebuildRequestedBlendsLocked() {
		changed = true
	}
	path := s.requestedModelsPath
	snap := s.snapshotPersistedLocked()
	s.mu.Unlock()

	if changed && path != "" {
		_ = saveRequestedModelsFile(path, snap)
	}
}

func (s *Server) enqueueModel(kind, id string) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	id = strings.TrimSpace(id)
	if kind == "" || id == "" {
		return
	}
	if kind == ModelKindTTS {
		id = normalizeAllowedTTSFamily(id)
		if id == "" || !s.isTTSModelAllowed(id) {
			return
		}
	}
	key := ModelKey(kind, id)

	s.mu.Lock()
	if s.queuedKeys[key] {
		s.mu.Unlock()
		return
	}
	existing, ok := s.models[key]
	if ok && existing.Status == ModelStatusReady && existing.Loaded {
		s.mu.Unlock()
		return
	}
	s.queuedKeys[key] = true
	if !ok {
		existing = ModelState{Kind: kind, ID: id, DisplayName: id}
	}
	existing.Status = ModelStatusQueued
	existing.Error = ""
	existing.ProgressPct = 0
	s.models[key] = existing
	s.mu.Unlock()

	select {
	case s.installCh <- modelInstallJob{kind: kind, id: id}:
	default:
		// If the queue is full (unlikely with cap 128), clear queued flag so future ensure retries.
		s.mu.Lock()
		delete(s.queuedKeys, key)
		s.mu.Unlock()
	}
}

func (s *Server) installWorker(ctx context.Context) {
	defer s.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-s.installCh:
			s.runInstallJob(ctx, job)
		}
	}
}

func (s *Server) runInstallJob(ctx context.Context, job modelInstallJob) {
	key := ModelKey(job.kind, job.id)
	defer func() {
		s.mu.Lock()
		delete(s.queuedKeys, key)
		s.mu.Unlock()
	}()

	s.updateModelProgress(job.kind, job.id, ModelStatusDownloading, 0, "")

	onProg := func(pct int, msg string) {
		status := ModelStatusDownloading
		if pct >= 100 || strings.Contains(strings.ToLower(msg), "load") {
			status = ModelStatusLoading
		}
		s.updateModelProgress(job.kind, job.id, status, pct, "")
	}

	var (
		resState ModelState
		err      error
	)
	switch job.kind {
	case ModelKindTTS:
		if s.tts != nil {
			resState, err = s.tts.EnsureModel(ctx, job.id, onProg)
			if err == nil {
				_ = s.tts.SyncBlends(s.allCustomBlends())
			}
		}
	case ModelKindSTT:
		if s.stt != nil {
			resState, err = s.stt.EnsureModel(ctx, job.id, onProg)
		}
	case ModelKindTranslate:
		if s.translate != nil {
			resState, err = s.translate.EnsureModel(ctx, job.id, onProg)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		st := s.models[key]
		st.Kind = job.kind
		st.ID = job.id
		st.Status = ModelStatusError
		st.Error = err.Error()
		s.models[key] = st
		return
	}
	resState.Kind = job.kind
	if resState.ID == "" {
		resState.ID = job.id
	}
	if resState.Status == "" {
		resState.Status = ModelStatusReady
	}
	resState.ProgressPct = 100
	resState.Error = ""
	s.models[key] = resState
}

func (s *Server) updateModelProgress(kind, id, status string, pct int, errMsg string) {
	key := ModelKey(kind, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.models[key]
	st.Kind = kind
	if st.ID == "" {
		st.ID = id
	}
	if st.DisplayName == "" {
		st.DisplayName = id
	}
	st.Status = status
	if pct >= 0 {
		if pct > 100 {
			pct = 100
		}
		st.ProgressPct = pct
	}
	if errMsg != "" {
		st.Error = errMsg
	}
	s.models[key] = st
}

func (s *Server) updateLoop(ctx context.Context) {
	defer s.wg.Done()
	// Check periodically (min of update check interval, blend idle window, and 5m) so both evictions and 1h updates run promptly.
	tickDur := max(min(s.updateCheckInterval, s.blendIdleDuration, 5*time.Minute), time.Second)
	ticker := time.NewTicker(tickDur)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.RunScheduledUpdateTick(ctx)
		}
	}
}

// RunScheduledUpdateTick evicts expired unreferenced blends, performs a read-only update check when
// updateCheckInterval has elapsed, and applies pending updates ONLY if ActiveClients() == 0 and idle >= UpdateIdleDuration.
func (s *Server) RunScheduledUpdateTick(ctx context.Context) {
	s.EvictIdleBlends()

	now := s.now()
	s.mu.RLock()
	needCheck := s.lastCheckedAt.IsZero() || now.Sub(s.lastCheckedAt) >= s.updateCheckInterval
	s.mu.RUnlock()

	if needCheck {
		_ = s.CheckUpdatesNow(ctx)
	}

	if !s.ShouldApplyIdleUpdates() {
		return
	}
	_ = s.ApplyUpdatesNow(ctx)
}

// ShouldApplyIdleUpdates reports whether zero active clients are connected AND idle time has reached UpdateIdleDuration.
func (s *Server) ShouldApplyIdleUpdates() bool {
	now := s.now()
	s.mu.Lock()
	s.pruneClientsLocked(now)
	active := len(s.clients)
	idle := now.Sub(s.lastActivityAt)
	updating := s.updating
	hasPending := false
	for _, m := range s.models {
		if m.UpdateAvailable {
			hasPending = true
			break
		}
	}
	s.mu.Unlock()

	if updating || !hasPending || active > 0 {
		return false
	}
	return idle >= s.updateIdleDuration
}

// CheckUpdatesNow queries configured backends for available upstream model updates and refreshes ModelState flags.
func (s *Server) CheckUpdatesNow(ctx context.Context) error {
	var firstErr error
	checkOne := func(kind string, fn func(context.Context) ([]ModelUpdateInfo, error)) {
		if fn == nil {
			return
		}
		updates, err := fn(ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return
		}
		_, allowedSet := s.effectiveAllowedTTSModels()
		s.mu.Lock()
		for _, u := range updates {
			filtered, allowed := s.filterModelForServerWithTTSAllowed(kind, ModelState{
				Kind:        kind,
				ID:          u.ID,
				DisplayName: u.DisplayName,
				Status:      ModelStatusReady,
			}, allowedSet)
			if !allowed {
				continue
			}
			key := ModelKey(kind, filtered.ID)
			st, ok := s.models[key]
			if !ok {
				st = filtered
			}
			if filtered.DisplayName != "" && st.DisplayName == "" {
				st.DisplayName = filtered.DisplayName
			}
			st.UpdateAvailable = u.UpdateAvailable
			st.UpdateReason = u.Reason
			s.models[key] = st
		}
		s.mu.Unlock()
	}

	if s.tts != nil {
		checkOne(ModelKindTTS, s.tts.CheckUpdates)
	}
	if s.stt != nil {
		checkOne(ModelKindSTT, s.stt.CheckUpdates)
	}
	if s.translate != nil {
		checkOne(ModelKindTranslate, s.translate.CheckUpdates)
	}

	s.mu.Lock()
	s.lastCheckedAt = s.now()
	s.mu.Unlock()
	return firstErr
}

var errUpdateInProgress = errors.New("model update is already in progress")

// ApplyUpdatesNow downloads and reloads any models marked UpdateAvailable=true.
func (s *Server) ApplyUpdatesNow(ctx context.Context) error {
	s.mu.Lock()
	if s.updating {
		s.mu.Unlock()
		return errUpdateInProgress
	}
	var ttsIDs, sttIDs, trIDs []string
	for _, m := range s.models {
		if !m.UpdateAvailable {
			continue
		}
		switch m.Kind {
		case ModelKindTTS:
			ttsIDs = append(ttsIDs, m.ID)
		case ModelKindSTT:
			sttIDs = append(sttIDs, m.ID)
		case ModelKindTranslate:
			trIDs = append(trIDs, m.ID)
		}
	}
	if len(ttsIDs) == 0 && len(sttIDs) == 0 && len(trIDs) == 0 {
		s.mu.Unlock()
		return nil
	}
	s.updating = true
	for _, id := range ttsIDs {
		s.markUpdatingLocked(ModelKindTTS, id)
	}
	for _, id := range sttIDs {
		s.markUpdatingLocked(ModelKindSTT, id)
	}
	for _, id := range trIDs {
		s.markUpdatingLocked(ModelKindTranslate, id)
	}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.updating = false
		s.mu.Unlock()
	}()

	var firstErr error
	if len(ttsIDs) > 0 && s.tts != nil {
		if err := s.tts.ApplyUpdates(ctx, ttsIDs, func(pct int, msg string) {
			for _, id := range ttsIDs {
				s.updateModelProgress(ModelKindTTS, id, ModelStatusUpdating, pct, "")
			}
		}); err != nil {
			firstErr = err
		} else if err := s.tts.SyncBlends(s.allCustomBlends()); err != nil && firstErr == nil {
			firstErr = err
		}
		s.refreshBackendModels(ModelKindTTS, s.tts.InspectModels())
	}
	if len(sttIDs) > 0 && s.stt != nil {
		if err := s.stt.ApplyUpdates(ctx, sttIDs, func(pct int, msg string) {
			for _, id := range sttIDs {
				s.updateModelProgress(ModelKindSTT, id, ModelStatusUpdating, pct, "")
			}
		}); err != nil && firstErr == nil {
			firstErr = err
		}
		s.refreshBackendModels(ModelKindSTT, s.stt.InspectModels())
	}
	if len(trIDs) > 0 && s.translate != nil {
		if err := s.translate.ApplyUpdates(ctx, trIDs, func(pct int, msg string) {
			for _, id := range trIDs {
				s.updateModelProgress(ModelKindTranslate, id, ModelStatusUpdating, pct, "")
			}
		}); err != nil && firstErr == nil {
			firstErr = err
		}
		s.refreshBackendModels(ModelKindTranslate, s.translate.InspectModels())
	}

	return firstErr
}

func (s *Server) markUpdatingLocked(kind, id string) {
	key := ModelKey(kind, id)
	st := s.models[key]
	st.Kind = kind
	st.ID = id
	st.Status = ModelStatusUpdating
	st.ProgressPct = 0
	s.models[key] = st
}

func (s *Server) refreshBackendModels(kind string, items []ModelState) {
	_, allowedSet := s.effectiveAllowedTTSModels()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range items {
		if filtered, ok := s.filterModelForServerWithTTSAllowed(kind, m, allowedSet); ok {
			s.models[ModelKey(kind, filtered.ID)] = filtered
		}
	}
}

func (s *Server) loadPersistedRequestedModels() {
	if s.requestedModelsPath == "" {
		return
	}
	data, err := os.ReadFile(s.requestedModelsPath)
	if err != nil {
		return
	}
	var persisted persistedRequests
	if err := json.Unmarshal(data, &persisted); err != nil {
		return
	}
	now := s.now()
	entries := normalizeBlendEntries(persisted.CustomBlends)
	loaded := make([]trackedBlend, 0, len(entries))
	for _, entry := range entries {
		lastRef := now
		if ns := persisted.BlendLastReferenced[entry.ID]; ns > 0 {
			lastRef = time.Unix(0, ns)
		}
		loaded = append(loaded, trackedBlend{Blend: entry, LastReferencedAt: lastRef})
	}
	// Keep the most recently referenced blends up to maxCustomBlends.
	if len(loaded) > s.maxCustomBlends {
		slices.SortFunc(loaded, func(a, b trackedBlend) int {
			if a.LastReferencedAt.Equal(b.LastReferencedAt) {
				return strings.Compare(a.Blend.ID, b.Blend.ID)
			}
			if a.LastReferencedAt.After(b.LastReferencedAt) {
				return -1
			}
			return 1
		})
		loaded = loaded[:s.maxCustomBlends]
	}

	_, allowedSet := s.effectiveAllowedTTSModels()
	s.mu.Lock()
	s.requested = persisted.EnsureModelsRequest
	if len(allowedSet) > 0 && len(s.requested.TTSModels) > 0 {
		filtered := s.requested.TTSModels[:0]
		for _, fam := range s.requested.TTSModels {
			norm := normalizeAllowedTTSFamily(fam)
			if norm != "" && allowedSet[norm] {
				filtered = append(filtered, norm)
			}
		}
		s.requested.TTSModels = filtered
	}
	if len(s.requested.STTModels) > 0 {
		s.requested.EnsureSTT = true
		s.requested.STTModels = nil
	}
	if len(s.requested.TranslateModels) > 0 {
		s.requested.EnsureTranslate = true
		s.requested.TranslateModels = nil
	}
	for _, tb := range loaded {
		s.blendsByID[tb.Blend.ID] = tb
	}
	s.rebuildRequestedBlendsLocked()
	blends := make([]config.CustomVoiceBlend, 0, len(s.blendsByID))
	for _, tb := range s.blendsByID {
		blends = append(blends, tb.Blend)
	}
	s.mu.Unlock()
	if s.tts != nil && len(blends) > 0 {
		_ = s.tts.SyncBlends(blends)
	}
}

func saveRequestedModelsFile(path string, req persistedRequests) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// InferTTSFamilyFromVoice maps a voice or blend ID (e.g. "af_heart", "supertonic:f1",
// "supertonic_blend:h_abc") to its canonical TTS model family ID.
func InferTTSFamilyFromVoice(voiceID string) string {
	s := strings.ToLower(strings.TrimSpace(voiceID))
	if openIdx := strings.LastIndexByte(s, '('); openIdx != -1 && strings.HasSuffix(s, ")") {
		extracted := strings.TrimSpace(s[openIdx+1 : len(s)-1])
		if extracted != "" {
			s = extracted
		}
	}
	if colonIdx := strings.IndexByte(s, ':'); colonIdx > 0 {
		prefix := s[:colonIdx]
		switch prefix {
		case "kokoro", "kokoro_intl", "kokoro_blend":
			return "kokoro"
		case "supertonic", "supertonic_blend":
			return "supertonic"
		case "kitten", "kitten_mini":
			return "kitten_mini"
		case "kitten_nano", "piper":
			return prefix
		}
	}
	return "kokoro"
}
