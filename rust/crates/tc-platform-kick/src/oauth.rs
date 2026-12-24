//! Kick OAuth 2.1 Authorization Code + PKCE S256 manager.
//!
//! Ported from Go `pkg/platform/kick/oauth.go`.

use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, TimeDelta, Utc};
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};
use tc_oauth::{
    build_authorize_url, generate_state, AuthChangeCallback, AuthorizeUrlParams, CallbackConfig,
    CallbackServer, OAuthError, PermanentAuthError, PkcePair, Token, TokenManager,
    TokenManagerConfig,
};
use tc_secrets::SecretStore;
use tracing::info;
use url::form_urlencoded;

use crate::error::KickError;

/// TownCrier's Kick OAuth 2.1 application Client ID.
pub const DEFAULT_KICK_CLIENT_ID: &str = "01M5QQNB2QMZ9M03WS4B4VQBVS";

/// Default Kick Public API v1 OAuth scopes.
pub const DEFAULT_KICK_SCOPES: &str = "user:read channel:read channel:write moderation:ban moderation:chat_message:manage chat:write channel:rewards:read channel:rewards:write ads:write";

/// Base URL for Kick's official Public API v1.
pub const DEFAULT_KICK_PUBLIC_API_BASE_URL: &str = "https://api.kick.com/public/v1";

/// Local loopback port registered in the Kick Developer Portal (`http://localhost:54321/kick/callback`).
pub const DEFAULT_KICK_REDIRECT_PORT: u16 = 54321;

const DEFAULT_KICK_AUTH_URL: &str = "https://id.kick.com/oauth/authorize";
const DEFAULT_KICK_TOKEN_URL: &str = "https://id.kick.com/oauth/token";
const SECRET_KEY_KICK_OAUTH: &str = "kick_oauth_token";
const KICK_REFRESH_MARGIN: Duration = Duration::from_secs(15 * 60);
const KICK_CHECK_INTERVAL: Duration = Duration::from_secs(5 * 60);
const KICK_OAUTH_CALLBACK_TIMEOUT: Duration = Duration::from_secs(5 * 60);

/// Kick Public API v1 scopes used by outbound Bot Automation actions.
pub const BOT_WRITE_KICK_SCOPES: &[&str] = &[
    "chat:write",
    "channel:write",
    "channel:rewards:write",
    "ads:write",
];

/// Returns TownCrier's Kick OAuth 2.1 Client Secret.
pub fn default_kick_client_secret() -> &'static str {
    "38b5b2d49f901fdb1177d7d20a7f2f5c628eab864ec488ab82539f5a141f16d9"
}

/// Returns the Kick OAuth scopes required to execute a Kick bot platform action.
pub fn required_scopes_for_action(operation: &str) -> &'static [&'static str] {
    match operation.trim().to_ascii_lowercase().as_str() {
        "update_channel_info" => &["channel:write"],
        "toggle_reward" => &["channel:rewards:write"],
        "ad_break" => &["ads:write"],
        "lookup_user" => &["channel:read"],
        _ => &[],
    }
}

/// Generates a cryptographic S256 PKCE `(verifier, challenge)` pair.
pub fn generate_pkce() -> (String, String) {
    let pair = PkcePair::generate();
    (pair.code_verifier, pair.code_challenge)
}

/// Persisted OAuth 2.1 credentials and authenticated channel identity for Kick Public API v1.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct TokenData {
    pub access_token: String,
    pub refresh_token: String,
    pub token_type: String,
    pub scope: String,
    pub expires_at: DateTime<Utc>,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub broadcaster_user_id: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub slug: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub username: String,
}

fn is_zero_i64(v: &i64) -> bool {
    *v == 0
}

#[derive(Debug, Default, Deserialize)]
struct KickTokenResponse {
    #[serde(default)]
    access_token: String,
    #[serde(default)]
    refresh_token: String,
    #[serde(default)]
    expires_in: i64,
    #[serde(default)]
    token_type: String,
    #[serde(default)]
    scope: String,
    #[serde(default)]
    error: String,
    #[serde(default)]
    error_description: String,
}

struct OAuthConfigState {
    client_id: String,
    client_secret: String,
    auth_url: String,
    token_url: String,
    public_api_url: String,
    redirect_port: u16,
    http_client: reqwest::Client,
}

struct OAuthManagerInner {
    state: Mutex<OAuthConfigState>,
    secrets: Arc<dyn SecretStore>,
    lifecycle: Arc<TokenManager>,
}

impl OAuthManagerInner {
    fn load_token(&self) -> Result<TokenData, KickError> {
        let raw = self
            .secrets
            .get(SECRET_KEY_KICK_OAUTH)
            .map_err(|_| KickError::Other("kick oauth token not found".to_string()))?;
        if raw.trim().is_empty() {
            return Err(KickError::Other("kick oauth token not found".to_string()));
        }
        serde_json::from_str::<TokenData>(&raw).map_err(KickError::from)
    }

    fn save_token(&self, tok: &TokenData) -> Result<(), KickError> {
        let raw = serde_json::to_string(tok)?;
        self.secrets.set(SECRET_KEY_KICK_OAUTH, &raw)?;
        Ok(())
    }

    async fn refresh_lifecycle_token(&self, refresh_token: String) -> Result<Token, OAuthError> {
        let (client_id, client_secret, token_url, http_client) = {
            let st = self.state.lock();
            (
                st.client_id.clone(),
                st.client_secret.clone(),
                st.token_url.clone(),
                st.http_client.clone(),
            )
        };

        let body_str = {
            let mut form = form_urlencoded::Serializer::new(String::new());
            form.append_pair("client_id", &client_id);
            if !client_secret.is_empty() {
                form.append_pair("client_secret", &client_secret);
            }
            form.append_pair("refresh_token", &refresh_token);
            form.append_pair("grant_type", "refresh_token");
            form.finish()
        };

        let resp = http_client
            .post(&token_url)
            .header("Content-Type", "application/x-www-form-urlencoded")
            .body(body_str)
            .send()
            .await?;

        let status = resp.status().as_u16();
        let body = resp.bytes().await?;

        let tr: KickTokenResponse = match serde_json::from_slice(&body) {
            Ok(parsed) => parsed,
            Err(err) => {
                if status == 400 || status == 401 {
                    return Err(OAuthError::Permanent(PermanentAuthError::with_source(
                        status,
                        "invalid token response",
                        err,
                    )));
                }
                return Err(OAuthError::Transient(format!(
                    "decode kick token response (HTTP {status}): {err}"
                )));
            }
        };

        if status != 200 || tr.access_token.is_empty() {
            let msg = match (tr.error.is_empty(), tr.error_description.is_empty()) {
                (false, false) => format!("{} ({})", tr.error, tr.error_description),
                (false, true) => tr.error.clone(),
                (true, false) => tr.error_description.clone(),
                (true, true) => String::new(),
            };
            if status == 400 || status == 401 || tr.error.eq_ignore_ascii_case("invalid_grant") {
                return Err(OAuthError::Permanent(PermanentAuthError::new(status, msg)));
            }
            if !msg.is_empty() {
                return Err(OAuthError::Transient(format!(
                    "kick token refresh failed: {msg}"
                )));
            }
            return Err(OAuthError::Transient(format!(
                "kick token refresh HTTP {status}"
            )));
        }

        let new_refresh = if tr.refresh_token.is_empty() {
            refresh_token
        } else {
            tr.refresh_token
        };
        let expires_in = if tr.expires_in > 0 {
            tr.expires_in
        } else {
            3600
        };

        let prev_tok = self.load_token().ok();
        let mut tok = TokenData {
            access_token: tr.access_token,
            refresh_token: new_refresh,
            token_type: tr.token_type,
            scope: tr.scope,
            expires_at: Utc::now() + TimeDelta::seconds(expires_in),
            broadcaster_user_id: 0,
            slug: String::new(),
            username: String::new(),
        };
        if let Some(prev) = prev_tok {
            if tok.scope.trim().is_empty() {
                tok.scope = prev.scope;
            }
            tok.broadcaster_user_id = prev.broadcaster_user_id;
            tok.slug = prev.slug;
            tok.username = prev.username;
        }
        self.save_token(&tok)
            .map_err(|e| OAuthError::Other(e.to_string()))?;

        Ok(Token {
            access_token: tok.access_token,
            refresh_token: tok.refresh_token,
            expires_at: Some(tok.expires_at),
        })
    }
}

/// Manages Kick OAuth 2.1 Authorization Code + PKCE S256 authentication and token refresh.
#[derive(Clone)]
pub struct OAuthManager {
    inner: Arc<OAuthManagerInner>,
}

impl OAuthManager {
    /// Creates a new Kick `OAuthManager` backed by the given secret store.
    pub fn new(client_id: &str, client_secret: &str, store: Arc<dyn SecretStore>) -> Self {
        let cid = {
            let trimmed = client_id.trim();
            if trimmed.is_empty() {
                DEFAULT_KICK_CLIENT_ID.to_string()
            } else {
                trimmed.to_string()
            }
        };
        let csec = {
            let trimmed = client_secret.trim();
            if trimmed.is_empty() {
                default_kick_client_secret().to_string()
            } else {
                trimmed.to_string()
            }
        };
        let http_client = reqwest::Client::builder()
            .timeout(Duration::from_secs(15))
            .build()
            .unwrap_or_default();

        let state = Mutex::new(OAuthConfigState {
            client_id: cid,
            client_secret: csec,
            auth_url: DEFAULT_KICK_AUTH_URL.to_string(),
            token_url: DEFAULT_KICK_TOKEN_URL.to_string(),
            public_api_url: DEFAULT_KICK_PUBLIC_API_BASE_URL.to_string(),
            redirect_port: DEFAULT_KICK_REDIRECT_PORT,
            http_client,
        });

        let inner = Arc::new_cyclic(|weak: &std::sync::Weak<OAuthManagerInner>| {
            let weak_load = weak.clone();
            let weak_clear = weak.clone();
            let weak_refresh = weak.clone();

            let lifecycle = Arc::new(TokenManager::new(TokenManagerConfig {
                name: "Kick".to_string(),
                refresh_margin: Some(KICK_REFRESH_MARGIN),
                check_interval: Some(KICK_CHECK_INTERVAL),
                load: Some(Arc::new(move || {
                    let Some(inner) = weak_load.upgrade() else {
                        return Err(OAuthError::NotConnected("oauth manager dropped".into()));
                    };
                    let tok = inner
                        .load_token()
                        .map_err(|e| OAuthError::NotConnected(e.to_string()))?;
                    Ok(Token {
                        access_token: tok.access_token,
                        refresh_token: tok.refresh_token,
                        expires_at: Some(tok.expires_at),
                    })
                })),
                clear: Some(Arc::new(move || {
                    let Some(inner) = weak_clear.upgrade() else {
                        return Ok(());
                    };
                    inner
                        .secrets
                        .delete(SECRET_KEY_KICK_OAUTH)
                        .map_err(|e| OAuthError::Other(e.to_string()))
                })),
                refresh: Some(Arc::new(move |refresh_tok| {
                    let weak_refresh = weak_refresh.clone();
                    Box::pin(async move {
                        let Some(inner) = weak_refresh.upgrade() else {
                            return Err(OAuthError::NotConnected("oauth manager dropped".into()));
                        };
                        inner.refresh_lifecycle_token(refresh_tok).await
                    })
                })),
                ..Default::default()
            }));

            OAuthManagerInner {
                state,
                secrets: store,
                lifecycle,
            }
        });

        Self { inner }
    }

    /// Returns the shared OAuth token lifecycle manager.
    pub fn token_manager(&self) -> &Arc<TokenManager> {
        &self.inner.lifecycle
    }

    /// Starts proactive background token refresh.
    pub fn start_background_refresh(&self) {
        self.inner.lifecycle.start_background_refresh();
    }

    /// Stops the background refresh loop.
    pub async fn stop_background_refresh(&self) {
        self.inner.lifecycle.stop_background_refresh().await;
    }

    /// Updates the Kick OAuth 2.1 Client ID and Client Secret.
    pub fn set_client_credentials(&self, client_id: &str, client_secret: &str) {
        let mut st = self.inner.state.lock();
        st.client_id = client_id.trim().to_string();
        st.client_secret = client_secret.trim().to_string();
    }

    /// Overrides the Kick OAuth 2.1 authorization, token, and Public API v1 URLs (used in tests).
    pub fn set_endpoints(
        &self,
        auth_url: Option<&str>,
        token_url: Option<&str>,
        public_api_url: Option<&str>,
    ) {
        let mut st = self.inner.state.lock();
        if let Some(u) = auth_url.filter(|s| !s.is_empty()) {
            st.auth_url = u.to_string();
        }
        if let Some(u) = token_url.filter(|s| !s.is_empty()) {
            st.token_url = u.to_string();
        }
        if let Some(u) = public_api_url.filter(|s| !s.is_empty()) {
            st.public_api_url = u.trim_end_matches('/').to_string();
        }
    }

    /// Overrides the loopback callback port (set to `0` in unit tests for an ephemeral port).
    pub fn set_redirect_port(&self, port: u16) {
        self.inner.state.lock().redirect_port = port;
    }

    /// Overrides the HTTP client (used in unit tests).
    pub fn set_http_client(&self, client: reqwest::Client) {
        self.inner.state.lock().http_client = client;
    }

    /// Registers a primary callback invoked whenever OAuth token state changes.
    pub fn set_on_auth_change(&self, cb: Option<AuthChangeCallback>) {
        self.inner.lifecycle.set_on_auth_change(cb);
    }

    /// Appends an additional listener invoked whenever OAuth token state changes.
    pub fn add_on_auth_change(&self, cb: AuthChangeCallback) {
        self.inner.lifecycle.add_on_auth_change(cb);
    }

    /// Returns the whitespace-split lowercase list of granted scopes on the active token.
    pub fn stored_scopes(&self) -> Vec<String> {
        match self.load_token() {
            Ok(tok) if !tok.scope.trim().is_empty() => tok
                .scope
                .to_lowercase()
                .split_whitespace()
                .map(str::to_string)
                .collect(),
            _ => Vec::new(),
        }
    }

    /// Reports whether the authenticated Kick session holds the requested OAuth scope.
    pub fn has_scope(&self, scope: &str) -> bool {
        let target = scope.trim().to_ascii_lowercase();
        if target.is_empty() {
            return true;
        }
        self.stored_scopes().iter().any(|s| s == &target)
    }

    /// Returns any required Kick OAuth scopes not present in `stored_scopes()`.
    pub fn missing_scopes(&self, required: &[&str]) -> Vec<String> {
        if required.is_empty() {
            return Vec::new();
        }
        let granted: HashSet<String> = self.stored_scopes().into_iter().collect();
        required
            .iter()
            .map(|r| r.trim().to_ascii_lowercase())
            .filter(|clean| !clean.is_empty() && !granted.contains(clean))
            .collect()
    }

    /// Reports whether a Kick OAuth token is currently stored.
    pub fn has_token(&self) -> bool {
        self.inner.lifecycle.has_token()
    }

    /// Retrieves the stored Kick `TokenData` from the secret store.
    pub fn load_token(&self) -> Result<TokenData, KickError> {
        self.inner.load_token()
    }

    /// Persists `TokenData` into the secret store.
    pub fn save_token(&self, tok: &TokenData) -> Result<(), KickError> {
        self.inner.save_token(tok)
    }

    /// Removes any stored Kick OAuth token and notifies listeners.
    pub async fn disconnect(&self) -> Result<(), KickError> {
        self.inner.lifecycle.clear().await.map_err(KickError::from)
    }

    /// Handles HTTP 401 Unauthorized by attempting a single serialized refresh.
    pub async fn handle_unauthorized(&self) -> Result<String, OAuthError> {
        self.inner.lifecycle.handle_unauthorized("").await
    }

    /// Handles HTTP 401 Unauthorized for `failed_token`, skipping duplicate refreshes.
    pub async fn handle_unauthorized_token(
        &self,
        failed_token: &str,
    ) -> Result<String, OAuthError> {
        self.inner.lifecycle.handle_unauthorized(failed_token).await
    }

    /// Returns a valid access token, automatically refreshing if expired or expiring soon.
    pub async fn get_valid_access_token(&self) -> Result<String, OAuthError> {
        self.inner.lifecycle.get_valid_access_token().await
    }

    /// Exchanges a Kick OAuth 2.1 refresh token for a new access token and persists it.
    pub async fn refresh_token(&self, refresh_token: &str) -> Result<TokenData, OAuthError> {
        let tok = self
            .inner
            .lifecycle
            .refresh_with_token(refresh_token)
            .await?;
        if let Ok(loaded) = self.load_token() {
            return Ok(loaded);
        }
        Ok(TokenData {
            access_token: tok.access_token,
            refresh_token: tok.refresh_token,
            expires_at: tok.expires_at.unwrap_or_else(Utc::now),
            ..Default::default()
        })
    }

    /// Runs the Kick OAuth 2.1 Authorization Code + PKCE S256 flow using a local loopback
    /// listener on `127.0.0.1:<port>/kick/callback`, invokes `open_browser(auth_url)`,
    /// exchanges the returned authorization code, and resolves the authenticated channel.
    pub async fn authenticate_pkce<F>(&self, open_browser: F) -> Result<TokenData, KickError>
    where
        F: FnOnce(String) -> Result<(), String> + Send,
    {
        let (client_id, auth_base, port_cfg) = {
            let st = self.inner.state.lock();
            (st.client_id.clone(), st.auth_url.clone(), st.redirect_port)
        };
        if client_id.trim().is_empty() {
            return Err(KickError::Other(
                "kick OAuth Client ID is not configured yet".to_string(),
            ));
        }

        let pkce = PkcePair::generate();
        let state = generate_state();

        let server = CallbackServer::bind(CallbackConfig {
            port: port_cfg,
            path: "/kick/callback".to_string(),
            expected_state: state.clone(),
            success_html: Some(
                r#"<!doctype html><html><body style="background:#0F172A;color:#F8FAFC;font-family:Segoe UI,sans-serif;text-align:center;padding:48px;"><h2 style="color:#22C55E;">&#10003; TownCrier &mdash; Kick Connected!</h2><p style="color:#94A3B8;">You can close this tab and return to TownCrier.</p></body></html>"#.to_string(),
            ),
            error_html: None,
        })
        .await?;

        let actual_port = server.local_addr().port();
        let redirect_uri = format!("http://localhost:{actual_port}/kick/callback");

        let auth_url = build_authorize_url(&AuthorizeUrlParams {
            authorize_url: auth_base,
            client_id,
            redirect_uri: redirect_uri.clone(),
            scopes: DEFAULT_KICK_SCOPES
                .split_whitespace()
                .map(str::to_string)
                .collect(),
            scope_separator: " ",
            state,
            code_challenge: Some(pkce.code_challenge),
            code_challenge_method: Some("S256".to_string()),
            response_type: Some("code".to_string()),
            extra_params: Vec::new(),
        })?;

        open_browser(auth_url.to_string())
            .map_err(|e| KickError::Other(format!("open browser for Kick OAuth: {e}")))?;

        let cb = server
            .wait_for_callback(KICK_OAUTH_CALLBACK_TIMEOUT)
            .await?;
        self.exchange_code(&cb.code, &redirect_uri, &pkce.code_verifier)
            .await
    }

    pub(crate) async fn exchange_code(
        &self,
        code: &str,
        redirect_uri: &str,
        code_verifier: &str,
    ) -> Result<TokenData, KickError> {
        let (client_id, client_secret, token_url, http_client) = {
            let st = self.inner.state.lock();
            (
                st.client_id.clone(),
                st.client_secret.clone(),
                st.token_url.clone(),
                st.http_client.clone(),
            )
        };

        let body_str = {
            let mut form = form_urlencoded::Serializer::new(String::new());
            form.append_pair("client_id", &client_id);
            if !client_secret.is_empty() {
                form.append_pair("client_secret", &client_secret);
            }
            form.append_pair("code", code);
            form.append_pair("code_verifier", code_verifier);
            form.append_pair("grant_type", "authorization_code");
            form.append_pair("redirect_uri", redirect_uri);
            form.finish()
        };

        let resp = http_client
            .post(&token_url)
            .header("Content-Type", "application/x-www-form-urlencoded")
            .body(body_str)
            .send()
            .await?;

        let status = resp.status().as_u16();
        let body = resp.bytes().await?;
        let tr: KickTokenResponse = serde_json::from_slice(&body)?;

        if status != 200 || tr.access_token.is_empty() {
            if !tr.error_description.is_empty() {
                return Err(KickError::Other(format!(
                    "kick token exchange failed: {} ({})",
                    tr.error, tr.error_description
                )));
            }
            if !tr.error.is_empty() {
                return Err(KickError::Other(format!(
                    "kick token exchange failed: {}",
                    tr.error
                )));
            }
            return Err(KickError::ApiStatus {
                status,
                body: String::from_utf8_lossy(&body).into_owned(),
            });
        }

        let expires_in = if tr.expires_in > 0 {
            tr.expires_in
        } else {
            3600
        };

        let tok = TokenData {
            access_token: tr.access_token,
            refresh_token: tr.refresh_token,
            token_type: tr.token_type,
            scope: tr.scope,
            expires_at: Utc::now() + TimeDelta::seconds(expires_in),
            broadcaster_user_id: 0,
            slug: String::new(),
            username: String::new(),
        };
        self.save_token(&tok)?;
        let _ = self.fetch_authenticated_channel().await;
        info!(scopes = %tok.scope, "Kick OAuth authorized");
        self.inner.lifecycle.notify_auth_change();
        Ok(self.load_token().unwrap_or(tok))
    }

    /// Queries `GET /public/v1/channels` (no query params) to resolve and persist
    /// `broadcaster_user_id` and `slug`.
    pub async fn fetch_authenticated_channel(&self) -> Result<(i64, String, bool), KickError> {
        let token = self.get_valid_access_token().await?;
        let (api_base, http_client) = {
            let st = self.inner.state.lock();
            (
                st.public_api_url.trim_end_matches('/').to_string(),
                st.http_client.clone(),
            )
        };
        let api_base = if api_base.is_empty() {
            DEFAULT_KICK_PUBLIC_API_BASE_URL.to_string()
        } else {
            api_base
        };

        let endpoint = format!("{api_base}/channels");
        let mut resp = http_client
            .get(&endpoint)
            .bearer_auth(&token)
            .header("Accept", "application/json")
            .send()
            .await?;

        if resp.status() == reqwest::StatusCode::UNAUTHORIZED {
            let new_tok = self.handle_unauthorized_token(&token).await.map_err(|_| {
                KickError::Other("kick /public/v1/channels HTTP 401 unauthorized".into())
            })?;
            resp = http_client
                .get(&endpoint)
                .bearer_auth(&new_tok)
                .header("Accept", "application/json")
                .send()
                .await?;
        }

        let status = resp.status();
        if status == reqwest::StatusCode::UNAUTHORIZED {
            return Err(KickError::Other(
                "kick /public/v1/channels HTTP 401 unauthorized".into(),
            ));
        }
        if !status.is_success() {
            let body = resp.text().await.unwrap_or_default();
            return Err(KickError::ApiStatus {
                status: status.as_u16(),
                body,
            });
        }

        #[derive(Deserialize)]
        struct StreamObj {
            #[serde(default)]
            is_live: bool,
        }
        #[derive(Deserialize)]
        struct ChannelItem {
            #[serde(default)]
            broadcaster_user_id: i64,
            #[serde(default)]
            slug: String,
            stream: Option<StreamObj>,
        }
        #[derive(Deserialize)]
        struct ChannelsResp {
            #[serde(default)]
            data: Vec<ChannelItem>,
        }

        let parsed: ChannelsResp = resp.json().await?;
        let first = parsed.data.into_iter().next().ok_or_else(|| {
            KickError::Other("no kick channel returned from /public/v1/channels".into())
        })?;

        let broadcaster_user_id = first.broadcaster_user_id;
        let slug = first.slug.trim().to_lowercase();
        let is_live = first.stream.is_some_and(|s| s.is_live);

        if let Ok(mut tok) = self.load_token() {
            if broadcaster_user_id > 0 {
                tok.broadcaster_user_id = broadcaster_user_id;
            }
            if !slug.is_empty() {
                tok.slug = slug.clone();
                if tok.username.is_empty() {
                    tok.username = slug.clone();
                }
            }
            let _ = self.save_token(&tok);
        }

        Ok((broadcaster_user_id, slug, is_live))
    }
}
