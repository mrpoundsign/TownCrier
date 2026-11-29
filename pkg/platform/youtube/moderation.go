package youtube

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

// DefaultYouTubeAPIBaseURL is the default base URL for YouTube Data API v3 requests.
const DefaultYouTubeAPIBaseURL = "https://www.googleapis.com/youtube/v3"

func (c *Connector) resolveModContext(ctx context.Context) (httpClient *http.Client, apiBase, token string, err error) {
	c.mu.Lock()
	oauth := c.oauth
	httpClient = c.httpClient
	apiBase = strings.TrimRight(c.apiBaseURL, "/")
	c.mu.Unlock()

	if oauth == nil || !oauth.HasToken() {
		return nil, "", "", errors.New("youtube OAuth not connected")
	}

	token, err = oauth.GetValidAccessToken(ctx)
	if err != nil || token == "" {
		return nil, "", "", fmt.Errorf("youtube access token error: %w", err)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	if apiBase == "" {
		apiBase = DefaultYouTubeAPIBaseURL
	}
	return httpClient, apiBase, token, nil
}

func (c *Connector) oauthManager() *OAuthManager {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.oauth
}

func doYouTubeRequestWithRetry(
	ctx context.Context,
	httpClient *http.Client,
	oauth *OAuthManager,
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
	if resp.StatusCode == http.StatusUnauthorized && oauth != nil {
		newTok, refErr := oauth.HandleUnauthorizedToken(ctx, token)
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

// DeleteChatMessage deletes a single chat message via YouTube Data API v3 DELETE /liveChat/messages.
func (c *Connector) DeleteChatMessage(ctx context.Context, messageID string) error {
	msgID := strings.TrimSpace(messageID)
	if msgID == "" {
		return errors.New("empty YouTube message ID")
	}

	httpClient, apiBase, token, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}

	targetID := msgID
	msgVideoID := c.lookupMessageVideoID(msgID)
	if isInnerTubeShortMessageID(msgID) {
		if liveChatID, lErr := c.resolveLiveChatIDForVideo(ctx, httpClient, apiBase, token, msgVideoID); lErr == nil && liveChatID != "" {
			if fullID := NormalizeDataAPIMessageID(msgID, liveChatID); fullID != "" {
				targetID = fullID
			}
		}
	}

	status, bodyStr, updatedTok, err := c.doDeleteChatMessage(ctx, httpClient, apiBase, token, targetID)
	if err != nil {
		return err
	}
	token = updatedTok
	if status == http.StatusNoContent || status == http.StatusOK {
		return nil
	}

	// If targetID was upgraded from an InnerTube short ID and returned 400/404,
	// invalidate any stale cached liveChatID, re-resolve once, or fall back to raw msgID.
	if targetID != msgID && (status == http.StatusNotFound || status == http.StatusBadRequest) {
		c.clearCachedLiveChatID(msgVideoID)
		if liveChatID, lErr := c.resolveLiveChatIDForVideo(ctx, httpClient, apiBase, token, msgVideoID); lErr == nil && liveChatID != "" {
			if retryID := NormalizeDataAPIMessageID(msgID, liveChatID); retryID != "" && retryID != targetID {
				if rStatus, rBody, rTok, rErr := c.doDeleteChatMessage(ctx, httpClient, apiBase, token, retryID); rErr == nil {
					token = rTok
					if rStatus == http.StatusNoContent || rStatus == http.StatusOK {
						return nil
					}
					status, bodyStr = rStatus, rBody
				}
			}
		}
		if fStatus, _, _, fErr := c.doDeleteChatMessage(ctx, httpClient, apiBase, token, msgID); fErr == nil && (fStatus == http.StatusNoContent || fStatus == http.StatusOK) {
			return nil
		}
	}

	return fmt.Errorf("youtube delete message HTTP %d: %s", status, bodyStr)
}

func (c *Connector) doDeleteChatMessage(ctx context.Context, httpClient *http.Client, apiBase, token, id string) (int, string, string, error) {
	endpoint := fmt.Sprintf("%s/liveChat/messages?id=%s", apiBase, url.QueryEscape(id))
	resp, updatedTok, err := doYouTubeRequestWithRetry(ctx, httpClient, c.oauthManager(), token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return req, nil
	})
	if err != nil {
		return 0, "", updatedTok, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK {
		return resp.StatusCode, "", updatedTok, nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, strings.TrimSpace(string(body)), updatedTok, nil
}

func (c *Connector) clearCachedLiveChatID(videoID string) {
	c.mu.Lock()
	if videoID != "" {
		if w, ok := c.activeWorkers[videoID]; ok {
			w.info.LiveChatID = ""
		}
		if c.activeVideoID == videoID {
			c.activeLiveChatID = ""
		}
	} else {
		c.activeLiveChatID = ""
		for _, w := range c.activeWorkers {
			w.info.LiveChatID = ""
		}
	}
	c.mu.Unlock()
}

// isInnerTubeShortMessageID reports whether msgID is an InnerTube-sourced liveChatMessage ID
// that omits Protobuf Field 1 (live_chat_id) and only carries Field 2 (item_key, tag 0x12)
// or a raw inner item_key (tag 0x0a without LCC. prefix).
func isInnerTubeShortMessageID(msgID string) bool {
	trimmed := strings.TrimSpace(msgID)
	hasLCC := strings.HasPrefix(trimmed, "LCC.")
	b64Part := strings.TrimPrefix(trimmed, "LCC.")
	raw, ok := decodeYouTubeBase64(b64Part)
	if !ok || len(raw) < 4 {
		return false
	}
	// InnerTube LCC.EhwKGk... starts with Field 2 (0x12) followed by nested Field 1 (0x0a).
	if raw[0] == 0x12 && raw[2] == 0x0a {
		return true
	}
	// Raw InnerTube ChwKGk... without "LCC." prefix starts with 0x0a <len> 0x0a <len>.
	if !hasLCC && raw[0] == 0x0a && raw[2] == 0x0a && int(raw[1])+2 == len(raw) {
		return true
	}
	return false
}

// NormalizeDataAPIMessageID upgrades an InnerTube liveChatMessage ID (e.g. "LCC.EhwKGk..." or "ChwKGk...")
// into a full YouTube Data API v3 liveChatMessage ID ("LCC.Cjg...EhwKGk...") by prepending Protobuf Field 1
// (the decoded liveChatID bytes) ahead of Field 2 (the chat item key). If msgID is already a full Data API ID
// or cannot be decoded as an InnerTube protobuf ID, msgID is returned unchanged.
func NormalizeDataAPIMessageID(msgID, liveChatID string) string {
	trimmedMsg := strings.TrimSpace(msgID)
	trimmedChat := strings.TrimSpace(liveChatID)
	if trimmedMsg == "" || trimmedChat == "" {
		return trimmedMsg
	}

	hasLCC := strings.HasPrefix(trimmedMsg, "LCC.")
	b64Part := strings.TrimPrefix(trimmedMsg, "LCC.")
	msgBytes, ok := decodeYouTubeBase64(b64Part)
	if !ok || len(msgBytes) < 4 {
		return trimmedMsg
	}

	// If raw ChwKGk... (no LCC. prefix, outer tag 0x0a), convert outer tag to Field 2 (0x12).
	if !hasLCC && msgBytes[0] == 0x0a && msgBytes[2] == 0x0a && int(msgBytes[1])+2 == len(msgBytes) {
		cloned := make([]byte, len(msgBytes))
		copy(cloned, msgBytes)
		cloned[0] = 0x12
		msgBytes = cloned
	}

	// Only prepend Field 1 (live_chat_id) if msgBytes starts at Field 2 (0x12).
	if msgBytes[0] != 0x12 {
		return trimmedMsg
	}

	chatBytes, ok := decodeYouTubeBase64(trimmedChat)
	if !ok || len(chatBytes) == 0 {
		return trimmedMsg
	}

	var lenBuf [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(lenBuf[:], uint64(len(chatBytes)))

	full := make([]byte, 0, 1+n+len(chatBytes)+len(msgBytes))
	full = append(full, 0x0a) // Field 1 (live_chat_id), wire type 2 (length-delimited)
	full = append(full, lenBuf[:n]...)
	full = append(full, chatBytes...)
	full = append(full, msgBytes...)

	return "LCC." + base64.RawURLEncoding.EncodeToString(full)
}

func decodeYouTubeBase64(s string) ([]byte, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) > 0 {
			return b, true
		}
	}
	return nil, false
}

type youtubeLiveChatBanRequest struct {
	Snippet youtubeLiveChatBanSnippet `json:"snippet"`
}

type youtubeLiveChatBanSnippet struct {
	LiveChatID         string                  `json:"liveChatId"`
	Type               string                  `json:"type"`
	BanDurationSeconds int                     `json:"banDurationSeconds,omitempty"`
	BannedUserDetails  youtubeBannedUserDetail `json:"bannedUserDetails"`
}

type youtubeBannedUserDetail struct {
	ChannelID string `json:"channelId"`
}

// BanOrTimeoutUser bans (durationSeconds <= 0) or times out (durationSeconds > 0) a user in YouTube Live Chat
// via YouTube Data API v3 POST /liveChat/bans?part=snippet. When multiple concurrent broadcasts are active on
// the channel, the ban/timeout is applied across all active live chats.
func (c *Connector) BanOrTimeoutUser(ctx context.Context, targetChannelID string, durationSeconds int) error {
	channelID := strings.TrimSpace(targetChannelID)
	if channelID == "" {
		return errors.New("empty target YouTube channel ID")
	}

	httpClient, apiBase, token, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}

	liveChatIDs, err := c.resolveAllActiveLiveChatIDs(ctx, httpClient, apiBase, token)
	if err != nil {
		return err
	}

	banType := "permanent"
	dur := 0
	if durationSeconds > 0 {
		banType = "temporary"
		dur = durationSeconds
	}

	var firstErr error
	succeeded := 0
	for _, liveChatID := range liveChatIDs {
		payload := youtubeLiveChatBanRequest{
			Snippet: youtubeLiveChatBanSnippet{
				LiveChatID:         liveChatID,
				Type:               banType,
				BanDurationSeconds: dur,
				BannedUserDetails: youtubeBannedUserDetail{
					ChannelID: channelID,
				},
			},
		}
		bodyBytes, mErr := json.Marshal(payload)
		if mErr != nil {
			if firstErr == nil {
				firstErr = mErr
			}
			continue
		}

		endpoint := apiBase + "/liveChat/bans?part=snippet"
		resp, updatedTok, dErr := doYouTubeRequestWithRetry(ctx, httpClient, c.oauthManager(), token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Type", "application/json")
			return req, nil
		})
		if dErr != nil {
			if firstErr == nil {
				firstErr = dErr
			}
			continue
		}
		token = updatedTok

		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
			if resp.StatusCode == http.StatusNotFound {
				c.clearCachedLiveChatID("")
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if firstErr == nil {
				firstErr = fmt.Errorf("youtube ban/timeout HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
			continue
		}
		_ = resp.Body.Close()
		succeeded++
	}

	if succeeded == 0 && firstErr != nil {
		return firstErr
	}
	return nil
}

func (c *Connector) resolveAllActiveLiveChatIDs(ctx context.Context, httpClient *http.Client, apiBase, token string) ([]string, error) {
	c.mu.Lock()
	workers := make([]StreamInfo, 0, len(c.activeWorkers))
	for _, w := range c.activeWorkers {
		workers = append(workers, w.info)
	}
	c.mu.Unlock()

	if len(workers) == 0 {
		chatID, err := c.resolveLiveChatID(ctx, httpClient, apiBase, token)
		if err != nil {
			return nil, err
		}
		return []string{chatID}, nil
	}

	seen := make(map[string]struct{}, len(workers))
	var out []string
	var lastErr error
	for _, info := range workers {
		chatID := strings.TrimSpace(info.LiveChatID)
		if chatID == "" && info.VideoID != "" {
			resolved, err := fetchLiveChatIDByVideo(ctx, httpClient, apiBase, token, info.VideoID)
			if err != nil {
				lastErr = err
				continue
			}
			chatID = resolved
			c.mu.Lock()
			if w, ok := c.activeWorkers[info.VideoID]; ok {
				w.info.LiveChatID = chatID
			}
			if c.activeVideoID == info.VideoID {
				c.activeLiveChatID = chatID
			}
			c.mu.Unlock()
		}
		if chatID != "" {
			if _, dup := seen[chatID]; !dup {
				seen[chatID] = struct{}{}
				out = append(out, chatID)
			}
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	if chatID, err := c.resolveLiveChatID(ctx, httpClient, apiBase, token); err == nil && chatID != "" {
		return []string{chatID}, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("no active YouTube liveChatId found for stream")
}

func (c *Connector) resolveLiveChatIDForVideo(ctx context.Context, httpClient *http.Client, apiBase, token, videoID string) (string, error) {
	vid := strings.TrimSpace(videoID)
	if vid == "" {
		return c.resolveLiveChatID(ctx, httpClient, apiBase, token)
	}

	c.mu.Lock()
	if w, ok := c.activeWorkers[vid]; ok && strings.TrimSpace(w.info.LiveChatID) != "" {
		cached := strings.TrimSpace(w.info.LiveChatID)
		c.mu.Unlock()
		return cached, nil
	}
	c.mu.Unlock()

	chatID, err := fetchLiveChatIDByVideo(ctx, httpClient, apiBase, token, vid)
	if err == nil && chatID != "" {
		c.mu.Lock()
		if w, ok := c.activeWorkers[vid]; ok {
			w.info.LiveChatID = chatID
		}
		if c.activeVideoID == vid || c.activeVideoID == "" {
			c.activeVideoID = vid
			c.activeLiveChatID = chatID
		}
		c.mu.Unlock()
		return chatID, nil
	}
	return c.resolveLiveChatID(ctx, httpClient, apiBase, token)
}

func (c *Connector) resolveLiveChatID(ctx context.Context, httpClient *http.Client, apiBase, token string) (string, error) {
	c.mu.Lock()
	cached := c.activeLiveChatID
	videoID := c.activeVideoID
	target := c.target
	c.mu.Unlock()

	if cached != "" {
		return cached, nil
	}

	if videoID == "" {
		videoID = extractVideoIDFromTargetURL(target)
	}

	if videoID != "" {
		chatID, err := fetchLiveChatIDByVideo(ctx, httpClient, apiBase, token, videoID)
		if err == nil && chatID != "" {
			c.mu.Lock()
			c.activeVideoID = videoID
			c.activeLiveChatID = chatID
			c.mu.Unlock()
			return chatID, nil
		}
	}

	// Fallback: query the authenticated user's active broadcast
	videoID, chatID, err := fetchActiveBroadcastVideoAndChatID(ctx, httpClient, apiBase, token)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	if videoID != "" {
		c.activeVideoID = videoID
	}
	c.activeLiveChatID = chatID
	c.mu.Unlock()
	return chatID, nil
}

func extractVideoIDFromTargetURL(target string) string {
	s := strings.TrimSpace(target)
	if s == "" {
		return ""
	}
	if u, err := url.Parse(s); err == nil {
		if v := strings.TrimSpace(u.Query().Get("v")); v != "" {
			return v
		}
		if after, ok := strings.CutPrefix(u.Path, "/live/"); ok {
			parts := strings.Split(after, "/")
			if len(parts) > 0 && parts[0] != "" {
				return parts[0]
			}
		}
	}
	return ""
}

func fetchLiveChatIDByVideo(ctx context.Context, httpClient *http.Client, apiBase, token, videoID string) (string, error) {
	endpoint := fmt.Sprintf("%s/videos?part=liveStreamingDetails&id=%s", apiBase, url.QueryEscape(videoID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("youtube videos.list HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Items []struct {
			LiveStreamingDetails *struct {
				ActiveLiveChatID string `json:"activeLiveChatId"`
			} `json:"liveStreamingDetails"`
		} `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&parsed); err != nil {
		return "", err
	}
	if len(parsed.Items) == 0 || parsed.Items[0].LiveStreamingDetails == nil {
		return "", errors.New("no activeLiveChatId found on video")
	}
	chatID := strings.TrimSpace(parsed.Items[0].LiveStreamingDetails.ActiveLiveChatID)
	if chatID == "" {
		return "", errors.New("empty activeLiveChatId on video")
	}
	return chatID, nil
}

func (c *Connector) handleUnauthorizedToken(ctx context.Context, failedToken string) (string, error) {
	if oauth := c.oauthManager(); oauth != nil {
		return oauth.HandleUnauthorizedToken(ctx, failedToken)
	}
	return "", errors.New("youtube OAuth not configured")
}

// discoverAuthenticatedBroadcast returns the first active broadcast from discoverAuthenticatedBroadcasts.
func (c *Connector) discoverAuthenticatedBroadcast(ctx context.Context) (videoID, liveChatID string, err error) {
	streams, err := c.discoverAuthenticatedBroadcasts(ctx)
	if err != nil {
		return "", "", err
	}
	if len(streams) == 0 {
		return "", "", errors.New("no active YouTube liveChatId found for stream")
	}
	return streams[0].VideoID, streams[0].LiveChatID, nil
}

// discoverAuthenticatedBroadcasts checks the authenticated user's active YouTube broadcasts via
// GET /liveBroadcasts?part=id,snippet,status&mine=true&broadcastType=all (1 quota unit), with fallback
// to broadcastStatus=active. This enables discovering multiple concurrent broadcasts (e.g. horizontal + vertical)
// as well as Private, Unlisted, or newly-transitioned/testing broadcasts that /@handle/live does not redirect to.
func (c *Connector) discoverAuthenticatedBroadcasts(ctx context.Context) ([]StreamInfo, error) {
	httpClient, apiBase, token, err := c.resolveModContext(ctx)
	if err != nil {
		return nil, err
	}
	streams, err := fetchActiveBroadcasts(ctx, httpClient, apiBase, token)
	if err != nil && strings.Contains(err.Error(), "HTTP 401") {
		if newTok, refErr := c.handleUnauthorizedToken(ctx, token); refErr == nil && newTok != "" {
			streams, err = fetchActiveBroadcasts(ctx, httpClient, apiBase, newTok)
		}
	}
	return streams, err
}

type liveBroadcastItem struct {
	ID      string `json:"id"`
	Snippet *struct {
		Title              string `json:"title"`
		LiveChatID         string `json:"liveChatId"`
		ActualStartTime    string `json:"actualStartTime"`
		ActualEndTime      string `json:"actualEndTime"`
		IsDefaultBroadcast bool   `json:"isDefaultBroadcast"`
	} `json:"snippet"`
	Status *struct {
		LifeCycleStatus string `json:"lifeCycleStatus"`
		PrivacyStatus   string `json:"privacyStatus"`
	} `json:"status"`
}

func fetchActiveBroadcastVideoAndChatID(ctx context.Context, httpClient *http.Client, apiBase, token string) (videoID, liveChatID string, err error) {
	streams, err := fetchActiveBroadcasts(ctx, httpClient, apiBase, token)
	if err != nil || len(streams) == 0 {
		if err != nil {
			return "", "", err
		}
		return "", "", errors.New("no active YouTube liveChatId found for stream")
	}
	return streams[0].VideoID, streams[0].LiveChatID, nil
}

func fetchActiveBroadcasts(ctx context.Context, httpClient *http.Client, apiBase, token string) ([]StreamInfo, error) {
	items, err := queryLiveBroadcasts(ctx, httpClient, apiBase, token, "/liveBroadcasts?part=id,snippet,status&mine=true&broadcastType=all&maxResults=25")
	if err != nil {
		return nil, err
	}
	if streams := selectActiveBroadcasts(items); len(streams) > 0 {
		return streams, nil
	}

	// Fallback for accounts/tests that only respond to broadcastStatus=active
	activeItems, activeErr := queryLiveBroadcasts(ctx, httpClient, apiBase, token, "/liveBroadcasts?part=id,snippet,status&broadcastStatus=active&broadcastType=all")
	if activeErr == nil {
		if streams := selectActiveBroadcasts(activeItems); len(streams) > 0 {
			return streams, nil
		}
	}

	return nil, errors.New("no active YouTube liveChatId found for stream")
}

func queryLiveBroadcasts(ctx context.Context, httpClient *http.Client, apiBase, token, pathAndQuery string) ([]liveBroadcastItem, error) {
	endpoint := apiBase + pathAndQuery
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("youtube liveBroadcasts.list HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Items []liveBroadcastItem `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&parsed); err != nil {
		return nil, err
	}
	return parsed.Items, nil
}

func selectActiveBroadcasts(items []liveBroadcastItem) []StreamInfo {
	collect := func(match func(it liveBroadcastItem) bool) []StreamInfo {
		var out []StreamInfo
		seenVid := make(map[string]struct{})
		seenChat := make(map[string]struct{})
		for _, it := range items {
			if it.Snippet == nil {
				continue
			}
			vid := strings.TrimSpace(it.ID)
			chatID := strings.TrimSpace(it.Snippet.LiveChatID)
			if vid == "" || chatID == "" {
				continue
			}
			if !match(it) {
				continue
			}
			if _, dup := seenVid[vid]; dup {
				continue
			}
			// Avoid polling the same unified liveChatId twice (e.g. Dual-Format streams)
			if _, dup := seenChat[chatID]; dup {
				continue
			}
			seenVid[vid] = struct{}{}
			seenChat[chatID] = struct{}{}
			out = append(out, StreamInfo{
				VideoID:    vid,
				LiveChatID: chatID,
				Title:      strings.TrimSpace(it.Snippet.Title),
			})
		}
		return out
	}

	// Pass 1: explicitly "live" broadcasts
	if live := collect(func(it liveBroadcastItem) bool {
		return it.Status != nil && strings.EqualFold(strings.TrimSpace(it.Status.LifeCycleStatus), "live")
	}); len(live) > 0 {
		return live
	}

	// Pass 2: "testing" or "liveStarting" broadcasts (e.g., private preview or transitioning to live in YouTube Studio)
	if testing := collect(func(it liveBroadcastItem) bool {
		if it.Status == nil {
			return false
		}
		lc := strings.ToLower(strings.TrimSpace(it.Status.LifeCycleStatus))
		return lc == "testing" || lc == "livestarting" || lc == "teststarting"
	}); len(testing) > 0 {
		return testing
	}

	// Pass 3: items with an actualStartTime and no actualEndTime, or items where status was omitted
	return collect(func(it liveBroadcastItem) bool {
		if strings.TrimSpace(it.Snippet.ActualEndTime) != "" {
			return false
		}
		if it.Status != nil {
			lc := strings.ToLower(strings.TrimSpace(it.Status.LifeCycleStatus))
			if lc == "complete" || lc == "revoked" || lc == "created" || lc == "ready" {
				return false
			}
		}
		return true
	})
}

// fetchDataAPILiveChatPage polls YouTube Data API v3 GET /liveChat/messages (used for Private or Testing
// broadcasts where unauthenticated InnerTube watch-page scraping is blocked by LOGIN_REQUIRED).
func (c *Connector) fetchDataAPILiveChatPage(ctx context.Context, liveChatID, pageToken string) ([]*chat.Event, []*chat.ModerationEvent, string, time.Duration, error) {
	httpClient, apiBase, token, err := c.resolveModContext(ctx)
	if err != nil {
		return nil, nil, "", 0, err
	}

	q := url.Values{}
	q.Set("liveChatId", liveChatID)
	q.Set("part", "id,snippet,authorDetails")
	q.Set("maxResults", "200")
	if pageToken != "" {
		q.Set("pageToken", pageToken)
	}

	endpoint := apiBase + "/liveChat/messages?" + q.Encode()
	resp, _, err := doYouTubeRequestWithRetry(ctx, httpClient, c.oauthManager(), token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return req, nil
	})
	if err != nil {
		return nil, nil, "", 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			c.clearCachedLiveChatID("")
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, nil, "", 0, fmt.Errorf("youtube liveChat/messages HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, nil, "", 0, err
	}

	return ParseDataAPILiveChatResponse(data)
}
