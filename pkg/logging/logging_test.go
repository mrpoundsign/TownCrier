package logging

import (
	"archive/zip"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func readZipEntries(t *testing.T, zipPath string) map[string]string {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open zip %s: %v", zipPath, err)
	}
	defer func() { _ = zr.Close() }()

	entries := make(map[string]string, len(zr.File))
	for _, zf := range zr.File {
		rc, openErr := zf.Open()
		if openErr != nil {
			t.Fatalf("open entry %s in %s: %v", zf.Name, zipPath, openErr)
		}
		b, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			t.Fatalf("read entry %s in %s: %v", zf.Name, zipPath, readErr)
		}
		entries[zf.Name] = string(b)
	}
	return entries
}

func TestRotatingFileMidStreamAndZipArchive(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "towncrier.log")

	now := time.Date(2026, 12, 4, 6, 30, 0, 0, time.UTC)
	rf, err := NewRotatingFile(Options{
		Path:         logPath,
		MaxSizeBytes: 50,
		MaxBackups:   5,
		MaxAge:       30 * 24 * time.Hour,
		Compress:     true,
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	line1 := "first-line-under-limit-12345\n" // 29 bytes
	if _, err := rf.Write([]byte(line1)); err != nil {
		t.Fatalf("write line1: %v", err)
	}
	line2 := "second-line-triggers-rotation!\n" // 31 bytes -> 29+31=60 > 50
	if _, err := rf.Write([]byte(line2)); err != nil {
		t.Fatalf("write line2: %v", err)
	}

	rf.Wait()

	activeData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read active log: %v", err)
	}
	if string(activeData) != line2 {
		t.Fatalf("expected active log to contain %q, got %q", line2, string(activeData))
	}

	backups, err := BackupFiles(logPath)
	if err != nil {
		t.Fatalf("BackupFiles: %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("expected 1 backup archive, got %d (%v)", len(backups), backups)
	}
	expectedZipName := "towncrier-2026-12-04T06-30-00.000.zip"
	if filepath.Base(backups[0]) != expectedZipName {
		t.Fatalf("expected backup %q, got %q", expectedZipName, filepath.Base(backups[0]))
	}

	entries := readZipEntries(t, backups[0])
	expectedEntryName := "towncrier-2026-12-04T06-30-00.000.log"
	if got, ok := entries[expectedEntryName]; !ok {
		t.Fatalf("expected zip entry %q, got keys %v", expectedEntryName, entries)
	} else if got != line1 {
		t.Fatalf("expected archived content %q, got %q", line1, got)
	}
}

func TestRotatingFileImmediateStartupRollover(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "towncrier.log")
	seed := strings.Repeat("old-log-entry\n", 10)
	if err := os.WriteFile(logPath, []byte(seed), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	now := time.Date(2026, 12, 4, 7, 0, 0, 0, time.UTC)
	rf, err := NewRotatingFile(Options{
		Path:         logPath,
		MaxSizeBytes: 50,
		MaxBackups:   5,
		Compress:     true,
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	if _, err := rf.Write([]byte("fresh\n")); err != nil {
		t.Fatalf("write fresh: %v", err)
	}
	rf.Wait()

	activeData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read active log: %v", err)
	}
	if string(activeData) != "fresh\n" {
		t.Fatalf("expected active log to contain only fresh line, got %q", string(activeData))
	}

	backups, err := BackupFiles(logPath)
	if err != nil {
		t.Fatalf("BackupFiles: %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("expected 1 startup backup archive, got %d", len(backups))
	}
	entries := readZipEntries(t, backups[0])
	if entries["towncrier-2026-12-04T07-00-00.000.log"] != seed {
		t.Fatalf("unexpected startup archive contents")
	}
}

func TestRotatingFileRetentionMaxBackupsAndCollisions(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "towncrier.log")

	// Fixed timestamp forces collision suffixes (-1, -2, ...)
	fixedNow := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	rf, err := NewRotatingFile(Options{
		Path:         logPath,
		MaxSizeBytes: 20,
		MaxBackups:   3,
		MaxAge:       30 * 24 * time.Hour,
		Compress:     true,
		Now:          func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	for i := range 6 {
		msg := fmt.Sprintf("rotation-payload-%02d\n", i) // 20 bytes
		if _, err := rf.Write([]byte(msg)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		// Wait between writes so background compression + pruning order is deterministic with fixed timestamp.
		rf.Wait()
	}

	backups, err := BackupFiles(logPath)
	if err != nil {
		t.Fatalf("BackupFiles: %v", err)
	}
	if len(backups) != 3 {
		t.Fatalf("expected 3 retained backups, got %d (%v)", len(backups), backups)
	}

	// Newest 3 with fixed timestamp should have seq 4, 3, 2.
	want := []string{
		"towncrier-2026-12-04T08-00-00.000-4.zip",
		"towncrier-2026-12-04T08-00-00.000-3.zip",
		"towncrier-2026-12-04T08-00-00.000-2.zip",
	}
	for i, w := range want {
		if filepath.Base(backups[i]) != w {
			t.Errorf("backup[%d]: expected %q, got %q", i, w, filepath.Base(backups[i]))
		}
	}
}

func TestRotatingFileMaxAgePruning(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "towncrier.log")

	var clockMu sync.Mutex
	current := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		current = current.Add(d)
		clockMu.Unlock()
	}

	rf, err := NewRotatingFile(Options{
		Path:         logPath,
		MaxSizeBytes: 20,
		MaxBackups:   10,
		MaxAge:       7 * 24 * time.Hour,
		Compress:     true,
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return current
		},
	})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()
	rf.Wait()

	// Write first entry at t=0, rotate 10 days later.
	if _, err := rf.Write([]byte("01234567890123456789")); err != nil {
		t.Fatalf("write 1: %v", err)
	}
	advanceClock(10 * 24 * time.Hour)
	if _, err := rf.Write([]byte("11111111111111111111")); err != nil {
		t.Fatalf("write 2: %v", err)
	}
	rf.Wait()

	// Backup created at write 2 was timestamped +10d; advance another 10 days and rotate again
	// so its age is 10d > 7d and it gets pruned, leaving only the backup created at +20d.
	advanceClock(10 * 24 * time.Hour)
	if _, err := rf.Write([]byte("22222222222222222222")); err != nil {
		t.Fatalf("write 3: %v", err)
	}
	rf.Wait()
	backups, err := BackupFiles(logPath)
	if err != nil {
		t.Fatalf("BackupFiles: %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("expected 1 non-expired backup, got %d (%v)", len(backups), backups)
	}
	if filepath.Base(backups[0]) != "towncrier-2026-12-24T12-00-00.000.zip" {
		t.Fatalf("unexpected remaining backup: %q", filepath.Base(backups[0]))
	}
}

func TestRotatingFileCrashRecoveryStartup(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "towncrier.log")

	staleTmp := filepath.Join(tmpDir, "towncrier-2026-12-01T01-02-03.000.zip.tmp")
	if err := os.WriteFile(staleTmp, []byte("corrupt partial zip"), 0o600); err != nil {
		t.Fatalf("write stale tmp: %v", err)
	}
	orphanLog := filepath.Join(tmpDir, "towncrier-2026-12-02T01-02-03.000.log")
	if err := os.WriteFile(orphanLog, []byte("orphaned rotated log\n"), 0o600); err != nil {
		t.Fatalf("write orphan log: %v", err)
	}

	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	rf, err := NewRotatingFile(Options{
		Path:         logPath,
		MaxSizeBytes: 1024,
		MaxBackups:   5,
		MaxAge:       30 * 24 * time.Hour,
		Compress:     true,
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	rf.Wait()

	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("expected stale tmp file %s to be deleted", staleTmp)
	}
	if _, err := os.Stat(orphanLog); !os.IsNotExist(err) {
		t.Fatalf("expected orphan log %s to be compressed and removed", orphanLog)
	}

	expectedZip := filepath.Join(tmpDir, "towncrier-2026-12-02T01-02-03.000.zip")
	entries := readZipEntries(t, expectedZip)
	if entries["towncrier-2026-12-02T01-02-03.000.log"] != "orphaned rotated log\n" {
		t.Fatalf("unexpected archived orphan content: %v", entries)
	}
}

func TestRotatingFileConcurrentWriteSyncReadTail(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "towncrier.log")

	var tick atomic.Int64
	baseTime := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	rf, err := NewRotatingFile(Options{
		Path:         logPath,
		MaxSizeBytes: 128,
		MaxBackups:   4,
		MaxAge:       30 * 24 * time.Hour,
		Compress:     true,
		Now: func() time.Time {
			n := tick.Add(1)
			return baseTime.Add(time.Duration(n) * time.Millisecond)
		},
	})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 30 {
				_, _ = fmt.Fprintf(rf, "worker-%d-msg-%03d-payload\n", id, i)
				if i%10 == 0 {
					_ = rf.Sync()
				}
			}
		}(g)
	}

	wg.Go(func() {
		for range 40 {
			_, _, _ = rf.ReadTail(256)
			time.Sleep(time.Millisecond)
		}
	})

	wg.Wait()
	if err := rf.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	backups, err := BackupFiles(logPath)
	if err != nil {
		t.Fatalf("BackupFiles: %v", err)
	}
	if len(backups) == 0 || len(backups) > 4 {
		t.Fatalf("expected 1..4 retained backups, got %d", len(backups))
	}
}

func TestAppLoggerMirrorCWDControl(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)

	logDir := t.TempDir()
	primaryPath := filepath.Join(logDir, "towncrier.log")

	appLog := NewAppLogger("com.github.mrpoundsign.towncrier.test", "towncrier.log")
	gotPath, err := appLog.Init(primaryPath)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if gotPath != primaryPath {
		t.Fatalf("expected %q, got %q", primaryPath, gotPath)
	}
	log.Println("default-no-cwd-mirror")
	appLog.Close()

	cwdLogPath := filepath.Join(cwd, "towncrier.log")
	if _, statErr := os.Stat(cwdLogPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected no CWD log file by default, stat err=%v", statErr)
	}

	// Now verify mirrorCWD=true creates and writes to CWD log.
	if _, err := appLog.InitWithMirror(primaryPath, true); err != nil {
		t.Fatalf("InitWithMirror: %v", err)
	}
	log.Println("cwd-mirror-enabled")
	appLog.Close()

	cwdBytes, err := os.ReadFile(cwdLogPath)
	if err != nil {
		t.Fatalf("read CWD mirror log: %v", err)
	}
	if !strings.Contains(string(cwdBytes), "cwd-mirror-enabled") {
		t.Fatalf("expected CWD mirror log to contain message, got %q", string(cwdBytes))
	}
}

func TestParseLogCWDFlag(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "absent", args: []string{"towncrier"}, want: false},
		{name: "single dash", args: []string{"towncrier", "-log-cwd"}, want: true},
		{name: "double dash", args: []string{"towncrier", "--log-cwd"}, want: true},
		{name: "single dash true", args: []string{"towncrier", "-log-cwd=true"}, want: true},
		{name: "single dash false", args: []string{"towncrier", "-log-cwd", "-log-cwd=false"}, want: false},
		{name: "double dash 1", args: []string{"towncrier", "--log-cwd=1"}, want: true},
		{name: "double dash 0", args: []string{"towncrier", "--log-cwd=0"}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseLogCWDFlag(tc.args); got != tc.want {
				t.Errorf("ParseLogCWDFlag(%v) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
}
