package pluginhost

import (
	"archive/zip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/stretchr/testify/require"
)

func TestCuratedCatalogSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	origKey := catalogKey
	catalogKey = base64.RawURLEncoding.EncodeToString(pub)
	t.Cleanup(func() { catalogKey = origKey })

	payload, err := json.Marshal([]CuratedRelease{
		{
			UUID:     "com.example.demo",
			Name:     "Demo",
			Version:  "1.0.0",
			Platform: CuratedPlatformWASM,
			URL:      "https://github.com/mrpoundsign/Demo/releases/download/v1.0.0/demo.wasm",
			SHA256:   strings.Repeat("ab", 32),
		},
	})
	require.NoError(t, err)
	sig := ed25519.Sign(priv, payload)
	signed, err := json.Marshal(struct {
		Payload   []byte `json:"payload"`
		Signature []byte `json:"signature"`
	}{Payload: payload, Signature: sig})
	require.NoError(t, err)

	entries, err := verifyCatalog(signed)
	require.NoError(t, err)
	require.Len(t, entries, 1)

	var env struct{ Payload, Signature []byte }
	require.NoError(t, json.Unmarshal(signed, &env))
	env.Payload = append(env.Payload, ' ')
	modified, err := json.Marshal(env)
	require.NoError(t, err)
	_, err = verifyCatalog(modified)
	require.ErrorContains(t, err, "signature")

	_, err = verifyCatalog([]byte(`{`))
	require.Error(t, err)
}

func TestCuratedCatalogOptionalMetadataValidation(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	origKey := catalogKey
	catalogKey = base64.RawURLEncoding.EncodeToString(pub)
	t.Cleanup(func() { catalogKey = origKey })

	signEntries := func(entries []CuratedRelease) []byte {
		payload, marshalErr := json.Marshal(entries)
		require.NoError(t, marshalErr)
		sig := ed25519.Sign(priv, payload)
		raw, envErr := json.Marshal(struct {
			Payload   []byte `json:"payload"`
			Signature []byte `json:"signature"`
		}{Payload: payload, Signature: sig})
		require.NoError(t, envErr)
		return raw
	}

	validSHA := strings.Repeat("ab", 32)
	entries, err := verifyCatalog(signEntries([]CuratedRelease{
		{
			UUID:        "com.example.full",
			Name:        "Full Plugin",
			Version:     "1.0.0",
			Platform:    "wasm",
			URL:         "https://example.com/plugin.wasm",
			SHA256:      validSHA,
			Description: "Helpful plugin description.",
			Author:      "mrpoundsign",
			IconURL:     "https://example.com/icon.svg",
			Homepage:    "https://example.com/project",
		},
		{
			UUID:     "com.example.minimal",
			Name:     "Minimal Plugin",
			Version:  "0.1.0",
			Platform: "wasm",
			URL:      "https://example.com/min.wasm",
			SHA256:   validSHA,
		},
	}))
	require.NoError(t, err)
	require.Len(t, entries, 2)
	require.Equal(t, "Helpful plugin description.", entries[0].Description)
	require.Equal(t, "mrpoundsign", entries[0].Author)
	require.Equal(t, "https://example.com/icon.svg", entries[0].IconURL)
	require.Equal(t, "https://example.com/project", entries[0].Homepage)

	for _, bad := range []CuratedRelease{
		{
			UUID:     "com.example.badicon",
			Name:     "Bad Icon Scheme",
			Version:  "1.0.0",
			Platform: "wasm",
			URL:      "https://example.com/plugin.wasm",
			SHA256:   validSHA,
			IconURL:  "http://example.com/icon.png",
		},
		{
			UUID:     "com.example.badauth",
			Name:     "Bad Icon Userinfo",
			Version:  "1.0.0",
			Platform: "wasm",
			URL:      "https://example.com/plugin.wasm",
			SHA256:   validSHA,
			IconURL:  "https://user:pass@example.com/icon.png",
		},
		{
			UUID:     "com.example.badhome",
			Name:     "Bad Homepage Scheme",
			Version:  "1.0.0",
			Platform: "wasm",
			URL:      "https://example.com/plugin.wasm",
			SHA256:   validSHA,
			Homepage: "javascript:alert(1)",
		},
	} {
		_, err := verifyCatalog(signEntries([]CuratedRelease{bad}))
		require.ErrorContains(t, err, "invalid catalog entry")
	}
}

func TestCuratedPackageIncludesLibrariesAndNames(t *testing.T) {
	dir := t.TempDir()
	library := filepath.Join(dir, "sidecar.dll")
	require.NoError(t, os.WriteFile(library, []byte("release"), 0600))
	original, err := packageDigest(dir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(library, []byte("changed"), 0600))
	changed, err := packageDigest(dir)
	require.NoError(t, err)
	require.NotEqual(t, original, changed)
	require.NoError(t, os.Rename(library, filepath.Join(dir, "other.dll")))
	renamed, err := packageDigest(dir)
	require.NoError(t, err)
	require.NotEqual(t, changed, renamed)
}

func TestCuratedArchiveRejectsParentPath(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "release.zip")
	f, err := os.Create(archive)
	require.NoError(t, err)
	z := zip.NewWriter(f)
	_, err = z.Create("../outside")
	require.NoError(t, err)
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())
	require.Error(t, unpackCurated(archive, filepath.Join(dir, "stage")))
	require.NoFileExists(t, filepath.Join(dir, "outside"))
}

func TestCuratedManualMigration(t *testing.T) {
	const uuid = "com.example.sidecar"
	for _, tc := range []struct {
		name, folder string
		failSave     bool
	}{
		{"custom folder", "streamerbot-csharp", false},
		{"canonical folder", uuid, false},
		{"save failure", "streamerbot-csharp", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			store := config.NewMemoryStore(nil)
			cfg, err := store.Load()
			require.NoError(t, err)
			cfg.Plugins.Enabled = false
			old := config.TrustedNativePlugin{SHA256: "manual"}
			cfg.Plugins.TrustedNative = map[string]config.TrustedNativePlugin{uuid: old}
			require.NoError(t, store.Save(cfg))
			pin := config.TrustedNativePlugin{SHA256: "new", PackageSHA256: "new package"}
			mgr := NewManager(Options{BaseDir: base, Callbacks: HostCallbacks{
				GetConfig: func() *config.Config { c, err := store.Load(); require.NoError(t, err); return c },
				UpdateConfig: func(fn func(*config.Config)) error {
					c, err := store.Load()
					require.NoError(t, err)
					fn(c)
					require.NoError(t, store.Save(c))
					if tc.failSave && c.Plugins.TrustedNative[uuid] == pin {
						return errors.New("save failed")
					}
					return nil
				},
			}})
			t.Cleanup(func() { require.NoError(t, mgr.Close()) })
			oldDir := filepath.Join(base, "native", tc.folder)
			dest := filepath.Join(base, "native", uuid)
			stage := filepath.Join(base, "stage")
			manifest := []byte(`{"uuid":"com.example.sidecar"}`)
			for _, dir := range []string{oldDir, stage} {
				require.NoError(t, os.MkdirAll(dir, 0755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.json"), manifest, 0600))
			}
			require.NoError(t, os.WriteFile(filepath.Join(oldDir, "local-settings"), []byte("original"), 0600))
			dir, err := mgr.ManualCuratedInstall(uuid)
			require.NoError(t, err)
			require.Equal(t, oldDir, dir)
			require.ErrorContains(t, mgr.activateCurated(uuid, stage, dest, pin, ""), "changed")
			require.FileExists(t, filepath.Join(oldDir, "local-settings"))
			err = mgr.activateCurated(uuid, stage, dest, pin, dir)
			saved, loadErr := store.Load()
			require.NoError(t, loadErr)
			backups, globErr := filepath.Glob(filepath.Join(base, "manual-backups", "*", tc.folder, "local-settings"))
			require.NoError(t, globErr)
			if tc.failSave {
				require.ErrorContains(t, err, "save failed")
				require.FileExists(t, filepath.Join(oldDir, "local-settings"))
				require.NoDirExists(t, dest)
				require.Empty(t, backups)
				require.Equal(t, old, saved.Plugins.TrustedNative[uuid])
				return
			}
			require.NoError(t, err)
			require.Len(t, backups, 1)
			require.Equal(t, pin, saved.Plugins.TrustedNative[uuid])
			_, paths := discoverPlugins(base, nil)
			require.Equal(t, []string{filepath.Join(dest, "plugin.json")}, paths)
			require.NoFileExists(t, filepath.Join(dest, "local-settings"))
		})
	}
}

func TestCuratedWASMDigestVerification(t *testing.T) {
	t.Parallel()
	payload := []byte("fake-wasm-module-bytes")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dst := filepath.Join(t.TempDir(), "plugin.wasm")
	require.NoError(t, downloadVerifiedCurated(t.Context(), srv.URL, dst, hexSum, 1<<20))
	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	require.Equal(t, payload, got)

	badDst := filepath.Join(t.TempDir(), "bad.wasm")
	err = downloadVerifiedCurated(t.Context(), srv.URL, badDst, "0000000000000000000000000000000000000000000000000000000000000000", 1<<20)
	require.ErrorContains(t, err, "SHA-256")
}

func TestCuratedWASMMigrationAndVerification(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler curated wasm test in -short mode")
	}
	t.Parallel()

	root := repoRootFromPluginHost(t)
	buildDir := t.TempDir()
	builtWasm := filepath.Join(buildDir, "wsplugin.wasm")
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-ldflags=-s -w", "-o", builtWasm, "./internal/pluginhost/testdata/wsplugin")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	outLog, err := cmd.CombinedOutput()
	require.NoError(t, err, "build wsplugin.wasm failed: %s", string(outLog))
	wasmBytes, err := os.ReadFile(builtWasm)
	require.NoError(t, err)

	const uuid = "com.github.mrpoundsign.towncrier.test.wsplugin"
	base := t.TempDir()
	store := config.NewMemoryStore(nil)
	cfg, err := store.Load()
	require.NoError(t, err)
	cfg.Plugins.Enabled = true
	require.NoError(t, store.Save(cfg))

	mgr := NewManager(Options{
		BaseDir:  base,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { c, err := store.Load(); require.NoError(t, err); return c },
			UpdateConfig: func(fn func(*config.Config)) error {
				c, err := store.Load()
				require.NoError(t, err)
				fn(c)
				return store.Save(c)
			},
		},
	})
	t.Cleanup(func() { require.NoError(t, mgr.Close()) })

	require.NoError(t, mgr.verifyWASMStage(builtWasm, uuid, "1.0.0"))
	sampleMan := &pluginv1.Manifest{Uuid: uuid, Version: "1.0.0"}
	require.ErrorContains(t, checkCuratedManifestMatch(sampleMan, "com.example.wrong", "1.0.0"), "differs")
	require.ErrorContains(t, checkCuratedManifestMatch(sampleMan, uuid, "9.9.9"), "differs")

	// Simulate manual installation under a non-canonical filename.
	manualPath := filepath.Join(base, "wasm", "wsplugin-manual.wasm")
	require.NoError(t, os.MkdirAll(filepath.Dir(manualPath), 0o755))
	require.NoError(t, os.WriteFile(manualPath, wasmBytes, 0o600))
	require.NoError(t, mgr.Start())

	foundManual, err := mgr.ManualCuratedInstall(uuid)
	require.NoError(t, err)
	require.Equal(t, manualPath, foundManual)

	dest := filepath.Join(base, "wasm", uuid+".wasm")
	stagePath := filepath.Join(buildDir, "stage.wasm")
	require.NoError(t, os.WriteFile(stagePath, wasmBytes, 0o600))

	require.ErrorContains(t, mgr.activateCuratedWASM(uuid, stagePath, dest, ""), "changed")
	require.NoError(t, mgr.activateCuratedWASM(uuid, stagePath, dest, manualPath))

	require.FileExists(t, dest)
	require.NoFileExists(t, manualPath)
	backups, err := filepath.Glob(filepath.Join(base, "manual-backups", "*", "wsplugin-manual.wasm"))
	require.NoError(t, err)
	require.Len(t, backups, 1)

	// Reinstall / update when already at canonical destination requires no manual confirmation and cleans up backup.
	nextManual, err := mgr.ManualCuratedInstall(uuid)
	require.NoError(t, err)
	require.Empty(t, nextManual)
	stagePath2 := filepath.Join(buildDir, "stage2.wasm")
	require.NoError(t, os.WriteFile(stagePath2, wasmBytes, 0o600))
	require.NoError(t, mgr.activateCuratedWASM(uuid, stagePath2, dest, ""))
	require.FileExists(t, dest)

	var running bool
	for _, st := range mgr.Plugins() {
		if st.UUID == uuid && st.State == StatusRunning {
			running = true
		}
	}
	require.True(t, running)
}

func TestCuratedInstallDoesNotReloadSiblingPlugin(t *testing.T) {
	base := t.TempDir()
	store := config.NewMemoryStore(nil)
	cfg, err := store.Load()
	require.NoError(t, err)
	cfg.Plugins.Enabled = true
	require.NoError(t, store.Save(cfg))

	const targetUUID = "com.example.target"
	const siblingUUID = "com.example.sibling"
	var stopped []string

	mgr := NewManager(Options{
		BaseDir: base,
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config {
				c, _ := store.Load()
				return c
			},
			UpdateConfig: func(fn func(*config.Config)) error {
				c, loadErr := store.Load()
				if loadErr != nil {
					return loadErr
				}
				fn(c)
				return store.Save(c)
			},
			OnPluginStopped: func(uuid string) {
				stopped = append(stopped, uuid)
			},
		},
	})
	t.Cleanup(func() { require.NoError(t, mgr.Close()) })

	siblingPath := filepath.Join(base, "wasm", siblingUUID+".wasm")
	targetDest := filepath.Join(base, "wasm", targetUUID+".wasm")
	stagePath := filepath.Join(base, "stage.wasm")
	require.NoError(t, os.MkdirAll(filepath.Dir(targetDest), 0755))
	require.NoError(t, os.WriteFile(siblingPath, []byte("sib"), 0600))
	require.NoError(t, os.WriteFile(targetDest, []byte("old-target"), 0600))
	require.NoError(t, os.WriteFile(stagePath, []byte("new-target"), 0600))

	siblingEnt := &pluginEntry{
		mgr:        mgr,
		instanceID: 42,
		uuid:       siblingUUID,
		name:       "Sibling",
		runtime:    pluginv1.RuntimeKind_RUNTIME_KIND_WASM,
		path:       siblingPath,
		state:      StatusRunning,
		logs:       &logBuffer{},
	}
	targetEnt := &pluginEntry{
		mgr:        mgr,
		instanceID: 7,
		uuid:       targetUUID,
		name:       "Target",
		runtime:    pluginv1.RuntimeKind_RUNTIME_KIND_WASM,
		path:       targetDest,
		state:      StatusRunning,
		admitted:   true,
		logs:       &logBuffer{},
	}
	mgr.mu.Lock()
	mgr.entries[siblingUUID] = siblingEnt
	mgr.entries[targetUUID] = targetEnt
	mgr.mu.Unlock()

	// Swapping target stops only target and leaves sibling's instance intact.
	require.NoError(t, mgr.activateCuratedWASM(targetUUID, stagePath, targetDest, ""))
	require.Equal(t, []string{targetUUID}, stopped)

	mgr.mu.RLock()
	stillSibling := mgr.entries[siblingUUID]
	mgr.mu.RUnlock()
	require.Same(t, siblingEnt, stillSibling)
	require.Equal(t, uint64(42), stillSibling.instanceID)
	require.Equal(t, StatusRunning, stillSibling.state)
}

func TestSwapCuratedRollbackPreservesManualWASMRuntime(t *testing.T) {
	base := t.TempDir()
	loc := config.TestLocations(base)
	store, err := config.NewFileStore(loc)
	require.NoError(t, err)
	cfg := config.DefaultConfig()
	cfg.Plugins.Enabled = true
	require.NoError(t, store.Save(cfg))

	mgr := NewManager(Options{
		BaseDir:  base,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config {
				c, _ := store.Load()
				return c
			},
			UpdateConfig: func(fn func(*config.Config)) error {
				c, loadErr := store.Load()
				if loadErr != nil {
					return loadErr
				}
				fn(c)
				return store.Save(c)
			},
		},
	})
	t.Cleanup(func() { require.NoError(t, mgr.Close()) })

	// Create a manual WASM file and a native stage directory to swap over it.
	const pluginUUID = "com.example.crossrt"
	manualWasm := filepath.Join(base, "wasm", "manual.wasm")
	nativeStage := filepath.Join(base, "stage-native")
	nativeDest := filepath.Join(base, "native", pluginUUID)
	require.NoError(t, os.MkdirAll(filepath.Dir(manualWasm), 0o755))
	require.NoError(t, os.MkdirAll(nativeStage, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(nativeDest), 0o755))
	require.NoError(t, os.WriteFile(manualWasm, []byte("not-real-wasm"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(nativeStage, "plugin.json"), []byte(`{"uuid":"`+pluginUUID+`","name":"CrossRT"}`), 0o600))

	// Seed mgr.entries with the running manual WASM entry so manualCuratedInstall resolves its UUID.
	mgr.mu.Lock()
	mgr.entries[pluginUUID] = &pluginEntry{
		mgr:     mgr,
		uuid:    pluginUUID,
		name:    "CrossRT",
		runtime: pluginv1.RuntimeKind_RUNTIME_KIND_WASM,
		path:    manualWasm,
		state:   StatusRunning,
		logs:    &logBuffer{},
	}
	mgr.mu.Unlock()

	// Force onMoved to fail so swapCuratedInstall rolls back to manualWasm.
	err = mgr.swapCuratedInstall(pluginUUID, nativeStage, nativeDest, manualWasm, false, func() error {
		return os.ErrPermission
	})
	require.ErrorIs(t, err, os.ErrPermission)

	// The reloaded error entry must target manualWasm directly (WASM loader), NOT manualWasm/plugin.json (native loader).
	mgr.mu.RLock()
	var reloadedPath string
	var reloadedRT pluginv1.RuntimeKind
	for _, ent := range mgr.entries {
		reloadedPath = ent.path
		reloadedRT = ent.runtime
	}
	mgr.mu.RUnlock()
	require.Equal(t, manualWasm, reloadedPath)
	require.Equal(t, pluginv1.RuntimeKind_RUNTIME_KIND_WASM, reloadedRT)
}
