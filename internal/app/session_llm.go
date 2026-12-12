package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

var errAppOllamaEmptyThinkContent = errors.New("ollama exhausted context while thinking")

func (s *Session) handlePluginLLMChat(ctx context.Context, req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
	if req == nil || len(req.GetMessages()) == 0 {
		return nil, errors.New("llm_chat requires at least one message")
	}

	msgs := make([]remote.LLMChatMessage, 0, len(req.GetMessages()))
	for _, m := range req.GetMessages() {
		if m == nil {
			continue
		}
		msgs = append(msgs, remote.LLMChatMessage{
			Role:    m.GetRole(),
			Content: m.GetContent(),
		})
	}
	if len(msgs) == 0 {
		return nil, errors.New("llm_chat requires at least one non-nil message")
	}

	priority := "low"
	if req.GetPriority() == pluginv1.LLMPriority_LLM_PRIORITY_NORMAL {
		priority = "normal"
	}

	remoteReq := remote.LLMChatRequest{
		Model:      strings.TrimSpace(req.GetModel()),
		Messages:   msgs,
		NumCtx:     int(req.GetNumCtx()),
		Think:      req.GetThink(),
		FormatJSON: req.GetFormatJson(),
		Priority:   priority,
	}
	if req.GetHasTemperature() {
		temp := req.GetTemperature()
		remoteReq.Temperature = &temp
	}
	if schemaStr := strings.TrimSpace(req.GetFormatSchemaJson()); schemaStr != "" {
		remoteReq.FormatSchema = json.RawMessage(schemaStr)
	}

	if cli := s.RemoteClient(); cli != nil && cli.Connected() && cli.Info().Capabilities.LLM {
		res, err := cli.LLMChat(ctx, remoteReq)
		if err != nil {
			return nil, err
		}
		return &pluginv1.LLMChatResponse{
			Content:      res.Content,
			Model:        res.Model,
			Provider:     res.Provider,
			PromptTokens: int32(res.PromptTokens),
			EvalTokens:   int32(res.EvalTokens),
			LatencyMs:    res.LatencyMs,
		}, nil
	}

	s.mu.RLock()
	var trCfg config.TranslationConfig
	if s.cfg != nil {
		trCfg = s.cfg.Translation
	}
	s.mu.RUnlock()

	ollamaURL, cfgModel := resolveLocalOllamaConfig(trCfg)
	if ollamaURL == "" {
		return nil, errors.New("no remote LLM worker connected and no enabled Ollama provider configured in Translation settings")
	}
	model := remoteReq.Model
	if model == "" {
		model = cfgModel
	}
	if model == "" {
		model = translate.DefaultOllamaModel
	}
	apiKey := strings.TrimSpace(s.TranslationProviderAPIKey(config.TranslationProviderOllama))

	// Serialize local Ollama plugin calls at low priority while respecting caller deadlines.
	release, err := s.acquirePluginLLMSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	res, err := callLocalOllamaChat(ctx, ollamaURL, model, apiKey, remoteReq)
	if err != nil {
		return nil, err
	}
	return &pluginv1.LLMChatResponse{
		Content:      res.Content,
		Model:        res.Model,
		Provider:     res.Provider,
		PromptTokens: int32(res.PromptTokens),
		EvalTokens:   int32(res.EvalTokens),
		LatencyMs:    res.LatencyMs,
	}, nil
}

func (s *Session) acquirePluginLLMSlot(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.pluginLLMSemOnce.Do(func() {
		s.pluginLLMSem = make(chan struct{}, 1)
	})
	select {
	case s.pluginLLMSem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-s.pluginLLMSem
			})
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func resolveLocalOllamaConfig(trCfg config.TranslationConfig) (endpointURL, model string) {
	for _, entry := range trCfg.Providers {
		if !entry.Enabled || config.NormalizeTranslationProvider(entry.Provider) != config.TranslationProviderOllama {
			continue
		}
		u := strings.TrimRight(strings.TrimSpace(entry.EndpointURL), "/")
		if u != "" {
			return u, strings.TrimSpace(entry.Model)
		}
	}
	if len(trCfg.Providers) == 0 && trCfg.Enabled && config.NormalizeTranslationProvider(trCfg.Provider) == config.TranslationProviderOllama {
		if u := strings.TrimRight(strings.TrimSpace(trCfg.EndpointURL), "/"); u != "" {
			return u, strings.TrimSpace(trCfg.Model)
		}
	}
	return "", ""
}

func resolveOllamaNativeChatURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("empty Ollama URL")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("invalid Ollama URL %q", rawURL)
	}
	p := strings.TrimRight(parsed.Path, "/")
	switch {
	case strings.HasSuffix(p, "/api/chat"):
		// already complete
	case strings.HasSuffix(p, "/v1/chat/completions"):
		p = strings.TrimSuffix(p, "/v1/chat/completions") + "/api/chat"
	case strings.HasSuffix(p, "/v1"):
		p = strings.TrimSuffix(p, "/v1") + "/api/chat"
	default:
		p += "/api/chat"
	}
	parsed.Path = p
	return parsed.String(), nil
}

func isLoopbackHostname(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func callLocalOllamaChat(ctx context.Context, ollamaURL, model, apiKey string, req remote.LLMChatRequest) (remote.LLMChatResponse, error) {
	chatURL, err := resolveOllamaNativeChatURL(ollamaURL)
	if err != nil {
		return remote.LLMChatResponse{}, err
	}
	parsedURL, _ := url.Parse(chatURL)
	if apiKey != "" && parsedURL.Scheme != "https" && !isLoopbackHostname(parsedURL.Hostname()) {
		return remote.LLMChatResponse{}, errors.New("refusing to send Ollama Bearer credential over non-loopback insecure http:// URL")
	}

	numCtx := req.NumCtx
	if numCtx <= 0 {
		numCtx = 4096
	}
	numCtx = min(max(numCtx, 512), 16384)

	temp := 0.35
	if req.Temperature != nil {
		temp = *req.Temperature
	}

	var format any
	if len(req.FormatSchema) > 0 {
		format = req.FormatSchema
	} else if req.FormatJSON {
		format = "json"
	}

	res, err := callLocalOllamaOnce(ctx, chatURL, parsedURL, model, apiKey, req.Messages, temp, numCtx, req.Think, format)
	if err != nil && req.Think && errors.Is(err, errAppOllamaEmptyThinkContent) {
		res, err = callLocalOllamaOnce(ctx, chatURL, parsedURL, model, apiKey, req.Messages, temp, numCtx, false, format)
	}
	return res, err
}

func callLocalOllamaOnce(
	ctx context.Context,
	chatURL string,
	parsedOrigin *url.URL,
	model string,
	apiKey string,
	messages []remote.LLMChatMessage,
	temp float64,
	numCtx int,
	think bool,
	format any,
) (remote.LLMChatResponse, error) {
	type chatOptions struct {
		NumCtx      int     `json:"num_ctx"`
		Temperature float64 `json:"temperature"`
	}
	type chatReq struct {
		Model     string                  `json:"model"`
		Messages  []remote.LLMChatMessage `json:"messages"`
		Stream    bool                    `json:"stream"`
		Think     *bool                   `json:"think,omitempty"`
		KeepAlive string                  `json:"keep_alive,omitempty"`
		Format    any                     `json:"format,omitempty"`
		Options   chatOptions             `json:"options"`
	}
	type chatResp struct {
		Message struct {
			Content  string `json:"content"`
			Thinking string `json:"thinking,omitempty"`
		} `json:"message"`
		DoneReason      string `json:"done_reason,omitempty"`
		PromptEvalCount int    `json:"prompt_eval_count"`
		EvalCount       int    `json:"eval_count"`
		Error           string `json:"error,omitempty"`
	}

	payload, err := json.Marshal(chatReq{
		Model:     model,
		Messages:  messages,
		Stream:    false,
		Think:     &think,
		KeepAlive: "30m",
		Format:    format,
		Options: chatOptions{
			NumCtx:      numCtx,
			Temperature: temp,
		},
	})
	if err != nil {
		return remote.LLMChatResponse{}, fmt.Errorf("marshal ollama chat request: %w", err)
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		reqCtx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, chatURL, bytes.NewReader(payload))
	if err != nil {
		return remote.LLMChatResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}

	httpCli := &http.Client{
		Timeout: 0,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if parsedOrigin == nil || !strings.EqualFold(req.URL.Scheme, parsedOrigin.Scheme) || !strings.EqualFold(req.URL.Host, parsedOrigin.Host) {
				return errors.New("cross-origin redirect rejected for Ollama chat")
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		},
	}

	start := time.Now()
	resp, err := httpCli.Do(httpReq)
	if err != nil {
		return remote.LLMChatResponse{}, fmt.Errorf("ollama chat failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return remote.LLMChatResponse{}, fmt.Errorf("ollama chat HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed chatResp
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return remote.LLMChatResponse{}, fmt.Errorf("decode ollama chat response: %w", err)
	}
	if parsed.Error != "" {
		return remote.LLMChatResponse{}, fmt.Errorf("ollama chat error: %s", parsed.Error)
	}

	content := strings.TrimSpace(parsed.Message.Content)
	if content == "" {
		if think && (strings.TrimSpace(parsed.Message.Thinking) != "" || parsed.DoneReason == "length") {
			return remote.LLMChatResponse{}, errAppOllamaEmptyThinkContent
		}
		return remote.LLMChatResponse{}, errors.New("ollama chat returned empty content")
	}

	return remote.LLMChatResponse{
		Content:      content,
		Model:        model,
		Provider:     "Ollama (" + model + ")",
		PromptTokens: parsed.PromptEvalCount,
		EvalTokens:   parsed.EvalCount,
		LatencyMs:    time.Since(start).Milliseconds(),
	}, nil
}
