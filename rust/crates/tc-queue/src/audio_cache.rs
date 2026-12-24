//! Opt-in frequency-gated L1 (RAM LRU) + L2 (disk) audio cache (Issue #21).
//!
//! Note: Go `pkg/queue/queue.go` does not implement an audio cache directly;
//! this module provides an opt-in cache (`Queue::set_audio_cache`) matching the
//! Issue #21 design: one-off chat messages are never cached in RAM or on disk,
//! and phrases are promoted once seen `promote_threshold` times (default `2`)
//! or immediately when marked as alert templates.

use std::collections::{HashMap, HashSet};
use std::fs::{self, File};
use std::io::{Read, Write};
use std::num::NonZeroUsize;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use std::time::SystemTime;

use lru::LruCache;
use parking_lot::Mutex;
use sha2::{Digest, Sha256};

use crate::error::AudioCacheError;

const CACHE_FILE_MAGIC: &[u8; 4] = b"TCA1";
const CACHE_FILE_EXT: &str = "tca";
const HEADER_LEN: usize = 4 + 4 + 4; // magic (4) + sample_rate u32 (4) + sample_count u32 (4)
const DEFAULT_PROMOTE_THRESHOLD: usize = 2;
const DEFAULT_MAX_RAM_ENTRIES: usize = 128;
const DEFAULT_MAX_DISK_BYTES: u64 = 64 * 1024 * 1024; // 64 MiB

/// Configuration for [`AudioCache`].
#[derive(Debug, Clone)]
pub struct AudioCacheConfig {
    /// Directory storing promoted `.tca` audio files.
    pub cache_dir: PathBuf,
    /// Minimum number of sightings before a non-alert phrase is promoted (`>= 1`, default `2`).
    pub promote_threshold: usize,
    /// Maximum number of entries retained in the L1 in-memory LRU cache (default `128`).
    pub max_ram_entries: usize,
    /// Maximum total disk size in bytes for L2 `.tca` files (default `64 MiB`).
    pub max_disk_bytes: u64,
}

impl Default for AudioCacheConfig {
    fn default() -> Self {
        Self {
            cache_dir: PathBuf::new(),
            promote_threshold: DEFAULT_PROMOTE_THRESHOLD,
            max_ram_entries: DEFAULT_MAX_RAM_ENTRIES,
            max_disk_bytes: DEFAULT_MAX_DISK_BYTES,
        }
    }
}

/// Deterministic SHA-256 hex digest identifying a synthesized audio payload.
#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub struct AudioCacheKey(String);

impl AudioCacheKey {
    /// Computes a cache key from voice ID, synthesis speed, normalized text, and model tag.
    pub fn new(voice_id: &str, speed: f32, text: &str, model_tag: &str) -> Self {
        let mut hasher = Sha256::new();
        hasher.update(voice_id.trim().to_ascii_lowercase().as_bytes());
        hasher.update(b"\0");
        // Normalize -0.0 to +0.0 before hashing bits.
        let norm_speed = if speed == 0.0 { 0.0_f32 } else { speed };
        hasher.update(norm_speed.to_bits().to_le_bytes());
        hasher.update(b"\0");
        hasher.update(model_tag.trim().to_ascii_lowercase().as_bytes());
        hasher.update(b"\0");
        hasher.update(text.trim().as_bytes());
        Self(hex::encode(hasher.finalize()))
    }

    /// Returns the lowercase hexadecimal SHA-256 digest.
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

/// A cached audio buffer returned by [`AudioCache::get`].
#[derive(Debug, Clone)]
pub struct CachedAudio {
    pub samples: Arc<[f32]>,
    pub sample_rate: u32,
    pub hits: usize,
    pub promoted_to_disk: bool,
}

/// Snapshot of L1/L2 cache occupancy and counters.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct AudioCacheStats {
    pub ram_entries: usize,
    pub disk_entries: usize,
    pub disk_bytes: u64,
    pub tracked_keys: usize,
    pub total_hits: u64,
    pub total_misses: u64,
    pub promotions: u64,
}

struct RamEntry {
    samples: Arc<[f32]>,
    sample_rate: u32,
    promoted_to_disk: bool,
}

static TMP_FILE_SEQ: AtomicU64 = AtomicU64::new(0);

struct CacheState {
    ram: LruCache<AudioCacheKey, RamEntry>,
    counts: HashMap<AudioCacheKey, usize>,
    promoted_keys: HashSet<AudioCacheKey>,
    total_hits: u64,
    total_misses: u64,
    promotions: u64,
}

/// Thread-safe frequency-gated L1/L2 audio cache.
pub struct AudioCache {
    cache_dir: PathBuf,
    promote_threshold: usize,
    max_disk_bytes: u64,
    state: Mutex<CacheState>,
}

impl AudioCache {
    /// Creates or opens an [`AudioCache`] backed by `cfg.cache_dir`.
    pub fn new(cfg: AudioCacheConfig) -> Result<Self, AudioCacheError> {
        if !cfg.cache_dir.as_os_str().is_empty() {
            fs::create_dir_all(&cfg.cache_dir).map_err(|source| AudioCacheError::Io {
                path: cfg.cache_dir.display().to_string(),
                source,
            })?;
        }
        let max_ram = NonZeroUsize::new(cfg.max_ram_entries.max(1)).expect("non-zero");
        let promote_threshold = cfg.promote_threshold.max(1);
        Ok(Self {
            cache_dir: cfg.cache_dir,
            promote_threshold,
            max_disk_bytes: cfg.max_disk_bytes,
            state: Mutex::new(CacheState {
                ram: LruCache::new(max_ram),
                counts: HashMap::new(),
                promoted_keys: HashSet::new(),
                total_hits: 0,
                total_misses: 0,
                promotions: 0,
            }),
        })
    }

    /// Looks up a previously promoted entry in L1 RAM or L2 disk.
    pub fn get(
        &self,
        voice_id: &str,
        speed: f32,
        text: &str,
        model_tag: &str,
    ) -> Option<CachedAudio> {
        let key = AudioCacheKey::new(voice_id, speed, text, model_tag);
        self.get_by_key(&key)
    }

    /// Looks up a previously promoted entry by precomputed [`AudioCacheKey`].
    pub fn get_by_key(&self, key: &AudioCacheKey) -> Option<CachedAudio> {
        {
            let mut st = self.state.lock();
            if let Some(entry) = st.ram.get(key) {
                let samples = Arc::clone(&entry.samples);
                let sample_rate = entry.sample_rate;
                let promoted_to_disk = entry.promoted_to_disk;
                st.total_hits += 1;
                let hits = st.counts.get(key).copied().unwrap_or(1);
                return Some(CachedAudio {
                    samples,
                    sample_rate,
                    hits,
                    promoted_to_disk,
                });
            }
        }

        // Try L2 disk outside the lock.
        let path = self.entry_path(key);
        if path.is_file() {
            if let Ok((samples, sample_rate)) = read_cache_file(&path) {
                let samples_arc: Arc<[f32]> = Arc::from(samples);
                let mut st = self.state.lock();
                st.ram.put(
                    key.clone(),
                    RamEntry {
                        samples: Arc::clone(&samples_arc),
                        sample_rate,
                        promoted_to_disk: true,
                    },
                );
                st.total_hits += 1;
                let hits = st.counts.get(key).copied().unwrap_or(1);
                return Some(CachedAudio {
                    samples: samples_arc,
                    sample_rate,
                    hits,
                    promoted_to_disk: true,
                });
            }
        }

        self.state.lock().total_misses += 1;
        None
    }

    /// Increments the frequency counter for the key and promotes the audio to L1 RAM + L2 disk
    /// only when `count >= promote_threshold` or `is_alert_template` is `true`.
    ///
    /// Returns `Ok(true)` if the entry was promoted/stored, or `Ok(false)` if it was kept
    /// uncached as a one-off.
    #[allow(clippy::too_many_arguments)]
    pub fn record_and_maybe_store(
        &self,
        voice_id: &str,
        speed: f32,
        text: &str,
        model_tag: &str,
        samples: &[f32],
        sample_rate: u32,
        is_alert_template: bool,
    ) -> Result<bool, AudioCacheError> {
        if samples.is_empty() || sample_rate == 0 || text.trim().is_empty() {
            return Ok(false);
        }
        let key = AudioCacheKey::new(voice_id, speed, text, model_tag);
        let (should_promote, already_promoted) = {
            let mut st = self.state.lock();
            let count = st.counts.entry(key.clone()).or_insert(0);
            *count += 1;
            let current = *count;
            let in_ram = st.ram.peek(&key).is_some_and(|e| e.promoted_to_disk);
            (
                is_alert_template || current >= self.promote_threshold,
                in_ram,
            )
        };

        if !should_promote {
            return Ok(false);
        }

        let path = self.entry_path(&key);
        let exists_on_disk = already_promoted || path.is_file();
        if !exists_on_disk {
            if !self.cache_dir.as_os_str().is_empty() {
                write_cache_file_atomic(&path, samples, sample_rate)?;
                self.enforce_disk_budget()?;
            }
            let mut st = self.state.lock();
            if st.promoted_keys.insert(key.clone()) {
                st.promotions += 1;
            }
            st.ram.put(
                key,
                RamEntry {
                    samples: Arc::from(samples),
                    sample_rate,
                    promoted_to_disk: true,
                },
            );
            return Ok(true);
        }

        // Ensure RAM stays warm when already on disk.
        let mut st = self.state.lock();
        if st.ram.peek(&key).is_none() {
            st.ram.put(
                key,
                RamEntry {
                    samples: Arc::from(samples),
                    sample_rate,
                    promoted_to_disk: true,
                },
            );
        }
        Ok(true)
    }

    /// Removes all entries from L1 RAM, frequency counters, and L2 disk.
    pub fn clear(&self) -> Result<(), AudioCacheError> {
        {
            let mut st = self.state.lock();
            st.ram.clear();
            st.counts.clear();
            st.promoted_keys.clear();
        }
        if self.cache_dir.as_os_str().is_empty() || !self.cache_dir.exists() {
            return Ok(());
        }
        let entries = fs::read_dir(&self.cache_dir).map_err(|source| AudioCacheError::Io {
            path: self.cache_dir.display().to_string(),
            source,
        })?;
        for entry in entries.flatten() {
            let p = entry.path();
            if p.extension().and_then(|e| e.to_str()) == Some(CACHE_FILE_EXT) {
                fs::remove_file(&p).map_err(|source| AudioCacheError::Io {
                    path: p.display().to_string(),
                    source,
                })?;
            }
        }
        Ok(())
    }

    /// Returns a snapshot of cache occupancy and hit/miss/promotion counters.
    pub fn stats(&self) -> AudioCacheStats {
        let (ram_entries, tracked_keys, total_hits, total_misses, promotions) = {
            let st = self.state.lock();
            (
                st.ram.len(),
                st.counts.len(),
                st.total_hits,
                st.total_misses,
                st.promotions,
            )
        };
        let (disk_entries, disk_bytes) = scan_disk_entries(&self.cache_dir);
        AudioCacheStats {
            ram_entries,
            disk_entries,
            disk_bytes,
            tracked_keys,
            total_hits,
            total_misses,
            promotions,
        }
    }

    fn entry_path(&self, key: &AudioCacheKey) -> PathBuf {
        self.cache_dir
            .join(format!("{}.{}", key.as_str(), CACHE_FILE_EXT))
    }

    fn enforce_disk_budget(&self) -> Result<(), AudioCacheError> {
        if self.max_disk_bytes == 0 || self.cache_dir.as_os_str().is_empty() {
            return Ok(());
        }
        let dir_entries = fs::read_dir(&self.cache_dir).map_err(|source| AudioCacheError::Io {
            path: self.cache_dir.display().to_string(),
            source,
        })?;
        let mut files: Vec<(PathBuf, u64, SystemTime)> = Vec::new();
        let mut total_bytes = 0_u64;
        for entry in dir_entries.flatten() {
            let path = entry.path();
            if path.extension().and_then(|e| e.to_str()) != Some(CACHE_FILE_EXT) {
                continue;
            }
            if let Ok(meta) = entry.metadata() {
                if meta.is_file() {
                    let len = meta.len();
                    let modified = meta.modified().unwrap_or(SystemTime::UNIX_EPOCH);
                    total_bytes += len;
                    files.push((path, len, modified));
                }
            }
        }
        if total_bytes <= self.max_disk_bytes {
            return Ok(());
        }
        files.sort_by_key(|(_, _, mtime)| *mtime);
        for (path, len, _) in files {
            if total_bytes <= self.max_disk_bytes {
                break;
            }
            if fs::remove_file(&path).is_ok() {
                total_bytes = total_bytes.saturating_sub(len);
            }
        }
        Ok(())
    }
}

fn scan_disk_entries(dir: &Path) -> (usize, u64) {
    if dir.as_os_str().is_empty() || !dir.exists() {
        return (0, 0);
    }
    let Ok(entries) = fs::read_dir(dir) else {
        return (0, 0);
    };
    let mut count = 0usize;
    let mut bytes = 0u64;
    for entry in entries.flatten() {
        let p = entry.path();
        if p.extension().and_then(|e| e.to_str()) != Some(CACHE_FILE_EXT) {
            continue;
        }
        if let Ok(meta) = entry.metadata() {
            if meta.is_file() {
                count += 1;
                bytes += meta.len();
            }
        }
    }
    (count, bytes)
}

fn write_cache_file_atomic(
    path: &Path,
    samples: &[f32],
    sample_rate: u32,
) -> Result<(), AudioCacheError> {
    let sample_count = u32::try_from(samples.len()).map_err(|_| AudioCacheError::Corrupt {
        path: path.display().to_string(),
        reason: "sample count exceeds u32::MAX".to_string(),
    })?;
    let seq = TMP_FILE_SEQ.fetch_add(1, Ordering::Relaxed);
    let tmp_name = format!(
        "{}.{}.{}.tmp",
        path.file_name().and_then(|n| n.to_str()).unwrap_or("entry"),
        std::process::id(),
        seq
    );
    let tmp_path = path.with_file_name(tmp_name);

    let mut file = File::create(&tmp_path).map_err(|source| AudioCacheError::Io {
        path: tmp_path.display().to_string(),
        source,
    })?;

    let mut bytes = Vec::with_capacity(HEADER_LEN + samples.len() * 4);
    bytes.extend_from_slice(CACHE_FILE_MAGIC);
    bytes.extend_from_slice(&sample_rate.to_le_bytes());
    bytes.extend_from_slice(&sample_count.to_le_bytes());
    for &s in samples {
        bytes.extend_from_slice(&s.to_le_bytes());
    }

    let write_res = file.write_all(&bytes).and_then(|()| file.sync_all());
    drop(file);
    if let Err(source) = write_res {
        let _ = fs::remove_file(&tmp_path);
        return Err(AudioCacheError::Io {
            path: tmp_path.display().to_string(),
            source,
        });
    }

    fs::rename(&tmp_path, path).map_err(|source| {
        let _ = fs::remove_file(&tmp_path);
        AudioCacheError::Io {
            path: path.display().to_string(),
            source,
        }
    })
}

fn read_cache_file(path: &Path) -> Result<(Vec<f32>, u32), AudioCacheError> {
    let mut data = Vec::new();
    File::open(path)
        .and_then(|mut f| f.read_to_end(&mut data))
        .map_err(|source| AudioCacheError::Io {
            path: path.display().to_string(),
            source,
        })?;
    if data.len() < HEADER_LEN {
        return Err(AudioCacheError::Corrupt {
            path: path.display().to_string(),
            reason: "file shorter than header".to_string(),
        });
    }
    if &data[0..4] != CACHE_FILE_MAGIC {
        return Err(AudioCacheError::Corrupt {
            path: path.display().to_string(),
            reason: "invalid magic header".to_string(),
        });
    }
    let sample_rate = u32::from_le_bytes([data[4], data[5], data[6], data[7]]);
    let sample_count = u32::from_le_bytes([data[8], data[9], data[10], data[11]]) as usize;
    let expected_len = HEADER_LEN + sample_count * 4;
    if data.len() != expected_len {
        return Err(AudioCacheError::Corrupt {
            path: path.display().to_string(),
            reason: format!("expected {expected_len} bytes, got {}", data.len()),
        });
    }
    let mut samples = Vec::with_capacity(sample_count);
    for chunk in data[HEADER_LEN..].as_chunks::<4>().0 {
        samples.push(f32::from_le_bytes(*chunk));
    }
    Ok((samples, sample_rate))
}
