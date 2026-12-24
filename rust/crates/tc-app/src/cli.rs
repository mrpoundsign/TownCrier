//! CLI flag parsing and single-instance lock directory/mutex helpers ported from
//! Go `cmd/towncrier/main.go`.

use std::path::{Path, PathBuf};

use sha2::{Digest, Sha256};

use crate::singleinstance::DEFAULT_INSTANCE_MUTEX_NAME;

/// Parsed command-line options for the TownCrier executable (non-GUI subset).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct CliFlags {
    pub log_path: String,
    pub log_cwd: bool,
    pub config_dir: String,
    pub twitch_channel: String,
    pub minimized: bool,
    pub pprof_addr: String,
    pub cpu_profile: String,
}

/// Parses Go `flag.FlagSet`-style arguments supporting both `-flag` and `--flag`,
/// `=value` syntax, boolean literals (`1`, `0`, `t`, `f`, `true`, `false` case-insensitive),
/// `--` end-of-flags terminator, and optional `TOWNCRIER_CONFIG_DIR` fallback.
pub fn parse_cli_flags(args: &[String]) -> Result<CliFlags, String> {
    parse_cli_flags_with_env(args, std::env::var("TOWNCRIER_CONFIG_DIR").ok().as_deref())
}

/// Parses CLI flags using an explicit `env_config_dir` fallback instead of reading
/// the process environment directly (useful for isolated unit tests).
pub fn parse_cli_flags_with_env(
    args: &[String],
    env_config_dir: Option<&str>,
) -> Result<CliFlags, String> {
    let mut opts = CliFlags::default();
    let mut idx = 0usize;

    while idx < args.len() {
        let arg = args[idx].as_str();
        if arg.len() < 2 || !arg.starts_with('-') {
            // Go's flag package stops parsing at the first non-flag argument.
            break;
        }
        let mut num_minuses = 1usize;
        if arg.as_bytes().get(1) == Some(&b'-') {
            num_minuses = 2;
            if arg.len() == 2 {
                // "--" terminates flags.
                break;
            }
        }
        let name_and_val = &arg[num_minuses..];
        if name_and_val.is_empty() || name_and_val.starts_with('-') || name_and_val.starts_with('=')
        {
            return Err(format!("bad flag syntax: {arg}"));
        }

        let (name, has_eq, eq_val) = match name_and_val.split_once('=') {
            Some((n, v)) => (n, true, v),
            None => (name_and_val, false, ""),
        };

        idx += 1;

        match name {
            "log-cwd" | "minimized" => {
                let parsed = if has_eq {
                    parse_go_bool(eq_val)
                        .map_err(|_| format!("invalid boolean value {eq_val:?} for -{name}"))?
                } else {
                    true
                };
                if name == "log-cwd" {
                    opts.log_cwd = parsed;
                } else {
                    opts.minimized = parsed;
                }
            }
            "log" | "config-dir" | "twitch-channel" | "pprof" | "cpuprofile" => {
                let val = if has_eq {
                    eq_val.to_string()
                } else {
                    if idx >= args.len() {
                        return Err(format!("flag needs an argument: -{name}"));
                    }
                    let v = args[idx].clone();
                    idx += 1;
                    v
                };
                match name {
                    "log" => opts.log_path = val,
                    "config-dir" => opts.config_dir = val,
                    "twitch-channel" => opts.twitch_channel = val,
                    "pprof" => opts.pprof_addr = val,
                    "cpuprofile" => opts.cpu_profile = val,
                    _ => unreachable!(),
                }
            }
            "h" | "help" => return Err("help requested".to_string()),
            _ => return Err(format!("flag provided but not defined: -{name}")),
        }
    }

    opts.config_dir = opts.config_dir.trim().to_string();
    if opts.config_dir.is_empty() {
        if let Some(env_val) = env_config_dir {
            opts.config_dir = env_val.trim().to_string();
        }
    }
    Ok(opts)
}

fn parse_go_bool(raw: &str) -> Result<bool, ()> {
    match raw {
        "1" | "t" | "T" | "true" | "TRUE" | "True" => Ok(true),
        "0" | "f" | "F" | "false" | "FALSE" | "False" => Ok(false),
        _ => Err(()),
    }
}

/// Resolves the directory used for the per-profile single-instance lock.
///
/// If `isolated_config_dir` is non-empty (after trimming), returns it verbatim.
/// Otherwise resolves the directory containing `tc_config::config_path()`, falling
/// back to `<temp_dir>/TownCrier`.
pub fn resolve_instance_lock_dir(isolated_config_dir: &str) -> PathBuf {
    let clean = isolated_config_dir.trim();
    if !clean.is_empty() {
        return PathBuf::from(clean);
    }
    if let Ok(cfg_path) = tc_config::config_path() {
        if let Some(parent) = cfg_path.parent() {
            if !parent.as_os_str().is_empty() {
                return parent.to_path_buf();
            }
        }
    }
    std::env::temp_dir().join("TownCrier")
}

/// Computes the legacy global mutex name for a given configuration directory.
///
/// Returns [`DEFAULT_INSTANCE_MUTEX_NAME`] when `config_dir` is empty, or
/// `<DEFAULT_INSTANCE_MUTEX_NAME>_<first 16 hex chars of SHA-256(abs_path)>` otherwise.
/// On Windows, the path is lowercased prior to hashing to match case-insensitive NTFS semantics.
pub fn legacy_instance_mutex_name(config_dir: &str) -> String {
    let clean = config_dir.trim();
    if clean.is_empty() {
        return DEFAULT_INSTANCE_MUTEX_NAME.to_string();
    }
    let path = Path::new(clean);
    let abs = std::path::absolute(path).unwrap_or_else(|_| path.to_path_buf());
    let mut s = abs.to_string_lossy().into_owned();
    if cfg!(windows) {
        s = s.to_lowercase();
    }
    let digest = Sha256::digest(s.as_bytes());
    let suffix = hex::encode(&digest[..8]);
    format!("{DEFAULT_INSTANCE_MUTEX_NAME}_{suffix}")
}
