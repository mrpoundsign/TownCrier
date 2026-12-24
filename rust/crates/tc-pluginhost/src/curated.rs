//! Ed25519-signed curated plugin catalog verification, archive unpacking, SHA-256 package
//! digests, and safe atomic manual-to-curated migration.
//!
//! Ported from Go `internal/pluginhost/curated.go`.

use std::fmt::Write as _;
use std::fs::{self, File};
use std::io::{self, Read};
use std::path::{Component, Path, PathBuf};

use chrono::Utc;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use tc_config::TrustedNativePlugin;
use tc_netguard::DownloadClientConfig;
use tc_proto::plugin::v1 as pb;
use url::Url;
use walkdir::WalkDir;

use crate::ed25519::{base64_std_decode, base64_url_decode_nopad, ed25519_verify};
use crate::http::io_runtime;
use crate::manager::{discover_plugins, Manager, PluginEntry, PluginError};
use crate::native_provider::{file_sha256, parse_native_descriptor, NativeDescriptor};
use crate::types::LogBuffer;
use crate::wasm_provider::WasmBackend;

/// Identifies cross-platform curated WebAssembly plugin releases.
pub const CURATED_PLATFORM_WASM: &str = "wasm";

/// Embedded Ed25519 public key from `internal/pluginhost/catalog/public.key`.
pub(crate) const DEFAULT_CATALOG_KEY: &str = "60bHwwsLyQYN7YgQ_AbHt_iCrisVECM-8LAu2V6xipM";

const MAX_CATALOG_BYTES: usize = 1 << 20;
const MAX_ARCHIVE_UNCOMPRESSED_BYTES: u64 = 512 << 20;
const MAX_WASM_DOWNLOAD_BYTES: u64 = 64 << 20;
const MAX_ZIP_DOWNLOAD_BYTES: u64 = 256 << 20;

/// Metadata for a single release in the signed curated plugin catalog.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CuratedRelease {
    pub uuid: String,
    pub name: String,
    pub version: String,
    pub platform: String,
    pub url: String,
    pub sha256: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub description: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub author: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub icon_url: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub homepage: String,
}

impl CuratedRelease {
    /// Reports whether the curated release ships as a standalone cross-platform `.wasm` module.
    pub fn is_wasm(&self) -> bool {
        self.platform
            .trim()
            .eq_ignore_ascii_case(CURATED_PLATFORM_WASM)
    }
}

fn valid_optional_https_url(raw: &str) -> bool {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return true;
    }
    let Ok(u) = Url::parse(trimmed) else {
        return false;
    };
    u.scheme().eq_ignore_ascii_case("https")
        && u.host_str().is_some()
        && u.username().is_empty()
        && u.password().is_none()
}

fn is_valid_catalog_uuid(uuid: &str) -> bool {
    !uuid.is_empty()
        && !uuid.contains(['/', '\\', ':'])
        && uuid != "."
        && uuid != ".."
        && Path::new(uuid)
            .components()
            .all(|c| matches!(c, Component::Normal(_)))
        && Path::new(uuid).file_name().and_then(|s| s.to_str()) == Some(uuid)
}

#[derive(Deserialize)]
struct SignedCatalogEnvelope {
    payload: String,
    signature: String,
}

/// Verifies a signed catalog envelope against the embedded Ed25519 public key.
pub fn verify_catalog(raw: &[u8]) -> Result<Vec<CuratedRelease>, PluginError> {
    verify_catalog_with_key(raw, DEFAULT_CATALOG_KEY)
}

pub(crate) fn verify_catalog_with_key(
    raw: &[u8],
    pub_key_b64url: &str,
) -> Result<Vec<CuratedRelease>, PluginError> {
    let env: SignedCatalogEnvelope = serde_json::from_slice(raw)
        .map_err(|e| PluginError::Message(format!("parse catalog envelope: {e}")))?;
    let payload = base64_std_decode(&env.payload)
        .ok_or_else(|| PluginError::Message("invalid catalog payload base64".into()))?;
    let sig = base64_std_decode(&env.signature)
        .ok_or_else(|| PluginError::Message("invalid catalog signature base64".into()))?;
    let key = base64_url_decode_nopad(pub_key_b64url.trim())
        .ok_or_else(|| PluginError::Message("invalid catalog signature".into()))?;

    if key.len() != 32 || !ed25519_verify(&key, &payload, &sig) {
        return Err(PluginError::Message("invalid catalog signature".into()));
    }

    let entries: Vec<CuratedRelease> = serde_json::from_slice(&payload)
        .map_err(|e| PluginError::Message(format!("parse catalog entries: {e}")))?;

    for e in &entries {
        if !is_valid_catalog_uuid(&e.uuid)
            || e.name.is_empty()
            || e.version.is_empty()
            || !e.url.starts_with("https://")
        {
            return Err(PluginError::Message("invalid catalog entry".into()));
        }
        if !valid_optional_https_url(&e.icon_url) || !valid_optional_https_url(&e.homepage) {
            return Err(PluginError::Message("invalid catalog entry".into()));
        }
        let digest = hex::decode(&e.sha256)
            .map_err(|_| PluginError::Message("invalid catalog digest".into()))?;
        if digest.len() != 32 {
            return Err(PluginError::Message("invalid catalog digest".into()));
        }
    }
    Ok(entries)
}

fn curated_client() -> Result<reqwest::Client, PluginError> {
    let cfg = DownloadClientConfig::new();
    reqwest::Client::builder()
        .connect_timeout(cfg.connect_timeout)
        .tcp_keepalive(cfg.keepalive)
        .build()
        .map_err(|e| PluginError::Message(format!("build curated HTTP client: {e}")))
}

/// Fetches and verifies the signed curated plugin catalog from GitHub Releases.
pub fn curated_catalog() -> Result<Vec<CuratedRelease>, PluginError> {
    const URL: &str =
        "https://github.com/mrpoundsign/TownCrier-Plugins/releases/latest/download/catalog.json";
    let client = curated_client()?;
    let data = io_runtime().block_on(async move {
        let mut resp = client
            .get(URL)
            .send()
            .await
            .map_err(|e| PluginError::Message(format!("fetch curated plugin catalog: {e}")))?;
        if !resp.status().is_success() {
            return Err(PluginError::Message(format!(
                "fetch curated plugin catalog: unexpected HTTP status {}",
                resp.status()
            )));
        }
        let mut buf = Vec::new();
        while let Some(chunk) = resp
            .chunk()
            .await
            .map_err(|e| PluginError::Message(e.to_string()))?
        {
            buf.extend_from_slice(&chunk);
            if buf.len() > MAX_CATALOG_BYTES {
                return Err(PluginError::Message("catalog too large".into()));
            }
        }
        Ok(buf)
    })?;
    verify_catalog(&data)
}

/// Computes the deterministic SHA-256 package digest over all regular files and relative paths in `dir`.
pub fn package_digest(dir: impl AsRef<Path>) -> Result<String, PluginError> {
    let root = dir.as_ref();
    let mut entries = Vec::new();
    for entry in WalkDir::new(root).sort_by_file_name() {
        let entry = entry.map_err(|e| PluginError::Message(e.to_string()))?;
        let ft = entry.file_type();
        if ft.is_dir() {
            continue;
        }
        if !ft.is_file() {
            return Err(PluginError::Message(format!(
                "unexpected file type at {}",
                entry.path().display()
            )));
        }
        entries.push(entry.into_path());
    }

    let mut hasher = Sha256::new();
    for path in entries {
        let rel = path
            .strip_prefix(root)
            .map_err(|e| PluginError::Message(e.to_string()))?;
        let rel_slash = rel
            .components()
            .filter_map(|c| c.as_os_str().to_str())
            .collect::<Vec<_>>()
            .join("/");
        let sum = file_sha256(&path)?;
        let mut line = String::new();
        let _ = writeln!(line, "{rel_slash}\0{sum}");
        hasher.update(line.as_bytes());
    }
    Ok(hex::encode(hasher.finalize()))
}

fn is_safe_archive_path(name: &str) -> bool {
    if name.is_empty() || name.contains(['\\', ':']) || name.starts_with('/') {
        return false;
    }
    for comp in Path::new(name).components() {
        if !matches!(comp, Component::Normal(_)) {
            return false;
        }
    }
    true
}

/// Safely extracts a curated plugin `.zip` archive into `dir`, rejecting traversal/symlinks
/// and enforcing a 512 MiB total uncompressed size limit.
pub fn unpack_curated(archive: impl AsRef<Path>, dir: impl AsRef<Path>) -> Result<(), PluginError> {
    let file = File::open(archive.as_ref())
        .map_err(|e| PluginError::Message(format!("open curated archive: {e}")))?;
    let mut zip = zip::ZipArchive::new(file)
        .map_err(|e| PluginError::Message(format!("read curated zip: {e}")))?;
    let dest_root = dir.as_ref();
    let mut remaining = MAX_ARCHIVE_UNCOMPRESSED_BYTES;

    for i in 0..zip.len() {
        let mut entry = zip
            .by_index(i)
            .map_err(|e| PluginError::Message(format!("zip entry: {e}")))?;
        let trimmed = entry.name().trim_end_matches('/');
        if !is_safe_archive_path(trimmed) {
            return Err(PluginError::Message("invalid archive path".into()));
        }
        let target = dest_root.join(trimmed);
        if entry.is_dir() {
            fs::create_dir_all(&target).map_err(|e| PluginError::Message(e.to_string()))?;
            continue;
        }
        if entry.is_symlink() || entry.size() > remaining {
            return Err(PluginError::Message("invalid archive entry".into()));
        }
        if let Some(parent) = target.parent() {
            fs::create_dir_all(parent).map_err(|e| PluginError::Message(e.to_string()))?;
        }
        let mut out = fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&target)
            .map_err(|e| PluginError::Message(e.to_string()))?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = fs::set_permissions(&target, fs::Permissions::from_mode(0o700));
        }
        let copied = io::copy(&mut entry.by_ref().take(remaining + 1), &mut out)
            .map_err(|e| PluginError::Message(e.to_string()))?;
        if copied > remaining {
            return Err(PluginError::Message("invalid archive entry".into()));
        }
        remaining -= copied;
    }
    Ok(())
}

/// Downloads `raw_url` to `dst_path` while verifying size limit and expected hex SHA-256.
pub fn download_verified_curated(
    raw_url: &str,
    dst_path: impl AsRef<Path>,
    want_sha256: &str,
    max_bytes: u64,
) -> Result<(), PluginError> {
    let client = curated_client()?;
    let url = raw_url.to_string();
    let dst = dst_path.as_ref().to_path_buf();
    let want = want_sha256.to_string();

    io_runtime().block_on(async move {
        let mut resp = client
            .get(&url)
            .send()
            .await
            .map_err(|e| PluginError::Message(e.to_string()))?;
        if !resp.status().is_success() {
            return Err(PluginError::Message(format!("download: {}", resp.status())));
        }
        let mut out = File::create(&dst).map_err(|e| PluginError::Message(e.to_string()))?;
        let mut hasher = Sha256::new();
        let mut total: u64 = 0;
        while let Some(chunk) = resp
            .chunk()
            .await
            .map_err(|e| PluginError::Message(e.to_string()))?
        {
            total += chunk.len() as u64;
            if total > max_bytes {
                return Err(PluginError::Message(
                    "archive SHA-256 verification failed".into(),
                ));
            }
            io::Write::write_all(&mut out, &chunk)
                .map_err(|e| PluginError::Message(e.to_string()))?;
            hasher.update(&chunk);
        }
        let got = hex::encode(hasher.finalize());
        if !got.eq_ignore_ascii_case(&want) {
            return Err(PluginError::Message(
                "archive SHA-256 verification failed".into(),
            ));
        }
        Ok(())
    })
}

/// Verifies a probed manifest matches the catalog entry's UUID and version.
pub fn check_curated_manifest_match(
    manifest: Option<&pb::Manifest>,
    want_uuid: &str,
    want_version: &str,
) -> Result<(), PluginError> {
    match manifest {
        Some(m) if m.uuid == want_uuid && m.version == want_version => Ok(()),
        _ => Err(PluginError::Message(
            "release manifest differs from catalog".into(),
        )),
    }
}

pub(crate) fn current_platform_key() -> &'static str {
    match (std::env::consts::OS, std::env::consts::ARCH) {
        ("linux", "x86_64") => "linux/amd64",
        ("linux", "aarch64") => "linux/arm64",
        ("windows", "x86_64") => "windows/amd64",
        ("windows", "aarch64") => "windows/arm64",
        ("macos", "x86_64") => "darwin/amd64",
        ("macos", "aarch64") => "darwin/arm64",
        _ => "unknown/unknown",
    }
}

impl Manager {
    fn probe_wasm_manifest(&self, path: &Path) -> Result<pb::Manifest, PluginError> {
        let wasm_bytes = fs::read(path).map_err(|e| PluginError::Message(e.to_string()))?;
        let probe = std::sync::Arc::new(PluginEntry::new_probe(
            path.file_name()
                .and_then(|s| s.to_str())
                .unwrap_or("plugin.wasm")
                .to_string(),
            pb::RuntimeKind::Wasm,
            path.to_string_lossy().to_string(),
            LogBuffer::new(),
        ));
        let (be, manifest, api_err, err) =
            WasmBackend::new(self.shared_handle(), probe, path, wasm_bytes);
        if let Some(be) = be {
            be.close();
        }
        if let Some(ae) = api_err {
            return Err(PluginError::Message(ae.message));
        }
        if let Some(e) = err {
            return Err(PluginError::Message(e));
        }
        manifest.ok_or_else(|| PluginError::Message("plugin returned nil manifest".into()))
    }

    pub(crate) fn verify_wasm_stage(
        &self,
        stage_path: &Path,
        want_uuid: &str,
        want_version: &str,
    ) -> Result<(), PluginError> {
        let manifest = self.probe_wasm_manifest(stage_path)?;
        check_curated_manifest_match(Some(&manifest), want_uuid, want_version)
    }

    fn wasm_uuid_by_path(&self, path: &Path) -> String {
        let clean = path.canonicalize().unwrap_or_else(|_| path.to_path_buf());
        if let Some(uuid) = self.find_wasm_uuid_by_path(path, &clean) {
            return uuid;
        }
        self.probe_wasm_manifest(path)
            .map(|m| m.uuid.trim().to_string())
            .unwrap_or_default()
    }

    /// Downloads, verifies, and installs a release from the live curated plugin catalog.
    pub fn install_curated(
        &self,
        e: &CuratedRelease,
        approved_manual_dir: &str,
    ) -> Result<(), PluginError> {
        if !e.is_wasm() && e.platform != current_platform_key() {
            return Err(PluginError::Message("unsupported platform".into()));
        }
        let entries = curated_catalog()?;
        if !entries.iter().any(|item| item == e) {
            return Err(PluginError::Message(
                "selected release has changed; reopen the catalog".into(),
            ));
        }
        if self.base_dir().is_empty()
            || (!e.is_wasm() && self.opts.callbacks.update_config.is_none())
        {
            return Err(PluginError::Message("plugin storage unavailable".into()));
        }
        fs::create_dir_all(self.base_dir()).map_err(|err| PluginError::Message(err.to_string()))?;
        let tmp = tempfile::Builder::new()
            .prefix(".curated-")
            .tempdir_in(self.base_dir())
            .map_err(|err| PluginError::Message(err.to_string()))?;

        if e.is_wasm() {
            let stage_path = tmp.path().join("plugin.wasm");
            download_verified_curated(&e.url, &stage_path, &e.sha256, MAX_WASM_DOWNLOAD_BYTES)?;
            self.verify_wasm_stage(&stage_path, &e.uuid, &e.version)?;
            let dest = PathBuf::from(self.base_dir())
                .join("wasm")
                .join(format!("{}.wasm", e.uuid));
            return self.activate_curated_wasm(&e.uuid, &stage_path, &dest, approved_manual_dir);
        }

        let archive = tmp.path().join("release.zip");
        download_verified_curated(&e.url, &archive, &e.sha256, MAX_ZIP_DOWNLOAD_BYTES)?;
        let stage = tmp.path().join("package");
        unpack_curated(&archive, &stage)?;
        let (desc, bin, bin_hash) = parse_native_descriptor(stage.join("plugin.json"))?;
        if desc.uuid != e.uuid || desc.version != e.version {
            return Err(PluginError::Message(
                "release manifest differs from catalog".into(),
            ));
        }
        let sum = package_digest(&stage)?;
        let dest = PathBuf::from(self.base_dir()).join("native").join(&e.uuid);
        let rel = bin
            .strip_prefix(&stage)
            .map_err(|err| PluginError::Message(err.to_string()))?;
        let pin = TrustedNativePlugin {
            package_sha256: sum,
            sha256: bin_hash,
            binary_path: dest.join(rel).to_string_lossy().to_string(),
            approved_at: Utc::now().to_rfc3339(),
        };
        self.activate_curated(&e.uuid, &stage, &dest, pin, approved_manual_dir)
    }

    /// Identifies any manual installation that would be replaced by a curated install.
    pub fn manual_curated_install(&self, uuid: &str) -> Result<String, PluginError> {
        let _guard = self.lock_reload();
        self.manual_curated_install_locked(uuid)
    }

    fn manual_curated_install_locked(&self, uuid: &str) -> Result<String, PluginError> {
        let Some(cfg) = self.current_config() else {
            return Err(PluginError::Message("plugin manager unavailable".into()));
        };
        if self.is_closed() {
            return Err(PluginError::Message("plugin manager unavailable".into()));
        }
        let base = PathBuf::from(self.base_dir());
        let native_dir = base.join("native");
        let dest = native_dir.join(uuid);
        let wasm_dir = base.join("wasm");
        let dest_wasm = wasm_dir.join(format!("{uuid}.wasm"));
        let mut manual = String::new();

        let (wasm_paths, native_paths) =
            discover_plugins(self.base_dir(), &cfg.plugins.extra_paths);

        for p in native_paths {
            let p_buf = PathBuf::from(&p);
            let Some(dir) = p_buf.parent() else {
                continue;
            };
            if dir == dest
                && cfg
                    .plugins
                    .trusted_native
                    .get(uuid)
                    .is_some_and(|t| !t.package_sha256.is_empty())
            {
                continue;
            }
            let Ok(raw) = fs::read(&p_buf) else {
                continue;
            };
            let Ok(d) = serde_json::from_slice::<NativeDescriptor>(&raw) else {
                continue;
            };
            if d.uuid.trim() != uuid {
                continue;
            }
            if dir.parent() != Some(native_dir.as_path()) {
                return Err(PluginError::Message(format!(
                    "plugin is registered from {}; remove that external registration before installing",
                    dir.display()
                )));
            }
            let dir_str = dir.to_string_lossy().to_string();
            if !manual.is_empty() && manual != dir_str {
                return Err(PluginError::Message(format!(
                    "multiple manual installations found at {manual} and {dir_str}"
                )));
            }
            manual = dir_str;
        }

        for wp in wasm_paths {
            let wp_buf = PathBuf::from(&wp);
            if wp_buf == dest_wasm {
                continue;
            }
            if self.wasm_uuid_by_path(&wp_buf) != uuid {
                continue;
            }
            if !tc_netguard::is_subpath(&wasm_dir, &wp_buf) {
                return Err(PluginError::Message(format!(
                    "plugin is registered from {wp}; remove that external registration before installing"
                )));
            }
            if !manual.is_empty() && manual != wp {
                return Err(PluginError::Message(format!(
                    "multiple manual installations found at {manual} and {wp}"
                )));
            }
            manual = wp;
        }

        match fs::symlink_metadata(&dest) {
            Ok(_) => {
                let dest_str = dest.to_string_lossy().to_string();
                let has_pkg = cfg
                    .plugins
                    .trusted_native
                    .get(uuid)
                    .is_some_and(|t| !t.package_sha256.is_empty());
                if manual != dest_str && (!manual.is_empty() || !has_pkg) {
                    return Err(PluginError::Message(format!(
                        "catalog destination already occupied: {}",
                        dest.display()
                    )));
                }
            }
            Err(e) if e.kind() == io::ErrorKind::NotFound => {}
            Err(e) => return Err(PluginError::Message(e.to_string())),
        }

        Ok(manual)
    }

    fn swap_curated_install<F>(
        &self,
        uuid: &str,
        stage: &Path,
        dest: &Path,
        approved_manual: &str,
        on_moved: Option<F>,
    ) -> Result<(), PluginError>
    where
        F: FnOnce() -> Result<(), PluginError>,
    {
        let _guard = self.lock_reload();
        let manual = self.manual_curated_install_locked(uuid)?;
        if manual != approved_manual {
            return Err(PluginError::Message(
                "the existing installation changed; select Install again to review it".into(),
            ));
        }
        if let Some(parent) = dest.parent() {
            fs::create_dir_all(parent).map_err(|e| PluginError::Message(e.to_string()))?;
        }
        let source = if manual.is_empty() {
            dest.to_path_buf()
        } else {
            PathBuf::from(&manual)
        };
        let backup_root = if manual.is_empty() {
            PathBuf::from(self.base_dir())
        } else {
            let root = PathBuf::from(self.base_dir()).join("manual-backups");
            fs::create_dir_all(&root).map_err(|e| PluginError::Message(e.to_string()))?;
            root
        };

        let mut backup: Option<(PathBuf, PathBuf)> = None;
        match fs::symlink_metadata(&source) {
            Ok(_) => {
                let backup_dir = tempfile::Builder::new()
                    .prefix(&format!(".{uuid}-"))
                    .tempdir_in(&backup_root)
                    .map_err(|e| PluginError::Message(e.to_string()))?
                    .keep();
                let name = source.file_name().unwrap_or_default();
                let backup_path = backup_dir.join(name);
                backup = Some((backup_dir, backup_path));
            }
            Err(e) if e.kind() == io::ErrorKind::NotFound => {}
            Err(e) => return Err(PluginError::Message(e.to_string())),
        }

        self.stop_all_entries();

        let result = (|| -> Result<(), PluginError> {
            if let Some((_, ref backup_path)) = backup {
                fs::rename(&source, backup_path)
                    .map_err(|e| PluginError::Message(e.to_string()))?;
            }
            let restore = |cause: PluginError| -> PluginError {
                if let Some((_, ref backup_path)) = backup {
                    if let Err(re) = fs::rename(backup_path, &source) {
                        return PluginError::Message(format!(
                            "{cause}; previous installation retained at {}: {re}",
                            backup_path.display()
                        ));
                    }
                }
                cause
            };
            if let Err(e) = fs::rename(stage, dest) {
                return Err(restore(PluginError::Message(e.to_string())));
            }
            if let Some(f) = on_moved {
                if let Err(e) = f() {
                    let move_err = fs::rename(dest, stage).err();
                    let combined = match move_err {
                        Some(me) => PluginError::Message(format!("{e}; {me}")),
                        None => e,
                    };
                    return Err(restore(combined));
                }
            }
            Ok(())
        })();

        if let Some((backup_dir, _)) = backup {
            if result.is_ok() && manual.is_empty() {
                let _ = fs::remove_dir_all(&backup_dir);
            } else {
                // Remove only if empty when retaining a manual backup or rollback failed.
                let _ = fs::remove_dir(&backup_dir);
            }
        }

        let reload_res = self.reload_locked();
        match (result, reload_res) {
            (Ok(()), Ok(())) => Ok(()),
            (Err(e), Ok(())) => Err(e),
            (Ok(()), Err(re)) => Err(re),
            (Err(e), Err(re)) => Err(PluginError::Message(format!("{e}; {re}"))),
        }
    }

    pub(crate) fn activate_curated_wasm(
        &self,
        uuid: &str,
        stage_path: &Path,
        dest: &Path,
        approved_manual: &str,
    ) -> Result<(), PluginError> {
        self.swap_curated_install::<fn() -> Result<(), PluginError>>(
            uuid,
            stage_path,
            dest,
            approved_manual,
            None,
        )
    }

    pub(crate) fn activate_curated(
        &self,
        uuid: &str,
        stage: &Path,
        dest: &Path,
        pin: TrustedNativePlugin,
        approved_manual_dir: &str,
    ) -> Result<(), PluginError> {
        let uuid_s = uuid.to_string();
        let update_cfg = self.opts.callbacks.update_config.clone();
        self.swap_curated_install(
            uuid,
            stage,
            dest,
            approved_manual_dir,
            Some(move || {
                let Some(update_cfg) = update_cfg else {
                    return Ok(());
                };
                let mut previous: Option<TrustedNativePlugin> = None;
                let pin_clone = pin.clone();
                let res = update_cfg(&mut |c| {
                    previous = c
                        .plugins
                        .trusted_native
                        .insert(uuid_s.clone(), pin_clone.clone());
                });
                if let Err(err) = res {
                    // Roll back in-memory config if persistence failed after applying.
                    let rollback_res = update_cfg(&mut |c| {
                        if let Some(prev) = previous.take() {
                            c.plugins.trusted_native.insert(uuid_s.clone(), prev);
                        } else {
                            c.plugins.trusted_native.remove(&uuid_s);
                        }
                    });
                    return match rollback_res {
                        Ok(()) => Err(PluginError::Message(err)),
                        Err(re) => Err(PluginError::Message(format!("{err}; {re}"))),
                    };
                }
                Ok(())
            }),
        )
    }
}
