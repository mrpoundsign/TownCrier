//! Dual-backend TownCrier plugin host (`wasmtime` WASI preview1 sandbox + authenticated
//! loopback TCP Native Subprocess host), SQLite KV storage, SSRF/allowlist HTTP & WebSocket
//! proxying, Ed25519-signed curated plugin catalog, settings/keyring routing, and lifecycle manager.
//!
//! Ported from Go package `internal/pluginhost`.
//!
//! # Go `Test*` Parity Checklist (46 tests)
//!
//! ## `curated_test.go` (7)
//! - [x] `TestCuratedCatalogSignature` -> `tests_curated::curated_catalog_signature`
//! - [x] `TestCuratedCatalogOptionalMetadataValidation` -> `tests_curated::curated_catalog_optional_metadata_validation`
//! - [x] `TestCuratedPackageIncludesLibrariesAndNames` -> `tests_curated::curated_package_includes_libraries_and_names`
//! - [x] `TestCuratedArchiveRejectsParentPath` -> `tests_curated::curated_archive_rejects_parent_path`
//! - [x] `TestCuratedManualMigration` -> `tests_curated::curated_manual_migration`
//! - [x] `TestCuratedWASMDigestVerification` -> `tests_curated::curated_wasm_digest_verification`
//! - [x] `TestCuratedWASMMigrationAndVerification` -> `tests_curated::curated_wasm_migration_and_verification`
//!
//! ## `e2e_test.go` (4)
//! - [x] `TestEndToEndWasmAndNativeReferencePlugins` -> `tests_e2e::end_to_end_wasm_and_native_reference_plugins`
//! - [x] `TestVersionMismatchHandshakeError` -> `tests_e2e::version_mismatch_handshake_error`
//! - [x] `TestEndToEndNativeUIAndOverlayAssetPlugin` -> `tests_e2e::end_to_end_native_ui_and_overlay_asset_plugin`
//! - [x] `TestReloadPlugin_RejectsUUIDCollision` -> `tests_e2e::reload_plugin_rejects_uuid_collision`
//!
//! ## `eventlog_rpc_test.go` (4)
//! - [x] `TestEventLogRPCs_PermissionsAndLimitClamping` -> `tests_eventlog_rpc::event_log_rpcs_permissions_and_limit_clamping`
//! - [x] `TestSaveExportFile_SanitizationAndPermissions` -> `tests_eventlog_rpc::save_export_file_sanitization_and_permissions`
//! - [x] `TestGetChatFilterConfig_PermissionsAndPayload` -> `tests_eventlog_rpc::get_chat_filter_config_permissions_and_payload`
//! - [x] `TestSaveExportFile_TargetSettingKeySecurityAndOverlayThemeAndTZ` -> `tests_eventlog_rpc::save_export_file_target_setting_key_security_and_overlay_theme_and_tz`
//!
//! ## `llm_rpc_test.go` (6)
//! - [x] `TestLLMChatRPC_PermissionsAndDispatch` -> `tests_llm_rpc::llm_chat_rpc_permissions_and_dispatch`
//! - [x] `TestWasmLLMChatOneShotTimerRetryAndShutdown` -> `tests_llm_rpc::wasm_llm_chat_one_shot_timer_retry_and_shutdown`
//! - [x] `TestWasmEnvelopeTimeout_LLMGrantsExtendedBudget` -> `tests_llm_rpc::wasm_envelope_timeout_llm_grants_extended_budget`
//! - [x] `TestWasmLLMCallLock_RespectsCallerDeadlineAndCancelsOnClose` -> `tests_llm_rpc::wasm_llm_call_lock_respects_caller_deadline_and_cancels_on_close`
//! - [x] `TestWasmPluginCancelHostCallDoesNotCloseModule` -> `tests_llm_rpc::wasm_plugin_cancel_host_call_does_not_close_module`
//! - [x] `TestWasmPluginCallerDeadlineDoesNotCloseModule` -> `tests_llm_rpc::wasm_plugin_caller_deadline_does_not_close_module`
//!
//! ## `min_version_test.go` (3)
//! - [x] `TestCheckVersion_Minor6` -> `tests_min_version::check_version_minor_6`
//! - [x] `TestCheckMinTownCrierVersion` -> `tests_min_version::check_min_towncrier_version`
//! - [x] `TestNativeDescriptor_EffectiveMinTownCrierVersion` -> `tests_min_version::native_descriptor_effective_min_towncrier_version`
//!
//! ## `pluginhost_test.go` (18)
//! - [x] `TestCheckVersionAndCapabilities` -> `tests_pluginhost::check_version_and_capabilities`
//! - [x] `TestKVStoreLifecycle` -> `tests_pluginhost::kvstore_lifecycle`
//! - [x] `TestKVStoreFileBackedConcurrentSets` -> `tests_pluginhost::kvstore_file_backed_concurrent_sets`
//! - [x] `TestIsHostAllowedAndExecuteHTTP` -> `tests_pluginhost::is_host_allowed_and_execute_http`
//! - [x] `TestSettingsKeyringRouting` -> `tests_pluginhost::settings_keyring_routing`
//! - [x] `TestNativeTrustGateAndTamperDetection` -> `tests_pluginhost::native_trust_gate_and_tamper_detection`
//! - [x] `TestNativeLinkDiscoveryAndSecurityBoundaries` -> `tests_pluginhost::native_link_discovery_and_security_boundaries`
//! - [x] `TestValidateManifestUIViewsPermission` -> `tests_pluginhost::validate_manifest_ui_views_permission`
//! - [x] `TestPushUIUpdateHostCallAndSubscription` -> `tests_pluginhost::push_ui_update_host_call_and_subscription`
//! - [x] `TestBeforeTTSAndRunPluginActionAndBotHostCalls` -> `tests_pluginhost::before_tts_and_run_plugin_action_and_bot_host_calls`
//! - [x] `TestBeforeTTSMiddlewareAndTimeoutBudget` -> `tests_pluginhost::before_tts_middleware_and_timeout_budget`
//! - [x] `TestRunPluginActionAndBotHostCalls` -> `tests_pluginhost::run_plugin_action_and_bot_host_calls`
//! - [x] `TestOverlayWidgetsCapabilityValidationAndStyleNotify` -> `tests_pluginhost::overlay_widgets_capability_validation_and_style_notify`
//! - [x] `TestDispatchMicActivityAndSubscribers` -> `tests_pluginhost::dispatch_mic_activity_and_subscribers`
//! - [x] `TestFindRunningPluginByCapabilityAndCompatStreamerBotV1` -> `tests_pluginhost::find_running_plugin_by_capability_and_compat_streamerbot_v1`
//! - [x] `TestV120HostCapabilitiesAndDispatch` -> `tests_pluginhost::v120_host_capabilities_and_dispatch`
//! - [x] `TestResolveNativeWorkDir` -> `tests_pluginhost::resolve_native_work_dir`
//! - [x] `TestDispatchVoiceTranscriptFiltering` -> `tests_pluginhost::dispatch_voice_transcript_filtering`
//!
//! ## `race_test.go` (1)
//! - [x] `TestManagerConcurrentAccessSubscriptionsKVAndCloseRace` -> `tests_race::manager_concurrent_access_subscriptions_kv_and_close_race`
//!
//! ## `ws_test.go` (3)
//! - [x] `TestIsWSAllowed` -> `tests_ws::is_ws_allowed`
//! - [x] `TestWSHubValidationAndLimits` -> `tests_ws::ws_hub_validation_and_limits`
//! - [x] `TestWasmPluginWebSocketLifecycleEndToEnd` -> `tests_ws::wasm_plugin_websocket_lifecycle_end_to_end`

#![forbid(unsafe_code)]

pub mod curated;
mod ed25519;
pub mod http;
pub mod kvstore;
pub mod manager;
pub mod native_provider;
pub mod settings;
pub mod types;
pub mod version;
pub mod wasm_provider;
pub mod ws;

pub use curated::{
    check_curated_manifest_match, curated_catalog, download_verified_curated, package_digest,
    unpack_curated, verify_catalog, CuratedRelease, CURATED_PLATFORM_WASM,
};
pub use http::{execute_http, is_host_allowed, is_ws_allowed, new_http_client};
pub use kvstore::KvStore;
pub use manager::{discover_plugins, Manager, PluginError};
pub use native_provider::{file_sha256, parse_native_descriptor, NativeDescriptor};
pub use settings::{map_to_settings_proto, plugin_secret_key, settings_proto_to_map};
pub use types::{
    BeforeTtsResult, CancelKind, CancelToken, HostCallbacks, LogBuffer, Options, PluginStatus,
    PluginUiUpdate, RunState, SpeakRequest,
};
pub use version::{
    check_capabilities, check_min_towncrier_version, check_version, format_version,
    host_version_string, new_handshake_response, validate_manifest, HOST_API_MAJOR, HOST_API_MINOR,
    HOST_API_PATCH, SUPPORTED_CAPABILITIES,
};

#[cfg(test)]
mod tests_curated;
#[cfg(test)]
mod tests_e2e;
#[cfg(test)]
mod tests_eventlog_rpc;
#[cfg(test)]
mod tests_llm_rpc;
#[cfg(test)]
mod tests_min_version;
#[cfg(test)]
mod tests_pluginhost;
#[cfg(test)]
mod tests_race;
#[cfg(test)]
mod tests_ws;
