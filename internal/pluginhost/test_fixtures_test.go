package pluginhost

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tetratelabs/wazero"
)

type cachedFixture struct {
	buildOnce   sync.Once
	buildErr    error
	buildLog    []byte
	bytes       []byte
	prewarmOnce sync.Once
	prewarmErr  error
}

var (
	testFixtureRootOnce sync.Once
	testFixtureRoot     string
	testFixtureCacheDir string
	testFixtureRootErr  error

	testFixtureMu sync.Mutex
	testFixtures  = make(map[string]*cachedFixture)
)

func TestMain(m *testing.M) {
	code := m.Run()
	if testFixtureRoot != "" {
		_ = os.RemoveAll(testFixtureRoot)
	}
	os.Exit(code)
}

func ensureTestFixtureDirs(t *testing.T) (string, string) {
	t.Helper()
	testFixtureRootOnce.Do(func() {
		dir, err := os.MkdirTemp("", "towncrier-pluginhost-fixtures-*")
		if err != nil {
			testFixtureRootErr = err
			return
		}
		cacheDir := filepath.Join(dir, "wasm-cache")
		if err := os.MkdirAll(cacheDir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			testFixtureRootErr = err
			return
		}
		testFixtureRoot = dir
		testFixtureCacheDir = cacheDir
	})
	require.NoError(t, testFixtureRootErr, "create pluginhost test fixture dir")
	return testFixtureRoot, testFixtureCacheDir
}

func getFixtureSlot(key string) *cachedFixture {
	testFixtureMu.Lock()
	defer testFixtureMu.Unlock()
	slot, ok := testFixtures[key]
	if !ok {
		slot = &cachedFixture{}
		testFixtures[key] = slot
	}
	return slot
}

func buildWasmFixtureBytes(t *testing.T, key, pkgPath string) []byte {
	t.Helper()
	fixtureDir, _ := ensureTestFixtureDirs(t)
	slot := getFixtureSlot("wasm:" + key)
	slot.buildOnce.Do(func() {
		root := repoRootFromPluginHost(t)
		outPath := filepath.Join(fixtureDir, key+".wasm")
		cmd := exec.Command("go", "build", "-trimpath", "-buildmode=c-shared", "-ldflags=-s -w", "-o", outPath, pkgPath)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
		slot.buildLog, slot.buildErr = cmd.CombinedOutput()
		if slot.buildErr != nil {
			return
		}
		slot.bytes, slot.buildErr = os.ReadFile(outPath)
	})
	require.NoError(t, slot.buildErr, "build wasm fixture %s (%s) failed: %s", key, pkgPath, string(slot.buildLog))
	return slot.bytes
}

func prewarmWasmFixture(t *testing.T, key, pkgPath string) ([]byte, string) {
	t.Helper()
	wasmBytes := buildWasmFixtureBytes(t, key, pkgPath)
	_, cacheDir := ensureTestFixtureDirs(t)
	slot := getFixtureSlot("wasm:" + key)
	slot.prewarmOnce.Do(func() {
		primeWazeroOnce()
		ctx := context.Background()
		cache, err := wazero.NewCompilationCacheWithDir(cacheDir)
		if err != nil {
			slot.prewarmErr = err
			return
		}
		// Match wasm_provider.go's WithCloseOnContextDone(true) so ensureTermination=true code is cached.
		rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
			WithCloseOnContextDone(true).
			WithCompilationCache(cache))
		compiled, err := rt.CompileModule(ctx, wasmBytes)
		if err == nil {
			err = compiled.Close(ctx)
		}
		rtCloseErr := rt.Close(ctx)
		cacheCloseErr := cache.Close(ctx)
		slot.prewarmErr = errors.Join(err, rtCloseErr, cacheCloseErr)
	})
	require.NoError(t, slot.prewarmErr, "prewarm wazero cache for fixture %s", key)
	return wasmBytes, cacheDir
}

func buildNativeFixtureBytes(t *testing.T, key, pkgPath string) []byte {
	t.Helper()
	fixtureDir, _ := ensureTestFixtureDirs(t)
	slot := getFixtureSlot("native:" + key)
	slot.buildOnce.Do(func() {
		root := repoRootFromPluginHost(t)
		binName := key
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		outPath := filepath.Join(fixtureDir, binName)
		cmd := exec.Command("go", "build", "-o", outPath, pkgPath)
		cmd.Dir = root
		slot.buildLog, slot.buildErr = cmd.CombinedOutput()
		if slot.buildErr != nil {
			return
		}
		slot.bytes, slot.buildErr = os.ReadFile(outPath)
	})
	require.NoError(t, slot.buildErr, "build native fixture %s (%s) failed: %s", key, pkgPath, string(slot.buildLog))
	return slot.bytes
}
