//! Error types for `tc-config`.

use thiserror::Error;

/// Errors returned by configuration loading, saving, validation, and backup operations.
#[derive(Debug, Error)]
pub enum ConfigError {
    #[error("{0}")]
    InvalidInput(String),

    #[error("{0}")]
    TestIsolation(String),

    #[error("{0}: {1}")]
    Io(String, #[source] std::io::Error),

    #[error("{0}: {1}")]
    Json(String, #[source] serde_json::Error),

    #[error("{0}")]
    UnsupportedFormat(String),

    #[error("user config directory could not be resolved")]
    MissingConfigDir,
}

pub type Result<T> = std::result::Result<T, ConfigError>;
