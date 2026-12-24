//! Persistent SQLite store for global vars, session vars, user vars, permission groups,
//! quotes, reward redemption counters, and stream session metadata.
//!
//! Matches Go `internal/bot/store.go` SQLite schema byte-for-byte for full database interop.

use std::collections::HashSet;
use std::path::Path;
use std::sync::Arc;

use chrono::{DateTime, TimeZone, Utc};
use parking_lot::{Mutex, RwLock};
use reqwest::Url;
use rusqlite::{params, Connection, OptionalExtension};
use serde::{Deserialize, Serialize};
use tc_config::{format_bot_list, parse_bot_list};

use crate::error::{BotError, BotResult};

const META_KEY_SESSION_ID: &str = "session_id";
const META_KEY_SESSION_STARTED_AT: &str = "session_started_at";
const META_KEY_SESSION_LAST_ACTIVE: &str = "session_last_active_at";
const META_KEY_STREAM_LAST_LIVE: &str = "stream_last_live_at";
const META_KEY_STREAM_IDENTITY: &str = "stream_identity";

/// A persisted or ephemeral global bot variable.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct VarEntry {
    pub key: String,
    pub kind: String,
    pub value: String,
    pub updated_at: i64,
}

/// A per-user persisted bot variable.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct UserVarEntry {
    pub platform: String,
    pub user_id: String,
    pub key: String,
    pub kind: String,
    pub value: String,
    pub updated_at: i64,
}

/// A viewer belonging to a named bot permission group.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct GroupMember {
    pub group_name: String,
    pub platform: String,
    pub user_id: String,
    pub user_name: String,
}

/// A persisted stream quote stored in `bot_quotes`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct QuoteEntry {
    pub id: i32,
    pub platform: String,
    pub user_id: String,
    pub user_name: String,
    pub game_name: String,
    pub quote: String,
    pub timestamp: i64,
}

/// Per-user redemption count for a channel point reward.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct RewardUserCounter {
    pub user_id: String,
    pub user_login: String,
    pub user_name: String,
    pub count: i32,
    pub last_redeemed: i64,
}

/// Describes a mutation to a persistent or ephemeral global variable.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct GlobalVarChange {
    pub key: String,
    pub old_kind: String,
    pub old_value: String,
    pub has_old: bool,
    pub new_kind: String,
    pub new_value: String,
    pub deleted: bool,
    pub ephemeral: bool,
}

/// Metadata fields to update atomically alongside [`Store::reset_session_state`].
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SessionMetaUpdate {
    pub update_session_id: bool,
    pub session_id: i64,
    pub update_session_started_at: bool,
    pub session_started_at: Option<DateTime<Utc>>,
    pub update_session_last_active: bool,
    pub session_last_active: Option<DateTime<Utc>>,
    pub update_stream_last_live: bool,
    pub stream_last_live: Option<DateTime<Utc>>,
    pub update_stream_identity: bool,
    pub stream_identity: String,
}

type OnChangeFn = Arc<dyn Fn() + Send + Sync>;
type OnGlobalVarChangeFn = Arc<dyn Fn(GlobalVarChange) + Send + Sync>;

struct StoreCallbacks {
    closed: bool,
    on_change: Option<OnChangeFn>,
    on_global_var_change: Option<OnGlobalVarChangeFn>,
}

struct StoreInner {
    db: Mutex<Option<Connection>>,
    callbacks: RwLock<StoreCallbacks>,
}

/// Thread-safe SQLite store backing TownCrier bot state (`bot_state.db`).
/// Cloning `Store` shares the underlying SQLite connection handle.
#[derive(Clone)]
pub struct Store {
    inner: Arc<StoreInner>,
}

const SCHEMA_SQL: &str = r#"
CREATE TABLE IF NOT EXISTS global_vars (
	key TEXT PRIMARY KEY,
	kind TEXT NOT NULL DEFAULT 'string',
	value TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS session_vars (
	key TEXT PRIMARY KEY,
	kind TEXT NOT NULL DEFAULT 'string',
	value TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS bot_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS user_vars (
	platform TEXT NOT NULL,
	user_id TEXT NOT NULL,
	key TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'string',
	value TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (platform, user_id, key)
);
CREATE TABLE IF NOT EXISTS user_groups (
	group_name TEXT NOT NULL,
	platform TEXT NOT NULL,
	user_id TEXT NOT NULL,
	user_name TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (group_name, platform, user_id)
);
CREATE TABLE IF NOT EXISTS bot_groups (
	name TEXT PRIMARY KEY
);
CREATE TABLE IF NOT EXISTS bot_quotes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	platform TEXT NOT NULL DEFAULT 'twitch',
	user_id TEXT NOT NULL DEFAULT '',
	user_name TEXT NOT NULL DEFAULT '',
	game_name TEXT NOT NULL DEFAULT '',
	quote TEXT NOT NULL,
	created_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS reward_user_counters (
	reward_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	user_login TEXT NOT NULL DEFAULT '',
	user_name TEXT NOT NULL DEFAULT '',
	count INTEGER NOT NULL DEFAULT 0,
	last_redeemed INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (reward_id, user_id)
);"#;

impl Store {
    /// Opens (or creates) `bot_state.db` at `db_path`, or `":memory:"` for in-memory operation.
    pub fn open(db_path: &str) -> BotResult<Self> {
        let path = db_path.trim();
        if path.is_empty() {
            return Err(BotError::InvalidInput(
                "bot store dbPath cannot be empty".to_string(),
            ));
        }

        #[cfg(test)]
        if path != ":memory:" {
            let temp_dir = std::env::temp_dir();
            if !tc_netguard::is_subpath(&temp_dir, Path::new(path)) {
                return Err(BotError::Security(format!(
                    "refusing to open bot_state db outside temp dir during unit tests: {path}"
                )));
            }
        }

        let conn = if path == ":memory:" {
            Connection::open_in_memory()?
        } else {
            if let Some(parent) = Path::new(path).parent() {
                if !parent.as_os_str().is_empty() {
                    std::fs::create_dir_all(parent)?;
                }
            }
            Connection::open(path)?
        };

        conn.execute_batch("PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;")?;
        conn.execute_batch(SCHEMA_SQL)?;

        Ok(Self {
            inner: Arc::new(StoreInner {
                db: Mutex::new(Some(conn)),
                callbacks: RwLock::new(StoreCallbacks {
                    closed: false,
                    on_change: None,
                    on_global_var_change: None,
                }),
            }),
        })
    }

    /// Registers a callback invoked (outside locks) whenever a variable changes.
    pub fn set_on_change(&self, cb: OnChangeFn) {
        self.inner.callbacks.write().on_change = Some(cb);
    }

    /// Registers a callback invoked (outside locks) whenever a global or session variable changes.
    pub fn set_on_global_var_change(&self, cb: OnGlobalVarChangeFn) {
        self.inner.callbacks.write().on_global_var_change = Some(cb);
    }

    fn notify_change(&self) {
        let cb = {
            let c = self.inner.callbacks.read();
            if c.closed {
                None
            } else {
                c.on_change.clone()
            }
        };
        if let Some(f) = cb {
            f();
        }
    }

    fn notify_global_var_change(&self, ch: GlobalVarChange) {
        let cb = {
            let c = self.inner.callbacks.read();
            if c.closed {
                None
            } else {
                c.on_global_var_change.clone()
            }
        };
        if let Some(f) = cb {
            f(ch);
        }
    }

    /// Closes the underlying SQLite connection and suppresses further change notifications.
    pub fn close(&self) -> BotResult<()> {
        {
            let mut c = self.inner.callbacks.write();
            if c.closed {
                return Ok(());
            }
            c.closed = true;
            c.on_change = None;
            c.on_global_var_change = None;
        }
        let conn = self.inner.db.lock().take();
        if let Some(c) = conn {
            c.close().map_err(|(_, e)| BotError::Sqlite(e))?;
        }
        Ok(())
    }

    fn get_meta(&self, key: &str) -> String {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return String::new();
        };
        conn.query_row(
            "SELECT value FROM bot_meta WHERE key = ?1",
            params![key],
            |row| row.get::<_, String>(0),
        )
        .unwrap_or_default()
    }

    fn set_meta(&self, key: &str, val: &str) -> BotResult<()> {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Err(BotError::Closed("bot store is closed".to_string()));
        };
        set_meta_exec(conn, key, val)
    }

    fn get_meta_time(&self, key: &str) -> Option<DateTime<Utc>> {
        let raw = self.get_meta(key);
        let ms: i64 = raw.trim().parse().ok()?;
        if ms <= 0 {
            return None;
        }
        Utc.timestamp_millis_opt(ms).single()
    }

    fn set_meta_time(&self, key: &str, t: Option<DateTime<Utc>>) -> BotResult<()> {
        match t {
            None => self.set_meta(key, ""),
            Some(dt) => self.set_meta(key, &dt.timestamp_millis().to_string()),
        }
    }

    /// Returns the currently bound stream session ID, or `0` if unbound.
    pub fn session_id(&self) -> i64 {
        self.get_meta(META_KEY_SESSION_ID)
            .trim()
            .parse::<i64>()
            .ok()
            .filter(|&id| id > 0)
            .unwrap_or(0)
    }

    /// Binds persisted session variables to `id` (or clears the binding when `id <= 0`).
    pub fn set_session_id(&self, id: i64) -> BotResult<()> {
        if id <= 0 {
            self.set_meta(META_KEY_SESSION_ID, "")
        } else {
            self.set_meta(META_KEY_SESSION_ID, &id.to_string())
        }
    }

    pub fn session_started_at(&self) -> Option<DateTime<Utc>> {
        self.get_meta_time(META_KEY_SESSION_STARTED_AT)
    }

    pub fn set_session_started_at(&self, t: Option<DateTime<Utc>>) -> BotResult<()> {
        self.set_meta_time(META_KEY_SESSION_STARTED_AT, t)
    }

    pub fn session_last_active(&self) -> Option<DateTime<Utc>> {
        self.get_meta_time(META_KEY_SESSION_LAST_ACTIVE)
    }

    pub fn set_session_last_active(&self, t: Option<DateTime<Utc>>) -> BotResult<()> {
        self.set_meta_time(META_KEY_SESSION_LAST_ACTIVE, t)
    }

    pub fn stream_last_live(&self) -> Option<DateTime<Utc>> {
        self.get_meta_time(META_KEY_STREAM_LAST_LIVE)
    }

    pub fn set_stream_last_live(&self, t: Option<DateTime<Utc>>) -> BotResult<()> {
        self.set_meta_time(META_KEY_STREAM_LAST_LIVE, t)
    }

    pub fn stream_identity(&self) -> String {
        self.get_meta(META_KEY_STREAM_IDENTITY).trim().to_string()
    }

    pub fn set_stream_identity(&self, ident: &str) -> BotResult<()> {
        let merged = merge_stream_identities("", &[ident]);
        self.set_meta(META_KEY_STREAM_IDENTITY, &merged)
    }

    pub fn add_stream_identity(&self, platform: &str, channel: &str) -> BotResult<()> {
        let tok = normalize_stream_identity(platform, channel);
        if tok.is_empty() {
            return Ok(());
        }
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Err(BotError::Closed("bot store is closed".to_string()));
        };
        let existing: String = conn
            .query_row(
                "SELECT value FROM bot_meta WHERE key = ?1",
                params![META_KEY_STREAM_IDENTITY],
                |row| row.get(0),
            )
            .unwrap_or_default();
        let merged = merge_stream_identities(&existing, &[tok.as_str()]);
        set_meta_exec(conn, META_KEY_STREAM_IDENTITY, &merged)
    }

    /// Retrieves a persistent global or session-scoped variable.
    pub fn get_global_var(&self, key: &str, ephemeral: bool) -> Option<VarEntry> {
        let clean = key.trim();
        if clean.is_empty() {
            return None;
        }
        let guard = self.inner.db.lock();
        let conn = guard.as_ref()?;
        let sql = if ephemeral {
            "SELECT key, kind, value, updated_at FROM session_vars WHERE key = ?1"
        } else {
            "SELECT key, kind, value, updated_at FROM global_vars WHERE key = ?1"
        };
        conn.query_row(sql, params![clean], |row| {
            Ok(VarEntry {
                key: row.get(0)?,
                kind: row.get(1)?,
                value: row.get(2)?,
                updated_at: row.get(3)?,
            })
        })
        .ok()
    }

    /// Stores a persistent global or session-scoped variable.
    pub fn set_global_var(
        &self,
        key: &str,
        kind: &str,
        val: &str,
        ephemeral: bool,
    ) -> BotResult<()> {
        let clean = key.trim();
        if clean.is_empty() {
            return Err(BotError::InvalidInput(
                "global variable key cannot be empty".to_string(),
            ));
        }
        let k = normalize_kind(kind);
        let stored_val = if k == "list" {
            format_bot_list(&parse_bot_list(val))
        } else {
            val.to_string()
        };
        let now_dt = Utc::now();
        let now = now_dt.timestamp();

        let (select_sql, upsert_sql) = if ephemeral {
            (
                "SELECT kind, value FROM session_vars WHERE key = ?1",
                "INSERT INTO session_vars(key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4)
                 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at",
            )
        } else {
            (
                "SELECT kind, value FROM global_vars WHERE key = ?1",
                "INSERT INTO global_vars(key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4)
                 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at",
            )
        };

        let (old_kind, old_value, has_old) = {
            let mut guard = self.inner.db.lock();
            let Some(conn) = guard.as_mut() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            if ephemeral {
                let tx = conn.transaction()?;
                let prev: Option<(String, String)> = tx
                    .query_row(select_sql, params![clean], |r| Ok((r.get(0)?, r.get(1)?)))
                    .optional()?;
                tx.execute(upsert_sql, params![clean, k, &stored_val, now])?;
                set_meta_time_exec(&tx, META_KEY_SESSION_LAST_ACTIVE, Some(now_dt))?;
                tx.commit()?;
                match prev {
                    Some((pk, pv)) => (pk, pv, true),
                    None => (String::new(), String::new(), false),
                }
            } else {
                let prev: Option<(String, String)> = conn
                    .query_row(select_sql, params![clean], |r| Ok((r.get(0)?, r.get(1)?)))
                    .optional()?;
                conn.execute(upsert_sql, params![clean, k, &stored_val, now])?;
                match prev {
                    Some((pk, pv)) => (pk, pv, true),
                    None => (String::new(), String::new(), false),
                }
            }
        };

        self.notify_change();
        self.notify_global_var_change(GlobalVarChange {
            key: clean.to_string(),
            old_kind,
            old_value,
            has_old,
            new_kind: k.to_string(),
            new_value: stored_val,
            deleted: false,
            ephemeral,
        });
        Ok(())
    }

    /// Seeds a persistent global or session-scoped variable only if absent.
    pub fn set_global_var_if_absent(
        &self,
        key: &str,
        kind: &str,
        val: &str,
        ephemeral: bool,
    ) -> BotResult<()> {
        let clean = key.trim();
        if clean.is_empty() {
            return Err(BotError::InvalidInput(
                "global variable key cannot be empty".to_string(),
            ));
        }
        let k = normalize_kind(kind);
        let stored_val = if k == "list" {
            format_bot_list(&parse_bot_list(val))
        } else {
            val.to_string()
        };
        let now = Utc::now().timestamp();
        let sql = if ephemeral {
            "INSERT OR IGNORE INTO session_vars(key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4)"
        } else {
            "INSERT OR IGNORE INTO global_vars(key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4)"
        };

        let inserted = {
            let guard = self.inner.db.lock();
            let Some(conn) = guard.as_ref() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            conn.execute(sql, params![clean, k, &stored_val, now])? > 0
        };
        if inserted {
            self.notify_change();
            self.notify_global_var_change(GlobalVarChange {
                key: clean.to_string(),
                new_kind: k.to_string(),
                new_value: stored_val,
                ephemeral,
                ..Default::default()
            });
        }
        Ok(())
    }

    /// Removes all persisted session-scoped variables.
    pub fn clear_ephemeral_vars(&self) {
        let _ = self.clear_ephemeral_vars_with_error();
    }

    /// Removes all persisted session-scoped variables and returns any SQLite error.
    pub fn clear_ephemeral_vars_with_error(&self) -> BotResult<()> {
        let had = {
            let guard = self.inner.db.lock();
            let Some(conn) = guard.as_ref() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            conn.execute("DELETE FROM session_vars", [])? > 0
        };
        if had {
            self.notify_change();
        }
        Ok(())
    }

    /// Atomically clears all session variables, seeds defaults, and commits requested metadata updates.
    pub fn reset_session_state(
        &self,
        defaults: &[VarEntry],
        meta: Option<&SessionMetaUpdate>,
    ) -> BotResult<()> {
        let now = Utc::now().timestamp();
        let mut had_deleted = false;
        let mut changes = Vec::new();

        {
            let mut guard = self.inner.db.lock();
            let Some(conn) = guard.as_mut() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            let tx = conn.transaction()?;
            if tx.execute("DELETE FROM session_vars", [])? > 0 {
                had_deleted = true;
            }
            for def in defaults {
                let clean = def.key.trim();
                if clean.is_empty() {
                    continue;
                }
                let k = normalize_kind(&def.kind);
                let val = if k == "list" {
                    format_bot_list(&parse_bot_list(&def.value))
                } else {
                    def.value.clone()
                };
                tx.execute(
                    "INSERT OR REPLACE INTO session_vars(key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4)",
                    params![clean, k, &val, now],
                )?;
                changes.push(GlobalVarChange {
                    key: clean.to_string(),
                    new_kind: k.to_string(),
                    new_value: val,
                    ephemeral: true,
                    ..Default::default()
                });
            }
            if let Some(m) = meta {
                if m.update_session_id {
                    let sid = if m.session_id > 0 {
                        m.session_id.to_string()
                    } else {
                        String::new()
                    };
                    set_meta_exec(&tx, META_KEY_SESSION_ID, &sid)?;
                }
                if m.update_session_started_at {
                    set_meta_time_exec(&tx, META_KEY_SESSION_STARTED_AT, m.session_started_at)?;
                }
                if m.update_session_last_active {
                    set_meta_time_exec(&tx, META_KEY_SESSION_LAST_ACTIVE, m.session_last_active)?;
                }
                if m.update_stream_last_live {
                    set_meta_time_exec(&tx, META_KEY_STREAM_LAST_LIVE, m.stream_last_live)?;
                }
                if m.update_stream_identity {
                    let merged = merge_stream_identities("", &[m.stream_identity.as_str()]);
                    set_meta_exec(&tx, META_KEY_STREAM_IDENTITY, &merged)?;
                }
            }
            tx.commit()?;
        }

        if had_deleted || !changes.is_empty() {
            self.notify_change();
        }
        for ch in changes {
            self.notify_global_var_change(ch);
        }
        Ok(())
    }

    /// Removes a persistent global or session-scoped variable.
    pub fn delete_global_var(&self, key: &str, ephemeral: bool) -> BotResult<()> {
        let clean = key.trim();
        if clean.is_empty() {
            return Ok(());
        }
        let now_dt = Utc::now();
        let (select_sql, delete_sql) = if ephemeral {
            (
                "SELECT kind, value FROM session_vars WHERE key = ?1",
                "DELETE FROM session_vars WHERE key = ?1",
            )
        } else {
            (
                "SELECT kind, value FROM global_vars WHERE key = ?1",
                "DELETE FROM global_vars WHERE key = ?1",
            )
        };

        let (prev, deleted) = {
            let mut guard = self.inner.db.lock();
            let Some(conn) = guard.as_mut() else {
                return Ok(());
            };
            if ephemeral {
                let tx = conn.transaction()?;
                let prev: Option<(String, String)> = tx
                    .query_row(select_sql, params![clean], |r| Ok((r.get(0)?, r.get(1)?)))
                    .optional()?;
                let deleted = tx.execute(delete_sql, params![clean])? > 0;
                if deleted {
                    set_meta_time_exec(&tx, META_KEY_SESSION_LAST_ACTIVE, Some(now_dt))?;
                }
                tx.commit()?;
                (prev, deleted)
            } else {
                let prev: Option<(String, String)> = conn
                    .query_row(select_sql, params![clean], |r| Ok((r.get(0)?, r.get(1)?)))
                    .optional()?;
                let deleted = conn.execute(delete_sql, params![clean])? > 0;
                (prev, deleted)
            }
        };

        if deleted {
            self.notify_change();
            let (old_kind, old_value, has_old) = match prev {
                Some((k, v)) => (k, v, true),
                None => (String::new(), String::new(), false),
            };
            self.notify_global_var_change(GlobalVarChange {
                key: clean.to_string(),
                old_kind,
                old_value,
                has_old,
                deleted: true,
                ephemeral,
                ..Default::default()
            });
        }
        Ok(())
    }

    /// Atomically adds `delta` to a persistent global or session-scoped variable.
    pub fn increment_global_var(&self, key: &str, delta: f64, ephemeral: bool) -> BotResult<f64> {
        let clean = key.trim();
        if clean.is_empty() {
            return Err(BotError::InvalidInput(
                "global variable key cannot be empty".to_string(),
            ));
        }
        let now_dt = Utc::now();
        let now = now_dt.timestamp();
        let (select_sql, upsert_sql) = if ephemeral {
            (
                "SELECT value, kind FROM session_vars WHERE key = ?1",
                "INSERT INTO session_vars(key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4)
                 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at",
            )
        } else {
            (
                "SELECT value, kind FROM global_vars WHERE key = ?1",
                "INSERT INTO global_vars(key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4)
                 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at",
            )
        };

        let (val, change) = {
            let mut guard = self.inner.db.lock();
            let Some(conn) = guard.as_mut() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            let run = |c: &Connection| -> BotResult<(f64, GlobalVarChange)> {
                let prev: Option<(String, String)> = c
                    .query_row(select_sql, params![clean], |r| Ok((r.get(0)?, r.get(1)?)))
                    .optional()?;
                let (raw_val, raw_kind, has_old) = match prev {
                    Some((v, k)) => (v, k, true),
                    None => (String::new(), String::new(), false),
                };
                let v = parse_num_or_zero(&raw_val) + delta;
                let (kind, formatted) = format_inc_number(v, &raw_kind, delta);
                c.execute(upsert_sql, params![clean, kind, &formatted, now])?;
                if ephemeral {
                    set_meta_time_exec(c, META_KEY_SESSION_LAST_ACTIVE, Some(now_dt))?;
                }
                Ok((
                    v,
                    GlobalVarChange {
                        key: clean.to_string(),
                        old_kind: raw_kind,
                        old_value: raw_val,
                        has_old,
                        new_kind: kind.to_string(),
                        new_value: formatted,
                        deleted: false,
                        ephemeral,
                    },
                ))
            };
            if ephemeral {
                let tx = conn.transaction()?;
                let res = run(&tx)?;
                tx.commit()?;
                res
            } else {
                run(conn)?
            }
        };

        self.notify_change();
        self.notify_global_var_change(change);
        Ok(val)
    }

    /// Atomically applies a list operation (`list_add_unique`, `list_append`, `list_remove`,
    /// `list_clear`) to a persistent global or session-scoped variable.
    pub fn mutate_global_list_var(
        &self,
        key: &str,
        op: &str,
        item: &str,
        case_insensitive: bool,
        ephemeral: bool,
    ) -> BotResult<Vec<String>> {
        let clean = key.trim();
        if clean.is_empty() {
            return Err(BotError::InvalidInput(
                "global variable key cannot be empty".to_string(),
            ));
        }
        let now_dt = Utc::now();
        let now = now_dt.timestamp();
        let (select_sql, upsert_sql) = if ephemeral {
            (
                "SELECT value, kind FROM session_vars WHERE key = ?1",
                "INSERT INTO session_vars(key, kind, value, updated_at) VALUES (?1, 'list', ?2, ?3)
                 ON CONFLICT(key) DO UPDATE SET kind='list', value=excluded.value, updated_at=excluded.updated_at",
            )
        } else {
            (
                "SELECT value, kind FROM global_vars WHERE key = ?1",
                "INSERT INTO global_vars(key, kind, value, updated_at) VALUES (?1, 'list', ?2, ?3)
                 ON CONFLICT(key) DO UPDATE SET kind='list', value=excluded.value, updated_at=excluded.updated_at",
            )
        };

        let (next, change) = {
            let mut guard = self.inner.db.lock();
            let Some(conn) = guard.as_mut() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            let run = |c: &Connection| -> BotResult<(Vec<String>, GlobalVarChange)> {
                let prev: Option<(String, String)> = c
                    .query_row(select_sql, params![clean], |r| Ok((r.get(0)?, r.get(1)?)))
                    .optional()?;
                let (raw_val, raw_kind, has_old) = match prev {
                    Some((v, k)) => (v, k, true),
                    None => (String::new(), String::new(), false),
                };
                let items =
                    mutate_list_items(&parse_bot_list(&raw_val), op, item, case_insensitive);
                let formatted = format_bot_list(&items);
                c.execute(upsert_sql, params![clean, &formatted, now])?;
                if ephemeral {
                    set_meta_time_exec(c, META_KEY_SESSION_LAST_ACTIVE, Some(now_dt))?;
                }
                Ok((
                    items,
                    GlobalVarChange {
                        key: clean.to_string(),
                        old_kind: raw_kind,
                        old_value: raw_val,
                        has_old,
                        new_kind: "list".to_string(),
                        new_value: formatted,
                        deleted: false,
                        ephemeral,
                    },
                ))
            };
            if ephemeral {
                let tx = conn.transaction()?;
                let res = run(&tx)?;
                tx.commit()?;
                res
            } else {
                run(conn)?
            }
        };

        self.notify_change();
        self.notify_global_var_change(change);
        Ok(next)
    }

    /// Atomically applies a list operation to a per-user persisted variable.
    pub fn mutate_user_list_var(
        &self,
        platform: &str,
        user_id: &str,
        key: &str,
        op: &str,
        item: &str,
        case_insensitive: bool,
    ) -> BotResult<Vec<String>> {
        let p = platform.trim().to_ascii_lowercase();
        let uid = user_id.trim();
        let k = key.trim();
        if p.is_empty() || uid.is_empty() || k.is_empty() {
            return Err(BotError::InvalidInput(
                "platform, userID, and key are required for user variables".to_string(),
            ));
        }
        let now = Utc::now().timestamp();
        let next = {
            let guard = self.inner.db.lock();
            let Some(conn) = guard.as_ref() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            let raw_val: String = conn
                .query_row(
                    "SELECT value FROM user_vars WHERE platform = ?1 AND user_id = ?2 AND key = ?3",
                    params![&p, uid, k],
                    |r| r.get(0),
                )
                .optional()?
                .unwrap_or_default();
            let items = mutate_list_items(&parse_bot_list(&raw_val), op, item, case_insensitive);
            let formatted = format_bot_list(&items);
            conn.execute(
                "INSERT INTO user_vars(platform, user_id, key, kind, value, updated_at) VALUES (?1, ?2, ?3, 'list', ?4, ?5)
                 ON CONFLICT(platform, user_id, key) DO UPDATE SET kind='list', value=excluded.value, updated_at=excluded.updated_at",
                params![&p, uid, k, &formatted, now],
            )?;
            items
        };
        self.notify_change();
        Ok(next)
    }

    /// Lists all persistent global or session-scoped variables sorted by key.
    pub fn list_global_vars(&self, ephemeral: bool) -> Vec<VarEntry> {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Vec::new();
        };
        let sql = if ephemeral {
            "SELECT key, kind, value, updated_at FROM session_vars ORDER BY key ASC"
        } else {
            "SELECT key, kind, value, updated_at FROM global_vars ORDER BY key ASC"
        };
        let Ok(mut stmt) = conn.prepare(sql) else {
            return Vec::new();
        };
        let Ok(rows) = stmt.query_map([], |row| {
            Ok(VarEntry {
                key: row.get(0)?,
                kind: row.get(1)?,
                value: row.get(2)?,
                updated_at: row.get(3)?,
            })
        }) else {
            return Vec::new();
        };
        rows.filter_map(Result::ok).collect()
    }

    /// Retrieves a persisted per-user variable.
    pub fn get_user_var(&self, platform: &str, user_id: &str, key: &str) -> Option<UserVarEntry> {
        let p = platform.trim().to_ascii_lowercase();
        let uid = user_id.trim();
        let k = key.trim();
        if p.is_empty() || uid.is_empty() || k.is_empty() {
            return None;
        }
        let guard = self.inner.db.lock();
        let conn = guard.as_ref()?;
        conn.query_row(
            "SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE platform = ?1 AND user_id = ?2 AND key = ?3",
            params![&p, uid, k],
            |row| {
                Ok(UserVarEntry {
                    platform: row.get(0)?,
                    user_id: row.get(1)?,
                    key: row.get(2)?,
                    kind: row.get(3)?,
                    value: row.get(4)?,
                    updated_at: row.get(5)?,
                })
            },
        )
        .ok()
    }

    /// Persists a per-user variable.
    pub fn set_user_var(
        &self,
        platform: &str,
        user_id: &str,
        key: &str,
        kind: &str,
        val: &str,
    ) -> BotResult<()> {
        let p = platform.trim().to_ascii_lowercase();
        let uid = user_id.trim();
        let k = key.trim();
        if p.is_empty() || uid.is_empty() || k.is_empty() {
            return Err(BotError::InvalidInput(
                "platform, userID, and key are required for user variables".to_string(),
            ));
        }
        let now = Utc::now().timestamp();
        let norm_kind = normalize_kind(kind);
        let stored_val = if norm_kind == "list" {
            format_bot_list(&parse_bot_list(val))
        } else {
            val.to_string()
        };
        {
            let guard = self.inner.db.lock();
            let Some(conn) = guard.as_ref() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            conn.execute(
                "INSERT INTO user_vars(platform, user_id, key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6)
                 ON CONFLICT(platform, user_id, key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at",
                params![&p, uid, k, norm_kind, &stored_val, now],
            )?;
        }
        self.notify_change();
        Ok(())
    }

    /// Removes a persisted per-user variable.
    pub fn delete_user_var(&self, platform: &str, user_id: &str, key: &str) -> BotResult<()> {
        let p = platform.trim().to_ascii_lowercase();
        let uid = user_id.trim();
        let k = key.trim();
        if p.is_empty() || uid.is_empty() || k.is_empty() {
            return Ok(());
        }
        let deleted = {
            let guard = self.inner.db.lock();
            let Some(conn) = guard.as_ref() else {
                return Ok(());
            };
            conn.execute(
                "DELETE FROM user_vars WHERE platform = ?1 AND user_id = ?2 AND key = ?3",
                params![&p, uid, k],
            )? > 0
        };
        if deleted {
            self.notify_change();
        }
        Ok(())
    }

    /// Atomically adds `delta` to a per-user variable.
    pub fn increment_user_var(
        &self,
        platform: &str,
        user_id: &str,
        key: &str,
        delta: f64,
    ) -> BotResult<f64> {
        let p = platform.trim().to_ascii_lowercase();
        let uid = user_id.trim();
        let k = key.trim();
        if p.is_empty() || uid.is_empty() || k.is_empty() {
            return Err(BotError::InvalidInput(
                "platform, userID, and key are required for user variables".to_string(),
            ));
        }
        let now = Utc::now().timestamp();
        let val = {
            let guard = self.inner.db.lock();
            let Some(conn) = guard.as_ref() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            let prev: Option<(String, String)> = conn
                .query_row(
                    "SELECT value, kind FROM user_vars WHERE platform = ?1 AND user_id = ?2 AND key = ?3",
                    params![&p, uid, k],
                    |r| Ok((r.get(0)?, r.get(1)?)),
                )
                .optional()?;
            let (raw_val, raw_kind) = prev.unwrap_or_default();
            let v = parse_num_or_zero(&raw_val) + delta;
            let (kind, formatted) = format_inc_number(v, &raw_kind, delta);
            conn.execute(
                "INSERT INTO user_vars(platform, user_id, key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6)
                 ON CONFLICT(platform, user_id, key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at",
                params![&p, uid, k, kind, &formatted, now],
            )?;
            v
        };
        self.notify_change();
        Ok(val)
    }

    /// Lists user variables optionally filtered by `platform` and `user_id`.
    pub fn list_user_vars(&self, platform: &str, user_id: &str) -> Vec<UserVarEntry> {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Vec::new();
        };
        let p = platform.trim().to_ascii_lowercase();
        let uid = user_id.trim();
        let map_row = |row: &rusqlite::Row<'_>| {
            Ok(UserVarEntry {
                platform: row.get(0)?,
                user_id: row.get(1)?,
                key: row.get(2)?,
                kind: row.get(3)?,
                value: row.get(4)?,
                updated_at: row.get(5)?,
            })
        };
        if !p.is_empty() && !uid.is_empty() {
            let Ok(mut stmt) = conn.prepare(
                "SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE platform = ?1 AND user_id = ?2 ORDER BY key ASC",
            ) else {
                return Vec::new();
            };
            let Ok(rows) = stmt.query_map(params![&p, uid], map_row) else {
                return Vec::new();
            };
            rows.filter_map(Result::ok).collect()
        } else {
            let Ok(mut stmt) = conn.prepare(
                "SELECT platform, user_id, key, kind, value, updated_at FROM user_vars ORDER BY platform ASC, user_id ASC, key ASC",
            ) else {
                return Vec::new();
            };
            let Ok(rows) = stmt.query_map([], map_row) else {
                return Vec::new();
            };
            rows.filter_map(Result::ok).collect()
        }
    }

    /// Lists persisted user variables filtered by optional `platform` and exact `key`.
    pub fn list_user_vars_by_key(&self, platform: &str, key: &str) -> Vec<UserVarEntry> {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Vec::new();
        };
        let p = platform.trim().to_ascii_lowercase();
        let k = key.trim();
        let map_row = |row: &rusqlite::Row<'_>| {
            Ok(UserVarEntry {
                platform: row.get(0)?,
                user_id: row.get(1)?,
                key: row.get(2)?,
                kind: row.get(3)?,
                value: row.get(4)?,
                updated_at: row.get(5)?,
            })
        };
        match (!p.is_empty(), !k.is_empty()) {
            (true, true) => {
                let Ok(mut stmt) = conn.prepare(
                    "SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE platform = ?1 AND key = ?2 ORDER BY user_id ASC",
                ) else {
                    return Vec::new();
                };
                let Ok(rows) = stmt.query_map(params![&p, k], map_row) else {
                    return Vec::new();
                };
                rows.filter_map(Result::ok).collect()
            }
            (true, false) => {
                let Ok(mut stmt) = conn.prepare(
                    "SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE platform = ?1 ORDER BY user_id ASC, key ASC",
                ) else {
                    return Vec::new();
                };
                let Ok(rows) = stmt.query_map(params![&p], map_row) else {
                    return Vec::new();
                };
                rows.filter_map(Result::ok).collect()
            }
            (false, true) => {
                let Ok(mut stmt) = conn.prepare(
                    "SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE key = ?1 ORDER BY platform ASC, user_id ASC",
                ) else {
                    return Vec::new();
                };
                let Ok(rows) = stmt.query_map(params![k], map_row) else {
                    return Vec::new();
                };
                rows.filter_map(Result::ok).collect()
            }
            (false, false) => {
                let Ok(mut stmt) = conn.prepare(
                    "SELECT platform, user_id, key, kind, value, updated_at FROM user_vars ORDER BY platform ASC, user_id ASC, key ASC",
                ) else {
                    return Vec::new();
                };
                let Ok(rows) = stmt.query_map([], map_row) else {
                    return Vec::new();
                };
                rows.filter_map(Result::ok).collect()
            }
        }
    }

    /// Deletes persisted user variables matching `key` (and optional `platform`).
    pub fn delete_all_user_vars_by_key(&self, platform: &str, key: &str) -> BotResult<()> {
        let p = platform.trim().to_ascii_lowercase();
        let k = key.trim();
        if k.is_empty() {
            return Err(BotError::InvalidInput(
                "key is required to delete user variables".to_string(),
            ));
        }
        let deleted = {
            let guard = self.inner.db.lock();
            let Some(conn) = guard.as_ref() else {
                return Ok(());
            };
            let n = if !p.is_empty() {
                conn.execute(
                    "DELETE FROM user_vars WHERE platform = ?1 AND key = ?2",
                    params![&p, k],
                )?
            } else {
                conn.execute("DELETE FROM user_vars WHERE key = ?1", params![k])?
            };
            n > 0
        };
        if deleted {
            self.notify_change();
        }
        Ok(())
    }

    pub fn add_group(&self, group_name: &str) -> BotResult<()> {
        let g = group_name.trim();
        if g.is_empty() {
            return Err(BotError::InvalidInput(
                "groupName cannot be empty".to_string(),
            ));
        }
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Err(BotError::Closed("bot store is closed".to_string()));
        };
        let existing: i64 = conn.query_row(
            "SELECT COUNT(1) FROM bot_groups WHERE LOWER(name) = LOWER(?1)",
            params![g],
            |r| r.get(0),
        )?;
        if existing > 0 {
            return Ok(());
        }
        conn.execute(
            "INSERT OR IGNORE INTO bot_groups(name) VALUES (?1)",
            params![g],
        )?;
        Ok(())
    }

    pub fn delete_group(&self, group_name: &str) -> BotResult<()> {
        let g = group_name.trim();
        if g.is_empty() {
            return Ok(());
        }
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Ok(());
        };
        conn.execute(
            "DELETE FROM user_groups WHERE LOWER(group_name) = LOWER(?1)",
            params![g],
        )?;
        conn.execute(
            "DELETE FROM bot_groups WHERE LOWER(name) = LOWER(?1)",
            params![g],
        )?;
        Ok(())
    }

    pub fn clear_group(&self, group_name: &str) -> BotResult<()> {
        let g = group_name.trim();
        if g.is_empty() {
            return Ok(());
        }
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Ok(());
        };
        conn.execute(
            "DELETE FROM user_groups WHERE LOWER(group_name) = LOWER(?1)",
            params![g],
        )?;
        Ok(())
    }

    pub fn group_exists(&self, group_name: &str) -> bool {
        let g = group_name.trim();
        if g.is_empty() {
            return false;
        }
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return false;
        };
        let c1: i64 = conn
            .query_row(
                "SELECT COUNT(1) FROM bot_groups WHERE LOWER(name) = LOWER(?1)",
                params![g],
                |r| r.get(0),
            )
            .unwrap_or(0);
        if c1 > 0 {
            return true;
        }
        let c2: i64 = conn
            .query_row(
                "SELECT COUNT(1) FROM user_groups WHERE LOWER(group_name) = LOWER(?1)",
                params![g],
                |r| r.get(0),
            )
            .unwrap_or(0);
        c2 > 0
    }

    pub fn add_user_to_group(
        &self,
        group_name: &str,
        platform: &str,
        user_id: &str,
        user_name: &str,
    ) -> BotResult<()> {
        let g = group_name.trim();
        let p = platform.trim().to_ascii_lowercase();
        let uid = user_id.trim();
        if g.is_empty() || p.is_empty() || uid.is_empty() {
            return Err(BotError::InvalidInput(
                "groupName, platform, and userID are required".to_string(),
            ));
        }
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Err(BotError::Closed("bot store is closed".to_string()));
        };
        let existing: i64 = conn
            .query_row(
                "SELECT COUNT(1) FROM bot_groups WHERE LOWER(name) = LOWER(?1)",
                params![g],
                |r| r.get(0),
            )
            .unwrap_or(0);
        if existing == 0 {
            let _ = conn.execute(
                "INSERT OR IGNORE INTO bot_groups(name) VALUES (?1)",
                params![g],
            );
        }
        conn.execute(
            "INSERT INTO user_groups(group_name, platform, user_id, user_name) VALUES (?1, ?2, ?3, ?4)
             ON CONFLICT(group_name, platform, user_id) DO UPDATE SET user_name=excluded.user_name",
            params![g, &p, uid, user_name.trim()],
        )?;
        Ok(())
    }

    pub fn remove_user_from_group(
        &self,
        group_name: &str,
        platform: &str,
        user_id: &str,
    ) -> BotResult<()> {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Ok(());
        };
        conn.execute(
            "DELETE FROM user_groups WHERE LOWER(group_name) = LOWER(?1) AND platform = ?2 AND user_id = ?3",
            params![group_name.trim(), platform.trim().to_ascii_lowercase(), user_id.trim()],
        )?;
        Ok(())
    }

    pub fn remove_user_from_group_by_name(
        &self,
        group_name: &str,
        platform: &str,
        user_name: &str,
    ) -> BotResult<()> {
        let g = group_name.trim();
        let p = platform.trim().to_ascii_lowercase();
        let u = user_name.trim();
        if g.is_empty() || p.is_empty() || u.is_empty() {
            return Ok(());
        }
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Ok(());
        };
        conn.execute(
            "DELETE FROM user_groups WHERE LOWER(group_name) = LOWER(?1) AND platform = ?2 AND (LOWER(user_name) = LOWER(?3) OR LOWER(user_id) = LOWER(?3))",
            params![g, &p, u],
        )?;
        Ok(())
    }

    pub fn is_user_in_group(&self, group_name: &str, platform: &str, user_id: &str) -> bool {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return false;
        };
        conn.query_row(
            "SELECT COUNT(1) FROM user_groups WHERE LOWER(group_name) = LOWER(?1) AND platform = ?2 AND user_id = ?3",
            params![group_name.trim(), platform.trim().to_ascii_lowercase(), user_id.trim()],
            |r| r.get::<_, i64>(0),
        )
        .unwrap_or(0)
            > 0
    }

    pub fn is_user_in_group_by_name(
        &self,
        group_name: &str,
        platform: &str,
        user_name: &str,
    ) -> bool {
        let g = group_name.trim();
        let p = platform.trim().to_ascii_lowercase();
        let u = user_name.trim();
        if g.is_empty() || p.is_empty() || u.is_empty() {
            return false;
        }
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return false;
        };
        conn.query_row(
            "SELECT COUNT(1) FROM user_groups WHERE LOWER(group_name) = LOWER(?1) AND platform = ?2 AND (LOWER(user_name) = LOWER(?3) OR LOWER(user_id) = LOWER(?3))",
            params![g, &p, u],
            |r| r.get::<_, i64>(0),
        )
        .unwrap_or(0)
            > 0
    }

    pub fn user_groups(&self, platform: &str, user_id: &str) -> Vec<String> {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Vec::new();
        };
        let Ok(mut stmt) = conn.prepare(
            "SELECT group_name FROM user_groups WHERE platform = ?1 AND user_id = ?2 ORDER BY group_name ASC",
        ) else {
            return Vec::new();
        };
        let Ok(rows) = stmt.query_map(
            params![platform.trim().to_ascii_lowercase(), user_id.trim()],
            |r| r.get::<_, String>(0),
        ) else {
            return Vec::new();
        };
        rows.filter_map(Result::ok).collect()
    }

    pub fn list_group_members(&self, group_name: &str) -> Vec<GroupMember> {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Vec::new();
        };
        let map_row = |row: &rusqlite::Row<'_>| {
            Ok(GroupMember {
                group_name: row.get(0)?,
                platform: row.get(1)?,
                user_id: row.get(2)?,
                user_name: row.get(3)?,
            })
        };
        let g = group_name.trim();
        if !g.is_empty() {
            let Ok(mut stmt) = conn.prepare(
                "SELECT group_name, platform, user_id, user_name FROM user_groups WHERE LOWER(group_name) = LOWER(?1) ORDER BY user_name ASC",
            ) else {
                return Vec::new();
            };
            let Ok(rows) = stmt.query_map(params![g], map_row) else {
                return Vec::new();
            };
            rows.filter_map(Result::ok).collect()
        } else {
            let Ok(mut stmt) = conn.prepare(
                "SELECT group_name, platform, user_id, user_name FROM user_groups ORDER BY group_name ASC, user_name ASC",
            ) else {
                return Vec::new();
            };
            let Ok(rows) = stmt.query_map([], map_row) else {
                return Vec::new();
            };
            rows.filter_map(Result::ok).collect()
        }
    }

    pub fn list_groups(&self) -> Vec<String> {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Vec::new();
        };
        let Ok(mut stmt) = conn.prepare(
            "SELECT name FROM bot_groups UNION SELECT DISTINCT group_name FROM user_groups ORDER BY 1 ASC",
        ) else {
            return Vec::new();
        };
        let Ok(rows) = stmt.query_map([], |r| r.get::<_, String>(0)) else {
            return Vec::new();
        };
        let mut out = Vec::new();
        let mut seen = HashSet::new();
        for g in rows.filter_map(Result::ok) {
            let low = g.trim().to_lowercase();
            if low.is_empty() {
                continue;
            }
            if seen.insert(low) {
                out.push(g);
            }
        }
        out
    }

    /// Atomically increments (or creates) a persisted user variable for each ID in `user_ids`.
    pub fn increment_users_var(
        &self,
        platform: &str,
        user_ids: &[&str],
        key: &str,
        delta: f64,
    ) -> BotResult<()> {
        let p = platform.trim().to_ascii_lowercase();
        let k = key.trim();
        if p.is_empty() || k.is_empty() {
            return Err(BotError::InvalidInput(
                "platform and key are required for batch user variable increment".to_string(),
            ));
        }
        if user_ids.is_empty() {
            return Ok(());
        }
        let now = Utc::now().timestamp();
        let mut changed = false;
        {
            let mut guard = self.inner.db.lock();
            let Some(conn) = guard.as_mut() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            let tx = conn.transaction()?;
            for raw_uid in user_ids {
                let uid = raw_uid.trim();
                if uid.is_empty() {
                    continue;
                }
                let prev: Option<(String, String)> = tx
                    .query_row(
                        "SELECT value, kind FROM user_vars WHERE platform = ?1 AND user_id = ?2 AND key = ?3",
                        params![&p, uid, k],
                        |r| Ok((r.get(0)?, r.get(1)?)),
                    )
                    .optional()?;
                let (raw_val, raw_kind) = prev.unwrap_or_default();
                let v = parse_num_or_zero(&raw_val) + delta;
                let (kind, formatted) = format_inc_number(v, &raw_kind, delta);
                tx.execute(
                    "INSERT INTO user_vars(platform, user_id, key, kind, value, updated_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6)
                     ON CONFLICT(platform, user_id, key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at",
                    params![&p, uid, k, kind, &formatted, now],
                )?;
                changed = true;
            }
            tx.commit()?;
        }
        if changed {
            self.notify_change();
        }
        Ok(())
    }

    /// Increments an existing persisted user variable across all users on `platform`.
    pub fn increment_all_users_var(&self, platform: &str, key: &str, delta: f64) -> BotResult<()> {
        let p = platform.trim().to_ascii_lowercase();
        let k = key.trim();
        if p.is_empty() || k.is_empty() {
            return Err(BotError::InvalidInput(
                "platform and key are required for increment all users variable".to_string(),
            ));
        }
        let now = Utc::now().timestamp();
        let mut changed = false;
        {
            let mut guard = self.inner.db.lock();
            let Some(conn) = guard.as_mut() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            let items: Vec<(String, String, String)> = {
                let mut stmt = conn.prepare(
                    "SELECT user_id, value, kind FROM user_vars WHERE platform = ?1 AND key = ?2",
                )?;
                let rows =
                    stmt.query_map(params![&p, k], |r| Ok((r.get(0)?, r.get(1)?, r.get(2)?)))?;
                rows.filter_map(Result::ok).collect()
            };
            if items.is_empty() {
                return Ok(());
            }
            let tx = conn.transaction()?;
            for (uid, val, raw_kind) in items {
                let v = parse_num_or_zero(&val) + delta;
                let (kind, formatted) = format_inc_number(v, &raw_kind, delta);
                tx.execute(
                    "UPDATE user_vars SET kind = ?1, value = ?2, updated_at = ?3 WHERE platform = ?4 AND user_id = ?5 AND key = ?6",
                    params![kind, &formatted, now, &p, &uid, k],
                )?;
                changed = true;
            }
            tx.commit()?;
        }
        if changed {
            self.notify_change();
        }
        Ok(())
    }

    /// Inserts a new quote into `bot_quotes` and returns its assigned integer ID.
    pub fn add_quote(
        &self,
        platform: &str,
        user_id: &str,
        user_name: &str,
        game_name: &str,
        quote: &str,
    ) -> BotResult<i32> {
        let q = quote.trim();
        if q.is_empty() {
            return Err(BotError::InvalidInput(
                "quote text cannot be empty".to_string(),
            ));
        }
        let p = {
            let clean = platform.trim().to_ascii_lowercase();
            if clean.is_empty() {
                "twitch".to_string()
            } else {
                clean
            }
        };
        let now = Utc::now().timestamp();
        let id = {
            let guard = self.inner.db.lock();
            let Some(conn) = guard.as_ref() else {
                return Err(BotError::Closed("bot store is closed".to_string()));
            };
            conn.execute(
                "INSERT INTO bot_quotes(platform, user_id, user_name, game_name, quote, created_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6)",
                params![&p, user_id.trim(), user_name.trim(), game_name.trim(), q, now],
            )?;
            conn.last_insert_rowid() as i32
        };
        self.notify_change();
        Ok(id)
    }

    pub fn get_quote(&self, id: i32) -> Option<QuoteEntry> {
        if id <= 0 {
            return None;
        }
        let guard = self.inner.db.lock();
        let conn = guard.as_ref()?;
        conn.query_row(
            "SELECT id, platform, user_id, user_name, game_name, quote, created_at FROM bot_quotes WHERE id = ?1",
            params![id],
            |row| {
                Ok(QuoteEntry {
                    id: row.get(0)?,
                    platform: row.get(1)?,
                    user_id: row.get(2)?,
                    user_name: row.get(3)?,
                    game_name: row.get(4)?,
                    quote: row.get(5)?,
                    timestamp: row.get(6)?,
                })
            },
        )
        .ok()
    }

    pub fn get_random_quote(&self) -> Option<QuoteEntry> {
        let guard = self.inner.db.lock();
        let conn = guard.as_ref()?;
        conn.query_row(
            "SELECT id, platform, user_id, user_name, game_name, quote, created_at FROM bot_quotes ORDER BY RANDOM() LIMIT 1",
            [],
            |row| {
                Ok(QuoteEntry {
                    id: row.get(0)?,
                    platform: row.get(1)?,
                    user_id: row.get(2)?,
                    user_name: row.get(3)?,
                    game_name: row.get(4)?,
                    quote: row.get(5)?,
                    timestamp: row.get(6)?,
                })
            },
        )
        .ok()
    }

    pub fn quote_count(&self) -> i32 {
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return 0;
        };
        conn.query_row("SELECT COUNT(1) FROM bot_quotes", [], |r| {
            r.get::<_, i32>(0)
        })
        .unwrap_or(0)
    }

    pub fn delete_quote(&self, id: i32) -> BotResult<bool> {
        if id <= 0 {
            return Ok(false);
        }
        let deleted = {
            let guard = self.inner.db.lock();
            let Some(conn) = guard.as_ref() else {
                return Ok(false);
            };
            conn.execute("DELETE FROM bot_quotes WHERE id = ?1", params![id])? > 0
        };
        if deleted {
            self.notify_change();
        }
        Ok(deleted)
    }

    pub fn increment_reward_user_counter(
        &self,
        reward_id: &str,
        user_id: &str,
        user_login: &str,
        user_name: &str,
    ) -> BotResult<()> {
        let rid = reward_id.trim();
        let uid = user_id.trim();
        if rid.is_empty() || uid.is_empty() {
            return Ok(());
        }
        let now = Utc::now().timestamp();
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Err(BotError::Closed("bot store is closed".to_string()));
        };
        conn.execute(
            "INSERT INTO reward_user_counters(reward_id, user_id, user_login, user_name, count, last_redeemed)
             VALUES (?1, ?2, ?3, ?4, 1, ?5)
             ON CONFLICT(reward_id, user_id) DO UPDATE SET
               user_login = CASE WHEN excluded.user_login <> '' THEN excluded.user_login ELSE reward_user_counters.user_login END,
               user_name = CASE WHEN excluded.user_name <> '' THEN excluded.user_name ELSE reward_user_counters.user_name END,
               count = reward_user_counters.count + 1,
               last_redeemed = excluded.last_redeemed",
            params![rid, uid, user_login.trim(), user_name.trim(), now],
        )?;
        Ok(())
    }

    pub fn get_reward_user_counters(&self, reward_id: &str) -> Vec<RewardUserCounter> {
        let rid = reward_id.trim();
        if rid.is_empty() {
            return Vec::new();
        }
        let guard = self.inner.db.lock();
        let Some(conn) = guard.as_ref() else {
            return Vec::new();
        };
        let Ok(mut stmt) = conn.prepare(
            "SELECT user_id, user_login, user_name, count, last_redeemed FROM reward_user_counters WHERE reward_id = ?1 ORDER BY count DESC, user_id ASC",
        ) else {
            return Vec::new();
        };
        let Ok(rows) = stmt.query_map(params![rid], |row| {
            Ok(RewardUserCounter {
                user_id: row.get(0)?,
                user_login: row.get(1)?,
                user_name: row.get(2)?,
                count: row.get(3)?,
                last_redeemed: row.get(4)?,
            })
        }) else {
            return Vec::new();
        };
        rows.filter_map(Result::ok).collect()
    }
}

fn set_meta_exec(conn: &Connection, key: &str, val: &str) -> BotResult<()> {
    if val.is_empty() {
        conn.execute("DELETE FROM bot_meta WHERE key = ?1", params![key])?;
    } else {
        conn.execute(
            "INSERT INTO bot_meta(key, value) VALUES (?1, ?2)
             ON CONFLICT(key) DO UPDATE SET value=excluded.value",
            params![key, val],
        )?;
    }
    Ok(())
}

fn set_meta_time_exec(conn: &Connection, key: &str, t: Option<DateTime<Utc>>) -> BotResult<()> {
    match t {
        None => set_meta_exec(conn, key, ""),
        Some(dt) => set_meta_exec(conn, key, &dt.timestamp_millis().to_string()),
    }
}

fn normalize_kind(kind: &str) -> &'static str {
    match kind.trim().to_ascii_lowercase().as_str() {
        "int" | "integer" => "int",
        "float" | "double" | "number" => "float",
        "bool" | "boolean" => "bool",
        "list" | "array" => "list",
        _ => "string",
    }
}

pub(crate) fn mutate_list_items(
    current: &[String],
    op: &str,
    item: &str,
    case_insensitive: bool,
) -> Vec<String> {
    let clean = item.trim();
    let matches = |a: &str, b: &str| {
        if case_insensitive {
            a.eq_ignore_ascii_case(b)
        } else {
            a == b
        }
    };
    match op.trim().to_ascii_lowercase().as_str() {
        "list_clear" => Vec::new(),
        "list_append" => {
            if clean.is_empty() {
                return current.to_vec();
            }
            let mut next = current.to_vec();
            next.push(clean.to_string());
            next
        }
        "list_add_unique" => {
            if clean.is_empty() {
                return current.to_vec();
            }
            if current.iter().any(|existing| matches(existing, clean)) {
                return current.to_vec();
            }
            let mut next = current.to_vec();
            next.push(clean.to_string());
            next
        }
        "list_remove" => {
            if clean.is_empty() || current.is_empty() {
                return current.to_vec();
            }
            current
                .iter()
                .filter(|existing| !matches(existing, clean))
                .cloned()
                .collect()
        }
        _ => current.to_vec(),
    }
}

fn parse_num_or_zero(raw: &str) -> f64 {
    raw.trim().parse::<f64>().unwrap_or(0.0)
}

fn format_inc_number(val: f64, prev_kind: &str, delta: f64) -> (&'static str, String) {
    if (prev_kind.is_empty() || prev_kind == "int") && delta.fract() == 0.0 && val.fract() == 0.0 {
        ("int", format!("{}", val as i64))
    } else {
        ("float", format!("{val}"))
    }
}

fn strip_youtube_tab_suffix(path: &str) -> String {
    let mut trimmed = path.trim_end_matches('/');
    for suffix in ["/live", "/streams"] {
        if trimmed.len() > suffix.len()
            && trimmed[trimmed.len() - suffix.len()..].eq_ignore_ascii_case(suffix)
        {
            trimmed = trimmed[..trimmed.len() - suffix.len()].trim_end_matches('/');
            break;
        }
    }
    trimmed.to_string()
}

fn canonical_youtube_channel(raw: &str) -> String {
    let s = raw.trim();
    if s.is_empty() {
        return String::new();
    }
    if let Some(after) = s.strip_prefix("video:") {
        let id = after.trim();
        return if id.is_empty() {
            String::new()
        } else {
            format!("video:{id}")
        };
    }
    if s.len() > "channel/".len() && s[.."channel/".len()].eq_ignore_ascii_case("channel/") {
        let ch_id = strip_youtube_tab_suffix(&s["channel/".len()..]);
        return if ch_id.is_empty() {
            String::new()
        } else {
            format!("channel/{ch_id}")
        };
    }

    let lower = s.to_ascii_lowercase();
    if lower.starts_with("c/") || lower.starts_with("user/") {
        return strip_youtube_tab_suffix(&lower);
    }

    let parse_target = if lower.starts_with("http://") || lower.starts_with("https://") {
        Some(s.to_string())
    } else if lower.starts_with("youtube.com/")
        || lower.starts_with("www.youtube.com/")
        || lower.starts_with("m.youtube.com/")
        || lower.starts_with("youtu.be/")
    {
        Some(format!("https://{s}"))
    } else {
        None
    };

    if let Some(target) = parse_target {
        if let Ok(u) = Url::parse(&target) {
            let host = u.host_str().unwrap_or("").to_ascii_lowercase();
            match host.as_str() {
                "youtu.be" => {
                    let first = u.path().trim_matches('/').split('/').next().unwrap_or("");
                    if !first.is_empty() {
                        return format!("video:{first}");
                    }
                }
                "youtube.com" | "www.youtube.com" | "m.youtube.com" => {
                    if let Some((_, v)) = u.query_pairs().find(|(k, _)| k == "v") {
                        let vid = v.trim();
                        if !vid.is_empty() {
                            return format!("video:{vid}");
                        }
                    }
                    let path_trimmed = u.path().trim_matches('/');
                    let parts: Vec<&str> = path_trimmed.split('/').collect();
                    if parts.len() >= 2
                        && (parts[0].eq_ignore_ascii_case("live")
                            || parts[0].eq_ignore_ascii_case("shorts"))
                        && !parts[1].is_empty()
                    {
                        return format!("video:{}", parts[1]);
                    }
                    if parts.len() >= 2
                        && parts[0].eq_ignore_ascii_case("channel")
                        && !parts[1].is_empty()
                    {
                        return format!("channel/{}", parts[1]);
                    }
                    if !parts.is_empty() && parts[0].starts_with('@') && parts[0].len() > 1 {
                        return format!(
                            "@{}",
                            parts[0].trim_start_matches('@').to_ascii_lowercase()
                        );
                    }
                    let stripped = strip_youtube_tab_suffix(path_trimmed);
                    if !stripped.is_empty() {
                        let path_lower = stripped.to_ascii_lowercase();
                        if path_lower.starts_with("c/") || path_lower.starts_with("user/") {
                            return path_lower;
                        }
                        return format!("youtube.com/{path_lower}");
                    }
                }
                _ => {}
            }
            return lower;
        }
    }

    if s.starts_with("UC") && s.len() >= 20 && !s.contains([' ', '/']) {
        return format!("channel/{s}");
    }
    let handle = s.trim_start_matches('@').to_ascii_lowercase();
    if handle.is_empty() {
        String::new()
    } else {
        format!("@{handle}")
    }
}

/// Builds a canonical `"platform:channel"` identity string.
pub fn normalize_stream_identity(platform: &str, channel: &str) -> String {
    let p = platform.trim().to_ascii_lowercase();
    if p.is_empty() {
        return String::new();
    }
    if p == "youtube" {
        format!("{p}:{}", canonical_youtube_channel(channel))
    } else {
        format!("{p}:{}", channel.trim().to_ascii_lowercase())
    }
}

fn canonicalize_stored_identity_token(tok: &str) -> String {
    let trimmed = tok.trim();
    if let Some((p, ch)) = trimmed.split_once(':') {
        normalize_stream_identity(p, ch)
    } else {
        trimmed.to_ascii_lowercase()
    }
}

fn parse_stream_identities(raw: &str) -> Vec<String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Vec::new();
    }
    if trimmed.starts_with('[') {
        if let Ok(items) = serde_json::from_str::<Vec<String>>(trimmed) {
            return items;
        }
    }
    vec![trimmed.to_string()]
}

/// Combines stored and new stream identity tokens into a canonical sorted JSON array string.
pub fn merge_stream_identities(existing: &str, entries: &[&str]) -> String {
    let mut seen = HashSet::new();
    let mut merged = Vec::new();
    let mut add = |tok: &str| {
        let clean = canonicalize_stored_identity_token(tok);
        if !clean.is_empty() && seen.insert(clean.clone()) {
            merged.push(clean);
        }
    };
    for e in parse_stream_identities(existing) {
        add(&e);
    }
    for raw in entries {
        for e in parse_stream_identities(raw) {
            add(&e);
        }
    }
    if merged.is_empty() {
        return String::new();
    }
    merged.sort();
    serde_json::to_string(&merged).unwrap_or_default()
}

/// Reports whether `stored` contains the given `(platform, channel)` identity.
pub fn stream_identity_matches(stored: &str, platform: &str, channel: &str) -> bool {
    let target = normalize_stream_identity(platform, channel);
    if target.is_empty() {
        return false;
    }
    parse_stream_identities(stored)
        .into_iter()
        .any(|tok| canonicalize_stored_identity_token(&tok) == target)
}

/// Reports whether `stored` shares at least one identity token with `candidate`.
pub fn stream_identity_matches_any(stored: &str, candidate: &str) -> bool {
    let cand_list = parse_stream_identities(candidate);
    if cand_list.is_empty() {
        return false;
    }
    let stored_set: HashSet<String> = parse_stream_identities(stored)
        .into_iter()
        .map(|t| canonicalize_stored_identity_token(&t))
        .filter(|t| !t.is_empty())
        .collect();
    cand_list
        .into_iter()
        .any(|c| stored_set.contains(&canonicalize_stored_identity_token(&c)))
}
