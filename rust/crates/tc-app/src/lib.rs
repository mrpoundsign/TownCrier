//! TownCrier application `Session` orchestrator, local `apptest` platform harness,
//! legacy single-instance lock, CLI flag parsing, moderation, AutoMod, STT voice subtitles,
//! Streamer.bot compatibility, plugin host callbacks, and WebSocket/overlay providers.
//!
//! Ported from Go `internal/app` (15 source files, 99 `Test*`), `internal/app/apptest` (1 file),
//! and non-GUI CLI flag parsing / lock helpers from `cmd/towncrier/main.go` (5 `Test*`).
//!
//! # Go `Test*` Parity Checklist (103 tests total: 98 `internal/app` + 5 `cmd/towncrier`; excludes `TestMain`)
//!
//! ## `cmd/towncrier/main_test.go` (5)
//! - [x] `TestParseLogCWDFlagEarly` -> `tests_cli::parse_log_cwd_flag_early`
//! - [x] `TestParseCLIFlagsConfigDir` -> `tests_cli::parse_cli_flags_config_dir`
//! - [x] `TestParseCLIFlagsMinimized` -> `tests_cli::parse_cli_flags_minimized`
//! - [x] `TestResolveInstanceLockDir` -> `tests_cli::resolve_instance_lock_dir_test`
//! - [x] `TestLegacyInstanceMutexName` -> `tests_cli::legacy_instance_mutex_name_test`
//!
//! ## `audio_outputs_test.go` (4)
//! - [x] `TestSessionExtraAudioOutputsLifecycleFailClosedAndTTS` -> `tests_audio_outputs::extra_audio_outputs_lifecycle_fail_closed_and_tts`
//! - [x] `TestSessionSpatialAudioSweepPlaysLeftCenterRight` -> `tests_audio_outputs::spatial_audio_sweep_plays_left_center_right`
//! - [x] `TestSessionSpatialAudioSweepRespectsPanicDuringSynthesis` -> `tests_audio_outputs::spatial_audio_sweep_respects_panic_during_synthesis`
//! - [x] `TestSessionSpatialAudioSweepPausedCancelledAndQueueResumeResetsNamedOutputs` -> `tests_audio_outputs::spatial_audio_sweep_paused_cancelled_and_queue_resume_resets_named_outputs`
//!
//! ## `bot_integration_test.go` (5)
//! - [x] `TestSessionBotRawEventBusConsumeAndVoiceTrigger` -> `tests_bot_integration::bot_raw_event_bus_consume_and_voice_trigger`
//! - [x] `TestSessionDeclaredSessionVarsResetOnStreamStart` -> `tests_bot_integration::declared_session_vars_reset_on_stream_start`
//! - [x] `TestSessionTriggerConsumeTTSLikeGuardAndRedemptionStatusBridge` -> `tests_bot_integration::trigger_consume_tts_like_guard_and_redemption_status_bridge`
//! - [x] `TestSessionPluginChatRDPlatformActions` -> `tests_bot_integration::plugin_chat_rd_platform_actions`
//! - [x] `TestSessionPluginCommunityParityRPCs` -> `tests_bot_integration::plugin_community_parity_rpcs`
//!
//! ## `moderation_test.go` (2)
//! - [x] `TestResolveHeldMessageNotFoundRemovesStaleAndUpdatesLog` -> `tests_moderation::resolve_held_message_not_found_removes_stale_and_updates_log`
//! - [x] `TestResolveHeldMessageLate404DoesNotOverwriteApprovedOutcome` -> `tests_moderation::resolve_held_message_late_404_does_not_overwrite_approved_outcome`
//!
//! ## `overlay_race_test.go` (1)
//! - [x] `TestSessionOverlayLikesConfigAndCloseRace` -> `tests_overlay::overlay_likes_config_and_close_race`
//!
//! ## `overlay_visibility_test.go` (1)
//! - [x] `TestSessionOverlayObjectVisibilityAndBotIntegration` -> `tests_overlay::overlay_object_visibility_and_bot_integration`
//!
//! ## `remote_session_test.go` (4)
//! - [x] `TestBuildEnsureRemoteModelsRequestAndTranslationChain` -> `tests_remote_session::build_ensure_remote_models_request_and_translation_chain`
//! - [x] `TestSessionRemoteSTTOnlyRequiresLocalVad` -> `tests_remote_session::remote_stt_only_requires_local_vad`
//! - [x] `TestSessionConfigSnapshotImmutability` -> `tests_remote_session::config_snapshot_immutability`
//! - [x] `TestSessionRemoteConnectRefreshesFailoverEngineDesiredModels` -> `tests_remote_session::remote_connect_refreshes_failover_engine_desired_models`
//!
//! ## `session_idle_test.go` (4)
//! - [x] `TestSessionTTSOutputModeCycle` -> `tests_session_idle::tts_output_mode_cycle`
//! - [x] `TestSessionAutoIdleTransitionsAndFlush` -> `tests_session_idle::auto_idle_transitions_and_flush`
//! - [x] `TestSessionAlertSoundAndCooldown` -> `tests_session_idle::alert_sound_and_cooldown`
//! - [x] `TestSessionIgnoredMentionAndAlertSound` -> `tests_session_idle::ignored_mention_and_alert_sound`
//!
//! ## `session_llm_test.go` (3)
//! - [x] `TestResolveOllamaNativeChatURL` -> `tests_session_llm::resolve_ollama_native_chat_url_cases`
//! - [x] `TestHandlePluginLLMChatRequiresEnabledOllamaFallback` -> `tests_session_llm::handle_plugin_llm_chat_requires_enabled_ollama_fallback`
//! - [x] `TestHandlePluginLLMChatOllamaAuthRedirectAndSemaphoreTimeout` -> `tests_session_llm::handle_plugin_llm_chat_ollama_auth_redirect_and_semaphore_timeout`
//!
//! ## `session_platform_actions_test.go` (1)
//! - [x] `TestListExternalActionsFiltersExposeToDeckAndPreservesRun` -> `tests_session_platform_actions::list_external_actions_filters_expose_to_deck_and_preserves_run`
//!
//! ## `session_plugins_test.go` (7)
//! - [x] `TestSessionPluginManagerIsolationAndLifecycle` -> `tests_session_plugins::plugin_manager_isolation_and_lifecycle`
//! - [x] `TestSessionPluginOverlayStylePersistence` -> `tests_session_plugins::plugin_overlay_style_persistence`
//! - [x] `TestHandlePluginQueryEventLogs_ShowSTTAndOverlayWidgetClamp` -> `tests_session_plugins::handle_plugin_query_event_logs_show_stt_and_overlay_widget_clamp`
//! - [x] `TestSessionShouldIgnoreForBotsOrViewers` -> `tests_session_plugins::should_ignore_for_bots_or_viewers`
//! - [x] `TestSessionDispatchEventFiltersBotsForWasmGreeter` -> `tests_session_plugins::dispatch_event_filters_bots_for_wasm_greeter`
//! - [x] `TestSessionMicActivityPluginDispatch` -> `tests_session_plugins::mic_activity_plugin_dispatch`
//! - [x] `TestSessionStreamOnlinePluginDispatchWithoutEventLogger` -> `tests_session_plugins::stream_online_plugin_dispatch_without_event_logger`
//!
//! ## `session_test.go` (41)
//! - [x] `TestSessionLifecycle` -> `tests_session::session_lifecycle`
//! - [x] `TestSessionReloadConfig` -> `tests_session::session_reload_config`
//! - [x] `TestSessionUpdateConfig` -> `tests_session::session_update_config`
//! - [x] `TestSessionConcurrency` -> `tests_session::session_concurrency`
//! - [x] `TestSessionDispatchEvent` -> `tests_session::session_dispatch_event`
//! - [x] `TestSessionTwitchConnector` -> `tests_session::session_twitch_connector`
//! - [x] `TestSessionDispatchEventEmotes` -> `tests_session::session_dispatch_event_emotes`
//! - [x] `TestSessionTwitchEmotePrefixStrippingAndEventLogPreservation` -> `tests_session::twitch_emote_prefix_stripping_and_event_log_preservation`
//! - [x] `TestSessionEventLogOutcomes` -> `tests_session::session_event_log_outcomes`
//! - [x] `TestSessionStreamEventsAndRedemptionFilter` -> `tests_session::session_stream_events_and_redemption_filter`
//! - [x] `TestUnifiedStreamSessionLifecycleAcrossPlatforms` -> `tests_session::unified_stream_session_lifecycle_across_platforms`
//! - [x] `TestSessionResumeWindowAndCrashCleanup` -> `tests_session::session_resume_window_and_crash_cleanup`
//! - [x] `TestSessionDetectLiveStatus` -> `tests_session::session_detect_live_status`
//! - [x] `TestSession_InlineGiftAndStickerLogFormatting` -> `tests_session::inline_gift_and_sticker_log_formatting`
//! - [x] `TestSessionFollowerRoleGatingTwitchAndKick` -> `tests_session::follower_role_gating_twitch_and_kick`
//! - [x] `TestSessionWatchStreakAndExtendedEventFormatting` -> `tests_session::watch_streak_and_extended_event_formatting`
//! - [x] `TestSessionDispatchEventTTSDisabled` -> `tests_session::dispatch_event_tts_disabled`
//! - [x] `TestSessionStopAndCloseDeadlockRegression` -> `tests_session::stop_and_close_deadlock_regression`
//! - [x] `TestSessionConcurrentLifecycleAndDispatch` -> `tests_session::concurrent_lifecycle_and_dispatch`
//! - [x] `TestSingleInstanceLock` -> `tests_session::single_instance_lock`
//! - [x] `TestSessionDispatchEventTranslation` -> `tests_session::dispatch_event_translation`
//! - [x] `TestSessionCoalesceConsecutiveViewerMessages` -> `tests_session::coalesce_consecutive_viewer_messages`
//! - [x] `TestSessionMicGateDuckAndPauseCoordination` -> `tests_session::mic_gate_duck_and_pause_coordination`
//! - [x] `TestSessionCopypastaAndASCIIArtSuppression` -> `tests_session::copypasta_and_ascii_art_suppression`
//! - [x] `TestSessionSaveWindowGeometry` -> `tests_session::save_window_geometry`
//! - [x] `TestSessionSaveTrayConfig` -> `tests_session::save_tray_config`
//! - [x] `TestSessionSaveTrayConfigRetryAfterSaveError` -> `tests_session::save_tray_config_retry_after_save_error`
//! - [x] `TestSessionOverlayChatReloadOnGoLive` -> `tests_session::overlay_chat_reload_on_go_live`
//! - [x] `TestSessionDispatchEventIgnoreTranslationPhrases` -> `tests_session::dispatch_event_ignore_translation_phrases`
//! - [x] `TestDispatchEventIgnoreBroadcaster` -> `tests_session::dispatch_event_ignore_broadcaster`
//! - [x] `TestQueryOverlayChatFontScaleDecoupledFromLiveLog` -> `tests_session::query_overlay_chat_font_scale_decoupled_from_live_log`
//! - [x] `TestSessionTwitchLiveTransitionResetsSessionVars` -> `tests_session::twitch_live_transition_resets_session_vars`
//! - [x] `TestSessionPersistsSessionVarsAcrossRelaunchWithinResumeWindow` -> `tests_session::persists_session_vars_across_relaunch_within_resume_window`
//! - [x] `TestSessionResetsExpiredSessionVarsOnRelaunchOutsideResumeWindow` -> `tests_session::resets_expired_session_vars_on_relaunch_outside_resume_window`
//! - [x] `TestSessionPersistsAndExpiresSessionVarsWithoutEventLog` -> `tests_session::persists_and_expires_session_vars_without_event_log`
//! - [x] `TestSessionQuietLiveHeartbeatRefreshesStreamLastLive` -> `tests_session::quiet_live_heartbeat_refreshes_stream_last_live`
//! - [x] `TestSessionNoLoggerChannelSwitchResetsAndLiveAttachPreserves` -> `tests_session::no_logger_channel_switch_resets_and_live_attach_preserves`
//! - [x] `TestSessionChannelSwitchDoesNotExtendExpiredEventLogViaStreamLastLive` -> `tests_session::channel_switch_does_not_extend_expired_event_log_via_stream_last_live`
//! - [x] `TestSessionMatchesPlatformChannelPreUpgradeFallback` -> `tests_session::matches_platform_channel_pre_upgrade_fallback`
//! - [x] `TestSessionLiveAttachReopenPreservesModifiedSessionVars` -> `tests_session::live_attach_reopen_preserves_modified_session_vars`
//! - [x] `TestSessionMidRunLoggingEnablePreservesModifiedSessionVarsAndCaseIDs` -> `tests_session::mid_run_logging_enable_preserves_modified_session_vars_and_case_ids`
//!
//! ## `singleinstance_test.go` (2)
//! - [x] `TestIsTownCrierExePath` -> `tests_cli::is_town_crier_exe_path_test`
//! - [x] `TestTownCrierWindowPriority` -> `tests_cli::town_crier_window_priority_test`
//!
//! ## `tikfinity_outbound_test.go` (1)
//! - [x] `TestSessionSendPlatformChatTikTokViaTikFinity` -> `tests_misc::send_platform_chat_tiktok_via_tikfinity`
//!
//! ## `tiktok_likes_test.go` (2)
//! - [x] `TestTikTokLikeTrackerCoalescingMaxHoldAndReset` -> `tests_misc::tiktok_like_tracker_coalescing_max_hold_and_reset`
//! - [x] `TestSessionTikTokLikesOverlayOnlyAndFiltering` -> `tests_misc::tiktok_likes_overlay_only_and_filtering`
//!
//! ## `voice_subtitles_test.go` (17)
//! - [x] `TestSessionVoiceSubtitlesPipelineAndPanicClear` -> `tests_voice_subtitles::voice_subtitles_pipeline_and_panic_clear`
//! - [x] `TestSessionVoiceTranscriptFeedRecordsWithSubtitlesDisabled` -> `tests_voice_subtitles::voice_transcript_feed_records_with_subtitles_disabled`
//! - [x] `TestSessionPlayWakeWordChimeOnActivation` -> `tests_voice_subtitles::play_wake_word_chime_on_activation`
//! - [x] `TestSessionLivePartialsAndSingleLanguageBypass` -> `tests_voice_subtitles::live_partials_and_single_language_bypass`
//! - [x] `TestSessionOBSMuteSyncAndBotVoiceSubtitlesControl` -> `tests_voice_subtitles::obs_mute_sync_and_bot_voice_subtitles_control`
//! - [x] `TestSaveSubtitlesOverlayStyleSyncsPartialModeAndSnapshot` -> `tests_voice_subtitles::save_subtitles_overlay_style_syncs_partial_mode_and_snapshot`
//! - [x] `TestPartialStabilizerProgressiveAgreement` -> `tests_voice_subtitles::partial_stabilizer_progressive_agreement`
//! - [x] `TestOrphanedPartialPromotedWhenFinalFiltered` -> `tests_voice_subtitles::orphaned_partial_promoted_when_final_filtered`
//! - [x] `TestSessionCloseUnblocksInFlightSTTTranscribe` -> `tests_voice_subtitles::close_unblocks_in_flight_stt_transcribe`
//! - [x] `TestSTTEventLoggingAndOverlayFiltering` -> `tests_voice_subtitles::stt_event_logging_and_overlay_filtering`
//! - [x] `TestSessionSTTEventLogSkipsMutedAndWakeWordEvents` -> `tests_voice_subtitles::stt_event_log_skips_muted_and_wake_word_events`
//! - [x] `TestSessionSTTDispatchesVoiceTranscriptToSubscribedPlugin` -> `tests_voice_subtitles::stt_dispatches_voice_transcript_to_subscribed_plugin`
//! - [x] `TestSessionSTTLoggingGatedByLiveStreamAndRedactsDebugLogs` -> `tests_voice_subtitles::stt_logging_gated_by_live_stream_and_redacts_debug_logs`
//! - [x] `TestSTTLogCoalescerMergeRefineAndBoundaries` -> `tests_voice_subtitles::stt_log_coalescer_merge_refine_and_boundaries`
//! - [x] `TestSTTLogCoalescerReviewHardening` -> `tests_voice_subtitles::stt_log_coalescer_review_hardening`
//! - [x] `TestSessionSTTPromptAssemblyAliasesEchoGuardAndSilenceReset` -> `tests_voice_subtitles::stt_prompt_assembly_aliases_echo_guard_and_silence_reset`
//! - [x] `TestSessionCamelCaseVocabularyAutoNormalizationAndChatterIsolation` -> `tests_voice_subtitles::camel_case_vocabulary_auto_normalization_and_chatter_isolation`
//!
//! ## `ws_lan_test.go` (3)
//! - [x] `TestSyncWSServerWildcardDoesNotRestartOnConfigUpdate` -> `tests_ws_lan::sync_ws_server_wildcard_does_not_restart_on_config_update`
//! - [x] `TestSessionOverlayURLAndLocalOverlayURL` -> `tests_ws_lan::overlay_url_and_local_overlay_url`
//! - [x] `TestSessionWebSocketAuthTokenKeyringAndMigration` -> `tests_ws_lan::websocket_auth_token_keyring_and_migration`

#![forbid(unsafe_code)]

pub mod apptest;
pub mod audio_outputs;
pub mod cli;
pub mod idle;
pub mod moderation;
pub mod session;
pub mod session_llm;
pub mod session_platform_actions;
pub mod session_plugins;
pub mod session_remote;
pub mod session_ws;
pub mod singleinstance;
pub mod streamerbot_compat;
pub mod stt_log_coalescer;
pub mod tiktok_likes;
pub mod voice_subtitles;

pub use audio_outputs::{ERR_SPATIAL_SWEEP_INTERRUPTED, ERR_SPATIAL_SWEEP_PAUSED};
pub use cli::{
    legacy_instance_mutex_name, parse_cli_flags, parse_cli_flags_with_env,
    resolve_instance_lock_dir, CliFlags,
};
pub use idle::system_idle_duration;
pub use session::{
    EventDispatchedFn, ExtraPlayerFactoryFn, HeldListenerFn, IdleProviderFn, KickStatusFn,
    MicLevelFn, MicMuteStateFn, NotificationHandlerFn, OBSStatusFn, OverlayLayoutChangedFn,
    PromptInputHandlerFn, RemoteStatusFn, SBBridgeStatusFn, STTEngineFactoryFn, STTNowFn,
    STTSegmenterFactoryFn, STTStatusFn, Session, SessionError, SessionOption, SubtitlesPauseFn,
    TTSModeStateFn, TikTokStatusFn, TwitchStatusFn, VoiceSubtitleFn, VoiceTranscriptFn,
    VolumeChangedFn, YouTubeStatusFn,
};
pub use session_llm::resolve_ollama_native_chat_url;
pub use session_platform_actions::PlatformPermissionNotice;
pub use session_remote::resolve_remote_tts_models_for_client;
pub use singleinstance::{
    acquire_instance_lock, focus_existing_instance, is_town_crier_exe_path,
    town_crier_window_priority, InstanceLockError, InstanceLockGuard, DEFAULT_INSTANCE_MUTEX_NAME,
};
pub use streamerbot_compat::{STREAMERBOT_CSHARP_CAPABILITY, STREAMERBOT_CSHARP_DEFAULT_UUID};
pub use tiktok_likes::{
    format_tiktok_like_text, TikTokLikeTracker, DEFAULT_TIKTOK_LIKE_DEBOUNCE,
    DEFAULT_TIKTOK_LIKE_MAX_HOLD,
};
pub use voice_subtitles::PartialStabilizer;

#[cfg(test)]
mod test_helpers;
#[cfg(test)]
mod tests_audio_outputs;
#[cfg(test)]
mod tests_bot_integration;
#[cfg(test)]
mod tests_cli;
#[cfg(test)]
mod tests_misc;
#[cfg(test)]
mod tests_moderation;
#[cfg(test)]
mod tests_overlay;
#[cfg(test)]
mod tests_remote_session;
#[cfg(test)]
mod tests_session;
#[cfg(test)]
mod tests_session_idle;
#[cfg(test)]
mod tests_session_llm;
#[cfg(test)]
mod tests_session_platform_actions;
#[cfg(test)]
mod tests_session_plugins;
#[cfg(test)]
mod tests_voice_subtitles;
#[cfg(test)]
mod tests_ws_lan;
