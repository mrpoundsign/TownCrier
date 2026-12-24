//! Unified stream chat events, message sanitization/filtering, copypasta detection,
//! username naturalization, smart gender/pronoun voice routing, collision-avoidant
//! chatter voice and spatial seat trackers, read rules, and speech routing.
//!
//! Ported from Go `pkg/chat`.
//!
//! # Go `Test*` Parity Checklist (59 tests)
//!
//! ## `event_test.go` (6)
//! - [x] `TestNormalizeTwitchEmoteURL` -> `tests_event::normalize_twitch_emote_url`
//! - [x] `TestEmoteSpanImageURL` -> `tests_event::emote_span_image_url`
//! - [x] `TestEmoteSpanCheermoteJSONRoundTrip` -> `tests_event::emote_span_cheermote_json_round_trip`
//! - [x] `TestIsPaidOrEventLikeReturnsFalse` -> `tests_event::is_paid_or_event_like_returns_false`
//! - [x] `TestNormalizeHexColor` -> `tests_event::normalize_hex_color`
//! - [x] `TestStripCTCPActionAndShiftEmoteSpans` -> `tests_event::strip_ctcp_action_and_shift_emote_spans`
//!
//! ## `filter_test.go` (17)
//! - [x] `TestSanitizeEmotes` -> `tests_filter::sanitize_emotes`
//! - [x] `TestSanitizePureEmotes` -> `tests_filter::sanitize_pure_emotes`
//! - [x] `TestSanitizeEmotesWithUnicode` -> `tests_filter::sanitize_emotes_with_unicode`
//! - [x] `TestSanitizeURLs` -> `tests_filter::sanitize_urls`
//! - [x] `TestSanitizeSpam` -> `tests_filter::sanitize_spam`
//! - [x] `TestSanitizeBlocklist` -> `tests_filter::sanitize_blocklist`
//! - [x] `TestSanitizeTruncation` -> `tests_filter::sanitize_truncation`
//! - [x] `TestDefaultBadWordsAndEffectiveBlockedWords` -> `tests_filter::default_bad_words_and_effective_blocked_words`
//! - [x] `TestSanitizeDuplicateWords` -> `tests_filter::sanitize_duplicate_words`
//! - [x] `TestSanitizeEmoteAndEmojiDeduplication` -> `tests_filter::sanitize_emote_and_emoji_deduplication`
//! - [x] `TestSanitizeZalgoAndInternationalText` -> `tests_filter::sanitize_zalgo_and_international_text`
//! - [x] `TestSanitizeBrailleAndASCIIArt` -> `tests_filter::sanitize_braille_and_ascii_art`
//! - [x] `TestCopypastaFilter` -> `tests_filter::copypasta_filter`
//! - [x] `TestSanitizePausePunctuationAndIdempotency` -> `tests_filter::sanitize_pause_punctuation_and_idempotency`
//! - [x] `TestHasVisibleTextAndSpokenNameFallback` -> `tests_filter::has_visible_text_and_spoken_name_fallback`
//! - [x] `TestStripTwitchEmotePrefix` -> `tests_filter::strip_twitch_emote_prefix`
//! - [x] `TestSanitizeTwitchEmotePrefixStripping` -> `tests_filter::sanitize_twitch_emote_prefix_stripping`
//!
//! ## `gender_test.go` (9)
//! - [x] `TestClassifyVoiceGender` -> `tests_gender::classify_voice_gender`
//! - [x] `TestTokenizeAndInferUsernameGender` -> `tests_gender::tokenize_and_infer_username_gender`
//! - [x] `TestPronounCacheMemoryDiskAndHTTP` -> `tests_gender::pronoun_cache_memory_disk_and_http`
//! - [x] `TestSelectSmartChatterVoice` -> `tests_gender::select_smart_chatter_voice`
//! - [x] `TestRouterSmartGenderDoesNotMutateViewers` -> `tests_gender::router_smart_gender_does_not_mutate_viewers`
//! - [x] `TestFilterPermittedVoices` -> `tests_gender::filter_permitted_voices`
//! - [x] `TestRouterPermittedVoicesAndPlatformOverrides` -> `tests_gender::router_permitted_voices_and_platform_overrides`
//! - [x] `TestClassifyVoiceGenderCustomBlends` -> `tests_gender::classify_voice_gender_custom_blends`
//! - [x] `TestNeutralVoiceRoutingAndPreferNeutralPolicy` -> `tests_gender::neutral_voice_routing_and_prefer_neutral_policy`
//!
//! ## `naturalize_test.go` (2)
//! - [x] `TestNaturalizeUsername` -> `tests_naturalize::naturalize_username`
//! - [x] `TestRouterNaturalizeNamesAndNicknamePrecedence` -> `tests_naturalize::router_naturalize_names_and_nickname_precedence`
//!
//! ## `router_test.go` (9)
//! - [x] `TestRouterVoiceResolutionHierarchy` -> `tests_router::router_voice_resolution_hierarchy`
//! - [x] `TestRouterVoiceResolutionCaseInsensitive` -> `tests_router::router_voice_resolution_case_insensitive`
//! - [x] `TestRouterSpeedResolution` -> `tests_router::router_speed_resolution`
//! - [x] `TestRouterTextFormatting` -> `tests_router::router_text_formatting`
//! - [x] `TestRouterNotificationEvents` -> `tests_router::router_notification_events`
//! - [x] `TestRouterCoalesceConsecutiveMessages` -> `tests_router::router_coalesce_consecutive_messages`
//! - [x] `TestRouterOutgoingRaidFormatting` -> `tests_router::router_outgoing_raid_formatting`
//! - [x] `TestRouterSpatialSeatResolutionAndCommit` -> `tests_router::router_spatial_seat_resolution_and_commit`
//! - [x] `TestRouterAssignChatterPositionConcurrentDistinct` -> `tests_router::router_assign_chatter_position_concurrent_distinct`
//!
//! ## `rules_test.go` (9)
//! - [x] `TestEvaluateReadRules_AllChat` -> `tests_rules::evaluate_read_rules_all_chat`
//! - [x] `TestEvaluateReadRules_RoleGating` -> `tests_rules::evaluate_read_rules_role_gating`
//! - [x] `TestEvaluateReadRules_PrefixOnly` -> `tests_rules::evaluate_read_rules_prefix_only`
//! - [x] `TestEvaluateReadRules_PaidOnly` -> `tests_rules::evaluate_read_rules_paid_only`
//! - [x] `TestEvaluateReadRules_IgnoredPrefixes` -> `tests_rules::evaluate_read_rules_ignored_prefixes`
//! - [x] `TestEvaluateReadRules_FanClubLevel` -> `tests_rules::evaluate_read_rules_fan_club_level`
//! - [x] `TestExtractMentionsAndLeadingMention` -> `tests_rules::extract_mentions_and_leading_mention`
//! - [x] `TestNormalizeBroadcasterHandle` -> `tests_rules::normalize_broadcaster_handle`
//! - [x] `TestShouldIgnoreMentionOrReply` -> `tests_rules::should_ignore_mention_or_reply`
//!
//! ## `spatial_tracker_test.go` (3)
//! - [x] `TestAudienceSeatsAndPositionGeometry` -> `tests_spatial_tracker::audience_seats_and_position_geometry`
//! - [x] `TestChatterSpatialTrackerDeterminismCollisionAndOverflow` -> `tests_spatial_tracker::chatter_spatial_tracker_determinism_collision_and_overflow`
//! - [x] `TestChatterSpatialTrackerBoundsAssignmentsLRU` -> `tests_spatial_tracker::chatter_spatial_tracker_bounds_assignments_lru`
//!
//! ## `voice_tracker_test.go` (4)
//! - [x] `TestDeduplicateChatterVoicePoolAFAndAFHeart` -> `tests_voice_tracker::deduplicate_chatter_voice_pool_af_and_af_heart`
//! - [x] `TestChatterVoiceTrackerCollisionAvoidance` -> `tests_voice_tracker::chatter_voice_tracker_collision_avoidance`
//! - [x] `TestChatterVoiceTrackerAvoidReservedAndSaturation` -> `tests_voice_tracker::chatter_voice_tracker_avoid_reserved_and_saturation`
//! - [x] `TestRouterCommitDeferralResetAndAutoBlends` -> `tests_voice_tracker::router_commit_deferral_reset_and_auto_blends`

#![forbid(unsafe_code)]

pub mod badwords;
pub mod copypasta;
pub mod event;
pub mod filter;
pub mod gender;
pub mod naturalize;
pub mod pronouns;
pub mod router;
pub mod rules;
pub mod spatial_tracker;
mod unicode_cat;
pub mod voice_tracker;

pub use badwords::*;
pub use copypasta::*;
pub use event::*;
pub use filter::*;
pub use gender::*;
pub use naturalize::*;
pub use pronouns::*;
pub use router::*;
pub use rules::*;
pub use spatial_tracker::*;
pub use voice_tracker::*;

#[cfg(test)]
mod tests_event;
#[cfg(test)]
mod tests_filter;
#[cfg(test)]
mod tests_gender;
#[cfg(test)]
mod tests_naturalize;
#[cfg(test)]
mod tests_router;
#[cfg(test)]
mod tests_rules;
#[cfg(test)]
mod tests_spatial_tracker;
#[cfg(test)]
mod tests_voice_tracker;
