//! Outbound HTTP proxying with `permissions.allowed_hosts` allowlist, redirect blocking,
//! bounded timeouts, and response body caps.
//!
//! Ported from Go `internal/pluginhost/http.go`.

use std::collections::HashMap;
use std::sync::{Arc, LazyLock};
use std::time::Duration;

use reqwest::header::{HeaderMap, HeaderName, HeaderValue};
use reqwest::redirect::Policy;
use reqwest::Method;
use tc_proto::plugin::v1 as pb;
use url::Url;

pub(crate) const DEFAULT_HTTP_TIMEOUT: Duration = Duration::from_secs(10);
pub(crate) const MAX_HTTP_TIMEOUT: Duration = Duration::from_secs(15);
pub(crate) const MIN_HTTP_TIMEOUT: Duration = Duration::from_millis(100);
pub(crate) const MAX_HTTP_RESPONSE_BYTES: usize = 512 * 1024;

const REDIRECT_BLOCKED_SENTINEL: &str = "TC_REDIRECT_BLOCKED_ALLOWLIST";

/// Shared background Tokio runtime used by sync HTTP and WebSocket host helpers so they
/// never panic when invoked from inside or outside an external Tokio runtime.
pub(crate) fn io_runtime() -> &'static tokio::runtime::Runtime {
    static RT: LazyLock<tokio::runtime::Runtime> = LazyLock::new(|| {
        tokio::runtime::Builder::new_multi_thread()
            .worker_threads(2)
            .thread_name("tc-pluginhost-io")
            .enable_all()
            .build()
            .expect("build tc-pluginhost IO runtime")
    });
    &RT
}

/// Verifies `raw_url` uses `http`/`https` and matches at least one entry in `allowed_hosts`.
///
/// Patterns accept exact hostnames (`"api.example.com"`), `host:port` (`"127.0.0.1:8080"`),
/// wildcard ports (`"127.0.0.1:*"`), or wildcard subdomains (`"*.example.com"`).
pub fn is_host_allowed(raw_url: &str, allowed_hosts: &[String]) -> bool {
    is_host_allowed_for_schemes(raw_url, allowed_hosts, &["http", "https"])
}

/// Verifies `raw_url` uses `ws`/`wss` and matches at least one entry in `allowed_hosts`.
pub fn is_ws_allowed(raw_url: &str, allowed_hosts: &[String]) -> bool {
    is_host_allowed_for_schemes(raw_url, allowed_hosts, &["ws", "wss"])
}

fn is_host_allowed_for_schemes(raw_url: &str, allowed_hosts: &[String], schemes: &[&str]) -> bool {
    if allowed_hosts.is_empty() || schemes.is_empty() {
        return false;
    }
    let Ok(parsed) = Url::parse(raw_url.trim()) else {
        return false;
    };
    let scheme = parsed.scheme().to_ascii_lowercase();
    if !schemes.contains(&scheme.as_str()) {
        return false;
    }
    let Some(host_str) = parsed.host_str() else {
        return false;
    };
    let hostname = tc_netguard::normalize_host(host_str).to_ascii_lowercase();
    if hostname.is_empty() || !parsed.username().is_empty() || parsed.password().is_some() {
        return false;
    }
    // Check raw URL for empty userinfo like `http://@host/` or `http://user:@host/`
    if let Some(after_scheme) = raw_url.trim().split_once("://").map(|x| x.1) {
        let authority = after_scheme
            .split(['/', '?', '#'])
            .next()
            .unwrap_or_default();
        if authority.contains('@') {
            return false;
        }
    }
    let host_port = match parsed.port() {
        Some(p) => {
            if hostname.contains(':') {
                format!("[{hostname}]:{p}")
            } else {
                format!("{hostname}:{p}")
            }
        }
        None => hostname.clone(),
    };

    for raw_pattern in allowed_hosts {
        let pat = raw_pattern.trim().to_ascii_lowercase();
        if pat.is_empty() {
            continue;
        }
        if let Some(want_host) = pat.strip_suffix(":*") {
            if hostname == want_host {
                return true;
            }
        } else if pat.contains(':') {
            if host_port == pat {
                return true;
            }
        } else if let Some(suffix) = pat.strip_prefix("*.") {
            let dot_suffix = format!(".{suffix}");
            if hostname.len() > dot_suffix.len() && hostname.ends_with(&dot_suffix) {
                return true;
            }
        } else if hostname == pat {
            return true;
        }
    }
    false
}

/// Builds a default HTTP client configured with bounded timeout.
pub fn new_http_client(timeout: Duration) -> reqwest::Client {
    reqwest::Client::builder()
        .timeout(timeout)
        .redirect(Policy::limited(10))
        .build()
        .unwrap_or_else(|_| reqwest::Client::new())
}

/// Executes an outbound HTTP request enforcing allowlist rules, redirect validation,
/// bounded timeouts (`100ms..=15s`), and a 512 KiB response body cap.
pub fn execute_http(
    allowed_hosts: &[String],
    enforce_allowlist: bool,
    req: Option<&pb::HttpRequest>,
) -> (Option<pb::HttpResponse>, Option<pb::ApiError>) {
    let Some(req) = req.filter(|r| !r.url.trim().is_empty()) else {
        return (
            None,
            Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "HTTPRequest requires a non-empty URL".into(),
                ..Default::default()
            }),
        );
    };

    if enforce_allowlist && !is_host_allowed(&req.url, allowed_hosts) {
        return (
            Some(pb::HttpResponse {
                status: 403,
                error: "URL blocked by plugin permissions.allowed_hosts sandbox".into(),
                async_id: req.async_id.clone(),
                ..Default::default()
            }),
            Some(pb::ApiError {
                code: pb::ErrorCode::PermissionDenied as i32,
                message: format!(
                    "HTTP request to {:?} blocked by plugin allowed_hosts sandbox",
                    req.url
                ),
                detail: "Declare matching hosts in manifest.permissions.allowed_hosts".into(),
                ..Default::default()
            }),
        );
    }

    let timeout = if req.timeout_ms > 0 {
        Duration::from_millis(req.timeout_ms as u64).clamp(MIN_HTTP_TIMEOUT, MAX_HTTP_TIMEOUT)
    } else {
        DEFAULT_HTTP_TIMEOUT
    };

    let allowed_owned: Arc<[String]> = allowed_hosts.to_vec().into();
    let redirect_policy = if enforce_allowlist {
        let allowed_for_redir = Arc::clone(&allowed_owned);
        Policy::custom(move |attempt| {
            if attempt.previous().len() >= 10 {
                return attempt.error("stopped after 10 redirects");
            }
            if !is_host_allowed(attempt.url().as_str(), &allowed_for_redir) {
                return attempt.error(REDIRECT_BLOCKED_SENTINEL);
            }
            attempt.follow()
        })
    } else {
        Policy::limited(10)
    };

    let method_str = req.method.trim().to_ascii_uppercase();
    let method = if method_str.is_empty() {
        Method::GET
    } else {
        match Method::from_bytes(method_str.as_bytes()) {
            Ok(m) => m,
            Err(e) => {
                return (
                    Some(pb::HttpResponse {
                        status: 0,
                        error: e.to_string(),
                        async_id: req.async_id.clone(),
                        ..Default::default()
                    }),
                    None,
                );
            }
        }
    };

    let mut headers = HeaderMap::new();
    for (k, v) in &req.headers {
        if let (Ok(name), Ok(val)) = (
            HeaderName::from_bytes(k.as_bytes()),
            HeaderValue::from_str(v),
        ) {
            headers.insert(name, val);
        }
    }

    let url = req.url.clone();
    let body = req.body.clone();
    let async_id = req.async_id.clone();

    let res = io_runtime().block_on(async move {
        let client = match reqwest::Client::builder()
            .timeout(timeout)
            .redirect(redirect_policy)
            .build()
        {
            Ok(c) => c,
            Err(e) => {
                return (
                    pb::HttpResponse {
                        status: 0,
                        error: e.to_string(),
                        async_id,
                        ..Default::default()
                    },
                    None,
                );
            }
        };

        let mut builder = client.request(method, &url).headers(headers);
        if !body.is_empty() {
            builder = builder.body(body);
        }

        let mut resp = match builder.send().await {
            Ok(r) => r,
            Err(e) => {
                let err_str = format!("{e:?}");
                if err_str.contains(REDIRECT_BLOCKED_SENTINEL) {
                    return (
                        pb::HttpResponse {
                            status: 403,
                            error: "URL redirect blocked by plugin permissions.allowed_hosts sandbox".into(),
                            async_id,
                            ..Default::default()
                        },
                        Some(pb::ApiError {
                            code: pb::ErrorCode::PermissionDenied as i32,
                            message: "HTTP redirect target blocked by plugin allowed_hosts sandbox"
                                .into(),
                            detail: "Declare redirect target hosts in manifest.permissions.allowed_hosts".into(),
                            ..Default::default()
                        }),
                    );
                }
                return (
                    pb::HttpResponse {
                        status: 0,
                        error: e.to_string(),
                        async_id,
                        ..Default::default()
                    },
                    None,
                );
            }
        };

        let status = resp.status().as_u16() as i32;
        let mut resp_headers = HashMap::new();
        for (k, v) in resp.headers() {
            if let Ok(s) = v.to_str() {
                // Keep first value per header name (Go `vals[0]`).
                resp_headers
                    .entry(k.as_str().to_string())
                    .or_insert_with(|| s.to_string());
            }
        }

        let mut body_bytes = Vec::new();
        loop {
            match resp.chunk().await {
                Ok(Some(chunk)) => {
                    let rem = MAX_HTTP_RESPONSE_BYTES.saturating_sub(body_bytes.len());
                    if rem == 0 {
                        break;
                    }
                    let take = chunk.len().min(rem);
                    body_bytes.extend_from_slice(&chunk[..take]);
                    if take < chunk.len() {
                        break;
                    }
                }
                Ok(None) => break,
                Err(e) => {
                    return (
                        pb::HttpResponse {
                            status,
                            headers: resp_headers,
                            body: body_bytes,
                            error: e.to_string(),
                            async_id,
                        },
                        None,
                    );
                }
            }
        }

        (
            pb::HttpResponse {
                status,
                headers: resp_headers,
                body: body_bytes,
                error: String::new(),
                async_id,
            },
            None,
        )
    });

    (Some(res.0), res.1)
}
