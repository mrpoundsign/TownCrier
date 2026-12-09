package translate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

type stubTranslateBack struct {
	mu    sync.Mutex
	ready bool
}

func (s *stubTranslateBack) Translate(_ context.Context, req remote.TranslateRequest) (remote.TranslateResponse, error) {
	return remote.TranslateResponse{
		TranslatedText: "Hola mundo translated",
		SourceLang:     "es",
		Provider:       "ollama",
	}, nil
}

func (s *stubTranslateBack) EnsureModel(_ context.Context, model string, _ remote.ProgressCallback) (remote.ModelState, error) {
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()
	return remote.ModelState{Kind: remote.ModelKindTranslate, ID: model, Status: remote.ModelStatusReady, Loaded: true}, nil
}

func (s *stubTranslateBack) InspectModels() []remote.ModelState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready {
		return nil
	}
	return []remote.ModelState{{Kind: remote.ModelKindTranslate, ID: DefaultOllamaModel, Status: remote.ModelStatusReady, Loaded: true}}
}
func (s *stubTranslateBack) CheckUpdates(context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (s *stubTranslateBack) ApplyUpdates(context.Context, []string, remote.ProgressCallback) error {
	return nil
}
func (s *stubTranslateBack) Provider() string { return "ollama" }
func (s *stubTranslateBack) Close() error     { return nil }

func TestRemoteTranslateProviderAndWait(t *testing.T) {
	back := &stubTranslateBack{ready: false}
	srv := remote.NewServer(remote.ServerConfig{Translate: back})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	svc := NewService()
	res, err := svc.Translate(t.Context(), "Hola mundo", Options{
		Provider:    ProviderRemote,
		EndpointURL: ts.URL,
		TargetLang:  "en",
		SourceLang:  "es",
		Model:       DefaultOllamaModel,
	})
	if err != nil {
		t.Fatalf("Translate via remote: %v", err)
	}
	if res.TranslatedText != "Hola mundo translated" || res.Provider != ProviderRemote {
		t.Fatalf("unexpected translate result: %+v", res)
	}
}

func TestRemoteTranslateHonorsLongerContextDeadline(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(remote.TranslateResponse{
			TranslatedText: "Hello friends",
			SourceLang:     "es",
			Provider:       "ollama",
		})
	}))
	defer ts.Close()

	svc := NewService()
	svc.SetHTTPClient(&http.Client{Timeout: 40 * time.Millisecond})

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	res, err := svc.Translate(ctx, "Hola amigos", Options{
		Provider:    ProviderRemote,
		EndpointURL: ts.URL,
		TargetLang:  "en",
		SourceLang:  "es",
		Model:       DefaultOllamaModel,
	})
	if err != nil {
		t.Fatalf("expected longer ctx deadline to override short HTTP client timeout, got %v", err)
	}
	if res.TranslatedText != "Hello friends" {
		t.Fatalf("unexpected TranslatedText=%q", res.TranslatedText)
	}
}

func TestRemoteTranslateAlwaysFirstInRoundRobin(t *testing.T) {
	var remoteHits atomic.Int32
	var failRemote atomic.Bool
	remTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteHits.Add(1)
		if failRemote.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("remote failed"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(remote.TranslateResponse{
			TranslatedText: "from-remote",
			SourceLang:     "es",
			Provider:       "ollama",
		})
	}))
	defer remTS.Close()

	var fallbackHits atomic.Int32
	ollamaTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from-ollama-fallback"}}]}`))
	}))
	defer ollamaTS.Close()

	svc := NewService()
	chain := []Options{
		{Provider: ProviderRemote, EndpointURL: remTS.URL, Model: DefaultOllamaModel, TargetLang: "en", BypassCache: true},
		{Provider: ProviderOllama, EndpointURL: ollamaTS.URL, Model: DefaultOllamaModel, TargetLang: "en", BypassCache: true},
	}

	// While remote is online, 100% of Round-Robin requests must go to Remote first.
	for i := range 4 {
		res, err := svc.TranslateChain(t.Context(), "Hola amigos", "en", "es", RoutingRoundRobin, chain)
		if err != nil {
			t.Fatalf("call %d failed: %v", i, err)
		}
		if res.Provider != ProviderRemote || res.TranslatedText != "from-remote" {
			t.Fatalf("call %d expected remote first even in Round-Robin, got %+v", i, res)
		}
	}
	if fallbackHits.Load() != 0 || remoteHits.Load() != 4 {
		t.Fatalf("expected 4 remote hits and 0 fallback hits, got remote=%d fallback=%d", remoteHits.Load(), fallbackHits.Load())
	}

	// When remote fails, fall back cleanly to the configured local fallback provider.
	failRemote.Store(true)
	res, err := svc.TranslateChain(t.Context(), "Hola amigos", "en", "es", RoutingRoundRobin, chain)
	if err != nil {
		t.Fatalf("fallback call failed: %v", err)
	}
	if res.Provider != ProviderOllama || res.TranslatedText != "from-ollama-fallback" || fallbackHits.Load() != 1 {
		t.Fatalf("expected Ollama fallback hit=1, got %+v hits=%d", res, fallbackHits.Load())
	}
}
