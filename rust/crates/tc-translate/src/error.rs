//! Error types for `tc-translate`.

use thiserror::Error;

/// Errors returned by translation providers, prompt loading, and cache operations.
#[derive(Debug, Error)]
pub enum TranslateError {
    /// Non-transient quota exhaustion or authentication error that should immediately
    /// place the provider node into maximum (1 hour) backoff.
    #[error("hard quota or auth error\n{0}")]
    HardQuotaOrAuth(String),

    /// General translation error.
    #[error("{0}")]
    Other(String),

    /// I/O failure.
    #[error("io error: {0}")]
    Io(#[from] std::io::Error),
}

impl TranslateError {
    /// Creates a general error from a displayable message.
    pub fn other(msg: impl Into<String>) -> Self {
        Self::Other(msg.into())
    }

    /// Marks an error as a hard quota or authentication failure.
    pub fn hard_quota_or_auth(msg: impl Into<String>) -> Self {
        Self::HardQuotaOrAuth(msg.into())
    }

    /// Reports whether this error represents a hard quota or authentication failure.
    pub fn is_hard_quota_or_auth(&self) -> bool {
        matches!(self, Self::HardQuotaOrAuth(_))
    }

    /// Returns the clean, user-facing error message without sentinel prefixes.
    pub fn clean_message(&self) -> String {
        match self {
            Self::HardQuotaOrAuth(msg) => msg.trim().to_string(),
            Self::Other(msg) => msg.trim().to_string(),
            Self::Io(err) => err.to_string(),
        }
    }
}
