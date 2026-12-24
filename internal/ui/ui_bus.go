package ui

import (
	"context"
	"fmt"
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
	id          uint64
	active      *atomic.Bool
	eventType   reflect.Type // nil for wildcard subscribers
	isInterface bool
	onSingle    func(UIEvent)
	onBatch     func([]UIEvent)
	onTypedAll  func([]UIEvent) // receives only events matching eventType
}

func (s *uiBusSubscriber) matches(ev UIEvent) bool {
	if s.eventType == nil {
		return true
	}
	t := reflect.TypeOf(ev)
	if t == nil {
		return false
	}
	if s.isInterface {
		return t.Implements(s.eventType)
	}
	return t == s.eventType
}

type uiQueueEntry struct {
	ev        UIEvent
	coalesced bool
}

// UIBus enforces the single-owner UI thread rule: background goroutines emit immutable
// UIEvent values without locking view structs or calling fyne.Do directly. UIBus coalesces
// high-frequency events and drains batches onto the Fyne UI thread via one fyne.Do per batch.
//
// Lock order: dispatchMu is always outer; mu is always inner. mu is never held while
// invoking subscriber callbacks, onDrop callbacks, or dispatchFn.
type UIBus struct {
	dispatchMu    sync.Mutex
	dispatchOwner atomic.Uint64
	closed        atomic.Bool

	mu               sync.Mutex
	syncMode         bool
	flushInterval    time.Duration
	flushIntervalSet bool
	maxPending       int
	dispatchFn       func(func())

	drainDepth     int
	scheduled      bool
	dispatchQueued bool
	timer          *time.Timer
	timerGen       uint64

	queue         []uiQueueEntry
	coalescedIdx  map[string]int
	discreteCount int
	dropCursor    int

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
		coalescedIdx:  make(map[string]int),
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
	fn     func()
	onDrop func()
}

func (uiPostEvent) uiEvent() {}

// uiGuardedEvent wraps a TaskRunner keyed event so its generation token is re-validated
// on the UI thread at delivery time (after any superseding RunLatest/RunDebounced/RunCoalesced,
// CancelKey, or Close) and its pending-delivery bookkeeping / onDrop cleanup runs exactly once.
type uiGuardedEvent struct {
	ev      UIEvent
	isValid func() bool
	done    func()
}

func (uiGuardedEvent) uiEvent() {}

func (g uiGuardedEvent) drop() {
	if g.done != nil {
		g.done()
	}
	if dropFn := eventDropHook(g.ev); dropFn != nil {
		dropFn()
	}
}

type uiGuardedCoalescingEvent struct {
	uiGuardedEvent
	key string
}

func (g uiGuardedCoalescingEvent) CoalesceKey() string { return g.key }

// DropHookEvent is optionally implemented by discrete UIEvents that need a cleanup
// or reconciliation callback if dropped due to bus close or maxPending eviction.
type DropHookEvent interface {
	UIEvent
	OnDrop()
}

func eventDropHook(ev UIEvent) func() {
	switch e := ev.(type) {
	case uiPostEvent:
		return e.onDrop
	case uiGuardedEvent:
		return e.drop
	case uiGuardedCoalescingEvent:
		return e.drop
	case DropHookEvent:
		return e.OnDrop
	default:
		return nil
	}
}

func unwrapGuardedEvent(ev UIEvent) (uiGuardedEvent, bool) {
	switch e := ev.(type) {
	case uiGuardedEvent:
		return e, true
	case uiGuardedCoalescingEvent:
		return e.uiGuardedEvent, true
	default:
		return uiGuardedEvent{}, false
	}
}

// Post queues fn to execute on the Fyne UI thread inside the next UIBus batch drain.
// Safe to call concurrently from background goroutines (asset fetchers, timers).
func (b *UIBus) Post(fn func()) {
	if b == nil || fn == nil {
		return
	}
	b.Emit(uiPostEvent{fn: fn})
}

// PostOrDrop queues fn on the UI thread with a guaranteed fallback: if the bus is
// nil, closed, closes before fn runs, or evicts the queued entry due to maxPending,
// onDrop is invoked instead (outside bus locks) so callers never deadlock waiting on
// a completion barrier.
func (b *UIBus) PostOrDrop(fn, onDrop func()) {
	if b == nil || fn == nil {
		if onDrop != nil {
			onDrop()
		}
		return
	}
	b.Emit(uiPostEvent{fn: fn, onDrop: onDrop})
}

// Emit queues an immutable UIEvent for delivery on the UI thread.
// Emit is safe to call concurrently from any goroutine and never blocks on UI work
// when coalescing or sync mode is active.
func (b *UIBus) Emit(ev UIEvent) {
	if ev == nil {
		return
	}
	if b == nil {
		if dropFn := eventDropHook(ev); dropFn != nil {
			dropFn()
		}
		return
	}

	b.mu.Lock()
	if b.closed.Load() {
		b.mu.Unlock()
		if dropFn := eventDropHook(ev); dropFn != nil {
			dropFn()
		}
		return
	}

	b.emittedCount.Add(1)
	droppedFn := b.enqueueLocked(ev)

	if b.syncMode {
		b.mu.Unlock()
		if droppedFn != nil {
			droppedFn()
		}
		return
	}

	if b.flushInterval > 0 {
		if !b.scheduled && !b.dispatchQueued && b.drainDepth == 0 {
			b.armTimerLocked(b.flushInterval)
		}
		b.mu.Unlock()
		if droppedFn != nil {
			droppedFn()
		}
		return
	}

	// Immediate dispatch mode (flushInterval == 0).
	// If a drain loop is already active on the UI thread (including re-entrant Emit
	// from a handler), the active loop will pick up this event before returning.
	if b.drainDepth > 0 || b.dispatchQueued {
		b.mu.Unlock()
		if droppedFn != nil {
			droppedFn()
		}
		return
	}
	b.dispatchQueued = true
	dispatch := b.dispatchFn
	b.mu.Unlock()

	if droppedFn != nil {
		droppedFn()
	}
	dispatch(b.drainAll)
}

func (b *UIBus) armTimerLocked(delay time.Duration) {
	b.timerGen++
	gen := b.timerGen
	b.scheduled = true
	b.timer = time.AfterFunc(delay, func() {
		b.onTimerFired(gen)
	})
}

func (b *UIBus) hasPendingLocked() bool {
	return b.discreteCount > 0 || len(b.coalescedIdx) > 0
}

func (b *UIBus) compactQueueLocked() {
	live := b.discreteCount + len(b.coalescedIdx)
	if len(b.queue) < 256 || len(b.queue) <= live*2 {
		return
	}
	dst := 0
	for _, entry := range b.queue {
		if entry.ev == nil {
			continue
		}
		b.queue[dst] = entry
		if entry.coalesced {
			if ce, ok := entry.ev.(CoalescingEvent); ok {
				b.coalescedIdx[ce.CoalesceKey()] = dst
			}
		}
		dst++
	}
	clear(b.queue[dst:])
	b.queue = b.queue[:dst]
	b.dropCursor = 0
}

func (b *UIBus) enqueueLocked(ev UIEvent) (droppedOnDrop func()) {
	if ce, ok := ev.(CoalescingEvent); ok {
		if key := ce.CoalesceKey(); key != "" {
			if oldIdx, exists := b.coalescedIdx[key]; exists {
				if oldIdx >= 0 && oldIdx < len(b.queue) {
					droppedOnDrop = eventDropHook(b.queue[oldIdx].ev)
					b.queue[oldIdx].ev = nil
				}
				b.coalescedCount.Add(1)
			}
			b.coalescedIdx[key] = len(b.queue)
			b.queue = append(b.queue, uiQueueEntry{ev: ev, coalesced: true})
			b.compactQueueLocked()
			return droppedOnDrop
		}
	}

	if b.maxPending > 0 && b.discreteCount >= b.maxPending {
		// Drop oldest live discrete event to keep the queue bounded and non-blocking.
		for i := b.dropCursor; i < len(b.queue); i++ {
			if b.queue[i].ev != nil && !b.queue[i].coalesced {
				droppedOnDrop = eventDropHook(b.queue[i].ev)
				b.queue[i].ev = nil
				b.discreteCount--
				b.dropCursor = i + 1
				b.droppedCount.Add(1)
				break
			}
		}
	}
	b.queue = append(b.queue, uiQueueEntry{ev: ev})
	b.discreteCount++
	b.compactQueueLocked()
	return droppedOnDrop
}

func (b *UIBus) onTimerFired(gen uint64) {
	b.mu.Lock()
	if b.closed.Load() || !b.scheduled || b.timerGen != gen {
		b.mu.Unlock()
		return
	}
	b.scheduled = false
	b.timer = nil
	if b.dispatchQueued || b.drainDepth > 0 {
		b.mu.Unlock()
		return
	}
	if !b.hasPendingLocked() {
		b.mu.Unlock()
		return
	}
	b.dispatchQueued = true
	dispatch := b.dispatchFn
	b.mu.Unlock()

	dispatch(b.drainAll)
}

// Flush synchronously drains all pending and coalesced events (including cascading
// events emitted during handlers) on the calling goroutine. Safe to call re-entrantly
// from the active dispatch goroutine.
func (b *UIBus) Flush() {
	if b == nil {
		return
	}
	b.drainAll()
}

func currentGoroutineID() uint64 {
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
	gid := currentGoroutineID()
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
	gid := currentGoroutineID()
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
	b.drainDepth++
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.drainDepth--
		b.mu.Unlock()
	}()

	fn()

	b.drainLocked()
}

func (b *UIBus) drainLocked() {
	b.mu.Lock()
	b.drainDepth++
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.drainDepth--
		if b.drainDepth == 0 && !b.closed.Load() && !b.syncMode && !b.scheduled && !b.dispatchQueued && b.hasPendingLocked() {
			delay := b.flushInterval
			if delay <= 0 {
				delay = time.Millisecond
			}
			b.armTimerLocked(delay)
		}
		b.mu.Unlock()
	}()

	for range defaultUIBusMaxDrainPass {
		b.mu.Lock()
		b.dispatchQueued = false
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
			b.timerGen++
		}
		b.scheduled = false

		if b.closed.Load() || !b.hasPendingLocked() {
			b.mu.Unlock()
			return
		}

		batchLen := b.discreteCount + len(b.coalescedIdx)
		batch := make([]UIEvent, 0, batchLen)
		for _, entry := range b.queue {
			if entry.ev != nil {
				batch = append(batch, entry.ev)
			}
		}
		clear(b.queue)
		b.queue = b.queue[:0]
		clear(b.coalescedIdx)
		b.discreteCount = 0
		b.dropCursor = 0

		subs := make([]uiBusSubscriber, len(b.subs))
		copy(subs, b.subs)
		b.mu.Unlock()

		b.batchCount.Add(1)
		b.dispatchedCount.Add(uint64(len(batch)))
		b.deliverBatch(batch, subs)
	}
}

func (b *UIBus) deliverBatch(batch []UIEvent, subs []uiBusSubscriber) {
	if len(batch) == 0 {
		return
	}
	var pendingEvents []UIEvent
	flushEvents := func() {
		if len(pendingEvents) == 0 {
			return
		}
		if !b.closed.Load() && len(subs) > 0 {
			b.deliverEvents(pendingEvents, subs)
		}
		pendingEvents = pendingEvents[:0]
	}

	for _, raw := range batch {
		ev := raw
		if g, ok := unwrapGuardedEvent(ev); ok {
			if g.done != nil {
				g.done()
			}
			if b.closed.Load() || (g.isValid != nil && !g.isValid()) {
				if dropFn := eventDropHook(g.ev); dropFn != nil {
					dropFn()
				}
				continue
			}
			ev = g.ev
		}
		if post, ok := ev.(uiPostEvent); ok {
			flushEvents()
			if b.closed.Load() {
				if post.onDrop != nil {
					post.onDrop()
				}
			} else if post.fn != nil {
				post.fn()
			}
			continue
		}
		if ev != nil {
			pendingEvents = append(pendingEvents, ev)
		}
	}
	flushEvents()
}

func (b *UIBus) deliverEvents(batch []UIEvent, subs []uiBusSubscriber) {
	for i := range subs {
		if b.closed.Load() {
			return
		}
		sub := &subs[i]
		if sub.active != nil && !sub.active.Load() {
			continue
		}
		switch {
		case sub.onBatch != nil:
			sub.onBatch(batch)
		case sub.onTypedAll != nil:
			var matched []UIEvent
			for _, ev := range batch {
				if sub.matches(ev) {
					matched = append(matched, ev)
				}
			}
			if len(matched) > 0 {
				sub.onTypedAll(matched)
			}
		case sub.onSingle != nil:
			for _, ev := range batch {
				if b.closed.Load() || (sub.active != nil && !sub.active.Load()) {
					break
				}
				if sub.matches(ev) {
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
		eventType:   targetType,
		isInterface: targetType.Kind() == reflect.Interface,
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
		eventType:   targetType,
		isInterface: targetType.Kind() == reflect.Interface,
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
	active := &atomic.Bool{}
	active.Store(true)
	sub.active = active

	b.mu.Lock()
	if b.closed.Load() {
		b.mu.Unlock()
		return func() {}
	}
	b.nextSubID++
	id := b.nextSubID
	sub.id = id
	b.subs = append(b.subs, sub)
	b.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			active.Store(false)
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
	pending := b.discreteCount + len(b.coalescedIdx)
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

// Close stops any pending flush timer, drops queued events (invoking any PostOrDrop
// fallback handlers outside bus locks), and prevents further emissions or subscriptions.
func (b *UIBus) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.closed.Store(true)
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.timerGen++
	b.scheduled = false
	var dropped []func()
	for _, entry := range b.queue {
		if dropFn := eventDropHook(entry.ev); dropFn != nil {
			dropped = append(dropped, dropFn)
		}
	}
	clear(b.queue)
	b.queue = nil
	clear(b.coalescedIdx)
	b.discreteCount = 0
	b.dropCursor = 0
	for i := range b.subs {
		if b.subs[i].active != nil {
			b.subs[i].active.Store(false)
		}
	}
	b.subs = nil
	b.mu.Unlock()

	for _, fn := range dropped {
		fn()
	}
}

// TaskRunner executes context-scoped asynchronous work for windows and tabs, posting
// resulting UIEvents back onto UIBus and cancelling in-flight tasks cleanly on Close.
type TaskRunner struct {
	ctx    context.Context
	cancel context.CancelFunc
	bus    *UIBus
	wg     sync.WaitGroup

	mu      sync.Mutex
	closed  bool
	anonSeq uint64
	keyed   map[string]*keyedTaskState
}

type keyedTaskState struct {
	timerGen          uint64
	runGen            uint64
	pendingDeliveries int
	timer             *time.Timer
	cancel            context.CancelFunc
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
		if ev == nil {
			return
		}
		if ctx.Err() == nil && r.bus != nil {
			r.bus.Emit(ev)
			return
		}
		if dropFn := eventDropHook(ev); dropFn != nil {
			dropFn()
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
	st.runGen++
	gen := st.runGen
	taskCtx, taskCancel := context.WithCancel(r.ctx)
	st.cancel = taskCancel
	r.wg.Go(func() {
		defer taskCancel()
		ev := fn(taskCtx)
		r.emitKeyedResult(key, st, gen, taskCtx, ev)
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
	mapKey := key
	if mapKey == "" {
		r.anonSeq++
		mapKey = fmt.Sprintf("\x00anon-%d", r.anonSeq)
	}
	st := r.ensureKeyedLocked(mapKey)
	r.cancelKeyedLocked(st)
	st.timerGen++
	tGen := st.timerGen
	r.wg.Add(1)
	st.timer = time.AfterFunc(delay, func() {
		defer r.wg.Done()
		r.mu.Lock()
		if r.closed || st.timerGen != tGen {
			r.mu.Unlock()
			return
		}
		st.timer = nil
		st.runGen++
		rGen := st.runGen
		taskCtx, taskCancel := context.WithCancel(r.ctx)
		st.cancel = taskCancel
		r.mu.Unlock()

		defer taskCancel()
		ev := fn(taskCtx)
		r.emitKeyedResult(mapKey, st, rGen, taskCtx, ev)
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
	mapKey := key
	if mapKey == "" {
		r.anonSeq++
		mapKey = fmt.Sprintf("\x00anon-%d", r.anonSeq)
	}
	st := r.ensureKeyedLocked(mapKey)
	if st.timer != nil {
		r.mu.Unlock()
		return
	}
	st.timerGen++
	tGen := st.timerGen
	r.wg.Add(1)
	st.timer = time.AfterFunc(delay, func() {
		defer r.wg.Done()
		r.mu.Lock()
		if r.closed || st.timerGen != tGen {
			r.mu.Unlock()
			return
		}
		st.timer = nil
		if st.cancel != nil {
			st.cancel()
			st.cancel = nil
		}
		st.runGen++
		rGen := st.runGen
		taskCtx, taskCancel := context.WithCancel(r.ctx)
		st.cancel = taskCancel
		r.mu.Unlock()

		defer taskCancel()
		ev := fn(taskCtx)
		r.emitKeyedResult(mapKey, st, rGen, taskCtx, ev)
	})
	r.mu.Unlock()
}

func (r *TaskRunner) emitKeyedResult(mapKey string, st *keyedTaskState, gen uint64, taskCtx context.Context, ev UIEvent) {
	r.mu.Lock()
	stillLatest := !r.closed && st.runGen == gen && taskCtx.Err() == nil
	if st.runGen == gen {
		st.cancel = nil
	}
	if !stillLatest || ev == nil || r.bus == nil {
		r.pruneKeyedLocked(mapKey, st)
		r.mu.Unlock()
		if ev != nil {
			if dropFn := eventDropHook(ev); dropFn != nil {
				dropFn()
			}
		}
		return
	}
	st.pendingDeliveries++
	bus := r.bus
	r.mu.Unlock()

	var doneOnce sync.Once
	doneFn := func() {
		doneOnce.Do(func() {
			r.mu.Lock()
			st.pendingDeliveries--
			r.pruneKeyedLocked(mapKey, st)
			r.mu.Unlock()
		})
	}
	isValidFn := func() bool {
		r.mu.Lock()
		ok := !r.closed && st.runGen == gen
		r.mu.Unlock()
		return ok
	}
	guarded := uiGuardedEvent{ev: ev, isValid: isValidFn, done: doneFn}
	if ce, ok := ev.(CoalescingEvent); ok {
		if ckey := ce.CoalesceKey(); ckey != "" {
			bus.Emit(uiGuardedCoalescingEvent{uiGuardedEvent: guarded, key: ckey})
			return
		}
	}
	bus.Emit(guarded)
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

// PendingKeyCount returns the number of named keyed tasks that currently have an armed debounce/coalesce timer.
func (r *TaskRunner) PendingKeyCount() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for k, st := range r.keyed {
		if len(k) > 0 && k[0] != '\x00' && st.timer != nil {
			n++
		}
	}
	return n
}

// CancelKey cancels any pending debounce timer or in-flight task registered under key,
// and invalidates any already-queued UIBus delivery for that key.
func (r *TaskRunner) CancelKey(key string) {
	if r == nil || key == "" {
		return
	}
	r.mu.Lock()
	if st, ok := r.keyed[key]; ok {
		r.cancelKeyedLocked(st)
		r.pruneKeyedLocked(key, st)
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
	st.timerGen++
	if st.timer != nil {
		stopped := st.timer.Stop()
		st.timer = nil
		if stopped {
			r.wg.Done()
		}
	}
	st.runGen++
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
}

func (r *TaskRunner) pruneKeyedLocked(key string, st *keyedTaskState) {
	if cur, ok := r.keyed[key]; ok && cur == st && st.timer == nil && st.cancel == nil && st.pendingDeliveries == 0 {
		delete(r.keyed, key)
	}
}

// Wait blocks until all currently running tasks and armed timers finish (useful in unit tests).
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
	if e.Status == "" && e.Detail == "" {
		return "platform.badge_refresh." + e.Platform
	}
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
