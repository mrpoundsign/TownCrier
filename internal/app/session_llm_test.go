package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestResolveOllamaNativeChatURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"http://localhost:11434", "http://localhost:11434/api/chat"},
		{"http://localhost:11434/", "http://localhost:11434/api/chat"},
		{"http://localhost:11434/v1", "http://localhost:11434/api/chat"},
		{"http://localhost:11434/v1/", "http://localhost:11434/api/chat"},
		{"http://localhost:11434/v1/chat/completions", "http://localhost:11434/api/chat"},
		{"https://proxy.example.com/ollama/v1", "https://proxy.example.com/ollama/api/chat"},
		{"https://proxy.example.com/ollama/api/chat", "https://proxy.example.com/ollama/api/chat"},
	}
	for _, tc := range cases {
		got, err := resolveOllamaNativeChatURL(tc.in)
		if err != nil {
			t.Fatalf("resolveOllamaNativeChatURL(%q) error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("resolveOllamaNativeChatURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestHandlePluginLLMChatRequiresEnabledOllamaFallback(t *testing.T) {
	cfg := config.DefaultConfig()
	// DefaultConfig seeds Ollama with Enabled=false; disabled entries must never receive prompts.
	for i := range cfg.Translation.Providers {
		if cfg.Translation.Providers[i].Provider == config.TranslationProviderOllama {
			cfg.Translation.Providers[i].Enabled = false
		}
	}
	s := &Session{cfg: cfg}

	_, err := s.handlePluginLLMChat(context.Background(), &pluginv1.LLMChatRequest{
		Messages: []*pluginv1.LLMChatMessage{{Role: "user", Content: "hello"}},
	})
	if err == nil || !strings.Contains(err.Error(), "no enabled Ollama provider") {
		t.Fatalf("expected error requiring enabled Ollama provider, got %v", err)
	}
}

func TestHandlePluginLLMChatOllamaAuthRedirectAndSemaphoreTimeout(t *testing.T) {
	var seenAuth, seenPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"content":"ok from ollama"},"done_reason":"stop","prompt_eval_count":5,"eval_count":2}`))
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	for i := range cfg.Translation.Providers {
		if cfg.Translation.Providers[i].Provider == config.TranslationProviderOllama {
			cfg.Translation.Providers[i].Enabled = true
			cfg.Translation.Providers[i].EndpointURL = srv.URL + "/proxy/v1/chat/completions"
			cfg.Translation.Providers[i].Model = "gemma4:12b"
		}
	}
	sec := secrets.NewMemoryStore()
	if err := sec.Set(translationProviderSecretKey(config.TranslationProviderOllama), "tok-123"); err != nil {
		t.Fatalf("sec.Set: %v", err)
	}

	s := &Session{cfg: cfg, secrets: sec}

	resp, err := s.handlePluginLLMChat(context.Background(), &pluginv1.LLMChatRequest{
		Messages: []*pluginv1.LLMChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("handlePluginLLMChat: %v", err)
	}
	if resp.GetContent() != "ok from ollama" {
		t.Fatalf("unexpected content: %q", resp.GetContent())
	}
	if seenPath != "/proxy/api/chat" {
		t.Fatalf("expected /proxy/api/chat, got %q", seenPath)
	}
	if seenAuth != "Bearer tok-123" {
		t.Fatalf("expected Bearer auth over loopback URL, got %q", seenAuth)
	}

	// Non-loopback insecure http:// URL must refuse to send Bearer credential.
	_, err = callLocalOllamaChat(context.Background(), "http://192.0.2.10:11434", "gemma4:12b", "tok-123", remote.LLMChatRequest{
		Messages: []remote.LLMChatMessage{{Role: "user", Content: "hi"}},
	})
	if err == nil || !strings.Contains(err.Error(), "non-loopback insecure") {
		t.Fatalf("expected error refusing Bearer token over non-loopback HTTP, got %v", err)
	}

	// Cross-origin redirect must be rejected.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/leak", http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	_, err = callLocalOllamaChat(context.Background(), redir.URL, "gemma4:12b", "", remote.LLMChatRequest{
		Messages: []remote.LLMChatMessage{{Role: "user", Content: "hi"}},
	})
	if err == nil || !strings.Contains(err.Error(), "cross-origin redirect") {
		t.Fatalf("expected cross-origin redirect rejection, got %v", err)
	}

	// Waiting on held slot must honor caller context deadline without hanging.
	rel, err := s.acquirePluginLLMSlot(context.Background())
	if err != nil {
		t.Fatalf("acquirePluginLLMSlot: %v", err)
	}
	defer rel()

	waitCtx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	_, err = s.handlePluginLLMChat(waitCtx, &pluginv1.LLMChatRequest{
		Messages: []*pluginv1.LLMChatMessage{{Role: "user", Content: "blocked"}},
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded waiting on held slot, got %v", err)
	}
}
