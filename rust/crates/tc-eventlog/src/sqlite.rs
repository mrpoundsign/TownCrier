//! SQLite backend with exact Go `internal/eventlog/sqlite.go` schema parity,
//! FTS5 trigram indexing, stream session lifecycle, pre-migration versioned backups,
//! schema regression detection, and dynamic retention pruning.

use std::collections::{BTreeMap, HashMap, HashSet};
use std::fs::{self, File};
use std::io::Write;
use std::path::Path;

use chrono::{DateTime, NaiveDateTime, TimeZone, Utc};
use parking_lot::Mutex;
use rusqlite::types::Value;
use rusqlite::{params_from_iter, Connection, OpenFlags, OptionalExtension, Row, Transaction};
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use tc_chat::EmoteSpan;

use crate::error::{EventLogError, Result};
use crate::model::{
    ContentUpdate, Entry, EventOutcome, OutcomeFilterMode, OutcomeUpdate, QueryFilter, QueryResult,
    QuerySummary, RetentionPolicy, StreamSession,
};
use crate::store::{Backend, SchemaRegression};

/// Current SQLite `user_version` schema level for `event_logs`.
pub const CURRENT_SCHEMA_VERSION: i32 = 4;

pub(crate) const DEFAULT_QUERY_LIMIT: usize = 100;
pub(crate) const MAX_QUERY_LIMIT: usize = 1000;
pub(crate) const MAX_DB_BACKUPS: usize = 5;
const HISTORICAL_SESSION_GAP_MS: i64 = 4 * 60 * 60 * 1000; // 4 hours

pub(crate) const SQLITE_BASE_TABLES_SCHEMA: &str = r#"
CREATE TABLE IF NOT EXISTS stream_sessions (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	started_at     INTEGER NOT NULL,
	ended_at       INTEGER NOT NULL DEFAULT 0,
	platforms_json TEXT NOT NULL DEFAULT '[]',
	channels_json  TEXT NOT NULL DEFAULT '[]'
);

CREATE TABLE IF NOT EXISTS event_logs (
	id              TEXT PRIMARY KEY,
	session_id      INTEGER NOT NULL DEFAULT 0,
	created_at      INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL,
	platform           TEXT NOT NULL,
	channel            TEXT NOT NULL,
	stream_id          TEXT NOT NULL DEFAULT '',
	stream_title       TEXT NOT NULL DEFAULT '',
	stream_orientation TEXT NOT NULL DEFAULT '',
	kind               TEXT NOT NULL,
	is_paid_event   INTEGER NOT NULL DEFAULT 0,
	is_action       INTEGER NOT NULL DEFAULT 0,
	user_id         TEXT NOT NULL,
	user_name       TEXT NOT NULL,
	display_name    TEXT NOT NULL,
	avatar_url      TEXT NOT NULL DEFAULT '',
	user_color      TEXT NOT NULL DEFAULT '',
	roles_json      TEXT NOT NULL DEFAULT '[]',
	raw_text        TEXT NOT NULL DEFAULT '',
	emotes_json     TEXT NOT NULL DEFAULT '[]',
	translated_text TEXT NOT NULL DEFAULT '',
	source_lang     TEXT NOT NULL DEFAULT '',
	spoken_text     TEXT NOT NULL DEFAULT '',
	voice_id        TEXT NOT NULL DEFAULT '',
	speed           REAL NOT NULL DEFAULT 1.0,
	amount          REAL NOT NULL DEFAULT 0,
	unit_amount     REAL NOT NULL DEFAULT 0,
	currency        TEXT NOT NULL DEFAULT '',
	item_name       TEXT NOT NULL DEFAULT '',
	sub_tier        TEXT NOT NULL DEFAULT '',
	recipient       TEXT NOT NULL DEFAULT '',
	reward_id       TEXT NOT NULL DEFAULT '',
	reward_title    TEXT NOT NULL DEFAULT '',
	months          INTEGER NOT NULL DEFAULT 0,
	count           INTEGER NOT NULL DEFAULT 0,
	passed_filters  INTEGER NOT NULL DEFAULT 0,
	spoken          INTEGER NOT NULL DEFAULT 0,
	outcome         TEXT NOT NULL,
	outcome_detail  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS eventlog_meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
"#;

pub(crate) const SQLITE_INDEXES_SCHEMA: &str = r#"
CREATE INDEX IF NOT EXISTS idx_event_logs_created_at ON event_logs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_paid_time ON event_logs(is_paid_event, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_session_id ON event_logs(session_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_kind_time ON event_logs(kind, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_platform_time ON event_logs(LOWER(TRIM(platform)), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_plat_chan_time ON event_logs(platform, channel, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_user_id_time ON event_logs(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_user_name_time ON event_logs(user_name, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_user_name_clean ON event_logs(LOWER(LTRIM(user_name, '@')), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_user_id_clean ON event_logs(LOWER(LTRIM(user_id, '@')), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_display_name_lower ON event_logs(LOWER(display_name), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_outcome_time ON event_logs(outcome, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_alert_summary ON event_logs(created_at DESC, kind, platform, currency) WHERE kind NOT IN ('message', 'moderation') AND kind != '';
CREATE INDEX IF NOT EXISTS idx_stream_sessions_started_at ON stream_sessions(started_at DESC);
"#;

pub(crate) const SQLITE_FTS_SCHEMA: &str = r#"
CREATE VIRTUAL TABLE IF NOT EXISTS event_logs_fts USING fts5(
	user_id,
	user_name,
	display_name,
	raw_text,
	translated_text,
	spoken_text,
	item_name,
	reward_title,
	recipient,
	content='event_logs',
	content_rowid='rowid',
	tokenize='trigram'
);

CREATE TRIGGER IF NOT EXISTS trg_event_logs_ai AFTER INSERT ON event_logs BEGIN
	INSERT INTO event_logs_fts(rowid, user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient)
	VALUES (new.rowid, new.user_id, new.user_name, new.display_name, new.raw_text, new.translated_text, new.spoken_text, new.item_name, new.reward_title, new.recipient);
END;

CREATE TRIGGER IF NOT EXISTS trg_event_logs_ad AFTER DELETE ON event_logs BEGIN
	INSERT INTO event_logs_fts(event_logs_fts, rowid, user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient)
	VALUES ('delete', old.rowid, old.user_id, old.user_name, old.display_name, old.raw_text, old.translated_text, old.spoken_text, old.item_name, old.reward_title, old.recipient);
END;

CREATE TRIGGER IF NOT EXISTS trg_event_logs_au AFTER UPDATE OF user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient ON event_logs BEGIN
	INSERT INTO event_logs_fts(event_logs_fts, rowid, user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient)
	VALUES ('delete', old.rowid, old.user_id, old.user_name, old.display_name, old.raw_text, old.translated_text, old.spoken_text, old.item_name, old.reward_title, old.recipient);
	INSERT INTO event_logs_fts(rowid, user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient)
	VALUES (new.rowid, new.user_id, new.user_name, new.display_name, new.raw_text, new.translated_text, new.spoken_text, new.item_name, new.reward_title, new.recipient);
END;
"#;

const EVENT_LOG_SELECT_COLUMNS: &str = "
	id, session_id, created_at, updated_at, platform, channel, stream_id, stream_title, stream_orientation, kind, is_paid_event, is_action,
	user_id, user_name, display_name, avatar_url, user_color, roles_json,
	raw_text, emotes_json, translated_text, source_lang, spoken_text, voice_id, speed,
	amount, unit_amount, currency, item_name, sub_tier, recipient, reward_id, reward_title,
	months, count,
	passed_filters, spoken, outcome, outcome_detail";

struct ColumnSpec {
    name: &'static str,
    ddl: &'static str,
}

const REQUIRED_EVENT_LOG_COLUMNS: &[ColumnSpec] = &[
    ColumnSpec {
        name: "session_id",
        ddl: "INTEGER NOT NULL DEFAULT 0",
    },
    ColumnSpec {
        name: "stream_id",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "stream_title",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "stream_orientation",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "avatar_url",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "user_color",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "emotes_json",
        ddl: "TEXT NOT NULL DEFAULT '[]'",
    },
    ColumnSpec {
        name: "translated_text",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "source_lang",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "is_paid_event",
        ddl: "INTEGER NOT NULL DEFAULT 0",
    },
    ColumnSpec {
        name: "is_action",
        ddl: "INTEGER NOT NULL DEFAULT 0",
    },
    ColumnSpec {
        name: "amount",
        ddl: "REAL NOT NULL DEFAULT 0",
    },
    ColumnSpec {
        name: "unit_amount",
        ddl: "REAL NOT NULL DEFAULT 0",
    },
    ColumnSpec {
        name: "currency",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "item_name",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "sub_tier",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "recipient",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "reward_id",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "reward_title",
        ddl: "TEXT NOT NULL DEFAULT ''",
    },
    ColumnSpec {
        name: "months",
        ddl: "INTEGER NOT NULL DEFAULT 0",
    },
    ColumnSpec {
        name: "count",
        ddl: "INTEGER NOT NULL DEFAULT 0",
    },
];

const REQUIRED_STREAM_SESSION_COLUMNS: &[ColumnSpec] = &[
    ColumnSpec {
        name: "platforms_json",
        ddl: "TEXT NOT NULL DEFAULT '[]'",
    },
    ColumnSpec {
        name: "channels_json",
        ddl: "TEXT NOT NULL DEFAULT '[]'",
    },
];

/// Metadata describing a versioned SQLite pre-migration schema backup on disk.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DbBackupInfo {
    pub path: String,
    pub schema_version: i32,
    pub created_at: DateTime<Utc>,
    pub size_bytes: u64,
}

pub(crate) struct SqliteInner {
    pub(crate) conn: Option<Connection>,
    pub(crate) db_path: String,
    pub(crate) loaded_schema_version: i32,
}

/// SQLite-backed implementation of `Backend` with WAL mode, FTS5 trigram search,
/// and dynamic `created_at`-based retention pruning.
pub struct SqliteBackend {
    pub(crate) inner: Mutex<SqliteInner>,
}

impl SqliteBackend {
    /// Opens or initializes the SQLite event log database at `db_path`.
    /// Pass an explicit file path (e.g. from `default_db_path()`) or `":memory:"`.
    pub fn new(db_path: &str) -> Result<Self> {
        if db_path.trim().is_empty() {
            return Err(EventLogError::Other(
                "sqlite dbPath is required; pass an explicit path or ':memory:'".into(),
            ));
        }

        let clean_file = clean_db_file_path(db_path);
        if !is_memory_path(db_path) {
            if let Some(parent) = Path::new(&clean_file).parent() {
                if !parent.as_os_str().is_empty() {
                    fs::create_dir_all(parent).map_err(|e| {
                        EventLogError::Other(format!("create event log directory: {e}"))
                    })?;
                }
            }
        }

        let conn = open_configured_connection(db_path, &clean_file)?;
        let initial_ver = {
            let v = get_user_version(&conn);
            if v <= 0 {
                CURRENT_SCHEMA_VERSION
            } else {
                v
            }
        };

        migrate_and_recover(&conn, &clean_file)?;

        let loaded_ver = if initial_ver > CURRENT_SCHEMA_VERSION {
            initial_ver
        } else {
            get_user_version(&conn)
        };

        Ok(Self {
            inner: Mutex::new(SqliteInner {
                conn: Some(conn),
                db_path: clean_file,
                loaded_schema_version: loaded_ver,
            }),
        })
    }

    /// Returns the active database file path.
    pub fn path(&self) -> String {
        self.inner.lock().db_path.clone()
    }

    /// Checks whether the database on disk has a higher `user_version` than `CURRENT_SCHEMA_VERSION`
    /// and returns the best compatible backup (`schema_version <= CURRENT_SCHEMA_VERSION`).
    pub fn check_schema_regression(&self) -> SchemaRegression {
        let (saved_version, db_path) = {
            let inner = self.inner.lock();
            let mut sv = inner.loaded_schema_version;
            if sv <= 0 {
                if let Some(conn) = inner.conn.as_ref() {
                    sv = get_user_version(conn);
                }
            }
            (sv, inner.db_path.clone())
        };

        if saved_version <= CURRENT_SCHEMA_VERSION {
            return SchemaRegression {
                saved_version,
                supported_version: CURRENT_SCHEMA_VERSION,
                candidate: None,
                regressed: false,
            };
        }

        let mut candidate: Option<DbBackupInfo> = None;
        if let Ok(backups) = list_backup_infos(&db_path) {
            for b in backups {
                if b.schema_version <= CURRENT_SCHEMA_VERSION {
                    let replace = match &candidate {
                        None => true,
                        Some(cur) => b.schema_version > cur.schema_version,
                    };
                    if replace {
                        candidate = Some(b);
                    }
                }
            }
        }

        SchemaRegression {
            saved_version,
            supported_version: CURRENT_SCHEMA_VERSION,
            candidate,
            regressed: true,
        }
    }

    /// Returns metadata for all versioned schema backups for this database, sorted newest-first.
    pub fn list_backup_infos(&self) -> Result<Vec<DbBackupInfo>> {
        let db_path = self.inner.lock().db_path.clone();
        list_backup_infos(&db_path)
    }

    /// Safely closes the current database, replaces it with `backup_path`, runs migrations,
    /// and re-opens the live connection in place.
    pub fn restore_backup(&self, backup_path: &str) -> Result<()> {
        if backup_path.trim().is_empty() {
            return Err(EventLogError::Other("backup path cannot be empty".into()));
        }
        let meta = fs::metadata(backup_path).map_err(|_| {
            EventLogError::Other(format!("invalid database backup file {backup_path:?}"))
        })?;
        if meta.is_dir() || meta.len() == 0 {
            return Err(EventLogError::Other(format!(
                "invalid database backup file {backup_path:?}"
            )));
        }

        let mut inner = self.inner.lock();
        if is_memory_path(&inner.db_path) || inner.db_path.trim().is_empty() {
            return Err(EventLogError::Other(
                "cannot restore file backup onto an in-memory database".into(),
            ));
        }

        let clean_file = clean_db_file_path(&inner.db_path);
        if let Some(conn) = inner.conn.take() {
            let _ = conn.execute_batch("PRAGMA wal_checkpoint(TRUNCATE);");
            drop(conn);
        }

        let _ = fs::remove_file(format!("{clean_file}-wal"));
        let _ = fs::remove_file(format!("{clean_file}-shm"));

        copy_file_contents(Path::new(backup_path), Path::new(&clean_file))
            .map_err(|e| EventLogError::Other(format!("copy database backup: {e}")))?;

        let conn = open_configured_connection(&clean_file, &clean_file)
            .map_err(|e| EventLogError::Other(format!("reopen restored sqlite database: {e}")))?;
        migrate_and_recover(&conn, &clean_file)
            .map_err(|e| EventLogError::Other(format!("migrate restored sqlite database: {e}")))?;

        inner.loaded_schema_version = get_user_version(&conn);
        inner.conn = Some(conn);
        Ok(())
    }

    /// Snapshots the current on-disk database into a versioned backup, replaces it with `db_bytes`,
    /// runs any needed migrations, and re-opens the connection in place.
    pub fn restore_from_bytes(&self, db_bytes: &[u8]) -> Result<()> {
        if db_bytes.is_empty() {
            return Err(EventLogError::Other("database payload is empty".into()));
        }

        let clean_file = {
            let inner = self.inner.lock();
            let clean = clean_db_file_path(&inner.db_path);
            if is_memory_path(&clean) || clean.trim().is_empty() {
                return Err(EventLogError::Other(
                    "cannot restore database bytes onto an in-memory database".into(),
                ));
            }
            let mut cur_ver = inner.loaded_schema_version;
            if cur_ver <= 0 {
                if let Some(conn) = inner.conn.as_ref() {
                    cur_ver = get_user_version(conn);
                }
            }
            if cur_ver <= 0 {
                cur_ver = CURRENT_SCHEMA_VERSION;
            }
            if let Some(conn) = inner.conn.as_ref() {
                create_pre_migration_backup(conn, &clean, cur_ver).map_err(|e| {
                    EventLogError::Other(format!("backup database before restore: {e}"))
                })?;
            }
            clean
        };

        let tmp_path = format!("{clean_file}.import-tmp.{}", std::process::id());
        fs::write(&tmp_path, db_bytes)
            .map_err(|e| EventLogError::Other(format!("write temporary imported database: {e}")))?;
        let res = self.restore_backup(&tmp_path);
        let _ = fs::remove_file(&tmp_path);
        res
    }

    /// Returns the size in bytes of the on-disk SQLite database file plus WAL (0 if in-memory or missing).
    pub fn db_file_size(&self) -> u64 {
        let clean_file = clean_db_file_path(&self.inner.lock().db_path);
        if is_memory_path(&clean_file) || clean_file.trim().is_empty() {
            return 0;
        }
        let Ok(info) = fs::metadata(&clean_file) else {
            return 0;
        };
        let wal_size = fs::metadata(format!("{clean_file}-wal"))
            .map(|m| m.len())
            .unwrap_or(0);
        info.len() + wal_size
    }

    /// Checkpoints any active WAL frames into the main SQLite database file and streams a copy into `w`.
    pub fn write_snapshot(&self, w: &mut dyn Write) -> Result<()> {
        let inner = self.inner.lock();
        let clean_file = clean_db_file_path(&inner.db_path);
        if is_memory_path(&clean_file) || clean_file.trim().is_empty() {
            return Err(EventLogError::Other(
                "cannot snapshot an in-memory database".into(),
            ));
        }
        if let Some(conn) = inner.conn.as_ref() {
            let _ = conn.execute_batch("PRAGMA wal_checkpoint(TRUNCATE);");
        }
        let mut input = File::open(&clean_file)
            .map_err(|e| EventLogError::Other(format!("open database for snapshot: {e}")))?;
        std::io::copy(&mut input, w)
            .map_err(|e| EventLogError::Other(format!("stream database snapshot: {e}")))?;
        Ok(())
    }

    /// Returns a single event log entry by ID, or `EventLogError::EntryNotFound` if absent.
    pub fn get_entry(&self, id: &str) -> Result<Entry> {
        if id.trim().is_empty() {
            return Err(EventLogError::EntryNotFound);
        }
        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;
        let sql =
            format!("SELECT{EVENT_LOG_SELECT_COLUMNS} FROM event_logs WHERE id = ?1 LIMIT 1;");
        conn.query_row(&sql, [id], scan_event_log_row)
            .optional()?
            .ok_or(EventLogError::EntryNotFound)
    }

    /// Convenience inherent wrapper around `Backend::append`.
    pub fn append(&self, entry: &Entry) -> Result<()> {
        <Self as Backend>::append(self, entry)
    }

    /// Convenience inherent wrapper around `Backend::update_outcome`.
    pub fn update_outcome(&self, id: &str, update: &OutcomeUpdate) -> Result<()> {
        <Self as Backend>::update_outcome(self, id, update)
    }

    /// Convenience inherent wrapper around `Backend::update_content`.
    pub fn update_content(&self, id: &str, update: &ContentUpdate) -> Result<()> {
        <Self as Backend>::update_content(self, id, update)
    }

    /// Convenience inherent wrapper around `Backend::query`.
    pub fn query(&self, filter: &QueryFilter) -> Result<QueryResult> {
        <Self as Backend>::query(self, filter)
    }

    /// Convenience inherent wrapper around `Backend::summarize`.
    pub fn summarize(&self, filter: &QueryFilter) -> Result<QuerySummary> {
        <Self as Backend>::summarize(self, filter)
    }

    /// Convenience inherent wrapper around `Backend::start_session`.
    pub fn start_session(
        &self,
        started_at: Option<DateTime<Utc>>,
        platform: &str,
        channel: &str,
    ) -> Result<StreamSession> {
        <Self as Backend>::start_session(self, started_at, platform, channel)
    }

    /// Convenience inherent wrapper around `Backend::add_session_platform`.
    pub fn add_session_platform(
        &self,
        session_id: i64,
        platform: &str,
        channel: &str,
    ) -> Result<()> {
        <Self as Backend>::add_session_platform(self, session_id, platform, channel)
    }

    /// Convenience inherent wrapper around `Backend::resume_session`.
    pub fn resume_session(&self, session_id: i64, platform: &str, channel: &str) -> Result<()> {
        <Self as Backend>::resume_session(self, session_id, platform, channel)
    }

    /// Convenience inherent wrapper around `Backend::end_session`.
    pub fn end_session(&self, session_id: i64, ended_at: Option<DateTime<Utc>>) -> Result<()> {
        <Self as Backend>::end_session(self, session_id, ended_at)
    }

    /// Convenience inherent wrapper around `Backend::list_sessions`.
    pub fn list_sessions(&self, limit: usize) -> Result<Vec<StreamSession>> {
        <Self as Backend>::list_sessions(self, limit)
    }

    /// Convenience inherent wrapper around `Backend::latest_session_last_active`.
    pub fn latest_session_last_active(
        &self,
    ) -> Result<(Option<StreamSession>, Option<DateTime<Utc>>)> {
        <Self as Backend>::latest_session_last_active(self)
    }

    /// Convenience inherent wrapper around `Backend::distinct_channels`.
    pub fn distinct_channels(&self, platform: &str) -> Result<Vec<String>> {
        <Self as Backend>::distinct_channels(self, platform)
    }

    /// Convenience inherent wrapper around `Backend::prune`.
    pub fn prune(&self, policy: RetentionPolicy) -> Result<i64> {
        <Self as Backend>::prune(self, policy)
    }

    /// Convenience inherent wrapper around `Backend::close`.
    pub fn close(&self) -> Result<()> {
        <Self as Backend>::close(self)
    }

    #[cfg(test)]
    pub(crate) fn user_version_for_test(&self) -> i32 {
        let inner = self.inner.lock();
        inner.conn.as_ref().map_or(0, get_user_version)
    }
}

impl Backend for SqliteBackend {
    fn name(&self) -> &str {
        "sqlite"
    }

    fn append(&self, entry: &Entry) -> Result<()> {
        if entry.id.trim().is_empty() {
            return Err(EventLogError::Other("entry ID is required".into()));
        }

        let now = Utc::now();
        let created_at = entry.created_at.unwrap_or(now);
        let updated_at = entry.updated_at.unwrap_or(created_at);

        let roles_json = if entry.roles.is_empty() {
            "[]".to_string()
        } else {
            serde_json::to_string(&entry.roles).unwrap_or_else(|_| "[]".to_string())
        };
        let emotes_json = if entry.emotes.is_empty() {
            "[]".to_string()
        } else {
            serde_json::to_string(&entry.emotes).unwrap_or_else(|_| "[]".to_string())
        };

        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        const Q: &str = r#"
INSERT INTO event_logs (
	id, session_id, created_at, updated_at, platform, channel, stream_id, stream_title, stream_orientation, kind, is_paid_event, is_action,
	user_id, user_name, display_name, avatar_url, user_color, roles_json,
	raw_text, emotes_json, translated_text, source_lang, spoken_text, voice_id, speed,
	amount, unit_amount, currency, item_name, sub_tier, recipient, reward_id, reward_title,
	months, count,
	passed_filters, spoken, outcome, outcome_detail
) VALUES (
	?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12,
	?13, ?14, ?15, ?16, ?17, ?18,
	?19, ?20, ?21, ?22, ?23, ?24, ?25,
	?26, ?27, ?28, ?29, ?30, ?31, ?32, ?33,
	?34, ?35,
	?36, ?37, ?38, ?39
)
ON CONFLICT(id) DO UPDATE SET
	session_id         = CASE WHEN excluded.session_id > 0 THEN excluded.session_id ELSE event_logs.session_id END,
	updated_at         = excluded.updated_at,
	stream_id          = CASE WHEN excluded.stream_id != '' THEN excluded.stream_id ELSE event_logs.stream_id END,
	stream_title       = CASE WHEN excluded.stream_title != '' THEN excluded.stream_title ELSE event_logs.stream_title END,
	stream_orientation = CASE WHEN excluded.stream_orientation != '' THEN excluded.stream_orientation ELSE event_logs.stream_orientation END,
	avatar_url         = CASE WHEN excluded.avatar_url != '' THEN excluded.avatar_url ELSE event_logs.avatar_url END,
	user_color         = CASE WHEN excluded.user_color != '' THEN excluded.user_color ELSE event_logs.user_color END,
	emotes_json        = CASE WHEN excluded.emotes_json != '[]' THEN excluded.emotes_json ELSE event_logs.emotes_json END,
	translated_text    = CASE WHEN excluded.translated_text != '' THEN excluded.translated_text ELSE event_logs.translated_text END,
	source_lang        = CASE WHEN excluded.source_lang != '' THEN excluded.source_lang ELSE event_logs.source_lang END,
	spoken_text        = CASE WHEN excluded.spoken_text != '' THEN excluded.spoken_text ELSE event_logs.spoken_text END,
	voice_id           = CASE WHEN excluded.voice_id != '' THEN excluded.voice_id ELSE event_logs.voice_id END,
	speed              = CASE WHEN excluded.speed > 0 THEN excluded.speed ELSE event_logs.speed END,
	passed_filters     = excluded.passed_filters,
	spoken             = excluded.spoken,
	outcome            = excluded.outcome,
	outcome_detail     = excluded.outcome_detail;
"#;

        conn.execute(
            Q,
            rusqlite::params![
                entry.id,
                entry.session_id,
                created_at.timestamp_millis(),
                updated_at.timestamp_millis(),
                entry.platform.trim().to_ascii_lowercase(),
                entry.channel.trim(),
                entry.stream_id.trim(),
                entry.stream_title.trim(),
                entry.stream_orientation.trim(),
                entry.kind.trim(),
                bool_to_i64(entry.is_paid_or_event),
                bool_to_i64(entry.is_action),
                entry.user_id.trim(),
                entry.user_name.trim(),
                entry.display_name.trim(),
                entry.avatar_url.trim(),
                entry.user_color.trim(),
                roles_json,
                entry.raw_text,
                emotes_json,
                entry.translated_text,
                entry.source_lang,
                entry.spoken_text,
                entry.voice_id,
                entry.speed as f64,
                entry.amount,
                entry.unit_amount,
                entry.currency,
                entry.item_name,
                entry.sub_tier,
                entry.recipient,
                entry.reward_id,
                entry.reward_title,
                entry.months,
                entry.count,
                bool_to_i64(entry.passed_filters),
                bool_to_i64(entry.spoken),
                entry.outcome.as_str(),
                entry.outcome_detail,
            ],
        )
        .map_err(|e| EventLogError::Other(format!("insert event log: {e}")))?;

        Ok(())
    }

    fn update_outcome(&self, id: &str, update: &OutcomeUpdate) -> Result<()> {
        if id.trim().is_empty() {
            return Ok(());
        }
        let updated_at = update.updated_at.unwrap_or_else(Utc::now);

        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        if update.speed > 0.0 {
            conn.execute(
                "UPDATE event_logs SET spoken = ?1, outcome = ?2, outcome_detail = ?3, speed = ?4, updated_at = ?5 WHERE id = ?6;",
                rusqlite::params![
                    bool_to_i64(update.spoken),
                    update.outcome.as_str(),
                    update.outcome_detail,
                    update.speed as f64,
                    updated_at.timestamp_millis(),
                    id,
                ],
            )?;
        } else {
            conn.execute(
                "UPDATE event_logs SET spoken = ?1, outcome = ?2, outcome_detail = ?3, updated_at = ?4 WHERE id = ?5;",
                rusqlite::params![
                    bool_to_i64(update.spoken),
                    update.outcome.as_str(),
                    update.outcome_detail,
                    updated_at.timestamp_millis(),
                    id,
                ],
            )?;
        }
        Ok(())
    }

    fn update_content(&self, id: &str, update: &ContentUpdate) -> Result<()> {
        if id.trim().is_empty() {
            return Ok(());
        }
        let updated_at = update.updated_at.unwrap_or_else(Utc::now);

        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        let affected = conn.execute(
            "UPDATE event_logs SET raw_text = ?1, translated_text = ?2, source_lang = ?3, outcome_detail = ?4, updated_at = ?5 WHERE id = ?6;",
            rusqlite::params![
                update.raw_text,
                update.translated_text,
                update.source_lang,
                update.outcome_detail,
                updated_at.timestamp_millis(),
                id,
            ],
        )?;
        if affected == 0 {
            return Err(EventLogError::EntryNotFound);
        }
        Ok(())
    }

    fn query(&self, filter: &QueryFilter) -> Result<QueryResult> {
        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        let (where_sql, args) = build_where_clause(filter);

        let limit = if filter.limit == 0 {
            DEFAULT_QUERY_LIMIT
        } else if filter.limit > MAX_QUERY_LIMIT {
            MAX_QUERY_LIMIT
        } else {
            filter.limit
        };
        let offset = filter.offset;

        // When FTS5 is active, use +created_at DESC so SQLite drives the lookup from FTS5 rowids.
        let order_by_clause = if has_fts_filter(filter) {
            "ORDER BY +created_at DESC, id DESC"
        } else {
            "ORDER BY created_at DESC, id DESC"
        };

        let query_sql = format!(
            "SELECT{EVENT_LOG_SELECT_COLUMNS}\nFROM event_logs{where_sql}\n{order_by_clause}\nLIMIT ? OFFSET ?;"
        );

        let mut query_args = args.clone();
        query_args.push(Value::Integer(limit as i64));
        query_args.push(Value::Integer(offset as i64));

        let mut stmt = conn.prepare(&query_sql)?;
        let rows = stmt.query_map(params_from_iter(query_args), scan_event_log_row)?;
        let mut entries = Vec::new();
        for row in rows {
            entries.push(row?);
        }
        drop(stmt);

        let total_count: usize;
        let summary: QuerySummary;

        if offset == 0 && entries.len() < limit {
            total_count = entries.len();
            summary = if !filter.skip_summary
                && !is_summary_empty_for_kind_filter(&filter.kind_filter)
                && total_count > 0
            {
                summarize_entries_in_memory(&entries)
            } else {
                QuerySummary::default()
            };
        } else if offset > 0 && !entries.is_empty() && entries.len() < limit {
            total_count = offset + entries.len();
            summary =
                if !filter.skip_summary && !is_summary_empty_for_kind_filter(&filter.kind_filter) {
                    compute_summary_locked(conn, &where_sql, &args)?
                } else {
                    QuerySummary::default()
                };
        } else {
            let count_sql = format!("SELECT COUNT(*) FROM event_logs{where_sql}");
            let cnt: i64 =
                conn.query_row(&count_sql, params_from_iter(args.clone()), |r| r.get(0))?;
            total_count = cnt.max(0) as usize;
            summary = if !filter.skip_summary
                && !is_summary_empty_for_kind_filter(&filter.kind_filter)
                && total_count > 0
            {
                compute_summary_locked(conn, &where_sql, &args)?
            } else {
                QuerySummary::default()
            };
        }

        Ok(QueryResult {
            entries,
            total_count,
            summary,
        })
    }

    fn summarize(&self, filter: &QueryFilter) -> Result<QuerySummary> {
        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        if is_summary_empty_for_kind_filter(&filter.kind_filter) {
            return Ok(QuerySummary::default());
        }
        let (where_sql, args) = build_where_clause(filter);
        compute_summary_locked(conn, &where_sql, &args)
    }

    fn start_session(
        &self,
        started_at: Option<DateTime<Utc>>,
        platform: &str,
        channel: &str,
    ) -> Result<StreamSession> {
        let started_at = started_at.unwrap_or_else(Utc::now);
        let mut platforms = Vec::new();
        let p = platform.trim().to_ascii_lowercase();
        if !p.is_empty() {
            platforms.push(p);
        }
        let mut channels = Vec::new();
        let ch = channel.trim().to_string();
        if !ch.is_empty() {
            channels.push(ch);
        }
        let plats_json = serde_json::to_string(&platforms).unwrap_or_else(|_| "[]".into());
        let chans_json = serde_json::to_string(&channels).unwrap_or_else(|_| "[]".into());

        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;
        conn.execute(
            "INSERT INTO stream_sessions (started_at, ended_at, platforms_json, channels_json) VALUES (?1, 0, ?2, ?3);",
            rusqlite::params![started_at.timestamp_millis(), plats_json, chans_json],
        )?;
        let id = conn.last_insert_rowid();

        Ok(StreamSession {
            id,
            started_at,
            ended_at: None,
            platforms,
            channels,
        })
    }

    fn add_session_platform(&self, session_id: i64, platform: &str, channel: &str) -> Result<()> {
        if session_id <= 0 {
            return Ok(());
        }

        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        let row: Option<(String, String)> = conn
            .query_row(
                "SELECT platforms_json, channels_json FROM stream_sessions WHERE id = ?1;",
                [session_id],
                |r| Ok((r.get(0)?, r.get(1)?)),
            )
            .optional()?;
        let Some((plats_json, chans_json)) = row else {
            return Ok(());
        };

        let mut plats: Vec<String> = parse_json_vec(&plats_json);
        let mut chans: Vec<String> = parse_json_vec(&chans_json);

        let p = platform.trim().to_ascii_lowercase();
        if !p.is_empty() && !plats.contains(&p) {
            plats.push(p);
        }
        let ch = channel.trim().to_string();
        if !ch.is_empty() && !chans.contains(&ch) {
            chans.push(ch);
        }

        let new_plats = serde_json::to_string(&plats).unwrap_or_else(|_| "[]".into());
        let new_chans = serde_json::to_string(&chans).unwrap_or_else(|_| "[]".into());

        conn.execute(
            "UPDATE stream_sessions SET platforms_json = ?1, channels_json = ?2 WHERE id = ?3;",
            rusqlite::params![new_plats, new_chans, session_id],
        )?;
        Ok(())
    }

    fn resume_session(&self, session_id: i64, platform: &str, channel: &str) -> Result<()> {
        if session_id <= 0 {
            return Ok(());
        }
        {
            let inner = self.inner.lock();
            let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;
            conn.execute(
                "UPDATE stream_sessions SET ended_at = 0 WHERE id = ?1;",
                [session_id],
            )?;
        }
        if !platform.is_empty() || !channel.is_empty() {
            return self.add_session_platform(session_id, platform, channel);
        }
        Ok(())
    }

    fn end_session(&self, session_id: i64, ended_at: Option<DateTime<Utc>>) -> Result<()> {
        if session_id <= 0 {
            return Ok(());
        }
        let ended_at = ended_at.unwrap_or_else(Utc::now);

        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        let started_ms: Option<i64> = conn
            .query_row(
                "SELECT started_at FROM stream_sessions WHERE id = ?1;",
                [session_id],
                |r| r.get(0),
            )
            .optional()?;

        let end_ms = match started_ms {
            Some(s) => ended_at.timestamp_millis().max(s),
            None => ended_at.timestamp_millis(),
        };
        conn.execute(
            "UPDATE stream_sessions SET ended_at = ?1 WHERE id = ?2;",
            rusqlite::params![end_ms, session_id],
        )?;
        Ok(())
    }

    fn list_sessions(&self, limit: usize) -> Result<Vec<StreamSession>> {
        let limit = if limit == 0 {
            50
        } else if limit > 500 {
            500
        } else {
            limit
        };

        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        let mut stmt = conn.prepare(
            "SELECT id, started_at, ended_at, platforms_json, channels_json
             FROM stream_sessions
             ORDER BY started_at DESC, id DESC
             LIMIT ?1;",
        )?;
        let rows = stmt.query_map([limit as i64], scan_stream_session_row)?;
        let mut out = Vec::new();
        for row in rows {
            out.push(row?);
        }
        Ok(out)
    }

    fn latest_session_last_active(&self) -> Result<(Option<StreamSession>, Option<DateTime<Utc>>)> {
        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        let sess = conn
            .query_row(
                "SELECT id, started_at, ended_at, platforms_json, channels_json
                 FROM stream_sessions
                 ORDER BY started_at DESC, id DESC
                 LIMIT 1;",
                [],
                scan_stream_session_row,
            )
            .optional()?;
        let Some(sess) = sess else {
            return Ok((None, None));
        };

        let max_created: Option<i64> = conn
            .query_row(
                "SELECT MAX(created_at) FROM event_logs WHERE session_id = ?1;",
                [sess.id],
                |r| r.get(0),
            )
            .optional()?
            .flatten();

        let last_active = match max_created {
            Some(ms) if ms > 0 => Utc
                .timestamp_millis_opt(ms)
                .single()
                .unwrap_or(sess.started_at),
            _ => sess.started_at,
        };
        Ok((Some(sess), Some(last_active)))
    }

    fn distinct_channels(&self, platform: &str) -> Result<Vec<String>> {
        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        let plat = platform.trim().to_ascii_lowercase();
        let mut channels = Vec::new();
        if !plat.is_empty() && plat != "all" && plat != "all platforms" {
            let mut stmt = conn.prepare(
                "SELECT DISTINCT channel FROM event_logs WHERE channel != '' AND LOWER(TRIM(platform)) = ?1 ORDER BY channel ASC;",
            )?;
            let rows = stmt.query_map([plat], |r| r.get::<_, String>(0))?;
            for row in rows {
                let ch = row?;
                if !ch.is_empty() {
                    channels.push(ch);
                }
            }
        } else {
            let mut stmt = conn.prepare(
                "SELECT DISTINCT channel FROM event_logs WHERE channel != '' ORDER BY channel ASC;",
            )?;
            let rows = stmt.query_map([], |r| r.get::<_, String>(0))?;
            for row in rows {
                let ch = row?;
                if !ch.is_empty() {
                    channels.push(ch);
                }
            }
        }
        Ok(channels)
    }

    fn prune(&self, policy: RetentionPolicy) -> Result<i64> {
        let (chat_cutoff, event_cutoff) = policy.cutoffs();
        if chat_cutoff.is_none() && event_cutoff.is_none() {
            return Ok(0);
        }

        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        let mut total_deleted: i64 = 0;
        if let Some(cc) = chat_cutoff {
            let n = conn.execute(
                "DELETE FROM event_logs WHERE is_paid_event = 0 AND created_at < ?1;",
                [cc.timestamp_millis()],
            )? as i64;
            total_deleted += n;
        }
        if let Some(ec) = event_cutoff {
            let n = conn.execute(
                "DELETE FROM event_logs WHERE is_paid_event = 1 AND created_at < ?1;",
                [ec.timestamp_millis()],
            )? as i64;
            total_deleted += n;
        }

        if total_deleted > 0 {
            let _ = conn.execute_batch("PRAGMA incremental_vacuum(500);");
        }
        Ok(total_deleted)
    }

    fn close(&self) -> Result<()> {
        let mut inner = self.inner.lock();
        inner.conn.take();
        Ok(())
    }

    fn as_sqlite(&self) -> Option<&SqliteBackend> {
        Some(self)
    }
}

fn open_configured_connection(db_path: &str, clean_file: &str) -> Result<Connection> {
    let conn = if db_path.trim() == ":memory:" {
        Connection::open_in_memory()?
    } else if db_path.contains('?') {
        Connection::open_with_flags(
            db_path,
            OpenFlags::SQLITE_OPEN_READ_WRITE
                | OpenFlags::SQLITE_OPEN_CREATE
                | OpenFlags::SQLITE_OPEN_URI
                | OpenFlags::SQLITE_OPEN_NO_MUTEX,
        )?
    } else {
        Connection::open(clean_file)?
    };

    conn.busy_timeout(std::time::Duration::from_millis(5000))?;
    conn.execute_batch(
        "PRAGMA journal_mode = WAL;
         PRAGMA synchronous = NORMAL;
         PRAGMA cache_size = -4000;
         PRAGMA foreign_keys = ON;
         PRAGMA auto_vacuum = INCREMENTAL;",
    )?;
    Ok(conn)
}

pub(crate) fn is_memory_path(p: &str) -> bool {
    let trimmed = p.trim();
    trimmed == ":memory:" || trimmed.starts_with("file::memory:") || trimmed.contains("mode=memory")
}

pub(crate) fn clean_db_file_path(p: &str) -> String {
    let clean = match p.split_once('?') {
        Some((before, _)) => before,
        None => p,
    };
    if !is_memory_path(p) {
        if let Some(after) = clean.strip_prefix("file:") {
            return after.to_string();
        }
    }
    clean.to_string()
}

fn migrate_and_recover(conn: &Connection, clean_file: &str) -> Result<()> {
    let existing_event_logs = table_exists(conn, "event_logs");
    let mut existing_fts = table_exists(conn, "event_logs_fts");
    let user_version = get_user_version(conn);

    // 1. Pre-migration safety backup for existing on-disk databases
    if !is_memory_path(clean_file) && existing_event_logs && needs_migration(conn, user_version) {
        create_pre_migration_backup(conn, clean_file, user_version).map_err(|e| {
            EventLogError::Other(format!("backup event log database before migration: {e}"))
        })?;
    }

    // 2. Ensure base tables exist
    conn.execute_batch(SQLITE_BASE_TABLES_SCHEMA)?;

    // 3. Add any missing columns BEFORE creating indexes
    ensure_columns(conn, "event_logs", REQUIRED_EVENT_LOG_COLUMNS)?;
    ensure_columns(conn, "stream_sessions", REQUIRED_STREAM_SESSION_COLUMNS)?;

    // 4. Create base B-tree indexes
    conn.execute_batch(SQLITE_INDEXES_SCHEMA)?;

    // 5. Run v1 data migration before attaching FTS5 triggers
    if user_version < 1 {
        run_version1_data_migration(conn)?;
    }

    // 6. Create FTS5 virtual table and sync triggers, rebuilding when upgrading to v4
    if existing_fts && user_version > 0 && user_version < 4 {
        conn.execute_batch(
            "DROP TRIGGER IF EXISTS trg_event_logs_ai;
             DROP TRIGGER IF EXISTS trg_event_logs_ad;
             DROP TRIGGER IF EXISTS trg_event_logs_au;
             DROP TABLE IF EXISTS event_logs_fts;",
        )?;
        existing_fts = false;
    }
    conn.execute_batch(SQLITE_FTS_SCHEMA)?;
    if user_version < 4 || (existing_event_logs && !existing_fts) {
        run_version2_data_migration(conn)?;
    }

    // 7. Cluster historical unassigned events into stream sessions (4h gap rule)
    if user_version < 3 {
        run_version3_data_migration(conn)?;
    }

    if user_version < CURRENT_SCHEMA_VERSION {
        conn.execute_batch(&format!("PRAGMA user_version = {CURRENT_SCHEMA_VERSION};"))?;
    }

    // 8. Auto-close any open stream_sessions left over from a previous run/crash
    recover_open_sessions(conn)?;

    Ok(())
}

fn table_exists(conn: &Connection, table_name: &str) -> bool {
    conn.query_row(
        "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?1;",
        [table_name],
        |r| r.get::<_, i64>(0),
    )
    .map(|c| c > 0)
    .unwrap_or(false)
}

pub(crate) fn get_user_version(conn: &Connection) -> i32 {
    conn.query_row("PRAGMA user_version;", [], |r| r.get::<_, i32>(0))
        .unwrap_or(0)
}

/// Validates that a dynamic SQL table/column identifier matches `[a-z_][a-z0-9_]*`.
pub(crate) fn validate_sql_identifier(ident: &str) -> Result<()> {
    if ident.is_empty() {
        return Err(EventLogError::Other(
            "sql identifier cannot be empty".into(),
        ));
    }
    for (i, b) in ident.bytes().enumerate() {
        let is_alpha = b.is_ascii_lowercase();
        let is_digit = b.is_ascii_digit();
        if i == 0 {
            if !is_alpha && b != b'_' {
                return Err(EventLogError::Other(format!(
                    "invalid sql identifier {ident:?}"
                )));
            }
            continue;
        }
        if !is_alpha && !is_digit && b != b'_' {
            return Err(EventLogError::Other(format!(
                "invalid sql identifier {ident:?}"
            )));
        }
    }
    Ok(())
}

fn table_columns(conn: &Connection, table_name: &str) -> Result<HashSet<String>> {
    validate_sql_identifier(table_name)?;
    let mut stmt = conn.prepare(&format!("PRAGMA table_info({table_name});"))?;
    let rows = stmt.query_map([], |r| r.get::<_, String>(1))?;
    let mut cols = HashSet::new();
    for row in rows {
        cols.insert(row?.trim().to_ascii_lowercase());
    }
    Ok(cols)
}

fn needs_migration(conn: &Connection, user_version: i32) -> bool {
    if user_version < CURRENT_SCHEMA_VERSION {
        return true;
    }
    if !table_exists(conn, "stream_sessions") || !table_exists(conn, "event_logs_fts") {
        return true;
    }
    let Ok(cols) = table_columns(conn, "event_logs") else {
        return true;
    };
    if REQUIRED_EVENT_LOG_COLUMNS
        .iter()
        .any(|spec| !cols.contains(spec.name))
    {
        return true;
    }
    let Ok(sess_cols) = table_columns(conn, "stream_sessions") else {
        return true;
    };
    REQUIRED_STREAM_SESSION_COLUMNS
        .iter()
        .any(|spec| !sess_cols.contains(spec.name))
}

fn ensure_columns(conn: &Connection, table_name: &str, specs: &[ColumnSpec]) -> Result<()> {
    validate_sql_identifier(table_name)?;
    let existing = table_columns(conn, table_name)?;
    for spec in specs {
        validate_sql_identifier(spec.name)?;
        if existing.contains(spec.name) {
            continue;
        }
        conn.execute_batch(&format!(
            "ALTER TABLE {table_name} ADD COLUMN {} {};",
            spec.name, spec.ddl
        ))?;
    }
    Ok(())
}

fn create_pre_migration_backup(
    conn: &Connection,
    clean_file: &str,
    old_version: i32,
) -> Result<()> {
    let _ = create_backup_file(conn, clean_file, old_version, true)?;
    Ok(())
}

pub(crate) fn create_backup_file(
    conn: &Connection,
    clean_file: &str,
    old_version: i32,
    prune_after: bool,
) -> Result<String> {
    let meta = fs::metadata(clean_file).map_err(|e| {
        EventLogError::Other(format!("stat database before backup {clean_file:?}: {e}"))
    })?;
    if meta.len() == 0 {
        return Ok(String::new());
    }

    // Flush WAL into the main DB file so the copied file is 100% self-contained.
    let (busy, log_frames, checkpointed): (i64, i64, i64) =
        conn.query_row("PRAGMA wal_checkpoint(TRUNCATE);", [], |r| {
            Ok((r.get(0)?, r.get(1)?, r.get(2)?))
        })?;
    if busy != 0 || (log_frames >= 0 && checkpointed < log_frames) {
        return Err(EventLogError::Other(format!(
            "WAL checkpoint busy ({checkpointed}/{log_frames} frames checkpointed); close other database readers and retry"
        )));
    }

    let path = Path::new(clean_file);
    let dir = path.parent().unwrap_or_else(|| Path::new("."));
    let stem = file_stem_or_base(path);

    let ts = Utc::now().format("%Y-%m-%d-%H%M%S").to_string();
    let mut backup_path = dir.join(format!("{stem}.{ts}-v{old_version}.db"));

    let mut seq = 1usize;
    while backup_path.exists() {
        backup_path = dir.join(format!("{stem}.{ts}-{seq}-v{old_version}.db"));
        seq += 1;
    }

    let tmp_path = dir.join(format!(
        "{}.tmp",
        backup_path
            .file_name()
            .and_then(|s| s.to_str())
            .unwrap_or("backup.db")
    ));
    if let Err(err) = copy_file_contents(path, &tmp_path) {
        let _ = fs::remove_file(&tmp_path);
        return Err(err);
    }
    if let Err(err) = fs::rename(&tmp_path, &backup_path) {
        let _ = fs::remove_file(&tmp_path);
        return Err(EventLogError::Io(err));
    }

    let backup_str = backup_path.to_string_lossy().into_owned();
    if prune_after {
        prune_old_backups(dir, &stem, MAX_DB_BACKUPS)?;
    }
    Ok(backup_str)
}

fn copy_file_contents(src: &Path, dst: &Path) -> Result<()> {
    let mut input = File::open(src)?;
    let mut output = File::create(dst)?;
    std::io::copy(&mut input, &mut output)?;
    output.sync_all()?;
    Ok(())
}

pub(crate) fn file_stem_or_base(path: &Path) -> String {
    let base = path
        .file_name()
        .and_then(|s| s.to_str())
        .unwrap_or("events");
    match path.file_stem().and_then(|s| s.to_str()) {
        Some(s) if !s.is_empty() => s.to_string(),
        _ => base.to_string(),
    }
}

fn parse_db_backup_filename(file_name: &str, stem: &str) -> Option<(i32, Option<DateTime<Utc>>)> {
    // Format 1 (canonical): <stem>.YYYY-MM-DD-HHMMSS[-seq]-v<ver>.db
    let dot_prefix = format!("{stem}.");
    if file_name.starts_with(&dot_prefix)
        && file_name.ends_with(".db")
        && !file_name.ends_with(".bak.db")
        && file_name != format!("{stem}.db")
    {
        let mid = file_name.strip_prefix(&dot_prefix)?.strip_suffix(".db")?;
        if let Some(v_idx) = mid.rfind("-v") {
            if v_idx > 0 {
                let ts_part = &mid[..v_idx];
                let ver_str = &mid[v_idx + 2..];
                if let Ok(ver) = ver_str.parse::<i32>() {
                    if ver >= 0 && ts_part.len() >= 17 {
                        if let Ok(ndt) =
                            NaiveDateTime::parse_from_str(&ts_part[..17], "%Y-%m-%d-%H%M%S")
                        {
                            return Some((ver, Some(Utc.from_utc_datetime(&ndt))));
                        }
                    }
                }
            }
        }
    }

    // Format 2 (legacy): <stem>.v<ver>.<ts>.bak.db
    let prefix = format!("{stem}.v");
    let suffix = ".bak.db";
    if !file_name.starts_with(&prefix) || !file_name.ends_with(suffix) {
        return None;
    }
    let mid = file_name.strip_prefix(&prefix)?.strip_suffix(suffix)?;
    let (ver_str, ts_part) = mid.split_once('.')?;
    if ver_str.is_empty() || ts_part.is_empty() {
        return None;
    }
    let ver = ver_str.parse::<i32>().ok()?;
    if ver < 0 {
        return None;
    }
    let parts: Vec<&str> = ts_part.split('-').collect();
    let parsed_time = if parts.len() >= 2 && parts[0].len() == 8 && parts[1].len() >= 6 {
        let sec_str = format!("{}-{}", parts[0], &parts[1][..6]);
        NaiveDateTime::parse_from_str(&sec_str, "%Y%m%d-%H%M%S")
            .ok()
            .map(|ndt| Utc.from_utc_datetime(&ndt))
    } else {
        None
    };
    Some((ver, parsed_time))
}

fn parse_backup_seq(file_name: &str, stem: &str) -> i32 {
    let dot_prefix = format!("{stem}.");
    let Some(mid) = file_name
        .strip_prefix(&dot_prefix)
        .and_then(|s| s.strip_suffix(".db"))
    else {
        return 0;
    };
    if let Some(v_idx) = mid.rfind("-v") {
        if v_idx > 0 {
            let ts_part = &mid[..v_idx];
            if ts_part.len() > 18 && ts_part.as_bytes()[17] == b'-' {
                return ts_part[18..].parse::<i32>().unwrap_or(0);
            }
        }
    }
    0
}

/// Returns all backup database file paths for `db_path` sorted oldest-first.
pub fn list_backups(db_path: &str) -> Result<Vec<String>> {
    let clean_file = clean_db_file_path(db_path);
    let path = Path::new(&clean_file);
    let dir = path.parent().unwrap_or_else(|| Path::new("."));
    let stem = file_stem_or_base(path);

    let mut items: Vec<(String, Option<DateTime<Utc>>, i32)> = Vec::new();
    for entry in fs::read_dir(dir)? {
        let entry = entry?;
        if entry.file_type()?.is_dir() {
            continue;
        }
        let name = entry.file_name().to_string_lossy().into_owned();
        if let Some((_, ts)) = parse_db_backup_filename(&name, &stem) {
            let seq = parse_backup_seq(&name, &stem);
            items.push((entry.path().to_string_lossy().into_owned(), ts, seq));
        }
    }

    items.sort_by(|a, b| {
        a.1.unwrap_or(DateTime::<Utc>::UNIX_EPOCH)
            .cmp(&b.1.unwrap_or(DateTime::<Utc>::UNIX_EPOCH))
            .then_with(|| a.2.cmp(&b.2))
            .then_with(|| a.0.cmp(&b.0))
    });

    Ok(items.into_iter().map(|it| it.0).collect())
}

/// Returns metadata for all versioned SQLite backups for `db_path`, sorted newest-first.
pub fn list_backup_infos(db_path: &str) -> Result<Vec<DbBackupInfo>> {
    let clean_file = clean_db_file_path(db_path);
    if is_memory_path(&clean_file) || clean_file.trim().is_empty() {
        return Ok(Vec::new());
    }
    let path = Path::new(&clean_file);
    let dir = path.parent().unwrap_or_else(|| Path::new("."));
    let stem = file_stem_or_base(path);

    let read_dir = match fs::read_dir(dir) {
        Ok(rd) => rd,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(e) => return Err(EventLogError::Io(e)),
    };

    let mut infos = Vec::new();
    for entry in read_dir {
        let entry = entry?;
        if entry.file_type()?.is_dir() {
            continue;
        }
        let name = entry.file_name().to_string_lossy().into_owned();
        let Some((ver, parsed_ts)) = parse_db_backup_filename(&name, &stem) else {
            continue;
        };
        let mut size_bytes = 0u64;
        let mut created_at = parsed_ts.unwrap_or(DateTime::<Utc>::UNIX_EPOCH);
        if let Ok(meta) = entry.metadata() {
            size_bytes = meta.len();
            if parsed_ts.is_none() {
                if let Ok(mtime) = meta.modified() {
                    created_at = DateTime::<Utc>::from(mtime);
                }
            }
        }
        infos.push(DbBackupInfo {
            path: entry.path().to_string_lossy().into_owned(),
            schema_version: ver,
            created_at,
            size_bytes,
        });
    }

    infos.sort_by(|a, b| {
        b.created_at
            .cmp(&a.created_at)
            .then_with(|| b.path.cmp(&a.path))
    });
    Ok(infos)
}

pub(crate) fn prune_old_backups(dir: &Path, stem: &str, keep: usize) -> Result<()> {
    let keep = if keep == 0 { MAX_DB_BACKUPS } else { keep };
    struct Item {
        name: String,
        ver: i32,
        ts: DateTime<Utc>,
        seq: i32,
    }
    let mut all = Vec::new();
    for entry in fs::read_dir(dir)? {
        let entry = entry?;
        if entry.file_type()?.is_dir() {
            continue;
        }
        let name = entry.file_name().to_string_lossy().into_owned();
        if let Some((ver, ts)) = parse_db_backup_filename(&name, stem) {
            let seq = parse_backup_seq(&name, stem);
            all.push(Item {
                name,
                ver,
                ts: ts.unwrap_or(DateTime::<Utc>::UNIX_EPOCH),
                seq,
            });
        }
    }

    if all.len() <= keep {
        return Ok(());
    }

    all.sort_by(|a, b| {
        a.ts.cmp(&b.ts)
            .then_with(|| a.seq.cmp(&b.seq))
            .then_with(|| a.name.cmp(&b.name))
    });

    let mut latest_for_ver: HashMap<i32, String> = HashMap::new();
    for it in &all {
        latest_for_ver.insert(it.ver, it.name.clone());
    }
    let protected: HashSet<String> = latest_for_ver.into_values().collect();

    let mut remaining = all.len();
    for it in all {
        if remaining <= keep {
            break;
        }
        if protected.contains(&it.name) {
            continue;
        }
        let _ = fs::remove_file(dir.join(&it.name));
        remaining -= 1;
    }
    Ok(())
}

fn run_version1_data_migration(conn: &Connection) -> Result<()> {
    let tx = conn.unchecked_transaction()?;
    tx.execute(
        "UPDATE event_logs SET kind = 'message' WHERE kind = 'chat';",
        [],
    )?;
    tx.execute(
        "UPDATE event_logs SET is_paid_event = 1 WHERE (kind NOT IN ('message', 'moderation') AND kind != '') OR amount > 0;",
        [],
    )?;
    tx.execute(
        "UPDATE event_logs
         SET item_name = CASE
             WHEN reward_title != '' THEN reward_title
             WHEN raw_text != '' AND raw_text NOT LIKE 'Sent %' THEN raw_text
             ELSE 'Gift'
         END
         WHERE kind = 'gift' AND item_name = '';",
        [],
    )?;
    tx.execute(
        "UPDATE event_logs
         SET unit_amount = CASE
             WHEN count > 1 THEN amount / CAST(count AS REAL)
             ELSE amount
         END
         WHERE unit_amount = 0 AND amount > 0;",
        [],
    )?;
    tx.commit()?;
    Ok(())
}

fn cluster_and_assign_historical_sessions(tx: &Transaction<'_>, gap_ms: i64) -> Result<()> {
    struct HistRow {
        created_at: i64,
        platform: String,
        channel: String,
    }
    let all_rows = {
        let mut stmt = tx.prepare(
            "SELECT created_at, platform, channel FROM event_logs WHERE session_id = 0 ORDER BY created_at ASC, id ASC;",
        )?;
        let rows = stmt.query_map([], |r| {
            Ok(HistRow {
                created_at: r.get(0)?,
                platform: r.get(1)?,
                channel: r.get(2)?,
            })
        })?;
        let mut collected = Vec::new();
        for row in rows {
            collected.push(row?);
        }
        collected
    };

    if all_rows.is_empty() {
        return Ok(());
    }

    struct SessionBucket {
        start_ms: i64,
        end_ms: i64,
        platforms: Vec<String>,
        channels: Vec<String>,
    }
    let mut buckets: Vec<SessionBucket> = Vec::new();
    for r in all_rows {
        let p = r.platform.trim().to_ascii_lowercase();
        let ch = r.channel.trim().to_string();
        let need_new = match buckets.last() {
            None => true,
            Some(last) => r.created_at - last.end_ms > gap_ms,
        };
        if need_new {
            let mut platforms = Vec::new();
            if !p.is_empty() {
                platforms.push(p);
            }
            let mut channels = Vec::new();
            if !ch.is_empty() {
                channels.push(ch);
            }
            buckets.push(SessionBucket {
                start_ms: r.created_at,
                end_ms: r.created_at,
                platforms,
                channels,
            });
            continue;
        }
        let b = buckets.last_mut().expect("checked non-empty");
        if r.created_at > b.end_ms {
            b.end_ms = r.created_at;
        }
        if !p.is_empty() && !b.platforms.contains(&p) {
            b.platforms.push(p);
        }
        if !ch.is_empty() && !b.channels.contains(&ch) {
            b.channels.push(ch);
        }
    }

    for b in buckets {
        let plats_json = serde_json::to_string(&b.platforms).unwrap_or_else(|_| "[]".into());
        let chans_json = serde_json::to_string(&b.channels).unwrap_or_else(|_| "[]".into());
        tx.execute(
            "INSERT INTO stream_sessions (started_at, ended_at, platforms_json, channels_json) VALUES (?1, ?2, ?3, ?4);",
            rusqlite::params![b.start_ms, b.end_ms, plats_json, chans_json],
        )?;
        let sess_id = tx.last_insert_rowid();
        tx.execute(
            "UPDATE event_logs SET session_id = ?1 WHERE created_at >= ?2 AND created_at <= ?3 AND session_id = 0;",
            rusqlite::params![sess_id, b.start_ms, b.end_ms],
        )?;
    }
    Ok(())
}

fn run_version2_data_migration(conn: &Connection) -> Result<()> {
    conn.execute(
        "INSERT INTO event_logs_fts(event_logs_fts) VALUES('rebuild');",
        [],
    )?;
    Ok(())
}

fn run_version3_data_migration(conn: &Connection) -> Result<()> {
    let tx = conn.unchecked_transaction()?;
    cluster_and_assign_historical_sessions(&tx, HISTORICAL_SESSION_GAP_MS)?;
    tx.commit()?;
    Ok(())
}

fn recover_open_sessions(conn: &Connection) -> Result<()> {
    let open_list: Vec<(i64, i64)> = {
        let mut stmt = conn.prepare(
            "SELECT id, started_at FROM stream_sessions WHERE ended_at = 0 ORDER BY id ASC;",
        )?;
        let rows = stmt.query_map([], |r| Ok((r.get(0)?, r.get(1)?)))?;
        let mut out = Vec::new();
        for row in rows {
            out.push(row?);
        }
        out
    };

    for (id, started_at) in open_list {
        let max_created: i64 = conn.query_row(
            "SELECT COALESCE(MAX(created_at), 0) FROM event_logs WHERE session_id = ?1 OR created_at >= ?2;",
            rusqlite::params![id, started_at],
            |r| r.get(0),
        )?;
        let mut end_ms = max_created.max(started_at);
        if end_ms <= 0 {
            end_ms = Utc::now().timestamp_millis();
        }
        conn.execute(
            "UPDATE stream_sessions SET ended_at = ?1 WHERE id = ?2;",
            rusqlite::params![end_ms, id],
        )?;
    }
    Ok(())
}

fn scan_stream_session_row(row: &Row<'_>) -> rusqlite::Result<StreamSession> {
    let id: i64 = row.get(0)?;
    let start_ms: i64 = row.get(1)?;
    let end_ms: i64 = row.get(2)?;
    let plats_json: String = row.get(3)?;
    let chans_json: String = row.get(4)?;

    let started_at = Utc
        .timestamp_millis_opt(start_ms)
        .single()
        .unwrap_or(DateTime::<Utc>::UNIX_EPOCH);
    let ended_at = if end_ms > 0 {
        Utc.timestamp_millis_opt(end_ms).single()
    } else {
        None
    };

    Ok(StreamSession {
        id,
        started_at,
        ended_at,
        platforms: parse_json_vec(&plats_json),
        channels: parse_json_vec(&chans_json),
    })
}

fn scan_event_log_row(row: &Row<'_>) -> rusqlite::Result<Entry> {
    let created_ms: i64 = row.get(2)?;
    let updated_ms: i64 = row.get(3)?;
    let is_paid_int: i64 = row.get(10)?;
    let is_action_int: i64 = row.get(11)?;
    let roles_json: String = row.get(17)?;
    let emotes_json: String = row.get(19)?;
    let speed_float: f64 = row.get(24)?;
    let passed_int: i64 = row.get(35)?;
    let spoken_int: i64 = row.get(36)?;
    let outcome_str: String = row.get(37)?;

    let roles: Vec<String> = parse_json_vec(&roles_json);
    let emotes: Vec<EmoteSpan> = parse_json_vec(&emotes_json);

    Ok(Entry {
        id: row.get(0)?,
        session_id: row.get(1)?,
        created_at: Utc.timestamp_millis_opt(created_ms).single(),
        updated_at: Utc.timestamp_millis_opt(updated_ms).single(),
        platform: row.get(4)?,
        channel: row.get(5)?,
        stream_id: row.get(6)?,
        stream_title: row.get(7)?,
        stream_orientation: row.get(8)?,
        kind: row.get(9)?,
        is_paid_or_event: is_paid_int != 0,
        is_action: is_action_int != 0,
        user_id: row.get(12)?,
        user_name: row.get(13)?,
        display_name: row.get(14)?,
        avatar_url: row.get(15)?,
        user_color: row.get(16)?,
        roles,
        raw_text: row.get(18)?,
        emotes,
        translated_text: row.get(20)?,
        source_lang: row.get(21)?,
        spoken_text: row.get(22)?,
        voice_id: row.get(23)?,
        speed: speed_float as f32,
        amount: row.get(25)?,
        unit_amount: row.get(26)?,
        currency: row.get(27)?,
        item_name: row.get(28)?,
        sub_tier: row.get(29)?,
        recipient: row.get(30)?,
        reward_id: row.get(31)?,
        reward_title: row.get(32)?,
        months: row.get(33)?,
        count: row.get(34)?,
        passed_filters: passed_int != 0,
        spoken: spoken_int != 0,
        outcome: EventOutcome::from_str_lossy(&outcome_str),
        outcome_detail: row.get(38)?,
    })
}

fn parse_json_vec<T: DeserializeOwned>(raw: &str) -> Vec<T> {
    let trimmed = raw.trim();
    if trimmed.is_empty() || trimmed == "[]" || trimmed == "null" {
        return Vec::new();
    }
    serde_json::from_str::<Option<Vec<T>>>(trimmed)
        .ok()
        .flatten()
        .unwrap_or_default()
}

fn build_where_clause(filter: &QueryFilter) -> (String, Vec<Value>) {
    let mut clauses: Vec<String> = Vec::new();
    let mut args: Vec<Value> = Vec::new();

    // 1. Dynamic created_at retention enforcement on read
    let (chat_cutoff, event_cutoff) = filter.retention.cutoffs();
    match (chat_cutoff, event_cutoff) {
        (Some(cc), Some(ec)) => {
            if filter.retention.chat_retention_days == filter.retention.event_retention_days {
                clauses.push("created_at >= ?".into());
                args.push(Value::Integer(cc.timestamp_millis()));
            } else {
                clauses.push("created_at >= ?".into());
                args.push(Value::Integer(
                    cc.timestamp_millis().min(ec.timestamp_millis()),
                ));
                clauses.push(
                    "((is_paid_event = 0 AND created_at >= ?) OR (is_paid_event = 1 AND created_at >= ?))".into(),
                );
                args.push(Value::Integer(cc.timestamp_millis()));
                args.push(Value::Integer(ec.timestamp_millis()));
            }
        }
        (Some(cc), None) => {
            clauses.push("(is_paid_event = 1 OR created_at >= ?)".into());
            args.push(Value::Integer(cc.timestamp_millis()));
        }
        (None, Some(ec)) => {
            clauses.push("(is_paid_event = 0 OR created_at >= ?)".into());
            args.push(Value::Integer(ec.timestamp_millis()));
        }
        (None, None) => {}
    }

    // 2. Stream session filter
    let mut session_ids: Vec<i64> = Vec::new();
    if filter.session_id > 0 {
        session_ids.push(filter.session_id);
    }
    for &sid in &filter.session_ids {
        if sid > 0 && !session_ids.contains(&sid) {
            session_ids.push(sid);
        }
    }
    if session_ids.len() == 1 {
        clauses.push("session_id = ?".into());
        args.push(Value::Integer(session_ids[0]));
    } else if session_ids.len() > 1 {
        let placeholders = vec!["?"; session_ids.len()].join(",");
        clauses.push(format!("session_id IN ({placeholders})"));
        for sid in session_ids {
            args.push(Value::Integer(sid));
        }
    }

    // 3. Date range filter
    if let Some(from) = filter.from {
        clauses.push("created_at >= ?".into());
        args.push(Value::Integer(from.timestamp_millis()));
    }
    if let Some(to) = filter.to {
        clauses.push("created_at <= ?".into());
        args.push(Value::Integer(to.timestamp_millis()));
    }

    // 4. Platform & Channel filters
    let kf_lower = filter.kind_filter.trim().to_ascii_lowercase();
    let allow_stt = filter.show_stt || kf_lower == "stt";
    let plat = filter.platform.trim().to_ascii_lowercase();
    if !plat.is_empty() && plat != "all" && plat != "all platforms" {
        if allow_stt {
            clauses.push("(LOWER(TRIM(platform)) = ? OR kind = 'stt')".into());
        } else {
            clauses.push("LOWER(TRIM(platform)) = ?".into());
        }
        args.push(Value::Text(plat));
    }
    let ch = filter.channel.trim();
    if !ch.is_empty() && !ch.eq_ignore_ascii_case("all") {
        clauses.push("LOWER(channel) = LOWER(?)".into());
        args.push(Value::Text(ch.to_string()));
    }

    // 5. Event Kind filter
    match kf_lower.as_str() {
        "" | "all" => {
            if !filter.show_stt {
                clauses.push("kind != 'stt'".into());
            }
        }
        "chat" | "message" => {
            if filter.show_stt {
                clauses.push("kind IN ('message', 'stt')".into());
            } else {
                clauses.push("kind = 'message'".into());
            }
        }
        "alerts" => {
            clauses.push("kind NOT IN ('message', 'moderation', 'stt')".into());
        }
        "follow" => {
            clauses.push("kind = 'follow'".into());
        }
        "sub" => {
            clauses.push(
                "kind IN ('sub', 'resub', 'gift_sub', 'gift_redemption', 'sub_upgrade', 'membership', 'gift_membership')".into(),
            );
        }
        "cheer" => {
            clauses.push(
                "kind IN ('cheer', 'bits_badge_tier', 'gift', 'super_chat', 'super_sticker', 'superchat', 'supersticker', 'charity_donation')".into(),
            );
        }
        "raid" => {
            clauses.push("kind = 'raid'".into());
        }
        "redemption" => {
            clauses.push("kind = 'redemption'".into());
        }
        "moderation" => {
            clauses.push("kind = 'moderation'".into());
        }
        "stt" => {
            clauses.push("kind = 'stt'".into());
        }
        _ => {
            clauses.push("LOWER(kind) = LOWER(?)".into());
            args.push(Value::Text(filter.kind_filter.trim().to_string()));
        }
    }

    // 6 & 7. User / Text substring filters (accelerated via FTS5 trigram index for >= 3 runes)
    let uq = filter.user_query.trim();
    let tq = filter.text_query.trim();
    let user_fts = fts_trigram_column_expr("user_id user_name display_name", uq);
    let text_fts = fts_trigram_column_expr(
        "raw_text translated_text spoken_text item_name reward_title recipient",
        tq,
    );
    match (&user_fts, &text_fts) {
        (Some(uf), Some(tf)) => {
            clauses.push(
                "rowid IN (SELECT rowid FROM event_logs_fts WHERE event_logs_fts MATCH ?)".into(),
            );
            args.push(Value::Text(format!("({uf}) AND ({tf})")));
        }
        (Some(uf), None) => {
            clauses.push(
                "rowid IN (SELECT rowid FROM event_logs_fts WHERE event_logs_fts MATCH ?)".into(),
            );
            args.push(Value::Text(uf.clone()));
        }
        (None, Some(tf)) => {
            clauses.push(
                "rowid IN (SELECT rowid FROM event_logs_fts WHERE event_logs_fts MATCH ?)".into(),
            );
            args.push(Value::Text(tf.clone()));
        }
        (None, None) => {}
    }

    if !uq.is_empty() && user_fts.is_none() {
        let like_pat = format!("%{}%", escape_sql_like(&uq.to_lowercase()));
        clauses.push(
            "(LOWER(user_id) LIKE ? ESCAPE '\\' OR LOWER(user_name) LIKE ? ESCAPE '\\' OR LOWER(display_name) LIKE ? ESCAPE '\\')".into(),
        );
        args.push(Value::Text(like_pat.clone()));
        args.push(Value::Text(like_pat.clone()));
        args.push(Value::Text(like_pat));
    }

    if !tq.is_empty() && text_fts.is_none() {
        let like_pat = format!("%{}%", escape_sql_like(&tq.to_lowercase()));
        clauses.push(
            "(LOWER(raw_text) LIKE ? ESCAPE '\\' OR LOWER(translated_text) LIKE ? ESCAPE '\\' OR LOWER(spoken_text) LIKE ? ESCAPE '\\' OR LOWER(item_name) LIKE ? ESCAPE '\\' OR LOWER(reward_title) LIKE ? ESCAPE '\\' OR LOWER(recipient) LIKE ? ESCAPE '\\')".into(),
        );
        for _ in 0..6 {
            args.push(Value::Text(like_pat.clone()));
        }
    }

    // 8. Outcome / Spoken mode filter
    if !filter.outcome.is_empty() {
        clauses.push("outcome = ?".into());
        args.push(Value::Text(filter.outcome.as_str().to_string()));
    } else {
        match filter.outcome_mode {
            OutcomeFilterMode::SpokenOnly => {
                clauses.push("spoken = 1".into());
            }
            OutcomeFilterMode::PassedFilters => {
                clauses.push("passed_filters = 1".into());
            }
            OutcomeFilterMode::DroppedQueue => {
                clauses.push("(passed_filters = 1 AND spoken = 0 AND outcome != ?)".into());
                args.push(Value::Text(EventOutcome::Queued.as_str().to_string()));
            }
            OutcomeFilterMode::FilteredOut => {
                clauses.push("(passed_filters = 0 AND outcome != ? AND outcome != ?)".into());
                args.push(Value::Text(
                    EventOutcome::ModerationEvent.as_str().to_string(),
                ));
                args.push(Value::Text(EventOutcome::Stt.as_str().to_string()));
            }
            OutcomeFilterMode::Moderation => {
                clauses.push("(outcome = ? OR outcome = ?)".into());
                args.push(Value::Text(
                    EventOutcome::ModerationEvent.as_str().to_string(),
                ));
                args.push(Value::Text(
                    EventOutcome::DroppedModeration.as_str().to_string(),
                ));
            }
            OutcomeFilterMode::All => {}
        }
    }

    // 9. Hide Bots filter
    if filter.hide_bots && filter.outcome != EventOutcome::DroppedBot {
        clauses.push("(outcome != ? AND LOWER(roles_json) NOT LIKE ?)".into());
        args.push(Value::Text(EventOutcome::DroppedBot.as_str().to_string()));
        args.push(Value::Text("%\"bot\"%".into()));

        if !filter.excluded_users.is_empty() {
            let mut global_users: Vec<String> = Vec::new();
            let mut plat_users: BTreeMap<String, Vec<String>> = BTreeMap::new();
            for u in &filter.excluded_users {
                let u_raw = u.trim().to_lowercase();
                if let Some((p, name)) = u_raw.split_once(':') {
                    let p = p.trim();
                    let name = name.trim().trim_start_matches('@');
                    if name.is_empty() {
                        continue;
                    }
                    if p.is_empty() || p == "all" || p == "*" {
                        global_users.push(name.to_string());
                    } else {
                        plat_users
                            .entry(p.to_string())
                            .or_default()
                            .push(name.to_string());
                    }
                    continue;
                }
                let u_clean = u_raw.trim_start_matches('@');
                if !u_clean.is_empty() {
                    global_users.push(u_clean.to_string());
                }
            }

            if !global_users.is_empty() {
                let in_list = vec!["?"; global_users.len()].join(",");
                clauses.push(format!(
                    "(LOWER(LTRIM(user_name, '@')) NOT IN ({in_list}) AND LOWER(LTRIM(user_id, '@')) NOT IN ({in_list}))"
                ));
                for u in &global_users {
                    args.push(Value::Text(u.clone()));
                }
                for u in &global_users {
                    args.push(Value::Text(u.clone()));
                }
            }

            for (p, users) in plat_users {
                let in_list = vec!["?"; users.len()].join(",");
                clauses.push(format!(
                    "(LOWER(platform) != ? OR (LOWER(LTRIM(user_name, '@')) NOT IN ({in_list}) AND LOWER(LTRIM(user_id, '@')) NOT IN ({in_list})))"
                ));
                args.push(Value::Text(p));
                for u in &users {
                    args.push(Value::Text(u.clone()));
                }
                for u in &users {
                    args.push(Value::Text(u.clone()));
                }
            }
        }
    }

    let where_sql = if clauses.is_empty() {
        String::new()
    } else {
        format!(" WHERE {}", clauses.join(" AND "))
    };
    (where_sql, args)
}

fn escape_sql_like(s: &str) -> String {
    s.replace('\\', "\\\\")
        .replace('%', "\\%")
        .replace('_', "\\_")
}

fn fts_trigram_column_expr(cols: &str, raw_query: &str) -> Option<String> {
    if raw_query.chars().count() < 3 {
        return None;
    }
    let escaped = raw_query.replace('"', "\"\"");
    Some(format!("{{{cols}}} : \"{escaped}\""))
}

fn has_fts_filter(filter: &QueryFilter) -> bool {
    fts_trigram_column_expr("user_id user_name display_name", filter.user_query.trim()).is_some()
        || fts_trigram_column_expr(
            "raw_text translated_text spoken_text item_name reward_title recipient",
            filter.text_query.trim(),
        )
        .is_some()
}

fn is_summary_empty_for_kind_filter(kind_filter: &str) -> bool {
    matches!(
        kind_filter.trim().to_ascii_lowercase().as_str(),
        "chat" | "message" | "moderation" | "stt"
    )
}

fn compute_summary_locked(
    conn: &Connection,
    where_sql: &str,
    args: &[Value],
) -> Result<QuerySummary> {
    let mut summary = QuerySummary::default();
    let extra_cond = "kind NOT IN ('message', 'moderation', 'stt') AND kind != ''";
    let full_where = if where_sql.is_empty() {
        format!(" WHERE {extra_cond}")
    } else {
        format!("{where_sql} AND {extra_cond}")
    };

    let q = format!(
        "SELECT
            LOWER(kind),
            LOWER(platform),
            UPPER(TRIM(currency)),
            COUNT(*),
            COALESCE(SUM(amount), 0),
            COALESCE(SUM(CASE WHEN count > 0 THEN count ELSE 1 END), 0)
         FROM event_logs{full_where}
         GROUP BY LOWER(kind), LOWER(platform), UPPER(TRIM(currency));"
    );

    let mut stmt = conn.prepare(&q)?;
    let rows = stmt.query_map(params_from_iter(args.iter().cloned()), |r| {
        Ok((
            r.get::<_, String>(0)?,
            r.get::<_, String>(1)?,
            r.get::<_, String>(2)?,
            r.get::<_, i32>(3)?,
            r.get::<_, f64>(4)?,
            r.get::<_, i32>(5)?,
        ))
    })?;
    for row in rows {
        let (kind, platform, currency, row_count, sum_amount, sum_count) = row?;
        summary.accumulate_row(
            &kind, &platform, &currency, row_count, sum_amount, sum_count,
        );
    }
    Ok(summary)
}

fn summarize_entries_in_memory(entries: &[Entry]) -> QuerySummary {
    let mut summary = QuerySummary::default();
    for e in entries {
        summary.add_entry(e);
    }
    summary
}

fn bool_to_i64(v: bool) -> i64 {
    if v {
        1
    } else {
        0
    }
}
