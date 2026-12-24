package queue

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

var (
	ErrQueueClosed     = errors.New("speech queue is closed")
	errPlaybackAborted = errors.New("playback aborted")
)

// Item represents an enqueued speech payload ready for synthesis and playback.
type Item struct {
	ID         string
	Event      *chat.Event
	Text       string
	VoiceID    string
	Speed      float32
	Pitch      float32                // Optional pitch shift in semitones [-12, +12]
	EnqueuedAt time.Time
	Priority   int                    // 0 = High (Paid/Events), 1 = Normal (Chat)
	OutputID   string                 // Optional named AudioConfig.Outputs ID (empty = primary device)
	Spatial    *audio.SpatialPosition // Optional 3D audience position for headphone spatialization
}

// Queue coordinates the two-tier priority speech queue, staleness check, and audio dispatch.
type Queue struct {
	mu          sync.Mutex
	cond        *sync.Cond
	micSyncMu   sync.Mutex
	eventsQueue []*Item
	chatQueue   []*Item

	player                audio.Player
	activePlayer          audio.Player
	previewPlayers        map[audio.Player]struct{}
	playerResolver        func(outputID string) (audio.Player, error)
	engine                tts.Engine
	cfgFn                 func() *config.Config
	micGateFn             func() bool
	translationChimeCache *audio.AlertSoundCache

	currentItem         *Item
	currentAborted      bool
	currentAbortOutcome string
	currentAbortDetail  string
	stopPlaybackCh      chan struct{}

	paused     bool
	micPaused  bool
	micGateSeq uint64
	panicked   bool
	panicEpoch atomic.Uint64
	closed     bool

	onItemStarted         func(item *Item)
	onItemFinished        func(item *Item)
	onItemOutcome         func(item *Item, spoken bool, outcome string, detail string)
	onDepthChanged        func(depth int)
	onStateChanged        func(paused, panicked bool)
	onPanic               func()
	onPanicCleared        func()
	onMicGateStateChanged func(micPaused bool)

	extraStarted  []func(item *Item)
	extraFinished []func(item *Item)
	extraDepth    []func(depth int)
	extraState    []func(paused, panicked bool)
}

// NewQueue creates a new Priority Speech Queue and starts the background dispatcher.
func NewQueue(player audio.Player, engine tts.Engine, cfgFn func() *config.Config) *Queue {
	if cfgFn == nil {
		defaultCfg := config.DefaultConfig()
		cfgFn = func() *config.Config { return defaultCfg }
	}

	q := &Queue{
		player:                player,
		engine:                engine,
		cfgFn:                 cfgFn,
		translationChimeCache: audio.NewAlertSoundCache(),
		stopPlaybackCh:        make(chan struct{}, 1),
	}
	q.cond = sync.NewCond(&q.mu)

	go q.dispatcherLoop()

	return q
}

// SetMicGateFunc registers an optional predicate that returns true when the streamer's
// microphone VAD gate is actively holding speech in "pause" mode.
func (q *Queue) SetMicGateFunc(fn func() bool) {
	q.mu.Lock()
	q.micGateFn = fn
	q.micGateSeq++
	q.mu.Unlock()
	q.syncMicGateState()
}

// NotifyMicGateChanged wakes the queue dispatcher and immediately pauses or resumes
// active playback when the microphone VAD gate state changes.
func (q *Queue) NotifyMicGateChanged() {
	q.syncMicGateState()
}

// IsMicPaused reports whether the microphone VAD gate is currently pausing speech.
func (q *Queue) IsMicPaused() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.micPaused
}

func (q *Queue) isMicGated() bool {
	q.mu.Lock()
	fn := q.micGateFn
	q.mu.Unlock()
	if fn == nil {
		return false
	}
	return fn()
}

func (q *Queue) syncMicGateState() {
	q.micSyncMu.Lock()
	gated := q.isMicGated()

	q.mu.Lock()
	q.micGateSeq++
	changed := q.micPaused != gated
	q.micPaused = gated
	manualPaused := q.paused
	panicked := q.panicked
	closed := q.closed
	p := q.player
	var previewPlayers []audio.Player
	if !closed && !panicked && !gated && changed && !manualPaused {
		previewPlayers = q.takePreviewPlayersLocked()
	}
	fn := q.onMicGateStateChanged
	if !gated || changed {
		q.cond.Broadcast()
	}
	q.mu.Unlock()

	if !closed && !panicked && p != nil {
		if gated {
			p.Pause()
		} else if changed && !manualPaused {
			p.ResumeFromSentenceStart()
		}
	}
	for _, pp := range previewPlayers {
		if pp != p {
			pp.ResumeFromSentenceStart()
		}
	}
	q.micSyncMu.Unlock()

	if changed && fn != nil {
		fn(gated)
	}
}

// Enqueue adds an item to the appropriate priority tier (0 for paid/events, 1 for chat).
func (q *Queue) Enqueue(item *Item) error {
	if item == nil {
		return errors.New("cannot enqueue nil item")
	}

	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return ErrQueueClosed
	}

	// While Panic Mode is latched active, drop incoming speech items and report outcome
	if q.panicked {
		outcomeFn := q.onItemOutcome
		q.mu.Unlock()
		if outcomeFn != nil {
			outcomeFn(item, false, "dropped_panic", "Dropped while Emergency Panic Mute active")
		}
		return nil
	}

	if item.EnqueuedAt.IsZero() {
		item.EnqueuedAt = time.Now()
	}

	if item.Priority == 0 {
		q.eventsQueue = append(q.eventsQueue, item)
	} else {
		q.chatQueue = append(q.chatQueue, item)
	}

	depth := len(q.eventsQueue) + len(q.chatQueue)
	q.notifyDepthLocked(depth)

	q.cond.Signal()
	q.mu.Unlock()
	return nil
}

// Depth returns the current total count of pending items in both tiers.
func (q *Queue) Depth() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.eventsQueue) + len(q.chatQueue)
}

// CurrentItem returns the item currently being synthesized or spoken, if any.
func (q *Queue) CurrentItem() *Item {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.currentItem
}

// Pause pauses the queue and any currently playing speech.
func (q *Queue) Pause() {
	q.mu.Lock()
	q.paused = true
	p := q.player
	ap := q.activePlayer
	var previewPlayers []audio.Player
	for pp := range q.previewPlayers {
		if pp != nil {
			previewPlayers = append(previewPlayers, pp)
		}
	}
	fn := q.onStateChanged
	extras := slices.Clone(q.extraState)
	panicked := q.panicked
	q.mu.Unlock()

	if p != nil {
		p.Pause()
	}
	if ap != nil && ap != p {
		ap.Pause()
	}
	for _, pp := range previewPlayers {
		if pp != p && pp != ap {
			pp.Pause()
		}
	}

	if fn != nil {
		fn(true, panicked)
	}
	for _, ex := range extras {
		ex(true, panicked)
	}
}

func (q *Queue) takePreviewPlayersLocked() []audio.Player {
	if len(q.previewPlayers) == 0 {
		return nil
	}
	out := make([]audio.Player, 0, len(q.previewPlayers))
	for pp := range q.previewPlayers {
		if pp != nil {
			out = append(out, pp)
		}
	}
	clear(q.previewPlayers)
	return out
}

// SyncPreviewPlayerPause pauses p and registers it for resume if the queue is currently paused or mic-paused.
// It re-checks under lock so a concurrent Resume, ResumeExact, or mic-gate release cannot leave p paused.
func (q *Queue) SyncPreviewPlayerPause(p audio.Player) {
	if p == nil {
		return
	}
	q.mu.Lock()
	if p == q.player {
		shouldPause := !q.closed && (q.paused || q.micPaused)
		q.mu.Unlock()
		if shouldPause {
			p.Pause()
		}
		return
	}
	shouldPause := !q.closed && (q.paused || q.micPaused)
	if shouldPause {
		if q.previewPlayers == nil {
			q.previewPlayers = make(map[audio.Player]struct{})
		}
		q.previewPlayers[p] = struct{}{}
	}
	q.mu.Unlock()
	if !shouldPause {
		return
	}
	p.Pause()
	q.mu.Lock()
	closed := q.closed
	stillPaused := !closed && (q.paused || q.micPaused)
	if !stillPaused {
		delete(q.previewPlayers, p)
	}
	q.mu.Unlock()
	if !closed && !stillPaused {
		p.ResumeFromSentenceStart()
	}
}

// UntrackPreviewPlayer removes p from the set of paused named preview players before closing p.
func (q *Queue) UntrackPreviewPlayer(p audio.Player) {
	if p == nil {
		return
	}
	q.mu.Lock()
	delete(q.previewPlayers, p)
	q.mu.Unlock()
}

func (q *Queue) resetPanicLocked() {
	if q.player != nil {
		q.player.ResetPanic()
	}
	if q.activePlayer != nil && q.activePlayer != q.player {
		q.activePlayer.ResetPanic()
	}
	if q.onPanicCleared != nil {
		q.onPanicCleared()
	}
}

// Resume unpauses the queue (and clears Panic Mode if active), resumes speech playback (at sentence start), and wakes up the dispatcher.
func (q *Queue) Resume() {
	q.mu.Lock()
	q.paused = false
	micPaused := q.micPaused
	wasPanicked := q.panicked
	q.panicked = false
	p := q.player
	ap := q.activePlayer
	var previewPlayers []audio.Player
	if !micPaused {
		previewPlayers = q.takePreviewPlayersLocked()
	}
	if wasPanicked {
		q.resetPanicLocked()
	}
	fn := q.onStateChanged
	extras := slices.Clone(q.extraState)
	if !micPaused {
		q.cond.Signal()
	}
	q.mu.Unlock()

	if !micPaused {
		if p != nil {
			p.ResumeFromSentenceStart()
		}
		if ap != nil && ap != p {
			ap.ResumeFromSentenceStart()
		}
		for _, pp := range previewPlayers {
			if pp != p && pp != ap {
				pp.ResumeFromSentenceStart()
			}
		}
	}

	if fn != nil {
		fn(false, false)
	}
	for _, ex := range extras {
		ex(false, false)
	}
}

// ResumeExact unpauses the queue and resumes speech playback from the exact mid-word pause point.
func (q *Queue) ResumeExact() {
	q.mu.Lock()
	q.paused = false
	micPaused := q.micPaused
	wasPanicked := q.panicked
	q.panicked = false
	p := q.player
	ap := q.activePlayer
	var previewPlayers []audio.Player
	if !micPaused {
		previewPlayers = q.takePreviewPlayersLocked()
	}
	if wasPanicked {
		q.resetPanicLocked()
	}
	fn := q.onStateChanged
	extras := slices.Clone(q.extraState)
	if !micPaused {
		q.cond.Signal()
	}
	q.mu.Unlock()

	if !micPaused {
		if p != nil {
			p.Resume()
		}
		if ap != nil && ap != p {
			ap.Resume()
		}
		for _, pp := range previewPlayers {
			if pp != p && pp != ap {
				pp.Resume()
			}
		}
	}

	if fn != nil {
		fn(false, false)
	}
	for _, ex := range extras {
		ex(false, false)
	}
}

// RewindSentence rewinds the currently playing speech to the previous sentence boundary.
func (q *Queue) RewindSentence() {
	q.mu.Lock()
	p := q.player
	ap := q.activePlayer
	q.mu.Unlock()
	if ap != nil {
		ap.RewindSentence()
		return
	}
	if p != nil {
		p.RewindSentence()
	}
}

// IsPaused returns true if the queue is paused.
func (q *Queue) IsPaused() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.paused
}

// IsPanicked returns true if Emergency Panic Mute mode is currently latched active.
func (q *Queue) IsPanicked() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.panicked
}

// Skip aborts the currently speaking audio and moves to the next queued item.
func (q *Queue) Skip() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.abortWithReasonLocked("skipped", "Skipped by user")
}

// Clear flushes all pending items in both tiers without interrupting current speech.
func (q *Queue) Clear() {
	q.mu.Lock()
	flushed := make([]*Item, 0, len(q.eventsQueue)+len(q.chatQueue))
	flushed = append(flushed, q.eventsQueue...)
	flushed = append(flushed, q.chatQueue...)
	q.eventsQueue = q.eventsQueue[:0]
	q.chatQueue = q.chatQueue[:0]
	q.notifyDepthLocked(0)
	outcomeFn := q.onItemOutcome
	q.mu.Unlock()

	if outcomeFn != nil {
		for _, it := range flushed {
			outcomeFn(it, false, "skipped", "Pending queue cleared by user")
		}
	}
}

// FlushPendingForActivity flushes all pending items in both tiers without interrupting
// the currently speaking item, recording a TTS-disabled/activity outcome for each flushed item.
// It returns the number of pending items that were flushed.
func (q *Queue) FlushPendingForActivity() int {
	q.mu.Lock()
	flushed := make([]*Item, 0, len(q.eventsQueue)+len(q.chatQueue))
	flushed = append(flushed, q.eventsQueue...)
	flushed = append(flushed, q.chatQueue...)
	q.eventsQueue = q.eventsQueue[:0]
	q.chatQueue = q.chatQueue[:0]
	if len(flushed) > 0 {
		q.notifyDepthLocked(0)
	}
	outcomeFn := q.onItemOutcome
	q.mu.Unlock()

	if len(flushed) == 0 {
		return 0
	}

	if outcomeFn != nil {
		for _, it := range flushed {
			outcomeFn(it, false, "tts_disabled", "Flushed on user activity (TTS mode inactive)")
		}
	}
	return len(flushed)
}

// Panic executes Emergency Panic Mute (<50ms, D28): latches Panic Mode, flushes all queues, and halts audio instantly.
func (q *Queue) Panic() {
	q.mu.Lock()
	q.panicked = true
	q.panicEpoch.Add(1)
	q.paused = true

	flushed := make([]*Item, 0, len(q.eventsQueue)+len(q.chatQueue))
	flushed = append(flushed, q.eventsQueue...)
	flushed = append(flushed, q.chatQueue...)
	q.eventsQueue = q.eventsQueue[:0]
	q.chatQueue = q.chatQueue[:0]

	q.notifyDepthLocked(0)
	stateFn := q.onStateChanged
	extraState := slices.Clone(q.extraState)
	outcomeFn := q.onItemOutcome

	q.abortWithReasonLocked("dropped_panic", "Aborted by Emergency Panic Mute")
	if q.onPanic != nil {
		q.onPanic()
	}
	q.mu.Unlock()

	if outcomeFn != nil {
		for _, it := range flushed {
			outcomeFn(it, false, "dropped_panic", "Flushed by Emergency Panic Mute")
		}
	}
	if stateFn != nil {
		stateFn(true, true)
	}
	for _, ex := range extraState {
		ex(true, true)
	}
}

// ClearPanic unlatches Panic Mode and resumes normal queue processing.
func (q *Queue) ClearPanic() {
	q.Resume()
}

// TogglePanic toggles Emergency Panic Mute mode on or off, returning the new panicked state.
func (q *Queue) TogglePanic() bool {
	if q.IsPanicked() {
		q.ClearPanic()
		return false
	}
	q.Panic()
	return true
}

// PanicEpoch returns a monotonic counter incremented on each Panic transition.
func (q *Queue) PanicEpoch() uint64 {
	if q == nil {
		return 0
	}
	return q.panicEpoch.Load()
}

// CancelMessage implements Moderation Sync (D29): drops matching message from queue
// or halts playback immediately if currently playing.
func (q *Queue) CancelMessage(targetMessageID string) {
	if targetMessageID == "" {
		return
	}

	q.mu.Lock()
	if q.currentItem != nil && q.currentItem.ID == targetMessageID {
		q.abortWithReasonLocked("dropped_moderation", "Cancelled by message deletion")
	}

	var removed []*Item
	q.eventsQueue, removed = filterOutIDWithRemoved(q.eventsQueue, targetMessageID, removed)
	q.chatQueue, removed = filterOutIDWithRemoved(q.chatQueue, targetMessageID, removed)

	depth := len(q.eventsQueue) + len(q.chatQueue)
	depthFn := q.onDepthChanged
	outcomeFn := q.onItemOutcome
	q.mu.Unlock()

	if outcomeFn != nil {
		for _, it := range removed {
			outcomeFn(it, false, "dropped_moderation", "Removed from queue by message deletion")
		}
	}
	if depthFn != nil {
		go depthFn(depth)
	}
}

// CancelUser implements Moderation Sync (D29): drops all messages from the specified user
// and halts current audio if the user is currently speaking.
func (q *Queue) CancelUser(platform string, targetUserID string) {
	if targetUserID == "" {
		return
	}

	q.mu.Lock()
	if q.currentItem != nil && q.currentItem.Event != nil {
		if matchesPlatformAndUser(q.currentItem.Event, platform, targetUserID) {
			q.abortWithReasonLocked("dropped_moderation", "Cancelled by user ban/timeout")
		}
	}

	var removed []*Item
	q.eventsQueue, removed = filterOutUserWithRemoved(q.eventsQueue, platform, targetUserID, removed)
	q.chatQueue, removed = filterOutUserWithRemoved(q.chatQueue, platform, targetUserID, removed)

	depth := len(q.eventsQueue) + len(q.chatQueue)
	depthFn := q.onDepthChanged
	outcomeFn := q.onItemOutcome
	q.mu.Unlock()

	if outcomeFn != nil {
		for _, it := range removed {
			outcomeFn(it, false, "dropped_moderation", "Removed from queue by user ban/timeout")
		}
	}
	if depthFn != nil {
		go depthFn(depth)
	}
}

// CancelAllForPlatform drops all queued items and halts active speech for a platform on clear_chat moderation.
func (q *Queue) CancelAllForPlatform(platform string) {
	if platform == "" {
		return
	}

	q.mu.Lock()
	if q.currentItem != nil && q.currentItem.Event != nil && strings.EqualFold(q.currentItem.Event.Platform, platform) {
		q.abortWithReasonLocked("dropped_moderation", "Cancelled by platform clear_chat")
	}

	var removed []*Item
	q.eventsQueue, removed = filterOutPlatformWithRemoved(q.eventsQueue, platform, removed)
	q.chatQueue, removed = filterOutPlatformWithRemoved(q.chatQueue, platform, removed)

	depth := len(q.eventsQueue) + len(q.chatQueue)
	depthFn := q.onDepthChanged
	outcomeFn := q.onItemOutcome
	q.mu.Unlock()

	if outcomeFn != nil {
		for _, it := range removed {
			outcomeFn(it, false, "dropped_moderation", "Removed from queue by platform clear_chat")
		}
	}
	if depthFn != nil {
		go depthFn(depth)
	}
}

// SetPlayer dynamically updates the audio output player.
func (q *Queue) SetPlayer(player audio.Player) {
	q.mu.Lock()
	q.player = player
	shouldPause := (q.paused || q.micPaused) && !q.panicked && !q.closed
	q.mu.Unlock()
	if player != nil && shouldPause {
		player.Pause()
	}
}

// SetPlayerResolver registers an optional resolver used when an enqueued Item
// targets a named secondary audio output via Item.OutputID.
func (q *Queue) SetPlayerResolver(fn func(outputID string) (audio.Player, error)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.playerResolver = fn
}

// SetEngine dynamically updates the speech synthesis engine.
func (q *Queue) SetEngine(engine tts.Engine) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.engine = engine
}

// SetOnItemStarted registers a callback invoked when an item begins synthesis/speech.
func (q *Queue) SetOnItemStarted(fn func(item *Item)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.onItemStarted = fn
}

// SetOnItemFinished registers a callback invoked when an item finishes speaking or is aborted.
func (q *Queue) SetOnItemFinished(fn func(item *Item)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.onItemFinished = fn
}

// SetOnItemOutcome registers a callback invoked whenever an enqueued item reaches a terminal
// outcome (spoken, dropped_stale, dropped_panic, dropped_moderation, skipped, or error_tts).
func (q *Queue) SetOnItemOutcome(fn func(item *Item, spoken bool, outcome string, detail string)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.onItemOutcome = fn
}

// SetOnQueueDepthChanged registers a callback invoked whenever queue depth changes.
func (q *Queue) SetOnQueueDepthChanged(fn func(depth int)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.onDepthChanged = fn
}

// SetOnStateChanged registers a callback invoked whenever paused or panicked state changes.
func (q *Queue) SetOnStateChanged(fn func(paused, panicked bool)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.onStateChanged = fn
}

// SetOnPanic registers a callback invoked inside Panic() while q.mu is held.
func (q *Queue) SetOnPanic(fn func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.onPanic = fn
}

// SetOnPanicCleared registers a callback invoked inside Resume/ResumeExact when Panic Mode is cleared.
func (q *Queue) SetOnPanicCleared(fn func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.onPanicCleared = fn
}

// SetOnMicGateStateChanged registers a callback invoked when the mic VAD gate pause state changes.
func (q *Queue) SetOnMicGateStateChanged(fn func(micPaused bool)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.onMicGateStateChanged = fn
}

// AddOnItemStarted registers an additional observer invoked when an item begins synthesis/speech.
func (q *Queue) AddOnItemStarted(fn func(item *Item)) {
	if fn == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.extraStarted = append(q.extraStarted, fn)
}

// AddOnItemFinished registers an additional observer invoked when an item finishes speaking or is aborted.
func (q *Queue) AddOnItemFinished(fn func(item *Item)) {
	if fn == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.extraFinished = append(q.extraFinished, fn)
}

// AddOnQueueDepthChanged registers an additional observer invoked whenever queue depth changes.
func (q *Queue) AddOnQueueDepthChanged(fn func(depth int)) {
	if fn == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.extraDepth = append(q.extraDepth, fn)
}

// AddOnStateChanged registers an additional observer invoked whenever paused or panicked state changes.
func (q *Queue) AddOnStateChanged(fn func(paused, panicked bool)) {
	if fn == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.extraState = append(q.extraState, fn)
}

func (q *Queue) notifyDepthLocked(depth int) {
	fn := q.onDepthChanged
	extras := slices.Clone(q.extraDepth)
	if fn != nil || len(extras) > 0 {
		go func() {
			if fn != nil {
				fn(depth)
			}
			for _, ex := range extras {
				ex(depth)
			}
		}()
	}
}

// Close halts the dispatcher and releases resources.
func (q *Queue) Close() {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	clear(q.previewPlayers)
	q.abortWithReasonLocked("skipped", "Queue closed")
	q.cond.Broadcast()
	q.mu.Unlock()
}

func (q *Queue) abortWithReasonLocked(outcome, detail string) {
	q.currentAborted = true
	if q.currentAbortOutcome == "" {
		q.currentAbortOutcome = outcome
		q.currentAbortDetail = detail
	}
	if q.player != nil {
		if q.panicked {
			q.player.PanicStop()
		} else {
			q.player.Stop()
		}
	}
	if q.activePlayer != nil && q.activePlayer != q.player {
		if q.panicked {
			q.activePlayer.PanicStop()
		} else {
			q.activePlayer.Stop()
		}
	}
	q.cond.Broadcast()
	select {
	case q.stopPlaybackCh <- struct{}{}:
	default:
	}
}

// dispatcherLoop processes queued items sequentially with priority and staleness protection.
func (q *Queue) dispatcherLoop() {
	for {
		item, depth, ok := q.popNext()
		if !ok {
			return
		}

		if item == nil {
			continue
		}

		q.processItem(item, depth)
	}
}

// popNext retrieves the next eligible item according to priority and staleness (D30).
func (q *Queue) popNext() (*Item, int, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for {
		if q.closed {
			return nil, 0, false
		}

		if q.paused || q.micPaused {
			q.cond.Wait()
			continue
		}

		if (len(q.eventsQueue) > 0 || len(q.chatQueue) > 0) && q.micGateFn != nil {
			fn := q.micGateFn
			seq := q.micGateSeq
			q.mu.Unlock()
			gated := fn()
			q.mu.Lock()
			if q.closed {
				return nil, 0, false
			}
			// Re-evaluate instead of latching micPaused if syncMicGateState() or SetMicGateFunc() updated state concurrently.
			if q.micGateSeq != seq || q.paused || q.micPaused {
				continue
			}
			if gated {
				q.micPaused = true
				q.cond.Wait()
				continue
			}
		}

		// 1. Pop from Events / Paid tier (Tier 0) - NEVER dropped for staleness
		if len(q.eventsQueue) > 0 {
			item := q.eventsQueue[0]
			q.eventsQueue = q.eventsQueue[1:]
			q.currentItem = item
			q.currentAborted = false
			q.currentAbortOutcome = ""
			q.currentAbortDetail = ""
			depth := len(q.eventsQueue) + len(q.chatQueue)
			q.notifyDepthLocked(depth)
			return item, depth, true
		}

		// 2. Pop from Chat tier (Tier 1) - Dropped if older than maxAge (D30)
		if len(q.chatQueue) > 0 {
			cfgFn := q.cfgFn
			q.mu.Unlock()
			cfg := cfgFn()
			q.mu.Lock()
			if q.closed {
				return nil, 0, false
			}
			if q.paused || q.micPaused || len(q.chatQueue) == 0 || len(q.eventsQueue) > 0 {
				continue
			}

			maxAge := 30 * time.Second
			if cfg != nil && cfg.Queue.MaxAgeSeconds > 0 {
				maxAge = time.Duration(cfg.Queue.MaxAgeSeconds) * time.Second
			}

			item := q.chatQueue[0]
			q.chatQueue = q.chatQueue[1:]

			// Staleness check (D30)
			age := time.Since(item.EnqueuedAt)
			if age > maxAge {
				// Drop stale chat message
				depth := len(q.eventsQueue) + len(q.chatQueue)
				q.notifyDepthLocked(depth)
				outcomeFn := q.onItemOutcome
				q.mu.Unlock()
				if outcomeFn != nil {
					outcomeFn(item, false, "dropped_stale", fmt.Sprintf("Exceeded %ds queue staleness TTL (waited %.1fs)", int(maxAge.Seconds()), age.Seconds()))
				}
				q.mu.Lock()
				continue
			}

			q.currentItem = item
			q.currentAborted = false
			q.currentAbortOutcome = ""
			q.currentAbortDetail = ""
			depth := len(q.eventsQueue) + len(q.chatQueue)
			q.notifyDepthLocked(depth)
			return item, depth, true
		}

		// Nothing to process, wait for new items
		q.cond.Wait()
	}
}

// processItem handles TTS synthesis, fast catchup speed adjustment, and audio playback.
func (q *Queue) processItem(item *Item, depth int) {
	q.mu.Lock()
	onStarted := q.onItemStarted
	extraStarted := slices.Clone(q.extraStarted)
	onFinished := q.onItemFinished
	extraFinished := slices.Clone(q.extraFinished)
	onOutcome := q.onItemOutcome
	engine := q.engine
	defaultPlayer := q.player
	resolver := q.playerResolver
	cfgFn := q.cfgFn
	q.mu.Unlock()

	cfg := cfgFn()

	var synthOrPlayErr string

	defer func() {
		q.mu.Lock()
		aborted := q.currentAborted || q.closed
		abortOutcome := q.currentAbortOutcome
		abortDetail := q.currentAbortDetail
		panicked := q.panicked
		q.currentItem = nil
		q.activePlayer = nil
		q.currentAborted = false
		q.currentAbortOutcome = ""
		q.currentAbortDetail = ""
		q.mu.Unlock()

		if onOutcome != nil {
			switch {
			case aborted:
				if abortOutcome == "" {
					if panicked {
						abortOutcome = "dropped_panic"
						abortDetail = "Aborted by Emergency Panic Mute"
					} else {
						abortOutcome = "skipped"
						abortDetail = "Aborted during playback"
					}
				}
				onOutcome(item, false, abortOutcome, abortDetail)
			case synthOrPlayErr != "":
				onOutcome(item, false, "error_tts", synthOrPlayErr)
			default:
				onOutcome(item, true, "spoken", "")
			}
		}

		if onFinished != nil {
			onFinished(item)
		}
		for _, ex := range extraFinished {
			ex(item)
		}
	}()

	// Calculate base speed, falling back to GlobalChatRules.DefaultSpeed (or 1.0)
	speed := item.Speed
	if speed <= 0 {
		if cfg != nil && cfg.GlobalChatRules.DefaultSpeed > 0 {
			speed = cfg.GlobalChatRules.DefaultSpeed
		} else {
			speed = 1.0
		}
	}

	// Apply Fast Catchup multiplier (default 1.3x of base/default speed) if pending queue depth meets threshold
	catchupThreshold := 5
	var catchupSpeed float32 = 1.3
	if cfg != nil {
		if cfg.Queue.CatchupThreshold > 0 {
			catchupThreshold = cfg.Queue.CatchupThreshold
		}
		if cfg.Queue.CatchupSpeed > 0 {
			catchupSpeed = cfg.Queue.CatchupSpeed
		}
	}

	if depth >= catchupThreshold {
		speed *= catchupSpeed
	}
	item.Speed = speed

	if onStarted != nil {
		onStarted(item)
	}
	for _, ex := range extraStarted {
		ex(item)
	}

	if item.Text == "" {
		return
	}

	player := defaultPlayer
	if targetOut := strings.TrimSpace(item.OutputID); targetOut != "" {
		if resolver == nil {
			synthOrPlayErr = fmt.Sprintf("audio output %q unavailable", targetOut)
			return
		}
		resolved, resErr := resolver(targetOut)
		if resErr != nil || resolved == nil {
			if resErr != nil {
				synthOrPlayErr = fmt.Sprintf("audio output %q error: %v", targetOut, resErr)
			} else {
				synthOrPlayErr = fmt.Sprintf("audio output %q unavailable", targetOut)
			}
			return
		}
		player = resolved
	}
	q.mu.Lock()
	q.activePlayer = player
	q.mu.Unlock()

	// Synthesize speech via TTS engine
	if engine == nil {
		log.Printf("[Queue] Synthesis skipped: TTS engine is nil")
		return
	}

	effectivePitch := audio.ClampPitchSemitones(item.Pitch + tts.CustomBlendPitch(item.VoiceID))
	log.Printf("[Queue] Synthesizing speech for %q (voice=%s, speed=%.2f, pitch=%+.1fst)...", item.Text, item.VoiceID, speed, effectivePitch)

	needsTranslationChime := item.Event != nil && strings.TrimSpace(item.Event.TranslatedText) != "" && cfg != nil && cfg.Translation.PlayChimeBeforeSpeak

	var spatialOpts *audio.SpatialOptions
	if cfg != nil && cfg.Audio.SpatialAudio.Enabled && item.Spatial != nil {
		spatialOpts = &audio.SpatialOptions{
			Position:     *item.Spatial,
			RoomAmbience: cfg.Audio.SpatialAudio.RoomAmbience,
			Gain:         1.0,
		}
	}

	submitPlayback := func(markBoundary bool, fn func() error) error {
		q.mu.Lock()
		if q.currentAborted || q.closed || q.panicked {
			q.mu.Unlock()
			return errPlaybackAborted
		}
		startEpoch := q.panicEpoch.Load()
		q.mu.Unlock()

		// Run player preparation/submission without holding q.mu so Panic()/Skip() stay non-blocking (<50ms).
		if markBoundary {
			player.MarkSentenceBoundary()
		}
		if err := fn(); err != nil {
			return err
		}

		q.mu.Lock()
		abortedNow := q.currentAborted || q.closed || q.panicked || q.panicEpoch.Load() != startEpoch
		if abortedNow {
			if q.panicked {
				player.PanicStop()
			} else {
				player.Stop()
			}
			q.mu.Unlock()
			return errPlaybackAborted
		}
		q.mu.Unlock()
		return nil
	}

	if streamEng, ok := engine.(tts.StreamingEngine); ok {
		chunkCount := 0
		startedPlaying := false
		abortedDuringPlay := false
		type audioChunk struct {
			samples []float32
			rate    int
		}
		var preBufferChunks []audioChunk
		preBufferSamples := 0
		preBufferSR := 24000
		var spatialProc *audio.SpatialProcessor
		spatialProcSR := 0

		playChunk := func(samples []float32, sampleRate int) error {
			q.mu.Lock()
			aborted := q.currentAborted || q.closed || q.panicked
			q.mu.Unlock()
			if aborted {
				return errPlaybackAborted
			}
			if spatialOpts != nil {
				prepSamples, sr, prepErr := audio.PrepareSpatialPCM(samples, sampleRate)
				if prepErr != nil {
					return prepErr
				}
				if sp, ok := player.(audio.StereoPlayer); ok {
					if spatialProc != nil && spatialProcSR != sr {
						if prevTail := spatialProc.Flush(); len(prevTail) > 0 {
							prevSR := spatialProcSR
							if err := submitPlayback(false, func() error {
								return sp.PlayStereo(prevTail, prevSR)
							}); err != nil {
								return err
							}
						}
						spatialProc = nil
					}
					if spatialProc == nil {
						spatialProc = audio.NewSpatialProcessor(sr, *spatialOpts)
						spatialProcSR = sr
					}
					stereo := spatialProc.Process(prepSamples)
					return submitPlayback(true, func() error {
						return sp.PlayStereo(stereo, sr)
					})
				}
				return submitPlayback(true, func() error {
					return player.PlayWithOptions(prepSamples, sr, audio.PlayOptions{
						Gain:    1.0,
						Spatial: spatialOpts,
					})
				})
			}
			return submitPlayback(true, func() error {
				return player.Play(samples, sampleRate)
			})
		}

		err := streamEng.SynthesizeStream(item.Text, item.VoiceID, speed, func(samples []float32, sampleRate int) bool {
			q.mu.Lock()
			aborted := q.currentAborted || q.closed || q.panicked
			q.mu.Unlock()
			if aborted {
				log.Printf("[Queue] Playback aborted: item was cancelled during streaming synthesis")
				return false
			}
			if len(samples) == 0 {
				return true
			}
			chunkCount++
			if player == nil {
				log.Printf("[Queue] Playback skipped: audio player is nil")
				return false
			}
			if sampleRate > 0 {
				preBufferSR = sampleRate
			}
			if effectivePitch != 0 {
				sr := sampleRate
				if sr <= 0 {
					sr = preBufferSR
				}
				samples = audio.ShiftPitchSemitones(samples, sr, effectivePitch)
			}
			if chunkCount == 1 && needsTranslationChime {
				if chime := q.translationChimeForRate(cfg, preBufferSR); len(chime) > 0 {
					combined := make([]float32, 0, len(chime)+len(samples))
					combined = append(combined, chime...)
					combined = append(combined, samples...)
					samples = combined
				}
			}

			// Pre-buffer at least ~0.9s of audio before starting playback so a tiny 1-word
			// opening doesn't underrun while the next clause synthesizes.
			minPreBufferSamples := preBufferSR * 9 / 10
			if !startedPlaying {
				preBufferChunks = append(preBufferChunks, audioChunk{samples: samples, rate: sampleRate})
				preBufferSamples += len(samples)
				if preBufferSamples >= minPreBufferSamples {
					startedPlaying = true
					log.Printf("[Queue] Playing pre-buffered clauses 1..%d (%d samples at %d Hz)...", chunkCount, preBufferSamples, preBufferSR)
					for _, ch := range preBufferChunks {
						if playErr := playChunk(ch.samples, ch.rate); playErr != nil {
							if errors.Is(playErr, errPlaybackAborted) {
								abortedDuringPlay = true
								return false
							}
							log.Printf("[Queue] Player.Play failed on pre-buffer chunk: %v", playErr)
							synthOrPlayErr = fmt.Sprintf("audio play error: %v", playErr)
							return false
						}
					}
					preBufferChunks = nil
				}
				return true
			}

			log.Printf("[Queue] Playing clause %d (%d samples at %d Hz)...", chunkCount, len(samples), sampleRate)
			if playErr := playChunk(samples, sampleRate); playErr != nil {
				if errors.Is(playErr, errPlaybackAborted) {
					abortedDuringPlay = true
					return false
				}
				log.Printf("[Queue] Player.Play failed on clause %d: %v", chunkCount, playErr)
				synthOrPlayErr = fmt.Sprintf("audio play error: %v", playErr)
				return false
			}
			return true
		})
		if abortedDuringPlay {
			return
		}
		if err != nil || chunkCount == 0 {
			log.Printf("[Queue] Streaming synthesis failed or returned no audio: err=%v, chunks=%d", err, chunkCount)
			if err != nil {
				synthOrPlayErr = fmt.Sprintf("synthesis error: %v", err)
			} else {
				synthOrPlayErr = "synthesis returned no audio samples"
			}
			return
		}
		if !startedPlaying && len(preBufferChunks) > 0 && player != nil {
			log.Printf("[Queue] Playing audio (%d samples at %d Hz)...", preBufferSamples, preBufferSR)
			for _, ch := range preBufferChunks {
				if playErr := playChunk(ch.samples, ch.rate); playErr != nil {
					if errors.Is(playErr, errPlaybackAborted) {
						return
					}
					log.Printf("[Queue] Player.Play failed on short pre-buffer: %v", playErr)
					synthOrPlayErr = fmt.Sprintf("audio play error: %v", playErr)
					return
				}
			}
		}
		q.mu.Lock()
		aborted := q.currentAborted || q.closed || q.panicked
		q.mu.Unlock()
		if !aborted && spatialProc != nil && player != nil {
			if sp, ok := player.(audio.StereoPlayer); ok {
				if tail := spatialProc.Flush(); len(tail) > 0 {
					if playErr := submitPlayback(false, func() error {
						return sp.PlayStereo(tail, spatialProcSR)
					}); playErr != nil {
						if errors.Is(playErr, errPlaybackAborted) {
							return
						}
						log.Printf("[Queue] Player.PlayStereo failed on spatial tail: %v", playErr)
						synthOrPlayErr = fmt.Sprintf("audio play error: %v", playErr)
						return
					}
				}
			}
		}
	} else {
		samples, sampleRate, err := engine.Synthesize(item.Text, item.VoiceID, speed)
		if err != nil || len(samples) == 0 {
			log.Printf("[Queue] Synthesis failed or returned empty samples: err=%v, sampleCount=%d", err, len(samples))
			if err != nil {
				synthOrPlayErr = fmt.Sprintf("synthesis error: %v", err)
			} else {
				synthOrPlayErr = "synthesis returned empty samples"
			}
			return
		}

		// Check if aborted during synthesis
		q.mu.Lock()
		if q.currentAborted || q.closed || q.panicked {
			q.mu.Unlock()
			log.Printf("[Queue] Playback aborted: item was cancelled during synthesis")
			return
		}
		q.mu.Unlock()

		// Play via audio player
		if player == nil {
			log.Printf("[Queue] Playback skipped: audio player is nil")
			return
		}

		if effectivePitch != 0 {
			sr := sampleRate
			if sr <= 0 {
				sr = 24000
			}
			samples = audio.ShiftPitchSemitones(samples, sr, effectivePitch)
		}

		if needsTranslationChime {
			if chime := q.translationChimeForRate(cfg, sampleRate); len(chime) > 0 {
				combined := make([]float32, 0, len(chime)+len(samples))
				combined = append(combined, chime...)
				combined = append(combined, samples...)
				samples = combined
			}
		}

		log.Printf("[Queue] Playing audio (%d samples at %d Hz)...", len(samples), sampleRate)
		var playErr error
		if spatialOpts != nil {
			prepSamples, sr, prepErr := audio.PrepareSpatialPCM(samples, sampleRate)
			if prepErr != nil {
				log.Printf("[Queue] Invalid spatial PCM sample rate: %v", prepErr)
				synthOrPlayErr = fmt.Sprintf("audio play error: %v", prepErr)
				return
			}
			playErr = submitPlayback(true, func() error {
				return player.PlayWithOptions(prepSamples, sr, audio.PlayOptions{
					Gain:    1.0,
					Spatial: spatialOpts,
				})
			})
		} else {
			playErr = submitPlayback(true, func() error {
				return player.Play(samples, sampleRate)
			})
		}
		if playErr != nil {
			if errors.Is(playErr, errPlaybackAborted) {
				return
			}
			log.Printf("[Queue] Player playback failed: %v", playErr)
			synthOrPlayErr = fmt.Sprintf("audio play error: %v", playErr)
			return
		}
	}

	if player == nil {
		return
	}

	// Wait for playback completion or interruption
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		q.mu.Lock()
		aborted := q.currentAborted || q.closed
		q.mu.Unlock()

		if aborted || !player.IsPlaying() {
			break
		}

		select {
		case <-q.stopPlaybackCh:
			return
		case <-ticker.C:
		}
	}
}

func (q *Queue) translationChimeForRate(cfg *config.Config, targetRate int) []float32 {
	if cfg == nil || !cfg.Translation.PlayChimeBeforeSpeak {
		return nil
	}
	var (
		samples []float32
		rate    int
		err     error
	)
	if q.translationChimeCache != nil {
		samples, rate, err = q.translationChimeCache.ResolveTranslationChime(cfg.Translation.ChimeSoundPath)
	}
	if err != nil || len(samples) == 0 {
		if err != nil {
			log.Printf("[Queue] Custom translation chime load failed (%v), falling back to built-in 3-note chime", err)
		}
		samples, rate = audio.DefaultTranslationChimeSamples()
	}
	if targetRate > 0 && rate > 0 && targetRate != rate {
		return audio.ResamplePCM(samples, rate, targetRate)
	}
	return samples
}

func matchesPlatformAndUser(ev *chat.Event, platform, targetUserID string) bool {
	if ev == nil || !strings.EqualFold(ev.Platform, platform) {
		return false
	}
	return strings.EqualFold(ev.UserID, targetUserID) || strings.EqualFold(ev.UserName, targetUserID)
}

func filterOutIDWithRemoved(slice []*Item, id string, removed []*Item) ([]*Item, []*Item) {
	filtered := make([]*Item, 0, len(slice))
	for _, it := range slice {
		if it.ID == id {
			removed = append(removed, it)
		} else {
			filtered = append(filtered, it)
		}
	}
	return filtered, removed
}

func filterOutUserWithRemoved(slice []*Item, platform string, userID string, removed []*Item) ([]*Item, []*Item) {
	filtered := make([]*Item, 0, len(slice))
	for _, it := range slice {
		if it.Event != nil && matchesPlatformAndUser(it.Event, platform, userID) {
			removed = append(removed, it)
			continue
		}
		filtered = append(filtered, it)
	}
	return filtered, removed
}

func filterOutPlatformWithRemoved(slice []*Item, platform string, removed []*Item) ([]*Item, []*Item) {
	filtered := make([]*Item, 0, len(slice))
	for _, it := range slice {
		if it.Event != nil && strings.EqualFold(it.Event.Platform, platform) {
			removed = append(removed, it)
			continue
		}
		filtered = append(filtered, it)
	}
	return filtered, removed
}

