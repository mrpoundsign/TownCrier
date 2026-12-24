//! Whisper hallucination/noise filtering, non-speech annotation stripping,
//! repetition loop detection, and spoken language resolution (using `lingua`).
//!
//! Ported from Go `pkg/stt/filter.go`.

use std::collections::HashMap;

use lingua::{Language, LanguageDetector, LanguageDetectorBuilder};
use once_cell::sync::Lazy;

use crate::engine::{normalize_spoken_lang, normalize_spoken_language_list};

const EXACT_HALLUCINATIONS: &[&str] = &[
    "thank you",
    "thank you very much",
    "thank you for watching",
    "thanks for watching",
    "thank you so much for watching",
    "thank you very much for watching",
    "please subscribe",
    "like and subscribe",
    "dont forget to subscribe",
    "bye",
    "bye bye",
    "you",
    "the",
    "amaraorg",
    "salamat sa panonood",
    "maraming salamat sa panonood",
    "ご視聴ありがとうございました",
    "ご視聴ありがとうございます",
    "チャンネル登録お願いします",
    "チャンネル登録よろしくお願いします",
    "おやすみなさい",
    "字幕",
    "gracias por ver",
    "gracias por ver el video",
    "merci davoir regarde",
    "untertitel im auftrag des zdf",
];

const PREFIX_HALLUCINATIONS: &[&str] = &[
    "subtitles by ",
    "captions by ",
    "transcribed by ",
    "translated by ",
    "amara.org",
    "www.",
    "http://",
    "https://",
];

const TAGALOG_HINT_WORDS: &[&str] = &[
    "ako",
    "ikaw",
    "ka",
    "siya",
    "kami",
    "tayo",
    "kayo",
    "sila",
    "ko",
    "mo",
    "niya",
    "namin",
    "natin",
    "ninyo",
    "nila",
    "ito",
    "iyan",
    "iyon",
    "dito",
    "diyan",
    "doon",
    "mga",
    "ang",
    "ng",
    "nang",
    "sa",
    "kay",
    "kina",
    "po",
    "opo",
    "ho",
    "oho",
    "ba",
    "pa",
    "na",
    "lang",
    "lamang",
    "muna",
    "kasi",
    "naman",
    "talaga",
    "rin",
    "din",
    "daw",
    "raw",
    "pala",
    "nga",
    "yung",
    "ung",
    "hindi",
    "oo",
    "wala",
    "walang",
    "meron",
    "mayroon",
    "pero",
    "kaya",
    "kapag",
    "kung",
    "dahil",
    "para",
    "kamusta",
    "kumusta",
    "magandang",
    "salamat",
    "mabuhay",
    "umaga",
    "hapon",
    "gabi",
    "ngayon",
    "bukas",
    "kahapon",
    "kuya",
    "ate",
    "kaibigan",
    "lahat",
    "inyong",
    "atin",
    "masaya",
    "mahal",
    "laro",
    "tara",
    "sandali",
    "teka",
];

const STRONG_TAGALOG_WORDS: &[&str] = &[
    "kamusta",
    "kumusta",
    "salamat",
    "magandang",
    "mabuhay",
    "opo",
    "naman",
    "talaga",
    "muna",
    "kasi",
    "mga",
    "walang",
    "hindi",
];

const ANNOTATION_KEYWORDS: &[&str] = &[
    "music",
    "applause",
    "laughter",
    "laughing",
    "sigh",
    "sighs",
    "cough",
    "coughing",
    "clears throat",
    "blank_audio",
    "silence",
    "noise",
    "inaudible",
    "speaking ",
    "foreign",
    "singing",
    "upbeat",
    "cheering",
    "groans",
    "gasps",
    "static",
    "buzzing",
];

static STT_LINGUA_DETECTOR: Lazy<LanguageDetector> = Lazy::new(|| {
    let languages = vec![
        Language::English,
        Language::Tagalog,
        Language::Japanese,
        Language::Spanish,
        Language::French,
        Language::German,
        Language::Italian,
        Language::Portuguese,
        Language::Korean,
        Language::Chinese,
        Language::Russian,
        Language::Hindi,
        Language::Indonesian,
        Language::Vietnamese,
        Language::Thai,
        Language::Arabic,
        Language::Dutch,
        Language::Polish,
        Language::Turkish,
        Language::Ukrainian,
    ];
    LanguageDetectorBuilder::from_languages(&languages).build()
});

fn find_closing_char(chars: &[char], start: usize, target: char) -> Option<usize> {
    (start..chars.len()).find(|&i| chars[i] == target)
}

fn find_closing_music_note(chars: &[char], start: usize) -> Option<usize> {
    (start..chars.len()).find(|&i| chars[i] == '♪' || chars[i] == '♫')
}

fn is_annotation_tag(inner: &str) -> bool {
    if inner.is_empty() {
        return true;
    }
    ANNOTATION_KEYWORDS.iter().any(|kw| inner.contains(kw))
}

/// Removes Whisper non-speech bracketed/parenthesized/musical annotations such as
/// `"[BLANK_AUDIO]"`, `"[Music]"`, `"(laughing)"`, `"*sigh*"`, and `"♪ ... ♪"`.
pub fn strip_audio_annotations(s: &str) -> String {
    let chars: Vec<char> = s.chars().collect();
    let n = chars.len();
    let mut out = String::with_capacity(s.len());
    let mut i = 0;

    while i < n {
        let ch = chars[i];
        if ch == '[' {
            if let Some(end) = find_closing_char(&chars, i + 1, ']') {
                i = end + 1;
                out.push(' ');
                continue;
            }
        }
        if ch == '(' {
            if let Some(end) = find_closing_char(&chars, i + 1, ')') {
                let inner: String = chars[i + 1..end].iter().collect();
                if is_annotation_tag(&inner.trim().to_lowercase()) {
                    i = end + 1;
                    out.push(' ');
                    continue;
                }
            }
        }
        if ch == '*' {
            if let Some(end) = find_closing_char(&chars, i + 1, '*') {
                if end > i + 1 && end - i <= 24 {
                    i = end + 1;
                    out.push(' ');
                    continue;
                }
            }
        }
        if ch == '♪' || ch == '♫' {
            i += 1;
            while i < n && (chars[i] == '♪' || chars[i] == '♫' || chars[i].is_whitespace()) {
                i += 1;
            }
            if let Some(end) = find_closing_music_note(&chars, i) {
                i = end + 1;
            }
            out.push(' ');
            continue;
        }
        out.push(ch);
        i += 1;
    }

    out.split_whitespace().collect::<Vec<_>>().join(" ")
}

fn normalize_for_hallucination_check(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut last_space = true;
    for ch in s.to_lowercase().chars() {
        if ch.is_alphanumeric() {
            out.push(ch);
            last_space = false;
        } else if ch.is_whitespace() && !last_space {
            out.push(' ');
            last_space = true;
        }
    }
    out.trim().to_string()
}

/// Detects Whisper decoder repetition loops (e.g. `"po po po po po"` or
/// `"thank you thank you thank you thank you"`).
pub fn is_degenerate_repetition(norm: &str) -> bool {
    let words: Vec<&str> = norm.split_whitespace().collect();
    if words.len() < 5 {
        return false;
    }

    // 1. 5+ identical consecutive single words
    let mut consec = 1usize;
    for i in 1..words.len() {
        if words[i] == words[i - 1] {
            consec += 1;
            if consec >= 5 {
                return true;
            }
        } else {
            consec = 1;
        }
    }

    // 2. Dominant single word accounting for >= 80% of 6+ word output
    if words.len() >= 6 {
        let mut counts: HashMap<&str, usize> = HashMap::with_capacity(words.len());
        for &w in &words {
            let entry = counts.entry(w).or_insert(0);
            *entry += 1;
            if *entry * 5 >= words.len() * 4 {
                return true;
            }
        }
    }

    // 3. 4+ consecutive repeated 2-word or 3-word phrases
    for span in 2..=3 {
        if words.len() < span * 4 {
            continue;
        }
        let mut repeats = 1usize;
        let mut i = span;
        while i + span <= words.len() {
            if words[i..i + span] == words[i - span..i] {
                repeats += 1;
                if repeats >= 4 {
                    return true;
                }
            } else {
                repeats = 1;
            }
            i += span;
        }
    }

    false
}

/// Strips non-speech Whisper annotations and rejects empty, punctuation-only,
/// repetition-looped, or known silence-hallucinated transcriptions.
pub fn clean_transcript(raw: &str) -> Option<String> {
    let cleaned = strip_audio_annotations(raw);
    if cleaned.is_empty() {
        return None;
    }

    if !cleaned.chars().any(char::is_alphanumeric) {
        return None;
    }

    let lower = cleaned.to_lowercase();
    for &prefix in PREFIX_HALLUCINATIONS {
        if lower.starts_with(prefix) || lower.contains("amara.org") {
            return None;
        }
    }

    let norm = normalize_for_hallucination_check(&cleaned);
    if norm.is_empty() {
        return None;
    }
    if EXACT_HALLUCINATIONS.contains(&norm.as_str()) {
        return None;
    }
    if is_degenerate_repetition(&norm) {
        return None;
    }

    Some(cleaned)
}

fn has_tagalog_lexical_signal(text: &str) -> bool {
    let mut hits = 0usize;
    for raw_word in text
        .to_lowercase()
        .split(|c: char| !c.is_alphabetic() && c != '-')
    {
        let clean = raw_word.trim_matches('-');
        if clean.is_empty() {
            continue;
        }
        if TAGALOG_HINT_WORDS.contains(&clean) {
            hits += 1;
            if STRONG_TAGALOG_WORDS.contains(&clean) {
                return true;
            }
        }
        if clean.starts_with("mag-") || clean.starts_with("nag-") || clean.starts_with("pag-") {
            return true;
        }
    }
    hits >= 2
}

fn has_spanish_lexical_signal(text: &str) -> bool {
    let lower = text.to_lowercase();
    if lower.contains(['ñ', '¿', '¡']) {
        return true;
    }
    let mut hits = 0usize;
    for w in lower.split(|c: char| !c.is_alphabetic()) {
        match w {
            "hola" | "buenos" | "buenas" | "gracias" | "cómo" | "estás" | "dónde" | "qué"
            | "español" | "hablando" | "estoy" | "quiero" | "puedo" | "vamos" | "nosotros"
            | "ustedes" | "amigo" | "amigos" => return true,
            "como" | "estas" | "donde" | "esta" | "está" | "muy" | "bien" | "hoy" | "por"
            | "para" | "con" | "una" | "pero" | "todo" | "todos" => hits += 1,
            _ => {}
        }
    }
    hits >= 2
}

fn detect_text_lang_in_allowed(text: &str, allowed: &[String]) -> Option<&'static str> {
    if (allowed.is_empty() || allowed.iter().any(|l| l == "es")) && has_spanish_lexical_signal(text)
    {
        return Some("es");
    }

    let values = STT_LINGUA_DETECTOR.compute_language_confidence_values(text);
    for (lang, confidence) in values {
        if confidence < 0.35 {
            break;
        }
        let iso = normalize_spoken_lang(&lang.iso_code_639_1().to_string());
        if !iso.is_empty() && (allowed.is_empty() || allowed.iter().any(|l| l == iso)) {
            return Some(iso);
        }
    }
    None
}

fn is_hiragana(c: char) -> bool {
    ('\u{3040}'..='\u{309F}').contains(&c)
}

fn is_katakana(c: char) -> bool {
    ('\u{30A0}'..='\u{30FF}').contains(&c) || ('\u{31F0}'..='\u{31FF}').contains(&c)
}

fn is_hangul(c: char) -> bool {
    ('\u{AC00}'..='\u{D7AF}').contains(&c)
        || ('\u{1100}'..='\u{11FF}').contains(&c)
        || ('\u{3130}'..='\u{318F}').contains(&c)
}

fn is_cyrillic(c: char) -> bool {
    ('\u{0400}'..='\u{04FF}').contains(&c) || ('\u{0500}'..='\u{052F}').contains(&c)
}

/// Reconciles Whisper's acoustic language tag with script/lexical signals and constrains
/// the resolved ISO-639-1 code to the user's configured `spoken_langs` when applicable.
pub fn resolve_spoken_lang<S: AsRef<str>>(
    whisper_lang: &str,
    text: &str,
    spoken_langs: &[S],
) -> String {
    let allowed = normalize_spoken_language_list(spoken_langs, &[] as &[&str]);
    let w_lang = normalize_spoken_lang(whisper_lang);

    // 1. Non-Latin script override
    for c in text.chars() {
        if is_hiragana(c) || is_katakana(c) {
            return "ja".to_string();
        }
        if is_hangul(c) {
            return "ko".to_string();
        }
        if is_cyrillic(c) {
            if w_lang == "uk" {
                return "uk".to_string();
            }
            return "ru".to_string();
        }
    }

    // 2. Strong Tagalog lexical evidence when allowed (or unrestricted)
    if (allowed.is_empty() || allowed.iter().any(|l| l == "tl")) && has_tagalog_lexical_signal(text)
    {
        return "tl".to_string();
    }

    // 3. Single configured spoken language lock
    if allowed.len() == 1 {
        return allowed[0].clone();
    }

    // 4. Whisper acoustic language tag if valid and permitted
    if !w_lang.is_empty() && (allowed.is_empty() || allowed.iter().any(|l| l == w_lang)) {
        return w_lang.to_string();
    }

    // 5. Text-level language identification constrained to allowed spoken languages
    if let Some(det) = detect_text_lang_in_allowed(text, &allowed) {
        return det.to_string();
    }

    // 6. Fallback to first allowed spoken language (or "en")
    allowed.first().cloned().unwrap_or_else(|| "en".to_string())
}
