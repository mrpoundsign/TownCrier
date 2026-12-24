//! Twitch IRC, EventSub WebSocket, Helix API, outbound chat/moderation actions,
//! cheermote resolution, OAuth Device Code flow, and `twitchtest` mock server.
//!
//! Ported from Go packages `pkg/platform/twitch` and `pkg/platform/twitch/twitchtest`.
//!
//! # Go `Test*` Parity Checklist (46 unit tests + `TestMain` = 47 total)
//!
//! ## `actions_test.go` (9)
//! - [x] `TestBotOAuthScopesAndPrefixIsolation` -> `tests_actions::bot_oauth_scopes_and_prefix_isolation`
//! - [x] `TestTwitchOutboundActionsWithBotAccount` -> `tests_actions::twitch_outbound_actions_with_bot_account`
//! - [x] `TestLookupUserCachesFoundAndMissingAndSkipsErrors` -> `tests_actions::lookup_user_caches_found_and_missing_and_skips_errors`
//! - [x] `TestGetChannelInfoDirectByIDAndByLoginCaching` -> `tests_actions::get_channel_info_direct_by_id_and_by_login_caching`
//! - [x] `TestTwitchExtendedPlatformActionsAndScopes` -> `tests_actions::twitch_extended_platform_actions_and_scopes`
//! - [x] `TestBotAccountScopesPollTokenStringAndNotify` -> `tests_actions::bot_account_scopes_poll_token_string_and_notify`
//! - [x] `TestGetBroadcasterInfoAndGetFollowAge` -> `tests_actions::get_broadcaster_info_and_get_follow_age`
//! - [x] `TestPhase5TwitchHelixPollsPredictionsWhisperWarnModsVipsClipsRewards` -> `tests_actions::phase5_twitch_helix_polls_predictions_whisper_warn_mods_vips_clips_rewards`
//! - [x] `TestCommunityAuditTwitchHelixEndpoints` -> `tests_actions::community_audit_twitch_helix_endpoints`
//!
//! ## `cheermotes_test.go` (4)
//! - [x] `TestParseHelixCheermotesAndResolve` -> `tests_cheermotes::parse_helix_cheermotes_and_resolve`
//! - [x] `TestExtractIRCCheermoteSpansAndConnector` -> `tests_cheermotes::extract_irc_cheermote_spans_and_connector`
//! - [x] `TestEventSubCheermoteAndNotificationFragments` -> `tests_cheermotes::event_sub_cheermote_and_notification_fragments`
//! - [x] `TestFetchCheermotesFromHelix` -> `tests_cheermotes::fetch_cheermotes_from_helix`
//!
//! ## `connector_test.go` (10)
//! - [x] `TestCleanChannelName` -> `tests_connector::clean_channel_name_cases`
//! - [x] `TestExtractRoles` -> `tests_connector::extract_roles_cases`
//! - [x] `TestMapEmotes` -> `tests_connector::map_emotes_cases`
//! - [x] `TestConnectorPrivateMessageHandling` -> `tests_connector::connector_private_message_handling`
//! - [x] `TestConnectorModerationHandling` -> `tests_connector::connector_moderation_handling`
//! - [x] `TestConnectorUserNoticeHandling` -> `tests_connector::connector_user_notice_handling`
//! - [x] `TestConnectorWatchStreakAndExtendedUserNotices` -> `tests_connector::connector_watch_streak_and_extended_user_notices`
//! - [x] `TestConnectorBotBadgeSignal` -> `tests_connector::connector_bot_badge_signal`
//! - [x] `TestConnectorIRCUserColorAndCachedAvatar` -> `tests_connector::connector_irc_user_color_and_cached_avatar`
//! - [x] `TestConnectorIRCActionMessages` -> `tests_connector::connector_irc_action_messages`
//!
//! ## `eventsub_test.go` (14)
//! - [x] `TestParseEventSubNotification` -> `tests_eventsub::parse_event_sub_notification_cases`
//! - [x] `TestEventSubEndToEndWebSocket` -> `tests_eventsub::event_sub_end_to_end_websocket`
//! - [x] `TestTwitchCheckChannelLiveHelixAndGQL` -> `tests_eventsub::twitch_check_channel_live_helix_and_gql`
//! - [x] `TestCheckUserFollowingAndTTLCache` -> `tests_eventsub::check_user_following_and_ttl_cache`
//! - [x] `TestParseEventSubChatNotifications` -> `tests_eventsub::parse_event_sub_chat_notifications`
//! - [x] `TestParseEventSubBitsUseAndAutomaticRedemptions` -> `tests_eventsub::parse_event_sub_bits_use_and_automatic_redemptions`
//! - [x] `TestEventSubDeduplicatesAutomaticRewardsAndPowerUps` -> `tests_eventsub::event_sub_deduplicates_automatic_rewards_and_power_ups`
//! - [x] `TestEventSub401RefreshesAndRetriesSubscriptions` -> `tests_eventsub::event_sub_401_refreshes_and_retries_subscriptions`
//! - [x] `TestEventSubKeepaliveReadDeadlineTriggersDisconnect` -> `tests_eventsub::event_sub_keepalive_read_deadline_triggers_disconnect`
//! - [x] `TestEventSubRevocationAuthorizationRevoked` -> `tests_eventsub::event_sub_revocation_authorization_revoked`
//! - [x] `TestCheckChannelLive401RefreshesAndRetries` -> `tests_eventsub::check_channel_live_401_refreshes_and_retries`
//! - [x] `TestParseEventSubBotBadgeSignal` -> `tests_eventsub::parse_event_sub_bot_badge_signal`
//! - [x] `TestParseEventSubUserColorAndLookupAvatarURL` -> `tests_eventsub::parse_event_sub_user_color_and_lookup_avatar_url`
//! - [x] `TestParseEventSubOutgoingRaidAndReplyText` -> `tests_eventsub::parse_event_sub_outgoing_raid_and_reply_text`
//!
//! ## `moderation_test.go` (3)
//! - [x] `TestParseAutoModEvent` -> `tests_moderation::parse_automod_event_cases`
//! - [x] `TestHelixModerationEndpoints` -> `tests_moderation::helix_moderation_endpoints`
//! - [x] `TestResolveAutoModMessageNotFound` -> `tests_moderation::resolve_automod_message_not_found`
//!
//! ## `oauth_test.go` (5)
//! - [x] `TestRequestDeviceCode` -> `tests_oauth::request_device_code`
//! - [x] `TestPollTokenSuccess` -> `tests_oauth::poll_token_success`
//! - [x] `TestRefreshToken` -> `tests_oauth::refresh_token`
//! - [x] `TestTwitchConcurrentRefreshStampede` -> `tests_oauth::twitch_concurrent_refresh_stampede`
//! - [x] `TestTwitchTransientErrorPreservesTokens` -> `tests_oauth::twitch_transient_error_preserves_tokens`
//!
//! ## `testmain_test.go` (1)
//! - [x] `TestMain` -> N/A (Go config isolation guard; Rust tests use `tc_secrets::MemoryStore` & local servers)
//!
//! ## `twitchtest/server_test.go` (1)
//! - [x] `TestServerAnonymousIRCAndLiveTransition` -> `tests_twitchtest::server_anonymous_irc_and_live_transition`
//!
//! ## Additional Rust IRC Parser Tests
//! - [x] `tests_irc::parse_privmsg_tags_badges_emotes_bits_reply_ctcp`
//! - [x] `tests_irc::parse_usernotice_and_moderation_lines`

#![forbid(unsafe_code)]

use thiserror::Error;

pub mod actions;
pub mod cheermotes;
pub mod connector;
pub mod eventsub;
pub mod irc;
pub mod moderation;
pub mod oauth;
pub mod twitchtest;

pub use actions::*;
pub use cheermotes::*;
pub use connector::*;
pub use eventsub::*;
pub use irc::*;
pub use moderation::*;
pub use oauth::*;

/// Errors returned by Twitch IRC, EventSub, Helix API, and OAuth operations.
#[derive(Debug, Error)]
pub enum TwitchError {
    /// Indicates Twitch Helix returned 404 for an AutoMod held message
    /// (expired after 5 minutes or already resolved by another moderator).
    #[error("automod held message not found or already resolved")]
    AutoModMessageNotFound,

    /// Internal sentinel when an EventSub subscription request returns HTTP 401.
    #[error("eventsub HTTP 401 unauthorized: {0}")]
    EventSubUnauthorized(String),

    /// An IRC client disconnected cleanly.
    #[error("irc client disconnected")]
    ClientDisconnected,

    /// OAuth lifecycle or token error.
    #[error(transparent)]
    OAuth(#[from] tc_oauth::OAuthError),

    /// Secret store error.
    #[error(transparent)]
    Secret(#[from] tc_secrets::SecretError),

    /// HTTP client error.
    #[error("http error: {0}")]
    Http(#[from] reqwest::Error),

    /// JSON serialization/deserialization error.
    #[error("json error: {0}")]
    Json(#[from] serde_json::Error),

    /// URL parsing error.
    #[error("invalid url: {0}")]
    Url(#[from] url::ParseError),

    /// WebSocket transport error.
    #[error("websocket error: {0}")]
    WebSocket(String),

    /// Non-success HTTP response from Twitch API.
    #[error("{context} (status {status}): {body}")]
    ApiStatus {
        context: String,
        status: u16,
        body: String,
    },

    /// Context / shutdown cancellation.
    #[error("cancelled")]
    Cancelled,

    /// Keepalive read deadline elapsed without receiving a WebSocket frame.
    #[error("eventsub keepalive timeout after {0:?}")]
    KeepaliveTimeout(std::time::Duration),

    /// Authorization was permanently revoked.
    #[error("eventsub subscription authorization_revoked ({0})")]
    AuthorizationRevoked(String),

    /// Invalid input or configuration error.
    #[error("{0}")]
    InvalidInput(String),

    /// Generic Twitch error message.
    #[error("{0}")]
    Other(String),
}

impl TwitchError {
    /// Returns `true` if this error represents [`TwitchError::AutoModMessageNotFound`].
    pub fn is_automod_not_found(&self) -> bool {
        matches!(self, Self::AutoModMessageNotFound)
    }

    /// Returns `true` if this error represents an EventSub HTTP 401 unauthorized response.
    pub fn is_eventsub_unauthorized(&self) -> bool {
        matches!(self, Self::EventSubUnauthorized(_))
    }

    /// Returns `true` if this error represents a clean IRC client disconnect.
    pub fn is_client_disconnected(&self) -> bool {
        matches!(self, Self::ClientDisconnected)
    }
}

#[cfg(test)]
mod tests_actions;
#[cfg(test)]
mod tests_cheermotes;
#[cfg(test)]
mod tests_connector;
#[cfg(test)]
mod tests_eventsub;
#[cfg(test)]
mod tests_irc;
#[cfg(test)]
mod tests_moderation;
#[cfg(test)]
mod tests_oauth;
#[cfg(test)]
mod tests_twitchtest;
