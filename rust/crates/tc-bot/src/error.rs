//! Error types for the TownCrier bot automation engine.

use thiserror::Error;

/// Errors returned by `tc-bot` operations.
#[derive(Debug, Error)]
pub enum BotError {
    /// SQLite persistence or schema error.
    #[error("bot store sqlite error: {0}")]
    Sqlite(#[from] rusqlite::Error),

    /// Filesystem I/O error.
    #[error("bot io error: {0}")]
    Io(#[from] std::io::Error),

    /// Invalid input or configuration argument.
    #[error("{0}")]
    InvalidInput(String),

    /// Attempted to access a closed store or engine.
    #[error("{0}")]
    Closed(String),

    /// Requested bot action, command, or resource was not found.
    #[error("{0}")]
    NotFound(String),

    /// Refused operation due to security boundary (e.g., test temp dir guard, SSRF, path escape).
    #[error("{0}")]
    Security(String),

    /// Error returned by a host bridge callback.
    #[error("{0}")]
    Bridge(String),

    /// OBS WebSocket v5 client error.
    #[error("obs error: {0}")]
    Obs(#[from] tc_obs::ObsError),

    /// HTTP client error.
    #[error("http error: {0}")]
    Http(#[from] reqwest::Error),
}

pub type BotResult<T> = Result<T, BotError>;
