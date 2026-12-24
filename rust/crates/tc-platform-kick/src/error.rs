//! Unified error type for `tc-platform-kick`.

use tc_oauth::OAuthError;
use tc_secrets::SecretError;
use thiserror::Error;

use crate::parser::PusherError;

/// Errors returned by Kick connector, parser, OAuth, moderation, and channel action operations.
#[derive(Debug, Error)]
pub enum KickError {
    #[error("{0}")]
    Pusher(#[from] PusherError),

    #[error("{0}")]
    OAuth(#[from] OAuthError),

    #[error("secret store error: {0}")]
    Secret(#[from] SecretError),

    #[error("HTTP request failed: {0}")]
    Http(#[from] reqwest::Error),

    #[error("JSON error: {0}")]
    Json(#[from] serde_json::Error),

    #[error("invalid URL: {0}")]
    Url(#[from] url::ParseError),

    #[error("WebSocket error: {0}")]
    WebSocket(String),

    #[error("Kick API returned HTTP {status}: {body}")]
    ApiStatus { status: u16, body: String },

    #[error("IO error: {0}")]
    Io(#[from] std::io::Error),

    #[error("{0}")]
    Other(String),
}
