package stt

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	// MaxPromptBytes caps sanitized Whisper initial_prompt payloads to keep them safely
	// within Whisper's 224-token decoder prompt window across multilingual scripts.
	MaxPromptBytes      = 400
	maxVocabPromptBytes = 280
	maxRecentPromptWords = 20
)

// TranscribeOptions supplies optional per-utterance hints to an STT Engine.
type TranscribeOptions struct {
	Prompt string
}

// PromptEngine is optionally implemented by STT engines that accept per-utterance
// stateless initial_prompt hints without carrying decoder context across calls.
type PromptEngine interface {
	Engine
	TranscribeWithOptions(samples []float32, sampleRate int, spokenLangs []string, opts TranscribeOptions) (Transcript, error)
}

// PromptBuildInput describes the client-owned vocabulary and optional speech context
// used to construct a bounded Whisper initial_prompt.
type PromptBuildInput struct {
	CustomTerms          []string
	CanonicalAliases     []string
	AutoSeedChatters     []string
	AutoSeedVoicePhrases []string
	RecentSpeech         string
}

// TranscribeWithOptions dispatches to PromptEngine when supported by eng, or falls back
// cleanly to eng.Transcribe when the backend does not accept prompt hints.
func TranscribeWithOptions(eng Engine, samples []float32, sampleRate int, spokenLangs []string, opts TranscribeOptions) (Transcript, error) {
	if eng == nil {
		return Transcript{}, ErrEngineClosed
	}
	if pe, ok := eng.(PromptEngine); ok {
		return pe.TranscribeWithOptions(samples, sampleRate, spokenLangs, opts)
	}
	return eng.Transcribe(samples, sampleRate, spokenLangs)
}

// SanitizePrompt strips control characters, collapses whitespace, and truncates safely
// on a UTF-8 word/rune boundary to at most MaxPromptBytes bytes.
func SanitizePrompt(raw string) string {
	return sanitizePromptLimit(raw, MaxPromptBytes)
}

func sanitizePromptLimit(raw string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	var cleaned strings.Builder
	cleaned.Grow(len(raw))
	for _, r := range raw {
		if r == utf8.RuneError {
			continue
		}
		if unicode.IsControl(r) {
			if r == '\n' || r == '\r' || r == '\t' {
				cleaned.WriteByte(' ')
			}
			continue
		}
		cleaned.WriteRune(r)
	}
	collapsed := strings.Join(strings.Fields(cleaned.String()), " ")
	if collapsed == "" {
		return ""
	}
	return truncateUTF8AtBoundary(collapsed, maxBytes)
}

func truncateUTF8AtBoundary(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	cut := 0
	lastSpace := -1
	for i, r := range s {
		end := i + utf8.RuneLen(r)
		if end > maxBytes {
			break
		}
		cut = end
		if unicode.IsSpace(r) {
			lastSpace = i
		}
	}
	if lastSpace > 0 && lastSpace >= cut/2 {
		return strings.TrimSpace(s[:lastSpace])
	}
	return strings.TrimSpace(s[:cut])
}

func normalizeVocabTerm(raw string) string {
	return SanitizePrompt(raw)
}

func isValidChatterSeed(raw string) (string, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	clean := normalizeVocabTerm(trimmed)
	if clean == "" {
		return "", false
	}
	runeCount := 0
	hasLetter := false
	for _, r := range clean {
		runeCount++
		if unicode.IsLetter(r) {
			hasLetter = true
		}
	}
	if runeCount < 3 || !hasLetter {
		return "", false
	}
	return clean, true
}

// BuildPrompt assembles a bounded stateless Whisper initial_prompt prioritizing custom
// terms, canonical alias targets, voice command phrases, and active chat usernames,
// optionally followed by a trimmed recent-speech tail.
// The returned echoTerms slice excludes AutoSeedVoicePhrases so spoken wake-word + voice-command
// combinations (e.g. "Octothorpe, say hello." or "octo clip that") are never rejected as echoes.
func BuildPrompt(in PromptBuildInput) (string, []string) {
	recentTail := trimLastWords(sanitizePromptLimit(in.RecentSpeech, MaxPromptBytes), maxRecentPromptWords)
	vocabBudget := MaxPromptBytes
	if recentTail != "" {
		vocabBudget = maxVocabPromptBytes
	}

	type candidate struct {
		term    string
		isVoice bool
	}
	var candidates []candidate
	seenIdx := make(map[string]int)
	addCandidate := func(term string, isVoice bool) {
		if term == "" {
			return
		}
		key := strings.ToLower(term)
		if idx, ok := seenIdx[key]; ok {
			if isVoice {
				candidates[idx].isVoice = true
			}
			return
		}
		seenIdx[key] = len(candidates)
		candidates = append(candidates, candidate{term: term, isVoice: isVoice})
	}

	for _, raw := range in.CustomTerms {
		addCandidate(normalizeVocabTerm(raw), false)
	}
	for _, raw := range in.CanonicalAliases {
		addCandidate(normalizeVocabTerm(raw), false)
	}
	for _, raw := range in.AutoSeedVoicePhrases {
		addCandidate(normalizeVocabTerm(raw), true)
	}
	for _, raw := range in.AutoSeedChatters {
		if handle, ok := isValidChatterSeed(raw); ok {
			addCandidate(handle, false)
		}
	}

	var echoTerms []string
	var vocabBuilder strings.Builder
	for _, cand := range candidates {
		sepLen := 0
		if vocabBuilder.Len() > 0 {
			sepLen = 2 // ", "
		}
		// Reserve 1 byte for trailing "." on the assembled glossary sentence.
		if vocabBuilder.Len()+sepLen+len(cand.term)+1 > vocabBudget {
			continue
		}
		if vocabBuilder.Len() > 0 {
			vocabBuilder.WriteString(", ")
		}
		vocabBuilder.WriteString(cand.term)
		if !cand.isVoice {
			echoTerms = append(echoTerms, cand.term)
		}
	}

	var vocabPart string
	if vocabBuilder.Len() > 0 {
		vocabPart = vocabBuilder.String() + "."
	}

	var assembled string
	switch {
	case vocabPart != "" && recentTail != "":
		assembled = vocabPart + " " + recentTail
	case vocabPart != "":
		assembled = vocabPart
	default:
		assembled = recentTail
	}
	return SanitizePrompt(assembled), echoTerms
}

func trimLastWords(s string, maxWords int) string {
	if s == "" || maxWords <= 0 {
		return ""
	}
	words := strings.Fields(s)
	if len(words) <= maxWords {
		return strings.Join(words, " ")
	}
	return strings.Join(words[len(words)-maxWords:], " ")
}

func tokenizePromptEchoWords(s string) []string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}
	for _, r := range s {
		if unicode.IsSpace(r) || r == ',' || r == '.' || r == ';' || r == ':' || r == '!' || r == '?' {
			flush()
			continue
		}
		cur.WriteRune(r)
	}
	flush()
	return tokens
}

// IsPromptEcho reports whether text looks like Whisper regurgitating multiple glossary
// prompt terms verbatim on breath/silence (e.g. "MrPoundsign, TownCrier, CrowdDJ.").
// Single glossary words spoken normally are never rejected.
func IsPromptEcho(text string, glossaryTerms []string) bool {
	if len(glossaryTerms) == 0 {
		return false
	}
	textTokens := tokenizePromptEchoWords(text)
	if len(textTokens) < 2 {
		return false
	}

	termTokens := make([][]string, 0, len(glossaryTerms))
	for _, term := range glossaryTerms {
		toks := tokenizePromptEchoWords(term)
		if len(toks) > 0 {
			termTokens = append(termTokens, toks)
		}
	}
	if len(termTokens) == 0 {
		return false
	}
	slices.SortStableFunc(termTokens, func(a, b []string) int {
		return len(b) - len(a)
	})

	pos := 0
	matchedTerms := 0
	for pos < len(textTokens) {
		matchedLen := 0
		for _, candidate := range termTokens {
			if pos+len(candidate) > len(textTokens) {
				continue
			}
			if slices.Equal(textTokens[pos:pos+len(candidate)], candidate) {
				matchedLen = len(candidate)
				break
			}
		}
		if matchedLen == 0 {
			return false
		}
		pos += matchedLen
		matchedTerms++
	}
	return matchedTerms >= 2
}

func isAliasWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// SplitCamelCase splits a single-token CamelCase or PascalCase identifier on case
// transitions (lower->Upper and UPPER->Upper+lower), returning nil if the term
// has spaces, non-alphanumeric characters, or fewer than 2 parts.
func SplitCamelCase(term string) []string {
	trimmed := strings.TrimSpace(term)
	if trimmed == "" || strings.ContainsFunc(trimmed, unicode.IsSpace) {
		return nil
	}
	runes := []rune(trimmed)
	if len(runes) < 2 {
		return nil
	}
	for _, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return nil
		}
	}

	var parts []string
	start := 0
	for i := 1; i < len(runes); i++ {
		prev := runes[i-1]
		cur := runes[i]
		var next rune
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		isBoundary := (unicode.IsLower(prev) && unicode.IsUpper(cur)) ||
			(unicode.IsUpper(prev) && unicode.IsUpper(cur) && next != 0 && unicode.IsLower(next))
		if isBoundary {
			parts = append(parts, string(runes[start:i]))
			start = i
		}
	}
	parts = append(parts, string(runes[start:]))
	if len(parts) < 2 {
		return nil
	}
	return parts
}

func isCommonHonorificPrefix(part string) bool {
	switch strings.ToLower(part) {
	case "mr", "mrs", "ms", "dr":
		return true
	default:
		return false
	}
}

// DeriveCamelCaseAliases generates deterministic spoken-form normalization aliases
// (spaced, hyphenated, joined lowercase, and honorific "Mr. Name") for CamelCase
// custom vocabulary terms (e.g. "TownCrier" -> "Town Crier", "Town-Crier").
func DeriveCamelCaseAliases(terms []string) []config.STTVocabularyAlias {
	if len(terms) == 0 {
		return nil
	}
	var out []config.STTVocabularyAlias
	seen := make(map[string]struct{}, len(terms)*4)
	add := func(spoken, canon string) {
		spoken = strings.Join(strings.Fields(strings.TrimSpace(spoken)), " ")
		if spoken == "" || canon == "" {
			return
		}
		key := strings.ToLower(spoken)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, config.STTVocabularyAlias{
			Spoken:    spoken,
			Canonical: canon,
		})
	}

	for _, raw := range terms {
		canon := strings.TrimSpace(raw)
		parts := SplitCamelCase(canon)
		if len(parts) < 2 {
			continue
		}
		add(strings.Join(parts, " "), canon)
		add(strings.Join(parts, "-"), canon)
		add(canon, canon)
		if isCommonHonorificPrefix(parts[0]) {
			add(parts[0]+". "+strings.Join(parts[1:], " "), canon)
		}
	}
	return out
}

// EffectiveVocabularyAliases merges explicit user aliases with auto-derived CamelCase
// aliases from explicit custom VocabularyTerms. Explicit aliases take precedence.
func EffectiveVocabularyAliases(terms []string, explicit []config.STTVocabularyAlias) []config.STTVocabularyAlias {
	derived := DeriveCamelCaseAliases(terms)
	if len(explicit) == 0 {
		return derived
	}
	if len(derived) == 0 {
		return explicit
	}

	out := make([]config.STTVocabularyAlias, 0, len(explicit)+len(derived))
	seen := make(map[string]struct{}, len(explicit)+len(derived))
	for _, a := range explicit {
		spoken := strings.Join(strings.Fields(strings.TrimSpace(a.Spoken)), " ")
		canon := strings.Join(strings.Fields(strings.TrimSpace(a.Canonical)), " ")
		if spoken == "" || canon == "" {
			continue
		}
		key := strings.ToLower(spoken)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, config.STTVocabularyAlias{Spoken: spoken, Canonical: canon})
	}
	for _, a := range derived {
		key := strings.ToLower(a.Spoken)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, a)
	}
	return out
}

// ApplyVocabularyAliases replaces configured spoken phrases with canonical spellings
// using case-insensitive Unicode word-boundary matching (longest spoken phrases first).
func ApplyVocabularyAliases(text string, aliases []config.STTVocabularyAlias) string {
	if text == "" || len(aliases) == 0 {
		return text
	}

	type compiledAlias struct {
		spokenRunes []rune
		spokenStr   string
		canonical   string
	}
	compiled := make([]compiledAlias, 0, len(aliases))
	for _, a := range aliases {
		spoken := strings.TrimSpace(a.Spoken)
		canon := strings.TrimSpace(a.Canonical)
		if spoken == "" || canon == "" {
			continue
		}
		compiled = append(compiled, compiledAlias{
			spokenRunes: []rune(spoken),
			spokenStr:   spoken,
			canonical:   canon,
		})
	}
	if len(compiled) == 0 {
		return text
	}
	slices.SortStableFunc(compiled, func(a, b compiledAlias) int {
		return len(b.spokenRunes) - len(a.spokenRunes)
	})

	runes := []rune(text)
	var out strings.Builder
	out.Grow(len(text))
	changed := false

	for i := 0; i < len(runes); {
		var matched *compiledAlias
		for idx := range compiled {
			cand := &compiled[idx]
			n := len(cand.spokenRunes)
			if i+n > len(runes) {
				continue
			}
			if i > 0 && isAliasWordRune(runes[i-1]) {
				continue
			}
			if i+n < len(runes) && isAliasWordRune(runes[i+n]) {
				continue
			}
			if strings.EqualFold(string(runes[i:i+n]), cand.spokenStr) {
				matched = cand
				break
			}
		}
		if matched != nil {
			out.WriteString(matched.canonical)
			i += len(matched.spokenRunes)
			changed = true
			continue
		}
		out.WriteRune(runes[i])
		i++
	}
	if !changed {
		return text
	}
	return out.String()
}
