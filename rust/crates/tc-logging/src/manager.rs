use crate::rotating::{
    absolute_path, backup_files, paths_equal, read_tail_file, LogError, Options, RotatingFile,
};
use chrono::Utc;
use parking_lot::Mutex;
use std::any::Any;
use std::backtrace::Backtrace;
use std::io::{self, Write};
use std::path::{Path, PathBuf};

/// Writer that fans out log output to stderr (when enabled), an optional CWD mirror
/// rotating file, and the primary rotating log file.
#[derive(Clone)]
pub struct MultiLogWriter {
    also_stderr: bool,
    mirror: Option<RotatingFile>,
    primary: Option<RotatingFile>,
}

impl MultiLogWriter {
    /// Creates a writer that emits only to stderr.
    pub fn stderr_only() -> Self {
        Self {
            also_stderr: true,
            mirror: None,
            primary: None,
        }
    }
}

impl Write for MultiLogWriter {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        if self.also_stderr {
            let _ = io::stderr().write(buf);
        }
        if let Some(mirror) = &self.mirror {
            let _ = mirror.write_bytes(buf);
        }
        if let Some(primary) = &self.primary {
            primary.write_bytes(buf)
        } else if self.also_stderr {
            Ok(buf.len())
        } else {
            io::stderr().write(buf)
        }
    }

    fn flush(&mut self) -> io::Result<()> {
        if self.also_stderr {
            let _ = io::stderr().flush();
        }
        if let Some(mirror) = &self.mirror {
            let _ = mirror.sync();
        }
        if let Some(primary) = &self.primary {
            primary.sync()?;
        }
        Ok(())
    }
}

struct AppLoggerState {
    primary: Option<RotatingFile>,
    mirror: Option<RotatingFile>,
    log_path: Option<PathBuf>,
    also_stderr: bool,
}

/// Manages an application's primary rotating log file, optional CWD mirror,
/// stderr output, tail reading, and panic recovery.
pub struct AppLogger {
    app_dir_name: String,
    file_name: String,
    state: Mutex<AppLoggerState>,
}

impl AppLogger {
    /// Creates an [`AppLogger`] targeting `<config_dir>/<app_dir_name>/logs/<file_name>`.
    pub fn new(app_dir_name: impl Into<String>, file_name: impl Into<String>) -> Self {
        Self {
            app_dir_name: app_dir_name.into(),
            file_name: file_name.into(),
            state: Mutex::new(AppLoggerState {
                primary: None,
                mirror: None,
                log_path: None,
                also_stderr: true,
            }),
        }
    }

    /// Returns the default persistent log path inside the user config directory.
    pub fn default_log_path(&self) -> PathBuf {
        match dirs::config_dir() {
            Some(dir) if !dir.to_string_lossy().trim().is_empty() => dir
                .join(&self.app_dir_name)
                .join("logs")
                .join(&self.file_name),
            _ => PathBuf::from(&self.file_name),
        }
    }

    /// Initializes application logging to `custom_path` (or [`Self::default_log_path`] if
    /// `None`/empty) and stderr without creating a CWD mirror file.
    pub fn init(&self, custom_path: Option<&Path>) -> Result<PathBuf, LogError> {
        self.init_with_mirror(custom_path, false)
    }

    /// Initializes application logging with default rotation settings and, when `mirror_cwd`
    /// is `true`, also writes a rotating mirror log in the current working directory.
    pub fn init_with_mirror(
        &self,
        custom_path: Option<&Path>,
        mirror_cwd: bool,
    ) -> Result<PathBuf, LogError> {
        let target =
            normalize_optional_path(custom_path).unwrap_or_else(|| self.default_log_path());

        let mut opts = Options::default_for(&target);
        if mirror_cwd {
            let local_path = absolute_path(Path::new(&self.file_name));
            let abs_target = absolute_path(&target);
            if !paths_equal(&local_path, &abs_target) {
                opts.mirror_path = Some(local_path);
            }
        }

        self.init_with_options(opts)
    }

    /// Initializes application logging using the supplied rotation and mirror options.
    pub fn init_with_options(&self, mut opts: Options) -> Result<PathBuf, LogError> {
        let mut state = self.state.lock();
        if state.primary.is_some() {
            return Ok(state
                .log_path
                .clone()
                .unwrap_or_else(|| self.default_log_path()));
        }

        if opts.path.to_string_lossy().trim().is_empty() {
            opts.path = self.default_log_path();
        }

        let primary = RotatingFile::new(opts.clone())?;

        let mirror = if let Some(mirror_path) = opts.mirror_path.as_deref() {
            let trimmed = mirror_path.to_string_lossy().trim().to_string();
            if !trimmed.is_empty() && !paths_equal(Path::new(&trimmed), &opts.path) {
                let mut mirror_opts = opts.clone();
                mirror_opts.path = PathBuf::from(trimmed);
                mirror_opts.mirror_path = None;
                RotatingFile::new(mirror_opts).ok()
            } else {
                None
            }
        } else {
            None
        };

        let active_path = opts.path;
        state.primary = Some(primary);
        state.mirror = mirror;
        state.log_path = Some(active_path.clone());
        state.also_stderr = opts.also_stderr;
        Ok(active_path)
    }

    /// Returns the currently active persistent log file path, or [`Self::default_log_path`]
    /// if uninitialized.
    pub fn log_path(&self) -> PathBuf {
        let state = self.state.lock();
        state
            .log_path
            .clone()
            .unwrap_or_else(|| self.default_log_path())
    }

    /// Returns a [`MultiLogWriter`] targeting the currently active log file(s) and stderr.
    pub fn writer(&self) -> MultiLogWriter {
        let state = self.state.lock();
        MultiLogWriter {
            also_stderr: state.also_stderr,
            mirror: state.mirror.clone(),
            primary: state.primary.clone(),
        }
    }

    /// Writes a timestamped log line through the active writer (or stderr if uninitialized).
    pub fn write_message(&self, msg: &str) {
        let ts = Utc::now().format("%Y/%m/%d %H:%M:%S%.6f");
        let line = format!("{ts} {msg}\n");
        let mut writer = self.writer();
        let _ = writer.write_all(line.as_bytes());
    }

    /// Flushes pending buffered writes on the active log file(s) to disk.
    pub fn sync(&self) {
        let (primary, mirror) = {
            let state = self.state.lock();
            (state.primary.clone(), state.mirror.clone())
        };
        if let Some(p) = primary {
            let _ = p.sync();
        }
        if let Some(m) = mirror {
            let _ = m.sync();
        }
    }

    /// Blocks until background log compression and pruning tasks complete.
    pub fn wait(&self) {
        let (primary, mirror) = {
            let state = self.state.lock();
            (state.primary.clone(), state.mirror.clone())
        };
        if let Some(p) = primary {
            p.wait();
        }
        if let Some(m) = mirror {
            m.wait();
        }
    }

    /// Flushes, closes, and waits for all background rotation tasks on the active log file(s).
    pub fn close(&self) {
        let (primary, mirror) = {
            let mut state = self.state.lock();
            state.log_path = None;
            state.also_stderr = true;
            (state.primary.take(), state.mirror.take())
        };
        if let Some(p) = primary {
            let _ = p.close();
        }
        if let Some(m) = mirror {
            let _ = m.close();
        }
    }

    /// Flushes buffered writes and reads up to the final `max_bytes` of `path`
    /// (or [`Self::log_path`] if `None`/empty).
    pub fn read_tail(&self, path: Option<&Path>, max_bytes: u64) -> io::Result<(String, bool)> {
        let (primary, active_path) = {
            let state = self.state.lock();
            (state.primary.clone(), state.log_path.clone())
        };

        let target = normalize_optional_path(path)
            .or(active_path)
            .unwrap_or_else(|| self.default_log_path());

        if let Some(p) = primary {
            if paths_equal(&target, p.path()) {
                return p.read_tail(max_bytes);
            }
        }
        read_tail_file(target, max_bytes)
    }

    /// Returns rotated backup file paths for `path` (or [`Self::log_path`] if `None`/empty),
    /// waiting for any in-flight archive compression if `path` matches the active log.
    pub fn backup_log_files(&self, path: Option<&Path>) -> Vec<PathBuf> {
        let (primary, active_path) = {
            let state = self.state.lock();
            (state.primary.clone(), state.log_path.clone())
        };

        let target = normalize_optional_path(path)
            .or(active_path)
            .unwrap_or_else(|| self.default_log_path());

        if let Some(p) = primary {
            if paths_equal(&target, p.path()) {
                let _ = p.sync();
                p.wait();
            }
        }

        backup_files(target).unwrap_or_default()
    }

    /// Logs a recovered panic payload and stack trace, flushes the log, and optionally re-panics.
    pub fn handle_panic(&self, context: &str, payload: Box<dyn Any + Send>, rethrow: bool) {
        let msg = format_panic_payload(payload.as_ref());
        let bt = Backtrace::force_capture();
        self.write_message(&format!(
            "FATAL PANIC [{context}]: {msg}\nStack trace:\n{bt}"
        ));
        self.sync();
        if rethrow {
            std::panic::resume_unwind(payload);
        }
    }

    /// Logs a recovered panic payload and stack trace, closes the log, and exits with code 1.
    pub fn handle_fatal_panic(&self, context: &str, payload: Box<dyn Any + Send>) -> ! {
        let msg = format_panic_payload(payload.as_ref());
        let bt = Backtrace::force_capture();
        self.write_message(&format!(
            "FATAL PANIC [{context}]: {msg}\nStack trace:\n{bt}"
        ));
        self.close();
        std::process::exit(1);
    }

    /// Runs `f`, catching panics, writing a stack trace to the log, flushing, and optionally
    /// re-panicking.
    pub fn recover_and_log<F, R>(&self, context: &str, rethrow: bool, f: F) -> Option<R>
    where
        F: FnOnce() -> R,
    {
        match std::panic::catch_unwind(std::panic::AssertUnwindSafe(f)) {
            Ok(val) => Some(val),
            Err(payload) => {
                self.handle_panic(context, payload, rethrow);
                None
            }
        }
    }

    /// Runs `f`, catching panics, writing a stack trace to the log, closing the log, and exiting
    /// with code 1.
    pub fn recover_and_exit<F, R>(&self, context: &str, f: F) -> R
    where
        F: FnOnce() -> R,
    {
        match std::panic::catch_unwind(std::panic::AssertUnwindSafe(f)) {
            Ok(val) => val,
            Err(payload) => self.handle_fatal_panic(context, payload),
        }
    }
}

fn normalize_optional_path(path: Option<&Path>) -> Option<PathBuf> {
    let p = path?;
    let trimmed = p.to_string_lossy().trim().to_string();
    if trimmed.is_empty() {
        None
    } else {
        Some(PathBuf::from(trimmed))
    }
}

fn format_panic_payload(payload: &(dyn Any + Send)) -> String {
    if let Some(s) = payload.downcast_ref::<&str>() {
        (*s).to_string()
    } else if let Some(s) = payload.downcast_ref::<String>() {
        s.clone()
    } else {
        "unknown panic".to_string()
    }
}
