//! Multi-provider translation coordinator with two-tier sentence cache,
//! cascading priority failover, round-robin load balancing, and exponential backoff.
//!
//! Ported from Go `pkg/translate/translator.go`.

use std::collections::HashMap;
use std::num::NonZeroUsize;
use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, Utc};
use lru::LruCache;
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};
use tokio::task::JoinSet;

use crate::cache::{has_translatable_letters, split_sentences, CachedItem, TranslationCache};
use crate::detect::{
    clean_probe_text, detect_code_switching, detect_sentence_lang_with_options, detect_source_lang,
    detect_source_lang_with_options, language_badge, language_name, normalize_lang_code,
    normalize_target_lang_list, DetectOptions,
};
use crate::error::TranslateError;
use crate::google::DEFAULT_GOOGLE_CLOUD_ENDPOINT;
use crate::ignore::IgnoreMatcher;
use crate::mymemory::DEFAULT_MYMEMORY_ENDPOINT;
use crate::ollama::OllamaPromptConfig;

// Re-export provider & default constants from `tc-config` so everything stays in lockstep.
pub use tc_config::{
    ALL_TRANSLATION_PROVIDERS as ALL_PROVIDERS, DEFAULT_LIBRETRANSLATE_URL, DEFAULT_OLLAMA_MODEL,
    DEFAULT_OLLAMA_URL, DEFAULT_TRANSLATION_MIN_CONFIDENCE as DEFAULT_MIN_CONFIDENCE,
    DEFAULT_TRANSLATION_TARGET_LANG as DEFAULT_TARGET_LANG,
    TRANSLATION_PROVIDER_DEEPL as PROVIDER_DEEPL, TRANSLATION_PROVIDER_GOOGLE as PROVIDER_GOOGLE,
    TRANSLATION_PROVIDER_LIBRETRANSLATE as PROVIDER_LIBRETRANSLATE,
    TRANSLATION_PROVIDER_MYMEMORY as PROVIDER_MYMEMORY,
    TRANSLATION_PROVIDER_OLLAMA as PROVIDER_OLLAMA, TRANSLATION_PROVIDER_REMOTE as PROVIDER_REMOTE,
    TRANSLATION_ROUTING_PRIORITY as ROUTING_PRIORITY,
    TRANSLATION_ROUTING_ROUND_ROBIN as ROUTING_ROUND_ROBIN,
};

const DEFAULT_CACHE_CAPACITY: usize = 256;
const DEFAULT_HTTP_TIMEOUT: Duration = Duration::from_millis(2500);
const DEFAULT_MULTI_REST_TIMEOUT: Duration = Duration::from_millis(3500);
const DEFAULT_MULTI_OLLAMA_TIMEOUT: Duration = Duration::from_millis(8000);

/// Maximum per-message translation latency before falling back to original text.
pub const DEFAULT_TIMEOUT: Duration = DEFAULT_HTTP_TIMEOUT;

const BACKOFF_SCHEDULE_SECS: &[u64] = &[15, 30, 60, 120, 300, 900, 1800, 3600];

/// Returns a canonical routing mode (`"priority"` or `"round_robin"`).
pub fn normalize_routing_mode(mode: &str) -> &'static str {
    match mode.trim().to_lowercase().as_str() {
        ROUTING_ROUND_ROBIN | "rr" | "round-robin" | "roundrobin" => ROUTING_ROUND_ROBIN,
        _ => ROUTING_PRIORITY,
    }
}

/// Returns a canonical translation provider ID.
pub fn normalize_provider(p: &str) -> &'static str {
    match p.trim().to_lowercase().as_str() {
        PROVIDER_GOOGLE | "google_cloud" => PROVIDER_GOOGLE,
        PROVIDER_DEEPL => PROVIDER_DEEPL,
        PROVIDER_LIBRETRANSLATE | "libre" => PROVIDER_LIBRETRANSLATE,
        PROVIDER_OLLAMA | "llm" | "openai" => PROVIDER_OLLAMA,
        PROVIDER_REMOTE => PROVIDER_REMOTE,
        _ => PROVIDER_MYMEMORY,
    }
}

/// Returns a canonical lowercased ISO-639-1 target language code, defaulting to `"en"`.
pub fn normalize_target_lang(lang: &str) -> &'static str {
    match normalize_lang_code(lang).as_str() {
        "en" => "en",
        "es" => "es",
        "fr" => "fr",
        "de" => "de",
        "it" => "it",
        "pt" => "pt",
        "ja" => "ja",
        "ko" => "ko",
        "zh" => "zh",
        "ru" => "ru",
        "hi" => "hi",
        "tl" => "tl",
        _ => DEFAULT_TARGET_LANG,
    }
}

/// Clamps confidence to `[0.10, 0.99]`, defaulting to `0.65` when `<= 0`.
pub fn normalize_min_confidence(c: f64) -> f64 {
    if c <= 0.0 {
        DEFAULT_MIN_CONFIDENCE
    } else {
        c.clamp(0.10, 0.99)
    }
}

/// Returns the exponential backoff cooldown for a failing provider node,
/// capped at 1 hour (or immediately 1 hour for hard quota / authentication errors).
pub fn compute_backoff_duration(consecutive_fails: i32, hard_quota_or_auth: bool) -> Duration {
    if hard_quota_or_auth {
        return Duration::from_secs(3600);
    }
    if consecutive_fails <= 0 {
        return Duration::ZERO;
    }
    let idx = ((consecutive_fails - 1) as usize).min(BACKOFF_SCHEDULE_SECS.len() - 1);
    Duration::from_secs(BACKOFF_SCHEDULE_SECS[idx])
}

/// Live health, latency, and backoff cooldown state for a translation provider node.
#[derive(Debug, Clone, Default)]
pub struct ProviderStatus {
    pub provider: String,
    pub success_count: i32,
    pub failure_count: i32,
    pub consecutive_fail: i32,
    pub last_latency: Duration,
    pub cooldown_until: Option<DateTime<Utc>>,
    pub last_error: String,
}

impl ProviderStatus {
    /// Reports whether the provider node is currently in a backoff cooldown window at `now`.
    pub fn in_backoff(&self, now: DateTime<Utc>) -> bool {
        self.cooldown_until.is_some_and(|until| now < until)
    }
}

/// Records how an individual sentence in a chat message was resolved.
#[derive(Debug, Clone, Default)]
pub struct SentenceTrace {
    pub index: usize,
    pub original: String,
    pub translated: String,
    pub live_translated: String,
    pub source_lang: String,
    pub from_cache: bool,
    pub skipped_target: bool,
    pub skipped_ignored: bool,
    pub cache_hits: i32,
    pub promoted_to_disk: bool,
    pub provider: String,
}

/// Result of a translation call (ported from Go `translate.Result`).
#[derive(Debug, Clone, Default)]
pub struct TranslationResult {
    pub translated_text: String,
    pub source_lang: String,
    pub provider: String,
    pub cached: bool,
    pub sentences: Vec<SentenceTrace>,
}

/// Configures a single translation call (ported from Go `translate.Options`).
#[derive(Debug, Clone, Default)]
pub struct TranslateOptions {
    pub provider: String,
    pub target_lang: String,
    pub source_lang: String,
    pub contact_email: String,
    pub endpoint_url: String,
    pub model: String,
    pub api_key: String,
    pub bypass_cache: bool,
    /// Bypasses single-language target short-circuiting (e.g. for mixed Taglish speech).
    pub force_translate: bool,
    /// Custom phrases/words (with optional choice-group expansion) to never translate.
    pub ignore_phrases: Vec<String>,
    pub ollama_prompt: Option<OllamaPromptConfig>,
    /// Optional per-call HTTP timeout override (honors longer deadlines than the service default).
    pub timeout: Option<Duration>,
    /// Optional absolute deadline used by retry loops (e.g. remote worker HTTP 503 waiting).
    pub deadline: Option<tokio::time::Instant>,
}

/// Resolved text for a single target language in a multi-language fan-out.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct MultiTargetItem {
    pub lang: String,
    #[serde(rename = "label")]
    pub language_badge: String,
    pub language_name: String,
    pub text: String,
    pub is_original: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub provider: String,
    #[serde(default, skip_serializing_if = "is_false")]
    pub cached: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub error: String,
}

fn is_false(v: &bool) -> bool {
    !*v
}

/// Clock callback type used for deterministic backoff tests.
pub type ClockFn = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;

struct ServiceInner {
    client: reqwest::Client,
    timeout: Duration,
    mymemory_url: String,
    google_cloud_url: String,
    deepl_url: String,
    lru_cache: LruCache<String, TranslationResult>,
    statuses: HashMap<String, ProviderStatus>,
    rr_cursor: u64,
    now_fn: ClockFn,
}

/// Coordinates language translation across MyMemory, Google Cloud, DeepL,
/// LibreTranslate, Ollama/OpenAI, and Remote worker providers with a two-tier
/// sentence cache, cascading priority failover, round-robin load balancing,
/// and per-node exponential backoff.
#[derive(Clone)]
pub struct Service {
    inner: Arc<Mutex<ServiceInner>>,
    sentence_cache: Arc<TranslationCache>,
}

impl Default for Service {
    fn default() -> Self {
        Self::new()
    }
}

impl Service {
    /// Constructs a translation [`Service`] with a two-tier sentence cache and
    /// 2.5s default HTTP timeout.
    pub fn new() -> Self {
        let mut statuses = HashMap::with_capacity(ALL_PROVIDERS.len());
        for &p in ALL_PROVIDERS {
            statuses.insert(
                p.to_string(),
                ProviderStatus {
                    provider: p.to_string(),
                    ..Default::default()
                },
            );
        }
        let client = reqwest::Client::builder()
            .build()
            .unwrap_or_else(|_| reqwest::Client::new());
        let cap = NonZeroUsize::new(DEFAULT_CACHE_CAPACITY).unwrap();
        Self {
            inner: Arc::new(Mutex::new(ServiceInner {
                client,
                timeout: DEFAULT_HTTP_TIMEOUT,
                mymemory_url: DEFAULT_MYMEMORY_ENDPOINT.to_string(),
                google_cloud_url: DEFAULT_GOOGLE_CLOUD_ENDPOINT.to_string(),
                deepl_url: String::new(),
                lru_cache: LruCache::new(cap),
                statuses,
                rr_cursor: 0,
                now_fn: Arc::new(Utc::now),
            })),
            sentence_cache: Arc::new(TranslationCache::new("")),
        }
    }

    pub(crate) fn http_client(&self) -> reqwest::Client {
        self.inner.lock().client.clone()
    }

    pub(crate) fn mymemory_client(&self) -> (String, reqwest::Client) {
        let inner = self.inner.lock();
        (inner.mymemory_url.clone(), inner.client.clone())
    }

    pub(crate) fn google_client(&self) -> (String, reqwest::Client) {
        let inner = self.inner.lock();
        (inner.google_cloud_url.clone(), inner.client.clone())
    }

    pub(crate) fn deepl_client(&self) -> (String, reqwest::Client) {
        let inner = self.inner.lock();
        (inner.deepl_url.clone(), inner.client.clone())
    }

    fn default_timeout(&self) -> Duration {
        self.inner.lock().timeout
    }

    /// Overrides the default per-request HTTP timeout.
    pub fn set_timeout(&self, timeout: Duration) {
        self.inner.lock().timeout = timeout;
    }

    /// Overrides the HTTP client (used in unit tests).
    pub fn set_http_client(&self, client: reqwest::Client) {
        self.inner.lock().client = client;
    }

    /// Overrides the MyMemory, Google Cloud v2, and DeepL base URLs (used in unit tests).
    pub fn set_cloud_endpoints(&self, mymemory_url: &str, google_cloud_url: &str, deepl_url: &str) {
        let mut inner = self.inner.lock();
        if !mymemory_url.is_empty() {
            inner.mymemory_url = mymemory_url.to_string();
        }
        if !google_cloud_url.is_empty() {
            inner.google_cloud_url = google_cloud_url.to_string();
        }
        if !deepl_url.is_empty() {
            inner.deepl_url = deepl_url.to_string();
        }
    }

    /// Configures the L2 frequency-gated persistent disk cache file path (e.g. `translations.json`).
    pub fn set_disk_cache_path(&self, disk_path: &str) {
        self.sentence_cache.set_disk_path(disk_path);
    }

    /// Returns a handle to the underlying two-tier [`TranslationCache`].
    pub fn sentence_cache(&self) -> &Arc<TranslationCache> {
        &self.sentence_cache
    }

    /// Returns the current `(memory_count, disk_count)` in the sentence cache.
    pub fn cache_stats(&self) -> (usize, usize) {
        self.sentence_cache.stats()
    }

    /// Inspects whether `text` is cached for `target_lang` without modifying hit counts.
    pub fn peek_cache(&self, target_lang: &str, text: &str) -> Option<CachedItem> {
        self.sentence_cache.peek(target_lang, text)
    }

    /// Overrides the time source used for backoff calculations (used in unit tests).
    pub fn set_clock(&self, now_fn: ClockFn) {
        self.inner.lock().now_fn = now_fn;
    }

    fn now(&self) -> DateTime<Utc> {
        let fn_cb = self.inner.lock().now_fn.clone();
        fn_cb()
    }

    /// Returns a snapshot of the runtime health status for a single provider.
    pub fn provider_status(&self, provider: &str) -> ProviderStatus {
        let p = normalize_provider(provider);
        let inner = self.inner.lock();
        inner.statuses.get(p).cloned().unwrap_or(ProviderStatus {
            provider: p.to_string(),
            ..Default::default()
        })
    }

    /// Returns a snapshot map of runtime health statuses for all known providers.
    pub fn provider_statuses(&self) -> HashMap<String, ProviderStatus> {
        self.inner.lock().statuses.clone()
    }

    /// Clears any active backoff cooldown and consecutive failure counter for a provider.
    pub fn reset_provider_backoff(&self, provider: &str) {
        let p = normalize_provider(provider);
        let mut inner = self.inner.lock();
        if let Some(st) = inner.statuses.get_mut(p) {
            st.consecutive_fail = 0;
            st.cooldown_until = None;
            st.last_error.clear();
        }
    }

    /// Clears backoff cooldowns across all providers.
    pub fn reset_all_backoffs(&self) {
        let mut inner = self.inner.lock();
        for st in inner.statuses.values_mut() {
            st.consecutive_fail = 0;
            st.cooldown_until = None;
            st.last_error.clear();
        }
    }

    fn record_success(&self, provider: &str, latency: Duration) {
        let p = normalize_provider(provider);
        let mut inner = self.inner.lock();
        let st = inner
            .statuses
            .entry(p.to_string())
            .or_insert_with(|| ProviderStatus {
                provider: p.to_string(),
                ..Default::default()
            });
        st.success_count += 1;
        st.consecutive_fail = 0;
        st.cooldown_until = None;
        st.last_latency = latency;
        st.last_error.clear();
    }

    fn record_failure(&self, provider: &str, err: &TranslateError) {
        let p = normalize_provider(provider);
        let now = self.now();
        let mut inner = self.inner.lock();
        let st = inner
            .statuses
            .entry(p.to_string())
            .or_insert_with(|| ProviderStatus {
                provider: p.to_string(),
                ..Default::default()
            });
        st.failure_count += 1;
        st.consecutive_fail += 1;
        let dur = compute_backoff_duration(st.consecutive_fail, err.is_hard_quota_or_auth());
        let cd = chrono::Duration::from_std(dur).unwrap_or_else(|_| chrono::Duration::hours(1));
        st.cooldown_until = Some(now + cd);
        st.last_error = err.clean_message();
    }

    /// Flushes all cached translations from both L1 RAM and L2 disk.
    pub fn clear_cache(&self) {
        self.inner.lock().lru_cache.clear();
        let _ = self.sentence_cache.clear();
    }

    fn lookup_cache(&self, key: &str) -> Option<TranslationResult> {
        let mut inner = self.inner.lock();
        let mut res = inner.lru_cache.get(key)?.clone();
        res.cached = true;
        Some(res)
    }

    fn store_cache(&self, key: String, res: TranslationResult) {
        self.inner.lock().lru_cache.put(key, res);
    }

    /// Translates `text` into `opts.target_lang` using the configured provider.
    /// Short-circuits immediately when source language matches target language.
    pub async fn translate(
        &self,
        text: &str,
        mut opts: TranslateOptions,
    ) -> Result<TranslationResult, TranslateError> {
        let trimmed = text.trim();
        if trimmed.is_empty() {
            return Err(TranslateError::other("translate text cannot be empty"));
        }

        opts.provider = normalize_provider(&opts.provider).to_string();
        opts.target_lang = normalize_target_lang(&opts.target_lang).to_string();
        opts.source_lang = normalize_lang_code(&opts.source_lang);

        if !opts.force_translate && !opts.ignore_phrases.is_empty() {
            let matcher = IgnoreMatcher::new(&opts.ignore_phrases);
            if matcher.is_fully_ignored(&clean_probe_text(trimmed)) {
                return Ok(TranslationResult {
                    translated_text: String::new(),
                    source_lang: opts.target_lang.clone(),
                    provider: opts.provider.clone(),
                    sentences: vec![SentenceTrace {
                        index: 1,
                        original: trimmed.to_string(),
                        translated: trimmed.to_string(),
                        source_lang: opts.target_lang,
                        skipped_target: true,
                        skipped_ignored: true,
                        ..Default::default()
                    }],
                    ..Default::default()
                });
            }
        }

        if opts.source_lang.is_empty() || opts.source_lang == "auto" {
            opts.source_lang = detect_source_lang_with_options(
                trimmed,
                &DetectOptions {
                    target_lang: opts.target_lang.clone(),
                    min_confidence: DEFAULT_MIN_CONFIDENCE,
                    ignore_phrases: opts.ignore_phrases.clone(),
                },
            );
        }

        // Universal target-language short-circuit: never hit network when already in target lang.
        if !opts.force_translate
            && !opts.source_lang.is_empty()
            && opts.source_lang == opts.target_lang
        {
            return Ok(TranslationResult {
                translated_text: String::new(),
                source_lang: opts.target_lang.clone(),
                provider: opts.provider.clone(),
                sentences: vec![SentenceTrace {
                    index: 1,
                    original: trimmed.to_string(),
                    translated: trimmed.to_string(),
                    source_lang: opts.target_lang,
                    skipped_target: true,
                    ..Default::default()
                }],
                ..Default::default()
            });
        }

        let cache_key = make_cache_key(&opts, trimmed);
        if !opts.bypass_cache {
            if let Some(cached) = self.lookup_cache(&cache_key) {
                return Ok(cached);
            }
        }

        let eff_timeout = if let Some(t) = opts.timeout {
            t
        } else if let Some(dl) = opts.deadline {
            dl.saturating_duration_since(tokio::time::Instant::now())
        } else {
            self.default_timeout()
        };

        let start = self.now();
        let res = match opts.provider.as_str() {
            PROVIDER_GOOGLE => self.translate_google(trimmed, &opts, eff_timeout).await,
            PROVIDER_DEEPL => self.translate_deepl(trimmed, &opts, eff_timeout).await,
            PROVIDER_LIBRETRANSLATE => {
                self.translate_libretranslate(trimmed, &opts, eff_timeout)
                    .await
            }
            PROVIDER_OLLAMA => self.translate_ollama(trimmed, &opts, eff_timeout).await,
            PROVIDER_REMOTE => self.translate_remote(trimmed, &opts, eff_timeout).await,
            _ => self.translate_mymemory(trimmed, &opts, eff_timeout).await,
        };

        let mut res = match res {
            Ok(r) => r,
            Err(err) => {
                self.record_failure(&opts.provider, &err);
                return Err(TranslateError::other(err.clean_message()));
            }
        };

        let latency = self
            .now()
            .signed_duration_since(start)
            .to_std()
            .unwrap_or(Duration::ZERO);
        self.record_success(&opts.provider, latency);

        res.translated_text = res.translated_text.trim().to_string();
        res.source_lang = normalize_lang_code(&res.source_lang);
        if res.source_lang.is_empty() {
            res.source_lang = opts.source_lang.clone();
        }
        res.provider = opts.provider.clone();

        if res.translated_text.eq_ignore_ascii_case(trimmed)
            || (!opts.force_translate && res.source_lang == opts.target_lang)
        {
            res.translated_text.clear();
            res.source_lang = opts.target_lang.clone();
        }

        self.store_cache(cache_key, res.clone());
        Ok(res)
    }

    async fn translate_raw_chain(
        &self,
        text: &str,
        norm_target: &str,
        norm_source: &str,
        routing_mode: &str,
        chain: &[TranslateOptions],
        bypass_cache: bool,
    ) -> Result<TranslationResult, TranslateError> {
        if chain.is_empty() {
            return Err(TranslateError::other(
                "no translation providers are enabled (enable at least one provider node in Settings -> Translation)",
            ));
        }

        let mode = normalize_routing_mode(routing_mode);
        let n = chain.len();
        let mut order = Vec::with_capacity(n);

        if n > 1 && normalize_provider(&chain[0].provider) == PROVIDER_REMOTE {
            // Remote LAN/cloud offload always acts as primary; Round-Robin rotates only fallbacks.
            order.push(0);
            if mode == ROUTING_ROUND_ROBIN && n > 2 {
                let fb_start = {
                    let mut inner = self.inner.lock();
                    let s = (inner.rr_cursor % ((n - 1) as u64)) as usize;
                    inner.rr_cursor += 1;
                    s
                };
                for off in 0..(n - 1) {
                    order.push(1 + ((fb_start + off) % (n - 1)));
                }
            } else {
                for i in 1..n {
                    order.push(i);
                }
            }
        } else {
            let start_idx = if mode == ROUTING_ROUND_ROBIN && n > 1 {
                let mut inner = self.inner.lock();
                let s = (inner.rr_cursor % (n as u64)) as usize;
                inner.rr_cursor += 1;
                s
            } else {
                0
            };
            for off in 0..n {
                order.push((start_idx + off) % n);
            }
        }

        let has_non_deepl = chain
            .iter()
            .any(|c| normalize_provider(&c.provider) != PROVIDER_DEEPL);

        let mut last_err: Option<String> = None;
        let mut empty_ok_res: Option<TranslationResult> = None;
        let mut now = self.now();
        let mut attempted = 0usize;

        for idx in order {
            let mut cand = chain[idx].clone();
            cand.provider = normalize_provider(&cand.provider).to_string();
            cand.target_lang = norm_target.to_string();
            cand.source_lang = norm_source.to_string();
            cand.bypass_cache = bypass_cache;

            // DeepL API v2 does not support Tagalog ("tl") or Hindi ("hi").
            if has_non_deepl
                && cand.provider == PROVIDER_DEEPL
                && matches!(norm_target, "tl" | "hi")
                || (has_non_deepl
                    && cand.provider == PROVIDER_DEEPL
                    && matches!(norm_source, "tl" | "hi"))
            {
                continue;
            }

            let st = self.provider_status(&cand.provider);
            if st.in_backoff(now) {
                if last_err.is_none() && !st.last_error.is_empty() {
                    last_err = Some(st.last_error);
                }
                continue;
            }

            attempted += 1;
            let force_trans = cand.force_translate;
            match self.translate(text, cand).await {
                Ok(res) => {
                    if force_trans && res.translated_text.trim().is_empty() && n > 1 {
                        if empty_ok_res.is_none() {
                            empty_ok_res = Some(res);
                        }
                        continue;
                    }
                    return Ok(res);
                }
                Err(err) => {
                    last_err = Some(err.clean_message());
                    now = self.now();
                }
            }
        }

        if let Some(res) = empty_ok_res {
            return Ok(res);
        }
        if attempted == 0 {
            if let Some(err) = last_err {
                return Err(TranslateError::other(format!(
                    "all enabled translation providers are in backoff cooldown (last error: {err})"
                )));
            }
            return Err(TranslateError::other(
                "all enabled translation providers are currently in backoff cooldown",
            ));
        }
        Err(TranslateError::other(last_err.unwrap_or_else(|| {
            "all enabled translation providers failed".to_string()
        })))
    }

    /// Translates `text` using sentence splitting, the two-tier sentence cache,
    /// and the ordered list of enabled provider nodes.
    pub async fn translate_chain(
        &self,
        text: &str,
        target_lang: &str,
        source_lang: &str,
        routing_mode: &str,
        chain: &[TranslateOptions],
    ) -> Result<TranslationResult, TranslateError> {
        let trimmed = text.trim();
        if trimmed.is_empty() {
            return Err(TranslateError::other("translate text cannot be empty"));
        }

        let ignore_phrases = chain
            .first()
            .map(|c| c.ignore_phrases.clone())
            .unwrap_or_default();
        let matcher = IgnoreMatcher::new(&ignore_phrases);

        let norm_target = normalize_target_lang(target_lang);
        let mut norm_source = normalize_lang_code(source_lang);
        if norm_source.is_empty() || norm_source == "auto" {
            norm_source = detect_source_lang_with_options(
                trimmed,
                &DetectOptions {
                    target_lang: norm_target.to_string(),
                    min_confidence: DEFAULT_MIN_CONFIDENCE,
                    ignore_phrases: ignore_phrases.clone(),
                },
            );
        }

        let mut sentences = split_sentences(trimmed);
        if sentences.is_empty() {
            sentences.push(trimmed.to_string());
        }

        let bypass_all_cache = chain.first().is_some_and(|c| c.bypass_cache);

        let mut traces = Vec::with_capacity(sentences.len());
        let mut resolved = vec![String::new(); sentences.len()];
        let mut pending_indices = Vec::new();
        let mut pending_sentences = Vec::new();
        let mut pending_langs = Vec::new();

        let mut any_translated = false;
        let mut all_from_cache = true;
        let mut primary_lang = String::new();
        let mut primary_provider = String::new();

        for (i, sent) in sentences.iter().enumerate() {
            let mut tr = SentenceTrace {
                index: i + 1,
                original: sent.clone(),
                ..Default::default()
            };

            if !matcher.is_empty() && matcher.is_fully_ignored(&clean_probe_text(sent)) {
                tr.translated = sent.clone();
                tr.source_lang = norm_target.to_string();
                tr.skipped_target = true;
                tr.skipped_ignored = true;
                resolved[i] = sent.clone();
                traces.push(tr);
                continue;
            }

            if !bypass_all_cache {
                if let Some(cached_item) = self.sentence_cache.lookup(norm_target, sent) {
                    if !cached_item.translated_text.is_empty() {
                        tr.translated = cached_item.translated_text.clone();
                        tr.source_lang = cached_item.source_lang.clone();
                        tr.from_cache = true;
                        tr.cache_hits = cached_item.hit_count;
                        tr.promoted_to_disk = cached_item.promoted_to_disk;
                        tr.provider = cached_item.provider.clone();
                        resolved[i] = cached_item.translated_text;
                        any_translated = true;
                        if primary_lang.is_empty() {
                            primary_lang = cached_item.source_lang;
                        }
                        if primary_provider.is_empty() {
                            primary_provider = cached_item.provider;
                        }
                        traces.push(tr);
                        continue;
                    }
                }
            }

            let sent_lang = detect_sentence_lang_with_options(
                sent,
                &norm_source,
                &DetectOptions {
                    target_lang: norm_target.to_string(),
                    min_confidence: DEFAULT_MIN_CONFIDENCE,
                    ignore_phrases: ignore_phrases.clone(),
                },
            );
            if sent_lang.is_empty() || sent_lang == norm_target || !has_translatable_letters(sent) {
                tr.translated = sent.clone();
                tr.source_lang = norm_target.to_string();
                tr.skipped_target = true;
                resolved[i] = sent.clone();
                traces.push(tr);
                continue;
            }

            all_from_cache = false;
            tr.source_lang = sent_lang.clone();
            pending_indices.push(i);
            pending_sentences.push(sent.clone());
            pending_langs.push(sent_lang);
            traces.push(tr);
        }

        if pending_sentences.is_empty() {
            if !any_translated {
                return Ok(TranslationResult {
                    translated_text: String::new(),
                    source_lang: norm_target.to_string(),
                    sentences: traces,
                    ..Default::default()
                });
            }
            if primary_lang.is_empty() {
                primary_lang = norm_source;
            }
            return Ok(TranslationResult {
                translated_text: resolved.join(" "),
                source_lang: primary_lang,
                provider: primary_provider,
                cached: all_from_cache,
                sentences: traces,
            });
        }

        let mut batch_lang = pending_langs[0].clone();
        for l in &pending_langs[1..] {
            if l != &batch_lang {
                batch_lang = "auto".to_string();
                break;
            }
        }

        let batch_input = pending_sentences.join("\n");
        let api_res = self
            .translate_raw_chain(
                &batch_input,
                norm_target,
                &batch_lang,
                routing_mode,
                chain,
                true,
            )
            .await?;

        primary_provider = api_res.provider.clone();
        if primary_lang.is_empty() {
            primary_lang = if !api_res.source_lang.is_empty() {
                api_res.source_lang.clone()
            } else {
                pending_langs[0].clone()
            };
        }

        if api_res.translated_text.trim().is_empty() {
            for (k, &idx) in pending_indices.iter().enumerate() {
                resolved[idx] = pending_sentences[k].clone();
                traces[idx].translated = pending_sentences[k].clone();
                traces[idx].skipped_target = true;
            }
            if !any_translated {
                return Ok(TranslationResult {
                    translated_text: String::new(),
                    source_lang: norm_target.to_string(),
                    provider: api_res.provider,
                    sentences: traces,
                    ..Default::default()
                });
            }
            return Ok(TranslationResult {
                translated_text: resolved.join(" "),
                source_lang: primary_lang,
                provider: primary_provider,
                cached: all_from_cache,
                sentences: traces,
            });
        }

        let trans_lines: Vec<String> = api_res
            .translated_text
            .split('\n')
            .map(str::trim)
            .filter(|ln| !ln.is_empty())
            .map(ToString::to_string)
            .collect();

        if trans_lines.len() == pending_sentences.len() {
            for (k, &idx) in pending_indices.iter().enumerate() {
                let orig_sent = &pending_sentences[k];
                let trans_sent = &trans_lines[k];
                let mut s_lang = pending_langs[k].clone();
                if !api_res.source_lang.is_empty()
                    && api_res.source_lang != "auto"
                    && pending_sentences.len() == 1
                {
                    s_lang = api_res.source_lang.clone();
                }
                resolved[idx] = trans_sent.clone();
                traces[idx].translated = trans_sent.clone();
                traces[idx].source_lang = s_lang.clone();
                traces[idx].provider = api_res.provider.clone();
                if !trans_sent.eq_ignore_ascii_case(orig_sent) {
                    any_translated = true;
                    let stored = self.sentence_cache.store(
                        norm_target,
                        orig_sent,
                        trans_sent,
                        &s_lang,
                        &api_res.provider,
                    );
                    traces[idx].cache_hits = stored.hit_count;
                    traces[idx].promoted_to_disk = stored.promoted_to_disk;
                }
            }
        } else {
            let split_trans = split_sentences(&api_res.translated_text);
            if split_trans.len() == pending_sentences.len() {
                for (k, &idx) in pending_indices.iter().enumerate() {
                    let orig_sent = &pending_sentences[k];
                    let trans_sent = &split_trans[k];
                    let s_lang = &pending_langs[k];
                    resolved[idx] = trans_sent.clone();
                    traces[idx].translated = trans_sent.clone();
                    traces[idx].source_lang = s_lang.clone();
                    traces[idx].provider = api_res.provider.clone();
                    if !trans_sent.eq_ignore_ascii_case(orig_sent) {
                        any_translated = true;
                        let stored = self.sentence_cache.store(
                            norm_target,
                            orig_sent,
                            trans_sent,
                            s_lang,
                            &api_res.provider,
                        );
                        traces[idx].cache_hits = stored.hit_count;
                        traces[idx].promoted_to_disk = stored.promoted_to_disk;
                    }
                }
            } else {
                for (k, &idx) in pending_indices.iter().enumerate() {
                    if k == 0 {
                        resolved[idx] = api_res.translated_text.clone();
                        traces[idx].translated = api_res.translated_text.clone();
                    } else {
                        resolved[idx].clear();
                        traces[idx].translated = "(merged above)".to_string();
                    }
                    traces[idx].provider = api_res.provider.clone();
                }
                any_translated = true;
            }
        }

        let final_text = resolved
            .iter()
            .map(|r| r.trim())
            .filter(|r| !r.is_empty())
            .collect::<Vec<_>>()
            .join(" ");

        if !any_translated || final_text.eq_ignore_ascii_case(trimmed) {
            return Ok(TranslationResult {
                translated_text: String::new(),
                source_lang: norm_target.to_string(),
                provider: primary_provider,
                sentences: traces,
                ..Default::default()
            });
        }

        Ok(TranslationResult {
            translated_text: final_text,
            source_lang: primary_lang,
            provider: primary_provider,
            cached: false,
            sentences: traces,
        })
    }

    /// Translates `text` concurrently into an ordered list of target languages
    /// (e.g. `["en", "es", "ja"]`), preserving the caller's target order,
    /// short-circuiting pure source-language matches with 0 network calls,
    /// and normalizing bilingual code-switched utterances across all targets.
    pub async fn translate_multi<S: AsRef<str>>(
        &self,
        text: &str,
        source_lang: &str,
        target_langs: &[S],
        routing_mode: &str,
        chain: &[TranslateOptions],
    ) -> Result<Vec<MultiTargetItem>, TranslateError> {
        let trimmed = text.trim();
        if trimmed.is_empty() {
            return Err(TranslateError::other("translate text cannot be empty"));
        }

        let targets = normalize_target_lang_list(target_langs, &[DEFAULT_TARGET_LANG]);
        if targets.is_empty() {
            return Err(TranslateError::other(
                "no valid target languages configured",
            ));
        }

        let mixed_lang = detect_code_switching(trimmed);
        let is_code_switched = mixed_lang.is_some();
        let mut norm_source = normalize_lang_code(source_lang);
        if !is_code_switched && (norm_source.is_empty() || norm_source == "auto") {
            norm_source = detect_source_lang(trimmed, DEFAULT_TARGET_LANG);
        }

        let mut timeout = DEFAULT_MULTI_REST_TIMEOUT;
        for opt in chain {
            let p = normalize_provider(&opt.provider);
            if matches!(
                p,
                PROVIDER_OLLAMA | PROVIDER_LIBRETRANSLATE | PROVIDER_REMOTE
            ) {
                timeout = DEFAULT_MULTI_OLLAMA_TIMEOUT;
                break;
            }
        }
        let shared_deadline = chain
            .iter()
            .filter_map(|c| c.deadline)
            .min()
            .unwrap_or_else(|| tokio::time::Instant::now() + timeout);

        let chain_with_dl: Vec<TranslateOptions> = chain
            .iter()
            .map(|c| {
                let mut cp = c.clone();
                if cp.deadline.is_none() {
                    cp.deadline = Some(shared_deadline);
                }
                cp
            })
            .collect();

        let mut join_set = JoinSet::new();
        for (idx, target_code) in targets.into_iter().enumerate() {
            let svc = self.clone();
            let text_owned = trimmed.to_string();
            let src_owned = norm_source.clone();
            let routing_owned = routing_mode.to_string();
            let chain_owned = chain_with_dl.clone();

            join_set.spawn(async move {
                let mut base_item = MultiTargetItem {
                    lang: target_code.clone(),
                    language_badge: language_badge(&target_code),
                    language_name: language_name(&target_code),
                    ..Default::default()
                };

                if !is_code_switched && !src_owned.is_empty() && src_owned == target_code {
                    base_item.text = text_owned;
                    base_item.is_original = true;
                    return (idx, base_item, None);
                }

                match svc
                    .translate_subtitle_target(
                        &text_owned,
                        &target_code,
                        &src_owned,
                        mixed_lang,
                        &routing_owned,
                        &chain_owned,
                    )
                    .await
                {
                    Ok(res) => {
                        if res.translated_text.trim().is_empty() {
                            base_item.text = text_owned;
                            base_item.is_original = true;
                        } else {
                            base_item.text = res.translated_text;
                        }
                        base_item.provider = res.provider;
                        base_item.cached = res.cached;
                        (idx, base_item, None)
                    }
                    Err(err) => {
                        let msg = err.clean_message();
                        base_item.text = text_owned;
                        base_item.is_original = true;
                        base_item.error = msg.clone();
                        (idx, base_item, Some(msg))
                    }
                }
            });
        }

        let mut results: Vec<Option<(MultiTargetItem, Option<String>)>> = Vec::new();
        while let Some(joined) = join_set.join_next().await {
            if let Ok((idx, item, err)) = joined {
                if results.len() <= idx {
                    results.resize(idx + 1, None);
                }
                results[idx] = Some((item, err));
            }
        }

        let mut items = Vec::with_capacity(results.len());
        let mut needed_count = 0usize;
        let mut failed_count = 0usize;
        let mut first_err: Option<String> = None;

        for slot in results.into_iter().flatten() {
            let (item, err) = slot;
            if let Some(msg) = err {
                needed_count += 1;
                failed_count += 1;
                if first_err.is_none() {
                    first_err = Some(msg);
                }
            } else if !item.is_original {
                needed_count += 1;
            }
            items.push(item);
        }

        if needed_count > 0 && failed_count == needed_count {
            return Err(TranslateError::other(
                first_err.unwrap_or_else(|| "all translation targets failed".to_string()),
            ));
        }

        Ok(items)
    }

    async fn translate_subtitle_target(
        &self,
        trimmed: &str,
        target_code: &str,
        norm_source: &str,
        mixed_lang: Option<&str>,
        routing_mode: &str,
        chain: &[TranslateOptions],
    ) -> Result<TranslationResult, TranslateError> {
        let is_code_switched = mixed_lang.is_some();
        let eff_source = if let Some(mixed) = mixed_lang {
            if target_code == "en" {
                mixed.to_string()
            } else if target_code == mixed {
                "en".to_string()
            } else if !norm_source.is_empty() && norm_source != "auto" && norm_source != target_code
            {
                norm_source.to_string()
            } else {
                mixed.to_string()
            }
        } else {
            let mut s = norm_source.to_string();
            if s.is_empty() || s == "auto" || s == target_code {
                s = detect_source_lang(trimmed, target_code);
            }
            s
        };

        let bypass_cache = chain.first().is_some_and(|c| c.bypass_cache);
        if !bypass_cache {
            if let Some(cached) = self.sentence_cache.lookup(target_code, trimmed) {
                if !cached.translated_text.is_empty()
                    && (cached.source_lang.is_empty() || cached.source_lang == eff_source)
                {
                    return Ok(TranslationResult {
                        translated_text: cached.translated_text,
                        source_lang: cached.source_lang,
                        provider: cached.provider,
                        cached: true,
                        ..Default::default()
                    });
                }
            }
        }

        let forced_chain: Vec<TranslateOptions> = chain
            .iter()
            .map(|c| {
                let mut cp = c.clone();
                cp.force_translate = true;
                cp
            })
            .collect();

        let mut res = self
            .translate_raw_chain(
                trimmed,
                target_code,
                &eff_source,
                routing_mode,
                &forced_chain,
                bypass_cache,
            )
            .await;

        let needs_pivot = match &res {
            Err(_) => true,
            Ok(r) => r.translated_text.trim().is_empty(),
        };
        if needs_pivot
            && !is_code_switched
            && !eff_source.is_empty()
            && eff_source != "en"
            && target_code != "en"
        {
            if let Ok(en_res) = self
                .translate_raw_chain(
                    trimmed,
                    "en",
                    &eff_source,
                    routing_mode,
                    &forced_chain,
                    bypass_cache,
                )
                .await
            {
                if !en_res.translated_text.trim().is_empty() {
                    if let Ok(mut piv_res) = self
                        .translate_raw_chain(
                            &en_res.translated_text,
                            target_code,
                            "en",
                            routing_mode,
                            &forced_chain,
                            bypass_cache,
                        )
                        .await
                    {
                        if !piv_res.translated_text.trim().is_empty() {
                            piv_res.source_lang = eff_source.clone();
                            res = Ok(piv_res);
                        }
                    }
                }
            }
        }

        let res = res?;
        if !res.translated_text.is_empty() && !res.translated_text.eq_ignore_ascii_case(trimmed) {
            self.sentence_cache.store(
                target_code,
                trimmed,
                &res.translated_text,
                &eff_source,
                &res.provider,
            );
        }
        Ok(res)
    }
}

fn make_cache_key(opts: &TranslateOptions, text: &str) -> String {
    let prov = normalize_provider(&opts.provider);
    let target = normalize_target_lang(&opts.target_lang);
    let src = normalize_lang_code(&opts.source_lang);
    let has_key = if opts.api_key.trim().is_empty() {
        "nokey"
    } else {
        "key"
    };
    format!(
        "{prov}|{has_key}|{src}|{target}|{}|{}|{}|{}",
        opts.contact_email.trim(),
        opts.endpoint_url.trim(),
        opts.model.trim(),
        text.trim()
    )
}
