//go:build windows

package pluginhost

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWindowsNativeStagingSecurity(t *testing.T) {
	root := t.TempDir()
	plugDir := filepath.Join(root, "plugin")
	stageRoot := filepath.Join(root, "stage")
	require.NoError(t, os.MkdirAll(plugDir, 0o755))

	origBin := []byte("verified-windows-exe-v1")
	origDLL := []byte("verified-windows-dll-v1")
	binPath := filepath.Join(plugDir, "demo.exe")
	dllPath := filepath.Join(plugDir, "dep.dll")
	require.NoError(t, os.WriteFile(binPath, origBin, 0o644))
	require.NoError(t, os.WriteFile(dllPath, origDLL, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(`{
		"uuid": "com.example.win",
		"name": "Win Demo",
		"version": "1.0.0",
		"binaries": {"`+runtime.GOOS+`/`+runtime.GOARCH+`": "demo.exe"}
	}`), 0o644))

	info, err := parseNativeDescriptor(filepath.Join(plugDir, "plugin.json"))
	require.NoError(t, err)

	// Extensionless binary must be rejected on Windows.
	noExtInfo := info
	noExtPath := filepath.Join(plugDir, "demo")
	require.NoError(t, os.WriteFile(noExtPath, origBin, 0o644))
	noExtInfo.binAbs = noExtPath
	_, _, err = prepareVerifiedNativeExec(stageRoot, noExtInfo, nil)
	require.ErrorContains(t, err, "explicit file extension")

	// Valid staging applies private DACL, locks exe with FILE_SHARE_READ, and isolates sibling DLL.
	prep, res, err := prepareVerifiedNativeExec(stageRoot, info, nil)
	require.NoError(t, err)
	require.Equal(t, info.dirSHA256, res.dirSHA256)
	stageDir := filepath.Dir(prep.execPath)
	require.NoError(t, verifyWindowsDirOwner(stageDir))

	_, openErr := os.OpenFile(prep.execPath, os.O_WRONLY, 0)
	require.Error(t, openErr)

	require.NoError(t, os.WriteFile(dllPath, []byte("tampered-dll"), 0o644))
	gotDLL, err := os.ReadFile(filepath.Join(stageDir, "dep.dll"))
	require.NoError(t, err)
	require.Equal(t, origDLL, gotDLL)

	prep.afterStart()
	prep.cleanup()
	require.NoDirExists(t, stageDir)

	// Junction (reparse point) inside plugin directory must be rejected.
	targetDir := filepath.Join(root, "outside")
	require.NoError(t, os.MkdirAll(targetDir, 0o755))
	juncPath := filepath.Join(plugDir, "junc")
	if out, jErr := exec.Command("cmd", "/c", "mklink", "/J", juncPath, targetDir).CombinedOutput(); jErr == nil {
		defer func() { _ = os.Remove(juncPath) }()
		_, err = nativeDirDigest(plugDir)
		require.Error(t, err)
	} else {
		t.Logf("skipping junction creation: %s (%v)", string(out), jErr)
	}
}
