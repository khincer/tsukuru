package claude

import (
	"context"
	"sync"

	"tsukuru/node/internal/provider"
)

// pump delivers events in the order they were emitted. The consumer (the
// Service) holds its own lock across provider calls and needs it to drain the
// channel, so no provider call or reader may send on the channel: they only emit,
// which appends to an unbounded queue and wakes the one sender without waiting
// (O(1), legal under any other lock). run is the only sender and holds no lock
// while it sends.
type pump struct {
	mu   sync.Mutex
	q    []provider.Event
	wake chan struct{} // capacity 1: a pending wake is never lost, never blocks
}

// maxQueuedEvents is the soft cap of one adapter's queue: a child whose event
// finds the queue this full is retired (the consumer is stalled and it floods).
const maxQueuedEvents = 4096

func newPump() *pump { return &pump{wake: make(chan struct{}, 1)} }

// size is the number of events waiting for the sender.
func (p *pump) size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.q)
}

// emit queues ev behind everything emitted before it.
func (p *pump) emit(ev provider.Event) {
	p.mu.Lock()
	p.q = append(p.q, ev)
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *pump) pop() (provider.Event, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.q) == 0 {
		return provider.Event{}, false
	}
	ev := p.q[0]
	p.q[0] = provider.Event{} // let the Raw be collected
	p.q = p.q[1:]
	return ev, true
}

// run sends the queue on out until ctx is done, then returns and drops whatever
// is left (the next start's recovery and reconcile cover it). The caller closes
// out, after the children are gone.
func (p *pump) run(ctx context.Context, out chan<- provider.Event) {
	for {
		ev, ok := p.pop()
		if !ok {
			select {
			case <-p.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		select {
		case out <- ev:
		case <-ctx.Done():
			return
		}
	}
}
