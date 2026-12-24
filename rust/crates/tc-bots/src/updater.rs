//! Versioned known-bots JSON update validation and atomic cache persistence.
//!
//! Ported from Go `pkg/bots/updater.go`.
//!
//! `tc-bots` intentionally stays synchronous without HTTP/TLS dependencies (`reqwest`/`tokio`).
//! Callers fetch bytes using their own HTTP client with [`DEFAULT_KNOWN_BOTS_URL`] and
//! [`BOT_UPDATER_USER_AGENT`], and pass them through [`Matcher::check_and_update_with`] or
//! [`Matcher::apply_update_json`].

use std::fmt;
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};

use crate::matcher::{parse_known_bots_json, Matcher};

/// Canonical raw GitHub URL for TownCrier's `known_bots.json`.
pub const DEFAULT_KNOWN_BOTS_URL: &str =
    "https://raw.githubusercontent.com/mrpoundsign/TownCrier/main/pkg/bots/known_bots.json";

/// HTTP `User-Agent` header sent when fetching remote known-bots updates.
pub const BOT_UPDATER_USER_AGENT: &str = "TownCrier-BotUpdater";

/// Maximum allowed known-bots payload size in bytes (2 MiB safety cap).
pub const MAX_KNOWN_BOTS_BYTES: usize = 2 << 20;

static TMP_COUNTER: AtomicU64 = AtomicU64::new(0);

/// Error returned by [`Matcher::check_and_update_with`] or [`Matcher::apply_update_json`].
///
/// Mirrors Go's `(updated bool, version int, err error)` contract: if persisting to disk
/// fails after the in-memory list has already been upgraded, `updated` is `true` and
/// `version` reflects the newly activated version.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UpdateError {
    pub updated: bool,
    pub version: i32,
    pub message: String,
}

impl UpdateError {
    fn new(updated: bool, version: i32, message: impl Into<String>) -> Self {
        Self {
            updated,
            version,
            message: message.into(),
        }
    }
}

impl fmt::Display for UpdateError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for UpdateError {}

fn is_non_empty_path(path: Option<&Path>) -> Option<&Path> {
    path.filter(|p| !p.as_os_str().is_empty() && p.to_str().is_none_or(|s| !s.trim().is_empty()))
}

impl Matcher {
    /// Fetches the latest `known_bots.json` from `url` (defaulting to
    /// [`DEFAULT_KNOWN_BOTS_URL`] when empty/whitespace) using caller-supplied `fetch`,
    /// then validates, activates if newer, and atomically persists to `cache_path`.
    pub fn check_and_update_with<F, E>(
        &self,
        url: &str,
        cache_path: Option<&Path>,
        fetch: F,
    ) -> Result<(bool, i32), UpdateError>
    where
        F: FnOnce(&str) -> Result<Vec<u8>, E>,
        E: fmt::Display,
    {
        let resolved_url = if url.trim().is_empty() {
            DEFAULT_KNOWN_BOTS_URL
        } else {
            url
        };

        let body = fetch(resolved_url).map_err(|err| {
            UpdateError::new(false, self.version(), format!("fetch known bots: {err}"))
        })?;

        self.apply_update_json(&body, cache_path)
    }

    /// Validates a downloaded `known_bots.json` payload, swaps it into memory if its
    /// version is strictly newer than the active version, and persists atomically to
    /// `cache_path` (including backfilling the cache when `version == current_version`
    /// and `version > cached_version`).
    pub fn apply_update_json(
        &self,
        body: &[u8],
        cache_path: Option<&Path>,
    ) -> Result<(bool, i32), UpdateError> {
        if body.len() > MAX_KNOWN_BOTS_BYTES {
            return Err(UpdateError::new(
                false,
                self.version(),
                format!("known bots response exceeds {MAX_KNOWN_BOTS_BYTES} byte limit"),
            ));
        }

        let (ver, global, by_platform) = parse_known_bots_json(body)
            .map_err(|err| UpdateError::new(false, self.version(), err.to_string()))?;

        let cache = is_non_empty_path(cache_path);
        let _persist_guard = self.persist_mu.lock();

        let (cur_ver, cached_ver) = {
            let mut st = self.state.write();
            let cur_ver = st.version;
            let cached_ver = st.cached_version;
            if ver <= cur_ver {
                (cur_ver, cached_ver)
            } else {
                st.version = ver;
                st.global_known = global;
                st.known_by_platform = by_platform;
                // Release write lock before disk I/O below.
                return self.persist_after_swap(st, ver, body, cache);
            }
        };

        if ver == cur_ver && ver > cached_ver {
            if let Some(path) = cache {
                write_atomic_file(path, body).map_err(|err| {
                    UpdateError::new(
                        false,
                        cur_ver,
                        format!("failed to persist active list to cache: {err}"),
                    )
                })?;
                let mut st = self.state.write();
                if ver > st.cached_version {
                    st.cached_version = ver;
                }
            }
        }

        Ok((false, cur_ver))
    }

    fn persist_after_swap(
        &self,
        st: parking_lot::RwLockWriteGuard<'_, crate::matcher::MatcherState>,
        ver: i32,
        body: &[u8],
        cache: Option<&Path>,
    ) -> Result<(bool, i32), UpdateError> {
        drop(st);
        if let Some(path) = cache {
            write_atomic_file(path, body).map_err(|err| {
                UpdateError::new(
                    true,
                    ver,
                    format!("updated in memory but failed to write cache: {err}"),
                )
            })?;
            let mut st = self.state.write();
            if ver > st.cached_version {
                st.cached_version = ver;
            }
        }
        Ok((true, ver))
    }
}

struct TempFileGuard {
    path: PathBuf,
    cleanup: bool,
}

impl Drop for TempFileGuard {
    fn drop(&mut self) {
        if self.cleanup {
            let _ = fs::remove_file(&self.path);
        }
    }
}

fn write_atomic_file(path: &Path, data: &[u8]) -> std::io::Result<()> {
    let dir = match path.parent() {
        Some(p) if !p.as_os_str().is_empty() => p,
        _ => Path::new("."),
    };
    fs::create_dir_all(dir)?;

    let pid = std::process::id();
    let (mut file, tmp_path) = loop {
        let seq = TMP_COUNTER.fetch_add(1, Ordering::Relaxed);
        let candidate = dir.join(format!("known_bots_{pid}_{seq}.tmp"));
        match OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&candidate)
        {
            Ok(f) => break (f, candidate),
            Err(err) if err.kind() == std::io::ErrorKind::AlreadyExists => continue,
            Err(err) => return Err(err),
        }
    };

    let mut guard = TempFileGuard {
        path: tmp_path,
        cleanup: true,
    };

    file.write_all(data)?;
    file.flush()?;
    drop(file);

    fs::rename(&guard.path, path)?;
    guard.cleanup = false;
    Ok(())
}
