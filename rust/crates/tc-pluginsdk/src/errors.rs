//! Structured errors exchanged across the TownCrier plugin boundary.

use std::fmt;

use tc_proto::plugin::v1 as pb;
use thiserror::Error;

use crate::framing::FramingError;

/// Structured, user-readable error returned across the plugin boundary.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct ApiError {
    pub code: pb::ErrorCode,
    pub message: String,
    pub detail: String,
    pub required_major: u32,
    pub required_minor: u32,
    pub missing_capability: String,
}

impl ApiError {
    /// Constructs a new `ApiError` with the given code and message.
    pub fn new(code: pb::ErrorCode, message: impl Into<String>) -> Self {
        Self {
            code,
            message: message.into(),
            ..Self::default()
        }
    }

    /// Converts a protobuf `APIError` into `Option<ApiError>`.
    ///
    /// Returns `None` if `pb` is `None` or has unspecified code with empty message and detail.
    pub fn from_proto(pb: Option<&pb::ApiError>) -> Option<Self> {
        let pb = pb?;
        let code = pb::ErrorCode::try_from(pb.code).unwrap_or(pb::ErrorCode::Unspecified);
        if code == pb::ErrorCode::Unspecified && pb.message.is_empty() && pb.detail.is_empty() {
            return None;
        }
        Some(Self {
            code,
            message: pb.message.clone(),
            detail: pb.detail.clone(),
            required_major: pb.required_major,
            required_minor: pb.required_minor,
            missing_capability: pb.missing_capability.clone(),
        })
    }

    /// Converts this `ApiError` into a protobuf `APIError`.
    pub fn to_proto(&self) -> pb::ApiError {
        pb::ApiError {
            code: self.code as i32,
            message: self.message.clone(),
            detail: self.detail.clone(),
            required_major: self.required_major,
            required_minor: self.required_minor,
            missing_capability: self.missing_capability.clone(),
        }
    }
}

impl fmt::Display for ApiError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let msg = if self.message.is_empty() {
            self.code.as_str_name()
        } else {
            self.message.as_str()
        };
        if self.detail.is_empty() {
            f.write_str(msg)
        } else {
            write!(f, "{msg} ({})", self.detail)
        }
    }
}

impl std::error::Error for ApiError {}

/// Top-level error type returned by SDK operations.
#[derive(Debug, Error)]
pub enum SdkError {
    #[error("{0}")]
    Api(#[from] ApiError),
    #[error("{0}")]
    Framing(#[from] FramingError),
    #[error("{0}")]
    Io(#[from] std::io::Error),
    #[error("{0}")]
    Message(String),
}

/// Converts a protobuf `APIError` into `Option<ApiError>`.
pub fn from_proto(pb: Option<&pb::ApiError>) -> Option<ApiError> {
    ApiError::from_proto(pb)
}

/// Converts an `SdkError` into a protobuf `APIError`.
pub fn to_proto(err: &SdkError) -> pb::ApiError {
    match err {
        SdkError::Api(api_err) => api_err.to_proto(),
        other => pb::ApiError {
            code: pb::ErrorCode::Internal as i32,
            message: other.to_string(),
            ..Default::default()
        },
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    // Mirrors Go: TestAPIErrorRoundTrip
    #[test]
    fn api_error_round_trip() {
        let orig = ApiError {
            code: pb::ErrorCode::UnsupportedCapability,
            message: "missing ui.v1".into(),
            detail: "update host".into(),
            required_major: 1,
            required_minor: 1,
            missing_capability: "ui.v1".into(),
        };
        let proto_err = to_proto(&SdkError::Api(orig.clone()));
        let got = from_proto(Some(&proto_err)).expect("expected ApiError");
        assert_eq!(got.code, orig.code);
        assert_eq!(got.missing_capability, orig.missing_capability);
        assert!(got.to_string().contains("missing ui.v1"));
        assert_eq!(got.to_string(), "missing ui.v1 (update host)");

        // Empty / unspecified proto error converts to None.
        assert!(from_proto(None).is_none());
        assert!(from_proto(Some(&pb::ApiError::default())).is_none());

        // Plain error converts to ERROR_CODE_INTERNAL.
        let plain = to_proto(&SdkError::Message("plain error".into()));
        assert_eq!(plain.code, pb::ErrorCode::Internal as i32);
        assert_eq!(plain.message, "plain error");

        // Empty message falls back to ErrorCode enum name.
        let code_only = ApiError::new(pb::ErrorCode::Timeout, "");
        assert_eq!(code_only.to_string(), "ERROR_CODE_TIMEOUT");
    }
}
