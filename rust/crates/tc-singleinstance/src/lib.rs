//! Single-instance process guard backed by an exclusive OS lockfile (`fs2`),
//! a loopback TCP wakeup endpoint (`127.0.0.1:0` with a 256-bit constant-time
//! token), and a Windows named mutex (`Local\TownCrier.<sha256>`).
//!
//! Go `internal/singleinstance` `Test*` checklist:
//! - [x] `TestAcquirePrimaryAndReacquireAfterClose` -> `test_acquire_primary_and_reacquire_after_close`
//! - [x] `TestSecondaryWakesPrimaryWindow` -> `test_secondary_wakes_primary_window`
//! - [x] `TestSecondaryMinimizedDoesNotWakePrimary` -> `test_secondary_minimized_does_not_wake_primary`
//! - [x] `TestEarlyWakeupBufferedUntilSetOnShow` -> `test_early_wakeup_buffered_until_set_on_show`
//! - [x] `TestInvalidTokenRejected` -> `test_invalid_token_rejected`
//! - [x] `TestStaleInfoFileOverwrittenByNewPrimary` -> `test_stale_info_file_overwritten_by_new_primary`
//! - [x] `TestWakeupSetupFailureStillHoldsExclusiveLock` -> `test_wakeup_setup_failure_still_holds_exclusive_lock`

#![deny(unsafe_code)]

use std::collections::hash_map::RandomState;
use std::fs::{self, File, OpenOptions};
use std::hash::{BuildHasher, Hasher};
use std::io::{self, BufRead, BufReader, Read, Write};
use std::net::{IpAddr, Ipv4Addr, SocketAddr, TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::sync::{Arc, Condvar, Mutex, Once};
use std::thread::{self, JoinHandle};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use fs2::FileExt;
use sha2::{Digest, Sha256};

#[cfg(unix)]
mod lock_unix;
#[cfg(windows)]
#[allow(unsafe_code)]
mod lock_windows;

#[cfg(unix)]
use lock_unix as platform;
#[cfg(windows)]
use lock_windows as platform;

/// Lockfile name created inside the instance directory.
pub const LOCK_FILE_NAME: &str = "instance.lock";
/// Loopback endpoint metadata file name created inside the instance directory.
pub const INFO_FILE_NAME: &str = "instance.json";
const CMD_SHOW: &str = "show";

const CONN_TIMEOUT: Duration = Duration::from_millis(500);
const MAX_CMD_BYTES: u64 = 256;
const MAX_CONCURRENT_CONNS: usize = 16;
const STARTUP_RETRY_COUNT: usize = 10;
const STARTUP_RETRY_DELAY: Duration = Duration::from_millis(50);

/// Errors returned by single-instance lock acquisition, wakeup, or shutdown.
#[derive(Debug, thiserror::Error)]
pub enum SingleInstanceError {
    /// The provided instance lock directory was empty or whitespace-only.
    #[error("instance lock directory is required")]
    EmptyDir,
    /// Underlying filesystem or socket I/O error.
    #[error(transparent)]
    Io(#[from] std::io::Error),
    /// The endpoint info file could not be parsed or contained invalid fields.
    #[error("invalid instance endpoint: {0}")]
    InvalidEndpoint(String),
    /// The running primary instance rejected the wakeup request.
    #[error("instance wakeup rejected")]
    WakeupRejected,
    /// Platform-specific named mutex error.
    #[error("named mutex error: {0}")]
    NamedMutex(String),
}

#[derive(Debug, Clone, PartialEq, Eq)]
struct EndpointInfo {
    addr: String,
    token: String,
    pid: u32,
}

type ShowCallback = Box<dyn Fn() + Send + Sync + 'static>;

struct ShowState {
    on_show: Option<Arc<ShowCallback>>,
    pending_show: bool,
}

struct WaitGroupInner {
    count: usize,
}

struct WaitGroup {
    inner: Mutex<WaitGroupInner>,
    cvar: Condvar,
}

impl WaitGroup {
    fn new() -> Self {
        Self {
            inner: Mutex::new(WaitGroupInner { count: 0 }),
            cvar: Condvar::new(),
        }
    }

    fn add(&self) {
        let mut inner = self.inner.lock().unwrap_or_else(|e| e.into_inner());
        inner.count += 1;
    }

    fn done(&self) {
        let mut inner = self.inner.lock().unwrap_or_else(|e| e.into_inner());
        inner.count = inner.count.saturating_sub(1);
        if inner.count == 0 {
            self.cvar.notify_all();
        }
    }

    fn wait(&self) {
        let mut inner = self.inner.lock().unwrap_or_else(|e| e.into_inner());
        while inner.count > 0 {
            inner = self.cvar.wait(inner).unwrap_or_else(|e| e.into_inner());
        }
    }
}

static TMP_COUNTER: AtomicU64 = AtomicU64::new(0);

struct ActiveConnGuard {
    active: Arc<AtomicUsize>,
    wg: Arc<WaitGroup>,
}

impl Drop for ActiveConnGuard {
    fn drop(&mut self) {
        self.active.fetch_sub(1, Ordering::AcqRel);
        self.wg.done();
    }
}

struct PrimaryResources {
    lock_file: Mutex<Option<File>>,
    #[cfg(windows)]
    named_mutex: Mutex<Option<platform::NamedMutex>>,
    info_path: Option<PathBuf>,
    listen_addr: Option<SocketAddr>,
    shutdown: Arc<AtomicBool>,
    serve_thread: Mutex<Option<JoinHandle<()>>>,
    wg: Arc<WaitGroup>,
    close_once: Once,
}

/// Enforces a single running TownCrier instance per configuration directory and
/// lets subsequent launches wake and focus the primary window.
pub struct Guard {
    is_primary: bool,
    wakeup_err: Option<SingleInstanceError>,
    show_state: Arc<Mutex<ShowState>>,
    primary: Option<PrimaryResources>,
}

impl Guard {
    /// Attempts to take an exclusive OS lock in `dir`.
    ///
    /// If another instance already holds the lock and `start_minimized` is
    /// `false`, `acquire` signals the running instance to show and focus its
    /// window before returning a non-primary `Guard`.
    pub fn acquire(
        dir: impl AsRef<Path>,
        start_minimized: bool,
    ) -> Result<Self, SingleInstanceError> {
        let dir = dir.as_ref();
        if dir.to_string_lossy().trim().is_empty() {
            return Err(SingleInstanceError::EmptyDir);
        }

        create_dir_private(dir)?;

        let lock_path = dir.join(LOCK_FILE_NAME);
        let file = open_lock_file(&lock_path)?;

        let file_acquired = try_lock_file(&file)?;
        let info_path = dir.join(INFO_FILE_NAME);

        if !file_acquired {
            drop(file);
            let wakeup_err = if start_minimized {
                None
            } else {
                signal_running_instance(&info_path).err()
            };
            return Ok(Self {
                is_primary: false,
                wakeup_err,
                show_state: Arc::new(Mutex::new(ShowState {
                    on_show: None,
                    pending_show: false,
                })),
                primary: None,
            });
        }

        #[cfg(windows)]
        let named_mutex = match platform::try_acquire_named_mutex(dir) {
            Ok(Some(m)) => m,
            Ok(None) => {
                let _ = file.unlock();
                drop(file);
                let wakeup_err = if start_minimized {
                    None
                } else {
                    signal_running_instance(&info_path).err()
                };
                return Ok(Self {
                    is_primary: false,
                    wakeup_err,
                    show_state: Arc::new(Mutex::new(ShowState {
                        on_show: None,
                        pending_show: false,
                    })),
                    primary: None,
                });
            }
            Err(err) => {
                let _ = file.unlock();
                return Err(err);
            }
        };

        let show_state = Arc::new(Mutex::new(ShowState {
            on_show: None,
            pending_show: false,
        }));

        match setup_wakeup(&info_path) {
            Ok((listener, token)) => {
                let listen_addr = listener.local_addr().ok();
                let shutdown = Arc::new(AtomicBool::new(false));
                let wg = Arc::new(WaitGroup::new());
                let serve_shutdown = Arc::clone(&shutdown);
                let serve_wg = Arc::clone(&wg);
                let serve_show_state = Arc::clone(&show_state);

                let handle = thread::spawn(move || {
                    serve_loop(listener, token, serve_shutdown, serve_wg, serve_show_state);
                });

                Ok(Self {
                    is_primary: true,
                    wakeup_err: None,
                    show_state,
                    primary: Some(PrimaryResources {
                        lock_file: Mutex::new(Some(file)),
                        #[cfg(windows)]
                        named_mutex: Mutex::new(Some(named_mutex)),
                        info_path: Some(info_path),
                        listen_addr,
                        shutdown,
                        serve_thread: Mutex::new(Some(handle)),
                        wg,
                        close_once: Once::new(),
                    }),
                })
            }
            Err(wakeup_err) => Ok(Self {
                is_primary: true,
                wakeup_err: Some(wakeup_err),
                show_state,
                primary: Some(PrimaryResources {
                    lock_file: Mutex::new(Some(file)),
                    #[cfg(windows)]
                    named_mutex: Mutex::new(Some(named_mutex)),
                    info_path: None,
                    listen_addr: None,
                    shutdown: Arc::new(AtomicBool::new(true)),
                    serve_thread: Mutex::new(None),
                    wg: Arc::new(WaitGroup::new()),
                    close_once: Once::new(),
                }),
            }),
        }
    }

    /// Reports whether this process acquired the single-instance lock.
    pub fn is_primary(&self) -> bool {
        self.is_primary
    }

    /// Reports any non-fatal error encountered while setting up the loopback
    /// wakeup endpoint (when primary) or signaling the active primary instance
    /// (when secondary). Even when `Some`, a primary `Guard` still holds the
    /// exclusive OS lock.
    pub fn wakeup_err(&self) -> Option<&SingleInstanceError> {
        self.wakeup_err.as_ref()
    }

    /// Registers the callback invoked when another launch asks to reveal the
    /// window. Any wakeup received before `set_on_show` was called is delivered
    /// immediately.
    pub fn set_on_show<F>(&self, callback: F)
    where
        F: Fn() + Send + Sync + 'static,
    {
        if !self.is_primary {
            return;
        }
        let cb: Arc<ShowCallback> = Arc::new(Box::new(callback));
        let deliver_pending = {
            let mut state = self.show_state.lock().unwrap_or_else(|e| e.into_inner());
            state.on_show = Some(Arc::clone(&cb));
            let pending = state.pending_show;
            if pending {
                state.pending_show = false;
            }
            pending
        };
        if deliver_pending {
            cb();
        }
    }

    /// Shuts down the wakeup listener and releases the OS lock. Idempotent.
    pub fn close(&self) -> Result<(), SingleInstanceError> {
        if !self.is_primary {
            return Ok(());
        }
        let Some(res) = &self.primary else {
            return Ok(());
        };

        let mut close_err: Option<io::Error> = None;
        res.close_once.call_once(|| {
            res.shutdown.store(true, Ordering::Release);
            if let Some(addr) = res.listen_addr {
                // Wake the blocking `accept()` loop immediately.
                let _ = TcpStream::connect_timeout(&addr, CONN_TIMEOUT);
            }
            let handle = res
                .serve_thread
                .lock()
                .unwrap_or_else(|e| e.into_inner())
                .take();
            if let Some(h) = handle {
                let _ = h.join();
            }
            res.wg.wait();

            if let Some(info_path) = &res.info_path {
                let _ = fs::remove_file(info_path);
            }

            let file = res
                .lock_file
                .lock()
                .unwrap_or_else(|e| e.into_inner())
                .take();
            if let Some(f) = file {
                let _ = f.unlock();
                drop(f);
            }

            #[cfg(windows)]
            {
                let _ = res
                    .named_mutex
                    .lock()
                    .unwrap_or_else(|e| e.into_inner())
                    .take();
            }
            let _ = &mut close_err;
        });

        match close_err {
            Some(e) => Err(SingleInstanceError::Io(e)),
            None => Ok(()),
        }
    }
}

impl Drop for Guard {
    fn drop(&mut self) {
        if self.is_primary {
            let _ = self.close();
        }
    }
}

fn create_dir_private(dir: &Path) -> io::Result<()> {
    fs::create_dir_all(dir)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(dir, fs::Permissions::from_mode(0o700))?;
    }
    Ok(())
}

fn open_lock_file(path: &Path) -> io::Result<File> {
    let mut opts = OpenOptions::new();
    opts.create(true).read(true).write(true).truncate(false);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    opts.open(path)
}

fn try_lock_file(file: &File) -> io::Result<bool> {
    match file.try_lock_exclusive() {
        Ok(()) => Ok(true),
        Err(err) if is_lock_contended(&err) => Ok(false),
        Err(err) => Err(err),
    }
}

fn is_lock_contended(err: &io::Error) -> bool {
    if err.kind() == io::ErrorKind::WouldBlock {
        return true;
    }
    let contended = fs2::lock_contended_error();
    contended.raw_os_error().is_some() && err.raw_os_error() == contended.raw_os_error()
}

fn setup_wakeup(info_path: &Path) -> Result<(TcpListener, String), SingleInstanceError> {
    let token = generate_token()?;
    let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0))?;
    let addr = listener.local_addr()?;

    let info = EndpointInfo {
        addr: addr.to_string(),
        token: token.clone(),
        pid: std::process::id(),
    };
    write_endpoint_info(info_path, &info)?;
    Ok((listener, token))
}

fn generate_token() -> Result<String, SingleInstanceError> {
    let mut buf = [0u8; 32];
    #[cfg(unix)]
    {
        if let Ok(mut urandom) = File::open("/dev/urandom") {
            if urandom.read_exact(&mut buf).is_ok() {
                return Ok(hex::encode(buf));
            }
        }
    }

    let mut hasher = Sha256::new();
    for i in 0u64..4 {
        let mut s = RandomState::new().build_hasher();
        s.write_u64(i);
        hasher.update(s.finish().to_le_bytes());
    }
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default();
    hasher.update(now.as_nanos().to_le_bytes());
    hasher.update(std::process::id().to_le_bytes());
    hasher.update(TMP_COUNTER.fetch_add(1, Ordering::Relaxed).to_le_bytes());
    buf.copy_from_slice(&hasher.finalize());
    Ok(hex::encode(buf))
}

fn write_endpoint_info(path: &Path, info: &EndpointInfo) -> Result<(), SingleInstanceError> {
    let parent = path
        .parent()
        .ok_or_else(|| SingleInstanceError::InvalidEndpoint("missing parent dir".to_string()))?;
    let data = format_endpoint_info(info);

    let mut tmp_file = None;
    let mut tmp_path = PathBuf::new();
    for _ in 0..32 {
        let seq = TMP_COUNTER.fetch_add(1, Ordering::Relaxed);
        let candidate = parent.join(format!("instance-{}-{seq}.tmp", std::process::id()));
        let mut opts = OpenOptions::new();
        opts.create_new(true).write(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            opts.mode(0o600);
        }
        match opts.open(&candidate) {
            Ok(f) => {
                tmp_path = candidate;
                tmp_file = Some(f);
                break;
            }
            Err(e) if e.kind() == io::ErrorKind::AlreadyExists => continue,
            Err(e) => return Err(SingleInstanceError::Io(e)),
        }
    }

    let mut file = tmp_file.ok_or_else(|| {
        SingleInstanceError::Io(io::Error::new(
            io::ErrorKind::AlreadyExists,
            "failed to allocate unique temp endpoint file",
        ))
    })?;

    if let Err(err) = write_and_close_temp(&mut file, data.as_bytes()) {
        drop(file);
        let _ = fs::remove_file(&tmp_path);
        return Err(SingleInstanceError::Io(err));
    }
    drop(file);

    if let Err(err) = fs::rename(&tmp_path, path) {
        let _ = fs::remove_file(&tmp_path);
        return Err(SingleInstanceError::Io(err));
    }
    Ok(())
}

fn write_and_close_temp(file: &mut File, data: &[u8]) -> io::Result<()> {
    file.write_all(data)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        file.set_permissions(fs::Permissions::from_mode(0o600))?;
    }
    file.flush()
}

fn serve_loop(
    listener: TcpListener,
    token: String,
    shutdown: Arc<AtomicBool>,
    wg: Arc<WaitGroup>,
    show_state: Arc<Mutex<ShowState>>,
) {
    let active = Arc::new(AtomicUsize::new(0));
    let token = Arc::new(token);

    for incoming in listener.incoming() {
        let stream = match incoming {
            Ok(s) => s,
            Err(_) => {
                if shutdown.load(Ordering::Acquire) {
                    break;
                }
                continue;
            }
        };
        if shutdown.load(Ordering::Acquire) {
            break;
        }
        let prev = active.fetch_add(1, Ordering::AcqRel);
        if prev >= MAX_CONCURRENT_CONNS {
            active.fetch_sub(1, Ordering::AcqRel);
            drop(stream);
            continue;
        }
        wg.add();
        let guard = ActiveConnGuard {
            active: Arc::clone(&active),
            wg: Arc::clone(&wg),
        };
        let conn_token = Arc::clone(&token);
        let conn_show_state = Arc::clone(&show_state);
        thread::spawn(move || {
            let _guard = guard;
            handle_conn(stream, &conn_token, &conn_show_state);
        });
    }
}

fn handle_conn(mut stream: TcpStream, expected_token: &str, show_state: &Mutex<ShowState>) {
    let _ = stream.set_read_timeout(Some(CONN_TIMEOUT));
    let _ = stream.set_write_timeout(Some(CONN_TIMEOUT));

    let mut line = String::new();
    let reader_stream = match stream.try_clone() {
        Ok(s) => s,
        Err(_) => return,
    };
    if BufReader::new(reader_stream.take(MAX_CMD_BYTES))
        .read_line(&mut line)
        .is_err()
    {
        return;
    }

    let parts: Vec<&str> = line.split_whitespace().collect();
    if parts.len() != 2
        || !constant_time_eq(parts[0].as_bytes(), expected_token.as_bytes())
        || parts[1] != CMD_SHOW
    {
        let _ = stream.write_all(b"err\n");
        let _ = stream.flush();
        return;
    }

    trigger_show(show_state);
    let _ = stream.write_all(b"ok\n");
    let _ = stream.flush();
}

fn trigger_show(show_state: &Mutex<ShowState>) {
    let callback = {
        let mut state = show_state.lock().unwrap_or_else(|e| e.into_inner());
        match &state.on_show {
            Some(cb) => Some(Arc::clone(cb)),
            None => {
                state.pending_show = true;
                None
            }
        }
    };
    if let Some(cb) = callback {
        cb();
    }
}

fn signal_running_instance(info_path: &Path) -> Result<(), SingleInstanceError> {
    let mut last_err = SingleInstanceError::InvalidEndpoint("no attempts made".to_string());
    for attempt in 0..STARTUP_RETRY_COUNT {
        if attempt > 0 {
            thread::sleep(STARTUP_RETRY_DELAY);
        }
        match try_signal_endpoint(info_path) {
            Ok(()) => return Ok(()),
            Err(err) => last_err = err,
        }
    }
    Err(last_err)
}

fn try_signal_endpoint(info_path: &Path) -> Result<(), SingleInstanceError> {
    let raw = fs::read_to_string(info_path)?;
    let info = parse_endpoint_info(&raw)?;

    let addr: SocketAddr = info
        .addr
        .parse()
        .map_err(|_| SingleInstanceError::InvalidEndpoint("invalid loopback address".into()))?;
    if addr.ip() != IpAddr::V4(Ipv4Addr::LOCALHOST) {
        return Err(SingleInstanceError::InvalidEndpoint(
            "invalid instance loopback address".into(),
        ));
    }
    if info.token.trim().is_empty() {
        return Err(SingleInstanceError::InvalidEndpoint(
            "missing instance token".into(),
        ));
    }

    platform::allow_set_foreground(info.pid);

    let mut stream = TcpStream::connect_timeout(&addr, CONN_TIMEOUT)?;
    stream.set_read_timeout(Some(CONN_TIMEOUT))?;
    stream.set_write_timeout(Some(CONN_TIMEOUT))?;

    writeln!(stream, "{} {CMD_SHOW}", info.token)?;
    stream.flush()?;

    let mut resp = String::new();
    BufReader::new(stream.take(MAX_CMD_BYTES)).read_line(&mut resp)?;
    if resp.trim() != "ok" {
        return Err(SingleInstanceError::WakeupRejected);
    }
    Ok(())
}

fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (&x, &y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

fn escape_json_string(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    for ch in value.chars() {
        match ch {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if (c as u32) < 0x20 => {
                out.push_str(&format!("\\u{:04x}", c as u32));
            }
            c => out.push(c),
        }
    }
    out
}

fn format_endpoint_info(info: &EndpointInfo) -> String {
    format!(
        r#"{{"addr":"{}","token":"{}","pid":{}}}"#,
        escape_json_string(&info.addr),
        escape_json_string(&info.token),
        info.pid
    )
}

fn parse_endpoint_info(raw: &str) -> Result<EndpointInfo, SingleInstanceError> {
    let mut chars = raw.trim().chars().peekable();
    if chars.next() != Some('{') {
        return Err(SingleInstanceError::InvalidEndpoint("expected '{'".into()));
    }

    let mut addr = None;
    let mut token = None;
    let mut pid = None;

    loop {
        skip_ws(&mut chars);
        match chars.peek() {
            Some('}') => {
                chars.next();
                break;
            }
            Some('"') => {
                let key = parse_json_string(&mut chars)?;
                skip_ws(&mut chars);
                if chars.next() != Some(':') {
                    return Err(SingleInstanceError::InvalidEndpoint("expected ':'".into()));
                }
                skip_ws(&mut chars);
                match key.as_str() {
                    "addr" => addr = Some(parse_json_string(&mut chars)?),
                    "token" => token = Some(parse_json_string(&mut chars)?),
                    "pid" => pid = Some(parse_json_u32(&mut chars)?),
                    _ => skip_json_value(&mut chars)?,
                }
                skip_ws(&mut chars);
                match chars.peek() {
                    Some(',') => {
                        chars.next();
                    }
                    Some('}') => {
                        chars.next();
                        break;
                    }
                    _ => {
                        return Err(SingleInstanceError::InvalidEndpoint(
                            "expected ',' or '}'".into(),
                        ));
                    }
                }
            }
            _ => {
                return Err(SingleInstanceError::InvalidEndpoint(
                    "expected object key or '}'".into(),
                ));
            }
        }
    }

    skip_ws(&mut chars);
    if chars.peek().is_some() {
        return Err(SingleInstanceError::InvalidEndpoint(
            "trailing characters after JSON object".into(),
        ));
    }

    Ok(EndpointInfo {
        addr: addr.unwrap_or_default(),
        token: token.unwrap_or_default(),
        pid: pid.unwrap_or(0),
    })
}

fn skip_ws(chars: &mut std::iter::Peekable<std::str::Chars<'_>>) {
    while matches!(chars.peek(), Some(c) if c.is_ascii_whitespace()) {
        chars.next();
    }
}

fn parse_json_string(
    chars: &mut std::iter::Peekable<std::str::Chars<'_>>,
) -> Result<String, SingleInstanceError> {
    if chars.next() != Some('"') {
        return Err(SingleInstanceError::InvalidEndpoint("expected '\"'".into()));
    }
    let mut out = String::new();
    while let Some(ch) = chars.next() {
        match ch {
            '"' => return Ok(out),
            '\\' => match chars.next() {
                Some('"') => out.push('"'),
                Some('\\') => out.push('\\'),
                Some('/') => out.push('/'),
                Some('b') => out.push('\u{0008}'),
                Some('f') => out.push('\u{000C}'),
                Some('n') => out.push('\n'),
                Some('r') => out.push('\r'),
                Some('t') => out.push('\t'),
                Some('u') => {
                    let mut hex_buf = String::with_capacity(4);
                    for _ in 0..4 {
                        hex_buf.push(chars.next().ok_or_else(|| {
                            SingleInstanceError::InvalidEndpoint("truncated \\u escape".into())
                        })?);
                    }
                    let code = u32::from_str_radix(&hex_buf, 16).map_err(|_| {
                        SingleInstanceError::InvalidEndpoint("invalid \\u escape".into())
                    })?;
                    let decoded = char::from_u32(code).ok_or_else(|| {
                        SingleInstanceError::InvalidEndpoint("invalid unicode scalar".into())
                    })?;
                    out.push(decoded);
                }
                _ => {
                    return Err(SingleInstanceError::InvalidEndpoint(
                        "invalid escape sequence".into(),
                    ));
                }
            },
            c => out.push(c),
        }
    }
    Err(SingleInstanceError::InvalidEndpoint(
        "unterminated string".into(),
    ))
}

fn parse_json_u32(
    chars: &mut std::iter::Peekable<std::str::Chars<'_>>,
) -> Result<u32, SingleInstanceError> {
    let mut digits = String::new();
    while let Some(&ch) = chars.peek() {
        if ch.is_ascii_digit() {
            digits.push(ch);
            chars.next();
        } else {
            break;
        }
    }
    digits
        .parse::<u32>()
        .map_err(|_| SingleInstanceError::InvalidEndpoint("invalid pid integer".into()))
}

fn skip_json_value(
    chars: &mut std::iter::Peekable<std::str::Chars<'_>>,
) -> Result<(), SingleInstanceError> {
    match chars.peek() {
        Some('"') => {
            let _ = parse_json_string(chars)?;
            Ok(())
        }
        Some(c) if c.is_ascii_digit() || *c == '-' => {
            while let Some(&ch) = chars.peek() {
                if ch.is_ascii_digit() || matches!(ch, '-' | '+' | '.' | 'e' | 'E') {
                    chars.next();
                } else {
                    break;
                }
            }
            Ok(())
        }
        _ => {
            while let Some(&ch) = chars.peek() {
                if ch == ',' || ch == '}' || ch.is_ascii_whitespace() {
                    break;
                }
                chars.next();
            }
            Ok(())
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{BufRead, BufReader, Read, Write};
    use std::net::TcpStream;
    use std::sync::atomic::{AtomicI32, Ordering};
    use std::sync::mpsc;
    use tempfile::TempDir;

    #[test]
    fn test_acquire_primary_and_reacquire_after_close() {
        let dir = TempDir::new().unwrap();

        let g1 = Guard::acquire(dir.path(), false).expect("primary acquire should succeed");
        assert!(g1.is_primary(), "expected first acquire to be primary");

        let g2 = Guard::acquire(dir.path(), true).expect("secondary acquire should succeed");
        assert!(
            !g2.is_primary(),
            "expected second acquire while lock held not to be primary"
        );
        g2.close().expect("secondary close should succeed");

        g1.close().expect("primary close should succeed");
        // Close must be idempotent.
        g1.close().expect("second primary close should succeed");

        let g3 = Guard::acquire(dir.path(), false).expect("reacquire after close should succeed");
        assert!(
            g3.is_primary(),
            "expected acquire after primary close to become primary"
        );
        g3.close().unwrap();
    }

    #[test]
    fn test_secondary_wakes_primary_window() {
        let dir = TempDir::new().unwrap();

        let primary = Guard::acquire(dir.path(), false).unwrap();
        let (tx, rx) = mpsc::channel();
        primary.set_on_show(move || {
            let _ = tx.send(());
        });

        let secondary = Guard::acquire(dir.path(), false).unwrap();
        assert!(!secondary.is_primary());
        assert!(
            secondary.wakeup_err().is_none(),
            "expected nil secondary wakeup_err, got {:?}",
            secondary.wakeup_err()
        );

        rx.recv_timeout(Duration::from_secs(1))
            .expect("timed out waiting for secondary launch to trigger set_on_show");
        primary.close().unwrap();
    }

    #[test]
    fn test_secondary_minimized_does_not_wake_primary() {
        let dir = TempDir::new().unwrap();

        let primary = Guard::acquire(dir.path(), false).unwrap();
        let calls = Arc::new(AtomicI32::new(0));
        let calls_cb = Arc::clone(&calls);
        primary.set_on_show(move || {
            calls_cb.fetch_add(1, Ordering::SeqCst);
        });

        let secondary = Guard::acquire(dir.path(), true).unwrap();
        assert!(!secondary.is_primary());

        std::thread::sleep(Duration::from_millis(80));
        assert_eq!(
            calls.load(Ordering::SeqCst),
            0,
            "expected minimized secondary not to wake primary"
        );
        primary.close().unwrap();
    }

    #[test]
    fn test_early_wakeup_buffered_until_set_on_show() {
        let dir = TempDir::new().unwrap();

        let primary = Guard::acquire(dir.path(), false).unwrap();
        let secondary = Guard::acquire(dir.path(), false).unwrap();
        assert!(!secondary.is_primary());
        assert!(
            secondary.wakeup_err().is_none(),
            "expected nil secondary wakeup_err, got {:?}",
            secondary.wakeup_err()
        );

        let calls = Arc::new(AtomicI32::new(0));
        let calls_cb = Arc::clone(&calls);
        primary.set_on_show(move || {
            calls_cb.fetch_add(1, Ordering::SeqCst);
        });
        assert_eq!(
            calls.load(Ordering::SeqCst),
            1,
            "expected buffered wakeup to fire immediately on set_on_show"
        );
        primary.close().unwrap();
    }

    #[test]
    fn test_invalid_token_rejected() {
        let dir = TempDir::new().unwrap();

        let primary = Guard::acquire(dir.path(), false).unwrap();
        let calls = Arc::new(AtomicI32::new(0));
        let calls_cb = Arc::clone(&calls);
        primary.set_on_show(move || {
            calls_cb.fetch_add(1, Ordering::SeqCst);
        });

        let raw = std::fs::read_to_string(dir.path().join(INFO_FILE_NAME)).unwrap();
        let info = parse_endpoint_info(&raw).unwrap();

        let mut stream =
            TcpStream::connect_timeout(&info.addr.parse().unwrap(), Duration::from_secs(1))
                .unwrap();
        writeln!(stream, "wrong-token {CMD_SHOW}").unwrap();
        stream.flush().unwrap();

        let mut resp = String::new();
        BufReader::new(stream.take(MAX_CMD_BYTES))
            .read_line(&mut resp)
            .unwrap();
        assert_eq!(resp.trim(), "err");
        assert_eq!(
            calls.load(Ordering::SeqCst),
            0,
            "expected rejected token not to trigger set_on_show"
        );
        primary.close().unwrap();
    }

    #[test]
    fn test_stale_info_file_overwritten_by_new_primary() {
        let dir = TempDir::new().unwrap();
        let info_path = dir.path().join(INFO_FILE_NAME);
        std::fs::write(
            &info_path,
            r#"{"addr":"127.0.0.1:1","token":"stale","pid":999999}"#,
        )
        .unwrap();

        let primary = Guard::acquire(dir.path(), false).unwrap();
        assert!(primary.is_primary());

        let (tx, rx) = mpsc::channel();
        primary.set_on_show(move || {
            let _ = tx.send(());
        });

        let secondary = Guard::acquire(dir.path(), false).unwrap();
        assert!(!secondary.is_primary());
        assert!(secondary.wakeup_err().is_none());

        rx.recv_timeout(Duration::from_secs(1))
            .expect("expected secondary launch to use freshly written endpoint info");
        primary.close().unwrap();
    }

    #[test]
    fn test_wakeup_setup_failure_still_holds_exclusive_lock() {
        let dir = TempDir::new().unwrap();
        // Make instance.json a non-empty directory so atomic rename into place fails.
        let info_blocker = dir.path().join(INFO_FILE_NAME);
        std::fs::create_dir_all(&info_blocker).unwrap();
        std::fs::write(info_blocker.join("keep"), b"1").unwrap();

        let primary = Guard::acquire(dir.path(), false)
            .expect("expected acquire to succeed with OS lock even when wakeup file fails");
        assert!(
            primary.is_primary(),
            "expected primary to hold lock despite wakeup setup failure"
        );
        assert!(
            primary.wakeup_err().is_some(),
            "expected wakeup_err() to report endpoint write failure"
        );

        let secondary = Guard::acquire(dir.path(), false).unwrap();
        assert!(
            !secondary.is_primary(),
            "expected secondary not to become primary while primary holds OS lock"
        );
        assert!(
            secondary.wakeup_err().is_some(),
            "expected secondary wakeup_err() to report signaling failure"
        );
        primary.close().unwrap();
    }

    #[test]
    fn test_empty_dir_rejected() {
        assert!(matches!(
            Guard::acquire("   ", false),
            Err(SingleInstanceError::EmptyDir)
        ));
    }

    #[test]
    fn test_constant_time_eq() {
        assert!(constant_time_eq(b"abcdef", b"abcdef"));
        assert!(!constant_time_eq(b"abcdef", b"abcdeg"));
        assert!(!constant_time_eq(b"abc", b"abcd"));
    }

    #[test]
    fn test_endpoint_info_roundtrip() {
        let info = EndpointInfo {
            addr: "127.0.0.1:4242".to_string(),
            token: "0123456789abcdef".to_string(),
            pid: 12345,
        };
        let json = format_endpoint_info(&info);
        let parsed = parse_endpoint_info(&json).unwrap();
        assert_eq!(parsed, info);
    }
}
