package commands

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

var ctx = context.Background()

func newService(t *testing.T, p provider.Provider) (*Service, *events.Store) {
	t.Helper()
	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, p, func() time.Time { return time.Unix(0, 0) }), st
}

func types(t *testing.T, st *events.Store) (out []string) {
	t.Helper()
	evs, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

// probe is a Provider whose ReplyPermission runs a hook.
type probe struct {
	*fake.Fake
	onReply func()
}

func (p probe) ReplyPermission(c context.Context, sid, pid string, r provider.Reply) error {
	p.onReply()
	return p.Fake.ReplyPermission(c, sid, pid, r)
}

func TestApproveHoldsLock(t *testing.T) {
	var svc *Service
	var lockedDuring []bool
	p := probe{Fake: fake.New(), onReply: func() {
		got := svc.mu.TryLock()
		if got {
			svc.mu.Unlock()
		}
		lockedDuring = append(lockedDuring, !got)
	}}
	svc, _ = newService(t, p)
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if len(lockedDuring) != 1 || !lockedDuring[0] {
		t.Fatalf("mu free during ReplyPermission: %v", lockedDuring)
	}
	if !svc.mu.TryLock() { // released once Approve returned
		t.Fatal("mu still held after Approve")
	}
	svc.mu.Unlock()
}

// Events that reach Ingest while a command is DISPATCHED must wait for Approve
// and then advance the ACKNOWLEDGED command, not be dropped on the DISPATCHED one.
func TestEventsDuringDispatchedAdvanceCommand(t *testing.T) {
	var svc *Service
	finished := make(chan struct{})
	ingestDuringReply := func() {
		go func() {
			defer close(finished)
			svc.Ingest(ctx, provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p1"})
			svc.Ingest(ctx, provider.Event{Type: provider.SessionStatus, SessionID: "s1", Raw: []byte(`{"status":{"type":"idle"}}`)})
		}()
		select { // with the lock held they cannot finish; without it they do, during DISPATCHED
		case <-finished:
			t.Error("Ingest ran to completion while Approve held the command DISPATCHED")
		case <-time.After(100 * time.Millisecond):
		}
	}
	var st *events.Store
	svc, st = newService(t, probe{Fake: fake.New(), onReply: ingestDuringReply})
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("queued Ingest never ran after Approve returned")
	}
	want := []string{"provider.permission.asked",
		"command.transitioned", "command.transitioned", "command.transitioned", "command.transitioned", // REQUESTED..ACKNOWLEDGED
		"provider.permission.replied", "command.transitioned", // EXECUTING
		"provider.session.status", "command.transitioned", // SUCCEEDED
	}
	if got := types(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	evs, _ := st.Read(ctx, 0)
	var last payload
	if err := json.Unmarshal(evs[len(evs)-1].Payload, &last); err != nil || last.State != Succeeded {
		t.Fatalf("final state %q (err %v), want SUCCEEDED", last.State, err)
	}
}

// step refuses an illegal transition: no event is appended, an error comes
// back and the command keeps its state.
func TestStepRefusesIllegalTransition(t *testing.T) {
	svc, st := newService(t, fake.New())
	for _, tc := range []struct {
		name     string
		from, to State
	}{
		{"illegal jump", Requested, Succeeded},
		{"terminal is final: SUCCEEDED", Succeeded, Executing},
		{"terminal is final: REJECTED", Rejected, Accepted},
		{"terminal is final: FAILED", Failed, Acknowledged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &cmd{payload: payload{CommandID: "c1", State: tc.from}, session: "s1"}
			before := len(types(t, st))
			if err := svc.step(ctx, nil, c, tc.to, nil); err == nil {
				t.Fatalf("%s -> %s: no error", tc.from, tc.to)
			}
			if got := len(types(t, st)); got != before {
				t.Fatalf("%d events appended on a refused transition", got-before)
			}
			if c.State != tc.from {
				t.Fatalf("state %s, want unchanged %s", c.State, tc.from)
			}
		})
	}
	c := &cmd{payload: payload{CommandID: "c1", State: Requested}, session: "s1"} // a legal edge still writes
	if err := svc.step(ctx, nil, c, Accepted, nil); err != nil || c.State != Accepted || len(types(t, st)) != 1 {
		t.Fatalf("legal step: err=%v state=%s events=%v", err, c.State, types(t, st))
	}
}

func TestRunIngestsInOrder(t *testing.T) {
	svc, st := newService(t, fake.New())
	ch := make(chan provider.Event, 3)
	ch <- provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}
	ch <- provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p1"}
	ch <- provider.Event{Type: provider.SessionStatus, SessionID: "s1", Raw: []byte(`{"status":{"type":"idle"}}`)}
	close(ch)
	if err := svc.Run(ctx, ch); err != nil {
		t.Fatalf("Run = %v, want nil on close", err)
	}
	want := []string{"provider.permission.asked", "provider.permission.replied", "provider.session.status"}
	got := types(t, st)
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestRunCtxDone(t *testing.T) {
	svc, _ := newService(t, fake.New())
	c, cancel := context.WithCancel(ctx)
	cancel()
	if err := svc.Run(c, make(chan provider.Event)); err != context.Canceled {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
}

func TestRunStopsOnIngestError(t *testing.T) {
	svc, st := newService(t, fake.New())
	st.Close() // every append now fails
	ch := make(chan provider.Event, 1)
	ch <- provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}
	if err := svc.Run(ctx, ch); err == nil {
		t.Fatal("Run = nil, want the Ingest error")
	}
}
