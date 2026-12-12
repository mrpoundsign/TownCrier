package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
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
		return nil, errors.New("no remote LLM worker connected and no Ollama URL configured in Translation settings")
	}
	model := remoteReq.Model
	if model == "" {
		model = cfgModel
	}
	if model == "" {
		model = translate.DefaultOllamaModel
	}

	// Serialize local Ollama plugin calls at low priority when not routed through remote worker.
	s.pluginLLMMu.Lock()
	defer s.pluginLLMMu.Unlock()

	res, err := callLocalOllamaChat(ctx, ollamaURL, model, remoteReq)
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

func resolveLocalOllamaConfig(trCfg config.TranslationConfig) (endpointURL, model string) {
	var fallbackURL, fallbackModel string
	for _, entry := range trCfg.Providers {
		if config.NormalizeTranslationProvider(entry.Provider) != config.TranslationProviderOllama {
			continue
		}
		u := strings.TrimRight(strings.TrimSpace(entry.EndpointURL), "/")
		m := strings.TrimSpace(entry.Model)
		if entry.Enabled && u != "" {
			return u, m
		}
		if fallbackURL == "" && u != "" {
			fallbackURL = u
			fallbackModel = m
		}
	}
	if fallbackURL != "" {
		return fallbackURL, fallbackModel
	}
	if config.NormalizeTranslationProvider(trCfg.Provider) == config.TranslationProviderOllama {
		return strings.TrimRight(strings.TrimSpace(trCfg.EndpointURL), "/"), strings.TrimSpace(trCfg.Model)
	}
	return "", ""
}

func callLocalOllamaChat(ctx context.Context, ollamaURL, model string, req remote.LLMChatRequest) (remote.LLMChatResponse, error) {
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

	res, err := callLocalOllamaOnce(ctx, ollamaURL, model, req.Messages, temp, numCtx, req.Think, format)
	if err != nil && req.Think && errors.Is(err, errAppOllamaEmptyThinkContent) {
		res, err = callLocalOllamaOnce(ctx, ollamaURL, model, req.Messages, temp, numCtx, false, format)
	}
	return res, err
}

func callLocalOllamaOnce(
	ctx context.Context,
	ollamaURL, model string,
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
		reqCtx, cancel = context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
	}

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, ollamaURL+"/api/chat", bytes.NewReader(payload))
	if err != nil {
		return remote.LLMChatResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	start := time.Now()
	resp, err := (&http.Client{Timeout: 0}).Do(httpReq)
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
