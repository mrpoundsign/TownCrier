package twitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// SetBotOAuthManager binds an optional secondary OAuthManager ("twitch_bot_") used when sending chat messages.
func (c *Connector) SetBotOAuthManager(oauth *OAuthManager) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.botOAuth = oauth
}

// BotOAuthManager returns the bound secondary bot OAuthManager, if any.
func (c *Connector) BotOAuthManager() *OAuthManager {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.botOAuth
}

func normalizeSendAs(sendAs string) string {
	switch strings.ToLower(strings.TrimSpace(sendAs)) {
	case "bot":
		return "bot"
	case "broadcaster", "main", "primary":
		return "broadcaster"
	default:
		return "auto"
	}
}

type helixContext struct {
	httpClient    *http.Client
	helixBase     string
	clientID      string
	token         string
	actorID       string
	broadcasterID string
	oauth         *OAuthManager
	usedBot       bool
}

func doHelixRequestWithRetry(
	ctx context.Context,
	httpClient *http.Client,
	oauthMgr *OAuthManager,
	token string,
	buildReq func(tok string) (*http.Request, error),
) (*http.Response, string, error) {
	req, err := buildReq(token)
	if err != nil {
		return nil, token, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, token, err
	}
	if resp.StatusCode == http.StatusUnauthorized && oauthMgr != nil {
		newTok, refErr := oauthMgr.HandleUnauthorizedToken(ctx, token)
		if refErr == nil && newTok != "" {
			_ = resp.Body.Close()
			retryReq, reqErr := buildReq(newTok)
			if reqErr != nil {
				return nil, newTok, reqErr
			}
			retryResp, retryErr := httpClient.Do(retryReq)
			if retryErr != nil {
				return nil, newTok, retryErr
			}
			return retryResp, newTok, nil
		}
	}
	return resp, token, nil
}

func (c *Connector) resolveWriteContextAs(ctx context.Context, sendAs string) (helixContext, error) {
	mode := normalizeSendAs(sendAs)

	c.mu.Lock()
	primary := c.oauth
	bot := c.botOAuth
	httpClient := c.httpClient
	helixBase := strings.TrimRight(c.helixBaseURL, "/")
	channel := c.channel
	c.mu.Unlock()

	if channel == "" {
		return helixContext{}, errors.New("no active Twitch channel configured")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	if helixBase == "" {
		helixBase = DefaultHelixBaseURL
	}

	var activeOAuth *OAuthManager
	usedBot := false
	switch mode {
	case "bot":
		if bot == nil || !bot.HasToken() {
			return helixContext{}, errors.New("secondary Twitch bot OAuth account not connected")
		}
		activeOAuth = bot
		usedBot = true
	case "broadcaster":
		if primary == nil || !primary.HasToken() {
			return helixContext{}, errors.New("broadcaster Twitch OAuth not connected")
		}
		activeOAuth = primary
	default: // "auto"
		switch {
		case bot != nil && bot.HasToken():
			activeOAuth = bot
			usedBot = true
		case primary != nil && primary.HasToken():
			activeOAuth = primary
		default:
			return helixContext{}, errors.New("twitch OAuth not connected")
		}
	}

	token, err := activeOAuth.GetValidAccessToken(ctx)
	if err != nil || token == "" {
		return helixContext{usedBot: usedBot}, fmt.Errorf("twitch access token error: %w", err)
	}
	clientID := activeOAuth.ClientID()
	if clientID == "" {
		clientID = DefaultTwitchClientID
	}

	senderID, _, sErr := c.resolveUserIDFromToken(ctx, activeOAuth)
	var broadcasterID string
	if primary != nil && primary.HasToken() {
		if pTok, pErr := primary.GetValidAccessToken(ctx); pErr == nil && pTok != "" {
			if _, bID, bErr := c.resolveEventSubUserIDs(ctx, pTok, channel); bErr == nil && bID != "" {
				broadcasterID = bID
			}
		}
	}
	if broadcasterID == "" {
		if _, bID, bErr := c.resolveEventSubUserIDs(ctx, token, channel); bErr == nil && bID != "" {
			broadcasterID = bID
		}
	}
	if sErr == nil && senderID != "" && broadcasterID != "" {
		return helixContext{
			httpClient:    httpClient,
			helixBase:     helixBase,
			clientID:      clientID,
			token:         token,
			actorID:       senderID,
			broadcasterID: broadcasterID,
			oauth:         activeOAuth,
			usedBot:       usedBot,
		}, nil
	}
	senderID, broadcasterID, err = c.resolveEventSubUserIDs(ctx, token, channel)
	if err != nil {
		return helixContext{usedBot: usedBot}, err
	}
	return helixContext{
		httpClient:    httpClient,
		helixBase:     helixBase,
		clientID:      clientID,
		token:         token,
		actorID:       senderID,
		broadcasterID: broadcasterID,
		oauth:         activeOAuth,
		usedBot:       usedBot,
	}, nil
}

func (c *Connector) resolveUserIDFromToken(ctx context.Context, oauth *OAuthManager) (string, string, error) {
	if oauth != nil {
		uid, login, _ := oauth.StoredUser()
		if uid != "" {
			return uid, login, nil
		}
		uid, login, _, err := oauth.FetchAuthenticatedUser(ctx)
		return uid, login, err
	}
	return "", "", errors.New("oauth manager nil")
}

func (c *Connector) resolveTwitchUserID(ctx context.Context, hctx helixContext, userID, login string) (string, string, error) {
	id, _, updatedTok, err := c.resolveTwitchUser(ctx, hctx, userID, login)
	return id, updatedTok, err
}

func (c *Connector) resolveTwitchUser(ctx context.Context, hctx helixContext, userID, login string) (id, resolvedLogin, updatedTok string, err error) {
	cleanID := strings.TrimSpace(userID)
	cleanLogin := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(login), "@")))
	if cleanID != "" {
		return cleanID, cleanLogin, hctx.token, nil
	}
	if cleanLogin == "" {
		return "", "", hctx.token, errors.New("target user ID or username is required")
	}

	uURL := fmt.Sprintf("%s/users?login=%s", hctx.helixBase, url.QueryEscape(cleanLogin))
	resp, updatedTok, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, uURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return "", "", updatedTok, err
	}
	defer func() { _ = resp.Body.Close() }()

	var uResp struct {
		Data []struct {
			ID          string `json:"id"`
			Login       string `json:"login"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&uResp)
	if resp.StatusCode == http.StatusOK && len(uResp.Data) > 0 && strings.TrimSpace(uResp.Data[0].ID) != "" {
		resLogin := strings.TrimSpace(uResp.Data[0].DisplayName)
		if resLogin == "" {
			resLogin = strings.TrimSpace(uResp.Data[0].Login)
		}
		if resLogin == "" {
			resLogin = cleanLogin
		}
		return strings.TrimSpace(uResp.Data[0].ID), resLogin, updatedTok, nil
	}
	if resp.StatusCode == http.StatusOK {
		return "", "", updatedTok, fmt.Errorf("twitch user %q not found", cleanLogin)
	}
	return "", "", updatedTok, fmt.Errorf("could not resolve Twitch user ID for %q (HTTP %d)", cleanLogin, resp.StatusCode)
}

func (c *Connector) resolveReadHelixContext(ctx context.Context) (helixContext, error) {
	c.mu.Lock()
	primary := c.oauth
	bot := c.botOAuth
	httpClient := c.httpClient
	helixBase := strings.TrimRight(c.helixBaseURL, "/")
	c.mu.Unlock()

	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	if helixBase == "" {
		helixBase = DefaultHelixBaseURL
	}

	var activeOAuth *OAuthManager
	switch {
	case primary != nil && primary.HasToken():
		activeOAuth = primary
	case bot != nil && bot.HasToken():
		activeOAuth = bot
	default:
		return helixContext{}, errors.New("twitch OAuth not connected")
	}

	token, err := activeOAuth.GetValidAccessToken(ctx)
	if err != nil || token == "" {
		return helixContext{}, fmt.Errorf("twitch access token error: %w", err)
	}
	clientID := activeOAuth.ClientID()
	if clientID == "" {
		clientID = DefaultTwitchClientID
	}
	return helixContext{
		httpClient: httpClient,
		helixBase:  helixBase,
		clientID:   clientID,
		token:      token,
		oauth:      activeOAuth,
	}, nil
}

func (c *Connector) storeUserLookupCache(key string, entry userLookupCacheEntry, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userLookupCache == nil {
		c.userLookupCache = make(map[string]userLookupCacheEntry)
	}
	if len(c.userLookupCache) >= maxUserLookupCacheEntries {
		for k, v := range c.userLookupCache {
			if !now.Before(v.expiresAt) {
				delete(c.userLookupCache, k)
			}
		}
		if len(c.userLookupCache) >= maxUserLookupCacheEntries {
			var oldestKey string
			var oldestTime time.Time
			for k, v := range c.userLookupCache {
				if oldestKey == "" || v.expiresAt.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.expiresAt
				}
			}
			if oldestKey != "" {
				delete(c.userLookupCache, oldestKey)
			}
		}
	}
	c.userLookupCache[key] = entry
}

// LookupUser queries Helix GET /users?login=... (with an in-memory TTL cache for hits and misses)
// to check whether a Twitch username exists and return its normalized profile metadata.
func (c *Connector) LookupUser(ctx context.Context, login string) (UserInfo, bool, error) {
	cleanLogin := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(login), "@")))
	if cleanLogin == "" {
		return UserInfo{}, false, nil
	}

	now := time.Now()
	c.mu.Lock()
	foundTTL := c.userLookupFoundTTL
	missingTTL := c.userLookupMissingTTL
	if entry, ok := c.userLookupCache[cleanLogin]; ok && now.Before(entry.expiresAt) {
		c.mu.Unlock()
		return entry.info, entry.exists, nil
	}
	c.mu.Unlock()

	if foundTTL <= 0 {
		foundTTL = DefaultUserLookupFoundTTL
	}
	if missingTTL <= 0 {
		missingTTL = DefaultUserLookupMissingTTL
	}

	hctx, err := c.resolveReadHelixContext(ctx)
	if err != nil {
		return UserInfo{}, false, err
	}

	uURL := fmt.Sprintf("%s/users?login=%s", hctx.helixBase, url.QueryEscape(cleanLogin))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, uURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return UserInfo{}, false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusBadRequest {
		c.storeUserLookupCache(cleanLogin, userLookupCacheEntry{exists: false, expiresAt: time.Now().Add(missingTTL)}, time.Now())
		return UserInfo{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return UserInfo{}, false, fmt.Errorf("twitch user lookup for %q failed (HTTP %d): %s", cleanLogin, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var uResp struct {
		Data []struct {
			ID              string `json:"id"`
			Login           string `json:"login"`
			DisplayName     string `json:"display_name"`
			ProfileImageURL string `json:"profile_image_url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&uResp); err != nil {
		return UserInfo{}, false, fmt.Errorf("decode twitch user lookup response: %w", err)
	}
	if len(uResp.Data) == 0 || strings.TrimSpace(uResp.Data[0].ID) == "" {
		c.storeUserLookupCache(cleanLogin, userLookupCacheEntry{exists: false, expiresAt: time.Now().Add(missingTTL)}, time.Now())
		return UserInfo{}, false, nil
	}

	resLogin := strings.TrimSpace(uResp.Data[0].Login)
	if resLogin == "" {
		resLogin = cleanLogin
	}
	resDisplay := strings.TrimSpace(uResp.Data[0].DisplayName)
	if resDisplay == "" {
		resDisplay = resLogin
	}
	info := UserInfo{
		ID:              strings.TrimSpace(uResp.Data[0].ID),
		Login:           resLogin,
		DisplayName:     resDisplay,
		ProfileImageURL: strings.TrimSpace(uResp.Data[0].ProfileImageURL),
	}
	c.storeUserLookupCache(cleanLogin, userLookupCacheEntry{info: info, exists: true, expiresAt: time.Now().Add(foundTTL)}, time.Now())
	return info, true, nil
}

func (c *Connector) cachedAvatarURL(login string) string {
	cleanLogin := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(login), "@")))
	if cleanLogin == "" || c == nil {
		return ""
	}
	now := time.Now()
	c.mu.Lock()
	entry, ok := c.userLookupCache[cleanLogin]
	c.mu.Unlock()
	if ok && entry.exists && now.Before(entry.expiresAt) {
		return entry.info.ProfileImageURL
	}
	return ""
}

// LookupAvatarURL resolves and caches the Twitch user's profile avatar URL via Helix (if authenticated)
// or Twitch's public GQL endpoint when running anonymously. Returns "" on miss or error.
func (c *Connector) LookupAvatarURL(ctx context.Context, login string) string {
	cleanLogin := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(login), "@")))
	if cleanLogin == "" || c == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}

	now := time.Now()
	c.mu.Lock()
	foundTTL := c.userLookupFoundTTL
	missingTTL := c.userLookupMissingTTL
	httpClient := c.httpClient
	gqlURL := c.gqlURL
	hasOAuth := (c.oauth != nil && c.oauth.HasToken()) || (c.botOAuth != nil && c.botOAuth.HasToken())
	if entry, ok := c.userLookupCache[cleanLogin]; ok && now.Before(entry.expiresAt) {
		c.mu.Unlock()
		if !entry.exists {
			return ""
		}
		return entry.info.ProfileImageURL
	}
	c.mu.Unlock()

	if foundTTL <= 0 {
		foundTTL = DefaultUserLookupFoundTTL
	}
	if missingTTL <= 0 {
		missingTTL = DefaultUserLookupMissingTTL
	}
	if hasOAuth {
		if info, ok, err := c.LookupUser(ctx, cleanLogin); err == nil {
			if ok {
				return info.ProfileImageURL
			}
			return ""
		}
	}

	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	if gqlURL == "" {
		gqlURL = DefaultTwitchGQLURL
	}

	gqlBody := map[string]any{
		"query":     `query($login:String!){user(login:$login){id,login,displayName,profileImageURL(width:70)}}`,
		"variables": map[string]string{"login": cleanLogin},
	}
	rawBody, err := json.Marshal(gqlBody)
	if err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gqlURL, bytes.NewReader(rawBody))
	if err != nil {
		return ""
	}
	req.Header.Set("Client-ID", DefaultTwitchPublicClientID)
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		c.storeUserLookupCache(cleanLogin, userLookupCacheEntry{exists: false, expiresAt: time.Now().Add(missingTTL)}, time.Now())
		return ""
	}

	var gqlResp struct {
		Data struct {
			User *struct {
				ID              string `json:"id"`
				Login           string `json:"login"`
				DisplayName     string `json:"displayName"`
				ProfileImageURL string `json:"profileImageURL"`
			} `json:"user"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&gqlResp); err != nil {
		return ""
	}
	u := gqlResp.Data.User
	if u == nil || strings.TrimSpace(u.ProfileImageURL) == "" {
		c.storeUserLookupCache(cleanLogin, userLookupCacheEntry{exists: false, expiresAt: time.Now().Add(missingTTL)}, time.Now())
		return ""
	}
	avatarURL := strings.TrimSpace(u.ProfileImageURL)
	info := UserInfo{
		ID:              strings.TrimSpace(u.ID),
		Login:           cleanLogin,
		DisplayName:     strings.TrimSpace(u.DisplayName),
		ProfileImageURL: avatarURL,
	}
	c.storeUserLookupCache(cleanLogin, userLookupCacheEntry{info: info, exists: true, expiresAt: time.Now().Add(foundTTL)}, time.Now())
	return avatarURL
}

func (c *Connector) storeChannelInfoCache(key string, entry channelInfoCacheEntry, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.channelInfoCache == nil {
		c.channelInfoCache = make(map[string]channelInfoCacheEntry)
	}
	if len(c.channelInfoCache) >= maxChannelInfoCacheEntries {
		for k, v := range c.channelInfoCache {
			if !now.Before(v.expiresAt) {
				delete(c.channelInfoCache, k)
			}
		}
		if len(c.channelInfoCache) >= maxChannelInfoCacheEntries {
			var oldestKey string
			var oldestTime time.Time
			for k, v := range c.channelInfoCache {
				if oldestKey == "" || v.expiresAt.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.expiresAt
				}
			}
			if oldestKey != "" {
				delete(c.channelInfoCache, oldestKey)
			}
		}
	}
	c.channelInfoCache[key] = entry
}

// GetChannelInfo queries Helix GET /channels?broadcaster_id=... (with an in-memory TTL cache)
// to return a Twitch broadcaster's current or most recent stream title, category, and tags.
// When userID is empty, login is resolved first via LookupUser.
func (c *Connector) GetChannelInfo(ctx context.Context, userID, login string) (ChannelInfo, bool, error) {
	cleanID := strings.TrimSpace(userID)
	cleanLogin := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(login), "@")))
	if cleanID == "" && cleanLogin == "" {
		return ChannelInfo{}, false, nil
	}
	if cleanID == "" {
		uInfo, exists, err := c.LookupUser(ctx, cleanLogin)
		if err != nil {
			return ChannelInfo{}, false, err
		}
		if !exists || strings.TrimSpace(uInfo.ID) == "" {
			return ChannelInfo{}, false, nil
		}
		cleanID = strings.TrimSpace(uInfo.ID)
	}

	now := time.Now()
	c.mu.Lock()
	foundTTL := c.channelInfoCacheTTL
	missingTTL := c.channelInfoMissingTTL
	if entry, ok := c.channelInfoCache[cleanID]; ok && now.Before(entry.expiresAt) {
		c.mu.Unlock()
		info := entry.info
		info.Tags = slices.Clone(info.Tags)
		return info, entry.found, nil
	}
	c.mu.Unlock()

	if foundTTL <= 0 {
		foundTTL = DefaultChannelInfoCacheTTL
	}
	if missingTTL <= 0 {
		missingTTL = DefaultChannelInfoMissingTTL
	}

	hctx, err := c.resolveReadHelixContext(ctx)
	if err != nil {
		return ChannelInfo{}, false, err
	}

	chURL := fmt.Sprintf("%s/channels?broadcaster_id=%s", hctx.helixBase, url.QueryEscape(cleanID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, chURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return ChannelInfo{}, false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusBadRequest {
		c.storeChannelInfoCache(cleanID, channelInfoCacheEntry{found: false, expiresAt: time.Now().Add(missingTTL)}, time.Now())
		return ChannelInfo{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return ChannelInfo{}, false, fmt.Errorf("twitch channel info lookup for %q failed (HTTP %d): %s", cleanID, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var chResp struct {
		Data []struct {
			BroadcasterID       string   `json:"broadcaster_id"`
			BroadcasterLogin    string   `json:"broadcaster_login"`
			BroadcasterName     string   `json:"broadcaster_name"`
			BroadcasterLanguage string   `json:"broadcaster_language"`
			GameID              string   `json:"game_id"`
			GameName            string   `json:"game_name"`
			Title               string   `json:"title"`
			Tags                []string `json:"tags"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&chResp); err != nil {
		return ChannelInfo{}, false, fmt.Errorf("decode twitch channel info response: %w", err)
	}
	if len(chResp.Data) == 0 {
		c.storeChannelInfoCache(cleanID, channelInfoCacheEntry{found: false, expiresAt: time.Now().Add(missingTTL)}, time.Now())
		return ChannelInfo{}, false, nil
	}

	d := chResp.Data[0]
	bID := strings.TrimSpace(d.BroadcasterID)
	if bID == "" {
		bID = cleanID
	}
	info := ChannelInfo{
		BroadcasterID:    bID,
		BroadcasterLogin: strings.TrimSpace(d.BroadcasterLogin),
		BroadcasterName:  strings.TrimSpace(d.BroadcasterName),
		Title:            strings.TrimSpace(d.Title),
		Category:         strings.TrimSpace(d.GameName),
		CategoryID:       strings.TrimSpace(d.GameID),
		Language:         strings.TrimSpace(d.BroadcasterLanguage),
		Tags:             slices.Clone(d.Tags),
	}
	c.storeChannelInfoCache(cleanID, channelInfoCacheEntry{info: info, found: true, expiresAt: time.Now().Add(foundTTL)}, time.Now())
	out := info
	out.Tags = slices.Clone(info.Tags)
	return out, true, nil
}

// SendChatMessage sends a Twitch chat message via Helix POST /chat/messages (preferring bot account if connected).
func (c *Connector) SendChatMessage(ctx context.Context, text string) error {
	return c.SendChatMessageAs(ctx, text, "", "")
}

// ReplyChatMessage sends a Twitch chat message (optionally replying to replyParentMessageID) via Helix POST /chat/messages.
func (c *Connector) ReplyChatMessage(ctx context.Context, text, replyParentMessageID string) error {
	return c.SendChatMessageAs(ctx, text, replyParentMessageID, "")
}

// SendChatMessageAs sends a Twitch chat message (or reply) using sendAs ("auto", "bot", or "broadcaster").
func (c *Connector) SendChatMessageAs(ctx context.Context, text, replyParentMessageID, sendAs string) error {
	msg := strings.TrimSpace(text)
	if msg == "" {
		return errors.New("empty chat message")
	}
	hctx, err := c.resolveWriteContextAs(ctx, sendAs)
	if err != nil {
		return err
	}

	payload := map[string]string{
		"broadcaster_id": hctx.broadcasterID,
		"sender_id":      hctx.actorID,
		"message":        msg,
	}
	if rp := strings.TrimSpace(replyParentMessageID); rp != "" {
		payload["reply_parent_message_id"] = rp
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, hctx.helixBase+"/chat/messages", bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch send chat status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// SendAnnouncement sends a Twitch chat announcement via Helix POST /chat/announcements (preferring bot account if connected, with automatic broadcaster fallback on 401/403).
func (c *Connector) SendAnnouncement(ctx context.Context, text, color string) error {
	return c.SendAnnouncementAs(ctx, text, color, "")
}

// SendAnnouncementAs sends a Twitch chat announcement using sendAs ("auto", "bot", or "broadcaster").
func (c *Connector) SendAnnouncementAs(ctx context.Context, text, color, sendAs string) error {
	msg := strings.TrimSpace(text)
	if msg == "" {
		return errors.New("empty announcement text")
	}
	mode := normalizeSendAs(sendAs)

	sendWith := func(targetMode string) (int, bool, error) {
		hctx, err := c.resolveWriteContextAs(ctx, targetMode)
		if err != nil {
			return 0, hctx.usedBot, err
		}

		payload := map[string]string{"message": msg}
		if clr := strings.ToLower(strings.TrimSpace(color)); clr != "" {
			payload["color"] = clr
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, hctx.usedBot, err
		}

		reqURL := fmt.Sprintf("%s/chat/announcements?broadcaster_id=%s&moderator_id=%s",
			hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(hctx.actorID))
		resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(raw))
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Client-Id", hctx.clientID)
			req.Header.Set("Content-Type", "application/json")
			return req, nil
		})
		if err != nil {
			return 0, hctx.usedBot, err
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return resp.StatusCode, hctx.usedBot, fmt.Errorf("twitch send announcement status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		return resp.StatusCode, hctx.usedBot, nil
	}

	status, usedBot, err := sendWith(mode)
	if err != nil && mode == "auto" && usedBot && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		c.mu.Lock()
		hasPrimary := c.oauth != nil && c.oauth.HasToken()
		c.mu.Unlock()
		if hasPrimary {
			_, _, err = sendWith("broadcaster")
		}
	}
	return err
}

// SendShoutout sends a Twitch shoutout via Helix POST /chat/shoutouts (preferring bot account if connected, with automatic broadcaster fallback on 401/403).
func (c *Connector) SendShoutout(ctx context.Context, targetUserID, targetLogin string) error {
	_, _, err := c.SendShoutoutAs(ctx, targetUserID, targetLogin, "")
	return err
}

// SendShoutoutAs validates that the target Twitch user exists via GET /users and sends a shoutout
// via Helix POST /chat/shoutouts using sendAs ("auto", "bot", or "broadcaster").
func (c *Connector) SendShoutoutAs(ctx context.Context, targetUserID, targetLogin, sendAs string) (resolvedLogin, resolvedID string, err error) {
	cleanID := strings.TrimSpace(targetUserID)
	cleanLogin := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(targetLogin), "@"))
	if cleanID == "" && cleanLogin == "" {
		return "", "", errors.New("target user ID or username is required for shoutout")
	}
	mode := normalizeSendAs(sendAs)

	sendWith := func(targetMode string) (int, bool, string, string, error) {
		hctx, ctxErr := c.resolveWriteContextAs(ctx, targetMode)
		if ctxErr != nil {
			return 0, hctx.usedBot, "", "", ctxErr
		}
		toID, resLogin, updatedTok, uErr := c.resolveTwitchUser(ctx, hctx, cleanID, cleanLogin)
		if uErr != nil {
			return 0, hctx.usedBot, "", "", uErr
		}
		hctx.token = updatedTok

		reqURL := fmt.Sprintf("%s/chat/shoutouts?from_broadcaster_id=%s&to_broadcaster_id=%s&moderator_id=%s",
			hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(toID), url.QueryEscape(hctx.actorID))
		resp, _, reqErr := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
			req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, nil)
			if rErr != nil {
				return nil, rErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Client-Id", hctx.clientID)
			return req, nil
		})
		if reqErr != nil {
			return 0, hctx.usedBot, "", "", reqErr
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return resp.StatusCode, hctx.usedBot, "", "", fmt.Errorf("twitch send shoutout status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		return resp.StatusCode, hctx.usedBot, resLogin, toID, nil
	}

	status, usedBot, resLogin, resID, err := sendWith(mode)
	if err != nil && mode == "auto" && usedBot && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		c.mu.Lock()
		hasPrimary := c.oauth != nil && c.oauth.HasToken()
		c.mu.Unlock()
		if hasPrimary {
			_, _, resLogin, resID, err = sendWith("broadcaster")
		}
	}
	if err != nil {
		return "", "", err
	}
	return resLogin, resID, nil
}

// ResolveGameID resolves a Twitch category/game name or numeric game ID to its canonical Twitch game ID.
func (c *Connector) ResolveGameID(ctx context.Context, categoryOrID string) (string, error) {
	clean := strings.TrimSpace(categoryOrID)
	if clean == "" {
		return "", errors.New("twitch category name or ID is required")
	}
	isDigits := true
	for i := 0; i < len(clean); i++ {
		if clean[i] < '0' || clean[i] > '9' {
			isDigits = false
			break
		}
	}
	if isDigits {
		return clean, nil
	}

	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return "", err
	}
	reqURL := fmt.Sprintf("%s/games?name=%s", hctx.helixBase, url.QueryEscape(clean))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("twitch lookup category %q status %d: %s", clean, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&parsed); err != nil {
		return "", err
	}
	if len(parsed.Data) == 0 || strings.TrimSpace(parsed.Data[0].ID) == "" {
		return "", fmt.Errorf("twitch category %q not found", clean)
	}
	return strings.TrimSpace(parsed.Data[0].ID), nil
}

// CustomReward represents a Twitch Channel Points custom reward configured on the broadcaster's channel.
type CustomReward struct {
	ID                  string `json:"id"`
	Title               string `json:"title"`
	Cost                int    `json:"cost"`
	Prompt              string `json:"prompt"`
	IsEnabled           bool   `json:"is_enabled"`
	IsPaused            bool   `json:"is_paused"`
	IsUserInputRequired bool   `json:"is_user_input_required"`
}

// ListCustomRewards fetches the broadcaster's Channel Points custom rewards via Helix GET /channel_points/custom_rewards.
func (c *Connector) ListCustomRewards(ctx context.Context) ([]CustomReward, error) {
	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return nil, err
	}

	reqURL := fmt.Sprintf("%s/channel_points/custom_rewards?broadcaster_id=%s", hctx.helixBase, url.QueryEscape(hctx.broadcasterID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("twitch list custom rewards status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Data []CustomReward `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&parsed); err != nil {
		return nil, err
	}
	return parsed.Data, nil
}

// UpdateRedemptionStatus marks a Channel Points redemption as FULFILLED or CANCELED.
func (c *Connector) UpdateRedemptionStatus(ctx context.Context, rewardID, redemptionID, status string) error {
	cleanReward := strings.TrimSpace(rewardID)
	cleanRedemption := strings.TrimSpace(redemptionID)
	cleanStatus := strings.ToUpper(strings.TrimSpace(status))
	if cleanReward == "" || cleanRedemption == "" {
		return errors.New("reward_id and redemption_id are required")
	}
	if cleanStatus != "FULFILLED" && cleanStatus != "CANCELED" {
		return fmt.Errorf("invalid redemption status %q (must be FULFILLED or CANCELED)", status)
	}

	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}

	raw, err := json.Marshal(map[string]string{"status": cleanStatus})
	if err != nil {
		return err
	}
	reqURL := fmt.Sprintf("%s/channel_points/custom_rewards/redemptions?broadcaster_id=%s&reward_id=%s&id=%s",
		hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(cleanReward), url.QueryEscape(cleanRedemption))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPatch, reqURL, bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch update redemption status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// CreateClip creates a clip of the active Twitch broadcast and returns its edit URL.
func (c *Connector) CreateClip(ctx context.Context) (string, error) {
	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return "", err
	}
	reqURL := fmt.Sprintf("%s/clips?broadcaster_id=%s", hctx.helixBase, url.QueryEscape(hctx.broadcasterID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("twitch create clip status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Data []struct {
			ID      string `json:"id"`
			EditURL string `json:"edit_url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16*1024)).Decode(&parsed); err != nil {
		return "", err
	}
	if len(parsed.Data) == 0 {
		return "", errors.New("twitch create clip returned empty data")
	}
	if u := strings.TrimSpace(parsed.Data[0].EditURL); u != "" {
		return u, nil
	}
	if id := strings.TrimSpace(parsed.Data[0].ID); id != "" {
		return "https://clips.twitch.tv/" + id, nil
	}
	return "", nil
}

// CreateStreamMarker creates a Twitch stream marker with an optional description.
func (c *Connector) CreateStreamMarker(ctx context.Context, description string) error {
	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	payload := map[string]string{
		"user_id": hctx.broadcasterID,
	}
	if d := strings.TrimSpace(description); d != "" {
		payload["description"] = d
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, hctx.helixBase+"/streams/markers", bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch create marker status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// ModifyChannelInfo updates Twitch channel title, category (game_id), or tags via Helix PATCH /channels.
func (c *Connector) ModifyChannelInfo(ctx context.Context, title, categoryID string, tags []string) error {
	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	payload := make(map[string]any)
	if t := strings.TrimSpace(title); t != "" {
		payload["title"] = t
	}
	if g := strings.TrimSpace(categoryID); g != "" {
		payload["game_id"] = g
	}
	if len(tags) > 0 {
		payload["tags"] = tags
	}
	if len(payload) == 0 {
		return errors.New("no channel modifications specified")
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	reqURL := fmt.Sprintf("%s/channels?broadcaster_id=%s", hctx.helixBase, url.QueryEscape(hctx.broadcasterID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPatch, reqURL, bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch modify channel status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// UnbanUser removes a ban or timeout for a Twitch user via Helix DELETE /moderation/bans.
func (c *Connector) UnbanUser(ctx context.Context, targetUserID, targetLogin string) error {
	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	targetID, updatedTok, err := c.resolveTwitchUserID(ctx, hctx, targetUserID, targetLogin)
	if err != nil {
		return err
	}
	hctx.token = updatedTok

	reqURL := fmt.Sprintf("%s/moderation/bans?broadcaster_id=%s&moderator_id=%s&user_id=%s",
		hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(hctx.actorID), url.QueryEscape(targetID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodDelete, reqURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch unban status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// UpdateCustomRewardState enables, disables, pauses, or unpauses a Twitch Channel Points custom reward
// identified by reward ID or exact (case-insensitive) title via Helix PATCH /channel_points/custom_rewards.
func (c *Connector) UpdateCustomRewardState(ctx context.Context, rewardIDOrTitle, mode string) (resolvedTitle string, err error) {
	clean := strings.TrimSpace(rewardIDOrTitle)
	if clean == "" {
		return "", errors.New("reward ID or title is required")
	}
	normMode := strings.ToLower(strings.TrimSpace(mode))
	var patchBody map[string]bool
	switch normMode {
	case "enable":
		patchBody = map[string]bool{"is_enabled": true}
	case "disable":
		patchBody = map[string]bool{"is_enabled": false}
	case "pause":
		patchBody = map[string]bool{"is_paused": true}
	case "unpause":
		patchBody = map[string]bool{"is_paused": false}
	default:
		return "", fmt.Errorf("unsupported reward toggle mode %q", mode)
	}

	rewardID := clean
	resolvedTitle = clean
	if rewards, listErr := c.ListCustomRewards(ctx); listErr == nil {
		matched := false
		for _, r := range rewards {
			if strings.EqualFold(strings.TrimSpace(r.ID), clean) || strings.EqualFold(strings.TrimSpace(r.Title), clean) {
				rewardID = strings.TrimSpace(r.ID)
				if strings.TrimSpace(r.Title) != "" {
					resolvedTitle = strings.TrimSpace(r.Title)
				}
				matched = true
				break
			}
		}
		if !matched && strings.Contains(clean, " ") {
			return "", fmt.Errorf("twitch custom reward %q not found", clean)
		}
	}

	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(patchBody)
	if err != nil {
		return "", err
	}
	reqURL := fmt.Sprintf("%s/channel_points/custom_rewards?broadcaster_id=%s&id=%s",
		hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(rewardID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPatch, reqURL, bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("twitch update custom reward status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resolvedTitle, nil
}

// ClearChatAs clears all messages from the broadcaster's Twitch chat via Helix DELETE /moderation/chat.
func (c *Connector) ClearChatAs(ctx context.Context, sendAs string) error {
	hctx, err := c.resolveWriteContextAs(ctx, sendAs)
	if err != nil {
		return err
	}
	reqURL := fmt.Sprintf("%s/moderation/chat?broadcaster_id=%s&moderator_id=%s",
		hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(hctx.actorID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodDelete, reqURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch clear chat status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// UpdateChatSettingsAs updates Twitch room chat modes (slow, emote, follower, subscriber, unique) via Helix PATCH /chat/settings.
func (c *Connector) UpdateChatSettingsAs(ctx context.Context, mode string, duration int, sendAs string) error {
	payload := make(map[string]any, 2)
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "slow_on":
		wait := duration
		if wait <= 0 {
			wait = 30
		}
		wait = max(3, min(wait, 120))
		payload["slow_mode"] = true
		payload["slow_mode_wait_time"] = wait
	case "slow_off":
		payload["slow_mode"] = false
	case "emote_on":
		payload["emote_mode"] = true
	case "emote_off":
		payload["emote_mode"] = false
	case "follower_on":
		mins := max(0, min(duration, 129600))
		payload["follower_mode"] = true
		payload["follower_mode_duration"] = mins
	case "follower_off":
		payload["follower_mode"] = false
	case "subscriber_on":
		payload["subscriber_mode"] = true
	case "subscriber_off":
		payload["subscriber_mode"] = false
	case "unique_on":
		payload["unique_chat_mode"] = true
	case "unique_off":
		payload["unique_chat_mode"] = false
	default:
		return fmt.Errorf("unsupported twitch chat mode %q", mode)
	}

	hctx, err := c.resolveWriteContextAs(ctx, sendAs)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	reqURL := fmt.Sprintf("%s/chat/settings?broadcaster_id=%s&moderator_id=%s",
		hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(hctx.actorID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPatch, reqURL, bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch update chat settings status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// SetShieldModeAs activates or deactivates Twitch Shield Mode via Helix PUT /moderation/shield_mode.
func (c *Connector) SetShieldModeAs(ctx context.Context, active bool, sendAs string) error {
	hctx, err := c.resolveWriteContextAs(ctx, sendAs)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]bool{"is_active": active})
	if err != nil {
		return err
	}
	reqURL := fmt.Sprintf("%s/moderation/shield_mode?broadcaster_id=%s&moderator_id=%s",
		hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(hctx.actorID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPut, reqURL, bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch shield mode status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// StartCommercial triggers a commercial ad break via Helix POST /channels/commercial.
// Supported lengths on Twitch are 30, 60, 90, 120, 150, and 180 seconds.
func (c *Connector) StartCommercial(ctx context.Context, lengthSec int) error {
	var snapped int
	switch {
	case lengthSec <= 30:
		snapped = 30
	case lengthSec <= 60:
		snapped = 60
	case lengthSec <= 90:
		snapped = 90
	case lengthSec <= 120:
		snapped = 120
	case lengthSec <= 150:
		snapped = 150
	default:
		snapped = 180
	}

	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]any{
		"broadcaster_id": hctx.broadcasterID,
		"length":         snapped,
	})
	if err != nil {
		return err
	}
	reqURL := hctx.helixBase + "/channels/commercial"
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch commercial status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// StartRaid starts an outgoing raid from the broadcaster's channel to the target channel via Helix POST /raids.
func (c *Connector) StartRaid(ctx context.Context, targetUserID, targetLogin string) (resolvedLogin, resolvedID string, err error) {
	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return "", "", err
	}
	targetID, resolvedLogin, updatedTok, err := c.resolveTwitchUser(ctx, hctx, targetUserID, targetLogin)
	if err != nil {
		return "", "", err
	}
	hctx.token = updatedTok

	reqURL := fmt.Sprintf("%s/raids?from_broadcaster_id=%s&to_broadcaster_id=%s",
		hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(targetID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", "", fmt.Errorf("twitch start raid status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resolvedLogin, targetID, nil
}

// CancelRaid cancels a pending outgoing raid on the broadcaster's channel via Helix DELETE /raids.
func (c *Connector) CancelRaid(ctx context.Context) error {
	hctx, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	reqURL := fmt.Sprintf("%s/raids?broadcaster_id=%s", hctx.helixBase, url.QueryEscape(hctx.broadcasterID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodDelete, reqURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("twitch cancel raid status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// BroadcasterInfo holds the connected Twitch broadcaster's identity and channel metadata.
type BroadcasterInfo struct {
	ID          string
	Login       string
	DisplayName string
	Title       string
	Game        string
}

// FollowAgeInfo describes whether a target Twitch user follows the broadcaster and when they followed.
type FollowAgeInfo struct {
	Following  bool
	UserID     string
	UserLogin  string
	UserName   string
	FollowedAt time.Time
}

// GetBroadcasterInfo resolves the connected Twitch broadcaster's profile and current stream title/category.
func (c *Connector) GetBroadcasterInfo(ctx context.Context) (BroadcasterInfo, error) {
	if c == nil {
		return BroadcasterInfo{}, errors.New("twitch connector unavailable")
	}

	var out BroadcasterInfo
	hctx, err := c.resolveWriteContextAs(ctx, "broadcaster")
	if err != nil {
		readCtx, rErr := c.resolveReadHelixContext(ctx)
		if rErr != nil {
			return BroadcasterInfo{}, err
		}
		hctx = readCtx
	}

	if hctx.broadcasterID != "" {
		uURL := fmt.Sprintf("%s/users?id=%s", hctx.helixBase, url.QueryEscape(hctx.broadcasterID))
		resp, _, rErr := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, uURL, nil)
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Client-Id", hctx.clientID)
			return req, nil
		})
		if rErr != nil {
			return BroadcasterInfo{}, rErr
		}
		var uResp struct {
			Data []struct {
				ID          string `json:"id"`
				Login       string `json:"login"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		decErr := json.NewDecoder(resp.Body).Decode(&uResp)
		status := resp.StatusCode
		_ = resp.Body.Close()
		if status != http.StatusOK {
			return BroadcasterInfo{}, fmt.Errorf("twitch broadcaster lookup failed (HTTP %d)", status)
		}
		if decErr != nil {
			return BroadcasterInfo{}, fmt.Errorf("decode twitch broadcaster response: %w", decErr)
		}
		if len(uResp.Data) > 0 {
			out.ID = strings.TrimSpace(uResp.Data[0].ID)
			out.Login = strings.TrimSpace(uResp.Data[0].Login)
			out.DisplayName = strings.TrimSpace(uResp.Data[0].DisplayName)
		}
	}

	if out.Login == "" {
		if ch := strings.TrimSpace(c.Channel()); ch != "" {
			if uInfo, exists, lErr := c.LookupUser(ctx, ch); lErr == nil && exists {
				if out.ID == "" {
					out.ID = uInfo.ID
				}
				out.Login = uInfo.Login
				if out.DisplayName == "" {
					out.DisplayName = uInfo.DisplayName
				}
			}
		}
	}
	if out.ID == "" && out.Login == "" {
		return BroadcasterInfo{}, errors.New("could not resolve connected Twitch broadcaster")
	}
	if out.DisplayName == "" {
		out.DisplayName = out.Login
	}
	if chInfo, found, cErr := c.GetChannelInfo(ctx, out.ID, out.Login); cErr == nil && found {
		out.Title = chInfo.Title
		out.Game = chInfo.Category
	}
	return out, nil
}

// GetFollowAge queries Helix GET /channels/followers for target against the broadcaster's channel.
func (c *Connector) GetFollowAge(ctx context.Context, target string) (FollowAgeInfo, error) {
	if c == nil {
		return FollowAgeInfo{}, errors.New("twitch connector unavailable")
	}
	cleanTarget := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(target), "@")))
	if cleanTarget == "" {
		return FollowAgeInfo{Following: false}, nil
	}

	hctx, err := c.resolveWriteContextAs(ctx, "broadcaster")
	if err != nil {
		return FollowAgeInfo{}, err
	}
	if strings.TrimSpace(hctx.broadcasterID) == "" {
		return FollowAgeInfo{}, errors.New("twitch broadcaster ID unavailable")
	}

	uInfo, exists, err := c.LookupUser(ctx, cleanTarget)
	if err != nil {
		return FollowAgeInfo{}, err
	}
	if !exists || strings.TrimSpace(uInfo.ID) == "" {
		return FollowAgeInfo{Following: false}, nil
	}
	if uInfo.ID == hctx.broadcasterID {
		return FollowAgeInfo{
			Following: false,
			UserID:    uInfo.ID,
			UserLogin: uInfo.Login,
			UserName:  uInfo.DisplayName,
		}, nil
	}

	reqURL := fmt.Sprintf("%s/channels/followers?broadcaster_id=%s&user_id=%s",
		hctx.helixBase, url.QueryEscape(hctx.broadcasterID), url.QueryEscape(uInfo.ID))
	resp, _, err := doHelixRequestWithRetry(ctx, hctx.httpClient, hctx.oauth, hctx.token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Client-Id", hctx.clientID)
		return req, nil
	})
	if err != nil {
		return FollowAgeInfo{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return FollowAgeInfo{}, fmt.Errorf("twitch follow age lookup status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var page struct {
		Data []struct {
			UserID     string `json:"user_id"`
			UserLogin  string `json:"user_login"`
			UserName   string `json:"user_name"`
			FollowedAt string `json:"followed_at"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return FollowAgeInfo{}, fmt.Errorf("decode twitch follow age response: %w", err)
	}
	if len(page.Data) == 0 {
		return FollowAgeInfo{
			Following: false,
			UserID:    uInfo.ID,
			UserLogin: uInfo.Login,
			UserName:  uInfo.DisplayName,
		}, nil
	}

	row := page.Data[0]
	followedAt, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(row.FollowedAt))
	if parseErr != nil {
		followedAt, _ = time.Parse(time.RFC3339, strings.TrimSpace(row.FollowedAt))
	}
	res := FollowAgeInfo{
		Following:  true,
		UserID:     strings.TrimSpace(row.UserID),
		UserLogin:  strings.TrimSpace(row.UserLogin),
		UserName:   strings.TrimSpace(row.UserName),
		FollowedAt: followedAt,
	}
	if res.UserID == "" {
		res.UserID = uInfo.ID
	}
	if res.UserLogin == "" {
		res.UserLogin = uInfo.Login
	}
	if res.UserName == "" {
		res.UserName = uInfo.DisplayName
	}
	return res, nil
}
