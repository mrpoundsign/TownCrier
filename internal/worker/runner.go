package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

// StatusSnapshot holds a point-in-time summary of the running worker, remote server state, and Ollama status.
type StatusSnapshot struct {
	Running         bool                `json:"running"`
	ListenAddr      string              `json:"listen_addr"`
	LANURL          string              `json:"lan_url"`
	BoundAddresses  []BoundAddress      `json:"bound_addresses,omitempty"`
	DiscoveryActive bool                `json:"discovery_active"`
	LastError       string              `json:"last_error,omitempty"`
	Info            remote.InfoResponse `json:"info"`
	Ollama          OllamaStatus        `json:"ollama"`
}

// RunnerOption customizes a Runner (primarily for tests and logging integration).
type RunnerOption func(*Runner)

// WithBackends injects custom TTS, STT, and Translate backends instead of constructing real local engines.
func WithBackends(ttsBackend remote.TTSBackend, sttBackend remote.STTBackend, trBackend remote.TranslateBackend) RunnerOption {
	return func(r *Runner) {
		r.injectedTTS = ttsBackend
		r.injectedSTT = sttBackend
		r.injectedTr = trBackend
		r.hasInjectedBackends = true
	}
}

// WithGPUProbe overrides the GPU telemetry probe used by remote.Server.
func WithGPUProbe(probe remote.GPUProbe) RunnerOption {
	return func(r *Runner) {
		r.gpuProbe = probe
		r.hasInjectedGPUProbe = true
	}
}

// WithLogger sets the diagnostic log sink used by the runner and its backends.
func WithLogger(logf LogFunc) RunnerOption {
	return func(r *Runner) {
		if logf != nil {
			r.logf = logf
		}
	}
}

// Runner manages the full lifecycle of the TownCrier remote processing HTTP + UDP server.
type Runner struct {
	lifecycleMu sync.Mutex
	mu          sync.RWMutex

	cfg     Config
	version string
	logf    LogFunc

	injectedTTS         remote.TTSBackend
	injectedSTT         remote.STTBackend
	injectedTr          remote.TranslateBackend
	hasInjectedBackends bool
	gpuProbe            remote.GPUProbe
	hasInjectedGPUProbe bool

	ollamaMgr *OllamaManager

	running         bool
	listenAddr      string
	discoveryActive bool
	lastError       string

	srv      *remote.Server
	httpSrv  *http.Server
	cancelBg context.CancelFunc
	serveWG  sync.WaitGroup

	ttsBack      remote.TTSBackend
	sttBack      remote.STTBackend
	trBack       remote.TranslateBackend
	llmBack      *TranslateBackend
	ownsBackends bool
}

// NewRunner constructs a Runner for cfg and version.
func NewRunner(cfg Config, version string, opts ...RunnerOption) *Runner {
	r := &Runner{
		cfg:     cfg,
		version: strings.TrimSpace(version),
		logf:    defaultLogf,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	r.ollamaMgr = NewOllamaManager(r.logf)
	return r
}

func (r *Runner) setError(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.lastError = err.Error()
	} else {
		r.lastError = ""
	}
}

// Start starts the worker HTTP server, optional UDP discovery responder, and optional Ollama daemon.
func (r *Runner) Start(ctx context.Context) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	return r.startLocked(ctx)
}

func (r *Runner) startLocked(ctx context.Context) error {

	r.mu.RLock()
	alreadyRunning := r.running
	cfg := r.cfg
	r.mu.RUnlock()
	if alreadyRunning {
		return nil
	}

	if cfg.AutoStartOllama && !cfg.DisableTranslate {
		if loopURL := firstLoopbackOllamaURL(cfg.EffectiveOllamaURLs()); loopURL != "" {
			if oErr := r.ollamaMgr.EnsureStarted(ctx, loopURL); oErr != nil {
				r.logf("[Worker-Ollama] Auto-start skipped: %v", oErr)
			}
		}
	}

	var (
		ttsBack      remote.TTSBackend
		sttBack      remote.STTBackend
		trBack       remote.TranslateBackend
		llmBack      *TranslateBackend
		compTTS      *CompositeTTSBackend
		dedicatedLLM bool
		ownsBackends bool
	)
	if r.hasInjectedBackends {
		ttsBack = r.injectedTTS
		if !cfg.DisableSTT {
			sttBack = r.injectedSTT
		}
		if !cfg.DisableTranslate {
			trBack = r.injectedTr
		}
	} else {
		var promptCfg *translate.OllamaPromptConfig
		if !cfg.DisableTranslate {
			if p := strings.TrimSpace(cfg.TranslatePromptFile); p != "" {
				var pErr error
				promptCfg, pErr = translate.LoadOllamaPromptConfig(p)
				if pErr != nil {
					_ = r.ollamaMgr.Stop()
					r.setError(pErr)
					return fmt.Errorf("load translate prompt file %s: %w", p, pErr)
				}
			}
		}
		ttsBack = NewTTSBackend(cfg.ModelDir, cfg.Threads, cfg.EffectiveTTSUseGPU(), cfg.MaxClauseWords, cfg.IdleUnloadMin, r.logf, cfg.EffectiveTTSModels()...)
		if !cfg.DisableSTT {
			sttBack = NewSTTBackend(cfg.STTModelDir, cfg.Threads, cfg.UseGPU, cfg.WhisperURL)
		} else {
			r.logf("[Worker-STT] Disabled by configuration (--disable-stt)")
		}
		if !cfg.DisableTranslate {
			ollamaURLs := cfg.EffectiveOllamaURLs()
			tb := NewTranslateBackendPool(ollamaURLs, r.logf)
			tb.SetDefaultModel(cfg.TranslateModel)
			if promptCfg != nil {
				tb.SetPromptConfig(promptCfg)
				r.logf("[Worker-Translate] Loaded custom prompt config from %s", strings.TrimSpace(cfg.TranslatePromptFile))
			}
			trBack = tb
			if llmURLs := cfg.EffectiveLLMOllamaURLs(); len(llmURLs) > 0 {
				llmBack = NewTranslateBackendPool(llmURLs, r.logf)
				llmBack.SetDefaultModel(cfg.TranslateModel)
				dedicatedLLM = true
				r.logf("[Worker-LLM] Dedicated Ollama pool enabled (%d instance(s)): %s", len(llmURLs), strings.Join(llmURLs, ", "))
			}
		} else {
			r.logf("[Worker-Translate] Disabled by configuration (--disable-translate)")
		}
		ownsBackends = true
	}

	probe := r.gpuProbe
	if !r.hasInjectedGPUProbe {
		probe = NewNvidiaSMIProbe()
	}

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

	listenAddr := strings.TrimSpace(cfg.Listen)
	if listenAddr == "" {
		listenAddr = FormatListenAddr(remote.DefaultPort)
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		if ownsBackends {
			if ttsBack != nil {
				_ = ttsBack.Close()
			}
			if sttBack != nil {
				_ = sttBack.Close()
			}
			if trBack != nil {
				_ = trBack.Close()
			}
			if llmBack != nil {
				_ = llmBack.Close()
			}
		}
		_ = r.ollamaMgr.Stop()
		r.setError(err)
		return err
	}

	actualListen := ln.Addr().String()
	httpPort := ParsePort(actualListen)
	if strings.TrimSpace(cfg.Token) == "" && !netguard.IsLoopbackAddr(actualListen) {
		r.logf("[Worker] WARNING: listening on non-loopback address %s without an auth token; configure a bearer token to protect LAN offload endpoints", actualListen)
	}
	if (len(cfg.EffectiveTTSPeerURLs()) > 0 || cfg.DiscoverTTSPeers) && !cfg.PeerOnly && ttsBack != nil {
		compTTS = NewCompositeTTSBackend(
			ttsBack,
			cfg.EffectiveTTSModels(),
			cfg.EffectiveTTSPeerURLs(),
			cfg.EffectiveTTSPeerToken(),
			cfg.DiscoverTTSPeers,
			cfg.DiscoveryPort,
			httpPort,
			r.logf,
		)
		compTTS.ownLocal = ownsBackends
		ttsBack = compTTS
	}
	reqPath := ""
	if strings.TrimSpace(cfg.ModelDir) != "" {
		reqPath = filepath.Join(cfg.ModelDir, "requested_models.json")
	}

	var llmIface remote.LLMBackend
	if llmBack != nil {
		llmIface = llmBack
	}

	srv := remote.NewServer(remote.ServerConfig{
		Version:             r.version,
		AuthToken:           cfg.Token,
		RequestedModelsPath: reqPath,
		UpdateCheckInterval: updateCheckInterval,
		UpdateIdleDuration:  updateIdleDuration,
		MaxCustomBlends:     maxCustomBlends,
		BlendIdleDuration:   blendIdleDuration,
		STTModel:            stt.NormalizeModelFamily(cfg.STTModel),
		TranslateModel:      cfg.TranslateModel,
		TTSModels:           cfg.EffectiveTTSModels(),
		PreloadAllowedTTS:   !r.hasInjectedBackends && len(cfg.EffectiveTTSModels()) > 0,
		TTS:                 ttsBack,
		STT:                 sttBack,
		Translate:           trBack,
		LLM:                 llmIface,
		DedicatedLLM:        dedicatedLLM,
		GPUProbe:            probe,
	})

	bgCtx, cancelBg := context.WithCancel(context.Background())
	srv.Start(bgCtx)

	discoveryActive := false
	if cfg.DiscoveryPort > 0 {
		if cfg.PeerOnly {
			if dErr := remote.StartPeerDiscoveryResponder(bgCtx, cfg.DiscoveryPort, func() remote.DiscoveryBeacon {
				b := srv.Beacon(cfg.Name, httpPort)
				b.Role = "peer"
				return b
			}); dErr != nil {
				r.logf("[Worker] Warning: UDP peer discovery failed on :%d: %v", cfg.DiscoveryPort, dErr)
			} else {
				discoveryActive = true
				r.logf("[Worker] UDP peer-only discovery listening on :%d (invisible to clients; name=%q)", cfg.DiscoveryPort, cfg.Name)
			}
		} else {
			if dErr := remote.StartDiscoveryResponder(bgCtx, cfg.DiscoveryPort, func() remote.DiscoveryBeacon {
				b := srv.Beacon(cfg.Name, httpPort)
				b.Role = "primary"
				return b
			}); dErr != nil {
				r.logf("[Worker] Warning: UDP discovery failed on :%d: %v", cfg.DiscoveryPort, dErr)
			} else {
				discoveryActive = true
				r.logf("[Worker] UDP LAN discovery listening on :%d (name=%q)", cfg.DiscoveryPort, cfg.Name)
			}
		}
	}

	httpSrv := &http.Server{
		Addr:              actualListen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	r.mu.Lock()
	r.running = true
	r.listenAddr = actualListen
	r.discoveryActive = discoveryActive
	r.lastError = ""
	r.srv = srv
	r.httpSrv = httpSrv
	r.cancelBg = cancelBg
	r.ttsBack = ttsBack
	r.sttBack = sttBack
	r.trBack = trBack
	r.llmBack = llmBack
	r.ownsBackends = ownsBackends
	r.mu.Unlock()

	r.logf("[Worker] Listening on %s (LAN: %s, update-idle=%s, blend-idle=%s, max-blends=%d)",
		actualListen, PrimaryLANURL(httpPort), updateIdleDuration, blendIdleDuration, maxCustomBlends)

	r.serveWG.Go(func() {
		if sErr := httpSrv.Serve(ln); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			r.logf("[Worker] HTTP server error: %v", sErr)
			r.setError(sErr)
			r.mu.Lock()
			r.running = false
			r.mu.Unlock()
		}
	})

	return nil
}

// Stop idempotently shuts down the HTTP server, UDP responder, backends, and any managed Ollama daemon.
func (r *Runner) Stop() error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	return r.stopLocked()
}

func (r *Runner) stopLocked() error {
	r.mu.Lock()
	if !r.running && r.srv == nil && r.httpSrv == nil {
		r.mu.Unlock()
		return nil
	}
	httpSrv := r.httpSrv
	srv := r.srv
	cancelBg := r.cancelBg
	ttsBack := r.ttsBack
	sttBack := r.sttBack
	trBack := r.trBack
	llmBack := r.llmBack
	owns := r.ownsBackends

	r.running = false
	r.discoveryActive = false
	r.httpSrv = nil
	r.srv = nil
	r.cancelBg = nil
	r.ttsBack = nil
	r.sttBack = nil
	r.trBack = nil
	r.llmBack = nil
	r.ownsBackends = false
	r.mu.Unlock()

	if cancelBg != nil {
		cancelBg()
	}
	if httpSrv != nil {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = httpSrv.Shutdown(shutCtx)
		shutCancel()
	}
	r.serveWG.Wait()

	if srv != nil {
		srv.Stop()
	}
	if owns {
		if ttsBack != nil {
			_ = ttsBack.Close()
		}
		if sttBack != nil {
			_ = sttBack.Close()
		}
		if trBack != nil {
			_ = trBack.Close()
		}
		if llmBack != nil {
			_ = llmBack.Close()
		}
	} else if comp, ok := ttsBack.(*CompositeTTSBackend); ok && comp != nil {
		// Still close peer HTTP clients and peer discovery loop even when local mock is injected.
		_ = comp.Close()
	}
	if r.ollamaMgr != nil {
		_ = r.ollamaMgr.Stop()
	}
	r.logf("[Worker] Stopped.")
	return nil
}

// Restart stops the worker if running, updates Config, and starts the worker again.
func (r *Runner) Restart(ctx context.Context, newCfg Config) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()

	if err := r.stopLocked(); err != nil {
		return err
	}
	r.mu.Lock()
	r.cfg = newCfg
	r.mu.Unlock()

	return r.startLocked(ctx)
}

// SetConfig updates the stored Config when the server is stopped (without starting it).
func (r *Runner) SetConfig(cfg Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg
}

// Config returns a copy of the worker Config.
func (r *Runner) Config() Config {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cfg
}

// Running reports whether the HTTP server is currently running.
func (r *Runner) Running() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.running
}

// ListenAddr returns the active bound TCP address (or configured address when stopped).
func (r *Runner) ListenAddr() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.listenAddr != "" {
		return r.listenAddr
	}
	return r.cfg.Listen
}

// LastError returns the most recent startup or runtime error message, if any.
func (r *Runner) LastError() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lastError
}

// CheckUpdatesNow triggers an immediate upstream model update check on the active remote.Server.
func (r *Runner) CheckUpdatesNow(ctx context.Context) error {
	r.mu.RLock()
	srv := r.srv
	r.mu.RUnlock()
	if srv == nil {
		return errors.New("worker is stopped")
	}
	return srv.CheckUpdatesNow(ctx)
}

// ApplyUpdatesNow triggers an immediate update installation on the active remote.Server.
func (r *Runner) ApplyUpdatesNow(ctx context.Context) error {
	r.mu.RLock()
	srv := r.srv
	r.mu.RUnlock()
	if srv == nil {
		return errors.New("worker is stopped")
	}
	return srv.ApplyUpdatesNow(ctx)
}

// WarmOllama ensures Ollama is reachable (starting managed Ollama if AutoStartOllama is true),
// checks whether model is installed, and warms it into VRAM when present.
func (r *Runner) WarmOllama(ctx context.Context, model string) (string, error) {
	r.mu.RLock()
	cfg := r.cfg
	tr := r.trBack
	r.mu.RUnlock()

	if cfg.AutoStartOllama && r.ollamaMgr != nil {
		if loopURL := firstLoopbackOllamaURL(cfg.EffectiveOllamaURLs()); loopURL != "" {
			if err := r.ollamaMgr.EnsureStarted(ctx, loopURL); err != nil {
				r.logf("[Worker-Ollama] Auto-start note: %v", err)
			}
		}
	}

	allURLs := allConfiguredOllamaURLs(cfg)
	st := CheckOllamaPool(ctx, allURLs)
	if !st.Reachable {
		if st.Error != "" {
			return "", errors.New("ollama unreachable: " + st.Error)
		}
		return "", errors.New("ollama unreachable")
	}

	target := strings.TrimSpace(model)
	if target == "" {
		target = strings.TrimSpace(cfg.TranslateModel)
	}
	if target == "" {
		target = translate.DefaultOllamaModel
	}
	matched := findInstalledOllamaModel(st.Models, target)
	if matched == "" {
		return fmt.Sprintf("Connected (%d model(s)) — %s not pulled yet (auto-pulls on client connect)", len(st.Models), target), nil
	}

	var warmErr error
	if tb, ok := tr.(*TranslateBackend); ok && tb != nil {
		warmErr = tb.WarmModel(ctx, matched)
	} else {
		warmErr = NewTranslateBackendPool(cfg.EffectiveOllamaURLs(), r.logf).WarmModel(ctx, matched)
	}
	if warmErr != nil {
		return "", warmErr
	}
	return "Connected — warmed " + matched, nil
}

func firstLoopbackOllamaURL(urls []string) string {
	for _, u := range urls {
		if IsLoopbackURL(u) {
			return u
		}
	}
	return ""
}

func allConfiguredOllamaURLs(cfg Config) []string {
	combined := append([]string(nil), cfg.EffectiveOllamaURLs()...)
	combined = append(combined, cfg.EffectiveLLMOllamaURLs()...)
	return ParseOllamaURLList(combined...)
}

func findInstalledOllamaModel(models []string, target string) string {
	for _, m := range models {
		if strings.EqualFold(m, target) {
			return m
		}
		if !strings.Contains(target, ":") && strings.EqualFold(m, target+":latest") {
			return m
		}
	}
	return ""
}

// Snapshot collects the current worker state, remote server telemetry, and live Ollama status.
func (r *Runner) Snapshot() StatusSnapshot {
	r.mu.RLock()
	running := r.running
	listenAddr := r.listenAddr
	if listenAddr == "" {
		listenAddr = r.cfg.Listen
	}
	discoveryActive := r.discoveryActive
	lastErr := r.lastError
	cfg := r.cfg
	srv := r.srv
	ollamaMgr := r.ollamaMgr
	r.mu.RUnlock()

	port := ParsePort(listenAddr)
	bound := LocalBoundAddresses(port)
	primaryURL := PrimaryLANURL(port)
	if len(bound) > 0 {
		primaryURL = bound[0].URL
	}
	snap := StatusSnapshot{
		Running:         running,
		ListenAddr:      listenAddr,
		LANURL:          primaryURL,
		BoundAddresses:  bound,
		DiscoveryActive: discoveryActive,
		LastError:       lastErr,
	}
	if srv != nil {
		snap.Info = srv.Info()
	} else {
		snap.Info = remote.InfoResponse{
			State:   remote.StateOffline,
			Message: "Stopped",
			Version: r.version,
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	snap.Ollama = CheckOllamaPool(ctx, allConfiguredOllamaURLs(cfg))
	cancel()
	if ollamaMgr != nil {
		snap.Ollama.ManagedRunning = ollamaMgr.Running()
	}
	return snap
}
