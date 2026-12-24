//! Error types for the `tc-queue` crate.

use thiserror::Error;

/// Errors returned by speech queue operations.
#[derive(Debug, Error)]
pub enum QueueError {
    /// Returned when attempting to enqueue onto a closed speech queue.
    #[error("speech queue is closed")]
    QueueClosed,
}

/// Errors returned by the opt-in Issue #21 frequency-gated audio cache.
#[derive(Debug, Error)]
pub enum AudioCacheError {
    /// Underlying filesystem I/O failure.
    #[error("audio cache I/O error at {path}: {source}")]
    Io {
        path: String,
        #[source]
        source: std::io::Error,
    },

    /// Corrupted or truncated disk cache entry.
    #[error("corrupted audio cache entry at {path}: {reason}")]
    Corrupt { path: String, reason: String },
}
