//! Stateless Whisper `initial_prompt` construction, 224-token budget bounding,
//! prompt-echo detection, and CamelCase vocabulary alias derivation/application.
//!
//! Ported from Go `pkg/stt/prompt.go`.

use std::collections::{HashMap, HashSet};

use tc_config::STTVocabularyAlias;

/// Caps sanitized Whisper `initial_prompt` payloads to keep them safely within
/// Whisper's 224-token decoder prompt window across multilingual scripts.
pub const MAX_PROMPT_BYTES: usize = 400;
const MAX_VOCAB_PROMPT_BYTES: usize = 280;
const MAX_RECENT_PROMPT_WORDS: usize = 20;

/// Describes client-owned vocabulary and optional speech context used to construct
/// a bounded Whisper `initial_prompt`.
#[derive(Debug, Clone, Default)]
pub struct PromptBuildInput {
    pub custom_terms: Vec<String>,
    pub canonical_aliases: Vec<String>,
    pub auto_seed_chatters: Vec<String>,
    pub auto_seed_voice_phrases: Vec<String>,
    pub recent_speech: String,
}

/// Strips control characters, collapses whitespace, and truncates safely on a
/// UTF-8 word/char boundary to at most [`MAX_PROMPT_BYTES`] bytes.
pub fn sanitize_prompt(raw: &str) -> String {
    sanitize_prompt_limit(raw, MAX_PROMPT_BYTES)
}

fn sanitize_prompt_limit(raw: &str, max_bytes: usize) -> String {
    if max_bytes == 0 {
        return String::new();
    }
    let mut cleaned = String::with_capacity(raw.len());
    for c in raw.chars() {
        if c == '\u{FFFD}' {
            continue;
        }
        if c.is_control() {
            if matches!(c, '\n' | '\r' | '\t') {
                cleaned.push(' ');
            }
            continue;
        }
        cleaned.push(c);
    }
    let collapsed = cleaned.split_whitespace().collect::<Vec<_>>().join(" ");
    if collapsed.is_empty() {
        return String::new();
    }
    truncate_utf8_at_boundary(&collapsed, max_bytes)
}

fn truncate_utf8_at_boundary(s: &str, max_bytes: usize) -> String {
    if s.len() <= max_bytes {
        return s.to_string();
    }
    if max_bytes == 0 {
        return String::new();
    }
    let mut cut = 0usize;
    let mut last_space: Option<usize> = None;
    for (idx, ch) in s.char_indices() {
        let end = idx + ch.len_utf8();
        if end > max_bytes {
            break;
        }
        cut = end;
        if ch.is_whitespace() {
            last_space = Some(idx);
        }
    }
    if let Some(sp) = last_space {
        if sp > 0 && sp >= cut / 2 {
            return s[..sp].trim().to_string();
        }
    }
    s[..cut].trim().to_string()
}

fn is_valid_chatter_seed(raw: &str) -> Option<String> {
    let trimmed = raw.trim().trim_start_matches('@');
    let clean = sanitize_prompt(trimmed);
    if clean.is_empty() {
        return None;
    }
    let rune_count = clean.chars().count();
    let has_letter = clean.chars().any(char::is_alphabetic);
    if rune_count < 3 || !has_letter {
        return None;
    }
    Some(clean)
}

/// Assembles a bounded stateless Whisper `initial_prompt` prioritizing custom terms,
/// canonical alias targets, voice command phrases, and active chat usernames,
/// optionally followed by a trimmed recent-speech tail.
///
/// The returned `echo_terms` slice excludes `auto_seed_voice_phrases` so spoken
/// wake-word + voice-command combinations are never rejected as prompt echoes.
pub fn build_prompt(input: &PromptBuildInput) -> (String, Vec<String>) {
    let recent_tail = trim_last_words(
        &sanitize_prompt_limit(&input.recent_speech, MAX_PROMPT_BYTES),
        MAX_RECENT_PROMPT_WORDS,
    );
    let vocab_budget = if recent_tail.is_empty() {
        MAX_PROMPT_BYTES
    } else {
        MAX_VOCAB_PROMPT_BYTES
    };

    struct Candidate {
        term: String,
        is_voice: bool,
    }
    let mut candidates: Vec<Candidate> = Vec::new();
    let mut seen_idx: HashMap<String, usize> = HashMap::new();

    let mut add_candidate = |term: String, is_voice: bool| {
        if term.is_empty() {
            return;
        }
        let key = term.to_lowercase();
        if let Some(&idx) = seen_idx.get(&key) {
            if is_voice {
                candidates[idx].is_voice = true;
            }
            return;
        }
        seen_idx.insert(key, candidates.len());
        candidates.push(Candidate { term, is_voice });
    };

    for raw in &input.custom_terms {
        add_candidate(sanitize_prompt(raw), false);
    }
    for raw in &input.canonical_aliases {
        add_candidate(sanitize_prompt(raw), false);
    }
    for raw in &input.auto_seed_voice_phrases {
        add_candidate(sanitize_prompt(raw), true);
    }
    for raw in &input.auto_seed_chatters {
        if let Some(handle) = is_valid_chatter_seed(raw) {
            add_candidate(handle, false);
        }
    }

    let mut echo_terms = Vec::new();
    let mut vocab_builder = String::new();
    for cand in candidates {
        let sep_len = if vocab_builder.is_empty() { 0 } else { 2 }; // ", "
                                                                    // Reserve 1 byte for trailing "." on the assembled glossary sentence.
        if vocab_builder.len() + sep_len + cand.term.len() + 1 > vocab_budget {
            continue;
        }
        if !vocab_builder.is_empty() {
            vocab_builder.push_str(", ");
        }
        vocab_builder.push_str(&cand.term);
        if !cand.is_voice {
            echo_terms.push(cand.term);
        }
    }

    let vocab_part = if vocab_builder.is_empty() {
        String::new()
    } else {
        format!("{vocab_builder}.")
    };

    let assembled = match (!vocab_part.is_empty(), !recent_tail.is_empty()) {
        (true, true) => format!("{vocab_part} {recent_tail}"),
        (true, false) => vocab_part,
        (false, _) => recent_tail,
    };

    (sanitize_prompt(&assembled), echo_terms)
}

fn trim_last_words(s: &str, max_words: usize) -> String {
    if s.is_empty() || max_words == 0 {
        return String::new();
    }
    let words: Vec<&str> = s.split_whitespace().collect();
    if words.len() <= max_words {
        words.join(" ")
    } else {
        words[words.len() - max_words..].join(" ")
    }
}

fn tokenize_prompt_echo_words(s: &str) -> Vec<String> {
    let mut tokens = Vec::new();
    let mut cur = String::new();
    for c in s.chars() {
        if c.is_whitespace() || matches!(c, ',' | '.' | ';' | ':' | '!' | '?') {
            if !cur.is_empty() {
                tokens.push(cur.to_lowercase());
                cur.clear();
            }
            continue;
        }
        cur.push(c);
    }
    if !cur.is_empty() {
        tokens.push(cur.to_lowercase());
    }
    tokens
}

/// Reports whether `text` looks like Whisper regurgitating multiple glossary prompt
/// terms verbatim on breath/silence (e.g. `"MrPoundsign, TownCrier, CrowdDJ."`).
/// Single glossary words spoken normally are never rejected.
pub fn is_prompt_echo<S: AsRef<str>>(text: &str, glossary_terms: &[S]) -> bool {
    if glossary_terms.is_empty() {
        return false;
    }
    let text_tokens = tokenize_prompt_echo_words(text);
    if text_tokens.len() < 2 {
        return false;
    }

    let mut term_tokens: Vec<Vec<String>> = glossary_terms
        .iter()
        .map(|t| tokenize_prompt_echo_words(t.as_ref()))
        .filter(|toks| !toks.is_empty())
        .collect();
    if term_tokens.is_empty() {
        return false;
    }
    term_tokens.sort_by_key(|a| std::cmp::Reverse(a.len()));

    let mut pos = 0usize;
    let mut matched_terms = 0usize;
    while pos < text_tokens.len() {
        let mut matched_len = 0usize;
        for cand in &term_tokens {
            if pos + cand.len() <= text_tokens.len() && text_tokens[pos..pos + cand.len()] == **cand
            {
                matched_len = cand.len();
                break;
            }
        }
        if matched_len == 0 {
            return false;
        }
        pos += matched_len;
        matched_terms += 1;
    }
    matched_terms >= 2
}

/// Splits a single-token CamelCase or PascalCase identifier on case transitions
/// (`lower->Upper` and `UPPER->Upper+lower`), returning `None` if the term has spaces,
/// non-alphanumeric characters, or fewer than 2 parts.
pub fn split_camel_case(term: &str) -> Option<Vec<String>> {
    let trimmed = term.trim();
    if trimmed.is_empty() || trimmed.chars().any(char::is_whitespace) {
        return None;
    }
    let chars: Vec<char> = trimmed.chars().collect();
    if chars.len() < 2 || !chars.iter().all(|c| c.is_alphanumeric()) {
        return None;
    }

    let mut parts = Vec::new();
    let mut start = 0usize;
    for i in 1..chars.len() {
        let prev = chars[i - 1];
        let cur = chars[i];
        let next = chars.get(i + 1).copied();
        let is_boundary = (prev.is_lowercase() && cur.is_uppercase())
            || (prev.is_uppercase() && cur.is_uppercase() && next.is_some_and(char::is_lowercase));
        if is_boundary {
            parts.push(chars[start..i].iter().collect());
            start = i;
        }
    }
    parts.push(chars[start..].iter().collect());
    if parts.len() < 2 {
        None
    } else {
        Some(parts)
    }
}

fn is_common_honorific_prefix(part: &str) -> bool {
    matches!(part.to_lowercase().as_str(), "mr" | "mrs" | "ms" | "dr")
}

/// Generates deterministic spoken-form normalization aliases (spaced, hyphenated,
/// joined, and honorific `"Mr. Name"`) for CamelCase custom vocabulary terms.
pub fn derive_camel_case_aliases(terms: &[String]) -> Vec<STTVocabularyAlias> {
    if terms.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::new();
    let mut seen = HashSet::with_capacity(terms.len() * 4);
    let mut add = |spoken: String, canon: &str| {
        let norm_spoken = spoken.split_whitespace().collect::<Vec<_>>().join(" ");
        if norm_spoken.is_empty() || canon.is_empty() {
            return;
        }
        let key = norm_spoken.to_lowercase();
        if seen.insert(key) {
            out.push(STTVocabularyAlias {
                spoken: norm_spoken,
                canonical: canon.to_string(),
            });
        }
    };

    for raw in terms {
        let canon = raw.trim();
        let Some(parts) = split_camel_case(canon) else {
            continue;
        };
        add(parts.join(" "), canon);
        add(parts.join("-"), canon);
        add(canon.to_string(), canon);
        if is_common_honorific_prefix(&parts[0]) {
            add(format!("{}. {}", parts[0], parts[1..].join(" ")), canon);
        }
    }
    out
}

/// Merges explicit user aliases with auto-derived CamelCase aliases from explicit custom
/// vocabulary terms. Explicit aliases take precedence.
pub fn effective_vocabulary_aliases(
    terms: &[String],
    explicit: &[STTVocabularyAlias],
) -> Vec<STTVocabularyAlias> {
    let derived = derive_camel_case_aliases(terms);
    if explicit.is_empty() {
        return derived;
    }
    if derived.is_empty() {
        return explicit.to_vec();
    }

    let mut out = Vec::with_capacity(explicit.len() + derived.len());
    let mut seen = HashSet::with_capacity(explicit.len() + derived.len());
    for a in explicit {
        let spoken = a.spoken.split_whitespace().collect::<Vec<_>>().join(" ");
        let canonical = a.canonical.split_whitespace().collect::<Vec<_>>().join(" ");
        if spoken.is_empty() || canonical.is_empty() {
            continue;
        }
        let key = spoken.to_lowercase();
        if seen.insert(key) {
            out.push(STTVocabularyAlias { spoken, canonical });
        }
    }
    for a in derived {
        let key = a.spoken.to_lowercase();
        if seen.insert(key) {
            out.push(a);
        }
    }
    out
}

/// Replaces configured spoken phrases with canonical spellings using case-insensitive
/// Unicode word-boundary matching (longest spoken phrases first).
pub fn apply_vocabulary_aliases(text: &str, aliases: &[STTVocabularyAlias]) -> String {
    if text.is_empty() || aliases.is_empty() {
        return text.to_string();
    }

    struct CompiledAlias {
        spoken_lower_chars: Vec<char>,
        canonical: String,
    }

    let mut compiled: Vec<CompiledAlias> = aliases
        .iter()
        .filter_map(|a| {
            let spoken = a.spoken.trim();
            let canonical = a.canonical.trim();
            if spoken.is_empty() || canonical.is_empty() {
                return None;
            }
            Some(CompiledAlias {
                spoken_lower_chars: spoken.to_lowercase().chars().collect(),
                canonical: canonical.to_string(),
            })
        })
        .collect();

    if compiled.is_empty() {
        return text.to_string();
    }
    compiled.sort_by_key(|a| std::cmp::Reverse(a.spoken_lower_chars.len()));

    let orig_chars: Vec<char> = text.chars().collect();
    // Build a lowercase char slice aligned carefully via per-char case check so Unicode
    // expansions cannot shift indices relative to `orig_chars`.
    let mut out = String::with_capacity(text.len());
    let mut changed = false;
    let mut i = 0usize;

    while i < orig_chars.len() {
        let mut matched: Option<&CompiledAlias> = None;
        for cand in &compiled {
            let n = cand.spoken_lower_chars.len();
            if i + n > orig_chars.len() {
                continue;
            }
            if i > 0 && orig_chars[i - 1].is_alphanumeric() {
                continue;
            }
            if i + n < orig_chars.len() && orig_chars[i + n].is_alphanumeric() {
                continue;
            }
            let slice_str: String = orig_chars[i..i + n].iter().collect();
            let lower_chars: Vec<char> = slice_str.to_lowercase().chars().collect();
            if lower_chars == cand.spoken_lower_chars {
                matched = Some(cand);
                break;
            }
        }
        if let Some(m) = matched {
            out.push_str(&m.canonical);
            i += m.spoken_lower_chars.len();
            changed = true;
            continue;
        }
        out.push(orig_chars[i]);
        i += 1;
    }

    if changed {
        out
    } else {
        text.to_string()
    }
}
