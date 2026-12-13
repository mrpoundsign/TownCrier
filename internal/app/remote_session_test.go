package app

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

type stubAppSTTBackend struct{}

func (s *stubAppSTTBackend) Transcribe(context.Context, string, []float32, int, []string) (remote.STTTranscribeResponse, error) {
	return remote.STTTranscribeResponse{Text: "test", DetectedLang: "en"}, nil
}
func (s *stubAppSTTBackend) EnsureModel(_ context.Context, family string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindSTT, ID: family, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (s *stubAppSTTBackend) InspectModels() []remote.ModelState {
	return []remote.ModelState{{Kind: remote.ModelKindSTT, ID: stt.ModelWhisperTurbo, Status: remote.ModelStatusReady, Loaded: true}}
}
func (s *stubAppSTTBackend) CheckUpdates(context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (s *stubAppSTTBackend) ApplyUpdates(context.Context, []string, remote.ProgressCallback) error {
	return nil
}
func (s *stubAppSTTBackend) Provider() string { return "CUDA" }
func (s *stubAppSTTBackend) Close() error     { return nil }

type mockSeg struct{}

func (m *mockSeg) FeedSamples([]float32) {}
func (m *mockSeg) Flush()                {}
func (m *mockSeg) Reset()                {}
func (m *mockSeg) IsSpeech() bool        { return false }
func (m *mockSeg) Close() error          { return nil }

func TestBuildEnsureRemoteModelsRequestAndTranslationChain(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Remote.Enabled = true
	cfg.Remote.EndpointURL = "http://192.168.86.50:8770"
	cfg.Remote.OffloadTTS = true
	cfg.Remote.OffloadSTT = true
	cfg.Remote.OffloadTranslate = true
	cfg.Remote.FallbackToLocal = true
	cfg.Remote.TranslateModel = "gemma3:4b"
	cfg.VoiceSubtitles.ModelFamily = stt.ModelWhisperSmall
	cfg.TTS.EnabledModels = []string{tts.ModelKokoro, tts.ModelSupertonic}
	cfg.Viewers["chatter1"] = config.ViewerConfig{Voice: "piper:0"}
	cfg.TTS.CustomBlends = []config.CustomVoiceBlend{
		{ID: "kokoro_blend:host", Name: "Host", Family: "kokoro", VoiceA: "af_bella", VoiceB: "am_adam", WeightB: 0.5},
		{ID: "supertonic_blend:cpu_mix", Name: "CPU Mix", Family: "supertonic", VoiceA: "supertonic:f1", VoiceB: "supertonic:m1", WeightB: 0.5},
	}

	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = s.Close() }()

	if err := s.SetRemoteAuthToken("my-secret-token"); err != nil {
		t.Fatalf("SetRemoteAuthToken: %v", err)
	}
	if got := s.RemoteAuthToken(); got != "my-secret-token" {
		t.Fatalf("RemoteAuthToken=%q want my-secret-token", got)
	}

	// 1. Default Remote.TTSModels=["kokoro"] only sends kokoro & kokoro_blend to remote worker (keeps CPU piper & supertonic local).
	req := s.BuildEnsureRemoteModelsRequest(cfg)
	if !req.EnsureSTT {
		t.Fatal("expected EnsureSTT=true when remote STT is enabled")
	}
	if len(req.STTModels) != 0 {
		t.Fatalf("expected client not to send client-chosen STTModels, got %v", req.STTModels)
	}
	if !req.EnsureTranslate {
		t.Fatal("expected EnsureTranslate=true when remote translation is enabled")
	}
	if len(req.TranslateModels) != 0 {
		t.Fatalf("expected client not to send client-chosen TranslateModels, got %v", req.TranslateModels)
	}
	if len(req.CustomBlends) != 1 || req.CustomBlends[0].ID != "kokoro_blend:host" {
		t.Fatalf("expected only kokoro blend offloaded by default, got %v", req.CustomBlends)
	}
	if len(req.TTSModels) != 1 || req.TTSModels[0] != tts.ModelKokoro {
		t.Fatalf("expected only kokoro offloaded by default, got %v", req.TTSModels)
	}

	// 2. Selecting kokoro + piper in Remote.TTSModels offloads both while keeping supertonic local.
	cfg.Remote.TTSModels = []string{tts.ModelKokoro, tts.ModelPiper}
	req2 := s.BuildEnsureRemoteModelsRequest(cfg)
	if len(req2.TTSModels) != 2 || req2.TTSModels[0] != tts.ModelKokoro || req2.TTSModels[1] != tts.ModelPiper {
		t.Fatalf("expected [kokoro piper] offloaded, got %v", req2.TTSModels)
	}

	// With FallbackToLocal=true: remote is prepended before configured providers, leaving Model empty for server ownership.
	chain := s.buildTranslationChain(cfg)
	if len(chain) < 2 || chain[0].Provider != translate.ProviderRemote || chain[0].Model != "" || chain[0].APIKey != "my-secret-token" {
		t.Fatalf("expected remote first with fallback chain and empty Model, got %+v", chain)
	}

	// With FallbackToLocal=false: only remote provider is in chain
	cfg.Remote.FallbackToLocal = false
	strictChain := s.buildTranslationChain(cfg)
	if len(strictChain) != 1 || strictChain[0].Provider != translate.ProviderRemote {
		t.Fatalf("expected strictly 1 remote provider when FallbackToLocal=false, got %+v", strictChain)
	}
}

func TestSessionRemoteSTTOnlyRequiresLocalVad(t *testing.T) {
	srv := remote.NewServer(remote.ServerConfig{STT: &stubAppSTTBackend{}})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	tmpDir := t.TempDir()
	// Create ONLY silero_vad.onnx (no local Whisper weights!)
	if writeErr := os.WriteFile(filepath.Join(tmpDir, "silero_vad.onnx"), []byte("dummy-vad"), 0o600); writeErr != nil {
		t.Fatalf("write silero_vad.onnx: %v", writeErr)
	}

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.ModelFamily = stt.ModelWhisperTurbo
	cfg.Remote.Enabled = true
	cfg.Remote.EndpointURL = ts.URL
	cfg.Remote.OffloadSTT = true
	cfg.Remote.FallbackToLocal = true

	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = s.Close() }()
	s.SetSTTModelDir(tmpDir)
	s.SetSTTFactories(nil, func(stt.SegmenterConfig) (stt.Segmenter, error) {
		return &mockSeg{}, nil
	})
	s.SetRemoteClient(cli)

	if err := s.Start(); err != nil {
		t.Fatalf("Session.Start: %v", err)
	}

	s.sttMu.Lock()
	eng := s.sttEngine
	s.sttMu.Unlock()
	if eng == nil {
		t.Fatal("expected remote STT FailoverEngine initialized with only silero_vad.onnx on disk")
	}
	if _, ok := eng.(*stt.FailoverEngine); !ok {
		t.Fatalf("expected *stt.FailoverEngine, got %T", eng)
	}
}

func TestSessionConfigSnapshotImmutability(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.WindowWidth = 1024
	cfg.Audio.Volume = 0.8
	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = s.Close() }()

	snap1 := s.ConfigSnapshot()
	if snap1 == nil || snap1.WindowWidth != 1024 {
		t.Fatalf("unexpected initial snapshot: %+v", snap1)
	}

	if err := s.SaveWindowGeometry(1280, 720, true); err != nil {
		t.Fatalf("SaveWindowGeometry: %v", err)
	}
	snap2 := s.ConfigSnapshot()
	if snap1.WindowWidth != 1024 || snap1.WindowMaximized {
		t.Fatal("SaveWindowGeometry mutated prior ConfigSnapshot in place")
	}
	if snap2.WindowWidth != 1280 || snap2.WindowHeight != 720 || !snap2.WindowMaximized {
		t.Fatalf("expected updated window geometry in new snapshot, got %dx%d max=%v", snap2.WindowWidth, snap2.WindowHeight, snap2.WindowMaximized)
	}

	s.SetAudioVolume(0.45)
	snap3 := s.ConfigSnapshot()
	if snap2.Audio.Volume != 0.8 {
		t.Fatalf("SetAudioVolume mutated prior ConfigSnapshot in place: got %v", snap2.Audio.Volume)
	}
	if snap3.Audio.Volume != 0.45 {
		t.Fatalf("expected updated volume 0.45, got %v", snap3.Audio.Volume)
	}
}
