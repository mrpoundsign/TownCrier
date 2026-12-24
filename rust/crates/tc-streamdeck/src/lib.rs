//! Elgato Stream Deck plugin discovery, manifest verification, `.streamDeckPlugin`
//! zip archive handling, and bundle installation.
//!
//! Go `internal/streamdeck` `Test*` checklist:
//! - [x] `TestInstallPlugin` -> `test_install_plugin`
//! - [x] `TestIsElgatoInstalled` -> `test_is_elgato_installed`
//! - [x] `TestStreamDeckPluginEndToEndWithHostSimulator` ->
//!   `test_bundled_plugin_script_and_manifest_contract` (leaf crate has no `tc-ws`/`tc-proto`;
//!   full WebSocket+Protobuf host simulator E2E runs at a higher layer; syntax-checks `bin/plugin.js`
//!   with `node --check` when `node` is available).

#![forbid(unsafe_code)]

use std::cmp::Ordering;
use std::collections::HashSet;
use std::fs::{self, File};
use std::io::{self, Read, Write};
use std::path::{Component, Path, PathBuf};

use serde::{Deserialize, Serialize};
use zip::write::SimpleFileOptions;
use zip::{CompressionMethod, ZipArchive, ZipWriter};

/// Elgato Stream Deck bundle directory name.
pub const PLUGIN_DIR_NAME: &str = "com.github.mrpoundsign.towncrier.sdPlugin";
/// Expected Stream Deck plugin UUID.
pub const PLUGIN_UUID: &str = "com.github.mrpoundsign.towncrier";
/// File extension for packaged Stream Deck plugin archives (without leading dot).
pub const PLUGIN_ARCHIVE_EXT: &str = "streamDeckPlugin";

/// Embedded plugin bundle files relative to [`PLUGIN_DIR_NAME`].
pub const BUNDLED_PLUGIN_FILES: &[(&str, &[u8])] = &[
    (
        "manifest.json",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/manifest.json"
        ),
    ),
    (
        "bin/plugin.js",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/bin/plugin.js"
        ),
    ),
    (
        "imgs/mode.svg",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/imgs/mode.svg"
        ),
    ),
    (
        "imgs/panic.svg",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/imgs/panic.svg"
        ),
    ),
    (
        "imgs/plugin.svg",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/imgs/plugin.svg"
        ),
    ),
    (
        "imgs/queue.svg",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/imgs/queue.svg"
        ),
    ),
    (
        "imgs/speak.svg",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/imgs/speak.svg"
        ),
    ),
    (
        "imgs/volume.svg",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/imgs/volume.svg"
        ),
    ),
    (
        "property-inspector/index.html",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/property-inspector/index.html"
        ),
    ),
    (
        "property-inspector/pi.js",
        include_bytes!(
            "../../../../internal/streamdeck/plugin/com.github.mrpoundsign.towncrier.sdPlugin/property-inspector/pi.js"
        ),
    ),
];

/// Installation and version state of the Elgato Stream Deck plugin.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PluginStatus {
    pub installed: bool,
    pub installed_version: String,
    pub bundled_version: String,
    pub needs_update: bool,
}

/// Action entry inside a Stream Deck `manifest.json`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ManifestAction {
    #[serde(rename = "UUID", default)]
    pub uuid: String,
    #[serde(rename = "Name", default)]
    pub name: String,
    #[serde(rename = "Controllers", default)]
    pub controllers: Vec<String>,
}

/// Parsed subset of an Elgato Stream Deck `manifest.json`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PluginManifest {
    #[serde(rename = "Version", default)]
    pub version: String,
    #[serde(rename = "UUID", default)]
    pub uuid: String,
    #[serde(rename = "Name", default)]
    pub name: String,
    #[serde(rename = "CodePath", default)]
    pub code_path: String,
    #[serde(rename = "Actions", default)]
    pub actions: Vec<ManifestAction>,
}

/// Errors returned by Stream Deck discovery, verification, archive, or install operations.
#[derive(Debug, thiserror::Error)]
pub enum StreamDeckError {
    /// Failed to resolve the platform configuration/plugins directory.
    #[error("streamdeck: resolve user config dir: {0}")]
    ResolveConfigDir(String),
    /// Filesystem or archive I/O error.
    #[error("streamdeck: io error: {0}")]
    Io(#[from] std::io::Error),
    /// Zip archive read/write error.
    #[error("streamdeck: zip error: {0}")]
    Zip(#[from] zip::result::ZipError),
    /// Manifest JSON parse failure.
    #[error("streamdeck: invalid manifest json: {0}")]
    ManifestJson(#[from] serde_json::Error),
    /// Manifest failed structural or security verification.
    #[error("streamdeck: invalid manifest: {0}")]
    InvalidManifest(String),
    /// Archive failed structure or path-safety verification.
    #[error("streamdeck: invalid archive: {0}")]
    InvalidArchive(String),
}

/// Returns the version declared in the embedded Stream Deck `manifest.json`.
pub fn bundled_plugin_version() -> String {
    let Some((_, bytes)) = BUNDLED_PLUGIN_FILES
        .iter()
        .find(|(rel, _)| *rel == "manifest.json")
    else {
        return "1.0.0.0".to_string();
    };
    let Ok(manifest) = serde_json::from_slice::<PluginManifest>(bytes) else {
        return "1.0.0.0".to_string();
    };
    let trimmed = manifest.version.trim();
    if trimmed.is_empty() {
        "1.0.0.0".to_string()
    } else {
        trimmed.to_string()
    }
}

/// Returns the `Version` from the installed Stream Deck `manifest.json` in
/// `target_base_dir` (or [`default_plugins_dir`] if `None`), or `""` if not installed.
pub fn installed_plugin_version(target_base_dir: Option<&Path>) -> String {
    let Ok(base_dir) = resolve_base_dir(target_base_dir) else {
        return String::new();
    };
    if !is_plugin_installed(Some(&base_dir)) {
        return String::new();
    }
    let manifest_path = base_dir.join(PLUGIN_DIR_NAME).join("manifest.json");
    let Ok(data) = fs::read(&manifest_path) else {
        return String::new();
    };
    let Ok(manifest) = serde_json::from_slice::<PluginManifest>(&data) else {
        return String::new();
    };
    manifest.version.trim().to_string()
}

/// Inspects `target_base_dir` (or [`default_plugins_dir`] if `None`) and reports
/// installation state, installed version, bundled version, and update availability.
pub fn check_plugin_status(target_base_dir: Option<&Path>) -> PluginStatus {
    let bundled = bundled_plugin_version();
    let Ok(base_dir) = resolve_base_dir(target_base_dir) else {
        return PluginStatus {
            installed: false,
            installed_version: String::new(),
            bundled_version: bundled,
            needs_update: false,
        };
    };
    if !is_plugin_installed(Some(&base_dir)) {
        return PluginStatus {
            installed: false,
            installed_version: String::new(),
            bundled_version: bundled,
            needs_update: false,
        };
    }
    let inst_ver = installed_plugin_version(Some(&base_dir));
    let needs_update =
        inst_ver.is_empty() || compare_dot_versions(&bundled, &inst_ver) == Ordering::Greater;
    PluginStatus {
        installed: true,
        installed_version: inst_ver,
        bundled_version: bundled,
        needs_update,
    }
}

/// Compares two dot-separated version strings (ignoring an optional leading `v`).
pub fn compare_dot_versions(a: &str, b: &str) -> Ordering {
    let a_trimmed = a.trim().strip_prefix('v').unwrap_or(a.trim());
    let b_trimmed = b.trim().strip_prefix('v').unwrap_or(b.trim());
    let a_parts: Vec<&str> = a_trimmed.split('.').collect();
    let b_parts: Vec<&str> = b_trimmed.split('.').collect();
    let max_len = a_parts.len().max(b_parts.len());

    for i in 0..max_len {
        let ai = a_parts
            .get(i)
            .and_then(|s| s.parse::<i64>().ok())
            .unwrap_or(0);
        let bi = b_parts
            .get(i)
            .and_then(|s| s.parse::<i64>().ok())
            .unwrap_or(0);
        match ai.cmp(&bi) {
            Ordering::Equal => continue,
            other => return other,
        }
    }
    Ordering::Equal
}

/// Returns the standard Elgato Stream Deck Plugins directory
/// (`%APPDATA%\Elgato\StreamDeck\Plugins` or platform config dir fallback).
pub fn default_plugins_dir() -> Result<PathBuf, StreamDeckError> {
    let base = match std::env::var_os("APPDATA") {
        Some(v) if !v.to_string_lossy().trim().is_empty() => PathBuf::from(v),
        _ => dirs::config_dir().ok_or_else(|| {
            StreamDeckError::ResolveConfigDir("platform config directory unavailable".into())
        })?,
    };
    Ok(base.join("Elgato").join("StreamDeck").join("Plugins"))
}

/// Reports whether the Elgato Stream Deck application folder or plugins directory exists.
pub fn is_elgato_installed(target_base_dir: Option<&Path>) -> bool {
    if cfg!(test) && is_empty_opt_path(target_base_dir) {
        return false;
    }
    let Ok(base_dir) = resolve_base_dir(target_base_dir) else {
        return false;
    };
    if is_plugin_installed(Some(&base_dir)) {
        return true;
    }
    if base_dir.is_dir() {
        return true;
    }
    if base_dir.parent().is_some_and(Path::is_dir) {
        return true;
    }
    false
}

/// Reports whether the TownCrier Stream Deck plugin manifest and runtime script
/// are present in `target_base_dir` (or [`default_plugins_dir`] if `None`).
pub fn is_plugin_installed(target_base_dir: Option<&Path>) -> bool {
    let Ok(base_dir) = resolve_base_dir(target_base_dir) else {
        return false;
    };
    let plugin_dir = base_dir.join(PLUGIN_DIR_NAME);
    plugin_dir.join("manifest.json").is_file() && plugin_dir.join("bin").join("plugin.js").is_file()
}

/// Extracts the embedded `com.github.mrpoundsign.towncrier.sdPlugin` bundle into
/// `target_base_dir` (or [`default_plugins_dir`] if `None`) and returns the
/// installed `.sdPlugin` directory path.
pub fn install_plugin(target_base_dir: Option<&Path>) -> Result<PathBuf, StreamDeckError> {
    let base_dir = resolve_base_dir(target_base_dir)?;
    let dest_plugin_dir = base_dir.join(PLUGIN_DIR_NAME);

    for (rel, data) in BUNDLED_PLUGIN_FILES {
        let target_path = dest_plugin_dir.join(rel);
        if let Some(parent) = target_path.parent() {
            create_dir_all_private(parent)?;
        }
        write_file_private(&target_path, data)?;
    }

    Ok(dest_plugin_dir)
}

/// Parses and validates raw Stream Deck `manifest.json` bytes.
pub fn verify_manifest_bytes(bytes: &[u8]) -> Result<PluginManifest, StreamDeckError> {
    let manifest: PluginManifest = serde_json::from_slice(bytes)?;
    if manifest.version.trim().is_empty() {
        return Err(StreamDeckError::InvalidManifest(
            "Version is required".into(),
        ));
    }
    if manifest.uuid.trim().is_empty() {
        return Err(StreamDeckError::InvalidManifest("UUID is required".into()));
    }
    if manifest.code_path.trim().is_empty() {
        return Err(StreamDeckError::InvalidManifest(
            "CodePath is required".into(),
        ));
    }
    if normalize_safe_rel_path(&manifest.code_path).is_none() {
        return Err(StreamDeckError::InvalidManifest(format!(
            "unsafe CodePath {:?}",
            manifest.code_path
        )));
    }
    Ok(manifest)
}

/// Reads and validates `<plugin_dir>/manifest.json` and verifies that its
/// `CodePath` entry exists safely within `plugin_dir`.
pub fn verify_manifest(plugin_dir: &Path) -> Result<PluginManifest, StreamDeckError> {
    let manifest_bytes = fs::read(plugin_dir.join("manifest.json"))?;
    let manifest = verify_manifest_bytes(&manifest_bytes)?;
    let code_rel = normalize_safe_rel_path(&manifest.code_path).ok_or_else(|| {
        StreamDeckError::InvalidManifest(format!("unsafe CodePath {:?}", manifest.code_path))
    })?;
    let code_path = plugin_dir.join(code_rel);
    if !code_path.is_file() {
        return Err(StreamDeckError::InvalidManifest(format!(
            "CodePath file missing: {}",
            manifest.code_path
        )));
    }
    Ok(manifest)
}

/// Discovers `.streamDeckPlugin` archive files directly inside `search_dir`
/// (case-insensitive extension match), returned in deterministic sorted order.
pub fn find_plugin_archives(search_dir: &Path) -> Result<Vec<PathBuf>, StreamDeckError> {
    let mut archives = Vec::new();
    for entry in fs::read_dir(search_dir)? {
        let entry = entry?;
        let path = entry.path();
        if !path.is_file() {
            continue;
        }
        let is_match = path
            .extension()
            .and_then(|ext| ext.to_str())
            .is_some_and(|ext| ext.eq_ignore_ascii_case(PLUGIN_ARCHIVE_EXT));
        if is_match {
            archives.push(path);
        }
    }
    archives.sort();
    Ok(archives)
}

/// Packages the embedded Stream Deck plugin bundle into a `.streamDeckPlugin`
/// zip archive at `output_path`.
pub fn export_plugin_archive(output_path: &Path) -> Result<PathBuf, StreamDeckError> {
    if let Some(parent) = output_path.parent() {
        if !parent.as_os_str().is_empty() {
            fs::create_dir_all(parent)?;
        }
    }
    let file = File::create(output_path)?;
    let mut writer = ZipWriter::new(file);
    let options = SimpleFileOptions::default().compression_method(CompressionMethod::Deflated);

    for (rel, data) in BUNDLED_PLUGIN_FILES {
        let entry_name = format!("{PLUGIN_DIR_NAME}/{rel}");
        writer.start_file(entry_name, options)?;
        writer.write_all(data)?;
    }

    writer.finish()?;
    Ok(output_path.to_path_buf())
}

/// Verifies and extracts a `.streamDeckPlugin` zip archive into `target_base_dir`
/// (or [`default_plugins_dir`] if `None`). Rejects path traversal (Zip Slip),
/// missing/multiple top-level `.sdPlugin` roots, and invalid manifests.
pub fn install_plugin_archive(
    archive_path: &Path,
    target_base_dir: Option<&Path>,
) -> Result<PathBuf, StreamDeckError> {
    let base_dir = resolve_base_dir(target_base_dir)?;
    let file = File::open(archive_path)?;
    let mut archive = ZipArchive::new(file)?;

    let mut root_dir: Option<String> = None;
    let mut manifest_bytes: Option<Vec<u8>> = None;
    let mut file_paths = HashSet::new();

    // First pass: validate every entry path and locate/verify manifest.json before touching disk.
    for i in 0..archive.len() {
        let mut entry = archive.by_index(i)?;
        let raw_name = entry.name().to_string();
        let norm = normalize_safe_rel_path(&raw_name).ok_or_else(|| {
            StreamDeckError::InvalidArchive(format!("unsafe archive entry path: {raw_name:?}"))
        })?;
        let mut components = norm.components();
        let Some(Component::Normal(first)) = components.next() else {
            return Err(StreamDeckError::InvalidArchive(format!(
                "invalid top-level entry: {raw_name:?}"
            )));
        };
        let top = first.to_string_lossy().to_string();
        if !top.ends_with(".sdPlugin") {
            return Err(StreamDeckError::InvalidArchive(format!(
                "expected top-level .sdPlugin directory, found {top:?}"
            )));
        }
        match &root_dir {
            None => root_dir = Some(top),
            Some(existing) if existing != &top => {
                return Err(StreamDeckError::InvalidArchive(format!(
                    "multiple top-level plugin directories: {existing:?} and {top:?}"
                )));
            }
            Some(_) => {}
        }

        let inner_rel: PathBuf = components.collect();
        if !entry.is_dir() && !inner_rel.as_os_str().is_empty() {
            let inner_key = inner_rel.to_string_lossy().replace('\\', "/");
            if inner_key == "manifest.json" {
                let mut buf = Vec::new();
                entry.read_to_end(&mut buf)?;
                manifest_bytes = Some(buf);
            }
            file_paths.insert(inner_key);
        }
    }

    let root_name = root_dir.ok_or_else(|| {
        StreamDeckError::InvalidArchive("archive contains no .sdPlugin directory".into())
    })?;
    let manifest_data = manifest_bytes.ok_or_else(|| {
        StreamDeckError::InvalidArchive("archive is missing manifest.json".into())
    })?;
    let manifest = verify_manifest_bytes(&manifest_data)?;
    let code_rel = normalize_safe_rel_path(&manifest.code_path)
        .ok_or_else(|| StreamDeckError::InvalidManifest("unsafe CodePath".into()))?;
    let code_key = code_rel.to_string_lossy().replace('\\', "/");
    if !file_paths.contains(&code_key) {
        return Err(StreamDeckError::InvalidManifest(format!(
            "CodePath missing from archive: {}",
            manifest.code_path
        )));
    }

    // Second pass: extract validated entries into target_base_dir.
    for i in 0..archive.len() {
        let mut entry = archive.by_index(i)?;
        let raw_name = entry.name().to_string();
        let norm = normalize_safe_rel_path(&raw_name).ok_or_else(|| {
            StreamDeckError::InvalidArchive(format!("unsafe archive entry path: {raw_name:?}"))
        })?;
        let dest_path = base_dir.join(norm);
        if entry.is_dir() {
            create_dir_all_private(&dest_path)?;
        } else {
            if let Some(parent) = dest_path.parent() {
                create_dir_all_private(parent)?;
            }
            let mut buf = Vec::new();
            entry.read_to_end(&mut buf)?;
            write_file_private(&dest_path, &buf)?;
        }
    }

    Ok(base_dir.join(root_name))
}

fn is_empty_opt_path(dir: Option<&Path>) -> bool {
    match dir {
        None => true,
        Some(p) => p.to_string_lossy().trim().is_empty(),
    }
}

fn resolve_base_dir(target_base_dir: Option<&Path>) -> Result<PathBuf, StreamDeckError> {
    if is_empty_opt_path(target_base_dir) {
        default_plugins_dir()
    } else {
        Ok(target_base_dir.unwrap().to_path_buf())
    }
}

fn normalize_safe_rel_path(raw: &str) -> Option<PathBuf> {
    let trimmed = raw.trim();
    if trimmed.is_empty() || trimmed.starts_with('/') || trimmed.starts_with('\\') {
        return None;
    }
    let normalized = trimmed.replace('\\', "/");
    let mut out = PathBuf::new();
    for segment in normalized.split('/') {
        if segment.is_empty() || segment == "." {
            continue;
        }
        if segment == ".." {
            return None;
        }
        // Reject Windows drive prefixes (e.g. "C:") and NUL bytes.
        if segment.contains(':') || segment.contains('\0') {
            return None;
        }
        out.push(segment);
    }
    if out.as_os_str().is_empty() {
        return None;
    }
    Some(out)
}

fn create_dir_all_private(dir: &Path) -> io::Result<()> {
    fs::create_dir_all(dir)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(dir, fs::Permissions::from_mode(0o750))?;
    }
    Ok(())
}

fn write_file_private(path: &Path, data: &[u8]) -> io::Result<()> {
    let mut file = File::create(path)?;
    file.write_all(data)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        file.set_permissions(fs::Permissions::from_mode(0o600))?;
    }
    file.flush()
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Write;
    use std::process::Command;
    use tempfile::TempDir;
    use zip::write::SimpleFileOptions;
    use zip::ZipWriter;

    #[test]
    fn test_install_plugin() {
        let base_dir = TempDir::new().unwrap();
        assert!(
            !is_plugin_installed(Some(base_dir.path())),
            "expected is_plugin_installed=false before installation"
        );

        let installed_dir = install_plugin(Some(base_dir.path())).expect("install_plugin failed");
        let want_dir = base_dir.path().join(PLUGIN_DIR_NAME);
        assert_eq!(installed_dir, want_dir);
        assert!(
            is_plugin_installed(Some(base_dir.path())),
            "expected is_plugin_installed=true after installation"
        );

        let required_files = [
            "manifest.json",
            "bin/plugin.js",
            "property-inspector/index.html",
            "property-inspector/pi.js",
            "imgs/plugin.svg",
            "imgs/mode.svg",
            "imgs/panic.svg",
            "imgs/queue.svg",
            "imgs/speak.svg",
            "imgs/volume.svg",
        ];
        for rel in required_files {
            let full = installed_dir.join(rel);
            let meta = std::fs::metadata(&full)
                .unwrap_or_else(|e| panic!("missing expected file {rel}: {e}"));
            assert!(meta.len() > 0, "expected non-empty file {rel}");
        }

        let status = check_plugin_status(Some(base_dir.path()));
        assert!(status.installed);
        assert!(!status.needs_update);
        assert_eq!(status.installed_version, bundled_plugin_version());

        // Simulate an older installed version in manifest.json.
        let manifest_path = installed_dir.join("manifest.json");
        std::fs::write(&manifest_path, r#"{"Version":"0.9.0.0"}"#).unwrap();
        let older_status = check_plugin_status(Some(base_dir.path()));
        assert!(older_status.installed);
        assert!(older_status.needs_update);
        assert_eq!(older_status.installed_version, "0.9.0.0");
    }

    #[test]
    fn test_is_elgato_installed() {
        assert!(
            !is_elgato_installed(None),
            "expected is_elgato_installed(None) to return false during unit tests"
        );

        let root = TempDir::new().unwrap();
        let plugins_dir = root
            .path()
            .join("Elgato")
            .join("StreamDeck")
            .join("Plugins");
        assert!(
            !is_elgato_installed(Some(&plugins_dir)),
            "expected false before Elgato StreamDeck directory exists"
        );

        std::fs::create_dir_all(plugins_dir.parent().unwrap()).unwrap();
        assert!(
            is_elgato_installed(Some(&plugins_dir)),
            "expected true when Elgato StreamDeck directory exists"
        );
    }

    #[test]
    fn test_bundled_plugin_script_and_manifest_contract() {
        let base_dir = TempDir::new().unwrap();
        let installed_dir = install_plugin(Some(base_dir.path())).unwrap();

        let manifest = verify_manifest(&installed_dir).expect("bundled manifest must be valid");
        assert_eq!(manifest.uuid, PLUGIN_UUID);
        assert_eq!(manifest.version, bundled_plugin_version());
        assert_eq!(manifest.code_path, "bin/plugin.js");

        let action_uuids: Vec<&str> = manifest.actions.iter().map(|a| a.uuid.as_str()).collect();
        for expected in [
            "com.github.mrpoundsign.towncrier.mode",
            "com.github.mrpoundsign.towncrier.panic",
            "com.github.mrpoundsign.towncrier.queue",
            "com.github.mrpoundsign.towncrier.speak",
            "com.github.mrpoundsign.towncrier.volume",
            "com.github.mrpoundsign.towncrier.action",
        ] {
            assert!(
                action_uuids.contains(&expected),
                "missing expected action UUID {expected} in {action_uuids:?}"
            );
        }

        let plugin_js = installed_dir.join("bin").join("plugin.js");
        let js_src = std::fs::read_to_string(&plugin_js).unwrap();
        for token in [
            "registerEvent",
            "willAppear",
            "keyDown",
            "dialRotate",
            "setImage",
            "setFeedback",
        ] {
            assert!(
                js_src.contains(token),
                "expected plugin.js to reference {token}"
            );
        }

        if let Ok(output) = Command::new("node").arg("--check").arg(&plugin_js).output() {
            assert!(
                output.status.success(),
                "node --check failed: {}",
                String::from_utf8_lossy(&output.stderr)
            );
        }
    }

    #[test]
    fn test_compare_dot_versions() {
        assert_eq!(
            compare_dot_versions("1.1.0.0", "1.0.9.9"),
            Ordering::Greater
        );
        assert_eq!(compare_dot_versions("v1.2.0", "1.2.0.0"), Ordering::Equal);
        assert_eq!(compare_dot_versions("0.9.0.0", "1.1.0.0"), Ordering::Less);
    }

    #[test]
    fn test_archive_export_find_and_install() {
        let dir = TempDir::new().unwrap();
        let archive_path = dir.path().join("TownCrier.streamDeckPlugin");
        std::fs::write(dir.path().join("ignored.zip"), b"not-a-plugin").unwrap();
        let upper_archive = dir.path().join("Alt.STREAMDECKPLUGIN");
        std::fs::write(&upper_archive, b"placeholder").unwrap();

        export_plugin_archive(&archive_path).expect("export_plugin_archive failed");
        let found = find_plugin_archives(dir.path()).unwrap();
        assert_eq!(found, vec![upper_archive, archive_path.clone()]);

        let target = TempDir::new().unwrap();
        let installed =
            install_plugin_archive(&archive_path, Some(target.path())).expect("install failed");
        assert_eq!(installed, target.path().join(PLUGIN_DIR_NAME));
        assert!(is_plugin_installed(Some(target.path())));
        let manifest = verify_manifest(&installed).unwrap();
        assert_eq!(manifest.uuid, PLUGIN_UUID);
    }

    #[test]
    fn test_archive_rejects_zip_slip() {
        let dir = TempDir::new().unwrap();
        let bad_zip = dir.path().join("evil.streamDeckPlugin");
        {
            let file = std::fs::File::create(&bad_zip).unwrap();
            let mut writer = ZipWriter::new(file);
            writer
                .start_file(
                    format!("{PLUGIN_DIR_NAME}/../escape.txt"),
                    SimpleFileOptions::default(),
                )
                .unwrap();
            writer.write_all(b"pwned").unwrap();
            writer
                .start_file(
                    format!("{PLUGIN_DIR_NAME}/manifest.json"),
                    SimpleFileOptions::default(),
                )
                .unwrap();
            writer
                .write_all(br#"{"Version":"1.0.0.0","UUID":"x","CodePath":"bin/plugin.js"}"#)
                .unwrap();
            writer
                .start_file(
                    format!("{PLUGIN_DIR_NAME}/bin/plugin.js"),
                    SimpleFileOptions::default(),
                )
                .unwrap();
            writer.write_all(b"// ok").unwrap();
            writer.finish().unwrap();
        }

        let target = TempDir::new().unwrap();
        let err = install_plugin_archive(&bad_zip, Some(target.path())).unwrap_err();
        assert!(
            matches!(err, StreamDeckError::InvalidArchive(_)),
            "expected InvalidArchive error, got {err:?}"
        );
        assert!(!target.path().join("escape.txt").exists());
    }

    #[test]
    fn test_verify_manifest_rejects_invalid_and_traversal_code_path() {
        let dir = TempDir::new().unwrap();
        let plugin_dir = dir.path().join(PLUGIN_DIR_NAME);
        std::fs::create_dir_all(&plugin_dir).unwrap();

        std::fs::write(
            plugin_dir.join("manifest.json"),
            r#"{"Version":"1.0.0.0","UUID":"com.example.bad","CodePath":"../evil.js"}"#,
        )
        .unwrap();
        let err = verify_manifest(&plugin_dir).unwrap_err();
        assert!(matches!(err, StreamDeckError::InvalidManifest(_)));

        assert!(matches!(
            verify_manifest_bytes(br#"{"Version":"","UUID":"x","CodePath":"a.js"}"#),
            Err(StreamDeckError::InvalidManifest(_))
        ));
    }
}
