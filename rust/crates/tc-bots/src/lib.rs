//! Known-bot matching, custom/viewer ignore & allow overrides, broadcaster detection,
//! and versioned bot list cache/update logic.
//!
//! Ported from Go `pkg/bots`.
//!
//! # Go `Test*` Parity Checklist (8 tests)
//!
//! ## `matcher_test.go` (8)
//! - [x] `TestMatcherKnownBots` -> `tests_matcher::matcher_known_bots`
//! - [x] `TestMatcherBotSignal` -> `tests_matcher::matcher_bot_signal`
//! - [x] `TestMatcherViewerOverrides` -> `tests_matcher::matcher_viewer_overrides`
//! - [x] `TestMatcherAddRemoveBot` -> `tests_matcher::matcher_add_remove_bot`
//! - [x] `TestIsBroadcasterAndShouldIgnoreBroadcaster` -> `tests_matcher::is_broadcaster_and_should_ignore_broadcaster`
//! - [x] `TestPerPlatformKnownBotsAndCustomBots` -> `tests_matcher::per_platform_known_bots_and_custom_bots`
//! - [x] `TestCheckAndUpdateAndCache` -> `tests_matcher::check_and_update_and_cache`
//! - [x] `TestParseCustomBotEntryAndEmptyVersionedJSON` -> `tests_matcher::parse_custom_bot_entry_and_empty_versioned_json`

#![forbid(unsafe_code)]

pub mod matcher;
pub mod updater;

pub use matcher::*;
pub use updater::*;

#[cfg(test)]
mod tests_matcher;
