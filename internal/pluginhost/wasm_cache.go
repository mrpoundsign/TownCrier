package pluginhost

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
)

const (
	defaultWasmCacheMaxBytes        = 256 << 20 // 256 MiB total budget for compiled WASM entries
	defaultWasmCacheMaxEntries      = 64        // Maximum cached compiled WASM binaries in the active subdir
	defaultWasmCacheOrphanTmpMaxAge = 10 * time.Minute
	wasmCacheCloseWaitTimeout       = 2 * time.Second
	wasmMemHintsFilename            = "mem_hints.json"
	maxWasmMemHintEntries           = 64
	maxWasmMemHintsFileBytes        = 64 * 1024
)

func clampWasmMemoryMB(mb uint32) uint32 {
	return min(max(mb, defaultWasmMemoryMB), maxWasmMemoryMB)
}

func (m *Manager) loadWasmMemHintsLocked() {
	if m.wasmMemHintsLoaded {
		return
	}
	m.wasmMemHintsLoaded = true
	m.wasmMemHints = make(map[string]uint32)
	dir := strings.TrimSpace(m.opts.WasmCacheDir)
	if dir == "" {
		return
	}
	hintPath := filepath.Join(dir, wasmMemHintsFilename)
	f, err := os.Open(hintPath)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxWasmMemHintsFileBytes+1))
	if err != nil || len(data) > maxWasmMemHintsFileBytes {
		return
	}
	var raw map[string]uint32
	if err := json.Unmarshal(data, &raw); err != nil {
		return
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if len(m.wasmMemHints) >= maxWasmMemHintEntries {
			break
		}
		lk := strings.ToLower(strings.TrimSpace(k))
		if !isHexSHA256Name(lk) {
			continue
		}
		clamped := clampWasmMemoryMB(raw[k])
		if clamped > defaultWasmMemoryMB {
			m.wasmMemHints[lk] = clamped
		}
	}
}

func (m *Manager) wasmMemoryHintMB(sha256Hex string) uint32 {
	key := strings.ToLower(strings.TrimSpace(sha256Hex))
	if !isHexSHA256Name(key) {
		return defaultWasmMemoryMB
	}
	m.wasmMemHintsMu.Lock()
	defer m.wasmMemHintsMu.Unlock()
	m.loadWasmMemHintsLocked()
	if mb, ok := m.wasmMemHints[key]; ok {
		return clampWasmMemoryMB(mb)
	}
	return defaultWasmMemoryMB
}

func (m *Manager) setWasmMemoryHintMB(sha256Hex string, mb uint32) {
	key := strings.ToLower(strings.TrimSpace(sha256Hex))
	if !isHexSHA256Name(key) {
		return
	}
	clamped := clampWasmMemoryMB(mb)

	m.wasmMemHintsMu.Lock()
	defer m.wasmMemHintsMu.Unlock()
	m.loadWasmMemHintsLocked()

	changed := false
	if clamped <= defaultWasmMemoryMB {
		if _, exists := m.wasmMemHints[key]; exists {
			delete(m.wasmMemHints, key)
			changed = true
		}
	} else if cur, exists := m.wasmMemHints[key]; !exists || cur != clamped {
		if !exists && len(m.wasmMemHints) >= maxWasmMemHintEntries {
			// Evict lexicographically smallest key for deterministic bounding.
			var drop string
			for k := range m.wasmMemHints {
				if drop == "" || k < drop {
					drop = k
				}
			}
			if drop != "" {
				delete(m.wasmMemHints, drop)
			}
		}
		m.wasmMemHints[key] = clamped
		changed = true
	}

	if !changed {
		return
	}
	dir := strings.TrimSpace(m.opts.WasmCacheDir)
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	payload, err := json.Marshal(m.wasmMemHints)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".mem-hints-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	_, wErr := tmp.Write(payload)
	cErr := tmp.Close()
	if wErr != nil || cErr != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, filepath.Join(dir, wasmMemHintsFilename)); err != nil {
		_ = os.Remove(tmpPath)
	}
}

type wasmCachePrunePolicy struct {
	maxBytes        int64
	maxEntries      int
	orphanTmpMaxAge time.Duration
	now             func() time.Time
}

type wasmCachePruneStats struct {
	staleDirsRemoved  int
	entriesRemoved    int
	orphanTmpsRemoved int
	bytesFreed        int64
}

func defaultWasmCachePrunePolicy() wasmCachePrunePolicy {
	return wasmCachePrunePolicy{
		maxBytes:        defaultWasmCacheMaxBytes,
		maxEntries:      defaultWasmCacheMaxEntries,
		orphanTmpMaxAge: defaultWasmCacheOrphanTmpMaxAge,
		now:             time.Now,
	}
}

func (m *Manager) acquireWasmCompilationCache() (wazero.CompilationCache, func()) {
	m.wasmCacheMu.Lock()
	defer m.wasmCacheMu.Unlock()

	if m.wasmCacheClosed {
		return nil, nil
	}

	if m.wasmCache == nil {
		primeWazeroOnce()
		if dir := strings.TrimSpace(m.opts.WasmCacheDir); dir != "" {
			cache, err := wazero.NewCompilationCacheWithDir(dir)
			if err != nil {
				log.Printf("[pluginhost] Warning: failed to initialize WASM compilation cache dir %q (%v); falling back to in-memory cache", dir, err)
				m.wasmCache = wazero.NewCompilationCache()
			} else {
				activeSubdir := currentWazeroCacheSubdir()
				probeDir := filepath.Join(dir, activeSubdir)
				if st, statErr := os.Lstat(probeDir); statErr != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
					probeDir = dir
				}
				if wErr := checkDirWritable(probeDir); wErr != nil {
					_ = cache.Close(context.Background())
					log.Printf("[pluginhost] Warning: WASM compilation cache dir %q is not writable (%v); falling back to in-memory cache", probeDir, wErr)
					m.wasmCache = wazero.NewCompilationCache()
				} else {
					m.wasmCache = cache
					// Prune synchronously under wasmCacheMu before exposing the cache so
					// cleanup never races with concurrent filecache reads or writes.
					stats := pruneWasmCacheDir(dir, activeSubdir, defaultWasmCachePrunePolicy())
					if stats.staleDirsRemoved > 0 || stats.entriesRemoved > 0 || stats.orphanTmpsRemoved > 0 {
						log.Printf(
							"[pluginhost] Pruned WASM compilation cache (%s): removed %d stale version dir(s), %d expired entry/entries, %d orphan temp file(s) (%.1f MiB freed)",
							dir,
							stats.staleDirsRemoved,
							stats.entriesRemoved,
							stats.orphanTmpsRemoved,
							float64(stats.bytesFreed)/(1024*1024),
						)
					}
				}
			}
		} else {
			m.wasmCache = wazero.NewCompilationCache()
		}
	}

	m.wasmCacheWG.Add(1)
	return m.wasmCache, sync.OnceFunc(m.wasmCacheWG.Done)
}

func (m *Manager) markWasmCacheClosed() {
	m.wasmCacheMu.Lock()
	m.wasmCacheClosed = true
	m.wasmCacheMu.Unlock()
}

func (m *Manager) closeWasmCompilationCache() error {
	m.wasmCacheMu.Lock()
	m.wasmCacheClosed = true
	cache := m.wasmCache
	if cache == nil {
		m.wasmCacheMu.Unlock()
		return nil
	}
	m.wasmCache = nil
	m.wasmCacheMu.Unlock()

	// Wait for all active WASM runtimes to release their references before closing
	// the shared engine. If a rogue host call exceeds the bounded wait, close the
	// cache asynchronously once the remaining runtime drains instead of leaking it.
	closeDone := make(chan error, 1)
	go func() {
		m.wasmCacheWG.Wait()
		closeDone <- cache.Close(context.Background())
	}()

	timer := time.NewTimer(wasmCacheCloseWaitTimeout)
	defer timer.Stop()
	select {
	case err := <-closeDone:
		return err
	case <-timer.C:
		log.Printf("[pluginhost] Warning: timed out waiting for active WASM runtimes before closing compilation cache; deferring cache close until active runtimes drain")
		return fmt.Errorf("wasm compilation cache close: %w", context.DeadlineExceeded)
	}
}

// currentWazeroCacheSubdir computes the version/arch/os subdirectory name created by
// wazero.NewCompilationCacheWithDir. The strings.Contains dependency lookup intentionally
// mirrors wazero's internal/version.GetWazeroVersion so both stay in lockstep.
func currentWazeroCacheSubdir() string {
	ver := "dev"
	if info, ok := debug.ReadBuildInfo(); ok {
		var found string
		for _, dep := range info.Deps {
			if strings.Contains(dep.Path, "github.com/tetratelabs/wazero") {
				found = dep.Version
			}
		}
		if found == "" || found == "(devel)" {
			found = info.Main.Version
		}
		if found != "" && found != "(devel)" {
			ver = found
		}
	}
	return "wazero-" + ver + "-" + runtime.GOARCH + "-" + runtime.GOOS
}

type wasmCacheFileEntry struct {
	name    string
	path    string
	size    int64
	modTime time.Time
}

// pruneWasmCacheDir removes stale wazero version/platform subdirectories, orphaned wazero temp
// files, and oldest compiled entries exceeding policy limits. It refuses to prune unless
// activeSubdir is a single path segment that already exists as a real directory so an upstream
// naming change can never delete the active cache.
func pruneWasmCacheDir(rootDir, activeSubdir string, policy wasmCachePrunePolicy) wasmCachePruneStats {
	var stats wasmCachePruneStats
	rootDir = strings.TrimSpace(rootDir)
	activeSubdir = strings.TrimSpace(activeSubdir)
	if rootDir == "" || activeSubdir == "" || activeSubdir == "." || activeSubdir == ".." || filepath.Base(activeSubdir) != activeSubdir {
		return stats
	}

	activePath := filepath.Join(rootDir, activeSubdir)
	st, err := os.Lstat(activePath)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return stats
	}

	nowFn := policy.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	// 1. Remove stale wazero-* version/platform sibling directories and orphan .mem-hints-*.tmp files.
	if rootEntries, err := os.ReadDir(rootDir); err == nil {
		for _, ent := range rootEntries {
			name := ent.Name()
			if ent.Type()&os.ModeSymlink != 0 {
				continue
			}
			if !ent.IsDir() {
				if strings.HasPrefix(name, ".mem-hints-") && strings.HasSuffix(name, ".tmp") {
					info, infoErr := ent.Info()
					if infoErr == nil && info.Mode().IsRegular() && (policy.orphanTmpMaxAge <= 0 || now.Sub(info.ModTime()) >= policy.orphanTmpMaxAge) {
						if rmErr := os.Remove(filepath.Join(rootDir, name)); rmErr == nil {
							stats.orphanTmpsRemoved++
							stats.bytesFreed += info.Size()
						}
					}
				}
				continue
			}
			if name == activeSubdir || !strings.HasPrefix(name, "wazero-") {
				continue
			}
			stalePath := filepath.Join(rootDir, name)
			staleBytes := dirTreeSize(stalePath)
			if err := os.RemoveAll(stalePath); err == nil {
				stats.staleDirsRemoved++
				stats.bytesFreed += staleBytes
			}
		}
	}

	// 2. Clean orphaned wazero *.tmp files and enforce entry/size caps inside activeSubdir.
	subEntries, err := os.ReadDir(activePath)
	if err != nil {
		return stats
	}

	var entries []wasmCacheFileEntry
	var totalBytes int64

	for _, ent := range subEntries {
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, infoErr := ent.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			continue
		}
		name := ent.Name()
		fullPath := filepath.Join(activePath, name)
		if isWazeroCacheTmpName(name) {
			if policy.orphanTmpMaxAge <= 0 || now.Sub(info.ModTime()) >= policy.orphanTmpMaxAge {
				if rmErr := os.Remove(fullPath); rmErr == nil {
					stats.orphanTmpsRemoved++
					stats.bytesFreed += info.Size()
				}
			}
			continue
		}
		if !isHexSHA256Name(name) {
			continue
		}
		entries = append(entries, wasmCacheFileEntry{
			name:    name,
			path:    fullPath,
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		totalBytes += info.Size()
	}

	overEntries := func(count int) bool {
		return policy.maxEntries > 0 && count > policy.maxEntries
	}
	overBytes := func(bytes int64) bool {
		return policy.maxBytes > 0 && bytes > policy.maxBytes
	}
	if !overEntries(len(entries)) && !overBytes(totalBytes) {
		return stats
	}

	// Sort oldest first; tie-break by filename for deterministic pruning.
	slices.SortFunc(entries, func(a, b wasmCacheFileEntry) int {
		if c := a.modTime.Compare(b.modTime); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})

	remaining := len(entries)
	for _, e := range entries {
		if !overEntries(remaining) && !overBytes(totalBytes) {
			break
		}
		rmErr := os.Remove(e.path)
		if rmErr == nil {
			remaining--
			totalBytes -= e.size
			stats.entriesRemoved++
			stats.bytesFreed += e.size
		} else if os.IsNotExist(rmErr) {
			remaining--
			totalBytes -= e.size
		}
	}

	return stats
}

func isHexSHA256Name(name string) bool {
	if len(name) != 64 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

// isWazeroCacheTmpName matches temporary files created by wazero's internal/filecache
// (<64-hex-sha256>.<random>.tmp) so pruning never removes unrelated *.tmp files.
func isWazeroCacheTmpName(name string) bool {
	if !strings.HasSuffix(name, ".tmp") {
		return false
	}
	prefix, _, ok := strings.Cut(name, ".")
	return ok && isHexSHA256Name(prefix)
}

func checkDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".tc-writecheck-*.tmp")
	if err != nil {
		return err
	}
	name := f.Name()
	closeErr := f.Close()
	rmErr := os.Remove(name)
	return errors.Join(closeErr, rmErr)
}

func dirTreeSize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, infoErr := d.Info(); infoErr == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}
