package testguard

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNoTestingImportInProductionFiles parses imports across every non-*_test.go
// file regardless of OS/build tags (covering *_windows.go, *_darwin.go, etc.).
func TestNoTestingImportInProductionFiles(t *testing.T) {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	var root string
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			root = dir
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate repository root (go.mod)")
		}
		dir = parent
	}

	fset := token.NewFileSet()
	skipDirs := map[string]bool{
		".git":         true,
		"build":        true,
		"dist":         true,
		"vendor":       true,
		"planning":     true,
		"node_modules": true,
	}

	var offenders []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			return parseErr
		}
		for _, imp := range f.Imports {
			if impPath, uErr := strconv.Unquote(imp.Path.Value); uErr == nil && impPath == "testing" {
				rel, _ := filepath.Rel(root, path)
				offenders = append(offenders, rel)
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo: %v", err)
	}
	if len(offenders) > 0 {
		t.Fatalf("production Go files must not import \"testing\": %v", offenders)
	}
}
