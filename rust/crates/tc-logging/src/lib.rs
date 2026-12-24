//! Rotating zip-archived log files, application logger management, tail reading,
//! panic recovery logging, and CLI `--log-cwd` flag parsing.
//!
//! Ported from Go packages `pkg/logging` and `internal/logging`.

#![forbid(unsafe_code)]

pub mod global;
pub mod manager;
pub mod rotating;

pub use global::{
    backup_log_files, close, init, init_with_mirror, log_message, log_path, read_tail,
    recover_and_exit, recover_and_log, sync, wait,
};
pub use manager::{AppLogger, MultiLogWriter};
pub use rotating::{
    backup_files, parse_log_cwd_flag, read_tail_file, LogError, NowFn, Options, RotatingFile,
    DEFAULT_MAX_AGE, DEFAULT_MAX_BACKUPS, DEFAULT_MAX_SIZE_BYTES, DEFAULT_TAIL_MAX_BYTES,
};

// Go test inventory:
// `pkg/logging/logging_test.go` (8 tests):
// - [x] TestRotatingFileMidStreamAndZipArchive -> rotating_file_mid_stream_and_zip_archive
// - [x] TestRotatingFileImmediateStartupRollover -> rotating_file_immediate_startup_rollover
// - [x] TestRotatingFileRetentionMaxBackupsAndCollisions -> rotating_file_retention_max_backups_and_collisions
// - [x] TestRotatingFileMaxAgePruning -> rotating_file_max_age_pruning
// - [x] TestRotatingFileCrashRecoveryStartup -> rotating_file_crash_recovery_startup
// - [x] TestRotatingFileConcurrentWriteSyncReadTail -> rotating_file_concurrent_write_sync_read_tail
// - [x] TestAppLoggerMirrorCWDControl -> app_logger_mirror_cwd_control
// - [x] TestParseLogCWDFlag -> parse_log_cwd_flag_tests
// `internal/logging/logger_test.go` (4 tests):
// - [x] TestLoggingInitAndWrite -> logging_init_and_write
// - [x] TestRecoverAndLog -> recover_and_log_test
// - [x] TestReadTail -> read_tail_test
// - [x] TestLoggingDefaultNoCWDAndMirrorFlag -> logging_default_no_cwd_and_mirror_flag
#[cfg(test)]
mod tests {
    use super::*;
    use chrono::{DateTime, TimeZone, Utc};
    use parking_lot::Mutex;
    use std::collections::HashMap;
    use std::fs;
    use std::io::{ErrorKind, Read, Write};
    use std::path::Path;
    use std::sync::atomic::{AtomicI64, Ordering};
    use std::sync::Arc;
    use std::thread;
    use std::time::Duration;
    use tempfile::TempDir;

    /// Serializes tests that touch process CWD or the global `APP_LOGGER` singleton.
    static GLOBAL_AND_CWD_LOCK: Mutex<()> = Mutex::new(());

    struct CwdGuard {
        prev: std::path::PathBuf,
    }

    impl CwdGuard {
        fn enter(dir: &Path) -> Self {
            let prev = std::env::current_dir().expect("get current_dir");
            std::env::set_current_dir(dir).expect("set current_dir");
            Self { prev }
        }
    }

    impl Drop for CwdGuard {
        fn drop(&mut self) {
            let _ = std::env::set_current_dir(&self.prev);
        }
    }

    fn fixed_now(dt: DateTime<Utc>) -> NowFn {
        Arc::new(move || dt)
    }

    fn utc(year: i32, month: u32, day: u32, hour: u32, min: u32, sec: u32) -> DateTime<Utc> {
        Utc.with_ymd_and_hms(year, month, day, hour, min, sec)
            .single()
            .expect("valid UTC timestamp")
    }

    fn read_zip_entries(zip_path: &Path) -> HashMap<String, String> {
        let file = fs::File::open(zip_path).expect("open zip");
        let mut archive = zip::ZipArchive::new(file).expect("read zip archive");
        let mut out = HashMap::new();
        for i in 0..archive.len() {
            let mut entry = archive.by_index(i).expect("open zip entry");
            let mut content = String::new();
            entry.read_to_string(&mut content).expect("read zip entry");
            out.insert(entry.name().to_string(), content);
        }
        out
    }

    #[test]
    fn rotating_file_mid_stream_and_zip_archive() {
        let tmp = TempDir::new().expect("tempdir");
        let log_path = tmp.path().join("towncrier.log");

        let now = utc(2026, 12, 4, 6, 30, 0);
        let mut opts = Options::default_for(&log_path);
        opts.max_size_bytes = 50;
        opts.max_backups = 5;
        opts.max_age = Duration::from_secs(30 * 24 * 60 * 60);
        opts.compress = true;
        opts.now = fixed_now(now);

        let rf = RotatingFile::new(opts).expect("RotatingFile::new");

        let line1 = "first-line-under-limit-12345\n"; // 29 bytes
        rf.write_bytes(line1.as_bytes()).expect("write line1");
        let line2 = "second-line-triggers-rotation!\n"; // 31 bytes -> 60 > 50
        rf.write_bytes(line2.as_bytes()).expect("write line2");

        rf.wait();

        let active_data = fs::read_to_string(&log_path).expect("read active log");
        assert_eq!(active_data, line2);

        let backups = backup_files(&log_path).expect("backup_files");
        assert_eq!(backups.len(), 1, "backups={backups:?}");
        assert_eq!(
            backups[0].file_name().and_then(|s| s.to_str()),
            Some("towncrier-2026-12-04T06-30-00.000.zip")
        );

        let entries = read_zip_entries(&backups[0]);
        assert_eq!(
            entries
                .get("towncrier-2026-12-04T06-30-00.000.log")
                .map(String::as_str),
            Some(line1)
        );

        rf.close().expect("close");
    }

    #[test]
    fn rotating_file_immediate_startup_rollover() {
        let tmp = TempDir::new().expect("tempdir");
        let log_path = tmp.path().join("towncrier.log");
        let seed = "old-log-entry\n".repeat(10);
        fs::write(&log_path, &seed).expect("seed file");

        let now = utc(2026, 12, 4, 7, 0, 0);
        let mut opts = Options::default_for(&log_path);
        opts.max_size_bytes = 50;
        opts.max_backups = 5;
        opts.compress = true;
        opts.now = fixed_now(now);

        let rf = RotatingFile::new(opts).expect("RotatingFile::new");
        rf.write_bytes(b"fresh\n").expect("write fresh");
        rf.wait();

        let active_data = fs::read_to_string(&log_path).expect("read active log");
        assert_eq!(active_data, "fresh\n");

        let backups = backup_files(&log_path).expect("backup_files");
        assert_eq!(backups.len(), 1);
        let entries = read_zip_entries(&backups[0]);
        assert_eq!(
            entries
                .get("towncrier-2026-12-04T07-00-00.000.log")
                .map(String::as_str),
            Some(seed.as_str())
        );

        rf.close().expect("close");
    }

    #[test]
    fn rotating_file_retention_max_backups_and_collisions() {
        let tmp = TempDir::new().expect("tempdir");
        let log_path = tmp.path().join("towncrier.log");

        let fixed = utc(2026, 12, 4, 8, 0, 0);
        let mut opts = Options::default_for(&log_path);
        opts.max_size_bytes = 20;
        opts.max_backups = 3;
        opts.max_age = Duration::from_secs(30 * 24 * 60 * 60);
        opts.compress = true;
        opts.now = fixed_now(fixed);

        let rf = RotatingFile::new(opts).expect("RotatingFile::new");
        for i in 0..6 {
            let msg = format!("rotation-payload-{i:02}\n"); // 20 bytes
            rf.write_bytes(msg.as_bytes()).expect("write payload");
            rf.wait();
        }

        let backups = backup_files(&log_path).expect("backup_files");
        assert_eq!(backups.len(), 3, "backups={backups:?}");

        let want = [
            "towncrier-2026-12-04T08-00-00.000-4.zip",
            "towncrier-2026-12-04T08-00-00.000-3.zip",
            "towncrier-2026-12-04T08-00-00.000-2.zip",
        ];
        for (i, w) in want.iter().enumerate() {
            assert_eq!(
                backups[i].file_name().and_then(|s| s.to_str()),
                Some(*w),
                "backup[{i}]"
            );
        }

        rf.close().expect("close");
    }

    #[test]
    fn rotating_file_max_age_pruning() {
        let tmp = TempDir::new().expect("tempdir");
        let log_path = tmp.path().join("towncrier.log");

        let current = Arc::new(Mutex::new(utc(2026, 12, 4, 12, 0, 0)));
        let current_for_now = Arc::clone(&current);

        let mut opts = Options::default_for(&log_path);
        opts.max_size_bytes = 20;
        opts.max_backups = 10;
        opts.max_age = Duration::from_secs(7 * 24 * 60 * 60);
        opts.compress = true;
        opts.now = Arc::new(move || *current_for_now.lock());

        let rf = RotatingFile::new(opts).expect("RotatingFile::new");
        rf.wait();

        rf.write_bytes(b"01234567890123456789").expect("write 1");
        *current.lock() += chrono::Duration::days(10);
        rf.write_bytes(b"11111111111111111111").expect("write 2");
        rf.wait();

        *current.lock() += chrono::Duration::days(10);
        rf.write_bytes(b"22222222222222222222").expect("write 3");
        rf.wait();

        let backups = backup_files(&log_path).expect("backup_files");
        assert_eq!(backups.len(), 1, "backups={backups:?}");
        assert_eq!(
            backups[0].file_name().and_then(|s| s.to_str()),
            Some("towncrier-2026-12-24T12-00-00.000.zip")
        );

        rf.close().expect("close");
    }

    #[test]
    fn rotating_file_crash_recovery_startup() {
        let tmp = TempDir::new().expect("tempdir");
        let log_path = tmp.path().join("towncrier.log");

        let stale_tmp = tmp.path().join("towncrier-2026-12-01T01-02-03.000.zip.tmp");
        fs::write(&stale_tmp, b"corrupt partial zip").expect("write stale tmp");
        let orphan_log = tmp.path().join("towncrier-2026-12-02T01-02-03.000.log");
        fs::write(&orphan_log, b"orphaned rotated log\n").expect("write orphan log");

        let now = utc(2026, 12, 4, 9, 0, 0);
        let mut opts = Options::default_for(&log_path);
        opts.max_size_bytes = 1024;
        opts.max_backups = 5;
        opts.max_age = Duration::from_secs(30 * 24 * 60 * 60);
        opts.compress = true;
        opts.now = fixed_now(now);

        let rf = RotatingFile::new(opts).expect("RotatingFile::new");
        rf.wait();

        assert!(!stale_tmp.exists(), "expected stale tmp to be deleted");
        assert!(
            !orphan_log.exists(),
            "expected orphan log to be compressed and removed"
        );

        let expected_zip = tmp.path().join("towncrier-2026-12-02T01-02-03.000.zip");
        let entries = read_zip_entries(&expected_zip);
        assert_eq!(
            entries
                .get("towncrier-2026-12-02T01-02-03.000.log")
                .map(String::as_str),
            Some("orphaned rotated log\n")
        );

        rf.close().expect("close");
    }

    #[test]
    fn rotating_file_concurrent_write_sync_read_tail() {
        let tmp = TempDir::new().expect("tempdir");
        let log_path = tmp.path().join("towncrier.log");

        let tick = Arc::new(AtomicI64::new(0));
        let tick_for_now = Arc::clone(&tick);
        let base_time = utc(2026, 12, 4, 10, 0, 0);

        let mut opts = Options::default_for(&log_path);
        opts.max_size_bytes = 128;
        opts.max_backups = 4;
        opts.max_age = Duration::from_secs(30 * 24 * 60 * 60);
        opts.compress = true;
        opts.now = Arc::new(move || {
            let n = tick_for_now.fetch_add(1, Ordering::Relaxed) + 1;
            base_time + chrono::Duration::milliseconds(n)
        });

        let rf = RotatingFile::new(opts).expect("RotatingFile::new");
        let mut handles = Vec::new();
        for g in 0..4 {
            let rf_clone = rf.clone();
            handles.push(thread::spawn(move || {
                for i in 0..30 {
                    let msg = format!("worker-{g}-msg-{i:03}-payload\n");
                    let _ = rf_clone.write_bytes(msg.as_bytes());
                    if i % 10 == 0 {
                        let _ = rf_clone.sync();
                    }
                }
            }));
        }

        let rf_reader = rf.clone();
        handles.push(thread::spawn(move || {
            for _ in 0..40 {
                let _ = rf_reader.read_tail(256);
                thread::sleep(Duration::from_millis(1));
            }
        }));

        for h in handles {
            h.join().expect("thread join");
        }
        rf.close().expect("close");

        let backups = backup_files(&log_path).expect("backup_files");
        assert!(
            !backups.is_empty() && backups.len() <= 4,
            "expected 1..=4 retained backups, got {}",
            backups.len()
        );
    }

    #[test]
    fn app_logger_mirror_cwd_control() {
        let _guard = GLOBAL_AND_CWD_LOCK.lock();
        let cwd = TempDir::new().expect("cwd tempdir");
        let _cwd_guard = CwdGuard::enter(cwd.path());

        let log_dir = TempDir::new().expect("log tempdir");
        let primary_path = log_dir.path().join("towncrier.log");

        let app_log = AppLogger::new("com.github.mrpoundsign.towncrier.test", "towncrier.log");
        let got_path = app_log.init(Some(&primary_path)).expect("init");
        assert_eq!(got_path, primary_path);
        app_log.write_message("default-no-cwd-mirror");
        app_log.close();

        let cwd_log_path = cwd.path().join("towncrier.log");
        assert!(
            !cwd_log_path.exists(),
            "expected no CWD log file by default"
        );

        app_log
            .init_with_mirror(Some(&primary_path), true)
            .expect("init_with_mirror");
        app_log.write_message("cwd-mirror-enabled");
        app_log.close();

        let cwd_content = fs::read_to_string(&cwd_log_path).expect("read CWD mirror log");
        assert!(
            cwd_content.contains("cwd-mirror-enabled"),
            "got {cwd_content:?}"
        );
    }

    #[test]
    fn parse_log_cwd_flag_tests() {
        let cases: Vec<(&str, Vec<&str>, bool)> = vec![
            ("absent", vec!["towncrier"], false),
            ("single dash", vec!["towncrier", "-log-cwd"], true),
            ("double dash", vec!["towncrier", "--log-cwd"], true),
            ("single dash true", vec!["towncrier", "-log-cwd=true"], true),
            (
                "single dash false",
                vec!["towncrier", "-log-cwd", "-log-cwd=false"],
                false,
            ),
            ("double dash 1", vec!["towncrier", "--log-cwd=1"], true),
            ("double dash 0", vec!["towncrier", "--log-cwd=0"], false),
        ];

        for (name, args, want) in cases {
            assert_eq!(
                parse_log_cwd_flag(&args),
                want,
                "case {name}: parse_log_cwd_flag({args:?})"
            );
        }
    }

    #[test]
    fn logging_init_and_write() {
        let _guard = GLOBAL_AND_CWD_LOCK.lock();
        let tmp = TempDir::new().expect("tempdir");
        let log_path = tmp.path().join("test.log");

        let path = init(Some(&log_path)).expect("init failed");
        assert_eq!(path, log_path);

        log_message("Hello test log 42");
        sync();

        let content = fs::read_to_string(&log_path).expect("read log file");
        assert!(
            content.contains("Hello test log 42"),
            "expected message in log, got: {content}"
        );

        close();
    }

    #[test]
    fn recover_and_log_test() {
        let _guard = GLOBAL_AND_CWD_LOCK.lock();
        let tmp = TempDir::new().expect("tempdir");
        let log_path = tmp.path().join("panic.log");

        init(Some(&log_path)).expect("init failed");
        let res: Option<()> = recover_and_log("test-panic", false, || {
            panic!("something went horribly wrong");
        });
        assert!(res.is_none());

        let content = fs::read_to_string(&log_path).expect("read panic log");
        close();

        assert!(
            content.contains("something went horribly wrong"),
            "got: {content}"
        );
        assert!(
            content.contains("FATAL PANIC [test-panic]"),
            "got: {content}"
        );
    }

    #[test]
    fn read_tail_test() {
        let _guard = GLOBAL_AND_CWD_LOCK.lock();
        let tmp = TempDir::new().expect("tempdir");

        let missing_err = read_tail(Some(&tmp.path().join("missing.log")), 0)
            .expect_err("expected NotFound error");
        assert_eq!(missing_err.kind(), ErrorKind::NotFound);

        let small_path = tmp.path().join("small.log");
        fs::write(&small_path, b"line 1\r\nline 2\r\n").expect("write small");
        let (content, truncated) = read_tail(Some(&small_path), 1024).expect("read_tail small");
        assert!(!truncated);
        assert_eq!(content, "line 1\nline 2\n");

        let large_path = tmp.path().join("large.log");
        let mut sb = String::from("partial-first-line-to-drop-completely-when-reading-tail\n");
        for _ in 0..20 {
            sb.push_str("middle log entry payload line\n");
        }
        sb.push_str("newest-tail-entry\n");
        fs::write(&large_path, sb.as_bytes()).expect("write large");

        let (tail, truncated) = read_tail(Some(&large_path), 128).expect("read_tail large");
        assert!(truncated);
        assert!(
            !tail.contains("partial-first-line"),
            "expected partial leading line discarded, got {tail:?}"
        );
        assert!(
            tail.starts_with("middle log entry payload line\n"),
            "expected clean line boundary, got {tail:?}"
        );
        assert!(
            tail.contains("newest-tail-entry"),
            "expected newest entry, got {tail:?}"
        );
    }

    #[test]
    fn logging_default_no_cwd_and_mirror_flag() {
        let _guard = GLOBAL_AND_CWD_LOCK.lock();
        let cwd = TempDir::new().expect("cwd tempdir");
        let _cwd_guard = CwdGuard::enter(cwd.path());

        let log_dir = TempDir::new().expect("log tempdir");
        let log_path = log_dir.path().join("towncrier.log");

        init(Some(&log_path)).expect("init failed");
        log_message("no-cwd-mirror-message");
        close();

        let cwd_log_path = cwd.path().join("towncrier.log");
        assert!(!cwd_log_path.exists(), "expected no CWD towncrier.log");

        init_with_mirror(Some(&log_path), true).expect("init_with_mirror failed");
        log_message("with-cwd-mirror-message");
        close();

        let mut data = String::new();
        fs::File::open(&cwd_log_path)
            .expect("open CWD log")
            .read_to_string(&mut data)
            .expect("read CWD log");
        assert!(data.contains("with-cwd-mirror-message"), "got {data:?}");

        // Also ensure MultiLogWriter implements Write directly.
        let mut writer = MultiLogWriter::stderr_only();
        let _ = writer.flush();
    }
}
