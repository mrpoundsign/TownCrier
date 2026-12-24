//! Native subprocess plugin backend communicating over authenticated loopback TCP (`127.0.0.1:0`)
//! using the `TCRP` binary preamble + per-launch bearer token + length-prefixed Protobuf frames.
//!
//! Ported from Go `internal/pluginhost/native_provider.go`.

use std::collections::HashMap;
use std::fs::{self, File};
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{mpsc, Arc};
use std::thread;
use std::time::{Duration, Instant};

use parking_lot::{Mutex, RwLock};
use rand::RngCore;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use tc_pluginsdk::{read_frame, read_preamble, write_frame, ENV_IPC_ADDR, ENV_IPC_TOKEN};
use tc_proto::plugin::v1 as pb;

use crate::curated::current_platform_key;
use crate::manager::{Manager, PluginEntry, PluginError};
use crate::types::{CancelKind, CancelToken, LogBuffer};
use crate::version::{
    check_capabilities, check_version, new_handshake_response, validate_manifest,
};

pub(crate) const NATIVE_HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(5);
pub(crate) const NATIVE_CALL_TIMEOUT: Duration = Duration::from_secs(10);
pub(crate) const NATIVE_CONFIG_TIMEOUT: Duration = Duration::from_secs(20);
pub(crate) const NATIVE_ACTION_TIMEOUT: Duration = Duration::from_secs(30);
pub(crate) const NATIVE_SHUTDOWN_TIMEOUT: Duration = Duration::from_secs(2);
const MIN_TIMER_INTERVAL: Duration = Duration::from_millis(250);
const MAX_TIMERS_PER_PLUGIN: usize = 16;

/// Describes an external native subprocess plugin via `plugin.json`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct NativeDescriptor {
    #[serde(default)]
    pub uuid: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub version: String,
    #[serde(default)]
    pub min_towncrier_version: String,
    #[serde(default)]
    pub min_version: String,
    #[serde(default)]
    pub author: String,
    #[serde(default)]
    pub description: String,
    #[serde(default)]
    pub binaries: HashMap<String, String>,
    #[serde(default)]
    pub args: Vec<String>,
}

impl NativeDescriptor {
    /// Returns the declared minimum TownCrier app version, preferring `min_towncrier_version` over `min_version`.
    pub fn effective_min_towncrier_version(&self) -> &str {
        let v = self.min_towncrier_version.trim();
        if !v.is_empty() {
            v
        } else {
            self.min_version.trim()
        }
    }
}

/// Parses `plugin.json`, returning the descriptor metadata even when binary validation fails
/// (matching Go `parseNativeDescriptor` so `Manager` preserves UUID/name on error cards).
pub(crate) fn parse_native_descriptor_partial(
    json_path: impl AsRef<Path>,
) -> (NativeDescriptor, PathBuf, String, Option<PluginError>) {
    let jp = json_path.as_ref();
    let raw = match fs::read(jp) {
        Ok(r) => r,
        Err(e) => {
            return (
                NativeDescriptor::default(),
                PathBuf::new(),
                String::new(),
                Some(PluginError::Message(e.to_string())),
            )
        }
    };
    let mut desc: NativeDescriptor = match serde_json::from_slice(&raw) {
        Ok(d) => d,
        Err(e) => {
            return (
                NativeDescriptor::default(),
                PathBuf::new(),
                String::new(),
                Some(PluginError::Message(format!("parse plugin.json: {e}"))),
            )
        }
    };
    desc.uuid = desc.uuid.trim().to_string();
    desc.name = desc.name.trim().to_string();
    if desc.uuid.is_empty() || desc.name.is_empty() {
        return (
            desc,
            PathBuf::new(),
            String::new(),
            Some(PluginError::Message(
                "plugin.json requires non-empty uuid and name".into(),
            )),
        );
    }

    let platform_key = current_platform_key();
    let rel_bin = desc
        .binaries
        .get(platform_key)
        .map(|s| s.trim().to_string())
        .unwrap_or_default();
    if rel_bin.is_empty() {
        return (
            desc,
            PathBuf::new(),
            String::new(),
            Some(PluginError::Message(format!(
                "plugin.json does not specify a binary for {platform_key}"
            ))),
        );
    }

    let dir_raw = jp.parent().unwrap_or_else(|| Path::new("."));
    let dir_abs = dir_raw
        .canonicalize()
        .unwrap_or_else(|_| dir_raw.to_path_buf());
    let rel_normalized = rel_bin.replace('\\', "/");
    let rel_path = Path::new(&rel_normalized);
    if rel_path.is_absolute() {
        return (
            desc,
            PathBuf::new(),
            String::new(),
            Some(PluginError::Message(format!(
                "plugin.json binary path {rel_bin:?} must be relative to plugin directory"
            ))),
        );
    }
    let bin_candidate = dir_abs.join(rel_path);
    if !tc_netguard::is_subpath(&dir_abs, &bin_candidate) {
        return (
            desc,
            PathBuf::new(),
            String::new(),
            Some(PluginError::Message(format!(
                "plugin.json binary path {rel_bin:?} escapes plugin directory"
            ))),
        );
    }

    let bin_abs = bin_candidate
        .canonicalize()
        .unwrap_or_else(|_| bin_candidate.clone());
    if !tc_netguard::is_subpath(&dir_abs, &bin_abs) {
        return (
            desc,
            PathBuf::new(),
            String::new(),
            Some(PluginError::Message(format!(
                "plugin.json binary path {rel_bin:?} escapes plugin directory"
            ))),
        );
    }

    let hash = match file_sha256(&bin_abs) {
        Ok(h) => h,
        Err(e) => {
            let msg = format!("hash native binary {}: {e}", bin_abs.display());
            return (
                desc,
                bin_abs,
                String::new(),
                Some(PluginError::Message(msg)),
            );
        }
    };
    (desc, bin_abs, hash, None)
}

/// Parses `plugin.json`, resolves the current-platform binary path safely inside the plugin dir,
/// and computes its SHA-256 hex digest.
pub fn parse_native_descriptor(
    json_path: impl AsRef<Path>,
) -> Result<(NativeDescriptor, PathBuf, String), PluginError> {
    let (desc, bin_abs, hash, err) = parse_native_descriptor_partial(json_path);
    match err {
        Some(e) => Err(e),
        None => Ok((desc, bin_abs, hash)),
    }
}

/// Computes the lowercase hex SHA-256 digest of a file on disk.
pub fn file_sha256(path: impl AsRef<Path>) -> Result<String, PluginError> {
    let mut f = File::open(path.as_ref()).map_err(|e| PluginError::Message(e.to_string()))?;
    let mut hasher = Sha256::new();
    let mut buf = [0u8; 8192];
    loop {
        let n = f
            .read(&mut buf)
            .map_err(|e| PluginError::Message(e.to_string()))?;
        if n == 0 {
            break;
        }
        hasher.update(&buf[..n]);
    }
    Ok(hex::encode(hasher.finalize()))
}

pub(crate) fn resolve_native_work_dir(
    mgr: &Manager,
    entry: &PluginEntry,
    desc: &NativeDescriptor,
    bin_path: &Path,
) -> PathBuf {
    let fallback = bin_path
        .parent()
        .unwrap_or_else(|| Path::new("."))
        .to_path_buf();
    if mgr.opts.plugin_work_dirs.is_empty() {
        return fallback;
    }
    let mut uuid = desc.uuid.trim().to_string();
    if uuid.is_empty() {
        uuid = entry.uuid();
    }
    if uuid.is_empty() {
        return fallback;
    }
    for (k, dir) in &mgr.opts.plugin_work_dirs {
        if k.trim().eq_ignore_ascii_case(&uuid) {
            let trimmed = dir.trim();
            if trimmed.is_empty() {
                return fallback;
            }
            let p = PathBuf::from(trimmed);
            if fs::create_dir_all(&p).is_err() {
                return fallback;
            }
            return p;
        }
    }
    fallback
}

fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (x, y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

#[cfg(windows)]
fn hide_console_window(cmd: &mut Command) {
    use std::os::windows::process::CommandExt;
    const CREATE_NO_WINDOW: u32 = 0x0800_0000;
    cmd.creation_flags(CREATE_NO_WINDOW);
}

#[cfg(not(windows))]
fn hide_console_window(_cmd: &mut Command) {}

fn pipe_output_to_logs<R: Read + Send + 'static>(
    reader: R,
    logs: Arc<LogBuffer>,
    stream: &'static str,
) {
    let _ = thread::Builder::new()
        .name(format!("tc-native-{stream}"))
        .spawn(move || {
            let br = BufReader::new(reader);
            for line in br.lines().map_while(Result::ok) {
                let trimmed = line.trim();
                if !trimmed.is_empty() {
                    logs.append(&format!("[{stream}] {trimmed}"));
                }
            }
        });
}

pub(crate) struct NativeBackend {
    mgr: Arc<Manager>,
    entry: Arc<PluginEntry>,
    child: Mutex<Option<Child>>,
    writer: Mutex<Option<TcpStream>>,
    next_id: AtomicU64,
    pending: Mutex<HashMap<u64, mpsc::SyncSender<pb::PluginEnvelope>>>,
    closed: AtomicBool,
    exited: Arc<AtomicBool>,
    timers: Mutex<HashMap<String, CancelToken>>,
    config_action_mu: Mutex<()>,
    active_file_overrides: RwLock<HashMap<String, String>>,
    life_ctx: CancelToken,
}

impl NativeBackend {
    pub(crate) fn start(
        mgr: Arc<Manager>,
        entry: Arc<PluginEntry>,
        desc: &NativeDescriptor,
        bin_path: &Path,
    ) -> (
        Option<Arc<Self>>,
        Option<pb::Manifest>,
        Option<pb::ApiError>,
        Option<String>,
    ) {
        let mut token_bytes = [0u8; 32];
        rand::thread_rng().fill_bytes(&mut token_bytes);
        let token = hex::encode(token_bytes);

        let listener = match TcpListener::bind("127.0.0.1:0") {
            Ok(l) => l,
            Err(e) => return (None, None, None, Some(format!("listen loopback ipc: {e}"))),
        };
        let listen_addr = match listener.local_addr() {
            Ok(a) => a,
            Err(e) => return (None, None, None, Some(format!("loopback local_addr: {e}"))),
        };
        if let Err(e) = listener.set_nonblocking(true) {
            return (None, None, None, Some(format!("set_nonblocking: {e}")));
        }

        let mut cmd = Command::new(bin_path);
        cmd.arg("--towncrier-plugin");
        for arg in &desc.args {
            cmd.arg(arg);
        }
        cmd.current_dir(resolve_native_work_dir(&mgr, &entry, desc, bin_path));
        cmd.env(ENV_IPC_ADDR, listen_addr.to_string());
        cmd.env(ENV_IPC_TOKEN, &token);
        cmd.stdout(Stdio::piped());
        cmd.stderr(Stdio::piped());
        hide_console_window(&mut cmd);

        let mut child = match cmd.spawn() {
            Ok(c) => c,
            Err(e) => return (None, None, None, Some(format!("start native plugin: {e}"))),
        };

        if let Some(stdout) = child.stdout.take() {
            pipe_output_to_logs(stdout, Arc::clone(&entry.logs), "stdout");
        }
        if let Some(stderr) = child.stderr.take() {
            pipe_output_to_logs(stderr, Arc::clone(&entry.logs), "stderr");
        }

        let deadline = Instant::now() + NATIVE_HANDSHAKE_TIMEOUT;
        let mut conn = loop {
            match listener.accept() {
                Ok((stream, _)) => break stream,
                Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                    if let Ok(Some(status)) = child.try_wait() {
                        return (
                            None,
                            None,
                            None,
                            Some(format!("native plugin exited before connecting: {status}")),
                        );
                    }
                    if Instant::now() >= deadline {
                        let _ = child.kill();
                        let _ = child.wait();
                        return (
                            None,
                            None,
                            None,
                            Some(format!(
                                "native plugin did not connect within {NATIVE_HANDSHAKE_TIMEOUT:?}"
                            )),
                        );
                    }
                    thread::sleep(Duration::from_millis(10));
                }
                Err(e) => {
                    let _ = child.kill();
                    let _ = child.wait();
                    return (None, None, None, Some(format!("accept loopback ipc: {e}")));
                }
            }
        };
        drop(listener);

        let _ = conn.set_nonblocking(false);
        let _ = conn.set_read_timeout(Some(NATIVE_HANDSHAKE_TIMEOUT));
        let _ = conn.set_write_timeout(Some(NATIVE_HANDSHAKE_TIMEOUT));

        let pre = match read_preamble(&mut conn) {
            Ok(p) => p,
            Err(e) => {
                let _ = child.kill();
                let _ = child.wait();
                return (
                    None,
                    None,
                    None,
                    Some(format!("read native plugin handshake: {e}")),
                );
            }
        };

        if !constant_time_eq(pre.token.as_bytes(), token.as_bytes()) {
            let resp = new_handshake_response(Some(pb::ApiError {
                code: pb::ErrorCode::PermissionDenied as i32,
                message: "Invalid native plugin IPC bearer token".into(),
                ..Default::default()
            }));
            let _ = write_frame(&mut conn, &resp);
            let _ = child.kill();
            let _ = child.wait();
            return (
                None,
                None,
                None,
                Some("native plugin IPC token mismatch".into()),
            );
        }

        let ver_err = check_version(pre.major as u32, pre.min_host_minor as u32);
        let hs_resp = new_handshake_response(ver_err.clone());
        if let Err(e) = write_frame(&mut conn, &hs_resp) {
            let _ = child.kill();
            let _ = child.wait();
            return (
                None,
                None,
                ver_err,
                Some(format!("write handshake response: {e}")),
            );
        }
        if let Some(ae) = ver_err {
            let msg = ae.message.clone();
            let _ = child.kill();
            let _ = child.wait();
            return (None, None, Some(ae), Some(msg));
        }

        let _ = conn.set_read_timeout(None);
        let _ = conn.set_write_timeout(None);

        let reader_conn = match conn.try_clone() {
            Ok(c) => c,
            Err(e) => {
                let _ = child.kill();
                let _ = child.wait();
                return (None, None, None, Some(format!("clone ipc socket: {e}")));
            }
        };

        let be = Arc::new(Self {
            mgr,
            entry,
            child: Mutex::new(Some(child)),
            writer: Mutex::new(Some(conn)),
            next_id: AtomicU64::new(0),
            pending: Mutex::new(HashMap::new()),
            closed: AtomicBool::new(false),
            exited: Arc::new(AtomicBool::new(false)),
            timers: Mutex::new(HashMap::new()),
            config_action_mu: Mutex::new(()),
            active_file_overrides: RwLock::new(HashMap::new()),
            life_ctx: CancelToken::new(),
        });

        be.spawn_reader(reader_conn);
        be.spawn_wait_process();

        let life = be.life_ctx.clone();
        let resp = match be.dispatch(
            &life,
            pb::HostEnvelope {
                request_id: 0,
                payload: Some(pb::host_envelope::Payload::GetManifest(
                    pb::GetManifestRequest {},
                )),
            },
        ) {
            Ok(r) => r,
            Err(e) => {
                be.close();
                return (None, None, None, Some(format!("get manifest: {e}")));
            }
        };

        let Some(pb::plugin_envelope::Payload::Manifest(m_resp)) = resp.payload else {
            be.close();
            return (
                None,
                None,
                None,
                Some("native plugin returned unexpected response to GetManifest".into()),
            );
        };
        if let Some(api_err) = m_resp.error {
            let msg = api_err.message.clone();
            be.close();
            return (None, None, Some(api_err), Some(msg));
        }
        let Some(manifest) = m_resp.manifest else {
            let ae = pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "Native plugin returned empty manifest UUID".into(),
                ..Default::default()
            };
            let msg = ae.message.clone();
            be.close();
            return (None, None, Some(ae), Some(msg));
        };
        if manifest.uuid.trim().is_empty() {
            let ae = pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "Native plugin returned empty manifest UUID".into(),
                ..Default::default()
            };
            let msg = ae.message.clone();
            be.close();
            return (None, None, Some(ae), Some(msg));
        }
        if let Some(ae) = check_capabilities(&manifest.required_capabilities) {
            let msg = ae.message.clone();
            be.close();
            return (None, Some(manifest), Some(ae), Some(msg));
        }
        if let Some(ae) = validate_manifest(Some(&manifest)) {
            let msg = ae.message.clone();
            be.close();
            return (None, Some(manifest), Some(ae), Some(msg));
        }

        (Some(be), Some(manifest), None, None)
    }

    /// Creates a stream-backed `NativeBackend` directly from an already-connected TCP socket
    /// (used in unit tests to verify `SaveExportFile` override scoping without spawning a binary).
    #[cfg(test)]
    pub(crate) fn from_connected_stream(
        mgr: Arc<Manager>,
        entry: Arc<PluginEntry>,
        stream: TcpStream,
    ) -> Arc<Self> {
        let reader_conn = stream.try_clone().expect("clone test stream");
        let be = Arc::new(Self {
            mgr,
            entry,
            child: Mutex::new(None),
            writer: Mutex::new(Some(stream)),
            next_id: AtomicU64::new(0),
            pending: Mutex::new(HashMap::new()),
            closed: AtomicBool::new(false),
            exited: Arc::new(AtomicBool::new(true)),
            timers: Mutex::new(HashMap::new()),
            config_action_mu: Mutex::new(()),
            active_file_overrides: RwLock::new(HashMap::new()),
            life_ctx: CancelToken::new(),
        });
        be.spawn_reader(reader_conn);
        be
    }

    fn spawn_reader(self: &Arc<Self>, mut conn: TcpStream) {
        let be = Arc::clone(self);
        let _ = thread::Builder::new()
            .name("tc-native-read".into())
            .spawn(move || {
                while let Ok(p_env) = read_frame::<_, pb::PluginEnvelope>(&mut conn) {
                    match &p_env.payload {
                        Some(
                            pb::plugin_envelope::Payload::Ack(_)
                            | pb::plugin_envelope::Payload::Manifest(_)
                            | pb::plugin_envelope::Payload::UiSnapshot(_)
                            | pb::plugin_envelope::Payload::UiPatch(_)
                            | pb::plugin_envelope::Payload::RunActionResponse(_)
                            | pb::plugin_envelope::Payload::BeforeTtsResponse(_)
                            | pb::plugin_envelope::Payload::GetOverlayAssetResponse(_),
                        ) => {
                            let tx = be.pending.lock().remove(&p_env.request_id);
                            if let Some(tx) = tx {
                                let _ = tx.send(p_env);
                            }
                        }
                        _ => {
                            let be_call = Arc::clone(&be);
                            let is_export = matches!(
                                p_env.payload,
                                Some(pb::plugin_envelope::Payload::SaveExportFile(_))
                            );
                            let file_overrides = if is_export {
                                let ov = be.active_file_overrides.read();
                                if ov.is_empty() {
                                    None
                                } else {
                                    Some(ov.clone())
                                }
                            } else {
                                None
                            };
                            let _ = thread::Builder::new().name("tc-native-hc".into()).spawn(
                                move || {
                                    let req_id = p_env.request_id;
                                    let resp = be_call.mgr.handle_host_call_with_overrides(
                                        &be_call.life_ctx,
                                        &be_call.entry,
                                        &p_env,
                                        file_overrides.as_ref(),
                                    );
                                    let _ = be_call.write_envelope(&pb::HostEnvelope {
                                        request_id: req_id,
                                        payload: Some(
                                            pb::host_envelope::Payload::HostCallResponse(resp),
                                        ),
                                    });
                                },
                            );
                        }
                    }
                }
                be.handle_disconnect();
            });
    }

    fn spawn_wait_process(self: &Arc<Self>) {
        let be = Arc::clone(self);
        let _ = thread::Builder::new()
            .name("tc-native-wait".into())
            .spawn(move || {
                loop {
                    let status = {
                        let mut guard = be.child.lock();
                        match guard.as_mut() {
                            Some(child) => match child.try_wait() {
                                Ok(Some(st)) => {
                                    guard.take();
                                    Some(Ok(st))
                                }
                                Ok(None) => None,
                                Err(e) => {
                                    guard.take();
                                    Some(Err(e))
                                }
                            },
                            None => break,
                        }
                    };
                    if let Some(res) = status {
                        be.exited.store(true, Ordering::SeqCst);
                        if !be.closed.load(Ordering::SeqCst) {
                            let msg = match res {
                                Ok(st) => {
                                    format!("Native plugin process exited unexpectedly: {st}")
                                }
                                Err(e) => {
                                    format!("Native plugin process exited unexpectedly: {e}")
                                }
                            };
                            be.entry.logs.append(&msg);
                            be.entry.set_error(pb::ApiError {
                                code: pb::ErrorCode::HostNotReady as i32,
                                message: msg,
                                ..Default::default()
                            });
                            be.mgr.notify_status_change();
                        }
                        break;
                    }
                    thread::sleep(Duration::from_millis(25));
                }
                be.exited.store(true, Ordering::SeqCst);
            });
    }

    fn handle_disconnect(&self) {
        self.pending.lock().clear();
    }

    fn write_envelope(&self, env: &pb::HostEnvelope) -> Result<(), String> {
        let mut guard = self.writer.lock();
        let Some(stream) = guard.as_mut() else {
            return Err("native plugin connection is closed".into());
        };
        write_frame(stream, env).map_err(|e| e.to_string())
    }

    pub(crate) fn dispatch_with_file_overrides(
        &self,
        ctx: &CancelToken,
        mut env: pb::HostEnvelope,
        file_overrides: Option<HashMap<String, String>>,
    ) -> Result<pb::PluginEnvelope, String> {
        let is_cfg = matches!(
            env.payload,
            Some(pb::host_envelope::Payload::OnConfigAction(_))
        );
        let _cfg_guard = if is_cfg {
            Some(self.config_action_mu.lock())
        } else {
            None
        };
        if is_cfg {
            if let Some(ov) = file_overrides {
                *self.active_file_overrides.write() = ov;
            } else {
                self.active_file_overrides.write().clear();
            }
        }
        struct ClearGuard<'a>(&'a RwLock<HashMap<String, String>>, bool);
        impl Drop for ClearGuard<'_> {
            fn drop(&mut self) {
                if self.1 {
                    self.0.write().clear();
                }
            }
        }
        let _clear = ClearGuard(&self.active_file_overrides, is_cfg);

        let req_id = self.next_id.fetch_add(1, Ordering::SeqCst) + 1;
        env.request_id = req_id;

        let timeout = match &env.payload {
            Some(pb::host_envelope::Payload::OnConfigAction(_)) => NATIVE_CONFIG_TIMEOUT,
            Some(pb::host_envelope::Payload::RunAction(_)) => NATIVE_ACTION_TIMEOUT,
            _ => NATIVE_CALL_TIMEOUT,
        };
        let call_ctx = ctx.with_timeout(timeout);

        let (tx, rx) = mpsc::sync_channel(1);
        if self.closed.load(Ordering::SeqCst) {
            return Err("native plugin backend is closed".into());
        }
        self.pending.lock().insert(req_id, tx);

        if let Err(e) = self.write_envelope(&env) {
            self.pending.lock().remove(&req_id);
            return Err(e);
        }

        loop {
            match rx.recv_timeout(Duration::from_millis(10)) {
                Ok(resp) => return Ok(resp),
                Err(mpsc::RecvTimeoutError::Timeout) => {
                    if let Some(reason) = call_ctx.cancel_reason() {
                        self.pending.lock().remove(&req_id);
                        return Err(match reason {
                            CancelKind::Canceled => "canceled".into(),
                            CancelKind::DeadlineExceeded => "deadline exceeded".into(),
                        });
                    }
                }
                Err(mpsc::RecvTimeoutError::Disconnected) => {
                    self.pending.lock().remove(&req_id);
                    return Err("native plugin disconnected while awaiting response".into());
                }
            }
        }
    }

    pub(crate) fn dispatch(
        &self,
        ctx: &CancelToken,
        env: pb::HostEnvelope,
    ) -> Result<pb::PluginEnvelope, String> {
        self.dispatch_with_file_overrides(ctx, env, None)
    }

    pub(crate) fn set_timer(
        self: &Arc<Self>,
        timer_id: &str,
        ctx_str: &str,
        interval_ms: u32,
    ) -> Option<pb::ApiError> {
        let clean_id = timer_id.trim();
        if clean_id.is_empty() {
            return Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "timer_id cannot be empty".into(),
                ..Default::default()
            });
        }

        let mut timers = self.timers.lock();
        if let Some(old) = timers.remove(clean_id) {
            old.cancel();
        }
        if interval_ms == 0 {
            return None;
        }
        if timers.len() >= MAX_TIMERS_PER_PLUGIN {
            return Some(pb::ApiError {
                code: pb::ErrorCode::RateLimited as i32,
                message: format!("plugin timer limit ({MAX_TIMERS_PER_PLUGIN}) exceeded"),
                ..Default::default()
            });
        }

        let interval = Duration::from_millis(interval_ms as u64).max(MIN_TIMER_INTERVAL);
        let t_ctx = self.life_ctx.child();
        timers.insert(clean_id.to_string(), t_ctx.clone());
        drop(timers);

        let be_weak = Arc::downgrade(self);
        let id_owned = clean_id.to_string();
        let ctx_owned = ctx_str.to_string();
        let _ = thread::Builder::new()
            .name("tc-native-timer".into())
            .spawn(move || {
                let mut next_tick = Instant::now() + interval;
                while !t_ctx.is_cancelled() {
                    let now = Instant::now();
                    if next_tick > now {
                        let sleep_dur = (next_tick - now).min(Duration::from_millis(25));
                        thread::sleep(sleep_dur);
                        continue;
                    }
                    next_tick = Instant::now() + interval;
                    if t_ctx.is_cancelled() {
                        break;
                    }
                    let Some(be) = be_weak.upgrade() else {
                        break;
                    };
                    let res = be.dispatch(
                        &t_ctx,
                        pb::HostEnvelope {
                            request_id: 0,
                            payload: Some(pb::host_envelope::Payload::OnTimer(
                                pb::OnTimerRequest {
                                    timer_id: id_owned.clone(),
                                    context: ctx_owned.clone(),
                                },
                            )),
                        },
                    );
                    if let Err(err) = res {
                        if !t_ctx.is_cancelled() {
                            be.entry.logs.append(&format!("timer error: {err}"));
                        }
                    }
                }
            });

        None
    }

    pub(crate) fn close(&self) {
        let old_timers: Vec<CancelToken> = self.timers.lock().drain().map(|(_, t)| t).collect();
        for t in old_timers {
            t.cancel();
        }
        if self.closed.swap(true, Ordering::SeqCst) {
            return;
        }
        self.life_ctx.cancel();

        if let Some(mut stream) = self.writer.lock().take() {
            let _ = stream.set_write_timeout(Some(Duration::from_millis(250)));
            let req_id = self.next_id.fetch_add(1, Ordering::SeqCst) + 1;
            let _ = write_frame(
                &mut stream,
                &pb::HostEnvelope {
                    request_id: req_id,
                    payload: Some(pb::host_envelope::Payload::Shutdown(pb::ShutdownRequest {})),
                },
            );
            let _ = stream.flush();
            let _ = stream.shutdown(std::net::Shutdown::Both);
        }

        let deadline = Instant::now() + NATIVE_SHUTDOWN_TIMEOUT;
        while !self.exited.load(Ordering::SeqCst) && Instant::now() < deadline {
            thread::sleep(Duration::from_millis(15));
        }

        if let Some(mut child) = self.child.lock().take() {
            let _ = child.kill();
            let _ = child.wait();
        }
        self.exited.store(true, Ordering::SeqCst);
        self.pending.lock().clear();
    }
}
