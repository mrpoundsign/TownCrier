//! Embedded OBS Browser Source overlay HTML/JS assets and revision hashing.
//!
//! Ported from Go `internal/ws/overlay_assets.go`.

use std::sync::OnceLock;

use axum::http::{header, HeaderValue, Method, StatusCode};
use axum::response::{IntoResponse, Response};
use sha2::{Digest, Sha256};

const OVERLAY_ASSETS: &[(&str, &str)] = &[
    ("chat.html", include_str!("overlays/chat.html")),
    ("designer.html", include_str!("overlays/designer.html")),
    ("emotes.js", include_str!("overlays/emotes.js")),
    ("preview.html", include_str!("overlays/preview.html")),
    ("sdk.js", include_str!("overlays/sdk.js")),
    ("subtitles.html", include_str!("overlays/subtitles.html")),
    ("tts.html", include_str!("overlays/tts.html")),
    ("unified.html", include_str!("overlays/unified.html")),
];

static OVERLAY_REV: OnceLock<String> = OnceLock::new();

fn lookup_asset(name: &str) -> Option<&'static str> {
    OVERLAY_ASSETS
        .iter()
        .find_map(|(k, v)| (*k == name).then_some(*v))
}

/// Returns a deterministic short SHA-256 hex hash (12 chars) of the embedded overlay HTML/JS assets
/// so connected OBS Browser Sources automatically reload when TownCrier is updated.
pub fn overlay_revision() -> &'static str {
    OVERLAY_REV
        .get_or_init(|| {
            let mut names: Vec<&str> = OVERLAY_ASSETS.iter().map(|(name, _)| *name).collect();
            names.sort_unstable();
            let mut hasher = Sha256::new();
            for name in names {
                if let Some(raw) = lookup_asset(name) {
                    hasher.update(name.as_bytes());
                    hasher.update([0u8]);
                    hasher.update(raw.as_bytes());
                    hasher.update([0u8]);
                }
            }
            let sum = hasher.finalize();
            hex::encode(&sum[..6])
        })
        .as_str()
}

pub(crate) fn serve_embedded_overlay_html(filename: &str) -> Response {
    let Some(body) = lookup_asset(filename) else {
        return (
            StatusCode::INTERNAL_SERVER_ERROR,
            "overlay template not found",
        )
            .into_response();
    };
    (
        StatusCode::OK,
        [
            (header::CONTENT_TYPE, "text/html; charset=utf-8"),
            (header::CACHE_CONTROL, "no-store"),
        ],
        body,
    )
        .into_response()
}

pub(crate) async fn handle_overlay_asset(method: Method, raw_path: &str) -> Response {
    let mut headers = axum::http::HeaderMap::new();
    headers.insert(
        header::ACCESS_CONTROL_ALLOW_ORIGIN,
        HeaderValue::from_static("*"),
    );
    headers.insert(
        header::ACCESS_CONTROL_ALLOW_METHODS,
        HeaderValue::from_static("GET, HEAD, OPTIONS"),
    );
    headers.insert(
        header::ACCESS_CONTROL_ALLOW_HEADERS,
        HeaderValue::from_static("Authorization, Content-Type"),
    );

    if method == Method::OPTIONS {
        return (StatusCode::NO_CONTENT, headers).into_response();
    }
    if method != Method::GET && method != Method::HEAD {
        return (
            StatusCode::METHOD_NOT_ALLOWED,
            headers,
            "method not allowed",
        )
            .into_response();
    }

    let raw = raw_path.strip_prefix("/overlay/assets/").unwrap_or("");
    if raw.is_empty()
        || raw.contains('/')
        || raw.contains('\\')
        || raw.contains("..")
        || raw.contains('\0')
    {
        return (StatusCode::NOT_FOUND, headers, "not found").into_response();
    }

    let content_type = if raw.ends_with(".js") {
        "application/javascript; charset=utf-8"
    } else if raw.ends_with(".css") {
        "text/css; charset=utf-8"
    } else {
        return (StatusCode::NOT_FOUND, headers, "not found").into_response();
    };

    let Some(body) = lookup_asset(raw) else {
        return (StatusCode::NOT_FOUND, headers, "not found").into_response();
    };

    headers.insert(header::CONTENT_TYPE, HeaderValue::from_static(content_type));
    headers.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    headers.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );

    if method == Method::HEAD {
        (StatusCode::OK, headers).into_response()
    } else {
        (StatusCode::OK, headers, body).into_response()
    }
}
