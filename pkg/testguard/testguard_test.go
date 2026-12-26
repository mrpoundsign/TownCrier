package testguard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestActiveAndSetEnabled(t *testing.T) {
	prev := setEnabled(false)
	defer setEnabled(prev)

	if Active() {
		t.Fatal("expected Active() to be false after setEnabled(false)")
	}
	Enable()
	if !Active() {
		t.Fatal("expected Active() to be true after Enable()")
	}
	if !setEnabled(false) {
		t.Fatal("expected setEnabled(false) to return previous value true")
	}
	if Active() {
		t.Fatal("expected Active() to be false after setEnabled(false)")
	}
}

func TestCheckTempPath(t *testing.T) {
	const errMsg = "outside temp dir"

	prev := setEnabled(false)
	defer setEnabled(prev)

	outsidePath := filepath.Join(string(os.PathSeparator), "var", "nonexistent-towncrier-guard-check")
	if err := CheckTempPath(outsidePath, errMsg); err != nil {
		t.Fatalf("expected nil when disabled, got %v", err)
	}

	Enable()

	insideDir := t.TempDir()
	insidePath := filepath.Join(insideDir, "file.json")
	if err := CheckTempPath(insidePath, errMsg); err != nil {
		t.Fatalf("expected nil for temp path %q, got %v", insidePath, err)
	}

	// Legitimate filename starting with ".." inside temp dir must be allowed.
	dotdotName := filepath.Join(insideDir, "..foo")
	if err := CheckTempPath(dotdotName, errMsg); err != nil {
		t.Fatalf("expected nil for temp filename starting with '..' %q, got %v", dotdotName, err)
	}

	err := CheckTempPath(outsidePath, errMsg)
	if err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for outside path %q, got %v", errMsg, outsidePath, err)
	}

	// Sibling prefix trick: os.TempDir() + "-evil" must still be rejected.
	siblingTrick := filepath.Clean(os.TempDir()) + "-evil"
	err = CheckTempPath(siblingTrick, errMsg)
	if err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for sibling prefix %q, got %v", errMsg, siblingTrick, err)
	}

	// Symlink inside temp dir escaping to outside directory must be rejected
	// both for the symlink itself and for non-existent children beneath it.
	linkPath := filepath.Join(insideDir, "escape-link")
	if err := os.Symlink(filepath.Dir(outsidePath), linkPath); err != nil {
		t.Skipf("symlinks unavailable in this environment: %v", err)
	}
	if err := CheckTempPath(linkPath, errMsg); err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for escaping symlink %q, got %v", errMsg, linkPath, err)
	}
	escapedChild := filepath.Join(linkPath, "nested", "new.json")
	if err := CheckTempPath(escapedChild, errMsg); err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for child under escaping symlink %q, got %v", errMsg, escapedChild, err)
	}

	// Dangling symlink inside temp dir pointing to a non-existent outside path must also be rejected.
	danglingLink := filepath.Join(insideDir, "dangling-escape")
	if err := os.Symlink(outsidePath, danglingLink); err != nil {
		t.Skipf("symlinks unavailable in this environment: %v", err)
	}
	if err := CheckTempPath(danglingLink, errMsg); err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for dangling symlink %q, got %v", errMsg, danglingLink, err)
	}
	danglingChild := filepath.Join(danglingLink, "nested", "new.json")
	if err := CheckTempPath(danglingChild, errMsg); err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for child under dangling symlink %q, got %v", errMsg, danglingChild, err)
	}
}

func TestCheckTempPathSymlinkParentTraversalAndRelative(t *testing.T) {
	const errMsg = "outside temp dir"

	prev := setEnabled(false)
	defer setEnabled(prev)
	Enable()

	insideDir := t.TempDir()
	// Use an existing directory outside os.TempDir() whose parent is also outside os.TempDir().
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	outsideChild := wd
	childLink := filepath.Join(insideDir, "link")
	if err := os.Symlink(outsideChild, childLink); err != nil {
		t.Skipf("symlinks unavailable in this environment: %v", err)
	}

	// Absolute link/../config.json must resolve link before applying ".." and reject.
	absTraversal := childLink + string(filepath.Separator) + ".." + string(filepath.Separator) + "config.json"
	if err := CheckTempPath(absTraversal, errMsg); err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for symlink traversal %q, got %v", errMsg, absTraversal, err)
	}

	// Relative paths evaluated from a working directory inside os.TempDir().
	t.Chdir(insideDir)
	relTraversal := "link" + string(filepath.Separator) + ".." + string(filepath.Separator) + "config.json"
	if err := CheckTempPath(relTraversal, errMsg); err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for relative symlink traversal %q, got %v", errMsg, relTraversal, err)
	}
	if err := CheckTempPath("link/../config.json", errMsg); err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for slash relative symlink traversal", errMsg)
	}

	// Valid relative destination inside temp dir must still be allowed.
	if err := CheckTempPath(filepath.Join("sub", "config.json"), errMsg); err != nil {
		t.Fatalf("expected nil for valid relative temp path, got %v", err)
	}

	// Parent traversal after a missing segment must fail closed.
	if err := CheckTempPath("nonexistent/../config.json", errMsg); err == nil || err.Error() != errMsg {
		t.Fatalf("expected error %q for traversal after missing segment", errMsg)
	}
}
