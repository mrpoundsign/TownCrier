package tts

import (
	"context"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

type stubTTSBackend struct {
	mu           sync.Mutex
	ready        bool
	lastVoiceID  string
	synthSamples []float32
	synthCount   int
	syncedBlends []config.CustomVoiceBlend
}

func (s *stubTTSBackend) Synthesize(text, voiceID string, _ float32) ([]float32, int, error) {
	s.mu.Lock()
	s.lastVoiceID = voiceID
	s.synthCount++
	out := append([]float32(nil), s.synthSamples...)
	s.mu.Unlock()
	return out, 24000, nil
}
func (s *stubTTSBackend) SynthesizeStream(text, voiceID string, speed float32, onChunk func([]float32, int) bool) error {
	samples, sr, err := s.Synthesize(text, voiceID, speed)
	if err != nil {
		return err
	}
	onChunk(samples, sr)
	return nil
}
func (s *stubTTSBackend) EnsureModel(_ context.Context, family string, _ remote.ProgressCallback) (remote.ModelState, error) {
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()
	return remote.ModelState{Kind: remote.ModelKindTTS, ID: family, Status: remote.ModelStatusReady, Loaded: true, Provider: "CUDA"}, nil
}
func (s *stubTTSBackend) InspectModels() []remote.ModelState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready {
		return nil
	}
	return []remote.ModelState{{Kind: remote.ModelKindTTS, ID: ModelKokoro, Status: remote.ModelStatusReady, Loaded: true, Provider: "CUDA"}}
}
func (s *stubTTSBackend) SyncBlends(blends []config.CustomVoiceBlend) error {
	s.mu.Lock()
	s.syncedBlends = slices.Clone(blends)
	s.mu.Unlock()
	return nil
}
func (s *stubTTSBackend) CheckUpdates(context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (s *stubTTSBackend) ApplyUpdates(context.Context, []string, remote.ProgressCallback) error {
	return nil
}
func (s *stubTTSBackend) Voices() []string         { return []string{"af_bella"} }
func (s *stubTTSBackend) NumSpeakers() int         { return 54 }
func (s *stubTTSBackend) LoadedFamilies() []string { return []string{ModelKokoro} }
func (s *stubTTSBackend) Provider() string         { return "CUDA" }
func (s *stubTTSBackend) Close() error             { return nil }

type stubLocalEngine struct {
	closed       atomic.Bool
	synthSamples []float32
	synthCount   atomic.Int32
	syncedBlends []config.CustomVoiceBlend
	mu           sync.Mutex
}

func (l *stubLocalEngine) Synthesize(_ string, _ string, _ float32) ([]float32, int, error) {
	l.synthCount.Add(1)
	if len(l.synthSamples) > 0 {
		return append([]float32(nil), l.synthSamples...), 22050, nil
	}
	return []float32{0.99}, 22050, nil
}
func (l *stubLocalEngine) Voices() []string { return []string{"af_bella"} }
func (l *stubLocalEngine) NumSpeakers() int { return 11 }
func (l *stubLocalEngine) SyncCustomBlends(blends []config.CustomVoiceBlend) error {
	l.mu.Lock()
	l.syncedBlends = slices.Clone(blends)
	l.mu.Unlock()
	return nil
}
func (l *stubLocalEngine) Close() error {
	l.closed.Store(true)
	return nil
}

func TestCollectRequiredTTSModelsCoversMappings(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.EnabledModels = []string{ModelSupertonic}
	cfg.GlobalChatRules.DefaultVoice = "af_bella"
	cfg.Platforms["twitch"] = config.PlatformConfig{
		Overrides: config.PlatformOverrides{
			DefaultVoice: "kitten_mini:expr-voice-2-f",
		},
		Notifications: map[string]config.NotificationEventConfig{
			"sub": {Enabled: true, Voice: "piper:0"},
		},
	}
	cfg.Viewers["vip_user"] = config.ViewerConfig{
		Voice: "kokoro_intl:jf_alpha",
	}
	cfg.TTS.CustomBlends = []config.CustomVoiceBlend{
		{ID: "kokoro_blend:host", Family: "kokoro", VoiceA: "af_bella", VoiceB: "am_adam", WeightB: 0.5},
	}

	got := CollectRequiredTTSModels(cfg)
	want := map[string]bool{
		ModelSupertonic: true,
		ModelKokoro:     true,
		ModelPiper:      true,
		ModelKittenMini: true,
	}
	for fam := range want {
		found := slices.Contains(got, fam)
		if !found {
			t.Fatalf("CollectRequiredTTSModels missing %q; got %v", fam, got)
		}
	}
}

func TestFailoverEngineWaitsWhileDownloadingAndFallsBackOnlyOffline(t *testing.T) {
	SetCustomVoiceBlends([]config.CustomVoiceBlend{
		{ID: "kokoro_blend:warm", Name: "Warm", Family: "kokoro", VoiceA: "af_bella", VoiceB: "am_adam", WeightB: 0.4},
	})
	t.Cleanup(func() { SetCustomVoiceBlends(nil) })

	back := &stubTTSBackend{ready: false, synthSamples: []float32{0.42, 0.43}}
	srv := remote.NewServer(remote.ServerConfig{TTS: back})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	remEng, err := NewRemoteEngine(cli, []string{ModelKokoro})
	if err != nil {
		t.Fatalf("NewRemoteEngine: %v", err)
	}

	var localCreated atomic.Int32
	localStub := &stubLocalEngine{}
	failover, err := NewFailoverEngine(FailoverConfig{
		Remote:              remEng,
		FallbackToLocal:     true,
		LocalReadyCheck:     func() bool { return true },
		FallbackUnloadGrace: 50 * time.Millisecond,
		LocalFactory: func() (Engine, error) {
			localCreated.Add(1)
			return localStub, nil
		},
	})
	if err != nil {
		t.Fatalf("NewFailoverEngine: %v", err)
	}
	defer func() { _ = failover.Close() }()

	// 1. Server is ONLINE but kokoro is not ready yet -> must auto-install & wait on server (NO local fallback!).
	samples, sr, err := failover.Synthesize("hello chat", "kokoro_blend:warm", 1.0)
	if err != nil {
		t.Fatalf("Synthesize online wait: %v", err)
	}
	if sr != 24000 || len(samples) != 2 || samples[0] != 0.42 {
		t.Fatalf("expected remote samples, got sr=%d samples=%v", sr, samples)
	}
	if localCreated.Load() != 0 {
		t.Fatalf("expected NO local fallback while server was online/downloading, got %d", localCreated.Load())
	}
	back.mu.Lock()
	gotVoice := back.lastVoiceID
	back.mu.Unlock()
	if gotVoice == "kokoro_blend:warm" || gotVoice == "" {
		t.Fatalf("expected content-hashed blend ID sent to server, got %q", gotVoice)
	}

	// 2. Server goes OFFLINE -> must lazily fall back to local engine.
	ts.Close()
	cli.MarkOffline(remote.ErrServerOffline)

	var streamed []float32
	if err := failover.SynthesizeStream("offline fallback", "af_bella", 1.0, func(s []float32, rate int) bool {
		streamed = append(streamed, s...)
		return true
	}); err != nil {
		t.Fatalf("SynthesizeStream offline fallback: %v", err)
	}
	if len(streamed) != 1 || streamed[0] != 0.99 || localCreated.Load() != 1 {
		t.Fatalf("expected local fallback audio, got streamed=%v localCreated=%d", streamed, localCreated.Load())
	}
	if failover.ActiveMode() != ModeLocalFallback {
		t.Fatalf("expected ModeLocalFallback, got %q", failover.ActiveMode())
	}

	// 3. Bring a new server online at the same client? Simulate reconnect via status update -> local unloads after grace.
	srv2 := remote.NewServer(remote.ServerConfig{TTS: &stubTTSBackend{ready: true, synthSamples: []float32{0.5}}})
	srv2.Start(t.Context())
	defer srv2.Stop()
	cli.UpdateInfoFromResponse(srv2.Info())

	deadline := time.Now().Add(2 * time.Second)
	for !localStub.closed.Load() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if !localStub.closed.Load() {
		t.Fatal("expected temporary local fallback engine to unload after remote recovery")
	}
}

func TestHybridFailoverRoutingAndBlendSync(t *testing.T) {
	t.Cleanup(func() { SetCustomVoiceBlends(nil) })

	back := &stubTTSBackend{ready: true, synthSamples: []float32{0.42}}
	srv := remote.NewServer(remote.ServerConfig{TTS: back})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	remEng, err := NewRemoteEngine(cli, []string{ModelKokoro})
	if err != nil {
		t.Fatalf("NewRemoteEngine: %v", err)
	}

	primaryLocal := &stubLocalEngine{synthSamples: []float32{0.11}}
	fallbackStub := &stubLocalEngine{synthSamples: []float32{0.88}}

	fe, err := NewFailoverEngine(FailoverConfig{
		Remote:          remEng,
		RemoteFamilies:  []string{ModelKokoro},
		PrimaryLocal:    primaryLocal,
		FallbackToLocal: true,
		LocalReadyCheck: func() bool { return true },
		LocalFactory:    func() (Engine, error) { return fallbackStub, nil },
	})
	if err != nil {
		t.Fatalf("NewFailoverEngine: %v", err)
	}
	defer func() { _ = fe.Close() }()

	// 1. CPU model (supertonic) routes directly to PrimaryLocal without calling Remote.
	sLocal, _, err := fe.Synthesize("fast cpu line", "supertonic:f1", 1.0)
	if err != nil {
		t.Fatalf("Synthesize local supertonic: %v", err)
	}
	if len(sLocal) != 1 || sLocal[0] != 0.11 || primaryLocal.synthCount.Load() != 1 {
		t.Fatalf("expected PrimaryLocal synthesis, got %v count=%d", sLocal, primaryLocal.synthCount.Load())
	}
	back.mu.Lock()
	rc := back.synthCount
	back.mu.Unlock()
	if rc != 0 {
		t.Fatalf("expected 0 remote calls for local supertonic voice, got %d", rc)
	}

	// 2. GPU model (kokoro) routes to RemoteEngine when online.
	sRem, _, err := fe.Synthesize("gpu line", "af_bella", 1.0)
	if err != nil {
		t.Fatalf("Synthesize remote kokoro: %v", err)
	}
	if len(sRem) != 1 || sRem[0] != 0.42 {
		t.Fatalf("expected Remote synthesis 0.42, got %v", sRem)
	}

	// 3. SyncCustomBlends pushes ONLY Kokoro blends to Remote while keeping BOTH in PrimaryLocal and global registry.
	blends := []config.CustomVoiceBlend{
		{ID: "kokoro_blend:k_mix", Name: "K Mix", Family: ModelKokoro, VoiceA: "af_bella", VoiceB: "am_adam", WeightB: 0.5},
		{ID: "supertonic_blend:s_mix", Name: "S Mix", Family: ModelSupertonic, VoiceA: "supertonic:f1", VoiceB: "supertonic:m1", WeightB: 0.5},
	}
	if err := fe.SyncCustomBlends(blends); err != nil {
		t.Fatalf("SyncCustomBlends: %v", err)
	}
	if gotGlobal := CustomVoiceBlends(); len(gotGlobal) != 2 {
		t.Fatalf("expected both blends preserved in global registry, got %d", len(gotGlobal))
	}
	back.mu.Lock()
	remBlends := len(back.syncedBlends)
	remFam := ""
	if remBlends > 0 {
		remFam = back.syncedBlends[0].Family
	}
	back.mu.Unlock()
	if remBlends != 1 || remFam != ModelKokoro {
		t.Fatalf("expected ONLY 1 kokoro blend pushed to remote, got count=%d fam=%q", remBlends, remFam)
	}
	primaryLocal.mu.Lock()
	primCount := len(primaryLocal.syncedBlends)
	primaryLocal.mu.Unlock()
	if primCount != 2 {
		t.Fatalf("expected PrimaryLocal synced with 2 blends, got %d", primCount)
	}

	// 4. Server offline -> Kokoro falls back lazily while Supertonic still stays on PrimaryLocal.
	ts.Close()
	cli.MarkOffline(remote.ErrServerOffline)
	sFB, _, err := fe.Synthesize("offline kokoro", "af_bella", 1.0)
	if err != nil || len(sFB) != 1 || sFB[0] != 0.88 {
		t.Fatalf("expected fallback 0.88 when server offline, got %v err=%v", sFB, err)
	}
	sLocal2, _, err := fe.Synthesize("still primary local", "supertonic:f1", 1.0)
	if err != nil || len(sLocal2) != 1 || sLocal2[0] != 0.11 {
		t.Fatalf("expected PrimaryLocal still working offline, got %v err=%v", sLocal2, err)
	}
}

func TestRemoteEnginePushCustomBlendsPreservesEnsureSTT(t *testing.T) {
	back := &stubTTSBackend{ready: true}
	srv := remote.NewServer(remote.ServerConfig{TTS: back})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	_, err = cli.EnsureModels(t.Context(), remote.EnsureModelsRequest{
		TTSModels:       []string{ModelKokoro},
		EnsureSTT:       true,
		EnsureTranslate: true,
	})
	if err != nil {
		t.Fatalf("EnsureModels: %v", err)
	}

	remEng, err := NewRemoteEngine(cli, []string{ModelKokoro})
	if err != nil {
		t.Fatalf("NewRemoteEngine: %v", err)
	}

	if err := remEng.PushCustomBlends([]config.CustomVoiceBlend{
		{ID: "kokoro_blend:k_mix", Name: "K Mix", Family: ModelKokoro, VoiceA: "af_bella", VoiceB: "am_adam", WeightB: 0.5},
	}); err != nil {
		t.Fatalf("PushCustomBlends: %v", err)
	}

	desired := cli.DesiredModels()
	if !desired.EnsureSTT {
		t.Fatal("expected EnsureSTT=true preserved after PushCustomBlends")
	}
	if !desired.EnsureTranslate {
		t.Fatal("expected EnsureTranslate=true preserved after PushCustomBlends")
	}
}

func TestRemoteEngineVoicesIncludesKokoroIntlWhenMultilingual(t *testing.T) {
	cli, err := remote.NewClient("http://127.0.0.1:1", "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	remEng, err := NewRemoteEngine(cli, []string{ModelKokoro})
	if err != nil {
		t.Fatalf("NewRemoteEngine: %v", err)
	}

	// Before initial connect (NumSpeakers == 0), assume multilingual Kokoro catalog.
	if voices := remEng.Voices(); !slices.Contains(voices, "kokoro_intl:pm_alex") {
		t.Fatalf("expected kokoro_intl:pm_alex in RemoteEngine.Voices() before connect, got %d voices", len(voices))
	}

	// When server reports multilingual Kokoro (54 speakers), include kokoro_intl voices.
	cli.UpdateInfoFromResponse(remote.InfoResponse{
		State:       remote.StateReady,
		Voices:      []string{"af", "am_adam"},
		NumSpeakers: 54,
	})
	if voices := remEng.Voices(); !slices.Contains(voices, "kokoro_intl:pm_alex") {
		t.Fatalf("expected kokoro_intl:pm_alex when server NumSpeakers=54, got %v", voices)
	}

	// When server reports legacy v0.19 English-only Kokoro (11 speakers), omit kokoro_intl voices.
	cli.UpdateInfoFromResponse(remote.InfoResponse{
		State:       remote.StateReady,
		Voices:      []string{"af", "am_adam"},
		NumSpeakers: 11,
	})
	if voices := remEng.Voices(); slices.Contains(voices, "kokoro_intl:pm_alex") {
		t.Fatalf("did not expect kokoro_intl:pm_alex when server NumSpeakers=11, got %v", voices)
	}
}
