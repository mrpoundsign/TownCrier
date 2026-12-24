use chrono::{DateTime, Datelike, NaiveDateTime, Timelike, Utc};
use parking_lot::{Condvar, Mutex};
use std::fmt;
use std::fs::{self, File, OpenOptions};
use std::io::{self, Read, Seek, SeekFrom, Write};
use std::path::{Component, Path, PathBuf};
use std::sync::Arc;
use std::thread;
use std::time::{Duration, SystemTime};
use zip::write::SimpleFileOptions;
use zip::{CompressionMethod, ZipWriter};

/// Default maximum size of an active log file before rotation (10 MiB).
pub const DEFAULT_MAX_SIZE_BYTES: u64 = 10 * 1024 * 1024;
/// Default number of rotated log archives to retain.
pub const DEFAULT_MAX_BACKUPS: usize = 5;
/// Default maximum age of rotated log archives before pruning (30 days).
pub const DEFAULT_MAX_AGE: Duration = Duration::from_secs(30 * 24 * 60 * 60);
/// Maximum number of trailing bytes read by [`read_tail_file`] when `max_bytes == 0`.
pub const DEFAULT_TAIL_MAX_BYTES: u64 = 64 * 1024;

const BACKUP_TIME_FORMAT: &str = "%Y-%m-%dT%H-%M-%S%.3f";
const BACKUP_TIME_LEN: usize = 23; // "2006-01-02T15-04-05.000"

/// Clock provider returning the current UTC timestamp.
pub type NowFn = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;

/// Errors returned by rotating file initialization and backup listing.
#[derive(Debug, thiserror::Error)]
pub enum LogError {
    #[error("log path cannot be empty")]
    EmptyPath,
    #[error("create log dir: {0}")]
    CreateDir(#[source] io::Error),
    #[error("open log file: {0}")]
    OpenFile(#[source] io::Error),
    #[error("io error: {0}")]
    Io(#[from] io::Error),
}

/// Configures a rotating log file and optional [`crate::AppLogger`] behavior.
#[derive(Clone)]
pub struct Options {
    pub path: PathBuf,
    pub max_size_bytes: u64,
    pub max_backups: usize,
    pub max_age: Duration,
    pub compress: bool,
    pub mirror_path: Option<PathBuf>,
    pub also_stderr: bool,
    pub now: NowFn,
}

impl fmt::Debug for Options {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Options")
            .field("path", &self.path)
            .field("max_size_bytes", &self.max_size_bytes)
            .field("max_backups", &self.max_backups)
            .field("max_age", &self.max_age)
            .field("compress", &self.compress)
            .field("mirror_path", &self.mirror_path)
            .field("also_stderr", &self.also_stderr)
            .finish_non_exhaustive()
    }
}

impl Options {
    /// Returns standard production defaults for the given log file path.
    pub fn default_for(path: impl Into<PathBuf>) -> Self {
        Self {
            path: path.into(),
            max_size_bytes: DEFAULT_MAX_SIZE_BYTES,
            max_backups: DEFAULT_MAX_BACKUPS,
            max_age: DEFAULT_MAX_AGE,
            compress: true,
            mirror_path: None,
            also_stderr: true,
            now: Arc::new(Utc::now),
        }
    }
}

struct RotatingState {
    file: Option<File>,
    size: u64,
    closed: bool,
}

struct RotatingFileInner {
    state: Mutex<RotatingState>,
    archive_mu: Mutex<()>,
    wg_count: Mutex<usize>,
    wg_cv: Condvar,
    path: PathBuf,
    dir: PathBuf,
    stem: String,
    ext: String,
    max_size: u64,
    max_backups: usize,
    max_age: Duration,
    compress: bool,
    now: NowFn,
}

struct TaskGuard {
    inner: Arc<RotatingFileInner>,
}

impl Drop for TaskGuard {
    fn drop(&mut self) {
        let mut count = self.inner.wg_count.lock();
        *count = count.saturating_sub(1);
        if *count == 0 {
            self.inner.wg_cv.notify_all();
        }
    }
}

#[derive(Debug, Clone)]
struct BackupEntry {
    path: PathBuf,
    name: String,
    ts: DateTime<Utc>,
    seq: usize,
    compressed: bool,
}

/// Thread-safe rotating log file writer that archives rotated logs to timestamped `.zip` files
/// and prunes expired or excess backups in a background thread.
#[derive(Clone)]
pub struct RotatingFile {
    inner: Arc<RotatingFileInner>,
}

impl RotatingFile {
    /// Opens (or creates) the active log file, cleans stale `.zip.tmp` files, rotates
    /// immediately if the existing file already meets `max_size_bytes`, and compresses
    /// any orphaned uncompressed rotated logs in the background.
    pub fn new(opts: Options) -> Result<Self, LogError> {
        let trimmed = opts.path.to_string_lossy().trim().to_string();
        if trimmed.is_empty() {
            return Err(LogError::EmptyPath);
        }
        let clean_path = PathBuf::from(trimmed);

        let dir = clean_path
            .parent()
            .filter(|p| !p.as_os_str().is_empty())
            .map(Path::to_path_buf)
            .unwrap_or_else(|| PathBuf::from("."));
        fs::create_dir_all(&dir).map_err(LogError::CreateDir)?;

        let base = clean_path
            .file_name()
            .map(|n| n.to_string_lossy().into_owned())
            .unwrap_or_default();
        let (stem, ext) = split_stem_ext(&base);

        let inner = Arc::new(RotatingFileInner {
            state: Mutex::new(RotatingState {
                file: None,
                size: 0,
                closed: false,
            }),
            archive_mu: Mutex::new(()),
            wg_count: Mutex::new(0),
            wg_cv: Condvar::new(),
            path: clean_path,
            dir,
            stem: stem.to_string(),
            ext: ext.to_string(),
            max_size: opts.max_size_bytes,
            max_backups: opts.max_backups,
            max_age: opts.max_age,
            compress: opts.compress,
            now: opts.now,
        });

        inner.clean_stale_temp_files();

        if let Ok(meta) = fs::metadata(&inner.path) {
            if inner.max_size > 0 && meta.len() >= inner.max_size {
                let rotated_path = inner.next_rotated_path((inner.now)());
                // If rename fails (e.g. external handle on Windows), continue appending.
                let _ = fs::rename(&inner.path, rotated_path);
            }
        }

        let file = OpenOptions::new()
            .create(true)
            .append(true)
            .open(&inner.path)
            .map_err(LogError::OpenFile)?;
        let size = file.metadata().map(|m| m.len()).unwrap_or(0);

        {
            let mut state = inner.state.lock();
            state.file = Some(file);
            state.size = size;
            Self::enqueue_maintenance_locked(&inner, &state);
        }

        Ok(Self { inner })
    }

    /// Returns the active log file path.
    pub fn path(&self) -> &Path {
        &self.inner.path
    }

    /// Appends `buf` to the active log file, rotating beforehand if the write would exceed
    /// `max_size_bytes`.
    pub fn write_bytes(&self, buf: &[u8]) -> io::Result<usize> {
        let mut state = self.inner.state.lock();
        if state.closed || state.file.is_none() {
            return Err(io::Error::new(
                io::ErrorKind::BrokenPipe,
                "rotating log file is closed",
            ));
        }

        if self.inner.max_size > 0
            && state.size > 0
            && state.size.saturating_add(buf.len() as u64) > self.inner.max_size
        {
            if let Err(_rot_err) = self.inner.rotate_locked(&mut state) {
                if state.file.is_none() {
                    let f = OpenOptions::new()
                        .create(true)
                        .append(true)
                        .open(&self.inner.path)?;
                    state.size = f.metadata().map(|m| m.len()).unwrap_or(0);
                    state.file = Some(f);
                }
            }
        }

        let file = state
            .file
            .as_mut()
            .ok_or_else(|| io::Error::new(io::ErrorKind::BrokenPipe, "log file unavailable"))?;
        let n = file.write(buf)?;
        state.size = state.size.saturating_add(n as u64);
        Ok(n)
    }

    /// Flushes buffered writes on the active log file to disk.
    pub fn sync(&self) -> io::Result<()> {
        let mut state = self.inner.state.lock();
        if let Some(file) = state.file.as_mut() {
            file.flush()?;
            file.sync_all()?;
        }
        Ok(())
    }

    /// Blocks until all in-flight background compression and pruning tasks complete.
    pub fn wait(&self) {
        let mut count = self.inner.wg_count.lock();
        while *count > 0 {
            self.inner.wg_cv.wait(&mut count);
        }
    }

    /// Flushes and closes the active log file, then waits for background compression and pruning.
    pub fn close(&self) -> io::Result<()> {
        let close_res = {
            let mut state = self.inner.state.lock();
            if state.closed {
                None
            } else {
                state.closed = true;
                if let Some(mut file) = state.file.take() {
                    let _ = file.flush();
                    Some(file.sync_all())
                } else {
                    Some(Ok(()))
                }
            }
        };
        self.wait();
        close_res.unwrap_or(Ok(()))
    }

    /// Flushes and reads up to the final `max_bytes` of the active log file while holding
    /// the writer lock so Windows file-rename operations during rotation cannot conflict.
    pub fn read_tail(&self, max_bytes: u64) -> io::Result<(String, bool)> {
        let mut state = self.inner.state.lock();
        if let Some(file) = state.file.as_mut() {
            let _ = file.flush();
            let _ = file.sync_all();
        }
        read_tail_file(&self.inner.path, max_bytes)
    }

    fn enqueue_maintenance_locked(inner: &Arc<RotatingFileInner>, state: &RotatingState) {
        if state.closed {
            return;
        }
        {
            let mut count = inner.wg_count.lock();
            *count += 1;
        }
        let cloned = Arc::clone(inner);
        let spawn_res = thread::Builder::new()
            .name("tc-log-rotate".to_string())
            .spawn(move || {
                let _guard = TaskGuard {
                    inner: Arc::clone(&cloned),
                };
                cloned.run_maintenance();
            });
        if spawn_res.is_err() {
            // Fall back to synchronous maintenance if thread creation fails.
            let _guard = TaskGuard {
                inner: Arc::clone(inner),
            };
            inner.run_maintenance();
        }
    }
}

impl Write for RotatingFile {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        self.write_bytes(buf)
    }

    fn flush(&mut self) -> io::Result<()> {
        self.sync()
    }
}

impl Write for &RotatingFile {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        self.write_bytes(buf)
    }

    fn flush(&mut self) -> io::Result<()> {
        self.sync()
    }
}

impl RotatingFileInner {
    fn rotate_locked(self: &Arc<Self>, state: &mut RotatingState) -> io::Result<()> {
        if let Some(mut file) = state.file.take() {
            let _ = file.flush();
            let _ = file.sync_all();
        }

        let rotated_path = self.next_rotated_path((self.now)());
        fs::rename(&self.path, rotated_path)?;

        let file = OpenOptions::new()
            .create(true)
            .write(true)
            .truncate(true)
            .open(&self.path)?;
        state.file = Some(file);
        state.size = 0;
        RotatingFile::enqueue_maintenance_locked(self, state);
        Ok(())
    }

    fn run_maintenance(&self) {
        let _archive_guard = self.archive_mu.lock();

        let Ok(mut entries) = list_backup_entries(&self.dir, &self.stem, &self.ext) else {
            return;
        };

        if self.compress {
            for entry in &entries {
                if entry.compressed {
                    continue;
                }
                let zip_name = if self.ext.is_empty() {
                    format!("{}.zip", entry.name)
                } else {
                    format!(
                        "{}.zip",
                        entry.name.strip_suffix(&self.ext).unwrap_or(&entry.name)
                    )
                };
                let zip_path = self.dir.join(zip_name);
                if zip_path.exists() {
                    let _ = fs::remove_file(&entry.path);
                    continue;
                }
                if compress_file_to_zip(&entry.path, &zip_path).is_ok() {
                    let _ = fs::remove_file(&entry.path);
                }
            }
            let Ok(refreshed) = list_backup_entries(&self.dir, &self.stem, &self.ext) else {
                return;
            };
            entries = refreshed;
        }

        self.prune_entries(&entries);
    }

    fn prune_entries(&self, entries: &[BackupEntry]) {
        if entries.is_empty() {
            return;
        }
        let now = (self.now)();
        let max_age_chrono = if self.max_age.is_zero() {
            None
        } else {
            chrono::Duration::from_std(self.max_age).ok()
        };

        let mut kept = 0usize;
        for entry in entries {
            let too_old = max_age_chrono
                .map(|max_age| now.signed_duration_since(entry.ts) > max_age)
                .unwrap_or(false);
            let too_many = self.max_backups > 0 && kept >= self.max_backups;
            if too_old || too_many {
                let _ = fs::remove_file(&entry.path);
                continue;
            }
            kept += 1;
        }
    }

    fn clean_stale_temp_files(&self) {
        let Ok(dir_entries) = fs::read_dir(&self.dir) else {
            return;
        };
        let prefix = format!("{}-", self.stem);
        for de in dir_entries.flatten() {
            if let Ok(ft) = de.file_type() {
                if ft.is_dir() {
                    continue;
                }
            }
            let name = de.file_name().to_string_lossy().into_owned();
            if !name.starts_with(&prefix) {
                continue;
            }
            let Some(trimmed) = name.strip_suffix(".zip.tmp") else {
                continue;
            };
            let candidate = format!("{trimmed}.zip");
            if parse_backup_filename(&candidate, &self.stem, &self.ext).is_some() {
                let _ = fs::remove_file(de.path());
            }
        }
    }

    fn next_rotated_path(&self, ts: DateTime<Utc>) -> PathBuf {
        let ts_str = ts.format(BACKUP_TIME_FORMAT).to_string();
        let target_ts = NaiveDateTime::parse_from_str(&ts_str, BACKUP_TIME_FORMAT)
            .ok()
            .map(|n| n.and_utc());

        let mut max_seq: Option<usize> = None;
        if let (Some(target), Ok(entries)) = (
            target_ts,
            list_backup_entries(&self.dir, &self.stem, &self.ext),
        ) {
            for e in entries {
                if e.ts == target {
                    max_seq = Some(max_seq.map_or(e.seq, |cur| cur.max(e.seq)));
                }
            }
        }

        let start_seq = match max_seq {
            None => {
                let base = format!("{}-{}", self.stem, ts_str);
                if !self.backup_exists(&base) {
                    return self.dir.join(format!("{base}{}", self.ext));
                }
                1
            }
            Some(s) => s + 1,
        };

        for seq in start_seq.. {
            let cand = format!("{}-{}-{seq}", self.stem, ts_str);
            if !self.backup_exists(&cand) {
                return self.dir.join(format!("{cand}{}", self.ext));
            }
        }
        unreachable!("sequence counter exhausted")
    }

    fn backup_exists(&self, base_name: &str) -> bool {
        self.dir.join(format!("{base_name}{}", self.ext)).exists()
            || self.dir.join(format!("{base_name}.zip")).exists()
    }
}

pub(crate) fn split_stem_ext(base: &str) -> (&str, &str) {
    match base.rfind('.') {
        Some(idx) => (&base[..idx], &base[idx..]),
        None => (base, ""),
    }
}

pub(crate) fn absolute_path(p: &Path) -> PathBuf {
    let base = if p.is_absolute() {
        p.to_path_buf()
    } else if let Ok(cwd) = std::env::current_dir() {
        cwd.join(p)
    } else {
        p.to_path_buf()
    };
    let mut out = PathBuf::new();
    for comp in base.components() {
        match comp {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other),
        }
    }
    out
}

pub(crate) fn paths_equal(a: &Path, b: &Path) -> bool {
    absolute_path(a)
        .to_string_lossy()
        .eq_ignore_ascii_case(&absolute_path(b).to_string_lossy())
}

fn system_time_to_zip_dt(st: SystemTime) -> zip::DateTime {
    let dt: DateTime<Utc> = st.into();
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

fn compress_file_to_zip(src_path: &Path, dst_zip_path: &Path) -> io::Result<()> {
    let mut src_file = File::open(src_path)?;
    let mod_time = src_file
        .metadata()
        .and_then(|m| m.modified())
        .map(system_time_to_zip_dt)
        .unwrap_or_default();

    let mut tmp_name = dst_zip_path.as_os_str().to_os_string();
    tmp_name.push(".tmp");
    let tmp_path = PathBuf::from(tmp_name);

    let result = (|| -> io::Result<()> {
        let tmp_file = OpenOptions::new()
            .create(true)
            .write(true)
            .truncate(true)
            .open(&tmp_path)?;
        let mut zw = ZipWriter::new(tmp_file);
        let entry_name = src_path
            .file_name()
            .map(|n| n.to_string_lossy().into_owned())
            .unwrap_or_else(|| "log".to_string());
        let opts = SimpleFileOptions::default()
            .compression_method(CompressionMethod::Deflated)
            .last_modified_time(mod_time);
        zw.start_file(entry_name, opts).map_err(io::Error::other)?;
        io::copy(&mut src_file, &mut zw)?;
        drop(src_file);
        let mut finished = zw.finish().map_err(io::Error::other)?;
        finished.flush()?;
        finished.sync_all()?;
        drop(finished);
        fs::rename(&tmp_path, dst_zip_path)?;
        Ok(())
    })();

    if result.is_err() {
        let _ = fs::remove_file(&tmp_path);
    }
    result
}

fn parse_backup_filename(name: &str, stem: &str, ext: &str) -> Option<BackupEntry> {
    let prefix = format!("{stem}-");
    let rest_raw = name.strip_prefix(&prefix)?;

    let (rest, compressed) = if let Some(stripped) = rest_raw.strip_suffix(".zip") {
        (stripped, true)
    } else if !ext.is_empty() {
        (rest_raw.strip_suffix(ext)?, false)
    } else if !rest_raw.contains(".zip.tmp") {
        (rest_raw, false)
    } else {
        return None;
    };

    if rest.len() < BACKUP_TIME_LEN || !rest.is_char_boundary(BACKUP_TIME_LEN) {
        return None;
    }
    let ts_part = &rest[..BACKUP_TIME_LEN];
    let ts_bytes = ts_part.as_bytes();
    if !ts_part.is_ascii()
        || ts_bytes[19] != b'.'
        || !ts_bytes[20..23].iter().all(u8::is_ascii_digit)
    {
        return None;
    }
    let ts = NaiveDateTime::parse_from_str(ts_part, BACKUP_TIME_FORMAT)
        .ok()?
        .and_utc();

    let seq = if rest.len() > BACKUP_TIME_LEN {
        let tail = &rest[BACKUP_TIME_LEN..];
        let seq_part = tail.strip_prefix('-')?;
        if seq_part.is_empty() || !seq_part.bytes().all(|b| b.is_ascii_digit()) {
            return None;
        }
        let parsed: usize = seq_part.parse().ok()?;
        if parsed < 1 {
            return None;
        }
        parsed
    } else {
        0
    };

    Some(BackupEntry {
        path: PathBuf::new(),
        name: name.to_string(),
        ts,
        seq,
        compressed,
    })
}

fn list_backup_entries(dir: &Path, stem: &str, ext: &str) -> io::Result<Vec<BackupEntry>> {
    let mut entries = Vec::new();
    for de in fs::read_dir(dir)? {
        let de = de?;
        if de.file_type()?.is_dir() {
            continue;
        }
        let name = de.file_name().to_string_lossy().into_owned();
        if let Some(mut parsed) = parse_backup_filename(&name, stem, ext) {
            parsed.path = de.path();
            entries.push(parsed);
        }
    }

    // Newest first; break identical timestamp ties by highest sequence number first,
    // and prefer compressed .zip over uncompressed .log if both briefly coexist.
    entries.sort_by(|a, b| {
        b.ts.cmp(&a.ts)
            .then_with(|| b.seq.cmp(&a.seq))
            .then_with(|| b.compressed.cmp(&a.compressed))
            .then_with(|| b.name.cmp(&a.name))
    });

    Ok(entries)
}

/// Returns rotated backup file paths (both `.zip` archives and any pending uncompressed
/// rotated logs) associated with `active_log_path`, ordered newest-first.
pub fn backup_files(active_log_path: impl AsRef<Path>) -> Result<Vec<PathBuf>, LogError> {
    let raw = active_log_path.as_ref().to_string_lossy();
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Ok(Vec::new());
    }
    let clean = Path::new(trimmed);
    let dir = clean
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    let base = clean
        .file_name()
        .map(|n| n.to_string_lossy().into_owned())
        .unwrap_or_default();
    let (stem, ext) = split_stem_ext(&base);

    let entries = list_backup_entries(dir, stem, ext)?;
    Ok(entries.into_iter().map(|e| e.path).collect())
}

/// Reads up to the final `max_bytes` of `path`. When the file exceeds `max_bytes`,
/// discards any partial leading line and returns `truncated = true`.
pub fn read_tail_file(path: impl AsRef<Path>, max_bytes: u64) -> io::Result<(String, bool)> {
    let limit = if max_bytes == 0 {
        DEFAULT_TAIL_MAX_BYTES
    } else {
        max_bytes
    };

    let mut f = File::open(path)?;
    let size = f.metadata()?.len();
    let mut truncated = false;
    if size > limit {
        f.seek(SeekFrom::Start(size - limit))?;
        truncated = true;
    }

    let mut data = Vec::new();
    f.read_to_end(&mut data)?;

    if truncated {
        if let Some(idx) = data.iter().position(|&b| b == b'\n') {
            if idx + 1 < data.len() {
                data.drain(..=idx);
            }
        }
    }

    let content = String::from_utf8_lossy(&data).replace("\r\n", "\n");
    Ok((content, truncated))
}

fn parse_go_bool(s: &str) -> Option<bool> {
    match s {
        "1" | "t" | "T" | "true" | "TRUE" | "True" => Some(true),
        "0" | "f" | "F" | "false" | "FALSE" | "False" => Some(false),
        _ => None,
    }
}

/// Inspects CLI arguments before flag parsing to determine whether `-log-cwd` or
/// `--log-cwd` was enabled.
pub fn parse_log_cwd_flag<S: AsRef<str>>(args: &[S]) -> bool {
    let mut enabled = false;
    for arg in args {
        let s = arg.as_ref();
        if s == "-log-cwd" || s == "--log-cwd" {
            enabled = true;
        } else if let Some(val) = s
            .strip_prefix("-log-cwd=")
            .or_else(|| s.strip_prefix("--log-cwd="))
        {
            if let Some(parsed) = parse_go_bool(val) {
                enabled = parsed;
            }
        }
    }
    enabled
}
