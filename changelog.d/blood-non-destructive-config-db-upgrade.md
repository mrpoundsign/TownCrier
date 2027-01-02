### Changed
- **Non-Destructive First-Upgrade Config & EventLog Copy (`tc-desktop`, `tc-eventlog`)**: Switched Blood profile paths to `settings.json`, `data/eventlog.db` (keeping `logs/` strictly for text logs), `towncrier.lock`, and `exports/events.jsonl`. On first run (or after deleting either file to re-test), Blood copies Go's `config.json` → `settings.json` and stream-migrates Go's `logs/events.db` (v4) → `data/eventlog.db` (v5 + FTS5) read-only without modifying, renaming, or backing up Go's originals.
- **Clean Release-Ready Config Snapshots UI (`tc-desktop`)**: Removed `"blood"` naming from user-facing filenames, snapshot labels, and Settings badges (`PRE-BLOOD` → `LEGACY`, exposing sibling `config.json` alongside `settings.json.bak.1..5`).

### Fixed
- **Early Startup App Logging & Windows Path Normalization (`tc-desktop`, `tc-eventlog`)**: Opened `logs/towncrier.log` before EventLog open/upgrade so startup config upgrade and DB migration outcomes (including exact `IoError` and `bsqlite.Error` details) are always logged; normalized `\` → `/` separators in `resolve_towncrier_paths_full` and `split_db_dir_and_stem`.
- **BackupBundle Envelope Guard (`tc-config`)**: `decode_app_config_lossless` now transparently unwraps Go `BackupBundle` envelopes (`"format": "towncrier-config-backup"` + inner `"config"` object) instead of merging defaults alongside wrapper keys.
