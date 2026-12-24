//! TownCrier remote processing worker library and runtime.
//!
//! Ported from Go `internal/worker` and `cmd/towncrier-worker`.
//!
//! # Go `Test*` Parity Checklist (24 tests)
//!
//! ## `internal/worker/cuda_runtime_test.go` (1)
//! - [x] `TestInstallCUDARuntimeVerifiedAndFailClosed` -> `tests_worker::install_cuda_runtime_verified_and_fail_closed`
//!
//! ## `internal/worker/worker_test.go` (21)
//! - [x] `TestWorkerTranslateEnsureModelWaitsForOllamaAndWarmsVRAM` -> `tests_worker::worker_translate_ensure_model_waits_for_ollama_and_warms_vram`
//! - [x] `TestConfigLoadSaveRoundTrip` -> `tests_worker::config_load_save_round_trip`
//! - [x] `TestRunnerStartStopAndSnapshot` -> `tests_worker::runner_start_stop_and_snapshot`
//! - [x] `TestRunnerPortInUseReturnsError` -> `tests_worker::runner_port_in_use_returns_error`
//! - [x] `TestLogRingBoundsAndConcurrency` -> `tests_worker::log_ring_bounds_and_concurrency`
//! - [x] `TestCheckOllamaReachableAndUnreachable` -> `tests_worker::check_ollama_reachable_and_unreachable`
//! - [x] `TestBoundAddressClassificationAndSort` -> `tests_worker::bound_address_classification_and_sort`
//! - [x] `TestSTTBackendInspectModelsOnDiskReportsReadyNotLoading` -> `tests_worker::stt_backend_inspect_models_on_disk_reports_ready_not_loading`
//! - [x] `TestTranslateBackendForwardsPromptConfig` -> `tests_worker::translate_backend_forwards_prompt_config`
//! - [x] `TestRunnerStartFailsCleanlyOnMissingTranslatePromptFile` -> `tests_worker::runner_start_fails_cleanly_on_missing_translate_prompt_file`
//! - [x] `TestTranslateBackendChatAndThinkFallback` -> `tests_worker::translate_backend_chat_and_think_fallback`
//! - [x] `TestConfigEffectiveTTSUseGPUAndSTTModelEnv` -> `tests_worker::config_effective_tts_use_gpu_and_stt_model_env`
//! - [x] `TestConfigMultiOllamaPoolAndRoundTrip` -> `tests_worker::config_multi_ollama_pool_and_round_trip`
//! - [x] `TestTranslateBackendPoolModelAffinityAndLoadBalance` -> `tests_worker::translate_backend_pool_model_affinity_and_load_balance`
//! - [x] `TestCheckOllamaPoolAndRunnerDedicatedLLM` -> `tests_worker::check_ollama_pool_and_runner_dedicated_llm`
//! - [x] `TestTranslateBackendCheckUpdatesReturnsConfiguredModelOnly` -> `tests_worker::translate_backend_check_updates_returns_configured_model_only`
//! - [x] `TestCompositeTTSBackendRoutingAndPeerOnlyRunner` -> `tests_worker::composite_tts_backend_routing_and_peer_only_runner`
//! - [x] `TestSTTBackendTranscribeWithPromptForwardsSidecarPrompt` -> `tests_worker::stt_backend_transcribe_with_prompt_forwards_sidecar_prompt`
//! - [x] `TestCompositeTTSBackendInspectModelsPrefersReadyPeer` -> `tests_worker::composite_tts_backend_inspect_models_prefers_ready_peer`
//! - [x] `TestLoadConfigLegacyOllamaURLOverridesEnvURLs` -> `tests_worker::load_config_legacy_ollama_url_overrides_env_urls`
//! - [x] `TestTranslateBackendPullModelOnRequiresSuccess` -> `tests_worker::translate_backend_pull_model_on_requires_success`
//!
//! ## `cmd/towncrier-worker/main_test.go` (2)
//! - [x] `TestParseWorkerFlagsConfigAndOverrides` -> `main::tests::parse_worker_flags_config_and_overrides`
//! - [x] `TestParseWorkerFlagsMultipleOllamaURLs` -> `main::tests::parse_worker_flags_multiple_ollama_urls`

#![forbid(unsafe_code)]

pub mod autostart;
pub mod backends;
pub mod config;
pub mod cuda_runtime;
pub mod logring;
pub mod runner;
pub mod tts_peer;

pub use autostart::*;
pub use backends::*;
pub use config::*;
pub use cuda_runtime::*;
pub use logring::*;
pub use runner::*;
pub use tts_peer::*;

#[cfg(test)]
mod tests_worker;
