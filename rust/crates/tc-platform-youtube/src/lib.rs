//! Zero-config YouTube Live stream discovery, InnerTube live chat polling,
//! multi-broadcast support (simultaneous horizontal + vertical streams),
//! YouTube Data API v3 fallback & moderation, outbound chat/broadcast actions,
//! Google Desktop OAuth 2.0 PKCE authentication, and local test harness.
//!
//! Ported from Go packages `pkg/platform/youtube` and `pkg/platform/youtube/youtubetest`.
//!
//! # Go `Test*` Parity Checklist
//!
//! ## `pkg/platform/youtube/youtube_test.go` (7)
//! - [x] `TestNormalizeTarget` -> `tests_youtube::normalize_target`
//! - [x] `TestExtractBootstrapTokens` -> `tests_youtube::extract_bootstrap_tokens_cases`
//! - [x] `TestParseLiveChatResponse` -> `tests_youtube::parse_live_chat_response_all_items`
//! - [x] `TestConnectorLifecycleAndStream` -> `tests_youtube::connector_lifecycle_and_stream`
//! - [x] `TestParseYouTubeGiftRedemptionDonationAndRaid` -> `tests_youtube::parse_youtube_gift_redemption_donation_and_raid`
//! - [x] `TestParseYouTubeGiftMessageViewModel` -> `tests_youtube::parse_youtube_gift_message_view_model`
//! - [x] `TestExtractTextAndEmotesHighResAndEmojiIDFallback` -> `tests_youtube::extract_text_and_emotes_high_res_and_emoji_id_fallback`
//!
//! ## `pkg/platform/youtube/actions_test.go` (2)
//! - [x] `TestYouTubeSendChatMessage` -> `tests_actions::youtube_send_chat_message`
//! - [x] `TestYouTubeUpdateBroadcastMetadataAndCuepoint` -> `tests_actions::youtube_update_broadcast_metadata_and_cuepoint`
//!
//! ## `pkg/platform/youtube/moderation_test.go` (5)
//! - [x] `TestYouTubeOAuthPKCEAndRefresh` -> `tests_moderation::youtube_oauth_pkce_and_refresh`
//! - [x] `TestYouTubeModerationEndpoints` -> `tests_moderation::youtube_moderation_endpoints`
//! - [x] `TestConnectorPrivateStreamDataAPIFallback` -> `tests_moderation::connector_private_stream_data_api_fallback`
//! - [x] `TestNormalizeDataAPIMessageID` -> `tests_moderation::normalize_data_api_message_id_cases`
//! - [x] `TestYouTubeTransientRefreshErrorPreservesTokens` -> `tests_moderation::youtube_transient_refresh_error_preserves_tokens`
//!
//! ## `pkg/platform/youtube/multistream_test.go` (5)
//! - [x] `TestExtractActiveLiveVideoIDs` -> `tests_multistream::extract_active_live_video_ids_cases`
//! - [x] `TestExtractWatchPageMetadata_Orientation` -> `tests_multistream::extract_watch_page_metadata_orientation`
//! - [x] `TestSelectActiveBroadcasts_MultiAndDualFormatDedup` -> `tests_multistream::select_active_broadcasts_multi_and_dual_format_dedup`
//! - [x] `TestConnector_MultiStreamDiscoveryAndMidStreamPickup` -> `tests_multistream::connector_multi_stream_discovery_and_mid_stream_pickup`
//! - [x] `TestModeration_MultiStreamDeleteAndBanAll` -> `tests_multistream::moderation_multi_stream_delete_and_ban_all`
//!
//! ## `pkg/platform/youtube/testmain_test.go` (1)
//! - [x] `TestMain` (loopback-only HTTP guard) -> local `axum` servers on `127.0.0.1:0` only
//!
//! ## `pkg/platform/youtube/youtubetest/server_test.go` (1)
//! - [x] `TestServerLiveChatAndLiveCheck` -> `tests_youtubetest::server_live_chat_and_live_check`

#![forbid(unsafe_code)]

pub mod actions;
pub mod connector;
pub mod error;
pub mod moderation;
pub mod oauth;
pub mod parser;
pub mod youtubetest;

pub use connector::{
    ConnectionStatus, Connector, EventCallback, ModerationCallback, StatusCallback,
    DEFAULT_YOUTUBE_BASE_URL,
};
pub use error::YouTubeError;
pub use moderation::{normalize_data_api_message_id, DEFAULT_YOUTUBE_API_BASE_URL};
pub use oauth::{
    default_youtube_client_secret, generate_pkce, OAuthManager, TokenData,
    DEFAULT_YOUTUBE_CLIENT_ID, DEFAULT_YOUTUBE_SCOPE,
};
pub use parser::{
    extract_active_live_video_ids, extract_bootstrap_tokens, extract_video_details,
    extract_video_id_and_details, extract_watch_page_metadata, normalize_streams_tab_url,
    normalize_target, parse_data_api_live_chat_response, parse_live_chat_response, ParsedChatBatch,
    StreamInfo, StreamOrientation,
};

#[cfg(test)]
mod tests_actions;
#[cfg(test)]
mod tests_moderation;
#[cfg(test)]
mod tests_multistream;
#[cfg(test)]
mod tests_youtube;
#[cfg(test)]
mod tests_youtubetest;
