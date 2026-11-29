package oauth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memTokenStore struct {
	mu  sync.Mutex
	tok Token
}

func (s *memTokenStore) load() (Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tok.AccessToken == "" && s.tok.RefreshToken == "" {
		return Token{}, errors.New("not found")
	}
	return s.tok, nil
}

func (s *memTokenStore) save(tok Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tok = tok
}

func (s *memTokenStore) clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tok = Token{}
	return nil
}

func TestConcurrentRefreshStampedeSingleFlight(t *testing.T) {
	t.Parallel()

	store := &memTokenStore{}
	store.save(Token{
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		ExpiresAt:    time.Now().Add(-1 * time.Minute),
	})

	var refreshCalls atomic.Int32
	var authChanges atomic.Int32

	mgr := NewTokenManager(Config{
		Name:          "Test",
		RefreshMargin: 15 * time.Minute,
		Load:          store.load,
		Clear:         store.clear,
		Refresh: func(_ context.Context, refreshToken string) (Token, error) {
			n := refreshCalls.Add(1)
			// Simulate network latency + single-use rotating refresh token
			time.Sleep(25 * time.Millisecond)
			if refreshToken != "refresh-1" || n > 1 {
				return Token{}, &PermanentAuthError{StatusCode: 400, Message: "Invalid refresh token"}
			}
			next := Token{
				AccessToken:  "access-2",
				RefreshToken: "refresh-2",
				ExpiresAt:    time.Now().Add(4 * time.Hour),
			}
			store.save(next)
			return next, nil
		},
	})
	mgr.AddOnAuthChange(func() { authChanges.Add(1) })

	const workers = 10
	results := make(chan string, workers)
	errs := make(chan error, workers)

	var startWG sync.WaitGroup
	startWG.Add(1)
	var doneWG sync.WaitGroup
	for range workers {
		doneWG.Go(func() {
			startWG.Wait()
			tok, err := mgr.GetValidAccessToken(context.Background())
			if err != nil {
				errs <- err
				return
			}
			results <- tok
		})
	}

	startWG.Done()
	doneWG.Wait()
	close(results)
	close(errs)

	for err := range errs {
		t.Fatalf("unexpected GetValidAccessToken error: %v", err)
	}
	count := 0
	for tok := range results {
		count++
		if tok != "access-2" {
			t.Fatalf("expected access-2, got %q", tok)
		}
	}
	if count != workers {
		t.Fatalf("expected %d results, got %d", workers, count)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 refresh call, got %d", got)
	}
	if !mgr.HasToken() {
		t.Fatal("expected tokens to remain stored after single-flight refresh")
	}
	if authChanges.Load() != 0 {
		t.Fatalf("expected 0 auth change notifications, got %d", authChanges.Load())
	}
}

func TestHandleUnauthorizedStaleDeduplication(t *testing.T) {
	t.Parallel()

	store := &memTokenStore{}
	store.save(Token{
		AccessToken:  "access-fresh",
		RefreshToken: "refresh-fresh",
		ExpiresAt:    time.Now().Add(2 * time.Hour),
	})

	var refreshCalls atomic.Int32
	mgr := NewTokenManager(Config{
		Name:  "Test",
		Load:  store.load,
		Clear: store.clear,
		Refresh: func(_ context.Context, _ string) (Token, error) {
			refreshCalls.Add(1)
			return Token{}, nil
		},
	})

	got, err := mgr.HandleUnauthorized(context.Background(), "access-old")
	if err != nil {
		t.Fatalf("HandleUnauthorized failed: %v", err)
	}
	if got != "access-fresh" {
		t.Fatalf("expected access-fresh, got %q", got)
	}
	if refreshCalls.Load() != 0 {
		t.Fatalf("expected 0 refresh calls when token was already rotated, got %d", refreshCalls.Load())
	}
}

func TestTransientErrorPreservesTokensAndPermanentClears(t *testing.T) {
	t.Parallel()

	store := &memTokenStore{}
	store.save(Token{
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		ExpiresAt:    time.Now().Add(-1 * time.Minute),
	})

	var mode atomic.Int32 // 0 = transient 500, 1 = permanent 400
	var primaryCalls atomic.Int32
	var extraCalls atomic.Int32

	mgr := NewTokenManager(Config{
		Name:  "Test",
		Load:  store.load,
		Clear: store.clear,
		Refresh: func(_ context.Context, _ string) (Token, error) {
			if mode.Load() == 0 {
				return Token{}, errors.New("server returned HTTP 500")
			}
			return Token{}, &PermanentAuthError{StatusCode: 400, Message: "invalid_grant"}
		},
	})
	mgr.AddOnAuthChange(func() { extraCalls.Add(1) })
	mgr.SetOnAuthChange(func() { primaryCalls.Add(1) })

	// 1. Transient error in GetValidAccessToken on expired token -> error returned, tokens preserved
	if _, err := mgr.GetValidAccessToken(context.Background()); err == nil {
		t.Fatal("expected error for expired token with transient failure")
	}
	if !mgr.HasToken() {
		t.Fatal("expected HasToken() == true after transient refresh failure")
	}

	// 2. Transient error in HandleUnauthorized -> tokens preserved, no auth-change notifications
	if _, err := mgr.HandleUnauthorized(context.Background(), "access-1"); err == nil {
		t.Fatal("expected error for transient HandleUnauthorized failure")
	}
	if !mgr.HasToken() {
		t.Fatal("expected HasToken() == true after transient HandleUnauthorized failure")
	}
	if primaryCalls.Load() != 0 || extraCalls.Load() != 0 {
		t.Fatalf("expected 0 auth change callbacks on transient failure, got primary=%d extra=%d", primaryCalls.Load(), extraCalls.Load())
	}

	// 3. Permanent error -> tokens cleared and both primary + extra callbacks invoked
	mode.Store(1)
	if _, err := mgr.HandleUnauthorized(context.Background(), "access-1"); !IsPermanentAuthError(err) {
		t.Fatalf("expected PermanentAuthError, got %v", err)
	}
	if mgr.HasToken() {
		t.Fatal("expected HasToken() == false after permanent auth error")
	}
	if primaryCalls.Load() != 1 || extraCalls.Load() != 1 {
		t.Fatalf("expected both primary and extra callbacks once, got primary=%d extra=%d", primaryCalls.Load(), extraCalls.Load())
	}
}

func TestBackgroundRefreshProactiveAndTransientRetry(t *testing.T) {
	t.Parallel()

	nowMu := sync.Mutex{}
	curTime := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}

	store := &memTokenStore{}
	store.save(Token{
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		ExpiresAt:    curTime.Add(10 * time.Minute), // within 15m RefreshMargin -> refreshes on startup
	})

	var attempt atomic.Int32
	refreshedCh := make(chan string, 2)

	mgr := NewTokenManager(Config{
		Name:            "Test",
		RefreshMargin:   15 * time.Minute,
		CheckInterval:   15 * time.Millisecond,
		MinRetryBackoff: 10 * time.Millisecond,
		MaxRetryBackoff: 30 * time.Millisecond,
		Now:             nowFn,
		Load:            store.load,
		Clear:           store.clear,
		Refresh: func(_ context.Context, refreshToken string) (Token, error) {
			n := attempt.Add(1)
			if n == 1 {
				return Token{}, errors.New("temporary network outage")
			}
			next := Token{
				AccessToken:  fmt.Sprintf("access-%d", n),
				RefreshToken: "refresh-2",
				ExpiresAt:    nowFn().Add(4 * time.Hour),
			}
			store.save(next)
			select {
			case refreshedCh <- next.AccessToken:
			default:
			}
			return next, nil
		},
	})

	mgr.StartBackgroundRefresh()
	defer mgr.StopBackgroundRefresh()

	// Advance fake clock past backoff so ticker retry fires cleanly
	time.Sleep(25 * time.Millisecond)
	nowMu.Lock()
	curTime = curTime.Add(1 * time.Minute)
	nowMu.Unlock()

	select {
	case tok := <-refreshedCh:
		if tok != "access-2" {
			t.Fatalf("expected access-2, got %q", tok)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for background refresh retry (attempts=%d)", attempt.Load())
	}

	if !mgr.HasToken() {
		t.Fatal("expected token to remain stored")
	}
}

func TestBackgroundValidationBackfillsExpiryAndRefreshes(t *testing.T) {
	t.Parallel()

	var nowMu sync.Mutex
	curTime := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}

	store := &memTokenStore{}
	store.save(Token{
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		// ExpiresAt intentionally zero to verify validation backfills and refreshes when low
	})

	var validated atomic.Int32
	refreshedCh := make(chan string, 2)

	mgr := NewTokenManager(Config{
		Name:             "Test",
		RefreshMargin:    15 * time.Minute,
		CheckInterval:    15 * time.Millisecond,
		ValidateInterval: 30 * time.Millisecond,
		Now:              nowFn,
		Load:             store.load,
		Clear:            store.clear,
		Validate: func(_ context.Context, accessToken string) (ValidationResult, error) {
			validated.Add(1)
			return ValidationResult{
				Valid:     true,
				ExpiresIn: 5 * time.Minute, // below 15m margin -> triggers immediate refresh
			}, nil
		},
		UpdateExpiry: func(exp time.Time) error {
			tok, _ := store.load()
			tok.ExpiresAt = exp
			store.save(tok)
			return nil
		},
		Refresh: func(_ context.Context, _ string) (Token, error) {
			next := Token{
				AccessToken:  "access-validated-refreshed",
				RefreshToken: "refresh-2",
				ExpiresAt:    nowFn().Add(4 * time.Hour),
			}
			store.save(next)
			select {
			case refreshedCh <- next.AccessToken:
			default:
			}
			return next, nil
		},
	})

	mgr.StartBackgroundRefresh()
	defer mgr.StopBackgroundRefresh()

	nowMu.Lock()
	curTime = curTime.Add(1 * time.Hour)
	nowMu.Unlock()

	select {
	case tok := <-refreshedCh:
		if tok != "access-validated-refreshed" {
			t.Fatalf("expected access-validated-refreshed, got %q", tok)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for validation-triggered refresh (validated=%d)", validated.Load())
	}
}
