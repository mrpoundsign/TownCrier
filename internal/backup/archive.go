package backup

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/logging"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	// MaxConfigBytes caps decompressed backup JSON and manifest entries inside a .zip archive.
	MaxConfigBytes int64 = 16 << 20
	// MaxDBBytes caps decompressed SQLite event database entries inside a .zip archive.
	MaxDBBytes int64 = 512 << 20
)

// Archive holds the parsed contents of a TownCrier .zip (or legacy .json) backup file.
type Archive struct {
	Manifest      *Manifest
	Bundle        *config.BackupBundle
	DatabaseBytes []byte
	HasLogFile    bool
}

// WriteOptions specifies which items to package into a TownCrier .zip backup archive.
type WriteOptions struct {
	IncludeConfig   bool
	IncludeDatabase bool
	IncludeLogs     bool
	UserNotes       string
	LogFilePath     string // Optional override for testing; defaults to logging.LogPath()
}

// Manifest records metadata inside support-manifest.json at the root of the backup .zip.
type Manifest struct {
	AppVersion          string    `json:"app_version"`
	CreatedAt           time.Time `json:"created_at"`
	OS                  string    `json:"os"`
	Arch                string    `json:"arch"`
	NumCPU              int       `json:"num_cpu"`
	GoVersion           string    `json:"go_version"`
	ConfigSchemaVersion int       `json:"config_schema_version"`
	DBSchemaVersion     int       `json:"db_schema_version"`
	IncludedFiles       []string  `json:"included_files"`
	Warnings            []string  `json:"warnings,omitempty"`
}

func readBoundedZipEntry(zf *zip.File, maxBytes int64) ([]byte, error) {
	rc, err := zf.Open()
	if err != nil {
		return nil, fmt.Errorf("read zip entry %q: %w", zf.Name, err)
	}
	defer func() { _ = rc.Close() }()

	entryBytes, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read zip entry %q: %w", zf.Name, err)
	}
	if int64(len(entryBytes)) > maxBytes {
		return nil, fmt.Errorf("zip entry %q exceeds maximum allowed size (%d bytes)", zf.Name, maxBytes)
	}
	return entryBytes, nil
}

// ParseArchiveBytes parses either a .zip backup archive or a standalone .json backup file.
func ParseArchiveBytes(data []byte) (*Archive, error) {
	if len(data) == 0 {
		return nil, errors.New("backup file is empty")
	}

	// Check for ZIP magic header ("PK\x03\x04")
	if len(data) >= 4 && data[0] == 'P' && data[1] == 'K' && data[2] == 0x03 && data[3] == 0x04 {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, fmt.Errorf("invalid backup zip archive: %w", err)
		}

		arch := &Archive{}
		for _, zf := range zr.File {
			base := strings.ToLower(filepath.Base(zf.Name))
			switch base {
			case "config-backup.json", "config.json":
				entryBytes, readErr := readBoundedZipEntry(zf, MaxConfigBytes)
				if readErr != nil {
					return nil, readErr
				}
				bundle, parseErr := config.ParseBackup(entryBytes)
				if parseErr != nil {
					return nil, fmt.Errorf("parse %s in backup zip: %w", zf.Name, parseErr)
				}
				arch.Bundle = bundle
			case "events.db":
				entryBytes, readErr := readBoundedZipEntry(zf, MaxDBBytes)
				if readErr != nil {
					return nil, readErr
				}
				if len(entryBytes) > 0 {
					arch.DatabaseBytes = entryBytes
				}
			case "support-manifest.json", "manifest.json":
				entryBytes, readErr := readBoundedZipEntry(zf, MaxConfigBytes)
				if readErr != nil {
					return nil, readErr
				}
				var m Manifest
				if json.Unmarshal(entryBytes, &m) == nil {
					arch.Manifest = &m
				}
			case "towncrier.log":
				arch.HasLogFile = true
			default:
				if strings.HasPrefix(strings.ToLower(filepath.ToSlash(zf.Name)), "logs/") {
					arch.HasLogFile = true
				}
			}
		}

		if arch.Bundle == nil && len(arch.DatabaseBytes) == 0 {
			return nil, errors.New("backup zip does not contain a TownCrier configuration (config-backup.json) or event database (events.db)")
		}
		return arch, nil
	}

	// Fallback: parse as standalone JSON backup bundle or raw config.json
	bundle, err := config.ParseBackup(data)
	if err != nil {
		return nil, err
	}
	return &Archive{
		Bundle: bundle,
	}, nil
}

// WriteSupportZip packages the selected configuration, SQLite database, and optional logs
// into a compressed .zip stream on w and returns the list of archived filenames.
func WriteSupportZip(w io.Writer, cfg *config.Config, elog *eventlog.Manager, appVersion string, opts WriteOptions) ([]string, error) {
	if w == nil {
		return nil, errors.New("destination writer cannot be nil")
	}
	if !opts.IncludeConfig && !opts.IncludeLogs && !opts.IncludeDatabase && strings.TrimSpace(opts.UserNotes) == "" {
		return nil, errors.New("select at least one item (Configuration, Event Database, or Application Log) to include in the backup")
	}

	zw := zip.NewWriter(w)
	var included []string
	var warnings []string

	addBytesWithMethodToZip := func(name string, data []byte, method uint16) error {
		hdr := &zip.FileHeader{
			Name:     name,
			Method:   method,
			Modified: time.Now().UTC(),
		}
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = fw.Write(data)
		return err
	}
	addBytesToZip := func(name string, data []byte) error {
		return addBytesWithMethodToZip(name, data, zip.Deflate)
	}

	// 1. Optional Notes
	if notes := strings.TrimSpace(opts.UserNotes); notes != "" {
		if err := addBytesToZip("support-notes.txt", []byte(notes+"\n")); err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("write support-notes.txt: %w", err)
		}
		included = append(included, "support-notes.txt")
	}

	// 2. Sanitized Configuration Bundle (secrets & API keys scrubbed)
	if opts.IncludeConfig {
		if cfg == nil {
			cfg = config.DefaultConfig()
		}
		cfgBytes, err := config.ExportBackup(cfg, appVersion)
		if err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("export sanitized config: %w", err)
		}
		if err := addBytesToZip("config-backup.json", cfgBytes); err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("archive config-backup.json: %w", err)
		}
		included = append(included, "config-backup.json")
	}

	// 3. Application Log (towncrier.log + rotated archives — optional)
	if opts.IncludeLogs {
		logging.Sync()
		logging.Wait()
		logPath := strings.TrimSpace(opts.LogFilePath)
		if logPath == "" {
			logPath = logging.LogPath()
		}
		logBytes, err := os.ReadFile(logPath)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Application log file not found or unreadable (%s): %v", filepath.Base(logPath), err))
		} else {
			if err := addBytesToZip("towncrier.log", logBytes); err != nil {
				_ = zw.Close()
				return nil, fmt.Errorf("archive towncrier.log: %w", err)
			}
			included = append(included, "towncrier.log")
		}
		for _, backupPath := range logging.BackupLogFiles(logPath) {
			bBytes, bErr := os.ReadFile(backupPath)
			if bErr != nil {
				warnings = append(warnings, fmt.Sprintf("Archived log file unreadable (%s): %v", filepath.Base(backupPath), bErr))
				continue
			}
			method := zip.Deflate
			if strings.EqualFold(filepath.Ext(backupPath), ".zip") {
				method = zip.Store
			}
			entryName := "logs/" + filepath.Base(backupPath)
			if err := addBytesWithMethodToZip(entryName, bBytes, method); err != nil {
				_ = zw.Close()
				return nil, fmt.Errorf("archive %s: %w", entryName, err)
			}
			included = append(included, entryName)
		}
	}

	// 4. SQLite Event Log Database (WAL-checkpointed consistent snapshot)
	if opts.IncludeDatabase {
		if elog == nil {
			warnings = append(warnings, "Event log database is not active in this session.")
		} else {
			hdr := &zip.FileHeader{
				Name:     "events.db",
				Method:   zip.Deflate,
				Modified: time.Now().UTC(),
			}
			fw, err := zw.CreateHeader(hdr)
			if err != nil {
				_ = zw.Close()
				return nil, fmt.Errorf("create events.db zip entry: %w", err)
			}
			if snapErr := elog.WriteSnapshot(fw); snapErr != nil {
				warnings = append(warnings, fmt.Sprintf("Could not snapshot events.db: %v", snapErr))
			} else {
				included = append(included, "events.db")
			}
		}
	}

	// 5. Archive Manifest
	included = append(included, "support-manifest.json")
	manifest := Manifest{
		AppVersion:          appVersion,
		CreatedAt:           time.Now().UTC().Truncate(time.Second),
		OS:                  runtime.GOOS,
		Arch:                runtime.GOARCH,
		NumCPU:              runtime.NumCPU(),
		GoVersion:           runtime.Version(),
		ConfigSchemaVersion: config.CurrentVersion,
		DBSchemaVersion:     eventlog.CurrentSchemaVersion,
		IncludedFiles:       included,
		Warnings:            warnings,
	}
	manifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := addBytesToZip("support-manifest.json", manifestBytes); err != nil {
		_ = zw.Close()
		return nil, fmt.Errorf("write support-manifest.json: %w", err)
	}

	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("finalize backup zip: %w", err)
	}
	return included, nil
}

// DefaultZipFilename formats the canonical default backup .zip filename including timestamp and app version.
func DefaultZipFilename(now time.Time, appVersion string) string {
	ver := strings.TrimPrefix(strings.TrimSpace(appVersion), "v")
	if ver == "" {
		ver = "0.1.0-dev"
	}
	return fmt.Sprintf("towncrier-backup-%s-v%s.zip", now.Format("2006-01-02-150405"), ver)
}
