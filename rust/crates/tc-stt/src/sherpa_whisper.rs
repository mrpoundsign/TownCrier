//! Dynamic `libloading` FFI wrapper for `sherpa-onnx-c-api` (`.dll`/`.so`/`.dylib`)
//! providing offline Whisper recognition (`SherpaWhisperEngine`) and Silero VAD
//! segmentation (`SherpaSegmenter`).
//!
//! All `unsafe` code in `tc-stt` is strictly scoped to this module.
//! Cleanly returns [`SttError::SherpaUnavailable`] when the shared library is absent.
//!
//! Ported from Go `pkg/stt/sherpa_whisper.go` and `pkg/stt/sherpa_stub.go`.

#![allow(unsafe_code)]

use std::ffi::{c_char, c_float, c_int, c_void, CStr, CString};
use std::path::{Path, PathBuf};
use std::ptr;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{sync_channel, SyncSender};
use std::sync::Arc;
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

use async_trait::async_trait;
use libloading::Library;
use once_cell::sync::OnceCell;
use parking_lot::{Mutex, RwLock};
use tracing::{debug, info};

use crate::devices::smart_stt_threads;
use crate::engine::{
    normalize_model_family, normalize_spoken_lang, normalize_spoken_language_list, Engine,
    Segmenter, SegmenterConfig, Transcript, DEFAULT_MAX_SPEECH_SEC, DEFAULT_MIN_SILENCE_MS,
    DEFAULT_MIN_SPEECH_MS, DEFAULT_PRE_ROLL_MS, DEFAULT_SAMPLE_RATE, DEFAULT_VAD_THRESHOLD,
};
use crate::error::{Result, SttError};
use crate::filter::{clean_transcript, resolve_spoken_lang};
use crate::model_manager::{
    default_stt_model_dir, file_exists_non_empty, resolve_whisper_files, vad_model_path,
};
use crate::partial::{PartialAccumulator, VadPreRollRing};

// ============================================================================
// Exact C ABI mirror of sherpa-onnx v1.13.8 `c-api.h`
// ============================================================================

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxFeatureConfig {
    sample_rate: i32,
    feature_dim: i32,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxHomophoneReplacerConfig {
    dict_dir: *const c_char,
    lexicon: *const c_char,
    rule_fsts: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineTransducerModelConfig {
    encoder: *const c_char,
    decoder: *const c_char,
    joiner: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineParaformerModelConfig {
    model: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineNemoEncDecCtcModelConfig {
    model: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineWhisperModelConfig {
    encoder: *const c_char,
    decoder: *const c_char,
    language: *const c_char,
    task: *const c_char,
    tail_paddings: i32,
    enable_token_timestamps: i32,
    enable_segment_timestamps: i32,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineTdnnModelConfig {
    model: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineSenseVoiceModelConfig {
    model: *const c_char,
    language: *const c_char,
    use_itn: i32,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineMoonshineModelConfig {
    preprocessor: *const c_char,
    encoder: *const c_char,
    uncached_decoder: *const c_char,
    cached_decoder: *const c_char,
    merged_decoder: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineFireRedAsrModelConfig {
    encoder: *const c_char,
    decoder: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineDolphinModelConfig {
    model: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineZipformerCtcModelConfig {
    model: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineCanaryModelConfig {
    encoder: *const c_char,
    decoder: *const c_char,
    src_lang: *const c_char,
    tgt_lang: *const c_char,
    use_pnc: i32,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineWenetCtcModelConfig {
    model: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineOmnilingualAsrCtcModelConfig {
    model: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineMedAsrCtcModelConfig {
    model: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineFunAsrNanoModelConfig {
    encoder_adaptor: *const c_char,
    llm: *const c_char,
    embedding: *const c_char,
    tokenizer: *const c_char,
    system_prompt: *const c_char,
    user_prompt: *const c_char,
    max_new_tokens: i32,
    temperature: c_float,
    top_p: c_float,
    seed: i32,
    language: *const c_char,
    itn: i32,
    hotwords: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineFireRedAsrCtcModelConfig {
    model: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineQwen3AsrModelConfig {
    conv_frontend: *const c_char,
    encoder: *const c_char,
    decoder: *const c_char,
    tokenizer: *const c_char,
    max_total_len: i32,
    max_new_tokens: i32,
    temperature: c_float,
    top_p: c_float,
    seed: i32,
    hotwords: *const c_char,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineCohereTranscribeModelConfig {
    encoder: *const c_char,
    decoder: *const c_char,
    language: *const c_char,
    use_punct: i32,
    use_itn: i32,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineModelConfig {
    transducer: SherpaOnnxOfflineTransducerModelConfig,
    paraformer: SherpaOnnxOfflineParaformerModelConfig,
    nemo_ctc: SherpaOnnxOfflineNemoEncDecCtcModelConfig,
    whisper: SherpaOnnxOfflineWhisperModelConfig,
    tdnn: SherpaOnnxOfflineTdnnModelConfig,
    tokens: *const c_char,
    num_threads: i32,
    debug: i32,
    provider: *const c_char,
    model_type: *const c_char,
    modeling_unit: *const c_char,
    bpe_vocab: *const c_char,
    telespeech_ctc: *const c_char,
    sense_voice: SherpaOnnxOfflineSenseVoiceModelConfig,
    moonshine: SherpaOnnxOfflineMoonshineModelConfig,
    fire_red_asr: SherpaOnnxOfflineFireRedAsrModelConfig,
    dolphin: SherpaOnnxOfflineDolphinModelConfig,
    zipformer_ctc: SherpaOnnxOfflineZipformerCtcModelConfig,
    canary: SherpaOnnxOfflineCanaryModelConfig,
    wenet_ctc: SherpaOnnxOfflineWenetCtcModelConfig,
    omnilingual: SherpaOnnxOfflineOmnilingualAsrCtcModelConfig,
    medasr: SherpaOnnxOfflineMedAsrCtcModelConfig,
    funasr_nano: SherpaOnnxOfflineFunAsrNanoModelConfig,
    fire_red_asr_ctc: SherpaOnnxOfflineFireRedAsrCtcModelConfig,
    qwen3_asr: SherpaOnnxOfflineQwen3AsrModelConfig,
    cohere_transcribe: SherpaOnnxOfflineCohereTranscribeModelConfig,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineLmConfig {
    model: *const c_char,
    scale: c_float,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxOfflineRecognizerConfig {
    feat_config: SherpaOnnxFeatureConfig,
    model_config: SherpaOnnxOfflineModelConfig,
    lm_config: SherpaOnnxOfflineLmConfig,
    decoding_method: *const c_char,
    max_active_paths: i32,
    hotwords_file: *const c_char,
    hotwords_score: c_float,
    rule_fsts: *const c_char,
    rule_fars: *const c_char,
    blank_penalty: c_float,
    hr: SherpaOnnxHomophoneReplacerConfig,
}

#[repr(C)]
struct SherpaOnnxOfflineRecognizerResult {
    text: *const c_char,
    timestamps: *mut c_float,
    count: i32,
    tokens: *const c_char,
    tokens_arr: *const *const c_char,
    json: *const c_char,
    lang: *const c_char,
    emotion: *const c_char,
    event: *const c_char,
    durations: *mut c_float,
    ys_log_probs: *mut c_float,
    segment_timestamps: *const c_float,
    segment_durations: *const c_float,
    segment_texts: *const c_char,
    segment_texts_arr: *const *const c_char,
    segment_count: i32,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxSileroVadModelConfig {
    model: *const c_char,
    threshold: c_float,
    min_silence_duration: c_float,
    min_speech_duration: c_float,
    window_size: i32,
    max_speech_duration: c_float,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxTenVadModelConfig {
    model: *const c_char,
    threshold: c_float,
    min_silence_duration: c_float,
    min_speech_duration: c_float,
    window_size: i32,
    max_speech_duration: c_float,
}

#[repr(C)]
#[derive(Clone, Copy)]
struct SherpaOnnxVadModelConfig {
    silero_vad: SherpaOnnxSileroVadModelConfig,
    sample_rate: i32,
    num_threads: i32,
    provider: *const c_char,
    debug: i32,
    ten_vad: SherpaOnnxTenVadModelConfig,
}

#[repr(C)]
struct SherpaOnnxSpeechSegment {
    start: i32,
    samples: *mut c_float,
    n: i32,
}

type FnCreateOfflineRecognizer =
    unsafe extern "C" fn(*const SherpaOnnxOfflineRecognizerConfig) -> *const c_void;
type FnOfflineRecognizerSetConfig =
    unsafe extern "C" fn(*const c_void, *const SherpaOnnxOfflineRecognizerConfig);
type FnDestroyOfflineRecognizer = unsafe extern "C" fn(*const c_void);
type FnCreateOfflineStream = unsafe extern "C" fn(*const c_void) -> *const c_void;
type FnDestroyOfflineStream = unsafe extern "C" fn(*const c_void);
type FnAcceptWaveformOffline = unsafe extern "C" fn(*const c_void, i32, *const c_float, i32);
type FnDecodeOfflineStream = unsafe extern "C" fn(*const c_void, *const c_void);
type FnGetOfflineStreamResult =
    unsafe extern "C" fn(*const c_void) -> *const SherpaOnnxOfflineRecognizerResult;
type FnDestroyOfflineRecognizerResult =
    unsafe extern "C" fn(*const SherpaOnnxOfflineRecognizerResult);

type FnCreateVad = unsafe extern "C" fn(*const SherpaOnnxVadModelConfig, c_float) -> *const c_void;
type FnDestroyVad = unsafe extern "C" fn(*const c_void);
type FnVadAcceptWaveform = unsafe extern "C" fn(*const c_void, *const c_float, i32);
type FnVadEmpty = unsafe extern "C" fn(*const c_void) -> c_int;
type FnVadDetected = unsafe extern "C" fn(*const c_void) -> c_int;
type FnVadPop = unsafe extern "C" fn(*const c_void);
type FnVadClear = unsafe extern "C" fn(*const c_void);
type FnVadFront = unsafe extern "C" fn(*const c_void) -> *const SherpaOnnxSpeechSegment;
type FnDestroySpeechSegment = unsafe extern "C" fn(*const SherpaOnnxSpeechSegment);
type FnVadReset = unsafe extern "C" fn(*const c_void);
type FnVadFlush = unsafe extern "C" fn(*const c_void);

struct SherpaSttApi {
    _lib: Library,
    create_offline_recognizer: FnCreateOfflineRecognizer,
    offline_recognizer_set_config: FnOfflineRecognizerSetConfig,
    destroy_offline_recognizer: FnDestroyOfflineRecognizer,
    create_offline_stream: FnCreateOfflineStream,
    destroy_offline_stream: FnDestroyOfflineStream,
    accept_waveform_offline: FnAcceptWaveformOffline,
    decode_offline_stream: FnDecodeOfflineStream,
    get_offline_stream_result: FnGetOfflineStreamResult,
    destroy_offline_recognizer_result: FnDestroyOfflineRecognizerResult,
    create_vad: FnCreateVad,
    destroy_vad: FnDestroyVad,
    vad_accept_waveform: FnVadAcceptWaveform,
    vad_empty: FnVadEmpty,
    vad_detected: FnVadDetected,
    vad_pop: FnVadPop,
    vad_clear: FnVadClear,
    vad_front: FnVadFront,
    destroy_speech_segment: FnDestroySpeechSegment,
    vad_reset: FnVadReset,
    vad_flush: FnVadFlush,
}

// SAFETY: sherpa-onnx C API functions are thread-safe for distinct handles,
// and each handle is guarded by a Mutex or dedicated worker thread.
unsafe impl Send for SherpaSttApi {}
unsafe impl Sync for SherpaSttApi {}

static SHERPA_STT_API: OnceCell<std::result::Result<SherpaSttApi, String>> = OnceCell::new();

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

fn load_sherpa_stt_api() -> Result<&'static SherpaSttApi> {
    let res = SHERPA_STT_API.get_or_init(|| {
        let mut last_err = "no candidate sherpa-onnx-c-api library found".to_string();
        for path in candidate_library_paths() {
            match unsafe { Library::new(&path) } {
                Ok(lib) => {
                    let loaded = unsafe {
                        (|| -> std::result::Result<SherpaSttApi, libloading::Error> {
                            let create_offline_recognizer =
                                *lib.get(b"SherpaOnnxCreateOfflineRecognizer\0")?;
                            let offline_recognizer_set_config =
                                *lib.get(b"SherpaOnnxOfflineRecognizerSetConfig\0")?;
                            let destroy_offline_recognizer =
                                *lib.get(b"SherpaOnnxDestroyOfflineRecognizer\0")?;
                            let create_offline_stream =
                                *lib.get(b"SherpaOnnxCreateOfflineStream\0")?;
                            let destroy_offline_stream =
                                *lib.get(b"SherpaOnnxDestroyOfflineStream\0")?;
                            let accept_waveform_offline =
                                *lib.get(b"SherpaOnnxAcceptWaveformOffline\0")?;
                            let decode_offline_stream =
                                *lib.get(b"SherpaOnnxDecodeOfflineStream\0")?;
                            let get_offline_stream_result =
                                *lib.get(b"SherpaOnnxGetOfflineStreamResult\0")?;
                            let destroy_offline_recognizer_result =
                                *lib.get(b"SherpaOnnxDestroyOfflineRecognizerResult\0")?;
                            let create_vad =
                                *lib.get(b"SherpaOnnxCreateVoiceActivityDetector\0")?;
                            let destroy_vad =
                                *lib.get(b"SherpaOnnxDestroyVoiceActivityDetector\0")?;
                            let vad_accept_waveform =
                                *lib.get(b"SherpaOnnxVoiceActivityDetectorAcceptWaveform\0")?;
                            let vad_empty = *lib.get(b"SherpaOnnxVoiceActivityDetectorEmpty\0")?;
                            let vad_detected =
                                *lib.get(b"SherpaOnnxVoiceActivityDetectorDetected\0")?;
                            let vad_pop = *lib.get(b"SherpaOnnxVoiceActivityDetectorPop\0")?;
                            let vad_clear = *lib.get(b"SherpaOnnxVoiceActivityDetectorClear\0")?;
                            let vad_front = *lib.get(b"SherpaOnnxVoiceActivityDetectorFront\0")?;
                            let destroy_speech_segment =
                                *lib.get(b"SherpaOnnxDestroySpeechSegment\0")?;
                            let vad_reset = *lib.get(b"SherpaOnnxVoiceActivityDetectorReset\0")?;
                            let vad_flush = *lib.get(b"SherpaOnnxVoiceActivityDetectorFlush\0")?;
                            Ok(SherpaSttApi {
                                _lib: lib,
                                create_offline_recognizer,
                                offline_recognizer_set_config,
                                destroy_offline_recognizer,
                                create_offline_stream,
                                destroy_offline_stream,
                                accept_waveform_offline,
                                decode_offline_stream,
                                get_offline_stream_result,
                                destroy_offline_recognizer_result,
                                create_vad,
                                destroy_vad,
                                vad_accept_waveform,
                                vad_empty,
                                vad_detected,
                                vad_pop,
                                vad_clear,
                                vad_front,
                                destroy_speech_segment,
                                vad_reset,
                                vad_flush,
                            })
                        })()
                    };
                    match loaded {
                        Ok(api) => {
                            debug!(path = %path.display(), "loaded sherpa-onnx-c-api for STT");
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
        .map_err(|e| SttError::SherpaUnavailable(e.clone()))
}

/// Reports whether `sherpa-onnx-c-api` is available and loadable for STT/VAD.
pub fn is_sherpa_available() -> bool {
    load_sherpa_stt_api().is_ok()
}

// ============================================================================
// SherpaWhisperEngine
// ============================================================================

struct RawRecognizer {
    ptr: *const c_void,
    api: &'static SherpaSttApi,
}

unsafe impl Send for RawRecognizer {}

impl Drop for RawRecognizer {
    fn drop(&mut self) {
        if !self.ptr.is_null() {
            unsafe { (self.api.destroy_offline_recognizer)(self.ptr) };
            self.ptr = ptr::null();
        }
    }
}

struct OwnedRecognizerConfigStrings {
    encoder: CString,
    decoder: CString,
    tokens: CString,
    language: CString,
    task: CString,
    provider: CString,
    decoding_method: CString,
}

impl OwnedRecognizerConfigStrings {
    fn to_c_config(&self, num_threads: i32) -> SherpaOnnxOfflineRecognizerConfig {
        let mut cfg: SherpaOnnxOfflineRecognizerConfig = unsafe { std::mem::zeroed() };
        cfg.feat_config.sample_rate = DEFAULT_SAMPLE_RATE as i32;
        cfg.feat_config.feature_dim = 80;
        cfg.model_config.whisper.encoder = self.encoder.as_ptr();
        cfg.model_config.whisper.decoder = self.decoder.as_ptr();
        cfg.model_config.whisper.language = self.language.as_ptr();
        cfg.model_config.whisper.task = self.task.as_ptr();
        cfg.model_config.whisper.tail_paddings = -1;
        cfg.model_config.tokens = self.tokens.as_ptr();
        cfg.model_config.num_threads = num_threads;
        cfg.model_config.debug = 0;
        cfg.model_config.provider = self.provider.as_ptr();
        cfg.decoding_method = self.decoding_method.as_ptr();
        cfg
    }
}

struct SherpaWhisperState {
    recognizer: Option<RawRecognizer>,
    active_strings: Option<OwnedRecognizerConfigStrings>,
    active_lang: String,
    provider: String,
    idle_timeout: Duration,
    idle_gen: u64,
    closed: bool,
}

struct SherpaWhisperInner {
    family: String,
    base_stt_dir: PathBuf,
    num_threads: i32,
    use_gpu: bool,
    provider_label: RwLock<String>,
    state: Mutex<SherpaWhisperState>,
}

/// Wraps `sherpa-onnx` `OfflineRecognizer` for local multilingual Whisper recognition.
#[derive(Clone)]
pub struct SherpaWhisperEngine {
    inner: Arc<SherpaWhisperInner>,
}

impl SherpaWhisperEngine {
    /// Initializes a local offline Whisper recognizer for legacy `sherpa-onnx` ONNX weights.
    pub fn new(family: &str, base_stt_dir: &Path, num_threads: i32, use_gpu: bool) -> Result<Self> {
        let threads = if num_threads <= 0 {
            smart_stt_threads(0, 0, false)
        } else {
            num_threads
        };
        let norm_family = normalize_model_family(family).to_string();
        let base_dir = if base_stt_dir.as_os_str().is_empty() {
            default_stt_model_dir()
        } else {
            base_stt_dir.to_path_buf()
        };

        let engine = Self {
            inner: Arc::new(SherpaWhisperInner {
                family: norm_family,
                base_stt_dir: base_dir,
                num_threads: threads,
                use_gpu,
                provider_label: RwLock::new(String::new()),
                state: Mutex::new(SherpaWhisperState {
                    recognizer: None,
                    active_strings: None,
                    active_lang: String::new(),
                    provider: String::new(),
                    idle_timeout: Duration::ZERO,
                    idle_gen: 0,
                    closed: false,
                }),
            }),
        };

        {
            let mut st = engine.inner.state.lock();
            engine.ensure_loaded_locked(&mut st, "")?;
        }
        Ok(engine)
    }

    fn ensure_loaded_locked(&self, st: &mut SherpaWhisperState, whisper_lang: &str) -> Result<()> {
        if st.closed {
            return Err(SttError::EngineClosed);
        }
        if let Some(ref rec) = st.recognizer {
            if st.active_lang != whisper_lang {
                if let Some(ref mut strings) = st.active_strings {
                    strings.language = CString::new(whisper_lang)
                        .unwrap_or_else(|_| CString::new("").expect("empty cstr"));
                    let cfg = strings.to_c_config(self.inner.num_threads);
                    unsafe { (rec.api.offline_recognizer_set_config)(rec.ptr, &cfg) };
                    st.active_lang = whisper_lang.to_string();
                }
            }
            return Ok(());
        }

        let api = load_sherpa_stt_api()?;
        let use_cuda = self.inner.use_gpu && cfg!(target_os = "linux");
        let mut wf = resolve_whisper_files(&self.inner.base_stt_dir, &self.inner.family, use_cuda)?;
        let mut provider = if use_cuda { "cuda" } else { "cpu" };

        let make_strings = |enc: &Path, dec: &Path, tok: &Path, prov: &str, lang: &str| {
            OwnedRecognizerConfigStrings {
                encoder: CString::new(enc.to_string_lossy().as_bytes())
                    .unwrap_or_else(|_| CString::new("").expect("cstr")),
                decoder: CString::new(dec.to_string_lossy().as_bytes())
                    .unwrap_or_else(|_| CString::new("").expect("cstr")),
                tokens: CString::new(tok.to_string_lossy().as_bytes())
                    .unwrap_or_else(|_| CString::new("").expect("cstr")),
                language: CString::new(lang).unwrap_or_else(|_| CString::new("").expect("cstr")),
                task: CString::new("transcribe").expect("cstr"),
                provider: CString::new(prov).expect("cstr"),
                decoding_method: CString::new("greedy_search").expect("cstr"),
            }
        };

        let mut strings = make_strings(
            &wf.encoder_path,
            &wf.decoder_path,
            &wf.tokens_path,
            provider,
            whisper_lang,
        );
        let mut cfg = strings.to_c_config(self.inner.num_threads);
        let mut ptr = unsafe { (api.create_offline_recognizer)(&cfg) };

        if ptr.is_null() && provider == "cuda" {
            info!(
                family = %self.inner.family,
                "[STT] Whisper CUDA provider unavailable; falling back to CPU INT8"
            );
            if let Ok(cpu_wf) =
                resolve_whisper_files(&self.inner.base_stt_dir, &self.inner.family, false)
            {
                provider = "cpu";
                wf = cpu_wf;
                strings = make_strings(
                    &wf.encoder_path,
                    &wf.decoder_path,
                    &wf.tokens_path,
                    provider,
                    whisper_lang,
                );
                cfg = strings.to_c_config(self.inner.num_threads);
                ptr = unsafe { (api.create_offline_recognizer)(&cfg) };
            }
        }

        if ptr.is_null() {
            return Err(SttError::ModelNotFound(format!(
                "initialize sherpa-onnx OfflineRecognizer ({}) from {}",
                self.inner.family,
                self.inner.base_stt_dir.display()
            )));
        }

        st.recognizer = Some(RawRecognizer { ptr, api });
        st.active_strings = Some(strings);
        st.active_lang = whisper_lang.to_string();
        st.provider = if provider == "cuda" {
            "cuda-onnx".to_string()
        } else {
            format!("cpu-onnx ({} threads)", self.inner.num_threads)
        };
        *self.inner.provider_label.write() = st.provider.clone();
        tc_tts::reclaim_os_memory();
        Ok(())
    }

    fn reset_idle_timer_locked(&self, st: &mut SherpaWhisperState) {
        st.idle_gen = st.idle_gen.wrapping_add(1);
        let my_gen = st.idle_gen;
        let timeout = st.idle_timeout;
        if timeout.is_zero() || st.closed || st.recognizer.is_none() {
            return;
        }
        let weak = Arc::downgrade(&self.inner);
        if let Ok(handle) = tokio::runtime::Handle::try_current() {
            handle.spawn(async move {
                tokio::time::sleep(timeout).await;
                let Some(inner) = weak.upgrade() else {
                    return;
                };
                let mut guard = inner.state.lock();
                if guard.closed || guard.idle_gen != my_gen || guard.recognizer.is_none() {
                    return;
                }
                info!(
                    family = %inner.family,
                    timeout = ?guard.idle_timeout,
                    "[STT] Unloading idle Whisper engine to reclaim RAM..."
                );
                guard.recognizer = None;
                guard.active_strings = None;
                drop(guard);
                tc_tts::reclaim_os_memory();
            });
        }
    }

    /// Synchronous transcription helper.
    pub fn transcribe_sync(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> Result<Transcript> {
        if samples.is_empty() {
            return Ok(Transcript::default());
        }
        let sr = if sample_rate == 0 {
            DEFAULT_SAMPLE_RATE
        } else {
            sample_rate
        };
        let norm_spoken = normalize_spoken_language_list(spoken_langs, &[] as &[&str]);
        let whisper_lang_hint = if norm_spoken.len() == 1 {
            norm_spoken[0].as_str()
        } else {
            ""
        };

        let start = Instant::now();
        let (raw_text, raw_lang, raw_tokens, active_provider) = {
            let mut st = self.inner.state.lock();
            if st.closed {
                return Err(SttError::EngineClosed);
            }
            self.ensure_loaded_locked(&mut st, whisper_lang_hint)?;
            let Some(ref rec) = st.recognizer else {
                return Err(SttError::EngineClosed);
            };
            let api = rec.api;
            let stream = unsafe { (api.create_offline_stream)(rec.ptr) };
            if stream.is_null() {
                self.reset_idle_timer_locked(&mut st);
                return Err(SttError::TranscribeFailed(
                    "failed to create offline stream".to_string(),
                ));
            }
            unsafe {
                (api.accept_waveform_offline)(
                    stream,
                    sr as i32,
                    samples.as_ptr(),
                    samples.len() as i32,
                );
                (api.decode_offline_stream)(rec.ptr, stream);
                let res_ptr = (api.get_offline_stream_result)(stream);
                let extracted = if res_ptr.is_null() {
                    None
                } else {
                    let res = &*res_ptr;
                    let text = if res.text.is_null() {
                        String::new()
                    } else {
                        CStr::from_ptr(res.text)
                            .to_string_lossy()
                            .trim()
                            .to_string()
                    };
                    let lang = if res.lang.is_null() {
                        String::new()
                    } else {
                        CStr::from_ptr(res.lang)
                            .to_string_lossy()
                            .trim()
                            .to_string()
                    };
                    let mut toks = Vec::new();
                    if !res.tokens_arr.is_null() && res.count > 0 {
                        let n = (res.count as usize).min(4);
                        for i in 0..n {
                            let tp = *res.tokens_arr.add(i);
                            if !tp.is_null() {
                                toks.push(CStr::from_ptr(tp).to_string_lossy().trim().to_string());
                            }
                        }
                    }
                    (api.destroy_offline_recognizer_result)(res_ptr);
                    Some((text, lang, toks))
                };
                (api.destroy_offline_stream)(stream);
                self.reset_idle_timer_locked(&mut st);
                match extracted {
                    Some((t, l, toks)) => (t, l, toks, st.provider.clone()),
                    None => (
                        String::new(),
                        String::new(),
                        Vec::new(),
                        st.provider.clone(),
                    ),
                }
            }
        };

        let latency = start.elapsed();
        let audio_duration = Duration::from_secs_f64(samples.len() as f64 / sr as f64);

        if raw_text.is_empty() {
            return Ok(Transcript {
                audio_duration,
                latency,
                ..Default::default()
            });
        }

        let Some(cleaned) = clean_transcript(&raw_text) else {
            info!(
                family = %self.inner.family,
                provider = %active_provider,
                audio_ms = audio_duration.as_millis(),
                decode_ms = latency.as_millis(),
                chars = raw_text.chars().count(),
                "[STT] Filtered Whisper transcript"
            );
            return Ok(Transcript {
                raw_text,
                audio_duration,
                latency,
                ..Default::default()
            });
        };

        let mut lang_hint = raw_lang.clone();
        if lang_hint.is_empty() {
            for tok in raw_tokens {
                if tok.starts_with("<|") && tok.ends_with("|>") {
                    let cand = normalize_spoken_lang(&tok);
                    if !cand.is_empty() {
                        lang_hint = cand.to_string();
                        break;
                    }
                }
            }
        }

        let resolved_lang = resolve_spoken_lang(&lang_hint, &cleaned, &norm_spoken);
        info!(
            family = %self.inner.family,
            provider = %active_provider,
            audio_ms = audio_duration.as_millis(),
            decode_ms = latency.as_millis(),
            raw_lang = %raw_lang,
            resolved = %resolved_lang,
            chars = cleaned.chars().count(),
            "[STT] Whisper decoded"
        );

        Ok(Transcript {
            text: cleaned,
            raw_text,
            detected_lang: resolved_lang,
            audio_duration,
            latency,
        })
    }
}

#[async_trait]
impl Engine for SherpaWhisperEngine {
    async fn transcribe(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> Result<Transcript> {
        let eng = self.clone();
        let pcm = samples.to_vec();
        let langs = spoken_langs.to_vec();
        tokio::task::spawn_blocking(move || eng.transcribe_sync(&pcm, sample_rate, &langs))
            .await
            .map_err(|e| SttError::Other(format!("sherpa transcribe task join: {e}")))?
    }

    fn model_family(&self) -> &str {
        &self.inner.family
    }

    fn provider(&self) -> String {
        self.inner.provider_label.read().clone()
    }

    fn set_idle_timeout(&self, d: Duration) {
        let mut st = self.inner.state.lock();
        st.idle_timeout = d;
        self.reset_idle_timer_locked(&mut st);
    }

    fn close(&self) -> Result<()> {
        let mut st = self.inner.state.lock();
        if st.closed {
            return Ok(());
        }
        st.closed = true;
        st.idle_gen = st.idle_gen.wrapping_add(1);
        st.recognizer = None;
        st.active_strings = None;
        drop(st);
        tc_tts::reclaim_os_memory();
        Ok(())
    }
}

// ============================================================================
// SherpaSegmenter
// ============================================================================

struct RawVad {
    ptr: *const c_void,
    api: &'static SherpaSttApi,
}

unsafe impl Send for RawVad {}

impl Drop for RawVad {
    fn drop(&mut self) {
        if !self.ptr.is_null() {
            unsafe { (self.api.destroy_vad)(self.ptr) };
            self.ptr = ptr::null();
        }
    }
}

enum VadCmd {
    Samples(Vec<f32>),
    Flush(std::sync::mpsc::SyncSender<()>),
    Reset(std::sync::mpsc::SyncSender<()>),
    Stop,
}

/// Runs Silero VAD on a dedicated background thread so real-time audio callbacks never block.
pub struct SherpaSegmenter {
    cmd_tx: SyncSender<VadCmd>,
    worker: Mutex<Option<JoinHandle<()>>>,
    speaking: Arc<AtomicBool>,
    closed: AtomicBool,
}

impl SherpaSegmenter {
    /// Creates and starts a background Silero VAD segmenter worker.
    pub fn new(mut cfg: SegmenterConfig) -> Result<Self> {
        let api = load_sherpa_stt_api()?;
        if cfg.vad_model_path.trim().is_empty() {
            cfg.vad_model_path = vad_model_path(Path::new("")).to_string_lossy().to_string();
        }
        if !file_exists_non_empty(Path::new(&cfg.vad_model_path)) {
            return Err(SttError::ModelNotFound(format!(
                "missing silero_vad.onnx at {}",
                cfg.vad_model_path
            )));
        }
        if cfg.sample_rate == 0 {
            cfg.sample_rate = DEFAULT_SAMPLE_RATE;
        }
        if cfg.threshold <= 0.05 || cfg.threshold >= 0.99 {
            cfg.threshold = DEFAULT_VAD_THRESHOLD;
        }
        if cfg.min_silence_ms <= 0 {
            cfg.min_silence_ms = DEFAULT_MIN_SILENCE_MS;
        }
        if cfg.min_speech_ms <= 0 {
            cfg.min_speech_ms = DEFAULT_MIN_SPEECH_MS;
        }
        if cfg.pre_roll_ms <= 0 {
            cfg.pre_roll_ms = DEFAULT_PRE_ROLL_MS;
        }
        if cfg.max_speech_seconds <= 0 {
            cfg.max_speech_seconds = DEFAULT_MAX_SPEECH_SEC;
        }
        if cfg.num_threads <= 0 {
            cfg.num_threads = 1;
        }

        let win_size = if cfg.sample_rate == 8000 { 256 } else { 512 };
        let c_model = CString::new(cfg.vad_model_path.as_str())
            .map_err(|_| SttError::Other("invalid vad model path".to_string()))?;
        let c_provider = CString::new("cpu").expect("cstr");
        let mut vad_cfg: SherpaOnnxVadModelConfig = unsafe { std::mem::zeroed() };
        vad_cfg.silero_vad.model = c_model.as_ptr();
        vad_cfg.silero_vad.threshold = cfg.threshold;
        vad_cfg.silero_vad.min_silence_duration = cfg.min_silence_ms as f32 / 1000.0;
        vad_cfg.silero_vad.min_speech_duration = cfg.min_speech_ms as f32 / 1000.0;
        vad_cfg.silero_vad.window_size = win_size;
        vad_cfg.silero_vad.max_speech_duration = cfg.max_speech_seconds as f32;
        vad_cfg.sample_rate = cfg.sample_rate as i32;
        vad_cfg.num_threads = cfg.num_threads;
        vad_cfg.provider = c_provider.as_ptr();
        vad_cfg.debug = 0;

        let buf_seconds = (cfg.max_speech_seconds as f32 * 2.5).max(30.0);
        let vad_ptr = unsafe { (api.create_vad)(&vad_cfg, buf_seconds) };
        if vad_ptr.is_null() {
            return Err(SttError::ModelNotFound(format!(
                "initialize sherpa-onnx VoiceActivityDetector from {}",
                cfg.vad_model_path
            )));
        }

        let vad = RawVad { ptr: vad_ptr, api };
        let mut pre_roll =
            VadPreRollRing::new(cfg.sample_rate, cfg.pre_roll_ms, cfg.max_speech_seconds);
        let mut partial = cfg.on_partial.as_ref().map(|_| {
            PartialAccumulator::new(
                cfg.sample_rate,
                cfg.min_speech_ms,
                cfg.partial_interval_ms,
                cfg.max_speech_seconds,
            )
        });

        let (cmd_tx, cmd_rx) = sync_channel::<VadCmd>(256);
        let speaking = Arc::new(AtomicBool::new(false));
        let speaking_worker = speaking.clone();

        let worker = std::thread::Builder::new()
            .name("tc-silero-vad".to_string())
            .spawn(move || {
                let sync_and_drain = |vad: &RawVad,
                                      pre_roll: &mut VadPreRollRing,
                                      partial: &mut Option<PartialAccumulator>,
                                      chunk: Option<&[f32]>| {
                    let cur_speech = unsafe { (vad.api.vad_detected)(vad.ptr) != 0 };
                    if speaking_worker.swap(cur_speech, Ordering::SeqCst) != cur_speech {
                        if let Some(ref cb) = cfg.on_speech_state {
                            cb(cur_speech);
                        }
                    }
                    if let (Some(ref mut p), Some(ch)) = (partial.as_mut(), chunk) {
                        if !ch.is_empty() {
                            p.append_chunk(ch, cur_speech);
                        }
                    }

                    let mut emitted_final = false;
                    while unsafe { (vad.api.vad_empty)(vad.ptr) == 0 } {
                        let front = unsafe { (vad.api.vad_front)(vad.ptr) };
                        let seg_samples = if !front.is_null() {
                            let seg = unsafe { &*front };
                            let out = if !seg.samples.is_null() && seg.n > 0 {
                                let slice = unsafe {
                                    std::slice::from_raw_parts(seg.samples, seg.n as usize)
                                };
                                pre_roll.prepend_pre_roll(seg.start, slice)
                            } else {
                                Vec::new()
                            };
                            unsafe { (vad.api.destroy_speech_segment)(front) };
                            out
                        } else {
                            Vec::new()
                        };
                        unsafe { (vad.api.vad_pop)(vad.ptr) };
                        if !seg_samples.is_empty() {
                            emitted_final = true;
                            if let Some(ref cb) = cfg.on_segment {
                                cb(seg_samples);
                            }
                        }
                    }

                    let after_speech = unsafe { (vad.api.vad_detected)(vad.ptr) != 0 };
                    if speaking_worker.swap(after_speech, Ordering::SeqCst) != after_speech {
                        if let Some(ref cb) = cfg.on_speech_state {
                            cb(after_speech);
                        }
                    }
                    if let Some(ref mut p) = partial.as_mut() {
                        if let Some(snap) = p.finish_step(emitted_final, after_speech) {
                            if let Some(ref cb) = cfg.on_partial {
                                cb(snap);
                            }
                        }
                    }
                };

                while let Ok(cmd) = cmd_rx.recv() {
                    match cmd {
                        VadCmd::Samples(samples) => {
                            if !samples.is_empty() {
                                pre_roll.append_samples(&samples);
                                unsafe {
                                    (vad.api.vad_accept_waveform)(
                                        vad.ptr,
                                        samples.as_ptr(),
                                        samples.len() as i32,
                                    );
                                }
                                sync_and_drain(&vad, &mut pre_roll, &mut partial, Some(&samples));
                            }
                        }
                        VadCmd::Flush(done) => {
                            unsafe { (vad.api.vad_flush)(vad.ptr) };
                            sync_and_drain(&vad, &mut pre_roll, &mut partial, None);
                            if let Some(ref mut p) = partial {
                                p.reset(false);
                            }
                            let _ = done.send(());
                        }
                        VadCmd::Reset(done) => {
                            unsafe {
                                (vad.api.vad_clear)(vad.ptr);
                                (vad.api.vad_reset)(vad.ptr);
                            }
                            pre_roll.reset();
                            if let Some(ref mut p) = partial {
                                p.reset(true);
                            }
                            if speaking_worker.swap(false, Ordering::SeqCst) {
                                if let Some(ref cb) = cfg.on_speech_state {
                                    cb(false);
                                }
                            }
                            let _ = done.send(());
                        }
                        VadCmd::Stop => break,
                    }
                }
                drop(vad);
            })
            .map_err(|e| SttError::Other(format!("spawn vad thread: {e}")))?;

        Ok(Self {
            cmd_tx,
            worker: Mutex::new(Some(worker)),
            speaking,
            closed: AtomicBool::new(false),
        })
    }
}

impl Segmenter for SherpaSegmenter {
    fn feed_samples(&self, samples: &[f32]) {
        if self.closed.load(Ordering::SeqCst) || samples.is_empty() {
            return;
        }
        let _ = self.cmd_tx.try_send(VadCmd::Samples(samples.to_vec()));
    }

    fn flush(&self) {
        if self.closed.load(Ordering::SeqCst) {
            return;
        }
        let (tx, rx) = sync_channel(1);
        if self.cmd_tx.send(VadCmd::Flush(tx)).is_ok() {
            let _ = rx.recv();
        }
    }

    fn reset(&self) {
        if self.closed.load(Ordering::SeqCst) {
            return;
        }
        let (tx, rx) = sync_channel(1);
        if self.cmd_tx.send(VadCmd::Reset(tx)).is_ok() {
            let _ = rx.recv();
        }
    }

    fn is_speech(&self) -> bool {
        self.speaking.load(Ordering::SeqCst)
    }

    fn close(&self) -> Result<()> {
        if self.closed.swap(true, Ordering::SeqCst) {
            return Ok(());
        }
        let _ = self.cmd_tx.send(VadCmd::Stop);
        if let Some(handle) = self.worker.lock().take() {
            let _ = handle.join();
        }
        Ok(())
    }
}

impl Drop for SherpaSegmenter {
    fn drop(&mut self) {
        let _ = self.close();
    }
}
