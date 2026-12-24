//! Vulkan/GPU compute adapter enumeration, selection, thread sizing, and
//! `towncrier-whisper` helper binary resolution.
//!
//! Ported from Go `pkg/stt/devices.go`, `proc_windows.go`, `proc_other.go`.

use std::path::PathBuf;
use std::process::Command;
use std::sync::Arc;
use std::time::{Duration, Instant};

use once_cell::sync::Lazy;
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};

use crate::error::{Result, SttError};
use crate::model_manager::file_exists_non_empty;

pub const COMPUTE_DEVICE_AUTO: &str = "auto";
pub const COMPUTE_DEVICE_IGPU: &str = "igpu";
pub const COMPUTE_DEVICE_DGPU: &str = "dgpu";
pub const COMPUTE_DEVICE_CPU: &str = "cpu";

/// Describes a Vulkan/GPU compute adapter enumerated by `towncrier-whisper`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct GpuDevice {
    #[serde(default)]
    pub gpu_index: i32,
    #[serde(default)]
    pub vk_index: i32,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub description: String,
    #[serde(default, rename = "type")]
    pub device_type: String,
    #[serde(default)]
    pub memory_free_mb: u64,
    #[serde(default)]
    pub memory_total_mb: u64,
}

impl GpuDevice {
    /// Returns the stable `ComputeDevice` configuration key for this adapter.
    pub fn config_value(&self) -> String {
        let desc = self.description.trim();
        if !desc.is_empty() {
            format!("vulkan:{desc}")
        } else {
            format!("vulkan:{}", self.gpu_index)
        }
    }

    /// Formats the GPU adapter for display in the Voice Subtitles Compute Device selector.
    pub fn ui_label(&self) -> String {
        let kind = if self.device_type.eq_ignore_ascii_case("igpu") {
            "Integrated iGPU"
        } else {
            "Discrete GPU"
        };
        let desc = if self.description.trim().is_empty() {
            self.name.as_str()
        } else {
            self.description.trim()
        };
        if self.memory_total_mb >= 256 {
            format!("{desc} ({kind} • {} MB)", self.memory_total_mb)
        } else {
            format!("{desc} ({kind})")
        }
    }
}

pub type GpuDeviceEnumerator = Arc<dyn Fn() -> Result<Vec<GpuDevice>> + Send + Sync>;

struct GpuCache {
    cached: Option<Vec<GpuDevice>>,
    override_fn: Option<GpuDeviceEnumerator>,
}

static GPU_CACHE: Lazy<Mutex<GpuCache>> = Lazy::new(|| {
    Mutex::new(GpuCache {
        cached: None,
        override_fn: None,
    })
});

#[cfg(test)]
static GPU_TEST_LOCK: Lazy<tokio::sync::Mutex<()>> = Lazy::new(|| tokio::sync::Mutex::new(()));

#[cfg(test)]
pub(crate) async fn lock_gpu_test_override() -> tokio::sync::MutexGuard<'static, ()> {
    GPU_TEST_LOCK.lock().await
}

/// Overrides Vulkan GPU enumeration (used in headless unit tests). Pass `None` to restore.
pub fn set_gpu_device_enumerator(f: Option<GpuDeviceEnumerator>) {
    let mut guard = GPU_CACHE.lock();
    guard.override_fn = f;
    guard.cached = None;
}

/// Normalizes a compute device mode string (`"auto"`, `"igpu"`, `"dgpu"`, `"cpu"`, or `"vulkan:<name>"`).
pub fn normalize_compute_device(raw: &str) -> String {
    let trimmed = raw.trim();
    let lower = trimmed.to_ascii_lowercase();
    match lower.as_str() {
        "" | "auto" | "default" => return COMPUTE_DEVICE_AUTO.to_string(),
        "igpu" | "integrated" => return COMPUTE_DEVICE_IGPU.to_string(),
        "dgpu" | "discrete" | "gpu" => return COMPUTE_DEVICE_DGPU.to_string(),
        "cpu" | "off" | "none" | "cpu_only" => return COMPUTE_DEVICE_CPU.to_string(),
        _ => {}
    }
    if lower.starts_with("vulkan:") {
        let spec = trimmed["vulkan:".len()..].trim();
        if !spec.is_empty() {
            return format!("vulkan:{spec}");
        }
    }
    COMPUTE_DEVICE_AUTO.to_string()
}

/// Computes the optimal helper/CPU thread count for speech decoding.
/// When `configured <= 0` (`"Auto"`), 4-thread CPUs are capped to 2 threads so games
/// and OBS are never starved.
pub fn smart_stt_threads(configured: i32, logical_cpus: usize, using_gpu: bool) -> i32 {
    let cpus = if logical_cpus == 0 {
        std::thread::available_parallelism()
            .map(|n| n.get())
            .unwrap_or(4)
    } else {
        logical_cpus
    } as i32;
    if configured > 0 {
        return configured.clamp(1, 16);
    }
    if using_gpu {
        return (cpus / 2).clamp(1, 2);
    }
    (cpus / 2).clamp(1, 4)
}

/// Applies platform-specific flags so subprocesses never flash a console window on Windows.
pub(crate) fn configure_subprocess(cmd: &mut Command) {
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        const CREATE_NO_WINDOW: u32 = 0x0800_0000;
        cmd.creation_flags(CREATE_NO_WINDOW);
    }
    #[cfg(not(windows))]
    {
        let _ = cmd;
    }
}

/// Locates the bundled `towncrier-whisper` helper executable.
pub fn resolve_helper_binary_path() -> Result<PathBuf> {
    if let Ok(env_bin) = std::env::var("TOWNCRIER_WHISPER_BIN") {
        let trimmed = env_bin.trim();
        if !trimmed.is_empty() {
            let p = PathBuf::from(trimmed);
            if file_exists_non_empty(&p) {
                return Ok(p);
            }
        }
    }

    let bin_name = if cfg!(windows) {
        "towncrier-whisper.exe"
    } else {
        "towncrier-whisper"
    };

    if let Ok(exe_path) = std::env::current_exe() {
        if let Some(dir) = exe_path.parent() {
            let candidate = dir.join(bin_name);
            if file_exists_non_empty(&candidate) {
                return Ok(candidate);
            }
        }
    }

    for rel in [
        PathBuf::from("build").join("bin").join(bin_name),
        PathBuf::from(bin_name),
    ] {
        if file_exists_non_empty(&rel) {
            return Ok(std::fs::canonicalize(&rel).unwrap_or(rel));
        }
    }

    if let Some(paths) = std::env::var_os("PATH") {
        for dir in std::env::split_paths(&paths) {
            let candidate = dir.join(bin_name);
            if file_exists_non_empty(&candidate) {
                return Ok(candidate);
            }
        }
    }

    Err(SttError::ModelNotFound(format!(
        "towncrier-whisper helper binary ({bin_name}) not found"
    )))
}

/// Returns cached Vulkan GPU/iGPU adapters detected on the host.
pub fn enumerate_gpu_devices() -> Result<Vec<GpuDevice>> {
    let override_fn = {
        let guard = GPU_CACHE.lock();
        if let Some(ref cached) = guard.cached {
            return Ok(cached.clone());
        }
        guard.override_fn.clone()
    };

    if let Some(f) = override_fn {
        let devs = f()?;
        GPU_CACHE.lock().cached = Some(devs.clone());
        return Ok(devs);
    }

    refresh_gpu_devices()
}

/// Re-runs `towncrier-whisper --list-devices` to refresh the Vulkan GPU adapter list.
pub fn refresh_gpu_devices() -> Result<Vec<GpuDevice>> {
    let override_fn = GPU_CACHE.lock().override_fn.clone();
    if let Some(f) = override_fn {
        let devs = f()?;
        GPU_CACHE.lock().cached = Some(devs.clone());
        return Ok(devs);
    }

    let bin_path = resolve_helper_binary_path()?;
    let mut cmd = Command::new(&bin_path);
    cmd.arg("--list-devices")
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::null());
    configure_subprocess(&mut cmd);

    let mut child = cmd.spawn().map_err(|e| {
        SttError::Other(format!(
            "enumerate Vulkan GPUs via {}: {e}",
            bin_path.file_name().unwrap_or_default().to_string_lossy()
        ))
    })?;

    let deadline = Instant::now() + Duration::from_secs(6);
    loop {
        match child.try_wait()? {
            Some(status) => {
                if !status.success() {
                    return Err(SttError::Other(format!(
                        "enumerate Vulkan GPUs exited with {status}"
                    )));
                }
                break;
            }
            None => {
                if Instant::now() >= deadline {
                    let _ = child.kill();
                    let _ = child.wait();
                    return Err(SttError::Other(
                        "timed out enumerating Vulkan GPUs".to_string(),
                    ));
                }
                std::thread::sleep(Duration::from_millis(20));
            }
        }
    }

    let output = child.wait_with_output()?;
    let devs: Vec<GpuDevice> = serde_json::from_slice(&output.stdout)?;
    GPU_CACHE.lock().cached = Some(devs.clone());
    Ok(devs)
}

/// Resolves the user's `ComputeDevice` preference against the available Vulkan adapters.
/// When `"igpu"` is explicitly selected and no integrated GPU exists, returns `None` so a
/// discrete gaming GPU is left untouched.
pub fn select_gpu_device(mode: &str, devices: &[GpuDevice]) -> Option<GpuDevice> {
    let norm = normalize_compute_device(mode);
    if norm == COMPUTE_DEVICE_CPU || devices.is_empty() {
        return None;
    }

    let pick_best_dgpu = || -> Option<GpuDevice> {
        let mut best: Option<&GpuDevice> = None;
        for d in devices {
            if d.device_type.eq_ignore_ascii_case("dgpu")
                && best.is_none_or(|b| d.memory_total_mb > b.memory_total_mb)
            {
                best = Some(d);
            }
        }
        best.cloned()
    };

    let pick_best_igpu = || -> Option<GpuDevice> {
        devices
            .iter()
            .find(|d| d.device_type.eq_ignore_ascii_case("igpu"))
            .cloned()
    };

    match norm.as_str() {
        COMPUTE_DEVICE_IGPU => return pick_best_igpu(),
        COMPUTE_DEVICE_DGPU => return pick_best_dgpu(),
        COMPUTE_DEVICE_AUTO => {
            return pick_best_dgpu()
                .or_else(pick_best_igpu)
                .or_else(|| devices.first().cloned());
        }
        _ => {}
    }

    if let Some(spec) = norm.strip_prefix("vulkan:") {
        let spec = spec.trim();
        for d in devices {
            if d.description.trim().eq_ignore_ascii_case(spec)
                || d.name.trim().eq_ignore_ascii_case(spec)
            {
                return Some(d.clone());
            }
        }
        if let Ok(idx) = spec.parse::<i32>() {
            for d in devices {
                if d.gpu_index == idx || d.vk_index == idx {
                    return Some(d.clone());
                }
            }
        }
        // Requested GPU no longer present -> fall back safely to Auto
        return select_gpu_device(COMPUTE_DEVICE_AUTO, devices);
    }

    select_gpu_device(COMPUTE_DEVICE_AUTO, devices)
}
