//! Downloadable, SHA-256-verified Windows CUDA 12 + cuDNN 9 runtime installer.
//!
//! Ported from Go `internal/worker/cuda_runtime.go`.

use std::fs::{self, File};
use std::io::{self, Read, Write};
use std::path::Path;
use std::time::{Duration, Instant};

use bzip2::read::BzDecoder;
use flate2::read::GzDecoder;
use sha2::{Digest, Sha256};

use crate::config::generate_token;

/// Container encoding of a runtime dependency archive.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CudaArchiveFormat {
    TarBz2,
    TarGz,
    Zip,
}

/// Downloadable, SHA-256-verified archive supplying Windows CUDA/cuDNN DLLs.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CudaArchiveSpec {
    pub name: String,
    pub url: String,
    pub sha256: String,
    pub size: i64,
    pub format: CudaArchiveFormat,
}

/// Progress callback invoked during CUDA runtime archive download/extraction.
pub type CudaProgressCallback<'a> = &'a (dyn Fn(i64, i64, &str) + Send + Sync);

/// Lists the official sherpa-onnx CUDA 12 + NVIDIA CUDA/cuDNN 9 Windows x64 archives
/// with pinned upstream SHA-256 checksums.
pub fn default_cuda_archive_specs() -> Vec<CudaArchiveSpec> {
    vec![
        CudaArchiveSpec {
            name: "sherpa-onnx v1.13.8 CUDA 12 + ONNX Runtime GPU".to_string(),
            url: "https://github.com/k2-fsa/sherpa-onnx/releases/download/v1.13.8/sherpa-onnx-v1.13.8-cuda-12.x-cudnn-9.x-onnxruntime1.28.2-win-x64-cuda.tar.bz2".to_string(),
            sha256: "066c5b54dbafaa1388001a9c9837ac1374dbba6d6678f193ca06aa0d8e94d8c3".to_string(),
            size: 595_017_373,
            format: CudaArchiveFormat::TarBz2,
        },
        CudaArchiveSpec {
            name: "NVIDIA CUDA Runtime (cudart64_12)".to_string(),
            url: "https://files.pythonhosted.org/packages/59/df/e7c3a360be4f7b93cee39271b792669baeb3846c58a4df6dfcf187a7ffab/nvidia_cuda_runtime_cu12-12.9.79-py3-none-win_amd64.whl".to_string(),
            sha256: "8e018af8fa02363876860388bd10ccb89eb9ab8fb0aa749aaf58430a9f7c4891".to_string(),
            size: 3_591_604,
            format: CudaArchiveFormat::Zip,
        },
        CudaArchiveSpec {
            name: "NVIDIA cuBLAS (cublas64_12 / cublasLt64_12)".to_string(),
            url: "https://files.pythonhosted.org/packages/20/e2/fc9a0e985249d873150276d5afb02e39a66817fedbf1a385724393e505ed/nvidia_cublas_cu12-12.9.2.10-py3-none-win_amd64.whl".to_string(),
            sha256: "623f43027d40d44ceadf0043f002bd25cf353e8f13ce90b9a87057019f560661".to_string(),
            size: 553_162_896,
            format: CudaArchiveFormat::Zip,
        },
        CudaArchiveSpec {
            name: "NVIDIA cuFFT (cufft64_11)".to_string(),
            url: "https://files.pythonhosted.org/packages/20/ee/29955203338515b940bd4f60ffdbc073428f25ef9bfbce44c9a066aedc5c/nvidia_cufft_cu12-11.4.1.4-py3-none-win_amd64.whl".to_string(),
            sha256: "8e5bfaac795e93f80611f807d42844e8e27e340e0cde270dcb6c65386d795b80".to_string(),
            size: 200_067_309,
            format: CudaArchiveFormat::Zip,
        },
        CudaArchiveSpec {
            name: "NVIDIA cuDNN 9 (cudnn64_9)".to_string(),
            url: "https://files.pythonhosted.org/packages/3e/fe/ed733d2337cdde5af83f6520778c90d5fe6bd5e5cbca16e368e8392ae5f8/nvidia_cudnn_cu12-9.29.0.40-py3-none-win_amd64.whl".to_string(),
            sha256: "69e3b98a4307d9981cdb9503e252a9c7d1d760ded838b5728db98b714ba97088".to_string(),
            size: 698_319_054,
            format: CudaArchiveFormat::Zip,
        },
        CudaArchiveSpec {
            name: "NVIDIA NVRTC (nvrtc64_120)".to_string(),
            url: "https://files.pythonhosted.org/packages/52/de/823919be3b9d0ccbf1f784035423c5f18f4267fb0123558d58b813c6ec86/nvidia_cuda_nvrtc_cu12-12.9.86-py3-none-win_amd64.whl".to_string(),
            sha256: "72972ebdcf504d69462d3bcd67e7b81edd25d0fb85a2c46d3ea3517666636349".to_string(),
            size: 76_408_187,
            format: CudaArchiveFormat::Zip,
        },
    ]
}

const CUDA_ALLOWED_DLL_PREFIXES: &[&str] = &[
    "sherpa-onnx-",
    "onnxruntime",
    "cudart",
    "cublas",
    "cufft",
    "cudnn",
    "nvrtc",
    "zlibwapi",
];

const REQUIRED_CUDA_DLLS: &[&str] = &[
    "onnxruntime_providers_cuda.dll",
    "cudart64_12.dll",
    "cublas64_12.dll",
    "cudnn64_9.dll",
];

/// Reports whether an NVIDIA GPU is detected via `nvidia-smi`.
/// Always returns `false` during unit tests for hardware isolation.
pub fn has_nvidia_gpu() -> bool {
    if cfg!(test) {
        return false;
    }
    crate::backends::new_nvidia_smi_probe()().is_some()
}

/// Checks whether the core ONNX Runtime + CUDA 12 + cuDNN 9 DLLs exist and are non-empty in `dir`.
pub fn is_cuda_runtime_installed(dir: impl AsRef<Path>) -> bool {
    let base = dir.as_ref();
    if base.as_os_str().is_empty() || base.to_string_lossy().trim().is_empty() {
        return false;
    }
    for dll in REQUIRED_CUDA_DLLS {
        match fs::metadata(base.join(dll)) {
            Ok(meta) if meta.is_file() && meta.len() > 0 => {}
            _ => return false,
        }
    }
    true
}

fn is_allowed_cuda_dll(entry_path: &str) -> Option<String> {
    let norm = entry_path.trim().replace('\\', "/");
    let base = norm.rsplit('/').next()?;
    if base.is_empty() || base == "." {
        return None;
    }
    let lower = base.to_ascii_lowercase();
    if !lower.ends_with(".dll") {
        return None;
    }
    if CUDA_ALLOWED_DLL_PREFIXES
        .iter()
        .any(|pfx| lower.starts_with(pfx))
    {
        return Some(base.to_string());
    }
    None
}

/// Downloads and verifies [`default_cuda_archive_specs`] and installs extracted DLLs into `target_dir`.
pub async fn install_cuda_runtime(
    target_dir: impl AsRef<Path>,
    progress: Option<CudaProgressCallback<'_>>,
) -> Result<(), String> {
    let cli = reqwest::Client::new();
    install_cuda_runtime_from_specs(target_dir, &default_cuda_archive_specs(), &cli, progress).await
}

pub(crate) async fn install_cuda_runtime_from_specs(
    target_dir: impl AsRef<Path>,
    specs: &[CudaArchiveSpec],
    http_cli: &reqwest::Client,
    progress: Option<CudaProgressCallback<'_>>,
) -> Result<(), String> {
    let clean_dir = target_dir.as_ref();
    fs::create_dir_all(clean_dir).map_err(|e| format!("create target dir: {e}"))?;

    let total_bytes: i64 = specs.iter().filter(|s| s.size > 0).map(|s| s.size).sum();
    let mut completed_bytes: i64 = 0;

    for (i, spec) in specs.iter().enumerate() {
        if spec.sha256.trim().is_empty() {
            return Err(format!(
                "cuda archive {:?} missing expected SHA-256 digest",
                spec.name
            ));
        }

        let label = format!("Downloading {} ({}/{})...", spec.name, i + 1, specs.len());
        let (tmp_archive, n_bytes) = download_verified_archive(http_cli, clean_dir, spec, |cur| {
            if let Some(cb) = progress {
                let tot = total_bytes.max(completed_bytes + cur).max(1);
                cb(completed_bytes + cur, tot, &label);
            }
        })
        .await?;

        if let Some(cb) = progress {
            let tot = total_bytes.max(completed_bytes + n_bytes).max(1);
            cb(
                completed_bytes + n_bytes,
                tot,
                &format!("Extracting {}...", spec.name),
            );
        }

        let ext_res = extract_cuda_dlls(&tmp_archive, clean_dir, spec.format);
        let _ = fs::remove_file(&tmp_archive);
        ext_res.map_err(|e| format!("extract {}: {e}", spec.name))?;
        completed_bytes += n_bytes;
    }

    if !is_cuda_runtime_installed(clean_dir) {
        return Err("cuda runtime extraction completed, but required DLLs are missing".to_string());
    }
    if let Some(cb) = progress {
        cb(1, 1, "Installed NVIDIA CUDA 12 + cuDNN 9 runtime DLLs.");
    }
    Ok(())
}

async fn download_verified_archive<F>(
    cli: &reqwest::Client,
    stage_dir: &Path,
    spec: &CudaArchiveSpec,
    on_bytes: F,
) -> Result<(std::path::PathBuf, i64), String>
where
    F: Fn(i64),
{
    let mut resp = cli
        .get(&spec.url)
        .send()
        .await
        .map_err(|e| format!("download {}: {e}", spec.name))?;
    if !resp.status().is_success() {
        return Err(format!(
            "download {}: HTTP {}",
            spec.name,
            resp.status().as_u16()
        ));
    }

    let tmp_path = stage_dir.join(format!("cuda-dl-{}.tmp", generate_token()));
    let mut file = File::create(&tmp_path).map_err(|e| e.to_string())?;
    let mut hasher = Sha256::new();
    let mut written: i64 = 0;
    let mut last_report: Option<Instant> = None;

    let stream_res: Result<(), String> = async {
        while let Some(chunk) = resp.chunk().await.map_err(|e| e.to_string())? {
            file.write_all(&chunk).map_err(|e| e.to_string())?;
            hasher.update(&chunk);
            written += chunk.len() as i64;
            if last_report.is_none_or(|t| t.elapsed() >= Duration::from_millis(100)) {
                on_bytes(written);
                last_report = Some(Instant::now());
            }
        }
        file.flush().map_err(|e| e.to_string())?;
        Ok(())
    }
    .await;

    drop(file);
    if let Err(e) = stream_res {
        let _ = fs::remove_file(&tmp_path);
        return Err(e);
    }
    on_bytes(written);

    let got_hex = hex::encode(hasher.finalize());
    let want_hex = spec.sha256.trim().to_ascii_lowercase();
    if got_hex != want_hex {
        let _ = fs::remove_file(&tmp_path);
        return Err(format!(
            "checksum mismatch for {}: got {got_hex}, want {want_hex}",
            spec.name
        ));
    }

    Ok((tmp_path, written))
}

fn extract_cuda_dlls(
    archive_path: &Path,
    target_dir: &Path,
    format: CudaArchiveFormat,
) -> Result<(), String> {
    match format {
        CudaArchiveFormat::Zip => extract_zip_cuda_dlls(archive_path, target_dir),
        CudaArchiveFormat::TarBz2 | CudaArchiveFormat::TarGz => {
            extract_tar_cuda_dlls(archive_path, target_dir, format)
        }
    }
}

fn extract_zip_cuda_dlls(archive_path: &Path, target_dir: &Path) -> Result<(), String> {
    let file = File::open(archive_path).map_err(|e| e.to_string())?;
    let mut archive = zip::ZipArchive::new(file).map_err(|e| e.to_string())?;
    for i in 0..archive.len() {
        let mut entry = archive.by_index(i).map_err(|e| e.to_string())?;
        if entry.is_dir() {
            continue;
        }
        let Some(base) = is_allowed_cuda_dll(entry.name()) else {
            continue;
        };
        write_atomic_dll(&target_dir.join(base), &mut entry)?;
    }
    Ok(())
}

fn extract_tar_cuda_dlls(
    archive_path: &Path,
    target_dir: &Path,
    format: CudaArchiveFormat,
) -> Result<(), String> {
    let file = File::open(archive_path).map_err(|e| e.to_string())?;
    let reader: Box<dyn Read> = match format {
        CudaArchiveFormat::TarGz => Box::new(GzDecoder::new(file)),
        CudaArchiveFormat::TarBz2 => Box::new(BzDecoder::new(file)),
        CudaArchiveFormat::Zip => unreachable!(),
    };
    let mut archive = tar::Archive::new(reader);
    let entries = archive.entries().map_err(|e| e.to_string())?;
    for entry_res in entries {
        let mut entry = entry_res.map_err(|e| e.to_string())?;
        if !entry.header().entry_type().is_file() {
            continue;
        }
        let path_str = entry
            .path()
            .map_err(|e| e.to_string())?
            .to_string_lossy()
            .into_owned();
        let Some(base) = is_allowed_cuda_dll(&path_str) else {
            continue;
        };
        write_atomic_dll(&target_dir.join(base), &mut entry)?;
    }
    Ok(())
}

fn write_atomic_dll<R: Read>(dest_path: &Path, src: &mut R) -> Result<(), String> {
    let dir = dest_path.parent().unwrap_or_else(|| Path::new("."));
    let tmp_path = dir.join(format!(".dll-stage-{}.tmp", generate_token()));
    let res = (|| -> io::Result<()> {
        let mut out = File::create(&tmp_path)?;
        io::copy(src, &mut out)?;
        out.sync_all()?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = fs::set_permissions(&tmp_path, fs::Permissions::from_mode(0o755));
        }
        drop(out);
        fs::rename(&tmp_path, dest_path)?;
        Ok(())
    })();
    if let Err(e) = res {
        let _ = fs::remove_file(&tmp_path);
        return Err(e.to_string());
    }
    Ok(())
}
