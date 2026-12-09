package logging

import (
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
)

// AppLogger manages an application's primary rotating log file, optional CWD mirror,
// stderr output, tail reading, and panic recovery.
type AppLogger struct {
	appDirName string
	fileName   string

	mu      sync.Mutex
	primary *RotatingFile
	mirror  *RotatingFile
	logPath string
}

// NewAppLogger creates an AppLogger targeting <UserConfigDir>/<appDirName>/logs/<fileName>.
func NewAppLogger(appDirName, fileName string) *AppLogger {
	return &AppLogger{
		appDirName: appDirName,
		fileName:   fileName,
	}
}

type multiLogWriter struct {
	alsoStderr bool
	mirror     *RotatingFile
	primary    *RotatingFile
}

func (w *multiLogWriter) Write(p []byte) (int, error) {
	if w.alsoStderr {
		_, _ = os.Stderr.Write(p)
	}
	if w.mirror != nil {
		_, _ = w.mirror.Write(p)
	}
	return w.primary.Write(p)
}

// DefaultLogPath returns the default persistent log path inside the user config directory.
func (a *AppLogger) DefaultLogPath() string {
	configDir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(configDir) == "" {
		return a.fileName
	}
	return filepath.Join(configDir, a.appDirName, "logs", a.fileName)
}

// Init initializes application logging to customPath (or DefaultLogPath() if empty) and stderr
// without creating a CWD mirror file.
func (a *AppLogger) Init(customPath string) (string, error) {
	return a.InitWithMirror(customPath, false)
}

// InitWithMirror initializes application logging with hardcoded rotation defaults and,
// when mirrorCWD is true, also writes a rotating mirror log in the current working directory.
func (a *AppLogger) InitWithMirror(customPath string, mirrorCWD bool) (string, error) {
	target := strings.TrimSpace(customPath)
	if target == "" {
		target = a.DefaultLogPath()
	}

	opts := DefaultOptions(target)
	if mirrorCWD {
		localPath, err := filepath.Abs(a.fileName)
		if err != nil {
			localPath = a.fileName
		}
		absTarget, err := filepath.Abs(target)
		if err != nil {
			absTarget = target
		}
		if !pathsEqual(localPath, absTarget) {
			opts.MirrorPath = localPath
		}
	}

	return a.InitWithOptions(opts)
}

// InitWithOptions initializes application logging using the supplied rotation and mirror options.
func (a *AppLogger) InitWithOptions(opts Options) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.primary != nil {
		return a.logPath, nil
	}

	if strings.TrimSpace(opts.Path) == "" {
		opts.Path = a.DefaultLogPath()
	}

	primary, err := NewRotatingFile(opts)
	if err != nil {
		return "", err
	}

	var mirror *RotatingFile
	if mirrorPath := strings.TrimSpace(opts.MirrorPath); mirrorPath != "" && !pathsEqual(mirrorPath, opts.Path) {
		mirrorOpts := opts
		mirrorOpts.Path = mirrorPath
		mirrorOpts.MirrorPath = ""
		if m, mErr := NewRotatingFile(mirrorOpts); mErr == nil {
			mirror = m
		}
	}

	a.primary = primary
	a.mirror = mirror
	a.logPath = opts.Path

	log.SetOutput(&multiLogWriter{
		alsoStderr: opts.AlsoStderr,
		mirror:     mirror,
		primary:    primary,
	})
	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds | log.Lshortfile)

	return opts.Path, nil
}

// LogPath returns the currently active persistent log file path, or DefaultLogPath() if uninitialized.
func (a *AppLogger) LogPath() string {
	a.mu.Lock()
	p := a.logPath
	a.mu.Unlock()
	if p != "" {
		return p
	}
	return a.DefaultLogPath()
}

// Sync flushes pending buffered writes on the active log file(s) to disk.
func (a *AppLogger) Sync() {
	a.mu.Lock()
	primary := a.primary
	mirror := a.mirror
	a.mu.Unlock()

	if primary != nil {
		_ = primary.Sync()
	}
	if mirror != nil {
		_ = mirror.Sync()
	}
}

// Wait blocks until background log compression and pruning tasks complete.
func (a *AppLogger) Wait() {
	a.mu.Lock()
	primary := a.primary
	mirror := a.mirror
	a.mu.Unlock()

	if primary != nil {
		primary.Wait()
	}
	if mirror != nil {
		mirror.Wait()
	}
}

// Close flushes, closes, and waits for all background rotation tasks on the active log file(s),
// resetting the standard logger output to os.Stderr.
func (a *AppLogger) Close() {
	a.mu.Lock()
	primary := a.primary
	mirror := a.mirror
	a.primary = nil
	a.mirror = nil
	a.logPath = ""
	a.mu.Unlock()

	if primary != nil || mirror != nil {
		log.SetOutput(os.Stderr)
	}
	if primary != nil {
		_ = primary.Close()
	}
	if mirror != nil {
		_ = mirror.Close()
	}
}

// ReadTail flushes buffered writes and reads up to the final maxBytes of path (or LogPath() if empty).
func (a *AppLogger) ReadTail(path string, maxBytes int64) (content string, truncated bool, err error) {
	target := strings.TrimSpace(path)
	a.mu.Lock()
	primary := a.primary
	activePath := a.logPath
	a.mu.Unlock()

	if target == "" {
		target = activePath
		if target == "" {
			target = a.DefaultLogPath()
		}
	}

	if primary != nil && pathsEqual(target, primary.Path()) {
		return primary.ReadTail(maxBytes)
	}
	return ReadTailFile(target, maxBytes)
}

// BackupLogFiles returns rotated backup file paths for path (or LogPath() if empty),
// waiting for any in-flight archive compression if path matches the active log.
func (a *AppLogger) BackupLogFiles(path string) []string {
	target := strings.TrimSpace(path)
	a.mu.Lock()
	primary := a.primary
	activePath := a.logPath
	a.mu.Unlock()

	if target == "" {
		target = activePath
		if target == "" {
			target = a.DefaultLogPath()
		}
	}

	if primary != nil && pathsEqual(target, primary.Path()) {
		_ = primary.Sync()
		primary.Wait()
	}

	files, err := BackupFiles(target)
	if err != nil {
		return nil
	}
	return files
}

// HandlePanic logs a recovered panic value and stack trace, flushes the log, and optionally re-panics.
// Callers using defer MUST invoke recover() directly in the deferred function and pass the value here.
func (a *AppLogger) HandlePanic(context string, r any, rethrow bool) {
	stack := debug.Stack()
	log.Printf("FATAL PANIC [%s]: %v\nStack trace:\n%s", context, r, string(stack))
	a.Sync()
	if rethrow {
		panic(r)
	}
}

// HandleFatalPanic logs a recovered panic value and stack trace, closes the log, and exits with code 1.
// Callers using defer MUST invoke recover() directly in the deferred function and pass the value here.
func (a *AppLogger) HandleFatalPanic(context string, r any) {
	stack := debug.Stack()
	log.Printf("FATAL PANIC [%s]: %v\nStack trace:\n%s", context, r, string(stack))
	a.Close()
	os.Exit(1)
}

// RecoverAndLog catches panics, writes a full stack trace to the log file,
// flushes the log, and optionally re-panics.
func (a *AppLogger) RecoverAndLog(context string, rethrow bool) {
	if r := recover(); r != nil {
		a.HandlePanic(context, r, rethrow)
	}
}

// RecoverAndExit catches panics, writes a full stack trace to the log file,
// closes the log, and exits with code 1.
func (a *AppLogger) RecoverAndExit(context string) {
	if r := recover(); r != nil {
		a.HandleFatalPanic(context, r)
	}
}

func pathsEqual(a, b string) bool {
	absA, errA := filepath.Abs(a)
	if errA != nil {
		absA = filepath.Clean(a)
	}
	absB, errB := filepath.Abs(b)
	if errB != nil {
		absB = filepath.Clean(b)
	}
	return strings.EqualFold(absA, absB)
}
