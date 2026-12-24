//! Configuration store abstraction (`Store` trait, `FileStore`, `MemoryStore`, `Locations`).
//!
//! Ported from Go `pkg/config/store.go`.

use crate::config::{config_path, load, save, Config};
use crate::error::{ConfigError, Result};
use parking_lot::RwLock;
use std::path::{Path, PathBuf};

/// Abstraction for loading and persisting application configuration.
pub trait Store: Send + Sync {
    fn load(&self) -> Result<Config>;
    fn save(&self, cfg: &Config) -> Result<()>;
    fn location(&self) -> String;
}

/// Specifies physical filesystem paths and persistence modes for configuration.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Locations {
    config_path: Option<PathBuf>,
    is_memory: bool,
}

impl Locations {
    /// Resolves the host user's standard configuration path (`%APPDATA%` / `~/.config`).
    ///
    /// In unit tests (`#[cfg(test)]`), this always returns `ConfigError::TestIsolation`
    /// to prevent tests from touching real user configs.
    pub fn production() -> Result<Self> {
        #[cfg(test)]
        {
            Err(ConfigError::TestIsolation(
                "Locations::production() cannot be used in unit tests; use Locations::test() or MemoryStore::new()".to_string(),
            ))
        }
        #[cfg(not(test))]
        {
            let path = config_path()?;
            Ok(Self {
                config_path: Some(path),
                is_memory: false,
            })
        }
    }

    /// Creates an isolated configuration location inside an explicit test directory.
    /// Panics if `dir` is empty.
    pub fn test(dir: impl AsRef<Path>) -> Self {
        let d = dir.as_ref();
        assert!(
            !d.as_os_str().is_empty(),
            "Locations::test requires a non-empty directory"
        );
        Self {
            config_path: Some(d.join("config.json")),
            is_memory: false,
        }
    }

    /// Creates an isolated configuration location inside an explicit runtime directory.
    /// Permitted in both production binaries and unit tests.
    pub fn custom(dir: impl AsRef<Path>) -> Result<Self> {
        let raw = dir.as_ref().to_string_lossy();
        let trimmed = raw.trim();
        if trimmed.is_empty() {
            return Err(ConfigError::InvalidInput(
                "custom config directory cannot be empty".to_string(),
            ));
        }
        let abs = std::path::absolute(Path::new(trimmed))
            .map_err(|e| ConfigError::Io("resolve custom config dir".to_string(), e))?;
        Ok(Self {
            config_path: Some(abs.join("config.json")),
            is_memory: false,
        })
    }

    /// Creates a non-persisting in-memory location for tests.
    pub fn memory() -> Self {
        Self {
            config_path: None,
            is_memory: true,
        }
    }

    #[cfg(test)]
    pub(crate) fn empty_for_test() -> Self {
        Self {
            config_path: Some(PathBuf::new()),
            is_memory: false,
        }
    }

    /// Returns the configured filesystem path, or `None` if in-memory.
    pub fn config_path(&self) -> Option<&Path> {
        if self.is_memory {
            None
        } else {
            self.config_path.as_deref()
        }
    }

    /// Returns `true` if this location does not persist to disk.
    pub fn is_memory(&self) -> bool {
        self.is_memory
    }
}

/// `Store` implementation backed by a validated disk location.
#[derive(Debug, Clone)]
pub struct FileStore {
    loc: Locations,
}

impl FileStore {
    /// Creates a `FileStore` backed by `loc`.
    pub fn new(loc: Locations) -> Result<Self> {
        if loc.is_memory {
            return Err(ConfigError::InvalidInput(
                "cannot create FileStore with Locations::memory(); use MemoryStore instead"
                    .to_string(),
            ));
        }
        match loc.config_path() {
            Some(p) if !p.as_os_str().is_empty() => Ok(Self { loc }),
            _ => Err(ConfigError::InvalidInput(
                "cannot create FileStore without an explicit config path".to_string(),
            )),
        }
    }
}

impl Store for FileStore {
    fn load(&self) -> Result<Config> {
        load(self.loc.config_path().expect("validated in FileStore::new"))
    }

    fn save(&self, cfg: &Config) -> Result<()> {
        save(
            self.loc.config_path().expect("validated in FileStore::new"),
            cfg,
        )
    }

    fn location(&self) -> String {
        self.loc
            .config_path()
            .map(|p| p.to_string_lossy().into_owned())
            .unwrap_or_default()
    }
}

/// In-memory `Store` implementation with zero disk interaction.
pub struct MemoryStore {
    cfg: RwLock<Config>,
}

impl MemoryStore {
    /// Creates a `MemoryStore` seeded with `initial` (or `Config::default()` when `None`).
    pub fn new(initial: Option<Config>) -> Self {
        Self {
            cfg: RwLock::new(initial.unwrap_or_default()),
        }
    }
}

impl Store for MemoryStore {
    fn load(&self) -> Result<Config> {
        Ok(self.cfg.read().clone())
    }

    fn save(&self, cfg: &Config) -> Result<()> {
        *self.cfg.write() = cfg.clone();
        Ok(())
    }

    fn location(&self) -> String {
        "memory".to_string()
    }
}

// Keep unused warning quiet on non-test builds where `config_path` is used inside `Locations::production`.
#[cfg(test)]
#[allow(dead_code)]
fn _use_config_path_symbol() {
    let _ = config_path;
}
