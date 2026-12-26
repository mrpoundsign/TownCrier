package testguard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

var enabled atomic.Bool

// Enable activates test-mode safety tripwires for the current process.
// It should only be called from *_test.go init() or TestMain functions.
func Enable() {
	enabled.Store(true)
}

// Active reports whether test-mode safety tripwires are enabled.
func Active() bool {
	return enabled.Load()
}

func setEnabled(v bool) bool {
	return enabled.Swap(v)
}

// resolvePathForContainment resolves p segment-by-segment from left to right without
// calling filepath.Abs or filepath.Clean first, so "link/../file" evaluates "link"
// before applying ".." instead of lexically discarding the symlink component.
func resolvePathForContainment(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path rejected")
	}

	var base, rest string
	if filepath.IsAbs(p) {
		vol := filepath.VolumeName(p)
		base = vol + string(filepath.Separator)
		rest = p[len(vol):]
		if resolved, err := filepath.EvalSymlinks(base); err == nil {
			base = resolved
		}
	} else {
		if filepath.VolumeName(p) != "" {
			return "", errors.New("drive-relative path rejected")
		}
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		resolvedCwd, err := filepath.EvalSymlinks(cwd)
		if err != nil {
			return "", err
		}
		base = resolvedCwd
		rest = p
	}

	cur := base
	missing := false
	for _, seg := range strings.FieldsFunc(rest, func(r rune) bool {
		return r <= 0x7f && os.IsPathSeparator(uint8(r))
	}) {
		switch seg {
		case "", ".":
			continue
		case "..":
			if missing {
				return "", errors.New("parent traversal after missing path segment rejected")
			}
			cur = filepath.Dir(cur)
		default:
			next := filepath.Join(cur, seg)
			if missing {
				cur = next
				continue
			}
			resolved, err := filepath.EvalSymlinks(next)
			if err == nil {
				cur = resolved
				continue
			}
			if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			// Reject dangling symlinks (EvalSymlinks returns ErrNotExist when the
			// link itself exists but its target does not), since MkdirAll/WriteFile
			// would otherwise follow the link outside os.TempDir().
			if info, lerr := os.Lstat(next); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("dangling symlink rejected")
			} else if lerr != nil && !errors.Is(lerr, os.ErrNotExist) {
				return "", lerr
			}
			cur = next
			missing = true
		}
	}

	return filepath.Clean(cur), nil
}

// CheckTempPath returns an error with errMsg when testguard is active and path
// resolves outside os.TempDir(). When testguard is inactive, it returns nil.
func CheckTempPath(path, errMsg string) error {
	if !Active() {
		return nil
	}
	tempDir, err := resolvePathForContainment(os.TempDir())
	if err != nil {
		return errors.New(errMsg)
	}
	cleanPath, err := resolvePathForContainment(path)
	if err != nil {
		return errors.New(errMsg)
	}
	rel, err := filepath.Rel(tempDir, cleanPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return errors.New(errMsg)
	}
	return nil
}
