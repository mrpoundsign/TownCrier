package bot

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite" // Register pure-Go SQLite driver

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// VarEntry represents a persisted or ephemeral global bot variable.
type VarEntry struct {
	Key       string `json:"key"`
	Kind      string `json:"kind"` // "string", "int", "float", "bool"
	Value     string `json:"value"`
	UpdatedAt int64  `json:"updated_at"`
}

// UserVarEntry represents a per-user persisted bot variable.
type UserVarEntry struct {
	Platform  string `json:"platform"`
	UserID    string `json:"user_id"`
	Key       string `json:"key"`
	Kind      string `json:"kind"`
	Value     string `json:"value"`
	UpdatedAt int64  `json:"updated_at"`
}

// GroupMember represents a viewer belonging to a named bot permission group.
type GroupMember struct {
	GroupName string `json:"group_name"`
	Platform  string `json:"platform"`
	UserID    string `json:"user_id"`
	UserName  string `json:"user_name"`
}

// QuoteEntry represents a persisted stream quote stored in bot_state.db.
type QuoteEntry struct {
	ID        int    `json:"id"`
	Platform  string `json:"platform"`
	UserID    string `json:"user_id"`
	UserName  string `json:"user_name"`
	GameName  string `json:"game_name"`
	Quote     string `json:"quote"`
	Timestamp int64  `json:"timestamp"`
}

// RewardUserCounter tracks per-user redemption counts for a channel point reward.
type RewardUserCounter struct {
	UserID       string `json:"user_id"`
	UserLogin    string `json:"user_login"`
	UserName     string `json:"user_name"`
	Count        int    `json:"count"`
	LastRedeemed int64  `json:"last_redeemed"`
}

// GlobalVarChange describes a mutation to a persistent or ephemeral global variable.
type GlobalVarChange struct {
	Key       string
	OldKind   string
	OldValue  string
	HasOld    bool
	NewKind   string
	NewValue  string
	Deleted   bool
	Ephemeral bool
}

// Store persists bot global variables, session variables, user variables, and user permission groups in SQLite.
type Store struct {
	mu                sync.RWMutex
	db                *sql.DB
	closed            bool
	onChange          func()
	onGlobalVarChange func(GlobalVarChange)
}

const (
	metaKeySessionID         = "session_id"
	metaKeySessionStartedAt  = "session_started_at"
	metaKeySessionLastActive = "session_last_active_at"
	metaKeyStreamLastLive    = "stream_last_live_at"
	metaKeyStreamIdentity    = "stream_identity"
)

// SessionMetaUpdate specifies metadata fields to update atomically alongside ResetSessionState.
type SessionMetaUpdate struct {
	UpdateSessionID         bool
	SessionID               int64
	UpdateSessionStartedAt  bool
	SessionStartedAt        time.Time
	UpdateSessionLastActive bool
	SessionLastActive       time.Time
	UpdateStreamLastLive    bool
	StreamLastLive          time.Time
	UpdateStreamIdentity    bool
	StreamIdentity          string
}

// OpenStore opens (or creates) bot_state.db (or ":memory:" for in-memory/test operation).
func OpenStore(dbPath string) (*Store, error) {
	path := strings.TrimSpace(dbPath)
	if path == "" {
		return nil, errors.New("bot store dbPath cannot be empty")
	}
	if testing.Testing() && path != ":memory:" {
		tempDir := filepath.Clean(os.TempDir())
		cleanPath := filepath.Clean(path)
		rel, err := filepath.Rel(tempDir, cleanPath)
		if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return nil, fmt.Errorf("refusing to open bot_state db outside temp dir during unit tests: %s", path)
		}
	}
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create bot store dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open bot sqlite db: %w", err)
	}
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(`PRAGMA journal_mode=WAL;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("set WAL mode: %w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout=5000;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("set busy_timeout: %w", err)
	}

	schema := `
CREATE TABLE IF NOT EXISTS global_vars (
	key TEXT PRIMARY KEY,
	kind TEXT NOT NULL DEFAULT 'string',
	value TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS session_vars (
	key TEXT PRIMARY KEY,
	kind TEXT NOT NULL DEFAULT 'string',
	value TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS bot_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS user_vars (
	platform TEXT NOT NULL,
	user_id TEXT NOT NULL,
	key TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'string',
	value TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (platform, user_id, key)
);
CREATE TABLE IF NOT EXISTS user_groups (
	group_name TEXT NOT NULL,
	platform TEXT NOT NULL,
	user_id TEXT NOT NULL,
	user_name TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (group_name, platform, user_id)
);
CREATE TABLE IF NOT EXISTS bot_groups (
	name TEXT PRIMARY KEY
);
CREATE TABLE IF NOT EXISTS bot_quotes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	platform TEXT NOT NULL DEFAULT 'twitch',
	user_id TEXT NOT NULL DEFAULT '',
	user_name TEXT NOT NULL DEFAULT '',
	game_name TEXT NOT NULL DEFAULT '',
	quote TEXT NOT NULL,
	created_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS reward_user_counters (
	reward_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	user_login TEXT NOT NULL DEFAULT '',
	user_name TEXT NOT NULL DEFAULT '',
	count INTEGER NOT NULL DEFAULT 0,
	last_redeemed INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (reward_id, user_id)
);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("create bot_state schema: %w", err)
	}

	return &Store{
		db: db,
	}, nil
}

func (s *Store) getMeta(key string) string {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return ""
	}
	var val string
	if err := db.QueryRow(`SELECT value FROM bot_meta WHERE key = ?`, key).Scan(&val); err != nil {
		return ""
	}
	return val
}

type sqlRunner interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

func setMetaExec(ex sqlRunner, key, val string) error {
	if val == "" {
		_, err := ex.Exec(`DELETE FROM bot_meta WHERE key = ?`, key)
		return err
	}
	_, err := ex.Exec(
		`INSERT INTO bot_meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, val,
	)
	return err
}

func setMetaTimeExec(ex sqlRunner, key string, t time.Time) error {
	if t.IsZero() {
		return setMetaExec(ex, key, "")
	}
	return setMetaExec(ex, key, strconv.FormatInt(t.UTC().UnixMilli(), 10))
}

func (s *Store) setMetaLocked(key, val string) error {
	if s.db == nil {
		return errors.New("bot store is closed")
	}
	return setMetaExec(s.db, key, val)
}

func (s *Store) execWriteLocked(useTx bool, fn func(runner sqlRunner) error) error {
	if s.db == nil {
		return errors.New("bot store is closed")
	}
	if !useTx {
		return fn(s.db)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// SessionID returns the currently bound stream session ID for persisted session variables, or 0 if unbound.
func (s *Store) SessionID() int64 {
	raw := strings.TrimSpace(s.getMeta(metaKeySessionID))
	if raw == "" {
		return 0
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// SetSessionID binds persisted session variables to id (or clears the binding when id <= 0).
func (s *Store) SetSessionID(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id <= 0 {
		return s.setMetaLocked(metaKeySessionID, "")
	}
	return s.setMetaLocked(metaKeySessionID, strconv.FormatInt(id, 10))
}

func (s *Store) getMetaTime(key string) time.Time {
	raw := strings.TrimSpace(s.getMeta(key))
	if raw == "" {
		return time.Time{}
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func (s *Store) setMetaTime(key string, t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.IsZero() {
		return s.setMetaLocked(key, "")
	}
	return s.setMetaLocked(key, strconv.FormatInt(t.UTC().UnixMilli(), 10))
}

// SessionStartedAt returns the start timestamp of the stream session bound to persisted session variables, or zero if unset.
func (s *Store) SessionStartedAt() time.Time {
	return s.getMetaTime(metaKeySessionStartedAt)
}

// SetSessionStartedAt records the start timestamp of the bound stream session (or clears it when zero).
func (s *Store) SetSessionStartedAt(t time.Time) error {
	return s.setMetaTime(metaKeySessionStartedAt, t)
}

// SessionLastActive returns the timestamp of the most recent explicit session variable mutation, or zero if unset.
func (s *Store) SessionLastActive() time.Time {
	return s.getMetaTime(metaKeySessionLastActive)
}

// SetSessionLastActive records the timestamp of the latest session variable activity (or clears it when zero).
func (s *Store) SetSessionLastActive(t time.Time) error {
	return s.setMetaTime(metaKeySessionLastActive, t)
}

// StreamLastLive returns the timestamp of the latest recorded live stream activity, or zero if unset.
func (s *Store) StreamLastLive() time.Time {
	return s.getMetaTime(metaKeyStreamLastLive)
}

// SetStreamLastLive records the timestamp of the latest live stream activity (or clears it when zero).
func (s *Store) SetStreamLastLive(t time.Time) error {
	return s.setMetaTime(metaKeyStreamLastLive, t)
}

func stripYouTubeTabSuffix(path string) string {
	trimmed := strings.TrimRight(path, "/")
	for _, suffix := range []string{"/live", "/streams"} {
		if len(trimmed) > len(suffix) && strings.EqualFold(trimmed[len(trimmed)-len(suffix):], suffix) {
			trimmed = strings.TrimRight(trimmed[:len(trimmed)-len(suffix)], "/")
			break
		}
	}
	return trimmed
}

func canonicalYouTubeChannel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if after, ok := strings.CutPrefix(s, "video:"); ok {
		if id := strings.TrimSpace(after); id != "" {
			return "video:" + id
		}
		return ""
	}
	if len(s) > len("channel/") && strings.EqualFold(s[:len("channel/")], "channel/") {
		if chID := stripYouTubeTabSuffix(s[len("channel/"):]); chID != "" {
			return "channel/" + chID
		}
		return ""
	}

	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "c/") || strings.HasPrefix(lower, "user/") {
		return stripYouTubeTabSuffix(lower)
	}
	parseTarget := ""
	switch {
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		parseTarget = s
	case strings.HasPrefix(lower, "youtube.com/"), strings.HasPrefix(lower, "www.youtube.com/"), strings.HasPrefix(lower, "m.youtube.com/"), strings.HasPrefix(lower, "youtu.be/"):
		parseTarget = "https://" + s
	}
	if parseTarget != "" {
		if u, err := url.Parse(parseTarget); err == nil {
			host := strings.ToLower(u.Hostname())
			switch host {
			case "youtu.be":
				parts := strings.Split(strings.Trim(u.Path, "/"), "/")
				if len(parts) > 0 && parts[0] != "" {
					return "video:" + parts[0]
				}
			case "youtube.com", "www.youtube.com", "m.youtube.com":
				if v := strings.TrimSpace(u.Query().Get("v")); v != "" {
					return "video:" + v
				}
				pathTrimmed := strings.Trim(u.Path, "/")
				parts := strings.Split(pathTrimmed, "/")
				if len(parts) >= 2 && (strings.EqualFold(parts[0], "live") || strings.EqualFold(parts[0], "shorts")) && parts[1] != "" {
					return "video:" + parts[1]
				}
				if len(parts) >= 2 && strings.EqualFold(parts[0], "channel") && parts[1] != "" {
					return "channel/" + parts[1]
				}
				if len(parts) >= 1 && strings.HasPrefix(parts[0], "@") && len(parts[0]) > 1 {
					return "@" + strings.ToLower(strings.TrimLeft(parts[0], "@"))
				}
				if pathTrimmed = stripYouTubeTabSuffix(pathTrimmed); pathTrimmed != "" {
					pathLower := strings.ToLower(pathTrimmed)
					if strings.HasPrefix(pathLower, "c/") || strings.HasPrefix(pathLower, "user/") {
						return pathLower
					}
					return "youtube.com/" + pathLower
				}
			}
			return lower
		}
	}

	if strings.HasPrefix(s, "UC") && len(s) >= 20 && !strings.ContainsAny(s, " /") {
		return "channel/" + s
	}
	handle := strings.ToLower(strings.TrimLeft(s, "@"))
	if handle == "" {
		return ""
	}
	return "@" + handle
}

// NormalizeStreamIdentity builds a canonical "platform:channel" identity string.
func NormalizeStreamIdentity(platform, channel string) string {
	p := strings.ToLower(strings.TrimSpace(platform))
	if p == "" {
		return ""
	}
	if p == "youtube" {
		return p + ":" + canonicalYouTubeChannel(channel)
	}
	return p + ":" + strings.ToLower(strings.TrimSpace(channel))
}

func canonicalizeStoredIdentityToken(tok string) string {
	trimmed := strings.TrimSpace(tok)
	if p, ch, ok := strings.Cut(trimmed, ":"); ok {
		return NormalizeStreamIdentity(p, ch)
	}
	return strings.ToLower(trimmed)
}

func parseStreamIdentities(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var items []string
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &items); err == nil {
			return items
		}
	}
	return []string{trimmed}
}

// MergeStreamIdentities combines stored and new stream identity tokens into a canonical JSON set string.
func MergeStreamIdentities(existing string, entries ...string) string {
	seen := make(map[string]struct{})
	var merged []string
	add := func(tok string) {
		clean := canonicalizeStoredIdentityToken(tok)
		if clean == "" {
			return
		}
		if _, ok := seen[clean]; !ok {
			seen[clean] = struct{}{}
			merged = append(merged, clean)
		}
	}
	for _, e := range parseStreamIdentities(existing) {
		add(e)
	}
	for _, raw := range entries {
		for _, e := range parseStreamIdentities(raw) {
			add(e)
		}
	}
	if len(merged) == 0 {
		return ""
	}
	slices.Sort(merged)
	b, err := json.Marshal(merged)
	if err != nil {
		return ""
	}
	return string(b)
}

// StreamIdentityMatches reports whether stored contains the given platform/channel identity.
func StreamIdentityMatches(stored, platform, channel string) bool {
	target := NormalizeStreamIdentity(platform, channel)
	if target == "" {
		return false
	}
	for _, tok := range parseStreamIdentities(stored) {
		if canonicalizeStoredIdentityToken(tok) == target {
			return true
		}
	}
	return false
}

// StreamIdentityMatchesAny reports whether stored shares at least one identity token with candidate.
func StreamIdentityMatchesAny(stored, candidate string) bool {
	candList := parseStreamIdentities(candidate)
	if len(candList) == 0 {
		return false
	}
	storedSet := make(map[string]struct{})
	for _, sTok := range parseStreamIdentities(stored) {
		if canon := canonicalizeStoredIdentityToken(sTok); canon != "" {
			storedSet[canon] = struct{}{}
		}
	}
	for _, c := range candList {
		if _, ok := storedSet[canonicalizeStoredIdentityToken(c)]; ok {
			return true
		}
	}
	return false
}

// StreamIdentity returns the canonical stream identity set associated with the current session variables.
func (s *Store) StreamIdentity() string {
	return strings.TrimSpace(s.getMeta(metaKeyStreamIdentity))
}

// SetStreamIdentity replaces the stored stream identity set (or clears it when empty).
func (s *Store) SetStreamIdentity(ident string) error {
	merged := MergeStreamIdentities("", ident)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setMetaLocked(metaKeyStreamIdentity, merged)
}

// AddStreamIdentity merges platform/channel into the stored stream identity set.
func (s *Store) AddStreamIdentity(platform, channel string) error {
	tok := NormalizeStreamIdentity(platform, channel)
	if tok == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("bot store is closed")
	}
	var existing string
	_ = s.db.QueryRow(`SELECT value FROM bot_meta WHERE key = ?`, metaKeyStreamIdentity).Scan(&existing)
	return s.setMetaLocked(metaKeyStreamIdentity, MergeStreamIdentities(existing, tok))
}

// SetOnChange registers a callback invoked (outside the store lock) whenever a variable changes.
func (s *Store) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

// SetOnGlobalVarChange registers a callback invoked (outside the store lock) whenever a global variable changes.
func (s *Store) SetOnGlobalVarChange(fn func(GlobalVarChange)) {
	s.mu.Lock()
	s.onGlobalVarChange = fn
	s.mu.Unlock()
}

func (s *Store) notifyChange() {
	s.mu.RLock()
	fn := s.onChange
	closed := s.closed
	s.mu.RUnlock()
	if !closed && fn != nil {
		fn()
	}
}

func (s *Store) notifyGlobalVarChange(ch GlobalVarChange) {
	s.mu.RLock()
	fn := s.onGlobalVarChange
	closed := s.closed
	s.mu.RUnlock()
	if !closed && fn != nil {
		fn(ch)
	}
}

// Close closes the underlying SQLite handle.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.onChange = nil
	s.onGlobalVarChange = nil
	db := s.db
	s.db = nil
	s.mu.Unlock()
	if db != nil {
		return db.Close()
	}
	return nil
}

func normalizeKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "int", "integer":
		return "int"
	case "float", "double", "number":
		return "float"
	case "bool", "boolean":
		return "bool"
	case "list", "array":
		return "list"
	default:
		return "string"
	}
}

// GetGlobalVar retrieves a persistent global or session-scoped variable.
func (s *Store) GetGlobalVar(key string, ephemeral bool) (VarEntry, bool) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return VarEntry{}, false
	}

	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return VarEntry{}, false
	}

	query := `SELECT key, kind, value, updated_at FROM global_vars WHERE key = ?`
	if ephemeral {
		query = `SELECT key, kind, value, updated_at FROM session_vars WHERE key = ?`
	}
	var out VarEntry
	err := db.QueryRow(query, clean).Scan(&out.Key, &out.Kind, &out.Value, &out.UpdatedAt)
	if err != nil {
		return VarEntry{}, false
	}
	return out, true
}

// SetGlobalVar stores a persistent global or session-scoped variable.
func (s *Store) SetGlobalVar(key, kind, val string, ephemeral bool) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return errors.New("global variable key cannot be empty")
	}
	k := normalizeKind(kind)
	if k == "list" {
		val = config.FormatBotList(config.ParseBotList(val))
	}
	nowTime := time.Now().UTC()
	now := nowTime.Unix()

	selectQuery := `SELECT kind, value FROM global_vars WHERE key = ?`
	upsertQuery := `INSERT INTO global_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at`
	if ephemeral {
		selectQuery = `SELECT kind, value FROM session_vars WHERE key = ?`
		upsertQuery = `INSERT INTO session_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at`
	}

	var prev VarEntry
	var hadOld bool
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.execWriteLocked(ephemeral, func(runner sqlRunner) error {
			if err := runner.QueryRow(selectQuery, clean).Scan(&prev.Kind, &prev.Value); err == nil {
				hadOld = true
			}
			if _, err := runner.Exec(upsertQuery, clean, k, val, now); err != nil {
				return err
			}
			if ephemeral {
				return setMetaTimeExec(runner, metaKeySessionLastActive, nowTime)
			}
			return nil
		})
	}()
	if err == nil {
		s.notifyChange()
		s.notifyGlobalVarChange(GlobalVarChange{
			Key:       clean,
			OldKind:   prev.Kind,
			OldValue:  prev.Value,
			HasOld:    hadOld,
			NewKind:   k,
			NewValue:  val,
			Ephemeral: ephemeral,
		})
	}
	return err
}

// SetGlobalVarIfAbsent seeds a persistent global or session-scoped variable only if it is not already stored.
func (s *Store) SetGlobalVarIfAbsent(key, kind, val string, ephemeral bool) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return errors.New("global variable key cannot be empty")
	}
	k := normalizeKind(kind)
	if k == "list" {
		val = config.FormatBotList(config.ParseBotList(val))
	}
	now := time.Now().UTC().Unix()

	insertQuery := `INSERT OR IGNORE INTO global_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)`
	if ephemeral {
		insertQuery = `INSERT OR IGNORE INTO session_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)`
	}

	inserted, err := func() (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return false, errors.New("bot store is closed")
		}
		res, err := s.db.Exec(insertQuery, clean, k, val, now)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}()
	if err == nil && inserted {
		s.notifyChange()
		s.notifyGlobalVarChange(GlobalVarChange{
			Key:       clean,
			NewKind:   k,
			NewValue:  val,
			Ephemeral: ephemeral,
		})
	}
	return err
}

func (s *Store) clearEphemeralVars() (bool, error) {
	had, err := func() (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return false, errors.New("bot store is closed")
		}
		res, err := s.db.Exec(`DELETE FROM session_vars`)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}()
	if err == nil && had {
		s.notifyChange()
	}
	return had, err
}

// ClearEphemeralVars removes all persisted session-scoped variables.
func (s *Store) ClearEphemeralVars() {
	_, _ = s.clearEphemeralVars()
}

// ClearEphemeralVarsWithError removes all persisted session-scoped variables and returns any SQLite error.
func (s *Store) ClearEphemeralVarsWithError() error {
	_, err := s.clearEphemeralVars()
	return err
}

// ResetSessionState atomically clears all persisted session variables, seeds defaults, and commits any requested
// metadata updates inside a single SQLite transaction. Notifications are only delivered after commit succeeds.
func (s *Store) ResetSessionState(defaults []VarEntry, meta *SessionMetaUpdate) error {
	now := time.Now().UTC().Unix()
	var hadDeleted bool
	var changes []GlobalVarChange

	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return errors.New("bot store is closed")
		}
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		res, err := tx.Exec(`DELETE FROM session_vars`)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			hadDeleted = true
		}

		for _, def := range defaults {
			clean := strings.TrimSpace(def.Key)
			if clean == "" {
				continue
			}
			k := normalizeKind(def.Kind)
			val := def.Value
			if k == "list" {
				val = config.FormatBotList(config.ParseBotList(val))
			}
			if _, err := tx.Exec(
				`INSERT OR REPLACE INTO session_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)`,
				clean, k, val, now,
			); err != nil {
				return err
			}
			changes = append(changes, GlobalVarChange{
				Key:       clean,
				NewKind:   k,
				NewValue:  val,
				Ephemeral: true,
			})
		}

		if meta != nil {
			if meta.UpdateSessionID {
				sidVal := ""
				if meta.SessionID > 0 {
					sidVal = strconv.FormatInt(meta.SessionID, 10)
				}
				if err := setMetaExec(tx, metaKeySessionID, sidVal); err != nil {
					return err
				}
			}
			if meta.UpdateSessionStartedAt {
				if err := setMetaTimeExec(tx, metaKeySessionStartedAt, meta.SessionStartedAt); err != nil {
					return err
				}
			}
			if meta.UpdateSessionLastActive {
				if err := setMetaTimeExec(tx, metaKeySessionLastActive, meta.SessionLastActive); err != nil {
					return err
				}
			}
			if meta.UpdateStreamLastLive {
				if err := setMetaTimeExec(tx, metaKeyStreamLastLive, meta.StreamLastLive); err != nil {
					return err
				}
			}
			if meta.UpdateStreamIdentity {
				if err := setMetaExec(tx, metaKeyStreamIdentity, MergeStreamIdentities("", meta.StreamIdentity)); err != nil {
					return err
				}
			}
		}

		return tx.Commit()
	}()
	if err != nil {
		return err
	}

	if hadDeleted || len(changes) > 0 {
		s.notifyChange()
	}
	for _, ch := range changes {
		s.notifyGlobalVarChange(ch)
	}
	return nil
}

// DeleteGlobalVar removes a persistent global or session-scoped variable.
func (s *Store) DeleteGlobalVar(key string, ephemeral bool) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return nil
	}
	nowTime := time.Now().UTC()

	selectQuery := `SELECT kind, value FROM global_vars WHERE key = ?`
	deleteQuery := `DELETE FROM global_vars WHERE key = ?`
	if ephemeral {
		selectQuery = `SELECT kind, value FROM session_vars WHERE key = ?`
		deleteQuery = `DELETE FROM session_vars WHERE key = ?`
	}

	var prev VarEntry
	var hadOld bool
	var deleted bool
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return nil
		}
		return s.execWriteLocked(ephemeral, func(runner sqlRunner) error {
			if err := runner.QueryRow(selectQuery, clean).Scan(&prev.Kind, &prev.Value); err == nil {
				hadOld = true
			}
			res, err := runner.Exec(deleteQuery, clean)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			if n > 0 {
				deleted = true
				if ephemeral {
					return setMetaTimeExec(runner, metaKeySessionLastActive, nowTime)
				}
			}
			return nil
		})
	}()
	if err == nil && deleted {
		s.notifyChange()
		s.notifyGlobalVarChange(GlobalVarChange{
			Key:       clean,
			OldKind:   prev.Kind,
			OldValue:  prev.Value,
			HasOld:    hadOld,
			Deleted:   true,
			Ephemeral: ephemeral,
		})
	}
	return err
}

// IncrementGlobalVar atomically adds delta to a persistent global or session-scoped variable and returns the new numeric value.
func (s *Store) IncrementGlobalVar(key string, delta float64, ephemeral bool) (float64, error) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return 0, errors.New("global variable key cannot be empty")
	}
	nowTime := time.Now().UTC()
	now := nowTime.Unix()

	selectQuery := `SELECT value, kind FROM global_vars WHERE key = ?`
	upsertQuery := `INSERT INTO global_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at`
	if ephemeral {
		selectQuery = `SELECT value, kind FROM session_vars WHERE key = ?`
		upsertQuery = `INSERT INTO session_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at`
	}

	var change GlobalVarChange
	var val float64
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.execWriteLocked(ephemeral, func(runner sqlRunner) error {
			var rawVal, rawKind string
			err := runner.QueryRow(selectQuery, clean).Scan(&rawVal, &rawKind)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			hadOld := err == nil
			v := parseNumOrZero(rawVal) + delta
			kind, formatted := formatIncNumber(v, rawKind, delta)
			if _, err := runner.Exec(upsertQuery, clean, kind, formatted, now); err != nil {
				return err
			}
			if ephemeral {
				if err := setMetaTimeExec(runner, metaKeySessionLastActive, nowTime); err != nil {
					return err
				}
			}
			val = v
			change = GlobalVarChange{
				Key:       clean,
				OldKind:   rawKind,
				OldValue:  rawVal,
				HasOld:    hadOld,
				NewKind:   kind,
				NewValue:  formatted,
				Ephemeral: ephemeral,
			}
			return nil
		})
	}()
	if err == nil {
		s.notifyChange()
		s.notifyGlobalVarChange(change)
	}
	return val, err
}

func mutateListItems(current []string, op, item string, caseInsensitive bool) []string {
	cleanItem := strings.TrimSpace(item)
	matches := func(a, b string) bool {
		if caseInsensitive {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "list_clear":
		return nil
	case "list_append":
		if cleanItem == "" {
			return current
		}
		return append(slices.Clone(current), cleanItem)
	case "list_add_unique":
		if cleanItem == "" {
			return current
		}
		for _, existing := range current {
			if matches(existing, cleanItem) {
				return current
			}
		}
		return append(slices.Clone(current), cleanItem)
	case "list_remove":
		if cleanItem == "" || len(current) == 0 {
			return current
		}
		out := make([]string, 0, len(current))
		for _, existing := range current {
			if !matches(existing, cleanItem) {
				out = append(out, existing)
			}
		}
		return out
	default:
		return current
	}
}

// MutateGlobalListVar atomically applies a list operation (list_add_unique, list_append, list_remove, list_clear)
// to a persistent global or session-scoped variable under the store mutex.
func (s *Store) MutateGlobalListVar(key, op, item string, caseInsensitive, ephemeral bool) ([]string, error) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return nil, errors.New("global variable key cannot be empty")
	}
	nowTime := time.Now().UTC()
	now := nowTime.Unix()

	selectQuery := `SELECT value, kind FROM global_vars WHERE key = ?`
	upsertQuery := `INSERT INTO global_vars(key, kind, value, updated_at) VALUES (?, 'list', ?, ?)
		 ON CONFLICT(key) DO UPDATE SET kind='list', value=excluded.value, updated_at=excluded.updated_at`
	if ephemeral {
		selectQuery = `SELECT value, kind FROM session_vars WHERE key = ?`
		upsertQuery = `INSERT INTO session_vars(key, kind, value, updated_at) VALUES (?, 'list', ?, ?)
		 ON CONFLICT(key) DO UPDATE SET kind='list', value=excluded.value, updated_at=excluded.updated_at`
	}

	var change GlobalVarChange
	var next []string
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.execWriteLocked(ephemeral, func(runner sqlRunner) error {
			var rawVal, rawKind string
			err := runner.QueryRow(selectQuery, clean).Scan(&rawVal, &rawKind)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			hadOld := err == nil
			items := mutateListItems(config.ParseBotList(rawVal), op, item, caseInsensitive)
			formatted := config.FormatBotList(items)
			if _, err := runner.Exec(upsertQuery, clean, formatted, now); err != nil {
				return err
			}
			if ephemeral {
				if err := setMetaTimeExec(runner, metaKeySessionLastActive, nowTime); err != nil {
					return err
				}
			}
			next = items
			change = GlobalVarChange{
				Key:       clean,
				OldKind:   rawKind,
				OldValue:  rawVal,
				HasOld:    hadOld,
				NewKind:   "list",
				NewValue:  formatted,
				Ephemeral: ephemeral,
			}
			return nil
		})
	}()
	if err == nil {
		s.notifyChange()
		s.notifyGlobalVarChange(change)
	}
	return next, err
}

// MutateUserListVar atomically applies a list operation to a per-user persisted variable under the store mutex.
func (s *Store) MutateUserListVar(platform, userID, key, op, item string, caseInsensitive bool) ([]string, error) {
	p := strings.ToLower(strings.TrimSpace(platform))
	uid := strings.TrimSpace(userID)
	k := strings.TrimSpace(key)
	if p == "" || uid == "" || k == "" {
		return nil, errors.New("platform, userID, and key are required for user variables")
	}
	now := time.Now().UTC().Unix()

	next, err := func() ([]string, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return nil, errors.New("bot store is closed")
		}
		var rawVal string
		err := s.db.QueryRow(
			`SELECT value FROM user_vars WHERE platform = ? AND user_id = ? AND key = ?`, p, uid, k,
		).Scan(&rawVal)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		items := mutateListItems(config.ParseBotList(rawVal), op, item, caseInsensitive)
		formatted := config.FormatBotList(items)
		if _, err := s.db.Exec(
			`INSERT INTO user_vars(platform, user_id, key, kind, value, updated_at) VALUES (?, ?, ?, 'list', ?, ?)
			 ON CONFLICT(platform, user_id, key) DO UPDATE SET kind='list', value=excluded.value, updated_at=excluded.updated_at`,
			p, uid, k, formatted, now,
		); err != nil {
			return nil, err
		}
		return items, nil
	}()
	if err == nil {
		s.notifyChange()
	}
	return next, err
}

// ListGlobalVars returns all persistent global or session-scoped variables sorted by key.
func (s *Store) ListGlobalVars(ephemeral bool) []VarEntry {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return nil
	}
	query := `SELECT key, kind, value, updated_at FROM global_vars ORDER BY key ASC`
	if ephemeral {
		query = `SELECT key, kind, value, updated_at FROM session_vars ORDER BY key ASC`
	}
	rows, err := db.Query(query)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()

	var out []VarEntry
	for rows.Next() {
		var e VarEntry
		if scanErr := rows.Scan(&e.Key, &e.Kind, &e.Value, &e.UpdatedAt); scanErr == nil {
			out = append(out, e)
		}
	}
	return out
}

// GetUserVar retrieves a persisted per-user variable.
func (s *Store) GetUserVar(platform, userID, key string) (UserVarEntry, bool) {
	p := strings.ToLower(strings.TrimSpace(platform))
	uid := strings.TrimSpace(userID)
	k := strings.TrimSpace(key)
	if p == "" || uid == "" || k == "" {
		return UserVarEntry{}, false
	}

	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return UserVarEntry{}, false
	}

	var out UserVarEntry
	err := db.QueryRow(
		`SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE platform = ? AND user_id = ? AND key = ?`,
		p, uid, k,
	).Scan(&out.Platform, &out.UserID, &out.Key, &out.Kind, &out.Value, &out.UpdatedAt)
	if err != nil {
		return UserVarEntry{}, false
	}
	return out, true
}

// SetUserVar persists a per-user variable.
func (s *Store) SetUserVar(platform, userID, key, kind, val string) error {
	p := strings.ToLower(strings.TrimSpace(platform))
	uid := strings.TrimSpace(userID)
	k := strings.TrimSpace(key)
	if p == "" || uid == "" || k == "" {
		return errors.New("platform, userID, and key are required for user variables")
	}
	now := time.Now().UTC().Unix()
	normKind := normalizeKind(kind)
	if normKind == "list" {
		val = config.FormatBotList(config.ParseBotList(val))
	}

	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return errors.New("bot store is closed")
		}
		_, err := s.db.Exec(
			`INSERT INTO user_vars(platform, user_id, key, kind, value, updated_at) VALUES (?, ?, ?, ?, ?, ?)
			 ON CONFLICT(platform, user_id, key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at`,
			p, uid, k, normKind, val, now,
		)
		return err
	}()
	if err == nil {
		s.notifyChange()
	}
	return err
}

// DeleteUserVar removes a persisted per-user variable.
func (s *Store) DeleteUserVar(platform, userID, key string) error {
	p := strings.ToLower(strings.TrimSpace(platform))
	uid := strings.TrimSpace(userID)
	k := strings.TrimSpace(key)
	if p == "" || uid == "" || k == "" {
		return nil
	}
	deleted, err := func() (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return false, nil
		}
		res, err := s.db.Exec(`DELETE FROM user_vars WHERE platform = ? AND user_id = ? AND key = ?`, p, uid, k)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}()
	if err == nil && deleted {
		s.notifyChange()
	}
	return err
}

// IncrementUserVar atomically adds delta to a per-user variable and returns the updated value.
func (s *Store) IncrementUserVar(platform, userID, key string, delta float64) (float64, error) {
	p := strings.ToLower(strings.TrimSpace(platform))
	uid := strings.TrimSpace(userID)
	k := strings.TrimSpace(key)
	if p == "" || uid == "" || k == "" {
		return 0, errors.New("platform, userID, and key are required for user variables")
	}
	now := time.Now().UTC().Unix()

	val, err := func() (float64, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return 0, errors.New("bot store is closed")
		}
		var rawVal, rawKind string
		err := s.db.QueryRow(
			`SELECT value, kind FROM user_vars WHERE platform = ? AND user_id = ? AND key = ?`, p, uid, k,
		).Scan(&rawVal, &rawKind)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		v := parseNumOrZero(rawVal) + delta
		kind, formatted := formatIncNumber(v, rawKind, delta)
		if _, err := s.db.Exec(
			`INSERT INTO user_vars(platform, user_id, key, kind, value, updated_at) VALUES (?, ?, ?, ?, ?, ?)
			 ON CONFLICT(platform, user_id, key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at`,
			p, uid, k, kind, formatted, now,
		); err != nil {
			return 0, err
		}
		return v, nil
	}()
	if err == nil {
		s.notifyChange()
	}
	return val, err
}

// ListUserVars returns user variables optionally filtered by platform and/or userID.
func (s *Store) ListUserVars(platform, userID string) []UserVarEntry {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return nil
	}
	p := strings.ToLower(strings.TrimSpace(platform))
	uid := strings.TrimSpace(userID)

	var (
		rows *sql.Rows
		err  error
	)
	switch {
	case p != "" && uid != "":
		rows, err = db.Query(`SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE platform = ? AND user_id = ? ORDER BY key ASC`, p, uid)
	default:
		rows, err = db.Query(`SELECT platform, user_id, key, kind, value, updated_at FROM user_vars ORDER BY platform ASC, user_id ASC, key ASC`)
	}
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()

	var out []UserVarEntry
	for rows.Next() {
		var e UserVarEntry
		if scanErr := rows.Scan(&e.Platform, &e.UserID, &e.Key, &e.Kind, &e.Value, &e.UpdatedAt); scanErr == nil {
			out = append(out, e)
		}
	}
	return out
}

// ListUserVarsByKey returns persisted user variables filtered by optional platform and exact key.
func (s *Store) ListUserVarsByKey(platform, key string) []UserVarEntry {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return nil
	}
	p := strings.ToLower(strings.TrimSpace(platform))
	k := strings.TrimSpace(key)

	var (
		rows *sql.Rows
		err  error
	)
	switch {
	case p != "" && k != "":
		rows, err = db.Query(`SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE platform = ? AND key = ? ORDER BY user_id ASC`, p, k)
	case p != "":
		rows, err = db.Query(`SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE platform = ? ORDER BY user_id ASC, key ASC`, p)
	case k != "":
		rows, err = db.Query(`SELECT platform, user_id, key, kind, value, updated_at FROM user_vars WHERE key = ? ORDER BY platform ASC, user_id ASC`, k)
	default:
		rows, err = db.Query(`SELECT platform, user_id, key, kind, value, updated_at FROM user_vars ORDER BY platform ASC, user_id ASC, key ASC`)
	}
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()

	var out []UserVarEntry
	for rows.Next() {
		var e UserVarEntry
		if scanErr := rows.Scan(&e.Platform, &e.UserID, &e.Key, &e.Kind, &e.Value, &e.UpdatedAt); scanErr == nil {
			out = append(out, e)
		}
	}
	return out
}

// DeleteAllUserVarsByKey deletes persisted user variables matching key (and optional platform).
func (s *Store) DeleteAllUserVarsByKey(platform, key string) error {
	p := strings.ToLower(strings.TrimSpace(platform))
	k := strings.TrimSpace(key)
	if k == "" {
		return errors.New("key is required to delete user variables")
	}
	deleted, err := func() (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return false, nil
		}
		var (
			res sql.Result
			err error
		)
		if p != "" {
			res, err = s.db.Exec(`DELETE FROM user_vars WHERE platform = ? AND key = ?`, p, k)
		} else {
			res, err = s.db.Exec(`DELETE FROM user_vars WHERE key = ?`, k)
		}
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}()
	if err == nil && deleted {
		s.notifyChange()
	}
	return err
}

// AddGroup creates a named permission group if no case-insensitive match exists already.
func (s *Store) AddGroup(groupName string) error {
	g := strings.TrimSpace(groupName)
	if g == "" {
		return errors.New("groupName cannot be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("bot store is closed")
	}
	var existing int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM bot_groups WHERE LOWER(name) = LOWER(?)`, g).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return nil
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO bot_groups(name) VALUES (?)`, g)
	return err
}

// DeleteGroup removes a named permission group and all of its user memberships.
func (s *Store) DeleteGroup(groupName string) error {
	g := strings.TrimSpace(groupName)
	if g == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	if _, err := s.db.Exec(`DELETE FROM user_groups WHERE LOWER(group_name) = LOWER(?)`, g); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM bot_groups WHERE LOWER(name) = LOWER(?)`, g)
	return err
}

// ClearGroup removes all users from groupName without deleting the group definition.
func (s *Store) ClearGroup(groupName string) error {
	g := strings.TrimSpace(groupName)
	if g == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM user_groups WHERE LOWER(group_name) = LOWER(?)`, g)
	return err
}

// GroupExists reports whether groupName exists in defined groups or member assignments (case-insensitive).
func (s *Store) GroupExists(groupName string) bool {
	g := strings.TrimSpace(groupName)
	if g == "" {
		return false
	}
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return false
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(1) FROM bot_groups WHERE LOWER(name) = LOWER(?)`, g).Scan(&count); err == nil && count > 0 {
		return true
	}
	if err := db.QueryRow(`SELECT COUNT(1) FROM user_groups WHERE LOWER(group_name) = LOWER(?)`, g).Scan(&count); err == nil && count > 0 {
		return true
	}
	return false
}

// AddUserToGroup adds (platform, userID) to a named permission group.
func (s *Store) AddUserToGroup(groupName, platform, userID, userName string) error {
	g := strings.TrimSpace(groupName)
	p := strings.ToLower(strings.TrimSpace(platform))
	uid := strings.TrimSpace(userID)
	if g == "" || p == "" || uid == "" {
		return errors.New("groupName, platform, and userID are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("bot store is closed")
	}
	var existing int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM bot_groups WHERE LOWER(name) = LOWER(?)`, g).Scan(&existing); err == nil && existing == 0 {
		_, _ = s.db.Exec(`INSERT OR IGNORE INTO bot_groups(name) VALUES (?)`, g)
	}
	_, err := s.db.Exec(
		`INSERT INTO user_groups(group_name, platform, user_id, user_name) VALUES (?, ?, ?, ?)
		 ON CONFLICT(group_name, platform, user_id) DO UPDATE SET user_name=excluded.user_name`,
		g, p, uid, strings.TrimSpace(userName),
	)
	return err
}

// RemoveUserFromGroup removes (platform, userID) from groupName.
func (s *Store) RemoveUserFromGroup(groupName, platform, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(
		`DELETE FROM user_groups WHERE LOWER(group_name) = LOWER(?) AND platform = ? AND user_id = ?`,
		strings.TrimSpace(groupName), strings.ToLower(strings.TrimSpace(platform)), strings.TrimSpace(userID),
	)
	return err
}

// RemoveUserFromGroupByName removes a member matching userName or userID from groupName.
func (s *Store) RemoveUserFromGroupByName(groupName, platform, userName string) error {
	g := strings.TrimSpace(groupName)
	p := strings.ToLower(strings.TrimSpace(platform))
	u := strings.TrimSpace(userName)
	if g == "" || p == "" || u == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(
		`DELETE FROM user_groups WHERE LOWER(group_name) = LOWER(?) AND platform = ? AND (LOWER(user_name) = LOWER(?) OR LOWER(user_id) = LOWER(?))`,
		g, p, u, u,
	)
	return err
}

// IsUserInGroup reports whether (platform, userID) belongs to groupName (case-insensitive).
func (s *Store) IsUserInGroup(groupName, platform, userID string) bool {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return false
	}
	var count int
	err := db.QueryRow(
		`SELECT COUNT(1) FROM user_groups WHERE LOWER(group_name) = LOWER(?) AND platform = ? AND user_id = ?`,
		strings.TrimSpace(groupName), strings.ToLower(strings.TrimSpace(platform)), strings.TrimSpace(userID),
	).Scan(&count)
	return err == nil && count > 0
}

// IsUserInGroupByName reports whether a user matching userName or userID belongs to groupName (case-insensitive).
func (s *Store) IsUserInGroupByName(groupName, platform, userName string) bool {
	g := strings.TrimSpace(groupName)
	p := strings.ToLower(strings.TrimSpace(platform))
	u := strings.TrimSpace(userName)
	if g == "" || p == "" || u == "" {
		return false
	}
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return false
	}
	var count int
	err := db.QueryRow(
		`SELECT COUNT(1) FROM user_groups WHERE LOWER(group_name) = LOWER(?) AND platform = ? AND (LOWER(user_name) = LOWER(?) OR LOWER(user_id) = LOWER(?))`,
		g, p, u, u,
	).Scan(&count)
	return err == nil && count > 0
}

// UserGroups returns all group names that (platform, userID) belongs to.
func (s *Store) UserGroups(platform, userID string) []string {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return nil
	}
	rows, err := db.Query(
		`SELECT group_name FROM user_groups WHERE platform = ? AND user_id = ? ORDER BY group_name ASC`,
		strings.ToLower(strings.TrimSpace(platform)), strings.TrimSpace(userID),
	)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var g string
		if rows.Scan(&g) == nil {
			out = append(out, g)
		}
	}
	return out
}

// ListGroupMembers lists members of groupName (or all groups if groupName is empty).
func (s *Store) ListGroupMembers(groupName string) []GroupMember {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return nil
	}
	var (
		rows *sql.Rows
		err  error
	)
	if g := strings.TrimSpace(groupName); g != "" {
		rows, err = db.Query(`SELECT group_name, platform, user_id, user_name FROM user_groups WHERE LOWER(group_name) = LOWER(?) ORDER BY user_name ASC`, g)
	} else {
		rows, err = db.Query(`SELECT group_name, platform, user_id, user_name FROM user_groups ORDER BY group_name ASC, user_name ASC`)
	}
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []GroupMember
	for rows.Next() {
		var m GroupMember
		if rows.Scan(&m.GroupName, &m.Platform, &m.UserID, &m.UserName) == nil {
			out = append(out, m)
		}
	}
	return out
}

// ListGroups returns distinct group names ordered alphabetically across defined groups and memberships.
func (s *Store) ListGroups() []string {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return nil
	}
	rows, err := db.Query(`SELECT name FROM bot_groups UNION SELECT DISTINCT group_name FROM user_groups ORDER BY 1 ASC`)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []string
	seen := make(map[string]struct{})
	for rows.Next() {
		var g string
		if rows.Scan(&g) == nil {
			low := strings.ToLower(strings.TrimSpace(g))
			if low == "" {
				continue
			}
			if _, ok := seen[low]; !ok {
				seen[low] = struct{}{}
				out = append(out, g)
			}
		}
	}
	return out
}

func parseNumOrZero(raw string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0
	}
	return v
}

func formatIncNumber(val float64, prevKind string, delta float64) (kind string, formatted string) {
	if (prevKind == "" || prevKind == "int") && delta == float64(int64(delta)) && val == float64(int64(val)) {
		return "int", strconv.FormatInt(int64(val), 10)
	}
	return "float", strconv.FormatFloat(val, 'f', -1, 64)
}

// IncrementUsersVar atomically increments (or creates) a persisted user variable for each ID in userIDs.
func (s *Store) IncrementUsersVar(platform string, userIDs []string, key string, delta float64) error {
	p := strings.ToLower(strings.TrimSpace(platform))
	k := strings.TrimSpace(key)
	if p == "" || k == "" {
		return errors.New("platform and key are required for batch user variable increment")
	}
	if len(userIDs) == 0 {
		return nil
	}
	now := time.Now().UTC().Unix()
	changed := false
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return errors.New("bot store is closed")
		}
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		for _, rawUID := range userIDs {
			uid := strings.TrimSpace(rawUID)
			if uid == "" {
				continue
			}
			var rawVal, rawKind string
			qErr := tx.QueryRow(
				`SELECT value, kind FROM user_vars WHERE platform = ? AND user_id = ? AND key = ?`, p, uid, k,
			).Scan(&rawVal, &rawKind)
			if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				return qErr
			}
			v := parseNumOrZero(rawVal) + delta
			kind, formatted := formatIncNumber(v, rawKind, delta)
			if _, execErr := tx.Exec(
				`INSERT INTO user_vars(platform, user_id, key, kind, value, updated_at) VALUES (?, ?, ?, ?, ?, ?)
				 ON CONFLICT(platform, user_id, key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at`,
				p, uid, k, kind, formatted, now,
			); execErr != nil {
				return execErr
			}
			changed = true
		}
		return tx.Commit()
	}()
	if err == nil && changed {
		s.notifyChange()
	}
	return err
}

// IncrementAllUsersVar increments an existing persisted user variable across all users on platform.
func (s *Store) IncrementAllUsersVar(platform, key string, delta float64) error {
	p := strings.ToLower(strings.TrimSpace(platform))
	k := strings.TrimSpace(key)
	if p == "" || k == "" {
		return errors.New("platform and key are required for increment all users variable")
	}
	now := time.Now().UTC().Unix()
	changed := false
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return errors.New("bot store is closed")
		}
		rows, err := s.db.Query(
			`SELECT user_id, value, kind FROM user_vars WHERE platform = ? AND key = ?`, p, k,
		)
		if err != nil {
			return err
		}
		type rowItem struct {
			uid, val, kind string
		}
		var items []rowItem
		for rows.Next() {
			var it rowItem
			if scanErr := rows.Scan(&it.uid, &it.val, &it.kind); scanErr == nil {
				items = append(items, it)
			}
		}
		_ = rows.Close()
		if len(items) == 0 {
			return nil
		}
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		for _, it := range items {
			v := parseNumOrZero(it.val) + delta
			kind, formatted := formatIncNumber(v, it.kind, delta)
			if _, execErr := tx.Exec(
				`UPDATE user_vars SET kind = ?, value = ?, updated_at = ? WHERE platform = ? AND user_id = ? AND key = ?`,
				kind, formatted, now, p, it.uid, k,
			); execErr != nil {
				return execErr
			}
			changed = true
		}
		return tx.Commit()
	}()
	if err == nil && changed {
		s.notifyChange()
	}
	return err
}

// AddQuote inserts a new quote into bot_quotes and returns its assigned integer ID.
func (s *Store) AddQuote(platform, userID, userName, gameName, quote string) (int, error) {
	q := strings.TrimSpace(quote)
	if q == "" {
		return 0, errors.New("quote text cannot be empty")
	}
	p := strings.ToLower(strings.TrimSpace(platform))
	if p == "" {
		p = "twitch"
	}
	now := time.Now().UTC().Unix()
	var id int64
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return errors.New("bot store is closed")
		}
		res, err := s.db.Exec(
			`INSERT INTO bot_quotes(platform, user_id, user_name, game_name, quote, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			p, strings.TrimSpace(userID), strings.TrimSpace(userName), strings.TrimSpace(gameName), q, now,
		)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	}()
	if err == nil {
		s.notifyChange()
	}
	return int(id), err
}

// GetQuote retrieves a quote by its numeric ID.
func (s *Store) GetQuote(id int) (QuoteEntry, bool) {
	if id <= 0 {
		return QuoteEntry{}, false
	}
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return QuoteEntry{}, false
	}
	var out QuoteEntry
	err := db.QueryRow(
		`SELECT id, platform, user_id, user_name, game_name, quote, created_at FROM bot_quotes WHERE id = ?`, id,
	).Scan(&out.ID, &out.Platform, &out.UserID, &out.UserName, &out.GameName, &out.Quote, &out.Timestamp)
	if err != nil {
		return QuoteEntry{}, false
	}
	return out, true
}

// GetRandomQuote retrieves a random quote from bot_quotes.
func (s *Store) GetRandomQuote() (QuoteEntry, bool) {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return QuoteEntry{}, false
	}
	var out QuoteEntry
	err := db.QueryRow(
		`SELECT id, platform, user_id, user_name, game_name, quote, created_at FROM bot_quotes ORDER BY RANDOM() LIMIT 1`,
	).Scan(&out.ID, &out.Platform, &out.UserID, &out.UserName, &out.GameName, &out.Quote, &out.Timestamp)
	if err != nil {
		return QuoteEntry{}, false
	}
	return out, true
}

// QuoteCount returns the total number of stored quotes.
func (s *Store) QuoteCount() int {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return 0
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(1) FROM bot_quotes`).Scan(&count); err != nil {
		return 0
	}
	return count
}

// DeleteQuote deletes a quote by ID and reports whether a row was removed.
func (s *Store) DeleteQuote(id int) (bool, error) {
	if id <= 0 {
		return false, nil
	}
	deleted, err := func() (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return false, nil
		}
		res, err := s.db.Exec(`DELETE FROM bot_quotes WHERE id = ?`, id)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}()
	if err == nil && deleted {
		s.notifyChange()
	}
	return deleted, err
}

// IncrementRewardUserCounter records a channel point redemption for (rewardID, userID).
func (s *Store) IncrementRewardUserCounter(rewardID, userID, userLogin, userName string) error {
	rid := strings.TrimSpace(rewardID)
	uid := strings.TrimSpace(userID)
	if rid == "" || uid == "" {
		return nil
	}
	now := time.Now().UTC().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("bot store is closed")
	}
	_, err := s.db.Exec(
		`INSERT INTO reward_user_counters(reward_id, user_id, user_login, user_name, count, last_redeemed)
		 VALUES (?, ?, ?, ?, 1, ?)
		 ON CONFLICT(reward_id, user_id) DO UPDATE SET
		   user_login = CASE WHEN excluded.user_login <> '' THEN excluded.user_login ELSE reward_user_counters.user_login END,
		   user_name = CASE WHEN excluded.user_name <> '' THEN excluded.user_name ELSE reward_user_counters.user_name END,
		   count = reward_user_counters.count + 1,
		   last_redeemed = excluded.last_redeemed`,
		rid, uid, strings.TrimSpace(userLogin), strings.TrimSpace(userName), now,
	)
	return err
}

// GetRewardUserCounters returns all per-user redemption counters for rewardID ordered by count descending.
func (s *Store) GetRewardUserCounters(rewardID string) []RewardUserCounter {
	rid := strings.TrimSpace(rewardID)
	if rid == "" {
		return nil
	}
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return nil
	}
	rows, err := db.Query(
		`SELECT user_id, user_login, user_name, count, last_redeemed FROM reward_user_counters WHERE reward_id = ? ORDER BY count DESC, user_id ASC`,
		rid,
	)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []RewardUserCounter
	for rows.Next() {
		var c RewardUserCounter
		if rows.Scan(&c.UserID, &c.UserLogin, &c.UserName, &c.Count, &c.LastRedeemed) == nil {
			out = append(out, c)
		}
	}
	return out
}
