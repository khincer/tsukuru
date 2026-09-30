// Package fake is a deterministic in-memory Provider: no timers, no wall clock.
package fake

import (
	"context"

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
	ch      chan provider.Event
}

func New() *Fake {
	f := &Fake{ch: make(chan provider.Event, 64)}
	f.OnReply = func(c Call) ([]provider.Event, error) {
		st := func(t string) provider.Event {
			return provider.Event{Type: provider.SessionStatus, SessionID: c.SessionID, Raw: []byte(`{"status":{"type":"` + t + `"}}`)}
		}
		return []provider.Event{
			{Type: provider.PermissionReplied, SessionID: c.SessionID, PermissionID: c.PermissionID},
			st("busy"), st("idle"),
		}, nil
	}
	return f
}

// Emit queues an event; it panics if the buffer is full.
func (f *Fake) Emit(ev provider.Event) {
	select {
	case f.ch <- ev:
	default:
		panic("fake: event buffer full")
	}
}

func (f *Fake) Connect(context.Context) (<-chan provider.Event, error) { return f.ch, nil }

func (f *Fake) ReplyPermission(_ context.Context, sid, pid string, r provider.Reply) error {
	c := Call{Method: "ReplyPermission", SessionID: sid, PermissionID: pid, Reply: r}
	f.Calls = append(f.Calls, c)
	evs, err := f.OnReply(c)
	if err != nil {
		return err
	}
	for _, ev := range evs {
		f.Emit(ev)
	}
	return nil
}

func (f *Fake) SendPrompt(_ context.Context, sid, text string) error {
	f.Calls = append(f.Calls, Call{Method: "SendPrompt", SessionID: sid, Text: text})
	return nil
}

func (f *Fake) Abort(_ context.Context, sid string) error {
	f.Calls = append(f.Calls, Call{Method: "Abort", SessionID: sid})
	return nil
}

var _ provider.Provider = (*Fake)(nil)
