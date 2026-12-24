//! Error types for YouTube Live connector, parser, OAuth, actions, and moderation.

use thiserror::Error;

/// Unified error type returned by `tc-platform-youtube` operations.
#[derive(Debug, Error)]
pub enum YouTubeError {
    #[error("{0}")]
    InvalidInput(String),
    #[error("{0}")]
    NotLive(String),
    #[error("{0}")]
    NotConnected(String),
    #[error("{0}")]
    NotFound(String),
    #[error("{message}")]
    ApiHttp { status: u16, message: String },
    #[error("{0}")]
    OAuth(#[from] tc_oauth::OAuthError),
    #[error("{0}")]
    Secret(#[from] tc_secrets::SecretError),
    #[error("{0}")]
    Http(#[from] reqwest::Error),
    #[error("{0}")]
    Json(#[from] serde_json::Error),
    #[error("{0}")]
    Url(#[from] url::ParseError),
    #[error("{0}")]
    Other(String),
}
