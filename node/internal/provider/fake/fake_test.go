package fake

import (
	"context"
	"errors"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
)

// next reads n queued events; the 5s guard only bounds a hang, nothing waits on it.
func next(t *testing.T, ch <-chan provider.Event, n int) []provider.Event {
	t.Helper()
	var out []provider.Event
	for range n {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("channel closed after %d of %d events", len(out), n)
			}
			out = append(out, ev)
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out after %d of %d events", len(out), n)
		}
	}
	return out
}

func connect(t *testing.T) (*Fake, <-chan provider.Event) {
	t.Helper()
	f := New()
	ch, err := f.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return f, ch
}

// shape renders an event as "type[:busy|idle]:permission_id" for order assertions.
func shape(ev provider.Event) string {
	s := ev.Type
	switch string(ev.Raw) {
	case `{"status":{"type":"busy"}}`:
		s += ":busy"
	case `{"status":{"type":"idle"}}`:
		s += ":idle"
	}
	return s + ":" + ev.PermissionID
}

func TestDefaultScriptRealOrder(t *testing.T) {
	f, ch := connect(t)
	f.Ask("s1", "p1")
	if err := f.ReplyPermission(context.Background(), "s1", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	want := []string{"session.status:busy:", "permission.asked:p1", "permission.replied:p1", "session.status:idle:"}
	got := next(t, ch, 4)
	for i, ev := range got {
		if shape(ev) != want[i] || ev.SessionID != "s1" {
			t.Fatalf("event %d = %s (session %q), want %s", i, shape(ev), ev.SessionID, want[i])
		}
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected extra event %s", shape(ev)) // no further busy after the reply
	default:
	}
}

func TestSecondReplyAlreadyResolved(t *testing.T) {
	ctx := context.Background()
	f, _ := connect(t)
	f.Ask("s1", "p1")
	if err := f.ReplyPermission(ctx, "s1", "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if err := f.ReplyPermission(ctx, "s1", "p1", provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("second reply = %v, want ErrAlreadyResolved", err)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("calls = %d, want 1 (the failed reply records none)", len(f.Calls))
	}

	// resolved elsewhere (TUI): the first reply here already loses
	f.Ask("s1", "p2")
	f.ResolveExternally("p2")
	if err := f.ReplyPermission(ctx, "s1", "p2", provider.Once); !errors.Is(err, provider.ErrAlreadyResolved) {
		t.Fatalf("reply after external resolve = %v, want ErrAlreadyResolved", err)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("calls = %d, want still 1", len(f.Calls))
	}
}

func TestResolveExternallyEmitsRepliedOnly(t *testing.T) {
	f, ch := connect(t)
	f.Ask("s1", "p1")
	next(t, ch, 2)
	f.ResolveExternally("p1")
	got := next(t, ch, 1)
	if shape(got[0]) != "permission.replied:p1" || got[0].SessionID != "s1" {
		t.Fatalf("got %s (session %q)", shape(got[0]), got[0].SessionID)
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected extra event %s", shape(ev))
	default:
	}
}

func TestFailedReplyIsRetryable(t *testing.T) {
	f, _ := connect(t)
	boom := errors.New("boom")
	f.OnReply = func(Call) ([]provider.Event, error) { return nil, boom }
	f.Ask("s1", "p1")
	if err := f.ReplyPermission(context.Background(), "s1", "p1", provider.Once); !errors.Is(err, boom) {
		t.Fatalf("got %v, want boom", err)
	}
	f.OnReply = func(Call) ([]provider.Event, error) { return nil, nil }
	if err := f.ReplyPermission(context.Background(), "s1", "p1", provider.Once); err != nil {
		t.Fatalf("retry after a failed reply = %v, want nil", err)
	}
}

func TestConnectClosesOnCtxDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := New()
	ch, err := f.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("got an event, want a closed channel")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("channel not closed after ctx done")
	}
	f.Emit(provider.Event{Type: provider.SessionStatus}) // dropped, must not panic
	f.Ask("s1", "p1")                                    // same for the scripted emitters
	f.ResolveExternally("p1")
	if _, ok := <-ch; ok {
		t.Fatal("event delivered after close")
	}
}
