package queue

import (
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

type mockPlayer struct {
	mu                  sync.Mutex
	playing             atomic.Bool
	paused              atomic.Bool
	stopCount           atomic.Int32
	pauseCount          atomic.Int32
	resumeSentenceCount atomic.Int32
	boundaryCount       atomic.Int32
	samples             []float32
}

func (m *mockPlayer) Play(samples []float32, sampleRate int) error {
	m.mu.Lock()
	m.samples = append(m.samples, samples...)
	m.mu.Unlock()
	return nil
}

func (m *mockPlayer) PlayWithOptions(samples []float32, sampleRate int, opts audio.PlayOptions) error {
	return m.Play(samples, sampleRate)
}

func (m *mockPlayer) Pause() {
	m.paused.Store(true)
	m.pauseCount.Add(1)
}
func (m *mockPlayer) Resume() { m.paused.Store(false) }
func (m *mockPlayer) ResumeFromSentenceStart() {
	m.paused.Store(false)
	m.resumeSentenceCount.Add(1)
}
func (m *mockPlayer) RewindSentence()       {}
func (m *mockPlayer) IsPaused() bool        { return m.paused.Load() }
func (m *mockPlayer) MarkSentenceBoundary() { m.boundaryCount.Add(1) }

func (m *mockPlayer) Stop() {
	m.stopCount.Add(1)
	m.playing.Store(false)
	m.paused.Store(false)
	m.mu.Lock()
	m.samples = m.samples[:0]
	m.mu.Unlock()
}

func (m *mockPlayer) PanicStop()  { m.Stop() }
func (m *mockPlayer) ResetPanic() { m.playing.Store(false); m.paused.Store(false) }
func (m *mockPlayer) SwitchDevice(dev string) error { return nil }
func (m *mockPlayer) SetVolume(vol float32) {}
func (m *mockPlayer) Volume() float32       { return 1.0 }
func (m *mockPlayer) IsPlaying() bool       { return m.playing.Load() }
func (m *mockPlayer) Close() error          { return nil }
func (m *mockPlayer) SetFallbackListener(fn func(reason string)) {}

type mockEngine struct {
	mu           sync.Mutex
	synthesized  []string
	speeds       []float32
	synthLatency time.Duration
}

func (m *mockEngine) Synthesize(text string, voiceID string, speed float32) ([]float32, int, error) {
	m.mu.Lock()
	m.synthesized = append(m.synthesized, text)
	m.speeds = append(m.speeds, speed)
	lat := m.synthLatency
	m.mu.Unlock()

	if lat > 0 {
		time.Sleep(lat)
	}

	return []float32{0.1, 0.2, 0.3}, 24000, nil
}

func (m *mockEngine) Voices() []string { return []string{"af_bella"} }
func (m *mockEngine) NumSpeakers() int { return 1 }
func (m *mockEngine) Close() error     { return nil }

func TestQueuePriority(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	// Pause queue while filling to test dequeue order
	q.Pause()

	// 1. Enqueue normal chat message first
	_ = q.Enqueue(&Item{
		ID:       "chat-1",
		Text:     "chat message 1",
		Priority: 1,
	})

	// 2. Enqueue event message second
	_ = q.Enqueue(&Item{
		ID:       "sub-1",
		Text:     "user subscribed!",
		Priority: 0,
	})

	if q.Depth() != 2 {
		t.Fatalf("expected depth 2, got %d", q.Depth())
	}

	// Resume queue and let it process
	var startedOrder []string
	var mu sync.Mutex
	done := make(chan struct{})

	q.SetOnItemFinished(func(item *Item) {
		mu.Lock()
		startedOrder = append(startedOrder, item.ID)
		if len(startedOrder) == 2 {
			close(done)
		}
		mu.Unlock()
		player.Stop() // simulate immediate playback finish
	})

	q.Resume()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for items to process")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(startedOrder) != 2 {
		t.Fatalf("expected 2 items processed, got %d", len(startedOrder))
	}
	// Sub (Priority 0) should be processed BEFORE chat (Priority 1)
	if startedOrder[0] != "sub-1" || startedOrder[1] != "chat-1" {
		t.Errorf("expected [sub-1, chat-1], got %v", startedOrder)
	}
}

func TestQueueStalenessD30(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()
	cfg.Queue.MaxAgeSeconds = 1 // 1 second for fast test

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	q.Pause()

	// Enqueue old chat message (2 seconds ago)
	_ = q.Enqueue(&Item{
		ID:         "stale-chat",
		Text:       "this chat is stale",
		Priority:   1,
		EnqueuedAt: time.Now().Add(-2 * time.Second),
	})

	// Enqueue old event message (2 seconds ago) - should NEVER be dropped
	_ = q.Enqueue(&Item{
		ID:         "old-event",
		Text:       "this event is old but preserved",
		Priority:   0,
		EnqueuedAt: time.Now().Add(-2 * time.Second),
	})

	// Enqueue fresh chat message
	_ = q.Enqueue(&Item{
		ID:         "fresh-chat",
		Text:       "this chat is fresh",
		Priority:   1,
		EnqueuedAt: time.Now(),
	})

	var finished []string
	var mu sync.Mutex
	done := make(chan struct{})

	q.SetOnItemFinished(func(item *Item) {
		mu.Lock()
		finished = append(finished, item.ID)
		if len(finished) == 2 {
			close(done)
		}
		mu.Unlock()
		player.Stop()
	})

	q.Resume()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queue processing")
	}

	mu.Lock()
	defer mu.Unlock()
	// Stale chat should have been dropped! Only old-event and fresh-chat should finish.
	for _, id := range finished {
		if id == "stale-chat" {
			t.Errorf("stale chat message was processed when it should have been dropped")
		}
	}
	if len(finished) != 2 {
		t.Errorf("expected 2 finished items, got %d: %v", len(finished), finished)
	}
}

func TestQueueModerationCancel(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{synthLatency: 50 * time.Millisecond}
	cfg := config.DefaultConfig()

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()
	q.Pause()

	// Enqueue messages
	_ = q.Enqueue(&Item{
		ID:       "msg-1",
		Event:    &chat.Event{Platform: "twitch", UserID: "bad_user", ID: "msg-1"},
		Text:     "bad message 1",
		Priority: 1,
	})
	_ = q.Enqueue(&Item{
		ID:       "msg-2",
		Event:    &chat.Event{Platform: "twitch", UserID: "bad_user", ID: "msg-2"},
		Text:     "bad message 2",
		Priority: 1,
	})
	_ = q.Enqueue(&Item{
		ID:       "msg-3",
		Event:    &chat.Event{Platform: "twitch", UserID: "good_user", ID: "msg-3"},
		Text:     "good message",
		Priority: 1,
	})

	// Moderation ban: CancelUser for bad_user
	q.CancelUser("twitch", "bad_user")

	if q.Depth() != 1 {
		t.Errorf("expected depth 1 after user cancellation, got %d", q.Depth())
	}

	// Cancel remaining message by ID
	q.CancelMessage("msg-3")
	if q.Depth() != 0 {
		t.Errorf("expected depth 0 after message cancellation, got %d", q.Depth())
	}
}

func TestQueuePanicMute(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	q.Pause()

	for i := range 5 {
		_ = q.Enqueue(&Item{
			ID:       string(rune('a' + i)),
			Text:     "message",
			Priority: 1,
		})
	}

	if q.Depth() != 5 {
		t.Fatalf("expected depth 5, got %d", q.Depth())
	}

	q.Panic()

	if !q.IsPanicked() {
		t.Error("expected queue to be in panicked state after Panic()")
	}
	if q.Depth() != 0 {
		t.Errorf("expected depth 0 after Panic, got %d", q.Depth())
	}
	if player.stopCount.Load() == 0 {
		t.Errorf("expected player.Stop() to be called on Panic")
	}

	// Items enqueued while panicked should be ignored
	_ = q.Enqueue(&Item{ID: "ignored", Text: "should drop", Priority: 1})
	if q.Depth() != 0 {
		t.Errorf("expected item enqueued during panic to be dropped, got depth %d", q.Depth())
	}

	// TogglePanic should clear panic state
	if q.TogglePanic() {
		t.Error("expected TogglePanic to return false when clearing panic")
	}
	if q.IsPanicked() || q.IsPaused() {
		t.Error("expected queue to be unpanicked and unpaused after TogglePanic")
	}
}

func TestQueueFastCatchup(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultSpeed = 1.2
	cfg.Queue.CatchupThreshold = 5
	cfg.Queue.CatchupSpeed = 1.3

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	q.Pause()

	// Enqueue 6 items (exceeds threshold 5 when first item is popped, leaving 5 pending)
	// Leave Speed: 0 so it inherits DefaultSpeed (1.2) and multiplies by CatchupSpeed (1.3) -> 1.56
	for i := range 6 {
		_ = q.Enqueue(&Item{
			ID:       string(rune('1' + i)),
			Text:     "message",
			Speed:    0,
			Priority: 1,
		})
	}

	var startedSpeed float32
	done := make(chan struct{})
	var once sync.Once
	q.SetOnItemStarted(func(item *Item) {
		once.Do(func() {
			startedSpeed = item.Speed
		})
	})
	q.SetOnItemFinished(func(item *Item) {
		select {
		case <-done:
		default:
			close(done)
		}
	})

	q.Resume()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for catchup item")
	}

	engine.mu.Lock()
	var firstSpeed float32
	if len(engine.speeds) > 0 {
		firstSpeed = engine.speeds[0]
	}
	engine.mu.Unlock()

	// Should have 1.2 * 1.3 = 1.56 speed
	if firstSpeed < 1.55 || firstSpeed > 1.57 {
		t.Errorf("expected fast catchup speed ~1.56 (1.2 * 1.3), got %f", firstSpeed)
	}
	if startedSpeed < 1.55 || startedSpeed > 1.57 {
		t.Errorf("expected onItemStarted item.Speed ~1.56, got %f", startedSpeed)
	}
}

func TestQueuePauseResume(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	q.Pause()
	if !q.IsPaused() {
		t.Error("expected queue to be paused")
	}

	_ = q.Enqueue(&Item{
		ID:       "msg-1",
		Text:     "test",
		Priority: 1,
	})

	// Wait a bit, nothing should be processed while paused
	time.Sleep(50 * time.Millisecond)
	if q.Depth() != 1 {
		t.Errorf("expected item to remain queued while paused, got depth %d", q.Depth())
	}

	// Resume
	done := make(chan struct{})
	q.SetOnItemFinished(func(item *Item) {
		close(done)
	})

	q.Resume()
	if q.IsPaused() {
		t.Error("expected queue to not be paused after resume")
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for item after resume")
	}
}

func TestQueueMidSpeechPauseResume(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{synthLatency: 10 * time.Millisecond}
	cfg := config.DefaultConfig()

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	started := make(chan struct{})
	q.SetOnItemStarted(func(item *Item) {
		player.playing.Store(true)
		close(started)
	})

	_ = q.Enqueue(&Item{
		ID:       "msg-mid-pause",
		Text:     "Pause me mid speech please",
		Priority: 1,
	})

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for item to start")
	}

	// Give a moment for playback loop to be active
	time.Sleep(20 * time.Millisecond)

	// Pause mid-speech
	q.Pause()
	if !q.IsPaused() {
		t.Fatal("expected queue to be paused")
	}
	if !player.IsPaused() {
		t.Fatal("expected player to be paused mid-speech")
	}

	// Rewind sentence while paused
	q.RewindSentence()

	// Resume
	q.Resume()
	if q.IsPaused() {
		t.Fatal("expected queue unpaused")
	}
	if player.IsPaused() {
		t.Fatal("expected player unpaused after resume")
	}

	// Unblock player so item completes
	player.playing.Store(false)
}

type mockStreamingEngine struct {
	mockEngine
	clauses [][]float32
}

func (m *mockStreamingEngine) SynthesizeStream(text string, voiceID string, speed float32, onChunk tts.StreamCallback) error {
	m.mu.Lock()
	m.synthesized = append(m.synthesized, text)
	m.speeds = append(m.speeds, speed)
	chunks := m.clauses
	m.mu.Unlock()

	for _, c := range chunks {
		if !onChunk(c, 24000) {
			break
		}
	}
	return nil
}

func TestQueueStreamingClauses(t *testing.T) {
	player := &mockPlayer{}
	sEng := &mockStreamingEngine{
		clauses: [][]float32{
			{0.1, 0.2},
			{0.3, 0.4},
			{0.5, 0.6},
		},
	}
	cfg := config.DefaultConfig()

	q := NewQueue(player, sEng, func() *config.Config { return cfg })
	defer q.Close()

	done := make(chan struct{})
	q.SetOnItemFinished(func(item *Item) {
		close(done)
	})

	_ = q.Enqueue(&Item{
		ID:       "stream-1",
		Text:     "Clause one, clause two, clause three.",
		Priority: 1,
	})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for streaming item")
	}

	player.mu.Lock()
	lastSamples := player.samples
	player.mu.Unlock()
	if len(lastSamples) != 6 || lastSamples[0] != 0.1 || lastSamples[5] != 0.6 {
		t.Errorf("expected pre-buffered streamed clauses [0.1..0.6] (len 6), got %v", lastSamples)
	}
}

func TestQueueFlushPendingForActivity(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	q.Pause()
	_ = q.Enqueue(&Item{ID: "1", Text: "first", Priority: 1})
	_ = q.Enqueue(&Item{ID: "2", Text: "second", Priority: 1})

	flushed := q.FlushPendingForActivity()
	if flushed != 2 {
		t.Fatalf("expected 2 flushed items, got %d", flushed)
	}
	if q.Depth() != 0 {
		t.Fatalf("expected depth 0 after flush, got %d", q.Depth())
	}
	if player.stopCount.Load() != 0 {
		t.Fatalf("expected player.Stop() NOT to be called during FlushPendingForActivity, got %d", player.stopCount.Load())
	}
}

func TestQueueMicGateHoldsDispatchWhileSpeaking(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	var gated atomic.Bool
	gated.Store(true)
	q.SetMicGateFunc(gated.Load)

	started := make(chan string, 1)
	q.SetOnItemStarted(func(item *Item) {
		started <- item.ID
	})

	_ = q.Enqueue(&Item{ID: "gated-msg-1", Text: "hold until streamer finishes talking", Priority: 1})

	// While gated is true, item must not start
	select {
	case id := <-started:
		t.Fatalf("expected item to be held while mic gate is active, but %q started", id)
	case <-time.After(60 * time.Millisecond):
	}

	// Release mic gate -> item starts immediately
	gated.Store(false)
	q.NotifyMicGateChanged()

	select {
	case id := <-started:
		if id != "gated-msg-1" {
			t.Fatalf("expected gated-msg-1, got %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for item to start after mic gate released")
	}
}

type blockingStreamEngine struct {
	mockEngine
	chunk1Done chan struct{}
	allowChunk2 chan struct{}
}

func (e *blockingStreamEngine) SynthesizeStream(text string, voiceID string, speed float32, onChunk tts.StreamCallback) error {
	c1 := make([]float32, 24000)
	for i := range c1 {
		c1[i] = 0.1
	}
	onChunk(c1, 24000)
	close(e.chunk1Done)
	<-e.allowChunk2
	c2 := make([]float32, 2400)
	for i := range c2 {
		c2[i] = 0.2
	}
	onChunk(c2, 24000)
	return nil
}

func TestQueueMicGatePausesMidSpeechAndResumesSentence(t *testing.T) {
	player := &mockPlayer{}
	player.playing.Store(true)

	eng := &blockingStreamEngine{
		chunk1Done:  make(chan struct{}),
		allowChunk2: make(chan struct{}),
	}
	cfg := config.DefaultConfig()

	q := NewQueue(player, eng, func() *config.Config { return cfg })
	defer q.Close()

	var gated atomic.Bool
	q.SetMicGateFunc(gated.Load)

	finished := make(chan struct{})
	q.SetOnItemFinished(func(_ *Item) {
		close(finished)
	})

	_ = q.Enqueue(&Item{ID: "mid-1", Text: "Sentence one. Sentence two.", Priority: 1})

	select {
	case <-eng.chunk1Done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chunk 1")
	}

	// Activate mic gate mid-speech: player must pause immediately while chunk 2 still buffers
	gated.Store(true)
	q.NotifyMicGateChanged()

	if !player.IsPaused() {
		t.Fatal("expected player to be paused immediately when mic gate activated")
	}
	if !q.IsMicPaused() {
		t.Fatal("expected Queue.IsMicPaused() to be true")
	}

	// Unblock chunk 2 while still mic-gated -> must buffer without blocking
	close(eng.allowChunk2)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if player.boundaryCount.Load() >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if player.boundaryCount.Load() < 2 {
		t.Fatalf("expected second clause to buffer while paused, got boundaryCount=%d", player.boundaryCount.Load())
	}

	// Release mic gate -> player must resume from sentence start immediately
	gated.Store(false)
	q.NotifyMicGateChanged()

	if player.IsPaused() {
		t.Fatal("expected player unpaused after mic gate released")
	}
	if player.resumeSentenceCount.Load() != 1 {
		t.Fatalf("expected ResumeFromSentenceStart called once, got %d", player.resumeSentenceCount.Load())
	}

	player.playing.Store(false)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for item to finish")
	}
}

func TestQueuePopNextMicGateNoLostWakeupDeterministic(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	var gated atomic.Bool
	var armed atomic.Bool
	enteredFn := make(chan struct{})
	releaseFn := make(chan struct{})

	q.SetMicGateFunc(func() bool {
		if armed.CompareAndSwap(true, false) {
			close(enteredFn)
			<-releaseFn
			// Return stale true even though NotifyMicGateChanged already cleared mic gate.
			return true
		}
		return gated.Load()
	})

	finished := make(chan string, 1)
	q.SetOnItemFinished(func(it *Item) {
		finished <- it.ID
	})

	armed.Store(true)
	if err := q.Enqueue(&Item{ID: "no-lost-wakeup", Priority: 1, Text: "hello"}); err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}

	select {
	case <-enteredFn:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for popNext to enter micGateFn")
	}

	// Simulate mic transitioning inactive -> Broadcast() while popNext is unlocked inside micGateFn().
	gated.Store(false)
	q.NotifyMicGateChanged()
	close(releaseFn)

	select {
	case got := <-finished:
		if got != "no-lost-wakeup" {
			t.Fatalf("expected item no-lost-wakeup, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("lost wakeup: dispatcher wedged in micPaused after concurrent NotifyMicGateChanged")
	}

	if q.IsMicPaused() {
		t.Fatal("expected IsMicPaused()=false after gate cleared")
	}
}

func TestQueueMicGateConcurrentStress(t *testing.T) {
	player := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()

	q := NewQueue(player, engine, func() *config.Config { return cfg })
	defer q.Close()

	var gated atomic.Bool
	q.SetMicGateFunc(gated.Load)

	const totalItems = 40
	finished := make(chan string, totalItems)
	q.SetOnItemFinished(func(it *Item) {
		finished <- it.ID
	})

	var wg sync.WaitGroup
	for g := range 3 {
		workerID := g
		wg.Go(func() {
			for step := range 60 {
				gated.Store((workerID+step)%2 == 0)
				q.NotifyMicGateChanged()
			}
		})
	}
	wg.Go(func() {
		for i := range totalItems {
			if err := q.Enqueue(&Item{ID: "stress-" + strconv.Itoa(i), Priority: 1, Text: "hi"}); err != nil {
				t.Errorf("Enqueue failed: %v", err)
			}
		}
	})
	wg.Wait()

	gated.Store(false)
	q.NotifyMicGateChanged()

	for i := range totalItems {
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for stress item %d/%d (micPaused=%v, depth=%d)", i, totalItems, q.IsMicPaused(), q.Depth())
		}
	}
	if q.IsMicPaused() {
		t.Fatal("expected IsMicPaused()=false after final clear")
	}
}

func TestQueueOutputRoutingFailClosedAndPanic(t *testing.T) {
	primary := &mockPlayer{}
	headphones := &mockPlayer{}
	engine := &mockEngine{}
	cfg := config.DefaultConfig()

	q := NewQueue(primary, engine, func() *config.Config { return cfg })
	defer q.Close()

	q.SetPlayerResolver(func(outputID string) (audio.Player, error) {
		switch outputID {
		case "hp":
			return headphones, nil
		default:
			return nil, errors.New("device disconnected")
		}
	})

	type outcome struct {
		id     string
		spoken bool
		code   string
	}
	outcomes := make(chan outcome, 8)
	q.SetOnItemOutcome(func(it *Item, spoken bool, code string, _ string) {
		outcomes <- outcome{id: it.ID, spoken: spoken, code: code}
	})

	if err := q.Enqueue(&Item{ID: "i1", Priority: 0, Text: "public stream"}); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(&Item{ID: "i2", Priority: 0, Text: "private mic reminder", OutputID: "hp"}); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(&Item{ID: "i3", Priority: 0, Text: "should fail closed", OutputID: "missing"}); err != nil {
		t.Fatal(err)
	}

	got := make([]outcome, 0, 3)
	for range 3 {
		select {
		case oc := <-outcomes:
			got = append(got, oc)
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for item outcomes (%d/3)", len(got))
		}
	}
	if got[0].id != "i1" || !got[0].spoken || got[1].id != "i2" || !got[1].spoken {
		t.Fatalf("unexpected outcomes for routed items: %+v", got)
	}
	if got[2].id != "i3" || got[2].spoken || got[2].code != "error_tts" {
		t.Fatalf("expected i3 to fail closed with error_tts, got %+v", got[2])
	}

	primary.mu.Lock()
	primarySamples := len(primary.samples)
	primary.mu.Unlock()
	headphones.mu.Lock()
	hpSamples := len(headphones.samples)
	headphones.mu.Unlock()
	if primarySamples != 3 {
		t.Fatalf("expected only i1 samples on primary player (3), got %d", primarySamples)
	}
	if hpSamples != 3 {
		t.Fatalf("expected only i2 samples on headphones player (3), got %d", hpSamples)
	}

	// Verify Panic stops an active secondary output player as well as primary.
	headphones.playing.Store(true)
	startedHP := make(chan struct{}, 1)
	q.SetOnItemStarted(func(it *Item) {
		if it.ID == "i4" {
			startedHP <- struct{}{}
		}
	})
	if err := q.Enqueue(&Item{ID: "i4", Priority: 0, Text: "interrupt me", OutputID: "hp"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-startedHP:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for i4 start")
	}
	deadline := time.Now().Add(2 * time.Second)
	for headphones.playing.Load() {
		q.mu.Lock()
		ap := q.activePlayer
		q.mu.Unlock()
		if ap == headphones {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for activePlayer == headphones")
		}
		time.Sleep(5 * time.Millisecond)
	}

	prevStop := headphones.stopCount.Load()
	q.Panic()
	select {
	case oc := <-outcomes:
		if oc.id != "i4" || oc.spoken || oc.code != "dropped_panic" {
			t.Fatalf("expected dropped_panic outcome for i4, got %+v", oc)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for panicked i4 outcome")
	}
	if headphones.stopCount.Load() <= prevStop {
		t.Fatalf("expected Panic() to stop active secondary player")
	}
}

type mockSpatialStereoPlayer struct {
	mockPlayer
	playOptsCalls   []audio.PlayOptions
	playStereoCalls [][]float32
}

func (m *mockSpatialStereoPlayer) PlayWithOptions(samples []float32, sampleRate int, opts audio.PlayOptions) error {
	m.mu.Lock()
	m.playOptsCalls = append(m.playOptsCalls, opts)
	m.samples = append(m.samples, samples...)
	m.mu.Unlock()
	return nil
}

func (m *mockSpatialStereoPlayer) PlayStereo(interleavedStereo []float32, sampleRate int) error {
	m.mu.Lock()
	cp := append([]float32(nil), interleavedStereo...)
	m.playStereoCalls = append(m.playStereoCalls, cp)
	m.mu.Unlock()
	return nil
}

type mockTwoChunkStreamEngine struct{}

func (m *mockTwoChunkStreamEngine) Synthesize(string, string, float32) ([]float32, int, error) {
	return []float32{0.1, 0.2, 0.3}, 24000, nil
}
func (m *mockTwoChunkStreamEngine) SynthesizeStream(_ string, _ string, _ float32, cb tts.StreamCallback) error {
	chunk := make([]float32, 12000)
	for i := range chunk {
		chunk[i] = 0.25
	}
	if !cb(chunk, 24000) {
		return nil
	}
	cb(chunk, 24000)
	return nil
}
func (m *mockTwoChunkStreamEngine) Voices() []string { return []string{"af_bella"} }
func (m *mockTwoChunkStreamEngine) NumSpeakers() int { return 1 }
func (m *mockTwoChunkStreamEngine) Close() error     { return nil }

func TestQueueSpatialAudioStreamingAndNonStreaming(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Audio.SpatialAudio.Enabled = true
	cfg.Audio.SpatialAudio.RoomAmbience = 0.35

	// 1. Streaming path uses StereoPlayer.PlayStereo + tail Flush.
	streamPlayer := &mockSpatialStereoPlayer{}
	qStream := NewQueue(streamPlayer, &mockTwoChunkStreamEngine{}, func() *config.Config { return cfg })
	defer qStream.Close()

	done := make(chan bool, 2)
	qStream.SetOnItemOutcome(func(_ *Item, spoken bool, _ string, _ string) {
		done <- spoken
	})

	if err := qStream.Enqueue(&Item{
		ID:       "s1",
		Priority: 1,
		Text:     "hello spatial world",
		Spatial:  &audio.SpatialPosition{AzimuthDeg: -45, ElevationDeg: 0, DistanceM: 1.4},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("expected streaming spatial item to succeed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for streaming spatial item")
	}

	streamPlayer.mu.Lock()
	stereoCalls := len(streamPlayer.playStereoCalls)
	streamPlayer.mu.Unlock()
	// 2 audio chunks + 1 tail flush = 3 PlayStereo calls
	if stereoCalls != 3 {
		t.Fatalf("expected 3 PlayStereo calls (2 chunks + 1 tail flush), got %d", stereoCalls)
	}

	// 2. Non-streaming path passes SpatialOptions to PlayWithOptions; disabled bypasses Spatial.
	nonStreamPlayer := &mockSpatialStereoPlayer{}
	qSync := NewQueue(nonStreamPlayer, &mockEngine{}, func() *config.Config { return cfg })
	defer qSync.Close()
	qSync.SetOnItemOutcome(func(_ *Item, spoken bool, _ string, _ string) {
		done <- spoken
	})

	if err := qSync.Enqueue(&Item{
		ID:       "n1",
		Priority: 1,
		Text:     "non streaming spatial",
		Spatial:  &audio.SpatialPosition{AzimuthDeg: 50, ElevationDeg: 5, DistanceM: 1.75},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("expected non-streaming spatial item to succeed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for non-streaming spatial item")
	}

	nonStreamPlayer.mu.Lock()
	optsLen := len(nonStreamPlayer.playOptsCalls)
	var firstOpts audio.PlayOptions
	if optsLen > 0 {
		firstOpts = nonStreamPlayer.playOptsCalls[0]
	}
	nonStreamPlayer.mu.Unlock()
	if optsLen != 1 || firstOpts.Spatial == nil || firstOpts.Spatial.Position.AzimuthDeg != 50 {
		t.Fatalf("expected PlayWithOptions with Spatial AzimuthDeg=50, got len=%d opts=%+v", optsLen, firstOpts)
	}

	// Disabled SpatialAudio bypasses SpatialOptions.
	cfg.Audio.SpatialAudio.Enabled = false
	if err := qSync.Enqueue(&Item{
		ID:       "n2",
		Priority: 1,
		Text:     "spatial disabled",
		Spatial:  &audio.SpatialPosition{AzimuthDeg: 50, ElevationDeg: 5, DistanceM: 1.75},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("expected non-spatial item to succeed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for non-spatial item")
	}
	nonStreamPlayer.mu.Lock()
	optsLenAfterDisabled := len(nonStreamPlayer.playOptsCalls)
	totalSamples := len(nonStreamPlayer.samples)
	nonStreamPlayer.mu.Unlock()
	if optsLenAfterDisabled != 1 {
		t.Fatalf("expected Play() rather than PlayWithOptions(Spatial) when SpatialAudio.Enabled=false, got playOptsCalls=%d", optsLenAfterDisabled)
	}
	if totalSamples != 6 {
		t.Fatalf("expected 6 total samples across both non-streaming items, got %d", totalSamples)
	}
}



type mockPanicDuringStreamEngine struct {
	mockEngine
	chunk   []float32
	onChunk func()
}

func (m *mockPanicDuringStreamEngine) SynthesizeStream(_ string, _ string, _ float32, cb tts.StreamCallback) error {
	if !cb(m.chunk, 24000) {
		return nil
	}
	if m.onChunk != nil {
		m.onChunk()
	}
	return nil
}

func TestQueueSpatialAudioPanicPreventsTailPlayback(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Audio.SpatialAudio.Enabled = true
	cfg.Audio.SpatialAudio.RoomAmbience = 0.25

	// Case 1: Short pre-buffer (<0.9s) aborted via Panic before SynthesizeStream returns
	// must NOT play the buffered chunk or emit error_tts.
	playerShort := &mockSpatialStereoPlayer{}
	engShort := &mockPanicDuringStreamEngine{
		chunk: make([]float32, 1200),
	}
	qShort := NewQueue(playerShort, engShort, func() *config.Config { return cfg })
	defer qShort.Close()
	engShort.onChunk = func() {
		qShort.Panic()
	}
	type itemResult struct {
		spoken  bool
		outcome string
	}
	doneShort := make(chan itemResult, 1)
	qShort.SetOnItemOutcome(func(_ *Item, spoken bool, outcome string, _ string) {
		doneShort <- itemResult{spoken: spoken, outcome: outcome}
	})

	if err := qShort.Enqueue(&Item{
		ID:      "panic-short",
		Text:    "Short spatial utterance",
		VoiceID: "af_bella",
		Speed:   1.0,
		Spatial: &audio.SpatialPosition{AzimuthDeg: -20, DistanceM: 2.5},
	}); err != nil {
		t.Fatalf("Enqueue short: %v", err)
	}
	resShort := <-doneShort
	if resShort.spoken {
		t.Fatalf("expected spoken=false when panicked")
	}
	if resShort.outcome != "dropped_panic" {
		t.Fatalf("expected outcome dropped_panic, got %q", resShort.outcome)
	}
	playerShort.mu.Lock()
	shortCalls := len(playerShort.playStereoCalls)
	playerShort.mu.Unlock()
	if shortCalls != 0 {
		t.Fatalf("expected 0 PlayStereo calls on short pre-buffer panic, got %d", shortCalls)
	}

	// Case 2: Long chunk (>=0.9s) starts playback via PlayStereo, then Panic fires before Flush();
	// tail must NOT be flushed onto the stereo player.
	playerLong := &mockSpatialStereoPlayer{}
	chunkLong := make([]float32, 24000)
	for i := range chunkLong {
		chunkLong[i] = 0.1
	}
	engLong := &mockPanicDuringStreamEngine{
		chunk: chunkLong,
	}
	qLong := NewQueue(playerLong, engLong, func() *config.Config { return cfg })
	defer qLong.Close()
	engLong.onChunk = func() {
		qLong.Panic()
	}
	doneLong := make(chan itemResult, 1)
	qLong.SetOnItemOutcome(func(_ *Item, spoken bool, outcome string, _ string) {
		doneLong <- itemResult{spoken: spoken, outcome: outcome}
	})

	if err := qLong.Enqueue(&Item{
		ID:      "panic-tail",
		Text:    "Longer spatial utterance with tail",
		VoiceID: "af_bella",
		Speed:   1.0,
		Spatial: &audio.SpatialPosition{AzimuthDeg: 25, DistanceM: 3.0},
	}); err != nil {
		t.Fatalf("Enqueue long: %v", err)
	}
	resLong := <-doneLong
	if resLong.spoken {
		t.Fatalf("expected spoken=false when panicked before Flush")
	}
	if resLong.outcome != "dropped_panic" {
		t.Fatalf("expected outcome dropped_panic, got %q", resLong.outcome)
	}
	playerLong.mu.Lock()
	longCalls := len(playerLong.playStereoCalls)
	playerLong.mu.Unlock()
	if longCalls != 1 {
		t.Fatalf("expected 1 PlayStereo call (no tail flush after Panic), got %d", longCalls)
	}
}

type slowPlayPlayer struct {
	mockPlayer
	inPlay  chan struct{}
	release chan struct{}
}

func (s *slowPlayPlayer) PlayWithOptions(samples []float32, _ int, _ audio.PlayOptions) error {
	close(s.inPlay)
	<-s.release
	s.mu.Lock()
	s.samples = append(s.samples, samples...)
	s.mu.Unlock()
	return nil
}

func (s *slowPlayPlayer) Play(samples []float32, sampleRate int) error {
	return s.PlayWithOptions(samples, sampleRate, audio.PlayOptions{Gain: 1.0})
}

func TestQueuePanicDoesNotBlockOnSlowPlayer(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	player := &slowPlayPlayer{
		inPlay:  make(chan struct{}),
		release: make(chan struct{}),
	}
	q := NewQueue(player, &mockEngine{}, func() *config.Config { return cfg })
	defer q.Close()

	done := make(chan string, 1)
	q.SetOnItemOutcome(func(_ *Item, _ bool, outcome string, _ string) {
		done <- outcome
	})

	if err := q.Enqueue(&Item{ID: "slow-1", Text: "Hello", VoiceID: "af_bella", Speed: 1.0}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	<-player.inPlay

	start := time.Now()
	q.Panic()
	elapsed := time.Since(start)
	close(player.release)

	if elapsed >= 50*time.Millisecond {
		t.Fatalf("q.Panic() blocked for %v while player was preparing audio, want <50ms", elapsed)
	}
	outcome := <-done
	if outcome != "dropped_panic" {
		t.Fatalf("expected dropped_panic outcome, got %q", outcome)
	}
	if got := player.stopCount.Load(); got < 1 {
		t.Fatalf("expected player Stop/PanicStop to be called, got %d", got)
	}
}

type mixedRateStereoChunk struct {
	samples []float32
	rate    int
}

type mixedRateStreamEngine struct {
	mockEngine
	chunks []mixedRateStereoChunk
}

func (m *mixedRateStreamEngine) SynthesizeStream(_ string, _ string, _ float32, cb tts.StreamCallback) error {
	for _, c := range m.chunks {
		if !cb(c.samples, c.rate) {
			return nil
		}
	}
	return nil
}

type trackingStereoPlayer struct {
	mockSpatialStereoPlayer
	stereoRates []int
}

func (p *trackingStereoPlayer) PlayStereo(interleavedStereo []float32, sampleRate int) error {
	p.mu.Lock()
	p.stereoRates = append(p.stereoRates, sampleRate)
	p.mu.Unlock()
	return p.mockSpatialStereoPlayer.PlayStereo(interleavedStereo, sampleRate)
}

func TestQueueSpatialStreamingRateChangeFlushesAndDownsamples(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Audio.SpatialAudio.Enabled = true
	cfg.Audio.SpatialAudio.RoomAmbience = 0.25

	// Chunk 1: 48 kHz >= 0.9s (starts playing + initializes 48k processor)
	chunk48 := make([]float32, 48000)
	for i := range chunk48 {
		chunk48[i] = 0.1
	}
	// Chunk 2: 192 kHz (should downsample to 24 kHz, flushing the 48 kHz tail first)
	chunk192 := make([]float32, 48000)
	for i := range chunk192 {
		chunk192[i] = 0.1
	}

	eng := &mixedRateStreamEngine{
		chunks: []mixedRateStereoChunk{
			{samples: chunk48, rate: 48000},
			{samples: chunk192, rate: 192000},
		},
	}
	player := &trackingStereoPlayer{}
	q := NewQueue(player, eng, func() *config.Config { return cfg })
	defer q.Close()

	done := make(chan bool, 1)
	q.SetOnItemOutcome(func(_ *Item, spoken bool, _ string, _ string) {
		done <- spoken
	})

	if err := q.Enqueue(&Item{
		ID:      "rate-switch",
		Text:    "Rate transition test",
		VoiceID: "af_bella",
		Speed:   1.0,
		Spatial: &audio.SpatialPosition{AzimuthDeg: -30, DistanceM: 2.5},
	}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if !<-done {
		t.Fatal("expected item to finish spoken=true")
	}

	player.mu.Lock()
	rates := append([]int(nil), player.stereoRates...)
	calls := len(player.playStereoCalls)
	player.mu.Unlock()

	// Expect: 48kHz chunk1, 48kHz flushed tail, 24kHz downsampled chunk2, 24kHz final tail.
	if calls < 3 {
		t.Fatalf("expected flushed tail on rate switch, got %d PlayStereo calls (%v)", calls, rates)
	}
	if rates[0] != 48000 || rates[1] != 48000 || rates[2] != 24000 {
		t.Fatalf("expected PlayStereo rate sequence [48000, 48000(tail), 24000, ...], got %v", rates)
	}
}

func TestQueueResumeInvokesOnPanicCleared(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	q := NewQueue(&mockPlayer{}, &mockEngine{}, func() *config.Config { return cfg })
	defer q.Close()

	var panicked atomic.Int32
	var cleared atomic.Int32
	q.SetOnPanic(func() {
		panicked.Add(1)
	})
	q.SetOnPanicCleared(func() {
		cleared.Add(1)
	})

	// Ordinary Pause -> Resume must not fire onPanic or onPanicCleared.
	q.Pause()
	q.Resume()
	if got := panicked.Load(); got != 0 {
		t.Fatalf("expected onPanic count 0 on non-panic Pause/Resume, got %d", got)
	}
	if got := cleared.Load(); got != 0 {
		t.Fatalf("expected onPanicCleared count 0 on non-panic Resume, got %d", got)
	}

	// Panic -> Resume must fire both onPanic and onPanicCleared.
	q.Panic()
	q.Resume()
	if got := panicked.Load(); got != 1 {
		t.Fatalf("expected onPanic count 1 after Panic, got %d", got)
	}
	if got := cleared.Load(); got != 1 {
		t.Fatalf("expected onPanicCleared count 1 after Resume from Panic, got %d", got)
	}

	// Panic -> ResumeExact must also fire both onPanic and onPanicCleared.
	q.Panic()
	q.ResumeExact()
	if got := panicked.Load(); got != 2 {
		t.Fatalf("expected onPanic count 2 after second Panic, got %d", got)
	}
	if got := cleared.Load(); got != 2 {
		t.Fatalf("expected onPanicCleared count 2 after ResumeExact from Panic, got %d", got)
	}
}

func TestQueueSyncPreviewPlayerPauseAndResume(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	primary := &mockPlayer{}
	preview := &mockPlayer{}
	var gated atomic.Bool
	q := NewQueue(primary, &mockEngine{}, func() *config.Config { return cfg })
	q.SetMicGateFunc(gated.Load)
	defer q.Close()

	// 1. When queue is running, SyncPreviewPlayerPause does not pause preview.
	q.SyncPreviewPlayerPause(preview)
	if preview.IsPaused() {
		t.Fatal("expected preview not paused when queue is running")
	}

	// 2. When queue is manually paused, SyncPreviewPlayerPause pauses preview and Resume resumes at sentence start.
	q.Pause()
	q.SyncPreviewPlayerPause(preview)
	if !preview.IsPaused() {
		t.Fatal("expected preview paused when queue is paused")
	}
	q.Resume()
	if preview.IsPaused() {
		t.Fatal("expected preview resumed after Queue.Resume")
	}
	if got := preview.resumeSentenceCount.Load(); got != 1 {
		t.Fatalf("expected preview ResumeFromSentenceStart called once, got %d", got)
	}

	// 3. ResumeExact resumes preview without incrementing ResumeFromSentenceStart.
	q.Pause()
	q.SyncPreviewPlayerPause(preview)
	q.ResumeExact()
	if preview.IsPaused() {
		t.Fatal("expected preview resumed after Queue.ResumeExact")
	}
	if got := preview.resumeSentenceCount.Load(); got != 1 {
		t.Fatalf("expected preview ResumeFromSentenceStart still 1 after ResumeExact, got %d", got)
	}

	// 4. Mic gate pause/release also tracks and resumes preview.
	gated.Store(true)
	q.NotifyMicGateChanged()
	q.SyncPreviewPlayerPause(preview)
	if !preview.IsPaused() {
		t.Fatal("expected preview paused during mic gate")
	}
	gated.Store(false)
	q.NotifyMicGateChanged()
	if preview.IsPaused() {
		t.Fatal("expected preview resumed after mic gate released")
	}
	if got := preview.resumeSentenceCount.Load(); got != 2 {
		t.Fatalf("expected preview ResumeFromSentenceStart called twice, got %d", got)
	}

	// 5. UntrackPreviewPlayer prevents Resume from touching a closed/removed preview player.
	q.Pause()
	q.SyncPreviewPlayerPause(preview)
	q.UntrackPreviewPlayer(preview)
	q.Resume()
	if !preview.IsPaused() {
		t.Fatal("expected untracked preview player not to be resumed")
	}

	// 6. Named preview player equal to activePlayer is still tracked if activePlayer clears before Resume.
	q.Pause()
	q.mu.Lock()
	q.activePlayer = preview
	q.mu.Unlock()
	q.SyncPreviewPlayerPause(preview)
	q.mu.Lock()
	q.activePlayer = nil
	q.mu.Unlock()
	q.Resume()
	if preview.IsPaused() {
		t.Fatal("expected preview player to be resumed even if activePlayer cleared before Resume")
	}
}

type blockingDevicePlayer struct {
	*audio.DevicePlayer
	inPlayOnce   sync.Once
	inPlay       chan struct{}
	release      chan struct{}
	callCount    atomic.Int32
	secondQueued atomic.Bool
}

func (p *blockingDevicePlayer) PlayWithOptions(samples []float32, sampleRate int, opts audio.PlayOptions) error {
	call := p.callCount.Add(1)
	p.inPlayOnce.Do(func() { close(p.inPlay) })
	<-p.release
	if err := p.DevicePlayer.PlayWithOptions(samples, sampleRate, opts); err != nil {
		return err
	}
	if call == 2 && p.IsPlaying() {
		p.secondQueued.Store(true)
		p.Stop()
	}
	return nil
}

func (p *blockingDevicePlayer) Play(samples []float32, sampleRate int) error {
	return p.PlayWithOptions(samples, sampleRate, audio.PlayOptions{Gain: 1.0})
}

func TestQueueSubmitPlaybackCleanupCannotRelatchAfterResume(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	p := &blockingDevicePlayer{
		DevicePlayer: &audio.DevicePlayer{},
		inPlay:       make(chan struct{}),
		release:      make(chan struct{}),
	}
	q := NewQueue(p, &mockEngine{}, func() *config.Config { return cfg })
	defer q.Close()

	done := make(chan bool, 2)
	q.SetOnItemOutcome(func(_ *Item, spoken bool, _ string, _ string) {
		done <- spoken
	})

	if err := q.Enqueue(&Item{ID: "relatch-1", Text: "First", VoiceID: "af_bella", Speed: 1.0}); err != nil {
		t.Fatalf("Enqueue 1: %v", err)
	}
	<-p.inPlay

	// Panic and immediately Resume BEFORE the blocked PlayWithOptions returns.
	q.Panic()
	q.Resume()
	close(p.release)

	if spoken := <-done; spoken {
		t.Fatal("expected aborted item 1 not to report spoken=true")
	}

	// Stale submitPlayback cleanup must call Stop() (not PanicStop()), so DevicePlayer stays unlatched
	// and actually buffers samples when the subsequent item runs.
	if err := q.Enqueue(&Item{ID: "relatch-2", Text: "Second", VoiceID: "af_bella", Speed: 1.0}); err != nil {
		t.Fatalf("Enqueue 2: %v", err)
	}
	if spoken := <-done; !spoken {
		t.Fatal("expected subsequent item after Resume to speak without re-latched panic")
	}
	if !p.secondQueued.Load() {
		t.Fatal("expected second item to enqueue samples into DevicePlayer (IsPlaying() == true before Stop)")
	}
}

func TestQueueDepthCallbacksAreStrictlyOrdered(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	q := NewQueue(&mockPlayer{}, &mockEngine{}, func() *config.Config { return cfg })
	defer q.Close()
	q.Pause()

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	var mu sync.Mutex
	var got []int
	done := make(chan struct{})
	var doneOnce sync.Once

	q.SetOnQueueDepthChanged(func(depth int) {
		if depth == 1 {
			firstOnce.Do(func() { close(firstEntered) })
			<-releaseFirst
		}
		mu.Lock()
		got = append(got, depth)
		n := len(got)
		mu.Unlock()
		if n == 2 {
			doneOnce.Do(func() { close(done) })
		}
	})

	if err := q.Enqueue(&Item{ID: "fifo-1", Text: "Hello", VoiceID: "af_bella", Speed: 1.0}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		close(releaseFirst)
		t.Fatal("timed out waiting for depth=1 callback")
	}

	q.Clear()
	// Yield so an unordered depth=0 goroutine overtakes depth=1.
	time.Sleep(25 * time.Millisecond)
	close(releaseFirst)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for both depth callbacks")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != 1 || got[1] != 0 {
		t.Fatalf("depth callback order = %v, want [1 0]", got)
	}
}
