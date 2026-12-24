//! Two-tier L1 (RAM LRU) + L2 (frequency-gated disk JSON) translation cache
//! and sentence splitter.
//!
//! Ported from Go `pkg/translate/cache.go`.

use std::collections::HashMap;
use std::num::NonZeroUsize;
use std::path::Path;

use chrono::{DateTime, Utc};
use lru::LruCache;
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};

use crate::detect::{detect_source_lang, normalize_lang_code};
use crate::translator::{normalize_provider, normalize_target_lang};

/// Maximum number of translated sentences held in the L1 in-memory LRU cache.
pub const DEFAULT_MEMORY_CACHE_CAPACITY: usize = 1000;
/// Maximum number of frequency-promoted sentences persisted in L2 disk cache.
pub const DEFAULT_DISK_CACHE_CAPACITY: usize = 5000;
/// Minimum hit count (`>= 2`) required to promote a sentence to L2 disk cache.
pub const DEFAULT_PROMOTE_HIT_THRESHOLD: i32 = 2;

/// Single cached sentence or phrase translation in the two-tier L1/L2 cache.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct CachedItem {
    pub key: String,
    pub original_text: String,
    pub translated_text: String,
    pub source_lang: String,
    pub target_lang: String,
    pub provider: String,
    pub hit_count: i32,
    pub promoted_to_disk: bool,
    pub updated_at: DateTime<Utc>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
struct DiskCachePayload {
    version: i32,
    items: Vec<CachedItem>,
}

struct CacheInner {
    mem_cap: usize,
    disk_cap: usize,
    promote_hits: i32,
    disk_path: String,
    mem_items: LruCache<String, CachedItem>,
    disk_items: HashMap<String, CachedItem>,
}

/// Thread-safe two-tier translation cache:
/// - L1: in-memory LRU cache (1,000 entries) capturing all translations for immediate spam protection.
/// - L2: frequency-gated persistent disk cache (up to 5,000 entries in `translations.json`)
///   storing only phrases seen `>= 2` times.
pub struct TranslationCache {
    inner: Mutex<CacheInner>,
}

impl TranslationCache {
    /// Creates a new two-tier [`TranslationCache`].
    /// If `disk_path` is non-empty, previously promoted L2 entries are loaded from disk.
    pub fn new(disk_path: &str) -> Self {
        let cap = NonZeroUsize::new(DEFAULT_MEMORY_CACHE_CAPACITY).unwrap();
        let tc = Self {
            inner: Mutex::new(CacheInner {
                mem_cap: DEFAULT_MEMORY_CACHE_CAPACITY,
                disk_cap: DEFAULT_DISK_CACHE_CAPACITY,
                promote_hits: DEFAULT_PROMOTE_HIT_THRESHOLD,
                disk_path: disk_path.trim().to_string(),
                mem_items: LruCache::new(cap),
                disk_items: HashMap::new(),
            }),
        };
        if !disk_path.trim().is_empty() {
            let mut inner = tc.inner.lock();
            load_from_disk_locked(&mut inner);
        }
        tc
    }

    /// Configures the L2 persistent file path and loads any existing promoted entries.
    pub fn set_disk_path(&self, disk_path: &str) {
        let mut inner = self.inner.lock();
        inner.disk_path = disk_path.trim().to_string();
        if !inner.disk_path.is_empty() {
            load_from_disk_locked(&mut inner);
        }
    }

    /// Checks whether `text` is present in the cache for `target_lang` without modifying
    /// LRU order or hit counts. For multi-sentence input, also checks if all foreign
    /// sentences can be resolved from the cache.
    pub fn peek(&self, target_lang: &str, text: &str) -> Option<CachedItem> {
        let trimmed = text.trim();
        if trimmed.is_empty() {
            return None;
        }
        let norm_target = normalize_target_lang(target_lang);
        let key = make_sentence_cache_key(norm_target, trimmed);

        {
            let inner = self.inner.lock();
            if let Some(item) = inner.mem_items.peek(&key) {
                return Some(item.clone());
            }
            if let Some(item) = inner.disk_items.get(&key) {
                return Some(item.clone());
            }
        }

        let sents = split_sentences(trimmed);
        if sents.len() <= 1 {
            return None;
        }

        // Precompute detection for any sentence not in cache while holding no lock.
        let inner = self.inner.lock();
        let mut resolved = Vec::with_capacity(sents.len());
        let mut min_hits = 0i32;
        let mut all_disk = true;
        let mut any_cached = false;
        let mut src_lang = String::new();
        let mut provider = String::new();

        for s in &sents {
            let s_key = make_sentence_cache_key(norm_target, s);
            if let Some(it) = inner.mem_items.peek(&s_key) {
                resolved.push(if it.translated_text.is_empty() {
                    s.clone()
                } else {
                    it.translated_text.clone()
                });
                any_cached = true;
                if min_hits == 0 || it.hit_count < min_hits {
                    min_hits = it.hit_count;
                }
                if !it.promoted_to_disk {
                    all_disk = false;
                }
                if src_lang.is_empty() {
                    src_lang = it.source_lang.clone();
                }
                if provider.is_empty() {
                    provider = it.provider.clone();
                }
                continue;
            }
            if let Some(it) = inner.disk_items.get(&s_key) {
                resolved.push(if it.translated_text.is_empty() {
                    s.clone()
                } else {
                    it.translated_text.clone()
                });
                any_cached = true;
                if min_hits == 0 || it.hit_count < min_hits {
                    min_hits = it.hit_count;
                }
                if src_lang.is_empty() {
                    src_lang = it.source_lang.clone();
                }
                if provider.is_empty() {
                    provider = it.provider.clone();
                }
                continue;
            }
            let det = detect_source_lang(s, norm_target);
            if det == norm_target || !has_translatable_letters(s) {
                resolved.push(s.clone());
                continue;
            }
            return None;
        }

        if !any_cached {
            return None;
        }
        Some(CachedItem {
            key,
            original_text: trimmed.to_string(),
            translated_text: resolved.join(" "),
            source_lang: src_lang,
            target_lang: norm_target.to_string(),
            provider,
            hit_count: min_hits,
            promoted_to_disk: all_disk,
            updated_at: Utc::now(),
        })
    }

    /// Retrieves a cached translation for `(target_lang, text)`, incrementing its hit count
    /// and promoting it to L2 disk persistence once `hit_count >= 2`.
    pub fn lookup(&self, target_lang: &str, text: &str) -> Option<CachedItem> {
        let key = make_sentence_cache_key(target_lang, text);
        let mut inner = self.inner.lock();

        let mut item = if let Some(it) = inner.mem_items.get(&key) {
            it.clone()
        } else {
            inner.disk_items.get(&key)?.clone()
        };

        item.hit_count += 1;
        item.updated_at = Utc::now();
        let mut need_flush = false;
        if item.hit_count >= inner.promote_hits && !inner.disk_path.is_empty() {
            item.promoted_to_disk = true;
            inner.disk_items.insert(key.clone(), item.clone());
            evict_disk_overflow_locked(&mut inner);
            need_flush = true;
        }
        put_memory_locked(&mut inner, item.clone());
        if need_flush {
            save_to_disk_locked(&inner);
        }
        Some(item)
    }

    /// Records a translation in the L1 cache. If the sentence already exists, its hit count
    /// is incremented and it is promoted to L2 disk cache once `hit_count >= 2`.
    pub fn store(
        &self,
        target_lang: &str,
        text: &str,
        translated_text: &str,
        source_lang: &str,
        provider: &str,
    ) -> CachedItem {
        let trimmed = text.trim();
        let norm_target = normalize_target_lang(target_lang);
        let key = make_sentence_cache_key(norm_target, trimmed);
        let now = Utc::now();

        let mut inner = self.inner.lock();
        let existing = inner
            .mem_items
            .peek(&key)
            .or_else(|| inner.disk_items.get(&key))
            .cloned();

        let (hits, mut promoted) = match existing {
            Some(ex) => (ex.hit_count + 1, ex.promoted_to_disk),
            None => (1, false),
        };
        if hits >= inner.promote_hits && !inner.disk_path.is_empty() {
            promoted = true;
        }

        let item = CachedItem {
            key: key.clone(),
            original_text: trimmed.to_string(),
            translated_text: translated_text.trim().to_string(),
            source_lang: normalize_lang_code(source_lang),
            target_lang: norm_target.to_string(),
            provider: normalize_provider(provider).to_string(),
            hit_count: hits,
            promoted_to_disk: promoted,
            updated_at: now,
        };

        put_memory_locked(&mut inner, item.clone());
        if promoted && !inner.disk_path.is_empty() {
            inner.disk_items.insert(key, item.clone());
            evict_disk_overflow_locked(&mut inner);
            save_to_disk_locked(&inner);
        }
        item
    }

    /// Returns `(memory_count, disk_count)`.
    pub fn stats(&self) -> (usize, usize) {
        let inner = self.inner.lock();
        (inner.mem_items.len(), inner.disk_items.len())
    }

    /// Removes all entries from both the L1 in-memory cache and L2 persistent disk cache.
    pub fn clear(&self) -> Result<(), std::io::Error> {
        let mut inner = self.inner.lock();
        inner.mem_items.clear();
        inner.disk_items.clear();
        if !inner.disk_path.is_empty() {
            if let Err(err) = std::fs::remove_file(&inner.disk_path) {
                if err.kind() != std::io::ErrorKind::NotFound {
                    return Err(err);
                }
            }
        }
        Ok(())
    }
}

fn put_memory_locked(inner: &mut CacheInner, item: CachedItem) {
    let _ = inner.mem_cap;
    inner.mem_items.put(item.key.clone(), item);
}

fn evict_disk_overflow_locked(inner: &mut CacheInner) {
    while inner.disk_items.len() > inner.disk_cap {
        let oldest_key = inner
            .disk_items
            .iter()
            .min_by_key(|(_, v)| v.updated_at)
            .map(|(k, _)| k.clone());
        let Some(k) = oldest_key else {
            break;
        };
        inner.disk_items.remove(&k);
    }
}

fn load_from_disk_locked(inner: &mut CacheInner) {
    if inner.disk_path.is_empty() {
        return;
    }
    let Ok(data) = std::fs::read(&inner.disk_path) else {
        return;
    };
    if data.is_empty() {
        return;
    }
    let Ok(payload) = serde_json::from_slice::<DiskCachePayload>(&data) else {
        return;
    };
    for mut item in payload.items {
        if item.key.is_empty() || item.translated_text.is_empty() {
            continue;
        }
        item.promoted_to_disk = true;
        if item.hit_count < inner.promote_hits {
            item.hit_count = inner.promote_hits;
        }
        inner.disk_items.insert(item.key.clone(), item.clone());
        put_memory_locked(inner, item);
    }
}

fn save_to_disk_locked(inner: &CacheInner) {
    if inner.disk_path.is_empty() {
        return;
    }
    let path = Path::new(&inner.disk_path);
    if let Some(dir) = path.parent() {
        if !dir.as_os_str().is_empty() && std::fs::create_dir_all(dir).is_err() {
            return;
        }
    }
    let payload = DiskCachePayload {
        version: 1,
        items: inner.disk_items.values().cloned().collect(),
    };
    let Ok(raw) = serde_json::to_vec(&payload) else {
        return;
    };
    let tmp_path = format!("{}.tmp", inner.disk_path);
    if std::fs::write(&tmp_path, raw).is_err() {
        return;
    }
    let _ = std::fs::rename(&tmp_path, path);
}

/// Normalizes a sentence for cache key matching by trimming, collapsing whitespace, and lowercasing.
pub fn normalize_cache_text(text: &str) -> String {
    text.split_whitespace()
        .collect::<Vec<_>>()
        .join(" ")
        .to_lowercase()
}

/// Builds a canonical cache key for a `(target_lang, sentence)` pair.
pub fn make_sentence_cache_key(target_lang: &str, text: &str) -> String {
    let norm_target = normalize_target_lang(target_lang);
    format!("{norm_target}\0{}", normalize_cache_text(text))
}

/// Splits a chat message into individual sentences while keeping trailing punctuation attached.
/// Handles Western (`.`, `!`, `?`) and CJK (`。`, `！`, `？`) terminators as well as newlines,
/// while avoiding splits inside decimal numbers (e.g. `3.14`) or punctuation clusters (`...`, `?!`, `!!!`).
pub fn split_sentences(text: &str) -> Vec<String> {
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return Vec::new();
    }

    let chars: Vec<char> = trimmed.chars().collect();
    let n = chars.len();
    let mut out = Vec::new();
    let mut buf = String::new();

    let flush = |out: &mut Vec<String>, buf: &mut String| {
        let s = buf.trim();
        if !s.is_empty() {
            out.push(s.to_string());
        }
        buf.clear();
    };

    let mut i = 0usize;
    while i < n {
        let r = chars[i];
        if r == '\n' || r == '\r' {
            flush(&mut out, &mut buf);
            i += 1;
            continue;
        }
        buf.push(r);

        if !is_sentence_terminator(r) {
            i += 1;
            continue;
        }

        // Avoid splitting inside decimals or domains like "3.14" or "v1.2".
        if r == '.'
            && i > 0
            && i + 1 < n
            && chars[i - 1].is_alphanumeric()
            && chars[i + 1].is_alphanumeric()
        {
            i += 1;
            continue;
        }

        // Consume immediately following closing quotes/brackets or repeated terminators.
        while i + 1 < n
            && (is_sentence_terminator(chars[i + 1]) || is_closing_quote_or_bracket(chars[i + 1]))
        {
            i += 1;
            buf.push(chars[i]);
        }

        if is_cjk_terminator(r)
            || i + 1 >= n
            || chars[i + 1].is_whitespace()
            || chars[i + 1] == '¡'
            || chars[i + 1] == '¿'
        {
            flush(&mut out, &mut buf);
        }

        i += 1;
    }
    flush(&mut out, &mut buf);
    out
}

pub(crate) fn is_sentence_terminator(r: char) -> bool {
    matches!(r, '.' | '!' | '?' | '。' | '！' | '？' | '…')
}

fn is_cjk_terminator(r: char) -> bool {
    matches!(r, '。' | '！' | '？')
}

fn is_closing_quote_or_bracket(r: char) -> bool {
    matches!(
        r,
        '"' | '\'' | '”' | '’' | '»' | ')' | ']' | '}' | '」' | '』' | '】'
    )
}

pub(crate) fn has_translatable_letters(text: &str) -> bool {
    text.chars().any(|r| r.is_alphabetic())
}
