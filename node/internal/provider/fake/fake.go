// Package fake is a deterministic in-memory Provider: no timers, no wall clock.
// Its event order mirrors real OpenCode: busy, asked, (TUI|reply) replied, idle.
package fake

import (
	"context"
	"slices"
	"strconv"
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
	// OnPrompt scripts what a prompt triggers; an error forces SendPrompt to fail.
	// Like OnReply it runs with the fake's lock held, so it must not call the fake.
	OnPrompt func(Call) ([]provider.Event, error)
	// SessionsErr, when set, makes Sessions fail.
	SessionsErr error

	mu       sync.Mutex // guards Calls, pending, replied, closed, ch, sessions and prompts
	ch       chan provider.Event
	pending  map[string]string // permission id -> session id
	replied  map[string]bool
	closed   bool
	sessions []provider.Session // seeded first, then sessions first seen through Ask
	prompts  int
}

func New() *Fake {
	f := &Fake{ch: make(chan provider.Event, 64), pending: map[string]string{}, replied: map[string]bool{}}
	f.OnReply = func(c Call) ([]provider.Event, error) {
		return []provider.Event{
			{Type: provider.PermissionReplied, SessionID: c.SessionID, PermissionID: c.PermissionID},
			status(c.SessionID, "idle"),
		}, nil
	}
	f.OnPrompt = func(c Call) ([]provider.Event, error) { // a prompt starts a run that asks for a permission
		return []provider.Event{
			status(c.SessionID, "busy"),
			{Type: provider.PermissionAsked, SessionID: c.SessionID, PermissionID: "p-" + strconv.Itoa(f.prompts)},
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
	f.see(sid)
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

// SendPrompt records the call and emits what OnPrompt scripts; a permission it
// asks for becomes pending.
func (f *Fake) SendPrompt(_ context.Context, sid, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := Call{Method: "SendPrompt", SessionID: sid, Text: text}
	f.Calls = append(f.Calls, c)
	f.prompts++
	evs, err := f.OnPrompt(c)
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if ev.Type == provider.PermissionAsked {
			f.pending[ev.PermissionID] = ev.SessionID
		}
		f.emit(ev)
	}
	return nil
}

// Abort mirrors the stub and the adapter: session.error (MessageAbortedError), idle,
// then replied for every permission of sid still pending (2+N events).
func (f *Fake) Abort(_ context.Context, sid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, Call{Method: "Abort", SessionID: sid})
	f.emit(provider.Event{Type: provider.SessionError, SessionID: sid,
		Raw: []byte(`{"error":{"name":"MessageAbortedError","data":{"message":"Aborted"}}}`)})
	f.emit(status(sid, "idle"))
	var pids []string
	for pid, owner := range f.pending {
		if owner == sid && !f.replied[pid] {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	for _, pid := range pids {
		f.replied[pid] = true
		f.emit(provider.Event{Type: provider.PermissionReplied, SessionID: sid, PermissionID: pid})
	}
	return nil
}

// see lists sid as a session unless it already is (mu held).
func (f *Fake) see(sid string) {
	if !slices.ContainsFunc(f.sessions, func(s provider.Session) bool { return s.ID == sid }) {
		f.sessions = append(f.sessions, provider.Session{ID: sid, ProjectID: "fake"})
	}
}

// AddSession seeds a listed session.
func (f *Fake) AddSession(s provider.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = append(f.sessions, s)
}

// Sessions lists the seeded sessions, then those first seen through Ask; SessionsErr fails it.
func (f *Fake) Sessions(context.Context) ([]provider.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SessionsErr != nil {
		return nil, f.SessionsErr
	}
	return slices.Clone(f.sessions), nil
}

var _ provider.Provider = (*Fake)(nil)
