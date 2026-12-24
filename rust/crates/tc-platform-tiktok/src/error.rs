//! Error types for the TikTok Live connector and WebCast client.

use thiserror::Error;

/// Errors returned by TikTok Live discovery, WebCast decoding, and connector operations.
#[derive(Debug, Clone, Error, PartialEq, Eq)]
pub enum TikTokError {
    #[error("livestream is not currently live")]
    StreamNotLive,

    #[error("user might be offline, Room ID not found")]
    UserOffline,

    #[error("livestream has ended")]
    LiveHasEnded,

    #[error("user not found")]
    UserNotFound,

    #[error("TikTok user not found: {0}")]
    HttpUserNotFound(String),

    #[error("you have exceeded the rate limit, please wait a few min")]
    RateLimitExceeded,

    #[error("your IP or country might be blocked by TikTok or Signer service")]
    IpBlockedOrBanned,

    #[error("captcha detected, unable to proceed")]
    Captcha,

    #[error("empty TikTok username")]
    EmptyUsername,

    #[error("chat message cannot be empty")]
    EmptyMessage,

    #[error("tiktok outbound chat bridge is not configured")]
    OutboundNotConfigured,

    #[error("failed to decode WebCast payload: {0}")]
    Decode(String),

    #[error("HTTP request failed: {0}")]
    Http(String),

    #[error("WebSocket error: {0}")]
    WebSocket(String),

    #[error("{0}")]
    Other(String),
}
