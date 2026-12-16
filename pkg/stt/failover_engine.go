package stt

import (
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

const (
	ModeRemote        = "remote"
	ModeLocalFallback = "local_fallback"
	ModeOffline       = "offline"

	defaultSTTFallbackUnloadGrace = 60 * time.Second
)

// FailoverConfig configures an STT FailoverEngine wrapping a RemoteEngine and an optional lazy local fallback.
type FailoverConfig struct {
	Remote              *RemoteEngine
	FallbackToLocal     bool
	LocalReadyCheck     func() bool
	LocalFactory        func() (Engine, error)
	FallbackUnloadGrace time.Duration
	OnModeChange        func(mode, detail string)
}

// FailoverEngine routes Whisper transcription to RemoteEngine while the server is reachable
// (waiting for server model downloads/updates) and lazily falls back to installed local Whisper
// models ONLY when the remote server is offline.
type FailoverEngine struct {
	remote        *RemoteEngine
	localReady    func() bool
	localFactory  func() (Engine, error)
	unloadGrace   time.Duration
	onModeChange  func(mode, detail string)
	fallbackAllow atomic.Bool

	unsubStatus func()

	mu          sync.Mutex
	closed      bool
	activeMode  string
	idleTimeout time.Duration
	localEng    Engine
	unloadTmr   *time.Timer
}

// NewFailoverEngine creates an STT FailoverEngine wrapping cfg.Remote.
func NewFailoverEngine(cfg FailoverConfig) (*FailoverEngine, error) {
	if cfg.Remote == nil {
		return nil, errors.New("remote STT engine is required")
	}
	grace := cfg.FallbackUnloadGrace
	if grace <= 0 {
		grace = defaultSTTFallbackUnloadGrace
	}

	initialMode := ModeRemote
	if !cfg.Remote.Client().Connected() {
		initialMode = ModeOffline
	}

	f := &FailoverEngine{
		remote:       cfg.Remote,
		localReady:   cfg.LocalReadyCheck,
		localFactory: cfg.LocalFactory,
		unloadGrace:  grace,
		onModeChange: cfg.OnModeChange,
		activeMode:   initialMode,
	}
	f.fallbackAllow.Store(cfg.FallbackToLocal)
	f.unsubStatus = cfg.Remote.Client().SubscribeStatus(func(connected bool, info remote.InfoResponse, lastErr string) {
		f.handleClientStatus(connected, info, lastErr)
	})
	return f, nil
}

// SetFallbackToLocal updates whether local fallback is permitted when the remote server is offline.
func (f *FailoverEngine) SetFallbackToLocal(enabled bool) {
	f.fallbackAllow.Store(enabled)
}

// ActiveMode returns ModeRemote, ModeLocalFallback, or ModeOffline.
func (f *FailoverEngine) ActiveMode() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.activeMode
}

// ModelFamily returns the configured Whisper model family.
func (f *FailoverEngine) ModelFamily() string {
	return f.remote.ModelFamily()
}

// Provider returns a concise UI status string describing the active STT engine.
func (f *FailoverEngine) Provider() string {
	switch f.ActiveMode() {
	case ModeLocalFallback:
		f.mu.Lock()
		eng := f.localEng
		f.mu.Unlock()
		if eng != nil {
			return "Local Fallback (" + eng.Provider() + ")"
		}
		return "Local Fallback"
	default:
		return f.remote.Provider()
	}
}

// SetIdleTimeout configures the idle unload timeout applied to any lazily instantiated local fallback engine.
func (f *FailoverEngine) SetIdleTimeout(d time.Duration) {
	f.mu.Lock()
	f.idleTimeout = d
	eng := f.localEng
	f.mu.Unlock()
	if eng != nil {
		eng.SetIdleTimeout(d)
	}
}

func (f *FailoverEngine) setMode(mode, detail string) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	changed := f.activeMode != mode
	f.activeMode = mode
	cb := f.onModeChange
	f.mu.Unlock()
	if changed && cb != nil {
		cb(mode, detail)
	}
}

func (f *FailoverEngine) handleClientStatus(connected bool, info remote.InfoResponse, lastErr string) {
	if connected {
		f.mu.Lock()
		hasLocal := f.localEng != nil
		prevMode := f.activeMode
		if f.unloadTmr != nil {
			f.unloadTmr.Stop()
			f.unloadTmr = nil
		}
		if hasLocal {
			f.unloadTmr = time.AfterFunc(f.unloadGrace, f.unloadLocalFallback)
		}
		f.mu.Unlock()
		if prevMode != ModeRemote {
			f.setMode(ModeRemote, info.Message)
		}
		return
	}
	if f.ActiveMode() != ModeLocalFallback {
		f.setMode(ModeOffline, lastErr)
	}
}

func (f *FailoverEngine) unloadLocalFallback() {
	f.mu.Lock()
	if f.closed || f.localEng == nil || f.activeMode != ModeRemote {
		f.mu.Unlock()
		return
	}
	eng := f.localEng
	f.localEng = nil
	f.unloadTmr = nil
	f.mu.Unlock()

	log.Println("[STT-Failover] Remote server stable; unloading temporary local Whisper fallback")
	_ = eng.Close()
}

func (f *FailoverEngine) getOrInitLocalFallback() (Engine, error) {
	if !f.fallbackAllow.Load() {
		return nil, remote.ErrServerOffline
	}
	if f.localReady != nil && !f.localReady() {
		return nil, errors.New("remote STT server offline and no local Whisper model is installed")
	}
	if f.localFactory == nil {
		return nil, errors.New("remote STT server offline and local fallback factory is unavailable")
	}

	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil, ErrEngineClosed
	}
	if f.unloadTmr != nil {
		f.unloadTmr.Stop()
		f.unloadTmr = nil
	}
	if f.localEng != nil {
		eng := f.localEng
		f.mu.Unlock()
		return eng, nil
	}
	idle := f.idleTimeout
	f.mu.Unlock()

	eng, err := f.localFactory()
	if err != nil {
		return nil, err
	}
	if idle > 0 {
		eng.SetIdleTimeout(idle)
	}

	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		_ = eng.Close()
		return nil, ErrEngineClosed
	}
	if f.localEng != nil {
		existing := f.localEng
		f.mu.Unlock()
		_ = eng.Close()
		return existing, nil
	}
	f.localEng = eng
	f.mu.Unlock()

	f.setMode(ModeLocalFallback, "Remote server offline — using installed local Whisper model")
	return eng, nil
}

// Transcribe routes to RemoteEngine when online, falling back locally ONLY when the remote server is offline.
func (f *FailoverEngine) Transcribe(samples []float32, sampleRate int, spokenLangs []string) (Transcript, error) {
	return f.TranscribeWithOptions(samples, sampleRate, spokenLangs, TranscribeOptions{})
}

// TranscribeWithOptions routes to RemoteEngine with per-request prompt options when online,
// falling back to the local engine ONLY when the remote server is offline.
func (f *FailoverEngine) TranscribeWithOptions(samples []float32, sampleRate int, spokenLangs []string, opts TranscribeOptions) (Transcript, error) {
	if f.remote.Client().Connected() {
		tr, err := f.remote.TranscribeWithOptions(samples, sampleRate, spokenLangs, opts)
		if err == nil {
			f.setMode(ModeRemote, "")
			return tr, nil
		}
		if !errors.Is(err, remote.ErrServerOffline) {
			return Transcript{}, err
		}
	}

	local, lErr := f.getOrInitLocalFallback()
	if lErr != nil {
		return Transcript{}, lErr
	}
	f.setMode(ModeLocalFallback, "Remote server offline — using installed local Whisper model")
	return TranscribeWithOptions(local, samples, sampleRate, spokenLangs, opts)
}

// Close tears down timers, subscriptions, the remote wrapper, and any active local fallback engine.
func (f *FailoverEngine) Close() error {
	if f.unsubStatus != nil {
		f.unsubStatus()
	}

	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	f.closed = true
	if f.unloadTmr != nil {
		f.unloadTmr.Stop()
		f.unloadTmr = nil
	}
	local := f.localEng
	f.localEng = nil
	f.mu.Unlock()

	_ = f.remote.Close()
	if local != nil {
		return local.Close()
	}
	return nil
}
