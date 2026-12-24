//! Windows named mutex helper (`CreateMutexW` / `CloseHandle`).
//!
//! All `unsafe` FFI calls for `tc-singleinstance` are strictly confined to this module.

use std::ffi::OsStr;
use std::os::windows::ffi::OsStrExt;
use std::path::Path;
use std::ptr;

use sha2::{Digest, Sha256};
use windows_sys::Win32::Foundation::{CloseHandle, GetLastError, ERROR_ALREADY_EXISTS, HANDLE};
use windows_sys::Win32::System::Threading::CreateMutexW;

use crate::SingleInstanceError;

/// Owns a Windows named mutex handle and closes it on drop.
pub(crate) struct NamedMutex(HANDLE);

// SAFETY: A named Win32 mutex handle created without thread-specific ownership
// may be closed from any thread via `CloseHandle`.
unsafe impl Send for NamedMutex {}
unsafe impl Sync for NamedMutex {}

impl Drop for NamedMutex {
    fn drop(&mut self) {
        if !self.0.is_null() {
            // SAFETY: `self.0` is a valid owned handle returned by `CreateMutexW`.
            unsafe {
                CloseHandle(self.0);
            }
            self.0 = ptr::null_mut();
        }
    }
}

/// Computes a deterministic per-directory Windows mutex name in the `Local\` namespace.
pub(crate) fn compute_mutex_name(dir: &Path) -> String {
    let normalized = std::fs::canonicalize(dir)
        .unwrap_or_else(|_| dir.to_path_buf())
        .to_string_lossy()
        .to_lowercase();
    let digest = Sha256::digest(normalized.as_bytes());
    format!("Local\\TownCrier.{}", hex::encode(digest))
}

/// Attempts to create or open the per-directory named mutex.
/// Returns `Ok(Some(mutex))` if this process created it, or `Ok(None)` if it already exists.
pub(crate) fn try_acquire_named_mutex(
    dir: &Path,
) -> Result<Option<NamedMutex>, SingleInstanceError> {
    let name = compute_mutex_name(dir);
    let wide: Vec<u16> = OsStr::new(&name)
        .encode_wide()
        .chain(std::iter::once(0))
        .collect();

    // SAFETY: `wide` is NUL-terminated and valid for the duration of the call.
    let handle = unsafe { CreateMutexW(ptr::null(), 0, wide.as_ptr()) };
    if handle.is_null() {
        // SAFETY: Called immediately after `CreateMutexW` returned NULL.
        let code = unsafe { GetLastError() };
        return Err(SingleInstanceError::NamedMutex(format!(
            "CreateMutexW failed with Win32 error {code}"
        )));
    }

    // SAFETY: Called immediately after `CreateMutexW` succeeded.
    let last_err = unsafe { GetLastError() };
    if last_err == ERROR_ALREADY_EXISTS {
        // SAFETY: Handle is valid and owned by this call; release immediately.
        unsafe {
            CloseHandle(handle);
        }
        return Ok(None);
    }

    Ok(Some(NamedMutex(handle)))
}

/// Permits the primary instance process to bring its window to the foreground.
pub(crate) fn allow_set_foreground(pid: u32) {
    if pid != 0 {
        // SAFETY: `AllowSetForegroundWindow` takes a plain PID value with no pointers.
        unsafe {
            windows_sys::Win32::UI::WindowsAndMessaging::AllowSetForegroundWindow(pid);
        }
    }
}
