package translate

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/pkg/phrase"
)

// Expansion caps alias the shared phrase limits (referenced by translate tests).
const (
	maxExpandedPhrasesPerPattern = phrase.MaxExpandedPerPattern
	maxTotalExpandedPhrases      = phrase.MaxExpandedTotal
)

type runeRun struct {
	r     rune
	count int
}

// ExpandIgnorePhrase expands a single ignore-translation pattern containing optional
// parenthesized comma-separated choice groups, e.g. "(hi, hello) nana" -> ["hi nana", "hello nana"].
// It delegates to the shared phrase.Expand helper; see that package for full semantics.
func ExpandIgnorePhrase(pattern string) []string {
	return phrase.Expand(pattern)
}

// ExpandIgnorePhrases expands and deduplicates a slice of ignore-translation patterns in order,
// capping total expanded phrases at 2048.
func ExpandIgnorePhrases(patterns []string) []string {
	return phrase.ExpandList(patterns)
}

func encodeRuneRuns(lowerWord string) []runeRun {
	if lowerWord == "" {
		return nil
	}
	var runs []runeRun
	for _, r := range lowerWord {
		if n := len(runs); n > 0 && runs[n-1].r == r {
			runs[n-1].count++
			continue
		}
		runs = append(runs, runeRun{r: r, count: 1})
	}
	return runs
}

func matchElongatedRuns(pattern, candidate []runeRun) bool {
	if len(pattern) == 0 || len(pattern) != len(candidate) {
		return false
	}
	for i := range pattern {
		if pattern[i].r != candidate[i].r || candidate[i].count < pattern[i].count {
			return false
		}
	}
	return true
}

type ignoreTokenPattern struct {
	tokens [][]runeRun
}

type probeToken struct {
	startByte int
	endByte   int
	runs      []runeRun
}

type byteSpan struct {
	start int
	end   int
}

// IgnoreMatcher matches expanded ignore phrases against chat messages using
// case-insensitive word-boundary matching with stretched-letter (elongation) tolerance.
type IgnoreMatcher struct {
	expanded    []string
	wordSeqs    []ignoreTokenPattern
	cjkLiterals [][]rune
}

// NewIgnoreMatcher expands patterns and compiles a reusable IgnoreMatcher.
func NewIgnoreMatcher(patterns []string) *IgnoreMatcher {
	expanded := ExpandIgnorePhrases(patterns)
	if len(expanded) == 0 {
		return &IgnoreMatcher{}
	}
	m := &IgnoreMatcher{
		expanded: expanded,
	}
	for _, phrase := range expanded {
		if containsCJKScript(phrase) && !strings.ContainsAny(phrase, " \t\n\r") {
			m.cjkLiterals = append(m.cjkLiterals, []rune(strings.ToLower(phrase)))
			continue
		}
		words := splitWordTokens(phrase)
		if len(words) == 0 {
			continue
		}
		runs := make([][]runeRun, len(words))
		for i, w := range words {
			runs[i] = encodeRuneRuns(strings.ToLower(w))
		}
		m.wordSeqs = append(m.wordSeqs, ignoreTokenPattern{tokens: runs})
	}

	// Sort longest token sequences first so multi-word phrases match before single-word suffixes.
	slices.SortStableFunc(m.wordSeqs, func(a, b ignoreTokenPattern) int {
		if len(b.tokens) != len(a.tokens) {
			return len(b.tokens) - len(a.tokens)
		}
		return 0
	})
	slices.SortStableFunc(m.cjkLiterals, func(a, b []rune) int {
		return len(b) - len(a)
	})
	return m
}

// Empty reports whether the matcher has no active ignore patterns.
func (m *IgnoreMatcher) Empty() bool {
	return m == nil || (len(m.wordSeqs) == 0 && len(m.cjkLiterals) == 0)
}

// ExpandedPhrases returns the expanded, deduplicated phrases compiled into this matcher.
func (m *IgnoreMatcher) ExpandedPhrases() []string {
	if m == nil {
		return nil
	}
	return slices.Clone(m.expanded)
}

// StripFromProbe removes matched ignore phrases from probe while preserving unmatched
// text and punctuation so remaining foreign words retain full detection signal.
func (m *IgnoreMatcher) StripFromProbe(probe string) string {
	if m.Empty() || probe == "" {
		return probe
	}

	var spans []byteSpan

	// 1. Word-sequence matching (greedy left-to-right, longest sequence first).
	if len(m.wordSeqs) > 0 {
		toks := tokenizeProbeWithSpans(probe)
		for i := 0; i < len(toks); {
			matchedLen := 0
			for _, pat := range m.wordSeqs {
				n := len(pat.tokens)
				if i+n > len(toks) {
					continue
				}
				if matchTokenSequence(probe, toks[i:i+n], pat.tokens) {
					matchedLen = n
					break
				}
			}
			if matchedLen > 0 {
				spans = append(spans, byteSpan{
					start: toks[i].startByte,
					end:   toks[i+matchedLen-1].endByte,
				})
				i += matchedLen
			} else {
				i++
			}
		}
	}

	// 2. CJK literal substring matching (CJK text has no spaces between words).
	if len(m.cjkLiterals) > 0 {
		spans = append(spans, findCJKLiteralSpans(probe, m.cjkLiterals)...)
	}

	if len(spans) == 0 {
		return probe
	}

	slices.SortFunc(spans, func(a, b byteSpan) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return a.end - b.end
	})

	var b strings.Builder
	b.Grow(len(probe))
	cursor := 0
	for _, sp := range spans {
		start := max(sp.start, cursor)
		end := min(sp.end, len(probe))
		if start < end {
			b.WriteString(probe[cursor:start])
			cursor = end
		} else if start > cursor {
			b.WriteString(probe[cursor:start])
			cursor = start
		}
	}
	if cursor < len(probe) {
		b.WriteString(probe[cursor:])
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// IsFullyIgnored reports whether probe contains no non-ignored foreign content
// (i.e. after stripping ignored phrases, only punctuation/numbers or universal chat slang remain).
func (m *IgnoreMatcher) IsFullyIgnored(probe string) bool {
	if m.Empty() {
		return false
	}
	stripped := m.StripFromProbe(probe)
	if !hasTranslatableLetters(stripped) {
		return true
	}
	return isAllUniversalChatSlang(stripped)
}

func matchTokenSequence(probe string, cand []probeToken, pat [][]runeRun) bool {
	if len(cand) != len(pat) {
		return false
	}
	for i := range pat {
		if i > 0 {
			gap := probe[cand[i-1].endByte:cand[i].startByte]
			if containsSentenceBreak(gap) {
				return false
			}
		}
		if !matchElongatedRuns(pat[i], cand[i].runs) {
			return false
		}
	}
	return true
}

func containsSentenceBreak(gap string) bool {
	for _, r := range gap {
		if isSentenceTerminator(r) || r == '\n' || r == '\r' {
			return true
		}
	}
	return false
}

func splitWordTokens(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func tokenizeProbeWithSpans(s string) []probeToken {
	var toks []probeToken
	inTok := false
	tokStart := 0
	for i, r := range s {
		isWord := unicode.IsLetter(r) || unicode.IsDigit(r)
		if isWord {
			if !inTok {
				inTok = true
				tokStart = i
			}
		} else if inTok {
			toks = append(toks, probeToken{
				startByte: tokStart,
				endByte:   i,
				runs:      encodeRuneRuns(strings.ToLower(s[tokStart:i])),
			})
			inTok = false
		}
	}
	if inTok {
		toks = append(toks, probeToken{
			startByte: tokStart,
			endByte:   len(s),
			runs:      encodeRuneRuns(strings.ToLower(s[tokStart:])),
		})
	}
	return toks
}

func containsCJKScript(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			return true
		}
	}
	return false
}

func findCJKLiteralSpans(probe string, literals [][]rune) []byteSpan {
	type runePos struct {
		lower rune
		start int
		end   int
	}
	positions := make([]runePos, 0, len(probe))
	for i, r := range probe {
		positions = append(positions, runePos{
			lower: unicode.ToLower(r),
			start: i,
			end:   i + utf8.RuneLen(r),
		})
	}
	var spans []byteSpan
	for i := 0; i < len(positions); {
		matchedRunes := 0
		for _, lit := range literals {
			n := len(lit)
			if i+n > len(positions) {
				continue
			}
			ok := true
			for k := range n {
				if positions[i+k].lower != lit[k] {
					ok = false
					break
				}
			}
			if ok {
				matchedRunes = n
				break
			}
		}
		if matchedRunes > 0 {
			spans = append(spans, byteSpan{
				start: positions[i].start,
				end:   positions[i+matchedRunes-1].end,
			})
			i += matchedRunes
		} else {
			i++
		}
	}
	return spans
}
