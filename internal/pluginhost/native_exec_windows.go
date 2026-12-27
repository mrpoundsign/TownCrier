//go:build windows

package pluginhost

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
)

func openDirNoFollow(path string) (*os.File, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("convert path %q: %w", path, err)
	}
	handle, err := windows.CreateFile(
		ptr,
		windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("%q is not a real directory", path)
	}
	return os.NewFile(uintptr(handle), path), nil
}

func openWindowsRegularNoFollow(path string, shareMode uint32) (*os.File, os.FileInfo, windows.Handle, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("convert path %q: %w", path, err)
	}
	handle, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ,
		shareMode,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, nil, 0, err
	}
	ft, ftErr := windows.GetFileType(handle)
	if ftErr != nil || ft != windows.FILE_TYPE_DISK {
		_ = windows.CloseHandle(handle)
		return nil, nil, 0, fmt.Errorf("%q is not a disk file", path)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, nil, 0, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = windows.CloseHandle(handle)
		return nil, nil, 0, fmt.Errorf("%q is not a regular file", path)
	}
	f := os.NewFile(uintptr(handle), path)
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, 0, err
	}
	return f, fi, handle, nil
}

func openRegularNoFollow(path string) (*os.File, os.FileInfo, error) {
	f, fi, _, err := openWindowsRegularNoFollow(path, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	return f, fi, err
}

func openRegularForStage(path string, forStage bool) (*os.File, os.FileInfo, error) {
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	if forStage {
		share = windows.FILE_SHARE_READ
	}
	f, fi, _, err := openWindowsRegularNoFollow(path, share)
	return f, fi, err
}

func stagedFileMode(_ os.FileMode, _ bool) os.FileMode {
	return 0o600
}

func handleStageSymlink(_, _, _, slashRel string) (string, error) {
	return "", fmt.Errorf("native plugin path %q must not contain symlinks or reparse points", slashRel)
}

func stripWindowsExtendedPrefix(p string) string {
	if strings.HasPrefix(p, `\\?\UNC\`) {
		return `\\` + strings.TrimPrefix(p, `\\?\UNC\`)
	}
	return strings.TrimPrefix(p, `\\?\`)
}

func rejectReparseComponents(pluginDir, binPath string) (string, string, error) {
	rel, err := filepath.Rel(pluginDir, binPath)
	if err != nil {
		return "", "", fmt.Errorf("resolve native binary relative path: %w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", fmt.Errorf("native plugin binary %q escapes plugin directory %q", binPath, pluginDir)
	}

	cur := filepath.Clean(pluginDir)
	check := func(p string) error {
		ptr, ptrErr := windows.UTF16PtrFromString(p)
		if ptrErr != nil {
			return fmt.Errorf("convert path %q: %w", p, ptrErr)
		}
		attrs, attrErr := windows.GetFileAttributes(ptr)
		if attrErr != nil {
			return fmt.Errorf("stat native path %q: %w", p, attrErr)
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("native plugin path %q must not traverse symlinks or junctions", p)
		}
		return nil
	}
	if err := check(cur); err != nil {
		return "", "", err
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if err := check(cur); err != nil {
			return "", "", err
		}
	}

	canonDir, err := filepath.EvalSymlinks(pluginDir)
	if err != nil {
		return "", "", fmt.Errorf("canonicalize plugin directory %q: %w", pluginDir, err)
	}
	return canonDir, rel, nil
}

func getFinalHandlePath(handle windows.Handle) (string, error) {
	const fileNameNormalized uint32 = 0x0
	buf := make([]uint16, 260)
	for {
		n, err := windows.GetFinalPathNameByHandle(handle, &buf[0], uint32(len(buf)), fileNameNormalized)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return stripWindowsExtendedPrefix(windows.UTF16ToString(buf[:n])), nil
		}
		if n > 32768 {
			return "", errors.New("resolved native plugin path exceeds limit")
		}
		buf = make([]uint16, n+1)
	}
}

func applyPrivateWindowsDACL(path string) error {
	tok := windows.GetCurrentProcessToken()
	tu, err := tok.GetTokenUser()
	if err != nil || tu == nil || tu.User.Sid == nil {
		return fmt.Errorf("resolve current user SID: %w", err)
	}
	sddl := fmt.Sprintf("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;%s)", tu.User.Sid.String())
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return fmt.Errorf("parse private staging DACL: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("extract private staging DACL: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	); err != nil {
		return fmt.Errorf("apply private staging DACL to %q: %w", path, err)
	}
	return nil
}

func verifyWindowsDirOwner(path string) error {
	tok := windows.GetCurrentProcessToken()
	tu, err := tok.GetTokenUser()
	if err != nil || tu == nil || tu.User.Sid == nil {
		return fmt.Errorf("resolve current user SID: %w", err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read staging directory owner for %q: %w", path, err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("extract staging directory owner for %q: %w", path, err)
	}
	if owner.Equals(tu.User.Sid) {
		return nil
	}
	if tok.IsElevated() {
		if adminSID, sidErr := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid); sidErr == nil && adminSID != nil && owner.Equals(adminSID) {
			return nil
		}
	}
	return fmt.Errorf("native staging root %q is not owned by current user", path)
}

func resolveNativeStageRoot(stageRoot, pluginDir string) (string, error) {
	trimmed := strings.TrimSpace(stageRoot)
	var abs string
	var err error
	customRoot := trimmed != ""
	if customRoot {
		abs, err = filepath.Abs(trimmed)
		if err != nil {
			return "", fmt.Errorf("resolve native staging root: %w", err)
		}
		if netguard.IsSubpath(pluginDir, abs) {
			return "", fmt.Errorf("native staging root %q must not be inside plugin directory %q", abs, pluginDir)
		}
		if err := os.MkdirAll(abs, 0o700); err != nil {
			return "", fmt.Errorf("create native staging root: %w", err)
		}
	} else {
		abs, err = filepath.Abs(os.TempDir())
		if err != nil {
			return "", fmt.Errorf("resolve temp staging root: %w", err)
		}
	}
	ptr, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return "", err
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil {
		return "", fmt.Errorf("stat native staging root %q: %w", abs, err)
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return "", fmt.Errorf("native staging root %q must be a real directory", abs)
	}
	if customRoot {
		if err := verifyWindowsDirOwner(abs); err != nil {
			return "", err
		}
		if err := applyPrivateWindowsDACL(abs); err != nil {
			return "", err
		}
	}
	return abs, nil
}

func createPrivateStageDir(root string) (string, error) {
	stageDir, err := os.MkdirTemp(root, "run-*")
	if err != nil {
		return "", err
	}
	if err := applyPrivateWindowsDACL(stageDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", err
	}
	return stageDir, nil
}

func finalizeStagedExec(_, stageBinPath string, _ []string) (string, func(), error) {
	// Hold a FILE_SHARE_READ handle on the staged executable across CreateProcessW
	// and verify its final canonical handle path matches the staged path.
	f, _, handle, err := openWindowsRegularNoFollow(stageBinPath, windows.FILE_SHARE_READ)
	if err != nil {
		return "", nil, fmt.Errorf("lock staged native plugin: %w", err)
	}
	finalPath, err := getFinalHandlePath(handle)
	if err != nil {
		_ = f.Close()
		return "", nil, fmt.Errorf("resolve staged native plugin final path: %w", err)
	}
	canonStageBin, err := filepath.EvalSymlinks(stageBinPath)
	if err != nil {
		_ = f.Close()
		return "", nil, fmt.Errorf("canonicalize staged native plugin: %w", err)
	}
	if !strings.EqualFold(filepath.Clean(finalPath), filepath.Clean(canonStageBin)) {
		_ = f.Close()
		return "", nil, fmt.Errorf("staged native plugin resolved path %q does not match expected %q", finalPath, canonStageBin)
	}
	return finalPath, sync.OnceFunc(func() { _ = f.Close() }), nil
}

func prepareVerifiedNativeExec(stageRoot string, info nativeDescriptorInfo, logs *logBuffer) (*verifiedNativeExec, nativeWalkResult, error) {
	if !filepath.IsAbs(info.binAbs) {
		return nil, nativeWalkResult{}, fmt.Errorf("native plugin binary path %q must be absolute", info.binAbs)
	}
	if filepath.Ext(info.binAbs) == "" {
		return nil, nativeWalkResult{}, fmt.Errorf("native plugin binary %q must have an explicit file extension on Windows", info.binAbs)
	}

	absPluginDir, err := filepath.Abs(info.dirAbs)
	if err != nil {
		return nil, nativeWalkResult{}, fmt.Errorf("resolve plugin directory: %w", err)
	}
	canonPluginDir, relBin, err := rejectReparseComponents(absPluginDir, info.binAbs)
	if err != nil {
		return nil, nativeWalkResult{}, err
	}

	root, err := resolveNativeStageRoot(stageRoot, canonPluginDir)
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
		pluginDir:          canonPluginDir,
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
