package eventlog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

type mockWebhookSink struct {
	BaseSink
	mu       sync.Mutex
	appended []*Entry
}

func (w *mockWebhookSink) Name() string {
	return "mock_webhook"
}

func (w *mockWebhookSink) Append(_ context.Context, entry *Entry) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.appended = append(w.appended, entry.Clone())
	return nil
}

func (w *mockWebhookSink) Count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.appended)
}

func TestSQLiteBackendAndManagerLifecycle(t *testing.T) {
	ctx := context.Background()
	dbFile := filepath.Join(t.TempDir(), "events.db")

	sqlBackend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}

	baseTime := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)

	webhook := &mockWebhookSink{}
	mgr := NewManager(RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
		Now:                baseTime.Add(time.Hour),
	}, sqlBackend)
	mgr.AddBackend(webhook)
	defer func() { _ = mgr.Close() }()

	var liveEvents []LiveUpdate
	unsub := mgr.Subscribe(func(ev LiveUpdate) {
		liveEvents = append(liveEvents, ev)
	})
	defer unsub()

	// 1. Append an event that passed filters and is queued (with EmoteSpans)
	e1 := &Entry{
		ID:            "msg-1",
		CreatedAt:     baseTime,
		Platform:      "twitch",
		Channel:       "mrpoundsign",
		Kind:          "message",
		IsPaidOrEvent: false,
		UserID:        "10001",
		UserName:      "alice_tw",
		DisplayName:   "Alice",
		Roles:         []string{"vip", "subscriber"},
		RawText:       "Hello stream! Kappa",
		Emotes: []chat.EmoteSpan{
			{Start: 14, End: 19, ID: "25", Name: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/static/dark/1.0"},
		},
		SpokenText:    "Alice says Hello stream!",
		VoiceID:       "supertonic:f1",
		Speed:         1.0,
		PassedFilters: true,
		Spoken:        false,
		Outcome:       OutcomeQueued,
	}
	if err := mgr.Append(ctx, e1); err != nil {
		t.Fatalf("Append e1 failed: %v", err)
	}

	// 2. Append an event that passed filters, then gets dropped in queue for 30s staleness
	e2 := &Entry{
		ID:            "msg-2",
		CreatedAt:     baseTime.Add(5 * time.Second),
		Platform:      "youtube",
		Channel:       "@mrpoundsign",
		Kind:          "message",
		IsPaidOrEvent: false,
		UserID:        "UC_BOB_99",
		UserName:      "bob_yt",
		DisplayName:   "Bob",
		RawText:       "Burst chat message",
		SpokenText:    "Bob says Burst chat message",
		VoiceID:       "kokoro:am_adam",
		Speed:         1.0,
		PassedFilters: true,
		Spoken:        false,
		Outcome:       OutcomeQueued,
	}
	if err := mgr.Append(ctx, e2); err != nil {
		t.Fatalf("Append e2 failed: %v", err)
	}

	// 3. Append a bot message rejected by pre-queue filter
	e3 := &Entry{
		ID:            "msg-3",
		CreatedAt:     baseTime.Add(10 * time.Second),
		Platform:      "twitch",
		Channel:       "mrpoundsign",
		Kind:          "message",
		IsPaidOrEvent: false,
		UserID:        "99999",
		UserName:      "nightbot",
		DisplayName:   "Nightbot",
		RawText:       "Follow the channel!",
		PassedFilters: false,
		Spoken:        false,
		Outcome:       OutcomeDroppedBot,
		OutcomeDetail: "Known bot ignored",
	}
	if err := mgr.Append(ctx, e3); err != nil {
		t.Fatalf("Append e3 failed: %v", err)
	}

	// Transition e1 -> Spoken (with 1.3x catchup speed)
	if err := mgr.UpdateOutcome(ctx, "msg-1", OutcomeUpdate{
		Spoken:  true,
		Outcome: OutcomeSpoken,
		Speed:   1.3,
	}); err != nil {
		t.Fatalf("UpdateOutcome e1 failed: %v", err)
	}

	// Transition e2 -> DroppedStale
	if err := mgr.UpdateOutcome(ctx, "msg-2", OutcomeUpdate{
		Spoken:        false,
		Outcome:       OutcomeDroppedStale,
		OutcomeDetail: "Exceeded 30s queue max age",
	}); err != nil {
		t.Fatalf("UpdateOutcome e2 failed: %v", err)
	}

	// Verify webhook sink received all 3 appends and no-op'd on UpdateOutcome/Query/Prune
	if webhook.Count() != 3 {
		t.Errorf("expected webhook sink to receive 3 appends, got %d", webhook.Count())
	}
	if _, err := webhook.Query(ctx, QueryFilter{}); err != nil {
		t.Errorf("expected BaseSink.Query no-op nil error, got %v", err)
	}
	if _, err := webhook.Prune(ctx, RetentionPolicy{ChatRetentionDays: 7}); err != nil {
		t.Errorf("expected BaseSink.Prune no-op nil error, got %v", err)
	}

	// Verify Live Tail pub/sub received 3 appends + 2 outcome updates = 5 events
	if len(liveEvents) != 5 {
		t.Errorf("expected 5 live tail events, got %d", len(liveEvents))
	}

	// Query Spoken Only
	spokenRes, err := mgr.Query(ctx, QueryFilter{
		OutcomeMode: FilterOutcomeSpokenOnly,
		Retention:   RetentionPolicy{Now: baseTime.Add(time.Hour)},
	})
	if err != nil {
		t.Fatalf("Query SpokenOnly failed: %v", err)
	}
	if spokenRes.TotalCount != 1 || len(spokenRes.Entries) != 1 || spokenRes.Entries[0].ID != "msg-1" {
		t.Fatalf("expected only msg-1 in SpokenOnly, got %+v", spokenRes)
	}
	if !spokenRes.Entries[0].Spoken || !spokenRes.Entries[0].PassedFilters || spokenRes.Entries[0].Speed != 1.3 {
		t.Errorf("unexpected msg-1 state: %+v", spokenRes.Entries[0])
	}
	if len(spokenRes.Entries[0].Emotes) != 1 || spokenRes.Entries[0].Emotes[0].Name != "Kappa" || spokenRes.Entries[0].Emotes[0].ID != "25" {
		t.Errorf("expected persisted Kappa EmoteSpan on msg-1, got %+v", spokenRes.Entries[0].Emotes)
	}

	// Query PassedFilters (should include both msg-1 Spoken and msg-2 DroppedStale, excluding msg-3 DroppedBot)
	passedRes, err := mgr.Query(ctx, QueryFilter{
		OutcomeMode: FilterOutcomePassedFilters,
		Retention:   RetentionPolicy{Now: baseTime.Add(time.Hour)},
	})
	if err != nil {
		t.Fatalf("Query PassedFilters failed: %v", err)
	}
	if passedRes.TotalCount != 2 {
		t.Errorf("expected 2 entries in PassedFilters, got %d", passedRes.TotalCount)
	}

	// Query DroppedQueue (should return only msg-2)
	droppedQueueRes, err := mgr.Query(ctx, QueryFilter{
		OutcomeMode: FilterOutcomeDroppedQueue,
		Retention:   RetentionPolicy{Now: baseTime.Add(time.Hour)},
	})
	if err != nil {
		t.Fatalf("Query DroppedQueue failed: %v", err)
	}
	if droppedQueueRes.TotalCount != 1 || droppedQueueRes.Entries[0].ID != "msg-2" {
		t.Errorf("expected msg-2 in DroppedQueue, got %+v", droppedQueueRes.Entries)
	}

	// Query by Unique UserID ("UC_BOB_99")
	userRes, err := mgr.Query(ctx, QueryFilter{
		UserQuery: "UC_BOB_99",
		Retention: RetentionPolicy{Now: baseTime.Add(time.Hour)},
	})
	if err != nil {
		t.Fatalf("Query by UserID failed: %v", err)
	}
	if userRes.TotalCount != 1 || userRes.Entries[0].UserName != "bob_yt" {
		t.Errorf("expected bob_yt when searching by UserID UC_BOB_99, got %+v", userRes.Entries)
	}

	// DistinctChannels
	channels, err := mgr.DistinctChannels(ctx, "")
	if err != nil {
		t.Fatalf("DistinctChannels failed: %v", err)
	}
	if len(channels) != 2 {
		t.Errorf("expected 2 distinct channels, got %v", channels)
	}

	// Query by Platform (case/whitespace insensitive) and equal Chat/Event RetentionDays
	for _, platInput := range []string{"twitch", "Twitch", " TWITCH "} {
		platRes, err := mgr.Query(ctx, QueryFilter{
			Platform: platInput,
			Retention: RetentionPolicy{
				ChatRetentionDays:  90,
				EventRetentionDays: 90,
				Now:                baseTime.Add(time.Hour),
			},
		})
		if err != nil {
			t.Fatalf("Query by platform %q failed: %v", platInput, err)
		}
		if platRes.TotalCount != 2 {
			t.Errorf("expected 2 entries for platform %q, got %d", platInput, platRes.TotalCount)
		}
	}

	allPlatRes, err := mgr.Query(ctx, QueryFilter{
		Platform:  "All Platforms",
		Retention: RetentionPolicy{Now: baseTime.Add(time.Hour)},
	})
	if err != nil {
		t.Fatalf("Query by platform 'All Platforms' failed: %v", err)
	}
	if allPlatRes.TotalCount != 3 {
		t.Errorf("expected 3 entries for 'All Platforms', got %d", allPlatRes.TotalCount)
	}
}

func TestDynamicCreatedAtRetentionIncreaseAndPrune(t *testing.T) {
	ctx := context.Background()
	sqlBackend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend(:memory:) failed: %v", err)
	}
	defer func() { _ = sqlBackend.Close() }()

	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)

	entries := []*Entry{
		{
			ID:            "chat-5d",
			CreatedAt:     now.AddDate(0, 0, -5),
			Platform:      "twitch",
			Channel:       "chan1",
			Kind:          "message",
			IsPaidOrEvent: false,
			UserID:        "u1",
			UserName:      "user1",
			DisplayName:   "User1",
			RawText:       "5 days ago chat",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       OutcomeSpoken,
		},
		{
			ID:            "chat-15d",
			CreatedAt:     now.AddDate(0, 0, -15),
			Platform:      "twitch",
			Channel:       "chan1",
			Kind:          "message",
			IsPaidOrEvent: false,
			UserID:        "u2",
			UserName:      "user2",
			DisplayName:   "User2",
			RawText:       "15 days ago chat",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       OutcomeSpoken,
		},
		{
			ID:            "chat-40d",
			CreatedAt:     now.AddDate(0, 0, -40),
			Platform:      "twitch",
			Channel:       "chan1",
			Kind:          "message",
			IsPaidOrEvent: false,
			UserID:        "u3",
			UserName:      "user3",
			DisplayName:   "User3",
			RawText:       "40 days ago chat",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       OutcomeSpoken,
		},
		{
			ID:            "sub-40d",
			CreatedAt:     now.AddDate(0, 0, -40),
			Platform:      "twitch",
			Channel:       "chan1",
			Kind:          "sub",
			IsPaidOrEvent: true,
			UserID:        "u4",
			UserName:      "user4",
			DisplayName:   "User4",
			RawText:       "40 days ago subscription",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       OutcomeSpoken,
		},
	}

	for _, e := range entries {
		if err := sqlBackend.Append(ctx, e); err != nil {
			t.Fatalf("Append %s failed: %v", e.ID, err)
		}
	}

	// If retention policy is 7 days for chat and 90 days for events, read-time cutoff hides chat-15d and chat-40d
	res7d, err := sqlBackend.Query(ctx, QueryFilter{
		Retention: RetentionPolicy{
			ChatRetentionDays:  7,
			EventRetentionDays: 90,
			Now:                now,
		},
	})
	if err != nil {
		t.Fatalf("Query with 7d policy failed: %v", err)
	}
	if res7d.TotalCount != 2 {
		t.Errorf("expected 2 visible entries under 7d chat / 90d event policy (chat-5d and sub-40d), got %d", res7d.TotalCount)
	}

	// If the user increases ChatRetentionDays from 7 to 30 before pruning, chat-15d is immediately visible and preserved!
	policy30d := RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
		Now:                now,
	}
	res30d, err := sqlBackend.Query(ctx, QueryFilter{
		Retention: policy30d,
	})
	if err != nil {
		t.Fatalf("Query with 30d policy failed: %v", err)
	}
	if res30d.TotalCount != 3 {
		t.Errorf("expected 3 visible entries when ChatRetentionDays increased to 30 (chat-5d, chat-15d, sub-40d), got %d", res30d.TotalCount)
	}

	// Prune with 30d chat / 90d event policy: only chat-40d should be deleted; sub-40d is kept
	deleted, err := sqlBackend.Prune(ctx, policy30d)
	if err != nil {
		t.Fatalf("Prune failed: %v", err)
	}
	if deleted != 1 {
		t.Errorf("expected exactly 1 row (chat-40d) pruned, got %d", deleted)
	}

	// Query with 0 (unlimited) retention to verify physical rows remaining
	resAll, err := sqlBackend.Query(ctx, QueryFilter{})
	if err != nil {
		t.Fatalf("Query all failed: %v", err)
	}
	if resAll.TotalCount != 3 {
		t.Errorf("expected 3 physical rows remaining after prune, got %d", resAll.TotalCount)
	}
}

func TestSQLiteKindFilter(t *testing.T) {
	ctx := context.Background()
	sqlBackend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	defer func() { _ = sqlBackend.Close() }()

	now := time.Now().UTC()
	kinds := []string{"message", "follow", "sub", "resub", "gift_sub", "cheer", "gift", "super_chat", "super_sticker", "raid", "redemption", "moderation"}
	for i, k := range kinds {
		err := sqlBackend.Append(ctx, &Entry{
			ID:            fmt.Sprintf("id-%d-%s", i, k),
			CreatedAt:     now.Add(time.Duration(i) * time.Second),
			Platform:      "twitch",
			Channel:       "mrpoundsign",
			Kind:          k,
			IsPaidOrEvent: k != "message" && k != "moderation",
			UserID:        "u1",
			UserName:      "viewer",
			DisplayName:   "Viewer",
			RawText:       "event " + k,
			Outcome:       OutcomeSpoken,
		})
		if err != nil {
			t.Fatalf("Append(%s): %v", k, err)
		}
	}

	cases := []struct {
		kindFilter string
		wantCount  int
	}{
		{"all", 12},
		{"chat", 1},
		{"alerts", 10},
		{"follow", 1},
		{"sub", 3},
		{"cheer", 4},
		{"raid", 1},
		{"redemption", 1},
		{"moderation", 1},
	}

	for _, tc := range cases {
		res, err := sqlBackend.Query(ctx, QueryFilter{KindFilter: tc.kindFilter})
		if err != nil {
			t.Fatalf("Query(KindFilter=%q): %v", tc.kindFilter, err)
		}
		if res.TotalCount != tc.wantCount {
			t.Errorf("KindFilter=%q: got %d entries, want %d", tc.kindFilter, res.TotalCount, tc.wantCount)
		}
	}
}

func TestSQLiteSTTFilteringAndSummaryParity(t *testing.T) {
	ctx := context.Background()
	sqlBackend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	defer func() { _ = sqlBackend.Close() }()

	now := time.Now().UTC()
	entries := []Entry{
		{
			ID:            "msg-twitch",
			CreatedAt:     now.Add(1 * time.Second),
			Platform:      "twitch",
			Channel:       "streamer",
			Kind:          "message",
			UserID:        "u1",
			UserName:      "alice",
			DisplayName:   "Alice",
			RawText:       "hello stream",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       OutcomeSpoken,
		},
		{
			ID:            "msg-youtube",
			CreatedAt:     now.Add(2 * time.Second),
			Platform:      "youtube",
			Channel:       "streamer",
			Kind:          "message",
			UserID:        "u2",
			UserName:      "bob",
			DisplayName:   "Bob",
			RawText:       "hey from yt",
			PassedFilters: false,
			Spoken:        false,
			Outcome:       OutcomeDroppedReadRules,
		},
		{
			ID:            "sub-twitch",
			CreatedAt:     now.Add(3 * time.Second),
			Platform:      "twitch",
			Channel:       "streamer",
			Kind:          "sub",
			IsPaidOrEvent: true,
			UserID:        "u3",
			UserName:      "carol",
			DisplayName:   "Carol",
			RawText:       "subscribed",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       OutcomeSpoken,
		},
		{
			ID:            "stt-1",
			CreatedAt:     now.Add(4 * time.Second),
			Platform:      "stt",
			Kind:          "stt",
			IsPaidOrEvent: false,
			RawText:       "testing voice subtitles",
			SourceLang:    "en",
			PassedFilters: false,
			Spoken:        false,
			Outcome:       OutcomeSTT,
			OutcomeDetail: "en • 120ms",
		},
	}
	for i := range entries {
		if err := sqlBackend.Append(ctx, &entries[i]); err != nil {
			t.Fatalf("Append(%s): %v", entries[i].ID, err)
		}
	}

	assertParity := func(name string, f QueryFilter, wantIDs ...string) {
		t.Helper()
		res, err := sqlBackend.Query(ctx, f)
		if err != nil {
			t.Fatalf("%s: SQLite Query failed: %v", name, err)
		}
		gotSQL := make([]string, len(res.Entries))
		for i, e := range res.Entries {
			gotSQL[i] = e.ID
		}
		var gotMem []string
		for _, entry := range slices.Backward(entries) {
			if EntryMatchesFilter(entry, f) {
				gotMem = append(gotMem, entry.ID)
			}
		}
		if len(gotSQL) != len(wantIDs) {
			t.Fatalf("%s: SQL got %v, want %v", name, gotSQL, wantIDs)
		}
		for i := range wantIDs {
			if gotSQL[i] != wantIDs[i] {
				t.Fatalf("%s: SQL got %v, want %v", name, gotSQL, wantIDs)
			}
		}
		if len(gotMem) != len(gotSQL) {
			t.Fatalf("%s: parity mismatch SQL=%v vs Mem=%v", name, gotSQL, gotMem)
		}
		for i := range gotSQL {
			if gotMem[i] != gotSQL[i] {
				t.Fatalf("%s: parity mismatch at %d SQL=%v vs Mem=%v", name, i, gotSQL, gotMem)
			}
		}
	}

	assertParity("default excludes stt", QueryFilter{}, "sub-twitch", "msg-youtube", "msg-twitch")
	assertParity("show_stt all types", QueryFilter{ShowSTT: true}, "stt-1", "sub-twitch", "msg-youtube", "msg-twitch")
	assertParity("show_stt chat only", QueryFilter{ShowSTT: true, KindFilter: "chat"}, "stt-1", "msg-youtube", "msg-twitch")
	assertParity("show_stt with twitch platform", QueryFilter{ShowSTT: true, Platform: "twitch"}, "stt-1", "sub-twitch", "msg-twitch")
	assertParity("show_stt=false with twitch platform", QueryFilter{ShowSTT: false, Platform: "twitch"}, "sub-twitch", "msg-twitch")
	assertParity("kind=stt ignores show_stt=false and platform", QueryFilter{ShowSTT: false, Platform: "twitch", KindFilter: "stt"}, "stt-1")
	assertParity("alerts excludes stt even with show_stt", QueryFilter{ShowSTT: true, KindFilter: "alerts"}, "sub-twitch")
	assertParity("filtered_out excludes stt even with show_stt", QueryFilter{ShowSTT: true, OutcomeMode: FilterOutcomeFilteredOut}, "msg-youtube")
	assertParity("spoken_only excludes stt even with show_stt", QueryFilter{ShowSTT: true, OutcomeMode: FilterOutcomeSpokenOnly}, "sub-twitch", "msg-twitch")
	assertParity("passed_filters excludes stt even with show_stt", QueryFilter{ShowSTT: true, OutcomeMode: FilterOutcomePassedFilters}, "sub-twitch", "msg-twitch")
	assertParity("dropped_queue excludes stt even with show_stt", QueryFilter{ShowSTT: true, OutcomeMode: FilterOutcomeDroppedQueue})
	assertParity("moderation excludes stt even with show_stt", QueryFilter{ShowSTT: true, OutcomeMode: FilterOutcomeModeration})
	assertParity("text search matches stt when show_stt=true", QueryFilter{ShowSTT: true, TextQuery: "subtitles"}, "stt-1")

	sum, err := sqlBackend.Summarize(ctx, QueryFilter{ShowSTT: true})
	if err != nil {
		t.Fatalf("Summarize failed: %v", err)
	}
	if sum.TotalSubs != 1 {
		t.Fatalf("expected TotalSubs=1, got %+v", sum)
	}
	sumSTT, err := sqlBackend.Summarize(ctx, QueryFilter{KindFilter: "stt"})
	if err != nil {
		t.Fatalf("Summarize(stt) failed: %v", err)
	}
	if sumSTT.TotalSubs != 0 {
		t.Fatalf("expected empty summary for kind=stt, got %+v", sumSTT)
	}
}

func TestPreMigrationBackupAndRotation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "events.db")

	// 1. Manually create a v0 legacy database without stream_sessions or new columns
	rawDB, err := sql.Open("sqlite", dbFile)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	legacyDDL := `
CREATE TABLE event_logs (
	id              TEXT PRIMARY KEY,
	created_at      INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL,
	platform        TEXT NOT NULL,
	channel         TEXT NOT NULL,
	kind            TEXT NOT NULL,
	is_paid_event   INTEGER NOT NULL DEFAULT 0,
	user_id         TEXT NOT NULL,
	user_name       TEXT NOT NULL,
	display_name    TEXT NOT NULL,
	roles_json      TEXT NOT NULL DEFAULT '[]',
	raw_text        TEXT NOT NULL DEFAULT '',
	spoken_text     TEXT NOT NULL DEFAULT '',
	voice_id        TEXT NOT NULL DEFAULT '',
	speed           REAL NOT NULL DEFAULT 1.0,
	amount          REAL NOT NULL DEFAULT 0,
	currency        TEXT NOT NULL DEFAULT '',
	months          INTEGER NOT NULL DEFAULT 0,
	count           INTEGER NOT NULL DEFAULT 0,
	passed_filters  INTEGER NOT NULL DEFAULT 0,
	spoken          INTEGER NOT NULL DEFAULT 0,
	outcome         TEXT NOT NULL,
	outcome_detail  TEXT NOT NULL DEFAULT ''
);
`
	if _, err := rawDB.Exec(legacyDDL); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}

	t1 := time.Date(2026, 10, 15, 18, 0, 0, 0, time.UTC)
	t2 := t1.Add(20 * time.Minute)
	// t3 is 5 hours later -> should be split into a second backfilled historical session under 4-hour rule
	t3 := t1.Add(5 * time.Hour)

	insertLegacy := `
INSERT INTO event_logs (id, created_at, updated_at, platform, channel, kind, is_paid_event, user_id, user_name, display_name, raw_text, amount, currency, count, passed_filters, spoken, outcome)
VALUES (?, ?, ?, ?, ?, ?, ?, 'u1', 'alice', 'Alice', ?, ?, ?, ?, 1, 1, 'spoken');`

	if _, err := rawDB.Exec(insertLegacy, "leg-1", t1.UnixMilli(), t1.UnixMilli(), "twitch", "mrpoundsign", "chat", 0, "hello world", 0, "", 0); err != nil {
		t.Fatalf("insert leg-1: %v", err)
	}
	if _, err := rawDB.Exec(insertLegacy, "leg-2", t2.UnixMilli(), t2.UnixMilli(), "tiktok", "mrpoundsign", "gift", 1, "Heart Me", 10, "Diamonds", 2); err != nil {
		t.Fatalf("insert leg-2: %v", err)
	}
	if _, err := rawDB.Exec(insertLegacy, "leg-3", t3.UnixMilli(), t3.UnixMilli(), "youtube", "@mrpoundsign", "super_chat", 1, "Great stream!", 5.0, "USD", 1); err != nil {
		t.Fatalf("insert leg-3: %v", err)
	}
	_ = rawDB.Close()

	// 2. Open with NewSQLiteBackend -> should create 1 backup file and migrate to v1
	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend on legacy DB failed: %v", err)
	}

	backups, err := ListBackups(dbFile)
	if err != nil {
		t.Fatalf("ListBackups failed: %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("expected 1 backup file after first migration, got %d (%v)", len(backups), backups)
	}

	// Verify the backup file is a valid standalone SQLite database with the original 3 rows
	bakDB, err := sql.Open("sqlite", backups[0])
	if err != nil {
		t.Fatalf("open backup DB: %v", err)
	}
	var bakCount int
	if err := bakDB.QueryRow(`SELECT COUNT(*) FROM event_logs;`).Scan(&bakCount); err != nil {
		t.Fatalf("count rows in backup DB: %v", err)
	}
	_ = bakDB.Close()
	if bakCount != 3 {
		t.Errorf("expected 3 rows in backup DB, got %d", bakCount)
	}

	// Verify backfilled sessions: (leg-1, leg-2) in session 1, (leg-3) in session 2
	sessions, err := backend.ListSessions(ctx, 10)
	if err != nil {
		t.Fatalf("ListSessions failed: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("expected 2 backfilled historical stream sessions, got %d: %+v", len(sessions), sessions)
	}

	// Verify migrated columns on leg-2 (gift): ItemName="Heart Me", UnitAmount=5.0
	res, err := backend.Query(ctx, QueryFilter{})
	if err != nil {
		t.Fatalf("Query migrated DB failed: %v", err)
	}
	if res.TotalCount != 3 {
		t.Fatalf("expected 3 migrated entries, got %d", res.TotalCount)
	}
	var foundGift, foundChat bool
	for _, e := range res.Entries {
		switch e.ID {
		case "leg-1":
			foundChat = true
			if e.Kind != "message" {
				t.Errorf("expected leg-1 kind normalized from 'chat' to 'message', got %q", e.Kind)
			}
			if e.SessionID <= 0 {
				t.Errorf("expected leg-1 to have backfilled SessionID > 0, got %d", e.SessionID)
			}
		case "leg-2":
			foundGift = true
			if e.ItemName != "Heart Me" {
				t.Errorf("expected leg-2 ItemName backfilled to 'Heart Me', got %q", e.ItemName)
			}
			if e.UnitAmount != 5.0 {
				t.Errorf("expected leg-2 UnitAmount backfilled to 5.0 (10/2), got %v", e.UnitAmount)
			}
		}
	}
	if !foundChat || !foundGift {
		t.Errorf("missing expected migrated entries (foundChat=%v, foundGift=%v)", foundChat, foundGift)
	}
	_ = backend.Close()

	// 3. Re-opening an already-migrated DB should NOT create an extra backup
	backend2, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("second NewSQLiteBackend failed: %v", err)
	}
	_ = backend2.Close()

	backupsAfterNoOp, err := ListBackups(dbFile)
	if err != nil {
		t.Fatalf("ListBackups failed: %v", err)
	}
	if len(backupsAfterNoOp) != 1 {
		t.Fatalf("expected still 1 backup file when no migration needed, got %d", len(backupsAfterNoOp))
	}

	// 4. Simulate 6 more version upgrades (total 7 backups triggered) -> rotation must keep only the newest 5
	for i := range 6 {
		rDB, err := sql.Open("sqlite", dbFile)
		if err != nil {
			t.Fatalf("open raw db #%d: %v", i, err)
		}
		if _, err := rDB.Exec(`PRAGMA user_version = 0;`); err != nil {
			t.Fatalf("reset user_version #%d: %v", i, err)
		}
		_ = rDB.Close()

		b, err := NewSQLiteBackend(dbFile)
		if err != nil {
			t.Fatalf("NewSQLiteBackend rotation #%d failed: %v", i, err)
		}
		_ = b.Close()
	}

	rotatedBackups, err := ListBackups(dbFile)
	if err != nil {
		t.Fatalf("ListBackups after rotation failed: %v", err)
	}
	if len(rotatedBackups) != maxDBBackups {
		t.Fatalf("expected exactly %d backups kept after rotation, got %d (%v)", maxDBBackups, len(rotatedBackups), rotatedBackups)
	}
	// The very first backup should have been pruned
	if rotatedBackups[0] == backups[0] {
		t.Errorf("expected oldest backup %q to be pruned, but it is still present in %v", backups[0], rotatedBackups)
	}
}

func TestV2ToV3MigrationHistoricalUnassignedSessions(t *testing.T) {
	ctx := context.Background()
	dbFile := filepath.Join(t.TempDir(), "events_v2.db")

	// 1. Manually create a v2 database with user_version = 2 and an existing session
	rawDB, err := sql.Open("sqlite", dbFile)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}

	// Create tables matching v2 schema
	if _, err := rawDB.Exec(sqliteBaseTablesSchema); err != nil {
		t.Fatalf("create base tables: %v", err)
	}
	if _, err := rawDB.Exec(sqliteIndexesSchema); err != nil {
		t.Fatalf("create indexes: %v", err)
	}
	if _, err := rawDB.Exec(sqliteFTSSchema); err != nil {
		t.Fatalf("create fts schema: %v", err)
	}
	if _, err := rawDB.Exec(`PRAGMA user_version = 2;`); err != nil {
		t.Fatalf("set user_version = 2: %v", err)
	}

	// Insert Session 1 (ended)
	tSess1Start := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	tSess1End := tSess1Start.Add(2 * time.Hour)
	if _, err := rawDB.Exec(
		`INSERT INTO stream_sessions (id, started_at, ended_at, platforms_json, channels_json) VALUES (1, ?, ?, '["twitch"]', '["mrpoundsign"]');`,
		tSess1Start.UnixMilli(), tSess1End.UnixMilli(),
	); err != nil {
		t.Fatalf("insert session 1: %v", err)
	}

	// Insert event in Session 1
	insertEvent := `
INSERT INTO event_logs (
	id, session_id, created_at, updated_at, platform, channel, kind, is_paid_event,
	user_id, user_name, display_name, roles_json, raw_text, emotes_json, spoken_text,
	voice_id, speed, amount, unit_amount, currency, item_name, sub_tier, recipient,
	reward_id, reward_title, months, count, passed_filters, spoken, outcome, outcome_detail
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'uid', 'user', 'User', '[]', 'msg', '[]', 'spoken', '', 1.0, 0, 0, '', '', '', '', '', '', 0, 0, 1, 1, 'spoken', '');`

	if _, err := rawDB.Exec(insertEvent, "sess1-ev", 1, tSess1Start.Add(10*time.Minute).UnixMilli(), tSess1Start.Add(10*time.Minute).UnixMilli(), "twitch", "mrpoundsign", "message", 0); err != nil {
		t.Fatalf("insert sess1-ev: %v", err)
	}

	// Insert unassigned events (session_id = 0):
	// Cluster A:
	//   u1: t0 (10/19 10:00)
	//   u2: t0 + 1 hr (10/19 11:00) - gap 1h < 4h
	//   u3: t0 + 3 hr (10/19 13:00) - gap 2h < 4h -> should all be in Cluster A
	// Cluster B:
	//   u4: t0 + 8 hr (10/19 18:00) - gap 5h > 4h -> should start new Cluster B
	//   u5: t0 + 9 hr (10/19 19:00) - gap 1h < 4h -> in Cluster B
	t0 := time.Date(2026, 10, 19, 10, 0, 0, 0, time.UTC)
	u1Time := t0
	u2Time := t0.Add(1 * time.Hour)
	u3Time := t0.Add(3 * time.Hour)
	u4Time := t0.Add(8 * time.Hour)
	u5Time := t0.Add(9 * time.Hour)

	if _, err := rawDB.Exec(insertEvent, "u-1", 0, u1Time.UnixMilli(), u1Time.UnixMilli(), "twitch", "mrpoundsign", "message", 0); err != nil {
		t.Fatalf("insert u-1: %v", err)
	}
	if _, err := rawDB.Exec(insertEvent, "u-2", 0, u2Time.UnixMilli(), u2Time.UnixMilli(), "twitch", "mrpoundsign", "message", 0); err != nil {
		t.Fatalf("insert u-2: %v", err)
	}
	if _, err := rawDB.Exec(insertEvent, "u-3", 0, u3Time.UnixMilli(), u3Time.UnixMilli(), "tiktok", "@mrpoundsign", "gift", 1); err != nil {
		t.Fatalf("insert u-3: %v", err)
	}
	if _, err := rawDB.Exec(insertEvent, "u-4", 0, u4Time.UnixMilli(), u4Time.UnixMilli(), "kick", "mrpoundsign", "message", 0); err != nil {
		t.Fatalf("insert u-4: %v", err)
	}
	if _, err := rawDB.Exec(insertEvent, "u-5", 0, u5Time.UnixMilli(), u5Time.UnixMilli(), "kick", "mrpoundsign", "sub", 1); err != nil {
		t.Fatalf("insert u-5: %v", err)
	}
	_ = rawDB.Close()

	// 2. Open with NewSQLiteBackend -> triggers v2->v3 migration
	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend on v2 DB failed: %v", err)
	}
	defer func() { _ = backend.Close() }()

	// Verify pre-migration backup was created for v2
	backups, err := ListBackups(dbFile)
	if err != nil {
		t.Fatalf("ListBackups failed: %v", err)
	}
	if len(backups) != 1 || !strings.Contains(backups[0], "-v2.db") {
		t.Fatalf("expected 1 v2 backup file, got %v", backups)
	}

	// Verify user_version is now currentSchemaVersion (4)
	var userVer int
	if err := backend.db.QueryRow(`PRAGMA user_version;`).Scan(&userVer); err != nil {
		t.Fatalf("query user_version: %v", err)
	}
	if userVer != currentSchemaVersion {
		t.Errorf("expected user_version=%d, got %d", currentSchemaVersion, userVer)
	}

	// Verify sessions: should be 3 total (1 existing + 2 backfilled)
	sessions, err := backend.ListSessions(ctx, 10)
	if err != nil {
		t.Fatalf("ListSessions failed: %v", err)
	}
	if len(sessions) != 3 {
		t.Fatalf("expected 3 stream sessions, got %d: %+v", len(sessions), sessions)
	}

	// Verify events are correctly assigned
	res, err := backend.Query(ctx, QueryFilter{})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if res.TotalCount != 6 {
		t.Fatalf("expected 6 total entries, got %d", res.TotalCount)
	}

	sessMap := make(map[string]int64)
	for _, e := range res.Entries {
		sessMap[e.ID] = e.SessionID
	}

	if sessMap["sess1-ev"] != 1 {
		t.Errorf("expected sess1-ev session_id=1, got %d", sessMap["sess1-ev"])
	}
	sessA := sessMap["u-1"]
	if sessA <= 1 {
		t.Errorf("expected u-1 to be assigned to new session > 1, got %d", sessA)
	}
	if sessMap["u-2"] != sessA {
		t.Errorf("expected u-2 to share session %d with u-1, got %d", sessA, sessMap["u-2"])
	}
	if sessMap["u-3"] != sessA {
		t.Errorf("expected u-3 to share session %d with u-1, got %d", sessA, sessMap["u-3"])
	}

	sessB := sessMap["u-4"]
	if sessB <= sessA {
		t.Errorf("expected u-4 to be in distinct session > %d, got %d", sessA, sessB)
	}
	if sessMap["u-5"] != sessB {
		t.Errorf("expected u-5 to share session %d with u-4, got %d", sessB, sessMap["u-5"])
	}
}

func TestRecoverOpenSessionsOnStartup(t *testing.T) {
	ctx := context.Background()
	dbFile := filepath.Join(t.TempDir(), "events.db")

	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}

	tStart := time.Date(2026, 10, 19, 10, 0, 0, 0, time.UTC)
	sess1, err := backend.StartSession(ctx, tStart, "twitch", "mrpoundsign")
	if err != nil {
		t.Fatalf("StartSession 1 failed: %v", err)
	}
	if !sess1.EndedAt.IsZero() {
		t.Fatalf("expected active session to have zero EndedAt, got %v", sess1.EndedAt)
	}

	tEvent1 := tStart.Add(15 * time.Minute)
	tEvent2 := tStart.Add(42 * time.Minute)

	for i, ts := range []time.Time{tEvent1, tEvent2} {
		if err := backend.Append(ctx, &Entry{
			ID:        fmt.Sprintf("ev-%d", i+1),
			SessionID: sess1.ID,
			CreatedAt: ts,
			Platform:  "twitch",
			Channel:   "mrpoundsign",
			Kind:      "message",
			UserID:    "u1",
			UserName:  "chatter",
			RawText:   "msg",
			Outcome:   OutcomeSpoken,
		}); err != nil {
			t.Fatalf("Append ev-%d: %v", i+1, err)
		}
	}

	// Simulate crash/exit without calling EndSession, then re-open
	_ = backend.Close()

	reopened, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("reopen NewSQLiteBackend failed: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	sessions, err := reopened.ListSessions(ctx, 10)
	if err != nil {
		t.Fatalf("ListSessions after recovery failed: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	if !sessions[0].EndedAt.Equal(tEvent2) {
		t.Errorf("expected unclosed session to recover EndedAt=%v (last event time), got %v", tEvent2, sessions[0].EndedAt)
	}
}

func TestStreamSessionLifecycleAndSummarize(t *testing.T) {
	ctx := context.Background()
	backend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	defer func() { _ = backend.Close() }()

	mgr := NewManager(RetentionPolicy{}, backend)
	defer func() { _ = mgr.Close() }()

	tStart := time.Date(2026, 10, 19, 14, 0, 0, 0, time.UTC)
	sess, err := mgr.StartSession(ctx, tStart, "Twitch", "mrpoundsign")
	if err != nil {
		t.Fatalf("StartSession failed: %v", err)
	}
	if err := mgr.AddSessionPlatform(ctx, sess.ID, "TikTok", "@mrpoundsign"); err != nil {
		t.Fatalf("AddSessionPlatform failed: %v", err)
	}
	// Duplicate call should be idempotent
	if err := mgr.AddSessionPlatform(ctx, sess.ID, "twitch", "mrpoundsign"); err != nil {
		t.Fatalf("AddSessionPlatform duplicate failed: %v", err)
	}

	events := []*Entry{
		{
			ID: "s-sub", SessionID: sess.ID, CreatedAt: tStart.Add(1 * time.Minute),
			Platform: "twitch", Channel: "mrpoundsign", Kind: "sub", IsPaidOrEvent: true,
			UserID: "u1", UserName: "subber1", SubTier: "Tier 1", Months: 1, Count: 1, Outcome: OutcomeSpoken,
		},
		{
			ID: "s-resub", SessionID: sess.ID, CreatedAt: tStart.Add(2 * time.Minute),
			Platform: "twitch", Channel: "mrpoundsign", Kind: "resub", IsPaidOrEvent: true,
			UserID: "u2", UserName: "subber2", SubTier: "Prime", Months: 6, Count: 1, Outcome: OutcomeSpoken,
		},
		{
			ID: "s-giftsub", SessionID: sess.ID, CreatedAt: tStart.Add(3 * time.Minute),
			Platform: "twitch", Channel: "mrpoundsign", Kind: "gift_sub", IsPaidOrEvent: true,
			UserID: "u3", UserName: "gifter", Count: 5, Outcome: OutcomeSpoken,
		},
		{
			ID: "s-cheer", SessionID: sess.ID, CreatedAt: tStart.Add(4 * time.Minute),
			Platform: "twitch", Channel: "mrpoundsign", Kind: "cheer", IsPaidOrEvent: true,
			UserID: "u4", UserName: "cheerer", Amount: 500, Currency: "bits", Outcome: OutcomeSpoken,
		},
		{
			ID: "s-ttgift", SessionID: sess.ID, CreatedAt: tStart.Add(5 * time.Minute),
			Platform: "tiktok", Channel: "@mrpoundsign", Kind: "gift", IsPaidOrEvent: true,
			UserID: "u5", UserName: "ttfan", ItemName: "Heart Me", UnitAmount: 1, Amount: 10, Count: 10, Currency: "Diamonds", Outcome: OutcomeSpoken,
		},
		{
			ID: "s-kickgift", SessionID: sess.ID, CreatedAt: tStart.Add(6 * time.Minute),
			Platform: "kick", Channel: "mrpoundsign", Kind: "gift", IsPaidOrEvent: true,
			UserID: "u6", UserName: "kickfan", ItemName: "Kicks", UnitAmount: 1, Amount: 250, Count: 250, Currency: "Kicks", Outcome: OutcomeSpoken,
		},
		{
			ID: "s-superchat", SessionID: sess.ID, CreatedAt: tStart.Add(7 * time.Minute),
			Platform: "youtube", Channel: "@mrpoundsign", Kind: "super_chat", IsPaidOrEvent: true,
			UserID: "u7", UserName: "ytfan", Amount: 20.0, Currency: "USD", Outcome: OutcomeSpoken,
		},
		{
			ID: "s-supersticker", SessionID: sess.ID, CreatedAt: tStart.Add(8 * time.Minute),
			Platform: "youtube", Channel: "@mrpoundsign", Kind: "super_sticker", IsPaidOrEvent: true,
			UserID: "u8", UserName: "ytfan2", Amount: 5.0, Currency: "USD", Outcome: OutcomeSpoken,
		},
		{
			ID: "s-raid", SessionID: sess.ID, CreatedAt: tStart.Add(9 * time.Minute),
			Platform: "twitch", Channel: "mrpoundsign", Kind: "raid", IsPaidOrEvent: true,
			UserID: "u9", UserName: "raider", Count: 42, Outcome: OutcomeSpoken,
		},
		{
			ID: "s-follow", SessionID: sess.ID, CreatedAt: tStart.Add(10 * time.Minute),
			Platform: "tiktok", Channel: "@mrpoundsign", Kind: "follow", IsPaidOrEvent: true,
			UserID: "u10", UserName: "follower1", Outcome: OutcomeSpoken,
		},
		{
			ID: "s-redemption", SessionID: sess.ID, CreatedAt: tStart.Add(11 * time.Minute),
			Platform: "twitch", Channel: "mrpoundsign", Kind: "redemption", IsPaidOrEvent: true,
			UserID: "u11", UserName: "redeemer", RewardTitle: "Hydrate", Amount: 100, Currency: "points", Outcome: OutcomeSpoken,
		},
	}

	for _, ev := range events {
		if err := mgr.Append(ctx, ev); err != nil {
			t.Fatalf("Append(%s) failed: %v", ev.ID, err)
		}
	}

	tEnd := tStart.Add(2 * time.Hour)
	if err := mgr.EndSession(ctx, sess.ID, tEnd); err != nil {
		t.Fatalf("EndSession failed: %v", err)
	}

	sessions, err := mgr.ListSessions(ctx, 10)
	if err != nil {
		t.Fatalf("ListSessions failed: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	if len(sessions[0].Platforms) != 2 || sessions[0].Platforms[0] != "twitch" || sessions[0].Platforms[1] != "tiktok" {
		t.Errorf("unexpected session platforms: %v", sessions[0].Platforms)
	}
	if !sessions[0].EndedAt.Equal(tEnd) {
		t.Errorf("expected session EndedAt=%v, got %v", tEnd, sessions[0].EndedAt)
	}

	res, err := mgr.Query(ctx, QueryFilter{SessionID: sess.ID})
	if err != nil {
		t.Fatalf("Query by SessionID failed: %v", err)
	}
	if res.TotalCount != len(events) {
		t.Errorf("expected %d events in session, got %d", len(events), res.TotalCount)
	}

	sum := res.Summary
	if sum.TotalSubs != 2 {
		t.Errorf("TotalSubs: got %d, want 2", sum.TotalSubs)
	}
	if sum.TotalGiftSubs != 5 {
		t.Errorf("TotalGiftSubs: got %d, want 5", sum.TotalGiftSubs)
	}
	if sum.TotalBits != 500 {
		t.Errorf("TotalBits: got %v, want 500", sum.TotalBits)
	}
	if sum.TotalDiamonds != 10 {
		t.Errorf("TotalDiamonds: got %v, want 10", sum.TotalDiamonds)
	}
	if sum.TotalKicks != 250 {
		t.Errorf("TotalKicks: got %v, want 250", sum.TotalKicks)
	}
	if sum.SuperChatByCurr["USD"] != 25.0 {
		t.Errorf("SuperChatByCurr[USD]: got %v, want 25.0", sum.SuperChatByCurr["USD"])
	}
	if sum.TotalRaids != 1 || sum.TotalRaidViewers != 42 {
		t.Errorf("Raids: got %d raids (%d viewers), want 1 raid (42 viewers)", sum.TotalRaids, sum.TotalRaidViewers)
	}
	if sum.TotalFollows != 1 {
		t.Errorf("TotalFollows: got %d, want 1", sum.TotalFollows)
	}
	if sum.TotalRedemptions != 1 {
		t.Errorf("TotalRedemptions: got %d, want 1", sum.TotalRedemptions)
	}
}

func TestFTS5TrigramSearchAndSkipSummary(t *testing.T) {
	ctx := context.Background()
	backend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	defer func() { _ = backend.Close() }()

	baseTime := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	entries := []*Entry{
		{
			ID:            "fts-1",
			CreatedAt:     baseTime,
			Platform:      "twitch",
			Channel:       "mrpoundsign",
			Kind:          "message",
			UserID:        "uid_987654",
			UserName:      "xX_DragonSlayer_Xx",
			DisplayName:   "DragonSlayer",
			RawText:       `Check out this "epic" speedrun strategy!`,
			SpokenText:    `DragonSlayer says Check out this "epic" speedrun strategy!`,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       OutcomeSpoken,
		},
		{
			ID:            "fts-2",
			CreatedAt:     baseTime.Add(1 * time.Second),
			Platform:      "youtube",
			Channel:       "@mrpoundsign",
			Kind:          "super_chat",
			IsPaidOrEvent: true,
			UserID:        "UC_SUPER_42",
			UserName:      "generous_viewer",
			DisplayName:   "GenerousViewer",
			RawText:       "Keep up the awesome coding stream!",
			ItemName:      "Celebration Sticker",
			RewardTitle:   "Highlight My Message",
			Recipient:     "lucky_winner_99",
			Amount:        25.0,
			Currency:      "USD",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       OutcomeSpoken,
		},
		{
			ID:            "fts-3",
			CreatedAt:     baseTime.Add(2 * time.Second),
			Platform:      "kick",
			Channel:       "mrpoundsign",
			Kind:          "message",
			UserID:        "k_77",
			UserName:      "ab",
			DisplayName:   "AB",
			RawText:       "yo",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       OutcomeSpoken,
		},
	}

	for _, e := range entries {
		if err := backend.Append(ctx, e); err != nil {
			t.Fatalf("Append(%s) failed: %v", e.ID, err)
		}
	}

	// 1. Mid-word substring search on username (>= 3 chars -> FTS5 trigram path)
	resUser, err := backend.Query(ctx, QueryFilter{UserQuery: "gonslay"})
	if err != nil {
		t.Fatalf("UserQuery 'gonslay' failed: %v", err)
	}
	if resUser.TotalCount != 1 || resUser.Entries[0].ID != "fts-1" {
		t.Errorf("expected fts-1 for UserQuery 'gonslay', got %+v", resUser.Entries)
	}

	// 2. Quote-containing substring search on message text
	resQuote, err := backend.Query(ctx, QueryFilter{TextQuery: `"epic" speed`})
	if err != nil {
		t.Fatalf("TextQuery with quotes failed: %v", err)
	}
	if resQuote.TotalCount != 1 || resQuote.Entries[0].ID != "fts-1" {
		t.Errorf("expected fts-1 for quoted TextQuery, got %+v", resQuote.Entries)
	}

	// 3. Substring search across item_name, reward_title, and recipient
	for _, q := range []string{"Celebration", "Highlight My", "winner_99"} {
		resMeta, qErr := backend.Query(ctx, QueryFilter{TextQuery: q})
		if qErr != nil {
			t.Fatalf("TextQuery %q failed: %v", q, qErr)
		}
		if resMeta.TotalCount != 1 || resMeta.Entries[0].ID != "fts-2" {
			t.Errorf("expected fts-2 for TextQuery %q, got %+v", q, resMeta.Entries)
		}
	}

	// 4. Combined UserQuery + TextQuery (>= 3 chars on both)
	resCombined, err := backend.Query(ctx, QueryFilter{
		UserQuery: "generous",
		TextQuery: "coding stream",
	})
	if err != nil {
		t.Fatalf("Combined UserQuery+TextQuery failed: %v", err)
	}
	if resCombined.TotalCount != 1 || resCombined.Entries[0].ID != "fts-2" {
		t.Errorf("expected fts-2 for combined query, got %+v", resCombined.Entries)
	}

	// 5. Short 1-2 rune query fallback (< 3 chars)
	resShort, err := backend.Query(ctx, QueryFilter{
		UserQuery: "ab",
		TextQuery: "yo",
	})
	if err != nil {
		t.Fatalf("Short 2-char query failed: %v", err)
	}
	if resShort.TotalCount != 1 || resShort.Entries[0].ID != "fts-3" {
		t.Errorf("expected fts-3 for 2-char query, got %+v", resShort.Entries)
	}

	// 6. Verify SkipSummary omits summary computation while preserving TotalCount and Entries
	resSkipSum, err := backend.Query(ctx, QueryFilter{SkipSummary: true})
	if err != nil {
		t.Fatalf("Query with SkipSummary failed: %v", err)
	}
	if resSkipSum.TotalCount != 3 {
		t.Errorf("expected TotalCount=3 with SkipSummary, got %d", resSkipSum.TotalCount)
	}
	if len(resSkipSum.Summary.SuperChatByCurr) != 0 {
		t.Errorf("expected empty Summary when SkipSummary=true, got %+v", resSkipSum.Summary)
	}

	// 7. Verify FTS sync on upsert (ON CONFLICT DO UPDATE updating spoken_text)
	entries[2].SpokenText = "AB says unique_updated_phrase_xyz"
	if err := backend.Append(ctx, entries[2]); err != nil {
		t.Fatalf("Upsert fts-3 failed: %v", err)
	}
	resUpdated, err := backend.Query(ctx, QueryFilter{TextQuery: "updated_phrase_xyz"})
	if err != nil {
		t.Fatalf("Query after upsert failed: %v", err)
	}
	if resUpdated.TotalCount != 1 || resUpdated.Entries[0].ID != "fts-3" {
		t.Errorf("expected fts-3 after spoken_text upsert, got %+v", resUpdated.Entries)
	}
}

func TestNewSQLiteBackendRequiresPath(t *testing.T) {
	if _, err := NewSQLiteBackend(""); err == nil {
		t.Fatal("expected error when calling NewSQLiteBackend with empty dbPath")
	}
	if _, err := NewSQLiteBackend("   "); err == nil {
		t.Fatal("expected error when calling NewSQLiteBackend with whitespace dbPath")
	}
}

func BenchmarkSQLiteQuerySearch(b *testing.B) {
	ctx := context.Background()
	dbFile := filepath.Join(b.TempDir(), "bench.db")
	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		b.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	defer func() { _ = backend.Close() }()

	baseTime := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)

	tx, err := backend.db.Begin()
	if err != nil {
		b.Fatalf("begin tx: %v", err)
	}
	stmt, err := tx.Prepare(`
		INSERT INTO event_logs (
			id, session_id, created_at, updated_at, platform, channel, kind, is_paid_event,
			user_id, user_name, display_name, roles_json, raw_text, emotes_json, spoken_text,
			voice_id, speed, passed_filters, spoken, outcome
		) VALUES (?, 1, ?, ?, 'twitch', 'mrpoundsign', 'message', 0, ?, ?, ?, '[]', ?, '[]', ?, 'kokoro:af_heart', 1.0, 1, 1, 'spoken');
	`)
	if err != nil {
		b.Fatalf("prepare insert: %v", err)
	}
	const totalRows = 25000
	for i := range totalRows {
		ts := baseTime.Add(time.Duration(i) * time.Second).UnixMilli()
		uName := fmt.Sprintf("chatter_user_%d", i)
		dName := fmt.Sprintf("ChatterUser%d", i)
		text := fmt.Sprintf("Regular stream message number %d in the chat log", i)
		if i == 12345 {
			uName = "special_needle_username"
			text = "This message contains the rare_needle_phrase inside it"
		}
		if _, err := stmt.Exec(fmt.Sprintf("row-%d", i), ts, ts, fmt.Sprintf("uid-%d", i), uName, dName, text, text); err != nil {
			b.Fatalf("exec insert %d: %v", i, err)
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit tx: %v", err)
	}

	b.ResetTimer()
	for range b.N {
		res, qErr := backend.Query(ctx, QueryFilter{
			UserQuery:   "needle_user",
			TextQuery:   "rare_needle_phrase",
			SkipSummary: true,
		})
		if qErr != nil || res.TotalCount != 1 {
			b.Fatalf("unexpected benchmark result: err=%v, count=%d", qErr, res.TotalCount)
		}
	}
}

func TestResumeSessionAndLatestSessionLastActive(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "resume_test.db")
	backend, err := NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = backend.Close() }()

	// 1. Empty DB
	latest, lastActive, err := backend.LatestSessionLastActive(ctx)
	if err != nil {
		t.Fatalf("LatestSessionLastActive on empty db: %v", err)
	}
	if latest != nil || !lastActive.IsZero() {
		t.Errorf("expected nil latest and zero time on empty db, got %v, %v", latest, lastActive)
	}

	// 2. Start session with no messages
	tStart := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	sess, err := backend.StartSession(ctx, tStart, "twitch", "streamer")
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}

	latest, lastActive, err = backend.LatestSessionLastActive(ctx)
	if err != nil {
		t.Fatalf("LatestSessionLastActive: %v", err)
	}
	if latest == nil || latest.ID != sess.ID {
		t.Fatalf("expected session ID %d, got %v", sess.ID, latest)
	}
	if !lastActive.Equal(tStart) {
		t.Errorf("expected lastActive to fallback to StartedAt %v, got %v", tStart, lastActive)
	}

	// 3. Append entry in session
	tMsg := tStart.Add(12 * time.Minute)
	if err := backend.Append(ctx, &Entry{
		ID:        "msg-1",
		SessionID: sess.ID,
		CreatedAt: tMsg,
		Platform:  "twitch",
		Channel:   "streamer",
		Kind:      "message",
		UserID:    "u1",
		UserName:  "user1",
		Outcome:   OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	latest, lastActive, err = backend.LatestSessionLastActive(ctx)
	if err != nil {
		t.Fatalf("LatestSessionLastActive after message: %v", err)
	}
	if latest == nil || latest.ID != sess.ID {
		t.Fatalf("expected session ID %d, got %v", sess.ID, latest)
	}
	if !lastActive.Equal(tMsg) {
		t.Errorf("expected lastActive to be %v, got %v", tMsg, lastActive)
	}

	// 4. End session
	tEnd := tStart.Add(30 * time.Minute)
	if err := backend.EndSession(ctx, sess.ID, tEnd); err != nil {
		t.Fatalf("EndSession: %v", err)
	}

	sList, _ := backend.ListSessions(ctx, 1)
	if len(sList) == 0 || sList[0].EndedAt.IsZero() {
		t.Fatalf("expected session to be ended, got %v", sList)
	}

	// 5. Resume session
	if err := backend.ResumeSession(ctx, sess.ID, "kick", "kickstreamer"); err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}

	sList, _ = backend.ListSessions(ctx, 1)
	if len(sList) == 0 || !sList[0].EndedAt.IsZero() {
		t.Fatalf("expected resumed session to have ended_at=0, got %v", sList[0].EndedAt)
	}
	if !slices.Contains(sList[0].Platforms, "kick") {
		t.Errorf("expected platforms to contain kick, got %v", sList[0].Platforms)
	}
	if !slices.Contains(sList[0].Channels, "kickstreamer") {
		t.Errorf("expected channels to contain kickstreamer, got %v", sList[0].Channels)
	}
}

func TestTranslatedTextStorageAndFTS5Search(t *testing.T) {
	ctx := context.Background()
	backend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = backend.Close() }()

	now := time.Now().UTC().Truncate(time.Millisecond)
	entry := &Entry{
		ID:             "trans-1",
		SessionID:      1,
		CreatedAt:      now,
		Platform:       "twitch",
		Channel:        "streamer",
		Kind:           "message",
		UserID:         "u-es",
		UserName:       "carlos_es",
		DisplayName:    "CarlosES",
		RawText:        "Hola amigos, este directo está increíble!",
		TranslatedText: "Hello friends, this stream is incredible!",
		SourceLang:     "es",
		SpokenText:     "CarlosES said: Hello friends, this stream is incredible!",
		PassedFilters:  true,
		Spoken:         true,
		Outcome:        OutcomeSpoken,
	}
	if err := backend.Append(ctx, entry); err != nil {
		t.Fatalf("Append: %v", err)
	}

	// 1. Search by translated text (FTS5 >= 3 runes)
	res, err := backend.Query(ctx, QueryFilter{TextQuery: "incredible"})
	if err != nil {
		t.Fatalf("Query by translated text: %v", err)
	}
	if len(res.Entries) != 1 {
		t.Fatalf("expected 1 entry matching translated text, got %d", len(res.Entries))
	}
	got := res.Entries[0]
	if got.TranslatedText != entry.TranslatedText {
		t.Errorf("TranslatedText = %q, want %q", got.TranslatedText, entry.TranslatedText)
	}
	if got.SourceLang != "es" {
		t.Errorf("SourceLang = %q, want 'es'", got.SourceLang)
	}
	if got.RawText != entry.RawText {
		t.Errorf("RawText = %q, want %q", got.RawText, entry.RawText)
	}

	// 2. Search by original raw text (FTS5 >= 3 runes)
	resOrig, err := backend.Query(ctx, QueryFilter{TextQuery: "increíble"})
	if err != nil {
		t.Fatalf("Query by original text: %v", err)
	}
	if len(resOrig.Entries) != 1 {
		t.Fatalf("expected 1 entry matching original text, got %d", len(resOrig.Entries))
	}
}

func TestDBSchemaDowngradeRegressionAndRestore(t *testing.T) {
	ctx := context.Background()
	dbFile := filepath.Join(t.TempDir(), "events.db")

	// 1. Create a v2 schema database with an event so opening it creates a v2 pre-migration backup
	rawDB, err := sql.Open("sqlite", dbFile)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := rawDB.Exec(sqliteBaseTablesSchema); err != nil {
		t.Fatalf("create base tables: %v", err)
	}
	if _, err := rawDB.Exec(`PRAGMA user_version = 2;`); err != nil {
		t.Fatalf("set user_version=2: %v", err)
	}
	if _, err := rawDB.Exec(`
		INSERT INTO event_logs (id, created_at, updated_at, platform, channel, kind, user_id, user_name, display_name, raw_text, outcome)
		VALUES ('orig-v2', 1700000000000, 1700000000000, 'twitch', 'streamer', 'message', 'u1', 'alice', 'Alice', 'hello from v2', 'spoken');
	`); err != nil {
		t.Fatalf("insert orig-v2: %v", err)
	}
	_ = rawDB.Close()

	// 2. Open with NewSQLiteBackend (migrates to CurrentSchemaVersion and creates events.v2.*.bak.db)
	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	_ = backend.Close()

	// 3. Simulate a newer version of TownCrier upgrading user_version to 99 and adding a new row
	rawDB2, err := sql.Open("sqlite", dbFile)
	if err != nil {
		t.Fatalf("sql.Open 2: %v", err)
	}
	if _, err := rawDB2.Exec(`PRAGMA user_version = 99;`); err != nil {
		t.Fatalf("set user_version=99: %v", err)
	}
	if _, err := rawDB2.Exec(`
		INSERT INTO event_logs (id, created_at, updated_at, platform, channel, kind, user_id, user_name, display_name, raw_text, outcome)
		VALUES ('future-v99', 1700000005000, 1700000005000, 'twitch', 'streamer', 'message', 'u2', 'bob', 'Bob', 'from future v99', 'spoken');
	`); err != nil {
		t.Fatalf("insert future-v99: %v", err)
	}
	_ = rawDB2.Close()

	// 4. Re-open with NewSQLiteBackend + Manager and verify CheckSchemaRegression detects v99 > CurrentSchemaVersion
	reopened, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("reopen NewSQLiteBackend: %v", err)
	}
	mgr := NewManager(RetentionPolicy{}, reopened)
	defer func() { _ = mgr.Close() }()

	savedVer, supVer, candidate, regressed := mgr.CheckSchemaRegression()
	if !regressed {
		t.Fatalf("expected CheckSchemaRegression=true for v99 > v%d", CurrentSchemaVersion)
	}
	if savedVer != 99 || supVer != CurrentSchemaVersion {
		t.Errorf("expected savedVer=99, supVer=%d, got %d, %d", CurrentSchemaVersion, savedVer, supVer)
	}
	if candidate == nil || candidate.SchemaVersion != 2 {
		t.Fatalf("expected candidate backup with SchemaVersion=2, got %+v", candidate)
	}

	// 5. Restore the backup via Manager.RestoreBackup and verify the DB is restored & migrated in place
	if err := mgr.RestoreBackup(candidate.Path); err != nil {
		t.Fatalf("mgr.RestoreBackup failed: %v", err)
	}
	if _, _, _, stillRegressed := mgr.CheckSchemaRegression(); stillRegressed {
		t.Error("expected CheckSchemaRegression=false after RestoreBackup")
	}

	qRes, err := mgr.Query(ctx, QueryFilter{})
	if err != nil {
		t.Fatalf("Query after RestoreBackup failed: %v", err)
	}
	if qRes.TotalCount != 1 || qRes.Entries[0].ID != "orig-v2" {
		t.Errorf("expected restored DB to contain only 'orig-v2', got %+v", qRes.Entries)
	}
}

func TestSQLiteAvatarURLAndUserColorRoundTripAndMigration(t *testing.T) {
	ctx := context.Background()
	dbFile := filepath.Join(t.TempDir(), "legacy-no-avatar.db")

	// Create a legacy event_logs table lacking avatar_url and user_color columns.
	rawDB, err := sql.Open("sqlite", dbFile)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := rawDB.Exec(`
		CREATE TABLE event_logs (
			id TEXT PRIMARY KEY,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			platform TEXT NOT NULL,
			channel TEXT NOT NULL,
			kind TEXT NOT NULL,
			user_id TEXT NOT NULL,
			user_name TEXT NOT NULL,
			display_name TEXT NOT NULL,
			roles_json TEXT NOT NULL DEFAULT '[]',
			raw_text TEXT NOT NULL DEFAULT '',
			spoken_text TEXT NOT NULL DEFAULT '',
			voice_id TEXT NOT NULL DEFAULT '',
			speed REAL NOT NULL DEFAULT 1.0,
			passed_filters INTEGER NOT NULL DEFAULT 0,
			spoken INTEGER NOT NULL DEFAULT 0,
			outcome TEXT NOT NULL,
			outcome_detail TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO event_logs (id, created_at, updated_at, platform, channel, kind, user_id, user_name, display_name, raw_text, outcome)
		VALUES ('legacy-1', 1700000000000, 1700000000000, 'twitch', 'chan', 'message', 'u1', 'olduser', 'OldUser', 'hello', 'spoken');
	`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	_ = rawDB.Close()

	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend migration failed: %v", err)
	}
	defer func() { _ = backend.Close() }()

	if err := backend.Append(ctx, &Entry{
		ID:          "new-1",
		SessionID:   1,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
		Platform:    "kick",
		Channel:     "streamer",
		Kind:        "message",
		UserID:      "987654",
		UserName:    "KickViewer_01",
		DisplayName: "KickViewer_01",
		AvatarURL:   "https://example.com/avatar.png",
		UserColor:   "#53fc18",
		RawText:     "hi there",
		Outcome:     OutcomeQueued,
	}); err != nil {
		t.Fatalf("Append failed: %v", err)
	}

	// Upsert with empty AvatarURL/UserColor should preserve existing non-empty values.
	if err := backend.Append(ctx, &Entry{
		ID:          "new-1",
		SessionID:   1,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
		Platform:    "kick",
		Channel:     "streamer",
		Kind:        "message",
		UserID:      "987654",
		UserName:    "KickViewer_01",
		DisplayName: "KickViewer_01",
		RawText:     "hi there",
		Spoken:      true,
		Outcome:     OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Upsert failed: %v", err)
	}

	res, err := backend.Query(ctx, QueryFilter{Limit: 10})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(res.Entries))
	}
	var gotNew *Entry
	for i := range res.Entries {
		if res.Entries[i].ID == "new-1" {
			gotNew = &res.Entries[i]
			break
		}
	}
	if gotNew == nil {
		t.Fatal("missing entry new-1")
	}
	if gotNew.AvatarURL != "https://example.com/avatar.png" || gotNew.UserColor != "#53fc18" {
		t.Fatalf("unexpected AvatarURL/UserColor: %+v", gotNew)
	}
}

func TestSQLiteShortLikeEscapingAndIdentifierValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend(:memory:) failed: %v", err)
	}
	defer func() { _ = backend.Close() }()

	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	entries := []*Entry{
		{
			ID:          "like-1",
			CreatedAt:   base,
			Platform:    "twitch",
			Channel:     "chan",
			Kind:        "message",
			UserID:      "u1",
			UserName:    "user_a",
			DisplayName: "User A",
			RawText:     "100% legit",
			Outcome:     OutcomeQueued,
		},
		{
			ID:          "like-2",
			CreatedAt:   base.Add(time.Second),
			Platform:    "twitch",
			Channel:     "chan",
			Kind:        "message",
			UserID:      "u2",
			UserName:    "plainname",
			DisplayName: "Plain Name",
			RawText:     "hello world",
			Outcome:     OutcomeQueued,
		},
	}
	for _, e := range entries {
		if err := backend.Append(ctx, e); err != nil {
			t.Fatalf("Append(%s) failed: %v", e.ID, err)
		}
	}

	// Short (<3 rune) TextQuery "%" must match only literal "%" rows, not wildcard-match all rows.
	resPct, err := backend.Query(ctx, QueryFilter{TextQuery: "%", Limit: 10})
	if err != nil {
		t.Fatalf("Query TextQuery=%% failed: %v", err)
	}
	if len(resPct.Entries) != 1 || resPct.Entries[0].ID != "like-1" {
		t.Fatalf("expected only like-1 for literal '%%', got %+v", resPct.Entries)
	}

	// Short (<3 rune) UserQuery "_" must match only literal "_" rows, not single-char wildcard.
	resUnder, err := backend.Query(ctx, QueryFilter{UserQuery: "_", Limit: 10})
	if err != nil {
		t.Fatalf("Query UserQuery=_ failed: %v", err)
	}
	if len(resUnder.Entries) != 1 || resUnder.Entries[0].ID != "like-1" {
		t.Fatalf("expected only like-1 for literal '_', got %+v", resUnder.Entries)
	}

	// validateSQLIdentifier rejects unsafe identifiers and accepts valid ones.
	for _, valid := range []string{"event_logs", "stream_sessions", "a", "_col1"} {
		if err := validateSQLIdentifier(valid); err != nil {
			t.Errorf("validateSQLIdentifier(%q) unexpected error: %v", valid, err)
		}
	}
	for _, invalid := range []string{"", "1bad", "bad;DROP TABLE event_logs", "bad name", "Upper", "col-name"} {
		if err := validateSQLIdentifier(invalid); err == nil {
			t.Errorf("validateSQLIdentifier(%q) expected error, got nil", invalid)
		}
	}
}

func TestSQLiteIsActionRoundTrip(t *testing.T) {
	ctx := context.Background()
	backend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	defer func() { _ = backend.Close() }()

	now := time.Now().UTC()
	entries := []*Entry{
		{
			ID:        "action-1",
			CreatedAt: now,
			UpdatedAt: now,
			Platform:  "twitch",
			Channel:   "mrpoundsign",
			Kind:      "message",
			IsAction:  true,
			UserName:  "octothorpebot",
			RawText:   `says "Hello everyone!"`,
			Outcome:   OutcomeDroppedBot,
		},
		{
			ID:        "normal-1",
			CreatedAt: now.Add(time.Second),
			UpdatedAt: now.Add(time.Second),
			Platform:  "twitch",
			Channel:   "mrpoundsign",
			Kind:      "message",
			IsAction:  false,
			UserName:  "viewer",
			RawText:   "hello",
			Outcome:   OutcomeSpoken,
		},
	}
	for _, e := range entries {
		if err := backend.Append(ctx, e); err != nil {
			t.Fatalf("Append(%s): %v", e.ID, err)
		}
	}

	res, err := backend.Query(ctx, QueryFilter{Limit: 10})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(res.Entries))
	}
	// Ordered newest first
	if res.Entries[0].ID != "normal-1" || res.Entries[0].IsAction {
		t.Errorf("expected normal-1 with IsAction=false, got %+v", res.Entries[0])
	}
	if res.Entries[1].ID != "action-1" || !res.Entries[1].IsAction {
		t.Errorf("expected action-1 with IsAction=true, got %+v", res.Entries[1])
	}
}

func TestQueryExcludedUsersPlatformAware(t *testing.T) {
	ctx := context.Background()
	backend, err := NewSQLiteBackend(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = backend.Close() }()

	now := time.Now().UTC()
	entries := []*Entry{
		{ID: "tw-sery", CreatedAt: now, Platform: "twitch", Kind: "message", UserName: "sery_bot", Outcome: OutcomeSpoken},
		{ID: "yt-sery", CreatedAt: now.Add(time.Second), Platform: "youtube", Kind: "message", UserName: "sery_bot", Outcome: OutcomeSpoken},
		{ID: "kk-glob", CreatedAt: now.Add(2 * time.Second), Platform: "kick", Kind: "message", UserName: "globalbot", Outcome: OutcomeSpoken},
		{ID: "tw-ok", CreatedAt: now.Add(3 * time.Second), Platform: "twitch", Kind: "message", UserName: "alice", Outcome: OutcomeSpoken},
	}
	for _, e := range entries {
		if err := backend.Append(ctx, e); err != nil {
			t.Fatalf("Append %s: %v", e.ID, err)
		}
	}

	res, err := backend.Query(ctx, QueryFilter{
		HideBots:      true,
		ExcludedUsers: []string{"twitch:sery_bot", "globalbot"},
		Limit:         10,
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 entries (yt-sery, tw-ok), got %d: %+v", len(res.Entries), res.Entries)
	}
	ids := map[string]bool{}
	for _, e := range res.Entries {
		ids[e.ID] = true
	}
	if !ids["yt-sery"] || !ids["tw-ok"] {
		t.Fatalf("unexpected entries returned: %+v", ids)
	}
}

func TestManagerUpdateContentUpdatesFTSAndSubscribers(t *testing.T) {
	ctx := context.Background()
	backend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := NewManager(RetentionPolicy{}, backend)
	defer func() { _ = mgr.Close() }()

	var updates []LiveUpdate
	unsub := mgr.Subscribe(func(ev LiveUpdate) {
		updates = append(updates, ev)
	})
	defer unsub()

	created := time.Now().UTC().Add(-5 * time.Second).Truncate(time.Millisecond)
	if err := mgr.Append(ctx, &Entry{
		ID:             "stt-update-1",
		SessionID:      7,
		CreatedAt:      created,
		UpdatedAt:      created,
		Platform:       "stt",
		Kind:           "stt",
		RawText:        "initial fragment alpha",
		TranslatedText: "unang bahagi",
		SourceLang:     "en",
		Outcome:        OutcomeSTT,
		OutcomeDetail:  "en • 40ms",
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	updAt := created.Add(2 * time.Second)
	if err := mgr.UpdateContent(ctx, "stt-update-1", ContentUpdate{
		RawText:        "combined sentence omega",
		TranslatedText: "pinagsamang pangungusap",
		SourceLang:     "tl",
		OutcomeDetail:  "tl • 95ms • 2 parts • refined",
		UpdatedAt:      updAt,
	}); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	resAll, err := mgr.Query(ctx, QueryFilter{ShowSTT: true, KindFilter: "stt"})
	if err != nil {
		t.Fatalf("Query all: %v", err)
	}
	if resAll.TotalCount != 1 || len(resAll.Entries) != 1 {
		t.Fatalf("expected 1 STT row, got %+v", resAll)
	}
	got := resAll.Entries[0]
	if got.RawText != "combined sentence omega" ||
		got.TranslatedText != "pinagsamang pangungusap" ||
		got.SourceLang != "tl" ||
		got.OutcomeDetail != "tl • 95ms • 2 parts • refined" {
		t.Fatalf("unexpected updated entry: %+v", got)
	}
	if !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(updAt) {
		t.Fatalf("expected CreatedAt=%v UpdatedAt=%v, got CreatedAt=%v UpdatedAt=%v", created, updAt, got.CreatedAt, got.UpdatedAt)
	}

	// FTS5 trigram index should match updated text and no longer match replaced text
	resNew, err := mgr.Query(ctx, QueryFilter{ShowSTT: true, TextQuery: "omega"})
	if err != nil {
		t.Fatalf("Query omega: %v", err)
	}
	if resNew.TotalCount != 1 {
		t.Fatalf("expected FTS query 'omega' to match 1 row, got %d", resNew.TotalCount)
	}
	resOld, err := mgr.Query(ctx, QueryFilter{ShowSTT: true, TextQuery: "alpha"})
	if err != nil {
		t.Fatalf("Query alpha: %v", err)
	}
	if resOld.TotalCount != 0 {
		t.Fatalf("expected FTS query 'alpha' to match 0 rows after update, got %d", resOld.TotalCount)
	}

	if len(updates) != 2 || updates[1].Kind != LiveUpdateUpdate || updates[1].EventID != "stt-update-1" || updates[1].Content.RawText != "combined sentence omega" {
		t.Fatalf("unexpected live updates: %+v", updates)
	}
}

func TestSQLiteRestoreBackupFailurePreservesLiveDB(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "events.db")

	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = backend.Close() }()

	if err := backend.Append(ctx, &Entry{
		ID:       "live-1",
		Platform: "twitch",
		Channel:  "streamer",
		Kind:     "message",
		UserID:   "u1",
		UserName: "alice",
		RawText:  "keep me safe",
		Outcome:  OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Append initial: %v", err)
	}

	// 1. Non-SQLite garbage file must fail and leave live DB intact & open.
	garbagePath := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbagePath, []byte("not a valid sqlite database payload"), 0o600); err != nil {
		t.Fatalf("write garbage: %v", err)
	}
	if err := backend.RestoreBackup(garbagePath); err == nil {
		t.Fatal("expected RestoreBackup to fail for non-SQLite garbage")
	}

	// 2. Corrupt SQLite header/pages must fail and leave live DB intact & open.
	corruptPath := filepath.Join(dir, "corrupt.db")
	corruptBytes, err := os.ReadFile(dbFile)
	if err != nil {
		t.Fatalf("read dbFile: %v", err)
	}
	for i := 100; i < len(corruptBytes) && i < 8192; i++ {
		corruptBytes[i] ^= 0xFF
	}
	if err := os.WriteFile(corruptPath, corruptBytes, 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	if err := backend.RestoreBackup(corruptPath); err == nil {
		t.Fatal("expected RestoreBackup to fail for corrupt SQLite file")
	}

	// 3. RestoreFromBytes with invalid bytes must fail and leave live DB intact & open.
	if err := backend.RestoreFromBytes([]byte("corrupt import bytes")); err == nil {
		t.Fatal("expected RestoreFromBytes to fail for corrupt bytes")
	}

	// Live DB must still be open, contain original data, and accept new writes.
	if err := backend.Append(ctx, &Entry{
		ID:       "live-2",
		Platform: "twitch",
		Channel:  "streamer",
		Kind:     "message",
		UserID:   "u2",
		UserName: "bob",
		RawText:  "still writable",
		Outcome:  OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Append after failed restores: %v", err)
	}

	res, err := backend.Query(ctx, QueryFilter{})
	if err != nil {
		t.Fatalf("Query after failed restores: %v", err)
	}
	if res.TotalCount != 2 {
		t.Fatalf("expected 2 intact rows after failed restores, got %d", res.TotalCount)
	}

	// Verify no stray restore staging or rollback files remain.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, de := range entries {
		name := de.Name()
		if strings.Contains(name, ".restore-stage-") || strings.Contains(name, ".restore-rollback-") {
			t.Errorf("unexpected leftover restore temp file: %s", name)
		}
	}
}

func TestSQLiteRestoreBackupNoStrayStagingBackups(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "events.db")
	olderBackup := filepath.Join(dir, "old-v2.db")

	// Create a valid older-schema (v2) backup DB.
	rawDB, err := sql.Open("sqlite", olderBackup)
	if err != nil {
		t.Fatalf("open old backup: %v", err)
	}
	if _, err := rawDB.Exec(sqliteBaseTablesSchema); err != nil {
		_ = rawDB.Close()
		t.Fatalf("create base schema: %v", err)
	}
	if _, err := rawDB.Exec(`PRAGMA user_version = 2;`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("set user_version=2: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO event_logs (id, session_id, created_at, updated_at, platform, channel, kind, user_id, user_name, display_name, raw_text, outcome) VALUES ('old-1', 0, 1000, 1000, 'twitch', 'ch', 'message', 'u1', 'alice', 'Alice', 'hello from v2', 'spoken');`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert old row: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close old backup: %v", err)
	}

	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = backend.Close() }()

	if err := backend.RestoreBackup(olderBackup); err != nil {
		t.Fatalf("RestoreBackup older schema: %v", err)
	}
	res, err := backend.Query(ctx, QueryFilter{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if res.TotalCount != 1 || res.Entries[0].ID != "old-1" {
		t.Fatalf("unexpected rows after restoring v2 backup: %+v", res.Entries)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, de := range entries {
		name := de.Name()
		if strings.Contains(name, ".restore-stage-") || strings.Contains(name, ".restore-rollback-") {
			t.Errorf("unexpected leftover restore file: %s", name)
		}
	}
}

func TestSQLiteRestoreBackupRollbackRestoresOriginalAfterSwapFailure(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "events.db")
	otherBackup := filepath.Join(dir, "other.db")

	// Build a valid alternate backup DB with a different row.
	otherBackend, err := NewSQLiteBackend(otherBackup)
	if err != nil {
		t.Fatalf("NewSQLiteBackend(other): %v", err)
	}
	if err := otherBackend.Append(ctx, &Entry{
		ID:       "other-1",
		Platform: "twitch",
		Channel:  "ch",
		Kind:     "message",
		UserID:   "u9",
		UserName: "other",
		RawText:  "should be rolled back",
		Outcome:  OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Append(other): %v", err)
	}
	if err := otherBackend.Close(); err != nil {
		t.Fatalf("Close(other): %v", err)
	}

	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = backend.Close() }()

	if err := backend.Append(ctx, &Entry{
		ID:       "orig-1",
		Platform: "twitch",
		Channel:  "ch",
		Kind:     "message",
		UserID:   "u1",
		UserName: "alice",
		RawText:  "original row",
		Outcome:  OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Append(orig): %v", err)
	}
	origVer := backend.loadedSchemaVersion

	backend.restoreAfterSwapHook = func() error {
		return errors.New("simulated post-swap failure")
	}
	if err := backend.RestoreBackup(otherBackup); err == nil || !strings.Contains(err.Error(), "simulated post-swap failure") {
		t.Fatalf("expected simulated post-swap failure, got %v", err)
	}
	backend.restoreAfterSwapHook = nil

	if backend.loadedSchemaVersion != origVer {
		t.Errorf("expected schema version %d restored, got %d", origVer, backend.loadedSchemaVersion)
	}
	if err := backend.Append(ctx, &Entry{
		ID:       "orig-2",
		Platform: "twitch",
		Channel:  "ch",
		Kind:     "message",
		UserID:   "u2",
		UserName: "bob",
		RawText:  "post-rollback write",
		Outcome:  OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Append after rollback: %v", err)
	}
	res, err := backend.Query(ctx, QueryFilter{})
	if err != nil {
		t.Fatalf("Query after rollback: %v", err)
	}
	if res.TotalCount != 2 {
		t.Fatalf("expected 2 original+new rows after rollback, got %d (%+v)", res.TotalCount, res.Entries)
	}
	for _, entry := range res.Entries {
		if entry.ID == "other-1" {
			t.Fatalf("unexpected row from rolled-back backup: %+v", entry)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, de := range entries {
		name := de.Name()
		if strings.Contains(name, ".restore-stage-") || strings.Contains(name, ".restore-rollback-") {
			t.Errorf("unexpected leftover restore file after rollback: %s", name)
		}
	}
}

func TestSQLiteRestoreBackupFailsWhenLiveWALBusy(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "events.db")
	otherBackup := filepath.Join(dir, "other.db")

	otherBackend, err := NewSQLiteBackend(otherBackup)
	if err != nil {
		t.Fatalf("NewSQLiteBackend(other): %v", err)
	}
	if err := otherBackend.Close(); err != nil {
		t.Fatalf("Close(other): %v", err)
	}

	backend, err := NewSQLiteBackend(dbFile)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = backend.Close() }()

	if err := backend.Append(ctx, &Entry{
		ID:       "before-reader",
		Platform: "twitch",
		Channel:  "ch",
		Kind:     "message",
		UserID:   "u1",
		UserName: "alice",
		RawText:  "initial",
		Outcome:  OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Append before reader: %v", err)
	}

	// Open an independent read transaction pinning the WAL snapshot.
	readerDB, err := sql.Open("sqlite", dbFile+"?_pragma=busy_timeout(100)")
	if err != nil {
		t.Fatalf("open readerDB: %v", err)
	}
	tx, err := readerDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		_ = readerDB.Close()
		t.Fatalf("BeginTx: %v", err)
	}
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM event_logs;`).Scan(&count); err != nil {
		_ = tx.Rollback()
		_ = readerDB.Close()
		t.Fatalf("reader SELECT: %v", err)
	}

	// Commit a newer write while the reader transaction pins the old WAL state.
	if err := backend.Append(ctx, &Entry{
		ID:       "committed-in-wal",
		Platform: "twitch",
		Channel:  "ch",
		Kind:     "message",
		UserID:   "u2",
		UserName: "bob",
		RawText:  "must not be lost",
		Outcome:  OutcomeSpoken,
	}); err != nil {
		_ = tx.Rollback()
		_ = readerDB.Close()
		t.Fatalf("Append while reader active: %v", err)
	}

	restoreErr := backend.RestoreBackup(otherBackup)
	_ = tx.Rollback()
	_ = readerDB.Close()

	if restoreErr == nil || !strings.Contains(restoreErr.Error(), "checkpoint live sqlite database") {
		t.Fatalf("expected busy WAL checkpoint error from RestoreBackup, got %v", restoreErr)
	}

	// Both committed rows must remain completely intact and the live handle open.
	res, err := backend.Query(ctx, QueryFilter{})
	if err != nil {
		t.Fatalf("Query after aborted restore: %v", err)
	}
	if res.TotalCount != 2 {
		t.Fatalf("expected 2 intact rows after aborted restore, got %d", res.TotalCount)
	}
}

func TestSQLiteExcludeModeratedAndBulkMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := NewManager(RetentionPolicy{}, backend)
	defer func() { _ = mgr.Close() }()

	sess1, err := mgr.StartSession(ctx, time.Now().UTC(), "twitch", "streamer")
	if err != nil {
		t.Fatalf("StartSession 1: %v", err)
	}
	sess2, err := mgr.StartSession(ctx, time.Now().UTC().Add(time.Minute), "twitch", "streamer")
	if err != nil {
		t.Fatalf("StartSession 2: %v", err)
	}

	now := time.Now().UTC()
	entries := []*Entry{
		{ID: "s1-troll", SessionID: sess1.ID, CreatedAt: now, Platform: "twitch", Kind: "message", UserID: "200", UserName: "troll", RawText: "old session msg", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken},
		{ID: "s2-troll-1", SessionID: sess2.ID, CreatedAt: now.Add(time.Second), Platform: "twitch", Kind: "message", UserID: "200", UserName: "Troll", RawText: "bad 1", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken},
		{ID: "s2-troll-2", SessionID: sess2.ID, CreatedAt: now.Add(2 * time.Second), Platform: "twitch", Kind: "message", UserID: "", UserName: "@troll", RawText: "bad 2 legacy", PassedFilters: true, Spoken: false, Outcome: OutcomeQueued},
		{ID: "s2-collision", SessionID: sess2.ID, CreatedAt: now.Add(2500 * time.Millisecond), Platform: "twitch", Kind: "message", UserID: "300", UserName: "200", RawText: "innocent numeric username", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken},
		{ID: "s2-troll-sub", SessionID: sess2.ID, CreatedAt: now.Add(3 * time.Second), Platform: "twitch", Kind: "sub", UserID: "200", UserName: "troll", RawText: "subbed", IsPaidOrEvent: true, PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken},
		{ID: "s2-good-tw", SessionID: sess2.ID, CreatedAt: now.Add(4 * time.Second), Platform: "twitch", Kind: "message", UserID: "301", UserName: "alice", RawText: "hi twitch", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken},
		{ID: "s2-good-yt", SessionID: sess2.ID, CreatedAt: now.Add(5 * time.Second), Platform: "youtube", Kind: "message", UserID: "200", UserName: "troll", RawText: "hi youtube", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken},
		{ID: "s2-held", SessionID: sess2.ID, CreatedAt: now.Add(6 * time.Second), Platform: "twitch", Kind: "message", UserID: "400", UserName: "bob", RawText: "held", Outcome: OutcomeHeldForReview},
		{ID: "s2-mod", SessionID: sess2.ID, CreatedAt: now.Add(7 * time.Second), Platform: "twitch", Kind: " Moderation ", UserID: "200", UserName: "troll", RawText: "Moderation action: delete_message", Outcome: OutcomeSpoken},
	}
	for _, e := range entries {
		if err := mgr.Append(ctx, e); err != nil {
			t.Fatalf("Append %s: %v", e.ID, err)
		}
	}

	var resetCount int
	var outcomeCount int
	unsub := mgr.Subscribe(func(ev LiveUpdate) {
		switch ev.Kind {
		case LiveUpdateReset:
			resetCount++
		case LiveUpdateOutcome:
			outcomeCount++
		}
	})
	defer unsub()

	// ExcludeModerated filters held & whitespace/mixed-case moderation rows in SQLite with accurate TotalCount and Limit
	resEx, err := mgr.Query(ctx, QueryFilter{SessionID: sess2.ID, ExcludeModerated: true, Limit: 2})
	if err != nil {
		t.Fatalf("Query ExcludeModerated: %v", err)
	}
	if resEx.TotalCount != 6 {
		t.Fatalf("expected TotalCount=6 excluding held & padded-kind mod rows, got %d", resEx.TotalCount)
	}
	if len(resEx.Entries) != 2 || resEx.Entries[0].ID != "s2-good-yt" || resEx.Entries[1].ID != "s2-good-tw" {
		t.Fatalf("unexpected ExcludeModerated limit page: %+v", resEx.Entries)
	}

	// Unscoped sessionID==0 with zero since MUST refuse to wipe historical sessions
	if n, err := mgr.MarkPlatformModerated(ctx, 0, time.Time{}, time.Time{}, "twitch", "should skip"); err != nil || n != 0 {
		t.Fatalf("expected unscoped MarkPlatformModerated to affect 0 rows, got n=%d err=%v", n, err)
	}
	if n, err := mgr.MarkUserModerated(ctx, 0, time.Time{}, time.Time{}, "twitch", "200", "troll", "should skip"); err != nil || n != 0 {
		t.Fatalf("expected unscoped MarkUserModerated to affect 0 rows, got n=%d err=%v", n, err)
	}

	// MarkUserModerated keeps user_id and user_name namespaces separate:
	// matches s2-troll-1 (user_id=200) and s2-troll-2 (empty user_id, @troll),
	// does NOT touch s2-collision (user_id=300, user_name=200), sub, youtube, or sess1.
	modCount, err := mgr.MarkUserModerated(ctx, sess2.ID, time.Time{}, time.Time{}, "twitch", "200", "@@troll", "Timed out (600s)")
	if err != nil {
		t.Fatalf("MarkUserModerated: %v", err)
	}
	if modCount != 2 {
		t.Fatalf("expected 2 updated rows from MarkUserModerated (excluding numeric username collision), got %d", modCount)
	}
	if resetCount != 1 || outcomeCount != 0 {
		t.Fatalf("expected 1 LiveUpdateReset and 0 per-row LiveUpdateOutcome, got reset=%d outcome=%d", resetCount, outcomeCount)
	}
	if !mgr.IsModerated(ctx, "s2-troll-1") || mgr.IsModerated(ctx, "s2-good-tw") {
		t.Fatalf("unexpected IsModerated results")
	}

	// A late spoken UpdateOutcome must NOT undo OutcomeDroppedModeration or emit LiveUpdateOutcome.
	if err := mgr.UpdateOutcome(ctx, "s2-troll-1", OutcomeUpdate{Spoken: true, Outcome: OutcomeSpoken, OutcomeDetail: "late"}); err != nil {
		t.Fatalf("UpdateOutcome late spoken: %v", err)
	}
	// A second OutcomeDroppedModeration write must NOT overwrite the existing OutcomeDetail.
	if err := mgr.UpdateOutcome(ctx, "s2-troll-1", OutcomeUpdate{Spoken: false, Outcome: OutcomeDroppedModeration, OutcomeDetail: "late overwrite"}); err != nil {
		t.Fatalf("UpdateOutcome late dropped overwrite: %v", err)
	}
	if outcomeCount != 0 {
		t.Fatalf("expected rejected late UpdateOutcome to emit 0 LiveUpdateOutcome events, got %d", outcomeCount)
	}
	resDetail, err := mgr.Query(ctx, QueryFilter{SessionID: sess2.ID, Limit: 30})
	if err != nil {
		t.Fatalf("Query detail check: %v", err)
	}
	for _, e := range resDetail.Entries {
		if e.ID == "s2-troll-1" && e.OutcomeDetail != "Timed out (600s)" {
			t.Fatalf("expected original OutcomeDetail 'Timed out (600s)' preserved, got %q", e.OutcomeDetail)
		}
	}
	// A late Append upsert must NOT resurrect a dropped_moderation row.
	if err := mgr.Append(ctx, &Entry{ID: "s2-troll-1", SessionID: sess2.ID, CreatedAt: now.Add(time.Second), Platform: "twitch", Kind: "message", UserID: "200", UserName: "Troll", RawText: "bad 1", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken}); err != nil {
		t.Fatalf("Append late upsert: %v", err)
	}
	resCheck, err := mgr.Query(ctx, QueryFilter{SessionID: sess2.ID, ExcludeModerated: true, Limit: 20})
	if err != nil {
		t.Fatalf("Query after late UpdateOutcome/Append: %v", err)
	}
	for _, e := range resCheck.Entries {
		if e.ID == "s2-troll-1" {
			t.Fatalf("late UpdateOutcome or Append resurrected moderated row s2-troll-1")
		}
	}

	// Case-sensitive user_id: "UCabc" must NOT match "UCABC".
	if err := mgr.Append(ctx, &Entry{ID: "s2-uid-lower", SessionID: sess2.ID, CreatedAt: now.Add(4100 * time.Millisecond), Platform: "youtube", Kind: "message", UserID: "UCabc", UserName: "a", RawText: "lower", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken}); err != nil {
		t.Fatalf("Append s2-uid-lower: %v", err)
	}
	if err := mgr.Append(ctx, &Entry{ID: "s2-uid-upper", SessionID: sess2.ID, CreatedAt: now.Add(4200 * time.Millisecond), Platform: "youtube", Kind: "message", UserID: "UCABC", UserName: "b", RawText: "upper", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken}); err != nil {
		t.Fatalf("Append s2-uid-upper: %v", err)
	}
	if n, err := mgr.MarkUserModerated(ctx, sess2.ID, time.Time{}, time.Time{}, "youtube", "UCabc", "", "ban"); err != nil || n != 1 {
		t.Fatalf("expected case-sensitive MarkUserModerated(UCabc) to update 1 row, got n=%d err=%v", n, err)
	}
	if !mgr.IsModerated(ctx, "s2-uid-lower") || mgr.IsModerated(ctx, "s2-uid-upper") {
		t.Fatalf("expected only UCabc moderated and UCABC untouched")
	}

	// When cleanID == cleanName (e.g. user_id="200", user_name="200"), a different user_id with the same name must NOT be moderated.
	if err := mgr.Append(ctx, &Entry{ID: "s2-same-name-diff-id", SessionID: sess2.ID, CreatedAt: now.Add(4500 * time.Millisecond), Platform: "twitch", Kind: "message", UserID: "999", UserName: "200", RawText: "different uid same numeric name", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken}); err != nil {
		t.Fatalf("Append s2-same-name-diff-id: %v", err)
	}
	if n, err := mgr.MarkUserModerated(ctx, sess2.ID, time.Time{}, time.Time{}, "twitch", "200", "200", "Timed out (600s)"); err != nil || n != 0 {
		t.Fatalf("expected MarkUserModerated(200, 200) not to touch user_id=999, got n=%d err=%v", n, err)
	}

	// Post-stream sessionID==0 with since floor must NOT wipe ended session_id > 0 rows!
	if n, err := mgr.MarkPlatformModerated(ctx, 0, now.Add(-time.Minute), time.Time{}, "twitch", "post-stream clear"); err != nil || n != 0 {
		t.Fatalf("expected sessionID=0 clear not to touch session_id>0 rows, got n=%d err=%v", n, err)
	}

	// Pre-stream session_id==0 rows: covered by active session + since floor, bounded by until.
	preTime := now.Add(3600 * time.Millisecond)
	afterUntil := now.Add(10 * time.Second)
	if err := mgr.Append(ctx, &Entry{ID: "pre-0-tw", SessionID: 0, CreatedAt: preTime, Platform: "twitch", Kind: "message", UserID: "50", UserName: "pre", RawText: "pre-stream", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken}); err != nil {
		t.Fatalf("Append pre-0-tw: %v", err)
	}
	if err := mgr.Append(ctx, &Entry{ID: "future-s2-tw", SessionID: sess2.ID, CreatedAt: afterUntil, Platform: "twitch", Kind: "message", UserID: "51", UserName: "after", RawText: "after cutoff", PassedFilters: true, Spoken: true, Outcome: OutcomeSpoken}); err != nil {
		t.Fatalf("Append future-s2-tw: %v", err)
	}
	clrCount, err := mgr.MarkPlatformModerated(ctx, sess2.ID, now.Add(3500*time.Millisecond), now.Add(6*time.Second), "twitch", "Chat cleared by moderator")
	if err != nil {
		t.Fatalf("MarkPlatformModerated(sess2+since+until): %v", err)
	}
	// Moderates s2-collision (2.5s, sess2), pre-0-tw (3.6s, sess0>=3.5s), s2-good-tw (4s, sess2), s2-same-name-diff-id (4.5s, sess2), and s2-held (6s, sess2); leaves future-s2-tw (10s > until).
	if clrCount != 5 {
		t.Fatalf("expected 5 rows cleared in sess2/pre-stream within until (including held_for_review), got %d", clrCount)
	}
	if !mgr.IsModerated(ctx, "s2-held") {
		t.Fatalf("expected held_for_review row s2-held to be marked dropped_moderation on clear_chat")
	}
	if mgr.IsModerated(ctx, "future-s2-tw") {
		t.Fatalf("expected row created after until cutoff to survive")
	}

	resAfter, err := mgr.Query(ctx, QueryFilter{SessionID: sess2.ID, ExcludeModerated: true, Limit: 20})
	if err != nil {
		t.Fatalf("Query after clear: %v", err)
	}
	gotIDs := make(map[string]bool)
	for _, e := range resAfter.Entries {
		gotIDs[e.ID] = true
	}
	if !gotIDs["s2-troll-sub"] || !gotIDs["s2-good-yt"] || !gotIDs["s2-uid-upper"] || !gotIDs["future-s2-tw"] || len(gotIDs) != 4 {
		t.Fatalf("expected s2-troll-sub, s2-good-yt, s2-uid-upper, future-s2-tw to remain visible, got %v", gotIDs)
	}
	// Prior session message must be untouched
	resS1, err := mgr.Query(ctx, QueryFilter{SessionID: sess1.ID, ExcludeModerated: true, Limit: 10})
	if err != nil {
		t.Fatalf("Query s1: %v", err)
	}
	if resS1.TotalCount != 1 || resS1.Entries[0].ID != "s1-troll" {
		t.Fatalf("expected s1-troll untouched, got %+v", resS1.Entries)
	}

	// Multi-backend Manager.UpdateOutcome must NOT propagate SQLite-rejected stale update to secondary sinks
	// or Live Tail subscribers, while an UpdateOutcome on an absent row MUST still propagate to both.
	sec := &recordingOutcomeSink{}
	multiSQL, err := NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend multi: %v", err)
	}
	multiMgr := NewManager(RetentionPolicy{}, multiSQL, sec)
	defer func() { _ = multiMgr.Close() }()
	var subEvents []string
	unsubMulti := multiMgr.Subscribe(func(ev LiveUpdate) {
		if ev.Kind == LiveUpdateOutcome {
			subEvents = append(subEvents, ev.EventID)
		}
	})
	defer unsubMulti()
	if err := multiMgr.Append(ctx, &Entry{ID: "m-1", SessionID: 1, CreatedAt: now, Platform: "twitch", Kind: "message", UserID: "1", UserName: "u", RawText: "x", Outcome: OutcomeDroppedModeration}); err != nil {
		t.Fatalf("multi Append: %v", err)
	}
	if err := multiMgr.UpdateOutcome(ctx, "m-1", OutcomeUpdate{Spoken: true, Outcome: OutcomeSpoken}); err != nil {
		t.Fatalf("multi UpdateOutcome: %v", err)
	}
	if sec.calls != 0 || len(subEvents) != 0 {
		t.Fatalf("expected secondary backend & subscriber not to receive SQLite-guarded UpdateOutcome, got sec=%d sub=%v", sec.calls, subEvents)
	}
	if err := multiMgr.UpdateOutcome(ctx, "absent-row-1", OutcomeUpdate{Spoken: true, Outcome: OutcomeSpoken}); err != nil {
		t.Fatalf("multi UpdateOutcome absent: %v", err)
	}
	if sec.calls != 1 || len(subEvents) != 1 || subEvents[0] != "absent-row-1" {
		t.Fatalf("expected absent-row UpdateOutcome to propagate to secondary & subscriber, got sec=%d sub=%v", sec.calls, subEvents)
	}

	// Non-SQLite primary backend returns ErrBulkModerationUnsupported instead of silent no-op
	nonSQLMgr := NewManager(RetentionPolicy{}, nonSQLiteSink{})
	defer func() { _ = nonSQLMgr.Close() }()
	if _, err := nonSQLMgr.MarkPlatformModerated(ctx, sess2.ID, time.Time{}, time.Time{}, "twitch", "clear"); !errors.Is(err, ErrBulkModerationUnsupported) {
		t.Fatalf("expected ErrBulkModerationUnsupported, got %v", err)
	}
	if _, err := nonSQLMgr.MarkUserModerated(ctx, sess2.ID, time.Time{}, time.Time{}, "twitch", "200", "troll", "ban"); !errors.Is(err, ErrBulkModerationUnsupported) {
		t.Fatalf("expected ErrBulkModerationUnsupported, got %v", err)
	}
}

type nonSQLiteSink struct{ BaseSink }

func (nonSQLiteSink) Name() string { return "noop" }
func (nonSQLiteSink) Append(context.Context, *Entry) error { return nil }

type recordingOutcomeSink struct {
	BaseSink
	calls int
}

func (r *recordingOutcomeSink) Name() string                         { return "rec" }
func (r *recordingOutcomeSink) Append(context.Context, *Entry) error { return nil }
func (r *recordingOutcomeSink) UpdateOutcome(context.Context, string, OutcomeUpdate) error {
	r.calls++
	return nil
}
