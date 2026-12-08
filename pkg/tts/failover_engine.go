package tts

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

const (
	ModeRemote        = "remote"
	ModeLocalFallback = "local_fallback"
	ModeOffline       = "offline"

	defaultTTSFallbackUnloadGrace = 60 * time.Second
)

// FailoverConfig configures a FailoverEngine wrapping a RemoteEngine, an optional PrimaryLocal
// engine for non-offloaded local models (hybrid mode), and an optional lazy local fallback.
type FailoverConfig struct {
	Remote              *RemoteEngine
	RemoteFamilies      []string // optional explicit list of remote-offloaded families; empty means all families go remote
	PrimaryLocal        Engine   // optional always-local engine for families not in RemoteFamilies
	FallbackToLocal     bool
	LocalReadyCheck     func() bool
	LocalFactory        func() (Engine, error)
	FallbackUnloadGrace time.Duration
	OnModeChange        func(mode, detail string)
}

// FailoverEngine routes TTS synthesis to a RemoteEngine while the remote server is reachable
// (waiting transparently while requested models download/load/update on the server), keeps any
// non-offloaded CPU families on PrimaryLocal (hybrid mode), and lazily falls back to
// already-installed local models ONLY when the remote server is offline.
type FailoverEngine struct {
	remote        *RemoteEngine
	primaryLocal  Engine
	localReady    func() bool
	localFactory  func() (Engine, error)
	unloadGrace   time.Duration
	onModeChange  func(mode, detail string)
	fallbackAllow atomic.Bool

	unsubStatus func()

	mu             sync.Mutex
	closed         bool
	remoteFamilies map[string]bool
	activeMode     string
	localEng       Engine
	unloadTmr      *time.Timer
}

// NewFailoverEngine creates a FailoverEngine around cfg.Remote.
func NewFailoverEngine(cfg FailoverConfig) (*FailoverEngine, error) {
	if cfg.Remote == nil {
		return nil, errors.New("remote engine is required for FailoverEngine")
	}
	grace := cfg.FallbackUnloadGrace
	if grace <= 0 {
		grace = defaultTTSFallbackUnloadGrace
	}

	initialMode := ModeRemote
	if !cfg.Remote.Client().Connected() {
		initialMode = ModeOffline
	}

	f := &FailoverEngine{
		remote:         cfg.Remote,
		primaryLocal:   cfg.PrimaryLocal,
		localReady:     cfg.LocalReadyCheck,
		localFactory:   cfg.LocalFactory,
		unloadGrace:    grace,
		onModeChange:   cfg.OnModeChange,
		remoteFamilies: makeRemoteFamilySet(cfg.RemoteFamilies),
		activeMode:     initialMode,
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

// FallbackToLocal reports whether local fallback is permitted.
func (f *FailoverEngine) FallbackToLocal() bool {
	return f.fallbackAllow.Load()
}

// ActiveMode returns ModeRemote, ModeLocalFallback, or ModeOffline.
func (f *FailoverEngine) ActiveMode() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.activeMode
}

// RemoteEngine returns the underlying RemoteEngine.
func (f *FailoverEngine) RemoteEngine() *RemoteEngine {
	return f.remote
}

// SetRemoteFamilies updates the set of canonical TTS model families routed to RemoteEngine.
// Passing nil or an empty slice routes all families remotely unless PrimaryLocal handles specific ones.
func (f *FailoverEngine) SetRemoteFamilies(families []string) {
	next := makeRemoteFamilySet(families)
	f.mu.Lock()
	f.remoteFamilies = next
	f.mu.Unlock()
}

func makeRemoteFamilySet(families []string) map[string]bool {
	norm := normalizeDesiredTTSModels(families)
	if len(norm) == 0 {
		return nil
	}
	out := make(map[string]bool, len(norm))
	for _, fam := range norm {
		out[fam] = true
	}
	return out
}

func (f *FailoverEngine) isRemoteFamily(fam string) bool {
	norm := strings.ToLower(strings.TrimSpace(fam))
	if norm == ModelKokoroIntl {
		norm = ModelKokoro
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.remoteFamilies) == 0 {
		return true
	}
	return f.remoteFamilies[norm]
}

func (f *FailoverEngine) voiceFamilyForRouting(voiceID string) string {
	if IsCustomBlendVoiceID(voiceID) {
		if b, ok := CustomVoiceBlendByID(voiceID); ok {
			if fam := CanonicalBlendFamily(b.Family); fam != "" {
				return fam
			}
		}
	}
	fam := VoiceFamily(voiceID)
	if fam == ModelKokoroIntl {
		return ModelKokoro
	}
	return fam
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

	log.Println("[TTS-Failover] Remote server stable; unloading temporary local fallback engine")
	_ = eng.Close()
	ReclaimOSMemory()
}

func (f *FailoverEngine) getOrInitLocalFallback() (Engine, error) {
	if !f.fallbackAllow.Load() {
		return nil, remote.ErrServerOffline
	}
	if f.localReady != nil && !f.localReady() {
		return nil, errors.New("remote server offline and no local TTS models are installed")
	}
	if f.localFactory == nil {
		return nil, errors.New("remote server offline and local fallback factory is unavailable")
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
	f.mu.Unlock()

	eng, err := f.localFactory()
	if err != nil {
		return nil, err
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

	f.setMode(ModeLocalFallback, "Remote server offline — using installed local TTS models")
	return eng, nil
}

// Provider returns a UI-friendly description of the active engine state.
func (f *FailoverEngine) Provider() string {
	var remoteDesc string
	switch f.ActiveMode() {
	case ModeLocalFallback:
		f.mu.Lock()
		eng := f.localEng
		f.mu.Unlock()
		if p, ok := eng.(interface{ Provider() string }); ok {
			remoteDesc = "Local Fallback (" + p.Provider() + ")"
		} else {
			remoteDesc = "Local Fallback"
		}
	default:
		remoteDesc = f.remote.Provider()
	}

	if f.primaryLocal != nil {
		localProv := "Local"
		if p, ok := f.primaryLocal.(interface{ Provider() string }); ok && strings.TrimSpace(p.Provider()) != "" {
			localProv = p.Provider()
		}
		return fmt.Sprintf("Hybrid (%s | Local: %s)", remoteDesc, localProv)
	}
	return remoteDesc
}

// Voices merges voices from PrimaryLocal (if present), RemoteEngine, and registered custom blends.
func (f *FailoverEngine) Voices() []string {
	if f.primaryLocal == nil {
		return f.remote.Voices()
	}
	seen := make(map[string]struct{})
	var out []string
	addAll := func(items []string) {
		for _, v := range items {
			if v == "" {
				continue
			}
			if _, dup := seen[v]; dup {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	addAll(f.primaryLocal.Voices())
	addAll(f.remote.Voices())
	for _, b := range CustomVoiceBlends() {
		addAll([]string{b.ID})
	}
	return out
}

// NumSpeakers returns the combined speaker count across remote and primary local engines.
func (f *FailoverEngine) NumSpeakers() int {
	n := f.remote.NumSpeakers()
	if f.primaryLocal != nil {
		n += f.primaryLocal.NumSpeakers()
	}
	return n
}

// SyncCustomBlends updates the global blend registry, pushes only remote-offloaded blends to
// RemoteEngine, and forwards all blends to PrimaryLocal and any live local fallback engine.
func (f *FailoverEngine) SyncCustomBlends(blends []config.CustomVoiceBlend) error {
	SetCustomVoiceBlends(blends)

	var remoteBlends []config.CustomVoiceBlend
	f.mu.Lock()
	hasExplicit := len(f.remoteFamilies) > 0
	if !hasExplicit {
		remoteBlends = blends
	} else {
		for _, b := range blends {
			fam := CanonicalBlendFamily(b.Family)
			if fam == "" {
				fam = strings.ToLower(strings.TrimSpace(b.Family))
			}
			if f.remoteFamilies[fam] {
				remoteBlends = append(remoteBlends, b)
			}
		}
	}
	local := f.localEng
	f.mu.Unlock()

	err := f.remote.PushCustomBlends(remoteBlends)
	if syncer, ok := f.primaryLocal.(interface{ SyncCustomBlends([]config.CustomVoiceBlend) error }); ok {
		if pErr := syncer.SyncCustomBlends(blends); pErr != nil && err == nil {
			err = pErr
		}
	}
	if syncer, ok := local.(interface{ SyncCustomBlends([]config.CustomVoiceBlend) error }); ok {
		if lErr := syncer.SyncCustomBlends(blends); lErr != nil && err == nil {
			err = lErr
		}
	}
	return err
}

// SynthesizeBlendPreview routes live Voice Blender previews by model family: non-offloaded
// families run directly on PrimaryLocal, while offloaded families run on RemoteEngine (with
// offline-only fallback when permitted).
func (f *FailoverEngine) SynthesizeBlendPreview(draft config.CustomVoiceBlend, text string, speed float32) ([]float32, int, error) {
	fam := CanonicalBlendFamily(draft.Family)
	if fam == "" {
		fam = ModelKokoro
	}
	if !f.isRemoteFamily(fam) {
		if f.primaryLocal == nil {
			return nil, 0, fmt.Errorf("local TTS model %q is not loaded", fam)
		}
		if previewer, ok := f.primaryLocal.(interface {
			SynthesizeBlendPreview(config.CustomVoiceBlend, string, float32) ([]float32, int, error)
		}); ok {
			return previewer.SynthesizeBlendPreview(draft, text, speed)
		}
		return f.primaryLocal.Synthesize(text, draft.VoiceA, speed)
	}

	if f.remote.Client().Connected() {
		samples, sr, err := f.remote.SynthesizeBlendPreview(draft, text, speed)
		if err == nil {
			f.setMode(ModeRemote, "")
			return samples, sr, nil
		}
		if !errors.Is(err, remote.ErrServerOffline) {
			return nil, 0, err
		}
		f.setMode(ModeLocalFallback, "Remote offline — falling back to local voices")
	}

	eng, err := f.getOrInitLocalFallback()
	if err != nil {
		return nil, 0, err
	}
	f.setMode(ModeLocalFallback, "Remote server offline — using installed local TTS models")
	if previewer, ok := eng.(interface {
		SynthesizeBlendPreview(config.CustomVoiceBlend, string, float32) ([]float32, int, error)
	}); ok {
		return previewer.SynthesizeBlendPreview(draft, text, speed)
	}
	return eng.Synthesize(text, draft.VoiceA, speed)
}

// Synthesize routes non-offloaded families directly to PrimaryLocal, and offloaded families
// to RemoteEngine when online (waiting for server model downloads/updates) with offline-only
// local fallback.
func (f *FailoverEngine) Synthesize(text string, voiceID string, speed float32) ([]float32, int, error) {
	fam := f.voiceFamilyForRouting(voiceID)
	if !f.isRemoteFamily(fam) {
		if f.primaryLocal == nil {
			return nil, 0, fmt.Errorf("local TTS model %q is not loaded", fam)
		}
		return f.primaryLocal.Synthesize(text, voiceID, speed)
	}

	if f.remote.Client().Connected() {
		samples, sr, err := f.remote.Synthesize(text, voiceID, speed)
		if err == nil {
			f.setMode(ModeRemote, "")
			return samples, sr, nil
		}
		if !errors.Is(err, remote.ErrServerOffline) {
			return nil, 0, err
		}
	}

	local, lErr := f.getOrInitLocalFallback()
	if lErr != nil {
		return nil, 0, lErr
	}
	f.setMode(ModeLocalFallback, "Remote server offline — using installed local TTS models")
	return local.Synthesize(text, voiceID, speed)
}

// SynthesizeStream routes non-offloaded families directly to PrimaryLocal, and offloaded
// families to RemoteEngine when online with offline-only fallback.
func (f *FailoverEngine) SynthesizeStream(text string, voiceID string, speed float32, onChunk StreamCallback) error {
	fam := f.voiceFamilyForRouting(voiceID)
	if !f.isRemoteFamily(fam) {
		if f.primaryLocal == nil {
			return fmt.Errorf("local TTS model %q is not loaded", fam)
		}
		if se, ok := f.primaryLocal.(StreamingEngine); ok {
			return se.SynthesizeStream(text, voiceID, speed, onChunk)
		}
		samples, sr, err := f.primaryLocal.Synthesize(text, voiceID, speed)
		if err != nil {
			return err
		}
		if onChunk != nil {
			onChunk(samples, sr)
		}
		return nil
	}

	if f.remote.Client().Connected() {
		emittedAny := false
		err := f.remote.SynthesizeStream(text, voiceID, speed, func(samples []float32, sampleRate int) bool {
			emittedAny = true
			if onChunk != nil {
				return onChunk(samples, sampleRate)
			}
			return true
		})
		if err == nil {
			f.setMode(ModeRemote, "")
			return nil
		}
		if !errors.Is(err, remote.ErrServerOffline) || emittedAny {
			return err
		}
	}

	local, lErr := f.getOrInitLocalFallback()
	if lErr != nil {
		return lErr
	}
	f.setMode(ModeLocalFallback, "Remote server offline — using installed local TTS models")
	if se, ok := local.(StreamingEngine); ok {
		return se.SynthesizeStream(text, voiceID, speed, onChunk)
	}
	samples, sr, sErr := local.Synthesize(text, voiceID, speed)
	if sErr != nil {
		return sErr
	}
	if onChunk != nil {
		onChunk(samples, sr)
	}
	return nil
}

// Close tears down timers, status subscriptions, the remote wrapper, PrimaryLocal, and any active fallback engine.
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
	primary := f.primaryLocal
	f.primaryLocal = nil
	f.mu.Unlock()

	err := f.remote.Close()
	if primary != nil {
		if pErr := primary.Close(); pErr != nil && err == nil {
			err = pErr
		}
	}
	if local != nil {
		if lErr := local.Close(); lErr != nil && err == nil {
			err = lErr
		}
	}
	if primary != nil || local != nil {
		ReclaimOSMemory()
	}
	return err
}
