//go:build !windows

package pluginhost

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestUnixNativeStagingSecurityAndSymlinks(t *testing.T) {
	root := t.TempDir()
	plugDir := filepath.Join(root, "plugin")
	stageRoot := filepath.Join(root, "stage")
	require.NoError(t, os.MkdirAll(filepath.Join(plugDir, "lib"), 0o755))

	origBytes := []byte("verified-native-binary-v1")
	binPath := filepath.Join(plugDir, "demo")
	require.NoError(t, os.WriteFile(binPath, origBytes, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "lib", "libfoo.so.1"), []byte("so-bytes"), 0o644))
	require.NoError(t, os.Symlink("libfoo.so.1", filepath.Join(plugDir, "lib", "libfoo.so")))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(`{
		"uuid": "com.example.unix",
		"name": "Unix Demo",
		"version": "1.0.0",
		"binaries": {"linux/amd64": "demo", "linux/arm64": "demo", "darwin/amd64": "demo", "darwin/arm64": "demo"}
	}`), 0o644))

	info, err := parseNativeDescriptor(filepath.Join(plugDir, "plugin.json"))
	require.NoError(t, err)

	// Insecure staging root (group/other writable) must be rejected.
	insecureStage := filepath.Join(root, "insecure-stage")
	require.NoError(t, os.MkdirAll(insecureStage, 0o777))
	require.NoError(t, os.Chmod(insecureStage, 0o777))
	_, _, err = prepareVerifiedNativeExec(insecureStage, info, nil)
	require.ErrorContains(t, err, "insecure permissions")

	// Symlinked staging root must be rejected.
	realStage := filepath.Join(root, "real-stage")
	require.NoError(t, os.MkdirAll(realStage, 0o700))
	linkStage := filepath.Join(root, "link-stage")
	require.NoError(t, os.Symlink(realStage, linkStage))
	_, _, err = prepareVerifiedNativeExec(linkStage, info, nil)
	require.ErrorContains(t, err, "real directory")

	// Valid staging preserves internal versioned symlink and blocks post-verify tampering.
	prep, res, err := prepareVerifiedNativeExec(stageRoot, info, nil)
	require.NoError(t, err)
	require.Equal(t, info.dirSHA256, res.dirSHA256)
	stageDir := filepath.Dir(prep.execPath)
	require.NoError(t, os.WriteFile(binPath, []byte("tampered"), 0o755))
	gotBin, err := os.ReadFile(prep.execPath)
	require.NoError(t, err)
	require.Equal(t, origBytes, gotBin)
	gotLink, err := os.Readlink(filepath.Join(stageDir, "lib", "libfoo.so"))
	require.NoError(t, err)
	require.Equal(t, "libfoo.so.1", gotLink)
	prep.cleanup()
	require.NoDirExists(t, stageDir)

	// Restore binary and verify sibling tamper produces a different dirSHA256.
	require.NoError(t, os.WriteFile(binPath, origBytes, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "lib", "libfoo.so.1"), []byte("evil-so"), 0o644))
	tamperedPrep, tamperedRes, err := prepareVerifiedNativeExec(stageRoot, info, nil)
	require.NoError(t, err)
	require.NotEqual(t, info.dirSHA256, tamperedRes.dirSHA256)
	tamperedPrep.cleanup()

	// Escaping symlink must be rejected explicitly.
	escapeDir := filepath.Join(root, "escape-plug")
	require.NoError(t, os.MkdirAll(escapeDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(escapeDir, "demo"), origBytes, 0o755))
	require.NoError(t, os.Symlink("/etc/passwd", filepath.Join(escapeDir, "bad.so")))
	_, err = nativeDirDigest(escapeDir)
	require.ErrorContains(t, err, "relative")

	// Chained relative symlink escaping root via intermediate symlink must be rejected by os.OpenRoot.
	chainDir := filepath.Join(root, "chain-plug")
	require.NoError(t, os.MkdirAll(filepath.Join(chainDir, "a"), 0o755))
	require.NoError(t, os.Symlink("..", filepath.Join(chainDir, "a", "up")))
	require.NoError(t, os.Symlink("up/..", filepath.Join(chainDir, "a", "escape")))
	_, err = nativeDirDigest(chainDir)
	require.Error(t, err)

	// Relative TMPDIR pointing to an existing dir must still return an absolute staged path.
	relParent := t.TempDir()
	relTmp := filepath.Join(relParent, "rel-tmp")
	require.NoError(t, os.MkdirAll(relTmp, 0o700))
	t.Chdir(relParent)
	t.Setenv("TMPDIR", "rel-tmp")
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "lib", "libfoo.so.1"), []byte("so-bytes"), 0o644))
	relPrep, _, err := prepareVerifiedNativeExec("", info, nil)
	require.NoError(t, err)
	require.True(t, filepath.IsAbs(relPrep.execPath))
	relStageDir := filepath.Dir(relPrep.execPath)
	relPrep.cleanup()
	require.NoDirExists(t, relStageDir)
}

func TestUnixNativeDiscoveryDoesNotBlockOnFIFO(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fifoPath := filepath.Join(dir, "plugin.json")
	require.NoError(t, syscall.Mkfifo(fifoPath, 0o600))

	done := make(chan error, 1)
	go func() {
		_, err := parseNativeDescriptor(fifoPath)
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("parseNativeDescriptor blocked on FIFO")
	}
}

func TestNativeDisabledPluginSkipsPackageHashing(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	plugDir := filepath.Join(baseDir, "native", "disabled-fifo")
	require.NoError(t, os.MkdirAll(plugDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(`{
		"uuid": "com.example.disabled",
		"name": "Disabled Native",
		"version": "1.0.0",
		"binaries": {"linux/amd64": "demo", "linux/arm64": "demo", "darwin/amd64": "demo", "darwin/arm64": "demo"}
	}`), 0o644))
	require.NoError(t, syscall.Mkfifo(filepath.Join(plugDir, "blocker.fifo"), 0o600))

	cfg := config.DefaultConfig()
	cfg.Plugins.DisabledPlugins = []string{"com.example.disabled"}
	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
		},
	})
	defer func() { _ = mgr.Close() }()

	ent := mgr.loadNativeEntry(filepath.Join(plugDir, "plugin.json"), cfg)
	require.Equal(t, StatusDisabled, ent.state)
	require.Empty(t, ent.binarySHA256)
	require.Empty(t, ent.dirSHA256)
}

func TestNativeDirDigestRejectsExcessiveEmptyDirs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for i := range maxNativeStageEntries + 1 {
		require.NoError(t, os.Mkdir(filepath.Join(dir, fmt.Sprintf("d-%d", i)), 0o755))
	}
	_, err := nativeDirDigest(dir)
	require.ErrorContains(t, err, "entry count limit")
}

func TestNativeRelativeDescriptorPathAndSiblingTrustInvalidation(t *testing.T) {
	root := t.TempDir()
	baseDir := filepath.Join(root, "plugins")
	plugDir, _ := writeNativeEchoPluginDir(t, baseDir, "rel-echo", "com.example.rel")
	depPath := filepath.Join(plugDir, "dep.dll")
	require.NoError(t, os.WriteFile(depPath, []byte("dep-v1"), 0o644))

	t.Chdir(root)
	cfg := config.DefaultConfig()
	mgr := NewManager(Options{
		BaseDir:  "plugins",
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
			UpdateConfig: func(fn func(c *config.Config)) error {
				fn(cfg)
				return nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	ent := mgr.loadNativeEntry(filepath.Join("plugins", "native", "rel-echo", "plugin.json"), cfg)
	require.Equal(t, StatusAwaitingTrust, ent.state)
	require.NotEmpty(t, ent.binarySHA256)
	require.NotEmpty(t, ent.dirSHA256)

	cfg.Plugins.TrustedNative["com.example.rel"] = config.TrustedNativePlugin{
		SHA256:    ent.binarySHA256,
		DirSHA256: ent.dirSHA256,
	}
	// Modifying a sibling dependency must invalidate trust even though the main binary is unchanged.
	require.NoError(t, os.WriteFile(depPath, []byte("dep-tampered"), 0o644))
	entAfter := mgr.loadNativeEntry(filepath.Join("plugins", "native", "rel-echo", "plugin.json"), cfg)
	require.Equal(t, StatusAwaitingTrust, entAfter.state)
}

func TestTwoManagersSharingStageRootDoNotDeleteEachOthersLiveStages(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	stageRoot := filepath.Join(baseDir, ".native-stage")
	liveDir := filepath.Join(stageRoot, "run-other-manager-live")
	require.NoError(t, os.MkdirAll(liveDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(liveDir, "sentinel.txt"), []byte("alive"), 0o600))

	cfg := config.DefaultConfig()
	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
		},
	})
	require.NoError(t, mgr.Reload())
	require.NoError(t, mgr.Close())
	require.FileExists(t, filepath.Join(liveDir, "sentinel.txt"))
}

func TestNativeDirDigestNewlineFilenameCollisionResistance(t *testing.T) {
	t.Parallel()
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir1, "a"), []byte("1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir1, "b\nc"), []byte("2"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir2, "a\nb"), []byte("1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir2, "c"), []byte("2"), 0o600))

	d1, err := nativeDirDigest(dir1)
	require.NoError(t, err)
	d2, err := nativeDirDigest(dir2)
	require.NoError(t, err)
	require.NotEqual(t, d1, d2)
}

func TestNativeRecursiveWalkDoesNotBlockOnSubdirFIFO(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	require.NoError(t, syscall.Mkfifo(filepath.Join(sub, "blocker.fifo"), 0o600))

	done := make(chan error, 1)
	go func() {
		_, err := nativeDirDigest(dir)
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("nativeDirDigest blocked on FIFO in subdirectory")
	}
}
