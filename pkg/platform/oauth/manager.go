package oauth

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultRefreshMargin   = 15 * time.Minute
	defaultCheckInterval   = 5 * time.Minute
	defaultMinRetryBackoff = 15 * time.Second
	defaultMaxRetryBackoff = 15 * time.Minute
	minUsableTokenBuffer   = 5 * time.Second
)

// Token represents the minimal credential fields managed across OAuth refresh lifecycles.
type Token struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
}

// PermanentAuthError indicates that the OAuth provider permanently rejected the credential
// (e.g. HTTP 400/401 invalid_grant or revoked refresh token) and stored credentials should be cleared.
type PermanentAuthError struct {
	StatusCode int
	Message    string
	Err        error
}

func (e *PermanentAuthError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" && e.Err != nil {
		return fmt.Sprintf("permanent oauth error (status %d): %s: %v", e.StatusCode, e.Message, e.Err)
	}
	if e.Message != "" {
		return fmt.Sprintf("permanent oauth error (status %d): %s", e.StatusCode, e.Message)
	}
	if e.Err != nil {
		return fmt.Sprintf("permanent oauth error (status %d): %v", e.StatusCode, e.Err)
	}
	return fmt.Sprintf("permanent oauth error (status %d)", e.StatusCode)
}

func (e *PermanentAuthError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// IsPermanentAuthError reports whether err (or any wrapped error) is a PermanentAuthError.
func IsPermanentAuthError(err error) bool {
	var perm *PermanentAuthError
	return errors.As(err, &perm)
}

// ValidationResult describes the outcome of an optional token validation check (e.g. Twitch /oauth2/validate).
type ValidationResult struct {
	Valid        bool
	ExpiresIn    time.Duration
	Unauthorized bool
}

// Config configures a TokenManager for a specific platform OAuth provider.
type Config struct {
	Name             string
	RefreshMargin    time.Duration
	CheckInterval    time.Duration
	ValidateInterval time.Duration
	MinRetryBackoff  time.Duration
	MaxRetryBackoff  time.Duration
	Now              func() time.Time

	Load         func() (Token, error)
	Clear        func() error
	Refresh      func(ctx context.Context, refreshToken string) (Token, error)
	Validate     func(ctx context.Context, accessToken string) (ValidationResult, error)
	UpdateExpiry func(expiresAt time.Time) error
}

// TokenManager provides serialized single-flight token refresh, transient-failure preservation,
// stale-401 deduplication, auth-change listener fan-out, and proactive background refresh/validation.
type TokenManager struct {
	cfg Config

	refreshMu sync.Mutex

	cbMu                sync.RWMutex
	primaryOnAuthChange func()
	extraOnAuthChange   []func()

	bgMu     sync.Mutex
	bgCancel context.CancelFunc
	bgDone   chan struct{}

	valMu         sync.Mutex
	lastValidated time.Time
}

// NewTokenManager creates a new TokenManager with sensible defaults applied to cfg.
func NewTokenManager(cfg Config) *TokenManager {
	if strings.TrimSpace(cfg.Name) == "" {
		cfg.Name = "OAuth"
	}
	if cfg.RefreshMargin <= 0 {
		cfg.RefreshMargin = defaultRefreshMargin
	}
	if cfg.CheckInterval <= 0 {
		cfg.CheckInterval = defaultCheckInterval
	}
	if cfg.MinRetryBackoff <= 0 {
		cfg.MinRetryBackoff = defaultMinRetryBackoff
	}
	if cfg.MaxRetryBackoff <= 0 {
		cfg.MaxRetryBackoff = defaultMaxRetryBackoff
	}
	if cfg.MaxRetryBackoff < cfg.MinRetryBackoff {
		cfg.MaxRetryBackoff = cfg.MinRetryBackoff
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &TokenManager{
		cfg: cfg,
	}
}

func (m *TokenManager) now() time.Time {
	if m.cfg.Now != nil {
		return m.cfg.Now()
	}
	return time.Now()
}

func (m *TokenManager) intervals() (checkInterval, validateInterval, refreshMargin, minBackoff, maxBackoff time.Duration) {
	m.valMu.Lock()
	checkInterval = m.cfg.CheckInterval
	validateInterval = m.cfg.ValidateInterval
	refreshMargin = m.cfg.RefreshMargin
	minBackoff = m.cfg.MinRetryBackoff
	maxBackoff = m.cfg.MaxRetryBackoff
	m.valMu.Unlock()
	return
}

// SetRefreshIntervals overrides timing intervals (primarily for deterministic unit testing).
func (m *TokenManager) SetRefreshIntervals(checkInterval, validateInterval, refreshMargin time.Duration) {
	m.valMu.Lock()
	if checkInterval > 0 {
		m.cfg.CheckInterval = checkInterval
	}
	if validateInterval >= 0 {
		m.cfg.ValidateInterval = validateInterval
	}
	if refreshMargin > 0 {
		m.cfg.RefreshMargin = refreshMargin
	}
	m.valMu.Unlock()
}

// SetRetryBackoff overrides retry backoff bounds (primarily for deterministic unit testing).
func (m *TokenManager) SetRetryBackoff(minBackoff, maxBackoff time.Duration) {
	m.valMu.Lock()
	if minBackoff > 0 {
		m.cfg.MinRetryBackoff = minBackoff
	}
	if maxBackoff > 0 {
		m.cfg.MaxRetryBackoff = maxBackoff
	}
	if m.cfg.MaxRetryBackoff < m.cfg.MinRetryBackoff {
		m.cfg.MaxRetryBackoff = m.cfg.MinRetryBackoff
	}
	m.valMu.Unlock()
}

// SetOnAuthChange sets the primary auth-change callback (typically owned by the UI tab)
// without clearing internal listeners registered via AddOnAuthChange.
func (m *TokenManager) SetOnAuthChange(fn func()) {
	m.cbMu.Lock()
	m.primaryOnAuthChange = fn
	m.cbMu.Unlock()
}

// AddOnAuthChange appends an additional auth-change callback (typically owned by Session/connectors)
// that is preserved even if SetOnAuthChange is called later.
func (m *TokenManager) AddOnAuthChange(fn func()) {
	if fn == nil {
		return
	}
	m.cbMu.Lock()
	m.extraOnAuthChange = append(m.extraOnAuthChange, fn)
	m.cbMu.Unlock()
}

// NotifyAuthChange invokes all registered auth-change callbacks outside internal locks.
func (m *TokenManager) NotifyAuthChange() {
	m.cbMu.RLock()
	primary := m.primaryOnAuthChange
	extras := slices.Clone(m.extraOnAuthChange)
	m.cbMu.RUnlock()

	if primary != nil {
		primary()
	}
	for _, fn := range extras {
		if fn != nil {
			fn()
		}
	}
}

// HasToken reports whether a non-empty access or refresh token is currently stored.
func (m *TokenManager) HasToken() bool {
	if m.cfg.Load == nil {
		return false
	}
	tok, err := m.cfg.Load()
	return err == nil && (tok.AccessToken != "" || tok.RefreshToken != "")
}

// Clear removes stored credentials under refreshMu and notifies auth-change listeners.
func (m *TokenManager) Clear() error {
	m.refreshMu.Lock()
	var err error
	if m.cfg.Clear != nil {
		err = m.cfg.Clear()
	}
	m.refreshMu.Unlock()

	m.NotifyAuthChange()
	return err
}

func (m *TokenManager) needsProactiveRefresh(tok Token, now time.Time, margin time.Duration) bool {
	if tok.AccessToken == "" {
		return true
	}
	if tok.ExpiresAt.IsZero() {
		return false
	}
	return tok.ExpiresAt.Sub(now) <= margin
}

// GetValidAccessToken returns a valid access token, automatically refreshing under single-flight
// locking when missing or expiring within RefreshMargin.
func (m *TokenManager) GetValidAccessToken(ctx context.Context) (string, error) {
	if m.cfg.Load == nil {
		return "", fmt.Errorf("%s OAuth load handler not configured", m.cfg.Name)
	}

	_, _, margin, _, _ := m.intervals()
	now := m.now()

	tok, err := m.cfg.Load()
	if err != nil || (tok.AccessToken == "" && tok.RefreshToken == "") {
		return "", fmt.Errorf("no %s access token stored; OAuth connection required", m.cfg.Name)
	}

	if tok.AccessToken != "" && !m.needsProactiveRefresh(tok, now, margin) {
		return tok.AccessToken, nil
	}

	m.refreshMu.Lock()
	// Re-load under refreshMu in case another goroutine already completed a refresh.
	now = m.now()
	tok, err = m.cfg.Load()
	if err != nil || (tok.AccessToken == "" && tok.RefreshToken == "") {
		m.refreshMu.Unlock()
		return "", fmt.Errorf("no %s access token stored; OAuth connection required", m.cfg.Name)
	}

	if tok.AccessToken != "" && !m.needsProactiveRefresh(tok, now, margin) {
		m.refreshMu.Unlock()
		return tok.AccessToken, nil
	}

	if strings.TrimSpace(tok.RefreshToken) == "" {
		m.refreshMu.Unlock()
		if tok.AccessToken != "" && (tok.ExpiresAt.IsZero() || tok.ExpiresAt.After(now)) {
			return tok.AccessToken, nil
		}
		return "", fmt.Errorf("%s OAuth token expired and no refresh token available", m.cfg.Name)
	}

	refreshed, cleared, refErr := m.refreshUnderLock(ctx, tok.RefreshToken)
	m.refreshMu.Unlock()

	if cleared {
		m.NotifyAuthChange()
	}

	if refErr == nil && refreshed.AccessToken != "" {
		return refreshed.AccessToken, nil
	}

	// If proactive refresh failed transiently while the current access token still has usable life,
	// return the still-valid token instead of failing the caller.
	if refErr != nil && !IsPermanentAuthError(refErr) && tok.AccessToken != "" && tok.ExpiresAt.After(now.Add(minUsableTokenBuffer)) {
		return tok.AccessToken, nil
	}

	if refErr != nil {
		return "", refErr
	}
	return "", fmt.Errorf("%s token refresh returned empty access token", m.cfg.Name)
}

// RefreshWithToken exchanges refreshToken for a new token under refreshMu, deduplicating against
// concurrent refreshes that already rotated the refresh token.
func (m *TokenManager) RefreshWithToken(ctx context.Context, refreshToken string) (Token, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return Token{}, fmt.Errorf("%s refresh token is empty", m.cfg.Name)
	}
	_, _, margin, _, _ := m.intervals()

	m.refreshMu.Lock()
	if m.cfg.Load != nil {
		if current, err := m.cfg.Load(); err == nil &&
			current.RefreshToken != "" &&
			current.RefreshToken != refreshToken &&
			current.AccessToken != "" &&
			!current.ExpiresAt.IsZero() &&
			current.ExpiresAt.Sub(m.now()) > margin {
			m.refreshMu.Unlock()
			return current, nil
		}
	}

	refreshed, cleared, err := m.refreshUnderLock(ctx, refreshToken)
	m.refreshMu.Unlock()

	if cleared {
		m.NotifyAuthChange()
	}
	return refreshed, err
}

// HandleUnauthorized handles an HTTP 401 response for failedAccessToken.
// If a concurrent caller already rotated away from failedAccessToken, it returns the newer token
// without refreshing again. Transient refresh errors preserve stored credentials.
func (m *TokenManager) HandleUnauthorized(ctx context.Context, failedAccessToken string) (string, error) {
	if m.cfg.Load == nil {
		return "", fmt.Errorf("%s OAuth load handler not configured", m.cfg.Name)
	}

	m.refreshMu.Lock()
	current, err := m.cfg.Load()
	if err != nil || (current.AccessToken == "" && current.RefreshToken == "") {
		m.refreshMu.Unlock()
		return "", fmt.Errorf("%s oauth session not connected", m.cfg.Name)
	}

	// Stale-401 deduplication: another goroutine already rotated the token.
	if failedAccessToken != "" && current.AccessToken != "" && current.AccessToken != failedAccessToken {
		m.refreshMu.Unlock()
		return current.AccessToken, nil
	}

	if strings.TrimSpace(current.RefreshToken) == "" {
		if m.cfg.Clear != nil {
			_ = m.cfg.Clear()
		}
		m.refreshMu.Unlock()
		m.NotifyAuthChange()
		return "", &PermanentAuthError{
			StatusCode: 401,
			Message:    m.cfg.Name + " oauth session expired and no refresh token available",
		}
	}

	refreshed, cleared, refErr := m.refreshUnderLock(ctx, current.RefreshToken)
	m.refreshMu.Unlock()

	if cleared {
		m.NotifyAuthChange()
	}
	if refErr != nil {
		return "", refErr
	}
	if refreshed.AccessToken == "" {
		return "", fmt.Errorf("%s token refresh returned empty access token", m.cfg.Name)
	}
	return refreshed.AccessToken, nil
}

func (m *TokenManager) refreshUnderLock(ctx context.Context, refreshToken string) (tok Token, cleared bool, err error) {
	if m.cfg.Refresh == nil {
		return Token{}, false, fmt.Errorf("%s OAuth refresh handler not configured", m.cfg.Name)
	}

	tok, err = m.cfg.Refresh(ctx, refreshToken)
	if err == nil {
		now := m.now()
		m.valMu.Lock()
		m.lastValidated = now
		m.valMu.Unlock()
		if !tok.ExpiresAt.IsZero() {
			log.Printf("[%s OAuth] Token refreshed successfully (expires in %s)", m.cfg.Name, tok.ExpiresAt.Sub(now).Round(time.Second))
		} else {
			log.Printf("[%s OAuth] Token refreshed successfully", m.cfg.Name)
		}
		return tok, false, nil
	}

	if IsPermanentAuthError(err) {
		log.Printf("[%s OAuth] Refresh rejected permanently (%v); clearing stored credentials", m.cfg.Name, err)
		if m.cfg.Clear != nil {
			_ = m.cfg.Clear()
		}
		return Token{}, true, err
	}

	log.Printf("[%s OAuth] Transient refresh error (keeping stored credentials): %v", m.cfg.Name, err)
	return Token{}, false, err
}

// StartBackgroundRefresh launches the background token refresh and validation loop (idempotent).
func (m *TokenManager) StartBackgroundRefresh() {
	m.bgMu.Lock()
	if m.bgCancel != nil {
		m.bgMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.bgCancel = cancel
	m.bgDone = done
	m.bgMu.Unlock()

	m.valMu.Lock()
	m.lastValidated = m.now()
	m.valMu.Unlock()

	go m.runBackgroundLoop(ctx, done)
}

// StopBackgroundRefresh stops the background refresh loop and waits for it to exit.
func (m *TokenManager) StopBackgroundRefresh() {
	m.bgMu.Lock()
	cancel := m.bgCancel
	done := m.bgDone
	m.bgCancel = nil
	m.bgDone = nil
	m.bgMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (m *TokenManager) runBackgroundLoop(ctx context.Context, done chan struct{}) {
	defer close(done)

	var backoff time.Duration
	var nextRetryAt time.Time

	advanceBackoff := func(now time.Time, minB, maxB time.Duration) {
		if backoff <= 0 {
			backoff = minB
		} else {
			backoff *= 2
			if backoff > maxB {
				backoff = maxB
			}
		}
		nextRetryAt = now.Add(backoff)
	}
	resetBackoff := func() {
		backoff = 0
		nextRetryAt = time.Time{}
	}

	// Startup check: only perform network I/O if a stored token already needs immediate refresh.
	if m.cfg.Load != nil {
		_, _, margin, minB, maxB := m.intervals()
		now := m.now()
		if tok, err := m.cfg.Load(); err == nil && tok.RefreshToken != "" &&
			(tok.AccessToken == "" || (!tok.ExpiresAt.IsZero() && tok.ExpiresAt.Sub(now) <= margin)) {
			if _, refErr := m.GetValidAccessToken(ctx); refErr != nil && !IsPermanentAuthError(refErr) && ctx.Err() == nil {
				advanceBackoff(now, minB, maxB)
			}
		}
	}

	checkInterval, _, _, _, _ := m.intervals()
	if checkInterval <= 0 {
		checkInterval = defaultCheckInterval
	}
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		if ctx.Err() != nil {
			return
		}
		if m.cfg.Load == nil {
			continue
		}

		_, validateInterval, margin, minB, maxB := m.intervals()
		now := m.now()

		if !nextRetryAt.IsZero() && now.Before(nextRetryAt) {
			continue
		}

		tok, err := m.cfg.Load()
		if err != nil || (tok.AccessToken == "" && tok.RefreshToken == "") {
			resetBackoff()
			continue
		}

		if tok.RefreshToken != "" && (tok.AccessToken == "" || (!tok.ExpiresAt.IsZero() && tok.ExpiresAt.Sub(now) <= margin)) {
			if _, refErr := m.GetValidAccessToken(ctx); refErr != nil {
				if IsPermanentAuthError(refErr) {
					resetBackoff()
				} else if ctx.Err() == nil {
					advanceBackoff(now, minB, maxB)
				}
			} else {
				resetBackoff()
			}
			continue
		}

		if m.cfg.Validate != nil && validateInterval > 0 && tok.AccessToken != "" {
			m.valMu.Lock()
			lastVal := m.lastValidated
			m.valMu.Unlock()

			if now.Sub(lastVal) >= validateInterval || tok.ExpiresAt.IsZero() {
				res, valErr := m.cfg.Validate(ctx, tok.AccessToken)
				if valErr != nil {
					if ctx.Err() == nil {
						log.Printf("[%s OAuth] Background validation error (keeping stored credentials): %v", m.cfg.Name, valErr)
						advanceBackoff(now, minB, maxB)
					}
					continue
				}

				if res.Unauthorized {
					if _, unauthErr := m.HandleUnauthorized(ctx, tok.AccessToken); unauthErr != nil {
						if IsPermanentAuthError(unauthErr) {
							resetBackoff()
						} else if ctx.Err() == nil {
							advanceBackoff(now, minB, maxB)
						}
					} else {
						resetBackoff()
					}
					continue
				}

				if res.Valid {
					resetBackoff()
					m.valMu.Lock()
					m.lastValidated = now
					m.valMu.Unlock()

					if res.ExpiresIn > 0 {
						if m.cfg.UpdateExpiry != nil {
							_ = m.cfg.UpdateExpiry(now.Add(res.ExpiresIn))
						}
						if res.ExpiresIn <= margin && tok.RefreshToken != "" {
							if _, refErr := m.RefreshWithToken(ctx, tok.RefreshToken); refErr != nil {
								if !IsPermanentAuthError(refErr) && ctx.Err() == nil {
									advanceBackoff(now, minB, maxB)
								}
							}
						}
					}
				}
			}
		}
	}
}
