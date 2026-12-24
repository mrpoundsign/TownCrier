//! Embedded stream-safe default bad words list and blocklist combination helpers.
//!
//! Ported from Go `pkg/chat/badwords.go`.

use once_cell::sync::Lazy;

const DEFAULT_BAD_WORDS_JSON: &str = include_str!("default_badwords.json");

static DEFAULT_BAD_WORDS_LIST: Lazy<Vec<String>> = Lazy::new(|| {
    let words: Vec<String> = serde_json::from_str(DEFAULT_BAD_WORDS_JSON).unwrap_or_default();
    words
        .into_iter()
        .map(|w| w.trim().to_lowercase())
        .filter(|w| !w.is_empty())
        .collect()
});

/// Returns a copy of the embedded stream-safe default bad words list.
pub fn default_bad_words() -> Vec<String> {
    DEFAULT_BAD_WORDS_LIST.clone()
}

/// Combines the embedded default bad words list (when `block_default` is true)
/// with any custom user-defined blocked words.
pub fn effective_blocked_words(block_default: bool, custom: &[String]) -> Vec<String> {
    if !block_default {
        return custom.to_vec();
    }
    let defaults = default_bad_words();
    if custom.is_empty() {
        return defaults;
    }
    let mut combined = Vec::with_capacity(defaults.len() + custom.len());
    combined.extend(defaults);
    combined.extend(custom.iter().cloned());
    combined
}
