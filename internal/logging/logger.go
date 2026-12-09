package logging

import (
	pkglogging "github.com/mrpoundsign/TownCrier/pkg/logging"
)

// DefaultTailMaxBytes is the maximum number of trailing bytes read by ReadTail when maxBytes <= 0.
const DefaultTailMaxBytes = pkglogging.DefaultTailMaxBytes

// ParseLogCWDFlag inspects CLI arguments before flag parsing to determine whether
// rotating logs should also be mirrored to towncrier.log in the current working directory.
func ParseLogCWDFlag(args []string) bool {
	return pkglogging.ParseLogCWDFlag(args)
}

var appLogger = pkglogging.NewAppLogger("com.github.mrpoundsign.towncrier", "towncrier.log")

// Init initializes application logging to a persistent rotating log file and stderr
// without creating a CWD mirror file.
func Init(customPath string) (string, error) {
	return appLogger.Init(customPath)
}

// InitWithMirror initializes application logging and, when mirrorCWD is true,
// also mirrors rotating logs to towncrier.log in the current working directory.
func InitWithMirror(customPath string, mirrorCWD bool) (string, error) {
	return appLogger.InitWithMirror(customPath, mirrorCWD)
}

// LogPath returns the currently active persistent log file path, or the default path if not initialized.
func LogPath() string {
	return appLogger.LogPath()
}

// ReadTail flushes buffered writes and reads up to the final maxBytes of path (or LogPath() if empty).
// When the file exceeds maxBytes, it discards any partial leading line and returns truncated = true.
func ReadTail(path string, maxBytes int64) (content string, truncated bool, err error) {
	return appLogger.ReadTail(path, maxBytes)
}

// BackupLogFiles returns rotated backup file paths for path (or LogPath() if empty),
// ordered newest-first.
func BackupLogFiles(path string) []string {
	return appLogger.BackupLogFiles(path)
}

// Sync flushes pending buffered log writes to disk.
func Sync() {
	appLogger.Sync()
}

// Wait blocks until any background log compression and pruning completes.
func Wait() {
	appLogger.Wait()
}

// Close flushes, closes, and waits for background rotation tasks on the active log file(s).
func Close() {
	appLogger.Close()
}

// RecoverAndLog catches panics, writes a full stack trace to the log file,
// flushes the log, and optionally re-panics.
func RecoverAndLog(context string, rethrow bool) {
	if r := recover(); r != nil {
		appLogger.HandlePanic(context, r, rethrow)
	}
}

// RecoverAndExit catches panics, writes a full stack trace to the log file,
// flushes the log, and exits with code 1.
func RecoverAndExit(context string) {
	if r := recover(); r != nil {
		appLogger.HandleFatalPanic(context, r)
	}
}
