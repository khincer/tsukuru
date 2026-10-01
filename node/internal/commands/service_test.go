package commands

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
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

func TestApproveUnknownPermission(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	_, err := svc.Approve(ctx, "per_x", provider.Once)
	if !errors.Is(err, ErrUnknownPermission) {
		t.Fatalf("got %v, want ErrUnknownPermission", err)
	}
	if len(f.Calls) != 0 || len(types(t, st)) != 0 {
		t.Fatalf("provider calls %v, events %v; want none", f.Calls, types(t, st))
	}

	// a store failure is not "unknown": it comes back as-is
	st.Close()
	if _, err := svc.Approve(ctx, "per_x", provider.Once); err == nil || errors.Is(err, ErrUnknownPermission) {
		t.Fatalf("store failure = %v, want a non-sentinel error", err)
	}
}

// Approve commits through Store.Commit, so a reader that took Changed() beforehand wakes.
func TestApproveWakesChanged(t *testing.T) {
	var ch <-chan struct{}
	var firedAtReply bool
	p := probe{Fake: fake.New(), onReply: func() { // runs right after the transaction committed
		select {
		case <-ch:
			firedAtReply = true
		default:
		}
	}}
	svc, st := newService(t, p)
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
		t.Fatal(err)
	}
	ch = st.Changed()
	if _, err := svc.Approve(ctx, "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	if !firedAtReply {
		t.Fatal("the REQUESTED..DISPATCHED transaction did not wake Changed before the provider call")
	}
}

// payloads returns the payload of every event of typ, in order.
func payloads(t *testing.T, st *events.Store, typ string) (out []string) {
	t.Helper()
	evs, err := st.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Type == typ {
			out = append(out, string(e.Payload))
		}
	}
	return out
}

func TestPromptRecorded(t *testing.T) {
	f := fake.New()
	ch, _ := f.Connect(ctx)
	svc, st := newService(t, f)
	const text = "fix \"the\" bug\tnow  and unicode: üï"
	if err := svc.Prompt(ctx, "s1", text); err != nil {
		t.Fatal(err)
	}
	for len(ch) > 0 { // the default OnPrompt script: busy, asked
		if err := svc.Ingest(ctx, <-ch); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"node.prompt", "provider.session.status", "provider.permission.asked"}
	if got := types(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	wantPayload, _ := json.Marshal(map[string]string{"session_id": "s1", "text": text})
	if got := payloads(t, st, "node.prompt"); len(got) != 1 || got[0] != string(wantPayload) {
		t.Fatalf("payload %v, want %s (text verbatim)", got, wantPayload)
	}
	evs, _ := st.Read(ctx, 0)
	if evs[0].SessionID != "s1" || evs[0].ProjectID != "" {
		t.Fatalf("session %q project %q; want s1 and no project (NULL in P0)", evs[0].SessionID, evs[0].ProjectID)
	}
	if want := []fake.Call{{Method: "SendPrompt", SessionID: "s1", Text: text}}; !reflect.DeepEqual(f.Calls, want) {
		t.Fatalf("calls %+v", f.Calls)
	}
}

func TestPromptProviderError(t *testing.T) {
	f := fake.New()
	boom := errors.New("boom")
	f.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, boom }
	svc, st := newService(t, f)
	err := svc.Prompt(ctx, "s1", "hi")
	if !errors.Is(err, ErrProvider) || !errors.Is(err, boom) {
		t.Fatalf("got %v, want ErrProvider wrapping boom", err)
	}
	if got, want := types(t, st), []string{"node.prompt", "node.error"}; !reflect.DeepEqual(got, want) { // no command
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := payloads(t, st, "node.error"); len(got) != 1 || got[0] != `{"message":"boom","op":"prompt","session_id":"s1"}` {
		t.Fatalf("node.error payload %v", got)
	}
}

// Prompt holds mu across SendPrompt, so an Ingest racing it appends nothing until
// the provider call returns, and node.prompt always precedes the provider events.
func TestPromptHoldsMu(t *testing.T) {
	f := fake.New()
	entered, release := make(chan struct{}), make(chan struct{})
	f.OnPrompt = func(fake.Call) ([]provider.Event, error) { close(entered); <-release; return nil, nil }
	svc, st := newService(t, f)
	promptDone, ingestDone := make(chan error, 1), make(chan error, 1)
	go func() { promptDone <- svc.Prompt(ctx, "s1", "hi") }()
	<-entered
	go func() {
		ingestDone <- svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"})
	}()
	select {
	case <-ingestDone:
		t.Fatal("Ingest completed while Prompt held the provider call")
	case <-time.After(100 * time.Millisecond):
	}
	if got := types(t, st); !reflect.DeepEqual(got, []string{"node.prompt"}) {
		t.Fatalf("during the call: %v", got)
	}
	close(release)
	for _, done := range []chan error{promptDone, ingestDone} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if got, want := types(t, st), []string{"node.prompt", "provider.permission.asked"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// abortProbe runs a hook when the provider Abort is called; a non-nil err fails it.
type abortProbe struct {
	*fake.Fake
	onAbort func()
	err     error
}

func (p abortProbe) Abort(c context.Context, sid string) error {
	if p.onAbort != nil {
		p.onAbort()
	}
	if p.err != nil {
		return p.err
	}
	return p.Fake.Abort(c, sid)
}

// ackCommand leaves an ACKNOWLEDGED command for s1/p1 and returns its id.
func ackCommand(t *testing.T, svc *Service, f *fake.Fake) string {
	t.Helper()
	f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, nil }
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
		t.Fatal(err)
	}
	id, err := svc.Approve(ctx, "p1", provider.Once)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAbortOrder(t *testing.T) {
	f := fake.New()
	var st *events.Store
	var atAbort []string
	svc, st := newService(t, abortProbe{Fake: f, onAbort: func() { atAbort = types(t, st) }})
	id := ackCommand(t, svc, f)
	before := len(types(t, st))
	if err := svc.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	// when the provider was called, CANCELLED and node.abort were already in the log, in that order
	if len(atAbort) != before+2 || !reflect.DeepEqual(atAbort[before:], []string{"command.transitioned", "node.abort"}) {
		t.Fatalf("log at provider Abort: %v (before: %d)", atAbort, before)
	}
	last, _, _ := st.Latest(ctx, id)
	var pl payload
	json.Unmarshal(last.Payload, &pl)
	if pl.State != Cancelled || pl.Reason != "aborted" {
		t.Fatalf("command %+v, want CANCELLED aborted", pl)
	}
	if n := len(f.Calls); n == 0 || f.Calls[n-1] != (fake.Call{Method: "Abort", SessionID: "s1"}) {
		t.Fatalf("calls %+v", f.Calls)
	}

	// the provider failing: node.error{op:abort} and ErrProvider
	boom := errors.New("boom")
	svc2, st2 := newService(t, abortProbe{Fake: fake.New(), err: boom})
	if err := svc2.Abort(ctx, "s1"); !errors.Is(err, ErrProvider) || !errors.Is(err, boom) {
		t.Fatalf("got %v, want ErrProvider wrapping boom", err)
	}
	if got, want := types(t, st2), []string{"node.abort", "node.error"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := payloads(t, st2, "node.error"); len(got) != 1 || got[0] != `{"message":"boom","op":"abort","session_id":"s1"}` {
		t.Fatalf("node.error payload %v", got)
	}
}

func TestAbortNoOpenCommand(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	if err := svc.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if got := types(t, st); !reflect.DeepEqual(got, []string{"node.abort"}) {
		t.Fatalf("got %v, want only node.abort", got)
	}
	if want := []fake.Call{{Method: "Abort", SessionID: "s1"}}; !reflect.DeepEqual(f.Calls, want) {
		t.Fatalf("calls %+v, want the provider abort anyway", f.Calls)
	}

	// another session's open command is left alone
	f2 := fake.New()
	svc2, st2 := newService(t, f2)
	id := ackCommand(t, svc2, f2)
	if err := svc2.Abort(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	if state, _ := st2.LatestState(ctx, id); state != string(Acknowledged) {
		t.Fatalf("s1's command is %s after aborting s2, want ACKNOWLEDGED", state)
	}
}

// After Abort the provider reports MessageAbortedError (and idle): the log records
// them, and the already-CANCELLED command does not move.
func TestLateAbortedErrorNoChange(t *testing.T) {
	f := fake.New()
	ch, _ := f.Connect(ctx)
	svc, st := newService(t, f)
	id := ackCommand(t, svc, f)
	if err := svc.Abort(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	before := len(payloads(t, st, "command.transitioned"))
	for len(ch) > 0 { // session.error(MessageAbortedError), idle
		if err := svc.Ingest(ctx, <-ch); err != nil {
			t.Fatal(err)
		}
	}
	got := types(t, st)
	if tail := got[len(got)-2:]; !reflect.DeepEqual(tail, []string{"provider.session.error", "provider.session.status"}) {
		t.Fatalf("tail %v, want the late error and idle recorded", tail)
	}
	if n := len(payloads(t, st, "command.transitioned")); n != before {
		t.Fatalf("%d new command transitions after the late error, want 0", n-before)
	}
	if state, _ := st.LatestState(ctx, id); state != string(Cancelled) {
		t.Fatalf("command %s, want CANCELLED", state)
	}
}

// slow is a provider whose calls take d unless their context ends first (like the adapter).
type slow struct {
	*fake.Fake
	d time.Duration
}

func (s slow) wait(c context.Context) error {
	select {
	case <-time.After(s.d):
		return nil
	case <-c.Done():
		return c.Err()
	}
}

func (s slow) SendPrompt(c context.Context, _, _ string) error { return s.wait(c) }
func (s slow) Abort(c context.Context, _ string) error         { return s.wait(c) }
func (s slow) ReplyPermission(c context.Context, _, _ string, _ provider.Reply) error {
	return s.wait(c)
}

// The provider budget (ProviderTimeout) ending is a provider failure that is still
// recorded: the bookkeeping after it must not run on the expired budget.
func TestProviderTimeoutIsRecorded(t *testing.T) {
	newSlow := func(t *testing.T) (*Service, *events.Store) {
		svc, st := newService(t, slow{fake.New(), time.Hour})
		svc.ProviderTimeout = 30 * time.Millisecond
		return svc, st
	}
	t.Run("prompt", func(t *testing.T) {
		svc, st := newSlow(t)
		if err := svc.Prompt(ctx, "s1", "hi"); !errors.Is(err, ErrProvider) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v, want ErrProvider wrapping the deadline", err)
		}
		if got, want := types(t, st), []string{"node.prompt", "node.error"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
	t.Run("abort", func(t *testing.T) {
		svc, st := newSlow(t)
		if err := svc.Abort(ctx, "s1"); !errors.Is(err, ErrProvider) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v, want ErrProvider wrapping the deadline", err)
		}
		if got, want := types(t, st), []string{"node.abort", "node.error"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
	t.Run("approve", func(t *testing.T) {
		svc, st := newSlow(t)
		if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
			t.Fatal(err)
		}
		id, err := svc.Approve(ctx, "p1", provider.Once)
		if err != nil {
			t.Fatalf("Approve = %v, want nil with the command FAILED", err)
		}
		if state, _ := st.LatestState(ctx, id); state != string(Failed) {
			t.Fatalf("command %s, want FAILED (not stranded in DISPATCHED)", state)
		}
	})
}

// --- Ingest atomicity (batch 1B) -------------------------------------------

func statusEvent(sessionID, kind string) provider.Event {
	return provider.Event{Type: provider.SessionStatus, SessionID: sessionID,
		Raw: []byte(`{"status":{"type":"` + kind + `"}}`)}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// A fault between the provider-event append and the transition appends must leave
// the log exactly as it was: no orphan provider event, no transition, an unchanged
// newest state, and a Changed waiter that never wakes.
func TestIngestFaultLeavesNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		exec bool // take the command to EXECUTING first (one step instead of two)
	}{
		{"from ACKNOWLEDGED, two steps", false},
		{"from EXECUTING, one step", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fake.New()
			svc, st := newService(t, f)
			id := ackCommand(t, svc, f)
			want := Acknowledged
			if tc.exec {
				want = Executing
				if err := svc.Ingest(ctx, statusEvent("s1", "busy")); err != nil {
					t.Fatal(err)
				}
			}
			before := types(t, st)
			woken := st.Changed()
			boom := errors.New("fault between the appends")
			svc.injectFault = func() error { return boom }
			err := svc.Ingest(ctx, statusEvent("s1", "idle"))
			if !errors.Is(err, boom) {
				t.Fatalf("Ingest = %v, want the injected fault", err)
			}
			if got := types(t, st); !reflect.DeepEqual(got, before) {
				t.Fatalf("rows from the failed Ingest are visible:\n got %v\nwant %v", got, before)
			}
			if state, _ := st.LatestState(ctx, id); state != string(want) {
				t.Fatalf("newest state is %s, want the unchanged %s", state, want)
			}
			if isClosed(woken) {
				t.Fatal("the rolled-back Ingest woke a Changed waiter")
			}
		})
	}
}

// The idle branch writes the provider event, EXECUTING and SUCCEEDED in ONE commit:
// nothing is visible and no waiter wakes before it, and exactly one Changed waiter
// wakes at it.
func TestIngestIdleCommitsOnce(t *testing.T) {
	f := fake.New()
	svc, st := newService(t, f)
	id := ackCommand(t, svc, f)
	woken := st.Changed()
	var ran, firedEarly bool
	svc.injectFault = func() error { // runs inside the transaction, after the provider event
		ran, firedEarly = true, isClosed(woken)
		return nil
	}
	if err := svc.Ingest(ctx, statusEvent("s1", "idle")); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the fault seam never ran")
	}
	if firedEarly {
		t.Fatal("the provider event was committed before the transitions were written")
	}
	if !isClosed(woken) {
		t.Fatal("the commit did not wake Changed")
	}
	if isClosed(st.Changed()) {
		t.Fatal("the idle branch woke Changed more than once")
	}
	if state, _ := st.LatestState(ctx, id); state != string(Succeeded) {
		t.Fatalf("newest state is %s, want SUCCEEDED", state)
	}
	if tail := types(t, st); !reflect.DeepEqual(tail[len(tail)-3:],
		[]string{"provider.session.status", "command.transitioned", "command.transitioned"}) {
		t.Fatalf("the last three rows are %v, want the provider event then two transitions", tail)
	}
}

// A command.transitioned row never becomes visible without the provider event that
// caused it: one Ingest appends either its provider event alone (the event moves no
// command) or that event and all of its transitions in one commit, and nothing at
// all when it fails.
func TestIngestAppendsProviderEventBeforeItsTransitions(t *testing.T) {
	boom := errors.New("fault")
	for _, tc := range []struct {
		name     string
		exec     bool // take the command to EXECUTING first
		fault    bool
		ev       provider.Event
		wantRows []string
	}{
		{"asked moves no command", false, false,
			provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p2"},
			[]string{"provider.permission.asked"}},
		{"replied advances to EXECUTING", false, false,
			provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p1"},
			[]string{"provider.permission.replied", "command.transitioned"}},
		{"a foreign replied moves nothing", false, false,
			provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "other"},
			[]string{"provider.permission.replied"}},
		{"busy advances to EXECUTING", false, false, statusEvent("s1", "busy"),
			[]string{"provider.session.status", "command.transitioned"}},
		{"session error fails the command", false, false,
			provider.Event{Type: provider.SessionError, SessionID: "s1", Raw: []byte(`{"error":{"data":{"message":"boom"}}}`)},
			[]string{"provider.session.error", "command.transitioned"}},
		{"idle from ACKNOWLEDGED steps twice", false, false, statusEvent("s1", "idle"),
			[]string{"provider.session.status", "command.transitioned", "command.transitioned"}},
		{"idle from EXECUTING steps once", true, false, statusEvent("s1", "idle"),
			[]string{"provider.session.status", "command.transitioned"}},
		{"a faulted idle leaves nothing", false, true, statusEvent("s1", "idle"),
			[]string{}},
		{"a faulted session error leaves nothing", false, true,
			provider.Event{Type: provider.SessionError, SessionID: "s1"},
			[]string{}},
		{"a faulted replied leaves nothing", false, true,
			provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p1"},
			[]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fake.New()
			svc, st := newService(t, f)
			ackCommand(t, svc, f)
			if tc.exec {
				if err := svc.Ingest(ctx, statusEvent("s1", "busy")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.fault {
				svc.injectFault = func() error { return boom }
			}
			head, err := st.Head(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wantErr := error(nil)
			if tc.fault {
				wantErr = boom
			}
			if err := svc.Ingest(ctx, tc.ev); !errors.Is(err, wantErr) {
				t.Fatalf("Ingest = %v, want %v", err, wantErr)
			}
			evs, err := st.ReadN(ctx, head, 10)
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, e := range evs {
				got = append(got, e.Type)
			}
			if !reflect.DeepEqual(got, tc.wantRows) {
				t.Fatalf("rows this Ingest appended: %v, want %v", got, tc.wantRows)
			}
			if len(got) > 0 && got[0] != "provider."+tc.ev.Type {
				t.Fatalf("the first row this Ingest made visible is %q, want its %q provider event", got[0], "provider."+tc.ev.Type)
			}
		})
	}
}

// An Ingest that never commits must leave the pre-Ingest log on disk, so the next
// process reads it unchanged: no partial provider event, no partial transition.
func TestIngestUncommittedLeavesNothingOnReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	f := fake.New()
	open := func() (*Service, *events.Store) {
		t.Helper()
		st, err := events.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return New(st, f, func() time.Time { return time.Unix(0, 0) }), st
	}
	svc, st := open()
	id := ackCommand(t, svc, f)
	before := types(t, st)
	boom := errors.New("fault between the appends")
	svc.injectFault = func() error { return boom }
	if err := svc.Ingest(ctx, statusEvent("s1", "idle")); !errors.Is(err, boom) {
		t.Fatalf("Ingest = %v, want the injected fault", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	_, st2 := open()
	t.Cleanup(func() { st2.Close() })
	if got := types(t, st2); !reflect.DeepEqual(got, before) {
		t.Fatalf("the reopened log is %v, want the pre-Ingest %v", got, before)
	}
	if state, _ := st2.LatestState(ctx, id); state != string(Acknowledged) {
		t.Fatalf("newest state after reopen is %s, want ACKNOWLEDGED", state)
	}
}

// Waiting for mu must not consume the provider budget.
func TestProviderTimeoutStartsAfterLock(t *testing.T) {
	for name, op := range map[string]func(*Service, *events.Store) error{
		"prompt": func(svc *Service, _ *events.Store) error { return svc.Prompt(ctx, "s1", "hi") },
		"abort":  func(svc *Service, _ *events.Store) error { return svc.Abort(ctx, "s1") },
		"approve": func(svc *Service, st *events.Store) error {
			id, err := svc.Approve(ctx, "p1", provider.Once)
			if state, _ := st.LatestState(ctx, id); err == nil && state != string(Acknowledged) {
				err = errors.New("command " + state + ", want ACKNOWLEDGED")
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, st := newService(t, slow{fake.New(), 20 * time.Millisecond})
			svc.ProviderTimeout = 200 * time.Millisecond
			if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err != nil {
				t.Fatal(err)
			}
			svc.mu.Lock()
			done := make(chan error, 1)
			go func() { done <- op(svc, st) }()
			time.Sleep(300 * time.Millisecond) // longer than the whole budget
			svc.mu.Unlock()
			if err := <-done; err != nil {
				t.Fatalf("%v: the lock wait was charged to the provider budget", err)
			}
		})
	}
}
