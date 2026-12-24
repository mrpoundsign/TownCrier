//! Portable configuration backup export/import, secret scrubbing, and automatic
//! pre-migration schema backup rotation/downgrade detection.
//!
//! Ported from Go `pkg/config/backup.go`.

use crate::config::{
    check_test_path_write_allowed, migrate, normalize_overlay_mode, normalize_translation_provider,
    parse_config_bytes_onto_default, save, viewer_key, Config, LiveLogPreset, CURRENT_VERSION,
    MAX_CONFIG_BACKUPS,
};
use crate::error::{ConfigError, Result};
use crate::time_util::{
    format_backup_timestamp_now, format_rfc3339_utc, parse_canonical_backup_timestamp,
    parse_legacy_backup_timestamp,
};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};
use std::time::SystemTime;

/// Identifies a portable TownCrier configuration backup bundle.
pub const BACKUP_FORMAT: &str = "towncrier-config-backup";

/// Envelope version for `BackupBundle` JSON files.
pub const CURRENT_BUNDLE_VERSION: i32 = 1;

/// Merges selected portable sections into the active configuration.
pub const IMPORT_MODE_SELECTIVE_MERGE: &str = "selective_merge";

/// Replaces the active configuration with the backup configuration.
pub const IMPORT_MODE_FULL_RESTORE: &str = "full_restore";

/// Wraps an exported `Config` with metadata and schema versioning.
/// Sensitive tokens and API keys are scrubbed prior to serialization.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct BackupBundle {
    pub format: String,
    pub bundle_version: i32,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub app_version: String,
    pub schema_version: i32,
    /// RFC3339 UTC timestamp string (compatible with Go `time.Time` JSON serialization).
    #[serde(default)]
    pub exported_at: String,
    pub config: Config,
}

/// Human-readable item counts for the Import Backup confirmation dialog.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct BackupSummary {
    pub app_version: String,
    pub schema_version: i32,
    pub exported_at: String,
    pub viewer_count: usize,
    pub blocked_word_count: usize,
    pub custom_bot_count: usize,
    pub live_log_preset_count: usize,
    pub configured_platforms: Vec<String>,
    pub required_models: Vec<String>,
}

/// Controls how [`apply_backup`] merges or restores a `BackupBundle` into the current `Config`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ImportOptions {
    pub mode: String,
    pub include_viewers: bool,
    pub include_blocked_words_and_bots: bool,
    pub include_chat_rules_and_platforms: bool,
    pub include_live_logs: bool,
    pub include_translation: bool,
    pub preserve_machine_paths: bool,
}

impl Default for ImportOptions {
    fn default() -> Self {
        default_import_options()
    }
}

/// Recommended defaults for importing a configuration backup across PCs.
pub fn default_import_options() -> ImportOptions {
    ImportOptions {
        mode: IMPORT_MODE_SELECTIVE_MERGE.to_string(),
        include_viewers: true,
        include_blocked_words_and_bots: true,
        include_chat_rules_and_platforms: true,
        include_live_logs: true,
        include_translation: true,
        preserve_machine_paths: true,
    }
}

/// Returns a deep clone of `cfg` with all inline API keys and auth tokens removed.
pub fn scrub_secrets(cfg: &Config) -> Config {
    let mut clean = cfg.clone();
    clean.websocket.auth_token.clear();
    clean.remote.auth_token.clear();
    clean.translation.api_key.clear();
    for p in &mut clean.translation.providers {
        p.api_key.clear();
    }
    clean
}

/// Serializes a sanitized configuration into a pretty-printed `BackupBundle` JSON document.
pub fn export_backup(cfg: &Config, app_version: &str) -> Result<Vec<u8>> {
    let mut clean = scrub_secrets(cfg);
    if clean.version <= 0 {
        clean.version = CURRENT_VERSION;
    }
    let bundle = BackupBundle {
        format: BACKUP_FORMAT.to_string(),
        bundle_version: CURRENT_BUNDLE_VERSION,
        app_version: app_version.trim().to_string(),
        schema_version: clean.version,
        exported_at: format_rfc3339_utc(SystemTime::now()),
        config: clean,
    };
    serde_json::to_vec_pretty(&bundle)
        .map_err(|e| ConfigError::Json("marshal backup bundle".to_string(), e))
}

/// Writes a sanitized configuration backup bundle atomically to `path`.
pub fn write_backup_file(path: &Path, cfg: &Config, app_version: &str) -> Result<()> {
    if path.to_string_lossy().trim().is_empty() {
        return Err(ConfigError::InvalidInput(
            "cannot write backup: explicit path must be provided".to_string(),
        ));
    }
    check_test_path_write_allowed(path)?;

    let data = export_backup(cfg, app_version)?;
    let dir = path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    std::fs::create_dir_all(dir)
        .map_err(|e| ConfigError::Io("create backup directory".to_string(), e))?;

    let tmp_file = dir.join(format!(".backup.tmp.{}", std::process::id()));
    std::fs::write(&tmp_file, &data)
        .map_err(|e| ConfigError::Io("write temporary backup".to_string(), e))?;

    if let Err(e) = std::fs::rename(&tmp_file, path) {
        let _ = std::fs::remove_file(&tmp_file);
        return Err(ConfigError::Io("atomic rename backup".to_string(), e));
    }
    Ok(())
}

/// Parses either a `BackupBundle` JSON envelope or a raw `Config` JSON file.
pub fn parse_backup(data: &[u8]) -> Result<BackupBundle> {
    let text = std::str::from_utf8(data)
        .map_err(|e| ConfigError::InvalidInput(format!("invalid UTF-8 backup data: {e}")))?;
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return Err(ConfigError::InvalidInput(
            "backup file is empty".to_string(),
        ));
    }

    let val: serde_json::Value = serde_json::from_str(trimmed)
        .map_err(|e| ConfigError::Json("invalid backup JSON".to_string(), e))?;
    let obj = val
        .as_object()
        .ok_or_else(|| ConfigError::InvalidInput("backup JSON must be an object".to_string()))?;

    let format = obj
        .get("format")
        .and_then(serde_json::Value::as_str)
        .unwrap_or("");
    let bundle_ver = obj
        .get("bundle_version")
        .and_then(serde_json::Value::as_i64)
        .unwrap_or(0) as i32;
    let bundle_ver = if bundle_ver <= 0 {
        CURRENT_BUNDLE_VERSION
    } else {
        bundle_ver
    };
    let app_ver = obj
        .get("app_version")
        .and_then(serde_json::Value::as_str)
        .unwrap_or("")
        .to_string();
    let mut schema_ver = obj
        .get("schema_version")
        .and_then(serde_json::Value::as_i64)
        .unwrap_or(0) as i32;
    let exported_at = obj
        .get("exported_at")
        .and_then(serde_json::Value::as_str)
        .unwrap_or("")
        .to_string();

    let has_config_key = obj.contains_key("config");
    let raw_cfg_bytes = if format == BACKUP_FORMAT || has_config_key {
        if !format.is_empty() && format != BACKUP_FORMAT {
            return Err(ConfigError::UnsupportedFormat(format!(
                "unsupported backup format {format:?}"
            )));
        }
        let cfg_val = obj.get("config").filter(|v| !v.is_null()).ok_or_else(|| {
            ConfigError::InvalidInput("backup bundle is missing 'config' object".to_string())
        })?;
        serde_json::to_vec(cfg_val)
            .map_err(|e| ConfigError::Json("encode backup config payload".to_string(), e))?
    } else {
        let version_field = obj
            .get("version")
            .and_then(serde_json::Value::as_i64)
            .unwrap_or(0);
        if version_field > 0
            || obj.contains_key("tts")
            || obj.contains_key("platforms")
            || obj.contains_key("viewers")
        {
            schema_ver = version_field as i32;
            trimmed.as_bytes().to_vec()
        } else {
            return Err(ConfigError::UnsupportedFormat(
                "unrecognized JSON file: not a TownCrier backup or config.json".to_string(),
            ));
        }
    };

    let mut cfg = parse_config_bytes_onto_default(&raw_cfg_bytes)?;
    if schema_ver <= 0 {
        schema_ver = cfg.version;
    }
    if schema_ver <= 0 {
        schema_ver = 1;
    }
    cfg.loaded_schema_version = schema_ver;
    migrate(&mut cfg)?;
    let mut cfg = scrub_secrets(&cfg);
    cfg.loaded_schema_version = schema_ver;

    Ok(BackupBundle {
        format: BACKUP_FORMAT.to_string(),
        bundle_version: bundle_ver,
        app_version: app_ver,
        schema_version: schema_ver,
        exported_at,
        config: cfg,
    })
}

/// Reads and validates a `BackupBundle` from disk.
pub fn read_backup_file(path: &Path) -> Result<BackupBundle> {
    if path.to_string_lossy().trim().is_empty() {
        return Err(ConfigError::InvalidInput(
            "backup file path cannot be empty".to_string(),
        ));
    }
    let data =
        std::fs::read(path).map_err(|e| ConfigError::Io("read backup file".to_string(), e))?;
    parse_backup(&data)
}

/// Computes human-readable item counts and metadata for a parsed `BackupBundle`.
pub fn summarize_backup(bundle: &BackupBundle) -> BackupSummary {
    let cfg = &bundle.config;
    let mut configured_platforms = Vec::new();
    for key in ["twitch", "youtube", "tiktok", "kick"] {
        if let Some(p) = cfg.platforms.get(key) {
            if p.enabled || !p.account_name.trim().is_empty() || p.ever_enabled {
                configured_platforms.push(key.to_string());
            }
        }
    }
    BackupSummary {
        app_version: bundle.app_version.clone(),
        schema_version: bundle.schema_version,
        exported_at: bundle.exported_at.clone(),
        viewer_count: cfg.viewers.len(),
        blocked_word_count: cfg.safety.blocked_words.len(),
        custom_bot_count: cfg.bots.custom_bots.len(),
        live_log_preset_count: cfg.logging.live_logs.len(),
        configured_platforms,
        required_models: cfg.tts.effective_enabled_models(),
    }
}

/// Merges or restores `bundle` onto `current` according to `opts`.
/// Neither `current` nor `bundle` is mutated.
pub fn apply_backup(
    current: &Config,
    bundle: &BackupBundle,
    opts: &ImportOptions,
) -> Result<Config> {
    let cur = current.clone();
    let inc = bundle.config.clone();

    let mode = opts.mode.trim().to_lowercase();
    let mode = if mode.is_empty() {
        IMPORT_MODE_SELECTIVE_MERGE
    } else {
        mode.as_str()
    };

    if mode == IMPORT_MODE_FULL_RESTORE {
        let mut out = inc;
        restore_preserved_secrets(&cur, &mut out);
        if opts.preserve_machine_paths {
            restore_machine_specific_settings(&cur, &mut out);
        }
        migrate(&mut out)?;
        out.loaded_schema_version = CURRENT_VERSION;
        return Ok(out);
    }

    let mut out = cur.clone();

    if opts.include_viewers {
        for (k, mut v) in inc.viewers {
            let accs = v.effective_accounts();
            if !accs.is_empty() && v.user_id.is_empty() {
                v.platform = accs[0].platform.clone();
                v.user_id = accs[0].user_id.clone();
            }
            v.accounts = accs;
            let mut key = viewer_key(&v.platform, &v.user_id);
            if key == ":" || v.user_id.is_empty() {
                key = k.trim().to_lowercase();
            }
            out.viewers.insert(key, v);
        }
    }

    if opts.include_blocked_words_and_bots {
        out.safety.blocked_words = merge_string_list_case_insensitive(
            &out.safety.blocked_words,
            &inc.safety.blocked_words,
        );
        if inc.safety.block_default_bad_words {
            out.safety.block_default_bad_words = true;
        }
        out.bots.custom_bots =
            merge_string_list_lower(&out.bots.custom_bots, &inc.bots.custom_bots);
        out.bots.ignore_known_bots = inc.bots.ignore_known_bots;
        out.bots.ignore_broadcaster = inc.bots.ignore_broadcaster;
    }

    if opts.include_chat_rules_and_platforms {
        out.global_chat_rules = inc.global_chat_rules;
        if !inc.platforms.is_empty() {
            let mut cloned = BTreeMap::new();
            for (k, mut p) in inc.platforms {
                if let Some(cur_plat) = cur.platforms.get(&k) {
                    if p.account_name.trim().is_empty() && !cur_plat.account_name.trim().is_empty()
                    {
                        p.account_name = cur_plat.account_name.clone();
                    }
                }
                cloned.insert(k, p);
            }
            out.platforms = cloned;
        }
    }

    if opts.include_live_logs {
        out.logging.live_logs =
            merge_live_log_presets(&out.logging.live_logs, &inc.logging.live_logs);
    }

    if opts.include_translation {
        out.translation = inc.translation;
        out.voice_subtitles = inc.voice_subtitles;
        out.websocket.subtitles_overlay_enabled = inc.websocket.subtitles_overlay_enabled;
        if !inc.websocket.overlay_mode.is_empty() {
            out.websocket.overlay_mode =
                normalize_overlay_mode(&inc.websocket.overlay_mode).to_string();
        }
        if opts.preserve_machine_paths {
            out.translation.chime_sound_path = cur.translation.chime_sound_path.clone();
            out.voice_subtitles.compute_device = cur.voice_subtitles.compute_device.clone();
            out.voice_subtitles.use_gpu = cur.voice_subtitles.use_gpu;
            out.voice_subtitles.num_threads = cur.voice_subtitles.num_threads;
        }
        restore_preserved_translation_secrets(&cur, &mut out);
    }

    migrate(&mut out)?;
    out.loaded_schema_version = CURRENT_VERSION;
    Ok(out)
}

fn restore_preserved_secrets(cur: &Config, out: &mut Config) {
    if out.websocket.auth_token.trim().is_empty() {
        out.websocket.auth_token = cur.websocket.auth_token.clone();
    }
    restore_preserved_translation_secrets(cur, out);
}

fn restore_preserved_translation_secrets(cur: &Config, out: &mut Config) {
    if out.translation.api_key.trim().is_empty() {
        out.translation.api_key = cur.translation.api_key.clone();
    }
    let mut cur_keys = BTreeMap::new();
    for p in &cur.translation.providers {
        if !p.api_key.trim().is_empty() {
            cur_keys.insert(
                normalize_translation_provider(&p.provider),
                p.api_key.clone(),
            );
        }
    }
    for p in &mut out.translation.providers {
        let prov = normalize_translation_provider(&p.provider);
        if p.api_key.trim().is_empty() {
            if let Some(k) = cur_keys.get(prov) {
                p.api_key = k.clone();
            }
        }
    }
}

pub(crate) fn restore_machine_specific_settings(cur: &Config, out: &mut Config) {
    out.audio.device_id = cur.audio.device_id.clone();
    out.audio.device_name = cur.audio.device_name.clone();
    let cur_outputs_by_id: BTreeMap<String, _> = cur
        .audio
        .outputs
        .iter()
        .filter_map(|co| {
            let id = co.id.trim().to_lowercase();
            (!id.is_empty()).then_some((id, co))
        })
        .collect();
    if out.audio.outputs.is_empty() && !cur.audio.outputs.is_empty() {
        out.audio.outputs = cur.audio.outputs.clone();
    } else {
        for o in &mut out.audio.outputs {
            if let Some(co) = cur_outputs_by_id.get(&o.id.trim().to_lowercase()) {
                o.device_id = co.device_id.clone();
                o.device_name = co.device_name.clone();
            }
        }
    }
    out.audio.mic_device_id = cur.audio.mic_device_id.clone();
    out.audio.mic_device_name = cur.audio.mic_device_name.clone();
    out.tts.model_path = cur.tts.model_path.clone();
    out.tts.use_gpu = cur.tts.use_gpu;
    out.tts.kokoro_compute_mode = cur.tts.kokoro_compute_mode.clone();
    out.tts.num_threads = cur.tts.num_threads;
    out.tts.preset = cur.tts.preset.clone();
    out.tts.alert_sound_path = cur.tts.alert_sound_path.clone();
    out.voice_subtitles.compute_device = cur.voice_subtitles.compute_device.clone();
    out.voice_subtitles.use_gpu = cur.voice_subtitles.use_gpu;
    out.voice_subtitles.num_threads = cur.voice_subtitles.num_threads;
    out.translation.chime_sound_path = cur.translation.chime_sound_path.clone();
    out.logging.db_path = cur.logging.db_path.clone();
}

fn merge_string_list_case_insensitive(existing: &[String], incoming: &[String]) -> Vec<String> {
    let mut seen = BTreeSet::new();
    let mut out = Vec::with_capacity(existing.len() + incoming.len());
    for s in existing.iter().chain(incoming.iter()) {
        let trimmed = s.trim();
        if trimmed.is_empty() {
            continue;
        }
        if seen.insert(trimmed.to_lowercase()) {
            out.push(trimmed.to_string());
        }
    }
    out
}

fn merge_string_list_lower(existing: &[String], incoming: &[String]) -> Vec<String> {
    let mut seen = BTreeSet::new();
    let mut out = Vec::with_capacity(existing.len() + incoming.len());
    for s in existing.iter().chain(incoming.iter()) {
        let trimmed = s.trim();
        let trimmed = trimmed.strip_prefix('@').unwrap_or(trimmed).to_lowercase();
        if trimmed.is_empty() {
            continue;
        }
        if seen.insert(trimmed.clone()) {
            out.push(trimmed);
        }
    }
    out
}

fn merge_live_log_presets(
    existing: &[LiveLogPreset],
    incoming: &[LiveLogPreset],
) -> Vec<LiveLogPreset> {
    let mut out = existing.to_vec();
    for inc in incoming {
        let inc_id = inc.id.trim();
        let inc_name = inc.name.trim().to_lowercase();
        let matched = out.iter().position(|cur| {
            (!inc_id.is_empty() && cur.id.trim().eq_ignore_ascii_case(inc_id))
                || (!inc_name.is_empty() && cur.name.trim().to_lowercase() == inc_name)
        });
        if let Some(idx) = matched {
            out[idx] = inc.clone();
        } else {
            out.push(inc.clone());
        }
    }
    out
}

/// Describes an automatic pre-migration schema backup file on disk.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SchemaBackupInfo {
    pub path: PathBuf,
    pub schema_version: i32,
    pub created_at: Option<SystemTime>,
    pub size_bytes: u64,
}

fn config_stem(config_path: &Path) -> String {
    config_path
        .file_stem()
        .and_then(|s| s.to_str())
        .filter(|s| !s.is_empty())
        .unwrap_or("config")
        .to_string()
}

/// Writes a timestamped schema-versioned backup (`<stem>.YYYY-MM-DD-HHMMSS[-seq]-v<ver>.json`).
pub fn create_config_backup_snapshot(
    config_path: &Path,
    raw_data: &[u8],
    old_version: i32,
) -> Result<()> {
    create_pre_migration_config_backup(config_path, raw_data, old_version)
}

pub(crate) fn create_pre_migration_config_backup(
    config_path: &Path,
    raw_data: &[u8],
    old_version: i32,
) -> Result<()> {
    if config_path.to_string_lossy().trim().is_empty() || raw_data.is_empty() {
        return Ok(());
    }
    check_test_path_write_allowed(config_path)?;
    let old_version = if old_version <= 0 { 1 } else { old_version };

    let dir = config_path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    let stem = config_stem(config_path);

    std::fs::create_dir_all(dir)
        .map_err(|e| ConfigError::Io("create backup dir".to_string(), e))?;

    let ts = format_backup_timestamp_now();
    let mut backup_path = dir.join(format!("{stem}.{ts}-v{old_version}.json"));
    let mut seq = 1u32;
    while backup_path.exists() {
        backup_path = dir.join(format!("{stem}.{ts}-{seq}-v{old_version}.json"));
        seq += 1;
    }

    std::fs::write(&backup_path, raw_data)
        .map_err(|e| ConfigError::Io("write schema backup".to_string(), e))?;

    prune_old_config_backups(dir, &stem, MAX_CONFIG_BACKUPS)
}

/// Extracts schema version and UTC timestamp from canonical or legacy schema backup filenames.
pub fn parse_schema_backup_filename(
    file_name: &str,
    stem: &str,
    suffix: &str,
) -> Option<(i32, Option<SystemTime>)> {
    // Format 1 (canonical): <stem>.YYYY-MM-DD-HHMMSS[-seq]-v<ver>.json
    let dot_prefix = format!("{stem}.");
    let config_json = format!("{stem}.json");
    if let Some(after) = file_name.strip_prefix(&dot_prefix) {
        if file_name.ends_with(".json")
            && !file_name.ends_with(".bak.json")
            && file_name != config_json
        {
            if let Some(mid) = after.strip_suffix(".json") {
                if let Some(v_idx) = mid.rfind("-v") {
                    if v_idx > 0 {
                        let ts_part = &mid[..v_idx];
                        let ver_str = &mid[v_idx + 2..];
                        if let Ok(ver) = ver_str.parse::<i32>() {
                            if ver > 0 {
                                if let Some(t) = parse_canonical_backup_timestamp(ts_part) {
                                    return Some((ver, Some(t)));
                                }
                            }
                        }
                    }
                }
            }
        }
    }

    // Format 2 (legacy): <stem>.v<ver>.<ts><suffix>
    let prefix = format!("{stem}.v");
    let after = file_name.strip_prefix(&prefix)?;
    let mid = after.strip_suffix(suffix)?;
    let (ver_str, ts_part) = mid.split_once('.')?;
    if ver_str.is_empty() || ts_part.is_empty() {
        return None;
    }
    let ver = ver_str.parse::<i32>().ok()?;
    if ver <= 0 {
        return None;
    }
    let mut parts = ts_part.split('-');
    let parsed_time = match (parts.next(), parts.next()) {
        (Some(d), Some(t)) => parse_legacy_backup_timestamp(d, t),
        _ => None,
    };
    Some((ver, parsed_time))
}

/// Returns all automatic schema backups for `config_path`, sorted newest-first.
pub fn list_config_backups(config_path: &Path) -> Result<Vec<SchemaBackupInfo>> {
    let raw = config_path.to_string_lossy();
    if raw.trim().is_empty() || raw == "memory" {
        return Ok(Vec::new());
    }
    let dir = config_path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    let stem = config_stem(config_path);

    let entries = match std::fs::read_dir(dir) {
        Ok(e) => e,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(e) => return Err(ConfigError::Io("read backup directory".to_string(), e)),
    };

    let mut infos = Vec::new();
    for entry in entries.flatten() {
        let Ok(ft) = entry.file_type() else { continue };
        if ft.is_dir() {
            continue;
        }
        let name = entry.file_name();
        let Some(name_str) = name.to_str() else {
            continue;
        };
        let Some((ver, mut ts)) = parse_schema_backup_filename(name_str, &stem, ".bak.json") else {
            continue;
        };
        let mut size_bytes = 0u64;
        if let Ok(meta) = entry.metadata() {
            size_bytes = meta.len();
            if ts.is_none() {
                ts = meta.modified().ok();
            }
        }
        infos.push(SchemaBackupInfo {
            path: entry.path(),
            schema_version: ver,
            created_at: ts,
            size_bytes,
        });
    }

    infos.sort_by(|a, b| {
        b.created_at
            .cmp(&a.created_at)
            .then_with(|| b.path.cmp(&a.path))
    });
    Ok(infos)
}

fn prune_old_config_backups(dir: &Path, stem: &str, keep: usize) -> Result<()> {
    let keep = if keep == 0 { MAX_CONFIG_BACKUPS } else { keep };
    let entries = std::fs::read_dir(dir)
        .map_err(|e| ConfigError::Io("read backup directory for pruning".to_string(), e))?;

    let mut all: Vec<(String, i32)> = Vec::new();
    for entry in entries.flatten() {
        let Ok(ft) = entry.file_type() else { continue };
        if ft.is_dir() {
            continue;
        }
        let name = entry.file_name();
        let Some(name_str) = name.to_str() else {
            continue;
        };
        if let Some((ver, _)) = parse_schema_backup_filename(name_str, stem, ".bak.json") {
            all.push((name_str.to_string(), ver));
        }
    }

    if all.len() <= keep {
        return Ok(());
    }

    // Sort oldest-first by filename (timestamp is lexicographically sortable)
    all.sort_by(|a, b| a.0.cmp(&b.0));

    // Always protect the latest backup of each distinct schema version
    let mut latest_for_ver: BTreeMap<i32, &str> = BTreeMap::new();
    for (name, ver) in &all {
        latest_for_ver.insert(*ver, name.as_str());
    }
    let protected: BTreeSet<&str> = latest_for_ver.into_values().collect();

    let mut remaining = all.len();
    for (name, _) in &all {
        if remaining <= keep {
            break;
        }
        if protected.contains(name.as_str()) {
            continue;
        }
        let _ = std::fs::remove_file(dir.join(name));
        remaining -= 1;
    }
    Ok(())
}

/// Inspects whether the loaded configuration on disk was saved by a newer schema version
/// than `CURRENT_VERSION`, and locates the best compatible automatic backup.
pub fn check_config_schema_regression(
    cfg: Option<&Config>,
    config_path: &Path,
) -> (i32, i32, Option<SchemaBackupInfo>, bool) {
    let supported_version = CURRENT_VERSION;
    let mut saved_version = 0;
    if let Some(c) = cfg {
        if c.loaded_schema_version > 0 {
            saved_version = c.loaded_schema_version;
        }
    }
    if saved_version == 0 {
        let raw = config_path.to_string_lossy();
        if !raw.trim().is_empty() && raw != "memory" {
            if let Ok(data) = std::fs::read(config_path) {
                if let Ok(val) = serde_json::from_slice::<serde_json::Value>(&data) {
                    if let Some(v) = val.get("version").and_then(serde_json::Value::as_i64) {
                        if v > 0 {
                            saved_version = v as i32;
                        }
                    }
                }
            }
        }
    }

    if saved_version <= supported_version {
        return (saved_version, supported_version, None, false);
    }

    let backups = list_config_backups(config_path).unwrap_or_default();
    let mut candidate: Option<SchemaBackupInfo> = None;
    for b in backups {
        if b.schema_version <= supported_version
            && candidate
                .as_ref()
                .is_none_or(|c| b.schema_version > c.schema_version)
        {
            candidate = Some(b);
        }
    }
    (saved_version, supported_version, candidate, true)
}

/// Restores an automatic schema backup file into `config_path` and returns the loaded `Config`.
pub fn restore_config_backup(backup_path: &Path, config_path: &Path) -> Result<Config> {
    if backup_path.to_string_lossy().trim().is_empty() {
        return Err(ConfigError::InvalidInput(
            "backup path cannot be empty".to_string(),
        ));
    }
    let cfg_str = config_path.to_string_lossy();
    if cfg_str.trim().is_empty() || cfg_str == "memory" {
        return Err(ConfigError::InvalidInput(
            "config path cannot be empty or memory".to_string(),
        ));
    }
    check_test_path_write_allowed(config_path)?;

    let data = std::fs::read(backup_path)
        .map_err(|e| ConfigError::Io("read config schema backup".to_string(), e))?;
    let mut cfg = parse_config_bytes_onto_default(&data)?;
    migrate(&mut cfg)?;
    cfg.loaded_schema_version = CURRENT_VERSION;
    save(config_path, &cfg)?;
    Ok(cfg)
}
