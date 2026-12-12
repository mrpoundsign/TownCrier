package remote

import (
	"context"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type stubLLMTranslateBackend struct {
	trDelay   time.Duration
	trActive  atomic.Int32
	overlap   atomic.Bool
	lastModel string
}

func (s *stubLLMTranslateBackend) Translate(_ context.Context, req TranslateRequest) (TranslateResponse, error) {
	s.trActive.Add(1)
	defer s.trActive.Add(-1)
	if s.trDelay > 0 {
		time.Sleep(s.trDelay)
	}
	return TranslateResponse{TranslatedText: req.Text, Provider: "Stub"}, nil
}

func (s *stubLLMTranslateBackend) Chat(_ context.Context, req LLMChatRequest) (LLMChatResponse, error) {
	if s.trActive.Load() > 0 {
		s.overlap.Store(true)
	}
	s.lastModel = req.Model
	return LLMChatResponse{
		Content:  "summary ok",
		Model:    req.Model,
		Provider: "Stub",
	}, nil
}

func (s *stubLLMTranslateBackend) EnsureModel(_ context.Context, model string, _ ProgressCallback) (ModelState, error) {
	return ModelState{Kind: ModelKindTranslate, ID: model, Status: ModelStatusReady, Loaded: true}, nil
}

func (s *stubLLMTranslateBackend) InspectModels() []ModelState {
	return []ModelState{{Kind: ModelKindTranslate, ID: "gemma4:12b", Status: ModelStatusReady, Loaded: true}}
}

func (s *stubLLMTranslateBackend) CheckUpdates(_ context.Context) ([]ModelUpdateInfo, error) {
	return nil, nil
}

func (s *stubLLMTranslateBackend) ApplyUpdates(_ context.Context, _ []string, _ ProgressCallback) error {
	return nil
}

func (s *stubLLMTranslateBackend) Provider() string { return "Stub" }
func (s *stubLLMTranslateBackend) Close() error     { return nil }

func TestPriorityGateHighPreemptsLowAndSerializesLow(t *testing.T) {
	g := newPriorityGate()

	relHigh := g.AcquireHigh()

	lowAcquired := make(chan func(), 1)
	go func() {
		rel, err := g.AcquireLow(context.Background())
		if err != nil {
			t.Errorf("AcquireLow unexpected error: %v", err)
			return
		}
		lowAcquired <- rel
	}()

	select {
	case <-lowAcquired:
		t.Fatal("low-priority caller acquired gate while high-priority request was active")
	case <-time.After(30 * time.Millisecond):
	}

	// Cancel test while gate is held by high priority.
	ctxCancel, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := g.AcquireLow(ctxCancel); err == nil {
		t.Fatal("expected AcquireLow to return context error when canceled while waiting")
	}

	relHigh()
	var relLow1 func()
	select {
	case relLow1 = <-lowAcquired:
	case <-time.After(time.Second):
		t.Fatal("low-priority caller did not acquire gate after high priority released")
	}

	// Second low-priority caller must serialize behind the first.
	low2Acquired := make(chan func(), 1)
	go func() {
		rel, err := g.AcquireLow(context.Background())
		if err != nil {
			return
		}
		low2Acquired <- rel
	}()

	select {
	case <-low2Acquired:
		t.Fatal("second low-priority caller ran concurrently with first low-priority caller")
	case <-time.After(30 * time.Millisecond):
	}

	relLow1()
	select {
	case relLow2 := <-low2Acquired:
		relLow2()
	case <-time.After(time.Second):
		t.Fatal("second low-priority caller did not acquire gate after first released")
	}
}

func TestServerLLMChatPriorityYieldsToTranslate(t *testing.T) {
	backend := &stubLLMTranslateBackend{trDelay: 60 * time.Millisecond}
	srv := NewServer(ServerConfig{
		TranslateModel: "gemma4:12b",
		Translate:      backend,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	if err := cli.RefreshInfo(context.Background()); err != nil {
		t.Fatalf("RefreshInfo: %v", err)
	}
	if !cli.Info().Capabilities.LLM {
		t.Fatal("expected Capabilities.LLM=true when Translate backend implements LLMBackend")
	}

	trDone := make(chan error, 1)
	go func() {
		_, err := cli.DoStreamRequest(context.Background(), "POST", "/v1/translate", nil, "", nil)
		trDone <- err
	}()
	// Wait briefly until translation is inside backend.Translate, then invoke low-priority LLMChat.
	// Using gate directly ensures deterministic overlap check alongside HTTP handler test.
	relHigh := srv.gate.AcquireHigh()
	llmDone := make(chan LLMChatResponse, 1)
	llmErr := make(chan error, 1)
	go func() {
		res, err := cli.LLMChat(context.Background(), LLMChatRequest{
			Messages: []LLMChatMessage{{Role: "user", Content: "summarize"}},
			Priority: "low",
		})
		if err != nil {
			llmErr <- err
			return
		}
		llmDone <- res
	}()

	select {
	case <-llmDone:
		t.Fatal("low-priority LLMChat completed while high-priority gate was held")
	case err := <-llmErr:
		t.Fatalf("LLMChat error: %v", err)
	case <-time.After(35 * time.Millisecond):
	}

	relHigh()
	if err := <-trDone; err != nil {
		t.Fatalf("Translate failed: %v", err)
	}
	select {
	case res := <-llmDone:
		if res.Content != "summary ok" || res.Model != "gemma4:12b" {
			t.Fatalf("unexpected LLMChat response: %+v", res)
		}
	case err := <-llmErr:
		t.Fatalf("LLMChat failed after high priority released: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("LLMChat timed out waiting for gate")
	}
	if backend.overlap.Load() {
		t.Fatal("low-priority Chat overlapped with active Translate")
	}
}
