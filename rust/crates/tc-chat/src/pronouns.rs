//! Two-tier (memory + atomic disk JSON) cache for chatter pronoun lookups against
//! `api.pronouns.alejo.io`.
//!
//! Ported from Go `pkg/chat/pronouns.go`.

use std::collections::{HashMap, HashSet};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;
use std::time::Duration as StdDuration;

use chrono::{DateTime, Duration, Utc};
use parking_lot::{Mutex, RwLock};
use serde::{Deserialize, Serialize};

use crate::gender::VoiceGender;

const DEFAULT_PRONOUNS_BASE_URL: &str = "https://api.pronouns.alejo.io/v1/users";
const POSITIVE_PRONOUN_CACHE_TTL_DAYS: i64 = 30;
const NEGATIVE_PRONOUN_CACHE_TTL_DAYS: i64 = 7;
const MAX_PRONOUN_CACHE_ENTRIES: usize = 10_000;
const PRONOUN_NEGATIVE_SENTINEL: &str = "none";
const MAX_CONCURRENT_PRONOUN_REQS: usize = 2;

#[derive(Debug, Clone, Serialize, Deserialize)]
struct PronounCacheEntry {
    pronoun_id: String,
    updated_at: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
struct PronounDiskFile {
    version: i32,
    entries: HashMap<String, PronounCacheEntry>,
}

#[derive(Debug, Deserialize)]
struct AlejoPronounRecord {
    #[serde(default)]
    pronoun_id: String,
    #[serde(default)]
    alt_pronoun_id: String,
}

type ClockFn = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;

struct PronounCacheState {
    entries: HashMap<String, PronounCacheEntry>,
    in_flight: HashSet<String>,
    disk_path: Option<PathBuf>,
    base_url: String,
    http_client: reqwest::Client,
    custom_client: bool,
    now_fn: ClockFn,
}

/// Two-tier (memory + atomic disk JSON) cache for chatter pronoun lookups against
/// `api.pronouns.alejo.io` with positive/negative TTL caching and bounded background concurrency.
#[derive(Clone)]
pub struct PronounCache {
    inner: Arc<PronounCacheInner>,
}

struct PronounCacheInner {
    state: RwLock<PronounCacheState>,
    disk_lock: Mutex<()>,
    active_reqs: AtomicUsize,
}

impl std::fmt::Debug for PronounCache {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("PronounCache")
            .field("size", &self.size())
            .finish()
    }
}

impl Default for PronounCache {
    fn default() -> Self {
        Self::new()
    }
}

impl PronounCache {
    /// Creates a new two-tier pronoun cache.
    pub fn new() -> Self {
        let http_client = reqwest::Client::builder()
            .timeout(StdDuration::from_secs(3))
            .build()
            .unwrap_or_default();
        Self {
            inner: Arc::new(PronounCacheInner {
                state: RwLock::new(PronounCacheState {
                    entries: HashMap::new(),
                    in_flight: HashSet::new(),
                    disk_path: None,
                    base_url: DEFAULT_PRONOUNS_BASE_URL.to_string(),
                    http_client,
                    custom_client: false,
                    now_fn: Arc::new(Utc::now),
                }),
                disk_lock: Mutex::new(()),
                active_reqs: AtomicUsize::new(0),
            }),
        }
    }

    /// Overrides the HTTP client and base URL (used for unit testing).
    pub fn set_http_client(&self, client: Option<reqwest::Client>, base_url: &str) {
        let mut st = self.inner.state.write();
        if let Some(c) = client {
            st.http_client = c;
            st.custom_client = true;
        }
        let trimmed = base_url.trim().trim_end_matches('/');
        if !trimmed.is_empty() {
            st.base_url = trimmed.to_string();
            st.custom_client = true;
        }
    }

    /// Overrides the time source for TTL expiration checks.
    pub fn set_clock(&self, clock: Option<ClockFn>) {
        let mut st = self.inner.state.write();
        st.now_fn = clock.unwrap_or_else(|| Arc::new(Utc::now));
    }

    /// Configures the JSON file path used to persist cached pronoun lookups across restarts.
    pub fn set_disk_cache_path(&self, path: &Path) {
        let clean = if path.as_os_str().is_empty() {
            None
        } else {
            Some(path.to_path_buf())
        };
        {
            let mut st = self.inner.state.write();
            st.disk_path = clean.clone();
        }
        if let Some(p) = clean {
            self.load_from_disk(&p);
        }
    }

    /// Stores a pronoun ID (e.g. `"sheher"`, `"hehim"`, `"theythem"`, or `"none"`) for a
    /// username and persists to disk if configured.
    pub fn set(&self, user_name: &str, pronoun_id: &str) {
        let key = normalize_pronoun_key(user_name);
        if key.is_empty() {
            return;
        }
        let mut pid = pronoun_id.trim().to_lowercase();
        if pid.is_empty() {
            pid = PRONOUN_NEGATIVE_SENTINEL.to_string();
        }
        let disk_path = {
            let mut st = self.inner.state.write();
            let now = (st.now_fn)().timestamp();
            st.entries.insert(
                key,
                PronounCacheEntry {
                    pronoun_id: pid,
                    updated_at: now,
                },
            );
            evict_locked(&mut st.entries);
            st.disk_path.clone()
        };

        if let Some(path) = disk_path {
            self.save_to_disk(&path);
        }
    }

    /// Returns the number of cached entries currently in memory.
    pub fn size(&self) -> usize {
        self.inner.state.read().entries.len()
    }

    /// Checks the in-memory pronoun cache for the chatter's preferred gender pool.
    /// On a miss (or expired entry), schedules a non-blocking background lookup against
    /// `api.pronouns.alejo.io` for Twitch/Kick handles and returns `(VoiceGender::Unknown, false)`.
    pub fn lookup_gender(&self, platform: &str, user_name: &str) -> (VoiceGender, bool) {
        let key = normalize_pronoun_key(user_name);
        if key.is_empty() {
            return (VoiceGender::Unknown, false);
        }

        let (entry_opt, now) = {
            let st = self.inner.state.read();
            (st.entries.get(&key).cloned(), (st.now_fn)())
        };

        if let Some(entry) = entry_opt {
            let ttl =
                if entry.pronoun_id.is_empty() || entry.pronoun_id == PRONOUN_NEGATIVE_SENTINEL {
                    Duration::days(NEGATIVE_PRONOUN_CACHE_TTL_DAYS)
                } else {
                    Duration::days(POSITIVE_PRONOUN_CACHE_TTL_DAYS)
                };
            if let Some(updated_at) = DateTime::from_timestamp(entry.updated_at, 0) {
                if now.signed_duration_since(updated_at) <= ttl {
                    if entry.pronoun_id.is_empty() || entry.pronoun_id == PRONOUN_NEGATIVE_SENTINEL
                    {
                        return (VoiceGender::Unknown, false);
                    }
                    let g = gender_from_pronoun_id(&entry.pronoun_id);
                    return (g, g != VoiceGender::Unknown);
                }
            }
        }

        let plat = platform.trim().to_lowercase();
        if (plat.is_empty() || plat == "twitch" || plat == "kick") && is_valid_pronoun_handle(&key)
        {
            self.schedule_lookup(key);
        }
        (VoiceGender::Unknown, false)
    }

    fn schedule_lookup(&self, key: String) {
        let (client, base_url) = {
            let mut st = self.inner.state.write();
            if cfg!(test) && !st.custom_client {
                return;
            }
            if st.in_flight.contains(&key) {
                return;
            }
            st.in_flight.insert(key.clone());
            (st.http_client.clone(), st.base_url.clone())
        };

        let cache = self.clone();
        std::thread::spawn(move || {
            struct InFlightGuard {
                cache: PronounCache,
                key: String,
            }
            impl Drop for InFlightGuard {
                fn drop(&mut self) {
                    self.cache.inner.state.write().in_flight.remove(&self.key);
                }
            }
            let _guard = InFlightGuard {
                cache: cache.clone(),
                key: key.clone(),
            };

            // Non-blocking concurrency limit check
            let prev = cache.inner.active_reqs.fetch_add(1, Ordering::AcqRel);
            if prev >= MAX_CONCURRENT_PRONOUN_REQS {
                cache.inner.active_reqs.fetch_sub(1, Ordering::AcqRel);
                return;
            }
            struct SemGuard<'a>(&'a AtomicUsize);
            impl Drop for SemGuard<'_> {
                fn drop(&mut self) {
                    self.0.fetch_sub(1, Ordering::AcqRel);
                }
            }
            let _sem = SemGuard(&cache.inner.active_reqs);

            let Ok(rt) = tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
            else {
                return;
            };
            if let Some(pronoun_id) = rt.block_on(fetch_alejo_pronoun(&client, &base_url, &key)) {
                cache.set(&key, &pronoun_id);
            }
        });
    }

    fn load_from_disk(&self, path: &Path) {
        let Ok(data) = std::fs::read(path) else {
            return;
        };
        let Ok(disk) = serde_json::from_slice::<PronounDiskFile>(&data) else {
            return;
        };
        if disk.entries.is_empty() {
            return;
        }
        let mut st = self.inner.state.write();
        for (k, v) in disk.entries {
            let norm = normalize_pronoun_key(&k);
            if !norm.is_empty() && !v.pronoun_id.is_empty() {
                st.entries.insert(norm, v);
            }
        }
        evict_locked(&mut st.entries);
    }

    fn save_to_disk(&self, path: &Path) {
        let _guard = self.inner.disk_lock.lock();
        let snapshot = self.inner.state.read().entries.clone();
        let disk = PronounDiskFile {
            version: 1,
            entries: snapshot,
        };
        let Ok(data) = serde_json::to_vec_pretty(&disk) else {
            return;
        };
        if let Some(parent) = path.parent() {
            if !parent.as_os_str().is_empty() && std::fs::create_dir_all(parent).is_err() {
                return;
            }
        }
        let mut tmp_name = path.as_os_str().to_os_string();
        tmp_name.push(".tmp");
        let tmp_path = PathBuf::from(tmp_name);
        if std::fs::write(&tmp_path, data).is_err() {
            return;
        }
        let _ = std::fs::rename(&tmp_path, path);
    }
}

fn normalize_pronoun_key(user_name: &str) -> String {
    user_name.trim().trim_start_matches('@').to_lowercase()
}

fn is_valid_pronoun_handle(handle: &str) -> bool {
    if handle.len() < 2 || handle.len() > 30 {
        return false;
    }
    handle
        .bytes()
        .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_')
}

async fn fetch_alejo_pronoun(
    client: &reqwest::Client,
    base_url: &str,
    login: &str,
) -> Option<String> {
    let endpoint = format!(
        "{}/{}",
        base_url.trim_end_matches('/'),
        urlencoding::encode(login)
    );
    let resp = client
        .get(&endpoint)
        .header("User-Agent", "TownCrier-Hearsay/1.0")
        .header("Accept", "application/json")
        .timeout(StdDuration::from_secs(3))
        .send()
        .await
        .ok()?;

    let status = resp.status();
    if status == reqwest::StatusCode::NOT_FOUND {
        return Some(PRONOUN_NEGATIVE_SENTINEL.to_string());
    }
    if status != reqwest::StatusCode::OK {
        return None;
    }

    let bytes = resp.bytes().await.ok()?;
    let limit = bytes.len().min(8192);
    let trimmed = std::str::from_utf8(&bytes[..limit]).ok()?.trim();
    if trimmed.is_empty() || trimmed == "[]" || trimmed == "null" {
        return Some(PRONOUN_NEGATIVE_SENTINEL.to_string());
    }

    if trimmed.starts_with('[') {
        if let Ok(arr) = serde_json::from_str::<Vec<AlejoPronounRecord>>(trimmed) {
            let Some(first) = arr.first() else {
                return Some(PRONOUN_NEGATIVE_SENTINEL.to_string());
            };
            if first.pronoun_id.trim().is_empty() {
                return Some(PRONOUN_NEGATIVE_SENTINEL.to_string());
            }
            return Some(combine_pronoun_ids(
                &first.pronoun_id,
                &first.alt_pronoun_id,
            ));
        }
    }

    if let Ok(obj) = serde_json::from_str::<AlejoPronounRecord>(trimmed) {
        if obj.pronoun_id.trim().is_empty() {
            return Some(PRONOUN_NEGATIVE_SENTINEL.to_string());
        }
        return Some(combine_pronoun_ids(&obj.pronoun_id, &obj.alt_pronoun_id));
    }

    Some(PRONOUN_NEGATIVE_SENTINEL.to_string())
}

fn combine_pronoun_ids(primary: &str, alt: &str) -> String {
    let p = primary.trim().to_lowercase();
    let a = alt.trim().to_lowercase();
    if p == "sheher" && a == "theythem" {
        return "shethey".to_string();
    }
    if p == "hehim" && a == "theythem" {
        return "hethey".to_string();
    }
    p
}

/// Maps an `api.pronouns.alejo.io` `pronoun_id` to a `VoiceGender`.
pub fn gender_from_pronoun_id(pronoun_id: &str) -> VoiceGender {
    match pronoun_id.trim().to_lowercase().as_str() {
        "sheher" | "shethey" | "fae" | "faefaer" | "vever" | "ziehir" => VoiceGender::Feminine,
        "hehim" | "hethey" | "heshe" => VoiceGender::Masculine,
        "theythem" | "shehe" | "itits" | "any" | "other" | "ask" | "avoid" | "xexem" | "eyem" => {
            VoiceGender::Neutral
        }
        _ => VoiceGender::Unknown,
    }
}

fn evict_locked(entries: &mut HashMap<String, PronounCacheEntry>) {
    if entries.len() <= MAX_PRONOUN_CACHE_ENTRIES {
        return;
    }
    let mut all: Vec<(String, i64)> = entries
        .iter()
        .map(|(k, v)| (k.clone(), v.updated_at))
        .collect();
    all.sort_by(|a, b| a.1.cmp(&b.1).then_with(|| a.0.cmp(&b.0)));
    let to_remove = entries.len() - MAX_PRONOUN_CACHE_ENTRIES;
    for (k, _) in all.into_iter().take(to_remove) {
        entries.remove(&k);
    }
}
