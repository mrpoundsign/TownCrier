package eventlog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	sttCompactCompleteGapMs   int64 = 2500
	sttCompactIncompleteGapMs int64 = 4500
	sttCompactMaxAudioMs      int64 = 28000
	sttCompactMaxRunes              = 600
	sttCompactMaxDecodeAdjMs  int64 = 1000
	sttCompactMetaKey               = "stt_compacted"
)

// STTCompactResult summarizes a dry-run preview or completed historical STT coalescing pass.
type STTCompactResult struct {
	ScannedRows    int    `json:"scanned_rows"`
	MergedGroups   int    `json:"merged_groups"`
	RowsRemoved    int    `json:"rows_removed"`
	AfterRows      int    `json:"after_rows"`
	MaxCreatedAtMs int64  `json:"max_created_at_ms,omitempty"`
	BackupPath     string `json:"backup_path,omitempty"`
}

func isCompactCJKRune(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func isCompactSentenceAbbreviation(lowerWord string) bool {
	switch lowerWord {
	case "mr.", "mrs.", "ms.", "dr.", "st.", "jr.", "sr.", "vs.", "etc.", "e.g.", "i.e.", "u.s.", "a.m.", "p.m.":
		return true
	default:
		return false
	}
}

func sttCompactTextLooksComplete(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false
	}
	lastTok := strings.TrimRight(fields[len(fields)-1], "\"'”’)]}」』）")
	if lastTok == "" {
		return false
	}
	if strings.HasSuffix(lastTok, "..") || strings.HasSuffix(lastTok, "…") {
		return false
	}
	lastR, _ := utf8.DecodeLastRuneInString(lastTok)
	switch lastR {
	case '.', '!', '?', '。', '！', '？':
	default:
		return false
	}
	if lastR == '.' {
		clean := strings.TrimLeft(strings.ToLower(lastTok), "\"'“‘([{")
		if len(clean) <= 2 || isCompactSentenceAbbreviation(clean) {
			return false
		}
	}
	return true
}

func joinCompactSTTText(prev, next string) string {
	p := strings.TrimSpace(prev)
	n := strings.TrimSpace(next)
	if p == "" {
		return n
	}
	if n == "" {
		return p
	}
	if strings.HasSuffix(p, "...") || strings.HasSuffix(p, "…") {
		if after, ok := strings.CutPrefix(n, "..."); ok {
			n = strings.TrimSpace(after)
		} else if after, ok := strings.CutPrefix(n, "…"); ok {
			n = strings.TrimSpace(after)
		}
		if n == "" {
			return p
		}
	}
	lastR, _ := utf8.DecodeLastRuneInString(p)
	firstR, _ := utf8.DecodeRuneInString(n)
	if isCompactCJKRune(lastR) && isCompactCJKRune(firstR) {
		return p + n
	}
	return p + " " + n
}

func parseCompactDecodeMs(detail string) int64 {
	for part := range strings.SplitSeq(detail, "•") {
		trimmed := strings.TrimSpace(part)
		if before, ok := strings.CutSuffix(trimmed, "ms"); ok {
			if v, err := strconv.ParseInt(strings.TrimSpace(before), 10, 64); err == nil && v >= 0 {
				return v
			}
		}
	}
	return 0
}

func estimateCompactAudioMs(text string) int64 {
	words := int64(len(strings.Fields(text)))
	cjk := int64(0)
	for _, r := range text {
		if isCompactCJKRune(r) {
			cjk++
		}
	}
	units := max(words, (cjk+2)/3)
	est := units*385 + 550
	return min(12000, max(600, est))
}

type compactTransLine struct {
	lang string
	text string
}

func parseCompactTranslatedLines(raw string) []compactTransLine {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, " • ")
	var out []compactTransLine
	allTagged := true
	for _, p := range parts {
		pTrim := strings.TrimSpace(p)
		if strings.HasPrefix(pTrim, "[") {
			if closeIdx := strings.IndexByte(pTrim, ']'); closeIdx > 1 {
				lang := strings.ToUpper(strings.TrimSpace(pTrim[1:closeIdx]))
				txt := strings.TrimSpace(pTrim[closeIdx+1:])
				if lang != "" && txt != "" {
					out = append(out, compactTransLine{lang: lang, text: txt})
					continue
				}
			}
		}
		allTagged = false
		break
	}
	if allTagged && len(out) > 0 {
		return out
	}
	return []compactTransLine{{lang: "", text: trimmed}}
}

func mergeCompactTranslatedText(prev, next string) string {
	prevLines := parseCompactTranslatedLines(prev)
	nextLines := parseCompactTranslatedLines(next)
	if len(prevLines) == 0 {
		return strings.TrimSpace(next)
	}
	if len(nextLines) == 0 {
		return strings.TrimSpace(prev)
	}
	if len(prevLines) == 1 && len(nextLines) == 1 && prevLines[0].lang == "" && nextLines[0].lang == "" {
		return joinCompactSTTText(prevLines[0].text, nextLines[0].text)
	}

	out := slices.Clone(prevLines)
	for _, add := range nextLines {
		merged := false
		for i := range out {
			if out[i].lang == add.lang {
				out[i].text = joinCompactSTTText(out[i].text, add.text)
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, add)
		}
	}
	if len(out) == 1 && out[0].lang == "" {
		return out[0].text
	}
	parts := make([]string, 0, len(out))
	for _, tl := range out {
		if tl.lang != "" {
			parts = append(parts, fmt.Sprintf("[%s] %s", tl.lang, tl.text))
		} else {
			parts = append(parts, tl.text)
		}
	}
	return strings.Join(parts, " • ")
}

func formatCompactOutcomeDetail(sourceLang string, totalDecodeMs int64, partCount int) string {
	var parts []string
	if cleanLang := strings.TrimSpace(sourceLang); cleanLang != "" {
		parts = append(parts, cleanLang)
	}
	if totalDecodeMs > 0 {
		parts = append(parts, fmt.Sprintf("%dms", totalDecodeMs))
	}
	if partCount > 1 {
		parts = append(parts, fmt.Sprintf("%d parts", partCount))
		parts = append(parts, "coalesced")
	}
	return strings.Join(parts, " • ")
}

func isAlreadyCoalescedOrCommandDetail(detail string) bool {
	return strings.Contains(detail, "Fired:") ||
		strings.Contains(detail, "parts") ||
		strings.Contains(detail, "refined") ||
		strings.Contains(detail, "coalesced")
}

// IsSTTCompacted reports whether historical STT compaction has already completed on this database.
func (s *SQLiteBackend) IsSTTCompacted(ctx context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return false, errors.New("sqlite backend is closed")
	}
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM eventlog_meta WHERE key = ?;`, sttCompactMetaKey).Scan(&val)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") || strings.Contains(err.Error(), "no such table") {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(val) == "1", nil
}

// MarkSTTCompacted records in eventlog_meta that historical STT compaction has completed for this database.
func (s *SQLiteBackend) MarkSTTCompacted(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return errors.New("sqlite backend is closed")
	}
	return s.markSTTCompactedLocked(ctx)
}

func (s *SQLiteBackend) markSTTCompactedLocked(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO eventlog_meta (key, value) VALUES (?, '1');`, sttCompactMetaKey)
	return err
}

// CompactHistoricalSTT scans historical STT rows in chronological order and merges adjacent
// fragments that belong to the same thought (2.5s after terminal punctuation, 4.5s mid-thought,
// capped at 28s estimated audio / 600 runes). When dryRun is false and rows will be removed,
// it creates a self-contained SQLite backup first and executes the updates/deletes atomically.
func (s *SQLiteBackend) CompactHistoricalSTT(ctx context.Context, dryRun bool) (STTCompactResult, error) {
	return s.CompactHistoricalSTTUpTo(ctx, dryRun, 0)
}

// CompactHistoricalSTTUpTo behaves like CompactHistoricalSTT, optionally bounding inspected rows
// to created_at <= maxCreatedAtMs (when maxCreatedAtMs > 0) so apply matches a prior preview snapshot.
func (s *SQLiteBackend) CompactHistoricalSTTUpTo(ctx context.Context, dryRun bool, maxCreatedAtMs int64) (STTCompactResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return STTCompactResult{}, errors.New("sqlite backend is closed")
	}

	type sttRow struct {
		id             string
		sessionID      int64
		createdAtMs    int64
		updatedAtMs    int64
		rawText        string
		translatedText string
		sourceLang     string
		outcomeDetail  string
	}

	var (
		qRows *sql.Rows
		err   error
	)
	if maxCreatedAtMs > 0 {
		qRows, err = s.db.QueryContext(ctx, `
			SELECT id, session_id, created_at, updated_at, raw_text, translated_text, source_lang, outcome_detail
			FROM event_logs
			WHERE (LOWER(TRIM(kind)) = 'stt' OR LOWER(TRIM(outcome)) = 'stt')
			  AND created_at <= ?
			ORDER BY created_at ASC, id ASC;
		`, maxCreatedAtMs)
	} else {
		qRows, err = s.db.QueryContext(ctx, `
			SELECT id, session_id, created_at, updated_at, raw_text, translated_text, source_lang, outcome_detail
			FROM event_logs
			WHERE LOWER(TRIM(kind)) = 'stt' OR LOWER(TRIM(outcome)) = 'stt'
			ORDER BY created_at ASC, id ASC;
		`)
	}
	if err != nil {
		return STTCompactResult{}, fmt.Errorf("query stt rows for compaction: %w", err)
	}

	var rows []sttRow
	var maxSeenCreatedMs int64
	for qRows.Next() {
		var r sttRow
		if scanErr := qRows.Scan(
			&r.id,
			&r.sessionID,
			&r.createdAtMs,
			&r.updatedAtMs,
			&r.rawText,
			&r.translatedText,
			&r.sourceLang,
			&r.outcomeDetail,
		); scanErr != nil {
			_ = qRows.Close()
			return STTCompactResult{}, fmt.Errorf("scan stt row: %w", scanErr)
		}
		if r.createdAtMs > maxSeenCreatedMs {
			maxSeenCreatedMs = r.createdAtMs
		}
		rows = append(rows, r)
	}
	if err := qRows.Err(); err != nil {
		_ = qRows.Close()
		return STTCompactResult{}, fmt.Errorf("iterate stt rows: %w", err)
	}
	_ = qRows.Close()

	res := STTCompactResult{
		ScannedRows:    len(rows),
		AfterRows:      len(rows),
		MaxCreatedAtMs: maxSeenCreatedMs,
	}
	if len(rows) < 2 {
		if !dryRun {
			if err := s.markSTTCompactedLocked(ctx); err != nil {
				return res, fmt.Errorf("mark stt compaction metadata: %w", err)
			}
		}
		return res, nil
	}

	type mergeGroup struct {
		keepID         string
		sessionID      int64
		rawText        string
		translatedText string
		sourceLang     string
		totalDecodeMs  int64
		partCount      int
		estAudioMs     int64
		lastCapturedMs int64
		updatedAtMs    int64
		absorbedIDs    []string
	}

	var groups []mergeGroup
	var active *mergeGroup

	flushActive := func() {
		if active != nil && len(active.absorbedIDs) > 0 {
			groups = append(groups, *active)
		}
		active = nil
	}

	for _, r := range rows {
		rawText := strings.TrimSpace(r.rawText)
		if rawText == "" || isAlreadyCoalescedOrCommandDetail(r.outcomeDetail) {
			flushActive()
			continue
		}

		decodeMs := parseCompactDecodeMs(r.outcomeDetail)
		adjDecodeMs := min(decodeMs, sttCompactMaxDecodeAdjMs)
		estAudioMs := estimateCompactAudioMs(rawText)
		capturedMs := r.createdAtMs - adjDecodeMs
		segStartMs := capturedMs - estAudioMs

		canMerge := false
		if active != nil && active.sessionID == r.sessionID {
			silenceGapMs := max(int64(0), segStartMs-active.lastCapturedMs)
			gapLimitMs := sttCompactIncompleteGapMs
			if sttCompactTextLooksComplete(active.rawText) {
				gapLimitMs = sttCompactCompleteGapMs
			}
			combinedText := joinCompactSTTText(active.rawText, rawText)
			if silenceGapMs <= gapLimitMs &&
				utf8.RuneCountInString(combinedText) <= sttCompactMaxRunes &&
				active.estAudioMs+estAudioMs <= sttCompactMaxAudioMs {
				canMerge = true
				active.rawText = combinedText
				active.translatedText = mergeCompactTranslatedText(active.translatedText, r.translatedText)
				if lang := strings.TrimSpace(r.sourceLang); lang != "" {
					active.sourceLang = lang
				}
				active.totalDecodeMs += decodeMs
				active.partCount++
				active.estAudioMs += estAudioMs
				active.lastCapturedMs = capturedMs
				active.updatedAtMs = max(active.updatedAtMs, r.updatedAtMs, r.createdAtMs)
				active.absorbedIDs = append(active.absorbedIDs, r.id)
			}
		}

		if !canMerge {
			flushActive()
			active = &mergeGroup{
				keepID:         r.id,
				sessionID:      r.sessionID,
				rawText:        rawText,
				translatedText: strings.TrimSpace(r.translatedText),
				sourceLang:     strings.TrimSpace(r.sourceLang),
				totalDecodeMs:  decodeMs,
				partCount:      1,
				estAudioMs:     estAudioMs,
				lastCapturedMs: capturedMs,
				updatedAtMs:    max(r.updatedAtMs, r.createdAtMs),
			}
		}
	}
	flushActive()

	for _, g := range groups {
		res.RowsRemoved += len(g.absorbedIDs)
	}
	res.MergedGroups = len(groups)
	res.AfterRows = res.ScannedRows - res.RowsRemoved

	if dryRun {
		return res, nil
	}
	if res.RowsRemoved == 0 {
		if err := s.markSTTCompactedLocked(ctx); err != nil {
			return res, fmt.Errorf("mark stt compaction metadata: %w", err)
		}
		return res, nil
	}

	cleanFile := cleanDBFilePath(s.dbPath)
	if !isMemoryPath(s.dbPath) && strings.TrimSpace(s.dbPath) != "" {
		curVer := s.loadedSchemaVersion
		if curVer <= 0 {
			curVer = getUserVersion(s.db)
		}
		if curVer <= 0 {
			curVer = CurrentSchemaVersion
		}
		backupPath, backupErr := createBackupFile(s.db, cleanFile, curVer, false)
		if backupErr != nil {
			return res, fmt.Errorf("backup database before STT coalescing: %w", backupErr)
		}
		if strings.TrimSpace(backupPath) == "" {
			return res, errors.New("backup database before STT coalescing: backup file was not created")
		}
		res.BackupPath = backupPath
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("begin stt compaction transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	updStmt, err := tx.PrepareContext(ctx, `
		UPDATE event_logs
		SET raw_text = ?, translated_text = ?, source_lang = ?, outcome_detail = ?, updated_at = ?
		WHERE id = ?;
	`)
	if err != nil {
		return res, fmt.Errorf("prepare stt compaction update: %w", err)
	}
	defer func() { _ = updStmt.Close() }()

	delStmt, err := tx.PrepareContext(ctx, `DELETE FROM event_logs WHERE id = ?;`)
	if err != nil {
		return res, fmt.Errorf("prepare stt compaction delete: %w", err)
	}
	defer func() { _ = delStmt.Close() }()

	for _, g := range groups {
		detail := formatCompactOutcomeDetail(g.sourceLang, g.totalDecodeMs, g.partCount)
		if _, err := updStmt.ExecContext(ctx, g.rawText, g.translatedText, g.sourceLang, detail, g.updatedAtMs, g.keepID); err != nil {
			return res, fmt.Errorf("update merged stt row %s: %w", g.keepID, err)
		}
		for _, delID := range g.absorbedIDs {
			if _, err := delStmt.ExecContext(ctx, delID); err != nil {
				return res, fmt.Errorf("delete absorbed stt row %s: %w", delID, err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO eventlog_meta (key, value) VALUES (?, '1');`, sttCompactMetaKey); err != nil {
		return res, fmt.Errorf("mark stt compaction metadata: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("commit stt compaction: %w", err)
	}

	if res.BackupPath != "" {
		base := filepath.Base(cleanFile)
		stem := strings.TrimSuffix(base, filepath.Ext(base))
		if stem == "" {
			stem = base
		}
		_ = pruneOldBackups(filepath.Dir(cleanFile), stem, maxDBBackups)
	}

	_, _ = s.db.ExecContext(ctx, `PRAGMA incremental_vacuum;`)
	return res, nil
}
