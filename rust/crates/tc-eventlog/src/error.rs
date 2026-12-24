//! Error types for `tc-eventlog`.

use thiserror::Error;

/// Errors returned by event log backends and manager operations.
#[derive(Debug, Error)]
pub enum EventLogError {
    #[error("event log entry not found")]
    EntryNotFound,
    #[error("sqlite backend is closed")]
    BackendClosed,
    #[error("sqlite error: {0}")]
    Sqlite(#[from] rusqlite::Error),
    #[error("io error: {0}")]
    Io(#[from] std::io::Error),
    #[error("json error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("{0}")]
    Other(String),
}

pub type Result<T> = std::result::Result<T, EventLogError>;
