package folders

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrBusy is every slot held: earlier reads have not returned yet.
	ErrBusy = errors.New("folders: too many folder reads running")
	// ErrSlow is a read that did not return by the deadline, or a done context.
	ErrSlow = errors.New("folders: folder read too slow")
)

// Gate bounds the disk reads of the browse routes: at most slots run at once and a caller
// waits at most timeout. A read cannot be cancelled, so a hung one keeps its slot until the OS
// returns: a hung drive pins at most slots goroutines, and every later Run fails fast with
// ErrBusy instead of piling up.
type Gate struct {
	slots   chan struct{}
	timeout time.Duration
}

// NewGate returns a Gate of slots concurrent reads and a per-call deadline.
func NewGate(slots int, timeout time.Duration) *Gate {
	return &Gate{slots: make(chan struct{}, slots), timeout: timeout}
}

// Run runs fn in its own goroutine holding one slot and waits for it. After ErrBusy fn did not
// run; after ErrSlow it may still be running, so the caller must not read what fn writes.
func (g *Gate) Run(ctx context.Context, fn func()) error {
	if ctx.Err() != nil {
		return ErrSlow
	}
	select {
	case g.slots <- struct{}{}:
	default:
		return ErrBusy
	}
	done := make(chan struct{})
	go func() {
		defer func() { <-g.slots }()
		defer close(done)
		fn()
	}()
	t := time.NewTimer(g.timeout)
	defer t.Stop()
	select {
	case <-done:
		return nil
	case <-t.C:
	case <-ctx.Done():
	}
	return ErrSlow
}
