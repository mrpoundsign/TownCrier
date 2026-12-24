package pluginhost

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tetratelabs/wazero"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestCurrentWazeroCacheSubdirMatchesWazero(t *testing.T) {
	t.Parallel()

	cacheRoot := t.TempDir()
	primeWazeroOnce()
	cache, err := wazero.NewCompilationCacheWithDir(cacheRoot)
	require.NoError(t, err)
	defer func() { _ = cache.Close(context.Background()) }()

	subdir := currentWazeroCacheSubdir()
	require.True(t, strings.HasPrefix(subdir, "wazero-"), "unexpected subdir name %q", subdir)

	info, err := os.Stat(filepath.Join(cacheRoot, subdir))
	require.NoError(t, err, "expected wazero to create cache subdir %q", subdir)
	require.True(t, info.IsDir())
}

func TestIsHexSHA256Name(t *testing.T) {
	t.Parallel()

	require.True(t, isHexSHA256Name(strings.Repeat("a", 64)))
	require.True(t, isHexSHA256Name(strings.Repeat("0123456789abcdef", 4)))
	require.True(t, isHexSHA256Name(strings.Repeat("ABCDEF09", 8)))
	require.False(t, isHexSHA256Name(strings.Repeat("a", 63)))
	require.False(t, isHexSHA256Name(strings.Repeat("a", 65)))
	require.False(t, isHexSHA256Name(strings.Repeat("g", 64)))
	require.False(t, isHexSHA256Name(strings.Repeat("a", 60)+".tmp"))

	require.True(t, isWazeroCacheTmpName(strings.Repeat("a", 64)+".12345.tmp"))
	require.False(t, isWazeroCacheTmpName("unrelated.tmp"))
	require.False(t, isWazeroCacheTmpName(strings.Repeat("a", 64)+".bak"))
}

func TestPruneWasmCacheDir_StaleDirsOrphanTmpsAndEntryCap(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	activeSubdir := "wazero-v1.12.0-amd64-linux"
	activePath := filepath.Join(rootDir, activeSubdir)
	require.NoError(t, os.MkdirAll(activePath, 0o700))

	// Stale version/platform cache directories that should be pruned.
	stale1 := filepath.Join(rootDir, "wazero-v1.11.0-amd64-linux")
	stale2 := filepath.Join(rootDir, "wazero-v1.10.0-arm64-darwin")
	require.NoError(t, os.MkdirAll(stale1, 0o700))
	require.NoError(t, os.MkdirAll(stale2, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stale1, strings.Repeat("f", 64)), make([]byte, 200), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(stale2, strings.Repeat("e", 64)), make([]byte, 300), 0o600))

	// Unrelated sibling directory and non-cache file should never be touched.
	unrelatedDir := filepath.Join(rootDir, "custom-keep")
	require.NoError(t, os.MkdirAll(unrelatedDir, 0o700))
	unrelatedFile := filepath.Join(activePath, "README.txt")
	require.NoError(t, os.WriteFile(unrelatedFile, []byte("keep"), 0o600))

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	// Orphaned old wazero .tmp file should be removed; fresh .tmp and unrelated .tmp should be kept.
	oldTmp := filepath.Join(activePath, strings.Repeat("a", 64)+".123.tmp")
	freshTmp := filepath.Join(activePath, strings.Repeat("b", 64)+".456.tmp")
	unrelatedTmp := filepath.Join(activePath, "user-note.tmp")
	require.NoError(t, os.WriteFile(oldTmp, make([]byte, 50), 0o600))
	require.NoError(t, os.WriteFile(freshTmp, make([]byte, 50), 0o600))
	require.NoError(t, os.WriteFile(unrelatedTmp, make([]byte, 50), 0o600))
	require.NoError(t, os.Chtimes(oldTmp, now.Add(-30*time.Minute), now.Add(-30*time.Minute)))
	require.NoError(t, os.Chtimes(freshTmp, now.Add(-1*time.Minute), now.Add(-1*time.Minute)))
	require.NoError(t, os.Chtimes(unrelatedTmp, now.Add(-30*time.Minute), now.Add(-30*time.Minute)))

	// Create 4 cache entries with staggered mod times; policy allows at most 2.
	names := []string{
		strings.Repeat("1", 64),
		strings.Repeat("2", 64),
		strings.Repeat("3", 64),
		strings.Repeat("4", 64),
	}
	for i, name := range names {
		p := filepath.Join(activePath, name)
		require.NoError(t, os.WriteFile(p, make([]byte, 100), 0o600))
		ts := now.Add(-time.Duration(len(names)-i) * time.Hour)
		require.NoError(t, os.Chtimes(p, ts, ts))
	}

	stats := pruneWasmCacheDir(rootDir, activeSubdir, wasmCachePrunePolicy{
		maxBytes:        1024,
		maxEntries:      2,
		orphanTmpMaxAge: 10 * time.Minute,
		now:             func() time.Time { return now },
	})

	require.Equal(t, 2, stats.staleDirsRemoved)
	require.Equal(t, 1, stats.orphanTmpsRemoved)
	require.Equal(t, 2, stats.entriesRemoved)
	require.Equal(t, int64(200+300+50+100+100), stats.bytesFreed)

	_, err := os.Stat(stale1)
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(stale2)
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(unrelatedDir)
	require.NoError(t, err)
	_, err = os.Stat(unrelatedFile)
	require.NoError(t, err)
	_, err = os.Stat(oldTmp)
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(freshTmp)
	require.NoError(t, err)
	_, err = os.Stat(unrelatedTmp)
	require.NoError(t, err)

	// Oldest two evicted, newest two kept.
	_, err = os.Stat(filepath.Join(activePath, names[0]))
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(activePath, names[1]))
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(activePath, names[2]))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(activePath, names[3]))
	require.NoError(t, err)
}

func TestPruneWasmCacheDir_ByteCapEviction(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	activeSubdir := "wazero-v1.12.0-amd64-linux"
	activePath := filepath.Join(rootDir, activeSubdir)
	require.NoError(t, os.MkdirAll(activePath, 0o700))

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	names := []string{
		strings.Repeat("a", 64),
		strings.Repeat("b", 64),
		strings.Repeat("c", 64),
	}
	for i, name := range names {
		p := filepath.Join(activePath, name)
		require.NoError(t, os.WriteFile(p, make([]byte, 100), 0o600))
		ts := now.Add(-time.Duration(len(names)-i) * time.Minute)
		require.NoError(t, os.Chtimes(p, ts, ts))
	}

	stats := pruneWasmCacheDir(rootDir, activeSubdir, wasmCachePrunePolicy{
		maxBytes:        150,
		maxEntries:      10,
		orphanTmpMaxAge: 10 * time.Minute,
		now:             func() time.Time { return now },
	})

	require.Equal(t, 2, stats.entriesRemoved)
	require.Equal(t, int64(200), stats.bytesFreed)
	_, err := os.Stat(filepath.Join(activePath, names[0]))
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(activePath, names[1]))
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(activePath, names[2]))
	require.NoError(t, err)
}

func TestPruneWasmCacheDir_SkipsWhenActiveSubdirMissingOrInvalid(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	staleDir := filepath.Join(rootDir, "wazero-v1.11.0-amd64-linux")
	require.NoError(t, os.MkdirAll(staleDir, 0o700))

	for _, badSubdir := range []string{"", ".", "..", "../other", "wazero-does-not-exist"} {
		stats := pruneWasmCacheDir(rootDir, badSubdir, defaultWasmCachePrunePolicy())
		require.Zero(t, stats.staleDirsRemoved, "subdir=%q", badSubdir)
	}
	_, err := os.Stat(staleDir)
	require.NoError(t, err, "must not prune sibling dirs when active subdir is missing or invalid")
}

func TestWasmCompilationCacheLifecycle_InMemoryWaitAndClosedManager(t *testing.T) {
	t.Parallel()

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})

	// Empty WasmCacheDir uses an in-memory cache and blocks Close until active refs drain.
	cache, release := mgr.acquireWasmCompilationCache()
	require.NotNil(t, cache)
	require.NotNil(t, release)

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- mgr.Close()
	}()

	// Manager.Close should wait for release rather than closing the cache early.
	select {
	case err := <-closeDone:
		t.Fatalf("expected Manager.Close to wait for active WASM cache reference, returned early: %v", err)
	case <-time.After(40 * time.Millisecond):
	}

	// Releasing twice must be idempotent.
	release()
	release()

	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for Manager.Close after releasing WASM cache reference")
	}

	// Acquiring after Close returns nil without allocating a leaked cache.
	afterCache, afterRelease := mgr.acquireWasmCompilationCache()
	require.Nil(t, afterCache)
	require.Nil(t, afterRelease)
}

func TestCheckDirWritableAndReadOnlySubdirFallback(t *testing.T) {
	t.Parallel()

	okDir := t.TempDir()
	require.NoError(t, checkDirWritable(okDir))

	blockingFile := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blockingFile, []byte("x"), 0o600))
	require.Error(t, checkDirWritable(blockingFile))

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return
	}

	// Simulate an existing read-only wazero-* cache subdir (where NewCompilationCacheWithDir
	// succeeds because it only checks existence, not write permissions).
	cacheRoot := t.TempDir()
	roSubdir := filepath.Join(cacheRoot, currentWazeroCacheSubdir())
	require.NoError(t, os.MkdirAll(roSubdir, 0o700))
	require.NoError(t, os.Chmod(roSubdir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(roSubdir, 0o700) })

	require.Error(t, checkDirWritable(roSubdir))

	mgr := NewManager(Options{
		KVDBPath:     ":memory:",
		WasmCacheDir: cacheRoot,
		Secrets:      secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr.Close() }()

	cache, release := mgr.acquireWasmCompilationCache()
	require.NotNil(t, cache)
	require.NotNil(t, release)
	release()

	// Ensure fallback created an in-memory cache rather than writing into the read-only dir.
	entries, err := os.ReadDir(roSubdir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestWasmBackend_TimedOutCloseDefersRuntimeAndCacheRelease(t *testing.T) {
	t.Parallel()

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})

	cache, release := mgr.acquireWasmCompilationCache()
	require.NotNil(t, cache)
	require.NotNil(t, release)

	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	dispCtx, dispCancel := context.WithCancel(lifeCtx)
	b := &wasmBackend{
		mgr:            mgr,
		lifeCtx:        lifeCtx,
		lifeCancel:     lifeCancel,
		dispatchCtx:    dispCtx,
		dispatchCancel: dispCancel,
		callSem:        make(chan struct{}, 1),
		releaseCache:   release,
		timers:         make(map[string]wasmTimerHandle),
	}

	// Hold callSem to simulate an in-flight synchronous host call that ignores cancellation.
	require.NoError(t, b.acquireCallLock(context.Background()))

	err := b.Close()
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.True(t, b.deferredClose.Load())
	require.False(t, b.closed)

	// Manager.Close must wait for the still-held cache reference until the active call unwinds.
	mgrCloseDone := make(chan error, 1)
	go func() {
		mgrCloseDone <- mgr.Close()
	}()
	select {
	case closeErr := <-mgrCloseDone:
		t.Fatalf("expected Manager.Close to wait for deferred WASM close, returned early: %v", closeErr)
	case <-time.After(40 * time.Millisecond):
	}

	// Releasing the call lock must finalize closeRuntimeOnly() and release the cache ref.
	b.releaseCallLock()

	select {
	case closeErr := <-mgrCloseDone:
		require.NoError(t, closeErr)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for Manager.Close after deferred WASM close released cache ref")
	}

	require.True(t, b.closed)
	require.Nil(t, b.releaseCache)
}

func TestWasmCompilationCachePersistenceFallbackAndPruneE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e plugin build in -short mode")
	}
	t.Parallel()

	root := repoRootFromPluginHost(t)
	baseDir := t.TempDir()
	wasmDir := filepath.Join(baseDir, "wasm", "wasm-greeter")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))

	wasmOut := filepath.Join(wasmDir, "wasm-greeter.wasm")
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", wasmOut, "./examples/plugins/wasm-greeter")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "build wasm-greeter failed: %s", string(out))

	cacheDir := filepath.Join(t.TempDir(), "wasm-cache")
	staleDir := filepath.Join(cacheDir, "wazero-v0.0.1-legacy-os")
	require.NoError(t, os.MkdirAll(staleDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(staleDir, strings.Repeat("d", 64)), []byte("stale"), 0o600))

	newTestManager := func(wasmCacheDir string) (*Manager, *[]SpeakRequest, *sync.Mutex) {
		var mu sync.Mutex
		var spoken []SpeakRequest
		cfg := config.DefaultConfig()
		mgr := NewManager(Options{
			BaseDir:      baseDir,
			KVDBPath:     ":memory:",
			WasmCacheDir: wasmCacheDir,
			Secrets:      secrets.NewMemoryStore(),
			Callbacks: HostCallbacks{
				AppVersion: "v1.0.0-test",
				OnSpeak: func(req SpeakRequest) error {
					mu.Lock()
					spoken = append(spoken, req)
					mu.Unlock()
					return nil
				},
				GetConfig: func() *config.Config {
					mu.Lock()
					defer mu.Unlock()
					return cfg.Clone()
				},
				UpdateConfig: func(fn func(c *config.Config)) error {
					mu.Lock()
					fn(cfg)
					mu.Unlock()
					return nil
				},
			},
		})
		return mgr, &spoken, &mu
	}

	// 1. Cold Manager populates disk compilation cache and prunes stale wazero-* dirs.
	mgr1, spoken1, mu1 := newTestManager(cacheDir)
	require.NoError(t, mgr1.Start())

	plugins := mgr1.Plugins()
	require.Len(t, plugins, 1)
	require.Equal(t, StatusRunning, plugins[0].State, "cold start err=%s", plugins[0].Error)
	greeterUUID := plugins[0].UUID

	_, staleErr := os.Stat(staleDir)
	require.True(t, os.IsNotExist(staleErr), "expected stale wazero-* dir to be pruned on cache init")

	activeSubdirPath := filepath.Join(cacheDir, currentWazeroCacheSubdir())
	cachedEntries := countHexCacheFiles(t, activeSubdirPath)
	require.GreaterOrEqual(t, cachedEntries, 1, "expected at least one compiled WASM entry in %s", activeSubdirPath)

	// Hot reload inside the same Manager exercises compiled module cleanup & reuse.
	require.NoError(t, mgr1.Reload())
	plugins = mgr1.Plugins()
	require.Len(t, plugins, 1)
	require.Equal(t, StatusRunning, plugins[0].State, "reload err=%s", plugins[0].Error)

	require.NoError(t, mgr1.InvokeConfigAction(context.Background(), greeterUUID, "testGreet", nil))
	mu1.Lock()
	require.NotEmpty(t, *spoken1)
	mu1.Unlock()
	require.NoError(t, mgr1.Close())

	// 2. Fresh second Manager pointing at the same cacheDir loads cleanly from the warm disk cache.
	mgr2, spoken2, mu2 := newTestManager(cacheDir)
	require.NoError(t, mgr2.Start())
	plugins2 := mgr2.Plugins()
	require.Len(t, plugins2, 1)
	require.Equal(t, StatusRunning, plugins2[0].State, "warm start err=%s", plugins2[0].Error)
	require.Equal(t, cachedEntries, countHexCacheFiles(t, activeSubdirPath), "warm start should reuse existing cache entry")

	require.NoError(t, mgr2.InvokeConfigAction(context.Background(), greeterUUID, "testGreet", nil))
	mu2.Lock()
	require.NotEmpty(t, *spoken2)
	mu2.Unlock()
	require.NoError(t, mgr2.Close())

	// 3. Unusable WasmCacheDir (collides with a regular file) gracefully falls back to in-memory cache.
	blockingFile := filepath.Join(t.TempDir(), "not-a-directory")
	require.NoError(t, os.WriteFile(blockingFile, []byte("file"), 0o600))
	mgr3, _, _ := newTestManager(blockingFile)
	require.NoError(t, mgr3.Start())
	plugins3 := mgr3.Plugins()
	require.Len(t, plugins3, 1)
	require.Equal(t, StatusRunning, plugins3[0].State, "fallback start err=%s", plugins3[0].Error)
	require.NoError(t, mgr3.Close())
}

func countHexCacheFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	count := 0
	for _, ent := range entries {
		if !ent.IsDir() && isHexSHA256Name(ent.Name()) {
			count++
		}
	}
	return count
}

func TestWasmMemoryHintCache_PersistClampAndDelete(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	mgr := NewManager(Options{
		WasmCacheDir: cacheDir,
		KVDBPath:     ":memory:",
		Secrets:      secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr.Close() }()

	hashA := strings.Repeat("a", 64)
	hashB := strings.Repeat("b", 64)

	require.Equal(t, uint32(defaultWasmMemoryMB), mgr.wasmMemoryHintMB(hashA))
	require.Equal(t, uint32(defaultWasmMemoryMB), mgr.wasmMemoryHintMB("not-a-hash"))

	// Clamps above maxWasmMemoryMB and ignores invalid keys.
	mgr.setWasmMemoryHintMB(hashA, 512)
	mgr.setWasmMemoryHintMB(hashB, 96)
	mgr.setWasmMemoryHintMB("bad-key", 128)
	require.Equal(t, uint32(maxWasmMemoryMB), mgr.wasmMemoryHintMB(hashA))
	require.Equal(t, uint32(96), mgr.wasmMemoryHintMB(hashB))

	// Fresh Manager reloads persisted hints from mem_hints.json.
	mgr2 := NewManager(Options{
		WasmCacheDir: cacheDir,
		KVDBPath:     ":memory:",
		Secrets:      secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr2.Close() }()
	require.Equal(t, uint32(maxWasmMemoryMB), mgr2.wasmMemoryHintMB(hashA))
	require.Equal(t, uint32(96), mgr2.wasmMemoryHintMB(hashB))

	// Setting back to default removes the entry and persists.
	mgr2.setWasmMemoryHintMB(hashB, defaultWasmMemoryMB)
	require.Equal(t, uint32(defaultWasmMemoryMB), mgr2.wasmMemoryHintMB(hashB))

	mgr3 := NewManager(Options{
		WasmCacheDir: cacheDir,
		KVDBPath:     ":memory:",
		Secrets:      secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr3.Close() }()
	require.Equal(t, uint32(defaultWasmMemoryMB), mgr3.wasmMemoryHintMB(hashB))
	require.Equal(t, uint32(maxWasmMemoryMB), mgr3.wasmMemoryHintMB(hashA))

	// Oversized mem_hints.json (> 64 KiB) is ignored safely.
	oversizedDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(oversizedDir, wasmMemHintsFilename), make([]byte, maxWasmMemHintsFileBytes+1), 0o600))
	mgr4 := NewManager(Options{
		WasmCacheDir: oversizedDir,
		KVDBPath:     ":memory:",
		Secrets:      secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr4.Close() }()
	require.Equal(t, uint32(defaultWasmMemoryMB), mgr4.wasmMemoryHintMB(hashA))

	// Orphaned old .mem-hints-*.tmp files in rootDir are cleaned up by pruneWasmCacheDir.
	activeSubdir := "wazero-v1.12.0-amd64-linux"
	require.NoError(t, os.MkdirAll(filepath.Join(oversizedDir, activeSubdir), 0o700))
	oldHintTmp := filepath.Join(oversizedDir, ".mem-hints-12345.tmp")
	require.NoError(t, os.WriteFile(oldHintTmp, []byte("{}"), 0o600))
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(oldHintTmp, now.Add(-30*time.Minute), now.Add(-30*time.Minute)))
	stats := pruneWasmCacheDir(oversizedDir, activeSubdir, wasmCachePrunePolicy{
		orphanTmpMaxAge: 10 * time.Minute,
		now:             func() time.Time { return now },
	})
	require.Equal(t, 1, stats.orphanTmpsRemoved)
	_, statErr := os.Stat(oldHintTmp)
	require.True(t, os.IsNotExist(statErr))
}
