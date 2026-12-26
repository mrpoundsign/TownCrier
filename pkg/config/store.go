package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

// Store defines an abstraction for loading and persisting application configuration.
type Store interface {
	Load() (*Config, error)
	Save(*Config) error
	Location() string
}

// Locations specifies physical filesystem paths and persistence modes for configuration.
type Locations struct {
	configPath string
	cacheDir   string
	isMemory   bool
}

// productionCacheDir resolves the machine-local cache directory for production runs
// (%LOCALAPPDATA%\com.github.mrpoundsign.towncrier\cache on Windows,
// ~/.cache/com.github.mrpoundsign.towncrier/cache on Linux/macOS), falling back to
// a sibling cache directory alongside configPath if UserCacheDir is unavailable.
func productionCacheDir(configPath string, userCacheDirFn func() (string, error)) string {
	if userCacheDirFn != nil {
		if base, err := userCacheDirFn(); err == nil && strings.TrimSpace(base) != "" {
			return filepath.Join(base, "com.github.mrpoundsign.towncrier", "cache")
		}
	}
	if strings.TrimSpace(configPath) != "" {
		return filepath.Join(filepath.Dir(configPath), "cache")
	}
	return ""
}

// ProductionLocations resolves the host user's standard configuration path (%APPDATA% / ~/.config)
// and machine-local cache directory (%LOCALAPPDATA% / ~/.cache).
// In test environments, it returns an error to prevent tests from touching real user configs.
func ProductionLocations() (*Locations, error) {
	if testguard.Active() {
		return nil, errors.New("ProductionLocations() cannot be used in unit tests; use config.TestLocations() or config.NewMemoryStore()")
	}
	path, err := ConfigPath()
	if err != nil {
		return nil, err
	}
	return &Locations{
		configPath: path,
		cacheDir:   productionCacheDir(path, os.UserCacheDir),
	}, nil
}

// TestLocations creates an isolated configuration location inside an explicit test directory.
func TestLocations(dir string) *Locations {
	if dir == "" {
		panic("TestLocations requires a non-empty directory")
	}
	return &Locations{
		configPath: filepath.Join(dir, "config.json"),
		cacheDir:   filepath.Join(dir, "cache"),
	}
}

// CustomLocations creates an isolated configuration location inside an explicit runtime directory.
// Unlike ProductionLocations, this is permitted in both production binaries and unit tests.
func CustomLocations(dir string) (*Locations, error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return nil, errors.New("custom config directory cannot be empty")
	}
	absDir, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, err
	}
	return &Locations{
		configPath: filepath.Join(absDir, "config.json"),
		cacheDir:   filepath.Join(absDir, "cache"),
	}, nil
}

// MemoryLocations creates a non-persisting in-memory location for tests.
func MemoryLocations() *Locations {
	return &Locations{
		isMemory: true,
	}
}

// ConfigPath returns the configured filesystem path, or an empty string if in-memory.
func (l *Locations) ConfigPath() string {
	if l == nil || l.isMemory {
		return ""
	}
	return l.configPath
}

// CacheDir returns the configured machine-local cache directory, or an empty string if in-memory.
func (l *Locations) CacheDir() string {
	if l == nil || l.isMemory {
		return ""
	}
	if strings.TrimSpace(l.cacheDir) != "" {
		return l.cacheDir
	}
	if strings.TrimSpace(l.configPath) != "" {
		return filepath.Join(filepath.Dir(l.configPath), "cache")
	}
	return ""
}

// IsMemory returns true if this location does not persist to disk.
func (l *Locations) IsMemory() bool {
	return l != nil && l.isMemory
}

// FileStore implements Store backed by a validated disk location.
type FileStore struct {
	loc *Locations
}

// NewFileStore creates a Store that reads and writes from the given Locations instance.
func NewFileStore(loc *Locations) (*FileStore, error) {
	if loc == nil {
		return nil, errors.New("cannot create FileStore with nil Locations")
	}
	if loc.isMemory {
		return nil, errors.New("cannot create FileStore with MemoryLocations; use NewMemoryStore instead")
	}
	if loc.configPath == "" {
		return nil, errors.New("cannot create FileStore without an explicit config path")
	}
	return &FileStore{loc: loc}, nil
}

// Load reads and parses configuration from the configured file path.
func (s *FileStore) Load() (*Config, error) {
	return Load(s.loc.configPath)
}

// Save atomically writes configuration to the configured file path.
func (s *FileStore) Save(cfg *Config) error {
	return Save(s.loc.configPath, cfg)
}

// Location returns the filesystem path of the configuration file.
func (s *FileStore) Location() string {
	return s.loc.configPath
}

// CacheDir returns the machine-local cache directory associated with this FileStore.
func (s *FileStore) CacheDir() string {
	if s == nil || s.loc == nil {
		return ""
	}
	return s.loc.CacheDir()
}

// StoreCacheDir returns the cache directory for store, or an empty string for nil/in-memory stores.
func StoreCacheDir(store Store) string {
	if store == nil {
		return ""
	}
	type cacheDirProvider interface {
		CacheDir() string
	}
	if p, ok := store.(cacheDirProvider); ok {
		return strings.TrimSpace(p.CacheDir())
	}
	loc := strings.TrimSpace(store.Location())
	if loc != "" && !strings.EqualFold(loc, "memory") && !strings.EqualFold(loc, ":memory:") {
		return filepath.Join(filepath.Dir(loc), "cache")
	}
	return ""
}

// MemoryStore implements Store completely in-memory with zero disk interaction.
type MemoryStore struct {
	mu  sync.RWMutex
	cfg *Config
}

// NewMemoryStore creates a Store that manages configuration entirely in memory.
func NewMemoryStore(initial *Config) *MemoryStore {
	if initial == nil {
		initial = DefaultConfig()
	}
	return &MemoryStore{cfg: initial.Clone()}
}

// Load returns a cloned copy of the in-memory configuration.
func (s *MemoryStore) Load() (*Config, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Clone(), nil
}

// Save updates the in-memory configuration without touching disk.
func (s *MemoryStore) Save(cfg *Config) error {
	if cfg == nil {
		return errors.New("cannot save nil configuration")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg.Clone()
	return nil
}

// Location returns the constant string "memory".
func (s *MemoryStore) Location() string {
	return "memory"
}
