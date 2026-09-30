package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

var ctx = context.Background()

type rig struct {
	t   *testing.T
	st  *events.Store
	fk  *fake.Fake
	svc *commands.Service
	ch  <-chan provider.Event
}

func newRig(t *testing.T) *rig {
	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	fk := fake.New()
	ch, _ := fk.Connect(ctx)
	clock := func() time.Time { return time.Unix(0, 0) }
	return &rig{t, st, fk, commands.New(st, fk, clock), ch}
}

// drain ingests every queued provider event synchronously (no timers).
func (r *rig) drain() {
	for {
		select {
		case ev := <-r.ch:
			if err := r.svc.Ingest(ctx, ev); err != nil {
				r.t.Fatal(err)
			}
		default:
			return
		}
	}
}

func (r *rig) ask() {
	r.fk.Emit(provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"})
	r.drain()
}

func (r *rig) approve() string {
	id, err := r.svc.Approve(ctx, "p1", provider.Once)
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

type payload struct{ State, Reason, ErrorCode, ErrorMessage string }

func (r *rig) all() []events.Event {
	evs, err := r.st.Read(ctx, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

// trail lists "type" or "type:STATE" for every event, in order.
func (r *rig) trail() []string {
	var out []string
	for _, e := range r.all() {
		s := e.Type
		if e.Type == "command.transitioned" {
			s += ":" + r.payload(e).State
		}
		out = append(out, s)
	}
	return out
}

func (r *rig) payload(e events.Event) (p payload) {
	var raw struct {
		State        string `json:"state"`
		Reason       string `json:"reason"`
		ErrorCode    string `json:"error_code"`
		ErrorMessage string `json:"error_message"`
	}
	if err := json.Unmarshal(e.Payload, &raw); err != nil {
		r.t.Fatal(err)
	}
	return payload{raw.State, raw.Reason, raw.ErrorCode, raw.ErrorMessage}
}

func (r *rig) last() payload {
	evs := r.all()
	return r.payload(evs[len(evs)-1])
}

func (r *rig) replies() (n int) {
	for _, c := range r.fk.Calls {
		if c.Method == "ReplyPermission" {
			n++
		}
	}
	return
}

func run(t *testing.T) []string {
	r := newRig(t)
	r.ask()
	r.approve()
	r.drain()
	return r.trail()
}

func TestApproveLoopHappyPath(t *testing.T) {
	want := []string{
		"provider.permission.asked",
		"command.transitioned:REQUESTED", "command.transitioned:ACCEPTED",
		"command.transitioned:DISPATCHED", "command.transitioned:ACKNOWLEDGED",
		"provider.permission.replied",
		"provider.session.status", "command.transitioned:EXECUTING",
		"provider.session.status", "command.transitioned:SUCCEEDED",
	}
	if got := run(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func TestRepeatableRun(t *testing.T) {
	if a, b := run(t), run(t); !reflect.DeepEqual(a, b) {
		t.Fatalf("runs differ:\n%v\n%v", a, b)
	}
}

func TestBlockedUntilReply(t *testing.T) {
	r := newRig(t)
	r.ask()
	r.drain()
	if n := len(r.all()); n != 1 || len(r.fk.Calls) != 0 {
		t.Fatalf("events=%d calls=%d, want 1/0", n, len(r.fk.Calls))
	}
}

func TestDuplicateApproveAfterLoop(t *testing.T) {
	r := newRig(t)
	r.ask()
	r.approve()
	r.drain()
	r.approve()
	if p := r.last(); p.State != "REJECTED" || p.Reason != "already_resolved" || r.replies() != 1 {
		t.Fatalf("last=%+v replies=%d", p, r.replies())
	}
}

func TestDuplicateApproveBeforeDrain(t *testing.T) { // hits the unique index
	r := newRig(t)
	r.ask()
	r.approve()
	r.approve()
	if p := r.last(); p.State != "REJECTED" || p.Reason != "already_resolved" || r.replies() != 1 {
		t.Fatalf("last=%+v replies=%d", p, r.replies())
	}
}

func TestTUIResolvedRejects(t *testing.T) {
	r := newRig(t)
	r.ask()
	r.fk.Emit(provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p1"})
	r.drain()
	r.approve()
	if p := r.last(); p.State != "REJECTED" || p.Reason != "already_resolved" || len(r.fk.Calls) != 0 {
		t.Fatalf("last=%+v calls=%d", p, len(r.fk.Calls))
	}
}

func TestProviderErrorFromDispatched(t *testing.T) {
	r := newRig(t)
	r.fk.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
	r.ask()
	r.approve()
	if p := r.last(); p.State != "FAILED" || p.ErrorCode == "" || p.ErrorMessage != "boom" {
		t.Fatalf("last=%+v", p)
	}
}

func TestProviderErrorFromExecuting(t *testing.T) {
	r := newRig(t)
	r.fk.OnReply = func(c fake.Call) ([]provider.Event, error) {
		return []provider.Event{{Type: provider.SessionStatus, SessionID: c.SessionID, Raw: []byte(`{"status":{"type":"busy"}}`)}}, nil
	}
	r.ask()
	r.approve()
	r.drain()
	if p := r.last(); p.State != "EXECUTING" {
		t.Fatalf("want EXECUTING, got %+v", p)
	}
	r.fk.Emit(provider.Event{Type: provider.SessionError, SessionID: "s1",
		Raw: []byte(`{"error":{"name":"APIError","data":{"message":"402"}}}`)})
	r.drain()
	if p := r.last(); p.State != "FAILED" || p.ErrorCode != "provider_error" || p.ErrorMessage != "402" {
		t.Fatalf("last=%+v", p)
	}
}
