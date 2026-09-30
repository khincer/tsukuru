package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/provider/opencode"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

var ctx = context.Background()

// backend is what the shared scenarios need from an agent backend. Ask yields
// 2 provider events and ResolveExternally 1, on every backend.
type backend interface {
	Provider() provider.Provider
	Ask(sid, pid string)
	ResolveExternally(pid string) // the TUI answers: replied only
	FailReplies(status int)       // every later reply fails with this status
	Replies() int                 // replies that reached the backend
	Prompts() int                 // prompts that reached the backend
	Seed(sid string)              // a session that Provider.Sessions lists
}

type fakeBackend struct{ *fake.Fake }

func (b fakeBackend) Provider() provider.Provider { return b.Fake }
func (b fakeBackend) FailReplies(status int) {
	b.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, fmt.Errorf("fake: status %d", status) }
}
func (b fakeBackend) calls(method string) (n int) {
	for _, c := range b.Calls {
		if c.Method == method {
			n++
		}
	}
	return
}
func (b fakeBackend) Replies() int { return b.calls("ReplyPermission") }
func (b fakeBackend) Prompts() int { return b.calls("SendPrompt") }
func (b fakeBackend) Seed(sid string) {
	b.AddSession(provider.Session{ID: sid, ProjectID: "prj_fake", Directory: "/work", Title: "Session " + sid, Updated: 7})
}

// stubBackend is the real OpenCode adapter talking to the in-process ocstub.
type stubBackend struct {
	stub *ocstub.Stub
	a    *opencode.Adapter
}

func (b stubBackend) Provider() provider.Provider  { return b.a }
func (b stubBackend) Ask(sid, pid string)          { b.stub.Ask(sid, pid) }
func (b stubBackend) ResolveExternally(pid string) { b.stub.ResolveExternally(pid) }
func (b stubBackend) FailReplies(status int)       { b.stub.FailReplies(status) }
func (b stubBackend) Replies() int                 { return b.stub.Replies() }
func (b stubBackend) Prompts() int                 { return b.stub.Prompts() }
func (b stubBackend) Seed(sid string)              { b.stub.AddSession(sid) }

func newStubBackend(t *testing.T) backend { return newStubBackendWith(t, func(*opencode.Config) {}) }

// newStubBackendWith lets a test tune the adapter Config, e.g. a fast reconnect backoff.
func newStubBackendWith(t *testing.T, tune func(*opencode.Config)) stubBackend {
	const pw = "s3cret"
	stub := ocstub.New(pw)
	t.Cleanup(stub.Close)
	cfg := opencode.NewConfig(stub.URL(), pw)
	tune(&cfg)
	a, err := opencode.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return stubBackend{stub, a}
}

// backends lists every backend the shared scenarios run against.
var backends = []struct {
	name string
	make func(t *testing.T) backend
}{
	{"fake", func(*testing.T) backend { return fakeBackend{fake.New()} }},
	{"stub", newStubBackend},
}

// each runs fn once per backend, each on a fresh rig.
func each(t *testing.T, fn func(t *testing.T, r *rig)) {
	for _, bk := range backends {
		t.Run(bk.name, func(t *testing.T) { fn(t, newRigWith(t, bk.make(t))) })
	}
}

type rig struct {
	t   *testing.T
	st  *events.Store
	b   backend
	fk  *fake.Fake // set by newRig only, for fake-specific scripting
	svc *commands.Service
	ch  <-chan provider.Event
}

// newRig is the fake-backed rig.
func newRig(t *testing.T) *rig {
	fk := fake.New()
	r := newRigWith(t, fakeBackend{fk})
	r.fk = fk
	return r
}

func newRigWith(t *testing.T, b backend) *rig {
	st, err := events.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ch, err := b.Provider().Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return time.Unix(0, 0) }
	return &rig{t: t, st: st, b: b, svc: commands.New(st, b.Provider(), clock), ch: ch}
}

// drain ingests exactly n provider events; the 5s guard only bounds a hang.
func (r *rig) drain(n int) {
	r.t.Helper()
	for i := 0; i < n; i++ {
		select {
		case ev := <-r.ch:
			if err := r.svc.Ingest(ctx, ev); err != nil {
				r.t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			r.t.Fatalf("timed out after %d of %d events", i, n)
		}
	}
}

func (r *rig) ask() {
	r.b.Ask("s1", "p1")
	r.drain(2)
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

func (r *rig) emit(ev provider.Event) { r.fk.Emit(ev) }

func status(typ string) provider.Event {
	return provider.Event{Type: provider.SessionStatus, SessionID: "s1", Raw: []byte(`{"status":{"type":"` + typ + `"}}`)}
}

func tail(s []string, n int) []string { return s[len(s)-n:] }

func run(r *rig) []string {
	r.ask()
	r.approve()
	r.drain(2)
	return r.trail()
}

var happyTrail = []string{
	"provider.session.status", "provider.permission.asked",
	"command.transitioned:REQUESTED", "command.transitioned:ACCEPTED",
	"command.transitioned:DISPATCHED", "command.transitioned:ACKNOWLEDGED",
	"provider.permission.replied", "command.transitioned:EXECUTING",
	"provider.session.status", "command.transitioned:SUCCEEDED",
}

func TestApproveLoopHappyPath(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		if got := run(r); !reflect.DeepEqual(got, happyTrail) {
			t.Fatalf("got  %v\nwant %v", got, happyTrail)
		}
	})
}

func TestRepeatableRun(t *testing.T) {
	for _, bk := range backends {
		t.Run(bk.name, func(t *testing.T) {
			a, b := run(newRigWith(t, bk.make(t))), run(newRigWith(t, bk.make(t)))
			if !reflect.DeepEqual(a, b) {
				t.Fatalf("runs differ:\n%v\n%v", a, b)
			}
		})
	}
}

// Nothing advances until the reply: no command event, no reply call and no
// further provider event, however long we wait; then the reply releases the trail.
func TestBlockedUntilReply(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		r.ask()
		select {
		case ev := <-r.ch:
			t.Fatalf("unexpected provider event before any reply: %s", ev.Type)
		case <-time.After(100 * time.Millisecond):
		}
		if got, want := r.trail(), happyTrail[:2]; !reflect.DeepEqual(got, want) || r.b.Replies() != 0 {
			t.Fatalf("before reply: trail %v replies %d, want %v / 0", got, r.b.Replies(), want)
		}
		r.approve()
		r.drain(2)
		if got := r.trail(); !reflect.DeepEqual(got, happyTrail) || r.b.Replies() != 1 {
			t.Fatalf("after reply: trail %v replies %d, want %v / 1", got, r.b.Replies(), happyTrail)
		}
	})
}

func TestDuplicateApproveAfterLoop(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		r.ask()
		r.approve()
		r.drain(2)
		r.approve()
		if p := r.last(); p.State != "REJECTED" || p.Reason != "already_resolved" || r.b.Replies() != 1 {
			t.Fatalf("last=%+v replies=%d", p, r.b.Replies())
		}
	})
}

func TestDuplicateApproveBeforeDrain(t *testing.T) { // hits the unique index
	each(t, func(t *testing.T, r *rig) {
		r.ask()
		r.approve()
		r.approve()
		if p := r.last(); p.State != "REJECTED" || p.Reason != "already_resolved" || r.b.Replies() != 1 {
			t.Fatalf("last=%+v replies=%d", p, r.b.Replies())
		}
	})
}

func TestTUIResolvedRejects(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		r.ask()
		r.b.ResolveExternally("p1")
		r.drain(1)
		r.approve()
		if p := r.last(); p.State != "REJECTED" || p.Reason != "already_resolved" || r.b.Replies() != 0 {
			t.Fatalf("last=%+v replies=%d", p, r.b.Replies())
		}
	})
}

// The reply loses the race: the log does not know yet, the provider does.
func TestProvider404Rejects(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		r.ask()
		r.b.ResolveExternally("p1") // not drained
		r.approve()
		want := []string{"command.transitioned:DISPATCHED", "command.transitioned:REJECTED"}
		if got := tail(r.trail(), 2); !reflect.DeepEqual(got, want) {
			t.Fatalf("tail %v, want %v", got, want)
		}
		if p := r.last(); p.Reason != "already_resolved" || r.b.Replies() != 0 {
			t.Fatalf("last=%+v replies=%d", p, r.b.Replies())
		}
	})
}

func TestProviderErrorFails(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		r.ask()
		r.b.FailReplies(500)
		r.approve()
		if p := r.last(); p.State != "FAILED" || p.ErrorCode != "provider_error" || p.ErrorMessage == "" {
			t.Fatalf("last=%+v", p)
		}
	})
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
	r.drain(1)
	if p := r.last(); p.State != "EXECUTING" {
		t.Fatalf("want EXECUTING, got %+v", p)
	}
	r.fk.Emit(provider.Event{Type: provider.SessionError, SessionID: "s1",
		Raw: []byte(`{"error":{"name":"APIError","data":{"message":"402"}}}`)})
	r.drain(1)
	if p := r.last(); p.State != "FAILED" || p.ErrorCode != "provider_error" || p.ErrorMessage != "402" {
		t.Fatalf("last=%+v", p)
	}
}

// ackRig leaves the command ACKNOWLEDGED: the reply releases no events.
func ackRig(t *testing.T) *rig {
	r := newRig(t)
	r.fk.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, nil }
	r.ask()
	r.approve()
	if p := r.last(); p.State != "ACKNOWLEDGED" {
		t.Fatalf("setup: want ACKNOWLEDGED, got %+v", p)
	}
	return r
}

func TestForeignRepliedNoop(t *testing.T) {
	r := ackRig(t)
	r.emit(provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p2"})
	r.drain(1)
	want := []string{"command.transitioned:ACKNOWLEDGED", "provider.permission.replied"}
	if got := tail(r.trail(), 2); !reflect.DeepEqual(got, want) {
		t.Fatalf("tail %v, want %v (foreign replied must not move the command)", got, want)
	}
	r.emit(provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p1"})
	r.drain(1)
	want = []string{"provider.permission.replied", "command.transitioned:EXECUTING"}
	if got := tail(r.trail(), 2); !reflect.DeepEqual(got, want) {
		t.Fatalf("tail %v, want %v (own replied must advance)", got, want)
	}
}

func TestIdleWithoutReplied(t *testing.T) {
	r := ackRig(t)
	r.emit(status("idle"))
	r.drain(1)
	want := []string{"provider.session.status", "command.transitioned:EXECUTING", "command.transitioned:SUCCEEDED"}
	if got := tail(r.trail(), 3); !reflect.DeepEqual(got, want) {
		t.Fatalf("tail %v, want %v", got, want)
	}
}

// The TUI answers and the run ends, with no command open: the log records both
// events, nothing executes, and a later approve is refused.
func TestStubTUIResolvedThenIdle(t *testing.T) {
	r := newRigWith(t, newStubBackend(t))
	r.ask()
	r.b.ResolveExternally("p1")
	r.b.(stubBackend).stub.Idle("s1")
	r.drain(2)
	r.approve()
	want := []string{"provider.session.status", "provider.permission.asked", "provider.permission.replied",
		"provider.session.status", "command.transitioned:REQUESTED", "command.transitioned:REJECTED"}
	if got := r.trail(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
	if p := r.last(); p.Reason != "already_resolved" || r.b.Replies() != 0 {
		t.Fatalf("last=%+v replies=%d", p, r.b.Replies())
	}
}

// until polls cond; the 5s guard only bounds a hang.
func (r *rig) until(what string, cond func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// count is how many trail entries equal s.
func (r *rig) count(s string) (n int) {
	for _, e := range r.trail() {
		if e == s {
			n++
		}
	}
	return
}

// Run ingests in its own goroutine while Approve holds the provider call: the fast
// tool's replied and idle arrive during DISPATCHED, wait on the lock, and are
// applied after Approve, so the command ends SUCCEEDED and is never stranded.
func TestStubRunConcurrentApprove(t *testing.T) {
	r := newRigWith(t, newStubBackend(t))
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- r.svc.Run(rctx, r.ch) }()
	defer func() { cancel(); <-done }()
	const n = 5
	for i := 1; i <= n; i++ {
		pid := fmt.Sprintf("p%d", i)
		r.b.Ask("s1", pid)
		r.until("asked "+pid+" ingested", func() bool { return r.count("provider.permission.asked") == i })
		if _, err := r.svc.Approve(ctx, pid, provider.Once); err != nil {
			t.Fatal(err)
		}
		r.until("command "+pid+" succeeded", func() bool { return r.count("command.transitioned:SUCCEEDED") == i })
	}
	if a, e := r.count("command.transitioned:ACKNOWLEDGED"), r.count("command.transitioned:EXECUTING"); a != n || e != n {
		t.Fatalf("acknowledged=%d executing=%d, want %d each", a, e, n)
	}
}

// The stream drops while the TUI answers and the run ends: the adapter reconnects
// and synthesizes the replied and idle it missed, so a later approve is refused.
func TestStubReconnectResync(t *testing.T) {
	b := newStubBackendWith(t, func(c *opencode.Config) { c.Backoff = func(int) time.Duration { return time.Millisecond } })
	r := newRigWith(t, b)
	r.ask()
	b.stub.DropStream(func() {
		b.ResolveExternally("p1")
		b.stub.Idle("s1")
	})
	r.drain(2)
	r.approve()
	want := []string{"provider.session.status", "provider.permission.asked", "provider.permission.replied",
		"provider.session.status", "command.transitioned:REQUESTED", "command.transitioned:REJECTED"}
	if got := r.trail(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
	if p := r.last(); p.Reason != "already_resolved" || r.b.Replies() != 0 {
		t.Fatalf("last=%+v replies=%d", p, r.b.Replies())
	}
}
