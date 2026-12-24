//! Message text sanitization, emote/emoji handling, Zalgo/ASCII art filtering,
//! URL replacement, spam collapse, and blocklist masking.
//!
//! Ported from Go `pkg/chat/filter.go`.

use std::collections::{HashMap, HashSet};

use once_cell::sync::Lazy;
use regex::Regex;

use crate::event::EmoteSpan;
use crate::naturalize::{split_camel_and_digits, strip_trailing_discriminator};
use crate::unicode_cat::{is_cf, is_mc, is_me, is_mn, is_unicode_punct, is_unicode_symbol};

/// Default maximum message length in Unicode scalar values (runes).
pub const DEFAULT_MAX_RUNES: usize = 300;

static URL_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"(?i)\b(?:https?://|www\.)\S+").expect("url_regex"));

static MIXED_PUNCT_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"[!?]{2,}").expect("mixed_punct_regex"));

static TWITCH_EMOTE_PREFIX_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"^[a-z][a-z0-9]{1,9}([A-Z].*)$").expect("twitch_emote_prefix_regex"));

const TWITCH_EMOTE_MODIFIERS: &[&str] = &["_HF", "_BW", "_SQ", "_TK", "_SG"];

static TWITCH_CAMEL_CASE_GLOBAL_EMOTES: Lazy<HashSet<&'static str>> = Lazy::new(|| {
    [
        "bcWarrior",
        "bleedPurple",
        "cmonBruh",
        "copyThis",
        "corgiDerp",
        "deIlluminati",
        "duDudu",
        "futureMan",
        "imGlitch",
        "mcaT",
        "morfTime",
        "pastaThat",
        "redCoat",
        "riPepperonis",
        "twitchRaid",
    ]
    .into_iter()
    .collect()
});

static EMOJI_REGEX: Lazy<Regex> = Lazy::new(|| {
    Regex::new(concat!(
        r"(?:[\u{1F1E6}-\u{1F1FF}]{2}",
        r"|[\u{1F300}-\u{1F5FF}\u{1F600}-\u{1F64F}\u{1F680}-\u{1F6FF}\u{1F900}-\u{1F9FF}\u{1FA70}-\u{1FAFF}\u{2600}-\u{26FF}\u{2700}-\u{27BF}\u{2300}-\u{23FF}\u{2B50}\u{2B55}\u{1F170}-\u{1F251}]",
        r"(?:\u{FE0F}|\u{FE0E}|[\u{1F3FB}-\u{1F3FF}]|(?:\u{200D}[\u{1F300}-\u{1F5FF}\u{1F600}-\u{1F64F}\u{1F680}-\u{1F6FF}\u{1F900}-\u{1F9FF}\u{1FA70}-\u{1FAFF}\u{2600}-\u{26FF}\u{2700}-\u{27BF}\u{2300}-\u{23FF}\u{2B50}\u{2B55}\u{1F170}-\u{1F251}](?:\u{FE0F}|\u{FE0E}|[\u{1F3FB}-\u{1F3FF}])?))*",
        r"|[\u{0023}\u{002A}\u{0030}-\u{0039}]\u{FE0F}?\u{20E3})",
    ))
    .expect("emoji_regex")
});

/// Fine-grained configuration for text sanitization and anti-spam handling.
#[derive(Debug, Clone, Default)]
pub struct SanitizeOptions {
    pub platform: String,
    pub emote_spans: Vec<EmoteSpan>,
    pub speak_emotes: bool,
    pub deduplicate_emotes: bool,
    pub strip_emote_prefixes: bool,
    pub max_duplicate_words: i32,
    pub blocked_words: Vec<String>,
    pub strip_zalgo: bool,
    pub strip_ascii_art: bool,
}

/// Processes incoming message text to remove gibberish, collapse spam, and enforce safety rules.
#[derive(Debug, Clone)]
pub struct Sanitizer {
    max_runes: usize,
}

impl Default for Sanitizer {
    fn default() -> Self {
        Self::new(DEFAULT_MAX_RUNES)
    }
}

impl Sanitizer {
    /// Creates a new `Sanitizer` with the specified max rune limit (defaults to 300 if `0`).
    pub fn new(max_runes: usize) -> Self {
        Self {
            max_runes: if max_runes == 0 {
                DEFAULT_MAX_RUNES
            } else {
                max_runes
            },
        }
    }

    /// Applies emote handling, duplicate word collapsing, spam protection, and safety filtering.
    pub fn sanitize_with_options(&self, text: &str, opts: &SanitizeOptions) -> String {
        let mut cleaned = text.to_string();

        // 1. Emote & Emoji handling
        if !opts.speak_emotes {
            if !opts.emote_spans.is_empty() {
                cleaned = strip_emote_spans(&cleaned, &opts.emote_spans);
            }
            cleaned = strip_emojis(&cleaned);
        } else if opts.strip_emote_prefixes
            && opts.platform.trim().eq_ignore_ascii_case("twitch")
            && !opts.emote_spans.is_empty()
        {
            cleaned =
                rewrite_twitch_emote_spans(&cleaned, &opts.emote_spans, opts.deduplicate_emotes);
            if opts.deduplicate_emotes {
                cleaned = deduplicate_emotes_and_emojis_per_sentence(&cleaned, None);
            }
        } else if opts.deduplicate_emotes {
            let known_emotes = if !opts.emote_spans.is_empty() {
                let mut set = HashSet::with_capacity(opts.emote_spans.len());
                let chars: Vec<char> = text.chars().collect();
                let total = chars.len();
                for span in &opts.emote_spans {
                    if !span.name.is_empty() {
                        set.insert(span.name.to_lowercase());
                    } else if span.end <= total && span.start < span.end {
                        let slice: String = chars[span.start..span.end].iter().collect();
                        set.insert(slice.to_lowercase());
                    }
                }
                Some(set)
            } else {
                None
            };
            cleaned = deduplicate_emotes_and_emojis_per_sentence(&cleaned, known_emotes.as_ref());
        }

        // 1b. Zalgo combining mark stack stripping
        if opts.strip_zalgo {
            cleaned = strip_zalgo_marks(&cleaned);
        }

        // 1c. Braille, box-drawing, block-element, and ASCII symbol art stripping
        if opts.strip_ascii_art {
            cleaned = strip_ascii_art(&cleaned);
        }

        // 2. URL replacement
        cleaned = URL_REGEX.replace_all(&cleaned, "link").into_owned();

        // 3. Consecutive duplicate word collapse
        if opts.max_duplicate_words > 0 {
            cleaned = collapse_duplicate_words(&cleaned, opts.max_duplicate_words as usize);
        }

        // 4. Repeated punctuation and character spam collapse
        cleaned = collapse_repeated_runes(&cleaned);
        cleaned = MIXED_PUNCT_REGEX.replace_all(&cleaned, "?!").into_owned();

        // 5. Word blocklist masking
        if !opts.blocked_words.is_empty() {
            cleaned = mask_blocked_words(&cleaned, &opts.blocked_words);
        }

        // 6. Whitespace cleanup
        cleaned = cleaned.split_whitespace().collect::<Vec<_>>().join(" ");

        // 7. Max length truncation
        if cleaned.chars().count() > self.max_runes {
            let mut truncated: String = cleaned.chars().take(self.max_runes).collect();
            truncated.push('…');
            cleaned = truncated;
        }

        cleaned
    }

    /// Applies emote handling, URL replacement, spam collapsing, word blocklist, and length
    /// clamping with default anti-spam rules.
    pub fn sanitize(
        &self,
        text: &str,
        emote_spans: &[EmoteSpan],
        speak_emotes: bool,
        blocked_words: &[String],
    ) -> String {
        self.sanitize_with_options(
            text,
            &SanitizeOptions {
                platform: String::new(),
                emote_spans: emote_spans.to_vec(),
                speak_emotes,
                deduplicate_emotes: true,
                strip_emote_prefixes: false,
                max_duplicate_words: 2,
                blocked_words: blocked_words.to_vec(),
                strip_zalgo: true,
                strip_ascii_art: true,
            },
        )
    }
}

/// Removes emote text by Unicode scalar (rune) offsets in descending order.
pub(crate) fn strip_emote_spans(text: &str, spans: &[EmoteSpan]) -> String {
    let mut chars: Vec<char> = text.chars().collect();
    let mut sorted = spans.to_vec();
    sorted.sort_by_key(|a| std::cmp::Reverse(a.start));

    for span in sorted {
        if span.end > chars.len() || span.start >= span.end {
            continue;
        }
        chars.drain(span.start..span.end);
    }
    chars.into_iter().collect()
}

/// Strips Channel Point modifier suffixes and channel emote prefixes (e.g., `"mrpouEnhance"`
/// -> `"Enhance"`, `"mrpouBigBrain_HF"` -> `"Big Brain"`, `"mrpouHype2025"` -> `"Hype"`)
/// while preserving global Twitch emotes.
pub fn strip_twitch_emote_prefix(name: &str, owner_id: &str) -> String {
    if name.is_empty() {
        return String::new();
    }
    let mut base = name;
    for modifier in TWITCH_EMOTE_MODIFIERS {
        if base.len() > modifier.len() {
            if let Some(stripped) = base.strip_suffix(modifier) {
                base = stripped;
                break;
            }
        }
    }

    let trimmed_owner = owner_id.trim();
    if trimmed_owner == "0" {
        return base.to_string();
    }
    if trimmed_owner.is_empty() && TWITCH_CAMEL_CASE_GLOBAL_EMOTES.contains(base) {
        return base.to_string();
    }

    let Some(caps) = TWITCH_EMOTE_PREFIX_REGEX.captures(base) else {
        return base.to_string();
    };

    let suffix = strip_trailing_discriminator(&caps[1]);
    let words = split_camel_and_digits(&suffix);
    if words.is_empty() {
        return base.to_string();
    }
    words.join(" ")
}

struct EmoteSpanReplacement {
    start: usize,
    end: usize,
    text: String,
    drop_leading_space_before_punct: bool,
}

fn is_trailing_attach_punct(c: char) -> bool {
    matches!(c, '!' | '?' | '.' | ',' | ';' | ':')
}

fn compute_rune_sentence_indices(chars: &[char]) -> Vec<usize> {
    let mut sentence_at = vec![0usize; chars.len()];
    let mut sent_idx = 0usize;
    let mut in_delim = false;
    for (i, &c) in chars.iter().enumerate() {
        sentence_at[i] = sent_idx;
        if matches!(c, '.' | '!' | '?' | ';' | '\n') {
            in_delim = true;
        } else if in_delim && c.is_whitespace() {
            sent_idx += 1;
            in_delim = false;
        } else {
            in_delim = false;
        }
    }
    sentence_at
}

fn rewrite_twitch_emote_spans(text: &str, spans: &[EmoteSpan], dedupe: bool) -> String {
    let mut chars: Vec<char> = text.chars().collect();
    let total = chars.len();
    if total == 0 || spans.is_empty() {
        return text.to_string();
    }

    let mut sorted = spans.to_vec();
    sorted.sort_by(|a, b| a.start.cmp(&b.start).then_with(|| a.end.cmp(&b.end)));

    let sentence_at = compute_rune_sentence_indices(&chars);
    let mut seen_by_sentence: HashMap<usize, HashSet<String>> = HashMap::new();

    let mut reps = Vec::new();
    let mut last_end = 0usize;
    for span in sorted {
        if span.start < last_end || span.end > total || span.start >= span.end {
            continue;
        }
        let raw_token: String = chars[span.start..span.end].iter().collect();
        let spoken = if span.bits <= 0 && !span.id.starts_with("cheermote:") {
            strip_twitch_emote_prefix(&raw_token, &span.owner_id)
        } else {
            raw_token.clone()
        };

        if dedupe {
            let s_idx = sentence_at[span.start];
            let seen = seen_by_sentence.entry(s_idx).or_default();
            let key = spoken.to_lowercase();
            if seen.contains(&key) {
                reps.push(EmoteSpanReplacement {
                    start: span.start,
                    end: span.end,
                    text: String::new(),
                    drop_leading_space_before_punct: true,
                });
                last_end = span.end;
                continue;
            }
            seen.insert(key);
        }

        if spoken != raw_token {
            reps.push(EmoteSpanReplacement {
                start: span.start,
                end: span.end,
                text: spoken,
                drop_leading_space_before_punct: false,
            });
        }
        last_end = span.end;
    }

    for rep in reps.into_iter().rev() {
        let mut start = rep.start;
        let end = rep.end;
        if rep.drop_leading_space_before_punct
            && rep.text.is_empty()
            && start > 0
            && chars[start - 1].is_whitespace()
            && end < chars.len()
            && is_trailing_attach_punct(chars[end])
        {
            start -= 1;
        }
        let rep_chars: Vec<char> = rep.text.chars().collect();
        chars.splice(start..end, rep_chars);
    }

    chars.into_iter().collect()
}

fn mask_blocked_words(text: &str, blocked_words: &[String]) -> String {
    let mut escaped: Vec<String> = blocked_words
        .iter()
        .map(|w| w.trim())
        .filter(|w| !w.is_empty())
        .map(regex::escape)
        .collect();
    if escaped.is_empty() {
        return text.to_string();
    }
    escaped.sort_by_key(|b| std::cmp::Reverse(b.len()));
    let pattern = format!(r"(?i)\b(?:{})\b", escaped.join("|"));
    let Ok(re) = Regex::new(&pattern) else {
        return text.to_string();
    };
    re.replace_all(text, "***").into_owned()
}

fn is_collapsible_punct(c: char) -> bool {
    matches!(c, '?' | '!' | ',' | ':' | ';' | '…' | '—')
}

fn char_to_lower_single(c: char) -> char {
    c.to_lowercase().next().unwrap_or(c)
}

fn collapse_repeated_runes(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let mut last: Option<char> = None;
    let mut last_written: Option<char> = None;
    let mut repeat_count = 0usize;
    let mut dot_count = 0usize;

    let flush_dots = |out: &mut String, dot_count: &mut usize, last_written: &mut Option<char>| {
        if *dot_count == 1 {
            out.push('.');
            *last_written = Some('.');
        } else if *dot_count >= 2 && *last_written != Some('…') {
            out.push('…');
            *last_written = Some('…');
        }
        *dot_count = 0;
    };

    for c in text.chars() {
        if c == '.' {
            dot_count += 1;
            last = None;
            repeat_count = 0;
            continue;
        }
        flush_dots(&mut out, &mut dot_count, &mut last_written);

        if c == '…' && last_written == Some('…') {
            last = Some(c);
            repeat_count += 1;
            continue;
        }

        let is_punct = is_collapsible_punct(c);
        let lower_c = char_to_lower_single(c);

        if last.map(char_to_lower_single) == Some(lower_c) {
            repeat_count += 1;
        } else {
            last = Some(c);
            repeat_count = 1;
        }

        // Japanese laughter spam "wwwww" -> single "w"
        if lower_c == 'w' && repeat_count > 1 {
            continue;
        }
        // Punctuation spam "?????" or "……" -> single
        if is_punct && repeat_count > 1 {
            continue;
        }
        // General character repetition (e.g. "loooooool" -> max 2: "lool")
        if repeat_count > 2 {
            continue;
        }

        out.push(c);
        last_written = Some(c);
    }
    flush_dots(&mut out, &mut dot_count, &mut last_written);

    out
}

fn strip_emojis(text: &str) -> String {
    EMOJI_REGEX.replace_all(text, "").into_owned()
}

fn split_sentences(text: &str) -> Vec<String> {
    let mut sentences = Vec::new();
    let mut current = String::new();
    let mut in_delim = false;

    for c in text.chars() {
        current.push(c);
        if matches!(c, '.' | '!' | '?' | ';' | '\n') {
            in_delim = true;
        } else if in_delim && c.is_whitespace() {
            sentences.push(std::mem::take(&mut current));
            in_delim = false;
        } else {
            in_delim = false;
        }
    }
    if !current.is_empty() {
        sentences.push(current);
    }
    sentences
}

const TRIM_PUNCT_CHARS: &[char] = &[
    ',', '.', '!', '?', ':', ';', '"', '\'', '(', ')', '[', ']', '{', '}', '~', '`', '*', '-', '_',
    '…', '—', '–',
];

fn deduplicate_emotes_and_emojis_per_sentence(
    text: &str,
    known_emotes: Option<&HashSet<String>>,
) -> String {
    let sentences = split_sentences(text);
    let mut processed = Vec::with_capacity(sentences.len());

    for s in sentences {
        let mut seen_in_sentence = HashSet::new();

        // 1. Deduplicate Unicode emojis within this sentence
        let mut s = EMOJI_REGEX
            .replace_all(&s, |caps: &regex::Captures<'_>| {
                let emoji = &caps[0];
                if seen_in_sentence.contains(emoji) {
                    String::new()
                } else {
                    seen_in_sentence.insert(emoji.to_string());
                    emoji.to_string()
                }
            })
            .into_owned();

        // 2. Deduplicate platform emotes within this sentence
        if let Some(known) = known_emotes {
            if !known.is_empty() {
                let mut result_words: Vec<String> = Vec::new();

                for w in s.split_whitespace() {
                    let norm = w
                        .trim_matches(|c| TRIM_PUNCT_CHARS.contains(&c))
                        .to_lowercase();
                    if known.contains(&norm) {
                        if seen_in_sentence.contains(&norm) {
                            let trailing = get_sentence_punctuation(w);
                            if !trailing.is_empty() {
                                if let Some(prev) = result_words.last_mut() {
                                    if !prev.ends_with(trailing) {
                                        let trimmed = prev.trim_end_matches([',', ';', ':']);
                                        *prev = format!("{trimmed}{trailing}");
                                    }
                                }
                            }
                            continue;
                        }
                        seen_in_sentence.insert(norm);
                    }
                    result_words.push(w.to_string());
                }
                s = result_words.join(" ");
            }
        }

        processed.push(s);
    }

    processed.join(" ")
}

fn collapse_duplicate_words(text: &str, max_consecutive: usize) -> String {
    if max_consecutive == 0 {
        return text.to_string();
    }
    let words: Vec<&str> = text.split_whitespace().collect();
    if words.len() <= max_consecutive {
        return text.to_string();
    }

    let mut result: Vec<String> = Vec::with_capacity(words.len());
    let mut last_norm = String::new();
    let mut repeat_count = 0usize;

    for w in words {
        let norm = w
            .trim_matches(|c| TRIM_PUNCT_CHARS.contains(&c))
            .to_lowercase();
        if norm.is_empty() {
            result.push(w.to_string());
            last_norm.clear();
            repeat_count = 0;
            continue;
        }

        if norm == last_norm {
            repeat_count += 1;
            if repeat_count > max_consecutive {
                let trailing = get_sentence_punctuation(w);
                if !trailing.is_empty() {
                    if let Some(prev) = result.last_mut() {
                        if !prev.ends_with(trailing) {
                            let trimmed = prev.trim_end_matches([',', ';', ':']);
                            *prev = format!("{trimmed}{trailing}");
                        }
                    }
                }
                continue;
            }
        } else {
            last_norm = norm;
            repeat_count = 1;
        }
        result.push(w.to_string());
    }

    result.join(" ")
}

fn get_sentence_punctuation(w: &str) -> &str {
    for (idx, c) in w.char_indices().rev() {
        if matches!(c, '!' | '?' | '.') {
            return &w[idx..];
        }
        if !is_unicode_punct(c) && !c.is_whitespace() {
            break;
        }
    }
    ""
}

fn is_emoji_variation_or_keycap(c: char) -> bool {
    matches!(c, '\u{FE0E}' | '\u{FE0F}' | '\u{20E3}')
}

fn strip_zalgo_marks(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let mut has_base = false;
    let mut combining_count = 0usize;

    for c in text.chars() {
        if !is_emoji_variation_or_keycap(c) && (is_mn(c) || is_me(c)) {
            if !has_base {
                continue;
            }
            combining_count += 1;
            if combining_count > 2 {
                continue;
            }
            out.push(c);
            continue;
        }

        if c.is_whitespace() {
            has_base = false;
            combining_count = 0;
        } else {
            has_base = true;
            combining_count = 0;
        }
        out.push(c);
    }

    out
}

fn is_unicode_art_rune(c: char) -> bool {
    let cp = c as u32;
    (0x2800..=0x28FF).contains(&cp) || (0x2500..=0x25FF).contains(&cp)
}

fn strip_ascii_art(text: &str) -> String {
    let cleaned: String = text.chars().filter(|&c| !is_unicode_art_rune(c)).collect();

    let without_emojis = strip_emojis(&cleaned);
    let mut non_space = 0usize;
    let mut symbol_or_punct = 0usize;
    for c in without_emojis.chars() {
        if c.is_whitespace() {
            continue;
        }
        non_space += 1;
        if !c.is_alphabetic() && !c.is_numeric() && !is_mn(c) && !is_mc(c) {
            symbol_or_punct += 1;
        }
    }

    if non_space >= 12 && (symbol_or_punct as f64) / (non_space as f64) > 0.75 {
        return String::new();
    }
    cleaned
}

/// Reports whether `s` contains at least one visible printable character, rejecting
/// whitespace, control characters, combining/format characters, and invisible blank fillers.
pub fn has_visible_text(s: &str) -> bool {
    for c in s.chars() {
        if c.is_whitespace() || c.is_control() {
            continue;
        }
        if is_cf(c) || is_mn(c) || is_me(c) || is_mc(c) {
            continue;
        }
        if matches!(
            c as u32,
            0x00AD | 0x115F | 0x1160 | 0x17B4 | 0x17B5 | 0x180E | 0x2800 | 0x3164 | 0xFFA0
        ) {
            continue;
        }
        if c.is_alphabetic() || c.is_numeric() || is_unicode_punct(c) || is_unicode_symbol(c) {
            return true;
        }
    }
    false
}
