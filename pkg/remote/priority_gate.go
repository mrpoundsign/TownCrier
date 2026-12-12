package remote

import (
	"context"
	"sync"
)

// priorityGate coordinates GPU/Ollama access between high-priority real-time requests
// (TTS, STT, live chat translation) and low-priority background LLM requests (summarization).
//
// High-priority callers never wait on the gate. Low-priority callers wait until zero
// high-priority requests are active and run strictly one-at-a-time.
type priorityGate struct {
	mu         sync.Mutex
	highActive int
	lowActive  bool
	notify     chan struct{}
}

func newPriorityGate() *priorityGate {
	return &priorityGate{
		notify: make(chan struct{}),
	}
}

func (g *priorityGate) broadcastLocked() {
	close(g.notify)
	g.notify = make(chan struct{})
}

// AcquireHigh registers an active high-priority request immediately without blocking.
// The returned release function is idempotent.
func (g *priorityGate) AcquireHigh() func() {
	g.mu.Lock()
	g.highActive++
	g.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			if g.highActive > 0 {
				g.highActive--
			}
			if g.highActive == 0 {
				g.broadcastLocked()
			}
			g.mu.Unlock()
		})
	}
}

// AcquireLow waits until no high-priority or other low-priority request is running,
// or until ctx is canceled. The returned release function is idempotent.
func (g *priorityGate) AcquireLow(ctx context.Context) (func(), error) {
	for {
		g.mu.Lock()
		if err := ctx.Err(); err != nil {
			g.mu.Unlock()
			return nil, err
		}
		if g.highActive == 0 && !g.lowActive {
			g.lowActive = true
			g.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					g.mu.Lock()
					g.lowActive = false
					g.broadcastLocked()
					g.mu.Unlock()
				})
			}, nil
		}
		ch := g.notify
		g.mu.Unlock()

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ch:
		}
	}
}
