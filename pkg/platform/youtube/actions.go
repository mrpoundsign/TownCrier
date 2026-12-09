package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

type youtubeLiveChatMessageInsertRequest struct {
	Snippet youtubeLiveChatMessageInsertSnippet `json:"snippet"`
}

type youtubeLiveChatMessageInsertSnippet struct {
	LiveChatID         string                        `json:"liveChatId"`
	Type               string                        `json:"type"`
	TextMessageDetails youtubeTextMessageDetailsBody `json:"textMessageDetails"`
}

type youtubeTextMessageDetailsBody struct {
	MessageText string `json:"messageText"`
}

// SendChatMessage posts a chat message to the currently active YouTube live chat broadcast(s)
// via YouTube Data API v3 POST /liveChat/messages?part=snippet.
func (c *Connector) SendChatMessage(ctx context.Context, text string) error {
	msg := strings.TrimSpace(text)
	if msg == "" {
		return errors.New("empty YouTube chat message")
	}

	httpClient, apiBase, token, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}

	liveChatIDs, err := c.resolveAllActiveLiveChatIDs(ctx, httpClient, apiBase, token)
	if err != nil {
		return err
	}

	var firstErr error
	succeeded := 0
	for _, liveChatID := range liveChatIDs {
		payload := youtubeLiveChatMessageInsertRequest{
			Snippet: youtubeLiveChatMessageInsertSnippet{
				LiveChatID: liveChatID,
				Type:       "textMessageEvent",
				TextMessageDetails: youtubeTextMessageDetailsBody{
					MessageText: msg,
				},
			},
		}
		raw, mErr := json.Marshal(payload)
		if mErr != nil {
			if firstErr == nil {
				firstErr = mErr
			}
			continue
		}

		endpoint := apiBase + "/liveChat/messages?part=snippet"
		resp, updatedTok, dErr := doYouTubeRequestWithRetry(ctx, httpClient, c.oauthManager(), token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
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
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
			succeeded++
			_ = resp.Body.Close()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if firstErr == nil {
			firstErr = fmt.Errorf("youtube send chat HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
	}

	if succeeded > 0 {
		return nil
	}
	if firstErr != nil {
		return firstErr
	}
	return errors.New("no active YouTube liveChatId available")
}

func (c *Connector) resolveActiveBroadcastIDs(ctx context.Context, httpClient *http.Client, apiBase, token string) ([]string, string, error) {
	seen := make(map[string]struct{})
	var ids []string
	addID := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" {
			return
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}

	c.mu.Lock()
	for vid := range c.activeWorkers {
		addID(vid)
	}
	activeVid := c.activeVideoID
	target := c.target
	c.mu.Unlock()

	if len(ids) == 0 {
		addID(activeVid)
	}
	if len(ids) == 0 {
		addID(extractVideoIDFromTargetURL(target))
	}
	if len(ids) > 0 {
		return ids, token, nil
	}

	streams, err := fetchActiveBroadcasts(ctx, httpClient, apiBase, token)
	if err != nil && strings.Contains(err.Error(), "HTTP 401") {
		if newTok, refErr := c.handleUnauthorizedToken(ctx, token); refErr == nil && newTok != "" {
			token = newTok
			streams, err = fetchActiveBroadcasts(ctx, httpClient, apiBase, token)
		}
	}
	if err != nil {
		return nil, token, err
	}
	for _, s := range streams {
		addID(s.VideoID)
	}
	if len(ids) == 0 {
		return nil, token, errors.New("no active YouTube broadcast ID found")
	}
	return ids, token, nil
}

// UpdateBroadcastMetadata updates the title and/or description of the currently active YouTube broadcast(s)
// via YouTube Data API v3 GET + PUT /liveBroadcasts?part=snippet.
func (c *Connector) UpdateBroadcastMetadata(ctx context.Context, title, description string) error {
	cleanTitle := strings.TrimSpace(title)
	cleanDesc := strings.TrimSpace(description)
	if cleanTitle == "" && cleanDesc == "" {
		return errors.New("broadcast title or description is required")
	}

	httpClient, apiBase, token, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	broadcastIDs, token, err := c.resolveActiveBroadcastIDs(ctx, httpClient, apiBase, token)
	if err != nil {
		return err
	}

	oauth := c.oauthManager()
	var firstErr error
	succeeded := 0
	for _, bID := range broadcastIDs {
		getURL := fmt.Sprintf("%s/liveBroadcasts?part=snippet&id=%s", apiBase, url.QueryEscape(bID))
		getResp, updatedTok, gErr := doYouTubeRequestWithRetry(ctx, httpClient, oauth, token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, getURL, nil)
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			return req, nil
		})
		if gErr != nil {
			if firstErr == nil {
				firstErr = gErr
			}
			continue
		}
		token = updatedTok
		if getResp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(getResp.Body, 4096))
			_ = getResp.Body.Close()
			if firstErr == nil {
				firstErr = fmt.Errorf("youtube liveBroadcasts.list HTTP %d: %s", getResp.StatusCode, strings.TrimSpace(string(body)))
			}
			continue
		}
		var listParsed struct {
			Items []struct {
				ID      string         `json:"id"`
				Snippet map[string]any `json:"snippet"`
			} `json:"items"`
		}
		decErr := json.NewDecoder(io.LimitReader(getResp.Body, 128*1024)).Decode(&listParsed)
		_ = getResp.Body.Close()
		if decErr != nil || len(listParsed.Items) == 0 || listParsed.Items[0].Snippet == nil {
			if firstErr == nil {
				if decErr != nil {
					firstErr = decErr
				} else {
					firstErr = fmt.Errorf("youtube broadcast %q snippet not found", bID)
				}
			}
			continue
		}

		snippet := listParsed.Items[0].Snippet
		if cleanTitle != "" {
			snippet["title"] = cleanTitle
		}
		if cleanDesc != "" {
			snippet["description"] = cleanDesc
		}
		putBody, mErr := json.Marshal(map[string]any{
			"id":      bID,
			"snippet": snippet,
		})
		if mErr != nil {
			if firstErr == nil {
				firstErr = mErr
			}
			continue
		}
		putURL := apiBase + "/liveBroadcasts?part=snippet"
		putResp, updatedTok2, pErr := doYouTubeRequestWithRetry(ctx, httpClient, oauth, token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(putBody))
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Type", "application/json")
			return req, nil
		})
		if pErr != nil {
			if firstErr == nil {
				firstErr = pErr
			}
			continue
		}
		token = updatedTok2
		if putResp.StatusCode == http.StatusOK || putResp.StatusCode == http.StatusNoContent {
			_ = putResp.Body.Close()
			succeeded++
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(putResp.Body, 4096))
		_ = putResp.Body.Close()
		if firstErr == nil {
			firstErr = fmt.Errorf("youtube liveBroadcasts.update HTTP %d: %s", putResp.StatusCode, strings.TrimSpace(string(body)))
		}
	}

	if succeeded > 0 {
		return nil
	}
	if firstErr != nil {
		return firstErr
	}
	return errors.New("failed to update YouTube broadcast metadata")
}

// InsertCuepoint inserts an immediate ad-break cuepoint on active YouTube broadcast(s)
// via YouTube Data API v3 POST /liveBroadcasts/cuepoint.
func (c *Connector) InsertCuepoint(ctx context.Context, durationSec int) error {
	if durationSec <= 0 {
		durationSec = 30
	}
	httpClient, apiBase, token, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	broadcastIDs, token, err := c.resolveActiveBroadcastIDs(ctx, httpClient, apiBase, token)
	if err != nil {
		return err
	}

	raw, err := json.Marshal(map[string]any{
		"cueType":               "cueTypeAd",
		"durationSecs":          durationSec,
		"insertionOffsetTimeMs": 0,
	})
	if err != nil {
		return err
	}

	oauth := c.oauthManager()
	var firstErr error
	succeeded := 0
	for _, bID := range broadcastIDs {
		endpoint := fmt.Sprintf("%s/liveBroadcasts/cuepoint?id=%s", apiBase, url.QueryEscape(bID))
		resp, updatedTok, cErr := doYouTubeRequestWithRetry(ctx, httpClient, oauth, token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Type", "application/json")
			return req, nil
		})
		if cErr != nil {
			if firstErr == nil {
				firstErr = cErr
			}
			continue
		}
		token = updatedTok
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusCreated {
			_ = resp.Body.Close()
			succeeded++
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if firstErr == nil {
			firstErr = fmt.Errorf("youtube cuepoint HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
	}

	if succeeded > 0 {
		return nil
	}
	if firstErr != nil {
		return firstErr
	}
	return errors.New("failed to insert YouTube ad break cuepoint")
}
