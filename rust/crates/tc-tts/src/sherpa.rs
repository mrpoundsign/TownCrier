//! Dynamic `libloading` FFI wrapper for `sherpa-onnx-c-api` (`.dll`/`.so`/`.dylib`).
//!
//! Loads the shared library at runtime when present and cleanly returns
//! [`TtsError::SherpaUnavailable`] when absent (matching Go `-tags nosherpa` / missing DLL
//! behavior with zero compile-time linking).
//!
//! All `unsafe` code in `tc-tts` is strictly scoped to this module.
//!
//! Ported from Go `pkg/tts/sherpa.go` and `pkg/tts/sherpa_stub.go`.

#![allow(unsafe_code)]

use std::collections::BTreeMap;
use std::ffi::{c_char, c_float, c_int, c_void, CString};
use std::path::{Path, PathBuf};
use std::ptr;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use libloading::Library;
use once_cell::sync::OnceCell;
use parking_lot::Mutex;
use tc_config::{normalize_custom_voice_blends, CustomVoiceBlend};
use tracing::{debug, warn};

use crate::auto_blend::all_engine_blends;
use crate::blend::{canonical_blend_family, make_preview_blend, prepare_family_blends};
use crate::chunker::{
    clean_espeak_stray_dots, ensure_continuation_comma, has_speakable_content, join_pause_segments,
    normalize_supertonic_pause_punctuation, split_into_sentences, split_pause_segments,
    DEFAULT_MAX_CLAUSE_WORDS, DEFAULT_PAUSE_PUNCTUATION_MS, EMPTY_PAUSE_FALLBACK_MS,
};
use crate::engine::{
    voice_id_from_label, BlendSyncEngine, Engine, StreamCallback, StreamingEngine,
    KOKORO_VOICE_NAMES,
};
use crate::error::{Result, TtsError};
use crate::hardware::{
    detect_runtime_gpu_provider, normalize_compute_mode, reclaim_os_memory, COMPUTE_MODE_CPU_FAST,
    COMPUTE_MODE_GPU,
};
use crate::onnx_metadata::{read_onnx_speaker_map, resolve_kokoro_speaker_id};
use crate::presets::{
    model_spec_by_id, resolve_family_speaker_id, MODEL_KITTEN_MINI, MODEL_KITTEN_NANO,
    MODEL_KOKORO, MODEL_KOKORO_INTL, MODEL_SUPERTONIC,
};

// ============================================================================
// Exact C ABI mirror of sherpa-onnx v1.13.8 `c-api.h`
// ============================================================================

#[repr(C)]
struct SherpaOnnxOfflineTtsVitsModelConfig {
    model: *const c_char,
    lexicon: *const c_char,
    tokens: *const c_char,
    data_dir: *const c_char,
    noise_scale: c_float,
    noise_scale_w: c_float,
    length_scale: c_float,
    dict_dir: *const c_char,
}

#[repr(C)]
struct SherpaOnnxOfflineTtsMatchaModelConfig {
    acoustic_model: *const c_char,
    vocoder: *const c_char,
    lexicon: *const c_char,
    tokens: *const c_char,
    data_dir: *const c_char,
    noise_scale: c_float,
    length_scale: c_float,
    dict_dir: *const c_char,
}

#[repr(C)]
struct SherpaOnnxOfflineTtsKokoroModelConfig {
    model: *const c_char,
    voices: *const c_char,
    tokens: *const c_char,
    data_dir: *const c_char,
    length_scale: c_float,
    dict_dir: *const c_char,
    lexicon: *const c_char,
    lang: *const c_char,
}

#[repr(C)]
struct SherpaOnnxOfflineTtsKittenModelConfig {
    model: *const c_char,
    voices: *const c_char,
    tokens: *const c_char,
    data_dir: *const c_char,
    length_scale: c_float,
}

#[repr(C)]
struct SherpaOnnxOfflineTtsZipvoiceModelConfig {
    tokens: *const c_char,
    encoder: *const c_char,
    decoder: *const c_char,
    vocoder: *const c_char,
    data_dir: *const c_char,
    lexicon: *const c_char,
    feat_scale: c_float,
    t_shift: c_float,
    target_rms: c_float,
    guidance_scale: c_float,
}

#[repr(C)]
struct SherpaOnnxOfflineTtsPocketModelConfig {
    lm_flow: *const c_char,
    lm_main: *const c_char,
    encoder: *const c_char,
    decoder: *const c_char,
    text_conditioner: *const c_char,
    vocab_json: *const c_char,
    token_scores_json: *const c_char,
    voice_embedding_cache_capacity: c_int,
}

#[repr(C)]
struct SherpaOnnxOfflineTtsSupertonicModelConfig {
    duration_predictor: *const c_char,
    text_encoder: *const c_char,
    vector_estimator: *const c_char,
    vocoder: *const c_char,
    tts_json: *const c_char,
    unicode_indexer: *const c_char,
    voice_style: *const c_char,
}

#[repr(C)]
struct SherpaOnnxOfflineTtsModelConfig {
    vits: SherpaOnnxOfflineTtsVitsModelConfig,
    num_threads: c_int,
    debug: c_int,
    provider: *const c_char,
    matcha: SherpaOnnxOfflineTtsMatchaModelConfig,
    kokoro: SherpaOnnxOfflineTtsKokoroModelConfig,
    kitten: SherpaOnnxOfflineTtsKittenModelConfig,
    zipvoice: SherpaOnnxOfflineTtsZipvoiceModelConfig,
    pocket: SherpaOnnxOfflineTtsPocketModelConfig,
    supertonic: SherpaOnnxOfflineTtsSupertonicModelConfig,
}

#[repr(C)]
struct SherpaOnnxOfflineTtsConfig {
    model: SherpaOnnxOfflineTtsModelConfig,
    rule_fsts: *const c_char,
    max_num_sentences: c_int,
    rule_fars: *const c_char,
    silence_scale: c_float,
}

#[repr(C)]
struct SherpaOnnxGeneratedAudio {
    samples: *const c_float,
    n: c_int,
    sample_rate: c_int,
}

impl Default for SherpaOnnxOfflineTtsConfig {
    fn default() -> Self {
        // SAFETY: All fields are plain pointers, ints, or floats; zero is a valid C memset(0).
        unsafe { std::mem::zeroed() }
    }
}

type FnCreateOfflineTts = unsafe extern "C" fn(*const SherpaOnnxOfflineTtsConfig) -> *const c_void;
type FnDestroyOfflineTts = unsafe extern "C" fn(*const c_void);
type FnOfflineTtsSampleRate = unsafe extern "C" fn(*const c_void) -> c_int;
type FnOfflineTtsNumSpeakers = unsafe extern "C" fn(*const c_void) -> c_int;
type FnOfflineTtsGenerate = unsafe extern "C" fn(
    *const c_void,
    *const c_char,
    c_int,
    c_float,
) -> *const SherpaOnnxGeneratedAudio;
type FnDestroyGeneratedAudio = unsafe extern "C" fn(*const SherpaOnnxGeneratedAudio);

struct SherpaApi {
    _lib: Library,
    create_offline_tts: FnCreateOfflineTts,
    destroy_offline_tts: FnDestroyOfflineTts,
    sample_rate: FnOfflineTtsSampleRate,
    num_speakers: FnOfflineTtsNumSpeakers,
    generate: FnOfflineTtsGenerate,
    destroy_generated_audio: FnDestroyGeneratedAudio,
}

// SAFETY: sherpa-onnx C API functions are re-entrant across threads for distinct handles,
// and each OfflineTts handle is guarded by a Mutex inside SherpaEngine.
unsafe impl Send for SherpaApi {}
unsafe impl Sync for SherpaApi {}

static SHERPA_API: OnceCell<std::result::Result<SherpaApi, String>> = OnceCell::new();

fn candidate_library_paths() -> Vec<PathBuf> {
    let names: &[&str] = if cfg!(target_os = "windows") {
        &["sherpa-onnx-c-api.dll"]
    } else if cfg!(target_os = "macos") {
        &["libsherpa-onnx-c-api.dylib"]
    } else {
        &["libsherpa-onnx-c-api.so"]
    };

    let mut out = Vec::new();
    if let Ok(env_path) = std::env::var("SHERPA_ONNX_LIB") {
        let trimmed = env_path.trim();
        if !trimmed.is_empty() {
            out.push(PathBuf::from(trimmed));
        }
    }
    if let Ok(exe) = std::env::current_exe() {
        if let Some(dir) = exe.parent() {
            for n in names {
                out.push(dir.join(n));
            }
        }
    }
    for n in names {
        out.push(PathBuf::from(n));
    }
    out
}

fn load_sherpa_api() -> Result<&'static SherpaApi> {
    let res = SHERPA_API.get_or_init(|| {
        let mut last_err = "no candidate sherpa-onnx-c-api library found".to_string();
        for path in candidate_library_paths() {
            // SAFETY: Loading a platform shared library matching the documented sherpa-onnx C ABI.
            match unsafe { Library::new(&path) } {
                Ok(lib) => {
                    // SAFETY: Symbols match exact signatures in sherpa-onnx v1.13.8 `c-api.h`.
                    let loaded = unsafe {
                        (|| -> std::result::Result<SherpaApi, libloading::Error> {
                            let create_offline_tts: FnCreateOfflineTts =
                                *lib.get(b"SherpaOnnxCreateOfflineTts\0")?;
                            let destroy_offline_tts: FnDestroyOfflineTts =
                                *lib.get(b"SherpaOnnxDestroyOfflineTts\0")?;
                            let sample_rate: FnOfflineTtsSampleRate =
                                *lib.get(b"SherpaOnnxOfflineTtsSampleRate\0")?;
                            let num_speakers: FnOfflineTtsNumSpeakers =
                                *lib.get(b"SherpaOnnxOfflineTtsNumSpeakers\0")?;
                            let generate: FnOfflineTtsGenerate =
                                *lib.get(b"SherpaOnnxOfflineTtsGenerate\0")?;
                            let destroy_generated_audio: FnDestroyGeneratedAudio =
                                *lib.get(b"SherpaOnnxDestroyOfflineTtsGeneratedAudio\0")?;
                            Ok(SherpaApi {
                                _lib: lib,
                                create_offline_tts,
                                destroy_offline_tts,
                                sample_rate,
                                num_speakers,
                                generate,
                                destroy_generated_audio,
                            })
                        })()
                    };
                    match loaded {
                        Ok(api) => {
                            debug!(path = %path.display(), "loaded sherpa-onnx-c-api");
                            return Ok(api);
                        }
                        Err(e) => {
                            last_err = format!("{} missing symbols: {e}", path.display());
                        }
                    }
                }
                Err(e) => {
                    last_err = format!("{}: {e}", path.display());
                }
            }
        }
        Err(last_err)
    });

    res.as_ref()
        .map_err(|e| TtsError::SherpaUnavailable(e.clone()))
}

/// Reports whether the `sherpa-onnx-c-api` shared library is available and loadable on this host.
pub fn is_sherpa_available() -> bool {
    load_sherpa_api().is_ok()
}

/// Selects whether to load FP32 (`model.onnx`) or INT8 (`model.int8.onnx`) and the ONNX Runtime
/// execution provider for a Kokoro compute mode.
///
/// **CRITICAL RULE**: NEVER select `model.int8.onnx` on DirectML GPU (DirectML dequantizes int8
/// in shaders or falls back to CPU with ~0% GPU usage).
pub fn select_kokoro_model_and_provider_for_mode<'a>(
    mode: &str,
    gpu_prov: &'a str,
    has_fp32: bool,
    has_int8: bool,
) -> (bool, &'a str) {
    let norm_prov = gpu_prov.trim();
    let has_gpu_prov = !norm_prov.is_empty() && !norm_prov.eq_ignore_ascii_case("cpu");
    match normalize_compute_mode(mode, false) {
        COMPUTE_MODE_GPU => {
            if has_gpu_prov {
                // Always prefer FP32 on GPU (DirectML/CUDA); only fall back if FP32 is absent.
                (has_fp32 || !has_int8, norm_prov)
            } else {
                (has_fp32 || !has_int8, "cpu")
            }
        }
        COMPUTE_MODE_CPU_FAST => (has_fp32 || !has_int8, "cpu"),
        _ => (!has_int8 && has_fp32, "cpu"),
    }
}

// ============================================================================
// Windows-only DLL probing and memory helpers (kept here so `unsafe` stays scoped)
// ============================================================================

#[cfg(target_os = "windows")]
pub(crate) fn probe_cuda_dlls(exe_dir: &Path) -> bool {
    unsafe {
        let cudart = Library::new(exe_dir.join("cudart64_12.dll"));
        let cudnn = Library::new(exe_dir.join("cudnn64_9.dll"));
        cudart.is_ok() && cudnn.is_ok()
    }
}

#[cfg(target_os = "windows")]
pub(crate) fn probe_directml_dlls(exe_dir: &Path) -> bool {
    unsafe {
        let ort_path = exe_dir.join("onnxruntime.dll");
        let ort = if ort_path.is_file() {
            Library::new(&ort_path)
        } else {
            Library::new("onnxruntime.dll")
        };
        let Ok(ort_lib) = ort else {
            return false;
        };
        let has_dml_sym = ort_lib
            .get::<unsafe extern "C" fn()>(b"OrtSessionOptionsAppendExecutionProvider_DML\0")
            .is_ok();
        if !has_dml_sym {
            return false;
        }
        let dml_path = exe_dir.join("DirectML.dll");
        if dml_path.is_file() {
            Library::new(&dml_path).is_ok()
        } else {
            Library::new("DirectML.dll").is_ok()
        }
    }
}

#[cfg(target_os = "windows")]
pub(crate) fn detect_windows_total_ram_mb() -> i32 {
    use windows_sys::Win32::System::SystemInformation::{GlobalMemoryStatusEx, MEMORYSTATUSEX};
    let mut mem: MEMORYSTATUSEX = unsafe { std::mem::zeroed() };
    mem.dwLength = std::mem::size_of::<MEMORYSTATUSEX>() as u32;
    let ok = unsafe { GlobalMemoryStatusEx(&mut mem) };
    if ok == 0 || mem.ullTotalPhys == 0 {
        return 0;
    }
    (mem.ullTotalPhys / (1024 * 1024)) as i32
}

#[cfg(target_os = "windows")]
pub(crate) fn reclaim_windows_working_set() {
    use windows_sys::Win32::System::Memory::{GetProcessHeap, HeapCompact};
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, SetProcessWorkingSetSize};
    unsafe {
        let heap = GetProcessHeap();
        if !heap.is_null() {
            let _ = HeapCompact(heap, 0);
        }
        let proc_h = GetCurrentProcess();
        if !proc_h.is_null() {
            let minus_one = usize::MAX;
            let _ = SetProcessWorkingSetSize(proc_h, minus_one, minus_one);
        }
    }
}

// ============================================================================
// SherpaEngine
// ============================================================================

struct RawTtsHandle {
    ptr: *const c_void,
    api: &'static SherpaApi,
}

// SAFETY: Access is serialized by SherpaEngine's Mutex.
unsafe impl Send for RawTtsHandle {}

impl Drop for RawTtsHandle {
    fn drop(&mut self) {
        if !self.ptr.is_null() {
            // SAFETY: Handle came from `create_offline_tts` and is destroyed once.
            unsafe { (self.api.destroy_offline_tts)(self.ptr) };
            self.ptr = ptr::null();
        }
    }
}

struct SherpaState {
    handle: Option<RawTtsHandle>,
    sample_rate: u32,
    num_spk: i32,
    speaker_map: Option<BTreeMap<String, i32>>,
    blend_speaker_map: Option<BTreeMap<String, i32>>,
    custom_blends: Vec<CustomVoiceBlend>,
    preview_blend: Option<CustomVoiceBlend>,
    max_clause_words: i32,
    idle_timeout: Option<Duration>,
    idle_generation: u64,
    provider: String,
    closed: bool,
}

/// Offline neural speech synthesis engine backed by dynamically loaded `sherpa-onnx-c-api`.
pub struct SherpaEngine {
    family: String,
    model_dir: PathBuf,
    num_threads: i32,
    compute_mode: String,
    state: Arc<Mutex<SherpaState>>,
    closed_flag: Arc<AtomicBool>,
}

impl SherpaEngine {
    /// Creates and initializes a `SherpaEngine` for `family` using an explicit compute mode
    /// (`"gpu"`, `"cpu_fast"`, or `"cpu_low_ram"`).
    pub fn new_for_family(
        family: &str,
        model_dir: &Path,
        num_threads: i32,
        compute_mode: &str,
    ) -> Result<Self> {
        let fam = if family.trim().is_empty() {
            MODEL_KOKORO.to_string()
        } else {
            family.trim().to_ascii_lowercase()
        };
        let norm_mode = normalize_compute_mode(compute_mode, false).to_string();
        let threads = if num_threads <= 0 { 4 } else { num_threads };
        let initial_blends = filter_blends_for_family(&fam, &all_engine_blends());

        let eng = Self {
            family: fam,
            model_dir: model_dir.to_path_buf(),
            num_threads: threads,
            compute_mode: norm_mode,
            state: Arc::new(Mutex::new(SherpaState {
                handle: None,
                sample_rate: 24000,
                num_spk: 0,
                speaker_map: None,
                blend_speaker_map: None,
                custom_blends: initial_blends,
                preview_blend: None,
                max_clause_words: DEFAULT_MAX_CLAUSE_WORDS,
                idle_timeout: None,
                idle_generation: 0,
                provider: String::new(),
                closed: false,
            })),
            closed_flag: Arc::new(AtomicBool::new(false)),
        };

        {
            let mut st = eng.state.lock();
            eng.ensure_loaded_locked(&mut st)?;
        }
        Ok(eng)
    }

    pub fn family(&self) -> &str {
        &self.family
    }

    pub fn set_max_clause_words(&self, max_words: i32) {
        self.state.lock().max_clause_words = if max_words <= 0 {
            DEFAULT_MAX_CLAUSE_WORDS
        } else {
            max_words
        };
    }

    pub fn max_clause_words(&self) -> i32 {
        let w = self.state.lock().max_clause_words;
        if w <= 0 {
            DEFAULT_MAX_CLAUSE_WORDS
        } else {
            w
        }
    }

    pub fn set_idle_timeout(&self, timeout: Option<Duration>) {
        let mut st = self.state.lock();
        st.idle_timeout = timeout.filter(|d| !d.is_zero());
        self.schedule_idle_timer_locked(&mut st);
    }

    pub fn set_custom_blends(
        &self,
        blends: &[CustomVoiceBlend],
        preview: Option<&CustomVoiceBlend>,
    ) {
        let mut st = self.state.lock();
        st.custom_blends = filter_blends_for_family(&self.family, blends);
        st.preview_blend = clone_preview_for_family(&self.family, preview);
    }

    pub fn reload_with_blends(
        &self,
        blends: &[CustomVoiceBlend],
        preview: Option<&CustomVoiceBlend>,
    ) -> Result<()> {
        let mut st = self.state.lock();
        if st.closed {
            return Err(TtsError::EngineClosed);
        }
        let next_blends = filter_blends_for_family(&self.family, blends);
        let next_preview = clone_preview_for_family(&self.family, preview);
        if st.handle.is_some()
            && blends_equal(&st.custom_blends, &next_blends)
            && preview_equal(st.preview_blend.as_ref(), next_preview.as_ref())
        {
            return Ok(());
        }
        st.custom_blends = next_blends;
        st.preview_blend = next_preview;
        if st.handle.take().is_some() {
            st.speaker_map = None;
            st.blend_speaker_map = None;
            reclaim_os_memory();
        }
        self.ensure_loaded_locked(&mut st)
    }

    fn schedule_idle_timer_locked(&self, st: &mut SherpaState) {
        st.idle_generation = st.idle_generation.wrapping_add(1);
        let Some(timeout) = st.idle_timeout else {
            return;
        };
        if st.closed || st.handle.is_none() {
            return;
        }
        let gen = st.idle_generation;
        let state = self.state.clone();
        let fam = self.family.clone();
        std::thread::spawn(move || {
            std::thread::sleep(timeout);
            let mut st = state.lock();
            if st.closed || st.idle_generation != gen || st.handle.is_none() {
                return;
            }
            debug!(family = %fam, ?timeout, "unloading idle sherpa engine to reclaim RAM");
            st.handle = None;
            st.speaker_map = None;
            reclaim_os_memory();
        });
    }

    fn ensure_loaded_locked(&self, st: &mut SherpaState) -> Result<()> {
        if st.closed {
            return Err(TtsError::EngineClosed);
        }
        if st.handle.is_some() {
            return Ok(());
        }

        let api = load_sherpa_api()?;

        let canon_fam = canonical_blend_family(&self.family);
        let prepared_blends = if !canon_fam.is_empty() {
            match prepare_family_blends(
                canon_fam,
                &self.model_dir,
                &st.custom_blends,
                st.preview_blend.as_ref(),
            ) {
                Ok(pb) => pb,
                Err(e) => {
                    warn!(family = %self.family, error = %e, "failed preparing custom blends; falling back to stock voices");
                    None
                }
            }
        } else {
            None
        };

        // Hold all CStrings alive for the entire `create_offline_tts` call.
        let mut cstrs: Vec<CString> = Vec::new();
        let push_cstr = |cstrs: &mut Vec<CString>, s: String| -> *const c_char {
            let cs = CString::new(s).unwrap_or_else(|_| CString::new("").unwrap());
            let ptr = cs.as_ptr();
            cstrs.push(cs);
            ptr
        };
        let path_str = |p: &Path| p.to_string_lossy().into_owned();

        let mut cfg = SherpaOnnxOfflineTtsConfig::default();
        cfg.model.num_threads = self.num_threads;
        cfg.model.debug = 0;

        let mut provider = "cpu".to_string();
        let mut kokoro_model_file: Option<PathBuf> = None;
        let mut kokoro_int8_fallback: Option<PathBuf> = None;

        match self.family.as_str() {
            MODEL_SUPERTONIC => {
                let voice_style = prepared_blends
                    .as_ref()
                    .map(|p| p.blended_voices_path.clone())
                    .unwrap_or_else(|| self.model_dir.join("voice.bin"));
                cfg.model.supertonic.duration_predictor = push_cstr(
                    &mut cstrs,
                    path_str(&self.model_dir.join("duration_predictor.int8.onnx")),
                );
                cfg.model.supertonic.text_encoder = push_cstr(
                    &mut cstrs,
                    path_str(&self.model_dir.join("text_encoder.int8.onnx")),
                );
                cfg.model.supertonic.vector_estimator = push_cstr(
                    &mut cstrs,
                    path_str(&self.model_dir.join("vector_estimator.int8.onnx")),
                );
                cfg.model.supertonic.vocoder = push_cstr(
                    &mut cstrs,
                    path_str(&self.model_dir.join("vocoder.int8.onnx")),
                );
                cfg.model.supertonic.tts_json =
                    push_cstr(&mut cstrs, path_str(&self.model_dir.join("tts.json")));
                cfg.model.supertonic.unicode_indexer = push_cstr(
                    &mut cstrs,
                    path_str(&self.model_dir.join("unicode_indexer.bin")),
                );
                cfg.model.supertonic.voice_style = push_cstr(&mut cstrs, path_str(&voice_style));
                cfg.model.provider = push_cstr(&mut cstrs, "cpu".to_string());
            }
            MODEL_KITTEN_MINI | MODEL_KITTEN_NANO => {
                let mut model_file = self.model_dir.join("model.int8.onnx");
                for cand in ["model.int8.onnx", "model.fp16.onnx", "model.onnx"] {
                    let p = self.model_dir.join(cand);
                    if p.is_file() {
                        model_file = p;
                        break;
                    }
                }
                cfg.model.kitten.model = push_cstr(&mut cstrs, path_str(&model_file));
                cfg.model.kitten.voices =
                    push_cstr(&mut cstrs, path_str(&self.model_dir.join("voices.bin")));
                cfg.model.kitten.tokens =
                    push_cstr(&mut cstrs, path_str(&self.model_dir.join("tokens.txt")));
                cfg.model.kitten.data_dir =
                    push_cstr(&mut cstrs, path_str(&self.model_dir.join("espeak-ng-data")));
                cfg.model.kitten.length_scale = 1.0;
                cfg.model.provider = push_cstr(&mut cstrs, "cpu".to_string());
            }
            crate::presets::MODEL_PIPER => {
                cfg.model.vits.model = push_cstr(
                    &mut cstrs,
                    path_str(&self.model_dir.join("en_US-libritts-high.onnx")),
                );
                cfg.model.vits.tokens =
                    push_cstr(&mut cstrs, path_str(&self.model_dir.join("tokens.txt")));
                cfg.model.vits.data_dir =
                    push_cstr(&mut cstrs, path_str(&self.model_dir.join("espeak-ng-data")));
                cfg.model.vits.noise_scale = 0.667;
                cfg.model.vits.noise_scale_w = 0.8;
                cfg.model.vits.length_scale = 1.0;
                cfg.model.provider = push_cstr(&mut cstrs, "cpu".to_string());
            }
            _ => {
                let mut voices_file = self.model_dir.join("voices.bin");
                let mut fp_model = self.model_dir.join("model.onnx");
                let mut int8_model = self.model_dir.join("model.int8.onnx");
                if let Some(ref pb) = prepared_blends {
                    voices_file = pb.blended_voices_path.clone();
                    if let Some(ref p) = pb.blended_fp32_model_path {
                        fp_model = p.clone();
                    }
                    if let Some(ref p) = pb.blended_int8_model_path {
                        int8_model = p.clone();
                    }
                }
                kokoro_int8_fallback = Some(int8_model.clone());

                let gpu_prov = detect_runtime_gpu_provider();
                let (use_fp32, sel_prov) = select_kokoro_model_and_provider_for_mode(
                    &self.compute_mode,
                    &gpu_prov,
                    fp_model.is_file(),
                    int8_model.is_file(),
                );
                let model_file = if use_fp32 { fp_model } else { int8_model };
                provider = sel_prov.to_string();

                let mut lexicons = Vec::new();
                for lex_name in ["lexicon-us-en.txt", "lexicon-zh.txt"] {
                    let lp = self.model_dir.join(lex_name);
                    if lp.is_file() {
                        lexicons.push(path_str(&lp));
                    }
                }

                kokoro_model_file = Some(model_file.clone());
                cfg.model.kokoro.model = push_cstr(&mut cstrs, path_str(&model_file));
                cfg.model.kokoro.voices = push_cstr(&mut cstrs, path_str(&voices_file));
                cfg.model.kokoro.tokens =
                    push_cstr(&mut cstrs, path_str(&self.model_dir.join("tokens.txt")));
                cfg.model.kokoro.data_dir =
                    push_cstr(&mut cstrs, path_str(&self.model_dir.join("espeak-ng-data")));
                cfg.model.kokoro.length_scale = 1.0;
                cfg.model.kokoro.lexicon = push_cstr(&mut cstrs, lexicons.join(","));
                cfg.model.provider = push_cstr(&mut cstrs, provider.clone());
            }
        }

        // SAFETY: All pointers in `cfg` reference live CStrings in `cstrs`.
        let mut tts_ptr = unsafe { (api.create_offline_tts)(&cfg) };
        if tts_ptr.is_null()
            && provider != "cpu"
            && (self.family.is_empty()
                || self.family == MODEL_KOKORO
                || self.family == MODEL_KOKORO_INTL)
        {
            cfg.model.provider = push_cstr(&mut cstrs, "cpu".to_string());
            if self.compute_mode != COMPUTE_MODE_GPU {
                if let Some(ref int8) = kokoro_int8_fallback {
                    if int8.is_file() {
                        cfg.model.kokoro.model = push_cstr(&mut cstrs, path_str(int8));
                        kokoro_model_file = Some(int8.clone());
                    }
                }
            }
            tts_ptr = unsafe { (api.create_offline_tts)(&cfg) };
            provider = "cpu".to_string();
        }
        drop(cstrs);

        if tts_ptr.is_null() {
            return Err(TtsError::ModelNotFound(format!(
                "initialize sherpa-onnx OfflineTts ({}) from {}",
                self.family,
                self.model_dir.display()
            )));
        }

        let sr = unsafe { (api.sample_rate)(tts_ptr) };
        let num_spk = unsafe { (api.num_speakers)(tts_ptr) };
        let speaker_map = kokoro_model_file
            .as_deref()
            .and_then(|p| read_onnx_speaker_map(p).ok().flatten());

        st.handle = Some(RawTtsHandle { ptr: tts_ptr, api });
        st.sample_rate = if sr > 0 { sr as u32 } else { 24000 };
        st.num_spk = num_spk;
        st.speaker_map = speaker_map;
        st.blend_speaker_map = prepared_blends
            .as_ref()
            .filter(|pb| !pb.speaker_map.is_empty())
            .map(|pb| pb.speaker_map.clone());
        st.provider = provider;

        reclaim_os_memory();
        Ok(())
    }

    fn generate_audio(&self, text: &str, voice_id: &str, speed: f32) -> Result<(Vec<f32>, u32)> {
        let mut st = self.state.lock();
        if st.closed {
            return Err(TtsError::EngineClosed);
        }
        self.ensure_loaded_locked(&mut st)?;
        let fallback_sr = if st.sample_rate > 0 {
            st.sample_rate
        } else {
            24000
        };
        let canon_voice = voice_id_from_label(voice_id).trim().to_ascii_lowercase();
        let sid = if let Some(&id) = st
            .blend_speaker_map
            .as_ref()
            .and_then(|m| m.get(&canon_voice))
        {
            if st.num_spk <= 0 || id < st.num_spk {
                id
            } else {
                0
            }
        } else if self.family.is_empty()
            || self.family == MODEL_KOKORO
            || self.family == MODEL_KOKORO_INTL
        {
            resolve_kokoro_speaker_id(voice_id, st.num_spk, st.speaker_map.as_ref())
        } else {
            resolve_family_speaker_id(&self.family, voice_id, st.num_spk)
        };

        let c_text = CString::new(text).unwrap_or_else(|_| CString::new("").unwrap());
        let handle = st.handle.as_ref().ok_or(TtsError::EngineClosed)?;
        // SAFETY: `handle.ptr` is valid while `st` is locked; `audio` is freed before returning.
        let audio_ptr = unsafe { (handle.api.generate)(handle.ptr, c_text.as_ptr(), sid, speed) };
        if audio_ptr.is_null() {
            return Err(TtsError::SynthesisFailed);
        }
        let (samples, sr) = unsafe {
            let audio = &*audio_ptr;
            let s = if !audio.samples.is_null() && audio.n > 0 {
                std::slice::from_raw_parts(audio.samples, audio.n as usize).to_vec()
            } else {
                Vec::new()
            };
            let sr = if audio.sample_rate > 0 {
                audio.sample_rate as u32
            } else {
                fallback_sr
            };
            (handle.api.destroy_generated_audio)(audio_ptr);
            (s, sr)
        };
        self.schedule_idle_timer_locked(&mut st);
        drop(st);

        if samples.is_empty() {
            return Err(TtsError::SynthesisFailed);
        }
        Ok((samples, sr))
    }
}

impl Engine for SherpaEngine {
    fn synthesize(&self, text: &str, voice_id: &str, speed: f32) -> Result<(Vec<f32>, u32)> {
        if self.closed_flag.load(Ordering::Relaxed) {
            return Err(TtsError::EngineClosed);
        }
        let sr = {
            let st = self.state.lock();
            if st.closed {
                return Err(TtsError::EngineClosed);
            }
            if st.sample_rate > 0 {
                st.sample_rate
            } else {
                24000
            }
        };
        if text.is_empty() {
            return Ok((Vec::new(), sr));
        }

        let mut all_samples = Vec::new();
        let mut out_sr = sr;
        self.synthesize_stream(text, voice_id, speed, &mut |samples, sample_rate| {
            if sample_rate > 0 {
                out_sr = sample_rate;
            }
            all_samples.extend_from_slice(samples);
            true
        })?;
        if all_samples.is_empty() {
            return Err(TtsError::SynthesisFailed);
        }
        Ok((all_samples, out_sr))
    }

    fn voices(&self) -> Vec<String> {
        let custom = crate::blend::custom_voice_options_for_family(&self.family);
        let mut out: Vec<String> = if let Some(spec) = model_spec_by_id(&self.family) {
            if !spec.voices.is_empty() {
                spec.voices.iter().map(|v| v.id.to_string()).collect()
            } else {
                KOKORO_VOICE_NAMES.iter().map(|s| s.to_string()).collect()
            }
        } else {
            KOKORO_VOICE_NAMES.iter().map(|s| s.to_string()).collect()
        };
        for opt in custom {
            out.push(opt.id);
        }
        out
    }

    fn num_speakers(&self) -> usize {
        self.state.lock().num_spk.max(0) as usize
    }

    fn provider(&self) -> String {
        self.state.lock().provider.clone()
    }

    fn close(&self) -> Result<()> {
        self.closed_flag.store(true, Ordering::Relaxed);
        let mut st = self.state.lock();
        if st.closed {
            return Ok(());
        }
        st.closed = true;
        st.idle_generation = st.idle_generation.wrapping_add(1);
        st.handle = None;
        st.speaker_map = None;
        st.blend_speaker_map = None;
        reclaim_os_memory();
        Ok(())
    }
}

impl StreamingEngine for SherpaEngine {
    fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        mut speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> Result<()> {
        let sr = {
            let st = self.state.lock();
            if st.closed {
                return Err(TtsError::EngineClosed);
            }
            if st.sample_rate > 0 {
                st.sample_rate
            } else {
                24000
            }
        };

        if text.is_empty() {
            return Ok(());
        }
        if speed <= 0.2 {
            speed = 1.0;
        } else if speed > 3.0 {
            speed = 3.0;
        }

        let clauses = split_into_sentences(text);
        if clauses.is_empty() {
            return Ok(());
        }

        let mut emitted_any = false;
        for (i, clause) in clauses.iter().enumerate() {
            let (mut chunk_samples, mut chunk_sr) = if self.family == MODEL_SUPERTONIC {
                let prepared = normalize_supertonic_pause_punctuation(clause);
                if prepared.is_empty() {
                    continue;
                }
                self.generate_audio(&prepared, voice_id, speed)?
            } else {
                let mut c = clause.clone();
                if self.family == MODEL_KITTEN_MINI || self.family == MODEL_KITTEN_NANO {
                    // Kitten v0.8 suffers 85% amplitude collapse on token ID 5 ('!').
                    c = c.replace('!', ".");
                }
                let raw_segments = split_pause_segments(&c);
                if raw_segments.is_empty() {
                    continue;
                }
                let segments: Vec<String> = raw_segments
                    .into_iter()
                    .map(|s| clean_espeak_stray_dots(&s))
                    .filter(|s| !s.is_empty() && has_speakable_content(s))
                    .collect();
                if segments.is_empty() {
                    continue;
                }

                let mut rendered = Vec::with_capacity(segments.len());
                let mut seg_out_sr = sr;
                for (j, seg) in segments.iter().enumerate() {
                    let text_seg = if segments.len() > 1 && j < segments.len() - 1 {
                        ensure_continuation_comma(seg)
                    } else {
                        seg.clone()
                    };
                    let (samples, seg_sr) = self.generate_audio(&text_seg, voice_id, speed)?;
                    if seg_sr > 0 {
                        seg_out_sr = seg_sr;
                    }
                    rendered.push(samples);
                }

                let joined = if rendered.len() == 1 {
                    rendered.into_iter().next().unwrap()
                } else {
                    join_pause_segments(
                        &rendered,
                        seg_out_sr as usize,
                        DEFAULT_PAUSE_PUNCTUATION_MS,
                        speed,
                    )
                };
                (joined, seg_out_sr)
            };

            if chunk_sr == 0 {
                chunk_sr = sr;
            }
            if i < clauses.len() - 1 {
                let pad_len = (chunk_sr as usize) * 30 / 1000;
                if pad_len > 0 {
                    chunk_samples.resize(chunk_samples.len() + pad_len, 0.0);
                }
            }

            emitted_any = true;
            if !on_chunk(&chunk_samples, chunk_sr) {
                return Ok(());
            }
        }

        if !emitted_any {
            let silence_len = ((sr as usize) * EMPTY_PAUSE_FALLBACK_MS / 1000).max(1);
            let silence = vec![0.0f32; silence_len];
            on_chunk(&silence, sr);
        }
        Ok(())
    }
}

impl BlendSyncEngine for SherpaEngine {
    fn sync_custom_blends(&self, blends: &[CustomVoiceBlend]) -> Result<()> {
        self.reload_with_blends(blends, None)
    }

    fn synthesize_blend_preview(
        &self,
        draft: &CustomVoiceBlend,
        text: &str,
        speed: f32,
    ) -> Result<(Vec<f32>, u32)> {
        let pb = make_preview_blend(draft)?;
        self.reload_with_blends(&all_engine_blends(), Some(&pb))?;
        self.synthesize(text, &pb.id, speed)
    }

    fn synthesize_stream_opt(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> Result<()> {
        self.synthesize_stream(text, voice_id, speed, on_chunk)
    }
}

fn filter_blends_for_family(family: &str, blends: &[CustomVoiceBlend]) -> Vec<CustomVoiceBlend> {
    let canon = canonical_blend_family(family);
    if canon.is_empty() || blends.is_empty() {
        return Vec::new();
    }
    normalize_custom_voice_blends(blends)
        .into_iter()
        .filter(|b| canonical_blend_family(&b.family) == canon)
        .collect()
}

fn clone_preview_for_family(
    family: &str,
    preview: Option<&CustomVoiceBlend>,
) -> Option<CustomVoiceBlend> {
    let p = preview?;
    let canon = canonical_blend_family(family);
    if canon.is_empty() || canonical_blend_family(&p.family) != canon {
        return None;
    }
    make_preview_blend(p).ok()
}

fn blends_equal(a: &[CustomVoiceBlend], b: &[CustomVoiceBlend]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    a.iter().zip(b.iter()).all(|(x, y)| {
        x.id == y.id
            && x.family == y.family
            && x.voice_a == y.voice_a
            && x.voice_b == y.voice_b
            && (x.weight_b - y.weight_b).abs() <= 1e-6
    })
}

fn preview_equal(a: Option<&CustomVoiceBlend>, b: Option<&CustomVoiceBlend>) -> bool {
    match (a, b) {
        (None, None) => true,
        (Some(x), Some(y)) => {
            x.id == y.id
                && x.family == y.family
                && x.voice_a == y.voice_a
                && x.voice_b == y.voice_b
                && (x.weight_b - y.weight_b).abs() <= 1e-6
        }
        _ => false,
    }
}
