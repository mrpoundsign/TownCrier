package remote

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type stubLLMTranslateBackend struct {
	trDelay      time.Duration
	trEntered    chan struct{}
	trRelease    chan struct{}
	trActive     atomic.Int32
	overlap      atomic.Bool
	defaultModel string
	lastNumCtx   int
	notReady     bool
}

func (s *stubLLMTranslateBackend) Translate(_ context.Context, req TranslateRequest) (TranslateResponse, error) {
	s.trActive.Add(1)
	defer s.trActive.Add(-1)
	if s.trEntered != nil {
		close(s.trEntered)
	}
	if s.trRelease != nil {
		<-s.trRelease
	} else if s.trDelay > 0 {
		time.Sleep(s.trDelay)
	}
	return TranslateResponse{TranslatedText: req.Text, Provider: "Stub"}, nil
}

func (s *stubLLMTranslateBackend) Chat(_ context.Context, req LLMChatRequest) (LLMChatResponse, error) {
	if s.trActive.Load() > 0 {
		s.overlap.Store(true)
	}
	model := s.defaultModel
	if model == "" {
		model = "gemma4:12b"
	}
	s.lastNumCtx = req.NumCtx
	return LLMChatResponse{
		Content:  "summary ok",
		Model:    model,
		Provider: "Stub",
	}, nil
}

func (s *stubLLMTranslateBackend) EnsureModel(_ context.Context, model string, _ ProgressCallback) (ModelState, error) {
	return ModelState{Kind: ModelKindTranslate, ID: model, Status: ModelStatusReady, Loaded: true}, nil
}

func (s *stubLLMTranslateBackend) InspectModels() []ModelState {
	st := ModelStatusReady
	if s.notReady {
		st = ModelStatusNotInstalled
	}
	return []ModelState{{Kind: ModelKindTranslate, ID: "gemma4:12b", Status: st, Loaded: !s.notReady}}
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

	// Already-canceled context must return immediately even when gate is idle.
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := g.AcquireLow(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for already-canceled ctx, got %v", err)
	}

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
	trEntered := make(chan struct{})
	trRelease := make(chan struct{})
	backend := &stubLLMTranslateBackend{
		trEntered: trEntered,
		trRelease: trRelease,
	}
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
		resp, err := cli.DoStreamRequest(
			context.Background(),
			"POST",
			"/v1/translate",
			bytes.NewBufferString(`{"text":"hola","target_lang":"en"}`),
			"application/json",
			nil,
		)
		if resp != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if err == nil && resp.StatusCode != http.StatusOK {
				err = errors.New(resp.Status)
			}
		}
		trDone <- err
	}()

	select {
	case <-trEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Translate handler to enter backend")
	}

	// Even if a caller asks for priority:"normal", /v1/llm/chat always enforces low-priority gating.
	llmDone := make(chan LLMChatResponse, 1)
	llmErr := make(chan error, 1)
	go func() {
		res, err := cli.LLMChat(context.Background(), LLMChatRequest{
			Messages: []LLMChatMessage{{Role: "user", Content: "summarize"}},
			Priority: "normal",
		})
		if err != nil {
			llmErr <- err
			return
		}
		llmDone <- res
	}()

	select {
	case <-llmDone:
		t.Fatal("LLMChat bypassed gate while Translate was holding high priority")
	case err := <-llmErr:
		t.Fatalf("LLMChat error: %v", err)
	case <-time.After(35 * time.Millisecond):
	}

	close(trRelease)
	if err := <-trDone; err != nil {
		t.Fatalf("Translate failed: %v", err)
	}
	select {
	case res := <-llmDone:
		if res.Content != "summary ok" || res.Model != "gemma4:12b" {
			t.Fatalf("unexpected LLMChat response: %+v", res)
		}
	case err := <-llmErr:
		t.Fatalf("LLMChat failed after Translate released: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("LLMChat timed out waiting for gate")
	}
	if backend.overlap.Load() {
		t.Fatal("LLMChat overlapped with active Translate")
	}
}

func TestServerLLMChatModelReadinessAndOwnership(t *testing.T) {
	// 1. Padded default model name must trigger Translate readiness check when Translate supplies LLM.
	trBackend := &stubLLMTranslateBackend{notReady: true}
	autoInstall := false
	srv := NewServer(ServerConfig{
		TranslateModel:     "gemma4:12b",
		AutoInstallMissing: &autoInstall,
		Translate:          trBackend,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	_, err = cli.LLMChat(context.Background(), LLMChatRequest{
		Messages: []LLMChatMessage{{Role: "user", Content: "hi"}},
	})
	if !errors.Is(err, ErrModelNotReady) {
		t.Fatalf("expected ErrModelNotReady when worker Translate model not ready, got %v", err)
	}

	// 2. Standalone ServerConfig{LLM: ...} without Translate must not block on Translate readiness.
	standalone := &stubLLMTranslateBackend{notReady: true}
	srvStandalone := NewServer(ServerConfig{
		TranslateModel:     "gemma4:12b",
		AutoInstallMissing: &autoInstall,
		LLM:                standalone,
	})
	tsStandalone := httptest.NewServer(srvStandalone.Handler())
	defer tsStandalone.Close()

	cliStandalone, err := NewClient(tsStandalone.URL, "")
	if err != nil {
		t.Fatalf("NewClient standalone: %v", err)
	}
	defer func() { _ = cliStandalone.Close() }()

	res, err := cliStandalone.LLMChat(context.Background(), LLMChatRequest{
		Messages: []LLMChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("expected standalone LLM backend to succeed without Translate readiness check, got %v", err)
	}
	if res.Content != "summary ok" {
		t.Fatalf("unexpected standalone response: %+v", res)
	}
}

func TestClientLLMChatRejectsCrossOriginRedirectAndPreservesOnlineOnTimeout(t *testing.T) {
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer otherSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/info" || r.URL.Path == "/v1/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":"ready","capabilities":{"llm":true}}`))
			return
		}
		http.Redirect(w, r, otherSrv.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer redirSrv.Close()

	cli, err := NewClient(redirSrv.URL, "secret-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	_, err = cli.LLMChat(context.Background(), LLMChatRequest{
		Messages: []LLMChatMessage{{Role: "user", Content: "secret prompt"}},
	})
	if err == nil {
		t.Fatal("expected cross-origin redirect to be rejected")
	}

	// Deadline expiration on caller context must return context error without marking worker offline.
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/info" || r.URL.Path == "/v1/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":"ready","capabilities":{"llm":true}}`))
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer slowSrv.Close()

	slowCli, err := NewClient(slowSrv.URL, "")
	if err != nil {
		t.Fatalf("NewClient slow: %v", err)
	}
	defer func() { _ = slowCli.Close() }()
	if !slowCli.Connected() {
		t.Fatal("expected slowCli connected initially")
	}

	tCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err = slowCli.LLMChat(tCtx, LLMChatRequest{
		Messages: []LLMChatMessage{{Role: "user", Content: "slow"}},
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if !slowCli.Connected() {
		t.Fatal("expected request timeout not to mark reachable worker offline")
	}
}

func TestServerLLMChatIgnoresClientModelAndNumCtxOverrides(t *testing.T) {
	backend := &stubLLMTranslateBackend{defaultModel: "gemma4:12b"}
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

	// Even if a legacy wire payload sends "model" and "num_ctx", the server ignores both and uses its configured model.
	rawResp, err := cli.DoStreamRequest(
		context.Background(),
		http.MethodPost,
		"/v1/llm/chat",
		bytes.NewBufferString(`{"model":"other-model:70b","num_ctx":16384,"messages":[{"role":"user","content":"hi"}]}`),
		"application/json",
		nil,
	)
	if err != nil {
		t.Fatalf("DoStreamRequest: %v", err)
	}
	bodyBytes, _ := io.ReadAll(rawResp.Body)
	_ = rawResp.Body.Close()
	if rawResp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d: %s", rawResp.StatusCode, string(bodyBytes))
	}
	if !bytes.Contains(bodyBytes, []byte(`"model":"gemma4:12b"`)) {
		t.Fatalf("expected server-configured model gemma4:12b in response, got %s", string(bodyBytes))
	}
	if backend.lastNumCtx != 0 {
		t.Fatalf("expected client NumCtx override cleared to 0, got %d", backend.lastNumCtx)
	}
}

func TestServerDedicatedLLMBypassesPriorityGate(t *testing.T) {
	trEntered := make(chan struct{})
	trRelease := make(chan struct{})
	backend := &stubLLMTranslateBackend{
		trEntered: trEntered,
		trRelease: trRelease,
	}
	llmBackend := &stubLLMTranslateBackend{}
	srv := NewServer(ServerConfig{
		TranslateModel: "gemma4:12b",
		Translate:      backend,
		LLM:            llmBackend,
		DedicatedLLM:   true,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	trDone := make(chan error, 1)
	go func() {
		resp, tErr := cli.DoStreamRequest(
			context.Background(),
			http.MethodPost,
			"/v1/translate",
			bytes.NewBufferString(`{"text":"hola","target_lang":"en"}`),
			"application/json",
			nil,
		)
		if resp != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if tErr == nil && resp.StatusCode != http.StatusOK {
				tErr = errors.New(resp.Status)
			}
		}
		trDone <- tErr
	}()

	select {
	case <-trEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Translate to enter backend")
	}

	res, err := cli.LLMChat(context.Background(), LLMChatRequest{
		Messages: []LLMChatMessage{{Role: "user", Content: "summarize"}},
	})
	if err != nil {
		t.Fatalf("expected DedicatedLLM Chat to run without blocking on Translate, got %v", err)
	}
	if res.Content != "summary ok" {
		t.Fatalf("unexpected response: %+v", res)
	}

	close(trRelease)
	if err := <-trDone; err != nil {
		t.Fatalf("Translate failed: %v", err)
	}
}
