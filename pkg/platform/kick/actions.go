package kick

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// CustomReward represents a Kick channel reward returned by Kick Public API v1.
type CustomReward struct {
	ID                  string `json:"id"`
	Title               string `json:"title"`
	Cost                int    `json:"cost"`
	Prompt              string `json:"prompt"`
	IsEnabled           bool   `json:"is_enabled"`
	IsPaused            bool   `json:"is_paused"`
	IsUserInputRequired bool   `json:"is_user_input_required"`
}

// ListCustomRewards fetches Kick channel rewards via GET /public/v1/channels/rewards.
// Returns an empty slice without error when Kick reports no rewards or endpoint unavailability (404/204).
func (c *Connector) ListCustomRewards(ctx context.Context) ([]CustomReward, error) {
	httpClient, apiBase, token, oauth, err := c.resolveModContext(ctx)
	if err != nil {
		return nil, err
	}

	endpoint := apiBase + "/channels/rewards"
	resp, err := doKickRequestWithRetry(ctx, httpClient, oauth, token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("kick list custom rewards HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var rawResp struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&rawResp); err != nil {
		return nil, err
	}
	rewards := make([]CustomReward, 0, len(rawResp.Data))
	for _, item := range rawResp.Data {
		title := strings.TrimSpace(asString(item["title"]))
		if title == "" {
			title = strings.TrimSpace(asString(item["name"]))
		}
		if title == "" {
			continue
		}
		prompt := strings.TrimSpace(asString(item["prompt"]))
		if prompt == "" {
			prompt = strings.TrimSpace(asString(item["description"]))
		}
		enabled := true
		if b, ok := item["is_enabled"].(bool); ok {
			enabled = b
		} else if b, ok := item["enabled"].(bool); ok {
			enabled = b
		}
		paused, _ := item["is_paused"].(bool)
		inputReq, _ := item["is_user_input_required"].(bool)
		cost := asInt(item["cost"])
		if cost == 0 {
			if f, ok := item["cost"].(float64); ok {
				cost = int(f)
			} else if s := strings.TrimSpace(asString(item["cost"])); s != "" {
				cost, _ = strconv.Atoi(s)
			}
		}
		rewards = append(rewards, CustomReward{
			ID:                  strings.TrimSpace(asString(item["id"])),
			Title:               title,
			Cost:                cost,
			Prompt:              prompt,
			IsEnabled:           enabled,
			IsPaused:            paused,
			IsUserInputRequired: inputReq,
		})
	}
	return rewards, nil
}

type kickSendChatRequest struct {
	BroadcasterUserID int64  `json:"broadcaster_user_id"`
	Content           string `json:"content"`
	ReplyToMessageID  string `json:"reply_to_message_id,omitempty"`
	Type              string `json:"type"`
}

// SendChatMessage posts a message (with optional reply parent ID) via Kick Public API v1 POST /public/v1/chat.
func (c *Connector) SendChatMessage(ctx context.Context, text, replyToMessageID string) error {
	msg := strings.TrimSpace(text)
	if msg == "" {
		return errors.New("empty Kick chat message")
	}

	httpClient, apiBase, token, oauth, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	broadcasterID, err := c.resolveBroadcasterUserID(ctx, oauth)
	if err != nil {
		return fmt.Errorf("resolve Kick broadcaster_user_id: %w", err)
	}

	payload := kickSendChatRequest{
		BroadcasterUserID: broadcasterID,
		Content:           msg,
		ReplyToMessageID:  strings.TrimSpace(replyToMessageID),
		Type:              "user",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	endpoint := apiBase + "/chat"
	resp, err := doKickRequestWithRetry(ctx, httpClient, oauth, token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("kick send chat HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
