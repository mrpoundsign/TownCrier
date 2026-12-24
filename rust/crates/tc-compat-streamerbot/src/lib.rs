//! Streamer.bot export package decoder/mapper and WebSocket compatibility server/bridge.
//!
//! Ported from Go package `internal/compat/streamerbot`.
//!
//! # Go `Test*` Parity Checklist (24 tests)
//!
//! ## `decode_test.go` (3)
//! - [x] `TestDecodeFormatsRoundTrip` -> `tests_decode::decode_formats_round_trip`
//! - [x] `TestDecodeErrors` -> `tests_decode::decode_errors`
//! - [x] `TestDecodeNS4EMagicAndLegacyActionsFallback` -> `tests_decode::decode_ns4e_magic_and_legacy_actions_fallback`
//!
//! ## `mapper_test.go` (14)
//! - [x] `TestNormalizeTemplate` -> `tests_mapper::normalize_template_rewrites_aliases`
//! - [x] `TestMapPackageComprehensive` -> `tests_mapper::map_package_comprehensive`
//! - [x] `TestSampleSBFixtureDecodesAndMaps` -> `tests_mapper::sample_sb_fixture_decodes_and_maps`
//! - [x] `TestMapPackageStreamerBot10xNumericIDsAndSBAE` -> `tests_mapper::map_package_streamerbot_10x_numeric_ids_and_sbae`
//! - [x] `TestMapPackageFollowageNumericTypes21_50_51` -> `tests_mapper::map_package_followage_numeric_types_21_50_51`
//! - [x] `TestMapPackagePhase4NumericTriggers` -> `tests_mapper::map_package_phase4_numeric_triggers`
//! - [x] `TestMapPackagePhase4SubActions` -> `tests_mapper::map_package_phase4_sub_actions`
//! - [x] `TestMapPackagePhase5TwitchHelixMappings` -> `tests_mapper::map_package_phase5_twitch_helix_mappings`
//! - [x] `TestMapPackageNumericGlobalSet122` -> `tests_mapper::map_package_numeric_global_set_122`
//! - [x] `TestMapPackageNumericSendMessage10AndComment1009` -> `tests_mapper::map_package_numeric_send_message_10_and_comment_1009`
//! - [x] `TestMapPackageUnsupportedStepsSummaryCount` -> `tests_mapper::map_package_unsupported_steps_summary_count`
//! - [x] `TestMapPackageExtendedSubActionsTriggersAndTimerRemapping` -> `tests_mapper::map_package_extended_sub_actions_triggers_and_timer_remapping`
//! - [x] `TestMapPackageCommentHighlightColorAndLiteralText` -> `tests_mapper::map_package_comment_highlight_color_and_literal_text`
//! - [x] `TestCommunityAuditNumericSubActionsTriggersAndRemapping` -> `tests_mapper::community_audit_numeric_sub_actions_triggers_and_remapping`
//!
//! ## `ws_compat_test.go` (7)
//! - [x] `TestWSServerProtocolAndSubscriptions` -> `tests_ws_compat::ws_server_protocol_and_subscriptions`
//! - [x] `TestWSServerAuthenticationAndDedicatedListener` -> `tests_ws_compat::ws_server_authentication_and_dedicated_listener`
//! - [x] `TestWSServerDedicatedOnlyMode` -> `tests_ws_compat::ws_server_dedicated_only_mode`
//! - [x] `TestWSServerPhase3RequestsAndRichEvents` -> `tests_ws_compat::ws_server_phase3_requests_and_rich_events`
//! - [x] `TestWSBridgePhase3Helpers` -> `tests_ws_compat::ws_bridge_phase3_helpers`
//! - [x] `TestWSServerChatRDPayloadsAndDebugToggle` -> `tests_ws_compat::ws_server_chatrd_payloads_and_debug_toggle`
//! - [x] `TestWSServerOriginHardening` -> `tests_ws_compat::ws_server_origin_hardening`

#![forbid(unsafe_code)]

pub mod decode;
pub mod mapper;
pub mod ws_bridge;
pub mod ws_server;

pub use decode::*;
pub use mapper::*;
pub use ws_bridge::*;
pub use ws_server::*;

#[cfg(test)]
mod tests_decode;
#[cfg(test)]
mod tests_mapper;
#[cfg(test)]
mod tests_ws_compat;
