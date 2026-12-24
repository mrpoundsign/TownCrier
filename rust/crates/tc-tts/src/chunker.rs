//! Sentence splitting, pause segmentation/normalization, and audio seam trimming/joining.
//!
//! Ported from Go `pkg/tts/chunker.go`.

use once_cell::sync::Lazy;
use regex::Regex;

/// Default maximum number of words per prosodic clause passed to a single ONNX forward pass.
pub const DEFAULT_MAX_CLAUSE_WORDS: i32 = 12;

/// Target silence gap at 1.0x speed for pause punctuation (em-dashes, ellipses, `--`, ` – `).
pub const DEFAULT_PAUSE_PUNCTUATION_MS: usize = 220;

pub const MIN_PAUSE_PUNCTUATION_MS: usize = 80;
pub const MAX_PAUSE_PUNCTUATION_MS: usize = 400;
pub const PAUSE_EDGE_KEEP_MS: usize = 20;
pub const PAUSE_EDGE_FADE_MS: usize = 5;
pub const EMPTY_PAUSE_FALLBACK_MS: usize = 120;

const CLOSING_QUOTE_BRACKET_CHARS: &[char] = &['"', '”', '’', '\'', ')', '}', ']', '»'];

const COMMON_ABBREVIATIONS: &[&str] = &[
    "mr.", "mrs.", "ms.", "dr.", "st.", "prof.", "vs.", "etc.", "e.g.", "i.e.",
];

static PAUSE_DELIMITER_RE: Lazy<Regex> = Lazy::new(|| {
    Regex::new(r"(?:\s*(?:—+|…+|-{2,}|\.{2,})\s*|\s+–+\s+)+").expect("valid pause delimiter regex")
});

static STRAY_DOT_RE: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"(\S)\s+\.(\s|$)").expect("valid stray dot regex"));

static LEADING_STRAY_DOT_RE: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"^\s*\.(\s+|$)").expect("valid leading stray dot regex"));

/// Divides input text into complete sentences on hard punctuation (`.`, `!`, `?`, `;`, `:`)
/// without splitting any sentence mid-clause.
pub fn split_into_sentences(text: &str) -> Vec<String> {
    let words: Vec<&str> = text.split_whitespace().collect();
    if words.is_empty() {
        return Vec::new();
    }

    let mut sentences = Vec::new();
    let mut cur = Vec::new();
    for w in words {
        cur.push(w);
        if ends_with_hard_punct(w) {
            sentences.push(cur.join(" "));
            cur.clear();
        }
    }
    if !cur.is_empty() {
        sentences.push(cur.join(" "));
    }
    sentences
}

fn ends_with_hard_punct(w: &str) -> bool {
    if w.is_empty() {
        return false;
    }
    let clean = w.trim_end_matches(['"', '\'', ')', ']', '}', '»', '”']);
    if clean.is_empty() {
        return false;
    }
    if COMMON_ABBREVIATIONS.contains(&clean.to_ascii_lowercase().as_str()) {
        return false;
    }
    if clean.ends_with("..") {
        return false;
    }
    matches!(clean.chars().last(), Some('.' | '!' | '?' | ';' | ':'))
}

/// Reports whether `s` contains at least one non-whitespace, non-punctuation character.
pub fn has_speakable_content(s: &str) -> bool {
    s.chars()
        .any(|c| !c.is_whitespace() && !is_go_unicode_punct(c))
}

fn is_go_unicode_punct(c: char) -> bool {
    if c.is_ascii_punctuation() {
        return true;
    }
    matches!(
        c,
        '—' | '–' | '…' | '“' | '”' | '‘' | '’' | '«' | '»' | '·' | '•' | '¡' | '¿'
            | '\u{2000}'..='\u{206F}'
            | '\u{3000}'..='\u{303F}'
    )
}

fn strip_leading_orphan_closing_punct(s: &str) -> String {
    let trimmed = s.trim();
    let mut byte_idx = 0usize;
    for ch in trimmed.chars() {
        if !CLOSING_QUOTE_BRACKET_CHARS.contains(&ch) {
            break;
        }
        byte_idx += ch.len_utf8();
    }
    if byte_idx == 0 {
        return trimmed.to_string();
    }
    if byte_idx == trimmed.len() {
        return String::new();
    }
    let rest = &trimmed[byte_idx..];
    if let Some(next) = rest.chars().next() {
        if next.is_whitespace() || matches!(next, ',' | ';' | ':' | '.' | '!' | '?') {
            return rest.trim().to_string();
        }
    }
    trimmed.to_string()
}

/// Removes space-flanked isolated dots (e.g. `"Wait . what"` -> `"Wait. what"`,
/// `". what"` -> `"what"`) that espeak-ng would speak as `"dot"`, while preserving
/// `".net"` and `"3.14"`.
pub fn clean_espeak_stray_dots(s: &str) -> String {
    let mut cur = s.to_string();
    loop {
        let next = STRAY_DOT_RE.replace_all(&cur, "$1.$2").into_owned();
        if next == cur {
            break;
        }
        cur = next;
    }
    loop {
        let next = LEADING_STRAY_DOT_RE.replace_all(&cur, "").into_owned();
        if next == cur {
            break;
        }
        cur = next;
    }
    cur.trim().to_string()
}

/// Splits a sentence on mid-sentence pause delimiters (em-dash, ellipsis, `--`, `..`, `...`,
/// and spaced en-dash) for espeak-ng model families while skipping pure-punctuation fragments.
pub fn split_pause_segments(clause: &str) -> Vec<String> {
    let trimmed = clause.trim();
    if trimmed.is_empty() {
        return Vec::new();
    }
    if !PAUSE_DELIMITER_RE.is_match(trimmed) {
        return vec![trimmed.to_string()];
    }

    let mut segments = Vec::new();
    for (i, part) in PAUSE_DELIMITER_RE.split(trimmed).enumerate() {
        let mut p = part.trim().to_string();
        if i > 0 {
            p = strip_leading_orphan_closing_punct(&p);
        }
        if has_speakable_content(&p) {
            segments.push(p);
        }
    }
    segments
}

/// Ensures a non-final pause segment ends with continuation punctuation so espeak-ng
/// does not use terminal falling intonation before a mid-sentence pause.
pub fn ensure_continuation_comma(seg: &str) -> String {
    let trimmed = seg.trim();
    if trimmed.is_empty() {
        return seg.to_string();
    }
    let core = trimmed.trim_end_matches(CLOSING_QUOTE_BRACKET_CHARS);
    if core.is_empty() {
        return trimmed.to_string();
    }
    let suffix = &trimmed[core.len()..];
    match core.chars().last() {
        Some(',' | ';' | ':' | '.' | '!' | '?') => trimmed.to_string(),
        _ => format!("{core},{suffix}"),
    }
}

fn extract_leading_closing_punct(s: &str) -> Option<(&str, &str)> {
    let mut byte_idx = 0usize;
    for ch in s.chars() {
        if !CLOSING_QUOTE_BRACKET_CHARS.contains(&ch) {
            break;
        }
        byte_idx += ch.len_utf8();
    }
    if byte_idx == 0 {
        return None;
    }
    if byte_idx == s.len() {
        return Some((s, ""));
    }
    let rest = &s[byte_idx..];
    if rest.chars().next().is_some_and(char::is_whitespace) {
        return Some((&s[..byte_idx], rest.trim()));
    }
    None
}

/// Rewrites mid-sentence pause punctuation (`—`, `…`, `--`, `...`, spaced ` – `) into
/// Supertonic's native `"... "` pause cue in a single synthesis pass, and suppresses
/// pure-punctuation utterances that would trigger Supertonic filler noise.
pub fn normalize_supertonic_pause_punctuation(clause: &str) -> String {
    let trimmed = clause.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    if !PAUSE_DELIMITER_RE.is_match(trimmed) {
        return trimmed.to_string();
    }

    let mut raw_parts = Vec::new();
    let mut last_idx = 0usize;
    for m in PAUSE_DELIMITER_RE.find_iter(trimmed) {
        raw_parts.push(&trimmed[last_idx..m.start()]);
        last_idx = m.end();
    }
    raw_parts.push(&trimmed[last_idx..]);

    let speakable_idx: Vec<usize> = raw_parts
        .iter()
        .enumerate()
        .filter_map(|(i, p)| has_speakable_content(p).then_some(i))
        .collect();
    if speakable_idx.is_empty() {
        return String::new();
    }

    let mut out = String::with_capacity(trimmed.len() + 8);
    for (pos, &part_idx) in speakable_idx.iter().enumerate() {
        let part = raw_parts[part_idx].trim();
        if pos == 0 {
            out.push_str(part);
            continue;
        }

        while out.ends_with(|c: char| c.is_whitespace()) {
            out.pop();
        }
        while out.ends_with([',', ';', ':']) {
            out.pop();
        }

        if let Some((quote, rest)) = extract_leading_closing_punct(part) {
            out.push_str("...");
            out.push_str(quote);
            if !rest.is_empty() {
                out.push(' ');
                out.push_str(rest);
            }
        } else {
            out.push_str("... ");
            out.push_str(part);
        }
    }

    let last_speak = *speakable_idx.last().unwrap();
    if last_speak < raw_parts.len() - 1 {
        let trail = raw_parts[last_speak + 1..].join("");
        let trail = trail.trim();
        while out.ends_with(|c: char| c.is_whitespace()) {
            out.pop();
        }
        while out.ends_with([',', ';', ':']) {
            out.pop();
        }
        out.push_str("...");
        if !trail.is_empty() {
            out.push_str(trail);
        }
    }

    out.split_whitespace().collect::<Vec<_>>().join(" ")
}

/// Computes the target pause gap in milliseconds scaled inversely with `speed`
/// and clamped to `[MIN_PAUSE_PUNCTUATION_MS, MAX_PAUSE_PUNCTUATION_MS]`.
pub fn pause_gap_duration_ms(base_ms: usize, speed: f32) -> usize {
    let base = if base_ms == 0 {
        DEFAULT_PAUSE_PUNCTUATION_MS
    } else {
        base_ms
    };
    let spd = if speed <= 0.0 { 1.0 } else { speed };
    let ms = ((base as f64) / (spd as f64)).round() as isize;
    ms.clamp(
        MIN_PAUSE_PUNCTUATION_MS as isize,
        MAX_PAUSE_PUNCTUATION_MS as isize,
    ) as usize
}

fn signal_peak(samples: &[f32]) -> f64 {
    samples
        .iter()
        .fold(0.0f64, |acc, &s| acc.max((s as f64).abs()))
}

fn window_rms(samples: &[f32]) -> f64 {
    if samples.is_empty() {
        return 0.0;
    }
    let sum: f64 = samples.iter().map(|&s| (s as f64) * (s as f64)).sum();
    (sum / samples.len() as f64).sqrt()
}

/// Trims excess trailing silence from `samples` while keeping `keep_ms` milliseconds
/// of natural tail and applying a short linear fade-out to avoid seam clicks.
pub fn trim_trailing_silence(
    samples: &[f32],
    sample_rate: usize,
    keep_ms: usize,
) -> (Vec<f32>, usize) {
    if samples.is_empty() || sample_rate == 0 {
        return (samples.to_vec(), 0);
    }
    let peak = signal_peak(samples);
    if peak <= 0.002 {
        return (samples.to_vec(), samples.len());
    }
    let thresh = (peak * 0.015).max(0.002);
    let win = (sample_rate * 5 / 1000).max(1);

    let mut active_end = 0usize;
    let mut end = samples.len();
    while end > 0 {
        let start = end.saturating_sub(win);
        if window_rms(&samples[start..end]) > thresh {
            active_end = end;
            break;
        }
        end = start;
    }
    if active_end == 0 {
        return (samples.to_vec(), samples.len());
    }

    let trailing = samples.len() - active_end;
    let keep_samples = sample_rate * keep_ms / 1000;
    if trailing <= keep_samples {
        return (samples.to_vec(), trailing);
    }

    let cut = active_end + keep_samples;
    let mut out = samples[..cut].to_vec();
    let fade_samples = (sample_rate * PAUSE_EDGE_FADE_MS / 1000).min(out.len());
    let len = out.len();
    for i in 0..fade_samples {
        let gain = (fade_samples - 1 - i) as f32 / fade_samples.max(1) as f32;
        out[len - fade_samples + i] *= gain;
    }
    (out, keep_samples)
}

/// Trims excess leading silence from `samples` while keeping `keep_ms` milliseconds
/// of natural lead-in and applying a short linear fade-in to avoid seam clicks.
pub fn trim_leading_silence(
    samples: &[f32],
    sample_rate: usize,
    keep_ms: usize,
) -> (Vec<f32>, usize) {
    if samples.is_empty() || sample_rate == 0 {
        return (samples.to_vec(), 0);
    }
    let peak = signal_peak(samples);
    if peak <= 0.002 {
        return (samples.to_vec(), samples.len());
    }
    let thresh = (peak * 0.015).max(0.002);
    let win = (sample_rate * 5 / 1000).max(1);

    let mut active_start = samples.len();
    let mut start = 0usize;
    while start < samples.len() {
        let end = (start + win).min(samples.len());
        if window_rms(&samples[start..end]) > thresh {
            active_start = start;
            break;
        }
        start += win;
    }
    if active_start >= samples.len() {
        return (samples.to_vec(), samples.len());
    }

    let keep_samples = sample_rate * keep_ms / 1000;
    if active_start <= keep_samples {
        return (samples.to_vec(), active_start);
    }

    let cut = active_start - keep_samples;
    let mut out = samples[cut..].to_vec();
    let fade_samples = (sample_rate * PAUSE_EDGE_FADE_MS / 1000).min(out.len());
    for (i, sample) in out.iter_mut().take(fade_samples).enumerate() {
        let gain = i as f32 / fade_samples.max(1) as f32;
        *sample *= gain;
    }
    (out, keep_samples)
}

/// Concatenates synthesized sub-clause segments with seam-trimmed edges
/// and calibrated silence padding matching [`pause_gap_duration_ms`].
pub fn join_pause_segments(
    segments: &[Vec<f32>],
    sample_rate: usize,
    base_pause_ms: usize,
    speed: f32,
) -> Vec<f32> {
    if segments.is_empty() {
        return Vec::new();
    }
    if segments.len() == 1 {
        return segments[0].clone();
    }
    let sr = if sample_rate == 0 { 24000 } else { sample_rate };
    let target_gap_samples = sr * pause_gap_duration_ms(base_pause_ms, speed) / 1000;

    let mut trimmed = Vec::with_capacity(segments.len());
    for (k, seg) in segments.iter().enumerate() {
        let mut cur = seg.clone();
        let mut kept_lead = 0usize;
        let mut kept_trail = 0usize;
        if k > 0 {
            let (t, kl) = trim_leading_silence(&cur, sr, PAUSE_EDGE_KEEP_MS);
            cur = t;
            kept_lead = kl;
        }
        if k < segments.len() - 1 {
            let (t, kt) = trim_trailing_silence(&cur, sr, PAUSE_EDGE_KEEP_MS);
            cur = t;
            kept_trail = kt;
        }
        trimmed.push((cur, kept_lead, kept_trail));
    }

    let mut total_len = 0usize;
    let mut pads = vec![0usize; trimmed.len()];
    for k in 0..trimmed.len() {
        if k > 0 {
            let prev_trail = trimmed[k - 1].2;
            let cur_lead = trimmed[k].1;
            let pad = target_gap_samples.saturating_sub(prev_trail + cur_lead);
            pads[k] = pad;
            total_len += pad;
        }
        total_len += trimmed[k].0.len();
    }

    let mut out = Vec::with_capacity(total_len);
    for (k, (samples, _, _)) in trimmed.into_iter().enumerate() {
        if pads[k] > 0 {
            out.resize(out.len() + pads[k], 0.0);
        }
        out.extend_from_slice(&samples);
    }
    out
}
