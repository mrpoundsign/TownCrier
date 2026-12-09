package backup

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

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
