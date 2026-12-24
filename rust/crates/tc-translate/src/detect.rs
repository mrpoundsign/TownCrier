//! Offline language detection (Lingua restricted to TownCrier's 29 languages),
//! universal chat slang elongation matching, emote stripping, and code-switching detection.
//!
//! Ported from Go `pkg/translate/detect.go`.

use std::collections::HashSet;

use lingua::{Language, LanguageDetector, LanguageDetectorBuilder};
use once_cell::sync::Lazy;
use tc_chat::EmoteSpan;

use crate::cache::has_translatable_letters;
use crate::ignore::{encode_rune_runs, match_elongated_runs, IgnoreMatcher, RuneRun};
use crate::translator::{normalize_min_confidence, normalize_target_lang, DEFAULT_MIN_CONFIDENCE};
use crate::unicode_script::{
    is_arabic, is_cyrillic, is_devanagari, is_greek, is_han, is_hangul, is_hebrew, is_hiragana,
    is_katakana, is_latin, is_thai,
};

/// Describes a target language option in the UI and configuration.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct SupportedLanguage {
    pub code: &'static str,
    pub name: &'static str,
}

/// Selectable target languages in display order.
pub const TARGET_LANGUAGES: &[SupportedLanguage] = &[
    SupportedLanguage {
        code: "en",
        name: "English",
    },
    SupportedLanguage {
        code: "es",
        name: "Spanish",
    },
    SupportedLanguage {
        code: "fr",
        name: "French",
    },
    SupportedLanguage {
        code: "de",
        name: "German",
    },
    SupportedLanguage {
        code: "it",
        name: "Italian",
    },
    SupportedLanguage {
        code: "pt",
        name: "Portuguese",
    },
    SupportedLanguage {
        code: "tl",
        name: "Tagalog (Filipino)",
    },
    SupportedLanguage {
        code: "ja",
        name: "Japanese",
    },
    SupportedLanguage {
        code: "ko",
        name: "Korean",
    },
    SupportedLanguage {
        code: "zh",
        name: "Chinese (Mandarin)",
    },
    SupportedLanguage {
        code: "ru",
        name: "Russian",
    },
    SupportedLanguage {
        code: "hi",
        name: "Hindi",
    },
];

/// Returns a human-readable display name for an ISO-639-1 language code.
pub fn language_name(code: &str) -> String {
    let clean = normalize_lang_code(code);
    let known = match clean.as_str() {
        "en" => Some("English"),
        "es" => Some("Spanish"),
        "fr" => Some("French"),
        "de" => Some("German"),
        "it" => Some("Italian"),
        "pt" => Some("Portuguese"),
        "ja" => Some("Japanese"),
        "ko" => Some("Korean"),
        "zh" => Some("Chinese"),
        "ru" => Some("Russian"),
        "hi" => Some("Hindi"),
        "ar" => Some("Arabic"),
        "nl" => Some("Dutch"),
        "pl" => Some("Polish"),
        "tr" => Some("Turkish"),
        "vi" => Some("Vietnamese"),
        "id" => Some("Indonesian"),
        "uk" => Some("Ukrainian"),
        "th" => Some("Thai"),
        "el" => Some("Greek"),
        "he" => Some("Hebrew"),
        "sv" => Some("Swedish"),
        "da" => Some("Danish"),
        "no" => Some("Norwegian"),
        "fi" => Some("Finnish"),
        "cs" => Some("Czech"),
        "ro" => Some("Romanian"),
        "hu" => Some("Hungarian"),
        "tl" => Some("Tagalog"),
        _ => None,
    };
    if let Some(name) = known {
        return name.to_string();
    }
    if clean.is_empty() {
        return "Unknown".to_string();
    }
    clean.to_uppercase()
}

/// Returns a compact uppercase display badge for OBS overlays and UI pills
/// (e.g. `"FIL"` for `"tl"`, `"JA"` for `"ja"`).
pub fn language_badge(code: &str) -> String {
    let clean = normalize_lang_code(code);
    if clean == "tl" {
        return "FIL".to_string();
    }
    if clean.is_empty() {
        return "??".to_string();
    }
    clean.to_uppercase()
}

/// Reports whether `lang` normalizes to one of [`TARGET_LANGUAGES`].
pub fn is_supported_target_lang(lang: &str) -> bool {
    let clean = normalize_lang_code(lang);
    TARGET_LANGUAGES.iter().any(|tl| tl.code == clean)
}

/// Deduplicates and normalizes target language codes against [`TARGET_LANGUAGES`],
/// falling back to `fallback_defaults` when no valid codes were supplied.
pub fn normalize_target_lang_list<S: AsRef<str>, D: AsRef<str>>(
    langs: &[S],
    fallback_defaults: &[D],
) -> Vec<String> {
    let mut out = Vec::with_capacity(langs.len());
    let mut seen = HashSet::with_capacity(langs.len());
    for raw in langs {
        let code = normalize_lang_code(raw.as_ref());
        if !is_supported_target_lang(&code) {
            continue;
        }
        if seen.insert(code.clone()) {
            out.push(code);
        }
    }
    if out.is_empty() && !fallback_defaults.is_empty() {
        for def in fallback_defaults {
            let code = normalize_lang_code(def.as_ref());
            if is_supported_target_lang(&code) && seen.insert(code.clone()) {
                out.push(code);
            }
        }
    }
    out
}

/// Normalizes language tags like `"zh-CN"`, `"pt-BR"`, `"fil"`, or `"EN"` to a
/// 2-letter lowercase ISO-639-1 code.
pub fn normalize_lang_code(code: &str) -> String {
    let mut clean = code.trim().to_lowercase();
    if let Some(idx) = clean.find(['-', '_']) {
        if idx > 0 {
            clean.truncate(idx);
        }
    }
    match clean.as_str() {
        "iw" => "he".to_string(),
        "fil" | "tgl" | "tagalog" | "filipino" | "philipino" | "philippino" => "tl".to_string(),
        _ => clean,
    }
}

/// Lazy-initialized Lingua detector restricted to TownCrier's exact 29 languages
/// so short noisy chat messages are not misclassified as obscure languages.
static LINGUA_DETECTOR: Lazy<LanguageDetector> = Lazy::new(|| {
    LanguageDetectorBuilder::from_languages(&[
        Language::English,
        Language::Spanish,
        Language::French,
        Language::German,
        Language::Italian,
        Language::Portuguese,
        Language::Dutch,
        Language::Polish,
        Language::Turkish,
        Language::Vietnamese,
        Language::Indonesian,
        Language::Swedish,
        Language::Danish,
        Language::Bokmal,
        Language::Finnish,
        Language::Czech,
        Language::Romanian,
        Language::Hungarian,
        Language::Tagalog,
        Language::Russian,
        Language::Ukrainian,
        Language::Japanese,
        Language::Chinese,
        Language::Korean,
        Language::Hindi,
        Language::Arabic,
        Language::Thai,
        Language::Greek,
        Language::Hebrew,
    ])
    .build()
});

fn detect_lingua_top(probe: &str) -> (String, f64) {
    let values = LINGUA_DETECTOR.compute_language_confidence_values(probe);
    let Some((lang, conf)) = values.first() else {
        return (String::new(), 0.0);
    };
    (
        normalize_lang_code(&lang.iso_code_639_1().to_string()),
        *conf,
    )
}

const UNIVERSAL_CHAT_SLANG: &[&str] = &[
    "gg", "ggs", "wp", "ggwp", "glhf", "pog", "poggers", "pogchamp", "kappa", "lul", "lulw",
    "omegalul", "kek", "kekw", "lol", "lmao", "lmfao", "rofl", "omg", "wtf", "wth", "brb", "afk",
    "ty", "tysm", "thx", "np", "ez", "rip", "oof", "based", "cringe", "hype", "w", "l", "f", "hi",
    "hey", "hello", "yo", "sup", "ok", "okay", "k", "nice", "yeah", "yea", "yep", "yup", "no",
    "nope", "nah", "bruh", "bro", "haha", "hahaha", "hahahaha", "hehe", "wow", "oh", "ohh", "ohhh",
    "ah", "ahh", "ahhh", "uh", "uhh", "hmm", "dang",
];

static UNIVERSAL_CHAT_SLANG_SET: Lazy<HashSet<&'static str>> =
    Lazy::new(|| UNIVERSAL_CHAT_SLANG.iter().copied().collect());

static UNIVERSAL_CHAT_SLANG_RUNS: Lazy<Vec<Vec<RuneRun>>> = Lazy::new(|| {
    UNIVERSAL_CHAT_SLANG
        .iter()
        // Exclude "k" so Portuguese laughs like "kkkk"/"kkkkk" are not treated as elongated "k".
        .filter(|&&tok| tok != "k")
        .map(|&tok| encode_rune_runs(tok))
        .collect()
});

fn is_universal_chat_slang_word(w: &str) -> bool {
    if UNIVERSAL_CHAT_SLANG_SET.contains(w) {
        return true;
    }
    let runs = encode_rune_runs(w);
    UNIVERSAL_CHAT_SLANG_RUNS
        .iter()
        .any(|pat| match_elongated_runs(pat, &runs))
}

/// Removes platform emote spans from `text` and collapses redundant whitespace.
/// `EmoteSpan` indices are Unicode scalar (char) offsets.
pub fn strip_emote_spans(text: &str, spans: &[EmoteSpan]) -> String {
    if text.is_empty() || spans.is_empty() {
        return text.trim().to_string();
    }
    let chars: Vec<char> = text.chars().collect();
    let mut sorted: Vec<&EmoteSpan> = spans.iter().collect();
    sorted.sort_by_key(|sp| sp.start);

    let mut out = String::with_capacity(text.len());
    let mut cursor = 0usize;
    for sp in sorted {
        let start = sp.start.max(cursor);
        let end = sp.end.min(chars.len());
        if start >= end || start >= chars.len() {
            continue;
        }
        out.extend(&chars[cursor..start]);
        cursor = end;
    }
    if cursor < chars.len() {
        out.extend(&chars[cursor..]);
    }
    out.split_whitespace().collect::<Vec<_>>().join(" ")
}

pub(crate) fn clean_probe_text(text: &str) -> String {
    text.split_whitespace()
        .filter(|tok| {
            let lower = tok.to_lowercase();
            if lower.starts_with("http://")
                || lower.starts_with("https://")
                || lower.starts_with("www.")
            {
                return false;
            }
            if tok.starts_with('@') && tok.len() > 1 {
                return false;
            }
            true
        })
        .collect::<Vec<_>>()
        .join(" ")
}

pub(crate) fn is_all_universal_chat_slang(probe: &str) -> bool {
    let lower = probe.to_lowercase();
    for w in lower.split(|r: char| !r.is_alphanumeric()) {
        if w.is_empty() {
            continue;
        }
        if !is_universal_chat_slang_word(w) {
            return false;
        }
    }
    true
}

fn is_target_latin_script(target_lang: &str) -> bool {
    !matches!(
        normalize_lang_code(target_lang).as_str(),
        "ja" | "ko" | "zh" | "ru" | "uk" | "hi" | "ar" | "th" | "el" | "he"
    )
}

fn detect_non_latin_iso(probe: &str) -> Option<String> {
    let mut kana_count = 0usize;
    let mut han_count = 0usize;
    let mut hangul_count = 0usize;
    let mut cyrillic_count = 0usize;
    let mut arabic_count = 0usize;
    let mut devanagari_count = 0usize;
    let mut thai_count = 0usize;
    let mut greek_count = 0usize;
    let mut hebrew_count = 0usize;

    for r in probe.chars() {
        if is_hiragana(r) || is_katakana(r) {
            kana_count += 1;
        } else if is_han(r) {
            han_count += 1;
        } else if is_hangul(r) {
            hangul_count += 1;
        } else if is_cyrillic(r) {
            cyrillic_count += 1;
        } else if is_arabic(r) {
            arabic_count += 1;
        } else if is_devanagari(r) {
            devanagari_count += 1;
        } else if is_thai(r) {
            thai_count += 1;
        } else if is_greek(r) {
            greek_count += 1;
        } else if is_hebrew(r) {
            hebrew_count += 1;
        }
    }

    if kana_count > 0 {
        Some("ja".to_string())
    } else if hangul_count > 0 {
        Some("ko".to_string())
    } else if han_count > 0 {
        // Single-character Japanese slang like "草" (kusa) is Han script;
        // downstream translator refines zh vs ja if needed.
        Some("zh".to_string())
    } else if cyrillic_count > 0 {
        let (iso, _) = detect_lingua_top(probe);
        if !iso.is_empty() {
            Some(iso)
        } else {
            Some("ru".to_string())
        }
    } else if arabic_count > 0 {
        Some("ar".to_string())
    } else if devanagari_count > 0 {
        Some("hi".to_string())
    } else if thai_count > 0 {
        Some("th".to_string())
    } else if greek_count > 0 {
        Some("el".to_string())
    } else if hebrew_count > 0 {
        Some("he".to_string())
    } else {
        None
    }
}

fn is_unambiguous_tagalog_token(w: &str) -> bool {
    if (w.starts_with("mag-") || w.starts_with("nag-") || w.starts_with("pag-")) && w.len() > 4 {
        return true;
    }
    matches!(
        w,
        "kamusta"
            | "kumusta"
            | "magandang"
            | "salamat"
            | "mabuhay"
            | "opo"
            | "po"
            | "kuya"
            | "mga"
            | "naman"
            | "talaga"
            | "kaibigan"
            | "inyong"
            | "gabi"
            | "umaga"
            | "hapon"
            | "walang"
            | "wala"
            | "ngayon"
            | "bukas"
            | "kahapon"
            | "muna"
            | "kasi"
            | "lang"
            | "ako"
            | "ikaw"
            | "siya"
            | "kami"
            | "tayo"
            | "kayo"
            | "sila"
            | "natin"
            | "namin"
            | "nila"
            | "ito"
            | "iyan"
            | "iyon"
            | "dito"
            | "diyan"
            | "doon"
            | "hindi"
            | "meron"
            | "mayroon"
            | "teka"
            | "sandali"
            | "tara"
            | "masaya"
    )
}

fn is_unambiguous_spanish_token(w: &str) -> bool {
    matches!(
        w,
        "hola"
            | "amigos"
            | "amigo"
            | "gracias"
            | "buenos"
            | "buenas"
            | "noches"
            | "como"
            | "cómo"
            | "estan"
            | "están"
            | "esta"
            | "está"
            | "estoy"
            | "hablando"
            | "espanol"
            | "español"
            | "directo"
            | "increible"
            | "increíble"
            | "muy"
            | "pero"
            | "porque"
            | "cuando"
            | "donde"
            | "dónde"
            | "quien"
            | "quién"
            | "todos"
            | "todas"
            | "vamos"
            | "tenemos"
            | "hacer"
            | "jugando"
            | "partida"
            | "jefe"
            | "ahora"
            | "antes"
    )
}

fn is_unambiguous_english_token(w: &str) -> bool {
    matches!(
        w,
        "the"
            | "and"
            | "you"
            | "that"
            | "this"
            | "with"
            | "have"
            | "are"
            | "was"
            | "what"
            | "when"
            | "where"
            | "who"
            | "why"
            | "how"
            | "from"
            | "they"
            | "would"
            | "could"
            | "should"
            | "about"
            | "there"
            | "their"
            | "before"
            | "after"
            | "wait"
            | "testing"
            | "english"
            | "everyone"
            | "guys"
            | "playing"
            | "watching"
            | "awesome"
            | "thanks"
            | "thank"
            | "please"
            | "hello"
            | "world"
            | "today"
            | "tonight"
            | "really"
            | "stream"
            | "game"
            | "first"
            | "boss"
            | "fight"
            | "ready"
            | "welcome"
            | "back"
            | "been"
            | "being"
            | "see"
            | "look"
            | "just"
            | "good"
            | "your"
            | "our"
            | "still"
            | "here"
            | "now"
            | "out"
            | "more"
            | "much"
            | "very"
            | "dammit"
            | "screen"
            | "actually"
            | "pretty"
            | "something"
            | "anything"
            | "nothing"
            | "everything"
            | "someone"
            | "anyone"
            | "because"
            | "though"
            | "through"
            | "thought"
            | "think"
            | "know"
            | "need"
            | "want"
            | "going"
            | "getting"
            | "making"
            | "trying"
            | "working"
            | "looking"
            | "i'm"
            | "i've"
            | "i'll"
            | "i'd"
            | "don't"
            | "doesn't"
            | "didn't"
            | "can't"
            | "won't"
            | "it's"
            | "that's"
            | "what's"
            | "you're"
            | "we're"
            | "they're"
    )
}

fn non_slang_probe(probe: &str) -> (String, usize, usize) {
    let mut kept = Vec::new();
    let mut letters = 0usize;
    for f in probe.split_whitespace() {
        let lower = f.to_lowercase();
        let clean = lower.trim_matches(|r: char| !r.is_alphanumeric());
        if clean.is_empty() || is_universal_chat_slang_word(clean) {
            continue;
        }
        kept.push(f);
        letters += f.chars().filter(|r| r.is_alphabetic()).count();
    }
    let word_count = kept.len();
    (kept.join(" "), word_count, letters)
}

/// Checks whether `text` mixes unambiguous English words with another language
/// in the same utterance (bilingual code-switching such as Spanglish, Taglish, etc.),
/// returning the non-English ISO-639-1 code when detected.
pub fn detect_code_switching(text: &str) -> Option<&'static str> {
    let cleaned = clean_probe_text(text);
    let lower = cleaned.to_lowercase();
    if lower.is_empty() {
        return None;
    }
    let mut has_en = false;
    let mut has_tl = false;
    let mut has_es = false;
    for raw in lower.split(|r: char| !r.is_alphabetic() && r != '-') {
        let tok = raw.trim_matches('-');
        if tok.is_empty() {
            continue;
        }
        if is_unambiguous_english_token(tok) {
            has_en = true;
        }
        if is_unambiguous_tagalog_token(tok) {
            has_tl = true;
        }
        if is_unambiguous_spanish_token(tok) {
            has_es = true;
        }
    }
    if !has_en {
        return None;
    }
    if has_tl {
        return Some("tl");
    }
    if has_es {
        return Some("es");
    }
    if let Some(non_latin) = detect_non_latin_iso(&cleaned) {
        if non_latin != "en" {
            return match non_latin.as_str() {
                "ja" => Some("ja"),
                "ko" => Some("ko"),
                "zh" => Some("zh"),
                "ru" => Some("ru"),
                "uk" => Some("uk"),
                "ar" => Some("ar"),
                "hi" => Some("hi"),
                "th" => Some("th"),
                "el" => Some("el"),
                "he" => Some("he"),
                _ => None,
            };
        }
    }
    None
}

/// Reports whether `text` is a code-switched English + Tagalog utterance.
pub fn is_mixed_taglish(text: &str) -> bool {
    detect_code_switching(text) == Some("tl")
}

fn refine_latin_iso(probe: &str, iso: &str) -> String {
    let lower = probe.to_lowercase();
    for raw in lower.split(|r: char| !r.is_alphabetic() && r != '-') {
        let w = raw.trim_matches('-');
        if !w.is_empty() && is_unambiguous_tagalog_token(w) {
            return "tl".to_string();
        }
    }
    let words: Vec<&str> = lower
        .split(|r: char| !r.is_alphabetic() && r != '\'')
        .filter(|w| !w.is_empty())
        .collect();
    if words.iter().any(|w| is_unambiguous_english_token(w)) {
        return "en".to_string();
    }
    if lower.contains(['ñ', '¿', '¡']) {
        return "es".to_string();
    }
    if lower.contains(['ã', 'õ', 'ç']) {
        return "pt".to_string();
    }
    for w in words {
        match w {
            "hola" | "hoy" | "muy" | "buen" | "bueno" | "buenos" | "buenas" | "gracias"
            | "directo" | "increíble" | "increible" | "qué" | "hermano" | "amigo" | "amigos" => {
                return "es".to_string();
            }
            "olá" | "hoje" | "muito" | "bom" | "boa" | "obrigado" | "obrigada" | "você"
            | "voce" | "não" | "nao" | "irmão" | "kkkk" | "kkkkk" => {
                return "pt".to_string();
            }
            _ => {}
        }
    }
    iso.to_string()
}

/// Configures foreign-language detection behavior.
#[derive(Debug, Clone, Default)]
pub struct DetectOptions {
    pub target_lang: String,
    pub min_confidence: f64,
    pub ignore_phrases: Vec<String>,
}

/// Detects the ISO-639-1 language of an individual sentence while respecting
/// custom ignore-translation phrases.
pub fn detect_sentence_lang_with_options(
    sentence: &str,
    fallback_source_lang: &str,
    opts: &DetectOptions,
) -> String {
    let target = normalize_target_lang(&opts.target_lang);
    let fallback = normalize_lang_code(fallback_source_lang);
    let mut probe = clean_probe_text(sentence);
    if !opts.ignore_phrases.is_empty() {
        probe = IgnoreMatcher::new(&opts.ignore_phrases).strip_from_probe(&probe);
    }
    if probe.is_empty() || !has_translatable_letters(&probe) {
        return target.to_string();
    }
    if is_all_universal_chat_slang(&probe) {
        return target.to_string();
    }
    if let Some(non_latin) = detect_non_latin_iso(&probe) {
        return non_latin;
    }
    let hinted = refine_latin_iso(&probe, "");
    if !hinted.is_empty() {
        return hinted;
    }
    let (should_trans, iso, _) = should_translate_with_options(sentence, &[], opts);
    if should_trans && !iso.is_empty() {
        return iso;
    }
    let words = probe.split_whitespace().count();
    let letter_count = probe.chars().filter(|r| r.is_alphabetic()).count();
    if words < 2
        && letter_count < 8
        && !fallback.is_empty()
        && fallback != "auto"
        && fallback != target
    {
        return fallback;
    }
    target.to_string()
}

/// Detects the most likely ISO-639-1 source language code for `text` relative to `target_lang`.
pub fn detect_source_lang(text: &str, target_lang: &str) -> String {
    detect_source_lang_with_options(
        text,
        &DetectOptions {
            target_lang: target_lang.to_string(),
            min_confidence: DEFAULT_MIN_CONFIDENCE,
            ignore_phrases: Vec::new(),
        },
    )
}

/// Detects the most likely ISO-639-1 source language code for `text` using `opts`.
pub fn detect_source_lang_with_options(text: &str, opts: &DetectOptions) -> String {
    let target = normalize_target_lang(&opts.target_lang);
    let (should_trans, iso, _) = should_translate_with_options(text, &[], opts);
    if should_trans && !iso.is_empty() {
        return iso;
    }
    target.to_string()
}

/// Evaluates whether a chat message is in a foreign language relative to `target_lang`
/// and returns `(should_translate, detected_iso_lang, clean_text_without_emotes)`.
pub fn should_translate(
    text: &str,
    emote_spans: &[EmoteSpan],
    target_lang: &str,
    min_confidence: f64,
) -> (bool, String, String) {
    should_translate_with_options(
        text,
        emote_spans,
        &DetectOptions {
            target_lang: target_lang.to_string(),
            min_confidence,
            ignore_phrases: Vec::new(),
        },
    )
}

/// Evaluates whether a chat message is in a foreign language relative to `opts.target_lang`
/// after stripping emotes, URLs, `@mentions`, and any configured `opts.ignore_phrases` from
/// the detection probe. When translation is needed, the returned third value preserves the
/// full `clean_text` (without emotes) so ignored phrases in mixed messages remain intact.
pub fn should_translate_with_options(
    text: &str,
    emote_spans: &[EmoteSpan],
    opts: &DetectOptions,
) -> (bool, String, String) {
    let target = normalize_target_lang(&opts.target_lang);
    let min_conf = normalize_min_confidence(opts.min_confidence);

    let clean_text = strip_emote_spans(text, emote_spans);
    let mut probe = clean_probe_text(&clean_text);
    if !opts.ignore_phrases.is_empty() {
        probe = IgnoreMatcher::new(&opts.ignore_phrases).strip_from_probe(&probe);
    }
    if probe.is_empty() {
        return (false, String::new(), String::new());
    }

    let mut letter_count = 0usize;
    let mut latin_count = 0usize;
    for r in probe.chars() {
        if r.is_alphabetic() {
            letter_count += 1;
            if is_latin(r) {
                latin_count += 1;
            }
        }
    }
    if letter_count == 0 {
        return (false, String::new(), String::new());
    }

    // 1. Check non-Latin scripts first (works reliably even on 1-character messages like "草" or "안녕").
    if let Some(non_latin_iso) = detect_non_latin_iso(&probe) {
        if non_latin_iso == target {
            return (false, non_latin_iso, String::new());
        }
        // Japanese often uses pure Kanji (Han) without Kana.
        if target == "ja"
            && non_latin_iso == "zh"
            && LINGUA_DETECTOR.detect_language_of(&probe) == Some(Language::Japanese)
        {
            return (false, "ja".to_string(), String::new());
        }
        return (true, non_latin_iso, clean_text);
    }

    // 2. Probe is Latin script. If target language is non-Latin, translate when >= 2 letters.
    if !is_target_latin_script(target) && latin_count >= 2 {
        let (raw_iso, _) = detect_lingua_top(&probe);
        let mut iso = refine_latin_iso(&probe, &raw_iso);
        if iso.is_empty() || iso == target {
            iso = "en".to_string();
        }
        return (true, iso, clean_text);
    }

    // 3. Both message and target language use Latin script.
    if is_all_universal_chat_slang(&probe) {
        return (false, target.to_string(), String::new());
    }

    let (meaningful_probe, meaningful_words, meaningful_letters) = non_slang_probe(&probe);
    if meaningful_words < 2 && meaningful_letters < 8 {
        return (false, String::new(), String::new());
    }

    let (raw_iso, mut conf) = detect_lingua_top(&meaningful_probe);
    let explicit_hint = refine_latin_iso(&probe, "");
    let iso = if explicit_hint.is_empty() {
        raw_iso
    } else {
        explicit_hint.clone()
    };
    if iso.is_empty() || iso == target {
        return (false, iso, String::new());
    }

    if !explicit_hint.is_empty() && conf < 0.85 {
        conf = 0.85;
    }

    if conf < min_conf {
        return (false, iso, String::new());
    }

    (true, iso, clean_text)
}
