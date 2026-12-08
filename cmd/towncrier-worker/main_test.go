package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkerTranslateEnsureModelWaitsForOllamaAndWarmsVRAM(t *testing.T) {
	var tagsCalls atomic.Int32
	var warmSeen atomic.Bool
	var warmKeepAlive string
	var warmPrompt string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			if tagsCalls.Add(1) < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5:3b"}]}`))
		case "/api/show":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"modelfile":"FROM qwen2.5:3b"}`))
		case "/api/generate":
			var body struct {
				Model     string `json:"model"`
				Prompt    string `json:"prompt"`
				Stream    bool   `json:"stream"`
				KeepAlive string `json:"keep_alive"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode /api/generate: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			warmPrompt = body.Prompt
			warmKeepAlive = body.KeepAlive
			warmSeen.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"done":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	back := newWorkerTranslateBackend(srv.URL)
	back.waitPollInterval = 15 * time.Millisecond

	st, err := back.EnsureModel(t.Context(), "qwen2.5:3b", nil)
	if err != nil {
		t.Fatalf("EnsureModel failed: %v", err)
	}
	if st.ID != "qwen2.5:3b" || st.Status != "ready" {
		t.Fatalf("unexpected model state: %+v", st)
	}
	if tagsCalls.Load() < 3 {
		t.Fatalf("expected >= 3 /api/tags retries before readiness, got %d", tagsCalls.Load())
	}
	if !warmSeen.Load() {
		t.Fatal("expected EnsureModel to warm model via /api/generate")
	}
	if warmPrompt != "" || warmKeepAlive != "30m" {
		t.Fatalf("unexpected warm payload: prompt=%q keep_alive=%q", warmPrompt, warmKeepAlive)
	}
}
