//! Whisper STT transcript normalization, phonetic matching, and wake-word parsing.
//!
//! Ported from Go `internal/bot/voice_match.go`.

use chrono::{DateTime, Utc};
use tc_phrase::{expand, split_top_level};

/// Describes how a configured `BotVoiceCommandDef` evaluated against a transcript.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct VoiceCommandMatch {
    pub command_id: String,
    pub command_name: String,
    pub phrase: String,
    pub match_mode: String,
    pub action_id: String,
    pub action_name: String,
    pub matched_text: String,
    pub fired: bool,
    pub skip_reason: String,
}

/// Records a Whisper transcription (or interactive test phrase) along with
/// wake-word state and command matching diagnostics.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VoiceTranscriptEvent {
    pub timestamp: DateTime<Utc>,
    pub raw_text: String,
    pub normalized: String,
    pub detected_lang: String,
    pub decode_ms: i64,
    pub wake_word: String,
    /// One of `""`, `"armed"`, `"same_utterance"`, `"armed_window"`, `"waiting"`.
    pub wake_state: String,
    pub effective: String,
    pub matches: Vec<VoiceCommandMatch>,
    pub note: String,
}

/// Lowercases raw speech text, strips apostrophes and punctuation,
/// and collapses runs of whitespace into single spaces.
pub fn normalize_voice_text(raw: &str) -> String {
    voice_tokens(raw).join(" ")
}

pub(crate) fn voice_tokens(raw: &str) -> Vec<String> {
    let mut cleaned = String::with_capacity(raw.len());
    for ch in raw.chars().flat_map(char::to_lowercase) {
        if ch == '\'' || ch == '’' {
            // Join contractions ("don't" -> "dont").
        } else if ch.is_alphanumeric() {
            cleaned.push(ch);
        } else {
            cleaned.push(' ');
        }
    }
    cleaned
        .split_whitespace()
        .map(ToString::to_string)
        .collect()
}

fn is_ascii_short_vowel(c: u8) -> bool {
    matches!(c, b'a' | b'e' | b'i' | b'o' | b'u' | b'y')
}

/// Produces a compact consonant/vowel-initial signature so common proper-noun
/// STT drifts (`"octo"` vs `"auto"` / `"otto"` / `"octa"` / `"okto"`) compare closely.
pub(crate) fn phonetic_key(word: &str) -> String {
    let trimmed = word.trim().to_ascii_lowercase();
    let w = trimmed.as_bytes();
    if w.is_empty() {
        return String::new();
    }
    let mut out = String::with_capacity(w.len());
    let mut last: u8 = 0;
    let mut emit = |ch: u8| {
        if ch != 0 && ch != last {
            out.push(ch as char);
            last = ch;
        }
    };

    let mut i = 0usize;
    if is_ascii_short_vowel(w[0]) {
        emit(b'A');
        while i < w.len() && is_ascii_short_vowel(w[i]) {
            i += 1;
        }
    }

    while i < w.len() {
        let rest = &w[i..];
        if i == 0 && (rest.starts_with(b"kn") || rest.starts_with(b"gn")) {
            emit(b'n');
            i += 2;
        } else if i == 0 && rest.starts_with(b"wr") {
            emit(b'r');
            i += 2;
        } else if rest.starts_with(b"tch") {
            emit(b'x');
            i += 3;
        } else if rest.starts_with(b"sh") || rest.starts_with(b"ch") {
            emit(b'x');
            i += 2;
        } else if rest.starts_with(b"ph") {
            emit(b'f');
            i += 2;
        } else if rest.starts_with(b"th") {
            emit(b't');
            i += 2;
        } else if rest.starts_with(b"wh") {
            emit(b'w');
            i += 2;
        } else if rest.starts_with(b"ck") {
            emit(b'k');
            i += 2;
        } else {
            let c = w[i];
            if is_ascii_short_vowel(c) {
                // Interior vowels are omitted after the leading vowel group.
            } else if c == b'c' {
                if i + 1 < w.len() && matches!(w[i + 1], b'e' | b'i' | b'y') {
                    emit(b's');
                } else {
                    emit(b'k');
                }
            } else if c == b'q' {
                emit(b'k');
            } else if c == b'z' {
                emit(b's');
            } else if c == b'v' {
                emit(b'f');
            } else {
                emit(c);
            }
            i += 1;
        }
    }
    out
}

pub(crate) fn levenshtein(a: &str, b: &str) -> usize {
    let ra: Vec<char> = a.chars().collect();
    let rb: Vec<char> = b.chars().collect();
    if ra.is_empty() {
        return rb.len();
    }
    if rb.is_empty() {
        return ra.len();
    }
    let mut prev: Vec<usize> = (0..=rb.len()).collect();
    let mut curr = vec![0usize; rb.len() + 1];
    for (i, &ca) in ra.iter().enumerate() {
        curr[0] = i + 1;
        for (j, &cb) in rb.iter().enumerate() {
            let cost = usize::from(ca != cb);
            let del = prev[j + 1] + 1;
            let ins = curr[j] + 1;
            let sub = prev[j] + cost;
            curr[j + 1] = del.min(ins).min(sub);
        }
        std::mem::swap(&mut prev, &mut curr);
    }
    prev[rb.len()]
}

pub(crate) fn tokens_match_phonetic(spoken: &str, target: &str) -> bool {
    if spoken.is_empty() || target.is_empty() {
        return false;
    }
    if spoken == target {
        return true;
    }
    let key_t = phonetic_key(target);
    let key_s = phonetic_key(spoken);
    if key_t.len() >= 2 && key_s == key_t {
        return true;
    }
    let raw_dist = levenshtein(spoken, target);
    let t_len = target.chars().count();
    let s_len = spoken.chars().count();
    if t_len >= 4 && raw_dist <= 1 {
        return true;
    }
    if t_len >= 7 && raw_dist <= 2 {
        return true;
    }
    if t_len >= 4
        && s_len >= 3
        && key_t.len() >= 2
        && key_s.len() >= 2
        && key_t.as_bytes()[0] == key_s.as_bytes()[0]
        && levenshtein(&key_s, &key_t) <= 1
        && raw_dist <= 2
    {
        return true;
    }
    false
}

pub(crate) fn match_tokens_contains(spoken: &[String], target: &[String]) -> Option<String> {
    if spoken.is_empty() || target.is_empty() || spoken.len() < target.len() {
        return None;
    }
    for i in 0..=spoken.len() - target.len() {
        if spoken[i..i + target.len()] == *target {
            return Some(spoken[i..i + target.len()].join(" "));
        }
    }
    None
}

fn match_tokens_phonetic_rec(
    spoken: &[String],
    si: usize,
    target: &[String],
    ti: usize,
) -> Option<usize> {
    if ti == target.len() {
        return Some(si);
    }
    if si >= spoken.len() {
        return None;
    }
    let want = &target[ti];
    if tokens_match_phonetic(&spoken[si], want) {
        if let Some(end_idx) = match_tokens_phonetic_rec(spoken, si + 1, target, ti + 1) {
            return Some(end_idx);
        }
    }
    if si + 1 < spoken.len() {
        let joined = format!("{}{}", spoken[si], spoken[si + 1]);
        if tokens_match_phonetic(&joined, want) {
            if let Some(end_idx) = match_tokens_phonetic_rec(spoken, si + 2, target, ti + 1) {
                return Some(end_idx);
            }
        }
    }
    None
}

pub(crate) fn match_tokens_phonetic_at(
    spoken: &[String],
    start: usize,
    target: &[String],
) -> Option<usize> {
    match_tokens_phonetic_rec(spoken, start, target, 0).map(|end_idx| end_idx - start)
}

pub(crate) fn match_tokens_phonetic(spoken: &[String], target: &[String]) -> Option<String> {
    if spoken.is_empty() || target.is_empty() {
        return None;
    }
    for i in 0..spoken.len() {
        if let Some(consumed) = match_tokens_phonetic_at(spoken, i, target) {
            return Some(spoken[i..i + consumed].join(" "));
        }
    }
    None
}

/// Checks if any wake-word alias (supporting `(a, b)` choice groups via `tc-phrase`)
/// phonetically matches within `transcript` and returns the remaining tokens after it.
pub(crate) fn strip_wake_word(transcript: &str, wake_word: &str) -> Option<String> {
    let spoken = voice_tokens(transcript);
    if spoken.is_empty() {
        return None;
    }
    for alias in split_top_level(wake_word, ',') {
        for trigger in expand(alias) {
            let target = voice_tokens(&trigger);
            if target.is_empty() {
                continue;
            }
            for i in 0..spoken.len() {
                if let Some(consumed) = match_tokens_phonetic_at(&spoken, i, &target) {
                    return Some(spoken[i + consumed..].join(" "));
                }
            }
        }
    }
    None
}
