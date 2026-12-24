//! Plugin discovery, lifecycle management, permission enforcement, event fan-out,
//! export path sandboxing, and host RPC dispatching.
//!
//! Ported from Go `internal/pluginhost/manager.go`.

use std::cmp::Ordering as CmpOrdering;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::fs::{self, File};
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Weak};
use std::thread;
use std::time::Duration;

use chrono::{Local, Offset};
use parking_lot::{Mutex, RwLock};
use serde::Deserialize;
use sha2::{Digest, Sha256};
use tc_chat::{Event, ModerationEvent};
use tc_config::{Config, TrustedNativePlugin};
use tc_pluginsdk::ApiError;
use tc_proto::plugin::v1 as pb;
use thiserror::Error;
use tokio::sync::mpsc;

use crate::curated::package_digest;
use crate::http::{execute_http, is_host_allowed};
use crate::kvstore::KvStore;
use crate::native_provider::{parse_native_descriptor_partial, NativeBackend};
use crate::settings::schema_file_keys;
use crate::types::{
    BeforeTtsResult, CancelToken, LogBuffer, Options, PluginStatus, PluginUiUpdate, RunState,
    SpeakRequest,
};
use crate::version::{
    check_min_towncrier_version, format_version, host_version_string, HOST_API_MAJOR,
    HOST_API_MINOR, HOST_API_PATCH, SUPPORTED_CAPABILITIES,
};
use crate::wasm_provider::WasmBackend;
use crate::ws::WsHub;

const EVENT_QUEUE_SIZE: usize = 64;
const MAX_EXPORT_BYTES: usize = 16 * 1024 * 1024;
const ALLOWED_CUSTOM_EXPORT_EXTS: &[&str] =
    &[".txt", ".html", ".htm", ".md", ".json", ".css", ".svg"];

/// Errors returned by [`Manager`] and curated plugin operations.
#[derive(Debug, Error)]
pub enum PluginError {
    #[error("{0}")]
    Api(#[from] ApiError),
    #[error("{0}")]
    Message(String),
}

#[derive(Clone)]
pub(crate) enum PluginBackend {
    Wasm(Arc<WasmBackend>),
    Native(Arc<NativeBackend>),
    #[cfg(test)]
    Stub(Arc<dyn StubPluginBackend>),
}

#[cfg(test)]
pub(crate) trait StubPluginBackend: Send + Sync {
    fn dispatch(
        &self,
        ctx: &CancelToken,
        env: pb::HostEnvelope,
    ) -> Result<pb::PluginEnvelope, String>;
    fn set_timer(
        &self,
        _timer_id: &str,
        _ctx_str: &str,
        _interval_ms: u32,
    ) -> Option<pb::ApiError> {
        None
    }
    fn close(&self) {}
}

impl PluginBackend {
    pub(crate) fn dispatch(
        &self,
        ctx: &CancelToken,
        env: pb::HostEnvelope,
    ) -> Result<pb::PluginEnvelope, String> {
        match self {
            Self::Wasm(w) => w.dispatch(ctx, env),
            Self::Native(n) => n.dispatch(ctx, env),
            #[cfg(test)]
            Self::Stub(s) => s.dispatch(ctx, env),
        }
    }

    pub(crate) fn dispatch_with_file_overrides(
        &self,
        ctx: &CancelToken,
        env: pb::HostEnvelope,
        file_overrides: Option<HashMap<String, String>>,
    ) -> Result<pb::PluginEnvelope, String> {
        match self {
            Self::Wasm(w) => w.dispatch(ctx, env),
            Self::Native(n) => n.dispatch_with_file_overrides(ctx, env, file_overrides),
            #[cfg(test)]
            Self::Stub(s) => {
                // For unit tests, pass overrides via a thread-local scoped slot.
                let _guard = TestOverridesGuard::enter(file_overrides);
                s.dispatch(ctx, env)
            }
        }
    }

    pub(crate) fn set_timer(
        &self,
        timer_id: &str,
        ctx_str: &str,
        interval_ms: u32,
    ) -> Option<pb::ApiError> {
        match self {
            Self::Wasm(w) => w.set_timer(timer_id, ctx_str, interval_ms),
            Self::Native(n) => n.set_timer(timer_id, ctx_str, interval_ms),
            #[cfg(test)]
            Self::Stub(s) => s.set_timer(timer_id, ctx_str, interval_ms),
        }
    }

    pub(crate) fn close(&self) {
        match self {
            Self::Wasm(w) => w.close(),
            Self::Native(n) => n.close(),
            #[cfg(test)]
            Self::Stub(s) => s.close(),
        }
    }
}

#[cfg(test)]
thread_local! {
    static TEST_FILE_OVERRIDES: std::cell::RefCell<Option<HashMap<String, String>>> = const { std::cell::RefCell::new(None) };
}

#[cfg(test)]
pub(crate) struct TestOverridesGuard(Option<HashMap<String, String>>);

#[cfg(test)]
impl TestOverridesGuard {
    fn enter(ov: Option<HashMap<String, String>>) -> Self {
        let prev = TEST_FILE_OVERRIDES.with(|c| c.replace(ov));
        Self(prev)
    }

    pub(crate) fn current() -> Option<HashMap<String, String>> {
        TEST_FILE_OVERRIDES.with(|c| c.borrow().clone())
    }
}

#[cfg(test)]
impl Drop for TestOverridesGuard {
    fn drop(&mut self) {
        TEST_FILE_OVERRIDES.with(|c| {
            c.replace(self.0.take());
        });
    }
}

struct EntryInner {
    uuid: String,
    name: String,
    version: String,
    author: String,
    description: String,
    runtime: pb::RuntimeKind,
    path: String,
    binary_path: String,
    binary_sha256: String,
    manifest: Option<pb::Manifest>,
    action_visuals: BTreeMap<String, pb::ActionVisualState>,
    state: RunState,
    err_msg: String,
    api_err: Option<pb::ApiError>,
    backend: Option<PluginBackend>,
}

pub(crate) struct PluginEntry {
    instance_id: u64,
    inner: RwLock<EntryInner>,
    pub(crate) logs: Arc<LogBuffer>,
    pub(crate) ws: Arc<WsHub>,
    event_tx: Mutex<Option<mpsc::Sender<pb::OnEventRequest>>>,
    event_join: Mutex<Option<thread::JoinHandle<()>>>,
}

impl PluginEntry {
    pub(crate) fn new_probe(
        name: String,
        runtime: pb::RuntimeKind,
        path: String,
        logs: LogBuffer,
    ) -> Self {
        Self {
            instance_id: 0,
            inner: RwLock::new(EntryInner {
                uuid: String::new(),
                name,
                version: String::new(),
                author: String::new(),
                description: String::new(),
                runtime,
                path,
                binary_path: String::new(),
                binary_sha256: String::new(),
                manifest: None,
                action_visuals: BTreeMap::new(),
                state: RunState::Error,
                err_msg: String::new(),
                api_err: None,
                backend: None,
            }),
            logs: Arc::new(logs),
            ws: Arc::new(WsHub::new()),
            event_tx: Mutex::new(None),
            event_join: Mutex::new(None),
        }
    }

    #[cfg(test)]
    pub(crate) fn new_with_manifest(
        uuid: &str,
        manifest: pb::Manifest,
        runtime: pb::RuntimeKind,
        state: RunState,
    ) -> Self {
        Self {
            instance_id: 0,
            inner: RwLock::new(EntryInner {
                uuid: uuid.to_string(),
                name: manifest.name.clone(),
                version: manifest.version.clone(),
                author: manifest.author.clone(),
                description: manifest.description.clone(),
                runtime,
                path: String::new(),
                binary_path: String::new(),
                binary_sha256: String::new(),
                manifest: Some(manifest),
                action_visuals: BTreeMap::new(),
                state,
                err_msg: String::new(),
                api_err: None,
                backend: None,
            }),
            logs: Arc::new(LogBuffer::new()),
            ws: Arc::new(WsHub::new()),
            event_tx: Mutex::new(None),
            event_join: Mutex::new(None),
        }
    }

    pub(crate) fn uuid(&self) -> String {
        self.inner.read().uuid.clone()
    }

    pub(crate) fn uses_llm(&self) -> bool {
        self.inner
            .read()
            .manifest
            .as_ref()
            .and_then(|m| m.permissions.as_ref())
            .is_some_and(|p| p.use_llm)
    }

    pub(crate) fn backend(&self) -> Option<PluginBackend> {
        self.inner.read().backend.clone()
    }

    pub(crate) fn stop_ws(&self) {
        self.ws.stop();
    }

    pub(crate) fn set_error(&self, api_err: pb::ApiError) {
        let mut g = self.inner.write();
        g.state = RunState::Error;
        g.err_msg = api_err.message.clone();
        g.api_err = Some(api_err);
    }

    #[cfg(test)]
    pub(crate) fn set_backend(&self, be: PluginBackend) {
        self.inner.write().backend = Some(be);
    }

    #[cfg(test)]
    pub(crate) fn set_state(&self, st: RunState) {
        self.inner.write().state = st;
    }

    #[cfg(test)]
    pub(crate) fn state(&self) -> RunState {
        self.inner.read().state
    }

    #[cfg(test)]
    pub(crate) fn err_msg(&self) -> String {
        self.inner.read().err_msg.clone()
    }

    pub(crate) fn start_event_worker(self: &Arc<Self>) {
        let mut tx_guard = self.event_tx.lock();
        if tx_guard.is_some() {
            return;
        }
        let (tx, mut rx) = mpsc::channel::<pb::OnEventRequest>(EVENT_QUEUE_SIZE);
        *tx_guard = Some(tx);
        drop(tx_guard);

        let ent_weak = Arc::downgrade(self);
        let join = thread::Builder::new()
            .name("tc-plugin-events".into())
            .spawn(move || {
                while let Some(ev) = rx.blocking_recv() {
                    let Some(ent) = ent_weak.upgrade() else {
                        break;
                    };
                    let (be, st) = {
                        let g = ent.inner.read();
                        (g.backend.clone(), g.state)
                    };
                    if st != RunState::Running {
                        continue;
                    }
                    let Some(be) = be else {
                        continue;
                    };
                    if let Err(err) = be.dispatch(
                        &CancelToken::new(),
                        pb::HostEnvelope {
                            request_id: 0,
                            payload: Some(pb::host_envelope::Payload::OnEvent(ev)),
                        },
                    ) {
                        ent.logs.append(&format!("event dispatch error: {err}"));
                    }
                }
            })
            .ok();
        *self.event_join.lock() = join;
    }

    pub(crate) fn stop_event_worker(&self) {
        self.event_tx.lock().take();
        if let Some(j) = self.event_join.lock().take() {
            let _ = j.join();
        }
    }

    pub(crate) fn enqueue_event(&self, ev: pb::OnEventRequest) {
        let tx = self.event_tx.lock().clone();
        if let Some(tx) = tx {
            // Non-blocking drop preserves audio/TTS latency during extreme chat bursts.
            let _ = tx.try_send(ev);
        }
    }
}

fn stop_entry(ent: &PluginEntry) {
    ent.stop_event_worker();
    ent.stop_ws();
    let be = ent.inner.read().backend.clone();
    if let Some(be) = be {
        be.close();
    }
    ent.ws.wait();
}

fn mark_plugin_admitted(ent: &PluginEntry) {
    let (st, be) = {
        let g = ent.inner.read();
        (g.state, g.backend.clone())
    };
    if st != RunState::Running {
        return;
    }
    if let Some(PluginBackend::Wasm(wb)) = be {
        wb.mark_initialized();
    }
}

type StatusListener = Arc<dyn Fn() + Send + Sync>;
type UiUpdateListener = Arc<dyn Fn(PluginUiUpdate) + Send + Sync>;

/// Coordinates discovery, lifecycle, permission checks, and dispatch for WASM and Native plugins.
pub struct Manager {
    self_weak: RwLock<Weak<Manager>>,
    reload_mu: Mutex<()>,
    entries: RwLock<HashMap<String, Arc<PluginEntry>>>,
    pub(crate) opts: Options,
    pub(crate) kv_store: KvStore,
    closed: AtomicBool,
    instance_seq: AtomicU64,
    sub_seq: AtomicU64,
    listeners: Mutex<HashMap<u64, StatusListener>>,
    ui_sub_seq: AtomicU64,
    ui_listeners: Mutex<HashMap<u64, UiUpdateListener>>,
}

impl Manager {
    /// Creates a plugin `Manager`. No runtimes or databases are opened until `start`/`reload`.
    pub fn new(opts: Options) -> Arc<Self> {
        let mut kv_path = opts.kv_db_path.trim().to_string();
        if kv_path.is_empty() && !opts.base_dir.trim().is_empty() {
            kv_path = PathBuf::from(&opts.base_dir)
                .join("plugins_kv.db")
                .to_string_lossy()
                .to_string();
        }
        if kv_path.is_empty() {
            kv_path = ":memory:".to_string();
        }
        let mgr = Arc::new(Self {
            self_weak: RwLock::new(Weak::new()),
            reload_mu: Mutex::new(()),
            entries: RwLock::new(HashMap::new()),
            opts,
            kv_store: KvStore::new(kv_path),
            closed: AtomicBool::new(false),
            instance_seq: AtomicU64::new(0),
            sub_seq: AtomicU64::new(0),
            listeners: Mutex::new(HashMap::new()),
            ui_sub_seq: AtomicU64::new(0),
            ui_listeners: Mutex::new(HashMap::new()),
        });
        *mgr.self_weak.write() = Arc::downgrade(&mgr);
        mgr
    }

    pub(crate) fn shared_handle(&self) -> Arc<Self> {
        self.self_weak.read().upgrade().expect("Manager Arc alive")
    }

    pub(crate) fn lock_reload(&self) -> parking_lot::MutexGuard<'_, ()> {
        self.reload_mu.lock()
    }

    pub(crate) fn is_closed(&self) -> bool {
        self.closed.load(Ordering::SeqCst)
    }

    pub(crate) fn find_wasm_uuid_by_path(&self, raw: &Path, canon: &Path) -> Option<String> {
        let entries = self.entries.read();
        for ent in entries.values() {
            let g = ent.inner.read();
            if g.runtime == pb::RuntimeKind::Wasm && !g.uuid.is_empty() {
                let p = Path::new(&g.path);
                if p == raw || p.canonicalize().ok().as_deref() == Some(canon) {
                    return Some(g.uuid.clone());
                }
            }
        }
        None
    }

    pub(crate) fn manifest_schema(&self, uuid: &str) -> Vec<pb::SettingField> {
        let ent = self.entries.read().get(uuid).cloned();
        let Some(ent) = ent else {
            return Vec::new();
        };
        let out = ent
            .inner
            .read()
            .manifest
            .as_ref()
            .map(|m| m.global_settings_schema.clone())
            .unwrap_or_default();
        out
    }

    #[cfg(test)]
    pub(crate) fn insert_entry_for_test(&self, key: impl Into<String>, ent: Arc<PluginEntry>) {
        self.entries.write().insert(key.into(), ent);
    }

    #[cfg(test)]
    pub(crate) fn get_entry_for_test(&self, key: &str) -> Option<Arc<PluginEntry>> {
        self.entries.read().get(key).cloned()
    }

    /// Returns the configured plugins base directory.
    pub fn base_dir(&self) -> &str {
        &self.opts.base_dir
    }

    /// Discovers and starts all enabled, trusted plugins.
    pub fn start(&self) -> Result<(), PluginError> {
        self.reload()
    }

    /// Stops all running plugins and re-discovers plugins from disk and `extra_paths`.
    pub fn reload(&self) -> Result<(), PluginError> {
        let _guard = self.reload_mu.lock();
        self.reload_locked()
    }

    pub(crate) fn reload_locked(&self) -> Result<(), PluginError> {
        if self.closed.load(Ordering::SeqCst) {
            return Err(PluginError::Message("plugin manager is closed".into()));
        }

        self.stop_all_entries();

        let cfg = self.current_config();
        if let Some(ref c) = cfg {
            if !c.plugins.enabled {
                self.notify_status_change();
                return Ok(());
            }
        }

        let extra: Vec<String> = cfg
            .as_ref()
            .map(|c| c.plugins.extra_paths.clone())
            .unwrap_or_default();
        let (wasm_paths, native_paths) = discover_plugins(&self.opts.base_dir, &extra);
        if wasm_paths.is_empty() && native_paths.is_empty() {
            self.notify_status_change();
            return Ok(());
        }

        let mut new_entries: HashMap<String, Arc<PluginEntry>> =
            HashMap::with_capacity(wasm_paths.len() + native_paths.len());

        for wp in wasm_paths {
            let ent = self.load_wasm_entry(&wp, cfg.as_ref());
            let uuid = ent.uuid();
            let key = if uuid.is_empty() {
                format!("err:{wp}")
            } else {
                uuid
            };
            if new_entries.contains_key(&key) {
                stop_entry(&ent);
                continue;
            }
            mark_plugin_admitted(&ent);
            new_entries.insert(key, ent);
        }

        for np in native_paths {
            let ent = self.load_native_entry(&np, cfg.as_ref());
            let uuid = ent.uuid();
            let key = if uuid.is_empty() {
                format!("err:{np}")
            } else {
                uuid
            };
            if new_entries.contains_key(&key) {
                stop_entry(&ent);
                continue;
            }
            mark_plugin_admitted(&ent);
            new_entries.insert(key, ent);
        }

        *self.entries.write() = new_entries;
        self.notify_status_change();
        Ok(())
    }

    /// Shuts down all plugin runtimes and closes the KV SQLite database.
    pub fn close(&self) -> Result<(), PluginError> {
        let _guard = self.reload_mu.lock();
        if self.closed.swap(true, Ordering::SeqCst) {
            return Ok(());
        }
        self.stop_all_entries();
        self.kv_store.close();
        Ok(())
    }

    pub(crate) fn stop_all_entries(&self) {
        let old: Vec<Arc<PluginEntry>> = self.entries.write().drain().map(|(_, e)| e).collect();
        for ent in old {
            stop_entry(&ent);
        }
    }

    fn reload_plugin(&self, plugin_uuid: &str) -> Result<(), PluginError> {
        let uuid = plugin_uuid.trim();
        if uuid.is_empty() {
            return self.reload();
        }
        let _guard = self.reload_mu.lock();
        if self.closed.load(Ordering::SeqCst) {
            return Err(PluginError::Message("plugin manager is closed".into()));
        }
        let old = self.entries.read().get(uuid).cloned();
        let Some(old) = old else {
            return self.reload_locked();
        };

        let (rt, path, old_name) = {
            let g = old.inner.read();
            (g.runtime, g.path.clone(), g.name.clone())
        };
        if path.is_empty() {
            return self.reload_locked();
        }

        let cfg = self.current_config();
        if cfg.as_ref().is_some_and(|c| !c.plugins.enabled) {
            let mut entries = self.entries.write();
            if entries.get(uuid).is_some_and(|e| Arc::ptr_eq(e, &old)) {
                entries.remove(uuid);
            }
            drop(entries);
            stop_entry(&old);
            self.notify_status_change();
            return Ok(());
        }

        stop_entry(&old);

        if !Path::new(&path).exists() {
            let mut entries = self.entries.write();
            if entries.get(uuid).is_some_and(|e| Arc::ptr_eq(e, &old)) {
                entries.remove(uuid);
            }
            drop(entries);
            self.notify_status_change();
            return Ok(());
        }

        let new_ent = match rt {
            pb::RuntimeKind::Wasm => self.load_wasm_entry(&path, cfg.as_ref()),
            pb::RuntimeKind::Native => self.load_native_entry(&path, cfg.as_ref()),
            _ => return self.reload_locked(),
        };

        let new_uuid = new_ent.uuid();
        let new_key = if new_uuid.is_empty() {
            format!("err:{path}")
        } else {
            new_uuid
        };

        if new_key != uuid {
            let conflict_path = {
                let entries = self.entries.read();
                entries.get(&new_key).and_then(|existing| {
                    if !Arc::ptr_eq(existing, &old) {
                        Some(existing.inner.read().path.clone())
                    } else {
                        None
                    }
                })
            };
            if let Some(existing_path) = conflict_path {
                stop_entry(&new_ent);
                let msg = format!(
                    "plugin UUID collision: {new_key:?} is already loaded from {existing_path}"
                );
                let err_ent = Arc::new(PluginEntry {
                    instance_id: self.instance_seq.fetch_add(1, Ordering::SeqCst) + 1,
                    inner: RwLock::new(EntryInner {
                        uuid: uuid.to_string(),
                        name: old_name,
                        version: String::new(),
                        author: String::new(),
                        description: String::new(),
                        runtime: rt,
                        path,
                        binary_path: String::new(),
                        binary_sha256: String::new(),
                        manifest: None,
                        action_visuals: BTreeMap::new(),
                        state: RunState::Error,
                        err_msg: msg.clone(),
                        api_err: Some(pb::ApiError {
                            code: pb::ErrorCode::InvalidArgument as i32,
                            message: msg.clone(),
                            ..Default::default()
                        }),
                        backend: None,
                    }),
                    logs: Arc::new(LogBuffer::new()),
                    ws: Arc::new(WsHub::new()),
                    event_tx: Mutex::new(None),
                    event_join: Mutex::new(None),
                });
                let mut entries = self.entries.write();
                if entries.get(uuid).is_none_or(|e| Arc::ptr_eq(e, &old)) {
                    entries.insert(uuid.to_string(), err_ent);
                }
                drop(entries);
                self.notify_status_change();
                return Err(PluginError::Message(msg));
            }
            let mut entries = self.entries.write();
            if entries.get(uuid).is_some_and(|e| Arc::ptr_eq(e, &old)) {
                entries.remove(uuid);
            }
            mark_plugin_admitted(&new_ent);
            entries.insert(new_key, new_ent);
        } else {
            mark_plugin_admitted(&new_ent);
            self.entries.write().insert(new_key, new_ent);
        }

        self.notify_status_change();
        Ok(())
    }

    fn load_wasm_entry(&self, path: &str, cfg: Option<&Config>) -> Arc<PluginEntry> {
        let name = Path::new(path)
            .file_name()
            .and_then(|s| s.to_str())
            .unwrap_or("plugin.wasm")
            .to_string();
        let ent = Arc::new(PluginEntry {
            instance_id: self.instance_seq.fetch_add(1, Ordering::SeqCst) + 1,
            inner: RwLock::new(EntryInner {
                uuid: String::new(),
                name,
                version: String::new(),
                author: String::new(),
                description: String::new(),
                runtime: pb::RuntimeKind::Wasm,
                path: path.to_string(),
                binary_path: String::new(),
                binary_sha256: String::new(),
                manifest: None,
                action_visuals: BTreeMap::new(),
                state: RunState::Error,
                err_msg: String::new(),
                api_err: None,
                backend: None,
            }),
            logs: Arc::new(LogBuffer::new()),
            ws: Arc::new(WsHub::new()),
            event_tx: Mutex::new(None),
            event_join: Mutex::new(None),
        });

        let wasm_bytes = match fs::read(path) {
            Ok(b) => b,
            Err(e) => {
                ent.inner.write().err_msg = format!("read wasm file: {e}");
                return ent;
            }
        };
        let hash = hex::encode(Sha256::digest(&wasm_bytes));
        ent.inner.write().binary_sha256 = hash;

        let (be_opt, manifest_opt, api_err_opt, err_opt) = WasmBackend::new(
            self.shared_handle(),
            Arc::clone(&ent),
            Path::new(path),
            wasm_bytes,
        );
        if let Some(ref man) = manifest_opt {
            let mut g = ent.inner.write();
            g.uuid = man.uuid.trim().to_string();
            g.name = man.name.trim().to_string();
            g.version = man.version.trim().to_string();
            g.author = man.author.trim().to_string();
            g.description = man.description.trim().to_string();
            g.manifest = Some(man.clone());
        }
        if api_err_opt.is_some() || err_opt.is_some() {
            let ae = api_err_opt.unwrap_or_else(|| pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: err_opt.unwrap_or_default(),
                ..Default::default()
            });
            ent.set_error(ae);
            return ent;
        }
        let be = be_opt.expect("wasm backend initialized");
        let min_ver = manifest_opt
            .as_ref()
            .map(|m| m.min_towncrier_version.as_str())
            .unwrap_or("");
        if let Some(ae) = check_min_towncrier_version(min_ver, &self.opts.callbacks.app_version) {
            be.close();
            ent.set_error(ae);
            return ent;
        }

        let uuid = ent.uuid();
        if is_plugin_disabled(cfg, &uuid) {
            be.close();
            ent.inner.write().state = RunState::Disabled;
            return ent;
        }

        let backend = PluginBackend::Wasm(be);
        ent.inner.write().backend = Some(backend.clone());
        ent.ws.start(Arc::clone(&ent));
        if let Err(err) = self.init_backend(&ent, &backend) {
            ent.ws.stop();
            backend.close();
            ent.ws.wait();
            ent.inner.write().backend = None;
            ent.set_error(pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: format!("Plugin Init failed: {err}"),
                ..Default::default()
            });
            return ent;
        }

        ent.inner.write().state = RunState::Running;
        ent.start_event_worker();
        ent
    }

    fn load_native_entry(&self, json_path: &str, cfg: Option<&Config>) -> Arc<PluginEntry> {
        let dir_name = Path::new(json_path)
            .parent()
            .and_then(|p| p.file_name())
            .and_then(|s| s.to_str())
            .unwrap_or("native")
            .to_string();
        let ent = Arc::new(PluginEntry {
            instance_id: self.instance_seq.fetch_add(1, Ordering::SeqCst) + 1,
            inner: RwLock::new(EntryInner {
                uuid: String::new(),
                name: dir_name,
                version: String::new(),
                author: String::new(),
                description: String::new(),
                runtime: pb::RuntimeKind::Native,
                path: json_path.to_string(),
                binary_path: String::new(),
                binary_sha256: String::new(),
                manifest: None,
                action_visuals: BTreeMap::new(),
                state: RunState::Error,
                err_msg: String::new(),
                api_err: None,
                backend: None,
            }),
            logs: Arc::new(LogBuffer::new()),
            ws: Arc::new(WsHub::new()),
            event_tx: Mutex::new(None),
            event_join: Mutex::new(None),
        });

        let (desc, bin_path, sha_hex, parse_err) = parse_native_descriptor_partial(json_path);
        let bin_str = bin_path.to_string_lossy().to_string();
        {
            let mut g = ent.inner.write();
            if !desc.uuid.is_empty() {
                g.uuid = desc.uuid.clone();
            }
            if !desc.name.is_empty() {
                g.name = desc.name.clone();
            }
            g.version = desc.version.clone();
            g.author = desc.author.clone();
            g.description = desc.description.clone();
            g.binary_path = bin_str.clone();
            g.binary_sha256 = sha_hex.clone();
        }
        if let Some(e) = parse_err {
            ent.set_error(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: e.to_string(),
                ..Default::default()
            });
            return ent;
        }

        if let Some(ae) = check_min_towncrier_version(
            desc.effective_min_towncrier_version(),
            &self.opts.callbacks.app_version,
        ) {
            ent.set_error(ae);
            return ent;
        }

        if is_plugin_disabled(cfg, &desc.uuid) {
            ent.inner.write().state = RunState::Disabled;
            return ent;
        }

        if let Some(c) = cfg {
            let dir = Path::new(json_path)
                .parent()
                .unwrap_or_else(|| Path::new("."));
            let id = dir.file_name().and_then(|s| s.to_str()).unwrap_or("");
            let native_root = PathBuf::from(self.base_dir()).join("native");
            if dir.parent() == Some(native_root.as_path())
                && c.plugins
                    .trusted_native
                    .get(id)
                    .is_some_and(|t| !t.package_sha256.is_empty())
                && desc.uuid != id
            {
                ent.set_error(pb::ApiError {
                    code: pb::ErrorCode::InvalidArgument as i32,
                    message: "Curated plugin identity changed. Reinstall the verified release."
                        .into(),
                    ..Default::default()
                });
                return ent;
            }
            if let Some(pin) = c.plugins.trusted_native.get(&desc.uuid) {
                if !pin.package_sha256.is_empty() {
                    let expected = native_root.join(&desc.uuid);
                    let sum = package_digest(dir).ok();
                    if dir != expected
                        || bin_str != pin.binary_path
                        || sum.as_deref() != Some(pin.package_sha256.as_str())
                        || sha_hex != pin.sha256
                    {
                        ent.set_error(pb::ApiError {
                            code: pb::ErrorCode::InvalidArgument as i32,
                            message: "Curated package verification failed. Open Browse Plugins and reinstall the verified release.".into(),
                            ..Default::default()
                        });
                        return ent;
                    }
                }
            }
        }

        if !is_native_trusted(cfg, &desc.uuid, &sha_hex) {
            ent.inner.write().state = RunState::AwaitingTrust;
            return ent;
        }

        let (be_opt, manifest_opt, api_err_opt, err_opt) =
            NativeBackend::start(self.shared_handle(), Arc::clone(&ent), &desc, &bin_path);
        if let Some(ref man) = manifest_opt {
            let mut g = ent.inner.write();
            g.manifest = Some(man.clone());
            if !man.uuid.is_empty() {
                g.uuid = man.uuid.clone();
            }
            if !man.name.is_empty() {
                g.name = man.name.clone();
            }
            if !man.version.is_empty() {
                g.version = man.version.clone();
            }
        }
        if api_err_opt.is_some() || err_opt.is_some() {
            let ae = api_err_opt.unwrap_or_else(|| pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: err_opt.unwrap_or_default(),
                ..Default::default()
            });
            ent.set_error(ae);
            return ent;
        }
        let be = be_opt.expect("native backend initialized");
        let min_ver = manifest_opt
            .as_ref()
            .map(|m| m.min_towncrier_version.as_str())
            .unwrap_or("");
        if let Some(ae) = check_min_towncrier_version(min_ver, &self.opts.callbacks.app_version) {
            be.close();
            ent.set_error(ae);
            return ent;
        }

        let backend = PluginBackend::Native(be);
        ent.inner.write().backend = Some(backend.clone());
        ent.ws.start(Arc::clone(&ent));
        if let Err(err) = self.init_backend(&ent, &backend) {
            ent.ws.stop();
            backend.close();
            ent.ws.wait();
            ent.inner.write().backend = None;
            ent.set_error(pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: format!("Plugin Init failed: {err}"),
                ..Default::default()
            });
            return ent;
        }

        ent.inner.write().state = RunState::Running;
        ent.start_event_worker();
        ent
    }

    pub(crate) fn init_backend(&self, ent: &PluginEntry, be: &PluginBackend) -> Result<(), String> {
        let app_ver = if self.opts.callbacks.app_version.is_empty() {
            "dev".to_string()
        } else {
            self.opts.callbacks.app_version.clone()
        };
        let gs = self.get_global_settings(&ent.uuid());
        let now = Local::now();
        let tz_off = now.offset().fix().local_minus_utc();
        let tz_name = now.format("%Z").to_string();

        let resp = be.dispatch(
            &CancelToken::new(),
            pb::HostEnvelope {
                request_id: 0,
                payload: Some(pb::host_envelope::Payload::Init(pb::InitRequest {
                    host_api_version: Some(pb::ProtocolVersion {
                        major: HOST_API_MAJOR,
                        minor: HOST_API_MINOR,
                        patch: HOST_API_PATCH,
                        min_host_minor: HOST_API_MINOR,
                    }),
                    host_app_version: app_ver,
                    supported_capabilities: SUPPORTED_CAPABILITIES
                        .iter()
                        .map(|s| (*s).to_string())
                        .collect(),
                    global_settings: Some(gs),
                    host_utc_offset_seconds: tz_off,
                    host_tz_name: tz_name,
                })),
            },
        )?;
        if let Some(pb::plugin_envelope::Payload::Ack(ack)) = resp.payload {
            if !ack.ok {
                return Err(ack
                    .error
                    .map(|e| e.message)
                    .unwrap_or_else(|| "plugin rejected Init".into()));
            }
        }
        Ok(())
    }

    /// Returns a sorted snapshot of all discovered plugins and their current state.
    pub fn plugins(&self) -> Vec<PluginStatus> {
        let entries: Vec<Arc<PluginEntry>> = self.entries.read().values().cloned().collect();
        let mut out = Vec::with_capacity(entries.len());
        for ent in entries {
            let g = ent.inner.read();
            let (api_ver, caps, perms, allowed, schema, actions, triggers, views, overlay_widgets) =
                if let Some(ref man) = g.manifest {
                    let allowed = man
                        .permissions
                        .as_ref()
                        .map(|p| p.allowed_hosts.clone())
                        .unwrap_or_default();
                    (
                        format_version(man.api_version.as_ref()),
                        man.required_capabilities.clone(),
                        man.permissions.clone(),
                        allowed,
                        man.global_settings_schema.clone(),
                        man.actions.clone(),
                        man.triggers.clone(),
                        man.views.clone(),
                        man.overlay_widgets.clone(),
                    )
                } else {
                    (
                        String::new(),
                        Vec::new(),
                        None,
                        Vec::new(),
                        Vec::new(),
                        Vec::new(),
                        Vec::new(),
                        Vec::new(),
                        Vec::new(),
                    )
                };
            out.push(PluginStatus {
                instance_id: ent.instance_id,
                uuid: g.uuid.clone(),
                name: g.name.clone(),
                version: g.version.clone(),
                author: g.author.clone(),
                description: g.description.clone(),
                runtime: g.runtime,
                path: g.path.clone(),
                binary_path: g.binary_path.clone(),
                binary_sha256: g.binary_sha256.clone(),
                api_version: api_ver,
                required_capabilities: caps,
                permissions: perms,
                allowed_hosts: allowed,
                has_global_settings: !schema.is_empty(),
                global_schema: schema,
                action_count: actions.len(),
                actions,
                action_visuals: g.action_visuals.clone(),
                triggers,
                views,
                overlay_widgets,
                state: g.state,
                error: g.err_msg.clone(),
                api_error: g.api_err.clone(),
            });
        }
        out.sort_by(|a, b| {
            let c = a
                .name
                .to_ascii_lowercase()
                .cmp(&b.name.to_ascii_lowercase());
            if c != CmpOrdering::Equal {
                c
            } else {
                a.path.cmp(&b.path)
            }
        });
        out
    }

    /// Returns the UUID of the first running plugin declaring `capability`, sorted by UUID.
    pub fn find_running_plugin_by_capability(&self, capability: &str) -> Option<String> {
        let want = capability.trim();
        if want.is_empty() {
            return None;
        }
        let mut matches: Vec<String> = self
            .plugins()
            .into_iter()
            .filter(|st| {
                st.state == RunState::Running
                    && st.required_capabilities.iter().any(|c| c == want)
                    && !st.uuid.trim().is_empty()
            })
            .map(|st| st.uuid)
            .collect();
        matches.sort();
        matches.into_iter().next()
    }

    /// Returns the status of any discovered plugin declaring `capability` (or matching the
    /// well-known Streamer.bot C# sidecar UUID when awaiting trust before manifest discovery).
    pub fn find_plugin_by_capability(&self, capability: &str) -> Option<PluginStatus> {
        let want = capability.trim();
        if want.is_empty() {
            return None;
        }
        let mut matches: Vec<PluginStatus> = self
            .plugins()
            .into_iter()
            .filter(|st| {
                st.required_capabilities.iter().any(|c| c == want)
                    || (want == "compat.streamerbot.v1"
                        && st
                            .uuid
                            .trim()
                            .eq_ignore_ascii_case("com.mrpoundsign.towncrier.sbcompat"))
            })
            .collect();
        matches.sort_by(|a, b| {
            a.uuid
                .to_ascii_lowercase()
                .cmp(&b.uuid.to_ascii_lowercase())
        });
        matches.into_iter().next()
    }

    /// Returns the latest buffered log lines for `plugin_uuid`.
    pub fn plugin_logs(&self, plugin_uuid: &str) -> Vec<String> {
        self.entries
            .read()
            .get(plugin_uuid.trim())
            .map(|e| e.logs.snapshot())
            .unwrap_or_default()
    }

    /// Enables or disables a plugin in config and reloads that plugin.
    pub fn set_plugin_enabled(&self, plugin_uuid: &str, enabled: bool) -> Result<(), PluginError> {
        let uuid = plugin_uuid.trim();
        if uuid.is_empty() {
            return Err(PluginError::Message("plugin UUID cannot be empty".into()));
        }
        if let Some(update_cfg) = &self.opts.callbacks.update_config {
            let uuid_s = uuid.to_string();
            update_cfg(&mut |c| {
                c.plugins.disabled_plugins.retain(|id| id != &uuid_s);
                if !enabled {
                    c.plugins.disabled_plugins.push(uuid_s.clone());
                }
            })
            .map_err(PluginError::Message)?;
        }
        self.reload_plugin(uuid)
    }

    /// Records user approval for a native plugin's current binary SHA-256 and reloads that plugin.
    pub fn trust_native_plugin(&self, plugin_uuid: &str) -> Result<(), PluginError> {
        let uuid = plugin_uuid.trim();
        let ent = self
            .entries
            .read()
            .get(uuid)
            .cloned()
            .ok_or_else(|| PluginError::Message(format!("unknown plugin {uuid:?}")))?;
        let (rt, hash, bin_path) = {
            let g = ent.inner.read();
            (g.runtime, g.binary_sha256.clone(), g.binary_path.clone())
        };
        if rt != pb::RuntimeKind::Native {
            return Err(PluginError::Message(
                "only native plugins require trust approval".into(),
            ));
        }
        if hash.is_empty() {
            return Err(PluginError::Message(
                "native plugin binary hash unavailable".into(),
            ));
        }
        if let Some(update_cfg) = &self.opts.callbacks.update_config {
            let uuid_s = uuid.to_string();
            update_cfg(&mut |c| {
                c.plugins.trusted_native.insert(
                    uuid_s.clone(),
                    TrustedNativePlugin {
                        package_sha256: String::new(),
                        sha256: hash.clone(),
                        approved_at: chrono::Utc::now().to_rfc3339(),
                        binary_path: bin_path.clone(),
                    },
                );
            })
            .map_err(PluginError::Message)?;
        }
        self.reload_plugin(uuid)
    }

    /// Removes trust approval for a native plugin and reloads that plugin.
    pub fn revoke_native_trust(&self, plugin_uuid: &str) -> Result<(), PluginError> {
        let uuid = plugin_uuid.trim();
        if let Some(update_cfg) = &self.opts.callbacks.update_config {
            let uuid_s = uuid.to_string();
            update_cfg(&mut |c| {
                if let Some(pin) = c.plugins.trusted_native.get_mut(&uuid_s) {
                    if !pin.package_sha256.is_empty() {
                        pin.sha256.clear();
                    } else {
                        c.plugins.trusted_native.remove(&uuid_s);
                    }
                }
            })
            .map_err(PluginError::Message)?;
        }
        self.reload_plugin(uuid)
    }

    /// Dispatches an interactive button action from Settings -> Plugins -> Configure.
    pub fn invoke_config_action(
        &self,
        ctx: &CancelToken,
        plugin_uuid: &str,
        action_key: &str,
        settings: Option<pb::SettingsMap>,
    ) -> Result<(), PluginError> {
        let uuid = plugin_uuid.trim();
        let ent = self
            .entries
            .read()
            .get(uuid)
            .cloned()
            .ok_or_else(|| PluginError::Message(format!("unknown plugin {uuid:?}")))?;
        let (be, st, name, manifest) = {
            let g = ent.inner.read();
            (
                g.backend.clone(),
                g.state,
                g.name.clone(),
                g.manifest.clone(),
            )
        };
        let Some(be) = be.filter(|_| st == RunState::Running) else {
            return Err(PluginError::Message(format!(
                "plugin {name:?} is not running"
            )));
        };

        let file_overrides = match (settings.as_ref(), manifest.as_ref()) {
            (Some(sm), Some(man)) => {
                let file_keys = schema_file_keys(&man.global_settings_schema);
                if file_keys.is_empty() {
                    None
                } else {
                    let mut ov = HashMap::new();
                    for fk in file_keys {
                        if let Some(sv) = sm.values.get(&fk) {
                            let val = match &sv.kind {
                                Some(pb::setting_value::Kind::StringVal(s)) => s.trim().to_string(),
                                _ => String::new(),
                            };
                            ov.insert(fk, val);
                        }
                    }
                    if ov.is_empty() {
                        None
                    } else {
                        Some(ov)
                    }
                }
            }
            _ => None,
        };

        let resp = be
            .dispatch_with_file_overrides(
                ctx,
                pb::HostEnvelope {
                    request_id: 0,
                    payload: Some(pb::host_envelope::Payload::OnConfigAction(
                        pb::OnConfigActionRequest {
                            action_key: action_key.to_string(),
                            settings,
                        },
                    )),
                },
                file_overrides,
            )
            .map_err(PluginError::Message)?;

        if let Some(pb::plugin_envelope::Payload::Ack(ack)) = resp.payload {
            if !ack.ok {
                if let Some(api_err) = tc_pluginsdk::from_proto(ack.error.as_ref()) {
                    return Err(PluginError::Api(api_err));
                }
                return Err(PluginError::Message("config action failed".into()));
            }
        }
        Ok(())
    }

    pub(crate) fn notify_global_settings(
        &self,
        plugin_uuid: &str,
        settings: pb::SettingsMap,
    ) -> Result<(), PluginError> {
        let Some(ent) = self.entries.read().get(plugin_uuid).cloned() else {
            return Ok(());
        };
        let (be, st) = {
            let g = ent.inner.read();
            (g.backend.clone(), g.state)
        };
        let Some(be) = be.filter(|_| st == RunState::Running) else {
            return Ok(());
        };
        let resp = be
            .dispatch(
                &CancelToken::new(),
                pb::HostEnvelope {
                    request_id: 0,
                    payload: Some(pb::host_envelope::Payload::OnGlobalSettings(
                        pb::OnGlobalSettingsRequest {
                            settings: Some(settings),
                        },
                    )),
                },
            )
            .map_err(PluginError::Message)?;
        if let Some(pb::plugin_envelope::Payload::Ack(ack)) = resp.payload {
            if !ack.ok {
                if let Some(api_err) = tc_pluginsdk::from_proto(ack.error.as_ref()) {
                    return Err(PluginError::Api(api_err));
                }
            }
        }
        Ok(())
    }

    /// Fans out a normalized `Event` to all running plugins with `read_events` permission.
    pub fn dispatch_stream_event(&self, ev: &Event) {
        self.dispatch_stream_event_with_state(ev, 0, false);
    }

    /// Fans out a normalized `Event` along with active live stream session metadata.
    pub fn dispatch_stream_event_with_state(
        &self,
        ev: &Event,
        stream_session_id: i64,
        stream_is_live: bool,
    ) {
        let mut pb_ev = chat_event_to_proto(ev);
        pb_ev.stream_session_id = stream_session_id;
        pb_ev.stream_is_live = stream_is_live;
        let kind_str = ev.kind.as_str();
        let req = pb::OnEventRequest {
            event: Some(pb::on_event_request::Event::StreamEvent(pb_ev)),
        };

        let entries: Vec<Arc<PluginEntry>> = self.entries.read().values().cloned().collect();
        for ent in entries {
            let ok = {
                let g = ent.inner.read();
                g.state == RunState::Running
                    && g.manifest.as_ref().is_some_and(|m| {
                        m.permissions.as_ref().is_some_and(|p| p.read_events)
                            && event_subscribed(&m.subscribed_events, kind_str)
                    })
            };
            if ok {
                ent.enqueue_event(req.clone());
            }
        }
    }

    /// Fans out a moderation sync event to subscribed plugins.
    pub fn dispatch_moderation_event(&self, ev: &ModerationEvent) {
        let req = pb::OnEventRequest {
            event: Some(pb::on_event_request::Event::ModerationEvent(
                pb::ModerationEvent {
                    platform: ev.platform.clone(),
                    channel: ev.channel.clone(),
                    action: ev.action.as_str().to_string(),
                    target_message_id: ev.target_message_id.clone(),
                    target_user_id: ev.target_user_id.clone(),
                    timestamp_unix_ms: ev.timestamp.timestamp_millis(),
                },
            )),
        };
        self.fan_out_event("moderation", req);
    }

    /// Fans out TTS start/finish notifications to subscribed plugins.
    pub fn dispatch_tts_lifecycle(&self, ev: pb::TtsSpeechLifecycleEvent) {
        self.fan_out_event(
            "tts_lifecycle",
            pb::OnEventRequest {
                event: Some(pb::on_event_request::Event::TtsLifecycle(ev)),
            },
        );
    }

    /// Fans out microphone activity transitions to subscribed plugins.
    pub fn dispatch_mic_activity(&self, ev: pb::MicActivityEvent) {
        self.fan_out_event(
            "mic_activity",
            pb::OnEventRequest {
                event: Some(pb::on_event_request::Event::MicActivity(ev)),
            },
        );
    }

    /// Fans out finalized STT transcripts to subscribed plugins.
    pub fn dispatch_voice_transcript(&self, ev: pb::VoiceTranscriptEvent) {
        self.fan_out_event(
            "stt_transcript",
            pb::OnEventRequest {
                event: Some(pb::on_event_request::Event::VoiceTranscript(ev)),
            },
        );
    }

    fn fan_out_event(&self, kind: &str, req: pb::OnEventRequest) {
        let entries: Vec<Arc<PluginEntry>> = self.entries.read().values().cloned().collect();
        for ent in entries {
            let ok = {
                let g = ent.inner.read();
                g.state == RunState::Running
                    && g.manifest.as_ref().is_some_and(|m| {
                        m.permissions.as_ref().is_some_and(|p| p.read_events)
                            && event_subscribed(&m.subscribed_events, kind)
                    })
            };
            if ok {
                ent.enqueue_event(req.clone());
            }
        }
    }

    /// Runs synchronous pre-TTS middleware across subscribed plugins within a strict <= 500ms budget.
    #[allow(clippy::too_many_arguments)]
    pub fn invoke_before_tts(
        &self,
        ctx: &CancelToken,
        ev: &Event,
        proposed_text: &str,
        proposed_voice: &str,
        proposed_speed: f32,
        stream_session_id: i64,
        stream_is_live: bool,
    ) -> BeforeTtsResult {
        let mut out = BeforeTtsResult {
            consume: false,
            final_text: proposed_text.to_string(),
            final_voice: proposed_voice.to_string(),
            final_speed: proposed_speed,
        };

        let targets: Vec<(Arc<PluginEntry>, PluginBackend)> = {
            let entries = self.entries.read();
            entries
                .values()
                .filter_map(|ent| {
                    let g = ent.inner.read();
                    if g.state == RunState::Running && subscribes_before_tts(g.manifest.as_ref()) {
                        g.backend.clone().map(|be| (Arc::clone(ent), be))
                    } else {
                        None
                    }
                })
                .collect()
        };
        if targets.is_empty() {
            return out;
        }

        let budget_ctx = ctx.with_timeout(Duration::from_millis(500));
        let mut pb_ev = chat_event_to_proto(ev);
        pb_ev.stream_session_id = stream_session_id;
        pb_ev.stream_is_live = stream_is_live;

        for (ent, be) in targets {
            if budget_ctx.is_cancelled() {
                break;
            }
            let res = be.dispatch(
                &budget_ctx,
                pb::HostEnvelope {
                    request_id: 0,
                    payload: Some(pb::host_envelope::Payload::BeforeTts(
                        pb::BeforeTtsRequest {
                            event: Some(pb_ev.clone()),
                            proposed_text: out.final_text.clone(),
                            proposed_voice: out.final_voice.clone(),
                            proposed_speed: out.final_speed,
                        },
                    )),
                },
            );
            match res {
                Err(err) => {
                    ent.logs.append(&format!("before_tts error: {err}"));
                }
                Ok(resp) => {
                    if let Some(pb::plugin_envelope::Payload::BeforeTtsResponse(b_resp)) =
                        resp.payload
                    {
                        if !b_resp.override_text.is_empty() {
                            out.final_text = b_resp.override_text;
                        }
                        if !b_resp.override_voice.trim().is_empty() {
                            out.final_voice = b_resp.override_voice.trim().to_string();
                        }
                        if b_resp.override_speed > 0.0 {
                            out.final_speed = b_resp.override_speed;
                        }
                        if b_resp.consume {
                            out.consume = true;
                            return out;
                        }
                    }
                }
            }
        }
        out
    }

    /// Invokes an action declared by `plugin_uuid` and returns `(continue_chain, updated_args)`.
    pub fn run_plugin_action(
        &self,
        ctx: &CancelToken,
        plugin_uuid: &str,
        action_id: &str,
        args: Option<pb::ActionArgs>,
    ) -> Result<(bool, Option<pb::ActionArgs>), PluginError> {
        let (_, be, man) = self.running_backend(plugin_uuid)?;
        let has_cap = man.as_ref().is_some_and(|m| {
            m.required_capabilities
                .iter()
                .any(|c| c == "bot.actions.v1")
        });
        let has_actions = man.as_ref().is_some_and(|m| !m.actions.is_empty());
        if !has_actions && !has_cap {
            return Err(PluginError::Api(ApiError::new(
                pb::ErrorCode::UnsupportedCapability,
                "plugin does not declare any automatable actions",
            )));
        }

        let resp = be
            .dispatch(
                ctx,
                pb::HostEnvelope {
                    request_id: 0,
                    payload: Some(pb::host_envelope::Payload::RunAction(
                        pb::RunActionRequest {
                            action_id: action_id.to_string(),
                            args: args.clone(),
                        },
                    )),
                },
            )
            .map_err(PluginError::Message)?;

        match resp.payload {
            Some(pb::plugin_envelope::Payload::Ack(ack)) => {
                if !ack.ok {
                    if let Some(ae) = tc_pluginsdk::from_proto(ack.error.as_ref()) {
                        return Err(PluginError::Api(ae));
                    }
                }
                Ok((ack.ok, args))
            }
            Some(pb::plugin_envelope::Payload::RunActionResponse(ra)) => {
                if let Some(ae) = tc_pluginsdk::from_proto(ra.error.as_ref()) {
                    return Err(PluginError::Api(ae));
                }
                let updated = ra.updated_args.or(args);
                Ok((ra.continue_chain, updated))
            }
            _ => Err(PluginError::Message(
                "plugin returned unexpected response for RunAction".into(),
            )),
        }
    }

    pub(crate) fn handle_host_call(
        &self,
        ctx: &CancelToken,
        ent: &Arc<PluginEntry>,
        p_env: &pb::PluginEnvelope,
    ) -> pb::HostCallResponse {
        #[cfg(test)]
        let overrides = TestOverridesGuard::current();
        #[cfg(not(test))]
        let overrides: Option<HashMap<String, String>> = None;
        self.handle_host_call_with_overrides(ctx, ent, p_env, overrides.as_ref())
    }

    pub(crate) fn handle_host_call_with_overrides(
        &self,
        ctx: &CancelToken,
        ent: &Arc<PluginEntry>,
        p_env: &pb::PluginEnvelope,
        file_overrides: Option<&HashMap<String, String>>,
    ) -> pb::HostCallResponse {
        let (uuid, manifest, rt, be) = {
            let g = ent.inner.read();
            (
                g.uuid.clone(),
                g.manifest.clone(),
                g.runtime,
                g.backend.clone(),
            )
        };
        let perms = manifest.as_ref().and_then(|m| m.permissions.as_ref());
        let caps = manifest
            .as_ref()
            .map(|m| m.required_capabilities.as_slice())
            .unwrap_or(&[]);

        match &p_env.payload {
            Some(pb::plugin_envelope::Payload::Log(log_req)) => {
                let lvl = pb::LogLevel::try_from(log_req.level)
                    .unwrap_or(pb::LogLevel::Unspecified)
                    .as_str_name()
                    .trim_start_matches("LOG_LEVEL_");
                ent.logs.append(&format!("[{lvl}] {}", log_req.message));
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::GetGlobalSettings(_)) => ok_resp(Some(
                pb::host_call_response::Result::GlobalSettings(pb::GetGlobalSettingsResponse {
                    settings: Some(self.get_global_settings(&uuid)),
                }),
            )),
            Some(pb::plugin_envelope::Payload::SaveGlobalSettings(req)) => {
                let schema = manifest
                    .as_ref()
                    .map(|m| m.global_settings_schema.as_slice());
                if let Err(e) =
                    self.save_global_settings_with_schema(&uuid, req.settings.as_ref(), schema)
                {
                    return host_err_resp(pb::ErrorCode::Internal, e.to_string());
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::SetTimer(req)) => {
                let Some(be) = be else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "plugin backend is not active",
                    );
                };
                if let Some(ae) = be.set_timer(&req.timer_id, &req.context, req.interval_ms) {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(ae),
                        result: None,
                    };
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::HttpRequest(req)) => {
                let allowed = perms.map(|p| p.allowed_hosts.clone()).unwrap_or_default();
                let enforce = rt == pb::RuntimeKind::Wasm || !allowed.is_empty();
                if req.r#async {
                    if enforce && !is_host_allowed(&req.url, &allowed) {
                        return host_err_resp(
                            pb::ErrorCode::PermissionDenied,
                            format!(
                                "HTTP request to {:?} blocked by plugin allowed_hosts sandbox",
                                req.url
                            ),
                        );
                    }
                    let req_copy = req.clone();
                    let async_id = req_copy.async_id.clone();
                    let _ = thread::Builder::new()
                        .name("tc-plugin-http".into())
                        .spawn(move || {
                            let (resp, _) = execute_http(&allowed, enforce, Some(&req_copy));
                            if let Some(be) = be {
                                let _ = be.dispatch(
                                    &CancelToken::new(),
                                    pb::HostEnvelope {
                                        request_id: 0,
                                        payload: Some(pb::host_envelope::Payload::OnHttpResult(
                                            pb::OnHttpResultRequest {
                                                async_id,
                                                response: resp,
                                            },
                                        )),
                                    },
                                );
                            }
                        });
                    return ok_resp(None);
                }

                let (resp, api_err) = execute_http(&allowed, enforce, Some(req));
                if let Some(ae) = api_err {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(ae),
                        result: None,
                    };
                }
                ok_resp(resp.map(pb::host_call_response::Result::HttpResponse))
            }
            Some(pb::plugin_envelope::Payload::Speak(req)) => {
                if !perms.is_some_and(|p| p.speak_tts) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare speak_tts permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_speak else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "TTS speak callback unavailable",
                    );
                };
                if let Err(e) = cb(SpeakRequest {
                    plugin_uuid: uuid,
                    text: req.text.clone(),
                    voice_id: req.voice_id.clone(),
                    speed: req.speed,
                    priority: req.priority,
                    username: req.username.clone(),
                }) {
                    return host_err_resp(pb::ErrorCode::HostNotReady, e);
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::KvGet(req)) => {
                if !perms.is_some_and(|p| p.kv_storage) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare kv_storage permission",
                    );
                }
                match self.kv_store.get(&uuid, &req.key) {
                    Ok((value, found)) => ok_resp(Some(pb::host_call_response::Result::KvGet(
                        pb::KvGetResponse { found, value },
                    ))),
                    Err(ae) => pb::HostCallResponse {
                        ok: false,
                        error: Some(ae),
                        result: None,
                    },
                }
            }
            Some(pb::plugin_envelope::Payload::KvSet(req)) => {
                if !perms.is_some_and(|p| p.kv_storage) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare kv_storage permission",
                    );
                }
                if let Err(ae) = self.kv_store.set(&uuid, &req.key, &req.value) {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(ae),
                        result: None,
                    };
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::KvDelete(req)) => {
                if !perms.is_some_and(|p| p.kv_storage) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare kv_storage permission",
                    );
                }
                if let Err(ae) = self.kv_store.delete(&uuid, &req.key) {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(ae),
                        result: None,
                    };
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::KvList(req)) => {
                if !perms.is_some_and(|p| p.kv_storage) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare kv_storage permission",
                    );
                }
                match self.kv_store.list(&uuid, &req.prefix, req.limit) {
                    Ok(keys) => ok_resp(Some(pb::host_call_response::Result::KvList(
                        pb::KvListResponse { keys },
                    ))),
                    Err(ae) => pb::HostCallResponse {
                        ok: false,
                        error: Some(ae),
                        result: None,
                    },
                }
            }
            Some(pb::plugin_envelope::Payload::OverlayBroadcast(req)) => {
                if !perms.is_some_and(|p| p.overlay_broadcast) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare overlay_broadcast permission",
                    );
                }
                if let Some(cb) = &self.opts.callbacks.on_overlay_broadcast {
                    cb(&uuid, &req.event_name, &req.json_payload);
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::PushUiSnapshot(snap)) => {
                if !perms.is_some_and(|p| p.ui_views) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare ui_views permission",
                    );
                }
                self.notify_ui_update(PluginUiUpdate {
                    plugin_uuid: uuid,
                    view_id: snap.view_id.clone(),
                    snapshot: Some(snap.clone()),
                    patch: None,
                });
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::PushUiPatch(patch)) => {
                if !perms.is_some_and(|p| p.ui_views) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare ui_views permission",
                    );
                }
                self.notify_ui_update(PluginUiUpdate {
                    plugin_uuid: uuid,
                    view_id: patch.view_id.clone(),
                    snapshot: None,
                    patch: Some(patch.clone()),
                });
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::SendChat(req)) => {
                if !perms.is_some_and(|p| p.send_chat) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare send_chat permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_send_chat else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "send_chat callback unavailable",
                    );
                };
                if let Err(e) = cb(ctx, &uuid, req) {
                    return host_err_resp(pb::ErrorCode::Internal, e);
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::Moderate(req)) => {
                if !perms.is_some_and(|p| p.moderate) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare moderate permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_moderate else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "moderate callback unavailable",
                    );
                };
                if let Err(e) = cb(ctx, &uuid, req) {
                    return host_err_resp(pb::ErrorCode::Internal, e);
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::GetVar(req)) => {
                if !perms.is_some_and(|p| p.kv_storage) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare kv_storage permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_get_var else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "get_var callback unavailable",
                    );
                };
                match cb(ctx, &uuid, req) {
                    Ok((value, found)) => ok_resp(Some(pb::host_call_response::Result::GetVar(
                        pb::GetVarResponse { found, value },
                    ))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::SetVar(req)) => {
                if !perms.is_some_and(|p| p.kv_storage) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare kv_storage permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_set_var else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "set_var callback unavailable",
                    );
                };
                if let Err(e) = cb(ctx, &uuid, req) {
                    return host_err_resp(pb::ErrorCode::Internal, e);
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::EmitTrigger(req)) => {
                if !perms.is_some_and(|p| p.run_actions || p.read_events) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare run_actions or read_events permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_emit_trigger else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "emit_trigger callback unavailable",
                    );
                };
                if let Err(e) = cb(ctx, &uuid, req) {
                    return host_err_resp(pb::ErrorCode::Internal, e);
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::RunBotAction(req)) => {
                if !perms.is_some_and(|p| p.run_actions) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare run_actions permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_run_bot_action else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "run_bot_action callback unavailable",
                    );
                };
                if let Err(e) = cb(ctx, &uuid, req) {
                    return host_err_resp(pb::ErrorCode::Internal, e);
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::UpdateActionVisual(av)) => {
                let id = av.action_id.trim();
                if id.is_empty() {
                    return host_err_resp(
                        pb::ErrorCode::InvalidArgument,
                        "missing action_id in update_action_visual",
                    );
                }
                ent.inner
                    .write()
                    .action_visuals
                    .insert(id.to_string(), av.clone());
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::ObsRequest(req)) => {
                if !perms.is_some_and(|p| p.run_actions) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare run_actions permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_obs else {
                    return host_err_resp(pb::ErrorCode::HostNotReady, "obs callback unavailable");
                };
                match cb(ctx, &uuid, req) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::ObsResponse(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::PlaySound(req)) => {
                if !perms.is_some_and(|p| p.speak_tts) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare speak_tts permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_play_sound else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "play_sound callback unavailable",
                    );
                };
                match cb(ctx, &uuid, req) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::PlaySound(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::GroupRequest(req)) => {
                if !perms.is_some_and(|p| p.kv_storage) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare kv_storage permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_group else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "group callback unavailable",
                    );
                };
                match cb(ctx, &uuid, req) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::GroupResponse(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::ListVars(req)) => {
                if !perms.is_some_and(|p| p.kv_storage) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare kv_storage permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_list_vars else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "list_vars callback unavailable",
                    );
                };
                match cb(ctx, &uuid, req) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::ListVars(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::PlatformAction(req)) => {
                if !perms.is_some_and(|p| p.run_actions) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare run_actions permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_platform_action else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "platform_action callback unavailable",
                    );
                };
                match cb(ctx, &uuid, req) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::PlatformAction(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::BotControl(req)) => {
                if !perms.is_some_and(|p| p.run_actions) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare run_actions permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_bot_control else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "bot_control callback unavailable",
                    );
                };
                match cb(ctx, &uuid, req) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::BotControl(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::WsConnect(req)) => {
                if !caps.iter().any(|c| c == "ws.v1") {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(pb::ApiError {
                            code: pb::ErrorCode::PermissionDenied as i32,
                            message: "plugin does not declare ws.v1 required capability".into(),
                            missing_capability: "ws.v1".into(),
                            ..Default::default()
                        }),
                        result: None,
                    };
                }
                let allowed = perms.map(|p| p.allowed_hosts.clone()).unwrap_or_default();
                let enforce = rt == pb::RuntimeKind::Wasm || !allowed.is_empty();
                if let Some(ae) = ent.ws.connect(&allowed, enforce, Some(req)) {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(ae),
                        result: None,
                    };
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::WsSend(req)) => {
                if !caps.iter().any(|c| c == "ws.v1") {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(pb::ApiError {
                            code: pb::ErrorCode::PermissionDenied as i32,
                            message: "plugin does not declare ws.v1 required capability".into(),
                            missing_capability: "ws.v1".into(),
                            ..Default::default()
                        }),
                        result: None,
                    };
                }
                if let Some(ae) = ent.ws.send(Some(req)) {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(ae),
                        result: None,
                    };
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::WsClose(req)) => {
                if !caps.iter().any(|c| c == "ws.v1") {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(pb::ApiError {
                            code: pb::ErrorCode::PermissionDenied as i32,
                            message: "plugin does not declare ws.v1 required capability".into(),
                            missing_capability: "ws.v1".into(),
                            ..Default::default()
                        }),
                        result: None,
                    };
                }
                if let Some(ae) = ent.ws.close_conn(Some(req)) {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(ae),
                        result: None,
                    };
                }
                ok_resp(None)
            }
            Some(pb::plugin_envelope::Payload::QueryEventLogs(req)) => {
                if !perms.is_some_and(|p| p.read_events) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare read_events permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_query_event_logs else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "query_event_logs callback unavailable",
                    );
                };
                let mut clamped = req.clone();
                if clamped.limit == 0 {
                    clamped.limit = 1000;
                } else if clamped.limit > 10_000 {
                    clamped.limit = 10_000;
                }
                match cb(ctx, &uuid, &clamped) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::QueryEventLogs(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::ListSessions(req)) => {
                if !perms.is_some_and(|p| p.read_events) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare read_events permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_list_sessions else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "list_sessions callback unavailable",
                    );
                };
                let mut clamped = *req;
                if clamped.limit == 0 {
                    clamped.limit = 50;
                } else if clamped.limit > 500 {
                    clamped.limit = 500;
                }
                match cb(ctx, &uuid, &clamped) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::ListSessions(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::SaveExportFile(req)) => {
                if !caps.iter().any(|c| c == "exports.v1") {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(pb::ApiError {
                            code: pb::ErrorCode::PermissionDenied as i32,
                            message: "plugin does not declare exports.v1 required capability"
                                .into(),
                            missing_capability: "exports.v1".into(),
                            ..Default::default()
                        }),
                        result: None,
                    };
                }
                if req.data.is_empty() || req.data.len() > MAX_EXPORT_BYTES {
                    return host_err_resp(
                        pb::ErrorCode::InvalidArgument,
                        "export file data must be 1 byte to 16 MiB",
                    );
                }
                let full_path = match self.resolve_export_write_path(
                    ent,
                    &uuid,
                    manifest.as_ref(),
                    &self.opts.base_dir,
                    &req.filename,
                    &req.target_setting_key,
                    file_overrides,
                ) {
                    Ok(p) => p,
                    Err(ae) => {
                        return pb::HostCallResponse {
                            ok: false,
                            error: Some(ae),
                            result: None,
                        };
                    }
                };
                if let Err(e) = write_file_atomic(&full_path, &req.data) {
                    return host_err_resp(pb::ErrorCode::Internal, e);
                }
                ok_resp(Some(pb::host_call_response::Result::SaveExportFile(
                    pb::SaveExportFileResponse {
                        saved_path: full_path.to_string_lossy().to_string(),
                    },
                )))
            }
            Some(pb::plugin_envelope::Payload::GetOverlayTheme(_)) => {
                let allowed = caps.iter().any(|c| {
                    matches!(
                        c.as_str(),
                        "core.v1" | "exports.v1" | "overlay.routes.v1" | "overlay.widgets.v1"
                    )
                });
                if !allowed {
                    return pb::HostCallResponse {
                        ok: false,
                        error: Some(pb::ApiError {
                            code: pb::ErrorCode::PermissionDenied as i32,
                            message:
                                "plugin does not declare a capability permitting overlay theme access"
                                    .into(),
                            missing_capability: "core.v1".into(),
                            ..Default::default()
                        }),
                        result: None,
                    };
                }
                let Some(cb) = &self.opts.callbacks.on_get_overlay_theme else {
                    return ok_resp(Some(pb::host_call_response::Result::OverlayTheme(
                        pb::GetOverlayThemeResponse {
                            css_vars: HashMap::new(),
                        },
                    )));
                };
                match cb(ctx, &uuid) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::OverlayTheme(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::GetChatFilterConfig(_)) => {
                if !perms.is_some_and(|p| p.read_events) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare read_events permission",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_get_chat_filter_config else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "get_chat_filter_config callback unavailable",
                    );
                };
                match cb(ctx, &uuid) {
                    Ok(resp) => {
                        ok_resp(Some(pb::host_call_response::Result::ChatFilterConfig(resp)))
                    }
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            Some(pb::plugin_envelope::Payload::LlmChat(req)) => {
                if !perms.is_some_and(|p| p.use_llm) {
                    return host_err_resp(
                        pb::ErrorCode::PermissionDenied,
                        "plugin does not declare use_llm permission",
                    );
                }
                if req.messages.is_empty() {
                    return host_err_resp(
                        pb::ErrorCode::InvalidArgument,
                        "llm_chat requires at least one message",
                    );
                }
                let Some(cb) = &self.opts.callbacks.on_llm_chat else {
                    return host_err_resp(
                        pb::ErrorCode::HostNotReady,
                        "llm_chat callback unavailable",
                    );
                };
                match cb(ctx, &uuid, req) {
                    Ok(resp) => ok_resp(Some(pb::host_call_response::Result::LlmChat(resp))),
                    Err(e) => host_err_resp(pb::ErrorCode::Internal, e),
                }
            }
            _ => host_err_resp(
                pb::ErrorCode::UnsupportedCapability,
                format!("unsupported host call in API v{}", host_version_string()),
            ),
        }
    }

    fn is_admitted_entry(&self, ent: &Arc<PluginEntry>) -> bool {
        let uuid = ent.uuid();
        if uuid.trim().is_empty() {
            return false;
        }
        self.entries
            .read()
            .get(&uuid)
            .is_some_and(|cur| Arc::ptr_eq(cur, ent))
    }

    #[allow(clippy::too_many_arguments)]
    fn resolve_export_write_path(
        &self,
        ent: &Arc<PluginEntry>,
        uuid: &str,
        manifest: Option<&pb::Manifest>,
        base_dir_raw: &str,
        raw_filename: &str,
        target_setting_key: &str,
        file_overrides: Option<&HashMap<String, String>>,
    ) -> Result<PathBuf, pb::ApiError> {
        let slash_name = raw_filename.replace('\\', "/");
        let base_name = slash_name.rsplit('/').next().unwrap_or(&slash_name);
        let safe_name = sanitize_export_segment(base_name, "export.bin");

        let default_export_path = || -> Result<PathBuf, pb::ApiError> {
            let base_dir = base_dir_raw.trim();
            if base_dir.is_empty() {
                return Err(pb::ApiError {
                    code: pb::ErrorCode::HostNotReady as i32,
                    message: "plugin exports directory unavailable".into(),
                    ..Default::default()
                });
            }
            let safe_uuid = sanitize_export_segment(uuid, "plugin");
            let export_dir = PathBuf::from(base_dir).join("exports").join(safe_uuid);
            fs::create_dir_all(&export_dir).map_err(|e| pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: e.to_string(),
                ..Default::default()
            })?;
            Ok(export_dir.join(&safe_name))
        };

        let key = target_setting_key.trim();
        if key.is_empty() {
            return default_export_path();
        }

        if !self.is_admitted_entry(ent) {
            return Err(pb::ApiError {
                code: pb::ErrorCode::PermissionDenied as i32,
                message: "plugin instance is not admitted for custom export destinations".into(),
                ..Default::default()
            });
        }

        let schema = manifest
            .map(|m| m.global_settings_schema.as_slice())
            .unwrap_or(&[]);
        if !schema_file_keys(schema).contains(key) {
            return Err(pb::ApiError {
                code: pb::ErrorCode::PermissionDenied as i32,
                message: format!(
                    "setting key {key:?} is not a declared SETTING_FIELD_TYPE_FILE field"
                ),
                ..Default::default()
            });
        }

        let configured_path = if let Some(ov_val) = file_overrides.and_then(|ov| ov.get(key)) {
            ov_val.trim().to_string()
        } else {
            self.current_config()
                .and_then(|c| {
                    c.plugins
                        .approved_export_paths
                        .get(uuid)
                        .and_then(|ap| ap.get(key))
                        .map(|s| s.trim().to_string())
                })
                .unwrap_or_default()
        };

        if configured_path.is_empty() {
            return default_export_path();
        }

        let safe_ext = Path::new(&safe_name)
            .extension()
            .and_then(|s| s.to_str())
            .map(|s| format!(".{}", s.to_ascii_lowercase()))
            .unwrap_or_default();
        if !ALLOWED_CUSTOM_EXPORT_EXTS.contains(&safe_ext.as_str()) {
            return Err(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: format!(
                    "export filename extension {safe_ext:?} is not permitted for custom paths"
                ),
                ..Default::default()
            });
        }
        if configured_path.contains('\0') {
            return Err(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "configured export path contains invalid NUL byte".into(),
                ..Default::default()
            });
        }
        let slash_norm = configured_path.replace('\\', "/");
        if slash_norm.starts_with("//./") || slash_norm.starts_with("//?/") {
            return Err(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "device namespace paths are not permitted for export".into(),
                ..Default::default()
            });
        }
        if slash_norm.split('/').any(|seg| seg == "..") {
            return Err(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "configured export path cannot contain parent traversal segments".into(),
                ..Default::default()
            });
        }

        let cleaned = PathBuf::from(&configured_path);
        if !cleaned.is_absolute() {
            return Err(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: format!(
                    "configured export path {configured_path:?} must be an absolute path"
                ),
                ..Default::default()
            });
        }

        if let Ok(meta) = fs::symlink_metadata(&cleaned) {
            if meta.file_type().is_symlink() {
                return Err(pb::ApiError {
                    code: pb::ErrorCode::PermissionDenied as i32,
                    message: "refusing to export through symlink path".into(),
                    ..Default::default()
                });
            }
        }

        let ends_with_sep = configured_path.ends_with('/') || configured_path.ends_with('\\');
        let stat_meta = fs::metadata(&cleaned).ok();
        let is_dir_target = ends_with_sep
            || stat_meta.as_ref().is_some_and(|m| m.is_dir())
            || (stat_meta.is_none() && cleaned.extension().is_none());

        let full_path = if is_dir_target {
            fs::create_dir_all(&cleaned).map_err(|e| pb::ApiError {
                code: pb::ErrorCode::Internal as i32,
                message: e.to_string(),
                ..Default::default()
            })?;
            cleaned.join(&safe_name)
        } else {
            let cfg_ext = cleaned
                .extension()
                .and_then(|s| s.to_str())
                .map(|s| format!(".{}", s.to_ascii_lowercase()))
                .unwrap_or_default();
            if !ALLOWED_CUSTOM_EXPORT_EXTS.contains(&cfg_ext.as_str()) {
                return Err(pb::ApiError {
                    code: pb::ErrorCode::InvalidArgument as i32,
                    message: format!(
                        "configured export file extension {cfg_ext:?} is not permitted"
                    ),
                    ..Default::default()
                });
            }
            let target = if cfg_ext.eq_ignore_ascii_case(&safe_ext) {
                cleaned
            } else {
                let stem = cleaned
                    .file_stem()
                    .and_then(|s| s.to_str())
                    .unwrap_or("export");
                let parent = cleaned.parent().unwrap_or_else(|| Path::new("/"));
                parent.join(format!("{stem}{safe_ext}"))
            };
            if let Some(parent) = target.parent() {
                fs::create_dir_all(parent).map_err(|e| pb::ApiError {
                    code: pb::ErrorCode::Internal as i32,
                    message: e.to_string(),
                    ..Default::default()
                })?;
            }
            target
        };

        if let Ok(meta) = fs::symlink_metadata(&full_path) {
            if meta.file_type().is_symlink() {
                return Err(pb::ApiError {
                    code: pb::ErrorCode::PermissionDenied as i32,
                    message: "refusing to overwrite symlink export target".into(),
                    ..Default::default()
                });
            }
        }
        Ok(full_path)
    }

    pub(crate) fn current_config(&self) -> Option<Config> {
        self.opts.callbacks.get_config.as_ref().map(|cb| cb())
    }

    /// Reloads and restarts a single plugin without disrupting sibling running plugins.
    pub fn restart_plugin(&self, plugin_uuid: &str) -> Result<(), PluginError> {
        self.reload_plugin(plugin_uuid)
    }

    /// Returns the configured `allowed_hosts` list and whether host allowlist enforcement applies.
    pub fn allowed_hosts_for_plugin(&self, plugin_uuid: &str) -> (Vec<String>, bool) {
        let Some(ent) = self.entries.read().get(plugin_uuid.trim()).cloned() else {
            return (Vec::new(), false);
        };
        let g = ent.inner.read();
        let allowed = g
            .manifest
            .as_ref()
            .and_then(|m| m.permissions.as_ref())
            .map(|p| p.allowed_hosts.clone())
            .unwrap_or_default();
        let enforce = g.runtime == pb::RuntimeKind::Wasm || !allowed.is_empty();
        (allowed, enforce)
    }

    fn running_backend(
        &self,
        plugin_uuid: &str,
    ) -> Result<(Arc<PluginEntry>, PluginBackend, Option<pb::Manifest>), PluginError> {
        let uuid = plugin_uuid.trim();
        let ent = self
            .entries
            .read()
            .get(uuid)
            .cloned()
            .ok_or_else(|| PluginError::Message(format!("unknown plugin {uuid:?}")))?;
        let (be, st, man, name) = {
            let g = ent.inner.read();
            (
                g.backend.clone(),
                g.state,
                g.manifest.clone(),
                g.name.clone(),
            )
        };
        let Some(be) = be.filter(|_| st == RunState::Running) else {
            return Err(PluginError::Message(format!(
                "plugin {name:?} is not running (state={st})"
            )));
        };
        Ok((ent, be, man))
    }

    /// Requests an initial or resync `UiSnapshot` for `view_id` from a running plugin.
    pub fn render_view(
        &self,
        ctx: &CancelToken,
        plugin_uuid: &str,
        view_id: &str,
    ) -> Result<pb::UiSnapshot, PluginError> {
        let (_, be, man) = self.running_backend(plugin_uuid)?;
        if !man
            .as_ref()
            .and_then(|m| m.permissions.as_ref())
            .is_some_and(|p| p.ui_views)
        {
            return Err(PluginError::Api(ApiError::new(
                pb::ErrorCode::PermissionDenied,
                "plugin does not declare ui_views permission",
            )));
        }
        let resp = be
            .dispatch(
                ctx,
                pb::HostEnvelope {
                    request_id: 0,
                    payload: Some(pb::host_envelope::Payload::RenderView(
                        pb::RenderViewRequest {
                            view_id: view_id.to_string(),
                        },
                    )),
                },
            )
            .map_err(PluginError::Message)?;
        match resp.payload {
            Some(pb::plugin_envelope::Payload::UiSnapshot(snap)) => Ok(snap),
            Some(pb::plugin_envelope::Payload::Ack(ack)) => {
                if !ack.ok {
                    if let Some(ae) = tc_pluginsdk::from_proto(ack.error.as_ref()) {
                        return Err(PluginError::Api(ae));
                    }
                    return Err(PluginError::Message("plugin rejected RenderView".into()));
                }
                Err(PluginError::Message(
                    "plugin returned empty snapshot for RenderView".into(),
                ))
            }
            _ => Err(PluginError::Message(
                "plugin returned unexpected response for RenderView".into(),
            )),
        }
    }

    /// Forwards a user interaction event from TownCrier's UI reconciler to a running plugin.
    pub fn send_ui_event(
        &self,
        ctx: &CancelToken,
        plugin_uuid: &str,
        ev: pb::UiEvent,
    ) -> Result<(Option<pb::UiSnapshot>, Option<pb::UiPatchBatch>), PluginError> {
        let (_, be, man) = self.running_backend(plugin_uuid)?;
        if !man
            .as_ref()
            .and_then(|m| m.permissions.as_ref())
            .is_some_and(|p| p.ui_views)
        {
            return Err(PluginError::Api(ApiError::new(
                pb::ErrorCode::PermissionDenied,
                "plugin does not declare ui_views permission",
            )));
        }
        let resp = be
            .dispatch(
                ctx,
                pb::HostEnvelope {
                    request_id: 0,
                    payload: Some(pb::host_envelope::Payload::OnUiEvent(ev)),
                },
            )
            .map_err(PluginError::Message)?;
        match resp.payload {
            Some(pb::plugin_envelope::Payload::UiSnapshot(s)) => Ok((Some(s), None)),
            Some(pb::plugin_envelope::Payload::UiPatch(p)) => Ok((None, Some(p))),
            Some(pb::plugin_envelope::Payload::Ack(ack)) => {
                if !ack.ok {
                    if let Some(ae) = tc_pluginsdk::from_proto(ack.error.as_ref()) {
                        return Err(PluginError::Api(ae));
                    }
                    return Err(PluginError::Message("plugin rejected UIEvent".into()));
                }
                Ok((None, None))
            }
            _ => Ok((None, None)),
        }
    }

    /// Requests a plugin-served OBS browser overlay asset.
    pub fn get_overlay_asset(
        &self,
        ctx: &CancelToken,
        plugin_uuid: &str,
        asset_path: &str,
    ) -> Result<(String, Vec<u8>, bool), PluginError> {
        let (_, be, man) = self.running_backend(plugin_uuid)?;
        let has_cap = man.as_ref().is_some_and(|m| {
            m.required_capabilities
                .iter()
                .any(|c| c == "overlay.routes.v1" || c == "overlay.widgets.v1")
                || !m.overlay_widgets.is_empty()
                || m.permissions.as_ref().is_some_and(|p| p.overlay_broadcast)
        });
        if !has_cap {
            return Err(PluginError::Api(ApiError::new(
                pb::ErrorCode::PermissionDenied,
                "plugin does not declare overlay_broadcast, overlay.routes.v1, or overlay.widgets.v1",
            )));
        }
        let resp = be
            .dispatch(
                ctx,
                pb::HostEnvelope {
                    request_id: 0,
                    payload: Some(pb::host_envelope::Payload::GetOverlayAsset(
                        pb::GetOverlayAssetRequest {
                            path: asset_path.to_string(),
                        },
                    )),
                },
            )
            .map_err(PluginError::Message)?;
        match resp.payload {
            Some(pb::plugin_envelope::Payload::GetOverlayAssetResponse(ar)) => {
                if let Some(ae) = tc_pluginsdk::from_proto(ar.error.as_ref()) {
                    return Err(PluginError::Api(ae));
                }
                Ok((ar.content_type, ar.body, ar.found))
            }
            Some(pb::plugin_envelope::Payload::Ack(ack)) => {
                if !ack.ok {
                    if let Some(ae) = tc_pluginsdk::from_proto(ack.error.as_ref()) {
                        return Err(PluginError::Api(ae));
                    }
                }
                Err(PluginError::Message(
                    "plugin returned unexpected ack for GetOverlayAsset".into(),
                ))
            }
            _ => Err(PluginError::Message(
                "plugin returned empty GetOverlayAsset response".into(),
            )),
        }
    }

    /// Reports whether any currently running plugin declares OBS overlay widgets.
    pub fn has_running_overlay_widgets(&self) -> bool {
        self.entries.read().values().any(|ent| {
            let g = ent.inner.read();
            g.state == RunState::Running
                && g.manifest
                    .as_ref()
                    .is_some_and(|m| !m.overlay_widgets.is_empty())
        })
    }

    /// Reports whether any running plugin explicitly subscribes to `"mic_activity"`.
    pub fn has_running_mic_activity_subscribers(&self) -> bool {
        self.entries.read().values().any(|ent| {
            let g = ent.inner.read();
            g.state == RunState::Running
                && g.manifest.as_ref().is_some_and(|m| {
                    m.permissions.as_ref().is_some_and(|p| p.read_events)
                        && m.subscribed_events
                            .iter()
                            .any(|sub| sub.trim().eq_ignore_ascii_case("mic_activity"))
                })
        })
    }

    /// Notifies a running plugin that a declared overlay widget's Designer style changed.
    pub fn notify_overlay_style_changed(
        &self,
        ctx: &CancelToken,
        plugin_uuid: &str,
        widget_id: &str,
        values: &BTreeMap<String, serde_json::Value>,
        custom_css: &str,
        use_host_theme: bool,
    ) -> Result<(), PluginError> {
        let (_, be, man) = self.running_backend(plugin_uuid)?;
        let schema = man
            .as_ref()
            .and_then(|m| m.overlay_widgets.iter().find(|w| w.id == widget_id))
            .map(|w| w.style_schema.as_slice())
            .unwrap_or(&[]);
        let resp = be
            .dispatch(
                ctx,
                pb::HostEnvelope {
                    request_id: 0,
                    payload: Some(pb::host_envelope::Payload::OnOverlayStyleChanged(
                        pb::OnOverlayStyleChangedRequest {
                            widget_id: widget_id.to_string(),
                            values: Some(crate::settings::map_to_settings_proto(values, schema)),
                            custom_css: custom_css.to_string(),
                            use_host_theme,
                        },
                    )),
                },
            )
            .map_err(PluginError::Message)?;
        if let Some(pb::plugin_envelope::Payload::Ack(ack)) = resp.payload {
            if !ack.ok {
                if let Some(ae) = tc_pluginsdk::from_proto(ack.error.as_ref()) {
                    return Err(PluginError::Api(ae));
                }
                return Err(PluginError::Message(
                    "plugin rejected overlay style change".into(),
                ));
            }
        }
        Ok(())
    }

    /// Registers a listener invoked whenever a plugin pushes a UI snapshot or patch batch.
    pub fn subscribe_ui_update(&self, listener: UiUpdateListener) -> u64 {
        let id = self.ui_sub_seq.fetch_add(1, Ordering::SeqCst) + 1;
        self.ui_listeners.lock().insert(id, listener);
        id
    }

    pub fn unsubscribe_ui_update(&self, id: u64) {
        self.ui_listeners.lock().remove(&id);
    }

    pub(crate) fn notify_ui_update(&self, upd: PluginUiUpdate) {
        let fns: Vec<UiUpdateListener> = self.ui_listeners.lock().values().cloned().collect();
        for f in fns {
            f(upd.clone());
        }
    }

    /// Registers a listener invoked whenever plugin state or settings change.
    pub fn subscribe_status_change(&self, listener: StatusListener) -> u64 {
        let id = self.sub_seq.fetch_add(1, Ordering::SeqCst) + 1;
        self.listeners.lock().insert(id, listener);
        id
    }

    pub fn unsubscribe_status_change(&self, id: u64) {
        self.listeners.lock().remove(&id);
    }

    pub(crate) fn notify_status_change(&self) {
        if let Some(cb) = &self.opts.callbacks.on_status_change {
            cb();
        }
        let fns: Vec<StatusListener> = self.listeners.lock().values().cloned().collect();
        for f in fns {
            f();
        }
    }
}

fn event_subscribed(subs: &[String], kind: &str) -> bool {
    if subs.is_empty() {
        return true;
    }
    subs.iter()
        .any(|s| s == "*" || s.trim().eq_ignore_ascii_case(kind))
}

fn subscribes_before_tts(man: Option<&pb::Manifest>) -> bool {
    let Some(man) = man else {
        return false;
    };
    man.subscribed_events
        .iter()
        .any(|s| s.trim().eq_ignore_ascii_case("before_tts") || s == "*")
        || man
            .required_capabilities
            .iter()
            .any(|c| c == "bot.before_tts.v1")
}

fn ok_resp(result: Option<pb::host_call_response::Result>) -> pb::HostCallResponse {
    pb::HostCallResponse {
        ok: true,
        error: None,
        result,
    }
}

fn host_err_resp(code: pb::ErrorCode, msg: impl Into<String>) -> pb::HostCallResponse {
    pb::HostCallResponse {
        ok: false,
        error: Some(pb::ApiError {
            code: code as i32,
            message: msg.into(),
            ..Default::default()
        }),
        result: None,
    }
}

fn sanitize_export_segment(s: &str, fallback: &str) -> String {
    let cleaned: String = s
        .trim()
        .chars()
        .map(|ch| {
            if ch.is_ascii_alphanumeric() || ch == '.' || ch == '-' || ch == '_' {
                ch
            } else {
                '_'
            }
        })
        .collect();
    if cleaned.is_empty() || cleaned == "." || cleaned == ".." {
        fallback.to_string()
    } else {
        cleaned
    }
}

fn write_file_atomic(full_path: &Path, data: &[u8]) -> Result<(), String> {
    let dir = full_path.parent().unwrap_or_else(|| Path::new("."));
    let mut tmp = tempfile::Builder::new()
        .prefix(".tc-export-")
        .suffix(".tmp")
        .tempfile_in(dir)
        .map_err(|e| e.to_string())?;
    tmp.write_all(data).map_err(|e| e.to_string())?;
    tmp.flush().map_err(|e| e.to_string())?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(tmp.path(), fs::Permissions::from_mode(0o600));
    }
    tmp.persist(full_path).map_err(|e| e.error.to_string())?;
    Ok(())
}

fn is_plugin_disabled(cfg: Option<&Config>, uuid: &str) -> bool {
    cfg.is_some_and(|c| !uuid.is_empty() && c.plugins.disabled_plugins.iter().any(|id| id == uuid))
}

fn is_native_trusted(cfg: Option<&Config>, uuid: &str, sha_hex: &str) -> bool {
    if uuid.is_empty() || sha_hex.is_empty() {
        return false;
    }
    cfg.and_then(|c| c.plugins.trusted_native.get(uuid))
        .is_some_and(|t| t.sha256.trim().eq_ignore_ascii_case(sha_hex))
}

/// Discovers `.wasm` and `plugin.json` / `.link.json` native plugins under `base_dir` and `extra_paths`.
pub fn discover_plugins(base_dir: &str, extra_paths: &[String]) -> (Vec<String>, Vec<String>) {
    let mut seen_wasm = HashSet::new();
    let mut seen_native = HashSet::new();
    let mut wasm_paths = Vec::new();
    let mut native_paths = Vec::new();

    let mut add_wasm = |p: PathBuf| {
        let abs = p.canonicalize().unwrap_or(p);
        let s = abs.to_string_lossy().to_string();
        if seen_wasm.insert(s.clone()) {
            wasm_paths.push(s);
        }
    };
    let mut add_native = |p: PathBuf| {
        let abs = p.canonicalize().unwrap_or(p);
        let s = abs.to_string_lossy().to_string();
        if seen_native.insert(s.clone()) {
            native_paths.push(s);
        }
    };

    let scan_wasm_dir = |dir: &Path, add: &mut dyn FnMut(PathBuf)| {
        let Ok(entries) = fs::read_dir(dir) else {
            return;
        };
        for ent in entries.flatten() {
            let full = ent.path();
            if full.is_dir() {
                let Ok(sub) = fs::read_dir(&full) else {
                    continue;
                };
                for se in sub.flatten() {
                    let sp = se.path();
                    if !sp.is_dir()
                        && sp
                            .extension()
                            .and_then(|e| e.to_str())
                            .is_some_and(|e| e.eq_ignore_ascii_case("wasm"))
                    {
                        add(sp);
                    }
                }
            } else if full
                .extension()
                .and_then(|e| e.to_str())
                .is_some_and(|e| e.eq_ignore_ascii_case("wasm"))
            {
                add(full);
            }
        }
    };

    let scan_native_dir = |dir: &Path, add: &mut dyn FnMut(PathBuf)| {
        let Ok(entries) = fs::read_dir(dir) else {
            return;
        };
        for ent in entries.flatten() {
            let full = ent.path();
            if full.is_dir() {
                let cand = full.join("plugin.json");
                if cand.is_file() {
                    add(cand);
                }
            } else {
                let low = full
                    .file_name()
                    .and_then(|n| n.to_str())
                    .unwrap_or("")
                    .to_ascii_lowercase();
                if low == "plugin.json" {
                    add(full);
                } else if low.ends_with(".link.json") {
                    resolve_native_link(&full, add);
                }
            }
        }
    };

    if !base_dir.trim().is_empty() {
        let base = Path::new(base_dir);
        scan_wasm_dir(&base.join("wasm"), &mut add_wasm);
        scan_native_dir(&base.join("native"), &mut add_native);
    }

    for raw in extra_paths {
        let p_str = raw.trim();
        if p_str.is_empty() {
            continue;
        }
        let p = Path::new(p_str);
        if !p.exists() {
            continue;
        }
        if !p.is_dir() {
            let low = p
                .file_name()
                .and_then(|n| n.to_str())
                .unwrap_or("")
                .to_ascii_lowercase();
            if low.ends_with(".wasm") {
                add_wasm(p.to_path_buf());
            } else if low == "plugin.json" {
                add_native(p.to_path_buf());
            } else if low.ends_with(".link.json") {
                resolve_native_link(p, &mut add_native);
            }
            continue;
        }
        scan_wasm_dir(p, &mut add_wasm);
        scan_native_dir(p, &mut add_native);
    }

    wasm_paths.sort();
    native_paths.sort();
    (wasm_paths, native_paths)
}

#[derive(Deserialize)]
struct NativeLinkDescriptor {
    plugin_dir: String,
}

fn resolve_native_link(link_path: &Path, add: &mut dyn FnMut(PathBuf)) {
    let Ok(f) = File::open(link_path) else {
        return;
    };
    let mut raw = Vec::new();
    if f.take(64 * 1024).read_to_end(&mut raw).is_err() {
        return;
    }
    let body = raw.strip_prefix(&[0xEF, 0xBB, 0xBF]).unwrap_or(&raw);
    let Ok(desc) = serde_json::from_slice::<NativeLinkDescriptor>(body) else {
        return;
    };
    let dir_str = desc.plugin_dir.trim();
    if dir_str.is_empty() {
        return;
    }
    let dir = Path::new(dir_str);
    if !dir.is_absolute() {
        return;
    }
    let cand = dir.join("plugin.json");
    if cand.is_file() {
        add(cand);
    }
}

fn chat_event_to_proto(ev: &Event) -> pb::StreamEvent {
    let emote_spans = ev
        .emote_spans
        .iter()
        .map(|sp| pb::EmoteSpan {
            start: sp.start as i32,
            end: sp.end as i32,
            id: sp.id.clone(),
            name: sp.name.clone(),
            url: sp.url.clone(),
        })
        .collect();
    pb::StreamEvent {
        id: ev.id.clone(),
        platform: ev.platform.clone(),
        channel: ev.channel.clone(),
        stream_id: ev.stream_id.clone(),
        stream_title: ev.stream_title.clone(),
        stream_orientation: ev.stream_orientation.clone(),
        kind: ev.kind.as_str().to_string(),
        timestamp_unix_ms: ev.timestamp.timestamp_millis(),
        user_id: ev.user_id.clone(),
        user_name: ev.user_name.clone(),
        display_name: ev.display_name.clone(),
        roles: ev.roles.clone(),
        fan_club_level: ev.fan_club_level,
        is_bot_signal: ev.is_bot_signal,
        is_reply: ev.is_reply,
        reply_to_user: ev.reply_to_user.clone(),
        mentions: ev.mentions.clone(),
        text: ev.text.clone(),
        emote_spans,
        translated_text: ev.translated_text.clone(),
        source_lang: ev.source_lang.clone(),
        amount: ev.amount,
        unit_amount: ev.unit_amount,
        currency: ev.currency.clone(),
        item_name: ev.item_name.clone(),
        sub_tier: ev.sub_tier.clone(),
        recipient: ev.recipient.clone(),
        months: ev.months,
        count: ev.count,
        reward_id: ev.reward_id.clone(),
        reward_title: ev.reward_title.clone(),
        stream_session_id: 0,
        stream_is_live: false,
    }
}
