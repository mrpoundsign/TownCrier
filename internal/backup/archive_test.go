package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestWriteSupportZipAndParseArchiveBytesRoundTrip(t *testing.T) {
	t.Parallel()
	logPath := filepath.Join(t.TempDir(), "towncrier.log")
	require.NoError(t, os.WriteFile(logPath, []byte("sample log line\n"), 0o600))

	cfg := config.DefaultConfig()
	var buf bytes.Buffer
	included, err := WriteSupportZip(&buf, cfg, nil, "v0.5.0-test", WriteOptions{
		IncludeConfig: true,
		IncludeLogs:   true,
		UserNotes:     "audit test notes",
		LogFilePath:   logPath,
	})
	require.NoError(t, err)
	require.Contains(t, included, "config-backup.json")
	require.Contains(t, included, "towncrier.log")
	require.Contains(t, included, "support-manifest.json")

	arch, err := ParseArchiveBytes(buf.Bytes())
	require.NoError(t, err)
	require.NotNil(t, arch.Bundle)
	require.NotNil(t, arch.Manifest)
	require.Equal(t, "v0.5.0-test", arch.Manifest.AppVersion)
	require.True(t, arch.HasLogFile)

	name := DefaultZipFilename(time.Date(2026, 12, 9, 10, 20, 30, 0, time.UTC), "v0.5.0-test")
	require.Equal(t, "towncrier-backup-2026-12-09-102030-v0.5.0-test.zip", name)
}

func TestParseArchiveBytesRejectsOversizedZipEntry(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("config-backup.json")
	require.NoError(t, err)
	oversized := make([]byte, MaxConfigBytes+1024)
	_, err = w.Write(oversized)
	require.NoError(t, err)
	require.NoError(t, zw.Close())

	_, err = ParseArchiveBytes(buf.Bytes())
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds maximum allowed size")
}

func TestParseArchiveBytesRejectsDuplicatesEntriesAndAggregateSize(t *testing.T) {
	t.Parallel()

	t.Run("duplicate_config", func(t *testing.T) {
		t.Parallel()
		cfgBytes, err := config.ExportBackup(config.DefaultConfig(), "v0.5.0-test")
		require.NoError(t, err)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, name := range []string{"config-backup.json", "sub/config.json"} {
			w, err := zw.Create(name)
			require.NoError(t, err)
			_, err = w.Write(cfgBytes)
			require.NoError(t, err)
		}
		require.NoError(t, zw.Close())

		_, err = ParseArchiveBytes(buf.Bytes())
		require.Error(t, err)
		require.Contains(t, err.Error(), "duplicate configuration entry")
	})

	t.Run("duplicate_database", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, name := range []string{"events.db", "nested/events.db"} {
			w, err := zw.Create(name)
			require.NoError(t, err)
			_, err = w.Write([]byte("db"))
			require.NoError(t, err)
		}
		require.NoError(t, zw.Close())

		_, err := ParseArchiveBytes(buf.Bytes())
		require.Error(t, err)
		require.Contains(t, err.Error(), "duplicate database entry")
	})

	t.Run("duplicate_manifest", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, name := range []string{"support-manifest.json", "manifest.json"} {
			w, err := zw.Create(name)
			require.NoError(t, err)
			_, err = w.Write([]byte(`{}`))
			require.NoError(t, err)
		}
		require.NoError(t, zw.Close())

		_, err := ParseArchiveBytes(buf.Bytes())
		require.Error(t, err)
		require.Contains(t, err.Error(), "duplicate manifest entry")
	})

	t.Run("too_many_entries", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for i := range MaxArchiveEntries + 1 {
			w, err := zw.Create(fmt.Sprintf("logs/part-%d.log", i))
			require.NoError(t, err)
			_, err = w.Write([]byte("x"))
			require.NoError(t, err)
		}
		require.NoError(t, zw.Close())

		_, err := ParseArchiveBytes(buf.Bytes())
		require.Error(t, err)
		require.Contains(t, err.Error(), "exceeding maximum")
	})

	t.Run("aggregate_size_exceeded", func(t *testing.T) {
		t.Parallel()
		cfgBytes, err := config.ExportBackup(config.DefaultConfig(), "v0.5.0-test")
		require.NoError(t, err)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		wc, err := zw.Create("config-backup.json")
		require.NoError(t, err)
		_, err = wc.Write(cfgBytes)
		require.NoError(t, err)
		wd, err := zw.Create("events.db")
		require.NoError(t, err)
		_, err = wd.Write(bytes.Repeat([]byte{'D'}, 64))
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		// Both entries fit individual caps, while their sum exceeds maxTotalBytes.
		_, err = parseArchiveBytes(buf.Bytes(), int64(len(cfgBytes))+10, 128, int64(len(cfgBytes))+32, MaxArchiveEntries)
		require.Error(t, err)
		require.Contains(t, err.Error(), "maximum total extracted size")
	})
}

func TestWriteSupportZipFailsOnIncompleteDatabaseSnapshot(t *testing.T) {
	t.Parallel()
	t.Run("in_memory_backend", func(t *testing.T) {
		t.Parallel()
		memBackend, err := eventlog.NewSQLiteBackend(":memory:")
		require.NoError(t, err)
		mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, memBackend)
		defer func() { _ = mgr.Close() }()

		var buf bytes.Buffer
		_, err = WriteSupportZip(&buf, config.DefaultConfig(), mgr, "v0.5.0-test", WriteOptions{
			IncludeConfig:   true,
			IncludeDatabase: true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "snapshot events.db")
	})

	t.Run("mid_stream_write_failure", func(t *testing.T) {
		t.Parallel()
		dbPath := filepath.Join(t.TempDir(), "events.db")
		backend, err := eventlog.NewSQLiteBackend(dbPath)
		require.NoError(t, err)
		mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
		defer func() { _ = mgr.Close() }()

		require.NoError(t, mgr.Append(context.Background(), &eventlog.Entry{
			ID:       "snap-1",
			Platform: "twitch",
			Channel:  "ch",
			Kind:     "message",
			UserID:   "u1",
			UserName: "alice",
			RawText:  "snapshot payload",
			Outcome:  eventlog.OutcomeSpoken,
		}))

		// Allow config header to be written, then fail mid-stream while streaming events.db.
		w := &failAfterNWriter{limit: 512}
		_, err = WriteSupportZip(w, config.DefaultConfig(), mgr, "v0.5.0-test", WriteOptions{
			IncludeConfig:   true,
			IncludeDatabase: true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "snapshot events.db")
		require.Greater(t, w.written, 0)
	})
}

type failAfterNWriter struct {
	limit   int
	written int
}

func (w *failAfterNWriter) Write(p []byte) (int, error) {
	if w.written >= w.limit {
		return 0, errors.New("simulated mid-stream write error")
	}
	remain := w.limit - w.written
	if len(p) > remain {
		w.written += remain
		return remain, errors.New("simulated mid-stream write error")
	}
	w.written += len(p)
	return len(p), nil
}
