package stt

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

type stubSTTBackend struct {
	mu         sync.Mutex
	ready      bool
	lastLen    int
	lastPrompt string
}

func (s *stubSTTBackend) Transcribe(ctx context.Context, family string, samples []float32, sampleRate int, spokenLangs []string) (remote.STTTranscribeResponse, error) {
	return s.TranscribeWithPrompt(ctx, family, samples, sampleRate, spokenLangs, "")
}

func (s *stubSTTBackend) TranscribeWithPrompt(_ context.Context, _ string, samples []float32, _ int, _ []string, prompt string) (remote.STTTranscribeResponse, error) {
	s.mu.Lock()
	s.lastLen = len(samples)
	s.lastPrompt = prompt
	s.mu.Unlock()
	return remote.STTTranscribeResponse{
		Text:         "remote transcript",
		RawText:      "remote transcript",
		DetectedLang: "en",
		Provider:     "CUDA",
	}, nil
}

func (s *stubSTTBackend) EnsureModel(_ context.Context, family string, _ remote.ProgressCallback) (remote.ModelState, error) {
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()
	return remote.ModelState{Kind: remote.ModelKindSTT, ID: family, Status: remote.ModelStatusReady, Loaded: true, Provider: "CUDA"}, nil
}

func (s *stubSTTBackend) InspectModels() []remote.ModelState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready {
		return nil
	}
	return []remote.ModelState{{Kind: remote.ModelKindSTT, ID: ModelWhisperTurbo, Status: remote.ModelStatusReady, Loaded: true, Provider: "CUDA"}}
}
func (s *stubSTTBackend) CheckUpdates(context.Context) ([]remote.ModelUpdateInfo, error) { return nil, nil }
func (s *stubSTTBackend) ApplyUpdates(context.Context, []string, remote.ProgressCallback) error {
	return nil
}
func (s *stubSTTBackend) Provider() string { return "CUDA" }
func (s *stubSTTBackend) Close() error     { return nil }

type stubLocalSTT struct {
	closed atomic.Bool
}

func (l *stubLocalSTT) Transcribe([]float32, int, []string) (Transcript, error) {
	return Transcript{Text: "local transcript", DetectedLang: "en"}, nil
}
func (l *stubLocalSTT) ModelFamily() string           { return ModelWhisperTurbo }
func (l *stubLocalSTT) Provider() string              { return "local" }
func (l *stubLocalSTT) SetIdleTimeout(_ time.Duration) {}
func (l *stubLocalSTT) Close() error {
	l.closed.Store(true)
	return nil
}

func TestSTTFailoverEngineWaitsWhileInstallingAndFallsBackOffline(t *testing.T) {
	back := &stubSTTBackend{ready: false}
	srv := remote.NewServer(remote.ServerConfig{STT: back})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	remEng, err := NewRemoteEngine(cli, ModelWhisperTurbo)
	if err != nil {
		t.Fatalf("NewRemoteEngine: %v", err)
	}

	var localCreated atomic.Int32
	localStub := &stubLocalSTT{}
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

	pcm := []float32{0.1, -0.1, 0.2, -0.2}
	tr, err := failover.Transcribe(pcm, 16000, []string{"en"})
	if err != nil {
		t.Fatalf("Transcribe online wait: %v", err)
	}
	if tr.Text != "remote transcript" || localCreated.Load() != 0 {
		t.Fatalf("expected remote transcript with 0 local creations, got %+v local=%d", tr, localCreated.Load())
	}

	// Simulate server going offline -> lazy local fallback activates
	ts.Close()
	cli.MarkOffline(remote.ErrServerOffline)

	tr2, err := failover.Transcribe(pcm, 16000, []string{"en"})
	if err != nil {
		t.Fatalf("Transcribe offline fallback: %v", err)
	}
	if tr2.Text != "local transcript" || localCreated.Load() != 1 {
		t.Fatalf("expected local fallback transcript, got %+v local=%d", tr2, localCreated.Load())
	}

	// Simulate recovery -> local unloads after grace
	srv2 := remote.NewServer(remote.ServerConfig{STT: &stubSTTBackend{ready: true}})
	srv2.Start(t.Context())
	defer srv2.Stop()
	cli.UpdateInfoFromResponse(srv2.Info())

	deadline := time.Now().Add(2 * time.Second)
	for !localStub.closed.Load() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if !localStub.closed.Load() {
		t.Fatal("expected temporary local STT fallback engine to close on recovery")
	}
}

func TestRemoteSTTPromptForwardingAndKeepAliveReuse(t *testing.T) {
	back := &stubSTTBackend{ready: true}
	srv := remote.NewServer(remote.ServerConfig{STT: back})
	srv.Start(t.Context())
	defer srv.Stop()

	var newConns atomic.Int32
	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			newConns.Add(1)
		}
	}
	ts.Start()
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	remEng, err := NewRemoteEngine(cli, ModelWhisperTurbo)
	if err != nil {
		t.Fatalf("NewRemoteEngine: %v", err)
	}
	defer func() { _ = remEng.Close() }()

	pcm := []float32{0.1, -0.1, 0.2, -0.2}
	for range 5 {
		tr, tErr := remEng.TranscribeWithOptions(pcm, 16000, []string{"en"}, TranscribeOptions{
			Prompt: "MrPoundsign, TownCrier.",
		})
		if tErr != nil {
			t.Fatalf("TranscribeWithOptions: %v", tErr)
		}
		if tr.Text != "remote transcript" {
			t.Fatalf("unexpected transcript: %+v", tr)
		}
	}

	back.mu.Lock()
	gotPrompt := back.lastPrompt
	back.mu.Unlock()
	if gotPrompt != "MrPoundsign, TownCrier." {
		t.Fatalf("expected server to receive prompt %q, got %q", "MrPoundsign, TownCrier.", gotPrompt)
	}

	if n := newConns.Load(); n > 2 {
		t.Fatalf("expected HTTP Keep-Alive connection reuse (<= 2 TCP conns across 5 sequential STT calls), got %d new connections", n)
	}
}
