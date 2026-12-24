#![forbid(unsafe_code)]
//! Kick live chat and event streaming via Pusher WebSocket, Kick Public API v1
//! moderation & channel actions, OAuth 2.1 Authorization Code + PKCE S256 manager,
//! and local `kicktest` mock server.
//!
//! Ported from Go packages `pkg/platform/kick` and `pkg/platform/kick/kicktest`.
//!
//! # Go `Test*` Parity Checklist (19 in `pkg/platform/kick` + 1 in `kicktest` = 20)
//!
//! ## `actions_test.go` (3)
//! - [x] `TestKickSendChatMessage` -> `tests_actions::kick_send_chat_message`
//! - [x] `TestKickListCustomRewards` -> `tests_actions::kick_list_custom_rewards`
//! - [x] `TestKickChannelActionsLookupAndScopes` -> `tests_actions::kick_channel_actions_lookup_and_scopes`
//!
//! ## `kick_test.go` (13)
//! - [x] `TestNormalizeChannelInfo` -> `tests_kick::normalize_channel_info_cases`
//! - [x] `TestParseKickEmotes` -> `tests_kick::parse_kick_emotes_cases`
//! - [x] `TestParseRecordedKickFixtures` -> `tests_kick::parse_recorded_kick_fixtures`
//! - [x] `TestConnectorEndToEndWithMockPusher` -> `tests_kick::connector_end_to_end_with_mock_pusher`
//! - [x] `TestParseKickFollowAndGiftEvents` -> `tests_kick::parse_kick_follow_and_gift_events`
//! - [x] `TestDualChannelPusherSubscription` -> `tests_kick::dual_channel_pusher_subscription`
//! - [x] `TestKickLiveStreamStateTransitions` -> `tests_kick::kick_live_stream_state_transitions`
//! - [x] `TestParsePusherErrorFrame` -> `tests_kick::parse_pusher_error_frame`
//! - [x] `TestConnectorPusherErrorBackoffAndStatusDedup` -> `tests_kick::connector_pusher_error_backoff_and_status_dedup`
//! - [x] `TestParseKickBotBadgeSignal` -> `tests_kick::parse_kick_bot_badge_signal`
//! - [x] `TestKickInlineProfilePicAndLookupAvatarURL` -> `tests_kick::kick_inline_profile_pic_and_lookup_avatar_url`
//! - [x] `TestKickUnbanUser` -> `tests_kick::kick_unban_user`
//! - [x] `TestKickLookupAvatarByUserIDPublicAPIAndFallback` -> `tests_kick::kick_lookup_avatar_by_user_id_public_api_and_fallback`
//!
//! ## `moderation_test.go` (2)
//! - [x] `TestKickOAuthPKCEAndModeration` -> `tests_moderation::kick_oauth_pkce_and_moderation`
//! - [x] `TestKickTransientRefreshErrorPreservesTokens` -> `tests_moderation::kick_transient_refresh_error_preserves_tokens`
//!
//! ## `testmain_test.go` (1)
//! - [x] `TestMain` -> All unit tests bind local loopback `axum` servers on `127.0.0.1:0`
//!   and inject mock URLs; no test dials external hosts.
//!
//! ## `kicktest/server_test.go` (1)
//! - [x] `TestServerPusherAndLiveCheck` -> `tests_kicktest::server_pusher_and_live_check`

pub mod actions;
pub mod connector;
pub mod error;
pub mod kicktest;
pub mod moderation;
pub mod oauth;
pub mod parser;

pub use actions::{ChannelLookupInfo, CustomReward};
pub use connector::{
    normalize_channel_info, resolve_channel_info, ChannelInfo, CheckFollowerFn, CheckLiveFn,
    ConnectionStatus, Connector, EventCallback, ModerationCallback, StatusCallback,
    StreamStateCallback, DEFAULT_FOLLOWER_CACHE_TTL, DEFAULT_KICK_API_BASE, DEFAULT_PUSHER_APP_KEY,
    DEFAULT_PUSHER_WS_URL,
};
pub use error::KickError;
pub use oauth::{
    default_kick_client_secret, generate_pkce, required_scopes_for_action, OAuthManager, TokenData,
    BOT_WRITE_KICK_SCOPES, DEFAULT_KICK_CLIENT_ID, DEFAULT_KICK_PUBLIC_API_BASE_URL,
    DEFAULT_KICK_REDIRECT_PORT, DEFAULT_KICK_SCOPES,
};
pub use parser::{
    parse_kick_emotes, parse_pusher_frame, parse_stream_state_event, PusherEnvelope, PusherError,
};

#[cfg(test)]
mod tests_actions;
#[cfg(test)]
mod tests_kick;
#[cfg(test)]
mod tests_kicktest;
#[cfg(test)]
mod tests_moderation;
