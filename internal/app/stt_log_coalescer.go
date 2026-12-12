package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

const (
	sttLogMergeGapComplete   = 2500 * time.Millisecond
	sttLogMergeGapIncomplete = 4500 * time.Millisecond
	sttLogMaxAudioDuration   = 28 * time.Second
	sttLogMaxSamples         = int(sttLogMaxAudioDuration/time.Second) * stt.DefaultSampleRate
	sttLogMaxTextRunes       = 600
	sttLogRefineMaxDecodeMs  = 1500
	sttLogSpeakingRetryDelay = 750 * time.Millisecond
	sttLogMaxSpeakingRetries = 16
)

type sttUtterance struct {
	samples    []float32
	capturedAt time.Time
}

type sttRefineJob struct {
	entryID                string
	sessionID              int64
	dbEpoch                uint64
	samples                []float32
	spokenLangs            []string
	hasTranslation         bool
	fragmentCount          int
	totalDecodeMs          int64
	fallbackRawText        string
	fallbackTranslatedText string
	fallbackLang           string
}

type sttTransLine struct {
	lang string
	text string
}

type sttActiveLogEntry struct {
	entryID        string
	sessionID      int64
	createdAt      time.Time
	lastSegmentEnd time.Time
	rawText        string
	transLines     []sttTransLine
	sourceLang     string
	totalDecodeMs  int64
	fragmentCount  int
	audioSamples   []float32
	spokenLangs    []string
	hasTranslation bool
	refinePending  bool
	generation     uint64
	settleTimer    *time.Timer
}

type sttLogCoalescer struct {
	mu                 sync.Mutex
	dbMu               sync.Mutex
	dbEpoch            atomic.Uint64
	active             *sttActiveLogEntry
	isSpeaking         func() bool
	enqueueRefine      func(sttRefineJob)
	completeGap        time.Duration
	incompleteGap      time.Duration
	speakingRetryDelay time.Duration
	settleOverride     time.Duration
}

func newSTTLogCoalescer(isSpeaking func() bool, enqueueRefine func(sttRefineJob)) *sttLogCoalescer {
	return &sttLogCoalescer{
		isSpeaking:         isSpeaking,
		enqueueRefine:      enqueueRefine,
		completeGap:        sttLogMergeGapComplete,
		incompleteGap:      sttLogMergeGapIncomplete,
		speakingRetryDelay: sttLogSpeakingRetryDelay,
	}
}

func (c *sttLogCoalescer) mergeGapFor(prevText string) time.Duration {
	if sttTextLooksComplete(prevText) {
		if c.completeGap > 0 {
			return c.completeGap
		}
		return sttLogMergeGapComplete
	}
	if c.incompleteGap > 0 {
		return c.incompleteGap
	}
	return sttLogMergeGapIncomplete
}

func (c *sttLogCoalescer) settleDelayFor(prevText string) time.Duration {
	if c.settleOverride > 0 {
		return c.settleOverride
	}
	return c.mergeGapFor(prevText)
}

func (c *sttLogCoalescer) retryDelay() time.Duration {
	if c.speakingRetryDelay > 0 {
		return c.speakingRetryDelay
	}
	return sttLogSpeakingRetryDelay
}

func sttTextLooksComplete(text string) bool {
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
		if len(clean) <= 2 || isSentenceAbbreviation(clean) {
			return false
		}
	}
	return true
}

func joinSTTText(prev, next string) string {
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
	if isCJKRune(lastR) && isCJKRune(firstR) {
		return p + n
	}
	return p + " " + n
}

func extractSTTTransLines(subEv ws.SubtitleEvent, rawText string) []sttTransLine {
	var transLines []sttTransLine
	for _, line := range subEv.Lines {
		if line.IsOriginal {
			continue
		}
		txt := strings.TrimSpace(line.Text)
		if txt == "" || strings.EqualFold(txt, rawText) {
			continue
		}
		transLines = append(transLines, sttTransLine{
			lang: strings.ToUpper(translate.NormalizeLangCode(line.Lang)),
			text: txt,
		})
	}
	return transLines
}

func mergeSTTTransLines(existing, added []sttTransLine) []sttTransLine {
	if len(added) == 0 {
		return slices.Clone(existing)
	}
	if len(existing) == 0 {
		return slices.Clone(added)
	}
	out := slices.Clone(existing)
	for _, add := range added {
		merged := false
		for i := range out {
			if out[i].lang == add.lang {
				out[i].text = joinSTTText(out[i].text, add.text)
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, add)
		}
	}
	return out
}

func formatSTTTransLines(transLines []sttTransLine) string {
	switch len(transLines) {
	case 0:
		return ""
	case 1:
		return transLines[0].text
	default:
		parts := make([]string, 0, len(transLines))
		for _, tl := range transLines {
			if tl.lang != "" {
				parts = append(parts, fmt.Sprintf("[%s] %s", tl.lang, tl.text))
			} else {
				parts = append(parts, tl.text)
			}
		}
		return strings.Join(parts, " • ")
	}
}

func formatSTTOutcomeDetail(sourceLang string, decodeMs int64, firedNames []string, fragmentCount int, refined bool) string {
	var detailParts []string
	if sourceLang != "" {
		detailParts = append(detailParts, sourceLang)
	}
	if decodeMs > 0 {
		detailParts = append(detailParts, fmt.Sprintf("%dms", decodeMs))
	}
	if fragmentCount > 1 {
		detailParts = append(detailParts, fmt.Sprintf("%d parts", fragmentCount))
	}
	if refined {
		detailParts = append(detailParts, "refined")
	}
	if len(firedNames) > 0 {
		detailParts = append(detailParts, "Fired: "+strings.Join(firedNames, ", "))
	}
	return strings.Join(detailParts, " • ")
}

func (c *sttLogCoalescer) buildSTTRefineJobLocked(act *sttActiveLogEntry) (sttRefineJob, bool) {
	if act == nil || !act.refinePending || len(act.audioSamples) == 0 {
		return sttRefineJob{}, false
	}
	return sttRefineJob{
		entryID:                act.entryID,
		sessionID:              act.sessionID,
		dbEpoch:                c.dbEpoch.Load(),
		samples:                slices.Clone(act.audioSamples),
		spokenLangs:            slices.Clone(act.spokenLangs),
		hasTranslation:         act.hasTranslation,
		fragmentCount:          act.fragmentCount,
		totalDecodeMs:          act.totalDecodeMs,
		fallbackRawText:        act.rawText,
		fallbackTranslatedText: formatSTTTransLines(act.transLines),
		fallbackLang:           act.sourceLang,
	}, true
}

func (c *sttLogCoalescer) armSettleTimerLocked(entryID string, gen uint64, delay time.Duration, retries int) {
	if c.active == nil || c.active.entryID != entryID || c.active.generation != gen {
		return
	}
	if c.active.settleTimer != nil {
		c.active.settleTimer.Stop()
	}
	c.active.settleTimer = time.AfterFunc(delay, func() {
		c.onSettleTimer(entryID, gen, retries)
	})
}

func (c *sttLogCoalescer) onSettleTimer(entryID string, gen uint64, retries int) {
	c.mu.Lock()
	act := c.active
	if act == nil || act.entryID != entryID || act.generation != gen {
		c.mu.Unlock()
		return
	}
	if c.isSpeaking != nil && c.isSpeaking() && retries < sttLogMaxSpeakingRetries {
		c.armSettleTimerLocked(entryID, gen, c.retryDelay(), retries+1)
		c.mu.Unlock()
		return
	}
	job, hasJob := c.buildSTTRefineJobLocked(act)
	act.settleTimer = nil
	c.active = nil
	c.mu.Unlock()

	if hasJob && c.enqueueRefine != nil {
		c.enqueueRefine(job)
	}
}

// Seal closes the currently active STT thought entry (if any), optionally enqueuing its refinement job.
func (c *sttLogCoalescer) Seal(enqueueRefine bool) {
	c.mu.Lock()
	act := c.active
	if act == nil {
		c.mu.Unlock()
		return
	}
	if act.settleTimer != nil {
		act.settleTimer.Stop()
		act.settleTimer = nil
	}
	var job sttRefineJob
	var hasJob bool
	if enqueueRefine {
		job, hasJob = c.buildSTTRefineJobLocked(act)
	}
	c.active = nil
	c.mu.Unlock()

	if hasJob && c.enqueueRefine != nil {
		c.enqueueRefine(job)
	}
}

func (c *sttLogCoalescer) SealAndRun(fn func() (eventlog.STTCompactResult, error)) (eventlog.STTCompactResult, error) {
	c.dbMu.Lock()
	defer c.dbMu.Unlock()
	c.Seal(false)
	c.dbEpoch.Add(1)
	return fn()
}

func (c *sttLogCoalescer) SealAndRunErr(fn func() error) error {
	c.dbMu.Lock()
	defer c.dbMu.Unlock()
	c.Seal(false)
	c.dbEpoch.Add(1)
	return fn()
}

type sttLogRecordParams struct {
	elog           *eventlog.Manager
	eventID        string
	sessionID      int64
	eval           bot.VoiceTranscriptEvent
	subEv          ws.SubtitleEvent
	samples        []float32
	audioDur       time.Duration
	capturedAt     time.Time
	spokenLangs    []string
	hasTranslation bool
	firedNames     []string
}

func (c *sttLogCoalescer) Record(p sttLogRecordParams) {
	rawText := strings.TrimSpace(p.eval.RawText)
	if rawText == "" || p.elog == nil || !p.elog.IsEnabled() {
		return
	}

	ts := p.eval.Timestamp.UTC()
	if ts.IsZero() {
		ts = p.capturedAt.UTC()
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	capturedUTC := p.capturedAt.UTC()
	if capturedUTC.IsZero() {
		capturedUTC = ts
	}

	sourceLang := translate.NormalizeLangCode(p.eval.DetectedLang)
	if sourceLang == "" {
		sourceLang = translate.NormalizeLangCode(p.subEv.SourceLang)
	}
	transLines := extractSTTTransLines(p.subEv, rawText)

	// Fired bot voice commands always seal any prior thought and log as standalone entries.
	if len(p.firedNames) > 0 {
		c.Seal(true)
		detail := formatSTTOutcomeDetail(sourceLang, p.eval.DecodeMs, p.firedNames, 1, false)
		c.dbMu.Lock()
		_ = p.elog.Append(context.Background(), &eventlog.Entry{
			ID:             p.eventID,
			SessionID:      p.sessionID,
			CreatedAt:      ts,
			UpdatedAt:      ts,
			Platform:       "stt",
			Kind:           "stt",
			IsPaidOrEvent:  false,
			RawText:        rawText,
			TranslatedText: formatSTTTransLines(transLines),
			SourceLang:     sourceLang,
			PassedFilters:  false,
			Spoken:         false,
			Outcome:        eventlog.OutcomeSTT,
			OutcomeDetail:  detail,
		})
		c.dbMu.Unlock()
		return
	}

	audioDur := p.audioDur
	if audioDur <= 0 && len(p.samples) > 0 {
		audioDur = time.Duration(int64(len(p.samples)) * int64(time.Second) / int64(stt.DefaultSampleRate))
	}
	segStart := capturedUTC.Add(-audioDur)

	var (
		sealJob     sttRefineJob
		hasSealJob  bool
		isUpdate    bool
		targetID    string
		armGen      uint64
		armDelay    time.Duration
		opEpoch     uint64
		appendEntry *eventlog.Entry
		contentUpd  eventlog.ContentUpdate
	)

	var initialSamples []float32
	if len(p.samples) > 0 {
		if len(p.samples) > sttLogMaxSamples {
			initialSamples = slices.Clone(p.samples[len(p.samples)-sttLogMaxSamples:])
		} else {
			initialSamples = slices.Clone(p.samples)
		}
	}
	makeFreshActive := func() *sttActiveLogEntry {
		return &sttActiveLogEntry{
			entryID:        p.eventID,
			sessionID:      p.sessionID,
			createdAt:      ts,
			lastSegmentEnd: capturedUTC,
			rawText:        rawText,
			transLines:     slices.Clone(transLines),
			sourceLang:     sourceLang,
			totalDecodeMs:  p.eval.DecodeMs,
			fragmentCount:  1,
			audioSamples:   slices.Clone(initialSamples),
			spokenLangs:    slices.Clone(p.spokenLangs),
			hasTranslation: p.hasTranslation,
			refinePending:  false,
			generation:     1,
		}
	}
	makeFreshEntry := func() *eventlog.Entry {
		return &eventlog.Entry{
			ID:             p.eventID,
			SessionID:      p.sessionID,
			CreatedAt:      ts,
			UpdatedAt:      ts,
			Platform:       "stt",
			Kind:           "stt",
			IsPaidOrEvent:  false,
			RawText:        rawText,
			TranslatedText: formatSTTTransLines(transLines),
			SourceLang:     sourceLang,
			PassedFilters:  false,
			Spoken:         false,
			Outcome:        eventlog.OutcomeSTT,
			OutcomeDetail:  formatSTTOutcomeDetail(sourceLang, p.eval.DecodeMs, nil, 1, false),
		}
	}

	c.mu.Lock()
	opEpoch = c.dbEpoch.Load()
	act := c.active
	canMerge := false
	if act != nil && act.sessionID == p.sessionID {
		silenceGap := max(0, segStart.Sub(act.lastSegmentEnd))
		mergedText := joinSTTText(act.rawText, rawText)
		if silenceGap <= c.mergeGapFor(act.rawText) &&
			utf8.RuneCountInString(mergedText) <= sttLogMaxTextRunes &&
			len(act.audioSamples)+len(p.samples) <= sttLogMaxSamples {
			canMerge = true
		}
	}

	if canMerge {
		if act.settleTimer != nil {
			act.settleTimer.Stop()
			act.settleTimer = nil
		}
		act.rawText = joinSTTText(act.rawText, rawText)
		act.transLines = mergeSTTTransLines(act.transLines, transLines)
		if sourceLang != "" {
			act.sourceLang = sourceLang
		}
		if p.eval.DecodeMs > 0 {
			act.totalDecodeMs += p.eval.DecodeMs
		}
		act.fragmentCount++
		act.lastSegmentEnd = capturedUTC
		// vadPreRollRing already retains natural trailing+pre-roll silence (~750ms) around pauses;
		// avoid injecting multi-second synthetic zero spans that degrade Whisper decoding, while
		// keeping merged speech PCM bounded to sttLogMaxSamples (28s).
		if len(p.samples) > 0 {
			act.audioSamples = append(act.audioSamples, p.samples...)
		}
		act.spokenLangs = slices.Clone(p.spokenLangs)
		act.hasTranslation = act.hasTranslation || p.hasTranslation
		act.refinePending = len(act.audioSamples) > 0
		act.generation++
		armGen = act.generation
		armDelay = c.settleDelayFor(act.rawText)

		isUpdate = true
		targetID = act.entryID
		contentUpd = eventlog.ContentUpdate{
			RawText:        act.rawText,
			TranslatedText: formatSTTTransLines(act.transLines),
			SourceLang:     act.sourceLang,
			OutcomeDetail:  formatSTTOutcomeDetail(act.sourceLang, act.totalDecodeMs, nil, act.fragmentCount, false),
			UpdatedAt:      ts,
		}
	} else {
		if act != nil {
			if act.settleTimer != nil {
				act.settleTimer.Stop()
				act.settleTimer = nil
			}
			sealJob, hasSealJob = c.buildSTTRefineJobLocked(act)
			c.active = nil
		}

		c.active = makeFreshActive()
		appendEntry = makeFreshEntry()
	}
	c.mu.Unlock()

	if hasSealJob && c.enqueueRefine != nil {
		c.enqueueRefine(sealJob)
	}

	var appendErr error
	c.dbMu.Lock()
	if isUpdate {
		epochChanged := c.dbEpoch.Load() != opEpoch
		var updErr error
		if !epochChanged {
			updErr = p.elog.UpdateContent(context.Background(), targetID, contentUpd)
		}
		if epochChanged || errors.Is(updErr, eventlog.ErrEntryNotFound) {
			appendErr = p.elog.Append(context.Background(), makeFreshEntry())
			c.mu.Lock()
			if appendErr == nil {
				if c.active == nil || c.active.entryID == targetID {
					c.active = makeFreshActive()
				}
			} else if c.active != nil && c.active.entryID == targetID {
				if c.active.settleTimer != nil {
					c.active.settleTimer.Stop()
					c.active.settleTimer = nil
				}
				c.active = nil
			}
			c.mu.Unlock()
			isUpdate = false
		}
	} else if appendEntry != nil {
		appendErr = p.elog.Append(context.Background(), appendEntry)
	}
	c.dbMu.Unlock()

	if appendErr != nil && appendEntry != nil {
		c.mu.Lock()
		if c.active != nil && c.active.entryID == appendEntry.ID && c.active.generation == 1 {
			if c.active.settleTimer != nil {
				c.active.settleTimer.Stop()
				c.active.settleTimer = nil
			}
			c.active = nil
		}
		c.mu.Unlock()
	}

	if isUpdate {
		c.mu.Lock()
		c.armSettleTimerLocked(targetID, armGen, armDelay, 0)
		c.mu.Unlock()
	}
}
