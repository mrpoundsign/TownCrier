//! Ignore-phrase pattern expansion and elongation-tolerant matching.
//!
//! Ported from Go `pkg/translate/ignore.go`.

use crate::cache::{has_translatable_letters, is_sentence_terminator};
use crate::detect::is_all_universal_chat_slang;
use crate::unicode_script::{is_han, is_hiragana, is_katakana};

/// Expansion cap per pattern (aliases `tc_phrase::MAX_EXPANDED_PER_PATTERN`).
pub const MAX_EXPANDED_PHRASES_PER_PATTERN: usize = tc_phrase::MAX_EXPANDED_PER_PATTERN;
/// Total expansion cap across a pattern list (aliases `tc_phrase::MAX_EXPANDED_TOTAL`).
pub const MAX_TOTAL_EXPANDED_PHRASES: usize = tc_phrase::MAX_EXPANDED_TOTAL;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct RuneRun {
    r: char,
    count: usize,
}

/// Expands a single ignore-translation pattern containing optional parenthesized
/// comma-separated choice groups, e.g. `"(hi, hello) nana"` -> `["hi nana", "hello nana"]`.
/// Delegates to [`tc_phrase::expand`].
pub fn expand_ignore_phrase(pattern: &str) -> Vec<String> {
    tc_phrase::expand(pattern)
}

/// Expands and deduplicates a slice of ignore-translation patterns in order,
/// capping total expanded phrases at [`MAX_TOTAL_EXPANDED_PHRASES`].
pub fn expand_ignore_phrases<S: AsRef<str>>(patterns: &[S]) -> Vec<String> {
    tc_phrase::expand_list(patterns)
}

pub(crate) fn encode_rune_runs(lower_word: &str) -> Vec<RuneRun> {
    if lower_word.is_empty() {
        return Vec::new();
    }
    let mut runs: Vec<RuneRun> = Vec::new();
    for r in lower_word.chars() {
        if let Some(last) = runs.last_mut() {
            if last.r == r {
                last.count += 1;
                continue;
            }
        }
        runs.push(RuneRun { r, count: 1 });
    }
    runs
}

pub(crate) fn match_elongated_runs(pattern: &[RuneRun], candidate: &[RuneRun]) -> bool {
    if pattern.is_empty() || pattern.len() != candidate.len() {
        return false;
    }
    pattern
        .iter()
        .zip(candidate.iter())
        .all(|(p, c)| p.r == c.r && c.count >= p.count)
}

#[derive(Debug, Clone)]
struct IgnoreTokenPattern {
    tokens: Vec<Vec<RuneRun>>,
}

#[derive(Debug, Clone)]
struct ProbeToken {
    start_byte: usize,
    end_byte: usize,
    runs: Vec<RuneRun>,
}

#[derive(Debug, Clone, Copy)]
struct ByteSpan {
    start: usize,
    end: usize,
}

/// Matches expanded ignore phrases against chat messages using case-insensitive
/// word-boundary matching with stretched-letter (elongation) tolerance.
#[derive(Debug, Clone, Default)]
pub struct IgnoreMatcher {
    word_seqs: Vec<IgnoreTokenPattern>,
    cjk_literals: Vec<Vec<char>>,
}

impl IgnoreMatcher {
    /// Expands `patterns` and compiles a reusable [`IgnoreMatcher`].
    pub fn new<S: AsRef<str>>(patterns: &[S]) -> Self {
        let expanded = expand_ignore_phrases(patterns);
        if expanded.is_empty() {
            return Self::default();
        }
        let mut word_seqs = Vec::new();
        let mut cjk_literals: Vec<Vec<char>> = Vec::new();

        for phrase in expanded {
            if contains_cjk_script(&phrase) && !phrase.contains([' ', '\t', '\n', '\r']) {
                cjk_literals.push(phrase.to_lowercase().chars().collect());
                continue;
            }
            let words = split_word_tokens(&phrase);
            if words.is_empty() {
                continue;
            }
            let tokens = words
                .into_iter()
                .map(|w| encode_rune_runs(&w.to_lowercase()))
                .collect();
            word_seqs.push(IgnoreTokenPattern { tokens });
        }

        // Longest token sequences first so multi-word phrases match before single-word suffixes.
        word_seqs.sort_by_key(|a| std::cmp::Reverse(a.tokens.len()));
        cjk_literals.sort_by_key(|a| std::cmp::Reverse(a.len()));

        Self {
            word_seqs,
            cjk_literals,
        }
    }

    /// Reports whether the matcher has no active ignore patterns.
    pub fn is_empty(&self) -> bool {
        self.word_seqs.is_empty() && self.cjk_literals.is_empty()
    }

    /// Removes matched ignore phrases from `probe` while preserving unmatched text
    /// and punctuation so remaining foreign words retain full detection signal.
    pub fn strip_from_probe(&self, probe: &str) -> String {
        if self.is_empty() || probe.is_empty() {
            return probe.to_string();
        }

        let mut spans: Vec<ByteSpan> = Vec::new();

        // 1. Word-sequence matching (greedy left-to-right, longest sequence first).
        if !self.word_seqs.is_empty() {
            let toks = tokenize_probe_with_spans(probe);
            let mut i = 0;
            while i < toks.len() {
                let mut matched_len = 0;
                for pat in &self.word_seqs {
                    let n = pat.tokens.len();
                    if i + n > toks.len() {
                        continue;
                    }
                    if match_token_sequence(probe, &toks[i..i + n], &pat.tokens) {
                        matched_len = n;
                        break;
                    }
                }
                if matched_len > 0 {
                    spans.push(ByteSpan {
                        start: toks[i].start_byte,
                        end: toks[i + matched_len - 1].end_byte,
                    });
                    i += matched_len;
                } else {
                    i += 1;
                }
            }
        }

        // 2. CJK literal substring matching (CJK text has no spaces between words).
        if !self.cjk_literals.is_empty() {
            spans.extend(find_cjk_literal_spans(probe, &self.cjk_literals));
        }

        if spans.is_empty() {
            return probe.to_string();
        }

        spans.sort_by(|a, b| a.start.cmp(&b.start).then_with(|| a.end.cmp(&b.end)));

        let mut out = String::with_capacity(probe.len());
        let mut cursor = 0usize;
        for sp in spans {
            let start = sp.start.max(cursor);
            let end = sp.end.min(probe.len());
            if start < end {
                out.push_str(&probe[cursor..start]);
                cursor = end;
            } else if start > cursor {
                out.push_str(&probe[cursor..start]);
                cursor = start;
            }
        }
        if cursor < probe.len() {
            out.push_str(&probe[cursor..]);
        }
        out.split_whitespace().collect::<Vec<_>>().join(" ")
    }

    /// Reports whether `probe` contains no non-ignored foreign content (after stripping
    /// ignored phrases, only punctuation/numbers or universal chat slang remain).
    pub fn is_fully_ignored(&self, probe: &str) -> bool {
        if self.is_empty() {
            return false;
        }
        let stripped = self.strip_from_probe(probe);
        if !has_translatable_letters(&stripped) {
            return true;
        }
        is_all_universal_chat_slang(&stripped)
    }
}

fn match_token_sequence(probe: &str, cand: &[ProbeToken], pat: &[Vec<RuneRun>]) -> bool {
    if cand.len() != pat.len() {
        return false;
    }
    for i in 0..pat.len() {
        if i > 0 {
            let gap = &probe[cand[i - 1].end_byte..cand[i].start_byte];
            if contains_sentence_break(gap) {
                return false;
            }
        }
        if !match_elongated_runs(&pat[i], &cand[i].runs) {
            return false;
        }
    }
    true
}

fn contains_sentence_break(gap: &str) -> bool {
    gap.chars()
        .any(|r| is_sentence_terminator(r) || r == '\n' || r == '\r')
}

fn split_word_tokens(s: &str) -> Vec<&str> {
    s.split(|r: char| !r.is_alphanumeric())
        .filter(|tok| !tok.is_empty())
        .collect()
}

fn tokenize_probe_with_spans(s: &str) -> Vec<ProbeToken> {
    let mut toks = Vec::new();
    let mut in_tok = false;
    let mut tok_start = 0usize;
    for (i, r) in s.char_indices() {
        let is_word = r.is_alphanumeric();
        if is_word {
            if !in_tok {
                in_tok = true;
                tok_start = i;
            }
        } else if in_tok {
            toks.push(ProbeToken {
                start_byte: tok_start,
                end_byte: i,
                runs: encode_rune_runs(&s[tok_start..i].to_lowercase()),
            });
            in_tok = false;
        }
    }
    if in_tok {
        toks.push(ProbeToken {
            start_byte: tok_start,
            end_byte: s.len(),
            runs: encode_rune_runs(&s[tok_start..].to_lowercase()),
        });
    }
    toks
}

fn contains_cjk_script(s: &str) -> bool {
    s.chars()
        .any(|r| is_han(r) || is_hiragana(r) || is_katakana(r))
}

fn find_cjk_literal_spans(probe: &str, literals: &[Vec<char>]) -> Vec<ByteSpan> {
    struct RunePos {
        lower: char,
        start: usize,
        end: usize,
    }
    let mut positions = Vec::with_capacity(probe.len());
    for (i, r) in probe.char_indices() {
        let lower = r.to_lowercase().next().unwrap_or(r);
        positions.push(RunePos {
            lower,
            start: i,
            end: i + r.len_utf8(),
        });
    }
    let mut spans = Vec::new();
    let mut i = 0;
    while i < positions.len() {
        let mut matched_runes = 0;
        for lit in literals {
            let n = lit.len();
            if i + n > positions.len() {
                continue;
            }
            if (0..n).all(|k| positions[i + k].lower == lit[k]) {
                matched_runes = n;
                break;
            }
        }
        if matched_runes > 0 {
            spans.push(ByteSpan {
                start: positions[i].start,
                end: positions[i + matched_runes - 1].end,
            });
            i += matched_runes;
        } else {
            i += 1;
        }
    }
    spans
}
