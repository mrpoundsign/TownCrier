//! Local hardware probing, compute mode normalization, and runtime GPU provider detection.
//!
//! Ported from Go `pkg/tts/hardware.go`, `hardware_*.go`, `provider_*.go`, `mem_*.go`.

use std::io::Read;
#[cfg(target_os = "linux")]
use std::path::Path;
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use once_cell::sync::Lazy;
use parking_lot::Mutex;

/// Compute mode constants for local Kokoro synthesis.
pub const COMPUTE_MODE_GPU: &str = "gpu";
pub const COMPUTE_MODE_CPU_FAST: &str = "cpu_fast";
pub const COMPUTE_MODE_CPU_LOW_RAM: &str = "cpu_low_ram";

/// Canonicalizes a local Kokoro compute mode string, falling back to `legacy_use_gpu`
/// (`"gpu"` vs `"cpu_low_ram"`) when `mode` is empty or unknown.
pub fn normalize_compute_mode(mode: &str, legacy_use_gpu: bool) -> &'static str {
    match mode.trim().to_ascii_lowercase().as_str() {
        COMPUTE_MODE_GPU => COMPUTE_MODE_GPU,
        COMPUTE_MODE_CPU_FAST => COMPUTE_MODE_CPU_FAST,
        COMPUTE_MODE_CPU_LOW_RAM => COMPUTE_MODE_CPU_LOW_RAM,
        _ => {
            if legacy_use_gpu {
                COMPUTE_MODE_GPU
            } else {
                COMPUTE_MODE_CPU_LOW_RAM
            }
        }
    }
}

/// Describes the host machine's memory, CPU threads, GPU adapter, and active ONNX Runtime provider.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct LocalHardware {
    pub total_ram_mb: i32,
    pub cpu_threads: i32,
    pub gpu_name: String,
    pub vram_total_mb: i32,
    pub gpu_provider: String,
}

type HardwareProbeFn = Box<dyn Fn() -> LocalHardware + Send + Sync>;
type ProviderOverrideFn = Box<dyn Fn() -> String + Send + Sync>;

struct HardwareCache {
    cached: Option<LocalHardware>,
    cached_provider: Option<String>,
    probe_override: Option<HardwareProbeFn>,
    provider_override: Option<ProviderOverrideFn>,
}

static HW_CACHE: Lazy<Mutex<HardwareCache>> = Lazy::new(|| {
    Mutex::new(HardwareCache {
        cached: None,
        cached_provider: None,
        probe_override: None,
        provider_override: None,
    })
});

/// Installs a test override for [`detect_local_hardware`] (pass `None` to restore).
pub fn set_local_hardware_probe(f: Option<HardwareProbeFn>) {
    let mut guard = HW_CACHE.lock();
    guard.probe_override = f;
    guard.cached = None;
}

/// Installs a test override for [`detect_runtime_gpu_provider`] (pass `None` to restore).
pub fn set_runtime_gpu_provider_override(f: Option<ProviderOverrideFn>) {
    let mut guard = HW_CACHE.lock();
    guard.provider_override = f;
    guard.cached_provider = None;
}

/// Returns cached local hardware info without spawning subprocesses or loading GPU DLLs.
///
/// If a test probe override is installed, runs it immediately so unit tests stay deterministic.
pub fn cached_local_hardware() -> Option<LocalHardware> {
    let overridden = {
        let guard = HW_CACHE.lock();
        if let Some(ref f) = guard.probe_override {
            Some(f())
        } else {
            return guard.cached.clone();
        }
    };

    overridden.map(|mut hw| {
        if hw.cpu_threads <= 0 {
            hw.cpu_threads = num_cpu_threads();
        }
        if hw.gpu_provider.trim().is_empty() {
            hw.gpu_provider = detect_runtime_gpu_provider();
        }
        hw
    })
}

fn num_cpu_threads() -> i32 {
    std::thread::available_parallelism()
        .map(|n| n.get() as i32)
        .unwrap_or(4)
        .max(1)
}

/// Probes and caches the local machine's RAM, CPU thread count, discrete GPU name/VRAM,
/// and runtime GPU provider.
pub fn detect_local_hardware() -> LocalHardware {
    let overridden = {
        let guard = HW_CACHE.lock();
        if let Some(ref f) = guard.probe_override {
            Some(f())
        } else if let Some(ref cached) = guard.cached {
            return cached.clone();
        } else {
            None
        }
    };

    if let Some(mut hw) = overridden {
        if hw.cpu_threads <= 0 {
            hw.cpu_threads = num_cpu_threads();
        }
        if hw.gpu_provider.trim().is_empty() {
            hw.gpu_provider = detect_runtime_gpu_provider();
        }
        return hw;
    }

    let mut hw = if cfg!(test) {
        LocalHardware {
            cpu_threads: num_cpu_threads(),
            gpu_provider: detect_runtime_gpu_provider(),
            ..Default::default()
        }
    } else {
        let mut h = detect_os_local_hardware();
        if h.cpu_threads <= 0 {
            h.cpu_threads = num_cpu_threads();
        }
        h.gpu_provider = detect_runtime_gpu_provider();
        h
    };
    if hw.gpu_provider.trim().is_empty() {
        hw.gpu_provider = "cpu".to_string();
    }

    let mut guard = HW_CACHE.lock();
    if guard.probe_override.is_none() {
        guard.cached = Some(hw.clone());
    }
    hw
}

/// Parses `nvidia-smi --query-gpu=name,memory.total --format=csv,noheader,nounits`.
pub fn parse_nvidia_smi_csv(raw: &str) -> (String, i32) {
    for line in raw.lines() {
        let trimmed = line.trim();
        if trimmed.is_empty() {
            continue;
        }
        let mut parts = trimmed.split(',');
        let name = match parts.next() {
            Some(n) => n.trim().to_string(),
            None => continue,
        };
        let vram_raw = match parts.next() {
            Some(v) => v.trim(),
            None => continue,
        };
        let vram_mb = vram_raw.parse::<i32>().ok().filter(|&v| v > 0).unwrap_or(0);
        return (name, vram_mb);
    }
    (String::new(), 0)
}

/// Reports the best GPU execution provider supported by the loaded ONNX Runtime native
/// libraries on this host (`"cuda"`, `"directml"`, `"coreml"`, or `"cpu"`).
pub fn detect_runtime_gpu_provider() -> String {
    {
        let guard = HW_CACHE.lock();
        if let Some(ref f) = guard.provider_override {
            return f();
        }
        if let Some(ref cached) = guard.cached_provider {
            return cached.clone();
        }
    }
    let provider = detect_os_gpu_provider();
    let mut guard = HW_CACHE.lock();
    if guard.provider_override.is_none() {
        guard.cached_provider = Some(provider.clone());
    }
    provider
}

fn detect_os_gpu_provider() -> String {
    #[cfg(target_os = "windows")]
    {
        if let Ok(exe) = std::env::current_exe() {
            if let Some(exe_dir) = exe.parent() {
                let cuda_files = [
                    "onnxruntime_providers_cuda.dll",
                    "cudart64_12.dll",
                    "cublas64_12.dll",
                    "cudnn64_9.dll",
                ];
                let has_cuda = cuda_files.iter().all(|f| {
                    let p = exe_dir.join(f);
                    p.is_file() && p.metadata().map(|m| m.len() > 0).unwrap_or(false)
                });
                if has_cuda && crate::sherpa::probe_cuda_dlls(exe_dir) {
                    return "cuda".to_string();
                }
                if crate::sherpa::probe_directml_dlls(exe_dir) {
                    return "directml".to_string();
                }
            }
        }
        "cpu".to_string()
    }
    #[cfg(target_os = "linux")]
    {
        let mut candidates = Vec::new();
        if let Ok(exe) = std::env::current_exe() {
            if let Some(dir) = exe.parent() {
                candidates.push(dir.join("libonnxruntime_providers_cuda.so"));
            }
        }
        candidates.push(Path::new("/app/libonnxruntime_providers_cuda.so").to_path_buf());
        candidates.push(Path::new("/usr/local/lib/libonnxruntime_providers_cuda.so").to_path_buf());
        if candidates.iter().any(|p| p.is_file()) {
            "cuda".to_string()
        } else {
            "cpu".to_string()
        }
    }
    #[cfg(target_os = "macos")]
    {
        "coreml".to_string()
    }
    #[cfg(not(any(target_os = "windows", target_os = "linux", target_os = "macos")))]
    {
        "cpu".to_string()
    }
}

#[cfg(target_os = "linux")]
fn detect_total_system_ram_mb() -> i32 {
    let Ok(data) = std::fs::read_to_string("/proc/meminfo") else {
        return 0;
    };
    for line in data.lines() {
        if let Some(rest) = line.strip_prefix("MemTotal:") {
            if let Some(kb_str) = rest.split_whitespace().next() {
                if let Ok(kb) = kb_str.parse::<i32>() {
                    if kb > 0 {
                        return kb / 1024;
                    }
                }
            }
        }
    }
    0
}

#[cfg(not(target_os = "linux"))]
fn detect_total_system_ram_mb() -> i32 {
    #[cfg(target_os = "windows")]
    {
        crate::sherpa::detect_windows_total_ram_mb()
    }
    #[cfg(not(target_os = "windows"))]
    {
        0
    }
}

const NVIDIA_SMI_TIMEOUT: Duration = Duration::from_millis(500);

#[cfg(target_os = "windows")]
const CREATE_NO_WINDOW: u32 = 0x08000000;

fn run_command_with_timeout(cmd: &mut Command, timeout: Duration) -> Option<String> {
    cmd.stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null());
    let mut child = cmd.spawn().ok()?;
    let deadline = Instant::now() + timeout;
    loop {
        match child.try_wait() {
            Ok(Some(status)) => {
                if !status.success() {
                    return None;
                }
                let mut stdout = child.stdout.take()?;
                let mut buf = Vec::new();
                stdout.read_to_end(&mut buf).ok()?;
                return Some(String::from_utf8_lossy(&buf).into_owned());
            }
            Ok(None) => {
                if Instant::now() >= deadline {
                    let _ = child.kill();
                    let _ = child.wait();
                    return None;
                }
                std::thread::sleep(Duration::from_millis(10));
            }
            Err(_) => {
                let _ = child.kill();
                let _ = child.wait();
                return None;
            }
        }
    }
}

fn run_nvidia_smi_with_timeout(timeout: Duration) -> Option<String> {
    let mut cmd = Command::new("nvidia-smi");
    cmd.args([
        "--query-gpu=name,memory.total",
        "--format=csv,noheader,nounits",
    ]);
    #[cfg(target_os = "windows")]
    {
        use std::os::windows::process::CommandExt;
        cmd.creation_flags(CREATE_NO_WINDOW);
    }
    run_command_with_timeout(&mut cmd, timeout)
}

fn detect_os_local_hardware() -> LocalHardware {
    let mut hw = LocalHardware {
        total_ram_mb: detect_total_system_ram_mb(),
        cpu_threads: num_cpu_threads(),
        ..Default::default()
    };

    if let Some(text) = run_nvidia_smi_with_timeout(NVIDIA_SMI_TIMEOUT) {
        let (name, vram) = parse_nvidia_smi_csv(&text);
        hw.gpu_name = name;
        hw.vram_total_mb = vram;
    }

    hw
}

#[cfg(test)]
pub(crate) fn test_run_command_with_timeout(
    cmd: &mut Command,
    timeout: Duration,
) -> Option<String> {
    run_command_with_timeout(cmd, timeout)
}

/// Hint the OS to compact/trim unused heap and working-set memory after unloading heavy ONNX models.
pub fn reclaim_os_memory() {
    #[cfg(target_os = "windows")]
    {
        crate::sherpa::reclaim_windows_working_set();
    }
}
