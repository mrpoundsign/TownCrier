//! Error types for `tc-tts`.

use std::io;
use thiserror::Error;

/// Unified error type for TTS model management, ONNX metadata parsing, blending, and synthesis.
#[derive(Debug, Error)]
pub enum TtsError {
    #[error("tts engine is closed")]
    EngineClosed,

    #[error("tts synthesis failed")]
    SynthesisFailed,

    #[error("tts model files not found: {0}")]
    ModelNotFound(String),

    #[error("downloaded file checksum mismatch ({name}): expected {expected}, got {actual}")]
    ChecksumMismatch {
        name: String,
        expected: String,
        actual: String,
    },

    #[error("sherpa-onnx runtime unavailable: {0}")]
    SherpaUnavailable(String),

    #[error("operation canceled")]
    Canceled,

    #[error("remote TTS HTTP {status}: {body}")]
    RemoteHttp { status: u16, body: String },

    #[error("remote error: {0}")]
    Remote(#[from] tc_remote::RemoteError),

    #[error("io error: {0}")]
    Io(#[from] io::Error),

    #[error("json error: {0}")]
    Json(#[from] serde_json::Error),

    #[error("http error: {0}")]
    Http(#[from] reqwest::Error),

    #[error("zip error: {0}")]
    Zip(#[from] zip::result::ZipError),

    #[error("{0}")]
    Invalid(String),
}

impl TtsError {
    /// Returns `true` when this error wraps an unreachable/offline remote server.
    pub fn is_remote_offline(&self) -> bool {
        matches!(self, Self::Remote(e) if e.is_offline())
    }
}

pub type Result<T> = std::result::Result<T, TtsError>;
