//! Legacy named single-instance lock and window-matching helpers ported from
//! Go `internal/app/singleinstance.go` and `singleinstance_other.go`.

use std::collections::HashSet;
use std::fs::{File, OpenOptions};
use std::sync::{Arc, OnceLock};

use parking_lot::Mutex;
use thiserror::Error;

/// System-wide mutex identifier used to prevent duplicate TownCrier instances.
pub const DEFAULT_INSTANCE_MUTEX_NAME: &str = "TownCrier_SingleInstance_Mutex";

/// Errors returned by [`acquire_instance_lock`].
#[derive(Debug, Error)]
pub enum InstanceLockError {
    /// Another TownCrier process (or in-process lock holder) is already active.
    #[error("another instance of TownCrier is already running")]
    AlreadyRunning,
    /// Underlying filesystem error creating or opening the lock file.
    #[error(transparent)]
    Io(#[from] std::io::Error),
}

fn in_process_locks() -> &'static Mutex<HashSet<String>> {
    static LOCKS: OnceLock<Mutex<HashSet<String>>> = OnceLock::new();
    LOCKS.get_or_init(|| Mutex::new(HashSet::new()))
}

struct LockReleaseState {
    name: String,
    file: Option<File>,
    released: bool,
}

/// RAII handle holding a named single-instance lock. Releases on drop or [`InstanceLockGuard::release`].
pub struct InstanceLockGuard {
    state: Arc<Mutex<LockReleaseState>>,
}

impl InstanceLockGuard {
    /// Explicitly releases the lock immediately (idempotent).
    pub fn release(&self) {
        let mut st = self.state.lock();
        if st.released {
            return;
        }
        st.released = true;
        if let Some(f) = st.file.take() {
            let _ = f.unlock();
        }
        in_process_locks().lock().remove(&st.name);
    }
}

impl Drop for InstanceLockGuard {
    fn drop(&mut self) {
        self.release();
    }
}

/// Acquires a named single-instance lock for the current process using both an
/// in-process lock set and a cross-process exclusive file lock in `std::env::temp_dir()`.
pub fn acquire_instance_lock(name: &str) -> Result<InstanceLockGuard, InstanceLockError> {
    let key = {
        let trimmed = name.trim();
        if trimmed.is_empty() {
            DEFAULT_INSTANCE_MUTEX_NAME.to_string()
        } else {
            trimmed.to_string()
        }
    };

    {
        let mut locks = in_process_locks().lock();
        if !locks.insert(key.clone()) {
            return Err(InstanceLockError::AlreadyRunning);
        }
    }

    let safe_name: String = key
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || c == '_' || c == '-' {
                c
            } else {
                '_'
            }
        })
        .collect();
    let lock_path = std::env::temp_dir().join(format!("{safe_name}.lock"));

    let open_res = OpenOptions::new()
        .create(true)
        .read(true)
        .write(true)
        .truncate(false)
        .open(&lock_path);

    let file = match open_res {
        Ok(f) => f,
        Err(e) => {
            in_process_locks().lock().remove(&key);
            return Err(InstanceLockError::Io(e));
        }
    };

    if file.try_lock().is_err() {
        in_process_locks().lock().remove(&key);
        return Err(InstanceLockError::AlreadyRunning);
    }

    Ok(InstanceLockGuard {
        state: Arc::new(Mutex::new(LockReleaseState {
            name: key,
            file: Some(file),
            released: false,
        })),
    })
}

/// Returns `true` if `path` refers to `towncrier.exe` or `towncrier-core.exe`
/// (case-insensitive, supporting both `/` and `\` separators).
pub fn is_town_crier_exe_path(path: &str) -> bool {
    let mut trimmed = path.trim();
    if trimmed.is_empty() {
        return false;
    }
    if let Some(idx) = trimmed.rfind(['/', '\\']) {
        trimmed = &trimmed[idx + 1..];
    }
    let lower = trimmed.to_ascii_lowercase();
    lower == "towncrier.exe" || lower == "towncrier-core.exe"
}

/// Assigns a focus priority rank for candidate TownCrier top-level window titles.
pub fn town_crier_window_priority(title: &str) -> i32 {
    let trimmed = title.trim();
    if trimmed == "TownCrier" {
        return 3;
    }
    if !trimmed.starts_with("TownCrier ") {
        return 0;
    }
    let lower = trimmed.to_lowercase();
    if lower.contains(" — setup") || lower.contains(" — uninstall") {
        return 0;
    }
    if trimmed.contains("Streamer Neural TTS") {
        return 3;
    }
    if trimmed.contains("Launching") {
        return 2;
    }
    1
}

/// Focuses an existing TownCrier window when supported (no-op returning `false`
/// in pure-safe cross-platform builds).
pub fn focus_existing_instance() -> bool {
    false
}
