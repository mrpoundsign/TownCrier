//! Subprocess runner for `towncrier-whisper` (quantized GGML Whisper on Vulkan
//! dGPU/iGPU or CPU) over binary stdio pipes, plus [`new_best_engine`].
//!
//! Ported from Go `pkg/stt/whisper_cpp.go`.

use std::io::{self, Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, ChildStdout, Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use async_trait::async_trait;
use parking_lot::{Mutex, RwLock};
use serde::Deserialize;
use tracing::{info, warn};

use crate::devices::{
    configure_subprocess, enumerate_gpu_devices, normalize_compute_device,
    resolve_helper_binary_path, select_gpu_device, smart_stt_threads, COMPUTE_DEVICE_CPU,
};
use crate::engine::{
    normalize_model_family, normalize_spoken_language_list, Engine, TranscribeOptions, Transcript,
    DEFAULT_SAMPLE_RATE,
};
use crate::error::{Result, SttError};
use crate::filter::{clean_transcript, resolve_spoken_lang};
use crate::model_manager::{
    default_stt_model_dir, file_exists_non_empty, ggml_model_path, is_ggml_model_installed,
    is_sherpa_model_installed,
};
use crate::prompt::sanitize_prompt;
use crate::sherpa_whisper::SherpaWhisperEngine;

pub const WHISPER_HELPER_MAGIC: u32 = 0x5443_5753; // "TCWS"
pub const WHISPER_HELPER_MAGIC_V2: u32 = 0x5443_5732; // "TCW2"
const MAX_HELPER_JSON_BYTES: u32 = 4 << 20;

#[derive(Debug, Clone, Default, Deserialize)]
struct HelperFrameResponse {
    #[serde(default)]
    ok: bool,
    #[serde(default)]
    #[allow(dead_code)]
    ready: bool,
    #[serde(default)]
    prompt_v2: bool,
    #[serde(default)]
    provider: String,
    #[serde(default)]
    text: String,
    #[serde(default)]
    lang: String,
    #[serde(default)]
    decode_ms: i64,
    #[serde(default)]
    error: String,
}

struct ProcessHandles {
    child: Option<Child>,
    stdin: Option<ChildStdin>,
    stdout: Option<ChildStdout>,
}

struct WhisperState {
    provider: String,
    supports_prompt_v2: bool,
    idle_timeout: Duration,
    idle_gen: u64,
}

struct WhisperInner {
    family: String,
    base_stt_dir: PathBuf,
    helper_path: PathBuf,
    compute_device: String,
    num_threads: i32,
    closed: AtomicBool,
    provider_label: RwLock<String>,
    op_mu: Mutex<()>,
    proc_mu: Mutex<ProcessHandles>,
    state: Mutex<WhisperState>,
}

/// Runs quantized GGML Whisper models on Vulkan GPUs/iGPUs or CPU via the bundled
/// `towncrier-whisper` helper process over binary stdio pipes.
#[derive(Clone)]
pub struct WhisperCppEngine {
    inner: Arc<WhisperInner>,
}

/// Creates the optimal offline Whisper [`Engine`] for installed model files and hardware preferences.
pub fn new_best_engine(
    family: &str,
    base_stt_dir: &Path,
    num_threads: i32,
    compute_device: &str,
) -> Result<Arc<dyn Engine>> {
    let norm_family = normalize_model_family(family);
    let base_dir = if base_stt_dir.as_os_str().is_empty() {
        default_stt_model_dir()
    } else {
        base_stt_dir.to_path_buf()
    };
    let norm_dev = normalize_compute_device(compute_device);

    if norm_dev == COMPUTE_DEVICE_CPU && is_sherpa_model_installed(&base_dir, norm_family) {
        let cpu_threads = smart_stt_threads(num_threads, 0, false);
        if let Ok(eng) = SherpaWhisperEngine::new(norm_family, &base_dir, cpu_threads, false) {
            return Ok(Arc::new(eng));
        }
    }

    if is_ggml_model_installed(&base_dir, norm_family) {
        match resolve_helper_binary_path() {
            Ok(helper_path) => match WhisperCppEngine::new(
                norm_family,
                &base_dir,
                Some(&helper_path),
                num_threads,
                &norm_dev,
            ) {
                Ok(eng) => return Ok(Arc::new(eng)),
                Err(w_err) => {
                    warn!(
                        family = norm_family,
                        device = %norm_dev,
                        err = %w_err,
                        "[STT] WhisperCppEngine failed to start; checking ONNX fallback..."
                    );
                    if !is_sherpa_model_installed(&base_dir, norm_family) {
                        return Err(w_err);
                    }
                }
            },
            Err(err) => {
                if !is_sherpa_model_installed(&base_dir, norm_family) {
                    return Err(SttError::Other(format!(
                        "locate whisper Vulkan/CPU engine: {err}"
                    )));
                }
            }
        }
    }

    let cpu_threads = smart_stt_threads(num_threads, 0, false);
    Ok(Arc::new(SherpaWhisperEngine::new(
        norm_family,
        &base_dir,
        cpu_threads,
        false,
    )?))
}

impl WhisperCppEngine {
    /// Initializes a `WhisperCppEngine` backed by `towncrier-whisper`.
    pub fn new(
        family: &str,
        base_stt_dir: &Path,
        helper_path: Option<&Path>,
        num_threads: i32,
        compute_device: &str,
    ) -> Result<Self> {
        let norm_family = normalize_model_family(family).to_string();
        let base_dir = if base_stt_dir.as_os_str().is_empty() {
            default_stt_model_dir()
        } else {
            base_stt_dir.to_path_buf()
        };
        let resolved_helper = match helper_path {
            Some(p) if !p.as_os_str().is_empty() => p.to_path_buf(),
            _ => resolve_helper_binary_path()?,
        };
        let model_path = ggml_model_path(&base_dir, &norm_family)?;
        if !file_exists_non_empty(&model_path) {
            return Err(SttError::ModelNotFound(format!(
                "missing GGML Whisper model for {norm_family} in {}",
                base_dir.display()
            )));
        }

        let eng = Self {
            inner: Arc::new(WhisperInner {
                family: norm_family,
                base_stt_dir: base_dir,
                helper_path: resolved_helper,
                compute_device: normalize_compute_device(compute_device),
                num_threads,
                closed: AtomicBool::new(false),
                provider_label: RwLock::new(String::new()),
                op_mu: Mutex::new(()),
                proc_mu: Mutex::new(ProcessHandles {
                    child: None,
                    stdin: None,
                    stdout: None,
                }),
                state: Mutex::new(WhisperState {
                    provider: String::new(),
                    supports_prompt_v2: false,
                    idle_timeout: Duration::ZERO,
                    idle_gen: 0,
                }),
            }),
        };

        {
            let _op = eng.inner.op_mu.lock();
            eng.ensure_process_locked(false)?;
        }
        Ok(eng)
    }

    #[cfg(test)]
    pub(crate) fn new_for_test(
        family: &str,
        compute_device: &str,
        provider: &str,
        idle_timeout: Duration,
    ) -> Self {
        Self {
            inner: Arc::new(WhisperInner {
                family: family.to_string(),
                base_stt_dir: PathBuf::new(),
                helper_path: PathBuf::new(),
                compute_device: compute_device.to_string(),
                num_threads: 0,
                closed: AtomicBool::new(false),
                provider_label: RwLock::new(provider.to_string()),
                op_mu: Mutex::new(()),
                proc_mu: Mutex::new(ProcessHandles {
                    child: None,
                    stdin: None,
                    stdout: None,
                }),
                state: Mutex::new(WhisperState {
                    provider: provider.to_string(),
                    supports_prompt_v2: false,
                    idle_timeout,
                    idle_gen: 0,
                }),
            }),
        }
    }

    #[cfg(test)]
    pub(crate) fn reset_idle_timer_if_open(&self) {
        let _op = self.inner.op_mu.lock();
        if !self.inner.closed.load(Ordering::SeqCst) {
            self.reset_idle_timer_locked();
        }
    }

    fn ensure_process_locked(&self, force_cpu: bool) -> Result<()> {
        if self.inner.closed.load(Ordering::SeqCst) {
            return Err(SttError::EngineClosed);
        }
        {
            let ph = self.inner.proc_mu.lock();
            if ph.child.is_some() && ph.stdin.is_some() && ph.stdout.is_some() {
                return Ok(());
            }
        }

        let model_path = ggml_model_path(&self.inner.base_stt_dir, &self.inner.family)?;
        if !file_exists_non_empty(&model_path) {
            return Err(SttError::ModelNotFound(format!(
                "missing GGML Whisper model at {}",
                model_path.display()
            )));
        }

        let mut chosen_gpu = None;
        if !force_cpu && self.inner.compute_device != COMPUTE_DEVICE_CPU {
            if let Ok(devs) = enumerate_gpu_devices() {
                if !devs.is_empty() {
                    chosen_gpu = select_gpu_device(&self.inner.compute_device, &devs);
                }
            }
        }
        let use_gpu = chosen_gpu.is_some();
        let eff_threads = smart_stt_threads(self.inner.num_threads, 0, use_gpu);

        let mut cmd = Command::new(&self.inner.helper_path);
        cmd.arg("--model")
            .arg(&model_path)
            .arg("--threads")
            .arg(eff_threads.to_string())
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped());

        cmd.env_remove("GGML_VK_VISIBLE_DEVICES");
        match chosen_gpu {
            None => {
                cmd.arg("--no-gpu");
            }
            Some(ref gpu) if gpu.vk_index >= 0 => {
                // Pin Vulkan visibility exclusively to the selected adapter so iGPU mode
                // never touches discrete gaming GPUs.
                cmd.env("GGML_VK_VISIBLE_DEVICES", gpu.vk_index.to_string());
                cmd.arg("--gpu-device").arg("0");
            }
            Some(ref gpu) => {
                cmd.arg("--gpu-device").arg(gpu.gpu_index.to_string());
            }
        }
        configure_subprocess(&mut cmd);

        let mut child = cmd
            .spawn()
            .map_err(|e| SttError::Other(format!("start whisper helper: {e}")))?;

        let stdin = child
            .stdin
            .take()
            .ok_or_else(|| SttError::Other("open whisper helper stdin failed".to_string()))?;
        let mut stdout = child
            .stdout
            .take()
            .ok_or_else(|| SttError::Other("open whisper helper stdout failed".to_string()))?;

        let (tx, rx) = std::sync::mpsc::sync_channel(1);
        std::thread::spawn(move || {
            let res = read_helper_json_frame(&mut stdout);
            let _ = tx.send((stdout, res));
        });

        let wait_res = rx.recv_timeout(Duration::from_secs(25));
        match wait_res {
            Ok((stdout, Ok(resp))) if resp.ok => {
                {
                    let mut ph = self.inner.proc_mu.lock();
                    if self.inner.closed.load(Ordering::SeqCst) {
                        drop(ph);
                        let _ = child.kill();
                        let _ = child.wait();
                        return Err(SttError::EngineClosed);
                    }
                    ph.child = Some(child);
                    ph.stdin = Some(stdin);
                    ph.stdout = Some(stdout);
                }

                let mut prov = resp.provider.trim().to_string();
                if prov.is_empty() {
                    prov = "cpu".to_string();
                }
                if prov == "cpu" {
                    prov = format!("cpu ({eff_threads} threads)");
                }
                let mut st = self.inner.state.lock();
                st.provider = prov.clone();
                st.supports_prompt_v2 = resp.prompt_v2;
                *self.inner.provider_label.write() = prov;
                Ok(())
            }
            Ok((_stdout, read_res)) => {
                let _ = stdin;
                let _ = child.kill();
                let _ = child.wait();
                let stderr_text = child
                    .stderr
                    .take()
                    .map(|mut s| {
                        let mut buf = String::new();
                        let _ = s.read_to_string(&mut buf);
                        buf.trim().to_string()
                    })
                    .unwrap_or_default();
                let err_detail = match read_res {
                    Ok(r) if !r.error.is_empty() => r.error,
                    Ok(_) => "helper reported ok=false".to_string(),
                    Err(e) => e.to_string(),
                };
                if use_gpu && !force_cpu {
                    warn!(
                        err = %err_detail,
                        stderr = %stderr_text,
                        "[STT] Vulkan GPU helper init failed — retrying on CPU..."
                    );
                    return self.ensure_process_locked(true);
                }
                Err(SttError::Other(format!(
                    "whisper helper init error: {err_detail} (stderr: {stderr_text})"
                )))
            }
            Err(_) => {
                let _ = child.kill();
                let _ = child.wait();
                if use_gpu && !force_cpu {
                    warn!("[STT] Vulkan GPU shader/model init timed out — falling back to CPU...");
                    return self.ensure_process_locked(true);
                }
                Err(SttError::Other(
                    "timed out initializing whisper helper".to_string(),
                ))
            }
        }
    }

    fn stop_process(&self) {
        let (stdin, stdout, mut child) = {
            let mut ph = self.inner.proc_mu.lock();
            (ph.stdin.take(), ph.stdout.take(), ph.child.take())
        };
        drop(stdin);
        drop(stdout);
        if let Some(ref mut c) = child {
            let deadline = Instant::now() + Duration::from_millis(500);
            loop {
                match c.try_wait() {
                    Ok(Some(_)) | Err(_) => return,
                    Ok(None) => {
                        if Instant::now() >= deadline {
                            let _ = c.kill();
                            let _ = c.wait();
                            return;
                        }
                        std::thread::sleep(Duration::from_millis(10));
                    }
                }
            }
        }
    }

    fn reset_idle_timer_locked(&self) {
        let (my_gen, timeout) = {
            let mut st = self.inner.state.lock();
            st.idle_gen = st.idle_gen.wrapping_add(1);
            (st.idle_gen, st.idle_timeout)
        };
        let has_cmd = self.inner.proc_mu.lock().child.is_some();
        if timeout.is_zero() || self.inner.closed.load(Ordering::SeqCst) || !has_cmd {
            return;
        }
        let eng = self.clone();
        if let Ok(handle) = tokio::runtime::Handle::try_current() {
            handle.spawn(async move {
                tokio::time::sleep(timeout).await;
                let _op = eng.inner.op_mu.lock();
                if eng.inner.closed.load(Ordering::SeqCst) {
                    return;
                }
                let st = eng.inner.state.lock();
                if st.idle_gen != my_gen {
                    return;
                }
                let prov = st.provider.clone();
                let dur = st.idle_timeout;
                drop(st);
                if eng.inner.proc_mu.lock().child.is_none() {
                    return;
                }
                info!(
                    family = %eng.inner.family,
                    provider = %prov,
                    timeout = ?dur,
                    "[STT] Unloading idle Whisper helper to free VRAM/RAM..."
                );
                eng.stop_process();
            });
        }
    }

    fn send_and_recv(
        &self,
        pcm16k: &[f32],
        lang: &str,
        prompt: &str,
        threads: i32,
        use_v2: bool,
    ) -> Result<HelperFrameResponse> {
        let (mut stdin, mut stdout) = {
            let mut ph = self.inner.proc_mu.lock();
            match (ph.stdin.take(), ph.stdout.take()) {
                (Some(i), Some(o)) => (i, o),
                _ => return Err(SttError::EngineClosed),
            }
        };

        let write_res = write_transcribe_request(&mut stdin, pcm16k, lang, prompt, threads, use_v2);
        if let Err(e) = write_res {
            drop(stdin);
            drop(stdout);
            self.stop_process();
            return Err(e.into());
        }

        let resp_res = read_helper_json_frame(&mut stdout);
        match resp_res {
            Ok(resp) => {
                let mut ph = self.inner.proc_mu.lock();
                if !self.inner.closed.load(Ordering::SeqCst) && ph.child.is_some() {
                    ph.stdin = Some(stdin);
                    ph.stdout = Some(stdout);
                }
                Ok(resp)
            }
            Err(e) => {
                drop(stdin);
                drop(stdout);
                self.stop_process();
                Err(e.into())
            }
        }
    }

    /// Synchronous transcription with optional stateless per-request prompt.
    pub fn transcribe_with_options_sync(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        opts: &TranscribeOptions,
    ) -> Result<Transcript> {
        if samples.is_empty() {
            return Ok(Transcript::default());
        }
        let sr = if sample_rate == 0 {
            DEFAULT_SAMPLE_RATE
        } else {
            sample_rate
        };
        let audio_duration = Duration::from_secs_f64(samples.len() as f64 / sr as f64);
        let pcm16k = resample_linear_mono(samples, sr, DEFAULT_SAMPLE_RATE);
        if pcm16k.is_empty() {
            return Ok(Transcript::default());
        }

        let norm_spoken = normalize_spoken_language_list(spoken_langs, &[] as &[&str]);
        let whisper_lang_hint = if norm_spoken.len() == 1 {
            norm_spoken[0].as_str()
        } else {
            "auto"
        };
        let prompt = sanitize_prompt(&opts.prompt);

        let start = Instant::now();
        let (resp, active_prov) = {
            let _op = self.inner.op_mu.lock();
            if self.inner.closed.load(Ordering::SeqCst) {
                return Err(SttError::EngineClosed);
            }
            self.ensure_process_locked(false)?;

            let (prov, use_v2) = {
                let st = self.inner.state.lock();
                (st.provider.clone(), st.supports_prompt_v2)
            };
            let using_gpu = prov.to_ascii_lowercase().starts_with("vulkan:");
            let eff_threads = smart_stt_threads(self.inner.num_threads, 0, using_gpu);

            let mut res =
                self.send_and_recv(&pcm16k, whisper_lang_hint, &prompt, eff_threads, use_v2);
            if res.is_err() && using_gpu && !self.inner.closed.load(Ordering::SeqCst) {
                warn!("[STT] Vulkan decode error; restarting Whisper helper on CPU...");
                self.stop_process();
                if self.ensure_process_locked(true).is_ok() {
                    let cpu_threads = smart_stt_threads(self.inner.num_threads, 0, false);
                    let use_v2_cpu = self.inner.state.lock().supports_prompt_v2;
                    res = self.send_and_recv(
                        &pcm16k,
                        whisper_lang_hint,
                        &prompt,
                        cpu_threads,
                        use_v2_cpu,
                    );
                }
            }
            let active_prov = self.inner.state.lock().provider.clone();
            self.reset_idle_timer_locked();
            (res, active_prov)
        };

        let resp = resp.map_err(|e| SttError::TranscribeFailed(e.to_string()))?;
        if !resp.ok {
            return Err(SttError::TranscribeFailed(resp.error));
        }

        let mut latency = start.elapsed();
        if resp.decode_ms > 0 {
            let dec_dur = Duration::from_millis(resp.decode_ms as u64);
            if dec_dur > latency {
                latency = dec_dur;
            }
        }

        let raw_text = resp.text.trim().to_string();
        let Some(cleaned) = clean_transcript(&raw_text) else {
            if !raw_text.is_empty() {
                info!(
                    family = %self.inner.family,
                    provider = %active_prov,
                    audio_ms = audio_duration.as_millis(),
                    decode_ms = latency.as_millis(),
                    chars = raw_text.chars().count(),
                    "[STT] Filtered WhisperCpp transcript"
                );
            }
            return Ok(Transcript {
                raw_text,
                audio_duration,
                latency,
                ..Default::default()
            });
        };

        let resolved_lang = resolve_spoken_lang(resp.lang.trim(), &cleaned, &norm_spoken);
        // Redact transcript text from logs (log metadata only).
        info!(
            family = %self.inner.family,
            provider = %active_prov,
            audio_ms = audio_duration.as_millis(),
            decode_ms = latency.as_millis(),
            raw_lang = %resp.lang,
            resolved = %resolved_lang,
            chars = cleaned.chars().count(),
            "[STT] WhisperCpp decoded"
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
impl Engine for WhisperCppEngine {
    async fn transcribe(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> Result<Transcript> {
        self.transcribe_with_options(
            samples,
            sample_rate,
            spoken_langs,
            &TranscribeOptions::default(),
        )
        .await
    }

    async fn transcribe_with_options(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        opts: &TranscribeOptions,
    ) -> Result<Transcript> {
        let eng = self.clone();
        let pcm = samples.to_vec();
        let langs = spoken_langs.to_vec();
        let opts_owned = opts.clone();
        tokio::task::spawn_blocking(move || {
            eng.transcribe_with_options_sync(&pcm, sample_rate, &langs, &opts_owned)
        })
        .await
        .map_err(|e| SttError::Other(format!("whisper_cpp transcribe task join: {e}")))?
    }

    fn model_family(&self) -> &str {
        &self.inner.family
    }

    fn provider(&self) -> String {
        self.inner.provider_label.read().clone()
    }

    fn set_idle_timeout(&self, d: Duration) {
        let _op = self.inner.op_mu.lock();
        self.inner.state.lock().idle_timeout = d;
        self.reset_idle_timer_locked();
    }

    fn close(&self) -> Result<()> {
        if self.inner.closed.swap(true, Ordering::SeqCst) {
            return Ok(());
        }
        // Terminate child process immediately without waiting on op_mu so any in-flight read unblocks.
        self.stop_process();
        let _op = self.inner.op_mu.lock();
        let mut st = self.inner.state.lock();
        st.idle_gen = st.idle_gen.wrapping_add(1);
        Ok(())
    }
}

fn read_helper_json_frame<R: Read>(r: &mut R) -> io::Result<HelperFrameResponse> {
    let mut len_buf = [0u8; 4];
    r.read_exact(&mut len_buf)?;
    let frame_len = u32::from_le_bytes(len_buf);
    if frame_len == 0 || frame_len > MAX_HELPER_JSON_BYTES {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            format!("invalid helper frame length {frame_len}"),
        ));
    }
    let mut buf = vec![0u8; frame_len as usize];
    r.read_exact(&mut buf)?;
    serde_json::from_slice(&buf).map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e))
}

fn write_transcribe_request<W: Write>(
    w: &mut W,
    samples: &[f32],
    lang: &str,
    prompt: &str,
    threads: i32,
    use_v2: bool,
) -> io::Result<()> {
    let lang_bytes = lang.as_bytes();
    if use_v2 && !prompt.is_empty() {
        let prompt_bytes = prompt.as_bytes();
        let mut hdr = Vec::with_capacity(20 + lang_bytes.len() + prompt_bytes.len());
        hdr.extend_from_slice(&WHISPER_HELPER_MAGIC_V2.to_le_bytes());
        hdr.extend_from_slice(&(samples.len() as u32).to_le_bytes());
        hdr.extend_from_slice(&(lang_bytes.len() as u32).to_le_bytes());
        hdr.extend_from_slice(&(threads as u32).to_le_bytes());
        hdr.extend_from_slice(&(prompt_bytes.len() as u32).to_le_bytes());
        hdr.extend_from_slice(lang_bytes);
        hdr.extend_from_slice(prompt_bytes);
        w.write_all(&hdr)?;
    } else {
        let mut hdr = Vec::with_capacity(16 + lang_bytes.len());
        hdr.extend_from_slice(&WHISPER_HELPER_MAGIC.to_le_bytes());
        hdr.extend_from_slice(&(samples.len() as u32).to_le_bytes());
        hdr.extend_from_slice(&(lang_bytes.len() as u32).to_le_bytes());
        hdr.extend_from_slice(&(threads as u32).to_le_bytes());
        hdr.extend_from_slice(lang_bytes);
        w.write_all(&hdr)?;
    }

    let mut pcm_bytes = Vec::with_capacity(samples.len() * 4);
    for &s in samples {
        pcm_bytes.extend_from_slice(&s.to_le_bytes());
    }
    w.write_all(&pcm_bytes)?;
    w.flush()
}

fn resample_linear_mono(samples: &[f32], src_rate: u32, dst_rate: u32) -> Vec<f32> {
    if src_rate == 0 || dst_rate == 0 || src_rate == dst_rate || samples.is_empty() {
        return samples.to_vec();
    }
    let out_len = (samples.len() as u64 * dst_rate as u64 / src_rate as u64) as usize;
    if out_len == 0 {
        return Vec::new();
    }
    let mut out = Vec::with_capacity(out_len);
    let ratio = src_rate as f64 / dst_rate as f64;
    let last = samples.len() - 1;
    for i in 0..out_len {
        let pos = i as f64 * ratio;
        let idx = pos as usize;
        if idx >= last {
            out.push(samples[last]);
            continue;
        }
        let frac = (pos - idx as f64) as f32;
        out.push(samples[idx] * (1.0 - frac) + samples[idx + 1] * frac);
    }
    out
}
