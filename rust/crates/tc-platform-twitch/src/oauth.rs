//! Twitch Device Code OAuth manager, scope definitions, token storage, and
//! `tc-oauth::TokenManager` lifecycle wiring.
//!
//! Ported from Go `pkg/platform/twitch/oauth.go`.

use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, TimeZone, Utc};
use parking_lot::RwLock;
use serde::{Deserialize, Serialize};
use tc_oauth::{
    AuthChangeCallback, OAuthError, PermanentAuthError, Token, TokenManager, TokenManagerConfig,
    ValidationResult,
};
use tc_secrets::SecretStore;
use tracing::{debug, info, warn};

use crate::eventsub::{DEFAULT_HELIX_BASE_URL, DEFAULT_OAUTH_VALIDATE_URL};
use crate::TwitchError;

pub const DEFAULT_TWITCH_CLIENT_ID: &str = "7i52sdpwfxk26fdt672bsoxcoaenno";
pub const DEFAULT_TWITCH_DEVICE_ENDPOINT: &str = "https://id.twitch.tv/oauth2/device";
pub const DEFAULT_TWITCH_TOKEN_ENDPOINT: &str = "https://id.twitch.tv/oauth2/token";
pub const DEFAULT_TWITCH_PUBLIC_CLIENT_ID: &str = "kimne78kx3ncx6brgo4mv6wki5h1ko";

pub const SECRET_TWITCH_ACCESS_TOKEN: &str = "twitch_access_token";
pub const SECRET_TWITCH_REFRESH_TOKEN: &str = "twitch_refresh_token";
pub const SECRET_TWITCH_TOKEN_EXPIRY: &str = "twitch_token_expiry";
pub const SECRET_TWITCH_USER_ID: &str = "twitch_user_id";
pub const SECRET_TWITCH_USER_LOGIN: &str = "twitch_user_login";
pub const SECRET_TWITCH_DISPLAY_NAME: &str = "twitch_display_name";
pub const SECRET_TWITCH_SCOPES: &str = "twitch_scopes";

const TWITCH_REFRESH_MARGIN: Duration = Duration::from_secs(15 * 60);
const TWITCH_CHECK_INTERVAL: Duration = Duration::from_secs(5 * 60);
const TWITCH_VALIDATE_INTERVAL: Duration = Duration::from_secs(55 * 60);

/// Additional OAuth scopes needed by Bot Automation outbound actions.
pub const BOT_WRITE_TWITCH_SCOPES: &[&str] = &[
    "user:write:chat",
    "user:manage:whispers",
    "moderator:manage:announcements",
    "moderator:manage:shoutouts",
    "moderator:manage:warnings",
    "channel:manage:redemptions",
    "clips:edit",
    "channel:manage:broadcast",
    "moderator:manage:chat_settings",
    "moderator:manage:shield_mode",
    "channel:edit:commercial",
    "channel:manage:raids",
    "channel:manage:polls",
    "channel:manage:predictions",
    "channel:manage:moderators",
    "channel:manage:vips",
];

/// Permissions requested for the optional secondary Twitch Bot account.
pub const BOT_ACCOUNT_TWITCH_SCOPES: &[&str] = &[
    "user:read:chat",
    "user:write:chat",
    "user:manage:whispers",
    "moderator:manage:announcements",
    "moderator:manage:shoutouts",
    "moderator:manage:chat_messages",
    "moderator:manage:chat_settings",
    "moderator:manage:shield_mode",
    "moderator:manage:banned_users",
    "moderator:manage:warnings",
];

/// Required permissions for stream chat reading, alerts, moderation, and bot automation.
pub const DEFAULT_TWITCH_SCOPES: &[&str] = &[
    "user:read:chat",
    "user:write:chat",
    "user:manage:whispers",
    "bits:read",
    "channel:read:subscriptions",
    "channel:read:redemptions",
    "channel:manage:redemptions",
    "channel:manage:broadcast",
    "channel:edit:commercial",
    "channel:manage:raids",
    "channel:manage:polls",
    "channel:manage:predictions",
    "channel:manage:moderators",
    "channel:manage:vips",
    "clips:edit",
    "moderator:read:chat_messages",
    "moderator:read:followers",
    "moderator:manage:chat_messages",
    "moderator:manage:chat_settings",
    "moderator:manage:shield_mode",
    "moderator:manage:banned_users",
    "moderator:manage:automod",
    "moderator:manage:announcements",
    "moderator:manage:shoutouts",
    "moderator:manage:warnings",
];

/// Returns the Twitch OAuth scopes required to execute a Twitch bot platform action.
pub fn required_scopes_for_action(operation: &str) -> &'static [&'static str] {
    match operation.trim().to_ascii_lowercase().as_str() {
        "shoutout" => &["moderator:manage:shoutouts"],
        "announcement" => &["moderator:manage:announcements"],
        "create_clip" => &["clips:edit"],
        "stream_marker" | "update_channel_info" | "add_channel_tag" | "remove_channel_tag" => {
            &["channel:manage:broadcast"]
        }
        "toggle_reward" | "toggle_reward_group" | "update_reward" => {
            &["channel:manage:redemptions"]
        }
        "clear_chat" => &["moderator:manage:chat_messages"],
        "chat_mode" => &["moderator:manage:chat_settings"],
        "shield_mode" => &["moderator:manage:shield_mode"],
        "commercial" => &["channel:edit:commercial"],
        "raid" => &["channel:manage:raids"],
        "follow_age" | "follower_count" => &["moderator:read:followers"],
        "random_users" | "present_user" => &["moderator:read:chatters"],
        "add_blocked_term" => &["moderator:manage:blocked_terms"],
        "create_poll" | "end_poll" => &["channel:manage:polls"],
        "create_prediction" | "end_prediction" => &["channel:manage:predictions"],
        "whisper" => &["user:manage:whispers"],
        "warn_user" => &["moderator:manage:warnings"],
        "add_moderator" | "remove_moderator" => &["channel:manage:moderators"],
        "add_vip" | "remove_vip" | "list_vips" => &["channel:manage:vips"],
        _ => &[],
    }
}

/// Response from Twitch's device authorization endpoint (RFC 8628).
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct DeviceCodeResponse {
    pub device_code: String,
    pub user_code: String,
    pub verification_uri: String,
    #[serde(default)]
    pub expires_in: i64,
    #[serde(default)]
    pub interval: i64,
}

/// OAuth token response from Twitch.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct TokenResponse {
    pub access_token: String,
    #[serde(default)]
    pub refresh_token: String,
    #[serde(default)]
    pub expires_in: i64,
    #[serde(default)]
    pub token_type: String,
    #[serde(default)]
    pub scope: Vec<String>,
    #[serde(default)]
    pub message: String,
    #[serde(default)]
    pub status: i32,
}

struct OAuthConfigState {
    client_id: String,
    prefix: String,
    default_scopes: Vec<String>,
    device_endpoint: String,
    token_endpoint: String,
    validate_endpoint: String,
    helix_base_url: String,
    http_client: reqwest::Client,
}

struct OAuthInner {
    state: RwLock<OAuthConfigState>,
    store: Arc<dyn SecretStore>,
}

impl OAuthInner {
    fn key(&self, field: &str) -> String {
        let p = &self.state.read().prefix;
        let prefix = if p.is_empty() { "twitch_" } else { p.as_str() };
        format!("{prefix}{field}")
    }

    fn load_lifecycle_token(&self) -> Result<Token, OAuthError> {
        let access_tok = self
            .store
            .get(&self.key("access_token"))
            .unwrap_or_default();
        let refresh_tok = self
            .store
            .get(&self.key("refresh_token"))
            .unwrap_or_default();
        if access_tok.is_empty() && refresh_tok.is_empty() {
            return Err(OAuthError::NotConnected(
                "no Twitch access token stored".into(),
            ));
        }
        let expires_at = self
            .store
            .get(&self.key("token_expiry"))
            .ok()
            .and_then(|s| s.parse::<i64>().ok())
            .filter(|&v| v > 0)
            .and_then(|v| Utc.timestamp_opt(v, 0).single());
        Ok(Token {
            access_token: access_tok,
            refresh_token: refresh_tok,
            expires_at,
        })
    }

    fn clear_stored_tokens_only(&self) -> Result<(), OAuthError> {
        for field in [
            "access_token",
            "refresh_token",
            "token_expiry",
            "user_id",
            "user_login",
            "display_name",
            "scopes",
        ] {
            let _ = self.store.delete(&self.key(field));
        }
        Ok(())
    }

    fn update_stored_expiry(&self, expires_at: DateTime<Utc>) -> Result<(), OAuthError> {
        let _ = self.store.set(
            &self.key("token_expiry"),
            &expires_at.timestamp().to_string(),
        );
        Ok(())
    }

    fn save_tokens(&self, tokens: &TokenResponse) -> Result<(), TwitchError> {
        if tokens.access_token.is_empty() {
            return Err(TwitchError::InvalidInput(
                "empty tokens cannot be saved".into(),
            ));
        }
        self.store
            .set(&self.key("access_token"), &tokens.access_token)?;
        if !tokens.refresh_token.is_empty() {
            self.store
                .set(&self.key("refresh_token"), &tokens.refresh_token)?;
        }
        if tokens.expires_in > 0 {
            let exp = Utc::now().timestamp() + tokens.expires_in;
            let _ = self.store.set(&self.key("token_expiry"), &exp.to_string());
        } else {
            let _ = self.store.delete(&self.key("token_expiry"));
        }
        if !tokens.scope.is_empty() {
            let _ = self.store.set(&self.key("scopes"), &tokens.scope.join(" "));
        }
        Ok(())
    }

    async fn refresh_lifecycle_token(&self, refresh_token: String) -> Result<Token, OAuthError> {
        let (endpoint, client_id, client) = {
            let st = self.state.read();
            (
                st.token_endpoint.clone(),
                st.client_id.clone(),
                st.http_client.clone(),
            )
        };

        let resp = client
            .post(&endpoint)
            .form(&[
                ("client_id", client_id.as_str()),
                ("grant_type", "refresh_token"),
                ("refresh_token", refresh_token.as_str()),
            ])
            .send()
            .await?;

        let status = resp.status();
        let body = resp.bytes().await?;
        if status != reqwest::StatusCode::OK {
            #[derive(Deserialize)]
            struct ErrResp {
                #[serde(default)]
                message: String,
            }
            let err_msg = serde_json::from_slice::<ErrResp>(&body)
                .map(|e| e.message)
                .unwrap_or_default();
            if status == reqwest::StatusCode::BAD_REQUEST
                || status == reqwest::StatusCode::UNAUTHORIZED
            {
                return Err(OAuthError::Permanent(PermanentAuthError::new(
                    status.as_u16(),
                    err_msg,
                )));
            }
            return Err(OAuthError::Transient(format!(
                "refresh failed (status {}): {}",
                status.as_u16(),
                err_msg
            )));
        }

        let t_resp = decode_token_response(&body)
            .map_err(|e| OAuthError::Other(format!("decode refresh response: {e}")))?;
        if t_resp.access_token.is_empty() {
            return Err(OAuthError::EmptyToken(
                "refresh response returned empty access token".into(),
            ));
        }

        self.save_tokens(&t_resp)
            .map_err(|e| OAuthError::Other(format!("save refreshed tokens: {e}")))?;

        let new_refresh = if t_resp.refresh_token.is_empty() {
            refresh_token
        } else {
            t_resp.refresh_token
        };
        let expires_at = (t_resp.expires_in > 0)
            .then(|| Utc::now() + chrono::Duration::seconds(t_resp.expires_in));

        Ok(Token {
            access_token: t_resp.access_token,
            refresh_token: new_refresh,
            expires_at,
        })
    }

    async fn validate_lifecycle_token(
        &self,
        access_token: String,
    ) -> Result<ValidationResult, OAuthError> {
        let (validate_url, client) = {
            let st = self.state.read();
            let u = if st.validate_endpoint.trim().is_empty() {
                DEFAULT_OAUTH_VALIDATE_URL.to_string()
            } else {
                st.validate_endpoint.clone()
            };
            (u, st.http_client.clone())
        };

        let resp = client
            .get(&validate_url)
            .header("Authorization", format!("OAuth {access_token}"))
            .send()
            .await?;

        if resp.status() == reqwest::StatusCode::UNAUTHORIZED {
            return Ok(ValidationResult {
                valid: false,
                expires_in: None,
                unauthorized: true,
            });
        }
        if resp.status() != reqwest::StatusCode::OK {
            return Err(OAuthError::Transient(format!(
                "twitch /oauth2/validate HTTP {}",
                resp.status().as_u16()
            )));
        }

        #[derive(Deserialize)]
        struct ValData {
            #[serde(default)]
            user_id: String,
            #[serde(default)]
            login: String,
            #[serde(default)]
            expires_in: i64,
        }
        let val: ValData = resp.json().await?;

        let uid = val.user_id.trim();
        if !uid.is_empty()
            && self
                .store
                .get(&self.key("user_id"))
                .map(|s| s.trim().is_empty())
                .unwrap_or(true)
        {
            let _ = self.store.set(&self.key("user_id"), uid);
        }
        let login = val.login.trim().to_ascii_lowercase();
        if !login.is_empty()
            && self
                .store
                .get(&self.key("user_login"))
                .map(|s| s.trim().is_empty())
                .unwrap_or(true)
        {
            let _ = self.store.set(&self.key("user_login"), &login);
        }

        Ok(ValidationResult {
            valid: true,
            expires_in: (val.expires_in > 0).then(|| Duration::from_secs(val.expires_in as u64)),
            unauthorized: false,
        })
    }
}

/// Manages the Twitch Device Code flow lifecycle, token refreshing, and secure storage.
#[derive(Clone)]
pub struct OAuthManager {
    inner: Arc<OAuthInner>,
    lifecycle: TokenManager,
}

impl OAuthManager {
    /// Creates a new Twitch [`OAuthManager`] with the default broadcaster secret prefix (`"twitch_"`).
    pub fn new(client_id: impl Into<String>, store: Arc<dyn SecretStore>) -> Self {
        Self::new_with_prefix(client_id, store, "twitch_")
    }

    /// Creates a dedicated Twitch [`OAuthManager`] for sending chat as a separate bot account (`"twitch_bot_"`).
    pub fn new_bot(client_id: impl Into<String>, store: Arc<dyn SecretStore>) -> Self {
        let mgr = Self::new_with_prefix(client_id, store, "twitch_bot_");
        mgr.inner.state.write().default_scopes = BOT_ACCOUNT_TWITCH_SCOPES
            .iter()
            .map(|s| (*s).to_string())
            .collect();
        mgr
    }

    /// Creates a Twitch [`OAuthManager`] storing credentials under `key_prefix + "<field>"`.
    pub fn new_with_prefix(
        client_id: impl Into<String>,
        store: Arc<dyn SecretStore>,
        key_prefix: impl Into<String>,
    ) -> Self {
        let raw_cid = client_id.into();
        let client_id = if raw_cid.is_empty() {
            DEFAULT_TWITCH_CLIENT_ID.to_string()
        } else {
            raw_cid
        };
        let mut prefix = key_prefix.into();
        if prefix.is_empty() {
            prefix = "twitch_".to_string();
        }
        if !prefix.ends_with('_') {
            prefix.push('_');
        }
        let is_bot = prefix.to_ascii_lowercase().contains("bot");
        let name = if is_bot { "Twitch Bot" } else { "Twitch" };
        let default_scopes: Vec<String> = if is_bot {
            BOT_ACCOUNT_TWITCH_SCOPES
        } else {
            DEFAULT_TWITCH_SCOPES
        }
        .iter()
        .map(|s| (*s).to_string())
        .collect();

        let http_client = reqwest::Client::builder()
            .timeout(Duration::from_secs(15))
            .build()
            .unwrap_or_default();

        let inner = Arc::new(OAuthInner {
            state: RwLock::new(OAuthConfigState {
                client_id,
                prefix,
                default_scopes,
                device_endpoint: DEFAULT_TWITCH_DEVICE_ENDPOINT.to_string(),
                token_endpoint: DEFAULT_TWITCH_TOKEN_ENDPOINT.to_string(),
                validate_endpoint: DEFAULT_OAUTH_VALIDATE_URL.to_string(),
                helix_base_url: DEFAULT_HELIX_BASE_URL.to_string(),
                http_client,
            }),
            store,
        });

        let i_load = Arc::clone(&inner);
        let i_clear = Arc::clone(&inner);
        let i_ref = Arc::clone(&inner);
        let i_val = Arc::clone(&inner);
        let i_exp = Arc::clone(&inner);

        let lifecycle = TokenManager::new(TokenManagerConfig {
            name: name.to_string(),
            refresh_margin: Some(TWITCH_REFRESH_MARGIN),
            check_interval: Some(TWITCH_CHECK_INTERVAL),
            validate_interval: Some(TWITCH_VALIDATE_INTERVAL),
            load: Some(Arc::new(move || i_load.load_lifecycle_token())),
            clear: Some(Arc::new(move || i_clear.clear_stored_tokens_only())),
            refresh: Some(Arc::new(move |rt| {
                let inner = Arc::clone(&i_ref);
                Box::pin(async move { inner.refresh_lifecycle_token(rt).await })
            })),
            validate: Some(Arc::new(move |at| {
                let inner = Arc::clone(&i_val);
                Box::pin(async move { inner.validate_lifecycle_token(at).await })
            })),
            update_expiry: Some(Arc::new(move |exp| i_exp.update_stored_expiry(exp))),
            ..Default::default()
        });

        Self { inner, lifecycle }
    }

    pub(crate) fn secret_store(&self) -> Arc<dyn SecretStore> {
        Arc::clone(&self.inner.store)
    }

    pub(crate) fn key(&self, field: &str) -> String {
        self.inner.key(field)
    }

    /// Returns the shared [`tc_oauth::TokenManager`].
    pub fn token_manager(&self) -> &TokenManager {
        &self.lifecycle
    }

    /// Starts proactive background token refresh and hourly validation.
    pub fn start_background_refresh(&self) {
        self.lifecycle.start_background_refresh();
    }

    /// Stops the background refresh loop.
    pub async fn stop_background_refresh(&self) {
        self.lifecycle.stop_background_refresh().await;
    }

    /// Overrides the Helix API base URL (used in tests).
    pub fn set_helix_base_url(&self, helix_base_url: impl Into<String>) {
        let u = helix_base_url.into();
        if !u.is_empty() {
            self.inner.state.write().helix_base_url = u.trim_end_matches('/').to_string();
        }
    }

    /// Overrides the Twitch OAuth2 validate URL (used in tests).
    pub fn set_validate_endpoint(&self, validate_endpoint: impl Into<String>) {
        let u = validate_endpoint.into();
        if !u.is_empty() {
            self.inner.state.write().validate_endpoint = u;
        }
    }

    /// Overrides device and token endpoints (primarily for unit testing).
    pub fn set_endpoints(
        &self,
        device_endpoint: impl Into<String>,
        token_endpoint: impl Into<String>,
    ) {
        let mut st = self.inner.state.write();
        st.device_endpoint = device_endpoint.into();
        st.token_endpoint = token_endpoint.into();
    }

    /// Sets a custom HTTP client (primarily for testing).
    pub fn set_http_client(&self, client: reqwest::Client) {
        self.inner.state.write().http_client = client;
    }

    /// Registers a primary UI callback invoked whenever OAuth token state changes.
    pub fn set_on_auth_change(&self, cb: Option<AuthChangeCallback>) {
        self.lifecycle.set_on_auth_change(cb);
    }

    /// Appends an additional internal callback invoked whenever OAuth token state changes.
    pub fn add_on_auth_change(&self, cb: AuthChangeCallback) {
        self.lifecycle.add_on_auth_change(cb);
    }

    /// Returns the configured Twitch client ID.
    pub fn client_id(&self) -> String {
        self.inner.state.read().client_id.clone()
    }

    /// Initiates the RFC 8628 Device Authorization flow with Twitch.
    pub async fn request_device_code(
        &self,
        scopes: &[&str],
    ) -> Result<DeviceCodeResponse, TwitchError> {
        let (endpoint, client_id, client, def_scopes, prefix) = {
            let st = self.inner.state.read();
            (
                st.device_endpoint.clone(),
                st.client_id.clone(),
                st.http_client.clone(),
                st.default_scopes.clone(),
                st.prefix.clone(),
            )
        };

        let scope_str = if scopes.is_empty() {
            if def_scopes.is_empty() {
                DEFAULT_TWITCH_SCOPES.join(" ")
            } else {
                def_scopes.join(" ")
            }
        } else {
            scopes.join(" ")
        };

        let resp = client
            .post(&endpoint)
            .form(&[
                ("client_id", client_id.as_str()),
                ("scopes", scope_str.as_str()),
            ])
            .send()
            .await
            .map_err(|e| {
                warn!("[Twitch OAuth] RequestDeviceCode transport error (prefix={prefix}): {e}");
                TwitchError::Http(e)
            })?;

        let status = resp.status();
        if status != reqwest::StatusCode::OK {
            #[derive(Deserialize)]
            struct ErrResp {
                #[serde(default)]
                message: String,
            }
            let msg = resp
                .json::<ErrResp>()
                .await
                .map(|e| e.message)
                .unwrap_or_default();
            warn!("[Twitch OAuth] RequestDeviceCode rejected (prefix={prefix}, status={status}): {msg}");
            return Err(TwitchError::ApiStatus {
                context: "device code error".into(),
                status: status.as_u16(),
                body: msg,
            });
        }

        let mut d_resp: DeviceCodeResponse = resp.json().await?;
        if d_resp.interval <= 0 {
            d_resp.interval = 5;
        }
        info!(
            "[Twitch OAuth] Device code issued (prefix={prefix}, expires_in={}s)",
            d_resp.expires_in
        );
        Ok(d_resp)
    }

    /// Repeatedly polls the token endpoint until the user authorizes the device code.
    pub async fn poll_token(
        &self,
        device_code: &str,
        interval_secs: i64,
    ) -> Result<TokenResponse, TwitchError> {
        let secs = if interval_secs <= 0 {
            5
        } else {
            interval_secs as u64
        };
        self.poll_token_with_interval(device_code, Duration::from_secs(secs))
            .await
    }

    /// Polls the token endpoint using an explicit [`Duration`] interval.
    pub async fn poll_token_with_interval(
        &self,
        device_code: &str,
        interval: Duration,
    ) -> Result<TokenResponse, TwitchError> {
        let (endpoint, client_id, client, prefix) = {
            let st = self.inner.state.read();
            (
                st.token_endpoint.clone(),
                st.client_id.clone(),
                st.http_client.clone(),
                st.prefix.clone(),
            )
        };

        let mut poll_duration = if interval.is_zero() {
            Duration::from_secs(5)
        } else {
            interval
        };

        loop {
            tokio::time::sleep(poll_duration).await;

            let resp = client
                .post(&endpoint)
                .form(&[
                    ("client_id", client_id.as_str()),
                    ("device_code", device_code),
                    ("grant_type", "urn:ietf:params:oauth:grant-type:device_code"),
                ])
                .send()
                .await
                .map_err(|e| {
                    warn!("[Twitch OAuth] PollToken transport error (prefix={prefix}): {e}");
                    TwitchError::Http(e)
                })?;

            let status = resp.status();
            let raw_body = match resp.bytes().await {
                Ok(b) => b,
                Err(e) => {
                    warn!("[Twitch OAuth] PollToken read error (prefix={prefix}, status={status}): {e}");
                    continue;
                }
            };
            let slice = if raw_body.len() > 64 * 1024 {
                &raw_body[..64 * 1024]
            } else {
                &raw_body[..]
            };

            let t_resp = match decode_token_response(slice) {
                Ok(t) => t,
                Err(e) => {
                    warn!("[Twitch OAuth] PollToken decode error (prefix={prefix}, status={status}): {e}");
                    if status == reqwest::StatusCode::OK {
                        return Err(TwitchError::Other(format!(
                            "decode token poll response (status {}): {e}",
                            status.as_u16()
                        )));
                    }
                    continue;
                }
            };

            if status == reqwest::StatusCode::OK && !t_resp.access_token.is_empty() {
                self.save_tokens(&t_resp)?;
                match self.fetch_authenticated_user().await {
                    Ok((_, login, _)) => {
                        info!(
                            "[Twitch OAuth] Authorized (prefix={prefix}, user={login}, scopes={})",
                            t_resp.scope.len()
                        );
                    }
                    Err(e) => {
                        debug!(
                            "[Twitch OAuth] Authorized (prefix={prefix}, scopes={}), user lookup warning: {e}",
                            t_resp.scope.len()
                        );
                    }
                }
                self.lifecycle.notify_auth_change();
                return Ok(t_resp);
            }

            let msg = t_resp.message.to_ascii_lowercase();
            if msg.contains("authorization_pending") {
                continue;
            } else if msg.contains("slow_down") {
                poll_duration += Duration::from_secs(5);
                continue;
            } else {
                warn!(
                    "[Twitch OAuth] PollToken rejected (prefix={prefix}, status={status}): {}",
                    t_resp.message
                );
                return Err(TwitchError::ApiStatus {
                    context: "token poll failed".into(),
                    status: status.as_u16(),
                    body: t_resp.message,
                });
            }
        }
    }

    /// Exchanges an existing refresh token for a fresh access token via serialized single-flight locking.
    pub async fn refresh_token(&self, refresh_token: &str) -> Result<TokenResponse, TwitchError> {
        let tok = self.lifecycle.refresh_with_token(refresh_token).await?;
        let expires_in = tok
            .expires_at
            .map(|exp| (exp - Utc::now()).num_seconds().max(0))
            .unwrap_or(0);
        Ok(TokenResponse {
            access_token: tok.access_token,
            refresh_token: tok.refresh_token,
            expires_in,
            token_type: "bearer".into(),
            scope: self.stored_scopes(),
            message: String::new(),
            status: 0,
        })
    }

    /// Stores access and refresh tokens into the configured secret store.
    pub fn save_tokens(&self, tokens: &TokenResponse) -> Result<(), TwitchError> {
        self.inner.save_tokens(tokens)
    }

    /// Returns the space-split list of granted scopes recorded for this Twitch session.
    pub fn stored_scopes(&self) -> Vec<String> {
        self.inner
            .store
            .get(&self.inner.key("scopes"))
            .ok()
            .map(|raw| {
                raw.split_whitespace()
                    .map(|s| s.to_ascii_lowercase())
                    .collect()
            })
            .unwrap_or_default()
    }

    /// Reports whether the authenticated session holds the requested Twitch OAuth scope.
    pub fn has_scope(&self, scope: &str) -> bool {
        let target = scope.trim().to_ascii_lowercase();
        if target.is_empty() {
            return true;
        }
        self.stored_scopes().iter().any(|s| s == &target)
    }

    /// Returns any required Twitch OAuth scopes not recorded in [`Self::stored_scopes`].
    pub fn missing_scopes(&self, required: &[&str]) -> Vec<String> {
        if required.is_empty() {
            return Vec::new();
        }
        let granted: HashSet<String> = self.stored_scopes().into_iter().collect();
        required
            .iter()
            .filter_map(|r| {
                let clean = r.trim().to_ascii_lowercase();
                (!clean.is_empty() && !granted.contains(&clean)).then_some(clean)
            })
            .collect()
    }

    /// Returns a valid access token, automatically refreshing if expired or expiring within 15 minutes.
    pub async fn get_valid_access_token(&self) -> Result<String, TwitchError> {
        Ok(self.lifecycle.get_valid_access_token().await?)
    }

    /// Returns `true` if an access or refresh token exists in the secret store.
    pub fn has_token(&self) -> bool {
        self.lifecycle.has_token()
    }

    /// Removes stored Twitch tokens and user identity from the secret store.
    pub async fn clear_tokens(&self) -> Result<(), TwitchError> {
        Ok(self.lifecycle.clear().await?)
    }

    /// Handles an HTTP 401 response by attempting a single serialized token refresh.
    pub async fn handle_unauthorized(&self) -> Result<String, TwitchError> {
        Ok(self.lifecycle.handle_unauthorized("").await?)
    }

    /// Handles an HTTP 401 for `failed_token`, skipping duplicate refreshes if another
    /// caller already rotated away from `failed_token`.
    pub async fn handle_unauthorized_token(
        &self,
        failed_token: &str,
    ) -> Result<String, TwitchError> {
        Ok(self.lifecycle.handle_unauthorized(failed_token).await?)
    }

    /// Returns the cached authenticated Twitch user identity `(user_id, login, display_name)`.
    pub fn stored_user(&self) -> (String, String, String) {
        let uid = self
            .inner
            .store
            .get(&self.inner.key("user_id"))
            .unwrap_or_default();
        let ulog = self
            .inner
            .store
            .get(&self.inner.key("user_login"))
            .unwrap_or_default();
        let udisp = self
            .inner
            .store
            .get(&self.inner.key("display_name"))
            .unwrap_or_default();
        (
            uid.trim().to_string(),
            ulog.trim().to_string(),
            udisp.trim().to_string(),
        )
    }

    /// Queries `GET /helix/users` to resolve and persist the authenticated Twitch user's identity.
    pub async fn fetch_authenticated_user(&self) -> Result<(String, String, String), TwitchError> {
        let token = self.get_valid_access_token().await?;
        let (helix_base, client_id, client) = {
            let st = self.inner.state.read();
            let base = if st.helix_base_url.is_empty() {
                DEFAULT_HELIX_BASE_URL.to_string()
            } else {
                st.helix_base_url.trim_end_matches('/').to_string()
            };
            (base, st.client_id.clone(), st.http_client.clone())
        };

        let users_url = format!("{helix_base}/users");
        let mut resp = client
            .get(&users_url)
            .bearer_auth(&token)
            .header("Client-Id", &client_id)
            .send()
            .await?;

        if resp.status() == reqwest::StatusCode::UNAUTHORIZED {
            let new_tok = self.handle_unauthorized_token(&token).await?;
            resp = client
                .get(&users_url)
                .bearer_auth(&new_tok)
                .header("Client-Id", &client_id)
                .send()
                .await?;
        }

        let status = resp.status();
        if status == reqwest::StatusCode::UNAUTHORIZED {
            return Err(TwitchError::ApiStatus {
                context: "twitch /helix/users unauthorized".into(),
                status: 401,
                body: String::new(),
            });
        }
        if status != reqwest::StatusCode::OK {
            return Err(TwitchError::ApiStatus {
                context: "twitch /helix/users".into(),
                status: status.as_u16(),
                body: String::new(),
            });
        }

        #[derive(Deserialize)]
        struct UsersResp {
            #[serde(default)]
            data: Vec<UserRow>,
        }
        #[derive(Deserialize)]
        struct UserRow {
            #[serde(default)]
            id: String,
            #[serde(default)]
            login: String,
            #[serde(default)]
            display_name: String,
        }
        let parsed: UsersResp = resp.json().await?;
        let Some(first) = parsed.data.into_iter().next() else {
            return Err(TwitchError::Other(
                "no twitch user returned from /helix/users".into(),
            ));
        };

        let user_id = first.id.trim().to_string();
        let login = first.login.trim().to_ascii_lowercase();
        let display_name = {
            let d = first.display_name.trim();
            if d.is_empty() {
                login.clone()
            } else {
                d.to_string()
            }
        };

        let _ = self.inner.store.set(&self.inner.key("user_id"), &user_id);
        let _ = self.inner.store.set(&self.inner.key("user_login"), &login);
        let _ = self
            .inner
            .store
            .set(&self.inner.key("display_name"), &display_name);

        Ok((user_id, login, display_name))
    }
}

pub(crate) fn decode_token_response(body: &[u8]) -> Result<TokenResponse, serde_json::Error> {
    #[derive(Deserialize)]
    struct RawTokenResponse {
        #[serde(default)]
        access_token: String,
        #[serde(default)]
        refresh_token: String,
        #[serde(default)]
        expires_in: i64,
        #[serde(default)]
        token_type: String,
        #[serde(default)]
        scope: serde_json::Value,
        #[serde(default)]
        message: String,
        #[serde(default)]
        error: String,
        #[serde(default)]
        error_description: String,
        #[serde(default)]
        status: i32,
    }
    let raw: RawTokenResponse = serde_json::from_slice(body)?;
    let scope: Vec<String> = match raw.scope {
        serde_json::Value::Array(arr) => arr
            .into_iter()
            .filter_map(|v| v.as_str().map(str::to_string))
            .collect(),
        serde_json::Value::String(s) => s.split_whitespace().map(str::to_string).collect(),
        _ => Vec::new(),
    };
    let message = if !raw.message.is_empty() {
        raw.message
    } else if !raw.error.is_empty() && !raw.error_description.is_empty() {
        format!("{}: {}", raw.error, raw.error_description)
    } else if !raw.error.is_empty() {
        raw.error
    } else {
        raw.error_description
    };
    Ok(TokenResponse {
        access_token: raw.access_token,
        refresh_token: raw.refresh_token,
        expires_in: raw.expires_in,
        token_type: raw.token_type,
        scope,
        message,
        status: raw.status,
    })
}
