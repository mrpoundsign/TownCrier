//! Command-line parsing and path resolution helpers for `towncrier-rs`.

use std::path::{Path, PathBuf};

use clap::Parser;

/// Environment variable providing a fallback isolated configuration directory.
pub const ENV_CONFIG_DIR: &str = "TOWNCRIER_CONFIG_DIR";

/// Default log filename placed under `<config_dir>/logs/`.
pub const DEFAULT_LOG_FILE_NAME: &str = "towncrier.log";

/// Command-line options for the TownCrier Rust desktop application.
#[derive(Debug, Clone, Default, PartialEq, Eq, Parser)]
#[command(
    name = "towncrier-rs",
    about = "TownCrier — Livestream Chat TTS desktop application"
)]
pub struct DesktopCli {
    /// Path to a custom rotating log file.
    #[arg(long = "log", value_name = "PATH")]
    pub log: Option<PathBuf>,

    /// Also mirror logs to `towncrier.log` in the current working directory.
    #[arg(long = "log-cwd")]
    pub log_cwd: bool,

    /// Use an isolated configuration and data directory (in-memory secrets, separate instance lock).
    #[arg(long = "config-dir", value_name = "PATH", env = ENV_CONFIG_DIR)]
    pub config_dir: Option<PathBuf>,

    /// Twitch channel name to configure on startup.
    #[arg(long = "twitch-channel", value_name = "NAME")]
    pub twitch_channel: Option<String>,

    /// Start TownCrier minimized to the system tray.
    #[arg(long = "minimized")]
    pub minimized: bool,

    /// Run in isolated demo mode (temp config dir, in-memory secrets, skips single-instance lock).
    #[arg(long = "demo")]
    pub demo: bool,
}

impl DesktopCli {
    /// Normalizes blank/whitespace-only optional CLI values to `None`.
    pub fn normalized(mut self) -> Self {
        self.log = normalize_opt_path(self.log);
        self.config_dir = normalize_opt_path(self.config_dir);
        self.twitch_channel = self.twitch_channel.and_then(|s| {
            let trimmed = s.trim();
            if trimmed.is_empty() {
                None
            } else {
                Some(trimmed.to_string())
            }
        });
        self
    }

    /// Parses CLI arguments from an iterator with normalized optional fields.
    pub fn parse_args<I, T>(args: I) -> Result<Self, clap::Error>
    where
        I: IntoIterator<Item = T>,
        T: Into<std::ffi::OsString> + Clone,
    {
        Self::try_parse_from(args).map(Self::normalized)
    }

    /// Parses CLI arguments using an explicit `TOWNCRIER_CONFIG_DIR` fallback value
    /// without mutating process environment variables (useful for isolated unit tests).
    #[cfg(test)]
    pub fn parse_args_with_env<I, T>(
        args: I,
        env_config_dir: Option<&str>,
    ) -> Result<Self, clap::Error>
    where
        I: IntoIterator<Item = T>,
        T: Into<std::ffi::OsString> + Clone,
    {
        let mut cli = Self::parse_args(args)?;
        if cli.config_dir.is_none() {
            cli.config_dir = env_config_dir.and_then(normalize_path_str);
        }
        Ok(cli)
    }
}

/// Resolved runtime directory and persistence mode computed from [`DesktopCli`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ResolvedRuntimePaths {
    /// Explicit or demo-allocated isolated config directory, or `None` for the production profile.
    pub config_dir: Option<PathBuf>,
    /// Rotating log file path override, or `None` to use `tc_logging`'s default location.
    pub log_path: Option<PathBuf>,
    /// Whether this launch should skip the single-instance lock.
    pub skip_instance_lock: bool,
    /// Whether OS keyring access must be bypassed in favor of an in-memory secret store.
    pub use_memory_secrets: bool,
    /// Whether configuration should remain strictly in-memory (`--demo`).
    pub use_memory_config: bool,
    /// Whether the UI shell should run in demo mode.
    pub demo_mode: bool,
}

#[cfg(test)]
fn normalize_path_str(raw: &str) -> Option<PathBuf> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        None
    } else {
        Some(PathBuf::from(trimmed))
    }
}

fn normalize_opt_path(path: Option<PathBuf>) -> Option<PathBuf> {
    path.and_then(|p| {
        let s = p.to_string_lossy();
        let trimmed = s.trim();
        if trimmed.is_empty() {
            None
        } else {
            Some(PathBuf::from(trimmed))
        }
    })
}

/// Resolves the directory used for the per-profile single-instance lock.
///
/// When `isolated_config_dir` is provided and non-empty, returns it directly.
/// Otherwise delegates to [`tc_app::resolve_instance_lock_dir`] for the production profile.
pub fn resolve_lock_dir(isolated_config_dir: Option<&Path>) -> PathBuf {
    if let Some(dir) = isolated_config_dir {
        let raw = dir.to_string_lossy();
        let trimmed = raw.trim();
        if !trimmed.is_empty() {
            return PathBuf::from(trimmed);
        }
    }
    tc_app::resolve_instance_lock_dir("")
}

/// Resolves the rotating log file path for this launch.
///
/// Precedence:
/// 1. Explicit `--log <PATH>` when non-empty.
/// 2. `<isolated_config_dir>/logs/towncrier.log` when running with an isolated config dir.
/// 3. `None` (delegates to `tc_logging`'s default production log directory).
pub fn resolve_log_path(
    explicit_log: Option<&Path>,
    isolated_config_dir: Option<&Path>,
) -> Option<PathBuf> {
    if let Some(path) = explicit_log {
        if !path.to_string_lossy().trim().is_empty() {
            return Some(path.to_path_buf());
        }
    }
    if let Some(dir) = isolated_config_dir {
        let raw = dir.to_string_lossy();
        let trimmed = raw.trim();
        if !trimmed.is_empty() {
            return Some(
                PathBuf::from(trimmed)
                    .join("logs")
                    .join(DEFAULT_LOG_FILE_NAME),
            );
        }
    }
    None
}

/// RAII temporary directory used for isolated `--demo` runs without requiring
/// `tempfile` as a runtime dependency.
#[derive(Debug)]
pub struct DemoTempDir {
    path: PathBuf,
}

impl DemoTempDir {
    /// Atomically creates a fresh unique directory under `std::env::temp_dir()`.
    pub fn create() -> std::io::Result<Self> {
        let base = std::env::temp_dir();
        let pid = std::process::id();
        let nanos = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap_or_default()
            .as_nanos();
        for attempt in 0u32..64 {
            let candidate = base.join(format!("towncrier-demo-{pid}-{nanos}-{attempt}"));
            match std::fs::create_dir(&candidate) {
                Ok(()) => return Ok(Self { path: candidate }),
                Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => continue,
                Err(e) => return Err(e),
            }
        }
        Err(std::io::Error::new(
            std::io::ErrorKind::AlreadyExists,
            "failed to allocate unique demo temp directory",
        ))
    }

    /// Returns the filesystem path of the demo temp directory.
    pub fn path(&self) -> &Path {
        &self.path
    }
}

impl Drop for DemoTempDir {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.path);
    }
}

/// Computes isolated runtime paths and store modes from parsed CLI flags.
///
/// In `--demo` mode, `demo_temp_dir` MUST be supplied (or is required to isolate the run);
/// OS keyring access, production `%APPDATA%` paths, and the single-instance lock are all
/// bypassed so demo launches can safely run alongside a live TownCrier instance.
pub fn resolve_runtime_paths(
    cli: &DesktopCli,
    demo_temp_dir: Option<&Path>,
) -> ResolvedRuntimePaths {
    if cli.demo {
        let isolated = demo_temp_dir
            .map(Path::to_path_buf)
            .or_else(|| cli.config_dir.clone());
        let log_path = resolve_log_path(cli.log.as_deref(), isolated.as_deref());
        return ResolvedRuntimePaths {
            config_dir: isolated,
            log_path,
            skip_instance_lock: true,
            use_memory_secrets: true,
            use_memory_config: true,
            demo_mode: true,
        };
    }

    let isolated = cli.config_dir.clone().and_then(|p| {
        let s = p.to_string_lossy();
        let trimmed = s.trim();
        if trimmed.is_empty() {
            None
        } else {
            Some(std::path::absolute(trimmed).unwrap_or_else(|_| PathBuf::from(trimmed)))
        }
    });
    let log_path = resolve_log_path(cli.log.as_deref(), isolated.as_deref());
    let has_isolated = isolated.is_some();

    ResolvedRuntimePaths {
        config_dir: isolated,
        log_path,
        skip_instance_lock: false,
        use_memory_secrets: has_isolated,
        use_memory_config: false,
        demo_mode: false,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Mutex;

    /// Serializes tests that temporarily mutate `TOWNCRIER_CONFIG_DIR`.
    static ENV_LOCK: Mutex<()> = Mutex::new(());

    #[test]
    fn parse_all_flags() {
        let cli = DesktopCli::parse_args_with_env(
            [
                "towncrier-rs",
                "--log",
                "/tmp/custom.log",
                "--log-cwd",
                "--config-dir",
                "/tmp/iso-profile",
                "--twitch-channel",
                "  mrpoundsign  ",
                "--minimized",
                "--demo",
            ],
            None,
        )
        .expect("parse all flags");

        assert_eq!(cli.log, Some(PathBuf::from("/tmp/custom.log")));
        assert!(cli.log_cwd);
        assert_eq!(cli.config_dir, Some(PathBuf::from("/tmp/iso-profile")));
        assert_eq!(cli.twitch_channel.as_deref(), Some("mrpoundsign"));
        assert!(cli.minimized);
        assert!(cli.demo);
    }

    #[test]
    fn parse_defaults_and_whitespace_normalization() {
        let cli = DesktopCli::parse_args_with_env(
            [
                "towncrier-rs",
                "--log",
                "   ",
                "--config-dir",
                "  ",
                "--twitch-channel",
                "   ",
            ],
            None,
        )
        .expect("parse defaults");

        assert_eq!(cli.log, None);
        assert!(!cli.log_cwd);
        assert_eq!(cli.config_dir, None);
        assert_eq!(cli.twitch_channel, None);
        assert!(!cli.minimized);
        assert!(!cli.demo);
    }

    #[test]
    fn parse_config_dir_env_fallback_and_override() {
        let _guard = ENV_LOCK.lock().expect("env lock");
        let prev = std::env::var_os(ENV_CONFIG_DIR);

        std::env::set_var(ENV_CONFIG_DIR, "/tmp/from-env");
        let from_env = DesktopCli::parse_args(["towncrier-rs"]).expect("parse with env");
        assert_eq!(from_env.config_dir, Some(PathBuf::from("/tmp/from-env")));

        let overridden = DesktopCli::parse_args(["towncrier-rs", "--config-dir", "/tmp/from-cli"])
            .expect("parse override");
        assert_eq!(overridden.config_dir, Some(PathBuf::from("/tmp/from-cli")));

        std::env::set_var(ENV_CONFIG_DIR, "   ");
        let blank_env = DesktopCli::parse_args(["towncrier-rs"]).expect("parse blank env");
        assert_eq!(blank_env.config_dir, None);

        match prev {
            Some(val) => std::env::set_var(ENV_CONFIG_DIR, val),
            None => std::env::remove_var(ENV_CONFIG_DIR),
        }
    }

    #[test]
    fn demo_mode_guarantees_isolation() {
        let demo_dir = tempfile::tempdir().expect("tempdir");
        let cli = DesktopCli::parse_args_with_env(["towncrier-rs", "--demo"], None)
            .expect("parse --demo");

        let paths = resolve_runtime_paths(&cli, Some(demo_dir.path()));
        assert!(paths.demo_mode);
        assert!(paths.skip_instance_lock);
        assert!(paths.use_memory_secrets);
        assert!(paths.use_memory_config);
        assert_eq!(paths.config_dir.as_deref(), Some(demo_dir.path()));
        assert_eq!(
            paths.log_path,
            Some(demo_dir.path().join("logs").join(DEFAULT_LOG_FILE_NAME))
        );
    }

    #[test]
    fn demo_mode_prefers_temp_dir_over_unset_env_and_honors_explicit_log() {
        let demo_dir = tempfile::tempdir().expect("tempdir");
        let custom_log = demo_dir.path().join("custom.log");
        let cli = DesktopCli::parse_args_with_env(
            [
                "towncrier-rs",
                "--demo",
                "--log",
                custom_log.to_str().expect("utf8 path"),
            ],
            Some("/should/not/be/used"),
        )
        .expect("parse --demo with --log");

        let paths = resolve_runtime_paths(&cli, Some(demo_dir.path()));
        assert!(paths.demo_mode);
        assert_eq!(paths.config_dir.as_deref(), Some(demo_dir.path()));
        assert_eq!(paths.log_path, Some(custom_log));
    }

    #[test]
    fn resolve_lock_dir_uses_isolated_profile() {
        let tmp = tempfile::tempdir().expect("tempdir");
        let profile = tmp.path().join("profile-a");
        assert_eq!(resolve_lock_dir(Some(&profile)), profile);
    }

    #[test]
    fn resolve_log_path_precedence() {
        let tmp = tempfile::tempdir().expect("tempdir");
        let profile = tmp.path().join("profile-a");
        let explicit = tmp.path().join("explicit.log");

        assert_eq!(
            resolve_log_path(Some(&explicit), Some(&profile)),
            Some(explicit)
        );
        assert_eq!(
            resolve_log_path(None, Some(&profile)),
            Some(profile.join("logs").join(DEFAULT_LOG_FILE_NAME))
        );
        assert_eq!(resolve_log_path(None, None), None);
        assert_eq!(resolve_log_path(Some(Path::new("  ")), None), None);
    }

    #[test]
    fn demo_temp_dir_creates_and_cleans_up() {
        let created_path = {
            let dir = DemoTempDir::create().expect("create demo temp dir");
            assert!(dir.path().is_dir());
            assert!(dir.path().starts_with(std::env::temp_dir()));
            dir.path().to_path_buf()
        };
        assert!(!created_path.exists());
    }
}
