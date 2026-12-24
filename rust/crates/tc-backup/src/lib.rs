//! Zip archive backup and restore for TownCrier configuration, SQLite event log, and logs.
//!
//! Ported from Go `internal/backup`.
//!
//! # Go `Test*` Parity Checklist (2 tests)
//!
//! ## `archive_test.go` (2)
//! - [x] `TestWriteSupportZipAndParseArchiveBytesRoundTrip` -> `tests::write_support_zip_and_parse_archive_bytes_round_trip`
//! - [x] `TestParseArchiveBytesRejectsOversizedZipEntry` -> `tests::parse_archive_bytes_rejects_oversized_zip_entry`

#![forbid(unsafe_code)]

use std::fs;
use std::io::{Cursor, Read, Seek, Write};
use std::num::NonZeroUsize;
use std::path::{Path, PathBuf};

use chrono::{DateTime, Datelike, Timelike, Utc};
use serde::{Deserialize, Serialize};
use tc_config::{BackupBundle, Config};
use tc_eventlog::Manager as EventLogManager;
use thiserror::Error;
use zip::write::SimpleFileOptions;
use zip::{CompressionMethod, ZipArchive, ZipWriter};

/// Caps decompressed backup JSON and manifest entries inside a `.zip` archive (16 MiB).
pub const MAX_CONFIG_BYTES: u64 = 16 << 20;

/// Caps decompressed SQLite event database entries inside a `.zip` archive (512 MiB).
pub const MAX_DB_BYTES: u64 = 512 << 20;

/// Errors returned by backup archive creation and parsing.
#[derive(Debug, Error)]
pub enum BackupError {
    #[error("backup file is empty")]
    Empty,

    #[error("select at least one item (Configuration, Event Database, or Application Log) to include in the backup")]
    NoItemsSelected,

    #[error("backup zip does not contain a TownCrier configuration (config-backup.json) or event database (events.db)")]
    MissingRequiredEntry,

    #[error("invalid backup zip archive: {0}")]
    InvalidZip(#[source] zip::result::ZipError),

    #[error("read zip entry {name:?}: {source}")]
    EntryRead {
        name: String,
        #[source]
        source: std::io::Error,
    },

    #[error("zip entry {name:?} exceeds maximum allowed size ({max_bytes} bytes)")]
    EntryTooLarge { name: String, max_bytes: u64 },

    #[error("parse {name} in backup zip: {source}")]
    ParseEntryConfig {
        name: String,
        #[source]
        source: tc_config::ConfigError,
    },

    #[error(transparent)]
    Config(#[from] tc_config::ConfigError),

    #[error("{context}: {source}")]
    Zip {
        context: String,
        #[source]
        source: zip::result::ZipError,
    },

    #[error("{context}: {source}")]
    Io {
        context: String,
        #[source]
        source: std::io::Error,
    },

    #[error("{context}: {source}")]
    Json {
        context: String,
        #[source]
        source: serde_json::Error,
    },
}

/// Convenience result alias for `tc-backup`.
pub type Result<T> = std::result::Result<T, BackupError>;

/// Parsed contents of a TownCrier `.zip` (or legacy `.json`) backup file.
#[derive(Debug, Clone)]
pub struct Archive {
    pub manifest: Option<Manifest>,
    pub bundle: Option<BackupBundle>,
    pub database_bytes: Vec<u8>,
    pub has_log_file: bool,
}

/// Specifies which items to package into a TownCrier `.zip` backup archive.
#[derive(Debug, Clone, Default)]
pub struct WriteOptions {
    pub include_config: bool,
    pub include_database: bool,
    pub include_logs: bool,
    pub user_notes: String,
    /// Optional override for testing; defaults to `tc_logging::log_path()`.
    pub log_file_path: Option<PathBuf>,
}

/// Metadata recorded inside `support-manifest.json` at the root of the backup `.zip`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Manifest {
    pub app_version: String,
    pub created_at: DateTime<Utc>,
    pub os: String,
    pub arch: String,
    pub num_cpu: usize,
    #[serde(default)]
    pub go_version: String,
    #[serde(default)]
    pub config_schema_version: i32,
    #[serde(default)]
    pub db_schema_version: i32,
    #[serde(default)]
    pub included_files: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub warnings: Vec<String>,
}

fn entry_base_lower(name: &str) -> String {
    let normalized = name.replace('\\', "/");
    normalized
        .rsplit('/')
        .next()
        .unwrap_or("")
        .to_ascii_lowercase()
}

fn read_bounded_zip_entry<R: Read>(reader: R, name: &str, max_bytes: u64) -> Result<Vec<u8>> {
    let mut buf = Vec::new();
    reader
        .take(max_bytes.saturating_add(1))
        .read_to_end(&mut buf)
        .map_err(|source| BackupError::EntryRead {
            name: name.to_string(),
            source,
        })?;
    if (buf.len() as u64) > max_bytes {
        return Err(BackupError::EntryTooLarge {
            name: name.to_string(),
            max_bytes,
        });
    }
    Ok(buf)
}

fn zip_datetime_now() -> zip::DateTime {
    let dt = Utc::now();
    let Ok(year) = u16::try_from(dt.year()) else {
        return zip::DateTime::default();
    };
    let month = u8::try_from(dt.month()).unwrap_or(1);
    let day = u8::try_from(dt.day()).unwrap_or(1);
    let hour = u8::try_from(dt.hour()).unwrap_or(0);
    let minute = u8::try_from(dt.minute()).unwrap_or(0);
    let second = u8::try_from(dt.second()).unwrap_or(0);
    zip::DateTime::from_date_and_time(year, month, day, hour, minute, second).unwrap_or_default()
}

fn add_bytes_with_method<W: Write + Seek>(
    zw: &mut ZipWriter<W>,
    name: &str,
    data: &[u8],
    method: CompressionMethod,
    context: &str,
) -> Result<()> {
    let opts = SimpleFileOptions::default()
        .compression_method(method)
        .last_modified_time(zip_datetime_now());
    zw.start_file(name, opts)
        .map_err(|source| BackupError::Zip {
            context: context.to_string(),
            source,
        })?;
    zw.write_all(data).map_err(|source| BackupError::Io {
        context: context.to_string(),
        source,
    })?;
    Ok(())
}

fn file_name_display(path: &Path) -> String {
    path.file_name()
        .map(|n| n.to_string_lossy().into_owned())
        .unwrap_or_else(|| path.to_string_lossy().into_owned())
}

/// Parses either a `.zip` backup archive or a standalone `.json` backup file.
pub fn parse_archive_bytes(data: &[u8]) -> Result<Archive> {
    if data.is_empty() {
        return Err(BackupError::Empty);
    }

    // Check for ZIP magic header ("PK\x03\x04")
    if data.len() >= 4 && data[0] == b'P' && data[1] == b'K' && data[2] == 0x03 && data[3] == 0x04 {
        let mut zr = ZipArchive::new(Cursor::new(data)).map_err(BackupError::InvalidZip)?;
        let mut arch = Archive {
            manifest: None,
            bundle: None,
            database_bytes: Vec::new(),
            has_log_file: false,
        };

        for i in 0..zr.len() {
            let entry = zr.by_index(i).map_err(BackupError::InvalidZip)?;
            let name = entry.name().to_string();
            let base = entry_base_lower(&name);
            match base.as_str() {
                "config-backup.json" | "config.json" => {
                    let entry_bytes = read_bounded_zip_entry(entry, &name, MAX_CONFIG_BYTES)?;
                    let bundle = tc_config::parse_backup(&entry_bytes)
                        .map_err(|source| BackupError::ParseEntryConfig { name, source })?;
                    arch.bundle = Some(bundle);
                }
                "events.db" => {
                    let entry_bytes = read_bounded_zip_entry(entry, &name, MAX_DB_BYTES)?;
                    if !entry_bytes.is_empty() {
                        arch.database_bytes = entry_bytes;
                    }
                }
                "support-manifest.json" | "manifest.json" => {
                    let entry_bytes = read_bounded_zip_entry(entry, &name, MAX_CONFIG_BYTES)?;
                    if let Ok(manifest) = serde_json::from_slice::<Manifest>(&entry_bytes) {
                        arch.manifest = Some(manifest);
                    }
                }
                "towncrier.log" => {
                    arch.has_log_file = true;
                }
                _ => {
                    let normalized = name.replace('\\', "/").to_ascii_lowercase();
                    if normalized.starts_with("logs/") {
                        arch.has_log_file = true;
                    }
                }
            }
        }

        if arch.bundle.is_none() && arch.database_bytes.is_empty() {
            return Err(BackupError::MissingRequiredEntry);
        }
        return Ok(arch);
    }

    // Fallback: parse as standalone JSON backup bundle or raw config.json
    let bundle = tc_config::parse_backup(data)?;
    Ok(Archive {
        manifest: None,
        bundle: Some(bundle),
        database_bytes: Vec::new(),
        has_log_file: false,
    })
}

/// Packages the selected configuration, SQLite database, and optional logs
/// into a compressed `.zip` stream on `writer` and returns the list of archived filenames.
pub fn write_support_zip<W: Write + Seek>(
    writer: W,
    cfg: Option<&Config>,
    elog: Option<&EventLogManager>,
    app_version: &str,
    opts: &WriteOptions,
) -> Result<Vec<String>> {
    let notes = opts.user_notes.trim();
    if !opts.include_config && !opts.include_logs && !opts.include_database && notes.is_empty() {
        return Err(BackupError::NoItemsSelected);
    }

    let mut zw = ZipWriter::new(writer);
    let mut included = Vec::new();
    let mut warnings = Vec::new();

    // 1. Optional Notes
    if !notes.is_empty() {
        let content = format!("{notes}\n");
        add_bytes_with_method(
            &mut zw,
            "support-notes.txt",
            content.as_bytes(),
            CompressionMethod::Deflated,
            "write support-notes.txt",
        )?;
        included.push("support-notes.txt".to_string());
    }

    // 2. Sanitized Configuration Bundle (secrets & API keys scrubbed)
    if opts.include_config {
        let default_cfg;
        let cfg_ref = match cfg {
            Some(c) => c,
            None => {
                default_cfg = Config::default();
                &default_cfg
            }
        };
        let cfg_bytes = tc_config::export_backup(cfg_ref, app_version)?;
        add_bytes_with_method(
            &mut zw,
            "config-backup.json",
            &cfg_bytes,
            CompressionMethod::Deflated,
            "archive config-backup.json",
        )?;
        included.push("config-backup.json".to_string());
    }

    // 3. Application Log (towncrier.log + rotated archives — optional)
    if opts.include_logs {
        tc_logging::sync();
        tc_logging::wait();
        let log_path = opts
            .log_file_path
            .as_ref()
            .filter(|p| !p.to_string_lossy().trim().is_empty())
            .cloned()
            .unwrap_or_else(tc_logging::log_path);

        match fs::read(&log_path) {
            Ok(log_bytes) => {
                add_bytes_with_method(
                    &mut zw,
                    "towncrier.log",
                    &log_bytes,
                    CompressionMethod::Deflated,
                    "archive towncrier.log",
                )?;
                included.push("towncrier.log".to_string());
            }
            Err(err) => {
                warnings.push(format!(
                    "Application log file not found or unreadable ({}): {err}",
                    file_name_display(&log_path)
                ));
            }
        }

        for backup_path in tc_logging::backup_log_files(Some(&log_path)) {
            let base = file_name_display(&backup_path);
            let backup_bytes = match fs::read(&backup_path) {
                Ok(b) => b,
                Err(err) => {
                    warnings.push(format!("Archived log file unreadable ({base}): {err}"));
                    continue;
                }
            };
            let is_zip = backup_path
                .extension()
                .and_then(|e| e.to_str())
                .is_some_and(|e| e.eq_ignore_ascii_case("zip"));
            let method = if is_zip {
                CompressionMethod::Stored
            } else {
                CompressionMethod::Deflated
            };
            let entry_name = format!("logs/{base}");
            let ctx = format!("archive {entry_name}");
            add_bytes_with_method(&mut zw, &entry_name, &backup_bytes, method, &ctx)?;
            included.push(entry_name);
        }
    }

    // 4. SQLite Event Log Database (WAL-checkpointed consistent snapshot)
    if opts.include_database {
        match elog {
            None => {
                warnings.push("Event log database is not active in this session.".to_string());
            }
            Some(manager) => {
                let file_opts = SimpleFileOptions::default()
                    .compression_method(CompressionMethod::Deflated)
                    .last_modified_time(zip_datetime_now());
                zw.start_file("events.db", file_opts)
                    .map_err(|source| BackupError::Zip {
                        context: "create events.db zip entry".to_string(),
                        source,
                    })?;
                if let Err(snap_err) = manager.write_snapshot(&mut zw) {
                    warnings.push(format!("Could not snapshot events.db: {snap_err}"));
                } else {
                    included.push("events.db".to_string());
                }
            }
        }
    }

    // 5. Archive Manifest
    included.push("support-manifest.json".to_string());
    let now = Utc::now();
    let created_at = now.with_nanosecond(0).unwrap_or(now);
    let num_cpu = std::thread::available_parallelism()
        .map(NonZeroUsize::get)
        .unwrap_or(1);
    let manifest = Manifest {
        app_version: app_version.to_string(),
        created_at,
        os: std::env::consts::OS.to_string(),
        arch: std::env::consts::ARCH.to_string(),
        num_cpu,
        go_version: String::new(),
        config_schema_version: tc_config::CURRENT_VERSION,
        db_schema_version: tc_eventlog::CURRENT_SCHEMA_VERSION,
        included_files: included.clone(),
        warnings,
    };
    let manifest_bytes =
        serde_json::to_vec_pretty(&manifest).map_err(|source| BackupError::Json {
            context: "marshal support-manifest.json".to_string(),
            source,
        })?;
    add_bytes_with_method(
        &mut zw,
        "support-manifest.json",
        &manifest_bytes,
        CompressionMethod::Deflated,
        "write support-manifest.json",
    )?;

    zw.finish().map_err(|source| BackupError::Zip {
        context: "finalize backup zip".to_string(),
        source,
    })?;
    Ok(included)
}

/// Formats the canonical default backup `.zip` filename including timestamp and app version.
pub fn default_zip_filename(now: DateTime<Utc>, app_version: &str) -> String {
    let trimmed = app_version.trim();
    let ver = trimmed.strip_prefix('v').unwrap_or(trimmed);
    let ver = if ver.is_empty() { "0.1.0-dev" } else { ver };
    format!(
        "towncrier-backup-{}-v{ver}.zip",
        now.format("%Y-%m-%d-%H%M%S")
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::TimeZone;
    use std::fs;
    use std::io::Cursor;
    use tempfile::TempDir;
    use zip::write::SimpleFileOptions;
    use zip::ZipWriter;

    #[test]
    fn write_support_zip_and_parse_archive_bytes_round_trip() {
        let dir = TempDir::new().expect("tempdir");
        let log_path = dir.path().join("towncrier.log");
        fs::write(&log_path, b"sample log line\n").expect("write log");

        let cfg = Config::default();
        let mut buf = Cursor::new(Vec::new());
        let opts = WriteOptions {
            include_config: true,
            include_database: false,
            include_logs: true,
            user_notes: "audit test notes".to_string(),
            log_file_path: Some(log_path),
        };
        let included = write_support_zip(&mut buf, Some(&cfg), None, "v0.5.0-test", &opts)
            .expect("write_support_zip");
        assert!(
            included.contains(&"config-backup.json".to_string()),
            "included={included:?}"
        );
        assert!(
            included.contains(&"towncrier.log".to_string()),
            "included={included:?}"
        );
        assert!(
            included.contains(&"support-manifest.json".to_string()),
            "included={included:?}"
        );

        let arch = parse_archive_bytes(buf.get_ref()).expect("parse_archive_bytes");
        assert!(arch.bundle.is_some());
        let manifest = arch.manifest.expect("manifest");
        assert_eq!(manifest.app_version, "v0.5.0-test");
        assert!(arch.has_log_file);

        let now = Utc
            .with_ymd_and_hms(2026, 12, 9, 10, 20, 30)
            .single()
            .expect("valid timestamp");
        let name = default_zip_filename(now, "v0.5.0-test");
        assert_eq!(name, "towncrier-backup-2026-12-09-102030-v0.5.0-test.zip");
    }

    #[test]
    fn parse_archive_bytes_rejects_oversized_zip_entry() {
        let mut buf = Cursor::new(Vec::new());
        {
            let mut zw = ZipWriter::new(&mut buf);
            zw.start_file("config-backup.json", SimpleFileOptions::default())
                .expect("start_file");
            let oversized = vec![b'a'; (MAX_CONFIG_BYTES as usize) + 1024];
            zw.write_all(&oversized).expect("write oversized");
            zw.finish().expect("finish zip");
        }

        let err = parse_archive_bytes(buf.get_ref()).expect_err("expected error");
        let msg = err.to_string();
        assert!(
            msg.contains("exceeds maximum allowed size"),
            "unexpected error: {msg}"
        );
    }

    #[test]
    fn write_support_zip_and_parse_with_database_and_rotated_logs() {
        let dir = TempDir::new().expect("tempdir");
        let log_path = dir.path().join("towncrier.log");
        fs::write(&log_path, b"active log\n").expect("write active log");

        let rotated_zip = dir.path().join("towncrier-2026-12-01T00-00-00.000.zip");
        {
            let f = fs::File::create(&rotated_zip).expect("create rotated zip");
            let mut zw = ZipWriter::new(f);
            zw.start_file("old.log", SimpleFileOptions::default())
                .expect("start_file");
            zw.write_all(b"old log").expect("write old log");
            zw.finish().expect("finish rotated zip");
        }

        let db_path = dir.path().join("events.db");
        let backend =
            tc_eventlog::SqliteBackend::new(&db_path.to_string_lossy()).expect("sqlite backend");
        let elog = EventLogManager::new(
            tc_eventlog::RetentionPolicy::default(),
            vec![std::sync::Arc::new(backend)],
        );

        let mut buf = Cursor::new(Vec::new());
        let opts = WriteOptions {
            include_config: true,
            include_database: true,
            include_logs: true,
            user_notes: "  hello notes  ".to_string(),
            log_file_path: Some(log_path),
        };
        let included = write_support_zip(&mut buf, None, Some(&elog), "0.6.0", &opts)
            .expect("write_support_zip");
        assert!(included.contains(&"support-notes.txt".to_string()));
        assert!(included.contains(&"config-backup.json".to_string()));
        assert!(included.contains(&"towncrier.log".to_string()));
        assert!(included.iter().any(|f| f.starts_with("logs/")));
        assert!(included.contains(&"events.db".to_string()));
        assert!(included.contains(&"support-manifest.json".to_string()));

        let arch = parse_archive_bytes(buf.get_ref()).expect("parse_archive_bytes");
        assert!(arch.bundle.is_some());
        assert!(arch.manifest.is_some());
        assert!(arch.has_log_file);
        assert!(!arch.database_bytes.is_empty());
        assert_eq!(
            arch.manifest.as_ref().unwrap().db_schema_version,
            tc_eventlog::CURRENT_SCHEMA_VERSION
        );
        assert_eq!(
            arch.manifest.as_ref().unwrap().config_schema_version,
            tc_config::CURRENT_VERSION
        );

        // Verify empty selection error
        let mut empty_buf = Cursor::new(Vec::new());
        let err = write_support_zip(&mut empty_buf, None, None, "", &WriteOptions::default())
            .expect_err("expected NoItemsSelected");
        assert!(matches!(err, BackupError::NoItemsSelected));

        // Verify standalone JSON fallback
        let cfg_bytes = tc_config::export_backup(&Config::default(), "v1.0.0").expect("export");
        let json_arch = parse_archive_bytes(&cfg_bytes).expect("parse json fallback");
        assert!(json_arch.bundle.is_some());
        assert!(json_arch.manifest.is_none());
        assert!(json_arch.database_bytes.is_empty());
        assert!(!json_arch.has_log_file);

        // Verify default version fallback
        let now = Utc
            .with_ymd_and_hms(2026, 12, 9, 10, 20, 30)
            .single()
            .expect("valid timestamp");
        assert_eq!(
            default_zip_filename(now, "  "),
            "towncrier-backup-2026-12-09-102030-v0.1.0-dev.zip"
        );
    }

    #[test]
    fn parse_archive_bytes_edge_cases() {
        assert!(matches!(parse_archive_bytes(&[]), Err(BackupError::Empty)));

        // Zip with neither config nor events.db
        let mut buf = Cursor::new(Vec::new());
        {
            let mut zw = ZipWriter::new(&mut buf);
            zw.start_file("readme.txt", SimpleFileOptions::default())
                .expect("start_file");
            zw.write_all(b"hello").expect("write");
            zw.finish().expect("finish");
        }
        assert!(matches!(
            parse_archive_bytes(buf.get_ref()),
            Err(BackupError::MissingRequiredEntry)
        ));
    }
}
