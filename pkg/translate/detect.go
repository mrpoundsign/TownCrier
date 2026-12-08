package translate

import (
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/pemistahl/lingua-go"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

// SupportedLanguage describes a target language option in the UI and configuration.
type SupportedLanguage struct {
	Code string
	Name string
}

// TargetLanguages lists the selectable target languages in display order.
var TargetLanguages = []SupportedLanguage{
	{Code: "en", Name: "English"},
	{Code: "es", Name: "Spanish"},
	{Code: "fr", Name: "French"},
	{Code: "de", Name: "German"},
	{Code: "it", Name: "Italian"},
	{Code: "pt", Name: "Portuguese"},
	{Code: "tl", Name: "Tagalog (Filipino)"},
	{Code: "ja", Name: "Japanese"},
	{Code: "ko", Name: "Korean"},
	{Code: "zh", Name: "Chinese (Mandarin)"},
	{Code: "ru", Name: "Russian"},
	{Code: "hi", Name: "Hindi"},
}

var languageNames = map[string]string{
	"en": "English",
	"es": "Spanish",
	"fr": "French",
	"de": "German",
	"it": "Italian",
	"pt": "Portuguese",
	"ja": "Japanese",
	"ko": "Korean",
	"zh": "Chinese",
	"ru": "Russian",
	"hi": "Hindi",
	"ar": "Arabic",
	"nl": "Dutch",
	"pl": "Polish",
	"tr": "Turkish",
	"vi": "Vietnamese",
	"id": "Indonesian",
	"uk": "Ukrainian",
	"th": "Thai",
	"el": "Greek",
	"he": "Hebrew",
	"sv": "Swedish",
	"da": "Danish",
	"no": "Norwegian",
	"fi": "Finnish",
	"cs": "Czech",
	"ro": "Romanian",
	"hu": "Hungarian",
	"tl": "Tagalog",
}

// LanguageName returns a human-readable display name for an ISO-639-1 language code.
func LanguageName(code string) string {
	clean := NormalizeLangCode(code)
	if name, ok := languageNames[clean]; ok {
		return name
	}
	if clean == "" {
		return "Unknown"
	}
	return strings.ToUpper(clean)
}

// LanguageBadge returns a compact uppercase display badge for OBS overlays and UI pills (e.g. "FIL" for "tl", "JA" for "ja").
func LanguageBadge(code string) string {
	clean := NormalizeLangCode(code)
	if clean == "tl" {
		return "FIL"
	}
	if clean == "" {
		return "??"
	}
	return strings.ToUpper(clean)
}

// IsSupportedTargetLang reports whether lang normalizes to one of TargetLanguages.
func IsSupportedTargetLang(lang string) bool {
	clean := NormalizeLangCode(lang)
	for _, tl := range TargetLanguages {
		if tl.Code == clean {
			return true
		}
	}
	return false
}

// NormalizeTargetLangList deduplicates and normalizes target language codes against TargetLanguages,
// falling back to fallbackDefaults when no valid codes were supplied.
func NormalizeTargetLangList(langs []string, fallbackDefaults []string) []string {
	out := make([]string, 0, len(langs))
	seen := make(map[string]struct{}, len(langs))
	for _, raw := range langs {
		code := NormalizeLangCode(raw)
		if !IsSupportedTargetLang(code) {
			continue
		}
		if _, exists := seen[code]; exists {
			continue
		}
		seen[code] = struct{}{}
		out = append(out, code)
	}
	if len(out) == 0 && len(fallbackDefaults) > 0 {
		for _, def := range fallbackDefaults {
			code := NormalizeLangCode(def)
			if IsSupportedTargetLang(code) {
				if _, exists := seen[code]; !exists {
					seen[code] = struct{}{}
					out = append(out, code)
				}
			}
		}
	}
	return out
}

// NormalizeLangCode normalizes language tags like "zh-CN", "pt-BR", "fil", or "EN" to a 2-letter lowercase code.
func NormalizeLangCode(code string) string {
	clean := strings.ToLower(strings.TrimSpace(code))
	if idx := strings.IndexAny(clean, "-_"); idx > 0 {
		clean = clean[:idx]
	}
	switch clean {
	case "iw":
		return "he"
	case "fil", "tgl", "tagalog", "filipino", "philipino", "philippino":
		return "tl"
	}
	return clean
}

var (
	linguaOnce     sync.Once
	linguaDetector lingua.LanguageDetector
)

// getLinguaDetector returns a lazy-initialized Lingua detector restricted to TownCrier's
// supported languages so short noisy chat messages are not misclassified as obscure languages.
func getLinguaDetector() lingua.LanguageDetector {
	linguaOnce.Do(func() {
		linguaDetector = lingua.NewLanguageDetectorBuilder().FromLanguages(
			lingua.English,
			lingua.Spanish,
			lingua.French,
			lingua.German,
			lingua.Italian,
			lingua.Portuguese,
			lingua.Dutch,
			lingua.Polish,
			lingua.Turkish,
			lingua.Vietnamese,
			lingua.Indonesian,
			lingua.Swedish,
			lingua.Danish,
			lingua.Bokmal,
			lingua.Finnish,
			lingua.Czech,
			lingua.Romanian,
			lingua.Hungarian,
			lingua.Tagalog,
			lingua.Russian,
			lingua.Ukrainian,
			lingua.Japanese,
			lingua.Chinese,
			lingua.Korean,
			lingua.Hindi,
			lingua.Arabic,
			lingua.Thai,
			lingua.Greek,
			lingua.Hebrew,
		).Build()
	})
	return linguaDetector
}

func detectLinguaTop(probe string) (iso string, conf float64) {
	values := getLinguaDetector().ComputeLanguageConfidenceValues(probe)
	if len(values) == 0 {
		return "", 0
	}
	top := values[0]
	return NormalizeLangCode(top.Language().IsoCode639_1().String()), top.Value()
}

// universalChatSlang lists common English/global livestream chat tokens that should not
// trigger Latin-script foreign translation on their own.
var universalChatSlang = map[string]bool{
	"gg": true, "ggs": true, "wp": true, "ggwp": true, "glhf": true,
	"pog": true, "poggers": true, "pogchamp": true, "kappa": true,
	"lul": true, "lulw": true, "omegalul": true, "kek": true, "kekw": true,
	"lol": true, "lmao": true, "lmfao": true, "rofl": true,
	"omg": true, "wtf": true, "wth": true, "brb": true, "afk": true,
	"ty": true, "tysm": true, "thx": true, "np": true, "ez": true,
	"rip": true, "oof": true, "based": true, "cringe": true, "hype": true,
	"w": true, "l": true, "f": true, "hi": true, "hey": true, "hello": true,
	"yo": true, "sup": true, "ok": true, "okay": true, "k": true,
	"nice": true, "yeah": true, "yea": true, "yep": true, "yup": true,
	"no": true, "nope": true, "nah": true, "bruh": true, "bro": true,
	"haha": true, "hahaha": true, "hahahaha": true, "hehe": true, "wow": true,
	"oh": true, "ohh": true, "ohhh": true, "ah": true, "ahh": true, "ahhh": true,
	"uh": true, "uhh": true, "hmm": true, "dang": true,
}

var universalChatSlangRuns = buildUniversalChatSlangRuns()

func buildUniversalChatSlangRuns() [][]runeRun {
	out := make([][]runeRun, 0, len(universalChatSlang))
	for tok := range universalChatSlang {
		// Exclude "k" so Portuguese laughs like "kkkk"/"kkkkk" are not treated as elongated "k".
		if tok == "k" {
			continue
		}
		out = append(out, encodeRuneRuns(tok))
	}
	return out
}

func isUniversalChatSlangWord(w string) bool {
	if universalChatSlang[w] {
		return true
	}
	runs := encodeRuneRuns(w)
	for _, pat := range universalChatSlangRuns {
		if matchElongatedRuns(pat, runs) {
			return true
		}
	}
	return false
}

// StripEmoteSpans removes platform emote spans from text and collapses redundant whitespace.
func StripEmoteSpans(text string, spans []chat.EmoteSpan) string {
	if text == "" || len(spans) == 0 {
		return strings.TrimSpace(text)
	}
	runes := []rune(text)
	sorted := slices.Clone(spans)
	slices.SortFunc(sorted, func(a, b chat.EmoteSpan) int {
		return a.Start - b.Start
	})

	var b strings.Builder
	b.Grow(len(text))
	cursor := 0
	for _, sp := range sorted {
		start := sp.Start
		end := sp.End
		if start < cursor {
			start = cursor
		}
		if end > len(runes) {
			end = len(runes)
		}
		if start >= end || start >= len(runes) {
			continue
		}
		b.WriteString(string(runes[cursor:start]))
		cursor = end
	}
	if cursor < len(runes) {
		b.WriteString(string(runes[cursor:]))
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func cleanProbeText(text string) string {
	tokens := strings.Fields(text)
	kept := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		lower := strings.ToLower(tok)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "www.") {
			continue
		}
		if strings.HasPrefix(tok, "@") && len(tok) > 1 {
			continue
		}
		kept = append(kept, tok)
	}
	return strings.Join(kept, " ")
}

func isAllUniversalChatSlang(probe string) bool {
	words := strings.FieldsFunc(strings.ToLower(probe), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(words) == 0 {
		return true
	}
	for _, w := range words {
		if !isUniversalChatSlangWord(w) {
			return false
		}
	}
	return true
}

func isTargetLatinScript(targetLang string) bool {
	switch NormalizeLangCode(targetLang) {
	case "ja", "ko", "zh", "ru", "uk", "hi", "ar", "th", "el", "he":
		return false
	default:
		return true
	}
}

func detectNonLatinISO(probe string) (string, bool) {
	var (
		kanaCount       int
		hanCount        int
		hangulCount     int
		cyrillicCount   int
		arabicCount     int
		devanagariCount int
		thaiCount       int
		greekCount      int
		hebrewCount     int
	)
	for _, r := range probe {
		switch {
		case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			kanaCount++
		case unicode.Is(unicode.Han, r):
			hanCount++
		case unicode.Is(unicode.Hangul, r):
			hangulCount++
		case unicode.Is(unicode.Cyrillic, r):
			cyrillicCount++
		case unicode.Is(unicode.Arabic, r):
			arabicCount++
		case unicode.Is(unicode.Devanagari, r):
			devanagariCount++
		case unicode.Is(unicode.Thai, r):
			thaiCount++
		case unicode.Is(unicode.Greek, r):
			greekCount++
		case unicode.Is(unicode.Hebrew, r):
			hebrewCount++
		}
	}

	switch {
	case kanaCount > 0:
		return "ja", true
	case hangulCount > 0:
		return "ko", true
	case hanCount > 0:
		// Note: Single-character Japanese slang like "草" (kusa) is Han script;
		// the downstream translator with sl=auto will refine zh vs ja if needed.
		return "zh", true
	case cyrillicCount > 0:
		if iso, _ := detectLinguaTop(probe); iso != "" {
			return iso, true
		}
		return "ru", true
	case arabicCount > 0:
		return "ar", true
	case devanagariCount > 0:
		return "hi", true
	case thaiCount > 0:
		return "th", true
	case greekCount > 0:
		return "el", true
	case hebrewCount > 0:
		return "he", true
	default:
		return "", false
	}
}

func isUnambiguousTagalogToken(w string) bool {
	if strings.HasPrefix(w, "mag-") || strings.HasPrefix(w, "nag-") || strings.HasPrefix(w, "pag-") {
		return len(w) > 4
	}
	switch w {
	case "kamusta", "kumusta", "magandang", "salamat", "mabuhay", "opo", "po", "kuya",
		"mga", "naman", "talaga", "kaibigan", "inyong", "gabi", "umaga", "hapon",
		"walang", "wala", "ngayon", "bukas", "kahapon", "muna", "kasi", "lang",
		"ako", "ikaw", "siya", "kami", "tayo", "kayo", "sila", "natin", "namin", "nila",
		"ito", "iyan", "iyon", "dito", "diyan", "doon", "hindi", "meron", "mayroon",
		"teka", "sandali", "tara", "masaya":
		return true
	}
	return false
}

func isUnambiguousSpanishToken(w string) bool {
	switch w {
	case "hola", "amigos", "amigo", "gracias", "buenos", "buenas", "noches",
		"como", "cómo", "estan", "están", "esta", "está", "estoy", "hablando",
		"espanol", "español", "directo", "increible", "increíble", "muy", "pero",
		"porque", "cuando", "donde", "dónde", "quien", "quién", "todos", "todas",
		"vamos", "tenemos", "hacer", "jugando", "partida", "jefe", "ahora", "antes":
		return true
	}
	return false
}

func isUnambiguousEnglishToken(w string) bool {
	switch w {
	case "the", "and", "you", "that", "this", "with", "have", "are", "was",
		"what", "when", "where", "who", "why", "how", "from", "they", "would",
		"could", "should", "about", "there", "their", "before", "after", "wait",
		"testing", "english", "everyone", "guys", "playing", "watching", "awesome",
		"thanks", "thank", "please", "hello", "world", "today", "tonight", "really",
		"stream", "game", "first", "boss", "fight", "ready", "welcome", "back",
		"been", "being", "see", "look", "just", "good", "your", "our", "still",
		"here", "now", "out", "more", "much", "very", "dammit", "screen",
		"actually", "pretty", "something", "anything", "nothing", "everything",
		"someone", "anyone", "because", "though", "through", "thought", "think",
		"know", "need", "want", "going", "getting", "making", "trying", "working",
		"looking", "i'm", "i've", "i'll", "i'd", "don't", "doesn't", "didn't",
		"can't", "won't", "it's", "that's", "what's", "you're", "we're", "they're":
		return true
	}
	return false
}

// nonSlangProbe strips universal chat slang tokens so short-message gating and
// statistical detection evaluate only the remaining meaningful words.
func nonSlangProbe(probe string) (string, int, int) {
	fields := strings.Fields(probe)
	kept := make([]string, 0, len(fields))
	letters := 0
	for _, f := range fields {
		clean := strings.TrimFunc(strings.ToLower(f), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		if clean == "" || isUniversalChatSlangWord(clean) {
			continue
		}
		kept = append(kept, f)
		for _, r := range f {
			if unicode.IsLetter(r) {
				letters++
			}
		}
	}
	return strings.Join(kept, " "), len(kept), letters
}

// DetectCodeSwitching checks whether text mixes unambiguous English words with another language
// in the same utterance (bilingual code-switching such as Spanglish, Taglish, etc.), returning
// the non-English ISO-639-1 code and true when detected.
func DetectCodeSwitching(text string) (string, bool) {
	cleaned := cleanProbeText(text)
	lower := strings.ToLower(cleaned)
	if lower == "" {
		return "", false
	}
	tokens := strings.FieldsFunc(lower, func(r rune) bool {
		return !unicode.IsLetter(r) && r != '-'
	})
	var hasEN, hasTL, hasES bool
	for _, raw := range tokens {
		tok := strings.Trim(raw, "-")
		if tok == "" {
			continue
		}
		if isUnambiguousEnglishToken(tok) {
			hasEN = true
		}
		if isUnambiguousTagalogToken(tok) {
			hasTL = true
		}
		if isUnambiguousSpanishToken(tok) {
			hasES = true
		}
	}
	if !hasEN {
		return "", false
	}
	if hasTL {
		return "tl", true
	}
	if hasES {
		return "es", true
	}
	if nonLatinISO, ok := detectNonLatinISO(cleaned); ok && nonLatinISO != "en" {
		return nonLatinISO, true
	}
	return "", false
}

// IsMixedTaglish reports whether text is a code-switched English + Tagalog utterance.
func IsMixedTaglish(text string) bool {
	lang, ok := DetectCodeSwitching(text)
	return ok && lang == "tl"
}

func refineLatinISO(probe, iso string) string {
	lower := strings.ToLower(probe)
	hyphenTokens := strings.FieldsFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) && r != '-' })
	for _, raw := range hyphenTokens {
		w := strings.Trim(raw, "-")
		if w != "" && isUnambiguousTagalogToken(w) {
			return "tl"
		}
	}
	words := strings.FieldsFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) && r != '\'' })
	if slices.ContainsFunc(words, isUnambiguousEnglishToken) {
		return "en"
	}
	if strings.ContainsAny(lower, "ñ¿¡") {
		return "es"
	}
	if strings.ContainsAny(lower, "ãõç") {
		return "pt"
	}
	for _, w := range words {
		switch w {
		case "hola", "hoy", "muy", "buen", "bueno", "buenos", "buenas", "gracias", "directo", "increíble", "increible", "qué", "hermano", "amigo", "amigos":
			return "es"
		case "olá", "hoje", "muito", "bom", "boa", "obrigado", "obrigada", "você", "voce", "não", "nao", "irmão", "kkkk", "kkkkk":
			return "pt"
		}
	}
	return iso
}

// DetectOptions configures foreign-language detection behavior.
type DetectOptions struct {
	TargetLang    string
	MinConfidence float64
	IgnorePhrases []string
}

// DetectSentenceLang detects the ISO-639-1 language of an individual sentence within a message.
// Short 1-word continuations (like "Hoy!") that are not universal chat slang or target-language words
// inherit fallbackSourceLang when present.
func DetectSentenceLang(sentence, targetLang, fallbackSourceLang string) string {
	return DetectSentenceLangWithOptions(sentence, fallbackSourceLang, DetectOptions{
		TargetLang:    targetLang,
		MinConfidence: DefaultMinConfidence,
	})
}

// DetectSentenceLangWithOptions detects the ISO-639-1 language of an individual sentence
// while respecting custom ignore-translation phrases.
func DetectSentenceLangWithOptions(sentence, fallbackSourceLang string, opts DetectOptions) string {
	target := NormalizeTargetLang(opts.TargetLang)
	fallback := NormalizeLangCode(fallbackSourceLang)
	probe := cleanProbeText(sentence)
	if len(opts.IgnorePhrases) > 0 {
		probe = NewIgnoreMatcher(opts.IgnorePhrases).StripFromProbe(probe)
	}
	if probe == "" || !hasTranslatableLetters(probe) {
		return target
	}
	if isAllUniversalChatSlang(probe) {
		return target
	}
	if nonLatinISO, hasNonLatin := detectNonLatinISO(probe); hasNonLatin {
		return nonLatinISO
	}
	if hinted := refineLatinISO(probe, ""); hinted != "" {
		return hinted
	}
	shouldTrans, iso, _ := ShouldTranslateWithOptions(sentence, nil, opts)
	if shouldTrans && iso != "" {
		return iso
	}
	words := strings.Fields(probe)
	letterCount := 0
	for _, r := range probe {
		if unicode.IsLetter(r) {
			letterCount++
		}
	}
	if len(words) < 2 && letterCount < 8 && fallback != "" && fallback != "auto" && fallback != target {
		return fallback
	}
	return target
}

// DetectSourceLang detects the most likely ISO-639-1 source language code for text relative to targetLang.
func DetectSourceLang(text, targetLang string) string {
	return DetectSourceLangWithOptions(text, DetectOptions{
		TargetLang:    targetLang,
		MinConfidence: DefaultMinConfidence,
	})
}

// DetectSourceLangWithOptions detects the most likely ISO-639-1 source language code for text
// using opts (target language, confidence threshold, and ignore phrases).
func DetectSourceLangWithOptions(text string, opts DetectOptions) string {
	target := NormalizeTargetLang(opts.TargetLang)
	shouldTrans, iso, _ := ShouldTranslateWithOptions(text, nil, opts)
	if shouldTrans && iso != "" {
		return iso
	}
	return target
}

// ShouldTranslate evaluates whether a chat message is in a foreign language relative to targetLang
// and returns (shouldTranslate, detectedISOLang, cleanTextWithoutEmotes).
func ShouldTranslate(text string, emoteSpans []chat.EmoteSpan, targetLang string, minConfidence float64) (bool, string, string) {
	return ShouldTranslateWithOptions(text, emoteSpans, DetectOptions{
		TargetLang:    targetLang,
		MinConfidence: minConfidence,
	})
}

// ShouldTranslateWithOptions evaluates whether a chat message is in a foreign language relative to opts.TargetLang
// after stripping emotes, URLs, @mentions, and any configured opts.IgnorePhrases from the detection probe.
// When translation is needed, the returned third value preserves the full cleanText (without emotes)
// so ignored phrases in mixed messages remain intact for TTS and chat logs.
func ShouldTranslateWithOptions(text string, emoteSpans []chat.EmoteSpan, opts DetectOptions) (bool, string, string) {
	target := NormalizeTargetLang(opts.TargetLang)
	minConf := NormalizeMinConfidence(opts.MinConfidence)

	cleanText := StripEmoteSpans(text, emoteSpans)
	probe := cleanProbeText(cleanText)
	if len(opts.IgnorePhrases) > 0 {
		probe = NewIgnoreMatcher(opts.IgnorePhrases).StripFromProbe(probe)
	}
	if probe == "" {
		return false, "", ""
	}

	letterCount := 0
	latinCount := 0
	for _, r := range probe {
		if unicode.IsLetter(r) {
			letterCount++
			if unicode.Is(unicode.Latin, r) {
				latinCount++
			}
		}
	}
	if letterCount == 0 {
		return false, "", ""
	}

	// 1. Check non-Latin scripts first (works reliably even on 1-character messages like "草" or "안녕")
	if nonLatinISO, hasNonLatin := detectNonLatinISO(probe); hasNonLatin {
		if nonLatinISO == target {
			return false, nonLatinISO, ""
		}
		// Special case: Japanese often uses pure Kanji (Han) without Kana
		if target == "ja" && nonLatinISO == "zh" {
			if lang, ok := getLinguaDetector().DetectLanguageOf(probe); ok && lang == lingua.Japanese {
				return false, "ja", ""
			}
		}
		return true, nonLatinISO, cleanText
	}

	// 2. Probe is Latin script. If target language is non-Latin (e.g. target="ja" and viewer wrote English/Spanish),
	// translate as long as there are at least 2 letters.
	if !isTargetLatinScript(target) && latinCount >= 2 {
		rawISO, _ := detectLinguaTop(probe)
		iso := refineLatinISO(probe, rawISO)
		if iso == "" || iso == target {
			iso = "en"
		}
		return true, iso, cleanText
	}

	// 3. Both message and target language use Latin script (e.g. Spanish/French/Portuguese -> English).
	if isAllUniversalChatSlang(probe) {
		return false, target, ""
	}

	meaningfulProbe, meaningfulWords, meaningfulLetters := nonSlangProbe(probe)
	if meaningfulWords < 2 && meaningfulLetters < 8 {
		return false, "", ""
	}

	rawISO, conf := detectLinguaTop(meaningfulProbe)
	explicitHint := refineLatinISO(probe, "")
	iso := explicitHint
	if iso == "" {
		iso = rawISO
	}
	if iso == "" || iso == target {
		return false, iso, ""
	}

	if explicitHint != "" && conf < 0.85 {
		conf = 0.85
	}

	if conf < minConf {
		return false, iso, ""
	}

	return true, iso, cleanText
}
