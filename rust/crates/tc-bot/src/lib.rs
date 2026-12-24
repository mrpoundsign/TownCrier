//! TownCrier bot automation engine (triggers, execution queues, sub-actions,
//! persistent SQLite state, variable interpolation, Whisper voice commands,
//! OBS v5 control, Deck visuals, and SSRF-guarded HTTP/webhook actions).
//!
//! Ported from Go package `internal/bot`.
//!
//! # Go `Test*` Parity Checklist (81 tests across 16 `*_test.go` files)
//!
//! ## `csharp_subaction_test.go` (2)
//! - [x] `TestCSharpPluginActionMetadataUnsetAndBreak` -> `tests_csharp::csharp_plugin_action_metadata_unset_and_break`
//! - [x] `TestFollowAgeBroadcasterInfoLookupAndCSharpUserArgs` -> `tests_csharp::follow_age_broadcaster_info_lookup_and_csharp_user_args`
//!
//! ## `deck_visual_test.go` (3)
//! - [x] `TestDefaultBotActionVisualAndSVGRenderer` -> `tests_deck_visual::default_bot_action_visual_and_svg_renderer`
//! - [x] `TestDeckVisualSubActionAndOBSMutedCondition` -> `tests_deck_visual::deck_visual_sub_action_and_obs_muted_condition`
//! - [x] `TestOBSStreamingAndRecordingTemplateTokens` -> `tests_deck_visual::obs_streaming_and_recording_template_tokens`
//!
//! ## `engine_test.go` (22)
//! - [x] `TestEngineCommandsQueuesFlowAndSubActions` -> `tests_engine::engine_commands_queues_flow_and_sub_actions`
//! - [x] `TestTimerMinChatLinesAndLiveOnly` -> `tests_engine::timer_min_chat_lines_and_live_only`
//! - [x] `TestEngineExpandedOBSSubActions` -> `tests_engine::engine_expanded_obs_sub_actions`
//! - [x] `TestEngineOBSSceneConditionBranching` -> `tests_engine::engine_obs_scene_condition_branching`
//! - [x] `TestEngineDeclaredGlobalSessionAndPerActionVariables` -> `tests_engine::engine_declared_global_session_and_per_action_variables`
//! - [x] `TestPlatformTriggersRangesFiltersCooldownsAndRedemptionStatus` -> `tests_engine::platform_triggers_ranges_filters_cooldowns_and_redemption_status`
//! - [x] `TestOBSEventTriggersMuteFilteringAndVoiceSubtitlesSubAction` -> `tests_engine::obs_event_triggers_mute_filtering_and_voice_subtitles_sub_action`
//! - [x] `TestEvalConditionCaseSensitivityAndNeqConsistency` -> `tests_engine::eval_condition_case_sensitivity_and_neq_consistency`
//! - [x] `TestSetVarArgumentScopeAndRegexTransforms` -> `tests_engine::set_var_argument_scope_and_regex_transforms`
//! - [x] `TestPlatformActionValidationAndStopOnError` -> `tests_engine::platform_action_validation_and_stop_on_error`
//! - [x] `TestListVariablesFirstTimeChatterAutoShoutoutWorkflow` -> `tests_engine::list_variables_first_time_chatter_auto_shoutout_workflow`
//! - [x] `TestForEachSubActionLoopContinueStopDelayAndCap` -> `tests_engine::for_each_sub_action_loop_continue_stop_delay_and_cap`
//! - [x] `TestBotLookupUserBranching` -> `tests_engine::bot_lookup_user_branching`
//! - [x] `TestEngineRunActionAsyncDoesNotBlockAndBypassesBlockingQueue` -> `tests_engine::engine_run_action_async_does_not_block_and_bypasses_blocking_queue`
//! - [x] `TestEngineOBSSubActionLogsWhenDisconnected` -> `tests_engine::engine_obs_sub_action_logs_when_disconnected`
//! - [x] `TestRaidEventTargetUserAndLazyChannelInfo` -> `tests_engine::raid_event_target_user_and_lazy_channel_info`
//! - [x] `TestEngineTestActionByID_TraceAndStatuses` -> `tests_engine::engine_test_action_by_id_trace_and_statuses`
//! - [x] `TestBuildEventArgsAndMetadataInjection` -> `tests_engine::build_event_args_and_metadata_injection`
//! - [x] `TestEngineQueuePauseResumeAndCommandCooldownControls` -> `tests_engine::engine_queue_pause_resume_and_command_cooldown_controls`
//! - [x] `TestBotAudioOutputRoutingForPlaySoundAndSpeakTTS` -> `tests_engine::bot_audio_output_routing_for_play_sound_and_speak_tts`
//! - [x] `TestBotRepeatSubAction` -> `tests_engine::bot_repeat_sub_action`
//! - [x] `TestEngineSessionVarLifecycleAndReconciliation` -> `tests_engine::engine_session_var_lifecycle_and_reconciliation`
//!
//! ## `loop_blocks_test.go` (5)
//! - [x] `TestInlineRepeatAndForEachWithNestedVarRestore` -> `tests_parity::inline_repeat_and_for_each_with_nested_var_restore`
//! - [x] `TestLoopBreakAndContinueModes` -> `tests_parity::loop_break_and_continue_modes`
//! - [x] `TestLegacyTargetActionRepeatAndOutOfLoopWarnings` -> `tests_parity::legacy_target_action_repeat_and_out_of_loop_warnings`
//! - [x] `TestWhileConditionUsesInitializedCountersAndAmbiguousLegacyTargetWins` -> `tests_parity::while_condition_uses_initialized_counters_and_ambiguous_legacy_target_wins`
//! - [x] `TestForEachRejectsReservedLoopCounterItemVar` -> `tests_parity::for_each_rejects_reserved_loop_counter_item_var`
//!
//! ## `math_test.go` (4)
//! - [x] `TestEvalMathExpressions` -> `tests_math::eval_math_expressions`
//! - [x] `TestInterpolateWithMathAndTokens` -> `tests_math::interpolate_with_math_and_tokens`
//! - [x] `TestEvalConditionRegex` -> `tests_math::eval_condition_regex`
//! - [x] `TestStreamerBotRemoteActionSubAction` -> `tests_math::streamerbot_remote_action_sub_action`
//!
//! ## `overlay_visibility_test.go` (1)
//! - [x] `TestOverlayVisibilitySubActionAndTemplate` -> `tests_parity::overlay_visibility_sub_action_and_template`
//!
//! ## `phase4_subactions_test.go` (1)
//! - [x] `TestPhase4FileIOBotControlRandomGroupCommentAndCSharpSaveVar` -> `tests_parity::phase4_file_io_bot_control_random_group_comment_and_csharp_save_var`
//!
//! ## `platform_actions_test.go` (1)
//! - [x] `TestExecuteMultiPlatformActionsAndVariables` -> `tests_parity::execute_multi_platform_actions_and_variables`
//!
//! ## `race_test.go` (1)
//! - [x] `TestEngineConcurrentActionsVarsSyncAndCloseRace` -> `tests_parity::engine_concurrent_actions_vars_sync_and_close_race`
//!
//! ## `security_test.go` (3)
//! - [x] `TestFileIOSecurityBoundaries` -> `tests_security::file_io_security_boundaries`
//! - [x] `TestRunProgramSecurityHardening` -> `tests_security::run_program_security_hardening`
//! - [x] `TestHTTPRequestAuthorityProtection` -> `tests_security::http_request_authority_protection`
//!
//! ## `send_chat_test.go` (4)
//! - [x] `TestEngineSendChatTimerConnectedFallbackVsCommandOrigin` -> `tests_send_chat::engine_send_chat_timer_connected_fallback_vs_command_origin`
//! - [x] `TestEngineSendChatMultiSelectAndPlatformSpecificOptions` -> `tests_send_chat::engine_send_chat_multi_select_and_platform_specific_options`
//! - [x] `TestEngineSendChatNoConnectedPlatformsLogsSkip` -> `tests_send_chat::engine_send_chat_no_connected_platforms_logs_skip`
//! - [x] `TestEnginePlatformActionAnnouncement` -> `tests_send_chat::engine_platform_action_announcement`
//!
//! ## `store_test.go` (9)
//! - [x] `TestStoreGlobalEphemeralUserAndGroups` -> `tests_store::store_global_ephemeral_user_and_groups`
//! - [x] `TestStoreConcurrentIncrement` -> `tests_store::store_concurrent_increment`
//! - [x] `TestStoreListMutationsAndConcurrency` -> `tests_store::store_list_mutations_and_concurrency`
//! - [x] `TestStoreOnChangeCallback` -> `tests_store::store_on_change_callback`
//! - [x] `TestStoreGroupLifecycleAndBulkUserVars` -> `tests_store::store_group_lifecycle_and_bulk_user_vars`
//! - [x] `TestStoreGlobalVarChangeCallback` -> `tests_store::store_global_var_change_callback`
//! - [x] `TestStoreQuotesCountersAndBatchUserVarIncrements` -> `tests_store::store_quotes_counters_and_batch_user_var_increments`
//! - [x] `TestStoreSessionVarsPersistAcrossReopen` -> `tests_store::store_session_vars_persist_across_reopen`
//! - [x] `TestStoreStreamIdentityYouTubeCanonicalization` -> `tests_store::store_stream_identity_youtube_canonicalization`
//!
//! ## `streamerbot_parity_test.go` (9)
//! - [x] `TestWhileLoopAndIterationCap` -> `tests_parity::while_loop_and_iteration_cap`
//! - [x] `TestDelayExprDefaultValueFileFolderExistsRegexCapturesAndNotification` -> `tests_parity::delay_expr_default_value_file_folder_exists_regex_captures_and_notification`
//! - [x] `TestTriggersFirstWordsOutgoingRaidTimerAndEventArgs` -> `tests_parity::triggers_first_words_outgoing_raid_timer_and_event_args`
//! - [x] `TestOBSToggleStreamModes` -> `tests_parity::obs_toggle_stream_modes`
//! - [x] `TestSensitiveVariableTraceMaskingAndLiveInterpolation` -> `tests_parity::sensitive_variable_trace_masking_and_live_interpolation`
//! - [x] `TestNestedRunActionPreservesCallerActionNameAndRelativeBotDataDir` -> `tests_parity::nested_run_action_preserves_caller_action_name_and_relative_bot_data_dir`
//! - [x] `TestPhaiTingParityFixes` -> `tests_parity::phai_ting_parity_fixes`
//! - [x] `TestJSONAwareInterpolationEscapesQuotesBackslashesAndNewlines` -> `tests_parity::json_aware_interpolation_escapes_quotes_backslashes_and_newlines`
//! - [x] `TestCommunityAuditRuntimeSubActionsAndTriggers` -> `tests_parity::community_audit_runtime_sub_actions_and_triggers`
//!
//! ## `template_test.go` (6)
//! - [x] `TestInterpolateSinglePassAndLookups` -> `tests_template::interpolate_single_pass_and_lookups`
//! - [x] `TestInterpolateOBSTokensSinglePass` -> `tests_template::interpolate_obs_tokens_single_pass`
//! - [x] `TestInterpolateSessionAndActionTokens` -> `tests_template::interpolate_session_and_action_tokens`
//! - [x] `TestInterpolateListAccessors` -> `tests_template::interpolate_list_accessors`
//! - [x] `TestInterpolateChannelInfoTokens` -> `tests_template::interpolate_channel_info_tokens`
//! - [x] `TestInterpolateTildeGlobalsDateTimeAndCurrentScene` -> `tests_template::interpolate_tilde_globals_date_time_and_current_scene`
//!
//! ## `timer_test.go` (5)
//! - [x] `TestEngineTimerMinGapRoundRobinAndImmediateUserCommands` -> `tests_timer::engine_timer_min_gap_round_robin_and_immediate_user_commands`
//! - [x] `TestEngineTimerInitialDelayAndLiveOnlyAnchor` -> `tests_timer::engine_timer_initial_delay_and_live_only_anchor`
//! - [x] `TestEngineTimerResetOnManualRun` -> `tests_timer::engine_timer_reset_on_manual_run`
//! - [x] `TestEngineTimerIgnoreMinGap` -> `tests_timer::engine_timer_ignore_min_gap`
//! - [x] `TestNormalizeBotAutomationConfigTimerBounds` -> `tests_timer::normalize_bot_automation_config_timer_bounds`
//!
//! ## `voice_match_test.go` (5)
//! - [x] `TestVoiceCommandPunctuationAndPhoneticMatching` -> `tests_voice_match::voice_command_punctuation_and_phonetic_matching`
//! - [x] `TestVoiceCommandWakeWordSameUtteranceWindowAndIgnoreFlag` -> `tests_voice_match::voice_command_wake_word_same_utterance_window_and_ignore_flag`
//! - [x] `TestVoiceCommandResponseVoicePrecedence` -> `tests_voice_match::voice_command_response_voice_precedence`
//! - [x] `TestVoiceCommandPhraseChoiceGroupExpansion` -> `tests_voice_match::voice_command_phrase_choice_group_expansion`
//! - [x] `TestWakeWordChoiceGroupExpansion` -> `tests_voice_match::wake_word_choice_group_expansion`

#![forbid(unsafe_code)]

pub mod csharp_subaction;
pub mod deck_visual;
pub mod engine;
pub mod error;
pub mod math;
pub mod queues;
pub mod store;
pub mod subactions;
pub mod template;
pub mod trace;
pub mod triggers;
pub mod voice_match;

pub use deck_visual::{
    default_bot_action_visual, normalize_deck_icon, render_bot_deck_tile_svg, ActionVisual,
    DEFAULT_BOT_DECK_BG, DEFAULT_BOT_DECK_COLOR, DEFAULT_BOT_DECK_ICON,
};
pub use engine::{
    session_binding_mismatched, BotControlRequest, ChannelInfo, DeckActionEntry, Engine,
    HostBridge, PlatformActionRequest, PlatformActionResult, SpeakTtsRequest,
    SpeakTtsWithOptionsFn,
};
pub use error::BotError;
pub use queues::QueueStat;
pub use store::{
    merge_stream_identities, normalize_stream_identity, stream_identity_matches,
    stream_identity_matches_any, GlobalVarChange, GroupMember, QuoteEntry, RewardUserCounter,
    SessionMetaUpdate, Store, UserVarEntry, VarEntry,
};
pub use template::{interpolate, TemplateContext};
pub use trace::{ActionRunResult, StepStatus, StepTrace, VarChange, SENSITIVE_VALUE_MASK};
pub use voice_match::{normalize_voice_text, VoiceCommandMatch, VoiceTranscriptEvent};

#[cfg(test)]
mod tests_csharp;
#[cfg(test)]
mod tests_deck_visual;
#[cfg(test)]
mod tests_engine;
#[cfg(test)]
mod tests_math;
#[cfg(test)]
mod tests_obs_mock;
#[cfg(test)]
mod tests_parity;
#[cfg(test)]
mod tests_security;
#[cfg(test)]
mod tests_send_chat;
#[cfg(test)]
mod tests_store;
#[cfg(test)]
mod tests_template;
#[cfg(test)]
mod tests_timer;
#[cfg(test)]
mod tests_voice_match;
