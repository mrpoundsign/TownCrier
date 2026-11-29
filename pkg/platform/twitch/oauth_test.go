package twitch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestRequestDeviceCode(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		_ = r.ParseForm()
		if r.FormValue("client_id") != "test_client_id" {
			t.Errorf("expected client_id test_client_id, got %s", r.FormValue("client_id"))
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(DeviceCodeResponse{
			DeviceCode:      "dev-123",
			UserCode:        "WDJBZSSQ",
			VerificationURI: "https://www.twitch.tv/activate",
			ExpiresIn:       1800,
			Interval:        1,
		})
	}))
	defer ts.Close()

	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("test_client_id", store)
	mgr.SetEndpoints(ts.URL, ts.URL)

	resp, err := mgr.RequestDeviceCode(context.Background(), nil)
	if err != nil {
		t.Fatalf("RequestDeviceCode failed: %v", err)
	}

	if resp.DeviceCode != "dev-123" {
		t.Errorf("expected dev-123, got %q", resp.DeviceCode)
	}
	if resp.UserCode != "WDJBZSSQ" {
		t.Errorf("expected WDJBZSSQ, got %q", resp.UserCode)
	}
}

func TestPollTokenSuccess(t *testing.T) {
	t.Parallel()
	var pollCount atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := pollCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if count == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(TokenResponse{
				Status:  400,
				Message: "authorization_pending",
			})
			return
		}

		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  "access-abc-123",
			RefreshToken: "refresh-xyz-789",
			ExpiresIn:    3600,
			TokenType:    "bearer",
		})
	}))
	defer ts.Close()

	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("test_client_id", store)
	mgr.SetEndpoints(ts.URL, ts.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	resp, err := mgr.PollToken(ctx, "dev-123", 1)
	if err != nil {
		t.Fatalf("PollToken failed: %v", err)
	}

	if resp.AccessToken != "access-abc-123" {
		t.Errorf("expected access token access-abc-123, got %q", resp.AccessToken)
	}

	// Verify tokens were stored
	tok, err := mgr.GetValidAccessToken(context.Background())
	if err != nil {
		t.Fatalf("GetValidAccessToken failed: %v", err)
	}
	if tok != "access-abc-123" {
		t.Errorf("expected stored token access-abc-123, got %q", tok)
	}
}

func TestRefreshToken(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    7200,
		})
	}))
	defer ts.Close()

	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("test_client_id", store)
	mgr.SetEndpoints(ts.URL, ts.URL)

	resp, err := mgr.RefreshToken(context.Background(), "old-refresh")
	if err != nil {
		t.Fatalf("RefreshToken failed: %v", err)
	}

	if resp.AccessToken != "new-access-token" {
		t.Errorf("expected new-access-token, got %q", resp.AccessToken)
	}
	if !mgr.HasToken() {
		t.Error("expected HasToken to be true")
	}

	_ = mgr.ClearTokens()
	if mgr.HasToken() {
		t.Error("expected HasToken to be false after ClearTokens")
	}
}

func TestTwitchConcurrentRefreshStampede(t *testing.T) {
	t.Parallel()

	var refreshHits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		n := refreshHits.Add(1)
		time.Sleep(25 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		if r.FormValue("refresh_token") != "refresh-1" || n > 1 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(TokenResponse{Status: 400, Message: "Invalid refresh token"})
			return
		}
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  "access-2",
			RefreshToken: "refresh-2",
			ExpiresIn:    3600,
		})
	}))
	defer ts.Close()

	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("test_client_id", store)
	mgr.SetEndpoints(ts.URL, ts.URL)

	// Save an already-expired token
	if err := mgr.SaveTokens(&TokenResponse{
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		ExpiresIn:    1,
	}); err != nil {
		t.Fatalf("SaveTokens failed: %v", err)
	}
	_ = store.Set(SecretTwitchTokenExpiry, "1")

	const workers = 10
	var startWG sync.WaitGroup
	startWG.Add(1)
	var doneWG sync.WaitGroup
	errs := make(chan error, workers)
	toks := make(chan string, workers)

	for range workers {
		doneWG.Go(func() {
			startWG.Wait()
			tok, err := mgr.GetValidAccessToken(context.Background())
			if err != nil {
				errs <- err
				return
			}
			toks <- tok
		})
	}

	startWG.Done()
	doneWG.Wait()
	close(errs)
	close(toks)

	for err := range errs {
		t.Fatalf("unexpected GetValidAccessToken error: %v", err)
	}
	for tok := range toks {
		if tok != "access-2" {
			t.Fatalf("expected access-2, got %q", tok)
		}
	}
	if got := refreshHits.Load(); got != 1 {
		t.Fatalf("expected 1 refresh hit, got %d", got)
	}
	if !mgr.HasToken() {
		t.Fatal("expected tokens to remain stored")
	}
}

func TestTwitchTransientErrorPreservesTokens(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"upstream error"}`))
	}))
	defer ts.Close()

	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("test_client_id", store)
	mgr.SetEndpoints(ts.URL, ts.URL)

	var authChanges atomic.Int32
	mgr.SetOnAuthChange(func() { authChanges.Add(1) })

	if err := mgr.SaveTokens(&TokenResponse{
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		ExpiresIn:    3600,
	}); err != nil {
		t.Fatalf("SaveTokens failed: %v", err)
	}

	if _, err := mgr.HandleUnauthorized(context.Background()); err == nil {
		t.Fatal("expected error from HTTP 500 refresh")
	}
	if !mgr.HasToken() {
		t.Fatal("expected HasToken() == true after transient 500 error")
	}
	if authChanges.Load() != 0 {
		t.Fatalf("expected 0 auth changes on transient error, got %d", authChanges.Load())
	}
}
