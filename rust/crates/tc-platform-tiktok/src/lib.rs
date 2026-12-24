#![forbid(unsafe_code)]
//! Zero-config TikTok Live WebCast tracking, protobuf/gzip push frame decoding,
//! gift catalog & combo-streak debouncing, and local `tiktoktest` mock harness.
//!
//! Ported from Go packages `pkg/platform/tiktok` and `pkg/platform/tiktok/tiktoktest`.
//!
//! # Go `Test*` Parity Checklist (20 in `pkg/platform/tiktok` + 1 in `tiktoktest` = 21)
//!
//! ## `testmain_test.go` (1)
//! - [x] `TestMain` (loopback-only HTTP guard) -> all unit tests use in-memory `tiktoktest::Server`
//!   or local loopback `axum` servers on `127.0.0.1:0`; no test dials external hosts.
//!
//! ## `tiktok_test.go` (19)
//! - [x] `TestNormalizeUsername` -> `tests_tiktok::normalize_username_cases`
//! - [x] `TestGiftDebouncer_StreakRepeatEnd` -> `tests_tiktok::gift_debouncer_streak_repeat_end`
//! - [x] `TestGiftDebouncer_SlidingWindowTimeout` -> `tests_tiktok::gift_debouncer_sliding_window_timeout`
//! - [x] `TestGiftDebouncer_NonStreakableImmediate` -> `tests_tiktok::gift_debouncer_non_streakable_immediate`
//! - [x] `TestConnector_ChatFollowAndGiftEvents` -> `tests_tiktok::connector_chat_follow_and_gift_events`
//! - [x] `TestExtractRoles_FanClubAndSuperFan` -> `tests_tiktok::extract_roles_fan_club_and_super_fan`
//! - [x] `TestGiftCatalogAndHeartMeInlineImage` -> `tests_tiktok::gift_catalog_and_heart_me_inline_image`
//! - [x] `TestHandleTypedEvents_BarrageEmoteAndSubNotify` -> `tests_tiktok::handle_typed_events_barrage_emote_and_sub_notify`
//! - [x] `TestMapUserEventShare` -> `tests_tiktok::map_user_event_share`
//! - [x] `TestIsOfflineErrorAndSummarizePollError` -> `tests_tiktok::is_offline_error_and_summarize_poll_error`
//! - [x] `TestHandleRawEvent_PointerAndValueDisconnectEvent` -> `tests_tiktok::handle_raw_event_disconnect_event`
//! - [x] `TestConnector_IdleWatchdogForcesReconnect` -> `tests_tiktok::connector_idle_watchdog_forces_reconnect`
//! - [x] `TestConnector_SurfacesPollErrorAndRecovers` -> `tests_tiktok::connector_surfaces_poll_error_and_recovers`
//! - [x] `TestConnector_CheckLiveUser` -> `tests_tiktok::connector_check_live_user`
//! - [x] `TestGiftCatalogListAndLikeEventEmission` -> `tests_tiktok::gift_catalog_list_and_like_event_emission`
//! - [x] `TestMapChatEvent_PreservesSeparateUserFields` -> `tests_tiktok::map_chat_event_preserves_separate_user_fields`
//! - [x] `TestMapChatEvent_InvisibleNicknameFallsBackToUsername` -> `tests_tiktok::map_chat_event_invisible_nickname_falls_back_to_username`
//! - [x] `TestTikTokAvatarExtractionAndRoomLikesCallback` -> `tests_tiktok::tiktok_avatar_extraction_and_room_likes_callback`
//! - [x] `TestConnectorOutboundChatSender` -> `tests_tiktok::connector_outbound_chat_sender`
//!
//! ## `tiktoktest/server_test.go` (1)
//! - [x] `TestServerLiveTrackerAndEvents` -> `tests_tiktoktest::server_live_tracker_and_events`

pub mod client;
pub mod connector;
pub mod error;
pub mod events;
pub mod gifts;
pub mod proto;
pub mod tiktoktest;

pub use client::{
    decode_push_frame, decode_webcast_message, extract_sigi_live_room_user_info,
    parse_webcast_response, LiveClient, DEFAULT_SIGNER_URL, DEFAULT_TIKTOK_API_URL,
    DEFAULT_TIKTOK_BASE_URL,
};
pub use connector::{
    normalize_username, ConnectionStatus, Connector, EventCallback, EventStream, LiveTracker,
    RoomLikesCallback, SendChatFn, StatusCallback, StreamCloseFn, DEFAULT_HEARTBEAT_INTERVAL,
    DEFAULT_STREAM_IDLE_TIMEOUT, DEFAULT_STREAM_WAIT_POLL,
};
pub use error::TikTokError;
pub use events::{
    BadgeAttributes, BarrageEvent, ChatEvent, ControlEvent, DisconnectEvent, Emote, EmoteChatEvent,
    GiftEvent, GiftInfo, GiftInfoIcon, GiftInfoItem, LikeEvent, LiveRoom, LiveRoomUser,
    LiveRoomUserInfo, ProfilePicture, RoomEvent, RoomInfo, SubNotifyEvent, TikTokEvent, User,
    UserBadge, UserEvent, UserEventType, UserIdentity, ViewersEvent, CONTROL_ACTION_STREAM_ENDED,
    CONTROL_ACTION_STREAM_ENDED_BAN,
};
pub use gifts::{
    GiftCatalog, GiftCatalogEntry, GiftDebouncer, GiftInput, DEFAULT_GIFT_DEBOUNCE_WINDOW,
    DEFAULT_HEART_ME_GIFT_ID, DEFAULT_HEART_ME_ICON_URL, DEFAULT_ROSE_GIFT_ID,
    DEFAULT_ROSE_ICON_URL,
};

#[cfg(test)]
mod tests_tiktok;
#[cfg(test)]
mod tests_tiktoktest;
