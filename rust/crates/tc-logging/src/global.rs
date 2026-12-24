//! Process-wide TownCrier logger wrapper matching Go package `internal/logging`.

use crate::manager::AppLogger;
use crate::rotating::LogError;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::OnceLock;

static APP_LOGGER: OnceLock<AppLogger> = OnceLock::new();

fn app_logger() -> &'static AppLogger {
    APP_LOGGER.get_or_init(|| AppLogger::new("com.github.mrpoundsign.towncrier", "towncrier.log"))
}

/// Initializes application logging to a persistent rotating log file and stderr
/// without creating a CWD mirror file.
pub fn init(custom_path: Option<&Path>) -> Result<PathBuf, LogError> {
    app_logger().init(custom_path)
}

/// Initializes application logging and, when `mirror_cwd` is `true`, also mirrors
/// rotating logs to `towncrier.log` in the current working directory.
pub fn init_with_mirror(custom_path: Option<&Path>, mirror_cwd: bool) -> Result<PathBuf, LogError> {
    app_logger().init_with_mirror(custom_path, mirror_cwd)
}

/// Returns the currently active persistent log file path, or the default path if uninitialized.
pub fn log_path() -> PathBuf {
    app_logger().log_path()
}

/// Writes a timestamped log message to the active application logger.
pub fn log_message(msg: &str) {
    app_logger().write_message(msg);
}

/// Flushes buffered writes and reads up to the final `max_bytes` of `path`
/// (or [`log_path`] if `None`/empty). When the file exceeds `max_bytes`, discards any
/// partial leading line and returns `truncated = true`.
pub fn read_tail(path: Option<&Path>, max_bytes: u64) -> io::Result<(String, bool)> {
    app_logger().read_tail(path, max_bytes)
}

/// Returns rotated backup file paths for `path` (or [`log_path`] if `None`/empty),
/// ordered newest-first.
pub fn backup_log_files(path: Option<&Path>) -> Vec<PathBuf> {
    app_logger().backup_log_files(path)
}

/// Flushes pending buffered log writes to disk.
pub fn sync() {
    app_logger().sync();
}

/// Blocks until any background log compression and pruning completes.
pub fn wait() {
    app_logger().wait();
}

/// Flushes, closes, and waits for background rotation tasks on the active log file(s).
pub fn close() {
    app_logger().close();
}

/// Runs `f`, catching panics, writing a full stack trace to the log file, flushing the log,
/// and optionally re-panicking.
pub fn recover_and_log<F, R>(context: &str, rethrow: bool, f: F) -> Option<R>
where
    F: FnOnce() -> R,
{
    app_logger().recover_and_log(context, rethrow, f)
}

/// Runs `f`, catching panics, writing a full stack trace to the log file, closing the log,
/// and exiting with code 1.
pub fn recover_and_exit<F, R>(context: &str, f: F) -> R
where
    F: FnOnce() -> R,
{
    app_logger().recover_and_exit(context, f)
}
