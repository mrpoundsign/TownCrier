//! Error types for the OBS WebSocket v5 client.

use thiserror::Error;

/// Errors returned by [`crate::Client`] operations.
#[derive(Debug, Error)]
pub enum ObsError {
    /// No authenticated WebSocket session is currently active.
    #[error("OBS is not connected")]
    NotConnected,

    /// The connection was closed while a request or handshake was in progress.
    #[error("OBS connection closed: {0}")]
    ConnectionClosed(String),

    /// A required input parameter was empty or invalid.
    #[error("{0}")]
    InvalidInput(String),

    /// Invalid JSON was supplied for a custom request payload.
    #[error("invalid OBS requestData JSON: {0}")]
    InvalidJson(#[from] serde_json::Error),

    /// Failed to establish the WebSocket connection or complete the upgrade.
    #[error("connect OBS at {address}: {message}")]
    Connect { address: String, message: String },

    /// OBS WebSocket v5 handshake or authentication failed.
    #[error("{0}")]
    Handshake(String),

    /// Sending a WebSocket frame failed.
    #[error("send OBS request {request_type}: {message}")]
    Send {
        request_type: String,
        message: String,
    },

    /// A request or handshake timed out.
    #[error("OBS operation timed out")]
    Timeout,

    /// OBS returned `requestStatus.result == false`.
    #[error("OBS request {request_type} error ({code}): {comment}")]
    RequestFailed {
        request_type: String,
        code: i64,
        comment: String,
    },

    /// A referenced scene item could not be located.
    #[error("scene item {source_name:?} not found in {scene_name:?}")]
    SceneItemNotFound {
        scene_name: String,
        source_name: String,
    },
}
