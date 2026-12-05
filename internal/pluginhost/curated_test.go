package pluginhost

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestCuratedCatalogSignature(t *testing.T) {
	entries, err := verifyCatalog(fallbackCatalog)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	var env struct{ Payload, Signature []byte }
	require.NoError(t, json.Unmarshal(fallbackCatalog, &env))
	env.Payload = append(env.Payload, ' ')
	modified, err := json.Marshal(env)
	require.NoError(t, err)
	_, err = verifyCatalog(modified)
	require.ErrorContains(t, err, "signature")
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
