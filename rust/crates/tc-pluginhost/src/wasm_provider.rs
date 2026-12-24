//! Sandboxed WebAssembly plugin backend using `wasmtime` + `wasmtime-wasi` (WASI preview1).
//!
//! Ported from Go `internal/pluginhost/wasm_provider.go` with exact ABI compatibility for
//! Go `wasip1/wasm` plugins built with `pkg/pluginsdk` (`GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared`).

use std::collections::HashMap;
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{mpsc, Arc};
use std::thread;
use std::time::{Duration, Instant};

use parking_lot::{Condvar, Mutex, RwLock};
use prost::Message;
use tc_pluginsdk::unpack_abi_version;
use tc_proto::plugin::v1 as pb;
use wasmtime::{
    Caller, Config as WasmConfig, Engine, Linker, Memory, Module, Store, StoreLimits,
    StoreLimitsBuilder, TypedFunc,
};
use wasmtime_wasi::preview1::{self, WasiP1Ctx};
use wasmtime_wasi::WasiCtxBuilder;

use crate::manager::{Manager, PluginEntry};
use crate::types::{CancelKind, CancelToken};
use crate::version::{check_capabilities, check_version, validate_manifest};

pub(crate) const WASM_HOST_MODULE_NAME: &str = "towncrier";
pub(crate) const DEFAULT_WASM_MEMORY_MB: u32 = 32;
pub(crate) const MAX_WASM_MEMORY_MB: u32 = 256;
pub(crate) const DEFAULT_WASM_TIMEOUT: Duration = Duration::from_secs(5);
pub(crate) const CONFIG_ACTION_TIMEOUT: Duration = Duration::from_secs(20);
pub(crate) const WASM_ACTION_TIMEOUT: Duration = Duration::from_secs(60);
pub(crate) const WASM_LLM_ACTION_TIMEOUT: Duration = Duration::from_secs(180);
pub(crate) const WASM_SHUTDOWN_TIMEOUT: Duration = Duration::from_secs(1);
pub(crate) const MIN_TIMER_INTERVAL: Duration = Duration::from_millis(250);
pub(crate) const MAX_TIMERS_PER_PLUGIN: usize = 16;
pub(crate) const MAX_WASM_PAYLOAD_BYTES: usize = 16 * 1024 * 1024;

const EPOCH_TICK_MS: u64 = 25;

pub(crate) fn wasm_envelope_timeout(
    entry: Option<&PluginEntry>,
    env: Option<&pb::HostEnvelope>,
) -> Duration {
    let use_llm = entry.is_some_and(|e| e.uses_llm());
    let Some(env) = env else {
        return DEFAULT_WASM_TIMEOUT;
    };
    match &env.payload {
        Some(pb::host_envelope::Payload::OnConfigAction(_)) => {
            if use_llm {
                WASM_LLM_ACTION_TIMEOUT
            } else {
                CONFIG_ACTION_TIMEOUT
            }
        }
        Some(pb::host_envelope::Payload::RunAction(_)) => {
            if use_llm {
                WASM_LLM_ACTION_TIMEOUT
            } else {
                WASM_ACTION_TIMEOUT
            }
        }
        Some(pb::host_envelope::Payload::OnTimer(_)) => {
            if use_llm {
                WASM_ACTION_TIMEOUT
            } else {
                DEFAULT_WASM_TIMEOUT
            }
        }
        _ => DEFAULT_WASM_TIMEOUT,
    }
}

struct WasmStoreData {
    wasi: WasiP1Ctx,
    limits: StoreLimits,
    mgr: Arc<Manager>,
    entry: Arc<PluginEntry>,
    active_host_ctx: Option<CancelToken>,
    pending_host_req: Vec<u8>,
    pending_host_resp: Vec<u8>,
}

struct WasmRuntimeState {
    store: Store<WasmStoreData>,
    memory: Memory,
    alloc_fn: TypedFunc<u32, u32>,
    free_fn: Option<TypedFunc<u32, ()>>,
    dispatch_fn: TypedFunc<(u32, u32), u64>,
    epoch_stop: Arc<AtomicBool>,
    epoch_thread: Option<thread::JoinHandle<()>>,
    module_trapped: bool,
}

impl WasmRuntimeState {
    fn set_timeout_ticks(&mut self, timeout: Duration) {
        let ticks = (timeout.as_millis() as u64 / EPOCH_TICK_MS).max(1) + 1;
        self.store.set_epoch_deadline(ticks);
    }

    fn clear_pending_host(&mut self) {
        let data = self.store.data_mut();
        data.pending_host_req.clear();
        data.pending_host_resp.clear();
    }

    fn free_guest_ptr(&mut self, ptr: u32) {
        if ptr == 0 || self.module_trapped {
            return;
        }
        if let Some(free_fn) = self.free_fn.clone() {
            self.set_timeout_ticks(Duration::from_millis(500));
            let _ = free_fn.call(&mut self.store, ptr);
        }
    }

    fn dispatch_bytes(
        &mut self,
        host_ctx: CancelToken,
        req_bytes: &[u8],
        timeout: Duration,
    ) -> Result<pb::PluginEnvelope, (String, bool)> {
        if self.module_trapped {
            return Err(("wasm plugin module is closed".into(), false));
        }
        if let Some(reason) = host_ctx.cancel_reason() {
            return Err((cancel_msg(reason), false));
        }

        self.store.data_mut().active_host_ctx = Some(host_ctx.clone());
        let res = self.dispatch_bytes_inner(&host_ctx, req_bytes, timeout);
        self.store.data_mut().active_host_ctx = None;
        self.clear_pending_host();
        res
    }

    fn dispatch_bytes_inner(
        &mut self,
        host_ctx: &CancelToken,
        req_bytes: &[u8],
        timeout: Duration,
    ) -> Result<pb::PluginEnvelope, (String, bool)> {
        let alloc_size = req_bytes.len().max(1) as u32;
        self.set_timeout_ticks(timeout);
        let req_ptr = self
            .alloc_fn
            .call(&mut self.store, alloc_size)
            .map_err(|e| {
                let is_trap = e.downcast_ref::<wasmtime::Trap>().is_some();
                if is_trap {
                    self.module_trapped = true;
                }
                (format!("tc_alloc failed: {e}"), is_trap)
            })?;
        if req_ptr == 0 {
            return Err(("tc_alloc returned null pointer".into(), false));
        }

        if !req_bytes.is_empty() {
            if let Err(e) = self
                .memory
                .write(&mut self.store, req_ptr as usize, req_bytes)
            {
                self.free_guest_ptr(req_ptr);
                return Err((format!("failed writing request to wasm memory: {e}"), false));
            }
        }

        self.set_timeout_ticks(timeout);
        let packed = self
            .dispatch_fn
            .call(&mut self.store, (req_ptr, req_bytes.len() as u32))
            .map_err(|e| {
                self.free_guest_ptr(req_ptr);
                let is_trap = e.downcast_ref::<wasmtime::Trap>().is_some();
                let is_timeout = matches!(
                    e.downcast_ref::<wasmtime::Trap>(),
                    Some(wasmtime::Trap::Interrupt)
                );
                if is_trap {
                    self.module_trapped = true;
                }
                let msg = if is_timeout {
                    format!("tc_dispatch failed: deadline exceeded ({e})")
                } else {
                    format!("tc_dispatch failed: {e}")
                };
                (msg, is_trap)
            })?;

        self.free_guest_ptr(req_ptr);

        let resp_ptr = (packed >> 32) as u32;
        let resp_len = (packed & 0xffff_ffff) as u32;
        if resp_len as usize > MAX_WASM_PAYLOAD_BYTES {
            if resp_ptr != 0 {
                self.free_guest_ptr(resp_ptr);
            }
            return Err((
                format!("wasm response size {resp_len} exceeds limit"),
                false,
            ));
        }

        let mut resp_bytes = vec![0u8; resp_len as usize];
        if resp_len > 0 {
            if let Err(e) = self
                .memory
                .read(&self.store, resp_ptr as usize, &mut resp_bytes)
            {
                if resp_ptr != 0 {
                    self.free_guest_ptr(resp_ptr);
                }
                return Err((
                    format!("failed reading response from wasm memory: {e}"),
                    false,
                ));
            }
        }
        if resp_ptr != 0 {
            self.free_guest_ptr(resp_ptr);
        }

        let out = pb::PluginEnvelope::decode(resp_bytes.as_slice())
            .map_err(|e| (format!("unmarshal PluginEnvelope: {e}"), false))?;

        if let Some(reason) = host_ctx.cancel_reason() {
            return Err((cancel_msg(reason), false));
        }
        Ok(out)
    }

    fn shutdown(&mut self) {
        self.epoch_stop.store(true, Ordering::SeqCst);
        if let Some(t) = self.epoch_thread.take() {
            let _ = t.join();
        }
    }
}

impl Drop for WasmRuntimeState {
    fn drop(&mut self) {
        self.shutdown();
    }
}

fn cancel_msg(kind: CancelKind) -> String {
    match kind {
        CancelKind::Canceled => "canceled".into(),
        CancelKind::DeadlineExceeded => "deadline exceeded".into(),
    }
}

fn build_wasm_runtime(
    mgr: Arc<Manager>,
    entry: Arc<PluginEntry>,
    wasm_bytes: &[u8],
    memory_mb: u32,
) -> (
    Option<WasmRuntimeState>,
    Option<pb::Manifest>,
    Option<pb::ApiError>,
    Option<String>,
) {
    let clamped_mb = memory_mb.clamp(DEFAULT_WASM_MEMORY_MB, MAX_WASM_MEMORY_MB);
    let mut cfg = WasmConfig::new();
    cfg.epoch_interruption(true);
    let engine = match Engine::new(&cfg) {
        Ok(e) => e,
        Err(e) => return (None, None, None, Some(format!("init wasm engine: {e}"))),
    };

    let module = match Module::new(&engine, wasm_bytes) {
        Ok(m) => m,
        Err(e) => return (None, None, None, Some(format!("compile wasm: {e}"))),
    };

    let mut linker: Linker<WasmStoreData> = Linker::new(&engine);
    if let Err(e) = preview1::add_to_linker_sync(&mut linker, |d: &mut WasmStoreData| &mut d.wasi) {
        return (None, None, None, Some(format!("init wasi: {e}")));
    }

    let link_res = linker.func_wrap(
        WASM_HOST_MODULE_NAME,
        "tc_host_call",
        |mut caller: Caller<'_, WasmStoreData>,
         req_ptr: u32,
         req_len: u32,
         resp_ptr: u32,
         resp_cap: u32|
         -> i32 {
            let Some(memory) = caller.get_export("memory").and_then(|e| e.into_memory()) else {
                return -1;
            };
            let mut req_bytes = vec![0u8; req_len as usize];
            if req_len > 0
                && memory
                    .read(&caller, req_ptr as usize, &mut req_bytes)
                    .is_err()
            {
                return -1;
            }

            let resp_bytes = {
                let data = caller.data();
                if !data.pending_host_resp.is_empty() && data.pending_host_req == req_bytes {
                    data.pending_host_resp.clone()
                } else {
                    let mgr = Arc::clone(&data.mgr);
                    let entry = Arc::clone(&data.entry);
                    let host_ctx = data.active_host_ctx.clone().unwrap_or_default();

                    let host_resp = match pb::PluginEnvelope::decode(req_bytes.as_slice()) {
                        Err(e) => pb::HostCallResponse {
                            ok: false,
                            error: Some(pb::ApiError {
                                code: pb::ErrorCode::InvalidArgument as i32,
                                message: format!("unmarshal PluginEnvelope: {e}"),
                                ..Default::default()
                            }),
                            result: None,
                        },
                        Ok(p_env) => {
                            let is_log =
                                matches!(p_env.payload, Some(pb::plugin_envelope::Payload::Log(_)));
                            if !is_log {
                                if let Some(reason) = host_ctx.cancel_reason() {
                                    let code = match reason {
                                        CancelKind::DeadlineExceeded => pb::ErrorCode::Timeout,
                                        CancelKind::Canceled => pb::ErrorCode::Internal,
                                    };
                                    pb::HostCallResponse {
                                        ok: false,
                                        error: Some(pb::ApiError {
                                            code: code as i32,
                                            message: format!(
                                                "host call aborted: {}",
                                                cancel_msg(reason)
                                            ),
                                            ..Default::default()
                                        }),
                                        result: None,
                                    }
                                } else {
                                    mgr.handle_host_call(&host_ctx, &entry, &p_env)
                                }
                            } else {
                                mgr.handle_host_call(&host_ctx, &entry, &p_env)
                            }
                        }
                    };

                    let data_mut = caller.data_mut();
                    data_mut.pending_host_req.clear();
                    data_mut.pending_host_resp.clear();
                    host_resp.encode_to_vec()
                }
            };

            if resp_bytes.len() > resp_cap as usize {
                // Retain completed response bytes so the SDK's resize retry doesn't re-run handle_host_call.
                let data_mut = caller.data_mut();
                data_mut.pending_host_req = req_bytes;
                data_mut.pending_host_resp = resp_bytes.clone();
                return -((resp_bytes.len() as i32) + 1);
            }

            {
                let data_mut = caller.data_mut();
                data_mut.pending_host_req.clear();
                data_mut.pending_host_resp.clear();
            }
            if !resp_bytes.is_empty()
                && memory
                    .write(&mut caller, resp_ptr as usize, &resp_bytes)
                    .is_err()
            {
                return -1;
            }
            resp_bytes.len() as i32
        },
    );
    if let Err(e) = link_res {
        return (None, None, None, Some(format!("init host module: {e}")));
    }

    let wasi = WasiCtxBuilder::new().build_p1();
    let limits = StoreLimitsBuilder::new()
        .memory_size((clamped_mb as usize) * 1024 * 1024)
        .build();
    let mut store = Store::new(
        &engine,
        WasmStoreData {
            wasi,
            limits,
            mgr,
            entry,
            active_host_ctx: None,
            pending_host_req: Vec::new(),
            pending_host_resp: Vec::new(),
        },
    );
    store.limiter(|d| &mut d.limits);
    store.epoch_deadline_trap();

    let epoch_stop = Arc::new(AtomicBool::new(false));
    let epoch_engine = engine.clone();
    let epoch_stop_bg = Arc::clone(&epoch_stop);
    let epoch_thread = thread::Builder::new()
        .name("tc-wasm-epoch".into())
        .spawn(move || {
            while !epoch_stop_bg.load(Ordering::Relaxed) {
                thread::sleep(Duration::from_millis(EPOCH_TICK_MS));
                if epoch_stop_bg.load(Ordering::Relaxed) {
                    break;
                }
                epoch_engine.increment_epoch();
            }
        })
        .ok();

    let init_ticks = (DEFAULT_WASM_TIMEOUT.as_millis() as u64 / EPOCH_TICK_MS).max(1) + 1;
    store.set_epoch_deadline(init_ticks);
    let instance = match linker.instantiate(&mut store, &module) {
        Ok(i) => i,
        Err(e) => {
            epoch_stop.store(true, Ordering::SeqCst);
            if let Some(t) = epoch_thread {
                let _ = t.join();
            }
            return (None, None, None, Some(format!("instantiate wasm: {e}")));
        }
    };

    let has_initialize = instance.get_func(&mut store, "_initialize").is_some();
    let has_start = instance.get_func(&mut store, "_start").is_some();
    if !has_initialize && has_start {
        epoch_stop.store(true, Ordering::SeqCst);
        if let Some(t) = epoch_thread {
            let _ = t.join();
        }
        return (
            None,
            None,
            Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "WASM module exports WASI command _start instead of reactor _initialize"
                    .into(),
                detail: "For Go plugins, build with: GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared".into(),
                ..Default::default()
            }),
            Some("unsupported WASI command module".into()),
        );
    }

    if let Ok(init_fn) = instance.get_typed_func::<(), ()>(&mut store, "_initialize") {
        store.set_epoch_deadline(init_ticks);
        if let Err(e) = init_fn.call(&mut store, ()) {
            epoch_stop.store(true, Ordering::SeqCst);
            if let Some(t) = epoch_thread {
                let _ = t.join();
            }
            return (
                None,
                None,
                None,
                Some(format!("instantiate wasm _initialize: {e}")),
            );
        }
    }

    let Some(memory) = instance.get_memory(&mut store, "memory") else {
        epoch_stop.store(true, Ordering::SeqCst);
        if let Some(t) = epoch_thread {
            let _ = t.join();
        }
        return (
            None,
            None,
            None,
            Some("wasm module missing memory export".into()),
        );
    };

    let abi_fn = instance
        .get_typed_func::<(), u64>(&mut store, "tc_abi_version")
        .ok();
    let alloc_fn = instance
        .get_typed_func::<u32, u32>(&mut store, "tc_alloc")
        .ok();
    let free_fn = instance
        .get_typed_func::<u32, ()>(&mut store, "tc_free")
        .ok();
    let dispatch_fn = instance
        .get_typed_func::<(u32, u32), u64>(&mut store, "tc_dispatch")
        .ok();

    let (Some(abi_fn), Some(alloc_fn), Some(dispatch_fn)) = (abi_fn, alloc_fn, dispatch_fn) else {
        epoch_stop.store(true, Ordering::SeqCst);
        if let Some(t) = epoch_thread {
            let _ = t.join();
        }
        return (
            None,
            None,
            Some(pb::ApiError {
                code: pb::ErrorCode::UnsupportedApiVersion as i32,
                message: "Missing required TownCrier WASM exports (tc_abi_version, tc_alloc, tc_dispatch)".into(),
                detail: "Ensure plugin uses TownCrier pkg/pluginsdk v1.0.0+".into(),
                ..Default::default()
            }),
            Some("missing required WASM exports".into()),
        );
    };

    store.set_epoch_deadline(init_ticks);
    let abi_packed = match abi_fn.call(&mut store, ()) {
        Ok(v) => v,
        Err(e) => {
            epoch_stop.store(true, Ordering::SeqCst);
            if let Some(t) = epoch_thread {
                let _ = t.join();
            }
            return (
                None,
                None,
                Some(pb::ApiError {
                    code: pb::ErrorCode::UnsupportedApiVersion as i32,
                    message: "Failed calling tc_abi_version on WASM module".into(),
                    detail: e.to_string(),
                    ..Default::default()
                }),
                Some(format!("call tc_abi_version: {e}")),
            );
        }
    };

    let (maj, min_host) = unpack_abi_version(abi_packed);
    if let Some(api_err) = check_version(maj, min_host) {
        let msg = api_err.message.clone();
        epoch_stop.store(true, Ordering::SeqCst);
        if let Some(t) = epoch_thread {
            let _ = t.join();
        }
        return (None, None, Some(api_err), Some(msg));
    }

    let mut rt = WasmRuntimeState {
        store,
        memory,
        alloc_fn,
        free_fn,
        dispatch_fn,
        epoch_stop,
        epoch_thread,
        module_trapped: false,
    };

    let req = pb::HostEnvelope {
        request_id: 1,
        payload: Some(pb::host_envelope::Payload::GetManifest(
            pb::GetManifestRequest {},
        )),
    };
    let req_bytes = req.encode_to_vec();
    let resp = match rt.dispatch_bytes(CancelToken::new(), &req_bytes, DEFAULT_WASM_TIMEOUT) {
        Ok(r) => r,
        Err((e, _)) => {
            rt.shutdown();
            return (None, None, None, Some(format!("get manifest: {e}")));
        }
    };

    let Some(pb::plugin_envelope::Payload::Manifest(m_resp)) = resp.payload else {
        rt.shutdown();
        return (
            None,
            None,
            None,
            Some("plugin returned unexpected response to GetManifest".into()),
        );
    };
    if let Some(api_err) = m_resp.error {
        let msg = api_err.message.clone();
        rt.shutdown();
        return (None, None, Some(api_err), Some(msg));
    }
    let Some(manifest) = m_resp.manifest else {
        rt.shutdown();
        return (
            None,
            None,
            Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "Plugin manifest must declare non-empty uuid and name".into(),
                ..Default::default()
            }),
            Some("invalid plugin manifest".into()),
        );
    };
    if manifest.uuid.trim().is_empty() || manifest.name.trim().is_empty() {
        rt.shutdown();
        return (
            None,
            Some(manifest),
            Some(pb::ApiError {
                code: pb::ErrorCode::InvalidArgument as i32,
                message: "Plugin manifest must declare non-empty uuid and name".into(),
                ..Default::default()
            }),
            Some("invalid plugin manifest".into()),
        );
    }
    if let Some(ver) = &manifest.api_version {
        if ver.major > 0 {
            if let Some(api_err) = check_version(ver.major, ver.min_host_minor) {
                let msg = api_err.message.clone();
                rt.shutdown();
                return (None, Some(manifest), Some(api_err), Some(msg));
            }
        }
    }
    if let Some(api_err) = check_capabilities(&manifest.required_capabilities) {
        let msg = api_err.message.clone();
        rt.shutdown();
        return (None, Some(manifest), Some(api_err), Some(msg));
    }
    if let Some(api_err) = validate_manifest(Some(&manifest)) {
        let msg = api_err.message.clone();
        rt.shutdown();
        return (None, Some(manifest), Some(api_err), Some(msg));
    }

    (Some(rt), Some(manifest), None, None)
}

struct WasmCallSlot {
    busy: bool,
}

enum WorkerCmd {
    Call {
        host_ctx: CancelToken,
        req_bytes: Vec<u8>,
        timeout: Duration,
        notify_on_failure: bool,
        reply: mpsc::SyncSender<Result<pb::PluginEnvelope, String>>,
    },
    Shutdown,
}

pub(crate) struct WasmBackend {
    mgr: Arc<Manager>,
    entry: Arc<PluginEntry>,
    life_ctx: CancelToken,
    dispatch_ctx: RwLock<CancelToken>,
    call_slot: (Mutex<WasmCallSlot>, Condvar),
    initialized: AtomicBool,
    closed: AtomicBool,
    timers: Mutex<HashMap<String, CancelToken>>,
    cmd_tx: Mutex<Option<mpsc::Sender<WorkerCmd>>>,
    worker_join: Mutex<Option<thread::JoinHandle<()>>>,
}

impl WasmBackend {
    pub(crate) fn new(
        mgr: Arc<Manager>,
        entry: Arc<PluginEntry>,
        _path: &Path,
        wasm_bytes: Vec<u8>,
    ) -> (
        Option<Arc<Self>>,
        Option<pb::Manifest>,
        Option<pb::ApiError>,
        Option<String>,
    ) {
        let (mut rt_opt, mut manifest, api_err, err) = build_wasm_runtime(
            Arc::clone(&mgr),
            Arc::clone(&entry),
            &wasm_bytes,
            DEFAULT_WASM_MEMORY_MB,
        );
        if api_err.is_some() || err.is_some() {
            if let Some(mut rt) = rt_opt {
                rt.shutdown();
            }
            return (None, manifest, api_err, err);
        }

        if let Some(ref man) = manifest {
            if man.max_memory_mb > DEFAULT_WASM_MEMORY_MB {
                let clamped = man.max_memory_mb.min(MAX_WASM_MEMORY_MB);
                if let Some(mut old_rt) = rt_opt.take() {
                    old_rt.shutdown();
                }
                let (next_rt, next_man, next_api_err, next_err) =
                    build_wasm_runtime(Arc::clone(&mgr), Arc::clone(&entry), &wasm_bytes, clamped);
                rt_opt = next_rt;
                manifest = next_man;
                if next_api_err.is_some() || next_err.is_some() {
                    if let Some(mut rt) = rt_opt {
                        rt.shutdown();
                    }
                    return (None, manifest, next_api_err, next_err);
                }
            }
        }

        // Release raw wasm_bytes immediately after instantiation (Go parity).
        drop(wasm_bytes);

        let mut rt = rt_opt.expect("runtime initialized");
        let life_ctx = CancelToken::new();
        let dispatch_ctx = life_ctx.child();
        let (cmd_tx, cmd_rx) = mpsc::channel::<WorkerCmd>();

        let backend = Arc::new(Self {
            mgr,
            entry,
            life_ctx,
            dispatch_ctx: RwLock::new(dispatch_ctx),
            call_slot: (Mutex::new(WasmCallSlot { busy: false }), Condvar::new()),
            initialized: AtomicBool::new(false),
            closed: AtomicBool::new(false),
            timers: Mutex::new(HashMap::new()),
            cmd_tx: Mutex::new(Some(cmd_tx)),
            worker_join: Mutex::new(None),
        });

        let be_weak = Arc::downgrade(&backend);
        let join = thread::Builder::new()
            .name("tc-wasm-worker".into())
            .spawn(move || {
                while let Ok(cmd) = cmd_rx.recv() {
                    match cmd {
                        WorkerCmd::Call {
                            host_ctx,
                            req_bytes,
                            timeout,
                            notify_on_failure,
                            reply,
                        } => {
                            let res = rt.dispatch_bytes(host_ctx, &req_bytes, timeout);
                            if let Err((ref msg, is_trap)) = res {
                                if notify_on_failure && is_trap {
                                    if let Some(be) = be_weak.upgrade() {
                                        be.handle_call_failure(msg);
                                    }
                                }
                            }
                            let _ = reply.send(res.map_err(|(m, _)| m));
                            if let Some(be) = be_weak.upgrade() {
                                be.release_call_lock();
                            }
                        }
                        WorkerCmd::Shutdown => {
                            break;
                        }
                    }
                }
                rt.shutdown();
            })
            .ok();

        *backend.worker_join.lock() = join;
        (Some(backend), manifest, None, None)
    }

    pub(crate) fn mark_initialized(&self) {
        self.initialized.store(true, Ordering::SeqCst);
    }

    fn current_dispatch_ctx(&self) -> CancelToken {
        self.dispatch_ctx.read().clone()
    }

    fn acquire_call_lock(&self, ctx: &CancelToken) -> Result<(), String> {
        let (lock, cvar) = &self.call_slot;
        let mut slot = lock.lock();
        loop {
            if !slot.busy {
                slot.busy = true;
                return Ok(());
            }
            if let Some(reason) = ctx.cancel_reason() {
                return Err(cancel_msg(reason));
            }
            let wait = ctx
                .remaining()
                .map(|r| r.min(Duration::from_millis(10)))
                .unwrap_or(Duration::from_millis(10));
            let _ = cvar.wait_for(&mut slot, wait);
        }
    }

    fn release_call_lock(&self) {
        let (lock, cvar) = &self.call_slot;
        let mut slot = lock.lock();
        slot.busy = false;
        cvar.notify_all();
    }

    fn handle_call_failure(&self, err_msg: &str) {
        if self.life_ctx.is_cancelled() {
            return;
        }
        self.stop_all_timers();
        self.entry.stop_ws();
        let is_timeout = err_msg.contains("deadline exceeded");
        let (code, msg) = if is_timeout {
            (pb::ErrorCode::Timeout, "WASM plugin call timed out")
        } else {
            (
                pb::ErrorCode::Internal,
                "WASM plugin module closed unexpectedly",
            )
        };
        self.entry.set_error(pb::ApiError {
            code: code as i32,
            message: msg.into(),
            detail: err_msg.to_string(),
            ..Default::default()
        });
        self.mgr.notify_status_change();
    }

    fn stop_all_timers(&self) {
        let old: Vec<CancelToken> = self.timers.lock().drain().map(|(_, t)| t).collect();
        for tok in old {
            tok.cancel();
        }
    }

    pub(crate) fn dispatch(
        &self,
        ctx: &CancelToken,
        env: pb::HostEnvelope,
    ) -> Result<pb::PluginEnvelope, String> {
        let req_bytes = env.encode_to_vec();
        if req_bytes.len() > MAX_WASM_PAYLOAD_BYTES {
            return Err(format!(
                "request payload exceeds {MAX_WASM_PAYLOAD_BYTES} bytes"
            ));
        }

        let guest_timeout = wasm_envelope_timeout(Some(&self.entry), Some(&env));
        let wait_timeout = match ctx.remaining() {
            Some(rem) if rem < guest_timeout => rem,
            _ => guest_timeout,
        };

        let disp_ctx = self.current_dispatch_ctx();
        let lock_ctx = ctx.with_timeout(wait_timeout);
        lock_ctx.link_parent(&disp_ctx);

        self.acquire_call_lock(&lock_ctx)?;

        let call_ctx = ctx.child();
        call_ctx.link_parent(&disp_ctx);

        let tx = self.cmd_tx.lock().clone();
        let Some(tx) = tx else {
            self.release_call_lock();
            return Err("wasm plugin module is closed".into());
        };
        let (reply_tx, reply_rx) = mpsc::sync_channel(1);
        if tx
            .send(WorkerCmd::Call {
                host_ctx: call_ctx.clone(),
                req_bytes,
                timeout: guest_timeout,
                notify_on_failure: true,
                reply: reply_tx,
            })
            .is_err()
        {
            self.release_call_lock();
            return Err("wasm plugin module is closed".into());
        }

        loop {
            match reply_rx.recv_timeout(Duration::from_millis(10)) {
                Ok(res) => return res,
                Err(mpsc::RecvTimeoutError::Timeout) => {
                    if let Some(reason) = call_ctx.cancel_reason() {
                        return Err(cancel_msg(reason));
                    }
                }
                Err(mpsc::RecvTimeoutError::Disconnected) => {
                    return Err("wasm plugin module is closed".into());
                }
            }
        }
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
            .name("tc-wasm-timer".into())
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
                    let res = be.dispatch_timer(&t_ctx, &id_owned, &ctx_owned);
                    if t_ctx.is_cancelled() {
                        break;
                    }
                    if let Err(err) = res {
                        be.entry.logs.append(&format!("timer error: {err}"));
                        be.stop_all_timers();
                        break;
                    }
                }
            });

        None
    }

    fn dispatch_timer(&self, t_ctx: &CancelToken, id: &str, ctx_str: &str) -> Result<(), String> {
        if t_ctx.is_cancelled() {
            return Ok(());
        }
        let env = pb::HostEnvelope {
            request_id: 0,
            payload: Some(pb::host_envelope::Payload::OnTimer(pb::OnTimerRequest {
                timer_id: id.to_string(),
                context: ctx_str.to_string(),
            })),
        };
        let timeout = wasm_envelope_timeout(Some(&self.entry), Some(&env));
        let base_ctx = self.current_dispatch_ctx();
        let wait_ctx = base_ctx.with_timeout(timeout);
        wait_ctx.link_parent(t_ctx);

        if self.acquire_call_lock(&wait_ctx).is_err() {
            return Ok(());
        }
        if t_ctx.is_cancelled() {
            self.release_call_lock();
            return Ok(());
        }

        let req_bytes = env.encode_to_vec();
        let tx = self.cmd_tx.lock().clone();
        let Some(tx) = tx else {
            self.release_call_lock();
            return Ok(());
        };
        let (reply_tx, reply_rx) = mpsc::sync_channel(1);
        if tx
            .send(WorkerCmd::Call {
                host_ctx: base_ctx,
                req_bytes,
                timeout,
                notify_on_failure: true,
                reply: reply_tx,
            })
            .is_err()
        {
            self.release_call_lock();
            return Ok(());
        }
        match reply_rx.recv() {
            Ok(Ok(_)) => Ok(()),
            Ok(Err(e)) => Err(e),
            Err(_) => Ok(()),
        }
    }

    pub(crate) fn close(&self) {
        self.stop_all_timers();
        self.current_dispatch_ctx().cancel();

        let shut_ctx = CancelToken::new().with_timeout(WASM_SHUTDOWN_TIMEOUT);
        let got_lock = self.acquire_call_lock(&shut_ctx).is_ok();
        if !got_lock {
            self.life_ctx.cancel();
            let force_ctx = CancelToken::new().with_timeout(Duration::from_millis(500));
            if self.acquire_call_lock(&force_ctx).is_err() {
                return;
            }
            self.closed.store(true, Ordering::SeqCst);
            self.release_call_lock();
            self.stop_worker();
            return;
        }

        if self.closed.swap(true, Ordering::SeqCst) {
            self.release_call_lock();
            return;
        }

        if self.initialized.load(Ordering::SeqCst) && !self.life_ctx.is_cancelled() {
            let env = pb::HostEnvelope {
                request_id: 0,
                payload: Some(pb::host_envelope::Payload::Shutdown(pb::ShutdownRequest {})),
            };
            let req_bytes = env.encode_to_vec();
            let tx = self.cmd_tx.lock().clone();
            if let Some(tx) = tx {
                let (reply_tx, reply_rx) = mpsc::sync_channel(1);
                let shut_host = self.life_ctx.with_timeout(WASM_SHUTDOWN_TIMEOUT);
                if tx
                    .send(WorkerCmd::Call {
                        host_ctx: shut_host,
                        req_bytes,
                        timeout: WASM_SHUTDOWN_TIMEOUT,
                        notify_on_failure: false,
                        reply: reply_tx,
                    })
                    .is_ok()
                {
                    let _ =
                        reply_rx.recv_timeout(WASM_SHUTDOWN_TIMEOUT + Duration::from_millis(250));
                } else {
                    self.release_call_lock();
                }
            } else {
                self.release_call_lock();
            }
        } else {
            self.release_call_lock();
        }

        self.life_ctx.cancel();
        self.stop_worker();
    }

    fn stop_worker(&self) {
        if let Some(tx) = self.cmd_tx.lock().take() {
            let _ = tx.send(WorkerCmd::Shutdown);
        }
        if let Some(j) = self.worker_join.lock().take() {
            let _ = j.join();
        }
    }
}
