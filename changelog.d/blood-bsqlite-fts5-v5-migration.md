### Changed
- Migrated the Blood `tc-eventlog`, `tc-desktop`, and `tc-parity` packages from the vendored C `sqlite3.c` FFI wrapper (`tc-sqlite3`) to pure-Blood `bsqlite` v5 with native contentless FTS5 (`event_logs_fts`, `content=''`, `contentless_delete=1`, `tokenize='unicode61'`) and trigram/CJK indexing (`PRAGMA user_version = 5`).
- Added automatic crash-safe one-way migration for legacy Go v2–v4 `events.db` files (including uncheckpointed `-wal` state) and legacy Blood v0–v4 `event_logs_trigrams` databases via `tc_eventlog.open_or_migrate_eventlog`.
- Added Go-parity versioned pre-migration backups (`events.YYYY-MM-DD-HHMMSS-v<ver>.db`), 5-backup version-protected rotation (`MAX_DB_BACKUPS = 5`), uncheckpointed `-wal` sidecar preservation alongside backups, backup discovery (`list_backup_infos`), and schema regression checks (`check_schema_regression`).
- Unified `PersistentDb` in `tc-desktop` to handle all event log operations, WAL-checkpointed `backup_to`, and stale `-wal`/`-shm` sidecar cleanup during `RestoreDb`.

### Fixed
- Loaded custom `logging.live_logs` presets and `chat_overlay_behavior` from `config.json` in detached `--live-log` pop-out windows (with fallback matching `draw_live_logs_subtab` for `scroll_direction` and `group_messages`) instead of falling back to the default preset metadata.

### Removed
- Removed the `blood/tc-sqlite3/` crate (vendored `sqlite3.c`, `sqlite3.h`, `tc_sqlite3_bridge.c`, and Blood FFI bindings), `NativeEventDb`, and all `tc_sqlite3.Sqlite3Sys` effects from the Blood workspace.
