//! Sliding-window copypasta burst deduplicator.
//!
//! Ported from Go `pkg/chat/copypasta.go`.

use std::collections::HashMap;

use chrono::{DateTime, Duration, Utc};
use parking_lot::Mutex;

/// Default sliding window for suppressing duplicate copypasta bursts.
pub const DEFAULT_COPYPASTA_WINDOW_SECONDS: i32 = 30;

/// Minimum word count for a message to be evaluated as copypasta.
pub const MIN_COPYPASTA_WORDS: usize = 4;

/// Minimum normalized character length for a message to be evaluated as copypasta.
pub const MIN_COPYPASTA_RUNES: usize = 20;

/// Bounds memory usage of the sliding-window deduplicator.
const MAX_COPYPASTA_ENTRIES: usize = 256;

/// Tracks normalized recent chat messages within a sliding time window
/// to suppress multi-user copypasta waves while allowing normal short chat reactions.
#[derive(Debug, Default)]
pub struct CopypastaFilter {
    entries: Mutex<HashMap<String, DateTime<Utc>>>,
}

impl CopypastaFilter {
    /// Creates a new thread-safe `CopypastaFilter`.
    pub fn new() -> Self {
        Self::default()
    }

    /// Checks whether the given message text has already been seen within the sliding window
    /// for the given scope (e.g. platform or slot ID). If it is not a duplicate, records the
    /// message timestamp and returns `false`. If it has already been seen within `window`,
    /// refreshes the timestamp and returns `true`.
    pub fn is_duplicate(
        &self,
        scope: &str,
        text: &str,
        window: Duration,
        now: DateTime<Utc>,
    ) -> bool {
        if window <= Duration::zero() {
            return false;
        }

        let (norm_key, eligible) = normalize_copypasta_key(text);
        if !eligible {
            return false;
        }

        let full_key = format!("{}\0{norm_key}", scope.trim().to_lowercase());
        let mut entries = self.entries.lock();

        // Prune expired entries
        entries.retain(|_, ts| now.signed_duration_since(*ts) <= window);

        if let Some(last_seen) = entries.get_mut(&full_key) {
            if now.signed_duration_since(*last_seen) <= window {
                *last_seen = now;
                return true;
            }
        }

        // Enforce bounded map capacity by evicting the oldest entry if full
        if entries.len() >= MAX_COPYPASTA_ENTRIES {
            if let Some(oldest_key) = entries
                .iter()
                .min_by_key(|(_, ts)| **ts)
                .map(|(k, _)| k.clone())
            {
                entries.remove(&oldest_key);
            }
        }

        entries.insert(full_key, now);
        false
    }

    /// Clears all tracked copypasta fingerprints.
    pub fn reset(&self) {
        self.entries.lock().clear();
    }
}

/// Converts a chat message into a canonical lowercase alphanumeric fingerprint
/// and reports whether it meets the minimum length/word threshold to be considered copypasta.
pub fn normalize_copypasta_key(text: &str) -> (String, bool) {
    let mut buf = String::with_capacity(text.len());
    for c in text.chars() {
        if c.is_alphabetic() || c.is_numeric() {
            for lc in c.to_lowercase() {
                buf.push(lc);
            }
        } else {
            buf.push(' ');
        }
    }

    let words: Vec<&str> = buf.split_whitespace().collect();
    if words.is_empty() {
        return (String::new(), false);
    }

    let normalized = words.join(" ");
    if words.len() < MIN_COPYPASTA_WORDS && normalized.chars().count() < MIN_COPYPASTA_RUNES {
        return (normalized, false);
    }
    (normalized, true)
}
