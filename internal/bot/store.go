package bot

import (
	"database/sql"
	"errors"
	"fmt"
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

// Store persists bot global variables, user variables, and user permission groups in SQLite,
// alongside in-memory ephemeral global variables.
type Store struct {
	mu                sync.RWMutex
	db                *sql.DB
	ephem             map[string]VarEntry
	closed            bool
	onChange          func()
	onGlobalVarChange func(GlobalVarChange)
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
	if path == ":memory:" {
		db.SetMaxOpenConns(1)
	}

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
		db:    db,
		ephem: make(map[string]VarEntry),
	}, nil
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

// GetGlobalVar retrieves a persistent or ephemeral global variable.
func (s *Store) GetGlobalVar(key string, ephemeral bool) (VarEntry, bool) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return VarEntry{}, false
	}
	if ephemeral {
		s.mu.RLock()
		v, ok := s.ephem[clean]
		s.mu.RUnlock()
		return v, ok
	}

	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return VarEntry{}, false
	}

	var out VarEntry
	err := db.QueryRow(`SELECT key, kind, value, updated_at FROM global_vars WHERE key = ?`, clean).
		Scan(&out.Key, &out.Kind, &out.Value, &out.UpdatedAt)
	if err != nil {
		return VarEntry{}, false
	}
	return out, true
}

// SetGlobalVar stores a persistent or ephemeral global variable.
func (s *Store) SetGlobalVar(key, kind, val string, ephemeral bool) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return errors.New("global variable key cannot be empty")
	}
	k := normalizeKind(kind)
	if k == "list" {
		val = config.FormatBotList(config.ParseBotList(val))
	}
	now := time.Now().UTC().Unix()

	if ephemeral {
		s.mu.Lock()
		prev, hadOld := s.ephem[clean]
		s.ephem[clean] = VarEntry{Key: clean, Kind: k, Value: val, UpdatedAt: now}
		s.mu.Unlock()
		s.notifyChange()
		s.notifyGlobalVarChange(GlobalVarChange{
			Key:       clean,
			OldKind:   prev.Kind,
			OldValue:  prev.Value,
			HasOld:    hadOld,
			NewKind:   k,
			NewValue:  val,
			Ephemeral: true,
		})
		return nil
	}

	var prev VarEntry
	var hadOld bool
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return errors.New("bot store is closed")
		}
		if err := s.db.QueryRow(`SELECT kind, value FROM global_vars WHERE key = ?`, clean).Scan(&prev.Kind, &prev.Value); err == nil {
			hadOld = true
		}
		_, err := s.db.Exec(
			`INSERT INTO global_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at`,
			clean, k, val, now,
		)
		return err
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
			Ephemeral: false,
		})
	}
	return err
}

// SetGlobalVarIfAbsent seeds a persistent or ephemeral global variable only if it is not already stored.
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

	if ephemeral {
		inserted := false
		s.mu.Lock()
		if _, exists := s.ephem[clean]; !exists {
			s.ephem[clean] = VarEntry{Key: clean, Kind: k, Value: val, UpdatedAt: now}
			inserted = true
		}
		s.mu.Unlock()
		if inserted {
			s.notifyChange()
			s.notifyGlobalVarChange(GlobalVarChange{
				Key:       clean,
				NewKind:   k,
				NewValue:  val,
				Ephemeral: true,
			})
		}
		return nil
	}

	inserted, err := func() (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return false, errors.New("bot store is closed")
		}
		res, err := s.db.Exec(
			`INSERT OR IGNORE INTO global_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)`,
			clean, k, val, now,
		)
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
			Ephemeral: false,
		})
	}
	return err
}

// ClearEphemeralVars removes all in-memory session/ephemeral variables.
func (s *Store) ClearEphemeralVars() {
	s.mu.Lock()
	had := len(s.ephem) > 0
	clear(s.ephem)
	s.mu.Unlock()
	if had {
		s.notifyChange()
	}
}

// DeleteGlobalVar removes a persistent or ephemeral global variable.
func (s *Store) DeleteGlobalVar(key string, ephemeral bool) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return nil
	}
	if ephemeral {
		s.mu.Lock()
		prev, existed := s.ephem[clean]
		delete(s.ephem, clean)
		s.mu.Unlock()
		if existed {
			s.notifyChange()
			s.notifyGlobalVarChange(GlobalVarChange{
				Key:       clean,
				OldKind:   prev.Kind,
				OldValue:  prev.Value,
				HasOld:    true,
				Deleted:   true,
				Ephemeral: true,
			})
		}
		return nil
	}
	var prev VarEntry
	var hadOld bool
	deleted, err := func() (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil {
			return false, nil
		}
		if err := s.db.QueryRow(`SELECT kind, value FROM global_vars WHERE key = ?`, clean).Scan(&prev.Kind, &prev.Value); err == nil {
			hadOld = true
		}
		res, err := s.db.Exec(`DELETE FROM global_vars WHERE key = ?`, clean)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}()
	if err == nil && deleted {
		s.notifyChange()
		s.notifyGlobalVarChange(GlobalVarChange{
			Key:       clean,
			OldKind:   prev.Kind,
			OldValue:  prev.Value,
			HasOld:    hadOld,
			Deleted:   true,
			Ephemeral: false,
		})
	}
	return err
}

// IncrementGlobalVar atomically adds delta to a persistent or ephemeral global variable and returns the new numeric value.
func (s *Store) IncrementGlobalVar(key string, delta float64, ephemeral bool) (float64, error) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return 0, errors.New("global variable key cannot be empty")
	}
	now := time.Now().UTC().Unix()

	var change GlobalVarChange
	val, err := func() (float64, error) {
		s.mu.Lock()
		defer s.mu.Unlock()

		if ephemeral {
			cur, hadOld := s.ephem[clean]
			v := parseNumOrZero(cur.Value) + delta
			kind, formatted := formatIncNumber(v, cur.Kind, delta)
			s.ephem[clean] = VarEntry{Key: clean, Kind: kind, Value: formatted, UpdatedAt: now}
			change = GlobalVarChange{
				Key:       clean,
				OldKind:   cur.Kind,
				OldValue:  cur.Value,
				HasOld:    hadOld,
				NewKind:   kind,
				NewValue:  formatted,
				Ephemeral: true,
			}
			return v, nil
		}
		if s.db == nil {
			return 0, errors.New("bot store is closed")
		}

		var rawVal, rawKind string
		err := s.db.QueryRow(`SELECT value, kind FROM global_vars WHERE key = ?`, clean).Scan(&rawVal, &rawKind)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		hadOld := err == nil
		v := parseNumOrZero(rawVal) + delta
		kind, formatted := formatIncNumber(v, rawKind, delta)
		if _, err := s.db.Exec(
			`INSERT INTO global_vars(key, kind, value, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET kind=excluded.kind, value=excluded.value, updated_at=excluded.updated_at`,
			clean, kind, formatted, now,
		); err != nil {
			return 0, err
		}
		change = GlobalVarChange{
			Key:       clean,
			OldKind:   rawKind,
			OldValue:  rawVal,
			HasOld:    hadOld,
			NewKind:   kind,
			NewValue:  formatted,
			Ephemeral: false,
		}
		return v, nil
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
// to a persistent or ephemeral global variable under the store mutex.
func (s *Store) MutateGlobalListVar(key, op, item string, caseInsensitive, ephemeral bool) ([]string, error) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return nil, errors.New("global variable key cannot be empty")
	}
	now := time.Now().UTC().Unix()

	var change GlobalVarChange
	next, err := func() ([]string, error) {
		s.mu.Lock()
		defer s.mu.Unlock()

		if ephemeral {
			cur, hadOld := s.ephem[clean]
			items := mutateListItems(config.ParseBotList(cur.Value), op, item, caseInsensitive)
			formatted := config.FormatBotList(items)
			s.ephem[clean] = VarEntry{
				Key:       clean,
				Kind:      "list",
				Value:     formatted,
				UpdatedAt: now,
			}
			change = GlobalVarChange{
				Key:       clean,
				OldKind:   cur.Kind,
				OldValue:  cur.Value,
				HasOld:    hadOld,
				NewKind:   "list",
				NewValue:  formatted,
				Ephemeral: true,
			}
			return items, nil
		}

		if s.db == nil {
			return nil, errors.New("bot store is closed")
		}
		var rawVal, rawKind string
		err := s.db.QueryRow(`SELECT value, kind FROM global_vars WHERE key = ?`, clean).Scan(&rawVal, &rawKind)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		hadOld := err == nil
		items := mutateListItems(config.ParseBotList(rawVal), op, item, caseInsensitive)
		formatted := config.FormatBotList(items)
		if _, err := s.db.Exec(
			`INSERT INTO global_vars(key, kind, value, updated_at) VALUES (?, 'list', ?, ?)
			 ON CONFLICT(key) DO UPDATE SET kind='list', value=excluded.value, updated_at=excluded.updated_at`,
			clean, formatted, now,
		); err != nil {
			return nil, err
		}
		change = GlobalVarChange{
			Key:       clean,
			OldKind:   rawKind,
			OldValue:  rawVal,
			HasOld:    hadOld,
			NewKind:   "list",
			NewValue:  formatted,
			Ephemeral: false,
		}
		return items, nil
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

// ListGlobalVars returns all persistent or ephemeral global variables sorted by key.
func (s *Store) ListGlobalVars(ephemeral bool) []VarEntry {
	if ephemeral {
		s.mu.RLock()
		out := make([]VarEntry, 0, len(s.ephem))
		for _, v := range s.ephem {
			out = append(out, v)
		}
		s.mu.RUnlock()
		slices.SortFunc(out, func(a, b VarEntry) int {
			return strings.Compare(a.Key, b.Key)
		})
		return out
	}

	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return nil
	}
	rows, err := db.Query(`SELECT key, kind, value, updated_at FROM global_vars ORDER BY key ASC`)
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
