//! OAuth2 PKCE (S256), CSRF state validation, authorize URL builder,
//! loopback callback HTTP server (`axum` on `127.0.0.1:0`), and token exchange/refresh client (`reqwest`).

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use axum::extract::{Query, State};
use axum::http::StatusCode;
use axum::response::Html;
use axum::routing::get;
use axum::Router;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine as _;
use chrono::{DateTime, TimeDelta, Utc};
use parking_lot::Mutex;
use rand::rngs::OsRng;
use rand::RngCore;
use serde::{Deserialize, Deserializer, Serialize};
use sha2::{Digest, Sha256};
use tokio::net::TcpListener;
use tokio::sync::oneshot;
use tokio::task::JoinHandle;
use url::{form_urlencoded, Url};

use crate::manager::{OAuthError, PermanentAuthError, Token};

pub const DEFAULT_CALLBACK_PATH: &str = "/callback";
pub const DEFAULT_HTTP_TIMEOUT: Duration = Duration::from_secs(15);

/// RFC 7636 PKCE verifier/challenge pair using the `S256` method.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PkcePair {
    pub code_verifier: String,
    pub code_challenge: String,
    pub code_challenge_method: &'static str,
}

impl PkcePair {
    /// Generates a fresh cryptographically random 32-byte PKCE verifier and its `S256` challenge.
    pub fn generate() -> Self {
        let mut bytes = [0u8; 32];
        OsRng.fill_bytes(&mut bytes);
        let verifier = URL_SAFE_NO_PAD.encode(bytes);
        Self::from_verifier(verifier)
    }

    /// Computes the `S256` challenge for an existing verifier string.
    pub fn from_verifier(verifier: impl Into<String>) -> Self {
        let code_verifier = verifier.into();
        let digest = Sha256::digest(code_verifier.as_bytes());
        let code_challenge = URL_SAFE_NO_PAD.encode(digest);
        Self {
            code_verifier,
            code_challenge,
            code_challenge_method: "S256",
        }
    }
}

/// Verifies a PKCE `code_verifier` against an expected `S256` `code_challenge`.
pub fn verify_pkce_s256(verifier: &str, expected_challenge: &str) -> bool {
    let computed = PkcePair::from_verifier(verifier);
    constant_time_eq(&computed.code_challenge, expected_challenge)
}

/// Generates a cryptographically random URL-safe CSRF `state` token (32 bytes, base64url no-pad).
pub fn generate_state() -> String {
    let mut bytes = [0u8; 32];
    OsRng.fill_bytes(&mut bytes);
    URL_SAFE_NO_PAD.encode(bytes)
}

/// Constant-time byte equality check to avoid timing side channels during CSRF state verification.
pub fn constant_time_eq(a: &str, b: &str) -> bool {
    let a = a.as_bytes();
    let b = b.as_bytes();
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (&x, &y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

/// Validates that `received` is non-empty and matches `expected` in constant time.
pub fn validate_state(expected: &str, received: &str) -> Result<(), OAuthError> {
    if expected.is_empty() || received.is_empty() || !constant_time_eq(expected, received) {
        return Err(OAuthError::StateMismatch);
    }
    Ok(())
}

/// Parameters for building an OAuth2 authorization URL.
#[derive(Debug, Clone)]
pub struct AuthorizeUrlParams {
    pub authorize_url: String,
    pub client_id: String,
    pub redirect_uri: String,
    pub scopes: Vec<String>,
    pub scope_separator: &'static str,
    pub state: String,
    pub code_challenge: Option<String>,
    pub code_challenge_method: Option<String>,
    pub response_type: Option<String>,
    pub extra_params: Vec<(String, String)>,
}

impl Default for AuthorizeUrlParams {
    fn default() -> Self {
        Self {
            authorize_url: String::new(),
            client_id: String::new(),
            redirect_uri: String::new(),
            scopes: Vec::new(),
            scope_separator: " ",
            state: String::new(),
            code_challenge: None,
            code_challenge_method: None,
            response_type: None,
            extra_params: Vec::new(),
        }
    }
}

/// Builds an OAuth2 authorization URL with properly escaped query parameters.
pub fn build_authorize_url(params: &AuthorizeUrlParams) -> Result<Url, OAuthError> {
    let mut url = Url::parse(params.authorize_url.trim())?;
    let response_type = params
        .response_type
        .as_deref()
        .filter(|s| !s.is_empty())
        .unwrap_or("code");

    {
        let mut qp = url.query_pairs_mut();
        qp.append_pair("response_type", response_type);
        qp.append_pair("client_id", &params.client_id);
        qp.append_pair("redirect_uri", &params.redirect_uri);

        if !params.scopes.is_empty() {
            let sep = if params.scope_separator.is_empty() {
                " "
            } else {
                params.scope_separator
            };
            qp.append_pair("scope", &params.scopes.join(sep));
        }
        if !params.state.is_empty() {
            qp.append_pair("state", &params.state);
        }
        if let Some(challenge) = params.code_challenge.as_deref().filter(|s| !s.is_empty()) {
            let method = params
                .code_challenge_method
                .as_deref()
                .filter(|s| !s.is_empty())
                .unwrap_or("S256");
            qp.append_pair("code_challenge", challenge);
            qp.append_pair("code_challenge_method", method);
        }
        for (k, v) in &params.extra_params {
            qp.append_pair(k, v);
        }
    }

    Ok(url)
}

/// Configuration for the local loopback OAuth2 callback HTTP server.
#[derive(Debug, Clone)]
pub struct CallbackConfig {
    /// Port to bind on `127.0.0.1` (`0` selects an ephemeral OS-assigned port).
    pub port: u16,
    /// Callback route path (defaults to `"/callback"` if empty).
    pub path: String,
    /// Expected CSRF `state` query parameter.
    pub expected_state: String,
    /// Optional custom HTML returned on successful authorization.
    pub success_html: Option<String>,
    /// Optional custom HTML returned on authorization or validation errors.
    pub error_html: Option<String>,
}

impl CallbackConfig {
    pub fn new(expected_state: impl Into<String>) -> Self {
        Self {
            port: 0,
            path: DEFAULT_CALLBACK_PATH.into(),
            expected_state: expected_state.into(),
            success_html: None,
            error_html: None,
        }
    }
}

/// Validated authorization code returned by the loopback callback server.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CallbackResult {
    pub code: String,
    pub state: String,
}

#[derive(Deserialize)]
struct CallbackQuery {
    code: Option<String>,
    state: Option<String>,
    error: Option<String>,
    error_description: Option<String>,
}

struct CallbackState {
    expected_state: String,
    success_html: String,
    error_html: Option<String>,
    result_tx: Mutex<Option<oneshot::Sender<Result<CallbackResult, OAuthError>>>>,
    shutdown_tx: Mutex<Option<oneshot::Sender<()>>>,
}

impl CallbackState {
    fn finish(&self, outcome: Result<CallbackResult, OAuthError>) {
        if let Some(tx) = self.result_tx.lock().take() {
            let _ = tx.send(outcome);
        }
        if let Some(tx) = self.shutdown_tx.lock().take() {
            let _ = tx.send(());
        }
    }

    fn render_error(&self, message: &str) -> String {
        if let Some(ref custom) = self.error_html {
            return custom.clone();
        }
        let escaped = html_escape(message);
        format!(
            "<!doctype html><html><head><meta charset=\"utf-8\"><title>Authorization Failed</title></head>\
             <body style=\"font-family:system-ui,sans-serif;background:#0f172a;color:#f8fafc;padding:2rem\">\
             <h1>Authorization Failed</h1><p>{escaped}</p><p>You may close this tab.</p></body></html>"
        )
    }
}

fn html_escape(s: &str) -> String {
    s.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
        .replace('"', "&quot;")
        .replace('\'', "&#39;")
}

fn default_success_html() -> String {
    "<!doctype html><html><head><meta charset=\"utf-8\"><title>Authorization Complete</title></head>\
     <body style=\"font-family:system-ui,sans-serif;background:#0f172a;color:#f8fafc;padding:2rem\">\
     <h1>Authorization Complete</h1><p>You may return to TownCrier and close this tab.</p></body></html>"
        .to_owned()
}

async fn handle_callback(
    State(st): State<Arc<CallbackState>>,
    Query(query): Query<CallbackQuery>,
) -> (StatusCode, Html<String>) {
    let received_state = query.state.as_deref().unwrap_or("");
    if let Err(err) = validate_state(&st.expected_state, received_state) {
        let html = st.render_error("Invalid or missing CSRF state parameter.");
        st.finish(Err(err));
        return (StatusCode::BAD_REQUEST, Html(html));
    }

    if let Some(err_code) = query.error.filter(|s| !s.is_empty()) {
        let msg = query
            .error_description
            .as_deref()
            .filter(|d| !d.is_empty())
            .map(|d| format!("{err_code}: {d}"))
            .unwrap_or_else(|| err_code.clone());
        let html = st.render_error(&msg);
        st.finish(Err(OAuthError::AuthorizationError {
            error: err_code,
            description: query.error_description,
        }));
        return (StatusCode::BAD_REQUEST, Html(html));
    }

    if let Some(code) = query.code.filter(|s| !s.is_empty()) {
        let html = st.success_html.clone();
        st.finish(Ok(CallbackResult {
            code,
            state: received_state.to_owned(),
        }));
        return (StatusCode::OK, Html(html));
    }

    let html = st.render_error("Missing authorization code.");
    st.finish(Err(OAuthError::CallbackServer(
        "missing authorization code".into(),
    )));
    (StatusCode::BAD_REQUEST, Html(html))
}

/// Running loopback HTTP server waiting for a single OAuth2 redirect callback.
pub struct CallbackServer {
    local_addr: SocketAddr,
    path: String,
    result_rx: oneshot::Receiver<Result<CallbackResult, OAuthError>>,
    shutdown_tx: Arc<CallbackState>,
    task: JoinHandle<()>,
}

impl CallbackServer {
    /// Binds an `axum` callback server on `127.0.0.1:{config.port}`.
    pub async fn bind(config: CallbackConfig) -> Result<Self, OAuthError> {
        let path = {
            let trimmed = config.path.trim();
            if trimmed.is_empty() {
                DEFAULT_CALLBACK_PATH.to_owned()
            } else if trimmed.starts_with('/') {
                trimmed.to_owned()
            } else {
                format!("/{trimmed}")
            }
        };

        let listener = TcpListener::bind(("127.0.0.1", config.port))
            .await
            .map_err(|e| {
                OAuthError::CallbackServer(format!("failed to bind loopback port: {e}"))
            })?;
        let local_addr = listener
            .local_addr()
            .map_err(|e| OAuthError::CallbackServer(format!("failed to read local addr: {e}")))?;

        let (result_tx, result_rx) = oneshot::channel();
        let (shutdown_tx, shutdown_rx) = oneshot::channel();

        let state = Arc::new(CallbackState {
            expected_state: config.expected_state,
            success_html: config.success_html.unwrap_or_else(default_success_html),
            error_html: config.error_html,
            result_tx: Mutex::new(Some(result_tx)),
            shutdown_tx: Mutex::new(Some(shutdown_tx)),
        });

        let app = Router::new()
            .route(&path, get(handle_callback))
            .with_state(Arc::clone(&state));

        let task = tokio::spawn(async move {
            let _ = axum::serve(listener, app)
                .with_graceful_shutdown(async move {
                    let _ = shutdown_rx.await;
                })
                .await;
        });

        Ok(Self {
            local_addr,
            path,
            result_rx,
            shutdown_tx: state,
            task,
        })
    }

    /// Returns the bound local socket address (`127.0.0.1:<port>`).
    pub fn local_addr(&self) -> SocketAddr {
        self.local_addr
    }

    /// Returns the full redirect URI (e.g. `http://127.0.0.1:54321/callback`).
    pub fn redirect_uri(&self) -> String {
        format!("http://127.0.0.1:{}{}", self.local_addr.port(), self.path)
    }

    /// Waits for a single OAuth2 callback or times out after `timeout`, then shuts down cleanly.
    pub async fn wait_for_callback(self, timeout: Duration) -> Result<CallbackResult, OAuthError> {
        let outcome = match tokio::time::timeout(timeout, self.result_rx).await {
            Ok(Ok(res)) => res,
            Ok(Err(_)) => Err(OAuthError::Cancelled),
            Err(_) => {
                if let Some(tx) = self.shutdown_tx.shutdown_tx.lock().take() {
                    let _ = tx.send(());
                }
                self.task.abort();
                return Err(OAuthError::Timeout(timeout));
            }
        };

        // Allow the graceful shutdown to finish flushing the HTTP response.
        let _ = tokio::time::timeout(Duration::from_secs(1), self.task).await;
        outcome
    }
}

/// Authorization code exchange request body parameters.
#[derive(Debug, Clone)]
pub struct ExchangeCodeRequest {
    pub token_url: String,
    pub client_id: String,
    pub client_secret: Option<String>,
    pub code: String,
    pub redirect_uri: String,
    pub code_verifier: Option<String>,
    pub extra_params: Vec<(String, String)>,
}

/// Refresh token exchange request body parameters.
#[derive(Debug, Clone)]
pub struct RefreshTokenRequest {
    pub token_url: String,
    pub client_id: String,
    pub client_secret: Option<String>,
    pub refresh_token: String,
    pub scope: Option<String>,
    pub extra_params: Vec<(String, String)>,
}

fn deserialize_scope<'de, D>(deserializer: D) -> Result<Vec<String>, D::Error>
where
    D: Deserializer<'de>,
{
    #[derive(Deserialize)]
    #[serde(untagged)]
    enum ScopeValue {
        String(String),
        Vec(Vec<String>),
        Null,
    }

    match ScopeValue::deserialize(deserializer)? {
        ScopeValue::String(s) => Ok(s.split_whitespace().map(str::to_owned).collect()),
        ScopeValue::Vec(v) => Ok(v),
        ScopeValue::Null => Ok(Vec::new()),
    }
}

#[derive(Deserialize)]
struct OAuthErrorBody {
    error: Option<String>,
    error_description: Option<String>,
    message: Option<String>,
}

fn extract_error_message(body: &[u8]) -> (String, Option<serde_json::Error>) {
    match serde_json::from_slice::<OAuthErrorBody>(body) {
        Ok(parsed) => {
            let msg = match (
                parsed.error.as_deref().filter(|s| !s.is_empty()),
                parsed
                    .error_description
                    .as_deref()
                    .filter(|s| !s.is_empty()),
                parsed.message.as_deref().filter(|s| !s.is_empty()),
            ) {
                (Some(e), Some(d), _) => format!("{e}: {d}"),
                (Some(e), None, _) => e.to_owned(),
                (None, _, Some(m)) => m.to_owned(),
                (None, Some(d), None) => d.to_owned(),
                (None, None, None) => String::from_utf8_lossy(body).trim().to_owned(),
            };
            (msg, None)
        }
        Err(err) => (String::from_utf8_lossy(body).trim().to_owned(), Some(err)),
    }
}

/// Normalized OAuth2 token endpoint response.
///
/// Accepts `scope` as either a space-delimited string (RFC 6749) or an array of strings (Twitch).
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct TokenEndpointResponse {
    #[serde(default)]
    pub access_token: String,
    #[serde(default)]
    pub refresh_token: String,
    #[serde(default)]
    pub token_type: String,
    #[serde(default)]
    pub expires_in: Option<i64>,
    #[serde(default, deserialize_with = "deserialize_scope")]
    pub scope: Vec<String>,
}

impl TokenEndpointResponse {
    /// Converts this endpoint response into a [`Token`], preserving `fallback_refresh_token`
    /// when the provider omits a rotated refresh token.
    pub fn into_token(&self, now: DateTime<Utc>, fallback_refresh_token: Option<&str>) -> Token {
        let refresh_token = if !self.refresh_token.is_empty() {
            self.refresh_token.clone()
        } else {
            fallback_refresh_token.unwrap_or("").to_owned()
        };
        let expires_at = self
            .expires_in
            .filter(|&secs| secs > 0)
            .map(|secs| now + TimeDelta::seconds(secs));

        Token {
            access_token: self.access_token.clone(),
            refresh_token,
            expires_at,
        }
    }
}

/// Pure-Rust (`rustls`) OAuth2 HTTP client for authorization code exchange and token refresh.
#[derive(Debug, Clone)]
pub struct OAuthClient {
    client: reqwest::Client,
}

impl Default for OAuthClient {
    fn default() -> Self {
        Self::new()
    }
}

impl OAuthClient {
    /// Creates an [`OAuthClient`] using `rustls` TLS and [`DEFAULT_HTTP_TIMEOUT`].
    pub fn new() -> Self {
        let client = reqwest::Client::builder()
            .timeout(DEFAULT_HTTP_TIMEOUT)
            .build()
            .expect("failed to build rustls reqwest client");
        Self { client }
    }

    /// Creates an [`OAuthClient`] wrapping a caller-provided [`reqwest::Client`].
    pub fn with_client(client: reqwest::Client) -> Self {
        Self { client }
    }

    /// Exchanges an authorization code (and optional PKCE `code_verifier`) for tokens.
    pub async fn exchange_code(
        &self,
        req: &ExchangeCodeRequest,
    ) -> Result<TokenEndpointResponse, OAuthError> {
        let encoded = {
            let mut form = form_urlencoded::Serializer::new(String::new());
            form.append_pair("grant_type", "authorization_code");
            form.append_pair("code", &req.code);
            form.append_pair("redirect_uri", &req.redirect_uri);
            form.append_pair("client_id", &req.client_id);
            if let Some(secret) = req.client_secret.as_deref().filter(|s| !s.is_empty()) {
                form.append_pair("client_secret", secret);
            }
            if let Some(verifier) = req.code_verifier.as_deref().filter(|s| !s.is_empty()) {
                form.append_pair("code_verifier", verifier);
            }
            for (k, v) in &req.extra_params {
                form.append_pair(k, v);
            }
            form.finish()
        };
        self.post_token_form(&req.token_url, encoded).await
    }

    /// Exchanges a refresh token for a new access token (and optional rotated refresh token).
    pub async fn refresh_token(
        &self,
        req: &RefreshTokenRequest,
    ) -> Result<TokenEndpointResponse, OAuthError> {
        if req.refresh_token.trim().is_empty() {
            return Err(OAuthError::EmptyToken("refresh token is empty".into()));
        }
        let encoded = {
            let mut form = form_urlencoded::Serializer::new(String::new());
            form.append_pair("grant_type", "refresh_token");
            form.append_pair("refresh_token", &req.refresh_token);
            form.append_pair("client_id", &req.client_id);
            if let Some(secret) = req.client_secret.as_deref().filter(|s| !s.is_empty()) {
                form.append_pair("client_secret", secret);
            }
            if let Some(scope) = req.scope.as_deref().filter(|s| !s.is_empty()) {
                form.append_pair("scope", scope);
            }
            for (k, v) in &req.extra_params {
                form.append_pair(k, v);
            }
            form.finish()
        };
        self.post_token_form(&req.token_url, encoded).await
    }

    async fn post_token_form(
        &self,
        token_url: &str,
        encoded_body: String,
    ) -> Result<TokenEndpointResponse, OAuthError> {
        let resp = self
            .client
            .post(token_url)
            .header(
                reqwest::header::CONTENT_TYPE,
                "application/x-www-form-urlencoded",
            )
            .body(encoded_body)
            .send()
            .await?;

        let status = resp.status();
        let body = resp.bytes().await?;

        if !status.is_success() {
            let (msg, parse_err) = extract_error_message(&body);
            let code = status.as_u16();
            if code == StatusCode::BAD_REQUEST.as_u16() || code == StatusCode::UNAUTHORIZED.as_u16()
            {
                let perm = match parse_err {
                    Some(src) if msg.is_empty() => {
                        PermanentAuthError::with_source(code, "invalid token response", src)
                    }
                    _ => PermanentAuthError::new(code, msg),
                };
                return Err(OAuthError::Permanent(perm));
            }
            return Err(OAuthError::Transient(format!(
                "oauth token endpoint returned HTTP {code}: {msg}"
            )));
        }

        let parsed: TokenEndpointResponse = serde_json::from_slice(&body)?;
        if parsed.access_token.is_empty() {
            return Err(OAuthError::EmptyToken(
                "oauth token endpoint returned empty access_token".into(),
            ));
        }
        Ok(parsed)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::manager::is_permanent_auth_error;
    use axum::extract::Form;
    use axum::http::StatusCode;
    use axum::routing::post;
    use axum::{Json, Router};
    use chrono::TimeZone;
    use std::collections::HashMap;
    use tokio::net::TcpListener;

    #[test]
    fn test_pkce_rfc7636_vector_and_random_pair() {
        // RFC 7636 Appendix B test vector
        let verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk";
        let expected_challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM";
        let pair = PkcePair::from_verifier(verifier);
        assert_eq!(pair.code_verifier, verifier);
        assert_eq!(pair.code_challenge, expected_challenge);
        assert_eq!(pair.code_challenge_method, "S256");
        assert!(verify_pkce_s256(verifier, expected_challenge));
        assert!(!verify_pkce_s256("wrong-verifier", expected_challenge));

        let random_pair = PkcePair::generate();
        assert_eq!(random_pair.code_verifier.len(), 43);
        assert_eq!(random_pair.code_challenge.len(), 43);
        assert!(verify_pkce_s256(
            &random_pair.code_verifier,
            &random_pair.code_challenge
        ));
    }

    #[test]
    fn test_csrf_state_generation_and_validation() {
        let s1 = generate_state();
        let s2 = generate_state();
        assert!(s1.len() >= 32);
        assert_ne!(s1, s2);
        assert!(validate_state(&s1, &s1).is_ok());
        assert!(matches!(
            validate_state(&s1, &s2),
            Err(OAuthError::StateMismatch)
        ));
        assert!(matches!(
            validate_state(&s1, ""),
            Err(OAuthError::StateMismatch)
        ));
        assert!(matches!(
            validate_state("", &s1),
            Err(OAuthError::StateMismatch)
        ));
        assert!(constant_time_eq("abc", "abc"));
        assert!(!constant_time_eq("abc", "abd"));
        assert!(!constant_time_eq("abc", "abcd"));
    }

    #[test]
    fn test_build_authorize_url() {
        let url = build_authorize_url(&AuthorizeUrlParams {
            authorize_url: "https://id.example.com/oauth/authorize".into(),
            client_id: "client-123".into(),
            redirect_uri: "http://127.0.0.1:54321/callback".into(),
            scopes: vec!["user:read".into(), "chat:write".into()],
            state: "state-xyz".into(),
            code_challenge: Some("challenge-abc".into()),
            extra_params: vec![("prompt".into(), "consent".into())],
            ..Default::default()
        })
        .expect("should build url");

        let pairs: HashMap<_, _> = url.query_pairs().into_owned().collect();
        assert_eq!(url.scheme(), "https");
        assert_eq!(url.host_str(), Some("id.example.com"));
        assert_eq!(url.path(), "/oauth/authorize");
        assert_eq!(pairs.get("response_type").map(String::as_str), Some("code"));
        assert_eq!(
            pairs.get("client_id").map(String::as_str),
            Some("client-123")
        );
        assert_eq!(
            pairs.get("redirect_uri").map(String::as_str),
            Some("http://127.0.0.1:54321/callback")
        );
        assert_eq!(
            pairs.get("scope").map(String::as_str),
            Some("user:read chat:write")
        );
        assert_eq!(pairs.get("state").map(String::as_str), Some("state-xyz"));
        assert_eq!(
            pairs.get("code_challenge").map(String::as_str),
            Some("challenge-abc")
        );
        assert_eq!(
            pairs.get("code_challenge_method").map(String::as_str),
            Some("S256")
        );
        assert_eq!(pairs.get("prompt").map(String::as_str), Some("consent"));
    }

    #[tokio::test]
    async fn test_callback_server_success() {
        let state = generate_state();
        let server = CallbackServer::bind(CallbackConfig::new(&state))
            .await
            .expect("bind failed");
        let redirect_uri = server.redirect_uri();
        assert!(redirect_uri.starts_with("http://127.0.0.1:"));
        assert!(redirect_uri.ends_with("/callback"));

        let url = format!("{redirect_uri}?code=auth-code-99&state={state}");
        let req_task = tokio::spawn(async move { reqwest::get(&url).await.expect("GET failed") });

        let res = server
            .wait_for_callback(Duration::from_secs(2))
            .await
            .expect("callback should succeed");
        assert_eq!(res.code, "auth-code-99");
        assert_eq!(res.state, state);

        let resp = req_task.await.unwrap();
        assert_eq!(resp.status(), StatusCode::OK);
    }

    #[tokio::test]
    async fn test_callback_server_state_mismatch_rejected() {
        let server = CallbackServer::bind(CallbackConfig::new("expected-state"))
            .await
            .expect("bind failed");
        let redirect_uri = server.redirect_uri();
        let url = format!("{redirect_uri}?code=evil&state=wrong-state");
        let req_task = tokio::spawn(async move { reqwest::get(&url).await.expect("GET failed") });

        let err = server
            .wait_for_callback(Duration::from_secs(2))
            .await
            .expect_err("expected state mismatch error");
        assert!(matches!(err, OAuthError::StateMismatch));

        let resp = req_task.await.unwrap();
        assert_eq!(resp.status(), StatusCode::BAD_REQUEST);
    }

    #[tokio::test]
    async fn test_callback_server_provider_error_and_timeout() {
        // Provider error
        let server = CallbackServer::bind(CallbackConfig::new("s1"))
            .await
            .expect("bind failed");
        let url = format!(
            "{}?error=access_denied&error_description=User%20cancelled&state=s1",
            server.redirect_uri()
        );
        let req_task = tokio::spawn(async move { reqwest::get(&url).await.expect("GET failed") });
        let err = server
            .wait_for_callback(Duration::from_secs(2))
            .await
            .expect_err("expected authorization error");
        match err {
            OAuthError::AuthorizationError { error, description } => {
                assert_eq!(error, "access_denied");
                assert_eq!(description.as_deref(), Some("User cancelled"));
            }
            other => panic!("unexpected error: {other}"),
        }
        assert_eq!(req_task.await.unwrap().status(), StatusCode::BAD_REQUEST);

        // Timeout
        let server_timeout = CallbackServer::bind(CallbackConfig::new("s2"))
            .await
            .expect("bind failed");
        let err = server_timeout
            .wait_for_callback(Duration::from_millis(50))
            .await
            .expect_err("expected timeout");
        assert!(matches!(err, OAuthError::Timeout(_)));
    }

    #[tokio::test]
    async fn test_token_exchange_refresh_and_error_classification() {
        async fn token_handler(
            Form(params): Form<HashMap<String, String>>,
        ) -> (StatusCode, Json<serde_json::Value>) {
            match params.get("grant_type").map(String::as_str) {
                Some("authorization_code") => {
                    assert_eq!(params.get("code").map(String::as_str), Some("good-code"));
                    assert_eq!(
                        params.get("code_verifier").map(String::as_str),
                        Some("pkce-verifier")
                    );
                    (
                        StatusCode::OK,
                        Json(serde_json::json!({
                            "access_token": "at-1",
                            "refresh_token": "rt-1",
                            "token_type": "Bearer",
                            "expires_in": 3600,
                            "scope": "user:read chat:write"
                        })),
                    )
                }
                Some("refresh_token") => match params.get("refresh_token").map(String::as_str) {
                    Some("rt-1") => (
                        StatusCode::OK,
                        Json(serde_json::json!({
                            "access_token": "at-2",
                            "token_type": "Bearer",
                            "expires_in": 7200,
                            "scope": ["user:read", "chat:write"]
                        })),
                    ),
                    Some("rt-revoked") => (
                        StatusCode::BAD_REQUEST,
                        Json(serde_json::json!({
                            "error": "invalid_grant",
                            "error_description": "refresh token revoked"
                        })),
                    ),
                    _ => (
                        StatusCode::INTERNAL_SERVER_ERROR,
                        Json(serde_json::json!({
                            "message": "temporary outage"
                        })),
                    ),
                },
                _ => (
                    StatusCode::BAD_REQUEST,
                    Json(serde_json::json!({"error": "unsupported_grant_type"})),
                ),
            }
        }

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let token_url = format!("http://{addr}/oauth/token");
        let server_task = tokio::spawn(async move {
            let app = Router::new().route("/oauth/token", post(token_handler));
            axum::serve(listener, app).await.unwrap();
        });

        let client = OAuthClient::new();
        let now = Utc.with_ymd_and_hms(2026, 12, 1, 0, 0, 0).unwrap();

        // 1. Exchange code
        let exchanged = client
            .exchange_code(&ExchangeCodeRequest {
                token_url: token_url.clone(),
                client_id: "cid".into(),
                client_secret: Some("csec".into()),
                code: "good-code".into(),
                redirect_uri: "http://127.0.0.1:12345/callback".into(),
                code_verifier: Some("pkce-verifier".into()),
                extra_params: vec![],
            })
            .await
            .expect("exchange failed");
        assert_eq!(exchanged.access_token, "at-1");
        assert_eq!(exchanged.refresh_token, "rt-1");
        assert_eq!(exchanged.scope, vec!["user:read", "chat:write"]);
        let tok1 = exchanged.into_token(now, None);
        assert_eq!(
            tok1.expires_at,
            Some(now + chrono::TimeDelta::seconds(3600))
        );

        // 2. Refresh token (array scope + missing refresh_token preserves fallback)
        let refreshed = client
            .refresh_token(&RefreshTokenRequest {
                token_url: token_url.clone(),
                client_id: "cid".into(),
                client_secret: None,
                refresh_token: "rt-1".into(),
                scope: None,
                extra_params: vec![],
            })
            .await
            .expect("refresh failed");
        assert_eq!(refreshed.access_token, "at-2");
        assert_eq!(refreshed.scope, vec!["user:read", "chat:write"]);
        let tok2 = refreshed.into_token(now, Some("rt-1"));
        assert_eq!(tok2.refresh_token, "rt-1");
        assert_eq!(
            tok2.expires_at,
            Some(now + chrono::TimeDelta::seconds(7200))
        );

        // 3. Permanent error (400 invalid_grant)
        let err = client
            .refresh_token(&RefreshTokenRequest {
                token_url: token_url.clone(),
                client_id: "cid".into(),
                client_secret: None,
                refresh_token: "rt-revoked".into(),
                scope: None,
                extra_params: vec![],
            })
            .await
            .expect_err("expected permanent error");
        assert!(is_permanent_auth_error(&err));
        assert!(err.to_string().contains("invalid_grant"));

        // 4. Transient error (500)
        let err = client
            .refresh_token(&RefreshTokenRequest {
                token_url,
                client_id: "cid".into(),
                client_secret: None,
                refresh_token: "rt-flaky".into(),
                scope: None,
                extra_params: vec![],
            })
            .await
            .expect_err("expected transient error");
        assert!(!is_permanent_auth_error(&err));
        assert!(matches!(err, OAuthError::Transient(_)));

        server_task.abort();
    }
}
