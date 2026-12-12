package eventlog

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCompactHistoricalSTTDryRunApplyBackupAndRestore(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "events.db")

	backend, err := NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := NewManager(RetentionPolicy{}, backend)
	defer func() { _ = mgr.Close() }()

	var (
		resetMu    sync.Mutex
		resetCount int
	)
	unsub := mgr.Subscribe(func(ev LiveUpdate) {
		if ev.Kind == LiveUpdateReset {
			resetMu.Lock()
			resetCount++
			resetMu.Unlock()
		}
	})
	defer unsub()

	base := time.Date(2026, 12, 11, 21, 40, 0, 0, time.UTC)
	entries := []*Entry{
		// Group 1: mid-sentence pause (3.2s gap <= 4.5s incomplete limit) + multi-language translation
		{
			ID:             "stt-1",
			SessionID:      10,
			CreatedAt:      base,
			UpdatedAt:      base,
			Platform:       "stt",
			Kind:           "stt",
			RawText:        "So I was thinking",
			TranslatedText: "[TL] Kaya naisip ko • [JA] それで思っていたんだけど",
			SourceLang:     "en",
			Outcome:        OutcomeSTT,
			OutcomeDetail:  "en • 100ms",
		},
		{
			ID:             "stt-2",
			SessionID:      10,
			CreatedAt:      base.Add(4500 * time.Millisecond), // decode=100ms, 3 words => estAudio ~1705ms, gap ~2.7s <= 4.5s
			UpdatedAt:      base.Add(4500 * time.Millisecond),
			Platform:       "stt",
			Kind:           "stt",
			RawText:        "we should fix it.",
			TranslatedText: "[TL] dapat ayusin natin ito. • [JA] 直すべきだ。",
			SourceLang:     "en",
			Outcome:        OutcomeSTT,
			OutcomeDetail:  "en • 120ms",
		},
		// Long pause after terminal period (6s gap > 2.5s) -> separate entry
		{
			ID:            "stt-3",
			SessionID:     10,
			CreatedAt:     base.Add(12 * time.Second),
			UpdatedAt:     base.Add(12 * time.Second),
			Platform:      "stt",
			Kind:          "stt",
			RawText:       "Next topic.",
			SourceLang:    "en",
			Outcome:       OutcomeSTT,
			OutcomeDetail: "en • 80ms",
		},
		// Fired voice command immediately following -> never absorbed
		{
			ID:            "stt-cmd",
			SessionID:     10,
			CreatedAt:     base.Add(13 * time.Second),
			UpdatedAt:     base.Add(13 * time.Second),
			Platform:      "stt",
			Kind:          "stt",
			RawText:       "clip that",
			SourceLang:    "en",
			Outcome:       OutcomeSTT,
			OutcomeDetail: "en • 75ms • Fired: Clip That",
		},
		// Different session -> never merged across sessions
		{
			ID:            "stt-other-sess",
			SessionID:     11,
			CreatedAt:     base.Add(14 * time.Second),
			UpdatedAt:     base.Add(14 * time.Second),
			Platform:      "stt",
			Kind:          "stt",
			RawText:       "hello stream",
			SourceLang:    "en",
			Outcome:       OutcomeSTT,
			OutcomeDetail: "en • 90ms",
		},
	}
	for _, e := range entries {
		if err := mgr.Append(ctx, e); err != nil {
			t.Fatalf("Append(%s): %v", e.ID, err)
		}
	}

	// 1. Dry-run previews changes without modifying rows or creating backups
	preview, err := mgr.CompactHistoricalSTT(ctx, true)
	if err != nil {
		t.Fatalf("CompactHistoricalSTT(dryRun=true): %v", err)
	}
	if preview.ScannedRows != 5 || preview.MergedGroups != 1 || preview.RowsRemoved != 1 || preview.AfterRows != 4 {
		t.Fatalf("unexpected dry-run result: %+v", preview)
	}
	if preview.BackupPath != "" {
		t.Fatalf("expected empty BackupPath on dry-run, got %q", preview.BackupPath)
	}
	if backups, _ := mgr.ListBackupInfos(); len(backups) != 0 {
		t.Fatalf("expected 0 backups after dry-run, got %d", len(backups))
	}
	if mgr.IsSTTCompacted(ctx) {
		t.Fatal("expected IsSTTCompacted=false after dry-run")
	}

	// 2. Apply compaction -> creates backup, marks DB compacted, emits LiveUpdateReset, and merges stt-1 + stt-2
	applied, err := mgr.CompactHistoricalSTT(ctx, false)
	if err != nil {
		t.Fatalf("CompactHistoricalSTT(dryRun=false): %v", err)
	}
	if applied.ScannedRows != 5 || applied.MergedGroups != 1 || applied.RowsRemoved != 1 || applied.AfterRows != 4 {
		t.Fatalf("unexpected applied result: %+v", applied)
	}
	if applied.BackupPath == "" {
		t.Fatal("expected non-empty BackupPath after compaction")
	}
	if fi, statErr := os.Stat(applied.BackupPath); statErr != nil || fi.Size() == 0 {
		t.Fatalf("expected non-empty backup file at %q (err=%v)", applied.BackupPath, statErr)
	}
	if backups, _ := mgr.ListBackupInfos(); len(backups) != 1 || backups[0].Path != applied.BackupPath {
		t.Fatalf("expected backup %q registered in ListBackupInfos, got %+v", applied.BackupPath, backups)
	}
	if !mgr.IsSTTCompacted(ctx) {
		t.Fatal("expected IsSTTCompacted=true after compaction apply")
	}
	resetMu.Lock()
	afterCompactResets := resetCount
	resetMu.Unlock()
	if afterCompactResets != 1 {
		t.Fatalf("expected 1 LiveUpdateReset after compaction, got %d", afterCompactResets)
	}

	// Verify merged row content, FTS5 search, and preserved boundary rows
	res, err := mgr.Query(ctx, QueryFilter{ShowSTT: true, KindFilter: "stt", Limit: 20})
	if err != nil {
		t.Fatalf("Query stt: %v", err)
	}
	if res.TotalCount != 4 {
		t.Fatalf("expected 4 STT rows after compaction, got %d", res.TotalCount)
	}
	var mergedEntry *Entry
	for i := range res.Entries {
		if res.Entries[i].ID == "stt-1" {
			mergedEntry = &res.Entries[i]
		}
		if res.Entries[i].ID == "stt-2" {
			t.Fatal("expected absorbed row stt-2 to be deleted")
		}
	}
	if mergedEntry == nil {
		t.Fatal("expected stt-1 to remain")
	}
	if mergedEntry.RawText != "So I was thinking we should fix it." {
		t.Fatalf("unexpected merged RawText: %q", mergedEntry.RawText)
	}
	wantTrans := "[TL] Kaya naisip ko dapat ayusin natin ito. • [JA] それで思っていたんだけど直すべきだ。"
	if mergedEntry.TranslatedText != wantTrans {
		t.Fatalf("unexpected merged TranslatedText:\ngot:  %q\nwant: %q", mergedEntry.TranslatedText, wantTrans)
	}
	if !strings.Contains(mergedEntry.OutcomeDetail, "2 parts") || !strings.Contains(mergedEntry.OutcomeDetail, "coalesced") {
		t.Fatalf("unexpected OutcomeDetail: %q", mergedEntry.OutcomeDetail)
	}

	// FTS search across combined words matches stt-1
	ftsRes, err := mgr.Query(ctx, QueryFilter{ShowSTT: true, TextQuery: "thinking we should"})
	if err != nil || ftsRes.TotalCount != 1 || ftsRes.Entries[0].ID != "stt-1" {
		t.Fatalf("expected FTS query across merged text to match stt-1, got %+v (err=%v)", ftsRes, err)
	}

	// 3. Idempotent on second run: no further merges, no extra backup
	second, err := mgr.CompactHistoricalSTT(ctx, false)
	if err != nil {
		t.Fatalf("second CompactHistoricalSTT: %v", err)
	}
	if second.RowsRemoved != 0 || second.BackupPath != "" {
		t.Fatalf("expected idempotent second pass with 0 changes and no backup, got %+v", second)
	}

	// 4. Backup restores cleanly back to original 5 rows, clears IsSTTCompacted, and emits LiveUpdateReset
	if err := mgr.RestoreBackup(applied.BackupPath); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	restored, err := mgr.Query(ctx, QueryFilter{ShowSTT: true, KindFilter: "stt", Limit: 20})
	if err != nil || restored.TotalCount != 5 {
		t.Fatalf("expected 5 STT rows after RestoreBackup, got %+v (err=%v)", restored, err)
	}
	if mgr.IsSTTCompacted(ctx) {
		t.Fatal("expected IsSTTCompacted=false after RestoreBackup to pre-compaction snapshot")
	}
	resetMu.Lock()
	afterRestoreResets := resetCount
	resetMu.Unlock()
	if afterRestoreResets != 2 {
		t.Fatalf("expected 2 LiveUpdateReset events after RestoreBackup, got %d", afterRestoreResets)
	}
}
