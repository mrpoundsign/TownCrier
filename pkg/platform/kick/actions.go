package kick

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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

// ChannelLookupInfo holds public channel metadata returned by Kick GET /public/v1/channels.
type ChannelLookupInfo struct {
	BroadcasterUserID int64
	Slug              string
	Username          string
	StreamTitle       string
	Category          string
}

// LookupChannel queries Kick channel metadata for slug via GET /public/v1/channels?slug=...
func (c *Connector) LookupChannel(ctx context.Context, slug string) (ChannelLookupInfo, bool, error) {
	clean := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(slug), "@")))
	if clean == "" {
		return ChannelLookupInfo{}, false, errors.New("kick target channel slug is required")
	}

	httpClient, apiBase, token, oauth, err := c.resolveModContext(ctx)
	if err != nil {
		return ChannelLookupInfo{}, false, err
	}
	endpoint := apiBase + "/channels?slug=" + url.QueryEscape(clean)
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
		return ChannelLookupInfo{}, false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNoContent {
		return ChannelLookupInfo{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ChannelLookupInfo{}, false, fmt.Errorf("kick lookup channel HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Data []struct {
			BroadcasterUserID int64  `json:"broadcaster_user_id"`
			Slug              string `json:"slug"`
			StreamTitle       string `json:"stream_title"`
			Category          *struct {
				Name string `json:"name"`
			} `json:"category"`
			Stream *struct {
				Title string `json:"title"`
			} `json:"stream"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 128*1024)).Decode(&parsed); err != nil {
		return ChannelLookupInfo{}, false, err
	}
	if len(parsed.Data) == 0 {
		return ChannelLookupInfo{}, false, nil
	}
	item := parsed.Data[0]
	resolvedSlug := strings.TrimSpace(item.Slug)
	if resolvedSlug == "" {
		resolvedSlug = clean
	}
	title := strings.TrimSpace(item.StreamTitle)
	if title == "" && item.Stream != nil {
		title = strings.TrimSpace(item.Stream.Title)
	}
	var catName string
	if item.Category != nil {
		catName = strings.TrimSpace(item.Category.Name)
	}
	return ChannelLookupInfo{
		BroadcasterUserID: item.BroadcasterUserID,
		Slug:              resolvedSlug,
		Username:          resolvedSlug,
		StreamTitle:       title,
		Category:          catName,
	}, true, nil
}

// ResolveCategoryID resolves a Kick category name (or numeric ID) to its numeric category ID via GET /public/v1/categories.
func (c *Connector) ResolveCategoryID(ctx context.Context, categoryOrID string) (int, error) {
	clean := strings.TrimSpace(categoryOrID)
	if clean == "" {
		return 0, nil
	}
	if id, err := strconv.Atoi(clean); err == nil && id > 0 {
		return id, nil
	}

	httpClient, apiBase, token, oauth, err := c.resolveModContext(ctx)
	if err != nil {
		return 0, err
	}
	endpoint := apiBase + "/categories?q=" + url.QueryEscape(clean)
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
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return 0, fmt.Errorf("kick resolve category HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Data []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 128*1024)).Decode(&parsed); err != nil {
		return 0, err
	}
	for _, cat := range parsed.Data {
		if strings.EqualFold(strings.TrimSpace(cat.Name), clean) && cat.ID > 0 {
			return cat.ID, nil
		}
	}
	for _, cat := range parsed.Data {
		if cat.ID > 0 {
			return cat.ID, nil
		}
	}
	return 0, fmt.Errorf("kick category %q not found", clean)
}

// UpdateChannelInfo updates Kick livestream title, category, and/or custom tags via PATCH /public/v1/channels.
func (c *Connector) UpdateChannelInfo(ctx context.Context, title, categoryOrID string, tags []string) error {
	cleanTitle := strings.TrimSpace(title)
	cleanCat := strings.TrimSpace(categoryOrID)
	var cleanTags []string
	for _, t := range tags {
		if s := strings.TrimSpace(t); s != "" {
			cleanTags = append(cleanTags, s)
		}
	}
	if cleanTitle == "" && cleanCat == "" && len(cleanTags) == 0 {
		return errors.New("update Kick channel info requires a title, category, or at least one tag")
	}

	payload := make(map[string]any, 3)
	if cleanTitle != "" {
		payload["stream_title"] = cleanTitle
	}
	if cleanCat != "" {
		catID, err := c.ResolveCategoryID(ctx, cleanCat)
		if err != nil {
			return err
		}
		if catID > 0 {
			payload["category_id"] = catID
		}
	}
	if len(cleanTags) > 0 {
		payload["custom_tags"] = cleanTags
	}

	httpClient, apiBase, token, oauth, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := apiBase + "/channels"
	resp, err := doKickRequestWithRetry(ctx, httpClient, oauth, token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPatch, endpoint, bytes.NewReader(raw))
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

	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("kick update channel info HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// UpdateCustomRewardState enables, disables, pauses, or unpauses a Kick channel reward via PATCH /public/v1/channels/rewards/{id}.
func (c *Connector) UpdateCustomRewardState(ctx context.Context, rewardIDOrTitle, mode string) (resolvedTitle string, err error) {
	clean := strings.TrimSpace(rewardIDOrTitle)
	if clean == "" {
		return "", errors.New("kick reward ID or title is required")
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
			return "", fmt.Errorf("kick custom reward %q not found", clean)
		}
	}

	httpClient, apiBase, token, oauth, err := c.resolveModContext(ctx)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(patchBody)
	if err != nil {
		return "", err
	}
	endpoint := apiBase + "/channels/rewards/" + url.PathEscape(rewardID)
	resp, err := doKickRequestWithRetry(ctx, httpClient, oauth, token, func(tok string) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPatch, endpoint, bytes.NewReader(raw))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("kick update custom reward HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resolvedTitle, nil
}

// StartAdBreak triggers a commercial ad break on the broadcaster's Kick channel via POST /public/v1/ads/ad-break.
func (c *Connector) StartAdBreak(ctx context.Context, durationSec int) error {
	if durationSec <= 0 {
		durationSec = 60
	}

	httpClient, apiBase, token, oauth, err := c.resolveModContext(ctx)
	if err != nil {
		return err
	}
	broadcasterID, err := c.resolveBroadcasterUserID(ctx, oauth)
	if err != nil {
		return fmt.Errorf("resolve Kick broadcaster_user_id: %w", err)
	}

	raw, err := json.Marshal(map[string]any{
		"broadcaster_user_id": broadcasterID,
		"duration":            durationSec,
	})
	if err != nil {
		return err
	}

	endpoint := apiBase + "/ads/ad-break"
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
		return fmt.Errorf("kick ad break HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
