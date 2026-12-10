package translate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	defaultAutoOllamaSystemPrompt = "Filter and translate livestream chat into spoken {{target_name}} ({{target_lang}}). Output EXACTLY 2 lines:\n" +
		"Line 1: LANG: <ISO2 source language code of any non-{{target_name}} language/script in the input; {{target_lang}} if only {{target_name}}/slang; none ONLY for gamertags/handles/URLs/numbers/gibberish>\n" +
		"Line 2: OUT: SKIP (when LANG is {{target_lang}} or none) OR OUT: <faithful {{target_name}} translation>\n" +
		"Rules:\n" +
		"- Any message in Cyrillic, CJK, Kana, Hangul, or non-{{target_name}} words (even a single lowercase Cyrillic/CJK/Kana slang word, censored fragment, or laugh like 'www', '（笑）', 'ㅋㅋ', '草') is NEVER none — detect its source language and translate its actual meaning.\n" +
		"- {{target_name}} sentences that only @mention a foreign display name are LANG: {{target_lang}} -> OUT: SKIP.\n" +
		"- Replace foreign laughs ('jaja', 'kkk', 'mdr', 'wkwk', 'ㅋㅋ', '草', '（笑）') with natural spoken laughter ({{target_laugh}}); never echo raw 'kkk', 'mdr', 'wkwk', or 'jaja'.\n" +
		"- NEVER invent laughter or filler praise when translating non-laugh messages.\n" +
		"- Translate literally and completely: preserve every modifier, proper name, katakana loanword, and game term (e.g. PvE, Tarkov) accurately.\n" +
		"- Language names in {{target_name}} (even with '?' or '*' like 'French*' or 'Spanish?') and {{target_name}}-only slang/corrections are LANG: {{target_lang}} -> OUT: SKIP.\n" +
		"- NEVER output control tokens (/no_think, <think>), markdown bold, or meta-commentary."

	defaultForceOllamaSystemPrompt = "You are a livestream chat translator. Translate the user's message into natural {{target_name}} ({{target_lang}}) for text-to-speech, preserving every modifier, proper name, katakana loanword, and game term accurately while converting internet slang and laugh expressions ('jaja', 'kkkk', 'ptdr', '草', '8888', 'mdr', 'wkwk', '（笑）') into natural spoken equivalents ({{target_laugh}}; never echo raw 'kkk', 'mdr', 'ptdr', 'wkwk', or 'jaja'). Output ONLY the translated text with no quotes, control tags (/no_think, <think>), or explanations."
)

// OllamaFewShotExample defines a single user/assistant prompt pair for Ollama translation few-shotting.
type OllamaFewShotExample struct {
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// OllamaPromptConfig configures custom Ollama system prompts, few-shot examples, sampling temperature,
// and reasoning effort for worker-side or local translation tuning.
type OllamaPromptConfig struct {
	SystemPrompt      string                 `json:"system_prompt,omitempty"`
	ForceSystemPrompt string                 `json:"force_system_prompt,omitempty"`
	FewShot           []OllamaFewShotExample `json:"few_shot,omitempty"`
	Temperature       *float64               `json:"temperature,omitempty"`
	ReasoningEffort   string                 `json:"reasoning_effort,omitempty"`
}

// Clone returns a deep copy of OllamaPromptConfig (or nil if c is nil).
func (c *OllamaPromptConfig) Clone() *OllamaPromptConfig {
	if c == nil {
		return nil
	}
	cp := *c
	if c.Temperature != nil {
		t := *c.Temperature
		cp.Temperature = &t
	}
	if len(c.FewShot) > 0 {
		cp.FewShot = append([]OllamaFewShotExample(nil), c.FewShot...)
	}
	return &cp
}

// LoadOllamaPromptConfig reads and validates a JSON OllamaPromptConfig file (up to 1 MiB).
func LoadOllamaPromptConfig(path string) (*OllamaPromptConfig, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, errors.New("ollama prompt config path is empty")
	}
	f, err := os.Open(trimmed)
	if err != nil {
		return nil, fmt.Errorf("open ollama prompt config: %w", err)
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read ollama prompt config: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, fmt.Errorf("ollama prompt config %s is empty", trimmed)
	}

	var cfg OllamaPromptConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("decode ollama prompt config: %w", err)
	}
	return &cfg, nil
}

type openAIChatRequest struct {
	Model           string              `json:"model"`
	Messages        []openAIChatMessage `json:"messages"`
	Temperature     float64             `json:"temperature"`
	Stream          bool                `json:"stream"`
	ReasoningEffort string              `json:"reasoning_effort,omitempty"`
}

type openAIChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIChatResponse struct {
	Choices []struct {
		Message openAIChatMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func defaultTargetLaughExamples(targetCode string) string {
	if targetCode == "es" {
		return "'jaja'/'jajaja'"
	}
	return "'haha'/'hahaha'"
}

func defaultOllamaFewShot(targetLang string) []OllamaFewShotExample {
	switch NormalizeLangCode(targetLang) {
	case "en":
		return []OllamaFewShotExample{
			{User: "bruh lol nice clutch", Assistant: "LANG: en\nOUT: SKIP"},
			{User: "PixelKnight77", Assistant: "LANG: none\nOUT: SKIP"},
			{User: "Korean*", Assistant: "LANG: en\nOUT: SKIP"},
			{User: "ptdr quel move", Assistant: "LANG: fr\nOUT: Hahaha, what a play!"},
			{User: "まじでそれな", Assistant: "LANG: ja\nOUT: Seriously, right?"},
			{User: "Привет", Assistant: "LANG: ru\nOUT: Hi!"},
			{User: "жиза", Assistant: "LANG: ru\nOUT: So relatable."},
			{User: "スーパー・ブラック・ドラゴン", Assistant: "LANG: ja\nOUT: Super Black Dragon"},
			{User: "¿Qué tal todo hoy?", Assistant: "LANG: es\nOUT: How is everything today?"},
		}
	case "es":
		return []OllamaFewShotExample{
			{User: "buena esa amigo", Assistant: "LANG: es\nOUT: SKIP"},
			{User: "PixelKnight77", Assistant: "LANG: none\nOUT: SKIP"},
			{User: "Inglés*", Assistant: "LANG: es\nOUT: SKIP"},
			{User: "ptdr quel move", Assistant: "LANG: fr\nOUT: ¡Jajaja, qué jugada!"},
			{User: "まじでそれな", Assistant: "LANG: ja\nOUT: En serio, ¿verdad?"},
			{User: "Привет", Assistant: "LANG: ru\nOUT: ¡Hola!"},
			{User: "жиза", Assistant: "LANG: ru\nOUT: Qué real."},
			{User: "スーパー・ブラック・ドラゴン", Assistant: "LANG: ja\nOUT: Súper Dragón Negro"},
			{User: "How is everything today?", Assistant: "LANG: en\nOUT: ¿Cómo está todo hoy?"},
		}
	case "fr":
		return []OllamaFewShotExample{
			{User: "bien joué mec", Assistant: "LANG: fr\nOUT: SKIP"},
			{User: "PixelKnight77", Assistant: "LANG: none\nOUT: SKIP"},
			{User: "Anglais*", Assistant: "LANG: fr\nOUT: SKIP"},
			{User: "まじでそれな", Assistant: "LANG: ja\nOUT: Sérieux, carrément."},
			{User: "Привет", Assistant: "LANG: ru\nOUT: Salut !"},
			{User: "How is everything today?", Assistant: "LANG: en\nOUT: Comment ça va aujourd'hui ?"},
		}
	default:
		return []OllamaFewShotExample{
			{User: "PixelKnight77", Assistant: "LANG: none\nOUT: SKIP"},
			{User: "asdfghjkl", Assistant: "LANG: none\nOUT: SKIP"},
		}
	}
}

func buildOllamaPromptMessages(text string, opts Options) ([]openAIChatMessage, float64, string) {
	targetCode := NormalizeLangCode(opts.TargetLang)
	if targetCode == "" {
		targetCode = opts.TargetLang
	}
	targetName := LanguageName(opts.TargetLang)
	repl := strings.NewReplacer(
		"{{target_name}}", targetName,
		"{{target_lang}}", targetCode,
		"{{target_laugh}}", defaultTargetLaughExamples(targetCode),
	)

	temp := 0.0
	reasoningEffort := "none"
	var customSys, customForceSys string
	var customFew []OllamaFewShotExample
	if opts.OllamaPrompt != nil {
		if opts.OllamaPrompt.Temperature != nil {
			temp = *opts.OllamaPrompt.Temperature
		}
		if re := strings.TrimSpace(opts.OllamaPrompt.ReasoningEffort); re != "" {
			if strings.EqualFold(re, "default") || strings.EqualFold(re, "auto") {
				reasoningEffort = ""
			} else {
				reasoningEffort = re
			}
		}
		customSys = strings.TrimSpace(opts.OllamaPrompt.SystemPrompt)
		customForceSys = strings.TrimSpace(opts.OllamaPrompt.ForceSystemPrompt)
		customFew = opts.OllamaPrompt.FewShot
	}

	var sysPrompt string
	var fewShot []OllamaFewShotExample
	if opts.ForceTranslate {
		if customForceSys != "" {
			sysPrompt = repl.Replace(customForceSys)
		} else {
			sysPrompt = repl.Replace(defaultForceOllamaSystemPrompt)
		}
	} else {
		if customSys != "" {
			sysPrompt = repl.Replace(customSys)
		} else {
			sysPrompt = repl.Replace(defaultAutoOllamaSystemPrompt)
		}
		switch {
		case len(customFew) > 0:
			fewShot = customFew
		case customSys == "":
			fewShot = defaultOllamaFewShot(targetCode)
		}
	}

	msgs := make([]openAIChatMessage, 0, 2+len(fewShot)*2)
	msgs = append(msgs, openAIChatMessage{Role: "system", Content: sysPrompt})
	for _, ex := range fewShot {
		u := strings.TrimSpace(repl.Replace(ex.User))
		a := strings.TrimSpace(repl.Replace(ex.Assistant))
		if u == "" || a == "" {
			continue
		}
		msgs = append(msgs,
			openAIChatMessage{Role: "user", Content: u},
			openAIChatMessage{Role: "assistant", Content: a},
		)
	}
	msgs = append(msgs, openAIChatMessage{Role: "user", Content: text})
	return msgs, temp, reasoningEffort
}

func stripSurroundingQuotes(s string) string {
	return strings.Trim(strings.TrimSpace(s), "\"“”'")
}

func parseOllamaResponse(raw, targetLang, fallbackSource string, forceTranslate bool) (translated, sourceLang string, skipped bool) {
	trimmedRaw := strings.TrimSpace(raw)
	if trimmedRaw == "" {
		return "", fallbackSource, false
	}

	var langCode string
	var outLine string
	var hasOut bool

	for line := range strings.SplitSeq(trimmedRaw, "\n") {
		ls := strings.TrimSpace(line)
		upper := strings.ToUpper(ls)
		switch {
		case strings.HasPrefix(upper, "LANG:"):
			val := strings.TrimSpace(ls[len("LANG:"):])
			langCode = strings.ToLower(stripSurroundingQuotes(val))
		case strings.HasPrefix(upper, "OUT:"):
			outLine = strings.TrimSpace(ls[len("OUT:"):])
			hasOut = true
		}
	}

	outText := trimmedRaw
	if hasOut {
		outText = outLine
	}
	outText = stripSurroundingQuotes(outText)

	normTarget := NormalizeLangCode(targetLang)
	normDetected := NormalizeLangCode(langCode)
	if !forceTranslate {
		if strings.EqualFold(strings.TrimRight(outText, ".!"), "SKIP") ||
			langCode == "none" ||
			(normDetected != "" && normTarget != "" && normDetected == normTarget) {
			return "", targetLang, true
		}
	}

	resolvedSource := fallbackSource
	if normDetected != "" && langCode != "none" {
		resolvedSource = normDetected
	}
	return outText, resolvedSource, false
}

func (s *Service) translateOllama(ctx context.Context, text string, opts Options) (Result, error) {
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()

	if dl, hasDeadline := ctx.Deadline(); hasDeadline && client.Timeout > 0 && time.Until(dl) > client.Timeout {
		cloned := *client
		cloned.Timeout = 0
		client = &cloned
	}

	endpoint := strings.TrimSpace(opts.EndpointURL)
	if endpoint == "" {
		endpoint = DefaultOllamaURL
	}
	endpoint = strings.TrimRight(endpoint, "/")
	switch {
	case strings.HasSuffix(endpoint, "/v1/chat/completions"):
		// already complete
	case strings.HasSuffix(endpoint, "/v1"):
		endpoint += "/chat/completions"
	default:
		endpoint += "/v1/chat/completions"
	}

	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = DefaultOllamaModel
	}

	msgs, temp, reasoningEffort := buildOllamaPromptMessages(text, opts)
	reqBody := openAIChatRequest{
		Model:           model,
		Messages:        msgs,
		Temperature:     temp,
		Stream:          false,
		ReasoningEffort: reasoningEffort,
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return Result{}, fmt.Errorf("marshal ollama request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return Result{}, fmt.Errorf("create ollama request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey := strings.TrimSpace(opts.APIKey); apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("ollama request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Result{}, fmt.Errorf("ollama HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed openAIChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return Result{}, fmt.Errorf("decode ollama response: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return Result{}, fmt.Errorf("ollama API error: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return Result{}, errors.New("ollama returned no choices")
	}

	out, sourceLang, skipped := parseOllamaResponse(
		parsed.Choices[0].Message.Content,
		opts.TargetLang,
		opts.SourceLang,
		opts.ForceTranslate,
	)
	if skipped {
		return Result{
			TranslatedText: "",
			SourceLang:     opts.TargetLang,
		}, nil
	}
	if out == "" {
		return Result{}, errors.New("ollama returned empty translation")
	}

	return Result{
		TranslatedText: out,
		SourceLang:     sourceLang,
	}, nil
}
