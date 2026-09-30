// Package fake is a deterministic in-memory Provider: no timers, no wall clock.
// Its event order mirrors real OpenCode: busy, asked, (TUI|reply) replied, idle.
package fake

import (
	"context"
	"sync"

	"tsukuru/node/internal/provider"
)

type Call struct {
	Method, SessionID, PermissionID, Text string
	Reply                                 provider.Reply
}

type Fake struct {
	Calls []Call
	// OnReply scripts what a reply releases; an error forces the reply to fail.
	OnReply func(Call) ([]provider.Event, error)

	mu      sync.Mutex // guards Calls, pending, replied, closed and ch
	ch      chan provider.Event
	pending map[string]string // permission id -> session id
	replied map[string]bool
	closed  bool
}

func New() *Fake {
	f := &Fake{ch: make(chan provider.Event, 64), pending: map[string]string{}, replied: map[string]bool{}}
	f.OnReply = func(c Call) ([]provider.Event, error) {
		return []provider.Event{
			{Type: provider.PermissionReplied, SessionID: c.SessionID, PermissionID: c.PermissionID},
			status(c.SessionID, "idle"),
		}, nil
	}
	return f
}

func status(sid, t string) provider.Event {
	return provider.Event{Type: provider.SessionStatus, SessionID: sid, Raw: []byte(`{"status":{"type":"` + t + `"}}`)}
}

// emit queues an event (mu held). It panics if the buffer is full and drops events after close.
func (f *Fake) emit(ev provider.Event) {
	if f.closed {
		return
	}
	select {
	case f.ch <- ev:
	default:
		panic("fake: event buffer full")
	}
}

// Emit queues an event; it panics if the buffer is full.
func (f *Fake) Emit(ev provider.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emit(ev)
}

// Ask simulates the agent asking for a permission: session busy, then permission.asked.
func (f *Fake) Ask(sid, pid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending[pid] = sid
	f.emit(status(sid, "busy"))
	f.emit(provider.Event{Type: provider.PermissionAsked, SessionID: sid, PermissionID: pid})
}

// ResolveExternally simulates the TUI answering pid: only permission.replied is emitted.
func (f *Fake) ResolveExternally(pid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replied[pid] = true
	f.emit(provider.Event{Type: provider.PermissionReplied, SessionID: f.pending[pid], PermissionID: pid})
}

// Connect returns the event channel, closed when ctx is done.
func (f *Fake) Connect(ctx context.Context) (<-chan provider.Event, error) {
	context.AfterFunc(ctx, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.closed {
			f.closed = true
			close(f.ch)
		}
	})
	return f.ch, nil
}

// ReplyPermission answers pid once; a permission that is already resolved
// returns provider.ErrAlreadyResolved and records no Call.
func (f *Fake) ReplyPermission(_ context.Context, sid, pid string, r provider.Reply) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.replied[pid] {
		return provider.ErrAlreadyResolved
	}
	c := Call{Method: "ReplyPermission", SessionID: sid, PermissionID: pid, Reply: r}
	f.Calls = append(f.Calls, c)
	evs, err := f.OnReply(c)
	if err != nil {
		return err
	}
	f.replied[pid] = true
	for _, ev := range evs {
		f.emit(ev)
	}
	return nil
}

func (f *Fake) SendPrompt(_ context.Context, sid, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, Call{Method: "SendPrompt", SessionID: sid, Text: text})
	return nil
}

func (f *Fake) Abort(_ context.Context, sid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, Call{Method: "Abort", SessionID: sid})
	return nil
}

var _ provider.Provider = (*Fake)(nil)
