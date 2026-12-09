package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/platform/oauth"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

const (
	DefaultTwitchClientID       = "7i52sdpwfxk26fdt672bsoxcoaenno"
	DefaultTwitchDeviceEndpoint = "https://id.twitch.tv/oauth2/device"
	DefaultTwitchTokenEndpoint  = "https://id.twitch.tv/oauth2/token"

	SecretTwitchAccessToken  = "twitch_access_token"
	SecretTwitchRefreshToken = "twitch_refresh_token"
	SecretTwitchTokenExpiry  = "twitch_token_expiry"
	SecretTwitchUserID       = "twitch_user_id"
	SecretTwitchUserLogin    = "twitch_user_login"
	SecretTwitchDisplayName  = "twitch_display_name"
	SecretTwitchScopes       = "twitch_scopes"

	twitchRefreshMargin   = 15 * time.Minute
	twitchCheckInterval   = 5 * time.Minute
	twitchValidateInterval = 55 * time.Minute
)

// BotWriteTwitchScopes are additional OAuth scopes needed by Bot Automation outbound actions.
var BotWriteTwitchScopes = []string{
	"user:write:chat",
	"user:manage:whispers",
	"moderator:manage:announcements",
	"moderator:manage:shoutouts",
	"moderator:manage:warnings",
	"channel:manage:redemptions",
	"clips:edit",
	"channel:manage:broadcast",
	"moderator:manage:chat_settings",
	"moderator:manage:shield_mode",
	"channel:edit:commercial",
	"channel:manage:raids",
	"channel:manage:polls",
	"channel:manage:predictions",
	"channel:manage:moderators",
	"channel:manage:vips",
}

// RequiredScopesForAction returns the Twitch OAuth scopes required to execute a Twitch bot platform action.
func RequiredScopesForAction(operation string) []string {
	switch strings.ToLower(strings.TrimSpace(operation)) {
	case "shoutout":
		return []string{"moderator:manage:shoutouts"}
	case "announcement":
		return []string{"moderator:manage:announcements"}
	case "create_clip":
		return []string{"clips:edit"}
	case "stream_marker", "update_channel_info", "add_channel_tag", "remove_channel_tag":
		return []string{"channel:manage:broadcast"}
	case "toggle_reward", "toggle_reward_group", "update_reward":
		return []string{"channel:manage:redemptions"}
	case "clear_chat":
		return []string{"moderator:manage:chat_messages"}
	case "chat_mode":
		return []string{"moderator:manage:chat_settings"}
	case "shield_mode":
		return []string{"moderator:manage:shield_mode"}
	case "commercial":
		return []string{"channel:edit:commercial"}
	case "raid":
		return []string{"channel:manage:raids"}
	case "follow_age", "follower_count":
		return []string{"moderator:read:followers"}
	case "random_users", "present_user":
		return []string{"moderator:read:chatters"}
	case "add_blocked_term":
		return []string{"moderator:manage:blocked_terms"}
	case "create_poll", "end_poll":
		return []string{"channel:manage:polls"}
	case "create_prediction", "end_prediction":
		return []string{"channel:manage:predictions"}
	case "whisper":
		return []string{"user:manage:whispers"}
	case "warn_user":
		return []string{"moderator:manage:warnings"}
	case "add_moderator", "remove_moderator":
		return []string{"channel:manage:moderators"}
	case "add_vip", "remove_vip", "list_vips":
		return []string{"channel:manage:vips"}
	default: // "lookup_user", "broadcaster_info", "get_clips", "viewer_count", "team_info", and read-only ops
		return nil
	}
}

// BotAccountTwitchScopes lists permissions requested for the optional secondary Twitch Bot account
// (excludes broadcaster-only / Affiliate scopes such as commercials, raids, polls, predictions, or Channel Points rewards).
var BotAccountTwitchScopes = []string{
	"user:read:chat",
	"user:write:chat",
	"user:manage:whispers",
	"moderator:manage:announcements",
	"moderator:manage:shoutouts",
	"moderator:manage:chat_messages",
	"moderator:manage:chat_settings",
	"moderator:manage:shield_mode",
	"moderator:manage:banned_users",
	"moderator:manage:warnings",
}

// DefaultTwitchScopes contains the required permissions for stream chat reading, alerts, moderation, and bot automation.
var DefaultTwitchScopes = []string{
	"user:read:chat",
	"user:write:chat",
	"user:manage:whispers",
	"bits:read",
	"channel:read:subscriptions",
	"channel:read:redemptions",
	"channel:manage:redemptions",
	"channel:manage:broadcast",
	"channel:edit:commercial",
	"channel:manage:raids",
	"channel:manage:polls",
	"channel:manage:predictions",
	"channel:manage:moderators",
	"channel:manage:vips",
	"clips:edit",
	"moderator:read:chat_messages",
	"moderator:read:followers",
	"moderator:manage:chat_messages",
	"moderator:manage:chat_settings",
	"moderator:manage:shield_mode",
	"moderator:manage:banned_users",
	"moderator:manage:automod",
	"moderator:manage:announcements",
	"moderator:manage:shoutouts",
	"moderator:manage:warnings",
}

// DeviceCodeResponse holds the response from Twitch's device authorization endpoint.
type DeviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// TokenResponse represents the OAuth token response from Twitch.
type TokenResponse struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	ExpiresIn    int      `json:"expires_in"`
	TokenType    string   `json:"token_type"`
	Scope        []string `json:"scope"`
	Message      string   `json:"message,omitempty"`
	Status       int      `json:"status,omitempty"`
}

// OAuthManager manages the Device Code flow lifecycle, token refreshing, and secure storage.
type OAuthManager struct {
	mu               sync.RWMutex
	clientID         string
	prefix           string
	defaultScopes    []string
	deviceEndpoint   string
	tokenEndpoint    string
	validateEndpoint string
	helixBaseURL     string
	httpClient       *http.Client
	store            secrets.Store
	lifecycle        *oauth.TokenManager
}

// NewOAuthManager creates a new Twitch OAuthManager with the default broadcaster secret prefix ("twitch_").
func NewOAuthManager(clientID string, store secrets.Store) *OAuthManager {
	return NewOAuthManagerWithPrefix(clientID, store, "twitch_")
}

// NewBotOAuthManager creates a dedicated Twitch OAuthManager for sending chat as a separate bot account ("twitch_bot_").
func NewBotOAuthManager(clientID string, store secrets.Store) *OAuthManager {
	m := NewOAuthManagerWithPrefix(clientID, store, "twitch_bot_")
	m.mu.Lock()
	m.defaultScopes = slices.Clone(BotAccountTwitchScopes)
	m.mu.Unlock()
	return m
}

// NewOAuthManagerWithPrefix creates a Twitch OAuthManager storing credentials under keyPrefix + "<field>".
func NewOAuthManagerWithPrefix(clientID string, store secrets.Store, keyPrefix string) *OAuthManager {
	if clientID == "" {
		clientID = DefaultTwitchClientID
	}
	if keyPrefix == "" {
		keyPrefix = "twitch_"
	}
	if !strings.HasSuffix(keyPrefix, "_") {
		keyPrefix += "_"
	}
	name := "Twitch"
	defScopes := slices.Clone(DefaultTwitchScopes)
	if strings.Contains(strings.ToLower(keyPrefix), "bot") {
		name = "Twitch Bot"
		defScopes = slices.Clone(BotAccountTwitchScopes)
	}
	m := &OAuthManager{
		clientID:         clientID,
		prefix:           keyPrefix,
		defaultScopes:    defScopes,
		deviceEndpoint:   DefaultTwitchDeviceEndpoint,
		tokenEndpoint:    DefaultTwitchTokenEndpoint,
		validateEndpoint: DefaultOAuthValidateURL,
		helixBaseURL:     DefaultHelixBaseURL,
		httpClient:       &http.Client{Timeout: 15 * time.Second},
		store:            store,
	}
	m.lifecycle = oauth.NewTokenManager(oauth.Config{
		Name:             name,
		RefreshMargin:    twitchRefreshMargin,
		CheckInterval:    twitchCheckInterval,
		ValidateInterval: twitchValidateInterval,
		Load:             m.loadLifecycleToken,
		Clear:            m.clearStoredTokensOnly,
		Refresh:          m.refreshLifecycleToken,
		Validate:         m.validateLifecycleToken,
		UpdateExpiry:     m.updateStoredExpiry,
	})
	return m
}

func (m *OAuthManager) key(field string) string {
	p := m.prefix
	if p == "" {
		p = "twitch_"
	}
	return p + field
}

func (m *OAuthManager) loadLifecycleToken() (oauth.Token, error) {
	if m.store == nil {
		return oauth.Token{}, errors.New("no secret store configured")
	}
	accessTok, _ := m.store.Get(m.key("access_token"))
	refreshTok, _ := m.store.Get(m.key("refresh_token"))
	if accessTok == "" && refreshTok == "" {
		return oauth.Token{}, errors.New("no Twitch access token stored")
	}
	var expiresAt time.Time
	if expiryStr, err := m.store.Get(m.key("token_expiry")); err == nil && expiryStr != "" {
		if expUnix, parseErr := strconv.ParseInt(expiryStr, 10, 64); parseErr == nil && expUnix > 0 {
			expiresAt = time.Unix(expUnix, 0)
		}
	}
	return oauth.Token{
		AccessToken:  accessTok,
		RefreshToken: refreshTok,
		ExpiresAt:    expiresAt,
	}, nil
}

func (m *OAuthManager) clearStoredTokensOnly() error {
	if m.store == nil {
		return nil
	}
	_ = m.store.Delete(m.key("access_token"))
	_ = m.store.Delete(m.key("refresh_token"))
	_ = m.store.Delete(m.key("token_expiry"))
	_ = m.store.Delete(m.key("user_id"))
	_ = m.store.Delete(m.key("user_login"))
	_ = m.store.Delete(m.key("display_name"))
	_ = m.store.Delete(m.key("scopes"))
	return nil
}

func (m *OAuthManager) updateStoredExpiry(expiresAt time.Time) error {
	if m.store == nil || expiresAt.IsZero() {
		return nil
	}
	return m.store.Set(m.key("token_expiry"), strconv.FormatInt(expiresAt.Unix(), 10))
}

func (m *OAuthManager) refreshLifecycleToken(ctx context.Context, refreshToken string) (oauth.Token, error) {
	m.mu.RLock()
	endpoint := m.tokenEndpoint
	cID := m.clientID
	client := m.httpClient
	m.mu.RUnlock()

	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}

	formData := url.Values{
		"client_id":     {cID},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(formData.Encode()))
	if err != nil {
		return oauth.Token{}, fmt.Errorf("create refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		return oauth.Token{}, fmt.Errorf("refresh token request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		var errResp struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&errResp)
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
			return oauth.Token{}, &oauth.PermanentAuthError{
				StatusCode: resp.StatusCode,
				Message:    errResp.Message,
			}
		}
		return oauth.Token{}, fmt.Errorf("refresh failed (status %d): %s", resp.StatusCode, errResp.Message)
	}

	var tResp TokenResponse
	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return oauth.Token{}, fmt.Errorf("read refresh response: %w", err)
	}
	tResp, err = decodeTokenResponse(rawBody)
	if err != nil {
		return oauth.Token{}, fmt.Errorf("decode refresh response: %w", err)
	}
	if tResp.AccessToken == "" {
		return oauth.Token{}, errors.New("refresh response returned empty access token")
	}

	if err := m.SaveTokens(&tResp); err != nil {
		return oauth.Token{}, fmt.Errorf("save refreshed tokens: %w", err)
	}

	newRefresh := tResp.RefreshToken
	if newRefresh == "" {
		newRefresh = refreshToken
	}
	var expiresAt time.Time
	if tResp.ExpiresIn > 0 {
		expiresAt = time.Now().Add(time.Duration(tResp.ExpiresIn) * time.Second)
	}
	return oauth.Token{
		AccessToken:  tResp.AccessToken,
		RefreshToken: newRefresh,
		ExpiresAt:    expiresAt,
	}, nil
}

func (m *OAuthManager) validateLifecycleToken(ctx context.Context, accessToken string) (oauth.ValidationResult, error) {
	m.mu.RLock()
	validateURL := strings.TrimSpace(m.validateEndpoint)
	client := m.httpClient
	m.mu.RUnlock()

	if validateURL == "" {
		validateURL = DefaultOAuthValidateURL
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, validateURL, nil)
	if err != nil {
		return oauth.ValidationResult{}, err
	}
	req.Header.Set("Authorization", "OAuth "+accessToken)

	resp, err := client.Do(req)
	if err != nil {
		return oauth.ValidationResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized {
		return oauth.ValidationResult{Unauthorized: true}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return oauth.ValidationResult{}, fmt.Errorf("twitch /oauth2/validate HTTP %d", resp.StatusCode)
	}

	var valData struct {
		UserID    string `json:"user_id"`
		Login     string `json:"login"`
		ExpiresIn int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&valData); err != nil {
		return oauth.ValidationResult{}, err
	}

	if m.store != nil {
		if uid := strings.TrimSpace(valData.UserID); uid != "" {
			if existing, err := m.store.Get(m.key("user_id")); err != nil || strings.TrimSpace(existing) == "" {
				_ = m.store.Set(m.key("user_id"), uid)
			}
		}
		if login := strings.ToLower(strings.TrimSpace(valData.Login)); login != "" {
			if existing, err := m.store.Get(m.key("user_login")); err != nil || strings.TrimSpace(existing) == "" {
				_ = m.store.Set(m.key("user_login"), login)
			}
		}
	}

	var exp time.Duration
	if valData.ExpiresIn > 0 {
		exp = time.Duration(valData.ExpiresIn) * time.Second
	}
	return oauth.ValidationResult{
		Valid:     true,
		ExpiresIn: exp,
	}, nil
}

// TokenManager returns the shared OAuth token lifecycle manager.
func (m *OAuthManager) TokenManager() *oauth.TokenManager {
	return m.lifecycle
}

// StartBackgroundRefresh starts proactive background token refresh and hourly validation.
func (m *OAuthManager) StartBackgroundRefresh() {
	if m.lifecycle != nil {
		m.lifecycle.StartBackgroundRefresh()
	}
}

// StopBackgroundRefresh stops the background refresh loop.
func (m *OAuthManager) StopBackgroundRefresh() {
	if m.lifecycle != nil {
		m.lifecycle.StopBackgroundRefresh()
	}
}

// SetHelixBaseURL overrides the Helix API base URL (used in unit tests).
func (m *OAuthManager) SetHelixBaseURL(helixBaseURL string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if helixBaseURL != "" {
		m.helixBaseURL = strings.TrimRight(helixBaseURL, "/")
	}
}

// SetValidateEndpoint overrides the Twitch OAuth2 validate URL (used in unit tests).
func (m *OAuthManager) SetValidateEndpoint(validateEndpoint string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if validateEndpoint != "" {
		m.validateEndpoint = validateEndpoint
	}
}

// SetOnAuthChange registers a primary UI callback invoked whenever OAuth token state changes (e.g., revoked or cleared).
func (m *OAuthManager) SetOnAuthChange(fn func()) {
	if m.lifecycle != nil {
		m.lifecycle.SetOnAuthChange(fn)
	}
}

// AddOnAuthChange appends an additional internal callback invoked whenever OAuth token state changes.
func (m *OAuthManager) AddOnAuthChange(fn func()) {
	if m.lifecycle != nil {
		m.lifecycle.AddOnAuthChange(fn)
	}
}

// SetEndpoints overrides default endpoints (primarily used for unit testing).
func (m *OAuthManager) SetEndpoints(deviceEndpoint, tokenEndpoint string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deviceEndpoint = deviceEndpoint
	m.tokenEndpoint = tokenEndpoint
}

// SetHTTPClient sets a custom HTTP client (primarily for testing).
func (m *OAuthManager) SetHTTPClient(client *http.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.httpClient = client
}

// ClientID returns the configured Twitch client ID.
func (m *OAuthManager) ClientID() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.clientID
}

func decodeTokenResponse(body []byte) (TokenResponse, error) {
	var raw struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		ExpiresIn    int             `json:"expires_in"`
		TokenType    string          `json:"token_type"`
		Scope        json.RawMessage `json:"scope"`
		Message      string          `json:"message,omitempty"`
		Error        string          `json:"error,omitempty"`
		ErrorDesc    string          `json:"error_description,omitempty"`
		Status       int             `json:"status,omitempty"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return TokenResponse{}, err
	}
	var scopes []string
	if len(raw.Scope) > 0 && string(raw.Scope) != "null" {
		var arr []string
		if err := json.Unmarshal(raw.Scope, &arr); err == nil {
			scopes = arr
		} else {
			var str string
			if err := json.Unmarshal(raw.Scope, &str); err == nil {
				scopes = strings.Fields(str)
			}
		}
	}
	msg := raw.Message
	if msg == "" {
		switch {
		case raw.Error != "" && raw.ErrorDesc != "":
			msg = raw.Error + ": " + raw.ErrorDesc
		case raw.Error != "":
			msg = raw.Error
		default:
			msg = raw.ErrorDesc
		}
	}
	return TokenResponse{
		AccessToken:  raw.AccessToken,
		RefreshToken: raw.RefreshToken,
		ExpiresIn:    raw.ExpiresIn,
		TokenType:    raw.TokenType,
		Scope:        scopes,
		Message:      msg,
		Status:       raw.Status,
	}, nil
}

// RequestDeviceCode initiates the RFC 8628 Device Authorization flow with Twitch.
func (m *OAuthManager) RequestDeviceCode(ctx context.Context, scopes []string) (*DeviceCodeResponse, error) {
	m.mu.RLock()
	endpoint := m.deviceEndpoint
	cID := m.clientID
	client := m.httpClient
	defScopes := m.defaultScopes
	prefix := m.prefix
	m.mu.RUnlock()

	if len(scopes) == 0 {
		if len(defScopes) > 0 {
			scopes = defScopes
		} else {
			scopes = DefaultTwitchScopes
		}
	}

	formData := url.Values{
		"client_id": {cID},
		"scopes":    {strings.Join(scopes, " ")},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, fmt.Errorf("create device code request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[Twitch OAuth] RequestDeviceCode transport error (prefix=%s): %v", prefix, err)
		return nil, fmt.Errorf("execute device code request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		var errResp struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&errResp)
		log.Printf("[Twitch OAuth] RequestDeviceCode rejected (prefix=%s, status=%d): %s", prefix, resp.StatusCode, errResp.Message)
		return nil, fmt.Errorf("device code error (status %d): %s", resp.StatusCode, errResp.Message)
	}

	var dResp DeviceCodeResponse
	if err := json.NewDecoder(resp.Body).Decode(&dResp); err != nil {
		return nil, fmt.Errorf("decode device code response: %w", err)
	}

	if dResp.Interval <= 0 {
		dResp.Interval = 5
	}
	log.Printf("[Twitch OAuth] Device code issued (prefix=%s, scopes=%d, expires_in=%ds)", prefix, len(scopes), dResp.ExpiresIn)

	return &dResp, nil
}

// PollToken repeatedly polls the token endpoint until the user authorizes the device code,
// the code expires, or the context is cancelled.
func (m *OAuthManager) PollToken(ctx context.Context, deviceCode string, interval int) (*TokenResponse, error) {
	m.mu.RLock()
	endpoint := m.tokenEndpoint
	cID := m.clientID
	client := m.httpClient
	prefix := m.prefix
	m.mu.RUnlock()

	if interval <= 0 {
		interval = 5
	}
	pollDuration := time.Duration(interval) * time.Second

	formData := url.Values{
		"client_id":   {cID},
		"device_code": {deviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}

	ticker := time.NewTicker(pollDuration)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(formData.Encode()))
			if err != nil {
				return nil, fmt.Errorf("create token poll request: %w", err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

			resp, err := client.Do(req)
			if err != nil {
				log.Printf("[Twitch OAuth] PollToken transport error (prefix=%s): %v", prefix, err)
				return nil, fmt.Errorf("poll token request: %w", err)
			}

			rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			_ = resp.Body.Close()
			if readErr != nil {
				log.Printf("[Twitch OAuth] PollToken read error (prefix=%s, status=%d): %v", prefix, resp.StatusCode, readErr)
				continue
			}

			tResp, decodeErr := decodeTokenResponse(rawBody)
			if decodeErr != nil {
				log.Printf("[Twitch OAuth] PollToken decode error (prefix=%s, status=%d): %v", prefix, resp.StatusCode, decodeErr)
				if resp.StatusCode == http.StatusOK {
					return nil, fmt.Errorf("decode token poll response (status %d): %w", resp.StatusCode, decodeErr)
				}
				continue
			}

			if resp.StatusCode == http.StatusOK && tResp.AccessToken != "" {
				if err := m.SaveTokens(&tResp); err != nil {
					log.Printf("[Twitch OAuth] SaveTokens failed (prefix=%s): %v", prefix, err)
					return &tResp, fmt.Errorf("tokens received but failed to save: %w", err)
				}
				_, login, _, userErr := m.FetchAuthenticatedUser(ctx)
				if userErr != nil {
					log.Printf("[Twitch OAuth] Authorized (prefix=%s, scopes=%d), user lookup warning: %v", prefix, len(tResp.Scope), userErr)
				} else {
					log.Printf("[Twitch OAuth] Authorized (prefix=%s, user=%s, scopes=%d)", prefix, login, len(tResp.Scope))
				}
				if m.lifecycle != nil {
					m.lifecycle.NotifyAuthChange()
				}
				return &tResp, nil
			}

			msg := strings.ToLower(tResp.Message)
			switch {
			case strings.Contains(msg, "authorization_pending"):
				// Continue waiting
				continue
			case strings.Contains(msg, "slow_down"):
				// Increase interval by 5 seconds
				ticker.Reset(pollDuration + 5*time.Second)
				continue
			default:
				log.Printf("[Twitch OAuth] PollToken rejected (prefix=%s, status=%d): %s", prefix, resp.StatusCode, tResp.Message)
				return nil, fmt.Errorf("token poll failed (status %d): %s", resp.StatusCode, tResp.Message)
			}
		}
	}
}

// RefreshToken exchanges an existing refresh token for a fresh access token via serialized single-flight locking.
func (m *OAuthManager) RefreshToken(ctx context.Context, refreshToken string) (*TokenResponse, error) {
	tok, err := m.lifecycle.RefreshWithToken(ctx, refreshToken)
	if err != nil {
		return nil, err
	}
	expiresIn := 0
	if !tok.ExpiresAt.IsZero() {
		expiresIn = max(0, int(time.Until(tok.ExpiresAt).Seconds()))
	}
	return &TokenResponse{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		ExpiresIn:    expiresIn,
		TokenType:    "bearer",
		Scope:        m.StoredScopes(),
	}, nil
}

// SaveTokens stores access and refresh tokens into the configured secret store.
func (m *OAuthManager) SaveTokens(tokens *TokenResponse) error {
	if tokens == nil || tokens.AccessToken == "" {
		return errors.New("empty tokens cannot be saved")
	}

	if err := m.store.Set(m.key("access_token"), tokens.AccessToken); err != nil {
		return fmt.Errorf("save access token: %w", err)
	}

	if tokens.RefreshToken != "" {
		if err := m.store.Set(m.key("refresh_token"), tokens.RefreshToken); err != nil {
			return fmt.Errorf("save refresh token: %w", err)
		}
	}

	if tokens.ExpiresIn > 0 {
		expiryUnix := time.Now().Add(time.Duration(tokens.ExpiresIn) * time.Second).Unix()
		_ = m.store.Set(m.key("token_expiry"), strconv.FormatInt(expiryUnix, 10))
	} else {
		_ = m.store.Delete(m.key("token_expiry"))
	}

	if len(tokens.Scope) > 0 {
		_ = m.store.Set(m.key("scopes"), strings.Join(tokens.Scope, " "))
	}

	return nil
}

// StoredScopes returns the space-split list of granted scopes recorded for this Twitch session.
func (m *OAuthManager) StoredScopes() []string {
	if m.store == nil {
		return nil
	}
	raw, err := m.store.Get(m.key("scopes"))
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	return strings.Fields(strings.ToLower(raw))
}

// HasScope reports whether the authenticated session holds the requested Twitch OAuth scope.
func (m *OAuthManager) HasScope(scope string) bool {
	target := strings.ToLower(strings.TrimSpace(scope))
	if target == "" {
		return true
	}
	return slices.Contains(m.StoredScopes(), target)
}

// MissingScopes returns any required Twitch OAuth scopes not recorded in StoredScopes.
func (m *OAuthManager) MissingScopes(required []string) []string {
	if len(required) == 0 {
		return nil
	}
	granted := make(map[string]bool)
	for _, s := range m.StoredScopes() {
		granted[s] = true
	}
	var missing []string
	for _, r := range required {
		clean := strings.ToLower(strings.TrimSpace(r))
		if clean != "" && !granted[clean] {
			missing = append(missing, clean)
		}
	}
	return missing
}

// GetValidAccessToken returns a valid access token, automatically refreshing if expired or expiring within 15 minutes.
func (m *OAuthManager) GetValidAccessToken(ctx context.Context) (string, error) {
	return m.lifecycle.GetValidAccessToken(ctx)
}

// HasToken returns true if an access or refresh token exists in the secret store.
func (m *OAuthManager) HasToken() bool {
	return m.lifecycle.HasToken()
}

// ClearTokens removes stored Twitch tokens and user identity from the secret store.
func (m *OAuthManager) ClearTokens() error {
	return m.lifecycle.Clear()
}

// HandleUnauthorized is called when a Twitch Helix API or EventSub call receives HTTP 401.
// It attempts a single serialized token refresh if a refresh token is stored; only permanent OAuth rejections
// clear stored tokens, while transient errors preserve them.
func (m *OAuthManager) HandleUnauthorized(ctx context.Context) (string, error) {
	return m.lifecycle.HandleUnauthorized(ctx, "")
}

// HandleUnauthorizedToken handles an HTTP 401 for failedToken, skipping duplicate refreshes
// if another caller already rotated away from failedToken.
func (m *OAuthManager) HandleUnauthorizedToken(ctx context.Context, failedToken string) (string, error) {
	return m.lifecycle.HandleUnauthorized(ctx, failedToken)
}

// StoredUser returns the cached authenticated Twitch user identity (userID, login, displayName) from the secret store.
func (m *OAuthManager) StoredUser() (userID, login, displayName string) {
	if m.store == nil {
		return "", "", ""
	}
	uid, _ := m.store.Get(m.key("user_id"))
	ulog, _ := m.store.Get(m.key("user_login"))
	udisp, _ := m.store.Get(m.key("display_name"))
	return strings.TrimSpace(uid), strings.TrimSpace(ulog), strings.TrimSpace(udisp)
}

// FetchAuthenticatedUser queries GET /helix/users to resolve and persist the authenticated Twitch user's ID, login, and display name.
func (m *OAuthManager) FetchAuthenticatedUser(ctx context.Context) (userID, login, displayName string, err error) {
	token, err := m.GetValidAccessToken(ctx)
	if err != nil || token == "" {
		return "", "", "", err
	}

	m.mu.RLock()
	helixBase := strings.TrimRight(m.helixBaseURL, "/")
	cID := m.clientID
	client := m.httpClient
	m.mu.RUnlock()

	if helixBase == "" {
		helixBase = DefaultHelixBaseURL
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}

	doRequest := func(tok string) (*http.Response, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, helixBase+"/users", nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", cID)
		return client.Do(req)
	}

	resp, err := doRequest(token)
	if err != nil {
		return "", "", "", err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		newTok, refErr := m.HandleUnauthorizedToken(ctx, token)
		if refErr != nil || newTok == "" {
			return "", "", "", errors.New("twitch /helix/users HTTP 401 unauthorized")
		}
		resp, err = doRequest(newTok)
		if err != nil {
			return "", "", "", err
		}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized {
		return "", "", "", errors.New("twitch /helix/users HTTP 401 unauthorized")
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf("twitch /helix/users HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Data []struct {
			ID          string `json:"id"`
			Login       string `json:"login"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", "", "", err
	}
	if len(parsed.Data) == 0 {
		return "", "", "", errors.New("no twitch user returned from /helix/users")
	}

	userID = strings.TrimSpace(parsed.Data[0].ID)
	login = strings.ToLower(strings.TrimSpace(parsed.Data[0].Login))
	displayName = strings.TrimSpace(parsed.Data[0].DisplayName)
	if displayName == "" {
		displayName = login
	}

	if m.store != nil {
		_ = m.store.Set(m.key("user_id"), userID)
		_ = m.store.Set(m.key("user_login"), login)
		_ = m.store.Set(m.key("display_name"), displayName)
	}
	return userID, login, displayName, nil
}
