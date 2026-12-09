package logging

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxSizeBytes is the default maximum size of an active log file before rotation (10 MB).
	DefaultMaxSizeBytes int64 = 10 * 1024 * 1024
	// DefaultMaxBackups is the default number of rotated log archives to retain.
	DefaultMaxBackups = 5
	// DefaultMaxAge is the default maximum age of rotated log archives before pruning (30 days).
	DefaultMaxAge = 30 * 24 * time.Hour
	// DefaultTailMaxBytes is the maximum number of trailing bytes read by ReadTail when maxBytes <= 0.
	DefaultTailMaxBytes int64 = 64 * 1024

	backupTimeFormat = "2006-01-02T15-04-05.000"
)

// Options configures a rotating log file and optional app logger behavior.
type Options struct {
	Path         string
	MaxSizeBytes int64
	MaxBackups   int
	MaxAge       time.Duration
	Compress     bool
	MirrorPath   string
	AlsoStderr   bool
	Now          func() time.Time
}

// DefaultOptions returns standard production defaults for the given log file path.
func DefaultOptions(path string) Options {
	return Options{
		Path:         path,
		MaxSizeBytes: DefaultMaxSizeBytes,
		MaxBackups:   DefaultMaxBackups,
		MaxAge:       DefaultMaxAge,
		Compress:     true,
		AlsoStderr:   true,
		Now:          time.Now,
	}
}

// RotatingFile writes log bytes to Path, rotating to timestamped .zip archives when MaxSizeBytes is exceeded.
type RotatingFile struct {
	mu         sync.Mutex
	archiveMu  sync.Mutex
	wg         sync.WaitGroup
	path       string
	dir        string
	stem       string
	ext        string
	maxSize    int64
	maxBackups int
	maxAge     time.Duration
	compress   bool
	now        func() time.Time
	file       *os.File
	size       int64
	closed     bool
}

type backupEntry struct {
	path       string
	name       string
	ts         time.Time
	seq        int
	compressed bool
}

// NewRotatingFile opens (or creates) the active log file, cleans stale temp archives,
// rotates immediately if the existing file already meets MaxSizeBytes, and compresses
// any orphaned uncompressed rotated logs in the background.
func NewRotatingFile(opts Options) (*RotatingFile, error) {
	cleanPath := strings.TrimSpace(opts.Path)
	if cleanPath == "" {
		return nil, errors.New("log path cannot be empty")
	}

	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}

	base := filepath.Base(cleanPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	r := &RotatingFile{
		path:       cleanPath,
		dir:        dir,
		stem:       stem,
		ext:        ext,
		maxSize:    opts.MaxSizeBytes,
		maxBackups: opts.MaxBackups,
		maxAge:     opts.MaxAge,
		compress:   opts.Compress,
		now:        nowFn,
	}

	r.cleanStaleTempFiles()

	if info, statErr := os.Stat(r.path); statErr == nil {
		if r.maxSize > 0 && info.Size() >= r.maxSize {
			rotatedPath := r.nextRotatedPath(r.now().UTC())
			if renErr := os.Rename(r.path, rotatedPath); renErr != nil {
				// If rename fails (e.g. external handle on Windows), continue appending to r.path.
				_ = renErr
			}
		}
	}

	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open log file: %w", err)
	}
	r.file = f
	if fi, err := f.Stat(); err == nil {
		r.size = fi.Size()
	}

	r.mu.Lock()
	r.enqueueMaintenanceLocked()
	r.mu.Unlock()

	return r, nil
}

// Path returns the active log file path.
func (r *RotatingFile) Path() string {
	return r.path
}

// Write appends p to the active log file, rotating beforehand if the write would exceed MaxSizeBytes.
func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed || r.file == nil {
		return 0, os.ErrClosed
	}

	if r.maxSize > 0 && r.size > 0 && r.size+int64(len(p)) > r.maxSize {
		if rotErr := r.rotateLocked(); rotErr != nil {
			if r.file == nil {
				f, openErr := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
				if openErr != nil {
					return 0, fmt.Errorf("rotate (%w) and reopen log file: %w", rotErr, openErr)
				}
				r.file = f
				if fi, statErr := f.Stat(); statErr == nil {
					r.size = fi.Size()
				}
			}
		}
	}

	n, err := r.file.Write(p)
	r.size += int64(n)
	return n, err
}

// Sync flushes buffered writes on the active log file to disk.
func (r *RotatingFile) Sync() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return nil
	}
	return r.file.Sync()
}

// Wait blocks until all in-flight background compression and pruning tasks complete.
func (r *RotatingFile) Wait() {
	r.wg.Wait()
}

// Close flushes and closes the active log file, then waits for background compression and pruning.
func (r *RotatingFile) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.wg.Wait()
		return nil
	}
	r.closed = true
	var closeErr error
	if r.file != nil {
		_ = r.file.Sync()
		closeErr = r.file.Close()
		r.file = nil
	}
	r.mu.Unlock()

	r.wg.Wait()
	return closeErr
}

// ReadTail flushes and reads up to the final maxBytes of the active log file while holding the
// writer lock so Windows file-rename operations during rotation cannot conflict with reading.
func (r *RotatingFile) ReadTail(maxBytes int64) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.file != nil {
		_ = r.file.Sync()
	}
	return ReadTailFile(r.path, maxBytes)
}

func (r *RotatingFile) rotateLocked() error {
	if r.file != nil {
		_ = r.file.Sync()
		_ = r.file.Close()
		r.file = nil
	}

	rotatedPath := r.nextRotatedPath(r.now().UTC())
	if err := os.Rename(r.path, rotatedPath); err != nil {
		return err
	}

	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	r.file = f
	r.size = 0
	r.enqueueMaintenanceLocked()
	return nil
}

func (r *RotatingFile) enqueueMaintenanceLocked() {
	if r.closed {
		return
	}
	r.wg.Go(func() {
		r.runMaintenance()
	})
}

func (r *RotatingFile) runMaintenance() {
	r.archiveMu.Lock()
	defer r.archiveMu.Unlock()

	entries, err := listBackupEntries(r.dir, r.stem, r.ext)
	if err != nil {
		return
	}

	if r.compress {
		for _, entry := range entries {
			if entry.compressed {
				continue
			}
			zipName := strings.TrimSuffix(entry.name, r.ext) + ".zip"
			if r.ext == "" {
				zipName = entry.name + ".zip"
			}
			zipPath := filepath.Join(r.dir, zipName)
			if _, statErr := os.Stat(zipPath); statErr == nil {
				_ = os.Remove(entry.path)
				continue
			}
			if compErr := compressFileToZip(entry.path, zipPath); compErr == nil {
				_ = os.Remove(entry.path)
			}
		}
		entries, err = listBackupEntries(r.dir, r.stem, r.ext)
		if err != nil {
			return
		}
	}

	r.pruneEntries(entries)
}

func (r *RotatingFile) pruneEntries(entries []backupEntry) {
	if len(entries) == 0 {
		return
	}

	now := r.now().UTC()
	var kept int
	for _, entry := range entries {
		tooOld := r.maxAge > 0 && now.Sub(entry.ts) > r.maxAge
		tooMany := r.maxBackups > 0 && kept >= r.maxBackups
		if tooOld || tooMany {
			_ = os.Remove(entry.path)
			continue
		}
		kept++
	}
}

func (r *RotatingFile) cleanStaleTempFiles() {
	dirEntries, err := os.ReadDir(r.dir)
	if err != nil {
		return
	}
	prefix := r.stem + "-"
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".zip.tmp") {
			continue
		}
		trimmed := strings.TrimSuffix(name, ".tmp")
		if _, ok := parseBackupFilename(trimmed, r.stem, r.ext); ok {
			_ = os.Remove(filepath.Join(r.dir, name))
		}
	}
}

func (r *RotatingFile) nextRotatedPath(ts time.Time) string {
	tsStr := ts.UTC().Format(backupTimeFormat)
	maxSeq := -1
	if entries, err := listBackupEntries(r.dir, r.stem, r.ext); err == nil {
		targetTS, parseErr := time.ParseInLocation(backupTimeFormat, tsStr, time.UTC)
		if parseErr == nil {
			for _, e := range entries {
				if e.ts.Equal(targetTS) && e.seq > maxSeq {
					maxSeq = e.seq
				}
			}
		}
	}

	if maxSeq < 0 {
		base := r.stem + "-" + tsStr
		if !r.backupExists(base) {
			return filepath.Join(r.dir, base+r.ext)
		}
		maxSeq = 0
	}

	for seq := maxSeq + 1; ; seq++ {
		cand := fmt.Sprintf("%s-%s-%d", r.stem, tsStr, seq)
		if !r.backupExists(cand) {
			return filepath.Join(r.dir, cand+r.ext)
		}
	}
}

func (r *RotatingFile) backupExists(baseName string) bool {
	if _, err := os.Stat(filepath.Join(r.dir, baseName+r.ext)); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(r.dir, baseName+".zip")); err == nil {
		return true
	}
	return false
}

func compressFileToZip(srcPath, dstZipPath string) error {
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	srcInfo, err := srcFile.Stat()
	if err != nil {
		_ = srcFile.Close()
		return err
	}

	tmpPath := dstZipPath + ".tmp"
	tmpFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		_ = srcFile.Close()
		return err
	}

	zw := zip.NewWriter(tmpFile)
	hdr := &zip.FileHeader{
		Name:     filepath.Base(srcPath),
		Method:   zip.Deflate,
		Modified: srcInfo.ModTime().UTC(),
	}
	fw, err := zw.CreateHeader(hdr)
	if err != nil {
		_ = zw.Close()
		_ = tmpFile.Close()
		_ = srcFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	if _, err := io.Copy(fw, srcFile); err != nil {
		_ = zw.Close()
		_ = tmpFile.Close()
		_ = srcFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	if err := srcFile.Close(); err != nil {
		_ = zw.Close()
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := zw.Close(); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if err := os.Rename(tmpPath, dstZipPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func parseBackupFilename(name, stem, ext string) (backupEntry, bool) {
	prefix := stem + "-"
	if !strings.HasPrefix(name, prefix) {
		return backupEntry{}, false
	}
	rest := strings.TrimPrefix(name, prefix)

	var compressed bool
	switch {
	case strings.HasSuffix(rest, ".zip"):
		compressed = true
		rest = strings.TrimSuffix(rest, ".zip")
	case ext != "" && strings.HasSuffix(rest, ext):
		rest = strings.TrimSuffix(rest, ext)
	case ext == "" && !strings.Contains(rest, ".zip.tmp"):
		// Active file had no extension; rest is just timestamp or timestamp-seq.
	default:
		return backupEntry{}, false
	}

	tsLen := len(backupTimeFormat)
	if len(rest) < tsLen {
		return backupEntry{}, false
	}

	tsPart := rest[:tsLen]
	ts, err := time.ParseInLocation(backupTimeFormat, tsPart, time.UTC)
	if err != nil {
		return backupEntry{}, false
	}

	seq := 0
	if len(rest) > tsLen {
		if rest[tsLen] != '-' {
			return backupEntry{}, false
		}
		seqPart := rest[tsLen+1:]
		if seqPart == "" {
			return backupEntry{}, false
		}
		parsedSeq, convErr := strconv.Atoi(seqPart)
		if convErr != nil || parsedSeq < 1 {
			return backupEntry{}, false
		}
		seq = parsedSeq
	}

	return backupEntry{
		name:       name,
		ts:         ts,
		seq:        seq,
		compressed: compressed,
	}, true
}

func listBackupEntries(dir, stem, ext string) ([]backupEntry, error) {
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var entries []backupEntry
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		parsed, ok := parseBackupFilename(de.Name(), stem, ext)
		if !ok {
			continue
		}
		parsed.path = filepath.Join(dir, de.Name())
		entries = append(entries, parsed)
	}

	// Newest first; break identical timestamp ties by highest sequence number first,
	// and prefer compressed .zip over uncompressed .log if both briefly coexist.
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].ts.Equal(entries[j].ts) {
			return entries[i].ts.After(entries[j].ts)
		}
		if entries[i].seq != entries[j].seq {
			return entries[i].seq > entries[j].seq
		}
		if entries[i].compressed != entries[j].compressed {
			return entries[i].compressed
		}
		return entries[i].name > entries[j].name
	})

	return entries, nil
}

// BackupFiles returns rotated backup file paths (both .zip archives and any pending uncompressed
// rotated logs) associated with activeLogPath, ordered newest-first.
func BackupFiles(activeLogPath string) ([]string, error) {
	clean := strings.TrimSpace(activeLogPath)
	if clean == "" {
		return nil, nil
	}
	dir := filepath.Dir(clean)
	base := filepath.Base(clean)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	entries, err := listBackupEntries(dir, stem, ext)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.path)
	}
	return out, nil
}

// ReadTailFile reads up to the final maxBytes of path. When the file exceeds maxBytes,
// it discards any partial leading line and returns truncated = true.
func ReadTailFile(path string, maxBytes int64) (content string, truncated bool, err error) {
	if maxBytes <= 0 {
		maxBytes = DefaultTailMaxBytes
	}

	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return "", false, err
	}

	if fi.Size() > maxBytes {
		if _, seekErr := f.Seek(fi.Size()-maxBytes, io.SeekStart); seekErr != nil {
			return "", false, seekErr
		}
		truncated = true
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return "", false, err
	}

	if truncated {
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 && idx+1 < len(data) {
			data = data[idx+1:]
		}
	}

	content = strings.ReplaceAll(string(data), "\r\n", "\n")
	return content, truncated, nil
}

// ParseLogCWDFlag inspects CLI arguments before flag.Parse() to determine whether
// -log-cwd or --log-cwd was enabled.
func ParseLogCWDFlag(args []string) bool {
	enabled := false
	for _, arg := range args {
		switch {
		case arg == "-log-cwd" || arg == "--log-cwd":
			enabled = true
		case strings.HasPrefix(arg, "-log-cwd="):
			if val, err := strconv.ParseBool(strings.TrimPrefix(arg, "-log-cwd=")); err == nil {
				enabled = val
			}
		case strings.HasPrefix(arg, "--log-cwd="):
			if val, err := strconv.ParseBool(strings.TrimPrefix(arg, "--log-cwd=")); err == nil {
				enabled = val
			}
		}
	}
	return enabled
}
