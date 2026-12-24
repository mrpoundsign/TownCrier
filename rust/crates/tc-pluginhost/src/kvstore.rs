//! Plugin-namespaced persistent key-value storage backed by bundled SQLite (`rusqlite`).
//!
//! Ported from Go `internal/pluginhost/kvstore.go` with identical table schema and limits.

use std::path::Path;
use std::time::Duration;

use chrono::Utc;
use parking_lot::Mutex;
use rusqlite::{params, Connection, OptionalExtension};
use tc_proto::plugin::v1 as pb;

const MAX_KV_KEY_BYTES: usize = 256;
const MAX_KV_VALUE_BYTES: usize = 1024 * 1024;
const MAX_KV_KEYS_PER_PLUGIN: i64 = 10_000;
const DEFAULT_KV_LIST_LIMIT: i64 = 256;
const MAX_KV_LIST_LIMIT: i64 = 2_000;

const KV_SCHEMA_SQL: &str = r#"
CREATE TABLE IF NOT EXISTS plugin_kv (
    plugin_uuid TEXT NOT NULL,
    key         TEXT NOT NULL,
    value       BLOB NOT NULL,
    updated_at  INTEGER NOT NULL,
    PRIMARY KEY (plugin_uuid, key)
);
CREATE INDEX IF NOT EXISTS idx_plugin_kv_prefix ON plugin_kv(plugin_uuid, key);
"#;

/// Plugin-namespaced persistent key-value store backed by SQLite.
pub struct KvStore {
    db_path: String,
    conn: Mutex<Option<Connection>>,
}

impl KvStore {
    /// Creates a lazy-opening `KvStore` for `db_path` (pass `":memory:"` in tests).
    pub fn new(db_path: impl Into<String>) -> Self {
        Self {
            db_path: db_path.into().trim().to_string(),
            conn: Mutex::new(None),
        }
    }

    fn ensure_open<'a>(
        &'a self,
        guard: &'a mut Option<Connection>,
    ) -> Result<&'a mut Connection, pb::ApiError> {
        if guard.is_none() {
            let dsn = if self.db_path.is_empty() {
                ":memory:"
            } else {
                self.db_path.as_str()
            };
            let conn = if dsn == ":memory:" {
                Connection::open_in_memory()
            } else {
                if !dsn.starts_with("file:") {
                    if let Some(parent) = Path::new(dsn).parent() {
                        if !parent.as_os_str().is_empty() {
                            std::fs::create_dir_all(parent).map_err(|e| pb::ApiError {
                                code: pb::ErrorCode::Internal as i32,
                                message: "failed opening plugin KV storage".into(),
                                detail: format!("create kv directory: {e}"),
                                ..Default::default()
                            })?;
                        }
                    }
                }
                Connection::open(dsn)
            }
            .map_err(|e| pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: "failed opening plugin KV storage".into(),
                detail: e.to_string(),
                ..Default::default()
            })?;

            if dsn != ":memory:" {
                let _ = conn.busy_timeout(Duration::from_millis(5000));
                let _ = conn.pragma_update(None, "journal_mode", "WAL");
            }
            conn.execute_batch(KV_SCHEMA_SQL)
                .map_err(|e| pb::ApiError {
                    code: pb::ErrorCode::Internal as i32,
                    message: "failed opening plugin KV storage".into(),
                    detail: format!("init plugin kv schema: {e}"),
                    ..Default::default()
                })?;
            *guard = Some(conn);
        }
        Ok(guard.as_mut().expect("connection initialized"))
    }

    /// Closes the underlying SQLite connection if opened.
    pub fn close(&self) {
        let _ = self.conn.lock().take();
    }

    /// Fetches a stored value for `(plugin_uuid, key)`.
    pub fn get(&self, plugin_uuid: &str, key: &str) -> Result<(Vec<u8>, bool), pb::ApiError> {
        validate_kv_key(plugin_uuid, key)?;
        let mut guard = self.conn.lock();
        let conn = self.ensure_open(&mut guard)?;
        let val: Option<Vec<u8>> = conn
            .query_row(
                "SELECT value FROM plugin_kv WHERE plugin_uuid = ?1 AND key = ?2",
                params![plugin_uuid, key],
                |row| row.get(0),
            )
            .optional()
            .map_err(|e| pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: "failed reading plugin KV key".into(),
                detail: e.to_string(),
                ..Default::default()
            })?;
        Ok(match val {
            Some(v) => (v, true),
            None => (Vec::new(), false),
        })
    }

    /// Writes or updates a value for `(plugin_uuid, key)`.
    pub fn set(&self, plugin_uuid: &str, key: &str, value: &[u8]) -> Result<(), pb::ApiError> {
        validate_kv_key(plugin_uuid, key)?;
        if value.len() > MAX_KV_VALUE_BYTES {
            return Err(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: format!(
                    "KV value exceeds maximum size ({} > {MAX_KV_VALUE_BYTES} bytes)",
                    value.len()
                ),
                ..Default::default()
            });
        }
        let mut guard = self.conn.lock();
        let conn = self.ensure_open(&mut guard)?;
        let tx = conn.transaction().map_err(|e| pb::ApiError {
            code: pb::ErrorCode::Internal as i32,
            message: "failed starting plugin KV transaction".into(),
            detail: e.to_string(),
            ..Default::default()
        })?;

        let exists: Option<i64> = tx
            .query_row(
                "SELECT 1 FROM plugin_kv WHERE plugin_uuid = ?1 AND key = ?2",
                params![plugin_uuid, key],
                |row| row.get(0),
            )
            .optional()
            .map_err(|e| pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: "failed checking existing plugin KV key".into(),
                detail: e.to_string(),
                ..Default::default()
            })?;

        if exists.is_none() {
            let count: i64 = tx
                .query_row(
                    "SELECT COUNT(*) FROM plugin_kv WHERE plugin_uuid = ?1",
                    params![plugin_uuid],
                    |row| row.get(0),
                )
                .map_err(|e| pb::ApiError {
                    code: pb::ErrorCode::Internal as i32,
                    message: "failed checking plugin KV key count".into(),
                    detail: e.to_string(),
                    ..Default::default()
                })?;
            if count >= MAX_KV_KEYS_PER_PLUGIN {
                return Err(pb::ApiError {
                    code: pb::ErrorCode::RateLimited as i32,
                    message: format!("plugin KV key limit ({MAX_KV_KEYS_PER_PLUGIN}) reached"),
                    ..Default::default()
                });
            }
        }

        let now_ms = Utc::now().timestamp_millis();
        tx.execute(
            "INSERT INTO plugin_kv (plugin_uuid, key, value, updated_at)
             VALUES (?1, ?2, ?3, ?4)
             ON CONFLICT(plugin_uuid, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at",
            params![plugin_uuid, key, value, now_ms],
        )
        .map_err(|e| pb::ApiError {
            code: pb::ErrorCode::Internal as i32,
            message: "failed writing plugin KV key".into(),
            detail: e.to_string(),
            ..Default::default()
        })?;

        tx.commit().map_err(|e| pb::ApiError {
            code: pb::ErrorCode::Internal as i32,
            message: "failed committing plugin KV key".into(),
            detail: e.to_string(),
            ..Default::default()
        })?;
        Ok(())
    }

    /// Removes `key` for `plugin_uuid`.
    pub fn delete(&self, plugin_uuid: &str, key: &str) -> Result<(), pb::ApiError> {
        validate_kv_key(plugin_uuid, key)?;
        let mut guard = self.conn.lock();
        let conn = self.ensure_open(&mut guard)?;
        conn.execute(
            "DELETE FROM plugin_kv WHERE plugin_uuid = ?1 AND key = ?2",
            params![plugin_uuid, key],
        )
        .map_err(|e| pb::ApiError {
            code: pb::ErrorCode::Internal as i32,
            message: "failed deleting plugin KV key".into(),
            detail: e.to_string(),
            ..Default::default()
        })?;
        Ok(())
    }

    /// Returns sorted keys for `plugin_uuid` matching `prefix`, up to `limit`.
    pub fn list(
        &self,
        plugin_uuid: &str,
        prefix: &str,
        limit: u32,
    ) -> Result<Vec<String>, pb::ApiError> {
        if plugin_uuid.trim().is_empty() {
            return Err(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "plugin UUID is required for KV access".into(),
                ..Default::default()
            });
        }
        let lim = if limit == 0 {
            DEFAULT_KV_LIST_LIMIT
        } else {
            (limit as i64).min(MAX_KV_LIST_LIMIT)
        };
        let mut guard = self.conn.lock();
        let conn = self.ensure_open(&mut guard)?;
        let mut keys = Vec::new();
        if prefix.is_empty() {
            let mut stmt = conn
                .prepare(
                    "SELECT key FROM plugin_kv WHERE plugin_uuid = ?1 ORDER BY key ASC LIMIT ?2",
                )
                .map_err(internal_list_err)?;
            let rows = stmt
                .query_map(params![plugin_uuid, lim], |row| row.get::<_, String>(0))
                .map_err(internal_list_err)?;
            for row in rows {
                keys.push(row.map_err(internal_list_err)?);
            }
        } else {
            // Byte-wise exclusive upper bound matching Go `prefix + "\xff"`.
            let mut upper = prefix.as_bytes().to_vec();
            upper.push(0xff);
            let mut stmt = conn
                .prepare(
                    "SELECT key FROM plugin_kv WHERE plugin_uuid = ?1 AND CAST(key AS BLOB) >= CAST(?2 AS BLOB) AND CAST(key AS BLOB) < ?3 ORDER BY key ASC LIMIT ?4",
                )
                .map_err(internal_list_err)?;
            let rows = stmt
                .query_map(params![plugin_uuid, prefix, upper, lim], |row| {
                    row.get::<_, String>(0)
                })
                .map_err(internal_list_err)?;
            for row in rows {
                keys.push(row.map_err(internal_list_err)?);
            }
        }
        Ok(keys)
    }
}

fn internal_list_err(e: rusqlite::Error) -> pb::ApiError {
    pb::ApiError {
        code: pb::ErrorCode::Internal as i32,
        message: "failed listing plugin KV keys".into(),
        detail: e.to_string(),
        ..Default::default()
    }
}

fn validate_kv_key(plugin_uuid: &str, key: &str) -> Result<(), pb::ApiError> {
    if plugin_uuid.trim().is_empty() {
        return Err(pb::ApiError {
            code: pb::ErrorCode::InvalidArgument as i32,
            message: "plugin UUID is required for KV access".into(),
            ..Default::default()
        });
    }
    if key.is_empty() {
        return Err(pb::ApiError {
            code: pb::ErrorCode::InvalidArgument as i32,
            message: "KV key cannot be empty".into(),
            ..Default::default()
        });
    }
    if key.len() > MAX_KV_KEY_BYTES {
        return Err(pb::ApiError {
            code: pb::ErrorCode::InvalidArgument as i32,
            message: format!(
                "KV key exceeds maximum length ({} > {MAX_KV_KEY_BYTES} bytes)",
                key.len()
            ),
            ..Default::default()
        });
    }
    Ok(())
}
