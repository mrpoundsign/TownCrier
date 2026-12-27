//go:build !windows

package pluginhost

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
)

func openDirNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func openRegularNoFollow(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%q is not a regular file", path)
	}
	return f, fi, nil
}

func openRegularForStage(path string, _ bool) (*os.File, os.FileInfo, error) {
	return openRegularNoFollow(path)
}

func stagedFileMode(srcMode os.FileMode, isMainBin bool) os.FileMode {
	if isMainBin {
		return 0o700
	}
	return (srcMode.Perm() & 0o700) | 0o400
}

func handleStageSymlink(stageDir, pluginDir, fullPath, slashRel string) (string, error) {
	target, err := validateInternalSymlink(pluginDir, fullPath)
	if err != nil {
		return "", err
	}
	if stageDir != "" {
		dstPath := filepath.Join(stageDir, filepath.FromSlash(slashRel))
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
			return "", err
		}
		if err := os.Symlink(target, dstPath); err != nil {
			return "", fmt.Errorf("stage symlink %q: %w", slashRel, err)
		}
	}
	return target, nil
}

func rejectSymlinkComponents(pluginDir, binPath string) (string, error) {
	rel, err := filepath.Rel(pluginDir, binPath)
	if err != nil {
		return "", fmt.Errorf("resolve native binary relative path: %w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("native plugin binary %q escapes plugin directory %q", binPath, pluginDir)
	}

	cur := filepath.Clean(pluginDir)
	fi, err := os.Lstat(cur)
	if err != nil {
		return "", fmt.Errorf("stat plugin directory %q: %w", cur, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return "", fmt.Errorf("native plugin directory %q must be a real directory", cur)
	}

	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, lstatErr := os.Lstat(cur)
		if lstatErr != nil {
			return "", fmt.Errorf("stat native path %q: %w", cur, lstatErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("native plugin path %q must not traverse symlinks", cur)
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() {
			return "", fmt.Errorf("native plugin binary %q is not a regular file", cur)
		}
	}
	return rel, nil
}

func resolveNativeStageRoot(stageRoot, pluginDir string) (string, error) {
	trimmed := strings.TrimSpace(stageRoot)
	if trimmed != "" {
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			return "", fmt.Errorf("resolve native staging root: %w", err)
		}
		if netguard.IsSubpath(pluginDir, abs) {
			return "", fmt.Errorf("native staging root %q must not be inside plugin directory %q", abs, pluginDir)
		}
		if err := os.MkdirAll(abs, 0o700); err != nil {
			return "", fmt.Errorf("create native staging root: %w", err)
		}
		fi, err := os.Lstat(abs)
		if err != nil {
			return "", fmt.Errorf("stat native staging root: %w", err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return "", fmt.Errorf("native staging root %q must be a real directory", abs)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != uint32(os.Geteuid()) {
			return "", fmt.Errorf("native staging root %q is not owned by current user", abs)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			return "", fmt.Errorf("native staging root %q has insecure permissions %o (expected 0700)", abs, fi.Mode().Perm())
		}
		return abs, nil
	}
	absTmp, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", fmt.Errorf("resolve temp staging root: %w", err)
	}
	fi, err := os.Stat(absTmp)
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("temp staging root %q is not an accessible directory", absTmp)
	}
	return absTmp, nil
}

func createPrivateStageDir(root string) (string, error) {
	return os.MkdirTemp(root, "run-*")
}

func finalizeStagedExec(stageDir, stageBinPath string, symlinkRels []string) (string, func(), error) {
	if err := verifyStagedSymlinks(stageDir, symlinkRels); err != nil {
		return "", nil, err
	}
	if err := os.Chmod(stageBinPath, 0o500); err != nil {
		return "", nil, fmt.Errorf("chmod staged native plugin: %w", err)
	}
	absExecPath, err := filepath.Abs(stageBinPath)
	if err != nil {
		return "", nil, fmt.Errorf("resolve staged executable path: %w", err)
	}
	return absExecPath, nil, nil
}

func prepareVerifiedNativeExec(stageRoot string, info nativeDescriptorInfo, logs *logBuffer) (*verifiedNativeExec, nativeWalkResult, error) {
	absPluginDir, err := filepath.Abs(info.dirAbs)
	if err != nil {
		return nil, nativeWalkResult{}, fmt.Errorf("resolve plugin directory: %w", err)
	}
	relBin, err := rejectSymlinkComponents(absPluginDir, info.binAbs)
	if err != nil {
		return nil, nativeWalkResult{}, err
	}

	root, err := resolveNativeStageRoot(stageRoot, absPluginDir)
	if err != nil {
		return nil, nativeWalkResult{}, err
	}
	stageDir, err := createPrivateStageDir(root)
	if err != nil {
		return nil, nativeWalkResult{}, fmt.Errorf("create native plugin staging dir: %w", err)
	}
	cleanup := sync.OnceFunc(func() { removeStageDirWithRetry(stageDir, logs) })
	ok := false
	defer func() {
		if !ok {
			cleanup()
		}
	}()

	res, err := walkNativePackage(nativeWalkOpts{
		pluginDir:          absPluginDir,
		stageDir:           stageDir,
		binRel:             relBin,
		expectedDescSHA256: info.descSHA256,
	})
	if err != nil {
		return nil, nativeWalkResult{}, err
	}

	stageBinPath := filepath.Join(stageDir, relBin)
	execPath, afterStart, err := finalizeStagedExec(stageDir, stageBinPath, res.symlinkRels)
	if err != nil {
		return nil, nativeWalkResult{}, err
	}
	ok = true
	return &verifiedNativeExec{
		execPath:   execPath,
		afterStart: afterStart,
		cleanup:    cleanup,
	}, res, nil
}
