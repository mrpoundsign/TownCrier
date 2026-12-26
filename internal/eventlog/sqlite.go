package eventlog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite" // Pure-Go SQLite driver
)

// CurrentSchemaVersion is the current SQLite user_version schema level for event_logs.
const CurrentSchemaVersion = 4

const (
	defaultQueryLimit      = 100
	maxQueryLimit          = 1000
	currentSchemaVersion   = CurrentSchemaVersion
	maxDBBackups           = 5
	historicalSessionGapMs = 4 * 60 * 60 * 1000 // 4 hour inactivity gap splits historical stream sessions
)

const sqliteBaseTablesSchema = `
CREATE TABLE IF NOT EXISTS stream_sessions (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	started_at     INTEGER NOT NULL,
	ended_at       INTEGER NOT NULL DEFAULT 0,
	platforms_json TEXT NOT NULL DEFAULT '[]',
	channels_json  TEXT NOT NULL DEFAULT '[]'
);

CREATE TABLE IF NOT EXISTS event_logs (
	id              TEXT PRIMARY KEY,
	session_id      INTEGER NOT NULL DEFAULT 0,
	created_at      INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL,
	platform           TEXT NOT NULL,
	channel            TEXT NOT NULL,
	stream_id          TEXT NOT NULL DEFAULT '',
	stream_title       TEXT NOT NULL DEFAULT '',
	stream_orientation TEXT NOT NULL DEFAULT '',
	kind               TEXT NOT NULL,
	is_paid_event   INTEGER NOT NULL DEFAULT 0,
	is_action       INTEGER NOT NULL DEFAULT 0,
	user_id         TEXT NOT NULL,
	user_name       TEXT NOT NULL,
	display_name    TEXT NOT NULL,
	avatar_url      TEXT NOT NULL DEFAULT '',
	user_color      TEXT NOT NULL DEFAULT '',
	roles_json      TEXT NOT NULL DEFAULT '[]',
	raw_text        TEXT NOT NULL DEFAULT '',
	emotes_json     TEXT NOT NULL DEFAULT '[]',
	translated_text TEXT NOT NULL DEFAULT '',
	source_lang     TEXT NOT NULL DEFAULT '',
	spoken_text     TEXT NOT NULL DEFAULT '',
	voice_id        TEXT NOT NULL DEFAULT '',
	speed           REAL NOT NULL DEFAULT 1.0,
	amount          REAL NOT NULL DEFAULT 0,
	unit_amount     REAL NOT NULL DEFAULT 0,
	currency        TEXT NOT NULL DEFAULT '',
	item_name       TEXT NOT NULL DEFAULT '',
	sub_tier        TEXT NOT NULL DEFAULT '',
	recipient       TEXT NOT NULL DEFAULT '',
	reward_id       TEXT NOT NULL DEFAULT '',
	reward_title    TEXT NOT NULL DEFAULT '',
	months          INTEGER NOT NULL DEFAULT 0,
	count           INTEGER NOT NULL DEFAULT 0,
	passed_filters  INTEGER NOT NULL DEFAULT 0,
	spoken          INTEGER NOT NULL DEFAULT 0,
	outcome         TEXT NOT NULL,
	outcome_detail  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS eventlog_meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

const sqliteIndexesSchema = `
CREATE INDEX IF NOT EXISTS idx_event_logs_created_at ON event_logs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_paid_time ON event_logs(is_paid_event, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_session_id ON event_logs(session_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_kind_time ON event_logs(kind, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_platform_time ON event_logs(LOWER(TRIM(platform)), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_plat_chan_time ON event_logs(platform, channel, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_user_id_time ON event_logs(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_user_name_time ON event_logs(user_name, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_user_name_clean ON event_logs(LOWER(LTRIM(user_name, '@')), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_user_id_clean ON event_logs(LOWER(LTRIM(user_id, '@')), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_display_name_lower ON event_logs(LOWER(display_name), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_outcome_time ON event_logs(outcome, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_event_logs_alert_summary ON event_logs(created_at DESC, kind, platform, currency) WHERE kind NOT IN ('message', 'moderation') AND kind != '';
CREATE INDEX IF NOT EXISTS idx_stream_sessions_started_at ON stream_sessions(started_at DESC);
`

const sqliteFTSSchema = `
CREATE VIRTUAL TABLE IF NOT EXISTS event_logs_fts USING fts5(
	user_id,
	user_name,
	display_name,
	raw_text,
	translated_text,
	spoken_text,
	item_name,
	reward_title,
	recipient,
	content='event_logs',
	content_rowid='rowid',
	tokenize='trigram'
);

CREATE TRIGGER IF NOT EXISTS trg_event_logs_ai AFTER INSERT ON event_logs BEGIN
	INSERT INTO event_logs_fts(rowid, user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient)
	VALUES (new.rowid, new.user_id, new.user_name, new.display_name, new.raw_text, new.translated_text, new.spoken_text, new.item_name, new.reward_title, new.recipient);
END;

CREATE TRIGGER IF NOT EXISTS trg_event_logs_ad AFTER DELETE ON event_logs BEGIN
	INSERT INTO event_logs_fts(event_logs_fts, rowid, user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient)
	VALUES ('delete', old.rowid, old.user_id, old.user_name, old.display_name, old.raw_text, old.translated_text, old.spoken_text, old.item_name, old.reward_title, old.recipient);
END;

CREATE TRIGGER IF NOT EXISTS trg_event_logs_au AFTER UPDATE OF user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient ON event_logs BEGIN
	INSERT INTO event_logs_fts(event_logs_fts, rowid, user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient)
	VALUES ('delete', old.rowid, old.user_id, old.user_name, old.display_name, old.raw_text, old.translated_text, old.spoken_text, old.item_name, old.reward_title, old.recipient);
	INSERT INTO event_logs_fts(rowid, user_id, user_name, display_name, raw_text, translated_text, spoken_text, item_name, reward_title, recipient)
	VALUES (new.rowid, new.user_id, new.user_name, new.display_name, new.raw_text, new.translated_text, new.spoken_text, new.item_name, new.reward_title, new.recipient);
END;
`

type columnSpec struct {
	name string
	ddl  string
}

var requiredEventLogColumns = []columnSpec{
	{"session_id", "INTEGER NOT NULL DEFAULT 0"},
	{"stream_id", "TEXT NOT NULL DEFAULT ''"},
	{"stream_title", "TEXT NOT NULL DEFAULT ''"},
	{"stream_orientation", "TEXT NOT NULL DEFAULT ''"},
	{"avatar_url", "TEXT NOT NULL DEFAULT ''"},
	{"user_color", "TEXT NOT NULL DEFAULT ''"},
	{"emotes_json", "TEXT NOT NULL DEFAULT '[]'"},
	{"translated_text", "TEXT NOT NULL DEFAULT ''"},
	{"source_lang", "TEXT NOT NULL DEFAULT ''"},
	{"is_paid_event", "INTEGER NOT NULL DEFAULT 0"},
	{"is_action", "INTEGER NOT NULL DEFAULT 0"},
	{"amount", "REAL NOT NULL DEFAULT 0"},
	{"unit_amount", "REAL NOT NULL DEFAULT 0"},
	{"currency", "TEXT NOT NULL DEFAULT ''"},
	{"item_name", "TEXT NOT NULL DEFAULT ''"},
	{"sub_tier", "TEXT NOT NULL DEFAULT ''"},
	{"recipient", "TEXT NOT NULL DEFAULT ''"},
	{"reward_id", "TEXT NOT NULL DEFAULT ''"},
	{"reward_title", "TEXT NOT NULL DEFAULT ''"},
	{"months", "INTEGER NOT NULL DEFAULT 0"},
	{"count", "INTEGER NOT NULL DEFAULT 0"},
}

var requiredStreamSessionColumns = []columnSpec{
	{"platforms_json", "TEXT NOT NULL DEFAULT '[]'"},
	{"channels_json", "TEXT NOT NULL DEFAULT '[]'"},
}

// SQLiteBackend implements Backend using pure-Go SQLite (modernc.org/sqlite) with WAL mode
// and dynamic created_at-based retention pruning.
type SQLiteBackend struct {
	mu                   sync.Mutex
	db                   *sql.DB
	dbPath               string
	loadedSchemaVersion  int
	restoreAfterSwapHook func() error // Test-only hook invoked after staging swap before live reopen.
}

func openSQLiteDB(dbPath string) (*sql.DB, error) {
	dsn := dbPath
	if !strings.Contains(dsn, "?") {
		dsn += "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-4000)&_pragma=foreign_keys(ON)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}

	// Single writer connection avoids SQLITE_BUSY contention while keeping RAM minimal (~4 MB).
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if _, err := db.Exec(`PRAGMA auto_vacuum = INCREMENTAL;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("configure sqlite auto_vacuum: %w", err)
	}
	return db, nil
}

// NewSQLiteBackend opens or initializes the SQLite event log database at dbPath.
// Pass an explicit file path (e.g. from DefaultDBPath()) or ":memory:" for an in-memory database.
func NewSQLiteBackend(dbPath string) (*SQLiteBackend, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("sqlite dbPath is required; pass an explicit path or ':memory:'")
	}

	cleanFile := cleanDBFilePath(dbPath)
	if !isMemoryPath(dbPath) {
		if err := os.MkdirAll(filepath.Dir(cleanFile), 0o755); err != nil {
			return nil, fmt.Errorf("create event log directory: %w", err)
		}
	}

	db, err := openSQLiteDB(dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite event log: %w", err)
	}

	initialVer := getUserVersion(db)
	if initialVer <= 0 {
		initialVer = currentSchemaVersion
	}

	if err := migrateAndRecover(db, cleanFile); err != nil {
		_ = db.Close()
		return nil, err
	}

	loadedVer := getUserVersion(db)
	if initialVer > currentSchemaVersion {
		loadedVer = initialVer
	}

	return &SQLiteBackend{
		db:                  db,
		dbPath:              cleanFile,
		loadedSchemaVersion: loadedVer,
	}, nil
}

func isMemoryPath(p string) bool {
	trimmed := strings.TrimSpace(p)
	return trimmed == ":memory:" || strings.HasPrefix(trimmed, "file::memory:") || strings.Contains(trimmed, "mode=memory")
}

func cleanDBFilePath(p string) string {
	clean := p
	if before, _, ok := strings.Cut(clean, "?"); ok {
		clean = before
	}
	if !isMemoryPath(p) {
		if after, ok := strings.CutPrefix(clean, "file:"); ok {
			clean = after
		}
	}
	return clean
}

func migrateAndRecover(db *sql.DB, cleanFile string) error {
	return migrateAndRecoverWithOptions(db, cleanFile, true)
}

func migrateAndRecoverWithOptions(db *sql.DB, cleanFile string, createBackup bool) error {
	existingEventLogs := tableExists(db, "event_logs")
	existingFTS := tableExists(db, "event_logs_fts")
	userVersion := getUserVersion(db)

	// 1. Pre-migration safety backup for existing on-disk databases before any schema/data migration runs
	if createBackup && !isMemoryPath(cleanFile) && existingEventLogs {
		if needsMigration(db, userVersion) {
			if err := createPreMigrationBackup(db, cleanFile, userVersion); err != nil {
				return fmt.Errorf("backup event log database before migration: %w", err)
			}
		}
	}

	// 2. Ensure base tables exist
	if _, err := db.Exec(sqliteBaseTablesSchema); err != nil {
		return fmt.Errorf("initialize sqlite base tables: %w", err)
	}

	// 3. Add any missing columns via PRAGMA table_info inspection BEFORE creating indexes
	if err := ensureColumns(db, "event_logs", requiredEventLogColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "stream_sessions", requiredStreamSessionColumns); err != nil {
		return err
	}

	// 4. Create base B-tree indexes now that all target columns exist
	if _, err := db.Exec(sqliteIndexesSchema); err != nil {
		return fmt.Errorf("initialize sqlite indexes: %w", err)
	}

	// 5. Run v1 data migration before attaching FTS5 triggers
	if userVersion < 1 {
		if err := runVersion1DataMigration(db); err != nil {
			return fmt.Errorf("migrate sqlite data to v1: %w", err)
		}
	}

	// 6. Create FTS5 virtual table and sync triggers, then rebuild FTS5 index when upgrading to v2 or v4
	if existingFTS && userVersion > 0 && userVersion < 4 {
		if _, err := db.Exec(`
			DROP TRIGGER IF EXISTS trg_event_logs_ai;
			DROP TRIGGER IF EXISTS trg_event_logs_ad;
			DROP TRIGGER IF EXISTS trg_event_logs_au;
			DROP TABLE IF EXISTS event_logs_fts;
		`); err != nil {
			return fmt.Errorf("drop legacy sqlite fts5 schema: %w", err)
		}
		existingFTS = false
	}
	if _, err := db.Exec(sqliteFTSSchema); err != nil {
		return fmt.Errorf("initialize sqlite fts5 schema: %w", err)
	}
	if userVersion < 4 || (existingEventLogs && !existingFTS) {
		if err := runVersion2DataMigration(db); err != nil {
			return fmt.Errorf("migrate sqlite data to v4 fts: %w", err)
		}
	}

	// 7. Cluster historical unassigned events into stream sessions with 4-hour gap rule when upgrading to v3
	if userVersion < 3 {
		if err := runVersion3DataMigration(db); err != nil {
			return fmt.Errorf("migrate sqlite data to v3: %w", err)
		}
	}

	if userVersion < currentSchemaVersion {
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d;", currentSchemaVersion)); err != nil {
			return fmt.Errorf("set sqlite user_version: %w", err)
		}
	}

	// 8. Auto-close any open stream_sessions left over from a previous run/crash
	if err := recoverOpenSessions(db); err != nil {
		return fmt.Errorf("recover open stream sessions: %w", err)
	}

	return nil
}

func tableExists(db *sql.DB, tableName string) bool {
	var count int
	err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?;`, tableName).Scan(&count)
	return err == nil && count > 0
}

func getUserVersion(db *sql.DB) int {
	var ver int
	_ = db.QueryRow(`PRAGMA user_version;`).Scan(&ver)
	return ver
}

func validateSQLIdentifier(ident string) error {
	if ident == "" {
		return errors.New("sql identifier cannot be empty")
	}
	for i := 0; i < len(ident); i++ {
		c := ident[i]
		isAlpha := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isAlpha && c != '_' {
				return fmt.Errorf("invalid sql identifier %q", ident)
			}
			continue
		}
		if !isAlpha && !isDigit && c != '_' {
			return fmt.Errorf("invalid sql identifier %q", ident)
		}
	}
	return nil
}

func tableColumns(db *sql.DB, tableName string) (map[string]bool, error) {
	if err := validateSQLIdentifier(tableName); err != nil {
		return nil, err
	}
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s);", tableName))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return nil, err
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return cols, rows.Err()
}

func needsMigration(db *sql.DB, userVersion int) bool {
	if userVersion < currentSchemaVersion {
		return true
	}
	if !tableExists(db, "stream_sessions") || !tableExists(db, "event_logs_fts") {
		return true
	}
	cols, err := tableColumns(db, "event_logs")
	if err != nil {
		return true
	}
	for _, spec := range requiredEventLogColumns {
		if !cols[spec.name] {
			return true
		}
	}
	sessCols, err := tableColumns(db, "stream_sessions")
	if err != nil {
		return true
	}
	for _, spec := range requiredStreamSessionColumns {
		if !sessCols[spec.name] {
			return true
		}
	}
	return false
}

func ensureColumns(db *sql.DB, tableName string, specs []columnSpec) error {
	if err := validateSQLIdentifier(tableName); err != nil {
		return fmt.Errorf("invalid table name %q: %w", tableName, err)
	}
	existing, err := tableColumns(db, tableName)
	if err != nil {
		return fmt.Errorf("inspect columns of %s: %w", tableName, err)
	}
	for _, spec := range specs {
		if err := validateSQLIdentifier(spec.name); err != nil {
			return fmt.Errorf("invalid column name %q: %w", spec.name, err)
		}
		if existing[spec.name] {
			continue
		}
		stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s;", tableName, spec.name, spec.ddl)
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("add column %s.%s: %w", tableName, spec.name, err)
		}
	}
	return nil
}

// createPreMigrationBackup flushes any pending WAL frames into cleanFile, copies cleanFile to a
// versioned backup file in the same directory, and rotates backups so at most maxDBBackups (5) remain.
func createPreMigrationBackup(db *sql.DB, cleanFile string, oldVersion int) error {
	_, err := createBackupFile(db, cleanFile, oldVersion, true)
	return err
}

// createBackupFile flushes any pending WAL frames into cleanFile, copies cleanFile to a
// versioned backup file in the same directory, optionally rotates backups, and returns the created backup path.
func createBackupFile(db *sql.DB, cleanFile string, oldVersion int, pruneAfter bool) (string, error) {
	info, err := os.Stat(cleanFile)
	if err != nil {
		return "", fmt.Errorf("stat database before backup %q: %w", cleanFile, err)
	}
	if info.Size() == 0 {
		return "", nil
	}

	// Flush WAL into the main DB file so the copied file is 100% self-contained.
	var busy, logFrames, checkpointed int
	if err := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE);`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return "", fmt.Errorf("checkpoint WAL before backup: %w", err)
	}
	if busy != 0 || (logFrames >= 0 && checkpointed < logFrames) {
		return "", fmt.Errorf("WAL checkpoint busy (%d/%d frames checkpointed); close other database readers and retry", checkpointed, logFrames)
	}

	dir := filepath.Dir(cleanFile)
	base := filepath.Base(cleanFile)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = base
	}

	ts := time.Now().UTC().Format("2006-01-02-150405")
	backupName := fmt.Sprintf("%s.%s-v%d.db", stem, ts, oldVersion)
	backupPath := filepath.Join(dir, backupName)

	// Avoid collision if called multiple times within the same second in tests
	for seq := 1; ; seq++ {
		if _, statErr := os.Stat(backupPath); os.IsNotExist(statErr) {
			break
		}
		backupName = fmt.Sprintf("%s.%s-%d-v%d.db", stem, ts, seq, oldVersion)
		backupPath = filepath.Join(dir, backupName)
	}

	tmpPath := backupPath + ".tmp"
	if err := copyFileContents(cleanFile, tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, backupPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}

	if pruneAfter {
		if err := pruneOldBackups(dir, stem, maxDBBackups); err != nil {
			return backupPath, err
		}
	}
	return backupPath, nil
}

func copyFileContents(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// DBBackupInfo describes a versioned SQLite pre-migration schema backup on disk.
type DBBackupInfo struct {
	Path          string
	SchemaVersion int
	CreatedAt     time.Time
	SizeBytes     int64
}

func parseDBBackupFilename(fileName, stem string) (int, time.Time, bool) {
	// Format 1 (canonical): <stem>.YYYY-MM-DD-HHMMSS[-seq]-v<ver>.db
	dotPrefix := stem + "."
	if strings.HasPrefix(fileName, dotPrefix) && strings.HasSuffix(fileName, ".db") && !strings.HasSuffix(fileName, ".bak.db") && fileName != stem+".db" {
		mid := strings.TrimSuffix(strings.TrimPrefix(fileName, dotPrefix), ".db")
		if vIdx := strings.LastIndex(mid, "-v"); vIdx > 0 {
			tsPart := mid[:vIdx]
			verStr := mid[vIdx+2:]
			if ver, err := strconv.Atoi(verStr); err == nil && ver >= 0 && len(tsPart) >= 17 {
				if t, tErr := time.ParseInLocation("2006-01-02-150405", tsPart[:17], time.UTC); tErr == nil {
					return ver, t, true
				}
			}
		}
	}

	// Format 2 (legacy): <stem>.v<ver>.<ts>.bak.db
	prefix := stem + ".v"
	suffix := ".bak.db"
	if !strings.HasPrefix(fileName, prefix) || !strings.HasSuffix(fileName, suffix) {
		return 0, time.Time{}, false
	}
	mid := strings.TrimSuffix(strings.TrimPrefix(fileName, prefix), suffix)
	verStr, tsPart, ok := strings.Cut(mid, ".")
	if !ok || verStr == "" || tsPart == "" {
		return 0, time.Time{}, false
	}
	ver, err := strconv.Atoi(verStr)
	if err != nil || ver < 0 {
		return 0, time.Time{}, false
	}
	parts := strings.Split(tsPart, "-")
	var parsedTime time.Time
	if len(parts) >= 2 && len(parts[0]) == 8 && len(parts[1]) >= 6 {
		secStr := parts[0] + "-" + parts[1][:6]
		if t, tErr := time.ParseInLocation("20060102-150405", secStr, time.UTC); tErr == nil {
			parsedTime = t
		}
	}
	return ver, parsedTime, true
}

// ListBackups returns all backup database file paths for dbPath sorted oldest-first.
func ListBackups(dbPath string) ([]string, error) {
	cleanFile := cleanDBFilePath(dbPath)
	dir := filepath.Dir(cleanFile)
	base := filepath.Base(cleanFile)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem == "" {
		stem = base
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	type matchItem struct {
		path string
		ts   time.Time
		seq  int
	}
	var items []matchItem
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if _, ts, ok := parseDBBackupFilename(name, stem); ok {
			seq := 0
			mid := strings.TrimSuffix(strings.TrimPrefix(name, stem+"."), ".db")
			if vIdx := strings.LastIndex(mid, "-v"); vIdx > 0 {
				tsPart := mid[:vIdx]
				if len(tsPart) > 18 && tsPart[17] == '-' {
					seq, _ = strconv.Atoi(tsPart[18:])
				}
			}
			items = append(items, matchItem{path: filepath.Join(dir, name), ts: ts, seq: seq})
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if !items[i].ts.Equal(items[j].ts) {
			return items[i].ts.Before(items[j].ts)
		}
		if items[i].seq != items[j].seq {
			return items[i].seq < items[j].seq
		}
		return items[i].path < items[j].path
	})

	matches := make([]string, len(items))
	for i, it := range items {
		matches[i] = it.path
	}
	return matches, nil
}

// ListBackupInfos returns metadata for all versioned SQLite backups for dbPath, sorted newest-first.
func ListBackupInfos(dbPath string) ([]DBBackupInfo, error) {
	cleanFile := cleanDBFilePath(dbPath)
	if isMemoryPath(cleanFile) || strings.TrimSpace(cleanFile) == "" {
		return nil, nil
	}
	dir := filepath.Dir(cleanFile)
	base := filepath.Base(cleanFile)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem == "" {
		stem = base
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var infos []DBBackupInfo
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ver, ts, ok := parseDBBackupFilename(e.Name(), stem)
		if !ok {
			continue
		}
		fullPath := filepath.Join(dir, e.Name())
		var size int64
		if fi, statErr := e.Info(); statErr == nil {
			size = fi.Size()
			if ts.IsZero() {
				ts = fi.ModTime().UTC()
			}
		}
		infos = append(infos, DBBackupInfo{
			Path:          fullPath,
			SchemaVersion: ver,
			CreatedAt:     ts,
			SizeBytes:     size,
		})
	}

	sort.Slice(infos, func(i, j int) bool {
		if !infos[i].CreatedAt.Equal(infos[j].CreatedAt) {
			return infos[i].CreatedAt.After(infos[j].CreatedAt)
		}
		return infos[i].Path > infos[j].Path
	})
	return infos, nil
}

func pruneOldBackups(dir, stem string, keep int) error {
	if keep <= 0 {
		keep = maxDBBackups
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	type item struct {
		name string
		ver  int
		ts   time.Time
		seq  int
	}
	var all []item
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ver, ts, ok := parseDBBackupFilename(e.Name(), stem)
		if ok {
			seq := 0
			name := e.Name()
			mid := strings.TrimSuffix(strings.TrimPrefix(name, stem+"."), ".db")
			if vIdx := strings.LastIndex(mid, "-v"); vIdx > 0 {
				tsPart := mid[:vIdx]
				if len(tsPart) > 18 && tsPart[17] == '-' {
					seq, _ = strconv.Atoi(tsPart[18:])
				}
			}
			all = append(all, item{name: e.Name(), ver: ver, ts: ts, seq: seq})
		}
	}

	if len(all) <= keep {
		return nil
	}

	sort.Slice(all, func(i, j int) bool {
		if !all[i].ts.Equal(all[j].ts) {
			return all[i].ts.Before(all[j].ts)
		}
		if all[i].seq != all[j].seq {
			return all[i].seq < all[j].seq
		}
		return all[i].name < all[j].name
	})

	latestForVer := make(map[int]string)
	for _, it := range all {
		latestForVer[it.ver] = it.name
	}
	protected := make(map[string]bool, len(latestForVer))
	for _, name := range latestForVer {
		protected[name] = true
	}

	remaining := len(all)
	for _, it := range all {
		if remaining <= keep {
			break
		}
		if protected[it.name] {
			continue
		}
		_ = os.Remove(filepath.Join(dir, it.name))
		remaining--
	}
	return nil
}

func runVersion1DataMigration(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// 1. Normalize legacy kind='chat' to 'message' and ensure is_paid_event is set on alert/paid rows
	if _, err := tx.Exec(`UPDATE event_logs SET kind = 'message' WHERE kind = 'chat';`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE event_logs SET is_paid_event = 1 WHERE (kind NOT IN ('message', 'moderation') AND kind != '') OR amount > 0;`); err != nil {
		return err
	}

	// 2. Backfill item_name and unit_amount on existing rows
	if _, err := tx.Exec(`
		UPDATE event_logs
		SET item_name = CASE
			WHEN reward_title != '' THEN reward_title
			WHEN raw_text != '' AND raw_text NOT LIKE 'Sent %' THEN raw_text
			ELSE 'Gift'
		END
		WHERE kind = 'gift' AND item_name = '';
	`); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE event_logs
		SET unit_amount = CASE
			WHEN count > 1 THEN amount / CAST(count AS REAL)
			ELSE amount
		END
		WHERE unit_amount = 0 AND amount > 0;
	`); err != nil {
		return err
	}

	return tx.Commit()
}

func clusterAndAssignHistoricalSessions(tx *sql.Tx, gapMs int64) error {
	type histRow struct {
		id        string
		createdAt int64
		platform  string
		channel   string
	}
	rows, err := tx.Query(`SELECT id, created_at, platform, channel FROM event_logs WHERE session_id = 0 ORDER BY created_at ASC, id ASC;`)
	if err != nil {
		return err
	}
	var allRows []histRow
	for rows.Next() {
		var r histRow
		if err := rows.Scan(&r.id, &r.createdAt, &r.platform, &r.channel); err != nil {
			_ = rows.Close()
			return err
		}
		allRows = append(allRows, r)
	}
	_ = rows.Close()

	if len(allRows) == 0 {
		return nil
	}

	type sessionBucket struct {
		startMs   int64
		endMs     int64
		platforms []string
		channels  []string
	}
	var buckets []sessionBucket
	for _, r := range allRows {
		if len(buckets) == 0 || r.createdAt-buckets[len(buckets)-1].endMs > gapMs {
			var plats, chans []string
			if p := strings.ToLower(strings.TrimSpace(r.platform)); p != "" {
				plats = append(plats, p)
			}
			if ch := strings.TrimSpace(r.channel); ch != "" {
				chans = append(chans, ch)
			}
			buckets = append(buckets, sessionBucket{
				startMs:   r.createdAt,
				endMs:     r.createdAt,
				platforms: plats,
				channels:  chans,
			})
			continue
		}
		b := &buckets[len(buckets)-1]
		if r.createdAt > b.endMs {
			b.endMs = r.createdAt
		}
		if p := strings.ToLower(strings.TrimSpace(r.platform)); p != "" && !slices.Contains(b.platforms, p) {
			b.platforms = append(b.platforms, p)
		}
		if ch := strings.TrimSpace(r.channel); ch != "" && !slices.Contains(b.channels, ch) {
			b.channels = append(b.channels, ch)
		}
	}

	for _, b := range buckets {
		platsJSON, _ := json.Marshal(b.platforms)
		chansJSON, _ := json.Marshal(b.channels)
		res, err := tx.Exec(
			`INSERT INTO stream_sessions (started_at, ended_at, platforms_json, channels_json) VALUES (?, ?, ?, ?);`,
			b.startMs, b.endMs, string(platsJSON), string(chansJSON),
		)
		if err != nil {
			return err
		}
		sessID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE event_logs SET session_id = ? WHERE created_at >= ? AND created_at <= ? AND session_id = 0;`,
			sessID, b.startMs, b.endMs,
		); err != nil {
			return err
		}
	}
	return nil
}

func runVersion2DataMigration(db *sql.DB) error {
	_, err := db.Exec(`INSERT INTO event_logs_fts(event_logs_fts) VALUES('rebuild');`)
	return err
}

func runVersion3DataMigration(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := clusterAndAssignHistoricalSessions(tx, historicalSessionGapMs); err != nil {
		return err
	}

	return tx.Commit()
}

// recoverOpenSessions inspects stream_sessions for any rows left open (ended_at = 0)
// from a previous run that exited before the stream ended, closing them at MAX(event_logs.created_at)
// (or started_at if no events were recorded).
func recoverOpenSessions(db *sql.DB) error {
	type openSess struct {
		id        int64
		startedAt int64
	}
	rows, err := db.Query(`SELECT id, started_at FROM stream_sessions WHERE ended_at = 0 ORDER BY id ASC;`)
	if err != nil {
		return err
	}
	var openList []openSess
	for rows.Next() {
		var os openSess
		if err := rows.Scan(&os.id, &os.startedAt); err != nil {
			_ = rows.Close()
			return err
		}
		openList = append(openList, os)
	}
	_ = rows.Close()

	for _, os := range openList {
		var maxCreated int64
		err := db.QueryRow(
			`SELECT COALESCE(MAX(created_at), 0) FROM event_logs WHERE session_id = ? OR created_at >= ?;`,
			os.id, os.startedAt,
		).Scan(&maxCreated)
		if err != nil {
			return err
		}
		endMs := max(maxCreated, os.startedAt)
		if endMs <= 0 {
			endMs = time.Now().UTC().UnixMilli()
		}
		if _, err := db.Exec(`UPDATE stream_sessions SET ended_at = ? WHERE id = ?;`, endMs, os.id); err != nil {
			return err
		}
	}
	return nil
}

// Name returns the backend identifier.
func (s *SQLiteBackend) Name() string {
	return "sqlite"
}

// Path returns the active database file path.
func (s *SQLiteBackend) Path() string {
	return s.dbPath
}

// CheckSchemaRegression reports whether the active database on disk has a higher user_version
// than CurrentSchemaVersion (indicating a downgrade) and returns the best compatible backup (<= CurrentSchemaVersion).
func (s *SQLiteBackend) CheckSchemaRegression() (savedVersion int, supportedVersion int, candidate *DBBackupInfo, regressed bool) {
	supportedVersion = CurrentSchemaVersion
	s.mu.Lock()
	savedVersion = s.loadedSchemaVersion
	dbPath := s.dbPath
	if savedVersion <= 0 && s.db != nil {
		savedVersion = getUserVersion(s.db)
	}
	s.mu.Unlock()

	if savedVersion <= supportedVersion {
		return savedVersion, supportedVersion, nil, false
	}

	backups, _ := ListBackupInfos(dbPath)
	for i := range backups {
		b := backups[i]
		if b.SchemaVersion <= supportedVersion {
			if candidate == nil || b.SchemaVersion > candidate.SchemaVersion {
				bCopy := b
				candidate = &bCopy
			}
		}
	}
	return savedVersion, supportedVersion, candidate, true
}

// ListBackupInfos returns all versioned schema backups for this SQLite database, sorted newest-first.
func (s *SQLiteBackend) ListBackupInfos() ([]DBBackupInfo, error) {
	s.mu.Lock()
	dbPath := s.dbPath
	s.mu.Unlock()
	return ListBackupInfos(dbPath)
}

// RestoreBackup stages and migrates backupPath in a temporary SQLite database first,
// checkpoints the live WAL before closing, and swaps the staged file into place with
// rollback of both the original file and live handle on error.
func (s *SQLiteBackend) RestoreBackup(backupPath string) error {
	if strings.TrimSpace(backupPath) == "" {
		return errors.New("backup path cannot be empty")
	}
	info, err := os.Stat(backupPath)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return fmt.Errorf("invalid database backup file %q", backupPath)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if isMemoryPath(s.dbPath) || strings.TrimSpace(s.dbPath) == "" {
		return errors.New("cannot restore file backup onto an in-memory database")
	}

	cleanFile := cleanDBFilePath(s.dbPath)
	prevVersion := s.loadedSchemaVersion

	stageFile, err := os.CreateTemp(filepath.Dir(cleanFile), filepath.Base(cleanFile)+".restore-stage-*.db")
	if err != nil {
		return fmt.Errorf("create staged restore database: %w", err)
	}
	stagePath := stageFile.Name()
	_ = stageFile.Close()
	defer func() {
		_ = os.Remove(stagePath)
		_ = os.Remove(stagePath + "-wal")
		_ = os.Remove(stagePath + "-shm")
	}()

	if err := copyFileContents(backupPath, stagePath); err != nil {
		return fmt.Errorf("copy database backup to staging: %w", err)
	}

	stageDB, err := openSQLiteDB(stagePath)
	if err != nil {
		return fmt.Errorf("open staged sqlite database: %w", err)
	}
	var quickCheck string
	if err := stageDB.QueryRow(`PRAGMA quick_check(1);`).Scan(&quickCheck); err != nil || !strings.EqualFold(strings.TrimSpace(quickCheck), "ok") {
		_ = stageDB.Close()
		if err != nil {
			return fmt.Errorf("validate staged sqlite database: %w", err)
		}
		return fmt.Errorf("validate staged sqlite database failed: %s", quickCheck)
	}
	if err := migrateAndRecoverWithOptions(stageDB, stagePath, false); err != nil {
		_ = stageDB.Close()
		return fmt.Errorf("migrate staged sqlite database: %w", err)
	}
	if err := checkpointWALTruncate(stageDB); err != nil {
		_ = stageDB.Close()
		return fmt.Errorf("checkpoint staged sqlite database: %w", err)
	}
	newVersion := getUserVersion(stageDB)
	if err := stageDB.Close(); err != nil {
		return fmt.Errorf("close staged sqlite database: %w", err)
	}
	_ = os.Remove(stagePath + "-wal")
	_ = os.Remove(stagePath + "-shm")

	// Live DB validated and staged cleanly; require full WAL checkpoint before closing/moving.
	if s.db != nil {
		if err := checkpointWALTruncate(s.db); err != nil {
			return fmt.Errorf("checkpoint live sqlite database before restore: %w", err)
		}
		if err := s.db.Close(); err != nil {
			return fmt.Errorf("close live sqlite database before restore: %w", err)
		}
		s.db = nil
	}

	rollbackPath := cleanFile + fmt.Sprintf(".restore-rollback-%d.db", time.Now().UnixNano())
	movedOrig := false
	_, statErr := os.Stat(cleanFile)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		if reopenDB, reopenErr := openSQLiteDB(cleanFile); reopenErr == nil {
			s.db = reopenDB
			s.loadedSchemaVersion = prevVersion
		}
		return fmt.Errorf("stat existing sqlite database: %w", statErr)
	}
	if statErr == nil {
		if err := os.Rename(cleanFile, rollbackPath); err != nil {
			if reopenDB, reopenErr := openSQLiteDB(cleanFile); reopenErr == nil {
				s.db = reopenDB
				s.loadedSchemaVersion = prevVersion
			}
			return fmt.Errorf("stage existing database for rollback: %w", err)
		}
		movedOrig = true
	}
	_ = os.Remove(cleanFile + "-wal")
	_ = os.Remove(cleanFile + "-shm")

	installedStage := false
	rollback := func(cause error) error {
		if installedStage {
			_ = os.Remove(cleanFile)
		}
		_ = os.Remove(cleanFile + "-wal")
		_ = os.Remove(cleanFile + "-shm")
		var rbErr error
		if movedOrig {
			if err := os.Rename(rollbackPath, cleanFile); err != nil {
				rbErr = fmt.Errorf("restore rollback file: %w", err)
			} else {
				reopenDB, reopenErr := openSQLiteDB(cleanFile)
				if reopenErr != nil {
					rbErr = fmt.Errorf("reopen original sqlite database: %w", reopenErr)
				} else {
					s.db = reopenDB
					s.loadedSchemaVersion = prevVersion
				}
			}
		}
		if rbErr != nil {
			return errors.Join(cause, rbErr)
		}
		return cause
	}

	if err := os.Rename(stagePath, cleanFile); err != nil {
		return rollback(fmt.Errorf("swap staged sqlite database into place: %w", err))
	}
	installedStage = true

	if s.restoreAfterSwapHook != nil {
		if err := s.restoreAfterSwapHook(); err != nil {
			return rollback(err)
		}
	}

	db, err := openSQLiteDB(cleanFile)
	if err != nil {
		return rollback(fmt.Errorf("reopen restored sqlite database: %w", err))
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return rollback(fmt.Errorf("ping restored sqlite database: %w", err))
	}

	if movedOrig {
		_ = os.Remove(rollbackPath)
	}
	s.db = db
	s.loadedSchemaVersion = newVersion
	return nil
}

func checkpointWALTruncate(db *sql.DB) error {
	var busy, logFrames, checkpointed int
	if err := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE);`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return err
	}
	if busy != 0 || (logFrames >= 0 && checkpointed < logFrames) {
		return fmt.Errorf("WAL checkpoint busy (%d/%d frames checkpointed)", checkpointed, logFrames)
	}
	return nil
}

// RestoreFromBytes snapshots the current on-disk database into a `.YYYY-MM-DD-HHMMSS-v<ver>.db` backup,
// replaces the active SQLite database with dbBytes, runs any needed migrations, and re-opens the connection.
func (s *SQLiteBackend) RestoreFromBytes(dbBytes []byte) error {
	if len(dbBytes) == 0 {
		return errors.New("database payload is empty")
	}

	s.mu.Lock()
	cleanFile := cleanDBFilePath(s.dbPath)
	if isMemoryPath(cleanFile) || strings.TrimSpace(cleanFile) == "" {
		s.mu.Unlock()
		return errors.New("cannot restore database bytes onto an in-memory database")
	}
	curVer := s.loadedSchemaVersion
	if curVer <= 0 && s.db != nil {
		curVer = getUserVersion(s.db)
	}
	if curVer <= 0 {
		curVer = CurrentSchemaVersion
	}
	if s.db != nil {
		if err := createPreMigrationBackup(s.db, cleanFile, curVer); err != nil {
			s.mu.Unlock()
			return fmt.Errorf("backup database before restore: %w", err)
		}
	}
	s.mu.Unlock()

	tmpPath := cleanFile + fmt.Sprintf(".import-tmp.%d", os.Getpid())
	if err := os.WriteFile(tmpPath, dbBytes, 0o600); err != nil {
		return fmt.Errorf("write temporary imported database: %w", err)
	}
	defer func() { _ = os.Remove(tmpPath) }()

	return s.RestoreBackup(tmpPath)
}

// DBFileSize returns the size in bytes of the on-disk SQLite database file (0 if in-memory or missing).
func (s *SQLiteBackend) DBFileSize() int64 {
	s.mu.Lock()
	cleanFile := cleanDBFilePath(s.dbPath)
	s.mu.Unlock()
	if isMemoryPath(cleanFile) || strings.TrimSpace(cleanFile) == "" {
		return 0
	}
	info, err := os.Stat(cleanFile)
	if err != nil {
		return 0
	}
	var walSize int64
	if walInfo, walErr := os.Stat(cleanFile + "-wal"); walErr == nil {
		walSize = walInfo.Size()
	}
	return info.Size() + walSize
}

// WriteSnapshot checkpoints any active WAL frames into the main SQLite database file
// and streams a consistent copy of the database into w.
func (s *SQLiteBackend) WriteSnapshot(w io.Writer) error {
	if w == nil {
		return errors.New("snapshot writer cannot be nil")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	cleanFile := cleanDBFilePath(s.dbPath)
	if isMemoryPath(cleanFile) || strings.TrimSpace(cleanFile) == "" {
		return errors.New("cannot snapshot an in-memory database")
	}
	if s.db == nil {
		return errors.New("sqlite backend is closed")
	}
	if err := checkpointWALTruncate(s.db); err != nil {
		return fmt.Errorf("checkpoint database for snapshot: %w", err)
	}
	in, err := os.Open(cleanFile)
	if err != nil {
		return fmt.Errorf("open database for snapshot: %w", err)
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return fmt.Errorf("stat database for snapshot: %w", err)
	}
	if info.Size() == 0 {
		return errors.New("database file is empty")
	}
	written, err := io.Copy(w, in)
	if err != nil {
		return fmt.Errorf("stream database snapshot: %w", err)
	}
	if written != info.Size() {
		return fmt.Errorf("incomplete database snapshot: wrote %d of %d bytes", written, info.Size())
	}
	return nil
}

// StartSession creates a new open StreamSession row (ended_at = 0) and returns it with its assigned ID.
func (s *SQLiteBackend) StartSession(ctx context.Context, startedAt time.Time, platform, channel string) (*StreamSession, error) {
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	} else {
		startedAt = startedAt.UTC()
	}

	var plats, chans []string
	if p := strings.ToLower(strings.TrimSpace(platform)); p != "" {
		plats = append(plats, p)
	}
	if ch := strings.TrimSpace(channel); ch != "" {
		chans = append(chans, ch)
	}
	platsBytes, _ := json.Marshal(plats)
	chansBytes, _ := json.Marshal(chans)

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil, errors.New("sqlite backend is closed")
	}

	res, err := s.db.ExecContext(
		ctx,
		`INSERT INTO stream_sessions (started_at, ended_at, platforms_json, channels_json) VALUES (?, 0, ?, ?);`,
		startedAt.UnixMilli(),
		string(platsBytes),
		string(chansBytes),
	)
	if err != nil {
		return nil, fmt.Errorf("insert stream session: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("stream session last insert id: %w", err)
	}

	return &StreamSession{
		ID:        id,
		StartedAt: startedAt,
		Platforms: plats,
		Channels:  chans,
	}, nil
}

// AddSessionPlatform merges a newly live platform and channel into an existing StreamSession.
func (s *SQLiteBackend) AddSessionPlatform(ctx context.Context, sessionID int64, platform, channel string) error {
	if sessionID <= 0 {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return errors.New("sqlite backend is closed")
	}

	var platsJSON, chansJSON string
	err := s.db.QueryRowContext(ctx, `SELECT platforms_json, channels_json FROM stream_sessions WHERE id = ?;`, sessionID).Scan(&platsJSON, &chansJSON)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}

	var plats, chans []string
	_ = json.Unmarshal([]byte(platsJSON), &plats)
	_ = json.Unmarshal([]byte(chansJSON), &chans)

	if p := strings.ToLower(strings.TrimSpace(platform)); p != "" && !slices.Contains(plats, p) {
		plats = append(plats, p)
	}
	if ch := strings.TrimSpace(channel); ch != "" && !slices.Contains(chans, ch) {
		chans = append(chans, ch)
	}

	newPlatsBytes, _ := json.Marshal(plats)
	newChansBytes, _ := json.Marshal(chans)

	_, err = s.db.ExecContext(
		ctx,
		`UPDATE stream_sessions SET platforms_json = ?, channels_json = ? WHERE id = ?;`,
		string(newPlatsBytes),
		string(newChansBytes),
		sessionID,
	)
	return err
}

// ResumeSession reopens a StreamSession (clearing ended_at to 0) and merges platform and channel into it.
func (s *SQLiteBackend) ResumeSession(ctx context.Context, sessionID int64, platform, channel string) error {
	if sessionID <= 0 {
		return nil
	}

	s.mu.Lock()
	if s.db == nil {
		s.mu.Unlock()
		return errors.New("sqlite backend is closed")
	}

	_, err := s.db.ExecContext(ctx, `UPDATE stream_sessions SET ended_at = 0 WHERE id = ?;`, sessionID)
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("resume stream session: %w", err)
	}

	if platform != "" || channel != "" {
		return s.AddSessionPlatform(ctx, sessionID, platform, channel)
	}
	return nil
}

// EndSession marks a StreamSession as ended at endedAt.
func (s *SQLiteBackend) EndSession(ctx context.Context, sessionID int64, endedAt time.Time) error {
	if sessionID <= 0 {
		return nil
	}
	if endedAt.IsZero() {
		endedAt = time.Now().UTC()
	} else {
		endedAt = endedAt.UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return errors.New("sqlite backend is closed")
	}

	var startedMs int64
	if err := s.db.QueryRowContext(ctx, `SELECT started_at FROM stream_sessions WHERE id = ?;`, sessionID).Scan(&startedMs); err == nil {
		endMs := max(endedAt.UnixMilli(), startedMs)
		_, err = s.db.ExecContext(ctx, `UPDATE stream_sessions SET ended_at = ? WHERE id = ?;`, endMs, sessionID)
		return err
	}

	_, err := s.db.ExecContext(ctx, `UPDATE stream_sessions SET ended_at = ? WHERE id = ?;`, endedAt.UnixMilli(), sessionID)
	return err
}

// ListSessions returns the most recent stream sessions ordered newest-first.
func (s *SQLiteBackend) ListSessions(ctx context.Context, limit int) ([]StreamSession, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil, errors.New("sqlite backend is closed")
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, started_at, ended_at, platforms_json, channels_json
		 FROM stream_sessions
		 ORDER BY started_at DESC, id DESC
		 LIMIT ?;`,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list stream sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []StreamSession
	for rows.Next() {
		var (
			sess      StreamSession
			startMs   int64
			endMs     int64
			platsJSON string
			chansJSON string
		)
		if err := rows.Scan(&sess.ID, &startMs, &endMs, &platsJSON, &chansJSON); err != nil {
			return nil, fmt.Errorf("scan stream session: %w", err)
		}
		sess.StartedAt = time.UnixMilli(startMs).UTC()
		if endMs > 0 {
			sess.EndedAt = time.UnixMilli(endMs).UTC()
		}
		if platsJSON != "" && platsJSON != "[]" {
			_ = json.Unmarshal([]byte(platsJSON), &sess.Platforms)
		}
		if chansJSON != "" && chansJSON != "[]" {
			_ = json.Unmarshal([]byte(chansJSON), &sess.Channels)
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// LatestSessionLastActive queries the most recent stream session and the timestamp of its latest log entry.
// If the session has no log entries, its StartedAt timestamp is returned as the fallback activity time.
func (s *SQLiteBackend) LatestSessionLastActive(ctx context.Context) (*StreamSession, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil, time.Time{}, errors.New("sqlite backend is closed")
	}

	row := s.db.QueryRowContext(
		ctx,
		`SELECT id, started_at, ended_at, platforms_json, channels_json
		 FROM stream_sessions
		 ORDER BY started_at DESC, id DESC
		 LIMIT 1;`,
	)

	var (
		sess      StreamSession
		startMs   int64
		endMs     int64
		platsJSON string
		chansJSON string
	)
	if err := row.Scan(&sess.ID, &startMs, &endMs, &platsJSON, &chansJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, time.Time{}, nil
		}
		return nil, time.Time{}, fmt.Errorf("query latest stream session: %w", err)
	}

	sess.StartedAt = time.UnixMilli(startMs).UTC()
	if endMs > 0 {
		sess.EndedAt = time.UnixMilli(endMs).UTC()
	}
	if platsJSON != "" && platsJSON != "[]" {
		_ = json.Unmarshal([]byte(platsJSON), &sess.Platforms)
	}
	if chansJSON != "" && chansJSON != "[]" {
		_ = json.Unmarshal([]byte(chansJSON), &sess.Channels)
	}

	var maxCreated sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(created_at) FROM event_logs WHERE session_id = ?;`, sess.ID).Scan(&maxCreated)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return &sess, sess.StartedAt, fmt.Errorf("query max created_at for session %d: %w", sess.ID, err)
	}

	if maxCreated.Valid && maxCreated.Int64 > 0 {
		return &sess, time.UnixMilli(maxCreated.Int64).UTC(), nil
	}

	return &sess, sess.StartedAt, nil
}

// Append inserts or replaces an Entry in the SQLite event_logs table.
func (s *SQLiteBackend) Append(ctx context.Context, entry *Entry) error {
	if entry == nil {
		return errors.New("cannot append nil entry")
	}
	if strings.TrimSpace(entry.ID) == "" {
		return errors.New("entry ID is required")
	}

	now := time.Now().UTC()
	createdAt := entry.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := entry.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = createdAt
	}

	rolesBytes, err := json.Marshal(entry.Roles)
	if err != nil || len(entry.Roles) == 0 {
		rolesBytes = []byte("[]")
	}

	emotesBytes, err := json.Marshal(entry.Emotes)
	if err != nil || len(entry.Emotes) == 0 {
		emotesBytes = []byte("[]")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return errors.New("sqlite backend is closed")
	}

	const q = `
INSERT INTO event_logs (
	id, session_id, created_at, updated_at, platform, channel, stream_id, stream_title, stream_orientation, kind, is_paid_event, is_action,
	user_id, user_name, display_name, avatar_url, user_color, roles_json,
	raw_text, emotes_json, translated_text, source_lang, spoken_text, voice_id, speed,
	amount, unit_amount, currency, item_name, sub_tier, recipient, reward_id, reward_title,
	months, count,
	passed_filters, spoken, outcome, outcome_detail
) VALUES (
	?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?, ?, ?, ?,
	?, ?,
	?, ?, ?, ?
)
ON CONFLICT(id) DO UPDATE SET
	session_id         = CASE WHEN excluded.session_id > 0 THEN excluded.session_id ELSE event_logs.session_id END,
	updated_at         = excluded.updated_at,
	stream_id          = CASE WHEN excluded.stream_id != '' THEN excluded.stream_id ELSE event_logs.stream_id END,
	stream_title       = CASE WHEN excluded.stream_title != '' THEN excluded.stream_title ELSE event_logs.stream_title END,
	stream_orientation = CASE WHEN excluded.stream_orientation != '' THEN excluded.stream_orientation ELSE event_logs.stream_orientation END,
	avatar_url         = CASE WHEN excluded.avatar_url != '' THEN excluded.avatar_url ELSE event_logs.avatar_url END,
	user_color         = CASE WHEN excluded.user_color != '' THEN excluded.user_color ELSE event_logs.user_color END,
	emotes_json        = CASE WHEN excluded.emotes_json != '[]' THEN excluded.emotes_json ELSE event_logs.emotes_json END,
	translated_text    = CASE WHEN excluded.translated_text != '' THEN excluded.translated_text ELSE event_logs.translated_text END,
	source_lang        = CASE WHEN excluded.source_lang != '' THEN excluded.source_lang ELSE event_logs.source_lang END,
	spoken_text        = CASE WHEN excluded.spoken_text != '' THEN excluded.spoken_text ELSE event_logs.spoken_text END,
	voice_id           = CASE WHEN excluded.voice_id != '' THEN excluded.voice_id ELSE event_logs.voice_id END,
	speed              = CASE WHEN excluded.speed > 0 THEN excluded.speed ELSE event_logs.speed END,
	passed_filters     = CASE WHEN event_logs.outcome = 'dropped_moderation' THEN event_logs.passed_filters ELSE excluded.passed_filters END,
	spoken             = CASE WHEN event_logs.outcome = 'dropped_moderation' THEN event_logs.spoken ELSE excluded.spoken END,
	outcome            = CASE WHEN event_logs.outcome = 'dropped_moderation' THEN event_logs.outcome ELSE excluded.outcome END,
	outcome_detail     = CASE WHEN event_logs.outcome = 'dropped_moderation' THEN event_logs.outcome_detail ELSE excluded.outcome_detail END;
`

	_, err = s.db.ExecContext(
		ctx,
		q,
		entry.ID,
		entry.SessionID,
		createdAt.UTC().UnixMilli(),
		updatedAt.UTC().UnixMilli(),
		strings.ToLower(strings.TrimSpace(entry.Platform)),
		strings.TrimSpace(entry.Channel),
		strings.TrimSpace(entry.StreamID),
		strings.TrimSpace(entry.StreamTitle),
		strings.TrimSpace(entry.StreamOrientation),
		strings.TrimSpace(entry.Kind),
		boolToInt(entry.IsPaidOrEvent),
		boolToInt(entry.IsAction),
		strings.TrimSpace(entry.UserID),
		strings.TrimSpace(entry.UserName),
		strings.TrimSpace(entry.DisplayName),
		strings.TrimSpace(entry.AvatarURL),
		strings.TrimSpace(entry.UserColor),
		string(rolesBytes),
		entry.RawText,
		string(emotesBytes),
		entry.TranslatedText,
		entry.SourceLang,
		entry.SpokenText,
		entry.VoiceID,
		entry.Speed,
		entry.Amount,
		entry.UnitAmount,
		entry.Currency,
		entry.ItemName,
		entry.SubTier,
		entry.Recipient,
		entry.RewardID,
		entry.RewardTitle,
		entry.Months,
		entry.Count,
		boolToInt(entry.PassedFilters),
		boolToInt(entry.Spoken),
		string(entry.Outcome),
		entry.OutcomeDetail,
	)
	if err != nil {
		return fmt.Errorf("insert event log: %w", err)
	}
	return nil
}

// UpdateOutcome updates the spoken state, outcome, detail, and effective playback speed for an event.
func (s *SQLiteBackend) UpdateOutcome(ctx context.Context, id string, update OutcomeUpdate) error {
	_, err := s.updateOutcomeGuarded(ctx, id, update)
	return err
}

func (s *SQLiteBackend) updateOutcomeGuarded(ctx context.Context, id string, update OutcomeUpdate) (guarded bool, err error) {
	if strings.TrimSpace(id) == "" {
		return false, nil
	}
	updatedAt := update.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return false, errors.New("sqlite backend is closed")
	}

	setClause := "spoken = ?, outcome = ?, outcome_detail = ?, updated_at = ?"
	args := []any{boolToInt(update.Spoken), string(update.Outcome), update.OutcomeDetail, updatedAt.UTC().UnixMilli()}
	if update.Speed > 0 {
		setClause += ", speed = ?"
		args = append(args, update.Speed)
	}
	args = append(args, id, string(OutcomeDroppedModeration))
	q := `UPDATE event_logs SET ` + setClause + ` WHERE id = ? AND outcome != ?;`
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		return false, nil
	}
	var one int
	if scanErr := s.db.QueryRowContext(ctx, `SELECT 1 FROM event_logs WHERE id = ? AND outcome = ? LIMIT 1;`, id, string(OutcomeDroppedModeration)).Scan(&one); scanErr == nil {
		return true, nil
	}
	return false, nil
}

// IsModerated reports whether any of the given event IDs is durably stored with outcome dropped_moderation.
func (s *SQLiteBackend) IsModerated(ctx context.Context, ids ...string) bool {
	cleaned := make([]string, 0, len(ids))
	for _, id := range ids {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(cleaned)), ",")
	args := make([]any, 0, 1+len(cleaned))
	args = append(args, string(OutcomeDroppedModeration))
	for _, id := range cleaned {
		args = append(args, id)
	}
	var one int
	q := `SELECT 1 FROM event_logs WHERE outcome = ? AND id IN (` + placeholders + `) LIMIT 1;`
	return s.db.QueryRowContext(ctx, q, args...).Scan(&one) == nil
}

func (s *SQLiteBackend) markModerated(ctx context.Context, sessionID int64, since, until time.Time, platform, detail, extraWhere string, extraArgs []any, updatedAt time.Time) (int64, error) {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		return 0, nil
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	// Split session_id > 0 with a pre-stream since floor into two index-friendly statements
	// so SQLite can seek idx_event_logs_session_id instead of falling back to an OR scan.
	type scopeClause struct {
		sql  string
		args []any
	}
	var scopes []scopeClause
	switch {
	case sessionID > 0 && !since.IsZero():
		scopes = []scopeClause{
			{sql: ` AND session_id = ?`, args: []any{sessionID}},
			{sql: ` AND session_id = 0 AND created_at >= ?`, args: []any{since.UTC().UnixMilli()}},
		}
	case sessionID > 0:
		scopes = []scopeClause{{sql: ` AND session_id = ?`, args: []any{sessionID}}}
	case !since.IsZero():
		scopes = []scopeClause{{sql: ` AND session_id = 0 AND created_at >= ?`, args: []any{since.UTC().UnixMilli()}}}
	default:
		return 0, nil
	}

	baseArgs := make([]any, 0, 6+len(extraArgs))
	baseArgs = append(baseArgs,
		string(OutcomeDroppedModeration),
		detail,
		updatedAt.UTC().UnixMilli(),
		plat,
		string(OutcomeDroppedModeration),
		string(OutcomeModerationEvent),
	)
	baseArgs = append(baseArgs, extraArgs...)
	baseQ := `
UPDATE event_logs
SET spoken = 0, outcome = ?, outcome_detail = ?, updated_at = ?
WHERE LOWER(TRIM(platform)) = ?
  AND LOWER(TRIM(kind)) = 'message'
  AND outcome NOT IN (?, ?)` + extraWhere

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("sqlite backend is closed")
	}
	execCtx := func(query string, args ...any) (sql.Result, error) {
		return s.db.ExecContext(ctx, query, args...)
	}
	var tx *sql.Tx
	if len(scopes) > 1 {
		var err error
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			return 0, err
		}
		defer func() { _ = tx.Rollback() }()
		execCtx = func(query string, args ...any) (sql.Result, error) {
			return tx.ExecContext(ctx, query, args...)
		}
	}
	var total int64
	for _, sc := range scopes {
		q := baseQ + sc.sql
		args := append(append([]any(nil), baseArgs...), sc.args...)
		if !until.IsZero() {
			q += ` AND created_at <= ?`
			args = append(args, until.UTC().UnixMilli())
		}
		res, err := execCtx(q, args...)
		if err != nil {
			return 0, err
		}
		affected, _ := res.RowsAffected()
		total += affected
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return 0, err
		}
	}
	return total, nil
}

// MarkUserModerated marks chat messages from the given user on platform (scoped to sessionID/since and optional until)
// as dropped_moderation atomically and returns the affected row count.
// Refuses unscoped updates when both sessionID <= 0 and since is zero.
func (s *SQLiteBackend) MarkUserModerated(ctx context.Context, sessionID int64, since, until time.Time, platform, userID, userName, detail string, updatedAt time.Time) (int64, error) {
	cleanID := strings.TrimSpace(userID)
	cleanName := strings.ToLower(strings.TrimLeft(strings.TrimSpace(userName), "@"))
	if cleanID == "" && cleanName == "" {
		return 0, nil
	}
	var (
		extraWhere string
		extraArgs  []any
	)
	switch {
	case cleanID != "" && cleanName != "":
		extraWhere = ` AND ((TRIM(user_id) != '' AND TRIM(user_id) = ?) OR (TRIM(user_id) = '' AND LOWER(LTRIM(TRIM(user_name), '@')) = ?))`
		extraArgs = []any{cleanID, cleanName}
	case cleanID != "":
		extraWhere = ` AND TRIM(user_id) = ?`
		extraArgs = []any{cleanID}
	default:
		extraWhere = ` AND LOWER(LTRIM(TRIM(user_name), '@')) = ?`
		extraArgs = []any{cleanName}
	}
	return s.markModerated(ctx, sessionID, since, until, platform, detail, extraWhere, extraArgs, updatedAt)
}

// MarkPlatformModerated marks all chat messages on platform (scoped to sessionID/since and optional until)
// as dropped_moderation atomically and returns the affected row count.
// Refuses unscoped updates when both sessionID <= 0 and since is zero.
func (s *SQLiteBackend) MarkPlatformModerated(ctx context.Context, sessionID int64, since, until time.Time, platform, detail string, updatedAt time.Time) (int64, error) {
	return s.markModerated(ctx, sessionID, since, until, platform, detail, "", nil, updatedAt)
}

// UpdateContent updates raw_text, translated_text, source_lang, outcome_detail, and updated_at in place.
func (s *SQLiteBackend) UpdateContent(ctx context.Context, id string, update ContentUpdate) error {
	if strings.TrimSpace(id) == "" {
		return nil
	}
	updatedAt := update.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return errors.New("sqlite backend is closed")
	}

	const q = `
UPDATE event_logs
SET raw_text = ?, translated_text = ?, source_lang = ?, outcome_detail = ?, updated_at = ?
WHERE id = ?;
`
	res, err := s.db.ExecContext(ctx, q, update.RawText, update.TranslatedText, update.SourceLang, update.OutcomeDetail, updatedAt.UTC().UnixMilli(), id)
	if err != nil {
		return err
	}
	if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
		return ErrEntryNotFound
	}
	return nil
}

const eventLogSelectColumns = `
	id, session_id, created_at, updated_at, platform, channel, stream_id, stream_title, stream_orientation, kind, is_paid_event, is_action,
	user_id, user_name, display_name, avatar_url, user_color, roles_json,
	raw_text, emotes_json, translated_text, source_lang, spoken_text, voice_id, speed,
	amount, unit_amount, currency, item_name, sub_tier, recipient, reward_id, reward_title,
	months, count,
	passed_filters, spoken, outcome, outcome_detail`

func scanEventLogRow(scanner interface{ Scan(...any) error }) (Entry, error) {
	var (
		e           Entry
		createdMs   int64
		updatedMs   int64
		isPaidInt   int
		isActionInt int
		rolesJSON   string
		emotesJSON  string
		passedInt   int
		spokenInt   int
		outcomeStr  string
		speedFloat  float64
	)
	if err := scanner.Scan(
		&e.ID,
		&e.SessionID,
		&createdMs,
		&updatedMs,
		&e.Platform,
		&e.Channel,
		&e.StreamID,
		&e.StreamTitle,
		&e.StreamOrientation,
		&e.Kind,
		&isPaidInt,
		&isActionInt,
		&e.UserID,
		&e.UserName,
		&e.DisplayName,
		&e.AvatarURL,
		&e.UserColor,
		&rolesJSON,
		&e.RawText,
		&emotesJSON,
		&e.TranslatedText,
		&e.SourceLang,
		&e.SpokenText,
		&e.VoiceID,
		&speedFloat,
		&e.Amount,
		&e.UnitAmount,
		&e.Currency,
		&e.ItemName,
		&e.SubTier,
		&e.Recipient,
		&e.RewardID,
		&e.RewardTitle,
		&e.Months,
		&e.Count,
		&passedInt,
		&spokenInt,
		&outcomeStr,
		&e.OutcomeDetail,
	); err != nil {
		return Entry{}, err
	}

	e.CreatedAt = time.UnixMilli(createdMs).UTC()
	e.UpdatedAt = time.UnixMilli(updatedMs).UTC()
	e.IsPaidOrEvent = isPaidInt != 0
	e.IsAction = isActionInt != 0
	e.PassedFilters = passedInt != 0
	e.Spoken = spokenInt != 0
	e.Speed = float32(speedFloat)
	e.Outcome = EventOutcome(outcomeStr)
	if rolesJSON != "" && rolesJSON != "[]" {
		_ = json.Unmarshal([]byte(rolesJSON), &e.Roles)
	}
	if emotesJSON != "" && emotesJSON != "[]" {
		_ = json.Unmarshal([]byte(emotesJSON), &e.Emotes)
	}
	return e, nil
}

// GetEntry returns a single event log entry by ID, or ErrEntryNotFound if absent.
func (s *SQLiteBackend) GetEntry(ctx context.Context, id string) (*Entry, error) {
	if strings.TrimSpace(id) == "" {
		return nil, ErrEntryNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil, errors.New("sqlite backend is closed")
	}
	const q = `SELECT` + eventLogSelectColumns + ` FROM event_logs WHERE id = ? LIMIT 1;`
	e, err := scanEventLogRow(s.db.QueryRowContext(ctx, q, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrEntryNotFound
		}
		return nil, fmt.Errorf("get event log entry %q: %w", id, err)
	}
	return &e, nil
}

func buildWhereClause(filter QueryFilter) (string, []any) {
	var whereClauses []string
	var args []any

	// 1. Dynamic created_at retention enforcement on read
	chatCutoff, eventCutoff := filter.Retention.Cutoffs()
	switch {
	case !chatCutoff.IsZero() && !eventCutoff.IsZero():
		if filter.Retention.ChatRetentionDays == filter.Retention.EventRetentionDays {
			whereClauses = append(whereClauses, "created_at >= ?")
			args = append(args, chatCutoff.UnixMilli())
		} else {
			whereClauses = append(whereClauses, "created_at >= ?")
			args = append(args, min(chatCutoff.UnixMilli(), eventCutoff.UnixMilli()))
			whereClauses = append(whereClauses, "((is_paid_event = 0 AND created_at >= ?) OR (is_paid_event = 1 AND created_at >= ?))")
			args = append(args, chatCutoff.UnixMilli(), eventCutoff.UnixMilli())
		}
	case !chatCutoff.IsZero():
		whereClauses = append(whereClauses, "(is_paid_event = 1 OR created_at >= ?)")
		args = append(args, chatCutoff.UnixMilli())
	case !eventCutoff.IsZero():
		whereClauses = append(whereClauses, "(is_paid_event = 0 OR created_at >= ?)")
		args = append(args, eventCutoff.UnixMilli())
	}

	// 2. Stream session filter (supports single SessionID or multiple SessionIDs)
	var sessionIDs []int64
	if filter.SessionID > 0 {
		sessionIDs = append(sessionIDs, filter.SessionID)
	}
	for _, sid := range filter.SessionIDs {
		if sid > 0 && !slices.Contains(sessionIDs, sid) {
			sessionIDs = append(sessionIDs, sid)
		}
	}
	if len(sessionIDs) == 1 {
		whereClauses = append(whereClauses, "session_id = ?")
		args = append(args, sessionIDs[0])
	} else if len(sessionIDs) > 1 {
		placeholders := make([]string, len(sessionIDs))
		for i, sid := range sessionIDs {
			placeholders[i] = "?"
			args = append(args, sid)
		}
		whereClauses = append(whereClauses, fmt.Sprintf("session_id IN (%s)", strings.Join(placeholders, ",")))
	}

	// 3. Date range filter
	if filter.From != nil && !filter.From.IsZero() {
		whereClauses = append(whereClauses, "created_at >= ?")
		args = append(args, filter.From.UTC().UnixMilli())
	}
	if filter.To != nil && !filter.To.IsZero() {
		whereClauses = append(whereClauses, "created_at <= ?")
		args = append(args, filter.To.UTC().UnixMilli())
	}

	// 4. Platform & Channel filters
	kfLower := strings.ToLower(strings.TrimSpace(filter.KindFilter))
	allowSTT := filter.ShowSTT || kfLower == "stt"
	if plat := strings.ToLower(strings.TrimSpace(filter.Platform)); plat != "" && plat != "all" && plat != "all platforms" {
		if allowSTT {
			whereClauses = append(whereClauses, "(LOWER(TRIM(platform)) = ? OR kind = 'stt')")
		} else {
			whereClauses = append(whereClauses, "LOWER(TRIM(platform)) = ?")
		}
		args = append(args, plat)
	}
	if ch := strings.TrimSpace(filter.Channel); ch != "" && !strings.EqualFold(ch, "all") {
		whereClauses = append(whereClauses, "LOWER(channel) = LOWER(?)")
		args = append(args, ch)
	}

	// 5. Event Kind filter
	switch kfLower {
	case "", "all":
		if !filter.ShowSTT {
			whereClauses = append(whereClauses, "kind != 'stt'")
		}
	case "chat", "message":
		if filter.ShowSTT {
			whereClauses = append(whereClauses, "kind IN ('message', 'stt')")
		} else {
			whereClauses = append(whereClauses, "kind = 'message'")
		}
	case "alerts":
		whereClauses = append(whereClauses, "kind NOT IN ('message', 'moderation', 'stt')")
	case "follow":
		whereClauses = append(whereClauses, "kind = 'follow'")
	case "sub":
		whereClauses = append(whereClauses, "kind IN ('sub', 'resub', 'gift_sub', 'gift_redemption', 'sub_upgrade', 'membership', 'gift_membership')")
	case "cheer":
		whereClauses = append(whereClauses, "kind IN ('cheer', 'bits_badge_tier', 'gift', 'super_chat', 'super_sticker', 'superchat', 'supersticker', 'charity_donation')")
	case "raid":
		whereClauses = append(whereClauses, "kind = 'raid'")
	case "redemption":
		whereClauses = append(whereClauses, "kind = 'redemption'")
	case "moderation":
		whereClauses = append(whereClauses, "kind = 'moderation'")
	case "stt":
		whereClauses = append(whereClauses, "kind = 'stt'")
	default:
		whereClauses = append(whereClauses, "LOWER(kind) = LOWER(?)")
		args = append(args, strings.TrimSpace(filter.KindFilter))
	}

	// 6 & 7. User / UserID and Message text substring filters (accelerated via FTS5 trigram index for >= 3 runes)
	uq := strings.TrimSpace(filter.UserQuery)
	tq := strings.TrimSpace(filter.TextQuery)
	userFTS, hasUserFTS := ftsTrigramColumnExpr("user_id user_name display_name", uq)
	textFTS, hasTextFTS := ftsTrigramColumnExpr("raw_text translated_text spoken_text item_name reward_title recipient", tq)
	switch {
	case hasUserFTS && hasTextFTS:
		whereClauses = append(whereClauses, "rowid IN (SELECT rowid FROM event_logs_fts WHERE event_logs_fts MATCH ?)")
		args = append(args, fmt.Sprintf("(%s) AND (%s)", userFTS, textFTS))
	case hasUserFTS:
		whereClauses = append(whereClauses, "rowid IN (SELECT rowid FROM event_logs_fts WHERE event_logs_fts MATCH ?)")
		args = append(args, userFTS)
	case hasTextFTS:
		whereClauses = append(whereClauses, "rowid IN (SELECT rowid FROM event_logs_fts WHERE event_logs_fts MATCH ?)")
		args = append(args, textFTS)
	}

	if uq != "" && !hasUserFTS {
		likePat := "%" + escapeSQLLike(strings.ToLower(uq)) + "%"
		whereClauses = append(whereClauses, `(LOWER(user_id) LIKE ? ESCAPE '\' OR LOWER(user_name) LIKE ? ESCAPE '\' OR LOWER(display_name) LIKE ? ESCAPE '\')`)
		args = append(args, likePat, likePat, likePat)
	}

	if tq != "" && !hasTextFTS {
		likePat := "%" + escapeSQLLike(strings.ToLower(tq)) + "%"
		whereClauses = append(whereClauses, `(LOWER(raw_text) LIKE ? ESCAPE '\' OR LOWER(translated_text) LIKE ? ESCAPE '\' OR LOWER(spoken_text) LIKE ? ESCAPE '\' OR LOWER(item_name) LIKE ? ESCAPE '\' OR LOWER(reward_title) LIKE ? ESCAPE '\' OR LOWER(recipient) LIKE ? ESCAPE '\')`)
		args = append(args, likePat, likePat, likePat, likePat, likePat, likePat)
	}

	// 8. Outcome / Spoken mode filter
	if filter.Outcome != "" {
		whereClauses = append(whereClauses, "outcome = ?")
		args = append(args, string(filter.Outcome))
	} else {
		switch filter.OutcomeMode {
		case FilterOutcomeSpokenOnly:
			whereClauses = append(whereClauses, "spoken = 1")
		case FilterOutcomePassedFilters:
			whereClauses = append(whereClauses, "passed_filters = 1")
		case FilterOutcomeDroppedQueue:
			whereClauses = append(whereClauses, "(passed_filters = 1 AND spoken = 0 AND outcome != ?)")
			args = append(args, string(OutcomeQueued))
		case FilterOutcomeFilteredOut:
			whereClauses = append(whereClauses, "(passed_filters = 0 AND outcome != ? AND outcome != ?)")
			args = append(args, string(OutcomeModerationEvent), string(OutcomeSTT))
		case FilterOutcomeModeration:
			whereClauses = append(whereClauses, "(outcome = ? OR outcome = ?)")
			args = append(args, string(OutcomeModerationEvent), string(OutcomeDroppedModeration))
		}
	}

	// 9. Exclude held, moderated, and moderation action rows (used by OBS Chat Overlay)
	if filter.ExcludeModerated {
		whereClauses = append(whereClauses, "(outcome NOT IN (?, ?, ?) AND LOWER(TRIM(kind)) != 'moderation')")
		args = append(args, string(OutcomeHeldForReview), string(OutcomeDroppedModeration), string(OutcomeModerationEvent))
	}

	// 10. Hide Bots filter (excludes dropped_bot outcome, bot role tag, and configured known/custom/ignored bots)
	if filter.HideBots && filter.Outcome != OutcomeDroppedBot {
		whereClauses = append(whereClauses, "(outcome != ? AND LOWER(roles_json) NOT LIKE ?)")
		args = append(args, string(OutcomeDroppedBot), `%"bot"%`)

		if len(filter.ExcludedUsers) > 0 {
			var globalUsers []string
			platUsers := make(map[string][]string)
			for _, u := range filter.ExcludedUsers {
				uRaw := strings.ToLower(strings.TrimSpace(u))
				if plat, name, hasColon := strings.Cut(uRaw, ":"); hasColon {
					plat = strings.TrimSpace(plat)
					name = strings.TrimPrefix(strings.TrimSpace(name), "@")
					if name == "" {
						continue
					}
					if plat == "" || plat == "all" || plat == "*" {
						globalUsers = append(globalUsers, name)
					} else {
						platUsers[plat] = append(platUsers[plat], name)
					}
					continue
				}
				uClean := strings.TrimPrefix(uRaw, "@")
				if uClean != "" {
					globalUsers = append(globalUsers, uClean)
				}
			}
			if len(globalUsers) > 0 {
				placeholders := make([]string, len(globalUsers))
				userArgs := make([]any, len(globalUsers))
				for i, u := range globalUsers {
					placeholders[i] = "?"
					userArgs[i] = u
				}
				inList := strings.Join(placeholders, ",")
				whereClauses = append(whereClauses, fmt.Sprintf("(LOWER(LTRIM(user_name, '@')) NOT IN (%s) AND LOWER(LTRIM(user_id, '@')) NOT IN (%s))", inList, inList))
				args = append(args, userArgs...)
				args = append(args, userArgs...)
			}
			if len(platUsers) > 0 {
				plats := make([]string, 0, len(platUsers))
				for p := range platUsers {
					plats = append(plats, p)
				}
				slices.Sort(plats)
				for _, p := range plats {
					users := platUsers[p]
					placeholders := make([]string, len(users))
					userArgs := make([]any, len(users))
					for i, u := range users {
						placeholders[i] = "?"
						userArgs[i] = u
					}
					inList := strings.Join(placeholders, ",")
					whereClauses = append(whereClauses, fmt.Sprintf("(LOWER(platform) != ? OR (LOWER(LTRIM(user_name, '@')) NOT IN (%s) AND LOWER(LTRIM(user_id, '@')) NOT IN (%s)))", inList, inList))
					args = append(args, p)
					args = append(args, userArgs...)
					args = append(args, userArgs...)
				}
			}
		}
	}

	whereSQL := ""
	if len(whereClauses) > 0 {
		whereSQL = " WHERE " + strings.Join(whereClauses, " AND ")
	}
	return whereSQL, args
}

func escapeSQLLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// ftsTrigramColumnExpr formats an FTS5 column-filter phrase query for the trigram tokenizer
// when rawQuery contains at least 3 runes.
func ftsTrigramColumnExpr(cols, rawQuery string) (string, bool) {
	if utf8.RuneCountInString(rawQuery) < 3 {
		return "", false
	}
	escaped := strings.ReplaceAll(rawQuery, `"`, `""`)
	return fmt.Sprintf(`{%s} : "%s"`, cols, escaped), true
}

func isSummaryEmptyForKindFilter(kindFilter string) bool {
	switch strings.ToLower(strings.TrimSpace(kindFilter)) {
	case "chat", "message", "moderation", "stt":
		return true
	default:
		return false
	}
}

// Summarize computes aggregated stream event and monetization metrics across all rows matching filter.
func (s *SQLiteBackend) Summarize(ctx context.Context, filter QueryFilter) (*QuerySummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil, errors.New("sqlite backend is closed")
	}

	if isSummaryEmptyForKindFilter(filter.KindFilter) {
		return &QuerySummary{}, nil
	}

	whereSQL, args := buildWhereClause(filter)
	sum, err := s.computeSummaryLocked(ctx, whereSQL, args)
	if err != nil {
		return nil, err
	}
	return &sum, nil
}

func (s *SQLiteBackend) computeSummaryLocked(ctx context.Context, whereSQL string, args []any) (QuerySummary, error) {
	var summary QuerySummary

	extraCond := "kind NOT IN ('message', 'moderation', 'stt') AND kind != ''"
	fullWhere := " WHERE " + extraCond
	if whereSQL != "" {
		fullWhere = whereSQL + " AND " + extraCond
	}

	q := `
SELECT
	LOWER(kind),
	LOWER(platform),
	UPPER(TRIM(currency)),
	COUNT(*),
	COALESCE(SUM(amount), 0),
	COALESCE(SUM(CASE WHEN count > 0 THEN count ELSE 1 END), 0)
FROM event_logs` + fullWhere + `
GROUP BY LOWER(kind), LOWER(platform), UPPER(TRIM(currency));`

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return summary, fmt.Errorf("summarize event logs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			kind      string
			platform  string
			currency  string
			rowCount  int
			sumAmount float64
			sumCount  int
		)
		if err := rows.Scan(&kind, &platform, &currency, &rowCount, &sumAmount, &sumCount); err != nil {
			return summary, fmt.Errorf("scan summary row: %w", err)
		}

		accumulateSummaryRow(&summary, kind, platform, currency, rowCount, sumAmount, sumCount)
	}
	return summary, rows.Err()
}

func accumulateSummaryRow(summary *QuerySummary, kind, platform, currency string, rowCount int, sumAmount float64, sumCount int) {
	if summary != nil {
		summary.AccumulateRow(kind, platform, currency, rowCount, sumAmount, sumCount)
	}
}

func summarizeEntriesInMemory(entries []Entry) QuerySummary {
	var summary QuerySummary
	for i := range entries {
		summary.AddEntry(entries[i])
	}
	return summary
}

func hasFTSFilter(filter QueryFilter) bool {
	_, uOK := ftsTrigramColumnExpr("user_id user_name display_name", strings.TrimSpace(filter.UserQuery))
	if uOK {
		return true
	}
	_, tOK := ftsTrigramColumnExpr("raw_text translated_text spoken_text item_name reward_title recipient", strings.TrimSpace(filter.TextQuery))
	return tOK
}

// Query searches event_logs with session, date range, platform, channel, user, text, outcome, and dynamic retention filters.
func (s *SQLiteBackend) Query(ctx context.Context, filter QueryFilter) (*QueryResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil, errors.New("sqlite backend is closed")
	}

	whereSQL, args := buildWhereClause(filter)

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultQueryLimit
	} else if limit > maxQueryLimit {
		limit = maxQueryLimit
	}
	offset := max(filter.Offset, 0)

	// When FTS5 is active, use +created_at DESC so SQLite's query planner drives the lookup
	// from the FTS5 rowid set instead of scanning idx_event_logs_created_at across the whole table.
	orderByClause := "ORDER BY created_at DESC, id DESC"
	if hasFTSFilter(filter) {
		orderByClause = "ORDER BY +created_at DESC, id DESC"
	}

	querySQL := `SELECT` + eventLogSelectColumns + `
FROM event_logs` + whereSQL + "\n" + orderByClause + `
LIMIT ? OFFSET ?;`

	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.QueryContext(ctx, querySQL, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("query event logs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	entries := make([]Entry, 0)
	for rows.Next() {
		e, err := scanEventLogRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan event log row: %w", err)
		}
		entries = append(entries, e)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate event log rows: %w", err)
	}

	var totalCount int
	var summary QuerySummary

	switch {
	case offset == 0 && len(entries) < limit:
		// All matching rows fit in this single page: no extra COUNT(*) or GROUP BY SQL query needed.
		totalCount = len(entries)
		if !filter.SkipSummary && !isSummaryEmptyForKindFilter(filter.KindFilter) && totalCount > 0 {
			summary = summarizeEntriesInMemory(entries)
		}
	case offset > 0 && len(entries) > 0 && len(entries) < limit:
		// Partial final page: exact total count is known without a COUNT(*) query.
		totalCount = offset + len(entries)
		if !filter.SkipSummary && !isSummaryEmptyForKindFilter(filter.KindFilter) {
			sum, err := s.computeSummaryLocked(ctx, whereSQL, args)
			if err != nil {
				return nil, err
			}
			summary = sum
		}
	default:
		countSQL := "SELECT COUNT(*) FROM event_logs" + whereSQL
		if err := s.db.QueryRowContext(ctx, countSQL, args...).Scan(&totalCount); err != nil {
			return nil, fmt.Errorf("count event logs: %w", err)
		}
		if !filter.SkipSummary && !isSummaryEmptyForKindFilter(filter.KindFilter) && totalCount > 0 {
			sum, err := s.computeSummaryLocked(ctx, whereSQL, args)
			if err != nil {
				return nil, err
			}
			summary = sum
		}
	}

	return &QueryResult{
		Entries:    entries,
		TotalCount: totalCount,
		Summary:    summary,
	}, nil
}

// DistinctChannels returns sorted non-empty channel names stored in event_logs, optionally scoped by platform.
func (s *SQLiteBackend) DistinctChannels(ctx context.Context, platform string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil, errors.New("sqlite backend is closed")
	}

	plat := strings.ToLower(strings.TrimSpace(platform))
	var rows *sql.Rows
	var err error
	if plat != "" && plat != "all" && plat != "all platforms" {
		rows, err = s.db.QueryContext(ctx, `SELECT DISTINCT channel FROM event_logs WHERE channel != '' AND LOWER(TRIM(platform)) = ? ORDER BY channel ASC;`, plat)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT DISTINCT channel FROM event_logs WHERE channel != '' ORDER BY channel ASC;`)
	}
	if err != nil {
		return nil, fmt.Errorf("query distinct channels: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var channels []string
	for rows.Next() {
		var ch string
		if err := rows.Scan(&ch); err != nil {
			return nil, err
		}
		if ch != "" {
			channels = append(channels, ch)
		}
	}
	return channels, rows.Err()
}

// Prune deletes rows older than the dynamic created_at cutoffs defined by policy
// and reclaims free database pages via PRAGMA incremental_vacuum.
func (s *SQLiteBackend) Prune(ctx context.Context, policy RetentionPolicy) (int64, error) {
	chatCutoff, eventCutoff := policy.Cutoffs()
	if chatCutoff.IsZero() && eventCutoff.IsZero() {
		return 0, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return 0, errors.New("sqlite backend is closed")
	}

	var totalDeleted int64

	if !chatCutoff.IsZero() {
		res, err := s.db.ExecContext(ctx, `DELETE FROM event_logs WHERE is_paid_event = 0 AND created_at < ?;`, chatCutoff.UnixMilli())
		if err != nil {
			return totalDeleted, fmt.Errorf("prune expired chat logs: %w", err)
		}
		n, _ := res.RowsAffected()
		totalDeleted += n
	}

	if !eventCutoff.IsZero() {
		res, err := s.db.ExecContext(ctx, `DELETE FROM event_logs WHERE is_paid_event = 1 AND created_at < ?;`, eventCutoff.UnixMilli())
		if err != nil {
			return totalDeleted, fmt.Errorf("prune expired event logs: %w", err)
		}
		n, _ := res.RowsAffected()
		totalDeleted += n
	}

	if totalDeleted > 0 {
		_, _ = s.db.ExecContext(ctx, `PRAGMA incremental_vacuum(500);`)
	}

	return totalDeleted, nil
}

// Close closes the underlying SQLite database connection.
func (s *SQLiteBackend) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
