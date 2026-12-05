// Package phrase expands parenthesized comma-separated choice groups in trigger
// patterns, e.g. "(activate, switch to) desktop" -> ["activate desktop", "switch to desktop"].
// It backs both translation ignore phrases and bot voice command triggers.
package phrase

import (
	"strings"
	"unicode/utf8"
)

const (
	// MaxExpandedPerPattern caps expansion of a single pattern to prevent combinatorial explosion.
	MaxExpandedPerPattern = 256
	// MaxExpandedTotal caps expansion across a pattern list.
	MaxExpandedTotal = 2048
)

// Expand expands a single pattern containing optional parenthesized
// comma-separated choice groups, e.g. "(hi, hello) nana" -> ["hi nana", "hello nana"].
// Nested groups and empty choices like "(, hi, hey) nana" are supported; unbalanced parentheses
// safely degrade to literal characters. Results are whitespace-normalized, deduplicated
// case-insensitively, and capped at MaxExpandedPerPattern phrases.
func Expand(pattern string) []string {
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" {
		return nil
	}
	raw, _ := parseSeq(trimmed, 0, false)
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, candidate := range raw {
		norm := normalizeWhitespace(candidate)
		if norm == "" {
			continue
		}
		key := strings.ToLower(norm)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, norm)
		if len(out) >= MaxExpandedPerPattern {
			break
		}
	}
	return out
}

// ExpandList expands and deduplicates a slice of patterns in order,
// capping total expanded phrases at MaxExpandedTotal.
func ExpandList(patterns []string) []string {
	if len(patterns) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	for _, pat := range patterns {
		for _, exp := range Expand(pat) {
			key := strings.ToLower(exp)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, exp)
			if len(out) >= MaxExpandedTotal {
				return out
			}
		}
	}
	return out
}

func normalizeWhitespace(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return strings.Join(fields, " ")
}

func parseSeq(s string, pos int, inGroup bool) ([]string, int) {
	cur := []string{""}
	for pos < len(s) {
		ch := s[pos]
		if inGroup && (ch == ',' || ch == ')') {
			return cur, pos
		}
		if ch == '(' {
			if choices, endPos, ok := parseGroup(s, pos+1); ok {
				cur = cartesianAppend(cur, choices, MaxExpandedPerPattern)
				pos = endPos + 1
				continue
			}
		}
		r, width := utf8.DecodeRuneInString(s[pos:])
		if width <= 0 {
			break
		}
		rs := string(r)
		for i := range cur {
			cur[i] += rs
		}
		pos += width
	}
	return cur, pos
}

func parseGroup(s string, pos int) ([]string, int, bool) {
	var choices []string
	for {
		branch, nextPos := parseSeq(s, pos, true)
		for _, item := range branch {
			if len(choices) >= MaxExpandedPerPattern {
				break
			}
			choices = append(choices, item)
		}
		if nextPos >= len(s) {
			// Unbalanced '(' — caller falls back to treating '(' literally.
			return nil, pos, false
		}
		if s[nextPos] == ')' {
			return choices, nextPos, true
		}
		if s[nextPos] == ',' {
			pos = nextPos + 1
			continue
		}
		return nil, pos, false
	}
}

func cartesianAppend(prefixes, suffixes []string, capLimit int) []string {
	if len(prefixes) == 0 || len(suffixes) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(prefixes)*len(suffixes), capLimit))
	for _, p := range prefixes {
		for _, sf := range suffixes {
			out = append(out, p+sf)
			if len(out) >= capLimit {
				return out
			}
		}
	}
	return out
}

// SplitTopLevel splits s on sep bytes that appear outside any parentheses, for
// comma-separated alias lists whose entries may contain choice groups.
// Unbalanced parentheses degrade gracefully: an unclosed '(' treats the rest as nested.
func SplitTopLevel(s string, sep byte) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if s[i] == sep && depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}
