package syncx

import (
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestFIFOZeroValueWait(t *testing.T) {
	t.Parallel()
	var f FIFO
	f.Wait()
	f.Enqueue(nil)
	f.Wait()
}

func TestFIFOStrictOrderAndBlockingHead(t *testing.T) {
	t.Parallel()
	var f FIFO
	firstEntered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var got []int

	f.Enqueue(func() {
		close(firstEntered)
		<-release
		mu.Lock()
		got = append(got, 1)
		mu.Unlock()
	})
	f.Enqueue(func() {
		mu.Lock()
		got = append(got, 2)
		mu.Unlock()
	})
	f.Enqueue(func() {
		mu.Lock()
		got = append(got, 3)
		mu.Unlock()
	})

	<-firstEntered
	time.Sleep(15 * time.Millisecond)
	close(release)
	f.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("got order %v, want [1 2 3]", got)
	}
}

func TestFIFOReentrantEnqueue(t *testing.T) {
	t.Parallel()
	var f FIFO
	var got []int
	f.Enqueue(func() {
		got = append(got, 1)
		f.Enqueue(func() {
			got = append(got, 3)
		})
	})
	f.Enqueue(func() {
		got = append(got, 2)
	})
	f.Wait()

	if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("re-entrant order = %v, want [1 2 3]", got)
	}
}

func TestFIFOCompactionLargeBatch(t *testing.T) {
	t.Parallel()
	const n = 500
	var f FIFO
	got := make([]int, 0, n)
	for i := range n {
		f.Enqueue(func() {
			got = append(got, i)
		})
	}
	f.Wait()
	if len(got) != n {
		t.Fatalf("len(got) = %d, want %d", len(got), n)
	}
	for i := range n {
		if got[i] != i {
			t.Fatalf("got[%d] = %d, want %d", i, got[i], i)
		}
	}
}

func TestFIFOConcurrentEnqueueAndWait(t *testing.T) {
	t.Parallel()
	var f FIFO
	var mu sync.Mutex
	var count int
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				f.Enqueue(func() {
					mu.Lock()
					count++
					mu.Unlock()
				})
			}
		})
	}
	for range 4 {
		wg.Go(func() {
			for range 20 {
				f.Wait()
			}
		})
	}
	wg.Wait()
	f.Wait()

	mu.Lock()
	defer mu.Unlock()
	if count != 400 {
		t.Fatalf("count = %d, want 400", count)
	}
}

func TestFIFOGoexitDoesNotDeadlockWait(t *testing.T) {
	t.Parallel()
	var f FIFO
	after := make(chan struct{})
	f.Enqueue(func() {
		runtime.Goexit()
	})
	f.Enqueue(func() {
		close(after)
	})
	f.Wait()

	select {
	case <-after:
	default:
		t.Fatal("expected subsequent task to run after runtime.Goexit in earlier task")
	}
}
