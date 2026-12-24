package ui

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testDiscreteEvent struct {
	Seq int
}

func (testDiscreteEvent) uiEvent() {}

type testCoalescedEvent struct {
	Key string
	Val int
}

func (testCoalescedEvent) uiEvent()              {}
func (e testCoalescedEvent) CoalesceKey() string { return e.Key }

func TestUIBusCoalescingAndSyncFlush(t *testing.T) {
	bus := NewUIBus(WithSyncMode(true))
	defer bus.Close()

	var singles []testDiscreteEvent
	var batches [][]testDiscreteEvent
	var coalesced []testCoalescedEvent

	unsubSingle := Subscribe(bus, func(ev testDiscreteEvent) {
		singles = append(singles, ev)
	})
	defer unsubSingle()

	unsubBatch := SubscribeBatch(bus, func(evs []testDiscreteEvent) {
		batches = append(batches, slices.Clone(evs))
	})
	defer unsubBatch()

	unsubCoal := Subscribe(bus, func(ev testCoalescedEvent) {
		coalesced = append(coalesced, ev)
	})
	defer unsubCoal()

	for i := range 10 {
		bus.Emit(testDiscreteEvent{Seq: i})
	}
	for i := range 50 {
		bus.Emit(testCoalescedEvent{Key: "mic", Val: i})
		bus.Emit(testCoalescedEvent{Key: "queue", Val: i * 10})
	}

	// Nothing delivered until Flush in sync mode.
	if len(singles) != 0 || len(coalesced) != 0 {
		t.Fatalf("expected zero deliveries before Flush, got singles=%d coalesced=%d", len(singles), len(coalesced))
	}

	bus.Flush()

	if len(singles) != 10 {
		t.Fatalf("expected 10 discrete events, got %d", len(singles))
	}
	for i, ev := range singles {
		if ev.Seq != i {
			t.Fatalf("discrete event %d out of order: got %d", i, ev.Seq)
		}
	}
	if len(batches) != 1 || len(batches[0]) != 10 {
		t.Fatalf("expected 1 typed batch of 10 events, got %d batches", len(batches))
	}
	if len(coalesced) != 2 {
		t.Fatalf("expected 2 coalesced events (mic, queue), got %d: %+v", len(coalesced), coalesced)
	}
	if coalesced[0].Key != "mic" || coalesced[0].Val != 49 {
		t.Fatalf("unexpected first coalesced event: %+v", coalesced[0])
	}
	if coalesced[1].Key != "queue" || coalesced[1].Val != 490 {
		t.Fatalf("unexpected second coalesced event: %+v", coalesced[1])
	}

	stats := bus.Stats()
	if stats.Emitted != 110 || stats.Coalesced != 98 || stats.Batches != 1 || stats.Dispatched != 12 {
		t.Fatalf("unexpected bus stats: %+v", stats)
	}
}

func TestUIBusBoundedQueueDropsOldest(t *testing.T) {
	bus := NewUIBus(WithSyncMode(true), WithMaxPending(4))
	defer bus.Close()

	var got []int
	Subscribe(bus, func(ev testDiscreteEvent) {
		got = append(got, ev.Seq)
	})

	for i := range 7 {
		bus.Emit(testDiscreteEvent{Seq: i})
	}
	bus.Flush()

	want := []int{3, 4, 5, 6}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if stats := bus.Stats(); stats.Dropped != 3 {
		t.Fatalf("expected 3 dropped events, got %d", stats.Dropped)
	}
}

func TestUIBusReentrantEmitDoesNotDeadlock(t *testing.T) {
	bus := NewUIBus(WithFlushInterval(0))
	defer bus.Close()

	var log []int
	Subscribe(bus, func(ev testDiscreteEvent) {
		log = append(log, ev.Seq)
		if ev.Seq < 3 {
			bus.Emit(testDiscreteEvent{Seq: ev.Seq + 1})
		}
	})

	bus.Emit(testDiscreteEvent{Seq: 1})

	want := []int{1, 2, 3}
	if !slices.Equal(log, want) {
		t.Fatalf("got %v, want %v", log, want)
	}
}

func TestUIBusTimerCoalescingSingleBatch(t *testing.T) {
	var dispatchCalls atomic.Int32
	done := make(chan struct{}, 1)

	bus := NewUIBus(
		WithFlushInterval(15*time.Millisecond),
		WithDispatchFunc(func(fn func()) {
			dispatchCalls.Add(1)
			fn()
		}),
	)
	defer bus.Close()

	var gotVal atomic.Int32
	Subscribe(bus, func(ev testCoalescedEvent) {
		gotVal.Store(int32(ev.Val))
		if ev.Val == 99 {
			select {
			case done <- struct{}{}:
			default:
			}
		}
	})

	for i := range 100 {
		bus.Emit(testCoalescedEvent{Key: "vu", Val: i})
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coalesced timer flush")
	}

	if gotVal.Load() != 99 {
		t.Fatalf("expected final coalesced value 99, got %d", gotVal.Load())
	}
	if calls := dispatchCalls.Load(); calls > 2 {
		t.Fatalf("expected <=2 dispatch calls for 100 burst emits, got %d", calls)
	}
}

func TestUIBusConcurrentRace(t *testing.T) {
	bus := NewUIBus(WithFlushInterval(2 * time.Millisecond))
	defer bus.Close()

	var total atomic.Int64
	var lastMic atomic.Int64
	unsub1 := SubscribeBatch(bus, func(evs []testDiscreteEvent) {
		total.Add(int64(len(evs)))
	})
	defer unsub1()
	unsub2 := Subscribe(bus, func(ev testCoalescedEvent) {
		lastMic.Store(int64(ev.Val))
	})
	defer unsub2()

	var wg sync.WaitGroup
	for g := range 8 {
		worker := g
		wg.Go(func() {
			for i := range 100 {
				bus.Emit(testDiscreteEvent{Seq: worker*1000 + i})
				bus.Emit(testCoalescedEvent{Key: "mic", Val: i})
			}
		})
	}
	wg.Wait()
	bus.Flush()

	if got := total.Load(); got != 800 {
		t.Fatalf("expected 800 discrete events, got %d", got)
	}
	if lastMic.Load() < 0 {
		t.Fatalf("unexpected negative mic value")
	}
}

func TestTaskRunnerRunLatestAndDebounced(t *testing.T) {
	bus := NewUIBus(WithSyncMode(true))
	defer bus.Close()
	runner := NewTaskRunner(context.Background(), bus)
	defer runner.Close()

	var received []int
	Subscribe(bus, func(ev testDiscreteEvent) {
		received = append(received, ev.Seq)
	})

	firstStarted := make(chan struct{})
	firstCancelled := make(chan struct{})

	runner.RunLatest("query", func(ctx context.Context) UIEvent {
		close(firstStarted)
		<-ctx.Done()
		close(firstCancelled)
		return testDiscreteEvent{Seq: 1}
	})

	<-firstStarted
	runner.RunLatest("query", func(ctx context.Context) UIEvent {
		return testDiscreteEvent{Seq: 2}
	})

	select {
	case <-firstCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected first keyed task to be cancelled by newer RunLatest")
	}

	runner.Wait()
	bus.Flush()

	if !slices.Equal(received, []int{2}) {
		t.Fatalf("expected only latest event [2], got %v", received)
	}

	// Debounced tasks collapse rapid calls into only the final invocation.
	received = nil
	for i := 10; i <= 15; i++ {
		val := i
		runner.RunDebounced("search", 20*time.Millisecond, func(ctx context.Context) UIEvent {
			return testDiscreteEvent{Seq: val}
		})
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		bus.Flush()
		if len(received) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	runner.Wait()
	bus.Flush()

	if !slices.Equal(received, []int{15}) {
		t.Fatalf("expected debounced final event [15], got %v", received)
	}

	if !runner.CloseWithTimeout(time.Second) {
		t.Fatal("expected CloseWithTimeout to succeed cleanly")
	}
}

func TestUIBusUnsubscribeDuringDelivery(t *testing.T) {
	bus := NewUIBus(WithSyncMode(true))
	defer bus.Close()

	var removed, remaining []int
	var unsubscribe func()
	unsubscribe = Subscribe(bus, func(ev testDiscreteEvent) {
		removed = append(removed, ev.Seq)
		unsubscribe()
	})
	Subscribe(bus, func(ev testDiscreteEvent) {
		remaining = append(remaining, ev.Seq)
	})

	// Self-unsubscribing on the first event should suppress the second event
	// in the same batch as well as anything delivered in a later flush.
	bus.Emit(testDiscreteEvent{Seq: 1})
	bus.Emit(testDiscreteEvent{Seq: 2})
	bus.Flush()

	unsubscribe()
	bus.Emit(testDiscreteEvent{Seq: 3})
	bus.Flush()

	if want := []int{1}; !slices.Equal(removed, want) {
		t.Errorf("self-unsubscribed handler got %v, want %v", removed, want)
	}
	if want := []int{1, 2, 3}; !slices.Equal(remaining, want) {
		t.Errorf("remaining subscriber got %v, want %v", remaining, want)
	}
}
