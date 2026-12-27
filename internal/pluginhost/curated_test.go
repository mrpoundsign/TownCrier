package pluginhost

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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

	buildDir := t.TempDir()
	builtWasm := filepath.Join(buildDir, "wsplugin.wasm")
	wasmBytes, wasmCacheDir := prewarmWasmFixture(t, "wsplugin", "./internal/pluginhost/testdata/wsplugin")
	require.NoError(t, os.WriteFile(builtWasm, wasmBytes, 0o600))

	const uuid = "com.github.mrpoundsign.towncrier.test.wsplugin"
	base := t.TempDir()
	store := config.NewMemoryStore(nil)
	cfg, err := store.Load()
	require.NoError(t, err)
	cfg.Plugins.Enabled = true
	require.NoError(t, store.Save(cfg))

	mgr := NewManager(Options{
		BaseDir:      base,
		KVDBPath:     ":memory:",
		WasmCacheDir: wasmCacheDir,
		Secrets:      secrets.NewMemoryStore(),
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

func TestUnpackCuratedRejectsSpoofedUncompressedSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "spoofed.zip")

	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, err := z.Create("bomb.bin")
	require.NoError(t, err)
	_, err = w.Write(bytes.Repeat([]byte("A"), 4096))
	require.NoError(t, err)
	require.NoError(t, z.Close())

	raw := buf.Bytes()
	// Patch uncompressed size to 10 in local file header (offset 22),
	// optional data descriptor (0x08074b50, offset 12), and central directory header (offset 24).
	lfhSig := []byte{0x50, 0x4b, 0x03, 0x04}
	ddSig := []byte{0x50, 0x4b, 0x07, 0x08}
	cdfhSig := []byte{0x50, 0x4b, 0x01, 0x02}

	lfhOff := bytes.Index(raw, lfhSig)
	require.GreaterOrEqual(t, lfhOff, 0)
	binary.LittleEndian.PutUint32(raw[lfhOff+22:lfhOff+26], 10)
	if ddOff := bytes.Index(raw, ddSig); ddOff >= 0 && ddOff+16 <= len(raw) {
		binary.LittleEndian.PutUint32(raw[ddOff+12:ddOff+16], 10)
	}
	cdfhOff := bytes.Index(raw, cdfhSig)
	require.GreaterOrEqual(t, cdfhOff, 0)
	binary.LittleEndian.PutUint32(raw[cdfhOff+24:cdfhOff+28], 10)

	require.NoError(t, os.WriteFile(archive, raw, 0o600))

	// Sanity check: ZIP reader actually reports the forged size of 10 bytes.
	zr, err := zip.OpenReader(archive)
	require.NoError(t, err)
	require.Len(t, zr.File, 1)
	require.Equal(t, uint64(10), zr.File[0].UncompressedSize64)
	require.NoError(t, zr.Close())

	stage := filepath.Join(dir, "stage")
	err = unpackCuratedWithLimit(archive, stage, 1024)
	// Go's archive/zip checksumReader rejects reads beyond the forged UncompressedSize64 (zip.ErrFormat),
	// and copyZipFile removes the partial file on error. Direct LimitReader cap enforcement is tested
	// separately in TestCopyZipFileEnforcesByteLimit.
	require.ErrorIs(t, err, zip.ErrFormat)
	require.NoFileExists(t, filepath.Join(stage, "bomb.bin"))
}

func TestCopyZipFileEnforcesByteLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "big.zip")

	f, err := os.Create(archive)
	require.NoError(t, err)
	z := zip.NewWriter(f)
	w, err := z.Create("payload.bin")
	require.NoError(t, err)
	_, err = w.Write(bytes.Repeat([]byte("Z"), 4096))
	require.NoError(t, err)
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())

	zr, err := zip.OpenReader(archive)
	require.NoError(t, err)
	defer func() { _ = zr.Close() }()

	dst := filepath.Join(dir, "payload.bin")
	n, err := copyZipFile(zr.File[0], dst, 1024)
	require.ErrorContains(t, err, "maximum unpacked size")
	require.Equal(t, int64(1025), n)
	require.NoFileExists(t, dst)
}

func TestUnpackCuratedCumulativeLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "multi.zip")

	f, err := os.Create(archive)
	require.NoError(t, err)
	z := zip.NewWriter(f)
	for _, name := range []string{"a.bin", "b.bin"} {
		w, createErr := z.Create(name)
		require.NoError(t, createErr)
		_, writeErr := w.Write(bytes.Repeat([]byte("B"), 700))
		require.NoError(t, writeErr)
	}
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())

	stage := filepath.Join(dir, "stage")
	err = unpackCuratedWithLimit(archive, stage, 1024)
	require.Error(t, err)
	require.FileExists(t, filepath.Join(stage, "a.bin"))
	require.NoFileExists(t, filepath.Join(stage, "b.bin"))
}

func TestUnpackCuratedRejectsTooManyEntries(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "many.zip")

	f, err := os.Create(archive)
	require.NoError(t, err)
	z := zip.NewWriter(f)
	for i := range maxCuratedArchiveEntries + 1 {
		_, createErr := z.Create(fmt.Sprintf("d/f-%d", i))
		require.NoError(t, createErr)
	}
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())

	// Pre-parse bounded central-directory scan rejects oversized archives before zip.NewReader allocates entries.
	_, _, err = openValidatedCuratedZip(archive, maxCuratedArchiveEntries)
	require.ErrorContains(t, err, "maximum entry count")

	// Forged EOCD claiming only 1 entry must still be rejected by the bounded central-directory scan.
	raw, readErr := os.ReadFile(archive)
	require.NoError(t, readErr)
	eocdSig := []byte{0x50, 0x4b, 0x05, 0x06}
	eocdOff := bytes.LastIndex(raw, eocdSig)
	require.GreaterOrEqual(t, eocdOff, 0)
	binary.LittleEndian.PutUint16(raw[eocdOff+8:eocdOff+10], 1)
	binary.LittleEndian.PutUint16(raw[eocdOff+10:eocdOff+12], 1)
	forgedArchive := filepath.Join(dir, "forged-eocd.zip")
	require.NoError(t, os.WriteFile(forgedArchive, raw, 0o600))
	_, _, err = openValidatedCuratedZip(forgedArchive, maxCuratedArchiveEntries)
	require.ErrorContains(t, err, "maximum entry count")

	stage := filepath.Join(dir, "stage")
	err = unpackCuratedWithLimit(archive, stage, 1<<20)
	require.ErrorContains(t, err, "maximum entry count")
}

func TestOpenValidatedCuratedZipRejectsBoundaryAndCountMismatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, name := range []string{"a.txt", "b.txt"} {
		w, err := z.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte("ok"))
		require.NoError(t, err)
	}
	require.NoError(t, z.Close())
	base := buf.Bytes()
	eocdSig := []byte{0x50, 0x4b, 0x05, 0x06}
	eocdOff := bytes.LastIndex(base, eocdSig)
	require.GreaterOrEqual(t, eocdOff, 0)

	// 1. Declared entry count mismatch (1 vs actual 2).
	mismatch := bytes.Clone(base)
	binary.LittleEndian.PutUint16(mismatch[eocdOff+10:eocdOff+12], 1)
	pMismatch := filepath.Join(dir, "count-mismatch.zip")
	require.NoError(t, os.WriteFile(pMismatch, mismatch, 0o600))
	_, _, err := openValidatedCuratedZip(pMismatch, maxCuratedArchiveEntries)
	require.ErrorIs(t, err, zip.ErrFormat)

	// 2. Central directory does not end at EOCD (cdSize shrunk by 1 byte).
	badBound := bytes.Clone(base)
	cdSize := binary.LittleEndian.Uint32(badBound[eocdOff+12 : eocdOff+16])
	binary.LittleEndian.PutUint32(badBound[eocdOff+12:eocdOff+16], cdSize-1)
	pBadBound := filepath.Join(dir, "bad-boundary.zip")
	require.NoError(t, os.WriteFile(pBadBound, badBound, 0o600))
	_, _, err = openValidatedCuratedZip(pBadBound, maxCuratedArchiveEntries)
	require.ErrorIs(t, err, zip.ErrFormat)
}

func TestOpenValidatedCuratedZipZIP64(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, err := z.Create("hello.txt")
	require.NoError(t, err)
	_, err = w.Write([]byte("zip64-payload"))
	require.NoError(t, err)
	require.NoError(t, z.Close())

	base := buf.Bytes()
	eocdSig := []byte{0x50, 0x4b, 0x05, 0x06}
	eocdOff := bytes.LastIndex(base, eocdSig)
	require.GreaterOrEqual(t, eocdOff, 0)
	cdEntries := uint64(binary.LittleEndian.Uint16(base[eocdOff+10 : eocdOff+12]))
	cdSize := uint64(binary.LittleEndian.Uint32(base[eocdOff+12 : eocdOff+16]))
	cdOffset := uint64(binary.LittleEndian.Uint32(base[eocdOff+16 : eocdOff+20]))

	buildZ64 := func(z64Entries, z64CDSize, z64CDOff, locZ64Off uint64) []byte {
		var out bytes.Buffer
		out.Write(base[:eocdOff])
		var z64 [56]byte
		copy(z64[0:4], []byte{0x50, 0x4b, 0x06, 0x06})
		binary.LittleEndian.PutUint64(z64[4:12], 44)
		binary.LittleEndian.PutUint16(z64[12:14], 45)
		binary.LittleEndian.PutUint16(z64[14:16], 45)
		binary.LittleEndian.PutUint64(z64[24:32], z64Entries)
		binary.LittleEndian.PutUint64(z64[32:40], z64Entries)
		binary.LittleEndian.PutUint64(z64[40:48], z64CDSize)
		binary.LittleEndian.PutUint64(z64[48:56], z64CDOff)
		out.Write(z64[:])
		var loc [20]byte
		copy(loc[0:4], []byte{0x50, 0x4b, 0x06, 0x07})
		binary.LittleEndian.PutUint64(loc[8:16], locZ64Off)
		binary.LittleEndian.PutUint32(loc[16:20], 1)
		out.Write(loc[:])
		var eocd [22]byte
		copy(eocd[0:4], eocdSig)
		binary.LittleEndian.PutUint16(eocd[8:10], 0xFFFF)
		binary.LittleEndian.PutUint16(eocd[10:12], 0xFFFF)
		binary.LittleEndian.PutUint32(eocd[12:16], 0xFFFFFFFF)
		binary.LittleEndian.PutUint32(eocd[16:20], 0xFFFFFFFF)
		out.Write(eocd[:])
		return out.Bytes()
	}

	// Valid ZIP64 archive passes pre-validation and unpacks cleanly.
	validPath := filepath.Join(dir, "valid-z64.zip")
	require.NoError(t, os.WriteFile(validPath, buildZ64(cdEntries, cdSize, cdOffset, uint64(eocdOff)), 0o600))
	f, zr, err := openValidatedCuratedZip(validPath, maxCuratedArchiveEntries)
	require.NoError(t, err)
	require.Len(t, zr.File, 1)
	require.NoError(t, f.Close())
	stage := filepath.Join(dir, "stage-z64")
	require.NoError(t, unpackCuratedWithLimit(validPath, stage, 1024))
	got, err := os.ReadFile(filepath.Join(stage, "hello.txt"))
	require.NoError(t, err)
	require.Equal(t, []byte("zip64-payload"), got)

	// Forged ZIP64 declaredEntries mismatch fails with zip.ErrFormat.
	mismatchPath := filepath.Join(dir, "mismatch-z64.zip")
	require.NoError(t, os.WriteFile(mismatchPath, buildZ64(2, cdSize, cdOffset, uint64(eocdOff)), 0o600))
	_, _, err = openValidatedCuratedZip(mismatchPath, maxCuratedArchiveEntries)
	require.ErrorIs(t, err, zip.ErrFormat)

	// Forged ZIP64 declaredEntries above maxEntries fails with entry count error.
	tooManyPath := filepath.Join(dir, "toomany-z64.zip")
	require.NoError(t, os.WriteFile(tooManyPath, buildZ64(uint64(maxCuratedArchiveEntries+1), cdSize, cdOffset, uint64(eocdOff)), 0o600))
	_, _, err = openValidatedCuratedZip(tooManyPath, maxCuratedArchiveEntries)
	require.ErrorContains(t, err, "maximum entry count")

	// Forged ZIP64 locator offset / boundary mismatch fails with zip.ErrFormat.
	badLocPath := filepath.Join(dir, "badloc-z64.zip")
	require.NoError(t, os.WriteFile(badLocPath, buildZ64(cdEntries, cdSize, cdOffset, uint64(eocdOff)+1), 0o600))
	_, _, err = openValidatedCuratedZip(badLocPath, maxCuratedArchiveEntries)
	require.ErrorIs(t, err, zip.ErrFormat)
}
