// Package syncx provides small stdlib-only synchronization primitives shared across TownCrier packages.
package syncx

import "sync"

// FIFO is a zero-value-ready, on-demand serialized asynchronous dispatcher.
//
// Tasks submitted via Enqueue execute strictly in FIFO order on a single
// background goroutine that exits automatically when the queue drains, so
// idle dispatchers consume zero goroutines and never leak.
type FIFO struct {
	mu      sync.Mutex
	queue   []func()
	head    int
	running bool
	done    chan struct{}
}

// Enqueue schedules fn to run after all previously enqueued functions complete.
// Nil functions are ignored. Enqueue is safe to call concurrently and re-entrantly
// from inside an executing task.
func (f *FIFO) Enqueue(fn func()) {
	if fn == nil {
		return
	}
	f.mu.Lock()
	f.queue = append(f.queue, fn)
	if !f.running {
		f.startLocked()
	}
	f.mu.Unlock()
}

// Wait blocks until all currently queued and running tasks have completed.
// It is safe to call Wait concurrently with Enqueue and on a zero-value FIFO.
func (f *FIFO) Wait() {
	for {
		f.mu.Lock()
		done := f.done
		f.mu.Unlock()
		if done == nil {
			return
		}
		<-done
	}
}

func (f *FIFO) startLocked() {
	done := make(chan struct{})
	f.running = true
	f.done = done
	go f.drain(done)
}

func (f *FIFO) drain(done chan struct{}) {
	defer func() {
		f.mu.Lock()
		if f.done == done {
			close(done)
			f.done = nil
			f.running = false
			if f.head < len(f.queue) {
				// Handles abnormal exit (e.g. runtime.Goexit) so queued tasks and Wait never hang.
				f.startLocked()
			} else {
				f.queue = nil
				f.head = 0
			}
		}
		f.mu.Unlock()
	}()

	for {
		f.mu.Lock()
		if f.head >= len(f.queue) {
			f.queue = nil
			f.head = 0
			f.running = false
			f.done = nil
			close(done)
			f.mu.Unlock()
			return
		}
		fn := f.queue[f.head]
		f.queue[f.head] = nil
		f.head++
		if f.head >= 64 && f.head*2 >= len(f.queue) {
			remaining := copy(f.queue, f.queue[f.head:])
			clear(f.queue[remaining:])
			f.queue = f.queue[:remaining]
			f.head = 0
		}
		f.mu.Unlock()

		fn()
	}
}
