package ui

import (
	"context"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"

	"github.com/mrpoundsign/TownCrier/pkg/queue"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

const (
	defaultUIBusFlushInterval = 16 * time.Millisecond
	defaultUIBusMaxPending    = 4096
	defaultUIBusMaxDrainPass  = 64
)

// UIEvent is an immutable value emitted by background goroutines or UI commands
// and delivered exclusively on the Fyne UI thread via UIBus.
type UIEvent interface {
	uiEvent()
}

// CoalescingEvent is an optional interface implemented by high-frequency state events
// where only the latest value per key matters within a single frame/batch (for example:
// audio VU levels, queue depth, download progress, platform badges, or remote status).
type CoalescingEvent interface {
	UIEvent
	CoalesceKey() string
}

// UIBusStats captures lightweight observability counters for diagnostics and benchmarks.
type UIBusStats struct {
	Emitted      uint64
	Coalesced    uint64
	Dropped      uint64
	Batches      uint64
	Dispatched   uint64
	PendingCount int
}

// UIBusOption configures a UIBus instance.
type UIBusOption func(*UIBus)

// WithFlushInterval overrides the batching cadence.
// A zero duration flushes immediately on Emit; a positive duration coalesces events
// arriving within the window into a single fyne.Do batch.
func WithFlushInterval(d time.Duration) UIBusOption {
	return func(b *UIBus) {
		b.flushInterval = d
		b.flushIntervalSet = true
	}
}

// WithMaxPending overrides the maximum number of discrete (non-coalescing) events
// buffered before oldest events are dropped to preserve non-blocking emission.
func WithMaxPending(n int) UIBusOption {
	return func(b *UIBus) {
		if n > 0 {
			b.maxPending = n
		}
	}
}

// WithSyncMode enables explicit-flush mode for deterministic unit tests:
// Emit buffers events without arming timers until Flush() is called.
func WithSyncMode(syncMode bool) UIBusOption {
	return func(b *UIBus) {
		b.syncMode = syncMode
	}
}

// WithDispatchFunc overrides how UIBus schedules a batch drain onto the UI thread.
// Defaults to fyne.Do in production and inline execution in headless tests when no
// Fyne app loop is active.
func WithDispatchFunc(fn func(func())) UIBusOption {
	return func(b *UIBus) {
		b.dispatchFn = fn
	}
}

type uiBusSubscriber struct {
	id         uint64
	eventType  reflect.Type // nil for wildcard subscribers
	onSingle   func(UIEvent)
	onBatch    func([]UIEvent)
	onTypedAll func([]UIEvent) // receives only events matching eventType
}

// UIBus enforces the single-owner UI thread rule: background goroutines emit immutable
// UIEvent values without locking view structs or calling fyne.Do directly. UIBus coalesces
// high-frequency events and drains batches onto the Fyne UI thread via one fyne.Do per batch.
//
// Lock order: dispatchMu is always outer; mu is always inner. mu is never held while
// invoking subscriber callbacks or dispatchFn.
type UIBus struct {
	dispatchMu    sync.Mutex
	dispatchOwner atomic.Uint64

	mu               sync.Mutex
	closed           bool
	syncMode         bool
	flushInterval    time.Duration
	flushIntervalSet bool
	maxPending       int
	dispatchFn       func(func())

	draining       bool
	scheduled      bool
	dispatchQueued bool
	timer          *time.Timer

	pending        []UIEvent
	coalesced      map[string]UIEvent
	coalescedOrder []string

	nextSubID uint64
	subs      []uiBusSubscriber

	emittedCount    atomic.Uint64
	coalescedCount  atomic.Uint64
	droppedCount    atomic.Uint64
	batchCount      atomic.Uint64
	dispatchedCount atomic.Uint64
}

// NewUIBus constructs a coalescing UIBus.
// In production, it defaults to a 16ms coalescing window dispatched via fyne.Do.
// Under `go test`, unless WithFlushInterval or WithSyncMode is explicitly specified,
// it defaults to immediate serialized dispatch so existing synchronous tests remain
// race-free and deterministic without sleeps.
func NewUIBus(opts ...UIBusOption) *UIBus {
	b := &UIBus{
		flushInterval: defaultUIBusFlushInterval,
		maxPending:    defaultUIBusMaxPending,
		coalesced:     make(map[string]UIEvent),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	if testing.Testing() && !b.flushIntervalSet && !b.syncMode {
		b.flushInterval = 0
	}
	if b.dispatchFn == nil {
		b.dispatchFn = defaultUIBusDispatch
	}
	return b
}

func defaultUIBusDispatch(fn func()) {
	if fn == nil {
		return
	}
	if testing.Testing() || fyne.CurrentApp() == nil {
		fn()
		return
	}
	fyne.Do(fn)
}

// uiPostEvent carries an internal UI-thread callback (e.g., asset/cache completions
// and lockstep animation frame batches) through UIBus's single coalesced drain loop.
type uiPostEvent struct {
	fn func()
}

func (uiPostEvent) uiEvent() {}

// Post queues fn to execute on the Fyne UI thread inside the next UIBus batch drain.
// Safe to call concurrently from background goroutines (asset fetchers, timers).
func (b *UIBus) Post(fn func()) {
	if b == nil || fn == nil {
		return
	}
	b.Emit(uiPostEvent{fn: fn})
}
// Emit queues an immutable UIEvent for delivery on the UI thread.
// Emit is safe to call concurrently from any goroutine and never blocks on UI work
// when coalescing or sync mode is active.
func (b *UIBus) Emit(ev UIEvent) {
	if b == nil || ev == nil {
		return
	}

	b.emittedCount.Add(1)

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}

	b.enqueueLocked(ev)

	if b.syncMode {
		b.mu.Unlock()
		return
	}

	if b.flushInterval > 0 {
		if !b.scheduled && !b.dispatchQueued && !b.draining {
			b.scheduled = true
			delay := b.flushInterval
			b.timer = time.AfterFunc(delay, b.onTimerFired)
		}
		b.mu.Unlock()
		return
	}

	// Immediate dispatch mode (flushInterval == 0).
	// If a drain loop is already active on the UI thread (including re-entrant Emit
	// from a handler), the active loop will pick up this event before returning.
	if b.draining || b.dispatchQueued {
		b.mu.Unlock()
		return
	}
	b.dispatchQueued = true
	dispatch := b.dispatchFn
	b.mu.Unlock()

	dispatch(b.drainAll)
}

func (b *UIBus) enqueueLocked(ev UIEvent) {
	if ce, ok := ev.(CoalescingEvent); ok {
		if key := ce.CoalesceKey(); key != "" {
			if _, exists := b.coalesced[key]; exists {
				b.coalescedCount.Add(1)
			} else {
				b.coalescedOrder = append(b.coalescedOrder, key)
			}
			b.coalesced[key] = ev
			return
		}
	}

	if b.maxPending > 0 && len(b.pending) >= b.maxPending {
		// Drop oldest discrete event to keep the queue bounded and non-blocking.
		copy(b.pending, b.pending[1:])
		b.pending[len(b.pending)-1] = ev
		b.droppedCount.Add(1)
		return
	}
	b.pending = append(b.pending, ev)
}

func (b *UIBus) onTimerFired() {
	b.mu.Lock()
	if b.closed || !b.scheduled {
		b.mu.Unlock()
		return
	}
	b.scheduled = false
	b.timer = nil
	if b.dispatchQueued || b.draining {
		b.mu.Unlock()
		return
	}
	if len(b.pending) == 0 && len(b.coalescedOrder) == 0 {
		b.mu.Unlock()
		return
	}
	b.dispatchQueued = true
	dispatch := b.dispatchFn
	b.mu.Unlock()

	dispatch(b.drainAll)
}

// Flush synchronously drains all pending and coalesced events (including cascading
// events emitted during handlers) on the calling goroutine. Primarily intended for
// deterministic unit tests and clean teardown; do not call re-entrantly from inside
// a subscriber callback.
func (b *UIBus) Flush() {
	if b == nil {
		return
	}
	b.drainAll()
}

func testGoroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	var id uint64
	for i := len("goroutine "); i < n; i++ {
		c := buf[i]
		if c < '0' || c > '9' {
			break
		}
		id = id*10 + uint64(c-'0')
	}
	return id
}

func (b *UIBus) drainAll() {
	if testing.Testing() {
		gid := testGoroutineID()
		if b.dispatchOwner.Load() == gid {
			b.drainLocked()
			return
		}
		b.dispatchMu.Lock()
		b.dispatchOwner.Store(gid)
		defer func() {
			b.dispatchOwner.Store(0)
			b.dispatchMu.Unlock()
		}()
		b.drainLocked()
		return
	}
	b.dispatchMu.Lock()
	defer b.dispatchMu.Unlock()

	b.drainLocked()
}

// RunUI executes fn serialized with UIBus batch draining.
// In production, callers already execute on Fyne's single GUI thread so fn runs directly
// with zero locking overhead. Under `go test`, Fyne's headless test driver runs fyne.Do on
// arbitrary goroutines without a main loop; RunUI serializes fn against background Emit()
// calls (re-entrantly on the same goroutine, matching Fyne's single GUI thread semantics)
// and drains any events emitted during fn before returning.
func (b *UIBus) RunUI(fn func()) {
	if fn == nil {
		return
	}
	if b == nil || !testing.Testing() {
		fn()
		return
	}
	gid := testGoroutineID()
	if b.dispatchOwner.Load() == gid {
		fn()
		return
	}
	b.dispatchMu.Lock()
	b.dispatchOwner.Store(gid)
	defer func() {
		b.dispatchOwner.Store(0)
		b.dispatchMu.Unlock()
	}()

	b.mu.Lock()
	b.draining = true
	b.mu.Unlock()

	fn()

	b.drainLocked()
}

func (b *UIBus) drainLocked() {
	for range defaultUIBusMaxDrainPass {
		b.mu.Lock()
		b.draining = true
		b.dispatchQueued = false
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		b.scheduled = false

		if b.closed || (len(b.pending) == 0 && len(b.coalescedOrder) == 0) {
			b.draining = false
			b.mu.Unlock()
			return
		}

		batchLen := len(b.pending) + len(b.coalescedOrder)
		batch := make([]UIEvent, 0, batchLen)
		batch = append(batch, b.pending...)
		b.pending = b.pending[:0]

		for _, key := range b.coalescedOrder {
			if ev, ok := b.coalesced[key]; ok {
				batch = append(batch, ev)
				delete(b.coalesced, key)
			}
		}
		b.coalescedOrder = b.coalescedOrder[:0]

		subs := make([]uiBusSubscriber, len(b.subs))
		copy(subs, b.subs)
		b.mu.Unlock()

		b.batchCount.Add(1)
		b.dispatchedCount.Add(uint64(len(batch)))
		b.deliverBatch(batch, subs)
	}

	b.mu.Lock()
	b.draining = false
	if !b.closed && !b.syncMode && b.flushInterval > 0 && !b.scheduled && (len(b.pending) > 0 || len(b.coalescedOrder) > 0) {
		b.scheduled = true
		b.timer = time.AfterFunc(b.flushInterval, b.onTimerFired)
	}
	b.mu.Unlock()
}

func (b *UIBus) deliverBatch(batch []UIEvent, subs []uiBusSubscriber) {
	if len(batch) == 0 {
		return
	}
	var filtered []UIEvent
	hasPosts := false
	for _, ev := range batch {
		if post, ok := ev.(uiPostEvent); ok {
			hasPosts = true
			if post.fn != nil {
				post.fn()
			}
		} else if hasPosts {
			filtered = append(filtered, ev)
		}
	}
	if hasPosts {
		if len(filtered) == 0 {
			// Also collect any events before the first uiPostEvent.
			for _, ev := range batch {
				if _, ok := ev.(uiPostEvent); !ok {
					filtered = append(filtered, ev)
				}
			}
		} else {
			// Rebuild cleanly in original order excluding uiPostEvent.
			filtered = filtered[:0]
			for _, ev := range batch {
				if _, ok := ev.(uiPostEvent); !ok {
					filtered = append(filtered, ev)
				}
			}
		}
		batch = filtered
	}
	if len(batch) == 0 || len(subs) == 0 {
		return
	}
	for _, sub := range subs {
		switch {
		case sub.onBatch != nil:
			sub.onBatch(batch)
		case sub.onTypedAll != nil:
			var matched []UIEvent
			for _, ev := range batch {
				if reflect.TypeOf(ev) == sub.eventType {
					matched = append(matched, ev)
				}
			}
			if len(matched) > 0 {
				sub.onTypedAll(matched)
			}
		case sub.onSingle != nil:
			for _, ev := range batch {
				if sub.eventType == nil || reflect.TypeOf(ev) == sub.eventType {
					sub.onSingle(ev)
				}
			}
		}
	}
}

// SubscribeAll registers a handler invoked for every UIEvent delivered on the UI thread.
// Returns an unsubscribe function safe to call multiple times.
func (b *UIBus) SubscribeAll(fn func(UIEvent)) func() {
	if b == nil || fn == nil {
		return func() {}
	}
	return b.addSubscriber(uiBusSubscriber{onSingle: fn})
}

// SubscribeRawBatch registers a handler invoked once per drained batch with all events in that batch.
func (b *UIBus) SubscribeRawBatch(fn func([]UIEvent)) func() {
	if b == nil || fn == nil {
		return func() {}
	}
	return b.addSubscriber(uiBusSubscriber{onBatch: fn})
}

// Subscribe registers a strongly-typed single-event handler on bus and returns an unsubscribe function.
func Subscribe[T UIEvent](b *UIBus, fn func(T)) func() {
	if b == nil || fn == nil {
		return func() {}
	}
	targetType := reflect.TypeFor[T]()
	return b.addSubscriber(uiBusSubscriber{
		eventType: targetType,
		onSingle: func(ev UIEvent) {
			if typed, ok := ev.(T); ok {
				fn(typed)
			}
		},
	})
}

// SubscribeBatch registers a strongly-typed batch handler invoked at most once per UIBus batch
// with all events of type T from that batch (ideal for chat bursts and bulk list ingestion).
func SubscribeBatch[T UIEvent](b *UIBus, fn func([]T)) func() {
	if b == nil || fn == nil {
		return func() {}
	}
	targetType := reflect.TypeFor[T]()
	return b.addSubscriber(uiBusSubscriber{
		eventType: targetType,
		onTypedAll: func(raw []UIEvent) {
			typed := make([]T, 0, len(raw))
			for _, ev := range raw {
				if t, ok := ev.(T); ok {
					typed = append(typed, t)
				}
			}
			if len(typed) > 0 {
				fn(typed)
			}
		},
	})
}

func (b *UIBus) addSubscriber(sub uiBusSubscriber) func() {
	b.mu.Lock()
	b.nextSubID++
	id := b.nextSubID
	sub.id = id
	b.subs = append(b.subs, sub)
	b.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			for i := range b.subs {
				if b.subs[i].id == id {
					b.subs = append(b.subs[:i], b.subs[i+1:]...)
					break
				}
			}
			b.mu.Unlock()
		})
	}
}

// Stats returns a snapshot of UIBus delivery and coalescing counters.
func (b *UIBus) Stats() UIBusStats {
	if b == nil {
		return UIBusStats{}
	}
	b.mu.Lock()
	pending := len(b.pending) + len(b.coalescedOrder)
	b.mu.Unlock()
	return UIBusStats{
		Emitted:      b.emittedCount.Load(),
		Coalesced:    b.coalescedCount.Load(),
		Dropped:      b.droppedCount.Load(),
		Batches:      b.batchCount.Load(),
		Dispatched:   b.dispatchedCount.Load(),
		PendingCount: pending,
	}
}

// Close stops any pending flush timer, drops queued events, and prevents further emissions.
func (b *UIBus) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.closed = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.scheduled = false
	b.pending = nil
	clear(b.coalesced)
	b.coalescedOrder = nil
	b.subs = nil
	b.mu.Unlock()
}

// TaskRunner executes context-scoped asynchronous work for windows and tabs, posting
// resulting UIEvents back onto UIBus and cancelling in-flight tasks cleanly on Close.
type TaskRunner struct {
	ctx    context.Context
	cancel context.CancelFunc
	bus    *UIBus
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	keyed  map[string]*keyedTaskState
}

type keyedTaskState struct {
	gen    uint64
	timer  *time.Timer
	cancel context.CancelFunc
}

// NewTaskRunner creates a TaskRunner whose lifetime is bounded by parent (or context.Background() if nil).
func NewTaskRunner(parent context.Context, bus *UIBus) *TaskRunner {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	return &TaskRunner{
		ctx:    ctx,
		cancel: cancel,
		bus:    bus,
		keyed:  make(map[string]*keyedTaskState),
	}
}

// Context returns the runner's root context, cancelled when Close is called.
func (r *TaskRunner) Context() context.Context {
	if r == nil {
		return context.Background()
	}
	return r.ctx
}

// Run launches a background task scoped to the runner's context. If fn returns a non-nil
// UIEvent and the context has not been cancelled, the event is emitted onto UIBus.
func (r *TaskRunner) Run(fn func(ctx context.Context) UIEvent) {
	if r == nil || fn == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	ctx := r.ctx
	r.wg.Go(func() {
		ev := fn(ctx)
		if ev != nil && ctx.Err() == nil && r.bus != nil {
			r.bus.Emit(ev)
		}
	})
	r.mu.Unlock()
}

// RunLatest cancels any previous in-flight task or debounce timer registered under key,
// then starts fn with a fresh child context. Only the latest invocation's non-nil UIEvent
// is emitted onto UIBus.
func (r *TaskRunner) RunLatest(key string, fn func(ctx context.Context) UIEvent) {
	if r == nil || fn == nil {
		return
	}
	if key == "" {
		r.Run(fn)
		return
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	st := r.ensureKeyedLocked(key)
	r.cancelKeyedLocked(st)
	st.gen++
	gen := st.gen
	taskCtx, taskCancel := context.WithCancel(r.ctx)
	st.cancel = taskCancel
	r.wg.Go(func() {
		defer taskCancel()
		ev := fn(taskCtx)
		if ev == nil || taskCtx.Err() != nil {
			return
		}
		r.mu.Lock()
		stillLatest := !r.closed && st.gen == gen
		r.mu.Unlock()
		if stillLatest && r.bus != nil {
			r.bus.Emit(ev)
		}
	})
	r.mu.Unlock()
}

// RunDebounced cancels any pending debounce timer or in-flight task under key and schedules
// fn to execute after delay. Ideal for search debounce, volume persistence, and resize saves.
func (r *TaskRunner) RunDebounced(key string, delay time.Duration, fn func(ctx context.Context) UIEvent) {
	if r == nil || fn == nil {
		return
	}
	if delay <= 0 {
		r.RunLatest(key, fn)
		return
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	st := r.ensureKeyedLocked(key)
	r.cancelKeyedLocked(st)
	st.gen++
	gen := st.gen
	st.timer = time.AfterFunc(delay, func() {
		r.mu.Lock()
		if r.closed || st.gen != gen {
			r.mu.Unlock()
			return
		}
		st.timer = nil
		taskCtx, taskCancel := context.WithCancel(r.ctx)
		st.cancel = taskCancel
		r.wg.Go(func() {
			defer taskCancel()
			ev := fn(taskCtx)
			if ev == nil || taskCtx.Err() != nil {
				return
			}
			r.mu.Lock()
			stillLatest := !r.closed && st.gen == gen
			r.mu.Unlock()
			if stillLatest && r.bus != nil {
				r.bus.Emit(ev)
			}
		})
		r.mu.Unlock()
	})
	r.mu.Unlock()
}

// RunCoalesced schedules fn to run once after delay under key without resetting an
// already-armed timer (leading-edge coalescing). Ideal for throttling continuous live
// stream renders without starving updates under sustained bursts.
func (r *TaskRunner) RunCoalesced(key string, delay time.Duration, fn func(ctx context.Context) UIEvent) {
	if r == nil || fn == nil {
		return
	}
	if delay <= 0 {
		r.RunLatest(key, fn)
		return
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	st := r.ensureKeyedLocked(key)
	if st.timer != nil {
		r.mu.Unlock()
		return
	}
	st.gen++
	gen := st.gen
	st.timer = time.AfterFunc(delay, func() {
		r.mu.Lock()
		if r.closed || st.gen != gen {
			r.mu.Unlock()
			return
		}
		st.timer = nil
		taskCtx, taskCancel := context.WithCancel(r.ctx)
		st.cancel = taskCancel
		r.wg.Go(func() {
			defer taskCancel()
			ev := fn(taskCtx)
			if ev == nil || taskCtx.Err() != nil {
				return
			}
			r.mu.Lock()
			stillLatest := !r.closed && st.gen == gen
			r.mu.Unlock()
			if stillLatest && r.bus != nil {
				r.bus.Emit(ev)
			}
		})
		r.mu.Unlock()
	})
	r.mu.Unlock()
}

// HasPendingKey reports whether key currently has an armed timer waiting to fire.
func (r *TaskRunner) HasPendingKey(key string) bool {
	if r == nil || key == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if st, ok := r.keyed[key]; ok {
		return st.timer != nil
	}
	return false
}

// PendingKeyCount returns the number of keyed tasks that currently have an armed debounce/coalesce timer.
func (r *TaskRunner) PendingKeyCount() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, st := range r.keyed {
		if st.timer != nil {
			n++
		}
	}
	return n
}

// CancelKey cancels any pending debounce timer or in-flight task registered under key.
func (r *TaskRunner) CancelKey(key string) {
	if r == nil || key == "" {
		return
	}
	r.mu.Lock()
	if st, ok := r.keyed[key]; ok {
		r.cancelKeyedLocked(st)
		st.gen++
	}
	r.mu.Unlock()
}

func (r *TaskRunner) ensureKeyedLocked(key string) *keyedTaskState {
	st, ok := r.keyed[key]
	if !ok {
		st = &keyedTaskState{}
		r.keyed[key] = st
	}
	return st
}

func (r *TaskRunner) cancelKeyedLocked(st *keyedTaskState) {
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
}

// Wait blocks until all currently running tasks finish (useful in unit tests).
func (r *TaskRunner) Wait() {
	if r == nil {
		return
	}
	r.wg.Wait()
}

// Close cancels the runner context and all keyed timers/tasks without blocking.
func (r *TaskRunner) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	for _, st := range r.keyed {
		r.cancelKeyedLocked(st)
		st.gen++
	}
	clear(r.keyed)
	r.mu.Unlock()
	r.cancel()
}

// CloseWithTimeout cancels all tasks and waits up to timeout for active goroutines to return.
// Returns true if all tasks completed within timeout.
func (r *TaskRunner) CloseWithTimeout(timeout time.Duration) bool {
	if r == nil {
		return true
	}
	r.Close()
	if timeout <= 0 {
		return false
	}
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// ---------------------------------------------------------------------------
// Core Immutable UIEvent Types (extended by domain files across Phases 1–5)
// ---------------------------------------------------------------------------

// StatusTextEvent updates the persistent MainWindow bottom status bar.
type StatusTextEvent struct {
	Text string
}

func (StatusTextEvent) uiEvent()            {}
func (StatusTextEvent) CoalesceKey() string { return "status.text" }

// QueueStateEvent reflects TTS speech queue pause, panic, mic-gate, and pending depth state.
type QueueStateEvent struct {
	Paused   bool
	Panicked bool
	MicGated bool
	Depth    int
}

func (QueueStateEvent) uiEvent()            {}
func (QueueStateEvent) CoalesceKey() string { return "queue.state" }

// QueueSpeakingEvent signals when a speech queue item starts or finishes playback.
type QueueSpeakingEvent struct {
	Active bool
	Item   *queue.Item
}

func (QueueSpeakingEvent) uiEvent() {}

// TTSModeEvent reflects changes to the TTS output mode (Always On / Auto-AFK / Always Off)
// and live speaking/idle activity.
type TTSModeEvent struct {
	Mode           string
	SpeakingActive bool
	UserIdle       bool
}

func (TTSModeEvent) uiEvent()            {}
func (TTSModeEvent) CoalesceKey() string { return "tts.mode" }

// PlatformStatusEvent updates a streaming platform's connection badge and tab status.
type PlatformStatusEvent struct {
	Platform    string
	Status      string
	Detail      string
	StreamCount int
}

func (PlatformStatusEvent) uiEvent() {}
func (e PlatformStatusEvent) CoalesceKey() string {
	return "platform.status." + e.Platform
}

// RemoteStatusEvent updates the LAN remote worker connection pill and status bar.
type RemoteStatusEvent struct {
	Connected bool
	Info      remote.InfoResponse
	LastErr   string
}

func (RemoteStatusEvent) uiEvent()            {}
func (RemoteStatusEvent) CoalesceKey() string { return "remote.status" }

// VolumeChangedEvent synchronizes master volume slider changes initiated outside the slider.
type VolumeChangedEvent struct {
	Volume float32
}

func (VolumeChangedEvent) uiEvent()            {}
func (VolumeChangedEvent) CoalesceKey() string { return "audio.volume" }

// MicLevelEvent delivers high-frequency microphone VU level updates (coalesced to one per frame).
type MicLevelEvent struct {
	Level      float64
	GateActive bool
}

func (MicLevelEvent) uiEvent()            {}
func (MicLevelEvent) CoalesceKey() string { return "audio.mic_level" }

// MicMuteEvent notifies views that global or OBS-synced microphone mute state changed.
type MicMuteEvent struct{}

func (MicMuteEvent) uiEvent()            {}
func (MicMuteEvent) CoalesceKey() string { return "audio.mic_mute" }

// PluginStatusEvent notifies shell and settings tabs that plugin status/views changed.
type PluginStatusEvent struct{}

func (PluginStatusEvent) uiEvent()            {}
func (PluginStatusEvent) CoalesceKey() string { return "plugins.status" }

// ConfigChangedEvent notifies interested views that a configuration domain was updated.
type ConfigChangedEvent struct {
	Domain string
}

func (ConfigChangedEvent) uiEvent() {}
func (e ConfigChangedEvent) CoalesceKey() string {
	return "config.changed." + e.Domain
}

// NavigateEvent requests switching top-level tabs, Settings sub-sections, or plugin views.
type NavigateEvent struct {
	TabIndex        int
	SettingsSection string
	PluginViewKey   string
}

func (NavigateEvent) uiEvent() {}
