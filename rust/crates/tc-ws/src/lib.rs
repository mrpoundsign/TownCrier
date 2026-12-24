//! Dual-mode Protobuf/JSON WebSocket control server, HTTP REST API, and OBS Browser Source overlays.
//!
//! Ported from Go package `internal/ws`.
//!
//! # Go `Test*` Parity Checklist (31 tests)
//!
//! ## `actions_api_test.go` (1)
//! - [x] `TestHTTPExternalActionsEndpoints` -> `tests_actions_api::http_external_actions_endpoints`
//!
//! ## `netutil_test.go` (5)
//! - [x] `TestHostPredicatesAndJoinHostPort` -> `tests_netutil::host_predicates_and_join_host_port`
//! - [x] `TestSortNetworkInterfaces` -> `tests_netutil::sort_network_interfaces_order`
//! - [x] `TestReachableAndResolveOverlayHosts` -> `tests_netutil::reachable_and_resolve_overlay_hosts`
//! - [x] `TestFormatOptionLabelAndMaskedURL` -> `tests_netutil::format_option_label_and_masked_url`
//! - [x] `TestGenerateAuthToken` -> `tests_netutil::generate_auth_token_properties`
//!
//! ## `overlay_style_test.go` (7)
//! - [x] `TestChatTTSOverlayStyleParseAndCSS` -> `tests_overlay_style::chat_tts_overlay_style_parse_and_css`
//! - [x] `TestResolveHostThemeVarsParity` -> `tests_overlay_style::resolve_host_theme_vars_parity`
//! - [x] `TestSubtitlesOverlayStyleParseAndCSS` -> `tests_overlay_style::subtitles_overlay_style_parse_and_css`
//! - [x] `TestUnifiedLayoutParseAndMarshal` -> `tests_overlay_style::unified_layout_parse_and_marshal`
//! - [x] `TestOverlayEventsForwardsPluginStyleSSE` -> `tests_overlay_style::overlay_events_forwards_plugin_style_sse`
//! - [x] `TestGlobalThemeOverridesAndSubtitlesInheritance` -> `tests_overlay_style::global_theme_overrides_and_subtitles_inheritance`
//! - [x] `TestChatOverlayPlatformBackgroundsAndEventColors` -> `tests_overlay_style::chat_overlay_platform_backgrounds_and_event_colors`
//!
//! ## `plugin_overlay_test.go` (3)
//! - [x] `TestPluginOverlayRoutesAndSSE` -> `tests_plugin_overlay::plugin_overlay_routes_and_sse`
//! - [x] `TestPluginOverlayWidgetsReplayStateStyleDesignerAndSDK` -> `tests_plugin_overlay::plugin_overlay_widgets_replay_state_style_designer_and_sdk`
//! - [x] `TestOverlayModeStrictRouteGating` -> `tests_plugin_overlay::overlay_mode_strict_route_gating`
//!
//! ## `race_test.go` (2)
//! - [x] `TestServerSSEBroadcastAndStopRace` -> `tests_race::server_sse_broadcast_and_stop_race`
//! - [x] `TestHandleSSEExitsImmediatelyWhenStopChanClosedRace` -> `tests_race::handle_sse_exits_immediately_when_stop_chan_closed_race`
//!
//! ## `server_test.go` (13)
//! - [x] `TestServerDualModeProtobufAndJSONWebSocket` -> `tests_server::server_dual_mode_protobuf_and_json_websocket`
//! - [x] `TestServerHTTPRESTAndAuth` -> `tests_server::server_http_rest_and_auth`
//! - [x] `TestServerOverlayEndpointsAndFeatureGating` -> `tests_server::server_overlay_endpoints_and_feature_gating`
//! - [x] `TestServerSubtitlesOverlayAndSSE` -> `tests_server::server_subtitles_overlay_and_sse`
//! - [x] `TestOverlayEmoteAndCheermoteSupport` -> `tests_server::overlay_emote_and_cheermote_support`
//! - [x] `TestServerWildcardBindAddrAndLoopbackReachability` -> `tests_server::server_wildcard_bind_addr_and_loopback_reachability`
//! - [x] `TestServerLastErrorRecordedAndCleared` -> `tests_server::server_last_error_recorded_and_cleared`
//! - [x] `TestWithLoopbackOnly` -> `tests_server::with_loopback_only_guard`
//! - [x] `TestBroadcastOverlayChatReloadTargetsChatStreamOnly` -> `tests_server::broadcast_overlay_chat_reload_targets_chat_stream_only`
//! - [x] `TestOverlayAvatarEndpointTikTokLikesStreamAndQueryOverrides` -> `tests_server::overlay_avatar_endpoint_tiktok_likes_stream_and_query_overrides`
//! - [x] `TestOverlayChatSummaryPositionAndScrollDirection` -> `tests_server::overlay_chat_summary_position_and_scroll_direction`
//! - [x] `TestOverlayChatGroupMessages` -> `tests_server::overlay_chat_group_messages`
//! - [x] `TestCORSAndOriginHardening` -> `tests_server::cors_and_origin_hardening`

#![forbid(unsafe_code)]

pub mod actions_api;
pub mod netutil;
pub mod overlay;
pub mod overlay_assets;
pub mod overlay_style;
pub mod overlay_subtitles;
pub mod plugin_overlay;
pub mod server;

pub use actions_api::*;
pub use netutil::*;
pub use overlay::*;
pub use overlay_assets::*;
pub use overlay_style::*;
pub use overlay_subtitles::*;
pub use plugin_overlay::*;
pub use server::*;

#[cfg(test)]
mod tests_actions_api;
#[cfg(test)]
mod tests_netutil;
#[cfg(test)]
mod tests_overlay_style;
#[cfg(test)]
mod tests_plugin_overlay;
#[cfg(test)]
mod tests_race;
#[cfg(test)]
mod tests_server;
