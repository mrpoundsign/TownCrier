//! Structured SQLite event log with FTS5 trigram search, stream session tracking,
//! dynamic retention policies, versioned pre-migration backups, and historical STT coalescing.
//!
//! Ported from Go `internal/eventlog`.
//!
//! # Go `Test*` Parity Checklist (29 tests)
//!
//! ## `model_test.go` (4)
//! - [x] `TestQuerySummaryAddEntryAndClone` -> `tests_model::query_summary_add_entry_and_clone`
//! - [x] `TestQuerySummaryGiftCurrencyGuard` -> `tests_model::query_summary_gift_currency_guard`
//! - [x] `TestFilterFromPresetMatchesCurrentUILabels` -> `tests_model::filter_from_preset_matches_current_ui_labels`
//! - [x] `TestEntryMatchesFilterExcludedUsersPlatformAware` -> `tests_model::entry_matches_filter_excluded_users_platform_aware`
//!
//! ## `store_test.go` (3)
//! - [x] `TestManagerEnabledToggle` -> `tests_store::manager_enabled_toggle`
//! - [x] `TestOutcomeTTSDisabledModel` -> `tests_store::outcome_tts_disabled_model`
//! - [x] `TestSetRetentionPolicyPreservesNow` -> `tests_store::set_retention_policy_preserves_now`
//!
//! ## `sqlite_test.go` (18)
//! - [x] `TestSQLiteBackendAndManagerLifecycle` -> `tests_sqlite::sqlite_backend_and_manager_lifecycle`
//! - [x] `TestDynamicCreatedAtRetentionIncreaseAndPrune` -> `tests_sqlite::dynamic_created_at_retention_increase_and_prune`
//! - [x] `TestSQLiteKindFilter` -> `tests_sqlite::sqlite_kind_filter`
//! - [x] `TestSQLiteSTTFilteringAndSummaryParity` -> `tests_sqlite::sqlite_stt_filtering_and_summary_parity`
//! - [x] `TestPreMigrationBackupAndRotation` -> `tests_sqlite::pre_migration_backup_and_rotation`
//! - [x] `TestV2ToV3MigrationHistoricalUnassignedSessions` -> `tests_sqlite::v2_to_v3_migration_historical_unassigned_sessions`
//! - [x] `TestRecoverOpenSessionsOnStartup` -> `tests_sqlite::recover_open_sessions_on_startup`
//! - [x] `TestStreamSessionLifecycleAndSummarize` -> `tests_sqlite::stream_session_lifecycle_and_summarize`
//! - [x] `TestFTS5TrigramSearchAndSkipSummary` -> `tests_sqlite::fts5_trigram_search_and_skip_summary`
//! - [x] `TestNewSQLiteBackendRequiresPath` -> `tests_sqlite::new_sqlite_backend_requires_path`
//! - [x] `TestResumeSessionAndLatestSessionLastActive` -> `tests_sqlite::resume_session_and_latest_session_last_active`
//! - [x] `TestTranslatedTextStorageAndFTS5Search` -> `tests_sqlite::translated_text_storage_and_fts5_search`
//! - [x] `TestDBSchemaDowngradeRegressionAndRestore` -> `tests_sqlite::db_schema_downgrade_regression_and_restore`
//! - [x] `TestSQLiteAvatarURLAndUserColorRoundTripAndMigration` -> `tests_sqlite::sqlite_avatar_url_and_user_color_round_trip_and_migration`
//! - [x] `TestSQLiteShortLikeEscapingAndIdentifierValidation` -> `tests_sqlite::sqlite_short_like_escaping_and_identifier_validation`
//! - [x] `TestSQLiteIsActionRoundTrip` -> `tests_sqlite::sqlite_is_action_round_trip`
//! - [x] `TestQueryExcludedUsersPlatformAware` -> `tests_sqlite::query_excluded_users_platform_aware`
//! - [x] `TestManagerUpdateContentUpdatesFTSAndSubscribers` -> `tests_sqlite::manager_update_content_updates_fts_and_subscribers`
//!
//! ## `stt_compact_test.go` (4)
//! - [x] `TestCompactHistoricalSTTDryRunApplyBackupAndRestore` -> `tests_stt_compact::compact_historical_stt_dry_run_apply_backup_and_restore`
//! - [x] `TestUpdateContentMissingRowAndResetWhileDisabled` -> `tests_stt_compact::update_content_missing_row_and_reset_while_disabled`
//! - [x] `TestCompactHistoricalSTTAbortsOnWALCheckpointBusy` -> `tests_stt_compact::compact_historical_stt_aborts_on_wal_checkpoint_busy`
//! - [x] `TestCompactHistoricalSTTUpToRespectsCutoff` -> `tests_stt_compact::compact_historical_stt_up_to_respects_cutoff`

#![forbid(unsafe_code)]

pub mod error;
pub mod model;
pub mod sqlite;
pub mod store;
pub mod stt_compact;

pub use error::*;
pub use model::*;
pub use sqlite::*;
pub use store::*;
pub use stt_compact::*;

#[cfg(test)]
mod tests_model;
#[cfg(test)]
mod tests_sqlite;
#[cfg(test)]
mod tests_store;
#[cfg(test)]
mod tests_stt_compact;
