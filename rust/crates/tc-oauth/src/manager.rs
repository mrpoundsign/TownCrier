//! Serialized single-flight OAuth token lifecycle manager ported from `pkg/platform/oauth/manager.go`.

use std::fmt;
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, TimeDelta, Utc};
use parking_lot::{Mutex, RwLock};
use serde::{Deserialize, Serialize};
use thiserror::Error;
use tokio::sync::{watch, Mutex as AsyncMutex};
use tokio::task::JoinHandle;
use tokio::time::MissedTickBehavior;

pub const DEFAULT_REFRESH_MARGIN: Duration = Duration::from_secs(15 * 60);
pub const DEFAULT_CHECK_INTERVAL: Duration = Duration::from_secs(5 * 60);
pub const DEFAULT_MIN_RETRY_BACKOFF: Duration = Duration::from_secs(15);
pub const DEFAULT_MAX_RETRY_BACKOFF: Duration = Duration::from_secs(15 * 60);
pub const MIN_USABLE_TOKEN_BUFFER: Duration = Duration::from_secs(5);

/// Minimal credential fields managed across OAuth refresh lifecycles.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Token {
    pub access_token: String,
    pub refresh_token: String,
    pub expires_at: Option<DateTime<Utc>>,
}

/// Indicates that the OAuth provider permanently rejected the credential
/// (e.g. HTTP 400/401 `invalid_grant` or revoked refresh token) and stored credentials should be cleared.
#[derive(Debug)]
pub struct PermanentAuthError {
    pub status_code: u16,
    pub message: String,
    pub source: Option<Box<dyn std::error::Error + Send + Sync>>,
}

impl PermanentAuthError {
    pub fn new(status_code: u16, message: impl Into<String>) -> Self {
        Self {
            status_code,
            message: message.into(),
            source: None,
        }
    }

    pub fn with_source(
        status_code: u16,
        message: impl Into<String>,
        source: impl std::error::Error + Send + Sync + 'static,
    ) -> Self {
        Self {
            status_code,
            message: message.into(),
            source: Some(Box::new(source)),
        }
    }
}

impl fmt::Display for PermanentAuthError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match (!self.message.is_empty(), self.source.as_ref()) {
            (true, Some(src)) => write!(
                f,
                "permanent oauth error (status {}): {}: {}",
                self.status_code, self.message, src
            ),
            (true, None) => write!(
                f,
                "permanent oauth error (status {}): {}",
                self.status_code, self.message
            ),
            (false, Some(src)) => write!(
                f,
                "permanent oauth error (status {}): {}",
                self.status_code, src
            ),
            (false, None) => write!(f, "permanent oauth error (status {})", self.status_code),
        }
    }
}

impl std::error::Error for PermanentAuthError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        self.source
            .as_deref()
            .map(|e| e as &(dyn std::error::Error + 'static))
    }
}

/// Unified error type for `tc-oauth`.
#[derive(Debug, Error)]
pub enum OAuthError {
    #[error("{0}")]
    Permanent(#[from] PermanentAuthError),
    #[error("{0}")]
    NotConfigured(String),
    #[error("{0}")]
    NotConnected(String),
    #[error("{0}")]
    TokenExpired(String),
    #[error("{0}")]
    EmptyToken(String),
    #[error("{0}")]
    Transient(String),
    #[error("csrf state mismatch")]
    StateMismatch,
    #[error(
        "oauth authorization error: {error}{}",
        .description
            .as_deref()
            .filter(|d| !d.is_empty())
            .map(|d| format!(": {d}"))
            .unwrap_or_default()
    )]
    AuthorizationError {
        error: String,
        description: Option<String>,
    },
    #[error("oauth callback timed out after {0:?}")]
    Timeout(Duration),
    #[error("oauth callback server error: {0}")]
    CallbackServer(String),
    #[error("oauth http error: {0}")]
    Http(#[from] reqwest::Error),
    #[error("oauth json error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("invalid url: {0}")]
    Url(#[from] url::ParseError),
    #[error("oauth flow cancelled")]
    Cancelled,
    #[error("{0}")]
    Other(String),
}

/// Reports whether `err` is a [`PermanentAuthError`].
pub fn is_permanent_auth_error(err: &OAuthError) -> bool {
    matches!(err, OAuthError::Permanent(_))
}

/// Outcome of an optional token validation check (e.g. Twitch `/oauth2/validate`).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ValidationResult {
    pub valid: bool,
    pub expires_in: Option<Duration>,
    pub unauthorized: bool,
}

pub type ClockFn = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;
pub type AuthChangeCallback = Arc<dyn Fn() + Send + Sync>;
pub type LoadFn = Arc<dyn Fn() -> Result<Token, OAuthError> + Send + Sync>;
pub type ClearFn = Arc<dyn Fn() -> Result<(), OAuthError> + Send + Sync>;
pub type UpdateExpiryFn = Arc<dyn Fn(DateTime<Utc>) -> Result<(), OAuthError> + Send + Sync>;
pub type RefreshFuture = Pin<Box<dyn Future<Output = Result<Token, OAuthError>> + Send>>;
pub type RefreshFn = Arc<dyn Fn(String) -> RefreshFuture + Send + Sync>;
pub type ValidateFuture =
    Pin<Box<dyn Future<Output = Result<ValidationResult, OAuthError>> + Send>>;
pub type ValidateFn = Arc<dyn Fn(String) -> ValidateFuture + Send + Sync>;

/// Configures a [`TokenManager`] for a specific platform OAuth provider.
#[derive(Clone, Default)]
pub struct TokenManagerConfig {
    pub name: String,
    pub refresh_margin: Option<Duration>,
    pub check_interval: Option<Duration>,
    pub validate_interval: Option<Duration>,
    pub min_retry_backoff: Option<Duration>,
    pub max_retry_backoff: Option<Duration>,
    pub now: Option<ClockFn>,

    pub load: Option<LoadFn>,
    pub clear: Option<ClearFn>,
    pub refresh: Option<RefreshFn>,
    pub validate: Option<ValidateFn>,
    pub update_expiry: Option<UpdateExpiryFn>,
}

#[derive(Default)]
struct Callbacks {
    primary: Option<AuthChangeCallback>,
    extras: Vec<AuthChangeCallback>,
}

struct Intervals {
    check_interval: Duration,
    validate_interval: Duration,
    refresh_margin: Duration,
    min_retry_backoff: Duration,
    max_retry_backoff: Duration,
}

struct RuntimeState {
    check_interval: Duration,
    validate_interval: Duration,
    refresh_margin: Duration,
    min_retry_backoff: Duration,
    max_retry_backoff: Duration,
    last_validated: Option<DateTime<Utc>>,
}

struct BackgroundHandle {
    shutdown_tx: watch::Sender<bool>,
    task: JoinHandle<()>,
}

struct TokenManagerInner {
    name: String,
    now: ClockFn,
    load: Option<LoadFn>,
    clear: Option<ClearFn>,
    refresh: Option<RefreshFn>,
    validate: Option<ValidateFn>,
    update_expiry: Option<UpdateExpiryFn>,

    refresh_mu: AsyncMutex<()>,
    callbacks: RwLock<Callbacks>,
    state: Mutex<RuntimeState>,
    bg: Mutex<Option<BackgroundHandle>>,
}

impl Drop for TokenManagerInner {
    fn drop(&mut self) {
        if let Some(handle) = self.bg.get_mut().take() {
            let _ = handle.shutdown_tx.send(true);
            handle.task.abort();
        }
    }
}

fn to_time_delta(d: Duration) -> TimeDelta {
    TimeDelta::from_std(d).unwrap_or(TimeDelta::MAX)
}

fn needs_proactive_refresh(tok: &Token, now: DateTime<Utc>, margin: Duration) -> bool {
    if tok.access_token.is_empty() {
        return true;
    }
    let Some(expires_at) = tok.expires_at else {
        return false;
    };
    expires_at.signed_duration_since(now) <= to_time_delta(margin)
}

fn is_expiring_within(tok: &Token, now: DateTime<Utc>, margin: Duration) -> bool {
    tok.access_token.is_empty()
        || tok
            .expires_at
            .is_some_and(|exp| exp.signed_duration_since(now) <= to_time_delta(margin))
}

impl TokenManagerInner {
    fn now(&self) -> DateTime<Utc> {
        (self.now)()
    }

    fn intervals(&self) -> Intervals {
        let s = self.state.lock();
        Intervals {
            check_interval: s.check_interval,
            validate_interval: s.validate_interval,
            refresh_margin: s.refresh_margin,
            min_retry_backoff: s.min_retry_backoff,
            max_retry_backoff: s.max_retry_backoff,
        }
    }

    fn notify_auth_change(&self) {
        let (primary, extras) = {
            let cbs = self.callbacks.read();
            (cbs.primary.clone(), cbs.extras.clone())
        };
        if let Some(cb) = primary {
            cb();
        }
        for cb in extras {
            cb();
        }
    }

    async fn refresh_under_lock(
        &self,
        refresh_token: String,
    ) -> (Option<Token>, bool, Option<OAuthError>) {
        let Some(ref refresh_fn) = self.refresh else {
            return (
                None,
                false,
                Some(OAuthError::NotConfigured(format!(
                    "{} OAuth refresh handler not configured",
                    self.name
                ))),
            );
        };

        match refresh_fn(refresh_token).await {
            Ok(tok) => {
                let now = self.now();
                self.state.lock().last_validated = Some(now);
                (Some(tok), false, None)
            }
            Err(err) => {
                if is_permanent_auth_error(&err) {
                    if let Some(ref clear_fn) = self.clear {
                        let _ = clear_fn();
                    }
                    (None, true, Some(err))
                } else {
                    (None, false, Some(err))
                }
            }
        }
    }

    async fn get_valid_access_token(&self) -> Result<String, OAuthError> {
        let Some(ref load_fn) = self.load else {
            return Err(OAuthError::NotConfigured(format!(
                "{} OAuth load handler not configured",
                self.name
            )));
        };

        let margin = self.intervals().refresh_margin;
        let now = self.now();

        let tok = load_fn()
            .ok()
            .filter(|t| !t.access_token.is_empty() || !t.refresh_token.is_empty())
            .ok_or_else(|| {
                OAuthError::NotConnected(format!(
                    "no {} access token stored; OAuth connection required",
                    self.name
                ))
            })?;

        if !tok.access_token.is_empty() && !needs_proactive_refresh(&tok, now, margin) {
            return Ok(tok.access_token);
        }

        let guard = self.refresh_mu.lock().await;
        // Re-load under refresh_mu in case another caller already completed a refresh.
        let now = self.now();
        let tok = match load_fn()
            .ok()
            .filter(|t| !t.access_token.is_empty() || !t.refresh_token.is_empty())
        {
            Some(t) => t,
            None => {
                drop(guard);
                return Err(OAuthError::NotConnected(format!(
                    "no {} access token stored; OAuth connection required",
                    self.name
                )));
            }
        };

        if !tok.access_token.is_empty() && !needs_proactive_refresh(&tok, now, margin) {
            drop(guard);
            return Ok(tok.access_token);
        }

        if tok.refresh_token.trim().is_empty() {
            drop(guard);
            if !tok.access_token.is_empty() && tok.expires_at.is_none_or(|exp| exp > now) {
                return Ok(tok.access_token);
            }
            return Err(OAuthError::TokenExpired(format!(
                "{} OAuth token expired and no refresh token available",
                self.name
            )));
        }

        let (refreshed, cleared, ref_err) = self.refresh_under_lock(tok.refresh_token).await;
        drop(guard);

        if cleared {
            self.notify_auth_change();
        }

        if ref_err.is_none() {
            if let Some(next) = refreshed {
                if !next.access_token.is_empty() {
                    return Ok(next.access_token);
                }
            }
        }

        // If proactive refresh failed transiently while the current access token still has usable life,
        // return the still-valid token instead of failing the caller.
        if let Some(ref err) = ref_err {
            let still_usable = !is_permanent_auth_error(err)
                && !tok.access_token.is_empty()
                && tok
                    .expires_at
                    .is_some_and(|exp| exp > now + to_time_delta(MIN_USABLE_TOKEN_BUFFER));
            if still_usable {
                return Ok(tok.access_token);
            }
            return Err(ref_err.unwrap());
        }

        Err(OAuthError::EmptyToken(format!(
            "{} token refresh returned empty access token",
            self.name
        )))
    }

    async fn refresh_with_token(&self, refresh_token: &str) -> Result<Token, OAuthError> {
        if refresh_token.trim().is_empty() {
            return Err(OAuthError::EmptyToken(format!(
                "{} refresh token is empty",
                self.name
            )));
        }
        let margin = self.intervals().refresh_margin;

        let guard = self.refresh_mu.lock().await;
        if let Some(ref load_fn) = self.load {
            if let Ok(current) = load_fn() {
                let already_rotated = !current.refresh_token.is_empty()
                    && current.refresh_token != refresh_token
                    && !current.access_token.is_empty()
                    && current.expires_at.is_some_and(|exp| {
                        exp.signed_duration_since(self.now()) > to_time_delta(margin)
                    });
                if already_rotated {
                    drop(guard);
                    return Ok(current);
                }
            }
        }

        let (refreshed, cleared, ref_err) = self.refresh_under_lock(refresh_token.to_owned()).await;
        drop(guard);

        if cleared {
            self.notify_auth_change();
        }

        if let Some(err) = ref_err {
            return Err(err);
        }
        refreshed.ok_or_else(|| {
            OAuthError::EmptyToken(format!("{} token refresh returned empty token", self.name))
        })
    }

    async fn handle_unauthorized(&self, failed_access_token: &str) -> Result<String, OAuthError> {
        let Some(ref load_fn) = self.load else {
            return Err(OAuthError::NotConfigured(format!(
                "{} OAuth load handler not configured",
                self.name
            )));
        };

        let guard = self.refresh_mu.lock().await;
        let current = match load_fn()
            .ok()
            .filter(|t| !t.access_token.is_empty() || !t.refresh_token.is_empty())
        {
            Some(t) => t,
            None => {
                drop(guard);
                return Err(OAuthError::NotConnected(format!(
                    "{} oauth session not connected",
                    self.name
                )));
            }
        };

        // Stale-401 deduplication: another caller already rotated the token.
        if !failed_access_token.is_empty()
            && !current.access_token.is_empty()
            && current.access_token != failed_access_token
        {
            drop(guard);
            return Ok(current.access_token);
        }

        if current.refresh_token.trim().is_empty() {
            if let Some(ref clear_fn) = self.clear {
                let _ = clear_fn();
            }
            drop(guard);
            self.notify_auth_change();
            return Err(OAuthError::Permanent(PermanentAuthError::new(
                401,
                format!(
                    "{} oauth session expired and no refresh token available",
                    self.name
                ),
            )));
        }

        let (refreshed, cleared, ref_err) = self.refresh_under_lock(current.refresh_token).await;
        drop(guard);

        if cleared {
            self.notify_auth_change();
        }
        if let Some(err) = ref_err {
            return Err(err);
        }
        let next = refreshed.unwrap_or_default();
        if next.access_token.is_empty() {
            return Err(OAuthError::EmptyToken(format!(
                "{} token refresh returned empty access token",
                self.name
            )));
        }
        Ok(next.access_token)
    }

    async fn run_background_loop(self: Arc<Self>, mut shutdown_rx: watch::Receiver<bool>) {
        let mut backoff = Duration::ZERO;
        let mut next_retry_at: Option<DateTime<Utc>> = None;

        let advance_backoff = |now: DateTime<Utc>,
                               min_b: Duration,
                               max_b: Duration,
                               backoff: &mut Duration,
                               next: &mut Option<DateTime<Utc>>| {
            if backoff.is_zero() {
                *backoff = min_b;
            } else {
                *backoff = (*backoff * 2).min(max_b);
            }
            *next = Some(now + to_time_delta(*backoff));
        };

        let reset_backoff = |backoff: &mut Duration, next: &mut Option<DateTime<Utc>>| {
            *backoff = Duration::ZERO;
            *next = None;
        };

        // Startup check: only perform network I/O if a stored token already needs immediate refresh.
        if let Some(ref load_fn) = self.load {
            let iv = self.intervals();
            let now = self.now();
            if let Ok(tok) = load_fn() {
                if !tok.refresh_token.is_empty() && is_expiring_within(&tok, now, iv.refresh_margin)
                {
                    let result = tokio::select! {
                        res = self.get_valid_access_token() => Some(res),
                        _ = shutdown_rx.changed() => None,
                    };
                    match result {
                        Some(Err(ref err))
                            if !is_permanent_auth_error(err) && !*shutdown_rx.borrow() =>
                        {
                            advance_backoff(
                                now,
                                iv.min_retry_backoff,
                                iv.max_retry_backoff,
                                &mut backoff,
                                &mut next_retry_at,
                            );
                        }
                        None => return,
                        _ => {}
                    }
                }
            }
        }

        let check_interval = {
            let d = self.intervals().check_interval;
            if d.is_zero() {
                DEFAULT_CHECK_INTERVAL
            } else {
                d
            }
        };
        let mut ticker = tokio::time::interval(check_interval);
        ticker.set_missed_tick_behavior(MissedTickBehavior::Skip);
        // Consume the immediate first tick so timing matches Go's `time.NewTicker`.
        ticker.tick().await;

        loop {
            tokio::select! {
                _ = shutdown_rx.changed() => return,
                _ = ticker.tick() => {}
            }

            if *shutdown_rx.borrow() {
                return;
            }
            let Some(ref load_fn) = self.load else {
                continue;
            };

            let iv = self.intervals();
            let now = self.now();

            if let Some(retry_at) = next_retry_at {
                if now < retry_at {
                    continue;
                }
            }

            let tok = match load_fn() {
                Ok(t) if !t.access_token.is_empty() || !t.refresh_token.is_empty() => t,
                _ => {
                    reset_backoff(&mut backoff, &mut next_retry_at);
                    continue;
                }
            };

            if !tok.refresh_token.is_empty() && is_expiring_within(&tok, now, iv.refresh_margin) {
                let result = tokio::select! {
                    res = self.get_valid_access_token() => Some(res),
                    _ = shutdown_rx.changed() => None,
                };
                match result {
                    None => return,
                    Some(Ok(_)) => reset_backoff(&mut backoff, &mut next_retry_at),
                    Some(Err(ref err)) if is_permanent_auth_error(err) => {
                        reset_backoff(&mut backoff, &mut next_retry_at);
                    }
                    Some(Err(_)) if !*shutdown_rx.borrow() => {
                        advance_backoff(
                            now,
                            iv.min_retry_backoff,
                            iv.max_retry_backoff,
                            &mut backoff,
                            &mut next_retry_at,
                        );
                    }
                    Some(Err(_)) => {}
                }
                continue;
            }

            if let Some(ref validate_fn) = self.validate {
                if !iv.validate_interval.is_zero() && !tok.access_token.is_empty() {
                    let last_val = self.state.lock().last_validated;
                    let due = last_val.is_none_or(|lv| {
                        now.signed_duration_since(lv) >= to_time_delta(iv.validate_interval)
                    }) || tok.expires_at.is_none();

                    if due {
                        let val_res = tokio::select! {
                            res = validate_fn(tok.access_token.clone()) => Some(res),
                            _ = shutdown_rx.changed() => None,
                        };
                        let Some(val_res) = val_res else {
                            return;
                        };

                        let res = match val_res {
                            Ok(r) => r,
                            Err(_) => {
                                if !*shutdown_rx.borrow() {
                                    advance_backoff(
                                        now,
                                        iv.min_retry_backoff,
                                        iv.max_retry_backoff,
                                        &mut backoff,
                                        &mut next_retry_at,
                                    );
                                }
                                continue;
                            }
                        };

                        if res.unauthorized {
                            let unauth_res = tokio::select! {
                                r = self.handle_unauthorized(&tok.access_token) => Some(r),
                                _ = shutdown_rx.changed() => None,
                            };
                            match unauth_res {
                                None => return,
                                Some(Ok(_)) => reset_backoff(&mut backoff, &mut next_retry_at),
                                Some(Err(ref err)) if is_permanent_auth_error(err) => {
                                    reset_backoff(&mut backoff, &mut next_retry_at);
                                }
                                Some(Err(_)) if !*shutdown_rx.borrow() => {
                                    advance_backoff(
                                        now,
                                        iv.min_retry_backoff,
                                        iv.max_retry_backoff,
                                        &mut backoff,
                                        &mut next_retry_at,
                                    );
                                }
                                Some(Err(_)) => {}
                            }
                            continue;
                        }

                        if res.valid {
                            reset_backoff(&mut backoff, &mut next_retry_at);
                            self.state.lock().last_validated = Some(now);

                            if let Some(expires_in) = res.expires_in.filter(|d| !d.is_zero()) {
                                if let Some(ref update_fn) = self.update_expiry {
                                    let _ = update_fn(now + to_time_delta(expires_in));
                                }
                                if expires_in <= iv.refresh_margin && !tok.refresh_token.is_empty()
                                {
                                    let ref_res = tokio::select! {
                                        r = self.refresh_with_token(&tok.refresh_token) => Some(r),
                                        _ = shutdown_rx.changed() => None,
                                    };
                                    match ref_res {
                                        None => return,
                                        Some(Err(ref err))
                                            if !is_permanent_auth_error(err)
                                                && !*shutdown_rx.borrow() =>
                                        {
                                            advance_backoff(
                                                now,
                                                iv.min_retry_backoff,
                                                iv.max_retry_backoff,
                                                &mut backoff,
                                                &mut next_retry_at,
                                            );
                                        }
                                        _ => {}
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

/// Provides serialized single-flight token refresh, transient-failure preservation,
/// stale-401 deduplication, auth-change listener fan-out, and proactive background refresh/validation.
#[derive(Clone)]
pub struct TokenManager {
    inner: Arc<TokenManagerInner>,
}

impl TokenManager {
    /// Creates a new [`TokenManager`] with sensible defaults applied to `cfg`.
    pub fn new(cfg: TokenManagerConfig) -> Self {
        let name = if cfg.name.trim().is_empty() {
            "OAuth".to_owned()
        } else {
            cfg.name
        };
        let refresh_margin = cfg
            .refresh_margin
            .filter(|d| !d.is_zero())
            .unwrap_or(DEFAULT_REFRESH_MARGIN);
        let check_interval = cfg
            .check_interval
            .filter(|d| !d.is_zero())
            .unwrap_or(DEFAULT_CHECK_INTERVAL);
        let validate_interval = cfg.validate_interval.unwrap_or(Duration::ZERO);
        let min_retry_backoff = cfg
            .min_retry_backoff
            .filter(|d| !d.is_zero())
            .unwrap_or(DEFAULT_MIN_RETRY_BACKOFF);
        let mut max_retry_backoff = cfg
            .max_retry_backoff
            .filter(|d| !d.is_zero())
            .unwrap_or(DEFAULT_MAX_RETRY_BACKOFF);
        if max_retry_backoff < min_retry_backoff {
            max_retry_backoff = min_retry_backoff;
        }
        let now: ClockFn = cfg.now.unwrap_or_else(|| Arc::new(Utc::now));

        Self {
            inner: Arc::new(TokenManagerInner {
                name,
                now,
                load: cfg.load,
                clear: cfg.clear,
                refresh: cfg.refresh,
                validate: cfg.validate,
                update_expiry: cfg.update_expiry,
                refresh_mu: AsyncMutex::new(()),
                callbacks: RwLock::new(Callbacks::default()),
                state: Mutex::new(RuntimeState {
                    check_interval,
                    validate_interval,
                    refresh_margin,
                    min_retry_backoff,
                    max_retry_backoff,
                    last_validated: None,
                }),
                bg: Mutex::new(None),
            }),
        }
    }

    /// Overrides timing intervals (primarily for deterministic unit testing).
    pub fn set_refresh_intervals(
        &self,
        check_interval: Option<Duration>,
        validate_interval: Option<Duration>,
        refresh_margin: Option<Duration>,
    ) {
        let mut s = self.inner.state.lock();
        if let Some(ci) = check_interval.filter(|d| !d.is_zero()) {
            s.check_interval = ci;
        }
        if let Some(vi) = validate_interval {
            s.validate_interval = vi;
        }
        if let Some(rm) = refresh_margin.filter(|d| !d.is_zero()) {
            s.refresh_margin = rm;
        }
    }

    /// Overrides retry backoff bounds (primarily for deterministic unit testing).
    pub fn set_retry_backoff(&self, min_backoff: Option<Duration>, max_backoff: Option<Duration>) {
        let mut s = self.inner.state.lock();
        if let Some(min_b) = min_backoff.filter(|d| !d.is_zero()) {
            s.min_retry_backoff = min_b;
        }
        if let Some(max_b) = max_backoff.filter(|d| !d.is_zero()) {
            s.max_retry_backoff = max_b;
        }
        if s.max_retry_backoff < s.min_retry_backoff {
            s.max_retry_backoff = s.min_retry_backoff;
        }
    }

    /// Sets the primary auth-change callback without clearing listeners registered via
    /// [`TokenManager::add_on_auth_change`].
    pub fn set_on_auth_change(&self, cb: Option<AuthChangeCallback>) {
        self.inner.callbacks.write().primary = cb;
    }

    /// Appends an additional auth-change callback preserved across [`TokenManager::set_on_auth_change`].
    pub fn add_on_auth_change(&self, cb: AuthChangeCallback) {
        self.inner.callbacks.write().extras.push(cb);
    }

    /// Invokes all registered auth-change callbacks outside internal locks.
    pub fn notify_auth_change(&self) {
        self.inner.notify_auth_change();
    }

    /// Reports whether a non-empty access or refresh token is currently stored.
    pub fn has_token(&self) -> bool {
        let Some(ref load_fn) = self.inner.load else {
            return false;
        };
        load_fn()
            .map(|t| !t.access_token.is_empty() || !t.refresh_token.is_empty())
            .unwrap_or(false)
    }

    /// Removes stored credentials under `refresh_mu` and notifies auth-change listeners.
    pub async fn clear(&self) -> Result<(), OAuthError> {
        let guard = self.inner.refresh_mu.lock().await;
        let res = match self.inner.clear {
            Some(ref clear_fn) => clear_fn(),
            None => Ok(()),
        };
        drop(guard);
        self.inner.notify_auth_change();
        res
    }

    /// Returns a valid access token, automatically refreshing under single-flight locking
    /// when missing or expiring within `refresh_margin`.
    pub async fn get_valid_access_token(&self) -> Result<String, OAuthError> {
        self.inner.get_valid_access_token().await
    }

    /// Exchanges `refresh_token` for a new token under `refresh_mu`, deduplicating against
    /// concurrent refreshes that already rotated the refresh token.
    pub async fn refresh_with_token(&self, refresh_token: &str) -> Result<Token, OAuthError> {
        self.inner.refresh_with_token(refresh_token).await
    }

    /// Handles an HTTP 401 response for `failed_access_token`.
    ///
    /// If a concurrent caller already rotated away from `failed_access_token`, returns the
    /// newer token without refreshing again. Transient refresh errors preserve stored credentials.
    pub async fn handle_unauthorized(
        &self,
        failed_access_token: &str,
    ) -> Result<String, OAuthError> {
        self.inner.handle_unauthorized(failed_access_token).await
    }

    /// Launches the background token refresh and validation loop (idempotent).
    pub fn start_background_refresh(&self) {
        let mut bg = self.inner.bg.lock();
        if bg.is_some() {
            return;
        }
        let (shutdown_tx, shutdown_rx) = watch::channel(false);
        self.inner.state.lock().last_validated = Some(self.inner.now());
        let inner = Arc::clone(&self.inner);
        let task = tokio::spawn(async move {
            inner.run_background_loop(shutdown_rx).await;
        });
        *bg = Some(BackgroundHandle { shutdown_tx, task });
    }

    /// Stops the background refresh loop and waits for it to exit.
    pub async fn stop_background_refresh(&self) {
        let handle = self.inner.bg.lock().take();
        if let Some(handle) = handle {
            let _ = handle.shutdown_tx.send(true);
            let _ = handle.task.await;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::TimeZone;
    use parking_lot::Mutex;
    use std::sync::atomic::{AtomicI32, Ordering};
    use tokio::sync::{mpsc, Barrier};

    #[derive(Default)]
    struct MemTokenStore {
        tok: Mutex<Token>,
    }

    impl MemTokenStore {
        fn load(&self) -> Result<Token, OAuthError> {
            let tok = self.tok.lock().clone();
            if tok.access_token.is_empty() && tok.refresh_token.is_empty() {
                return Err(OAuthError::NotConnected("not found".into()));
            }
            Ok(tok)
        }

        fn save(&self, tok: Token) {
            *self.tok.lock() = tok;
        }

        fn clear(&self) -> Result<(), OAuthError> {
            *self.tok.lock() = Token::default();
            Ok(())
        }
    }

    /// Go parity: `pkg/platform/oauth/manager_test.go::TestConcurrentRefreshStampedeSingleFlight`
    #[tokio::test]
    async fn test_concurrent_refresh_stampede_single_flight() {
        let store = Arc::new(MemTokenStore::default());
        store.save(Token {
            access_token: "access-1".into(),
            refresh_token: "refresh-1".into(),
            expires_at: Some(Utc::now() - chrono::TimeDelta::minutes(1)),
        });

        let refresh_calls = Arc::new(AtomicI32::new(0));
        let auth_changes = Arc::new(AtomicI32::new(0));

        let store_load = Arc::clone(&store);
        let store_clear = Arc::clone(&store);
        let store_refresh = Arc::clone(&store);
        let refresh_calls_cb = Arc::clone(&refresh_calls);

        let mgr = Arc::new(TokenManager::new(TokenManagerConfig {
            name: "Test".into(),
            refresh_margin: Some(Duration::from_secs(15 * 60)),
            load: Some(Arc::new(move || store_load.load())),
            clear: Some(Arc::new(move || store_clear.clear())),
            refresh: Some(Arc::new(move |refresh_token| {
                let store_refresh = Arc::clone(&store_refresh);
                let refresh_calls_cb = Arc::clone(&refresh_calls_cb);
                Box::pin(async move {
                    let n = refresh_calls_cb.fetch_add(1, Ordering::SeqCst) + 1;
                    // Simulate network latency + single-use rotating refresh token
                    tokio::time::sleep(Duration::from_millis(25)).await;
                    if refresh_token != "refresh-1" || n > 1 {
                        return Err(OAuthError::Permanent(PermanentAuthError::new(
                            400,
                            "Invalid refresh token",
                        )));
                    }
                    let next = Token {
                        access_token: "access-2".into(),
                        refresh_token: "refresh-2".into(),
                        expires_at: Some(Utc::now() + chrono::TimeDelta::hours(4)),
                    };
                    store_refresh.save(next.clone());
                    Ok(next)
                })
            })),
            ..Default::default()
        }));

        let auth_changes_cb = Arc::clone(&auth_changes);
        mgr.add_on_auth_change(Arc::new(move || {
            auth_changes_cb.fetch_add(1, Ordering::SeqCst);
        }));

        const WORKERS: usize = 10;
        let barrier = Arc::new(Barrier::new(WORKERS));
        let mut handles = Vec::with_capacity(WORKERS);
        for _ in 0..WORKERS {
            let mgr = Arc::clone(&mgr);
            let barrier = Arc::clone(&barrier);
            handles.push(tokio::spawn(async move {
                barrier.wait().await;
                mgr.get_valid_access_token().await
            }));
        }

        let mut count = 0;
        for handle in handles {
            let tok = handle
                .await
                .expect("worker panicked")
                .expect("unexpected error");
            count += 1;
            assert_eq!(tok, "access-2");
        }
        assert_eq!(count, WORKERS);
        assert_eq!(refresh_calls.load(Ordering::SeqCst), 1);
        assert!(mgr.has_token());
        assert_eq!(auth_changes.load(Ordering::SeqCst), 0);
    }

    /// Go parity: `pkg/platform/oauth/manager_test.go::TestHandleUnauthorizedStaleDeduplication`
    #[tokio::test]
    async fn test_handle_unauthorized_stale_deduplication() {
        let store = Arc::new(MemTokenStore::default());
        store.save(Token {
            access_token: "access-fresh".into(),
            refresh_token: "refresh-fresh".into(),
            expires_at: Some(Utc::now() + chrono::TimeDelta::hours(2)),
        });

        let refresh_calls = Arc::new(AtomicI32::new(0));
        let store_load = Arc::clone(&store);
        let store_clear = Arc::clone(&store);
        let refresh_calls_cb = Arc::clone(&refresh_calls);

        let mgr = TokenManager::new(TokenManagerConfig {
            name: "Test".into(),
            load: Some(Arc::new(move || store_load.load())),
            clear: Some(Arc::new(move || store_clear.clear())),
            refresh: Some(Arc::new(move |_rt| {
                refresh_calls_cb.fetch_add(1, Ordering::SeqCst);
                Box::pin(async { Ok(Token::default()) })
            })),
            ..Default::default()
        });

        let got = mgr
            .handle_unauthorized("access-old")
            .await
            .expect("handle_unauthorized failed");
        assert_eq!(got, "access-fresh");
        assert_eq!(refresh_calls.load(Ordering::SeqCst), 0);
    }

    /// Go parity: `pkg/platform/oauth/manager_test.go::TestTransientErrorPreservesTokensAndPermanentClears`
    #[tokio::test]
    async fn test_transient_error_preserves_tokens_and_permanent_clears() {
        let store = Arc::new(MemTokenStore::default());
        store.save(Token {
            access_token: "access-1".into(),
            refresh_token: "refresh-1".into(),
            expires_at: Some(Utc::now() - chrono::TimeDelta::minutes(1)),
        });

        let mode = Arc::new(AtomicI32::new(0)); // 0 = transient 500, 1 = permanent 400
        let primary_calls = Arc::new(AtomicI32::new(0));
        let extra_calls = Arc::new(AtomicI32::new(0));

        let store_load = Arc::clone(&store);
        let store_clear = Arc::clone(&store);
        let mode_cb = Arc::clone(&mode);

        let mgr = TokenManager::new(TokenManagerConfig {
            name: "Test".into(),
            load: Some(Arc::new(move || store_load.load())),
            clear: Some(Arc::new(move || store_clear.clear())),
            refresh: Some(Arc::new(move |_rt| {
                let m = mode_cb.load(Ordering::SeqCst);
                Box::pin(async move {
                    if m == 0 {
                        Err(OAuthError::Transient("server returned HTTP 500".into()))
                    } else {
                        Err(OAuthError::Permanent(PermanentAuthError::new(
                            400,
                            "invalid_grant",
                        )))
                    }
                })
            })),
            ..Default::default()
        });

        let extra_cb = Arc::clone(&extra_calls);
        mgr.add_on_auth_change(Arc::new(move || {
            extra_cb.fetch_add(1, Ordering::SeqCst);
        }));
        let primary_cb = Arc::clone(&primary_calls);
        mgr.set_on_auth_change(Some(Arc::new(move || {
            primary_cb.fetch_add(1, Ordering::SeqCst);
        })));

        // 1. Transient error on expired token -> error returned, tokens preserved
        assert!(mgr.get_valid_access_token().await.is_err());
        assert!(mgr.has_token());

        // 2. Transient error in handle_unauthorized -> tokens preserved, no callbacks
        assert!(mgr.handle_unauthorized("access-1").await.is_err());
        assert!(mgr.has_token());
        assert_eq!(primary_calls.load(Ordering::SeqCst), 0);
        assert_eq!(extra_calls.load(Ordering::SeqCst), 0);

        // 3. Permanent error -> tokens cleared, both primary and extra callbacks invoked
        mode.store(1, Ordering::SeqCst);
        let err = mgr
            .handle_unauthorized("access-1")
            .await
            .expect_err("expected permanent auth error");
        assert!(is_permanent_auth_error(&err), "got unexpected error: {err}");
        assert!(!mgr.has_token());
        assert_eq!(primary_calls.load(Ordering::SeqCst), 1);
        assert_eq!(extra_calls.load(Ordering::SeqCst), 1);
    }

    /// Go parity: `pkg/platform/oauth/manager_test.go::TestBackgroundRefreshProactiveAndTransientRetry`
    #[tokio::test]
    async fn test_background_refresh_proactive_and_transient_retry() {
        let initial = Utc.with_ymd_and_hms(2026, 11, 28, 12, 0, 0).unwrap();
        let cur_time = Arc::new(Mutex::new(initial));
        let cur_time_fn = Arc::clone(&cur_time);
        let now_fn: ClockFn = Arc::new(move || *cur_time_fn.lock());

        let store = Arc::new(MemTokenStore::default());
        store.save(Token {
            access_token: "access-1".into(),
            refresh_token: "refresh-1".into(),
            expires_at: Some(initial + chrono::TimeDelta::minutes(10)), // within 15m margin
        });

        let attempt = Arc::new(AtomicI32::new(0));
        let (tx, mut rx) = mpsc::channel(2);

        let store_load = Arc::clone(&store);
        let store_clear = Arc::clone(&store);
        let store_refresh = Arc::clone(&store);
        let attempt_cb = Arc::clone(&attempt);
        let now_cb = Arc::clone(&now_fn);

        let mgr = TokenManager::new(TokenManagerConfig {
            name: "Test".into(),
            refresh_margin: Some(Duration::from_secs(15 * 60)),
            check_interval: Some(Duration::from_millis(15)),
            min_retry_backoff: Some(Duration::from_millis(10)),
            max_retry_backoff: Some(Duration::from_millis(30)),
            now: Some(now_fn),
            load: Some(Arc::new(move || store_load.load())),
            clear: Some(Arc::new(move || store_clear.clear())),
            refresh: Some(Arc::new(move |_rt| {
                let attempt_cb = Arc::clone(&attempt_cb);
                let store_refresh = Arc::clone(&store_refresh);
                let now_cb = Arc::clone(&now_cb);
                let tx = tx.clone();
                Box::pin(async move {
                    let n = attempt_cb.fetch_add(1, Ordering::SeqCst) + 1;
                    if n == 1 {
                        return Err(OAuthError::Transient("temporary network outage".into()));
                    }
                    let next = Token {
                        access_token: format!("access-{n}"),
                        refresh_token: "refresh-2".into(),
                        expires_at: Some(now_cb() + chrono::TimeDelta::hours(4)),
                    };
                    store_refresh.save(next.clone());
                    let _ = tx.try_send(next.access_token.clone());
                    Ok(next)
                })
            })),
            ..Default::default()
        });

        mgr.start_background_refresh();

        // Advance fake clock past backoff so ticker retry fires cleanly
        tokio::time::sleep(Duration::from_millis(25)).await;
        *cur_time.lock() += chrono::TimeDelta::minutes(1);

        let tok = tokio::time::timeout(Duration::from_secs(2), rx.recv())
            .await
            .expect("timed out waiting for background refresh retry")
            .expect("channel closed");
        assert_eq!(tok, "access-2");
        assert!(mgr.has_token());

        mgr.stop_background_refresh().await;
    }

    /// Go parity: `pkg/platform/oauth/manager_test.go::TestBackgroundValidationBackfillsExpiryAndRefreshes`
    #[tokio::test]
    async fn test_background_validation_backfills_expiry_and_refreshes() {
        let initial = Utc.with_ymd_and_hms(2026, 11, 28, 12, 0, 0).unwrap();
        let cur_time = Arc::new(Mutex::new(initial));
        let cur_time_fn = Arc::clone(&cur_time);
        let now_fn: ClockFn = Arc::new(move || *cur_time_fn.lock());

        let store = Arc::new(MemTokenStore::default());
        store.save(Token {
            access_token: "access-1".into(),
            refresh_token: "refresh-1".into(),
            expires_at: None, // intentionally None to test backfill + refresh
        });

        let validated = Arc::new(AtomicI32::new(0));
        let (tx, mut rx) = mpsc::channel(2);

        let store_load = Arc::clone(&store);
        let store_clear = Arc::clone(&store);
        let store_update = Arc::clone(&store);
        let store_refresh = Arc::clone(&store);
        let validated_cb = Arc::clone(&validated);
        let now_cb = Arc::clone(&now_fn);

        let mgr = TokenManager::new(TokenManagerConfig {
            name: "Test".into(),
            refresh_margin: Some(Duration::from_secs(15 * 60)),
            check_interval: Some(Duration::from_millis(15)),
            validate_interval: Some(Duration::from_millis(30)),
            now: Some(now_fn),
            load: Some(Arc::new(move || store_load.load())),
            clear: Some(Arc::new(move || store_clear.clear())),
            validate: Some(Arc::new(move |_at| {
                let validated_cb = Arc::clone(&validated_cb);
                Box::pin(async move {
                    validated_cb.fetch_add(1, Ordering::SeqCst);
                    Ok(ValidationResult {
                        valid: true,
                        expires_in: Some(Duration::from_secs(5 * 60)), // below 15m margin
                        unauthorized: false,
                    })
                })
            })),
            update_expiry: Some(Arc::new(move |exp| {
                if let Ok(mut tok) = store_update.load() {
                    tok.expires_at = Some(exp);
                    store_update.save(tok);
                }
                Ok(())
            })),
            refresh: Some(Arc::new(move |_rt| {
                let store_refresh = Arc::clone(&store_refresh);
                let now_cb = Arc::clone(&now_cb);
                let tx = tx.clone();
                Box::pin(async move {
                    let next = Token {
                        access_token: "access-validated-refreshed".into(),
                        refresh_token: "refresh-2".into(),
                        expires_at: Some(now_cb() + chrono::TimeDelta::hours(4)),
                    };
                    store_refresh.save(next.clone());
                    let _ = tx.try_send(next.access_token.clone());
                    Ok(next)
                })
            })),
            ..Default::default()
        });

        mgr.start_background_refresh();

        *cur_time.lock() += chrono::TimeDelta::hours(1);

        let tok = tokio::time::timeout(Duration::from_secs(2), rx.recv())
            .await
            .expect("timed out waiting for validation-triggered refresh")
            .expect("channel closed");
        assert_eq!(tok, "access-validated-refreshed");
        assert!(validated.load(Ordering::SeqCst) >= 1);

        mgr.stop_background_refresh().await;
    }

    #[tokio::test]
    async fn test_proactive_transient_failure_returns_still_valid_token() {
        let store = Arc::new(MemTokenStore::default());
        store.save(Token {
            access_token: "still-good".into(),
            refresh_token: "refresh-1".into(),
            expires_at: Some(Utc::now() + chrono::TimeDelta::minutes(5)), // within 15m margin, > 5s usable buffer
        });

        let store_load = Arc::clone(&store);
        let mgr = TokenManager::new(TokenManagerConfig {
            name: "Test".into(),
            refresh_margin: Some(Duration::from_secs(15 * 60)),
            load: Some(Arc::new(move || store_load.load())),
            refresh: Some(Arc::new(|_| {
                Box::pin(async { Err(OAuthError::Transient("network hiccup".into())) })
            })),
            ..Default::default()
        });

        let tok = mgr
            .get_valid_access_token()
            .await
            .expect("should fall back to still-valid access token");
        assert_eq!(tok, "still-good");
    }

    #[tokio::test]
    async fn test_handle_unauthorized_without_refresh_token_clears_permanently() {
        let store = Arc::new(MemTokenStore::default());
        store.save(Token {
            access_token: "only-access".into(),
            refresh_token: String::new(),
            expires_at: Some(Utc::now() + chrono::TimeDelta::hours(1)),
        });

        let notified = Arc::new(AtomicI32::new(0));
        let store_load = Arc::clone(&store);
        let store_clear = Arc::clone(&store);
        let mgr = TokenManager::new(TokenManagerConfig {
            name: "Test".into(),
            load: Some(Arc::new(move || store_load.load())),
            clear: Some(Arc::new(move || store_clear.clear())),
            ..Default::default()
        });
        let notified_cb = Arc::clone(&notified);
        mgr.add_on_auth_change(Arc::new(move || {
            notified_cb.fetch_add(1, Ordering::SeqCst);
        }));

        let err = mgr
            .handle_unauthorized("only-access")
            .await
            .expect_err("expected permanent error");
        assert!(is_permanent_auth_error(&err));
        assert!(!mgr.has_token());
        assert_eq!(notified.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn test_permanent_auth_error_display_variants() {
        let err_msg = PermanentAuthError::new(400, "invalid_grant");
        assert_eq!(
            err_msg.to_string(),
            "permanent oauth error (status 400): invalid_grant"
        );

        let err_only_code = PermanentAuthError::new(401, "");
        assert_eq!(
            err_only_code.to_string(),
            "permanent oauth error (status 401)"
        );

        let err_wrapped = PermanentAuthError::with_source(
            400,
            "bad json",
            std::io::Error::new(std::io::ErrorKind::InvalidData, "eof"),
        );
        assert_eq!(
            err_wrapped.to_string(),
            "permanent oauth error (status 400): bad json: eof"
        );
    }
}
