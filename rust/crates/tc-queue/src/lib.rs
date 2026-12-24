//! Priority speech queue, D30 staleness TTL protection, fast catchup,
//! microphone VAD gating, moderation cancellation, emergency panic mute,
//! spatial audio streaming/non-streaming dispatch, translation chime prepending,
//! and opt-in Issue #21 frequency-gated audio cache.
//!
//! Ported from Go `pkg/queue`.
//!
//! # Go `Test*` Parity Checklist (`pkg/queue/queue_test.go`, 20 tests)
//!
//! - [x] `TestQueuePriority` -> `tests::queue_priority`
//! - [x] `TestQueueStalenessD30` -> `tests::queue_staleness_d30`
//! - [x] `TestQueueModerationCancel` -> `tests::queue_moderation_cancel`
//! - [x] `TestQueuePanicMute` -> `tests::queue_panic_mute`
//! - [x] `TestQueueFastCatchup` -> `tests::queue_fast_catchup`
//! - [x] `TestQueuePauseResume` -> `tests::queue_pause_resume`
//! - [x] `TestQueueMidSpeechPauseResume` -> `tests::queue_mid_speech_pause_resume`
//! - [x] `TestQueueStreamingClauses` -> `tests::queue_streaming_clauses`
//! - [x] `TestQueueFlushPendingForActivity` -> `tests::queue_flush_pending_for_activity`
//! - [x] `TestQueueMicGateHoldsDispatchWhileSpeaking` -> `tests::queue_mic_gate_holds_dispatch_while_speaking`
//! - [x] `TestQueueMicGatePausesMidSpeechAndResumesSentence` -> `tests::queue_mic_gate_pauses_mid_speech_and_resumes_sentence`
//! - [x] `TestQueuePopNextMicGateNoLostWakeupDeterministic` -> `tests::queue_pop_next_mic_gate_no_lost_wakeup_deterministic`
//! - [x] `TestQueueMicGateConcurrentStress` -> `tests::queue_mic_gate_concurrent_stress`
//! - [x] `TestQueueOutputRoutingFailClosedAndPanic` -> `tests::queue_output_routing_fail_closed_and_panic`
//! - [x] `TestQueueSpatialAudioStreamingAndNonStreaming` -> `tests::queue_spatial_audio_streaming_and_non_streaming`
//! - [x] `TestQueueSpatialAudioPanicPreventsTailPlayback` -> `tests::queue_spatial_audio_panic_prevents_tail_playback`
//! - [x] `TestQueuePanicDoesNotBlockOnSlowPlayer` -> `tests::queue_panic_does_not_block_on_slow_player`
//! - [x] `TestQueueSpatialStreamingRateChangeFlushesAndDownsamples` -> `tests::queue_spatial_streaming_rate_change_flushes_and_downsamples`
//! - [x] `TestQueueResumeInvokesOnPanicCleared` -> `tests::queue_resume_invokes_on_panic_cleared`
//! - [x] `TestQueueSubmitPlaybackCleanupCannotRelatchAfterResume` -> `tests::queue_submit_playback_cleanup_cannot_relatch_after_resume`
//!
//! # Additional Rust Tests (Issue #21 opt-in audio cache & extra edge cases)
//!
//! - `tests_cache::frequency_gating_skips_one_offs_and_promotes_at_threshold`
//! - `tests_cache::alert_template_promotes_immediately_and_survives_reopen`
//! - `tests_cache::clear_and_disk_eviction_enforce_budget`
//! - `tests_cache::concurrent_access_stress`
//! - `tests_cache::queue_integrates_opt_in_audio_cache`

#![forbid(unsafe_code)]

pub mod audio_cache;
pub mod error;
pub mod queue;

pub use audio_cache::{AudioCache, AudioCacheConfig, AudioCacheKey, AudioCacheStats, CachedAudio};
pub use error::{AudioCacheError, QueueError};
pub use queue::{
    ConfigFn, DepthCallback, EngineHandle, Item, MicGateCallback, MicGateFn, OutcomeCallback,
    PanicCallback, PlayerHandle, PlayerResolverFn, Queue, StateCallback, DEFAULT_CATCHUP_SPEED,
    DEFAULT_CATCHUP_THRESHOLD, DEFAULT_MAX_AGE_SECS,
};

#[cfg(test)]
mod tests;
#[cfg(test)]
mod tests_cache;
