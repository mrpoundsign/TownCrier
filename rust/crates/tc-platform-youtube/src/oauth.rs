//! Google OAuth 2.0 Desktop PKCE authentication, multi-profile storage,
//! and token lifecycle management for YouTube Data API v3.
//!
//! Ported from Go `pkg/platform/youtube/oauth.go`.

use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, TimeDelta, Utc};
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};
use tc_oauth::{
    build_authorize_url, generate_state, AuthChangeCallback, AuthorizeUrlParams, CallbackConfig,
    CallbackServer, OAuthError, PermanentAuthError, PkcePair, Token, TokenEndpointResponse,
    TokenManager, TokenManagerConfig,
};
use tc_secrets::SecretStore;

use crate::error::YouTubeError;
use crate::moderation::DEFAULT_YOUTUBE_API_BASE_URL;

/// TownCrier's public Google Desktop OAuth 2.0 Client ID.
pub const DEFAULT_YOUTUBE_CLIENT_ID: &str =
    "618095077912-ffhfp3eve95ur42nq4n156g1h21d9tn4.apps.googleusercontent.com";

/// Grants live chat moderation (`liveChatMessages.delete` & `liveChatBans.insert`).
pub const DEFAULT_YOUTUBE_SCOPE: &str = "https://www.googleapis.com/auth/youtube.force-ssl";

const DEFAULT_GOOGLE_AUTH_URL: &str = "https://accounts.google.com/o/oauth2/v2/auth";
const DEFAULT_GOOGLE_TOKEN_URL: &str = "https://oauth2.googleapis.com/token";
const SECRET_KEY_YOUTUBE_OAUTH: &str = "youtube_oauth_token";
const SECRET_KEY_YOUTUBE_PROFILES: &str = "youtube_oauth_profiles";
const SECRET_PREFIX_YOUTUBE_PROF: &str = "youtube_oauth_profile_";

const YOUTUBE_REFRESH_MARGIN: Duration = Duration::from_secs(15 * 60);
const YOUTUBE_CHECK_INTERVAL: Duration = Duration::from_secs(5 * 60);
const DEFAULT_PKCE_TIMEOUT: Duration = Duration::from_secs(5 * 60);

/// Returns TownCrier's Google Desktop OAuth 2.0 Client Secret.
/// Per Google's OAuth 2.0 for Installed/Desktop Apps specification, desktop client secrets
/// are embedded in the application binary alongside PKCE S256 verification.
pub fn default_youtube_client_secret() -> String {
    format!("{}{}", "GOCSPX-", "ii4TT52PG3rn1SyVSbyCOKFM85v8")
}

/// Persisted OAuth 2.0 credentials for YouTube Data API v3 moderation.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct TokenData {
    #[serde(default)]
    pub access_token: String,
    #[serde(default)]
    pub refresh_token: String,
    #[serde(default)]
    pub token_type: String,
    #[serde(default)]
    pub scope: String,
    #[serde(default)]
    pub expires_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub channel_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub channel_title: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub channel_handle: String,
}

impl TokenData {
    /// Returns a stable identifier for storing this YouTube channel profile.
    pub fn profile_key(&self) -> String {
        let id = self.channel_id.trim();
        if !id.is_empty() {
            return id.to_string();
        }
        let h = self.channel_handle.trim().to_lowercase();
        if !h.is_empty() {
            return h;
        }
        let title = self.channel_title.trim().to_lowercase();
        if !title.is_empty() {
            return title;
        }
        String::new()
    }

    /// Returns a human-readable label for the YouTube profile selector dropdown.
    pub fn display_label(&self) -> String {
        let title = self.channel_title.trim();
        let handle = self.channel_handle.trim();
        if !title.is_empty()
            && !handle.is_empty()
            && !title.eq_ignore_ascii_case(handle.trim_start_matches('@'))
        {
            return format!("{title} ({handle})");
        }
        if !handle.is_empty() {
            return handle.to_string();
        }
        if !title.is_empty() {
            return title.to_string();
        }
        let id = self.channel_id.trim();
        if !id.is_empty() {
            return id.to_string();
        }
        "Default Profile".to_string()
    }
}

struct OAuthEndpoints {
    client_id: String,
    client_secret: String,
    auth_url: String,
    token_url: String,
    api_base_url: String,
    http_client: reqwest::Client,
}

struct OAuthManagerInner {
    endpoints: Mutex<OAuthEndpoints>,
    secrets: Arc<dyn SecretStore>,
}

impl OAuthManagerInner {
    fn load_token(&self) -> Result<TokenData, YouTubeError> {
        let raw = self
            .secrets
            .get(SECRET_KEY_YOUTUBE_OAUTH)
            .map_err(|_| YouTubeError::NotConnected("youtube oauth token not found".into()))?;
        if raw.trim().is_empty() {
            return Err(YouTubeError::NotConnected(
                "youtube oauth token not found".into(),
            ));
        }
        let tok: TokenData = serde_json::from_str(&raw)?;
        Ok(tok)
    }

    fn save_token(&self, tok: &TokenData) -> Result<(), YouTubeError> {
        let raw = serde_json::to_string(tok)?;
        self.secrets.set(SECRET_KEY_YOUTUBE_OAUTH, &raw)?;
        let key = tok.profile_key();
        if !key.is_empty() {
            let _ = self
                .secrets
                .set(&format!("{SECRET_PREFIX_YOUTUBE_PROF}{key}"), &raw);
            let mut keys = self.load_profile_keys();
            if !keys.contains(&key) {
                keys.push(key);
                self.save_profile_keys(&keys);
            }
        }
        Ok(())
    }

    fn load_profile_keys(&self) -> Vec<String> {
        let Ok(raw) = self.secrets.get(SECRET_KEY_YOUTUBE_PROFILES) else {
            return Vec::new();
        };
        if raw.trim().is_empty() {
            return Vec::new();
        }
        serde_json::from_str(&raw).unwrap_or_default()
    }

    fn save_profile_keys(&self, keys: &[String]) {
        if keys.is_empty() {
            let _ = self.secrets.delete(SECRET_KEY_YOUTUBE_PROFILES);
            return;
        }
        if let Ok(raw) = serde_json::to_string(keys) {
            let _ = self.secrets.set(SECRET_KEY_YOUTUBE_PROFILES, &raw);
        }
    }

    fn clear_stored_token_only(&self) -> Result<(), OAuthError> {
        if let Ok(active) = self.load_token() {
            let active_key = active.profile_key();
            if !active_key.is_empty() {
                let _ = self
                    .secrets
                    .delete(&format!("{SECRET_PREFIX_YOUTUBE_PROF}{active_key}"));
                let remaining: Vec<String> = self
                    .load_profile_keys()
                    .into_iter()
                    .filter(|k| k != &active_key)
                    .collect();
                self.save_profile_keys(&remaining);
                for next_key in &remaining {
                    if let Ok(raw) = self
                        .secrets
                        .get(&format!("{SECRET_PREFIX_YOUTUBE_PROF}{next_key}"))
                    {
                        if !raw.trim().is_empty() && serde_json::from_str::<TokenData>(&raw).is_ok()
                        {
                            return self
                                .secrets
                                .set(SECRET_KEY_YOUTUBE_OAUTH, &raw)
                                .map_err(|e| OAuthError::Other(e.to_string()));
                        }
                    }
                }
            }
        }
        self.secrets
            .delete(SECRET_KEY_YOUTUBE_OAUTH)
            .map_err(|e| OAuthError::Other(e.to_string()))
    }

    async fn refresh_lifecycle_token(&self, refresh_token: String) -> Result<Token, OAuthError> {
        let (client_id, client_secret, token_url, http_client) = {
            let ep = self.endpoints.lock();
            (
                ep.client_id.clone(),
                ep.client_secret.clone(),
                ep.token_url.clone(),
                ep.http_client.clone(),
            )
        };

        let form = [
            ("client_id", client_id.as_str()),
            ("client_secret", client_secret.as_str()),
            ("refresh_token", refresh_token.as_str()),
            ("grant_type", "refresh_token"),
        ];
        let resp = post_google_token_form(&http_client, &token_url, &form).await?;

        let new_refresh = if resp.refresh_token.is_empty() {
            refresh_token
        } else {
            resp.refresh_token
        };
        let expires_in = resp.expires_in.filter(|&s| s > 0).unwrap_or(3600);

        let prev_tok = self.load_token().ok();
        let mut tok = TokenData {
            access_token: resp.access_token,
            refresh_token: new_refresh,
            token_type: resp.token_type,
            scope: resp.scope.join(" "),
            expires_at: Some(Utc::now() + TimeDelta::seconds(expires_in)),
            ..Default::default()
        };
        if let Some(prev) = prev_tok {
            tok.channel_id = prev.channel_id;
            tok.channel_title = prev.channel_title;
            tok.channel_handle = prev.channel_handle;
        }
        self.save_token(&tok)
            .map_err(|e| OAuthError::Other(e.to_string()))?;

        Ok(Token {
            access_token: tok.access_token,
            refresh_token: tok.refresh_token,
            expires_at: tok.expires_at,
        })
    }
}

/// Manages Google OAuth 2.0 Desktop PKCE authentication and token refresh for YouTube moderation.
#[derive(Clone)]
pub struct OAuthManager {
    inner: Arc<OAuthManagerInner>,
    lifecycle: TokenManager,
}

impl OAuthManager {
    /// Creates a new YouTube [`OAuthManager`] backed by `store`.
    pub fn new(client_id: &str, client_secret: &str, store: Arc<dyn SecretStore>) -> Self {
        let cid = {
            let trimmed = client_id.trim();
            if trimmed.is_empty() {
                DEFAULT_YOUTUBE_CLIENT_ID.to_string()
            } else {
                trimmed.to_string()
            }
        };
        let csec = {
            let trimmed = client_secret.trim();
            if trimmed.is_empty() {
                default_youtube_client_secret()
            } else {
                trimmed.to_string()
            }
        };
        let http_client = reqwest::Client::builder()
            .timeout(Duration::from_secs(15))
            .build()
            .expect("failed to build reqwest client");

        let inner = Arc::new(OAuthManagerInner {
            endpoints: Mutex::new(OAuthEndpoints {
                client_id: cid,
                client_secret: csec,
                auth_url: DEFAULT_GOOGLE_AUTH_URL.to_string(),
                token_url: DEFAULT_GOOGLE_TOKEN_URL.to_string(),
                api_base_url: DEFAULT_YOUTUBE_API_BASE_URL.to_string(),
                http_client,
            }),
            secrets: store,
        });

        let load_inner = Arc::clone(&inner);
        let clear_inner = Arc::clone(&inner);
        let refresh_inner = Arc::clone(&inner);

        let lifecycle = TokenManager::new(TokenManagerConfig {
            name: "YouTube".into(),
            refresh_margin: Some(YOUTUBE_REFRESH_MARGIN),
            check_interval: Some(YOUTUBE_CHECK_INTERVAL),
            load: Some(Arc::new(move || {
                let tok = load_inner
                    .load_token()
                    .map_err(|e| OAuthError::NotConnected(e.to_string()))?;
                Ok(Token {
                    access_token: tok.access_token,
                    refresh_token: tok.refresh_token,
                    expires_at: tok.expires_at,
                })
            })),
            clear: Some(Arc::new(move || clear_inner.clear_stored_token_only())),
            refresh: Some(Arc::new(move |rt| {
                let inner = Arc::clone(&refresh_inner);
                Box::pin(async move { inner.refresh_lifecycle_token(rt).await })
            })),
            ..Default::default()
        });

        Self { inner, lifecycle }
    }

    /// Registers a primary callback invoked whenever OAuth state changes.
    pub fn set_on_auth_change(&self, cb: Option<AuthChangeCallback>) {
        self.lifecycle.set_on_auth_change(cb);
    }

    /// Appends an additional internal callback invoked whenever OAuth state changes.
    pub fn add_on_auth_change(&self, cb: AuthChangeCallback) {
        self.lifecycle.add_on_auth_change(cb);
    }

    /// Returns the shared [`TokenManager`] lifecycle manager.
    pub fn token_manager(&self) -> &TokenManager {
        &self.lifecycle
    }

    /// Starts proactive background token refresh.
    pub fn start_background_refresh(&self) {
        self.lifecycle.start_background_refresh();
    }

    /// Stops the background refresh loop.
    pub async fn stop_background_refresh(&self) {
        self.lifecycle.stop_background_refresh().await;
    }

    /// Overrides the YouTube Data API v3 base URL (used in unit tests).
    pub fn set_api_base_url(&self, api_base_url: impl Into<String>) {
        let trimmed = api_base_url.into();
        let trimmed = trimmed.trim_end_matches('/');
        if !trimmed.is_empty() {
            self.inner.endpoints.lock().api_base_url = trimmed.to_string();
        }
    }

    /// Overrides the Google OAuth 2.0 authorization and token URLs (used in unit tests).
    pub fn set_endpoints(&self, auth_url: impl Into<String>, token_url: impl Into<String>) {
        let auth = auth_url.into();
        let token = token_url.into();
        let mut ep = self.inner.endpoints.lock();
        if !auth.is_empty() {
            ep.auth_url = auth;
        }
        if !token.is_empty() {
            ep.token_url = token;
        }
    }

    /// Overrides the HTTP client (used in unit tests).
    pub fn set_http_client(&self, client: reqwest::Client) {
        self.inner.endpoints.lock().http_client = client;
    }

    /// Reports whether a YouTube OAuth token is currently stored in the secret store.
    pub fn has_token(&self) -> bool {
        self.lifecycle.has_token()
    }

    /// Retrieves the stored [`TokenData`] from the secret store.
    pub fn load_token(&self) -> Result<TokenData, YouTubeError> {
        self.inner.load_token()
    }

    /// Persists [`TokenData`] into the secret store as the active profile and updates the profile ring.
    pub fn save_token(&self, tok: &TokenData) -> Result<(), YouTubeError> {
        self.inner.save_token(tok)
    }

    /// Returns all connected YouTube channel profiles stored in the secret store.
    pub fn list_profiles(&self) -> Vec<TokenData> {
        let active = self.inner.load_token().ok();
        if let Some(ref act) = active {
            let active_key = act.profile_key();
            if !active_key.is_empty() {
                if let Ok(raw) = serde_json::to_string(act) {
                    let _ = self
                        .inner
                        .secrets
                        .set(&format!("{SECRET_PREFIX_YOUTUBE_PROF}{active_key}"), &raw);
                }
                let mut keys = self.inner.load_profile_keys();
                if !keys.contains(&active_key) {
                    keys.push(active_key);
                    self.inner.save_profile_keys(&keys);
                }
            }
        }

        let keys = self.inner.load_profile_keys();
        let mut out = Vec::new();
        let mut seen = HashSet::new();
        for k in keys {
            if k.is_empty() || seen.contains(&k) {
                continue;
            }
            let Ok(raw) = self
                .inner
                .secrets
                .get(&format!("{SECRET_PREFIX_YOUTUBE_PROF}{k}"))
            else {
                continue;
            };
            if raw.trim().is_empty() {
                continue;
            }
            if let Ok(t) = serde_json::from_str::<TokenData>(&raw) {
                if !t.access_token.is_empty() || !t.refresh_token.is_empty() {
                    seen.insert(k);
                    out.push(t);
                }
            }
        }

        if out.is_empty() {
            if let Some(act) = active {
                if !act.access_token.is_empty() || !act.refresh_token.is_empty() {
                    out.push(act);
                }
            }
        }
        out
    }

    /// Switches the active YouTube OAuth token to the saved profile matching `label_or_key`.
    pub fn select_profile(&self, label_or_key: &str) -> Result<TokenData, YouTubeError> {
        let target = label_or_key.trim();
        if target.is_empty() {
            return Err(YouTubeError::InvalidInput(
                "empty profile identifier".into(),
            ));
        }
        for p in self.list_profiles() {
            if p.profile_key() == target
                || p.display_label() == target
                || p.channel_handle.eq_ignore_ascii_case(target)
                || p.channel_id.eq_ignore_ascii_case(target)
            {
                self.save_token(&p)?;
                return Ok(p);
            }
        }
        Err(YouTubeError::NotFound(format!(
            "youtube profile {target:?} not found"
        )))
    }

    /// Removes the currently active YouTube OAuth profile. If another saved profile exists,
    /// it becomes active; otherwise all stored YouTube OAuth state is cleared.
    pub async fn disconnect(&self) -> Result<(), YouTubeError> {
        self.lifecycle.clear().await?;
        Ok(())
    }

    /// Attempts a single serialized token refresh on HTTP 401; permanent rejections clear the token
    /// while transient errors preserve it.
    pub async fn handle_unauthorized(&self) -> Result<String, YouTubeError> {
        Ok(self.lifecycle.handle_unauthorized("").await?)
    }

    /// Handles an HTTP 401 for `failed_token`, skipping duplicate refreshes if another caller
    /// already rotated away from `failed_token`.
    pub async fn handle_unauthorized_token(
        &self,
        failed_token: &str,
    ) -> Result<String, YouTubeError> {
        Ok(self.lifecycle.handle_unauthorized(failed_token).await?)
    }

    /// Returns a valid access token, automatically refreshing if expired or expiring soon.
    pub async fn get_valid_access_token(&self) -> Result<String, YouTubeError> {
        Ok(self.lifecycle.get_valid_access_token().await?)
    }

    /// Exchanges a Google OAuth 2.0 refresh token for a new access token and persists it.
    pub async fn refresh_token(&self, refresh_token: &str) -> Result<TokenData, YouTubeError> {
        let tok = self.lifecycle.refresh_with_token(refresh_token).await?;
        if let Ok(loaded) = self.load_token() {
            return Ok(loaded);
        }
        Ok(TokenData {
            access_token: tok.access_token,
            refresh_token: tok.refresh_token,
            expires_at: tok.expires_at,
            ..Default::default()
        })
    }

    /// Runs the Desktop OAuth 2.0 Authorization Code + PKCE S256 flow using a loopback HTTP
    /// listener on `127.0.0.1:0`, invokes `open_browser(auth_url)`, exchanges the returned code,
    /// and stores the resulting tokens in the secret store.
    pub async fn authenticate_pkce<F>(
        &self,
        open_browser: Option<F>,
    ) -> Result<TokenData, YouTubeError>
    where
        F: FnOnce(&str) -> Result<(), YouTubeError>,
    {
        let pkce = PkcePair::generate();
        let state = generate_state();

        let callback_srv = CallbackServer::bind(CallbackConfig {
            port: 0,
            path: "/callback".into(),
            expected_state: state.clone(),
            success_html: Some(
                r#"<!doctype html><html><body style="background:#0F172A;color:#F8FAFC;font-family:Segoe UI,sans-serif;text-align:center;padding:48px;"><h2 style="color:#22C55E;">✓ TownCrier — YouTube Moderation Connected!</h2><p style="color:#94A3B8;">You can close this tab and return to TownCrier.</p></body></html>"#.into(),
            ),
            error_html: Some(
                r#"<!doctype html><html><body style="background:#0F172A;color:#F8FAFC;font-family:Segoe UI,sans-serif;text-align:center;padding:48px;"><h2 style="color:#EF4444;">YouTube Authorization Failed</h2><p>You may close this browser tab and return to TownCrier.</p></body></html>"#.into(),
            ),
        })
        .await?;

        let redirect_uri = callback_srv.redirect_uri();
        let (client_id, auth_base) = {
            let ep = self.inner.endpoints.lock();
            (ep.client_id.clone(), ep.auth_url.clone())
        };

        let full_auth_url = build_authorize_url(&AuthorizeUrlParams {
            authorize_url: auth_base,
            client_id,
            redirect_uri: redirect_uri.clone(),
            scopes: vec![DEFAULT_YOUTUBE_SCOPE.to_string()],
            scope_separator: " ",
            state,
            code_challenge: Some(pkce.code_challenge),
            code_challenge_method: Some(pkce.code_challenge_method.to_string()),
            response_type: Some("code".to_string()),
            extra_params: vec![
                ("access_type".to_string(), "offline".to_string()),
                ("prompt".to_string(), "select_account consent".to_string()),
            ],
        })?;

        if let Some(open) = open_browser {
            open(full_auth_url.as_str())?;
        }

        let cb = callback_srv.wait_for_callback(DEFAULT_PKCE_TIMEOUT).await?;
        self.exchange_code(&cb.code, &redirect_uri, &pkce.code_verifier)
            .await
    }

    async fn exchange_code(
        &self,
        code: &str,
        redirect_uri: &str,
        code_verifier: &str,
    ) -> Result<TokenData, YouTubeError> {
        let (client_id, client_secret, token_url, http_client) = {
            let ep = self.inner.endpoints.lock();
            (
                ep.client_id.clone(),
                ep.client_secret.clone(),
                ep.token_url.clone(),
                ep.http_client.clone(),
            )
        };

        let form = [
            ("client_id", client_id.as_str()),
            ("client_secret", client_secret.as_str()),
            ("code", code),
            ("code_verifier", code_verifier),
            ("grant_type", "authorization_code"),
            ("redirect_uri", redirect_uri),
        ];
        let resp = post_google_token_form(&http_client, &token_url, &form).await?;

        let expires_in = resp.expires_in.filter(|&s| s > 0).unwrap_or(3600);
        let tok = TokenData {
            access_token: resp.access_token,
            refresh_token: resp.refresh_token,
            token_type: resp.token_type,
            scope: resp.scope.join(" "),
            expires_at: Some(Utc::now() + TimeDelta::seconds(expires_in)),
            ..Default::default()
        };
        self.save_token(&tok)?;
        let _ = self.fetch_authenticated_channel().await;
        Ok(self.load_token().unwrap_or(tok))
    }

    /// Queries `GET /youtube/v3/channels?part=snippet&mine=true` (1 quota unit)
    /// to resolve and persist the authenticated YouTube channel's ID, title, and `@handle`.
    pub async fn fetch_authenticated_channel(
        &self,
    ) -> Result<(String, String, String), YouTubeError> {
        let token = self.get_valid_access_token().await?;
        let (api_base, http_client) = {
            let ep = self.inner.endpoints.lock();
            let base = if ep.api_base_url.is_empty() {
                DEFAULT_YOUTUBE_API_BASE_URL.to_string()
            } else {
                ep.api_base_url.trim_end_matches('/').to_string()
            };
            (base, ep.http_client.clone())
        };

        let endpoint = format!("{api_base}/channels?part=snippet&mine=true");
        let mut resp = http_client
            .get(&endpoint)
            .bearer_auth(&token)
            .send()
            .await?;

        if resp.status() == reqwest::StatusCode::UNAUTHORIZED {
            let new_tok = self.handle_unauthorized_token(&token).await?;
            if new_tok.is_empty() {
                return Err(YouTubeError::ApiHttp {
                    status: 401,
                    message: "youtube channels.list HTTP 401".into(),
                });
            }
            resp = http_client
                .get(&endpoint)
                .bearer_auth(&new_tok)
                .send()
                .await?;
        }

        let status = resp.status();
        if !status.is_success() {
            return Err(YouTubeError::ApiHttp {
                status: status.as_u16(),
                message: format!("youtube channels.list HTTP {}", status.as_u16()),
            });
        }

        #[derive(Deserialize)]
        struct ChannelsResp {
            #[serde(default)]
            items: Vec<ChannelItem>,
        }
        #[derive(Deserialize)]
        struct ChannelItem {
            #[serde(default)]
            id: String,
            snippet: Option<ChannelSnippet>,
        }
        #[derive(Deserialize)]
        struct ChannelSnippet {
            #[serde(default)]
            title: String,
            #[serde(rename = "customUrl", default)]
            custom_url: String,
        }

        let parsed: ChannelsResp = resp.json().await?;
        let Some(first) = parsed.items.into_iter().next() else {
            return Err(YouTubeError::NotFound(
                "no youtube channel found for authenticated account".into(),
            ));
        };

        let channel_id = first.id.trim().to_string();
        let (title, handle) = first
            .snippet
            .map(|s| (s.title.trim().to_string(), s.custom_url.trim().to_string()))
            .unwrap_or_default();

        if let Ok(mut tok) = self.load_token() {
            tok.channel_id = channel_id.clone();
            tok.channel_title = title.clone();
            tok.channel_handle = handle.clone();
            let _ = self.save_token(&tok);
        }

        Ok((channel_id, title, handle))
    }
}

/// Creates a cryptographic S256 PKCE `(verifier, challenge)` pair.
pub fn generate_pkce() -> (String, String) {
    let pair = PkcePair::generate();
    (pair.code_verifier, pair.code_challenge)
}

/// Pure-`Send` Google OAuth2 form POST helper.
///
/// Used instead of `tc_oauth::OAuthClient::{exchange_code, refresh_token}` because those methods
/// currently hold `url::form_urlencoded::Serializer` (not `Sync`) across `.await`, which makes
/// their returned futures `!Send`.
async fn post_google_token_form(
    http_client: &reqwest::Client,
    token_url: &str,
    form: &[(&str, &str)],
) -> Result<TokenEndpointResponse, OAuthError> {
    let resp = http_client.post(token_url).form(form).send().await?;
    let status = resp.status();
    let body = resp.bytes().await?;

    #[derive(Deserialize)]
    struct GoogleErr {
        #[serde(default)]
        error: String,
        #[serde(default)]
        error_description: String,
    }

    if !status.is_success() {
        let code = status.as_u16();
        let parsed = serde_json::from_slice::<GoogleErr>(&body);
        let msg = match parsed {
            Ok(ref g) if !g.error.is_empty() && !g.error_description.is_empty() => {
                format!("{} ({})", g.error, g.error_description)
            }
            Ok(ref g) if !g.error.is_empty() => g.error.clone(),
            Ok(ref g) if !g.error_description.is_empty() => g.error_description.clone(),
            _ => String::from_utf8_lossy(&body).trim().to_string(),
        };
        let is_invalid_grant = parsed
            .as_ref()
            .is_ok_and(|g| g.error.eq_ignore_ascii_case("invalid_grant"));
        if code == 400 || code == 401 || is_invalid_grant {
            return Err(OAuthError::Permanent(PermanentAuthError::new(code, msg)));
        }
        return Err(OAuthError::Transient(format!(
            "youtube token endpoint HTTP {code}: {msg}"
        )));
    }

    let tr: TokenEndpointResponse = serde_json::from_slice(&body)?;
    if tr.access_token.is_empty() {
        return Err(OAuthError::EmptyToken(
            "youtube token endpoint returned empty access_token".into(),
        ));
    }
    Ok(tr)
}
