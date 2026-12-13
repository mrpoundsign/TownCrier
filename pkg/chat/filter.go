package chat

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	urlRegex        = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
	mixedPunctRegex = regexp.MustCompile(`[!?]{2,}`)

	// twitchEmotePrefixRegex matches Twitch channel emote codes consisting of a lowercase
	// alphanumeric prefix (2-10 chars starting with a lowercase letter) followed by a
	// capitalized suffix (e.g., "mrpouEnhance" -> "Enhance").
	twitchEmotePrefixRegex = regexp.MustCompile(`^[a-z][a-z0-9]{1,9}([A-Z].*)$`)

	// twitchEmoteModifiers lists Twitch Channel Points emote modifier suffixes.
	twitchEmoteModifiers = []string{"_HF", "_BW", "_SQ", "_TK", "_SG"}

	// twitchCamelCaseGlobalEmotes protects lowercase-starting camelCase Twitch global emotes
	// when OwnerID metadata is unavailable (e.g., IRC mode).
	twitchCamelCaseGlobalEmotes = map[string]bool{
		"bcWarrior":    true,
		"bleedPurple":  true,
		"cmonBruh":     true,
		"copyThis":     true,
		"corgiDerp":    true,
		"deIlluminati": true,
		"duDudu":       true,
		"futureMan":    true,
		"imGlitch":     true,
		"mcaT":         true,
		"morfTime":     true,
		"pastaThat":    true,
		"redCoat":      true,
		"riPepperonis": true,
		"twitchRaid":   true,
	}

	// emojiRegex matches Unicode emojis, regional indicator flags, keycaps, and modifier/ZWJ sequences.
	emojiRegex = regexp.MustCompile(
		`(?:[\x{1F1E6}-\x{1F1FF}]{2}` +
			`|[\x{1F300}-\x{1F5FF}\x{1F600}-\x{1F64F}\x{1F680}-\x{1F6FF}\x{1F900}-\x{1F9FF}\x{1FA70}-\x{1FAFF}\x{2600}-\x{26FF}\x{2700}-\x{27BF}\x{2300}-\x{23FF}\x{2B50}\x{2B55}\x{1F170}-\x{1F251}]` +
			`(?:\x{FE0F}|\x{FE0E}|[\x{1F3FB}-\x{1F3FF}]|(?:\x{200D}[\x{1F300}-\x{1F5FF}\x{1F600}-\x{1F64F}\x{1F680}-\x{1F6FF}\x{1F900}-\x{1F9FF}\x{1FA70}-\x{1FAFF}\x{2600}-\x{26FF}\x{2700}-\x{27BF}\x{2300}-\x{23FF}\x{2B50}\x{2B55}\x{1F170}-\x{1F251}](?:\x{FE0F}|\x{FE0E}|[\x{1F3FB}-\x{1F3FF}])?))*` +
			`|[\x{0023}\x{002A}\x{0030}-\x{0039}]\x{FE0F}?\x{20E3})`,
	)
)

const DefaultMaxRunes = 300

// Sanitizer processes incoming message text to remove gibberish, collapse spam, and enforce safety rules.
type Sanitizer struct {
	maxRunes int
}

// NewSanitizer creates a new Sanitizer with the specified max rune limit (default 300 if <= 0).
func NewSanitizer(maxRunes int) *Sanitizer {
	if maxRunes <= 0 {
		maxRunes = DefaultMaxRunes
	}
	return &Sanitizer{
		maxRunes: maxRunes,
	}
}

// SanitizeOptions defines fine-grained configuration for text sanitization and anti-spam handling.
type SanitizeOptions struct {
	Platform           string
	EmoteSpans         []EmoteSpan
	SpeakEmotes        bool
	DeduplicateEmotes  bool
	StripEmotePrefixes bool
	MaxDuplicateWords  int
	BlockedWords       []string
	StripZalgo         bool
	StripASCIIArt      bool
}

// SanitizeWithOptions applies emote handling, duplicate word collapsing, spam protection, and safety filtering.
func (s *Sanitizer) SanitizeWithOptions(text string, opts SanitizeOptions) string {
	cleaned := text

	// 1. Emote & Emoji handling
	switch {
	case !opts.SpeakEmotes:
		if len(opts.EmoteSpans) > 0 {
			cleaned = stripEmoteSpans(cleaned, opts.EmoteSpans)
		}
		cleaned = stripEmojis(cleaned)
	case opts.StripEmotePrefixes && strings.EqualFold(strings.TrimSpace(opts.Platform), "twitch") && len(opts.EmoteSpans) > 0:
		cleaned = rewriteTwitchEmoteSpans(cleaned, opts.EmoteSpans, opts.DeduplicateEmotes)
		if opts.DeduplicateEmotes {
			cleaned = deduplicateEmotesAndEmojisPerSentence(cleaned, nil)
		}
	case opts.DeduplicateEmotes:
		// Build lookup of platform emote token names from emote spans
		var knownEmotes map[string]bool
		if len(opts.EmoteSpans) > 0 {
			knownEmotes = make(map[string]bool, len(opts.EmoteSpans))
			runes := []rune(text)
			totalRunes := len(runes)
			for _, span := range opts.EmoteSpans {
				if span.Name != "" {
					knownEmotes[strings.ToLower(span.Name)] = true
				} else if span.Start >= 0 && span.End <= totalRunes && span.Start < span.End {
					knownEmotes[strings.ToLower(string(runes[span.Start:span.End]))] = true
				}
			}
		}
		cleaned = deduplicateEmotesAndEmojisPerSentence(cleaned, knownEmotes)
	}

	// 1b. Zalgo combining mark stack stripping
	if opts.StripZalgo {
		cleaned = stripZalgoMarks(cleaned)
	}

	// 1c. Braille, box-drawing, block-element, and ASCII symbol art stripping
	if opts.StripASCIIArt {
		cleaned = stripASCIIArt(cleaned)
	}

	// 2. URL replacement
	cleaned = urlRegex.ReplaceAllString(cleaned, "link")

	// 3. Consecutive duplicate word collapse
	if opts.MaxDuplicateWords > 0 {
		cleaned = collapseDuplicateWords(cleaned, opts.MaxDuplicateWords)
	}

	// 4. Repeated punctuation and character spam collapse
	cleaned = collapseRepeatedRunes(cleaned)
	cleaned = mixedPunctRegex.ReplaceAllString(cleaned, "?!")

	// 5. Word blocklist masking
	if len(opts.BlockedWords) > 0 {
		cleaned = maskBlockedWords(cleaned, opts.BlockedWords)
	}

	// 6. Whitespace cleanup
	cleaned = strings.Join(strings.Fields(cleaned), " ")

	// 7. Max length truncation
	if utf8.RuneCountInString(cleaned) > s.maxRunes {
		runes := []rune(cleaned)
		cleaned = string(runes[:s.maxRunes]) + "…"
	}

	return cleaned
}

// Sanitize applies emote handling, URL replacement, spam collapsing, word blocklist, and length clamping
// with default anti-spam rules (deduplicate emotes enabled, max duplicate words = 2, Zalgo & ASCII art stripping enabled).
func (s *Sanitizer) Sanitize(text string, emoteSpans []EmoteSpan, speakEmotes bool, blockedWords []string) string {
	return s.SanitizeWithOptions(text, SanitizeOptions{
		EmoteSpans:        emoteSpans,
		SpeakEmotes:       speakEmotes,
		DeduplicateEmotes: true,
		MaxDuplicateWords: 2,
		BlockedWords:      blockedWords,
		StripZalgo:        true,
		StripASCIIArt:     true,
	})
}

// stripEmoteSpans removes emote text by rune offsets in descending order.
func stripEmoteSpans(text string, spans []EmoteSpan) string {
	runes := []rune(text)
	totalRunes := len(runes)

	// Sort spans descending by Start index to preserve offsets during removal
	sorted := make([]EmoteSpan, len(spans))
	copy(sorted, spans)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Start > sorted[j].Start
	})

	for _, span := range sorted {
		if span.Start < 0 || span.End > totalRunes || span.Start >= span.End {
			continue
		}
		// Splice out the emote span
		runes = append(runes[:span.Start], runes[span.End:]...)
		totalRunes = len(runes)
	}

	return string(runes)
}

// StripTwitchEmotePrefix strips Channel Point modifier suffixes and channel emote prefixes
// (e.g., "mrpouEnhance" -> "Enhance", "mrpouBigBrain_HF" -> "Big Brain", "mrpouHype2025" -> "Hype")
// while preserving global Twitch emotes.
func StripTwitchEmotePrefix(name, ownerID string) string {
	if name == "" {
		return ""
	}
	base := name
	for _, mod := range twitchEmoteModifiers {
		if len(base) > len(mod) && strings.HasSuffix(base, mod) {
			base = base[:len(base)-len(mod)]
			break
		}
	}

	trimmedOwner := strings.TrimSpace(ownerID)
	if trimmedOwner == "0" {
		return base
	}
	if trimmedOwner == "" && twitchCamelCaseGlobalEmotes[base] {
		return base
	}

	m := twitchEmotePrefixRegex.FindStringSubmatch(base)
	if len(m) != 2 {
		return base
	}

	suffix := stripTrailingDiscriminator(m[1])
	words := splitCamelAndDigits(suffix)
	if len(words) == 0 {
		return base
	}
	return strings.Join(words, " ")
}

type emoteSpanReplacement struct {
	start                       int
	end                         int
	text                        string
	dropLeadingSpaceBeforePunct bool
}

func isTrailingAttachPunct(r rune) bool {
	switch r {
	case '!', '?', '.', ',', ';', ':':
		return true
	default:
		return false
	}
}

func computeRuneSentenceIndices(runes []rune) []int {
	sentenceAt := make([]int, len(runes))
	sentIdx := 0
	inDelim := false
	for i, r := range runes {
		sentenceAt[i] = sentIdx
		switch {
		case r == '.' || r == '!' || r == '?' || r == ';' || r == '\n':
			inDelim = true
		case inDelim && unicode.IsSpace(r):
			sentIdx++
			inDelim = false
		default:
			inDelim = false
		}
	}
	return sentenceAt
}

// rewriteTwitchEmoteSpans rewrites Twitch emote tokens in text to their prefix-stripped spoken form,
// optionally deduplicating repeated emotes per sentence by their stripped spoken key.
func rewriteTwitchEmoteSpans(text string, spans []EmoteSpan, dedupe bool) string {
	runes := []rune(text)
	totalRunes := len(runes)
	if totalRunes == 0 || len(spans) == 0 {
		return text
	}

	sorted := make([]EmoteSpan, len(spans))
	copy(sorted, spans)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Start == sorted[j].Start {
			return sorted[i].End < sorted[j].End
		}
		return sorted[i].Start < sorted[j].Start
	})

	sentenceAt := computeRuneSentenceIndices(runes)
	var seenBySentence map[int]map[string]bool
	if dedupe {
		seenBySentence = make(map[int]map[string]bool)
	}

	var reps []emoteSpanReplacement
	lastEnd := 0
	for _, span := range sorted {
		if span.Start < lastEnd || span.Start < 0 || span.End > totalRunes || span.Start >= span.End {
			continue
		}
		if span.Bits > 0 || strings.HasPrefix(span.ID, "cheermote:") {
			lastEnd = span.End
			continue
		}

		rawToken := string(runes[span.Start:span.End])
		spoken := StripTwitchEmotePrefix(rawToken, span.OwnerID)

		if dedupe {
			sIdx := sentenceAt[span.Start]
			seen := seenBySentence[sIdx]
			if seen == nil {
				seen = make(map[string]bool)
				seenBySentence[sIdx] = seen
			}
			key := strings.ToLower(spoken)
			if seen[key] {
				reps = append(reps, emoteSpanReplacement{
					start:                       span.Start,
					end:                         span.End,
					text:                        "",
					dropLeadingSpaceBeforePunct: true,
				})
				lastEnd = span.End
				continue
			}
			seen[key] = true
		}

		if spoken != rawToken {
			reps = append(reps, emoteSpanReplacement{
				start: span.Start,
				end:   span.End,
				text:  spoken,
			})
		}
		lastEnd = span.End
	}

	for _, rep := range slices.Backward(reps) {
		start, end := rep.start, rep.end
		if rep.dropLeadingSpaceBeforePunct && rep.text == "" {
			if start > 0 && unicode.IsSpace(runes[start-1]) && end < len(runes) && isTrailingAttachPunct(runes[end]) {
				start--
			}
		}
		repRunes := []rune(rep.text)
		updated := make([]rune, 0, len(runes)-(end-start)+len(repRunes))
		updated = append(updated, runes[:start]...)
		updated = append(updated, repRunes...)
		updated = append(updated, runes[end:]...)
		runes = updated
	}

	return string(runes)
}

// maskBlockedWords replaces blocked words with "***" using case-insensitive whole-word matching.
func maskBlockedWords(text string, blockedWords []string) string {
	escaped := make([]string, 0, len(blockedWords))
	for _, word := range blockedWords {
		word = strings.TrimSpace(word)
		if word == "" {
			continue
		}
		escaped = append(escaped, regexp.QuoteMeta(word))
	}
	if len(escaped) == 0 {
		return text
	}
	// Sort longest first so longer words/phrases match before shorter prefixes
	sort.Slice(escaped, func(i, j int) bool {
		return len(escaped[i]) > len(escaped[j])
	})
	pattern := `(?i)\b(?:` + strings.Join(escaped, "|") + `)\b`
	re, err := regexp.Compile(pattern)
	if err != nil {
		return text
	}
	return re.ReplaceAllString(text, "***")
}

func isCollapsiblePunct(r rune) bool {
	switch r {
	case '?', '!', ',', ':', ';', '…', '—':
		return true
	default:
		return false
	}
}

// collapseRepeatedRunes collapses repeated punctuation, consonant runs ("wwwww"), and character repetitions
// while preserving ellipsis runs (2+ dots or "…") as a single "…" and double hyphens ("--").
func collapseRepeatedRunes(text string) string {
	var b strings.Builder
	b.Grow(len(text))

	var last rune
	var lastWritten rune
	repeatCount := 0
	dotCount := 0

	flushDots := func() {
		switch {
		case dotCount == 1:
			b.WriteRune('.')
			lastWritten = '.'
		case dotCount >= 2:
			if lastWritten != '…' {
				b.WriteRune('…')
				lastWritten = '…'
			}
		}
		dotCount = 0
	}

	for _, r := range text {
		if r == '.' {
			dotCount++
			last = 0
			repeatCount = 0
			continue
		}
		flushDots()

		if r == '…' && lastWritten == '…' {
			last = r
			repeatCount++
			continue
		}

		isPunct := isCollapsiblePunct(r)
		lowerR := unicode.ToLower(r)

		if lowerR == unicode.ToLower(last) {
			repeatCount++
		} else {
			last = r
			repeatCount = 1
		}

		// Japanese laughter spam "wwwww" -> collapse to single "w"
		if lowerR == 'w' && repeatCount > 1 {
			continue
		}

		// Punctuation spam "?????" or "……" -> collapse to 1
		if isPunct && repeatCount > 1 {
			continue
		}

		// General character repetition (e.g. "loooooool" -> max 2: "lool")
		if repeatCount > 2 {
			continue
		}

		b.WriteRune(r)
		lastWritten = r
	}
	flushDots()

	return b.String()
}

// stripEmojis removes Unicode emojis from text.
func stripEmojis(text string) string {
	return emojiRegex.ReplaceAllString(text, "")
}

// splitSentences partitions text by sentence terminators (. ! ? ; \n) followed by whitespace or EOF.
func splitSentences(text string) []string {
	var sentences []string
	var current strings.Builder
	runes := []rune(text)
	inDelim := false

	for i := range runes {
		r := runes[i]
		current.WriteRune(r)
		switch {
		case r == '.' || r == '!' || r == '?' || r == ';' || r == '\n':
			inDelim = true
		case inDelim && unicode.IsSpace(r):
			sentences = append(sentences, current.String())
			current.Reset()
			inDelim = false
		default:
			inDelim = false
		}
	}
	if current.Len() > 0 {
		sentences = append(sentences, current.String())
	}
	return sentences
}

// deduplicateEmotesAndEmojisPerSentence ensures any given emote or emoji is spoken at most once per sentence.
func deduplicateEmotesAndEmojisPerSentence(text string, knownEmotes map[string]bool) string {
	sentences := splitSentences(text)
	processed := make([]string, 0, len(sentences))

	for _, s := range sentences {
		seenInSentence := make(map[string]bool)

		// 1. Deduplicate Unicode emojis within this sentence
		s = emojiRegex.ReplaceAllStringFunc(s, func(emoji string) string {
			if seenInSentence[emoji] {
				return ""
			}
			seenInSentence[emoji] = true
			return emoji
		})

		// 2. Deduplicate platform emotes within this sentence
		if len(knownEmotes) > 0 {
			words := strings.Fields(s)
			var keptWords []string
			for _, w := range words {
				norm := strings.ToLower(strings.Trim(w, ",.!?:;\"'()[]{}~`*-_…—–"))
				if knownEmotes[norm] {
					if seenInSentence[norm] {
						trailing := getSentencePunctuation(w)
						if trailing != "" && len(keptWords) > 0 {
							prev := keptWords[len(keptWords)-1]
							if !strings.HasSuffix(prev, trailing) {
								keptWords[len(keptWords)-1] = strings.TrimRight(prev, ",;:") + trailing
							}
						}
						continue
					}
					seenInSentence[norm] = true
				}
				keptWords = append(keptWords, w)
			}
			s = strings.Join(keptWords, " ")
		}

		processed = append(processed, s)
	}

	return strings.Join(processed, " ")
}

// collapseDuplicateWords collapses consecutive identical words down to maxConsecutive occurrences.
func collapseDuplicateWords(text string, maxConsecutive int) string {
	if maxConsecutive <= 0 {
		return text
	}
	words := strings.Fields(text)
	if len(words) <= maxConsecutive {
		return text
	}

	result := make([]string, 0, len(words))
	var lastNorm string
	repeatCount := 0

	for _, w := range words {
		norm := strings.ToLower(strings.Trim(w, ",.!?:;\"'()[]{}~`*-_…—–"))
		if norm == "" {
			result = append(result, w)
			lastNorm = ""
			repeatCount = 0
			continue
		}

		if norm == lastNorm {
			repeatCount++
			if repeatCount > maxConsecutive {
				trailing := getSentencePunctuation(w)
				if trailing != "" && len(result) > 0 {
					prev := result[len(result)-1]
					if !strings.HasSuffix(prev, trailing) {
						result[len(result)-1] = strings.TrimRight(prev, ",;:") + trailing
					}
				}
				continue
			}
		} else {
			lastNorm = norm
			repeatCount = 1
		}
		result = append(result, w)
	}

	return strings.Join(result, " ")
}

// getSentencePunctuation extracts trailing sentence terminator runes (., !, ?) from a token.
func getSentencePunctuation(w string) string {
	for i := len(w) - 1; i >= 0; i-- {
		r := rune(w[i])
		if r == '!' || r == '?' || r == '.' {
			return w[i:]
		}
		if !unicode.IsPunct(r) && !unicode.IsSpace(r) {
			break
		}
	}
	return ""
}

// isEmojiVariationOrKeycap returns true for emoji variation selectors (FE0E, FE0F) and combining enclosing keycap (20E3).
func isEmojiVariationOrKeycap(r rune) bool {
	return r == 0xFE0E || r == 0xFE0F || r == 0x20E3
}

// stripZalgoMarks removes orphaned combining marks and caps consecutive Unicode non-spacing/enclosing
// combining marks (unicode.Mn, unicode.Me) at 2 per base rune so legitimate accented international text
// (e.g., Vietnamese, French, Spanish, German) is preserved while stacked Zalgo towers are stripped.
func stripZalgoMarks(text string) string {
	var b strings.Builder
	b.Grow(len(text))

	hasBase := false
	combiningCount := 0

	for _, r := range text {
		if !isEmojiVariationOrKeycap(r) && (unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r)) {
			if !hasBase {
				continue
			}
			combiningCount++
			if combiningCount > 2 {
				continue
			}
			b.WriteRune(r)
			continue
		}

		if unicode.IsSpace(r) {
			hasBase = false
			combiningCount = 0
		} else {
			hasBase = true
			combiningCount = 0
		}
		b.WriteRune(r)
	}

	return b.String()
}

// isUnicodeArtRune returns true if r belongs to Braille Patterns (U+2800..U+28FF),
// Box Drawing (U+2500..U+257F), Block Elements (U+2580..U+259F), or Geometric Shapes (U+25A0..U+25FF).
func isUnicodeArtRune(r rune) bool {
	return (r >= 0x2800 && r <= 0x28FF) || (r >= 0x2500 && r <= 0x25FF)
}

// stripASCIIArt removes Braille/box-drawing/block-element art characters and suppresses high-density
// ASCII symbol/punctuation floods (messages with >= 12 non-whitespace non-emoji runes where > 75% are symbols/punctuation).
func stripASCIIArt(text string) string {
	var b strings.Builder
	b.Grow(len(text))

	for _, r := range text {
		if isUnicodeArtRune(r) {
			continue
		}
		b.WriteRune(r)
	}

	cleaned := b.String()

	// Evaluate symbol density on non-emoji text so pure emoji strings (when SpeakEmotes=true) are not treated as ASCII art
	withoutEmojis := stripEmojis(cleaned)
	nonSpace := 0
	symbolOrPunct := 0
	for _, r := range withoutEmojis {
		if unicode.IsSpace(r) {
			continue
		}
		nonSpace++
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.Is(unicode.Mn, r) && !unicode.Is(unicode.Mc, r) {
			symbolOrPunct++
		}
	}

	if nonSpace >= 12 && float64(symbolOrPunct)/float64(nonSpace) > 0.75 {
		return ""
	}

	return cleaned
}

// HasVisibleText reports whether s contains at least one visible printable rune,
// rejecting whitespace, control characters, combining marks, format characters
// (such as U+FE0F or U+200B), and invisible Hangul/Braille blank fillers.
func HasVisibleText(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			continue
		}
		if unicode.In(r, unicode.Cf, unicode.Mn, unicode.Me, unicode.Mc) {
			continue
		}
		switch r {
		case 0x00AD, 0x115F, 0x1160, 0x17B4, 0x17B5, 0x180E, 0x2800, 0x3164, 0xFFA0:
			continue
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			return true
		}
	}
	return false
}
