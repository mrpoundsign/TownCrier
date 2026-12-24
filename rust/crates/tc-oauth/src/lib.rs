#![forbid(unsafe_code)]
//! Platform profile URL helpers, OAuth2 token lifecycle management, PKCE helpers,
//! loopback callback HTTP server, and token exchange/refresh client.
//!
//! Ported from Go packages `pkg/platform` and `pkg/platform/oauth`:
//!
//! Go `Test*` inventory checklist:
//! - `pkg/platform`:
//!   - [x] `TestProfileURL` -> `profile::tests::test_profile_url`
//! - `pkg/platform/oauth`:
//!   - [x] `TestConcurrentRefreshStampedeSingleFlight` -> `manager::tests::test_concurrent_refresh_stampede_single_flight`
//!   - [x] `TestHandleUnauthorizedStaleDeduplication` -> `manager::tests::test_handle_unauthorized_stale_deduplication`
//!   - [x] `TestTransientErrorPreservesTokensAndPermanentClears` -> `manager::tests::test_transient_error_preserves_tokens_and_permanent_clears`
//!   - [x] `TestBackgroundRefreshProactiveAndTransientRetry` -> `manager::tests::test_background_refresh_proactive_and_transient_retry`
//!   - [x] `TestBackgroundValidationBackfillsExpiryAndRefreshes` -> `manager::tests::test_background_validation_backfills_expiry_and_refreshes`

pub mod manager;
pub mod pkce;
pub mod profile;

pub use manager::{
    is_permanent_auth_error, AuthChangeCallback, ClearFn, ClockFn, LoadFn, OAuthError,
    PermanentAuthError, RefreshFn, RefreshFuture, Token, TokenManager, TokenManagerConfig,
    UpdateExpiryFn, ValidateFn, ValidateFuture, ValidationResult, DEFAULT_CHECK_INTERVAL,
    DEFAULT_MAX_RETRY_BACKOFF, DEFAULT_MIN_RETRY_BACKOFF, DEFAULT_REFRESH_MARGIN,
    MIN_USABLE_TOKEN_BUFFER,
};
pub use pkce::{
    build_authorize_url, constant_time_eq, generate_state, validate_state, verify_pkce_s256,
    AuthorizeUrlParams, CallbackConfig, CallbackResult, CallbackServer, ExchangeCodeRequest,
    OAuthClient, PkcePair, RefreshTokenRequest, TokenEndpointResponse, DEFAULT_CALLBACK_PATH,
    DEFAULT_HTTP_TIMEOUT,
};
pub use profile::profile_url;
