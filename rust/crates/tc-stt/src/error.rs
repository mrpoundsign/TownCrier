//! Error types for `tc-stt`.

use tc_remote::RemoteError;
use thiserror::Error;

/// Errors returned by `tc-stt` engines, segmenters, and model management helpers.
#[derive(Debug, Error)]
pub enum SttError {
    #[error("stt engine is closed")]
    EngineClosed,

    #[error("stt model files not found: {0}")]
    ModelNotFound(String),

    #[error("stt transcription failed: {0}")]
    TranscribeFailed(String),

    #[error("downloaded stt file checksum mismatch: {0}")]
    ChecksumMismatch(String),

    #[error("sherpa-onnx-c-api unavailable: {0}")]
    SherpaUnavailable(String),

    #[error("remote stt error: {0}")]
    Remote(#[from] RemoteError),

    #[error("operation cancelled")]
    Cancelled,

    #[error("io error: {0}")]
    Io(#[from] std::io::Error),

    #[error("http error: {0}")]
    Http(String),

    #[error("json error: {0}")]
    Json(#[from] serde_json::Error),

    #[error("{0}")]
    Other(String),
}

impl SttError {
    /// Returns `true` when this error wraps an offline/unreachable remote worker error.
    pub fn is_offline(&self) -> bool {
        matches!(self, Self::Remote(e) if e.is_offline())
    }
}

/// Convenience `Result` alias for `tc-stt`.
pub type Result<T> = std::result::Result<T, SttError>;
